# Spec Delta

## Purpose

Lets any t10-template project add Tacten Tune as the `tune` module from this repo's published image and pack, without the project holding any of its code.

## ADDED Requirements

### Requirement: One image carries the service, worker and pack
The repo SHALL build one image that runs the `t10-tune` service by default, runs the worker when started with `worker`, and carries the module pack at `/module`. The pack's `module.env` SHALL declare `PACK_VERSION=1`, `MODULE_ID=tune`, `SERVICE=t10-tune`, `PORT=18120`, `CAPABILITIES=web,tools,database`, `SERVICES=t10-tune-worker` and `PUBLIC_URL_SETTING=TUNE_PUBLIC_URL`.

#### Scenario: Pack is in the image
- **WHEN** a project runs `make sync-module MODULE=tune` against a published image
- **THEN** `modules/tune/pack/` holds `module.env`, `permissions/tune.yaml` and `ontology.json` copied from `/module`

#### Scenario: Worker from the same image
- **WHEN** the image is started with the argument `worker`
- **THEN** it runs the job worker and serves no HTTP routes

### Requirement: Added to a project as a module in its own repo
A t10-template project SHALL be able to add the module with `make new-module ID=tune SERVICE=t10-tune PORT=18120 REPO=<repo URL>`, pin its image, and run it with no files of its own beyond `modules/tune/`.

#### Scenario: Project adds the module
- **GIVEN** a project made from t10-template v0.16.0 or later
- **WHEN** it runs `make new-module` with this repo, pins a published image in `modules/tune/versions.env` and runs `make sync-module MODULE=tune`, `make up` and `make smoke`
- **THEN** every smoke check passes, including the module's contract and a tool call through `ai-gateway-tools`

#### Scenario: Working on the module from a project
- **WHEN** a developer runs `make clone` and `DEV=1 make up` in the project
- **THEN** the module is built from `modules/tune/src/`, the checkout of this repo

### Requirement: Runs alone
The service SHALL support the template's standalone mode: with `T10_STANDALONE=1` and no `AUTH_ISSUER` it accepts `Bearer person` and `Bearer agent` as the template defines, and it SHALL refuse to start when both are set.

#### Scenario: Contract alone
- **WHEN** a project runs `make contract MODULE=tune`
- **THEN** the pack checks, the service checks and the ontology conformance suite pass

#### Scenario: Standalone refused in a stack
- **WHEN** the service starts with `T10_STANDALONE=1` and `AUTH_ISSUER` set
- **THEN** it exits with an error naming both settings

### Requirement: Test stage for the template's unit gate
The image SHALL have a `test` stage labelled `t10.test=run` that checks `gofmt` and `go vet`, compiles every package's tests, and runs them, using `TEST_DATABASE_URL` for the Postgres tests.

#### Scenario: Unit gate in this repo
- **WHEN** `make image-test` runs in this repo, or its CI runs the same stage (a t10 project runs gate 1 only for modules built in the project; a module in its own repo runs it in its own repo)
- **THEN** the repo's tests run in Docker beside a throwaway Postgres, and the run prints how many tests skipped

### Requirement: Published images are pinned by commit
CI in this repo SHALL publish the image tagged `sha-<commit>` on every push to `main`, so a project can pin `T10_TUNE=<image>:sha-<commit>@<digest>`.

#### Scenario: Release from main
- **WHEN** a commit is pushed to `main` and the tests pass
- **THEN** an image tagged `sha-<commit>` is pushed to the registry, and its digest is printed in the CI log

### Requirement: CLI unchanged
The `ft` command SHALL keep its commands, flags, output and local storage. Building the module SHALL NOT require changes to a local workspace.

#### Scenario: Offline pipeline still passes
- **WHEN** `make test` runs in this repo
- **THEN** the existing offline end-to-end pipeline test passes against SQLite
