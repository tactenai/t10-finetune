# Tacten Tune as a t10 module

This repo is also the `tune` module of the t10 platform: a t10-template project adds it as a module in a repo of its own. Reviewers sign in to a tenant and review in the t10 frame; t10 agents work on curation data through `tune_*` tools with a person's rights; operators start dataset builds, fine-tuning runs and evaluations as jobs a worker runs. The `ft` CLI keeps working on local projects as before.

## Add it to a project

In a project made from t10-template (v0.16.0 or later):

```sh
make new-module ID=tune SERVICE=t10-tune PORT=18120 REPO=https://github.com/xiant10/t10-finetune
# pin the image CI published (its log prints the line), in modules/tune/versions.env:
#   T10_TUNE=ghcr.io/xiant10/t10-tune:sha-<commit>@sha256:<digest>
make sync-module MODULE=tune          # copies the pack (module.env, catalog, ontology, secrets) from the image
```

Then give it its worker and its artifact volume, in `modules/tune/compose/base.yml`:

```yaml
services:
  t10-tune:
    volumes:
      - tune-artifacts:/var/lib/t10-tune
  t10-tune-worker:
    command: ["worker"]
    volumes:
      - tune-artifacts:/var/lib/t10-tune
volumes:
  tune-artifacts:
```

The service and the worker share the volume, so they run on one host (a ReadWriteOnce volume on Kubernetes). Then:

```sh
make secrets-init                     # TUNE_DB_PASSWORD, TUNE_SESSION_KEY and the rest of the standard ones
make up && make check && make smoke
```

`RIVER_API_KEY` (for River fine-tuning runs) and `TUNE_LLM_API_KEY` are optional secrets from the pack; paste them into `site/secrets/<env>.env` when you use them. A tenant administrator then gives people the role templates `viewer`, `reviewer`, `operator` or `admin` (Tacten Tune), and makes projects on the app's **Set up** page, or with **New project** on Projects. Whoever makes a project becomes its reviewer and operator, so they can start at once; they add others, or take themselves off, on the project's **Members**.

To work on the module's code from the project: `make clone` checks this repo out into `modules/tune/src/`, and `DEV=1 make up` builds it from there.

## Settings

| Setting | Where | Default |
| --- | --- | --- |
| `TUNE_PUBLIC_URL`, `TUNE_PORT` | `modules/tune/config/<layer>/settings.env` (made by `new-module`) | |
| `TUNE_ARTIFACT_ROOT` | the image | `/var/lib/t10-tune` |
| `TUNE_LLM_URL` | the image | `http://ai-gateway-llm:18080/v1`: the foundation's gateway, called with the module's service token. **Not usable yet**: checked in a running stack (December 2026), the gateway answers `401 invalid API key` for a module's service token, so use a direct endpoint (below) or fake jobs until the foundation lets a module's own token call it |
| `FT_LLM_BASE_URL` (+ secret `TUNE_LLM_API_KEY`) | `modules/tune/config/t10-tune-worker.env` | unset; set both to call a direct OpenAI-compatible endpoint: what paid jobs need today (see `TUNE_LLM_URL`). A project then names its model in its settings |
| `RIVER_API_KEY` | secret | unset; River runs refuse to start without it |
| `FT_RIVER_TRAIN_PRICE_PER_M` | `modules/tune/config/t10-tune-worker.env` | unset; USD per million training tokens, from your River console. Without it a River run's cost can't be estimated, and the module refuses to start it |

### A project's settings

Both are linked from a project's Jobs page. Everyone in the project can see them.

- **Run settings** (operators change them) are what a fine-tuning run uses: provider, base model, training, dataset, cost limit, evaluation, and what the tuned model must achieve. Start from a copy, or from new settings on the offline provider, which cost nothing. They are saved only when valid, with every problem shown beside its field. They are YAML files on the volume, `configs/runs/<name>.yaml` and the template's `configs/*.yaml`; the form keeps comments and fields it doesn't show, such as `provider_options` and a judge's `rubric`. The general-ability questions may be an uploaded JSONL file. A run keeps the settings and dataset version it was started with, so editing settings or building a dataset before it is confirmed changes nothing.
- **Model settings** (tenant administrators change them) are the models that write drafts, judge, and propose edits, with their prices, token limits, temperature and spend limit per job. **Set the prices**: estimates and spend limits are worked out from them, so at 0, as the templates have them, a limit never stops a job. Where models are served and their keys are the deployment's settings, above, and the page doesn't show them.

Run settings also say whether their provider can be used: the worker records at its start which settings each provider lacks, by name only, in `.providers.json` at the volume's root. Quality settings (`configs/quality.yaml`), sandboxes and sales packs are still edited as files.

## The gates

| Gate | Where | Command |
| --- | --- | --- |
| 1. Unit | this repo (and its CI) | `make image-test`: the image's test stage beside Postgres 17, so the store's tests run on SQLite and Postgres |
| 2. Alone | a project | `make contract MODULE=tune`: the pack, the service with stand-in tokens, and the ontology conformance suite |
| 3. Integrated | a project | `make up && make smoke` |
| 4. Server | a project | `make release`-style pin of the published image, `make check ENV=<env>`, `make deploy`, `make smoke ENV=<env>` |

## A project's overview

A project's name on **Projects** opens its overview, `/t/<tenant>/p/<project>`, and every project page links back to it as **Overview**. It shows the stages from data to a judged model:

- **Data:** its records, and uploads not yet imported
- **Check:** drafts, and when the checks last ran
- **Review:** records waiting, and records approved
- **Dataset:** the latest version and its split counts
- **Train:** the latest run and its status
- **Evaluate:** the latest verdict
- **Deploy:** shown as not available yet

Above them is the one next step. It's the earliest thing the project needs, such as importing an upload, reviewing waiting records, building a dataset, fine-tuning on it, or evaluating the run. A job waiting for you to confirm its estimate comes first. People who can take the step get its button; others are told who can. Below the stages, **Happening now** lists queued, running and waiting jobs, so nothing is started twice. Empty **Datasets**, **Runs**, **Evaluations** and **Models** pages show the same step for each project you operate.

### Spending

The overview's *Spending* card shows what model calls cost (generation, checks with the judge, evaluation) in the last 30 days and in all, by job and by who started it, with the project's per-job limit. Training is shown apart: what each run on a real provider estimated when it was submitted, which the provider bills. Dry runs cost nothing and are only counted. Jobs record their model costs as they make them; a paid job still asks to confirm its estimate first.

### Sharing out review

When a project has more than one reviewer, the records waiting for review are shared out among them, so two reviewers don't open the same records. Each record goes to the same reviewer every time, decided from its ID (rendezvous hashing over the reviewer list), and when a reviewer is added or removed only that reviewer's records move. Nothing is stored. The review queue and *Start reviewing* show a reviewer their own share; *Show everyone's* shows all of them. When their share is done, the queue says how many wait in the others' shares. The overview's review step and the bell give each reviewer's share. Other states (drafts, approved, needs changes) aren't shared out.

### Categories

Wherever a category is typed (generating drafts from a brief, seeds or documents, importing an upload), the categories the project's records already use are offered as suggestions, so the weakest-category advice after a verdict isn't split by a typo.

### After a verdict: improve and train again

Once a run is evaluated, the next step loops back to the data:

- **Rejected:** the step names the categories where the tuned model did worst against the base model, at most 3, each with its mean change and its number of test answers. It works this out from the answers the evaluation saved, scored as on *Read the answers*: tuned minus base on the gate's measure. Answers whose record has no category, or no longer exists, count as *no category*.
  - Operators get *Generate more in <category>*, the brief form with that category filled in.
  - Reviewers get that category's approved records on Review.
  - Everyone gets *Read the worst answers*.
  - Under 30 test answers, the step says the differences may be chance.
  - When the saved answers can't be read, the step gives the gate's reasons instead.
- **Passed:** the step says so, and that deploying isn't available yet. It offers adding data to improve further.
- **New approved records:** while queued checks are going through new drafts, the step says so. Once the approved records differ from what the newest version holds, the step says how (newly approved, edited, no longer approved) and offers *Build a new version*. Edits and removals are found exactly, by each record's revision; new records are counted beyond those the version left out on purpose (duplicates, overlaps with evaluation data).
- **A failed or cancelled run:** when the newest run failed or was cancelled after the newest that succeeded, the step says so first and opens the run, with *Fine-tune again* beside it. When the weakest category is *no category*, the buttons are *Generate more records* and the approved records without a category filter.
- **A newer dataset version:** once a version newer than the one the latest run trained on exists, the step offers *Fine-tune on it*. The form opens with that version and the latest run's settings chosen, when known. This comes before the verdict, since rebuilding is acting on it. Rebuilding the same records with the same seed gives the same version, and doesn't count.
- **Too little data:** with approved records but no version yet, when the build form's default shares would give fewer than 5 test examples (below 50 approved records at 80/10/10), the main button is *Add data* (Uploads: brief, paste, import). *Build anyway* sits beside it.

### Runs compared

**Runs compared** (`/t/<tenant>/p/<project>/compare`) lists a project's newest 50 runs side by side. Each row shows:
- when the run started, and its dataset version with train/validation/test counts
- its base model and settings name: the one it was submitted with, or the settings file's own `name` for runs submitted outside the module
- its status and verdict
- for evaluated runs, each test measure's tuned-minus-base change, and the sanity set's changes

A run that did better than the previous evaluated run on the gate's measure is marked *better* (or *worse*) in the column *Trend*. Each run is measured on its own version's test split, so this compares runs only roughly; the sanity set is the same for every run. The project tabs, the overview's Evaluate stage, each evaluation page and the verdict steps link to it.

### What the deployment can do

Paid steps need keys that only the worker has, so the worker records what it can do, at the root of the artifact volume, and the service reads it. Neither file ever holds a key or an address.

- **Training providers** (`.providers.json`): the names of each provider's missing settings, written when the worker starts.
- **Model access** (`.models.json`): the worker asks the endpoint jobs use for its model list (`GET …/models`), which costs nothing, when it starts and every 10 minutes. Real model calls update the record too. It records the mode (`direct` or `gateway`), the time, and one state:

| State | Meaning | What to do |
| --- | --- | --- |
| `available` | the endpoint answered (an endpoint without a model list counts too) | nothing |
| `refused` | 401 or 403 | in gateway mode this is the upstream gap below; set a direct endpoint: `FT_LLM_BASE_URL` in `t10-tune-worker.env` and the secret `TUNE_LLM_API_KEY`, which reaches the worker as `FT_LLM_API_KEY`. In direct mode, check the key |
| `unreachable` | no answer within 5 seconds | check the address and the network |
| `not_configured` | no endpoint: no `TUNE_LLM_URL`, or a direct endpoint missing its address or key | set them |

A record older than an hour reads as unknown.

An endpoint that refuses to list models but serves them would read as `refused` and block every model job. For one, set `FT_LLM_PROBE=off` in `t10-tune-worker.env`: the worker then stops probing and drops a refusal the probe recorded, and only real calls update the record.

When model access isn't available, jobs that would call a real model are refused before they start, on the `fake` field, and their forms say so in advance:
- quality with the judge
- every generation
- evaluation

The dry run, and quality without the judge, still work. When it's unknown (no worker has checked yet), they start as before. A finished run that wasn't a dry run isn't evaluated automatically then: its log says why, and the overview says the run needs model access, offering the evaluation once access works.

The overview's **What this deployment can do** card shows model access and each training provider, available or not, naming missing settings and when model access was last checked. The Train stage names providers of the project's run settings that aren't ready. The Fine-tune form says when the chosen settings' provider can't be used. Starting a run on it is refused, as before.

## Jobs

Operators start jobs from a project's **Jobs** page, which has a form for each kind with choices from the project (its uploads, approved records, run settings, dataset versions and runs) and says when a form can't be used yet, such as evaluation without a finished run. A dataset version's row on **Datasets** has *Fine-tune on it*, which opens the fine-tuning form with that version chosen. Jobs can also be started with `POST /v1/projects/<project>/jobs` or the ontology's `dataset.build`, `run.submit`, `run.cancel` and `evaluation.run` actions. The kinds are `source.import`, `dataset.build`, `quality.run`, `source.generate.seeds`, `source.generate.docs`, `source.generate.brief`, `source.distill`, `run.submit`, `run.refresh`, `run.cancel` and `evaluation.run`. Each runs the same operation as the CLI command of that name (`internal/ops`), in the project's folder on the volume.

A paid job runs twice. Its first pass stops at its first cost and shows the estimate and the spend limit; an operator confirms it (a token bound to the job, its inputs and that estimate, good for 15 minutes and once), and the job runs, refusing if the estimate has grown. Free jobs, such as a dataset build, just run. Jobs can be cancelled; a job whose worker stops is marked interrupted and never run again unless someone starts it again. Between jobs the worker polls unfinished fine-tuning runs, so a run submitted before a restart keeps its provider job.

### Building a dataset version

The **Build a dataset version** form shows the number of approved records and about how many examples each split will get at the shares in the form. A tuned model is judged on its test split. When fewer than 5 test examples are likely, the form warns and says how many approved records would give 5 at those shares: 50 at the default 80/10/10. You can still build. On **Datasets**, a version with no test examples is marked as unable to be evaluated. You can still fine-tune on it.

### Jobs the module queues by itself

When some jobs end, the module queues the next one, so a project moves on without someone starting each step:

| When | It queues | Cost |
|---|---|---|
| An import (`source.import`) or a generation (`source.generate.seeds`, `source.generate.docs`, `source.generate.brief`) succeeds and adds records | `quality.run` with `no_judge: true`: the rule checks and near-duplicate detection, no judge model | Free. Drafts that pass go to review. |
| A run moves to succeeded, either in a `run.refresh` job or in the worker's background polling | `evaluation.run` for that run, with `fake: true` if the run was submitted with it | Waits for its estimate to be confirmed, like any evaluation. The person who submitted the run is notified. |

A follow-up is an ordinary job. It's started on behalf of whoever started the job that led to it, and it takes the same input checks and locks as one started by hand. **Jobs** says what it was queued after, and the two jobs' pages link to each other. When background polling, not a job, saw the run finish, an evaluation is queued after the run's `run.submit` job. The earlier job's log says what was queued, or why nothing was. To stop one, cancel it on its page.

The module skips a follow-up when:
- **Checks:** the job added nothing, or a quality job is already queued or running. That job checks every draft, new ones included.
- **Evaluation:** the run has an evaluation, or one was ever queued for it, including one somebody cancelled. It's also skipped when the run's dataset version has no test examples. The run page then says so instead of offering **Evaluate**; approve more records, build a new version and fine-tune on that.

Running the judge on drafts is never automatic, because it costs money. Start `quality.run` without `no_judge` when you want it.

### What a job takes

A job runs with the worker's rights, beside every tenant's files and the deployment's keys, so its inputs can only name things in its own project. Any other field is refused with `400 invalid_params`, and a name the project doesn't have with `404 not_found`; no job is made. When the problem is with one input, the error's `field` names it. The worker checks again before it runs one.

| Kind | Inputs |
| --- | --- |
| `source.generate.seeds` | `seed_ids` (records in the project), `n`, `seeds_per_call`, `category`, `instructions` |
| `source.import` | `upload` (an uploaded file's ID), `format`, `system_field`, `user_field`, `assistant_field`, `category_field`, `category`; for agent sessions `tools_upload`, `harness`, `harness_version`; `again` to import a file a second time |
| `source.generate.docs` | `uploads` (IDs of Markdown or text files), `per_passage`, `max_passages`, `chunk_chars`, `category`, `instructions` |
| `source.generate.brief` | `brief` (the description, up to 4,000 characters), `topics` (up to 50, each up to 200 characters), `examples` (`User:`/`Assistant:` conversations, up to 8,000 characters), `n` (1 to 500), `category`, `instructions` |
| `source.distill` | `limit` |
| `quality.run` | `no_judge`, `rescore` |
| `dataset.build` | `seed`, `train`, `val`, `test` |
| `run.submit` | `settings` (a run config in the project's `configs/` or `configs/runs/`, by file name without `.yaml`) or `from` (a run to run again); `dataset` (a full version or "latest"; by default the one the config names) |
| `run.refresh`, `run.cancel`, `evaluation.run` | `run_id` |

A run's job also shows `fixed`, the settings and dataset version it keeps; only the service can set it. Every kind also takes `fake` (the offline model: no keys, no cost) and `spend_limit`, which may lower the project's limit but not raise it.

These stay CLI-only, where they run with your own rights on your own machine: file paths (`--seed-file`, `--config`, `--root`), and `ft eval run`'s `--endpoint`, `--tuned-model` and `--key-env`, which would let an operator send any of the worker's keys to any address. An evaluation in the module uses the endpoint its provider gave.

### Starting without data

A new project needs no file. On its Jobs page, *Generate drafts from a brief* asks for:

- a description of the assistant: what it's for, who asks it, how it answers and what it must not do;
- topics to cover, one per line, which the drafts are spread across in turn;
- two or three example conversations, if you have them, as `User:` and `Assistant:` turns with a line of `---` between conversations.

The generation model then writes the number of drafts asked for, up to 500. Each draft's provenance names the topic it was written for. The examples only show the model the tone and format you want and don't become records. Like the other generators, it shows its estimate and waits for you to confirm; tick *Dry run with the offline model* to try it without a model or cost. The drafts go through *Check quality* and review like any others. Approve the good ones, and they can be seeds for *Generate drafts from seed records*.

A project made from a template that carries demo conversations offers **Load demo data** on its Uploads and Jobs pages. order-management has 30, in `data/examples/demo/support.jsonl`; blank and sales-extractor have none. Loading stores them as the upload `demo-support.jsonl` and imports them as drafts, so each record's provenance reads `demo-support.jsonl:<line>` and reviewers can tell demo data from the project's own. Nothing is approved on the way in. Once loaded, the card says when, and loading again needs a tick, as for any upload imported twice. Deleting the upload leaves its records, as for any file; to be rid of them, reject them in review. A template offers demo data by putting JSONL files in its `data/examples/demo/` folder.

### Uploading and importing data

An operator opens **Projects → Import data** (or **Uploads and imports** on a project's Jobs page):

1. **Upload** a file of up to 64 MB, as UTF-8 text: example conversations (CSV, JSONL or a plain-text transcript), agent sessions, or documents. Nothing is added yet. A file the project already has isn't kept twice.
2. **Preview** the first 20 rows as they will be read. For CSV and JSONL, choose the columns with the user's turn and the reply; a row with an empty reply is marked as skipped. Without a reply column, questions are added on their own for `source.distill` to answer.
3. **Import**. It runs as a job that adds each usable row as a draft naming the file and line, and lists the first 1,000 lines it skipped with the reason. Importing the same file again needs a tick, because it adds the records again.

Text you have only in an email or on a web page can be pasted instead, under **Or paste text** on Uploads, up to 1 MiB. Say what it is: *Conversations* (`User:` and `Assistant:` turns with a line of `---` between conversations, read as a transcript), *CSV* with a header row, *JSONL* with one conversation per line, or a *Document* to generate questions from. It is kept as an upload named after the name you give, or `pasted-<date>-<time>`, with the extension of what it is, and goes on to the same preview and import.

Agent sessions also need the tool definitions they were made with: upload that JSON file too, and choose it. From a Markdown or text file you can instead generate questions and answers; that is a paid job, so it shows its cost first.

Over the API: `POST /v1/projects/<project>/uploads` (a form with a `file` part, or JSON `{"name", "kind", "text"}` for pasted text, with `kind` one of `conversations`, `csv`, `jsonl` and `document`) answers the upload's `id` for the job's inputs, `GET` lists them, and `DELETE /v1/projects/<project>/uploads/<id>` removes one. Files are kept in `data/sources/` in the project's folder on the volume until someone deletes them; records imported from them stay.

## Results

**Evaluations** and **Models** sit in the *Records* group, so everyone who can open a project sees what its runs produced: reviewers did the work being judged. Each lists items across the projects you can open, newest first. **Runs** stays an operators' section, but a run's page opens for any member from a link.

![A project's Jobs page: a form for each kind of job, with the reason a form can't be used yet beside it](images/module-jobs.png)

Each job kind has its own form on the **Jobs** page, with choices from the project: its uploads, approved records, run settings, dataset versions and runs. A form that can't be used yet says why, such as *Evaluate a run* with no finished run. A form with a problem is shown again with the problem beside its field, keeping what was entered. *Fine-tune on it* on a dataset version's row opens the fine-tuning form with that version chosen.

![The fine-tuning form: run settings, dataset version, or an earlier run to run again](images/module-fine-tune.png)

**A run's page** (`/t/<tenant>/p/<project>/runs/<run>`) shows its status, provider, base model, dataset version, estimated cost and the full settings it used. When the provider failed it, the provider's message comes first, so nobody needs the log. Operators get *Evaluate* once the run has succeeded and *Cancel* while it's unfinished.

![A failed run: the provider's message first, then what it ran with](images/module-run-failed.png)

**An evaluation's page** (`…/evaluations/<run>`) leads with the gate's verdict and every reason behind it. Below that are the base and tuned scores, their difference and the number of examples for each measure, on the test set and on the sanity set. Agent evaluations show task success, invalid and disallowed tool calls, steps and cost. Extraction evaluations show F1, precision, recall and accuracy, then each pack's F1, with packs held out of training marked. Under 30 test examples (tasks, or gold items), the page says how many and that small differences may be chance.

![A rejected chat evaluation: the reason, the small-sample note, then the test and sanity scores](images/module-evaluation.png)

For a chat evaluation, *Read the answers* lists the saved question, expected answer, and base and tuned answers side by side, 20 to a page. They are ordered by how much worse the tuned model did on the gate's measure, so regressions come first. Answers without that measure, such as the sanity set's, are ordered by the mean of their own scores.

![The answers behind an evaluation, the worst regression first](images/module-examples.png)

**A model's page** (`…/models/<run>`) shows its name, its ID at the provider, its base model, and the gate's verdict, or *Not evaluated* when nobody has evaluated it. It also shows where the model came from: the run, the dataset version, the number of training records and who approved them.

![A model: its verdict, where it came from and who approved its training records](images/module-model.png)

Each detail page first looks up its ID in that project's index, so an ID from another project or tenant, or one with `..` in it, is answered as not found, and nothing outside the project is ever opened. If the files behind a listed item are gone, the page shows what the index knows (the verdict and its reasons, a run's status) and says the details are unavailable.

Workbench's bell tells a team of the work that waits for it, from the last 7 days:

| Who | What | Leads to |
| --- | --- | --- |
| The project's reviewers | records waiting for review (`review.waiting`), told again when the waiting records change | the review queue |
| The project's reviewers | a batch of proposed edits (`batch.waiting`) | the batch |
| Whoever started a job | its estimate waiting for them, or expired (`job.awaiting_confirmation`) | the job |
| Whoever started a job | the job finishing, failing or being interrupted (`job.<state>`) | what it produced: the run's page for `run.submit`, `run.refresh` and `run.cancel`, otherwise its job page |
| The project's reviewers and operators | a run that failed or was cancelled at its provider (`run.failed`, `run.cancelled`) | the run |
| The project's reviewers and operators | a run's verdict (`evaluation.promote`, `evaluation.reject`) | the evaluation |

An evaluation job that succeeded isn't told by itself: its verdict is, to the whole team. Titles name jobs by their English titles, as the bell shows one language. An estimate waiting for one operator can be confirmed by any operator of the project, and the overview says so.

To redraw these screenshots from a fake run (with Chrome installed and a Postgres for `TEST_DATABASE_URL`):

```sh
SCREENSHOTS=$PWD/docs/images go test ./internal/tunemodule -run TestScreenshots -count=1
```

## Upstream: what the foundation would need

- **Model calls from a module's own work.** `ai-gateway-llm` accepts agents' delegated tokens and its own API key, not a module's service token (`401 invalid API key`), so a module's background jobs can't call models through it and keep their calls in its audit. The module falls back to a direct endpoint. Wanted: a service token with audience `ai-gateway-llm` for module accounts (a `GRANT_AUDIENCES`-like key for the service itself), or a gateway key per module.
- **`make reload` for a module in its own repo** fails in t10-template v0.16.0's `platform/scripts/reload.sh` (`$2: unbound variable`); `make up` rebuilds instead.

## What stays CLI-only

`ft project migrate`, `ft data restore`, `ft registry check`, `ft agent mcp` (stdio tools for a local workspace), `ft review serve` (the local app), and the commands that only read or write local files (`ft data export`, `ft data backup`). To move a local project into a tenant: make an empty project on the **Set up** page, then, with a tenant administrator's token in `FT_TUNE_TOKEN`:

```sh
ft --project sales tenant import --url https://tune.example.com --into sales
```

It copies the store (records with every revision, review history, proposals, guidelines, rounds) and the dataset versions, and lists the authors who aren't members of the tenant: their names stay, marked imported.

## The image

`make image` builds `t10-tune:dev`; `make image-test` runs its test stage beside a throwaway Postgres 17, as a t10 project's `make test` does for a module built in the project. A module in its own repo runs that gate here and in this repo's CI; the project runs the others (`make contract`, `make up`, `make smoke`).

| Stage | Base | Holds |
| --- | --- | --- |
| `build` | `golang:1.27.4-alpine` | `t10-tune`, built from `./cmd/t10-tune` |
| `test` | the build stage, plus `python3` | gofmt, vet, and every package's tests; River's adapter tests run against its mocked client |
| runtime | `python:3.12-slim` | `t10-tune`, the pack at `/module`, and river-client 0.24.0 in `/opt/river` (`RIVER_CLIENT_VERSION` build argument) |

The runtime image is about 700 MB (698 MB on linux/arm64, December 2026), most of it river-client's dependencies (335 MB). It is Debian, not Alpine: river-client publishes wheels for glibc only, and on musl it builds from source with Rust.

## Agent tools

t10 agents reach Tacten Tune through `ai-gateway-tools`, always for a signed-in person and with that person's rights. The tools are the ontology's generated `tune_*` tools, plus `tune_projects`. Records, edits, guidelines, datasets, runs, evaluations and models are object types; references look like `tune:record:<project>.<record id>`.

| Tool | Grant action | Does |
| --- | --- | --- |
| `tune_projects` | `tune:read` | The projects the person can open, and whether they review or operate each |
| `tune_describe` | `tune:read` | The object types, their properties and links, and the actions an agent may take or propose |
| `tune_search`, `tune_get`, `tune_links` | `tune:read` | Search a type (with `filter`, free text `q`, sort and paging), read one object with its links and the actions open on it, page a link |
| `tune_act` | `tune:act` | Apply an `undoable` action now: a new draft record, a guideline suggestion |
| `tune_propose` | `tune:propose` | Draft a `propose` action for the person to confirm: an edit to a record |
| `tune_activity`, `tune_withdraw` | `tune:read`, `tune:propose` | The person's open drafts and what agents did for them; undo an applied action or drop a draft |

What an agent may do, by tier:

| Action | Tier | Notes |
| --- | --- | --- |
| `record.create_draft` (on a project) | undoable | The draft goes through the automatic checks and review like any draft. Undoing it removes it while nobody has worked on it; after an edit, review or proposal it answers `undo_conflict` |
| `guideline.suggest` (on a project) | undoable | Takes effect only if a reviewer accepts it; undoing withdraws it while pending |
| `record.propose_edit` (on a record) | propose | The person confirms the draft; it then becomes a pending edit that a project reviewer accepts or rejects. The record doesn't change until then |
| `record.approve`, `record.request_changes`, `record.reject`, `record.edit`, `edit.accept`, `edit.reject`, `guideline.publish` | never | Reviewers only, and only in projects they're listed as reviewers of |
| `dataset.build`, `run.submit`, `run.cancel`, `evaluation.run` | never, restricted | Operators only; they spend money or provider time |

A record's answer for an agent holds its messages as JSON, its open quality flags, its judge score, how many edits are pending, and the project's current review guidelines.

### From the CLI's stdio tools

`ft agent mcp` keeps serving the stdio tools for a local workspace. In the module they map to:

| stdio tool | In the module |
| --- | --- |
| `list_records` | `tune_search` with `type: record` and a filter on `state`, `category`, `origin` or `project` |
| `get_record` | `tune_get` on `tune:record:<project>.<id>` |
| `propose_edit` | `tune_propose` with `record.propose_edit` (the new final answer and why). It replaces the final answer only; an edit to tool calls stays in the review app |
| `create_draft` | `tune_act` with `record.create_draft` on `tune:project:<project>` |
| `suggest_guideline` | `tune_act` with `guideline.suggest` on `tune:project:<project>` |
| `list_proposals` | `tune_search` with `type: edit` |
| `agent_propose`, `agent_bulk` | Not offered: they call a model and spend money. Bulk agent edits start from the review app |

### Try it alone

`make alone MODULE=tune` in a t10 project runs the module with its own Postgres and example projects `sales` (the standalone person reviews and operates it) and `support` (someone else reviews it). With `U` its address:

```sh
curl -s -H 'Authorization: Bearer person' $U/v1/access
curl -s -H 'Authorization: Bearer agent' -H 'Content-Type: application/json' $U/mcp \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tune_search","arguments":{"type":"record","filter":{"property":"state","op":"eq","value":"needs_review"}}}}'
curl -s -H 'Authorization: Bearer agent' -H 'Content-Type: application/json' $U/mcp \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tune_act","arguments":{"action":"record.create_draft","object":"tune:project:sales","revision":1,"request_id":"try-it-001","params":{"user":"下周的会议改到周四了吗？","assistant":"{\"meetings\":[{\"when\":\"周四\"}]}","category":"capture"}}}}'
```
