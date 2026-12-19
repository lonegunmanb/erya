# Feature Specification: Slice 002 — `internal/actorspec` Compile-Time Markers & `internal/actorrt` Single-Key Actor Runtime

**Feature Branch**: `002-actorspec-and-actorrt-memharness`

**Created**: 2026-12-19

**Status**: Implemented

**Input**: `docs/stage1/002-actorspec-and-actorrt-memharness.md`, `docs/stage1/README.md`, `docs/architecture-contract.md` §1/§4, `.specify/memory/constitution.md` v0.1.0.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - Zero-Runtime Compile-Time Actor Spec Markers (`internal/actorspec`) (Priority: P1)

As an `erya` actor-spec author (and the Slice 005/008 `specgen` parser), I need a frozen, standard-library-only package of compile-time marker interfaces and generic container/logic functions (`Domain`, `Effects`, `Ctx`, `Eval`, `DomainResp`, `PinID`, `Set*`, `Seq*`, `Map*`, `Implies`, `OutboxEmpty`, pure-name `ScheduleReminder`) so `contracts/actors/*_spec.go` can be parsed by `specgen` and compiled into Go/TLA+ without runtime cost.

**Why this priority**: Slice 005's parser matches the marker source verbatim; mismatched signatures or an extra dependency would break cross-slice codegen contracts.

**Independent Test**: `go build ./internal/actorspec` and `go list -f '{{.Imports}}' ./internal/actorspec` confirming only stdlib `cmp` and `time` imports; `go test -race -count=1 ./internal/actorrt/...`.

**Acceptance Scenarios**:

1. **Given** `internal/actorspec/markers.go`, **When** compiled, **Then** every frozen type/method/function signature matches the slice blueprint verbatim (including `ScheduleReminder(name string, ttl time.Duration)` with zero payload).
2. **Given** an actor spec referencing `SetAdd*`, `SeqAppend*`, `MapSet*`, `Implies`, `OutboxEmpty`, **When** type-checked, **Then** generic constraints accept ordered sets, comparable sequences, and ordered-key maps.

### User Story 2 - Single-Key Atomic Actor Runtime (`internal/actorrt`) (Priority: P1)

As an `erya` generated actor (Slice 006 codegen) and runtime author, I need a per-instance `Runtime[TCtrl, TDom]` over the single state key `"erya:actor:envelope"` supporting `LoadEnvelope`, `StageOutbox`, crash-safe `SaveAtomic` (mandatory `Flush` on failure), `SkipUnchangedSave`, head-of-line `FlushHeadOutbox` with crash-safe pre-publish ack-reminder registration, idempotent `AckOutbox`, `PublishWake`, and `MemHarness` for real in-process actor tests without `daprd`.

**Why this priority**: Constitution Principle VI mandates single-key atomic `PersistedEnvelope`, head-of-line ack relay, and zero lost outbox messages; Slices 003/004/006 build on these frozen signatures.

**Independent Test**: `go test -race -count=1 ./internal/actorrt` exercising `MemStateManager`/`MemReminderScheduler`/`MemHarness` and the four required tests including `TestActorRuntime_Adversarial`; plus `go test -tags with_tla -race -count=1 ./internal/actorrt/...`.

**Acceptance Scenarios**:

1. **Given** a `SaveAtomic` failure (`FailNextSave` or `BeforeSave` error), **When** the next `LoadEnvelope` runs, **Then** `sm.Flush(ctx)` cleared staged dirty state and the committed envelope is returned with zero dirty reads.
2. **Given** an outbox with 2 staged messages and `AckReminderName` + `MemReminderScheduler`, **When** `FlushHeadOutbox` publishes head, **Then** `HasReminder(..., ackName)` is already `true` at publish time, only head is published until ACK, acking head advances to the next message, and the reminder is unregistered once the queue empties.
3. **Given** a JSON envelope whose `control` map field is `null`, **When** `LoadEnvelope` runs with `RepairControl`, **Then** the map is repaired to a non-nil empty map; after `SimulateDeactivate`, a fresh actor instance cold-recovers committed state; with `SkipUnchangedSave: true`, an unchanged `SaveAtomic` does not increment `SaveCount()`.
4. **Given** nil/empty or duplicate `AckOutboxReq.MessageID`, `BeforeSave` error, dynamic `TransformOutgoing`, multiple `actorID`s with independent `Runtime`s under `-race`, and immutable container pure functions, **When** invoked, **Then** all adversarial expectations hold.

### Edge Cases

- Empty `AckOutboxReq` or empty `MessageID` returns zero `AckOutboxResp` and nil error.
- Duplicate ACK for an absent message ID is idempotent: `Cleared=false`, `Empty` reflects queue emptiness.
- Unknown `Boundary` falls back to `head.Boundary`; if still unknown or queue empty, `AckOutbox` returns an error.
- `AckRetryableError` retains the head item, returns `Cleared=false`, and re-registers the ack reminder when the queue is non-empty.
- `SaveAtomic` marshals `nextEnv` after `BeforeSave`; JSON `null` payloads in `Outbox` are normalized to `nil` on load.
- `MemStateManager.Get`/`Contains` prefer staged/deleted over committed; `FailNextSave` leaves staged dirty state intact until caller invokes `Flush`.
- `SimulateDeactivate` drops active instances and uncommitted staged state while preserving committed state in the `MemStateManager`.
- `with_tla` trace writer serializes concurrent writes as valid newline-delimited JSON and supports both `SetTraceWriter` and `ERYA_TLA_TRACE_FILE`.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: Provide `internal/actorspec/markers.go` with the exact frozen zero-runtime marker source (stdlib `cmp`, `time` only).
- **FR-002**: Provide `internal/actorrt/envelope.go` with `KeyActorEnvelope = "erya:actor:envelope"`, error sentinels `ErrGuardRejected`, `ErrBranchContractViolation`, `ErrUndeclaredOutcome`, `PersistedEnvelope[TCtrl, TDom]`, `CloneDomain`, `SortedKeys`, and immutable `Set*`/`Seq*`/`Map*` pure functions.
- **FR-003**: Provide `internal/actorrt/runtime.go` with `ReminderScheduler`, `FallbackHandler`, `Config[TCtrl, TDom]`, `Runtime[TCtrl, TDom]`, `NewRuntime`, `Config()`, `LoadEnvelope`, `StageOutbox`, `SaveAtomic`, `FlushHeadOutbox`, `AckOutbox`, and `PublishWake` matching the frozen signatures.
- **FR-004**: Provide `internal/actorrt/mem_harness.go` with `MemStateManager` implementing all 8 `actor.StateManagerContext` methods plus `FailNextSave`/`SaveCount`, `MemReminderScheduler`, and `MemHarness[TActor]` public API.
- **FR-005**: Provide `internal/actorrt/trace_nop.go` (`//go:build !with_tla`) and `internal/actorrt/trace_tla.go` (`//go:build with_tla`) with `EmitTransitionTrace` and `SetTraceWriter`/`ERYA_TLA_TRACE_FILE` NDJSON output.
- **FR-006**: Introduce `github.com/dapr/go-sdk` v1.16.0 in `go.mod`/`go.sum` and keep module tidy.
- **FR-007**: Provide `internal/actorrt/runtime_test.go` containing the 4 required tests and `internal/actorrt/trace_tla_test.go` with NDJSON and concurrency safety tests.
- **FR-008**: Pass `gofmt`, `go vet ./...`, `go test -race -count=1 -v ./...`, `go test -tags with_tla -race -count=1 -v ./internal/actorrt/...`, and repository quality gates.

### Key Entities

- `PersistedEnvelope[TCtrl, TDom]{Control, Domain, Outbox, NextOutboxSeq}` — single-key atomic actor state.
- `Runtime[TCtrl, TDom]` — per-actor-instance runtime with `saveMu` + `lastSave` baseline.
- `MemStateManager` / `MemReminderScheduler` / `MemHarness[TActor]` — `daprd`-free Tier 1 test harness.
- `EmitTransitionTrace` — NDJSON transition trace under `-tags with_tla`.

## Success Criteria *(mandatory)*

- **SC-001**: `internal/actorspec` compiles with only stdlib `cmp` and `time` imports and frozen signatures verbatim.
- **SC-002**: `go test -race -count=1 ./internal/actorrt/...` passes all required positive and 5-axis adversarial tests.
- **SC-003**: `go test -tags with_tla -race -count=1 ./internal/actorrt/...` passes NDJSON format, env-file fallback, and concurrent-write safety tests.
- **SC-004**: `go run ./scripts/check-go-quality.go` exits 0 with zero lint/deadcode/test failures.
