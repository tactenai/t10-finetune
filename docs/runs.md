# Fine-tuning runs

A run is defined by one YAML file. `ft run submit` checks everything it can locally before any money is spent, shows the estimate, asks you to confirm, then uploads the data and starts the job. The run's manifest (`runs/<run-id>/manifest.json`) records everything needed to reproduce it.

## The run config

See `configs/example-fake.yaml`. All fields:

| Field | Meaning |
| --- | --- |
| `name` | Your name for the run (also sent to the provider as a model-name hint) |
| `provider` | A registered adapter: `fake`, … (see [providers.md](providers.md)) |
| `base_model` | One of the provider's declared base models |
| `method` | `lora` or `full` |
| `hyperparameters` | Neutral names: `epochs`, `learning_rate`, `batch_size`, `warmup_ratio`, `lora_rank`, `lora_alpha`, `lora_dropout`. Leave a field out to use the provider default. |
| `provider_options` | Settings only this provider has, passed through as-is. Never put keys here: a manifest containing one is refused. |
| `dataset` | A dataset version hash, a unique prefix, or `latest`. The manifest records the exact hash. |
| `max_tokens` | Per-example limit for validation (default: the base model's context length) |
| `spend_cap_usd` | Required. Submit is refused if the estimate is higher. |
| `seed` | Passed to the provider and recorded |
| `eval`, `gate` | How the run is evaluated and promoted (see [evaluation.md](evaluation.md)) |

A config with problems is rejected before any network call, and **every** bad field is listed at once, including unknown fields (so a typo never silently falls back to a default):

```
invalid run config:
  - line 7: field typo_field not found in type runs.Config
  - name: required
  - method: "qlora" is not lora or full
  - spend_cap_usd: required and must be positive
  - gate.metric: "other" is not one of the eval metrics
```

## Submit

```sh
ft run submit configs/example-fake.yaml
```

```
run run-9bfc9880df64: fake/llama-3.1-8b-instruct on fake (lora), dataset bf56aa75dc487857
  20 training examples, ~1133 tokens; estimated cost $0.01 (cap $5.00) — 3399 training tokens (3 epochs) at $2.00/M (simulated)
Start this billed job? [y/N]
```

Before asking, it checks, in order:

1. **Capabilities:** the provider offers the base model, the method and every hyperparameter you set.
2. **Dataset:** the version exists and passes validation, including token length against `max_tokens`.
3. **Sensitive content:** the splits to be uploaded are scanned. Findings block the submit unless you pass `--allow-sensitive`.
4. **Export** to the provider's format (train and validation only; the test split stays local).
5. **Cost:** the provider's estimate must be known (or `--allow-unknown-cost`) and within `spend_cap_usd`.

Then it needs a **y** at the prompt, or `--yes`. Without a terminal and without `--yes`, it refuses:

```
error: not submitted: billed jobs need explicit confirmation (--yes)
```

The manifest is written *before* the job is created, so a crash can't lose the record of a billed job. If job creation fails ambiguously, the run is marked failed with a note to check the provider console. It is never retried automatically.

## No accidental double runs

A run's id is a hash of its inputs: the resolved config, dataset version, provider and adapter version. Submitting the same inputs again while that run is active or succeeded reuses it:

```
a run with these exact inputs already exists; not starting another job
run-9bfc9880df64: pending (provider: queued, job ftjob-0001)
```

After a failed or cancelled run, the same inputs can be submitted again.

## Follow, cancel, list

```sh
ft run status run-9bfc9880df64            # one poll; updates the manifest
ft run status run-9bfc9880df64 --watch    # poll every 30s (--interval) until it finishes
ft run cancel run-9bfc9880df64
ft run list
```

```
run-9bfc9880df64: running (provider: training, job ftjob-0001)
run-9bfc9880df64: succeeded (provider: completed, job ftjob-0001)
  result: hosted_endpoint fake/llama-3.1-8b-instruct:ft-ftjob-0001
```

Status uses the normalized states (`pending`, `running`, `succeeded`, `failed`, `cancelled`), shows the provider's own state in brackets, and prints the provider's error message as-is when a job fails. On success the result (a hosted model id, or a weights URL) is saved in the manifest.

## Reproduce a run

```sh
ft run resubmit runs/run-9bfc9880df64/manifest.json --yes
```

This starts a new job with exactly the same config, dataset version and seed, taken from the manifest rather than the current config file. It gets its own run id and records `reproduced_from`.

## Try it

The fake provider runs the whole flow offline. Starting from a store with approved records (see [quality.md](quality.md) and [review.md](review.md)):

```sh
ft data build
ft run submit configs/example-fake.yaml --yes
ft run status <run-id> --watch --interval 1s
```

## Runs on agent sessions

A run whose dataset has sessions needs a base model the provider can train on tool calls (`tool_training` in its capabilities) and exports in the provider's session format (`openai-chat-tools`). Otherwise it's refused before anything is uploaded, naming the models that can. On River, a model qualifies only after it passes the tool-call gate (see [providers](providers.md#tool-call-training-agent-sessions)).

The preview adds a line for sessions:

<!-- session-preview -->
```
  4 agent sessions: 8 assistant turns trained on, 0 masked; loss on ~102 of ~1408 tokens (cost covers all tokens processed)
```

The loss is computed only on the assistant turns reviewers kept, but a provider processes every token (system prompt, tool definitions, tool results, masked turns), so the cost estimate uses the total.
