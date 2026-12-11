# Spec Delta

## Purpose

Lets a project's operators bring conversations, agent sessions and documents into Tacten Tune from the browser, seeing how they will be read before anything is added.

## ADDED Requirements

### Requirement: Upload a file into a project
An operator SHALL be able to upload a file of up to 64 MB to a project they operate. Uploading alone SHALL NOT create any record. The upload SHALL keep the original file name, its size, its SHA-256, who uploaded it and when.

#### Scenario: Upload a CSV
- **WHEN** an operator uploads `faq.csv`
- **THEN** it is listed in the project's uploads with their name, and the number of records is unchanged

#### Scenario: Too large
- **WHEN** an operator uploads a 65 MB file
- **THEN** it is refused with the limit stated, and nothing is kept

#### Scenario: Not UTF-8 text
- **WHEN** an operator uploads an Excel workbook or a GBK-encoded CSV
- **THEN** it is refused, saying to save it as UTF-8 text, and nothing is kept

#### Scenario: Reviewer who doesn't operate
- **WHEN** a reviewer who isn't an operator of the project posts a file
- **THEN** it is refused, and nothing is kept

#### Scenario: Same file again
- **WHEN** an operator uploads a file whose content the project already has
- **THEN** the existing upload is shown with when it was last imported, and no second copy is kept

### Requirement: Uploaded names never choose a location
An uploaded file's name SHALL be used only as a label and to suggest its format. It SHALL NOT affect where the file is stored.

#### Scenario: Hostile name
- **WHEN** a file is uploaded under the name `../../configs/quality.yaml`
- **THEN** it is kept as an upload, and the project's quality settings are unchanged

### Requirement: Preview before importing
Before an import starts, the app SHALL show how the file's first 20 rows would be read, as conversations with their category, and why any of them can't be used. The preview SHALL create nothing.

#### Scenario: Choose the columns
- **WHEN** an operator picks `question` as the user's turn and `answer` as the reply for a CSV
- **THEN** the preview shows those rows as two-turn conversations

#### Scenario: Wrong column
- **WHEN** the chosen reply column is empty in row 3
- **THEN** the preview marks row 3 with the reason

### Requirement: Import as a job
Importing SHALL run as a job that adds each usable row as a draft record whose provenance names the original file name and line. The job's result SHALL give the number added, the number skipped, and the first 1,000 skipped lines with their reasons.

#### Scenario: Some rows unusable
- **WHEN** an operator imports a 100-row file in which 3 rows have no reply
- **THEN** 97 drafts are added, and the job lists the 3 lines with reasons

#### Scenario: Imported before
- **WHEN** an operator starts an import of a file that was already imported
- **THEN** the form says when and how many records it added, and needs a tick to import it again

### Requirement: Agent sessions
An operator SHALL be able to import agent sessions in the OpenAI tools or Anthropic format together with a second uploaded file holding the tool definitions.

#### Scenario: Sessions without tool definitions
- **WHEN** an operator chooses an agent session format and no tool definitions file
- **THEN** the form asks for that file and no job is created

### Requirement: Documents as a source
Markdown and text uploads SHALL be selectable as the documents for a document generation job.

#### Scenario: Generate from a policy
- **WHEN** an operator uploads `refund-policy.md` and starts document generation with it
- **THEN** the job shows its estimate first, and the drafts it makes name `refund-policy.md` as their source
