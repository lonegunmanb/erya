# Tasks: Slice 005 — `tools/specgen` Frontend

**Input**: Design documents from `/specs/005-specgen-ir-parser-and-validator/`

**Prerequisites**: `spec.md`, `plan.md`, `docs/stage1/005-specgen-ir-parser-and-validator.md`

## Phase 1: Setup

- [x] T001 Create Spec-First artifacts under `specs/005-specgen-ir-parser-and-validator/` (`spec.md`, `plan.md`, `tasks.md`).
- [x] T002 Create `tools/specgen/ir.go` by copying the frozen `ActorSpecIR` §3.1 definitions verbatim.

## Phase 2: Parser (`tools/specgen/parser.go`)

- [x] T003 Implement directive/token parsing, `packages.Load` frontend, enums/bounds/ctrl fields/struct types/domain & effects interfaces extraction.
- [x] T004 Implement restricted expression parsing (literals, enum consts, ctrl/req fields, locals, unary/binary, actorspec builtins, composites, durations, EffectsCall err-nil binding) and forbidden-syntax `[SPEC002]` checks.
- [x] T005 Implement action parsing with `SingleFlight`, query read-only isolation `[SPEC004]`, exhaustive `actorspec.Eval` switch `[SPEC003]`, Emit extraction/validation `[SPEC005]`, invariant/liveness parsing, and automatic `StageIR` cut slicing including conditional cuts.
- [x] T006 Export `ParseSpecFile` and `LoadAndValidate`.

## Phase 3: Validator (`tools/specgen/validate.go`)

- [x] T007 Implement `ValidateIR` with sequential `[SPEC001]`–`[SPEC007]` rules and `file:line:col: [SPEC00X]` diagnostics.

## Phase 4: Tests & Verification

- [x] T008 Write `tools/specgen/parser_validate_test.go` with `TestLoadAndValidate_ValidMultiStageSpec`, `TestValidateIR_AllSevenViolations` (all 7 codes + exact lines), consolidated `TestSpecParser_Adversarial`, and Round-1 QC overlay regressions `TestSpecParser_QC001_DurationValidation` through `TestSpecParser_QC010_SpecReceiverAndReminderBinding`.
- [x] T009 Run `gofmt -w ./tools/specgen`, `go vet ./...`, and `go test -race -count=1 -v ./tools/specgen/...`.
- [x] T010 Run targeted `golangci-lint run ./tools/specgen/...` and verify zero deadcode in the package.
- [x] T011 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and `## Rerun & Compat Tests`.
- [x] T012 Apply Round-1 QC fixes QC-001..QC-010 in parser/validator (duration subtree validation, go/types enum constant binding, domain call/query IR preservation, bare top-level effects cuts, SPEC001 bound/default/container enforcement, required `actor_type`/`domain_state`, object/paren nil binding, explicit generic DSL calls, query read-only SPEC004 precedence, spec-receiver filtering and reminder binding checks).
