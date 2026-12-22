# Design

## Context

See proposal.md for why. What shapes the approach:

- **The worker runs jobs in `Worker.run`** and records how each ended (`FinishJob`). Paid steps go through `Env.Confirm`. A job without a confirmed estimate stops at its first cost and waits (`AwaitConfirmation`). Its starter sees it in `AwaitingJobs` notifications.
- **Run status changes in two places.** The `run.refresh` job, and `Worker.RefreshRuns`, which polls unfinished runs after a restart. Both rewrite `runs/<id>/manifest.json`, and the index is updated after each job.
- **Quality skips the judge when `no_judge` is set.** It then calls no model and asks no confirmation (`ops.Quality`).
- **Evaluation fails on an empty test split** (`ops/eval.go`), after the run was trained and paid for. A dataset's manifest has `Counts` per split.
- **`createProject` clears the template's reviewers and operators**, so a new project has no members until Members is saved.
- **The next-step hints on empty lists** (`nextsteps.go`) already work out a project's stage for one kind of result.

## Goals / Non-Goals

**Goals:**
- One place that works out a project's stage and next step, used by the overview and the empty lists.
- Follow-up jobs that behave like jobs a person started: the same checks, locks, confirmation, audit and cancel.

**Non-Goals:**
- A general workflow engine or configurable pipelines. Two fixed follow-ups cover the path.
- Making approvals or the build automatic. Those stay people's decisions.

## Decisions

### 1. One stage model: `projectStage`

`projectStage(ctx, q, sc)` reads, once per page:
- record counts by state
- uploads with no import
- dataset versions with their counts
- runs from the index, with their evaluations
- the project's unfinished jobs

It returns the stages and the next step, following the order in the spec. `nextSteps` on empty lists is rewritten on top of it, so the two can't disagree. Counts come from one grouped query on records (the store's existing `StateCounts`), not from listing records, so the page stays cheap on large projects.

*Alternative: keep the per-list logic and add the overview beside it.* Rejected: two rule sets for "what's next" would drift.

### 2. The overview is the project's home

`GET /t/{tenant}/p/{project}` draws the stages as a row of cards, each with its counts and link, then the next step, then unfinished jobs. Deploy is a greyed card ("not available yet"). The project links already shared by the project pages gain **Overview** first. Projects rows link the name to it. Access is `NeedSee`, like Jobs. Buttons are shown only to people with the role their step needs.

### 3. Follow-ups are queued in the worker when a job ends

After `FinishJob(succeeded)`, `Worker.followUps(ctx, j, result)` decides what comes next:
- `source.import`, `source.generate.seeds`, `source.generate.docs` and `source.generate.brief` with drafts created (the result's `created` count above 0) queue `quality.run {no_judge: true}`.
- `run.refresh`, and `RefreshRuns`, queue `evaluation.run {run_id}` when a run moves to succeeded. The move is detected by comparing the manifest's status before and after refreshing.

Follow-ups are created with `CreateJob` like any other job:
- **Starter:** the starter of the job that led to them, so locks, the project's operator check and notifications apply.
- **Inputs:** checked by the kind's own check first. A refusal is logged on the finished job, not raised.
- **Link:** a new job column `after` (the ID of the job that led to it) is shown on Jobs and on the job's page.

Duplicates are avoided twice over. Before queuing, the worker looks for a queued, running or waiting job of that kind (for evaluation, for that run). Any race with that check is caught by the kind's existing lock (`quality`, `eval`), whose `ErrJobConflict` is treated as already queued.

*Alternative: have the import job call quality itself.* Rejected: one job would do two things, hold two locks, and couldn't be cancelled separately.

*Alternative: queue follow-ups from the HTTP side, when a page sees a finished job.* Rejected: nothing would happen until someone looked.

### 4. Evaluation follow-ups check the test split first

Before queuing an evaluation, the worker reads the run's dataset manifest. With `Counts["test"] == 0` it queues nothing and writes a note to the run's job log. The run page shows "no test examples to evaluate on" from the dataset's counts. The same counts mark the version on Datasets.

### 5. The creator joins in `createProject`

`createProject` sets reviewers and operators to `[creator]` instead of clearing them. The admin page's redirect to Members stays, so the creator can add others. An API caller using a service token has no person to add; then it stays empty, as now.

### 6. Starter run settings for blank

`templates/blank/configs/example-fake.yaml` and `example-river.yaml` copy order-management's, without its order-specific parts:
- **Metrics:** judge and exact match. There's no `mentions_days` regex.
- **Sanity set:** a run's eval config requires one (`eval.sanity_set`), so blank gets a copy of order-management's `configs/eval/sanity.jsonl`. Its 20 checks are general (arithmetic and facts), not about orders.

`TestTemplatesValidate` (the existing template test) covers the files.

### 7. Expected counts on the build form

Expected count for a split = approved × ratio, rounded down. The warning threshold is fewer than 5 expected test examples. The suggested size is ⌈5 / test ratio⌉. The form computes this as it draws, and again on submit when it redraws. The exact counts are known only after the hash split, so the wording says "about".

## Risks / Trade-offs

- [An automatic quality job surprises someone] → It's free, marked as queued after the job that led to it, and cancellable. The docs say so.
- [Evaluation notifications pile up for a person who doesn't want them] → One per run, and it can be cancelled. A run-settings switch to turn it off can come later if asked for.
- [A follow-up fails its input check (for example, the run's settings were deleted)] → The note goes in the finished job's log, and the overview's next step still offers the manual button.
- [Changing what `ft project new blank` writes] → It adds two files and changes nothing existing. Noted in the docs.

## Migration Plan

Add the `after` column to `jobs` in a new migration (nullable). Existing projects keep their members; only new projects get the creator. Rollback: an older image ignores the column, and queued follow-ups run as ordinary jobs.

## Open Questions

- Should a project-level setting turn the automatic evaluation off? Deferred until someone asks; it doesn't change this design.
