# Implementation Plan: Dynamic Ontology, Mangle Validation and Principle Cards

**Feature**: `010-dynamic-ontology-and-principle-cards`
**Package**: `internal/domain`

## Technical Context

- Language: Go 1.27.3; pure Go, zero CGo, zero `sofa` imports.
- New dependency: `codeberg.org/TauCeti/mangle-go v0.7.0` (`ast`, `parse`, `analysis`, `builtin`, `symbols`).
- Domain purity: value receivers only; no package-level mutable vars; no forbidden imports or non-deterministic calls.
- Function limits: `funlen <= 80`, `gocognit <= 30`, `errorlint` `%w` wrapping.

## Design

1. `errors_ontology.go` adds the seven frozen ontology/principle error sentinels without touching `errors.go` (deliberate same-package sibling-isolation deviation from the blueprint's file list; names/values unchanged).
2. `ontology.go` defines lifecycle/kind enums, term/rule/principle structs, `OntologyLayer` with deep value `Clone()` and `NewOntologyLayer()`. Lifecycle validity is strict: omitted/unknown values are invalid and ignored during resolution.
3. `mangle_validate.go` wraps `parse.Unit` (checking synthetic empty package, single clause, non-empty body, no package/use decls, no `fn:time:now`, recursively validating head function applications with `builtin.IsBuiltinFunction` and arity), validates all ordinary predicates against effective terms, then parses combined active rules, builds synthetic declarations for non-IDB EDB predicates, runs `analysis.AnalyzeOneUnit` and `analysis.Stratify`. A predicate-availability helper prunes rules that reference masked/unavailable terms after resolution.
4. `inheritance.go` implements ordered layering: ancestor only explicit `ACTIVE`/non-case entries inherit, `DEPRECATED` deletes, local explicit `ACTIVE`/`DRAFT_LOCAL` apply, case overlay admits only matching-case `DRAFT_LOCAL`/`DEPRECATED` terms/rules and `ONE_SHOT_GRANT`/`REVOKED` cards. Registration resolves the matching case draft overlay from the current local layer only (ancestor case drafts never inherit), validates `ACTIVE` publications against both local and inheritable descendant views, checks stored/inherited term signatures independently of visibility while ignoring non-inheritable ancestor drafts/case records, protects protected principle cards from candidate overwrite/shadowing, rejects inconsistent case-bound writes, prunes unavailable rules, and jointly validates the post-write effective rule program on every term write so predicate reactivation cannot restore an unstratified cycle. Promotion constructs validated active copies and delegates to registration.
5. `principle.go` implements human/agent upsert gates, candidate protection for existing protected cards, and deterministic minimum-exposure evaluation with sensitivity-tier bounds (1..4), sorted eligible cards, trigger escalation/tier tightening, and `(Sensitivity, OptionID)` selection.
6. `ontology_test.go` exercises real `mangle-go`, layered inheritance, sibling/case isolation, promotion, Finch hospital dialogue, one-shot isolation, consolidated `TestOntology_Adversarial`, QC-001..QC-009 red-first regression suites, and QC-011..QC-013 round-2 regression cases plus valid restoration, including local-draft-shadow/inheritable-cycle reactivation and ancestor ordinary/case draft versus deprecation-mask signature boundaries.

## Verification

- Targeted: `go test -race -count=1 ./internal/domain/...`
- Lint: `golangci-lint run ./internal/domain/...`
- Purity/deadcode: `go run ./tools/hookspurity/cmd/hookspurity ./internal/domain/...` and `go run golang.org/x/tools/cmd/deadcode -test -json ./internal/domain/...`
- Full gatekeeper: `go run ./scripts/check-go-quality.go`
