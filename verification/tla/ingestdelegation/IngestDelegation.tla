---- MODULE IngestDelegation ----
EXTENDS Naturals, Sequences, TLC

\* L3 standalone formal specification for Erya Issue #3:
\* IngestDispatcher delegation issuance (erya_dlg_) and nib task execution
\* revocation protocol.
\*
\* The model covers:
\*   - IngestDispatcher issuing a short-lived erya_dlg_ delegation per submit
\*   - nib task execution with v1 -> v2 self-repair (at most one repair round)
\*   - idempotent retry with the same idempotency_key (new tentative delegation
\*     is adopted/revoked without touching the canonical delegation of an
\*     active task)
\*   - explicit cancellation
\*   - erya server cold crash/restart with in-memory watcher/notifier/revoker
\*     state loss and post-restart reconciliation
\*   - TerminalNotifier and WaitTask revocation paths, including reconnects
\*   - TTL expiry as the hard upper bound on any unrevoked delegation
\*
\* The model is intentionally standalone and decoupled from L2 actor specs.

CONSTANTS
    MaxDelegations,   \* 1 = canonical task delegation, >1 = tentative retries
    MaxTTL,           \* bounded delegation TTL countdown
    MaxRestarts       \* bounded cold restarts

\* Protocol guards. Negative-control mutation tests toggle exactly one of these
\* to FALSE (or a Premature* guard to TRUE) and require TLC to fail.
EnforceTerminalRevocation == TRUE
RevokeOnSuccess == TRUE
RevokeOnFailure == TRUE
RevokeOnCancel == TRUE
RevokeOnTerminalNotifier == TRUE
RevokeOnWaitTask == TRUE
RevokeOnWaitReconnect == TRUE
RevokeOnRestartReconcile == TRUE
RevokeOnRestartRetry == TRUE
RevokeUnusedTentative == TRUE
AllowRevocationLoop == TRUE
PrematureRevokeDuringSelfRepair == FALSE
PrematureRevokeDuringReconnect == FALSE

Delegations == 1..MaxDelegations
Tentatives == 2..MaxDelegations

Statuses == {"ABSENT", "QUEUED", "RUNNING_V1", "RUNNING_V2",
             "SUCCEEDED", "FAILED", "CANCELLED"}
ActiveStatuses == {"QUEUED", "RUNNING_V1", "RUNNING_V2"}
TerminalStatuses == {"SUCCEEDED", "FAILED", "CANCELLED"}

DStates == {"UNUSED", "ACTIVE", "PENDING", "REVOKED", "EXPIRED"}

VARIABLES
    status,             \* task lifecycle in nib
    v2Used,             \* whether the single v1 -> v2 self-repair round was used
    watcherConnected,   \* WaitTask watcher is connected to the task
    pendingReconcile,   \* post-restart reconciliation obligation exists
    notifierPending,    \* TerminalNotifier callback is queued for delivery
    waitPending,        \* connected WaitTask watcher will observe terminal
    serverUp,           \* erya server process is running
    restarts,           \* bounded cold restart counter
    tentativesIssued,   \* number of tentative delegations issued by retries
    ttl,                \* remaining TTL of the canonical delegation
    dstate              \* per-delegation token state

vars == <<status, v2Used, watcherConnected, pendingReconcile,
          notifierPending, waitPending, serverUp, restarts,
          tentativesIssued, ttl, dstate>>

Token(d) == "erya_dlg_" \o ToString(d)

Issued(d) == dstate[d] # "UNUSED"
Revoked(d) == dstate[d] = "REVOKED"
Expired(d) == dstate[d] = "EXPIRED"
PendingRevocation(d) == dstate[d] = "PENDING"

\* Every terminal task outcome revokes its canonical delegation. Tentative
\* delegations issued by idempotent retries are handled by
\* NoLeakedTentativeDelegation and must be revoked as unused.
TerminalDelegation(d) ==
    (d = 1) /\ (status \in TerminalStatuses)

OutcomeRevocationEnabled(outcome) ==
    /\ EnforceTerminalRevocation
    /\ CASE outcome = "SUCCEEDED" -> RevokeOnSuccess
          [] outcome = "FAILED" -> RevokeOnFailure
          [] outcome = "CANCELLED" -> RevokeOnCancel
          [] OTHER -> TRUE

ScheduleD(ds, d) ==
    IF ds[d] = "ACTIVE" THEN [ds EXCEPT ![d] = "PENDING"] ELSE ds

ScheduleCanonical == ScheduleD(dstate, 1)

ScheduleTentatives(ds) ==
    IF RevokeUnusedTentative
    THEN [d \in Delegations |->
            IF d > 1 /\ ds[d] = "ACTIVE" THEN "PENDING" ELSE ds[d]]
    ELSE ds

Init ==
    /\ status = "ABSENT"
    /\ v2Used = FALSE
    /\ watcherConnected = FALSE
    /\ pendingReconcile = FALSE
    /\ notifierPending = FALSE
    /\ waitPending = FALSE
    /\ serverUp = TRUE
    /\ restarts = 0
    /\ tentativesIssued = 0
    /\ ttl = MaxTTL
    /\ dstate = [d \in Delegations |-> "UNUSED"]

\* ---------------------------------------------------------------------------
\* Submission and nib execution
\* ---------------------------------------------------------------------------

SubmitFirst ==
    /\ status = "ABSENT"
    /\ serverUp
    /\ status' = "QUEUED"
    /\ watcherConnected' = TRUE
    /\ pendingReconcile' = FALSE
    /\ notifierPending' = FALSE
    /\ waitPending' = FALSE
    /\ ttl' = MaxTTL
    /\ dstate' = [dstate EXCEPT ![1] = "ACTIVE"]
    /\ UNCHANGED <<v2Used, serverUp, restarts, tentativesIssued>>

WorkerStart ==
    /\ status = "QUEUED"
    /\ serverUp
    /\ status' = "RUNNING_V1"
    /\ UNCHANGED <<v2Used, watcherConnected, pendingReconcile,
                   notifierPending, waitPending, serverUp, restarts,
                   tentativesIssued, ttl, dstate>>

\* v1 eval returns static diagnostics; nib runs exactly one v2 self-repair
\* round. The canonical delegation must stay ACTIVE throughout.
EvalFailV1 ==
    /\ status = "RUNNING_V1"
    /\ ~v2Used
    /\ serverUp
    /\ status' = "RUNNING_V2"
    /\ v2Used' = TRUE
    /\ dstate' = IF PrematureRevokeDuringSelfRepair THEN ScheduleCanonical ELSE dstate
    /\ UNCHANGED <<watcherConnected, pendingReconcile, notifierPending,
                   waitPending, serverUp, restarts, tentativesIssued, ttl>>

\* Transient network/watch reconnect while the task is active. The canonical
\* delegation must not be revoked.
TransientDisconnect ==
    /\ status \in ActiveStatuses
    /\ watcherConnected
    /\ serverUp
    /\ watcherConnected' = FALSE
    /\ dstate' = IF PrematureRevokeDuringReconnect THEN ScheduleCanonical ELSE dstate
    /\ UNCHANGED <<status, v2Used, pendingReconcile, notifierPending,
                   waitPending, serverUp, restarts, tentativesIssued, ttl>>

TransientReconnect ==
    /\ status \in ActiveStatuses
    /\ ~watcherConnected
    /\ serverUp
    /\ watcherConnected' = TRUE
    /\ dstate' = IF PrematureRevokeDuringReconnect THEN ScheduleCanonical ELSE dstate
    /\ UNCHANGED <<status, v2Used, pendingReconcile, notifierPending,
                   waitPending, serverUp, restarts, tentativesIssued, ttl>>

WorkerSucceed ==
    /\ status \in {"RUNNING_V1", "RUNNING_V2"}
    /\ status' = "SUCCEEDED"
    /\ notifierPending' = serverUp
    /\ waitPending' = serverUp /\ watcherConnected
    /\ UNCHANGED <<v2Used, watcherConnected, pendingReconcile, serverUp,
                   restarts, tentativesIssued, ttl, dstate>>

WorkerFail ==
    /\ status \in {"RUNNING_V1", "RUNNING_V2"}
    /\ status' = "FAILED"
    /\ notifierPending' = serverUp
    /\ waitPending' = serverUp /\ watcherConnected
    /\ UNCHANGED <<v2Used, watcherConnected, pendingReconcile, serverUp,
                   restarts, tentativesIssued, ttl, dstate>>

\* Explicit user cancellation is allowed to revoke immediately.
CancelTask ==
    /\ status \in ActiveStatuses
    /\ serverUp
    /\ status' = "CANCELLED"
    /\ notifierPending' = FALSE
    /\ waitPending' = FALSE
    /\ pendingReconcile' = FALSE
    /\ dstate' =
        ScheduleTentatives(
            IF OutcomeRevocationEnabled("CANCELLED")
            THEN ScheduleCanonical
            ELSE dstate)
    /\ UNCHANGED <<v2Used, watcherConnected, serverUp, restarts,
                   tentativesIssued, ttl>>

\* ---------------------------------------------------------------------------
\* TerminalNotifier / WaitTask / idempotent retry / post-restart reconciliation
\* ---------------------------------------------------------------------------

TerminalNotifierDeliver ==
    /\ serverUp
    /\ status \in TerminalStatuses
    /\ notifierPending
    /\ notifierPending' = FALSE
    /\ dstate' =
        ScheduleTentatives(
            IF OutcomeRevocationEnabled(status) /\ RevokeOnTerminalNotifier
            THEN ScheduleCanonical
            ELSE dstate)
    /\ UNCHANGED <<status, v2Used, watcherConnected, pendingReconcile,
                   waitPending, serverUp, restarts, tentativesIssued, ttl>>

WaitTaskObserveTerminal ==
    /\ serverUp
    /\ status \in TerminalStatuses
    /\ waitPending
    /\ waitPending' = FALSE
    /\ dstate' =
        ScheduleTentatives(
            IF OutcomeRevocationEnabled(status) /\ RevokeOnWaitTask
            THEN ScheduleCanonical
            ELSE dstate)
    /\ UNCHANGED <<status, v2Used, watcherConnected, pendingReconcile,
                   notifierPending, serverUp, restarts, tentativesIssued, ttl>>

\* Idempotent retry with the same idempotency_key: a fresh tentative
\* delegation is issued, nib returns the existing task (same task id), and the
\* dispatcher adopts the canonical delegation. The unused tentative must be
\* revoked; an active canonical delegation must remain ACTIVE; a terminal
\* canonical delegation must be revoked.
RetrySubmit ==
    /\ serverUp
    /\ status # "ABSENT"
    /\ tentativesIssued < MaxDelegations - 1
    /\ LET newD == 2 + tentativesIssued IN
       /\ tentativesIssued' = tentativesIssued + 1
       /\ pendingReconcile' = FALSE
       /\ watcherConnected' = IF status \in ActiveStatuses THEN TRUE ELSE watcherConnected
       /\ dstate' =
            LET withTentative ==
                    [dstate EXCEPT ![newD] =
                        IF RevokeUnusedTentative THEN "PENDING" ELSE "ACTIVE"]
            IN IF status \in TerminalStatuses
               THEN (IF OutcomeRevocationEnabled(status) /\ RevokeOnRestartRetry
                     THEN ScheduleTentatives(ScheduleD(withTentative, 1))
                     ELSE ScheduleTentatives(withTentative))
               ELSE (IF PrematureRevokeDuringReconnect
                     THEN ScheduleTentatives(ScheduleD(withTentative, 1))
                     ELSE ScheduleTentatives(withTentative))
       /\ UNCHANGED <<status, v2Used, notifierPending, waitPending,
                      serverUp, restarts, ttl>>

WaitTaskReconnect ==
    /\ serverUp
    /\ status # "ABSENT"
    /\ ~watcherConnected
    /\ watcherConnected' = TRUE
    /\ pendingReconcile' = FALSE
    /\ dstate' =
        ScheduleTentatives(
            IF status \in TerminalStatuses
            THEN (IF OutcomeRevocationEnabled(status) /\ RevokeOnWaitReconnect
                  THEN ScheduleCanonical
                  ELSE dstate)
            ELSE (IF PrematureRevokeDuringReconnect
                  THEN ScheduleCanonical
                  ELSE dstate))
    /\ UNCHANGED <<status, v2Used, notifierPending, waitPending,
                   serverUp, restarts, tentativesIssued, ttl>>

ReconcileStatus ==
    /\ serverUp
    /\ status # "ABSENT"
    /\ pendingReconcile
    /\ pendingReconcile' = FALSE
    /\ watcherConnected' = (status \in ActiveStatuses)
    /\ dstate' =
        LET withTentatives == ScheduleTentatives(dstate)
        IN IF status \in TerminalStatuses
           THEN (IF OutcomeRevocationEnabled(status) /\ RevokeOnRestartReconcile
                 THEN ScheduleD(withTentatives, 1)
                 ELSE withTentatives)
           ELSE (IF PrematureRevokeDuringReconnect
                 THEN ScheduleD(withTentatives, 1)
                 ELSE withTentatives)
    /\ UNCHANGED <<status, v2Used, notifierPending, waitPending,
                   serverUp, restarts, tentativesIssued, ttl>>

\* ---------------------------------------------------------------------------
\* Cold crash/restart and revocation execution
\* ---------------------------------------------------------------------------

\* In-memory watchers, notifier callbacks, and pending revocation retry state
\* are lost. Pending revocations revert to ACTIVE until reconciliation re-arms
\* them; nib task state and the durable delegation store survive.
ServerCrash ==
    /\ serverUp
    /\ restarts < MaxRestarts
    /\ status # "ABSENT"
    /\ serverUp' = FALSE
    /\ watcherConnected' = FALSE
    /\ notifierPending' = FALSE
    /\ waitPending' = FALSE
    /\ dstate' = [d \in Delegations |->
                    IF dstate[d] = "PENDING" THEN "ACTIVE" ELSE dstate[d]]
    /\ UNCHANGED <<status, v2Used, pendingReconcile, restarts,
                   tentativesIssued, ttl>>

ServerRestart ==
    /\ ~serverUp
    /\ serverUp' = TRUE
    /\ restarts' = restarts + 1
    /\ watcherConnected' = FALSE
    /\ notifierPending' = FALSE
    /\ waitPending' = FALSE
    /\ pendingReconcile' = (status # "ABSENT")
    /\ UNCHANGED <<status, v2Used, tentativesIssued, ttl, dstate>>

ProcessRevocation ==
    /\ AllowRevocationLoop
    /\ \E d \in Delegations : dstate[d] = "PENDING"
    /\ dstate' = [d \in Delegations |->
                    IF dstate[d] = "PENDING" THEN "REVOKED" ELSE dstate[d]]
    /\ UNCHANGED <<status, v2Used, watcherConnected, pendingReconcile,
                   notifierPending, waitPending, serverUp, restarts,
                   tentativesIssued, ttl>>

\* Hard TTL upper bound: even if every revocation delivery path is lost, an
\* active canonical delegation becomes invalid when its TTL reaches zero.
Tick ==
    /\ ttl > 0
    /\ (dstate[1] = "ACTIVE" \/ dstate[1] = "PENDING")
    /\ ttl' = ttl - 1
    /\ dstate' = IF ttl = 1
                 THEN [dstate EXCEPT ![1] = "EXPIRED"]
                 ELSE dstate
    /\ UNCHANGED <<status, v2Used, watcherConnected, pendingReconcile,
                   notifierPending, waitPending, serverUp, restarts,
                   tentativesIssued>>

QuiescentIdle == UNCHANGED vars

Next ==
    \/ SubmitFirst
    \/ WorkerStart
    \/ EvalFailV1
    \/ TransientDisconnect
    \/ TransientReconnect
    \/ WorkerSucceed
    \/ WorkerFail
    \/ CancelTask
    \/ TerminalNotifierDeliver
    \/ WaitTaskObserveTerminal
    \/ RetrySubmit
    \/ WaitTaskReconnect
    \/ ReconcileStatus
    \/ ServerCrash
    \/ ServerRestart
    \/ ProcessRevocation
    \/ Tick
    \/ QuiescentIdle

TerminalObservation ==
    \/ TerminalNotifierDeliver
    \/ WaitTaskObserveTerminal

RecoveryAction ==
    \/ WaitTaskReconnect
    \/ ReconcileStatus
    \/ RetrySubmit

Fairness ==
    /\ WF_vars(ProcessRevocation)
    /\ WF_vars(ServerRestart)
    /\ WF_vars(TerminalObservation)
    /\ WF_vars(RecoveryAction)

Spec == Init /\ [][Next]_vars /\ Fairness

\* ---------------------------------------------------------------------------
\* Invariants and liveness property
\* ---------------------------------------------------------------------------

TypeOK ==
    /\ status \in Statuses
    /\ v2Used \in BOOLEAN
    /\ watcherConnected \in BOOLEAN
    /\ pendingReconcile \in BOOLEAN
    /\ notifierPending \in BOOLEAN
    /\ waitPending \in BOOLEAN
    /\ serverUp \in BOOLEAN
    /\ restarts \in 0..MaxRestarts
    /\ tentativesIssued \in 0..(MaxDelegations - 1)
    /\ ttl \in 0..MaxTTL
    /\ dstate \in [Delegations -> DStates]

\* Safety: an unused tentative delegation issued by an idempotent retry may
\* only remain ACTIVE while the server is down or a post-restart reconcile is
\* still pending. Otherwise it must be PENDING revocation (or already revoked).
NoLeakedTentativeDelegation ==
    \A d \in Tentatives :
        (Issued(d) /\ dstate[d] = "ACTIVE") =>
            (~serverUp \/ pendingReconcile \/ PendingRevocation(d))

\* Safety obligation: while the server is up, every terminal canonical task
\* outcome is either already revoked, explicitly pending revocation, awaiting
\* post-restart reconciliation, or has an armed TerminalNotifier/WaitTask
\* observation callback. A terminal outcome that drops all of these
\* obligations violates this invariant.
TerminalRevocationObligation ==
    /\ \A d \in Delegations :
        (Issued(d) /\ TerminalDelegation(d) /\ ~Expired(d) /\ serverUp /\ ~Revoked(d)) =>
            PendingRevocation(d) \/ pendingReconcile \/
            (d = 1 /\ (notifierPending \/ waitPending))
    /\ NoLeakedTentativeDelegation

\* Safety: an active task undergoing v1 -> v2 self-repair or a transient
\* reconnect must keep its canonical erya_dlg_ token ACTIVE. Only explicit
\* cancellation or TTL expiry may invalidate it before terminal completion.
RunningTaskNeverPrematurelyRevoked ==
    (status \in ActiveStatuses /\ ttl > 0) => dstate[1] = "ACTIVE"

\* Liveness: every terminal task outcome eventually revokes its canonical
\* erya_dlg_ token (or the hard TTL bound expires it). This covers
\* TerminalNotifier, WaitTask polling/reconnect, idempotent retry,
\* cancellation, and cold restarts with post-restart reconciliation.
DelegationRevokedOnEveryTerminalPath ==
    \A d \in Delegations :
        (Issued(d) /\ TerminalDelegation(d)) ~>
            (Revoked(d) \/ (d = 1 /\ Expired(d)))

====
