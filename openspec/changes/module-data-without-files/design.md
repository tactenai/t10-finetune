# Design

## Context

See proposal.md for why. What shapes the approach:

- **Generation already has a pattern.** `sourcing.Generator` has `ExpandSeeds`, `GenerateFromDocuments` and `Distill`. Each has a versioned `llm.Prompt` that declares its reply shape with a `FORMAT:` line, so the offline dry-run model answers in shape. Each records provenance and keeps going past replies it can't parse. `ops` wraps each one with an estimate, a confirmation and the spend limit, and the module's job kinds call `ops`.
- **Job inputs are the module's own** (module-operator-pages, decision 1). Each kind declares its fields, a strict decoder and a check that `startJob` and the worker both run. A new kind follows the same path, and `TestJobInputsAreDocumented` keeps `docs/t10-module.md` in step.
- **Uploads are named by content** (`uploads.Dir.Save(name, by, reader)`), with the 64 MB cap, UTF-8 check and duplicate detection inside `Save`. The import job (`source.import`) and its "already imported" tick work on any upload.
- **Templates are embedded** (`templates.FS(name)`) and copied into a project's folder when it is made. order-management carries `data/examples/demo/support.jsonl`: 30 conversations with categories, in the format the JSONL importer reads. Nothing uses it yet.

## Goals / Non-Goals

**Goals:**
- Each new way in ends in the existing paths: drafts that quality checks and reviewers review, or an upload that previews and imports.
- No new storage, tables or job-running machinery.

**Non-Goals:**
- Making brief drafts as good as seeded ones. A brief is a starting point: reviewers approve the good drafts, and those become seeds.
- A demo-data format of its own. Demo files are ordinary importable JSONL.

## Decisions

### 1. Brief generation is a fourth generator in `internal/sourcing`

`Generator.FromBrief(ctx, BriefOptions{Brief, Topics, Examples, N, Category})` sits beside `ExpandSeeds`. Its prompt `brief-expand` v1 declares `FORMAT: messages-json`, so `ParseMessagesJSON` and the dry-run model work unchanged. Draft *i* is written for topic `Topics[i % len(Topics)]`. Each prompt shows the description, that topic, the examples, and the draft's number in the batch, and asks for a new example that varies wording and difficulty. Provenance is `OriginSynthetic`, with the model, the prompt version, and `SourceRef: "brief: <topic>"` (or `"brief"` without topics).

`ops.GenerateBrief` estimates with `Client.EstimateJob(N, tokens of description+examples+600)`, as `GenerateSeeds` does, then confirms and runs. The CLI command `ft source generate brief` calls it.

*Alternative: a generic "generate" with seeds optional.* Rejected: seeds and briefs prompt differently, and keeping the prompts separate keeps each one's provenance exact.

*Alternative: ask for all N drafts in one call.* Rejected: long replies get cut off and repeat themselves, and one bad reply would lose everything. One call per draft matches the other generators, and lets the spend limit stop between drafts.

### 2. Examples are parsed as a transcript, then shown, not stored

Examples go through the transcript reader `sourcing` already has (`User:` / `Assistant:`, `---` between conversations), so the format is the one the paste box and imports use. A problem is reported with its line, as `invalid("examples", ...)`, so the form shows it beside the field. Parsed examples are put into the prompt and never written as records: the operator can paste them on the Uploads page to import them.

### 3. The module's kind: `source.generate.brief`

Inputs: `brief`, `topics` (a list of strings; the form splits its text box by line, dropping empty lines), `examples`, `n` (default 20), `category`, plus `fake` and `spend_limit`. The check enforces the limits in the spec and the `llm` role's spend limit. The kind takes the `generate` lock, so it doesn't run beside the other generators. Its form is the generic job form: the form engine (`jobforms.go`) supports a `formLong` field already, and topics become `formLong` text split by line. It has no `unavailable` rule, so it is the one generator usable on an empty project.

### 4. Paste is another way into `uploads.Dir.Save`

`POST /t/{tenant}/p/{project}/uploads/paste` takes `kind`, `name` and `text` as a form, up to 1 MiB plus a margin for the other fields. It builds the name: the given name without a known extension, with every run of characters other than letters (any script, so Chinese names stay readable), digits, `_` and `-` replaced by `-`, trimmed and cut to 80 characters, defaulting to `pasted-<yyyymmdd-hhmm>`, plus the kind's extension (`.txt` for conversations, which `FormatOf` reads as a transcript, `.csv`, `.jsonl` or `.md`). It then calls `Save` with a `strings.Reader`. On success it goes to the upload's page, so preview, columns and import are the existing ones. The API's `POST /v1/projects/{project}/uploads` also takes `application/json` `{name, kind, text}` and goes through the same function. Its errors name the input they are about (`field`), as job inputs' errors now do.

*Alternative: put pasted text straight into the import job's inputs.* Rejected: it would skip the preview, put large text in job rows, and bypass the duplicate and "already imported" checks.

### 5. Demo data: `data/examples/demo/*.jsonl` in the project's template

A template offers demo data if its embedded files have JSONL files under `data/examples/demo/`. The embedded template, not the project's copy, is the source, so an edited or removed project file doesn't change what "demo data" means. The count shown is the number of non-empty lines.

"Load demo data" (`POST …/uploads/demo`) saves the demo files as one upload, so it is one import job: only one import may be queued in a project at a time. A single file keeps its name with a `demo-` prefix (`demo-support.jsonl`), and several are joined as `demo-<template>.jsonl`. Provenance then reads `demo-support.jsonl:12`, which marks it as demo data. The job is `source.import` with `format: jsonl` and `category_field: category`, and the button goes to its page. If an upload was imported already, the page shows the "already imported" tick, as the import form does, and the post carries `again`. The offer reads the uploads' details to say "already loaded".

*Alternative: a `demo_data:` setting in `ft.yaml`.* Rejected: `projectcfg` decodes strictly and the CLI reads the same file, so a new field would touch every template and the CLI for a convention a folder expresses.

## Risks / Trade-offs

- [Brief drafts repeat each other] → Topics spread them, and each prompt carries the draft's number and asks for variety. Quality's near-duplicate check removes repeats before review.
- [A long brief or examples make every call costly] → Length limits on the text, and the estimate shows the cost before anything is spent.
- [Pasted CSV from a spreadsheet has odd quoting or a different separator] → The existing preview shows how it reads before importing. Only commas are supported, as for files, and the preview's message says so.
- [Demo data mixes with real data] → Its provenance names the demo file, and reviewers see it. Deleting the demo upload leaves its records alone, as for any upload, so cleaning up means rejecting them in review. The docs say so.

## Migration Plan

No data migration. The new kind, routes and form arrive together. Rolling back to an older image leaves pasted and demo uploads as ordinary uploads. Queued brief jobs fail as an unknown kind, so let them finish or cancel them first.

## Open Questions

- Should `sales-extractor` later get demo data, generated from its world and scenarios at build time? It doesn't change this design: it would add files under its `data/examples/demo/`.
