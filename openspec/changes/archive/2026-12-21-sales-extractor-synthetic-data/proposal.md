# Proposal

## Why

The first model to fine-tune for the Kuaidan Rocket sales companion is the **capture extractor** (PRD §6.1–§6.2): it turns a rep's spoken sentence plus code-assembled context into proposed ledger mutations, and it runs on every utterance, so a small fast model has to be good at it. There is no pilot data yet, and real rep transcripts may not be used until legal and the Visibility Contract allow it, so the training and evaluation data has to be **synthetic**. The pipeline today can generate chat Q&A and agent sessions, but it has no notion of a company pack, a ledger whose state changes over time, Chinese field speech, or a structured extraction label that can be checked by code instead of a judge.

## What Changes

- **Lives in the `sales` project:** everything below is created by `ft project new sales --template sales-extractor` and stays inside `projects/sales/`, with its own store, review queue, reviewers and datasets (see `project-workspaces`).
- **Company packs as data:** t10 reads packs in the PRD §3.2.4 shape (vocabulary, stages, roles, person fields, dimensions with rubrics, markers and criteria, action types) and validates them. The 12 intents and their default risk tiers are fixed in code, as the PRD's core is. Two packs ship: **C74111** and a synthetic **MEDDICC-style** pack, which is held out of training to test that the model reads the pack rather than memorising C74111.
- **A synthetic sales world:** a seeded, reproducible generator creates fake Henan accounts, deals, stakeholders with per-deal roles, learned aliases (老王, 王校) and deliberate ambiguity (two 张主任, similar account names), plus an append-only ledger history over several weeks.
- **As-of snapshots served over MCP:** the ledger is replayed up to an utterance's `recorded_at`, and a built-in `sales` sandbox serves that snapshot through read tools (`get_deal`, `get_person`, `search_roster`, `search_ledger`, `get_today`) and a dry-run `propose_mutations` that returns the tier code would apply. The context builder uses the same tools, so the real app's MCP server can replace the sandbox later.
- **Extraction records:** one example is the assembled context and the utterance with its `recorded_at`, and a single assistant `propose_mutations` call. They are stored as agent sessions, pinned to a per-pack-version tool set, and provenance records the pack, world, snapshot time and scenario.
- **Scenario-first generation:** code picks a scenario from the snapshot (intents, target entities, ambiguity, relative date) and builds the **label itself**; a teacher model only writes the utterance as a rep would say it and marks the evidence span for each mutation. A second, teacher-labelled path extracts from free-form utterances for variety. A blind cross-check flags utterances whose re-extraction disagrees with the label.
- **Deterministic label checks:** known intent, pack ids valid, entities exist in the roster as of the snapshot, evidence spans are exact substrings, dates resolve against `recorded_at`, at most one clarifying question, and an ambiguous target is asked rather than guessed. They run as session verifiers before review.
- **Review of extraction records:** the review app shows the utterance with evidence highlighted and the mutations as a table with their computed tier; reviewers fix labels by editing the call's arguments.
- **Gold sets:** approved records from evaluation worlds are exported as per-pack gold files, and gold utterances join the contamination check so training data can't copy them.
- **Chinese text settings:** a quality config for Chinese (`han` script, Chinese refusal patterns, utterance length limits) and coverage targets by intent × pack × ambiguity.
- **Out of scope:** scoring models on the gold sets and the promotion gate (a follow-up change once the data exists), importing real rep data, pseudonymisation, multi-company tenancy, the writer model, and where training is hosted (decided later; synthetic data can go to any provider).

## Capabilities

### New Capabilities
- `sales-packs`: loading, validating and versioning company packs, and the fixed intent list with default risk tiers.
- `synthetic-sales-world`: seeded world and ledger generation, as-of snapshots, and the `sales` MCP sandbox.
- `extraction-data`: extraction records, scenario-first and teacher-labelled generation, label checks, review, gold sets, and splits that keep held-out worlds, held-out packs and gold items out of training.

### Modified Capabilities
None in `openspec/specs/`: the capabilities this builds on are in the unarchived changes `foundation-finetune-pipeline` and `agent-trajectory-training`. Extraction records reuse agent sessions, tool sets, verifiers and session review without changing their behaviour for other records.

## Impact

- **Code:** new `internal/sales` (packs, world, ledger, snapshots, label checks, sandbox); `internal/harness` (register the `sales` built-in sandbox and verifier); `internal/sourcing` (scenario-first and teacher-labelled generators); `internal/reviewapp` (extraction view); `cmd/ft` (`ft sales pack check`, `ft sales world`, `ft source generate extraction`, `ft data gold export`).
- **Data:** the `sales-extractor` project template holds `configs/packs/{c74111,meddicc-demo}.yaml` and `configs/quality.yaml` for Chinese sales data; generated worlds go to `data/worlds/`, gold sets to `data/gold/`, all inside `projects/sales/`. Provenance gains optional pack and snapshot fields; existing records keep their hashes.
- **Cost:** utterance generation and the blind cross-check call a teacher model under the existing spend limits and confirmations; world generation and label checks are offline.
- **Depends on:** `project-workspaces` (the `sales` project and its template) and `agent-trajectory-training` (sessions, tool sets, sandboxes, verifiers). Training on River additionally needs that change's task 10.2.
