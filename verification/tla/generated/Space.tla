---- MODULE Space ----
EXTENDS Naturals, Sequences, FiniteSets, TLC

ViaSpaces == {"s2", "s3"}
MaxRev == 2
MaxProjQueue == 2
MaxOutbox == 3
ReminderNames == {"space-outbox-ack", "space-proj-retry"}
OutboxMsg == ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SPACE_TO_CATALOG"}, target_actor : {"SpaceCatalogActor"}, target_id : {"global"}, target_method : {"SyncFootprint"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SPACE_TO_CATALOG"}, target_actor : {"SpaceCatalogActor"}, target_id : {"global"}, target_method : {"SyncFootprint"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [pending : {"true"}]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SPACE_TO_CATALOG"}, target_actor : {"SpaceCatalogActor"}, target_id : {"global"}, target_method : {"SyncFootprint"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SPACE_TO_CATALOG"}, target_actor : {"SpaceCatalogActor"}, target_id : {"global"}, target_method : {"SyncFootprint"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [pending_rejected : {"true"}]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SPACE_TO_CATALOG"}, target_actor : {"SpaceCatalogActor"}, target_id : {"global"}, target_method : {"SyncFootprint"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SYMLINK_PROJECTION"}, target_actor : {"SpaceActor"}, target_id : {"s2", "s3"}, target_method : {"ReceiveProjection"}, payload : [via_space : {"s2", "s3"}]])

VARIABLES revision_epoch, projection_queue, outbox, network, reminders, deadline_space_proj_retry, sf_ApplyMutation_pc, sf_ReviewPending_pc, sf_DispatchProjection_pc, sf_DispatchProjection_via, sf_wake_DispatchProjection
vars == <<revision_epoch, projection_queue, outbox, network, reminders, deadline_space_proj_retry, sf_ApplyMutation_pc, sf_ReviewPending_pc, sf_DispatchProjection_pc, sf_DispatchProjection_via, sf_wake_DispatchProjection>>

Init ==
    /\ revision_epoch = 0
    /\ projection_queue = <<>>
    /\ outbox = <<>>
    /\ network = {}
    /\ reminders = {}
    /\ deadline_space_proj_retry = "none"
    /\ sf_ApplyMutation_pc = "IDLE"
    /\ sf_ReviewPending_pc = "IDLE"
    /\ sf_DispatchProjection_pc = "IDLE"
    /\ sf_DispatchProjection_via = "s2"
    /\ sf_wake_DispatchProjection = FALSE

ApplyMutation_RPC ==
    (sf_ApplyMutation_pc = "IDLE") /\ (sf_ReviewPending_pc = "IDLE") /\ (sf_DispatchProjection_pc = "IDLE") /\ (((\E v_sf_ApplyMutation_space_path \in {"__unused__"} : (\E v_sf_ApplyMutation_catalog \in {"__unused__"} : (\E v_sf_ApplyMutation_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ApplyMutation_principal \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink \in {"__unused__"} : (\E v_sf_ApplyMutation_notify_via_space \in {"s2", "s3"} : (\E v_sf_ApplyMutation_notify_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_from_space \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_op_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_old_host_path \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_new_host_path \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_old_entity_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_new_anchor_id \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_expected_link_epoch \in {"__unused__"} : (\E v_sf_ApplyMutation_use_v2_write_gate \in {"__unused__"} : (\E v_sf_ApplyMutation_write_diff_max_facts \in {"__unused__"} : (\E v_sf_ApplyMutation_summary \in {"__unused__"} : (\E v_sf_ApplyMutation_mutation \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (revision_epoch' = (revision_epoch + 1)) /\ (UNCHANGED projection_queue) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (sf_ApplyMutation_pc' = "IDLE") /\ (UNCHANGED sf_ReviewPending_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection))))))))))))))))))))) \/ (\E v_sf_ApplyMutation_space_path \in {"__unused__"} : (\E v_sf_ApplyMutation_catalog \in {"__unused__"} : (\E v_sf_ApplyMutation_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ApplyMutation_principal \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink \in {"__unused__"} : (\E v_sf_ApplyMutation_notify_via_space \in {"s2", "s3"} : (\E v_sf_ApplyMutation_notify_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_from_space \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_op_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_old_host_path \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_new_host_path \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_old_entity_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_new_anchor_id \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_expected_link_epoch \in {"__unused__"} : (\E v_sf_ApplyMutation_use_v2_write_gate \in {"__unused__"} : (\E v_sf_ApplyMutation_write_diff_max_facts \in {"__unused__"} : (\E v_sf_ApplyMutation_summary \in {"__unused__"} : (\E v_sf_ApplyMutation_mutation \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((deadline_space_proj_retry /= "expired")) /\ (revision_epoch' = (revision_epoch + 1)) /\ (projection_queue' = Append(projection_queue, v_sf_ApplyMutation_notify_via_space)) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (reminders' = ((reminders) \cup {"space-proj-retry"})) /\ (deadline_space_proj_retry' = (IF (deadline_space_proj_retry = "none") THEN "armed" ELSE deadline_space_proj_retry)) /\ (sf_ApplyMutation_pc' = "STAGE_1") /\ (UNCHANGED sf_ReviewPending_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection))))))))))))))))))))) \/ (\E v_sf_ApplyMutation_space_path \in {"__unused__"} : (\E v_sf_ApplyMutation_catalog \in {"__unused__"} : (\E v_sf_ApplyMutation_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ApplyMutation_principal \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink \in {"__unused__"} : (\E v_sf_ApplyMutation_notify_via_space \in {"s2", "s3"} : (\E v_sf_ApplyMutation_notify_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_from_space \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_op_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_old_host_path \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_new_host_path \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_old_entity_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_new_anchor_id \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_expected_link_epoch \in {"__unused__"} : (\E v_sf_ApplyMutation_use_v2_write_gate \in {"__unused__"} : (\E v_sf_ApplyMutation_write_diff_max_facts \in {"__unused__"} : (\E v_sf_ApplyMutation_summary \in {"__unused__"} : (\E v_sf_ApplyMutation_mutation \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((deadline_space_proj_retry /= "expired")) /\ (revision_epoch' = (revision_epoch + 1)) /\ (projection_queue' = Append(projection_queue, v_sf_ApplyMutation_notify_via_space)) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (reminders' = reminders) /\ (deadline_space_proj_retry' = (IF (deadline_space_proj_retry = "none") THEN "armed" ELSE deadline_space_proj_retry)) /\ (sf_ApplyMutation_pc' = "STAGE_1") /\ (UNCHANGED sf_ReviewPending_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection))))))))))))))))))))) \/ (\E v_sf_ApplyMutation_space_path \in {"__unused__"} : (\E v_sf_ApplyMutation_catalog \in {"__unused__"} : (\E v_sf_ApplyMutation_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ApplyMutation_principal \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink \in {"__unused__"} : (\E v_sf_ApplyMutation_notify_via_space \in {"s2", "s3"} : (\E v_sf_ApplyMutation_notify_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_from_space \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_op_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_old_host_path \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_new_host_path \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_old_entity_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_new_anchor_id \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_expected_link_epoch \in {"__unused__"} : (\E v_sf_ApplyMutation_use_v2_write_gate \in {"__unused__"} : (\E v_sf_ApplyMutation_write_diff_max_facts \in {"__unused__"} : (\E v_sf_ApplyMutation_summary \in {"__unused__"} : (\E v_sf_ApplyMutation_mutation \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (outbox' = Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [pending |-> "true"]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (sf_ApplyMutation_pc' = "IDLE") /\ (UNCHANGED sf_ReviewPending_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection))))))))))))))))))))) \/ (\E v_sf_ApplyMutation_space_path \in {"__unused__"} : (\E v_sf_ApplyMutation_catalog \in {"__unused__"} : (\E v_sf_ApplyMutation_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ApplyMutation_principal \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink \in {"__unused__"} : (\E v_sf_ApplyMutation_notify_via_space \in {"s2", "s3"} : (\E v_sf_ApplyMutation_notify_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_from_space \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_op_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_old_host_path \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_new_host_path \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_old_entity_id \in {"__unused__"} : (\E v_sf_ApplyMutation_hoist_new_anchor_id \in {"__unused__"} : (\E v_sf_ApplyMutation_via_symlink_link_id \in {"__unused__"} : (\E v_sf_ApplyMutation_expected_link_epoch \in {"__unused__"} : (\E v_sf_ApplyMutation_use_v2_write_gate \in {"__unused__"} : (\E v_sf_ApplyMutation_write_diff_max_facts \in {"__unused__"} : (\E v_sf_ApplyMutation_summary \in {"__unused__"} : (\E v_sf_ApplyMutation_mutation \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (sf_ApplyMutation_pc' = "IDLE") /\ (UNCHANGED sf_ReviewPending_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection)))))))))))))))))))))))

ApplyMutation_Stage1 ==
    (sf_ApplyMutation_pc = "STAGE_1") /\ (((UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (sf_ApplyMutation_pc' = "STAGE_2") /\ (UNCHANGED sf_ReviewPending_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (sf_wake_DispatchProjection' = TRUE)))

ApplyMutation_Stage2 ==
    (sf_ApplyMutation_pc = "STAGE_2") /\ (((UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (sf_ApplyMutation_pc' = "IDLE") /\ (UNCHANGED sf_ReviewPending_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection)))

ReviewPending_RPC ==
    (sf_ApplyMutation_pc = "IDLE") /\ (sf_ReviewPending_pc = "IDLE") /\ (sf_DispatchProjection_pc = "IDLE") /\ (((\E v_sf_ReviewPending_space_path \in {"__unused__"} : (\E v_sf_ReviewPending_catalog \in {"__unused__"} : (\E v_sf_ReviewPending_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReviewPending_reviewer \in {"__unused__"} : (\E v_sf_ReviewPending_pending_id \in {"__unused__"} : (\E v_sf_ReviewPending_approve \in {"__unused__"} : (\E v_sf_ReviewPending_comment \in {"__unused__"} : (\E v_sf_ReviewPending_notify_via_space \in {"s2", "s3"} : (\E v_sf_ReviewPending_notify_link_id \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (revision_epoch' = (revision_epoch + 1)) /\ (UNCHANGED projection_queue) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (sf_ReviewPending_pc' = "IDLE") /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection))))))))))) \/ (\E v_sf_ReviewPending_space_path \in {"__unused__"} : (\E v_sf_ReviewPending_catalog \in {"__unused__"} : (\E v_sf_ReviewPending_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReviewPending_reviewer \in {"__unused__"} : (\E v_sf_ReviewPending_pending_id \in {"__unused__"} : (\E v_sf_ReviewPending_approve \in {"__unused__"} : (\E v_sf_ReviewPending_comment \in {"__unused__"} : (\E v_sf_ReviewPending_notify_via_space \in {"s2", "s3"} : (\E v_sf_ReviewPending_notify_link_id \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((deadline_space_proj_retry /= "expired")) /\ (revision_epoch' = (revision_epoch + 1)) /\ (projection_queue' = Append(projection_queue, v_sf_ReviewPending_notify_via_space)) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (reminders' = ((reminders) \cup {"space-proj-retry"})) /\ (deadline_space_proj_retry' = (IF (deadline_space_proj_retry = "none") THEN "armed" ELSE deadline_space_proj_retry)) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (sf_ReviewPending_pc' = "STAGE_1") /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection))))))))))) \/ (\E v_sf_ReviewPending_space_path \in {"__unused__"} : (\E v_sf_ReviewPending_catalog \in {"__unused__"} : (\E v_sf_ReviewPending_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReviewPending_reviewer \in {"__unused__"} : (\E v_sf_ReviewPending_pending_id \in {"__unused__"} : (\E v_sf_ReviewPending_approve \in {"__unused__"} : (\E v_sf_ReviewPending_comment \in {"__unused__"} : (\E v_sf_ReviewPending_notify_via_space \in {"s2", "s3"} : (\E v_sf_ReviewPending_notify_link_id \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((deadline_space_proj_retry /= "expired")) /\ (revision_epoch' = (revision_epoch + 1)) /\ (projection_queue' = Append(projection_queue, v_sf_ReviewPending_notify_via_space)) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (reminders' = reminders) /\ (deadline_space_proj_retry' = (IF (deadline_space_proj_retry = "none") THEN "armed" ELSE deadline_space_proj_retry)) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (sf_ReviewPending_pc' = "STAGE_1") /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection))))))))))) \/ (\E v_sf_ReviewPending_space_path \in {"__unused__"} : (\E v_sf_ReviewPending_catalog \in {"__unused__"} : (\E v_sf_ReviewPending_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReviewPending_reviewer \in {"__unused__"} : (\E v_sf_ReviewPending_pending_id \in {"__unused__"} : (\E v_sf_ReviewPending_approve \in {"__unused__"} : (\E v_sf_ReviewPending_comment \in {"__unused__"} : (\E v_sf_ReviewPending_notify_via_space \in {"s2", "s3"} : (\E v_sf_ReviewPending_notify_link_id \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (outbox' = Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [pending_rejected |-> "true"]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (sf_ReviewPending_pc' = "IDLE") /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection))))))))))) \/ (\E v_sf_ReviewPending_space_path \in {"__unused__"} : (\E v_sf_ReviewPending_catalog \in {"__unused__"} : (\E v_sf_ReviewPending_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReviewPending_reviewer \in {"__unused__"} : (\E v_sf_ReviewPending_pending_id \in {"__unused__"} : (\E v_sf_ReviewPending_approve \in {"__unused__"} : (\E v_sf_ReviewPending_comment \in {"__unused__"} : (\E v_sf_ReviewPending_notify_via_space \in {"s2", "s3"} : (\E v_sf_ReviewPending_notify_link_id \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(projection_queue) < MaxProjQueue)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (sf_ReviewPending_pc' = "IDLE") /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection)))))))))))))

ReviewPending_Stage1 ==
    (sf_ReviewPending_pc = "STAGE_1") /\ (((UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (sf_ReviewPending_pc' = "STAGE_2") /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (sf_wake_DispatchProjection' = TRUE)))

ReviewPending_Stage2 ==
    (sf_ReviewPending_pc = "STAGE_2") /\ (((UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (sf_ReviewPending_pc' = "IDLE") /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection)))

RollbackBotBatch_RPC ==
    (sf_ApplyMutation_pc = "IDLE") /\ (sf_ReviewPending_pc = "IDLE") /\ (sf_DispatchProjection_pc = "IDLE") /\ (((\E v_sf_RollbackBotBatch_space_path \in {"__unused__"} : (\E v_sf_RollbackBotBatch_catalog \in {"__unused__"} : (\E v_sf_RollbackBotBatch_ancestor_ontologies \in {"__unused__"} : (\E v_sf_RollbackBotBatch_admin \in {"__unused__"} : (\E v_sf_RollbackBotBatch_req \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (revision_epoch' = (revision_epoch + 1)) /\ (UNCHANGED projection_queue) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_ReviewPending_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection))))))) \/ (\E v_sf_RollbackBotBatch_space_path \in {"__unused__"} : (\E v_sf_RollbackBotBatch_catalog \in {"__unused__"} : (\E v_sf_RollbackBotBatch_ancestor_ontologies \in {"__unused__"} : (\E v_sf_RollbackBotBatch_admin \in {"__unused__"} : (\E v_sf_RollbackBotBatch_req \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_ReviewPending_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection))))))) \/ (\E v_sf_RollbackBotBatch_space_path \in {"__unused__"} : (\E v_sf_RollbackBotBatch_catalog \in {"__unused__"} : (\E v_sf_RollbackBotBatch_ancestor_ontologies \in {"__unused__"} : (\E v_sf_RollbackBotBatch_admin \in {"__unused__"} : (\E v_sf_RollbackBotBatch_req \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_ReviewPending_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection)))))))))

DispatchProjection_Entry ==
    (sf_DispatchProjection_pc = "IDLE") /\ (sf_wake_DispatchProjection = TRUE) /\ (((((Len(projection_queue) > 0)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ (((Len(Tail(projection_queue)) > 0))) /\ (UNCHANGED revision_epoch) /\ (projection_queue' = Tail(projection_queue)) /\ (outbox' = Append(outbox, [boundary |-> "SYMLINK_PROJECTION", target_actor |-> "SpaceActor", target_id |-> Head(projection_queue), target_method |-> "ReceiveProjection", payload |-> [via_space |-> Head(projection_queue)]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_ReviewPending_pc) /\ (sf_DispatchProjection_pc' = "STAGE_1") /\ (sf_DispatchProjection_via' = Head(projection_queue)) /\ (sf_wake_DispatchProjection' = TRUE)) \/ (((Len(projection_queue) > 0)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((~((Len(Tail(projection_queue)) > 0)))) /\ (UNCHANGED revision_epoch) /\ (projection_queue' = Tail(projection_queue)) /\ (outbox' = Append(outbox, [boundary |-> "SYMLINK_PROJECTION", target_actor |-> "SpaceActor", target_id |-> Head(projection_queue), target_method |-> "ReceiveProjection", payload |-> [via_space |-> Head(projection_queue)]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_ReviewPending_pc) /\ (sf_DispatchProjection_pc' = "STAGE_1") /\ (sf_DispatchProjection_via' = Head(projection_queue)) /\ (sf_wake_DispatchProjection' = FALSE))))

DispatchProjection_WakeDrain ==
    /\ (sf_wake_DispatchProjection = TRUE)
    /\ (sf_DispatchProjection_pc = "IDLE")
    /\ (~((((Len(projection_queue) > 0)))))
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_space_proj_retry)
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_ReviewPending_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (sf_wake_DispatchProjection' = FALSE)

DispatchProjection_Stage1 ==
    (sf_DispatchProjection_pc = "STAGE_1") /\ ((((((Len(projection_queue) = 0))) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (reminders' = ((reminders) \ {"space-proj-retry"})) /\ (deadline_space_proj_retry' = "none") /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_ReviewPending_pc) /\ (sf_DispatchProjection_pc' = "STAGE_2") /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection)) \/ (((~((Len(projection_queue) = 0)))) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_ReviewPending_pc) /\ (sf_DispatchProjection_pc' = "STAGE_2") /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection))))

DispatchProjection_Stage2 ==
    (sf_DispatchProjection_pc = "STAGE_2") /\ (((UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_ReviewPending_pc) /\ (sf_DispatchProjection_pc' = "IDLE") /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection)))

ReceiveProjection_RPC ==
    (sf_ApplyMutation_pc = "IDLE") /\ (sf_ReviewPending_pc = "IDLE") /\ (sf_DispatchProjection_pc = "IDLE") /\ (((\E v_sf_ReceiveProjection_space_path \in {"__unused__"} : (\E v_sf_ReceiveProjection_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReceiveProjection_link_id \in {"__unused__"} : (\E v_sf_ReceiveProjection_epoch \in {"__unused__"} : (\E v_sf_ReceiveProjection_unlinked \in {"__unused__"} : (\E v_sf_ReceiveProjection_facts \in {"__unused__"} : (((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_ReviewPending_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection)))))))) \/ (\E v_sf_ReceiveProjection_space_path \in {"__unused__"} : (\E v_sf_ReceiveProjection_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReceiveProjection_link_id \in {"__unused__"} : (\E v_sf_ReceiveProjection_epoch \in {"__unused__"} : (\E v_sf_ReceiveProjection_unlinked \in {"__unused__"} : (\E v_sf_ReceiveProjection_facts \in {"__unused__"} : (((sf_wake_DispatchProjection = FALSE)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_ReviewPending_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection))))))))))

RetryHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED outbox)
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_space_proj_retry)
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_ReviewPending_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (UNCHANGED sf_wake_DispatchProjection)

AckHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (outbox' = Tail(outbox))
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_space_proj_retry)
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_ReviewPending_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (UNCHANGED sf_wake_DispatchProjection)

SettleNetworkMsg ==
    (\E msg \in network : (((network /= {})) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED projection_queue) /\ (UNCHANGED outbox) /\ (network' = (network \ {msg})) /\ (UNCHANGED reminders) /\ (UNCHANGED deadline_space_proj_retry) /\ (UNCHANGED sf_ApplyMutation_pc) /\ (UNCHANGED sf_ReviewPending_pc) /\ (UNCHANGED sf_DispatchProjection_pc) /\ (UNCHANGED sf_DispatchProjection_via) /\ (UNCHANGED sf_wake_DispatchProjection)))

FireReminder_space_proj_retry ==
    /\ (deadline_space_proj_retry = "expired")
    /\ ("space-proj-retry" \in reminders)
    /\ (sf_DispatchProjection_pc = "IDLE")
    /\ (sf_wake_DispatchProjection = FALSE)
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_space_proj_retry)
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_ReviewPending_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (sf_wake_DispatchProjection' = TRUE)

ElapseReminder_space_proj_retry ==
    /\ (deadline_space_proj_retry = "armed")
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (deadline_space_proj_retry' = "expired")
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_ReviewPending_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (UNCHANGED sf_wake_DispatchProjection)

RearmReminder_space_proj_retry ==
    /\ (deadline_space_proj_retry = "armed")
    /\ (~("space-proj-retry" \in reminders))
    /\ (sf_DispatchProjection_pc = "IDLE")
    /\ (sf_wake_DispatchProjection = FALSE)
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (reminders' = ((reminders) \cup {"space-proj-retry"}))
    /\ (UNCHANGED deadline_space_proj_retry)
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_ReviewPending_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (UNCHANGED sf_wake_DispatchProjection)

ReconcileExpiredReminder_space_proj_retry ==
    /\ (deadline_space_proj_retry = "expired")
    /\ (~("space-proj-retry" \in reminders))
    /\ (sf_DispatchProjection_pc = "IDLE")
    /\ (sf_wake_DispatchProjection = FALSE)
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_space_proj_retry)
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_ReviewPending_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (sf_wake_DispatchProjection' = TRUE)

DropWake_DispatchProjection ==
    /\ (sf_wake_DispatchProjection = TRUE)
    /\ (deadline_space_proj_retry /= "none")
    /\ (ENABLED DispatchProjection_Entry)
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED projection_queue)
    /\ (UNCHANGED outbox)
    /\ (UNCHANGED network)
    /\ (UNCHANGED reminders)
    /\ (UNCHANGED deadline_space_proj_retry)
    /\ (UNCHANGED sf_ApplyMutation_pc)
    /\ (UNCHANGED sf_ReviewPending_pc)
    /\ (UNCHANGED sf_DispatchProjection_pc)
    /\ (UNCHANGED sf_DispatchProjection_via)
    /\ (sf_wake_DispatchProjection' = FALSE)

AllInternalIdle ==
    /\ (Len(outbox) = 0)
    /\ (network = {})
    /\ (sf_ApplyMutation_pc = "IDLE")
    /\ (sf_ReviewPending_pc = "IDLE")
    /\ (sf_DispatchProjection_pc = "IDLE")
    /\ (sf_wake_DispatchProjection = FALSE)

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
    \/ ReviewPending_Stage1
    \/ ReviewPending_Stage2
    \/ RollbackBotBatch_RPC
    \/ DispatchProjection_Entry
    \/ DispatchProjection_WakeDrain
    \/ DispatchProjection_Stage1
    \/ DispatchProjection_Stage2
    \/ ReceiveProjection_RPC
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
    /\ WF_vars(ReviewPending_Stage1)
    /\ WF_vars(ReviewPending_Stage2)
    /\ WF_vars(DispatchProjection_Stage1)
    /\ WF_vars(DispatchProjection_Stage2)
    /\ WF_vars(FireReminder_space_proj_retry)
    /\ WF_vars(ElapseReminder_space_proj_retry)
    /\ WF_vars(RearmReminder_space_proj_retry)
    /\ WF_vars(ReconcileExpiredReminder_space_proj_retry)
    /\ SF_vars(DispatchProjection_Entry)
    /\ SF_vars(DispatchProjection_WakeDrain)

TypeOK ==
    /\ (revision_epoch \in 0..2)
    /\ (projection_queue \in Seq({"s2", "s3"}) /\ Len(projection_queue) <= MaxProjQueue)
    /\ ((outbox \in Seq(OutboxMsg)) /\ (Len(outbox) <= MaxOutbox))
    /\ (network \subseteq OutboxMsg)
    /\ (reminders \subseteq ReminderNames)
    /\ (deadline_space_proj_retry \in {"armed", "expired", "none"})
    /\ (sf_ApplyMutation_pc \in {"IDLE", "STAGE_1", "STAGE_2"})
    /\ (sf_ReviewPending_pc \in {"IDLE", "STAGE_1", "STAGE_2"})
    /\ (sf_DispatchProjection_pc \in {"IDLE", "STAGE_1", "STAGE_2"})
    /\ (sf_DispatchProjection_via \in {"s2", "s3"})
    /\ (sf_wake_DispatchProjection \in BOOLEAN)

ProjectionRequiresCommittedRevision ==
    (((Len(projection_queue) > 0)) => ((revision_epoch >= 1)))

ProjectionQueueDrains ==
    (((\E i \in DOMAIN projection_queue : projection_queue[i] = "s2")) ~> (~((\E i \in DOMAIN projection_queue : projection_queue[i] = "s2"))))

====
