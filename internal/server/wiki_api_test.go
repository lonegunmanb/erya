package server_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const (
	wikiPage   = "person:wiki-page"
	wikiPeer   = "person:wiki-peer"
	wikiOther  = "person:wiki-other"
	wikiLocal  = "[[claim:flagged(self)]]"
	wikiRel    = "[[rel:partners->" + wikiPeer + "]]"
	wikiAPI    = "/api/v1/wiki/"
	wikiDrafts = "/api/v1/drafts"
)

var (
	wikiEditor         = headersFor(protocol.PrincipalUser, "user:alice")
	errWikiInjected    = errors.New("injected wiki write failure")
	errWikiReleaseBusy = errors.New("injected transient wiki release failure")
)

type wikiStoreFaults struct {
	collab.Store
	failPut, failCommit atomic.Bool
	releaseFailures     atomic.Int32
	beforeCommit        func(context.Context)
}

func (s *wikiStoreFaults) ReleaseProposalApproval(ctx context.Context, lease collab.ProposalApprovalLease) error {
	if s.releaseFailures.Add(-1) >= 0 {
		return errWikiReleaseBusy
	}
	return s.Store.ReleaseProposalApproval(ctx, lease)
}

func (s *wikiStoreFaults) PutWikiDocument(ctx context.Context, base uint64, doc collab.WikiDocument) (collab.WikiDocument, error) {
	if s.failPut.Swap(false) {
		return collab.WikiDocument{}, errWikiInjected
	}
	return s.Store.PutWikiDocument(ctx, base, doc)
}

func (s *wikiStoreFaults) CommitProposalApproval(ctx context.Context, lease collab.ProposalApprovalLease, doc collab.WikiDocument, reviewer protocol.CallerPrincipal, comment string) (collab.WikiDocument, collab.WikiProposal, error) {
	if s.beforeCommit != nil {
		s.beforeCommit(ctx)
	}
	if s.failCommit.Swap(false) {
		return collab.WikiDocument{}, collab.WikiProposal{}, errWikiInjected
	}
	return s.Store.CommitProposalApproval(ctx, lease, doc, reviewer, comment)
}

type wikiActorFaults struct {
	relayInvoker
	fail          atomic.Bool
	onFault       func(context.Context)
	failQueryPath atomic.Value
}

func (a *wikiActorFaults) InvokeActor(ctx context.Context, actorType, id, method string, body []byte) ([]byte, error) {
	if actorType == "SpaceActor" && method == "QuerySpace" {
		if path, _ := a.failQueryPath.Load().(string); path != "" && id == path {
			return nil, errWikiInjected
		}
	}
	if actorType == "SpaceActor" && method == "ApplyMutation" && a.fail.Swap(false) {
		if a.onFault != nil {
			a.onFault(ctx)
		}
		return nil, errWikiInjected
	}
	return a.relayInvoker.InvokeActor(ctx, actorType, id, method, body)
}

type wikiFixture struct {
	*testAPI
	store *wikiStoreFaults
	actor *wikiActorFaults
}

// Slice 041 has yet to add the collab store to server.Options. Discover the
// field by its contract type so this suite can compile and reach the real
// router today. Replace with a typed Options literal when the field lands.
func wikiServerOptions(store collab.Store) server.Options {
	var opts server.Options
	v := reflect.ValueOf(&opts).Elem()
	for i := range v.NumField() {
		field := v.Field(i)
		if field.CanSet() && field.Type() == reflect.TypeFor[collab.Store]() {
			field.Set(reflect.ValueOf(store))
			break
		}
	}
	return opts
}

func newWikiFixture(t *testing.T) *wikiFixture {
	t.Helper()
	return newWikiFixtureWithDB(t, ":memory:")
}

func newWikiFixtureWithDB(t *testing.T, dbPath string) *wikiFixture {
	t.Helper()
	store, err := collab.OpenSQLiteStore(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	f := &wikiFixture{store: &wikiStoreFaults{Store: store}}
	t.Cleanup(func() {
		if err := f.store.Close(); err != nil {
			t.Error(err)
		}
	})
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
			t.Error(err)
		}
		if err := cluster.Close(); err != nil {
			t.Error(err)
		}
	})
	f.actor = &wikiActorFaults{relayInvoker: cluster.Invoker()}
	srv, err := server.NewServer(f.actor, wikiServerOptions(f.store))
	if err != nil {
		t.Fatal(err)
	}
	f.testAPI = &testAPI{cluster: cluster, handler: srv.Handler()}
	stage6Setup(t, f.testAPI, "/a", "/b", "/vault")
	admin := adminHeaders()
	roles := []domain.RoleDef{{Name: "from", EntityKind: "person"}, {Name: "to", EntityKind: "person"}}
	v2ApplyMutation(t, f.testAPI, admin, "/", "wiki relation predicates", domain.WriteMutation{Terms: []domain.TermDef{
		spaceTerm("partners", domain.TermPredicate, roles, false),
		spaceTerm("controlled_by", domain.TermPredicate, roles, false),
	}}, http.StatusOK)
	grantTestPermission(t, f.testAPI, admin, "/a", "user:alice", 3)
	grantTestPermission(t, f.testAPI, admin, "/b", "user:alice", 1)
	grantTestPermission(t, f.testAPI, admin, "/vault", "user:admin", 7)
	setTestVaultFence(t, f.testAPI, admin, "/vault", true)
	for _, entry := range []struct{ path, id, label string }{
		{"/a", wikiPage, "page"}, {"/b", wikiPeer, "peer"}, {"/b", wikiOther, "other"},
	} {
		stage6Flag(t, f.testAPI, entry.path, entry.label, entry.id, domain.PolarityPositive)
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/entities/"+entry.id+"/settings", admin,
			map[string]any{"space_path": entry.path, "visibility": "PUBLIC", "auto_accept_links": true}, http.StatusOK)
	}
	return f
}

func (f *wikiFixture) restart(t *testing.T, dbPath string) {
	t.Helper()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := collab.OpenSQLiteStore(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	f.store = &wikiStoreFaults{Store: store}
	srv, err := server.NewServer(f.actor, wikiServerOptions(f.store))
	if err != nil {
		t.Fatal(err)
	}
	f.handler = srv.Handler()
}

func (f *wikiFixture) spaceState(t *testing.T, path string) *domain.SpaceState {
	t.Helper()
	r, err := f.cluster.Space(path).QuerySpace(t.Context(), space.QuerySpaceReq{SpacePath: path, Kind: space.QueryRawState})
	if err != nil || r == nil || r.State == nil {
		t.Fatalf("read ledger %s: response=%+v error=%v", path, r, err)
	}
	return r.State
}

func (f *wikiFixture) ledger(t *testing.T, path string) domain.SpaceLedger {
	t.Helper()
	return f.spaceState(t, path).Ledger
}

func (f *wikiFixture) links(t *testing.T) map[string]domain.PeerLink {
	t.Helper()
	snapshot, _ := fetchCatalog(t, f.testAPI, adminHeaders())
	return snapshot.Catalog.PeerLinks
}

func (f *wikiFixture) move(t *testing.T, entity, from, to, visibility string) {
	t.Helper()
	v2Call(t, f.testAPI, http.MethodPost, "/api/v1/entities/move", adminHeaders(), map[string]any{
		"entity_id": entity, "from_space_path": from, "to_space_path": to, "new_visibility": visibility,
	}, http.StatusOK)
	waitEventsOutboxDrained(t, f.testAPI)
}

func (f *wikiFixture) mode(t *testing.T, mode domain.AgentMode) {
	t.Helper()
	admin := adminHeaders()
	grantTestPermission(t, f.testAPI, admin, "/a", spaceTestAgentID, 3)
	mustAPICommand(t, f.testAPI, http.MethodPut, "/api/v1/agents/ceilings", admin,
		map[string]any{"agent_id": spaceTestAgentID, "max_perm": 3, "allowed_prefixes": []string{"/a"}}, http.StatusOK)
	mustAPICommand(t, f.testAPI, http.MethodPut, "/api/v1/spaces/mode", admin,
		map[string]any{"space_path": "/a", "explicit_mode": mode}, http.StatusOK)
}

func (f *wikiFixture) put(t *testing.T, caller map[string]string, entity string, req server.WikiPutReq, want int) server.WikiPutResp {
	t.Helper()
	return stage6Decode[server.WikiPutResp](t, v2Call(t, f.testAPI, http.MethodPut, wikiAPI+url.PathEscape(entity), caller, req, want))
}

func (f *wikiFixture) publish(t *testing.T, entity string, base uint64, markdown string) collab.WikiDocument {
	t.Helper()
	r := f.put(t, adminHeaders(), entity, server.WikiPutReq{BaseVersion: base, ContentMarkdown: markdown, Summary: "Owner edit"}, http.StatusOK)
	if r.Document == nil || r.Proposal != nil || r.Document.Version != base+1 || r.Document.EntityID != entity {
		t.Fatalf("direct publish response: %+v", r)
	}
	return *r.Document
}

func (f *wikiFixture) submit(t *testing.T, req server.WikiPutReq) collab.WikiProposal {
	t.Helper()
	r := f.put(t, wikiEditor, wikiPage, req, http.StatusAccepted)
	if r.Document != nil || r.Proposal == nil || r.Proposal.ProposalID == "" || r.Proposal.Status != collab.ProposalPending || r.Proposal.BaseVersion != req.BaseVersion {
		t.Fatalf("pending proposal response: %+v", r)
	}
	return *r.Proposal
}

func wikiReviewPath(p collab.WikiProposal) string {
	return wikiAPI + "proposals/" + url.PathEscape(p.ProposalID) + "/review"
}

func wikiDraftPath(entity string) string {
	return wikiDrafts + "?" + url.Values{"entity_id": {entity}}.Encode()
}

func wikiBindings(t *testing.T, markdown string) []collab.ParsedPrimitive {
	t.Helper()
	got, diagnostics := collab.ParseWikiMarkdown(markdown, nil)
	if len(diagnostics) != 0 {
		t.Fatalf("stored markdown does not parse: %+v (%s)", diagnostics, markdown)
	}
	return got
}

func wikiEqual[T any](t *testing.T, label string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %+v, want %+v", label, got, want)
	}
}

func TestWikiAPI_OwnerPublishBackfillHydrationAndMovePreservation(t *testing.T) {
	f := newWikiFixture(t)
	admin := adminHeaders()
	const confidential = "Unpublished editorial context: 证据草稿"
	md := "## Evidence\n" + confidential + "\n" + wikiRel + "\n[[!rel:partners->" + wikiOther + "]]\n" + wikiLocal
	start := f.ledger(t, "/a")
	doc := f.publish(t, wikiPage, 0, md)
	bindings := wikiBindings(t, doc.ContentMarkdown)
	if len(bindings) != 3 {
		t.Fatalf("want three backfilled primitives: %+v", bindings)
	}
	obsID := "obs-wiki-" + wikiPage + "-v1"
	ledger := f.ledger(t, "/a")
	wikiEqual(t, "number of new observations", len(ledger.Observations)-len(start.Observations), 1)
	wikiEqual(t, "number of new claims", len(ledger.Claims)-len(start.Claims), 3)
	obs := ledger.Observations[obsID]
	wikiEqual(t, "fallback kind", obs.SourceKind, domain.SourceFirsthandWitness)
	wikiEqual(t, "fallback source", obs.SourceID, "wiki:"+wikiPage+":v1")
	wikiEqual(t, "fallback safe excerpt", obs.Excerpt, "Wiki edit v1 by user:admin")
	links := f.links(t)
	wikiEqual(t, "exactly one positive cross-space link", len(links), 1)
	for i, p := range bindings {
		if !strings.HasPrefix(p.ClaimID, "clm-wiki-"+wikiPage+"-v1-") || p.ObservationID != obsID {
			t.Fatalf("primitive %d lacks deterministic anchors: %+v", i, p)
		}
		claim := ledger.Claims[p.ClaimID]
		polarity := domain.PolarityPositive
		if i == 1 {
			polarity = domain.PolarityNegative
		}
		wikiEqual(t, "claim polarity", claim.Polarity, polarity)
		wikiEqual(t, "claim predicate", claim.Predicate, p.Predicate)
		wikiEqual(t, "claim shared evidence", claim.ObsID, obsID)
		if i == 0 {
			if !strings.HasPrefix(p.LinkID, "lnk-wiki-"+wikiPage+"-v1-") {
				t.Fatalf("missing deterministic link anchor: %+v", p)
			}
			link := links[p.LinkID]
			wikiEqual(t, "link support", link.EvidenceClaimID, p.ClaimID)
			wikiEqual(t, "link endpoints", [2]string{link.SourceEntityID, link.TargetEntityID}, [2]string{wikiPage, wikiPeer})
			wikiEqual(t, "link status", link.Status, domain.PeerLinkActive)
		} else {
			wikiEqual(t, "negative or local assertion has no link", p.LinkID, "")
		}
	}
	draftReq := server.DraftPutReq{ContentMarkdown: "## Private working copy\nunfinished [[rel:", Summary: "draft summary"}
	draft := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut, wikiDraftPath(wikiPage), admin, draftReq, http.StatusOK))
	wikiEqual(t, "saved draft body", draft.ContentMarkdown, draftReq.ContentMarkdown)
	wikiEqual(t, "saved draft identity", [2]string{draft.OwnerUserID, draft.EntityID}, [2]string{"user:admin", wikiPage})
	readPath := wikiAPI + wikiPage + "?version=1"
	read := func() server.WikiReadResp {
		t.Helper()
		return stage6Decode[server.WikiReadResp](t, v2Call(t, f.testAPI, http.MethodGet, readPath, admin, nil, http.StatusOK))
	}
	got := read()
	if got.EntityID != wikiPage || got.Version != 1 || got.OwnerSpacePath != "/a" || !got.HasUserDraft || got.HasRedactedContent || got.ContentMarkdown != doc.ContentMarkdown {
		t.Fatalf("hydrated document: %+v", got)
	}
	if len(got.Headings) != 1 || got.Headings[0].Text != "Evidence" || got.Headings[0].Level != 2 || got.Headings[0].ID == "" {
		t.Fatalf("headings: %+v", got.Headings)
	}
	if got.Entities[wikiPeer].SpacePath != "/b" || got.Entities[wikiPeer].Name == "" || len(got.Claims) != 3 || len(got.Links) != 1 || len(got.Observations) != 1 || got.Observations[obsID].Timestamps == nil {
		t.Fatalf("hydration missing map entries: %+v", got)
	}
	wikiEqual(t, "hydrated negative polarity", got.Claims[bindings[1].ClaimID].Polarity, domain.PolarityNegative)
	wikiEqual(t, "hydrated link status", got.Links[bindings[0].LinkID].Status, domain.PeerLinkActive)
	v2 := f.publish(t, wikiPage, 1, doc.ContentMarkdown+"\nSecond revision")
	wikiEqual(t, "pinned version before move", read().ContentMarkdown, doc.ContentMarkdown)
	f.move(t, wikiPage, "/a", "/b", "PUBLIC")
	moved := read()
	if moved.OwnerSpacePath != "/b" || !moved.HasUserDraft || moved.ContentMarkdown != doc.ContentMarkdown || moved.Version != 1 {
		t.Fatalf("historical wiki after move: %+v", moved)
	}
	latest := stage6Decode[server.WikiReadResp](t, v2Call(t, f.testAPI, http.MethodGet, wikiAPI+wikiPage, admin, nil, http.StatusOK))
	wikiEqual(t, "latest body after move", latest.ContentMarkdown, v2.ContentMarkdown)
	wikiEqual(t, "draft after move", stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodGet, wikiDraftPath(wikiPage), admin, nil, http.StatusOK)), draft)
}

func (f *wikiFixture) approve(t *testing.T, p collab.WikiProposal) server.WikiReviewResp {
	t.Helper()
	const comment = "Evidence checked"
	r := stage6Decode[server.WikiReviewResp](t, v2Call(t, f.testAPI, http.MethodPost, wikiReviewPath(p), adminHeaders(), server.WikiReviewReq{Approve: true, Comment: comment}, http.StatusOK))
	if r.Document == nil || r.Document.Version != p.BaseVersion+1 || r.Proposal.Status != collab.ProposalApproved || r.Proposal.ProposalID != p.ProposalID {
		t.Fatalf("approval result: %+v", r)
	}
	wikiEqual(t, "reviewer", r.Proposal.ReviewedBy, &adminPrincipal)
	wikiEqual(t, "review comment", r.Proposal.ReviewComment, comment)
	stored, err := f.store.GetWikiProposal(t.Context(), p.ProposalID)
	if err != nil {
		t.Fatal(err)
	}
	wikiEqual(t, "committed proposal status", stored.Status, collab.ProposalApproved)
	latest, err := f.store.GetWikiDocument(t.Context(), p.EntityID, 0)
	if err != nil {
		t.Fatal(err)
	}
	wikiEqual(t, "committed document", latest.ContentMarkdown, r.Document.ContentMarkdown)
	wikiEqual(t, "committed version", latest.Version, r.Document.Version)
	return r
}

func TestWikiAPI_NonOwnerProposalApproveAndRetractLinks(t *testing.T) {
	f := newWikiFixture(t)
	first := f.publish(t, wikiPage, 0, wikiRel)
	old := wikiBindings(t, first.ContentMarkdown)[0]
	before, links := f.ledger(t, "/a"), f.links(t)
	reason := "Original relationship was superseded"
	p := f.submit(t, server.WikiPutReq{BaseVersion: 1, ContentMarkdown: "[[rel:partners->" + wikiOther + "]]", Summary: "Replace relationship",
		RetractLinks: []collab.RetractLinkSpec{{Kind: collab.RetractPeerLink, LinkID: old.LinkID, Reason: reason}},
	})
	wikiEqual(t, "submitter", p.AuthorPrincipal.IdentityID, "user:alice")
	wikiEqual(t, "one pending addition", len(p.PendingLedgerAdds), 1)
	f.assertUnchanged(t, first, before, links, 1)
	r := f.approve(t, p)
	bound := wikiBindings(t, r.Document.ContentMarkdown)[0]
	revisions := f.spaceState(t, "/a").Revisions
	if !slices.ContainsFunc(revisions, func(rev domain.Revision) bool {
		return slices.Contains(rev.AddedClaimIDs, bound.ClaimID) && rev.Author.IdentityID == "user:admin" && strings.Contains(rev.Summary, "user:alice")
	}) {
		t.Fatalf("new support claim %q has no reviewer-authored revision recording the submitter", bound.ClaimID)
	}
	newLinks := f.links(t)
	wikiEqual(t, "new link target", newLinks[bound.LinkID].TargetEntityID, wikiOther)
	wikiEqual(t, "new link backing claim", newLinks[bound.LinkID].EvidenceClaimID, bound.ClaimID)
	wikiEqual(t, "old link revoked", newLinks[old.LinkID].Status, domain.PeerLinkRevoked)
	ledger := f.ledger(t, "/a")
	if !domain.IsClaimActive(ledger, bound.ClaimID, 0) || domain.IsClaimActive(ledger, old.ClaimID, 0) {
		t.Fatalf("approval failed to activate new support or retract old support: %+v", ledger.Claims)
	}
	for _, tomb := range ledger.Tombstones {
		if tomb.TargetID == old.ClaimID && tomb.TargetKind == domain.TargetClaim && tomb.Reason == reason && tomb.Author.IdentityID == "user:admin" {
			return
		}
	}
	t.Fatalf("missing reviewer-authored tombstone for %s: %+v", old.ClaimID, ledger.Tombstones)
}

func (f *wikiFixture) assertUnchanged(t *testing.T, doc collab.WikiDocument, ledger domain.SpaceLedger, links map[string]domain.PeerLink, proposals int) {
	t.Helper()
	wikiEqual(t, "owner ledger unchanged", f.ledger(t, "/a"), ledger)
	wikiEqual(t, "peer links unchanged", f.links(t), links)
	current, err := f.store.GetWikiDocument(t.Context(), wikiPage, 0)
	if doc.Version == 0 {
		if !errors.Is(err, collab.ErrNotFound) {
			t.Fatalf("expected no committed document, got %+v, %v", current, err)
		}
	} else {
		if err != nil {
			t.Fatal(err)
		}
		wikiEqual(t, "latest version unchanged", current.Version, doc.Version)
		wikiEqual(t, "latest body unchanged", current.ContentMarkdown, doc.ContentMarkdown)
	}
	rows, err := f.store.ListWikiProposals(t.Context(), collab.WikiProposalFilter{})
	if err != nil {
		t.Fatal(err)
	}
	wikiEqual(t, "proposal count", len(rows), proposals)
}

func wikiAssert400(t *testing.T, status int, raw []byte) {
	t.Helper()
	assertAPIError(t, status, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, raw)
	e := stage6Decode[struct {
		Details server.WikiValidationDetails `json:"details"`
	}](t, raw)
	if len(e.Details.Errors) == 0 {
		t.Fatalf("missing diagnostics: %s", raw)
	}
	for _, d := range e.Details.Errors {
		if d.Line < 1 || d.Col < 1 || strings.TrimSpace(d.Code) == "" || strings.TrimSpace(d.Message) == "" {
			t.Fatalf("incomplete diagnostic: %+v", d)
		}
	}
}

func TestWikiAPI_InvalidSyntaxAgentMissingObsOrDeadObs_Returns400DetailsErrors(t *testing.T) {
	f := newWikiFixture(t)
	f.mode(t, domain.AgentModeAutopilot)
	v2ApplyMutation(t, f.testAPI, adminHeaders(), "/a", "seed evidence to retire", domain.WriteMutation{Observations: []domain.Observation{spaceTestObservation("obs-retired", "/a", "retired source", adminPrincipal)}}, http.StatusOK)
	stage6Retract(t, f.testAPI, "/a", domain.TargetObservation, "obs-retired")
	v2ApplyMutation(t, f.testAPI, adminHeaders(), "/b", "unimported predicate", domain.WriteMutation{Terms: []domain.TermDef{
		{Name: "unimported", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "who", EntityKind: "person"}}, Lifecycle: domain.LifecycleActive, OriginSpace: "/b"},
	}}, http.StatusOK)
	agent := agentHeaders("batch-wiki-validation")
	before, beforeB, links := f.ledger(t, "/a"), f.ledger(t, "/b"), f.links(t)
	for _, tc := range []struct {
		name, body string
		principal  map[string]string
	}{
		{"malformed", "[[rel:partners=>" + wikiPeer + "]]", adminHeaders()},
		{"unknown predicate", "[[claim:does_not_exist(self)]]", adminHeaders()},
		{"unimported predicate", "[[claim:unimported(self)]]", adminHeaders()},
		{"missing evidence binding", wikiLocal, agent},
		{"unknown evidence ID", "[[claim:flagged(self)@obs:obs-never-created]]", agent},
		{"retired evidence", "[[claim:flagged(self)@obs:obs-retired]]", agent},
		{"out of space evidence", "[[claim:flagged(self)@obs:obs-peer]]", agent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := f.do(t, http.MethodPut, wikiAPI+wikiPage, tc.principal, server.WikiPutReq{ContentMarkdown: "## Edit\n" + tc.body})
			wikiAssert400(t, status, raw)
			f.assertUnchanged(t, collab.WikiDocument{}, before, links, 0)
			wikiEqual(t, "other ledger unchanged", f.ledger(t, "/b"), beforeB)
		})
	}
}

func TestWikiAPI_StaleVersionOrReverseLinkWithoutSourceWrite_Returns409Or403(t *testing.T) {
	f := newWikiFixture(t)
	first := f.publish(t, wikiPage, 0, "## Current version")
	before, beforeB, links := f.ledger(t, "/a"), f.ledger(t, "/b"), f.links(t)
	for _, tc := range []struct {
		name   string
		caller map[string]string
		req    server.WikiPutReq
		status int
		code   string
	}{
		{"stale", adminHeaders(), server.WikiPutReq{BaseVersion: 0, ContentMarkdown: wikiLocal}, http.StatusConflict, server.ErrCodeStaleWikiVersion},
		{"reverse link without source write", wikiEditor, server.WikiPutReq{BaseVersion: 1, ContentMarkdown: "[[rel:partners<-" + wikiPeer + "]]"}, http.StatusForbidden, "PERMISSION_DENIED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := f.do(t, http.MethodPut, wikiAPI+wikiPage, tc.caller, tc.req)
			assertAPIError(t, status, tc.status, tc.code, raw)
			f.assertUnchanged(t, first, before, links, 0)
			wikiEqual(t, "source ledger unchanged", f.ledger(t, "/b"), beforeB)
		})
	}
}

func TestWikiAPI_Adversarial(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"unreadable and partially visible pages", wikiPartialVisibility},
		{"forged or mismatched bindings and retractions", wikiBindingIntegrity},
		{"bound claims must remain backed by active ledger rows", wikiBoundLedgerIntegrity},
		{"local claim survives separate catalog link", wikiLocalClaimRetainedAfterSeparateLink},
		{"relation primitives reject scalar roles", wikiRelationScalarRoles},
		{"incoming relations compare roles in arrow order", wikiIncomingMixedKinds},
		{"replay rejects incompatible deterministic payloads", wikiReplayPayloadMismatch},
		{"replay after ledger retraction does not publish stale anchors", wikiReplayAfterLedgerRetraction},
		{"replay honors countermanded tombstones", wikiReplayCountermandedTombstone},
		{"approval cancellation releases lease", wikiApprovalCancellationRelease},
		{"approval release failure stays recoverable", wikiApprovalReleaseFailure},
		{"approval stale lease recovers after restart", wikiApprovalRestartReclaim},
		{"approval handoff completes failed commit replay", wikiApprovalReviewerHandoff},
		{"distinct proposal cannot reuse failed replay rows", wikiApprovalDistinctProposalReplay},
		{"hydration skips unrelated readable spaces", wikiHydrationSkipsUnrelatedSpace},
		{"proposal filters and redaction", wikiProposalVisibility},
		{"precommit retry keeps one independent root", wikiRetryRoot},
		{"transient actor and final commit failures release approval", wikiRetryApproval},
		{"competing reviews cannot commit twice", wikiCompetingReview},
		{"review revalidates move and version", wikiReviewRevalidation},
		{"CE-03 draft disappears after private move", wikiDraftVisibility},
		{"agent mode gates active evidence writes", wikiAgentModes},
		{"human cannot approve own proposal", wikiSelfApproval},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func wikiPartialVisibility(t *testing.T) {
	f := newWikiFixture(t)
	f.publish(t, wikiPeer, 0, "## Unshared field notes")
	initial := f.publish(t, wikiPage, 0, wikiRel+"\n"+wikiLocal)
	local := wikiBindings(t, initial.ContentMarkdown)[1]
	pagePath := wikiAPI + wikiPage
	full := stage6Decode[server.WikiReadResp](t, v2Call(t, f.testAPI, http.MethodGet, pagePath, wikiEditor, nil, http.StatusOK))
	if full.HasRedactedContent || full.Entities[wikiPeer].SpacePath != "/b" {
		t.Fatalf("fixture never exposed the peer: %+v", full)
	}
	v2Call(t, f.testAPI, http.MethodGet, wikiAPI+wikiPeer, wikiEditor, nil, http.StatusOK)
	f.move(t, wikiPeer, "/b", "/vault", "PRIVATE")
	raw := v2Call(t, f.testAPI, http.MethodGet, wikiAPI+wikiPeer, wikiEditor, nil, http.StatusNotFound)
	stage6NoLeak(t, raw, "Unshared field notes", "/vault")
	raw = v2Call(t, f.testAPI, http.MethodGet, pagePath, wikiEditor, nil, http.StatusOK)
	stage6NoLeak(t, raw, wikiPeer, "/vault")
	view := stage6Decode[server.WikiReadResp](t, raw)
	if !view.HasRedactedContent || view.Version != 1 || view.Claims[local.ClaimID].Predicate != "flagged" || !strings.Contains(view.ContentMarkdown, local.ClaimID) {
		t.Fatalf("expected redaction with visible local claim: %+v", view)
	}
	before, links := f.ledger(t, "/a"), f.links(t)
	status, raw := f.do(t, http.MethodPut, pagePath, wikiEditor, server.WikiPutReq{BaseVersion: 1, ContentMarkdown: view.ContentMarkdown})
	assertAPIError(t, status, http.StatusForbidden, server.ErrCodePartialVisibilityEditForbidden, raw)
	stage6NoLeak(t, raw, wikiPeer, "/vault")
	f.assertUnchanged(t, initial, before, links, 0)
}

func wikiBindingIntegrity(t *testing.T) {
	f := newWikiFixture(t)
	previous := f.publish(t, wikiPage, 0, wikiRel)
	old := wikiBindings(t, previous.ContentMarkdown)[0]
	current := f.publish(t, wikiPage, 1, wikiLocal+"\n"+strings.Replace(wikiRel, wikiPeer, wikiOther, 1))
	bound := wikiBindings(t, current.ContentMarkdown)
	local, rel := bound[0], bound[1]
	const sibling = "person:wiki-sibling"
	stage6Flag(t, f.testAPI, "/a", "sibling", sibling, domain.PolarityPositive)
	foreign := wikiBindings(t, f.publish(t, sibling, 0, wikiRel).ContentMarkdown)[0]
	before, beforeB, links := f.ledger(t, "/a"), f.ledger(t, "/b"), f.links(t)
	for _, tc := range []struct{ name, markdown string }{
		{"forged opaque", "[[opaque:anon-1|hidden]]"},
		{"unknown claim anchor", strings.Replace(current.ContentMarkdown, local.ClaimID, "unknown-claim", 1)},
		{"unknown link anchor", strings.Replace(current.ContentMarkdown, rel.LinkID, "unknown-link", 1)},
		{"foreign claim anchor", strings.Replace(current.ContentMarkdown, rel.ClaimID, foreign.ClaimID, 1)},
		{"foreign link anchor", strings.Replace(current.ContentMarkdown, rel.LinkID, foreign.LinkID, 1)},
		{"tampered predicate", strings.Replace(current.ContentMarkdown, "partners", "controlled_by", 1)},
		{"tampered direction", strings.Replace(current.ContentMarkdown, "->", "<-", 1)},
		{"tampered peer", strings.Replace(current.ContentMarkdown, wikiOther, wikiPeer, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := f.do(t, http.MethodPut, wikiAPI+wikiPage, adminHeaders(), server.WikiPutReq{BaseVersion: 2, ContentMarkdown: tc.markdown})
			assertAPIError(t, status, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, raw)
			f.assertUnchanged(t, current, before, links, 0)
			wikiEqual(t, "peer ledger unchanged", f.ledger(t, "/b"), beforeB)
		})
	}
	for _, tc := range []struct {
		name     string
		spec     collab.RetractLinkSpec
		retained bool
	}{
		{"foreign claim", collab.RetractLinkSpec{Kind: collab.RetractClaim, ClaimID: foreign.ClaimID, Reason: "remove"}, false},
		{"foreign link", collab.RetractLinkSpec{Kind: collab.RetractPeerLink, LinkID: foreign.LinkID, Reason: "remove"}, false},
		{"claim absent from base", collab.RetractLinkSpec{Kind: collab.RetractClaim, ClaimID: old.ClaimID, Reason: "remove"}, false},
		{"link absent from base", collab.RetractLinkSpec{Kind: collab.RetractPeerLink, LinkID: old.LinkID, Reason: "remove"}, false},
		{"retained claim", collab.RetractLinkSpec{Kind: collab.RetractClaim, ClaimID: local.ClaimID, Reason: "remove"}, true},
		{"retained link", collab.RetractLinkSpec{Kind: collab.RetractPeerLink, LinkID: rel.LinkID, Reason: "remove"}, true},
		{"whitespace reason", collab.RetractLinkSpec{Kind: collab.RetractPeerLink, LinkID: rel.LinkID, Reason: "  "}, false},
	} {
		t.Run("retract "+tc.name, func(t *testing.T) {
			markdown := "## Replacement"
			if tc.retained {
				markdown = current.ContentMarkdown
			}
			req := server.WikiPutReq{BaseVersion: 2, ContentMarkdown: markdown, RetractLinks: []collab.RetractLinkSpec{tc.spec}}
			status, raw := f.do(t, http.MethodPut, wikiAPI+wikiPage, wikiEditor, req)
			assertAPIError(t, status, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, raw)
			f.assertUnchanged(t, current, before, links, 0)
			wikiEqual(t, "peer ledger unchanged", f.ledger(t, "/b"), beforeB)
		})
	}
}

func wikiBoundLedgerIntegrity(t *testing.T) {
	for _, tc := range []struct {
		name  string
		index int
	}{
		{"retired local claim", 0},
		{"retired relation claim", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWikiFixture(t)
			doc := f.publish(t, wikiPage, 0, wikiLocal+"\n"+wikiRel)
			bound := wikiBindings(t, doc.ContentMarkdown)[tc.index]
			stage6Retract(t, f.testAPI, "/a", domain.TargetClaim, bound.ClaimID)
			before, beforeB, links := f.ledger(t, "/a"), f.ledger(t, "/b"), f.links(t)
			status, raw := f.do(t, http.MethodPut, wikiAPI+wikiPage, adminHeaders(), server.WikiPutReq{
				BaseVersion: 1, ContentMarkdown: doc.ContentMarkdown + "\nAnother paragraph",
			})
			wikiAssert400(t, status, raw)
			f.assertUnchanged(t, doc, before, links, 0)
			wikiEqual(t, "peer ledger unchanged", f.ledger(t, "/b"), beforeB)
		})
	}
	t.Run("cross-space relation requires link anchor", func(t *testing.T) {
		f := newWikiFixture(t)
		doc := f.publish(t, wikiPage, 0, wikiLocal+"\n"+wikiRel)
		rel := wikiBindings(t, doc.ContentMarkdown)[1]
		if rel.LinkID == "" {
			t.Fatalf("relation was not backfilled with a link anchor: %+v", rel)
		}
		before, beforeB, links := f.ledger(t, "/a"), f.ledger(t, "/b"), f.links(t)
		markdown := strings.Replace(doc.ContentMarkdown, "#lnk:"+rel.LinkID, "", 1)
		status, raw := f.do(t, http.MethodPut, wikiAPI+wikiPage, adminHeaders(), server.WikiPutReq{
			BaseVersion: 1, ContentMarkdown: markdown + "\nAnother paragraph",
		})
		wikiAssert400(t, status, raw)
		f.assertUnchanged(t, doc, before, links, 0)
		wikiEqual(t, "peer ledger unchanged", f.ledger(t, "/b"), beforeB)
	})
	t.Run("unchanged composite relation remains editable", func(t *testing.T) {
		f := newWikiFixture(t)
		doc := f.publish(t, wikiPage, 0, wikiRel)
		rel := wikiBindings(t, doc.ContentMarkdown)[0]
		if rel.ClaimID == "" || rel.LinkID == "" {
			t.Fatalf("relation did not receive a composite anchor: %+v", rel)
		}
		r := f.put(t, adminHeaders(), wikiPage, server.WikiPutReq{
			BaseVersion: 1, ContentMarkdown: doc.ContentMarkdown + "\nAnother paragraph",
		}, http.StatusOK)
		if r.Document == nil || r.Document.Version != 2 {
			t.Fatalf("valid composite relation edit was rejected: %+v", r)
		}
		got := wikiBindings(t, r.Document.ContentMarkdown)[0]
		if got.ClaimID != rel.ClaimID || got.LinkID != rel.LinkID {
			t.Fatalf("composite anchors changed: got=%+v want=%+v", got, rel)
		}
	})
	t.Run("composite anchor omission after catalog evidence change", func(t *testing.T) {
		f := newWikiFixture(t)
		doc := f.publish(t, wikiPage, 0, wikiRel)
		rel := wikiBindings(t, doc.ContentMarkdown)[0]
		if rel.LinkID == "" {
			t.Fatalf("relation was not backfilled with a link anchor: %+v", rel)
		}
		v2Call(t, f.testAPI, http.MethodPost, "/api/v1/links/"+url.PathEscape(rel.LinkID)+"/modify", adminHeaders(), map[string]any{
			"link_id": rel.LinkID, "predicate": "partners",
			"evidence_origin_space": "/a", "evidence_claim_id": "claim-page",
		}, http.StatusOK)
		markdown := strings.Replace(doc.ContentMarkdown, "#lnk:"+rel.LinkID, "", 1)
		before, beforeB, links := f.ledger(t, "/a"), f.ledger(t, "/b"), f.links(t)
		status, raw := f.do(t, http.MethodPut, wikiAPI+wikiPage, adminHeaders(), server.WikiPutReq{
			BaseVersion: 1, ContentMarkdown: markdown + "\nAnother paragraph",
		})
		wikiAssert400(t, status, raw)
		f.assertUnchanged(t, doc, before, links, 0)
		wikiEqual(t, "peer ledger unchanged", f.ledger(t, "/b"), beforeB)
	})
}

func wikiLocalClaimRetainedAfterSeparateLink(t *testing.T) {
	f := newWikiFixture(t)
	f.move(t, wikiPeer, "/b", "/a", "PUBLIC")
	doc := f.publish(t, wikiPage, 0, wikiRel)
	rel := wikiBindings(t, doc.ContentMarkdown)[0]
	if rel.ClaimID == "" || rel.LinkID != "" || strings.Contains(doc.ContentMarkdown, "#lnk:") {
		t.Fatalf("expected a local relation with only a claim anchor: %+v markdown=%s", rel, doc.ContentMarkdown)
	}
	f.move(t, wikiPeer, "/a", "/b", "PUBLIC")
	admin := adminHeaders()
	v2Call(t, f.testAPI, http.MethodPost, "/api/v1/links", admin, map[string]any{
		"link_id": "lnk-separate", "source_space_path": "/a", "source_entity_id": wikiPage,
		"target_space_path": "/b", "target_entity_id": wikiPeer,
		"predicate": "partners", "evidence_origin_space": "/a", "evidence_claim_id": rel.ClaimID,
	}, http.StatusCreated)
	links := f.links(t)
	link, ok := links["lnk-separate"]
	if !ok || link.EvidenceClaimID != rel.ClaimID || link.EvidenceOriginSpace != "/a" {
		t.Fatalf("separate link was not backed by the local claim: %+v", link)
	}
	r := f.put(t, admin, wikiPage, server.WikiPutReq{
		BaseVersion: 1, ContentMarkdown: doc.ContentMarkdown + "\nAnother paragraph",
	}, http.StatusOK)
	if r.Document == nil || r.Document.Version != 2 {
		t.Fatalf("prose edit did not publish while preserving the local claim: %+v", r)
	}
	bindings := wikiBindings(t, r.Document.ContentMarkdown)
	if len(bindings) != 1 || bindings[0].ClaimID != rel.ClaimID || bindings[0].LinkID != "" {
		t.Fatalf("edit rewrote the local claim anchor: %+v", bindings)
	}
	ledger := f.ledger(t, "/a")
	if !domain.IsClaimActive(ledger, rel.ClaimID, 0) {
		t.Fatalf("preserved claim is not active: %+v", ledger.Claims[rel.ClaimID])
	}
}

func wikiReplayPayloadMismatch(t *testing.T) {
	f := newWikiFixture(t)
	req := server.WikiPutReq{ContentMarkdown: wikiRel, Summary: "First failed attempt"}
	changed := server.WikiPutReq{
		ContentMarkdown: "[[rel:partners->" + wikiOther + "]]",
		Summary:         "Retry with a different target",
	}
	beforeB := f.ledger(t, "/b")
	f.store.failPut.Store(true)
	v2Call(t, f.testAPI, http.MethodPut, wikiAPI+wikiPage, adminHeaders(), req, http.StatusInternalServerError)
	if f.store.failPut.Load() {
		t.Fatal("request never reached document commit")
	}
	failedLedger, failedLinks := f.ledger(t, "/a"), f.links(t)
	claimID := "clm-wiki-" + wikiPage + "-v1-0"
	linkID := "lnk-wiki-" + wikiPage + "-v1-0"
	claim, ok := failedLedger.Claims[claimID]
	if !ok || !slices.Equal(claim.ArgMentionIDs, []string{wikiPage, wikiPeer}) {
		t.Fatalf("failed attempt did not record the original target claim: %+v", claim)
	}
	if failedLinks[linkID].TargetEntityID != wikiPeer {
		t.Fatalf("failed attempt did not record the original target link: %+v", failedLinks[linkID])
	}
	status, raw := f.do(t, http.MethodPut, wikiAPI+wikiPage, adminHeaders(), changed)
	assertAPIError(t, status, http.StatusConflict, "CONFLICT", raw)
	f.assertUnchanged(t, collab.WikiDocument{}, failedLedger, failedLinks, 0)
	wikiEqual(t, "peer ledger unchanged after conflict", f.ledger(t, "/b"), beforeB)
	r := f.put(t, adminHeaders(), wikiPage, req, http.StatusOK)
	if r.Document == nil || r.Document.Version != 1 {
		t.Fatalf("exact replay did not commit v1: %+v", r)
	}
	bound := wikiBindings(t, r.Document.ContentMarkdown)[0]
	if bound.ClaimID != claimID || bound.LinkID != linkID {
		t.Fatalf("exact replay changed deterministic IDs: %+v", bound)
	}
	wikiEqual(t, "exact replay introduced no extra ledger rows", f.ledger(t, "/a"), failedLedger)
	wikiEqual(t, "exact replay reused link rows", f.links(t), failedLinks)
}

func wikiReplayAfterLedgerRetraction(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   domain.TombstoneTargetKind
		target string
	}{
		{"retired claim", domain.TargetClaim, "clm-wiki-" + wikiPage + "-v1-0"},
		{"retired observation", domain.TargetObservation, "obs-wiki-" + wikiPage + "-v1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWikiFixture(t)
			req := server.WikiPutReq{ContentMarkdown: wikiRel, Summary: "First failed attempt"}
			f.store.failPut.Store(true)
			v2Call(t, f.testAPI, http.MethodPut, wikiAPI+wikiPage, adminHeaders(), req, http.StatusInternalServerError)
			if f.store.failPut.Load() {
				t.Fatal("request never reached document commit")
			}
			failedLedger := f.ledger(t, "/a")
			if tc.kind == domain.TargetClaim {
				if _, ok := failedLedger.Claims[tc.target]; !ok {
					t.Fatalf("failed attempt did not record claim %s: %+v", tc.target, failedLedger.Claims)
				}
			}
			if tc.kind == domain.TargetObservation {
				if _, ok := failedLedger.Observations[tc.target]; !ok {
					t.Fatalf("failed attempt did not record observation %s: %+v", tc.target, failedLedger.Observations)
				}
			}
			beforeB := f.ledger(t, "/b")
			stage6Retract(t, f.testAPI, "/a", tc.kind, tc.target)
			changed, changedLinks := f.ledger(t, "/a"), f.links(t)
			if tc.kind == domain.TargetClaim && domain.IsClaimActive(changed, tc.target, 0) {
				t.Fatalf("fixture failed to retire claim %s", tc.target)
			}
			if tc.kind == domain.TargetObservation && domain.IsObservationActive(changed, tc.target, 0) {
				t.Fatalf("fixture failed to retire observation %s", tc.target)
			}
			status, raw := f.do(t, http.MethodPut, wikiAPI+wikiPage, adminHeaders(), req)
			assertAPIError(t, status, http.StatusConflict, "CONFLICT", raw)
			f.assertUnchanged(t, collab.WikiDocument{}, changed, changedLinks, 0)
			wikiEqual(t, "peer ledger unchanged", f.ledger(t, "/b"), beforeB)
		})
	}
}

func wikiReplayCountermandedTombstone(t *testing.T) {
	f := newWikiFixture(t)
	doc := f.publish(t, wikiPage, 0, wikiRel)
	old := wikiBindings(t, doc.ContentMarkdown)[0]
	if old.ClaimID == "" || old.LinkID == "" {
		t.Fatalf("fixture relation missing composite anchors: %+v", old)
	}
	stage6Retract(t, f.testAPI, "/a", domain.TargetClaim, old.ClaimID)
	if domain.IsClaimActive(f.ledger(t, "/a"), old.ClaimID, 0) {
		t.Fatal("governance retraction did not retire the claim")
	}
	stage6Retract(t, f.testAPI, "/a", domain.TargetTombstone, "tomb-"+old.ClaimID)
	if !domain.IsClaimActive(f.ledger(t, "/a"), old.ClaimID, 0) {
		t.Fatal("countermanding the tombstone did not reactivate the claim")
	}
	r := f.put(t, adminHeaders(), wikiPage, server.WikiPutReq{
		BaseVersion:     1,
		ContentMarkdown: "## Updated\n" + wikiLocal,
		RetractLinks:    []collab.RetractLinkSpec{{Kind: collab.RetractPeerLink, LinkID: old.LinkID, Reason: "retire old link"}},
	}, http.StatusOK)
	if r.Document == nil || r.Document.Version != 2 {
		t.Fatalf("planned retraction did not publish: %+v", r)
	}
	after := f.ledger(t, "/a")
	if domain.IsClaimActive(after, old.ClaimID, 0) {
		t.Fatalf("countermanded tombstone suppressed the planned retraction: %+v", after.Tombstones)
	}
}

func wikiApprovalCancellationRelease(t *testing.T) {
	for _, seam := range []string{"actor", "commit"} {
		t.Run(seam, func(t *testing.T) {
			f := newWikiFixture(t)
			f.publish(t, wikiPage, 0, "## Initial")
			p := f.submit(t, server.WikiPutReq{BaseVersion: 1, ContentMarkdown: wikiLocal})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if seam == "actor" {
				f.actor.fail.Store(true)
				f.actor.onFault = func(context.Context) { cancel() }
			} else {
				f.store.beforeCommit = func(context.Context) { cancel() }
			}
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, wikiReviewPath(p),
				strings.NewReader(`{"approve":true,"comment":"Canceled review"}`))
			req.Header.Set("Content-Type", "application/json")
			for key, value := range adminHeaders() {
				req.Header.Set(key, value)
			}
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)
			f.actor.onFault = nil
			f.actor.fail.Store(false)
			f.store.beforeCommit = nil
			f.proposalStatus(t, p, collab.ProposalPending)
			f.approve(t, p)
		})
	}
}

func wikiApprovalReleaseFailure(t *testing.T) {
	f := newWikiFixture(t)
	f.publish(t, wikiPage, 0, "## Initial")
	p := f.submit(t, server.WikiPutReq{BaseVersion: 1, ContentMarkdown: wikiLocal})
	// The first cleanup exhausts all retries and the first recovery attempt
	// still sees the simulated writer lock.
	f.store.releaseFailures.Store(4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.store.beforeCommit = func(context.Context) { cancel() }
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, wikiReviewPath(p),
		strings.NewReader(`{"approve":true,"comment":"Canceled review"}`))
	req.Header.Set("Content-Type", "application/json")
	for key, value := range adminHeaders() {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	f.store.beforeCommit = nil
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("review with unreleased lease = %d %s, want 500", rec.Code, rec.Body.String())
	}
	f.proposalStatus(t, p, collab.ProposalApproving)
	if left := f.store.releaseFailures.Load(); left != 1 {
		t.Fatalf("first cleanup did not exhaust retries: %d failures left", left)
	}
	f.approve(t, p)
	if left := f.store.releaseFailures.Load(); left >= 0 {
		t.Fatalf("recovery did not observe the transient release failure clearing: %d left", left)
	}
}

func wikiApprovalReviewerHandoff(t *testing.T) {
	f := newWikiFixture(t)
	f.publish(t, wikiPage, 0, "## Initial")
	p := f.submit(t, server.WikiPutReq{BaseVersion: 1, ContentMarkdown: wikiLocal})
	grantTestPermission(t, f.testAPI, adminHeaders(), "/a", "user:carol", 7)
	f.store.failCommit.Store(true)
	v2Call(t, f.testAPI, http.MethodPost, wikiReviewPath(p), adminHeaders(),
		server.WikiReviewReq{Approve: true, Comment: "First governor"}, http.StatusInternalServerError)
	if f.store.failCommit.Load() {
		t.Fatal("first review never reached document commit")
	}
	f.proposalStatus(t, p, collab.ProposalPending)
	failedLedger, failedLinks := f.ledger(t, "/a"), f.links(t)
	obsID := "obs-wiki-" + wikiPage + "-v2"
	obs, ok := failedLedger.Observations[obsID]
	if !ok || obs.Author.IdentityID != "user:admin" {
		t.Fatalf("first actor write not attributed to first reviewer: %+v", failedLedger.Observations)
	}
	carol := headersFor(protocol.PrincipalUser, "user:carol")
	raw := v2Call(t, f.testAPI, http.MethodPost, wikiReviewPath(p), carol,
		server.WikiReviewReq{Approve: true, Comment: "Handoff approval"}, http.StatusOK)
	r := stage6Decode[server.WikiReviewResp](t, raw)
	if r.Document == nil || r.Document.Version != 2 || r.Document.AuthorPrincipal.IdentityID != "user:carol" {
		t.Fatalf("handoff document unexpected: %+v", r.Document)
	}
	if r.Proposal.Status != collab.ProposalApproved || r.Proposal.ReviewedBy == nil ||
		r.Proposal.ReviewedBy.IdentityID != "user:carol" || r.Proposal.ReviewComment != "Handoff approval" {
		t.Fatalf("handoff review attribution unexpected: %+v", r.Proposal)
	}
	f.proposalStatus(t, p, collab.ProposalApproved)
	wikiEqual(t, "handoff introduced no duplicate rows", f.ledger(t, "/a"), failedLedger)
	wikiEqual(t, "handoff kept link rows", f.links(t), failedLinks)
	if got := f.ledger(t, "/a").Observations[obsID].Author.IdentityID; got != "user:admin" {
		t.Fatalf("handoff rewrote actor row author: %q", got)
	}
	firstDoc, err := f.store.GetWikiDocument(t.Context(), wikiPage, 1)
	if err != nil || firstDoc.ContentMarkdown != "## Initial" {
		t.Fatalf("handoff altered base document: %+v, %v", firstDoc, err)
	}
	secondDoc, err := f.store.GetWikiDocument(t.Context(), wikiPage, 2)
	if err != nil || secondDoc.AuthorPrincipal.IdentityID != "user:carol" {
		t.Fatalf("handoff document not committed once: %+v, %v", secondDoc, err)
	}
	if _, err := f.store.GetWikiDocument(t.Context(), wikiPage, 3); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("handoff appended an extra document version: %v", err)
	}
}

func wikiApprovalRestartReclaim(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "collab.sqlite")
	f := newWikiFixtureWithDB(t, dbPath)
	admin := adminHeaders()
	f.publish(t, wikiPage, 0, "## Initial")
	p := f.submit(t, server.WikiPutReq{BaseVersion: 1, ContentMarkdown: wikiLocal})
	grantTestPermission(t, f.testAPI, admin, "/a", "user:carol", 7)
	// Exhaust all cleanup attempts so the persisted row remains APPROVING.
	f.store.releaseFailures.Store(3)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.store.beforeCommit = func(context.Context) { cancel() }
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, wikiReviewPath(p),
		strings.NewReader(`{"approve":true,"comment":"Canceled before restart"}`))
	req.Header.Set("Content-Type", "application/json")
	for key, value := range admin {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	f.store.beforeCommit = nil
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("review with exhausted release = %d %s, want 500", rec.Code, rec.Body.String())
	}
	f.proposalStatus(t, p, collab.ProposalApproving)

	// Restart against the same SQLite file; the new handler has no in-memory
	// abandoned lease token, but the persisted lease can still be reclaimed.
	f.restart(t, dbPath)
	carol := headersFor(protocol.PrincipalUser, "user:carol")
	status, raw := f.do(t, http.MethodPost, wikiReviewPath(p), carol,
		server.WikiReviewReq{Approve: true, Comment: "Before lease expiry"})
	assertAPIError(t, status, http.StatusConflict, server.ErrCodeProposalNotPending, raw)
	f.proposalStatus(t, p, collab.ProposalApproving)

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE wiki_proposals SET lease_expires_at = ? WHERE proposal_id = ?`,
		"2000-01-01T00:00:00.000000000Z", p.ProposalID); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	raw = v2Call(t, f.testAPI, http.MethodPost, wikiReviewPath(p), carol,
		server.WikiReviewReq{Approve: true, Comment: "Recovered after restart"}, http.StatusOK)
	r := stage6Decode[server.WikiReviewResp](t, raw)
	if r.Document == nil || r.Document.Version != 2 ||
		r.Proposal.Status != collab.ProposalApproved || r.Proposal.ReviewedBy == nil ||
		r.Proposal.ReviewedBy.IdentityID != "user:carol" {
		t.Fatalf("restart recovery result unexpected: %+v", r)
	}
	f.proposalStatus(t, p, collab.ProposalApproved)
	reclaimed, err := f.store.ReclaimStaleProposalApproval(t.Context(), p.ProposalID)
	if err != nil {
		t.Fatal(err)
	}
	if reclaimed {
		t.Fatal("stale reclaim changed an APPROVED proposal")
	}
	f.proposalStatus(t, p, collab.ProposalApproved)
}

func wikiApprovalDistinctProposalReplay(t *testing.T) {
	f := newWikiFixture(t)
	admin := adminHeaders()
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	carol := headersFor(protocol.PrincipalUser, "user:carol")
	f.publish(t, wikiPage, 0, "## Initial")
	grantTestPermission(t, f.testAPI, admin, "/a", "user:bob", 3)
	grantTestPermission(t, f.testAPI, admin, "/a", "user:carol", 7)
	grantTestPermission(t, f.testAPI, admin, "/b", "user:carol", 1)
	proposalA := f.submit(t, server.WikiPutReq{
		BaseVersion: 1, ContentMarkdown: wikiLocal + "\n" + wikiRel, Summary: "Add claim and relation",
	})
	respB := stage6Decode[server.WikiPutResp](t, v2Call(t, f.testAPI, http.MethodPut, wikiAPI+wikiPage, bob,
		server.WikiPutReq{BaseVersion: 1, ContentMarkdown: wikiLocal, Summary: "Add only first claim"}, http.StatusAccepted))
	if respB.Proposal == nil || respB.Proposal.Status != collab.ProposalPending {
		t.Fatalf("second proposal was not pending: %+v", respB)
	}
	proposalB := *respB.Proposal

	f.store.failCommit.Store(true)
	v2Call(t, f.testAPI, http.MethodPost, wikiReviewPath(proposalA), admin,
		server.WikiReviewReq{Approve: true, Comment: "Failed commit after actor write"}, http.StatusInternalServerError)
	if f.store.failCommit.Load() {
		t.Fatal("first proposal never reached document commit")
	}
	f.proposalStatus(t, proposalA, collab.ProposalPending)
	failedLedger, failedLinks := f.ledger(t, "/a"), f.links(t)
	claimX := "clm-wiki-" + wikiPage + "-v2-0"
	claimY := "clm-wiki-" + wikiPage + "-v2-1"
	if !domain.IsClaimActive(failedLedger, claimX, 0) || !domain.IsClaimActive(failedLedger, claimY, 0) {
		t.Fatalf("first proposal did not write both claims: %+v", failedLedger.Claims)
	}

	status, raw := f.do(t, http.MethodPost, wikiReviewPath(proposalB), carol,
		server.WikiReviewReq{Approve: true, Comment: "Attempt second proposal"})
	assertAPIError(t, status, http.StatusConflict, "CONFLICT", raw)
	f.proposalStatus(t, proposalB, collab.ProposalPending)
	f.proposalStatus(t, proposalA, collab.ProposalPending)
	wikiEqual(t, "distinct proposal did not mutate ledger", f.ledger(t, "/a"), failedLedger)
	wikiEqual(t, "distinct proposal did not mutate links", f.links(t), failedLinks)
	latest, err := f.store.GetWikiDocument(t.Context(), wikiPage, 0)
	if err != nil || latest.Version != 1 {
		t.Fatalf("second proposal published a document: %+v, %v", latest, err)
	}

	raw = v2Call(t, f.testAPI, http.MethodPost, wikiReviewPath(proposalA), carol,
		server.WikiReviewReq{Approve: true, Comment: "Complete original proposal"}, http.StatusOK)
	r := stage6Decode[server.WikiReviewResp](t, raw)
	if r.Document == nil || r.Document.Version != 2 || r.Proposal.Status != collab.ProposalApproved ||
		r.Proposal.ReviewedBy == nil || r.Proposal.ReviewedBy.IdentityID != "user:carol" {
		t.Fatalf("original proposal handoff result unexpected: %+v", r)
	}
	wikiEqual(t, "original proposal reused existing ledger rows", f.ledger(t, "/a"), failedLedger)
	wikiEqual(t, "original proposal reused existing links", f.links(t), failedLinks)
}

func wikiHydrationSkipsUnrelatedSpace(t *testing.T) {
	f := newWikiFixture(t)
	f.publish(t, wikiPage, 0, wikiLocal)
	defer f.actor.failQueryPath.Store("")
	f.actor.failQueryPath.Store("/a")
	v2Call(t, f.testAPI, http.MethodGet, wikiAPI+wikiPage, adminHeaders(), nil, http.StatusInternalServerError)
	f.actor.failQueryPath.Store("/b")
	raw := v2Call(t, f.testAPI, http.MethodGet, wikiAPI+wikiPage, adminHeaders(), nil, http.StatusOK)
	view := stage6Decode[server.WikiReadResp](t, raw)
	if view.Version != 1 || !strings.Contains(view.ContentMarkdown, "flagged") {
		t.Fatalf("unrelated space outage affected hydration: %+v", view)
	}
}

func wikiRelationScalarRoles(t *testing.T) {
	f := newWikiFixture(t)
	admin := adminHeaders()
	v2ApplyMutation(t, f.testAPI, admin, "/", "scalar relation predicates", domain.WriteMutation{Terms: []domain.TermDef{
		spaceTerm("has_label", domain.TermPredicate, []domain.RoleDef{
			{Name: "who", EntityKind: "person"}, {Name: "label", EntityKind: "string"},
		}, false),
		spaceTerm("label_of", domain.TermPredicate, []domain.RoleDef{
			{Name: "label", EntityKind: "string"}, {Name: "who", EntityKind: "person"},
		}, false),
	}}, http.StatusOK)
	before, beforeB, links := f.ledger(t, "/a"), f.ledger(t, "/b"), f.links(t)
	for _, body := range []string{
		"[[rel:has_label->" + wikiPeer + "]]",
		"[[rel:label_of->" + wikiPeer + "]]",
	} {
		status, raw := f.do(t, http.MethodPut, wikiAPI+wikiPage, admin, server.WikiPutReq{
			ContentMarkdown: "## Edit\n" + body,
		})
		wikiAssert400(t, status, raw)
		f.assertUnchanged(t, collab.WikiDocument{}, before, links, 0)
		wikiEqual(t, "peer ledger unchanged", f.ledger(t, "/b"), beforeB)
	}
	r := f.put(t, admin, wikiPage, server.WikiPutReq{ContentMarkdown: "## Edit\n[[claim:has_label(self,\"label\")]]"}, http.StatusOK)
	if r.Document == nil {
		t.Fatalf("scalar claim was not published: %+v", r)
	}
	bound := wikiBindings(t, r.Document.ContentMarkdown)[0]
	ledger := f.ledger(t, "/a")
	claim, ok := ledger.Claims[bound.ClaimID]
	if !ok || claim.Predicate != "has_label" || !slices.Equal(claim.ArgMentionIDs, []string{wikiPage, "label"}) {
		t.Fatalf("scalar claim missing from ledger: %+v", claim)
	}
}

func wikiIncomingMixedKinds(t *testing.T) {
	f := newWikiFixture(t)
	admin := adminHeaders()
	const projectID = "project:report"
	v2ApplyMutation(t, f.testAPI, admin, "/", "mixed kind relation predicate", domain.WriteMutation{Terms: []domain.TermDef{
		spaceTerm("project", domain.TermEntityKind, nil, false),
		spaceTerm("project_flag", domain.TermPredicate, []domain.RoleDef{
			{Name: "who", EntityKind: "project"},
		}, false),
		spaceTerm("references", domain.TermPredicate, []domain.RoleDef{
			{Name: "from", EntityKind: "project"}, {Name: "to", EntityKind: "person"},
		}, false),
	}}, http.StatusOK)
	v2ApplyFact(t, f.testAPI, admin, "/b", "obs-project", "claim-project", "project_flag",
		domain.PolarityPositive, adminPrincipal, v2Arg{ID: projectID, Kind: "project", Surface: "report"})
	stage6Public(t, f.testAPI, "/b", projectID)
	r := f.put(t, admin, wikiPage, server.WikiPutReq{ContentMarkdown: "## Edit\n[[rel:references<-" + projectID + "]]"}, http.StatusOK)
	if r.Document == nil {
		t.Fatalf("mixed-kind incoming relation was not published: %+v", r)
	}
	bound := wikiBindings(t, r.Document.ContentMarkdown)[0]
	link, ok := f.links(t)[bound.LinkID]
	if !ok || link.SourceEntityID != projectID || link.TargetEntityID != wikiPage || link.Predicate != "references" {
		t.Fatalf("incoming mixed-kind link = %+v, ok=%v", link, ok)
	}
}

func wikiProposalVisibility(t *testing.T) {
	f := newWikiFixture(t)
	first := f.publish(t, wikiPage, 0, wikiRel)
	old := wikiBindings(t, first.ContentMarkdown)[0]
	const hiddenReason = "retire confidential fieldwork attribution"
	p := f.submit(t, server.WikiPutReq{BaseVersion: 1, ContentMarkdown: "## Public proposal\n[[!rel:partners->" + wikiPeer + "]]\n" + wikiLocal,
		RetractLinks: []collab.RetractLinkSpec{{Kind: collab.RetractPeerLink, LinkID: old.LinkID, Reason: hiddenReason}},
	})
	for _, row := range []collab.WikiProposal{
		{ProposalID: "already-rejected", EntityID: wikiPage, Status: collab.ProposalRejected},
		{ProposalID: "other-page", EntityID: wikiOther, Status: collab.ProposalPending},
	} {
		row.AuthorPrincipal = p.AuthorPrincipal
		row.ProposedMarkdown = "Filter control row"
		created, err := f.store.CreateWikiProposal(t.Context(), row)
		if err != nil {
			t.Fatal(err)
		}
		if row.Status == collab.ProposalRejected && created.Status != row.Status {
			if _, err := f.store.RejectWikiProposal(t.Context(), created.ProposalID, adminPrincipal, "filter control"); err != nil {
				t.Fatal(err)
			}
		}
	}
	listPath := wikiAPI + "proposals?" + url.Values{"entity_id": {wikiPage}, "space": {"/a"}, "status": {"PENDING"}}.Encode()
	raw := v2Call(t, f.testAPI, http.MethodGet, listPath, adminHeaders(), nil, http.StatusOK)
	full := stage6Decode[server.WikiProposalsResp](t, raw).Proposals
	if len(full) != 1 || full[0].ProposalID != p.ProposalID || len(full[0].PendingLedgerAdds) != 2 || len(full[0].RetractLinks) != 1 || !strings.Contains(full[0].ProposedMarkdown, wikiPeer) {
		t.Fatalf("unredacted filtered response: %s", raw)
	}
	for _, query := range []url.Values{
		{"space": {"/a"}, "status": {"PENDING"}},
		{"entity_id": {wikiPage}, "status": {"PENDING"}},
		{"entity_id": {wikiPage}, "status": {"REJECTED"}},
	} {
		rows := stage6Decode[server.WikiProposalsResp](t, v2Call(t, f.testAPI, http.MethodGet, wikiAPI+"proposals?"+query.Encode(), adminHeaders(), nil, http.StatusOK)).Proposals
		want := p.ProposalID
		if query.Get("status") == "REJECTED" {
			want = "already-rejected"
		}
		if len(rows) != 1 || rows[0].ProposalID != want {
			t.Fatalf("filter %s = %+v, want %s only", query.Encode(), rows, want)
		}
	}
	f.move(t, wikiPeer, "/b", "/vault", "PRIVATE")
	raw = v2Call(t, f.testAPI, http.MethodGet, listPath, wikiEditor, nil, http.StatusOK)
	stage6NoLeak(t, raw, wikiPeer, old.ClaimID, hiddenReason, "/vault")
	rows := stage6Decode[server.WikiProposalsResp](t, raw).Proposals
	if len(rows) != 1 || rows[0].ProposalID != p.ProposalID || !strings.Contains(rows[0].ProposedMarkdown, "Public proposal") || !slices.ContainsFunc(rows[0].PendingLedgerAdds, func(a collab.PendingLedgerAddSpec) bool { return a.Predicate == "flagged" }) {
		t.Fatalf("redacted proposal lost readable content: %s", raw)
	}
	outsider := headersFor(protocol.PrincipalUser, "user:wiki-outsider")
	status, raw := f.do(t, http.MethodGet, listPath, outsider, nil)
	if status != http.StatusForbidden && status != http.StatusNotFound && (status != http.StatusOK || len(stage6Decode[server.WikiProposalsResp](t, raw).Proposals) != 0) {
		t.Fatalf("unreadable proposal list: %d %s", status, raw)
	}
	stage6NoLeak(t, raw, p.ProposalID, "Public proposal", wikiPeer, hiddenReason)
}

func wikiRetryRoot(t *testing.T) {
	f := newWikiFixture(t)
	req := server.WikiPutReq{ContentMarkdown: wikiRel, Summary: "Retry the same edit"}
	baseline := f.ledger(t, "/a")
	f.store.failPut.Store(true)
	v2Call(t, f.testAPI, http.MethodPut, wikiAPI+wikiPage, adminHeaders(), req, http.StatusInternalServerError)
	if f.store.failPut.Load() {
		t.Fatal("request never reached document commit")
	}
	if doc, err := f.store.GetWikiDocument(t.Context(), wikiPage, 0); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("failed commit left document %+v: %v", doc, err)
	}
	failedLedger, failedLinks := f.ledger(t, "/a"), f.links(t)
	wikiEqual(t, "ledger completed before failed commit", len(failedLedger.Claims)-len(baseline.Claims), 1)
	wikiEqual(t, "catalog completed before failed commit", len(failedLinks), 1)
	r := f.put(t, adminHeaders(), wikiPage, req, http.StatusOK)
	if r.Document == nil || r.Document.Version != 1 {
		t.Fatalf("retry did not commit v1: %+v", r)
	}
	p := wikiBindings(t, r.Document.ContentMarkdown)[0]
	after := f.ledger(t, "/a")
	wikiEqual(t, "replay introduced no extra ledger rows", after, failedLedger)
	wikiEqual(t, "replay reused link ID", f.links(t), failedLinks)
	if !domain.IsClaimActive(after, p.ClaimID, 0) || after.Claims[p.ClaimID].ObsID != p.ObservationID {
		t.Fatalf("committed binding is not backed by an active claim: %+v", p)
	}
	wikiEqual(t, "exactly one independent root", domain.ResolveIndependentRoots(after, after.Claims[p.ClaimID].ObsID, 0), []string{"obs-wiki-" + wikiPage + "-v1"})
}

func (f *wikiFixture) proposalStatus(t *testing.T, p collab.WikiProposal, want collab.ProposalStatus) {
	t.Helper()
	got, err := f.store.GetWikiProposal(t.Context(), p.ProposalID)
	if err != nil {
		t.Fatal(err)
	}
	wikiEqual(t, "persisted proposal status", got.Status, want)
}

func wikiRetryApproval(t *testing.T) {
	for _, which := range []string{"actor", "commit"} {
		t.Run(which, func(t *testing.T) {
			f := newWikiFixture(t)
			doc := f.publish(t, wikiPage, 0, "## Initial")
			p := f.submit(t, server.WikiPutReq{BaseVersion: 1, ContentMarkdown: wikiLocal})
			before, links := f.ledger(t, "/a"), f.links(t)
			assertLease := func(ctx context.Context) {
				leased, err := f.store.GetWikiProposal(ctx, p.ProposalID)
				if err != nil || leased.Status != collab.ProposalApproving {
					t.Errorf("wanted an active approval lease at %s seam: %+v, %v", which, leased, err)
				}
			}
			fault := &f.actor.fail
			f.actor.onFault = assertLease
			if which == "commit" {
				f.store.beforeCommit = assertLease
				fault = &f.store.failCommit
			}
			fault.Store(true)
			v2Call(t, f.testAPI, http.MethodPost, wikiReviewPath(p), adminHeaders(), server.WikiReviewReq{Approve: true, Comment: "Retry this approval"}, http.StatusInternalServerError)
			if fault.Load() {
				t.Fatalf("approval never reached the %s fault", which)
			}
			f.proposalStatus(t, p, collab.ProposalPending)
			afterFault := f.ledger(t, "/a")
			if which == "actor" {
				wikiEqual(t, "failed actor mutation", afterFault, before)
			}
			f.assertUnchanged(t, doc, afterFault, links, 1)
			f.approve(t, p)
			if which == "commit" {
				wikiEqual(t, "approval retry reused ledger rows", f.ledger(t, "/a"), afterFault)
			}
		})
	}
}

func wikiCompetingReview(t *testing.T) {
	f := newWikiFixture(t)
	f.publish(t, wikiPage, 0, "## Initial")
	p := f.submit(t, server.WikiPutReq{BaseVersion: 1, ContentMarkdown: wikiLocal})
	grantTestPermission(t, f.testAPI, adminHeaders(), "/a", "user:carol", 7)
	held, commit := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(commit) })
	defer release()
	var firstCommit atomic.Bool
	f.store.beforeCommit = func(context.Context) {
		if firstCommit.CompareAndSwap(false, true) {
			close(held)
			<-commit
		}
	}
	review := func(reviewer map[string]string, result chan<- int) {
		status, _ := stage6Record(t, f.handler, http.MethodPost, wikiReviewPath(p), reviewer, server.WikiReviewReq{Approve: true, Comment: "Concurrent decision"})
		result <- status
	}
	first, second := make(chan int, 1), make(chan int, 1)
	timeout := time.After(10 * time.Second)
	go review(adminHeaders(), first)
	select {
	case <-held:
	case status := <-first:
		t.Fatalf("first review returned %d without reaching commit", status)
	case <-timeout:
		t.Fatal("first review did not reach commit")
	}
	f.proposalStatus(t, p, collab.ProposalApproving)
	go review(headersFor(protocol.PrincipalUser, "user:carol"), second)
	// The second response must arrive while the first approval still holds its lease.
	select {
	case status := <-second:
		if status < 400 || status >= 500 {
			t.Errorf("second review returned %d while the lease was held; want a client rejection", status)
		}
	case <-timeout:
		t.Fatal("second review did not return while the first held the lease")
	}
	release()
	select {
	case status := <-first:
		wikiEqual(t, "first review status", status, http.StatusOK)
	case <-timeout:
		t.Fatal("first review did not return after allowing commit")
	}
	f.proposalStatus(t, p, collab.ProposalApproved)
	doc, err := f.store.GetWikiDocument(t.Context(), wikiPage, 0)
	if err != nil || doc.Version != 2 {
		t.Fatalf("competing reviews committed %+v: %v", doc, err)
	}
}

func wikiReviewRevalidation(t *testing.T) {
	for _, scenario := range []string{"move to a different owner", "base version advances"} {
		t.Run(scenario, func(t *testing.T) {
			f := newWikiFixture(t)
			latest := f.publish(t, wikiPage, 0, "## Initial")
			p := f.submit(t, server.WikiPutReq{BaseVersion: 1, ContentMarkdown: wikiLocal})
			reviewer := adminHeaders()
			moved := scenario == "move to a different owner"
			if moved {
				grantTestPermission(t, f.testAPI, adminHeaders(), "/a", "user:carol", 7)
				reviewer = headersFor(protocol.PrincipalUser, "user:carol")
				f.move(t, wikiPage, "/a", "/vault", "PRIVATE")
			} else {
				latest = f.publish(t, wikiPage, 1, "## Independently published version")
			}
			before, beforeVault, links := f.ledger(t, "/a"), f.ledger(t, "/vault"), f.links(t)
			status, raw := f.do(t, http.MethodPost, wikiReviewPath(p), reviewer, server.WikiReviewReq{Approve: true, Comment: "Revalidate"})
			if moved {
				if status != http.StatusForbidden && status != http.StatusNotFound {
					t.Fatalf("previous governor can still review moved page: %d %s", status, raw)
				}
				stage6NoLeak(t, raw, "/vault")
			} else {
				assertAPIError(t, status, http.StatusConflict, server.ErrCodeStaleWikiVersion, raw)
			}
			f.proposalStatus(t, p, collab.ProposalPending)
			f.assertUnchanged(t, latest, before, links, 1)
			wikiEqual(t, "destination ledger unchanged", f.ledger(t, "/vault"), beforeVault)
		})
	}
}

func wikiDraftVisibility(t *testing.T) {
	f := newWikiFixture(t)
	admin := adminHeaders()
	const privateDraft, adminDraft = "private editor working copy", "administrator working copy"
	for _, row := range []struct {
		caller map[string]string
		text   string
	}{{wikiEditor, privateDraft}, {admin, adminDraft}} {
		v2Call(t, f.testAPI, http.MethodPut, wikiDraftPath(wikiPage), row.caller, server.DraftPutReq{ContentMarkdown: row.text}, http.StatusOK)
	}
	r := stage6Decode[server.DraftsResp](t, v2Call(t, f.testAPI, http.MethodGet, wikiDrafts, wikiEditor, nil, http.StatusOK))
	if len(r.Drafts) != 1 || r.Drafts[0].EntityID != wikiPage || r.Drafts[0].OwnerUserID != "user:alice" || r.Drafts[0].ContentMarkdown != privateDraft {
		t.Fatalf("draft list ignored principal ownership: %+v", r)
	}
	f.move(t, wikiPage, "/a", "/vault", "PRIVATE")
	raw := v2Call(t, f.testAPI, http.MethodGet, wikiDrafts, wikiEditor, nil, http.StatusOK)
	stage6NoLeak(t, raw, wikiPage, privateDraft, adminDraft)
	wikiEqual(t, "moved draft hidden from list", len(stage6Decode[server.DraftsResp](t, raw).Drafts), 0)
	raw = v2Call(t, f.testAPI, http.MethodGet, wikiDraftPath(wikiPage), wikiEditor, nil, http.StatusNotFound)
	stage6NoLeak(t, raw, privateDraft, adminDraft, "/vault")
	stored, err := f.store.GetUserDraft(t.Context(), "user:alice", wikiPage)
	if err != nil || stored.ContentMarkdown != privateDraft {
		t.Fatalf("move destroyed the hidden draft: %+v, %v", stored, err)
	}
	r = stage6Decode[server.DraftsResp](t, v2Call(t, f.testAPI, http.MethodGet, wikiDrafts, admin, nil, http.StatusOK))
	if len(r.Drafts) != 1 || r.Drafts[0].ContentMarkdown != adminDraft {
		t.Fatalf("administrator's readable draft lost: %+v", r)
	}
}

func wikiAgentModes(t *testing.T) {
	for _, tc := range []struct {
		mode   domain.AgentMode
		status int
	}{
		{domain.AgentModeReadOnly, http.StatusForbidden}, {domain.AgentModeAutopilot, http.StatusOK}, {domain.AgentModeReviewRequired, http.StatusAccepted},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			f := newWikiFixture(t)
			f.mode(t, tc.mode)
			before, links := f.ledger(t, "/a"), f.links(t)
			req := server.WikiPutReq{ContentMarkdown: "[[claim:flagged(self)@obs:obs-page]]", Summary: "Agent with active evidence"}
			status, raw := f.do(t, http.MethodPut, wikiAPI+wikiPage, agentHeaders("batch-wiki-mode"), req)
			if status != tc.status {
				t.Fatalf("agent Wiki put: %d %s, want %d", status, raw, tc.status)
			}
			switch tc.mode {
			case domain.AgentModeReadOnly:
				assertAPIError(t, status, tc.status, "AGENT_MODE_READ_ONLY", raw)
				f.assertUnchanged(t, collab.WikiDocument{}, before, links, 0)
			case domain.AgentModeReviewRequired:
				r := stage6Decode[server.WikiPutResp](t, raw)
				if r.Document != nil || r.Proposal == nil || r.Proposal.Status != collab.ProposalPending || r.Proposal.AuthorPrincipal.Kind != protocol.PrincipalAgent {
					t.Fatalf("agent proposal unexpected: %s", raw)
				}
				f.assertUnchanged(t, collab.WikiDocument{}, before, links, 1)
			case domain.AgentModeAutopilot:
				r := stage6Decode[server.WikiPutResp](t, raw)
				if r.Proposal != nil || r.Document == nil || r.Document.Version != 1 || r.Document.AuthorPrincipal.Kind != protocol.PrincipalAgent {
					t.Fatalf("agent publish unexpected: %s", raw)
				}
				p := wikiBindings(t, r.Document.ContentMarkdown)[0]
				after := f.ledger(t, "/a")
				wikiEqual(t, "explicit evidence stays bound", after.Claims[p.ClaimID].ObsID, "obs-page")
				wikiEqual(t, "agent created no fallback observation", after.Observations, before.Observations)
			}
		})
	}
}

func wikiSelfApproval(t *testing.T) {
	f := newWikiFixture(t)
	doc := f.publish(t, wikiPage, 0, "## Initial")
	p := f.submit(t, server.WikiPutReq{BaseVersion: 1, ContentMarkdown: wikiLocal})
	grantTestPermission(t, f.testAPI, adminHeaders(), "/a", "user:alice", 7)
	before, links := f.ledger(t, "/a"), f.links(t)
	v2Call(t, f.testAPI, http.MethodPost, wikiReviewPath(p), wikiEditor, server.WikiReviewReq{Approve: true, Comment: "Approve my proposal"}, http.StatusForbidden)
	f.proposalStatus(t, p, collab.ProposalPending)
	f.assertUnchanged(t, doc, before, links, 1)
	f.approve(t, p)
}

func TestWiki_MentionOnlyRegistrationAndSameAsAliasSecurity(t *testing.T) {
	t.Parallel()

	t.Run("mention_only_entity_in_private_default_space_preserves_private_visibility", func(t *testing.T) {
		t.Parallel()
		f := newWikiFixture(t)
		admin := adminHeaders()
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/spaces/visibility", admin, map[string]any{
			"space_path":                "/vault",
			"package_visibility":        string(domain.VisibilityPrivate),
			"default_object_visibility": string(domain.VisibilityPrivate),
		}, http.StatusOK)
		v2ApplyMutation(t, f.testAPI, admin, "/vault", "register mention-only entity", domain.WriteMutation{
			Observations: []domain.Observation{
				spaceTestObservation("obs-solo-vault", "/vault", "Isolated mention in private space", adminPrincipal),
			},
			Mentions: []domain.ScopedMention{{
				ID:          "person:solo-vault",
				ObsID:       "obs-solo-vault",
				EntityKind:  "person",
				SurfaceText: "Solo Vault Person",
			}},
		}, http.StatusOK)

		catResp := stage6Decode[struct {
			Catalog domain.CatalogState `json:"catalog"`
		}](t, v2Call(t, f.testAPI, http.MethodGet, "/api/v1/catalog", admin, nil, http.StatusOK))
		meta, ok := catResp.Catalog.EntityRegistry["person:solo-vault"]
		if !ok {
			t.Fatalf("mention-only entity missing from EntityRegistry")
		}
		if meta.Visibility != domain.VisibilityPrivate {
			t.Fatalf("mention-only entity visibility = %q, want PRIVATE", meta.Visibility)
		}

		// Admin can reference and read it without redaction; alice cannot.
		f.publish(t, wikiPage, 0, "Ref [[entity:person:solo-vault|Solo]]")
		adminRead := stage6Decode[server.WikiReadResp](t, v2Call(t, f.testAPI, http.MethodGet, wikiAPI+wikiPage, admin, nil, http.StatusOK))
		if adminRead.HasRedactedContent || !strings.Contains(adminRead.ContentMarkdown, "person:solo-vault") {
			t.Fatalf("admin should read mention-only entity without redaction: %+v", adminRead)
		}
		aliceRead := stage6Decode[server.WikiReadResp](t, v2Call(t, f.testAPI, http.MethodGet, wikiAPI+wikiPage, wikiEditor, nil, http.StatusOK))
		if !aliceRead.HasRedactedContent || strings.Contains(aliceRead.ContentMarkdown, "person:solo-vault") {
			t.Fatalf("unauthorized user must see redacted mention-only private entity: %+v", aliceRead)
		}
	})

	t.Run("same_as_alias_resolves_without_redaction_and_allows_subsequent_edits", func(t *testing.T) {
		t.Parallel()
		f := newWikiFixture(t)
		admin := adminHeaders()
		v2ApplyMutation(t, f.testAPI, admin, "/a", "register alias with SAME_AS", domain.WriteMutation{
			Observations: []domain.Observation{
				spaceTestObservation("obs-alias", "/a", "Alias links to page entity", adminPrincipal),
			},
			Mentions: []domain.ScopedMention{{
				ID:          "person:z-alias-hero",
				ObsID:       "obs-alias",
				EntityKind:  "person",
				SurfaceText: "The Man in the Suit",
			}},
			MentionLinks: []domain.MentionLink{{
				ID:             "mlink-alias-hero",
				ObsID:          "obs-alias",
				LeftMentionID:  "person:z-alias-hero",
				RightMentionID: wikiPage,
				Kind:           domain.MentionSameAs,
				Author:         adminPrincipal,
			}},
		}, http.StatusOK)

		f.publish(t, wikiPage, 0, "Tracked [[entity:person:z-alias-hero|Man in the Suit]]")
		readResp := stage6Decode[server.WikiReadResp](t, v2Call(t, f.testAPI, http.MethodGet, wikiAPI+wikiPage, admin, nil, http.StatusOK))
		if readResp.HasRedactedContent {
			t.Fatalf("readable SAME_AS alias should not trigger redaction: %+v", readResp)
		}
		if !strings.Contains(readResp.ContentMarkdown, "person:z-alias-hero") {
			t.Fatalf("alias markdown unexpectedly rewritten: %s", readResp.ContentMarkdown)
		}
		ent, ok := readResp.Entities["person:z-alias-hero"]
		if !ok || ent.CanonicalEntityID != wikiPage {
			t.Fatalf("hydrated alias entity = %+v (ok=%v), want canonical_entity_id=%q", ent, ok, wikiPage)
		}

		// Subsequent PUT v2 must succeed (not fail with PARTIAL_VISIBILITY_EDIT_FORBIDDEN).
		v2Doc := f.publish(t, wikiPage, 1, "Updated [[entity:person:z-alias-hero|Man in the Suit]] v2")
		if v2Doc.Version != 2 {
			t.Fatalf("v2 version = %d, want 2", v2Doc.Version)
		}
	})

	t.Run("same_as_in_readable_space_cannot_bypass_registered_private_vault_entity", func(t *testing.T) {
		t.Parallel()
		f := newWikiFixture(t)
		admin := adminHeaders()
		const vaultSecret = "person:vault-secret"
		v2ApplyMutation(t, f.testAPI, admin, "/vault", "seed private vault entity", domain.WriteMutation{
			Observations: []domain.Observation{
				spaceTestObservation("obs-vault-secret", "/vault", "Vault secret entity", adminPrincipal),
			},
			Mentions: []domain.ScopedMention{{
				ID:          vaultSecret,
				ObsID:       "obs-vault-secret",
				EntityKind:  "person",
				SurfaceText: "Vault Secret",
			}},
		}, http.StatusOK)
		v2ApplyMutation(t, f.testAPI, admin, "/a", "attempt alias of private vault entity", domain.WriteMutation{
			Observations: []domain.Observation{
				spaceTestObservation("obs-bypass-attempt", "/a", "Try linking secret to public page", adminPrincipal),
			},
			MentionLinks: []domain.MentionLink{{
				ID:             "mlink-bypass-vault",
				ObsID:          "obs-bypass-attempt",
				LeftMentionID:  vaultSecret,
				RightMentionID: wikiPage,
				Kind:           domain.MentionSameAs,
				Author:         adminPrincipal,
			}},
		}, http.StatusOK)

		f.publish(t, wikiPage, 0, "Leak check [[entity:"+vaultSecret+"|Secret]]")
		aliceRead := stage6Decode[server.WikiReadResp](t, v2Call(t, f.testAPI, http.MethodGet, wikiAPI+wikiPage, wikiEditor, nil, http.StatusOK))
		if !aliceRead.HasRedactedContent || strings.Contains(aliceRead.ContentMarkdown, vaultSecret) {
			t.Fatalf("SAME_AS in readable space bypassed vault privacy for %q: %+v", vaultSecret, aliceRead)
		}
	})
}
