# Spec Delta

## Purpose

Gets candidate training records into the curation store, by importing existing material or generating new examples with a model, and records where every record came from.

## ADDED Requirements

### Requirement: Import from existing sources
The system SHALL import candidate records from JSONL, CSV, and chat-transcript files using a declared field mapping, adding each record to the curation store in the draft state.

#### Scenario: CSV import
- **WHEN** a user imports a CSV with a mapping from columns to user and assistant messages
- **THEN** each row becomes a draft record and rows that cannot be mapped are reported with their line numbers

### Requirement: Synthetic generation from seeds
The system SHALL generate new candidate records from expert-written seed examples and a generation prompt using a configured model, adding them as drafts.

#### Scenario: Expand seed set
- **WHEN** a user asks for 200 records generated from 20 seed examples
- **THEN** up to 200 draft records are added, each linked to the seeds and prompt that produced it

### Requirement: Generation from documents
The system SHALL generate candidate question-and-answer records grounded in user-supplied documents, linking each record to the document passage it was drawn from.

#### Scenario: Grounded record
- **WHEN** records are generated from a policy document
- **THEN** each record stores the source document and passage so a reviewer can check the answer against it

### Requirement: Distillation from a stronger model
The system SHALL produce assistant responses for existing prompts using a configured teacher model, marking those responses as model-generated.

#### Scenario: Fill missing answers
- **WHEN** a set of draft records has prompts but no assistant responses
- **THEN** the teacher model's responses are added and marked with the teacher model name

### Requirement: Record provenance
Every record SHALL carry provenance: its origin (import, synthetic, document, distilled, or manual), source reference, generating model and prompt when applicable, and creation time.

#### Scenario: Provenance shown
- **WHEN** a reviewer opens any record
- **THEN** its provenance is visible

### Requirement: Generation cost limit
Generation jobs SHALL show an estimated cost before running and SHALL stop when a configured spend limit is reached, keeping records generated so far.

#### Scenario: Limit reached
- **WHEN** a generation job reaches its spend limit
- **THEN** it stops, keeps the records already created, and reports how many were produced
