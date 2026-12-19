# Feature Specification: Low-Power Mangle+Provenance Evaluation, Five-State Belief, Retraction Blast Radius and Masked-Outcome Rule Replay

**Feature**: `012-mangle-provenance-evaluator-and-blast-radius`
**Stage**: Stage 2 — L1 Pure Deterministic Epistemic Kernel
**Dependencies**: `010-dynamic-ontology-and-principle-cards`, `011-immutable-evidence-ledger-and-mentions`

## Overview

Slice 012 connects the dynamic effective ontology (`010`) and immutable evidence ledger (`011`) to the
`codeberg.org/TauCeti/mangle-go v0.7.0` semi-naive evaluator and `provenance.MemoryRecorder`. It computes
deterministic five-state grounded facts (`UNKNOWN` / `SUPPORTED` / `REFUTED` / `CONTESTED` / `WITHDRAWN`),
folds all diamond proof paths onto independent witness roots, reconciles inquiry and judgment-receipt blast
radius after retraction, and replays candidate rules on a masked historical time-cut with zero leakage of
future outcomes and zero mutation of the live effective ontology.

## User Scenarios

1. **Four Numbers story** — `took_part(P, I) :- removal(E, I), actor(E, P).` derives A..D participants
   while passer-by E stays `UNKNOWN`; three same-witness reposts vs one denying witness yield `CONTESTED`
   1 vs 1; retracting the primary witness turns the claim `REFUTED` (or `WITHDRAWN` without a counter
   witness) and flags dependent receipts while `took_part("D","B1")` stays `SUPPORTED`.
2. **Blast-radius reconciliation** — a supported superseding fact (e.g. `custody_authorized("R1","B1")`)
   supersedes an open inquiry; inactive observations or facts no longer `SUPPORTED` flag receipts and
   reopen answered inquiries.
3. **Masked-outcome replay** — `ReplayCandidateRule` evaluates at `AsOfSeq = maskAfterSeq`, reports newly
   derived `SUPPORTED`/`CONTESTED` keys and rule fire counts, and never mutates the input ontology/ledger.

## Functional Requirements

- **FR-1 (sentinel)**: Add `ErrEvalFactLimitExceeded` to `internal/domain/errors.go`.
- **FR-2 (belief types)**: Create `internal/domain/belief.go` freezing `EpistemicStatus`, `BaselineFact`,
  `GroundedFact`, `InquiryStatus`, `Inquiry`, `JudgmentReceipt` and `CanonicalFactKey` using
  `strconv.Quote` for canonical `pred("arg1","arg2")` keys.
- **FR-3 (evaluation)**: `EvaluateSpace` resolves canonical mentions, loads active positive/negative claims
  and baseline facts (skipping undeclared/deprecated predicates and zero-root gossip without mislabeling it
  `WITHDRAWN`), runs mangle-go with deterministic ordering, fixed epoch time, derivation recorder and created
  fact limit, and recursively folds all positive premises of every `EventRule`/`EventLet`/`EventDo`
  derivation into independent roots (cycle-safe, memoized, diamond-safe), restoring UTF-8 constants through
  `ast.Constant.StringValue()`.
- **FR-4 (historical ghost pass)**: When tombstones exist, evaluate with a tombstone-free ledger clone to
  distinguish historical grounded facts now `WITHDRAWN` from never-grounded gossip `UNKNOWN`.
- **FR-5 (snapshot & query)**: Assemble deterministically sorted `OrderedFacts` plus `Facts` map and
  `RuleHitCounts`; `QueryFactStatus` returns `UNKNOWN` for absent keys.
- **FR-6 (reconciliation)**: `ReconcileInquiriesAndReceipts` deep-clones input maps and returns sorted
  `flaggedReceiptIDs`, `reopenedInquiryIDs`, `supersededInquiryIDs` with deterministic reasons/transitions.
- **FR-7 (replay)**: `ReplayCandidateRule` validates the candidate clause, runs baseline and candidate
  snapshots at `AsOfSeq = maskAfterSeq` on cloned ontology state, and reports counts, sorted newly derived
  fact keys and candidate rule fire count without touching `onto`, `ledger`, or rule telemetry.

## Success Criteria

- `TestEvaluator_FourNumbersStoryEndToEnd`, `TestEvaluator_DiamondProofCollapsesToSingleRoot`,
  `TestReplayCandidateRule_MasksFutureOutcomeZeroLeakage` and `TestEvaluator_Adversarial` pass.
- `internal/domain` remains pure (HP001–HP005), formatted, `go vet`/`golangci-lint` clean, zero deadcode.
