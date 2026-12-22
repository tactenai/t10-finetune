# project-workspaces Specification

## Purpose

Lets one t10 workspace hold several fine-tune projects side by side, each with its own data, settings, datasets, runs and review queue, so that data, checks and lineage never mix between projects.

## Requirements

### Requirement: A project is a directory with its own data and settings
A project SHALL be a directory `projects/<name>/` containing `ft.yaml` and, as it is used, `configs/`, `data/`, `data/canonical/`, `runs/` and `registry/`. Every path a command reads or writes by default SHALL resolve inside the selected project.

#### Scenario: Default paths
- **WHEN** a user runs `ft --project sales quality run`
- **THEN** it reads `projects/sales/configs/quality.yaml` and `projects/sales/data/curation.db`, and nothing outside that directory is written

### Requirement: Selecting a project
A command SHALL use the project named by `--project`, else `FT_PROJECT`, else the project directory containing the working directory. If none applies and the workspace has more than one project, the command SHALL stop and list the projects; with exactly one, it SHALL use it.

#### Scenario: Ambiguous selection
- **WHEN** a user runs `ft data build` at the workspace root with projects `order-management` and `sales`
- **THEN** the command exits non-zero, listing both projects and how to choose one

#### Scenario: Inside a project
- **WHEN** a user runs `ft review queue` from `projects/order-management/data/`
- **THEN** it uses the `order-management` project

### Requirement: Creating and listing projects
`ft project new NAME --template T` SHALL create a project from a bundled template (`blank`, `order-management`, `sales-extractor`) and refuse an existing name or a name that is not lower-case kebab-case. `ft project list` SHALL show each project with record counts by state, dataset versions, runs and last activity.

#### Scenario: New project
- **WHEN** `ft project new acme-orders --template order-management` runs
- **THEN** `projects/acme-orders/` contains `ft.yaml`, the template's configs and examples, and an initialised store marked with project `acme-orders`

### Requirement: Data does not cross projects
Each store, dataset version and run manifest SHALL record its project. Commands SHALL refuse to open a store marked with another project, build from it, or submit, evaluate or register a dataset or run from another project. Moving records between projects SHALL require exporting and importing them, which records the source project in provenance.

#### Scenario: Copied store
- **WHEN** `projects/sales/data/curation.db` is a copy of the `order-management` store and a command opens it
- **THEN** the command fails, naming both projects

#### Scenario: Explicit move
- **WHEN** records exported from `order-management` are imported into `acme-orders`
- **THEN** each imported record's provenance names `order-management` as its source project

### Requirement: Review app serves projects separately
`ft review serve` SHALL serve every project under `/p/<name>/`, show the current project's name on every page with a switcher to the others, and keep queues, reports, guidelines and agent proposals per project. With `--project`, it SHALL serve only that project. Every link, form and redirect SHALL stay within the current project.

#### Scenario: Switching projects
- **WHEN** a reviewer approves a record in `sales` and switches to `order-management`
- **THEN** the support queue is unchanged, and the approval appears only in the `sales` audit trail

### Requirement: Review app starts from the projects
The review app's home page SHALL list the projects the reviewer can review, each with its pending queue size, flagged records, records approved this week and coverage gaps, and SHALL open the reviewer's last project directly when they review only one.

#### Scenario: Two projects
- **WHEN** reviewer `felix` is listed in `sales` and `order-management` and opens the app
- **THEN** the home page shows both projects with their queue counts, and choosing `sales` opens its queue

### Requirement: Reviewers are assigned per project
A project's `ft.yaml` SHALL list its reviewers. Only listed reviewers SHALL approve, reject, edit or audit records, accept proposals, publish guidelines or approve rounds in that project; others SHALL be able to read it. With no list, any reviewer may review, as today.

#### Scenario: Reviewer from another project
- **WHEN** `bob` is listed only in `order-management` and tries to approve a record in `sales`
- **THEN** the approval is refused, naming the project's reviewers, and the record is unchanged

### Requirement: Dataset versions are reviewed within their project
Each project SHALL have a Datasets page in the review app and `ft data list`, showing only that project's dataset versions. A version's page SHALL show its records, coverage against the project's targets, the guidelines versions and the reviewers who approved its records.

#### Scenario: Dataset summary
- **WHEN** a reviewer opens dataset version 3 of `sales`
- **THEN** it lists `sales` records only, coverage against `sales` targets, and the `sales` reviewers who approved them

### Requirement: MCP server serves one project
`ft agent mcp` SHALL serve exactly one project, selected like any other command, and SHALL report the project name in its server info.

#### Scenario: No project selected
- **WHEN** an agent starts `ft agent mcp` at the workspace root with two projects and no `--project`
- **THEN** the server refuses to start, listing the projects

### Requirement: Migrating the single-project layout
`ft project migrate NAME` SHALL back up and move a root-level store, `ft.yaml`, `configs/`, `data/`, datasets, runs and registry into `projects/NAME/`, keeping record, dataset and run hashes. Until migrated, a root-level layout SHALL keep working as one project, with a notice suggesting the migration.

#### Scenario: Migration keeps lineage
- **WHEN** the current workspace is migrated to `projects/order-management`
- **THEN** `ft --project order-management registry lineage <run>` shows the same dataset hash, records and reviewers as before the move, and a backup exists under the workspace's `backups/`
