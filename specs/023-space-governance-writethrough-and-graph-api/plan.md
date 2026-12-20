# Plan — Slice 023

1. Extend `internal/server/facade.go` with space actor methods
   (`ApplySpaceMutation`, `ReviewPending`, `RollbackBotBatch`, `QuerySpace`),
   catalog coordination (`BeginCoordination`, `FinishCoordination`), and
   ancestor ontology collection.
2. Export `domain.BuildHoistAncestorMutation` in `internal/domain/hoist.go`
   reusing validation/identity resolution from `PlanAndApplyHoist`.
3. Implement `internal/server/handlers_space.go` and
   `internal/server/handlers_graph.go`, keeping functions within lint limits.
4. Wire all six routes in `internal/server/server.go` alongside Slice 024/025
   routes; no new dependencies and zero CGo.
5. Harden write-through resolution/projection for approved RW links and unlink
   epoch fencing in `internal/domain` / `internal/actor/space` if gaps are
   confirmed by tests.
6. Add adversarial, two-phase, direct-routing, zero-leak, and latency tests in
   `internal/server/space_api_test.go`.
7. Run targeted tests and `ERYA_TLC_RUNTIME=java go run ./scripts/check-go-quality.go`.
