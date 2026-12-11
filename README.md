# t10-finetune

Curate training data with experts and an AI agent, then fine-tune open-weight LLMs on hosted services, evaluate against the base model, and keep a full record of every run.

```
sources → import / generate / distill → dedup + filters + judge → review queue → expert review (+ agent proposals)
        → frozen dataset version → provider upload → train → evaluate (base vs tuned, sanity set) → gate → registry
```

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

Design and requirements: `openspec/changes/foundation-finetune-pipeline/`.

## Development

`make test` runs all tests, including an offline end-to-end pipeline test. `make lint` runs `go vet`.
