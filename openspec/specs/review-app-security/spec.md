# review-app-security Specification

## Purpose

Keeps the local review app from being driven by anything other than its own pages on this machine, and separates people who review records from people who may spend money, build datasets or start runs.

## Requirements

### Requirement: Loopback Host only
The review app SHALL answer only requests whose `Host` header is `127.0.0.1`, `localhost` or `[::1]` with the port it is serving on. Any other Host SHALL get 421 Misdirected Request with no page content and no side effect, for every method and path, including static files.

#### Scenario: DNS rebinding
- **WHEN** a page at `attacker.example`, whose name now resolves to 127.0.0.1, posts to `http://attacker.example:8377/p/sales/records/r_1/approve` with a matching `Origin`
- **THEN** the app answers 421 and the record stays unapproved

#### Scenario: Local address
- **WHEN** the reviewer opens `http://localhost:8377/p/sales/queue`
- **THEN** the queue page is served

### Requirement: CSRF token on every state change
Every POST SHALL carry the CSRF token of the running server process, as a form field or the `X-CSRF-Token` header. The token SHALL be random, at least 128 bits, and embedded in every page the app serves (including htmx requests). A POST with a missing or wrong token SHALL be refused with 403 and change nothing.

#### Scenario: Post without a token
- **WHEN** a script on the same machine posts to `/p/sales/records/r_1/approve` with no token
- **THEN** the app answers 403 naming the missing token, and the record stays unapproved

#### Scenario: Token from an earlier server
- **WHEN** a tab opened before the server restarted submits an approval
- **THEN** the app answers 403 and the page asks the reviewer to reload

### Requirement: Cross-origin requests refused
A POST whose `Origin` header is present and is not the app's own origin SHALL be refused with 403. A POST to an action that spends money, calls a provider or starts a job SHALL also require `Sec-Fetch-Site: same-origin`, so a request without that header (for example from a browser that doesn't send it, or from a script) is refused there.

#### Scenario: Paid action from a script
- **WHEN** a request with the correct token but no `Sec-Fetch-Site` header confirms a `source generate` estimate
- **THEN** the app answers 403 and no job starts

### Requirement: Operators role
A project's `ft.yaml` SHALL accept `operators:`, a list of names. In the app, only a person named in `operators:` SHALL see or use the actions that write files, build datasets, change the registry or start jobs. Reviewers who aren't operators SHALL keep their existing review actions and the read-only pages. A missing `operators:` SHALL mean no operators. The CLI SHALL not be restricted by this list.

#### Scenario: Reviewer, not operator
- **WHEN** `felix` is in `reviewers:` but not `operators:` and posts to the dataset build action
- **THEN** the app answers 403 saying operators are listed in `ft.yaml`, and the build page shows no build button to `felix`

#### Scenario: Operator
- **WHEN** `felix` is in `operators:` and builds a dataset in the app
- **THEN** the dataset version is created and its manifest records `felix` as who built it

### Requirement: Keys never cross the browser
Provider keys SHALL be read only from the server process's environment. No page, job log, error message or API response SHALL include a key value, and no form SHALL accept one. Pages SHALL show only whether each provider is configured.

#### Scenario: Missing key
- **WHEN** an operator opens a River run submission and `RIVER_API_KEY` is not set in the server's environment
- **THEN** the page says River is not configured and how to set the variable before starting `ft review serve`, and offers no submit button
