---- MODULE DraftSession ----
EXTENDS Naturals, Sequences, FiniteSets, TLC

\* L3 standalone formal specification for Erya Stage 7 Slice 066:
\* Concurrent collaborative draft editing protocol (Browser @codemirror/collab
\* + MCP semantic patches + SQLite single-transaction sequencing + bounded ring
\* delta log + independent durable idempotency receipts + ACK loss + crash
\* recovery + 410 three-way merge + dual-version CAS immutable proposal publish).
\*
\* Strictly decoupled from L2 SpaceActor / SpaceCatalogActor / EventJournalActor.

CONSTANTS
    MaxRev,               \* Upper bound on draft revisions
    RingCap,              \* Bounded delta ring capacity (prunes rev <= current - RingCap)
    MaxDocVer,            \* Upper bound on formal document versions
    MaxProposals          \* Upper bound on frozen publish proposals

BrowserOps == <<"b1", "b2", "b3">>
MCPOps == <<"m1", "m2", "m3">>

\* Protocol guards (toggled only in negative-control mutation tests)
UseReceiptTable == TRUE
UseReceiptTableIn410 == TRUE
EnforceHistoryIntact == TRUE
EnforcePrimUntouched == TRUE
EnforceFingerprintMatch == TRUE
EnforceScopeValid == TRUE
EnforceScopeUnique == TRUE
EnforcePublishDraftCAS == TRUE
EnforcePublishDocCAS == TRUE
FreezeProposalOnPublish == TRUE
PreserveReceiptsOnCrash == TRUE

PrimValues == {"v0", "v1"}
BrowserTargets == {"intro", "prim", "fence", "dup_def"}
InitDoc == [intro |-> 0, prim |-> "v0", fenced |-> FALSE, ambiguous |-> FALSE]

VARIABLES
    \* --- Durable SQLite state (survives ServerCrashRestart) ---
    rev,                  \* Current authoritative draft revision (0..MaxRev)
    doc,                  \* Current authoritative draft content: [intro, prim, fenced, ambiguous]
    docAtRev,             \* Ghost map: revision r -> authoritative doc snapshot at r
    oldestRev,            \* Oldest base_rev whose delta history is still retained
    deltaLog,             \* Bounded ring delta log: r \in (oldestRev+1)..rev -> target touched
    fullTouchHistory,     \* Unpruned ground-truth sequence of committed payloads (1..rev)
    receipts,             \* Independent durable idempotency receipt table: opId -> committedRev
    appliedLog,           \* Ground-truth sequence of committed opIds (1..rev)
    docVer,               \* Formal document version for dual-version CAS publish
    proposals,            \* Frozen proposal snapshots with CAS operands witness

    \* --- Transient client & network state ---
    bIdx,                 \* Next browser op index (1..Len(BrowserOps)+1)
    bState,               \* "idle" | "inflight" | "needs_resync" | "merge_conflict"
    bBase,                \* Browser's expected_rev for its active op
    bTarget,              \* Target region of browser's active op
    bMergedAfter410,      \* TRUE after 410 receipt-miss 3-way merge (re-emitted as fresh merged delta)
    mIdx,                 \* Next MCP op index (1..Len(MCPOps)+1)
    mState,               \* "idle" | "inflight"
    mBase,                \* MCP snapshot base_rev
    mExpectedFp,          \* Caller-supplied primitive content fingerprint (independent of doc.prim)
    pState,               \* Dual-CAS publisher state: "idle" | "prepared"
    pExpDraftRev,         \* Caller-captured expected_draft_rev at publish prepare
    pExpDocVer,           \* Caller-captured expected_document_version at publish prepare
    confirmedOps,         \* Ops whose commit has been confirmed to a client
    rebasedLog            \* Audit log of accepted MCP patches (checked against ground truth)

vars == <<
    rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
    receipts, appliedLog, docVer, proposals,
    bIdx, bState, bBase, bTarget, bMergedAfter410,
    mIdx, mState, mBase, mExpectedFp,
    pState, pExpDraftRev, pExpDocVer,
    confirmedOps, rebasedLog
>>

BrowserOpSet == {BrowserOps[i] : i \in 1..Len(BrowserOps)}
MCPOpSet == {MCPOps[i] : i \in 1..Len(MCPOps)}
AllOps == BrowserOpSet \cup MCPOpSet

TogglePrim(v) == IF v = "v0" THEN "v1" ELSE "v0"

ApplyTarget(d, target) ==
    CASE target = "intro"   -> [d EXCEPT !.intro = @ + 1]
      [] target = "prim"    -> [d EXCEPT !.prim = TogglePrim(@)]
      [] target = "fence"   -> [d EXCEPT !.fenced = ~@]
      [] target = "dup_def" -> [d EXCEPT !.ambiguous = TRUE]

RECURSIVE FoldDoc(_, _)
FoldDoc(d, seq) ==
    IF Len(seq) = 0 THEN d
    ELSE FoldDoc(ApplyTarget(d, Head(seq)), Tail(seq))

NewOldestRev(nextRev) ==
    IF nextRev > RingCap THEN nextRev - RingCap ELSE 0

PruneDeltaLog(log, newOldest, nextRev, target) ==
    [r \in (newOldest + 1)..nextRev |->
        IF r = nextRev THEN target ELSE log[r]]

\* Three-way merge overlap classification using (original base, local target, authoritative doc).
HasThreeWayOverlap(baseDoc, target, authDoc) ==
    CASE target = "intro"   -> authDoc.intro # baseDoc.intro
      [] target = "prim"    -> \/ authDoc.prim # baseDoc.prim
                               \/ authDoc.fenced # baseDoc.fenced
                               \/ authDoc.ambiguous # baseDoc.ambiguous
      [] target = "fence"   -> \/ authDoc.fenced # baseDoc.fenced
                               \/ authDoc.prim # baseDoc.prim
      [] target = "dup_def" -> \/ authDoc.ambiguous # baseDoc.ambiguous
                               \/ authDoc.prim # baseDoc.prim

\* Four-condition gate for MCP semantic patch
HistoryIntact(baseRev) ==
    IF EnforceHistoryIntact THEN baseRev >= oldestRev ELSE TRUE

PrimUntouchedInLog(baseRev) ==
    IF EnforcePrimUntouched
    THEN \A r \in (baseRev + 1)..rev :
            (r \in DOMAIN deltaLog) => deltaLog[r] # "prim"
    ELSE TRUE

FingerprintMatches(expectedFp) ==
    IF EnforceFingerprintMatch THEN doc.prim = expectedFp ELSE TRUE

ScopeValid ==
    /\ (IF EnforceScopeValid THEN ~doc.fenced ELSE TRUE)
    /\ (IF EnforceScopeUnique THEN ~doc.ambiguous ELSE TRUE)

CanAutoRebase(baseRev, expectedFp) ==
    /\ HistoryIntact(baseRev)
    /\ PrimUntouchedInLog(baseRev)
    /\ FingerprintMatches(expectedFp)
    /\ ScopeValid

\* Ground-truth predicate used only in invariant oracle (never pruned)
PrimTouchedInTruth(baseRev, beforeRev) ==
    \E r \in (baseRev + 1)..beforeRev : fullTouchHistory[r] = "prim"

\* ---------------------------------------------------------------------------
\* Initial State
\* ---------------------------------------------------------------------------
Init ==
    /\ rev = 0
    /\ doc = InitDoc
    /\ docAtRev = (0 :> InitDoc)
    /\ oldestRev = 0
    /\ deltaLog = [r \in {} |-> "intro"]
    /\ fullTouchHistory = <<>>
    /\ receipts = [op \in {} |-> 0]
    /\ appliedLog = <<>>
    /\ docVer = 1
    /\ proposals = <<>>
    /\ bIdx = 1
    /\ bState = "idle"
    /\ bBase = 0
    /\ bTarget = "intro"
    /\ bMergedAfter410 = FALSE
    /\ mIdx = 1
    /\ mState = "idle"
    /\ mBase = 0
    /\ mExpectedFp = "v0"
    /\ pState = "idle"
    /\ pExpDraftRev = 0
    /\ pExpDocVer = 1
    /\ confirmedOps = {}
    /\ rebasedLog = <<>>

\* ---------------------------------------------------------------------------
\* Browser (@codemirror/collab) Transitions
\* ---------------------------------------------------------------------------

\* Browser drafts a local unconfirmed change at current rev.
BrowserStartEdit ==
    /\ bState = "idle"
    /\ bIdx <= Len(BrowserOps)
    /\ \E target \in BrowserTargets :
        /\ bState' = "inflight"
        /\ bBase' = rev
        /\ bTarget' = target
    /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                   receipts, appliedLog, docVer, proposals,
                   bIdx, bMergedAfter410, mIdx, mState, mBase, mExpectedFp,
                   pState, pExpDraftRev, pExpDocVer,
                   confirmedOps, rebasedLog>>

\* Browser submits in-flight op; server commits atomically in SQLite.
\* Non-deterministically either delivers ACK (client confirms) or loses ACK
\* (client remains "inflight" with stale bBase).
BrowserCommit ==
    /\ bState = "inflight"
    /\ bIdx <= Len(BrowserOps)
    /\ bBase = rev
    /\ rev < MaxRev
    /\ LET op == BrowserOps[bIdx]
       IN
       IF UseReceiptTable /\ ~bMergedAfter410 /\ op \in DOMAIN receipts
       THEN \* Idempotent retry hit: return cached receipt, no duplicate write
            /\ bState' = "idle"
            /\ bIdx' = bIdx + 1
            /\ bBase' = 0
            /\ bTarget' = "intro"
            /\ bMergedAfter410' = FALSE
            /\ confirmedOps' = confirmedOps \cup {op}
            /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                           receipts, appliedLog, docVer, proposals,
                           mIdx, mState, mBase, mExpectedFp,
                           pState, pExpDraftRev, pExpDocVer, rebasedLog>>
       ELSE LET nextRev == rev + 1
                nextDoc == ApplyTarget(doc, bTarget)
                nextOldest == NewOldestRev(nextRev)
            IN
            /\ rev' = nextRev
            /\ doc' = nextDoc
            /\ docAtRev' = docAtRev @@ (nextRev :> nextDoc)
            /\ oldestRev' = nextOldest
            /\ deltaLog' = PruneDeltaLog(deltaLog, nextOldest, nextRev, bTarget)
            /\ fullTouchHistory' = Append(fullTouchHistory, bTarget)
            /\ receipts' = receipts @@ (op :> nextRev)
            /\ appliedLog' = Append(appliedLog, op)
            /\ proposals' = IF FreezeProposalOnPublish
                            THEN proposals
                            ELSE [i \in DOMAIN proposals |->
                                    [proposals[i] EXCEPT !.snapshot = nextDoc]]
            /\ \/ \* ACK delivered to browser
                  /\ bState' = "idle"
                  /\ bIdx' = bIdx + 1
                  /\ bBase' = 0
                  /\ bTarget' = "intro"
                  /\ bMergedAfter410' = FALSE
                  /\ confirmedOps' = confirmedOps \cup {op}
               \/ \* Network ACK lost: server committed, browser still inflight
                  /\ bMergedAfter410' = FALSE
                  /\ UNCHANGED <<bState, bIdx, bBase, bTarget, confirmedOps>>
            /\ UNCHANGED <<docVer, mIdx, mState, mBase, mExpectedFp,
                           pState, pExpDraftRev, pExpDocVer, rebasedLog>>

\* Browser retries with stale bBase while delta history is still intact:
\* checks receipt first; if not committed, client rebases onto latest rev.
BrowserStaleRebase ==
    /\ bState = "inflight"
    /\ bIdx <= Len(BrowserOps)
    /\ bBase < rev
    /\ bBase >= oldestRev
    /\ LET op == BrowserOps[bIdx]
       IN
       IF UseReceiptTable /\ op \in DOMAIN receipts
       THEN \* Previously committed (ACK was lost): confirm without replaying
            /\ bState' = "idle"
            /\ bIdx' = bIdx + 1
            /\ bBase' = 0
            /\ bTarget' = "intro"
            /\ bMergedAfter410' = FALSE
            /\ confirmedOps' = confirmedOps \cup {op}
            /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                           receipts, appliedLog, docVer, proposals,
                           mIdx, mState, mBase, mExpectedFp,
                           pState, pExpDraftRev, pExpDocVer, rebasedLog>>
       ELSE \* Not yet committed: rebase local op onto current rev
            /\ bBase' = rev
            /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                           receipts, appliedLog, docVer, proposals,
                           bIdx, bState, bTarget, bMergedAfter410, mIdx, mState, mBase, mExpectedFp,
                           pState, pExpDraftRev, pExpDocVer,
                           confirmedOps, rebasedLog>>

\* Browser retries with stale bBase after delta ring pruned past bBase:
\* server returns 410 HISTORY_PRUNED; browser enters resync state.
BrowserHit410Pruned ==
    /\ bState = "inflight"
    /\ bIdx <= Len(BrowserOps)
    /\ bBase < oldestRev
    /\ bState' = "needs_resync"
    /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                   receipts, appliedLog, docVer, proposals,
                   bIdx, bBase, bTarget, bMergedAfter410, mIdx, mState, mBase, mExpectedFp,
                   pState, pExpDraftRev, pExpDocVer,
                   confirmedOps, rebasedLog>>

\* 410 recovery: consult independent receipt table before 3-way merge.
\* On receipt miss, classify overlap using (docAtRev[bBase], bTarget, doc):
\* - No overlap: auto-merge onto latest rev and allow retry retaining both effects.
\* - Overlap: enter merge_conflict preserving local intent; no automatic retry.
BrowserRecover410 ==
    /\ bState = "needs_resync"
    /\ bIdx <= Len(BrowserOps)
    /\ LET op == BrowserOps[bIdx]
       IN
       IF UseReceiptTableIn410 /\ op \in DOMAIN receipts
       THEN \* Receipt proves op already committed: confirm and discard duplicate
            /\ bState' = "idle"
            /\ bIdx' = bIdx + 1
            /\ bBase' = 0
            /\ bTarget' = "intro"
            /\ bMergedAfter410' = FALSE
            /\ confirmedOps' = confirmedOps \cup {op}
            /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                           receipts, appliedLog, docVer, proposals,
                           mIdx, mState, mBase, mExpectedFp,
                           pState, pExpDraftRev, pExpDocVer, rebasedLog>>
       ELSE IF HasThreeWayOverlap(docAtRev[bBase], bTarget, doc)
       THEN \* Overlapping 3-way merge: defer to explicit user resolution, preserving local input
            /\ bState' = "merge_conflict"
            /\ bMergedAfter410' = TRUE
            /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                           receipts, appliedLog, docVer, proposals,
                           bIdx, bBase, bTarget, mIdx, mState, mBase, mExpectedFp,
                           pState, pExpDraftRev, pExpDocVer,
                           confirmedOps, rebasedLog>>
       ELSE \* Disjoint 3-way merge: safe rebase onto authoritative rev retaining both effects
            /\ bState' = "inflight"
            /\ bBase' = rev
            /\ bMergedAfter410' = TRUE
            /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                           receipts, appliedLog, docVer, proposals,
                           bIdx, bTarget, mIdx, mState, mBase, mExpectedFp,
                           pState, pExpDraftRev, pExpDocVer,
                           confirmedOps, rebasedLog>>

\* Explicit user resolution after a 410 three-way merge conflict.
BrowserResolveConflict ==
    /\ bState = "merge_conflict"
    /\ bIdx <= Len(BrowserOps)
    /\ bState' = "inflight"
    /\ bBase' = rev
    /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                   receipts, appliedLog, docVer, proposals,
                   bIdx, bTarget, bMergedAfter410, mIdx, mState, mBase, mExpectedFp,
                   pState, pExpDraftRev, pExpDocVer,
                   confirmedOps, rebasedLog>>

\* ---------------------------------------------------------------------------
\* MCP Semantic Patch Agent Transitions
\* ---------------------------------------------------------------------------

\* MCP reads snapshot base_rev and supplies an expected_fingerprint
\* (modeled independently so stale/wrong cached fingerprints are exercised).
MCPReadAndDispatch ==
    /\ mState = "idle"
    /\ mIdx <= Len(MCPOps)
    /\ \E fp \in PrimValues :
        /\ mState' = "inflight"
        /\ mBase' = rev
        /\ mExpectedFp' = fp
    /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                   receipts, appliedLog, docVer, proposals,
                   bIdx, bState, bBase, bTarget, bMergedAfter410, mIdx,
                   pState, pExpDraftRev, pExpDocVer,
                   confirmedOps, rebasedLog>>

\* Server processes MCP semantic patch atomically in SQLite.
MCPProcessPatch ==
    /\ mState = "inflight"
    /\ mIdx <= Len(MCPOps)
    /\ LET op == MCPOps[mIdx]
       IN
       IF UseReceiptTable /\ op \in DOMAIN receipts
       THEN \* Idempotent retry hit: return cached receipt, zero duplicate write
            /\ mState' = "idle"
            /\ mIdx' = mIdx + 1
            /\ mBase' = 0
            /\ mExpectedFp' = "v0"
            /\ confirmedOps' = confirmedOps \cup {op}
            /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                           receipts, appliedLog, docVer, proposals,
                           bIdx, bState, bBase, bTarget, bMergedAfter410,
                           pState, pExpDraftRev, pExpDocVer, rebasedLog>>
       ELSE IF rev < MaxRev /\ mBase = rev /\ FingerprintMatches(mExpectedFp) /\ ScopeValid
       THEN \* Fast path: no concurrent revisions since read
            LET nextRev == rev + 1
                nextDoc == ApplyTarget(doc, "prim")
                nextOldest == NewOldestRev(nextRev)
                audit == [
                    op                   |-> op,
                    baseRev              |-> mBase,
                    appliedRev           |-> nextRev,
                    oldestAtApply        |-> oldestRev,
                    primTouchedSinceBase |-> FALSE,
                    fpMatch              |-> (doc.prim = mExpectedFp),
                    scopeValid           |-> (~doc.fenced /\ ~doc.ambiguous)
                ]
            IN
            /\ rev' = nextRev
            /\ doc' = nextDoc
            /\ docAtRev' = docAtRev @@ (nextRev :> nextDoc)
            /\ oldestRev' = nextOldest
            /\ deltaLog' = PruneDeltaLog(deltaLog, nextOldest, nextRev, "prim")
            /\ fullTouchHistory' = Append(fullTouchHistory, "prim")
            /\ receipts' = receipts @@ (op :> nextRev)
            /\ appliedLog' = Append(appliedLog, op)
            /\ rebasedLog' = Append(rebasedLog, audit)
            /\ proposals' = IF FreezeProposalOnPublish
                            THEN proposals
                            ELSE [i \in DOMAIN proposals |->
                                    [proposals[i] EXCEPT !.snapshot = nextDoc]]
            /\ \/ /\ mState' = "idle"
                  /\ mIdx' = mIdx + 1
                  /\ mBase' = 0
                  /\ mExpectedFp' = "v0"
                  /\ confirmedOps' = confirmedOps \cup {op}
               \/ /\ UNCHANGED <<mState, mIdx, mBase, mExpectedFp, confirmedOps>>
            /\ UNCHANGED <<docVer, bIdx, bState, bBase, bTarget, bMergedAfter410,
                           pState, pExpDraftRev, pExpDocVer>>
       ELSE IF rev < MaxRev /\ mBase < rev /\ CanAutoRebase(mBase, mExpectedFp)
       THEN \* Auto-rebase path: four-condition gate passed
            LET nextRev == rev + 1
                nextDoc == ApplyTarget(doc, "prim")
                nextOldest == NewOldestRev(nextRev)
                audit == [
                    op                   |-> op,
                    baseRev              |-> mBase,
                    appliedRev           |-> nextRev,
                    oldestAtApply        |-> oldestRev,
                    primTouchedSinceBase |-> PrimTouchedInTruth(mBase, rev),
                    fpMatch              |-> (doc.prim = mExpectedFp),
                    scopeValid           |-> (~doc.fenced /\ ~doc.ambiguous)
                ]
            IN
            /\ rev' = nextRev
            /\ doc' = nextDoc
            /\ docAtRev' = docAtRev @@ (nextRev :> nextDoc)
            /\ oldestRev' = nextOldest
            /\ deltaLog' = PruneDeltaLog(deltaLog, nextOldest, nextRev, "prim")
            /\ fullTouchHistory' = Append(fullTouchHistory, "prim")
            /\ receipts' = receipts @@ (op :> nextRev)
            /\ appliedLog' = Append(appliedLog, op)
            /\ rebasedLog' = Append(rebasedLog, audit)
            /\ proposals' = IF FreezeProposalOnPublish
                            THEN proposals
                            ELSE [i \in DOMAIN proposals |->
                                    [proposals[i] EXCEPT !.snapshot = nextDoc]]
            /\ \/ /\ mState' = "idle"
                  /\ mIdx' = mIdx + 1
                  /\ mBase' = 0
                  /\ mExpectedFp' = "v0"
                  /\ confirmedOps' = confirmedOps \cup {op}
               \/ /\ UNCHANGED <<mState, mIdx, mBase, mExpectedFp, confirmedOps>>
            /\ UNCHANGED <<docVer, bIdx, bState, bBase, bTarget, bMergedAfter410,
                           pState, pExpDraftRev, pExpDocVer>>
       ELSE \* Four-condition gate rejected (409/410): client must re-read
            /\ mState' = "idle"
            /\ mBase' = 0
            /\ mExpectedFp' = "v0"
            /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                           receipts, appliedLog, docVer, proposals,
                           bIdx, bState, bBase, bTarget, bMergedAfter410, mIdx,
                           pState, pExpDraftRev, pExpDocVer,
                           confirmedOps, rebasedLog>>

\* ---------------------------------------------------------------------------
\* Dual-Version CAS Publish (Prepared Independently) & Formal Doc Advance
\* ---------------------------------------------------------------------------

\* Caller captures (expected_draft_rev, expected_document_version) before publish.
PublishPrepare ==
    /\ pState = "idle"
    /\ Len(proposals) < MaxProposals
    /\ pState' = "prepared"
    /\ pExpDraftRev' = rev
    /\ pExpDocVer' = docVer
    /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                   receipts, appliedLog, docVer, proposals,
                   bIdx, bState, bBase, bTarget, bMergedAfter410,
                   mIdx, mState, mBase, mExpectedFp,
                   confirmedOps, rebasedLog>>

\* Server settles publish with dual-version CAS against caller-captured operands.
\* Stale draft_rev or stale doc_ver is rejected without modifying proposals.
PublishSettle ==
    /\ pState = "prepared"
    /\ LET draftOK == IF EnforcePublishDraftCAS THEN pExpDraftRev = rev ELSE TRUE
           docOK   == IF EnforcePublishDocCAS   THEN pExpDocVer = docVer ELSE TRUE
       IN
       IF draftOK /\ docOK /\ Len(proposals) < MaxProposals
       THEN /\ proposals' = Append(proposals, [
                   draftRev         |-> rev,
                   docVer           |-> docVer,
                   suppliedDraftRev |-> pExpDraftRev,
                   suppliedDocVer   |-> pExpDocVer,
                   snapshot         |-> doc
               ])
            /\ pState' = "idle"
            /\ pExpDraftRev' = 0
            /\ pExpDocVer' = 1
       ELSE /\ UNCHANGED proposals
            /\ pState' = "idle"
            /\ pExpDraftRev' = 0
            /\ pExpDocVer' = 1
    /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                   receipts, appliedLog, docVer,
                   bIdx, bState, bBase, bTarget, bMergedAfter410,
                   mIdx, mState, mBase, mExpectedFp,
                   confirmedOps, rebasedLog>>

\* Another publish advances the formal document version.
ExternalDocAdvance ==
    /\ docVer < MaxDocVer
    /\ docVer' = docVer + 1
    /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                   receipts, appliedLog, proposals,
                   bIdx, bState, bBase, bTarget, bMergedAfter410,
                   mIdx, mState, mBase, mExpectedFp,
                   pState, pExpDraftRev, pExpDocVer,
                   confirmedOps, rebasedLog>>

\* ---------------------------------------------------------------------------
\* Server Crash & Restart (SQLite durability vs transient state)
\* ---------------------------------------------------------------------------

\* Server crashes and restarts from SQLite. All durable state survives.
ServerCrashRestart ==
    /\ receipts' = IF PreserveReceiptsOnCrash THEN receipts ELSE [op \in {} |-> 0]
    /\ UNCHANGED <<rev, doc, docAtRev, oldestRev, deltaLog, fullTouchHistory,
                   appliedLog, docVer, proposals,
                   bIdx, bState, bBase, bTarget, bMergedAfter410,
                   mIdx, mState, mBase, mExpectedFp,
                   pState, pExpDraftRev, pExpDocVer,
                   confirmedOps, rebasedLog>>

\* Terminal stutter so TLC does not report spurious deadlock at bounded horizon.
QuiescentIdle ==
    /\ UNCHANGED vars

Next ==
    \/ BrowserStartEdit
    \/ BrowserCommit
    \/ BrowserStaleRebase
    \/ BrowserHit410Pruned
    \/ BrowserRecover410
    \/ BrowserResolveConflict
    \/ MCPReadAndDispatch
    \/ MCPProcessPatch
    \/ PublishPrepare
    \/ PublishSettle
    \/ ExternalDocAdvance
    \/ ServerCrashRestart
    \/ QuiescentIdle

Spec == Init /\ [][Next]_vars

\* ---------------------------------------------------------------------------
\* Type Invariant & Four Safety Invariants
\* ---------------------------------------------------------------------------

TypeOK ==
    /\ rev \in 0..MaxRev
    /\ oldestRev \in 0..rev
    /\ doc.prim \in PrimValues
    /\ doc.fenced \in BOOLEAN
    /\ doc.ambiguous \in BOOLEAN
    /\ docVer \in 1..MaxDocVer
    /\ Len(appliedLog) = rev
    /\ Len(fullTouchHistory) = rev
    /\ Len(proposals) <= MaxProposals
    /\ bState \in {"idle", "inflight", "needs_resync", "merge_conflict"}
    /\ bMergedAfter410 \in BOOLEAN
    /\ mState \in {"idle", "inflight"}
    /\ pState \in {"idle", "prepared"}
    /\ confirmedOps \subseteq AllOps

\* Invariant 1: Every confirmed or durably committed update is present in the
\* authoritative appliedLog AND its document content effects agree with the
\* independent fold of all committed payloads from InitDoc (including lost ACKs
\* and across ServerCrashRestart).
NoLostConfirmedUpdate ==
    /\ doc = FoldDoc(InitDoc, fullTouchHistory)
    /\ \A r \in 0..rev : docAtRev[r] = FoldDoc(InitDoc, SubSeq(fullTouchHistory, 1, r))
    /\ \A op \in confirmedOps :
        /\ \E i \in 1..Len(appliedLog) : appliedLog[i] = op
        /\ op \in DOMAIN receipts
        /\ receipts[op] \in 1..Len(appliedLog)
        /\ appliedLog[receipts[op]] = op
    /\ \A op \in DOMAIN receipts :
        /\ receipts[op] \in 1..Len(appliedLog)
        /\ appliedLog[receipts[op]] = op

\* Invariant 2: No operation_id is ever applied more than once, even after
\* lost ACKs, bounded ring pruning, 410 recovery, and server restarts.
NoDuplicateReplayOnLostAck ==
    \A i, j \in 1..Len(appliedLog) :
        appliedLog[i] = appliedLog[j] => i = j

\* Invariant 3: No MCP semantic patch is applied or auto-rebased when delta
\* history was pruned, when the target primitive was touched (including ABA),
\* when the supplied fingerprint mismatched, or when the AST scope was fenced
\* or ambiguous (duplicate matching definition).
NoStaleOrABAAutoRebase ==
    \A i \in 1..Len(rebasedLog) :
        LET p == rebasedLog[i] IN
        /\ p.baseRev >= p.oldestAtApply
        /\ ~p.primTouchedSinceBase
        /\ p.fpMatch
        /\ p.scopeValid

\* Invariant 4: Every proposal frozen by dual-version CAS matched both
\* caller-captured expected versions at settlement and its frozen snapshot
\* remains identical to docAtRev[draftRev] despite subsequent draft edits.
PublishedSnapshotImmutable ==
    \A i \in 1..Len(proposals) :
        LET p == proposals[i] IN
        /\ p.draftRev \in DOMAIN docAtRev
        /\ p.draftRev <= rev
        /\ p.docVer <= docVer
        /\ p.suppliedDraftRev = p.draftRev
        /\ p.suppliedDocVer = p.docVer
        /\ p.snapshot = docAtRev[p.draftRev]

====
