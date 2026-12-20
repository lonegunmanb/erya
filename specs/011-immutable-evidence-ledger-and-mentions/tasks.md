# Tasks: Immutable Evidence Ledger, 2P-Set Retraction Forest, Root Folding and Reversible Mentions

**Feature**: `011-immutable-evidence-ledger-and-mentions`

## Spec-First

- [x] T001 Create `specs/011-immutable-evidence-ledger-and-mentions/spec.md`, `plan.md`, `tasks.md` before production code.

## Red-First Tests

- [x] T002 Create failing `internal/domain/ledger_test.go` covering required cases and consolidated `TestEvidenceLedger_Adversarial`.

## Production Implementation

- [x] T003 Add evidence sentinels in `internal/domain/errors_evidence.go` (isolated from `errors.go`).
- [x] T004 Implement frozen evidence value types and direct `s010` `EffectiveOntology` validation in `internal/domain/evidence.go`.
- [x] T005 Implement `SpaceLedger` clone, append mutators, idempotency/tamper, active-set queries, recursive tombstone forest, and BFS `ResolveIndependentRoots` in `internal/domain/ledger.go`.
- [x] T006 Implement deterministic union-find `ResolveCanonicalMentions` with `CANNOT_LINK`/anchor fail-closed conflicts in `internal/domain/mentions.go`.

## Verification And Artifacts

- [x] T007 Run `gofmt`, `go vet ./...`, targeted `go test -race -count=1 ./internal/domain/...`, and `golangci-lint run ./internal/domain/...`.
- [x] T008 Run `go run ./tools/hookspurity/cmd/hookspurity ./internal/domain/...` and deadcode checks.
- [x] T009 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and `## Rerun & Compat Tests`.

## Slice 011 Operator Audit Polish

- [x] T010 Reuse `s010` `EffectiveOntology`/`TermDef`/`RoleDef` directly; remove duplicate `EvidenceOntology` projection.
- [x] T011 Persist scalar-role colon-literal classification in `Claim.ScalarArgIndexes` (`omitempty`) and exclude it from mention universe pre/post JSON restore.
- [x] T012 Enforce duplicate-ID idempotency/`ErrConflictingID` before vocabulary revalidation in all five append/register functions.
- [x] T013 Make role-kind validation order-independent (mention-first, claim-first, JSON-restored claim cross-check).
- [x] T014 Limit hoisted-anchor collection to universe IDs with `Seq <= asOfSeq` for historical mention resolution.
- [x] T015 Detect `CANNOT_LINK` across grouped canonicals sharing a `HoistedAnchor`, reverting violating groups to independent singletons.
- [x] T016 Add red-first regression tests and frozen JSON/API/constant contract tests in `ledger_test.go`.

## QC-001 Conflict-Fallback Collision Repair

- [x] T017 Reserve conflicted member IDs in `ResolveCanonicalMentions` and resolve hoisted-anchor groups to a fixed point so conflict fallback cannot re-merge excluded mentions, overwrite `ClusterMembers`, or bypass `CANNOT_LINK`.
- [x] T018 Add `TestResolveCanonicalMentions_ConflictFallbackCollision` covering multi-anchor and `CANNOT_LINK` conflict-fallback collisions in both canonical sort orders, inverse-map invariants, JSON round-trip preservation, and historical cutoff; verify with full quality gate.
