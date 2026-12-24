package server_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

func newInboxAPIWithStore(t *testing.T, store collab.Store, paths ...string) *testAPI {
	t.Helper()
	api := newStage6APIWithOptions(t, server.Options{CollabStore: store})
	stage6Setup(t, api, paths...)
	for _, path := range paths {
		grantTestPermission(t, api, adminHeaders(), path, inboxEditorID, int(domain.PermRead|domain.PermWrite))
	}
	return api
}

func TestInbox_OpaquePeerEndpointFilterAndAttribution(t *testing.T) {
	t.Parallel()
	api, _ := newInboxAPI(t, "/public", "/vault")
	admin := adminHeaders()
	grantTestPermission(t, api, admin, "/vault", adminPrincipal.IdentityID, int(domain.PermAll))
	setTestVaultFence(t, api, admin, "/vault", true)
	grantTestPermission(t, api, admin, "/public", inboxReviewerID, int(domain.PermAll))
	reviewer := headersFor(protocol.PrincipalUser, inboxReviewerID)
	const hiddenEntity = "person:opaque-vault-source"
	const publicEntity = "person:opaque-public-target"
	stage6Flag(t, api, "/vault", "opaque-source", hiddenEntity, domain.PolarityPositive)
	stage6Flag(t, api, "/public", "opaque-target", publicEntity, domain.PolarityPositive)
	stage6Public(t, api, "/vault", hiddenEntity)
	stage6Public(t, api, "/public", publicEntity)
	req := domain.ProposePeerLinkReq{
		LinkID: "opaque-peer-review", SourceSpacePath: "/vault", SourceEntityID: hiddenEntity,
		TargetSpacePath: "/public", TargetEntityID: publicEntity, Predicate: "flagged",
		EvidenceOriginSpace: "/vault", EvidenceClaimID: "claim-opaque-source",
	}
	v2Call(t, api, http.MethodPost, "/api/v1/links", admin, req, http.StatusCreated)
	snapshot, _ := fetchCatalog(t, api, admin)
	if link := snapshot.Catalog.PeerLinks[req.LinkID]; link.Status != domain.PeerLinkPendingTarget {
		t.Fatalf("public review fixture did not enter PENDING_TARGET: %+v", link)
	}
	items, raw := inboxItems(t, api, reviewer, nil)
	if len(items) != 1 {
		t.Fatalf("public reviewer should see the target review: %s", raw)
	}
	item := items[0]
	if item.Kind != server.InboxPeerLinkTarget || item.SpacePath != "/public" || item.LinkID != req.LinkID ||
		item.Source == nil || !item.Source.Opaque || item.Source.EntityID != "" || item.Source.SpacePath != "" || item.Source.Name != "" ||
		item.Target == nil || item.Target.Opaque || item.Target.EntityID != publicEntity || item.Target.SpacePath != "/public" ||
		item.AuthorPrincipal != nil {
		t.Fatalf("opaque source projection leaked or misattributed: %+v", item)
	}
	stage6NoLeak(t, raw, hiddenEntity, "/vault", adminPrincipal.IdentityID)
	items, raw = inboxItems(t, api, reviewer, url.Values{"entity_id": {hiddenEntity}})
	if len(items) != 0 {
		t.Fatalf("opaque endpoint matched entity_id filter: %s", raw)
	}
	items, raw = inboxItems(t, api, reviewer, url.Values{"entity_id": {publicEntity}})
	if len(items) != 1 || items[0].LinkID != req.LinkID {
		t.Fatalf("visible target did not match entity_id filter: %s", raw)
	}
}

func TestComments_WikiCommentCanonicalizesStaleSpace(t *testing.T) {
	t.Parallel()
	api, store := newInboxAPI(t, "/research", "/other")
	stage6Flag(t, api, "/research", "wiki-owner", inboxSourceEntity, domain.PolarityPositive)
	stage6Public(t, api, "/research", inboxSourceEntity)
	proposal := collab.WikiProposal{ProposalID: "wiki-stale-space", EntityID: inboxSourceEntity}
	seedInboxProposal(t, store, proposal)
	admin := adminHeaders()
	route := inboxCommentsPath(proposal.ProposalID)
	createdIDs := make([]string, 0, 2)
	for _, stale := range []string{"/other", "/ghost"} {
		t.Run("stale "+stale, func(t *testing.T) {
			raw := v2Call(t, api, http.MethodPost, route, admin, server.CommentAddReq{
				SpacePath: stale, TargetKind: collab.CommentTargetWikiProposal, Body: "Stale request space",
			}, http.StatusCreated)
			created := stage6Decode[collab.ReviewComment](t, raw)
			if created.SpacePath != "/research" || created.TargetKind != collab.CommentTargetWikiProposal || created.TargetID != proposal.ProposalID {
				t.Fatalf("stale Wiki comment space was not canonicalized to the owner: %s", raw)
			}
			stage6NoLeak(t, raw, stale)
			createdIDs = append(createdIDs, created.CommentID)

			listedRaw := v2Call(t, api, http.MethodGet, route+inboxCommentQuery(stale, collab.CommentTargetWikiProposal), admin, nil, http.StatusOK)
			listed := stage6Decode[server.CommentsResp](t, listedRaw).Comments
			if len(listed) != len(createdIDs) {
				t.Fatalf("stale list query returned %d comments, want %d: %s", len(listed), len(createdIDs), listedRaw)
			}
			found := false
			for _, comment := range listed {
				if comment.SpacePath != "/research" {
					t.Fatalf("list echoed stale space %q: %s", comment.SpacePath, listedRaw)
				}
				if comment.CommentID == created.CommentID {
					found = true
				}
			}
			if !found {
				t.Fatalf("created comment missing from stale list query: %s", listedRaw)
			}
			stage6NoLeak(t, listedRaw, stale)

			resolveRaw := v2Call(t, api, http.MethodPost, route+"/"+url.PathEscape(created.CommentID)+"/resolve", admin,
				server.CommentResolveReq{SpacePath: stale, TargetKind: collab.CommentTargetWikiProposal, Resolved: true}, http.StatusOK)
			updated := stage6Decode[collab.ReviewComment](t, resolveRaw)
			if updated.SpacePath != "/research" || !updated.Resolved {
				t.Fatalf("resolve did not project the canonical owner space: %s", resolveRaw)
			}
			stage6NoLeak(t, resolveRaw, stale)
		})
	}
	stored, err := store.ListReviewComments(t.Context(), collab.CommentTarget{
		Kind: collab.CommentTargetWikiProposal, ID: proposal.ProposalID, SpacePath: "/research",
	})
	if err != nil || len(stored) != len(createdIDs) {
		t.Fatalf("expected %d stored Wiki comments, got %+v (error: %v)", len(createdIDs), stored, err)
	}
	for _, comment := range stored {
		if comment.SpacePath != "/research" {
			t.Fatalf("persisted Wiki comment kept a stale space: %+v", comment)
		}
	}
}

func TestComments_WikiCommentProjectsCurrentOwnerAfterVaultToPublicMove(t *testing.T) {
	t.Parallel()
	api, store := newInboxAPI(t, "/public", "/vault")
	admin := adminHeaders()
	grantTestPermission(t, api, admin, "/vault", adminPrincipal.IdentityID, int(domain.PermAll))
	setTestVaultFence(t, api, admin, "/vault", true)
	stage6Flag(t, api, "/vault", "vault-wiki", inboxTargetEntity, domain.PolarityPositive)
	stage6Public(t, api, "/vault", inboxTargetEntity)
	proposal := collab.WikiProposal{ProposalID: "wiki-vault-move", EntityID: inboxTargetEntity}
	seedInboxProposal(t, store, proposal)
	original := collab.CommentTarget{Kind: collab.CommentTargetWikiProposal, ID: proposal.ProposalID, SpacePath: "/vault"}
	seeded := seedInboxComment(t, store, original, "Comment written before move", false)
	v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
		"entity_id": inboxTargetEntity, "from_space_path": "/vault", "to_space_path": "/public", "new_visibility": "PUBLIC",
	}, http.StatusOK)
	waitEventsOutboxDrained(t, api)
	grantTestPermission(t, api, admin, "/public", inboxReviewerID, int(domain.PermAll))
	reviewer := headersFor(protocol.PrincipalUser, inboxReviewerID)
	route := inboxCommentsPath(proposal.ProposalID)
	for _, requested := range []string{"/public", "/vault"} {
		t.Run("list "+requested, func(t *testing.T) {
			raw := v2Call(t, api, http.MethodGet, route+inboxCommentQuery(requested, collab.CommentTargetWikiProposal), reviewer, nil, http.StatusOK)
			comments := stage6Decode[server.CommentsResp](t, raw).Comments
			if len(comments) != 1 || comments[0].CommentID != seeded.CommentID || comments[0].SpacePath != "/public" {
				t.Fatalf("Wiki comment did not project to the current owner: %s", raw)
			}
			stage6NoLeak(t, raw, "/vault")
		})
	}
	resolveRaw := v2Call(t, api, http.MethodPost, route+"/"+url.PathEscape(seeded.CommentID)+"/resolve", reviewer,
		server.CommentResolveReq{SpacePath: "/public", TargetKind: collab.CommentTargetWikiProposal, Resolved: true}, http.StatusOK)
	updated := stage6Decode[collab.ReviewComment](t, resolveRaw)
	if !updated.Resolved || updated.SpacePath != "/public" {
		t.Fatalf("resolve did not project the current owner space: %s", resolveRaw)
	}
	stage6NoLeak(t, resolveRaw, "/vault")
	stored, err := store.ListReviewComments(t.Context(), collab.CommentTarget{
		Kind: collab.CommentTargetWikiProposal, ID: proposal.ProposalID, SpacePath: "/public",
	})
	if err != nil || len(stored) != 1 || stored[0].SpacePath != "/vault" || !stored[0].Resolved {
		t.Fatalf("stored thread should retain historical provenance and resolved state: %+v (error: %v)", stored, err)
	}
}

func TestInbox_QueuedHumanPRSurvivesPromotion(t *testing.T) {
	t.Parallel()
	api, _ := newInboxAPI(t, "/research")
	admin := adminHeaders()
	grantTestPermission(t, api, admin, "/research", inboxReviewerID, int(domain.PermAll))
	reviewer := headersFor(protocol.PrincipalUser, inboxReviewerID)
	pending := queueInboxRevision(t, api, "/research", "Queued before promotion", inboxPendingEntity)
	grantTestPermission(t, api, admin, "/research", inboxEditorID, int(domain.PermAll))
	for _, tc := range []struct {
		name   string
		caller map[string]string
	}{
		{"reviewer", reviewer},
		{"admin", admin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, raw := inboxItems(t, api, tc.caller, url.Values{
				"space": {"/research"}, "kind": {string(server.InboxSpacePending)},
			})
			byKey := assertInboxItemKeys(t, items, inboxPendingKey(pending))
			assertInboxPending(t, byKey[inboxPendingKey(pending)], pending, 0)
			if len(raw) == 0 {
				t.Fatalf("empty inbox response for promoted author PR")
			}
		})
	}
}

type inboxStoreCounts struct {
	listProposalsCalls   int
	listCandidatesCalls  int
	candidateEntityIDs   []string
	candidateLimit       int
	getProposalCalls     int
	countUnresolvedCalls int
	listCommentsCalls    int
}

type inboxCountingStore struct {
	collab.Store
	mu sync.Mutex
	inboxStoreCounts
}

func (s *inboxCountingStore) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inboxStoreCounts = inboxStoreCounts{}
}

func (s *inboxCountingStore) snapshot() inboxStoreCounts {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.inboxStoreCounts
	out.candidateEntityIDs = slices.Clone(s.candidateEntityIDs)
	return out
}

func (s *inboxCountingStore) ListWikiProposals(ctx context.Context, filter collab.WikiProposalFilter) ([]collab.WikiProposal, error) {
	s.mu.Lock()
	s.listProposalsCalls++
	s.mu.Unlock()
	return s.Store.ListWikiProposals(ctx, filter)
}

func (s *inboxCountingStore) ListWikiProposalCandidates(ctx context.Context, entityIDs []string, limit int) ([]collab.WikiProposalCandidate, error) {
	s.mu.Lock()
	s.listCandidatesCalls++
	s.candidateEntityIDs = slices.Clone(entityIDs)
	s.candidateLimit = limit
	s.mu.Unlock()
	return s.Store.ListWikiProposalCandidates(ctx, entityIDs, limit)
}

func (s *inboxCountingStore) GetWikiProposal(ctx context.Context, proposalID string) (collab.WikiProposal, error) {
	s.mu.Lock()
	s.getProposalCalls++
	s.mu.Unlock()
	return s.Store.GetWikiProposal(ctx, proposalID)
}

func (s *inboxCountingStore) CountUnresolvedReviewComments(ctx context.Context, target collab.CommentTarget) (int, error) {
	s.mu.Lock()
	s.countUnresolvedCalls++
	s.mu.Unlock()
	return s.Store.CountUnresolvedReviewComments(ctx, target)
}

func (s *inboxCountingStore) ListReviewComments(ctx context.Context, target collab.CommentTarget) ([]collab.ReviewComment, error) {
	s.mu.Lock()
	s.listCommentsCalls++
	s.mu.Unlock()
	return s.Store.ListReviewComments(ctx, target)
}

func TestInbox_BoundedLimitAndEmptyScope(t *testing.T) {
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
	api := newInboxAPIWithStore(t, counting, "/research", "/backlog")
	admin := adminHeaders()
	grantTestPermission(t, api, admin, "/research", inboxReviewerID, int(domain.PermAll))
	reviewer := headersFor(protocol.PrincipalUser, inboxReviewerID)
	stage6Flag(t, api, "/research", "eligible-wiki", inboxSourceEntity, domain.PolarityPositive)
	stage6Public(t, api, "/research", inboxSourceEntity)
	stage6Flag(t, api, "/backlog", "backlog-wiki", inboxHiddenEntity, domain.PolarityPositive)
	stage6Public(t, api, "/backlog", inboxHiddenEntity)
	seedInboxProposal(t, counting, collab.WikiProposal{ProposalID: "research-wiki-review", EntityID: inboxSourceEntity})
	for i := range 20 {
		seedInboxProposal(t, counting, collab.WikiProposal{ProposalID: "backlog-wiki-" + string(rune('a'+i)), EntityID: inboxHiddenEntity})
	}
	pending := queueInboxRevision(t, api, "/research", "Research pending", inboxPendingEntity)
	counting.reset()
	items, raw := inboxItems(t, api, reviewer, url.Values{"space": {"/research"}, "limit": {"1"}})
	if len(items) != 1 || items[0].Kind != server.InboxSpacePending || items[0].PendingID != pending.ID {
		t.Fatalf("limit=1 should select only the first bounded candidate: %s", raw)
	}
	got := counting.snapshot()
	if got.listProposalsCalls != 0 || got.listCandidatesCalls != 1 || got.getProposalCalls != 0 || got.countUnresolvedCalls > 1 || got.listCommentsCalls != 0 {
		t.Fatalf("inbox did too much store work for limit=1: %+v", got)
	}
	if got.candidateLimit != 1 || !slices.Contains(got.candidateEntityIDs, inboxSourceEntity) || slices.Contains(got.candidateEntityIDs, inboxHiddenEntity) {
		t.Fatalf("wiki candidate query was not scoped to the governed space: %+v", got)
	}
	counting.reset()
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	items, raw = inboxItems(t, api, bob, nil)
	if len(items) != 0 {
		t.Fatalf("reader without governance should see an empty inbox: %s", raw)
	}
	if got := counting.snapshot(); got.listProposalsCalls != 0 || got.listCandidatesCalls != 0 || got.getProposalCalls != 0 || got.countUnresolvedCalls != 0 || got.listCommentsCalls != 0 {
		t.Fatalf("ungoverned inbox touched the store: %+v", got)
	}
	counting.reset()
	items, raw = inboxItems(t, api, reviewer, url.Values{"space": {"/backlog"}})
	if len(items) != 0 {
		t.Fatalf("ungoverned space filter should be empty: %s", raw)
	}
	if got := counting.snapshot(); got.listProposalsCalls != 0 || got.listCandidatesCalls != 0 || got.getProposalCalls != 0 || got.countUnresolvedCalls != 0 || got.listCommentsCalls != 0 {
		t.Fatalf("ungoverned space filter touched the store: %+v", got)
	}
}

type inboxRestartFixture struct {
	t       *testing.T
	dbPath  string
	store   collab.Store
	cluster *actorhost.MemCluster
	api     *testAPI
}

func newInboxRestartFixture(t *testing.T, dbPath string, paths ...string) *inboxRestartFixture {
	t.Helper()
	f := &inboxRestartFixture{t: t, dbPath: dbPath}
	t.Cleanup(func() {
		if f.cluster != nil {
			if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
				t.Error(err)
			}
			if err := f.cluster.Close(); err != nil {
				t.Error(err)
			}
		}
		if f.store != nil {
			if err := f.store.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	f.open(paths...)
	return f
}

func (f *inboxRestartFixture) open(paths ...string) {
	f.t.Helper()
	store, err := collab.OpenSQLiteStore(f.t.Context(), f.dbPath)
	if err != nil {
		f.t.Fatal(err)
	}
	if f.cluster == nil {
		cluster, err := actorhost.NewMemCluster("user:admin")
		if err != nil {
			_ = store.Close()
			f.t.Fatal(err)
		}
		f.cluster = cluster
	}
	srv, err := server.NewServer(f.cluster.Invoker(), server.Options{CollabStore: store})
	if err != nil {
		_ = store.Close()
		f.t.Fatal(err)
	}
	f.store = store
	f.api = &testAPI{cluster: f.cluster, handler: srv.Handler()}
	if len(paths) > 0 {
		stage6Setup(f.t, f.api, paths...)
		for _, path := range paths {
			grantTestPermission(f.t, f.api, adminHeaders(), path, inboxEditorID, int(domain.PermRead|domain.PermWrite))
		}
	}
}

func (f *inboxRestartFixture) restart() {
	f.t.Helper()
	if err := f.store.Close(); err != nil {
		f.t.Fatal(err)
	}
	f.store = nil
	f.open()
}

func TestInbox_ExpiredWikiApprovalLeaseReclaimedAfterRestart(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "inbox-restart.sqlite")
	f := newInboxRestartFixture(t, dbPath, "/research")
	stage6Flag(t, f.api, "/research", "lease-wiki", inboxSourceEntity, domain.PolarityPositive)
	stage6Public(t, f.api, "/research", inboxSourceEntity)
	seedInboxProposal(t, f.store, collab.WikiProposal{ProposalID: "lease-wiki-review", EntityID: inboxSourceEntity})
	if _, _, err := f.store.AcquireProposalApproval(t.Context(), "lease-wiki-review"); err != nil {
		t.Fatal(err)
	}
	admin := adminHeaders()
	items, raw := inboxItems(t, f.api, admin, url.Values{"kind": {string(server.InboxWikiProposal)}})
	if len(items) != 0 {
		t.Fatalf("live approval lease must not appear pending: %s", raw)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE wiki_proposals SET lease_expires_at = ? WHERE proposal_id = ?`,
		"2000-01-01T00:00:00.000000000Z", "lease-wiki-review"); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	f.restart()
	items, raw = inboxItems(t, f.api, admin, url.Values{"kind": {string(server.InboxWikiProposal)}})
	key := inboxItemKey{kind: server.InboxWikiProposal, id: "lease-wiki-review"}
	byKey := assertInboxItemKeys(t, items, key)
	if byKey[key].ProposalID != "lease-wiki-review" {
		t.Fatalf("expired approval lease row missing after restart: %s", raw)
	}
	proposal, err := f.store.GetWikiProposal(t.Context(), "lease-wiki-review")
	if err != nil || proposal.Status != collab.ProposalPending {
		t.Fatalf("expired approval lease was not reclaimed: %+v (error: %v)", proposal, err)
	}
}

func TestInbox_SpacePendingTargetTrimmedAfterVaultMove(t *testing.T) {
	t.Parallel()
	api, _ := newInboxAPI(t, "/research", "/vault")
	admin := adminHeaders()
	grantTestPermission(t, api, admin, "/vault", adminPrincipal.IdentityID, int(domain.PermAll))
	setTestVaultFence(t, api, admin, "/vault", true)
	grantTestPermission(t, api, admin, "/research", inboxReviewerID, int(domain.PermAll))
	reviewer := headersFor(protocol.PrincipalUser, inboxReviewerID)
	stage6Flag(t, api, "/research", "moved-target", inboxTargetEntity, domain.PolarityPositive)
	stage6Public(t, api, "/research", inboxTargetEntity)
	pending := queueInboxRevision(t, api, "/research", "Queued before vault move", inboxTargetEntity)
	v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
		"entity_id": inboxTargetEntity, "from_space_path": "/research", "to_space_path": "/vault", "new_visibility": "PRIVATE",
	}, http.StatusOK)
	waitEventsOutboxDrained(t, api)
	items, raw := inboxItems(t, api, reviewer, url.Values{
		"space": {"/research"}, "kind": {string(server.InboxSpacePending)},
	})
	byKey := assertInboxItemKeys(t, items, inboxPendingKey(pending))
	item := byKey[inboxPendingKey(pending)]
	if len(item.TargetEntityIDs) != 0 {
		t.Fatalf("moved vault target leaked from the queued revision: %+v", item)
	}
	stage6NoLeak(t, raw, inboxTargetEntity, "/vault")
	items, raw = inboxItems(t, api, reviewer, url.Values{"space": {"/research"}, "entity_id": {inboxTargetEntity}})
	if len(items) != 0 {
		t.Fatalf("hidden moved target matched entity_id filter: %s", raw)
	}
	const newEntity = "person:inbox-brand-new"
	fresh := queueInboxRevision(t, api, "/research", "New local target", newEntity)
	items, raw = inboxItems(t, api, reviewer, url.Values{"space": {"/research"}, "entity_id": {newEntity}})
	byKey = assertInboxItemKeys(t, items, inboxPendingKey(fresh))
	if !slices.Equal(byKey[inboxPendingKey(fresh)].TargetEntityIDs, []string{newEntity}) {
		t.Fatalf("new pending target was trimmed: %s", raw)
	}
}

func TestInbox_WikiStructuredListsAlwaysEmitted(t *testing.T) {
	t.Parallel()
	api, store := newInboxAPI(t, "/research", "/vault")
	admin := adminHeaders()
	grantTestPermission(t, api, admin, "/vault", adminPrincipal.IdentityID, int(domain.PermAll))
	setTestVaultFence(t, api, admin, "/vault", true)
	grantTestPermission(t, api, admin, "/research", inboxReviewerID, int(domain.PermAll))
	reviewer := headersFor(protocol.PrincipalUser, inboxReviewerID)
	stage6Flag(t, api, "/research", "visible-wiki", inboxSourceEntity, domain.PolarityPositive)
	stage6Public(t, api, "/research", inboxSourceEntity)
	stage6Flag(t, api, "/vault", "hidden-wiki", inboxHiddenEntity, domain.PolarityPositive)
	stage6Public(t, api, "/vault", inboxHiddenEntity)
	seedInboxProposal(t, store, collab.WikiProposal{
		ProposalID: "wiki-prose-only", EntityID: inboxSourceEntity, ProposedMarkdown: "## Prose only",
	})
	seedInboxProposal(t, store, collab.WikiProposal{
		ProposalID: "wiki-all-redacted", EntityID: inboxSourceEntity, ProposedMarkdown: "## Redacted",
		PendingLedgerAdds: []collab.PendingLedgerAddSpec{inboxWikiClaimAdd(inboxHiddenEntity)},
		RetractLinks:      []collab.RetractLinkSpec{{Kind: collab.RetractClaim, ClaimID: "claim-hidden-only", Reason: "hidden"}},
	})
	items, raw := inboxItems(t, api, reviewer, url.Values{"kind": {string(server.InboxWikiProposal)}})
	if len(items) != 2 {
		t.Fatalf("expected two wiki proposals: %s", raw)
	}
	for _, item := range items {
		if len(item.PendingLedgerAdds) != 0 || len(item.RetractLinks) != 0 {
			t.Fatalf("proposal %s should have empty structured lists: %+v", item.ProposalID, item)
		}
	}
	fields := rawJSONObject(t, raw)
	var rawItems []json.RawMessage
	if err := json.Unmarshal(fields["items"], &rawItems); err != nil || len(rawItems) != 2 {
		t.Fatalf("decode raw inbox items: %v body=%s", err, raw)
	}
	for _, rawItem := range rawItems {
		itemFields := rawJSONObject(t, rawItem)
		for _, key := range []string{"pending_ledger_adds", "retract_links"} {
			value, ok := itemFields[key]
			if !ok {
				t.Fatalf("WIKI_PROPOSAL item omitted required %s: %s", key, rawItem)
			}
			var list []json.RawMessage
			if err := json.Unmarshal(value, &list); err != nil || list == nil || len(list) != 0 {
				t.Fatalf("WIKI_PROPOSAL %s must be an empty array: %s", key, value)
			}
		}
	}
	stage6NoLeak(t, raw, inboxHiddenEntity, "claim-hidden-only", "/vault")
}

func TestInbox_WikiLimitSelectionPrefixConsistent(t *testing.T) {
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
	api := newInboxAPIWithStore(t, counting, "/alpha", "/research")
	stage6Flag(t, api, "/alpha", "alpha-wiki", inboxTargetEntity, domain.PolarityPositive)
	stage6Public(t, api, "/alpha", inboxTargetEntity)
	stage6Flag(t, api, "/research", "research-wiki", inboxSourceEntity, domain.PolarityPositive)
	stage6Public(t, api, "/research", inboxSourceEntity)
	seedInboxProposal(t, counting, collab.WikiProposal{ProposalID: "alpha-z", EntityID: inboxTargetEntity})
	seedInboxProposal(t, counting, collab.WikiProposal{ProposalID: "alpha-a", EntityID: inboxTargetEntity})
	seedInboxProposal(t, counting, collab.WikiProposal{ProposalID: "research-z", EntityID: inboxSourceEntity})
	seedInboxProposal(t, counting, collab.WikiProposal{ProposalID: "research-a", EntityID: inboxSourceEntity})
	admin := adminHeaders()
	wantOrder := []string{"alpha-a", "alpha-z", "research-a", "research-z"}
	var previous []string
	for _, tc := range []struct {
		limit string
		want  int
	}{{"1", 1}, {"2", 2}, {"3", 3}, {"4", 4}} {
		t.Run("limit_"+tc.limit, func(t *testing.T) {
			counting.reset()
			items, raw := inboxItems(t, api, admin, url.Values{
				"kind": {string(server.InboxWikiProposal)}, "limit": {tc.limit},
			})
			if len(items) != tc.want {
				t.Fatalf("limit %s returned %d items, want %d: %s", tc.limit, len(items), tc.want, raw)
			}
			ids := make([]string, 0, len(items))
			for _, item := range items {
				ids = append(ids, item.ProposalID)
			}
			if !slices.Equal(ids, wantOrder[:tc.want]) {
				t.Fatalf("limit %s returned %v, want prefix %v: %s", tc.limit, ids, wantOrder[:tc.want], raw)
			}
			if previous != nil && !slices.Equal(previous, ids[:len(previous)]) {
				t.Fatalf("limit %s is not a prefix of the larger page: prev=%v now=%v", tc.limit, previous, ids)
			}
			previous = ids
			got := counting.snapshot()
			if got.listProposalsCalls != 0 {
				t.Fatalf("limit %s issued a global proposal scan: %+v", tc.limit, got)
			}
			if got.getProposalCalls != tc.want {
				t.Fatalf("limit %s hydrated %d wiki bodies, want %d: %+v", tc.limit, got.getProposalCalls, tc.want, got)
			}
		})
	}
}
