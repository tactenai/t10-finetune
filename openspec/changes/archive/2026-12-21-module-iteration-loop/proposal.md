# Proposal

## Why

The overview now leads a project from data to its first verdict, then stops. A rejected model is a dead end: the page shows the verdict and nothing about what to change. If someone adds data and builds a new dataset version, the next step still points at the old evaluation instead of training on the new version. Nothing shows whether the second run beat the first. Two other gaps waste effort before that point. A project with 12 approved records is told to build a dataset whose test split will be too small to judge. A real run, or a real evaluation, can be started when the deployment has no model access or no River key: the person finds out only when the job fails. Model deployment stays out of scope, by the user's decision (2026-12-21). This change makes the stages before it a loop: data, train, evaluate, improve, train again.

## What Changes

- **After a verdict, the next step says what to do.**
  - **Rejected:** the overview names the categories where the tuned model did worst, from the evaluation's saved answers. It links to those answers, worst first, and offers adding records in the weakest category (generate from a brief, with the category filled in) or reviewing the approved records in it.
  - **Passed (promoted):** the overview says the run passed and deployment isn't available yet. It offers adding data and training again to improve further.
- **A newer dataset version leads to training again.** When the newest dataset version is newer than the one the latest run trained on, the next step offers fine-tuning on it with the latest run's settings, filled in on the form.
- **Runs compared, per project.** A new project page lists the project's runs side by side, newest first: dataset version and its split counts, base model, settings, status, verdict, and each test metric's tuned-minus-base change, with the sanity checks. It marks whether each evaluated run did better or worse than the one before it, and says that each run is measured on its own version's test split. The overview's Evaluate stage and each evaluation page link to it.
- **Too little data suggests adding data first.** When the approved records would give fewer than 5 test examples at the default shares (below 50 at 80/10/10), the dataset step's main button becomes adding data: generate from a brief, paste or import. Building anyway stays offered next to it.
- **What a paid step needs, known before starting.**
  - The worker checks model access (the gateway, or a direct endpoint) when it starts and every 10 minutes. It records only whether access works: available, refused, unreachable or not configured, never a key.
  - Job forms that call a model without the dry run (the judge in quality, generation, evaluation) say when model access isn't available. Starting such a job is then refused, naming what to set or suggesting the dry run, instead of failing after confirmation.
  - The overview's Train stage and the Fine-tune form say when a training provider can't be used, naming the missing settings, as the run settings page already does.
  - When model access isn't available, the module doesn't queue a real evaluation by itself. It says why in the log and on the overview.

Out of scope: deployment, fixing the gateway's refusal of module tokens (upstream; direct mode is the workaround), per-example editing of the test set, and choosing hyperparameters automatically.

## Capabilities

### New Capabilities
- `module-iteration-guidance`: what the overview's next step offers after a verdict, after a newer dataset version, and when data is too little.
- `module-run-comparison`: the per-project page comparing runs and their evaluations.
- `module-readiness`: knowing, before a paid step starts, whether model access and the training provider can be used, and acting on it.

### Modified Capabilities
None in `openspec/specs/`, which is empty. This extends behaviour from unarchived changes without contradicting them:
- The next-step order in `module-project-overview` (`module-guided-pipeline`) gains steps after a verdict and for too little data.
- The evaluation follow-up in `module-pipeline-automation` gains a skip when model access isn't available.
- Provider readiness from `module-operator-pages` is shown in more places.

## Impact

- **Code:**
  - `internal/tunemodule`:
    - the next-step logic in `stage.go`
    - a comparison page and its route
    - a per-category breakdown of an evaluation's saved outputs
    - a model access probe in the worker, recorded beside `.providers.json`
    - readiness notices on forms and the overview
    - refusals in job input checks
    - the evaluation follow-up
  - `internal/llm`: a probe that asks the configured endpoint for its model list.
- **Behaviour change:** jobs that would call a model without the dry run are refused at start when the worker has found model access refused or unconfigured. When access is unknown (no worker has checked yet), they're allowed, as today.
- **API:** `POST /v1/projects/{project}/jobs` can answer `invalid_params` naming `fake` when model access isn't available. A new read-only page; no new API.
- **Docs:** `docs/t10-module.md` (the loop after a verdict, the comparison page, readiness and what to set).
