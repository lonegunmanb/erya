# Implementation Plan: Slice 005 — `tools/specgen` Frontend

**Branch**: `005-specgen-ir-parser-and-validator` | **Date**: 2026-12-19 | **Spec**: [`spec.md`](./spec.md)

**Input**: `docs/stage1/005-specgen-ir-parser-and-validator.md`, `docs/stage1/README.md`, `docs/architecture-contract.md` §1/§4.

## Summary

Build only the `tools/specgen` frontend compiler pipeline in exactly four files: frozen `ir.go`, type-aware `go/packages` AST `parser.go` (directives, enums/bounds/ctrl fields/structs/interfaces/actions/invariants/liveness, restricted expression extraction, automatic `StageIR` cut slicing), `validate.go` (`ValidateIR` implementing `[SPEC001]`–`[SPEC007]`), and `parser_validate_test.go` (positive multi-stage slicing, seven-violation matrix, consolidated adversarial table). No `.gen.go`/`.tla` generation and no top-level `cmd/`.

## Technical Context

**Language/Version**: Go 1.27.3 (module `github.com/lonegunmanb/erya`)

**Primary Dependencies**: `golang.org/x/tools/go/packages` (already in `go.mod` v0.54.0), stdlib `go/ast`, `go/token`, `go/types`, `go/format`, `strconv`, `strings`.

**Storage**: N/A (pure static parsing/validation).

**Testing**: Tier 1 deterministic tests writing temporary single-file fixture packages under `tools/specgen/testdata/` (cleaned up via `t.Cleanup`) and loading them through real `packages.Load`; run with `go test -race -count=1`.

**Target Platform**: Cross-platform Go (Linux/Windows/macOS).

**Project Type**: Developer tool library under `tools/specgen`.

**Constraints**: Exact four-file blueprint inventory; zero `sofa` imports; no `cmd/`; funlen<=80/gocognit<30; zero deadcode; parallel-slice isolation.

**Scale/Scope**: SWU = 11; one package, frozen IR, parser + validator, three test entry points.

## Constitution Check

- **I–IV**: N/A directly; no domain/ontology changes (pass).
- **V. Minimalism & Adversarial Verification**: SWU <= 12, Red-First TDD, consolidated `TestSpecParser_Adversarial` (pass).
- **VI. Model-First Actors & TLA+**: Provides the frontend IR + validation that guarantees specs are safe before Go/TLA+ codegen in Slices 006/008 (pass).
- **Architectural Boundaries**: Code confined to `tools/specgen`, zero `sofa`, no top-level `cmd/` (pass).

## Project Structure

```text
specs/005-specgen-ir-parser-and-validator/{spec.md,plan.md,tasks.md}
tools/specgen/
├── ir.go
├── parser.go
├── validate.go
└── parser_validate_test.go
```

## Design Notes

- **IR**: copied verbatim from blueprint §3.1.
- **Parser**: `packages.Load` on `file=<abs>` with `Dir=filepath.Dir`; per-file AST + `types.Info`. Directive comments scanned via quote-aware tokenizer. Types resolved through `go/types` (`Defs` for locals, `TypeOf` for enums/durations/outcomes). Stage slicer: top-level cut statements (`fx` assignment, `WakeSelf`, `ScheduleReminder`, `CancelReminder`) close current stage with `Cut`/`CutStmt`; single-statement no-else `if cond { WakeSelf/Reminder }` closes with `CutGuard`; final stage always `CutEndOfTurn`. Nested cut calls are parsed into IR so validator reports `[SPEC006]`. Query actions pre-scanned for mutations/effects to report `[SPEC004]`.
- **Validator**: sequential `[SPEC001]`–`[SPEC007]` checks on IR; every diagnostic uses `file:line:col: [SPEC00X]`.
- **Tests**: runtime temp fixture helper under `tools/specgen/testdata`; canonical 006/008 worker-ticket fixture copy drives positive assertions; mutation-per-rule sources drive negative assertions.
