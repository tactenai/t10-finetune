# Spec Delta

## Purpose

Keeps a project's categories consistent by suggesting the ones its records already use wherever a category is typed.

## ADDED Requirements

### Requirement: Category fields suggest the project's categories
Wherever a category is typed (generating drafts from a brief, seeds or documents, and importing an upload), the field SHALL offer the categories the project's records use as suggestions, and SHALL still accept a new one.

#### Scenario: The brief form
- **WHEN** a project's records use the category `returns`
- **THEN** the brief form's category field suggests `returns`
