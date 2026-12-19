# Tasks: Slice 012 Mangle+Provenance Evaluator and Blast Radius

**Feature**: `012-mangle-provenance-evaluator-and-blast-radius`

## Spec-First

- [x] T001 Create `specs/012-mangle-provenance-evaluator-and-blast-radius/{spec,plan,tasks}.md`.

## Red-First Tests

- [x] T002 Create failing `internal/domain/evaluator_test.go` with story, diamond folding, masked replay and `TestEvaluator_Adversarial`.

## Production Implementation

- [x] T003 Add `ErrEvalFactLimitExceeded` to `internal/domain/errors.go`.
- [x] T004 Implement `internal/domain/belief.go` frozen belief types and `CanonicalFactKey`.
- [x] T005 Implement `internal/domain/evaluator.go` pipeline, root folding, ghost pass, snapshot assembly, query and reconciliation.
- [x] T006 Implement `internal/domain/replay.go` masked-outcome replay and rule cost report.

## Verification And Artifacts

- [x] T007 Run `gofmt`, `go vet ./...`, targeted `go test -race -count=1 ./internal/domain/...`, and `golangci-lint run ./internal/domain/...`.
- [x] T008 Run `go run ./tools/hookspurity/cmd/hookspurity ./internal/domain/...` and deadcode checks.
- [x] T009 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and `## Rerun & Compat Tests`.
