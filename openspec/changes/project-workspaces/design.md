# Design

## Context

See proposal.md for why. Today every default path is relative to the working directory: `--store data/curation.db`, `configs/quality.yaml`, `--datasets data/canonical`, `--runs-dir runs`, `registry`, and `ft.yaml`/`ft.local.yaml`. The River worker is embedded in the binary, keys come from environment variables, and the review app (`reviewapp.New(store, reviewer, qc, agent)`) serves one store with absolute links (`/records/…`, about 50 links and forms across 8 templates).

## Goals / Non-Goals

**Goals:**
- A project is self-contained: copying `projects/<name>/` copies everything needed to rebuild its datasets and lineage.
- Commands written today keep working inside a project unchanged.
- Domain experts review only their projects.

**Non-Goals:**
- Logins or access control beyond reviewer names: the app stays on localhost for 1–3 trusted reviewers, and the reviewer list prevents mistakes, not attacks.
- Sharing records, packs or guidelines between projects. Templates copy files at creation; after that, projects diverge.
- Per-project keys or provider accounts.

## Decisions

### 1. Select the project first, then change directory
`cmd/ft` resolves the project in a persistent pre-run hook (flag → `FT_PROJECT` → enclosing `projects/<name>/` → the single project) and changes the working directory to the project root before any command runs. Every existing relative default then resolves inside the project with no per-command changes, and tests that `t.Chdir` into a scratch project keep working.
The workspace root is found by walking up from the working directory to the nearest directory that contains `ft-workspace.yaml` (written by `ft project new` and `ft project migrate`). A bare `projects/` directory is not enough: home directories often have one (`~/projects/`), which would turn every checkout under it into a "project". Relative file arguments also resolve inside the project after the change of directory; docs say so.
*Alternative:* thread a project root through every path. Rejected: dozens of call sites for the same result, and easy to miss one.

### 2. Projects are marked in the store, manifests and server info
The store's metadata gets `project` (migration 6), set at `ft project new` or migration. `curation.Open` takes the expected project and fails on a mismatch. Dataset manifests and run manifests gain `project`; `data build`, `run submit`, `eval run` and `registry` refuse a mismatch. Manifests written before this change have no project and are accepted as the project they sit in.

### 3. Reviewer lists live in `ft.yaml`
A reviewer's own name can be set once for the workspace in the root `ft.local.yaml`; a project's `ft.local.yaml` overrides it.
`reviewers: [felix, alice]`. The check sits in the curation store's write paths for human actions (approve, reject, edit, audit, accept proposal, publish guideline, approve round), so the CLI, the review app and bulk commands all enforce it the same way. Agents' proposal writes are unaffected; a human still has to accept them.

### 4. One server, one `reviewapp.Server` per project, mounted under a prefix
`ft review serve` opens every project's store and mounts a `reviewapp.Server` at `/p/<name>/` with `http.StripPrefix`. Templates get a `base` value and every link, form action and redirect is written as `{{.Base}}/records/…`; a test walks every page and fails on any absolute link without the base. The layout's sidebar shows the project name and a switcher; `/` is the projects home. `--project` mounts one project at `/p/<name>/` and redirects `/` to it.
*Alternative:* one server process per project on different ports. Rejected: reviewers would juggle ports and the home page with all queues would not exist.

### 5. Datasets page per project
A read-only page lists dataset versions from the project's `data/canonical/` with per-version summary (records, splits, categories), coverage against the project's targets, and approving reviewers and guideline versions taken from the records' review history. No new storage.

### 6. Migration moves files, never rewrites content
`ft project migrate NAME` checks no server holds the store (SQLite lock), copies everything to `backups/pre-project-<time>/`, moves `ft.yaml`, `ft.local.yaml`, `configs/`, `data/`, `runs/` and `registry/` into `projects/NAME/`, sets the store's project and verifies dataset hashes. Absolute paths in run manifests are not used today; any relative path stays valid because the project root becomes the working directory.

### 7. Templates
`templates/<name>/` holds files copied by `ft project new`. `order-management` is today's examples and configs (FAQ, refund policy, seeds, sessions, curation sandbox and tasks). `blank` has `ft.yaml` and an empty quality config. `sales-extractor` is a stub with `ft.yaml` until the sales change fills it.

## Risks / Trade-offs

- [Changing directory hides where files go] → every command that writes prints the project name and paths relative to the workspace (`projects/sales/data/…`).
- [The user's running server uses the root layout] → migration refuses while the store is open and prints how to restart the server.
- [Tests and docs assume the root layout] → they move to a scratch project in one task, before other work, so later failures aren't layout noise.

## Migration Plan

1. Ship with root-layout fallback and a notice.
2. User runs `ft project migrate order-management`, restarts `ft review serve`.
3. Rollback: restore from `backups/pre-project-<time>/`; older binaries ignore the store's project field.
