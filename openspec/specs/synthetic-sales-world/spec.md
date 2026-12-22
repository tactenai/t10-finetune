# synthetic-sales-world Specification

## Purpose

Provides fake but realistic sales worlds (accounts, deals, people, aliases and an append-only ledger over time) and serves their state as of any moment through MCP tools, so extraction examples have correct context without using real rep data.

## Requirements

### Requirement: Seeded, reproducible worlds
The system SHALL generate a world for a pack from a seed: accounts, deals with stages and amounts, stakeholders with per-deal roles, and aliases. The same pack, seed and generator version SHALL produce an identical world, and no model call SHALL be needed.

#### Scenario: Same seed twice
- **WHEN** `ft sales world --pack c74111 --seed 7` runs twice
- **THEN** both runs write byte-identical world files and report the same content hash

### Requirement: Worlds contain deliberate ambiguity
A generated world SHALL contain, at configured rates, people sharing a surname and title at different accounts, accounts with similar names, a stakeholder with roles on several deals, and an account with several deals, so that some utterances cannot be resolved without asking.

#### Scenario: Two 张主任
- **WHEN** a world is generated with default settings
- **THEN** at least one surname-and-title pair (for example 张主任) belongs to two stakeholders at different accounts, and the world summary lists every such collision

### Requirement: Worlds contain only synthetic people and organisations
Generated names SHALL come from bundled name and institution-template lists, and the world SHALL be marked synthetic in every record derived from it. The generator SHALL NOT read any real roster, CRM export or transcript.

#### Scenario: Provenance
- **WHEN** an extraction record is made from a generated world
- **THEN** its provenance shows origin `synthetic`, the world id and seed

### Requirement: Append-only ledger history
Each world SHALL include a ledger of action records over a configured period, each with `occurred_at`, `recorded_at`, deal, stakeholder, action type from the pack and the facts it established. Corrections SHALL be compensating records, never edits.

#### Scenario: Correction in the history
- **WHEN** the history contains a record that named the wrong person and a later correction
- **THEN** the original record is still present and the correction references it

### Requirement: State as of a moment
The system SHALL rebuild a world's state as of a time T from ledger records with `recorded_at` before T only: roster and aliases known by then, deal stages, dimension states, open next steps and recent records. Nothing recorded at or after T SHALL appear.

#### Scenario: No future facts
- **WHEN** a budget fact is recorded on 11月18日 and a snapshot is taken as of 11月18日 09:00, before it
- **THEN** the snapshot's deal shows the budget as unknown, and a snapshot as of 11月19日 shows it known

### Requirement: Sales sandbox over MCP
The harness SHALL offer a built-in `sales` sandbox that serves a world snapshot through read-only tools for deals, people, roster search, ledger search and today's plan, and a `propose_mutations` tool that validates proposed mutations and returns the tier code would apply to each without writing anything.

#### Scenario: Dry-run proposal
- **WHEN** a model calls `propose_mutations` with a `StageEvent` for a deal in the sandbox
- **THEN** the result lists that mutation with tier `ask_first`, and the snapshot is unchanged afterwards

#### Scenario: Unknown entity
- **WHEN** a proposed mutation names a stakeholder id that is not in the snapshot's roster
- **THEN** the result marks that mutation `unknown_entity` and no other mutation in the call is affected

### Requirement: Context assembled through the sandbox tools
The extractor's prompt context (pack slice, scope, roster with aliases, deal summaries, recent records, today's plan, `recorded_at`) SHALL be assembled by calling the sandbox's read tools, so that the same assembly can run against the real application's MCP server when it exists.

#### Scenario: Swapping the server
- **WHEN** `configs/sandboxes.yaml` points the `sales` sandbox at an external MCP command that serves the same tools
- **THEN** context assembly and label checks run against it without code changes
