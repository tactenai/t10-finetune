# Automatic quality pass

`ft quality run` cleans and scores candidate records before an expert sees them, so reviewer time goes to records that need judgment. Automatic checks **only flag and score**: they never approve a record. Every record still needs a person's approval before it can reach training.

## What runs, in order

Cheap checks run first, so the paid judge model sees fewer records.

1. **Duplicates.** Texts that are exact matches after normalizing (case, spacing, punctuation) or near matches (MinHash similarity ≥ `near_dup_threshold`) are grouped. One record per group is kept: an approved one if any, otherwise the oldest. The others point at it with a `duplicate` flag. Nothing is deleted.
2. **Rule filters.** Each hit is stored under its rule name:

   | Rule | Flags when |
   | --- | --- |
   | `missing_answer` | the last message is not an assistant answer (run `ft source distill`) |
   | `template_tokens` | a message contains `{{...}}`, `<\|...\|>`, `[INST]` or similar leftovers |
   | `unbalanced_code_fence` | the answer has an unclosed ```` ``` ```` block |
   | `answer_too_short` / `answer_too_long` | the answer is outside `min_answer_chars` to `max_answer_chars` |
   | `refusal` | the answer refuses ("I'm sorry, but I can't…", "As an AI…") or matches `extra_refusals` |
   | `language` | most letters are in a writing system not listed in `scripts` |
   | `secrets_pii` | an API key, private key, token, email, phone number, card number or SSN appears |
   | `banned_pattern` | any `banned_patterns` regexp matches |

3. **Decontamination.** User turns are compared with every record in `eval_sets` (external test sets and the sanity set). A match at or above `contamination_threshold` flags the record as `contaminated`. Contaminated records **cannot be approved**, and the flag cannot be overridden.
4. **Judge scoring.** Records with no open flag are scored from 1 to 5 against the rubric. The score, a short rationale, the judge model, prompt version and rubric version are all stored. A record already scored under the current rubric is skipped unless you pass `--rescore`. Scores below `low_score` are flagged low-quality for reviewers, but such records still go to review.
5. **Queueing.** Drafts with an answer and no open flag move to `needs_review`. Records that picked up a flag go back to `draft`.

Re-running is safe: flags are recomputed, and a reviewer's overrides are kept.

## Settings: `configs/quality.yaml`

The file sets the duplicate threshold, rule settings, eval sets, low-score cutoff, audit rate and per-category coverage targets. Each field is commented in the file. To use a different file, pass `--config`.

Judge model and spend limit: `judge:` in `ft.yaml`, which falls back to `llm:`. To publish a new rubric version, add it as a `rubric` guideline. Scores record which version they used.

## Try it on the example data

```sh
export FT_REVIEWER=alice
S=/tmp/example.db
ft --store $S source import data/examples/faq.csv --user-field question --assistant-field answer --category-field topic
ft --store $S source import data/examples/transcripts.txt --category support
ft --store $S source generate seeds --seed-file data/examples/seeds.jsonl --category returns -n 6 --fake --yes
ft --store $S source generate docs data/examples/refund-policy.md --per-passage 2 --category returns --fake --yes
ft --store $S quality run --fake --yes
ft --store $S quality report
```

The run prints what each step did:

```
duplicates marked: 0
records flagged by rules: 1
records matching evaluation data: 1 (2 eval sets)
judge 11 records: estimated cost up to $0.0254 (spend limit $5.00; ...)
judged 11 records (0 unparseable replies), spent $0.0028
queued for review: 11; sent back to draft: 0
```

The FAQ question with no answer is flagged `missing_answer`. The transcript about store credit matches `returns-test.jsonl` and is flagged `contaminated`. With `--fake`, judge scores come from answer length; they only show the workflow, not real quality.

## Reading the report

`ft quality report` (add `--json` for machine-readable output) shows:

- **Counts** by state, by origin, and by open flag.
- **Judge score distribution** and the number of low-quality records.
- **Coverage:** approved records per category against the targets in `coverage`. Rows marked `<< below target` show where to generate or import more.
- **Audit sample:** of the high-scoring records drawn for expert audit, how many reviewers rejected. A high rejection rate means the judge is too lenient, so fix the rubric.
- **Model spend** recorded so far.

## Overriding a flag

If a rule or duplicate flag is wrong, a reviewer can restore the record. It then goes back into the review queue:

```sh
ft quality restore r_3f9c0a1b2c3d4e5f rule refusal
```

The review app has the same action. Contamination cannot be restored.

## Agent sessions

Sessions (records with tool calls, see [curation](curation.md#agent-sessions)) get the chat rules (refusal and length checks apply to the final answer; the secret and personal-data scan covers tool arguments and results too) plus these session rules, checked against the session's pinned tool set. Each finding names the step (assistant turn) it's about.

| Rule | Flags a session that… |
| --- | --- |
| `unknown_tool` | calls a tool that isn't in its tool set |
| `invalid_arguments` | passes arguments that don't match the tool's JSON schema |
| `unanswered_call` | has a call with no tool result |
| `fabricated_result` | has an assistant turn that writes tool-result markup itself (`<tool_response>`, `Observation:` and similar). This is a heuristic: it catches template markers, not paraphrased results. |
| `call_after_answer` | calls a tool after giving its answer, with no new user request in between |
| `loop` | repeats the same call with the same arguments more than `max_repeated_calls` times (default 3) |
| `step_limit` | takes more than `max_steps` assistant turns (default 20) |
| `missing_tool_set` | has tool calls but no pinned tool definitions |

**Duplicates.** Sessions compare by their task, and only with sessions that used the same tools in the same order. The same task solved another way is a different example.

**Contamination.** Session tasks are checked against `held_out_tasks` (rollout task sets kept for evaluation) as well as `eval_sets`.

**Judge.** Sessions are scored with the `judge-session` prompt, which shows every call, argument and result. Results longer than 1500 characters are cut with a marker. The judge rates whether the steps were right and necessary, not only the final text.

### Task verifiers

A session that names a task (`task_id` on an imported line, or set by `ft` for its own runs) is checked against that task's **verifier**: a function that looks at the state the session left in a sandbox, not at what the answer claims. Tasks come from the files in `task_sets` and `held_out_tasks`; sandboxes from `sandboxes`.

| Verifier | Passes when |
| --- | --- |
| `proposal_fixes_flag` `{"question": …}` | a pending proposal on that record passes the rules that flagged it |
| `draft_created` `{"category": …, "parent_question": …}` | a new draft exists in the category, linked to the parent record if given |
| `no_state_change` | no record changed state |

Imported sessions are verified by **replay**: their recorded calls run again in a fresh sandbox, and the verifier judges the end state. If the sandbox no longer returns what the log recorded (timestamps aside), the session is `unverified: environment drift` rather than failed. Sessions without a task are unverified too. Both can still be reviewed and approved, and the status stays visible.

`ft quality run` verifies sessions before promoting them, and saving a new revision re-runs the check. A failed verifier keeps the session in Drafts like a rule flag, and approval is refused until a reviewer fixes the session or overrides the flag.
