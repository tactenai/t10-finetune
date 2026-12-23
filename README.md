# t10-finetune

Curate training data with experts and an AI agent, then fine-tune open-weight LLMs on hosted services, evaluate against the base model, and keep a full record of every run.

```
sources → import / generate / distill → dedup + filters + judge → review queue → expert review (+ agent proposals)
        → frozen dataset version → provider upload → train → evaluate (base vs tuned, sanity set) → gate → registry
```

## Tacten Tune: the same pipeline as a web app for teams

![Tacten Tune: a project goes from pasted conversations through review, a dataset version, training and evaluation, then round two](docs/media/tacten-tune-demo.gif)

On the t10 platform the pipeline runs as **Tacten Tune**, a module with its own pages, worker and database. A team works in projects; each project's overview shows the stages and the one next step, and says who can take it:

- **Data:** upload or paste example conversations, documents or agent sessions, preview how they'll be read, then import; or generate drafts from a brief or from seed records.
- **Check:** free quality checks run by themselves after every import (duplicates, length, leaked secrets, overlap with evaluation data); the judge model is optional and paid.
- **Review:** reviewers read, edit, approve or reject each record, with every edit kept as a revision. With several reviewers, the waiting records are shared out among them.
- **Dataset:** approved records are frozen into a versioned train, validation and test split.
- **Train:** fine-tune on a version with saved run settings (River for real runs; a free dry run offline). Paid jobs show an estimate that a person confirms before anything is spent.
- **Evaluate:** the module queues an evaluation of each finished run: the tuned model against the base model on held-out examples, with a promote or reject verdict, the reasons, and the worst answers first.
- **Again:** after a verdict, the overview says what to improve; new or edited records lead to a new version and another run, and *Runs compared* shows whether it helped.

The overview also shows what the project spent, and Workbench's bell tells each person what waits for them. Deployment isn't available yet. See [docs/t10-module.md](docs/t10-module.md).

The GIF is a dry run on a local stack: the training and judge models are offline stand-ins, so the scores in it are made up.

## The local review app: run a whole project from the browser

![ft review serve: an operator generates a sales world, confirms a paid job's estimate, reviews records, builds a dataset, fine-tunes, evaluates and opens the registry's lineage](docs/media/review-app-demo.gif)

`ft review serve` is more than a review queue. Reviewers read, edit and approve records; the project's **operators** (`operators:` in `ft.yaml`) also run it from the same pages:

- **Operate:** build, export and back up datasets, generate sales worlds, export gold files, add runs to the registry, and import uploaded files.
- **Jobs:** every long or paid CLI command has a form. Jobs show live progress, cost so far and their log, and can be cancelled. A paid job stops at its estimate until an operator confirms it. Jobs started from the CLI appear in the same list.
- **Runs, registry and checks:** each run's evaluation and gate verdict, the registry's lineage from a model back to the people who approved its data, sales worlds as of any day, dataset validation and gold checks.

The app only answers its own pages on this machine (loopback, a CSRF token per process, same-origin for jobs). [docs/web-operations.md](docs/web-operations.md) maps every CLI command to its page; [docs/review.md](docs/review.md) walks through the pages. The GIF is a dry run with offline stand-in models, so its scores are made up; `DEMO_GIF=$PWD/docs/media/review-app-demo.gif go test ./cmd/ft -run TestDemoGIF` records it again.

## Try the review app with demo data

```sh
make seed                                # ~40 demo records in every state, offline (RESET=1 to start over)
FT_REVIEWER=your-name bin/ft review serve --fake
```

In a workspace, `make seed` fills the `order-management` project (set `FT_PROJECT` for another).

## Quick start (offline: no keys, no cost)

Work happens inside a project: `projects/<name>/` with its own settings, store, review queue, reviewers, datasets and runs ([docs/projects.md](docs/projects.md)).

<!-- quick-start -->
```sh
go build -o bin/ft ./cmd/ft
export FT_REVIEWER=your-name
bin/ft project new order-management --template order-management
cd projects/order-management             # or pass --project order-management from anywhere
../../bin/ft source import data/examples/faq.csv --user-field question --assistant-field answer --category-field topic
../../bin/ft source generate seeds --seed-file data/examples/seeds.jsonl --category returns -n 30 --fake --yes
../../bin/ft quality run --fake --yes
../../bin/ft review serve                # approve/reject/edit at http://127.0.0.1:8377
../../bin/ft data build
../../bin/ft run submit configs/example-fake.yaml --yes
../../bin/ft run status <run-id> --watch --interval 1s
../../bin/ft eval run <run-id> --fake --yes
../../bin/ft registry lineage <run-id>
```

## Docs

| Step | Doc |
| --- | --- |
| Projects: workspaces, reviewers, migration | [docs/projects.md](docs/projects.md) |
| Curation store and record lifecycle | [docs/curation.md](docs/curation.md) |
| Sourcing: import, seed expansion, documents, distillation | [docs/sourcing.md](docs/sourcing.md) |
| Automatic quality pass | [docs/quality.md](docs/quality.md) |
| Expert review app | [docs/review.md](docs/review.md) |
| Editing agent and MCP for Claude Code | [docs/agent.md](docs/agent.md) |
| Sales extractor data: packs, synthetic worlds, label checks, gold sets | [docs/sales.md](docs/sales.md) |
| Dataset versions, validation, export | [docs/datasets.md](docs/datasets.md) |
| Provider adapters | [docs/providers.md](docs/providers.md) |
| Fine-tuning runs | [docs/runs.md](docs/runs.md) |
| The t10 module (Tacten Tune on the t10 platform) | [docs/t10-module.md](docs/t10-module.md) |
| Evaluation and the promotion gate | [docs/evaluation.md](docs/evaluation.md) |

Design and requirements are kept with [OpenSpec](https://github.com/Fission-AI/OpenSpec): what the system does in `openspec/specs/`, and changes in progress in `openspec/changes/` (archived ones under `openspec/changes/archive/`).

## Development

`make test` runs all tests, including an offline end-to-end pipeline test. The store's and the t10 module's tests also need Postgres: set `TEST_DATABASE_URL` (for example to a local `postgres:17` container), or run `make image-test`, which starts one. Without it they're skipped. `make lint` runs `go vet`.
