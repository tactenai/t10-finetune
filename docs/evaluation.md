# Evaluation and the promotion gate

A fine-tuned model is promoted only if it beats its base model on held-out data without losing general ability. `ft eval run` decides this the same way every time and saves everything it used.

## What runs

1. **Same examples, same settings:** the base model and the tuned model each answer:
   - the dataset version's **test split**: records never exported for training;
   - the **sanity set**: general-ability checks unrelated to your task, which catch catastrophic forgetting.

   Temperature and max tokens are fixed for both (`eval.temperature`, `eval.max_tokens`).
2. **Metrics** score each answer against the reference, from 0 to 1:

   | Type | Scores 1 when | Notes |
   | --- | --- | --- |
   | `exact_match` | the normalized answer equals the reference | case, spacing and punctuation ignored |
   | `contains` | the normalized answer contains the reference | |
   | `regex` | `pattern` matches the answer | e.g. "states a number of days" |
   | `judge` | the judge model's 1–5 score, mapped to 0–1 | rubric from `rubric:` or the quality rubric; judge model, prompt version and rubric are recorded |
   | custom | your function returns it | register with `eval.RegisterMetric("type", func(output, reference string) float64)` |

   Prefer deterministic metrics when the task allows. Judge scores vary more, which is why the judge's exact setup is recorded with the results.
3. **Gate:** from the run config:

   ```yaml
   gate:
     metric: judge            # must improve on the test split
     min_improvement: 0.05    # tuned >= base + 0.05
     max_sanity_drop: 0.05    # tuned may lose at most 0.05 on the sanity metric
   ```

   The verdict is `promote` or `reject`, saved together with the numbers that decided it.

## Run it

After the run has succeeded:

```sh
ft eval run run-6c2abb92d671
```

```
base fake/llama-3.1-8b-instruct vs tuned fake/llama-3.1-8b-instruct:ft-ftjob-0001
  test   exact            base 0.000  tuned 1.000  (+1.000, n=9)
  test   judge            base 0.500  tuned 0.944  (+0.444, n=9)
  test   mentions_days    base 0.000  tuned 0.667  (+0.667, n=9)
  sanity exact            base 1.000  tuned 1.000  (+0.000, n=20)
  judge: dry-run (eval-judge@v1), cost $0.0131
gate: promote
  - judge: tuned 0.944 vs base 0.500 (+0.444, required +0.050)
  - sanity exact: tuned 1.000 vs base 1.000 (allowed drop 0.050)
outputs saved to runs/run-6c2abb92d671/eval/outputs.jsonl
```

A rejection says why, with the numbers:

```
gate: reject
  - judge: tuned 0.550 vs base 0.500 (+0.050) is short of the required +0.100 by 0.050
  - sanity exact: tuned 0.700 vs base 0.900 drops 0.200, more than the allowed 0.050 (possible forgetting)
```

Results go to `runs/<run-id>/eval/results.json`, and every generated answer with its scores goes to `outputs.jsonl`.

**Where the models are called.** By default both are called at the provider's inference endpoint recorded in the run result. When the result is downloadable weights, or you serve the model yourself, pass `--endpoint`, `--tuned-model` and `--key-env` for any OpenAI-compatible server. With the fake provider, evaluation uses simulated models: the tuned one knows the dataset's answers, the base one doesn't, and both know the sanity answers. The numbers above only show the workflow.

## Re-score without calling the models again

Because every output is saved, you can add or change a metric later and recompute:

```sh
ft eval recompute run-6c2abb92d671 --config configs/returns-v2.yaml
```

This uses the `eval` and `gate` sections of the given config. Only judge metrics make model calls, to the judge.

## The sanity set

`configs/eval/sanity.jsonl` ships 20 short general checks: arithmetic, facts, language, logic, formatting, units. Their answers are short, so use `sanity_metric: exact`. Replace or extend it with checks that matter for your product. It should never overlap your task data. The quality pass treats any file listed in `eval_sets` as off-limits for training.

## Feeding failures back into curation

```sh
ft eval feedback run-6c2abb92d671 --metric exact --below 0.5
```

This adds each failing test case to the curation store as a **seed draft**, flagged as contaminated, so it can never be approved or trained on. Use the drafts to generate new, different examples that cover the same weakness:

```sh
ft source generate seeds --seeds r_...,r_... -n 20
```

The new examples then go through the quality pass and review as usual.

## Rollout evaluation (agents)

A model trained on agent sessions is judged by what it gets done, not by text similarity. With `eval.mode: rollout`, `ft eval run` drives the base and the tuned model through **held-out tasks** in a sandbox (see [sessions](sessions.md)), checks each attempt with the task's verifier, and gates on task success. The chat sanity set still runs, to catch general regressions.

```yaml
eval:
  mode: rollout
  rollout:
    tasks: data/tasks/curation-test.jsonl   # held-out tasks with verifiers
    sandboxes: configs/sandboxes.yaml
    attempts: 1                             # per task and model
    limits: {steps: 12, tokens: 32000, seconds: 120, disallowed_tools: [suggest_guideline]}
    spend_limit_usd: 2                      # the whole evaluation stops here
  metrics:
    - {name: exact, type: exact_match}      # for the sanity set
  sanity_set: configs/eval/sanity.jsonl
gate:
  min_success_improvement: 0.1
  max_invalid_call_increase: 0
  max_sanity_drop: 0.05
```

`configs/example-fake-agent.yaml` is a complete example. A task set is JSONL, one task per line:

```json
{"id": "fix-express-short", "task": "The express shipping draft is held back by a quality flag. Propose an answer a reviewer could approve.", "sandbox": "curation", "split": "test", "verifier": "proposal_fixes_flag", "verifier_args": {"question": "How much is express shipping?"}}
```

Tasks with `split: train` are skipped (they're for self-training rounds). Add the held-out file to `held_out_tasks` in `configs/quality.yaml`, so that a training session whose task nearly matches one is flagged as contaminated. The config is checked before any model call: a task that names a sandbox the sandbox config doesn't define, a missing task file, or bad limits each make the run fail with the full list of problems.

**How it runs.** For every task, attempt and model, a fresh sandbox starts from the task's fixture, so base and tuned face identical starting states. Every rollout (the complete session, its stop reason and its verdict) is saved under `runs/<id>/eval/rollouts/`, so `ft eval recompute <id>` rebuilds the metrics without calling any model.

| Metric (per model) | Meaning |
| --- | --- |
| success | share of rollouts whose verifier passed |
| invalid calls | share of tool calls to unknown tools, with schema-invalid arguments, or that couldn't be parsed |
| disallowed | attempted calls to `disallowed_tools` (not executed) |
| steps, cost/task | means per rollout; cost is "unknown" for models without a price (River sampling) |

**The gate** promotes only if all of these hold:

- tuned success ≥ base success + `min_success_improvement`;
- the tuned invalid-call rate rises by no more than `max_invalid_call_increase`;
- the tuned model attempts no more disallowed calls than the base model;
- the sanity set drops by no more than `max_sanity_drop`.

A model that solves more tasks but makes more invalid calls is rejected, and the reason says so.

```sh
ft run submit configs/example-fake-agent.yaml --yes
ft eval run RUN-ID                 # rollouts + sanity set, then the gate
ft eval recompute RUN-ID           # metrics again from the saved rollouts
```

With the fake provider both sides are the offline dry-run agent, so the gate rejects; the run exercises the whole loop at no cost. On River, both sides are sampled through the worker (base model and checkpoint) and need a tool-call parser for the base model.

## Extraction evaluation (sales capture extractor)

A capture extractor makes one structured call per sentence, so it is judged on whether each proposed ledger change is right, not on text similarity or task success. With `eval.mode: extraction`, `ft eval run` scores the base and the tuned model on **gold sets** (`ft data gold export`, see [sales.md](sales.md#splits-and-gold-sets)) instead of the dataset's test split. The sanity set still runs. The `sales-extractor` template ships `configs/extractor-fake.yaml` and `configs/extractor-river.yaml`:

```yaml
eval:
  mode: extraction
  extraction:
    gold: [data/gold/c74111-3.jsonl, data/gold/meddicc-demo-1.jsonl]
    sandbox: sales          # from configs/sandboxes.yaml (default sales)
    limit: 0                # items per gold file (0: all)
  metrics: [{name: exact, type: exact_match}]   # for the sanity set
  sanity_set: configs/eval/sanity-zh.jsonl
  sanity_metric: exact
  temperature: 0
gate:
  min_f1_improvement: 0.05
  max_guess_increase: 0
  max_invalid_increase: 0
  held_out_floor: 0.3
  max_held_out_drop: 0.05
  max_sanity_drop: 0.05
```

**How it runs.** For every gold item, the context is rebuilt from the item's world as of its `as_of`, with its scope, through the `sales` sandbox tools: the same code that built the training records. Each model gets that context, the sentence with its `recorded_at`, and the `propose_mutations` tool of the item's pack version (so the held-out pack's items offer the held-out pack's ids), and its first call is scored. Every answer is saved under `runs/<id>/eval/extraction/outputs.jsonl`, so `ft eval recompute <id>` rescores without calling any model.

**Before anything is spent**, the run is refused if:
- a gold item fails the label checks against its snapshot (for example `unknown_entity`);
- a gold file's pack version isn't the project's current pack, or the pack changed under the same version (re-export the gold set);
- the run's dataset holds a record from a gold item's evaluation world, or a copy of a gold sentence.

**Metrics**, for each model, for the training packs pooled and per pack (held-out packs marked):

| Metric | Meaning |
| --- | --- |
| F1 | mutation precision and recall: a proposed change counts only if its intent, deal, person, fields (free text aside) and dates all match an expected one |
| per-intent F1 | the same per intent (in `results.json`) |
| entity, fields, dates | accuracy on proposed changes whose intent matches an expected one |
| evidence valid, overlap | evidence copied from the sentence; share of the expected evidence covered |
| asked, guessed | on sentences with an ambiguous name: asked one question and named none of the candidates, or picked someone |
| unneeded question | on clear sentences: asked anyway |
| tiers | the dry-run tier of the prediction agrees with the expected one |
| invalid | no call, malformed arguments, unknown people or deals, or a tier in the label |
| exact | the whole label matches |

**Gate.** The tuned model is promoted only if its F1 on the training packs beats base by `min_f1_improvement`, it guesses on ambiguous names no more often (`max_guess_increase`) and makes invalid calls no more often (`max_invalid_increase`), each held-out pack stays at or above `held_out_floor` and no more than `max_held_out_drop` below base, and the sanity check passes. Every condition is listed in the decision. A held-out pack without gold items is reported as unchecked.

<!-- extraction-eval-commands -->
```sh
../../bin/ft run submit configs/extractor-fake.yaml --yes
../../bin/ft run status RUN-ID --watch --interval 1s
../../bin/ft eval run RUN-ID --fake
../../bin/ft eval recompute RUN-ID
../../bin/ft registry lineage RUN-ID
```

With the fake provider, both sides are an offline keyword extractor that reads only the rendered context and the sentence, so the loop runs without keys or cost and the gate rejects (nothing improved). `ft registry lineage` lists the gold files the model was judged on, with their SHA-256 and item counts, and the per-pack F1 of base and tuned.
