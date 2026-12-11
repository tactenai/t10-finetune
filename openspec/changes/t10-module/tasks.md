# Tasks

Prerequisite: `web-operations` group 3 (the `internal/ops` layer) and group 4.1–4.2 (jobs) are applied first, or done here in its terms (design, decision 9 and Risks).

## 1. Store dialects and scope

- [x] 1.1 Add `curation.Dialect` (sqlite, postgres via pgx `stdlib`) with placeholder rebinding and the SQLite-only expressions (identity columns, `json_extract`, `strftime`) as dialect functions; open SQLite through it with no other change; verify `go test ./...` passes unchanged
- [x] 1.2 Add SQLite migration adding `tenant_id` and `project_id` to every curation table, defaulting to `local` and the project name, and the downgrade helper's entry for it; verify a store test that opens a pre-migration fixture, migrates, and keeps every record, revision and proposal
- [x] 1.3 Add `Scope{Tenant, Project}` and `Store.For(scope)`, route every query in `internal/curation` through the scoped handle, and make unscoped handles unusable for reads and writes; verify a test that creates the same record ID in two scopes and checks every exported store method sees only its own (SQLite keys records by ID within one file, so the same-ID case runs only on Postgres; SQLite checks isolation with distinct IDs)
- [x] 1.4 Write the Postgres migrations (schema `tune`, `pgdb.Migrate`, lock `7410_0120`) matching the SQLite schema; verify they apply twice cleanly against `TEST_DATABASE_URL`
- [x] 1.5 Run the whole `internal/curation` test suite against both dialects (Postgres leg skips without `TEST_DATABASE_URL`); verify it passes locally against a Postgres container and fails on purpose when a SQLite-only expression is reintroduced
- [x] 1.6 Add a `projects` table (name, template, settings, reviewers, operators, archived_at) and the `ProjectConfig` interface, with the CLI reading `ft.yaml` through it; verify the CLI's project tests pass and a store test for duplicate names per tenant

## 2. Artifact store

- [x] 2.1 Add `internal/artifacts` with a root directory and `Dir(scope, kind)` for `data/canonical`, `runs`, `registry`, `exports`, `backups`, `sources`; make the CLI resolve its project paths through it; verify the e2e pipeline test passes and paths are unchanged on disk
- [x] 2.2 Add Postgres index tables for dataset versions, runs, evaluations and models, written after the files in the ops that create them, and a `reindex` command (`--check` lists mismatches); verify a test that deletes an index row and `reindex` restores it, and that a frozen dataset version refuses a write
- [x] 2.3 Move the River provider's job directory and the fake provider's directory under the artifact store; verify River's mocked tests and the fake provider tests write nothing outside the root and `/tmp`

## 3. Identity in the domain

- [x] 3.1 Extend `curation.Author` with `Via` (agent ID) and `Display`, store them in revisions, proposals and state changes (migration in both dialects); verify store tests that an agent edit for `usr_7` shows both on read
- [x] 3.2 Replace the reviewer-name checks with `CanReview(author)` and `CanOperate(author)` over the project's lists, and set the author on the request context in the CLI from `FT_REVIEWER`; verify the existing reviewer tests pass and a test for a reviewer of another project

## 4. Module service skeleton

- [x] 4.1 Add `github.com/xiant10/t10-modkit` (v0.9.0) and `pgx/v5`; add `cmd/t10-tune/main.go` opening Postgres, migrating with retry for a minute, and serving `module.Module` (ID `tune`, labels "Tacten Tune" / "模型微调", `Ping`, `Access`); verify `go build ./cmd/t10-tune` and a test that `/readyz` and `/v1/module` answer under `module.Fake`
- [x] 4.2 Write the pack in `module/`: `module.env` (spec values, `SCRIPTED_TOOL=tune_projects`; no `GRANT_AUDIENCES`, which widens agents' grants, not the service's token: see 9.2), `permissions/tune.yaml` (permissions, role templates, `agent` block with `tune:read`, `tune:propose`, `tune:act` and audience `t10-tune`), no `clients.fragment.json` (the module has no agent runtimes or extra clients); verify `make contract MODULE=tune` pack checks pass from a scratch t10-template project with this repo cloned into `modules/tune/src/`
- [x] 4.3 Add the `Dockerfile` (`build`, `test` labelled `t10.test=run` with gofmt, vet and compiled tests, runtime `python:3.12-slim` (river-client has no musl wheels) with the binary, `/module` and `/opt/river` venv, user 65534); verify `make image-test` in this repo (a project's `make test` covers only modules built in the project) runs the Postgres store tests with 0 unexpected skips, and record the image size in `docs/t10-module.md`
- [x] 4.4 Check standalone mode refuses `AUTH_ISSUER` with `T10_STANDALONE=1` and seeds a `sales` example project with a few records when standalone; verify a test for the refusal and `make alone MODULE=tune` then `curl -H 'Authorization: Bearer person' …/v1/access`

## 5. Access

- [x] 5.1 Implement `/v1/access` from the catalog permissions plus project membership, and the permission checks on every handler (viewer, reviewer, operator, admin); verify handler tests for each role and a viewer approving (403)
- [x] 5.2 Refuse agent tokens on every person-only route (decisions, builds, runs, promotions, spending); verify a table test over those routes with `Bearer agent:<all perms>` getting 401 `person_token_required`
- [x] 5.3 Add the admin pages to create a project from a template, archive it, and edit its reviewer and operator lists by picking members (`svc.Members`); verify page tests, and that a departed member keeps authorship and cannot review

## 6. Ontology and agent tools

- [x] 6.1 Declare the object types and links in `internal/tunemodule/ontology.go` over the scoped store and index, with `record.state` transitions generated from `curation`'s lifecycle table; verify `reg.Check()` in a test and `TestOntologyIsPinned` against `module/ontology.json`
- [x] 6.2 Declare the actions with the spec's tiers and `restricted` list; `record.propose_edit` confirmed through `curation.AcceptProposal`, `record.create_draft` and `guideline.suggest` undoable with `Revert`; verify tests that an agent draft is undone within the window, and an agent's describe omits every `never` action
- [x] 6.3 Include the project's current guidelines in a record's agent view; verify a `tune_get` test
- [x] 6.4 Mount the ontology routes and serve the generated tools at `/mcp`; write `ontology.conformance.json` fixtures; verify `make contract MODULE=tune` passes including the conformance suite
- [x] 6.5 Document the tools and tiers in `docs/t10-module.md` with the mapping from the stdio tools (`list_records` → `tune_search`, …, and why `agent_propose` and `agent_bulk` are not offered); verify the doc's example calls against `make alone`

## 7. Web app

- [x] 7.1 Split `internal/reviewapp` into `Handlers` (store resolver, author from request) and `LocalServer` (loopback guard, CSRF, one store); verify every existing review test passes on `LocalServer`
- [x] 7.2 Mount `Handlers` under `/t/{tenant}/p/{project}/` in the module, drawn with `s.Page` in the frame, with the project list as the app's home and `PersonPage` sign-in; verify page tests under `module.Fake` for the queue, record, proposal batch, guidelines, rounds and extraction review
- [x] 7.3 Serve `/v1/me/nav` with the spec's sections and labels (English and Chinese) and the manifest's `app.nav`; verify a test for a reviewer without `tune:operate`
- [x] 7.4 Add `Notifier` for waiting agent batches and finished or failed jobs, with mark-read; verify notification tests for each kind
- [x] 7.5 Verify a cross-site POST with a valid session cookie is refused and changes nothing, in a handler test

## 8. Worker and jobs

- [x] 8.1 Add tenant and project to the jobs table in both dialects and claim jobs with `FOR UPDATE SKIP LOCKED`, heartbeat every 10 s, and mark jobs with stale heartbeats `interrupted` on start; verify Postgres tests with two concurrent claimers and a stale job
- [x] 8.2 Add `t10-tune worker` running job kinds through `internal/ops`, with cancel polling and the spend limit; verify worker tests for success, failure, cancel within 10 s and spend-limit stop, using the fake provider and fake model
- [x] 8.3 Keep a submitted run's provider job ID on the job and resume polling after a restart without resubmitting; verify a test that restarts the worker after submit on the fake provider and sees one provider job
- [x] 8.4 Add the operator pages for jobs (start, estimate with the two-step token, progress, log, cancel) under the module; verify page tests that changed inputs after an estimate are refused
- [x] 8.5 Point the River provider at `/opt/river/bin/python` via `FT_RIVER_PYTHON` and run its mocked tests in the image's `test` stage; verify they pass in `make test MODULE=tune`

## 9. Models through the gateway

- [x] 9.1 Add `gateway` mode to `internal/llm` (base URL from `TUNE_LLM_URL`, bearer from the service token, model aliases) and keep direct mode when `FT_LLM_BASE_URL` and `FT_LLM_API_KEY` are set; verify tests with a fake gateway that the token is sent and usage is recorded in `llm_calls`
- [x] 9.2 Check in a running stack that the service token is accepted by `ai-gateway-llm`; record the result in `docs/t10-module.md`, and if refused, document direct mode as required and add the item to the template's upstream list (result: refused, `401 invalid API key`; direct mode documented as required, and the upstream item recorded in `docs/t10-module.md`, since t10-template is outside this change)

## 10. Import from a local project

- [x] 10.1 Add the module's admin import API (records, revisions, proposals, guidelines, rounds, dataset versions with files) that refuses a non-empty target; verify an API test for the refusal and a full import
- [x] 10.2 Add `ft tenant import --url --into` (token from `FT_TUNE_TOKEN`; `--project` already picks the local project), printing counts and unmatched reviewer names; verify an e2e test from the seeded demo project into a module run under `module.Fake`, comparing counts and a record's revisions

## 11. Release and docs

- [ ] 11.1 Add CI that runs the `test` stage against a Postgres service and publishes `ghcr.io/xiant10/t10-tune:sha-<commit>` on `main`, printing the digest; verify a run on a branch builds and tests without publishing
- [x] 11.2 Write `docs/t10-module.md`: adding the module to a project (`new-module … REPO=`, pin, `sync-module`, the artifact volume in `modules/tune/compose/base.yml`, `RIVER_API_KEY` in `secrets.json`), settings, the gates, and what stays CLI-only; link it from `README.md`; verify every command in it against the scratch project

## 12. Integration

- [x] 12.1 In a scratch t10-template project, add the module from this repo, pin the published image, and run `make verify`; verify gates 1–3 pass, including a scripted agent turn whose tool call reaches `tune_search` (with a locally built image pinned as `t10-tune:dev`, as the user chose not to push yet; the agent turn is checked by the pack's `hooks/smoke.py`, since the module has no agent of its own)
- [x] 12.2 In the same stack, sign in as a seeded reviewer, create project `sales`, import the local demo project, approve a record, build a dataset as an operator and submit a fake run; verify each step in the UI and the Workbench bell for the finished job (as the bootstrap admin over HTTP, scripted; the browser sign-in is covered by `make smoke`)

## Workflow follow-up

- Archive the change after review, and add `make verify` from a scratch project to the review checklist.
