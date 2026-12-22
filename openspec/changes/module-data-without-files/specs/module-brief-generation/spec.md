# Spec Delta

## Purpose

Lets an operator get a project's first training examples from a written description of the assistant they want, without any file or approved records.

## ADDED Requirements

### Requirement: Drafts from a brief
An operator SHALL be able to start a job that writes N draft conversations from a brief: a description of the assistant (required), topics to cover (optional, one per line), example conversations (optional), N, and a category (optional). The job SHALL need no upload and no approved records.

#### Scenario: New project, no data
- **GIVEN** a project with no records and no uploads
- **WHEN** an operator starts a brief job for an order-tracking assistant with topics "late delivery" and "wrong address", asking for 10 drafts, as a dry run
- **THEN** the job creates 10 drafts, 5 written for each topic, and the project's review queue fills once quality has run

### Requirement: Brief drafts are ordinary drafts
Each draft SHALL be a user turn followed by an assistant reply, created as a draft with synthetic origin. Its provenance SHALL name the prompt version and the topic it was written for. Drafts then go through the automatic checks and review like any other draft.

#### Scenario: Provenance names the topic
- **WHEN** a brief job writes a draft for the topic "late delivery"
- **THEN** the draft's provenance shows synthetic origin, the brief prompt's version and "brief: late delivery"

#### Scenario: Reply the model can't use
- **WHEN** the model's reply for one draft isn't a conversation
- **THEN** that draft is skipped and counted in the job's result, and the others are kept

### Requirement: Topics spread the drafts
When topics are given, the drafts SHALL be spread across them in turn, so each topic gets N divided by the number of topics drafts, give or take one. Without topics, every draft SHALL be written from the description alone. Each prompt SHALL tell the model to vary wording and difficulty.

#### Scenario: Uneven split
- **WHEN** 10 drafts are asked for across 3 topics
- **THEN** the topics get 4, 3 and 3 drafts

### Requirement: Example conversations guide the style
Example conversations SHALL be pasted as `User:` and `Assistant:` turns, with conversations separated by a line holding `---`. They SHALL be shown to the model as examples of tone and format. They SHALL NOT become records, and examples that can't be read SHALL be refused, naming the line.

#### Scenario: Examples that don't parse
- **WHEN** an operator gives examples with an `Assistant:` turn and no `User:` turn before it
- **THEN** the form shows the problem beside the examples field, naming the line, and no job is created

### Requirement: A brief job is paid and bounded
A brief job SHALL show its estimate and wait for confirmation before it calls a model, as every paid job does. A dry run's estimate uses a pretend price and nothing is spent. It SHALL stop when the project's spend limit (or a lower `spend_limit` it was given) is reached, keeping the drafts made so far. N SHALL be between 1 and 500. The description SHALL be at most 4,000 characters, the examples at most 8,000 characters, and the topics at most 50 lines of at most 200 characters each.

#### Scenario: Estimate first
- **WHEN** an operator starts a brief job for 50 drafts without the dry run
- **THEN** the job waits with its estimate, and no model is called until the operator confirms

#### Scenario: Too many
- **WHEN** an operator asks for 1,000 drafts
- **THEN** the form says at most 500, beside N, and no job is created

### Requirement: A form for brief jobs
The Jobs page SHALL offer the brief job as a form, in English and Chinese, with the description, topics and examples as multi-line fields and the dry run and spend limit as for every paid job. The form SHALL be usable in a project with no data at all. An empty description SHALL be shown as a problem beside its field.

#### Scenario: Usable on an empty project
- **WHEN** an operator opens the Jobs page of a project with no records and no uploads
- **THEN** "Generate drafts from a brief" is offered and can be used, while the seed and document forms say what they need

### Requirement: The same operation from the CLI
`ft source generate brief` SHALL run the same operation, taking the description from a file or a flag, topics and examples from files, and `-n`, `--category`, `--fake` and `--yes` as the other generators do.

#### Scenario: CLI dry run
- **WHEN** a person runs `ft source generate brief --brief "A returns assistant" -n 3 --fake --yes`
- **THEN** 3 drafts are created in the selected project, and the output gives how many were created and what they cost
