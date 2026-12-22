# sales-packs Specification

## Purpose

Lets the pipeline read a sales company's methodology, vocabulary and processes as a versioned pack, so that extraction data, label checks and evaluation are driven by the pack rather than by C74111 written into code or prompts.

## Requirements

### Requirement: Packs load from data files
The system SHALL load a company pack from a YAML file with an id, a version, vocabulary, stages, roles, person fields, dimensions with rubrics, markers with criteria, and action types, and SHALL refuse a pack that is missing any of these or repeats an id within a section.

#### Scenario: Valid pack
- **WHEN** `ft sales pack check configs/packs/c74111.yaml` runs on the shipped C74111 pack
- **THEN** it reports the pack id and version and counts of stages, roles, dimensions, markers and action types, and exits 0

#### Scenario: Duplicate dimension id
- **WHEN** a pack lists dimension `C2` twice
- **THEN** the check fails naming the section and the duplicate id, and nothing that uses the pack runs

### Requirement: Fixed intents with default risk tiers
The system SHALL define the 12 capture intents of the PRD and a default risk tier for each (write, ask first, always confirm, no write) in code, the same for every pack. A pack SHALL NOT be able to add an intent or lower a tier.

#### Scenario: Pack tries to lower a tier
- **WHEN** a pack sets `StageEvent` to tier `write`
- **THEN** the pack check fails because tiers are not pack settings

#### Scenario: Intents are listed
- **WHEN** a user runs `ft sales intents`
- **THEN** it prints each intent with its default tier and an example utterance

### Requirement: Pack versions are pinned
Every record, gold item and tool set derived from a pack SHALL store the pack id and version it was made under. Changing a pack file without changing its version SHALL be refused when records already reference that version with different content.

#### Scenario: Edited pack, same version
- **WHEN** a dimension rubric changes but the version number stays at 3 and records reference version 3
- **THEN** loading the pack fails, saying the content hash differs from the one recorded for version 3

### Requirement: Criteria can be held out of training data
A pack SHALL be able to mark a marker criterion or a person field as excluded from training data. Generators SHALL NOT produce utterances whose labels use an excluded item, and builds SHALL refuse records whose labels use one.

#### Scenario: Excluded criterion
- **WHEN** criterion `指导目标报价` is marked `exclude_from_training` and a record's label links evidence to it
- **THEN** the record is flagged `excluded_criterion` and a dataset build refuses it

### Requirement: Two shipped packs with one held out
The `sales-extractor` project template SHALL ship the C74111 pack and a second, structurally different synthetic pack (different roles, dimensions and stages). The quality config SHALL name packs held out of training; their records may be used only for evaluation, so a dataset build SHALL leave them out and report how many it left out.

#### Scenario: Held-out pack in a build
- **WHEN** approved extraction records made under the held-out pack are in the store and a dataset build runs
- **THEN** none of them is in the dataset, and the build reports them as left out under `held_out_pack`
