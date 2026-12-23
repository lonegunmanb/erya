---- MODULE EryaCluster ----
EXTENDS Naturals, TLC

MaxInFlight == 2
MaxJournalCursor == 4

VARIABLES space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, journal_cursor, via_epoch
vars == <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, journal_cursor, via_epoch>>
TotalOutstanding == outbox_ch_space_to_journal + outbox_ch_catalog_to_journal + outbox_ch_space_to_catalog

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
    /\ journal_cursor = 0
    /\ via_epoch = 0

CommitSpaceRevision ==
    /\ space_revision = 0
    /\ space_revision' = 1
    /\ obligated_ch_space_to_journal' = 1
    /\ obligated_ch_catalog_to_journal' = 1
    /\ obligated_ch_space_to_catalog' = 1
    /\ UNCHANGED <<outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, journal_cursor, via_epoch>>

Enqueue_ch_space_to_journal ==
    /\ obligated_ch_space_to_journal > 0
    /\ TotalOutstanding < MaxInFlight
    /\ obligated_ch_space_to_journal' = (obligated_ch_space_to_journal - 1)
    /\ outbox_ch_space_to_journal' = (outbox_ch_space_to_journal + 1)
    /\ UNCHANGED <<space_revision, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, journal_cursor, via_epoch>>

Deliver_ch_space_to_journal ==
    /\ delivered_ch_space_to_journal < (acked_ch_space_to_journal + outbox_ch_space_to_journal)
    /\ delivered_ch_space_to_journal' = (delivered_ch_space_to_journal + 1)
    /\ journal_cursor' = (journal_cursor + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, via_epoch>>

Ack_ch_space_to_journal ==
    /\ acked_ch_space_to_journal < delivered_ch_space_to_journal
    /\ outbox_ch_space_to_journal' = (outbox_ch_space_to_journal - 1)
    /\ acked_ch_space_to_journal' = (acked_ch_space_to_journal + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, journal_cursor, via_epoch>>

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
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, journal_cursor, via_epoch>>

Deliver_ch_catalog_to_journal ==
    /\ delivered_ch_catalog_to_journal < (acked_ch_catalog_to_journal + outbox_ch_catalog_to_journal)
    /\ delivered_ch_catalog_to_journal' = (delivered_ch_catalog_to_journal + 1)
    /\ journal_cursor' = (journal_cursor + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, via_epoch>>

Ack_ch_catalog_to_journal ==
    /\ acked_ch_catalog_to_journal < delivered_ch_catalog_to_journal
    /\ outbox_ch_catalog_to_journal' = (outbox_ch_catalog_to_journal - 1)
    /\ acked_ch_catalog_to_journal' = (acked_ch_catalog_to_journal + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, journal_cursor, via_epoch>>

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
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, acked_ch_space_to_catalog, delivered_ch_space_to_catalog, journal_cursor, via_epoch>>

Deliver_ch_space_to_catalog ==
    /\ delivered_ch_space_to_catalog < (acked_ch_space_to_catalog + outbox_ch_space_to_catalog)
    /\ delivered_ch_space_to_catalog' = (delivered_ch_space_to_catalog + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, outbox_ch_space_to_catalog, acked_ch_space_to_catalog, journal_cursor, via_epoch>>

Ack_ch_space_to_catalog ==
    /\ acked_ch_space_to_catalog < delivered_ch_space_to_catalog
    /\ outbox_ch_space_to_catalog' = (outbox_ch_space_to_catalog - 1)
    /\ acked_ch_space_to_catalog' = (acked_ch_space_to_catalog + 1)
    /\ UNCHANGED <<space_revision, obligated_ch_space_to_journal, outbox_ch_space_to_journal, acked_ch_space_to_journal, delivered_ch_space_to_journal, obligated_ch_catalog_to_journal, outbox_ch_catalog_to_journal, acked_ch_catalog_to_journal, delivered_ch_catalog_to_journal, obligated_ch_space_to_catalog, delivered_ch_space_to_catalog, journal_cursor, via_epoch>>

DuplicateDeliver_ch_space_to_catalog ==
    /\ delivered_ch_space_to_catalog > 0
    /\ outbox_ch_space_to_catalog > 0
    /\ UNCHANGED vars

TransientRetry_ch_space_to_catalog ==
    /\ outbox_ch_space_to_catalog > 0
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

StutterSteps ==
    \/ DuplicateDeliver_ch_space_to_journal
    \/ TransientRetry_ch_space_to_journal
    \/ DuplicateDeliver_ch_catalog_to_journal
    \/ TransientRetry_ch_catalog_to_journal
    \/ DuplicateDeliver_ch_space_to_catalog
    \/ TransientRetry_ch_space_to_catalog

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
    /\ journal_cursor \in 0..MaxJournalCursor
    /\ via_epoch \in 0..MaxInFlight

InvOutstandingWithinMaxInFlight ==
    /\ TotalOutstanding <= MaxInFlight

InvAckedNeverExceedsDelivered ==
    /\ acked_ch_space_to_journal <= delivered_ch_space_to_journal
    /\ acked_ch_catalog_to_journal <= delivered_ch_catalog_to_journal
    /\ acked_ch_space_to_catalog <= delivered_ch_space_to_catalog

JournalAckedTotal ==
    acked_ch_space_to_journal + acked_ch_catalog_to_journal

InvJournalCursorMatchesAckedOutbox ==
    /\ (JournalAckedTotal <= journal_cursor)
    /\ (journal_cursor <= MaxJournalCursor)

AllObligationsDispatched ==
    /\ obligated_ch_space_to_journal = 0
    /\ obligated_ch_catalog_to_journal = 0
    /\ obligated_ch_space_to_catalog = 0

AllOutboxDrained ==
    /\ outbox_ch_space_to_journal = 0
    /\ outbox_ch_catalog_to_journal = 0
    /\ outbox_ch_space_to_catalog = 0

AllAckedDelivered ==
    /\ acked_ch_space_to_journal = delivered_ch_space_to_journal
    /\ acked_ch_space_to_journal > 0
    /\ acked_ch_catalog_to_journal = delivered_ch_catalog_to_journal
    /\ acked_ch_catalog_to_journal > 0
    /\ acked_ch_space_to_catalog = delivered_ch_space_to_catalog
    /\ acked_ch_space_to_catalog > 0

ProjectionDelivered ==
    TRUE

PipelineConverged ==
    /\ AllObligationsDispatched
    /\ AllOutboxDrained
    /\ AllAckedDelivered
    /\ ProjectionDelivered

LiveAllOutboxEventuallyDrained ==
    /\ ((outbox_ch_space_to_journal > 0) ~> (outbox_ch_space_to_journal = 0))
    /\ ((outbox_ch_catalog_to_journal > 0) ~> (outbox_ch_catalog_to_journal = 0))
    /\ ((outbox_ch_space_to_catalog > 0) ~> (outbox_ch_space_to_catalog = 0))

LiveCrossActorPipelineConverges ==
    /\ (space_revision = 0) ~> ((space_revision = 1) /\ PipelineConverged)

====
