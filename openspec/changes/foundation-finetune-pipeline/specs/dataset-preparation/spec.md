# Spec Delta

## Purpose

Freezes expert-approved records from the curation store into a validated, versioned, provider-neutral dataset with deterministic splits, and exports it to each provider's required format.

## ADDED Requirements

### Requirement: Datasets built from approved records only
The system SHALL build each dataset version as a frozen snapshot of the current revision of approved, non-contaminated records in the curation store.

#### Scenario: Build after review
- **WHEN** a dataset version is built while some records are still in review
- **THEN** only approved records are included and the build reports how many records were left out by state

### Requirement: Canonical dataset format
The system SHALL store training data as JSONL records in a provider-neutral canonical format, each with a unique id, a list of role/content messages, and metadata including provenance and the approved revision id.

#### Scenario: Valid record accepted
- **WHEN** a record has a unique id and at least one user message followed by an assistant message
- **THEN** the record is accepted into the canonical dataset

#### Scenario: Malformed record rejected
- **WHEN** a record lacks an id, has an unknown role, or has empty content
- **THEN** validation fails and reports the record id or line number and the reason

### Requirement: Dataset validation before upload
The system SHALL validate a dataset locally, including schema, duplicate ids, and token-length limits for the target model, before any upload is allowed.

#### Scenario: Over-length example
- **WHEN** a record exceeds the configured maximum token length
- **THEN** validation reports the record and the dataset is not uploaded

### Requirement: Deterministic splits
The system SHALL split a dataset into train, validation, and test sets deterministically from the record id and a seed, so a record's split never changes when records are added.

#### Scenario: Dataset grows
- **WHEN** new records are added and splits are regenerated with the same seed
- **THEN** every pre-existing record remains in its original split

#### Scenario: Cross-split duplicate content
- **WHEN** two records with identical content land in different splits
- **THEN** the system reports the leak

### Requirement: Dataset versioning
The system SHALL identify each dataset version by a content hash, keep it unchanged after build even if records are later edited, and record that hash in every run that uses it.

#### Scenario: Unchanged data
- **WHEN** a dataset is built twice from identical approved revisions and seed
- **THEN** both preparations produce the same version hash

### Requirement: Provider export
The system SHALL export the train and validation splits from canonical format into the format a chosen provider requires, and SHALL never export the test split for training.

#### Scenario: Export for provider
- **WHEN** a dataset version is exported for a provider
- **THEN** the output files conform to that provider's format and contain only train and validation records

### Requirement: Sensitive content check
The system SHALL scan a dataset for likely secrets and personal data before upload and SHALL require explicit confirmation to proceed when matches are found.

#### Scenario: API key in data
- **WHEN** a record contains a string matching a known API key pattern
- **THEN** the upload is blocked until the user explicitly confirms or removes it
