---- MODULE PeerLink ----
EXTENDS Naturals, Sequences, FiniteSets, TLC

MaxLinkVer == 2
ReminderNames == {}

VARIABLES status, version, source_approved, revoked_once, outbox, network, reminders
vars == <<status, version, source_approved, revoked_once, outbox, network, reminders>>

Init ==
    /\ status = "NONE"
    /\ version = 0
    /\ source_approved = FALSE
    /\ revoked_once = FALSE
    /\ outbox = <<>>
    /\ network = {}
    /\ reminders = {}

Propose_RPC ==
    (((\E v_sf_Propose_source_authorized \in BOOLEAN : (\E v_sf_Propose_target_auto_accept \in BOOLEAN : ((((status = "NONE") /\ ~(v_sf_Propose_source_authorized))) /\ (status' = "PENDING_SOURCE") /\ (version' = 1) /\ (source_approved' = FALSE) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)))) \/ (\E v_sf_Propose_source_authorized \in BOOLEAN : (\E v_sf_Propose_target_auto_accept \in BOOLEAN : (((((status = "NONE") /\ v_sf_Propose_source_authorized) /\ v_sf_Propose_target_auto_accept)) /\ (status' = "ACTIVE") /\ (version' = 1) /\ (source_approved' = TRUE) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)))) \/ (\E v_sf_Propose_source_authorized \in BOOLEAN : (\E v_sf_Propose_target_auto_accept \in BOOLEAN : (((((status = "NONE") /\ v_sf_Propose_source_authorized) /\ ~(v_sf_Propose_target_auto_accept))) /\ (status' = "PENDING_TARGET") /\ (version' = 1) /\ (source_approved' = TRUE) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)))) \/ (\E v_sf_Propose_source_authorized \in BOOLEAN : (\E v_sf_Propose_target_auto_accept \in BOOLEAN : (((status /= "NONE")) /\ (UNCHANGED status) /\ (UNCHANGED version) /\ (UNCHANGED source_approved) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))))

ApproveSource_RPC ==
    (((\E v_sf_ApproveSource_expected_version \in 0..2 : (\E v_sf_ApproveSource_source_authorized \in BOOLEAN : (\E v_sf_ApproveSource_target_auto_accept \in BOOLEAN : ((((((status = "PENDING_SOURCE") /\ (v_sf_ApproveSource_expected_version = version)) /\ v_sf_ApproveSource_source_authorized) /\ ~(v_sf_ApproveSource_target_auto_accept))) /\ (status' = "PENDING_TARGET") /\ (UNCHANGED version) /\ (source_approved' = TRUE) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))) \/ (\E v_sf_ApproveSource_expected_version \in 0..2 : (\E v_sf_ApproveSource_source_authorized \in BOOLEAN : (\E v_sf_ApproveSource_target_auto_accept \in BOOLEAN : ((((((status = "PENDING_SOURCE") /\ (v_sf_ApproveSource_expected_version = version)) /\ v_sf_ApproveSource_source_authorized) /\ v_sf_ApproveSource_target_auto_accept)) /\ (status' = "ACTIVE") /\ (UNCHANGED version) /\ (source_approved' = TRUE) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))) \/ (\E v_sf_ApproveSource_expected_version \in 0..2 : (\E v_sf_ApproveSource_source_authorized \in BOOLEAN : (\E v_sf_ApproveSource_target_auto_accept \in BOOLEAN : (((((status /= "PENDING_SOURCE") \/ (v_sf_ApproveSource_expected_version /= version)) \/ ~(v_sf_ApproveSource_source_authorized))) /\ (UNCHANGED status) /\ (UNCHANGED version) /\ (UNCHANGED source_approved) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)))))))

ApproveTarget_RPC ==
    (((\E v_sf_ApproveTarget_expected_version \in 0..2 : (((((status = "PENDING_TARGET") /\ (v_sf_ApproveTarget_expected_version = version)) /\ (version > 0))) /\ (status' = "ACTIVE") /\ (UNCHANGED version) /\ (UNCHANGED source_approved) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders))) \/ (\E v_sf_ApproveTarget_expected_version \in 0..2 : (((((status /= "PENDING_TARGET") \/ (v_sf_ApproveTarget_expected_version /= version)) \/ (version = 0))) /\ (UNCHANGED status) /\ (UNCHANGED version) /\ (UNCHANGED source_approved) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)))))

Modify_RPC ==
    (((\E v_sf_Modify_expected_version \in 0..2 : (\E v_sf_Modify_source_authorized \in BOOLEAN : (\E v_sf_Modify_target_auto_accept \in BOOLEAN : (((version < MaxLinkVer)) /\ (((((status = "ACTIVE") /\ (version < 2)) /\ (v_sf_Modify_expected_version = version)) /\ ~(v_sf_Modify_source_authorized))) /\ (status' = "PENDING_SOURCE") /\ (version' = (version + 1)) /\ (source_approved' = FALSE) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))) \/ (\E v_sf_Modify_expected_version \in 0..2 : (\E v_sf_Modify_source_authorized \in BOOLEAN : (\E v_sf_Modify_target_auto_accept \in BOOLEAN : (((version < MaxLinkVer)) /\ ((((((status = "ACTIVE") /\ (version < 2)) /\ (v_sf_Modify_expected_version = version)) /\ v_sf_Modify_source_authorized) /\ ~(v_sf_Modify_target_auto_accept))) /\ (status' = "PENDING_TARGET") /\ (version' = (version + 1)) /\ (source_approved' = TRUE) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))) \/ (\E v_sf_Modify_expected_version \in 0..2 : (\E v_sf_Modify_source_authorized \in BOOLEAN : (\E v_sf_Modify_target_auto_accept \in BOOLEAN : (((version < MaxLinkVer)) /\ ((((((status = "ACTIVE") /\ (version < 2)) /\ (v_sf_Modify_expected_version = version)) /\ v_sf_Modify_source_authorized) /\ v_sf_Modify_target_auto_accept)) /\ (UNCHANGED status) /\ (version' = (version + 1)) /\ (source_approved' = TRUE) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))) \/ (\E v_sf_Modify_expected_version \in 0..2 : (\E v_sf_Modify_source_authorized \in BOOLEAN : (\E v_sf_Modify_target_auto_accept \in BOOLEAN : (((version < MaxLinkVer)) /\ ((((status /= "ACTIVE") \/ (version >= 2)) \/ (v_sf_Modify_expected_version /= version))) /\ (UNCHANGED status) /\ (UNCHANGED version) /\ (UNCHANGED source_approved) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)))))))

Revoke_RPC ==
    ((((((status /= "NONE") /\ (status /= "REVOKED"))) /\ (status' = "REVOKED") /\ (UNCHANGED version) /\ (UNCHANGED source_approved) /\ (revoked_once' = TRUE) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)) \/ ((((status = "NONE") \/ (status = "REVOKED"))) /\ (UNCHANGED status) /\ (UNCHANGED version) /\ (UNCHANGED source_approved) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))

ArchiveRevoke_RPC ==
    ((((((status /= "NONE") /\ (status /= "REVOKED"))) /\ (status' = "REVOKED") /\ (UNCHANGED version) /\ (UNCHANGED source_approved) /\ (revoked_once' = TRUE) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)) \/ ((((status = "NONE") \/ (status = "REVOKED"))) /\ (UNCHANGED status) /\ (UNCHANGED version) /\ (UNCHANGED source_approved) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))

RestoreEntity_RPC ==
    (((((status = "REVOKED")) /\ (status' = "REVOKED") /\ (UNCHANGED version) /\ (UNCHANGED source_approved) /\ (revoked_once' = TRUE) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders)) \/ (((status /= "REVOKED")) /\ (UNCHANGED status) /\ (UNCHANGED version) /\ (UNCHANGED source_approved) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (UNCHANGED network) /\ (UNCHANGED reminders))))

RetryHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED status)
    /\ (UNCHANGED version)
    /\ (UNCHANGED source_approved)
    /\ (UNCHANGED revoked_once)
    /\ (UNCHANGED outbox)
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)

AckHeadOutbox ==
    /\ (Len(outbox) > 0)
    /\ (UNCHANGED status)
    /\ (UNCHANGED version)
    /\ (UNCHANGED source_approved)
    /\ (UNCHANGED revoked_once)
    /\ (outbox' = Tail(outbox))
    /\ (network' = (network \cup {Head(outbox)}))
    /\ (UNCHANGED reminders)

SettleNetworkMsg ==
    (\E msg \in network : (((network /= {})) /\ (UNCHANGED status) /\ (UNCHANGED version) /\ (UNCHANGED source_approved) /\ (UNCHANGED revoked_once) /\ (UNCHANGED outbox) /\ (network' = (network \ {msg})) /\ (UNCHANGED reminders)))

AllInternalIdle ==
    /\ (Len(outbox) = 0)
    /\ (network = {})

QuiescentIdle ==
    /\ (AllInternalIdle)
    /\ (reminders = {})
    /\ (UNCHANGED vars)

Next ==
    \/ Propose_RPC
    \/ ApproveSource_RPC
    \/ ApproveTarget_RPC
    \/ Modify_RPC
    \/ Revoke_RPC
    \/ ArchiveRevoke_RPC
    \/ RestoreEntity_RPC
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
    /\ (status \in {"ACTIVE", "NONE", "PENDING_SOURCE", "PENDING_TARGET", "REJECTED", "REVOKED"})
    /\ (version \in 0..2)
    /\ (source_approved \in BOOLEAN)
    /\ (revoked_once \in BOOLEAN)
    /\ (outbox = <<>>)
    /\ (network = {})
    /\ (reminders \subseteq ReminderNames)

InvActiveRequiresPositiveVersion ==
    (((status = "ACTIVE")) => ((version >= 1)))

InvActiveRequiresSourceApproval ==
    (((status = "ACTIVE")) => (source_approved))

NoPeerLinkResurrection ==
    ((revoked_once) => ((status /= "ACTIVE")))

====
