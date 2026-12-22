# Projects

A workspace holds several fine-tune projects side by side, for example `sales` (the Kuaidan Rocket capture extractor) and `order-management` (the support demo). Each project has its own settings, data, review queue, reviewers, datasets, runs and registry, so records, quality checks and lineage never mix.

```
t10-finetune/                 the workspace (ft-workspace.yaml marks it)
  ft-workspace.yaml
  ft.local.yaml               optional: your reviewer name for every project
  bin/ft                      code, the River worker and keys stay shared
  projects/
    sales/
      ft.yaml                 settings and the reviewers list for this project
      configs/                quality.yaml, sandboxes.yaml, run configs
      data/                   curation.db (marked "sales"), sources, fixtures, tasks
      data/canonical/         dataset versions built here
      runs/  registry/
    order-management/
      ...
  templates/                  what `ft project new` copies
```

## Create a project

<!-- project-commands -->
```sh
bin/ft project new order-management --template order-management
bin/ft project new sales --template sales-extractor
bin/ft project list
bin/ft --project sales project show
```

Names are lower-case kebab-case. Templates:

| Template | What you get |
| --- | --- |
| `blank` | `ft.yaml`, an empty quality config, and run settings to start from: `example-fake` (the offline provider, no keys or cost) and `example-river`, with a general sanity set in `configs/eval/` for evaluation |
| `order-management` | the support demo: FAQ, refund policy, seeds, agent sessions, the curation sandbox and tasks |
| `sales-extractor` | Chinese quality settings for the sales capture extractor (packs and worlds come with the sales change) |

A template is copied once. After that, projects change independently; nothing is shared between them.

`ft project list` shows each project's records by state, dataset versions, runs and last activity:

```
order-management     needs_review 24 · draft 9 · needs_changes 0 · approved 6 · rejected 1 · datasets 1 · runs 1 · last activity 2026-12-07 14:02
sales                needs_review 0 · draft 0 · needs_changes 0 · approved 0 · rejected 0 · datasets 0 · runs 0 · last activity —
```

## Choose the project a command works on

Every command works on one project. In order:

1. `--project NAME`
2. `FT_PROJECT=NAME`
3. the project directory you are in (`cd projects/sales/data` works)
4. the only project, if there is just one

With several projects and none of these, the command stops and lists them:

```
error: several projects and none selected: this workspace has projects order-management, sales; choose one with --project NAME, FT_PROJECT=NAME, or run from inside projects/NAME
```

Inside a project every path is the same as before: `data/curation.db`, `configs/quality.yaml`, `data/canonical`, `runs`, `registry` all resolve inside `projects/NAME/`. Commands you know keep working, for example `bin/ft --project sales quality run`. File arguments resolve there too: `bin/ft --project sales source import data/x.jsonl` reads `projects/sales/data/x.jsonl`; use an absolute path for a file elsewhere.

## Reviewers

Each project's `ft.yaml` lists who may review it:

```yaml
reviewers: [felix, wang-li]
```

Only listed reviewers can approve, reject, edit or audit records, accept agent proposals, publish guidelines or approve rounds in that project, from the review app, the CLI or bulk commands. Anyone else can read it; the app shows it as read-only. With no list (or `reviewers: []`), anyone may review, as before.

Your own name goes in `ft.local.yaml` (in the workspace for every project, or in one project) or `FT_REVIEWER`.

The list prevents mistakes, not attacks: the app runs on localhost for a few trusted reviewers and has no login.

## Review app

`bin/ft review serve` at the workspace root serves every project. The home page lists the projects you review with their queue, flagged records, approvals this week and coverage gaps; each project lives under `/p/<name>/`, with its name and a switcher in the sidebar. If you review only one project, the app opens it directly. `bin/ft --project sales review serve` serves only `sales`. See [review.md](review.md).

## Data never crosses projects

- Each store is marked with its project. Opening a store marked for another project fails, naming both (for example a copied `curation.db`).
- Dataset manifests, run manifests and registry entries record their project. `data export`, `run submit`, `run status`, `eval run` and `registry` refuse another project's dataset or run. Outputs made before projects existed have no project and belong to the project they sit in.
- To move records on purpose, export and import them. Each imported record's provenance names its source project and record, and it starts as a draft to be reviewed in its new project:

```sh
bin/ft --project order-management data records export --state approved --out /tmp/move.jsonl
bin/ft --project acme-orders source import /tmp/move.jsonl --format ft-records
```

- `ft agent mcp` serves exactly one project and names it in its server info. See [agent.md](agent.md).

## Migrating the single-project layout

Before projects, the workspace root held one store and its settings. That layout still works as one unnamed project (a terminal shows a notice). To move it into a project:

1. Stop `ft review serve` and any `ft agent mcp` using the store. Migration refuses while the store is open.
2. Run:

```sh
bin/ft project migrate order-management
```

```
backed up ft.yaml, ft.local.yaml, configs, data, runs, registry to backups/pre-project-20261207T140210Z
moved into projects/order-management; store marked for project order-management; 1 dataset versions verified; lineage unchanged
restart the review app with `ft --project order-management review serve` (or `ft review serve` for all projects)
```

It copies everything to `backups/pre-project-<time>/`, moves `ft.yaml`, `ft.local.yaml`, `configs/`, `data/`, `runs/` and `registry/` into `projects/NAME/`, marks the store, checks every dataset version's hash and compares every registered run's lineage before and after. Record, dataset and run hashes don't change. To undo it, move the backup's files back to the root.

3. Restart the review app.
