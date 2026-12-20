# Feature 014 — Upward Hoist, Leaf Split & Symlinks

## Summary
Stage 2 Slice 014 adds governed upward hoisting of child evidence into an ancestor space,
leaf-space splitting without resurrecting tombstoned targets, and RO/RW write-through
symlinks with desensitized projections and epoch guards.

## Requirements
- Hoist: monotonic upward only; reject demotion; selectively copy selected attributes;
  sanitize private excerpts into summary-only observations; agents in REVIEW_REQUIRED
  parents queue pending revisions and leave child untouched.
- Leaf split: split a leaf space across target spaces; catalog leaf and nearest common
  ancestor validation applies; tombstoned claims/observations travel with their targets
  and must not resurrect; destination ID and sequence collisions fail closed; cross-
  destination observation citations or mention-link support dependencies fail closed
  rather than creating independent mutable copies or bypassing vault boundaries;
  unresolved references cannot bind unrelated destination rows; retraction tombstone
  history stays resolvable in each receiving destination ledger; NextSeq advances past
  every migrated sequence; invalid split plans fail closed.
- Symlinks: host-backed symlink definitions with ALLOWED predicates, host/guest scope,
  read-only versus write-through mode; unlink retracts projections; epoch mismatch fails
  with ErrStaleSymlinkEpoch; READ_ONLY writes fail with ErrSymlinkReadOnly; nesting
  C->B->A is rejected; host hoist auto-dissolves child symlinks.
