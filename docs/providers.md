# Provider adapters

Every hosted fine-tuning service sits behind the same small interface in `internal/providers`. Each adapter maps its service onto it, and the rest of the pipeline never sees provider-specific details. To switch providers, change `provider:` in the run config.

## The interface

```go
type Provider interface {
    Name() string
    Capabilities(ctx) (Capabilities, error)            // models, methods, result type, export format
    UploadDataset(ctx, path, split string) (FileRef, error)
    CreateJob(ctx, JobSpec) (Job, error)               // must not be retried (could double-bill)
    GetJob(ctx, id) (Job, error)
    CancelJob(ctx, id) (Job, error)
    FetchResult(ctx, id) (Result, error)               // ErrNotFinished until succeeded
    EstimateCost(ctx, JobSpec, DatasetStats) (Estimate, error)
}
```

Rules every adapter follows:

| Concern | Rule |
| --- | --- |
| Capabilities | Declare base models (with context length), methods (`lora`, `full`), the result type (`hosted_endpoint`, `adapter_weights` or `merged_weights`), the dataset export format, and the neutral hyperparameters it maps. Runs are checked against these before any upload. |
| Job states | Map every provider state to exactly one of `pending`, `running`, `succeeded`, `failed`, `cancelled`. Keep the provider's own state in `ProviderStatus` and its error text verbatim in `Message`. |
| Hyperparameters | Translate the neutral names (`epochs`, `learning_rate`, `batch_size`, `warmup_ratio`, `lora_rank`, `lora_alpha`, `lora_dropout`) into the provider's names. Pass `JobSpec.ProviderOptions` through for settings only that provider has. |
| Credentials | Read them only with `providers.Credential("X_API_KEY")` inside the factory. A missing variable fails, naming it, before any network call. Never write keys anywhere. |
| HTTP | Use `internal/httpx`. It retries timeouts, 429 and 5xx with backoff and honors `Retry-After`. Pass `httpx.Opts{NoRetry: true}` on job creation, because a retry after an ambiguous failure could start a second billed job. Error bodies have the token redacted. |
| Cost | Return `Known: false` when the provider publishes no usable price. Runs then refuse to submit unless the user overrides. |

## Adding a provider

The fake provider (`internal/providers/fake`) is the reference implementation. Each step below matches something it does.

1. **Create the package** `internal/providers/<name>/` with a `Provider` struct.
2. **Register it** in `init()`. The factory reads credentials and builds the HTTP client:

   ```go
   func init() {
       providers.Register("acme", func() (providers.Provider, error) {
           key, err := providers.Credential("ACME_API_KEY")
           if err != nil {
               return nil, err
           }
           return &Provider{http: httpx.New("https://api.acme.example/v1", key)}, nil
       })
   }
   ```

   The fake registers as `fake` the same way. It needs no key, and keeps state in `FT_FAKE_PROVIDER_DIR` (default `data/fake-provider`).
3. **Declare capabilities.** If the provider's file format differs from `openai-chat`, register a `datasets.Exporter` for it and name it in `ExportFormat`.
4. **Implement the methods**, mapping states as described above. The fake's `GetJob` shows the normalized states and how a failure keeps its message.
5. **Run the contract suite** against a mocked backend:

   ```go
   func TestContract(t *testing.T) {
       providertest.Run(t, func(t *testing.T) providers.Provider { return newMocked(t) }, providertest.Options{})
   }
   ```

   The suite checks capabilities, upload, create, polling to a terminal state, fetching the result, cancelling, a forced failure keeping the provider's message (`ProviderOptions["contract_force_failure"]`), and unknown job ids. The fake runs it in `internal/providers/fake/fake_test.go`.
6. **Import the package** for its side effect in `cmd/ft/providers.go` so the CLI can use it.
7. **Add an opt-in live smoke test**, guarded by `FT_LIVE=1`, that runs the cheapest real job under a low spend cap.

## Two kinds of provider

- **Managed-job services:** upload a file, create a job, poll it. These map one-to-one onto the interface.
- **Client-driven training APIs** like River AI: the client runs the training loop itself. The adapter makes the "job" local. `UploadDataset` stages the file, `CreateJob` starts a detached worker process that runs the loop and writes `status.json`, and `GetJob` reads that status. A worker that dies without finishing is reported as `failed`, along with the end of its log.

## Built-in providers

| Name | Kind | Result | Credential |
| --- | --- | --- | --- |
| `fake` | Offline simulator for tests and dry runs | hosted endpoint (simulated) | none |
| `river` | Client-driven (River AI) | LoRA checkpoint `river://…` | `RIVER_API_KEY` |

## River AI

River ([docs](https://docs.river.ai)) fine-tunes open-weight models through a Python client (gRPC). There is no dataset upload and no jobs API, so `internal/providers/river` embeds a small Python worker (`worker.py`) that:

1. tokenizes each record with the model's chat renderer (`get_renderer(model).build_training_example(messages)`), training on the final assistant turn;
2. opens a session, creates a LoRA model (`rank`, `alpha`, `seed`), and runs `forward_backward` and `optim_step` over shuffled batches, with linear warmup then decay. Each step's idempotency key is derived from the run id;
3. checks for a cancel request between steps;
4. saves an inference checkpoint (`save_weights("final", mode="inference", immutable=True)`) and reports its `river://` path.

Evaluation samples the base model and the checkpoint through the same worker (`client.sample`), so no paid dedicated deployment is needed. Serving the tuned model in production does need one, which River enables per team key.

**Setup**

```sh
python3.12 -m pip install river-client
export RIVER_API_KEY=rv_...
export FT_RIVER_PYTHON=python3.12
export FT_RIVER_TRAIN_PRICE_PER_M=...   # from River console > Billing > Pricing
ft run submit configs/example-river.yaml
```

**Limits the adapter enforces**

- **Method:** LoRA only. A full-weight SFT run on River can't save a checkpoint to sample from, so it couldn't be evaluated.
- **LoRA rank:** 1–32.
- **Hyperparameters:** `lora_alpha` is supported; `lora_dropout` is not, because River's `LoraConfig` has none. A run that sets an unsupported hyperparameter is refused before upload.
- **`provider_options`:** `max_length`, `train_attn`, `train_mlp`, `train_unembed`, `grad_clip_norm`, `weight_decay` and `project`. Anything else is rejected.
- **Cost:** River's docs list no per-token training price. Without `FT_RIVER_TRAIN_PRICE_PER_M` the estimate is unknown and submit needs `--allow-unknown-cost`.
- **Base models:** declared from River's models guide when the adapter was written. Access is per account.

Job files (staged data, worker log, status) live in `FT_RIVER_DIR` (default `data/river-jobs/`). The API key reaches the worker only through its environment.

**Verified so far:** the adapter and worker pass the contract suite and their own tests against a mocked `river_client` (`testdata/mock`). They have **not yet run against the live service**. The opt-in smoke test trains one LoRA step and samples the checkpoint:

```sh
FT_LIVE=1 RIVER_API_KEY=rv_... FT_RIVER_PYTHON=python3.12 go test ./internal/providers/river -run TestLiveSmoke -v
```

### Tool-call training (agent sessions)

Training on agent sessions needs three things from River's chat renderer that its docs don't describe: it must render tool definitions and tool results, expose its tokenizer, and be *prefix-stable* (every earlier part of a session tokenizes to a prefix of the whole). The worker computes per-token weights itself: 1 on the assistant turns reviewers kept, 0 on everything else (system prompt, tool definitions, user turns, tool results and masked turns).

Whether a base model meets this is checked by a live gate, once per model:

```sh
FT_LIVE=1 RIVER_API_KEY=rv_... FT_RIVER_PYTHON=python3.12 \
  FT_LIVE_RIVER_MODEL=Qwen/Qwen3.5-9B go test ./internal/providers/river -run TestLiveToolCalls -v
```

The gate:

1. renders and tokenizes a fixed three-turn session (tools accepted, tokenizer present, prefix-stable);
2. checks the weights are 1 only on the two kept assistant turns;
3. runs one LoRA `forward_backward` step on it (small cost, nothing saved);
4. samples once with the tool offered and parses the call with the model's parser. Qwen models use the Hermes `<tool_call>` format and Llama 3.1 models use JSON calls; models without a parser fail here.

A pass is written to `configs/providers/river-toolcalls.yaml` with the river-client version. Commit that file. Session datasets can only be trained on models listed there, with a river-client of the same major version, so re-run the gate after upgrading.

To check rendering offline for a session file (no River calls), the worker has a `weights` command: `python worker.py weights --base-model M < sessions.jsonl` prints each session's tokens, weights and assistant-turn spans.

**If a model fails the gate**, in order of preference:

1. pick another listed base model that passes;
2. if only the parser is missing, add one in `internal/harness/parse` for that template family;
3. train on another provider through the `openai-chat-tools` export, which carries per-turn weights in the standard fine-tuning format.

The gate has **not yet been run against the live service**.
