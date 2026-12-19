# Tasks: Dynamic Ontology, Mangle Validation and Principle Cards

**Feature**: `010-dynamic-ontology-and-principle-cards`

## Spec-First

- [x] T001 Create `specs/010-dynamic-ontology-and-principle-cards/spec.md`, `plan.md`, `tasks.md` before production code.
- [x] T002 Add pure Go dependency `codeberg.org/TauCeti/mangle-go v0.7.0` to `go.mod`/`go.sum`.

## Red-First Tests

- [x] T003 Create `internal/domain/ontology_test.go` covering stratified/negation-cycle validation, tree inheritance and sibling draft isolation with promotion, Finch hospital principle adjudication and one-shot isolation, and consolidated `TestOntology_Adversarial`.

## Production Implementation

- [x] T004 Create `internal/domain/errors_ontology.go` with the seven ontology/principle error sentinels (leaving `errors.go` untouched for sibling isolation).
- [x] T005 Implement `internal/domain/ontology.go` with lifecycle/kind enums, frozen structs, `NewOntologyLayer`, and deep value `Clone()`.
- [x] T006 Implement `internal/domain/mangle_validate.go` with real `mangle-go v0.7.0` parse, predicate/arity checks, non-determinism rejection, and joint stratification.
- [x] T007 Implement `internal/domain/inheritance.go` with `EffectiveOntology`, layered resolution, term/rule registration, conflicts, deprecation masking, case overlay, and promotion functions.
- [x] T008 Implement `internal/domain/principle.go` with `PrincipleCard`, `UpsertPrincipleCard` governance gates, and minimum-exposure `EvaluateAccessRequest`.

## Verification And Artifacts

- [x] T009 Run gofmt, `go vet ./...`, `go test -race -count=1 ./internal/domain/...`, `golangci-lint run ./internal/domain/...`, hookspurity, and deadcode checks.
- [x] T010 Run `go run ./scripts/check-go-quality.go`.
- [x] T011 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and `## Rerun & Compat Tests`.

## QC Round 1 Repairs

- [x] T012 Add red-first regression tests for QC-001..QC-009 in `internal/domain/ontology_test.go` (case-overlay registration/lifecycle, inheritable publication, deprecation signature/rules, explicit lifecycle, candidate protection, unclassified options, Mangle head functions).
- [x] T013 Repair `ontology.go`, `mangle_validate.go`, `inheritance.go`, and `principle.go` for strict lifecycle handling, scope-aware/inheritable validation, stored signature retention, rule pruning, case-overlay lifecycle filters, candidate protection, sensitivity range checks, and recursive head-function validation.
- [x] T014 Re-run `go test -race -count=1 ./internal/domain/...`, `golangci-lint run ./internal/domain/...`, hookspurity, and full `go run ./scripts/check-go-quality.go`; record in summary and document `errors_ontology.go` sibling-isolation deviation (QC-010).

## QC Round 2 Repairs

- [x] T015 Add red-first regression tests for QC-011..QC-013 (`TestOntology_QCRound2Regressions`): ordinary/case predicate reactivation cannot restore negation cycles (including an inheritable-view cycle masked locally by a draft rule shadow), valid reactivation remains available, invisible ancestor ordinary/case drafts do not reserve child signatures while inherited deprecation masks still preserve signatures, and child case writes cannot depend on ancestor case draft entity kinds or predicates.
- [x] T016 Repair `mangle_validate.go` and `inheritance.go`: validate post-write effective rule programs jointly before committing term writes (local/case view and inheritable view for `ACTIVE`), restrict stored-signature retention to relevant local records and inherited published signatures including deprecation masks (excluding ancestor `DRAFT_LOCAL`/case records), and restrict case-validation overlays to the current local matching-case layer.
- [x] T017 Re-run QC consolidated overlay (`TestQCRound2_Consolidated`, 26 subtests), domain tests with `-race`, `golangci-lint`, hookspurity, `go vet`, deadcode, and full `go run ./scripts/check-go-quality.go`; update summary.
