---- MODULE OverlayLifecycle ----
EXTENDS Naturals, Sequences

\* L3 standalone formal specification for Erya Stage 8 Slice 092:
\* Overlay lifecycle, monotonic non-destructive rollback, review CAS,
\* working-buffer preflight, discard-vs-active-saga fence, store reconciliation,
\* concurrent revision interleavings, and the six-phase idempotent Apply saga
\* with effect/checkpoint crash windows, live-request admission gating, and
\* per-target durable receipt recovery.
\*
\* Strictly decoupled from L2 SpaceActor / SpaceCatalogActor / EventJournalActor.

CONSTANTS
    MaxRev,               \* Upper bound on overlay revisions (1..MaxRev)
    MaxBaseRev,           \* Upper bound on space base revisions (0..MaxBaseRev)
    PlanKinds             \* Bounded set of Apply plan masks

PrimaryOp == "A"
RivalOp == "B"
EntityKeys == {"Alpha", "Beta"}

\* Protocol guards toggled only by negative-control mutation tests.
EnforceExpectedRevCAS == TRUE
EnforceDiscardSagaFence == TRUE
EnforceSagaReconciliation == TRUE
UseApprovedPlanRevision == TRUE
EnforceFinalizeStatusCAS == TRUE
EnforceAdmissionStatusCAS == TRUE
PreserveRollbackHistory == TRUE
ForbidFailAfterSpaceMutated == TRUE
ForbidFailWithDurableSpaceEffect == TRUE
ForbidZeroRevPostStep3Fail == TRUE
UseReceiptDedup == TRUE
RequireCleanBufferAtPreflight == TRUE
PreserveDurableReceiptsOnRestart == TRUE

ActivePhases == {"STARTED", "ENTITIES_REGISTERED", "SPACE_MUTATED", "WIKI_AND_LINKS_APPLIED"}

VARIABLES
    status,              \* "DRAFT" | "PENDING_REVIEW" | "APPLIED" | "DISCARDED"
    current_rev,         \* Mutable overlay head revision (1..MaxRev)
    history,             \* Revision snapshot sequence (length current_rev)
    committedHistory,    \* Immutable ground-truth revision snapshots
    restoredFromRev,     \* Target of the latest rollback (0 if none)
    workingOps,          \* Non-empty Working Buffer count (0..1)
    preflightRev,        \* Pending Apply preflight approval rev (0 if none)
    admittedCleanBuffer, \* Preflight observed an empty Working Buffer
    planRev,             \* Revision observed by the Apply plan/effects
    planEntityKey,       \* Entity target required by the admitted plan ("" if none)
    liveRequest,         \* TRUE while an admitted request may run effects/checkpoints
    sagaPhase,           \* "NONE" | six durable saga phases
    sagaOpID,            \* Store-write identity of the durable saga row
    sagaOverlayRev,      \* Overlay rev captured by the active/completed saga
    startHeadRev,        \* Mutable head observed when the saga row was admitted
    appliedRevisionID,   \* Space revision recorded in the durable saga row
    recordedAppliedID,   \* First positive applied revision ever recorded
    step3Crossed,        \* Monotonic milestone: Step 3 checkpoint crossed
    planMask,            \* Plan bits: 1 entity, 2 space, 4 wiki/links
    alphaEntityReceipt,  \* Durable receipt for entity target Alpha (0/1)
    betaEntityReceipt,   \* Durable receipt for entity target Beta (0/1)
    alphaEntityCount,    \* Actual durable Alpha registrations (0..2)
    betaEntityCount,     \* Actual durable Beta registrations (0..2)
    spaceReceiptRev,     \* Durable Space receipt revision (0 if none)
    spaceEffectCount,    \* Actual durable Space mutations (0..2)
    wikiReceipt,         \* Durable Wiki/PeerLink receipt (0/1)
    wikiEffectCount,     \* Actual durable Wiki/PeerLink effects (0..2)
    baseRev,             \* Current space base revision (0..MaxBaseRev)
    baseTouched,         \* Base evolution touched an overlay object
    softDrift            \* Persisted saga soft_drift flag

OverlayVars == <<status, current_rev, history, committedHistory, restoredFromRev, workingOps>>
SagaVars == <<sagaPhase, sagaOpID, sagaOverlayRev, startHeadRev,
              appliedRevisionID, recordedAppliedID, step3Crossed>>
EffectVars == <<alphaEntityReceipt, betaEntityReceipt, alphaEntityCount, betaEntityCount,
                spaceReceiptRev, spaceEffectCount, wikiReceipt, wikiEffectCount>>
BaseVars == <<baseRev, baseTouched>>
RequestVars == <<preflightRev, admittedCleanBuffer, planRev, planMask, planEntityKey, softDrift>>

vars == <<
    status, current_rev, history, committedHistory, restoredFromRev, workingOps,
    preflightRev, admittedCleanBuffer, planRev, planEntityKey, liveRequest,
    sagaPhase, sagaOpID, sagaOverlayRev, startHeadRev, appliedRevisionID,
    recordedAppliedID, step3Crossed, planMask, alphaEntityReceipt, betaEntityReceipt,
    alphaEntityCount, betaEntityCount, spaceReceiptRev, spaceEffectCount,
    wikiReceipt, wikiEffectCount, baseRev, baseTouched, softDrift
>>

HasEntityWork == planMask \in {1, 3, 5, 7}
HasSpaceWork == planMask \in {2, 3, 6, 7}
HasWikiWork == planMask \in {4, 5, 6, 7}

TargetEntityReceipt ==
    CASE planEntityKey = "Alpha" -> alphaEntityReceipt
      [] planEntityKey = "Beta" -> betaEntityReceipt
      [] OTHER -> 0

TargetEntityCount ==
    CASE planEntityKey = "Alpha" -> alphaEntityCount
      [] planEntityKey = "Beta" -> betaEntityCount
      [] OTHER -> 0

EntityEffectCount == alphaEntityCount + betaEntityCount

\* Fresh conflict check: base advanced and touched an overlay object.
HardConflict == baseRev > 0 /\ baseTouched

\* Safe sequence access for invariant evaluation.
HistoryAt(r) == IF r \in 1..Len(history) THEN history[r] ELSE 0

PhaseRank(p) ==
    CASE p = "STARTED" -> 1
      [] p = "ENTITIES_REGISTERED" -> 2
      [] p = "SPACE_MUTATED" -> 3
      [] p = "WIKI_AND_LINKS_APPLIED" -> 4
      [] p = "COMPLETED" -> 5
      [] OTHER -> 0

NextAltRev == IF sagaOverlayRev < MaxRev THEN sagaOverlayRev + 1 ELSE sagaOverlayRev - 1

Init ==
    /\ status = "DRAFT"
    /\ current_rev = 1
    /\ history = <<1>>
    /\ committedHistory = <<1>>
    /\ restoredFromRev = 0
    /\ workingOps = 0
    /\ preflightRev = 0
    /\ admittedCleanBuffer = FALSE
    /\ planRev = 0
    /\ planEntityKey = ""
    /\ liveRequest = FALSE
    /\ sagaPhase = "NONE"
    /\ sagaOpID = ""
    /\ sagaOverlayRev = 0
    /\ startHeadRev = 0
    /\ appliedRevisionID = 0
    /\ recordedAppliedID = 0
    /\ step3Crossed = FALSE
    /\ planMask \in PlanKinds
    /\ alphaEntityReceipt = 0
    /\ betaEntityReceipt = 0
    /\ alphaEntityCount = 0
    /\ betaEntityCount = 0
    /\ spaceReceiptRev = 0
    /\ spaceEffectCount = 0
    /\ wikiReceipt = 0
    /\ wikiEffectCount = 0
    /\ baseRev = 0
    /\ baseTouched = FALSE
    /\ softDrift = FALSE

\* ---------------------------------------------------------------------------
\* Overlay revisions, Working Buffer, and review lifecycle
\* ---------------------------------------------------------------------------

\* Preflight reads the Working Buffer before the atomic store start fence.
\* Staging after this read can race the store write because the fence checks
\* status and expected_rev, not the Working Buffer.
BeginApplyPreflight(expRev) ==
    /\ ~liveRequest
    /\ status \in {"DRAFT", "PENDING_REVIEW"}
    /\ sagaPhase \in {"NONE", "FAILED"}
    /\ preflightRev = 0
    /\ expRev \in 1..MaxRev
    /\ (RequireCleanBufferAtPreflight => workingOps = 0)
    /\ (EnforceExpectedRevCAS => expRev = current_rev)
    /\ ~HardConflict
    /\ preflightRev' = expRev
    /\ admittedCleanBuffer' = (workingOps = 0)
    /\ softDrift' = (baseRev > 0 /\ ~HardConflict)
    /\ UNCHANGED <<OverlayVars, SagaVars, EffectVars, BaseVars,
                   planRev, planMask, planEntityKey, liveRequest>>

\* The store rejects a stale STARTED CAS without creating a durable row. The
\* request ends and releases its preflight slot so a fresh Apply can run.
RejectStalePreflight ==
    /\ ~liveRequest
    /\ preflightRev > 0
    /\ preflightRev # current_rev
    /\ status \in {"DRAFT", "PENDING_REVIEW"}
    /\ preflightRev' = 0
    /\ UNCHANGED <<OverlayVars, SagaVars, EffectVars, BaseVars,
                   admittedCleanBuffer, planRev, planMask, planEntityKey, softDrift, liveRequest>>

\* Step 1: atomically write STARTED and admit a live request. This action
\* intentionally does not inspect workingOps, matching UpsertOverlayApplySaga.
StoreStartSaga ==
    /\ ~liveRequest
    /\ preflightRev > 0
    /\ sagaPhase \in {"NONE", "FAILED"}
    /\ ~step3Crossed
    /\ (EnforceAdmissionStatusCAS => status \in {"DRAFT", "PENDING_REVIEW"})
    /\ (EnforceExpectedRevCAS => preflightRev = current_rev)
    /\ \E key \in (IF HasEntityWork THEN EntityKeys ELSE {""}) :
         /\ planEntityKey' = key
         /\ sagaPhase' = "STARTED"
         /\ sagaOpID' = PrimaryOp
         /\ sagaOverlayRev' = preflightRev
         /\ startHeadRev' = current_rev
         /\ appliedRevisionID' = 0
         /\ planRev' = preflightRev
         /\ preflightRev' = 0
         /\ liveRequest' = TRUE
         /\ alphaEntityReceipt' = IF PreserveDurableReceiptsOnRestart \/ key # "Alpha"
                                  THEN alphaEntityReceipt ELSE 0
         /\ betaEntityReceipt' = IF PreserveDurableReceiptsOnRestart \/ key # "Beta"
                                 THEN betaEntityReceipt ELSE 0
         /\ UNCHANGED <<status, current_rev, history, committedHistory, restoredFromRev,
                        workingOps, admittedCleanBuffer, recordedAppliedID, step3Crossed,
                        planMask, alphaEntityCount, betaEntityCount,
                        spaceReceiptRev, spaceEffectCount, wikiReceipt, wikiEffectCount,
                        baseRev, baseTouched, softDrift>>

StageWorking ==
    /\ status \in {"DRAFT", "PENDING_REVIEW"}
    /\ workingOps = 0
    /\ workingOps' = 1
    /\ UNCHANGED <<status, current_rev, history, committedHistory, restoredFromRev,
                   SagaVars, EffectVars, BaseVars, RequestVars, liveRequest>>

ClearWorking ==
    /\ status \in {"DRAFT", "PENDING_REVIEW"}
    /\ workingOps = 1
    /\ workingOps' = 0
    /\ UNCHANGED <<status, current_rev, history, committedHistory, restoredFromRev,
                   SagaVars, EffectVars, BaseVars, RequestVars, liveRequest>>

\* Direct commit uses clearWorking=false: staged edits survive the new revision.
DirectCommit ==
    /\ status \in {"DRAFT", "PENDING_REVIEW"}
    /\ current_rev < MaxRev
    /\ current_rev' = current_rev + 1
    /\ history' = Append(history, current_rev + 1)
    /\ committedHistory' = Append(committedHistory, current_rev + 1)
    /\ restoredFromRev' = 0
    /\ softDrift' = FALSE
    /\ UNCHANGED <<status, workingOps, SagaVars, EffectVars, BaseVars,
                   preflightRev, admittedCleanBuffer, planRev, planMask, planEntityKey,
                   liveRequest>>

\* Checkpoint commit uses clearWorking=true: consumes and clears staged edits.
CheckpointCommit ==
    /\ status \in {"DRAFT", "PENDING_REVIEW"}
    /\ workingOps = 1
    /\ current_rev < MaxRev
    /\ current_rev' = current_rev + 1
    /\ history' = Append(history, current_rev + 1)
    /\ committedHistory' = Append(committedHistory, current_rev + 1)
    /\ restoredFromRev' = 0
    /\ workingOps' = 0
    /\ softDrift' = FALSE
    /\ UNCHANGED <<status, SagaVars, EffectVars, BaseVars,
                   preflightRev, admittedCleanBuffer, planRev, planMask, planEntityKey,
                   liveRequest>>

\* Non-destructive rollback: append a new revision whose snapshot is
\* history[target] and clear the Working Buffer. The store permits this while
\* an Apply saga is active because it only checks editable status and expected_rev.
RollbackToRev(target) ==
    /\ status \in {"DRAFT", "PENDING_REVIEW"}
    /\ current_rev > 1
    /\ current_rev < MaxRev
    /\ target \in 1..current_rev - 1
    /\ IF PreserveRollbackHistory
       THEN /\ current_rev' = current_rev + 1
            /\ history' = Append(history, history[target])
            /\ committedHistory' = Append(committedHistory, history[target])
            /\ restoredFromRev' = target
            /\ workingOps' = 0
            /\ softDrift' = FALSE
            /\ UNCHANGED <<status, SagaVars, EffectVars, BaseVars,
                           preflightRev, admittedCleanBuffer, planRev, planMask,
                           planEntityKey, liveRequest>>
       ELSE /\ current_rev' = target
            /\ history' = SubSeq(history, 1, target)
            /\ committedHistory' = committedHistory
            /\ restoredFromRev' = target
            /\ workingOps' = 0
            /\ softDrift' = FALSE
            /\ UNCHANGED <<status, SagaVars, EffectVars, BaseVars,
                           preflightRev, admittedCleanBuffer, planRev, planMask,
                           planEntityKey, liveRequest>>

SubmitReview ==
    /\ status = "DRAFT"
    /\ status' = "PENDING_REVIEW"
    /\ UNCHANGED <<current_rev, history, committedHistory, restoredFromRev, workingOps,
                   SagaVars, EffectVars, BaseVars, RequestVars, liveRequest>>

\* External space evolution: disjoint advance yields soft drift; overlapping
\* advance makes a fresh Apply conflict check fail.
ExternalBaseAdvanceDisjoint ==
    /\ ~liveRequest
    /\ sagaPhase \in {"NONE", "FAILED"}
    /\ baseRev < MaxBaseRev
    /\ baseRev' = baseRev + 1
    /\ baseTouched' = baseTouched
    /\ UNCHANGED <<OverlayVars, SagaVars, EffectVars, RequestVars, liveRequest>>

ExternalBaseAdvanceOverlapping ==
    /\ ~liveRequest
    /\ sagaPhase \in {"NONE", "FAILED"}
    /\ baseRev < MaxBaseRev
    /\ baseRev' = baseRev + 1
    /\ baseTouched' = TRUE
    /\ UNCHANGED <<OverlayVars, SagaVars, EffectVars, RequestVars, liveRequest>>

\* ---------------------------------------------------------------------------
\* Store reconciliation (Slice 088 / 092 §1.1.1)
\* ---------------------------------------------------------------------------

\* Reconcile a durable upsert input against the existing row. Inputs are kept
\* separate from the stored row; REST lookup/replay by overlay rev is modeled
\* by ResumeApply and does not grant write identity.
ReconcileRow(inOp, inRev, inPhase, inApplied) ==
    LET rival == sagaPhase \notin {"NONE", "FAILED"} /\
                     (inOp # sagaOpID \/ inRev # sagaOverlayRev)
        staleApplied == appliedRevisionID > 0 /\ inApplied # 0 /\ inApplied # appliedRevisionID
        regression == sagaPhase \notin {"NONE", "FAILED"} /\ inPhase # "FAILED" /\
                          PhaseRank(inPhase) < PhaseRank(sagaPhase)
        badFail == inPhase = "FAILED" /\ (
            (appliedRevisionID > 0 /\ ForbidFailAfterSpaceMutated)
            \/ (appliedRevisionID = 0 /\ spaceEffectCount > 0 /\ ForbidFailWithDurableSpaceEffect)
            \/ (appliedRevisionID = 0 /\ step3Crossed /\ ForbidZeroRevPostStep3Fail)
        )
        reject == rival \/ staleApplied \/ regression \/ badFail
    IN IF ~EnforceSagaReconciliation
       THEN <<TRUE, inOp, inRev, inPhase, inApplied>>
       ELSE IF reject
            THEN <<FALSE, sagaOpID, sagaOverlayRev, sagaPhase, appliedRevisionID>>
            ELSE <<TRUE, inOp, inRev, inPhase,
                  IF inApplied = 0 THEN appliedRevisionID ELSE inApplied>>

StoreUpsert(inOp, inRev, inPhase, inApplied) ==
    LET r == ReconcileRow(inOp, inRev, inPhase, inApplied)
    IN /\ sagaOpID' = r[2]
       /\ sagaOverlayRev' = r[3]
       /\ sagaPhase' = r[4]
       /\ appliedRevisionID' = r[5]
       /\ recordedAppliedID' = IF recordedAppliedID = 0 /\ r[5] > 0 THEN r[5] ELSE recordedAppliedID
       /\ step3Crossed' = (step3Crossed \/ (r[1] /\ (r[4] = "SPACE_MUTATED")))

\* ---------------------------------------------------------------------------
\* Idempotent Apply saga with split effect/checkpoint crash windows
\* ---------------------------------------------------------------------------

\* Step 2 effect: durable entity registration for the admitted plan target.
\* In-flight effects require a live request and do not re-read overlay status.
RegisterEntityEffect ==
    /\ liveRequest
    /\ sagaPhase = "STARTED"
    /\ HasEntityWork
    /\ planEntityKey \in EntityKeys
    /\ (UseReceiptDedup => TargetEntityReceipt = 0)
    /\ TargetEntityCount < 2
    /\ IF planEntityKey = "Alpha"
       THEN /\ alphaEntityCount' = alphaEntityCount + 1
            /\ alphaEntityReceipt' = 1
            /\ UNCHANGED <<betaEntityCount, betaEntityReceipt>>
       ELSE /\ betaEntityCount' = betaEntityCount + 1
            /\ betaEntityReceipt' = 1
            /\ UNCHANGED <<alphaEntityCount, alphaEntityReceipt>>
    /\ planRev' = IF UseApprovedPlanRevision THEN planRev ELSE current_rev
    /\ UNCHANGED <<OverlayVars, SagaVars, BaseVars,
                   preflightRev, admittedCleanBuffer, planMask, planEntityKey, softDrift,
                   liveRequest, spaceReceiptRev, spaceEffectCount, wikiReceipt, wikiEffectCount>>

\* Step 2 checkpoint: reads the receipt for the admitted plan target and
\* advances the row. A stale receipt from a different target cannot satisfy it.
CheckpointEntitiesRegistered ==
    /\ liveRequest
    /\ sagaPhase = "STARTED"
    /\ (~HasEntityWork \/ TargetEntityReceipt = 1)
    /\ StoreUpsert(PrimaryOp, sagaOverlayRev, "ENTITIES_REGISTERED", 0)
    /\ UNCHANGED <<OverlayVars, EffectVars, BaseVars,
                   preflightRev, admittedCleanBuffer, planRev, planMask, planEntityKey,
                   softDrift, liveRequest, startHeadRev>>

\* Step 3 effect: one SpaceActor mutation with a durable receipt on the base.
SpaceMutationEffect ==
    /\ liveRequest
    /\ sagaPhase = "ENTITIES_REGISTERED"
    /\ HasSpaceWork
    /\ (UseReceiptDedup => spaceReceiptRev = 0)
    /\ spaceEffectCount < 2
    /\ baseRev < MaxBaseRev
    /\ spaceEffectCount' = spaceEffectCount + 1
    /\ spaceReceiptRev' = IF spaceReceiptRev = 0 THEN baseRev + 1 ELSE spaceReceiptRev
    /\ baseRev' = baseRev + 1
    /\ baseTouched' = TRUE
    /\ planRev' = IF UseApprovedPlanRevision THEN planRev ELSE current_rev
    /\ UNCHANGED <<OverlayVars, SagaVars,
                   preflightRev, admittedCleanBuffer, planMask, planEntityKey, softDrift,
                   liveRequest, alphaEntityReceipt, betaEntityReceipt,
                   alphaEntityCount, betaEntityCount, wikiReceipt, wikiEffectCount>>

\* Step 3 checkpoint: reads the Space receipt (or skips for an empty mutation),
\* records SPACE_MUTATED, and marks the monotonic Step-3 milestone even when
\* appliedRevisionID stays zero (Wiki-only / empty plans).
CheckpointSpaceMutated ==
    /\ liveRequest
    /\ sagaPhase = "ENTITIES_REGISTERED"
    /\ (HasSpaceWork => spaceReceiptRev > 0)
    /\ StoreUpsert(PrimaryOp, sagaOverlayRev, "SPACE_MUTATED",
                   IF HasSpaceWork THEN spaceReceiptRev ELSE 0)
    /\ UNCHANGED <<OverlayVars, EffectVars, BaseVars,
                   preflightRev, admittedCleanBuffer, planRev, planMask, planEntityKey,
                   softDrift, liveRequest, startHeadRev>>

\* Step 4 effect: Wiki docs and PeerLink proposals/revokes.
WikiEffect ==
    /\ liveRequest
    /\ sagaPhase = "SPACE_MUTATED"
    /\ HasWikiWork
    /\ (UseReceiptDedup => wikiReceipt = 0)
    /\ wikiEffectCount < 2
    /\ wikiEffectCount' = wikiEffectCount + 1
    /\ wikiReceipt' = 1
    /\ planRev' = IF UseApprovedPlanRevision THEN planRev ELSE current_rev
    /\ UNCHANGED <<OverlayVars, SagaVars, BaseVars,
                   preflightRev, admittedCleanBuffer, planMask, planEntityKey, softDrift,
                   liveRequest, alphaEntityReceipt, betaEntityReceipt,
                   alphaEntityCount, betaEntityCount, spaceReceiptRev, spaceEffectCount>>

\* Step 4 checkpoint: advances only after the durable Wiki receipt exists.
CheckpointWikiApplied ==
    /\ liveRequest
    /\ sagaPhase = "SPACE_MUTATED"
    /\ (~HasWikiWork \/ wikiReceipt = 1)
    /\ StoreUpsert(PrimaryOp, sagaOverlayRev, "WIKI_AND_LINKS_APPLIED", 0)
    /\ UNCHANGED <<OverlayVars, EffectVars, BaseVars,
                   preflightRev, admittedCleanBuffer, planRev, planMask, planEntityKey,
                   softDrift, liveRequest, startHeadRev>>

\* Step 5a: transition overlay status to APPLIED with a fresh CAS against the
\* approval revision. The saga row remains WIKI_AND_LINKS_APPLIED until Step 5b.
CommitOverlayApplied ==
    /\ liveRequest
    /\ sagaPhase = "WIKI_AND_LINKS_APPLIED"
    /\ status \in {"DRAFT", "PENDING_REVIEW"}
    /\ (EnforceFinalizeStatusCAS => current_rev = sagaOverlayRev)
    /\ (~HasSpaceWork \/ spaceReceiptRev > 0)
    /\ (~HasWikiWork \/ wikiReceipt = 1)
    /\ status' = "APPLIED"
    /\ UNCHANGED <<current_rev, history, committedHistory, restoredFromRev, workingOps,
                   SagaVars, EffectVars, BaseVars, RequestVars, liveRequest>>

\* Step 5b: mark the durable saga row COMPLETED after the overlay status write.
\* The live request ends when the durable row reaches its terminal phase.
MarkSagaCompleted ==
    /\ liveRequest
    /\ status = "APPLIED"
    /\ sagaPhase = "WIKI_AND_LINKS_APPLIED"
    /\ StoreUpsert(PrimaryOp, sagaOverlayRev, "COMPLETED", 0)
    /\ liveRequest' = FALSE
    /\ UNCHANGED <<OverlayVars, EffectVars, BaseVars, RequestVars, startHeadRev>>

\* Fail the saga. Store reconciliation rejects FAILED after the Step-3
\* milestone, after a durable Space write before its checkpoint, or after a
\* positive appliedRevisionID; the three toggles isolate those boundaries.
FailSaga ==
    /\ liveRequest
    /\ sagaPhase \in ActivePhases
    /\ status \in {"DRAFT", "PENDING_REVIEW"}
    /\ StoreUpsert(PrimaryOp, sagaOverlayRev, "FAILED", 0)
    /\ liveRequest' = FALSE
    /\ UNCHANGED <<OverlayVars, EffectVars, BaseVars,
                   preflightRev, admittedCleanBuffer, planRev, planMask, planEntityKey,
                   softDrift, startHeadRev>>

\* Discard is fail-closed while any non-FAILED saga row exists. The action
\* preserves the durable saga row, live request, and effect counters so an
\* already admitted in-flight effect remains visible if the fence is mutated away.
Discard ==
    /\ status \in {"DRAFT", "PENDING_REVIEW"}
    /\ (EnforceDiscardSagaFence => sagaPhase \in {"NONE", "FAILED"})
    /\ status' = "DISCARDED"
    /\ workingOps' = 0
    /\ softDrift' = FALSE
    /\ UNCHANGED <<current_rev, history, committedHistory, restoredFromRev,
                   SagaVars, EffectVars, BaseVars,
                   preflightRev, admittedCleanBuffer, planRev, planMask, planEntityKey,
                   liveRequest>>

\* Drop the live request without clearing the durable row or effects. Further
\* effects and checkpoints require a same-revision ResumeApply admission.
CrashRequest ==
    /\ liveRequest
    /\ liveRequest' = FALSE
    /\ UNCHANGED <<OverlayVars, SagaVars, EffectVars, BaseVars, RequestVars>>

\* REST replay lookup by overlay rev. This is the same-revision admission that
\* restores live execution after a crash, including the APPLIED-before-COMPLETED
\* recovery window. It intentionally skips fresh conflict detection.
ResumeApply(rev) ==
    /\ rev = sagaOverlayRev
    /\ ~liveRequest
    /\ ( \/ (sagaPhase \in ActivePhases /\ status \in {"DRAFT", "PENDING_REVIEW"})
         \/ (sagaPhase = "WIKI_AND_LINKS_APPLIED" /\ status = "APPLIED") )
    /\ liveRequest' = TRUE
    /\ UNCHANGED <<OverlayVars, SagaVars, EffectVars, BaseVars, RequestVars>>

\* ---------------------------------------------------------------------------
\* Store reconciliation attempts and rejected-operation witnesses
\* ---------------------------------------------------------------------------

AttemptRivalOpUpsert ==
    /\ sagaPhase \notin {"NONE", "FAILED"}
    /\ sagaOpID = PrimaryOp
    /\ StoreUpsert(RivalOp, sagaOverlayRev, "STARTED", 0)
    /\ UNCHANGED <<OverlayVars, EffectVars, BaseVars, RequestVars, liveRequest, startHeadRev>>

AttemptWrongRevUpsert ==
    /\ sagaPhase \notin {"NONE", "FAILED"}
    /\ StoreUpsert(PrimaryOp, NextAltRev, "STARTED", 0)
    /\ UNCHANGED <<OverlayVars, EffectVars, BaseVars, RequestVars, liveRequest, startHeadRev>>

AttemptZeroAppliedUpsert ==
    /\ sagaPhase \notin {"NONE", "FAILED"}
    /\ appliedRevisionID > 0
    /\ StoreUpsert(PrimaryOp, sagaOverlayRev, sagaPhase, 0)
    /\ UNCHANGED <<OverlayVars, EffectVars, BaseVars, RequestVars, liveRequest, startHeadRev>>

AttemptConflictingAppliedUpsert ==
    /\ sagaPhase \notin {"NONE", "FAILED"}
    /\ appliedRevisionID > 0
    /\ StoreUpsert(PrimaryOp, sagaOverlayRev, sagaPhase, appliedRevisionID + 1)
    /\ UNCHANGED <<OverlayVars, EffectVars, BaseVars, RequestVars, liveRequest, startHeadRev>>

\* An old Apply that already passed preflight cannot start after Discard; the
\* rejected request releases its preflight slot without writing a row.
AttemptStartAfterDiscard ==
    /\ status = "DISCARDED"
    /\ preflightRev > 0
    /\ ~liveRequest
    /\ preflightRev' = 0
    /\ UNCHANGED <<status, current_rev, history, committedHistory, restoredFromRev, workingOps,
                   admittedCleanBuffer, planRev, planMask, planEntityKey, softDrift, liveRequest,
                   SagaVars, EffectVars, BaseVars>>

\* A fresh Apply that observes a dirty Working Buffer is rejected at preflight.
AttemptFreshApplyDirtyBuffer ==
    /\ status \in {"DRAFT", "PENDING_REVIEW"}
    /\ workingOps = 1
    /\ preflightRev = 0
    /\ ~liveRequest
    /\ UNCHANGED vars

\* A Discard attempt while an active saga row exists is rejected by the store
\* fence.
AttemptDiscardActive ==
    /\ sagaPhase \in ActivePhases
    /\ status \in {"DRAFT", "PENDING_REVIEW"}
    /\ UNCHANGED vars

\* A stale Step-5 finalization against a concurrently advanced head is rejected
\* by the status CAS.
AttemptStaleFinalize ==
    /\ sagaPhase = "WIKI_AND_LINKS_APPLIED"
    /\ current_rev # sagaOverlayRev
    /\ status \in {"DRAFT", "PENDING_REVIEW"}
    /\ UNCHANGED vars

\* With no live request, an effect/checkpoint retry is rejected until
\* ResumeApply admits the same saga revision again.
AttemptOfflineAdvance ==
    /\ ~liveRequest
    /\ sagaPhase \in ActivePhases
    /\ UNCHANGED vars

\* A checkpoint cannot advance Step 2 when the admitted plan target has no
\* matching durable receipt, even if another entity target was registered before.
AttemptCheckpointEntitiesWithoutReceipt ==
    /\ liveRequest
    /\ sagaPhase = "STARTED"
    /\ HasEntityWork
    /\ TargetEntityReceipt = 0
    /\ UNCHANGED vars

QuiescentIdle ==
    /\ UNCHANGED vars

Next ==
    \/ \E expRev \in 1..MaxRev : BeginApplyPreflight(expRev)
    \/ RejectStalePreflight
    \/ StoreStartSaga
    \/ StageWorking
    \/ ClearWorking
    \/ DirectCommit
    \/ CheckpointCommit
    \/ \E target \in 1..MaxRev : RollbackToRev(target)
    \/ SubmitReview
    \/ ExternalBaseAdvanceDisjoint
    \/ ExternalBaseAdvanceOverlapping
    \/ RegisterEntityEffect
    \/ CheckpointEntitiesRegistered
    \/ SpaceMutationEffect
    \/ CheckpointSpaceMutated
    \/ WikiEffect
    \/ CheckpointWikiApplied
    \/ CommitOverlayApplied
    \/ MarkSagaCompleted
    \/ FailSaga
    \/ Discard
    \/ CrashRequest
    \/ \E rev \in 1..MaxRev : ResumeApply(rev)
    \/ AttemptRivalOpUpsert
    \/ AttemptWrongRevUpsert
    \/ AttemptZeroAppliedUpsert
    \/ AttemptConflictingAppliedUpsert
    \/ AttemptStartAfterDiscard
    \/ AttemptFreshApplyDirtyBuffer
    \/ AttemptDiscardActive
    \/ AttemptStaleFinalize
    \/ AttemptOfflineAdvance
    \/ AttemptCheckpointEntitiesWithoutReceipt
    \/ QuiescentIdle

Spec == Init /\ [][Next]_vars

\* ---------------------------------------------------------------------------
\* Safety invariants
\* ---------------------------------------------------------------------------

\* Invariant 1: approval revision, mutable head, plan revision, and effect
\* provenance are separated. A review at v3 never executes a v4 plan, and a
\* stale Step-5 CAS cannot mark a different head APPLIED.
NoReviewApplyVersionSkew ==
    /\ (sagaPhase \in ActivePhases \cup {"COMPLETED"} =>
          /\ sagaOverlayRev = startHeadRev
          /\ planRev = sagaOverlayRev)
    /\ ((EntityEffectCount > 0 \/ spaceEffectCount > 0 \/ wikiEffectCount > 0) =>
          planRev = sagaOverlayRev)
    /\ ((status = "APPLIED" \/ sagaPhase = "COMPLETED") =>
          current_rev = sagaOverlayRev)
    /\ (sagaPhase = "COMPLETED" => status = "APPLIED")

\* Invariant 2: each target's durable effect is applied at most once; completion
\* is all-or-nothing; FAILED never follows the Step-3 milestone (including the
\* zero-ID Wiki-only/empty boundary), a durable Space write before its checkpoint,
\* or a positive applied revision. Effects require a live admitted request.
NoPartialOrDuplicateApply ==
    /\ alphaEntityCount <= 1
    /\ betaEntityCount <= 1
    /\ spaceEffectCount <= 1
    /\ wikiEffectCount <= 1
    /\ (liveRequest => sagaPhase \in ActivePhases)
    /\ (sagaPhase = "FAILED" =>
          /\ ~step3Crossed
          /\ spaceEffectCount = 0
          /\ wikiEffectCount = 0
          /\ appliedRevisionID = 0)
    /\ ((status = "APPLIED" \/ sagaPhase = "COMPLETED") =>
          /\ (HasEntityWork => /\ TargetEntityReceipt = 1 /\ TargetEntityCount = 1)
          /\ (~HasEntityWork => TargetEntityCount = 0)
          /\ wikiEffectCount = (IF HasWikiWork THEN 1 ELSE 0)
          /\ step3Crossed
          /\ (HasSpaceWork =>
                /\ spaceEffectCount = 1
                /\ spaceReceiptRev > 0
                /\ appliedRevisionID = spaceReceiptRev)
          /\ (~HasSpaceWork =>
                /\ spaceEffectCount = 0
                /\ appliedRevisionID = 0))
    /\ (sagaPhase \in {"ENTITIES_REGISTERED", "SPACE_MUTATED", "WIKI_AND_LINKS_APPLIED", "COMPLETED"} =>
          (HasEntityWork => /\ TargetEntityReceipt = 1 /\ TargetEntityCount = 1))
    /\ (sagaPhase \in {"SPACE_MUTATED", "WIKI_AND_LINKS_APPLIED", "COMPLETED"} =>
          /\ step3Crossed
          /\ (HasSpaceWork => /\ spaceReceiptRev > 0 /\ appliedRevisionID = spaceReceiptRev))
    /\ (sagaPhase \in {"WIKI_AND_LINKS_APPLIED", "COMPLETED"} =>
          (HasWikiWork => wikiEffectCount = 1))

\* Invariant 3: once discarded, no already-admitted in-flight effect can
\* advance the Space/Wiki base state. Row exclusivity is checked separately.
DiscardedNeverApplies ==
    (status = "DISCARDED") =>
        /\ spaceEffectCount = 0
        /\ wikiEffectCount = 0
        /\ spaceReceiptRev = 0
        /\ appliedRevisionID = 0

\* Invariant 4: rollback is strictly monotonic and never truncates or rewrites
\* previously committed revision snapshots.
RollbackPreservesHistory ==
    /\ Len(history) = current_rev
    /\ Len(committedHistory) = current_rev
    /\ \A i \in 1..(IF Len(history) <= Len(committedHistory)
                    THEN Len(history)
                    ELSE Len(committedHistory)) :
          history[i] = committedHistory[i]
    /\ (restoredFromRev > 0 =>
          /\ restoredFromRev < current_rev
          /\ HistoryAt(current_rev) = HistoryAt(restoredFromRev))

\* Invariant 5: store reconciliation keeps the active row identity and a
\* recorded positive applied revision stable against rival/stale upserts.
SagaRowReconciliation ==
    /\ (sagaPhase \notin {"NONE", "FAILED"} =>
          /\ sagaOpID = PrimaryOp
          /\ sagaOverlayRev = startHeadRev
          /\ (recordedAppliedID = 0 \/ appliedRevisionID = recordedAppliedID))
    /\ (recordedAppliedID > 0 =>
          appliedRevisionID = recordedAppliedID)

\* Invariant 6: Discard row exclusivity is separate from the effect-count
\* property in DiscardedNeverApplies.
DiscardSagaFence ==
    (status = "DISCARDED") => sagaPhase \in {"NONE", "FAILED"}

\* Invariant 7: an Apply can only be admitted after a clean preflight read.
\* Staging after the read is allowed and is witnessed separately.
NoApplyWithUncommittedWorking ==
    (sagaPhase \in ActivePhases \cup {"COMPLETED"}) => admittedCleanBuffer

====
