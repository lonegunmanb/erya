# Tasks — 018a Shared specgen/actorrt Prerequisite

- [x] Create independent prerequisite spec/plan/tasks under
      `specs/018a-specgen-actorrt-prerequisite/` with the shared file manifest,
      explicit scope authorization record, and eight-path application count.
- [x] Persist absolute `ReminderDeadlines` in
      `internal/actorrt/envelope.go`.
- [x] Implement `ArmReminderDeadline`, `ClearReminderDeadline`,
      `ReminderRemaining`, `PendingReminderDurations`, outbox message binding,
      and ack-time outbox reclaim in `internal/actorrt/runtime.go`.
- [x] Emit durable deadline arming, remaining-TTL scheduling, registration
      failure rollback/error return, cold-activation reconciliation, and outbox
      binding/reclaim in `tools/specgen/gen_go.go`.
- [x] Emit bounded/per-transition request binders with cross-stage persistence,
      guarded-cut true-only execution, and durable `deadline_<reminder>` TLA
      state/actions (no-renew, missing reminder, expiry guard, reconcile
      fairness) in `tools/specgen/gen_tla.go`.
- [x] Add fixture-only regression tests in `tools/specgen/gen_tla_test.go`:
      `TestGenerateTLA_RequestFieldsAreInputsNotState`,
      `TestGenerateTLA_StagedRequestFieldIsPersistedState`,
      `TestGenerateTLA_DurableReminderDeadlineSemantics` (SANY), and
      `TestGenerateTLA_ExplicitReminderRPCDisabledAfterExpiry` (SANY), all
      operating on temporary copies of the WorkerTicket fixture with no
      dependency on `contracts/actors/catalog/`; keep
      `tools/specgen/testdata/worker_ticket_spec.go` at baseline.
- [x] Mechanically regenerate `verification/tla/generated/EventJournal.tla`,
      `WorkerTicket.tla`, and refreshed lock entries via `specgen` CLI.
- [x] Add stale-callback fencing context marker and `ErrReminderExpired`
      sentinel in `internal/actorrt`, dispatch marker emission and persisted
      deadline fences in `tools/specgen/gen_go.go`, and explicit reminder-bound
      RPC expiry guard in `tools/specgen/gen_tla.go`.
- [x] Verify with incremental `go run ./scripts/verify-tla.go`, targeted
      `go test -race`, and `go run ./scripts/check-go-quality.go`.
- [x] Reconcile `specs/018-space-catalog-actor/` so the catalog slice owns only
      the frozen nine-file manifest and applies/verifies this prerequisite
      first, with no stale fixture+live-catalog test wording.
- [x] Repair QC-005 shared infrastructure: deadline-fenced live reminder
      acknowledgement cleanup in `internal/actorrt` and generated rollback
      (`ClearReminderRegisteredIf`), exported on the frozen manifest path and
      covered by the catalog stale-failure-after-successor regression.
- [x] Repair QC-001..004 shared infrastructure: cancellation-safe bounded
      timeouts with lease-fenced compensation preserving concurrent committed
      state/outbox/sequence, live reminder tracking and outage-resilient
      reconciliation, and zero-request TLA wake-drain branch pruning.
- [x] Independently verify 018a on a clean Slice 017 baseline (`8cf6ab7`)
      scratch checkout containing only the manifest files and pinned
      `tla2tools.jar`: `go test -race -count=1 ./tools/specgen/...
      ./internal/actorrt/...` passed and incremental `verify-tla.go` verified
      `EventJournal` 15 and `WorkerTicket` 5,584 states with generated TLA
      byte-identical to this workspace (no catalog spec present).
