# Design

## Context

Greenfield repo (see proposal.md - Why). Hosted services differ in: dataset schema (chat/messages vs. prompt-completion vs. preference pairs), supported base models and methods (LoRA vs. full, SFT vs. DPO), job lifecycle states, hyperparameter names, and what you get back (hosted endpoint, LoRA adapter download, or merged weights). Training is long-running, billed, and asynchronous.

Data is the main bottleneck. Candidate data comes from mixed sources (existing logs/Q&A, documents, model generation) and must be checked by 1–3 domain experts working locally. Expert time is the scarcest resource in the pipeline, so the design is shaped around spending it only on judgment.

The user's real unknowns (exact base model, task, provider specifics for river.ai) must not be hard-coded into the foundation.

## Goals / Non-Goals

**Goals:**
- Experts review and correct, they don't type: tools and an agent produce and fix data, experts judge.
- Every training example traceable to its origin, every edit, and the person who approved it.
- One pipeline shape that works across providers; provider specifics isolated in adapters.
- Every run reproducible and auditable from files in the repo plus recorded provider job IDs.
- Cheap to fail early: validate and filter locally before spending reviewer time or training money.
- Evaluation is a first-class stage, not an afterthought.
- Small surface area: plain files plus one SQLite file for curation; the only server is a local review app.

**Non-Goals:**
- Hosted or multi-user review: logins, task assignment, and inter-reviewer agreement metrics (revisit if reviewers become distributed).
- Annotation types beyond chat records (span labeling, images, audio).
- Self-hosted training (own GPUs, Axolotl/TRL orchestration). May be added later as another adapter behind the same interface.
- Pretraining, RLHF with online rollouts, or distributed-training tuning.
- Serving/inference infrastructure beyond what the provider hosts.

## Decisions

### 1. Two halves: curation loop, then frozen training pipeline

```
                 ┌──────────────────────── CURATION (iterative) ────────────────────────┐
 sources ──► import / generate / distill ──► dedup + filters + judge score ──► review queue
 (logs, docs,      (draft, with provenance)       (flags, scores, never approve)      │
  seeds)                                                                      expert review app
                        ▲                                                     approve / reject / edit
                        └──── agent proposals (fixes, bulk edits, variants) ◄──────┘
                 └───────────────────────────────────────┬──────────────────────────────┘
                                                         │ build: snapshot approved revisions
                                                         ▼
 dataset version (hash) ──► splits ──► validate ──► export(provider) ──► submit ──► monitor ──► fetch
                                                                                         │
                                                         eval (base vs tuned) ──► gate ──► register
```

Curation is mutable and iterative; everything after "build" is immutable and file-based. Failures found in evaluation feed back into curation (new seeds, guideline changes, targeted generation). *Alternative:* one linear pipeline over JSONL - rejected: it can't hold revisions, review states, or proposals without reinventing a database.

### 2. Curation store: one SQLite file

Tables for records, revisions (append-only), state changes, proposals, quality signals, and guideline versions. A record's "current" content is its latest accepted revision. SQLite gives transactions, queries for the review queue and report, and is a single local file with no server. Dataset builds snapshot approved revisions out to versioned JSONL (decision 5), so training never reads the mutable store. *Alternatives:* JSONL plus git (no concurrent-safe edits, awkward queries); Postgres (a server to run for 1–3 people). The store file is backed up but not committed; the frozen JSONL versions are what's reproducible.

### 3. Sourcing strategies, combined

- **Import** existing data through declared field mappings.
- **Seed expansion:** experts write 20–50 high-quality seed examples; a strong model generates many varied drafts from them. Best default when real data is scarce.
- **Document-grounded generation:** generate Q&A from user documents, storing the source passage so reviewers verify against it rather than from memory.
- **Distillation:** a teacher model answers existing real prompts. Often the best mix: real user questions, high-quality answers.

All model calls in sourcing, scoring, and the agent go through one LLM client abstraction configured per task (model, prompt version, spend limit), and every call's model and prompt version is stored in provenance. *Alternative:* only import - rejected, data volume is usually the problem.

### 4. Automatic quality pass before human review

Order: exact dedup (normalized hash) → near-dup (MinHash/LSH over n-grams, threshold configurable) → rule filters → decontamination against eval/sanity sets → judge scoring with a versioned rubric. Cheap checks run first so the paid judge sees fewer records. Automatic checks only flag and score (spec: data-quality); they never approve, because judge models share the blind spots of generator models. *Alternative:* skip the judge and review everything - doesn't scale past a few hundred records.

### 5. Review queue ordering and sampling

Queue priority: low judge score, user-restored rule flags, and records where signals disagree (e.g. high score but flagged), so experts spend time where automation is least reliable. A configurable random sample of high-scoring records is also queued as an audit of the scorer; its rejection rate is reported and is the signal to fix the rubric. Practical target: experts fully review uncertain records and sample-audit the confident ones, rather than reading everything. *Alternative:* FIFO - wastes expert time on obviously fine records.

### 6. Local review web app

A small web app served on localhost: a Go `net/http` server over the curation store, with server-rendered `html/template` pages and htmx (no JS build step). Templates and static assets are embedded in the binary. Views: queue, record detail (messages, provenance, source passage, flags, score and rationale), inline editor with revision diff, proposal review (single and batch), guidelines, quality report. Keyboard shortcuts for approve/reject/edit/next. Reviewer identity is a name set in local config, recorded on every action; no login, since reviewers are 1–3 people on trusted machines. *Alternatives:* Argilla (needs a Docker server, and agent proposals would be bolted on rather than first-class); CLI-only (excludes non-technical experts).

### 7. Agent as a proposal-only collaborator

The agent works through the same operations layer as the web app and CLI, and every write it makes is a **proposal** (a diff against a specific revision). Only a human accepting a proposal creates a revision, and the agent has no operation to change review state. Proposals against an out-of-date revision are marked stale. Uses:
- single-record fixes from a plain-language instruction in the record view;
- bulk transformations over a filtered set, with a preview of the first few results before the full run and batch accept/reject;
- variant generation from approved records (enter as drafts);
- guideline suggestions from repeated reviewer corrections (accepted by a human).
The agent's context includes current guidelines, the record's source passage, and recent accepted corrections on similar records, so it learns the experts' standards over time without fine-tuning. The same operations are exposed as CLI commands and as an MCP tool server so coding agents such as Claude Code can drive bulk work while the same proposal-only rules apply. *Alternative:* let the agent edit directly with undo - rejected: silent changes to training data are the hardest errors to find later.

### 8. Guidelines as versioned data

Reviewer guidelines and the judge rubric are versioned documents in the store. Each review decision records the guideline version; changing guidelines makes earlier approvals listable for re-review. Guidelines are the main lever for consistency across the 1–3 reviewers.

### 9. Canonical dataset = frozen JSONL snapshot

Building a dataset version takes the current revision of every approved, non-contaminated record and writes JSONL of provider-neutral records: `{id, messages:[{role, content}], metadata:{provenance, revision_id}}`, with an optional `{prompt, chosen, rejected}` shape for preference tuning later. Versions are content-hashed and never change after build. Splits (train/val/test) are deterministic from a seed and the record id, so a record never migrates between splits when data grows. Provider exporters translate canonical → provider format. *Alternative:* store in each provider's native format - rejected, it locks data to a provider.

### 10. Provider adapter interface

Small, capability-declaring interface:
`capabilities()`, `upload_dataset()`, `create_job()`, `get_job()`, `cancel_job()`, `fetch_result()`, `estimate_cost()`.
Adapters declare supported base models, methods, and result type (`hosted_endpoint | adapter_weights | merged_weights`). The run layer checks the run config against capabilities before submitting. Provider job states map to a fixed internal set: `pending, running, succeeded, failed, cancelled`. *Alternative:* wrap a single aggregator SDK - rejected as it hides state mapping and ties us to its coverage. A shared HTTP/retry helper is reused across adapters. A fake adapter ships first so the pipeline is verifiable without spend.

Two kinds of provider fit behind this interface:
- **Managed-job services** (upload a file, create a job, poll it) map one-to-one onto the methods.
- **Client-driven training APIs** such as River AI, where the client runs the training loop itself (`forward_backward`, `optim_step`, `save_weights` over a Python gRPC client; no dataset upload, no job states). The adapter makes the "job" local: `UploadDataset` stages the file in a job directory, `CreateJob` starts a detached worker process (a small Python driver using the provider's client) that tokenizes with the model's chat renderer, runs the SFT loop, saves an inference checkpoint and writes its status to a file; `GetJob` reads that status and reports a worker that died without finishing as `failed`; `CancelJob` signals the worker. The result is the checkpoint path (`adapter_weights`); evaluation samples base and tuned models through the same worker, so no paid deployment is needed. Python (3.12+ for River's client) is required only for this adapter. Credentials reach the worker through its environment, never through files. River publishes no per-token price in its docs, so its estimate is unknown unless a price is configured, and runs then need an explicit override.

### 11. Declarative run config (YAML), validated by a schema

One file per run: provider, base model, method (`sft`, `lora` params), hyperparameters, dataset version, eval suite, gate rule, spend cap, seed. Hyperparameters use neutral names mapped by each adapter, with a namespaced `provider_options` block for provider-only settings. The config plus the dataset hash form the **run manifest** written at submit time, with the provider job id and adapter version. *Alternative:* CLI flags only - rejected, not reproducible.

### 12. Cost and safety guardrails

Training: `estimate_cost()` first; submit requires the estimate under the spend cap and an explicit confirmation flag. Submits are idempotent by manifest hash. Curation: generation, judge scoring, and bulk agent runs show an estimate and stop at their own spend limits. API keys come from environment variables only and are never written to manifests, logs, the store, or the registry. Datasets are scanned for secrets/PII before upload since uploads leave the machine; the same scan runs as a rule filter during curation so problems surface early.

### 13. Evaluation gate

Eval runs the held-out test split and task metrics against the base and fine-tuned models via the provider's inference endpoint (or an OpenAI-compatible endpoint). Metrics are pluggable: exact-match/regex, rubric/LLM-judge, and task-specific functions. A gate rule in the run config decides `promote | reject`; a general sanity set catches catastrophic forgetting. Failing eval cases can be sent back to curation as seeds for targeted generation, but only into new records, never into the test split.

### 14. Local file-based registry

`registry/` holds one JSON record per run: manifest, job id, status, eval results, gate decision, and resulting model identifier/artifact location. Git-tracked (secrets excluded). Lineage continues into curation: dataset version → record revisions → provenance and approver. *Alternative:* MLflow/W&B - deferred; the record schema keeps export easy.

### 15. Implementation language: Go

Go, built as a single static `ft` binary. Choices:

| Concern | Choice | Why |
| --- | --- | --- |
| CLI | `spf13/cobra` | Standard for multi-command Go CLIs |
| Config and schemas | Go structs + `gopkg.in/yaml.v3`, explicit `Validate()` methods | Field-level errors without reflection magic |
| Curation store | `modernc.org/sqlite` via `database/sql` | Pure Go, no cgo, so cross-compiling stays trivial |
| HTTP to providers and LLMs | `net/http` with a shared retry/backoff helper | No SDK lock-in; adapters stay small |
| Review app | `net/http` + `html/template` + htmx, assets via `embed` | One binary, no frontend build |
| Near-duplicates | MinHash/LSH implemented in-repo | Small algorithm; no mature Go library worth depending on |
| Token counting | Pluggable counter: a character-based estimator by default, exact tokenizers added per base model | Go lacks the Hugging Face tokenizer ecosystem |
| Agent tool server | Official MCP Go SDK (`modelcontextprotocol/go-sdk`) | Same operations layer as CLI and app |
| Tests | `go test`, table-driven, `httptest` for providers and the app | Fake model and fake provider as in-repo packages |

Go gives one deployable binary, cheap concurrency for polling jobs and running generation or judge calls in parallel, and strong typing across the many record and config shapes. The cost is a thinner ML ecosystem than Python: there are no first-party provider SDKs or Hugging Face tokenizers, so adapters call provider REST APIs directly and exact token counts need a per-model tokenizer. If a step ever needs Python-only tooling (for example, local evaluation with a Hugging Face model), it runs as an external command behind the same interface rather than changing the core language. *Alternative:* Python - rejected at the user's direction; its ML ecosystem advantage matters little here because training and inference run on hosted services.

### Repo layout (proposed)

```
cmd/ft/             main package (cobra root + subcommands)
internal/
  curation/         store (SQLite), records/revisions/proposals, operations layer
  sourcing/         importers, seed expansion, doc-grounded gen, distillation
  quality/          dedup (minhash), filters, decontamination, judge scoring, report
  reviewapp/        HTTP handlers, templates/ and static/ (embedded)
  agent/            instruction handling, bulk runs, variants, guideline suggestions, mcp server
  llm/              shared LLM client (model, prompt version, cost tracking) + fake
  datasets/         build snapshot, validate, split, export/
  providers/        provider.go (interface), fake/, <provider>/ ...
  runs/             config, manifest, lifecycle, guardrails
  eval/             suites, metrics, gate
  registry/         record schema, store
configs/            run configs, sourcing/generation configs, rubrics
data/               raw/ (inputs), seeds/, documents/, curation.db, canonical/<hash>/ (frozen)
runs/               manifests + logs per run
registry/           run records
testdata/           sample data used by tests and docs
```

## Risks / Trade-offs

- [Synthetic data is homogeneous or wrong in the same way the generator is] → seed diversity, near-dup removal, category coverage targets in the report, grounding in documents, audit sampling of high scores.
- [Judge scores give false confidence] → judge never approves; audit-sample rejection rate reported; rubric versioned and revisable.
- [Experts rubber-stamp agent proposals in bulk] → batch preview, per-record diffs, audit trail shows who accepted what; audit sampling covers agent-edited records too.
- [Guideline drift between reviewers] → versioned guidelines in-app, guideline suggestions from repeated corrections, re-review lists after changes.
- [Mutable store vs. reproducibility] → training reads only frozen, hashed snapshots; store backed up separately.
- [Review app scope creep] → server-rendered pages, no frontend build, single-user assumptions; hosted multi-user is a non-goal.
- [Lowest-common-denominator provider abstraction] → optional capabilities and `provider_options`.
- [Provider APIs change or differ from assumptions, incl. river.ai] → small isolated adapters, contract tests on the fake adapter, opt-in live smoke tests.
- [Cost overrun in generation, judging, agent bulk runs, or training] → estimates and spend limits at every paid step, idempotent submit.
- [Sensitive data leaves the machine] → secret/PII scan during curation and before upload; explicit confirmation; provider retention notes per adapter. LLM calls during curation also send data out, so the configured curation model is chosen with the same care.
- [Eval leakage] → decontamination during curation, deterministic id-based splits, test split never exported for training.

## Open Questions

- Which base model(s) and task to target first (affects seed examples, rubric, first exporter, and eval suite, not the architecture).
- Which LLM to use for generation, judging, and the agent (configurable; affects cost, not structure).
- River AI per-token training prices, and whether a team key with deployment access will be used later for hosted serving (not needed for evaluation).
