# Design

## Context

See proposal.md for why. The module draws pages inside the t10 frame (t10-modkit), feeds Workbench's bell through a `Notifier`, and keeps records, jobs and the artifact index in its own Postgres store. Nothing here needed a new table.

## Goals / Non-Goals

**Goals:** tell each person what waits for them; show spend; stop reviewers colliding; make a project's pages one place to work from.

**Non-Goals:** notifications by email or chat; per-person language in the bell (it carries one title); stored review assignments, claims or deadlines; budgets that block jobs beyond the existing per-job limit and estimate confirmation.

## Decisions

- **Version changes by revision, not count.** A dataset manifest names each record it holds with its revision; comparing those with the approved records' current revisions finds edits and removals exactly. Records a version left out on purpose are only counted in the manifest, so new records are counted beyond them. Counting approved records alone missed edits and counted drafts as held.
- **Derived notifications.** The bell's items are derived on each poll from current state, with stable IDs and the existing read store. Waiting review gets an ID that includes the count and newest change, so new work is told again; nothing is queued or stored besides reads.
- **Sharing review by rendezvous hashing.** Each waiting record goes to the reviewer with the highest SHA-256 of (reviewer, record ID). It is stable, needs no storage, and moves only the records of a reviewer added or removed. FNV was tried first and skewed badly (6 in 10 to one of two reviewers); a test now checks the split over 3,000 records. *Start reviewing* stays within the viewer's share and says when it's done, rather than sliding into colleagues' shares.
- **Spend from jobs.** Jobs record their model costs as they make them, so job rows are the source, grouped by kind and starter. Dry runs report made-up costs, so jobs with `"fake":true` inputs are left out. Training is shown apart, from runs' submission estimates, since the provider bills it.
- **Tabs marked by the page wrapper.** Every project page renders the same tab links; the wrapper marks the one the path belongs to (job forms and jobs under Jobs, and so on) and sets the menu section, so pages don't each track it.
- **Names cached briefly.** Pages that name people read the tenant's member list at most once a minute and wait at most 1.5 seconds, falling back to user IDs.

## Risks / Trade-offs

- [An absent reviewer's share waits] → the queue offers everyone's, and says how many wait in others' shares when yours is done.
- [Bell titles are English only] → the platform gives the bell no language; recorded as a limit in the docs.
- [The bell's kinds aren't declared to Workbench] → as before; the kit can't declare job kinds without a job object type.
- [Spend for old dry runs relies on the inputs' JSON text] → `"fake":true` is how inputs are always marshalled.
