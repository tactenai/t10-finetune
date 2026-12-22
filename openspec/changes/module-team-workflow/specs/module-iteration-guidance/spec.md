# Spec Delta

## ADDED Requirements

### Requirement: Changed approved records lead to a new version
When the approved records differ from what the newest dataset version holds, the next step SHALL say how (newly approved, edited, no longer approved) and offer building a new version. Edits and removals SHALL be found by each record's revision; new records SHALL be counted beyond those the version left out on purpose.

#### Scenario: Edits after a rejection
- **WHEN** two approved records are edited after the version a rejected run trained on
- **THEN** the next step says 2 edited and offers *Build a new version*

#### Scenario: Records left out on purpose
- **WHEN** a version left out two approved duplicates and nothing changed since
- **THEN** no new version is offered

### Requirement: A failed run is reported first
When the newest run failed or was cancelled after the newest run that succeeded, the next step SHALL say so first, open the run, and offer fine-tuning again to operators.

#### Scenario: The newest run failed
- **WHEN** run-2 failed after run-1 was rejected
- **THEN** the next step says run-2 failed and opens it

### Requirement: Any operator may confirm a waiting estimate
When an evaluation waits for someone else to confirm its estimate, the next step SHALL name that person and say any operator of the project can confirm it.

#### Scenario: Someone else's evaluation
- **WHEN** usr_o's run evaluation waits for usr_o and another operator opens the overview
- **THEN** the step names usr_o and says any operator can confirm it
