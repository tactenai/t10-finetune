# Agent sessions: sandboxes and the harness runner

To train a model for an agent harness, `ft` has to run models *as agents*: offer them the harness's tools, execute the calls they make, and record what happened. It does that with the **harness runner**, which drives a model through a **sandbox**. Rollout evaluation, self-training rounds and "regenerate from a step" in the review app all use it.

## Sandboxes

A sandbox is an MCP server running on **fixture data**, never on live data. Every run starts a fresh one and throws it away afterwards, so runs can't affect each other or anything real. Sandboxes are defined in `configs/sandboxes.yaml`.

### The built-in curation sandbox

```yaml
- name: curation
  builtin: curation
  fixture: data/fixtures/curation-sandbox.jsonl
```

It serves exactly the tools an external agent gets from `ft agent mcp` (`list_records`, `get_record`, `propose_edit`, `create_draft`, `suggest_guideline`, `list_proposals`) in-process, over a private copy of the fixture store. The fixture is either a curation store (`.db`) or a JSONL file of records, one per line, with optional `state` and `flags`:

```json
{"category": "shipping", "state": "draft", "flags": ["rule:answer_too_short"], "messages": [{"role": "user", "content": "How much is express shipping?"}, {"role": "assistant", "content": "Yes."}]}
```

A JSONL fixture is built into a store once per process, then copied for each run. Your own `data/curation.db` is never used.

### Plugging in your own harness

If your agent's tools are an MCP server, point a sandbox at it, running on fixture data:

<!-- sandbox-example -->
```yaml
sandboxes:
  - name: my-harness
    command: [node, tools/server.js, --data, "{workdir}/data"]
    reset: [cp, -R, fixtures/my-harness, "{workdir}/data"]
    env: [MY_HARNESS_MODE]
    set: {MY_HARNESS_SANDBOX: "1"}
    inspect_tools: [dump_state]
```

| Field | Meaning |
| --- | --- |
| `command` | Starts the MCP server on stdio. `{workdir}` is a fresh empty directory for this run, removed afterwards. |
| `reset` | Runs first, in the work dir, to put the fixture data in place. |
| `env` | Environment variables passed through. Otherwise only `PATH`, `HOME`, `TMPDIR`, `LANG`, `LC_ALL` and `TZ` reach the server. |
| `set` | Fixed environment values (`{workdir}` is expanded). |
| `inspect_tools` | Tools the server offers that the model must not see; verifiers use them to read the end state. |
| `start_timeout` | How long startup may take (default 30s). |

`ft`'s own credentials and settings (`RIVER_API_KEY` and anything starting with `FT_`) can never be passed to a sandbox. Listing them is a config error.

## The harness runner

Given a model, a sandbox and a task, the runner:

1. sends the task (and optional system prompt) with the sandbox's tools;
2. for each tool call the model makes, checks it and runs it in the sandbox:
   - a call to a tool that doesn't exist is **invalid**;
   - arguments that don't match the tool's JSON schema are **invalid**;
   - a call to a tool listed as disallowed for this run is **disallowed**;

   In each of these cases the model gets an error result instead of the tool running;
3. appends each result and asks for the next step;
4. stops when the model gives a final answer, or at a limit.

| Limit | Default | Stop reason |
| --- | --- | --- |
| `steps` (assistant turns) | 12 | `step limit` |
| `tokens` (input + output, whole run) | 32000 | `token limit` |
| `seconds` (wall clock) | 120 | `time limit` |
| spend limit (shared budget) | from the command | `spend limit` |
| a tool call the parser can't read | — | `malformed tool call` |

A run stopped by a limit still keeps its complete session (task, every turn, call and result, the model, and the tool-set hash), so it can be reviewed or imported as a draft like any other session.

**Models.** OpenAI-compatible endpoints get the tools natively. River base models and checkpoints are sampled as text and their tool calls parsed with the base model's parser (see [providers](providers.md#tool-call-training-agent-sessions)). River publishes no sampling price, so River runs report unknown cost unless you set one.

## Task sets

Tasks for the runner live in JSONL task sets, one per line:

| Field | Meaning |
| --- | --- |
| `id`, `task` | identifier and the prompt given to the model (`system` optionally adds a system prompt) |
| `sandbox` | which sandbox from `configs/sandboxes.yaml` (`fixture` optionally overrides its fixture) |
| `verifier`, `verifier_args` | how success is checked on the end state (see [quality](quality.md#task-verifiers)) |
| `split` | `test` for held-out evaluation tasks, `train` for self-training rounds |
| `category` | category given to sessions generated for the task |

Two sets ship for the curation sandbox: `data/tasks/curation-test.jsonl` (held out; listed in `held_out_tasks` so training data can't overlap it) and `data/tasks/curation-train.jsonl` (for rounds). Keep the two worded differently: a training session whose task nearly matches a held-out one is flagged as contaminated.

## Self-training rounds

A round grows the training set from a model's own verified work:

1. `ft round start` runs a model on every task in a set that isn't held out (`split: test` tasks are never used), several attempts each, in fresh sandboxes. Every attempt is stored as a draft session with its round, attempt, task and model in provenance. Its verifier judges the run live, on the run's own sandbox. The round stops at its spend limit and keeps what it made.
2. Sessions whose verifier passed and that pass the automatic checks go to the review queue. Failed or unverifiable ones stay in Drafts: a round never keeps a session it can't verify.
3. A share of the queued sessions (`--audit-share`, at least `--audit-min`) is drawn for the **audit**. Reviewers decide those like any record.
4. `ft round approve` (or **Approve the rest** on the round's page) approves the remaining queued sessions, one by one under the normal approval rules. It's refused while any audit session is undecided, or when reviewers rejected more of the sample than `--max-audit-reject` allows.

<!-- round-commands -->
```sh
bin/ft round start --tasks data/tasks/curation-train.jsonl --fake --attempts 2
bin/ft round list
```

The model is the configured agent model by default (a stronger teacher), a run's tuned model with `--run RUN-ID`, or the offline dry-run agent with `--fake`. The dry-run agent solves nothing, so a `--fake` round shows the mechanics without queuing anything.

Datasets built from round sessions record per round how many records they contain (`rounds` in the manifest), and `ft registry lineage` lists each round with the model that generated it and the reviewers who audited it.

## Preference pairs

Every time a reviewer accepts one agent proposal and rejects another for the same record and revision, that's a preference. `ft data prefs export --out prefs.jsonl` writes them as pairs for later preference training. Each line has the shared `prompt` messages, the `chosen` (accepted) and `rejected` continuations, and who decided. Only records that are currently approved contribute, and proposals made against different revisions are never paired.
