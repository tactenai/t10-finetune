# Tasks

## 1. Brief generation in sourcing, ops and the CLI

- [x] 1.1 Add the `brief-expand` v1 prompt (`FORMAT: messages-json`) and `Generator.FromBrief` in `internal/sourcing`: topics in turn, examples read as a transcript with line-numbered errors, provenance `brief: <topic>`, unusable replies skipped; verify unit tests with a fake model for 10 drafts over 3 topics (4/3/3), a reply that doesn't parse (skipped and counted), and examples with an `Assistant:` turn first (refused naming the line)
- [x] 1.2 Add `ops.GenerateBrief` with the estimate, confirmation and spend-limit stop the other generators have; verify a test that stops at the limit and keeps the drafts made so far, and that bad examples are refused before anything is confirmed or spent
- [x] 1.3 Add `ft source generate brief` (`--brief`/`--brief-file`, `--topics-file`, `--examples-file`, `-n`, `--category`, `--fake`, `--yes`) and document it in `docs/sourcing.md`; verify an e2e CLI test that `--brief "A returns assistant" -n 3 --fake --yes` makes 3 drafts in the selected project

## 2. The brief job in the module

- [x] 2.1 Add the `source.generate.brief` kind (inputs, limits from the spec, `llm` spend limit, `generate` lock), with a row in the job-inputs table in `docs/t10-module.md`; verify table tests: allowed fields pass, `n` of 0 and 501, an empty brief, 51 topics and a 4,001-character brief are each refused naming the field, and `TestJobInputsAreDocumented` passes
- [x] 2.2 Add its form (description, topics and examples as multi-line fields, topics split by line, in both languages) with no "can't be used" rule; verify that `TestEveryJobKindHasAForm` covers it, that the form is usable on a project with no records or uploads while the seed and document forms say what they need, and that bad examples come back beside their field with the values kept
- [x] 2.3 Verify end to end in the module: from the form on an empty project, a dry-run brief job for 10 drafts over 2 topics creates 10 drafts (5 per topic in provenance), and without the dry run the job waits for its estimate before any model call; add the brief to the generating section of `docs/t10-module.md`

## 3. Paste instead of upload

- [x] 3.1 Add the paste form to the Uploads page and `POST …/uploads/paste`, plus the JSON body on `POST /v1/projects/{project}/uploads`, through one function that cleans the name, adds the kind's extension and calls `uploads.Dir.Save`; verify tests for pasted conversations previewing as 3 transcript rows and importing as 3 drafts, a pasted document offering question generation, the same text twice going to the existing upload, 2 MiB refused with the suggestion to upload a file, whitespace refused, `../../other/notes` becoming `other-notes.md`, a reviewer seeing no box, and a cross-site post refused
- [x] 3.2 Document pasting in the importing section of `docs/t10-module.md`; verify each kind named there matches the form's choices

## 4. Demo data

- [x] 4.1 Find a template's demo files (`data/examples/demo/*.jsonl` in its embedded files) and count their conversations; verify order-management gives `support.jsonl` with 30, and blank and sales-extractor give none
- [x] 4.2 Add the offer to the Uploads page and the Jobs page, and `POST …/uploads/demo`, which saves `demo-<file>.jsonl` uploads and starts their import jobs, with the "already imported" confirmation on a second press; verify tests that an order-management project imports 30 drafts with their categories and `demo-support.jsonl:<line>` provenance, that a blank project shows no offer, that a second press asks for confirmation and adds nothing without it, and that the drafts aren't approved
- [x] 4.3 Document demo data in `docs/t10-module.md`, including that deleting the upload leaves the records, which are rejected in review instead; verify by loading it on the running scratch stack and checking the review queue after quality

## 5. Whole path

- [x] 5.1 Extend `TestFromUploadToJudgedModel`, or add a sibling test, that starts a new project from a dry-run brief and pasted conversations instead of a CSV file and reaches a judged model through HTTP only; verify it passes on Postgres
- [ ] 5.2 Rebuild the image and run it in the scratch t10 project (`docker build -t t10-tune:dev .`, refresh `modules/tune/src`, `make up`, `make smoke`), then follow brief, paste and demo data once in the browser in Chinese; verify smoke passes and each path reaches the review queue
