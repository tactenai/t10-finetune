# extraction-data Specification

## Purpose

Produces checked, reviewed training examples for the capture extractor: an utterance with its context and the single `propose_mutations` call it should produce, generated synthetically and verified by code before an expert sees it.

## Requirements

### Requirement: Extraction records are sessions
An extraction record SHALL be stored as an agent session with the assembled context as the system message, the utterance with its `recorded_at` as the user message, and exactly one assistant `propose_mutations` call. Its tool set SHALL be derived from the pack version, and its provenance SHALL name the pack, world, snapshot time and scenario.

#### Scenario: Export
- **WHEN** approved extraction records are exported with `--format openai-chat-tools`
- **THEN** each line has the system context, the user utterance and one assistant tool call, with the pack's `propose_mutations` definition in `tools`

### Requirement: Mutations cite evidence and carry no tier
Each proposed mutation SHALL name one intent, its target entities by id, its fields, and an evidence string copied from the utterance. The label SHALL NOT contain a tier, because tiers are applied by code. An ambiguous target SHALL produce one clarifying question instead of a guessed id.

#### Scenario: Label with a tier
- **WHEN** a generated label includes `"tier": "write"` on a mutation
- **THEN** the record is flagged `label_has_tier`

### Requirement: Scenario-first generation
`ft source generate extraction` SHALL choose scenarios from a world snapshot (intents, targets, whether the target is ambiguous, relative date phrase), build each label in code, and ask a teacher model only to write the utterance in a rep's colloquial Chinese and return the evidence span for each mutation.

#### Scenario: Teacher changes the meaning
- **WHEN** the teacher's utterance does not contain the evidence it returned for a mutation
- **THEN** the draft is counted as skipped and not stored

#### Scenario: Dry run
- **WHEN** the command runs with `--fake`
- **THEN** it produces template utterances for every scenario at no cost, with labels that pass the label checks

### Requirement: Teacher-labelled generation
The system SHALL also generate free-form utterances for a snapshot and have a teacher model label them. These records SHALL be marked teacher-labelled in provenance and SHALL pass the same label checks.

#### Scenario: Provenance distinguishes the paths
- **WHEN** a reviewer opens a teacher-labelled record
- **THEN** it shows that the label was written by `teacher:<model>`, not built by code

### Requirement: Label checks before review
Every extraction record SHALL be checked by code before review: known intents; pack ids valid for the pack version; entities exist in the snapshot roster; evidence is an exact substring of the utterance; dates equal the scenario's date resolved against `recorded_at`; at most one question; and a question, not a guess, when the scenario's target is ambiguous. A failing record SHALL be flagged with the check and mutation index and stay out of review.

#### Scenario: Guessed ambiguous person
- **WHEN** the utterance says 张主任, the snapshot has two, and the label assigns one id without a question
- **THEN** the record is flagged `guessed_ambiguous` naming the mutation

#### Scenario: Relative date
- **WHEN** `recorded_at` is 2026-11-18 (Wednesday) and the utterance says 下周二
- **THEN** the check accepts a due date of 2026-11-24 and flags any other date as `wrong_date`

### Requirement: Blind cross-check
For scenario-first records, the system SHALL be able to have a second model extract from the utterance without seeing the label, and SHALL flag records where the result disagrees with the label on intent or target, so reviewers see likely mislabelled or unclear utterances first.

#### Scenario: Disagreement
- **WHEN** the label says `CloseTask` rescheduled and the blind extraction says `LogAction`
- **THEN** the record is flagged `cross_check_disagrees` and sorted to the front of the review queue

### Requirement: Review shows evidence and computed tiers
The review app SHALL show an extraction record as the utterance with each evidence span highlighted, and the mutations as a table with intent, target names, fields and the tier code would apply. Reviewers SHALL correct a label by editing the call's arguments, and the edit SHALL be re-checked before it is saved.

#### Scenario: Reviewer fixes a target
- **WHEN** a reviewer changes a mutation's stakeholder to an id that is not in the snapshot
- **THEN** the edit is refused with `unknown_entity` and the record keeps its previous revision

### Requirement: Chinese quality settings and coverage
The `sales-extractor` project template SHALL ship a quality config for sales data that allows Han script, uses Chinese refusal patterns, bounds utterance length, and sets coverage targets by intent, pack and ambiguity. The quality report SHALL show coverage against those targets.

#### Scenario: Coverage gap
- **WHEN** approved records include no `FactChange` utterances with an ambiguous target and the target is 20
- **THEN** the quality report lists that cell with 0 approved records against its target of 20, marked below target

### Requirement: Per-pack gold sets
`ft data gold export` SHALL write approved extraction records from evaluation worlds as a gold file per pack version, each item with its world snapshot reference, utterance, `recorded_at` and expected mutations or question. Gold files written by experts SHALL be accepted only if every item passes the label checks.

#### Scenario: Expert-written gold item
- **WHEN** an expert adds a gold item whose expected stakeholder id is not in the referenced snapshot
- **THEN** loading the gold file fails naming the item and `unknown_entity`

#### Scenario: Train-world record
- **WHEN** gold export is asked to include a record from a train world
- **THEN** the export refuses it, naming the record and the world

### Requirement: Gold sets are kept out of training
Gold utterances SHALL be included in the contamination check, and a dataset build SHALL refuse a record whose utterance is a near-duplicate of a gold utterance.

#### Scenario: Copied utterance
- **WHEN** a training record's utterance matches a gold utterance above the contamination threshold
- **THEN** the record is flagged `eval_overlap` and a build refuses it

### Requirement: Held-out worlds stay out of training
Worlds SHALL be assigned to train or evaluation. A dataset build SHALL leave out every record from an evaluation world or a held-out pack and report how many it left out, since those records are approved for gold sets and evaluation. Gold items SHALL come only from evaluation worlds.

#### Scenario: Record from an evaluation world
- **WHEN** approved records from world `eval-c74111-1` are in the store and a dataset build runs
- **THEN** none of them is in the dataset, and the build reports them as left out under `eval_world`
