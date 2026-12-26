---- MODULE ProcessSpawn ----
EXTENDS Naturals, FiniteSets, TLC

\* L3 standalone formal specification for Erya Stage 7 Slice 082:
\* Event-triggered process instance auto-spawn protocol covering:
\*   - Concurrent event arrival racing on a shared (space, def, business_key)
\*   - SpaceActor atomic dual-uniqueness (active business-key index + durable
\*     event-trigger idempotency receipt table)
\*   - 4-step cross-Actor saga (Reserve -> Catalog Register -> Wiki Write ->
\*     Activate) with crash at any step and idempotent recovery without ghost
\*     exposure
\*   - Post-terminal old-event retry idempotency (zero P2) vs new-event next
\*     round (legitimate P2)
\*   - Strict-mode event suppression (strict_no_auto_spawn) and read-only
\*     bitemporal replay zero-spawn invariant
\*   - Trigger event retraction/correction -> NEEDS_VERIFICATION advance pause
\*     while preserving immutable SpawnRecord and attached manual evidence
\*
\* Strictly decoupled from L2 SpaceActor / SpaceCatalogActor / EventJournalActor
\* (Red Line #8: zero modifications to contracts/actors/* or tools/specgen/*).

CONSTANTS
    MaxInstances          \* Upper bound on allocated process instances (e.g. 2)

NormalEvents == {"e1", "e2"}
StrictEvents == {"e3"}
Events == NormalEvents \cup StrictEvents

\* Protocol guards (toggled only in negative-control mutation tests)
EnforceBizKeyUniqueness == TRUE
EnforceReceiptCheck == TRUE
EnforceActivationBeforeVisible == TRUE
EnforceStrictMode == TRUE
EnforceReplayReadOnly == TRUE
EnforceCorrectionPause == TRUE
PreserveManualEvidenceOnCorrection == TRUE

InstIds == 1..MaxInstances
OptInstIds == 0..MaxInstances

Statuses == {"NONE", "PENDING_ACTIVATION", "ACTIVE", "TERMINATED", "RELEASED"}
BasisStatuses == {"VALID", "NEEDS_VERIFICATION"}
WorkerPhases == {"IDLE", "STEP2_CATALOG", "STEP3_WIKI", "STEP4_ACTIVATE"}

EmptyReservation == [
    status |-> "NONE",
    triggerEvent |-> "none",
    catalogDone |-> FALSE,
    wikiDone |-> FALSE,
    basisStatus |-> "VALID",
    manualAttached |-> FALSE,
    manualLost |-> FALSE,
    autoAdvancedWhilePaused |-> FALSE
]

VARIABLES
    \* --- Durable SpaceActor + Catalog + Wiki state (survives CoordinatorCrash) ---
    nextInstId,           \* Next monotonic instance slot (1..MaxInstances+1)
    reservations,         \* [i \in InstIds -> reservation record]
    activeBizOwner,       \* 0 or instId currently holding (space, def, business_key)
    receipts,             \* [e \in Events -> 0..MaxInstances] durable trigger receipts
    visibleInstances,     \* Subset of InstIds exposed to external active queries
    retractedEvents,      \* Subset of NormalEvents retracted or corrected (e.g. 301->302)

    \* --- Transient L3 SpawnSagaCoordinator state (lost on CoordinatorCrash) ---
    sagaWorker,           \* [phase \in WorkerPhases, inst \in OptInstIds]

    \* --- Ghost & audit state for safety invariants ---
    spawnCountByEvent,    \* [e \in Events -> 0..MaxInstances] fresh reservations per event
    replayCount,          \* Bounded count of read-only bitemporal replays (0..1)
    replaySpawned         \* Ghost flag: TRUE if read-only replay created any reservation

vars == <<
    nextInstId, reservations, activeBizOwner, receipts, visibleInstances,
    retractedEvents, sagaWorker, spawnCountByEvent, replayCount, replaySpawned
>>

LiveStatuses == {"PENDING_ACTIVATION", "ACTIVE"}

Init ==
    /\ nextInstId = 1
    /\ reservations = [i \in InstIds |-> EmptyReservation]
    /\ activeBizOwner = 0
    /\ receipts = [e \in Events |-> 0]
    /\ visibleInstances = {}
    /\ retractedEvents = {}
    /\ sagaWorker = [phase |-> "IDLE", inst |-> 0]
    /\ spawnCountByEvent = [e \in Events |-> 0]
    /\ replayCount = 0
    /\ replaySpawned = FALSE

\* ---------------------------------------------------------------------------
\* Step 1: Event arrives and attempts SpaceActor.ReserveProcessSpawn
\* ---------------------------------------------------------------------------

\* Normal or strict event arrives. If EnforceStrictMode is TRUE, strict events
\* are blocked before Step 1. If receipt exists (and EnforceReceiptCheck is
\* TRUE), idempotently returns existing reservation without creating a new one.
\* If business key is held by an active/pending instance (and
\* EnforceBizKeyUniqueness is TRUE), reuses it and records a receipt.
\* Otherwise allocates nextInstId in PENDING_ACTIVATION.
EventArriveAndReserve(e) ==
    /\ e \in Events
    /\ IF e \in StrictEvents /\ EnforceStrictMode
       THEN \* Strict mode suppresses auto-spawn completely (zero state mutation).
            UNCHANGED vars
       ELSE IF receipts[e] # 0 /\ EnforceReceiptCheck
            THEN \* Durable trigger receipt hit: idempotent reuse, zero respawn.
                 UNCHANGED vars
            ELSE IF activeBizOwner # 0 /\ EnforceBizKeyUniqueness
                 THEN \* Concurrent event hits active/pending business key: reuse & record receipt.
                      /\ receipts' = [receipts EXCEPT ![e] = activeBizOwner]
                      /\ UNCHANGED <<nextInstId, reservations, activeBizOwner,
                                     visibleInstances, retractedEvents, sagaWorker,
                                     spawnCountByEvent, replayCount, replaySpawned>>
                 ELSE \* Fresh reservation (Step 1).
                      /\ nextInstId <= MaxInstances
                      /\ LET id == nextInstId IN
                         /\ nextInstId' = nextInstId + 1
                         /\ reservations' = [reservations EXCEPT ![id] = [
                                status |-> "PENDING_ACTIVATION",
                                triggerEvent |-> e,
                                catalogDone |-> FALSE,
                                wikiDone |-> FALSE,
                                basisStatus |-> IF e \in retractedEvents THEN "NEEDS_VERIFICATION" ELSE "VALID",
                                manualAttached |-> FALSE,
                                manualLost |-> FALSE,
                                autoAdvancedWhilePaused |-> FALSE
                            ]]
                         /\ activeBizOwner' = id
                         /\ receipts' = [receipts EXCEPT ![e] = id]
                         /\ visibleInstances' =
                                IF EnforceActivationBeforeVisible
                                THEN visibleInstances
                                ELSE visibleInstances \cup {id}
                         /\ sagaWorker' =
                                IF sagaWorker.phase = "IDLE"
                                THEN [phase |-> "STEP2_CATALOG", inst |-> id]
                                ELSE sagaWorker
                         /\ spawnCountByEvent' = [spawnCountByEvent EXCEPT ![e] = @ + 1]
                         /\ UNCHANGED <<retractedEvents, replayCount, replaySpawned>>

\* ---------------------------------------------------------------------------
\* Step 2: Idempotent SpaceCatalogActor.RegisterEntity + RegisterManifest
\* ---------------------------------------------------------------------------
SagaStep2Catalog ==
    /\ sagaWorker.phase = "STEP2_CATALOG"
    /\ LET id == sagaWorker.inst IN
       /\ id \in InstIds
       /\ reservations[id].status = "PENDING_ACTIVATION"
       /\ reservations' = [reservations EXCEPT ![id].catalogDone = TRUE]
       /\ sagaWorker' = [phase |-> "STEP3_WIKI", inst |-> id]
       /\ UNCHANGED <<nextInstId, activeBizOwner, receipts, visibleInstances,
                      retractedEvents, spawnCountByEvent, replayCount, replaySpawned>>

\* ---------------------------------------------------------------------------
\* Step 3: Idempotent Wiki document & provenance write
\* ---------------------------------------------------------------------------
SagaStep3Wiki ==
    /\ sagaWorker.phase = "STEP3_WIKI"
    /\ LET id == sagaWorker.inst IN
       /\ id \in InstIds
       /\ reservations[id].status = "PENDING_ACTIVATION"
       /\ reservations[id].catalogDone = TRUE
       /\ reservations' = [reservations EXCEPT ![id].wikiDone = TRUE]
       /\ sagaWorker' = [phase |-> "STEP4_ACTIVATE", inst |-> id]
       /\ UNCHANGED <<nextInstId, activeBizOwner, receipts, visibleInstances,
                      retractedEvents, spawnCountByEvent, replayCount, replaySpawned>>

\* ---------------------------------------------------------------------------
\* Step 4: Atomic SpaceActor.MarkProcessSpawnActivated -> externally visible
\* ---------------------------------------------------------------------------
SagaStep4Activate ==
    /\ sagaWorker.phase = "STEP4_ACTIVATE"
    /\ LET id == sagaWorker.inst IN
       /\ id \in InstIds
       /\ reservations[id].status = "PENDING_ACTIVATION"
       /\ reservations[id].catalogDone = TRUE
       /\ reservations[id].wikiDone = TRUE
       /\ reservations' = [reservations EXCEPT ![id].status = "ACTIVE"]
       /\ visibleInstances' = visibleInstances \cup {id}
       /\ sagaWorker' = [phase |-> "IDLE", inst |-> 0]
       /\ UNCHANGED <<nextInstId, activeBizOwner, receipts, retractedEvents,
                      spawnCountByEvent, replayCount, replaySpawned>>

\* ---------------------------------------------------------------------------
\* Crash & Idempotent Recovery (after Step 1, Step 2, or Step 3)
\* ---------------------------------------------------------------------------
CoordinatorCrash ==
    /\ sagaWorker.phase # "IDLE"
    /\ sagaWorker' = [phase |-> "IDLE", inst |-> 0]
    /\ UNCHANGED <<nextInstId, reservations, activeBizOwner, receipts,
                   visibleInstances, retractedEvents, spawnCountByEvent,
                   replayCount, replaySpawned>>

\* Startup/periodic RecoverPendingSpawns scans durable PENDING_ACTIVATION
\* reservations and idempotently resumes from the earliest incomplete step.
RecoverPendingSpawn(id) ==
    /\ id \in InstIds
    /\ sagaWorker.phase = "IDLE"
    /\ reservations[id].status = "PENDING_ACTIVATION"
    /\ LET nextPhase ==
            IF ~reservations[id].catalogDone THEN "STEP2_CATALOG"
            ELSE IF ~reservations[id].wikiDone THEN "STEP3_WIKI"
            ELSE "STEP4_ACTIVATE"
       IN
       /\ sagaWorker' = [phase |-> nextPhase, inst |-> id]
       /\ UNCHANGED <<nextInstId, reservations, activeBizOwner, receipts,
                      visibleInstances, retractedEvents, spawnCountByEvent,
                      replayCount, replaySpawned>>

\* Permanent failure before activation releases the business key lock without
\* ever exposing the unactivated reservation externally. Retains the original
\* trigger event's receipt as a RELEASED tombstone while clearing bystander
\* receipts that only reused this pending reservation (matching production
\* ReleaseFailedSpawnReservation).
ReleaseFailedReservation(id) ==
    /\ id \in InstIds
    /\ sagaWorker.phase = "IDLE"
    /\ reservations[id].status = "PENDING_ACTIVATION"
    /\ reservations' = [reservations EXCEPT ![id].status = "RELEASED"]
    /\ activeBizOwner' = IF activeBizOwner = id THEN 0 ELSE activeBizOwner
    /\ receipts' = [e \in Events |->
            IF receipts[e] = id /\ reservations[id].triggerEvent # e
            THEN 0
            ELSE receipts[e]]
    /\ UNCHANGED <<nextInstId, visibleInstances, retractedEvents,
                   sagaWorker, spawnCountByEvent, replayCount, replaySpawned>>

\* ---------------------------------------------------------------------------
\* Terminal transition: releases business key lock, retains durable receipt
\* ---------------------------------------------------------------------------
TerminateInstance(id) ==
    /\ id \in InstIds
    /\ sagaWorker.phase = "IDLE"
    /\ reservations[id].status = "ACTIVE"
    /\ reservations' = [reservations EXCEPT ![id].status = "TERMINATED"]
    /\ activeBizOwner' = IF activeBizOwner = id THEN 0 ELSE activeBizOwner
    /\ UNCHANGED <<nextInstId, receipts, visibleInstances, retractedEvents,
                   sagaWorker, spawnCountByEvent, replayCount, replaySpawned>>

\* ---------------------------------------------------------------------------
\* Slice 081: Manual evidence attachment, event retraction/correction, and
\* basis-dependent auto-advance gate
\* ---------------------------------------------------------------------------
AttachManualEvidence(id) ==
    /\ id \in InstIds
    /\ reservations[id].status = "ACTIVE"
    /\ ~reservations[id].manualAttached
    /\ reservations' = [reservations EXCEPT ![id].manualAttached = TRUE]
    /\ UNCHANGED <<nextInstId, activeBizOwner, receipts, visibleInstances,
                   retractedEvents, sagaWorker, spawnCountByEvent,
                   replayCount, replaySpawned>>

RetractOrCorrectEvent(e) ==
    /\ e \in NormalEvents
    /\ e \notin retractedEvents
    /\ retractedEvents' = retractedEvents \cup {e}
    /\ reservations' = [i \in InstIds |->
            LET r == reservations[i] IN
            IF r.status \in LiveStatuses /\ r.triggerEvent = e
            THEN [r EXCEPT
                    !.basisStatus = "NEEDS_VERIFICATION",
                    !.manualAttached = IF PreserveManualEvidenceOnCorrection
                                       THEN r.manualAttached
                                       ELSE FALSE,
                    !.manualLost = IF ~PreserveManualEvidenceOnCorrection /\ r.manualAttached
                                   THEN TRUE
                                   ELSE r.manualLost]
            ELSE r]
    /\ UNCHANGED <<nextInstId, activeBizOwner, receipts, visibleInstances,
                   sagaWorker, spawnCountByEvent, replayCount, replaySpawned>>

\* Attempt a basis-dependent automatic state transition on an active instance.
AttemptBasisDependentAutoAdvance(id) ==
    /\ id \in InstIds
    /\ reservations[id].status = "ACTIVE"
    /\ IF reservations[id].basisStatus = "NEEDS_VERIFICATION" /\ EnforceCorrectionPause
       THEN \* Paused by CheckSpawnAdvanceGate: zero advancement.
            UNCHANGED vars
       ELSE IF reservations[id].basisStatus = "NEEDS_VERIFICATION" /\ ~EnforceCorrectionPause
            THEN \* Buggy bypass: auto-advances while NEEDS_VERIFICATION!
                 /\ reservations' = [reservations EXCEPT ![id].autoAdvancedWhilePaused = TRUE]
                 /\ UNCHANGED <<nextInstId, activeBizOwner, receipts, visibleInstances,
                                retractedEvents, sagaWorker, spawnCountByEvent,
                                replayCount, replaySpawned>>
            ELSE \* Normal valid basis: auto-advance allowed.
                 UNCHANGED vars

\* ---------------------------------------------------------------------------
\* Read-only bitemporal replay (Slice 081): must never spawn or mutate state
\* ---------------------------------------------------------------------------
ReadOnlyBitemporalReplay ==
    /\ replayCount < 1
    /\ sagaWorker.phase = "IDLE"
    /\ replayCount' = replayCount + 1
    /\ IF EnforceReplayReadOnly
       THEN UNCHANGED <<nextInstId, reservations, activeBizOwner, receipts,
                        visibleInstances, retractedEvents, sagaWorker,
                        spawnCountByEvent, replaySpawned>>
       ELSE \* Buggy mutation: replay leaks a side-effect reservation!
            /\ replaySpawned' = TRUE
            /\ UNCHANGED <<nextInstId, reservations, activeBizOwner, receipts,
                           visibleInstances, retractedEvents, sagaWorker,
                           spawnCountByEvent>>

Next ==
    \/ \E e \in Events : EventArriveAndReserve(e)
    \/ SagaStep2Catalog
    \/ SagaStep3Wiki
    \/ SagaStep4Activate
    \/ CoordinatorCrash
    \/ \E id \in InstIds : RecoverPendingSpawn(id)
    \/ \E id \in InstIds : ReleaseFailedReservation(id)
    \/ \E id \in InstIds : TerminateInstance(id)
    \/ \E id \in InstIds : AttachManualEvidence(id)
    \/ \E e \in NormalEvents : RetractOrCorrectEvent(e)
    \/ \E id \in InstIds : AttemptBasisDependentAutoAdvance(id)
    \/ ReadOnlyBitemporalReplay

Spec == Init /\ [][Next]_vars

\* ---------------------------------------------------------------------------
\* Type Invariant & Safety Invariants (Slice 082)
\* ---------------------------------------------------------------------------

TypeOK ==
    /\ nextInstId \in 1..(MaxInstances + 1)
    /\ activeBizOwner \in OptInstIds
    /\ receipts \in [Events -> OptInstIds]
    /\ visibleInstances \subseteq InstIds
    /\ retractedEvents \subseteq NormalEvents
    /\ sagaWorker.phase \in WorkerPhases
    /\ sagaWorker.inst \in OptInstIds
    /\ spawnCountByEvent \in [Events -> 0..MaxInstances]
    /\ replayCount \in 0..1
    /\ replaySpawned \in BOOLEAN
    /\ \A i \in InstIds :
        /\ reservations[i].status \in Statuses
        /\ reservations[i].triggerEvent \in (Events \cup {"none"})
        /\ reservations[i].catalogDone \in BOOLEAN
        /\ reservations[i].wikiDone \in BOOLEAN
        /\ reservations[i].basisStatus \in BasisStatuses
        /\ reservations[i].manualAttached \in BOOLEAN
        /\ reservations[i].manualLost \in BOOLEAN
        /\ reservations[i].autoAdvancedWhilePaused \in BOOLEAN

\* Invariant 1 (CE-20): At most 1 active or pending_activation instance per
\* (space, def, business_key) in every reachable state.
InvUniqueActiveInstancePerKey ==
    Cardinality({i \in InstIds : reservations[i].status \in LiveStatuses}) <= 1

\* Invariant 2 (CE-20): Post-terminal old-event retry never spawns a second
\* instance (receipt idempotency). Each event creates at most 1 reservation
\* across the entire lifecycle.
InvOldEventRetryNoRespawn ==
    \A e \in Events : spawnCountByEvent[e] <= 1

\* Invariant 3 (CE-20): Unactivated reservations (PENDING_ACTIVATION / RELEASED /
\* NONE) never appear in visibleInstances, and every visible instance completed
\* both catalog registration (Step 2) and wiki write (Step 3).
InvUnactivatedNeverVisible ==
    \A i \in visibleInstances :
        /\ reservations[i].status \in {"ACTIVE", "TERMINATED"}
        /\ reservations[i].catalogDone = TRUE
        /\ reservations[i].wikiDone = TRUE

\* Invariant 4 (CE-22): Strict-mode events and read-only bitemporal replays
\* never create any reservation, receipt, or visible instance.
InvStrictAndReplayZeroSpawn ==
    /\ ~replaySpawned
    /\ \A e \in StrictEvents :
        /\ spawnCountByEvent[e] = 0
        /\ receipts[e] = 0
    /\ \A i \in InstIds :
        reservations[i].triggerEvent \notin StrictEvents

\* Invariant 5 (Slice 081 / CE-21): Retracting or correcting a trigger event
\* pauses basis-dependent auto-advance (NEEDS_VERIFICATION) without deleting
\* attached manual evidence.
InvCorrectionPausePreservesManualEvidence ==
    \A i \in InstIds :
        /\ ~reservations[i].manualLost
        /\ ~reservations[i].autoAdvancedWhilePaused
        /\ (reservations[i].status \in LiveStatuses /\ reservations[i].triggerEvent \in retractedEvents)
            => reservations[i].basisStatus = "NEEDS_VERIFICATION"

====
