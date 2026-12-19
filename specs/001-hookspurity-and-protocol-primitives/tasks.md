# Tasks: Slice 001 — `tools/hookspurity` & `internal/protocol`

**Input**: Design documents from `/specs/001-hookspurity-and-protocol-primitives/`

**Prerequisites**: `spec.md`, `plan.md`, `docs/stage1/001-hookspurity-and-protocol-primitives.md`

## Phase 1: Setup

- [x] T001 Create Spec-First artifacts under `specs/001-hookspurity-and-protocol-primitives/` (`spec.md`, `plan.md`, `tasks.md`).
- [x] T002 Add `golang.org/x/tools` dependency to `go.mod` / `go.sum` (v0.54.0) and keep module tidy.

## Phase 2: Domain Purity Analyzer (US1)

- [x] T003 Implement `tools/hookspurity/analyzer.go`: target package/file matching, HP001 concurrency primitives, HP002 forbidden imports, HP003 package-level vars, HP004 nondeterminism, HP005 service receiver fields/mutations, and exported pure import classifier.
- [x] T004 Create fixtures `tools/hookspurity/testdata/src/erya/internal/domain/valid.go`, `tools/hookspurity/testdata/src/erya/internal/actor/sample/domain/bad.go`, and `tools/hookspurity/testdata/src/erya/internal/other/skip.go`.
- [x] T005 Write Red-First `tools/hookspurity/analyzer_test.go` with `TestHooksPurity_ValidInternalDomain`, `TestHooksPurity_ActorDomainAllFiveViolations`, `TestHooksPurity_SkipsNonDomainPackages`, and pure import classifier table tests.
- [x] T006 Create `tools/hookspurity/cmd/hookspurity/main.go` using `singlechecker.Main(hookspurity.Analyzer)` (never under top-level `cmd/`).

## Phase 3: Protocol Primitives (US2)

- [x] T007 Implement `internal/protocol/principal.go` with `PrincipalKind`, `CallerPrincipal`, `ErrInvalidPrincipal`, `Validate`, and `IsHumanGovernanceAuthorized`.
- [x] T008 Implement `internal/protocol/envelope.go` with frozen constants, `HandoffBoundary`, `AckVerdict`, `OutboxEnvelope`, `AckOutboxReq`, `AckOutboxResp`, `WakeEnvelope`, and `Publisher`.
- [x] T009 Implement `internal/protocol/table.go` with `OutboxState`, `OutboxDirective`, `LookupOutboxTransition`, `ValidateOutboxTable`, and `ClassifyAckVerdict`.
- [x] T010 Write Red-First `internal/protocol/protocol_test.go` covering positive/boundary principals, `TestValidateOutboxTable` (48 cells + fail-closed), ack classification, JSON exact round-trip, and consolidated `TestProtocol_Adversarial` five-axis matrix.

## Phase 4: Verification

- [x] T011 Run `gofmt -w ./tools/hookspurity ./internal/protocol`, `go vet ./...`, `go test -race -count=1 ./...`, and `go run ./tools/hookspurity/cmd/hookspurity ./...`.
- [x] T012 Run repository quality gate `go run ./scripts/check-go-quality.go` and confirm zero lint/deadcode/test failures.
- [x] T013 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and `## Rerun & Compat Tests`.
- [x] T014 Harden QC regressions: prefix-only SYSTEM validation, `go/types` HP003 dot-import sentinel resolution, type-based HP005 traversal for alias/underlying/generic/imported value structs, receiver object-identity mutation detection, pointer-receiver positive fixture coverage, and `analysistest.WriteFiles` overlay regression rows.
- [x] T015 Resolve QC Round 1 findings: genuine `main`/`.test` package analysis with generated test-main file skip (QC-001), receiver alias-to-pointer resolution (QC-002), non-struct named receiver exclusion from field scanning (QC-003), exact `*slog.Logger`/true-alias-only exemption including `slog.Logger` value fields (QC-004), imported unexported mutable field traversal anchored at owning domain field (QC-005), and optional-agent `OnBehalfOfUser` spec wording clarification (QC-006).
- [x] T016 Resolve QC-007: replace comment-banner test-main skipping with physical synthetic-file evidence (`_testmain.go` or non-`.go` build-cache artifact in `.test` main package), add `TestHooksPurity_OverlayRegressions_QC007` covering production `main.go` banner-in-body and `.test/main.go` banner-header packages plus a real synthetic `sub.test` main control, and refresh summary evidence.
