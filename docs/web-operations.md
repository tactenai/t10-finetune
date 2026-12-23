# Running a project from the review app

`ft review serve` serves more than the review queue. Operators can run a project from the app: build and export datasets, generate worlds and records, fine-tune, evaluate and register models. Every action calls the same operation as its CLI command (internal/ops), with the same checks, writing the same files to the project's folder. Long and paid work runs as **jobs**, in the background of the serve process, one at a time.

This page maps every CLI command to where it is in the app, or says why it stays in the terminal.

## Who can do what

- **Everyone** who can open the project sees the read-only pages: runs, registry, sales, checks and jobs.
- **Operators**, listed in the project's `ft.yaml` under `operators:`, also get **Operate** and the job forms.
- Every action is a POST from the app's own pages, checked by the local guard (loopback host, CSRF token, no cross-site origin).
- Starting or confirming a job, which can spend money, also needs the browser to mark the request same-origin (`Sec-Fetch-Site`).
- Forms never take a file-system path: what an action writes goes where its CLI command writes by default.

## Jobs

**Jobs** lists the project's jobs, newest first. It includes those the CLI ran: CLI commands that do long or paid work record themselves as jobs too (`ft job list`). Operators start a job from its form under **Start a job**. Empty fields take their defaults, which the form shows faintly. A job's page polls while it runs: progress, cost, the log's last lines, then its result with links to what it made. **Cancel** stops a queued job at once and a running one at its next item.

A job that can cost money works out an estimate first and waits:
- The confirmation shows the estimate, the spend limit and the token, valid for 15 minutes and for those inputs only.
- Change an input on the confirmation and the token is refused. The job is cancelled and a new one works out a new estimate.
- Tick **fake** for a dry run on the offline model, which costs nothing and needs no keys.
- `ft review serve --fake` makes every job a dry run.

A job whose model or provider isn't configured where the app runs says what is missing, by name (`FT_LLM_BASE_URL`, `judge.model in ft.yaml`, `RIVER_API_KEY`), and has no Start button. No page shows a key's value.

Stopping `ft review serve` asks the running job to stop at its next item and waits 10 s. The next start marks a job that was still running as interrupted. Jobs are not resumed: start them again.

## Uploads

**Operate → Import records** takes one file of up to 64 MB:
- It is kept as `data/uploads/<sha256>.<ext>` and imported as `ft source import` would import it.
- Each draft's provenance names the kept file, so its hash.
- A larger upload is refused before anything is written.

## Command map

"Job" means the command runs as a job from **Jobs → Start a job**, from the page shown in the same column. "Operate" is the operator page. "CLI only" says why the command stays in the terminal.

| Command | In the app | Notes |
|---|---|---|
| `ft agent bulk continue` | Batch page (`/batches/{id}`) | Accept or reject the batch's proposals there; running the rest of a batch is the `agent.bulk` job with its `batch_id`. |
| `ft agent bulk start` | Job: Agent bulk edit | |
| `ft agent mcp` | CLI only | Serves an external agent over stdio; there is no page to serve it from. |
| `ft agent propose` | Record page: Ask the agent | |
| `ft agent suggest-guideline` | CLI only | Asks the agent over the reviewers' corrections; its suggestions are then decided on the Guidelines page. |
| `ft agent suggestions accept` | Guidelines page | |
| `ft agent suggestions list` | Guidelines page | |
| `ft agent suggestions reject` | Guidelines page | |
| `ft agent variants` | Record page: Variants | |
| `ft data backup` | Operate: Back up the store | |
| `ft data build` | Operate: Build a dataset | |
| `ft data export` | Operate: Export a dataset | Writes to `data/exports/<version>`. |
| `ft data gold check` | Gold files (`/gold`): Check | |
| `ft data gold export` | Operate: Export gold files | |
| `ft data list` | Datasets | |
| `ft data prefs export` | CLI only | Writes preference pairs for training outside the project's own runs. |
| `ft data records export` | Operate: Export records | Downloads the file. |
| `ft data reindex` | CLI only | Repairs the index from files; for whoever maintains the project's folder. |
| `ft data restore` | CLI only | Writes a new store from a backup; the app runs on the store it opened. |
| `ft data validate` | Dataset page: Validate | |
| `ft eval feedback` | CLI only | Turns failing test cases into generation seeds; chosen case by case in a terminal. |
| `ft eval recompute` | Operate: Recompute an evaluation | A judge metric costs money: recompute those with the CLI. |
| `ft eval run` | Job: Evaluate a run | |
| `ft job cancel` | Job page: Cancel | |
| `ft job list` | Jobs | |
| `ft job show` | Job page | |
| `ft project list` | Projects (the hub's front page) | |
| `ft project migrate` | CLI only | Moves the project's files; the app serves them. |
| `ft project new` | CLI only | Creates a project folder; the app serves existing projects. |
| `ft project show` | Report and Datasets | |
| `ft quality cross-check` | Job: Cross-check scores | |
| `ft quality report` | Report | |
| `ft quality restore` | Record page: Restore | |
| `ft quality run` | Job: Score records | |
| `ft registry add` | Operate: Add or refresh a registry record | |
| `ft registry check` | CLI only | A pre-commit check of the repository's files. |
| `ft registry lineage` | Registry → a model | |
| `ft registry promoted` | Registry → Promoted | |
| `ft registry runs-for` | Dataset page: Runs trained on it | |
| `ft registry show` | Registry → a model | |
| `ft review accept-proposal` | Agent proposals | |
| `ft review approve` | Record page | |
| `ft review reject` | Record page | |
| `ft review reject-proposal` | Agent proposals | |
| `ft review serve` | CLI only | Starts the app. |
| `ft round approve` | Round page: Approve the rest | |
| `ft round list` | Rounds | |
| `ft round show` | Round page | |
| `ft round start` | Job: Self-training round | |
| `ft run cancel` | Job: Stop a run | |
| `ft run list` | Runs | |
| `ft run resubmit` | Job: Resubmit a run | |
| `ft run status` | Job: Refresh a run | The run page shows the state last polled. |
| `ft run submit` | Job: Fine-tune | |
| `ft sales intents` | Sales | |
| `ft sales pack check` | Sales | |
| `ft sales world` | Operate: Generate a world | The world's page shows it as of any time. |
| `ft source distill` | Job: Distill answers | |
| `ft source generate brief` | Job: Generate from a brief | |
| `ft source generate docs` | CLI only | Reads a folder of documents in the project; there is no job form for it yet. |
| `ft source generate extraction` | Job: Generate extraction records | |
| `ft source generate seeds` | Job: Generate from seed records | |
| `ft source import` | Operate: Import records | Takes an upload of up to 64 MB. |
| `ft source tools` | CLI only | Publishes a harness's tool definitions from its own files. |
| `ft tenant import` | CLI only | Copies the project into a running module, with an admin token. |

A test (`TestWebOperationsMap` in cmd/ft) compares this table with the CLI's commands. A command added without a row here fails it.
