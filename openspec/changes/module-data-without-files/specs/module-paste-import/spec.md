# Spec Delta

## Purpose

Lets an operator bring in data they have only as text, such as conversations in an email or a policy on a web page, without saving it to a file first.

## ADDED Requirements

### Requirement: Pasted text becomes an upload
The Uploads page SHALL offer operators a text box with a choice of what the text is: conversations (`User:` / `Assistant:` turns separated by `---`), CSV, JSONL, or a document (Markdown or plain text). Saving it SHALL make an upload exactly as a file upload would: named by its content, with a name the operator may give or a default one from the choice, kept until deleted, and with the same preview, column choice and import. The API SHALL accept the same as a JSON body with a name, the kind and the text.

#### Scenario: Paste conversations
- **WHEN** an operator pastes three conversations as `User:` / `Assistant:` turns and saves them as conversations
- **THEN** the upload's page previews three rows, read as a transcript, and importing them creates three drafts whose provenance names the upload

#### Scenario: Paste a document
- **WHEN** an operator pastes a refund policy and saves it as a document named "refund-policy"
- **THEN** an upload named `refund-policy.md` appears, and its page offers question generation as for an uploaded Markdown file

#### Scenario: Same text twice
- **WHEN** an operator pastes text the project already has as an upload
- **THEN** they are taken to the existing upload, as with a repeated file

### Requirement: Pasted text is bounded and checked
Pasted text SHALL be at most 1 MiB, and SHALL be refused when it is empty or only whitespace. A name SHALL keep only letters, digits, hyphens and underscores, so it can't name a path, and the extension SHALL come from the chosen kind. Only operators of the project SHALL see the box, and a post from another site SHALL be refused as for every form.

#### Scenario: Too long
- **WHEN** an operator pastes 2 MiB of text
- **THEN** the page says the limit is 1 MiB and suggests uploading a file, and nothing is saved

#### Scenario: Hostile name
- **WHEN** the name given is `../../other/notes`
- **THEN** the upload is named `other-notes` plus the kind's extension, inside the project
