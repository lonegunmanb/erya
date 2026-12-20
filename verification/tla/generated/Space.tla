---- MODULE Space ----
EXTENDS Naturals, Sequences, FiniteSets, TLC

ViaSpaces == {"s2", "s3"}
MaxRev == 3
MaxProjQueue == 2
MaxOutbox == 4
MaxRefresh == 1
ReminderNames == {"space-outbox-ack", "space-proj-retry"}
OutboxMsg == ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [rev_epoch : 0..3]]) \cup ([boundary : {"SPACE_TO_CATALOG"}, target_actor : {"SpaceCatalogActor"}, target_id : {"global"}, target_method : {"SyncFootprint"}, payload : [rev_epoch : 0..3]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [rev_epoch : 0..3]]) \cup ([boundary : {"SPACE_TO_CATALOG"}, target_actor : {"SpaceCatalogActor"}, target_id : {"global"}, target_method : {"SyncFootprint"}, payload : [rev_epoch : 0..3]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [pending : {"true"}]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [rev_epoch : 0..3]]) \cup ([boundary : {"SPACE_TO_CATALOG"}, target_actor : {"SpaceCatalogActor"}, target_id : {"global"}, target_method : {"SyncFootprint"}, payload : [rev_epoch : 0..3]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [pending_rejected : {"true"}]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [rev_epoch : 0..3]]) \cup ([boundary : {"SPACE_TO_CATALOG"}, target_actor : {"SpaceCatalogActor"}, target_id : {"global"}, target_method : {"SyncFootprint"}, payload : [rev_epoch : 0..3]]) \cup ([boundary : {"SYMLINK_PROJECTION"}, target_actor : {"SpaceActor"}, target_id : {"s2", "s3"}, target_method : {"ReceiveProjection"}, payload : [via_space : {"s2", "s3"}]])

VARIABLES revision_epoch, projection_queue, projection_refreshes, outbox, network, reminders, deadline_space_proj_retry, sf_ApplyMutation_pc, sf_DispatchProjection_pc, sf_DispatchProjection_via, sf_wake_DispatchProjection, sf_RefreshProjection_pc
vars == <<revision_epoch, projection_queue, projection_refreshes, outbox, network, reminders, deadline_space_proj_retry, sf_ApplyMutation_pc, sf_DispatchProjection_pc, sf_DispatchProjection_via, sf_wake_DispatchProjection, sf_RefreshProjection_pc>>

Init ==
    /\ revision_epoch = 0
    /\ projection_queue = <<>>
    /\ projection_refreshes = 0
    /\ outbox = <<>>
    /\ network = {}
    /\ reminders = {}
    /\ deadline_space_proj_retry = "none"
    /\ sf_ApplyMutation_pc = "IDLE"
    /\ sf_DispatchProjection_pc = "IDLE"
    /\ sf_DispatchProjection_via = "s2"
    /\ sf_wake_DispatchProjection = FALSE
    /\ sf_RefreshProjection_pc = "IDLE"

ApplyMutation_RPC ==
    (sf_ApplyMutation_pc = "IDLE") /\ (sf_DispatchProjection_pc = "IDLE") /\ (sf_RefreshProjection_pc = "IDLE") /\ (((\E v_sf_ApplyMutation_space_path \in {"__unused__"} : (\E v_sf_ApplyMutation_catalog \in {"__unused__"} : (\E v_sf_ApplyMutation_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ApplyMutation_principal \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink \in {"__unused__"} : (\E v_sf_ApplyMutation_via_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_expected_link_epoch \in {"__unused__"} : (\E v_sf_ApplyMutation_notify_via_space \in {"s2", "s3"} : (\E v_sf_ApplyMutation_notify_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist \in {"__unused__"} : (\E v_sf_ApplyMutation_summary \in {"__unused__"} : (\E v_sf_ApplyMutation_mutation \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (revision_epoch' = (revision_epoch + 1)) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (sf_ApplyMutation_pc' = "IDLE") /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc)))))))))))))) \/ (\E v_sf_ApplyMutation_space_path \in {"__unused__"} : (\E v_sf_ApplyMutation_catalog \in {"__unused__"} : (\E v_sf_ApplyMutation_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ApplyMutation_principal \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink \in {"__unused__"} : (\E v_sf_ApplyMutation_via_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_expected_link_epoch \in {"__unused__"} : (\E v_sf_ApplyMutation_notify_via_space \in {"s2", "s3"} : (\E v_sf_ApplyMutation_notify_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist \in {"__unused__"} : (\E v_sf_ApplyMutation_summary \in {"__unused__"} : (\E v_sf_ApplyMutation_mutation \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((deadline_space_proj_retry /= "expired")) /\ (revision_epoch' = (revision_epoch + 1)) /\ (projection_queue' = Append(projection_queue, v_sf_ApplyMutation_notify_via_space)) /\ (UNCHANGED projection_refreshes) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (reminders' = ((reminders) \cup {"space-proj-retry"})) /\ (deadline_space_proj_retry' = (IF (deadline_space_proj_retry = "none") THEN "armed" ELSE deadline_space_proj_retry)) /\ (sf_ApplyMutation_pc' = "STAGE_1") /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc)))))))))))))) \/ (\E v_sf_ApplyMutation_space_path \in {"__unused__"} : (\E v_sf_ApplyMutation_catalog \in {"__unused__"} : (\E v_sf_ApplyMutation_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ApplyMutation_principal \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink \in {"__unused__"} : (\E v_sf_ApplyMutation_via_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_expected_link_epoch \in {"__unused__"} : (\E v_sf_ApplyMutation_notify_via_space \in {"s2", "s3"} : (\E v_sf_ApplyMutation_notify_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist \in {"__unused__"} : (\E v_sf_ApplyMutation_summary \in {"__unused__"} : (\E v_sf_ApplyMutation_mutation \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((deadline_space_proj_retry /= "expired")) /\ (revision_epoch' = (revision_epoch + 1)) /\ (projection_queue' = Append(projection_queue, v_sf_ApplyMutation_notify_via_space)) /\ (UNCHANGED projection_refreshes) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (reminders' = reminders) /\ (deadline_space_proj_retry' = (IF (deadline_space_proj_retry = "none") THEN "armed" ELSE deadline_space_proj_retry)) /\ (sf_ApplyMutation_pc' = "STAGE_1") /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc)))))))))))))) \/ (\E v_sf_ApplyMutation_space_path \in {"__unused__"} : (\E v_sf_ApplyMutation_catalog \in {"__unused__"} : (\E v_sf_ApplyMutation_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ApplyMutation_principal \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink \in {"__unused__"} : (\E v_sf_ApplyMutation_via_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_expected_link_epoch \in {"__unused__"} : (\E v_sf_ApplyMutation_notify_via_space \in {"s2", "s3"} : (\E v_sf_ApplyMutation_notify_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist \in {"__unused__"} : (\E v_sf_ApplyMutation_summary \in {"__unused__"} : (\E v_sf_ApplyMutation_mutation \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (outbox' = Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [pending |-> "true"]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (sf_ApplyMutation_pc' = "IDLE") /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc)))))))))))))) \/ (\E v_sf_ApplyMutation_space_path \in {"__unused__"} : (\E v_sf_ApplyMutation_catalog \in {"__unused__"} : (\E v_sf_ApplyMutation_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ApplyMutation_principal \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink \in {"__unused__"} : (\E v_sf_ApplyMutation_via_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_expected_link_epoch \in {"__unused__"} : (\E v_sf_ApplyMutation_notify_via_space \in {"s2", "s3"} : (\E v_sf_ApplyMutation_notify_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist \in {"__unused__"} : (\E v_sf_ApplyMutation_summary \in {"__unused__"} : (\E v_sf_ApplyMutation_mutation \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (sf_ApplyMutation_pc' = "IDLE") /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc))))))))))))))))

ApplyMutation_Stage1 ==
    (sf_ApplyMutation_pc = "STAGE_1") /\ (((UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (sf_ApplyMutation_pc' = "STAGE_2") /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (sf_wake_DispatchProjection' = TRUE) /\ (UNCHANGED sf_RefreshProjection_pc)))

ApplyMutation_Stage2 ==
    (sf_ApplyMutation_pc = "STAGE_2") /\ (((UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (sf_ApplyMutation_pc' = "IDLE") /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc)))

ReviewPending_RPC ==
    (sf_ApplyMutation_pc = "IDLE") /\ (sf_DispatchProjection_pc = "IDLE") /\ (sf_RefreshProjection_pc = "IDLE") /\ (((\E v_sf_ReviewPending_space_path \in {"__unused__"} : (\E v_sf_ReviewPending_catalog \in {"__unused__"} : (\E v_sf_ReviewPending_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReviewPending_reviewer \in {"__unused__"} : (\E v_sf_ReviewPending_pending_id \in {"__unused__"} : (\E v_sf_ReviewPending_approve \in {"__unused__"} : (\E v_sf_ReviewPending_comment \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (revision_epoch' = (revision_epoch + 1)) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc))))))))) \/ (\E v_sf_ReviewPending_space_path \in {"__unused__"} : (\E v_sf_ReviewPending_catalog \in {"__unused__"} : (\E v_sf_ReviewPending_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReviewPending_reviewer \in {"__unused__"} : (\E v_sf_ReviewPending_pending_id \in {"__unused__"} : (\E v_sf_ReviewPending_approve \in {"__unused__"} : (\E v_sf_ReviewPending_comment \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (outbox' = Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [pending_rejected |-> "true"]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc))))))))) \/ (\E v_sf_ReviewPending_space_path \in {"__unused__"} : (\E v_sf_ReviewPending_catalog \in {"__unused__"} : (\E v_sf_ReviewPending_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReviewPending_reviewer \in {"__unused__"} : (\E v_sf_ReviewPending_pending_id \in {"__unused__"} : (\E v_sf_ReviewPending_approve \in {"__unused__"} : (\E v_sf_ReviewPending_comment \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc)))))))))))

RollbackBotBatch_RPC ==
    (sf_ApplyMutation_pc = "IDLE") /\ (sf_DispatchProjection_pc = "IDLE") /\ (sf_RefreshProjection_pc = "IDLE") /\ (((\E v_sf_RollbackBotBatch_space_path \in {"__unused__"} : (\E v_sf_RollbackBotBatch_catalog \in {"__unused__"} : (\E v_sf_RollbackBotBatch_ancestor_ontologies \in {"__unused__"} : (\E v_sf_RollbackBotBatch_admin \in {"__unused__"} : (\E v_sf_RollbackBotBatch_req \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (revision_epoch' = (revision_epoch + 1)) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc))))))) \/ (\E v_sf_RollbackBotBatch_space_path \in {"__unused__"} : (\E v_sf_RollbackBotBatch_catalog \in {"__unused__"} : (\E v_sf_RollbackBotBatch_ancestor_ontologies \in {"__unused__"} : (\E v_sf_RollbackBotBatch_admin \in {"__unused__"} : (\E v_sf_RollbackBotBatch_req \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc))))))) \/ (\E v_sf_RollbackBotBatch_space_path \in {"__unused__"} : (\E v_sf_RollbackBotBatch_catalog \in {"__unused__"} : (\E v_sf_RollbackBotBatch_ancestor_ontologies \in {"__unused__"} : (\E v_sf_RollbackBotBatch_admin \in {"__unused__"} : (\E v_sf_RollbackBotBatch_req \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc)))))))))

DispatchProjection_Entry ==
    (sf_DispatchProjection_pc = "IDLE") /\ (sf_wake_DispatchProjection = TRUE) /\ (((((Len(projection_queue) > 0)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ (((Len(Tail(projection_queue)) > 0))) /\ (UNCHANGED revision_epoch) /\ (projection_queue' = Tail(projection_queue)) /\ (UNCHANGED projection_refreshes) /\ (outbox' = Append(outbox, [boundary |-> "SYMLINK_PROJECTION", target_actor |-> "SpaceActor", target_id |-> Head(projection_queue), target_method |-> "ReceiveProjection", payload |-> [via_space |-> Head(projection_queue)]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (sf_DispatchProjection_pc' = "STAGE_1") /\ (sf_DispatchProjection_via' = Head(projection_queue)) /\ (sf_wake_DispatchProjection' = TRUE) /\ (UNCHANGED sf_RefreshProjection_pc)) \/ (((Len(projection_queue) > 0)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((~((Len(Tail(projection_queue)) > 0)))) /\ (UNCHANGED revision_epoch) /\ (projection_queue' = Tail(projection_queue)) /\ (UNCHANGED projection_refreshes) /\ (outbox' = Append(outbox, [boundary |-> "SYMLINK_PROJECTION", target_actor |-> "SpaceActor", target_id |-> Head(projection_queue), target_method |-> "ReceiveProjection", payload |-> [via_space |-> Head(projection_queue)]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (sf_DispatchProjection_pc' = "STAGE_1") /\ (sf_DispatchProjection_via' = Head(projection_queue)) /\ (sf_wake_DispatchProjection' = FALSE) /\ (UNCHANGED sf_RefreshProjection_pc))))

DispatchProjection_WakeDrain ==
    /\ (sf_wake_DispatchProjection = TRUE)
    /\ (sf_DispatchProjection_pc = "IDLE")
    /\ (~((((Len(projection_queue) > 0)))))
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED projection_refreshes)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_space_proj_retry)
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (sf_wake_DispatchProjection' = FALSE)
    /\ (UNCHANGED sf_RefreshProjection_pc)

DispatchProjection_Stage1 ==
    (sf_DispatchProjection_pc = "STAGE_1") /\ ((((((Len(projection_queue) = 0))) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (reminders' = ((reminders) \ {"space-proj-retry"})) /\ (deadline_space_proj_retry' = "none") /\ (UNCHANGED sf_ApplyMutation_pc) /\ (sf_DispatchProjection_pc' = "STAGE_2") /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc)) \/ (((~((Len(projection_queue) = 0)))) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (sf_DispatchProjection_pc' = "STAGE_2") /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc))))

DispatchProjection_Stage2 ==
    (sf_DispatchProjection_pc = "STAGE_2") /\ (((UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (sf_DispatchProjection_pc' = "IDLE") /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc)))

ReceiveProjection_RPC ==
    (sf_ApplyMutation_pc = "IDLE") /\ (sf_DispatchProjection_pc = "IDLE") /\ (sf_RefreshProjection_pc = "IDLE") /\ (((\E v_sf_ReceiveProjection_space_path \in {"__unused__"} : (\E v_sf_ReceiveProjection_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReceiveProjection_link_id \in {"__unused__"} : (\E v_sf_ReceiveProjection_epoch \in {"__unused__"} : (\E v_sf_ReceiveProjection_unlinked \in {"__unused__"} : (\E v_sf_ReceiveProjection_facts \in {"__unused__"} : (((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc)))))))) \/ (\E v_sf_ReceiveProjection_space_path \in {"__unused__"} : (\E v_sf_ReceiveProjection_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReceiveProjection_link_id \in {"__unused__"} : (\E v_sf_ReceiveProjection_epoch \in {"__unused__"} : (\E v_sf_ReceiveProjection_unlinked \in {"__unused__"} : (\E v_sf_ReceiveProjection_facts \in {"__unused__"} : (((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc))))))))))

RefreshProjection_RPC ==
    (sf_ApplyMutation_pc = "IDLE") /\ (sf_DispatchProjection_pc = "IDLE") /\ (sf_RefreshProjection_pc = "IDLE") /\ (((\E v_sf_RefreshProjection_space_path \in {"__unused__"} : (\E v_sf_RefreshProjection_catalog \in {"__unused__"} : (\E v_sf_RefreshProjection_ancestor_ontologies \in {"__unused__"} : (\E v_sf_RefreshProjection_notify_via_space \in {"s2", "s3"} : (\E v_sf_RefreshProjection_notify_link_id \in {"__unused__"} : (((projection_refreshes < MaxRefresh)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((revision_epoch >= 1)) /\ ((deadline_space_proj_retry /= "expired")) /\ (UNCHANGED revision_epoch) /\ (projection_queue' = Append(projection_queue, v_sf_RefreshProjection_notify_via_space)) /\ (projection_refreshes' = (projection_refreshes + 1)) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (reminders' = ((reminders) \cup {"space-proj-retry"})) /\ (deadline_space_proj_retry' = (IF (deadline_space_proj_retry = "none") THEN "armed" ELSE deadline_space_proj_retry)) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (sf_RefreshProjection_pc' = "STAGE_1"))))))) \/ (\E v_sf_RefreshProjection_space_path \in {"__unused__"} : (\E v_sf_RefreshProjection_catalog \in {"__unused__"} : (\E v_sf_RefreshProjection_ancestor_ontologies \in {"__unused__"} : (\E v_sf_RefreshProjection_notify_via_space \in {"s2", "s3"} : (\E v_sf_RefreshProjection_notify_link_id \in {"__unused__"} : (((projection_refreshes < MaxRefresh)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((revision_epoch >= 1)) /\ ((deadline_space_proj_retry /= "expired")) /\ (UNCHANGED revision_epoch) /\ (projection_queue' = Append(projection_queue, v_sf_RefreshProjection_notify_via_space)) /\ (projection_refreshes' = (projection_refreshes + 1)) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (reminders' = reminders) /\ (deadline_space_proj_retry' = (IF (deadline_space_proj_retry = "none") THEN "armed" ELSE deadline_space_proj_retry)) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (sf_RefreshProjection_pc' = "STAGE_1"))))))) \/ (\E v_sf_RefreshProjection_space_path \in {"__unused__"} : (\E v_sf_RefreshProjection_catalog \in {"__unused__"} : (\E v_sf_RefreshProjection_ancestor_ontologies \in {"__unused__"} : (\E v_sf_RefreshProjection_notify_via_space \in {"s2", "s3"} : (\E v_sf_RefreshProjection_notify_link_id \in {"__unused__"} : (((projection_refreshes < MaxRefresh)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((revision_epoch >= 1)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (sf_RefreshProjection_pc' = "IDLE"))))))) \/ (\E v_sf_RefreshProjection_space_path \in {"__unused__"} : (\E v_sf_RefreshProjection_catalog \in {"__unused__"} : (\E v_sf_RefreshProjection_ancestor_ontologies \in {"__unused__"} : (\E v_sf_RefreshProjection_notify_via_space \in {"s2", "s3"} : (\E v_sf_RefreshProjection_notify_link_id \in {"__unused__"} : (((projection_refreshes < MaxRefresh)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((revision_epoch >= 1)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (sf_RefreshProjection_pc' = "IDLE")))))))))

RefreshProjection_Stage1 ==
    (sf_RefreshProjection_pc = "STAGE_1") /\ (((UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (sf_wake_DispatchProjection' = TRUE) /\ (sf_RefreshProjection_pc' = "STAGE_2")))

RefreshProjection_Stage2 ==
    (sf_RefreshProjection_pc = "STAGE_2") /\ (((UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (sf_RefreshProjection_pc' = "IDLE")))

ApplyLinkFence_RPC ==
    (sf_ApplyMutation_pc = "IDLE") /\ (sf_DispatchProjection_pc = "IDLE") /\ (sf_RefreshProjection_pc = "IDLE") /\ (((\E v_sf_ApplyLinkFence_space_path \in {"__unused__"} : (\E v_sf_ApplyLinkFence_links \in {"__unused__"} : (((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc)))) \/ (\E v_sf_ApplyLinkFence_space_path \in {"__unused__"} : (\E v_sf_ApplyLinkFence_links \in {"__unused__"} : (((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc))))))

RetryHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED projection_refreshes)
    /\ (UNCHANGED outbox)
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_space_proj_retry)
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (UNCHANGED sf_wake_DispatchProjection)
    /\ (UNCHANGED sf_RefreshProjection_pc)

AckHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED projection_refreshes)
    /\ (outbox' = Tail(outbox))
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_space_proj_retry)
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (UNCHANGED sf_wake_DispatchProjection)
    /\ (UNCHANGED sf_RefreshProjection_pc)

SettleNetworkMsg ==
    (\E msg \in network : (((network /= {})) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED projection_refreshes) /\ (UNCHANGED outbox) /\ (network' = (network \ {msg})) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection) /\ (UNCHANGED sf_RefreshProjection_pc)))

FireReminder_space_proj_retry ==
    /\ (deadline_space_proj_retry = "expired")
    /\ ("space-proj-retry" \in reminders)
    /\ (sf_DispatchProjection_pc = "IDLE")
    /\ (sf_wake_DispatchProjection = FALSE)
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED projection_refreshes)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_space_proj_retry)
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (sf_wake_DispatchProjection' = TRUE)
    /\ (UNCHANGED sf_RefreshProjection_pc)

ElapseReminder_space_proj_retry ==
    /\ (deadline_space_proj_retry = "armed")
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED projection_refreshes)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (deadline_space_proj_retry' = "expired")
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (UNCHANGED sf_wake_DispatchProjection)
    /\ (UNCHANGED sf_RefreshProjection_pc)

RearmReminder_space_proj_retry ==
    /\ (deadline_space_proj_retry = "armed")
    /\ (~("space-proj-retry" \in reminders))
    /\ (sf_DispatchProjection_pc = "IDLE")
    /\ (sf_wake_DispatchProjection = FALSE)
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED projection_refreshes)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (reminders' = ((reminders) \cup {"space-proj-retry"}))
    /\ (UNCHANGED deadline_space_proj_retry)
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (UNCHANGED sf_wake_DispatchProjection)
    /\ (UNCHANGED sf_RefreshProjection_pc)

ReconcileExpiredReminder_space_proj_retry ==
    /\ (deadline_space_proj_retry = "expired")
    /\ (~("space-proj-retry" \in reminders))
    /\ (sf_DispatchProjection_pc = "IDLE")
    /\ (sf_wake_DispatchProjection = FALSE)
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED projection_refreshes)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_space_proj_retry)
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (sf_wake_DispatchProjection' = TRUE)
    /\ (UNCHANGED sf_RefreshProjection_pc)

DropWake_DispatchProjection ==
    /\ (sf_wake_DispatchProjection = TRUE)
    /\ (deadline_space_proj_retry /= "none")
    /\ (ENABLED DispatchProjection_Entry)
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED projection_refreshes)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_space_proj_retry)
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (sf_wake_DispatchProjection' = FALSE)
    /\ (UNCHANGED sf_RefreshProjection_pc)

AllInternalIdle ==
    /\ (Len(outbox) = 0)
    /\ (network = {})
    /\ (sf_ApplyMutation_pc = "IDLE")
    /\ (sf_DispatchProjection_pc = "IDLE")
    /\ (sf_wake_DispatchProjection = FALSE)
    /\ (sf_RefreshProjection_pc = "IDLE")

QuiescentIdle ==
    /\ (AllInternalIdle)
    /\ (reminders = {})
    /\ (deadline_space_proj_retry = "none")
    /\ (UNCHANGED vars)

Next ==
    \/ ApplyMutation_RPC
    \/ ApplyMutation_Stage1
    \/ ApplyMutation_Stage2
    \/ ReviewPending_RPC
    \/ RollbackBotBatch_RPC
    \/ DispatchProjection_Entry
    \/ DispatchProjection_WakeDrain
    \/ DispatchProjection_Stage1
    \/ DispatchProjection_Stage2
    \/ ReceiveProjection_RPC
    \/ RefreshProjection_RPC
    \/ RefreshProjection_Stage1
    \/ RefreshProjection_Stage2
    \/ ApplyLinkFence_RPC
    \/ RetryHeadOutbox
    \/ AckHeadOutbox
    \/ SettleNetworkMsg
    \/ FireReminder_space_proj_retry
    \/ ElapseReminder_space_proj_retry
    \/ RearmReminder_space_proj_retry
    \/ ReconcileExpiredReminder_space_proj_retry
    \/ DropWake_DispatchProjection
    \/ QuiescentIdle

Spec ==
    /\ Init
    /\ [][Next]_vars
    /\ WF_vars(AckHeadOutbox)
    /\ WF_vars(SettleNetworkMsg)
    /\ WF_vars(ApplyMutation_Stage1)
    /\ WF_vars(ApplyMutation_Stage2)
    /\ WF_vars(DispatchProjection_Stage1)
    /\ WF_vars(DispatchProjection_Stage2)
    /\ WF_vars(RefreshProjection_Stage1)
    /\ WF_vars(RefreshProjection_Stage2)
    /\ WF_vars(FireReminder_space_proj_retry)
    /\ WF_vars(ElapseReminder_space_proj_retry)
    /\ WF_vars(RearmReminder_space_proj_retry)
    /\ WF_vars(ReconcileExpiredReminder_space_proj_retry)
    /\ SF_vars(DispatchProjection_Entry)
    /\ SF_vars(DispatchProjection_WakeDrain)

TypeOK ==
    /\ (revision_epoch \in 0..3)
    /\ (projection_queue \in Seq({"s2", "s3"}) /\ Len(projection_queue) <= MaxProjQueue)
    /\ (projection_refreshes \in 0..1)
    /\ ((outbox \in Seq(OutboxMsg)) /\ (Len(outbox) <= MaxOutbox))
    /\ (network \subseteq OutboxMsg)
    /\ (reminders \subseteq ReminderNames)
    /\ (deadline_space_proj_retry \in {"armed", "expired", "none"})
    /\ (sf_ApplyMutation_pc \in {"IDLE", "STAGE_1", "STAGE_2"})
    /\ (sf_DispatchProjection_pc \in {"IDLE", "STAGE_1", "STAGE_2"})
    /\ (sf_DispatchProjection_via \in {"s2", "s3"})
    /\ (sf_wake_DispatchProjection \in BOOLEAN)
    /\ (sf_RefreshProjection_pc \in {"IDLE", "STAGE_1", "STAGE_2"})

ProjectionRequiresCommittedRevision ==
    (((Len(projection_queue) > 0)) => ((revision_epoch >= 1)))

ProjectionQueueDrains ==
    (((\E i \in DOMAIN projection_queue : projection_queue[i] = "s2")) ~> (~((\E i \in DOMAIN projection_queue : projection_queue[i] = "s2"))))

====
