package catalog

import (
	"time"

	"github.com/lonegunmanb/erya/internal/actorspec"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

//tla:bound name=Spaces set={"/general","/sales"}
//tla:bound name=Ops set={"op1","op2"}
//tla:bound name=MaxEpoch int=3
//tla:bound name=MaxOutbox int=4

type CoordPhase string

const (
	CoordIdle         CoordPhase = "IDLE"
	CoordCoordinating CoordPhase = "COORDINATING"
)

type CatalogCmdKind string

const (
	CmdCreateSpace     CatalogCmdKind = "CREATE_SPACE"
	CmdSetAgentMode    CatalogCmdKind = "SET_AGENT_MODE"
	CmdSetVaultFence   CatalogCmdKind = "SET_VAULT_FENCE"
	CmdGrantPermission CatalogCmdKind = "GRANT_PERMISSION"
	CmdSetAgentCeiling CatalogCmdKind = "SET_AGENT_CEILING"
	CmdRegisterSymlink CatalogCmdKind = "REGISTER_SYMLINK"
	CmdUnlinkSymlink   CatalogCmdKind = "UNLINK_SYMLINK"

	CmdSetVisibility        CatalogCmdKind = "SET_VISIBILITY"
	CmdSetImports           CatalogCmdKind = "SET_IMPORTS"
	CmdProposePeerLink      CatalogCmdKind = "PROPOSE_PEER_LINK"
	CmdModifyPeerLink       CatalogCmdKind = "MODIFY_PEER_LINK"
	CmdReviewPeerLink       CatalogCmdKind = "REVIEW_PEER_LINK"
	CmdRevokePeerLink       CatalogCmdKind = "REVOKE_PEER_LINK"
	CmdMoveEntity           CatalogCmdKind = "MOVE_ENTITY"
	CmdUpdateEntitySettings CatalogCmdKind = "UPDATE_ENTITY_SETTINGS"
)

type CmdOutcome string

const (
	CmdCommitted       CmdOutcome = "COMMITTED"
	CmdCommittedUnlink CmdOutcome = "COMMITTED_UNLINK"
	CmdRejected        CmdOutcome = "REJECTED"
)

type FootprintOutcome string

const (
	FootprintUpdated FootprintOutcome = "UPDATED"
)

type CoordBeginOutcome string

const (
	CoordStarted CoordBeginOutcome = "STARTED"
	CoordBusy    CoordBeginOutcome = "BUSY"
)

type CoordFinishOutcome string

const (
	CoordCommitted CoordFinishOutcome = "COMMITTED"
	CoordAborted   CoordFinishOutcome = "ABORTED"
)

type CatalogCommandReq struct {
	Kind         CatalogCmdKind           `json:"kind"`
	Actor        protocol.CallerPrincipal `json:"actor"`
	SpacePath    string                   `json:"space_path"`               //tla:set_of=Spaces
	ViaSpacePath string                   `json:"via_space_path,omitempty"` //tla:set_of=Spaces
	ExplicitMode *domain.AgentMode        `json:"explicit_mode,omitempty"`
	VaultFence   bool                     `json:"vault_fence,omitempty"`
	SubjectID    string                   `json:"subject_id,omitempty"`
	PermMask     domain.PermissionMask    `json:"perm_mask,omitempty"`
	Ceiling      *domain.AgentCeiling     `json:"ceiling,omitempty"`
	Symlink      *domain.SymlinkDef       `json:"symlink,omitempty"`
	LinkID       string                   `json:"link_id,omitempty"`

	PackageVisibility       domain.Visibility               `json:"package_visibility,omitempty"`
	DefaultObjectVisibility domain.Visibility               `json:"default_object_visibility,omitempty"`
	Imports                 []domain.PackageImport          `json:"imports"`
	ProposePeerLinkReq      *domain.ProposePeerLinkReq      `json:"propose_peer_link_req,omitempty"`
	ModifyPeerLinkReq       *domain.ModifyPeerLinkReq       `json:"modify_peer_link_req,omitempty"`
	ReviewPeerLinkReq       *domain.ReviewPeerLinkReq       `json:"review_peer_link_req,omitempty"`
	RevokePeerLinkReq       *domain.RevokePeerLinkReq       `json:"revoke_peer_link_req,omitempty"`
	MoveEntityReq           *domain.MoveEntityReq           `json:"move_entity_req,omitempty"`
	EntitySettingsReq       *domain.UpdateEntitySettingsReq `json:"entity_settings_req,omitempty"`
}

type CatalogCommandResp struct {
	Accepted  bool                   `json:"accepted"`
	ErrorCode string                 `json:"error_code,omitempty"`
	Epoch     uint64                 `json:"epoch"`
	Event     *domain.CognitiveEvent `json:"event,omitempty"`
}

type SyncFootprintReq struct {
	SpacePath  string            `json:"space_path"` //tla:set_of=Spaces
	SpaceState domain.SpaceState `json:"space_state"`
}

type SyncFootprintResp struct {
	Accepted bool `json:"accepted"`
}

type BeginCoordReq struct {
	OpID      string                   `json:"op_id"` //tla:set_of=Ops
	Actor     protocol.CallerPrincipal `json:"actor"`
	SpacePath string                   `json:"space_path"` //tla:set_of=Spaces
}

type BeginCoordResp struct {
	Started bool   `json:"started"`
	OpID    string `json:"op_id,omitempty"`
	Epoch   uint64 `json:"epoch"`
}

type FinishCoordReq struct {
	OpID        string `json:"op_id"` //tla:set_of=Ops
	Abort       bool   `json:"abort,omitempty"`
	OldHostPath string `json:"old_host_path,omitempty"`
	NewHostPath string `json:"new_host_path,omitempty"`
	OldEntityID string `json:"old_entity_id,omitempty"`
	NewAnchorID string `json:"new_anchor_id,omitempty"`
}

type FinishCoordResp struct {
	Finished bool   `json:"finished"`
	Aborted  bool   `json:"aborted,omitempty"`
	Epoch    uint64 `json:"epoch"`
}

type GetCatalogReq struct {
	Caller         *protocol.CallerPrincipal `json:"caller,omitempty"`
	CheckViaSpace  string                    `json:"check_via_space,omitempty"`
	CheckLinkID    string                    `json:"check_link_id,omitempty"`
	CheckLinkEpoch uint64                    `json:"check_link_epoch,omitempty"`
}

type GetCatalogResp struct {
	Catalog            domain.CatalogState `json:"catalog"`
	AllowedPrefixes    []string            `json:"allowed_prefixes,omitempty"`
	DeniedVaultFences  []string            `json:"denied_vault_fences,omitempty"`
	WriteThroughTarget *domain.SymlinkDef  `json:"write_through_target,omitempty"`
}

type CatalogCtrl struct {
	Phase      CoordPhase //erya:default="IDLE"
	InFlightOp string     //erya:default="none"
	Epoch      uint64     //erya:default=1 //tla:bound=MaxEpoch
}

type CatalogDomainLogic interface {
	actorspec.Domain
	DecideCatalogCommand(req CatalogCommandReq) CmdOutcome
	DecideSyncFootprint(req SyncFootprintReq) FootprintOutcome
	DecideBeginCoordination(req BeginCoordReq) CoordBeginOutcome
	DecideFinishCoordination(req FinishCoordReq) CoordFinishOutcome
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
	case CmdCommittedUnlink:
		s.ctrl.Epoch = s.ctrl.Epoch + 1
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "space_path", req.SpacePath)
		s.Emit("CATALOG_TO_SPACE", "SpaceActor", req.ViaSpacePath, "ReceiveProjection", "space_path", req.ViaSpacePath)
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

//erya:rpc trigger=rpc
func (s *SpaceCatalogSpec) BeginCoordination(req BeginCoordReq) BeginCoordResp {
	switch actorspec.Eval(s.dom.DecideBeginCoordination(req)) {
	case CoordStarted:
		s.BranchRequire(s.ctrl.Phase == CoordIdle && s.ctrl.InFlightOp == "none" && req.OpID != "none")
		s.ctrl.Phase = CoordCoordinating
		s.ctrl.InFlightOp = req.OpID
	case CoordBusy:
		s.BranchRequire(s.ctrl.Phase == CoordCoordinating)
		return actorspec.DomainResp[BeginCoordResp]()
	}
	s.ScheduleReminder("catalog-op-timeout", 30*time.Second)
	return actorspec.DomainResp[BeginCoordResp]()
}

//erya:rpc trigger=rpc reminder=catalog-op-timeout
func (s *SpaceCatalogSpec) FinishCoordination(req FinishCoordReq) FinishCoordResp {
	s.Require(s.ctrl.Phase == CoordCoordinating)
	op := actorspec.PinID(s.ctrl.InFlightOp)
	switch actorspec.Eval(s.dom.DecideFinishCoordination(req)) {
	case CoordCommitted:
		s.BranchRequire(req.OpID != "" && !req.Abort)
		s.ctrl.Phase = CoordIdle
		s.ctrl.InFlightOp = "none"
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "op_id", op)
	case CoordAborted:
		s.BranchRequire(req.OpID == "" || req.Abort)
		s.ctrl.Phase = CoordIdle
		s.ctrl.InFlightOp = "none"
	}
	s.CancelReminder("catalog-op-timeout")
	return actorspec.DomainResp[FinishCoordResp]()
}

//erya:rpc query=true
func (s *SpaceCatalogSpec) GetCatalogSnapshot(req GetCatalogReq) GetCatalogResp {
	return s.dom.QueryCatalogSnapshot(req)
}

//tla:invariant name=NoIdleWithInFlightOp
func (s *SpaceCatalogSpec) InvNoIdleWithInFlightOp() bool {
	return actorspec.Implies(s.ctrl.Phase == CoordIdle, s.ctrl.InFlightOp == "none")
}

//tla:liveness name=CoordinatingEventuallyResolves
func (s *SpaceCatalogSpec) LiveCoordinatingEventuallyResolves() bool {
	return actorspec.Implies(s.ctrl.Phase == CoordCoordinating, s.ctrl.Phase == CoordIdle)
}
