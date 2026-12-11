# Spec Delta

## Purpose

Trains a model on agent sessions through a hosted provider, learning only from the assistant turns reviewers kept, and refuses runs a provider can't train correctly.

## ADDED Requirements

### Requirement: Providers declare tool-call training
Each provider SHALL declare whether it can train on tool calls, and for which base models. A run whose dataset contains sessions SHALL be refused before any upload when the provider or the chosen base model lacks that support.

#### Scenario: Unsupported base model
- **WHEN** a run with sessions targets a base model the provider doesn't declare for tool-call training
- **THEN** submission is refused before upload, naming the model and the models that are supported

### Requirement: Loss only on kept assistant turns
Training SHALL compute loss on the tokens of assistant turns whose train flag is on, including their tool calls, and on no other tokens: not the system prompt, tool definitions, user turns, tool results or masked turns.

#### Scenario: Three-turn session with one masked turn
- **WHEN** a session with three assistant turns, the second masked, is trained on
- **THEN** the per-token weights cover the first and third assistant turns only, and the worker logs the trained-token count for that example

### Requirement: Tool calls rendered in the base model's own format
Tool definitions and tool calls SHALL be rendered with the base model's chat template, so the tuned model emits calls in the format it will be served with.

#### Scenario: Rendering check before training
- **WHEN** a run starts on a session dataset
- **THEN** the worker renders one example, parses the tool calls back out of the rendered assistant turn, and stops the job with a clear error if they don't match the original calls

### Requirement: River tool-call gate
Before the River adapter declares tool-call training for a base model, an opt-in live test SHALL train one step on a session and confirm the loss covers only assistant turns. Without a passing result the adapter SHALL NOT declare support for that model.

#### Scenario: Gate not yet run
- **WHEN** no live result is recorded for a River base model
- **THEN** the adapter declares that model without tool-call training, and session runs on it are refused with a pointer to the live test

#### Scenario: Renderer can't express tool results
- **WHEN** the live test finds River's renderer for a model has no tool-result role
- **THEN** the test fails naming the model, and the adapter keeps that model chat-only

### Requirement: Session statistics before submitting
The submission preview SHALL report, for a session dataset, the number of sessions, trained assistant turns, masked turns, trained tokens and total tokens, and SHALL base the cost estimate on total tokens processed.

#### Scenario: Preview a session run
- **WHEN** a user previews a run on 200 sessions
- **THEN** the preview shows trained and total tokens separately and the estimate uses total tokens
