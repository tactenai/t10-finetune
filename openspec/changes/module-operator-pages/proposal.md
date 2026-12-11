# Proposal

## Why

An operator in the t10 app can't get from source data to a judged model without the `ft` CLI or shell access to the server. The only import replaces a whole empty project, run settings are YAML files on the volume, every job starts from a raw JSON box, and evaluation results and models have no page. That JSON box is also unsafe: in tests, an operator read another tenant's file through a document path, and made the worker send one of its secret keys to an address of their choice.

## What Changes

- **Job inputs are checked first (security).** A job started in the module takes only the fields its kind allows. File paths, endpoints and environment variable names are refused, from the page and from the API. **BREAKING** for API callers that send `paths`, `root`, `endpoint`, `tuned_model` or `key_env`.
- **File upload.** Operators upload example conversations (JSONL, CSV, transcript), agent sessions or documents into a project. They see the first rows as the app understood them before anything is imported, and the import runs as a job that reports each row it couldn't use.
- **Run settings form.** Operators create, copy and edit a project's run settings (model, training, dataset, spend cap, evaluation, promotion gate) in the app, with every problem shown beside its field.
- **Model settings form.** Administrators set a project's models, prices and spend limits on its settings page.
- **A form per job.** Each kind of job gets its own form with choices from the project (its uploads, run settings, dataset versions and runs) in place of the JSON box. Datasets and runs get buttons for what can be done next.
- **A run trains what was confirmed.** Starting a run fixes its settings and dataset version at that moment, so a later edit or a newer dataset can't change what the operator confirmed.
- **Results pages.** New Evaluations and Models sections, and a page per run and per evaluation: base against tuned on each measure, the gate's verdict and its reasons, cost, and the dataset and settings behind it.

Out of scope: promoting a model to the gateway or hosting it, importing from other t10 modules, editing quality settings or packs, keeping River training alive across a redeploy, translating the review pages, and any new agent tool.

## Capabilities

### New Capabilities
- `module-imports`: uploading files into a project in the t10 app, previewing them and importing them as records or source documents.
- `module-run-settings`: viewing and editing a project's run settings and model settings in the app, and what a started run is bound to.
- `module-job-forms`: how people start jobs in the module: forms per kind, and which inputs the module accepts.
- `module-results`: the Evaluations and Models sections and the run and evaluation pages.

### Modified Capabilities
None. `openspec/specs/` is empty: `module-jobs` and `module-web-app` are still in the unarchived `t10-module` change. This change adds to them without changing their requirements; the Runs and Jobs sections stay as they are.

## Impact

- **Code:** `internal/tunemodule` (pages, forms, routes, input checks, a `source.import` job kind), `internal/ops` (a run from fixed settings, documents by upload), `internal/sourcing` (a preview that writes nothing), `internal/artifacts` (an uploads folder).
- **API:** `POST /v1/projects/{project}/jobs` refuses unknown and unsafe inputs with `400 invalid_params`. New routes for uploads and run settings. The ontology's object types and actions don't change.
- **Storage:** uploads and run settings live on the existing artifact volume. No database migration.
- **CLI:** unchanged. `ft` keeps taking paths, endpoints and `--key-env`, since it runs with the user's own rights.
- **Other changes:** `web-operations` (0 of 23 tasks done) plans similar pages for the local review app. It was written before the module existed, and the module already has its own jobs and operators. This change covers the module only; `web-operations` should be trimmed or dropped before anyone starts it.
