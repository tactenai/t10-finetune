# Sales extractor data

This is how the `sales` project prepares training data for the Kuaidan Rocket **capture extractor**: the small model that turns a rep's spoken sentence, plus context assembled by code, into proposed ledger changes (PRD §6.1–§6.2). All data is synthetic. No real rep transcripts, rosters or CRM exports are read.

Everything here lives in a project made from the `sales-extractor` template ([projects.md](projects.md)):

<!-- sales-commands -->
```sh
bin/ft project new sales --template sales-extractor
cd projects/sales
../../bin/ft sales intents
../../bin/ft sales pack check configs/packs/c74111.yaml configs/packs/meddicc-demo.yaml
../../bin/ft sales world --pack c74111 --seed 1
../../bin/ft sales world --pack c74111 --seed 2 --split eval
../../bin/ft source generate extraction --world train-c74111-1 -n 20 --fake
../../bin/ft source generate extraction --world eval-c74111-2 -n 5 --fake
../../bin/ft quality run --fake --yes
../../bin/ft quality cross-check --sales --fake
```

Then review in the app (`ft review serve`, see [review.md](review.md#sales-extraction-records)), export gold sets, and build a dataset.

## Packs

A **pack** is a company's methodology as data: vocabulary, deal stages, decision roles, person-profile fields, scored dimensions with their rubrics, relationship markers with criteria, and action types (PRD §3.2.4). The template ships two in `configs/packs/`:

| Pack | What it is | Used for |
| --- | --- | --- |
| `c74111` v3 | The pilot company: 七清 (C1–C7) and 4P1K (P1–P4, 1K), ADUR roles, FORM fields, `+` and `☆` criteria, 8 sales actions | training and evaluation |
| `meddicc-demo` v1 | A synthetic MEDDICC-style pack with different roles, dimensions and stages | evaluation only (`held_out_packs`), to show the model reads the pack instead of memorising C74111 |

`ft sales pack check` validates a pack. A pack missing a section, or repeating an id within one, fails. Unknown keys fail too.

**Intents and tiers are not pack settings.** The 12 capture intents and their default risk tiers (write, ask first, always confirm, no write) are fixed in code for every company: `ft sales intents` lists them. A pack that tries to set `tiers:` or `intents:` is refused, so no company can lower a tier.

**Versions are pinned.** The first time records use a pack version, its content hash is stored. Editing the file without raising `version` is refused from then on (by `ft sales pack check` and `ft quality run`): give the edited pack a new version.

**Holding criteria out of training.** Mark a marker criterion or a person field `exclude_from_training: true`. Generators never use it, a label that uses it is flagged `excluded_criterion`, and a dataset build that would include such a record fails. In C74111, `star-5 指导目标报价` is held out until the legal gate (PRD §6.10) decides.

## The label

One training example is a session: the assembled context (system), the rep's sentence with its `recorded_at` (user), and exactly one call to `propose_mutations` (assistant). The call's arguments are the label:

<!-- label-example -->
```json
{
  "mutations": [
    {"intent": "LogAction", "deal_id": "deal_004", "stakeholder_id": "p_012",
     "fields": {"action_type": "需求挖掘"}, "evidence": "今天见了王校，聊了聊他们的需求", "occurred_at": "2026-11-18"},
    {"intent": "CreateTodo", "deal_id": "deal_004", "fields": {"task": "送方案"},
     "evidence": "下周二送方案", "due_date": "2026-11-24"}
  ],
  "question": {"text": "你说的张主任是哪位？", "reason": "ambiguous_person",
               "options": ["张建国（郑州市大数据局）", "张丽（濮阳市卫健委）"]}
}
```

- Each mutation has one intent, its targets by id, its fields, and **evidence**: words copied exactly from the sentence.
- There is **no tier**. Code applies tiers; a label with `tier` is flagged `label_has_tier`.
- An ambiguous person or deal gets **one question**, never a guess. Clear items in the same sentence are still proposed.
- Relative dates resolve against `recorded_at`: 下周二 said on Wednesday 2026-11-18 is 2026-11-24.

The `propose_mutations` schema is generated from the pack version (its enums are the pack's dimension, role, stage and action ids), so each pack version is its own tool set.

## Worlds and snapshots

`ft sales world --pack P --seed N --split train|eval` writes `data/worlds/<split>-<pack>-<seed>.json`: accounts in Henan, deals with stages and amounts, people with roles per deal and learned aliases (老王, 王校), and an append-only ledger of about eight weeks. The same pack, seed and split always give the byte-identical world; no model is called.

Worlds are built to be **ambiguous on purpose**. The summary lists every collision:

```
world train-c74111-1 (hash d599967849cc2cf4): 8 accounts, 12 deals, 31 people, 155 ledger records over 56 days from 2026-10-12
  accounts with several deals: 4; corrections in the history: 9
  collisions: 6
    similar_account 开封市大数据局 / 开封市大数据中心: account names reps confuse
    same_call_name 何处长: 何建华（河南焦作理工学院）、何霞（三门峡市卫健委）
```

The ledger never changes a record. A record that named the wrong person is followed by a correction that references it.

A **snapshot** is the world as of a moment: the ledger replayed up to `recorded_at`. People not yet added, facts not yet recorded and records written later are absent, so a label can't use anything the real app wouldn't have known.

`data/examples/` holds a small world (`world-train-c74111-42.json`) and the scenarios generated from it (`scenarios-train-c74111-42.jsonl`) to read through.

### Sandbox tool contract

The `sales` sandbox (`configs/sandboxes.yaml`, `builtin: sales`) serves a snapshot over MCP. Context assembly and label checks use only these tools, so the real application's MCP server can replace the sandbox if it serves the same contract:

| Tool | Arguments | Returns |
| --- | --- | --- |
| `get_today` | — | `today`, `weekday`, `recorded_at`, `plan` (next steps due today) |
| `get_deal` | `deal_id` | account, stage, `roles` (person id → role), `dimensions` (id → half/full), `next_steps`, `summary` |
| `get_person` | `stakeholder_id` | name, call name, title, account, `aliases`, profile `fields`, `deals` (deal id → role) |
| `search_roster` | `query` (empty: everyone known) | `people`, `deals` |
| `search_ledger` | `deal_id`, `stakeholder_id`, `limit` | `records`, newest first |
| `propose_mutations` | the label | dry run: per mutation the `tier` code would apply, or `unknown_entity` / `invalid_pack_id`; `written` is always false |
| `dump_snapshot` | — | the whole snapshot (inspect only; hidden from models) |

An external server gets the world file and time in its command line or environment: `{fixture}` and `{as_of}` are filled per task, like `{workdir}`.

### Context

The extractor's system prompt is assembled by calling `get_today`, `search_roster`, `get_deal` for every deal and `search_ledger` (PRD §6.5): the pack slice (intents, stages, roles, profile fields, dimensions with rubrics, criteria not held out, action types), where the rep spoke from (home thread, an open deal, a meeting card), the roster with aliases and roles, deal summaries and next steps, and recent records.

## Generating records

`ft source generate extraction --world W -n N` is **scenario-first**: code draws a scenario from the snapshot at a random moment (intents weighted toward coverage gaps, targets, sometimes a deliberately ambiguous name, relative date phrases, a scope), builds the label itself, and asks a teacher only to write the sentence as a Henan field rep would say it, returning the evidence for each item. Replies that don't contain their evidence, a required name or date phrase are skipped and counted. Each scenario is written to `data/tasks/<world>.jsonl` with the expected label, and the record's `task_id` points at it.

With `--fake`, template sentences stand in for the teacher: no keys, no cost. Without it, the teacher is `llm:` in `ft.yaml`, with the usual estimate, confirmation and spend limit; `--batch` sets scenarios per call.

`--mode teacher-labelled` asks the teacher for a free-form sentence about the snapshot and then for its label. Those records are marked `labeler: teacher:<model>` and get the structure checks only (there's no scenario to compare with).

Provenance records `origin: synthetic`, the pack and version, the world (whose id names its seed), the snapshot time, the scenario and the labeler.

## Label checks

`ft quality run` checks every extraction record before review. Failures are flags that keep the record out of the queue, the same as other quality flags:

| Flag | Meaning |
| --- | --- |
| `schema_invalid` | the arguments don't match the pack version's tool schema |
| `label_has_tier` | the label carries a tier |
| `unknown_intent`, `invalid_pack_id` | not one of the 12 intents, or an id the pack doesn't define |
| `unknown_entity` | a deal or person not in the roster as of `recorded_at` |
| `evidence_not_in_utterance` | evidence isn't copied exactly from the sentence |
| `wrong_date` | a due date isn't the date phrase resolved against `recorded_at` |
| `too_many_questions` | more than one clarifying question |
| `guessed_ambiguous` | an ambiguous name was resolved to one person instead of asked about |
| `excluded_criterion` | a criterion or field held out of training |
| `missing_field` | the intent needs a target or field the mutation lacks |
| `label_mismatch` | differs from the scenario's expected label (skipped once a reviewer has edited the label) |
| `utterance_length`, `refusal` | outside `min/max_utterance_chars`, or a refusal such as 作为一个AI |

The same checks run as the task verifier `extraction_label` in the `sales` sandbox.

**Blind cross-check.** `ft quality cross-check --sales` has a second model extract each scenario-first sentence without seeing its label. Where intents or people differ, the record is flagged `cross_check_disagrees` and moved to the front of the review queue. It doesn't block approval: the second model can be wrong. `--fake` uses an offline keyword extractor; otherwise the `judge:` model is used.

**Coverage.** `configs/quality.yaml` sets targets per cell `<intent>/<pack>/<clear|ambiguous>`, and `ft quality report` shows approved records against each. The generator weights intents by the gaps.

**Chinese text.** The template allows Han and Latin script, adds Chinese refusal patterns and compares sentences by character bigrams for near-duplicates. The `[recorded_at …]` line is ignored when comparing.

## Splits and gold sets

Worlds are `train` or `eval`. Training builds leave out records from evaluation worlds and from held-out packs, and report them (`eval_world`, `held_out_pack`). A build fails, naming the record, if an approved record uses an excluded criterion or copies a gold sentence (`strict_builds: true`).

Approved records from evaluation worlds become **gold sets**, one file per pack version:

<!-- gold-commands -->
```sh
../../bin/ft data gold export
../../bin/ft data gold check data/gold/c74111-3.jsonl
../../bin/ft quality run --fake --yes
```

`export` writes `data/gold/<pack>-<version>.jsonl` (sorted, so the same records give the same file) and `data/gold/<pack>-<version>.eval.jsonl`. Each gold item has the world, `as_of`, scope, sentence, `recorded_at` and the expected label, everything needed to rebuild the context through the sandbox. `--record ID` exports chosen records and refuses any from a training world.

The `.eval.jsonl` file joins the contamination check (`eval_sets: [data/gold/*.eval.jsonl]`): after `ft quality run`, a training record whose sentence matches a gold sentence is flagged `eval_overlap` and a build refuses it.

Experts can write gold items by hand in the same format; `ft data gold check` loads them through the label checks and fails on, for example, a person id that isn't in the referenced snapshot (`unknown_entity`).

To score a trained extractor on the gold sets (F1 per pack and intent, entity, date, evidence and tier accuracy, asked versus guessed on ambiguous names) and gate its promotion, see [evaluation.md](evaluation.md#extraction-evaluation-sales-capture-extractor).
