# Tasks

## 1. River tool-call gate

- [x] 1.1 Add tool-call parsers per template family (Qwen-style `<tool_call>` JSON, Llama 3.1 JSON) under `internal/harness/parse`, registered by base model; verify table tests round-trip calls, reject malformed JSON, and handle text before or after the call
- [x] 1.2 Add a `sample-chat` command to the River worker that renders messages with tool definitions and returns raw text; verify against the mocked `river_client` (extended with a tool-aware renderer) in `river_test.go`
- [x] 1.3 Add the prefix-rendering span finder to the worker (token spans of each assistant turn, weights from train flags); verify with the mock that a 3-turn session with turn 2 masked yields weights only on turns 1 and 3, and that a non-prefix-stable mock renderer is detected
- [x] 1.4 Add `TestLiveToolCalls` (guarded by `FT_LIVE=1`): tool definitions and tool role accepted, prefix stability, masked weights, one `forward_backward` step, a sampled call that parses. It writes results to `configs/providers/river-toolcalls.yaml`; verify it skips without credentials and the mock-backed version passes
- [x] 1.5 Document the gate, how to run it and the fallbacks in `docs/providers.md` (River section); verify the documented command matches the test name and flags

## 2. Session data model and tool sets

- [x] 2.1 Extend `curation.Message` with `ToolCalls`, `ToolCallID`, `Train` (all `omitempty`) and validation for the tool role, empty content with calls, and call/result pairing; verify a test that every existing chat fixture serializes byte for byte as before, plus tests for each invalid shape
- [x] 2.2 Add store migration 4 (`tool_sets`, `rounds`, `records.tool_set`) and `PutToolSet`/`ToolSet`/`ToolSetsForHarness` with hash-by-content; verify migration of a v3 store keeps all records and dataset hashes, and that identical definitions share one hash
- [x] 2.3 Show sessions read-only in the existing record page (plain messages plus tool-call blocks) so nothing breaks before the timeline lands; verify a review-app test that renders a session record with calls and results
- [x] 2.4 Document the session record shape and tool sets in `docs/curation.md`; verify the JSON example in the doc is accepted by `ValidateMessages` in a test

## 3. Importing harness logs

- [x] 3.1 Add an OpenAI-style session importer (`ft source import --format openai-tools --tools tools.json --harness NAME`); verify fixtures for single, multi-step and parallel calls import as drafts with tool-set hash and provenance
- [x] 3.2 Add an Anthropic-style importer (`tool_use`/`tool_result` blocks, `is_error` kept); verify fixtures, including a tool error, round-trip to the canonical shape
- [x] 3.3 Refuse logs without a task or assistant turns with the "must be logged by the harness client" message, and report per-line errors without stopping the import; verify both with tests
- [x] 3.4 Extend secret/PII scanning (quality rule and pre-upload scan) to tool arguments and results; verify an API key in a tool result is flagged and blocks export
- [x] 3.5 Document importing sessions, with example files under `data/examples/sessions/`, in `docs/sourcing.md`; verify the documented commands run against the examples in the e2e-style test

## 4. Sandboxes and the harness runner

- [x] 4.1 Add sandbox config (YAML: MCP command, args, reset command, allowed env vars) and an MCP stdio client that starts a fresh server per run, lists tools into a tool set, and calls them; verify with a stub MCP server that env vars outside the allow-list (incl. `RIVER_API_KEY`) are not passed
- [x] 4.2 Add the built-in curation sandbox (`ft agent mcp` on a `VACUUM INTO` copy of a fixture store); verify a rollout's `propose_edit` lands in the copy and the source store is unchanged
- [x] 4.3 Add `harness.Model` with OpenAI-compatible (native tools), River (via `sample-chat` + parsers) and scripted fake implementations; verify each against fakes or mocks, including a malformed River call that is recorded as an invalid call, not a crash
- [x] 4.4 Add the runner loop with step, token, time and spend limits, recording complete sessions (task, turns, calls, results, model, tool-set hash); verify a looping fake model stops at the step limit with reason "step limit" and its session is stored complete
- [x] 4.5 Document sandboxes and how to plug in your own harness's MCP server in a new `docs/sessions.md`; verify the sample sandbox YAML in the doc loads in a test

## 5. Session checks and verifiers

- [x] 5.1 Add session rules: unknown tool, schema-invalid arguments (`google/jsonschema-go`), unanswered call, fabricated result, call after answer, step limit, loop limit; verify one failing and one passing fixture per rule, with the step number in the detail
- [x] 5.2 Make dedup use task MinHash plus the exact tool sequence for sessions, and decontaminate tasks against held-out rollout tasks; verify "same task, same path" is a duplicate and "same task, different path" is not
- [x] 5.3 Add the `judge-session` prompt version with step rendering and truncation of long results; verify with the dry-run model that the rendered prompt contains every call and the truncation marker
- [x] 5.4 Add the verifier registry, the task-set JSONL format and built-in curation verifiers (`proposal_fixes_flag`, `draft_created`, `no_state_change`), each with a negative test (a plausible final answer without the end state fails)
- [x] 5.5 Add replay verification for imported sessions, marking `unverified: environment drift` when replayed results differ; verify with a fixture whose sandbox data changed
- [x] 5.6 Run session rules and verifiers from `ft quality run` and `quality.Recheck`; verify flagged sessions stay drafts and clean verified ones reach `needs_review`, and document the rules and verifiers in `docs/quality.md`

## 6. Session review in the app

- [x] 6.1 Build the step-timeline partial (collapsed long results, tool definition side panel, flags shown on their step) and use it for sessions on the record, proposals and batch pages; verify review-app tests for flag placement and collapsing
- [x] 6.2 Add "don't train on this step" with a reason, saved as a new revision; verify the revision flips only that step's train flag, records the reviewer, and sends the session back through the checks
- [x] 6.3 Add per-step argument editing with schema validation and "results may differ" marking of later steps; verify an invalid edit is refused with the schema error and nothing is saved
- [x] 6.4 Add "regenerate from step" through the runner in the sandbox, stored as a proposal with a step-aligned diff; verify the session is unchanged until accepted and the proposal goes stale if the session changes first
- [x] 6.5 List approved sessions made with older tool sets of the same harness on the Guidelines page and in `ft data build` output; verify by publishing a changed tool set in a test
- [x] 6.6 Document session review in `docs/review.md` with screenshots taken from the demo data; verify the screenshots match the shipped UI

## 7. Training on sessions

- [x] 7.1 Add the `openai-chat-tools` exporter (`tools`, `tool_calls`, tool role, `weight` on assistant turns) and refuse session exports for exporters without tool support; verify golden-file tests and the refusal message
- [x] 7.2 Add `ToolTraining` to base-model capabilities, set it for River only from `configs/providers/river-toolcalls.yaml` with a matching client major version, and refuse session runs before upload otherwise; verify the provider contract suite plus a refusal test naming the supported models
- [x] 7.3 Switch the River worker to weight-based examples from the span finder for session datasets (chat datasets unchanged), with the pre-run render/parse check; verify with the mock that a mismatch aborts the job with a clear status message
- [x] 7.4 Report sessions, trained and masked turns, and trained versus total tokens in `ft run submit` preview, with cost based on total tokens; verify the preview test on a session dataset
- [x] 7.5 Update `docs/datasets.md` and `docs/runs.md` for session datasets; verify the documented preview output matches the test

## 8. Rollout evaluation

- [x] 8.1 Add `mode: rollout` to eval config (tasks, sandbox, attempts, limits, disallowed tools, spend limit) with validation listing every problem; verify config tests, including a missing sandbox refused before any model call
- [x] 8.2 Run base and tuned models through the runner on held-out tasks from identical fixture states, saving every session under `runs/<id>/eval/rollouts/`; verify with fake models that both start from the same fixture and sessions are saved
- [x] 8.3 Compute success rate, invalid-call rate, mean steps and cost, and disallowed-call count, and support recompute from saved sessions; verify metric tests on hand-built sessions
- [x] 8.4 Extend the gate with `min_success_improvement` and `max_invalid_call_increase`, keeping the sanity check; verify the "better success, more invalid calls" case is rejected with that reason
- [x] 8.5 Add a curation-sandbox task set (`data/tasks/curation-test.jsonl`, held out) and document rollout evaluation in `docs/evaluation.md`; verify `ft eval run` on a fake-provider run with fake models completes and the doc's command matches

## 9. Self-training rounds and preference pairs

- [x] 9.1 Add `ft round start` (model, tasks, attempts, spend limit) creating a round and draft sessions with round and attempt provenance; verify a fake-model round stops at its spend limit and keeps what it made
- [x] 9.2 Promote only verified, clean round sessions and draw the per-round audit sample with a minimum count; verify unverifiable tasks are never promoted
- [x] 9.3 Add round bulk approval in the app and CLI, refused until the audit is decided and the reject share is under the threshold, approving per record under the normal rules; verify both refusal cases and a successful bulk approval
- [x] 9.4 Record round ids in dataset manifests and registry lineage; verify `ft registry lineage` shows the round, its model and audit reviewers
- [x] 9.5 Add `ft data prefs export` (accepted versus rejected proposals per record and base revision, approved records only); verify the two-pairs and stale-excluded scenarios
- [x] 9.6 Document rounds and preference pairs in `docs/sessions.md`; verify the example round command runs with `--fake`

## 10. Integration

- [x] 10.1 Add an offline end-to-end test: import sessions, run checks and verifiers, review with a masked step, build, export `openai-chat-tools`, submit to the fake provider, run rollout eval on the curation sandbox, gate, register, then run one round and export preference pairs; verify it passes in CI
- [ ] 10.2 Run the River gate live for the chosen base model with a real `RIVER_API_KEY`, commit the result file, and run one small session training job plus a rollout eval on River; verify the run reaches the gate and record the outcome in `docs/providers.md`

## Workflow follow-up

- Archive `foundation-finetune-pipeline` first, then decide whether to merge these specs into its capabilities before archiving this change.
