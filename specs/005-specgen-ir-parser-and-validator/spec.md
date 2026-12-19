# Feature Specification: Slice 005 — `tools/specgen` Frontend (Frozen `ActorSpecIR`, Go AST Parser & `[SPEC001]`–`[SPEC007]` Validator)

**Feature Branch**: `005-specgen-ir-parser-and-validator`

**Created**: 2026-12-19

**Status**: Implemented

**Input**: `docs/stage1/005-specgen-ir-parser-and-validator.md`, `docs/stage1/README.md`, `docs/architecture-contract.md` §1/§4, `.specify/memory/constitution.md` v0.1.0.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - Frozen `ActorSpecIR` for Cross-Slice Codegen (Priority: P1)

As a Slice 006 Go-codegen and Slice 008 TLA+-codegen contributor, I need `tools/specgen/ir.go` to contain the verbatim frozen `ActorSpecIR`, sub-node structs, and enum constants so both backends consume one immutable IR without drift.

**Why this priority**: Renaming, omitting, or altering any IR field breaks the cross-slice codegen contract.

**Independent Test**: `go build ./tools/specgen` and diff `tools/specgen/ir.go` against §3.1 of the blueprint.

**Acceptance Scenarios**:

1. **Given** `tools/specgen/ir.go`, **When** inspected, **Then** it matches §3.1 verbatim (field names, types, constants, comments) and exports `FieldKind`, `ActionTrigger`, `CutReason`, `StmtKind`, `ExprKind`, `ActorSpecIR`, `StageIR`, `ActionIR`, `StmtIR`, `ExprIR`, `InvariantIR`, `LivenessIR`.

### User Story 2 - Type-Aware AST Parser & Automatic Stage Slicing (Priority: P1)

As a spec author, I need `ParseSpecFile` to load `*_spec.go` through `golang.org/x/tools/go/packages` (`NeedName | NeedFiles | NeedSyntax | NeedTypes | NeedTypesInfo | NeedImports`), parse `//erya:*` and `//tla:*` directives, enums, bounds, control fields, structs, domain/effects interfaces, actions, invariants and liveness, and automatically slice each `query=false` action at asynchronous/external-effect cut points into `[]StageIR`.

**Why this priority**: Stage slicing is the foundation of the actor runtime and TLA+ state machine.

**Independent Test**: `go test -race -count=1 -run TestLoadAndValidate_ValidMultiStageSpec ./tools/specgen/...` asserts exact stage counts, `CutReason`s, `CutGuard`s and extracted IR fields on the canonical multi-stage fixture.

**Acceptance Scenarios**:

1. **Given** the canonical multi-stage spec (SingleFlight, Eval switch with BranchRequire, Emit, top-level `s.fx` cut + reentry `Require`, conditional `if cond { s.WakeSelf(...) }`, ScheduleReminder/CancelReminder, `query=true`, invariant, liveness), **When** `LoadAndValidate` runs, **Then** every IR node is extracted and Submit has 2 stages (WakeSelf, EndOfTurn), Dispatch has 5 stages (ScheduleReminder, EffectsCall, CancelReminder, conditional WakeSelf, EndOfTurn) and GetState is a query action with `QueryMethod == "QueryState"`.
2. **Given** a top-level `if cond { s.WakeSelf(...) }` (no else, single statement), **When** parsed, **Then** the enclosing stage records `Cut == CutWakeSelf`, `CutGuard != nil`, and `CutStmt` is the WakeSelf statement.

### User Story 3 - `[SPEC001]`–`[SPEC007]` Static Validation (Priority: P1)

As a spec author/CI gate, I need `ValidateIR` and `LoadAndValidate` to reject all seven classes of spec violations with `file:line:col: [SPEC00X]` diagnostics.

**Why this priority**: Unsafe or under-constrained specs must never reach codegen or TLC.

**Independent Test**: `go test -race -count=1 -run 'TestValidateIR_AllSevenViolations|TestSpecParser_Adversarial' ./tools/specgen/...`.

**Acceptance Scenarios**:

1. **Given** seven bad specs each violating one rule, **When** `LoadAndValidate` runs, **Then** the matching `[SPEC001]`–`[SPEC007]` code and exact source line are reported.
2. **Given** adversarial inputs (odd Emit kv args, fake-exhaustive switch with `default:`, WakeSelf to missing or query action, unmonitored ScheduleReminder, missing reentry `Require` after EffectsCall), **When** validated, **Then** each fails closed with the expected diagnostic code.

### Edge Cases

- Multi-line comments/tokens with quotation marks in `//erya:default="..."` and `//tla:bound name=X set={"a","b"}` parse correctly.
- `nil` is only accepted in `err == nil` / `err != nil` where `err` is an `EffectsCall` error local; otherwise `[SPEC002]`.
- `//tla:bound` comments attached to top-level declarations are collected independently of declaration grouping.
- `query=true` actions with nested mutations/effects fail `[SPEC004]`; nested cut calls inside `if`/`switch` fail `[SPEC006]`.
- Containers/int fields require declared bounds; any action containing `s.Emit` requires `MaxOutbox` int bound.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: `tools/specgen/ir.go` freezes `ActorSpecIR` and all sub-node structs/enums verbatim per blueprint §3.1.
- **FR-002**: `tools/specgen/parser.go` exports `ParseSpecFile(specFile string) (*ActorSpecIR, error)` and `LoadAndValidate(specFile string) (*ActorSpecIR, error)` using `golang.org/x/tools/go/packages` with `NeedName | NeedFiles | NeedSyntax | NeedTypes | NeedTypesInfo | NeedImports`.
- **FR-003**: Parser extracts `//erya:actor_spec`, field directives (`erya:default`, `tla:set`, `tla:seq`, `tla:bound`, `tla:domain`), top-level `//tla:bound`, `//erya:rpc` options, `//tla:invariant`, `//tla:liveness`, enums, control fields, struct types, domain/effects methods, and action bodies with automatic stage cut points and conditional `if { WakeSelf/Reminder }` cuts.
- **FR-004**: `tools/specgen/validate.go` exports `ValidateIR(ir *ActorSpecIR) error` implementing `[SPEC001]`–`[SPEC007]` with `file:line:col: [SPEC00X]` diagnostics.
- **FR-005**: Parser enforces restricted Go syntax (`[SPEC002]`), exhaustive `actorspec.Eval` switches without `default:` (`[SPEC003]`), read-only query actions (`[SPEC004]`), Emit shape/self-emit rules (`[SPEC005]`), nested cut and post-EffectsCall `Require` rules (`[SPEC006]`), and WakeSelf/reminder bindings (`[SPEC007]`).
- **FR-006**: `tools/specgen/parser_validate_test.go` contains `TestLoadAndValidate_ValidMultiStageSpec`, `TestValidateIR_AllSevenViolations`, and consolidated `TestSpecParser_Adversarial`.
- **FR-007**: Only the four blueprint files are added under `tools/specgen`; no `*.gen.go`/`.tla` generation and no top-level `cmd/`.

## Success Criteria *(mandatory)*

- **SC-001**: `ParseSpecFile`/`LoadAndValidate` parse the canonical fixture and expose exact IR/stage slicing without mutating other slices' packages.
- **SC-002**: All seven `[SPEC001]`–`[SPEC007]` diagnostics report `file:line:col: [SPEC00X]`.
- **SC-003**: `go test -race -count=1 -v ./tools/specgen/...`, `go vet ./...`, and `golangci-lint` pass.
