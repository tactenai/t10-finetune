# Design

## Context

- **The app today.** `ft review serve` builds one `reviewapp.Server` per project and mounts them in a `Hub` at `/p/<name>/`; a legacy single-project layout gets one server at `/`.
  - Pages are server-rendered `html/template` with htmx. Most actions are plain `<form method="post">`, about 20 of them across the templates.
  - Reviewer identity is the single name the process was started with (`FT_REVIEWER`). It is checked against each project's `reviewers:`.
- **The current guard.** `Server.ServeHTTP` refuses a POST only when an `Origin` header is present and differs from `r.Host`. A POST with no `Origin` passes. A rebinding page passes too, because its Origin and Host are both the attacker's name. There is no Host check, and no check at the `Hub`.
- **Command bodies.** They live in `cmd/ft/*.go` and mix work with cobra flags, `fmt.Fprintf(a.out, …)` and the terminal prompt in `confirmCost`.
  - Provider clients come from `cmd/ft.Config.client(role, fake, spendLimit)`.
  - The `llm.Budget` spend limit and `recordCalls` already stop paid work and log every call.
  - Long operations take a `context.Context`, but they report no progress beyond their final summary.
- **The store.** SQLite in WAL mode with `busy_timeout(5000)`. Migrations are an ordered list (7 so far). The CLI and the server already open the same store concurrently.

## Goals / Non-Goals

**Goals:**
- Close the request-forgery holes before adding any new action.
- One implementation per operation, used by both the CLI and the app, with CLI output unchanged.
- Jobs that survive inspection: who started them, with what inputs, what they cost and how they ended.

**Non-Goals:**
- Making the app safe to expose beyond localhost (no TLS, no logins).
- A general task queue or scheduler, or retries. A failed job is restarted by hand.
- Moving commands that the app doesn't expose into `internal/ops`.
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

**Decision.** `operators:` is parsed with `reviewers:`, and the store gets `SetOperators` and `IsOperator(name)`, like `SetReviewers`. Each project server works out once per request whether the serving name is an operator. Two things use that answer:
- an `opsOnly` handler wrapper, which answers 403 with the explanation;
- templates, which hide operator buttons when it is false.

Read-only pages need only the existing reviewer-or-reader access.

**Alternative.** A server-wide `--operator` flag. It was rejected because it would ignore the per-project config that already governs reviewers.

### 3. `internal/ops`: typed operations, a reporter, no I/O policy

**Decision.** Each exposed command becomes a function shaped like this:

```go
func BuildDataset(ctx context.Context, env *Env, in BuildInput, rep Reporter) (*BuildResult, error)
```

- **`Env`** holds the project: its directory, store, loaded config, author, and a `fake` switch.
- **`Reporter`** has `Logf`, `Progress(done, total)` and `Cost(usd)`.
- **The CLI's reporter** prints exactly what the command prints today; existing CLI tests pin that output. The command keeps its flags and its final printing of the result.
- **The job runner's reporter** writes to the job row.

Moves along with the operations:
- `cmd/ft.Config` and its provider-client builders move to `ops.Config`, with a type alias left in `cmd/ft`.
- `confirmCost` splits in two: `ops` returns an `Estimate`, and the terminal prompt stays in `cmd/ft`.

Operations check `ctx.Done()` between items. That is what cancellation hooks into.

**Alternative.** Shell out to `bin/ft` with `--yes` and parse its output. It was rejected: there would be two ways to break, flags could be injected, there would be no typed results for pages, and it would depend on the binary sitting next to the server.

### 4. Jobs live in the project store

**Decision.** Migration 8 adds this table:

```
jobs(id TEXT PK, kind, inputs JSON, author, origin ('app'|'cli'), lock_key,
     state, progress_done, progress_total, cost_usd, result JSON, error,
     cancel_requested INT, heartbeat_at, created_at, started_at, ended_at)
CREATE UNIQUE INDEX jobs_running_lock ON jobs(lock_key) WHERE state IN ('queued','running');
```

plus a `job_log(job_id, seq, at, line)` table capped at 5,000 lines per job, with the tail kept.

- **Conflicts.** The partial unique index is the conflict check, so the CLI and the app can't race past each other. Lock keys:
  - `world:<id>`
  - `run:<id>`
  - `dataset:<version>` (exports)
  - `quality:<project>`, shared by `quality run` and `cross-check`
  - `generate:<world>`
  - `round:<taskset>`

  Jobs with no natural target, such as `agent bulk` and `distill`, use `kind:<project>`.
- **Liveness and interruption.** The process running a job updates `heartbeat_at` every 5 s. When the app starts, and whenever someone opens the jobs list, any `running` or `queued` job whose heartbeat is older than 30 s is set to `interrupted`. That covers both the CLI and the server dying, without needing PIDs.
- **Cancelling.** It sets `cancel_requested`. The running process polls that flag with its heartbeat and cancels its context. This is why the app can cancel a CLI job and the reverse.
- **Running.** Up to two jobs run at once per server; more wait as `queued`. Jobs run on goroutines in the server process.

**Alternatives.**
- A separate jobs database: it would break the one-store-per-project rule and the backups.
- In-memory jobs only: the CLI couldn't see them, and nothing would be left after a restart.

### 5. CLI commands record jobs too

**Decision.** The commands that map to job kinds open a job row with `origin: cli` and author `FT_REVIEWER` or the OS user. They take the lock and heartbeat like the server does, and their reporter writes the log while still printing. That gives one lock for both, and the jobs page shows everything.

`ft job list|show|cancel` reads and writes the same table.

### 6. Two-step confirmation with an HMAC token

**Decision.**
- **The estimate step.** A POST to `…/ops/<kind>/estimate` validates the inputs, then calls the operation's `Estimate`, the same code the CLI uses. The page shows the estimate, the spend limit (the form's value, or the default from `ft.yaml`) and a confirm form.
- **The token.** It is `base64(payload) "." HMAC-SHA256(processKey, payload)`, where the payload is the canonical JSON of the kind, the normalized inputs, the estimate, the limit, an expiry 15 minutes ahead and a random nonce.
- **The confirm step.** A POST to `…/ops/<kind>/start` re-normalizes the submitted inputs and requires them to equal the payload's. The token must not be expired, and its nonce must not be in the process's used-nonce set. Only then does the job start, with the payload's limit as its `llm.Budget`.

Fake jobs skip the estimate step. `--fake` on `review serve` forces every job to run fake, and the form says so.

**Alternative.** Server-side pending-estimate rows. They would need cleanup and survive restarts for no gain. The HMAC key dies with the process, which is the intended expiry.

### 7. Routes and pages

- **Read-only, per project:**
  - `runs`, `runs/{id}` (manifest, eval results, extraction per-pack table, gate rules)
  - `registry`, `registry/{run}` (lineage), `registry/promoted`, `datasets/{v}/runs`
  - `sales/intents`, `sales/packs`, `sales/worlds`, `sales/worlds/{id}?as_of=`
  - `datasets/{v}/validate`, `gold`, `gold/{file}/check`
  - `rounds` (exists), `jobs`, `jobs/{id}`
- **Operator actions.** POSTs under `ops/…`, registered through a helper that marks them `opsOnly` and, for job kinds that can spend, `paid`. The registry of routes is a table, so a test asserts that every paid kind is behind both wrappers.
- **The world browser.** It calls `sales.TakeSnapshot`, the same snapshot the sandbox serves, and renders it. It does not reimplement filtering.
- **Uploads.** These are `multipart/form-data` capped at 64 MB, written to `data/uploads/<sha256>.<ext>`. Provenance names that path and hash. The app never accepts a file-system path from a form.
- **Job pages.** They refresh progress and the log tail with htmx polling every 2 s while the job is running. The job pages need no WebSocket.

### 8. What stays CLI-only

`project migrate` and `data restore` work on the store the server holds open, or create stores at arbitrary paths. `registry check` is a CI guard over files. `agent mcp` is stdio, and `review serve` and `completion` are about the terminal itself. `docs/web-operations.md` holds the full command map, and a test compares it with the cobra command tree, so a new command can't go unmapped.

## Risks / Trade-offs

- **[Large refactor of `cmd/ft`]** The ops refactor can regress CLI behaviour. → Move one command group at a time. Existing CLI tests and the end-to-end tests stay green after each move, and output-pinning tests are added before moving any group that lacks one.
- **[Long jobs in the server process]** Ctrl-C on `review serve` kills running jobs. → Graceful shutdown requests cancellation and waits up to 10 s. Whatever is still running is marked `interrupted` on the next start, and the shutdown message lists the running jobs.
- **[SQLite write contention]** Two jobs and reviewers write the same store. → WAL and `busy_timeout` already apply. Jobs write in per-item transactions, and the log writes are batched every second.
- **[Same-machine attackers]** Another local user or process can still read the token from a page fetched over loopback. → This is out of scope, as before. The docs say the app trusts the machine.
- **[Browsers without `Sec-Fetch-Site`]** Paid actions don't work in them. → All current Chrome, Firefox and Safari versions send the header. The refusal message says to use the CLI instead.

## Migration Plan

1. Ship the guard and CSRF on their own first. Open tabs need a reload, and the 403 page says so.
2. Store migration 8 is additive: the CLI and the app create job rows from then on, and older binaries ignore the table. The downgrade helper's migration list gets entry 8.
3. `operators:` is optional. Until a project lists operators, the app behaves as today plus the read-only pages.
4. Rollback means the previous binary. Job rows stay in the store, unused.

## Open Questions

- Whether a workspace-level jobs page across projects is worth it. Per-project pages are enough to start, and a hub page can come later without changing the table.
- The default number of concurrent jobs (2) may need tuning once real River generation runs. It's a constant for now.
