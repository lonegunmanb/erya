---- MODULE EventJournal ----
EXTENDS Naturals, Sequences, FiniteSets, TLC

MsgIDs == {"m1", "m2"}
MaxSeen == 2
MaxEpoch == 3
MaxCursor == 4
ReminderNames == {}

VARIABLES epoch, cursor, seen_msg_i_ds, outbox, network, reminders
vars == <<epoch, cursor, seen_msg_i_ds, outbox, network, reminders>>

Init ==
    /\ epoch = 1
    /\ cursor = 0
    /\ seen_msg_i_ds = <<>>
    /\ outbox = <<>>
    /\ network = {}
    /\ reminders = {}

AppendBatch_RPC ==
    (((\E v_sf_AppendBatch_message_id \in {"m1", "m2"} : (\E v_sf_AppendBatch_events \in {"__unused__"} : (((Len(seen_msg_i_ds) < MaxSeen)) /\ ((cursor < MaxCursor)) /\ (~((\E i \in DOMAIN seen_msg_i_ds : seen_msg_i_ds[i] = v_sf_AppendBatch_message_id))) /\ (UNCHANGED epoch) /\ (cursor' = (cursor + 1)) /\ (seen_msg_i_ds' = Append(seen_msg_i_ds, v_sf_AppendBatch_message_id)) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)))) \/ (\E v_sf_AppendBatch_message_id \in {"m1", "m2"} : (\E v_sf_AppendBatch_events \in {"__unused__"} : (((Len(seen_msg_i_ds) < MaxSeen)) /\ ((cursor < MaxCursor)) /\ ((\E i \in DOMAIN seen_msg_i_ds : seen_msg_i_ds[i] = v_sf_AppendBatch_message_id)) /\ (UNCHANGED epoch) /\ (UNCHANGED cursor) /\ (UNCHANGED seen_msg_i_ds) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)))) \/ (\E v_sf_AppendBatch_message_id \in {"m1", "m2"} : (\E v_sf_AppendBatch_events \in {"__unused__"} : (((Len(seen_msg_i_ds) < MaxSeen)) /\ ((cursor < MaxCursor)) /\ (UNCHANGED epoch) /\ (UNCHANGED cursor) /\ (UNCHANGED seen_msg_i_ds) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))))

RotateEpoch_RPC ==
    ((\E v_sf_RotateEpoch_reason \in {"__unused__"} : (((epoch < MaxEpoch)) /\ (epoch' = (epoch + 1)) /\ (UNCHANGED cursor) /\ (UNCHANGED seen_msg_i_ds) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))

RetryHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED epoch)
    /\ (UNCHANGED cursor)
    /\ (UNCHANGED seen_msg_i_ds)
    /\ (UNCHANGED outbox)
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)

AckHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED epoch)
    /\ (UNCHANGED cursor)
    /\ (UNCHANGED seen_msg_i_ds)
    /\ (outbox' = Tail(outbox))
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)

SettleNetworkMsg ==
    (\E msg \in network : (((network /= {})) /\ (UNCHANGED epoch) /\ (UNCHANGED cursor) /\ (UNCHANGED seen_msg_i_ds) /\ (UNCHANGED outbox) /\ (network' = (network \ {msg})) /\ (UNCHANGED reminders)))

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

EpochAlwaysPositive ==
    (epoch >= 1)

SeenRequiresPositiveCursor ==
    (((Len(seen_msg_i_ds) > 0)) => ((cursor >= 1)))

====
