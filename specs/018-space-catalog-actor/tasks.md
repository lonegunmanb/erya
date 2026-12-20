# Tasks — 018 SpaceCatalogActor("global")

- [x] Create `specs/018-space-catalog-actor/{spec,plan,tasks}.md`.
- [x] Create frozen `contracts/actors/catalog/space_catalog_spec.go` with bounds
      `Spaces`, `Ops`, `MaxEpoch=3`, `MaxOutbox=4`, all five RPC/query surfaces,
      `NoIdleWithInFlightOp`, and `CoordinatingEventuallyResolves`.
- [x] Create `internal/actor/catalog/types.go` with pure value
      `CatalogDomain{State, LastEvent, LastUnlinked}` and deep value-receiver
      `Clone()`.
- [x] Run `specgen` to generate `domain_iface.gen.go`,
      `space_catalog_actor.gen.go`, `SpaceCatalog.tla`, and
      `SpaceCatalog.cfg`.
- [x] Implement hookspurity-pure `internal/actor/catalog/domain/logic.go`
      (`Logic{BootstrapAdminUserID string}`) with bootstrap seeding, governance
      delegation, unlink epoch/event semantics, fail-closed mapping, footprint
      sync, coordination lock/timeout/hoist redirect, snapshot query, and
      `BuildCatalogOutboxTransformer()`.
- [x] Isolate the shared prerequisite required by catalog behavior in the
      independent feature `specs/018a-specgen-actorrt-prerequisite/` covering
      `tools/specgen/{gen_go.go,gen_tla.go,gen_tla_test.go}`,
      `internal/actorrt/{envelope.go,runtime.go}`, and the mechanically
      regenerated `EventJournal.tla`/`WorkerTicket.tla` plus refreshed
      `proofs.lock.json` entries; slice 018's own delivery stays within the
      exact nine-file catalog manifest.
- [x] Prerequisite fixture-only regression guards delivered under `018a`:
      `TestGenerateTLA_RequestFieldsAreInputsNotState`,
      `TestGenerateTLA_StagedRequestFieldIsPersistedState`,
      `TestGenerateTLA_DurableReminderDeadlineSemantics` (SANY-verified), and
      `TestGenerateTLA_ExplicitReminderRPCDisabledAfterExpiry` (SANY-verified);
      they read no catalog spec and `tools/specgen/testdata/worker_ticket_spec.go`
      remains unchanged.
- [x] Write red-first tests in `internal/actor/catalog/domain/logic_test.go`:
      `TestGeneratedGoMatchesSpec`,
      `TestSpaceCatalogActor_GovernanceAndSymlinkOutboxToJournal`,
      `TestSpaceCatalogActor_CoordinationMutexAndTimeoutReminder`,
      `TestSpaceCatalogActor_Adversarial`, and QC regressions
      `TestSpaceCatalogActor_OutboxRetryPreservesOperationPayloads`,
      `TestSpaceCatalogActor_UnlinkRoutesAuthoritativeSubscriber`,
      `TestSpaceCatalogActor_TimeoutReminderRegistrationRecovery`,
      `TestSpaceCatalogActor_BusyBeginPreservesTimeoutDeadline`,
      `TestSpaceCatalogActor_StaleAbortDoesNotReleaseCurrentOwner`,
      `TestSpaceCatalogActor_StaleTimeoutCallbackDoesNotReleaseSuccessor`,
      `TestSpaceCatalogActor_ExpiredExplicitFinishRejected`,
      `TestSpaceCatalogActor_NonHoistCoordinationEmitsValidJournalEvent`, and
      `TestSpaceCatalogActor_AcknowledgedOutboxHistoryReclaimed`.
- [x] Reconcile scope in `specs/018-space-catalog-actor/{spec,plan,tasks}.md`:
      catalog production remains within the exact 9-file manifest, and all
      shared generator/runtime changes plus the mechanically regenerated
      pre-existing TLA files are owned by the self-contained independent
      prerequisite `specs/018a-specgen-actorrt-prerequisite/`, which applies
      and verifies first on the Slice 017 baseline with fixture-only tests;
      restore the WorkerTicket fixture to baseline.
- [x] Add `//nolint:gocritic` on the frozen `SyncFootprint` single-case outcome
      switch, regenerate generated artifacts, and confirm zero lint warnings.
- [x] Add stale-callback/expired-commit fencing per QC-010:
      `internal/actorrt` dispatch marker + `ErrReminderExpired`, generator
      emission for persisted-deadline fences, TLA explicit RPC expiry guard,
      regenerate catalog artifacts, and add regression tests.
- [x] Repair QC-005 blocker: fence rollback cleanup of scheduler live-reminder
      acknowledgement by the failed registration's persisted deadline
      (`ClearReminderRegisteredIf`), regenerate artifacts, and add deterministic
      delayed-failure-after-successor regression
      `TestSpaceCatalogActor_StaleCompensationPreservesSuccessorReminderAck`.
- [x] Repair QC-001..004 blockers: lease-fenced bounded-context rollback
      preserving concurrent committed domain/outbox/sequence, cancellation-safe
      rollback regression, frozen `CoordBusy` early return + live-reminder
      outage-resilient reconciliation, and zero-request TLA timeout
      abort-only pruning with `TestGeneratedSpaceCatalogTLATimeoutNeverCommits`;
      regenerate artifacts and rerun incremental TLA + quality gates.
- [x] Run incremental `go run ./scripts/verify-tla.go` (never `--force`) and
      update `proofs.lock.json`; record fresh TLA counts in summary.
- [x] Run `go run ./scripts/check-go-quality.go` to completion:
      `ALL GATES PASSED` (gofmt, vet, build, golangci-lint, hookspurity,
      deadcode, full tests, on-demand TLA proofs with cache hits).
- [x] Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and
      `## Rerun & Compat Tests`.
