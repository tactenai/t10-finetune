# Tasks

## 1. Project setup

- [x] 1.1 Make `createProject` add the creator as reviewer and operator (Set up and `POST /v1/projects`), leaving it empty for a service caller; verify tests that an admin who made a project can upload, start a job and approve without Members, that Members lists them, and that removing themselves works; update the Set up section of `docs/t10-module.md`
- [x] 1.2 Add `example-fake.yaml` and `example-river.yaml` to `templates/blank/configs` (judge and exact match, with the general sanity set copied to `configs/eval/sanity.jsonl`, since a run requires one); verify the template tests pass, and that a module test takes a blank project from approved records through a fake run to a succeeded evaluation; note it in the templates table of `docs/projects.md`

## 2. Stage model and overview

- [x] 2.1 Use the store's existing `StateCounts` (no new `CountByState` needed) and add `projectStage` (stages, the next step in the spec's order, unfinished jobs, a waiting confirmation first for its confirmer); verify table tests for each step in the order, for an operator and for a reviewer, and that the counts match on Postgres
- [x] 2.2 Rewrite `nextSteps` on empty lists on top of `projectStage`; verify `TestEmptyListsSayWhatToDoNext` still passes unchanged
- [x] 2.3 Add the overview page (`GET /t/{tenant}/p/{project}`), Overview first in the project links, and project names on Projects linking to it, in both languages, with Deploy shown as not available yet; verify tests for the middle-of-the-project scenario, the reviewer seeing who acts, unfinished jobs listed, Chinese labels, and the page using `NeedSee`; document it in `docs/t10-module.md`

## 3. Follow-up jobs

- [x] 3.1 Add the nullable `after` column to `jobs` (migration, store, API's job view) and show "queued after job …" on Jobs and the job page; verify the migration runs on an existing database and the job page links back
- [x] 3.2 Queue `quality.run {no_judge: true}` after an import or generation that created drafts, for its starter, skipping when nothing was created or a quality job is queued or running; verify tests for import then checks reaching review, an import that added nothing, two generations close together giving one quality job, and no model call
- [x] 3.3 Queue `evaluation.run` when a run moves to succeeded, in `run.refresh` and `RefreshRuns`, for the run's starter, skipping when an evaluation exists or is unfinished, and when the dataset has no test examples (noted in the log, and shown on the run page); verify tests that a fake run's evaluation waits with a notification for its starter, that a restart's refresh queues no second one, and that an empty test split queues none and the run page says why
- [x] 3.4 Document the follow-ups in `docs/t10-module.md`: what is queued and when, that it's free or waits for confirmation, and how to cancel; verify the doc names each kind the code queues

## 4. Dataset size

- [x] 4.1 Show expected split counts on the build form, and the warning below 5 expected test examples with the suggested number of approved records; mark versions with an empty test split on Datasets; verify tests for 12 approved records at 80/10/10 (warning, 50 suggested), 200 records (no warning), and an empty-test version marked but still offering Fine-tune on it

## 5. Whole path

- [x] 5.1 Add an end-to-end module test: a blank project made by an admin, data pasted, checks running by themselves, approval, a build, a fake run whose evaluation is queued by itself and confirmed, with the overview's next step checked at each stage; verify it passes on Postgres and the full suite passes
- [ ] 5.2 Rebuild the image, run it in the scratch t10 project (`make up`, `make smoke`), and follow the path from the overview in a browser; verify smoke passes and each stage's next step leads to the following stage
