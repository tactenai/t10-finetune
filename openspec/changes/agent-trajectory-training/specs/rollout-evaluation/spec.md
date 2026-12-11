# Spec Delta

## Purpose

Judges a tuned agent model by what it gets done when it runs in the harness, by driving the base and tuned models through held-out tasks against a sandbox, and gates promotion on task success instead of text similarity.

## ADDED Requirements

### Requirement: Sandboxed tool execution
Rollout evaluation SHALL execute the model's tool calls against a sandbox: a disposable copy of the environment, never the live store or a live external service. Each task SHALL start from the same initial sandbox state for the base and tuned models.

#### Scenario: Curation sandbox
- **WHEN** a rollout calls `propose_edit` on the curation tools
- **THEN** the proposal is created in a temporary copy of the store, and the user's store is unchanged

#### Scenario: No sandbox for a harness
- **WHEN** an evaluation config names a harness with no sandbox defined
- **THEN** the evaluation is refused before any model call

### Requirement: Held-out tasks
Rollout tasks SHALL come from a held-out task set that is never exported for training. Tasks whose text overlaps training sessions SHALL be reported as contamination, as for chat test sets.

#### Scenario: Leaked task
- **WHEN** a training session's task nearly matches a held-out rollout task
- **THEN** the session is flagged contaminated and cannot be approved

### Requirement: Bounded rollouts
Each rollout SHALL stop at a configured step limit, token limit and wall-clock limit, and the whole evaluation SHALL stop at its spend limit. A rollout stopped by a limit counts as a failure with the limit as its reason.

#### Scenario: Endless loop
- **WHEN** a model keeps calling the same tool until the step limit
- **THEN** the rollout stops, is recorded as failed with reason "step limit", and the evaluation continues with the next task

### Requirement: Agent metrics
Each evaluation SHALL report, for base and tuned models: task success rate from the task verifiers, invalid tool-call rate (unknown tool or schema mismatch), mean steps and cost per task, and the number of attempted calls to tools outside the allowed set. Every rollout SHALL be saved so metrics can be recomputed.

#### Scenario: Report
- **WHEN** rollout evaluation finishes on 50 tasks
- **THEN** the result shows both models' success rate, invalid-call rate, steps and cost per task, and disallowed-call count, with each rollout's steps saved

### Requirement: Success-rate gate
A tuned model SHALL be marked for promotion only if its task success rate exceeds the base model's by at least the configured margin, its invalid tool-call rate is not higher, it made no more disallowed calls than the base model, and the chat sanity check passes.

#### Scenario: Better success, more invalid calls
- **WHEN** the tuned model succeeds on more tasks but makes more invalid tool calls than the base model
- **THEN** the gate rejects it, naming the invalid-call rate as the reason
