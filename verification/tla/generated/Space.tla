---- MODULE Space ----
EXTENDS Naturals, Sequences, FiniteSets, TLC

MaxRev == 2
MaxOutbox == 3
ReminderNames == {"space-outbox-ack"}
OutboxMsg == ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SPACE_TO_CATALOG"}, target_actor : {"SpaceCatalogActor"}, target_id : {"global"}, target_method : {"SyncFootprint"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [pending : {"true"}]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SPACE_TO_CATALOG"}, target_actor : {"SpaceCatalogActor"}, target_id : {"global"}, target_method : {"SyncFootprint"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [pending_rejected : {"true"}]]) \cup ([boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [rev_epoch : 0..2]]) \cup ([boundary : {"SPACE_TO_CATALOG"}, target_actor : {"SpaceCatalogActor"}, target_id : {"global"}, target_method : {"SyncFootprint"}, payload : [rev_epoch : 0..2]])

VARIABLES revision_epoch, outbox, network, reminders
vars == <<revision_epoch, outbox, network, reminders>>

Init ==
    /\ revision_epoch = 0
    /\ outbox = <<>>
    /\ network = {}
    /\ reminders = {}

ApplyMutation_RPC ==
    (((\E v_sf_ApplyMutation_space_path \in {"__unused__"} : (\E v_sf_ApplyMutation_catalog \in {"__unused__"} : (\E v_sf_ApplyMutation_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ApplyMutation_principal \in {"__unused__"} : (\E v_sf_ApplyMutation_write_diff_max_facts \in {"__unused__"} : (\E v_sf_ApplyMutation_summary \in {"__unused__"} : (\E v_sf_ApplyMutation_mutation \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ (revision_epoch' = (revision_epoch + 1)) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))))))) \/ (\E v_sf_ApplyMutation_space_path \in {"__unused__"} : (\E v_sf_ApplyMutation_catalog \in {"__unused__"} : (\E v_sf_ApplyMutation_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ApplyMutation_principal \in {"__unused__"} : (\E v_sf_ApplyMutation_write_diff_max_facts \in {"__unused__"} : (\E v_sf_ApplyMutation_summary \in {"__unused__"} : (\E v_sf_ApplyMutation_mutation \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ (UNCHANGED revision_epoch) /\ (outbox' = Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [pending |-> "true"]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))))))) \/ (\E v_sf_ApplyMutation_space_path \in {"__unused__"} : (\E v_sf_ApplyMutation_catalog \in {"__unused__"} : (\E v_sf_ApplyMutation_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ApplyMutation_principal \in {"__unused__"} : (\E v_sf_ApplyMutation_write_diff_max_facts \in {"__unused__"} : (\E v_sf_ApplyMutation_summary \in {"__unused__"} : (\E v_sf_ApplyMutation_mutation \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)))))))))))

ReviewPending_RPC ==
    (((\E v_sf_ReviewPending_space_path \in {"__unused__"} : (\E v_sf_ReviewPending_catalog \in {"__unused__"} : (\E v_sf_ReviewPending_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReviewPending_reviewer \in {"__unused__"} : (\E v_sf_ReviewPending_pending_id \in {"__unused__"} : (\E v_sf_ReviewPending_approve \in {"__unused__"} : (\E v_sf_ReviewPending_comment \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ (revision_epoch' = (revision_epoch + 1)) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))))))) \/ (\E v_sf_ReviewPending_space_path \in {"__unused__"} : (\E v_sf_ReviewPending_catalog \in {"__unused__"} : (\E v_sf_ReviewPending_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReviewPending_reviewer \in {"__unused__"} : (\E v_sf_ReviewPending_pending_id \in {"__unused__"} : (\E v_sf_ReviewPending_approve \in {"__unused__"} : (\E v_sf_ReviewPending_comment \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ (UNCHANGED revision_epoch) /\ (outbox' = Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [pending_rejected |-> "true"]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))))))) \/ (\E v_sf_ReviewPending_space_path \in {"__unused__"} : (\E v_sf_ReviewPending_catalog \in {"__unused__"} : (\E v_sf_ReviewPending_ancestor_ontologies \in {"__unused__"} : (\E v_sf_ReviewPending_reviewer \in {"__unused__"} : (\E v_sf_ReviewPending_pending_id \in {"__unused__"} : (\E v_sf_ReviewPending_approve \in {"__unused__"} : (\E v_sf_ReviewPending_comment \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)))))))))))

RollbackBotBatch_RPC ==
    (((\E v_sf_RollbackBotBatch_space_path \in {"__unused__"} : (\E v_sf_RollbackBotBatch_catalog \in {"__unused__"} : (\E v_sf_RollbackBotBatch_ancestor_ontologies \in {"__unused__"} : (\E v_sf_RollbackBotBatch_admin \in {"__unused__"} : (\E v_sf_RollbackBotBatch_req \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ ((Len(outbox) + 2 <= MaxOutbox)) /\ (revision_epoch' = (revision_epoch + 1)) /\ (outbox' = Append(Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [rev_epoch |-> (revision_epoch + 1)]]), [boundary |-> "SPACE_TO_CATALOG", target_actor |-> "SpaceCatalogActor", target_id |-> "global", target_method |-> "SyncFootprint", payload |-> [rev_epoch |-> (revision_epoch + 1)]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))))) \/ (\E v_sf_RollbackBotBatch_space_path \in {"__unused__"} : (\E v_sf_RollbackBotBatch_catalog \in {"__unused__"} : (\E v_sf_RollbackBotBatch_ancestor_ontologies \in {"__unused__"} : (\E v_sf_RollbackBotBatch_admin \in {"__unused__"} : (\E v_sf_RollbackBotBatch_req \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))))) \/ (\E v_sf_RollbackBotBatch_space_path \in {"__unused__"} : (\E v_sf_RollbackBotBatch_catalog \in {"__unused__"} : (\E v_sf_RollbackBotBatch_ancestor_ontologies \in {"__unused__"} : (\E v_sf_RollbackBotBatch_admin \in {"__unused__"} : (\E v_sf_RollbackBotBatch_req \in {"__unused__"} : (((revision_epoch < MaxRev)) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)))))))))

RetryHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED revision_epoch)
    /\ (UNCHANGED outbox)
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)

AckHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED revision_epoch)
    /\ (outbox' = Tail(outbox))
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)

SettleNetworkMsg ==
    (\E msg \in network : (((network /= {})) /\ (UNCHANGED revision_epoch) /\ (UNCHANGED outbox) /\ (network' = (network \ {msg})) /\ (UNCHANGED reminders)))

AllInternalIdle ==
    /\ (Len(outbox) = 0)
    /\ (network = {})

QuiescentIdle ==
    /\ (AllInternalIdle)
    /\ (reminders = {})
    /\ (UNCHANGED vars)

Next ==
    \/ ApplyMutation_RPC
    \/ ReviewPending_RPC
    \/ RollbackBotBatch_RPC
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
    /\ (revision_epoch \in 0..2)
    /\ ((outbox \in Seq(OutboxMsg)) /\ (Len(outbox) <= MaxOutbox))
    /\ (network \subseteq OutboxMsg)
    /\ (reminders \subseteq ReminderNames)

RevisionNonNegative ==
    (revision_epoch >= 0)

====
