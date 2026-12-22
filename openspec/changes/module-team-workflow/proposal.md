# Proposal

## Why

The module took one person from data to a judged model, but fine-tuning is a team's work: reviewers, operators and whoever pays. A review of the pages against that purpose found people weren't told when work waited for them, couldn't see what the project had spent, opened the same records as each other, lost their way between a project's pages, and typed categories inconsistently. Some steps were also wrong: edits to approved records didn't lead to a new dataset version, and a failed run was hidden. This change records what was built to close those gaps (committed as cba8941, 4b229ff and 49bce11).

## What Changes

- The overview finds what changed since the newest dataset version by each approved record's revision (new, edited, no longer approved), says when the newest run failed or was cancelled, and says any operator can confirm an estimate that waits for someone else.
- Workbench's bell tells reviewers of records waiting for review, and a project's reviewers and operators of failed or cancelled runs and of each verdict.
- A Spending card shows model-call costs by job and by person, training as runs estimated it, and the per-job limit; dry runs aren't counted.
- With more than one reviewer, waiting records are shared out among them; each sees their share, with everyone's a click away.
- A project's pages share tabs with the current one marked, mark Projects in the menu, and results pages carry the tabs and the project's name. Job pages link to what the job made, the tenant Jobs page shows what is going and what waits for you, and pages name people.
- Category fields suggest the categories the project's records use.
- The worker's free model-access probe can be turned off, leaving only real calls to decide.

## Capabilities

### New Capabilities

- `module-team-notifications`: what the bell tells each member of a project's team.
- `module-spending`: what a project has spent, as its overview shows it.
- `module-review-sharing`: sharing waiting records out among a project's reviewers.
- `module-project-navigation`: getting around a project's pages and jobs, and naming people on them.
- `module-category-suggestions`: suggesting a project's own categories wherever one is typed.

### Modified Capabilities

- `module-iteration-guidance`: the rebuild step compares records exactly; failed runs and waiting estimates get their own wording.
- `module-readiness`: the probe can be turned off.

## Impact

`internal/tunemodule` (overview, notifier, layout, jobs, spend, uploads and job forms), `internal/reviewapp` (queue sharing), `internal/curation` (queries for approved revisions, waiting records, categories, record IDs and job spend), `internal/catalog` (a run's finish time in its index), `internal/llm` (probe record origin), and `docs/t10-module.md`. No migrations; no API changes beyond the bell's new notification kinds.
