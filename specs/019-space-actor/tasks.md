# Tasks — Slice 019 `SpaceActor`

- [x] T019-01 Relax `[SPEC005]` in `tools/specgen/validate.go` only for `SpaceActor -> SpaceActor` `SYMLINK_PROJECTION` emits; reject same-boundary emits for all other actor types.
- [x] T019-02 Add positive/negative SPEC005 tests in `tools/specgen/parser_validate_test.go` (real SpaceActor fixture + WorkerTicketActor negative).
- [x] T019-03 Create frozen `contracts/actors/space/space_spec.go` (QC repairs: durable initial retry, preserve deadline while queue non-empty, remove per-delivery LinkEpoch).
- [x] T019-04 Create frozen `internal/actor/space/types.go` with `LinkEpochs` per-link generation tracking and deep value-receiver `Clone()`.
- [x] T019-05 Generate Go/TLA artifacts via `specgen` and confirm drift; QC fixes in `gen_go.go` (cut guards, post-assignment `nextCtrl` outbox payloads, no-compensation registration failure preservation on emitting actions) and `gen_tla.go` (per-branch wake guards, wake-only entry guards, `DropWake_*` with `ENABLED`+deadline guards in `Next` only, strong fairness for wake entry/drain).
- [x] T019-06 Implement pure `internal/actor/space/domain/logic.go` (cold start, mutation, review, rollback, same-generation projection refresh, coalesced snapshot refresh, query, outbox staging).
- [x] T019-07 Add `TestGeneratedGoMatchesSpec` and TLA drift guard in `internal/actor/space/domain/logic_test.go`.
- [x] T019-08 Add three-gear review + bot rollback MemHarness test with serialized outbox `rev_epoch` assertions.
- [x] T019-09 Add projection queue drain + same-generation refresh/stale-generation fence/unlink tests.
- [x] T019-10 Add `TestSpaceActor_Adversarial` matrix plus `TestSpaceActor_ProjectionQueueRetryDurability` (initial/tail failure recovery, multi-subscriber tail), `TestSpaceActor_CoalescingDistinctLinksSameSubscriber` (QC-007), `TestSpaceActor_ReminderRegistrationFailurePreservesCommit` (QC-008), coalesced retraction payload regression, query modes, cold activation, deactivate recovery, fail-closed/rejection, UTF-8/retraction/blast-radius.
- [x] T019-11 Run `go run ./scripts/verify-tla.go` incrementally and verify `proofs.lock.json` includes `Space`.
- [x] T019-12 Run `go run ./scripts/check-go-quality.go` to green.
- [x] T019-13 Write `/.sofa/artifacts/summary.md` with required sections.
