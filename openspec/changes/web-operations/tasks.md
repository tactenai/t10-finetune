# Tasks

## 1. Request guard

- [ ] 1.1 Add `reviewapp.Guard` (loopback Host with the listener's port → 421; Origin mismatch → 403) and wrap the handler `review serve` listens with (Hub and legacy); verify tests for the DNS-rebinding request, a `localhost` page, `[::1]`, a wrong port, and `/static/` behind a foreign Host
- [ ] 1.2 Add the per-process CSRF token: the `{{csrf}}` template func in every POST form, `hx-headers` on `<body>`, and a constant-time check in the guard; verify that a POST with no token or a stale token gets 403 and changes nothing, that every existing review test still passes with the token, and that a template-scan test fails on a POST form without `{{csrf}}`
- [ ] 1.3 Add a 403 page that explains a stale token ("reload this page"), and document the guard in `docs/review.md`; verify the page text in a test

## 2. Operators

- [ ] 2.1 Parse `operators:` in `ft.yaml`, add `SetOperators`/`IsOperator` to the store, show operators in `ft project show`; verify config tests for a missing list (no operators) and a listed name
- [ ] 2.2 Add the `opsOnly` handler wrapper and an `Operator` flag on page data; verify that a reviewer who isn't an operator gets 403 with the `ft.yaml` hint on an ops route and sees no operator buttons; document `operators:` in `docs/projects.md` and the template `ft.yaml` files

## 3. Operations layer

- [ ] 3.1 Create `internal/ops` with `Env`, `Reporter` (CLI and test implementations) and `Estimate`; move `Config`, the provider-client builders and `recordCalls` there with aliases in `cmd/ft`; split `confirmCost` into `ops` estimate plus terminal prompt; verify `go test ./cmd/ft/...` passes unchanged
- [ ] 3.2 Move the data operations (build, export, backup, validate, gold export and check, records export and import, registry add) into `ops`, with the CLI calling them; verify existing CLI tests and output, plus an ops test that an app-style build and a CLI build give the same content hash
- [ ] 3.3 Move the sales operations (world, pack check, intents) and `eval recompute` into `ops`; verify that world output is byte-identical to the previous CLI output for the template packs
- [ ] 3.4 Move the job-kind operations (source generate and distill, quality run, cross-check, agent bulk, eval run, round start, run submit, resubmit, cancel and status) into `ops`, reporting progress per item and stopping between items on context cancellation; verify a test for each that cancels after one item and keeps what was made, and that the e2e tests pass

## 4. Jobs

- [ ] 4.1 Add store migration 8 (`jobs`, `job_log` and the partial unique lock index) and store methods to create, lock, heartbeat, log (capped at 5,000 lines), finish, request a cancel and sweep stale jobs; verify store tests for a conflicting lock, the stale sweep marking `interrupted`, the log cap, and the downgrade helper's entry for migration 8
- [ ] 4.2 Add `internal/jobs`: the runner (2 concurrent, the rest queued), a job reporter that writes progress, cost and log, a heartbeat loop that polls `cancel_requested`, and graceful shutdown; verify runner tests for success, failure, cancel at an item boundary, queued beyond 2, and shutdown marking unfinished jobs
- [ ] 4.3 Record CLI runs of the job kinds as `origin: cli` jobs with the same lock, and add `ft job list|show|cancel`; verify that a second `ft eval run` on a running run is refused naming the first job, and that `ft job cancel` stops a running CLI job
- [ ] 4.4 Add the HMAC estimate token (canonical inputs, estimate, limit, 15-minute expiry, single-use nonce); verify tests for a valid confirm, changed inputs, reuse, expiry and a token from another process

## 5. Read-only pages

- [ ] 5.1 Add the runs pages (list and run detail with manifest and eval results for chat, rollout and extraction, the per-pack table with held-out marks, every gate rule with its numbers); verify page tests on a fake extraction run that the gate rejected
- [ ] 5.2 Add the registry pages (record, lineage with gold files and hashes, promoted, runs per dataset); verify the lineage page test, and that a chat-mode record renders as before
- [ ] 5.3 Add the sales pages (intents and tiers, pack check results, world list, a world browser as of a time through `sales.TakeSnapshot`); verify that a test shows people added after `as_of` are absent and that collisions are listed
- [ ] 5.4 Add the checks pages (dataset validation, gold-file check) and link rounds, runs, registry, sales and jobs in the project navigation; verify that the gold-check page lists `unknown_entity` for a bad item; document the pages in `docs/review.md` with screenshots

## 6. Operator actions and jobs pages

- [ ] 6.1 Add the route table for `ops/…` (marking each route `opsOnly` and, where it applies, `paid`) and the local action forms (build, export, backup, gold export, world, recompute, registry add, records export and import); verify each action's result page, and that a test walks the table to assert every paid kind requires an operator and `Sec-Fetch-Site: same-origin`
- [ ] 6.2 Add the upload import (multipart, 64 MB cap, `data/uploads/<sha256>.<ext>`, provenance with hash); verify that an uploaded JSONL gives the same drafts as `ft source import` of the same file and that an oversized upload is refused
- [ ] 6.3 Add job forms with the estimate → confirm flow (fake skips it, `--fake` serve forces fake), plus the jobs list and job page with htmx polling and a cancel button; verify an end-to-end app test: generate 5 fake records as a job, watch it succeed, cancel a second job mid-way, and see a paid kind's estimate token rejected after its inputs are edited
- [ ] 6.4 Show provider configuration status (configured or not, never a value) on job forms, and hide submit when a provider isn't configured; verify that no response body contains a test key set in the server environment

## 7. Docs and integration

- [ ] 7.1 Write `docs/web-operations.md` mapping every CLI command to its page, or to the reason it's CLI-only, and add a test that compares the map with the cobra command tree; verify that the test fails when a command is added without a map entry
- [ ] 7.2 Add `TestWebOperations` (scratch workspace, sales project with an operator): generate a world, generate and approve records, export gold, build, submit the fake extractor config, run eval as a job, then check the runs, registry and lineage pages, all through HTTP with the token; verify `go vet ./...` and `go test ./...` pass
