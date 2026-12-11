# Spec Delta

## Purpose

Lets an AI agent take on the repetitive part of fixing and expanding training data by proposing edits that experts accept or reject, so experts direct and judge rather than retype.

## ADDED Requirements

### Requirement: Edit proposals, not direct edits
Every change the agent makes to a record SHALL be stored as a proposal showing a diff against the current revision, and SHALL take effect only when a reviewer accepts it.

#### Scenario: Accept a proposal
- **WHEN** a reviewer accepts an agent proposal
- **THEN** a new revision is created, authored by the agent and accepted by the reviewer

#### Scenario: Stale proposal
- **WHEN** a record was edited after a proposal was made
- **THEN** the proposal is marked stale and cannot be accepted without being regenerated

### Requirement: Agent never approves
The agent SHALL NOT change a record's review state to approved or rejected.

#### Scenario: Agent asked to approve
- **WHEN** a user instructs the agent to approve records
- **THEN** the agent declines and the records' states are unchanged

### Requirement: Single-record assistance
From a record in the review app, a reviewer SHALL be able to give the agent a plain-language instruction (for example, fix tone, correct against the source passage, or shorten) and receive a proposal for that record.

#### Scenario: Fix against source
- **WHEN** a reviewer asks the agent to correct an answer to match its source passage
- **THEN** the agent returns a proposal diff with a short explanation of what it changed

### Requirement: Bulk transformations
A user SHALL be able to give the agent one instruction for a filtered set of records and receive one proposal per affected record, reviewable as a batch with a preview of the first results before the whole set runs.

#### Scenario: Batch review
- **WHEN** the agent proposes changes for 300 records
- **THEN** a reviewer can accept all, reject all, or step through them individually, and nothing changes until they do

### Requirement: Variant generation
A reviewer SHALL be able to ask the agent for new records derived from an approved record (such as rephrasings or harder variants), which enter the store as drafts linked to that record.

#### Scenario: Create variants
- **WHEN** a reviewer requests five variants of an approved record
- **THEN** five draft records are added with provenance pointing to the parent record

### Requirement: Guideline-aware agent
The agent SHALL be given the current reviewer guidelines and recent reviewer corrections on similar records as context, and SHALL be able to suggest guideline additions drawn from repeated corrections.

#### Scenario: Suggest a guideline
- **WHEN** reviewers have made the same kind of correction to many records
- **THEN** the agent can propose a guideline addition, which only takes effect when a user accepts it

### Requirement: Agent access outside the app
The agent operations SHALL also be available from the command line and to external coding agents through a tool interface, with the same proposal-only rules.

#### Scenario: Coding agent proposes edits
- **WHEN** an external agent uses the tool interface to change records
- **THEN** its changes are stored as proposals awaiting review

### Requirement: Agent cost visibility
The system SHALL show the estimated cost before running a bulk agent operation and SHALL record the model and cost of each agent operation.

#### Scenario: Large bulk request
- **WHEN** a user starts a bulk operation over many records
- **THEN** the estimated cost is shown and the user must confirm before it runs
