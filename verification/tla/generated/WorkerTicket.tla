---- MODULE WorkerTicket ----
EXTENDS Naturals, Sequences, FiniteSets, TLC

Tickets == {"t1", "t2"}
MaxQueue == 2
MaxOutbox == 2
ReminderNames == {"ticket-outbox-ack", "ticket-poll"}
OutboxMsg == [boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendEvent"}, payload : [ticket_id : {"t1", "t2"}]]

VARIABLES phase, in_flight, queue, outbox, network, reminders, sf_Submit_pc, sf_Submit_ticket_id, sf_Dispatch_pc, sf_Dispatch_head, sf_Dispatch_ok, sf_Dispatch_err, sf_wake_Dispatch
vars == <<phase, in_flight, queue, outbox, network, reminders, sf_Submit_pc, sf_Submit_ticket_id, sf_Dispatch_pc, sf_Dispatch_head, sf_Dispatch_ok, sf_Dispatch_err, sf_wake_Dispatch>>

Init ==
    /\ phase = "IDLE"
    /\ in_flight = "none"
    /\ queue = <<>>
    /\ outbox = <<>>
    /\ network = {}
    /\ reminders = {}
    /\ sf_Submit_pc = "IDLE"
    /\ sf_Submit_ticket_id = "t1"
    /\ sf_Dispatch_pc = "IDLE"
    /\ sf_Dispatch_head = "t1"
    /\ sf_Dispatch_ok = FALSE
    /\ sf_Dispatch_err = FALSE
    /\ sf_wake_Dispatch = FALSE

Submit_RPC ==
    (sf_Submit_pc = "IDLE") /\ (sf_Dispatch_pc = "IDLE") /\ (sf_wake_Dispatch = FALSE) /\ (((\E v_sf_Submit_ticket_id \in {"t1", "t2"} : (((Len(queue) < MaxQueue)) /\ ((~((\E i \in DOMAIN queue : queue[i] = v_sf_Submit_ticket_id)) /\ (in_flight /= v_sf_Submit_ticket_id))) /\ ((v_sf_Submit_ticket_id /= "none")) /\ (UNCHANGED phase) /\ (UNCHANGED in_flight) /\ (queue' = Append(queue, v_sf_Submit_ticket_id)) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (sf_Submit_pc' = "STAGE_1") /\ (sf_Submit_ticket_id' = v_sf_Submit_ticket_id) /\ (UNCHANGED sf_Dispatch_pc) /\ (UNCHANGED sf_Dispatch_head) /\ (UNCHANGED sf_Dispatch_ok) /\ (UNCHANGED sf_Dispatch_err) /\ (sf_wake_Dispatch' = TRUE))) \/ (\E v_sf_Submit_ticket_id \in {"t1", "t2"} : (((Len(queue) < MaxQueue)) /\ ((~((\E i \in DOMAIN queue : queue[i] = v_sf_Submit_ticket_id)) /\ (in_flight /= v_sf_Submit_ticket_id))) /\ (UNCHANGED phase) /\ (UNCHANGED in_flight) /\ (UNCHANGED queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (sf_Submit_pc' = "IDLE") /\ (sf_Submit_ticket_id' = v_sf_Submit_ticket_id) /\ (UNCHANGED sf_Dispatch_pc) /\ (UNCHANGED sf_Dispatch_head) /\ (UNCHANGED sf_Dispatch_ok) /\ (UNCHANGED sf_Dispatch_err) /\ (UNCHANGED sf_wake_Dispatch)))))

Submit_Stage1 ==
    (sf_Submit_pc = "STAGE_1") /\ (((UNCHANGED phase) /\ (UNCHANGED in_flight) /\ (UNCHANGED queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (sf_Submit_pc' = "IDLE") /\ (UNCHANGED sf_Submit_ticket_id) /\ (UNCHANGED sf_Dispatch_pc) /\ (UNCHANGED sf_Dispatch_head) /\ (UNCHANGED sf_Dispatch_ok) /\ (UNCHANGED sf_Dispatch_err) /\ (UNCHANGED sf_wake_Dispatch)))

Dispatch_Entry ==
    (sf_Dispatch_pc = "IDLE") /\ ((sf_wake_Dispatch = TRUE) \/ ("ticket-poll" \in reminders)) /\ ((((((phase = "IDLE") /\ (in_flight = "none")) /\ (Len(queue) > 0))) /\ (phase' = "RUNNING") /\ (in_flight' = Head(queue)) /\ (queue' = Tail(queue)) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (reminders' = ((reminders) \cup {"ticket-poll"})) /\ (UNCHANGED sf_Submit_pc) /\ (UNCHANGED sf_Submit_ticket_id) /\ (sf_Dispatch_pc' = "STAGE_1") /\ (sf_Dispatch_head' = Head(queue)) /\ (UNCHANGED sf_Dispatch_ok) /\ (UNCHANGED sf_Dispatch_err) /\ (sf_wake_Dispatch' = FALSE)))

Dispatch_Stage1 ==
    (sf_Dispatch_pc = "STAGE_1") /\ ((\E v_sf_Dispatch_ok \in BOOLEAN : (\E v_sf_Dispatch_err \in BOOLEAN : ((UNCHANGED phase) /\ (UNCHANGED in_flight) /\ (UNCHANGED queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED sf_Submit_pc) /\ (UNCHANGED sf_Submit_ticket_id) /\ (sf_Dispatch_pc' = "STAGE_2") /\ (UNCHANGED sf_Dispatch_head) /\ (sf_Dispatch_ok' = v_sf_Dispatch_ok) /\ (sf_Dispatch_err' = v_sf_Dispatch_err) /\ (UNCHANGED sf_wake_Dispatch)))))

Dispatch_Stage2 ==
    (sf_Dispatch_pc = "STAGE_2") /\ ((((((phase = "RUNNING") /\ (in_flight = sf_Dispatch_head))) /\ (((((sf_Dispatch_err) = FALSE) /\ sf_Dispatch_ok))) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ (phase' = "IDLE") /\ (in_flight' = "none") /\ (UNCHANGED queue) /\ (outbox' = Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendEvent", payload |-> [ticket_id |-> sf_Dispatch_head]])) /\ (UNCHANGED network) /\ (reminders' = ((reminders) \ {"ticket-poll"})) /\ (UNCHANGED sf_Submit_pc) /\ (UNCHANGED sf_Submit_ticket_id) /\ (sf_Dispatch_pc' = "STAGE_3") /\ (UNCHANGED sf_Dispatch_head) /\ (UNCHANGED sf_Dispatch_ok) /\ (UNCHANGED sf_Dispatch_err) /\ (UNCHANGED sf_wake_Dispatch)) \/ ((((phase = "RUNNING") /\ (in_flight = sf_Dispatch_head))) /\ ((~((((sf_Dispatch_err) = FALSE) /\ sf_Dispatch_ok)))) /\ (phase' = "IDLE") /\ (in_flight' = "none") /\ (UNCHANGED queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (reminders' = ((reminders) \ {"ticket-poll"})) /\ (UNCHANGED sf_Submit_pc) /\ (UNCHANGED sf_Submit_ticket_id) /\ (sf_Dispatch_pc' = "STAGE_3") /\ (UNCHANGED sf_Dispatch_head) /\ (UNCHANGED sf_Dispatch_ok) /\ (UNCHANGED sf_Dispatch_err) /\ (UNCHANGED sf_wake_Dispatch))))

Dispatch_Stage3 ==
    (sf_Dispatch_pc = "STAGE_3") /\ ((((((Len(queue) > 0))) /\ (UNCHANGED phase) /\ (UNCHANGED in_flight) /\ (UNCHANGED queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED sf_Submit_pc) /\ (UNCHANGED sf_Submit_ticket_id) /\ (sf_Dispatch_pc' = "STAGE_4") /\ (UNCHANGED sf_Dispatch_head) /\ (UNCHANGED sf_Dispatch_ok) /\ (UNCHANGED sf_Dispatch_err) /\ (sf_wake_Dispatch' = TRUE)) \/ (((~((Len(queue) > 0)))) /\ (UNCHANGED phase) /\ (UNCHANGED in_flight) /\ (UNCHANGED queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED sf_Submit_pc) /\ (UNCHANGED sf_Submit_ticket_id) /\ (sf_Dispatch_pc' = "STAGE_4") /\ (UNCHANGED sf_Dispatch_head) /\ (UNCHANGED sf_Dispatch_ok) /\ (UNCHANGED sf_Dispatch_err) /\ (UNCHANGED sf_wake_Dispatch))))

Dispatch_Stage4 ==
    (sf_Dispatch_pc = "STAGE_4") /\ (((UNCHANGED phase) /\ (UNCHANGED in_flight) /\ (UNCHANGED queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED sf_Submit_pc) /\ (UNCHANGED sf_Submit_ticket_id) /\ (sf_Dispatch_pc' = "IDLE") /\ (UNCHANGED sf_Dispatch_head) /\ (UNCHANGED sf_Dispatch_ok) /\ (UNCHANGED sf_Dispatch_err) /\ (UNCHANGED sf_wake_Dispatch)))

RetryHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED phase)
    /\ (UNCHANGED in_flight)
    /\ (UNCHANGED queue)
    /\ (UNCHANGED outbox)
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED sf_Submit_pc)
    /\ (UNCHANGED sf_Submit_ticket_id)
    /\ (UNCHANGED sf_Dispatch_pc)
    /\ (UNCHANGED sf_Dispatch_head)
    /\ (UNCHANGED sf_Dispatch_ok)
    /\ (UNCHANGED sf_Dispatch_err)
    /\ (UNCHANGED sf_wake_Dispatch)

AckHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED phase)
    /\ (UNCHANGED in_flight)
    /\ (UNCHANGED queue)
    /\ (outbox' = Tail(outbox))
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED sf_Submit_pc)
    /\ (UNCHANGED sf_Submit_ticket_id)
    /\ (UNCHANGED sf_Dispatch_pc)
    /\ (UNCHANGED sf_Dispatch_head)
    /\ (UNCHANGED sf_Dispatch_ok)
    /\ (UNCHANGED sf_Dispatch_err)
    /\ (UNCHANGED sf_wake_Dispatch)

SettleNetworkMsg ==
    (\E msg \in network : (((network /= {})) /\ (UNCHANGED phase) /\ (UNCHANGED in_flight) /\ (UNCHANGED queue) /\ (UNCHANGED outbox) /\ (network' = (network \ {msg})) /\ (UNCHANGED reminders) /\ (UNCHANGED sf_Submit_pc) /\ (UNCHANGED sf_Submit_ticket_id) /\ (UNCHANGED sf_Dispatch_pc) /\ (UNCHANGED sf_Dispatch_head) /\ (UNCHANGED sf_Dispatch_ok) /\ (UNCHANGED sf_Dispatch_err) /\ (UNCHANGED sf_wake_Dispatch)))

FireReminder_ticket_poll ==
    /\ ("ticket-poll" \in reminders)
    /\ (sf_Dispatch_pc = "IDLE")
    /\ (sf_wake_Dispatch = FALSE)
    /\ (UNCHANGED phase)
    /\ (UNCHANGED in_flight)
    /\ (UNCHANGED queue)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED sf_Submit_pc)
    /\ (UNCHANGED sf_Submit_ticket_id)
    /\ (UNCHANGED sf_Dispatch_pc)
    /\ (UNCHANGED sf_Dispatch_head)
    /\ (UNCHANGED sf_Dispatch_ok)
    /\ (UNCHANGED sf_Dispatch_err)
    /\ (sf_wake_Dispatch' = TRUE)

AllInternalIdle ==
    /\ (Len(outbox) = 0)
    /\ (network = {})
    /\ (sf_Submit_pc = "IDLE")
    /\ (sf_Dispatch_pc = "IDLE")
    /\ (sf_wake_Dispatch = FALSE)

QuiescentIdle ==
    /\ (AllInternalIdle)
    /\ (reminders = {})
    /\ (UNCHANGED vars)

Next ==
    \/ Submit_RPC
    \/ Submit_Stage1
    \/ Dispatch_Entry
    \/ Dispatch_Stage1
    \/ Dispatch_Stage2
    \/ Dispatch_Stage3
    \/ Dispatch_Stage4
    \/ RetryHeadOutbox
    \/ AckHeadOutbox
    \/ SettleNetworkMsg
    \/ FireReminder_ticket_poll
    \/ QuiescentIdle

Spec ==
    /\ Init
    /\ [][Next]_vars
    /\ WF_vars(AckHeadOutbox)
    /\ WF_vars(SettleNetworkMsg)
    /\ WF_vars(Submit_Stage1)
    /\ WF_vars(Dispatch_Entry)
    /\ WF_vars(Dispatch_Stage1)
    /\ WF_vars(Dispatch_Stage2)
    /\ WF_vars(Dispatch_Stage3)
    /\ WF_vars(Dispatch_Stage4)
    /\ WF_vars(FireReminder_ticket_poll)

TypeOK ==
    /\ (phase \in {"IDLE", "RUNNING"})
    /\ (in_flight \in {"none", "t1", "t2"})
    /\ (queue \in Seq({"t1", "t2"}) /\ Len(queue) <= MaxQueue)
    /\ ((outbox \in Seq(OutboxMsg)) /\ (Len(outbox) <= MaxOutbox))
    /\ (network \subseteq OutboxMsg)
    /\ (reminders \subseteq ReminderNames)
    /\ (sf_Submit_pc \in {"IDLE", "STAGE_1"})
    /\ (sf_Submit_ticket_id \in {"t1", "t2"})
    /\ (sf_Dispatch_pc \in {"IDLE", "STAGE_1", "STAGE_2", "STAGE_3", "STAGE_4"})
    /\ (sf_Dispatch_head \in {"t1", "t2"})
    /\ (sf_Dispatch_ok \in BOOLEAN)
    /\ (sf_Dispatch_err \in BOOLEAN)
    /\ (sf_wake_Dispatch \in BOOLEAN)

NoIdleWithInFlight ==
    (((phase = "IDLE")) => ((in_flight = "none")))

QueuedTicketEventuallyDrains ==
    (((\E i \in DOMAIN queue : queue[i] = "t1")) ~> ((~((\E i \in DOMAIN queue : queue[i] = "t1")) /\ (in_flight /= "t1"))))

====
