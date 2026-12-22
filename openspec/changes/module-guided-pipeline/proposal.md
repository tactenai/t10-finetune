# Proposal

## Why

The t10 module can take a project from data to a judged model, but only if the person knows about 15 steps across six pages and starts each one by hand. Approving records, or finishing a run, changes nothing visible until someone starts the next job. New projects add friction: the admin who made one isn't a member and can't upload, blank projects have no run settings, and a small dataset is found to have no test examples only when evaluation fails, after training was paid for. The module is meant to be the platform's seamless fine-tuning component, so the path should lead the person through.

## What Changes

- **Project overview page.** Each project gets a home page, `/t/{tenant}/p/{project}`. It shows the stages in order: Data, Check, Review, Dataset, Train, Evaluate. Each stage shows what it holds and how it stands, and the page names the one next step, with its button. Deploy is shown as a later stage, not yet available. Project names on Projects link to it.
- **Free checks after every import and generation.** When an import or a generation job adds drafts, the module queues the free quality checks (no judge) on them, so clean drafts reach review without anyone starting a job. The paid judge is still started by a person.
- **Evaluation queued when a run finishes.** When a fine-tuning run succeeds, the module queues its evaluation. Evaluation costs money, so the job waits with its estimate, and the person who started the run is notified to confirm it. It isn't queued when the dataset has no test examples, and the page says why.
- **The creator is a member.** The admin who makes a project becomes its reviewer and operator. They can change that on Members.
- **Blank projects get starter run settings.** The blank template gains `example-fake` (no keys, no cost) and `example-river` run settings, as order-management has. This changes what `ft project new blank` writes too.
- **Datasets say what they need.** The build form shows how many examples each split should get, from the approved records and the ratios. It warns, before building, when the test split is likely to be empty or too small to judge.

Out of scope: deployment, which needs a decision on where models run and support in the gateway; calling models through the gateway, which needs the foundation; running the paid judge automatically.

## Capabilities

### New Capabilities
- `module-project-overview`: a project's home page, showing its stages and the next step.
- `module-pipeline-automation`: jobs the module queues by itself (checks after drafts arrive, evaluation after a run) and how people are told.
- `module-project-setup`: what a new project starts with: its members and its run settings.

### Modified Capabilities
None in `openspec/specs/`, which is empty. This builds on capabilities from unarchived changes without changing their requirements: job forms and dataset building (`module-operator-pages`), and imports and generation (`module-data-without-files`). The build form's warning only adds information.

## Impact

- **Code:**
  - `internal/tunemodule`: an overview page and its route, the follow-up jobs in the worker after a job finishes and when a run's status changes, members at creation, and the build form's expected counts.
  - `templates/blank`: two run settings files and a general sanity set for evaluation.
- **Behaviour change:** after an import or generation, a quality job appears in the project's Jobs list without anyone starting it. The project's audit shows it as started by the module on behalf of the person whose job led to it.
- **API:** `POST /v1/projects` adds the creator to the project's reviewers and operators. Other members are unchanged.
- **Docs:** `docs/t10-module.md`, plus a note in `docs/projects.md` that blank projects have run settings.
