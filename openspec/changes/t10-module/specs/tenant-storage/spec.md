# Spec Delta

## Purpose

Keeps the module's curation data, jobs and artifacts in its own Postgres database and volume, separated by tenant and by fine-tune project, while the CLI keeps its local SQLite files.

## ADDED Requirements

### Requirement: Postgres storage in the module's schema
In the module, the curation store SHALL live in Postgres at `DATABASE_URL`, in schema `tune`, with migrations applied at start under an advisory lock so replicas take turns. The service SHALL keep retrying for up to a minute while the database is starting.

#### Scenario: First start
- **WHEN** the service starts against an empty database
- **THEN** it creates schema `tune` and every table, records the applied migrations, and `/readyz` answers 200

#### Scenario: Two replicas start together
- **WHEN** the service and the worker start at the same moment against an empty database
- **THEN** the migrations are applied once and both start

### Requirement: Every row belongs to a tenant and a project
Every curation, job and artifact row SHALL carry a tenant ID and a project ID. Every read and write SHALL be scoped to the caller's tenant, and a row in another tenant SHALL be answered as not found.

#### Scenario: Another tenant's record
- **GIVEN** record `rec_1` in tenant A
- **WHEN** a person in tenant B asks for `rec_1`
- **THEN** the answer is not found, exactly as for a record that does not exist

#### Scenario: Same project name in two tenants
- **WHEN** tenants A and B each create a project named `sales`
- **THEN** both exist, and neither sees the other's records, datasets or runs

### Requirement: Projects are records inside a tenant
In the module a fine-tune project SHALL be created, listed and archived as data, with a kebab-case name unique within the tenant, its settings (the content of `ft.yaml` apart from reviewer names) and its reviewer and operator lists. Nothing SHALL cross projects, as in the CLI.

#### Scenario: Create a project from a template
- **WHEN** an admin creates project `sales` from the `sales-extractor` template
- **THEN** the project has the template's settings and quality configuration, an empty store, and no reviewers until the admin adds them

#### Scenario: Duplicate name
- **WHEN** an admin creates a second project named `sales` in the same tenant
- **THEN** it is refused with a conflict naming the existing project

### Requirement: Artifacts in an artifact store
Files the pipeline writes (dataset versions and splits, exports, run downloads, evaluation outputs, backups, uploaded sources) SHALL be stored under a tenant- and project-scoped key in the artifact store, which is a directory on a writable volume in the module. A dataset version's files SHALL NOT change after it is frozen.

#### Scenario: Read-only root filesystem
- **WHEN** the module runs with a read-only root filesystem and its artifact volume mounted
- **THEN** building a dataset writes only to the volume and `/tmp`

#### Scenario: Frozen dataset
- **WHEN** a job tries to write into an existing dataset version's files
- **THEN** the write is refused and the job fails naming the version

### Requirement: SQLite kept for the CLI
The CLI SHALL keep its SQLite store and workspace layout, and its single implicit tenant SHALL be `local`. The CLI and the module SHALL apply the same rules to records, revisions, proposals and state changes.

#### Scenario: Same rules on both backends
- **WHEN** the store test suite runs against SQLite and against Postgres
- **THEN** both pass the same tests, including lifecycle, proposal and round tests

### Requirement: Import a local project into a tenant
`ft tenant import` SHALL copy one local project (its store and artifacts) into a project in a tenant of a running module, through the module's API as a person with `tune:admin`, keeping record IDs, revisions, authorship and timestamps, and SHALL refuse a target project that already has records.

#### Scenario: Import a project
- **WHEN** an admin runs `ft --project sales tenant import --url <module URL> --into sales`
- **THEN** the tenant's `sales` project has the same records, revisions, proposals, guidelines, rounds and dataset versions, and the command prints the counts

#### Scenario: Target not empty
- **WHEN** the target project already has records
- **THEN** the import is refused before anything is written, naming the project and its record count

#### Scenario: Reviewer names without users
- **WHEN** an imported revision's author is a reviewer name that matches no user in the tenant
- **THEN** the revision keeps the name as its author, marked imported, and the command lists the unmatched names
