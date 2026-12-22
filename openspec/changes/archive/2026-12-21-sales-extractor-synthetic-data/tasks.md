# Tasks

## 1. Packs, intents and tiers

- [x] 1.1 Create `internal/sales` with typed pack structs parsed strictly from YAML (PRD §3.2.4 sections, `exclude_from_training` on criteria and person fields) and validation for missing sections and duplicate ids; verify table tests for a valid pack, each missing section and a duplicate `C2`
- [x] 1.2 Add the fixed intent table (12 intents, default tiers, example utterance) and reject packs that try to set tiers or intents; verify a test that a pack with a `tiers:` key fails and that `ft sales intents` prints all 12
- [x] 1.3 Write the `sales-extractor` template's `configs/packs/c74111.yaml` from PRD Part 4 (7 Clears with rubrics, 4P1K, `+`/`☆` criteria, ADUR, FORM with `F 家庭` sensitive, 8 actions, stages) and a structurally different `configs/packs/meddicc-demo.yaml`; verify `ft sales pack check` passes on both and reports the counts in the spec scenario
- [x] 1.4 Add store migration 7 (`pack_versions` with content hash) and refuse a changed pack under a recorded version; verify a migration test from v6 that keeps all records and hashes, and a test for the "same version, different content" error
- [x] 1.5 Generate the per-pack-version `propose_mutations` tool definition (enums from the pack, mutation and question shapes, no tier field); verify a test that the C74111 schema accepts a valid call and rejects an unknown dimension id and a `tier` property
- [x] 1.6 Document packs, intents and the label shape in a new `docs/sales.md` (written for a project created with `ft project new sales --template sales-extractor`) (packs and labels sections); verify a doc test that the JSON label example validates against the C74111 tool definition

## 2. Synthetic worlds and snapshots

- [x] 2.1 Add bundled name lists (surnames, given names, titles, Henan institution templates, product lines) and the seeded world generator (accounts, multi-deal accounts, deals with stages and amounts, stakeholders with per-deal roles, aliases, configured ambiguity rates); verify that the same seed gives byte-identical output and that the default world reports at least one surname-and-title collision
- [x] 2.2 Simulate ledger history (meetings, outcomes, dimension facts, reschedules, compensating corrections) with `occurred_at` and `recorded_at`; verify a test that corrections reference the original and no record is ever modified
- [x] 2.3 Implement `Snapshot(world, asOf)` (roster and aliases known by then, deal stages, dimension states, open next steps, recent records, templated deal summaries); verify the spec's "no future facts" scenario and that snapshots are deterministic
- [x] 2.4 Add `ft sales world --pack --seed --split --out` writing `data/worlds/<split>-<pack>-<seed>.json` inside the project with a summary of collisions and counts; verify a CLI test for both packs and both splits
- [x] 2.5 Add the `sales` built-in sandbox (in-process MCP) with `get_today`, `get_deal`, `get_person`, `search_roster`, `search_ledger`, dry-run `propose_mutations` (tier or `unknown_entity` per mutation) and inspect tool `dump_snapshot`; add optional `as_of` to `TaskSpec` and `{as_of}` to external command templates; verify sandbox tests for the dry-run and unknown-entity scenarios and that the snapshot is unchanged after a call
- [x] 2.6 Implement `BuildContext(sandbox, scope)` using only the sandbox tools and rendering the system prompt from the pack slice; verify a golden-file test for one snapshot and a test that an external MCP sandbox serving the same tools produces the same context
- [x] 2.7 Document worlds, snapshots, the sandbox tool contract and context assembly in `docs/sales.md`; verify the documented `ft sales world` command runs in a doc test

## 3. Extraction records and generation

- [x] 3.1 Add optional provenance fields `pack`, `pack_version`, `world`, `as_of`, `scenario` (all `omitempty`) and the extraction session shape (system context, user utterance with `recorded_at`, one `propose_mutations` call); verify existing record hashes are unchanged and an extraction record exports through `openai-chat-tools` with the pack tool definition
- [x] 3.2 Implement scenario sampling from a snapshot (intents weighted by coverage gaps, targets with forced ambiguity, relative date phrases resolved against `recorded_at`, scope) and code-built labels; write each scenario as a `TaskSpec` with verifier `extraction_label`; verify tests for an ambiguous-target scenario producing a question and for `下周二` from 2026-11-18 giving 2026-11-24
- [x] 3.3 Add `ft source generate extraction --world --n` with the teacher prompt (scenario in plain words, vocabulary, rep style card) returning `{utterance, evidence[]}`, batching, spend estimate and skipped counts; `--fake` uses templates; verify with `--fake` that every draft passes the label checks and that a teacher reply whose evidence is not in the utterance is skipped
- [x] 3.4 Add the teacher-labelled path (`--mode teacher-labelled`): free-form utterances, then a labelling call, provenance `teacher:<model>`; verify with the fake teacher that records are marked teacher-labelled and get structure-only checks
- [x] 3.5 Implement the `extraction_label` verifier (schema, intents, pack ids, roster as of T, evidence substring, dates, ≤1 question, `guessed_ambiguous`, `excluded_criterion`, `label_has_tier`, equality with the scenario label); verify one failing test per named flag and that failures block approval
- [x] 3.6 Add `ft quality cross-check --sales` (blind extraction by a second model, `cross_check_disagrees` as a review-priority flag sorted first in the queue); verify with the fake model that a disagreeing record is flagged and listed first, and an agreeing one is not
- [x] 3.7 Ship the template's `configs/quality.yaml` (Han script, Chinese refusals, length bounds, `held_out_packs`, coverage by intent/pack/ambiguous) and show that coverage in the quality report; verify a test of the "0/20" coverage scenario and that near-duplicate detection catches a lightly reworded Chinese utterance
- [x] 3.8 Refuse in dataset builds: records from eval worlds, held-out packs, or excluded criteria; verify a build test for each refusal naming the record
- [x] 3.9 Document generation, label checks, cross-check and splits in `docs/sales.md`, with a small example world and scenario file in the template's `data/examples/`; verify the documented commands run with `--fake` in a doc test

## 4. Review

- [x] 4.1 Render the extraction view on the record page for sales tool sets (utterance with highlighted evidence, mutation table with resolved names and dry-run tiers, the question if any) above the timeline; verify a review-app test that renders a record with two mutations and one ambiguous question
- [x] 4.2 Re-run `extraction_label` on an argument edit and refuse edits that fail it; verify the spec scenario where changing a stakeholder to an unknown id is refused and the revision is unchanged
- [x] 4.3 Update `docs/review.md` with the extraction view and how to fix a label; verify the screenshot and steps match the page by running the documented flow in a review-app test

## 5. Gold sets

- [x] 5.1 Define the gold file format (world, `as_of`, scope, utterance, `recorded_at`, expected mutations or question, pack version) and `ft data gold export` writing `data/gold/<pack>-<version>.jsonl` from approved eval-world records only; verify the train-world refusal scenario and that the export is deterministic
- [x] 5.2 Load expert-written gold files through the label checks; verify the "unknown_entity in gold" scenario
- [x] 5.3 Add gold utterances to the contamination index and flag `eval_overlap`; verify the copied-utterance scenario blocks a build
- [x] 5.4 Document gold sets in `docs/sales.md`, including that model scoring comes in a follow-up change; verify the documented export command runs in a doc test

## 6. End-to-end

- [x] 6.1 Add `TestSalesDataPipeline` in a scratch workspace: `ft project new sales --template sales-extractor`, generate train and eval worlds for both packs, generate with `--fake`, run quality and cross-check, fix one label through the review app as a listed reviewer (and see an unlisted reviewer refused), approve, build (eval world, held-out pack and gold overlap refused), export with `openai-chat-tools`, export gold; verify the test passes with `go vet ./...` and `go test ./...`

## Workflow follow-up

- Propose the follow-up change for extractor evaluation (scoring on gold sets, guessed-when-should-ask, promotion gate) once enough records are reviewed.
