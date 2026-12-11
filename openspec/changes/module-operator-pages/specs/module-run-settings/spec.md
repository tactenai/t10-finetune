# Spec Delta

## Purpose

Lets a project's operators and administrators see and change what a fine-tuning run and the project's model calls use, in the app, and ties a started run to exactly what was confirmed.

## ADDED Requirements

### Requirement: Run settings in the app
A project's members SHALL be able to see its run settings, and its operators SHALL be able to create, copy, edit and delete them. Settings the project's template provided SHALL appear there too.

#### Scenario: Copy and change
- **WHEN** an operator copies `example-river`, names it `returns-v2` and sets 3 epochs
- **THEN** `returns-v2` can be chosen when starting a run, and `example-river` is unchanged

#### Scenario: Reader
- **WHEN** a reviewer who isn't an operator opens run settings
- **THEN** they see the values and can't change them

### Requirement: Run settings are valid when saved
Run settings SHALL be saved only when they pass the same checks as the CLI's run configs. Every problem SHALL be shown beside its field in one go.

#### Scenario: Two problems
- **WHEN** an operator saves settings with no spend cap and 200 epochs
- **THEN** nothing is saved, and both fields show their problem

#### Scenario: File outside the project
- **WHEN** an operator gives an evaluation file that isn't in the project
- **THEN** nothing is saved, and the field says the file isn't in the project

### Requirement: Nothing is lost on save
Saving from the form SHALL keep settings the form doesn't show. If someone else changed the same settings since the form was opened, the save SHALL be refused and say so.

#### Scenario: Field the form doesn't show
- **GIVEN** run settings with a provider option the form has no field for
- **WHEN** an operator changes the epochs and saves
- **THEN** that provider option is still there

#### Scenario: Two editors
- **WHEN** two operators open the same settings and both save
- **THEN** the second save is refused, and the first one's values are kept

### Requirement: A run trains what was confirmed
Starting a run SHALL fix its settings and its dataset version when the job is created. The estimate, the confirmation and the run SHALL all use those.

#### Scenario: Newer dataset after the estimate
- **GIVEN** a run started with the latest dataset version, waiting for its estimate to be confirmed
- **WHEN** a newer version is built and the operator then confirms
- **THEN** the run trains on the version its estimate was for

#### Scenario: Settings edited after the estimate
- **WHEN** the run settings are edited between the estimate and the confirmation
- **THEN** the run uses the settings as they were when it was started

### Requirement: Model settings
A project's administrators SHALL be able to set, for generation, judging and the review agent, the model, its prices, its maximum tokens, its temperature and its spend limit per job. Operators SHALL see them read-only. The page SHALL NOT show or accept a key or an environment variable's name.

#### Scenario: Set the judge
- **WHEN** an administrator sets the judge's model and a spend limit of $5
- **THEN** the next quality job uses that model and shows $5 as its limit

#### Scenario: Operator raises a limit
- **WHEN** an operator who isn't an administrator posts a higher spend limit
- **THEN** it is refused and the limit is unchanged

### Requirement: Whether a provider can be used
Run settings SHALL say whether their provider is ready to use, without showing any key, and starting a run on one that isn't SHALL say what is missing.

#### Scenario: River without a price
- **GIVEN** River has a key but no training price set
- **WHEN** an operator opens settings that use River
- **THEN** the page says the training price is missing and that an administrator of the deployment sets it
