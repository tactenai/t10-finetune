# Tasks

## 1. Readiness

- [x] 1.1 Add `llm.Probe`: `GET <base>/models` on the endpoint `ForModule` would use, with its credentials and a 5s timeout. Map the answer to available, refused, unreachable or not configured, as the design's table says. Verify with tests against an `httptest` server for 200, 401, 403, 404, a closed port, and nothing configured, in both direct and gateway modes. Check that no credential or address appears in the result.
- [x] 1.2 Have the worker record the probe in `.models.json` beside `.providers.json`: at start, every 10 minutes in `Run`, and from real calls (401 or 403 → refused, success → available) through the client `Worker.Models` builds. Treat a record older than 1 hour as unknown. Verify with tests that a refused gateway is recorded, that a successful real call turns refused into available, and that a stale record reads as unknown.
- [x] 1.3 Add `jobScope.modelReady(fake)`. Call it from the checks of quality with the judge, every generation kind and evaluation, refusing on the `fake` field with what's wrong, who sets it, and the dry run. Verify with tests: evaluation refused when access is refused; allowed when unknown; allowed with `fake`; quality with `no_judge` allowed when refused; and the API answer names `fake`.
- [x] 1.4 Show readiness before starting:
  - a notice on those forms when model access isn't available
  - a notice on the Fine-tune form when the chosen settings' provider has missing settings, sharing the run settings page's text
  - a "What this deployment can do" card on the overview, with checked-at

  Verify with tests in English and Chinese, including the scenario of nothing configured.
- [x] 1.5 Skip the automatic evaluation of a run that wasn't a dry run when model access isn't available, writing why to the log. Add the "needs model access" next step. Verify with tests that a River-style run (not a dry run) finishing with access refused queues nothing, and that the overview says model access is needed and offers evaluating once access is available.

## 2. Next steps after a verdict

- [x] 2.1 Let a step carry secondary links (`Also`), each respecting roles, and draw them on the overview and the empty-list hints. Verify that the existing next-step tests pass unchanged.
- [x] 2.2 Add the too-little-data step: expected test examples below 5 at the build form's defaults gives Uploads as the main button and "Build anyway" beside it. Verify with tests: 12 approved records (says 50, Uploads main, build offered); 60 approved records (build); and the reviewer's view.
- [x] 2.3 Add worst categories from an evaluation's saved outputs: test answers, gate metric with the `orderExamples` fallback, record categories through one `List` by IDs, "no category" for missing ones, and the lowest 3 with counts. Verify with table tests, including missing records, no gate metric, and unreadable outputs.
- [x] 2.4 Use them in the rejected step: the categories, links to the worst answers, generate-from-a-brief with the category filled in (operators), approved records in the category on Review (reviewers), and the small-sample warning below 30 answers, as on the evaluation page. Fall back to the reasons when outputs can't be read. Also add the promoted step: passed, deployment not available, links to the evaluation and the comparison. Verify with tests for each scenario in `module-iteration-guidance`.
- [x] 2.5 Add the train-again step: when the latest finished run's version differs from the newest version, offer `start/run.submit?settings=<from the run.submit job>&dataset=<newest>`, with only the dataset when the settings aren't known, ahead of the verdict steps. Say when the newest version has no test examples. Verify with tests: a rejection then a rebuild; a CLI-submitted run with no job; and a rebuild with the same version, which doesn't trigger the step.
- [x] 2.6 Let the brief form take `category` from the address. Verify that the link from 2.4 opens it filled in.

## 3. Runs compared

- [x] 3.1 Add `GET /t/{tenant}/p/{project}/compare` (see access). Rows are the newest 50 runs, each with:
  - started time
  - version with counts
  - base model, settings name, status
  - verdict
  - per-metric tuned-minus-base changes and sanity result from `results.json`
  - better or worse than the previous evaluated run on the gate metric

  Add the note about per-version test splits. With no runs, show the next step. Verify with tests for two evaluated runs on different versions (order, counts, the better mark), an unfinished run, a reviewer's view, no runs, and another tenant getting 404.
- [x] 3.2 Link to it from the project links, the overview's Evaluate stage and each evaluation page. Verify with a test that each links there.

## 4. Docs and checks

- [x] 4.1 Document in `docs/t10-module.md`:
  - the loop after a verdict
  - the comparison page
  - model access and provider readiness: the states, what to set for direct mode, that the gateway currently refuses module tokens upstream, and that checks never spend money

  Verify that the doc names `.models.json`'s states and the settings to set.
- [x] 4.2 Extend the guided end-to-end test: after the first verdict, follow the rejected step to add records, rebuild, and the train-again step; check the second evaluation; and check the comparison marks it. Add a test that a refused model access stops a real evaluation before confirmation. Verify that the full suite passes on Postgres.
- [x] 4.3 Rebuild the image and run it in the scratch t10 project (`make up`, `make smoke`). Verify that the overview's readiness card shows the gateway refusing the module and River missing its key, and that a scripted loop goes through two runs to the comparison.
