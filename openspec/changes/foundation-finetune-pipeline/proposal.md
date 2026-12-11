# Proposal

## Why

This repo exists to fine-tune open-weight LLMs through hosted fine-tuning services (river.ai, Together, Fireworks, and similar) instead of self-managed GPUs. Each service has its own dataset format, job API, and artifact story, so without a shared foundation every experiment becomes provider-specific scripting that is hard to reproduce, compare, or migrate. We need that foundation before the first real training run.

Data is the bigger bottleneck: model quality is bounded by the training set, and building one means sourcing or generating examples, removing junk and duplicates, and getting domain experts to check and fix them. Done by hand in spreadsheets or raw JSONL, this is slow, loses track of who changed what, and doesn't scale. The foundation needs a curation workflow where tools and an AI agent do the heavy lifting and experts spend their time on judgment.

## What Changes

- Add a data curation stage ahead of training: ingest and synthetic generation with provenance, automatic quality filtering and scoring, expert review in a local web app, and agent-suggested edits that a human accepts or rejects.
- Keep every record's edit and review history; only expert-approved records can enter a training dataset.
- Define a provider-agnostic fine-tuning pipeline: dataset preparation → validated upload → training job → evaluation → registered result.
- Introduce a canonical, provider-neutral dataset format, with per-provider export.
- Introduce a thin provider adapter interface so services are swappable and new ones are cheap to add.
- Make every run reproducible from a single declarative run config, with versioned data and a recorded manifest.
- Gate promotion of a fine-tuned model on evaluation against the base model and a held-out set.
- Track runs, datasets, and resulting model identifiers in a local, file-based registry.

## Capabilities

### New Capabilities
- `data-sourcing`: importing records from existing sources and generating synthetic/distilled records from seeds or documents, with provenance on every record.
- `data-quality`: automatic deduplication, rule filters, model-based quality scoring, and decontamination against evaluation data.
- `expert-review`: review queue, record review states, prioritized and audit sampling, reviewer guidelines, and a full edit/review audit trail, used through a local web app.
- `agent-assisted-editing`: an AI agent that proposes record edits, bulk transformations, and new variants as reviewable diffs, never approving its own work.
- `dataset-preparation`: canonical dataset format, building versions from approved records only, validation, splitting, versioning, and export to provider formats.
- `provider-adapter`: uniform interface for uploading data, launching/monitoring/cancelling jobs, and retrieving results across hosted services.
- `finetune-runs`: declarative run config, run lifecycle, cost guardrails, and reproducibility manifest.
- `evaluation-gate`: held-out evaluation of base vs. fine-tuned model and pass/fail promotion criteria.
- `model-registry`: record of runs, datasets, and resulting model identifiers with lineage.

### Modified Capabilities
<!-- None: greenfield project, no existing specs. -->

## Impact

- New code in an empty repository: CLI/library, provider adapters, config schemas, local registry, a curation store (single SQLite file), and a local review web app.
- External dependencies: an LLM API for synthetic generation, quality scoring, and the editing agent; hosted fine-tuning provider APIs and API keys (secrets must never be committed or logged).
- Cost: training jobs spend real money; guardrails are part of the design.
- River AI is the first real provider. Its API is client-driven (a Python training-loop client, not a jobs API), so its adapter runs a local Python worker; other providers stay possible behind the same interface. The target model, task, and dataset are not fixed by this change. Reviewers are 1–3 people working locally, so the review app has no login or hosting; reviewer identity is a configured name recorded in the audit trail.
