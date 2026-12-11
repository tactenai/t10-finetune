# Spec Delta

## Purpose

Describes Tacten Tune's records and what may be done to them as a t10 ontology, so Workbench, t10 agents and other apps work on curation data through the same contract as every module.

## ADDED Requirements

### Requirement: Object types
The ontology SHALL declare object types `project`, `record`, `edit` (a proposed edit; modkit names agents' own drafts `proposal`), `guideline`, `dataset` (a frozen dataset version), `run`, `evaluation` and `model` (a registry entry), with links record→project, edit→record, dataset→project, run→dataset, evaluation→run and model→run. Object IDs are `<project>.<id>`. `record` SHALL have `state` as an enum with the store's lifecycle states.

#### Scenario: Descriptor
- **WHEN** a client reads `GET /v1/ontology`
- **THEN** it lists the eight object types, their links and their action types, and passes the contract's descriptor checks

#### Scenario: Lineage through links
- **WHEN** an agent calls `tune_get` on a model
- **THEN** the answer links to its run with the link's total, and the run links on to its dataset and the dataset to its project

### Requirement: Agent tiers
Actions SHALL have these tiers: `record.create_draft` and `guideline.suggest` `undoable`; `record.propose_edit` `propose`; `record.approve`, `record.request_changes`, `record.reject`, `record.edit`, `edit.accept`, `edit.reject`, `guideline.publish`, `dataset.build`, `run.submit`, `run.cancel` and `evaluation.run` `never`. `dataset.build`, `run.submit` and `evaluation.run` SHALL be listed in `restricted`.

#### Scenario: Agent describes the actions
- **WHEN** an agent calls `tune_describe`
- **THEN** it sees `record.create_draft`, `guideline.suggest` and `record.propose_edit`, and none of the `never` actions

#### Scenario: Agent drafts a record
- **WHEN** an agent applies `record.create_draft` through `tune_act`
- **THEN** a draft record is created in state `draft` with the agent as author for the person, it goes through quality checks and review like any draft, and the person can undo it within the undo window

### Requirement: Record lifecycle as transitions
`record.state`'s transitions SHALL be declared from the same review-step table the review actions use (approve, request_changes, reject), and a review action on a record in a state it does not allow SHALL be refused with `wrong_state` and what it needs.

#### Scenario: Approve an approved record
- **WHEN** a reviewer approves a record that is already `approved`
- **THEN** it is refused with 409 `wrong_state`

#### Scenario: Flagged record
- **WHEN** a reviewer approves a record that has unresolved automatic flags
- **THEN** it is refused, naming the flags, as in the CLI

### Requirement: Generated agent tools
The module SHALL offer the generated tools `tune_describe`, `tune_search`, `tune_get`, `tune_links`, `tune_propose`, `tune_activity`, `tune_withdraw` and `tune_act`, each needing its grant action (`tune:read`, `tune:propose` or `tune:act`) in the catalog's `agent` block. It SHALL NOT offer tools that call a model or spend money.

#### Scenario: Agent searches records
- **WHEN** an agent calls `tune_search` for records in project `sales` with state `needs_review` and text `退货`
- **THEN** it gets the matching records the person may see, with a total, marked as data

#### Scenario: Grant without propose
- **WHEN** an agent whose grant holds only `tune:read` calls `tune_propose`
- **THEN** the call is refused with 403, and the same grant may still call `tune_search`

### Requirement: Guidelines in agent answers
A record answer for an agent SHALL include the project's current reviewer guidelines, as `get_record` does over stdio today.

#### Scenario: Agent reads a record
- **WHEN** an agent calls `tune_get` on a record
- **THEN** the answer holds the record's messages, provenance, flags, judge score, pending proposals and the project's current guidelines

### Requirement: Ontology pinned in the pack
`module/ontology.json` SHALL equal the descriptor the code builds, a test SHALL fail when they differ, and a change that removes, retypes or loosens anything SHALL raise the ontology version.

#### Scenario: Code changed without the copy
- **WHEN** an object property is added in code and `module/ontology.json` is not rewritten
- **THEN** the unit tests fail, naming the file and how to rewrite it
