# Spec Delta

## Purpose

Keeps a durable, version-controlled record of every fine-tuning run, the data it used, how it scored, and where its resulting model lives.

## ADDED Requirements

### Requirement: Run record
The system SHALL keep one record per run with its manifest, final status, evaluation results, gate decision, result type, and resulting model identifier or artifact location.

#### Scenario: Completed run recorded
- **WHEN** a run finishes and is evaluated
- **THEN** its record contains all of these fields

### Requirement: Lineage query
The system SHALL let a user find the dataset version, config, and provider job behind any registered model, and all runs that used a given dataset version.

#### Scenario: Trace a model
- **WHEN** a user looks up a registered model identifier
- **THEN** the system shows its run, config, dataset version, and provider job id

### Requirement: Promoted model listing
The system SHALL list models whose gate decision is promote, with their key metrics.

#### Scenario: List promoted
- **WHEN** a user lists promoted models
- **THEN** only promoted models appear, each with its metrics and result type

### Requirement: Secret-free records
Registry records SHALL contain no credentials and SHALL be safe to commit to version control.

#### Scenario: Commit registry
- **WHEN** the registry is committed
- **THEN** no file in it contains an API key or token value
