# Proposal

## Why

t10-finetune (sold as Tacten Tune) is a single-user local tool: one SQLite file per project, files on disk, a review app on 127.0.0.1, and an MCP server over stdio. Its users need it on the t10 platform: reviewers signing in to a tenant, t10 agents working on curation data with a person's rights, and the same deployment, secrets and audit as every other t10 service. It must stay its own product in its own repo, which any t10 project adds as a module, the way t10-template supports "a module in a repo of its own". The `ft` CLI must keep working offline.

## What Changes

- **This repo publishes a t10 module.** A new service, `t10-tune` (module ID `tune`), is built from this repo into one image that carries the module pack at `/module`: `module.env`, a permission catalog, an ontology and an OAuth client fragment. A t10 project adds it with `make new-module ID=tune SERVICE=t10-tune PORT=18120 REPO=<this repo>`, then `make sync-module`. The module has capabilities `web`, `tools` and `database`. An agent of its own is out of scope for this change.
- **The module contract, through t10-modkit.** The service answers `/readyz`, `/v1/module`, `/v1/access`, `/v1/notifications`, `/v1/me/nav`, `/v1/ontology` and `/mcp`. It runs alone with `T10_STANDALONE=1` and passes the template's gates: `make test`, `make contract` and `make smoke`.
- **Tenant-scoped Postgres storage.** The curation store gets a Postgres backend in which every row belongs to a tenant and a project. A fine-tune project becomes a record inside a tenant, not a folder. The SQLite backend stays for the CLI. Files the pipeline writes (dataset versions, exports, run downloads, eval outputs, backups) go to an artifact store: a directory on disk for the CLI, and a volume for the module.
- **Identity from auth-server.** In the module, the person acting is the signed-in user or the person an agent's delegated token acts for, never `FT_REVIEWER`. What they may do comes from catalog permissions (`tune:read`, `tune:review`, `tune:operate`, `tune:admin`) and the project's own reviewer and operator lists, which hold user IDs. The CLI keeps reviewer names in `ft.yaml`.
- **Curation as an ontology.** Projects, records, proposals, guidelines, dataset versions, runs, evaluations and registered models become object types. Approving, rejecting, building, submitting and spending are person-only (`never`; anything that costs money is `restricted`). An edit is `propose`, which is what the existing proposal flow already does. Creating a draft and suggesting a guideline are `undoable`. The agent tools are the generated `tune_*` tools; the stdio tools `agent_propose` and `agent_bulk` are not offered to t10 agents because they spend money.
- **The review app inside t10.** The review queue, record and proposal pages, guidelines and rounds are served at `/t/<tenant>/` inside the t10 frame, with sign-in through auth-server. They reuse `internal/reviewapp`'s handlers over the tenant store; its loopback guard is not used in the module.
- **Jobs in a worker.** A second service, `t10-tune-worker`, runs from the same image. It takes queued jobs from Postgres (quality runs, generation, dataset builds, run submission and polling, evaluation), including the River Python worker, which the image now carries. Model calls default to the foundation's `ai-gateway-llm`.
- **Depends on `web-operations`** for `internal/ops` (the command bodies without cobra) and its jobs model. This change adds a Postgres jobs backend and tenant scoping; it does not change the local app's security rules.
- **Out of scope:** a `tune` agent of its own, object storage (S3) for artifacts, moving existing local SQLite data into a tenant beyond a one-shot import command, billing, and Kubernetes-specific work beyond what the template renders.

## Capabilities

### New Capabilities
- `module-packaging`: the image, pack, standalone mode and gates that let any t10-template project add this repo as the `tune` module.
- `tenant-storage`: tenant- and project-scoped storage on Postgres, the artifact store, the SQLite backend kept for the CLI, and import from a local project.
- `module-access`: who the acting person is in the module, the catalog permissions, per-project reviewer and operator lists, and audit authorship.
- `curation-ontology`: the object and action types, their agent tiers, and the `tune_*` agent tools.
- `module-web-app`: the review app served inside the t10 frame for a tenant.
- `module-jobs`: the worker service, the Postgres job queue, the River worker in the image, and model calls through the gateway.

### Modified Capabilities
None in `openspec/specs/` (no specs archived yet). The behaviour of the unarchived changes stays the same in the CLI.

## Impact

- **Code:** new `cmd/t10-tune` (service and worker); `internal/curation` gets a backend interface with Postgres and SQLite implementations plus tenant and project keys; new `internal/artifacts`; `internal/reviewapp` handlers made independent of the loopback server; new `internal/tunemodule` (ontology, tools, access); `internal/llm` reads the gateway settings.
- **Repo files:** `module/` (the pack), a `Dockerfile` with `build`, `test` (label `t10.test=run`) and runtime stages, `docs/t10-module.md`, and CI that builds and publishes the image.
- **Dependencies:** `github.com/xiant10/t10-modkit` (v0.9.0 or later), `github.com/jackc/pgx/v5`, and Python 3.12 with river-client in the image.
- **Systems:** a t10 project gets `modules/tune/` (deployment, settings, a volume for artifacts) and the module's secrets (`TUNE_DB_PASSWORD` and the rest of the standard ones, plus `RIVER_API_KEY`).
- **CLI:** no change to commands or flags. `ft tenant import` is new.
