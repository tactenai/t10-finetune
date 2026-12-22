# Sourcing candidate data

Every sourced record enters the curation store as a **draft** and keeps its provenance: where it came from, and for generated records the model and prompt version. Nothing sourced is trusted: it goes through the quality pass and expert review before it can reach training.

## Pick a strategy

| Strategy | Command | Use when | Reviewer checks against |
| --- | --- | --- | --- |
| Import | `ft source import` | You already have Q&A, logs or transcripts | The source file and line |
| From a brief | `ft source generate brief` | You have no data yet, only a clear idea of the assistant | The brief and topic it was written for |
| Seed expansion | `ft source generate seeds` | Real data is scarce; experts can write 20–50 strong examples | The seeds it was linked to |
| Document-grounded | `ft source generate docs` | Answers must be factual to policy, manuals or a knowledge base | The stored source passage |
| Distillation | `ft source distill` | You have real questions but no answers, or weak ones | The question; the answer is marked model-generated |

A good default mix: import what you have, distill answers for the real questions that lack them, then expand expert seeds to cover gaps the quality report shows.

## Setup

- Reviewer name: put `reviewer: your-name` in `ft.local.yaml` (not committed), or set `FT_REVIEWER`.
- Model: set `llm.model`, `llm.pricing` and `llm.spend_limit_usd` in `ft.yaml`. Export `FT_LLM_BASE_URL` and `FT_LLM_API_KEY` for any OpenAI-compatible endpoint.
- Add `--fake` to any generation command to use the offline dry-run model. It needs no keys and costs nothing, which is useful for trying the workflow.

Every paid command prints a worst-case estimate and asks before it runs. Pass `--yes` to skip the question; without a terminal and without `--yes`, it refuses. A job stops at its spend limit (`--spend-limit` or `ft.yaml`) and keeps the records it already made.

## Import

```sh
ft source import data/examples/faq.csv --user-field question --assistant-field answer --category-field topic
ft source import data/examples/transcripts.txt --category support
```

Output from the CSV example:

```
data/examples/faq.csv: 3 records imported, 1 rows skipped
  line 5: missing or empty "question"
```

- **JSONL:** each line holds `{"messages":[{"role","content"}...]}` (rename with `--messages-field`), or flat fields mapped with `--user-field` and `--assistant-field`.
- **CSV:** needs a header row. Map columns with `--user-field`, `--assistant-field`, `--system-field` and `--category-field`. An unknown column name fails before anything is imported.
- **Transcript (`.txt`, `.md`):** turns start with `User:`, `Assistant:` or `System:`. Later lines continue the turn. A line of `---` separates conversations.
- A row with a question but no answer is kept, so `ft source distill` can answer it. Rows that cannot be mapped are listed with their line numbers and skipped.

## Seed expansion

```sh
ft source generate seeds --seed-file data/examples/seeds.jsonl --category returns -n 6 --fake --yes
```

The seed file is imported as expert-written records and approved under your reviewer name once they pass the rule and evaluation-overlap checks. A flagged seed (for example one copied from the test set) stays a draft but is still used to guide generation. Each prompt shows 3 seeds (`--seeds-per-call`), and every draft links to the seeds it was shown. To reuse seeds that are already in the store, pass `--seeds id1,id2`. Replies that are not valid examples are counted as skipped, not stored.

## From a brief

```sh
printf 'late delivery\nwrong address\n' > topics.txt
ft source generate brief --brief "An order-tracking assistant for an online shop" --topics-file topics.txt -n 4 --fake --yes
```

Output:

```
generate 4 drafts from a brief across 2 topics: estimated cost up to $0.0090 (spend limit $5.00; the job stops there and keeps what it made)
created 4 draft records, skipped 0 unusable replies, spent $0.0011
```

This needs no records and no files, so it's a way to start a new project. Describe the assistant with `--brief`, or put a longer description in a file and pass `--brief-file`. The drafts are spread across the topics in `--topics-file` (one per line) in turn, and each draft's provenance says `brief: <topic>`. To show the tone and format you want, put two or three conversations in `--examples-file`, written as a transcript (see Import above). Examples guide the model only and don't become records; import them if you want them as records too. Brief drafts are a starting point: approve the good ones, then use them as seeds.

## Document-grounded generation

```sh
ft source generate docs data/examples/refund-policy.md --per-passage 2 --fake --yes
```

Documents are split into passages of about 1,500 characters (`--chunk-chars`), and each passage gets `--per-passage` question-and-answer drafts. Each record stores its document, passage number and the passage text, so a reviewer can check the answer against the source.

## Distillation

```sh
ft source distill --fake --yes
```

This answers every draft whose last message is a user turn. The answer is added as a new revision authored by `teacher:<model>`, which marks it as model-generated. Use `--limit` to cap the number.

## Agent sessions

Logs from an agent harness import as **sessions**: the task, the model's tool calls, each tool's result and the final answer (see [curation](curation.md#agent-sessions) for the record shape). Two log formats are supported, one session per JSONL line:

| `--format` | Line shape |
| --- | --- |
| `openai-tools` | `{"messages": [...]}` with assistant `tool_calls` (`function.arguments` as a JSON string or object) and `role: "tool"` results |
| `anthropic` | `{"system": ..., "messages": [...]}` with `tool_use` blocks in assistant turns and `tool_result` blocks (including `is_error`) in user turns |

Every session needs the tool definitions the harness offered, from `--tools` (an OpenAI tools list, an MCP `tools/list` result, or Anthropic tool definitions) or a `tools` field on the line. They're stored as a tool set and pinned to each session by hash. `--harness` and `--harness-version` go into provenance and label the tool set. A `category` field on a line sets that session's category.

<!-- session-import-commands -->
```sh
bin/ft source import data/examples/sessions/openai-sessions.jsonl --format openai-tools \
  --tools data/examples/sessions/curation-tools.json --harness curation-mcp --harness-version 0.1.0
bin/ft source import data/examples/sessions/anthropic-sessions.jsonl --format anthropic \
  --tools data/examples/sessions/curation-tools.json --harness curation-mcp --harness-version 0.1.0
```

The first file has three good sessions (one step, several steps, parallel calls) and one whose tool result answers a call that was never made. That line is reported with its number and skipped; the rest import as drafts. The Anthropic example keeps a tool error (`is_error`).

**Log on the client side.** An MCP server only sees the calls made to it, never the task or the model's turns, so its log can't become a session. Importing one fails with "sessions must be logged by the harness client" (`data/examples/sessions/mcp-server-log.jsonl` shows the shape).

Secret and personal-data checks cover tool arguments and tool results too, both in the quality pass and in the scan before upload.
