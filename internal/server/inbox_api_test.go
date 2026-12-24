package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const (
	inboxRoute         = "/api/v1/inbox"
	inboxSourceEntity  = "person:inbox-source"
	inboxTargetEntity  = "person:inbox-target"
	inboxBotEntity     = "person:inbox-bot-target"
	inboxPendingEntity = "person:inbox-pending"
	inboxHiddenEntity  = "person:inbox-vault"
	inboxEditorID      = "user:inbox-editor"
	inboxReviewerID    = "user:inbox-reviewer"
)

func newInboxAPI(t *testing.T, paths ...string) (*testAPI, collab.Store) {
	t.Helper()
	store, err := collab.OpenSQLiteStore(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	api := newStage6APIWithOptions(t, server.Options{CollabStore: store})
	stage6Setup(t, api, paths...)
	for _, path := range paths {
		grantTestPermission(t, api, adminHeaders(), path, inboxEditorID, int(domain.PermRead|domain.PermWrite))
	}
	return api, store
}

func queueInboxRevision(t *testing.T, api *testAPI, path, label, entity string) domain.PendingRevision {
	t.Helper()
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: inboxEditorID}
	return submitInboxMutation(t, api, path, label, entity, author, headersFor(author.Kind, author.IdentityID))
}

func queueInboxBotRevision(t *testing.T, api *testAPI, path string) domain.PendingRevision {
	t.Helper()
	admin := adminHeaders()
	grantTestPermission(t, api, admin, path, botPrincipal.OnBehalfOfUser, int(domain.PermRead|domain.PermWrite))
	v2Call(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin, map[string]any{
		"agent_id": botPrincipal.IdentityID, "max_perm": domain.PermRead | domain.PermWrite, "allowed_prefixes": []string{path},
	}, http.StatusOK)
	v2Call(t, api, http.MethodPut, "/api/v1/spaces/mode", admin,
		map[string]any{"space_path": path, "explicit_mode": domain.AgentModeReviewRequired}, http.StatusOK)
	return submitInboxMutation(t, api, path, "Bot entity edit", inboxBotEntity, botPrincipal, agentHeaders(botPrincipal.BatchID))
}

func submitInboxMutation(t *testing.T, api *testAPI, path, label, entity string, author protocol.CallerPrincipal, headers map[string]string) domain.PendingRevision {
	t.Helper()
	mutation := v2FactMutation(path, "obs-"+label, "claim-"+label, "flagged", domain.PolarityPositive, author, v2Person(entity, label))
	raw := v2Call(t, api, http.MethodPost, "/api/v1/spaces/mutations", headers, map[string]any{
		"space_path": path, "summary": label, "mutation": mutation,
	}, http.StatusAccepted)
	result := stage6Decode[space.ApplyMutationResp](t, raw)
	pending := result.Result.Pending
	if !result.Accepted || result.Result.Outcome != domain.OutcomeQueuedForReview || pending == nil || pending.ID == "" ||
		pending.Author != author || !slices.Equal(pending.TargetEntityIDs, []string{entity}) {
		t.Fatalf("fixture did not queue an entity-scoped revision for %+v: %s", author, raw)
	}
	return *pending
}

func seedInboxProposal(t *testing.T, store collab.Store, proposal collab.WikiProposal) {
	t.Helper()
	proposal.AuthorPrincipal = protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: inboxEditorID}
	if _, err := store.CreateWikiProposal(t.Context(), proposal); err != nil {
		t.Fatal(err)
	}
}

func seedInboxComment(t *testing.T, store collab.Store, target collab.CommentTarget, body string, resolved bool) collab.ReviewComment {
	t.Helper()
	comment := collab.ReviewComment{SpacePath: target.SpacePath, TargetKind: target.Kind, TargetID: target.ID,
		Body: body, AuthorPrincipal: adminPrincipal, Resolved: resolved}
	if resolved {
		comment.ResolvedBy = &adminPrincipal
	}
	got, err := store.CreateReviewComment(t.Context(), comment)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func inboxItems(t *testing.T, api *testAPI, caller map[string]string, filter url.Values) ([]server.InboxItem, []byte) {
	t.Helper()
	path := inboxRoute
	if encoded := filter.Encode(); encoded != "" {
		path += "?" + encoded
	}
	raw := v2Call(t, api, http.MethodGet, path, caller, nil, http.StatusOK)
	items := stage6Decode[server.InboxResp](t, raw).Items
	if items == nil {
		t.Fatalf("items must be an array: %s", raw)
	}
	return items, raw
}

func inboxCommentsPath(id string) string {
	return "/api/v1/spaces/pending/" + url.PathEscape(id) + "/comments"
}

func inboxCommentQuery(path string, kind collab.CommentTargetKind) string {
	q := url.Values{"space": {path}}
	if kind != "" {
		q.Set("target_kind", string(kind))
	}
	return "?" + q.Encode()
}

func requireInboxCount(t *testing.T, item server.InboxItem, want int) {
	t.Helper()
	if item.UnresolvedCommentCount == nil || *item.UnresolvedCommentCount != want {
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		t.Fatalf("want unresolved_comment_count=%d in %s", want, raw)
	}
}

func seedInboxPeerLinks(t *testing.T, api *testAPI) (domain.PeerLink, domain.PeerLink, domain.PeerLink) {
	t.Helper()
	admin := adminHeaders()
	editor := headersFor(protocol.PrincipalUser, inboxEditorID)
	source := domain.ProposePeerLinkReq{LinkID: "link-inbox-source", SourceSpacePath: "/a", SourceEntityID: inboxSourceEntity,
		TargetSpacePath: "/b", TargetEntityID: inboxTargetEntity, Predicate: "flagged", EvidenceOriginSpace: "/a", EvidenceClaimID: "claim-source"}
	v2Call(t, api, http.MethodPost, "/api/v1/links", editor, source, http.StatusCreated)
	review := source
	review.LinkID = "link-inbox-target"
	v2Call(t, api, http.MethodPost, "/api/v1/links", admin, review, http.StatusCreated)
	fresh, finished := source, source
	fresh.LinkID, finished.LinkID = "link-inbox-fresh", "link-inbox-finished"
	for _, req := range []domain.ProposePeerLinkReq{fresh, finished} {
		v2Call(t, api, http.MethodPost, "/api/v1/links", admin, req, http.StatusCreated)
	}
	// Move one target link through approval and modification, leaving another active.
	snapshot, _ := fetchCatalog(t, api, admin)
	for _, candidate := range []struct {
		id     string
		status domain.PeerLinkStatus
	}{
		{source.LinkID, domain.PeerLinkPendingSource}, {review.LinkID, domain.PeerLinkPendingTarget},
		{fresh.LinkID, domain.PeerLinkPendingTarget}, {finished.LinkID, domain.PeerLinkPendingTarget},
	} {
		if link := snapshot.Catalog.PeerLinks[candidate.id]; link.Status != candidate.status || link.Version == 0 {
			t.Fatalf("peer fixture %q: %+v, want %s", candidate.id, link, candidate.status)
		}
	}
	version := snapshot.Catalog.PeerLinks[review.LinkID].Version
	for _, id := range []string{review.LinkID, finished.LinkID} {
		v2Call(t, api, http.MethodPost, "/api/v1/links/"+id+"/review", admin, domain.ReviewPeerLinkReq{
			Side: domain.PeerReviewTarget, ExpectedVersion: snapshot.Catalog.PeerLinks[id].Version, Approve: true, Comment: "Accepted initial evidence",
		}, http.StatusOK)
	}
	v2ApplyMutation(t, api, admin, "/a", "Replacement evidence", domain.WriteMutation{
		Observations: []domain.Observation{spaceTestObservation("obs-replacement", "/a", "Replacement", adminPrincipal)},
		Claims:       []domain.Claim{spaceTestClaim("claim-replacement", "obs-replacement", "flagged", []string{inboxSourceEntity}, domain.PolarityPositive, adminPrincipal)},
	}, http.StatusOK)
	v2Call(t, api, http.MethodPost, "/api/v1/links/"+review.LinkID+"/modify", admin, domain.ModifyPeerLinkReq{
		Predicate: "flagged", EvidenceOriginSpace: "/a", EvidenceClaimID: "claim-replacement",
	}, http.StatusOK)
	snapshot, _ = fetchCatalog(t, api, admin)
	target := snapshot.Catalog.PeerLinks[review.LinkID]
	if target.Status != domain.PeerLinkPendingTarget || target.Version <= version {
		t.Fatalf("target re-review fixture: %+v", target)
	}
	if link := snapshot.Catalog.PeerLinks[finished.LinkID]; link.Status != domain.PeerLinkActive {
		t.Fatalf("finished link fixture is not active: %+v", link)
	}
	return snapshot.Catalog.PeerLinks[source.LinkID], snapshot.Catalog.PeerLinks[fresh.LinkID], target
}

func assertInboxLink(t *testing.T, item server.InboxItem, link domain.PeerLink, reviewSpace string, modification bool) {
	t.Helper()
	if item.SpacePath != reviewSpace || item.LinkID != link.LinkID || item.Version != link.Version || item.Predicate != link.Predicate ||
		item.IsModificationReview != modification || item.Source == nil || item.Target == nil || item.Source.Opaque || item.Target.Opaque ||
		item.Source.SpacePath != link.SourceSpacePath || item.Source.EntityID != link.SourceEntityID ||
		item.Target.SpacePath != link.TargetSpacePath || item.Target.EntityID != link.TargetEntityID {
		t.Fatalf("peer summary = %+v, want %s review in %s for %+v", item, item.Kind, reviewSpace, link)
	}
}

func assertInboxKinds(t *testing.T, items []server.InboxItem, want ...server.InboxKind) map[server.InboxKind]server.InboxItem {
	t.Helper()
	byKind := make(map[server.InboxKind]server.InboxItem, len(items))
	for _, item := range items {
		byKind[item.Kind] = item
	}
	if len(items) != len(want) || len(byKind) != len(want) {
		t.Fatalf("want kinds %v, got %+v", want, items)
	}
	for _, kind := range want {
		if _, ok := byKind[kind]; !ok {
			t.Fatalf("want kinds %v, got %+v", want, items)
		}
	}
	return byKind
}

type inboxItemKey struct {
	kind  server.InboxKind
	id    string
	space string // Pending revision IDs are local to a SpaceActor.
}

func inboxPendingKey(pending domain.PendingRevision) inboxItemKey {
	return inboxItemKey{kind: server.InboxSpacePending, id: pending.ID, space: pending.SpacePath}
}

func inboxKey(t *testing.T, item server.InboxItem) inboxItemKey {
	t.Helper()
	var id string
	switch item.Kind {
	case server.InboxPeerLinkSource, server.InboxPeerLinkTarget:
		id = item.LinkID
	case server.InboxSpacePending:
		if item.PendingID != "" && item.SpacePath != "" {
			return inboxItemKey{kind: item.Kind, id: item.PendingID, space: item.SpacePath}
		}
	case server.InboxWikiProposal:
		id = item.ProposalID
	}
	if id == "" {
		t.Fatalf("unexpected inbox item or missing ID: %+v", item)
	}
	return inboxItemKey{kind: item.Kind, id: id}
}

func assertInboxItemKeys(t *testing.T, items []server.InboxItem, want ...inboxItemKey) map[inboxItemKey]server.InboxItem {
	t.Helper()
	got := make(map[inboxItemKey]server.InboxItem, len(items))
	for _, item := range items {
		key := inboxKey(t, item)
		if _, exists := got[key]; exists {
			t.Fatalf("duplicate inbox item %v: %+v", key, items)
		}
		got[key] = item
	}
	if len(got) != len(want) {
		t.Fatalf("inbox items = %v, want keys %v", got, want)
	}
	for _, key := range want {
		if _, ok := got[key]; !ok {
			t.Fatalf("missing inbox item %v in %v", key, got)
		}
	}
	return got
}

func TestInbox_AggregatesAll4PendingKindsAndFiltersBySpaceAndEntity(t *testing.T) {
	t.Parallel()
	api, store := newInboxAPI(t, "/a", "/a-more", "/b", "/vault")
	admin := adminHeaders()
	grantTestPermission(t, api, admin, "/vault", adminPrincipal.IdentityID, int(domain.PermAll))
	setTestVaultFence(t, api, admin, "/vault", true)
	for _, path := range []string{"/a", "/a-more", "/b"} {
		grantTestPermission(t, api, admin, path, inboxReviewerID, int(domain.PermAll))
	}
	reviewer := headersFor(protocol.PrincipalUser, inboxReviewerID)
	stage6Flag(t, api, "/a", "source", inboxSourceEntity, domain.PolarityPositive)
	stage6Flag(t, api, "/b", "target", inboxTargetEntity, domain.PolarityPositive)
	stage6Public(t, api, "/a", inboxSourceEntity)
	stage6Public(t, api, "/b", inboxTargetEntity)
	source, fresh, modified := seedInboxPeerLinks(t, api)
	pending := queueInboxRevision(t, api, "/a", "pending entity edit", inboxPendingEntity)
	bot := queueInboxBotRevision(t, api, "/a")
	sibling := queueInboxRevision(t, api, "/a-more", "sibling space edit", "person:inbox-sibling")
	seedInboxComment(t, store, collab.CommentTarget{Kind: collab.CommentTargetSpacePending, ID: pending.ID, SpacePath: "/a"}, "Check the new entity", false)
	botThread := collab.CommentTarget{Kind: collab.CommentTargetSpacePending, ID: bot.ID, SpacePath: "/a"}
	seedInboxComment(t, store, botThread, "Check the Bot evidence", false)
	seedInboxComment(t, store, botThread, "Check the Bot attribution", false)
	seedInboxComment(t, store, botThread, "Reviewed the Bot summary", true)
	wiki := seedInboxRedactionFixture(t, api, store, reviewer)
	for _, row := range []collab.WikiProposal{
		{ProposalID: "wiki-inbox-approved", EntityID: inboxTargetEntity, Status: collab.ProposalApproved, ReviewedBy: &adminPrincipal},
		{ProposalID: "wiki-inbox-rejected", EntityID: inboxTargetEntity, Status: collab.ProposalRejected, ReviewedBy: &adminPrincipal},
	} {
		seedInboxProposal(t, store, row)
	}

	sourceKey := inboxItemKey{kind: server.InboxPeerLinkSource, id: source.LinkID}
	freshKey := inboxItemKey{kind: server.InboxPeerLinkTarget, id: fresh.LinkID}
	modifiedKey := inboxItemKey{kind: server.InboxPeerLinkTarget, id: modified.LinkID}
	pendingKey := inboxPendingKey(pending)
	botKey := inboxPendingKey(bot)
	siblingKey := inboxPendingKey(sibling)
	wikiKey := inboxItemKey{kind: server.InboxWikiProposal, id: wiki.proposalID}
	items, raw := inboxItems(t, api, reviewer, nil)
	byKey := assertInboxItemKeys(t, items, sourceKey, freshKey, modifiedKey, pendingKey, botKey, siblingKey, wikiKey)
	assertInboxLink(t, byKey[sourceKey], source, "/a", false)
	assertInboxLink(t, byKey[freshKey], fresh, "/b", false)
	assertInboxLink(t, byKey[modifiedKey], modified, "/b", true)
	assertInboxPending(t, byKey[pendingKey], pending, 1)
	assertInboxPending(t, byKey[botKey], bot, 2)
	assertInboxPending(t, byKey[siblingKey], sibling, 0)
	assertInboxWikiRedaction(t, byKey[wikiKey], raw, wiki)

	for _, tc := range []struct {
		name  string
		query url.Values
		keys  []inboxItemKey
	}{
		{"exact source space", url.Values{"space": {"/a"}}, []inboxItemKey{sourceKey, pendingKey, botKey}},
		{"prefix sibling space", url.Values{"space": {"/a-more"}}, []inboxItemKey{siblingKey}},
		{"target space", url.Values{"space": {"/b"}}, []inboxItemKey{freshKey, modifiedKey, wikiKey}},
		{"human target entity", url.Values{"entity_id": {inboxPendingEntity}}, []inboxItemKey{pendingKey}},
		{"Bot target entity", url.Values{"entity_id": {inboxBotEntity}}, []inboxItemKey{botKey}},
		{"link target and wiki owner entity", url.Values{"entity_id": {inboxTargetEntity}}, []inboxItemKey{sourceKey, freshKey, modifiedKey, wikiKey}},
		{"partial entity ID", url.Values{"entity_id": {"person:inbox"}}, nil},
		{"combined filters", url.Values{"space": {"/b"}, "entity_id": {inboxTargetEntity}, "kind": {string(server.InboxWikiProposal)}}, []inboxItemKey{wikiKey}},
		{"filters intersect", url.Values{"space": {"/a"}, "entity_id": {inboxPendingEntity}, "kind": {string(server.InboxWikiProposal)}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, _ := inboxItems(t, api, reviewer, tc.query)
			assertInboxItemKeys(t, items, tc.keys...)
		})
	}
}

func assertInboxPending(t *testing.T, item server.InboxItem, pending domain.PendingRevision, count int) {
	t.Helper()
	if item.PendingID != pending.ID || item.SpacePath != pending.SpacePath || !slices.Equal(item.TargetEntityIDs, pending.TargetEntityIDs) {
		t.Fatalf("space pending summary: %+v, want ID %s in %s with targets %v", item, pending.ID, pending.SpacePath, pending.TargetEntityIDs)
	}
	requireInboxCount(t, item, count)
}

const inboxWikiPredicate = "inbox_related"

type inboxWikiExpectation struct {
	proposalID string
	adds       []collab.PendingLedgerAddSpec
	retracts   []collab.RetractLinkSpec
	hidden     []string
}

func seedInboxRedactionFixture(t *testing.T, api *testAPI, store collab.Store, reviewer map[string]string) inboxWikiExpectation {
	t.Helper()
	const retiredObs = "obs-inbox-retired"
	const pred = inboxWikiPredicate
	route := wikiAPI + url.PathEscape(inboxTargetEntity)
	version, retracts := publishInboxWikiBase(t, api, route)
	v2ApplyMutation(t, api, adminHeaders(), "/b", "Evidence for a proposed edit", domain.WriteMutation{
		Observations: []domain.Observation{spaceTestObservation(retiredObs, "/b", "Source later withdrawn", adminPrincipal)},
	}, http.StatusOK)
	proposed := fmt.Sprintf("[[!rel:%s->%s@obs:%s]] [[!rel:%s->%s@obs:obs-target]] [[!claim:%s(self,%s)@obs:obs-target]] [[!claim:%s(self,%s)@obs:obs-target]]",
		pred, inboxSourceEntity, retiredObs, pred, inboxHiddenEntity, pred, inboxSourceEntity, pred, inboxHiddenEntity)
	req := server.WikiPutReq{BaseVersion: version, ContentMarkdown: proposed, Summary: "Review Wiki evidence", RetractLinks: retracts}
	editor := headersFor(protocol.PrincipalUser, inboxEditorID)
	result := stage6Decode[server.WikiPutResp](t, v2Call(t, api, http.MethodPut, route, editor, req, http.StatusAccepted))
	if result.Proposal == nil || result.Proposal.ProposalID == "" || result.Proposal.Status != collab.ProposalPending {
		t.Fatalf("Wiki edit was not queued: %+v", result)
	}
	stored, err := store.GetWikiProposal(t.Context(), result.Proposal.ProposalID)
	if err != nil || !slices.Equal(stored.RetractLinks, retracts) {
		t.Fatalf("Wiki proposal was not persisted with its retractions: %+v (error: %v)", stored, err)
	}

	visibleRelation := collab.PendingLedgerAddSpec{Kind: collab.PrimitiveRelation, Predicate: pred, Direction: collab.DirectionOutgoing, EntityID: inboxSourceEntity, Negative: true, ObservationID: retiredObs}
	visibleClaim := inboxWikiClaimAdd(inboxSourceEntity)
	hiddenRelation := visibleRelation
	hiddenRelation.EntityID, hiddenRelation.ObservationID = inboxHiddenEntity, "obs-target"
	wantBefore := []collab.PendingLedgerAddSpec{visibleRelation, hiddenRelation, visibleClaim, inboxWikiClaimAdd(inboxHiddenEntity)}
	if !reflect.DeepEqual(stored.PendingLedgerAdds, wantBefore) {
		t.Fatalf("unexpected persisted proposal additions: %+v, want %+v", stored.PendingLedgerAdds, wantBefore)
	}
	assertInboxWikiVisibilityBeforeChange(t, api, reviewer, stored)

	moveInboxEntityToVault(t, api, inboxHiddenEntity, "/a")
	stage6Retract(t, api, "/b", domain.TargetObservation, retiredObs)
	target := collab.CommentTarget{Kind: collab.CommentTargetWikiProposal, ID: stored.ProposalID, SpacePath: "/b"}
	seedInboxComment(t, store, target, "Check the citation", false)
	seedInboxComment(t, store, target, "Clarify the description", false)
	seedInboxComment(t, store, target, "Already corrected", true)
	visibleRelation.ObservationID = ""
	return inboxWikiExpectation{proposalID: stored.ProposalID,
		adds: []collab.PendingLedgerAddSpec{visibleRelation, visibleClaim}, retracts: []collab.RetractLinkSpec{retracts[0], retracts[2]},
		hidden: []string{inboxHiddenEntity, retiredObs, retracts[1].LinkID, retracts[3].ClaimID, retracts[1].Reason, retracts[3].Reason, "/vault"},
	}
}

func publishInboxWikiBase(t *testing.T, api *testAPI, route string) (uint64, []collab.RetractLinkSpec) {
	t.Helper()
	admin := adminHeaders()
	roles := []domain.RoleDef{{Name: "from", EntityKind: "person"}, {Name: "to", EntityKind: "person"}}
	v2ApplyMutation(t, api, admin, "/", "Wiki inbox relation predicate", domain.WriteMutation{Terms: []domain.TermDef{
		spaceTerm(inboxWikiPredicate, domain.TermPredicate, roles, false),
	}}, http.StatusOK)
	stage6Flag(t, api, "/a", "later-private", inboxHiddenEntity, domain.PolarityPositive)
	for _, entity := range []string{inboxSourceEntity, inboxHiddenEntity} {
		v2Call(t, api, http.MethodPut, "/api/v1/entities/"+url.PathEscape(entity)+"/settings", admin,
			map[string]any{"space_path": "/a", "visibility": "PUBLIC", "auto_accept_links": true}, http.StatusOK)
	}
	const pred = inboxWikiPredicate
	markdown := fmt.Sprintf("[[rel:%s->%s]] [[rel:%s->%s]] [[claim:%s(self,%s)]] [[claim:%s(self,%s)]]",
		pred, inboxSourceEntity, pred, inboxHiddenEntity, pred, inboxSourceEntity, pred, inboxHiddenEntity)
	base := stage6Decode[server.WikiPutResp](t, v2Call(t, api, http.MethodPut, route, admin,
		server.WikiPutReq{ContentMarkdown: markdown}, http.StatusOK)).Document
	if base == nil || base.Version != 1 {
		t.Fatalf("Wiki base was not published: %+v", base)
	}
	bindings := wikiBindings(t, base.ContentMarkdown)
	if len(bindings) != 4 || bindings[0].LinkID == "" || bindings[1].LinkID == "" || bindings[2].ClaimID == "" || bindings[3].ClaimID == "" {
		t.Fatalf("Wiki base lacks the peer links and claims required for the proposal: %+v", bindings)
	}
	return base.Version, []collab.RetractLinkSpec{
		{Kind: collab.RetractPeerLink, LinkID: bindings[0].LinkID, Reason: "Retire the public peer link"},
		{Kind: collab.RetractPeerLink, LinkID: bindings[1].LinkID, Reason: "Confidential peer link retraction"},
		{Kind: collab.RetractClaim, ClaimID: bindings[2].ClaimID, Reason: "Superseded public evidence"},
		{Kind: collab.RetractClaim, ClaimID: bindings[3].ClaimID, Reason: "Confidential claim retraction"},
	}
}

func assertInboxWikiVisibilityBeforeChange(t *testing.T, api *testAPI, reviewer map[string]string, stored collab.WikiProposal) {
	t.Helper()
	query := url.Values{"entity_id": {stored.EntityID}, "status": {string(collab.ProposalPending)}}
	raw := v2Call(t, api, http.MethodGet, wikiAPI+"proposals?"+query.Encode(), reviewer, nil, http.StatusOK)
	rows := stage6Decode[server.WikiProposalsResp](t, raw).Proposals
	if len(rows) != 1 || rows[0].ProposalID != stored.ProposalID || !slices.Equal(rows[0].RetractLinks, stored.RetractLinks) ||
		!reflect.DeepEqual(rows[0].PendingLedgerAdds, stored.PendingLedgerAdds) {
		t.Fatalf("all proposal references should be visible before the visibility changes: %s", raw)
	}
}

func moveInboxEntityToVault(t *testing.T, api *testAPI, entity, from string) {
	t.Helper()
	v2Call(t, api, http.MethodPost, "/api/v1/entities/move", adminHeaders(), map[string]any{
		"entity_id": entity, "from_space_path": from, "to_space_path": "/vault", "new_visibility": "PRIVATE",
	}, http.StatusOK)
	waitEventsOutboxDrained(t, api)
}

func inboxWikiClaimAdd(entity string) collab.PendingLedgerAddSpec {
	return collab.PendingLedgerAddSpec{Kind: collab.PrimitiveClaim, Predicate: inboxWikiPredicate, Negative: true, ObservationID: "obs-target",
		Args: []collab.PrimitiveArg{{Kind: collab.PrimitiveArgSelf, Value: "self"}, {Kind: collab.PrimitiveArgEntity, Value: entity}}}
}

func assertInboxWikiRedaction(t *testing.T, item server.InboxItem, raw []byte, want inboxWikiExpectation) {
	t.Helper()
	if item.ProposalID != want.proposalID || item.SpacePath != "/b" || item.EntityID != inboxTargetEntity {
		t.Fatalf("wiki proposal summary: %+v", item)
	}
	requireInboxCount(t, item, 2)
	if !reflect.DeepEqual(item.PendingLedgerAdds, want.adds) || !slices.Equal(item.RetractLinks, want.retracts) {
		t.Fatalf("wiki proposal did not preserve exactly the visible structured edits: %s", raw)
	}
	stage6NoLeak(t, raw, want.hidden...)
}

func TestComments_ReplyResolveAndReopen_HappyPath(t *testing.T) {
	t.Parallel()
	api, store := newInboxAPI(t, "/research")
	stage6Flag(t, api, "/research", "source", inboxSourceEntity, domain.PolarityPositive)
	pending := queueInboxRevision(t, api, "/research", "Review finding", inboxPendingEntity)
	proposal := collab.WikiProposal{ProposalID: "wiki-review-thread", EntityID: inboxSourceEntity}
	seedInboxProposal(t, store, proposal)
	for _, tc := range []struct {
		id        string
		kind      collab.CommentTargetKind
		inboxKind server.InboxKind
	}{
		{pending.ID, collab.CommentTargetSpacePending, server.InboxSpacePending},
		{proposal.ProposalID, collab.CommentTargetWikiProposal, server.InboxWikiProposal},
	} {
		t.Run(string(tc.kind), func(t *testing.T) { assertInboxCommentLifecycle(t, api, tc.id, tc.kind, tc.inboxKind) })
	}
}

func assertInboxCommentLifecycle(t *testing.T, api *testAPI, id string, kind collab.CommentTargetKind, inboxKind server.InboxKind) {
	t.Helper()
	const path = "/research"
	route := inboxCommentsPath(id)
	read := route + inboxCommentQuery(path, kind)
	admin := adminHeaders()
	editor := headersFor(protocol.PrincipalUser, inboxEditorID)
	checkCount := func(want int) {
		t.Helper()
		items, _ := inboxItems(t, api, admin, url.Values{"space": {path}, "kind": {string(inboxKind)}})
		requireInboxCount(t, assertInboxKinds(t, items, inboxKind)[inboxKind], want)
	}
	before := v2Call(t, api, http.MethodGet, read, editor, nil, http.StatusOK)
	if empty := stage6Decode[server.CommentsResp](t, before).Comments; empty == nil || len(empty) != 0 {
		t.Fatalf("new thread must be an empty array: %s", before)
	}
	checkCount(0)
	rootReq := server.CommentAddReq{SpacePath: path, TargetKind: kind, AnchorRef: "h2:引用", Body: "O'Brien: 请核对原文。"}
	// Exercise defaulting on writes, but still require the canonical kind in responses.
	if kind == collab.CommentTargetSpacePending {
		rootReq.TargetKind = ""
	}
	root := postInboxComment(t, api, route, editor, rootReq, kind)
	replyReq := server.CommentAddReq{SpacePath: path, TargetKind: rootReq.TargetKind, ParentCommentID: root.CommentID, Body: "Checked the quotation"}
	reply := postInboxComment(t, api, route, admin, replyReq, kind)
	if reply.CommentID == root.CommentID {
		t.Fatal("root and reply have the same ID")
	}
	checkCount(2)
	resolveRoute := route + "/" + url.PathEscape(root.CommentID) + "/resolve"
	for _, tc := range []struct {
		resolved bool
		count    int
	}{{true, 1}, {false, 2}} {
		body := server.CommentResolveReq{SpacePath: path, TargetKind: rootReq.TargetKind, Resolved: tc.resolved}
		requestJSON, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		assertInboxResolvedJSON(t, requestJSON, tc.resolved)
		raw := v2Call(t, api, http.MethodPost, resolveRoute, admin, body, http.StatusOK)
		root.Resolved, root.ResolvedBy = tc.resolved, nil
		if tc.resolved {
			root.ResolvedBy = &adminPrincipal
		}
		assertInboxResolvedJSON(t, raw, tc.resolved)
		if got := stage6Decode[collab.ReviewComment](t, raw); !reflect.DeepEqual(got, root) {
			t.Fatalf("updated root: got %+v, want %+v", got, root)
		}
		listed := v2Call(t, api, http.MethodGet, read, editor, nil, http.StatusOK)
		if got := stage6Decode[server.CommentsResp](t, listed).Comments; !reflect.DeepEqual(got, []collab.ReviewComment{root, reply}) {
			t.Fatalf("listed thread: %s", listed)
		}
		checkCount(tc.count)
	}
}

func postInboxComment(t *testing.T, api *testAPI, route string, caller map[string]string, body server.CommentAddReq, kind collab.CommentTargetKind) collab.ReviewComment {
	t.Helper()
	raw := v2Call(t, api, http.MethodPost, route, caller, body, http.StatusCreated)
	assertInboxResolvedJSON(t, raw, false)
	got := stage6Decode[collab.ReviewComment](t, raw)
	if got.CommentID == "" || got.CreatedAt.IsZero() || got.SpacePath != body.SpacePath || got.TargetKind != kind ||
		inboxCommentsPath(got.TargetID) != route || got.ParentCommentID != body.ParentCommentID || got.AnchorRef != body.AnchorRef ||
		got.Body != body.Body || got.AuthorPrincipal != (protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: caller[server.HeaderIdentityID]}) || got.ResolvedBy != nil {
		t.Fatalf("created comment does not match the request and caller: %s", raw)
	}
	return got
}

func assertInboxResolvedJSON(t *testing.T, raw []byte, resolved bool) {
	t.Helper()
	members := stage6Decode[map[string]json.RawMessage](t, raw)
	if got := string(members["resolved"]); got != fmt.Sprint(resolved) {
		t.Fatalf("want explicit resolved=%t, got %s", resolved, raw)
	}
}

func TestComments_BlankBodyOrMissingSpace_Returns400(t *testing.T) {
	t.Parallel()
	api, store := newInboxAPI(t, "/research")
	pending := queueInboxRevision(t, api, "/research", "review fixture", inboxPendingEntity)
	route := inboxCommentsPath(pending.ID)
	good := server.CommentAddReq{SpacePath: "/research", Body: "Check the source"}
	blank := good
	blank.Body = " \t\n"
	invalidKind := good
	invalidKind.TargetKind = "UNKNOWN"
	for _, tc := range []struct {
		name, method, query string
		body                any
	}{
		{"blank body", http.MethodPost, "", blank},
		{"missing space in body", http.MethodPost, "", map[string]string{"body": good.Body}},
		{"unknown kind in body", http.MethodPost, "", invalidKind},
		{"missing space in query", http.MethodGet, "", nil},
		{"unknown kind in query", http.MethodGet, inboxCommentQuery(good.SpacePath, "UNKNOWN"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v2Call(t, api, tc.method, route+tc.query, adminHeaders(), tc.body, http.StatusBadRequest)
		})
	}
	target := collab.CommentTarget{Kind: collab.CommentTargetSpacePending, ID: pending.ID, SpacePath: good.SpacePath}
	comments, err := store.ListReviewComments(t.Context(), target)
	if err != nil || len(comments) != 0 {
		t.Fatalf("invalid requests wrote comments: %+v (error: %v)", comments, err)
	}
}

func TestInbox_LimitClampedOrInvalid_Returns400(t *testing.T) {
	t.Parallel()
	base, err := collab.OpenSQLiteStore(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := base.Close(); err != nil {
			t.Error(err)
		}
	})
	counting := &inboxCountingStore{Store: base}
	api := newInboxAPIWithStore(t, counting, "/research")
	stage6Flag(t, api, "/research", "source", inboxSourceEntity, domain.PolarityPositive)
	pending := queueInboxRevision(t, api, "/research", "Review mixed inbox limits", inboxPendingEntity)
	eligible := map[inboxItemKey]bool{inboxPendingKey(pending): true}
	for i := range 201 {
		id := fmt.Sprintf("proposal-%03d", i)
		seedInboxProposal(t, counting, collab.WikiProposal{ProposalID: id, EntityID: inboxSourceEntity})
		eligible[inboxItemKey{kind: server.InboxWikiProposal, id: id}] = true
	}
	admin := adminHeaders()
	for _, limit := range []string{"-1", "not-a-number"} {
		t.Run("invalid_"+limit, func(t *testing.T) {
			v2Call(t, api, http.MethodGet, inboxRoute+"?limit="+url.QueryEscape(limit), admin, nil, http.StatusBadRequest)
		})
	}
	for _, tc := range []struct {
		limit string
		want  int
	}{
		{"", 50}, {"1", 1}, {"200", 200}, {"201", 200}, {"10000", 200},
	} {
		t.Run(fmt.Sprintf("limit_%s", tc.limit), func(t *testing.T) {
			counting.reset()
			query := url.Values{}
			if tc.limit != "" {
				query.Set("limit", tc.limit)
			}
			items, _ := inboxItems(t, api, admin, query)
			if len(items) != tc.want {
				t.Fatalf("limit %q returned %d items, want %d", tc.limit, len(items), tc.want)
			}
			seen := make(map[inboxItemKey]bool, len(items))
			for _, item := range items {
				key := inboxKey(t, item)
				if item.SpacePath != "/research" || !eligible[key] || seen[key] {
					t.Fatalf("unexpected or duplicate item: %+v", item)
				}
				seen[key] = true
			}
			got := counting.snapshot()
			if got.listProposalsCalls != 0 {
				t.Fatalf("limit %q issued a global proposal scan: %+v", tc.limit, got)
			}
			if got.getProposalCalls != len(items)-1 {
				t.Fatalf("limit %q hydrated %d wiki bodies for %d items: %+v", tc.limit, got.getProposalCalls, len(items), got)
			}
			if got.countUnresolvedCalls != len(items) {
				t.Fatalf("limit %q counted comments for %d items, want %d: %+v", tc.limit, got.countUnresolvedCalls, len(items), got)
			}
			if tc.want == 1 && got.getProposalCalls != 0 {
				t.Fatalf("limit=1 page filled by SPACE_PENDING still read a Wiki body: %+v", got)
			}
		})
	}
}

func TestInboxComments_Adversarial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"read without governance and vault fence", inboxNoGovernanceOrVaultLeak},
		{"vault thread inaccessible to non-reader", inboxVaultCommentsDenied},
		{"moved Wiki thread follows the vault fence", inboxVaultWikiCommentsDenied},
		{"archived and nonexistent spaces silently skipped", inboxInactiveSpacesSkipped},
	} {
		t.Run(tc.name, tc.run)
	}
}

func seedInboxVault(t *testing.T) (*testAPI, collab.Store, domain.PendingRevision, map[string]string) {
	t.Helper()
	api, store := newInboxAPI(t, "/public", "/vault")
	admin := adminHeaders()
	grantTestPermission(t, api, admin, "/vault", adminPrincipal.IdentityID, int(domain.PermAll))
	setTestVaultFence(t, api, admin, "/vault", true)
	// Inherited read is intact for /public but stopped by the vault fence.
	grantTestPermission(t, api, admin, "/", "user:bob", int(domain.PermRead))
	pending := queueInboxRevision(t, api, "/vault", "Private pending revision", inboxHiddenEntity)
	return api, store, pending, headersFor(protocol.PrincipalUser, "user:bob")
}

func inboxNoGovernanceOrVaultLeak(t *testing.T) {
	t.Helper()
	api, store, private, bob := seedInboxVault(t)
	public := queueInboxRevision(t, api, "/public", "Public pending revision", inboxPendingEntity)
	publicKey := inboxPendingKey(public)
	publicWiki, privateWiki, source, target := seedInboxVaultQueues(t, api, store)
	admin := adminHeaders()
	grantTestPermission(t, api, admin, "/public", inboxReviewerID, int(domain.PermAll))
	reviewer := headersFor(protocol.PrincipalUser, inboxReviewerID)

	// Positive control: the vault queues are all real and visible to their governor.
	items, _ := inboxItems(t, api, admin, nil)
	assertInboxItemKeys(t, items, publicKey, publicWiki, privateWiki, source, target, inboxPendingKey(private))
	for _, tc := range []struct {
		name   string
		caller map[string]string
		filter url.Values
		want   []inboxItemKey
	}{
		{"read only, all spaces", bob, nil, nil},
		{"read only, public filter", bob, url.Values{"space": {"/public"}}, nil},
		{"read only, vault filter", bob, url.Values{"space": {"/vault"}}, nil},
		{"mixed grants, all spaces", reviewer, nil, []inboxItemKey{publicKey, publicWiki}},
		{"mixed grants, vault filter", reviewer, url.Values{"space": {"/vault"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, raw := inboxItems(t, api, tc.caller, tc.filter)
			assertInboxItemKeys(t, items, tc.want...)
			stage6NoLeak(t, raw, "/vault", private.Summary, privateWiki.id, source.id, target.id, inboxHiddenEntity)
		})
	}
}

func seedInboxVaultQueues(t *testing.T, api *testAPI, store collab.Store) (publicWiki, privateWiki, sourceKey, targetKey inboxItemKey) {
	t.Helper()
	admin := adminHeaders()
	stage6Flag(t, api, "/public", "public-peer", inboxSourceEntity, domain.PolarityPositive)
	stage6Flag(t, api, "/vault", "private-peer", inboxHiddenEntity, domain.PolarityPositive)
	stage6Public(t, api, "/public", inboxSourceEntity)
	// The target can be referenced across directories by the admin, while the fence still requires an explicit read grant.
	stage6Public(t, api, "/vault", inboxHiddenEntity)
	public := collab.WikiProposal{ProposalID: "public-wiki-review", EntityID: inboxSourceEntity}
	private := collab.WikiProposal{ProposalID: "vault-wiki-review", EntityID: inboxHiddenEntity}
	seedInboxProposal(t, store, public)
	seedInboxProposal(t, store, private)
	source := domain.ProposePeerLinkReq{LinkID: "vault-source-review", SourceSpacePath: "/vault", SourceEntityID: inboxHiddenEntity,
		TargetSpacePath: "/public", TargetEntityID: inboxSourceEntity, Predicate: "flagged", EvidenceOriginSpace: "/vault", EvidenceClaimID: "claim-private-peer"}
	target := domain.ProposePeerLinkReq{LinkID: "vault-target-review", SourceSpacePath: "/public", SourceEntityID: inboxSourceEntity,
		TargetSpacePath: "/vault", TargetEntityID: inboxHiddenEntity, Predicate: "flagged", EvidenceOriginSpace: "/public", EvidenceClaimID: "claim-public-peer"}
	v2Call(t, api, http.MethodPost, "/api/v1/links", headersFor(protocol.PrincipalUser, inboxEditorID), source, http.StatusCreated)
	v2Call(t, api, http.MethodPost, "/api/v1/links", admin, target, http.StatusCreated)
	snapshot, _ := fetchCatalog(t, api, admin)
	if snapshot.Catalog.PeerLinks[source.LinkID].Status != domain.PeerLinkPendingSource || snapshot.Catalog.PeerLinks[target.LinkID].Status != domain.PeerLinkPendingTarget {
		t.Fatalf("vault peer requests did not enter their review queues: %+v", snapshot.Catalog.PeerLinks)
	}
	return inboxItemKey{kind: server.InboxWikiProposal, id: public.ProposalID}, inboxItemKey{kind: server.InboxWikiProposal, id: private.ProposalID},
		inboxItemKey{kind: server.InboxPeerLinkSource, id: source.LinkID}, inboxItemKey{kind: server.InboxPeerLinkTarget, id: target.LinkID}
}

func inboxVaultCommentsDenied(t *testing.T) {
	t.Helper()
	api, store, pending, bob := seedInboxVault(t)
	target := collab.CommentTarget{Kind: collab.CommentTargetSpacePending, ID: pending.ID, SpacePath: "/vault"}
	seeded := seedInboxComment(t, store, target, "Confidential vault comment", false)
	assertInboxThreadDenied(t, api, bob, target, seeded)
	assertInboxStoredThread(t, store, target, seeded)
}

func inboxVaultWikiCommentsDenied(t *testing.T) {
	t.Helper()
	api, store, _, bob := seedInboxVault(t)
	stage6Flag(t, api, "/public", "moved-wiki", inboxTargetEntity, domain.PolarityPositive)
	stage6Public(t, api, "/public", inboxTargetEntity)
	edit := server.WikiPutReq{ContentMarkdown: "## Wiki page subject to a vault move"}
	raw := v2Call(t, api, http.MethodPut, wikiAPI+url.PathEscape(inboxTargetEntity), headersFor(protocol.PrincipalUser, inboxEditorID), edit, http.StatusAccepted)
	proposal := stage6Decode[server.WikiPutResp](t, raw).Proposal
	if proposal == nil || proposal.ProposalID == "" || proposal.Status != collab.ProposalPending {
		t.Fatalf("Wiki edit was not queued: %s", raw)
	}
	original := collab.CommentTarget{Kind: collab.CommentTargetWikiProposal, ID: proposal.ProposalID, SpacePath: "/public"}
	seeded := seedInboxComment(t, store, original, "Confidential Wiki discussion", false)
	moveInboxEntityToVault(t, api, inboxTargetEntity, original.SpacePath)
	current := original
	current.SpacePath = "/vault"
	assertInboxStoredThread(t, store, current, seeded)
	assertInboxReadableThread(t, api, current, seeded)
	t.Run("current vault space", func(t *testing.T) { assertInboxThreadDenied(t, api, bob, current, seeded) })
	t.Run("previous readable space", func(t *testing.T) { assertInboxThreadDenied(t, api, bob, original, seeded) })
	assertInboxStoredThread(t, store, current, seeded)
	assertInboxReadableThread(t, api, current, seeded)
}

func assertInboxReadableThread(t *testing.T, api *testAPI, target collab.CommentTarget, seeded collab.ReviewComment) {
	t.Helper()
	path := inboxCommentsPath(target.ID) + inboxCommentQuery(target.SpacePath, target.Kind)
	raw := v2Call(t, api, http.MethodGet, path, adminHeaders(), nil, http.StatusOK)
	comments := stage6Decode[server.CommentsResp](t, raw).Comments
	if len(comments) != 1 || comments[0].CommentID != seeded.CommentID || comments[0].Body != seeded.Body ||
		comments[0].TargetID != seeded.TargetID || comments[0].TargetKind != seeded.TargetKind || comments[0].Resolved {
		t.Fatalf("governor should see the unchanged Wiki thread: %s", raw)
	}
}

func assertInboxThreadDenied(t *testing.T, api *testAPI, caller map[string]string, target collab.CommentTarget, seeded collab.ReviewComment) {
	t.Helper()
	route := inboxCommentsPath(target.ID)
	for _, tc := range []struct {
		name, method, path string
		body               any
	}{
		{"list", http.MethodGet, route + inboxCommentQuery(target.SpacePath, target.Kind), nil},
		{"create", http.MethodPost, route, server.CommentAddReq{SpacePath: target.SpacePath, TargetKind: target.Kind, Body: "Unauthorized reply", ParentCommentID: seeded.CommentID}},
		{"resolve", http.MethodPost, route + "/" + url.PathEscape(seeded.CommentID) + "/resolve", server.CommentResolveReq{SpacePath: target.SpacePath, TargetKind: target.Kind, Resolved: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := api.do(t, tc.method, tc.path, caller, tc.body)
			if status != http.StatusNotFound && status != http.StatusForbidden {
				t.Fatalf("want 404 or 403, got %d: %s", status, raw)
			}
			if envelope := v2DecodeError(t, raw); envelope.Code == "" {
				t.Fatalf("missing API error code: %s", raw)
			}
			stage6NoLeak(t, raw, seeded.Body)
		})
	}
}

func assertInboxStoredThread(t *testing.T, store collab.Store, target collab.CommentTarget, seeded collab.ReviewComment) {
	t.Helper()
	comments, err := store.ListReviewComments(t.Context(), target)
	if err != nil || !reflect.DeepEqual(comments, []collab.ReviewComment{seeded}) {
		t.Fatalf("expected unchanged thread: %+v (error: %v)", comments, err)
	}
}

func inboxInactiveSpacesSkipped(t *testing.T) {
	t.Helper()
	api, store := newInboxAPI(t, "/active", "/old")
	active := queueInboxRevision(t, api, "/active", "Active revision", inboxPendingEntity)
	queueInboxRevision(t, api, "/old", "Archived revision", inboxHiddenEntity)
	stage6Flag(t, api, "/old", "old", inboxSourceEntity, domain.PolarityPositive)
	seedInboxProposal(t, store, collab.WikiProposal{ProposalID: "archived-proposal", EntityID: inboxSourceEntity})
	seedInboxProposal(t, store, collab.WikiProposal{ProposalID: "orphan-proposal", EntityID: "person:missing"})
	req := domain.ArchiveSpaceReq{SpacePath: "/old", ConfirmPath: "/old", Reason: "Inactive fixture"}
	resp, err := api.cluster.Catalog().ApplyCatalogCommand(t.Context(), catalog.CatalogCommandReq{
		Kind: catalog.CmdArchiveSpace, Actor: adminPrincipal, SpacePath: req.SpacePath, ArchiveSpaceReq: &req,
	})
	if err != nil || resp == nil || !resp.Accepted {
		t.Fatalf("archive fixture space: %+v (error: %v)", resp, err)
	}
	waitEventsOutboxDrained(t, api)
	items, _ := inboxItems(t, api, adminHeaders(), nil)
	if item := assertInboxKinds(t, items, server.InboxSpacePending)[server.InboxSpacePending]; item.PendingID != active.ID || item.SpacePath != "/active" {
		t.Fatalf("expected only the active revision, got %+v", item)
	}
	for _, path := range []string{"/old", "/nonexistent"} {
		items, raw := inboxItems(t, api, adminHeaders(), url.Values{"space": {path}})
		if len(items) != 0 {
			t.Fatalf("inbox for %s should be empty: %s", path, raw)
		}
	}
}
