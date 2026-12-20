# Tasks — Slice 023 Space Governance, RW Write-Through & Graph Preview API

- [x] T023-01 Create spec, plan, and tasks under `specs/023-space-governance-writethrough-and-graph-api/`.
- [x] T023-02 Extend `ActorClient` facade with space actor methods and catalog coordination RPCs.
- [x] T023-03 Export `domain.BuildHoistAncestorMutation` and reuse it from `PlanAndApplyHoist`.
- [x] T023-04 Implement `internal/server/handlers_space.go` (mutations, review, rollback, query, hoist).
- [x] T023-05 Implement `internal/server/handlers_graph.go` zero-leak preview handler.
- [x] T023-06 Wire the six routes in `internal/server/server.go` alongside s024/s025 routes.
- [x] T023-07 Harden approved RW write-through projection and unlink epoch fence with regression tests.
- [x] T023-08 Write `internal/server/space_api_test.go` (four-numbers governance over HTTP, RW direct routing, preview zero-leak/latency, adversarial matrix).
- [x] T023-09 Run `go test -race -count=1 ./internal/server/...` and fix failures.
- [x] T023-10 Run `ERYA_TLC_RUNTIME=java go run ./scripts/check-go-quality.go` and fix all gate findings.
- [x] T023-11 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and `## Rerun & Compat Tests`.
- [x] T023-12 QC-001: persist validated RW link notify metadata on pending revisions, carry it into `ReviewPending`, enqueue approved projections through the normal actor outbox (`ReviewApprovedWithProj`), and cover the full HTTP review-and-projection flow.
- [x] T023-13 QC-002: make post-BeginCoordination hoist commit and catalog finish use a bounded client-cancellation-independent context with durable retry/recovery for ambiguous `FinishCoordination` outcomes, and add cancellation/ambiguous-response regression tests.
- [x] T023-14 QC-003: carry hoist source provenance across the actor boundary via `ApplyMutationReq.FromSpace`, persist it on pending revisions, return it in the 202 response, and assert it via raw-state reads.
- [x] T023-15 QC-005: correct summary wiring wording (catalog snapshot read plus local `domain.ResolveWriteThroughTarget` preflight) and rerun `ERYA_TLC_RUNTIME=java go run ./scripts/check-go-quality.go` (all gates passed).
- [x] T023-16 QC-006: persist hoist completion intent (`hoist_op_id`, old/new host paths, old entity, new global anchor) on queued pending revisions across the actor boundary; on approved review durably run bounded `BeginCoordination` + `finishHoistDurably` to redirect existing symlinks, while rejected reviews leave links unchanged; add HTTP approval-redirect and rejection-noop regression tests.
- [x] T023-17 QC-007: carry `via_symlink_link_id` + `expected_link_epoch` on host `ApplyMutationReq`; reject mutations at the host commit boundary when the host link tombstone/epoch fence shows unlink; synchronously install host unlink tombstones from the catalog unlink handler under a bounded client-independent context; add an in-flight unlink HTTP regression test and rerun the Java-TLC quality gate.
