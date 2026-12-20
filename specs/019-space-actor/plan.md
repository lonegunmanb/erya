# Implementation Plan — Slice 019 `SpaceActor`

## 1. Spec-First Contract

1. Update `tools/specgen/validate.go` `validateEmits` so `SPEC005` allows `SYMLINK_PROJECTION` emit only when sender and target are both `SpaceActor`; reject same-boundary self-type emits for all other actor types.
2. Add regression tests in `tools/specgen/parser_validate_test.go` with a real `SpaceActor` positive fixture and a same-boundary `WorkerTicketActor` negative fixture.
3. Fix generator defects in `tools/specgen/gen_go.go` (guard reminder deadline and registration updates under their cut conditions; emit post-assignment `nextCtrl` values in staged payloads; preserve committed state/outbox/queue/deadline when reminder registration fails on emitting actions) and `tools/specgen/gen_tla.go` (per-branch wake guards so committed projection-enqueue branches stay reachable during wake coalescing; wake entries require a delivered wake; non-fair `DropWake_*` models lost wakes only while the consumer is enabled and a durable retry deadline exists; wake entry/drain actions use strong fairness so dropped wakes recover through elapsed/fired reminders).
4. Create/update `contracts/actors/space/space_spec.go`: persist `space-proj-retry` at initial projection enqueue, preserve deadline while queue non-empty, remove per-delivery `LinkEpoch` increment, keep `DispatchProjection` single-flight queue drain, remove per-via `BranchRequire` dedup so one queue entry can represent each dirty link for a subscriber, and preserve committed state/outbox/queue/deadline when reminder registration fails.
5. Create/update `internal/actor/space/types.go` with `SpaceDomain.LinkEpochs` persisted per-link observed catalog generation and deep value-receiver `Clone()`.
6. Generate `internal/actor/space/domain_iface.gen.go`, `internal/actor/space/space_actor.gen.go`, `verification/tla/generated/Space.tla`, and `verification/tla/generated/Space.cfg` via `specgen`.

## 2. Pure Domain Logic

Implement hookspurity-clean `Logic struct{}` in `internal/actor/space/domain/logic.go`:

- **Cold activation**: empty `State.SpacePath` initializes via `domain.NewSpaceState`.
- **Effective evaluation snapshots**: helper computes effective ontology/baseline/ledger snapshot before/after mutations using Stage 2 APIs.
- **DecideApplyMutation**: applies mutation, computes cognitive events, handles review queue vs commit vs rejection, builds filtered symlink projection payload, refreshes only the matching `PendingProjections[via][linkID]` snapshot on every relevant committed write (preserving distinct links for the same subscriber while refreshing same-link retractions/corrections), and returns `MutCommittedWithProj` whenever queued via entries do not yet cover all dirty links for that subscriber.
- **DecideReviewPending**: approves/rejects pending revisions, computes events, maps denied errors to `ReviewDenied`.
- **DecideRollbackBot**: performs bot batch rollback, emits `EventBotBatchRolledBack` + change events, returns Done/NoOp/Denied.
- **DecideReceiveProjection**: fences epochs against persisted `LinkEpochs[LinkID]` (not delivery count), accepts repeated same-generation refreshes, persists newer generations including unlink, applies projections or clears/reconciles/rebuilds adjacency, returns flagged receipts.
- **QuerySpace**: lock-free read-only snapshot/diff/replay/raw-state modes with fail-closed unknown kind and nil candidate rule.
- **Outbox payload staging**: keep staged events/projections in `LastEvents` and nested `PendingProjections[via][linkID]` for slice 021 `SpaceOutboxTransformer` assembly.

## 3. Tests & Adversarial Matrix

- `TestGeneratedGoMatchesSpec` byte comparison plus TLA model drift comparison.
- `TestSpaceActor_ThreeGearModesReviewAndBotRollback`: `MemHarness` wiring with real domain engine, `REVIEW_REQUIRED` queue, human annotated approval, `AUTOPILOT` bad mutation, bot rollback preserving human revision, flagged receipt.
- `TestSpaceActor_ProjectionQueueDrainAndStaleEpochFence`: host write/wake self dispatch, `SYMLINK_PROJECTION` outbox, subscriber repeated same-generation receives, generation change/stale rejection, unlink cleanup.
- `TestSpaceActor_ProjectionQueueRetryDurability`: initial enqueue persists `space-proj-retry`; transient dispatch failure with deactivation recovers via scheduled reminder; multi-subscriber tail preserves reminder/deadline across failure and drains. `TestSpaceActor_CoalescingDistinctLinksSameSubscriber` and `TestSpaceActor_ReminderRegistrationFailurePreservesCommit` cover QC-007/QC-008.
- `TestSpaceActor_OutboxRevisionEpochs`: serialized journal/catalog payload `rev_epoch` matches committed state on commit, projection commit, approval, and rollback.
- `TestSpaceActor_Adversarial`: all 4 query modes, cold activation, `SimulateDeactivate` recovery, rejection zero-pollution, branch contract safety, encoding/UTF-8, out-of-order/stale epochs, coalesced retraction payload refresh, retraction blast radius.

## 4. Verification Gates

1. `go run ./tools/specgen/cmd/specgen --spec contracts/actors/space/space_spec.go --go-out internal/actor/space --tla-out verification/tla/generated`
2. `go run ./scripts/verify-tla.go` (incremental `proofs.lock.json`, never `--force` by default)
3. `go run ./scripts/check-go-quality.go`
4. Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and `## Rerun & Compat Tests`.
