package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

type draftCollabFixture struct {
	*testAPI
	srv      *server.Server
	dbPath   string
	store    collab.Store
	faults   *faultInjectingDraftStore
	aliceHdr map[string]string
	entityA  string
	entityB  string
}

type faultInjectingDraftStore struct {
	collab.Store
	collabStore collab.DraftCollabStore
	delegations collab.DelegationStore
	failPutCAS  atomic.Bool
	failDelCAS  atomic.Bool
	failDelta   atomic.Bool
	failPatch   atomic.Bool
}

var errInjectedDraftDBFailure = errors.New("injected sqlite draft rollback")

func wrapFaultDraftStore(base collab.Store) *faultInjectingDraftStore {
	cs, _ := base.(collab.DraftCollabStore)
	ds, _ := base.(collab.DelegationStore)
	return &faultInjectingDraftStore{Store: base, collabStore: cs, delegations: ds}
}

func (f *faultInjectingDraftStore) GetUserDraftByID(ctx context.Context, draftID string) (collab.UserDraft, error) {
	return f.collabStore.GetUserDraftByID(ctx, draftID)
}

func (f *faultInjectingDraftStore) UpdateUserDraftByID(ctx context.Context, draftID string, draft collab.UserDraft) (collab.UserDraft, error) {
	return f.collabStore.UpdateUserDraftByID(ctx, draftID, draft)
}

func (f *faultInjectingDraftStore) DeleteUserDraftByID(ctx context.Context, ownerUserID, draftID string) error {
	return f.collabStore.DeleteUserDraftByID(ctx, ownerUserID, draftID)
}

func (f *faultInjectingDraftStore) PutUserDraftCAS(ctx context.Context, req collab.PutDraftCASRequest) (collab.DraftMutationResult, error) {
	if f.failPutCAS.Swap(false) {
		return collab.DraftMutationResult{}, errInjectedDraftDBFailure
	}
	return f.collabStore.PutUserDraftCAS(ctx, req)
}

func (f *faultInjectingDraftStore) DeleteUserDraftCAS(ctx context.Context, ownerUserID, draftID string, expectedRev uint64) error {
	if f.failDelCAS.Swap(false) {
		return errInjectedDraftDBFailure
	}
	return f.collabStore.DeleteUserDraftCAS(ctx, ownerUserID, draftID, expectedRev)
}

func (f *faultInjectingDraftStore) SubmitDraftDelta(ctx context.Context, req collab.SubmitDeltaRequest) (collab.DraftMutationResult, error) {
	if f.failDelta.Swap(false) {
		return collab.DraftMutationResult{}, errInjectedDraftDBFailure
	}
	return f.collabStore.SubmitDraftDelta(ctx, req)
}

func (f *faultInjectingDraftStore) ListDraftDeltas(ctx context.Context, draftID string, afterRev uint64) ([]collab.DraftDelta, collab.UserDraft, error) {
	return f.collabStore.ListDraftDeltas(ctx, draftID, afterRev)
}

func (f *faultInjectingDraftStore) GetDraftReceipt(ctx context.Context, draftID, operationID string, now time.Time) (collab.DraftIdempotencyReceipt, error) {
	return f.collabStore.GetDraftReceipt(ctx, draftID, operationID, now)
}

func (f *faultInjectingDraftStore) ApplySemanticPatch(ctx context.Context, req collab.SemanticPatchRequest) (collab.DraftMutationResult, error) {
	if f.failPatch.Swap(false) {
		return collab.DraftMutationResult{}, errInjectedDraftDBFailure
	}
	return f.collabStore.ApplySemanticPatch(ctx, req)
}

func (f *faultInjectingDraftStore) CreateDelegation(ctx context.Context, req collab.CreateDelegationRequest) (collab.IssuedDelegation, error) {
	return f.delegations.CreateDelegation(ctx, req)
}

func (f *faultInjectingDraftStore) ListDelegations(ctx context.Context, ownerUserID string) ([]collab.DelegationCredential, error) {
	return f.delegations.ListDelegations(ctx, ownerUserID)
}

func (f *faultInjectingDraftStore) GetDelegation(ctx context.Context, ownerUserID, delegationID string) (collab.DelegationCredential, error) {
	return f.delegations.GetDelegation(ctx, ownerUserID, delegationID)
}

func (f *faultInjectingDraftStore) VerifyDelegationToken(ctx context.Context, rawToken string, now time.Time) (collab.DelegationCredential, error) {
	return f.delegations.VerifyDelegationToken(ctx, rawToken, now)
}

func (f *faultInjectingDraftStore) RevokeDelegation(ctx context.Context, ownerUserID, delegationID string, revokedAt time.Time) (collab.DelegationCredential, error) {
	return f.delegations.RevokeDelegation(ctx, ownerUserID, delegationID, revokedAt)
}

func newDraftCollabFixture(t *testing.T, ringLimit int) *draftCollabFixture {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	t.Cleanup(func() {
		_ = cluster.WaitOutboxDrained(testOutboxDrainTimeout)
		_ = cluster.Close()
	})
	dbPath := filepath.Join(t.TempDir(), "draft_collab.db")
	rawStore, err := collab.OpenSQLiteStoreWithOptions(t.Context(), dbPath, collab.SQLiteStoreOptions{
		DeltaRingLimit: ringLimit,
	})
	if err != nil {
		t.Fatalf("OpenSQLiteStoreWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = rawStore.Close() })

	faults := wrapFaultDraftStore(rawStore)
	srv, err := server.NewServer(cluster.Invoker(), server.Options{
		EventPollInterval: 5 * time.Millisecond,
		CollabStore:       faults,
		DelegationStore:   faults,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(srv.Close)

	api := &testAPI{cluster: cluster, handler: srv.Handler()}
	admin := adminHeaders()
	alice := headersFor(protocol.PrincipalUser, "user:alice")

	stage6Setup(t, api, "/sales")
	v2Call(t, api, http.MethodPut, "/api/v1/spaces/mode", admin, map[string]any{
		"space_path": "/sales", "explicit_mode": domain.AgentModeReviewRequired,
	}, http.StatusOK)
	grantTestPermission(t, api, admin, "/sales", "user:alice", int(domain.PermRead|domain.PermWrite|domain.PermGovern))
	v2Call(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin, map[string]any{
		"agent_id": "agent:bot", "max_perm": int(domain.PermRead | domain.PermWrite), "allowed_prefixes": []string{"/sales"},
	}, http.StatusOK)

	entityA, entityB := "person:sales-a", "person:sales-b"
	for _, reg := range []struct{ id, label string }{
		{entityA, "sales-a"},
		{entityB, "sales-b"},
	} {
		stage6Flag(t, api, "/sales", reg.label, reg.id, domain.PolarityPositive)
		v2Call(t, api, http.MethodPut, "/api/v1/entities/"+reg.id+"/settings", admin,
			map[string]any{"space_path": "/sales", "visibility": "PUBLIC", "auto_accept_links": true}, http.StatusOK)
	}
	_ = cluster.WaitOutboxDrained(testOutboxDrainTimeout)

	return &draftCollabFixture{
		testAPI:  api,
		srv:      srv,
		dbPath:   dbPath,
		store:    rawStore,
		faults:   faults,
		aliceHdr: alice,
		entityA:  entityA,
		entityB:  entityB,
	}
}

func (f *draftCollabFixture) journalCursor(t *testing.T) uint64 {
	t.Helper()
	resp := stage6Decode[domain.JournalPollResp](t, v2Call(t, f.testAPI, http.MethodGet,
		"/api/v1/events/poll?after_cursor=0&limit=100", adminHeaders(), nil, http.StatusOK))
	return resp.NextCursor
}

func (f *draftCollabFixture) issueDelegation(t *testing.T, agentID string, scopes []collab.DelegationScope, draftID, spacePrefix string) collab.IssuedDelegation {
	t.Helper()
	return stage6Decode[collab.IssuedDelegation](t, v2Call(t, f.testAPI, http.MethodPost,
		"/api/v1/auth/delegations", f.aliceHdr,
		server.DelegationCreateReq{
			AgentID:     agentID,
			Scopes:      scopes,
			DraftID:     draftID,
			SpacePrefix: spacePrefix,
			TTLSeconds:  3600,
		}, http.StatusCreated))
}

func dialDraftWS(t *testing.T, tsURL, query string, headers map[string]string) (*websocket.Conn, context.Context) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(tsURL, "http") + "/api/v1/ws?" + query
	wsHdr := http.Header{}
	for k, v := range headers {
		wsHdr.Set(k, v)
	}
	wsCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	conn, _, err := websocket.Dial(wsCtx, wsURL, &websocket.DialOptions{HTTPHeader: wsHdr})
	if err != nil {
		t.Fatalf("websocket.Dial(%s): %v", wsURL, err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn, wsCtx
}

func readDraftWSFrame(t *testing.T, ctx context.Context, conn *websocket.Conn) server.DraftCollabFrame {
	t.Helper()
	_, msg, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("conn.Read: %v", err)
	}
	var frame server.DraftCollabFrame
	if err := json.Unmarshal(msg, &frame); err != nil {
		t.Fatalf("unmarshal DraftCollabFrame: %v (raw=%s)", err, string(msg))
	}
	return frame
}

func TestDraftCollabAPI_DeltaAndPatchBroadcastTransientWSWithoutJournalWrite(t *testing.T) {
	t.Parallel()
	f := newDraftCollabFixture(t, 0)

	created := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# Sales Note\n[[state:open*initial|Open]]\n", "v1"), http.StatusOK))
	if created.DraftID == "" || created.DraftRev != 1 || len(created.Outline) != 1 {
		t.Fatalf("unexpected created draft: %+v", created)
	}

	ts := httptest.NewServer(f.srv.Handler())
	t.Cleanup(ts.Close)
	conn, wsCtx := dialDraftWS(t, ts.URL, "draft_id="+created.DraftID, f.aliceHdr)

	cursorBefore := f.journalCursor(t)

	// 1. Submit UTF-16 delta.
	deltaResp := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPost,
		"/api/v1/drafts/"+created.DraftID+"/deltas", f.aliceHdr,
		server.DraftDeltaSubmitReq{
			ExpectedRev: 1,
			Changes:     []collab.SpanChange{{From: 0, To: 12, Insert: "# Updated Note"}},
			OperationID: "op-delta-1",
		}, http.StatusOK))
	if deltaResp.DraftRev != 2 || !strings.HasPrefix(deltaResp.ContentMarkdown, "# Updated Note\n") {
		t.Fatalf("unexpected delta response: %+v", deltaResp)
	}

	frame1 := readDraftWSFrame(t, wsCtx, conn)
	if frame1.Kind != server.FrameDraftUpdated || frame1.DraftID != created.DraftID ||
		frame1.DraftRev != 2 || frame1.EditorPrincipal != "user:alice" || len(frame1.Changes) != 1 {
		t.Fatalf("unexpected WS delta frame: %+v", frame1)
	}

	// 2. Submit atomic semantic patch (replacing the state primitive).
	stateOutline := deltaResp.Outline[0]
	patchResp := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPost,
		"/api/v1/drafts/"+created.DraftID+"/patch", f.aliceHdr,
		server.DraftSemanticPatchReq{
			BaseRev:     2,
			OperationID: "op-patch-1",
			Operations: []collab.PatchOperation{{
				Op:                  collab.PatchOpReplacePrimitive,
				Target:              &collab.PrimitiveTarget{Kind: stateOutline.Kind, ID: stateOutline.ID},
				ExpectedFingerprint: stateOutline.Fingerprint,
				NewMarkdown:         "[[state:open*initial|Open Deal]]",
			}},
		}, http.StatusOK))
	if patchResp.DraftRev != 3 || !strings.Contains(patchResp.ContentMarkdown, "Open Deal") {
		t.Fatalf("unexpected patch response: %+v", patchResp)
	}

	frame2 := readDraftWSFrame(t, wsCtx, conn)
	if frame2.Kind != server.FrameDraftUpdated || frame2.DraftRev != 3 || len(frame2.Changes) == 0 {
		t.Fatalf("unexpected WS patch frame: %+v", frame2)
	}

	// 3. Receipt endpoint returns persisted idempotency receipt.
	receipt := stage6Decode[collab.DraftIdempotencyReceipt](t, v2Call(t, f.testAPI, http.MethodGet,
		"/api/v1/drafts/"+created.DraftID+"/receipts/op-patch-1", f.aliceHdr, nil, http.StatusOK))
	if receipt.OperationID != "op-patch-1" || receipt.ResultRev != 3 {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}

	// 4. Assert ZERO L2 EventJournalActor cursor growth.
	if cursorAfter := f.journalCursor(t); cursorAfter != cursorBefore {
		t.Fatalf("draft WS frames polluted EventJournalActor: before=%d after=%d", cursorBefore, cursorAfter)
	}
}

func TestDraftCollabAPI_HalfFinishedSyntaxReturns200WithDiagnostics(t *testing.T) {
	t.Parallel()
	f := newDraftCollabFixture(t, 0)

	resp := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# WIP\n[[state:open|Open]]\n[[transition:broken", "wip"), http.StatusOK))
	if resp.Publishable {
		t.Fatalf("expected publishable=false for half-finished syntax, got %+v", resp)
	}
	if len(resp.Diagnostics) == 0 || len(resp.Outline) != 1 {
		t.Fatalf("expected non-empty diagnostics and 1 valid outline entry: %+v", resp)
	}
}

func TestDraftCollabAPI_DualCASPublishFreezesImmutableProposalSnapshot(t *testing.T) {
	t.Parallel()
	f := newDraftCollabFixture(t, 0)

	draft := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# Draft rev 1", "rev 1"), http.StatusOK))

	// Advance draft to rev 12.
	for rev := uint64(1); rev < 12; rev++ {
		exp := rev
		draft = stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/drafts/"+draft.DraftID, f.aliceHdr,
			server.DraftCollabPutReq{
				ExpectedRev:     &exp,
				ContentMarkdown: fmt.Sprintf("# Draft rev %d", rev+1),
				Summary:         fmt.Sprintf("rev %d", rev+1),
			}, http.StatusOK))
	}
	if draft.DraftRev != 12 {
		t.Fatalf("expected draft_rev=12, got %d", draft.DraftRev)
	}

	// Issue wiki:publish delegation so agent publishes into REVIEW_REQUIRED queue (202 Accepted).
	issued := f.issueDelegation(t, "agent:bot",
		[]collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite, collab.DelegationScopeWikiPublish},
		draft.DraftID, "")
	botHdr := agentDelegationHeaders("agent:bot", issued.Token)

	pub := stage6Decode[server.WikiPutResp](t, v2Call(t, f.testAPI, http.MethodPost,
		"/api/v1/wiki/"+f.entityA+"/publish-draft", botHdr,
		server.WikiPublishDraftReq{
			DraftID:                 draft.DraftID,
			ExpectedDraftRev:        12,
			ExpectedDocumentVersion: 0,
			Summary:                 "freeze v12",
		}, http.StatusAccepted))
	if pub.Proposal == nil || pub.Proposal.ProposedMarkdown != "# Draft rev 12" {
		t.Fatalf("expected frozen v12 proposal, got %+v", pub)
	}

	// Immediately advance draft to v13 and v14 while proposal is pending.
	for _, rev := range []uint64{12, 13} {
		exp := rev
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/drafts/"+draft.DraftID, f.aliceHdr,
			server.DraftCollabPutReq{
				ExpectedRev:     &exp,
				ContentMarkdown: fmt.Sprintf("# Draft rev %d after publish", rev+1),
			}, http.StatusOK)
	}

	// Reviewer fetches pending proposals: snapshot MUST remain exact v12.
	proposals := stage6Decode[server.WikiProposalsResp](t, v2Call(t, f.testAPI, http.MethodGet,
		"/api/v1/wiki/proposals?entity_id="+f.entityA, f.aliceHdr, nil, http.StatusOK))
	if len(proposals.Proposals) != 1 || proposals.Proposals[0].ProposedMarkdown != "# Draft rev 12" {
		t.Fatalf("proposal snapshot mutated after subsequent draft edits: %+v", proposals.Proposals)
	}
}

func TestDraftCollabAPI_ConcurrentAgentSaveBlocksUserPublish_CE16(t *testing.T) {
	t.Parallel()
	f := newDraftCollabFixture(t, 0)

	draft := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# Draft v1", ""), http.StatusOK))

	for rev := uint64(1); rev < 12; rev++ {
		exp := rev
		draft = stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/drafts/"+draft.DraftID, f.aliceHdr,
			server.DraftCollabPutReq{ExpectedRev: &exp, ContentMarkdown: fmt.Sprintf("# Draft v%d", rev+1)}, http.StatusOK))
	}

	// Agent with draft:write only saves v13 right before user confirms v12.
	issued := f.issueDelegation(t, "agent:bot",
		[]collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		draft.DraftID, "")
	botHdr := agentDelegationHeaders("agent:bot", issued.Token)

	// CE-15: draft:write-only agent cannot call publish-draft.
	st, raw := f.do(t, http.MethodPost, "/api/v1/wiki/"+f.entityA+"/publish-draft", botHdr,
		server.WikiPublishDraftReq{DraftID: draft.DraftID, ExpectedDraftRev: 12, ExpectedDocumentVersion: 0})
	assertAPIError(t, st, http.StatusForbidden, server.ErrCodeDelegationScopeDenied, raw)

	// Agent advances draft to v13.
	exp12 := uint64(12)
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/drafts/"+draft.DraftID, botHdr,
		server.DraftCollabPutReq{ExpectedRev: &exp12, ContentMarkdown: "# Agent hijacked v13"}, http.StatusOK)

	// CE-16: User publishes expecting v12 -> MUST return 409 STALE_DRAFT_REVISION and NEVER publish v13.
	st, raw = f.do(t, http.MethodPost, "/api/v1/wiki/"+f.entityA+"/publish-draft", f.aliceHdr,
		server.WikiPublishDraftReq{DraftID: draft.DraftID, ExpectedDraftRev: 12, ExpectedDocumentVersion: 0})
	assertAPIError(t, st, http.StatusConflict, server.ErrCodeStaleDraftRevision, raw)

	// Official wiki document must still not exist (v13 was NOT published).
	v2Call(t, f.testAPI, http.MethodGet, "/api/v1/wiki/"+f.entityA, f.aliceHdr, nil, http.StatusNotFound)

	// User explicitly publishes v13 with wrong document version -> 409 STALE_WIKI_VERSION.
	st, raw = f.do(t, http.MethodPost, "/api/v1/wiki/"+f.entityA+"/publish-draft", f.aliceHdr,
		server.WikiPublishDraftReq{DraftID: draft.DraftID, ExpectedDraftRev: 13, ExpectedDocumentVersion: 1})
	assertAPIError(t, st, http.StatusConflict, server.ErrCodeStaleWikiVersion, raw)

	// User publishes v13 with matching doc version 0 -> 200 OK direct commit.
	committed := stage6Decode[server.WikiPutResp](t, v2Call(t, f.testAPI, http.MethodPost,
		"/api/v1/wiki/"+f.entityA+"/publish-draft", f.aliceHdr,
		server.WikiPublishDraftReq{DraftID: draft.DraftID, ExpectedDraftRev: 13, ExpectedDocumentVersion: 0, Summary: "publish v13"}, http.StatusOK))
	if committed.Document == nil || committed.Document.Version != 1 || committed.Document.ContentMarkdown != "# Agent hijacked v13" {
		t.Fatalf("unexpected direct publish result: %+v", committed)
	}
}

func TestDraftCollabAPI_DeleteWithStaleOrMissingExpectedRevReturns409(t *testing.T) {
	t.Parallel()
	f := newDraftCollabFixture(t, 0)

	draft := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# v1", ""), http.StatusOK))
	exp1 := uint64(1)
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/drafts/"+draft.DraftID, f.aliceHdr,
		server.DraftCollabPutReq{ExpectedRev: &exp1, ContentMarkdown: "# v2"}, http.StatusOK)

	// Missing expected_rev -> 409 STALE_DRAFT_REVISION.
	st, raw := f.do(t, http.MethodDelete, "/api/v1/drafts/"+draft.DraftID, f.aliceHdr, nil)
	assertAPIError(t, st, http.StatusConflict, server.ErrCodeStaleDraftRevision, raw)

	// Stale expected_rev=1 -> 409 STALE_DRAFT_REVISION.
	st, raw = f.do(t, http.MethodDelete, "/api/v1/drafts/"+draft.DraftID+"?expected_rev=1", f.aliceHdr, nil)
	assertAPIError(t, st, http.StatusConflict, server.ErrCodeStaleDraftRevision, raw)

	// Draft still intact at rev 2.
	still := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodGet,
		"/api/v1/drafts/"+draft.DraftID, f.aliceHdr, nil, http.StatusOK))
	if still.DraftRev != 2 || still.ContentMarkdown != "# v2" {
		t.Fatalf("stale delete corrupted draft: %+v", still)
	}

	// Matching expected_rev=2 -> 204 No Content.
	v2Call(t, f.testAPI, http.MethodDelete, "/api/v1/drafts/"+draft.DraftID+"?expected_rev=2", f.aliceHdr, nil, http.StatusNoContent)
	v2Call(t, f.testAPI, http.MethodGet, "/api/v1/drafts/"+draft.DraftID, f.aliceHdr, nil, http.StatusNotFound)
}

func TestDraftCollabAPI_PrunedDeltaQueryReturns410WithAuthoritativeSnapshot_CE18(t *testing.T) {
	t.Parallel()
	f := newDraftCollabFixture(t, 2) // Ring retains only latest 2 deltas.

	draft := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "base", ""), http.StatusOK))

	// Commit 4 deltas (revs 2, 3, 4, 5) so rev 2 and 3 are pruned from the 2-entry ring.
	for i := 0; i < 4; i++ {
		rev := uint64(i + 1)
		v2Call(t, f.testAPI, http.MethodPost, "/api/v1/drafts/"+draft.DraftID+"/deltas", f.aliceHdr,
			server.DraftDeltaSubmitReq{
				ExpectedRev: rev,
				Changes:     []collab.SpanChange{{From: len("base") + i, To: len("base") + i, Insert: "x"}},
				OperationID: fmt.Sprintf("op-ring-%d", i+1),
			}, http.StatusOK)
	}

	// Querying pruned history after_rev=1 returns 410 HISTORY_PRUNED with authoritative snapshot.
	st, raw := f.do(t, http.MethodGet, "/api/v1/drafts/"+draft.DraftID+"/deltas?after_rev=1", f.aliceHdr, nil)
	assertAPIError(t, st, http.StatusGone, server.ErrCodeHistoryPruned, raw)

	var env struct {
		Code    string                           `json:"code"`
		Details server.DraftHistoryPrunedDetails `json:"details"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal 410 details: %v", err)
	}
	if env.Details.DraftID != draft.DraftID || env.Details.DraftRev != 5 || env.Details.ContentMarkdown != "basexxxx" {
		t.Fatalf("410 missing authoritative snapshot: %+v", env.Details)
	}

	// CE-18: Even after delta rev=2 was pruned, its receipt op-ring-1 survives independently and replay is idempotent!
	receipt := stage6Decode[collab.DraftIdempotencyReceipt](t, v2Call(t, f.testAPI, http.MethodGet,
		"/api/v1/drafts/"+draft.DraftID+"/receipts/op-ring-1", f.aliceHdr, nil, http.StatusOK))
	if receipt.ResultRev != 2 {
		t.Fatalf("expected receipt result_rev=2, got %+v", receipt)
	}
	replayed := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPost,
		"/api/v1/drafts/"+draft.DraftID+"/deltas", f.aliceHdr,
		server.DraftDeltaSubmitReq{
			ExpectedRev: 1,
			Changes:     []collab.SpanChange{{From: len("base"), To: len("base"), Insert: "x"}},
			OperationID: "op-ring-1",
		}, http.StatusOK))
	if !replayed.IdempotentReplay || replayed.DraftRev != 2 {
		t.Fatalf("expected idempotent replay without duplicate insert: %+v", replayed)
	}
	// Authoritative draft must still be at rev 5 ("basexxxx"), not duplicated.
	latest := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodGet,
		"/api/v1/drafts/"+draft.DraftID, f.aliceHdr, nil, http.StatusOK))
	if latest.DraftRev != 5 || latest.ContentMarkdown != "basexxxx" {
		t.Fatalf("idempotent replay mutated authoritative draft: %+v", latest)
	}
}

func TestDraftCollabAPI_CLICommandsEndToEnd(t *testing.T) {
	t.Parallel()
	f := newDraftCollabFixture(t, 0)
	ts := httptest.NewServer(f.srv.Handler())
	t.Cleanup(ts.Close)

	runCLI := func(stdin string, args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		full := append([]string{"--server", ts.URL, "--principal-kind", "USER", "--identity", "user:alice", "--json"}, args...)
		err := cli.ExecuteContext(t.Context(), full, strings.NewReader(stdin), &out, &errBuf)
		return out.String(), err
	}

	// 1. Create draft via `erya draft put <entity-id> --expected-rev 0 --file -`.
	out, err := runCLI("# CLI Draft\n[[state:init*initial|Init]]\n", "draft", "put", f.entityA, "--expected-rev", "0", "--file", "-", "--summary", "cli v1")
	if err != nil {
		t.Fatalf("draft put failed: %v", err)
	}
	var created server.DraftCollabResp
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.DraftID == "" || created.DraftRev != 1 {
		t.Fatalf("unexpected CLI put output: err=%v out=%s", err, out)
	}

	// 2. Fetch by draft_id via `erya draft get <draft-id>`.
	out, err = runCLI("", "draft", "get", created.DraftID)
	if err != nil {
		t.Fatalf("draft get failed: %v", err)
	}
	var fetched server.DraftCollabResp
	if err := json.Unmarshal([]byte(out), &fetched); err != nil || fetched.DraftID != created.DraftID || len(fetched.Outline) != 1 {
		t.Fatalf("unexpected CLI get output: err=%v out=%s", err, out)
	}

	// 3. Patch via `erya draft patch <draft-id> --base-rev 1 --ops ...`.
	ops, _ := json.Marshal([]collab.PatchOperation{{
		Op:                  collab.PatchOpReplacePrimitive,
		Target:              &collab.PrimitiveTarget{Kind: fetched.Outline[0].Kind, ID: fetched.Outline[0].ID},
		ExpectedFingerprint: fetched.Outline[0].Fingerprint,
		NewMarkdown:         "[[state:init*initial|Started]]",
	}})
	out, err = runCLI("", "draft", "patch", created.DraftID, "--base-rev", "1", "--operation-id", "cli-op-1", "--ops", string(ops))
	if err != nil {
		t.Fatalf("draft patch failed: %v", err)
	}
	var patched server.DraftCollabResp
	if err := json.Unmarshal([]byte(out), &patched); err != nil || patched.DraftRev != 2 || !strings.Contains(patched.ContentMarkdown, "Started") {
		t.Fatalf("unexpected CLI patch output: err=%v out=%s", err, out)
	}

	// 4. Dual-CAS publish via `erya draft publish <entity-id>`.
	out, err = runCLI("", "draft", "publish", f.entityA, "--draft-id", created.DraftID, "--expected-draft-rev", "2", "--expected-document-version", "0", "--summary", "cli publish")
	if err != nil {
		t.Fatalf("draft publish failed: %v", err)
	}
	var pub server.WikiPutResp
	if err := json.Unmarshal([]byte(out), &pub); err != nil || pub.Document == nil || pub.Document.Version != 1 {
		t.Fatalf("unexpected CLI publish output: err=%v out=%s", err, out)
	}

	// 5. Stale delete fails, matching delete succeeds.
	if _, err := runCLI("", "draft", "delete", created.DraftID, "--expected-rev", "1"); err == nil {
		t.Fatal("expected stale draft delete to fail")
	}
	if _, err := runCLI("", "draft", "delete", created.DraftID, "--expected-rev", "2"); err != nil {
		t.Fatalf("draft delete failed: %v", err)
	}
}

// TestDraftCollabAPI_Adversarial maps all 5 adversarial testing probes:
//   - Probe 1 (Sibling Entrypoints & Concurrency): Probe1_ConcurrentDeltaPutAndPublish
//   - Probe 2 (Key-Space Collision & WS Single-Draft Delegation Isolation, CE-15): Probe2_WSSingleDraftDelegationIsolation
//   - Probe 3 (Independent Oracles & Persistence Survival): Probe3_PersistenceReloadAndJournalZeroOracle
//   - Probe 4 (Fault-Rollback Purity & Zero WS Broadcast on DB Failure): Probe4_ZeroWSBroadcastOnDBRollback
//   - Probe 5 (Zero-Bypass External Seam & Boundary-Hostile Inputs): Probe5_BoundaryHostileInputsAndUnbondedRejection
func TestDraftCollabAPI_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("Probe1_ConcurrentDeltaPutAndPublish", func(t *testing.T) {
		t.Parallel()
		f := newDraftCollabFixture(t, 0)
		draft := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
			draftPutWithRev(0, "# Race Base", ""), http.StatusOK))

		cursorBefore := f.journalCursor(t)
		var wg sync.WaitGroup
		var wins atomic.Int32
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				st, _ := f.do(t, http.MethodPost, "/api/v1/drafts/"+draft.DraftID+"/deltas", f.aliceHdr,
					server.DraftDeltaSubmitReq{
						ExpectedRev: 1,
						Changes:     []collab.SpanChange{{From: 0, To: 0, Insert: fmt.Sprintf("w%d:", idx)}},
					})
				if st == http.StatusOK {
					wins.Add(1)
				}
			}(i)
		}
		wg.Wait()
		if wins.Load() != 1 {
			t.Fatalf("expected exactly 1 concurrent CAS winner at rev=1, got %d", wins.Load())
		}
		if f.journalCursor(t) != cursorBefore {
			t.Fatal("concurrent draft deltas unexpectedly wrote to EventJournalActor")
		}
	})

	t.Run("Probe2_WSSingleDraftDelegationIsolation", func(t *testing.T) {
		t.Parallel()
		f := newDraftCollabFixture(t, 0)
		draftA := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
			draftPutWithRev(0, "# Draft A", ""), http.StatusOK))
		draftB := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/drafts?entity_id="+f.entityB, f.aliceHdr,
			draftPutWithRev(0, "# Draft B", ""), http.StatusOK))

		issued := f.issueDelegation(t, "agent:bot",
			[]collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
			draftA.DraftID, "")
		botHdr := agentDelegationHeaders("agent:bot", issued.Token)

		// Bot cannot touch draftB via any collab endpoint (404, zero leakage).
		for _, call := range []struct {
			method, path string
			body         any
		}{
			{http.MethodGet, "/api/v1/drafts/" + draftB.DraftID + "/deltas?after_rev=0", nil},
			{http.MethodPost, "/api/v1/drafts/" + draftB.DraftID + "/deltas", server.DraftDeltaSubmitReq{ExpectedRev: 1, Changes: []collab.SpanChange{{From: 0, To: 0, Insert: "x"}}}},
			{http.MethodPost, "/api/v1/drafts/" + draftB.DraftID + "/patch", server.DraftSemanticPatchReq{BaseRev: 1, Operations: []collab.PatchOperation{{Op: collab.PatchOpReplaceHunk, OldText: "# Draft B", NewText: "x"}}}},
			{http.MethodGet, "/api/v1/drafts/" + draftB.DraftID + "/receipts/any-op", nil},
			{http.MethodDelete, "/api/v1/drafts/" + draftB.DraftID + "?expected_rev=1", nil},
		} {
			st, raw := f.do(t, call.method, call.path, botHdr, call.body)
			if st != http.StatusNotFound {
				t.Fatalf("cross-draft %s %s = %d %s, want 404", call.method, call.path, st, raw)
			}
		}

		ts := httptest.NewServer(f.srv.Handler())
		t.Cleanup(ts.Close)
		conn, wsCtx := dialDraftWS(t, ts.URL, "channel=drafts", botHdr)

		// Mutate draftB via delta + delete, then mutate draftA via delta.
		v2Call(t, f.testAPI, http.MethodPost, "/api/v1/drafts/"+draftB.DraftID+"/deltas", f.aliceHdr,
			server.DraftDeltaSubmitReq{ExpectedRev: 1, Changes: []collab.SpanChange{{From: 0, To: 0, Insert: "secret "}}}, http.StatusOK)
		v2Call(t, f.testAPI, http.MethodDelete, "/api/v1/drafts/"+draftB.DraftID+"?expected_rev=2", f.aliceHdr, nil, http.StatusNoContent)
		v2Call(t, f.testAPI, http.MethodPost, "/api/v1/drafts/"+draftA.DraftID+"/deltas", f.aliceHdr,
			server.DraftDeltaSubmitReq{ExpectedRev: 1, Changes: []collab.SpanChange{{From: 0, To: 0, Insert: "visible "}}}, http.StatusOK)

		// First frame received MUST be draftA, never draftB.
		frame := readDraftWSFrame(t, wsCtx, conn)
		if frame.Kind != server.FrameDraftUpdated || frame.DraftID != draftA.DraftID || frame.DraftRev != 2 {
			t.Fatalf("WS leaked unauthorized draftB frame or wrong payload: %+v", frame)
		}
	})

	t.Run("Probe3_PersistenceReloadAndJournalZeroOracle", func(t *testing.T) {
		t.Parallel()
		f := newDraftCollabFixture(t, 0)
		draft := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
			draftPutWithRev(0, "# Persistent", ""), http.StatusOK))

		cursorBefore := f.journalCursor(t)
		v2Call(t, f.testAPI, http.MethodPost, "/api/v1/drafts/"+draft.DraftID+"/deltas", f.aliceHdr,
			server.DraftDeltaSubmitReq{
				ExpectedRev: 1,
				Changes:     []collab.SpanChange{{From: 12, To: 12, Insert: " v2"}},
				OperationID: "persist-op-1",
			}, http.StatusOK)

		if f.journalCursor(t) != cursorBefore {
			t.Fatal("delta write incremented EventJournalActor cursor")
		}

		reopened, err := collab.OpenSQLiteStore(t.Context(), f.dbPath)
		if err != nil {
			t.Fatalf("reopen sqlite: %v", err)
		}
		defer func() { _ = reopened.Close() }()
		cs := reopened.(collab.DraftCollabStore)
		reloaded, err := cs.GetUserDraftByID(t.Context(), draft.DraftID)
		if err != nil || reloaded.DraftRev != 2 || reloaded.ContentMarkdown != "# Persistent v2" {
			t.Fatalf("reloaded draft mismatch: %+v err=%v", reloaded, err)
		}
		receipt, err := cs.GetDraftReceipt(t.Context(), draft.DraftID, "persist-op-1", time.Now().UTC())
		if err != nil || receipt.ResultRev != 2 {
			t.Fatalf("reloaded receipt mismatch: %+v err=%v", receipt, err)
		}
	})

	t.Run("Probe4_ZeroWSBroadcastOnDBRollback", func(t *testing.T) {
		t.Parallel()
		f := newDraftCollabFixture(t, 0)
		draft := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
			draftPutWithRev(0, "# Rollback Test", ""), http.StatusOK))

		ts := httptest.NewServer(f.srv.Handler())
		t.Cleanup(ts.Close)
		conn, wsCtx := dialDraftWS(t, ts.URL, "draft_id="+draft.DraftID, f.aliceHdr)

		// Inject DB failures across all 4 draft write paths: delta, patch, put, delete.
		f.faults.failDelta.Store(true)
		st, _ := f.do(t, http.MethodPost, "/api/v1/drafts/"+draft.DraftID+"/deltas", f.aliceHdr,
			server.DraftDeltaSubmitReq{ExpectedRev: 1, Changes: []collab.SpanChange{{From: 0, To: 0, Insert: "fail1"}}})
		if st != http.StatusInternalServerError {
			t.Fatalf("injected delta failure status = %d, want 500", st)
		}

		f.faults.failPatch.Store(true)
		st, _ = f.do(t, http.MethodPost, "/api/v1/drafts/"+draft.DraftID+"/patch", f.aliceHdr,
			server.DraftSemanticPatchReq{BaseRev: 1, Operations: []collab.PatchOperation{{Op: collab.PatchOpReplaceHunk, OldText: "Rollback", NewText: "Fail"}}})
		if st != http.StatusInternalServerError {
			t.Fatalf("injected patch failure status = %d, want 500", st)
		}

		f.faults.failPutCAS.Store(true)
		exp1 := uint64(1)
		st, _ = f.do(t, http.MethodPut, "/api/v1/drafts/"+draft.DraftID, f.aliceHdr,
			server.DraftCollabPutReq{ExpectedRev: &exp1, ContentMarkdown: "# fail put"})
		if st != http.StatusInternalServerError {
			t.Fatalf("injected put failure status = %d, want 500", st)
		}

		f.faults.failDelCAS.Store(true)
		st, _ = f.do(t, http.MethodDelete, "/api/v1/drafts/"+draft.DraftID+"?expected_rev=1", f.aliceHdr, nil)
		if st != http.StatusInternalServerError {
			t.Fatalf("injected delete failure status = %d, want 500", st)
		}

		// Now commit one valid sentinel delta; the VERY FIRST WS frame must be this sentinel!
		v2Call(t, f.testAPI, http.MethodPost, "/api/v1/drafts/"+draft.DraftID+"/deltas", f.aliceHdr,
			server.DraftDeltaSubmitReq{
				ExpectedRev: 1,
				Changes:     []collab.SpanChange{{From: 0, To: 0, Insert: "sentinel:"}},
				OperationID: "sentinel-op",
			}, http.StatusOK)

		frame := readDraftWSFrame(t, wsCtx, conn)
		if frame.OperationID != "sentinel-op" || frame.DraftRev != 2 || len(frame.Changes) != 1 || frame.Changes[0].Insert != "sentinel:" {
			t.Fatalf("WS emitted frame from rolled-back DB transaction: %+v", frame)
		}
	})

	t.Run("Probe5_BoundaryHostileInputsAndUnbondedRejection", func(t *testing.T) {
		t.Parallel()
		f := newDraftCollabFixture(t, 0)
		draft := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
			draftPutWithRev(0, "A😀B", ""), http.StatusOK))

		// Surrogate pair split at UTF-16 offset 2 (middle of 😀) -> 400 INVALID_DELTA.
		st, raw := f.do(t, http.MethodPost, "/api/v1/drafts/"+draft.DraftID+"/deltas", f.aliceHdr,
			server.DraftDeltaSubmitReq{ExpectedRev: 1, Changes: []collab.SpanChange{{From: 2, To: 2, Insert: "x"}}})
		assertAPIError(t, st, http.StatusBadRequest, server.ErrCodeInvalidDelta, raw)

		// Idempotency key reused with different payload -> 409 IDEMPOTENCY_CONFLICT.
		v2Call(t, f.testAPI, http.MethodPost, "/api/v1/drafts/"+draft.DraftID+"/deltas", f.aliceHdr,
			server.DraftDeltaSubmitReq{ExpectedRev: 1, Changes: []collab.SpanChange{{From: 0, To: 0, Insert: "ok"}}, OperationID: "idem-1"}, http.StatusOK)
		st, raw = f.do(t, http.MethodPost, "/api/v1/drafts/"+draft.DraftID+"/deltas", f.aliceHdr,
			server.DraftDeltaSubmitReq{ExpectedRev: 1, Changes: []collab.SpanChange{{From: 0, To: 0, Insert: "different"}}, OperationID: "idem-1"})
		assertAPIError(t, st, http.StatusConflict, server.ErrCodeIdempotencyConflict, raw)

		// Non-numeric expected_rev on DELETE -> 400 INVALID_INPUT; expected_rev=0 -> 409 STALE_DRAFT_REVISION.
		st, raw = f.do(t, http.MethodDelete, "/api/v1/drafts/"+draft.DraftID+"?expected_rev=abc", f.aliceHdr, nil)
		assertAPIError(t, st, http.StatusBadRequest, "INVALID_INPUT", raw)
		st, raw = f.do(t, http.MethodDelete, "/api/v1/drafts/"+draft.DraftID+"?expected_rev=0", f.aliceHdr, nil)
		assertAPIError(t, st, http.StatusConflict, server.ErrCodeStaleDraftRevision, raw)

		// Unbonded agent with raw X-Erya-On-Behalf-Of rejected across all new endpoints (403 DELEGATION_REQUIRED).
		unbonded := map[string]string{
			server.HeaderPrincipalKind: string(protocol.PrincipalAgent),
			server.HeaderIdentityID:    "agent:bot",
			server.HeaderOnBehalfOf:    "user:alice",
		}
		for _, call := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPost, "/api/v1/drafts/" + draft.DraftID + "/deltas", server.DraftDeltaSubmitReq{ExpectedRev: 2, Changes: []collab.SpanChange{}}},
			{http.MethodGet, "/api/v1/drafts/" + draft.DraftID + "/deltas?after_rev=0", nil},
			{http.MethodGet, "/api/v1/drafts/" + draft.DraftID + "/receipts/idem-1", nil},
			{http.MethodPost, "/api/v1/drafts/" + draft.DraftID + "/patch", server.DraftSemanticPatchReq{BaseRev: 2, Operations: []collab.PatchOperation{{Op: collab.PatchOpReplaceHunk, OldText: "ok", NewText: "no"}}}},
			{http.MethodPost, "/api/v1/wiki/" + f.entityA + "/publish-draft", server.WikiPublishDraftReq{DraftID: draft.DraftID, ExpectedDraftRev: 2, ExpectedDocumentVersion: 0}},
		} {
			st, raw = f.do(t, call.method, call.path, unbonded, call.body)
			assertAPIError(t, st, http.StatusForbidden, server.ErrCodeDelegationRequired, raw)
		}
	})
}

func TestDraftCollabAPI_RejectsMissingExpectedRevOnPutAndDelete(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		method string
		byID   bool
	}{
		{name: "put_by_id", method: http.MethodPut, byID: true},
		{name: "put_by_entity", method: http.MethodPut, byID: false},
		{name: "delete_by_entity", method: http.MethodDelete, byID: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newDraftCollabFixture(t, 0)
			entityPath := "/api/v1/drafts?entity_id=" + f.entityA
			draft := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
				entityPath, f.aliceHdr, draftPutWithRev(0, "# original", ""), http.StatusOK))
			idPath := "/api/v1/drafts/" + draft.DraftID
			v2Call(t, f.testAPI, http.MethodPut, idPath, f.aliceHdr,
				draftPutWithRev(1, "# newer collaborator edit", ""), http.StatusOK)

			targetPath := entityPath
			if tc.byID {
				targetPath = idPath
			}
			var body any
			if tc.method == http.MethodPut {
				body = map[string]any{"content_markdown": "# stale overwrite"}
			}
			st, raw := f.do(t, tc.method, targetPath, f.aliceHdr, body)
			assertAPIError(t, st, http.StatusConflict, server.ErrCodeStaleDraftRevision, raw)

			saved := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodGet,
				idPath, f.aliceHdr, nil, http.StatusOK))
			if saved.DraftRev != 2 || saved.ContentMarkdown != "# newer collaborator edit" {
				t.Fatalf("revisionless %s mutated newer draft: %+v", tc.name, saved)
			}
		})
	}
}

type pauseFirstWikiReadStore struct {
	*faultInjectingDraftStore
	pause  atomic.Bool
	read   chan struct{}
	resume chan struct{}
}

func (s *pauseFirstWikiReadStore) GetWikiDocument(ctx context.Context, id string, version uint64) (collab.WikiDocument, error) {
	doc, err := s.Store.GetWikiDocument(ctx, id, version)
	if s.pause.CompareAndSwap(true, false) {
		close(s.read)
		select {
		case <-s.resume:
		case <-ctx.Done():
		}
	}
	return doc, err
}

func TestDraftCollabAPI_DualCASPublishRejectsConcurrentReviewApprovalRace(t *testing.T) {
	t.Parallel()
	f := newDraftCollabFixture(t, 0)
	draft := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# pending draft", ""), http.StatusOK))
	issued := f.issueDelegation(t, "agent:bot",
		[]collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeWikiPublish},
		draft.DraftID, "")
	botHdr := agentDelegationHeaders("agent:bot", issued.Token)

	wikiPath := "/api/v1/wiki/" + f.entityA
	earlier := stage6Decode[server.WikiPutResp](t, v2Call(t, f.testAPI, http.MethodPut,
		wikiPath, botHdr, server.WikiPutReq{BaseVersion: 0, ContentMarkdown: "# prior proposal"}, http.StatusAccepted))

	store := &pauseFirstWikiReadStore{
		faultInjectingDraftStore: f.faults,
		read:                     make(chan struct{}),
		resume:                   make(chan struct{}),
	}
	srv, err := server.NewServer(f.cluster.Invoker(), server.Options{CollabStore: store, DelegationStore: store})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(srv.Close)
	api := &testAPI{cluster: f.cluster, handler: srv.Handler()}

	store.pause.Store(true)
	type publishOutcome struct {
		status int
		raw    []byte
	}
	outcomeCh := make(chan publishOutcome, 1)
	go func() {
		st, raw := api.do(t, http.MethodPost, wikiPath+"/publish-draft", botHdr, server.WikiPublishDraftReq{
			DraftID:                 draft.DraftID,
			ExpectedDraftRev:        1,
			ExpectedDocumentVersion: 0,
		})
		outcomeCh <- publishOutcome{status: st, raw: raw}
	}()
	defer close(store.resume)

	select {
	case <-store.read:
	case <-time.After(5 * time.Second):
		t.Fatal("publish did not reach initial wiki version read")
	}

	review := stage6Decode[server.WikiReviewResp](t, v2Call(t, api, http.MethodPost,
		"/api/v1/wiki/proposals/"+earlier.Proposal.ProposalID+"/review", f.aliceHdr,
		server.WikiReviewReq{Approve: true}, http.StatusOK))
	if review.Document == nil || review.Document.Version != 1 {
		t.Fatalf("review did not commit wiki v1: %+v", review)
	}

	store.resume <- struct{}{}
	select {
	case out := <-outcomeCh:
		assertAPIError(t, out.status, http.StatusConflict, server.ErrCodeStaleWikiVersion, out.raw)
	case <-time.After(5 * time.Second):
		t.Fatal("publish did not complete after resume")
	}

	pending, err := f.store.ListWikiProposals(t.Context(), collab.WikiProposalFilter{Status: collab.ProposalPending})
	if err != nil {
		t.Fatalf("ListWikiProposals: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("stale publish created %d pending proposal(s), want 0", len(pending))
	}
}

func TestDraftCollabAPI_ReceiptLookupWithSlashedOperationID(t *testing.T) {
	t.Parallel()
	f := newDraftCollabFixture(t, 0)
	draft := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# initial", ""), http.StatusOK))

	const opID = "tab-1/save-42"
	draftPath := "/api/v1/drafts/" + draft.DraftID
	v2Call(t, f.testAPI, http.MethodPost, draftPath+"/deltas", f.aliceHdr, server.DraftDeltaSubmitReq{
		ExpectedRev: 1,
		OperationID: opID,
		Changes:     []collab.SpanChange{{Insert: "new "}},
	}, http.StatusOK)

	raw := v2Call(t, f.testAPI, http.MethodGet, draftPath+"/receipts/"+url.PathEscape(opID), f.aliceHdr, nil, http.StatusOK)
	receipt := stage6Decode[collab.DraftIdempotencyReceipt](t, raw)
	if receipt.OperationID != opID || receipt.ResultRev != 2 {
		t.Fatalf("unexpected receipt for slashed opID: %+v", receipt)
	}
}

func TestDraftCollabAPI_CLIDelegatedGetByEntity(t *testing.T) {
	t.Parallel()
	f := newDraftCollabFixture(t, 0)
	draft := stage6Decode[server.DraftCollabResp](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# delegated draft", ""), http.StatusOK))
	issued := f.issueDelegation(t, "agent:bot", []collab.DelegationScope{collab.DelegationScopeDraftRead}, draft.DraftID, "")

	ts := httptest.NewServer(f.srv.Handler())
	t.Cleanup(ts.Close)

	var out, errBuf bytes.Buffer
	args := []string{
		"--server", ts.URL,
		"--principal-kind", "AGENT",
		"--identity", "agent:bot",
		"--json",
		"draft", "get", f.entityA,
		"--delegation-token", issued.Token,
	}
	if err := cli.ExecuteContext(t.Context(), args, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatalf("delegated CLI draft get by entity failed: %v (stderr=%s)", err, errBuf.String())
	}
	var got server.DraftCollabResp
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal CLI output: %v (raw=%s)", err, out.String())
	}
	if got.DraftID != draft.DraftID || got.EntityID != f.entityA {
		t.Fatalf("unexpected CLI delegated get output: %+v", got)
	}
}
