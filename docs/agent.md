# The editing agent

The agent does the repetitive part of fixing and expanding training data. Experts decide what to keep. The rule that makes this safe:

**Every change the agent makes is a proposal, a draft, or a pending suggestion.** It has no way to edit an existing record directly, accept its own proposals, change a record's review state, or publish guidelines. If you ask it to approve or reject something, it declines without calling the model.

| What it does | Result | Becomes real when |
| --- | --- | --- |
| Fix one record from an instruction | A proposal: a diff against the revision it saw | A reviewer accepts it. If the record changed in the meantime, the proposal is stale and must be redone. |
| Apply one instruction to many records | One proposal per record, grouped in a batch | A reviewer accepts all, rejects all, or steps through them |
| Create variants of an approved record | New drafts linked to the parent | They pass quality checks and review like any draft |
| Suggest a guideline rule from repeated corrections | A pending suggestion | A reviewer adds it, which publishes a new guidelines version |

For each request, the agent is given the current reviewer guidelines, the record's source passage (for document-grounded records), and recent corrections reviewers made in the same category. This way it picks up the experts' standards without being fine-tuned itself. Every proposal records the model and cost, and accepted edits show in history as authored by the agent and accepted by the reviewer.

## Setup

The agent uses `agent:` in `ft.yaml`, falling back to `llm:`, with keys from `FT_LLM_BASE_URL` and `FT_LLM_API_KEY`. Add `--fake` to any command to try it offline with the dry-run model. Its edits are placeholders that only show the workflow.

## In the review app

`ft review serve` shows an **Ask the agent** box on every record (press `g`). Type an instruction such as "correct the answer against the source passage". The proposal appears as a diff with **Accept** and **Reject**. Approved records also get **Create variants as drafts**. Pass `--no-agent` to hide the panel.

Agent-suggested guideline rules appear on the **Guidelines** page under *Suggested additions*.

## From the command line

```sh
# one record
ft agent propose r_3f9c0a1b2c3d4e5f "shorten the answer to two sentences" --fake

# many records: runs a preview of 5, then stops so you can check them
ft agent bulk start --instruction "add a polite closing line" --category returns --preview 5 --fake --yes
#   batch b_e25bc0f39714bddd: 5 proposals, 0 unchanged, 0 failed, 37 not yet run
#   review them at /batches/b_e25bc0f39714bddd in the review app, then: ft agent bulk continue b_e25bc0f39714bddd
ft agent bulk continue b_e25bc0f39714bddd --fake --yes

# variants of an approved record
ft agent variants r_3f9c0a1b2c3d4e5f -n 5 --fake

# guideline rule from repeated corrections (needs at least 3 reviewer edits)
ft agent suggest-guideline --fake
ft agent suggestions list
ft agent suggestions accept 1      # reviewer only
```

`bulk start` picks records the way the review queue does: `--state` (default `needs_review`), `--category`, `--origin`, `--flag`. Bulk runs show a cost estimate first and stop at the spend limit. Records not yet run are picked up by `continue`, and records already processed are never re-run or re-billed.

## Connecting Claude Code (or another MCP client)

`ft agent mcp` serves the curation tools of **one project** over MCP on stdin/stdout. The project is chosen like any other command (`--project`, `FT_PROJECT`, the project directory, or the only project); with several projects and none chosen it refuses to start and lists them. Its server info names the project (`ft curation · project sales`), and nothing in other projects is reachable through it:

| Tool | What it does |
| --- | --- |
| `list_records` | List records by state, category or origin, with score and flags |
| `get_record` | Messages, provenance, flags, judge rationale, pending proposals, current guidelines |
| `propose_edit` | Store a full new message list as a pending proposal |
| `create_draft` | Add a draft (with `parent_ids` for a variant) |
| `suggest_guideline` | Store a pending guideline suggestion |
| `list_proposals` | List proposals by record, batch or status |
| `agent_propose`, `agent_bulk` | Only with `--with-model`: use the project's configured model |

No tool applies an edit, accepts a proposal, or approves or rejects a record.

Register it with Claude Code from the workspace, once per project you want it to work on:

<!-- mcp-register -->
```sh
go build -o bin/ft ./cmd/ft
claude mcp add ft-order-management -- "$PWD/bin/ft" --project order-management agent mcp --as claude-code
```

Then ask Claude Code, for example: *"List the needs_review records in category returns with a judge score below 3, and propose fixes that match the source passage."* Its proposals appear in the review app, authored by `agent:mcp:claude-code`, waiting for a reviewer.

For any other MCP client, the server config is:

```json
{"mcpServers": {"ft-sales": {
  "command": "/path/to/t10-finetune/bin/ft",
  "args": ["--project", "sales", "agent", "mcp", "--as", "support-bot"],
  "cwd": "/path/to/t10-finetune"
}}}
```

### What an agent session looks like in the review app

`scripts/mcp-agent-demo.py` runs a scripted session against the store (try it after `make seed`). Each tool call lands somewhere a reviewer looks:

| Agent calls | Reviewer sees |
| --- | --- |
| `list_records {state: draft}`, `get_record`, `propose_edit` on "How much is express shipping?" (flagged `answer_too_short`) | **Agent proposals** (sidebar): a card with the agent's explanation and a word diff, `Yes.` struck out and the full answer added. Accept or reject in place. |
| `list_records {state: needs_review, category: returns}`, picks the lowest score, `propose_edit` | The same inbox, and a proposal card on the record page under the conversation. |
| `create_draft` with `parent_ids` | **Drafts**: a new record with origin `variant`, model `agent:mcp:support-bot` and a link to its parent. It is not scored until the next `ft quality run`. |
| `suggest_guideline` | **Guidelines** → *Suggested additions*, with the agent's evidence. Accepting publishes a new guideline version. |
| `list_proposals {status: pending}` | Nothing new: the agent can check what is still waiting. |

Everything is attributed to `agent:mcp:<--as name>`. Accepting a proposal records a revision authored by the agent and accepted by the reviewer, so the history shows both. A proposal goes stale if the record changes after it was made. Stale proposals can't be accepted; the agent has to call `get_record` again and propose against the new revision.
