# Tasks: Immutable Evidence Ledger, 2P-Set Retraction Forest, Root Folding and Reversible Mentions

**Feature**: `011-immutable-evidence-ledger-and-mentions`

## Spec-First

- [x] T001 Create `specs/011-immutable-evidence-ledger-and-mentions/spec.md`, `plan.md`, `tasks.md` before production code.

## Red-First Tests

- [x] T002 Create failing `internal/domain/ledger_test.go` covering required cases and consolidated `TestEvidenceLedger_Adversarial`.

## Production Implementation

- [x] T003 Add evidence sentinels in `internal/domain/errors_evidence.go` (isolated from `errors.go`).
- [x] T004 Implement frozen evidence value types and JSON-compatible `EvidenceOntology` projection in `internal/domain/evidence.go`.
- [x] T005 Implement `SpaceLedger` clone, append mutators, idempotency/tamper, active-set queries, recursive tombstone forest, and BFS `ResolveIndependentRoots` in `internal/domain/ledger.go`.
- [x] T006 Implement deterministic union-find `ResolveCanonicalMentions` with `CANNOT_LINK`/anchor fail-closed conflicts in `internal/domain/mentions.go`.

## Verification And Artifacts

- [x] T007 Run `gofmt`, `go vet ./...`, targeted `go test -race -count=1 ./internal/domain/...`, and `golangci-lint run ./internal/domain/...`.
- [x] T008 Run `go run ./tools/hookspurity/cmd/hookspurity ./internal/domain/...` and deadcode checks.
- [x] T009 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and `## Rerun & Compat Tests`.
