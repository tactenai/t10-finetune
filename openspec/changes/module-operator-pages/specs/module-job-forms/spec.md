# Spec Delta

## Purpose

Lets operators start each kind of job in the t10 app from a form that offers the project's own data, and limits job inputs to ones that can't reach outside the project.

## ADDED Requirements

### Requirement: Only a kind's own inputs are accepted
Starting a job in the module SHALL accept only the input fields that job's kind offers in the module. Any other field SHALL be refused, naming it, and no job SHALL be created. This applies equally to the pages, the API and the ontology's actions.

#### Scenario: Unknown field
- **WHEN** an operator posts a dataset build with the field `sede`
- **THEN** the answer is `400 invalid_params` naming `sede`, and no job exists

#### Scenario: Job queued before the upgrade
- **GIVEN** a job with a refused field was queued before this rule existed
- **WHEN** a worker takes it
- **THEN** the job fails, naming the field, without reading a file or calling a provider

### Requirement: Job inputs cannot reach outside the project
A job's inputs SHALL name project data by upload, record, dataset version, run or run settings name, never by file path. A reference to something outside the operator's tenant and project SHALL be answered as not found.

#### Scenario: Path to another tenant's file
- **WHEN** an operator posts a document generation job with `paths` holding `../../ten_other/secret/notes.md`
- **THEN** it is refused, and the file is never read

#### Scenario: Run settings by path
- **WHEN** an operator names the run settings `../../../ten_other/sales/configs/a.yaml`
- **THEN** it is refused as not found

#### Scenario: Another project's upload
- **WHEN** an operator starts an import with an upload's ID from a project they don't operate
- **THEN** it is refused as not found

### Requirement: Job inputs cannot direct the worker's keys
A job's inputs SHALL NOT name an endpoint, a served model or an environment variable. An evaluation SHALL call only the endpoint and key that the run's provider gave or the deployment configures.

#### Scenario: Key sent to a chosen address
- **WHEN** an operator posts an evaluation with `endpoint` set to their own server and `key_env` set to `RIVER_API_KEY`
- **THEN** it is refused, and that server receives no request

### Requirement: A form for each kind of job
The Jobs page SHALL offer operators a form for each kind of job they can start, with labels in English and Chinese, the kind's default values, and choices drawn from the project. It SHALL NOT ask for JSON.

#### Scenario: Build a dataset
- **WHEN** an operator opens the form to build a dataset
- **THEN** it shows the number of approved records and the train, validation and test shares, filled with the defaults

#### Scenario: Generate from seeds
- **WHEN** an operator picks approved records of one category as seeds and asks for 50 drafts
- **THEN** the job uses exactly those records as seeds

#### Scenario: Nothing to choose from
- **WHEN** an operator opens the evaluation form in a project with no finished run
- **THEN** the form says a finished run is needed and can't be submitted

#### Scenario: Reader
- **WHEN** a person who doesn't operate the project opens its Jobs page
- **THEN** they see the jobs and no form

### Requirement: Invalid forms keep what was entered
A form with invalid values SHALL be shown again with each problem beside its field and the other values kept, and no job SHALL be created.

#### Scenario: Shares that don't add up
- **WHEN** an operator submits a build with shares of 0.8, 0.1 and 0.2
- **THEN** the form says they must add up to 1 and keeps the three values

### Requirement: Actions where the data is
A dataset version's row SHALL offer operators "Fine-tune on it", and a run's page SHALL offer "Evaluate" once it has succeeded and "Cancel" while it is unfinished. Each SHALL open or start the job with that dataset version or run already chosen.

#### Scenario: Evaluate from the run
- **WHEN** an operator presses Evaluate on a succeeded run's page
- **THEN** the job evaluates that run

#### Scenario: Unfinished run
- **WHEN** an operator opens a run that is still training
- **THEN** Cancel is offered and Evaluate is not
