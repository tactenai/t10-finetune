# Design

## Context

What is in the code now, and what limits the approach:

- **SQL is all in `internal/curation`.** That covers 13 tables and eight files. It is mostly portable; the SQLite-only parts are `PRAGMA user_version` for migrations, `AUTOINCREMENT`, one `json_extract` and one `strftime`. Each database file is one project, so no table has a project or tenant column.
- **Datasets, runs, the registry and eval results are files.** They are JSON manifests and JSONL under a project folder (`data/canonical/<version>/`, `runs/<id>/manifest.json`, `registry/<run>.json`, `runs/<id>/eval/`), read and written by `internal/datasets`, `runs`, `registry` and `eval` through paths passed to them.
- **The review app** (`internal/reviewapp`) is a `net/http` server with its own templates. It gets one reviewer name and one store when it starts, and its guard is loopback-only.
- **The MCP server** (`internal/agent/mcp.go`) uses the go-sdk over stdio. Its eight tools act as `agent:mcp:<name>`.
- **River** runs through `exec` of a Python worker (`internal/providers/river/worker.py`). The harness sandbox also starts commands.
- **Model calls** use `internal/llm`, which works with any OpenAI-compatible endpoint (`FT_LLM_BASE_URL` and `FT_LLM_API_KEY`).
- **The t10 side:** the template and the gtm module expect the following. The image has `build`, `test` and runtime stages with the pack at `/module`. Postgres comes from `DATABASE_URL`. The root filesystem is read-only, with tmpfs on `/tmp`. t10-modkit's `module` package provides the contract routes, sign-in and the frame. Its `ontology` package generates the routes and agent tools from declarations. `pgdb` runs migrations under an advisory lock.
- **`web-operations`** (not yet applied) plans `internal/ops` (the command bodies, with no cobra) and a jobs model. This change builds on both.

## Goals / Non-Goals

**Goals:**
- Share one domain implementation between the CLI and the module. Domain code must not branch on which one it is running in.
- Keep the module's specific code at the edges: a new `cmd/t10-tune` and a new `internal/tunemodule`.
- Make it possible to apply the change in stages, each one leaving `make test` green and the CLI unchanged.

**Non-Goals:**
- Kubernetes with more than one node. The artifact volume is ReadWriteOnce, so the service and worker run on one host.
- Object storage, a `tune` agent, billing, and per-tenant quotas beyond the existing spend limit.
- Serving the CLI's local review app from the module image.

## Decisions

### 1. Module ID `tune`, service `t10-tune`, port 18120
"Tune" matches the product name, Tacten Tune. The ID is short, so action names (`tune:review`) and tool names (`tune_search`) stay readable. Port 18120 is next to gtm's 18100 and avoids it.
*Alternative:* `finetune`. It is longer, and its tool names would be `finetune_*`.

### 2. The module lives in this repo, in its own Go module path
`cmd/t10-tune/` holds `main.go` (service and `worker` subcommand). `module/` at the repo root is the pack. The `Dockerfile` is at the repo root. A project clones the repo into `modules/tune/src/`, which is the layout the template expects for a module in its own repo, so the template's build and test scripts find the Dockerfile there. The Go module path stays `t10-finetune`; t10-modkit is required by tag.
*Alternative:* a separate `t10-tune` repo that imports this one. That means two repos to release for every change to the domain.

### 3. One curation store over `database/sql`, with two dialects
`curation.Open` gets a `Dialect` (`sqlite` with modernc, `postgres` with pgx's `stdlib` driver). The dialect supplies:
- placeholder rebinding (`?` → `$n`);
- its own ordered migration list (SQLite keeps its current list and `user_version`; Postgres uses `pgdb.Migrate` with schema `tune`, lock `7410_0120`);
- the handful of SQLite-only expressions as small functions (identity columns, JSON field reads, time formatting).

Every table gains `tenant_id` and `project_id`, and every query goes through a `Scope{Tenant, Project}` carried by the `Store` value. `Store.For(scope)` returns a scoped handle, so a missing scope cannot compile into an unscoped query. SQLite gets the columns too, through a new migration that defaults them to `local` and the project name. The same store test suite then runs against both dialects, which is what the "same rules on both backends" scenario requires.
*Alternative:* a store interface with two hand-written implementations. That means every rule twice, with the drift the spec forbids.
*Alternative:* one Postgres schema per tenant. Migrations would multiply with tenants, and t10 modules keep a single schema with tenant columns.

### 4. Artifacts: the project's folder layout under a volume, indexed in Postgres
The artifact store is a root directory. In the module it is `/var/lib/t10-tune` on a named volume (`modules/tune/compose/base.yml` in the project, documented in `docs/t10-module.md`), holding `<tenant>/<project>/` with the same `data/canonical`, `runs` and `registry` layout as a CLI project. `internal/datasets`, `runs`, `registry` and `eval` keep taking paths, so they do not change. The module also writes an index row for each dataset version, run, evaluation and model into Postgres, in the same operation that writes the files. Search, scope and the ontology read from that index. A `reindex` worker command rebuilds it from the files.
*Alternative:* move the manifests into Postgres. That is the cleaner end state, but it rewrites four packages and their tests. It stays possible later, because the ontology reads only the index.

### 5. Projects as rows; reviewer lists hold user IDs
A new `projects` table holds the project's name, template, settings (YAML from `ft.yaml` without `reviewers`), `reviewers` and `operators` (user IDs) and `archived_at`. Project creation reuses `templates/` and writes the files a template would put on disk into the artifact store. In the CLI, `workspace` still reads `ft.yaml`; a small `ProjectConfig` interface gives the domain code the same settings from either source.

### 6. Identity is passed in, never looked up by name
`curation.Author` already has a name and a kind. The module fills it with `Name: usr_…`, adds `Via: acc_…` for an agent, and adds `Display` for pages. The review handlers take the author from the request context (set by `module.Person`) instead of the server field `Reviewer`. The CLI sets the same context from `FT_REVIEWER`. The reviewer check becomes `CanReview(author)` over the project's list, with permissions checked first from `/v1/access`'s data.

### 7. Review pages: the handlers reused, mounted under the kit
`internal/reviewapp` is split into:
- `Handlers`: the routes and templates, given a store resolver and an author-from-request function;
- `LocalServer`: today's server, with the loopback guard, the CSRF rules from `web-operations` and the single fixed store.

The module mounts `Handlers` under `/t/{tenant}/p/{project}/` and wraps each page body with `s.Page(...)`, so it gets the frame. Templates lose their own outer HTML and take the frame's styles. Request checks come from the kit's session (`websession`, same-site cookie, origin check).
*Alternative:* rewrite the pages in React with Workbench's web kit. Better looking, but a second UI to maintain while the local app exists.

### 8. Ontology over the store, with tiers chosen for "agents propose, people decide"
`internal/tunemodule/ontology.go` declares the types and actions in the `curation-ontology` spec over the scoped store. `record.state` transitions mirror `curation`'s allowed transitions, generated from the same table so they cannot drift. `record.propose_edit` (`propose`) is drafted in the ontology's proposal store for the person the agent acts for. Confirming it adds a pending curation proposal (by the agent for that person), which a reviewer still accepts or rejects, so an agent edit never changes a record without a reviewer, as over stdio today. Proposed edits are the object type `edit`, because modkit names agents' drafts `<module>:proposal:<id>`. A record's revision combines its revision ID and its proposal count, since its view shows pending proposals. The stdio MCP server stays for the CLI. Its tools `agent_propose` and `agent_bulk` are not ported.

### 9. Jobs: `web-operations`' model on a Postgres table with `SKIP LOCKED`
The jobs table from `web-operations` gets tenant and project columns in both dialects. The worker claims a job with `SELECT … FOR UPDATE SKIP LOCKED` and sends a heartbeat every 10 seconds. On start, it marks a job `interrupted` if its heartbeat is older than 60 seconds. Cancelling sets a flag that the job's context polls. Jobs call `internal/ops`, the same code as the CLI. The cost-confirmation token from `web-operations` is reused unchanged.

### 10. One image with Python for River
Runtime stage: `python:3.12-slim` (river-client publishes glibc wheels only; on Alpine it builds from source with Rust) plus the Go binaries, with river-client installed into a venv at `/opt/river` at build time. `FT_RIVER_PYTHON=/opt/river/bin/python` points the provider at it. Writable paths are only `/tmp` and the volume; the River provider's job directory moves to the artifact store.
*Alternative:* a separate River sidecar image. A cleaner split, but the template's `SERVICES` run the module's own image, so a second image would mean project-side compose overrides in every project.

### 11. Models through `ai-gateway-llm` by default
`internal/llm` gets a `gateway` mode: base URL `http://ai-gateway-llm:<port>/v1`, with the module's service token as the bearer, requested with audience `ai-gateway-llm` (`GRANT_AUDIENCES` in `module.env`). The project's `llm.model` can be an alias (`smart`, `fast`) or a provider model. Setting `FT_LLM_BASE_URL` and `FT_LLM_API_KEY` as module secrets switches to direct mode, which some teacher models need. Cost is still recorded in `llm_calls` from the response's usage and the project's pricing.

## Risks / Trade-offs

- [Both backends drift] → One store package and one test suite run against both; CI runs the Postgres leg in the `test` stage beside the template's throwaway Postgres.
- [A query misses its tenant scope] → Scoped handles only (decision 3). A test opens two tenants with the same IDs and checks every exported store method. The ontology conformance suite checks scope on get, search and resolve.
- [The index and the files disagree after a crash] → The files are written first (atomic rename, as today), then the index row. `reindex` repairs it, and a dataset with files but no row is listed by `reindex --check`.
- [Image size grows with Python] → Measure it in CI. Accepted, because River is the first provider.
- [Service token to the gateway not allowed] → If auth-server does not issue a module's own token for `ai-gateway-llm`, direct mode works, and the question goes to the template's upstream list (see Open Questions).
- [Single-host volume] → Documented as a non-goal. Object storage is the follow-up if a server needs several nodes.
- [`web-operations` lands later or changes] → Tasks start with the `internal/ops` extraction this change needs, done in `web-operations`' terms, so whichever lands first, the other reuses it.

## Migration Plan

1. Land the dialect, scope and backend work behind the CLI with no behaviour change; `make test` stays green after each stage.
2. Add the module service, pack and Dockerfile, and pass `make contract` from a scratch t10-template project.
3. Add the web app, then the worker, then publish the image from CI.
4. A project adds the module (`make new-module … REPO=`, pin, `make sync-module`, `make up`, `make smoke`).
5. Existing local data moves only by `ft tenant import`, run by a person. Local workspaces are never changed.

Rollback: a project removes `modules/tune/` as the template describes. The CLI is unaffected throughout.

## Open Questions

- Resolved (task 9.2, in a running stack): `ai-gateway-llm` refuses a module's service token (`401 invalid API key`). Direct mode is what paid module jobs use until the foundation offers module accounts a gateway token; recorded as an upstream item in `docs/t10-module.md`.
- The registry the image is published to (`ghcr.io/xiant10/t10-tune` assumed) and whether it is public.
