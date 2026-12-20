# Plan — 018 SpaceCatalogActor("global")

## Architecture

- **Model-first source:** `contracts/actors/catalog/space_catalog_spec.go` is a
  standalone package containing the frozen DSL actor spec. `tools/specgen`
  parses it with `go/packages` and emits reflection-free Go plus TLA+.
- **Generated Go (`package catalog`):**
  - `internal/actor/catalog/domain_iface.gen.go`: control defaulting/cloning,
    request/response types, `CatalogDomainLogic`, and
    `defaultCatalogDomain()`.
  - `internal/actor/catalog/space_catalog_actor.gen.go`: turn-locked
    `SpaceCatalogActor` with command, footprint sync, coordination, query, and
    outbox acknowledgement support.
- **Domain wrapper:** `internal/actor/catalog/types.go` declares the pure value
  `CatalogDomain` with value-receiver `Clone()` deep-copying `State`,
  `LastEvent`, `LastUnlinked`, and the immutable `OutboxHistory` entries
  (`CatalogOutboxPayload`) staged at command-commit time so retries replay the
  original message payload rather than live state.
- **Pure adapter:** `internal/actor/catalog/domain/logic.go` implements the
  generated interface with `Logic{BootstrapAdminUserID string}`. It seeds a
  zero catalog, delegates catalog mutations to Stage 2 domain functions, maps
  errors to stable rejection codes, applies hoist redirects, and performs
  read-only scope/write-through prechecks. All logic remains free of
  `context`, `sync`, `os`, and `time.Now()` for `tools/hookspurity`.
  Unlink routing is reconciled against the stored link's authoritative
  `ViaSpacePath` (explicit mismatches are rejected before commit), explicit
  aborts must match the active `InFlightOp`, and non-hoist coordination commits
  produce an operation-specific `EventSpaceConfigChanged` event.
- **Outbox transformer:** `BuildCatalogOutboxTransformer()` returns a pure
  callback that replays the immutable per-message payload from `OutboxHistory`
  keyed by the monotonic staged outbox sequence, preserving each
  `AppendBatch` event and `ReceiveProjection` target/payload across retries and
  cold activation without touching generated files.
- **Shared infrastructure prerequisite (separate work item):** Slice 018
  depends on `specs/018a-specgen-actorrt-prerequisite/`, which owns all shared
  changes outside the nine-file catalog manifest. That prerequisite fixes
  `tools/specgen` once for all actor specs (bounded request-field domains,
  per-transition binders, cross-stage persisted fields, durable reminder
  deadline state/no-renew/missing-reminder reconciliation, guarded cuts,
  rollback/error on reminder registration failure, and stale-callback
  fencing/expired explicit-commit rejection), persists reminder deadlines and
  outbox binding/reclaim in `internal/actorrt`, and mechanically regenerates
  the existing `EventJournal.tla`/`WorkerTicket.tla` models and lock entries.
  It also carries fixture-only generator regression guards
  (`TestGenerateTLA_RequestFieldsAreInputsNotState`,
  `TestGenerateTLA_StagedRequestFieldIsPersistedState`,
  `TestGenerateTLA_DurableReminderDeadlineSemantics`, and
  `TestGenerateTLA_ExplicitReminderRPCDisabledAfterExpiry`), injecting
  scenario fields only into temporary copies so
  `tools/specgen/testdata/worker_ticket_spec.go` stays at baseline and no
  catalog spec is read. Slice 018 itself does not authorize or modify those
  shared files.
- **Formal verification:** `scripts/verify-tla.go` discovers specs recursively,
  regenerates and checks generated artifacts, and invokes TLC through
  `verification/tla/generated/proofs.lock.json` incrementally.

## Files

### Catalog delivery — exact 9-file boundary

- Create `contracts/actors/catalog/space_catalog_spec.go`.
- Create `internal/actor/catalog/types.go`.
- Create generated `internal/actor/catalog/domain_iface.gen.go`.
- Create generated `internal/actor/catalog/space_catalog_actor.gen.go`.
- Create `internal/actor/catalog/domain/logic.go`.
- Create `internal/actor/catalog/domain/logic_test.go`.
- Create generated `verification/tla/generated/SpaceCatalog.tla`.
- Create generated `verification/tla/generated/SpaceCatalog.cfg`.
- Modify generated `verification/tla/generated/proofs.lock.json` (add the
  `SpaceCatalog` entry; existing `EventJournal`/`WorkerTicket` entries are
  refreshed by prerequisite 018a, not this slice).

### Separate prerequisite (not owned by slice 018)

The frozen blueprint's 9-file catalog table excludes shared tooling; all
required shared/runtime fixes are isolated in the independent prerequisite
`specs/018a-specgen-actorrt-prerequisite/`, which must be applied and
verified first:

- Modify `tools/specgen/gen_tla.go` — request-field binder domains,
  removal of request ghost state, cross-stage persisted fields, durable
  deadline state/actions, and guarded-cut true-only execution.
- Modify `tools/specgen/gen_go.go` — persisted deadline arming, remaining-TTL
  scheduling, rollback/error on `ScheduleReminder` failure, cold activation
  reconciliation, outbox binding/reclaim hooks.
- Modify `tools/specgen/gen_tla_test.go` — regression guards (including the
  durable deadline model test); fixture changes only in temp directories.
- Modify `internal/actorrt/envelope.go` and `internal/actorrt/runtime.go` —
  persisted reminder deadlines, remaining-TTL helpers, outbox binding, and
  ack-time outbox reclaim.
- Mechanically regenerate `verification/tla/generated/EventJournal.tla`,
  `verification/tla/generated/WorkerTicket.tla`, and their cache entries in
  `verification/tla/generated/proofs.lock.json`.

### Planning artifacts

- Spec Kit records `specs/018-space-catalog-actor/{spec,plan,tasks}.md` are
  required process artifacts, not additional catalog production files.
- The shared prerequisite has its own records under
  `specs/018a-specgen-actorrt-prerequisite/`.

## Testing Strategy

1. `TestGeneratedGoMatchesSpec`: byte-compares `specgen.GenerateGo` output with
   `domain_iface.gen.go` and `space_catalog_actor.gen.go` on disk.
2. `TestSpaceCatalogActor_GovernanceAndSymlinkOutboxToJournal`: wires a real
   `MemHarness` `SpaceCatalogActor("global")` and `EventJournalActor("global")`
   through `relay.NewInMemoryBus`, creates `/sales`, sets `AUTOPILOT`, registers
   and unlinks a symlink, then asserts all four `AppendBatch` deliveries,
   drained outbox, epoch 5, inactive symlink epoch 2, persisted `LastUnlinked`,
   journal `EventSymlinkChanged`, and the `/general` unlink projection payload.
3. `TestSpaceCatalogActor_CoordinationMutexAndTimeoutReminder`: occupies the
   coordination lock with `op1`, verifies `op2` returns busy with `op1`,
   fires `MemHarness.FireReminder("global", "catalog-op-timeout")` to release
   and unregister the reminder, then verifies reacquisition and explicit abort.
4. `TestSpaceCatalogActor_Adversarial`:
   - `agent_create_space_denied_zero_pollution`: agent creation rejected with
     `PERMISSION_DENIED`, unchanged epoch/state, no event, no outbox.
   - `bootstrap_snapshot_seeds_root_and_general`: verifies bootstrap admin
     `PermAll` on `/` and presence of `/general`.
   - `sync_footprint_reflected_and_replaced`: verifies native mention footprint
     appears and later disappears on replacement with empty state.
   - `cold_recovery_lossless_after_deactivate`: verifies snapshot, phase/op, and
     timeout recovery across `SimulateDeactivate`.
   - `symlink_governance_stale_epoch_and_coordination_errors`: verifies
     governance/stale-epoch/coordination error paths.
   - `vault_fence_scope_and_invalid_caller`: verifies denied vault fences and
     caller-scope prechecks.
   - `hoist_redirects_symlink_and_emits_journal_event`: verifies hoist
     coordination redirects symlinks and journals `EventEntityHoisted`.
5. Specgen regression tests verify request fields unused by later stages are
   never persisted TLA state, unreferenced rich fields collapse to
   `{"__unused__"}`, and request fields referenced after a reminder/effect
   stage remain valid persisted state accepted by SANY.
6. QC regression coverage in `internal/actor/catalog/domain/logic_test.go`:
   - `TestSpaceCatalogActor_OutboxRetryPreservesOperationPayloads`: journal
     outage with two queued creates/unlinks preserves each immutable payload
     and subscriber route across retry and cold activation.
   - `TestSpaceCatalogActor_UnlinkRoutesAuthoritativeSubscriber`: omitted via
     routes to the stored link subscriber; mismatched explicit via rejects
     without state/outbox mutation.
   - `TestSpaceCatalogActor_TimeoutReminderRegistrationRecovery`: scheduler
     registration failure rolls back to IDLE and returns an error; recovery
     succeeds and busy `BeginCoordination` re-arms a missing timeout reminder.
   - `TestSpaceCatalogActor_StaleAbortDoesNotReleaseCurrentOwner`: stale
     explicit abort cannot release a newer coordinator's lock.
   - `TestSpaceCatalogActor_NonHoistCoordinationEmitsValidJournalEvent`:
     fresh and warm non-hoist finishes emit distinct valid
     `EventSpaceConfigChanged` journal batches accepted by the real journal.
   - `TestSpaceCatalogActor_StaleTimeoutCallbackDoesNotReleaseSuccessor`:
     a delayed callback from an expired owner is ignored after a successor
     acquires a fresh persisted deadline; the successor still commits and
     appends to the journal.
   - `TestSpaceCatalogActor_ExpiredExplicitFinishRejected`: an explicit
     matching commit after the persisted deadline expires returns
     `actorrt.ErrReminderExpired` with no control/outbox/journal mutation, and
     a later begin reconciles and recovers the expired lease.
   - `TestSpaceCatalogActor_RegistrationFailurePreservesConcurrentCommit`: a
     deterministic delayed scheduler failure during `BeginCoordination` is
     raced by an accepted `CREATE_SPACE /sales`; lease-fenced bounded-context
     compensation preserves the domain mutation, its outbox entry, and
     `NextOutboxSeq` while reverting the failed begin/deadline.
   - `TestSpaceCatalogActor_CanceledRegistrationRollsBackPersistedBegin`: a
     context-honoring state manager verifies that request cancellation during
     reminder registration still rolls back the durable begin via the
     independent bounded compensation context, stranding no coordinating
     lease.
   - `TestSpaceCatalogActor_StaleCompensationPreservesSuccessorReminderAck`: a
     delayed failure from op1's registration arrives after the clock expired
     its lease and op2 acquired and registered a fresh reminder; op2 state and
     its live acknowledgement survive, and the next bounded busy begin returns
     immediately without re-registration.
   - `TestSpaceCatalogActor_RegistrationOutageDoesNotBlockLiveTraffic`: with
     an acknowledged live timeout reminder and a registration outage, busy
     `BeginCoordination` returns the ordinary busy reply and independent
     `CREATE_SPACE`/`SyncFootprint` calls commit without scheduler writes.
   - `TestGeneratedSpaceCatalogTLATimeoutNeverCommits`: generated
     `SpaceCatalog.tla` matches the committed file byte-for-byte and the
     zero-request `FinishCoordination_WakeDrain` transition contains only the
     abort outcome with `(UNCHANGED outbox)` and no `Append(outbox`.

## Constraints & Gates

- Zero `sofa` coupling, zero CGo; no hand edits to `*.gen.go` or generated TLA.
- `funlen <= 80`, `gocognit <= 30`, `errorlint`, zero deadcode.
- The frozen spec's single-case `SyncFootprint` switch carries the narrow
  `//nolint:gocritic` directive required by specgen outcome-switch syntax.
- Mandatory verification results:
  - `go run ./scripts/verify-tla.go`: `SpaceCatalog` 997,978 distinct states
    (`sha256=f5f2f466c2b38be49cd10a317883f10a71a4ff48d6693cf082731a9f1867c05d`),
    `EventJournal` 15 (`sha256=a1b1c574...`), `WorkerTicket` 5,584
    (`sha256=23df21c6...`); all verified and cached.
  - `go run ./scripts/check-go-quality.go`: `ALL GATES PASSED`.
