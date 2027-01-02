package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type issue5HeaderRoundTripper struct {
	base    http.RoundTripper
	headers http.Header
}

func (rt *issue5HeaderRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for key, values := range rt.headers {
		for _, value := range values {
			clone.Header.Add(key, value)
		}
	}
	base := rt.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func issue5MCP(t *testing.T, f *delegationRESTFixture, headers http.Header) *mcp.ClientSession {
	t.Helper()
	ts := httptest.NewServer(f.srv.Handler())
	t.Cleanup(ts.Close)
	client := mcp.NewClient(&mcp.Implementation{Name: "issue5-regression", Version: "1.0"}, nil)
	sess, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:             ts.URL + "/mcp",
		HTTPClient:           &http.Client{Transport: &issue5HeaderRoundTripper{base: ts.Client().Transport, headers: headers}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("mcp connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func issue5RawState(t *testing.T, f *delegationRESTFixture, spacePath string) *domain.SpaceState {
	t.Helper()
	return mustQuerySpace(t, f.testAPI, f.adminHdr, map[string]any{"space_path": spacePath, "kind": "RAW_STATE"}).State
}

func issue5Serve(
	t *testing.T,
	f *delegationRESTFixture,
	method, path string,
	headers map[string]string,
	body any,
) (int, []byte) {
	t.Helper()
	var reader *bytes.Reader
	switch value := body.(type) {
	case nil:
		reader = bytes.NewReader(nil)
	case string:
		reader = bytes.NewReader([]byte(value))
	case []byte:
		reader = bytes.NewReader(value)
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestIssue5DelegationEventsPoll(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	createTestSpaces(t, f.testAPI, f.adminHdr, "/sales/vault")
	setTestVaultFence(t, f.testAPI, f.adminHdr, "/sales/vault", true)
	waitEventsOutboxDrained(t, f.testAPI)
	base := baselineEventPoll(t, f.testAPI, f.adminHdr)

	appendTestEvents(t, f.testAPI,
		eventsTestEvent(domain.EventRevisionCommitted, "/sales", "sales-event"),
		eventsTestEvent(domain.EventRevisionCommitted, "/sales/vault", "vault-event"),
		eventsTestEvent(domain.EventRevisionCommitted, "/salesforce", "sibling-event"),
		eventsTestEvent(domain.EventRevisionCommitted, "/sales-other", "other-event"),
	)

	eventsDelegation := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeEventsPoll},
		ReadSpacePrefixes: []string{"/sales"},
		TTLSeconds:        3600,
	})
	eventsHeaders := pureDelegationHeaders(eventsDelegation.Token)

	t.Run("allowed_prefix_returns_only_in_scope_and_unfenced_events", func(t *testing.T) {
		status, raw := issue5Serve(t, f, http.MethodGet,
			"/api/v1/events/poll?after_cursor="+uintToString(base.NextCursor)+"&space_prefix=/sales&limit=100",
			eventsHeaders, nil)
		assertDelegationStatus(t, "delegated poll /sales", status, http.StatusOK, raw)
		resp := decodePollResponse(t, status, raw)
		if got := strings.Join(pollRecordSummaries(resp), ","); got != "sales-event" {
			t.Fatalf("delegated poll summaries = %q, want sales-event", got)
		}
		for _, rec := range resp.Records {
			if rec.Event.SpacePath != "/sales" {
				t.Fatalf("delegated poll leaked event: %+v", rec)
			}
		}
	})

	t.Run("no_prefix_is_narrowed_to_delegation_scope", func(t *testing.T) {
		status, raw := issue5Serve(t, f, http.MethodGet,
			"/api/v1/events/poll?after_cursor="+uintToString(base.NextCursor)+"&limit=100",
			eventsHeaders, nil)
		assertDelegationStatus(t, "delegated poll without prefix", status, http.StatusOK, raw)
		resp := decodePollResponse(t, status, raw)
		if got := strings.Join(pollRecordSummaries(resp), ","); got != "sales-event" {
			t.Fatalf("delegated poll without prefix summaries = %q, want sales-event", got)
		}
	})

	t.Run("multiple_allowed_prefixes_return_only_in_scope_events", func(t *testing.T) {
		multi := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:           "agent:bot",
			Scopes:            []collab.DelegationScope{collab.DelegationScopeEventsPoll},
			ReadSpacePrefixes: []string{"/sales", "/sales-other"},
			TTLSeconds:        3600,
		})
		status, raw := issue5Serve(t, f, http.MethodGet,
			"/api/v1/events/poll?after_cursor="+uintToString(base.NextCursor)+"&space_prefixes=/sales,/sales-other&limit=100",
			pureDelegationHeaders(multi.Token), nil)
		assertDelegationStatus(t, "delegated poll multiple allowed prefixes", status, http.StatusOK, raw)
		resp := decodePollResponse(t, status, raw)
		if got := strings.Join(pollRecordSummaries(resp), ","); got != "sales-event,other-event" {
			t.Fatalf("delegated poll multiple allowed prefixes summaries = %q, want sales-event,other-event", got)
		}
	})

	for _, tc := range []struct {
		name  string
		query string
	}{
		{"sibling prefix", "space_prefix=/salesforce"},
		{"multi prefix with outside prefix", "space_prefixes=/sales,/sales-other"},
		{"vault fenced prefix", "space_prefix=/sales/vault"},
		{"sibling prefix via legacy space", "space=/salesforce"},
	} {
		t.Run("forbidden_"+tc.name, func(t *testing.T) {
			status, raw := issue5Serve(t, f, http.MethodGet,
				"/api/v1/events/poll?after_cursor="+uintToString(base.NextCursor)+"&"+tc.query,
				eventsHeaders, nil)
			assertDelegationStatus(t, "delegated poll "+tc.name, status, http.StatusForbidden, raw)
			assertErrorCode(t, "delegated poll "+tc.name, raw, server.ErrCodeForbidden)
		})
	}

	t.Run("missing_events_poll_scope_forbidden", func(t *testing.T) {
		draftOnly := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:           "agent:bot",
			Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
			ReadSpacePrefixes: []string{"/sales"},
			TTLSeconds:        3600,
		})
		status, raw := issue5Serve(t, f, http.MethodGet,
			"/api/v1/events/poll?space_prefix=/sales", pureDelegationHeaders(draftOnly.Token), nil)
		assertDelegationStatus(t, "delegated poll missing events:poll", status, http.StatusForbidden, raw)
		assertErrorCode(t, "delegated poll missing events:poll", raw, server.ErrCodeForbidden)
	})
}

func TestIssue5DelegationObservationAppendAndDirectRead(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	createTestSpaces(t, f.testAPI, f.adminHdr, "/sales/vault")
	setTestVaultFence(t, f.testAPI, f.adminHdr, "/sales/vault", true)
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/spaces/mode", f.adminHdr, map[string]any{
		"space_path":    "/sales",
		"explicit_mode": domain.AgentModeAutopilot,
	}, http.StatusOK)

	obsWrite := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeObservationWrite},
		ReadSpacePrefixes:  []string{"/sales-other"},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         3600,
	})
	obsHeaders := pureDelegationHeaders(obsWrite.Token)

	obsID := "obs:dlg-issue5-1"
	appendBody := map[string]any{
		"space_path": "/sales",
		"observations": []domain.Observation{{
			ID:         obsID,
			SourceID:   "source:issue5",
			SourceKind: domain.SourceDirectRecord,
			Excerpt:    "delegated observation",
		}},
		"idempotency_key": "issue5-append-1",
	}

	t.Run("append_within_write_prefix_commits", func(t *testing.T) {
		status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", obsHeaders, appendBody)
		assertDelegationStatus(t, "delegated observation append", status, http.StatusOK, raw)
		resp := stage6Decode[space.ApplyMutationResp](t, raw)
		if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
			t.Fatalf("delegated observation append = %+v, want accepted committed", resp)
		}
		if resp.Result.Revision == nil {
			t.Fatalf("delegated observation append missing revision: %+v", resp)
		}
	})

	t.Run("append_replay_is_idempotent", func(t *testing.T) {
		status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", obsHeaders, appendBody)
		assertDelegationStatus(t, "delegated observation replay", status, http.StatusOK, raw)
	})

	t.Run("direct_read_with_observation_write", func(t *testing.T) {
		status, raw := issue5Serve(t, f, http.MethodGet,
			"/api/v1/observations/"+obsID+"?space_path=/sales", obsHeaders, nil)
		assertDelegationStatus(t, "delegated observation direct read", status, http.StatusOK, raw)
		obs := stage6Decode[domain.Observation](t, raw)
		if obs.ID != obsID || obs.SpacePath != "/sales" || obs.Excerpt != "delegated observation" {
			t.Fatalf("direct read observation = %+v", obs)
		}
	})

	t.Run("direct_read_with_draft_read", func(t *testing.T) {
		draftRead := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:           "agent:bot",
			Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
			ReadSpacePrefixes: []string{"/sales"},
			TTLSeconds:        3600,
		})
		status, raw := issue5Serve(t, f, http.MethodGet,
			"/api/v1/observations/"+obsID+"?space_path=/sales", pureDelegationHeaders(draftRead.Token), nil)
		assertDelegationStatus(t, "draft:read observation direct read", status, http.StatusOK, raw)
		obs := stage6Decode[domain.Observation](t, raw)
		if obs.ID != obsID {
			t.Fatalf("draft:read direct read observation = %+v", obs)
		}
	})

	t.Run("direct_read_vault_fenced_space_forbidden", func(t *testing.T) {
		status, raw := issue5Serve(t, f, http.MethodGet,
			"/api/v1/observations/"+obsID+"?space_path=/sales/vault", obsHeaders, nil)
		assertDelegationStatus(t, "vault fenced observation direct read", status, http.StatusForbidden, raw)
	})

	t.Run("direct_read_outside_write_prefix_forbidden", func(t *testing.T) {
		status, raw := issue5Serve(t, f, http.MethodGet,
			"/api/v1/observations/"+obsID+"?space_path=/sales-other", obsHeaders, nil)
		assertDelegationStatus(t, "observation direct read outside write prefix", status, http.StatusForbidden, raw)
		assertErrorCode(t, "observation direct read outside write prefix", raw, server.ErrCodeForbidden)
	})

	t.Run("append_to_read_only_prefix_forbidden", func(t *testing.T) {
		body := map[string]any{
			"space_path": "/sales-other",
			"observations": []domain.Observation{{
				ID:         "obs:dlg-issue5-ro",
				SourceID:   "source:issue5",
				SourceKind: domain.SourceDirectRecord,
				Excerpt:    "read-only prefix",
			}},
			"idempotency_key": "issue5-append-ro",
		}
		status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", obsHeaders, body)
		assertDelegationStatus(t, "append to read-only prefix", status, http.StatusForbidden, raw)
		assertErrorCode(t, "append to read-only prefix", raw, server.ErrCodeForbidden)
	})

	t.Run("missing_scope_forbidden", func(t *testing.T) {
		eventsOnly := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:           "agent:bot",
			Scopes:            []collab.DelegationScope{collab.DelegationScopeEventsPoll},
			ReadSpacePrefixes: []string{"/sales"},
			TTLSeconds:        3600,
		})
		headers := pureDelegationHeaders(eventsOnly.Token)
		status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers, appendBody)
		assertDelegationStatus(t, "append missing observation:write", status, http.StatusForbidden, raw)
		assertErrorCode(t, "append missing observation:write", raw, server.ErrCodeForbidden)

		status, raw = issue5Serve(t, f, http.MethodGet,
			"/api/v1/observations/"+obsID+"?space_path=/sales", headers, nil)
		assertDelegationStatus(t, "read missing observation:write/draft:read", status, http.StatusForbidden, raw)
		assertErrorCode(t, "read missing observation:write/draft:read", raw, server.ErrCodeForbidden)
	})

	t.Run("generic_mutations_endpoint_stays_closed", func(t *testing.T) {
		mutationBody := map[string]any{
			"space_path": "/sales",
			"summary":    "must stay blocked",
			"mutation": map[string]any{
				"observations": []domain.Observation{{
					ID:         "obs:dlg-issue5-generic",
					SourceID:   "source:issue5",
					SourceKind: domain.SourceDirectRecord,
					Excerpt:    "generic mutation",
				}},
			},
		}
		status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/mutations", obsHeaders, mutationBody)
		assertDelegationStatus(t, "generic mutation with observation:write", status, http.StatusForbidden, raw)
		assertErrorCode(t, "generic mutation with observation:write", raw, server.ErrCodeForbidden)

		mixed := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID: "agent:bot",
			Scopes: []collab.DelegationScope{
				collab.DelegationScopeDraftRead,
				collab.DelegationScopeDraftWrite,
				collab.DelegationScopeEventsPoll,
				collab.DelegationScopeObservationWrite,
			},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/sales"},
			TTLSeconds:         3600,
		})
		status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/mutations",
			pureDelegationHeaders(mixed.Token), mutationBody)
		assertDelegationStatus(t, "generic mutation with mixed scopes", status, http.StatusForbidden, raw)
	})

	t.Run("strict_request_validation", func(t *testing.T) {
		unknownField := map[string]any{
			"space_path": "/sales",
			"observations": []domain.Observation{{
				ID:         "obs:dlg-issue5-unknown",
				SourceID:   "source:issue5",
				SourceKind: domain.SourceDirectRecord,
				Excerpt:    "unknown field",
			}},
			"idempotency_key": "issue5-unknown",
			"unexpected":      true,
		}
		status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", obsHeaders, unknownField)
		assertDelegationStatus(t, "unknown field rejected", status, http.StatusBadRequest, raw)
		assertErrorCode(t, "unknown field rejected", raw, "INVALID_INPUT")

		missingKey := map[string]any{
			"space_path": "/sales",
			"observations": []domain.Observation{{
				ID:         "obs:dlg-issue5-missing-key",
				SourceID:   "source:issue5",
				SourceKind: domain.SourceDirectRecord,
				Excerpt:    "missing key",
			}},
		}
		status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", obsHeaders, missingKey)
		assertDelegationStatus(t, "missing idempotency_key rejected", status, http.StatusBadRequest, raw)
		assertErrorCode(t, "missing idempotency_key rejected", raw, "INVALID_INPUT")

		emptyObs := map[string]any{
			"space_path":      "/sales",
			"observations":    []domain.Observation{},
			"idempotency_key": "issue5-empty",
		}
		status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", obsHeaders, emptyObs)
		assertDelegationStatus(t, "empty observations rejected", status, http.StatusBadRequest, raw)
		assertErrorCode(t, "empty observations rejected", raw, "INVALID_INPUT")

		status, raw = issue5Serve(t, f, http.MethodGet, "/api/v1/observations/"+obsID, obsHeaders, nil)
		assertDelegationStatus(t, "direct read missing space_path", status, http.StatusBadRequest, raw)
		assertErrorCode(t, "direct read missing space_path", raw, "INVALID_INPUT")
	})

	t.Run("direct_read_missing_observation_returns_404", func(t *testing.T) {
		status, raw := issue5Serve(t, f, http.MethodGet,
			"/api/v1/observations/obs:missing?space_path=/sales", obsHeaders, nil)
		assertDelegationStatus(t, "direct read missing observation", status, http.StatusNotFound, raw)
		assertErrorCode(t, "direct read missing observation", raw, "OBSERVATION_NOT_FOUND")
	})
}

func issue5Observation(spacePath, id, excerpt string) domain.Observation {
	return domain.Observation{
		ID:         id,
		SpacePath:  spacePath,
		SourceID:   "source:issue5",
		SourceKind: domain.SourceDirectRecord,
		Excerpt:    excerpt,
	}
}

func issue5AuthoredObservation(
	spacePath, id, excerpt string,
	author protocol.CallerPrincipal,
) domain.Observation {
	obs := issue5Observation(spacePath, id, excerpt)
	obs.Author = author
	return obs
}

func issue5AppendBody(spacePath, key string, observations ...domain.Observation) map[string]any {
	return map[string]any{
		"space_path":      spacePath,
		"observations":    observations,
		"idempotency_key": key,
	}
}

func issue5MutationBody(spacePath, summary string, observations ...domain.Observation) map[string]any {
	return map[string]any{
		"space_path": spacePath,
		"summary":    summary,
		"mutation":   map[string]any{"observations": observations},
	}
}

func issue5SetMode(t *testing.T, f *delegationRESTFixture, spacePath string, mode domain.AgentMode) {
	t.Helper()
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/spaces/mode", f.adminHdr, map[string]any{
		"space_path":    spacePath,
		"explicit_mode": mode,
	}, http.StatusOK)
}

func issue5IssueLegacyDraftToken(
	t *testing.T,
	f *delegationRESTFixture,
	draftID string,
	scopes ...string,
) collab.IssuedDelegation {
	t.Helper()
	scopeJSON, err := json.Marshal(scopes)
	if err != nil {
		t.Fatalf("marshal legacy scopes: %v", err)
	}
	body := []byte(`{"agent_id":"agent:bot","scopes":` + string(scopeJSON) +
		`,"draft_id":"` + draftID + `","ttl_seconds":3600}`)
	status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, body)
	assertDelegationStatus(t, "legacy draft-pin issuance", status, http.StatusCreated, raw)
	issued := stage6Decode[collab.IssuedDelegation](t, raw)
	if len(issued.Credential.ReadSpacePrefixes) != 0 || len(issued.Credential.WriteSpacePrefixes) != 0 {
		t.Fatalf("legacy token prefixes = read %v write %v, want empty",
			issued.Credential.ReadSpacePrefixes, issued.Credential.WriteSpacePrefixes)
	}
	return issued
}

func TestIssue5QC001GenericMutationDelegationBoundary(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	issue5SetMode(t, f, "/sales", domain.AgentModeAutopilot)

	delegation := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeObservationWrite},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         3600,
	})
	adminAuthor := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
	mutationBody := issue5MutationBody("/sales", "generic mutation must be closed to delegations",
		issue5AuthoredObservation("/sales", "obs:qc001-generic", "must not commit", adminAuthor))
	before := issue5RawState(t, f, "/sales")

	sess := issue5MCP(t, f, http.Header{server.HeaderDelegationToken: {delegation.Token}})
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "space_mutate",
		Arguments: map[string]any{"body": mutationBody},
	})
	if err != nil {
		t.Fatalf("MCP space_mutate call: %v", err)
	}
	if !res.IsError {
		t.Fatalf("token-only MCP space_mutate succeeded for delegation: %+v", res)
	}
	text := ""
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			text = tc.Text
		}
	}
	if !strings.Contains(text, server.ErrCodeForbidden) {
		t.Fatalf("MCP space_mutate body = %q, want FORBIDDEN", text)
	}
	afterMCP := issue5RawState(t, f, "/sales")
	if len(afterMCP.Revisions) != len(before.Revisions) {
		t.Fatalf("MCP space_mutate created revisions: before=%d after=%d",
			len(before.Revisions), len(afterMCP.Revisions))
	}
	if _, exists := afterMCP.Ledger.Observations["obs:qc001-generic"]; exists {
		t.Fatalf("MCP space_mutate persisted an observation for a delegation")
	}

	agentHeaders := map[string]string{
		server.HeaderPrincipalKind:   string(protocol.PrincipalAgent),
		server.HeaderIdentityID:      "agent:bot",
		server.HeaderDelegationToken: delegation.Token,
	}
	status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/mutations", agentHeaders, mutationBody)
	assertDelegationStatus(t, "agent-authenticated REST generic mutation with delegation", status, http.StatusForbidden, raw)
	assertErrorCode(t, "agent-authenticated REST generic mutation with delegation", raw, server.ErrCodeForbidden)
	afterREST := issue5RawState(t, f, "/sales")
	if len(afterREST.Revisions) != len(before.Revisions) {
		t.Fatalf("REST generic mutation created revisions for a delegation: before=%d after=%d",
			len(before.Revisions), len(afterREST.Revisions))
	}

	status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/mutations", f.adminHdr, mutationBody)
	assertDelegationStatus(t, "ordinary authorized generic mutation", status, http.StatusOK, raw)
	resp := stage6Decode[space.ApplyMutationResp](t, raw)
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted || resp.Result.Revision == nil {
		t.Fatalf("ordinary generic mutation = %+v, want committed revision", resp)
	}
	afterOrdinary := issue5RawState(t, f, "/sales")
	if len(afterOrdinary.Revisions) != len(before.Revisions)+1 {
		t.Fatalf("ordinary generic mutation revisions = %d, want %d",
			len(afterOrdinary.Revisions), len(before.Revisions)+1)
	}
	if _, exists := afterOrdinary.Ledger.Observations["obs:qc001-generic"]; !exists {
		t.Fatalf("ordinary generic mutation did not persist observation")
	}
}

func TestIssue5QC002LegacyDraftPollBypass(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	waitEventsOutboxDrained(t, f.testAPI)
	base := baselineEventPoll(t, f.testAPI, f.adminHdr)
	appendTestEvents(t, f.testAPI,
		eventsTestEvent(domain.EventRevisionCommitted, "/sales-other", "other-event"))
	waitEventsOutboxDrained(t, f.testAPI)
	draft := f.createDraft(t, f.salesEntity)

	legacyDraftRead := issue5IssueLegacyDraftToken(t, f, draft.DraftID, string(collab.DelegationScopeDraftRead))
	legacyHeaders := delegationAgentHeaders("agent:bot", legacyDraftRead.Token)
	for _, query := range []string{
		"space_prefix=/sales-other",
		"",
	} {
		path := "/api/v1/events/poll?after_cursor=" + uintToString(base.NextCursor) + "&limit=100"
		if query != "" {
			path += "&" + query
		}
		status, raw := issue5Serve(t, f, http.MethodGet, path, legacyHeaders, nil)
		assertDelegationStatus(t, "legacy draft:read poll "+query, status, http.StatusForbidden, raw)
		assertErrorCode(t, "legacy draft:read poll "+query, raw, server.ErrCodeForbidden)
		if strings.Contains(string(raw), "other-event") {
			t.Fatalf("legacy draft poll leaked records: %s", raw)
		}
	}

	legacyEvents := issue5IssueLegacyDraftToken(t, f, draft.DraftID,
		string(collab.DelegationScopeDraftRead), string(collab.DelegationScopeEventsPoll))
	status, raw := issue5Serve(t, f, http.MethodGet,
		"/api/v1/events/poll?after_cursor="+uintToString(base.NextCursor)+"&limit=100",
		delegationAgentHeaders("agent:bot", legacyEvents.Token), nil)
	assertDelegationStatus(t, "legacy draft:read+events:poll without prefixes", status, http.StatusForbidden, raw)
	assertErrorCode(t, "legacy draft:read+events:poll without prefixes", raw, server.ErrCodeForbidden)
}

func TestIssue5QC003VerifiedDelegationOwner(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	createTestSpaces(t, f.testAPI, f.adminHdr, "/sales/vault")
	issue5SetMode(t, f, "/sales", domain.AgentModeAutopilot)
	issue5SetMode(t, f, "/sales/vault", domain.AgentModeAutopilot)

	status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/mutations", f.adminHdr,
		issue5MutationBody("/sales/vault", "seed vault observation",
			issue5AuthoredObservation("/sales/vault", "obs:qc003-vault", "vault secret",
				protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"})))
	assertDelegationStatus(t, "seed vault observation", status, http.StatusOK, raw)
	setTestVaultFence(t, f.testAPI, f.adminHdr, "/sales/vault", true)
	grantTestPermission(t, f.testAPI, f.adminHdr, "/sales/vault", "agent:bot", int(domain.PermRead|domain.PermWrite))
	waitEventsOutboxDrained(t, f.testAPI)
	base := baselineEventPoll(t, f.testAPI, f.adminHdr)
	appendTestEvents(t, f.testAPI,
		eventsTestEvent(domain.EventRevisionCommitted, "/sales", "sales-event"),
		eventsTestEvent(domain.EventRevisionCommitted, "/sales/vault", "vault-event"))
	waitEventsOutboxDrained(t, f.testAPI)

	delegation := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID: "agent:bot",
		Scopes: []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeEventsPoll,
			collab.DelegationScopeObservationWrite,
		},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         3600,
	})
	headers := map[string]string{
		server.HeaderPrincipalKind:   string(protocol.PrincipalAgent),
		server.HeaderIdentityID:      "agent:bot",
		server.HeaderDelegationToken: delegation.Token,
	}

	status, raw = issue5Serve(t, f, http.MethodGet,
		"/api/v1/events/poll?after_cursor="+uintToString(base.NextCursor)+"&space_prefix=/sales/vault&limit=100",
		headers, nil)
	assertDelegationStatus(t, "targeted vault poll with agent-only grant", status, http.StatusForbidden, raw)
	assertErrorCode(t, "targeted vault poll with agent-only grant", raw, server.ErrCodeForbidden)

	status, raw = issue5Serve(t, f, http.MethodGet,
		"/api/v1/observations/obs:qc003-vault?space_path=/sales/vault", headers, nil)
	assertDelegationStatus(t, "vault direct read with agent-only grant", status, http.StatusForbidden, raw)

	status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
		issue5AppendBody("/sales/vault", "qc003-vault-append",
			issue5Observation("/sales/vault", "obs:qc003-vault-new", "vault write")))
	assertDelegationStatus(t, "vault append with agent-only grant", status, http.StatusForbidden, raw)

	status, raw = issue5Serve(t, f, http.MethodGet,
		"/api/v1/events/poll?after_cursor="+uintToString(base.NextCursor)+"&limit=100", headers, nil)
	assertDelegationStatus(t, "default poll omits fenced vault", status, http.StatusOK, raw)
	poll := decodePollResponse(t, status, raw)
	if got := strings.Join(pollRecordSummaries(poll), ","); got != "sales-event" {
		t.Fatalf("default poll summaries = %q, want sales-event only", got)
	}

	status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
		issue5AppendBody("/sales", "qc003-sales-append",
			issue5Observation("/sales", "obs:qc003-sales", "alice-authorized write")))
	assertDelegationStatus(t, "authorized /sales append", status, http.StatusOK, raw)
	appendResp := stage6Decode[space.ApplyMutationResp](t, raw)
	if appendResp.Result.Revision == nil {
		t.Fatalf("authorized /sales append missing revision: %+v", appendResp)
	}
	if got := appendResp.Result.Revision.Author.OnBehalfOfUser; got != "user:alice" {
		t.Fatalf("authorized /sales revision OnBehalfOfUser = %q, want user:alice", got)
	}
}

func TestIssue5QC004ObservationAppendIdempotency(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	issue5SetMode(t, f, "/sales", domain.AgentModeAutopilot)
	delegation := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeObservationWrite},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         3600,
	})
	headers := pureDelegationHeaders(delegation.Token)

	waitEventsOutboxDrained(t, f.testAPI)
	base := baselineEventPoll(t, f.testAPI, f.adminHdr)
	beforeRevisions := len(issue5RawState(t, f, "/sales").Revisions)
	autoBody := issue5AppendBody("/sales", "qc004-auto",
		issue5Observation("/sales", "obs:qc004-auto", "idempotent autopilot append"))
	status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers, autoBody)
	assertDelegationStatus(t, "AUTOPILOT append first", status, http.StatusOK, raw)
	first := stage6Decode[space.ApplyMutationResp](t, raw)
	if first.Result.Revision == nil {
		t.Fatalf("AUTOPILOT first append missing revision: %+v", first)
	}
	waitEventsOutboxDrained(t, f.testAPI)
	stateAfterFirst := issue5RawState(t, f, "/sales")
	if len(stateAfterFirst.Revisions) != beforeRevisions+1 {
		t.Fatalf("AUTOPILOT revisions after first append = %d, want %d",
			len(stateAfterFirst.Revisions), beforeRevisions+1)
	}
	status, raw = issue5Serve(t, f, http.MethodGet,
		"/api/v1/events/poll?after_cursor="+uintToString(base.NextCursor)+"&space_prefix=/sales&limit=100",
		f.adminHdr, nil)
	assertDelegationStatus(t, "AUTOPILOT first event poll", status, http.StatusOK, raw)
	firstPoll := decodePollResponse(t, status, raw)
	if len(firstPoll.Records) == 0 {
		t.Fatalf("AUTOPILOT first append produced no journal event")
	}

	f.cluster.SimulateSpaceDeactivate("/sales")
	status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers, autoBody)
	assertDelegationStatus(t, "AUTOPILOT append replay after reactivation", status, http.StatusOK, raw)
	second := stage6Decode[space.ApplyMutationResp](t, raw)
	if second.Result.Revision == nil || second.Result.Revision.RevID != first.Result.Revision.RevID {
		t.Fatalf("AUTOPILOT replay revision = %+v, want rev %d", second.Result.Revision, first.Result.Revision.RevID)
	}
	waitEventsOutboxDrained(t, f.testAPI)
	stateAfterReplay := issue5RawState(t, f, "/sales")
	if len(stateAfterReplay.Revisions) != beforeRevisions+1 {
		t.Fatalf("AUTOPILOT revisions after replay = %d, want %d",
			len(stateAfterReplay.Revisions), beforeRevisions+1)
	}
	status, raw = issue5Serve(t, f, http.MethodGet,
		"/api/v1/events/poll?after_cursor="+uintToString(firstPoll.NextCursor)+"&space_prefix=/sales&limit=100",
		f.adminHdr, nil)
	assertDelegationStatus(t, "AUTOPILOT replay event poll", status, http.StatusOK, raw)
	if replayPoll := decodePollResponse(t, status, raw); len(replayPoll.Records) != 0 {
		t.Fatalf("AUTOPILOT replay produced extra journal events: %+v", replayPoll.Records)
	}

	conflictBody := issue5AppendBody("/sales", "qc004-auto",
		issue5Observation("/sales", "obs:qc004-auto-different", "different payload"))
	status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers, conflictBody)
	assertDelegationStatus(t, "AUTOPILOT same key different payload", status, http.StatusConflict, raw)
	assertErrorCode(t, "AUTOPILOT same key different payload", raw, "CONFLICT")
	if state := issue5RawState(t, f, "/sales"); len(state.Revisions) != beforeRevisions+1 {
		t.Fatalf("same-key conflict changed revisions: %d, want %d",
			len(state.Revisions), beforeRevisions+1)
	}

	issue5SetMode(t, f, "/sales", domain.AgentModeReviewRequired)
	beforePending := len(issue5RawState(t, f, "/sales").PendingQueue)
	reviewBody := issue5AppendBody("/sales", "qc004-review",
		issue5Observation("/sales", "obs:qc004-review", "idempotent review append"))
	status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers, reviewBody)
	assertDelegationStatus(t, "REVIEW_REQUIRED append first", status, http.StatusAccepted, raw)
	reviewFirst := stage6Decode[space.ApplyMutationResp](t, raw)
	if reviewFirst.Result.Pending == nil || reviewFirst.Result.Pending.ID == "" {
		t.Fatalf("REVIEW_REQUIRED first append missing pending: %+v", reviewFirst)
	}
	f.cluster.SimulateSpaceDeactivate("/sales")
	status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers, reviewBody)
	assertDelegationStatus(t, "REVIEW_REQUIRED append replay after reactivation", status, http.StatusAccepted, raw)
	reviewSecond := stage6Decode[space.ApplyMutationResp](t, raw)
	if reviewSecond.Result.Pending == nil || reviewSecond.Result.Pending.ID != reviewFirst.Result.Pending.ID {
		t.Fatalf("REVIEW_REQUIRED replay pending = %+v, want %q", reviewSecond.Result.Pending, reviewFirst.Result.Pending.ID)
	}
	if state := issue5RawState(t, f, "/sales"); len(state.PendingQueue) != beforePending+1 {
		t.Fatalf("REVIEW_REQUIRED pending queue after replay = %d, want %d",
			len(state.PendingQueue), beforePending+1)
	}
}

func TestIssue5QC005ObservationAuthorBinding(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	issue5SetMode(t, f, "/sales", domain.AgentModeAutopilot)
	delegation := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeObservationWrite},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         3600,
	})
	headers := pureDelegationHeaders(delegation.Token)

	status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
		issue5AppendBody("/sales", "qc005-omitted", issue5Observation("/sales", "obs:qc005-omitted", "no author")))
	assertDelegationStatus(t, "append without author", status, http.StatusOK, raw)
	status, raw = issue5Serve(t, f, http.MethodGet,
		"/api/v1/observations/obs:qc005-omitted?space_path=/sales", headers, nil)
	assertDelegationStatus(t, "direct read bound author", status, http.StatusOK, raw)
	obs := stage6Decode[domain.Observation](t, raw)
	if obs.Author.Kind != protocol.PrincipalAgent || obs.Author.IdentityID != "agent:bot" ||
		obs.Author.OnBehalfOfUser != "user:alice" {
		t.Fatalf("persisted author = %+v, want agent:bot on behalf of user:alice", obs.Author)
	}

	spoofed := issue5Observation("/sales", "obs:qc005-spoofed", "spoofed author")
	spoofed.Author = protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:bob"}
	status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
		issue5AppendBody("/sales", "qc005-spoofed", spoofed))
	assertDelegationStatus(t, "append with mismatched author", status, http.StatusBadRequest, raw)
	assertErrorCode(t, "append with mismatched author", raw, "INVALID_INPUT")
	if state := issue5RawState(t, f, "/sales"); state.Ledger.Observations["obs:qc005-spoofed"].ID != "" {
		t.Fatalf("mismatched author persisted observation")
	}
}

func TestIssue5QC006EscapedObservationID(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	issue5SetMode(t, f, "/sales", domain.AgentModeAutopilot)
	writer := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeObservationWrite},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         3600,
	})
	reader := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes: []string{"/sales"},
		TTLSeconds:        3600,
	})
	writerHeaders := pureDelegationHeaders(writer.Token)
	const obsID = "obs:crm/lease-301"
	status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", writerHeaders,
		issue5AppendBody("/sales", "qc006-slash-id", issue5Observation("/sales", obsID, "slash id")))
	assertDelegationStatus(t, "append slash observation id", status, http.StatusOK, raw)

	for _, tc := range []struct {
		name    string
		headers map[string]string
	}{
		{"pure observation writer", writerHeaders},
		{"pure draft reader", pureDelegationHeaders(reader.Token)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := issue5Serve(t, f, http.MethodGet,
				"/api/v1/observations/obs:crm%2Flease-301?space_path=/sales", tc.headers, nil)
			assertDelegationStatus(t, "escaped slash direct read", status, http.StatusOK, raw)
			obs := stage6Decode[domain.Observation](t, raw)
			if obs.ID != obsID {
				t.Fatalf("escaped direct read id = %q, want %q", obs.ID, obsID)
			}
		})
	}

	status, raw = issue5Serve(t, f, http.MethodGet,
		"/api/v1/observations/obs:crm/lease-301?space_path=/sales", writerHeaders, nil)
	if status == http.StatusOK {
		t.Fatalf("unescaped extra path segments matched allowlisted route: %s", raw)
	}

	status, raw = issue5Serve(t, f, http.MethodGet,
		"/api/v1/observations/obs%3Aother%2Fid?space_path=/sales-other", writerHeaders, nil)
	assertDelegationStatus(t, "escaped id outside token space", status, http.StatusForbidden, raw)
	assertErrorCode(t, "escaped id outside token space", raw, server.ErrCodeForbidden)
}

func TestIssue5QC008InvalidReviewItem(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	delegation := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeObservationWrite},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         3600,
	})
	headers := pureDelegationHeaders(delegation.Token)
	before := issue5RawState(t, f, "/sales")

	status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
		[]byte(`{"space_path":"/sales","observations":[null],"idempotency_key":"qc008-null"}`))
	assertDelegationStatus(t, "null observation in review mode", status, http.StatusBadRequest, raw)
	assertErrorCode(t, "null observation in review mode", raw, "INVALID_INPUT")

	invalid := issue5Observation("/sales", "obs:qc008-missing-source", "missing source")
	invalid.SourceID = ""
	status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
		issue5AppendBody("/sales", "qc008-partial",
			issue5Observation("/sales", "obs:qc008-valid", "valid entry"), invalid))
	assertDelegationStatus(t, "batch with missing source_id", status, http.StatusBadRequest, raw)
	assertErrorCode(t, "batch with missing source_id", raw, "INVALID_INPUT")
	afterInvalid := issue5RawState(t, f, "/sales")
	if len(afterInvalid.PendingQueue) != len(before.PendingQueue) {
		t.Fatalf("invalid review batch queued pending items: before=%d after=%d",
			len(before.PendingQueue), len(afterInvalid.PendingQueue))
	}
	if len(afterInvalid.Ledger.Observations) != len(before.Ledger.Observations) {
		t.Fatalf("invalid review batch changed evidence: before=%d after=%d",
			len(before.Ledger.Observations), len(afterInvalid.Ledger.Observations))
	}

	status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
		issue5AppendBody("/sales", "qc008-valid",
			issue5Observation("/sales", "obs:qc008-valid", "valid entry")))
	assertDelegationStatus(t, "valid review batch", status, http.StatusAccepted, raw)
	if state := issue5RawState(t, f, "/sales"); len(state.PendingQueue) != len(before.PendingQueue)+1 {
		t.Fatalf("valid review batch pending queue = %d, want %d",
			len(state.PendingQueue), len(before.PendingQueue)+1)
	}
}

func TestIssue5QC009ObservationIDCollision(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	issue5SetMode(t, f, "/sales", domain.AgentModeAutopilot)
	delegation := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeObservationWrite},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         3600,
	})
	headers := pureDelegationHeaders(delegation.Token)
	status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
		issue5AppendBody("/sales", "qc009-key-a",
			issue5Observation("/sales", "obs:crm", "original excerpt")))
	assertDelegationStatus(t, "collision baseline commit", status, http.StatusOK, raw)
	before := issue5RawState(t, f, "/sales")

	status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
		issue5AppendBody("/sales", "qc009-key-b",
			issue5Observation("/sales", "obs:crm", "modified excerpt"),
			issue5Observation("/sales", "obs:qc009-new", "new observation")))
	assertDelegationStatus(t, "new key conflicting observation content", status, http.StatusConflict, raw)
	assertErrorCode(t, "new key conflicting observation content", raw, "CONFLICT")
	afterConflict := issue5RawState(t, f, "/sales")
	if len(afterConflict.Revisions) != len(before.Revisions) {
		t.Fatalf("conflicting append created revisions: before=%d after=%d",
			len(before.Revisions), len(afterConflict.Revisions))
	}
	if got := afterConflict.Ledger.Observations["obs:crm"].Excerpt; got != "original excerpt" {
		t.Fatalf("conflicting append mutated prior observation excerpt = %q", got)
	}
	if _, exists := afterConflict.Ledger.Observations["obs:qc009-new"]; exists {
		t.Fatalf("conflicting append persisted the new observation")
	}

	status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
		issue5AppendBody("/sales", "qc009-in-batch",
			issue5Observation("/sales", "obs:qc009-dup", "first payload"),
			issue5Observation("/sales", "obs:qc009-dup", "second payload")))
	assertDelegationStatus(t, "in-batch duplicate id conflict", status, http.StatusConflict, raw)
	assertErrorCode(t, "in-batch duplicate id conflict", raw, "CONFLICT")
	afterBatch := issue5RawState(t, f, "/sales")
	if len(afterBatch.Revisions) != len(before.Revisions) {
		t.Fatalf("in-batch conflict created revisions: before=%d after=%d",
			len(before.Revisions), len(afterBatch.Revisions))
	}
	if _, exists := afterBatch.Ledger.Observations["obs:qc009-dup"]; exists {
		t.Fatalf("in-batch conflicting append persisted duplicate observation")
	}
}

func TestIssue5QC010DraftPinTransportParity(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	issue5SetMode(t, f, "/sales", domain.AgentModeAutopilot)
	draft := f.createDraft(t, f.salesEntity)
	delegation := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID: "agent:bot",
		Scopes: []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeDraftWrite,
			collab.DelegationScopeEventsPoll,
			collab.DelegationScopeObservationWrite,
		},
		DraftID:            draft.DraftID,
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         3600,
	})
	headers := delegationAgentHeaders("agent:bot", delegation.Token)

	status, raw := issue5Serve(t, f, http.MethodGet,
		"/api/v1/events/poll?space_prefix=/sales&limit=100", headers, nil)
	assertDelegationStatus(t, "draft-pin events poll with agent auth", status, http.StatusForbidden, raw)
	assertErrorCode(t, "draft-pin events poll with agent auth", raw, server.ErrCodeForbidden)

	status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
		issue5AppendBody("/sales", "qc010-draft-pin",
			issue5Observation("/sales", "obs:qc010-draft-pin", "must not commit")))
	assertDelegationStatus(t, "draft-pin observation append with agent auth", status, http.StatusForbidden, raw)
	assertErrorCode(t, "draft-pin observation append with agent auth", raw, server.ErrCodeForbidden)

	status, raw = issue5Serve(t, f, http.MethodGet,
		"/api/v1/observations/obs:qc010?space_path=/sales", headers, nil)
	assertDelegationStatus(t, "draft-pin direct observation read with agent auth", status, http.StatusForbidden, raw)
	assertErrorCode(t, "draft-pin direct observation read with agent auth", raw, server.ErrCodeForbidden)

	status, raw = issue5Serve(t, f, http.MethodGet, "/api/v1/drafts/"+draft.DraftID, headers, nil)
	assertDelegationStatus(t, "draft-pin keeps pinned draft access", status, http.StatusOK, raw)
}

// TestIssue5Delegation_Adversarial consolidates the Issue #5 adversarial matrix.
// Probe 1 (Sibling Entrypoints & Background Loops): probe1_sibling_generic_mutation_boundary
// Probe 2 (Shared Container, Key-Space & Quota Collision): probe2_key_space_collision_isolation
// Probe 3 (Independent Oracles & Lifecycle Survival): probe3_lifecycle_replay_after_reactivation
// Probe 4 (Fault-Rollback Purity, Context Switch): probe4_failed_batch_rollback_and_principal_switch
// Probe 5 (Zero-Bypass External Seam & Production Assembly): probe5_external_http_mcp_seam
func TestIssue5Delegation_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("probe1_sibling_generic_mutation_boundary", func(t *testing.T) {
		t.Parallel()
		f := newDelegationRESTFixture(t)
		issue5SetMode(t, f, "/sales", domain.AgentModeAutopilot)
		delegation := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:            "agent:bot",
			Scopes:             []collab.DelegationScope{collab.DelegationScopeObservationWrite},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/sales"},
			TTLSeconds:         3600,
		})
		headers := pureDelegationHeaders(delegation.Token)
		status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
			issue5AppendBody("/sales", "probe1-append",
				issue5Observation("/sales", "obs:probe1", "dedicated append")))
		assertDelegationStatus(t, "probe1 dedicated append", status, http.StatusOK, raw)
		before := issue5RawState(t, f, "/sales")

		adminAuthor := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
		mutation := issue5MutationBody("/sales", "sibling generic mutation",
			issue5AuthoredObservation("/sales", "obs:probe1-sibling", "must not commit", adminAuthor))
		status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/mutations", headers, mutation)
		assertDelegationStatus(t, "probe1 delegated sibling generic mutation", status, http.StatusForbidden, raw)
		assertErrorCode(t, "probe1 delegated sibling generic mutation", raw, server.ErrCodeForbidden)
		if state := issue5RawState(t, f, "/sales"); len(state.Revisions) != len(before.Revisions) {
			t.Fatalf("probe1 sibling generic mutation changed revisions: %d -> %d",
				len(before.Revisions), len(state.Revisions))
		}

		status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/mutations", f.adminHdr, mutation)
		assertDelegationStatus(t, "probe1 ordinary sibling generic mutation", status, http.StatusOK, raw)
		if state := issue5RawState(t, f, "/sales"); len(state.Revisions) != len(before.Revisions)+1 {
			t.Fatalf("probe1 ordinary sibling mutation revisions = %d, want %d",
				len(state.Revisions), len(before.Revisions)+1)
		}
	})

	t.Run("probe2_key_space_collision_isolation", func(t *testing.T) {
		t.Parallel()
		f := newDelegationRESTFixture(t)
		issue5SetMode(t, f, "/sales", domain.AgentModeAutopilot)
		issue5SetMode(t, f, "/sales-other", domain.AgentModeAutopilot)
		delegation := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:            "agent:bot",
			Scopes:             []collab.DelegationScope{collab.DelegationScopeObservationWrite},
			ReadSpacePrefixes:  []string{"/sales", "/sales-other"},
			WriteSpacePrefixes: []string{"/sales", "/sales-other"},
			TTLSeconds:         3600,
		})
		headers := pureDelegationHeaders(delegation.Token)
		for _, space := range []string{"/sales", "/sales-other"} {
			status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
				issue5AppendBody(space, "probe2-shared-key",
					issue5Observation(space, "obs:probe2-shared", "excerpt for "+space)))
			assertDelegationStatus(t, "probe2 append "+space, status, http.StatusOK, raw)
		}
		for _, space := range []string{"/sales", "/sales-other"} {
			state := issue5RawState(t, f, space)
			obs, exists := state.Ledger.Observations["obs:probe2-shared"]
			if !exists || obs.SpacePath != space || obs.Excerpt != "excerpt for "+space {
				t.Fatalf("probe2 %s observation = %+v exists=%v", space, obs, exists)
			}
		}
		status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
			issue5AppendBody("/sales", "probe2-shared-key",
				issue5Observation("/sales", "obs:probe2-different", "different payload")))
		assertDelegationStatus(t, "probe2 same space same key different payload", status, http.StatusConflict, raw)
		assertErrorCode(t, "probe2 same space same key different payload", raw, "CONFLICT")
	})

	t.Run("probe3_lifecycle_replay_after_reactivation", func(t *testing.T) {
		t.Parallel()
		f := newDelegationRESTFixture(t)
		issue5SetMode(t, f, "/sales", domain.AgentModeAutopilot)
		delegation := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:            "agent:bot",
			Scopes:             []collab.DelegationScope{collab.DelegationScopeObservationWrite},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/sales"},
			TTLSeconds:         3600,
		})
		headers := pureDelegationHeaders(delegation.Token)
		waitEventsOutboxDrained(t, f.testAPI)
		base := baselineEventPoll(t, f.testAPI, f.adminHdr)
		before := len(issue5RawState(t, f, "/sales").Revisions)
		body := issue5AppendBody("/sales", "probe3-key",
			issue5Observation("/sales", "obs:probe3", "lifecycle replay"))
		status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers, body)
		assertDelegationStatus(t, "probe3 first append", status, http.StatusOK, raw)
		first := stage6Decode[space.ApplyMutationResp](t, raw)
		if first.Result.Revision == nil {
			t.Fatalf("probe3 first append missing revision: %+v", first)
		}
		waitEventsOutboxDrained(t, f.testAPI)
		status, raw = issue5Serve(t, f, http.MethodGet,
			"/api/v1/events/poll?after_cursor="+uintToString(base.NextCursor)+"&space_prefix=/sales&limit=100",
			f.adminHdr, nil)
		assertDelegationStatus(t, "probe3 first poll", status, http.StatusOK, raw)
		firstPoll := decodePollResponse(t, status, raw)

		f.cluster.SimulateSpaceDeactivate("/sales")
		status, raw = issue5Serve(t, f, http.MethodGet,
			"/api/v1/observations/obs:probe3?space_path=/sales", headers, nil)
		assertDelegationStatus(t, "probe3 direct read after reactivation", status, http.StatusOK, raw)
		status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers, body)
		assertDelegationStatus(t, "probe3 replay after reactivation", status, http.StatusOK, raw)
		replay := stage6Decode[space.ApplyMutationResp](t, raw)
		if replay.Result.Revision == nil || replay.Result.Revision.RevID != first.Result.Revision.RevID {
			t.Fatalf("probe3 replay revision = %+v, want rev %d", replay.Result.Revision, first.Result.Revision.RevID)
		}
		waitEventsOutboxDrained(t, f.testAPI)
		if state := issue5RawState(t, f, "/sales"); len(state.Revisions) != before+1 {
			t.Fatalf("probe3 revisions after replay = %d, want %d", len(state.Revisions), before+1)
		}
		status, raw = issue5Serve(t, f, http.MethodGet,
			"/api/v1/events/poll?after_cursor="+uintToString(firstPoll.NextCursor)+"&space_prefix=/sales&limit=100",
			f.adminHdr, nil)
		assertDelegationStatus(t, "probe3 replay poll", status, http.StatusOK, raw)
		if replayPoll := decodePollResponse(t, status, raw); len(replayPoll.Records) != 0 {
			t.Fatalf("probe3 replay produced extra events: %+v", replayPoll.Records)
		}
	})

	t.Run("probe4_failed_batch_rollback_and_principal_switch", func(t *testing.T) {
		t.Parallel()
		f := newDelegationRESTFixture(t)
		createTestSpaces(t, f.testAPI, f.adminHdr, "/sales/vault")
		setTestVaultFence(t, f.testAPI, f.adminHdr, "/sales/vault", true)
		issue5SetMode(t, f, "/sales", domain.AgentModeAutopilot)
		issue5SetMode(t, f, "/sales/vault", domain.AgentModeAutopilot)
		grantTestPermission(t, f.testAPI, f.adminHdr, "/sales/vault", "agent:bot", int(domain.PermRead|domain.PermWrite))
		delegation := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID: "agent:bot",
			Scopes: []collab.DelegationScope{
				collab.DelegationScopeDraftRead,
				collab.DelegationScopeEventsPoll,
				collab.DelegationScopeObservationWrite,
			},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/sales"},
			TTLSeconds:         3600,
		})
		headers := map[string]string{
			server.HeaderPrincipalKind:   string(protocol.PrincipalAgent),
			server.HeaderIdentityID:      "agent:bot",
			server.HeaderDelegationToken: delegation.Token,
		}
		before := issue5RawState(t, f, "/sales")

		status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
			[]byte(`{"space_path":"/sales","observations":[null],"idempotency_key":"probe4-null"}`))
		assertDelegationStatus(t, "probe4 null observation", status, http.StatusBadRequest, raw)
		status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
			issue5AppendBody("/sales", "probe4-dup",
				issue5Observation("/sales", "obs:probe4-dup", "one"),
				issue5Observation("/sales", "obs:probe4-dup", "two")))
		assertDelegationStatus(t, "probe4 in-batch collision", status, http.StatusConflict, raw)
		afterFailed := issue5RawState(t, f, "/sales")
		if len(afterFailed.Revisions) != len(before.Revisions) ||
			len(afterFailed.Ledger.Observations) != len(before.Ledger.Observations) ||
			len(afterFailed.PendingQueue) != len(before.PendingQueue) {
			t.Fatalf("probe4 failed batches mutated state: before=%+v after=%+v", before, afterFailed)
		}

		status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
			issue5AppendBody("/sales/vault", "probe4-vault",
				issue5Observation("/sales/vault", "obs:probe4-vault", "fenced write")))
		assertDelegationStatus(t, "probe4 fenced vault append", status, http.StatusForbidden, raw)
		status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
			issue5AppendBody("/sales", "probe4-sales",
				issue5Observation("/sales", "obs:probe4-sales", "owner-authorized write")))
		assertDelegationStatus(t, "probe4 owner-authorized append", status, http.StatusOK, raw)
		resp := stage6Decode[space.ApplyMutationResp](t, raw)
		if resp.Result.Revision == nil || resp.Result.Revision.Author.OnBehalfOfUser != "user:alice" {
			t.Fatalf("probe4 revision author = %+v, want user:alice on behalf", resp.Result.Revision)
		}
	})

	t.Run("probe5_external_http_mcp_seam", func(t *testing.T) {
		t.Parallel()
		f := newDelegationRESTFixture(t)
		issue5SetMode(t, f, "/sales", domain.AgentModeAutopilot)
		draft := f.createDraft(t, f.salesEntity)
		delegation := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:            "agent:bot",
			Scopes:             []collab.DelegationScope{collab.DelegationScopeObservationWrite, collab.DelegationScopeDraftRead},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/sales"},
			TTLSeconds:         3600,
		})
		headers := pureDelegationHeaders(delegation.Token)
		status, raw := issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
			issue5AppendBody("/sales", "probe5-slash",
				issue5Observation("/sales", "obs:probe5/lease", "external seam")))
		assertDelegationStatus(t, "probe5 slash append", status, http.StatusOK, raw)
		status, raw = issue5Serve(t, f, http.MethodGet,
			"/api/v1/observations/obs:probe5%2Flease?space_path=/sales", headers, nil)
		assertDelegationStatus(t, "probe5 escaped read", status, http.StatusOK, raw)
		if obs := stage6Decode[domain.Observation](t, raw); obs.ID != "obs:probe5/lease" {
			t.Fatalf("probe5 escaped read id = %q", obs.ID)
		}
		status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations", headers,
			map[string]any{
				"space_path":      "/sales",
				"observations":    []domain.Observation{issue5Observation("/sales", "obs:probe5-unknown", "x")},
				"idempotency_key": "probe5-unknown",
				"extra":           true,
			})
		assertDelegationStatus(t, "probe5 unknown field", status, http.StatusBadRequest, raw)

		before := len(issue5RawState(t, f, "/sales").Revisions)
		sess := issue5MCP(t, f, http.Header{server.HeaderDelegationToken: {delegation.Token}})
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "space_mutate",
			Arguments: map[string]any{"body": issue5MutationBody("/sales", "probe5 mcp",
				issue5AuthoredObservation("/sales", "obs:probe5-mcp", "blocked",
					protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}))},
		})
		if err != nil || !res.IsError {
			t.Fatalf("probe5 MCP space_mutate result = %+v err=%v, want tool error", res, err)
		}
		if state := issue5RawState(t, f, "/sales"); len(state.Revisions) != before {
			t.Fatalf("probe5 MCP mutation changed revisions: %d -> %d", before, len(state.Revisions))
		}

		pinned := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:            "agent:bot",
			Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeObservationWrite},
			DraftID:            draft.DraftID,
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/sales"},
			TTLSeconds:         3600,
		})
		status, raw = issue5Serve(t, f, http.MethodPost, "/api/v1/spaces/observations",
			delegationAgentHeaders("agent:bot", pinned.Token),
			issue5AppendBody("/sales", "probe5-pinned",
				issue5Observation("/sales", "obs:probe5-pinned", "blocked")))
		assertDelegationStatus(t, "probe5 draft pin transport parity", status, http.StatusForbidden, raw)
	})
}

func uintToString(v uint64) string {
	var buf [20]byte
	i := len(buf)
	if v == 0 {
		return "0"
	}
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
