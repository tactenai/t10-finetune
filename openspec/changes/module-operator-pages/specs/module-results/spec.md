# Spec Delta

## Purpose

Shows a project's members what each fine-tuning run produced, whether the tuned model beat its base model, and why the promotion gate decided as it did.

## ADDED Requirements

### Requirement: Evaluations and Models sections
The app SHALL have an Evaluations and a Models section, with English and Chinese labels, in the `records` group for everyone who can open the app. Each SHALL list its items across the projects the person can open, newest first.

#### Scenario: Reviewer opens Evaluations
- **WHEN** a reviewer opens Evaluations
- **THEN** they see each evaluation's project, run, tuned model, verdict and date, only for projects they can open

#### Scenario: Nothing evaluated yet
- **WHEN** no visible project has an evaluation
- **THEN** the page says so and says an operator evaluates a finished run

### Requirement: Evaluation page
An evaluation's page SHALL show the gate's verdict with every reason, and each measure's base and tuned scores, their difference and the number of examples, for the test set and the sanity set. Agent and extraction evaluations SHALL show their own measures.

#### Scenario: Rejected model
- **WHEN** a person opens an evaluation the gate rejected because the sanity score fell too far
- **THEN** the page shows Rejected first, that reason, and the sanity scores behind it

#### Scenario: Held-out packs
- **WHEN** a person opens an extraction evaluation
- **THEN** each pack's scores are listed, and packs held out of training are marked

#### Scenario: Few examples
- **WHEN** an evaluation compared fewer than 30 test examples
- **THEN** the page states the number and says small differences may be chance

### Requirement: Examples behind the scores
The evaluation page SHALL let a person read the saved answers behind a chat evaluation: the question, the expected answer, and the base and tuned answers side by side, starting with those where the tuned model did worse.

#### Scenario: Read the regressions
- **WHEN** a person opens the examples of an evaluation
- **THEN** examples where the tuned model scored below the base come first, 20 to a page

### Requirement: Run page
A run's page SHALL show its status, provider, base model, dataset version, the settings it used, its estimated cost, its provider's message when it failed, and links to its dataset, evaluation and model.

#### Scenario: Failed run
- **WHEN** an operator opens a failed run
- **THEN** the provider's message is shown without opening a log

### Requirement: Model page
A model's page SHALL show its name, its ID at the provider, its base model, the gate's verdict or that it hasn't been evaluated, and where it came from: run, dataset version, number of training records and who approved them.

#### Scenario: Not evaluated
- **WHEN** a person opens a model whose run was never evaluated
- **THEN** it says Not evaluated and doesn't suggest the model passed

### Requirement: Results stay within the project
A run, evaluation or model page SHALL be answered as not found to a person who can't open its project, and its ID SHALL never be used to open anything outside that project.

#### Scenario: Another tenant's run
- **WHEN** a person opens a run ID that exists only in another tenant
- **THEN** the answer is not found

### Requirement: Missing result files
When a result is listed but its files can't be read, its page SHALL show what is known and say the details are unavailable.

#### Scenario: File removed from the volume
- **WHEN** a person opens an evaluation whose results file is gone
- **THEN** the page shows the listed verdict and reasons, and says the detailed scores are unavailable
