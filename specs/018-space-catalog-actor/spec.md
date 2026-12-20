# Spec — 018 SpaceCatalogActor("global")

## Overview

Slice 018 implements the model-first `SpaceCatalogActor("global")`: the single
serial authority for `erya`'s global catalog tree, dual-principal permissions,
symlink table, cross-space entity footprints, and two-phase hoist/split
coordination lock. Successful catalog commands publish `SPACE_TO_JOURNAL`
outbox messages consumed by the real `EventJournalActor("global")`, and symlink
unlinks additionally emit `CATALOG_TO_SPACE` projection-revocation messages.

## Archived Contract

- Frozen actor specification: `contracts/actors/catalog/space_catalog_spec.go`
  (package `catalog`, matching the block frozen in
  `docs/stage3/018-space-catalog-actor.md`, gofmt-normalized plus the narrow
  `//nolint:gocritic` directive required for the specgen outcome switch).
- Actor metadata: `name=SpaceCatalog`, `actor_type=SpaceCatalogActor`,
  `ctrl=CatalogCtrl`, `domain_state=CatalogDomain`,
  `boundary=SPACE_TO_JOURNAL`, `ack_reminder=catalog-outbox-ack`.
- Bounded TLA+ domains: `Spaces={"/general","/sales"}`, `Ops={"op1","op2"}`,
  `MaxEpoch=3`, `MaxOutbox=4`.
- Control state (`CatalogCtrl`): `Phase` (default `"IDLE"`), `InFlightOp`
  (default `"none"`), `Epoch` (default `1`).
- RPCs:
  - `ApplyCatalogCommand(CatalogCommandReq) CatalogCommandResp` — serial
    governance mutations (`CREATE_SPACE`, `SET_AGENT_MODE`,
    `SET_VAULT_FENCE`, `GRANT_PERMISSION`, `SET_AGENT_CEILING`,
    `REGISTER_SYMLINK`, `UNLINK_SYMLINK`).
  - `SyncFootprint(SyncFootprintReq) SyncFootprintResp` — refresh cross-space
    entity footprints from a space's state.
  - `BeginCoordination(BeginCoordReq) BeginCoordResp` — acquire the hoist/split
    mutex and schedule `catalog-op-timeout`.
  - `FinishCoordination(FinishCoordReq) FinishCoordResp` — commit with symlink
    redirect or abort, cancel `catalog-op-timeout`.
  - `GetCatalogSnapshot(GetCatalogReq) GetCatalogResp` — read-only snapshot,
    allowed search scope, and optional write-through target precheck.
- Safety invariants:
  - `NoIdleWithInFlightOp`: `Phase == "IDLE"` implies `InFlightOp == "none"`.
- Liveness:
  - `CoordinatingEventuallyResolves`: `Phase == "COORDINATING"` eventually
    reaches `Phase == "IDLE"` (no permanent catalog coordination deadlock).

## Functional Requirements

- **FR-018-1 (Bootstrap Seed):** On first activation with a zero
  `CatalogDomain`, the adapter seeds `domain.NewBootstrapCatalogState` with
  `BootstrapAdminUserID` (default `"user:admin"`), creating `/` and `/general`
  with admin grants.
- **FR-018-2 (Serial Governance Commands):** `ApplyCatalogCommand` delegates
  each command kind to Stage 2 `domain.CreateSpace`, `SetSpaceAgentMode`,
  `SetVaultFence`, `GrantPermission`, `SetAgentCeiling`, or `RegisterSymlink`.
  Human governance authorization, permission checks, path normalization, and
  validation are enforced by those domain functions.
- **FR-018-3 (Unlink Semantics):** `UNLINK_SYMLINK` requires a governance-
  authorized caller with `PermGovern` on the host/via space, resolves the
  stored link by `LinkID`, reconciles any supplied `ViaSpacePath` against the
  stored link's authoritative subscriber (rejecting mismatches before commit),
  marks the symlink inactive, increments its `Epoch`, records `LastUnlinked`
  and a `EventSymlinkChanged` cognitive event, and returns `COMMITTED_UNLINK`
  so the actor emits both `SPACE_TO_JOURNAL` and `CATALOG_TO_SPACE` outbox
  messages routed to the stored subscriber.
- **FR-018-4 (Fail-Closed Command Rejection):** Invalid or unauthorized
  commands do not return an adapter error (avoiding relay retry storms); they
  return `CmdRejected` with `Accepted=false`, mapped `ErrorCode`
  (`PERMISSION_DENIED`, `NOT_FOUND`, `INVALID_SPACE_PATH`, `STALE_EPOCH`,
  `INVALID_INPUT`), current `Epoch`, and zero catalog/control/outbox mutation.
- **FR-018-5 (Journal Outbox):** Successful commands advance control `Epoch`
  and stage `SPACE_TO_JOURNAL` `AppendBatch` outbox envelopes carrying the
  generated `MessageID` and single `CognitiveEvent`. `LastUnlinked` is cleared
  on non-unlink commits. Every successful coordination commit, including
  non-hoist leaf splits, stages an operation-specific valid
  `EventSpaceConfigChanged` event; no empty/placeholder event is emitted.
- **FR-018-6 (Outbox Payload Transformer):** Pure
  `BuildCatalogOutboxTransformer()` returns a `TransformOutgoing` callback that
  replays the immutable complete payload persisted in `OutboxHistory` for each
  staged message sequence, preserving the original `AppendBatch` event and
  `ReceiveProjection` target/payload across retries and cold activation
  without editing generated actor code. The projection payload carries unlink
  details (`space_path`, `link_id`, `epoch`, `unlinked=true`).
- **FR-018-7 (Footprint Sync):** `SyncFootprint` normalizes the supplied space
  path and delegates to `domain.SyncCatalogFootprint`, replacing that space's
  native mention footprints so removed mentions disappear and snapshots reflect
  updates immediately.
- **FR-018-8 (Coordination Mutex & Timeout):** `BeginCoordination` starts only
  from `IDLE`/`none` with a non-empty non-`"none"` `OpID`, schedules the
  `catalog-op-timeout` reminder, and returns `Started=false` with the current
  in-flight op while coordinating without any scheduler write (restoring the
  frozen blueprint's busy early return, so a registration outage cannot
  interrupt contention replies). If reminder registration fails after a
  persisted start, the actor compensates under a bounded context independent
  of request cancellation, fenced to the lease and control fields created by
  that begin: it reverts only the assigned begin fields/deadline when the
  current envelope is still that lease, preserving concurrent committed
  domain mutations, outbox history, and `NextOutboxSeq`, then returns the
  registration error. Reconciliation tracks acknowledged live reminders:
  an already-registered deadline is not re-scheduled, and repair of a
  genuinely missing future timeout uses only the remaining TTL and never
  rejects independent catalog commands or footprint intake during a
  scheduler outage. Timeout delivery (`FinishCoordination` with zero `OpID`)
  or a matching explicit `Abort=true` before the persisted deadline releases
  the lock and cancels the reminder; an explicit abort with a stale `OpID`
  fails closed with `ErrStaleSymlinkEpoch` without releasing the current
  owner. A stale timeout dispatch delivered after a successor has acquired a
  fresh persisted deadline is ignored without changing state, and an explicit
  `FinishCoordination` after the persisted deadline expires fails closed with
  `actorrt.ErrReminderExpired` without committing or publishing to the
  journal (a later reconciliation entry or new begin recovers the expired
  lease).
- **FR-018-9 (Hoist Commit):** A matching non-abort `FinishCoordination` with
  `NewHostPath` applies `domain.RedirectSymlinksAfterHoist`, records an
  `EventEntityHoisted` event, emits the `SPACE_TO_JOURNAL` op event, and
  releases the coordination lock without incrementing catalog `Epoch`.
- **FR-018-10 (Read-Only Snapshot):** `GetCatalogSnapshot` returns a deep-cloned
  catalog, optional `AllowedSearchScope` prefixes/denied vault fences for a
  supplied caller, and optional `ResolveWriteThroughTarget` precheck result for
  a supplied link ID/epoch.
- **FR-018-11 (Pure Domain Adapter):** `internal/actor/catalog/domain.Logic`
  implements `catalog.CatalogDomainLogic`, holds only read-only scalar
  `BootstrapAdminUserID`, reuses Stage 2 domain semantics, and passes
  `tools/hookspurity` (`HP001`–`HP005`).
- **FR-018-12 (Restart Durability):** `MemHarness.SimulateDeactivate("global")`
  preserves catalog state, control phase/in-flight op/epoch, reminders, and
  draft coordination, allowing timeout recovery after reactivation.
- **FR-018-13 (TLA+ State Explosion Guard & Live Request Lifetimes):**
  `tools/specgen` models request fields as per-transition input binders rather
  than persisted ghost state and collapses unreferenced rich request fields to
  an opaque singleton domain, so bounded models remain tractable without
  weakening contract bounds. Request fields still referenced by later staged
  transitions are retained as persisted state until the action completes, so
  staged guards generate valid TLA+ accepted by SANY.
- **FR-018-16 (Modeled Reminder Failure Rollback):** Generated reminder
  scheduling persists a rollback snapshot, compensates with a bounded context
  that survives request cancellation, and lease-fences the reversion to the
  begin that armed it, preserving later committed domain/outbox state and
  sequence before returning the registration error. Cleanup of the scheduler
  acknowledgement is fenced to the failed registration's own persisted deadline
  so a delayed failure can never erase a successor lease's live reminder
  marker. The TLA+ model constrains
  the reminder wake-drain transition to the zero-value request's abort outcome
  so a timeout firing can only release the lock and never appends a journal
  message.
- **FR-018-17 (Deadline Fencing & Model Alignment):** Reminder callbacks are
  fenced under the actor turn lock against the persisted deadline: a callback
  for a future/absent deadline is ignored as stale, while the reminder action
  is allowed only once the persisted deadline has expired. `SpaceCatalog.tla`
  models `FinishCoordination_RPC` disabled while
  `deadline_catalog_op_timeout = "expired"` and keeps `FireReminder`
  expiry-gated, aligning the formal model with runtime timeout and expiry
  behavior. Zero-request wake-drain branches are pruned against the bound
  request values, so the formal timeout path contains no `AppendBatch`
  transition.

## Scope Reconciliation

The catalog delivery owns exactly the blueprint's 9-file manifest. Shared
infrastructure changes required by catalog behavior—`tools/specgen/gen_go.go`,
`tools/specgen/gen_tla.go`, `tools/specgen/gen_tla_test.go`,
`internal/actorrt/envelope.go`, `internal/actorrt/runtime.go`, and the
mechanically regenerated `EventJournal.tla`/`WorkerTicket.tla` plus their
`proofs.lock.json` entries—are **not** authorized by this slice. They are
isolated and separately authorized in the independent prerequisite
`specs/018a-specgen-actorrt-prerequisite/` (eight-path manifest and standalone
scope-authorization record), which is applied and verified first.
`tools/specgen/testdata/worker_ticket_spec.go` remains unchanged.
- **FR-018-14 (Generation & Drift Disciplines):** Generated Go/TLA files are
  produced only by `tools/specgen`; `TestGeneratedGoMatchesSpec` byte-compares
  generated Go on disk. TLA+ is verified incrementally through
  `scripts/verify-tla.go` with `proofs.lock.json`.
- **FR-018-15 (Formal Verification):** `SpaceCatalog.tla` verifies under TLC
  with its invariant and liveness property and is recorded in
  `proofs.lock.json`.

## Non-Goals

- No REST, WebSocket, CLI, MCP server, or WebUI wiring in this slice.
- No duplicate catalog governance semantics outside `internal/domain`.
- No `github.com/lonegunmanb/sofa/...` imports and no CGo.
- No hand edits to `*.gen.go` or generated TLA files.

## Acceptance Criteria

1. `go test -race -count=1 ./internal/actor/catalog/...` passes, including
   `TestGeneratedGoMatchesSpec`,
   `TestSpaceCatalogActor_GovernanceAndSymlinkOutboxToJournal`,
   `TestSpaceCatalogActor_CoordinationMutexAndTimeoutReminder`,
   `TestSpaceCatalogActor_Adversarial`, and the QC regression tests for
   immutable outbox payload retry, authoritative unlink routing, timeout
   registration recovery, delayed registration failure preserving concurrent
   committed state/outbox, canceled registration rollback, live-reminder
   outage resilience, stale delayed registration failure preserving a
   successor's live reminder acknowledgement, stale explicit abort, non-hoist
   journal events, and `TestGeneratedSpaceCatalogTLATimeoutNeverCommits`.
2. `go run ./scripts/verify-tla.go` verifies `SpaceCatalog`, `EventJournal`, and
   `WorkerTicket` and updates the incremental lock cache.
3. `go run ./scripts/check-go-quality.go` reports `ALL GATES PASSED`.
