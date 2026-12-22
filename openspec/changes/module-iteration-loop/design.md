# Design

## Context

Two pieces of `module-guided-pipeline` (unarchived) do the work here:
- `projectState` (stage.go) reads a project once. Its `next` method picks the one next step by a fixed order.
- Follow-up jobs (followups.go) queue the next job by themselves.

What exists for evaluations, readiness and review:
- **Evaluations.** Each one saves `outputs.jsonl`, one line per answer: ID, set, base and tuned scores per metric. It also saves `results.json`, with means per metric, the decision and its reasons. The worst-answers page (`orderExamples`, results.go) already orders answers by the gate's metric, `Config.Gate.Metric` in the run's manifest, falling back to the mean of every metric. A test answer's ID is its record's ID.
- **Training providers.** The worker writes `.providers.json` at the artifact volume's root: the names of each provider's missing settings. `jobScope.providerReady` refuses runs on a provider that can't be used. The service reads that file because the keys exist only in the worker's environment.
- **Model access.** The worker reaches models through `llm.ForModule`: a direct OpenAI-compatible endpoint when `FT_LLM_BASE_URL` or `FT_LLM_API_KEY` is set, otherwise the gateway at `TUNE_LLM_URL` with the module's service token. In the scratch stack the gateway answers 401 to that token.
- **Review.** The review queue already filters by state and category (`?state=approved&category=returns`).

## Goals / Non-Goals

**Goals:**
- After a verdict, the next step comes from data the module already saves; no new evaluation output.
- Readiness is known by the service without it holding any key.
- Checking readiness never spends money.

**Non-Goals:**
- Comparing models on one shared test set. Re-scoring old runs on a new test split would need model calls.
- Suggesting hyperparameters.
- Making the gateway accept module tokens; that's upstream.

## Decisions

### Next step order
The new steps slot into `projectState.next` after a finished run exists:
1. A job waiting for the viewer's confirmation (unchanged, first).
2. Data, check, review steps (unchanged).
3. Approved records and no dataset version: **too little data** when expected test examples are below 5, else build.
4. No run settings, no run, training (unchanged).
5. A finished latest run on an older version than the newest dataset version: **fine-tune on the newest**.
6. Run finished, not a dry run, model access not available, not evaluated: **needs model access**.
7. Empty test split, evaluation pending, or not evaluated (unchanged).
8. Evaluated: **rejected → worst categories**, or **promoted → passed, deployment not available**.

Step 5 comes before the verdict because a person who rebuilt after a rejection has already acted on it. "Latest run" means the newest run by submission time; "newest version" means the newest by build time. The comparison is the version string, not dates, so rebuilding the same records with the same seed (same version) doesn't trigger it.

The too-little-data threshold uses the build form's default shares (`dataset.build` defaults) and `guessSplits`, so the overview and the form agree.

### A step can carry more than one link
`step` gains `Also []link`, secondary links shown after the main button: "Build anyway", "Read the worst answers", "Review approved returns", "Runs compared". Each secondary link respects roles as the main one does. Links a viewer can't use are left out.
- *Alternative:* several steps at once. Rejected, because the page's point is one next step.

### Worst categories from saved outputs
A new function reads `outputs.jsonl` for the run, keeps the test set, and scores each answer as tuned minus base on the gate's metric, with the same fallback as `orderExamples`. It looks up each answer's record category in one query and groups by category, keeping the mean and the count. It sorts by mean, ascending, and keeps the 3 lowest. It runs only when the overview's step is the rejected verdict, so the file is read once per overview view of a rejected project. That file is small: one line per test example.
- **Missing records:** IDs not found in the store (records deleted since) count under "no category".
- **Store query:** one `List` call with `Filter.IDs`, which the store already supports. Test splits are small: tens to hundreds of records.
- *Alternative:* store per-category means in `results.json` at evaluation time. Rejected for now, because old evaluations wouldn't have them; computing on read works for every evaluation.

### Settings for training again
The latest run's settings name comes from the `run.submit` job whose result names the run: its inputs' `settings`. The link is `start/run.submit?settings=<name>&dataset=<version>`. When the job isn't found (submitted from the CLI, or pruned), only `dataset` is filled in. `from=<run>` isn't used, because a resubmission keeps its own dataset version by rule.

### Runs compared
The page is `GET /t/{tenant}/p/{project}/compare`, needing only that the viewer can see the project.
- **Rows** come from the run index entries plus each run's evaluation entry, both already in `artifact_index`. Per-metric changes and the sanity result come from `results.json`, read per evaluated run. It's small, and a project rarely has more than tens of runs. The page shows the newest 50.
- **Dataset counts** come from the version's manifest.
- **The settings name** comes from the run.submit job as above, falling back to the manifest's `config.name`.
- **"Better than the one before"** compares the gate metric's change with that of the previous evaluated run, in time order. It's marked only when both have that metric.

### Model access probe
`llm` gains `Probe(ctx, tokens) ProbeResult`. It sends `GET <base>/models` to the endpoint `ForModule` would use (direct or gateway), with the same credentials. The result is mapped:

| Endpoint answer | Recorded state |
|---|---|
| 2xx | available |
| 401 or 403 | refused |
| Connection error or timeout (5s) | unreachable |
| No base URL configured | not configured |
| 404 or 405 (the endpoint has no model list) | available |

The 404/405 case can't tell whether credentials are good, so it isn't treated as a refusal. The worker records the result in `.models.json` beside `.providers.json`: `{state, mode, missing, checked_at}`. It writes atomically, as for providers. It probes at start and on a 10-minute ticker in `Run`.

The worker also updates the record from real calls: a model call answering 401 or 403 records refused, and a successful call records available. So a fixed gateway shows up without waiting for the ticker. That update goes through one function the model client calls, wrapped where `Worker.Models` builds the client.
- *Alternative:* a one-token chat completion as the probe. Rejected, because it costs money and needs a model name.

### Refusing up front
`jobScope.modelReady(fake bool)` reads `.models.json`. It returns a `fieldError` on `fake` when the state is refused, unreachable or not configured and the job isn't a dry run. It applies to:
- **quality** when the judge is used (`no_judge` false)
- **generation**, all kinds
- **evaluation**

It's added to each kind's `check`, so the API, the forms and the module's own follow-ups refuse alike. The form view reads the same record and shows a notice for these kinds, with the dry run suggested. The evaluation follow-up checks `modelReady` and, when refused, writes the reason to the log instead of queueing. That's why step 6 exists.

### Provider readiness on the Fine-tune form and overview
- **Fine-tune form:** a notice when the chosen settings' provider has missing settings, from `providerMissing`. The run settings page has the same notice; its text is shared.
- **Overview:** a small "What this deployment can do" card under the stages. It lists model access and each provider, using the same records.

## Risks / Trade-offs

- [A gateway serving `/models` without checking the token would read as available while chat calls are refused] → Real calls update the record, so the first refused call corrects it. The form notice then appears.
- [Per-category means on small test splits mislead] → Show the count beside each category, and keep the evaluation page's "only N test examples" warning on the step when N is below 30, the evaluation page's own threshold.
- [Readiness files go stale if the worker stops] → Show "checked at" on the overview. Treat a record older than 1 hour as unknown, so jobs are allowed and the worker re-checks.
- [Comparing changes across different test splits] → The page says so. Each row links its version's counts, so a reader sees when the splits differ greatly.
- [Refusing jobs when the probe is wrong blocks real work] → Only refused, unreachable and not-configured block, never unknown. A deployment can set direct mode. The refusal says what to set.

## Migration Plan

No data migration. `.models.json` appears when the new worker starts; until then, behaviour is as today. Rolling back leaves an unread file behind.
