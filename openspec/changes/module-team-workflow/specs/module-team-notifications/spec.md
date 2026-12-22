# Spec Delta

## Purpose

Tells each member of a project's team, through Workbench's bell, of the work that waits for them and of results they need to act on.

## ADDED Requirements

### Requirement: Reviewers are told of records waiting for review
The bell SHALL tell each reviewer of a project how many of its records wait for review, leading to the review queue, and SHALL tell them again when the waiting records change. People who don't review the project SHALL NOT be told.

#### Scenario: New records wait
- **WHEN** three records wait for review in a project usr_r reviews
- **THEN** usr_r's bell shows "3 records wait for review in <project>", leading to the review queue

#### Scenario: More arrive after it was seen
- **WHEN** a fourth record joins the waiting ones
- **THEN** a new notification with a different ID says 4 records wait

#### Scenario: An operator who doesn't review
- **WHEN** an operator who isn't a reviewer opens the bell
- **THEN** it doesn't mention the review queue

### Requirement: The team is told of failed runs and verdicts
The bell SHALL tell a project's reviewers and operators, for the last 7 days, of each run that failed or was cancelled at its provider (leading to the run) and of each run's verdict (leading to the evaluation). People outside the project SHALL NOT be told.

#### Scenario: A run fails at its provider
- **WHEN** a run's status becomes failed
- **THEN** the project's reviewers and operators see "Run <id> failed in <project>", leading to the run

#### Scenario: A run is rejected
- **WHEN** a run's evaluation rejects it
- **THEN** the project's reviewers and operators see that it was rejected, with kind `evaluation.reject`, leading to the evaluation

### Requirement: Notifications name jobs readably
Notification titles SHALL name jobs by their titles (such as "Fine-tune"), not their internal kinds, and a succeeded evaluation job SHALL NOT be told on its own, since its verdict is.

#### Scenario: A finished dataset build
- **WHEN** a person's dataset build succeeds
- **THEN** their bell says "Build a dataset version succeeded in <project>"
