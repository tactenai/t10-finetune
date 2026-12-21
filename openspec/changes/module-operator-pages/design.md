# Design

## Context

See proposal.md for why. What shapes the approach:

- **Inputs go straight to the operations.** `startJob` checks only that the inputs are a JSON object. The worker's `decode` then fills the CLI's input types in `internal/ops`, which take `paths`, `root`, `seed_file`, `config`, `from`, `endpoint` and `key_env`. They're safe in the CLI, where the user is on their own machine. In the module they act with the worker's rights: `GenerateDocs` opens any path, and `evalModels` sends the value of any environment variable to any URL. Both were reproduced in a test (December 2026).
- **Two processes, one volume.** The service and the worker share the artifact volume. The worker changes into the project's folder to run a job; the service never does, and must use absolute paths from `artifacts.Volume`.
- **Files are the truth for artifacts.** `catalog` writes an index entry with a short summary after the files. Full results are in `runs/<id>/eval/` and `registry/`.
- **Run configs** are YAML files under `configs/`, parsed strictly by `runs.ParseConfig`, which already reports every problem with its field name.
- **Pages** are server-rendered Go templates in the t10 frame, with each label given in English and Chinese. There is no client-side framework.

## Goals / Non-Goals

**Goals:**
- One place decides what a job may be given, whichever way it was started.
- The CLI and its tests don't change.
- No new database tables.

**Non-Goals:**
- A history of run settings. Each run's manifest already keeps the full settings it used.
- Resumable uploads, or storage other than the volume.
- Charts. Tables answer the questions these pages are for.

## Decisions

### 1. The module has its own input types, checked twice

Each job kind in `tunemodule` gets an input type of its own, a strict decoder (unknown fields are errors), a check against the project, and a function that turns it into the `ops` input. `startJob` runs decode and check before creating the job; the worker decodes again before running it, which covers jobs queued earlier.

| Kind | Inputs in the module |
| --- | --- |
| `source.import` (new) | `upload`, `format`, column choices, `category`, `tools_upload`, `harness`, `harness_version`, `again` |
| `source.generate.seeds` | `seed_ids`, `n`, `seeds_per_call`, `category`, `instructions` |
| `source.generate.docs` | `uploads`, `per_passage`, `max_passages`, `chunk_chars`, `category`, `instructions` |
| `source.distill` | `limit` |
| `quality.run` | `no_judge`, `rescore` |
| `dataset.build` | `seed`, `train`, `val`, `test` |
| `run.submit` | `settings` or `from` (a run ID), `dataset` |
| `run.refresh`, `run.cancel`, `evaluation.run` | `run_id` |
| all | `fake`, `spend_limit` |

`spend_limit` may lower the project's limit but not raise it, since administrators own that limit.

*Alternative: a list of refused fields over the `ops` types.* Rejected: the next path field added for the CLI would be open in the module by default.

*Alternative: clean the paths (stay under the project folder).* Rejected as the only defence, because `configs/` and other tenants' folders sit on the same volume and symlinks complicate it. It is still done as a second check wherever a name becomes a path, through one helper that uses `os.Root` on the project's folder.

### 2. A run's settings and dataset are fixed when the job is created

For `run.submit`, the service reads the named settings, resolves `latest` to a version, and stores the settings' YAML and the version in the job's inputs as `fixed`, which is refused from anyone else. `ops.SubmitInput` gains a field for the config's text beside `Config`. The existing estimate token already covers the inputs, so confirming now means confirming that content; a person confirming may send back the inputs they gave, without `fixed`. The `run.submit` action keeps its `config` parameter (a path such as `configs/example-fake.yaml`): it is matched to a settings name by its file name, so the ontology contract doesn't change.

*Alternative: hash the settings and refuse the confirmation if they changed.* Rejected: it makes the operator start again for an edit that wasn't meant for this run.

### 3. Run settings stay as YAML files

The form edits the file's YAML node tree and writes it back through a temporary file and a rename, so comments and fields the form doesn't show survive. The form carries the file's SHA-256, and a save with a different one is refused. Names match `[a-z0-9]+(-[a-z0-9]+)*`. New settings go to `configs/runs/<name>.yaml`; the list also reads template settings in `configs/*.yaml` that parse as run configs (so `quality.yaml` and `sandboxes.yaml` are left out).

Templates' river settings say `provider: river`; the form offers the providers the binary has. File fields inside the evaluation settings (`sanity_set`, `tasks`, `sandboxes`) are chosen from the project's files. `runs.ParseConfigIn` checks that every file named stays in the project before the validator opens any. Uploaded files may be used only for the sanity set, since task sets and sandboxes also say what to run. A file the settings already named may be missing (gold sets are exported later); a newly chosen one must exist. An upload in use can't be deleted.

*Alternative: a Postgres table.* Better for history, but the worker, `runs.LoadConfig` and the templates all work with files, and it would need a migration shared with SQLite.

### 4. Model settings go on the project row

They're already in `projects.settings`. The form changes only the model, price, token, temperature and limit fields, and leaves `base_url_env` and `api_key_env` as they are, without showing them. It needs `tune:admin`, as members and archiving do.

### 5. Uploads are named by their content

`POST /t/{tenant}/p/{project}/uploads` streams one multipart file, capped at 64 MB, to a temporary file while hashing it, then renames it to `data/sources/<sha256>` (the folder the artifact layout already had for uploaded sources) beside a small JSON file (name, size, who, when, imports). The upload's ID is the hash. Pages and jobs refer to the ID, so the name never becomes a path.

`sourcing.ImportFile` gets a variant that takes a reader and a display name, so provenance says `faq.csv:12` and not the hash. Its row parsing is split from record creation, which gives the preview: the same parser, stopped after 20 rows, writing nothing. The document generator takes display names the same way.

Only UTF-8 text is taken, since Postgres would refuse anything else halfway through an import; the message tells Excel users how to save it. An import is noted in the details file when it starts and completed when it ends, so one that was cut short still warns before a second.

The CLI imports a question whose reply is empty, for distillation to answer. In the module, choosing a reply column means it is expected: rows without one are skipped and listed. Choosing none keeps the CLI's behaviour.

Uploads are kept until an operator deletes them. Deleting one leaves its records alone.

### 6. Pages read the index for lists and files for details

Lists use the index, as Datasets and Runs do now. Detail pages find the ID in the project's index first, which settles both access and existence, and only then read `runs/<id>/eval/results.json`, `outputs.jsonl` or the registry file. An unreadable file falls back to the index entry's summary.

Evaluations and Models are visible to everyone who can open the project, because reviewers did the work being judged. Runs stays an operators' section, but a run's page opens for any member from a link. Read access to records doesn't change here: people with `tune:read` still see every project in the tenant.

### 7. Provider readiness is reported by the worker

Keys are in the worker's environment, not the service's, so the service can't check them. The worker writes which providers are ready, and what is missing by setting name, to a small file (`.providers.json`) at the volume's root when it starts. The service reads it. The file holds names and yes or no, never a value. When it is missing, the page says readiness is unknown and starting a run is still allowed, since the worker checks again.

## Risks / Trade-offs

- [API callers that send removed fields break] → The error names each field. No release has been published, so no outside callers are known.
- [Evaluating a model served at an address of one's own is no longer possible in the module] → The CLI still can. Fake and River runs, the only providers in the image, need no endpoint. A named endpoint set by the deployment can come later.
- [A hostile file could exhaust memory in the preview or import] → 64 MB cap, a limit per line, parsing as a stream, and the import in the worker rather than the service.
- [YAML edited through a node tree could produce something invalid] → The result is parsed by `runs.ParseConfig` before it replaces the file.
- [The estimate pass and the confirmed pass run at different times] → Decision 2 fixes their inputs, and the existing check still refuses an estimate that grew.
- [Example answers show record text] → They follow the same access rule as the records themselves.

## Migration Plan

1. Ship decision 1 on its own first. It closes both holes and needs nothing else here. Until the uploads group lands, document generation is unavailable in the module.
2. Then uploads, settings, forms and results, in that order; each is usable by itself.
3. No data migration. `data/sources/` and `configs/runs/` are created on first use.
4. Rolling back to an older image leaves both folders unused. Jobs queued by the newer version should finish or be cancelled first, and the older image has the two holes again.
