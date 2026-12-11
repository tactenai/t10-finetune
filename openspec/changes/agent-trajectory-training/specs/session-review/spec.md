# Spec Delta

## Purpose

Lets experts read, correct and decide on agent sessions step by step in the review app, so one bad step doesn't cost a whole session and corrections are kept with their author.

## ADDED Requirements

### Requirement: Step timeline
The review app SHALL show a session as an ordered list of steps: the task, each assistant turn with its tool calls and arguments, each tool result (collapsed when long), and the final answer, with the tool set's version and any step-level flags shown on the step they concern.

#### Scenario: Flag shown on its step
- **WHEN** a reviewer opens a session flagged `invalid_arguments` at step 3
- **THEN** step 3 is highlighted with the schema error, and the tool definition for that call can be opened beside it

### Requirement: Mask a step
A reviewer SHALL be able to turn off training on a single assistant turn and give a reason. Masking creates a new revision of the session and is recorded with the reviewer's name.

#### Scenario: Keep a session, drop one turn
- **WHEN** a reviewer masks a redundant tool call at step 2 with reason "unnecessary lookup"
- **THEN** a new revision has step 2's train flag off, the history shows who masked it and why, and the session goes back through the automatic checks

### Requirement: Edit a tool call
A reviewer SHALL be able to edit a tool call's arguments. The edit SHALL be checked against the tool's schema before it is saved, and SHALL mark every later step as no longer matching what the tools would return.

#### Scenario: Fix an argument
- **WHEN** a reviewer changes the `category` argument of a `list_records` call
- **THEN** the change is saved as a new revision, and every later step is marked "results may differ, regenerate or check"

#### Scenario: Invalid edit
- **WHEN** a reviewer enters arguments that don't match the tool's schema
- **THEN** the edit is refused with the schema error and nothing is saved

### Requirement: Regenerate from a step
A reviewer SHALL be able to ask the agent to continue a session from a chosen step in the sandbox. The result SHALL be a proposal that replaces the steps after that point, shown as a step diff, and SHALL take effect only when the reviewer accepts it.

#### Scenario: Regenerate after a correction
- **WHEN** a reviewer edits step 2's arguments and asks the agent to regenerate from step 3
- **THEN** a proposal shows the original steps 3 onward next to the new ones, and the session is unchanged until the reviewer accepts

### Requirement: Re-review when tools change
Publishing a new version of a tool-definition set for a harness SHALL list the approved sessions made with older versions of that harness's tools for re-review, without changing their state.

#### Scenario: Tool renamed
- **WHEN** a harness's tool `get_record` is renamed to `read_record` and the new tool set is published
- **THEN** the review app lists every approved session that calls `get_record`, and a dataset build reports how many approved sessions use an outdated tool set

### Requirement: Same decision rules as chat records
Approving or rejecting a session SHALL follow the same rules as any record: humans only, only from needs_review with no active flag, and any new revision sends it back through the checks.

#### Scenario: Approve a session with an unverified task
- **WHEN** a reviewer approves a session in needs_review that has no verifier
- **THEN** the approval is recorded with the guideline version, and the session's "unverified" status stays visible in its history and in dataset build reports
