# Spec Delta

## Purpose

Grows the training set from the model's own verified work in repeated rounds, with human review on a sample, and keeps reviewers' accept and reject decisions on agent proposals as preference data for later training.

## ADDED Requirements

### Requirement: Sampling round
A user SHALL be able to start a round that runs a chosen model (base or a registered tuned model) on a task set in the sandbox, several attempts per task, under a spend limit. Each attempt SHALL be stored as a draft session with provenance naming the round, model and attempt.

#### Scenario: Run a round
- **WHEN** a user starts a round with 4 attempts on 100 tasks and a $10 limit
- **THEN** up to 400 draft sessions are created, each recording the round id, the model and its attempt number, and the round stops at the spend limit keeping what it made

### Requirement: Keep verified successes
After a round, only sessions that pass every automatic check and their task verifier SHALL enter review. Sessions for tasks without a verifier SHALL NOT be kept automatically.

#### Scenario: Mixed results
- **WHEN** 120 of 400 attempts pass the verifiers and checks
- **THEN** those 120 enter the review queue, and the rest stay as drafts with their failure reasons

### Requirement: Human audit of each round
A configured share of each round's kept sessions, and at least a minimum count, SHALL be put in front of reviewers before any of the round's sessions can be approved in bulk. A reviewer SHALL be able to approve the rest of a round in bulk only after the audit sample has been decided.

#### Scenario: Bulk approval blocked until audit
- **WHEN** a reviewer tries to bulk-approve a round whose audit sample is still pending
- **THEN** the bulk action is refused, showing how many audit sessions are left

#### Scenario: Audit finds problems
- **WHEN** reviewers reject more than the configured share of a round's audit sample
- **THEN** bulk approval for that round stays blocked, and the round report says why

### Requirement: Round lineage
Datasets built after a round, and models trained on them, SHALL record in their lineage which rounds their sessions came from and which model generated each round.

#### Scenario: Trace a model to its rounds
- **WHEN** a user shows the lineage of a model trained on round-2 data
- **THEN** it lists round 2, the model that generated it, the audit reviewers, and the dataset version

### Requirement: Preference pairs from reviewer decisions
The system SHALL export preference pairs: for the same record and base revision, a proposal a reviewer accepted against one a reviewer rejected, with the reviewers and reasons. Pairs SHALL only use records whose current state is approved.

#### Scenario: Export pairs
- **WHEN** a record has one accepted and two rejected proposals against the same revision
- **THEN** the export contains two pairs, each with the shared context, the accepted messages as preferred, and the rejected messages as dispreferred

#### Scenario: Stale proposals excluded
- **WHEN** a rejected proposal was made against an older revision than the accepted one
- **THEN** it isn't paired with the accepted proposal
