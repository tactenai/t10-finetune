# Tasks

## 1. Scoring

- [x] 1.1 Add `sales.ScoreItem` and `sales.Aggregate` (full-key and intent pairing, precision/recall/F1 overall, per pack and per intent, entity/field/date accuracy, evidence validity and overlap, asked/guessed/unneeded-question rates, tier agreement via `DryRun`, call validity, exact match); verify unit tests for the spec's "partly right" and "asked instead of guessing" scenarios, a no-call item, and a held-out pack reported separately
- [x] 1.2 Refactor `sales.BlindExtract` to take a mention resolver (snapshot resolver for the cross-check, roster-line resolver for models); verify the cross-check tests still pass and a resolver built from a rendered context finds the same people as the snapshot

## 2. Config and guards

- [x] 2.1 Add `eval.mode: extraction` with `eval.extraction` (gold, sandbox, limit) and the extractor gate fields to `eval.Config`/`eval.Gate` and `eval.Validate`; verify table tests for a valid config, an empty gold list and out-of-range gate values, and that chat and rollout configs validate as before
- [x] 2.2 Before any model call in `ft eval run`, check each gold file with `sales.CheckGoldItem` and the pack pin (current version and recorded hash); verify the "bad gold file" and "pack moved on" scenarios stop with no model call
- [x] 2.3 Refuse a run whose dataset contains a record from a gold item's world or a near-duplicate of a gold sentence; verify the "contaminated dataset" scenario names the record and the gold item

## 3. Runner and models

- [x] 3.1 Add `eval.ExtractionRunner`: per gold item, open the sandbox at `as_of` with the world as fixture, build the context, call `Step` with the pack-version tool for base and tuned, save `runs/<id>/eval/extraction/outputs.jsonl` (raw text, parsed call, parse error, cost), stop at the spend limit keeping what ran; verify a runner test with scripted models covering a correct call, a text-only answer (no call) and a held-out-pack item offered its own tool
- [x] 3.2 Add `harness.OfflineExtractor` (parses roster lines from the context, keyword rules, emits a `propose_mutations` call) and use it for both sides with the fake provider; verify it never reads the snapshot (works from the rendered context alone) and scores the same on two runs
- [x] 3.3 Add `decideExtraction` (training-pack F1 margin, guess and invalid-call increases, held-out floor and drop, unchecked held-out packs) and combine it with the sanity check; verify tests for the "better on C74111, worse on the held-out pack" and "guessing more" scenarios and a promote case

## 4. CLI, results and registry

- [x] 4.1 Wire extraction mode into `ft eval run` (estimate and confirmation for two calls per item, report per pack with held-out packs marked, the decision with every reason) and `ft eval recompute` (rescore from saved outputs, no model calls); verify a CLI test that recompute reproduces the results file
- [x] 4.2 Add the optional extraction summary to `eval.Results` and `registry.Record` (gold files with hashes and counts, per-pack F1, guess and invalid rates) and print it in `ft registry lineage`; verify the "lineage" scenario and that a chat-mode record prints as before
- [x] 4.3 Add `configs/extractor-fake.yaml`, `configs/extractor-river.yaml` and `configs/eval/sanity-zh.jsonl` to the `sales-extractor` template; verify the template config test loads them and `eval.Validate` accepts the fake config

## 5. Docs and end-to-end

- [x] 5.1 Document extraction evaluation in `docs/evaluation.md` (config, metrics, gate, guards, recompute) and link it from `docs/sales.md`, replacing the "follow-up change" note; verify the documented commands run in a doc test with the fake provider
- [x] 5.2 Add `TestSalesExtractorEvaluation`: scratch sales project, worlds for both packs (train and eval), generate and approve with `--fake`, export gold for both packs, build, submit `extractor-fake.yaml`, `ft eval run --fake` (both models scored on every gold item, gate rejects), `ft eval recompute`, `ft registry lineage` showing the gold files; verify `go vet ./...` and `go test ./...` pass
