package server_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

type delegationAuditLog struct {
	Event              string   `json:"event"`
	Minter             string   `json:"minter"`
	OwnerUserID        string   `json:"owner_user_id"`
	AgentID            string   `json:"agent_id"`
	ParentDelegationID string   `json:"parent_delegation_id"`
	Scopes             []string `json:"scopes"`
	ReadSpacePrefixes  []string `json:"read_space_prefixes"`
	WriteSpacePrefixes []string `json:"write_space_prefixes"`
	TTL                string   `json:"ttl"`
	TTLSeconds         int64    `json:"ttl_seconds"`
	DelegationID       string   `json:"delegation_id"`
}

func decodeDelegationAuditLogs(t *testing.T, buf *bytes.Buffer) []delegationAuditLog {
	t.Helper()
	text := strings.TrimSpace(buf.String())
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	out := make([]delegationAuditLog, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record delegationAuditLog
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode delegation audit log %q: %v", line, err)
		}
		out = append(out, record)
	}
	return out
}

func servicePrincipalDelegationHeaders(identity, ownerUserID string) map[string]string {
	headers := headersFor(protocol.PrincipalAgent, identity)
	if ownerUserID != "" {
		headers[server.HeaderOnBehalfOf] = ownerUserID
	}
	return headers
}

func newServiceDelegationFixture(
	t *testing.T,
	configure func(*server.Options),
) (*delegationRESTFixture, *bytes.Buffer) {
	t.Helper()
	auditBuf := &bytes.Buffer{}
	f := newDelegationRESTFixtureWithOptions(t, emptyDelegationSearchBackend{}, func(opts *server.Options) {
		opts.AuditLogger = slog.New(slog.NewJSONHandler(auditBuf, nil))
		if configure != nil {
			configure(opts)
		}
	})
	return f, auditBuf
}

func assertStringSet(t *testing.T, name string, got, want []string) {
	t.Helper()
	gotCopy := append([]string(nil), got...)
	wantCopy := append([]string(nil), want...)
	slices.Sort(gotCopy)
	slices.Sort(wantCopy)
	if !slices.Equal(gotCopy, wantCopy) {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func assertDelegationAuditRecord(t *testing.T, got delegationAuditLog, want delegationAuditLog) {
	t.Helper()
	if got.Event != want.Event || got.Minter != want.Minter || got.OwnerUserID != want.OwnerUserID ||
		got.AgentID != want.AgentID || got.ParentDelegationID != want.ParentDelegationID ||
		got.TTL != want.TTL || got.TTLSeconds != want.TTLSeconds || got.DelegationID != want.DelegationID {
		t.Fatalf("audit record = %+v, want %+v", got, want)
	}
	assertStringSet(t, "audit scopes", got.Scopes, want.Scopes)
	assertStringSet(t, "audit read_space_prefixes", got.ReadSpacePrefixes, want.ReadSpacePrefixes)
	assertStringSet(t, "audit write_space_prefixes", got.WriteSpacePrefixes, want.WriteSpacePrefixes)
}

func TestServiceDelegation_ConfigDefaultsAndNormalization(t *testing.T) {
	t.Parallel()
	if server.DefaultMaxServiceDelegationTTL <= 0 || server.DefaultMaxServiceDelegationTTL > 15*time.Minute {
		t.Fatalf("DefaultMaxServiceDelegationTTL = %s, want (0, 15m]", server.DefaultMaxServiceDelegationTTL)
	}
	defaultCeiling := server.DefaultServiceDelegationScopeCeiling()
	assertStringSet(t, "default scope ceiling", scopeStrings(defaultCeiling), []string{
		string(collab.DelegationScopeEventsPoll),
		string(collab.DelegationScopeObservationWrite),
		string(collab.DelegationScopeDraftRead),
		string(collab.DelegationScopeDraftWrite),
	})
	if slices.Contains(defaultCeiling, collab.DelegationScopeWikiPublish) {
		t.Fatal("default service delegation scope ceiling must ban wiki:publish")
	}

	normalized, err := server.NormalizeTrustedServicePrincipals([]string{
		"cortex", "agent:cortex", " agent:ops ", "",
	})
	if err != nil {
		t.Fatalf("NormalizeTrustedServicePrincipals: %v", err)
	}
	if !slices.Equal(normalized, []string{"agent:cortex", "agent:ops"}) {
		t.Fatalf("normalized trusted principals = %v, want [agent:cortex agent:ops]", normalized)
	}
	for _, invalid := range [][]string{{"user:alice"}, {"system:cortex"}, {"agent:"}} {
		if _, err := server.NormalizeTrustedServicePrincipals(invalid); err == nil {
			t.Fatalf("NormalizeTrustedServicePrincipals(%v) succeeded, want error", invalid)
		}
	}
}

func scopeStrings(scopes []collab.DelegationScope) []string {
	out := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		out = append(out, string(scope))
	}
	return out
}

func TestServiceDelegation_NewServerRejectsInvalidServiceConfig(t *testing.T) {
	t.Parallel()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	t.Cleanup(func() {
		_ = cluster.WaitOutboxDrained(testOutboxDrainTimeout)
		_ = cluster.Close()
	})
	for _, tc := range []struct {
		name string
		opts server.Options
	}{
		{"invalid_principal", server.Options{TrustedServicePrincipals: []string{"user:alice"}}},
		{"invalid_scope", server.Options{ServiceDelegationScopeCeiling: []collab.DelegationScope{"admin:all"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := server.NewServer(cluster.Invoker(), tc.opts); err == nil {
				t.Fatal("NewServer succeeded with invalid service delegation config")
			}
		})
	}
}

func TestServiceDelegation_TrustedRootMintAuditTTLAndUsage(t *testing.T) {
	t.Parallel()
	f, auditBuf := newServiceDelegationFixture(t, func(opts *server.Options) {
		opts.TrustedServicePrincipals = []string{"cortex"}
		opts.MaxServiceDelegationTTL = 10 * time.Minute
	})
	serviceHdr := servicePrincipalDelegationHeaders("agent:cortex", "user:alice")

	t.Run("root_mint_records_all_audit_fields_and_is_usable", func(t *testing.T) {
		auditBuf.Reset()
		now := f.now()
		req := server.DelegationCreateReq{
			AgentID:            "agent:bot",
			Scopes:             []collab.DelegationScope{collab.DelegationScopeEventsPoll, collab.DelegationScopeObservationWrite, collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/sales"},
			TTLSeconds:         600,
		}
		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", serviceHdr, req)
		assertDelegationStatus(t, "service root mint", status, http.StatusCreated, raw)
		issued := stage6Decode[collab.IssuedDelegation](t, raw)
		if issued.Token == "" || issued.Credential.OwnerUserID != "user:alice" ||
			issued.Credential.AgentID != "agent:bot" || issued.Credential.ParentDelegationID != "" ||
			issued.Credential.Depth != 0 || !issued.Credential.ExpiresAt.Equal(now.Add(10*time.Minute)) {
			t.Fatalf("service root credential = %+v", issued)
		}
		assertStringSet(t, "minted scopes", scopeStrings(issued.Credential.Scopes), scopeStrings(req.Scopes))
		assertStringSet(t, "minted read prefixes", issued.Credential.ReadSpacePrefixes, []string{"/sales"})
		assertStringSet(t, "minted write prefixes", issued.Credential.WriteSpacePrefixes, []string{"/sales"})

		logs := decodeDelegationAuditLogs(t, auditBuf)
		if len(logs) != 1 {
			t.Fatalf("audit records = %d, want 1: %+v", len(logs), logs)
		}
		assertDelegationAuditRecord(t, logs[0], delegationAuditLog{
			Event:              "service_minted",
			Minter:             "agent:cortex",
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			ParentDelegationID: "",
			Scopes:             scopeStrings(req.Scopes),
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/sales"},
			TTL:                "10m0s",
			TTLSeconds:         600,
			DelegationID:       issued.Credential.DelegationID,
		})

		status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", pureDelegationHeaders(issued.Token), nil)
		assertDelegationStatus(t, "service-minted root usage", status, http.StatusOK, raw)
	})

	t.Run("omitted_ttl_uses_configured_cap", func(t *testing.T) {
		auditBuf.Reset()
		now := f.now()
		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", serviceHdr, server.DelegationCreateReq{
			AgentID:           "agent:bot",
			Scopes:            []collab.DelegationScope{collab.DelegationScopeEventsPoll},
			ReadSpacePrefixes: []string{"/sales"},
		})
		assertDelegationStatus(t, "service root default ttl", status, http.StatusCreated, raw)
		issued := stage6Decode[collab.IssuedDelegation](t, raw)
		if !issued.Credential.ExpiresAt.Equal(now.Add(10 * time.Minute)) {
			t.Fatalf("default service TTL expires_at = %s, want %s", issued.Credential.ExpiresAt, now.Add(10*time.Minute))
		}
		logs := decodeDelegationAuditLogs(t, auditBuf)
		if len(logs) != 1 || logs[0].TTLSeconds != 600 || logs[0].TTL != "10m0s" {
			t.Fatalf("default ttl audit = %+v", logs)
		}
	})

	t.Run("draft_pin_mint_is_usable_and_audited", func(t *testing.T) {
		auditBuf.Reset()
		draft := f.createDraft(t, f.salesEntity)
		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", serviceHdr, server.DelegationCreateReq{
			AgentID:    "agent:bot",
			Scopes:     []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
			DraftID:    draft.DraftID,
			TTLSeconds: 120,
		})
		assertDelegationStatus(t, "service draft-pin mint", status, http.StatusCreated, raw)
		issued := stage6Decode[collab.IssuedDelegation](t, raw)
		if issued.Credential.DraftID != draft.DraftID || issued.Credential.ParentDelegationID != "" {
			t.Fatalf("draft-pin credential = %+v", issued.Credential)
		}
		logs := decodeDelegationAuditLogs(t, auditBuf)
		if len(logs) != 1 || logs[0].Event != "service_minted" || logs[0].TTL != "2m0s" ||
			len(logs[0].ReadSpacePrefixes) != 0 || len(logs[0].WriteSpacePrefixes) != 0 {
			t.Fatalf("draft-pin audit = %+v", logs)
		}
		status, raw = f.serve(t, http.MethodGet, "/api/v1/drafts/"+draft.DraftID,
			pureDelegationHeaders(issued.Token), nil)
		assertDelegationStatus(t, "service draft-pin usage", status, http.StatusOK, raw)
	})

	t.Run("ttl_and_scope_failures_emit_no_audit", func(t *testing.T) {
		auditBuf.Reset()
		now := f.now()
		tooFar := now.Add(10*time.Minute + time.Second)
		for _, tc := range []struct {
			name   string
			req    server.DelegationCreateReq
			status int
		}{
			{"ttl_seconds_over_cap", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, ReadSpacePrefixes: []string{"/sales"}, TTLSeconds: 601}, http.StatusBadRequest},
			{"expires_at_over_cap", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, ReadSpacePrefixes: []string{"/sales"}, ExpiresAt: &tooFar}, http.StatusBadRequest},
			{"negative_ttl", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, ReadSpacePrefixes: []string{"/sales"}, TTLSeconds: -1}, http.StatusBadRequest},
			{"wiki_publish_banned_by_default", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeWikiPublish}, WriteSpacePrefixes: []string{"/sales"}, TTLSeconds: 60}, http.StatusForbidden},
			{"unknown_scope", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{"admin:all"}, ReadSpacePrefixes: []string{"/sales"}, TTLSeconds: 60}, http.StatusBadRequest},
			{"empty_scopes", server.DelegationCreateReq{AgentID: "agent:bot", ReadSpacePrefixes: []string{"/sales"}, TTLSeconds: 60}, http.StatusBadRequest},
			{"invalid_target_agent", server.DelegationCreateReq{AgentID: "user:alice", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, ReadSpacePrefixes: []string{"/sales"}, TTLSeconds: 60}, http.StatusBadRequest},
			{"service_principal_cannot_derive", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, ReadSpacePrefixes: []string{"/sales"}, ParentDelegationID: "dlg-parent", TTLSeconds: 60}, http.StatusForbidden},
			{"missing_resource", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, TTLSeconds: 60}, http.StatusBadRequest},
		} {
			status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", serviceHdr, tc.req)
			assertDelegationStatus(t, "service root "+tc.name, status, tc.status, raw)
		}
		if logs := decodeDelegationAuditLogs(t, auditBuf); len(logs) != 0 {
			t.Fatalf("failed service mints emitted audit records: %+v", logs)
		}
	})
}

func TestServiceDelegation_HumanPermissionIntersectionAndScopeCeiling(t *testing.T) {
	t.Parallel()
	f, auditBuf := newServiceDelegationFixture(t, func(opts *server.Options) {
		opts.TrustedServicePrincipals = []string{"agent:cortex"}
	})
	createTestSpaces(t, f.testAPI, f.adminHdr, "/limited")
	grantTestPermission(t, f.testAPI, f.adminHdr, "/limited", "user:alice", int(domain.PermRead))
	aliceHdr := servicePrincipalDelegationHeaders("agent:cortex", "user:alice")

	for _, tc := range []struct {
		name   string
		hdr    map[string]string
		req    server.DelegationCreateReq
		status int
	}{
		{
			name:   "read_scope_within_human_read_grant",
			hdr:    aliceHdr,
			req:    server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, ReadSpacePrefixes: []string{"/limited"}, TTLSeconds: 60},
			status: http.StatusCreated,
		},
		{
			name:   "events_poll_within_human_read_grant",
			hdr:    aliceHdr,
			req:    server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeEventsPoll}, ReadSpacePrefixes: []string{"/limited"}, TTLSeconds: 60},
			status: http.StatusCreated,
		},
		{
			name:   "write_scope_exceeds_human_read_only_grant",
			hdr:    aliceHdr,
			req:    server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftWrite}, WriteSpacePrefixes: []string{"/limited"}, TTLSeconds: 60},
			status: http.StatusForbidden,
		},
		{
			name:   "observation_write_exceeds_human_read_only_grant",
			hdr:    aliceHdr,
			req:    server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeObservationWrite}, WriteSpacePrefixes: []string{"/limited"}, TTLSeconds: 60},
			status: http.StatusForbidden,
		},
		{
			name:   "human_without_space_grant_denied",
			hdr:    servicePrincipalDelegationHeaders("agent:cortex", "user:bob"),
			req:    server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, ReadSpacePrefixes: []string{"/sales"}, TTLSeconds: 60},
			status: http.StatusForbidden,
		},
		{
			name:   "draft_pin_within_human_write_grant",
			hdr:    aliceHdr,
			req:    server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftWrite}, SpacePrefix: "/sales", TTLSeconds: 60},
			status: http.StatusCreated,
		},
		{
			name:   "missing_draft_returns_not_found",
			hdr:    aliceHdr,
			req:    server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, DraftID: "draft-missing", TTLSeconds: 60},
			status: http.StatusNotFound,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", tc.hdr, tc.req)
			assertDelegationStatus(t, tc.name, status, tc.status, raw)
		})
	}
	if logs := decodeDelegationAuditLogs(t, auditBuf); len(logs) != 3 {
		t.Fatalf("audit records = %d, want 3 successful service mints: %+v", len(logs), logs)
	}
}

func TestServiceDelegation_ConfiguredScopeCeilingControlsPublish(t *testing.T) {
	t.Parallel()
	t.Run("narrow_ceiling_denies_unlisted_scope", func(t *testing.T) {
		f, _ := newServiceDelegationFixture(t, func(opts *server.Options) {
			opts.TrustedServicePrincipals = []string{"agent:cortex"}
			opts.ServiceDelegationScopeCeiling = []collab.DelegationScope{collab.DelegationScopeEventsPoll}
		})
		hdr := servicePrincipalDelegationHeaders("agent:cortex", "user:alice")
		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", hdr, server.DelegationCreateReq{
			AgentID:           "agent:bot",
			Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
			ReadSpacePrefixes: []string{"/sales"},
			TTLSeconds:        60,
		})
		assertDelegationStatus(t, "scope outside configured ceiling", status, http.StatusForbidden, raw)
		status, raw = f.serve(t, http.MethodPost, "/api/v1/auth/delegations", hdr, server.DelegationCreateReq{
			AgentID:           "agent:bot",
			Scopes:            []collab.DelegationScope{collab.DelegationScopeEventsPoll},
			ReadSpacePrefixes: []string{"/sales"},
			TTLSeconds:        60,
		})
		assertDelegationStatus(t, "scope inside configured ceiling", status, http.StatusCreated, raw)
	})

	t.Run("explicit_publish_ceiling_and_human_write_permits_mint", func(t *testing.T) {
		f, auditBuf := newServiceDelegationFixture(t, func(opts *server.Options) {
			opts.TrustedServicePrincipals = []string{"agent:cortex"}
			opts.ServiceDelegationScopeCeiling = append(server.DefaultServiceDelegationScopeCeiling(), collab.DelegationScopeWikiPublish)
		})
		hdr := servicePrincipalDelegationHeaders("agent:cortex", "user:alice")
		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", hdr, server.DelegationCreateReq{
			AgentID:            "agent:bot",
			Scopes:             []collab.DelegationScope{collab.DelegationScopeWikiPublish},
			WriteSpacePrefixes: []string{"/sales"},
			TTLSeconds:         60,
		})
		assertDelegationStatus(t, "configured publish ceiling", status, http.StatusCreated, raw)
		logs := decodeDelegationAuditLogs(t, auditBuf)
		if len(logs) != 1 || !slices.Equal(logs[0].Scopes, []string{string(collab.DelegationScopeWikiPublish)}) {
			t.Fatalf("publish audit = %+v", logs)
		}
	})
}

func TestServiceDelegation_RejectionMatrix(t *testing.T) {
	t.Parallel()
	f, auditBuf := newServiceDelegationFixture(t, func(opts *server.Options) {
		opts.TrustedServicePrincipals = []string{"agent:cortex"}
	})
	disabled, disabledAudit := newServiceDelegationFixture(t, nil)
	validReq := server.DelegationCreateReq{
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes: []string{"/sales"},
		TTLSeconds:        60,
	}
	for _, tc := range []struct {
		name    string
		fixture *delegationRESTFixture
		audit   *bytes.Buffer
		hdr     map[string]string
	}{
		{"default_empty_allowlist_disabled", disabled, disabledAudit, servicePrincipalDelegationHeaders("agent:cortex", "user:alice")},
		{"untrusted_agent", f, auditBuf, servicePrincipalDelegationHeaders("agent:other", "user:alice")},
		{"trusted_missing_on_behalf_of_user", f, auditBuf, headersFor(protocol.PrincipalAgent, "agent:cortex")},
		{"system_principal", f, auditBuf, headersFor(protocol.PrincipalSystem, "system:cortex")},
	} {
		tc.audit.Reset()
		status, raw := tc.fixture.serve(t, http.MethodPost, "/api/v1/auth/delegations", tc.hdr, validReq)
		assertDelegationStatus(t, tc.name, status, http.StatusForbidden, raw)
		if logs := decodeDelegationAuditLogs(t, tc.audit); len(logs) != 0 {
			t.Fatalf("%s emitted audit logs: %+v", tc.name, logs)
		}
	}
}

func TestServiceDelegation_DerivedParentTokenAuditAttenuationAndDepth(t *testing.T) {
	t.Parallel()
	f, auditBuf := newServiceDelegationFixture(t, func(opts *server.Options) {
		opts.TrustedServicePrincipals = []string{"agent:cortex"}
	})
	root := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite, collab.DelegationScopeEventsPoll, collab.DelegationScopeWikiPublish},
		ReadSpacePrefixes:  []string{"/sales", "/sales-other"},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         3600,
	})

	t.Run("pure_token_derivation_records_parent_and_audit_fields", func(t *testing.T) {
		auditBuf.Reset()
		now := f.now()
		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", pureDelegationHeaders(root.Token), server.DelegationCreateReq{
			AgentID:           "agent:bot",
			Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
			ReadSpacePrefixes: []string{"/sales"},
			TTLSeconds:        120,
		})
		assertDelegationStatus(t, "derived child", status, http.StatusCreated, raw)
		child := stage6Decode[collab.IssuedDelegation](t, raw)
		if child.Credential.ParentDelegationID != root.Credential.DelegationID || child.Credential.Depth != 1 ||
			!child.Credential.ExpiresAt.Equal(now.Add(2*time.Minute)) || child.Credential.OwnerUserID != "user:alice" {
			t.Fatalf("derived child credential = %+v", child.Credential)
		}
		logs := decodeDelegationAuditLogs(t, auditBuf)
		if len(logs) != 1 {
			t.Fatalf("derived audit records = %d, want 1: %+v", len(logs), logs)
		}
		assertDelegationAuditRecord(t, logs[0], delegationAuditLog{
			Event:              "derived",
			Minter:             "agent:bot",
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			ParentDelegationID: root.Credential.DelegationID,
			Scopes:             []string{string(collab.DelegationScopeDraftRead)},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{},
			TTL:                "2m0s",
			TTLSeconds:         120,
			DelegationID:       child.Credential.DelegationID,
		})
		status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", pureDelegationHeaders(child.Token), nil)
		assertDelegationStatus(t, "derived child usage", status, http.StatusOK, raw)
	})

	t.Run("mixed_agent_headers_and_explicit_parent_id_record_parent", func(t *testing.T) {
		auditBuf.Reset()
		hdr := headersFor(protocol.PrincipalAgent, "agent:bot")
		hdr[server.HeaderOnBehalfOf] = "user:alice"
		hdr[server.HeaderDelegationToken] = root.Token
		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", hdr, server.DelegationCreateReq{
			AgentID:            "agent:bot",
			ParentDelegationID: root.Credential.DelegationID,
			Scopes:             []collab.DelegationScope{collab.DelegationScopeEventsPoll},
			ReadSpacePrefixes:  []string{"/sales"},
			TTLSeconds:         90,
		})
		assertDelegationStatus(t, "mixed header derived child", status, http.StatusCreated, raw)
		child := stage6Decode[collab.IssuedDelegation](t, raw)
		if child.Credential.ParentDelegationID != root.Credential.DelegationID || child.Credential.Depth != 1 ||
			child.Credential.AgentID != "agent:bot" || child.Credential.OwnerUserID != "user:alice" {
			t.Fatalf("mixed header derived child = %+v", child.Credential)
		}
		logs := decodeDelegationAuditLogs(t, auditBuf)
		if len(logs) != 1 {
			t.Fatalf("mixed header derived audit records = %d, want 1: %+v", len(logs), logs)
		}
		assertDelegationAuditRecord(t, logs[0], delegationAuditLog{
			Event:              "derived",
			Minter:             "agent:bot",
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			ParentDelegationID: root.Credential.DelegationID,
			Scopes:             []string{string(collab.DelegationScopeEventsPoll)},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{},
			TTL:                "1m30s",
			TTLSeconds:         90,
			DelegationID:       child.Credential.DelegationID,
		})
	})

	t.Run("path_b_is_bounded_by_parent_not_service_ceiling", func(t *testing.T) {
		auditBuf.Reset()
		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", pureDelegationHeaders(root.Token), server.DelegationCreateReq{
			AgentID:            "agent:bot",
			Scopes:             []collab.DelegationScope{collab.DelegationScopeWikiPublish},
			WriteSpacePrefixes: []string{"/sales"},
			TTLSeconds:         60,
		})
		assertDelegationStatus(t, "derived publish child", status, http.StatusCreated, raw)
		child := stage6Decode[collab.IssuedDelegation](t, raw)
		if child.Credential.ParentDelegationID != root.Credential.DelegationID || child.Credential.Depth != 1 {
			t.Fatalf("derived publish child = %+v", child.Credential)
		}
		logs := decodeDelegationAuditLogs(t, auditBuf)
		if len(logs) != 1 || !slices.Equal(logs[0].Scopes, []string{string(collab.DelegationScopeWikiPublish)}) {
			t.Fatalf("derived publish audit = %+v", logs)
		}
	})

	t.Run("attenuation_violations_rejected_without_audit", func(t *testing.T) {
		auditBuf.Reset()
		expanded := root.Credential.ExpiresAt.Add(time.Second)
		for _, tc := range []struct {
			name string
			req  server.DelegationCreateReq
		}{
			{"widened_scope", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeObservationWrite}, WriteSpacePrefixes: []string{"/sales"}, TTLSeconds: 60}},
			{"widened_read_prefix", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, ReadSpacePrefixes: []string{"/salesforce"}, TTLSeconds: 60}},
			{"widened_write_prefix", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftWrite}, WriteSpacePrefixes: []string{"/sales-other"}, TTLSeconds: 60}},
			{"widened_ttl_seconds", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, ReadSpacePrefixes: []string{"/sales"}, TTLSeconds: 3601}},
			{"widened_expires_at", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, ReadSpacePrefixes: []string{"/sales"}, ExpiresAt: &expanded}},
			{"mismatched_parent_id", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, ReadSpacePrefixes: []string{"/sales"}, ParentDelegationID: "dlg-other", TTLSeconds: 60}},
			{"empty_scopes", server.DelegationCreateReq{AgentID: "agent:bot", ReadSpacePrefixes: []string{"/sales"}, TTLSeconds: 60}},
			{"missing_read_prefix", server.DelegationCreateReq{AgentID: "agent:bot", Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead}, TTLSeconds: 60}},
		} {
			status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", pureDelegationHeaders(root.Token), tc.req)
			assertDelegationStatus(t, "attenuation "+tc.name, status, http.StatusBadRequest, raw)
		}
		if logs := decodeDelegationAuditLogs(t, auditBuf); len(logs) != 0 {
			t.Fatalf("attenuation failures emitted audit logs: %+v", logs)
		}
	})

	t.Run("depth_is_capped_at_eight", func(t *testing.T) {
		auditBuf.Reset()
		parentToken := root.Token
		parentID := root.Credential.DelegationID
		var lastToken, lastID string
		for depth := 1; depth <= 8; depth++ {
			status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", pureDelegationHeaders(parentToken), server.DelegationCreateReq{
				AgentID:           "agent:bot",
				Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
				ReadSpacePrefixes: []string{"/sales"},
				TTLSeconds:        600,
			})
			assertDelegationStatus(t, "derived depth", status, http.StatusCreated, raw)
			child := stage6Decode[collab.IssuedDelegation](t, raw)
			if child.Credential.Depth != depth || child.Credential.ParentDelegationID != parentID {
				t.Fatalf("depth %d credential = %+v", depth, child.Credential)
			}
			parentToken = child.Token
			parentID = child.Credential.DelegationID
			lastToken, lastID = child.Token, child.Credential.DelegationID
		}
		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", pureDelegationHeaders(lastToken), server.DelegationCreateReq{
			AgentID:           "agent:bot",
			Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
			ReadSpacePrefixes: []string{"/sales"},
			TTLSeconds:        600,
		})
		assertDelegationStatus(t, "depth nine rejection", status, http.StatusBadRequest, raw)
		logs := decodeDelegationAuditLogs(t, auditBuf)
		if len(logs) != 8 || logs[7].DelegationID != lastID || logs[7].ParentDelegationID == lastID {
			t.Fatalf("depth audit logs = %+v, want 8 derived records", logs)
		}
	})

	t.Run("expired_parent_token_rejected_unauthorized", func(t *testing.T) {
		auditBuf.Reset()
		f.advanceClock(2 * time.Hour)
		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", pureDelegationHeaders(root.Token), server.DelegationCreateReq{
			AgentID:           "agent:bot",
			Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
			ReadSpacePrefixes: []string{"/sales"},
			TTLSeconds:        60,
		})
		assertDelegationStatus(t, "expired parent token", status, http.StatusUnauthorized, raw)
		if logs := decodeDelegationAuditLogs(t, auditBuf); len(logs) != 0 {
			t.Fatalf("expired parent token emitted audit logs: %+v", logs)
		}
	})
}

func TestServiceDelegation_RevokeMatrix(t *testing.T) {
	t.Parallel()
	f, auditBuf := newServiceDelegationFixture(t, func(opts *server.Options) {
		opts.TrustedServicePrincipals = []string{"agent:cortex"}
	})
	issueRoot := func(t *testing.T) collab.IssuedDelegation {
		t.Helper()
		return f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:            "agent:bot",
			Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/sales"},
			TTLSeconds:         3600,
		})
	}
	deriveChild := func(t *testing.T, parent collab.IssuedDelegation) collab.IssuedDelegation {
		t.Helper()
		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", pureDelegationHeaders(parent.Token), server.DelegationCreateReq{
			AgentID:           "agent:bot",
			Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
			ReadSpacePrefixes: []string{"/sales"},
			TTLSeconds:        60,
		})
		assertDelegationStatus(t, "derive child for revoke", status, http.StatusCreated, raw)
		return stage6Decode[collab.IssuedDelegation](t, raw)
	}

	t.Run("trusted_service_principal_post_revoke", func(t *testing.T) {
		auditBuf.Reset()
		root := issueRoot(t)
		hdr := servicePrincipalDelegationHeaders("agent:cortex", "user:alice")
		status, raw := f.serve(t, http.MethodPost,
			"/api/v1/auth/delegations/"+root.Credential.DelegationID+"/revoke", hdr, nil)
		assertDelegationStatus(t, "service principal revoke", status, http.StatusOK, raw)
		revoked := stage6Decode[collab.DelegationCredential](t, raw)
		if revoked.RevokedAt == nil {
			t.Fatalf("revoked credential = %+v", revoked)
		}
		status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", pureDelegationHeaders(root.Token), nil)
		assertDelegationStatus(t, "revoked service root use", status, http.StatusUnauthorized, raw)
		if logs := decodeDelegationAuditLogs(t, auditBuf); len(logs) != 0 {
			t.Fatalf("root mint/revoke emitted unexpected audit logs: %+v", logs)
		}
	})

	t.Run("untrusted_missing_owner_and_system_revoke_rejected", func(t *testing.T) {
		root := issueRoot(t)
		for _, tc := range []struct {
			name string
			hdr  map[string]string
		}{
			{"untrusted_agent", servicePrincipalDelegationHeaders("agent:other", "user:alice")},
			{"missing_on_behalf_of_user", headersFor(protocol.PrincipalAgent, "agent:cortex")},
			{"system_principal", headersFor(protocol.PrincipalSystem, "system:cortex")},
		} {
			status, raw := f.serve(t, http.MethodPost,
				"/api/v1/auth/delegations/"+root.Credential.DelegationID+"/revoke", tc.hdr, nil)
			assertDelegationStatus(t, "revoke "+tc.name, status, http.StatusForbidden, raw)
		}
		status, raw := f.serve(t, http.MethodGet, "/api/v1/catalog", pureDelegationHeaders(root.Token), nil)
		assertDelegationStatus(t, "root survives rejected revokes", status, http.StatusOK, raw)
	})

	t.Run("parent_token_revokes_only_self_or_descendants", func(t *testing.T) {
		auditBuf.Reset()
		root := issueRoot(t)
		child := deriveChild(t, root)
		sibling := issueRoot(t)
		child2 := deriveChild(t, root)

		for _, tc := range []struct {
			name   string
			token  string
			target string
		}{
			{"child_cannot_revoke_ancestor", child.Token, root.Credential.DelegationID},
			{"child_cannot_revoke_sibling", child.Token, sibling.Credential.DelegationID},
			{"root_cannot_revoke_sibling", root.Token, sibling.Credential.DelegationID},
		} {
			status, raw := f.serve(t, http.MethodPost,
				"/api/v1/auth/delegations/"+tc.target+"/revoke", pureDelegationHeaders(tc.token), nil)
			assertDelegationStatus(t, tc.name, status, http.StatusForbidden, raw)
		}

		status, raw := f.serve(t, http.MethodPost,
			"/api/v1/auth/delegations/"+child.Credential.DelegationID+"/revoke",
			pureDelegationHeaders(child.Token), nil)
		assertDelegationStatus(t, "child self revoke", status, http.StatusOK, raw)
		status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", pureDelegationHeaders(child.Token), nil)
		assertDelegationStatus(t, "child use after self revoke", status, http.StatusUnauthorized, raw)

		status, raw = f.serve(t, http.MethodPost,
			"/api/v1/auth/delegations/"+child2.Credential.DelegationID+"/revoke",
			pureDelegationHeaders(root.Token), nil)
		assertDelegationStatus(t, "root revokes descendant", status, http.StatusOK, raw)
		status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", pureDelegationHeaders(child2.Token), nil)
		assertDelegationStatus(t, "descendant use after cascade revoke", status, http.StatusUnauthorized, raw)

		logs := decodeDelegationAuditLogs(t, auditBuf)
		if len(logs) != 2 {
			t.Fatalf("derived child audits = %d, want 2: %+v", len(logs), logs)
		}
		for _, record := range logs {
			if record.Event != "derived" || record.ParentDelegationID != root.Credential.DelegationID {
				t.Fatalf("revoke test audit record = %+v", record)
			}
		}
	})
}

func TestServiceDelegation_DescendantVaultFenceBoundsHumanPermission(t *testing.T) {
	t.Parallel()
	request := server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         60,
	}
	serviceHdr := servicePrincipalDelegationHeaders("agent:cortex", "user:alice")

	t.Run("fenced_descendant_rejects_broad_prefix", func(t *testing.T) {
		f, auditBuf := newServiceDelegationFixture(t, func(opts *server.Options) {
			opts.TrustedServicePrincipals = []string{"agent:cortex"}
		})
		createTestSpaces(t, f.testAPI, f.adminHdr, "/sales/private")
		setTestVaultFence(t, f.testAPI, f.adminHdr, "/sales/private", true)
		grantTestPermission(t, f.testAPI, f.adminHdr, "/sales", "user:alice", int(domain.PermRead|domain.PermWrite))
		setAgentCeiling(t, f.testAPI, "agent:bot", domain.PermRead|domain.PermWrite, []string{"/sales"})

		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", serviceHdr, request)
		assertDelegationStatus(t, "fenced descendant", status, http.StatusForbidden, raw)
		if logs := decodeDelegationAuditLogs(t, auditBuf); len(logs) != 0 {
			t.Fatalf("rejected fenced descendant mint emitted audit logs: %+v", logs)
		}
	})

	t.Run("unfenced_descendant_allows_broad_prefix", func(t *testing.T) {
		f, auditBuf := newServiceDelegationFixture(t, func(opts *server.Options) {
			opts.TrustedServicePrincipals = []string{"agent:cortex"}
		})
		createTestSpaces(t, f.testAPI, f.adminHdr, "/sales/private")
		grantTestPermission(t, f.testAPI, f.adminHdr, "/sales", "user:alice", int(domain.PermRead|domain.PermWrite))
		setAgentCeiling(t, f.testAPI, "agent:bot", domain.PermRead|domain.PermWrite, []string{"/sales"})

		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", serviceHdr, request)
		assertDelegationStatus(t, "unfenced descendant", status, http.StatusCreated, raw)
		if logs := decodeDelegationAuditLogs(t, auditBuf); len(logs) != 1 {
			t.Fatalf("unfenced descendant audit records = %d, want 1: %+v", len(logs), logs)
		}
	})
}
