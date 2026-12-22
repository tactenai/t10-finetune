# Spec Delta

## Purpose

Makes a new project usable straight away by the person who made it, from any template, and warns about a dataset too small to evaluate before anyone pays to train on it.

## ADDED Requirements

### Requirement: The creator is a member
A project's creator SHALL become one of its reviewers and one of its operators, whether it was made on Set up or with `POST /v1/projects`. Other members SHALL stay as chosen. The creator SHALL be able to remove themselves on Members afterwards.

#### Scenario: Admin makes a project
- **WHEN** a tenant admin makes the project `support` on Set up
- **THEN** they can upload, start jobs and approve records in it without visiting Members, and Members lists them as reviewer and operator

### Requirement: Every template has run settings to start from
The blank template SHALL include run settings `example-fake`, on the offline provider (no keys, no cost), and `example-river`, on River. So a blank project can train and evaluate without writing settings. Projects made earlier SHALL NOT change.

#### Scenario: Blank project trains
- **GIVEN** a blank project with approved records and a dataset version
- **WHEN** an operator opens the fine-tuning form
- **THEN** `example-fake` is offered, and a run with it reaches succeeded and can be evaluated

### Requirement: The build form says what a dataset will hold
The dataset build form SHALL show how many examples each split should get, from the approved records and the chosen ratios, with an expected count for each split. It SHALL warn, without refusing, when the test split is likely to hold fewer than 5 examples: the tuned model then can't be judged on its own test examples. The warning SHALL say how many approved records would be enough at the chosen ratios. Once a version is built, its row on Datasets SHALL mark a version whose test split is empty as unable to be evaluated.

#### Scenario: Small project
- **GIVEN** 12 approved records and the default ratios (80/10/10)
- **WHEN** an operator opens the build form
- **THEN** it shows about 10 train, 1 validation and 1 test example, and warns that at least 50 approved records are needed for 5 test examples at these ratios

#### Scenario: Empty test split
- **WHEN** a built version has no test examples
- **THEN** its row on Datasets says it can't be evaluated, and Fine-tune on it is still offered
