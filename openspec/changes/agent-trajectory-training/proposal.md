# Proposal

## Why

The user's agent works through a harness: a system prompt, a set of MCP tools, and a model that calls them over several steps. The pipeline today can only curate, train and evaluate single chat exchanges. Its data model has no tool calls, its checks and judge look at the final answer, the River worker trains on the last assistant turn, and evaluation scores one completion. To fine-tune a model for that harness, every stage has to handle whole agent sessions, and evaluation has to run the model in the harness rather than comparing text.

## What Changes

- **A first gate on River:** a live smoke test confirms that River's chat renderer for the chosen base model can train on tool calls, with loss only on assistant turns. If it can't, the plan changes before any other work (see design, Open questions).
- **Agent sessions as records:** messages can carry tool calls and tool results, and each message has a train flag. Each record pins the set of tool definitions it was made with, by content hash. Existing chat records are unchanged: they are sessions without tools.
- **Import of harness logs:** OpenAI-style chat with `tool_calls` and Anthropic messages with `tool_use`/`tool_result` blocks, logged by the harness client. The MCP server alone can't supply sessions: it never sees the task or the model's turns. Each imported session keeps its harness version and tool-set hash as provenance.
- **A built-in harness runner:** `ft` drives a model through tools in a sandbox and records complete sessions. Rollout evaluation, self-training rounds and "regenerate from a step" all use it.
- **Session checks:** structural rules (the tool exists in the pinned set, arguments match its schema, every call has exactly one result, nothing comes after the final answer, step and loop limits), plus task-success verifiers that check the sandbox's end state. These replace answer-only rules for sessions; the judge rates the process, not just the final text.
- **Session review:** the review app shows a session as a step timeline. Reviewers can mask single steps out of training, edit a tool call's arguments, or ask the agent to regenerate from a step. Publishing a new tool-set version lists sessions made with older versions for re-review, like guidelines do today.
- **Session training:** dataset builds and exports carry tool definitions and per-message train flags. The River worker trains on every flagged assistant turn and never on tool results or user turns. Providers declare whether they support tool-call training, and runs that need it are refused where it's missing.
- **Rollout evaluation:** a new evaluation mode runs the base and tuned models inside the harness against a sandbox on held-out tasks. It reports task success rate, invalid tool-call rate, steps and cost per task, and attempts at disallowed actions. The gate becomes "success improved and invalid calls did not increase", alongside the existing chat sanity set.
- **Self-training rounds:** sample sessions from a tuned model in the sandbox, keep those that pass the verifiers, send a sample to human review, and build the next dataset version from them, with lineage recording the round. Accepted versus rejected agent proposals on the same record are exported as preference pairs for later use.
- **Out of scope:** reinforcement learning on River. Its client-driven API makes it possible later; this change keeps training supervised.

## Capabilities

### New Capabilities
- `agent-sessions`: how multi-step agent sessions are represented, imported, pinned to tool definitions, and exported for training.
- `session-quality`: automatic checks and task-success verifiers that decide whether a session can enter review.
- `session-review`: how experts read, mask, correct and re-review agent sessions in the review app.
- `session-training`: training on sessions with a provider: tool-call support, per-turn loss masking, and the River gate.
- `rollout-evaluation`: evaluating a model by running it in the harness against a sandbox, and the promotion gate on task success.
- `self-training-loop`: rounds of sampling, verification, review and retraining, and preference pairs from reviewer decisions.

### Modified Capabilities
None in `openspec/specs/`: the capabilities this change builds on (dataset-preparation, data-quality, expert-review, provider-adapter, evaluation-gate, model-registry) are still in the unarchived change `foundation-finetune-pipeline`. The new capabilities extend them for sessions without changing their chat behavior. When the foundation change is archived, this change's specs can be merged into them if that reads better.

## Impact

- **Code:**
  - `internal/curation`: message schema, tool-set table, migration.
  - `internal/sourcing`: log importers.
  - `internal/quality`: session rules, verifiers.
  - `internal/reviewapp`: session timeline, step masking.
  - `internal/datasets`: build, validate, export.
  - `internal/providers` (capability flag) and the River worker.
  - `internal/eval`: rollout mode, sandbox interface.
  - `internal/registry`: round lineage.
  - `cmd/ft`: new import, sandbox, round and preference commands.
- **Data:** a store migration adds optional fields; existing records and dataset versions keep their hashes.
- **Dependencies:** a JSON Schema validator for tool arguments. A sandbox for the curation MCP tools is built in; other harnesses plug in their own.
- **Cost:** rollout evaluation and self-training sample many sessions, so both run under the existing spend limits and cost confirmations.
- **Depends on:** `foundation-finetune-pipeline` (task 13.2, the live River smoke test, should pass before the River gate here).
