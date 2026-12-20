# 015 Tasks

- [x] Add isolated `ErrEntityNotFound` sentinel in `internal/domain/errors_graph.go`.
- [x] Extend `CatalogState` with cloned `EntityFootprints` and `SpaceState` with cloned `Adjacency`.
- [x] Implement `AdjacencyIndex`, `RebuildSpaceAdjacency`, and `SyncCatalogFootprint`.
- [x] Refresh adjacency in governance finalization, hoist, leaf split, and symlink unlink; invalidate on symlink projection.
- [x] Implement `PreviewEntityGraph` with readable-only BFS, supernode folding, deterministic ordering, and hoist advice.
- [x] Add red-first tests for supernode latency, restricted refs/zero side channel, LCA/symlink advisor, and adversarial matrix.
- [x] Run `go test -race -count=1 ./internal/domain/...` and `golangci-lint run ./internal/domain/...`.
