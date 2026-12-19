# Implementation Plan: Slice 012 Mangle+Provenance Evaluator and Blast Radius

**Feature**: `012-mangle-provenance-evaluator-and-blast-radius`

## Architecture

- Pure deterministic functions in package `domain` (no pointer-receiver methods, no package-level mutable
  vars/regexes, no forbidden imports, no wall-clock/random calls).
- `belief.go`: frozen value types plus `CanonicalFactKey`.
- `evaluator.go`: five-stage pipeline — mention/claim EDB collection, mangle-go stratified evaluation with
  `provenance.MemoryRecorder`, recursive proof-root folding, tombstone-free historical ghost pass, and
  snapshot assembly; plus `QueryFactStatus` and `ReconcileInquiriesAndReceipts`.
- `replay.go`: candidate rule validation, cloned effective ontology, baseline/candidate snapshots at the
  masked time cut, deterministic diff and fire counting.
- `evaluator_test.go` (`domain_test`): end-to-end story, diamond folding, masked replay, and a consolidated
  5-axis adversarial matrix.

## Risk Controls

- Cycle-safe recursion uses `onStack` fallback to EDB roots and memoization; events are deduplicated by
  signature and capped by `MaxProofsPerGoal`; depth is capped by `MaxProofDepth`.
- `RuleDef.ID` mapping handles both parsed and `analysis.RewriteClause`-rewritten clause text because
  mangle-go provenance rule identifiers are content hashes.
- Created-fact limit errors from mangle-go wrap `ErrEvalFactLimitExceeded`.
- UTF-8 arguments are reconstructed via `ast.Constant.StringValue()` never `atom.String()`.
