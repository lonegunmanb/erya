---- MODULE EryaCluster ----
EXTENDS Naturals, TLC

MaxInFlight == 2
MaxJournalCursor == 4

VARIABLES space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch
vars == <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch>>
TotalOutstanding == outbox_ch_space_to_journal + outbox_ch_catalog_to_journal + outbox_ch_space_to_catalog + outbox_ch_catalog_to_space + outbox_ch_host_to_via_proj

Init ==
    /\ space_revision = 0
    /\ obligated_ch_space_to_journal = 0
    /\ outbox_ch_space_to_journal = 0
    /\ acked_ch_space_to_journal = 0
    /\ delivered_ch_space_to_journal = 0
    /\ obligated_ch_catalog_to_journal = 0
    /\ outbox_ch_catalog_to_journal = 0
    /\ acked_ch_catalog_to_journal = 0
    /\ delivered_ch_catalog_to_journal = 0
    /\ obligated_ch_space_to_catalog = 0
    /\ outbox_ch_space_to_catalog = 0
    /\ acked_ch_space_to_catalog = 0
    /\ delivered_ch_space_to_catalog = 0
    /\ obligated_ch_catalog_to_space = 0
    /\ outbox_ch_catalog_to_space = 0
    /\ acked_ch_catalog_to_space = 0
    /\ delivered_ch_catalog_to_space = 0
    /\ obligated_ch_host_to_via_proj = 0
    /\ outbox_ch_host_to_via_proj = 0
    /\ acked_ch_host_to_via_proj = 0
    /\ delivered_ch_host_to_via_proj = 0
    /\ journal_cursor = 0
    /\ via_epoch = 0

CommitSpaceRevision ==
    /\ space_revision = 0
    /\ space_revision' = 1
    /\ obligated_ch_space_to_journal' = 1
    /\ obligated_ch_catalog_to_journal' = 1
    /\ obligated_ch_space_to_catalog' = 1
    /\ obligated_ch_catalog_to_space' = 1
    /\ obligated_ch_host_to_via_proj' = 1
    /\ UNCHANGED <<outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch>>

Enqueue_ch_space_to_journal ==
    /\ obligated_ch_space_to_journal > 0
    /\ TotalOutstanding < MaxInFlight
    /\ obligated_ch_space_to_journal' = (obligated_ch_space_to_journal - 1)
    /\ outbox_ch_space_to_journal' = (outbox_ch_space_to_journal + 1)
    /\ UNCHANGED <<space_revision, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch>>

Deliver_ch_space_to_journal ==
    /\ delivered_ch_space_to_journal < (acked_ch_space_to_journal + outbox_ch_space_to_journal)
    /\ delivered_ch_space_to_journal' = (delivered_ch_space_to_journal + 1)
    /\ journal_cursor' = (journal_cursor + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, via_epoch>>

Ack_ch_space_to_journal ==
    /\ acked_ch_space_to_journal < delivered_ch_space_to_journal
    /\ outbox_ch_space_to_journal' = (outbox_ch_space_to_journal - 1)
    /\ acked_ch_space_to_journal' = (acked_ch_space_to_journal + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch>>

DuplicateDeliver_ch_space_to_journal ==
    /\ delivered_ch_space_to_journal > 0
    /\ outbox_ch_space_to_journal > 0
    /\ UNCHANGED vars

TransientRetry_ch_space_to_journal ==
    /\ outbox_ch_space_to_journal > 0
    /\ UNCHANGED vars

Enqueue_ch_catalog_to_journal ==
    /\ obligated_ch_catalog_to_journal > 0
    /\ TotalOutstanding < MaxInFlight
    /\ obligated_ch_catalog_to_journal' = (obligated_ch_catalog_to_journal - 1)
    /\ outbox_ch_catalog_to_journal' = (outbox_ch_catalog_to_journal + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch>>

Deliver_ch_catalog_to_journal ==
    /\ delivered_ch_catalog_to_journal < (acked_ch_catalog_to_journal + outbox_ch_catalog_to_journal)
    /\ delivered_ch_catalog_to_journal' = (delivered_ch_catalog_to_journal + 1)
    /\ journal_cursor' = (journal_cursor + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, via_epoch>>

Ack_ch_catalog_to_journal ==
    /\ acked_ch_catalog_to_journal < delivered_ch_catalog_to_journal
    /\ outbox_ch_catalog_to_journal' = (outbox_ch_catalog_to_journal - 1)
    /\ acked_ch_catalog_to_journal' = (acked_ch_catalog_to_journal + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch>>

DuplicateDeliver_ch_catalog_to_journal ==
    /\ delivered_ch_catalog_to_journal > 0
    /\ outbox_ch_catalog_to_journal > 0
    /\ UNCHANGED vars

TransientRetry_ch_catalog_to_journal ==
    /\ outbox_ch_catalog_to_journal > 0
    /\ UNCHANGED vars

Enqueue_ch_space_to_catalog ==
    /\ obligated_ch_space_to_catalog > 0
    /\ TotalOutstanding < MaxInFlight
    /\ obligated_ch_space_to_catalog' = (obligated_ch_space_to_catalog - 1)
    /\ outbox_ch_space_to_catalog' = (outbox_ch_space_to_catalog + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch>>

Deliver_ch_space_to_catalog ==
    /\ delivered_ch_space_to_catalog < (acked_ch_space_to_catalog + outbox_ch_space_to_catalog)
    /\ delivered_ch_space_to_catalog' = (delivered_ch_space_to_catalog + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch>>

Ack_ch_space_to_catalog ==
    /\ acked_ch_space_to_catalog < delivered_ch_space_to_catalog
    /\ outbox_ch_space_to_catalog' = (outbox_ch_space_to_catalog - 1)
    /\ acked_ch_space_to_catalog' = (acked_ch_space_to_catalog + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch>>

DuplicateDeliver_ch_space_to_catalog ==
    /\ delivered_ch_space_to_catalog > 0
    /\ outbox_ch_space_to_catalog > 0
    /\ UNCHANGED vars

TransientRetry_ch_space_to_catalog ==
    /\ outbox_ch_space_to_catalog > 0
    /\ UNCHANGED vars

Enqueue_ch_catalog_to_space ==
    /\ obligated_ch_catalog_to_space > 0
    /\ TotalOutstanding < MaxInFlight
    /\ obligated_ch_catalog_to_space' = (obligated_ch_catalog_to_space - 1)
    /\ outbox_ch_catalog_to_space' = (outbox_ch_catalog_to_space + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch>>

Deliver_ch_catalog_to_space ==
    /\ delivered_ch_catalog_to_space < (acked_ch_catalog_to_space + outbox_ch_catalog_to_space)
    /\ delivered_ch_catalog_to_space' = (delivered_ch_catalog_to_space + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch>>

Ack_ch_catalog_to_space ==
    /\ acked_ch_catalog_to_space < delivered_ch_catalog_to_space
    /\ outbox_ch_catalog_to_space' = (outbox_ch_catalog_to_space - 1)
    /\ acked_ch_catalog_to_space' = (acked_ch_catalog_to_space + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch>>

DuplicateDeliver_ch_catalog_to_space ==
    /\ delivered_ch_catalog_to_space > 0
    /\ outbox_ch_catalog_to_space > 0
    /\ UNCHANGED vars

TransientRetry_ch_catalog_to_space ==
    /\ outbox_ch_catalog_to_space > 0
    /\ UNCHANGED vars

Enqueue_ch_host_to_via_proj ==
    /\ obligated_ch_host_to_via_proj > 0
    /\ TotalOutstanding < MaxInFlight
    /\ obligated_ch_host_to_via_proj' = (obligated_ch_host_to_via_proj - 1)
    /\ outbox_ch_host_to_via_proj' = (outbox_ch_host_to_via_proj + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, acked_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch>>

Deliver_ch_host_to_via_proj ==
    /\ delivered_ch_host_to_via_proj < (acked_ch_host_to_via_proj + outbox_ch_host_to_via_proj)
    /\ delivered_ch_host_to_via_proj' = (delivered_ch_host_to_via_proj + 1)
    /\ via_epoch' = (IF via_epoch < MaxInFlight THEN (via_epoch + 1) ELSE via_epoch)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, outbox_ch_host_to_via_proj, acked_ch_host_to_via_proj, journal_cursor>>

Ack_ch_host_to_via_proj ==
    /\ acked_ch_host_to_via_proj < delivered_ch_host_to_via_proj
    /\ outbox_ch_host_to_via_proj' = (outbox_ch_host_to_via_proj - 1)
    /\ acked_ch_host_to_via_proj' = (acked_ch_host_to_via_proj + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, obligated_ch_catalog_to_space, outbox_ch_catalog_to_space, acked_ch_catalog_to_space, delivered_ch_catalog_to_space, obligated_ch_host_to_via_proj, delivered_ch_host_to_via_proj, journal_cursor, via_epoch>>

DuplicateDeliver_ch_host_to_via_proj ==
    /\ delivered_ch_host_to_via_proj > 0
    /\ outbox_ch_host_to_via_proj > 0
    /\ UNCHANGED vars

TransientRetry_ch_host_to_via_proj ==
    /\ outbox_ch_host_to_via_proj > 0
    /\ UNCHANGED vars

ProgressSteps ==
    \/ CommitSpaceRevision
    \/ Enqueue_ch_space_to_journal
    \/ Deliver_ch_space_to_journal
    \/ Ack_ch_space_to_journal
    \/ Enqueue_ch_catalog_to_journal
    \/ Deliver_ch_catalog_to_journal
    \/ Ack_ch_catalog_to_journal
    \/ Enqueue_ch_space_to_catalog
    \/ Deliver_ch_space_to_catalog
    \/ Ack_ch_space_to_catalog
    \/ Enqueue_ch_catalog_to_space
    \/ Deliver_ch_catalog_to_space
    \/ Ack_ch_catalog_to_space
    \/ Enqueue_ch_host_to_via_proj
    \/ Deliver_ch_host_to_via_proj
    \/ Ack_ch_host_to_via_proj

StutterSteps ==
    \/ DuplicateDeliver_ch_space_to_journal
    \/ TransientRetry_ch_space_to_journal
    \/ DuplicateDeliver_ch_catalog_to_journal
    \/ TransientRetry_ch_catalog_to_journal
    \/ DuplicateDeliver_ch_space_to_catalog
    \/ TransientRetry_ch_space_to_catalog
    \/ DuplicateDeliver_ch_catalog_to_space
    \/ TransientRetry_ch_catalog_to_space
    \/ DuplicateDeliver_ch_host_to_via_proj
    \/ TransientRetry_ch_host_to_via_proj

QuiescentIdle ==
    /\ ~ENABLED ProgressSteps
    /\ UNCHANGED vars

Next ==
    \/ ProgressSteps
    \/ StutterSteps
    \/ QuiescentIdle

Spec ==
    /\ Init
    /\ [][Next]_vars
    /\ WF_vars(ProgressSteps)
    /\ WF_vars(Deliver_ch_space_to_journal)
    /\ WF_vars(Ack_ch_space_to_journal)
    /\ WF_vars(Deliver_ch_catalog_to_journal)
    /\ WF_vars(Ack_ch_catalog_to_journal)
    /\ WF_vars(Deliver_ch_space_to_catalog)
    /\ WF_vars(Ack_ch_space_to_catalog)
    /\ WF_vars(Deliver_ch_catalog_to_space)
    /\ WF_vars(Ack_ch_catalog_to_space)
    /\ WF_vars(Deliver_ch_host_to_via_proj)
    /\ WF_vars(Ack_ch_host_to_via_proj)

TypeOK ==
    /\ space_revision \in 0..1
    /\ obligated_ch_space_to_journal \in 0..1
    /\ outbox_ch_space_to_journal \in 0..MaxInFlight
    /\ acked_ch_space_to_journal \in 0..MaxInFlight
    /\ delivered_ch_space_to_journal \in 0..MaxInFlight
    /\ obligated_ch_catalog_to_journal \in 0..1
    /\ outbox_ch_catalog_to_journal \in 0..MaxInFlight
    /\ acked_ch_catalog_to_journal \in 0..MaxInFlight
    /\ delivered_ch_catalog_to_journal \in 0..MaxInFlight
    /\ obligated_ch_space_to_catalog \in 0..1
    /\ outbox_ch_space_to_catalog \in 0..MaxInFlight
    /\ acked_ch_space_to_catalog \in 0..MaxInFlight
    /\ delivered_ch_space_to_catalog \in 0..MaxInFlight
    /\ obligated_ch_catalog_to_space \in 0..1
    /\ outbox_ch_catalog_to_space \in 0..MaxInFlight
    /\ acked_ch_catalog_to_space \in 0..MaxInFlight
    /\ delivered_ch_catalog_to_space \in 0..MaxInFlight
    /\ obligated_ch_host_to_via_proj \in 0..1
    /\ outbox_ch_host_to_via_proj \in 0..MaxInFlight
    /\ acked_ch_host_to_via_proj \in 0..MaxInFlight
    /\ delivered_ch_host_to_via_proj \in 0..MaxInFlight
    /\ journal_cursor \in 0..MaxJournalCursor
    /\ via_epoch \in 0..MaxInFlight

InvOutstandingWithinMaxInFlight ==
    /\ TotalOutstanding <= MaxInFlight

InvAckedNeverExceedsDelivered ==
    /\ acked_ch_space_to_journal <= delivered_ch_space_to_journal
    /\ acked_ch_catalog_to_journal <= delivered_ch_catalog_to_journal
    /\ acked_ch_space_to_catalog <= delivered_ch_space_to_catalog
    /\ acked_ch_catalog_to_space <= delivered_ch_catalog_to_space
    /\ acked_ch_host_to_via_proj <= delivered_ch_host_to_via_proj

JournalAckedTotal ==
    acked_ch_space_to_journal + acked_ch_catalog_to_journal

InvJournalCursorMatchesAckedOutbox ==
    /\ (JournalAckedTotal <= journal_cursor)
    /\ (journal_cursor <= MaxJournalCursor)

AllObligationsDispatched ==
    /\ obligated_ch_space_to_journal = 0
    /\ obligated_ch_catalog_to_journal = 0
    /\ obligated_ch_space_to_catalog = 0
    /\ obligated_ch_catalog_to_space = 0
    /\ obligated_ch_host_to_via_proj = 0

AllOutboxDrained ==
    /\ outbox_ch_space_to_journal = 0
    /\ outbox_ch_catalog_to_journal = 0
    /\ outbox_ch_space_to_catalog = 0
    /\ outbox_ch_catalog_to_space = 0
    /\ outbox_ch_host_to_via_proj = 0

AllAckedDelivered ==
    /\ acked_ch_space_to_journal = delivered_ch_space_to_journal
    /\ acked_ch_space_to_journal > 0
    /\ acked_ch_catalog_to_journal = delivered_ch_catalog_to_journal
    /\ acked_ch_catalog_to_journal > 0
    /\ acked_ch_space_to_catalog = delivered_ch_space_to_catalog
    /\ acked_ch_space_to_catalog > 0
    /\ acked_ch_catalog_to_space = delivered_ch_catalog_to_space
    /\ acked_ch_catalog_to_space > 0
    /\ acked_ch_host_to_via_proj = delivered_ch_host_to_via_proj
    /\ acked_ch_host_to_via_proj > 0

ProjectionDelivered ==
    /\ via_epoch > 0

PipelineConverged ==
    /\ AllObligationsDispatched
    /\ AllOutboxDrained
    /\ AllAckedDelivered
    /\ ProjectionDelivered

LiveAllOutboxEventuallyDrained ==
    /\ ((outbox_ch_space_to_journal > 0) ~> (outbox_ch_space_to_journal = 0))
    /\ ((outbox_ch_catalog_to_journal > 0) ~> (outbox_ch_catalog_to_journal = 0))
    /\ ((outbox_ch_space_to_catalog > 0) ~> (outbox_ch_space_to_catalog = 0))
    /\ ((outbox_ch_catalog_to_space > 0) ~> (outbox_ch_catalog_to_space = 0))
    /\ ((outbox_ch_host_to_via_proj > 0) ~> (outbox_ch_host_to_via_proj = 0))

LiveCrossActorPipelineConverges ==
    /\ (space_revision = 0) ~> ((space_revision = 1) /\ PipelineConverged)

====
