# Proposal

## Why

The review app covers reviewing records, but everything around it (building datasets, generating sales worlds and records, running quality checks, submitting fine-tuning runs, reading eval results and lineage) is CLI-only. Domain experts and the methodology owner who can't use a terminal therefore can't see what a model was judged on or start the next batch, and operators switch between the browser and the terminal for every step. Before the app can do more than approve records, its request guard has to be fixed: it currently lets through any POST that carries no `Origin` header, and a DNS-rebinding page passes because its Origin matches its own Host. Today that risk is "someone could approve records"; with spending actions it would become "someone could spend money".

## What Changes

- **Security first.** The app accepts requests only for a loopback Host (`127.0.0.1`, `localhost`, `[::1]` with the serving port). Every POST carries a per-process CSRF token. Actions that spend money or call a provider also require `Sec-Fetch-Site: same-origin`. This applies to the existing review actions too.
- **Operators.** `ft.yaml` gains `operators:` next to `reviewers:`. Only operators see and use actions that write files, build datasets or start jobs. Reviewers keep exactly what they have today. Every action records who did it.
- **Shared operations layer.** The bodies of the CLI commands that the app exposes move into `internal/ops`: typed inputs and results, with no cobra, no printing and no prompts. The CLI and the HTTP handlers both call it, so every check (pack pins, strict builds, gold contamination, spend limits) exists once. There is no web terminal, and the app never runs `ft` as a subprocess.
- **Read-only pages (any reviewer):** projects, runs (list and status as last polled), registry records with lineage, promoted models, runs per dataset, eval results (chat, rollout and extraction, with per-pack F1, held-out marks and every gate reason), sales intents and tiers, pack check results, a world browser (accounts, deals, people with aliases, collisions, ledger as of a date), rounds, dataset validation, and gold-file checks.
- **Local actions (operators):** build a dataset, export splits, back up the store, export gold sets, generate a sales world, recompute an eval, add or refresh a registry record, import a file (upload), export records to another project and import them, and every generator or check in `--fake` mode.
- **Jobs (operators):** actions that spend money, call a provider or take more than a few seconds run as jobs: `source generate`, `source distill`, `quality run`, `quality cross-check`, `agent bulk`, `eval run`, `round start`, `run submit`, `run resubmit`, `run cancel` and `run status` polling. Each job is stored with its kind, inputs, who started it, state, progress, cost so far and a log. Jobs can be cancelled, a job that conflicts with a running one is refused, and jobs still running when the server stops are marked interrupted on the next start, never resumed silently. The CLI's `ft job list|show|cancel` reads the same table.
- **Cost confirmation in two steps.** A paid action first shows its estimate and spend limit with a single-use token bound to the inputs and the estimate. Confirming sends the token back; changed inputs, a spent token or an expired token are refused. The spend limit stops the job as in the CLI.
- **Keys** come only from the server process's environment. Pages show whether a provider is configured, never a key, and no form accepts one. The sandbox still never receives `RIVER_API_KEY` or `FT_*` variables.
- **Stays CLI-only:** `project migrate`, `data restore`, `registry check`, `agent mcp`, `review serve` and `completion`. The docs say why.
- **Out of scope:** remote access, logins or accounts, multi-machine job queues, and scheduling.

## Capabilities

### New Capabilities
- `review-app-security`: what requests the local app accepts (loopback Host, CSRF token, same-origin requirement for spending actions) and the reviewer and operator roles.
- `web-operations`: the read-only pages and the local operator actions in the app, the shared operations layer they run through, and which commands stay CLI-only.
- `operation-jobs`: jobs for long-running and paid actions (storage, progress, cost, log, cancel, conflicts, interruption), the two-step cost confirmation, and `ft job`.

### Modified Capabilities
None in `openspec/specs/` (no archived specs yet). The review actions from the unarchived `foundation-finetune-pipeline`, `agent-trajectory-training`, `project-workspaces` and `sales-extractor-synthetic-data` changes keep their behaviour; they gain the stricter request checks.

## Impact

- **Code:**
  - `internal/reviewapp`: the guard, new pages and handlers, and a jobs page.
  - `internal/ops` (exists): gains progress reporting, cancellation between items, and the remaining operations moved out of `cmd/ft`.
  - New `internal/jobs`: the job kinds, the runner core and the estimate confirmation, moved out of `tunemodule` so the app, the CLI and the module share them; it gains the kinds the module lacks and a local runner.
  - `internal/curation`: no migration (the `jobs` table exists); a store method to record a job the CLI runs.
  - `internal/tunemodule`: its worker uses `internal/jobs`, with follow-ups, model probes and run polling kept on top.
  - `cmd/ft`: commands become thin wrappers; there is a new `ft job` command, and `review serve` starts the local runner.
- **Config:** `operators:` in each project's `ft.yaml` (optional; when it is missing, nobody can use the operator actions in the app, and the CLI is unchanged).
- **Compatibility:** CLI flags and output stay the same. A browser tab opened before the upgrade needs a reload to get a CSRF token. A client that posts without a token, for example a script, is refused.
- **Docs:** `docs/review.md` gets an operations section, `docs/projects.md` documents `operators:`, and a new `docs/web-operations.md` maps each CLI command to its page or says it is CLI-only.
