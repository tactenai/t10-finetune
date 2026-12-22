# module-run-comparison Specification

## Purpose

Shows a project's runs side by side, so a person can tell whether adding data or changing settings made the tuned model better.

## Requirements

### Requirement: Runs compared in a project
Each project SHALL have a page listing its runs, newest first, to anyone who can see the project. Each row SHALL show:
- the run, linked to its page
- when it was started
- its dataset version, linked, with the version's train, validation and test counts
- its base model and its settings' name
- its status
- its verdict, linked to the evaluation, or that it hasn't been evaluated

Evaluated rows SHALL also show, for each test metric, the tuned-minus-base change, and the sanity checks' result.

#### Scenario: Two evaluated runs
- **GIVEN** two evaluated runs on different dataset versions
- **WHEN** a reviewer opens the comparison
- **THEN** both rows show their version's counts, their verdicts and each metric's change, newest first

#### Scenario: Unfinished run
- **WHEN** a run is still training
- **THEN** its row shows its status and no metrics

### Requirement: The comparison says what changed
For each evaluated run after the first, the page SHALL mark whether its change on the gate's test metric was higher or lower than the previous evaluated run's. The page SHALL say that each run is measured on its own dataset version's test split, so changes compare runs only roughly, and that the sanity set is the same for every run.

#### Scenario: Improvement
- **WHEN** the newer run's change on the gate metric is +0.10 and the older run's is −0.20
- **THEN** the newer row is marked better than the one before it

### Requirement: The comparison is easy to reach
The overview's Evaluate stage, each evaluation page and the project links SHALL link to the comparison. With no runs, the page SHALL say so and show the project's next step.

#### Scenario: No runs
- **WHEN** someone opens the comparison of a project with no runs
- **THEN** it says there are no runs yet and shows the next step
