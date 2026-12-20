# Plan — 018a Shared specgen/actorrt Prerequisite

## Architecture

The prerequisite keeps all fixes inside shared infrastructure used by every
actor, with no catalog-specific branches:

1. **Runtime envelope (`internal/actorrt/envelope.go`)** adds
   `ReminderDeadlines map[string]int64` (JSON
   `reminder_deadlines,omitempty`) cloned by `Clone()`.
2. **Runtime helpers (`internal/actorrt/runtime.go`)** provide:
   - `ArmReminderDeadline` (only sets when absent, records absolute deadline);
   - `ClearReminderDeadline`;
   - `ReminderRemaining` and `PendingReminderDurations`;
   - `WithReminderDispatch`/`IsReminderDispatch` context marker and
     `ErrReminderExpired` sentinel for stale-callback fencing and expiry
     rejection.
   The runtime also binds staged outbox payloads to message IDs and reclaims
   acknowledged payloads on ack.
3. **Go codegen (`tools/specgen/gen_go.go`)** emits:
   - deadline arming at cut stages with atomic save before registration;
   - `ScheduleReminder` using persisted remaining TTL and rolling back on
     registration failure with `context.WithoutCancel` + bounded timeout and
     lease-fenced field reversion (`CompensateReminderRegistration`) that
     preserves concurrently committed domain state, outbox, and sequence;
   - live reminder tracking (`MarkReminderRegistered`/`ReminderRegistered`/
     `ClearReminderRegistered`/deadline-fenced `ClearReminderRegisteredIf`) and
     `reconcileReminders` emitted on entry to
     generated non-query mutation actions with no reminder binding (Slice 018:
     `ApplyCatalogCommand`, `SyncFootprint`, `BeginCoordination`; the
     constructor and read-only queries such as `GetCatalogSnapshot` do not
     reconcile), dispatching expired deadlines, skipping acknowledged live
     deadlines, and silently repairing genuinely missing future reminders with
     remaining TTL;
   - reminder dispatch wraps the bound action with the dispatch context
     marker; under the turn lock a marked stale callback with absent/future
     deadline is ignored, while an explicit call to the reminder-bound action
     after persisted deadline expiry returns `actorrt.ErrReminderExpired`
     without commit/publish;
   - outbox payload binding and ack reclaim hooks.
4. **TLA codegen (`tools/specgen/gen_tla.go`)** emits:
   - per-transition request binders and persisted fields live across stages;
   - bounded opaque singleton domain for unreferenced rich request fields;
   - `deadline_<reminder>` state with `ScheduleReminder` no-renew semantics,
     missing-reminder registration branch, cancel reset, `FireReminder`
     expiry guard, explicit reminder-bound RPC `deadline /= "expired"` entry
     guard, and fair `ElapseReminder`/`RearmReminder`/
     `ReconcileExpiredReminder` actions;
   - guarded cuts executing only the true branch;
   - zero-request wake-drain binding with static `BranchRequire` pruning so a
     reminder timeout transition reaches only the abort outcome and emits no
     outbox append.
5. **Regression tests (`tools/specgen/gen_tla_test.go`)**:
   - `TestGenerateTLA_RequestFieldsAreInputsNotState`;
   - `TestGenerateTLA_StagedRequestFieldIsPersistedState`;
   - `TestGenerateTLA_DurableReminderDeadlineSemantics` (WorkerTicket fixture
     only, SANY-verified) asserting no renewal, missing-reminder branch,
     expiry guard, cancel reset, reconciliation actions, and fairness;
   - `TestGenerateTLA_ExplicitReminderRPCDisabledAfterExpiry` (temporary
     fixture copy only, SANY-verified) asserting the explicit RPC expiry guard.
   None of these tests read or import `contracts/actors/catalog/`.
6. **Mechanical regeneration**: `go run ./tools/specgen/cmd/specgen` refreshes
   `EventJournal.tla`, `WorkerTicket.tla`, and their lock entries.

## File Manifest

Eight distinct paths (the shared `proofs.lock.json` is refreshed here only for
existing `EventJournal`/`WorkerTicket` entries; Slice 018 adds `SpaceCatalog`):

- `tools/specgen/gen_go.go`
- `tools/specgen/gen_tla.go`
- `tools/specgen/gen_tla_test.go`
- `internal/actorrt/envelope.go`
- `internal/actorrt/runtime.go`
- `verification/tla/generated/EventJournal.tla`
- `verification/tla/generated/WorkerTicket.tla`
- `verification/tla/generated/proofs.lock.json` (existing entries refreshed;
  `SpaceCatalog` entry belongs to Slice 018)

`tools/specgen/testdata/worker_ticket_spec.go` remains at baseline; tests
inject scenario fields only into temporary copies.

## Delivery Order

This prerequisite is applied first on the Slice 017 baseline (`8cf6ab7`) using
only the eight manifest paths above; the `proofs.lock.json` edit refreshes
only existing `EventJournal`/`WorkerTicket` entries. Scope authorization is
recorded in `spec.md` §Authorization & Applicability Record; the frozen
blueprint is not modified. Its tests are fixture-only and pass
without any Slice 018 catalog file present. Slice 018
(`specs/018-space-catalog-actor/`) then depends on it and limits its own
production delivery to the frozen nine-file catalog manifest, adding only the
`SpaceCatalog` model/lock entry and catalog-owned model assertions.

## Verification Gates

- `go test -race -count=1 ./tools/specgen/... ./internal/actorrt/...`
- `go run ./scripts/verify-tla.go` (incremental, no `--force`)
- `go run ./scripts/check-go-quality.go`
