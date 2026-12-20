# Plan — 014 Upward Hoist, Leaf Split & Symlinks

## Production files
- Modify `internal/domain/errors.go`: add slice 014 sentinels.
- Modify `internal/domain/catalog.go`: add `CatalogState.Symlinks` and deep-clone support.
- Create `internal/domain/hoist.go`: `HoistRequest`, `HoistOutcome`, `PlanAndApplyHoist`,
  `BuildChildBaselineSnapshot`.
- Create `internal/domain/leaf_split.go`: `LeafSplitPlan`, `SplitLeafSpace`.
- Create `internal/domain/symlink.go`: `SymlinkDef`, symlink link/unlink/projection helpers.

## Constraints
- Value receivers only in `internal/domain`; no package-level mutable state or regex.
- Pure imports only; funlen<=80, gocognit<=30; zero deadcode.
- Red-first tests in `internal/domain/space_flow_test.go` (`package domain_test`).
