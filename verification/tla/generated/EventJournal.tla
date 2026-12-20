---- MODULE EventJournal ----
EXTENDS Naturals, Sequences, FiniteSets, TLC

MsgIDs == {"m1", "m2"}
MaxSeen == 2
MaxEpoch == 3
MaxCursor == 4
ReminderNames == {}

VARIABLES epoch, cursor, seen_msg_i_ds, outbox, network, reminders, sf_AppendBatch_message_id, sf_AppendBatch_events, sf_RotateEpoch_reason
vars == <<epoch, cursor, seen_msg_i_ds, outbox, network, reminders, sf_AppendBatch_message_id, sf_AppendBatch_events, sf_RotateEpoch_reason>>

Init ==
    /\ epoch = 1
    /\ cursor = 0
    /\ seen_msg_i_ds = <<>>
    /\ outbox = <<>>
    /\ network = {}
    /\ reminders = {}
    /\ sf_AppendBatch_message_id = "m1"
    /\ sf_AppendBatch_events = "COMMITTED"
    /\ sf_RotateEpoch_reason = "COMMITTED"

AppendBatch_RPC ==
    (((\E v_sf_AppendBatch_message_id \in {"m1", "m2"} : (\E v_sf_AppendBatch_events \in {"COMMITTED", "DUPLICATE", "NOOP", "ROTATED", "m1", "m2"} : (((Len(seen_msg_i_ds) < MaxSeen)) /\ ((cursor < MaxCursor)) /\ (~((\E i \in DOMAIN seen_msg_i_ds : seen_msg_i_ds[i] = v_sf_AppendBatch_message_id))) /\ (UNCHANGED epoch) /\ (cursor' = (cursor + 1)) /\ (seen_msg_i_ds' = Append(seen_msg_i_ds, v_sf_AppendBatch_message_id)) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (sf_AppendBatch_message_id' = v_sf_AppendBatch_message_id) /\ (sf_AppendBatch_events' = v_sf_AppendBatch_events) /\ (UNCHANGED sf_RotateEpoch_reason)))) \/ (\E v_sf_AppendBatch_message_id \in {"m1", "m2"} : (\E v_sf_AppendBatch_events \in {"COMMITTED", "DUPLICATE", "NOOP", "ROTATED", "m1", "m2"} : (((Len(seen_msg_i_ds) < MaxSeen)) /\ ((cursor < MaxCursor)) /\ ((\E i \in DOMAIN seen_msg_i_ds : seen_msg_i_ds[i] = v_sf_AppendBatch_message_id)) /\ (UNCHANGED epoch) /\ (UNCHANGED cursor) /\ (UNCHANGED seen_msg_i_ds) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (sf_AppendBatch_message_id' = v_sf_AppendBatch_message_id) /\ (sf_AppendBatch_events' = v_sf_AppendBatch_events) /\ (UNCHANGED sf_RotateEpoch_reason)))) \/ (\E v_sf_AppendBatch_message_id \in {"m1", "m2"} : (\E v_sf_AppendBatch_events \in {"COMMITTED", "DUPLICATE", "NOOP", "ROTATED", "m1", "m2"} : (((Len(seen_msg_i_ds) < MaxSeen)) /\ ((cursor < MaxCursor)) /\ (UNCHANGED epoch) /\ (UNCHANGED cursor) /\ (UNCHANGED seen_msg_i_ds) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (sf_AppendBatch_message_id' = v_sf_AppendBatch_message_id) /\ (sf_AppendBatch_events' = v_sf_AppendBatch_events) /\ (UNCHANGED sf_RotateEpoch_reason))))))

RotateEpoch_RPC ==
    ((\E v_sf_RotateEpoch_reason \in {"COMMITTED", "DUPLICATE", "NOOP", "ROTATED", "m1", "m2"} : (((epoch < MaxEpoch)) /\ (epoch' = (epoch + 1)) /\ (UNCHANGED cursor) /\ (UNCHANGED seen_msg_i_ds) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED sf_AppendBatch_message_id) /\ (UNCHANGED sf_AppendBatch_events) /\ (sf_RotateEpoch_reason' = v_sf_RotateEpoch_reason))))

RetryHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED epoch)
    /\ (UNCHANGED cursor)
    /\ (UNCHANGED seen_msg_i_ds)
    /\ (UNCHANGED outbox)
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED sf_AppendBatch_message_id)
    /\ (UNCHANGED sf_AppendBatch_events)
    /\ (UNCHANGED sf_RotateEpoch_reason)

AckHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED epoch)
    /\ (UNCHANGED cursor)
    /\ (UNCHANGED seen_msg_i_ds)
    /\ (outbox' = Tail(outbox))
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED sf_AppendBatch_message_id)
    /\ (UNCHANGED sf_AppendBatch_events)
    /\ (UNCHANGED sf_RotateEpoch_reason)

SettleNetworkMsg ==
    (\E msg \in network : (((network /= {})) /\ (UNCHANGED epoch) /\ (UNCHANGED cursor) /\ (UNCHANGED seen_msg_i_ds) /\ (UNCHANGED outbox) /\ (network' = (network \ {msg})) /\ (UNCHANGED reminders) /\ (UNCHANGED sf_AppendBatch_message_id) /\ (UNCHANGED sf_AppendBatch_events) /\ (UNCHANGED sf_RotateEpoch_reason)))

AllInternalIdle ==
    /\ (Len(outbox) = 0)
    /\ (network = {})

QuiescentIdle ==
    /\ (AllInternalIdle)
    /\ (reminders = {})
    /\ (UNCHANGED vars)

Next ==
    \/ AppendBatch_RPC
    \/ RotateEpoch_RPC
    \/ RetryHeadOutbox
    \/ AckHeadOutbox
    \/ SettleNetworkMsg
    \/ QuiescentIdle

Spec ==
    /\ Init
    /\ [][Next]_vars
    /\ WF_vars(AckHeadOutbox)
    /\ WF_vars(SettleNetworkMsg)

TypeOK ==
    /\ (epoch \in 0..3)
    /\ (cursor \in 0..4)
    /\ (seen_msg_i_ds \in Seq({"m1", "m2"}) /\ Len(seen_msg_i_ds) <= MaxSeen)
    /\ (outbox = <<>>)
    /\ (network = {})
    /\ (reminders \subseteq ReminderNames)
    /\ (sf_AppendBatch_message_id \in {"m1", "m2"})
    /\ (sf_AppendBatch_events \in {"COMMITTED", "DUPLICATE", "NOOP", "ROTATED", "m1", "m2"})
    /\ (sf_RotateEpoch_reason \in {"COMMITTED", "DUPLICATE", "NOOP", "ROTATED", "m1", "m2"})

EpochAlwaysPositive ==
    (epoch >= 1)

SeenRequiresPositiveCursor ==
    (((Len(seen_msg_i_ds) > 0)) => ((cursor >= 1)))

====
