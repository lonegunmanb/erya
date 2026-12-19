# Feature Specification: Slice 001 — `tools/hookspurity` Domain Purity Gate & `internal/protocol` Dual-Principal Primitives

**Feature Branch**: `001-hookspurity-and-protocol-primitives`

**Created**: 2026-12-19

**Status**: Implemented

**Input**: `docs/stage1/001-hookspurity-and-protocol-primitives.md`, `docs/stage1/README.md`, `docs/architecture-contract.md` §1/§3/§4, `.specify/memory/constitution.md` v0.1.0.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - Domain Purity Static Gate (`tools/hookspurity`) (Priority: P1)

As an `erya` maintainer, I need a deterministic `go/analysis` checker that guards `internal/domain` (and its subpackages) and `internal/actor/<name>/domain` against concurrency primitives, forbidden I/O/runtime imports, package-level mutable variables, non-deterministic clock/random calls, and mutable service receiver state so the L1 domain kernel stays replayable and pure.

**Why this priority**: Constitution Principle III statically enforces zero wall-clock/network/concurrency side effects in `internal/domain`; later slices rely on this gate.

**Independent Test**: Run `go test -count=1 ./tools/hookspurity` (real `analysistest.Run` against `testdata/src/...` positive/negative fixtures) and `go run ./tools/hookspurity/cmd/hookspurity ./...`.

**Acceptance Scenarios**:

1. **Given** a pure `erya/internal/domain` package with value-state maps/slices, value-receiver `Clone()`, scalar service fields plus `*slog.Logger`, `net/url`, `errors.New` sentinel vars, and `time.Date`/`t.Add`, **When** analyzed, **Then** zero diagnostics are emitted.
2. **Given** an `erya/internal/actor/sample/domain` package containing HP001–HP005 violations, **When** analyzed, **Then** each violation line receives the exact `[HP001]`–`[HP005]` diagnostic template.
3. **Given** a non-domain package (`erya/internal/other`) containing `sync.Mutex` and `time.Now()`, **When** analyzed, **Then** zero diagnostics are emitted.
4. **Given** import paths such as `github.com/dapr/sdk`, `github.com/lonegunmanb/erya/internal/actorrt`, `net/url`, `net/netip`, and `log/slog`, **When** matched by the pure import classifier, **Then** forbidden prefixes/suffixes are rejected and the explicit allowlists (`net/url`, `net/netip`, `log/slog`) are allowed.
5. **Given** the checker binary location, **When** locating its entry point, **Then** it resides at `tools/hookspurity/cmd/hookspurity/main.go`, never under top-level `cmd/`.

### User Story 2 - Dual-Principal & Outbox Protocol Primitives (`internal/protocol`) (Priority: P1)

As an `erya` L0/L1/L2 developer, I need frozen, standard-library-only protocol types for `CallerPrincipal`, `OutboxEnvelope`, `WakeEnvelope`, deterministic outbox transition lookup, and toxic-ack classification, including fail-closed validation and human-governance authorization.

**Why this priority**: Slices 002/003/005/006 depend on these frozen types and semantics; security invariants require agent identities never self-authorize governance and poison acknowledgements never loop forever.

**Independent Test**: Run `go test -race -count=1 ./internal/protocol` covering positive validation, the full 48-cell transition table, and the 5-axis `TestProtocol_Adversarial` matrix.

**Acceptance Scenarios**:

1. **Given** `USER`, `AGENT`, and `SYSTEM` principals with valid prefixes, **When** `Validate()` succeeds, **Then** only a validated `USER` with empty `OnBehalfOfUser` returns `IsHumanGovernanceAuthorized() == true`.
2. **Given** invalid principals (empty/whitespace-padded/oversized/control-character IDs, wrong prefixes, `USER` with `OnBehalfOfUser`, `AGENT` delegation not prefixed `user:`, invalid `BatchID`), **When** `Validate()` runs, **Then** it returns an error wrapping `ErrInvalidPrincipal` and governance auth is `false`.
3. **Given** all `4 × 3 × 4 = 48` legal `(HandoffBoundary, OutboxState, AckVerdict)` combinations, **When** `LookupOutboxTransition` / `ValidateOutboxTable` run, **Then** every cell is defined and unknown boundary/state/verdict returns `(zero, false)`.
4. **Given** an invocation error, stale/duplicate/poison JSON responses, invalid JSON, or empty payloads, **When** `ClassifyAckVerdict` runs, **Then** deterministic poison error codes/stale flags settle (`AckStaleOrDeleted`), duplicates return `AckDuplicateNoOp`, accepted/ok return `AckAccepted`, and unclassifiable/retryable cases return `AckRetryableError`.
5. **Given** an `OutboxEnvelope` with a principal and raw JSON payload, **When** marshaled and unmarshaled, **Then** the serialized JSON field names/types match the frozen contract exactly and round-trip losslessly.

### Edge Cases

- Unknown `HandoffBoundary` / `OutboxState` / `AckVerdict` in `LookupOutboxTransition` must fail closed (`false`).
- Omitted `OnBehalfOfUser` is allowed for all principals; when an agent supplies delegation, a `user:` identity with an empty suffix, whitespace/control characters, or a non-`user:` prefix must be rejected.
- `PrincipalSystem.IdentityID` is valid when it starts with `"system:"` (including the bare `"system:"` prefix) and `OnBehalfOfUser` is empty; missing prefix or delegation is rejected.
- `time.Now`/`time.Since`/`time.After`/`time.Sleep`/`time.Tick`/`time.NewTimer`/`time.NewTicker`/`time.AfterFunc` and any `math/rand`, `math/rand/v2`, `crypto/rand` call are HP004 violations; `time.Date`, `t.Add`, `t.Before` are allowed.
- `var _ = ...` interface assertions and `var ErrX = errors.New("literal")` sentinels are HP003-exempt; any other package-level `var` is a violation.
- `_test.go` files, generated `go test` synthetic test-main files (identified by physical generated-source evidence plus the exact leading go-test generated header rather than banner comments in real `.go` files), and `*_test` packages are skipped by the analyzer while non-test files remain analyzed; genuine packages named `main` or with import paths ending in `.test`, including cgo-generated cache artifacts for those packages, remain analyzed.
- `var ErrX = errors.New("literal")` sentinels remain exempt under dot-import and aliased `errors` imports via `go/types` callee resolution.
- Pure data structs with only value-receiver methods are exempt from HP005 field checks; service structs with pointer receivers are recursively inspected through nested, aliased, underlying-defined, generic (including type substitution), and imported value structs (including foreign unexported mutable fields anchored at the owning domain field). Only exact `*slog.Logger` and true Go aliases to it are exempt; distinct defined pointer types and `slog.Logger` value fields are reported. Non-struct named pointer-receiver types are not field-scanned, while pointer-receiver mutation checks still apply.
- Pointer-receiver mutation checks resolve the receiver variable by `go/types` object identity so shadowed identifiers are not misclassified.
- Invalid JSON or payloads with no recognized acknowledgement signal must classify as `AckRetryableError`; deterministic poison codes take precedence over accepted flags.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: Provide `tools/hookspurity` package exporting `Analyzer` implementing HP001–HP005 with exact diagnostic templates and target package matching per slice blueprint.
- **FR-002**: Provide `tools/hookspurity/cmd/hookspurity` singlechecker entry point; never create top-level `cmd/`.
- **FR-003**: Provide `analysistest` fixtures for pure top-level `internal/domain`, all-five-violations actor domain, and skipped non-domain package, plus pure import-path classifier unit coverage.
- **FR-004**: Provide `internal/protocol/principal.go` with `PrincipalKind`, `CallerPrincipal`, `ErrInvalidPrincipal`, `Validate`, and `IsHumanGovernanceAuthorized` per exact field/JSON contract.
- **FR-005**: Provide `internal/protocol/envelope.go` with frozen timeout/topic constants, `HandoffBoundary`, `AckVerdict`, `OutboxEnvelope`, `AckOutboxReq`, `AckOutboxResp`, `WakeEnvelope`, and `Publisher` interface.
- **FR-006**: Provide `internal/protocol/table.go` with `OutboxState`, `OutboxDirective`, `LookupOutboxTransition`, `ValidateOutboxTable`, and `ClassifyAckVerdict`.
- **FR-007**: Keep `internal/protocol` restricted to Go stdlib imports `context`, `encoding/json`, `errors`, `fmt`, `strings`, `time`.
- **FR-008**: Provide `internal/protocol/protocol_test.go` covering `TestValidateOutboxTable` and `TestProtocol_Adversarial` across all five adversarial axes.
- **FR-009**: Introduce `golang.org/x/tools` in `go.mod`/`go.sum` and keep the module tidy.
- **FR-010**: Pass `gofmt`, `go vet ./...`, `go test -race -count=1 ./...`, `go run ./tools/hookspurity/cmd/hookspurity ./...`, and the repository quality gate.

### Key Entities

- `CallerPrincipal{Kind, IdentityID, OnBehalfOfUser, BatchID}` — dual-principal identity envelope; humans vs delegated agents/system.
- `OutboxEnvelope` / `WakeEnvelope` — frozen cross-actor outbox/wake envelopes with JSON tags.
- `OutboxState` / `OutboxDirective` / `AckVerdict` — deterministic relay settlement state machine and toxic-ack classifier.

## Success Criteria *(mandatory)*

- **SC-001**: `go test -count=1 ./tools/hookspurity` passes all three fixture tests plus import classifier tests.
- **SC-002**: `go test -race -count=1 ./internal/protocol` passes table completeness and 5-axis adversarial tests.
- **SC-003**: `go run ./tools/hookspurity/cmd/hookspurity ./...` exits 0 on the repository.
- **SC-004**: `go run ./scripts/check-go-quality.go` exits 0 with zero lint/deadcode/test failures.
