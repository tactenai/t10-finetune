# Proposal

## Why

The t10 folder is one fine-tune project: one store (`data/curation.db`), one `ft.yaml`, one quality config, and one set of datasets, runs and registry entries, all resolved from the working directory. The support demo, the agent-session examples and the coming Kuaidan Rocket extractor data would all land in the same store and review queue, with one coverage report and one contamination index. They have different packs, quality rules, held-out sets and reviewers' guidelines, so the data pipeline has to be organised by project before the sales data goes in.

## What Changes

- **Projects as directories:** a workspace holds projects under `projects/<name>/`. Each project has its own `ft.yaml`, `configs/`, `data/` (store, sources, fixtures, tasks), `data/canonical/` datasets, `runs/` and `registry/`. Code, the River worker and keys stay shared at the workspace root.
- **Selecting a project:** `--project NAME` or `FT_PROJECT` on every command, or run from inside a project directory. With no project selected and more than one present, commands stop and list the projects.
- **Project commands:** `ft project new NAME --template blank|order-management|sales-extractor`, `ft project list` (records by state, datasets, runs, last activity), and `ft project show`.
- **Isolation guards:** each store, dataset version and run manifest records its project; opening another project's store, building from another project's records, or submitting another project's dataset is refused. Moving data between projects is an explicit export and import with provenance.
- **Review by project:** each project (for example `sales` or `order-management`) has its own review queue, guidelines, coverage targets, dataset versions and **reviewers**: `ft.yaml` lists who may approve in that project, so domain experts review their own area. The review app opens on a list of the reviewer's projects with their queue sizes.
- **One review app, many projects:** `ft review serve` serves every project under `/p/<name>/` with a project switcher in the sidebar and the project's name on every page; `--project` limits it to one. The MCP server (`ft agent mcp`) serves one project.
- **Migrating the current layout:** `ft project migrate NAME` moves today's root-level store, configs, datasets, runs and registry into `projects/NAME/` after a backup. Until then, a root-level layout keeps working as a single unnamed project, with a notice.
- **Templates:** the current examples become the `order-management` template; `sales-extractor` is a stub filled in by the `sales-extractor-synthetic-data` change.

## Capabilities

### New Capabilities
- `project-workspaces`: how a workspace holds several fine-tune projects, how a project is selected, created, listed and migrated, and how data is kept from crossing projects in the pipeline, review app and MCP server.

### Modified Capabilities
None in `openspec/specs/` (no archived specs yet). The behaviour of the foundation and agent-session capabilities is unchanged inside a project; only where their files live changes.

## Impact

- **Code:** `cmd/ft` (project resolution before every command, `project` commands, defaults made project-relative); `internal/curation` (store metadata: project id), `internal/datasets` and `internal/runs` (project in manifests and checks); `internal/reviewapp` (base path in every link and form, project switcher, multi-project server).
- **Layout:** `projects/` and `templates/` at the workspace root; existing tests and docs move to the project layout. The running review server must be restarted after migration.
- **Data:** one store migration adds the project id to store metadata; record and dataset hashes are unchanged.
