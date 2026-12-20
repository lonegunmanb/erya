# Tasks — Slice 023 Space Governance, RW Write-Through & Graph Preview API

- [x] T023-01 Write spec, plan, and tasks under
      `specs/023-space-governance-writethrough-and-graph-api/`.
- [x] T023-02 Export `BuildHoistAncestorMutation` and shared hoist mutation preparation in
      `internal/domain/hoist.go` without changing `PlanAndApplyHoist` behavior.
- [x] T023-03 Extend `internal/server/facade.go` with `BeginCoordination`,
      `FinishCoordination`, `ApplySpaceMutation`, `ReviewPending`, `RollbackBotBatch`,
      `QuerySpace`, and `CollectAncestorOntologies` over `relay.ActorInvoker`.
- [x] T023-04 Implement `internal/server/handlers_space.go` five space endpoints with RW
      direct-host routing, active-link notification, human-only review/rollback, query read
      permission pre-check, and two-phase hoist coordination.
- [x] T023-05 Implement `internal/server/handlers_graph.go` entity preview with readable
      footprint filtering and zero-leak `404 ENTITY_NOT_FOUND`.
- [x] T023-06 Wire all six `/api/v1/...` routes in `internal/server/server.go`.
- [x] T023-07 Add `internal/server/space_api_test.go` covering four-numbers governance HTTP
      workflow, RW symlink write-through/preview zero leakage, upward hoist + symlink
      redirect, and the consolidated `TestSpaceAPI_Adversarial` matrix.
- [x] T023-08 Verify targeted tests: `go test -count=1 -race ./internal/server/...`.
- [x] T023-09 Run full `go run ./scripts/check-go-quality.go` and fix all lint/deadcode/test
      findings.
- [x] T023-10 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and
      `## Rerun & Compat Tests`.
- [x] T023-11 Harden hoist coordination: idempotent `FinishCoordination` retry/reconcile
      and no abort once ancestor commit succeeds, with fault-injection HTTP tests.
- [x] T023-12 Resolve QC-001..QC-007 blockers: durable queued hoist provenance and
      approval-time redirect, review/rollback projection refresh, authoritative link-epoch
      fencing at host commit, hoist operation reconciliation across RPC/lease failures,
      restricted-footprint hoist governance, fenced-sibling-safe preview recommendation,
      compact preview state path for the <5ms target, plus QC-008/009 cleanup and
      adversarial regression tests.
