# Tasks

## 1. Project scaffolding

- [x] 1.1 Initialize the Go module and the layout from design.md (`cmd/ft`, `internal/{curation,sourcing,quality,reviewapp,agent,llm,datasets,providers,runs,eval,registry}`, `configs/`, `data/`, `runs/`, `registry/`, `testdata/`) with dependencies (cobra, yaml.v3, modernc.org/sqlite, MCP Go SDK) and verify `go build ./...` and `go test ./...` succeed
- [x] 1.2 Add `.gitignore` (built binaries, raw data, `data/curation.db`, `.env`, provider downloads) and `.env.example` listing credential variable names, and verify `git check-ignore .env data/curation.db` matches both
- [x] 1.3 Add the `ft` cobra root command with stub subcommands (`source`, `quality`, `review`, `agent`, `data`, `run`, `eval`, `registry`) and a `Makefile` (`build`, `test`, `lint` via `go vet`); verify `go run ./cmd/ft --help` lists them

## 2. Curation store and operations layer

- [x] 2.1 Implement the SQLite schema (records, append-only revisions, state changes, proposals, quality signals, guideline versions) with migrations; verify a test creates a fresh store and round-trips a record with two revisions
- [x] 2.2 Implement the operations layer (create record, add revision, change state with reason, create/accept/reject proposal with stale detection, list queue) recording author and guideline version on every write; verify tests for each operation, including that rejecting without a reason fails and accepting a stale proposal fails
- [x] 2.3 Enforce that only human authors can set approved/rejected; verify a test where an agent-authored state change is refused
- [x] 2.4 Implement store backup/export to a dated file and verify restore reproduces identical record and revision counts
- [x] 2.5 Document the record lifecycle and states in `docs/curation.md` and verify each documented state transition matches a passing test

## 3. Shared LLM client

- [x] 3.1 Implement the LLM client abstraction (configured model, versioned prompt templates, cost tracking per call, spend limit that stops a job and keeps partial results) with a fake model for tests; verify a job stops at its limit and reports produced count
- [x] 3.2 Record model name and prompt version on every call result; verify provenance fields are populated in tests

## 4. Data sourcing

- [x] 4.1 Implement JSONL/CSV/chat-transcript importers with declared field mappings, creating draft records with provenance; verify unmappable rows are reported with line numbers
- [x] 4.2 Implement seed-expansion generation (seeds + prompt → drafts linked to seeds); verify with the fake model that records link to their seeds
- [x] 4.3 Implement document-grounded Q&A generation storing the source document and passage; verify each generated record references a passage
- [x] 4.4 Implement distillation (teacher answers for prompt-only records, marked model-generated); verify teacher name is stored
- [x] 4.5 Add `ft source import|generate|distill` with cost estimate and confirmation; document usage and when to use each strategy in `docs/sourcing.md` and verify the documented commands run on `data/examples/` with the fake model

## 5. Data quality

- [x] 5.1 Implement exact and near-duplicate detection (normalized hash, in-repo MinHash/LSH, configurable threshold) that marks duplicates rather than deleting; verify tests for whitespace/casing and minor-wording duplicates
- [x] 5.2 Implement configurable rule filters (length, language, refusal, formatting, secret/PII patterns) recording the rule name; verify each rule in tests and that a restored record re-enters the queue
- [x] 5.3 Implement decontamination against eval test and sanity sets; verify a near-match is flagged and cannot be approved
- [x] 5.4 Implement judge scoring with a versioned rubric storing score, rationale, model, and rubric version; verify with the fake model, and that no automatic step ever sets approved
- [x] 5.5 Implement the quality report (counts by state/origin/flag, score distribution, category coverage vs. targets, audit-sample rejection rate) and `ft quality run|report`; document in `docs/quality.md` and verify the documented report renders for the example data

## 6. Expert review app

- [x] 6.1 Implement the review app skeleton (`net/http`, embedded `html/template` templates and htmx) served on localhost with reviewer name from local config; verify `ft review serve` starts and an `httptest` check loads the queue page
- [x] 6.2 Implement the prioritized queue (low score, restored flags, signal disagreement first) with filters and audit sampling of high scorers; verify ordering and sampling rate in tests
- [x] 6.3 Implement the record view (messages, provenance, source passage, flags, score and rationale) with approve, reject-with-reason, needs_changes; verify via `httptest` tests that each action records reviewer and time
- [x] 6.4 Implement inline editing creating new revisions with a diff view of revision history; verify an edit produces a revision and a correct diff
- [x] 6.5 Implement keyboard shortcuts (approve, reject, edit, next); verify via an app test that the approve shortcut advances to the next record
- [x] 6.6 Implement versioned guidelines view/editor and the "approved under older guidelines" re-review list; verify in tests
- [x] 6.7 Write a reviewer quick-start in `docs/review.md` and verify a first-time walkthrough on the example data matches it

## 7. Agent-assisted editing

- [x] 7.1 Implement single-record agent instructions producing a proposal diff with explanation, using guidelines, source passage, and recent similar corrections as context; verify with the fake model that the record is unchanged until accepted
- [x] 7.2 Add the agent panel and proposal review (accept/reject, stale marking) to the record view; verify an accepted proposal creates an agent-authored, reviewer-accepted revision
- [x] 7.3 Implement bulk transformations over a filtered set with cost estimate, preview of the first results, and batch accept/reject/step-through; verify nothing changes until accepted
- [x] 7.4 Implement variant generation from approved records as linked drafts; verify provenance points to the parent
- [x] 7.5 Implement guideline suggestions from repeated corrections, applied only on acceptance; verify with seeded corrections
- [x] 7.6 Expose agent operations via `ft agent` CLI and an MCP tool server with proposal-only rules and no approve/reject tool; verify an MCP client test can create but not apply or approve changes
- [x] 7.7 Document agent usage (in-app, CLI, and connecting Claude Code to the MCP server) in `docs/agent.md` and verify the MCP connection steps work as written

## 8. Dataset build and preparation

- [x] 8.1 Implement dataset build: snapshot current revisions of approved, non-contaminated records into content-hashed `data/canonical/<hash>/` JSONL with provenance and revision ids, reporting excluded counts by state; verify identical approved revisions produce the same hash and later edits don't alter a built version
- [x] 8.2 Implement validation (schema, duplicate ids, token-length limit via a pluggable token counter with a character-based default estimator); verify an over-length record blocks the dataset in tests
- [x] 8.3 Implement deterministic id+seed splitting and cross-split duplicate-content detection; verify adding records never moves existing ones and a leak is reported
- [x] 8.4 Implement the pre-upload secret/PII scan with confirmation override; verify a fake API key blocks upload in tests
- [x] 8.5 Implement the exporter interface plus an OpenAI-style chat JSONL exporter that excludes the test split; verify output contains only train/val records
- [x] 8.6 Document the canonical format and `ft data build|validate|export` in `docs/datasets.md` and verify the documented commands run on the example store

## 9. Provider adapter layer

- [x] 9.1 Define the adapter base interface, capability model, normalized job states, and result types; verify a contract test suite that any adapter can be run against
- [x] 9.2 Implement the shared `net/http` helper with backoff on timeouts/429/5xx, no retry on job creation, and credential redaction in logs; verify with a mocked transport
- [x] 9.3 Implement credential loading from environment with a clear missing-variable error before any network call; verify in tests
- [x] 9.4 Implement the offline fake provider (simulated lifecycle, cost estimate, fake result); verify it passes the contract suite with no network access
- [x] 9.5 Document how to add a provider in `docs/providers.md` and verify the steps match the fake provider's implementation

## 10. Fine-tuning runs

- [x] 10.1 Implement the run config schema (provider, base model, method, neutral hyperparameters, `provider_options`, dataset version, eval suite, gate rule, spend cap, seed); verify invalid configs report every bad field
- [x] 10.2 Implement pre-submit checks: config vs. adapter capabilities, cost estimate vs. spend cap, explicit confirmation flag; verify each refusal path with the fake provider
- [x] 10.3 Implement manifest writing and manifest-hash idempotency; verify a double submit reuses the existing job
- [x] 10.4 Implement `ft run submit|status|cancel|resubmit`; verify a full fake-provider run reaches succeeded and a cancel reaches cancelled
- [x] 10.5 Add `configs/example-fake.yaml` and document the run workflow in `docs/runs.md`; verify the documented commands complete against the fake provider

## 11. Evaluation gate

- [x] 11.1 Implement the inference client abstraction (provider endpoint or OpenAI-compatible) with fixed generation settings; verify with a fake model
- [x] 11.2 Implement metrics: exact match, regex, custom function, and model-judged rubric recording judge model/prompt; verify unit tests per metric
- [x] 11.3 Implement base-vs-tuned evaluation on the test split and sanity set, saving all outputs; verify a metric can be recomputed from saved outputs without model calls
- [x] 11.4 Implement gate rule evaluation producing promote/reject with deciding numbers; verify promote, insufficient-improvement, and sanity-regression cases
- [x] 11.5 Implement sending failing eval cases back to curation as seed drafts (never into the test split); verify in tests
- [x] 11.6 Ship a small default sanity set and document eval/gate config in `docs/evaluation.md`; verify the documented example runs against fake models

## 12. Model registry

- [x] 12.1 Implement the run record schema and file store in `registry/`; verify a completed fake run produces a record with all required fields
- [x] 12.2 Implement `ft registry show|lineage|promoted`, with lineage reaching dataset version and record revisions/approvers; verify from a model id back to dataset hash, job id, and an approver, and that only promoted models list
- [x] 12.3 Add a secret scan test over `registry/`, `runs/`, and dataset outputs; verify it fails when a credential value is planted

## 13. First real provider and end-to-end check

- [x] 13.1 Implement the River AI adapter as a client-driven provider: a Python worker (river_client) for training and sampling, driven by the Go adapter through a job directory; verify it passes the contract suite against a mocked `river_client` module
- [ ] 13.2 Add an opt-in live smoke test (`FT_LIVE=1`, `RIVER_API_KEY`) that trains a tiny LoRA on the smallest River model for one step and samples the checkpoint; verify it reaches succeeded when run with real credentials
- [x] 13.3 Run the full flow end to end in CI with fake model and fake provider (import + generate → quality → scripted review approvals and an accepted agent proposal → build → submit → eval → gate → registry); verify it passes from a clean checkout

## Workflow follow-up

- Archive the change after review, then confirm the main specs exist under `openspec/specs/`.
