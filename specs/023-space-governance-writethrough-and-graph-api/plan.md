# Plan — Slice 023: Space Governance Write-Through & Graph API

## Approach

1. Export `domain.BuildHoistAncestorMutation` from `internal/domain/hoist.go`,
   reusing the existing hoist mutation construction logic so L3 can apply the
   ancestor baseline mutation through `SpaceActor(ancestor)`.
2. Extend `internal/server/facade.go` with typed actor methods:
   `BeginCoordination`, `FinishCoordination`, `ApplySpaceMutation`,
   `ReviewPending`, `RollbackBotBatch`, `QuerySpace`, and catalog-driven
   `CollectAncestorOntologies`.
3. Add `internal/server/handlers_space.go` implementing the five space
   governance handlers with short helper functions (`funlen <= 80`).
4. Add `internal/server/handlers_graph.go` implementing zero-leak entity graph
   preview: catalog footprint read, caller-readable filtering, `404` on zero
   readable spaces, then `RAW_STATE` fetch for readable spaces only.
5. Register the six routes in `internal/server/server.go`.
6. Add red-first `internal/server/space_api_test.go` covering the four-act
   Wikipedia governance loop, RW write-through projection, and the 5-axis
   adversarial matrix.

## Safety & Lint

- Use `context` on every actor invocation; close all response bodies in tests.
- Keep all handlers free of direct `MemCluster`/`DaprActorHost` dependencies.
- Map typed domain errors to stable status codes before/after actor calls.
- Validate with `go test -race -count=1 ./internal/server/...` and
  `go run ./scripts/check-go-quality.go`.
