package server_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	_ "modernc.org/sqlite"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

func TestAuthorizeDraftAccess_TripleIntersectionMatrix(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	readOnly := domain.AgentModeReadOnly
	cat := domain.CatalogState{
		Spaces: map[string]domain.SpaceNode{
			"/": {
				Path:              "/",
				ExplicitAgentMode: &readOnly,
				UserGrants:        map[string]domain.PermissionMask{"user:admin": domain.PermAll},
			},
		},
		AgentCeilings:  make(map[string]domain.AgentCeiling),
		EntityRegistry: make(map[string]domain.EntityMeta),
	}
	admin := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
	var err error
	cat, err = domain.CreateSpace(cat, admin, "/sales", nil, false)
	if err != nil {
		t.Fatalf("CreateSpace /sales: %v", err)
	}
	cat, err = domain.CreateSpace(cat, admin, "/hr", nil, true)
	if err != nil {
		t.Fatalf("CreateSpace /hr: %v", err)
	}
	cat, err = domain.GrantPermission(cat, admin, "/sales", "user:alice", domain.PermRead|domain.PermWrite)
	if err != nil {
		t.Fatalf("GrantPermission alice /sales: %v", err)
	}
	cat, err = domain.GrantPermission(cat, admin, "/hr", "user:alice", domain.PermRead|domain.PermWrite)
	if err != nil {
		t.Fatalf("GrantPermission alice /hr: %v", err)
	}
	cat, err = domain.SetAgentCeiling(cat, admin, domain.AgentCeiling{
		AgentID:         "agent:rw",
		MaxPerm:         domain.PermRead | domain.PermWrite,
		AllowedPrefixes: []string{"/sales"},
	})
	if err != nil {
		t.Fatalf("SetAgentCeiling agent:rw: %v", err)
	}
	cat, err = domain.SetAgentCeiling(cat, admin, domain.AgentCeiling{
		AgentID:         "agent:ro",
		MaxPerm:         domain.PermRead,
		AllowedPrefixes: []string{"/sales"},
	})
	if err != nil {
		t.Fatalf("SetAgentCeiling agent:ro: %v", err)
	}
	cat.EntityRegistry["ent:sales-a"] = domain.EntityMeta{
		EntityID:       "ent:sales-a",
		OwnerSpacePath: "/sales",
		Visibility:     domain.VisibilityPublic,
	}
	cat.EntityRegistry["ent:hr-secret"] = domain.EntityMeta{
		EntityID:       "ent:hr-secret",
		OwnerSpacePath: "/hr",
		Visibility:     domain.VisibilityPrivate,
	}

	draftSalesA := collab.UserDraft{DraftID: "draft-a", OwnerUserID: "user:alice", EntityID: "ent:sales-a"}
	draftBob := collab.UserDraft{DraftID: "draft-bob", OwnerUserID: "user:bob", EntityID: "ent:sales-a"}
	draftHR := collab.UserDraft{DraftID: "draft-hr", OwnerUserID: "user:alice", EntityID: "ent:hr-secret"}

	credRW := &collab.DelegationCredential{
		DelegationID: "dlg-rw",
		OwnerUserID:  "user:alice",
		AgentID:      "agent:rw",
		Scopes:       []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		DraftID:      "draft-a",
		CreatedAt:    now.Add(-time.Minute),
		ExpiresAt:    now.Add(time.Hour),
	}
	credROBotWriteScope := &collab.DelegationCredential{
		DelegationID: "dlg-ro-bot",
		OwnerUserID:  "user:alice",
		AgentID:      "agent:ro",
		Scopes:       []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		SpacePrefix:  "/sales",
		CreatedAt:    now.Add(-time.Minute),
		ExpiresAt:    now.Add(time.Hour),
	}
	credHR := &collab.DelegationCredential{
		DelegationID: "dlg-hr",
		OwnerUserID:  "user:alice",
		AgentID:      "agent:rw",
		Scopes:       []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		SpacePrefix:  "/hr",
		CreatedAt:    now.Add(-time.Minute),
		ExpiresAt:    now.Add(time.Hour),
	}
	credNoResource := &collab.DelegationCredential{
		DelegationID: "dlg-empty-res",
		OwnerUserID:  "user:alice",
		AgentID:      "agent:rw",
		Scopes:       []collab.DelegationScope{collab.DelegationScopeDraftRead},
		CreatedAt:    now.Add(-time.Minute),
		ExpiresAt:    now.Add(time.Hour),
	}
	revokedAt := now.Add(-time.Second)
	credRevoked := &collab.DelegationCredential{
		DelegationID: "dlg-revoked",
		OwnerUserID:  "user:alice",
		AgentID:      "agent:rw",
		Scopes:       []collab.DelegationScope{collab.DelegationScopeDraftRead},
		DraftID:      "draft-a",
		CreatedAt:    now.Add(-time.Minute),
		ExpiresAt:    now.Add(time.Hour),
		RevokedAt:    &revokedAt,
	}

	cases := []struct {
		name    string
		authCtx server.AuthContext
		draft   collab.UserDraft
		action  server.DraftAction
		wantErr error
	}{
		{
			name: "user_reads_own_draft",
			authCtx: server.AuthContext{
				ActualPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"},
				OwnerUserID:     "user:alice",
				Now:             now,
			},
			draft:   draftSalesA,
			action:  server.DraftActionRead,
			wantErr: nil,
		},
		{
			name: "user_cannot_read_other_users_draft",
			authCtx: server.AuthContext{
				ActualPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"},
				OwnerUserID:     "user:alice",
				Now:             now,
			},
			draft:   draftBob,
			action:  server.DraftActionRead,
			wantErr: server.ErrDraftNotAccessible,
		},
		{
			name: "unbonded_agent_with_raw_on_behalf_of_rejected",
			authCtx: server.AuthContext{
				ActualPrincipal: protocol.CallerPrincipal{
					Kind:           protocol.PrincipalAgent,
					IdentityID:     "agent:rw",
					OnBehalfOfUser: "user:alice",
				},
				OwnerUserID: "",
				Now:         now,
			},
			draft:   draftSalesA,
			action:  server.DraftActionRead,
			wantErr: server.ErrDraftDelegationRequired,
		},
		{
			name: "system_principal_rejected",
			authCtx: server.AuthContext{
				ActualPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalSystem, IdentityID: "system:cron"},
				OwnerUserID:     "",
				Now:             now,
			},
			draft:   draftSalesA,
			action:  server.DraftActionRead,
			wantErr: server.ErrDraftDelegationRequired,
		},
		{
			name: "delegated_agent_within_all_three_intersections_allowed",
			authCtx: server.AuthContext{
				ActualPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:rw"},
				OwnerUserID:     "user:alice",
				DelegationID:    credRW.DelegationID,
				Delegation:      credRW,
				Now:             now,
			},
			draft:   draftSalesA,
			action:  server.DraftActionWrite,
			wantErr: nil,
		},
		{
			name: "draft_write_delegation_cannot_publish_wiki",
			authCtx: server.AuthContext{
				ActualPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:rw"},
				OwnerUserID:     "user:alice",
				DelegationID:    credRW.DelegationID,
				Delegation:      credRW,
				Now:             now,
			},
			draft:   draftSalesA,
			action:  server.DraftActionPublish,
			wantErr: server.ErrDraftScopeDenied,
		},
		{
			name: "agent_ceiling_readonly_wins_over_delegation_write",
			authCtx: server.AuthContext{
				ActualPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:ro"},
				OwnerUserID:     "user:alice",
				DelegationID:    credROBotWriteScope.DelegationID,
				Delegation:      credROBotWriteScope,
				Now:             now,
			},
			draft:   draftSalesA,
			action:  server.DraftActionWrite,
			wantErr: server.ErrDraftCeilingDenied,
		},
		{
			name: "agent_ceiling_readonly_allows_read",
			authCtx: server.AuthContext{
				ActualPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:ro"},
				OwnerUserID:     "user:alice",
				DelegationID:    credROBotWriteScope.DelegationID,
				Delegation:      credROBotWriteScope,
				Now:             now,
			},
			draft:   draftSalesA,
			action:  server.DraftActionRead,
			wantErr: nil,
		},
		{
			name: "agent_ceiling_prefix_narrower_than_delegation_blocks_hr",
			authCtx: server.AuthContext{
				ActualPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:rw"},
				OwnerUserID:     "user:alice",
				DelegationID:    credHR.DelegationID,
				Delegation:      credHR,
				Now:             now,
			},
			draft:   draftHR,
			action:  server.DraftActionRead,
			wantErr: server.ErrDraftCeilingDenied,
		},
		{
			name: "delegation_without_resource_scope_fails_closed",
			authCtx: server.AuthContext{
				ActualPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:rw"},
				OwnerUserID:     "user:alice",
				DelegationID:    credNoResource.DelegationID,
				Delegation:      credNoResource,
				Now:             now,
			},
			draft:   draftSalesA,
			action:  server.DraftActionRead,
			wantErr: server.ErrDraftNotAccessible,
		},
		{
			name: "revoked_delegation_rejected",
			authCtx: server.AuthContext{
				ActualPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:rw"},
				OwnerUserID:     "user:alice",
				DelegationID:    credRevoked.DelegationID,
				Delegation:      credRevoked,
				Now:             now,
			},
			draft:   draftSalesA,
			action:  server.DraftActionRead,
			wantErr: server.ErrDraftDelegationRequired,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := server.AuthorizeDraftAccess(tc.authCtx, cat, tc.draft, tc.action)
			if !errors.Is(got, tc.wantErr) {
				t.Fatalf("AuthorizeDraftAccess() = %v, want %v", got, tc.wantErr)
			}
		})
	}
}

type draftAuthzFixture struct {
	*testAPI
	srv         *server.Server
	dbPath      string
	store       collab.Store
	delegations collab.DelegationStore
	clockMu     sync.Mutex
	clockNow    time.Time
	entityA     string
	entityB     string
	entityHR    string
	aliceHdr    map[string]string
	bobHdr      map[string]string
	adminHdr    map[string]string
}

func (f *draftAuthzFixture) now() time.Time {
	f.clockMu.Lock()
	defer f.clockMu.Unlock()
	return f.clockNow
}

func newDraftAuthzFixture(t *testing.T) *draftAuthzFixture {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "draft_authz.db")
	store, err := collab.OpenSQLiteStore(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	f := &draftAuthzFixture{
		dbPath:      dbPath,
		store:       store,
		delegations: store.(collab.DelegationStore),
		clockNow:    time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
		entityA:     "person:sales-a",
		entityB:     "person:sales-b",
		entityHR:    "person:hr-x",
		aliceHdr:    headersFor(protocol.PrincipalUser, "user:alice"),
		bobHdr:      headersFor(protocol.PrincipalUser, "user:bob"),
		adminHdr:    adminHeaders(),
	}
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	t.Cleanup(func() {
		_ = cluster.WaitOutboxDrained(testOutboxDrainTimeout)
		_ = cluster.Close()
	})
	srv, err := server.NewServer(cluster.Invoker(), server.Options{
		CollabStore: store,
		Now: func() time.Time {
			f.clockMu.Lock()
			defer f.clockMu.Unlock()
			return f.clockNow
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(srv.Close)
	f.srv = srv
	f.testAPI = &testAPI{cluster: cluster, handler: srv.Handler()}

	stage6Setup(t, f.testAPI, "/sales", "/hr")
	reviewMode := domain.AgentModeReviewRequired
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/spaces/mode", f.adminHdr, map[string]any{
		"space_path": "/sales", "explicit_mode": reviewMode,
	}, http.StatusOK)
	setTestVaultFence(t, f.testAPI, f.adminHdr, "/hr", true)
	grantTestPermission(t, f.testAPI, f.adminHdr, "/hr", "user:admin", int(domain.PermAll))
	for _, userID := range []string{"user:alice", "user:bob"} {
		grantTestPermission(t, f.testAPI, f.adminHdr, "/sales", userID, int(domain.PermRead|domain.PermWrite))
	}
	grantTestPermission(t, f.testAPI, f.adminHdr, "/hr", "user:alice", int(domain.PermRead|domain.PermWrite))
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/agents/ceilings", f.adminHdr, map[string]any{
		"agent_id": "agent:bot", "max_perm": int(domain.PermRead | domain.PermWrite), "allowed_prefixes": []string{"/sales"},
	}, http.StatusOK)
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/agents/ceilings", f.adminHdr, map[string]any{
		"agent_id": "agent:ro-bot", "max_perm": int(domain.PermRead), "allowed_prefixes": []string{"/sales"},
	}, http.StatusOK)
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/agents/ceilings", f.adminHdr, map[string]any{
		"agent_id": "agent:impostor", "max_perm": int(domain.PermRead | domain.PermWrite), "allowed_prefixes": []string{"/sales"},
	}, http.StatusOK)

	for _, reg := range []struct {
		id, space, vis, label string
	}{
		{f.entityA, "/sales", "PUBLIC", "sales-a"},
		{f.entityB, "/sales", "PUBLIC", "sales-b"},
		{f.entityHR, "/hr", "PRIVATE", "hr-x"},
	} {
		stage6Flag(t, f.testAPI, reg.space, reg.label, reg.id, domain.PolarityPositive)
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/entities/"+reg.id+"/settings", f.adminHdr,
			map[string]any{"space_path": reg.space, "visibility": reg.vis, "auto_accept_links": true}, http.StatusOK)
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/wiki/"+reg.id, f.adminHdr, server.WikiPutReq{
			BaseVersion: 0, ContentMarkdown: "# " + reg.id, Summary: "seed",
		}, http.StatusOK)
	}
	return f
}

func (f *draftAuthzFixture) advanceClock(d time.Duration) {
	f.clockMu.Lock()
	f.clockNow = f.clockNow.Add(d)
	f.clockMu.Unlock()
}

func agentDelegationHeaders(agentID, token string) map[string]string {
	h := map[string]string{
		server.HeaderPrincipalKind: string(protocol.PrincipalAgent),
		server.HeaderIdentityID:    agentID,
	}
	if token != "" {
		h[server.HeaderDelegationToken] = token
	}
	return h
}

func draftPutWithRev(rev uint64, markdown, summary string) server.DraftCollabPutReq {
	return server.DraftCollabPutReq{
		ExpectedRev:     &rev,
		ContentMarkdown: markdown,
		Summary:         summary,
	}
}

func TestDraftAuthz_HappyPath_ScopedDelegationAndRevocation(t *testing.T) {
	t.Parallel()
	f := newDraftAuthzFixture(t)

	// User creates draft A.
	draftA := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# Alice Draft A", "v1"), http.StatusOK))
	if draftA.DraftID == "" || draftA.OwnerUserID != "user:alice" || draftA.LastEditorPrincipal != "user:alice" {
		t.Fatalf("unexpected draftA: %+v", draftA)
	}

	// User issues a single-draft read/write delegation to agent:bot.
	issued := stage6Decode[collab.IssuedDelegation](t, v2Call(t, f.testAPI, http.MethodPost,
		"/api/v1/auth/delegations", f.aliceHdr,
		server.DelegationCreateReq{
			AgentID:    "agent:bot",
			Scopes:     []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
			DraftID:    draftA.DraftID,
			TTLSeconds: 3600,
		}, http.StatusCreated))
	if issued.Token == "" || issued.Credential.DelegationID == "" {
		t.Fatalf("unexpected issued delegation: %+v", issued)
	}

	// Listing delegations never leaks plaintext token.
	listRaw := v2Call(t, f.testAPI, http.MethodGet, "/api/v1/auth/delegations", f.aliceHdr, nil, http.StatusOK)
	if strings.Contains(string(listRaw), issued.Token) {
		t.Fatalf("delegation list leaked plaintext token")
	}

	botHdr := agentDelegationHeaders("agent:bot", issued.Token)
	gotByID := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodGet,
		"/api/v1/drafts/"+draftA.DraftID, botHdr, nil, http.StatusOK))
	if gotByID.DraftID != draftA.DraftID || gotByID.OwnerUserID != "user:alice" {
		t.Fatalf("agent read draftA mismatch: %+v", gotByID)
	}

	// Agent edits draft A; owner_user_id never transfers, audit preserves last_editor_principal and delegation_id.
	edited := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts/"+draftA.DraftID, botHdr,
		draftPutWithRev(1, "# Agent Revised A", "agent edit"), http.StatusOK))
	if edited.OwnerUserID != "user:alice" ||
		edited.LastEditorPrincipal != "agent:bot" ||
		edited.DelegationID != issued.Credential.DelegationID ||
		edited.DraftID != draftA.DraftID {
		t.Fatalf("audit preservation failed: %+v", edited)
	}

	// User revokes delegation; subsequent HTTP and WS calls immediately fail with 401.
	revoked := stage6Decode[collab.DelegationCredential](t, v2Call(t, f.testAPI, http.MethodDelete,
		"/api/v1/auth/delegations/"+issued.Credential.DelegationID, f.aliceHdr, nil, http.StatusOK))
	if revoked.RevokedAt == nil {
		t.Fatalf("expected revoked_at set: %+v", revoked)
	}

	status, _ := f.do(t, http.MethodGet, "/api/v1/drafts/"+draftA.DraftID, botHdr, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("post-revoke GET draft status = %d, want 401", status)
	}
	status, _ = f.do(t, http.MethodPut, "/api/v1/drafts/"+draftA.DraftID, botHdr, server.DraftPutReq{ContentMarkdown: "blocked"})
	if status != http.StatusUnauthorized {
		t.Fatalf("post-revoke PUT draft status = %d, want 401", status)
	}
	status, _ = f.do(t, http.MethodGet, "/api/v1/ws?channel=drafts", botHdr, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("post-revoke WS subscribe status = %d, want 401", status)
	}
}

func TestDraftAuthz_ErrorPaths_CE15AndCeiling(t *testing.T) {
	t.Parallel()
	f := newDraftAuthzFixture(t)

	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# Private A", ""), http.StatusOK)

	// CE-15: unbonded agent carrying only raw X-Erya-On-Behalf-Of header is rejected everywhere.
	rawHeaderAgent := map[string]string{
		server.HeaderPrincipalKind: string(protocol.PrincipalAgent),
		server.HeaderIdentityID:    "agent:bot",
		server.HeaderOnBehalfOf:    "user:alice",
	}
	for _, call := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/drafts", nil},
		{http.MethodGet, "/api/v1/drafts?entity_id=" + f.entityA, nil},
		{http.MethodPut, "/api/v1/drafts?entity_id=" + f.entityA, server.DraftPutReq{ContentMarkdown: "hijack"}},
		{http.MethodDelete, "/api/v1/drafts?entity_id=" + f.entityA, nil},
		{http.MethodGet, "/api/v1/ws?channel=drafts", nil},
	} {
		status, _ := f.do(t, call.method, call.path, rawHeaderAgent, call.body)
		if status != http.StatusForbidden {
			t.Fatalf("raw OnBehalfOf %s %s status = %d, want 403", call.method, call.path, status)
		}
	}
	// HasUserDraft on wiki GET must not leak alice's draft to unbonded agent.
	wikiView := stage6Decode[server.WikiReadResp](t, v2Call(t, f.testAPI, http.MethodGet,
		"/api/v1/wiki/"+f.entityA, rawHeaderAgent, nil, http.StatusOK))
	if wikiView.HasUserDraft {
		t.Fatal("HasUserDraft leaked to unbonded agent with raw OnBehalfOf header")
	}

	// AgentCeiling narrower than delegation wins: delegation grants draft:write on /sales,
	// but agent:ro-bot only has PermRead ceiling.
	issued := stage6Decode[collab.IssuedDelegation](t, v2Call(t, f.testAPI, http.MethodPost,
		"/api/v1/auth/delegations", f.aliceHdr,
		server.DelegationCreateReq{
			AgentID:     "agent:ro-bot",
			Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
			SpacePrefix: "/sales",
			TTLSeconds:  3600,
		}, http.StatusCreated))
	roHdr := agentDelegationHeaders("agent:ro-bot", issued.Token)
	// Read succeeds.
	v2Call(t, f.testAPI, http.MethodGet, "/api/v1/drafts?entity_id="+f.entityA, roHdr, nil, http.StatusOK)
	// Write and delete are denied by AgentCeiling.
	status, _ := f.do(t, http.MethodPut, "/api/v1/drafts?entity_id="+f.entityA, roHdr, server.DraftPutReq{ContentMarkdown: "denied"})
	if status != http.StatusForbidden {
		t.Fatalf("ro-bot PUT draft status = %d, want 403", status)
	}
	status, _ = f.do(t, http.MethodDelete, "/api/v1/drafts?entity_id="+f.entityA, roHdr, nil)
	if status != http.StatusForbidden {
		t.Fatalf("ro-bot DELETE draft status = %d, want 403", status)
	}
}

func TestDraftAuthz_DeleteAndRecreateRotatesDraftID(t *testing.T) {
	t.Parallel()
	f := newDraftAuthzFixture(t)

	d1 := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# Draft v1", ""), http.StatusOK))
	issued := stage6Decode[collab.IssuedDelegation](t, v2Call(t, f.testAPI, http.MethodPost,
		"/api/v1/auth/delegations", f.aliceHdr,
		server.DelegationCreateReq{
			AgentID:    "agent:bot",
			Scopes:     []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
			DraftID:    d1.DraftID,
			TTLSeconds: 3600,
		}, http.StatusCreated))
	botHdr := agentDelegationHeaders("agent:bot", issued.Token)

	// Works before delete.
	v2Call(t, f.testAPI, http.MethodGet, "/api/v1/drafts?entity_id="+f.entityA, botHdr, nil, http.StatusOK)

	// User deletes and recreates draft for the same entity_id.
	v2Call(t, f.testAPI, http.MethodDelete, "/api/v1/drafts?entity_id="+f.entityA+"&expected_rev=1", f.aliceHdr, nil, http.StatusNoContent)
	d2 := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# Draft recreated", ""), http.StatusOK))
	if d2.DraftID == "" || d2.DraftID == d1.DraftID {
		t.Fatalf("delete+recreate did not issue fresh draft_id: old=%q new=%q", d1.DraftID, d2.DraftID)
	}

	// Old single-draft delegation is permanently invalidated against the recreated draft.
	list := stage6Decode[server.DraftsResp](t, v2Call(t, f.testAPI, http.MethodGet, "/api/v1/drafts", botHdr, nil, http.StatusOK))
	if len(list.Drafts) != 0 {
		t.Fatalf("old single-draft delegation still listed recreated draft: %+v", list.Drafts)
	}
	v2Call(t, f.testAPI, http.MethodGet, "/api/v1/drafts?entity_id="+f.entityA, botHdr, nil, http.StatusNotFound)
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/drafts?entity_id="+f.entityA, botHdr, server.DraftPutReq{ContentMarkdown: "stale"}, http.StatusNotFound)
	wikiView := stage6Decode[server.WikiReadResp](t, v2Call(t, f.testAPI, http.MethodGet, "/api/v1/wiki/"+f.entityA, botHdr, nil, http.StatusOK))
	if wikiView.HasUserDraft {
		t.Fatal("HasUserDraft leaked recreated draft to old single-draft delegation")
	}
}

// TestDraftAuthz_Adversarial maps all 5 adversarial testing probes:
//   - Probe 1 (Sibling Entrypoints & Concurrency): Subtest_Probe1_ConcurrentRevokeAndWSNotification
//   - Probe 2 (Key-Space Collision & Side-Channel Zero-Leakage, CE-15): Subtest_Probe2_SingleDraftZeroSideChannelLeakage
//   - Probe 3 (Independent Oracles & Persistence Survival): Subtest_Probe3_PersistenceReloadAndTokenHashOracle
//   - Probe 4 (Privilege Separation, Fault Purity & Context Switch): Subtest_Probe4_WriteVsPublishSeparationAndNoSelfIssuance
//   - Probe 5 (Zero-Bypass External Seam & Boundary-Hostile Inputs): Subtest_Probe5_BoundaryHostileInputsAndClockExpiry
func TestDraftAuthz_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("Probe1_ConcurrentRevokeAndWSNotification", func(t *testing.T) {
		t.Parallel()
		f := newDraftAuthzFixture(t)
		draftA := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
			draftPutWithRev(0, "# A0", ""), http.StatusOK))
		issued := stage6Decode[collab.IssuedDelegation](t, v2Call(t, f.testAPI, http.MethodPost,
			"/api/v1/auth/delegations", f.aliceHdr,
			server.DelegationCreateReq{
				AgentID:    "agent:bot",
				Scopes:     []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
				DraftID:    draftA.DraftID,
				TTLSeconds: 3600,
			}, http.StatusCreated))
		botHdr := agentDelegationHeaders("agent:bot", issued.Token)

		// Establish a real WebSocket draft subscription before revoking to verify
		// concurrent revoke + live WS subscriber + HTTP list calls cleanly.
		ts := httptest.NewServer(f.handler)
		t.Cleanup(ts.Close)
		wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/v1/ws?channel=drafts"
		wsHdr := http.Header{}
		for k, v := range botHdr {
			wsHdr.Set(k, v)
		}
		wsCtx, wsCancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer wsCancel()
		conn, _, err := websocket.Dial(wsCtx, wsURL, &websocket.DialOptions{HTTPHeader: wsHdr})
		if err != nil {
			t.Fatalf("websocket.Dial: %v", err)
		}
		defer func() { _ = conn.CloseNow() }()

		var wg sync.WaitGroup
		var unexpectedStatus atomic.Int32
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 6 {
					st, _ := f.do(t, http.MethodGet, "/api/v1/drafts", botHdr, nil)
					if st != http.StatusOK && st != http.StatusUnauthorized {
						unexpectedStatus.Add(1)
					}
				}
			}()
		}
		v2Call(t, f.testAPI, http.MethodDelete, "/api/v1/auth/delegations/"+issued.Credential.DelegationID, f.aliceHdr, nil, http.StatusOK)
		wg.Wait()
		if got := unexpectedStatus.Load(); got != 0 {
			t.Fatalf("unexpected HTTP statuses during concurrent revoke: %d", got)
		}
		// Trigger a post-revoke draft mutation; the revoked WS subscriber must not receive it.
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
			draftPutWithRev(1, "# Post-revoke update", ""), http.StatusOK)
		readCtx, readCancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		defer readCancel()
		if _, msg, readErr := conn.Read(readCtx); readErr == nil {
			t.Fatalf("revoked WS subscriber unexpectedly received frame: %s", string(msg))
		}
		// After revoke completes, every subsequent HTTP call must fail with 401.
		st, _ := f.do(t, http.MethodGet, "/api/v1/drafts", botHdr, nil)
		if st != http.StatusUnauthorized {
			t.Fatalf("post-revoke status = %d, want 401", st)
		}
	})

	t.Run("Probe2_SingleDraftZeroSideChannelLeakage", func(t *testing.T) {
		t.Parallel()
		f := newDraftAuthzFixture(t)
		const secretB = "TOP_SECRET_DRAFT_B_BODY"
		const bobBody = "BOB_PRIVATE_DRAFT_A_BODY"

		draftA := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
			draftPutWithRev(0, "# Alice A", ""), http.StatusOK))
		draftB := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/drafts?entity_id="+f.entityB, f.aliceHdr,
			draftPutWithRev(0, secretB, ""), http.StatusOK))
		// Same entity_id owned by user:bob (key-space isolation).
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/drafts?entity_id="+f.entityA, f.bobHdr,
			draftPutWithRev(0, bobBody, ""), http.StatusOK)

		issued := stage6Decode[collab.IssuedDelegation](t, v2Call(t, f.testAPI, http.MethodPost,
			"/api/v1/auth/delegations", f.aliceHdr,
			server.DelegationCreateReq{
				AgentID:    "agent:bot",
				Scopes:     []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
				DraftID:    draftA.DraftID,
				TTLSeconds: 3600,
			}, http.StatusCreated))
		botHdr := agentDelegationHeaders("agent:bot", issued.Token)

		// 1. GET /api/v1/drafts returns ONLY draft A, zero mention of B or Bob.
		listRaw := v2Call(t, f.testAPI, http.MethodGet, "/api/v1/drafts", botHdr, nil, http.StatusOK)
		stage6NoLeak(t, listRaw, draftB.DraftID, f.entityB, secretB, bobBody, "user:bob")
		list := stage6Decode[server.DraftsResp](t, listRaw)
		if len(list.Drafts) != 1 || list.Drafts[0].DraftID != draftA.DraftID {
			t.Fatalf("draft list = %+v, want only draftA", list.Drafts)
		}

		// 2. Direct GET / DELETE on draft B (by entity_id or draft_id) returns 404 and leaves B intact.
		for _, req := range []struct{ method, path string }{
			{http.MethodGet, "/api/v1/drafts?entity_id=" + f.entityB},
			{http.MethodGet, "/api/v1/drafts/" + draftB.DraftID},
			{http.MethodDelete, "/api/v1/drafts?entity_id=" + f.entityB},
			{http.MethodDelete, "/api/v1/drafts/" + draftB.DraftID},
		} {
			raw := v2Call(t, f.testAPI, req.method, req.path, botHdr, nil, http.StatusNotFound)
			stage6NoLeak(t, raw, secretB, draftB.DraftID)
		}
		stillB := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodGet,
			"/api/v1/drafts?entity_id="+f.entityB, f.aliceHdr, nil, http.StatusOK))
		if stillB.ContentMarkdown != secretB {
			t.Fatalf("draft B was modified or deleted: %+v", stillB)
		}

		// 3. HasUserDraft on wiki GET returns true for A and false for B.
		wikiA := stage6Decode[server.WikiReadResp](t, v2Call(t, f.testAPI, http.MethodGet, "/api/v1/wiki/"+f.entityA, botHdr, nil, http.StatusOK))
		if !wikiA.HasUserDraft {
			t.Fatal("expected HasUserDraft=true for authorized draft A")
		}
		wikiB := stage6Decode[server.WikiReadResp](t, v2Call(t, f.testAPI, http.MethodGet, "/api/v1/wiki/"+f.entityB, botHdr, nil, http.StatusOK))
		if wikiB.HasUserDraft {
			t.Fatal("HasUserDraft leaked existence of unauthorized draft B")
		}

		// 4. WebSocket draft channel delivers A updates and NEVER delivers B updates/deletes.
		ts := httptest.NewServer(f.handler)
		t.Cleanup(ts.Close)
		wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/v1/ws?channel=drafts"
		wsHdr := http.Header{}
		for k, v := range botHdr {
			wsHdr.Set(k, v)
		}
		wsCtx, wsCancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer wsCancel()
		conn, _, err := websocket.Dial(wsCtx, wsURL, &websocket.DialOptions{HTTPHeader: wsHdr})
		if err != nil {
			t.Fatalf("websocket.Dial: %v", err)
		}
		defer func() { _ = conn.CloseNow() }()

		// Trigger mutation on B first, then mutation on A. The first WS frame MUST be A (never B).
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/drafts?entity_id="+f.entityB, f.aliceHdr,
			draftPutWithRev(1, "B updated silently", ""), http.StatusOK)
		v2Call(t, f.testAPI, http.MethodDelete, "/api/v1/drafts?entity_id="+f.entityB+"&expected_rev=2", f.aliceHdr, nil, http.StatusNoContent)
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
			draftPutWithRev(1, "# A updated", ""), http.StatusOK)

		_, msg, err := conn.Read(wsCtx)
		if err != nil {
			t.Fatalf("conn.Read: %v", err)
		}
		var note server.DraftNotification
		if err := json.Unmarshal(msg, &note); err != nil {
			t.Fatalf("unmarshal DraftNotification: %v", err)
		}
		if note.DraftID != draftA.DraftID || note.EntityID != f.entityA {
			t.Fatalf("WS leaked unauthorized draft notification: %+v", note)
		}
	})

	t.Run("Probe3_PersistenceReloadAndTokenHashOracle", func(t *testing.T) {
		t.Parallel()
		f := newDraftAuthzFixture(t)
		draftA := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
			draftPutWithRev(0, "# Durable", ""), http.StatusOK))
		issued := stage6Decode[collab.IssuedDelegation](t, v2Call(t, f.testAPI, http.MethodPost,
			"/api/v1/auth/delegations", f.aliceHdr,
			server.DelegationCreateReq{
				AgentID:    "agent:bot",
				Scopes:     []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
				DraftID:    draftA.DraftID,
				TTLSeconds: 3600,
			}, http.StatusCreated))
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/drafts/"+draftA.DraftID,
			agentDelegationHeaders("agent:bot", issued.Token),
			draftPutWithRev(1, "# Persisted by bot", ""), http.StatusOK)

		// Reopen SQLite store independently and verify durability + hashed token oracle.
		reopened, err := collab.OpenSQLiteStore(t.Context(), f.dbPath)
		if err != nil {
			t.Fatalf("reopen sqlite: %v", err)
		}
		defer func() { _ = reopened.Close() }()
		reloadedDraft, err := reopened.GetUserDraft(t.Context(), "user:alice", f.entityA)
		if err != nil {
			t.Fatalf("reloaded GetUserDraft: %v", err)
		}
		if reloadedDraft.DraftID != draftA.DraftID || reloadedDraft.LastEditorPrincipal != "agent:bot" || reloadedDraft.DelegationID != issued.Credential.DelegationID {
			t.Fatalf("reloaded draft audit mismatch: %+v", reloadedDraft)
		}
		rawDB, err := sql.Open("sqlite", f.dbPath)
		if err != nil {
			t.Fatalf("open raw sqlite: %v", err)
		}
		defer func() { _ = rawDB.Close() }()
		var tokenHash string
		if err := rawDB.QueryRowContext(t.Context(), `SELECT token_hash FROM delegation_credentials WHERE delegation_id = ?`, issued.Credential.DelegationID).Scan(&tokenHash); err != nil {
			t.Fatalf("query token_hash: %v", err)
		}
		if tokenHash == issued.Token || strings.Contains(tokenHash, issued.Token) {
			t.Fatalf("plaintext token persisted in SQLite")
		}
	})

	t.Run("Probe4_WriteVsPublishSeparationAndNoSelfIssuance", func(t *testing.T) {
		t.Parallel()
		f := newDraftAuthzFixture(t)
		draftA := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
			draftPutWithRev(0, "# Draft A", ""), http.StatusOK))

		// Delegation with ONLY draft:write (no wiki:publish).
		writeOnly := stage6Decode[collab.IssuedDelegation](t, v2Call(t, f.testAPI, http.MethodPost,
			"/api/v1/auth/delegations", f.aliceHdr,
			server.DelegationCreateReq{
				AgentID:     "agent:bot",
				Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
				SpacePrefix: "/sales",
				TTLSeconds:  3600,
			}, http.StatusCreated))
		writeOnlyHdr := agentDelegationHeaders("agent:bot", writeOnly.Token)

		// Attempting to publish wiki with draft:write-only delegation MUST be rejected with 403.
		st, _ := f.do(t, http.MethodPut, "/api/v1/wiki/"+f.entityA, writeOnlyHdr, server.WikiPutReq{
			BaseVersion: 1, ContentMarkdown: "# Bypass attempt", Summary: "illegal publish",
		})
		if st != http.StatusForbidden {
			t.Fatalf("draft:write-only delegation publish status = %d, want 403", st)
		}

		// Delegation with wiki:publish in REVIEW_REQUIRED space still produces 202 PENDING proposal (cannot bypass approval).
		pubCred := stage6Decode[collab.IssuedDelegation](t, v2Call(t, f.testAPI, http.MethodPost,
			"/api/v1/auth/delegations", f.aliceHdr,
			server.DelegationCreateReq{
				AgentID:     "agent:bot",
				Scopes:      []collab.DelegationScope{collab.DelegationScopeWikiPublish},
				SpacePrefix: "/sales",
				TTLSeconds:  3600,
			}, http.StatusCreated))
		pubResp := stage6Decode[server.WikiPutResp](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/wiki/"+f.entityA, agentDelegationHeaders("agent:bot", pubCred.Token),
			server.WikiPutReq{BaseVersion: 1, ContentMarkdown: "# Proposal via publish scope", Summary: "proposal"},
			http.StatusAccepted))
		if pubResp.Proposal == nil || pubResp.Proposal.Status != collab.ProposalPending || pubResp.Document != nil {
			t.Fatalf("wiki:publish bypassed review-required gate: %+v", pubResp)
		}

		// Unbonded agents may not mint, list, or revoke delegations.
		unbondedHdr := agentDelegationHeaders("agent:bot", "")
		st, _ = f.do(t, http.MethodPost, "/api/v1/auth/delegations", unbondedHdr, server.DelegationCreateReq{
			AgentID: "agent:impostor", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, DraftID: draftA.DraftID,
		})
		if st != http.StatusForbidden {
			t.Fatalf("unbonded agent delegation create status = %d, want 403", st)
		}
		st, _ = f.do(t, http.MethodGet, "/api/v1/auth/delegations", unbondedHdr, nil)
		if st != http.StatusForbidden {
			t.Fatalf("unbonded agent delegation list status = %d, want 403", st)
		}
		st, _ = f.do(t, http.MethodDelete, "/api/v1/auth/delegations/"+writeOnly.Credential.DelegationID, unbondedHdr, nil)
		if st != http.StatusForbidden {
			t.Fatalf("unbonded agent delegation revoke status = %d, want 403", st)
		}

		// A delegated agent may derive only an attenuated child (Issue #9); this
		// draft-pin-only request fails attenuation, and list/delete stay forbidden.
		st, _ = f.do(t, http.MethodPost, "/api/v1/auth/delegations", writeOnlyHdr, server.DelegationCreateReq{
			AgentID: "agent:impostor", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, DraftID: draftA.DraftID,
		})
		if st != http.StatusBadRequest {
			t.Fatalf("delegated agent attenuated child status = %d, want 400", st)
		}
		st, _ = f.do(t, http.MethodGet, "/api/v1/auth/delegations", writeOnlyHdr, nil)
		if st != http.StatusForbidden {
			t.Fatalf("delegated agent delegation list status = %d, want 403", st)
		}
		st, _ = f.do(t, http.MethodDelete, "/api/v1/auth/delegations/"+writeOnly.Credential.DelegationID, writeOnlyHdr, nil)
		if st != http.StatusForbidden {
			t.Fatalf("delegated agent legacy delete revoke status = %d, want 403", st)
		}

		// Stolen token presented by another agent -> 403.
		st, _ = f.do(t, http.MethodGet, "/api/v1/drafts", agentDelegationHeaders("agent:impostor", writeOnly.Token), nil)
		if st != http.StatusForbidden {
			t.Fatalf("impostor agent using stolen token status = %d, want 403", st)
		}

		// Spoofed OnBehalfOfUser disagreeing with delegation owner -> 403.
		spoofed := agentDelegationHeaders("agent:bot", writeOnly.Token)
		spoofed[server.HeaderOnBehalfOf] = "user:admin"
		st, _ = f.do(t, http.MethodGet, "/api/v1/drafts", spoofed, nil)
		if st != http.StatusForbidden {
			t.Fatalf("spoofed OnBehalfOf mismatch status = %d, want 403", st)
		}

		// Cross-user revocation attempt -> 404 and credential stays active.
		v2Call(t, f.testAPI, http.MethodDelete, "/api/v1/auth/delegations/"+writeOnly.Credential.DelegationID, f.bobHdr, nil, http.StatusNotFound)
		v2Call(t, f.testAPI, http.MethodGet, "/api/v1/drafts", writeOnlyHdr, nil, http.StatusOK)
	})

	t.Run("Probe5_BoundaryHostileInputsAndClockExpiry", func(t *testing.T) {
		t.Parallel()
		f := newDraftAuthzFixture(t)

		// Boundary-hostile creation inputs fail closed with 400/404.
		badReqs := []struct {
			name   string
			req    server.DelegationCreateReq
			status int
		}{
			{"empty_scopes", server.DelegationCreateReq{AgentID: "agent:bot", SpacePrefix: "/sales"}, http.StatusBadRequest},
			{"unknown_scope", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{"admin:all"}, SpacePrefix: "/sales"}, http.StatusBadRequest},
			{"no_resource_scope", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}}, http.StatusBadRequest},
			{"traversal_prefix", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, SpacePrefix: "/sales/../hr"}, http.StatusBadRequest},
			{"negative_ttl", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, SpacePrefix: "/sales", TTLSeconds: -10}, http.StatusBadRequest},
			{"nonexistent_draft_id", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, DraftID: "draft-missing"}, http.StatusNotFound},
		}
		for _, tc := range badReqs {
			st, _ := f.do(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, tc.req)
			if st != tc.status {
				t.Fatalf("%s: status = %d, want %d", tc.name, st, tc.status)
			}
		}

		// Deterministic clock expiry (zero time.Sleep).
		issued := stage6Decode[collab.IssuedDelegation](t, v2Call(t, f.testAPI, http.MethodPost,
			"/api/v1/auth/delegations", f.aliceHdr,
			server.DelegationCreateReq{
				AgentID:     "agent:bot",
				Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead},
				SpacePrefix: "/sales",
				TTLSeconds:  60,
			}, http.StatusCreated))
		botHdr := agentDelegationHeaders("agent:bot", issued.Token)
		v2Call(t, f.testAPI, http.MethodGet, "/api/v1/drafts", botHdr, nil, http.StatusOK)

		f.advanceClock(61 * time.Second)
		st, _ := f.do(t, http.MethodGet, "/api/v1/drafts", botHdr, nil)
		if st != http.StatusUnauthorized {
			t.Fatalf("expired delegation status = %d, want 401", st)
		}

		// USER principal presenting a delegation token -> 403.
		issued2 := stage6Decode[collab.IssuedDelegation](t, v2Call(t, f.testAPI, http.MethodPost,
			"/api/v1/auth/delegations", f.aliceHdr,
			server.DelegationCreateReq{
				AgentID:     "agent:bot",
				Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead},
				SpacePrefix: "/sales",
				TTLSeconds:  60,
			}, http.StatusCreated))
		userWithToken := headersFor(protocol.PrincipalUser, "user:alice")
		userWithToken[server.HeaderDelegationToken] = issued2.Token
		st, _ = f.do(t, http.MethodGet, "/api/v1/drafts", userWithToken, nil)
		if st != http.StatusForbidden {
			t.Fatalf("USER with delegation token status = %d, want 403", st)
		}
	})
}

func TestDraftWebSocket_DeliveryRechecksAuthz(t *testing.T) {
	t.Parallel()
	f := newDraftAuthzFixture(t)
	draftA := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# WS Delivery Seam", ""), http.StatusOK))
	issued := stage6Decode[collab.IssuedDelegation](t, v2Call(t, f.testAPI, http.MethodPost,
		"/api/v1/auth/delegations", f.aliceHdr,
		server.DelegationCreateReq{
			AgentID:    "agent:bot",
			Scopes:     []collab.DelegationScope{collab.DelegationScopeDraftRead},
			DraftID:    draftA.DraftID,
			TTLSeconds: 60,
		}, http.StatusCreated))

	cred := issued.Credential
	authCtx := server.AuthContext{
		ActualPrincipal: protocol.CallerPrincipal{
			Kind:       protocol.PrincipalAgent,
			IdentityID: "agent:bot",
		},
		OwnerUserID:            "user:alice",
		DelegationID:           cred.DelegationID,
		Delegation:             &cred,
		DelegationTokenPresent: true,
	}
	note := server.DraftNotification{
		Type:        "draft.updated",
		DraftID:     draftA.DraftID,
		EntityID:    f.entityA,
		OwnerUserID: "user:alice",
		UpdatedAt:   f.now(),
	}

	// 1. Valid control: buffered notification is delivered.
	var delivered [][]byte
	f.srv.DeliverBufferedDraftNotification(t.Context(), authCtx, "", note, func(_ context.Context, payload []byte) error {
		delivered = append(delivered, append([]byte(nil), payload...))
		return nil
	})
	if len(delivered) != 1 {
		t.Fatalf("valid control delivered %d frames, want 1", len(delivered))
	}

	// 2. Catalog read access removed: buffered notification must NOT be written.
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/agents/ceilings", f.adminHdr, map[string]any{
		"agent_id": "agent:bot", "allowed_prefixes": []string{"/other"}, "max_perm": int(domain.PermRead),
	}, http.StatusOK)
	var afterCeiling [][]byte
	f.srv.DeliverBufferedDraftNotification(t.Context(), authCtx, "", note, func(_ context.Context, payload []byte) error {
		afterCeiling = append(afterCeiling, append([]byte(nil), payload...))
		return nil
	})
	if len(afterCeiling) != 0 {
		t.Fatalf("expected 0 frames after catalog read access removed, got %d", len(afterCeiling))
	}

	// Restore ceiling, then expire credential: buffered notification must NOT be written.
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/agents/ceilings", f.adminHdr, map[string]any{
		"agent_id": "agent:bot", "allowed_prefixes": []string{"/sales"}, "max_perm": int(domain.PermRead | domain.PermWrite),
	}, http.StatusOK)
	f.advanceClock(61 * time.Second)
	var afterExpiry [][]byte
	f.srv.DeliverBufferedDraftNotification(t.Context(), authCtx, "", note, func(_ context.Context, payload []byte) error {
		afterExpiry = append(afterExpiry, append([]byte(nil), payload...))
		return nil
	})
	if len(afterExpiry) != 0 {
		t.Fatalf("expected 0 frames after delegation expiry, got %d", len(afterExpiry))
	}
}

func TestDraftAuthz_ExistenceDenialParity(t *testing.T) {
	t.Parallel()
	f := newDraftAuthzFixture(t)
	const secretB = "OUT_OF_RESOURCE_SECRET_B"
	draftA := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# Draft A", ""), http.StatusOK))
	draftB := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityB, f.aliceHdr,
		draftPutWithRev(0, secretB, ""), http.StatusOK))

	// Read-only single-draft credential scoped ONLY to draft A.
	readOnlyA := stage6Decode[collab.IssuedDelegation](t, v2Call(t, f.testAPI, http.MethodPost,
		"/api/v1/auth/delegations", f.aliceHdr,
		server.DelegationCreateReq{
			AgentID:    "agent:bot",
			Scopes:     []collab.DelegationScope{collab.DelegationScopeDraftRead},
			DraftID:    draftA.DraftID,
			TTLSeconds: 3600,
		}, http.StatusCreated))
	botHdr := agentDelegationHeaders("agent:bot", readOnlyA.Token)

	cases := []struct {
		name       string
		method     string
		outOfScope string
		absent     string
		body       any
	}{
		{
			name:       "get_by_id",
			method:     http.MethodGet,
			outOfScope: "/api/v1/drafts/" + draftB.DraftID,
			absent:     "/api/v1/drafts/draft-does-not-exist",
		},
		{
			name:       "get_by_entity",
			method:     http.MethodGet,
			outOfScope: "/api/v1/drafts?entity_id=" + f.entityB,
			absent:     "/api/v1/drafts?entity_id=person:nonexistent",
		},
		{
			name:       "put_by_id",
			method:     http.MethodPut,
			outOfScope: "/api/v1/drafts/" + draftB.DraftID,
			absent:     "/api/v1/drafts/draft-does-not-exist",
			body:       server.DraftPutReq{ContentMarkdown: "# probe"},
		},
		{
			name:       "put_by_entity",
			method:     http.MethodPut,
			outOfScope: "/api/v1/drafts?entity_id=" + f.entityB,
			absent:     "/api/v1/drafts?entity_id=person:nonexistent",
			body:       server.DraftPutReq{ContentMarkdown: "# probe"},
		},
		{
			name:       "delete_by_id",
			method:     http.MethodDelete,
			outOfScope: "/api/v1/drafts/" + draftB.DraftID,
			absent:     "/api/v1/drafts/draft-does-not-exist",
		},
		{
			name:       "delete_by_entity",
			method:     http.MethodDelete,
			outOfScope: "/api/v1/drafts?entity_id=" + f.entityB,
			absent:     "/api/v1/drafts?entity_id=person:nonexistent",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stOut, bodyOut := f.do(t, tc.method, tc.outOfScope, botHdr, tc.body)
			stAbs, bodyAbs := f.do(t, tc.method, tc.absent, botHdr, tc.body)
			if stOut != http.StatusNotFound || stAbs != http.StatusNotFound {
				t.Fatalf("status mismatch: outOfScope=%d absent=%d (want both 404)", stOut, stAbs)
			}
			if string(bodyOut) != string(bodyAbs) {
				t.Fatalf("body mismatch (existence oracle!): outOfScope=%q absent=%q", string(bodyOut), string(bodyAbs))
			}
			stage6NoLeak(t, bodyOut, secretB, draftB.DraftID, f.entityB)
		})
	}

	// Verify draft B is completely unmutated.
	stillB := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodGet,
		"/api/v1/drafts?entity_id="+f.entityB, f.aliceHdr, nil, http.StatusOK))
	if stillB.ContentMarkdown != secretB || stillB.DraftID != draftB.DraftID {
		t.Fatalf("draft B mutated during parity probes: %+v", stillB)
	}
}

func TestDelegationMiddleware_RouteIsolation(t *testing.T) {
	t.Parallel()
	f := newDraftAuthzFixture(t)
	draftA := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.entityA, f.aliceHdr,
		draftPutWithRev(0, "# Isolated", ""), http.StatusOK))
	issued := stage6Decode[collab.IssuedDelegation](t, v2Call(t, f.testAPI, http.MethodPost,
		"/api/v1/auth/delegations", f.aliceHdr,
		server.DelegationCreateReq{
			AgentID:    "agent:bot",
			Scopes:     []collab.DelegationScope{collab.DelegationScopeDraftRead},
			DraftID:    draftA.DraftID,
			TTLSeconds: 3600,
		}, http.StatusCreated))
	botHdr := agentDelegationHeaders("agent:bot", issued.Token)

	// 1. Synthetic unrelated handler behind PrincipalMiddleware + DelegationMiddleware
	// MUST receive the original unmutated agent principal (OnBehalfOfUser == "").
	var observed protocol.CallerPrincipal
	var observedAuthCtx server.AuthContext
	unrelated := server.PrincipalMiddleware(nil)(
		server.DelegationMiddleware(f.delegations, f.now)(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				observed, _ = server.PrincipalFromContext(r.Context())
				observedAuthCtx, _ = server.AuthContextFromContext(r.Context())
				w.WriteHeader(http.StatusOK)
			}),
		),
	)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/unrelated", nil)
	for k, v := range botHdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	unrelated.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("unrelated handler status = %d, want 200", rec.Code)
	}
	if observed.Kind != protocol.PrincipalAgent || observed.IdentityID != "agent:bot" || observed.OnBehalfOfUser != "" {
		t.Fatalf("unrelated handler principal mutated by draft delegation: %+v", observed)
	}
	if observedAuthCtx.OwnerUserID != "user:alice" || observedAuthCtx.DelegationID != issued.Credential.DelegationID {
		t.Fatalf("expected AuthContext to carry verified delegation: %+v", observedAuthCtx)
	}

	// 2. Approved draft handler retains delegated identity and succeeds.
	got := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodGet,
		"/api/v1/drafts/"+draftA.DraftID, botHdr, nil, http.StatusOK))
	if got.DraftID != draftA.DraftID || got.OwnerUserID != "user:alice" {
		t.Fatalf("authorized draft handler returned %+v", got)
	}
}

func TestDraftAuthz_NilStoreStillRejectsUnbondedAgent(t *testing.T) {
	t.Parallel()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	t.Cleanup(func() {
		_ = cluster.WaitOutboxDrained(testOutboxDrainTimeout)
		_ = cluster.Close()
	})
	srv, err := server.NewServer(cluster.Invoker(), server.Options{})
	if err != nil {
		t.Fatalf("NewServer(nil CollabStore): %v", err)
	}
	t.Cleanup(srv.Close)

	doReq := func(method, path string, hdr map[string]string) int {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(`{"content_markdown":"# x"}`))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec.Code
	}

	unbonded := agentDelegationHeaders("agent:bot", "")
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/drafts"},
		{http.MethodGet, "/api/v1/drafts/draft-1"},
		{http.MethodPut, "/api/v1/drafts?entity_id=person:a"},
		{http.MethodDelete, "/api/v1/drafts?entity_id=person:a"},
	} {
		if st := doReq(tc.method, tc.path, unbonded); st != http.StatusForbidden {
			t.Fatalf("nil-store unbonded %s %s = %d, want 403", tc.method, tc.path, st)
		}
	}

	// Authenticated human user retains ordinary backend-unavailable response (500/503).
	userHdr := headersFor(protocol.PrincipalUser, "user:alice")
	if st := doReq(http.MethodGet, "/api/v1/drafts", userHdr); st < 500 {
		t.Fatalf("nil-store authenticated user GET /api/v1/drafts = %d, want 5xx", st)
	}
}
