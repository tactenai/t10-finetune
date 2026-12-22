# Spec Delta

## Purpose

Shows a project's team what the project has spent on model calls and training, so costs don't surprise it.

## ADDED Requirements

### Requirement: The overview shows what model calls cost
The project overview SHALL show what its jobs' model calls cost in the last 30 days and in all, broken down by job and by the person who started them. Jobs that cost nothing SHALL NOT be listed, and dry runs SHALL NOT be counted.

#### Scenario: Two paid jobs and a dry run
- **WHEN** a brief generation cost $0.25, an evaluation $0.50, and a dry run reported $9
- **THEN** the overview shows $0.75 in the last 30 days and in all, lists both paid jobs and their starters, and doesn't list the dry run

### Requirement: Training and the limit are shown apart
The spending card SHALL show training as the estimates of runs on real providers, saying the provider bills it, and SHALL state the project's per-job spend limit or that there is none.

#### Scenario: A project with a limit
- **WHEN** the project's per-job limit is $5
- **THEN** the card says each job may spend at most $5.00 and asks to confirm its estimate before spending
