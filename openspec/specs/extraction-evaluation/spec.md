# extraction-evaluation Specification

## Purpose

Decides whether a fine-tuned capture extractor is better than its base model by scoring both on per-pack gold sets, in the same context the extractor would get in production, and gates promotion on the measures that matter for ledger writes.

## Requirements

### Requirement: Extraction evaluation mode
A run config SHALL be able to set `eval.mode: extraction` with one or more gold files. `ft eval run` SHALL then evaluate the base and the tuned model on every item of those gold files instead of the dataset's test split, and SHALL still run the sanity set. A config naming a missing gold file, a gold file that fails the label checks, or no gold files SHALL be refused before any model is called.

#### Scenario: Valid config
- **WHEN** a run config sets `eval.mode: extraction` and `eval.extraction.gold: [data/gold/c74111-3.jsonl, data/gold/meddicc-demo-1.jsonl]`, and both files pass `ft data gold check`
- **THEN** `ft eval run` scores both models on every item of both files and on the sanity set

#### Scenario: Bad gold file
- **WHEN** a configured gold file has an item whose expected person is not in its snapshot
- **THEN** `ft eval run` stops before calling any model, naming the file, the item and `unknown_entity`

### Requirement: Gold items are evaluated in their recorded context
For each gold item, the system SHALL assemble the extractor context from the item's world as of its `as_of`, with its scope, through the `sales` sandbox tools, the same way training records were made. Each model SHALL receive that context, the sentence with its `recorded_at`, and the `propose_mutations` tool of the item's pack version, and SHALL be scored on the first `propose_mutations` call it makes.

#### Scenario: Held-out pack tool
- **WHEN** a gold item comes from `meddicc-demo` version 1
- **THEN** the models are offered the `meddicc-demo` v1 `propose_mutations` tool, whose ids are that pack's, and the context shows that pack's dimensions and roles

#### Scenario: No call
- **WHEN** a model answers a gold item in text without calling `propose_mutations`
- **THEN** the item is scored as no call: every expected mutation is missed, and the no-call rate counts it

### Requirement: Mutation accuracy metrics
The system SHALL report for each model, overall and per pack with held-out packs marked: mutation precision, recall and F1, counting a predicted mutation correct only if its intent, deal, person, fields (free-text values excepted) and dates equal an expected mutation's; F1 per intent; and entity, field and date accuracy on predicted mutations whose intent matches an expected one.

#### Scenario: Partly right
- **WHEN** a gold item expects `LogAction` for 张主任 on deal A and `CreateTodo` due 2026-11-24, and the tuned model proposes the `LogAction` correctly and the `CreateTodo` due 2026-11-25
- **THEN** that item contributes one correct and one wrong mutation to precision and recall, and the `CreateTodo` counts against date accuracy

### Requirement: Ambiguity and evidence metrics
The system SHALL report for each model, overall and per pack: on items with an ambiguous name, the share where the model asked one question and named none of the candidates and the share where it guessed; on items without one, the share with an unneeded question; and evidence validity (an exact part of the sentence) and overlap with the expected evidence.

#### Scenario: Asked instead of guessing
- **WHEN** a gold item's sentence names 张主任, who is two people, and the model asks one question and proposes no mutation for either 张主任
- **THEN** the item counts as asked, not guessed

### Requirement: Call validity, tier and exact-match metrics
The system SHALL report for each model, overall and per pack: the shares of items with no call, schema-invalid arguments, unknown entities and a tier in the label; tier agreement between the prediction and the expected label using the tier code would apply in the sandbox's dry run; and whole-label exact match.

#### Scenario: Wrong date is not an exact match
- **WHEN** a prediction equals the expected label except for one due date
- **THEN** the item is not an exact match, and its tiers still agree

### Requirement: Extractor gate on training packs
For extraction mode, the gate SHALL reject the tuned model unless its mutation F1 on the packs that are not held out beats the base model's by at least `min_f1_improvement`, its guessed-when-should-ask rate is at most the base model's plus `max_guess_increase` (default 0), and its invalid-call rate is at most the base model's plus `max_invalid_increase` (default 0). Each condition SHALL be listed in the decision's reasons, met or not, and the sanity-set check SHALL still apply.

#### Scenario: Guessing more
- **WHEN** tuned F1 improves enough but tuned guesses on 30% of ambiguous items against base's 10%
- **THEN** the decision is reject, naming the guessed-when-should-ask rates

### Requirement: Extractor gate on held-out packs
For each held-out pack with gold items, the gate SHALL reject the tuned model if its F1 is below `held_out_floor` or more than `max_held_out_drop` below the base model's. A held-out pack without gold items SHALL be reported as unchecked.

#### Scenario: Better on C74111, worse on the held-out pack
- **WHEN** tuned F1 on `c74111` beats base by 0.20 but tuned F1 on `meddicc-demo` is 0.15 below base, with `max_held_out_drop: 0.05`
- **THEN** the decision is reject, and its reasons name the held-out pack and both F1 values

### Requirement: Gold sets never trained on
Before calling any model, the system SHALL refuse to evaluate a run whose training dataset contains a record from the evaluation world of any configured gold item, or a sentence that is a near-duplicate of a gold sentence, naming the records.

#### Scenario: Contaminated dataset
- **WHEN** the run's dataset version contains a record whose sentence copies a gold item's
- **THEN** `ft eval run` stops, naming the record and the gold item

### Requirement: Packs pinned at evaluation
The system SHALL refuse a gold file whose items name a pack version different from the project's current pack file, or whose pack content hash differs from the one recorded for that version.

#### Scenario: Pack moved on
- **WHEN** the project's `c74111` pack is now version 4 and the gold file holds version 3 items
- **THEN** evaluation stops, saying the gold set must be re-exported or the run evaluated against a version 3 pack

### Requirement: Saved, recomputable, recorded
The system SHALL save each model's raw response and parsed call per gold item under the run, so that `ft eval recompute` rescores without calling any model and gives the same results. The registry record of the run SHALL include the extraction summary (F1 overall and per pack for both models, the guess and invalid-call rates) and the gate decision, and `ft registry lineage` SHALL name the gold files used with their content hashes and item counts.

#### Scenario: Recompute
- **WHEN** `ft eval recompute RUN` runs after an extraction evaluation
- **THEN** it reports the same metrics and decision without any model call

#### Scenario: Lineage
- **WHEN** a reviewer runs `ft registry lineage` on an evaluated extractor run
- **THEN** it shows the gold files with their hashes and item counts, and the per-pack F1 of base and tuned

### Requirement: Offline evaluation
With the fake provider, extraction evaluation SHALL run end to end without keys or cost, using an offline extractor for both models.

#### Scenario: Fake run
- **WHEN** a run trained on the fake provider is evaluated with `--fake`
- **THEN** both models are scored on every gold item by the offline extractor, the results are saved, and the gate rejects because the tuned model does not improve
