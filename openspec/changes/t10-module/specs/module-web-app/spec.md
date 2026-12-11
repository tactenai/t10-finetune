# Spec Delta

## Purpose

Serves Tacten Tune's review and operations pages to signed-in members of a tenant, inside the frame every t10 app shares, so reviewers work in t10 rather than a local server.

## ADDED Requirements

### Requirement: App home per tenant
The app SHALL be served at `TUNE_PUBLIC_URL/t/<tenant>/`, list the tenant's projects the person may open, and open a project at `/t/<tenant>/p/<project>/`. A page for a tenant that is not the signed-in person's SHALL switch to it once or refuse.

#### Scenario: Open the app from Workbench
- **WHEN** a signed-in reviewer opens Tacten Tune from Workbench
- **THEN** they land on `/t/<tenant>/` and see the projects they review or operate

#### Scenario: Not signed in
- **WHEN** a browser without a session opens `/t/<tenant>/p/sales/`
- **THEN** it is sent to sign in through auth-server and back to the same page

### Requirement: Review pages in the module
The module SHALL serve the review queue, record page (messages, diff, flags, judge score, proposals), proposal batches, guidelines and suggestions, rounds, and the sales extraction review, with the same actions and checks as the local review app.

#### Scenario: Approve from the queue
- **WHEN** a project reviewer approves a record from the queue
- **THEN** the record moves to `approved`, the state change records the reviewer's user ID, and the next record opens

#### Scenario: Accept an agent batch
- **WHEN** a reviewer accepts an agent batch in bulk
- **THEN** each proposal becomes a revision authored by the agent for its person and accepted by the reviewer

### Requirement: Sections and navigation
`GET /v1/me/nav` SHALL list the sections this person may open: Review (group `daily`), Projects and Datasets (`records`), and Runs and Jobs (`setup`, operators only), each with an English and a Chinese label.

#### Scenario: Reviewer's navigation
- **WHEN** a person with `tune:review` but not `tune:operate` reads `/v1/me/nav`
- **THEN** they get Review, Projects and Datasets, and not Runs or Jobs

### Requirement: The t10 frame
Every page SHALL be drawn in the t10 frame (rail, Apps list, account menu), in Workbench's tokens in light and dark, and in the person's language, English or Chinese.

#### Scenario: Chinese reviewer
- **WHEN** a person whose language is Chinese opens the review queue
- **THEN** the frame, section names and page labels are in Chinese, and record text is shown as written

### Requirement: Browser requests are session-checked
State-changing requests from pages SHALL need the session cookie and the kit's request check. The loopback-only Host rule of the local app SHALL NOT apply in the module.

#### Scenario: Cross-site post
- **WHEN** another site's page posts an approval with the reviewer's cookie
- **THEN** it is refused and the record does not change

### Requirement: Notifications
`GET /v1/notifications` SHALL tell a reviewer when a batch of agent proposals is waiting in a project they review, and an operator when a job they started finishes or fails.

#### Scenario: Job finished
- **WHEN** an operator's dataset build finishes
- **THEN** their Workbench bell shows it with a link to the dataset
