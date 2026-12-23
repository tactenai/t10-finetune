# Tasks

## 1. Request guard

- [x] 1.1 Add `reviewapp.Guard` (loopback Host with the listener's port → 421; Origin mismatch → 403) and wrap the handler `review serve` listens with (Hub and legacy); verify tests for the DNS-rebinding request, a `localhost` page, `[::1]`, a wrong port, and `/static/` behind a foreign Host
- [x] 1.2 Add the per-process CSRF token: the `{{csrf}}` template func in every POST form, `hx-headers` on `<body>`, and a constant-time check in the guard; verify that a POST with no token or a stale token gets 403 and changes nothing, that every existing review test still passes with the token, and that a template-scan test fails on a POST form without `{{csrf}}`
- [x] 1.3 Add a 403 page that explains a stale token ("reload this page"), and document the guard in `docs/review.md`; verify the page text in a test

## 2. Operators

- [x] 2.1 Parse `operators:` in `ft.yaml`, with `SetOperators`/`CanOperate` on the store, show operators in `ft project show`; verify config tests for a missing list (no operators) and a listed name
- [x] 2.2 Add the `opsOnly` handler wrapper and an `Operator` flag on page data; verify that a reviewer who isn't an operator gets 403 with the `ft.yaml` hint on an ops route and sees no operator buttons; document `operators:` in `docs/projects.md` and the template `ft.yaml` files

## 3. Operations layer

- [x] 3.1 Add `ops.Env.Progress(done, total)` (nil does nothing) and have the generators, distill, quality run and eval run report once per item and stop between items when the context is cancelled, keeping what they made; verify that CLI output and tests are unchanged, and add a test for generate and for eval run that cancels after one item and keeps it
- [x] 3.2 Move the data operations (export, backup, validate, gold export and check, records export and import, registry add) into `ops`, with the CLI calling them; verify existing CLI tests and output, plus an ops test that an app-style build and a CLI build give the same content hash
- [x] 3.3 Move the sales operations (world, pack check, intents) and `eval recompute` into `ops`; verify that world output is byte-identical to the previous CLI output for the template packs
- [x] 3.4 Move quality cross-check, agent bulk, round start and run resubmit into `ops`, with progress per item and cancellation between items; verify a test for each that cancels after one item and keeps what was made, and that the e2e tests pass

## 4. Jobs

- [x] 4.1 Move `JobKinds` (inputs, defaults, checks, `lockFor`) and the worker core (claim, heartbeat and cancel, run in the project's folder with an `ops.Env`, estimate pass, finish) from `tunemodule` into `internal/jobs`, behind a `Projects` interface (folder, settings, provider files); `tunemodule.Worker` keeps follow-ups, model probes, readiness and run polling on top; verify `go test ./internal/tunemodule/...` passes unchanged
- [x] 4.2 Add the kinds `quality.cross-check`, `agent.bulk`, `round.start` and `run.resubmit`, with lock keys per design (`quality:<project>` shared with `quality.run`, `run:<id>` across the run kinds and evaluation); verify a test that a cross-check is refused while a quality run is running, naming that job, and that two evaluations of one run conflict
- [x] 4.3 Add the local runner `review serve` starts: one runner over every served project's store, one job at a time per process, a sweep of stale jobs at start and periodically, and graceful shutdown that requests cancellation and waits up to 10 s, listing jobs still running; verify runner tests for success, failure, cancel at an item boundary, a second job queued behind the first, and a job left running at shutdown marked `interrupted` by the next start's sweep
- [x] 4.4 Add a store method that creates a job already `running` for a CLI process (worker `cli:<host>:<pid>`, started by `FT_REVIEWER` or the OS user) under the same lock; have the job-kind commands heartbeat, stop on cancel and write their output to the job's log while printing as before; add `ft job list|show|cancel` (`list` sweeps stale jobs first); verify that a second `ft eval run` on a running run is refused naming the first job and who started it, and that `ft job cancel` stops a running CLI job
- [x] 4.5 Move the estimate confirmation (token, 15-minute life, inputs check, single-use by leaving `awaiting_confirmation`) from `tunemodule` into `internal/jobs`, with the key random per process unless `TUNE_SESSION_KEY` is set; verify tests for a valid confirm, changed inputs, reuse, expiry and a token made with another key, and that the module's confirmation tests pass unchanged

## 5. Read-only pages

- [x] 5.1 Add the runs pages (list and run detail with manifest and eval results for chat, rollout and extraction, the per-pack table with held-out marks, every gate rule with its numbers); verify page tests on a fake extraction run that the gate rejected
- [x] 5.2 Add the registry pages (record, lineage with gold files and hashes, promoted, runs per dataset); verify the lineage page test, and that a chat-mode record renders as before
- [x] 5.3 Add the sales pages (intents and tiers, pack check results, world list, a world browser as of a time through `sales.TakeSnapshot`); verify that a test shows people added after `as_of` are absent and that collisions are listed
- [x] 5.4 Add the checks pages (dataset validation, gold-file check) and link rounds, runs, registry, sales and jobs in the project navigation; verify that the gold-check page lists `unknown_entity` for a bad item; document the pages in `docs/review.md` with screenshots

## 6. Operator actions and jobs pages

- [x] 6.1 Add the route table for `ops/…` (marking each route `opsOnly` and, where it applies, `paid`) and the local action forms (build, export, backup, gold export, world, recompute, registry add, records export and import); verify each action's result page, and that a test walks the table to assert every paid kind requires an operator and `Sec-Fetch-Site: same-origin`
- [x] 6.2 Add the upload import (multipart, 64 MB cap, `data/uploads/<sha256>.<ext>`, provenance with hash); verify that an uploaded JSONL gives the same drafts as `ft source import` of the same file and that an oversized upload is refused
- [x] 6.3 Add job forms that start jobs through `internal/jobs`: fake jobs queue at once, and paid jobs run their estimate pass and wait for confirmation, with a confirm page showing the estimate, the limit and the token, and changed inputs refused with a new estimate started for them (`--fake` serve forces fake); plus the jobs list and job page with htmx polling and a cancel button; verify an end-to-end app test: generate 5 fake records as a job, watch it succeed, cancel a second job mid-way, and see a paid kind's estimate token rejected after its inputs are edited
- [x] 6.4 Show provider configuration status (configured or not, never a value) on job forms, and hide submit when a provider isn't configured; verify that no response body contains a test key set in the server environment

## 7. Docs and integration

- [x] 7.1 Write `docs/web-operations.md` mapping every CLI command to its page, or to the reason it's CLI-only, and add a test that compares the map with the cobra command tree; verify that the test fails when a command is added without a map entry
- [x] 7.2 Add `TestWebOperations` (scratch workspace, sales project with an operator): generate a world, generate and approve records, export gold, build, submit the fake extractor config, run eval as a job, then check the runs, registry and lineage pages, all through HTTP with the token; verify `go vet ./...` and `go test ./...` pass
