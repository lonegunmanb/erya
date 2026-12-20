# 015 Fast Entity Graph Preview & Supernode Folding

## Summary

Materialize deterministic per-space entity adjacency in `SpaceState`, maintain per-entity space footprints in `CatalogState`, and expose `PreviewEntityGraph` for readable-only bounded 2-hop previews with supernode folding, anti-probe `restricted_refs`, and hoist/symlink advice.

## Requirements

- `AdjacencyIndex` tracks entity kinds, sorted deduplicated bidirectional edges, and readable-only degrees.
- `RebuildSpaceAdjacency` skips undefined predicates, arity mismatches, and scalar roles; expands non-scalar roles pairwise; includes active `POSSIBLY_SAME` candidate links as `$possibly_same` with `IsCandidate=true`.
- `SpaceState.Adjacency` is refreshed after governance commits, hoist, leaf split, and unlink; symlink projection invalidates it for lazy rebuild.
- `CatalogState.EntityFootprints` records `NATIVE`, `HOISTED_BASELINE`, `SYMLINK_RO`, and `SYMLINK_RW` entries via `SyncCatalogFootprint` with stale removal and idempotent resync.
- `PreviewEntityGraph` validates principal and entity ID, returns `ErrEntityNotFound` with zero side-channel when no readable footprint exists, never reads unreadable spaces, folds supernodes above threshold (default 50), clamps max hops to 2, and returns deterministic sorted nodes/edges.
- Hoist advice: `BLOCKED_BY_RESTRICTED_REFS` on restricted refs, `KEEP_LOCAL` for one readable space, `CREATE_SYMLINK` at `/` with `>=3` affected siblings, else `HOIST_TO_LCA`.
