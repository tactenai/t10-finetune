# Spec Delta

## Purpose

Represents multi-step agent sessions (tool calls, tool results and the final answer) as curation records, tied to the exact tool definitions they were made with, so they can be imported, reviewed and exported for training like chat records.

## ADDED Requirements

### Requirement: Sessions with tool calls and tool results
A record SHALL be able to hold assistant messages that contain one or more tool calls (tool name, call id, JSON arguments) and tool messages that carry the result of exactly one earlier call by its id.

#### Scenario: Store a two-step session
- **WHEN** a session with a user task, an assistant tool call, its tool result and a final assistant answer is stored
- **THEN** reading the record returns the same four messages, with the call id linking the call and its result

#### Scenario: Result without a call
- **WHEN** a record has a tool message whose call id matches no earlier tool call
- **THEN** the record is refused as invalid, naming the message

### Requirement: Chat records stay valid
Records without tools SHALL keep their current behavior, content hash and dataset membership.

#### Scenario: Existing store upgraded
- **WHEN** a store created before this change is opened
- **THEN** every existing record reads back with the same messages, and a dataset rebuilt from the same approved records has the same content hash

### Requirement: Per-message train flag
Every assistant message SHALL carry a train flag, on by default. Only assistant messages with the flag on SHALL contribute to training loss; user, system and tool messages never do.

#### Scenario: Masked step
- **WHEN** a reviewer turns off the train flag on the second of three assistant turns
- **THEN** the exported training example still contains that turn as context, and the trainer learns only from the first and third turns

### Requirement: Tool definitions pinned by hash
Each session SHALL reference a tool-definition set: the tool names, descriptions and JSON input schemas the harness offered, stored once and identified by a hash of their content. A session without a tool set is a chat record.

#### Scenario: Same tools, same set
- **WHEN** two sessions are imported from a harness offering identical tool definitions
- **THEN** both reference the same tool-set hash

#### Scenario: Tool description changed
- **WHEN** a harness changes one tool's description and a new session is imported
- **THEN** the new session references a new tool-set hash, and the old sessions keep theirs

### Requirement: Import harness logs
The system SHALL import sessions from OpenAI-style chat logs with tool calls and from Anthropic-style messages with tool-use and tool-result blocks, as logged by the harness client. Each imported session SHALL record its source, harness version and tool-set hash as provenance and start as a draft.

#### Scenario: Import Anthropic-style log
- **WHEN** a JSONL file of Anthropic-style conversations with tool-use blocks is imported with the tool definitions the harness used
- **THEN** each conversation becomes a draft session with its calls, results and final answer, linked to that tool set

#### Scenario: Server-side tool log offered as a session
- **WHEN** a user tries to import a log that has tool calls and results but no task or assistant turns
- **THEN** the import is refused, saying that sessions must be logged by the harness client

#### Scenario: Unreadable session
- **WHEN** one line in an import file has a tool result that references an unknown call
- **THEN** that line is reported with its line number and the rest of the file is imported

### Requirement: Sessions recorded by the built-in harness runner
Sessions that the system runs itself (rollouts, sampling rounds and regenerations) SHALL be stored complete: task, every assistant turn, every tool call and result, the final answer, the model, and the tool-set hash.

#### Scenario: Rollout saved as a session
- **WHEN** a rollout finishes
- **THEN** its full session can be opened in the review app and imported as a draft without re-running it

### Requirement: Sensitive data in tool results
Secret and personal-data checks SHALL cover tool arguments and tool results, not only user and assistant text, both in quality checks and in the scan before upload.

#### Scenario: API key in a tool result
- **WHEN** a session's tool result contains an API key
- **THEN** the session is flagged before review and the pre-upload scan refuses to export it

### Requirement: Export sessions with their tools
Exports for training SHALL include, for each session, its messages with tool calls and results, the train flag of each assistant message, and the tool definitions of its tool set, in the format the provider declares.

#### Scenario: Export for a provider that trains on tool calls
- **WHEN** a dataset version containing sessions is exported for a provider that supports tool-call training
- **THEN** each exported example contains the tool definitions, all messages, and which assistant turns are trained on

#### Scenario: Provider without tool-call training
- **WHEN** a dataset version containing sessions is exported for a provider that does not support tool-call training
- **THEN** the export is refused, naming the provider and the number of sessions
