package domain_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type pmFixture struct {
	cat         domain.CatalogState
	admin       protocol.CallerPrincipal
	srcOwner    protocol.CallerPrincipal
	writer      protocol.CallerPrincipal
	targetOwner protocol.CallerPrincipal
	visitor     protocol.CallerPrincipal
}

func newPMFixture(t *testing.T) pmFixture {
	t.Helper()
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{"/src", "/tgt", "/sales", "/sales/vip", "/hr"} {
		cat = mustCreateSpace(t, cat, admin, path, newModePtr(domain.AgentModeAutopilot), false)
	}
	cat = mustCreateSpace(t, cat, admin, "/hr/secret-vault", newModePtr(domain.AgentModeReadOnly), true)
	srcOwner := userPrincipal("user:src-owner")
	writer := userPrincipal("user:src-writer")
	targetOwner := userPrincipal("user:tgt-owner")
	visitor := userPrincipal("user:visitor")
	cat = mustGrant(t, cat, admin, "/src", srcOwner.IdentityID, domain.PermAll)
	cat = mustGrant(t, cat, admin, "/src", writer.IdentityID, domain.PermRead|domain.PermWrite)
	cat = mustGrant(t, cat, admin, "/tgt", targetOwner.IdentityID, domain.PermAll)
	cat = mustGrant(t, cat, admin, "/tgt", srcOwner.IdentityID, domain.PermRead)
	cat = mustGrant(t, cat, admin, "/tgt", writer.IdentityID, domain.PermRead)
	cat = mustGrant(t, cat, admin, "/hr/secret-vault", admin.IdentityID, domain.PermAll)
	cat = pmPutEntities(cat,
		domain.EntityMeta{EntityID: "entity:src", OwnerSpacePath: "/src", Visibility: domain.VisibilityInternal},
		domain.EntityMeta{EntityID: "entity:tgt", OwnerSpacePath: "/tgt", Visibility: domain.VisibilityPublic},
	)
	return pmFixture{
		cat: cat, admin: admin, srcOwner: srcOwner,
		writer: writer, targetOwner: targetOwner, visitor: visitor,
	}
}

func pmPutEntities(cat domain.CatalogState, metas ...domain.EntityMeta) domain.CatalogState {
	next := cat.Clone()
	if next.EntityRegistry == nil {
		next.EntityRegistry = make(map[string]domain.EntityMeta)
	}
	for _, meta := range metas {
		next.EntityRegistry[meta.EntityID] = meta
	}
	return next
}

func pmProposeReq(linkID, sourceEntity, targetEntity, predicate string) domain.ProposePeerLinkReq {
	return domain.ProposePeerLinkReq{
		LinkID: linkID, SourceSpacePath: "/src", SourceEntityID: sourceEntity,
		TargetSpacePath: "/tgt", TargetEntityID: targetEntity, Predicate: predicate,
		EvidenceOriginSpace: "/src", EvidenceClaimID: "claim-" + linkID,
	}
}

func pmReview(
	t *testing.T,
	cat domain.CatalogState,
	actor protocol.CallerPrincipal,
	linkID string,
	side domain.PeerReviewSide,
	version uint64,
	approve bool,
	comment string,
) (domain.CatalogState, domain.PeerLink) {
	t.Helper()
	next, link, err := domain.ReviewPeerLink(cat, actor, domain.ReviewPeerLinkReq{
		LinkID: linkID, Side: side, ExpectedVersion: version, Approve: approve, Comment: comment,
	})
	if err != nil {
		t.Fatalf("ReviewPeerLink(%s, %s, v%d) error: %v", linkID, side, version, err)
	}
	return next, link
}

func pmSetAutoAccept(cat domain.CatalogState, entityID string, auto bool) domain.CatalogState {
	next := cat.Clone()
	meta := next.EntityRegistry[entityID]
	meta.AutoAcceptLinks = auto
	next.EntityRegistry[entityID] = meta
	return next
}

func pmBoolPtr(v bool) *bool { return &v }

func pmVisPtr(v domain.Visibility) *domain.Visibility { return &v }

type pmOpsSetupResult struct {
	cat    domain.CatalogState
	admin  protocol.CallerPrincipal
	owner  protocol.CallerPrincipal
	writer protocol.CallerPrincipal
	reader protocol.CallerPrincipal
}

func pmOpsSetup(t *testing.T) pmOpsSetupResult {
	t.Helper()
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, admin.IdentityID)
	cat = mustCreateSpace(t, cat, admin, "/ops", newModePtr(domain.AgentModeReviewRequired), false)
	owner := userPrincipal("user:ops-owner")
	writer := userPrincipal("user:ops-writer")
	reader := userPrincipal("user:ops-reader")
	cat = mustGrant(t, cat, admin, "/ops", owner.IdentityID, domain.PermAll)
	cat = mustGrant(t, cat, admin, "/ops", writer.IdentityID, domain.PermRead|domain.PermWrite)
	cat = mustGrant(t, cat, admin, "/ops", reader.IdentityID, domain.PermRead)
	return pmOpsSetupResult{cat: cat, admin: admin, owner: owner, writer: writer, reader: reader}
}

func TestPeerLink_NonOwnerProposal_RequiresSourceThenTargetReview(t *testing.T) {
	t.Parallel()
	fx := newPMFixture(t)
	proposed, link, err := domain.ProposePeerLink(
		fx.cat, fx.writer, pmProposeReq("link-nonowner", "entity:src", "entity:tgt", "invested_by"),
	)
	if err != nil {
		t.Fatalf("ProposePeerLink error: %v", err)
	}
	if link.Status != domain.PeerLinkPendingSource || link.Version != 1 {
		t.Fatalf("unexpected proposed link: %+v", link)
	}
	if link.ProposedByPrincipal.IdentityID != fx.writer.IdentityID || link.LastModifiedBy != fx.writer.IdentityID {
		t.Fatalf("proposer provenance missing: %+v", link)
	}
	if link.AutoAccepted || link.SourceApprovedBy != "" || link.TargetReviewedBy != "" {
		t.Fatalf("non-owner proposal must not pre-approve: %+v", link)
	}
	if len(fx.cat.PeerLinks) != 0 {
		t.Fatalf("ProposePeerLink mutated input catalog: %+v", fx.cat.PeerLinks)
	}
	sourceState, sourceApproved := pmReview(
		t, proposed, fx.srcOwner, link.LinkID, domain.PeerReviewSource, 1, true, "源端 Owner 批准",
	)
	if sourceApproved.Status != domain.PeerLinkPendingTarget || sourceApproved.SourceApprovedBy != fx.srcOwner.IdentityID {
		t.Fatalf("unexpected source approval: %+v", sourceApproved)
	}
	if sourceApproved.TargetReviewedBy != "" || sourceApproved.ReviewComment != "源端 Owner 批准" {
		t.Fatalf("unexpected source review annotation: %+v", sourceApproved)
	}
	_, active := pmReview(
		t, sourceState, fx.targetOwner, link.LinkID, domain.PeerReviewTarget, 1, true, "目标端 Owner 批准",
	)
	if active.Status != domain.PeerLinkActive || active.TargetReviewedBy != fx.targetOwner.IdentityID {
		t.Fatalf("unexpected active link: %+v", active)
	}
	if active.Version != 1 || active.ReviewComment != "目标端 Owner 批准" {
		t.Fatalf("target approval mutated version/comment: %+v", active)
	}
}

func TestPeerLink_SourceOwnerModify_RequiresFreshTargetApproval(t *testing.T) {
	t.Parallel()
	fx := newPMFixture(t)
	pendingTarget, link, err := domain.ProposePeerLink(
		fx.cat, fx.srcOwner, pmProposeReq("link-modify", "entity:src", "entity:tgt", "invested_by"),
	)
	if err != nil {
		t.Fatalf("ProposePeerLink error: %v", err)
	}
	if link.Status != domain.PeerLinkPendingTarget || link.SourceApprovedBy != fx.srcOwner.IdentityID {
		t.Fatalf("source owner proposal status = %+v", link)
	}
	activeState, active := pmReview(
		t, pendingTarget, fx.targetOwner, link.LinkID, domain.PeerReviewTarget, 1, true, "初始批准",
	)
	if active.Status != domain.PeerLinkActive {
		t.Fatalf("status = %s, want ACTIVE", active.Status)
	}
	modifiedState, modified, err := domain.ModifyPeerLink(activeState, fx.srcOwner, domain.ModifyPeerLinkReq{
		LinkID: link.LinkID, Predicate: "controlled_by",
		EvidenceOriginSpace: "/src", EvidenceClaimID: "claim-modify-v2",
	})
	if err != nil {
		t.Fatalf("ModifyPeerLink error: %v", err)
	}
	if modified.Version != 2 || modified.Status != domain.PeerLinkPendingTarget {
		t.Fatalf("modified link = %+v, want v2 PENDING_TARGET", modified)
	}
	if modified.LastModifiedBy != fx.srcOwner.IdentityID || modified.SourceApprovedBy != fx.srcOwner.IdentityID {
		t.Fatalf("modify provenance = %+v", modified)
	}
	if modified.TargetReviewedBy != "" || modified.AutoAccepted {
		t.Fatalf("modify must clear target approval: %+v", modified)
	}
	reapprovedState, reapproved := pmReview(
		t, modifiedState, fx.targetOwner, link.LinkID, domain.PeerReviewTarget, 2, true, "新语义批准",
	)
	if reapproved.Status != domain.PeerLinkActive || reapproved.Version != 2 || reapproved.Predicate != "controlled_by" {
		t.Fatalf("reapproved link = %+v", reapproved)
	}
	revokedState, revoked, err := domain.RevokePeerLink(reapprovedState, fx.srcOwner, domain.RevokePeerLinkReq{
		LinkID: link.LinkID, Reason: "合作结束",
	})
	if err != nil {
		t.Fatalf("RevokePeerLink error: %v", err)
	}
	if revoked.Status != domain.PeerLinkRevoked || revoked.RevokedBySpace != "/src" ||
		revoked.RevokedByActor != fx.srcOwner.IdentityID || revoked.RevokeReason != "合作结束" {
		t.Fatalf("revoked link = %+v", revoked)
	}
	if revokedState.PeerLinks[link.LinkID].Status != domain.PeerLinkRevoked {
		t.Fatalf("revoked link not persisted: %+v", revokedState.PeerLinks)
	}
}

func TestPeerLink_AutoAcceptLinks_SkipsTargetOnly(t *testing.T) {
	t.Parallel()
	fx := newPMFixture(t)
	cat := pmSetAutoAccept(fx.cat, "entity:tgt", true)
	_, ownerLink, err := domain.ProposePeerLink(
		cat, fx.srcOwner, pmProposeReq("link-auto-owner", "entity:src", "entity:tgt", "invested_by"),
	)
	if err != nil {
		t.Fatalf("owner auto-accept propose error: %v", err)
	}
	if ownerLink.Status != domain.PeerLinkActive || !ownerLink.AutoAccepted {
		t.Fatalf("owner proposal with auto_accept_links = %+v, want ACTIVE/AUTO", ownerLink)
	}
	if ownerLink.SourceApprovedBy != fx.srcOwner.IdentityID || ownerLink.TargetReviewedBy != "" {
		t.Fatalf("owner auto-accept provenance = %+v", ownerLink)
	}
	pendingSource, writerLink, err := domain.ProposePeerLink(
		cat, fx.writer, pmProposeReq("link-auto-writer", "entity:src", "entity:tgt", "invested_by"),
	)
	if err != nil {
		t.Fatalf("writer auto-accept propose error: %v", err)
	}
	if writerLink.Status != domain.PeerLinkPendingSource || writerLink.AutoAccepted {
		t.Fatalf("non-owner proposal must stay PENDING_SOURCE: %+v", writerLink)
	}
	_, approved := pmReview(
		t, pendingSource, fx.srcOwner, writerLink.LinkID, domain.PeerReviewSource, 1, true, "源端批准",
	)
	if approved.Status != domain.PeerLinkActive || !approved.AutoAccepted {
		t.Fatalf("post-source approval auto link = %+v, want ACTIVE/AUTO", approved)
	}
}

func TestMoveEntity_PreservesFactLocatorsAndLinkHistory(t *testing.T) {
	t.Parallel()
	fx := newPMFixture(t)
	cat := pmPutEntities(fx.cat,
		domain.EntityMeta{EntityID: "entity:move", OwnerSpacePath: "/", Visibility: domain.VisibilityInternal},
		domain.EntityMeta{EntityID: "entity:peer", OwnerSpacePath: "/sales", Visibility: domain.VisibilityPublic},
	)
	linkReq := domain.ProposePeerLinkReq{
		LinkID: "link-move", SourceSpacePath: "/", SourceEntityID: "entity:move",
		TargetSpacePath: "/sales", TargetEntityID: "entity:peer", Predicate: "invested_by",
		EvidenceOriginSpace: "/", EvidenceClaimID: "claim-move",
	}
	pendingTarget, _, err := domain.ProposePeerLink(cat, fx.admin, linkReq)
	if err != nil {
		t.Fatalf("ProposePeerLink error: %v", err)
	}
	activeState, active := pmReview(
		t, pendingTarget, fx.admin, linkReq.LinkID, domain.PeerReviewTarget, 1, true, "管理员目标端确认",
	)
	if active.Status != domain.PeerLinkActive {
		t.Fatalf("link status = %s, want ACTIVE", active.Status)
	}
	originState := gov013BaseState(t, "/")
	seedMut := gov013Write("/", "obs-origin", "entity:move", "claim-origin", "origin claim", fx.admin)
	originState, seedRes, err := domain.ApplySpaceMutation(
		cat, nil, originState, fx.admin, "", "seed origin claim", seedMut,
	)
	if err != nil || seedRes.Outcome != domain.OutcomeCommitted {
		t.Fatalf("seed CE-03 origin claim: res=%+v err=%v", seedRes, err)
	}
	if got := gov013FactStatus(t, originState, "flagged", "entity:move"); got != domain.StatusSupported {
		t.Fatalf("seeded origin fact status = %s, want SUPPORTED", got)
	}
	locator := domain.FactLocator{
		OriginSpacePath: "/", ClaimID: "claim-origin", Predicate: "flagged",
		Polarity: domain.PolarityPositive, EntityArgIDs: []string{"entity:move"},
	}
	indexed := domain.UpsertEntityFactLocators(activeState, "entity:move", []domain.FactLocator{locator})
	indexed = domain.UpsertEntityFactLocators(indexed, "entity:move", []domain.FactLocator{locator})
	if len(indexed.EntityFactIndex["entity:move"]) != 1 {
		t.Fatalf("UpsertEntityFactLocators did not dedupe: %+v", indexed.EntityFactIndex["entity:move"])
	}
	moved, res, err := domain.MoveEntity(indexed, fx.admin, domain.MoveEntityReq{
		EntityID: "entity:move", FromSpacePath: "/", ToSpacePath: "/sales/vip",
	})
	if err != nil {
		t.Fatalf("MoveEntity error: %v", err)
	}
	if res.FactLocatorCount != 1 || res.ToSpacePath != "/sales/vip" ||
		!slices.Equal(res.ReanchoredPeerLinkIDs, []string{"link-move"}) {
		t.Fatalf("unexpected move result: %+v", res)
	}
	if moved.EntityRegistry["entity:move"].OwnerSpacePath != "/sales/vip" {
		t.Fatalf("entity owner space not updated: %+v", moved.EntityRegistry["entity:move"])
	}
	kept := moved.EntityFactIndex["entity:move"][0]
	if kept.OriginSpacePath != "/" || kept.ClaimID != "claim-origin" {
		t.Fatalf("fact locator origin lost after move: %+v", kept)
	}
	originClaim, ok := originState.Ledger.Claims[kept.ClaimID]
	if !ok || originClaim.ObsID != "obs-origin" || !domain.IsClaimActive(originState.Ledger, kept.ClaimID, 0) {
		t.Fatalf("preserved locator did not resolve active origin claim: %+v", originClaim)
	}
	if got := gov013FactStatus(t, originState, "flagged", "entity:move"); got != domain.StatusSupported {
		t.Fatalf("origin fact status after move = %s, want SUPPORTED", got)
	}
	if readable, err := domain.CanReadFactLocator(moved, fx.admin, "/sales/vip", kept); err != nil || !readable {
		t.Fatalf("moved locator readability = %v err=%v, want true", readable, err)
	}
	if len(originState.Ledger.Claims) != 1 {
		t.Fatalf("move copied claims into origin ledger: %d", len(originState.Ledger.Claims))
	}
	reanchored := moved.PeerLinks["link-move"]
	if reanchored.Status != domain.PeerLinkActive || reanchored.Version != 1 ||
		reanchored.SourceSpacePath != "/sales/vip" || reanchored.TargetReviewedBy != fx.admin.IdentityID {
		t.Fatalf("peer link history lost after move: %+v", reanchored)
	}
	if indexed.EntityRegistry["entity:move"].OwnerSpacePath != "/" {
		t.Fatal("MoveEntity mutated input catalog")
	}
	// Free upward move with in-place visibility/settings is legal (no DEMOTION_FORBIDDEN).
	back, backRes, err := domain.MoveEntity(moved, fx.admin, domain.MoveEntityReq{
		EntityID: "entity:move", FromSpacePath: "/sales/vip", ToSpacePath: "/",
		NewVisibility: pmVisPtr(domain.VisibilityPrivate), NewAutoAccept: pmBoolPtr(true),
	})
	if err != nil {
		t.Fatalf("upward MoveEntity error: %v", err)
	}
	restored := back.EntityRegistry["entity:move"]
	if restored.OwnerSpacePath != "/" || restored.Visibility != domain.VisibilityPrivate || !restored.AutoAcceptLinks {
		t.Fatalf("settings not applied on move: %+v", restored)
	}
	if backRes.FactLocatorCount != 1 || back.PeerLinks["link-move"].SourceSpacePath != "/" {
		t.Fatalf("upward move lost locator/link: res=%+v link=%+v", backRes, back.PeerLinks["link-move"])
	}
	withdrawMut := domain.WriteMutation{Tombstones: []domain.Tombstone{{
		ID: "tb-withdraw-origin", TargetKind: domain.TargetClaim,
		TargetID: kept.ClaimID, Reason: "withdraw origin claim", Author: fx.admin,
	}}}
	withdrawnState, withdrawRes, err := domain.ApplySpaceMutation(
		moved, nil, originState, fx.admin, "", "withdraw origin claim", withdrawMut,
	)
	if err != nil || withdrawRes.Outcome != domain.OutcomeCommitted {
		t.Fatalf("withdraw origin claim: res=%+v err=%v", withdrawRes, err)
	}
	if domain.IsClaimActive(withdrawnState.Ledger, kept.ClaimID, 0) {
		t.Fatal("withdrawn origin claim remained active")
	}
	if _, exists := withdrawnState.Ledger.Claims[kept.ClaimID]; !exists {
		t.Fatal("withdrawal deleted source claim instead of retaining immutable evidence")
	}
	if len(withdrawnState.Ledger.Observations) != 1 || len(withdrawnState.Ledger.Claims) != 1 ||
		len(withdrawnState.Ledger.Tombstones) != 1 {
		t.Fatalf("unexpected withdrawal ledger: %+v", withdrawnState.Ledger)
	}
	if got := gov013FactStatus(t, withdrawnState, "flagged", "entity:move"); got == domain.StatusSupported {
		t.Fatalf("withdrawn origin claim still supports moved entity fact: %s", got)
	}
}

func TestMoveEntity_FactLocatorHonorsEnclosingVaultFence(t *testing.T) {
	t.Parallel()
	fx := newPMFixture(t)
	cat := mustCreateSpace(t, fx.cat, fx.admin, "/hr/secret-vault/sub", nil, false)
	locator := domain.FactLocator{
		OriginSpacePath: "/hr/secret-vault/sub", ClaimID: "claim-nested", Predicate: "flagged",
		Polarity: domain.PolarityPositive, EntityArgIDs: []string{"entity:src"},
	}
	if readable, err := domain.CanReadFactLocator(cat, fx.writer, "/src", locator); err != nil || readable {
		t.Fatalf("nested vault origin without local grant readable=%v err=%v, want false", readable, err)
	}
	if readable, err := domain.CanReadFactLocator(cat, fx.admin, "/src", locator); err != nil || !readable {
		t.Fatalf("nested vault origin with fence grant readable=%v err=%v, want true", readable, err)
	}
	granted := mustGrant(t, cat, fx.admin, "/hr/secret-vault/sub", fx.writer.IdentityID, domain.PermRead)
	if readable, err := domain.CanReadFactLocator(granted, fx.writer, "/src", locator); err != nil || !readable {
		t.Fatalf("nested vault origin with local grant readable=%v err=%v, want true", readable, err)
	}
}

func TestApplySpaceMutationV2_OwnerDirectVsMandatoryPR(t *testing.T) {
	t.Parallel()
	pmApplyV2Subtests(t)
}

func pmApplyV2Subtests(t *testing.T) {
	t.Run("gate_matrix", func(t *testing.T) {
		t.Parallel()
		ps := pmOpsSetup(t)
		cases := []struct {
			name  string
			actor protocol.CallerPrincipal
			want  domain.WriteGateOutcome
		}{
			{"owner_direct", ps.owner, domain.WriteGateDirect},
			{"non_owner_write_pending", ps.writer, domain.WriteGatePending},
			{"external_reader_pending", ps.reader, domain.WriteGatePending},
			{"stranger_rejected", userPrincipal("user:stranger"), domain.WriteGateReject},
		}
		for _, tc := range cases {
			decision, err := domain.EvaluateV2WriteGate(ps.cat, tc.actor, "/ops")
			if err != nil {
				t.Fatalf("EvaluateV2WriteGate(%s) error: %v", tc.name, err)
			}
			if decision.Outcome != tc.want {
				t.Fatalf("gate %s = %+v, want %s", tc.name, decision, tc.want)
			}
		}
		if _, err := domain.EvaluateV2WriteGate(ps.cat, ps.owner, "/missing"); !errors.Is(err, domain.ErrSpaceNotFound) {
			t.Fatalf("missing space gate error = %v, want ErrSpaceNotFound", err)
		}
	})
	t.Run("owner_direct_commit", func(t *testing.T) {
		t.Parallel()
		ps := pmOpsSetup(t)
		state := gov013BaseState(t, "/ops")
		mut := gov013Write("/ops", "obs-direct", "person:direct", "claim-direct", "Owner direct", ps.owner)
		next, res, err := domain.ApplySpaceMutationV2(ps.cat, nil, state, ps.owner, "", "owner direct", mut, 0)
		if err != nil {
			t.Fatalf("ApplySpaceMutationV2 owner error: %v", err)
		}
		if res.Outcome != domain.OutcomeCommitted || res.Revision == nil || res.Pending != nil {
			t.Fatalf("unexpected owner result: %+v", res)
		}
		if res.NeedsReeval {
			t.Fatalf("unexpected NeedsReeval on small diff: %+v", res)
		}
		if len(next.Ledger.Claims) != 1 || len(next.Revisions) != 1 {
			t.Fatalf("owner mutation not committed: claims=%d revisions=%d", len(next.Ledger.Claims), len(next.Revisions))
		}
	})
	t.Run("non_owner_and_reader_pr_flow", func(t *testing.T) {
		t.Parallel()
		ps := pmOpsSetup(t)
		state := gov013BaseState(t, "/ops")
		writerMut := gov013Write("/ops", "obs-w", "person:w", "claim-w", "Writer PR", ps.writer)
		queued, queuedRes, err := domain.ApplySpaceMutationV2(ps.cat, nil, state, ps.writer, "", "writer PR", writerMut, 0)
		if err != nil {
			t.Fatalf("writer PR error: %v", err)
		}
		if queuedRes.Outcome != domain.OutcomeQueuedForReview || queuedRes.Pending == nil || queuedRes.Revision != nil {
			t.Fatalf("unexpected writer PR result: %+v", queuedRes)
		}
		if len(queued.Ledger.Claims) != 0 || len(queued.Ledger.Observations) != 0 {
			t.Fatalf("queued writer PR leaked into ledger: %+v", queued.Ledger)
		}
		if !slices.Contains(queuedRes.Pending.TargetEntityIDs, "person:w") {
			t.Fatalf("pending TargetEntityIDs = %v, want person:w", queuedRes.Pending.TargetEntityIDs)
		}
		if _, _, err := domain.ReviewPendingRevision(ps.cat, nil, queued, ps.writer, queuedRes.Pending.ID, true, "writer no govern"); !errors.Is(err, domain.ErrPermissionDenied) {
			t.Fatalf("writer review error = %v, want ErrPermissionDenied", err)
		}
		approved, approveRes, err := domain.ReviewPendingRevision(ps.cat, nil, queued, ps.owner, queuedRes.Pending.ID, true, "owner approves PR")
		if err != nil {
			t.Fatalf("owner approve error: %v", err)
		}
		if approveRes.Outcome != domain.OutcomeCommitted || approveRes.Revision == nil || approveRes.Pending == nil {
			t.Fatalf("unexpected approve result: %+v", approveRes)
		}
		if approveRes.Revision.ApprovedBy == nil || approveRes.Revision.ApprovedBy.Reviewer.IdentityID != ps.owner.IdentityID {
			t.Fatalf("approval annotation missing: %+v", approveRes.Revision.ApprovedBy)
		}
		if len(approved.Ledger.Claims) != 1 {
			t.Fatalf("approved PR not committed: claims=%d", len(approved.Ledger.Claims))
		}
		readerMut := gov013Write("/ops", "obs-r", "person:r", "claim-r", "Reader PR", ps.reader)
		readerQueued, readerRes, err := domain.ApplySpaceMutationV2(ps.cat, nil, approved, ps.reader, "", "reader PR", readerMut, 0)
		if err != nil {
			t.Fatalf("reader PR error: %v", err)
		}
		if readerRes.Outcome != domain.OutcomeQueuedForReview || readerRes.Pending == nil {
			t.Fatalf("reader PR must queue, got %+v", readerRes)
		}
		if _, _, err := domain.ReviewPendingRevision(ps.cat, nil, readerQueued, ps.reader, readerRes.Pending.ID, true, "reader no govern"); !errors.Is(err, domain.ErrPermissionDenied) {
			t.Fatalf("reader review error = %v, want ErrPermissionDenied", err)
		}
		rejected, rejectRes, err := domain.ReviewPendingRevision(ps.cat, nil, readerQueued, ps.owner, readerRes.Pending.ID, false, "reader PR rejected")
		if err != nil {
			t.Fatalf("owner reject error: %v", err)
		}
		if rejectRes.Outcome != domain.OutcomeRejected || rejectRes.Pending == nil ||
			rejectRes.Pending.Status != domain.PendingRejected {
			t.Fatalf("unexpected reject result: %+v", rejectRes)
		}
		if len(rejected.Ledger.Claims) != 1 {
			t.Fatalf("rejected PR changed ledger: claims=%d", len(rejected.Ledger.Claims))
		}
	})
	t.Run("delegated_bot_hitl_review", func(t *testing.T) {
		t.Parallel()
		ps := pmOpsSetup(t)
		state := gov013BaseState(t, "/ops")
		agent := agentPrincipal("agent:extractor", ps.owner.IdentityID)
		cat := mustSetCeiling(t, ps.cat, ps.admin, domain.AgentCeiling{
			AgentID: agent.IdentityID, MaxPerm: domain.PermRead | domain.PermWrite, AllowedPrefixes: []string{"/ops"},
		})
		mut := gov013Write("/ops", "obs-bot", "person:bot", "claim-bot", "Bot extraction", agent)
		queued, queuedRes, err := domain.ApplySpaceMutationV2(cat, nil, state, agent, "", "bot PR", mut, 0)
		if err != nil {
			t.Fatalf("agent REVIEW_REQUIRED submit error: %v", err)
		}
		if queuedRes.Outcome != domain.OutcomeQueuedForReview || queuedRes.Pending == nil {
			t.Fatalf("agent submit not queued: %+v", queuedRes)
		}
		if queuedRes.Pending.Author.Kind != protocol.PrincipalAgent {
			t.Fatalf("pending author kind = %s, want AGENT", queuedRes.Pending.Author.Kind)
		}
		approved, res, err := domain.ReviewPendingRevision(cat, nil, queued, ps.owner, queuedRes.Pending.ID, true, "delegating human HITL approve")
		if err != nil {
			t.Fatalf("delegating human review error: %v", err)
		}
		if res.Outcome != domain.OutcomeCommitted || res.Revision == nil || !res.Revision.IsBot {
			t.Fatalf("unexpected HITL result: %+v", res)
		}
		if len(approved.Ledger.Claims) != 1 {
			t.Fatalf("HITL approved bot claim missing: %d", len(approved.Ledger.Claims))
		}
	})
	t.Run("agent_gate_modes", func(t *testing.T) {
		t.Parallel()
		admin := userPrincipal("user:admin")
		cat := mustBootstrap(t, admin.IdentityID)
		cat = mustCreateSpace(t, cat, admin, "/ops-review", newModePtr(domain.AgentModeReviewRequired), false)
		cat = mustCreateSpace(t, cat, admin, "/ops-auto", newModePtr(domain.AgentModeAutopilot), false)
		cat = mustCreateSpace(t, cat, admin, "/ops-ro", newModePtr(domain.AgentModeReadOnly), false)
		owner := userPrincipal("user:mode-owner")
		for _, path := range []string{"/ops-review", "/ops-auto", "/ops-ro"} {
			cat = mustGrant(t, cat, admin, path, owner.IdentityID, domain.PermAll)
		}
		agent := agentPrincipal("agent:mode-bot", owner.IdentityID)
		cat = mustSetCeiling(t, cat, admin, domain.AgentCeiling{
			AgentID: agent.IdentityID, MaxPerm: domain.PermRead | domain.PermWrite, AllowedPrefixes: []string{"/"},
		})
		reviewDecision, err := domain.EvaluateV2WriteGate(cat, agent, "/ops-review")
		if err != nil || reviewDecision.Outcome != domain.WriteGatePending || reviewDecision.AgentMode != domain.AgentModeReviewRequired {
			t.Fatalf("review gate = %+v err=%v", reviewDecision, err)
		}
		autoDecision, err := domain.EvaluateV2WriteGate(cat, agent, "/ops-auto")
		if err != nil || autoDecision.Outcome != domain.WriteGateDirect || autoDecision.AgentMode != domain.AgentModeAutopilot {
			t.Fatalf("auto gate = %+v err=%v", autoDecision, err)
		}
		roDecision, err := domain.EvaluateV2WriteGate(cat, agent, "/ops-ro")
		if err != nil || roDecision.Outcome != domain.WriteGateReject || roDecision.AgentMode != domain.AgentModeReadOnly {
			t.Fatalf("readonly gate = %+v err=%v", roDecision, err)
		}
	})
}

func TestPendingRevision_TargetEntityIDsExtraction(t *testing.T) {
	t.Parallel()
	ps := pmOpsSetup(t)
	state := gov013BaseState(t, "/ops")
	seedMut := gov013Write("/ops", "obs:seed", "ent:customer", "claim:removed", "customer note", ps.owner)
	state, seedRes, err := domain.ApplySpaceMutationV2(ps.cat, nil, state, ps.owner, "", "seed claim", seedMut, 0)
	if err != nil || seedRes.Outcome != domain.OutcomeCommitted {
		t.Fatalf("seed claim: res=%+v err=%v", seedRes, err)
	}
	state.Ontology = mustRegisterTerm(t, nil, state.Ontology, domain.TermDef{
		Name: "noted", Kind: domain.TermPredicate,
		Roles: []domain.RoleDef{
			{Name: "who", EntityKind: "person"},
			{Name: "note", EntityKind: "string"},
		},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/ops", Version: 1,
	})
	mut := domain.WriteMutation{
		Mentions: []domain.ScopedMention{
			{ID: "ent:a", ObsID: "obs:1", EntityKind: "person", SurfaceText: "甲"},
			{ID: "ent:b", ObsID: "obs:1", EntityKind: "person", SurfaceText: "乙", HoistedAnchor: "anchor:global"},
		},
		Claims: []domain.Claim{{
			ID: "claim:1", ObsID: "obs:1", Predicate: "noted",
			ArgMentionIDs: []string{"ent:a", "literal:value"},
			Polarity:      domain.PolarityPositive, Author: ps.writer,
		}},
		Tombstones: []domain.Tombstone{{
			ID: "tb:1", TargetKind: domain.TargetClaim, TargetID: "claim:removed",
			Reason: "withdraw", Author: ps.owner,
		}},
	}
	next, res, err := domain.ApplySpaceMutationV2(ps.cat, nil, state, ps.writer, "", "target ids", mut, 0)
	if err != nil {
		t.Fatalf("ApplySpaceMutationV2 error: %v", err)
	}
	if res.Outcome != domain.OutcomeQueuedForReview || res.Pending == nil {
		t.Fatalf("unexpected queue result: %+v", res)
	}
	want := []string{"anchor:global", "ent:a", "ent:b", "ent:customer"}
	if !slices.Equal(res.Pending.TargetEntityIDs, want) {
		t.Fatalf("TargetEntityIDs = %v, want %v", res.Pending.TargetEntityIDs, want)
	}
	if len(next.PendingQueue) != 1 || !slices.Equal(next.PendingQueue[0].TargetEntityIDs, want) {
		t.Fatalf("stored TargetEntityIDs = %+v, want %v", next.PendingQueue, want)
	}
	for _, id := range res.Pending.TargetEntityIDs {
		if id == "literal:value" || id == "claim:removed" {
			t.Fatalf("TargetEntityIDs leaked non-entity id %q: %v", id, res.Pending.TargetEntityIDs)
		}
	}
}

func TestPendingRevision_TargetEntityIDs_TombstoneOnlyWithdrawal(t *testing.T) {
	t.Parallel()
	ps := pmOpsSetup(t)
	state := gov013BaseState(t, "/ops")
	seedMut := gov013Write("/ops", "obs:seed", "ent:customer", "claim:removed", "customer note", ps.owner)
	state, seedRes, err := domain.ApplySpaceMutationV2(ps.cat, nil, state, ps.owner, "", "seed claim", seedMut, 0)
	if err != nil || seedRes.Outcome != domain.OutcomeCommitted {
		t.Fatalf("seed claim: res=%+v err=%v", seedRes, err)
	}
	mut := domain.WriteMutation{Tombstones: []domain.Tombstone{{
		ID: "tb:only", TargetKind: domain.TargetClaim, TargetID: "claim:removed",
		Reason: "withdraw claim only", Author: ps.writer,
	}}}
	next, res, err := domain.ApplySpaceMutationV2(ps.cat, nil, state, ps.writer, "", "withdraw only", mut, 0)
	if err != nil || res.Outcome != domain.OutcomeQueuedForReview || res.Pending == nil {
		t.Fatalf("queue tombstone-only PR: res=%+v err=%v", res, err)
	}
	want := []string{"ent:customer"}
	if !slices.Equal(res.Pending.TargetEntityIDs, want) {
		t.Fatalf("tombstone-only TargetEntityIDs = %v, want %v", res.Pending.TargetEntityIDs, want)
	}
	if !slices.Equal(next.PendingQueue[0].TargetEntityIDs, want) {
		t.Fatalf("stored tombstone-only TargetEntityIDs = %v, want %v", next.PendingQueue[0].TargetEntityIDs, want)
	}
	for _, id := range res.Pending.TargetEntityIDs {
		if id == "claim:removed" || id == "obs:seed" || id == "tb:only" {
			t.Fatalf("tombstone-only TargetEntityIDs leaked evidence id %q: %v", id, res.Pending.TargetEntityIDs)
		}
	}
}

func TestPendingRevision_TargetEntityIDs_ScalarFallbackDoesNotLeak(t *testing.T) {
	t.Parallel()
	ps := pmOpsSetup(t)
	state := gov013BaseState(t, "/ops")
	mut := domain.WriteMutation{
		Mentions: []domain.ScopedMention{
			{ID: "ent:known", ObsID: "obs:1", EntityKind: "person", SurfaceText: "已知"},
			{ID: "ent:unrelated", ObsID: "obs:1", EntityKind: "person", SurfaceText: "无关"},
		},
		Claims: []domain.Claim{
			{
				ID: "claim:undefined", ObsID: "obs:1", Predicate: "undefined_predicate",
				ArgMentionIDs: []string{"ent:known", "literal:value"},
				Polarity:      domain.PolarityPositive, Author: ps.writer,
			},
			{
				ID: "claim:wrong-arity", ObsID: "obs:1", Predicate: "flagged",
				ArgMentionIDs: []string{"ent:known", "literal:value"},
				Polarity:      domain.PolarityPositive, Author: ps.writer,
			},
		},
	}
	next, res, err := domain.ApplySpaceMutationV2(ps.cat, nil, state, ps.writer, "", "scalar fallback", mut, 0)
	if err != nil || res.Outcome != domain.OutcomeQueuedForReview || res.Pending == nil {
		t.Fatalf("queue scalar fallback PR: res=%+v err=%v", res, err)
	}
	want := []string{"ent:known", "ent:unrelated"}
	if !slices.Equal(res.Pending.TargetEntityIDs, want) {
		t.Fatalf("scalar fallback TargetEntityIDs = %v, want %v", res.Pending.TargetEntityIDs, want)
	}
	if !slices.Equal(next.PendingQueue[0].TargetEntityIDs, want) {
		t.Fatalf("stored scalar fallback TargetEntityIDs = %v, want %v", next.PendingQueue[0].TargetEntityIDs, want)
	}
	for _, id := range res.Pending.TargetEntityIDs {
		if strings.Contains(id, "literal") || strings.HasPrefix(id, "claim:") {
			t.Fatalf("scalar fallback leaked non-entity id %q: %v", id, res.Pending.TargetEntityIDs)
		}
	}
}

func TestPendingRevision_TargetEntityIDs_StaleScalarIndexDoesNotHideEntity(t *testing.T) {
	t.Parallel()
	ps := pmOpsSetup(t)
	state := gov013BaseState(t, "/ops")
	seedMut := gov013Write("/ops", "obs:seed", "ent:customer", "claim:removed", "customer note", ps.owner)
	state, seedRes, err := domain.ApplySpaceMutationV2(ps.cat, nil, state, ps.owner, "", "seed claim", seedMut, 0)
	if err != nil || seedRes.Outcome != domain.OutcomeCommitted {
		t.Fatalf("seed claim: res=%+v err=%v", seedRes, err)
	}
	state.Ontology = mustRegisterTerm(t, nil, state.Ontology, domain.TermDef{
		Name: "noted", Kind: domain.TermPredicate,
		Roles: []domain.RoleDef{
			{Name: "who", EntityKind: "person"},
			{Name: "note", EntityKind: "string"},
		},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/ops", Version: 1,
	})
	mut := domain.WriteMutation{
		Claims: []domain.Claim{{
			ID: "claim:stale-scalar", ObsID: "obs:seed", Predicate: "noted",
			ArgMentionIDs:    []string{"ent:customer", "literal:value"},
			ScalarArgIndexes: []int{0},
			Polarity:         domain.PolarityPositive, Author: ps.writer,
		}},
	}
	next, res, err := domain.ApplySpaceMutationV2(ps.cat, nil, state, ps.writer, "", "stale scalar claim only", mut, 0)
	if err != nil || res.Outcome != domain.OutcomeQueuedForReview || res.Pending == nil {
		t.Fatalf("queue claim-only stale scalar PR: res=%+v err=%v", res, err)
	}
	want := []string{"ent:customer"}
	if !slices.Equal(res.Pending.TargetEntityIDs, want) {
		t.Fatalf("stale scalar TargetEntityIDs = %v, want %v", res.Pending.TargetEntityIDs, want)
	}
	if !slices.Equal(next.PendingQueue[0].TargetEntityIDs, want) {
		t.Fatalf("stored stale scalar TargetEntityIDs = %v, want %v", next.PendingQueue[0].TargetEntityIDs, want)
	}
	for _, id := range res.Pending.TargetEntityIDs {
		if strings.Contains(id, "literal") || strings.HasPrefix(id, "claim:") {
			t.Fatalf("stale scalar TargetEntityIDs leaked non-entity id %q: %v", id, res.Pending.TargetEntityIDs)
		}
	}
	approved, approveRes, err := domain.ReviewPendingRevision(
		ps.cat, nil, next, ps.owner, res.Pending.ID, true, "owner approves claim-only PR",
	)
	if err != nil || approveRes.Outcome != domain.OutcomeCommitted {
		t.Fatalf("approve claim-only PR: res=%+v err=%v", approveRes, err)
	}
	stored, ok := approved.Ledger.Claims["claim:stale-scalar"]
	if !ok || !slices.Equal(stored.ScalarArgIndexes, []int{1}) {
		t.Fatalf("approved claim = %+v, want ontology-derived scalar index [1]", stored)
	}
}

func TestApplySpaceMutationV2_BoundedWriteDiffNeedsReeval(t *testing.T) {
	t.Parallel()
	ps := pmOpsSetup(t)
	state := gov013BaseState(t, "/ops")
	state.Ontology = mustRegisterTerm(t, nil, state.Ontology, domain.TermDef{
		Name: "flagged_copy", Kind: domain.TermPredicate,
		Roles:       []domain.RoleDef{{Name: "who", EntityKind: "person"}},
		Lifecycle:   domain.LifecycleActive,
		OriginSpace: "/ops",
		Version:     1,
	})
	state.Ontology = mustRegisterTerm(t, nil, state.Ontology, domain.TermDef{
		Name: "linked_bounded", Kind: domain.TermPredicate,
		Roles: []domain.RoleDef{
			{Name: "from", EntityKind: "person"},
			{Name: "to", EntityKind: "person"},
		},
		Lifecycle:   domain.LifecycleActive,
		OriginSpace: "/ops",
		Version:     1,
	})
	state.Ontology = mustRegisterRule(t, nil, state.Ontology, domain.RuleDef{
		ID:           "rule-bounded-diff",
		MangleClause: "flagged_copy(X) :- flagged(X).",
		Lifecycle:    domain.LifecycleActive,
		OriginSpace:  "/ops",
		Version:      1,
	})
	obs := domain.Observation{
		ID: "obs-reeval", SpacePath: "/ops", SourceID: "src-reeval",
		SourceKind: domain.SourceDirectRecord, Excerpt: "bounded diff", Author: ps.owner,
	}
	mut := domain.WriteMutation{Observations: []domain.Observation{obs}}
	for i := 0; i < 6; i++ {
		suffix := string(rune('a' + i))
		mentionID := "person:r" + suffix
		mut.Mentions = append(mut.Mentions, domain.ScopedMention{
			ID: mentionID, ObsID: obs.ID, EntityKind: "person", SurfaceText: "实体 " + suffix,
		})
		mut.Claims = append(mut.Claims, domain.Claim{
			ID: "claim-r" + suffix, ObsID: obs.ID, Predicate: "flagged",
			ArgMentionIDs: []string{mentionID}, Polarity: domain.PolarityPositive, Author: ps.owner,
		})
	}
	mut.Mentions = append(mut.Mentions,
		domain.ScopedMention{ID: "person:linked-a", ObsID: obs.ID, EntityKind: "person", SurfaceText: "甲"},
		domain.ScopedMention{ID: "person:linked-b", ObsID: obs.ID, EntityKind: "person", SurfaceText: "乙"},
	)
	mut.Claims = append(mut.Claims, domain.Claim{
		ID: "claim-linked", ObsID: obs.ID, Predicate: "linked_bounded",
		ArgMentionIDs: []string{"person:linked-a", "person:linked-b"},
		Polarity:      domain.PolarityPositive, Author: ps.owner,
	})
	next, res, err := domain.ApplySpaceMutationV2(ps.cat, nil, state, ps.owner, "", "bounded diff", mut, 1)
	if err != nil {
		t.Fatalf("ApplySpaceMutationV2 bounded diff error: %v", err)
	}
	if res.Outcome != domain.OutcomeCommitted || res.Revision == nil || !res.NeedsReeval {
		t.Fatalf("bounded diff result = %+v, want COMMITTED NeedsReeval", res)
	}
	if len(next.Ledger.Claims) != 7 || len(next.Ledger.Observations) != 1 {
		t.Fatalf("bounded diff did not commit ledger: claims=%d obs=%d", len(next.Ledger.Claims), len(next.Ledger.Observations))
	}
	edges := next.Adjacency.NeighborsByEntity["person:linked-a"]
	if !slices.ContainsFunc(edges, func(e domain.AdjacencyEdge) bool {
		return e.FromEntity == "person:linked-a" && e.ToEntity == "person:linked-b" && e.Predicate == "linked_bounded"
	}) {
		t.Fatalf("bounded fallback did not rebuild binary adjacency edge: %+v", edges)
	}
	if len(next.Revisions) != 1 || next.Revisions[0].RevID != res.Revision.RevID {
		t.Fatalf("bounded diff did not commit revision: %+v", next.Revisions)
	}
	if next.NextRevID != res.Revision.RevID+1 {
		t.Fatalf("NextRevID = %d, want %d", next.NextRevID, res.Revision.RevID+1)
	}
	if len(state.Ledger.Claims) != 0 {
		t.Fatal("bounded diff mutated input state")
	}
}

func TestBotRollback_DryRunHasNoSideEffects(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	alice := userPrincipal("user:alice")
	agent := gov013Agent(alice.IdentityID, "batch-dry-run")
	cat = mustCreateSpace(t, cat, admin, "/ops-dry", newModePtr(domain.AgentModeAutopilot), false)
	state := gov013BaseState(t, "/ops-dry")
	mut := gov013Write("/ops-dry", "obs-dry", "person:dry", "claim-dry", "dry run", agent)
	state, res, err := domain.ApplySpaceMutation(cat, nil, state, agent, "", "bot batch", mut)
	if err != nil || res.Revision == nil || !res.Revision.IsBot {
		t.Fatalf("seed bot write: res=%+v err=%v", res, err)
	}
	dryState, dryRes, err := domain.RollbackAgentBatch(cat, nil, state, admin, domain.BotRollbackReq{
		AgentIdentity: agent.IdentityID, BatchID: "batch-dry-run", Reason: "preview", DryRun: true,
	})
	if err != nil {
		t.Fatalf("dry-run rollback error: %v", err)
	}
	if dryRes.RollbackRevision != nil || dryRes.TombstoneCount != 2 {
		t.Fatalf("dry-run result = %+v, want 2 tombstones (observation + claim) and nil revision", dryRes)
	}
	if !slices.Equal(dryRes.RolledBackRevIDs, []uint64{res.Revision.RevID}) {
		t.Fatalf("dry-run rolled back IDs = %v, want [%d]", dryRes.RolledBackRevIDs, res.Revision.RevID)
	}
	if len(dryState.Ledger.Tombstones) != 0 || len(dryState.Revisions) != len(state.Revisions) ||
		dryState.NextSeq != state.NextSeq || dryState.NextRevID != state.NextRevID {
		t.Fatalf("dry-run mutated state: tombstones=%d revisions=%d nextSeq=%d nextRev=%d",
			len(dryState.Ledger.Tombstones), len(dryState.Revisions), dryState.NextSeq, dryState.NextRevID)
	}
	if got := gov013FactStatus(t, dryState, "flagged", "person:dry"); got != domain.StatusSupported {
		t.Fatalf("dry-run changed fact status to %s, want SUPPORTED", got)
	}
	rolled, realRes, err := domain.RollbackAgentBatch(cat, nil, state, admin, domain.BotRollbackReq{
		AgentIdentity: agent.IdentityID, BatchID: "batch-dry-run", Reason: "execute",
	})
	if err != nil {
		t.Fatalf("real rollback error: %v", err)
	}
	if realRes.TombstoneCount != dryRes.TombstoneCount || realRes.RollbackRevision == nil {
		t.Fatalf("real rollback result = %+v, dry-run tombstone count = %d", realRes, dryRes.TombstoneCount)
	}
	if got := gov013FactStatus(t, rolled, "flagged", "person:dry"); got != domain.StatusWithdrawn && got != domain.StatusUnknown {
		t.Fatalf("post-rollback fact status = %s, want WITHDRAWN/UNKNOWN", got)
	}
}

func TestPeerLink_MissingEvidenceBindingOrBlankFields_Rejected(t *testing.T) {
	t.Parallel()
	fx := newPMFixture(t)
	base := pmProposeReq("link-err", "entity:src", "entity:tgt", "invested_by")
	proposeCases := []struct {
		name   string
		mutate func(*domain.ProposePeerLinkReq)
	}{
		{"blank_link_id", func(r *domain.ProposePeerLinkReq) { r.LinkID = " " }},
		{"blank_predicate", func(r *domain.ProposePeerLinkReq) { r.Predicate = "" }},
		{"missing_evidence_origin", func(r *domain.ProposePeerLinkReq) { r.EvidenceOriginSpace = "" }},
		{"missing_evidence_claim", func(r *domain.ProposePeerLinkReq) { r.EvidenceClaimID = " " }},
		{"blank_source_entity", func(r *domain.ProposePeerLinkReq) { r.SourceEntityID = "" }},
		{"blank_target_entity", func(r *domain.ProposePeerLinkReq) { r.TargetEntityID = "" }},
	}
	for _, tc := range proposeCases {
		req := base
		tc.mutate(&req)
		if _, _, err := domain.ProposePeerLink(fx.cat, fx.srcOwner, req); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("%s error = %v, want ErrInvalidInput", tc.name, err)
		}
	}
	cat := pmPutEntities(fx.cat, domain.EntityMeta{
		EntityID: "entity:src2", OwnerSpacePath: "/src", Visibility: domain.VisibilityInternal,
	})
	same := base
	same.LinkID = "link-same-dir"
	same.TargetSpacePath = "/src"
	same.TargetEntityID = "entity:src2"
	if _, _, err := domain.ProposePeerLink(cat, fx.srcOwner, same); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("same-dir propose error = %v, want ErrInvalidInput", err)
	}
	state, link, err := domain.ProposePeerLink(fx.cat, fx.srcOwner, base)
	if err != nil {
		t.Fatalf("seed propose error: %v", err)
	}
	if _, _, err := domain.ProposePeerLink(state, fx.srcOwner, base); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("duplicate link error = %v, want ErrInvalidInput", err)
	}
	pmAssertReviewRevokeModifyErrors(t, state, fx, link.LinkID)
}

func pmAssertReviewRevokeModifyErrors(
	t *testing.T,
	state domain.CatalogState,
	fx pmFixture,
	linkID string,
) {
	t.Helper()
	reviewCases := []struct {
		name string
		req  domain.ReviewPeerLinkReq
		want error
	}{
		{"blank_comment", domain.ReviewPeerLinkReq{LinkID: linkID, Side: domain.PeerReviewTarget, ExpectedVersion: 1, Approve: true, Comment: " "}, domain.ErrInvalidInput},
		{"blank_link", domain.ReviewPeerLinkReq{LinkID: " ", Side: domain.PeerReviewTarget, ExpectedVersion: 1, Approve: true, Comment: "ok"}, domain.ErrInvalidInput},
		{"zero_version", domain.ReviewPeerLinkReq{LinkID: linkID, Side: domain.PeerReviewTarget, ExpectedVersion: 0, Approve: true, Comment: "ok"}, domain.ErrInvalidInput},
		{"invalid_side", domain.ReviewPeerLinkReq{LinkID: linkID, Side: "BOTH", ExpectedVersion: 1, Approve: true, Comment: "ok"}, domain.ErrInvalidInput},
		{"unknown_link", domain.ReviewPeerLinkReq{LinkID: "missing", Side: domain.PeerReviewTarget, ExpectedVersion: 1, Approve: true, Comment: "ok"}, domain.ErrPeerLinkNotFound},
		{"stale_version", domain.ReviewPeerLinkReq{LinkID: linkID, Side: domain.PeerReviewTarget, ExpectedVersion: 99, Approve: true, Comment: "ok"}, domain.ErrStaleLinkVersion},
	}
	for _, tc := range reviewCases {
		if _, _, err := domain.ReviewPeerLink(state, fx.targetOwner, tc.req); !errors.Is(err, tc.want) {
			t.Fatalf("review %s error = %v, want %v", tc.name, err, tc.want)
		}
	}
	if _, _, err := domain.RevokePeerLink(state, fx.srcOwner, domain.RevokePeerLinkReq{LinkID: linkID, Reason: " "}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("revoke blank reason error = %v, want ErrInvalidInput", err)
	}
	if _, _, err := domain.RevokePeerLink(state, fx.srcOwner, domain.RevokePeerLinkReq{LinkID: "missing", Reason: "gone"}); !errors.Is(err, domain.ErrPeerLinkNotFound) {
		t.Fatalf("revoke unknown link error = %v, want ErrPeerLinkNotFound", err)
	}
	modifyCases := []struct {
		req  domain.ModifyPeerLinkReq
		want error
	}{
		{domain.ModifyPeerLinkReq{LinkID: linkID, Predicate: " ", EvidenceOriginSpace: "/src", EvidenceClaimID: "claim-x"}, domain.ErrInvalidInput},
		{domain.ModifyPeerLinkReq{LinkID: linkID, Predicate: "invested_by", EvidenceOriginSpace: "", EvidenceClaimID: "claim-x"}, domain.ErrInvalidInput},
		{domain.ModifyPeerLinkReq{LinkID: linkID, Predicate: "invested_by", EvidenceOriginSpace: "/src", EvidenceClaimID: " "}, domain.ErrInvalidInput},
		{domain.ModifyPeerLinkReq{LinkID: "missing", Predicate: "invested_by", EvidenceOriginSpace: "/src", EvidenceClaimID: "claim-x"}, domain.ErrPeerLinkNotFound},
	}
	for i, tc := range modifyCases {
		if _, _, err := domain.ModifyPeerLink(state, fx.srcOwner, tc.req); !errors.Is(err, tc.want) {
			t.Fatalf("modify case %d error = %v, want %v", i, err, tc.want)
		}
	}
}

func TestPeerLink_RevokedCannotBeReactivated(t *testing.T) {
	t.Parallel()
	fx := newPMFixture(t)
	pendingTarget, link, err := domain.ProposePeerLink(
		fx.cat, fx.srcOwner, pmProposeReq("link-revoked", "entity:src", "entity:tgt", "invested_by"),
	)
	if err != nil {
		t.Fatalf("ProposePeerLink error: %v", err)
	}
	active, activeLink := pmReview(
		t, pendingTarget, fx.targetOwner, link.LinkID, domain.PeerReviewTarget, 1, true, "approved",
	)
	revokedState, revoked, err := domain.RevokePeerLink(active, fx.targetOwner, domain.RevokePeerLinkReq{
		LinkID: link.LinkID, Reason: "target revokes unilaterally",
	})
	if err != nil {
		t.Fatalf("RevokePeerLink error: %v", err)
	}
	if revoked.Status != domain.PeerLinkRevoked || revoked.RevokedBySpace != "/tgt" ||
		revoked.RevokedByActor != fx.targetOwner.IdentityID {
		t.Fatalf("unexpected revoked link: %+v", revoked)
	}
	_, _, err = domain.ReviewPeerLink(revokedState, fx.targetOwner, domain.ReviewPeerLinkReq{
		LinkID: link.LinkID, Side: domain.PeerReviewTarget, ExpectedVersion: activeLink.Version,
		Approve: true, Comment: "reactivate",
	})
	if !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("review revoked error = %v, want ErrInvalidInput", err)
	}
	_, _, err = domain.ModifyPeerLink(revokedState, fx.srcOwner, domain.ModifyPeerLinkReq{
		LinkID: link.LinkID, Predicate: "controlled_by",
		EvidenceOriginSpace: "/src", EvidenceClaimID: "claim-revoked-v2",
	})
	if !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("modify revoked error = %v, want ErrInvalidInput", err)
	}
	_, _, err = domain.RevokePeerLink(revokedState, fx.srcOwner, domain.RevokePeerLinkReq{
		LinkID: link.LinkID, Reason: "revoke again",
	})
	if !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("second revoke error = %v, want ErrInvalidInput", err)
	}
}

func TestPeeringMove_Adversarial(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"ce07_stale_version_approval_replay_rejected", advStaleVersionReplay},
		{"ce07_non_owner_cannot_bypass_source_review_via_auto_accept", advNonOwnerAutoAccept},
		{"non_owner_with_perm_write_cannot_self_approve_pr", advSelfApproveBoundaries},
		{"update_entity_settings_in_place_human_owner_only", advUpdateSettingsOwnerOnly},
		{"propose_link_to_vault_fence_entity_zero_leak", advProposeVaultZeroLeak},
		{"bot_cannot_approve_or_revoke_peer_link_or_move", advBotGovernanceBlocked},
		{"opaque_stub_zero_metadata_and_path", advOpaqueStubZeroMetadata},
		{"read_only_directory_blocks_agent_pr", advReadOnlyBlocksAgentPR},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func advStaleVersionReplay(t *testing.T) {
	t.Helper()
	fx := newPMFixture(t)
	pendingSource, link, err := domain.ProposePeerLink(
		fx.cat, fx.writer, pmProposeReq("link-ce07", "entity:src", "entity:tgt", "invested_by"),
	)
	if err != nil {
		t.Fatalf("ProposePeerLink error: %v", err)
	}
	sourceState, _ := pmReview(
		t, pendingSource, fx.srcOwner, link.LinkID, domain.PeerReviewSource, 1, true, "source ok",
	)
	modifiedState, modified, err := domain.ModifyPeerLink(sourceState, fx.srcOwner, domain.ModifyPeerLinkReq{
		LinkID: link.LinkID, Predicate: "controlled_by",
		EvidenceOriginSpace: "/src", EvidenceClaimID: "claim-ce07-v2",
	})
	if err != nil {
		t.Fatalf("ModifyPeerLink error: %v", err)
	}
	if modified.Version != 2 || modified.Status != domain.PeerLinkPendingTarget {
		t.Fatalf("modified = %+v, want v2 PENDING_TARGET", modified)
	}
	_, _, err = domain.ReviewPeerLink(modifiedState, fx.targetOwner, domain.ReviewPeerLinkReq{
		LinkID: link.LinkID, Side: domain.PeerReviewTarget, ExpectedVersion: 1,
		Approve: true, Comment: "late v1 approval",
	})
	if !errors.Is(err, domain.ErrStaleLinkVersion) {
		t.Fatalf("late approval error = %v, want ErrStaleLinkVersion", err)
	}
	stored := modifiedState.PeerLinks[link.LinkID]
	if stored.Status != domain.PeerLinkPendingTarget || stored.Version != 2 || stored.Predicate != "controlled_by" {
		t.Fatalf("stale approval mutated link: %+v", stored)
	}
	_, active := pmReview(
		t, modifiedState, fx.targetOwner, link.LinkID, domain.PeerReviewTarget, 2, true, "fresh v2 approval",
	)
	if active.Status != domain.PeerLinkActive || active.Version != 2 || active.Predicate != "controlled_by" {
		t.Fatalf("fresh v2 approval = %+v", active)
	}
}

func advNonOwnerAutoAccept(t *testing.T) {
	t.Helper()
	fx := newPMFixture(t)
	cat := pmSetAutoAccept(fx.cat, "entity:tgt", true)
	next, link, err := domain.ProposePeerLink(
		cat, fx.writer, pmProposeReq("link-ce07-auto", "entity:src", "entity:tgt", "invested_by"),
	)
	if err != nil {
		t.Fatalf("ProposePeerLink error: %v", err)
	}
	if link.Status != domain.PeerLinkPendingSource || link.AutoAccepted {
		t.Fatalf("non-owner bypassed source review: %+v", link)
	}
	if link.SourceApprovedBy != "" || link.TargetReviewedBy != "" {
		t.Fatalf("non-owner proposal has approvals: %+v", link)
	}
	stored := next.PeerLinks[link.LinkID]
	if stored.Status != domain.PeerLinkPendingSource {
		t.Fatalf("stored status = %s, want PENDING_SOURCE", stored.Status)
	}
}

func advSelfApproveBoundaries(t *testing.T) {
	t.Helper()
	ps := pmOpsSetup(t)
	state := gov013BaseState(t, "/ops")
	mut := gov013Write("/ops", "obs-self", "person:self", "claim-self", "self approve", ps.writer)
	queued, res, err := domain.ApplySpaceMutationV2(ps.cat, nil, state, ps.writer, "", "self pr", mut, 0)
	if err != nil || res.Pending == nil || res.Outcome != domain.OutcomeQueuedForReview {
		t.Fatalf("seed self PR: res=%+v err=%v", res, err)
	}
	if _, _, err := domain.ReviewPendingRevision(ps.cat, nil, queued, ps.writer, res.Pending.ID, true, "no govern"); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("writer review without govern error = %v, want ErrPermissionDenied", err)
	}
	elevated := mustGrant(t, ps.cat, ps.admin, "/ops", ps.writer.IdentityID, domain.PermGovern)
	if _, _, err := domain.ReviewPendingRevision(elevated, nil, queued, ps.writer, res.Pending.ID, true, "self approve"); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("elevated self-approval error = %v, want ErrPermissionDenied", err)
	}
	fx := newPMFixture(t)
	pendingSource, link, err := domain.ProposePeerLink(
		fx.cat, fx.writer, pmProposeReq("link-self", "entity:src", "entity:tgt", "invested_by"),
	)
	if err != nil || link.Status != domain.PeerLinkPendingSource {
		t.Fatalf("seed pending source: link=%+v err=%v", link, err)
	}
	req := domain.ReviewPeerLinkReq{
		LinkID: link.LinkID, Side: domain.PeerReviewSource, ExpectedVersion: 1, Approve: true, Comment: "source",
	}
	if _, _, err := domain.ReviewPeerLink(pendingSource, fx.writer, req); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("writer source review error = %v, want ErrPermissionDenied", err)
	}
	elevatedSrc := mustGrant(t, pendingSource, fx.admin, "/src", fx.writer.IdentityID, domain.PermGovern)
	if _, _, err := domain.ReviewPeerLink(elevatedSrc, fx.writer, req); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("source self-approval error = %v, want ErrPermissionDenied", err)
	}
	advAssertSingleAdminTargetConfirm(t)
}

func advAssertSingleAdminTargetConfirm(t *testing.T) {
	t.Helper()
	fx := newPMFixture(t)
	pendingTarget, link, err := domain.ProposePeerLink(
		fx.cat, fx.admin, pmProposeReq("link-solo", "entity:src", "entity:tgt", "invested_by"),
	)
	if err != nil || link.Status != domain.PeerLinkPendingTarget {
		t.Fatalf("admin propose: link=%+v err=%v", link, err)
	}
	_, active := pmReview(
		t, pendingTarget, fx.admin, link.LinkID, domain.PeerReviewTarget, 1, true, "single admin target confirm",
	)
	if active.Status != domain.PeerLinkActive || active.TargetReviewedBy != fx.admin.IdentityID {
		t.Fatalf("single-admin target confirm failed: %+v", active)
	}
}

func advUpdateSettingsOwnerOnly(t *testing.T) {
	t.Helper()
	fx := newPMFixture(t)
	cat := pmPutEntities(fx.cat, domain.EntityMeta{
		EntityID: "entity:set", OwnerSpacePath: "/src", Visibility: domain.VisibilityInternal,
	})
	agent := agentPrincipal("agent:pm-bot", fx.srcOwner.IdentityID)
	catAgent := mustSetCeiling(t, cat, fx.admin, domain.AgentCeiling{
		AgentID: agent.IdentityID, MaxPerm: domain.PermRead | domain.PermWrite, AllowedPrefixes: []string{"/src"},
	})
	auto := true
	_, _, err := domain.UpdateEntitySettings(catAgent, agent, domain.UpdateEntitySettingsReq{
		EntityID: "entity:set", AutoAcceptLinks: &auto,
	})
	if !errors.Is(err, domain.ErrGovernanceHumanOnly) {
		t.Fatalf("agent settings error = %v, want ErrGovernanceHumanOnly", err)
	}
	_, _, err = domain.UpdateEntitySettings(cat, fx.writer, domain.UpdateEntitySettingsReq{
		EntityID: "entity:set", AutoAcceptLinks: &auto,
	})
	if !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("non-owner settings error = %v, want ErrPermissionDenied", err)
	}
	updated, meta, err := domain.UpdateEntitySettings(cat, fx.srcOwner, domain.UpdateEntitySettingsReq{
		EntityID: "entity:set", Visibility: domain.VisibilityPrivate, AutoAcceptLinks: &auto,
	})
	if err != nil {
		t.Fatalf("owner in-place settings error: %v", err)
	}
	if meta.Visibility != domain.VisibilityPrivate || !meta.AutoAcceptLinks ||
		updated.EntityRegistry["entity:set"].Visibility != domain.VisibilityPrivate {
		t.Fatalf("settings not persisted: %+v", meta)
	}
	if original := cat.EntityRegistry["entity:set"]; original.Visibility != domain.VisibilityInternal || original.AutoAcceptLinks {
		t.Fatalf("UpdateEntitySettings mutated input catalog: %+v", original)
	}
	if _, _, err := domain.UpdateEntitySettings(cat, fx.srcOwner, domain.UpdateEntitySettingsReq{
		EntityID: "entity:set", Visibility: domain.Visibility("BOGUS"),
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("invalid visibility error = %v, want ErrInvalidInput", err)
	}
	if _, _, err := domain.UpdateEntitySettings(cat, fx.srcOwner, domain.UpdateEntitySettingsReq{EntityID: " "}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("blank entity id error = %v, want ErrInvalidInput", err)
	}
	if _, _, err := domain.UpdateEntitySettings(cat, fx.srcOwner, domain.UpdateEntitySettingsReq{EntityID: "entity:missing"}); !errors.Is(err, domain.ErrEntityNotFound) {
		t.Fatalf("missing entity error = %v, want ErrEntityNotFound", err)
	}
}

func advProposeVaultZeroLeak(t *testing.T) {
	t.Helper()
	fx := newPMFixture(t)
	cat := pmPutEntities(fx.cat, domain.EntityMeta{
		EntityID: "entity:vault", OwnerSpacePath: "/hr/secret-vault", Visibility: domain.VisibilityPrivate,
	})
	req := pmProposeReq("link-vault", "entity:src", "entity:vault", "invested_by")
	req.TargetSpacePath = "/hr/secret-vault"
	_, _, vaultErr := domain.ProposePeerLink(cat, fx.writer, req)
	if !errors.Is(vaultErr, domain.ErrEntityNotFound) {
		t.Fatalf("vault probe error = %v, want ErrEntityNotFound", vaultErr)
	}
	missing := req
	missing.LinkID = "link-missing-target"
	missing.TargetEntityID = "entity:missing"
	_, _, missingErr := domain.ProposePeerLink(cat, fx.writer, missing)
	if !errors.Is(missingErr, domain.ErrEntityNotFound) {
		t.Fatalf("missing target probe error = %v, want ErrEntityNotFound", missingErr)
	}
	if vaultErr.Error() != missingErr.Error() {
		t.Fatalf("target disclosure mismatch: vault=%q missing=%q", vaultErr, missingErr)
	}
}

func advBotGovernanceBlocked(t *testing.T) {
	t.Helper()
	fx := newPMFixture(t)
	agent := agentPrincipal("agent:pm-bot", fx.srcOwner.IdentityID)
	cat := mustSetCeiling(t, fx.cat, fx.admin, domain.AgentCeiling{
		AgentID: agent.IdentityID, MaxPerm: domain.PermRead | domain.PermWrite, AllowedPrefixes: []string{"/"},
	})
	pendingTarget, link, err := domain.ProposePeerLink(
		cat, fx.srcOwner, pmProposeReq("link-bot", "entity:src", "entity:tgt", "invested_by"),
	)
	if err != nil {
		t.Fatalf("seed peer link error: %v", err)
	}
	_, _, err = domain.ReviewPeerLink(pendingTarget, agent, domain.ReviewPeerLinkReq{
		LinkID: link.LinkID, Side: domain.PeerReviewTarget, ExpectedVersion: 1, Approve: true, Comment: "bot",
	})
	if !errors.Is(err, domain.ErrGovernanceHumanOnly) {
		t.Fatalf("agent review error = %v, want ErrGovernanceHumanOnly", err)
	}
	_, _, err = domain.RevokePeerLink(pendingTarget, agent, domain.RevokePeerLinkReq{
		LinkID: link.LinkID, Reason: "bot",
	})
	if !errors.Is(err, domain.ErrGovernanceHumanOnly) {
		t.Fatalf("agent revoke error = %v, want ErrGovernanceHumanOnly", err)
	}
	_, _, err = domain.MoveEntity(cat, agent, domain.MoveEntityReq{
		EntityID: "entity:src", FromSpacePath: "/src", ToSpacePath: "/sales",
	})
	if !errors.Is(err, domain.ErrGovernanceHumanOnly) {
		t.Fatalf("agent move error = %v, want ErrGovernanceHumanOnly", err)
	}
}

func advOpaqueStubZeroMetadata(t *testing.T) {
	t.Helper()
	fx := newPMFixture(t)
	cat := pmPutEntities(fx.cat,
		domain.EntityMeta{
			EntityID: "entity:classified", OwnerSpacePath: "/", Visibility: domain.VisibilityPublic,
		},
		domain.EntityMeta{
			EntityID: "entity:observer", OwnerSpacePath: "/src", Visibility: domain.VisibilityPublic,
		},
	)
	cat = domain.UpsertEntityFactLocators(cat, "entity:classified", []domain.FactLocator{{
		OriginSpacePath: "/", ClaimID: "claim-classified", Predicate: "flagged",
		Polarity: domain.PolarityPositive, EntityArgIDs: []string{"entity:classified"},
	}})
	refReq := pmProposeReq("link-observer", "entity:classified", "entity:observer", "linked_to")
	refReq.SourceSpacePath = "/"
	refReq.TargetSpacePath = "/src"
	refReq.EvidenceOriginSpace = "/"
	pendingRef, _, err := domain.ProposePeerLink(cat, fx.admin, refReq)
	if err != nil {
		t.Fatalf("seed observer peer link: %v", err)
	}
	cat, _ = pmReview(
		t, pendingRef, fx.admin, "link-observer", domain.PeerReviewTarget, 1, true, "admin confirms observer edge",
	)
	moved, res, err := domain.MoveEntity(cat, fx.admin, domain.MoveEntityReq{
		EntityID: "entity:classified", FromSpacePath: "/", ToSpacePath: "/hr/secret-vault",
	})
	if err != nil || res.FactLocatorCount != 1 {
		t.Fatalf("move classified entity: res=%+v err=%v", res, err)
	}
	stub := domain.BuildOpaqueStub("/hr/secret-vault/entity:classified")
	if !stub.Opaque || stub.Label != "[REDACTED]" || !strings.HasPrefix(stub.RefHandle, "opaque:") {
		t.Fatalf("unexpected opaque stub: %+v", stub)
	}
	if stub.RefHandle != domain.BuildOpaqueStub("/hr/secret-vault/entity:classified").RefHandle {
		t.Fatal("BuildOpaqueStub is not deterministic")
	}
	rawStub, err := json.Marshal(stub)
	if err != nil {
		t.Fatalf("marshal stub: %v", err)
	}
	for _, leaked := range []string{"entity:classified", "classified", "secret-vault"} {
		if strings.Contains(string(rawStub), leaked) {
			t.Fatalf("opaque stub JSON leaked %q: %s", leaked, rawStub)
		}
	}
	_, hiddenErr := domain.ResolveEntityAccess(moved, fx.writer, "/src", "entity:classified")
	_, missingErr := domain.ResolveEntityAccess(moved, fx.writer, "/src", "entity:missing")
	if hiddenErr == nil || missingErr == nil || hiddenErr.Error() != missingErr.Error() {
		t.Fatalf("direct access is distinguishable: hidden=%v missing=%v", hiddenErr, missingErr)
	}
	if strings.Contains(hiddenErr.Error(), "entity:classified") || strings.Contains(hiddenErr.Error(), "secret-vault") {
		t.Fatalf("direct access error leaked metadata: %v", hiddenErr)
	}
	_, unrelatedErr := domain.ResolveEntityAccess(moved, fx.writer, "/src", "entity:classified", "entity:tgt")
	if !errors.Is(unrelatedErr, domain.ErrEntityNotFound) || unrelatedErr.Error() != missingErr.Error() {
		t.Fatalf("unrelated visible reference authorized stub: %v", unrelatedErr)
	}
	assertOpaqueDenied := func(label string, candidate domain.CatalogState) {
		t.Helper()
		_, err := domain.ResolveEntityAccess(
			candidate, fx.writer, "/src", "entity:classified", "entity:observer",
		)
		if !errors.Is(err, domain.ErrEntityNotFound) || err.Error() != missingErr.Error() {
			t.Fatalf("%s authorized stub: %v", label, err)
		}
	}
	targetIndexOnly := moved.Clone()
	targetIndexOnly.PeerLinks = map[string]domain.PeerLink{}
	targetIndexOnly = domain.UpsertEntityFactLocators(targetIndexOnly, "entity:classified", []domain.FactLocator{{
		OriginSpacePath: "/src", ClaimID: "claim-target-index", Predicate: "flagged",
		Polarity: domain.PolarityPositive, EntityArgIDs: []string{"entity:classified", "entity:observer"},
	}})
	assertOpaqueDenied("hidden target fact index", targetIndexOnly)

	hiddenOrigin := moved.Clone()
	hiddenOrigin.PeerLinks = map[string]domain.PeerLink{}
	hiddenOrigin = domain.UpsertEntityFactLocators(hiddenOrigin, "entity:observer", []domain.FactLocator{{
		OriginSpacePath: "/hr/secret-vault", ClaimID: "claim-hidden-origin", Predicate: "flagged",
		Polarity: domain.PolarityPositive, EntityArgIDs: []string{"entity:classified", "entity:observer"},
	}})
	assertOpaqueDenied("unreadable reference locator origin", hiddenOrigin)

	pendingLink := moved.Clone()
	pending := pendingLink.PeerLinks["link-observer"]
	pending.Status = domain.PeerLinkPendingTarget
	pendingLink.PeerLinks["link-observer"] = pending
	assertOpaqueDenied("inactive peer link", pendingLink)

	mismatchedLink := moved.Clone()
	mismatch := mismatchedLink.PeerLinks["link-observer"]
	mismatch.TargetSpacePath = "/hr/secret-vault"
	mismatchedLink.PeerLinks["link-observer"] = mismatch
	assertOpaqueDenied("mismatched reference edge endpoint", mismatchedLink)

	visibleLocator := moved.Clone()
	visibleLocator.PeerLinks = map[string]domain.PeerLink{}
	visibleLocator = domain.UpsertEntityFactLocators(visibleLocator, "entity:observer", []domain.FactLocator{{
		OriginSpacePath: "/src", ClaimID: "claim-visible-origin", Predicate: "flagged",
		Polarity: domain.PolarityPositive, EntityArgIDs: []string{"entity:classified", "entity:observer"},
	}})
	locatorAccess, err := domain.ResolveEntityAccess(
		visibleLocator, fx.writer, "/src", "entity:classified", "entity:observer",
	)
	if err != nil || !locatorAccess.Opaque || locatorAccess.Stub == nil || locatorAccess.Entity != nil {
		t.Fatalf("visible reference locator did not render stub: access=%+v err=%v", locatorAccess, err)
	}
	access, err := domain.ResolveEntityAccess(moved, fx.writer, "/src", "entity:classified", "entity:observer")
	if err != nil {
		t.Fatalf("referenced ResolveEntityAccess error: %v", err)
	}
	if !access.Opaque || access.Stub == nil || access.Entity != nil {
		t.Fatalf("unexpected referenced opaque access: %+v", access)
	}
	rawAccess, err := json.Marshal(access)
	if err != nil {
		t.Fatalf("marshal access: %v", err)
	}
	for _, leaked := range []string{"entity:classified", "secret-vault"} {
		if strings.Contains(string(rawAccess), leaked) {
			t.Fatalf("opaque access JSON leaked %q: %s", leaked, rawAccess)
		}
	}
	adminAccess, err := domain.ResolveEntityAccess(moved, fx.admin, "/src", "entity:classified")
	if err != nil || adminAccess.Opaque || adminAccess.Entity == nil ||
		adminAccess.Entity.OwnerSpacePath != "/hr/secret-vault" {
		t.Fatalf("unexpected admin access: %+v err=%v", adminAccess, err)
	}
	locator := moved.EntityFactIndex["entity:classified"][0]
	if readable, err := domain.CanReadFactLocator(moved, fx.writer, "/src", locator); err != nil || readable {
		t.Fatalf("writer fact locator readable = %v err=%v, want false", readable, err)
	}
	if readable, err := domain.CanReadFactLocator(moved, fx.admin, "/src", locator); err != nil || !readable {
		t.Fatalf("admin fact locator readable = %v err=%v, want true", readable, err)
	}
	originLocator := domain.FactLocator{
		OriginSpacePath: "/hr/secret-vault", ClaimID: "claim-origin", Predicate: "flagged",
		Polarity: domain.PolarityPositive, EntityArgIDs: []string{"entity:src"},
	}
	if readable, err := domain.CanReadFactLocator(moved, fx.srcOwner, "/src", originLocator); err != nil || readable {
		t.Fatalf("vault-origin locator readable = %v err=%v, want false", readable, err)
	}
	if readable, err := domain.CanReadFactLocator(moved, fx.admin, "/src", originLocator); err != nil || !readable {
		t.Fatalf("admin vault-origin locator readable = %v err=%v, want true", readable, err)
	}
	if _, err := domain.CanReadFactLocator(moved, protocol.CallerPrincipal{}, "/src", locator); err == nil {
		t.Fatal("expected invalid principal error")
	}
	if _, err := domain.CanReadFactLocator(moved, fx.admin, "/missing", locator); !errors.Is(err, domain.ErrSpaceNotFound) {
		t.Fatalf("missing viewer error = %v, want ErrSpaceNotFound", err)
	}
	if _, err := domain.ResolveEntityAccess(moved, fx.writer, "/src", " "); !errors.Is(err, domain.ErrEntityNotFound) {
		t.Fatalf("blank entity access error = %v, want ErrEntityNotFound", err)
	}
	if _, err := domain.ResolveEntityAccess(moved, fx.writer, "/missing", "entity:classified"); !errors.Is(err, domain.ErrSpaceNotFound) {
		t.Fatalf("missing viewer access error = %v, want ErrSpaceNotFound", err)
	}
}

func advReadOnlyBlocksAgentPR(t *testing.T) {
	t.Helper()
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, admin.IdentityID)
	cat = mustCreateSpace(t, cat, admin, "/ops-ro", newModePtr(domain.AgentModeReadOnly), false)
	owner := userPrincipal("user:ro-owner")
	cat = mustGrant(t, cat, admin, "/ops-ro", owner.IdentityID, domain.PermAll)
	agent := agentPrincipal("agent:ro-bot", owner.IdentityID)
	cat = mustSetCeiling(t, cat, admin, domain.AgentCeiling{
		AgentID: agent.IdentityID, MaxPerm: domain.PermRead | domain.PermWrite, AllowedPrefixes: []string{"/ops-ro"},
	})
	state := gov013BaseState(t, "/ops-ro")
	mut := gov013Write("/ops-ro", "obs-ro-bot", "person:ro", "claim-ro-bot", "read-only attempt", agent)
	next, _, err := domain.ApplySpaceMutationV2(cat, nil, state, agent, "", "readonly write", mut, 0)
	if !errors.Is(err, domain.ErrAgentModeReadOnly) {
		t.Fatalf("READ_ONLY agent write error = %v, want ErrAgentModeReadOnly", err)
	}
	if len(next.PendingQueue) != 0 {
		t.Fatalf("READ_ONLY attempt queued a PR: %+v", next.PendingQueue)
	}
}

func TestBotRollback_DryRunPropagatesEvaluationLimitError(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	alice := userPrincipal("user:alice")
	agent := gov013Agent(alice.IdentityID, "batch-limit")
	cat = mustCreateSpace(t, cat, admin, "/ops-dry-limit", newModePtr(domain.AgentModeAutopilot), false)
	state := gov013BaseState(t, "/ops-dry-limit")
	state.Ontology = mustRegisterTerm(t, nil, state.Ontology, domain.TermDef{
		Name: "seed_limit", Kind: domain.TermPredicate,
		Roles:       []domain.RoleDef{{Name: "who", EntityKind: "person"}},
		Lifecycle:   domain.LifecycleActive,
		OriginSpace: "/ops-dry-limit",
		Version:     1,
	})
	state.Ontology = mustRegisterTerm(t, nil, state.Ontology, domain.TermDef{
		Name: "triple_limit", Kind: domain.TermPredicate,
		Roles: []domain.RoleDef{
			{Name: "a", EntityKind: "person"},
			{Name: "b", EntityKind: "person"},
			{Name: "c", EntityKind: "person"},
		},
		Lifecycle:   domain.LifecycleActive,
		OriginSpace: "/ops-dry-limit",
		Version:     1,
	})
	obs := domain.Observation{
		ID: "obs-seed-limit", SpacePath: "/ops-dry-limit", SourceID: "src-seed-limit",
		SourceKind: domain.SourceDirectRecord, Excerpt: "limit seeds", Author: admin,
	}
	seedMut := domain.WriteMutation{Observations: []domain.Observation{obs}}
	for i := 0; i < 22; i++ {
		suffix := string(rune('a' + i))
		mentionID := "person:lim" + suffix
		seedMut.Mentions = append(seedMut.Mentions, domain.ScopedMention{
			ID: mentionID, ObsID: obs.ID, EntityKind: "person", SurfaceText: "种子 " + suffix,
		})
		seedMut.Claims = append(seedMut.Claims, domain.Claim{
			ID: "claim-seed-" + suffix, ObsID: obs.ID, Predicate: "seed_limit",
			ArgMentionIDs: []string{mentionID}, Polarity: domain.PolarityPositive, Author: admin,
		})
	}
	state, seedRes, err := domain.ApplySpaceMutation(cat, nil, state, admin, "", "seed limited facts", seedMut)
	if err != nil || seedRes.Revision == nil {
		t.Fatalf("seed limited facts: res=%+v err=%v", seedRes, err)
	}
	botMut := gov013Write(
		"/ops-dry-limit", "obs-bot-limit", "person:bot-limit", "claim-bot-limit", "bot write", agent,
	)
	state, botRes, err := domain.ApplySpaceMutation(cat, nil, state, agent, "", "bot limit write", botMut)
	if err != nil || botRes.Revision == nil || !botRes.Revision.IsBot {
		t.Fatalf("seed limit bot write: res=%+v err=%v", botRes, err)
	}
	ruleMut := domain.WriteMutation{Rules: []domain.RuleDef{{
		ID:           "rule-limit-explode",
		MangleClause: "triple_limit(X, Y, Z) :- seed_limit(X), seed_limit(Y), seed_limit(Z).",
		Lifecycle:    domain.LifecycleActive,
		OriginSpace:  "/ops-dry-limit",
		Version:      1,
	}}}
	state, ruleRes, err := domain.ApplySpaceMutationV2(
		cat, nil, state, admin, "", "add limit rule", ruleMut, 1,
	)
	if err != nil || !ruleRes.NeedsReeval {
		t.Fatalf("add limit rule: res=%+v err=%v", ruleRes, err)
	}
	beforeSeq, beforeRev := state.NextSeq, state.NextRevID
	beforeTombstones := len(state.Ledger.Tombstones)
	unchanged, dryRes, err := domain.RollbackAgentBatch(cat, nil, state, admin, domain.BotRollbackReq{
		AgentIdentity: agent.IdentityID, BatchID: "batch-limit", Reason: "preview limit", DryRun: true,
	})
	if !errors.Is(err, domain.ErrEvalFactLimitExceeded) {
		t.Fatalf("dry-run limit error = %v, want ErrEvalFactLimitExceeded", err)
	}
	if len(unchanged.Ledger.Tombstones) != beforeTombstones || unchanged.NextSeq != beforeSeq ||
		unchanged.NextRevID != beforeRev || dryRes.RollbackRevision != nil {
		t.Fatalf("dry-run limit mutated state: result=%+v", dryRes)
	}
	rolled, realRes, err := domain.RollbackAgentBatch(cat, nil, state, admin, domain.BotRollbackReq{
		AgentIdentity: agent.IdentityID, BatchID: "batch-limit", Reason: "execute limit",
	})
	if !errors.Is(err, domain.ErrEvalFactLimitExceeded) {
		t.Fatalf("real limit error = %v, want ErrEvalFactLimitExceeded", err)
	}
	if len(rolled.Ledger.Tombstones) != beforeTombstones || rolled.NextSeq != beforeSeq ||
		rolled.NextRevID != beforeRev || realRes.RollbackRevision != nil {
		t.Fatalf("real limit rollback mutated state: result=%+v", realRes)
	}
}
