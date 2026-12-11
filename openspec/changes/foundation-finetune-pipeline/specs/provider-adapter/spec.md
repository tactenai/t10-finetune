# Spec Delta

## Purpose

Gives every hosted fine-tuning service the same interface for uploading data, running and monitoring jobs, and retrieving results, so the provider for a run can be changed without changing the rest of the pipeline.

## ADDED Requirements

### Requirement: Uniform provider operations
Every provider adapter SHALL support the same operations: declare capabilities, upload a dataset, create a job, get job status, cancel a job, fetch the result, and estimate cost.

#### Scenario: Swap provider
- **WHEN** a run config changes only its provider field to another supported provider
- **THEN** the pipeline runs end to end without changes outside the config

### Requirement: Capability declaration
Each adapter SHALL declare its supported base models, training methods, and result type (hosted endpoint, adapter weights, or merged weights).

#### Scenario: Unsupported combination
- **WHEN** a run config requests a base model or method the chosen adapter does not declare
- **THEN** the run is rejected before any upload, naming the unsupported item

### Requirement: Normalized job states
The system SHALL map each provider's job states to exactly one of: pending, running, succeeded, failed, cancelled.

#### Scenario: Provider-specific failure
- **WHEN** a provider reports a job error in its own terms
- **THEN** the job status is failed and the provider's original message is preserved

### Requirement: Credential handling
Adapters SHALL read API credentials only from environment variables and SHALL never write them to files, logs, manifests, or the registry.

#### Scenario: Missing credential
- **WHEN** a provider's credential variable is not set
- **THEN** the command fails before any network call, naming the missing variable

#### Scenario: Error output
- **WHEN** a provider request fails and its details are logged
- **THEN** the log contains no credential values

### Requirement: Transient error retry
Adapters SHALL retry transient failures (timeouts, rate limits, 5xx) with backoff, and SHALL NOT retry job creation in a way that could start a duplicate billed job.

#### Scenario: Rate limited while polling
- **WHEN** a status request is rate limited
- **THEN** the adapter retries with backoff and reports status once the request succeeds

### Requirement: Offline fake provider
The system SHALL include a fake provider that runs the full job lifecycle locally without network access or cost, for testing.

#### Scenario: Pipeline test without spend
- **WHEN** a run config selects the fake provider
- **THEN** the run progresses through all states and produces a result without contacting any external service
