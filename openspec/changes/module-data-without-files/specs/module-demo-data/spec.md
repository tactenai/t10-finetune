# Spec Delta

## Purpose

Lets an operator try the whole path, from checking and review to a dataset and a run, on a new project, using example conversations its template already carries.

## ADDED Requirements

### Requirement: Demo data from the project's template
When a project's template carries demo conversations, the project's operators SHALL be offered a button on the Uploads page, and an entry on the Jobs page, that imports them. The offer SHALL say how many conversations there are and that they are examples. Pressing the button SHALL store the demo files as uploads and import them as drafts, through the same import job as any upload, with provenance naming the demo file and its line. Templates without demo conversations SHALL NOT show the offer.

#### Scenario: Order-management project
- **WHEN** an operator presses "Load demo data" in a project made from order-management
- **THEN** a job imports its 30 demo conversations as drafts, with their categories, and the operator is taken to the job's page

#### Scenario: Blank project
- **WHEN** an operator opens the Uploads page of a project made from blank
- **THEN** no demo data is offered

### Requirement: Demo data is loaded once
Once a project's demo data has been imported, the offer SHALL say so, and loading it again SHALL need the same "already imported" confirmation as importing any upload twice.

#### Scenario: Second press
- **WHEN** an operator presses "Load demo data" again after it was imported
- **THEN** the page says it was already imported and asks for confirmation, and no records are added until it is given

### Requirement: Demo drafts are reviewed like any other
Demo conversations SHALL arrive as drafts. They SHALL NOT be approved on the way in, and SHALL be marked in their provenance as demo data, so a reviewer can tell them apart from the project's own data.

#### Scenario: Reviewer sees demo drafts
- **WHEN** quality has run on imported demo data
- **THEN** the drafts wait in the review queue, and each record's provenance shows it came from the template's demo data
