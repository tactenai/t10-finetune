# Tasks

## 1. Close the job input holes (ship first, on its own)

- [x] 1.1 Add the module's own input type, strict decoder and conversion for every existing job kind (design decision 1), used by `startJob` and again by the worker; verify a table test per kind: allowed fields pass, an unknown field gives `400 invalid_params` naming it and creates no job
- [x] 1.2 Refuse `paths`, `root`, `seed_file`, `endpoint`, `tuned_model` and `key_env`, and resolve run settings names inside the project's folder through `os.Root`; verify regression tests where another tenant's file is never read, a test server gets no request when `key_env` is `RIVER_API_KEY`, and a symlink or `..` in a settings name is not found
- [x] 1.3 Fail a queued job whose inputs the new rules refuse, before it reads or calls anything; verify a worker test with such a job written straight to the store
- [x] 1.4 Cap `spend_limit` at the project's limit; verify a test that a higher value is refused and a lower one is used
- [x] 1.5 List each kind's inputs, and the ones that stay CLI-only and why, in `docs/t10-module.md`; verify a test that compares the table with the job kinds in code

## 2. Uploads and imports

- [x] 2.1 Add the uploads folder to `internal/artifacts` and the upload store (hash name, details file, list, delete, duplicate detection); verify tests for a hostile name, a repeated file, the 64 MB cap leaving no temporary file, and two projects with the same file
- [x] 2.2 Split row parsing from record creation in `internal/sourcing` and take a reader with a display name; verify existing importer and CLI tests pass unchanged and that a 20-row preview creates no records
- [x] 2.3 Add the uploads page (upload, list, choose columns and format, preview) for operators; verify page tests for CSV columns, a marked bad row, a reader seeing no upload form, and a cross-site post refused
- [x] 2.4 Add the `source.import` job kind with skipped lines in its result and the "already imported" tick; verify worker tests for 97 of 100 rows imported, provenance naming the original file and line, and a second import refused without the tick
- [x] 2.5 Support agent session formats with an uploaded tool definitions file; verify with `data/examples/sessions/` from the order-management template
- [x] 2.6 Let document generation take uploads; verify a job test whose drafts name the original file, and that the estimate comes first
- [x] 2.7 Document importing in `docs/t10-module.md`; verify by following it on a running service and worker with an artifact folder (`make alone` runs neither a worker nor a volume)

## 3. Run and model settings

- [x] 3.1 Add the settings store over `configs/runs/` and the template's files (list, read, copy, save by node tree, delete, hash check); verify tests that comments and unshown provider options survive, a stale hash is refused, and `quality.yaml` isn't listed
- [x] 3.2 Map `runs.ConfigError` problems to form fields; verify a test that every problem `Config.Validate` can report lands on a field or in the form's general list
- [x] 3.3 Add the run settings pages (list, view, form, copy, delete) in both languages; verify page tests for two problems shown at once, a file outside the project refused, and read-only for non-operators
- [x] 3.4 Fix a run's settings and dataset version in its job when it is created, for the form, the API and the `run.submit` action; verify tests that build a newer dataset and edit the settings between estimate and confirmation, and that `module/ontology.json` is unchanged
- [x] 3.5 Add the model settings form for administrators; verify tests that an operator's post is refused, the next quality job uses the new model and limit, and no response contains an environment variable's name
- [x] 3.6 Have the worker report provider readiness and show it on run settings; verify tests for River with no key, with no price and ready, and that the file never contains a test key's value
- [x] 3.7 Document both kinds of settings in `docs/t10-module.md`; verify each setting named there exists in code

## 4. Job forms

- [x] 4.1 Replace the JSON box with a form per kind, with defaults, choices from the project and both languages; verify a page test that walks every job kind and finds its form and no JSON field
- [x] 4.2 Show a rejected form again with its problems and values; verify with shares that add up to 1.1
- [x] 4.3 Show why a form can't be used when its data is missing; verify for evaluation without a finished run and building without approved records
- [x] 4.4 Add "Fine-tune on it" to dataset rows; verify that it opens the form with that version chosen and the job uses it

## 5. Results pages

- [x] 5.1 Add the Evaluations and Models sections and lists; verify navigation tests per role and that another tenant's items never appear
- [x] 5.2 Add the run page with its settings, provider message, links, and Evaluate or Cancel by status; verify tests for a failed, an unfinished and a succeeded run
- [x] 5.3 Add the evaluation page for chat, agent and extraction results, with reasons, held-out packs and the small-sample note; verify a page test for each from a fake run, one of them rejected
- [x] 5.4 Add the paged examples view with the worst regressions first; verify ordering, 20 to a page, and that record text is escaped
- [x] 5.5 Add the model page with its origin and the approvers; verify an evaluated and a never-evaluated model
- [x] 5.6 Fall back to the index summary when files are missing, and answer not found across projects and tenants; verify both with tests, including an ID containing `..`
- [x] 5.7 Link finished-job notifications to the run or evaluation they produced, and document the pages with screenshots in `docs/t10-module.md`; verify the notification test's links open

## 6. Integration

- [x] 6.1 Add a test that goes through HTTP only: upload a CSV, preview, import, run quality, approve, build, copy and edit run settings, start and confirm a fake run, evaluate it, and open the run, evaluation and model pages; verify it passes on Postgres
- [ ] 6.2 Run `make image-test`, then `make contract`, `make up` and `make smoke` in a t10 project on the current template; verify all pass, and do the same path by hand once in the browser in Chinese
