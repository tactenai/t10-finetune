# Design

## Context

See proposal.md (Why) and the six specs for required behavior. This design covers how the existing pieces stretch to sessions. It builds on the foundation change (`foundation-finetune-pipeline`), whose current code has these constraints:

- **Messages:** `curation.Message` is `{Role, Content}`, and `ValidateMessages` allows only system, user and assistant with non-empty content. Messages are stored as JSON in `revisions.messages`, so new optional fields need no column change.
- **Approval rules** (fixed in the last round): any new revision sends a record back to draft and clears its check results, and approval requires `needs_review` with no active flag. Step masking and argument edits inherit this for free, because both are revisions.
- **Checks** (`internal/quality`):
  - Rules look at the last answer only.
  - Dedup and decontamination compare user text with MinHash.
  - `quality.Recheck` runs single-record checks after an edit.
- **Export:** the `openai-chat` exporter writes `{"messages": [...]}` only.
- **River:**
  - The worker trains through `get_renderer(model).build_training_example(messages)`, which (as written) trains on the final assistant turn.
  - Sampling sends `build_prompt_str(messages)` text and returns text.
  - Whether River's renderers support tool definitions, tool calls and a tool role is **unverified**.
- **Evaluation:** `eval.Model.Generate(msgs) string` produces one completion. The gate compares one task metric plus a sanity drop.
- **MCP tools:** the curation MCP tools live in `internal/agent/mcp.go` as handlers on `MCPServer`, built on the MCP Go SDK. The SDK already pulls in `github.com/google/jsonschema-go`.

## Goals / Non-Goals

**Goals:**
- One record type for chat and sessions. Chat is a session without tools, and existing records, hashes and datasets don't change.
- Every training token traceable to a human-approved revision, and every masked turn to the reviewer who masked it.
- The user's own harness plugs in through MCP, the interface it already uses, without code changes in `ft`.
- Supervised training first. Everything is built so that RL can reuse the runner, sandboxes and verifiers later.

**Non-Goals:**
- RL or any custom loss on River (deferred, per proposal).
- Hosting the user's harness or its real tools. `ft` only talks to sandboxed copies.
- Multimodal tool results (images, files). Text and JSON only.
- Parallel tool calls inside one assistant turn beyond what the base model's template supports. They are stored, but the River gate decides whether they train.

## Decisions

### 1. Extend `Message` in the OpenAI shape; tool sets as a separate table

`Message` gains optional fields, all `omitempty`:
- `ToolCalls []ToolCall{ID, Name, Arguments json.RawMessage}`;
- `ToolCallID string`, for `role: "tool"`;
- `Train *bool`: `nil` means on for assistant messages and off for everything else.

Because every new field is `omitempty`, a chat record serializes byte for byte as before, so content hashes and dataset versions are unchanged.

A new table `tool_sets(hash PRIMARY KEY, harness, label, definitions JSON, created_by, created_at)` holds definitions once. `records` gains `tool_set TEXT DEFAULT ''`. Validation allows `role: "tool"`, allows empty content on assistant turns that have calls, and checks that call ids pair up.

**Alternatives:**
- **Anthropic content blocks as the internal shape.** Richer, but every exporter and the River renderer path expects OpenAI-style `tool_calls`, so we would convert twice.
- **Masks in a side table.** That breaks "a revision is the whole truth": a mask has to move with the revision and be diffable, so it lives on the message.

### 2. Harness runner inside `ft`; sandboxes are MCP servers

A new `internal/harness` package runs the loop:

```
task ─► model.Step(messages, tools) ─► tool calls? ─► sandbox.Call(name, args) ─► append results ─► repeat
                                     └─ final answer ─► stop (or step / token / time / spend limit)
```

It records the complete session (agent-sessions spec) and is used by rollout evaluation, rounds and regenerate-from-step.

A **sandbox** is defined in YAML as an MCP stdio server command plus a reset command that restores its fixture data. `ft` starts a fresh server per rollout, lists its tools (which become the tool set), and calls them over MCP. This is how the user's own harness plugs in: point `ft` at their MCP server running on fixture data.

The built-in **curation sandbox** is `ft agent mcp` against a `VACUUM INTO` copy of a fixture store. Each rollout gets its own copy, so the user's store is never touched.

The sandbox process is given only the environment variables listed in its config, and never `RIVER_API_KEY`, `FT_LLM_*` or the reviewer name.

**Alternative:** in-process Go tool fakes. Faster, but they would drift from the real tools and couldn't cover the user's harness.

### 3. Model adapters for agent steps

A new `harness.Model` interface: `Step(ctx, msgs, tools) (Message, Usage, error)`, returning an assistant message with parsed tool calls. Implementations:

- **OpenAI-compatible endpoints** (teacher models, API models): pass `tools` natively.
- **River base and checkpoint models:** the worker gains a `sample-chat` command that renders with tools, samples, and returns raw text. A Go-side **tool-call parser per template family** (for example Qwen-style `<tool_call>{json}</tool_call>`, or Llama 3.1 JSON calls) turns that text into `ToolCalls`. Parsers are registered per base model, and a model without a parser can't be used for rollouts.
- **The fake model:** scripted steps, for tests.

**Why parse in Go:** River's sample API returns text. Keeping parsing in Go makes it testable without the service, and the River gate (decision 6) checks the round trip.

### 4. Session checks dispatch on record type

`quality.CheckRules` branches: a record with a tool set gets the session rules from the session-quality spec, plus the existing secret/PII rules extended to tool arguments and results. Chat records keep today's rules.

- **Argument validation** uses `github.com/google/jsonschema-go`, already in the module graph through the MCP SDK.
- **Dedup key:** MinHash of the task plus the tool sequence as an exact string. Two records are duplicates only if both match.
- **Decontamination:** compares tasks against held-out rollout tasks as well as the chat eval sets.
- **Judge:** a new prompt version `judge-session` renders the steps. Long tool results are truncated with a marker to bound cost.
- **`quality.Recheck`** works for sessions unchanged; it just runs the session rules.

### 5. Verifiers are named Go functions over sandbox end state

The task-set JSONL format is `{id, task, sandbox, fixture, verifier, verifier_args, split}`. A verifier is registered by name: `func(ctx, env SandboxState, session, args) (pass bool, reason string)`.

`SandboxState` is a read-only MCP client onto the finished sandbox, so verifiers use the same tools a model would, plus optional read-only "inspection" tools the sandbox declares.

**Built-ins for the curation sandbox:**
- `proposal_fixes_flag`: a pending proposal exists whose messages pass the rule that flagged the record;
- `draft_created`: in a category, with a parent;
- `no_state_change`: nothing was approved or rejected, which agents can't do anyway; this is a regression guard.

**Imported sessions** are verified by **replay**: re-run their recorded calls in a fresh sandbox. If a replayed result differs from the logged one, the session is marked `unverified: environment drift` instead of failing. A changed fixture shouldn't count against the session.

**Alternative:** an LLM judge deciding success. It's cheaper to set up, but unreliable exactly where it matters (a confident wrong summary), so the judge only rates the process (decision 4).

### 6. Training: OpenAI fine-tuning format with weights; River masks by prefix rendering

- **Exporter:** `openai-chat-tools` writes `{"tools": [...], "messages": [... with "tool_calls", role "tool", and "weight": 0|1 on assistant messages]}`. This is the published OpenAI fine-tuning shape, so non-River providers can use it as is.
- **Provider capabilities:** `Capabilities.BaseModels[i]` gains `ToolTraining bool`. `runs.Prepare` refuses a session dataset otherwise, before upload.
- **River worker per-turn masking:**
  1. Render the conversation with tools.
  2. Find each assistant turn's token span by rendering the prefix before and after it and taking the difference in token counts.
  3. Set the weight to 1 on spans whose train flag is on, and 0 elsewhere.

  This works for any template that is *prefix-stable*. The gate checks that before trusting it.
- **Before each run,** the worker renders the first example, re-parses its tool calls with the decision-3 parser, and aborts on a mismatch (session-training spec).
- **The gate** is a live test, `FT_LIVE=1 go test ./internal/providers/river -run TestLiveToolCalls`. Per base model it checks:
  - the renderer accepts tool definitions and a tool role;
  - rendering is prefix-stable;
  - masked tokens get weight 0;
  - one `forward_backward` step succeeds;
  - a sampled tool call parses.

  Passing results are written to `configs/providers/river-toolcalls.yaml` (model, river-client version, date) and committed. The adapter sets `ToolTraining` only for models listed there with a matching client major version.

**Alternatives:**
- **Trust `build_training_example` to mask correctly.** That would be silent training on tool results if it's wrong.
- **Tokenize locally with HF tokenizers.** That adds a heavy dependency and could diverge from River's renderer.

### 7. Rollout evaluation as a second eval mode

The eval config gains:

```yaml
mode: rollout
tasks: data/tasks/curation-test.jsonl
sandbox: curation
attempts: 1
limits: {steps: 12, tokens: 8000, seconds: 120}
disallowed_tools: [...]
spend_limit_usd: ...
```

The runner evaluates base and tuned models on the same tasks from identical fixture states, and saves every session under `runs/<id>/eval/rollouts/`. Results add `Agent{SuccessRate, InvalidCallRate, MeanSteps, MeanCostUSD, DisallowedCalls}` per model, and recompute works from the saved sessions.

The gate gets new fields, `min_success_improvement` and `max_invalid_call_increase: 0`, while the chat sanity set still runs. Held-out tasks have `split: test`, and `ft data build` refuses to include sessions whose task matches one (decontamination).

### 8. Rounds and preference pairs reuse existing machinery

- **Rounds:** `ft round start --model M --tasks T --attempts N --spend-limit X` creates a `rounds` row (`id`, `model`, `task-set hash`, `created_by`) and runs the harness runner. Each session is stored as a draft with `Provenance.Round` and `Attempt`.
- **After a round,** `quality run` is extended to run verifiers for round sessions. Verified, clean sessions are promoted, and an audit sample is drawn with the existing audit signal, plus a per-round minimum.
- **Bulk approve** (`/rounds/<id>/approve-rest`) refuses until every audit session is decided and the audit reject share is under the threshold. It still calls `SetState` per record, so the approval rules apply.
- **Lineage:** dataset manifests record round ids per record, and the registry lineage shows them.
- **Preference pairs:** `ft data prefs export` reads `proposals` grouped by `(record_id, base_rev)` and pairs accepted with rejected. It only exports records currently approved, and writes DPO-style JSONL: `{prompt, chosen, rejected, meta}`.

### 9. Review UI: a step timeline component

- **Timeline:** a new template partial renders sessions. Tool results are collapsed past ~20 lines, and the tool definition opens in a side panel.
- **Masking:** each assistant step has a "Don't train on this step" toggle that saves a revision flipping its `Train` flag, with a reason field.
- **Argument edits** reuse the edit form for one step, with schema validation on save. Later steps are marked "results may differ" by a revision note, not by changing them.
- **Regenerate from step** calls the harness runner with the prefix in the curation or configured sandbox, and stores the result as a proposal (`proposals.messages` = full new message list), so stale checks and acceptance work unchanged.
- **Diffs:** the step diff aligns by step index and shows changed arguments and results.

## Risks / Trade-offs

- [River renderers lack tool support for the chosen model] → The gate fails cleanly and session runs are refused for that model. Fallbacks, in order: a base model whose renderer passes; render tool calls as plain text in a documented template (trains a text format the harness must parse); or another provider via the `openai-chat-tools` exporter.
- [Prefix rendering isn't stable for a template, so masks land on the wrong tokens] → The gate checks stability per model. The pre-run render/parse check catches drift after a client upgrade, because results are pinned to the client major version.
- [Sandboxes drift from production tools, so the model learns the fixture, not the job] → Tool sets are pinned by hash and re-review is listed when they change. Replay marks drifted sessions unverified rather than failed. Task sets are versioned with their fixtures.
- [Verifiers are too weak, so rounds keep sessions that only look successful] → A human audit gates every round's bulk approval. Each verifier ships with negative tests (a plausible answer without the end state must fail).
- [Prompt injection in tool results steers the model in rollouts] → Sandboxes hold only fixture data with no credentials and no network beyond what their config allows. Disallowed-tool attempts are counted and gate promotion.
- [Cost: rollouts and rounds multiply sampling] → Every runner call goes through the existing `llm.Budget` and spend limits, with cost confirmation. Rounds stop at their limit and keep what they made.
- [Long sessions inflate judge and training cost] → Judge truncation of tool results. The submission preview shows total versus trained tokens.
- [Two record kinds complicate every stage] → One `Message` type and dispatch on `tool_set != ""` in a few places (checks, export, timeline). Chat code paths stay as they are and keep their tests.

## Migration Plan

1. **Store migration 4:**
   - add the `tool_sets` and `rounds` tables;
   - add `records.tool_set` (default empty);
   - widen validation.

   The automatic pre-migration backup from the last change applies. Existing records are untouched: the new fields are `omitempty` and their hashes are unchanged.
2. **Old binaries** opening a migrated store see `user_version` 4 and run no migrations. They ignore unknown JSON fields, so they can still read chat records. They would show sessions as plain messages; that is acceptable for a rollback, because sessions can only be created by the new binary.
3. **Rollout order** follows tasks.md:
   1. River gate first;
   2. then data model and import;
   3. checks;
   4. review;
   5. training and export;
   6. rollout eval;
   7. rounds.

   Each step ships behind its own command, so earlier steps are usable alone. Sessions can be curated and exported before the rollout eval exists.

## Open Questions

- Which River base model to use. The gate result picks among candidates; this doesn't change the design.
- Default audit share and minimum per round, and the reject threshold that blocks bulk approval. Configurable; defaults are set after the first round.
- Sandbox definitions and verifiers for the user's own harness. They plug into decisions 2 and 5 once the harness's MCP server can run on fixture data.
- Whether to merge these specs into the foundation capabilities when `foundation-finetune-pipeline` is archived.
