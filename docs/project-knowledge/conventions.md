---
last_updated: "2026-04-13"
updated_by: "superpowers-memory:rebuild"
triggered_by_plan: null
---

# Conventions

## Code Organization
- Root package `ultron` contains all core types; no `internal/` directory
- Separate Go modules for protocol-specific attackers (`attacker/`) and output handlers (`handler/`)
- Go workspace (`go.work`) links all sub-modules
- Generated protobuf code in `pkg/genproto/` and `pkg/statistics/`

## Naming
- Interfaces are named without prefix/suffix: `Attacker`, `Plan`, `Task`, `Timer`
- Unexported struct implements exported interface: `plan` implements `Plan`
- Option pattern: `HTTPAttackerOption func(*HTTPAttacker)`, applied via `With*` functions
- Builder pattern: `BuildStage().WithTimer().WithExitConditions().WithAttackStrategy()`

## Testing
- Framework: `testing` + `testify/assert`
- Run: `make test` (with `-race -covermode=atomic`)
- Coverage: Codecov integration
- Benchmark: `make benchmark`

## Configuration
- File: `config.yaml` (or `config.yml`)
- Env prefix: `ULTRON_`
- Loaded at init time via global `loadedOption`

## Protobuf
- Source: `api/protobuf/*.proto`
- Generated via `make proto` → `pkg/genproto/`, `pkg/statistics/`
- Sub-module version sync: `make sync-module-version version=<tag>`
