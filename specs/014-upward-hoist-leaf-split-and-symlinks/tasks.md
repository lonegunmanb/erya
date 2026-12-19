# Tasks — 014 Upward Hoist, Leaf Split & Symlinks

- [x] Add slice 014 error sentinels and CatalogState.Symlinks cloning.
- [x] Implement hoist.go with monotonic upward guard, selective sanitized hoist,
      pending-review handling, and child baseline snapshot rebuilding.
- [x] Implement leaf_split.go with split validation, tombstone-preserving transfer,
      fail-closed evidence dependency and destination-collision checks, and NextSeq
      watermark advancement.
- [x] Implement symlink.go with link/unlink, epoch guard, write-through, projections.
- [x] Add red-first domain tests covering hoist, leaf split, symlink and adversarial matrix.
- [x] Run targeted tests, lint, hookspurity, vet and deadcode checks.
