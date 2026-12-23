---- MODULE SpaceCatalog ----
EXTENDS Naturals, Sequences, FiniteSets, TLC

Spaces == {"/general", "/sales"}
MaxEpoch == 3
MaxOutbox == 4
ReminderNames == {"catalog-outbox-ack"}
OutboxMsg == [boundary : {"SPACE_TO_JOURNAL"}, target_actor : {"EventJournalActor"}, target_id : {"global"}, target_method : {"AppendBatch"}, payload : [space_path : {"/general", "/sales"}]]

VARIABLES epoch, outbox, network, reminders
vars == <<epoch, outbox, network, reminders>>

Init ==
    /\ epoch = 1
    /\ outbox = <<>>
    /\ network = {}
    /\ reminders = {}

ApplyCatalogCommand_RPC ==
    (((\E v_sf_ApplyCatalogCommand_kind \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_actor \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_space_path \in {"/general", "/sales"} : (\E v_sf_ApplyCatalogCommand_explicit_mode \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_vault_fence \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_subject_id \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_perm_mask \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_ceiling \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_package_visibility \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_default_object_visibility \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_imports \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_propose_peer_link_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_modify_peer_link_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_review_peer_link_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_revoke_peer_link_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_move_entity_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_entity_settings_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_archive_space_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_archive_entities_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_restore_archived_req \in {"__unused__"} : (((epoch < MaxEpoch)) /\ ((Len(outbox) + 1 <= MaxOutbox)) /\ (epoch' = (epoch + 1)) /\ (outbox' = Append(outbox, [boundary |-> "SPACE_TO_JOURNAL", target_actor |-> "EventJournalActor", target_id |-> "global", target_method |-> "AppendBatch", payload |-> [space_path |-> v_sf_ApplyCatalogCommand_space_path]])) /\ (UNCHANGED network) /\ (UNCHANGED reminders)))))))))))))))))))))) \/ (\E v_sf_ApplyCatalogCommand_kind \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_actor \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_space_path \in {"/general", "/sales"} : (\E v_sf_ApplyCatalogCommand_explicit_mode \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_vault_fence \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_subject_id \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_perm_mask \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_ceiling \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_package_visibility \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_default_object_visibility \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_imports \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_propose_peer_link_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_modify_peer_link_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_review_peer_link_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_revoke_peer_link_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_move_entity_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_entity_settings_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_archive_space_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_archive_entities_req \in {"__unused__"} : (\E v_sf_ApplyCatalogCommand_restore_archived_req \in {"__unused__"} : (((epoch < MaxEpoch)) /\ (UNCHANGED epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))))))))))))))))))))))

SyncFootprint_RPC ==
    ((\E v_sf_SyncFootprint_space_path \in {"/general", "/sales"} : (\E v_sf_SyncFootprint_space_state \in {"__unused__"} : ((UNCHANGED epoch) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)))))

RetryHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED epoch)
    /\ (UNCHANGED outbox)
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)

AckHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED epoch)
    /\ (outbox' = Tail(outbox))
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)

SettleNetworkMsg ==
    (\E msg \in network : (((network /= {})) /\ (UNCHANGED epoch) /\ (UNCHANGED outbox) /\ (network' = (network \ {msg})) /\ (UNCHANGED reminders)))

AllInternalIdle ==
    /\ (Len(outbox) = 0)
    /\ (network = {})

QuiescentIdle ==
    /\ (AllInternalIdle)
    /\ (reminders = {})
    /\ (UNCHANGED vars)

Next ==
    \/ ApplyCatalogCommand_RPC
    \/ SyncFootprint_RPC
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
    /\ ((outbox \in Seq(OutboxMsg)) /\ (Len(outbox) <= MaxOutbox))
    /\ (network \subseteq OutboxMsg)
    /\ (reminders \subseteq ReminderNames)

EpochPositive ==
    (epoch >= 1)

====
