# Feature Specification: Immutable Evidence Ledger, 2P-Set Retraction Forest, Independent Root Folding and Reversible ScopedMention Clustering

**Feature**: `011-immutable-evidence-ledger-and-mentions`
**Stage**: Stage 2 — L1 Pure Deterministic Epistemic, Space Tree & Wikipedia Governance Kernel
**Status**: Implemented

## Overview

Slice 011 builds erya's append-only deterministic evidence foundation in
`internal/domain`: immutable `Observation` records with permanent excerpts, `2P-Set`
out-of-order retraction `Tombstone`s (including retract-of-retract restoration),
source-scoped `ScopedMention`s, polarity-aware `Claim`s, reversible `MentionLink`s,
cascading deactivation of claims/links whose backing observation is retracted,
independent-root folding that collapses multi-outlet hearsay reposts of one witness
into a single root and returns zero roots for citation cycles/retracted sources, and
reversible deterministic mention clustering with `SAME_AS` union-find plus
fail-closed `CANNOT_LINK` conflict protection.

Sibling `s010` owns `EffectiveOntology` and ontology files. Slice 011 therefore
places its new error sentinels in `internal/domain/errors_evidence.go` (not
`errors.go`) and consumes `EffectiveOntology`/`TermDef`/`RoleDef` directly
instead of defining any ontology types (`EvidenceOntology` was removed).

## User Scenarios

1. **Append-only observations & tamper detection** — Observations, mentions, claims,
   links and tombstones are appended to a value-cloned `SpaceLedger`. Re-appending
   the same ID with an identical payload (ignoring `Seq`) is idempotent; attempting
   to overwrite an excerpt/predicate/target returns `ErrConflictingID` and leaves
   `Excerpt` permanently readable for audit.
2. **Out-of-order 2P-Set retraction** — Any record may arrive before records it
   references. Orphan tombstones targeting not-yet-arrived observations, claims,
   links or tombstones resolve deterministically. `AsOfSeq` queries (`0` = all
   recorded sequence numbers) never leak future records; retracting an observation
   cascades to its claims and mention links; retracting a tombstone restores the
   retracted item; retracting that retraction removes the restoration again.
3. **Independent root folding** — Three `HEARSAY_REPOST` outlets citing the same
   `FIRSTHAND_WITNESS` fold to exactly one root. Direct records and first-hand
   witnesses with no `CitesObsIDs` are roots. Hearsay chains are traversed BFS with
   cycle protection; mutually citing reposts yield zero roots; retracting the sole
   witness yields zero roots while its excerpt remains intact.
4. **Reversible scoped mentions** — Mentions carry `<non_empty_scope>:<non_empty_key>`
   IDs so two "black boxes" from unrelated sources stay distinct. `POSSIBLY_SAME`
   only records candidate pairs without merging. `SAME_AS` merges connected members
   deterministically (preferring a unique non-empty `HoistedAnchor`, else the
   lexicographically smallest mention ID). `CANNOT_LINK` inside a `SAME_AS` component
   or multiple distinct `HoistedAnchor`s fail closed: the cluster is reported in
   `Conflicts` and members stay independent until the conflicting edge is retracted.
   Unregistered valid mention IDs referenced by claims map to themselves (never to
   the zero value `""`).

## Functional Requirements

- **FR-1**: Define error sentinels `ErrInvalidObservation`, `ErrInvalidMention`,
  `ErrInvalidClaim`, `ErrInvalidMentionLink`, `ErrInvalidTombstone`,
  `ErrConflictingID` in `internal/domain/errors_evidence.go` as single-variable
  `errors.New("domain: ...")` sentinels; all validation errors wrap them with `%w`.
- **FR-2**: Freeze value types in `evidence.go`: `SourceKind` (`DIRECT_RECORD`,
  `FIRSTHAND_WITNESS`, `HEARSAY_REPOST`), `Observation` (including `CitesObsIDs`,
  immutable `Excerpt`, `Seq`, `Author`), `ScopedMention`, `Polarity` (`POSITIVE`,
  `NEGATIVE`), `Claim`, `MentionLinkKind` (`POSSIBLY_SAME`, `SAME_AS`, `CANNOT_LINK`),
  `MentionLink`, `TombstoneTargetKind` (`OBSERVATION`, `CLAIM`, `MENTION_LINK`,
  `TOMBSTONE`), `Tombstone`, with exact JSON tags.
- **FR-3**: `SpaceLedger` with `NewSpaceLedger()` and value-receiver `Clone()`
  returning deep-copied, non-nil maps and cloned slices.
- **FR-4**: `AppendObservation`, `RegisterMention`, `AppendClaim`,
  `AppendMentionLink`, `AppendTombstone` validate payloads fail-closed, enforce
  idempotency vs `ErrConflictingID` **before** ontology/vocabulary revalidation,
  never mutate the input ledger, and permit out-of-order references.
  `RegisterMention` (accepting `EffectiveOntology`) validates scoped IDs and
  registered `ENTITY_KIND`; `AppendClaim` validates predicate arity via
  `EffectiveOntology`, requires `<scope>:<key>` entity args matching registered
  mention `EntityKind`, and allows arbitrary non-empty scalar strings for
  `""`/`"string"` roles. Role-kind validation is order-independent (mention-first
  and claim-first both reject mismatches, including JSON-restored ledgers).
  Colon-delimited scalar literals are recorded in `Claim.ScalarArgIndexes`
  (`json:"scalar_arg_indexes,omitempty"`) so they stay excluded from mention
  resolution across JSON save/restore.
- **FR-5**: `IsTombstoneEffective` recursively resolves nested retractions with cycle
  protection and deterministic iteration. `IsObservationActive`, `IsClaimActive`,
  `IsMentionLinkActive` honor `Seq <= asOfSeq` (`asOfSeq == 0` = all), effective
  tombstones, and observation-active cascading for claims and links.
- **FR-6**: `ResolveIndependentRoots` BFS returns sorted deduplicated active roots or
  `nil`; root sources are `DIRECT_RECORD`/`FIRSTHAND_WITNESS` with zero citations;
  reposts and cited records traverse `CitesObsIDs`; cycles cannot fabricate roots.
- **FR-7**: `ResolveCanonicalMentions` returns deterministic `MentionResolution` with
  `CanonicalByMention`, `ClusterMembers`, sorted deduplicated `PossiblySamePairs`,
  and sorted `Conflicts`; `POSSIBLY_SAME` never unions; `CANNOT_LINK` (including
  cross-component collisions via a shared `HoistedAnchor`) and multi-anchor
  conflicts revert members to independent singleton clusters; conflicted member
  IDs are reserved so external components referencing them through a
  `HoistedAnchor` deterministically fall back without overwriting singleton
  clusters, re-merging excluded mentions, or bypassing active `CANNOT_LINK`;
  `ClusterMembers` remains the exact inverse of `CanonicalByMention`; historical
  queries honor `asOfSeq` and never adopt future `HoistedAnchor`s.
- **FR-8**: `RegisterMention`/`AppendClaim` consume sibling `s010` `EffectiveOntology`
  directly without declaring `EffectiveOntology`/`ontology.go`/`inheritance.go`;
  frozen JSON schema (`mention_links`), Go API signatures and tombstone target
  constants match the blueprint.

## Success Criteria

- Required tests pass:
  `TestResolveIndependentRoots_ThreeOutletsOneWitnessAndCycleZero`,
  `TestLedger_OutOfOrderArrivalCommutativity`,
  `TestMentions_TwoBlackSuitcasesStayDistinctAndReversibleMerge`,
  `TestEvidenceLedger_Adversarial`.
- `gofmt`, `go vet`, `golangci-lint`, `tools/hookspurity`, `deadcode` and
  `go test -race -count=1 ./internal/domain/...` pass.
- No pointer-receiver methods, no package-level mutable vars, no forbidden imports,
  no `EffectiveOntology`/ontology type or file duplication against sibling `s010`.
- Audit regressions pass: historical anchor cutoff, colon scalar literals across
  JSON restore, order-independent role validation, duplicate-before-vocab replay,
  shared-anchor `CANNOT_LINK` conflict, and frozen schema/API/constant contracts.

## Out of Scope

- No Mangle evaluation/provenance/replay (`012`), revisions/governance (`013`),
  hoist/leaf split/symlinks (`014`), graph preview (`015`), journal/events (`016`),
  Dapr actors, server/CLI/MCP, `cmd/` binaries, or `sofa` coupling.
