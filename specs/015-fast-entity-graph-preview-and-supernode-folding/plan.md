# 015 Implementation Plan

## Approach

1. Add isolated `errors_graph.go` sentinel `ErrEntityNotFound` without touching `errors.go`.
2. Extend `CatalogState` with cloned `EntityFootprints` and `SpaceState` with cloned `Adjacency`.
3. Implement `adjacency.go` for deterministic `RebuildSpaceAdjacency`, `AdjacencyIndex.Clone`, and `SyncCatalogFootprint`.
4. Wire adjacency refresh into `governance.go` (`finalizeSpaceEvaluation`), `hoist.go`, `leaf_split.go`, and `symlink.go`.
5. Implement `graph_preview.go` with bounded readable-space BFS, supernode folding, deterministic ordering, and LCA/symlink recommendation.
6. Add `graph_preview_test.go` covering 10,000-edge hub latency, anti-probe restricted refs, LCA/symlink advice, and the adversarial matrix.
