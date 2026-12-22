# Spec Delta

## Purpose

Gives each project one page that shows where it stands, from data to a judged model, and the one step to take next.

## ADDED Requirements

### Requirement: A project has an overview page
Each project SHALL have an overview page that anyone who can see the project can open. It SHALL show these stages in order, each with what it holds:
- **Data:** drafts, and uploads not yet imported
- **Check:** drafts the checks held back
- **Review:** records waiting, and records approved
- **Dataset:** the latest version and its split counts
- **Train:** the latest run and its status
- **Evaluate:** the latest verdict

Deploy SHALL be shown as a stage that isn't available yet. The page SHALL be in English and Chinese. Project names on the Projects page SHALL link to it.

#### Scenario: A project in the middle
- **GIVEN** a project with 12 approved records, 19 waiting for review and no dataset version
- **WHEN** a member opens its overview
- **THEN** Review shows 19 waiting and 12 approved, Dataset shows none yet, and the stages after it show nothing yet

### Requirement: The overview names the next step
The overview SHALL name one next step: the earliest stage that needs something. It SHALL show the step's button to people with the right role. Others SHALL see who can take it. The order SHALL be:
1. No data: bring some in.
2. Records waiting: review them.
3. No approved records: wait for review.
4. Approved records but no dataset version: build one.
5. No run settings: create them.
6. A dataset version without a run: fine-tune on it.
7. A run training: show its status.
8. A finished run without an evaluation: evaluate it, or confirm its waiting evaluation.
9. Evaluated: show the verdict.

A job waiting for its estimate to be confirmed SHALL come first for the person who must confirm it.

#### Scenario: Operator after review
- **GIVEN** a project with 30 approved records and no dataset version
- **WHEN** an operator opens the overview
- **THEN** the next step is "Build a dataset version" with a button to the build form

#### Scenario: Reviewer sees who acts
- **GIVEN** the same project
- **WHEN** a reviewer who isn't an operator opens the overview
- **THEN** the next step says an operator builds the dataset, and shows no build button

#### Scenario: Waiting evaluation comes first
- **GIVEN** a finished run whose evaluation waits for its estimate to be confirmed
- **WHEN** the operator who started the run opens the overview
- **THEN** the next step is to confirm the evaluation's estimate, with a link to the job

### Requirement: Unfinished jobs show on the overview
The overview SHALL list the project's queued, running and waiting jobs, each linked to its page, so a person can see that something is already happening before starting it again.

#### Scenario: Checks running
- **WHEN** a quality job queued after an import is still running
- **THEN** the overview lists it under Check, and the next step doesn't offer to start the checks again
