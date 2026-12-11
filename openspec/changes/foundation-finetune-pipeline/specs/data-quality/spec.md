# Spec Delta

## Purpose

Automatically removes duplicates and junk and scores record quality before experts see anything, so reviewer time goes to records that need human judgment.

## ADDED Requirements

### Requirement: Duplicate detection
The system SHALL detect exact and near-duplicate records and SHALL keep one representative per duplicate group, marking the others as duplicates of it.

#### Scenario: Near-duplicate prompts
- **WHEN** two records differ only in whitespace, casing, or minor wording above the configured similarity threshold
- **THEN** one is kept and the other is marked as its duplicate, not deleted

### Requirement: Rule-based filters
The system SHALL apply configurable rule filters (length bounds, language, empty or refused responses, formatting rules) and SHALL record which rule flagged each record.

#### Scenario: Refusal response
- **WHEN** an assistant response is a refusal and the refusal filter is enabled
- **THEN** the record is flagged with the rule name and excluded from the review queue unless a reviewer restores it

### Requirement: Model-based quality scoring
The system SHALL score each record against a written rubric using a configured judge model, storing the score, a short rationale, and the judge model and rubric version.

#### Scenario: Low score
- **WHEN** a record scores below the configured threshold
- **THEN** it is flagged low-quality with the judge's rationale visible to reviewers

### Requirement: Evaluation decontamination
The system SHALL flag any candidate record that matches or nearly matches a record in an evaluation test set or sanity set, and SHALL block it from entering a training dataset.

#### Scenario: Leaked test example
- **WHEN** a generated record nearly matches an evaluation test record
- **THEN** it is flagged as contaminated and cannot be approved for training

### Requirement: Quality report
The system SHALL produce a report for the curation store showing record counts by state, origin, and flag, score distribution, and category coverage.

#### Scenario: Coverage gap
- **WHEN** a user views the quality report
- **THEN** categories with fewer approved records than their configured target are highlighted

### Requirement: Automated checks never approve
Automatic checks SHALL only flag, score, or exclude records; they SHALL never mark a record approved.

#### Scenario: High-scoring record
- **WHEN** a record passes every filter with the top quality score
- **THEN** it still requires expert approval before entering a training dataset
