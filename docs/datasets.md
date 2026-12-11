# Dataset versions

Training never reads the curation store directly. `ft data build` freezes the current revision of every **approved** record into a dataset version: a directory of JSONL files named by a hash of its contents. Runs refer to that hash, so a model can always be traced back to the exact records and revisions it trained on.

## Canonical format

Each line of `train.jsonl`, `val.jsonl` and `test.jsonl` is one provider-neutral record:

```json
{"id":"r_3f9c0a1b2c3d4e5f",
 "messages":[{"role":"user","content":"How long do refunds take?"},
             {"role":"assistant","content":"Refunds are issued within 14 days."}],
 "metadata":{"revision_id":42,"category":"returns",
             "provenance":{"origin":"document","source_ref":"refund-policy.md#passage-1","model":"...","prompt_version":"doc-qa@v1"}}}
```

`manifest.json` records the version hash, seed, split ratios, counts per split, the records left out and why, each record's revision id, and any cross-split leaks.

## Build

```sh
ft data build                 # seed 0, 80/10/10 splits
ft data build --seed 7 --train 0.9 --val 0.05 --test 0.05
```

```
dataset version f8fa34ffbe4dbaf3 at projects/order-management/data/canonical/f8fa34ffbe4dbaf3
  train 10 · val 3 · test 1
  left out: state:draft 2;
```

- **Only approved records**, at their current revision. Records still in draft or review, rejected records, duplicates and records matching evaluation data are left out and counted.
- **Same input, same version:** building again from the same approved revisions and seed gives the same hash and reuses the directory. Any edit or new approval gives a new version, and old versions are never rewritten (their files are read-only).
- **Stable splits:** a record's split is computed from its id and the seed alone, so adding records never moves an existing record to another split. The seed is part of the version.

`ft data list` shows the versions built so far.

## Validate

```sh
ft data validate f8fa34ffbe4dbaf3 --max-tokens 4096
```

This runs locally before anything is uploaded. It checks that each record has a user turn, ends with an assistant answer, uses known roles and has no empty content. It also checks for duplicate ids, records over the token limit, and the same question appearing in two splits (a cross-split leak).

Token counts are estimated at about 4 characters per token plus a small per-message overhead. That is close enough to catch outliers, but set `--max-tokens` with some margin below the model's real context limit. An exact counter for a specific base model can be plugged in through the `TokenCounter` interface.

## Export

```sh
ft data export f8fa34ffbe4dbaf3 --format openai-chat
```

```
train: data/exports/f8fa34ffbe4dbaf3/train.openai-chat.jsonl (10 records)
val: data/exports/f8fa34ffbe4dbaf3/val.openai-chat.jsonl (3 records)
```

- Only the **train and validation** splits are exported. The test split is held out for evaluation and is never written for training.
- Export validates first and refuses a version with issues.
- Export scans the exported splits for secrets and personal data. Any finding blocks the export, and the matches are listed with their values masked. Remove the content (edit or reject the record, then rebuild), or confirm with `--allow-sensitive`.
- `openai-chat` is the `{"messages":[...]}` format most OpenAI-compatible fine-tuning services accept. Provider adapters register their own formats.

`ft run submit` performs the same validation, scan and export itself, so you only need `ft data export` to inspect files.

## Backing up the curation store

```sh
ft data backup                                  # data/backups/curation-<UTC time>.db
ft data restore data/backups/curation-20261206T180100Z.db /tmp/restored.db
```

Backups are safe to take while the review app is running. A restore writes to a new path and never overwrites an existing store.

## Agent sessions in a dataset

Approved sessions build into a version like chat records. Each line keeps its `tool_set` hash, and the version directory gets a `tool_sets.json` with the definitions those hashes name, so a version is self-contained. Chat records are unaffected: a version with no sessions has the same hash it always had.

Sessions export only in a format that carries tool calls. `openai-chat-tools` is the OpenAI fine-tuning shape with tools: each line has the session's `tools` and its `messages`, with assistant `tool_calls`, `role: "tool"` results, and `"weight"` on every assistant message: `1` to train on it, `0` for a turn a reviewer masked (kept as context only). Tool results, user turns and the system prompt are never trained on. Exporting sessions in a chat-only format such as `openai-chat` is refused and says how many sessions there are.

`ft data build` warns when approved sessions were made with a harness's older tool set (see [review](review.md#agent-sessions)).
