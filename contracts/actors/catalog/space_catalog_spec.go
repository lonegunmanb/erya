package catalog

import (
	"github.com/lonegunmanb/erya/internal/actorspec"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

//tla:bound name=Spaces set={"/general","/sales"}
//tla:bound name=MaxEpoch int=3
//tla:bound name=MaxOutbox int=4

type CatalogCmdKind string

const (
	CmdCreateSpace     CatalogCmdKind = "CREATE_SPACE"
	CmdSetAgentMode    CatalogCmdKind = "SET_AGENT_MODE"
	CmdSetVaultFence   CatalogCmdKind = "SET_VAULT_FENCE"
	CmdGrantPermission CatalogCmdKind = "GRANT_PERMISSION"
	CmdSetAgentCeiling CatalogCmdKind = "SET_AGENT_CEILING"

	CmdSetVisibility        CatalogCmdKind = "SET_VISIBILITY"
	CmdSetImports           CatalogCmdKind = "SET_IMPORTS"
	CmdProposePeerLink      CatalogCmdKind = "PROPOSE_PEER_LINK"
	CmdModifyPeerLink       CatalogCmdKind = "MODIFY_PEER_LINK"
	CmdReviewPeerLink       CatalogCmdKind = "REVIEW_PEER_LINK"
	CmdRevokePeerLink       CatalogCmdKind = "REVOKE_PEER_LINK"
	CmdMoveEntity           CatalogCmdKind = "MOVE_ENTITY"
	CmdUpdateEntitySettings CatalogCmdKind = "UPDATE_ENTITY_SETTINGS"
	CmdArchiveSpace         CatalogCmdKind = "ARCHIVE_SPACE"
	CmdArchiveEntities      CatalogCmdKind = "ARCHIVE_ENTITIES"
	CmdRestoreArchived      CatalogCmdKind = "RESTORE_ARCHIVED"
)

type CmdOutcome string

const (
	CmdCommitted CmdOutcome = "COMMITTED"
	CmdRejected  CmdOutcome = "REJECTED"
)

type FootprintOutcome string

const (
	FootprintUpdated FootprintOutcome = "UPDATED"
)

type CatalogCommandReq struct {
	Kind         CatalogCmdKind           `json:"kind"`
	Actor        protocol.CallerPrincipal `json:"actor"`
	SpacePath    string                   `json:"space_path"` //tla:set_of=Spaces
	ExplicitMode *domain.AgentMode        `json:"explicit_mode,omitempty"`
	VaultFence   bool                     `json:"vault_fence,omitempty"`
	SubjectID    string                   `json:"subject_id,omitempty"`
	PermMask     domain.PermissionMask    `json:"perm_mask,omitempty"`
	Ceiling      *domain.AgentCeiling     `json:"ceiling,omitempty"`

	PackageVisibility       domain.Visibility               `json:"package_visibility,omitempty"`
	DefaultObjectVisibility domain.Visibility               `json:"default_object_visibility,omitempty"`
	Imports                 []domain.PackageImport          `json:"imports"`
	ProposePeerLinkReq      *domain.ProposePeerLinkReq      `json:"propose_peer_link_req,omitempty"`
	ModifyPeerLinkReq       *domain.ModifyPeerLinkReq       `json:"modify_peer_link_req,omitempty"`
	ReviewPeerLinkReq       *domain.ReviewPeerLinkReq       `json:"review_peer_link_req,omitempty"`
	RevokePeerLinkReq       *domain.RevokePeerLinkReq       `json:"revoke_peer_link_req,omitempty"`
	MoveEntityReq           *domain.MoveEntityReq           `json:"move_entity_req,omitempty"`
	EntitySettingsReq       *domain.UpdateEntitySettingsReq `json:"entity_settings_req,omitempty"`
	ArchiveSpaceReq         *domain.ArchiveSpaceReq         `json:"archive_space_req,omitempty"`
	ArchiveEntitiesReq      *domain.ArchiveEntitiesReq      `json:"archive_entities_req,omitempty"`
	RestoreArchivedReq      *domain.RestoreArchivedReq      `json:"restore_archived_req,omitempty"`
}

type CatalogCommandResp struct {
	Accepted  bool                          `json:"accepted"`
	ErrorCode string                        `json:"error_code,omitempty"`
	Epoch     uint64                        `json:"epoch"`
	Event     *domain.CognitiveEvent        `json:"event,omitempty"`
	Result    *domain.ArchiveMutationResult `json:"result,omitempty"`
}

type SyncFootprintReq struct {
	SpacePath  string            `json:"space_path"` //tla:set_of=Spaces
	SpaceState domain.SpaceState `json:"space_state"`
}

type SyncFootprintResp struct {
	Accepted bool `json:"accepted"`
}

type GetCatalogReq struct {
	Caller              *protocol.CallerPrincipal `json:"caller,omitempty"`
	GenerationOnly      bool                      `json:"generation_only,omitempty"`
	Scoped              bool                      `json:"scoped,omitempty"`
	EntityIDs           []string                  `json:"entity_ids,omitempty"`
	EvidenceOriginSpace string                    `json:"evidence_origin_space,omitempty"`
	EvidenceClaimID     string                    `json:"evidence_claim_id,omitempty"`
}

type GetCatalogResp struct {
	Catalog           domain.CatalogState `json:"catalog"`
	Generation        uint64              `json:"generation,omitempty"`
	AllowedPrefixes   []string            `json:"allowed_prefixes,omitempty"`
	DeniedVaultFences []string            `json:"denied_vault_fences,omitempty"`
	ScopedEntityIDs   []string            `json:"scoped_entity_ids,omitempty"`
}

type CatalogCtrl struct {
	Epoch uint64 //erya:default=1 //tla:bound=MaxEpoch
}

type CatalogDomainLogic interface {
	actorspec.Domain
	DecideCatalogCommand(req CatalogCommandReq) CmdOutcome
	DecideSyncFootprint(req SyncFootprintReq) FootprintOutcome
	QueryCatalogSnapshot(req GetCatalogReq) GetCatalogResp
}

//erya:actor_spec name=SpaceCatalog actor_type=SpaceCatalogActor ctrl=CatalogCtrl domain_state=CatalogDomain boundary=SPACE_TO_JOURNAL ack_reminder=catalog-outbox-ack
type SpaceCatalogSpec struct {
	actorspec.Ctx
	ctrl CatalogCtrl
	dom  CatalogDomainLogic
}

//erya:rpc trigger=rpc
func (s *SpaceCatalogSpec) ApplyCatalogCommand(req CatalogCommandReq) CatalogCommandResp {
	switch actorspec.Eval(s.dom.DecideCatalogCommand(req)) {
	case CmdCommitted:
		s.ctrl.Epoch = s.ctrl.Epoch + 1
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "space_path", req.SpacePath)
		return actorspec.DomainResp[CatalogCommandResp]()
	case CmdRejected:
		return actorspec.DomainResp[CatalogCommandResp]()
	}
	return actorspec.DomainResp[CatalogCommandResp]()
}

//erya:rpc trigger=rpc
func (s *SpaceCatalogSpec) SyncFootprint(req SyncFootprintReq) SyncFootprintResp {
	//nolint:gocritic // specgen requires an exhaustive outcome switch over the domain enum.
	switch actorspec.Eval(s.dom.DecideSyncFootprint(req)) {
	case FootprintUpdated:
		return actorspec.DomainResp[SyncFootprintResp]()
	}
	return actorspec.DomainResp[SyncFootprintResp]()
}

//erya:rpc query=true
func (s *SpaceCatalogSpec) GetCatalogSnapshot(req GetCatalogReq) GetCatalogResp {
	return s.dom.QueryCatalogSnapshot(req)
}

//tla:invariant name=EpochPositive
func (s *SpaceCatalogSpec) InvEpochPositive() bool {
	return s.ctrl.Epoch >= 1
}
