# Curation store and record lifecycle

All candidate training data of a project lives in one SQLite file, `data/curation.db` inside the project by default (set it with `--store`; see [projects.md](projects.md)). The file is never committed. Back it up with `ft data backup` (see below). Training never reads this store directly: `ft data build` freezes approved records into a hashed snapshot.

## What is stored

| Table | Holds | Changes |
| --- | --- | --- |
| `records` | One row per candidate example: state, category, provenance, pointer to its current revision | State and current revision move forward |
| `revisions` | Every version of a record's messages, with author and (for agent edits) the reviewer who accepted it | Append-only |
| `state_changes` | Every review decision: from, to, who, why, guideline version in effect | Append-only |
| `proposals` | Suggested edits against a specific revision | Status only: pending → accepted, rejected or stale |
| `signals` | Automatic findings: duplicate, rule flag, contamination, judge score | Replaced when a check re-runs; reviewer overrides are kept |
| `guidelines` | Versioned review guidelines and judge rubrics | Append-only |

## Who can do what

| Author kind | Examples | Create drafts | Edit (new revision) | Set `draft` / `needs_review` | Approve, reject, request changes | Accept or reject proposals |
| --- | --- | --- | --- | --- | --- | --- |
| `human` | a reviewer (name from local config) | yes | yes | yes | yes | yes |
| `system` | importers, quality checks, distillation | yes | yes | yes | no | no |
| `agent` | the editing agent, MCP clients | yes (variants only) | no, proposals only | no | no | no |

## States

A record is always in exactly one state. Only `approved` records can enter a dataset build.

```
            created
               │
               ▼
   ┌────────► draft ◄──────────────┐
   │           │ system/human      │
   │           ▼                   │
   │      needs_review ────────────┤
   │       │    │    │             │
   │  human│    │human│human       │
   │       ▼    ▼    ▼             │
   │ approved rejected needs_changes
   │    │        │        │
   └────┴────────┴────────┘  any new revision (edit or accepted proposal)
```

The arrows show the usual path. Two rules keep approvals tied to checked content:

- **Approval only from `needs_review` with no active flag.** A record reaches `needs_review` only by passing the automatic checks, or by a reviewer overriding each flag. Contamination can't be overridden.
- **A new revision sends the record back to `draft`** from any state, and drops every check result and override, because they describe the old text. The review app and `ft review accept-proposal` immediately re-run the checks that need only this record (rules and evaluation overlap, `quality.Recheck`). A clean record goes straight back to `needs_review`; a flagged one stays in Drafts. Duplicate detection and judge scoring run with the next `ft quality run`, which demotes the record again if they flag it. Each transition below is covered by a test in `internal/curation/store_test.go`:

| Transition | Rule | Test |
| --- | --- | --- |
| (new) → `draft` | Every new record starts as a draft with revision 1 | `TestRoundTripTwoRevisions` |
| `draft` → `needs_review` | A system or human author | `TestStateChangesRecordAuthorAndGuidelines` |
| `needs_review` → `approved` | Human only; only from `needs_review`; refused while a rule or duplicate flag is active or if the record matches evaluation data; records the guideline version | `TestApprovalNeedsCheckedUnflaggedRecord`, `TestContaminatedCannotBeApproved`, `TestOnlyHumansDecide` |
| any → `draft` on a new revision | Automatic; check results and overrides are dropped | `TestNewRevisionResetsApprovalAndChecks` |
| → `rejected` | Human only; a reason is required | `TestRejectRequiresReason`, `TestOnlyHumansDecide` |
| → `needs_changes` | Human only | `TestOnlyHumansDecide` |
| any change by an agent | Refused | `TestOnlyHumansDecide` |

## Agent sessions

A record can also be a multi-step **agent session**: the task, the assistant's tool calls, each tool's result, and the final answer. A chat record is simply a session without tools, and stores exactly as before, so its content hash and dataset membership don't change.

<!-- session-example -->
```json
[
  {"role": "user", "content": "Fix the flagged draft r_9."},
  {"role": "assistant", "content": "Let me look at it.", "train": false,
   "tool_calls": [{"id": "call_1", "name": "get_record", "arguments": {"id": "r_9"}}]},
  {"role": "tool", "tool_call_id": "call_1", "content": "{\"state\": \"draft\", \"flags\": [\"rule:answer_too_short\"]}"},
  {"role": "assistant", "content": "",
   "tool_calls": [{"id": "call_2", "name": "propose_edit", "arguments": {"record_id": "r_9", "explanation": "Gave the price and speed."}}]},
  {"role": "tool", "tool_call_id": "call_2", "content": "{\"proposal_id\": 12, \"status\": \"pending\"}"},
  {"role": "assistant", "content": "I proposed a fuller answer for r_9 (proposal 12)."}
]
```

| Field | On | Meaning |
| --- | --- | --- |
| `tool_calls` | assistant | One or more calls: an `id` unique in the session, the tool `name`, and `arguments` as a JSON object. `content` may be empty next to calls. |
| `tool_call_id` | tool | The call this result answers. Every result must answer exactly one earlier call. |
| `train` | assistant | `false` masks the turn: it stays in the example as context, but the model doesn't learn from it. Missing means `true`. User, system and tool messages are never trained on. |

These shape rules are enforced on every revision (`ValidateMessages`, `TestValidateSessions`). Whether every call got a result is a quality check, not a shape rule, so a draft can be stored and reviewed with an unanswered final call.

**Tool sets.** Each session references the exact tool definitions its harness offered (name, description and JSON input schema per tool), stored once in `tool_sets` and identified by a hash of their content (`ts_…`). Tools are sorted by name and schemas normalized before hashing, so the same tools listed in another order share a set. Changing one tool's description produces a new set. Older sessions keep the definitions they were made with (`TestToolSetsPinnedByContent`). A set records the harness that offered it and a label such as the harness version.

## Edits and proposals

- A person's edit creates a new revision. Earlier revisions are never changed or deleted. The record goes back through the checks (see above).
- An agent's edit is a **proposal** against the revision it saw. Accepting it creates a revision authored by the agent and accepted by the reviewer (`TestProposalLifecycle`).
- If the record changes after a proposal was made, the proposal becomes **stale** and cannot be accepted. It has to be regenerated (`TestStaleProposalCannotBeAccepted`).

## Guidelines

Review guidelines and judge rubrics are versioned. Each approval records the review-guideline version in effect. After guidelines change, the records approved under an older version can be listed for re-review (`TestApprovedUnderOlderGuidelines`).

## Backup and restore

The store can be backed up while in use, to a dated file such as `data/backups/curation-20261206T120000Z.db`. A restore copies a backup to a new path and refuses to overwrite an existing store (`TestBackupRestore`).

## Upgrading

Opening a store with an older schema first writes a copy next to it (`curation.db.pre-v<N>-<time>.db`), then migrates. Schema 3 sends records that were approved while flagged back to `draft`, with a state change by `curation` explaining why.
