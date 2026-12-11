# Spec Delta

## Purpose

Lets domain experts approve, reject, and correct candidate training records in a local web app, with every decision and edit traceable, so only expert-checked data reaches training.

## ADDED Requirements

### Requirement: Record review states
Each record SHALL be in exactly one state: draft, needs_review, approved, rejected, or needs_changes, and only approved records SHALL be eligible for a training dataset.

#### Scenario: Rejected record excluded
- **WHEN** a dataset version is built
- **THEN** records that are not approved are excluded

### Requirement: Local review app
The system SHALL provide a web app served on the local machine where a reviewer can view a record with its provenance, quality flags, and score, then approve it, reject it with a reason, edit it, or send it back as needs_changes.

#### Scenario: Approve record
- **WHEN** a reviewer approves a record in the app
- **THEN** its state becomes approved and the decision is recorded with the reviewer's name and time

#### Scenario: Reject requires reason
- **WHEN** a reviewer rejects a record without choosing or entering a reason
- **THEN** the rejection is not saved and the app asks for a reason

### Requirement: Inline editing
Reviewers SHALL be able to edit any message in a record directly, and saving an edit SHALL create a new revision while keeping all earlier revisions.

#### Scenario: Correct an answer
- **WHEN** a reviewer edits an assistant response and saves
- **THEN** a new revision is stored, the diff from the previous revision is viewable, and the reviewer is recorded as its author

### Requirement: Prioritized review queue
The review queue SHALL put the records most likely to need human judgment first: low quality scores, rule flags restored by a user, and disagreement between automatic signals, and SHALL support filtering by origin, category, and flag.

#### Scenario: Work the queue
- **WHEN** a reviewer opens the queue with no filter
- **THEN** the lowest-scoring unreviewed records appear first

### Requirement: Audit sampling
The system SHALL draw a configurable random sample of high-scoring records into the queue, so automatic scoring is itself checked by experts.

#### Scenario: Scorer drift caught
- **WHEN** reviewers reject a sampled high-scoring record
- **THEN** the report shows the rejection rate among high-scoring samples

### Requirement: Keyboard-first review
The review app SHALL support keyboard shortcuts for approve, reject, edit, and next record, so a reviewer can process records without using the mouse.

#### Scenario: Rapid approval
- **WHEN** a reviewer presses the approve shortcut
- **THEN** the record is approved and the next record in the queue opens

### Requirement: Reviewer guidelines
The system SHALL keep versioned reviewer guidelines visible in the app, and SHALL record the guidelines version in effect with each review decision.

#### Scenario: Guidelines updated
- **WHEN** the guidelines change after some records were approved
- **THEN** a user can list records approved under the earlier version for re-review

### Requirement: Audit trail
The system SHALL keep a complete, append-only history of every record's revisions and state changes with author (reviewer name or agent), time, and reason.

#### Scenario: Trace a training example
- **WHEN** a user inspects a record in a dataset version
- **THEN** they see its origin, every revision, and who approved it under which guidelines version
