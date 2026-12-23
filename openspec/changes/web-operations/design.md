# Design

## Context

- **The app today.** `ft review serve` builds one `reviewapp.Server` per project and mounts them in a `Hub` at `/p/<name>/`; a legacy single-project layout gets one server at `/`.
  - Pages are server-rendered `html/template` with htmx. Most actions are plain `<form method="post">`, about 20 of them across the templates.
  - Reviewer identity is the single name the process was started with (`FT_REVIEWER`). It is checked against each project's `reviewers:`.
- **The current guard.** `Server.ServeHTTP` refuses a POST only when an `Origin` header is present and differs from `r.Host`. A POST with no `Origin` passes. A rebinding page passes too, because its Origin and Host are both the attacker's name. There is no Host check, and no check at the `Hub`.
- **Command bodies.** Some are already in `internal/ops`, built for the t10 module: dataset build, the generators (seeds, brief, docs), distill, quality run, eval run, and run submit, refresh, cancel and register. They take an `ops.Env` (store, project, `Out io.Writer`, a `Client` builder per role, `Confirm` and `ConfirmRun` callbacks before paid work, `Provider`, `Reviewer`) and the CLI calls them. The rest (exports, backup, validation, gold files, records export and import, the sales commands, recompute, cross-check, agent bulk, round start, resubmit) still live in `cmd/ft/*.go`, mixed with cobra flags and printing.
  - Cost flows through `llm.Client.Record`, and the `llm.Budget` spend limit stops paid work.
  - Long operations take a `context.Context`, but they report no progress beyond their final summary.
- **The store.** SQLite in WAL mode with `busy_timeout(5000)`, or Postgres in the module. The CLI and the server already open the same store concurrently. It already has a `jobs` table in both dialects:
  - The log is kept on the job row, the newest 5,000 lines.
  - A partial unique index allows one queued or running job per lock key.
  - The states are `queued`, `running`, `awaiting_confirmation`, `succeeded`, `failed`, `cancelled` and `interrupted`.
  - Store methods create, claim, heartbeat, report progress, finish, cancel and sweep jobs.
- **Jobs in the module.** `tunemodule.Worker` runs queued jobs:
  - It runs one at a time, because operations work relative to the project's folder and the worker changes directory into it.
  - It heartbeats every 10 s, stops a job when someone cancels it, and marks jobs whose heartbeat is older than 60 s as `interrupted`.
  - Its job kinds (`JobKinds`: inputs with defaults, checks, lock keys) cover import, the generators, distill, quality run, dataset build, run submit, refresh and cancel, and evaluation.
  - Paid jobs confirm in two passes. The first pass stops at the first cost and waits as `awaiting_confirmation` with its estimate. The confirmation is an HMAC token over the job, its inputs and its estimate, valid for 15 minutes.

## Goals / Non-Goals

**Goals:**
- Close the request-forgery holes before adding any new action.
- One implementation per operation, used by both the CLI and the app, with CLI output unchanged.
- Jobs that survive inspection: who started them, with what inputs, what they cost and how they ended.

**Non-Goals:**
- Making the app safe to expose beyond localhost (no TLS, no logins).
- A general task queue or scheduler, or retries. A failed job is restarted by hand.
- Moving commands that the app doesn't expose into `internal/ops`.
- A second jobs table, runner or confirmation scheme beside the module's.
- Rewriting the existing review pages beyond adding the CSRF token.

## Decisions

### 1. One guard in front of everything

**Decision.** A `reviewapp.Guard` middleware wraps the handler that `review serve` listens with, whether that is the Hub or the legacy server, so every path including `/static/` goes through it. Per request, it:
1. Checks that the Host is a loopback name with the serving port; otherwise it answers 421. It gets the port from the listener, so tests on `:0` work.
2. On POST, requires the CSRF token, which is generated once per process with 32 random bytes from `crypto/rand` and compared in constant time.
3. Refuses a POST whose `Origin` is present but isn't `http://<Host>`.
4. For routes registered as "paid" (decision 7), also requires `Sec-Fetch-Site: same-origin`.

**Delivering the token.** A template func `{{csrf}}` emits the hidden input. The layout sets `hx-headers='{"X-CSRF-Token": …}'` on `<body>`, so htmx requests carry it too. A test parses every template and fails on any `method="post"` form without `{{csrf}}`.

**Alternatives.**
- Double-submit cookie: it adds cookie handling for no gain on one origin.
- `SameSite` cookies: the app has no cookies to protect.
- Checking only `Sec-Fetch-Site` everywhere: older browsers and scripts don't send it, which would break the existing review actions for no gain.

### 2. Operators come from `ft.yaml` and are checked per project

**Decision.** `operators:` is parsed with `reviewers:`, and the store has `SetOperators` and `CanOperate(author)`, like `SetReviewers` and `CanReview`. Each project server works out once per request whether the serving name is an operator. Two things use that answer:
- an `opsOnly` handler wrapper, which answers 403 with the explanation;
- templates, which hide operator buttons when it is false.

Read-only pages need only the existing reviewer-or-reader access.

**Alternative.** A server-wide `--operator` flag. It was rejected because it would ignore the per-project config that already governs reviewers.

### 3. `internal/ops`: keep its shape, add progress, move the rest

**Decision.** Keep `ops.Env` as it is and extend it instead of introducing a separate reporter:
- **`Env.Progress func(done, total int)`**, optional (nil does nothing). The generators, quality run, eval run, cross-check and agent bulk call it once per item.
- **Cancellation.** Operations check `ctx.Done()` between items and return what they made so far, as the spend limit already does. That is what cancelling a job hooks into.
- **Output.** `Env.Out` keeps receiving what the CLI prints today; existing CLI tests pin that output. A job sends `Out` to its log.
- **Cost** keeps flowing through the clients' `Record` hook. A job adds it up for its cost so far.
- **Confirmation** stays the `Confirm` and `ConfirmRun` callbacks. The CLI answers with its terminal prompt. A job answers with its estimate pass (decision 6).

Then move the remaining exposed command bodies into `ops` one group at a time, with the CLI calling them:
- data: export, backup, validate, gold export and check, records export and import, registry add;
- sales: world, pack check, intents, and eval recompute;
- job kinds: cross-check, agent bulk, round start, resubmit.

**Alternatives.**
- A `Reporter` interface with a returned `Estimate`, as first planned. It would mean reshaping the operations the module already calls, for no gain over `Out`, `Progress` and the callbacks.
- Shell out to `bin/ft` with `--yes` and parse its output. It was rejected: there would be two ways to break, flags could be injected, there would be no typed results for pages, and it would depend on the binary sitting next to the server.

### 4. One jobs package for the app, the CLI and the module

**Decision.** Use the existing `jobs` table, so there is no new migration and no separate log table. Move the job machinery out of `tunemodule` into a shared `internal/jobs`, with no change in behaviour:
- **Job kinds.** `JobKinds` with their inputs, defaults, checks and `lockFor`.
- **The runner core.** Claim a job, heartbeat and check for cancel, run the kind's operation in the project's folder with an `ops.Env`, the estimate pass, and finishing with the right state.
- **What the core needs** comes from a small `Projects` interface: a job's project folder, its settings, and where its provider files go. The module implements it over its artifact volume and tenant rows. `review serve` implements it over the workspace's project folders and `ft.yaml`.
- **What stays in `tunemodule`:** follow-up jobs, model probes, readiness, and polling unfinished runs. They sit on top of the shared core.

The job kinds the module doesn't have yet are added to the shared table: `quality.cross-check`, `agent.bulk`, `round.start` and `run.resubmit`. Lock keys:
- `run:<id>` for the run kinds and evaluation (today's `kind:<run>` keys become per-run where two kinds touch one run)
- `dataset:<version>` for exports
- `quality:<project>`, shared by `quality.run` and `quality.cross-check`
- `generate:<world>` for generation from one world
- `round:<taskset>` for rounds

Kinds with no natural target, such as `agent.bulk` and `source.distill`, use `<kind>:<project>`.

**Running locally.** `review serve` runs one runner over all the projects it serves:
- **One job at a time per process.** Operations change into the project's folder; the others wait as `queued`.
- **Interrupted jobs.** It sweeps stale jobs (heartbeat older than 60 s) when it starts and periodically, so jobs left by a dead server or CLI become `interrupted`. Opening the jobs list sweeps too.
- **Shutdown.** It requests cancellation and waits up to 10 s. A job still running is left for the next sweep to mark `interrupted`.

**Alternatives.**
- A new `internal/jobs` runner with its own table changes (migration 8, a `job_log` table, 2 at once), as first planned. It would duplicate what the module runs in production, and the CLI and the module would disagree about one table.
- Running jobs concurrently in one process. That needs operations that don't depend on the working directory, which is a larger change for little gain locally.

### 5. CLI commands record jobs too

**Decision.**
- **Opening the job.** The commands that map to job kinds create their job row directly as `running`, through a new store method that takes the same lock. The worker is `cli:<host>:<pid>`, and the job is started by `FT_REVIEWER` or the OS user. There's no new `origin` column: the worker prefix says where a job ran.
- **While it runs.** The command heartbeats, stops when `cancel_requested` is set, and writes its output to the job's log while still printing it.
- **Conflicts.** A conflicting job, from the app or another terminal, is refused with the running job's id and who started it.
- **`ft job list|show|cancel`** reads and writes the same table. `list` sweeps stale jobs first.

### 6. Two-step confirmation: the existing estimate pass

**Decision.** Reuse the module's two-pass flow, moved into `internal/jobs` so the app and the module share one implementation:
1. **Start.** Starting a paid job creates it, and the runner runs it until its first `Confirm` or `ConfirmRun`. There it stops, spending nothing, and waits as `awaiting_confirmation` with its estimate and spend limit.
2. **The confirm page** shows the estimate and the limit, with a token. The token is an HMAC-SHA256 over the job id, the hash of its inputs, the estimate and the estimate's time.
3. **Confirming** requires the token to match, the estimate to be less than 15 minutes old, and the submitted inputs to equal the job's. It moves the job back to `queued` with its estimate confirmed. That makes the token single-use: the job is no longer waiting.
4. **The confirmed pass** may spend up to the estimate, within the limit. If the estimate grew, it fails and asks for a new one.

If the submitted inputs differ, the confirmation is refused and an estimate job is started for the new inputs. The HMAC key is random per process unless `TUNE_SESSION_KEY` is set, so a token from another server process is refused.

Fake jobs skip the estimate pass: nothing they do costs money. `--fake` on `review serve` forces every job to run fake, and the form says so.

**Alternative.** A stateless token carrying the canonical inputs, estimate, limit, expiry and a nonce, as first planned. It would mean a second scheme beside the module's, plus a used-nonce set. The job row already holds the estimate and the state that makes the token single-use.

### 7. Routes and pages

- **Read-only, per project:**
  - `runs`, `runs/{id}` (manifest, eval results, extraction per-pack table, gate rules)
  - `registry`, `registry/{run}` (lineage), `registry/promoted`, `datasets/{v}/runs`
  - `sales/intents`, `sales/packs`, `sales/worlds`, `sales/worlds/{id}?as_of=`
  - `datasets/{v}/validate`, `gold`, `gold/{file}/check`
  - `rounds` (exists), `jobs`, `jobs/{id}`
- **Operator actions.** POSTs under `ops/…`, registered through a helper that marks them `opsOnly` and, for job kinds that can spend, `paid`. Job forms start jobs through `internal/jobs` (decisions 4 and 6). The registry of routes is a table, so a test asserts that every paid kind is behind both wrappers.
- **The world browser.** It calls `sales.TakeSnapshot`, the same snapshot the sandbox serves, and renders it. It does not reimplement filtering.
- **Uploads.** These are `multipart/form-data` capped at 64 MB, written to `data/uploads/<sha256>.<ext>`. Provenance names that path and hash. The app never accepts a file-system path from a form.
- **Job pages.** They refresh progress and the log tail with htmx polling every 2 s while the job is running. The job pages need no WebSocket.

### 8. What stays CLI-only

`project migrate` and `data restore` work on the store the server holds open, or create stores at arbitrary paths. `registry check` is a CI guard over files. `agent mcp` is stdio, and `review serve` and `completion` are about the terminal itself. `docs/web-operations.md` holds the full command map, and a test compares it with the cobra command tree, so a new command can't go unmapped.

## As built: changes from this plan

The implementation differs from the decisions above in these ways, all approved.

**Jobs package (decisions 4 and 5)**
1. **No `Projects` interface.** `internal/jobs` holds the shared machinery: `Kind`, lock keys, the runner core, the gate and `Confirm`. The module keeps its own kind table on top of it. The local kinds (`LocalKinds`) and `LocalRunner` live in `internal/jobs`, and `review serve` gives them a project folder and its settings directly.
2. **`run.refresh` keeps its own lock** (`run.refresh:<id>`), not `run:<id>`. It only reads the provider's status, and the module queues a run's evaluation from inside its refresh job, so sharing `run:<id>` would block that evaluation. `evaluation.run`, `run.cancel` and `run.resubmit` share `run:<id>`.
3. **The module's behaviour changed slightly:** evaluations are locked per run; the progress line format is the shared one; and the lock-conflict message is the shared wording, naming the running job and who started it.
4. **One module test line changed.** `TestProgressIsAWholeLine` reads the last line through `Last()`, because the log writer moved into `internal/jobs`.
5. **`ft run status` is not recorded as a job.** It is a read the CLI does on demand; `run.refresh` is the job form of it.
6. **The gate decision saves its checks.** The evaluation's gate result now stores the rule checks with the verdict, so the registry and run pages show which rules passed instead of only the reasons.

**Confirmation (decision 6)**

7. **Fake jobs and runs.** A fake job skips the estimate pass. A run job skips `ConfirmRun` only when its provider is `fake`. A real provider still asks to confirm even under `--fake`, because submitting a run is not faked.

**Routes and pages (decision 7)**

8. **Job forms are at `/start/{kind}`**, with confirm and cancel at `/jobs/{id}/confirm` and `/jobs/{id}/cancel`. A start route under `/jobs/` clashed with `/jobs/{id}/…` in the ServeMux.
9. **Every job start needs `Sec-Fetch-Site: same-origin`**, including `run.refresh` and `run.cancel`, which cost nothing (`jobs.Free`). One rule for all starts is simpler to test than a per-kind exception.
10. **A job form checks only that a world name is well-formed.** A world that doesn't exist makes the job fail when it runs, not on submit.
11. **The guard caps every POST body** at 64 MB plus 1 MB of form overhead and parses multipart forms with 8 MB of memory. An oversized upload gets 413 from the guard, before any handler reads it. Without this, reading the CSRF token from a multipart form read the whole body with no limit.
12. **The review app's datasets folder** now defaults to the project's `datasets/` when the server has a project folder. Before, it was relative to the working directory. `ft review serve` always set it, so only tests were affected.

**CLI-only commands (decision 8)**

13. **More commands stay CLI-only than listed in decision 8**, each with its reason in `docs/web-operations.md`. They include `ft source generate docs` (no job form), `ft agent suggest-guideline` and `ft eval feedback`. `TestWebOperationsMap` keeps the map complete.

## Risks / Trade-offs

- **[Moving the worker out of `tunemodule`]** The module runs it in production. → Move it with no change in behaviour, in one task, before adding kinds or the local runner. The module's tests stay green unchanged.
- **[Large refactor of `cmd/ft`]** The ops refactor can regress CLI behaviour. → Move one command group at a time. Existing CLI tests and the end-to-end tests stay green after each move, and output-pinning tests are added before moving any group that lacks one.
- **[Long jobs in the server process]** Ctrl-C on `review serve` kills running jobs. → Graceful shutdown requests cancellation and waits up to 10 s. Whatever is still running is marked `interrupted` by the next sweep, and the shutdown message lists the running jobs.
- **[One job at a time]** A long generation holds up a quick eval in another project. → The jobs list shows what is queued and behind what. Parallel jobs are left until operations stop depending on the working directory.
- **[SQLite write contention]** Two jobs and reviewers write the same store. → WAL and `busy_timeout` already apply. Jobs write in per-item transactions, and the log writes are batched every second.
- **[Same-machine attackers]** Another local user or process can still read the token from a page fetched over loopback. → This is out of scope, as before. The docs say the app trusts the machine.
- **[Browsers without `Sec-Fetch-Site`]** Paid actions don't work in them. → All current Chrome, Firefox and Safari versions send the header. The refusal message says to use the CLI instead.

## Migration Plan

1. Ship the guard and CSRF on their own first. Open tabs need a reload, and the 403 page says so.
2. No store migration: the `jobs` table already exists. From this change on, the CLI and the app create job rows in it, and older binaries ignore it.
3. `operators:` is optional. Until a project lists operators, the app behaves as today plus the read-only pages.
4. Rollback means the previous binary. Job rows stay in the store, unused.

## Open Questions

- Whether a workspace-level jobs page across projects is worth it. Per-project pages are enough to start, and a hub page can come later without changing the table.
- Whether `review serve` should poll unfinished River runs between jobs, as the module's worker does. Until then, `run.refresh` is a job an operator starts, and `ft run status` still works.
