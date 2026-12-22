# Spec Delta

## ADDED Requirements

### Requirement: The model-access probe can be turned off
With `FT_LLM_PROBE=off`, the worker SHALL stop probing model access and SHALL drop a refusal the probe recorded, while still recording what real model calls find, so an endpoint that refuses to list models but serves them doesn't block model jobs.

#### Scenario: A probe's refusal
- **WHEN** the probe recorded a refusal and the worker starts with the probe off
- **THEN** model access reads as unknown and model jobs aren't refused up front

#### Scenario: A real call's refusal
- **WHEN** a real model call is refused with the probe off
- **THEN** the refusal is recorded and stands
