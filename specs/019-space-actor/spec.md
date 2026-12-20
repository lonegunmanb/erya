# Slice 019 — `SpaceActor(space_path)`: Space Evidence Ledger, Review/Rollback, Symlink Projection & Lock-Free Queries

## Summary

Implement `SpaceActor(space_path)`, the per-space serial write and local reasoning actor in Stage 3 L2. It wraps the Stage 2 `SpaceState`/governance/symlink/event/replay domain kernel behind a spec-generated, TLA+-verified Dapr Actor contract.

## Functional Requirements

- **FR-019-01 Actor Spec**: `contracts/actors/space/space_spec.go` defines `SpaceActor` with `SpaceCtrl` (`RevisionEpoch`, `ProjectionQueue`), persisted per-link observed generations in `SpaceDomain.LinkEpochs`, `SPACE_TO_JOURNAL` boundary, `space-outbox-ack` reminder, and frozen RPC/query actions.
- **FR-019-02 Mutation**: `ApplyMutation` runs `domain.ApplySpaceMutation`, derives `domain.DiffCognitiveEvents`, and returns:
  - committed: increments `RevisionEpoch`, emits serialized `rev_epoch` matching the post-increment value through `SPACE_TO_JOURNAL` (`AppendBatch`) and `SPACE_TO_CATALOG` (`SyncFootprint`);
  - committed with symlink projection: queues one `req.NotifyViaSpace` entry per dirty pending link, refreshes only `PendingProjections[via][linkID]` on each relevant write (so same-link corrections/retractions refresh while distinct links for one subscriber are preserved), persists `space-proj-retry`/deadline at initial enqueue, and wakes `DispatchProjection`;
  - queued for review: emits journal `pending` event only;
  - rejected: returns `Accepted:false` and `ErrorCode` with zero state/outbox pollution.
- **FR-019-03 Review**: `ReviewPending` delegates to `domain.ReviewPendingRevision`; human annotated approval emits journal/catalog events with post-increment `rev_epoch`; rejection emits only `EventPendingReviewed`.
- **FR-019-04 Bot Rollback**: `RollbackBotBatch` delegates to `domain.RollbackAgentBatch`, emits `EventBotBatchRolledBack` plus change events and footprint sync with post-increment `rev_epoch`, and keeps human-approved revisions by default.
- **FR-019-05 Projection Queue**: `DispatchProjection` is single-flight, drains one `viaSpace` per turn, emits `SYMLINK_PROJECTION` to `SpaceActor(viaSpace).ReceiveProjection`, preserves the initially persisted `space-proj-retry` reminder/deadline while the queue is non-empty, cancels it when empty, and keeps committed ledger/control/outbox/queue/deadline when reminder registration transiently fails so the retry remains recoverable.
- **FR-019-06 Projection Receipt**: `ReceiveProjection` fences against persisted per-link catalog generation (`LinkEpochs`) independently of delivery count, accepting repeated same-generation refreshes and rejecting older generations with `StaleEpoch:true`; unlink clears projection, records generation, re-evaluates and reconciles inquiries/receipts, returning flagged receipt IDs; refresh updates `SymlinkProjections`/`Adjacency`.
- **FR-019-07 Query**: `QuerySpace` supports `EVAL_SNAPSHOT`, `REVISION_DIFF`, `REPLAY_RULE`, `RAW_STATE` read-only modes and fails closed on unknown/invalid input.
- **FR-019-08 Cold Activation**: Empty `SpaceDomain.State` bootstraps via `domain.NewSpaceState`; all invalid requests fail closed without partial state.
- **FR-019-09 Generator**: `[SPEC005]` permits `SYMLINK_PROJECTION` cross-instance emit only from `SpaceActor` to `SpaceActor`, and rejects same-boundary self-type emits for all other actor types; `gen_go.go` guards reminder deadline cuts and uses post-assignment control fields in Emit payloads; `gen_tla.go` guards RPC wake variables per branch so callback-free committed mutations remain reachable during wake coalescing, requires a delivered wake for wake entries, emits non-fair `DropWake_*` environment actions only when the consumer is enabled and a durable retry deadline exists, and applies strong fairness to wake entry/drain actions so dropped wakes recover via elapsed/fired reminders.

## Non-Functional & Safety Requirements

- Zero `sofa` imports, zero CGo.
- Pure domain logic under `internal/actor/space/domain` passes `tools/hookspurity`, `funlen<=80`, `gocognit<=30`.
- Generated Go/TLA files are only produced by `specgen`; `TestGeneratedGoMatchesSpec` guards byte drift.
- TLA+ model proves `ProjectionRequiresCommittedRevision` and liveness `ProjectionQueueDrains`.

## Acceptance

- Required tests pass:
  - `TestGeneratedGoMatchesSpec`
  - `TestSpaceActor_ThreeGearModesReviewAndBotRollback`
  - `TestSpaceActor_ProjectionQueueDrainAndStaleEpochFence`
  - `TestSpaceActor_ProjectionQueueRetryDurability`
  - `TestSpaceActor_OutboxRevisionEpochs`
  - `TestSpaceActor_Adversarial` (including same-generation projection refreshes, stale generation rejection, unlink generation update, coalesced retraction payload refresh, distinct-link/same-subscriber preservation, reminder registration failure preserving commit, and initial/tail retry durability)
- `go run ./scripts/verify-tla.go` passes and updates `proofs.lock.json` incrementally.
- `go run ./scripts/check-go-quality.go` reports `ALL GATES PASSED`.
