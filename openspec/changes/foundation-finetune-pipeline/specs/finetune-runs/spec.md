# Spec Delta

## Purpose

Defines a fine-tuning run as one declarative config, submits it with cost guardrails, follows it to completion, and records everything needed to reproduce it.

## ADDED Requirements

### Requirement: Declarative run config
A run SHALL be fully defined by one config file: provider, base model, method, hyperparameters, dataset version, eval suite, gate rule, spend cap, and seed.

#### Scenario: Invalid config
- **WHEN** a config is missing a required field or has a value of the wrong type
- **THEN** the run is rejected before any network call, naming each invalid field

### Requirement: Provider-neutral hyperparameters
Run configs SHALL use provider-neutral hyperparameter names, and SHALL allow provider-specific settings only under a separate provider options section.

#### Scenario: Neutral name mapped
- **WHEN** a config sets learning rate and epochs under their neutral names
- **THEN** the job is submitted with the provider's equivalent parameters

### Requirement: Cost guardrail
Before submitting, the system SHALL estimate the job's cost and SHALL refuse to submit when the estimate exceeds the spend cap or is unavailable without explicit override.

#### Scenario: Estimate over cap
- **WHEN** the estimated cost exceeds the config's spend cap
- **THEN** no job is submitted and the estimate and cap are shown

### Requirement: Explicit submit confirmation
The system SHALL require explicit confirmation, interactively or by flag, before submitting a billed job.

#### Scenario: No confirmation
- **WHEN** a submit runs non-interactively without the confirmation flag
- **THEN** no job is submitted and the command explains how to confirm

### Requirement: Run manifest
At submit time the system SHALL write a manifest with the resolved config, dataset version hash, adapter version, provider job id, and timestamps.

#### Scenario: Reproduce a run
- **WHEN** a user resubmits from an earlier run's manifest
- **THEN** the new job uses the same config, dataset version, and seed

### Requirement: Idempotent submission
The system SHALL identify a run by the hash of its manifest inputs and SHALL NOT start a second billed job for inputs that already have an active or succeeded job.

#### Scenario: Accidental double submit
- **WHEN** an identical config and dataset version are submitted twice
- **THEN** the second submit reports the existing job instead of creating a new one

### Requirement: Run monitoring and cancellation
The system SHALL let a user check a run's status and cancel it, and SHALL record the final status in the manifest.

#### Scenario: Cancel running job
- **WHEN** a user cancels a running job
- **THEN** the provider job is cancelled and the run's final status is cancelled
