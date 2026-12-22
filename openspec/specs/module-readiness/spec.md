# module-readiness Specification

## Purpose

Tells people, before they start or confirm a paid step, whether the deployment can do it: whether model access works and whether a training provider can be used, so jobs don't fail after confirmation.

## Requirements

### Requirement: The worker finds out whether model access works
The worker SHALL check model access when it starts and every 10 minutes, without a model call that costs money. It SHALL use the endpoint jobs use: the direct endpoint when one is configured, the gateway otherwise. It SHALL record one of four states with the time of the check:
- available
- refused (the endpoint rejected the credentials)
- unreachable
- not configured (no endpoint)

It SHALL record which mode it checked and the names of missing settings, never a credential or an address.

#### Scenario: Gateway refuses the module
- **WHEN** the gateway answers the worker's check with 401
- **THEN** model access is recorded as refused, in gateway mode

#### Scenario: Direct endpoint
- **WHEN** a direct endpoint and its key are configured and the endpoint answers
- **THEN** model access is recorded as available, in direct mode

### Requirement: Jobs that need a model are refused up front when access isn't available
When model access is recorded as refused, unreachable or not configured, the module SHALL refuse to start a job that would call a model without the dry run:
- quality with the judge
- any generation
- evaluation

The refusal SHALL name the `fake` input, say what's wrong, say who sets it (whoever runs the deployment), and suggest the dry run where one exists. The form for such a job SHALL say this before it's submitted. When no check has been recorded yet, such jobs SHALL be allowed. Jobs with the dry run, and quality without the judge, SHALL be allowed whatever the state.

#### Scenario: Evaluation with access refused
- **GIVEN** model access recorded as refused
- **WHEN** an operator starts an evaluation without the dry run
- **THEN** it isn't started, the answer names `fake` and says model access is refused, and the evaluation form said so before

#### Scenario: Not checked yet
- **WHEN** no worker has recorded model access
- **THEN** jobs that need a model are started as before

#### Scenario: Free checks
- **WHEN** model access is refused and an operator starts quality without the judge
- **THEN** it starts

### Requirement: The automatic evaluation waits for model access
When a run that wasn't a dry run succeeds while model access isn't available, the module SHALL NOT queue its evaluation. The run's log SHALL say why. The overview's next step SHALL say the run finished and needs model access to be evaluated. Once access is available, the step SHALL offer evaluating it.

#### Scenario: Run finishes without model access
- **GIVEN** model access recorded as refused
- **WHEN** a River run succeeds
- **THEN** no evaluation is queued, and the overview says model access is needed to evaluate it

### Requirement: Training provider readiness is shown where runs start
The overview's Train stage and the Fine-tune form SHALL say when the provider of the chosen or available run settings can't be used, naming the missing settings and who sets them. Starting a run on it SHALL stay refused, as before.

#### Scenario: River without its key
- **GIVEN** the worker has recorded River as missing RIVER_API_KEY
- **WHEN** an operator opens the Fine-tune form with River run settings chosen
- **THEN** the form says River can't be used yet and names RIVER_API_KEY

### Requirement: The overview shows what the deployment can do
The overview SHALL show model access and each training provider as available or not. For one that isn't, it SHALL show the missing settings' names and who sets them. It SHALL show when that was last checked, or that it hasn't been checked yet.

#### Scenario: Nothing configured
- **WHEN** a person opens the overview on a deployment with no model access and no River key
- **THEN** it shows model access not configured, River missing RIVER_API_KEY, and the fake provider available
