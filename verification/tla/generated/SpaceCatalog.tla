---- MODULE SpaceCatalog ----
EXTENDS Naturals, Sequences, FiniteSets, TLC

Spaces == {"/general", "/sales"}
Ops == {"op1", "op2"}
MaxEpoch == 3
MaxOutbox == 4
ReminderNames == {"catalog-op-timeout", "catalog-outbox-ack"}
OutboxMsg == ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [space_path : {"/general", "/sales"}]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [space_path : {"/general", "/sales"}]]) \cup ([boundary : {"CATALOG_TO_SPACE"}, target_actor : {"SpaceActor"}, target_id : {"/general", "/sales"}, target_method : {"ApplyLinkFence"}, payload : [space_path : {"/general", "/sales"}]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [space_path : {"/general", "/sales"}]]) \cup ([boundary : {"CATALOG_TO_SPACE"}, target_actor : {"SpaceActor"}, target_id : {"/general", "/sales"}, target_method : {"ReceiveProjection"}, payload : [space_path : {"/general", "/sales"}]]) \cup ([boundary : {"CATALOG_TO_SPACE"}, target_actor : {"SpaceActor"}, target_id : {"/general", "/sales"}, target_method : {"ApplyLinkFence"}, payload : [space_path : {"/general", "/sales"}]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [op_id : {"none", "op1", "op2"}]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [op_id : {"none", "op1", "op2"}]]) \cup ([boundary : {"CATALOG_TO_SPACE"}, target_actor : {"SpaceActor"}, target_id : {"/general", "/sales"}, target_method : {"ApplyLinkFence"}, payload : [space_path : {"/general", "/sales"}]]) \cup ([boundary : {"CATALOG_TO_SPACE"}, target_actor : {"SpaceActor"}, target_id : {"/general", "/sales"}, target_method : {"ApplyLinkFence"}, payload : [space_path : {"/general", "/sales"}]])

VARIABLES phase, in_flight_op, epoch, outbox, network, reminders, deadline_catalog_op_timeout, sf_BeginCoordination_pc, sf_FinishCoordination_pc, sf_FinishCoordination_op, sf_wake_FinishCoordination
vars == <<phase, in_flight_op, epoch, outbox, network, reminders, deadline_catalog_op_timeout, sf_BeginCoordination_pc, sf_FinishCoordination_pc, sf_FinishCoordination_op, sf_wake_FinishCoordination>>

Init ==
    /\ phase = "IDLE"
    /\ in_flight_op = "none"
    /\ epoch = 1
    /\ outbox = <<>>
    /\ network = {}
    /\ reminders = {}
    /\ deadline_catalog_op_timeout = "none"
    /\ sf_BeginCoordination_pc = "IDLE"
    /\ sf_FinishCoordination_pc = "IDLE"
    /\ sf_FinishCoordination_op = "none"
    /\ sf_wake_FinishCoordination = FALSE

ApplyCatalogCommand_RPC ==
    (sf_BeginCoordination_pc = "IDLE") /\ (sf_FinishCoordination_pc = "IDLE") /\ (((\E v_sf_ApplyCatalogCommand_kind \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_actor \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_space_path \in {"/general", "/sales"} : (\E v_sf_ApplyCatalogCommand_via_space_path \in {"/general", "/sales"} : (\E v_sf_ApplyCatalogCommand_explicit_mode \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_vault_fence \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_subject_id \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_perm_mask \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_ceiling \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_symlink \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_link_id \in {"__unused__"} : (((epoch < MaxEpoch)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((sf_wake_FinishCoordination = FALSE)) /\ (UNCHANGED phase) /\ (UNCHANGED in_flight_op) /\ (epoch' = (epoch + 1)) /\ (outbox' = Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [space_path |-> v_sf_ApplyCatalogCommand_space_path]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_catalog_op_timeout) /\ (UNCHANGED sf_BeginCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_op) /\ (UNCHANGED sf_wake_FinishCoordination))))))))))))) \/ (\E v_sf_ApplyCatalogCommand_kind \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_actor \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_space_path \in {"/general", "/sales"} : (\E v_sf_ApplyCatalogCommand_via_space_path \in {"/general", "/sales"} : (\E v_sf_ApplyCatalogCommand_explicit_mode \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_vault_fence \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_subject_id \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_perm_mask \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_ceiling \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_symlink \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_link_id \in {"__unused__"} : (((epoch < MaxEpoch)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((sf_wake_FinishCoordination = FALSE)) /\ (UNCHANGED phase) /\ (UNCHANGED in_flight_op) /\ (epoch' = (epoch + 1)) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [space_path |-> v_sf_ApplyCatalogCommand_space_path]]), [boundary |-> "CATALOG_TO_SPACE", target_actor |-> "SpaceActor", target_id |-> v_sf_ApplyCatalogCommand_space_path, target_method |-> "ApplyLinkFence", payload |-> [space_path |-> v_sf_ApplyCatalogCommand_space_path]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_catalog_op_timeout) /\ (UNCHANGED sf_BeginCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_op) /\ (UNCHANGED sf_wake_FinishCoordination))))))))))))) \/ (\E v_sf_ApplyCatalogCommand_kind \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_actor \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_space_path \in {"/general", "/sales"} : (\E v_sf_ApplyCatalogCommand_via_space_path \in {"/general", "/sales"} : (\E v_sf_ApplyCatalogCommand_explicit_mode \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_vault_fence \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_subject_id \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_perm_mask \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_ceiling \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_symlink \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_link_id \in {"__unused__"} : (((epoch < MaxEpoch)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((Len(outbox) + 3 <= MaxOutbox)) /\ ((sf_wake_FinishCoordination = FALSE)) /\ (UNCHANGED phase) /\ (UNCHANGED in_flight_op) /\ (epoch' = (epoch + 1)) /\ (outbox' = Append(Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [space_path |-> v_sf_ApplyCatalogCommand_space_path]]), [boundary |-> "CATALOG_TO_SPACE", target_actor |-> "SpaceActor", target_id |-> v_sf_ApplyCatalogCommand_via_space_path, target_method |-> "ReceiveProjection", payload |-> [space_path |-> v_sf_ApplyCatalogCommand_via_space_path]]), [boundary |-> "CATALOG_TO_SPACE", target_actor |-> "SpaceActor", target_id |-> v_sf_ApplyCatalogCommand_space_path, target_method |-> "ApplyLinkFence", payload |-> [space_path |-> v_sf_ApplyCatalogCommand_space_path]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_catalog_op_timeout) /\ (UNCHANGED sf_BeginCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_op) /\ (UNCHANGED sf_wake_FinishCoordination))))))))))))) \/ (\E v_sf_ApplyCatalogCommand_kind \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_actor \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_space_path \in {"/general", "/sales"} : (\E v_sf_ApplyCatalogCommand_via_space_path \in {"/general", "/sales"} : (\E v_sf_ApplyCatalogCommand_explicit_mode \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_vault_fence \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_subject_id \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_perm_mask \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_ceiling \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_symlink \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_link_id \in {"__unused__"} : (((epoch < MaxEpoch)) /\ ((sf_wake_FinishCoordination = FALSE)) /\ (UNCHANGED phase) /\ (UNCHANGED in_flight_op) /\ (UNCHANGED epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_catalog_op_timeout) /\ (UNCHANGED sf_BeginCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_op) /\ (UNCHANGED sf_wake_FinishCoordination)))))))))))))))

SyncFootprint_RPC ==
    (sf_BeginCoordination_pc = "IDLE") /\ (sf_FinishCoordination_pc = "IDLE") /\ ((\E v_sf_SyncFootprint_space_path \in {"/general", "/sales"} : (\E v_sf_SyncFootprint_space_state \in {"__unused__"} : (((sf_wake_FinishCoordination = FALSE)) /\ (UNCHANGED phase) /\ (UNCHANGED in_flight_op) /\ (UNCHANGED epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_catalog_op_timeout) /\ (UNCHANGED sf_BeginCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_op) /\ (UNCHANGED sf_wake_FinishCoordination)))))

BeginCoordination_RPC ==
    (sf_BeginCoordination_pc = "IDLE") /\ (sf_FinishCoordination_pc = "IDLE") /\ (((\E v_sf_BeginCoordination_op_id \in {"op1", "op2"} : (\E v_sf_BeginCoordination_actor \in {"__unused__"} : (\E v_sf_BeginCoordination_space_path \in {"/general", "/sales"} : (((((phase = "IDLE") /\ (in_flight_op = "none")) /\ (v_sf_BeginCoordination_op_id /= "none"))) /\ ((deadline_catalog_op_timeout /= "expired")) /\ ((sf_wake_FinishCoordination = FALSE)) /\ (phase' = "COORDINATING") /\ (in_flight_op' = v_sf_BeginCoordination_op_id) /\ (UNCHANGED epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (reminders' = ((reminders) \cup {"catalog-op-timeout"})) /\ (deadline_catalog_op_timeout' = (IF (deadline_catalog_op_timeout = "none") THEN "armed" ELSE deadline_catalog_op_timeout)) /\ (sf_BeginCoordination_pc' = "STAGE_1") /\ (UNCHANGED sf_FinishCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_op) /\ (UNCHANGED sf_wake_FinishCoordination))))) \/ (\E v_sf_BeginCoordination_op_id \in {"op1", "op2"} : (\E v_sf_BeginCoordination_actor \in {"__unused__"} : (\E v_sf_BeginCoordination_space_path \in {"/general", "/sales"} : (((((phase = "IDLE") /\ (in_flight_op = "none")) /\ (v_sf_BeginCoordination_op_id /= "none"))) /\ ((deadline_catalog_op_timeout /= "expired")) /\ ((sf_wake_FinishCoordination = FALSE)) /\ (phase' = "COORDINATING") /\ (in_flight_op' = v_sf_BeginCoordination_op_id) /\ (UNCHANGED epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (reminders' = reminders) /\ (deadline_catalog_op_timeout' = (IF (deadline_catalog_op_timeout = "none") THEN "armed" ELSE deadline_catalog_op_timeout)) /\ (sf_BeginCoordination_pc' = "STAGE_1") /\ (UNCHANGED sf_FinishCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_op) /\ (UNCHANGED sf_wake_FinishCoordination))))) \/ (\E v_sf_BeginCoordination_op_id \in {"op1", "op2"} : (\E v_sf_BeginCoordination_actor \in {"__unused__"} : (\E v_sf_BeginCoordination_space_path \in {"/general", "/sales"} : (((phase = "COORDINATING")) /\ ((sf_wake_FinishCoordination = FALSE)) /\ (UNCHANGED phase) /\ (UNCHANGED in_flight_op) /\ (UNCHANGED epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_catalog_op_timeout) /\ (sf_BeginCoordination_pc' = "IDLE") /\ (UNCHANGED sf_FinishCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_op) /\ (UNCHANGED sf_wake_FinishCoordination)))))))

BeginCoordination_Stage1 ==
    (sf_BeginCoordination_pc = "STAGE_1") /\ (((UNCHANGED phase) /\ (UNCHANGED in_flight_op) /\ (UNCHANGED epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_catalog_op_timeout) /\ (sf_BeginCoordination_pc' = "IDLE") /\ (UNCHANGED sf_FinishCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_op) /\ (UNCHANGED sf_wake_FinishCoordination)))

FinishCoordination_RPC ==
    (sf_BeginCoordination_pc = "IDLE") /\ (sf_FinishCoordination_pc = "IDLE") /\ (deadline_catalog_op_timeout /= "expired") /\ (((\E v_sf_FinishCoordination_op_id \in {"op1", "op2"} : (\E v_sf_FinishCoordination_abort \in BOOLEAN : (\E v_sf_FinishCoordination_old_host_path \in {"/general", "/sales"} : (\E v_sf_FinishCoordination_new_host_path \in {"/general", "/sales"} : (\E v_sf_FinishCoordination_old_entity_id \in {"__unused__"} : (\E v_sf_FinishCoordination_new_anchor_id \in {"__unused__"} : (((phase = "COORDINATING")) /\ (((v_sf_FinishCoordination_op_id /= "") /\ ~(v_sf_FinishCoordination_abort))) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((sf_wake_FinishCoordination = FALSE)) /\ (phase' = "IDLE") /\ (in_flight_op' = "none") /\ (UNCHANGED epoch) /\ (outbox' = Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [op_id |-> in_flight_op]])) /\ (UNCHANGED network) /\ (reminders' = ((reminders) \ {"catalog-op-timeout"})) /\ (deadline_catalog_op_timeout' = "none") /\ (UNCHANGED sf_BeginCoordination_pc) /\ (sf_FinishCoordination_pc' = "STAGE_1") /\ (sf_FinishCoordination_op' = in_flight_op) /\ (UNCHANGED sf_wake_FinishCoordination)))))))) \/ (\E v_sf_FinishCoordination_op_id \in {"op1", "op2"} : (\E v_sf_FinishCoordination_abort \in BOOLEAN : (\E v_sf_FinishCoordination_old_host_path \in {"/general", "/sales"} : (\E v_sf_FinishCoordination_new_host_path \in {"/general", "/sales"} : (\E v_sf_FinishCoordination_old_entity_id \in {"__unused__"} : (\E v_sf_FinishCoordination_new_anchor_id \in {"__unused__"} : (((phase = "COORDINATING")) /\ ((((v_sf_FinishCoordination_op_id /= "") /\ ~(v_sf_FinishCoordination_abort)) /\ (v_sf_FinishCoordination_new_host_path /= ""))) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((Len(outbox) + 3 <= MaxOutbox)) /\ ((sf_wake_FinishCoordination = FALSE)) /\ (phase' = "IDLE") /\ (in_flight_op' = "none") /\ (UNCHANGED epoch) /\ (outbox' = Append(Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [op_id |-> in_flight_op]]), [boundary |-> "CATALOG_TO_SPACE", target_actor |-> "SpaceActor", target_id |-> v_sf_FinishCoordination_old_host_path, target_method |-> "ApplyLinkFence", payload |-> [space_path |-> v_sf_FinishCoordination_old_host_path]]), [boundary |-> "CATALOG_TO_SPACE", target_actor |-> "SpaceActor", target_id |-> v_sf_FinishCoordination_new_host_path, target_method |-> "ApplyLinkFence", payload |-> [space_path |-> v_sf_FinishCoordination_new_host_path]])) /\ (UNCHANGED network) /\ (reminders' = ((reminders) \ {"catalog-op-timeout"})) /\ (deadline_catalog_op_timeout' = "none") /\ (UNCHANGED sf_BeginCoordination_pc) /\ (sf_FinishCoordination_pc' = "STAGE_1") /\ (sf_FinishCoordination_op' = in_flight_op) /\ (UNCHANGED sf_wake_FinishCoordination)))))))) \/ (\E v_sf_FinishCoordination_op_id \in {"op1", "op2"} : (\E v_sf_FinishCoordination_abort \in BOOLEAN : (\E v_sf_FinishCoordination_old_host_path \in {"/general", "/sales"} : (\E v_sf_FinishCoordination_new_host_path \in {"/general", "/sales"} : (\E v_sf_FinishCoordination_old_entity_id \in {"__unused__"} : (\E v_sf_FinishCoordination_new_anchor_id \in {"__unused__"} : (((phase = "COORDINATING")) /\ (((v_sf_FinishCoordination_op_id = "") \/ v_sf_FinishCoordination_abort)) /\ ((sf_wake_FinishCoordination = FALSE)) /\ (phase' = "IDLE") /\ (in_flight_op' = "none") /\ (UNCHANGED epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (reminders' = ((reminders) \ {"catalog-op-timeout"})) /\ (deadline_catalog_op_timeout' = "none") /\ (UNCHANGED sf_BeginCoordination_pc) /\ (sf_FinishCoordination_pc' = "STAGE_1") /\ (sf_FinishCoordination_op' = in_flight_op) /\ (UNCHANGED sf_wake_FinishCoordination))))))))))

FinishCoordination_WakeDrain ==
    (sf_wake_FinishCoordination = TRUE) /\ (sf_FinishCoordination_pc = "IDLE") /\ ((((phase = "COORDINATING")) /\ (phase' = "IDLE") /\ (in_flight_op' = "none") /\ (UNCHANGED epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (reminders' = ((reminders) \ {"catalog-op-timeout"})) /\ (deadline_catalog_op_timeout' = "none") /\ (UNCHANGED sf_BeginCoordination_pc) /\ (sf_FinishCoordination_pc' = "STAGE_1") /\ (sf_FinishCoordination_op' = in_flight_op) /\ (sf_wake_FinishCoordination' = FALSE)))

FinishCoordination_Stage1 ==
    (sf_FinishCoordination_pc = "STAGE_1") /\ (((UNCHANGED phase) /\ (UNCHANGED in_flight_op) /\ (UNCHANGED epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_catalog_op_timeout) /\ (UNCHANGED sf_BeginCoordination_pc) /\ (sf_FinishCoordination_pc' = "IDLE") /\ (UNCHANGED sf_FinishCoordination_op) /\ (UNCHANGED sf_wake_FinishCoordination)))

RetryHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED phase)
    /\ (UNCHANGED in_flight_op)
    /\ (UNCHANGED epoch)
    /\ (UNCHANGED outbox)
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_catalog_op_timeout)
    /\ (UNCHANGED sf_BeginCoordination_pc)
    /\ (UNCHANGED sf_FinishCoordination_pc)
    /\ (UNCHANGED sf_FinishCoordination_op)
    /\ (UNCHANGED sf_wake_FinishCoordination)

AckHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED phase)
    /\ (UNCHANGED in_flight_op)
    /\ (UNCHANGED epoch)
    /\ (outbox' = Tail(outbox))
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_catalog_op_timeout)
    /\ (UNCHANGED sf_BeginCoordination_pc)
    /\ (UNCHANGED sf_FinishCoordination_pc)
    /\ (UNCHANGED sf_FinishCoordination_op)
    /\ (UNCHANGED sf_wake_FinishCoordination)

SettleNetworkMsg ==
    (\E msg \in network : (((network /= {})) /\ (UNCHANGED phase) /\ (UNCHANGED in_flight_op) /\ (UNCHANGED epoch) /\ (UNCHANGED outbox) /\ (network' = (network \ {msg})) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_catalog_op_timeout) /\ (UNCHANGED sf_BeginCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_pc) /\ (UNCHANGED sf_FinishCoordination_op) /\ (UNCHANGED sf_wake_FinishCoordination)))

FireReminder_catalog_op_timeout ==
    /\ (deadline_catalog_op_timeout = "expired")
    /\ ("catalog-op-timeout" \in reminders)
    /\ (sf_FinishCoordination_pc = "IDLE")
    /\ (sf_wake_FinishCoordination = FALSE)
    /\ (UNCHANGED phase)
    /\ (UNCHANGED in_flight_op)
    /\ (UNCHANGED epoch)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_catalog_op_timeout)
    /\ (UNCHANGED sf_BeginCoordination_pc)
    /\ (UNCHANGED sf_FinishCoordination_pc)
    /\ (UNCHANGED sf_FinishCoordination_op)
    /\ (sf_wake_FinishCoordination' = TRUE)

ElapseReminder_catalog_op_timeout ==
    /\ (deadline_catalog_op_timeout = "armed")
    /\ (UNCHANGED phase)
    /\ (UNCHANGED in_flight_op)
    /\ (UNCHANGED epoch)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (deadline_catalog_op_timeout' = "expired")
    /\ (UNCHANGED sf_BeginCoordination_pc)
    /\ (UNCHANGED sf_FinishCoordination_pc)
    /\ (UNCHANGED sf_FinishCoordination_op)
    /\ (UNCHANGED sf_wake_FinishCoordination)

RearmReminder_catalog_op_timeout ==
    /\ (deadline_catalog_op_timeout = "armed")
    /\ (~("catalog-op-timeout" \in reminders))
    /\ (sf_FinishCoordination_pc = "IDLE")
    /\ (sf_wake_FinishCoordination = FALSE)
    /\ (UNCHANGED phase)
    /\ (UNCHANGED in_flight_op)
    /\ (UNCHANGED epoch)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (reminders' = ((reminders) \cup {"catalog-op-timeout"}))
    /\ (UNCHANGED deadline_catalog_op_timeout)
    /\ (UNCHANGED sf_BeginCoordination_pc)
    /\ (UNCHANGED sf_FinishCoordination_pc)
    /\ (UNCHANGED sf_FinishCoordination_op)
    /\ (UNCHANGED sf_wake_FinishCoordination)

ReconcileExpiredReminder_catalog_op_timeout ==
    /\ (deadline_catalog_op_timeout = "expired")
    /\ (~("catalog-op-timeout" \in reminders))
    /\ (sf_FinishCoordination_pc = "IDLE")
    /\ (sf_wake_FinishCoordination = FALSE)
    /\ (UNCHANGED phase)
    /\ (UNCHANGED in_flight_op)
    /\ (UNCHANGED epoch)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_catalog_op_timeout)
    /\ (UNCHANGED sf_BeginCoordination_pc)
    /\ (UNCHANGED sf_FinishCoordination_pc)
    /\ (UNCHANGED sf_FinishCoordination_op)
    /\ (sf_wake_FinishCoordination' = TRUE)

DropWake_FinishCoordination ==
    /\ (sf_wake_FinishCoordination = TRUE)
    /\ (deadline_catalog_op_timeout /= "none")
    /\ (ENABLED FinishCoordination_WakeDrain)
    /\ (UNCHANGED phase)
    /\ (UNCHANGED in_flight_op)
    /\ (UNCHANGED epoch)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_catalog_op_timeout)
    /\ (UNCHANGED sf_BeginCoordination_pc)
    /\ (UNCHANGED sf_FinishCoordination_pc)
    /\ (UNCHANGED sf_FinishCoordination_op)
    /\ (sf_wake_FinishCoordination' = FALSE)

AllInternalIdle ==
    /\ (Len(outbox) = 0)
    /\ (network = {})
    /\ (sf_BeginCoordination_pc = "IDLE")
    /\ (sf_FinishCoordination_pc = "IDLE")
    /\ (sf_wake_FinishCoordination = FALSE)

QuiescentIdle ==
    /\ (AllInternalIdle)
    /\ (reminders = {})
    /\ (deadline_catalog_op_timeout = "none")
    /\ (UNCHANGED vars)

Next ==
    \/ ApplyCatalogCommand_RPC
    \/ SyncFootprint_RPC
    \/ BeginCoordination_RPC
    \/ BeginCoordination_Stage1
    \/ FinishCoordination_RPC
    \/ FinishCoordination_WakeDrain
    \/ FinishCoordination_Stage1
    \/ RetryHeadOutbox
    \/ AckHeadOutbox
    \/ SettleNetworkMsg
    \/ FireReminder_catalog_op_timeout
    \/ ElapseReminder_catalog_op_timeout
    \/ RearmReminder_catalog_op_timeout
    \/ ReconcileExpiredReminder_catalog_op_timeout
    \/ DropWake_FinishCoordination
    \/ QuiescentIdle

Spec ==
    /\ Init
    /\ [][Next]_vars
    /\ WF_vars(AckHeadOutbox)
    /\ WF_vars(SettleNetworkMsg)
    /\ WF_vars(BeginCoordination_Stage1)
    /\ WF_vars(FinishCoordination_Stage1)
    /\ WF_vars(FireReminder_catalog_op_timeout)
    /\ WF_vars(ElapseReminder_catalog_op_timeout)
    /\ WF_vars(RearmReminder_catalog_op_timeout)
    /\ WF_vars(ReconcileExpiredReminder_catalog_op_timeout)
    /\ SF_vars(FinishCoordination_WakeDrain)

TypeOK ==
    /\ (phase \in {"COORDINATING", "IDLE"})
    /\ (in_flight_op \in {"none", "op1", "op2"})
    /\ (epoch \in 0..3)
    /\ ((outbox \in Seq(OutboxMsg)) /\ (Len(outbox) <= MaxOutbox))
    /\ (network \subseteq OutboxMsg)
    /\ (reminders \subseteq ReminderNames)
    /\ (deadline_catalog_op_timeout \in {"armed", "expired", "none"})
    /\ (sf_BeginCoordination_pc \in {"IDLE", "STAGE_1"})
    /\ (sf_FinishCoordination_pc \in {"IDLE", "STAGE_1"})
    /\ (sf_FinishCoordination_op \in {"none", "op1", "op2"})
    /\ (sf_wake_FinishCoordination \in BOOLEAN)

NoIdleWithInFlightOp ==
    (((phase = "IDLE")) => ((in_flight_op = "none")))

CoordinatingEventuallyResolves ==
    (((phase = "COORDINATING")) ~> ((phase = "IDLE")))

====
