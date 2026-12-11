# Spec Delta

## Purpose

Measures whether a fine-tuned model actually beats its base model on held-out data without breaking general behavior, and decides whether it is promoted.

## ADDED Requirements

### Requirement: Base vs. fine-tuned comparison
The system SHALL evaluate the base model and the fine-tuned model on the same held-out test split with the same metrics and generation settings.

#### Scenario: Evaluate completed run
- **WHEN** a run succeeds and evaluation is started
- **THEN** results report each metric for both models side by side

### Requirement: Pluggable metrics
The system SHALL support deterministic metrics (such as exact match and pattern match), custom task metric functions, and model-judged rubric metrics.

#### Scenario: Judge settings recorded
- **WHEN** a model-judged metric is used
- **THEN** the judge model and prompt are recorded with the results

### Requirement: Regression sanity set
The system SHALL evaluate both models on a general sanity set separate from the task data, to detect lost general ability.

#### Scenario: Forgetting detected
- **WHEN** the fine-tuned model scores below the base model on the sanity set by more than the allowed margin
- **THEN** the regression is reported

### Requirement: Promotion gate
The system SHALL apply the gate rule from the run config to the evaluation results and SHALL record a promote or reject decision with the deciding numbers.

#### Scenario: Improvement meets threshold
- **WHEN** the fine-tuned model beats the base model by at least the required margin and has no sanity regression beyond the allowed margin
- **THEN** the decision is promote

#### Scenario: Insufficient improvement
- **WHEN** the improvement is below the required margin
- **THEN** the decision is reject and the shortfall is shown

### Requirement: Saved evaluation outputs
The system SHALL save every model output used in evaluation, so scores can be audited and recomputed without calling the models again.

#### Scenario: Recompute metric
- **WHEN** a metric is added after evaluation
- **THEN** it can be computed from the saved outputs
