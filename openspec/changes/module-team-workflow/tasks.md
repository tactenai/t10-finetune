# Tasks

Recorded after the work: everything below is committed (cba8941, 4b229ff, 49bce11), and each task names the test or check that verifies it.

## 1. Iteration guidance

- [x] 1.1 Find version changes by revision: new, edited and no longer approved records since the newest version, counting records left out on purpose (TestGapSince, TestTrainAgainOnANewerVersion)
- [x] 1.2 Report a failed or cancelled newest run first, opening it and offering fine-tuning again to operators (TestWorkerRecordsAFailure and the overview's table tests in stage_test.go)
- [x] 1.3 Say any operator can confirm an evaluation waiting for someone else (TestAwaitingJobIsToldAndCancelled)
- [x] 1.4 `FT_LLM_PROBE=off` stops the probe and drops a refusal the probe recorded, keeping real calls' findings (TestProbeCanBeTurnedOff)

## 2. Team notifications

- [x] 2.1 Reviewers are told of waiting records, again when they change, and others aren't (TestTeamNotifications)
- [x] 2.2 Reviewers and operators are told of failed or cancelled runs and of verdicts for 7 days; a succeeded evaluation job isn't told on its own (TestTeamNotifications, TestNotificationsLinkResults)
- [x] 2.3 Titles name jobs by their titles (TestAwaitingJobIsToldAndCancelled and the worker and results tests)

## 3. Navigation

- [x] 3.1 Shared project tabs with the current one marked, Projects marked in the menu, results pages carrying the tabs and the project's name (TestCurrentTab, TestProjectTabs, TestResultsFallBackAndStayInTheProject)
- [x] 3.2 Succeeded jobs link to what they made, by permission (TestMadeLinks, TestJobsLinkToWhatTheyFollow)
- [x] 3.3 The tenant Jobs page lists projects with jobs going and estimates waiting for the viewer (TestJobsAPIAndEstimateConfirmation; the live crawl of every Jobs link returned 200)
- [x] 3.4 Pages name people, falling back to IDs, with the member list cached for a minute (TestPasteNames)

## 4. Spending

- [x] 4.1 The overview's Spending card: model calls by job and person over 30 days and in all, training as estimated, the per-job limit; dry runs not counted (TestSpendingIsShown; screenshot of the live card)

## 5. Review sharing

- [x] 5.1 Share waiting records out by rendezvous hashing: stable, independent of list order, even, moving only an added reviewer's records (TestAssignee)
- [x] 5.2 Queue, Start reviewing, done message, everyone's toggle, overview step and bell give the reviewer's share (TestReviewIsSharedOut)

## 6. Categories and documentation

- [x] 6.1 Category fields in job forms and the import form suggest the project's categories (TestCategoriesAreSuggested; screenshot of the brief form)
- [x] 6.2 docs/t10-module.md covers notifications, spending, review sharing and category suggestions; the full suite, `make smoke` and the link crawl pass

## 7. By hand

- [ ] 7.1 With two reviewer accounts in one project, each opens the review queue and sees a different share, and *Show everyone's* shows all; this needs a second person in the deployment
