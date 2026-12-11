# Spec Delta

## Purpose

Runs the module's long and paid work (quality passes, generation, dataset builds, fine-tuning runs and evaluations) in a worker service from a Postgres queue, with costs confirmed by a person and model calls through the foundation's gateway.

## ADDED Requirements

### Requirement: Postgres job queue
Operator actions that take more than a few seconds or spend money SHALL be stored as jobs with tenant, project, kind, inputs, starter, state, progress, cost so far and a log. The worker SHALL claim each queued job exactly once, even with several workers.

#### Scenario: Two workers
- **WHEN** two worker replicas poll while one job is queued
- **THEN** exactly one of them runs it

#### Scenario: Conflicting job
- **WHEN** an operator starts a dataset build while another build of the same project is running
- **THEN** the new job is refused, naming the running one

### Requirement: Interrupted jobs are not resumed silently
A job that was running when its worker stopped SHALL be marked `interrupted` when a worker next starts, and SHALL run again only when a person starts it again. A submitted fine-tuning run SHALL keep its provider job ID so polling continues without a second submission.

#### Scenario: Worker restarts during a build
- **WHEN** the worker restarts while a dataset build is running
- **THEN** the job shows `interrupted`, and no partial dataset version is frozen

#### Scenario: Worker restarts after submit
- **WHEN** the worker restarts after a run was submitted to River
- **THEN** the run keeps its River job ID, and status polling resumes without creating another job

### Requirement: Cost confirmed by a person
A paid job SHALL first show its estimate and the project's spend limit; confirming SHALL send back a single-use token bound to the inputs and estimate. The spend limit SHALL stop a running job as in the CLI.

#### Scenario: Inputs changed after the estimate
- **WHEN** an operator confirms a paid job with inputs that differ from the estimated ones
- **THEN** it is refused and a new estimate is shown

### Requirement: Cancel
An operator SHALL be able to cancel a queued or running job; cancelling a running fine-tuning run SHALL cancel it at the provider.

#### Scenario: Cancel a running quality pass
- **WHEN** an operator cancels a running quality job
- **THEN** it stops within 10 seconds, records the cost spent so far, and shows `cancelled`

### Requirement: River in the worker
The worker SHALL run the River provider and the tool-call gate with the Python worker carried in the image. River's files SHALL go to the artifact store or `/tmp`.

#### Scenario: Submit a run on River
- **GIVEN** `RIVER_API_KEY` is set for the worker
- **WHEN** an operator confirms a run with `provider: river`
- **THEN** the worker uploads the dataset, starts the River job and records its ID, with no writable path outside the volume and `/tmp`

### Requirement: Model calls through the gateway
By default, generation, judging, distillation and agent proposals SHALL call models through the foundation's `ai-gateway-llm`, so every call is logged and governed there. A project SHALL be able to name a direct OpenAI-compatible endpoint instead, whose key is a module secret.

#### Scenario: Default model route
- **WHEN** a quality job calls the judge model and no direct endpoint is configured
- **THEN** the call goes to `ai-gateway-llm` with the module's service token and is recorded in the store's `llm_calls` with its cost; when the gateway refuses that token (as the foundation does today), the job fails naming the gateway's answer, and a direct endpoint is the way to run it

#### Scenario: Scripted stack
- **WHEN** the project runs with `SCRIPTED=1`
- **THEN** jobs that need a model use the scripted model through the gateway, and `make smoke` needs no key
