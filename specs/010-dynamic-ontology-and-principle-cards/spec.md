# Feature Specification: Dynamic Ontology, Mangle Rule Validation and Principle Cards

**Feature**: `010-dynamic-ontology-and-principle-cards`
**Stage**: Stage 2 (L1 Pure Deterministic Epistemic Kernel)
**Dependencies**: `009-space-tree-and-dual-principal-authz`
**Sibling Isolation**: New error sentinels live in `internal/domain/errors_ontology.go`; no changes to `errors.go`, and no `evidence.go`/`ledger.go`/`mentions.go` files. This is a deliberate same-package file-placement deviation from the blueprint's `errors.go` file list so parallel `s011` merges cleanly; sentinel names/values are unchanged.

## User Scenarios & Testing

### US-1: Dynamic versioned vocabulary and rules
A space owner registers `ENTITY_KIND` and typed `PREDICATE` terms plus Mangle rules as versioned data with `DRAFT_LOCAL`, `ACTIVE` and `DEPRECATED` lifecycles. Rules are statically validated against real `mangle-go v0.7.0` parsing, analysis and stratification.

### US-2: Space tree inheritance and promotion
Ancestor `ACTIVE` terms/rules/principles inherit down `AncestorChain`; ancestor `DRAFT_LOCAL` never leaks to children; sibling drafts stay isolated. Local `DEPRECATED` masks inherited names. Validated drafts can be promoted upward into a target space with cleared case binding and incremented version.

### US-3: Purpose-bound minimum-exposure PrincipleCard
Every access request must state a `Question` and `Purpose`. Human-approved and matching case one-shot principles govern access. Options are ranked by minimum sensitivity exposure. Counterexample triggers tighten sensitivity or force human escalation. Single-case grants never leak across cases.

## Requirements

- **FR-001**: Freeze `ArtifactLifecycle`, `TermKind`, `RoleDef`, `TermDef`, `RuleTelemetry`, `RuleDef`, `OntologyLayer`, and value-receiver `Clone()`. Lifecycle must be explicitly one of `DRAFT_LOCAL`/`ACTIVE`/`DEPRECATED`; omitted lifecycles are never inferred as `ACTIVE` and never enter inherited views.
- **FR-002**: `ValidateMangleRuleClause` parses exactly one rule clause with a non-empty body, rejects declarations/packages, extra clauses, `fn:time:now`, undeclared predicates, arity/lifecycle mismatch, unsafe variables, unknown/wrong-arity function applications recursively in head arguments (and body functions via mangle analysis), and jointly unstratified negation cycles.
- **FR-003**: `ResolveEffectiveOntology` composes ordered ancestor layers, local layer, and optional active-case overlay with deterministic precedence and non-nil maps. Only ancestor `ACTIVE` non-case entries inherit; local `DEPRECATED` masks; rules whose predicates become unavailable through masking/arity/lifecycle are pruned from the effective program. The case overlay participates only with matching-case `DRAFT_LOCAL`/`DEPRECATED` terms and rules and matching-case `ONE_SHOT_GRANT`/`REVOKED` principle cards.
- **FR-004**: `RegisterTerm` validates identifiers, explicit kinds/lifecycles/roles, entity-kind references, rejects case-bound non-draft/non-tombstone writes, rejects arity/role conflicts against relevant local records and inherited published signatures (including their deprecation masks) without letting non-inheritable ancestor `DRAFT_LOCAL` or ancestor case records freeze a descendant namespace, and validates `ACTIVE` publications against the inheritable descendant view in addition to the local view. Before committing any term write, it jointly validates the post-write effective rule program for the local/case view (and inheritable descendant view for `ACTIVE` non-case publications), rejecting atomically if reactivation/reintroduction would restore an unstratified program. Case-bound validation uses only the current local matching-case overlay, never ancestor case drafts.
- **FR-005**: `RegisterRule` validates explicit lifecycle, unique id presence, case-overlay scope, effective predicates, and existing active/case-rule stratification; `ACTIVE` publications are additionally validated against the inheritable descendant view (including ancestor rules hidden locally by same-id drafts). Case-bound writes must be `DRAFT_LOCAL` or `DEPRECATED`; case validation consumes base-space inheritance plus the current local matching-case overlay only, so ancestor case drafts are not inherited.
- **FR-006**: `PromoteTermToSpace` and `PromoteRuleToSpace` promote only explicit `DRAFT_LOCAL` source entries, clear `BoundCaseID`, set `ACTIVE`, update `OriginSpace`, increment `Version`, and route through registration validation including inheritable-view checks.
- **FR-007**: `UpsertPrincipleCard` enforces human-only approval/one-shot/revocation, allows agents to submit only `CANDIDATE`, requires non-empty `BoundCaseID` for `ONE_SHOT_GRANT`, rejects out-of-contract case-bound lifecycles (only `ONE_SHOT_GRANT`/`REVOKED` allowed), and prevents `CANDIDATE` writes from overwriting protected local cards or shadowing protected inherited cards in resolution.
- **FR-008**: `EvaluateAccessRequest` fails closed on missing question/purpose, considers only `APPROVED` and matching-case `ONE_SHOT_GRANT` cards covering the purpose, excludes options whose sensitivity is outside declared tiers 1..4 before ranking, applies escalation and tier-tightening triggers, selects minimal `(Sensitivity, OptionID)` option, and denies with `ErrNoPermittedAccessOpt` when no option qualifies.

## Success Criteria

- All required tests in slice 010 pass, including non-English UTF-8 excerpts, adversarial matrix, and real `mangle-go` failures.
- `go test -race -count=1 ./internal/domain/...`, `golangci-lint run ./internal/domain/...`, hookspurity and deadcode pass with zero warnings.
