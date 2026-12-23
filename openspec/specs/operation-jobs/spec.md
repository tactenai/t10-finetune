# operation-jobs Specification

## Purpose

Runs paid, provider-backed and long-running operations from the app as recorded jobs that show progress and cost, can be cancelled, never run twice over the same thing, and never spend more than the operator confirmed.

## Requirements

### Requirement: Jobs for long and paid operations
Starting `source generate`, `source distill`, `quality run`, `quality cross-check`, `agent bulk`, `eval run`, `round start`, `run submit`, `run resubmit`, `run cancel` or a run status poll from the app SHALL create a job and return at once. A job SHALL record its kind, inputs, the operator who started it, its state (`queued`, `running`, `succeeded`, `failed`, `cancelled`, `interrupted`), start and end times, progress, cost so far, a result summary and a log.

#### Scenario: Generate as a job
- **WHEN** an operator starts generating 20 extraction records from `train-c74111-1` with `--fake`
- **THEN** a job page opens showing `running` and progress out of 20, and on completion shows `succeeded` with the records created and links to them

### Requirement: Job progress and log
A job's page SHALL refresh progress, cost so far and the log while the job runs. The log SHALL contain what the CLI command would print and SHALL never contain a key value.

#### Scenario: Cost so far
- **WHEN** a River `eval run` job has scored 12 of 40 gold items
- **THEN** its page shows 12/40 and the cost recorded for the calls made so far

### Requirement: Cancelling a job
An operator SHALL be able to cancel a queued or running job. Cancelling SHALL stop it at the next item boundary, keep what it already produced (as the spend limit does), and mark it `cancelled`. Cancelling a `run submit` job after the provider job started SHALL NOT cancel the provider job: the page SHALL offer `run cancel` for that.

#### Scenario: Cancel generation
- **WHEN** an operator cancels a generation job after 7 of 20 records
- **THEN** the 7 records stay as drafts, the job is `cancelled`, and its result says 7 of 20 were made

### Requirement: Conflicting jobs refused
The system SHALL refuse to start a job whose target is already being changed by a running job: two jobs on the same world, the same run, the same dataset version, or two quality runs in one project. The refusal SHALL name the running job. The CLI SHALL check the same table and refuse with the same message.

#### Scenario: Second eval on one run
- **WHEN** an `eval run` job is running for run `r_20261207_a` and an operator starts another for the same run, in the app or with `ft eval run`
- **THEN** it is refused naming the running job and who started it

### Requirement: Interrupted jobs
When the app starts, and periodically while it runs, every job recorded as `running` whose process is gone (its heartbeat is older than the stale time, 60 seconds) SHALL be marked `interrupted` with what it had produced. Interrupted jobs SHALL NOT be resumed automatically; an operator MAY start a new job with the same inputs.

#### Scenario: Server restart mid-job
- **WHEN** the server stops while a generation job is running, and is started again
- **THEN** the job shows `interrupted` with the records made before the stop, and no generation runs until an operator starts one

### Requirement: Two-step cost confirmation
A job that may cost money SHALL start only after the operator has seen its estimate and spend limit and confirmed. The estimate SHALL come with a single-use confirmation token bound to the job, its inputs and its estimate (the spend limit is stored with the estimate), valid for 15 minutes. Confirming with a token that was used, has expired, or doesn't match the submitted inputs SHALL be refused with no job started. The spend limit SHALL stop the job as it does in the CLI.

#### Scenario: Inputs changed after the estimate
- **WHEN** an operator gets an estimate for 20 records, then submits the confirmation with `n` changed to 200
- **THEN** the confirmation is refused and a new estimate is shown for 200

#### Scenario: Fake jobs
- **WHEN** an operator starts a job with the fake provider
- **THEN** no estimate step is shown and the job starts at once with cost 0

### Requirement: Jobs from the CLI
`ft job list`, `ft job show ID` and `ft job cancel ID` SHALL list, show and cancel the project's jobs from the same store. Jobs started by CLI commands SHALL be recorded in the same table, so the app's jobs page shows them.

#### Scenario: CLI job in the app
- **WHEN** an operator runs `ft quality run --fake --yes` in a terminal
- **THEN** the app's jobs page lists it with author from `FT_REVIEWER` or the OS user, its state and its result
