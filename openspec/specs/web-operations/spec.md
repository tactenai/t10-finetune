# web-operations Specification

## Purpose

Lets reviewers see, and operators do, in the local app what the `ft` CLI shows and does for a project, with the same checks and results as the CLI, while a few commands stay deliberately CLI-only.

## Requirements

### Requirement: Same behaviour as the CLI
Every app action that has a CLI command SHALL apply the same checks, produce the same files and store changes, and record the same provenance as that command run with the same inputs. Where the CLI would refuse, the app SHALL refuse with the same reason. The app SHALL NOT run `ft` or a shell as a subprocess and SHALL NOT offer a free-form command line.

#### Scenario: Same dataset
- **WHEN** an operator builds a dataset in the app with the same approved records, ratios and seed as an earlier `ft data build`
- **THEN** the app's dataset has the same content hash as the CLI's

#### Scenario: Strict build refusal
- **WHEN** an approved record copies a gold sentence and an operator builds a dataset in the app
- **THEN** the build is refused naming the record and the gold item, as `ft data build` does

### Requirement: Runs and registry pages
Any reviewer SHALL be able to see in the app: the project's runs, newest first, with state as last polled; a run's manifest and its eval results; registry records; a model's lineage (run, provider job, dataset, approved records and, for extraction runs, gold files with hashes); promoted models; and the runs trained on a dataset version.

#### Scenario: Lineage
- **WHEN** a reviewer opens a registry record for an extraction run
- **THEN** the page shows the dataset version, the gold files with SHA-256 and item counts, per-pack F1 with held-out packs marked, and links to the dataset and its records

### Requirement: Eval results pages
The app SHALL show a run's eval results for chat, rollout and extraction modes: the metrics for base and tuned side by side, per-pack figures with held-out packs marked for extraction, and the gate decision with every rule listed as passed or failed with its numbers.

#### Scenario: Rejected extractor
- **WHEN** the gate rejected a run because the held-out pack fell below its floor
- **THEN** the results page shows the decision `reject`, the held-out floor rule as failed with the measured F1 and the floor, and the other rules with their outcomes

### Requirement: Sales pages
For a project with packs, any reviewer SHALL be able to see the 12 intents with their tiers, each pack's check result, and a world browser: accounts, deals, people with aliases and roles, collisions, and the ledger as of a chosen time, matching the snapshot the sandbox serves at that time.

#### Scenario: World as of a date
- **WHEN** a reviewer views world `train-c74111-1` as of 2026-11-01
- **THEN** people added and records written after that time are absent, and corrections recorded before it are shown with the record they correct

### Requirement: Checks pages
Any reviewer SHALL be able to see rounds with their audit progress, the result of validating a dataset version, and the result of checking a gold file, each with the same findings the CLI prints.

#### Scenario: Gold check failure
- **WHEN** a reviewer checks a gold file with an item whose person isn't in its snapshot
- **THEN** the page lists the item and `unknown_entity`

### Requirement: Local operator actions
Operators SHALL be able to, in the app: build a dataset, export its splits for a provider, back up the store, export gold sets, generate a sales world, recompute an eval, add or refresh a registry record, import an uploaded file as draft records, and export records to or import records from another project in the workspace. Each SHALL record the operator as author and show its result on completion.

#### Scenario: Upload import
- **WHEN** an operator uploads a JSONL file of chat records on the import page
- **THEN** the records are added as drafts with provenance naming the uploaded file and its hash, as `ft source import` would

#### Scenario: World generation
- **WHEN** an operator generates a world for pack `c74111`, seed 3, split `eval`
- **THEN** `data/worlds/eval-c74111-3.json` is written, byte-identical to `ft sales world --pack c74111 --seed 3 --split eval`, and its summary with collisions is shown

### Requirement: CLI-only commands
`project migrate`, `data restore`, `registry check`, `agent mcp`, `review serve` and `completion` SHALL stay CLI-only and SHALL NOT be offered in the app. The documentation SHALL list every CLI command with its page in the app or the reason it is CLI-only.

#### Scenario: Command map
- **WHEN** a reader looks up `data restore` in the documentation
- **THEN** it is listed as CLI-only, because it writes a new store at a file-system path of the user's choosing, and the app never accepts file-system paths
