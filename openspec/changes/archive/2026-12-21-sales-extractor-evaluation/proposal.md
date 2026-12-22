# Proposal

## Why

The `sales` project can now produce checked training data and per-pack gold sets for the Kuaidan Rocket capture extractor, but there is no way to tell whether a fine-tuned extractor is better than its base model, or whether it still reads a pack it never trained on. The existing evaluation modes don't fit: chat mode compares free-text answers on the dataset's test split, and rollout mode judges multi-step agent sessions by task success. The extractor makes one structured `propose_mutations` call per sentence, and what matters is whether each proposed change is right (intent, deal, person, fields, dates), whether it cites the sentence, and whether it asks instead of guessing when a name is ambiguous. Promotion needs a gate built on those measures before any extractor reaches pilot reps.

## What Changes

- **Extraction evaluation mode:** run configs gain `eval.mode: extraction` alongside `chat` and `rollout`. It scores the base and the tuned model on one or more gold files (`data/gold/<pack>-<version>.jsonl`) instead of the dataset's test split. The sanity set still runs.
- **Context rebuilt through the sandbox:** for every gold item, the extractor context is assembled from the item's world snapshot (`world`, `as_of`, `scope`) through the `sales` sandbox tools, exactly as for training records. Each model gets that context, the sentence with its `recorded_at`, and the item's pack-version `propose_mutations` tool, and makes one call.
- **Scoring:** each predicted call is checked with the existing label checks and compared with the expected label. The measures, per model:
  - mutation precision, recall and F1, with a mutation counted right only when its intent, targets, fields and dates all match (the headline);
  - per-intent F1;
  - entity, field and date accuracy on matched mutations;
  - evidence validity (copied from the sentence) and overlap with the expected evidence;
  - on ambiguous items, whether the model asked one question or guessed (`guessed_ambiguous`), and on clear items whether it asked needlessly;
  - tier agreement (the dry-run tier of the prediction against the expected one);
  - call validity: no call, schema-invalid, unknown entity, a tier in the label;
  - whole-label exact match.

  Every measure is reported per pack, with held-out packs marked.
- **Promotion gate for extractors:** tuned F1 on the training packs must beat base by a margin; the guessed-when-should-ask rate and the invalid-call rate may not rise; held-out packs must stay above a floor and may not drop more than an allowance below base; the sanity-set check stays.
- **Guards:** evaluation refuses gold files whose pack version no longer matches the project's pack, and refuses a run whose training dataset contains records from a gold item's evaluation world or a copy of a gold sentence.
- **Saved and recomputable:** each model's raw call per gold item is saved under the run, so `ft eval recompute` rescores without calling models; results, the gate decision and per-pack F1 go into the registry, and `ft registry lineage` names the gold files (with hashes) the model was judged on.
- **Offline path:** with the fake provider, both sides are an offline keyword extractor, so the whole loop runs without keys or cost (and the gate rejects, since nothing improved).
- **Template:** the `sales-extractor` template gains example run configs (fake and River) for extraction evaluation and a small Chinese sanity set.
- **Out of scope:** online measures from pilot use (undo and edit rates), the writer model, real recordings in gold sets, and choosing the base model or hosting.

## Capabilities

### New Capabilities
- `extraction-evaluation`: scoring capture extractors on per-pack gold sets through the sales sandbox, the extraction metrics, the extractor promotion gate, and how results are saved, recomputed and recorded in the registry.

### Modified Capabilities
None in `openspec/specs/` (no archived specs yet). The chat and rollout evaluation modes, from the unarchived `foundation-finetune-pipeline` and `agent-trajectory-training` changes, keep their behaviour; this change adds a third mode next to them.

## Impact

- **Code:** `internal/eval` (extraction config, runner, scoring, gate); `internal/sales` (label comparison helpers and the offline extractor as a model); `internal/harness` (an offline extractor model for fake runs); `internal/registry` (extraction summary in records and lineage); `cmd/ft` (`eval run` / `eval recompute` in extraction mode, report output).
- **Data:** per-run files under `runs/<id>/eval/extraction/`; registry records gain an optional extraction section (older records unchanged).
- **Cost:** two model calls per gold item (base and tuned) under the existing spend limit and confirmation; scoring is offline.
- **Depends on:** `sales-extractor-synthetic-data` (gold sets, packs, worlds, sandbox, label checks) and `project-workspaces`. Training on River additionally needs `agent-trajectory-training` task 10.2 (River credentials).
