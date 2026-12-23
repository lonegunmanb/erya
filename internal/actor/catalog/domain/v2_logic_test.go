package domain_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
)

func v2BoolPtr(v bool) *bool { return &v }

func v2SeedSpaceState(t *testing.T, spacePath string, claims map[string]string) domain.SpaceState {
	t.Helper()
	state, err := domain.NewSpaceState(spacePath)
	if err != nil {
		t.Fatalf("NewSpaceState(%s): %v", spacePath, err)
	}
	entityID := "entity:src"
	if spacePath == "/tgt" {
		entityID = "entity:tgt"
	}
	for claimID, predicate := range claims {
		obsID := "obs:" + claimID
		state.Ledger.Observations[obsID] = domain.Observation{
			ID:        obsID,
			SpacePath: spacePath,
			Seq:       1,
		}
		state.Ledger.Claims[claimID] = domain.Claim{
			ID:            claimID,
			ObsID:         obsID,
			Predicate:     predicate,
			ArgMentionIDs: []string{entityID},
			Polarity:      domain.PolarityPositive,
			Seq:           1,
		}
	}
	return state
}

func v2SyncFootprint(t *testing.T, fix *catalogFixture, spacePath string, state domain.SpaceState) {
	t.Helper()
	resp, err := fix.catalogActor().SyncFootprint(context.Background(), catalog.SyncFootprintReq{
		SpacePath:  spacePath,
		SpaceState: state,
	})
	if err != nil {
		t.Fatalf("SyncFootprint(%s): %v", spacePath, err)
	}
	if resp == nil || !resp.Accepted {
		t.Fatalf("SyncFootprint(%s) not accepted: %+v", spacePath, resp)
	}
}

func v2Snapshot(t *testing.T, fix *catalogFixture) domain.CatalogState {
	t.Helper()
	resp, err := fix.catalogActor().GetCatalogSnapshot(context.Background(), catalog.GetCatalogReq{})
	if err != nil {
		t.Fatalf("GetCatalogSnapshot: %v", err)
	}
	if resp == nil {
		t.Fatal("GetCatalogSnapshot: nil response")
	}
	return resp.Catalog
}

func v2RequireAccepted(t *testing.T, fix *catalogFixture, req catalog.CatalogCommandReq) *catalog.CatalogCommandResp {
	t.Helper()
	resp := fix.runCommand(t, req)
	if !resp.Accepted {
		t.Fatalf("command %s rejected: code=%q", req.Kind, resp.ErrorCode)
	}
	fix.waitOutboxDrain(t)
	return resp
}

func TestCatalogActor_V2PeeringMoveAndFactIndex_HappyPath(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	writer := catalogUser("user:writer")
	srcOwner := catalogUser("user:src-owner")
	tgtOwner := catalogUser("user:tgt-owner")

	for _, path := range []string{"/src", "/tgt"} {
		v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
			Kind:      catalog.CmdCreateSpace,
			Actor:     admin,
			SpacePath: path,
		})
	}
	grants := []catalog.CatalogCommandReq{
		{Kind: catalog.CmdGrantPermission, Actor: admin, SpacePath: "/src", SubjectID: writer.IdentityID, PermMask: domain.PermRead | domain.PermWrite},
		{Kind: catalog.CmdGrantPermission, Actor: admin, SpacePath: "/src", SubjectID: srcOwner.IdentityID, PermMask: domain.PermAll},
		{Kind: catalog.CmdGrantPermission, Actor: admin, SpacePath: "/tgt", SubjectID: tgtOwner.IdentityID, PermMask: domain.PermAll},
		{Kind: catalog.CmdGrantPermission, Actor: admin, SpacePath: "/tgt", SubjectID: srcOwner.IdentityID, PermMask: domain.PermRead},
		{Kind: catalog.CmdGrantPermission, Actor: admin, SpacePath: "/tgt", SubjectID: writer.IdentityID, PermMask: domain.PermRead},
	}
	for _, req := range grants {
		v2RequireAccepted(t, fix, req)
	}

	srcClaims := map[string]string{"claim:1": "p1", "claim:2": "p2", "claim:3": "p3"}
	v2SyncFootprint(t, fix, "/src", v2SeedSpaceState(t, "/src", srcClaims))
	v2SyncFootprint(t, fix, "/tgt", v2SeedSpaceState(t, "/tgt", map[string]string{"claim:tgt": "p_tgt"}))

	before := v2Snapshot(t, fix)
	if before.EntityRegistry["entity:src"].OwnerSpacePath != "/src" {
		t.Fatalf("entity:src owner = %q, want /src", before.EntityRegistry["entity:src"].OwnerSpacePath)
	}
	if len(before.EntityFactIndex["entity:src"]) < 3 {
		t.Fatalf("entity:src fact locators = %d, want >= 3", len(before.EntityFactIndex["entity:src"]))
	}

	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
		Kind:                    catalog.CmdSetVisibility,
		Actor:                   admin,
		SpacePath:               "/tgt",
		PackageVisibility:       domain.VisibilityPublic,
		DefaultObjectVisibility: domain.VisibilityPublic,
	})
	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
		Kind:      catalog.CmdSetImports,
		Actor:     admin,
		SpacePath: "/src",
		Imports:   []domain.PackageImport{},
	})
	settingsBatchStart := len(fix.inv.appendedSnapshot())
	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
		Kind:      catalog.CmdUpdateEntitySettings,
		Actor:     admin,
		SpacePath: "/tgt",
		EntitySettingsReq: &domain.UpdateEntitySettingsReq{
			EntityID:        "entity:tgt",
			Visibility:      domain.VisibilityPublic,
			AutoAcceptLinks: v2BoolPtr(false),
		},
	})
	settingsBatches := fix.inv.appendedSnapshot()[settingsBatchStart:]
	var sawSettings, settingsMove bool
	for _, batch := range settingsBatches {
		for _, ev := range batch.Events {
			switch ev.Type {
			case domain.EventSpaceConfigChanged:
				sawSettings = true
			case domain.EventEntityMoved:
				settingsMove = true
			}
		}
	}
	if !sawSettings || settingsMove {
		t.Fatalf("settings journal events: config=%v moved=%v, want config only", sawSettings, settingsMove)
	}

	proposeLink := func(linkID, predicate, claimID string, actor protocol.CallerPrincipal) {
		t.Helper()
		v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
			Kind:  catalog.CmdProposePeerLink,
			Actor: actor,
			ProposePeerLinkReq: &domain.ProposePeerLinkReq{
				LinkID:              linkID,
				SourceSpacePath:     "/src",
				SourceEntityID:      "entity:src",
				TargetSpacePath:     "/tgt",
				TargetEntityID:      "entity:tgt",
				Predicate:           predicate,
				EvidenceOriginSpace: "/src",
				EvidenceClaimID:     claimID,
			},
		})
	}
	review := func(linkID string, side domain.PeerReviewSide, version uint64, actor protocol.CallerPrincipal) *catalog.CatalogCommandResp {
		t.Helper()
		return v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
			Kind:  catalog.CmdReviewPeerLink,
			Actor: actor,
			ReviewPeerLinkReq: &domain.ReviewPeerLinkReq{
				LinkID:          linkID,
				Side:            side,
				ExpectedVersion: version,
				Approve:         true,
				Comment:         "approved",
			},
		})
	}
	modify := func(linkID, predicate, claimID string, actor protocol.CallerPrincipal) {
		t.Helper()
		v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
			Kind:  catalog.CmdModifyPeerLink,
			Actor: actor,
			ModifyPeerLinkReq: &domain.ModifyPeerLinkReq{
				LinkID:              linkID,
				Predicate:           predicate,
				EvidenceOriginSpace: "/src",
				EvidenceClaimID:     claimID,
			},
		})
	}

	// Link 1: non-owner proposal enters PENDING_SOURCE and requires both reviews.
	proposeLink("link:1", "p1", "claim:1", writer)
	afterPropose := v2Snapshot(t, fix)
	if got := afterPropose.PeerLinks["link:1"]; got.Status != domain.PeerLinkPendingSource || got.Version != 1 {
		t.Fatalf("link:1 after propose = %+v, want PENDING_SOURCE v1", got)
	}
	review("link:1", domain.PeerReviewSource, 1, srcOwner)
	afterSource := v2Snapshot(t, fix)
	if got := afterSource.PeerLinks["link:1"]; got.Status != domain.PeerLinkPendingTarget || got.Version != 1 {
		t.Fatalf("link:1 after source review = %+v, want PENDING_TARGET v1", got)
	}
	review("link:1", domain.PeerReviewTarget, 1, tgtOwner)
	afterTarget := v2Snapshot(t, fix)
	if got := afterTarget.PeerLinks["link:1"]; got.Status != domain.PeerLinkActive || got.Version != 1 {
		t.Fatalf("link:1 after target review = %+v, want ACTIVE v1", got)
	}

	// Modify link 1 three times to reach version 4 (production catalog is unbounded).
	for version := uint64(2); version <= 4; version++ {
		modify("link:1", "p1", "claim:1", srcOwner)
		review("link:1", domain.PeerReviewTarget, version, tgtOwner)
	}
	afterModify := v2Snapshot(t, fix)
	if got := afterModify.PeerLinks["link:1"]; got.Status != domain.PeerLinkActive || got.Version != 4 {
		t.Fatalf("link:1 after modifications = %+v, want ACTIVE v4", got)
	}

	// Create two more distinct links so three coexist.
	preLinks := v2Snapshot(t, fix)
	if got, ok := preLinks.EntityRegistry["entity:src"]; !ok || got.OwnerSpacePath != "/src" {
		t.Fatalf("entity:src before extra links = %+v ok=%v", got, ok)
	}
	if got, ok := preLinks.EntityRegistry["entity:tgt"]; !ok || got.OwnerSpacePath != "/tgt" {
		t.Fatalf("entity:tgt before extra links = %+v ok=%v", got, ok)
	}
	for _, spec := range []struct {
		linkID, predicate, claimID string
	}{
		{"link:2", "p2", "claim:2"},
		{"link:3", "p3", "claim:3"},
	} {
		proposeLink(spec.linkID, spec.predicate, spec.claimID, srcOwner)
		review(spec.linkID, domain.PeerReviewTarget, 1, tgtOwner)
	}
	threeLinks := v2Snapshot(t, fix)
	if len(threeLinks.PeerLinks) != 3 {
		t.Fatalf("peer link count = %d, want 3", len(threeLinks.PeerLinks))
	}
	if got := threeLinks.PeerLinks["link:1"]; got.Version != 4 {
		t.Fatalf("link:1 version = %d, want 4", got.Version)
	}

	// Single-side revoke transitions a non-terminal link to REVOKED.
	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
		Kind:  catalog.CmdRevokePeerLink,
		Actor: srcOwner,
		RevokePeerLinkReq: &domain.RevokePeerLinkReq{
			LinkID: "link:2",
			Reason: "no longer needed",
		},
	})
	afterRevoke := v2Snapshot(t, fix)
	if got := afterRevoke.PeerLinks["link:2"]; got.Status != domain.PeerLinkRevoked {
		t.Fatalf("link:2 after revoke = %+v, want REVOKED", got)
	}

	// Move entity:src from /src to /tgt; peer links must re-anchor.
	beforeEpoch := fix.persistedEnvelope(t).Control.Epoch
	moveBatchStart := len(fix.inv.appendedSnapshot())
	moveResp := v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
		Kind:  catalog.CmdMoveEntity,
		Actor: admin,
		MoveEntityReq: &domain.MoveEntityReq{
			EntityID:      "entity:src",
			FromSpacePath: "/src",
			ToSpacePath:   "/tgt",
		},
	})
	afterMove := v2Snapshot(t, fix)
	if got := afterMove.EntityRegistry["entity:src"]; got.OwnerSpacePath != "/tgt" {
		t.Fatalf("entity:src owner after move = %q, want /tgt", got.OwnerSpacePath)
	}
	if got := afterMove.PeerLinks["link:1"]; got.SourceSpacePath != "/tgt" {
		t.Fatalf("link:1 source space after move = %q, want /tgt", got.SourceSpacePath)
	}
	if moveResp.Epoch <= beforeEpoch {
		t.Fatalf("epoch did not advance: before=%d after=%d", beforeEpoch, moveResp.Epoch)
	}

	// Journal audit trail must contain the v2 peer-link and move events.
	appended := fix.inv.appendedSnapshot()
	var sawPeerLink bool
	for _, batch := range appended {
		for _, ev := range batch.Events {
			if ev.Type == domain.EventPeerLinkChanged {
				sawPeerLink = true
			}
		}
	}
	var sawMove bool
	for _, batch := range appended[moveBatchStart:] {
		for _, ev := range batch.Events {
			if ev.Type == domain.EventEntityMoved {
				sawMove = true
			}
		}
	}
	if !sawPeerLink || !sawMove {
		t.Fatalf("journal audit missing events: peer_link=%v entity_moved=%v", sawPeerLink, sawMove)
	}
}

func TestCatalogActor_StaleFootprintSyncCannotClaimEntityOwnership(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	for _, path := range []string{"/m", "/h"} {
		v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
			Kind:      catalog.CmdCreateSpace,
			Actor:     admin,
			SpacePath: path,
		})
	}
	seed := func(spacePath string) domain.SpaceState {
		t.Helper()
		state, err := domain.NewSpaceState(spacePath)
		if err != nil {
			t.Fatalf("NewSpaceState(%s): %v", spacePath, err)
		}
		obsID := "obs:" + spacePath
		state.Ledger.Observations[obsID] = domain.Observation{
			ID: obsID, SpacePath: spacePath, Seq: 1,
		}
		state.Ledger.Claims["claim:"+spacePath] = domain.Claim{
			ID:            "claim:" + spacePath,
			ObsID:         obsID,
			Predicate:     "native_rel",
			ArgMentionIDs: []string{"entity:proj"},
			Polarity:      domain.PolarityPositive,
			Seq:           1,
		}
		return state
	}

	v2SyncFootprint(t, fix, "/h", seed("/h"))
	if got := v2Snapshot(t, fix).EntityRegistry["entity:proj"]; got.OwnerSpacePath != "/h" {
		t.Fatalf("host native sync owner = %q, want /h", got.OwnerSpacePath)
	}
	v2SyncFootprint(t, fix, "/m", seed("/m"))
	snap := v2Snapshot(t, fix)
	if got := snap.EntityRegistry["entity:proj"]; got.OwnerSpacePath != "/h" {
		t.Fatalf("stale mount sync claimed ownership = %q, want /h", got.OwnerSpacePath)
	}
	if got := snap.EntityFootprints["entity:proj"]; len(got) != 2 {
		t.Fatalf("footprint entries = %+v, want two native entries", got)
	}
	emptyMount, err := domain.NewSpaceState("/m")
	if err != nil {
		t.Fatalf("NewSpaceState(empty /m): %v", err)
	}
	v2SyncFootprint(t, fix, "/m", emptyMount)
	snap = v2Snapshot(t, fix)
	if got := snap.EntityRegistry["entity:proj"]; got.OwnerSpacePath != "/h" {
		t.Fatalf("owner after mount footprint removal = %q, want /h", got.OwnerSpacePath)
	}
	if got := snap.EntityFootprints["entity:proj"]; len(got) != 1 || got[0].SpacePath != "/h" {
		t.Fatalf("footprint after mount removal = %+v, want only /h", got)
	}
}

func TestCatalogActor_V2SetImportsClearOverWire(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
		Kind:      catalog.CmdCreateSpace,
		Actor:     admin,
		SpacePath: "/src",
	})
	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
		Kind:      catalog.CmdCreateSpace,
		Actor:     admin,
		SpacePath: "/lib",
	})
	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
		Kind:      catalog.CmdSetImports,
		Actor:     admin,
		SpacePath: "/src",
		Imports:   []domain.PackageImport{{SpacePath: "/lib"}},
	})
	if got := v2Snapshot(t, fix).Spaces["/src"].Imports; len(got) != 1 {
		t.Fatalf("imports after initial set = %+v, want one import", got)
	}
	wire, err := json.Marshal(catalog.CatalogCommandReq{
		Kind:      catalog.CmdSetImports,
		Actor:     admin,
		SpacePath: "/src",
		Imports:   []domain.PackageImport{},
	})
	if err != nil {
		t.Fatalf("marshal SetImports request: %v", err)
	}
	if !strings.Contains(string(wire), `"imports":[]`) {
		t.Fatalf("wire request omitted explicit empty imports: %s", wire)
	}
	var decoded catalog.CatalogCommandReq
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatalf("unmarshal SetImports request: %v", err)
	}
	if decoded.Imports == nil || len(decoded.Imports) != 0 {
		t.Fatalf("decoded imports = %#v, want non-nil empty slice", decoded.Imports)
	}
	v2RequireAccepted(t, fix, decoded)
	if got := v2Snapshot(t, fix).Spaces["/src"].Imports; len(got) != 0 {
		t.Fatalf("imports after clear = %+v, want empty", got)
	}
	omitted, err := json.Marshal(catalog.CatalogCommandReq{
		Kind:      catalog.CmdSetImports,
		Actor:     admin,
		SpacePath: "/src",
	})
	if err != nil {
		t.Fatalf("marshal omitted imports: %v", err)
	}
	var omittedReq catalog.CatalogCommandReq
	if err := json.Unmarshal(omitted, &omittedReq); err != nil {
		t.Fatalf("unmarshal omitted imports: %v", err)
	}
	resp := fix.runCommand(t, omittedReq)
	if resp.Accepted || resp.ErrorCode != "INVALID_INPUT" {
		t.Fatalf("omitted imports command = %+v, want INVALID_INPUT", resp)
	}
}

func TestCatalogActor_V2MissingPayloads_ReturnInvalidInput(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: "/src"})
	before := len(fix.inv.appendedSnapshot())

	reqs := []catalog.CatalogCommandReq{
		{Kind: catalog.CmdSetVisibility, Actor: admin, SpacePath: "/src"},
		{Kind: catalog.CmdSetImports, Actor: admin, SpacePath: "/src"},
		{Kind: catalog.CmdProposePeerLink, Actor: admin, SpacePath: "/src"},
		{Kind: catalog.CmdModifyPeerLink, Actor: admin, SpacePath: "/src"},
		{Kind: catalog.CmdReviewPeerLink, Actor: admin, SpacePath: "/src"},
		{Kind: catalog.CmdRevokePeerLink, Actor: admin, SpacePath: "/src"},
		{Kind: catalog.CmdMoveEntity, Actor: admin, SpacePath: "/src"},
		{Kind: catalog.CmdUpdateEntitySettings, Actor: admin, SpacePath: "/src"},
	}
	for _, req := range reqs {
		resp := fix.runCommand(t, req)
		if resp.Accepted {
			t.Fatalf("%s with missing payload accepted", req.Kind)
		}
		if resp.ErrorCode != "INVALID_INPUT" {
			t.Fatalf("%s missing payload error = %q, want INVALID_INPUT", req.Kind, resp.ErrorCode)
		}
	}
	if after := len(fix.inv.appendedSnapshot()); after != before {
		t.Fatalf("rejected commands emitted journal batches: before=%d after=%d", before, after)
	}
}

func TestActorV2_Adversarial(t *testing.T) {
	t.Run("ce07_stale_version_approval_rejected_under_concurrency", func(t *testing.T) {
		fix := newCatalogFixture(t)
		admin := catalogAdmin()
		writer := catalogUser("user:writer")
		srcOwner := catalogUser("user:src-owner")
		tgtOwner := catalogUser("user:tgt-owner")
		for _, path := range []string{"/src", "/tgt"} {
			v2RequireAccepted(t, fix, catalog.CatalogCommandReq{Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: path})
		}
		for _, req := range []catalog.CatalogCommandReq{
			{Kind: catalog.CmdGrantPermission, Actor: admin, SpacePath: "/src", SubjectID: writer.IdentityID, PermMask: domain.PermRead | domain.PermWrite},
			{Kind: catalog.CmdGrantPermission, Actor: admin, SpacePath: "/src", SubjectID: srcOwner.IdentityID, PermMask: domain.PermAll},
			{Kind: catalog.CmdGrantPermission, Actor: admin, SpacePath: "/tgt", SubjectID: tgtOwner.IdentityID, PermMask: domain.PermAll},
			{Kind: catalog.CmdGrantPermission, Actor: admin, SpacePath: "/tgt", SubjectID: writer.IdentityID, PermMask: domain.PermRead},
		} {
			v2RequireAccepted(t, fix, req)
		}
		v2SyncFootprint(t, fix, "/src", v2SeedSpaceState(t, "/src", map[string]string{"claim:1": "p1"}))
		v2SyncFootprint(t, fix, "/tgt", v2SeedSpaceState(t, "/tgt", map[string]string{"claim:tgt": "p_tgt"}))
		v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
			Kind: catalog.CmdUpdateEntitySettings, Actor: admin, SpacePath: "/tgt",
			EntitySettingsReq: &domain.UpdateEntitySettingsReq{
				EntityID: "entity:tgt", Visibility: domain.VisibilityPublic, AutoAcceptLinks: v2BoolPtr(false),
			},
		})
		v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
			Kind: catalog.CmdProposePeerLink, Actor: writer,
			ProposePeerLinkReq: &domain.ProposePeerLinkReq{
				LinkID: "link:race", SourceSpacePath: "/src", SourceEntityID: "entity:src",
				TargetSpacePath: "/tgt", TargetEntityID: "entity:tgt", Predicate: "p1",
				EvidenceOriginSpace: "/src", EvidenceClaimID: "claim:1",
			},
		})
		v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
			Kind: catalog.CmdReviewPeerLink, Actor: srcOwner,
			ReviewPeerLinkReq: &domain.ReviewPeerLinkReq{
				LinkID: "link:race", Side: domain.PeerReviewSource, ExpectedVersion: 1, Approve: true, Comment: "approved",
			},
		})

		invoker, _ := relay.NewTurnLockedInvoker(fix.inv)
		ctx := context.Background()
		modifyPayload, _ := json.Marshal(catalog.CatalogCommandReq{
			Kind: catalog.CmdModifyPeerLink, Actor: srcOwner,
			ModifyPeerLinkReq: &domain.ModifyPeerLinkReq{
				LinkID: "link:race", Predicate: "p1", EvidenceOriginSpace: "/src", EvidenceClaimID: "claim:1",
			},
		})
		reviewPayload, _ := json.Marshal(catalog.CatalogCommandReq{
			Kind: catalog.CmdReviewPeerLink, Actor: tgtOwner,
			ReviewPeerLinkReq: &domain.ReviewPeerLinkReq{
				LinkID: "link:race", Side: domain.PeerReviewTarget, ExpectedVersion: 1, Approve: true, Comment: "approved",
			},
		})

		var wg sync.WaitGroup
		var modifyResp, reviewResp catalog.CatalogCommandResp
		var modifyErr, reviewErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			raw, err := invoker.InvokeActor(ctx, "SpaceCatalogActor", "global", "ApplyCatalogCommand", modifyPayload)
			modifyErr = err
			if err == nil {
				modifyErr = json.Unmarshal(raw, &modifyResp)
			}
		}()
		go func() {
			defer wg.Done()
			raw, err := invoker.InvokeActor(ctx, "SpaceCatalogActor", "global", "ApplyCatalogCommand", reviewPayload)
			reviewErr = err
			if err == nil {
				reviewErr = json.Unmarshal(raw, &reviewResp)
			}
		}()
		wg.Wait()
		if modifyErr != nil || reviewErr != nil {
			t.Fatalf("concurrent invoke errors: modify=%v review=%v", modifyErr, reviewErr)
		}
		if !modifyResp.Accepted {
			t.Fatalf("modify rejected: %+v", modifyResp)
		}
		if !reviewResp.Accepted && reviewResp.ErrorCode != "STALE_LINK_VERSION" {
			t.Fatalf("stale review error = %q, want STALE_LINK_VERSION", reviewResp.ErrorCode)
		}
		final := v2Snapshot(t, fix)
		if got := final.PeerLinks["link:race"]; got.Version != 2 || got.Status != domain.PeerLinkPendingTarget {
			t.Fatalf("final race link = %+v, want PENDING_TARGET v2", got)
		}

		// Deterministic stale approval after version bump must be rejected.
		stale := fix.runCommand(t, catalog.CatalogCommandReq{
			Kind: catalog.CmdReviewPeerLink, Actor: tgtOwner,
			ReviewPeerLinkReq: &domain.ReviewPeerLinkReq{
				LinkID: "link:race", Side: domain.PeerReviewTarget, ExpectedVersion: 1, Approve: true, Comment: "approved",
			},
		})
		if stale.Accepted || stale.ErrorCode != "STALE_LINK_VERSION" {
			t.Fatalf("stale review = %+v, want rejected STALE_LINK_VERSION", stale)
		}
	})

	t.Run("sync_footprint_out_of_order_never_clobbers_moved_owner", func(t *testing.T) {
		fix := newCatalogFixture(t)
		admin := catalogAdmin()
		for _, path := range []string{"/a", "/b"} {
			v2RequireAccepted(t, fix, catalog.CatalogCommandReq{Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: path})
		}
		stateA := v2SeedSpaceState(t, "/a", map[string]string{"claim:a": "p_a"})
		v2SyncFootprint(t, fix, "/a", stateA)
		v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
			Kind: catalog.CmdMoveEntity, Actor: admin,
			MoveEntityReq: &domain.MoveEntityReq{EntityID: "entity:src", FromSpacePath: "/a", ToSpacePath: "/b"},
		})
		// Late/out-of-order footprint sync from the old owner must not overwrite the move.
		v2SyncFootprint(t, fix, "/a", stateA)
		snap := v2Snapshot(t, fix)
		if got := snap.EntityRegistry["entity:src"].OwnerSpacePath; got != "/b" {
			t.Fatalf("entity owner after late sync = %q, want /b", got)
		}
		var sawOriginA bool
		for _, locator := range snap.EntityFactIndex["entity:src"] {
			if locator.OriginSpacePath == "/a" {
				sawOriginA = true
				break
			}
		}
		if !sawOriginA {
			t.Fatalf("entity fact locators lost /a origin: %+v", snap.EntityFactIndex["entity:src"])
		}
	})

	t.Run("bot_rejected_on_all_v2_governance_commands", func(t *testing.T) {
		fix := newCatalogFixture(t)
		admin := catalogAdmin()
		bot := catalogAgent("agent:bot")
		for _, path := range []string{"/src", "/tgt"} {
			v2RequireAccepted(t, fix, catalog.CatalogCommandReq{Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: path})
		}
		v2SyncFootprint(t, fix, "/src", v2SeedSpaceState(t, "/src", map[string]string{"claim:1": "p1"}))
		v2SyncFootprint(t, fix, "/tgt", v2SeedSpaceState(t, "/tgt", map[string]string{"claim:tgt": "p_tgt"}))

		reqs := []catalog.CatalogCommandReq{
			{Kind: catalog.CmdSetVisibility, Actor: bot, SpacePath: "/src", PackageVisibility: domain.VisibilityPublic, DefaultObjectVisibility: domain.VisibilityInternal},
			{Kind: catalog.CmdSetImports, Actor: bot, SpacePath: "/src", Imports: []domain.PackageImport{}},
			{Kind: catalog.CmdReviewPeerLink, Actor: bot, ReviewPeerLinkReq: &domain.ReviewPeerLinkReq{LinkID: "link:1", Side: domain.PeerReviewSource, ExpectedVersion: 1, Approve: true, Comment: "approved"}},
			{Kind: catalog.CmdRevokePeerLink, Actor: bot, RevokePeerLinkReq: &domain.RevokePeerLinkReq{LinkID: "link:1", Reason: "bot"}},
			{Kind: catalog.CmdMoveEntity, Actor: bot, MoveEntityReq: &domain.MoveEntityReq{EntityID: "entity:src", FromSpacePath: "/src", ToSpacePath: "/tgt"}},
			{Kind: catalog.CmdUpdateEntitySettings, Actor: bot, EntitySettingsReq: &domain.UpdateEntitySettingsReq{EntityID: "entity:src", Visibility: domain.VisibilityPublic}},
		}
		for _, req := range reqs {
			resp := fix.runCommand(t, req)
			if resp.Accepted {
				t.Fatalf("%s accepted for bot", req.Kind)
			}
			if resp.ErrorCode != "GOVERNANCE_HUMAN_ONLY" {
				t.Fatalf("%s bot error = %q, want GOVERNANCE_HUMAN_ONLY", req.Kind, resp.ErrorCode)
			}
		}
	})
}
