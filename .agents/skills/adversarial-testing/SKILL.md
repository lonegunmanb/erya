---
name: "adversarial-testing"
description: "Adversarial self-testing discipline for erya: red-first TDD, real Mangle & ledger seam tests, Go test hygiene (DO/DON'T), and a 5-axis epistemic counterexample matrix to defeat confirmation bias before completing tasks."
compatibility: "Requires go on PATH."
metadata:
  source: "Adapted from sofa-adversarial-testing for erya epistemic ontology & Mangle reasoning engine"
---

# Adversarial Self-Testing for `erya`

Unit tests written *after* your implementation suffer from **confirmation bias**: they verify the happy path you just coded while leaving epistemic, provenance, and boundary seams wide open. Before marking any feature or `tasks.md` slice complete, switch hats and try to **break your own diff like a hostile reviewer**.

## Core Rules

1. **Red-First TDD, Real Failure Shapes & Real Engine Seams.**
   - **Write failing tests FIRST** (especially for bug fixes and epistemic edge cases): reproduce the **exact real failure shape** — never substitute an easier, simplified toy input — confirm it fails before your edit, then turn it green.
   - **Test behavior through public APIs / real entry points**, not mocked illusions. For L1+ epistemic slices, instantiate the real domain engine with real `codeberg.org/TauCeti/mangle-go` parsing, stratification, evaluation, and `provenance.MemoryRecorder` wiring; for L0 runtime/toolchain slices, exercise real `analysistest.Run`, `actorrt.MemHarness`, `relay.NewInMemoryBus`, `daprhost.Start`, `specgen.GenerateGo`/`GenerateTLA`, and `tlcrunner.Verify` entry points with realistic zero-value defaults.
   - **Validate actual serialized shapes & deterministic ordering across boundaries**: for JSON/storage/wire contracts, assert real serialized field names, types, explicit `null` vs omitted values, enum strings, and deterministic slice ordering (no Go `map` iteration jitter).
   - Only add narrow same-package white-box tests for intricate pure algorithms (citation cycle detection, retraction forest evaluation, `SAME_AS` / `CANNOT_LINK` union-find clustering) whose combinatorial corners are impractical to exhaust solely through outer APIs — never export internal functions just to test them.

2. **Write ONE consolidated `Test<Feature>_Adversarial` table-driven matrix before finishing.**
   Cover every axis that applies to your diff (skip an axis only if provably inapplicable):

   | Axis | Concrete `erya` Counterexamples to Try |
   |---|---|
   | **1. Scope Overlap, Precedence & Identity Collisions** | Same-name `CASE_LOCAL` vs `GLOBAL_ACTIVE` vs `DEPRECATED` ontology terms/rules (`CaseID` cross-bleed or post-`PromoteTerm` shadowing); conflicting `SAME_AS` + `CANNOT_LINK` triangles (`A == B`, `B == C`, `A != C`); unregistered `<scope>:<key>` mentions vs registered `ScopedMention`s (preventing `"" == ""` empty-key false merges); `CANDIDATE` vs `APPROVED` vs `ONE_SHOT_GRANT` (`BoundCaseID` must never leak to another case) and `CounterexampleTriggers` overriding minimum-exposure shortcuts. |
   | **2. Fail-Closed Grounding, Echo Loops & Nil Seams** | Circular `HEARSAY_REPOST` citations (`A -> B -> A`) or reposts citing missing/retracted `ObsID`s must resolve to zero roots (`UNKNOWN`); multi-outlet reposts and diamond Mangle proof paths sharing one witness must collapse to `1` independent root; unknown predicates, arity mismatches, missing `AccessRequest.Question`, or empty `CandidateAccessOptions` must fail closed without falling back to another entry. |
   | **3. Out-of-Order Arrival, Retraction Trees & Time-Cut Isolation** | Orphan `RETRACT` arriving *before* target `Claim`/`Observation`; repost arriving *before* root witness; nested retract-of-retract chains; duplicate `Observation.ID` / `Claim.ID` idempotent replay; arrival-order permutations converging to identical `Belief` and `CanonicalMentions` state; `AsOfSeq` historical queries and `ReplayCandidateRule` masked-outcome runs leaking zero future facts and mutating zero live `RuleDef.Telemetry`. |
   | **4. Encoding, Bounds & Excerpt / Atom Integrity** | Multi-byte UTF-8 (Chinese excerpts, surface text, special punctuation/quotes/newlines inside Mangle string constants); invalid predicate identifiers or non-stratified Datalog negation cycles rejected cleanly at `RegisterTerm`/`RegisterRule`; high-fanout proof DAGs hitting `MaxProofs` caps without panic; raw `Observation.Excerpt` remaining immutable when misextracted `Claim`s are retracted. |
   | **5. Blast-Radius Completeness & Sibling Isolation** | Retracting a witness withdraws direct claims, citing reposts, and multi-hop Mangle derivations, flags dependent `JudgmentReceipt`s and `ANSWERED` `Inquiry` records (`REOPENED_NEEDS_REVIEW`), **while preserving independently grounded conclusions** (e.g. `poi` backed by disjoint accident record); backward compatibility with `specs/*/contracts/` and zero accidental edits outside task scope. |

3. **Go Test Hygiene (DO / DON'T).**
   - **DO**:
     - Write tests FIRST (TDD) and use descriptive scenario names (`Test<Area>_<Scenario>`).
     - Use table-driven tests for comprehensive positive + error + adversarial edge-case coverage.
     - Assert observable epistemic invariants (status, deduplicated root sets, blast-radius lists, canonical clusters) — not merely `err == nil` or fragile internal counters.
     - Mark test helpers with `t.Helper()` and release all temp dirs/servers/handles with `t.Cleanup()`.
     - Use `t.Parallel()` for independent tests that do **not** call `t.Setenv` / `os.Chdir` or mutate shared package state.
   - **DON'T**:
     - Don't delete, weaken assertions in, or `t.Skip()` existing tests merely to get green.
     - Don't mock `mangle-go` or ledger internals — test against real in-process Mangle evaluation and provenance recording.
     - Don't skip error paths or ignore order-dependent flakiness (fix non-deterministic map iteration at the root; never mask with retries).
     - Don't use `time.Sleep()` for synchronization (use channels or deterministic barriers).
     - Don't use `time.Now()` in deterministic kernel/ledger tests; pass fixed `time.Date(...)` values or zero `time.Time{}`.
     - Verify every slice before completion with `go run ./scripts/check-go-quality.go` (which runs `gofmt`, `go vet`, `golangci-lint`, `hookspurity`, `golang.org/x/tools/cmd/deadcode`, the full test suite, and on-demand TLA+ proofs).

## Test-Author Case Design Checklist (4 Classic QA Methods)

When authoring tests up front (especially in `*_tests` Test-Author workers), systematically derive cases from these 4 methods to maximize first-round defect catch without bloating `-race` runtime:

1. **Boundary Value Analysis**:
   - **Output length bounds**: for CLI `stderr`, `APIError.Details`, or multi-row lists, include at least one multi-item payload **> 512 bytes** to catch hidden truncation caps (e.g. 256B sanitizers).
   - **Identifier bounds**: for opaque IDs (link IDs, entity IDs, keys), test **leading/trailing whitespace** (`" id "` vs `"id"`), path-traversal dot segments (`../`), URL-reserved chars (`/`, `?`, `#`, `%`), empty/blank strings, and multi-byte UTF-8.
   - **Numeric & paging bounds**: test omitted vs `0` vs `-1` vs `limit` vs `limit+1` (e.g. `--max-hops`, `--limit`, `page_size+1`).
2. **Equivalence Partitioning (Complete + Non-Redundant)**:
   - Cover every distinct **principal × input-shape** equivalence class (e.g. Owner direct commit vs non-Owner PR-approved commit; pure entity args vs scalar-bearing args; omitted vs explicit `null` vs invalid enum).
   - Pick **1 minimal representative** per class — never seed thousands of duplicate rows in `-race` unit tests (keep 2,000+ row throughput checks in `Benchmark*`).
3. **Data-Flow Slicing (Cut at Persistence & Async Boundaries)**:
   - Slice tests at state-commit and async-projection handoffs (e.g. after `SpaceActor` write before/after `SpaceCatalogActor` projection settles, after PR approval commit, and with an unrelated concurrent catalog write interleaved during wait) instead of only testing monolithic happy paths.
4. **Exploratory 3-Layer Model (Focus on Feature Interactions)**:
   - After single-feature checks, explicitly include **3–5 high-risk feature-interaction pairs** (e.g. `default_object_visibility × PR approval commit`, `entity move × search/catalog privacy`, `--max-hops 0 × imports`, `--dry-run × rollback-bot`).
   - **Existing-Entrypoint & Upgrade/Rollback Impact Scan**: Whenever introducing a new lifecycle state (e.g. `Archived`, `Paused`), retiring a feature, or changing persisted formats, enumerate ALL existing write/query entrypoints in the same package/layer (e.g. `CreateSpace`, `MoveEntity`, `ProposePeerLink`, `SyncFootprint`, `scope_collector`) and add explicit tests for (a) each existing entrypoint encountering the new state, and (b) persisted pre-upgrade records / outbox items / rollback compatibility.
   - Prefer `httptest.ResponseRecorder` for HTTP contract tests, reserve real TCP `httptest.NewServer` / SQLite for streaming/search/E2E seams, and never re-invoke exported `Test*` functions inside `t.Run` (use unexported helpers).
5. **Two-Worker Test-Author (`*_tests`) Execution & Blind-Spot Rules**:
   - **Never `t.Skip` on line 1**: Run the full fixture setup and production trigger FIRST so invalid fixtures fail immediately (and bug-fix tests prove reproduction of the old broken behavior); place `t.Skip("pending implementation in next worker")` ONLY immediately before the post-fix assertion(s).
   - **Production Seam Requirement**: Include at least **1 real-wiring test** that flows from the real public entrypoint through production glue/builders to the real exit boundary (avoid testing only isolated helpers).
   - **3 High-Yield Blind-Spot Checks**: Always cover (a) **principal/session switch isolation** (sign-out, principal change, permission downgrade never leaks cached drafts/state), (b) **in-flight async / cancel / duplicate-retry idempotency** (canceled request lease release, duplicate RPC retry, stale response arriving late), and (c) **real cross-boundary wire shapes** (RPC error-string transport, URL-encoded `:`/`/`, JSON `[]` vs `null`).
   - **Respect `*_impl`'s `writable_paths` Boundary**: Before asserting behavior that depends on an adjacent read-only package/layer outside the slice's `writable_paths`, verify that the read-only layer ALREADY implements the needed production hook; never author a blocking test that forces `*_impl` to edit read-only files.

## Pre-Complete 60-Second Self-QC Checklist

Before marking implementation complete, verify all four:
- [ ] Every requirement and constrained field in the active `spec.md`, `data-model.md`, and `contracts/` has both production enforcement and a test asserting it.
- [ ] At least one end-to-end test exercises the **real production constructor/entry point** for the active layer (for L0 Stage 1 slices: real `analysistest` / `MemHarness` / `daprhost` / `specgen` / containerized `tlcrunner`; for L1+ slices: real `internal/domain` + `mangle-go` evaluation & provenance path) with default options, checking serialized shapes wherever an I/O or wire boundary is touched.
- [ ] Every applicable row of the 5-axis adversarial matrix above has a red-then-green regression case reproducing the real failure shape (including permutation/out-of-order checks where state transitions are involved).
- [ ] `go run ./scripts/check-go-quality.go` passes cleanly with zero `golangci-lint` warnings, zero `deadcode` unreachable functions, zero test failures, and zero map-order nondeterminism.
