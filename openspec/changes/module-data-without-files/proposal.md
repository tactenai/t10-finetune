# Proposal

## Why

In the t10 app, a project can only get its first data from an uploaded file. Generating from seeds needs approved records, and generating from documents needs an uploaded document. An operator who has a clear idea of the assistant they want, but no CSV, JSONL or document on disk, can't start. Trying the app on a new project means making a file first.

## What Changes

- **Generate from a brief.** A new job kind, `source.generate.brief`. The operator describes the assistant, lists the topics to cover, optionally pastes two or three example conversations, and asks for N drafts. A model writes N draft conversations, spread across the topics, for checking and review like any other draft. It needs no file and no approved records. It is paid: the estimate comes first and must be confirmed, the project's spend limit applies, and a dry run with the offline model is offered. The CLI gets the same operation as `ft source generate brief`.
- **Paste instead of upload.** The Uploads page gets a text box. Pasted conversations (`User:` / `Assistant:` turns), CSV, JSONL, or a document become an upload, just as a file would, with the same preview, column choice and import. A pasted document can be used to generate questions, like an uploaded one.
- **Start from demo data.** When a project's template carries demo conversations (order-management has 30), operators get a button to import them. They arrive as drafts, so the project has something to check, review and build from right away.

Out of scope: typing single records into a form; demo data for `sales-extractor`, whose records come from its world and scenario tools, and for `blank`; generating agent sessions (tool-calling) from a brief; translating generated drafts.

## Capabilities

### New Capabilities
- `module-brief-generation`: generating draft conversations from an operator's written brief, in the module and the CLI.
- `module-paste-import`: turning pasted text into an upload that previews and imports like a file.
- `module-demo-data`: importing a project template's demo conversations from the app.

### Modified Capabilities
None. `openspec/specs/` is empty: `module-imports` and `module-job-forms` are still in the unarchived `module-operator-pages` change. This change adds to them without changing their requirements. Pasted text becomes an ordinary upload, and the new job kind follows the input rules those specs set for every kind.

## Impact

- **Code:**
  - `internal/sourcing`: a brief prompt and generator beside `ExpandSeeds`.
  - `internal/ops`: `GenerateBrief`.
  - `cmd/ft`: `source generate brief`.
  - `internal/tunemodule`: the job kind's inputs and form, the paste form, and the demo data button.
- **API:** `POST /v1/projects/{project}/jobs` accepts the kind `source.generate.brief`. `POST /v1/projects/{project}/uploads` also accepts a JSON body `{name, kind, text}` for pasted text. A job's `400 invalid_params` error gains `field`, naming the input the problem is with. The ontology doesn't change.
- **Templates:** demo data is found by convention in `data/examples/demo/*.jsonl`, which order-management already has. No template changes.
- **Storage:** none new. Pasted text and demo files are stored as uploads, in the existing `data/sources/` folder.
- **Docs:** `docs/t10-module.md` (importing and generating), `docs/sourcing.md` (the CLI command), and the job-inputs table that a test compares with the code.
