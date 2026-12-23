# Reviewer quick-start

The review app is where experts decide what becomes training data. It runs on your own machine with no login: your name, set locally, goes on every decision and edit.

## 1. Start it

Put your name in `ft.local.yaml` at the workspace root (it applies to every project and is not committed):

```yaml
reviewer: alice
```

(or `export FT_REVIEWER=alice`), then, from the workspace:

<!-- review-serve -->
```sh
ft review serve
```

```
Review app for alice at http://127.0.0.1:8377 (Ctrl-C to stop)
  order-management  http://127.0.0.1:8377/p/order-management/
  sales  http://127.0.0.1:8377/p/sales/
```

Open that address. The app only listens on localhost. Don't expose it: anyone who can reach it can approve records as you.

### What the app accepts

The app has no login, so it checks every request instead:

- **Local addresses only.** It answers only when the browser asks for `127.0.0.1`, `localhost` or `[::1]` with the port it's serving on. Any other name gets `421 Misdirected Request` and an empty page, even when that name resolves to your machine. This stops a website from renaming itself to 127.0.0.1 to reach the app (DNS rebinding). Open the app at the address `ft review serve` prints. A LAN address or a host alias won't work.
- **A token on every change.** Each time the app starts, it makes a random token and puts it in every form and every in-page request. A change (approve, edit, publish and so on) without that token is refused with 403, and nothing changes. This also refuses a change from a tab opened before the app restarted: the page says *This page is out of date*. Reload it and try again.
- **Its own pages only.** A change that a browser marks as coming from another site is refused with 403, token or not.

Scripts that post to the app without the token are refused too. Use the `ft` commands instead, such as `ft review approve`. The app trusts the machine: another user or process on the same computer can still open its pages.

`ft --project sales review serve` serves only `sales`. To try the app on demo data first, run `make seed` (it fills the `order-management` project).

### Projects

Each project (see [projects.md](projects.md)) has its own queue, guidelines, coverage targets, agent proposals and datasets. The home page lists the projects you review, with the records waiting, the records held back by a flag, approvals in the last 7 days and the coverage targets not yet met:

![The projects home page: order-management with 28 records waiting and four coverage gaps, sales with 1 waiting and three gaps](images/review-projects.png)

Choose a project to open its queue. Its name stays at the top of the sidebar, and the switcher below it moves to another project. Everything you do stays in the project you are in: approving a record in `sales` changes nothing in `order-management`. If you review only one project, the app opens it directly.

A project's `ft.yaml` lists its reviewers (`reviewers: [felix, wang-li]`). If you're not on the list you can read the project but not change it: the app says so at the top of each page, and approve, reject, edit, override, accept and publish are refused. Projects with no list are open to every reviewer.

## 2. Work the queue

**Queue** lists records waiting for review. Records that most need human judgment come first:

1. **Signals disagree:** a reviewer overrode a flag on a record the judge also scored highly.
2. **Low judge score.**
3. **Not scored.**
4. **Audit sample:** a random share (`audit_rate` in `configs/quality.yaml`) of high-scoring records, so the judge's scores are checked too.
5. Everything else, lowest score first.

Each row says why it is in the queue. You can filter by state, origin (import, synthetic, document, distilled, variant), category or flag name. **Start reviewing** opens the first record and keeps your filter as you go.

## 3. Decide on a record

The record page shows the conversation and, on the right:

- **Provenance:** where the record came from, the generating model and prompt, the seeds it came from, and for document-grounded records the source passage. Check the answer against the passage, not from memory.
- **Automatic checks:** judge score and rationale, and any flags. A wrong rule or duplicate flag can be overridden; contamination cannot.
- **Guidelines:** the current version, which is recorded with your decision.

Then choose one:

| Action | Key | What happens |
| --- | --- | --- |
| Approve | `a` | The record can enter training. Opens the next record. Only offered for records in the review queue with no active flag; for a flagged draft, fix it or override the flag first. |
| Reject | `r` (focuses the reason) | Needs a reason: pick a preset or type one. Opens the next record. |
| Needs changes | | Sends it back with a note on what to fix. |
| Edit | `e` | Change any message and save. This creates a new revision; earlier ones are kept. The record's checks run again at once: if it's clean it's back in the review queue for a fresh decision (an approved record has to be approved again), otherwise it waits in Drafts with its flags. |
| Skip | `n` | Leave it for later and go to the next record. |

Shortcuts are ignored while you type in a field.

## 4. History

**History** on each record lists every revision, with its author and a word-level diff (insertions highlighted, deletions struck through), and every state change with who made it, why, and under which guidelines version.

## 5. Guidelines

**Guidelines** holds the reviewer guidelines and the judge rubric. Publishing either creates a new version. After the review guidelines change, the right-hand panel lists records approved under an older version so you can recheck them. A new rubric version makes the next `ft quality run` score records again.

## 6. Datasets

**Datasets** lists the project's dataset versions (`ft data build`), newest first. A version's page shows its records by split, coverage against the project's targets, and who approved its records under which guideline versions, so you can check a version before anyone trains on it:

![A sales dataset version: 6 records, coverage below the sales targets, all approved by felix under guidelines v0](images/review-dataset.png)

## 7. Report

**Report** shows the same numbers as `ft quality report`: counts, score distribution, category coverage against targets, and the audit-sample rejection rate.

## 8. Runs, registry, sales and checks

Under **Models**, every reviewer can see the project's runs and models. What these pages show is what the matching CLI commands print, read from the same files.

**Runs** lists the fine-tuning runs, newest first, with their state as last polled (`ft run list`). A run's page shows:
- the provider job and the dataset version it trained on;
- the evaluation's metrics, base and tuned side by side: chat metrics, rollouts, or mutation F1 per pack with held-out packs marked;
- the gold files with their SHA-256 and item counts;
- the gate's decision with every rule marked passed, failed or unchecked, with its numbers;
- the manifest.

![A rejected sales extractor: mutation F1 passed, the held-out pack meddicc-demo failed at 0.300 against a floor of 0.450, and the per-pack table marks it held out](images/review-run.png)

Evaluations from before rules were marked list their reasons without the passed and failed marks.

**Registry** lists the registered runs, with **Promoted** for those the gate promoted (`ft registry promoted`). A model's page traces its lineage, as `ft registry lineage` does:
- the run and provider job;
- the dataset version and every run trained on it;
- the reviewers who approved its training records and the guideline versions they approved under;
- any self-training rounds that contributed;
- the records themselves, linked.

![A model's lineage: run, provider job ftjob-1, dataset version approved by alice, F1 per pack and the gold files with their hashes](images/review-lineage.png)

**Sales** appears in projects with sales packs. It shows:
- the 12 intents and their tiers (`ft sales intents`);
- each pack's check result (`ft sales pack check`);
- the project's worlds.

![The Sales page: the 12 intents with their tiers, and both packs checking out, with the held-out marker of c74111](images/review-sales.png)

A world's page shows the world as of a time you choose: accounts, deals with their roles, the people known by then with their aliases, the collisions, and the ledger. It renders the same snapshot the sales sandbox serves at that time, so people met and records written later are absent, and a correction shows the record it corrects.

![World train-c74111-1 as of 2026-11-02: its collisions, accounts and deals](images/review-world.png)

**Checks** run the CLI's checks and show their findings, with what the command prints:
- a dataset version's page links to **Validate** (`ft data validate`);
- the Sales page links to the gold files, each with **Check** (`ft gold check`). A gold item naming someone who isn't in its snapshot is listed with `unknown_entity`.

## 9. Jobs and operating the project

**Jobs** lists long and paid work, started here or by the CLI, and **Operate** gives the project's operators its actions: build, export, gold files, worlds, imports and the registry. [web-operations.md](web-operations.md) maps every CLI command to its page.

## Agent help

When the agent is configured, each record has an **Ask the agent** box. It proposes a diff, and nothing changes until you accept it. See [agent.md](agent.md).

## Agent sessions

A session (a record with tool calls) opens as a **step timeline** instead of chat bubbles: the task, then one card per assistant turn with its tool calls (arguments shown as JSON), each call's result, and the final answer. Results longer than 20 lines are folded. **definition** on a call opens that tool's description and input schema from the session's pinned tool set. A flag from the automatic checks (for example `invalid_arguments` or a failed verifier) appears on the step it's about.

![A session in the review app: step 1 is masked, its tool call failed with "record r_40 not found"](images/session-timeline.png)

Each step has three actions. All of them create a new revision (or a proposal), so the history keeps who changed what and why, and the session goes back through the automatic checks.

| Action | What it does |
| --- | --- |
| **Don't train on this step** | Masks the turn: it stays in the example as context, but the model won't learn from it. Give a reason (it goes in the history). **Train on this step** undoes it. Use it to keep a good session that has one wasted or wrong step. |
| **Edit arguments** | Changes one call's arguments. The new arguments are checked against the tool's schema first, and nothing is saved if they don't match. The edited step's result and every later step are marked **results may differ**, because they came from the old arguments. Check them, or regenerate from that step. |
| **Regenerate from here** | Asks the model to redo the session from this step, in the sandbox. Earlier steps are replayed first so the sandbox is in the same state. The result is a **proposal**: nothing changes until you accept it, and it goes stale if the session changes first. |

A proposal on a session shows the current and proposed steps side by side from the first step that differs:

![A regenerated proposal: current steps 3 and 4 on the left, the proposed step 3 on the right](images/session-regenerate.png)

The chat edit form and the "Ask the agent" box aren't offered for sessions: they rewrite plain messages and would drop tool calls. Agents connected over MCP can still propose a full new session with `propose_edit`.

Regenerate uses the model configured for the agent (`agent:` or `llm:` in `ft.yaml`) with native tool calls, or the dry-run agent with `--fake`. It runs in the sandbox of the session's task, or the `curation` sandbox by default (see [sessions](sessions.md)).

Approval follows the same rules as any record: only from the review queue, with no active flag. A session without a task verifier can be approved; its "unverified" status stays in its history. When a harness publishes new tool definitions (`ft source tools FILE --harness NAME`), the Guidelines page lists approved sessions made with the older tools for re-review, and `ft data build` warns about them.

## Sales extraction records

In a sales project (see [sales.md](sales.md)), each record is a rep's sentence and the one `propose_mutations` call the extractor should make. The record page shows an **Extraction** card above the step timeline:

![An extraction record: the sentence with evidence spans 1 and 2 highlighted, then a LogAction (tier write) and a DraftCollabTicket (tier always_confirm) with their deals, people and due date](images/review-extraction.png)

<!-- extraction-review-steps -->
1. Read the sentence first. Each **evidence** span is highlighted with the number of the mutation it supports. Ask yourself whether a rep would say it this way.
2. Check the mutation table: the intent, the **Targets** (deal and person names resolved from the roster as of `recorded_at`), the **Fields · Due** (fields and due date), and the **Tier**, which is what code would do with it (`write`, `ask_first`, `always_confirm`, or an error such as `unknown_entity`). The label itself never carries a tier.
3. If the sentence names someone ambiguously, the card shows the one question the extractor should ask (**Asks:**) and its options, and no mutation for that person.
4. The card's header says who wrote the label: **label built by code** (scenario-first) or the teacher model.
5. To fix a label, use **Edit arguments** on the `propose_mutations` step in the timeline and **Save arguments**. The edit is checked against the pack and the roster before it is saved: an unknown person or deal, a wrong pack id or evidence that isn't in the sentence is refused with the reason, and the record keeps its previous revision. A saved edit goes back through the checks and into the queue. Once you have edited a label, it no longer has to equal the generated one.
6. If the sentence itself is wrong (the teacher changed the meaning), reject the record rather than bending the label to it.

Records whose blind cross-check disagreed with the label come first in the queue, with the disagreement as the reason (`cross_check_disagrees`).
