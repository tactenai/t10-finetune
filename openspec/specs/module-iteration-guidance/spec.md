# module-iteration-guidance Specification

## Purpose

Keeps the project overview's next step useful after the first verdict, so a project loops through adding data, training again and evaluating, and isn't sent to build a dataset too small to judge.

## Requirements

### Requirement: A rejected run says where it did worst
When the latest finished run's evaluation rejected it, the overview's next step SHALL name the categories where the tuned model did worst against the base model. Worst means the lowest mean tuned-minus-base score on the gate's test metric, over that evaluation's saved test answers. The step SHALL show at most 3 categories, each with its change and its number of answers. Answers whose record has no category SHALL be grouped as "no category". The step SHALL link to the evaluation's answers, worst first. People who can operate SHALL be offered adding records in the weakest category, through the generate-from-a-brief form with that category filled in. People who can review SHALL be offered that category's approved records on Review. When the evaluation's answers can't be read, the step SHALL give the verdict's reasons and the link to the evaluation instead.

#### Scenario: One weak category
- **GIVEN** a rejected evaluation where the tuned model scored 0.4 lower than the base on 6 "returns" answers and 0.1 higher on 4 "shipping" answers
- **WHEN** an operator opens the overview
- **THEN** the next step names returns first, with −0.40 over 6 answers, links to the worst answers, and offers generating records in returns

#### Scenario: Reviewer
- **WHEN** a reviewer who can't operate opens the same overview
- **THEN** they're offered the approved returns records on Review, and told that an operator adds records

#### Scenario: Answers missing
- **WHEN** the evaluation's saved answers can't be read
- **THEN** the next step gives the verdict's reasons and links to the evaluation

### Requirement: A passed run says so
When the latest finished run's evaluation promoted it, the overview's next step SHALL say that the run passed and that deployment isn't available yet. It SHALL link to the evaluation and to the runs compared, and offer adding data to train again. The Deploy stage SHALL stay marked not available.

#### Scenario: Promoted
- **WHEN** the latest run's evaluation promoted it
- **THEN** the next step says it passed and deployment isn't available yet, with links to the evaluation and the comparison

### Requirement: A newer dataset version offers training again
When the newest dataset version was built after the one the latest run trained on, and that run has finished, the overview's next step SHALL offer fine-tuning on the newest version. This takes precedence over the verdict steps. The Fine-tune form it opens SHALL have the newest version and, when known, the latest run's settings filled in. When the newest version has no test examples, the step SHALL say it can't be evaluated, and still offer fine-tuning on it.

#### Scenario: Rebuilt after a rejection
- **GIVEN** run A on version v1 was rejected, and a person built v2 afterwards
- **WHEN** an operator opens the overview
- **THEN** the next step offers fine-tuning on v2, and the form has v2 and run A's settings filled in

#### Scenario: Run settings unknown
- **WHEN** the latest run was submitted outside the module, so its settings name isn't known
- **THEN** the form has only the version filled in

### Requirement: Too little data suggests adding data first
When a project has approved records and no dataset version yet, and the approved records would give fewer than 5 test examples at the build form's default shares, the overview's next step SHALL say how many approved records would give 5. Its main button SHALL offer adding data, opening Uploads, which offers generating from a brief, pasting and importing. Building anyway SHALL be offered next to it. Reviewers see the same text, with who acts. With enough approved records, the step SHALL be building, as before.

#### Scenario: 12 approved records
- **GIVEN** 12 approved records and the default shares 80/10/10
- **WHEN** an operator opens the overview
- **THEN** the next step says 50 approved records give 5 test examples, its main button opens Uploads, and building anyway is offered too

#### Scenario: Enough records
- **GIVEN** 60 approved records
- **WHEN** an operator opens the overview
- **THEN** the next step is building a dataset version
