# Spec Delta

## Purpose

Decides automatically whether an agent session is well formed and actually achieved its task before an expert spends time on it, using checks on each step and verifiers of the end state instead of judging only the final answer.

## ADDED Requirements

### Requirement: Calls name tools from the pinned set
Every tool call in a session SHALL name a tool that exists in the session's tool-definition set; otherwise the session is flagged.

#### Scenario: Made-up tool
- **WHEN** a session calls `delete_record` and its tool set has no such tool
- **THEN** the session is flagged `unknown_tool` with the step number and stays out of review

### Requirement: Arguments match the tool's schema
Every tool call's arguments SHALL be valid JSON that matches the input schema of the named tool; otherwise the session is flagged with the step and the schema error.

#### Scenario: Missing required argument
- **WHEN** a call to `propose_edit` omits the required `record_id`
- **THEN** the session is flagged `invalid_arguments` naming the step and the missing field

### Requirement: Calls and results pair up
Each tool call SHALL have exactly one tool result, and no assistant message SHALL follow the final answer; otherwise the session is flagged.

#### Scenario: Fabricated result
- **WHEN** an assistant turn states a tool's output without a matching tool result message
- **THEN** the session is flagged `unanswered_call` or `fabricated_result`

#### Scenario: Calls after the answer
- **WHEN** an assistant turn makes a tool call after a turn that gave the final answer
- **THEN** the session is flagged `call_after_answer`

### Requirement: Step and loop limits
A session SHALL be flagged when it exceeds the configured maximum number of steps, or repeats the same tool call with identical arguments more than the configured number of times.

#### Scenario: Retry loop
- **WHEN** a session calls `get_record` with the same id five times and the loop limit is three
- **THEN** the session is flagged `loop` with the repeated call

### Requirement: Task-success verifiers
A session SHALL be able to name a verifier for its task. A verifier SHALL check the end state the session left in a sandbox, not the wording of the answer, and record pass or fail with a reason. A failing session is flagged; a session without a verifier is marked unverified.

#### Scenario: Fix-the-draft task verified
- **WHEN** a session's task was to fix a draft flagged `answer_too_short`, and replaying its tool calls in the sandbox leaves a proposal whose messages pass the rules
- **THEN** the verifier passes and records which proposal satisfied it

#### Scenario: Plausible answer, task not done
- **WHEN** a session's final answer says the draft was fixed but no proposal exists in the sandbox's end state
- **THEN** the verifier fails with reason "no proposal created" and the session is flagged

### Requirement: Session-aware judge
When the judge scores a session, it SHALL see the task, every tool call and result, and the final answer, and SHALL rate whether the steps were correct and necessary, not only the final text.

#### Scenario: Right answer, wasteful process
- **WHEN** a session reaches the right answer after several unnecessary tool calls
- **THEN** the judge's rationale names the unnecessary steps and its score is lower than for a direct session

### Requirement: Refusal and dedup for sessions
Refusal detection SHALL apply to the final answer of a session that has a doable task. Duplicate detection SHALL compare a session's task and the order of tools it used, not only its text.

#### Scenario: Same task, same tool path
- **WHEN** two sessions have near-identical tasks and call the same tools in the same order
- **THEN** one is marked a near-duplicate of the other

#### Scenario: Same task, different approach
- **WHEN** two sessions have near-identical tasks but use different tool sequences
- **THEN** neither is marked a duplicate
