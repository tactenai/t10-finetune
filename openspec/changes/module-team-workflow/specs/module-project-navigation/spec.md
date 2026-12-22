# Spec Delta

## Purpose

Makes a project's pages one place to work from: shared tabs, the right place in the menu, jobs that lead to their results, and people called by name.

## ADDED Requirements

### Requirement: A project's pages share tabs
Every page of a project, its results pages included, SHALL show the project's tabs (Overview, Jobs, Uploads and imports, Run settings, Runs compared, Model settings) with the tab the page belongs to marked, and SHALL mark Projects in the menu unless the page belongs to Review or to a list of results. Results pages SHALL carry the project's name in their titles.

#### Scenario: A job form
- **WHEN** an operator opens a project's Build a dataset version form
- **THEN** the Jobs tab is marked and the menu marks Projects

#### Scenario: An evaluation
- **WHEN** someone opens a run's evaluation in a project
- **THEN** the page shows the project's tabs and its title names the project

### Requirement: A job's page leads to what it made
A job that succeeded SHALL link to what it made, when the viewer may open it: the drafts after imports and generation, Review after checks, the Fine-tune form on the version after a dataset build (operators only), the run after a Fine-tune or run check, and the evaluation after an evaluation. Job lists and pages SHALL name jobs by their titles and states in the viewer's language.

#### Scenario: A Fine-tune job
- **WHEN** someone opens a succeeded Fine-tune job
- **THEN** it offers *Open run <id>*

#### Scenario: A generation job
- **WHEN** someone who reviews opens a succeeded brief generation
- **THEN** it offers *See the drafts*, opening the drafts

### Requirement: The tenant's Jobs page shows what waits
The tenant's Jobs page SHALL list each project the viewer can see with how many of its jobs are queued or running, how many wait for the viewer to confirm an estimate, and its latest job.

#### Scenario: A waiting estimate
- **WHEN** two of a project's jobs wait for the viewer's confirmation
- **THEN** that project's row shows 2 waiting for you

### Requirement: Pages name people
Pages that show who did something SHALL show the person's display name, or their user ID when it isn't known or the member list can't be read within about a second and a half.

#### Scenario: A known member
- **WHEN** usr_o, named Ola, uploaded a file
- **THEN** the uploads list says Ola
