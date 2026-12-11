# Tasks

## 1. Project resolution and layout

- [x] 1.1 Add workspace discovery and project resolution (`--project`, `FT_PROJECT`, enclosing project, single project, otherwise list and exit non-zero) in a persistent pre-run hook that changes to the project root; verify unit tests for each rule and the ambiguous-selection scenario
- [x] 1.2 Keep the root layout working as an unnamed project with a migration notice; verify the existing e2e tests pass unchanged against the root layout
- [x] 1.3 Move the e2e and doc tests to build a scratch workspace with a project from a template; verify `go test ./...` passes

## 2. Templates and project commands

- [x] 2.1 Create `templates/blank`, `templates/order-management` (today's examples, configs, fixtures, tasks) and a `templates/sales-extractor` stub; verify a test that each template's configs load
- [x] 2.2 Add `ft project new|list|show` (kebab-case names, refuse existing, counts by state, datasets, runs, last activity); verify CLI tests for the "new project" scenario and the list output
- [x] 2.3 Document projects in `docs/projects.md` and update the README quick start to create a project first; verify the documented commands run in a doc test

## 3. Isolation

- [x] 3.1 Add store migration 6 (project in store metadata) and check the expected project on open; verify the copied-store scenario fails naming both projects
- [x] 3.2 Record `project` in dataset and run manifests and refuse mismatches in build, submit, eval and registry; verify a test per command, and that manifests without a project are accepted in place
- [x] 3.3 Record the source project when importing records exported from another project; verify the explicit-move scenario

## 4. Reviewers and review app

- [x] 4.1 Add `reviewers:` to `ft.yaml` and enforce it on human write actions in the store; verify the "reviewer from another project" scenario from both the CLI and the review app, and that an empty list allows everyone
- [x] 4.2 Add a base path to every template link, form and redirect; verify a test that crawls every page and fails on any link outside the base
- [x] 4.3 Serve all projects under `/p/<name>/` with the projects home page (queue size, flagged, approved this week, coverage gaps), sidebar project name and switcher; `--project` serves one; verify the switching-projects and two-projects scenarios
- [x] 4.4 Add the per-project Datasets page (versions, summary, coverage, approving reviewers and guideline versions); verify the dataset-summary scenario
- [x] 4.5 Make `ft agent mcp` require one project and report it in server info; verify the no-project scenario
- [x] 4.6 Update `docs/review.md` and `docs/agent.md` for projects, with new screenshots; verify the documented commands in a doc test

## 5. Migration

- [x] 5.1 Add `ft project migrate NAME` (refuse while the store is open, back up, move, set project, verify dataset hashes); verify the "migration keeps lineage" scenario on a copy of a populated workspace
- [x] 5.2 Run the full suite (`go vet ./...`, `go test ./...`, `-race` on cmd/ft and reviewapp); verify all pass

## Workflow follow-up

- Migrate the user's current workspace to `projects/order-management` and restart their review server, after asking them.
