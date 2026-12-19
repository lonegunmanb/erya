# Implementation Plan: Immutable Evidence Ledger, 2P-Set Retraction Forest, Root Folding and Reversible Mentions

**Feature**: `011-immutable-evidence-ledger-and-mentions`
**SWU estimate**: 10 (single-slice gate `<= 12`)

## Summary

Add the evidence ledger layer to `internal/domain` while preserving clean parallel
merge with sibling `s010`:

- `internal/domain/errors_evidence.go` — six evidence sentinels (does not touch
  `errors.go`).
- `internal/domain/evidence.go` — frozen evidence value types and a lightweight
  JSON-compatible `EvidenceOntology` projection.
- `internal/domain/ledger.go` — `SpaceLedger`, value clones, append mutators,
  active-set queries with recursive tombstone forest, and iterative BFS
  `ResolveIndependentRoots`.
- `internal/domain/mentions.go` — deterministic union-find
  `ResolveCanonicalMentions` with `POSSIBLY_SAME`, `SAME_AS`, `CANNOT_LINK` and
  hoisted-anchor conflict handling.
- `internal/domain/ledger_test.go` — red-first TDD tests including the four required
  cases and consolidated adversarial matrix.

## Technical Context

- Go package `internal/domain` (module `github.com/lonegunmanb/erya`), tests in
  external `domain_test`.
- Reuses `internal/protocol.CallerPrincipal` validation and
  `ParseSpaceTarget`/`NormalizeSpacePath` from slice 009.
- Pure standard library: `cmp`, `encoding/json`, `errors`, `fmt`, `slices`,
  `strings`; no new dependencies, no CGo, zero `sofa` imports.
- Sibling isolation: never create `ontology.go`, `mangle_validate.go`, `principle.go`
  or `inheritance.go`; `RegisterMention`/`AppendClaim` accept `any` and decode the
  ontology projection from `EvidenceOntology` or JSON-tagged structs such as the
  merged `EffectiveOntology`.

## Constitution Compliance

- Spec-first artifacts before production code; Red-first tests first.
- Value receivers only (`[HP005]`): `SpaceLedger.Clone()` uses value receiver; no
  pointer receiver methods anywhere.
- `[HP003]`: only single `var ErrX = errors.New("...")` sentinels; all enum/validation
  logic uses switches and byte loops (no package-level maps/regexes).
- `[HP001]`/`[HP002]`/`[HP004]`: no context/sync/os/reflect/net/fs/time.Now/rand or
  actor/Dapr imports; deterministic sorted iteration over all maps before emitting
  ordered output.
- `funlen <= 80`, `gocognit <= 30`, `%w` wrapping with `errors.Is` tests, zero
  deadcode.

## Design Details

### Ledger semantics

- Map write helper always ensures non-nil maps on `Clone()`/append.
- Payload equality ignores `Seq`; identical replay is idempotent and conflicting
  payloads return `ErrConflictingID`.
- `withinSeq(seq, asOf)` treats `asOf == 0` as unbounded.
- `isTombstoneEffective` uses sorted tombstone IDs plus a per-path `visiting` map;
  effective iff no active retraction-of-retraction is itself effective.
- `IsClaimActive`/`IsMentionLinkActive` require their owning observation active.
- `ResolveIndependentRoots` uses BFS `visited` without memoizing cycles so repost
  diamonds/cycles converge to exact active root sets.

### Mention resolution

- Universe combines in-sequence registered mentions, active claim
  `ArgMentionIDs` (registered or not, keyed by full non-empty scoped ID), and active
  link endpoints.
- Active `SAME_AS` links build candidate components via deterministic union-find;
  `POSSIBLY_SAME` pairs are normalized/sorted/deduplicated only; active
  `CANNOT_LINK` within a component marks that component conflicting.
- A component with zero/one distinct `HoistedAnchor` selects the anchor or smallest
  member ID; conflicting components revert every member to itself and are reported
  in `Conflicts` with sorted members/violated link IDs.

## Verification

1. Write `ledger_test.go` first and confirm red.
2. Implement the four production files.
3. Run `gofmt -l`, `go vet ./...`, `go test -race -count=1 ./internal/domain/...`,
   `golangci-lint run ./internal/domain/...`, hookspurity, and deadcode.
