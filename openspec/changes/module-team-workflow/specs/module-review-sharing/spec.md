# Spec Delta

## Purpose

Shares a project's waiting records out among its reviewers, so two reviewers don't open the same records.

## ADDED Requirements

### Requirement: Waiting records are shared out among reviewers
When a project has more than one reviewer, each record waiting for review SHALL belong to exactly one of them, the same one every time, independent of the order of the reviewer list. Adding or removing a reviewer SHALL move only that reviewer's records. Records in other states SHALL NOT be shared out.

#### Scenario: Stable and even
- **WHEN** 3,000 records are shared out among three reviewers
- **THEN** each gets roughly a third, and the same records each time

#### Scenario: A reviewer is added
- **WHEN** a third reviewer joins two
- **THEN** only records that move to the new reviewer change hands

### Requirement: A reviewer works through their own share
The review queue and *Start reviewing* SHALL show a sharing reviewer their own share, saying how many wait in all, with a way to show everyone's. When their share is done, the queue SHALL say how many wait in other reviewers' shares. The overview's review step and the bell SHALL give each reviewer's share.

#### Scenario: Two reviewers
- **WHEN** usr_r, one of two reviewers, opens the queue
- **THEN** it lists only usr_r's share of the waiting records, says "your share of N waiting", and offers *Show everyone's*

#### Scenario: Start reviewing
- **WHEN** usr_r presses *Start reviewing*
- **THEN** the first record opened is in usr_r's share
