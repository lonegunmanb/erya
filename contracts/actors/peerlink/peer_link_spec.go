package peerlink

import (
	"github.com/lonegunmanb/erya/internal/actorspec"
)

//tla:bound name=MaxLinkVer int=2

type PeerCtrlStatus string

const (
	PeerNone          PeerCtrlStatus = "NONE"
	PeerPendingSource PeerCtrlStatus = "PENDING_SOURCE"
	PeerPendingTarget PeerCtrlStatus = "PENDING_TARGET"
	PeerActive        PeerCtrlStatus = "ACTIVE"
	PeerRejected      PeerCtrlStatus = "REJECTED"
	PeerRevoked       PeerCtrlStatus = "REVOKED"
)

type ProposeOutcome string

const (
	ProposePendingSource ProposeOutcome = "PENDING_SOURCE"
	ProposePendingTarget ProposeOutcome = "PENDING_TARGET"
	ProposeActive        ProposeOutcome = "ACTIVE"
	ProposeRejected      ProposeOutcome = "REJECTED"
)

type ApproveSourceOutcome string

const (
	ApproveSourcePendingTarget ApproveSourceOutcome = "PENDING_TARGET"
	ApproveSourceActive        ApproveSourceOutcome = "ACTIVE"
	ApproveSourceRejected      ApproveSourceOutcome = "REJECTED"
)

type ApproveTargetOutcome string

const (
	ApproveTargetActive   ApproveTargetOutcome = "ACTIVE"
	ApproveTargetRejected ApproveTargetOutcome = "REJECTED"
)

type ModifyOutcome string

const (
	ModifyPendingSource ModifyOutcome = "PENDING_SOURCE"
	ModifyPendingTarget ModifyOutcome = "PENDING_TARGET"
	ModifyActive        ModifyOutcome = "ACTIVE"
	ModifyRejected      ModifyOutcome = "REJECTED"
)

type RevokeOutcome string

const (
	RevokeDone     RevokeOutcome = "REVOKED"
	RevokeRejected RevokeOutcome = "REJECTED"
)

type ArchiveRevokeOutcome string

const (
	ArchiveRevokeDone     ArchiveRevokeOutcome = "REVOKED"
	ArchiveRevokeRejected ArchiveRevokeOutcome = "REJECTED"
)

type RestoreEntityOutcome string

const (
	RestoreEntityPreserved RestoreEntityOutcome = "PRESERVED"
	RestoreEntityBlocked   RestoreEntityOutcome = "BLOCKED"
)

type ProposeReq struct {
	SourceAuthorized bool `json:"source_authorized,omitempty"`
	TargetAutoAccept bool `json:"target_auto_accept,omitempty"`
}

type ProposeResp struct {
	Accepted bool `json:"accepted"`
}

type ApproveSourceReq struct {
	ExpectedVersion  uint64 `json:"expected_version"` //tla:set_of=MaxLinkVer
	SourceAuthorized bool   `json:"source_authorized,omitempty"`
	TargetAutoAccept bool   `json:"target_auto_accept,omitempty"`
}

type ApproveSourceResp struct {
	Accepted bool `json:"accepted"`
}

type ApproveTargetReq struct {
	ExpectedVersion uint64 `json:"expected_version"` //tla:set_of=MaxLinkVer
}

type ApproveTargetResp struct {
	Accepted bool `json:"accepted"`
}

type ModifyReq struct {
	ExpectedVersion  uint64 `json:"expected_version"` //tla:set_of=MaxLinkVer
	SourceAuthorized bool   `json:"source_authorized,omitempty"`
	TargetAutoAccept bool   `json:"target_auto_accept,omitempty"`
}

type ModifyResp struct {
	Accepted bool `json:"accepted"`
}

type RevokeReq struct{}

type RevokeResp struct {
	Accepted bool `json:"accepted"`
}

type ArchiveRevokeReq struct{}

type ArchiveRevokeResp struct {
	Accepted bool `json:"accepted"`
}

type RestoreEntityReq struct{}

type RestoreEntityResp struct {
	Accepted bool `json:"accepted"`
}

type PeerLinkCtrl struct {
	Status         PeerCtrlStatus //erya:default="NONE"
	Version        uint64         //erya:default=0 //tla:bound=MaxLinkVer
	SourceApproved bool           //erya:default=false
	RevokedOnce    bool           //erya:default=false
}

type PeerLinkDomainLogic interface {
	actorspec.Domain
	DecidePropose(req ProposeReq) ProposeOutcome
	DecideApproveSource(req ApproveSourceReq) ApproveSourceOutcome
	DecideApproveTarget(req ApproveTargetReq) ApproveTargetOutcome
	DecideModify(req ModifyReq) ModifyOutcome
	DecideRevoke(req RevokeReq) RevokeOutcome
	DecideArchiveRevoke(req ArchiveRevokeReq) ArchiveRevokeOutcome
	DecideRestoreEntity(req RestoreEntityReq) RestoreEntityOutcome
}

//erya:actor_spec name=PeerLink actor_type=PeerLinkActor ctrl=PeerLinkCtrl domain_state=PeerLinkDomain boundary=SPACE_TO_JOURNAL
type PeerLinkSpec struct {
	actorspec.Ctx
	ctrl PeerLinkCtrl
	dom  PeerLinkDomainLogic
}

//erya:rpc trigger=rpc
func (s *PeerLinkSpec) Propose(req ProposeReq) ProposeResp {
	switch actorspec.Eval(s.dom.DecidePropose(req)) {
	case ProposePendingSource:
		s.BranchRequire(s.ctrl.Status == PeerNone && !req.SourceAuthorized)
		s.ctrl.Status = PeerPendingSource
		s.ctrl.Version = 1
		s.ctrl.SourceApproved = false
	case ProposeActive:
		s.BranchRequire(s.ctrl.Status == PeerNone && req.SourceAuthorized && req.TargetAutoAccept)
		s.ctrl.Status = PeerActive
		s.ctrl.Version = 1
		s.ctrl.SourceApproved = true
	case ProposePendingTarget:
		s.BranchRequire(s.ctrl.Status == PeerNone && req.SourceAuthorized && !req.TargetAutoAccept)
		s.ctrl.Status = PeerPendingTarget
		s.ctrl.Version = 1
		s.ctrl.SourceApproved = true
	case ProposeRejected:
		s.BranchRequire(s.ctrl.Status != PeerNone)
	}
	return actorspec.DomainResp[ProposeResp]()
}

//erya:rpc trigger=rpc
func (s *PeerLinkSpec) ApproveSource(req ApproveSourceReq) ApproveSourceResp {
	switch actorspec.Eval(s.dom.DecideApproveSource(req)) {
	case ApproveSourcePendingTarget:
		s.BranchRequire(s.ctrl.Status == PeerPendingSource && req.ExpectedVersion == s.ctrl.Version &&
			req.SourceAuthorized && !req.TargetAutoAccept)
		s.ctrl.Status = PeerPendingTarget
		s.ctrl.SourceApproved = true
	case ApproveSourceActive:
		s.BranchRequire(s.ctrl.Status == PeerPendingSource && req.ExpectedVersion == s.ctrl.Version &&
			req.SourceAuthorized && req.TargetAutoAccept)
		s.ctrl.Status = PeerActive
		s.ctrl.SourceApproved = true
	case ApproveSourceRejected:
		s.BranchRequire(s.ctrl.Status != PeerPendingSource || req.ExpectedVersion != s.ctrl.Version ||
			!req.SourceAuthorized)
	}
	return actorspec.DomainResp[ApproveSourceResp]()
}

//erya:rpc trigger=rpc
func (s *PeerLinkSpec) ApproveTarget(req ApproveTargetReq) ApproveTargetResp {
	switch actorspec.Eval(s.dom.DecideApproveTarget(req)) {
	case ApproveTargetActive:
		s.BranchRequire(s.ctrl.Status == PeerPendingTarget && req.ExpectedVersion == s.ctrl.Version && s.ctrl.Version > 0)
		s.ctrl.Status = PeerActive
	case ApproveTargetRejected:
		s.BranchRequire(s.ctrl.Status != PeerPendingTarget || req.ExpectedVersion != s.ctrl.Version || s.ctrl.Version == 0)
	}
	return actorspec.DomainResp[ApproveTargetResp]()
}

//erya:rpc trigger=rpc
func (s *PeerLinkSpec) Modify(req ModifyReq) ModifyResp {
	switch actorspec.Eval(s.dom.DecideModify(req)) {
	case ModifyPendingSource:
		s.BranchRequire(s.ctrl.Status == PeerActive && s.ctrl.Version < 2 &&
			req.ExpectedVersion == s.ctrl.Version && !req.SourceAuthorized)
		s.ctrl.Version = s.ctrl.Version + 1
		s.ctrl.Status = PeerPendingSource
		s.ctrl.SourceApproved = false
	case ModifyPendingTarget:
		s.BranchRequire(s.ctrl.Status == PeerActive && s.ctrl.Version < 2 &&
			req.ExpectedVersion == s.ctrl.Version && req.SourceAuthorized && !req.TargetAutoAccept)
		s.ctrl.Version = s.ctrl.Version + 1
		s.ctrl.Status = PeerPendingTarget
		s.ctrl.SourceApproved = true
	case ModifyActive:
		s.BranchRequire(s.ctrl.Status == PeerActive && s.ctrl.Version < 2 &&
			req.ExpectedVersion == s.ctrl.Version && req.SourceAuthorized && req.TargetAutoAccept)
		s.ctrl.Version = s.ctrl.Version + 1
		s.ctrl.SourceApproved = true
	case ModifyRejected:
		s.BranchRequire(s.ctrl.Status != PeerActive || s.ctrl.Version >= 2 ||
			req.ExpectedVersion != s.ctrl.Version)
	}
	return actorspec.DomainResp[ModifyResp]()
}

//erya:rpc trigger=rpc
func (s *PeerLinkSpec) Revoke(req RevokeReq) RevokeResp {
	switch actorspec.Eval(s.dom.DecideRevoke(req)) {
	case RevokeDone:
		s.BranchRequire(s.ctrl.Status != PeerNone && s.ctrl.Status != PeerRevoked)
		s.ctrl.Status = PeerRevoked
		s.ctrl.RevokedOnce = true
	case RevokeRejected:
		s.BranchRequire(s.ctrl.Status == PeerNone || s.ctrl.Status == PeerRevoked)
	}
	return actorspec.DomainResp[RevokeResp]()
}

//erya:rpc trigger=rpc
func (s *PeerLinkSpec) ArchiveRevoke(req ArchiveRevokeReq) ArchiveRevokeResp {
	switch actorspec.Eval(s.dom.DecideArchiveRevoke(req)) {
	case ArchiveRevokeDone:
		s.BranchRequire(s.ctrl.Status != PeerNone && s.ctrl.Status != PeerRevoked)
		s.ctrl.Status = PeerRevoked
		s.ctrl.RevokedOnce = true
	case ArchiveRevokeRejected:
		s.BranchRequire(s.ctrl.Status == PeerNone || s.ctrl.Status == PeerRevoked)
	}
	return actorspec.DomainResp[ArchiveRevokeResp]()
}

//erya:rpc trigger=rpc
func (s *PeerLinkSpec) RestoreEntity(req RestoreEntityReq) RestoreEntityResp {
	switch actorspec.Eval(s.dom.DecideRestoreEntity(req)) {
	case RestoreEntityBlocked:
		s.BranchRequire(s.ctrl.Status == PeerRevoked)
		s.ctrl.Status = PeerRevoked
		s.ctrl.RevokedOnce = true
	case RestoreEntityPreserved:
		s.BranchRequire(s.ctrl.Status != PeerRevoked)
	}
	return actorspec.DomainResp[RestoreEntityResp]()
}

//tla:invariant name=InvActiveRequiresPositiveVersion
func (s *PeerLinkSpec) InvActiveRequiresPositiveVersion() bool {
	return actorspec.Implies(s.ctrl.Status == PeerActive, s.ctrl.Version >= 1)
}

//tla:invariant name=InvActiveRequiresSourceApproval
func (s *PeerLinkSpec) InvActiveRequiresSourceApproval() bool {
	return actorspec.Implies(s.ctrl.Status == PeerActive, s.ctrl.SourceApproved)
}

//tla:invariant name=NoPeerLinkResurrection
func (s *PeerLinkSpec) NoPeerLinkResurrection() bool {
	return actorspec.Implies(s.ctrl.RevokedOnce, s.ctrl.Status != PeerActive)
}
