# Spec Delta

## Purpose

Moves a project to its next stage without a person starting each job, while keeping people in charge of every paid step and every decision.

## ADDED Requirements

### Requirement: Free checks follow new drafts
When an import or generation job succeeds and adds drafts, the module SHALL queue a quality job without the judge, started on behalf of the person who started the job that added them. It SHALL NOT be queued when no drafts were added, or when a quality job is already queued or running in the project. The finished job's page SHALL link to the quality job.

#### Scenario: Import then checks
- **WHEN** an operator imports a file and the import adds 14 drafts
- **THEN** a quality job without the judge is queued, started on behalf of that operator, and once it runs, the clean drafts wait for review

#### Scenario: Nothing added
- **WHEN** an import adds no records, because every row was skipped
- **THEN** no quality job is queued

#### Scenario: Checks already queued
- **WHEN** a generation finishes while a quality job is queued in the project
- **THEN** no second quality job is queued

### Requirement: Automatic jobs never spend money
A job the module queues by itself SHALL NOT call a paid model without a person's confirmation. Quality jobs it queues SHALL skip the judge. Evaluations it queues SHALL wait for confirmation like any paid job.

#### Scenario: No judge on automatic checks
- **WHEN** the module queues quality after an import
- **THEN** the job's inputs skip the judge, and no model is called

### Requirement: A finished run queues its evaluation
When a run's status becomes succeeded, the module SHALL queue that run's evaluation, started on behalf of the person who started the run, unless the run has an evaluation already or one was ever queued for it (a cancelled or failed one included, so a person's cancel is not overruled; they can start one by hand). A run submitted with the dry-run model SHALL be evaluated with it too. The evaluation SHALL work out its estimate and wait. The person SHALL be notified that it waits for them, with a link to confirm it. If the run's dataset version has no test examples, no evaluation SHALL be queued, and the run's page SHALL say why.

#### Scenario: Run finishes
- **WHEN** a run on the fake provider reaches succeeded
- **THEN** an evaluation job for it waits for confirmation, its starter has a notification linking to it, and nothing is spent until they confirm

#### Scenario: Restarted worker
- **WHEN** the worker restarts and refreshes a run that had already succeeded and has a waiting evaluation
- **THEN** no second evaluation is queued

#### Scenario: Cancelled evaluation
- **WHEN** a person cancels the evaluation the module queued, and the run is refreshed again
- **THEN** no new evaluation is queued

#### Scenario: No test examples
- **WHEN** a run trained on a dataset version with an empty test split succeeds
- **THEN** no evaluation is queued, and the run's page says the dataset has no test examples to evaluate on

### Requirement: Automatic jobs can be told apart
Jobs the module queued by itself SHALL show that on the Jobs list and on their pages ("queued after job …"), and SHALL be cancellable like any job.

#### Scenario: Jobs list
- **WHEN** an operator opens Jobs after an import
- **THEN** the quality job is marked as queued after the import job, with a link to it
