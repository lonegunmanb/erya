# Tasks: Slice 013 Wikipedia Governance, Revisions and Bot Rollback

**Feature**: `013-wikipedia-governance-revisions-and-bot-rollback`

## Spec-First

- [x] T001 Create `specs/013-wikipedia-governance-revisions-and-bot-rollback/{spec,plan,tasks}.md`.

## Red-First Tests

- [x] T002 Create failing `internal/domain/governance_test.go` with three-gear mode, dual-gate, diff/rollback and `TestGovernance_Adversarial` coverage.

## Production Implementation

- [x] T003 Add five governance sentinels to `internal/domain/errors.go`.
- [x] T004 Implement `internal/domain/revision.go` frozen revision and diff types with clone helpers.
- [x] T005 Implement `internal/domain/space_state.go` aggregate, constructor, clone and baseline projection.
- [x] T006 Implement `internal/domain/governance.go` apply/review/diff/rollback operations and helpers.

## Verification And Artifacts

- [x] T007 Run `gofmt`, targeted `go test -race -count=1 ./internal/domain/...`, and `go vet ./internal/domain/...`.
- [x] T008 Run `golangci-lint run ./internal/domain/...` and `go run ./tools/hookspurity/cmd/hookspurity ./internal/domain/...`.
- [x] T009 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and `## Rerun & Compat Tests`.
- [x] T010 QC rework: snapshot per-revision effective ontology, override caller evidence `Seq` with the commit sequence, remove the CGo fixture from hookspurity overlay tests, add regression coverage and rerun the full quality gate.
