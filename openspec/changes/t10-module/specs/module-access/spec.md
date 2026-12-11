# Spec Delta

## Purpose

Decides who is acting in the module and what they may do, from auth-server identities, the module's permission catalog and each project's own reviewer and operator lists.

## ADDED Requirements

### Requirement: The acting person comes from auth-server
In the module, the author of every change SHALL be the signed-in person, or for an agent's call the person its delegated token acts for together with the agent's ID. The module SHALL NOT read `FT_REVIEWER`, `ft.local.yaml` or any name a caller supplies.

#### Scenario: Agent proposes an edit
- **WHEN** an agent acting for user `usr_7` proposes an edit to a record
- **THEN** the proposal's author is `usr_7`, through that agent, and the review page shows both

#### Scenario: No token
- **WHEN** a request without a token or session reaches any route but `/readyz`, `/v1/ontology`, the MCP tool listing or the sign-in routes
- **THEN** it is refused with 401

### Requirement: Catalog permissions
The permission catalog SHALL define `tune:read`, `tune:review`, `tune:operate` and `tune:admin`, with role templates `viewer` (read), `reviewer` (read, review), `operator` (read, review, operate) and `admin` (all). A tenant administrator SHALL hold every permission.

#### Scenario: Viewer tries to approve
- **WHEN** a person holding only `tune:read` approves a record
- **THEN** it is refused with 403 and the record does not change

#### Scenario: App visible to members
- **WHEN** a person holds any `tune:` permission
- **THEN** auth-server lists the Tacten Tune app for them

### Requirement: Per-project reviewer and operator lists
Reviewing in a project SHALL require `tune:review` and membership of that project's reviewer list; operator actions SHALL require `tune:operate` and the operator list. The lists hold user IDs, and a `tune:admin` SHALL edit them.

#### Scenario: Reviewer of another project
- **GIVEN** a person with `tune:review` who is a reviewer of `order-management` only
- **WHEN** they approve a record in `sales`
- **THEN** it is refused and the page says who the project's reviewers are

#### Scenario: Departed member
- **WHEN** a reviewer leaves the tenant
- **THEN** their earlier revisions keep them as author, and they can no longer review

### Requirement: Agents never decide
An agent's delegated token SHALL be refused for approving, rejecting, accepting or rejecting proposals, building or freezing datasets, submitting, resubmitting or cancelling runs, promoting models, and every action that spends money, whatever its grant holds.

#### Scenario: Agent tries to accept its own proposal
- **WHEN** an agent token calls the accept-proposal route
- **THEN** it is refused with 401 `person_token_required`

### Requirement: Secrets only from the environment
Provider keys (`RIVER_API_KEY`) and model settings SHALL come only from the service's and worker's environment, given by the project's secrets. No page or tool SHALL show or accept a key.

#### Scenario: River not configured
- **WHEN** `RIVER_API_KEY` is empty and an operator opens the run submission page
- **THEN** the page says River is not configured and the submit button is disabled
