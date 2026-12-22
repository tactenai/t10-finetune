# Design

## Context

See proposal.md for why. What exists and shapes the approach:

- **Evaluation** (`internal/eval`): a run config's `eval:` section picks `mode: chat` (generate answers on the dataset's test split, score with metrics, compare base and tuned) or `mode: rollout` (drive both models through held-out tasks in sandboxes, judge by verifiers). Both write `runs/<id>/eval/` (outputs or rollouts plus `results.json`), both run the sanity set, and `ft eval recompute` rescores saved outputs. `eval.Decide` and `decideAgent` turn results into a promote/reject decision with reasons. Models come from the run result (`agentModels`: fake, River, or an OpenAI-compatible endpoint); for the fake provider both sides are `harness.DryRun`, which makes no useful tool calls.
- **Registry** (`internal/registry`): a record copies the run manifest plus `Test`, `Sanity`, `Judge` and the decision from `results.json`; rollout results are not copied. `TraceLineage` follows a record to its dataset and approved records.
- **Sales** (`internal/sales`, `internal/harness`): gold files (`sales.GoldItem`: world, `as_of`, scope, utterance, `recorded_at`, expected label, ambiguous mentions, dates), `sales.CheckGoldItem`, `sales.CheckLabel`, `sales.DryRun`, `sales.BuildContext` through the `sales` sandbox, `sales.BlindExtract` (an offline keyword extractor), and `harness.SalesEnv` (packs, worlds and tasks from the project's quality config, with pack-hash pinning).
- **Projects**: this all runs inside `projects/sales/`; paths below are relative to it.

## Goals / Non-Goals

**Goals:**
- Score exactly the behaviour the ledger depends on: right intent, right targets, right fields and dates, cited evidence, asking when ambiguous.
- The evaluated context is built by the same code as the training context, so a score reflects what production would see.
- Reuse the eval run/recompute/registry flow; extraction is a third mode, not a separate tool.

**Non-Goals:**
- Online metrics (undo and edit rates per intent), latency, or cost per sentence in production.
- Judging the writer model, coaching or briefs.
- Choosing the base model, River model ids or hosting.

## Decisions

### 1. A third mode with its own config block and gate fields
```yaml
eval:
  mode: extraction
  extraction:
    gold: [data/gold/c74111-3.jsonl, data/gold/meddicc-demo-1.jsonl]
    sandbox: sales          # name in configs/sandboxes.yaml (default sales)
    limit: 0                # items per gold file (0 = all)
  sanity_set: configs/eval/sanity-zh.jsonl
  sanity_metric: exact
  metrics: [{name: exact, type: exact_match}]   # used for the sanity set only
  temperature: 0
gate:
  min_f1_improvement: 0.05
  max_guess_increase: 0
  max_invalid_increase: 0
  held_out_floor: 0.3
  max_held_out_drop: 0.05
  max_sanity_drop: 0.05
```
`eval.Validate` checks the shape (gold list non-empty, ranges 0–1). Checking the gold files themselves needs packs and worlds, so `ft eval run` does it with `harness.SalesEnv` and `sales.CheckGoldItem` before any model call (spec: *Bad gold file*). Which packs are held out comes from the project's quality config (`held_out_packs`), so the run config can't disagree with the build rules.
*Alternative:* reuse `gate.metric`/`min_improvement` with a metric named `f1`. Rejected: the extractor gate has five conditions, and naming them keeps decisions readable.

### 2. One step per item through the harness model interface
`eval.ExtractionRunner` loops over gold items. For each: open the configured sandbox with the world file as fixture and `as_of` set (as tasks do), `sales.BuildContext` with the item's scope, then call `Model.Step` with `[system: context, user: sales.UserMessage(recorded_at, utterance)]` and `Tools: [sales.ToolDef(pack)]` at the eval temperature. The first `propose_mutations` call is the prediction; a parse error or no call is recorded as such. Using `harness.Model` means River, OpenAI-compatible endpoints and fakes all work unchanged, and the prompt is byte-for-byte the shape of an exported training example.

### 3. Scoring lives in `internal/sales`
`sales.ScoreItem(pack, snapshot, item, predicted)` returns an `ItemScore`; `sales.Aggregate` sums them by pack and intent into `ExtractionMetrics`. Matching: expected and predicted mutations are paired greedily, first by full key (`mutationKey`, the same key `label_mismatch` uses: intent, deal, person, fields except free text, due date), then by intent alone for the partial measures (entity, field, date accuracy). Evidence validity reuses the substring rule; evidence overlap is the share of expected evidence characters covered by the predicted span. Guessing reuses the `guessed_ambiguous` rule from `CheckLabel`; tiers come from `sales.DryRun` on both labels. Exact match uses `diffLabels` plus question presence. Keeping this next to `CheckLabel` means a training-time flag and an evaluation-time miss are the same rule.

### 4. The offline extractor reads only what a model reads
For fake runs, `harness.OfflineExtractor` implements `harness.Model`: it parses the roster lines of the context it is given (`- p_012 王建国（王校长，…） 别名 王校、老王`) into a mention table and runs the keyword rules of `sales.BlindExtract` against the sentence, emitting a `propose_mutations` call. It never sees the snapshot or the expected label, so its score is a fair floor. Both base and tuned use it for the fake provider, so the gate rejects (spec: *Fake run*). `BlindExtract` is refactored to take a mention resolver instead of a snapshot; the cross-check keeps using the snapshot resolver.

### 5. Results and recompute
The runner writes `runs/<id>/eval/extraction/outputs.jsonl`: one line per item and model with the gold file, item id, model, raw text, parsed arguments, parse error and cost. Scoring reads that file, so `ft eval recompute` re-scores offline (it rebuilds snapshots from the world files, which are deterministic). `eval.Results` gains `Extraction *ExtractionResults` (base and tuned `ExtractionMetrics`, gold files with SHA-256 and item counts, held-out packs) and is saved in `results.json` as today.

### 6. Gate
`decideExtraction` applies the five conditions of the spec and appends a reason for each, met or not, then the existing sanity check runs as for other modes. "Training packs" are the packs of the gold files that are not held out; with several, F1 is pooled over their items. A held-out pack with no gold items is reported as unchecked, not as a pass.

### 7. Guards before spending
Before any model call, `ft eval run`:
1. checks every gold file through `sales.CheckGoldItem` and the pack pin (`SalesEnv.Pack` with the item's version, `PinPackVersion` hash comparison);
2. reads the run's dataset version and refuses if any record's provenance world is the world of a gold item, or its user text is a near-duplicate (the project's contamination threshold, character bigrams) of a gold sentence.

### 8. Registry and lineage
`registry.Record` gains an optional `Extraction` summary (gold files with hashes and counts; overall and per-pack F1, guess and invalid-call rates for base and tuned). `FromRun` copies it from `results.json`. `ft registry lineage` prints the gold files and the per-pack F1 lines. Older records have no `Extraction` field and print as before.

### 9. Template
`templates/sales-extractor/configs/` gains `extractor-fake.yaml` (provider fake, extraction mode on the two gold files) and `extractor-river.yaml` (commented, base model to be chosen), and `configs/eval/sanity-zh.jsonl`, a small Chinese sanity set with short exact answers.

## Risks / Trade-offs

- [Gold sets are synthetic, so scores flatter the model] → reported per pack and per intent, held-out pack included; real-utterance gold items can be added by experts in the same format once legal allows (`ft data gold check` already validates them).
- [Greedy matching can under-count when two mutations share an intent] → full-key matching runs first; ties are rare (one sentence seldom has two of the same intent) and the per-item output shows the pairing.
- [The offline extractor parses the rendered roster] → the roster line format is covered by the context golden test; a format change fails that test first.
- [Cost: two calls per gold item] → estimate and confirmation as for rollouts; `limit` per gold file; spend limit stops the run and keeps what it scored.

## Migration Plan

Additive. Run configs without `mode: extraction` behave as before; registry records gain an optional field. Rollback: older binaries ignore the extraction section of `results.json` and registry records.

## Open Questions

- The gate thresholds in the template are placeholders until the first real base model is scored; the methodology owner should set the held-out floor.
