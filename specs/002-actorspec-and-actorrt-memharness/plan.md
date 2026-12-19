# Implementation Plan: Slice 002 — `internal/actorspec` & `internal/actorrt`

**Branch**: `002-actorspec-and-actorrt-memharness` | **Date**: 2026-12-19 | **Spec**: [`spec.md`](./spec.md)

**Input**: `docs/stage1/002-actorspec-and-actorrt-memharness.md` and upstream Stage 1/architecture documents.

## Summary

Implement the two Stage 1 Slice 002 deliverables:

1. `internal/actorspec` — a zero-runtime, stdlib-only marker package (`cmp` + `time`) whose exact frozen signatures are consumed verbatim by Slice 005 `specgen`.
2. `internal/actorrt` — a per-actor-instance single-key runtime over `github.com/dapr/go-sdk/actor` (v1.16.0) and `internal/protocol`, providing `PersistedEnvelope`, immutable container pure functions, `SaveAtomic` with mandatory `Flush` on failure, `SkipUnchangedSave`, crash-safe pre-publish ack-reminder `FlushHeadOutbox`, idempotent `AckOutbox`, `MemHarness` (`MemStateManager` + `MemReminderScheduler`), and `//go:build with_tla` NDJSON transition tracing.

## Technical Context

**Language/Version**: Go 1.27.3 (module `github.com/lonegunmanb/erya`)

**Primary Dependencies**: Go standard library (`cmp`, `bytes`, `context`, `encoding/json`, `errors`, `fmt`, `maps`, `slices`, `sync`, `time`, `io`, `os`), `github.com/dapr/go-sdk/actor` v1.16.0, `github.com/lonegunmanb/erya/internal/protocol`.

**Storage**: In-memory `MemStateManager` double-layer cache (`committed`/`staged`/`deleted`) mirroring Dapr `cachedStateManager`; production storage abstracted by `actor.StateManagerContext` under single key `"erya:actor:envelope"`.

**Testing**: Tier 1 deterministic tests with `MemHarness` (no `daprd`), real `Runtime` entry points, `-race`, plus `-tags with_tla` NDJSON trace tests.

**Target Platform**: Cross-platform Go (Linux/Windows/macOS).

**Project Type**: Internal library packages.

**Constraints**: No `sofa` imports, no top-level `cmd/`, frozen signatures/state key/error strings, no edits to `internal/protocol` or `tools/hookspurity`, `funlen` ≤ 80 lines and `gocognit` < 30 for production files, zero deadcode.

**Scale/Scope**: SWU = 11; 8 Go files in 2 packages plus `go.mod`/`go.sum`.

## Constitution Check

*GATE: Must pass before Phase 0 research. Re-check after Phase 1 design.*

- **I. Dynamic Ontology & Hierarchical Spaces**: N/A; L0 runtime primitives only (pass).
- **II. Immutable Evidence, Reversible Mentions**: Outbox envelopes are append-only with monotonic `NextOutboxSeq`; acknowledgement removes only after settlement directive (pass).
- **III. Deterministic Low-Power Reasoning**: Pure container helpers and deterministic outbox sequencing; no wall-clock coupling in `StageOutbox` (`CreatedAt` zero) (pass).
- **IV. Honest Epistemic States, Dual-Principal Governance**: `PersistedEnvelope` carries `protocol.OutboxEnvelope` including principal; runtime preserves envelopes losslessly (pass).
- **V. Minimalism, Micro-Slicing & Adversarial Verification**: SWU = 11 ≤ 12; Red-First TDD with consolidated `TestActorRuntime_Adversarial` (pass).
- **VI. Model-First Short-Turn Dapr Actors & TLA+**: Single-key atomic `PersistedEnvelope`, head-of-line outbox ack with crash-safe reminder-before-publish, `with_tla` NDJSON transition trace for TLA+ trace validation (pass).
- **Architectural Boundaries**: Zero `sofa` coupling, no top-level `cmd/`, scope limited to `internal/actorspec/**`, `internal/actorrt/**`, `go.mod`/`go.sum`, and `specs/002-*/**` (pass).

## Project Structure

### Documentation (this feature)

```text
specs/002-actorspec-and-actorrt-memharness/
├── spec.md
├── plan.md
└── tasks.md
```

### Source Code (repository root)

```text
internal/
├── actorspec/
│   └── markers.go
└── actorrt/
    ├── envelope.go
    ├── runtime.go
    ├── mem_harness.go
    ├── trace_nop.go
    ├── trace_tla.go
    ├── runtime_test.go
    └── trace_tla_test.go
go.mod
go.sum
```

## Design Notes

### `internal/actorspec`

- Copy the frozen marker source verbatim: marker interfaces, `Ctx` no-op methods, generic `Eval`/`DomainResp`/`PinID`, `Set*`, `Seq*`, `Map*`, `Implies`, `OutboxEmpty`.
- Imports strictly `cmp` and `time`; zero runtime behavior.

### `internal/actorrt/envelope.go`

- `PersistedEnvelope[TCtrl, TDom]` with exact JSON tags (`control`, `domain`, `outbox,omitempty`, `next_outbox_seq,omitempty`).
- `CloneDomain` prefers `interface{ Clone() TDom }` else JSON round-trip.
- All `Set*`/`Seq*`/`Map*` pure functions clone inputs before mutation and never mutate caller slices/maps; `SortedKeys` returns `nil` for empty map; set helpers maintain ascending unique slices.

### `internal/actorrt/runtime.go`

- `Runtime` holds per-instance `cfg`, `saveMu`, and `lastSave []byte` JSON baseline.
- `LoadEnvelope` checks `Contains`, initializes defaults when absent, unmarshals over preallocated defaults, runs `RepairControl`, normalizes `"null"` outbox payloads to `nil`, and records `lastSave`.
- `StageOutbox` increments `NextOutboxSeq`, formats `MessageID = "<actorType>:<actorID>:<seq>"`, marshals payload, sets sender/target/boundary, zero `CreatedAt`.
- `SaveAtomic` locks `saveMu`, runs `BeforeSave`, marshals, honors `SkipUnchangedSave`, calls `Set` then `Save`, and on any failure calls `sm.Flush(ctx)` then `AfterSaveError`. On success records `lastSave` and emits transition trace.
- `FlushHeadOutbox` loads under `turnMu`, unregisters ack reminder and returns when empty; otherwise snapshots head (applying `TransformOutgoing` with latest control/domain), releases lock, calls `AfterCommit`, registers `AckReminderName` with `AckRetryPeriod` (default `protocol.DefaultOutboxRetryPeriod`) BEFORE publishing, then publishes via `RelayPublisher` or synchronous `Fallback.DeliverOutbox` + `AckOutbox`.
- `AckOutbox` handles empty req, looks up transition table (falling back to head boundary on unknown configured boundary, then error), handles retryable by re-registering reminder without clearing, and clear verdicts under `turnMu` by finding `MessageID` idempotently, deleting, `SaveAtomic`, unregistering when empty, and flushing next head when head was removed and queue remains.
- `PublishWake` forwards wake envelope when publisher configured.

### `internal/actorrt/mem_harness.go`

- `MemStateManager` implements all 8 `actor.StateManagerContext` methods with mutex-guarded `committed`/`staged`/`deleted` maps; `Get`/`Contains` prefer staged/deleted; `FailNextSave` leaves staged dirty state intact; `Save` commits staged/deletes and clears only on success; `Flush` clears staged/deleted.
- `MemReminderScheduler` tracks `(actorType, actorID) -> set(reminderName)` with sorted `ListReminders`.
- `MemHarness[TActor]` caches active actor instances per `actorID`, binds per-ID `MemStateManager`, supports `SimulateDeactivate` (drops instance + clears uncommitted staged state, preserving committed), and `FireReminder` invoking `actor.ReminderCallee` when registered.

### Tracing

- `trace_nop.go` (`!with_tla`): no-op `EmitTransitionTrace`.
- `trace_tla.go` (`with_tla`): mutex-serialized NDJSON record `{actor_type, actor_id, action, control, outbox_len}` written to `SetTraceWriter` if set, else append to `ERYA_TLA_TRACE_FILE` when set.

## Complexity Tracking

No constitution violations. `runtime.go` split with small unexported helpers to stay within `funlen` (80) and `gocognit` (30).
