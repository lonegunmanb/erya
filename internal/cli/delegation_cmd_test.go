package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/server"
)

func TestAuthDelegationCreate_TTLValidation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		ttlArg         string
		wantHTTP       bool
		wantTTLSeconds int64
		wantExitCode   int
	}{
		{
			name:         "subsecond_500ms_rejected_locally",
			ttlArg:       "500ms",
			wantHTTP:     false,
			wantExitCode: cli.ExitUsage,
		},
		{
			name:         "fractional_1500ms_rejected_locally",
			ttlArg:       "1500ms",
			wantHTTP:     false,
			wantExitCode: cli.ExitUsage,
		},
		{
			name:         "zero_ttl_rejected_locally",
			ttlArg:       "0s",
			wantHTTP:     false,
			wantExitCode: cli.ExitUsage,
		},
		{
			name:         "negative_ttl_rejected_locally",
			ttlArg:       "-5s",
			wantHTTP:     false,
			wantExitCode: cli.ExitUsage,
		},
		{
			name:           "one_second_lifetime_preserved",
			ttlArg:         "1s",
			wantHTTP:       true,
			wantTTLSeconds: 1,
			wantExitCode:   cli.ExitOK,
		},
		{
			name:           "omitted_ttl_uses_default_1h",
			ttlArg:         "",
			wantHTTP:       true,
			wantTTLSeconds: 3600,
			wantExitCode:   cli.ExitOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var received atomic.Int32
			var gotSeconds atomic.Int64
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					TTLSeconds int64 `json:"ttl_seconds"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				gotSeconds.Store(body.TTLSeconds)
				received.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"credential":{"delegation_id":"del_1"},"token":"erya_del_secret"}`))
			}))
			defer endpoint.Close()

			args := []string{
				"--server", endpoint.URL,
				"--principal-kind", "USER",
				"--identity", "user:alice",
				"auth", "delegation", "create",
				"--agent", "agent:bot",
				"--scope", "draft:read",
				"--space-prefix", "/sales",
			}
			if tc.ttlArg != "" {
				args = append(args, "--ttl", tc.ttlArg)
			}
			var stdout, stderr bytes.Buffer
			err := cli.ExecuteContext(t.Context(), args, nil, &stdout, &stderr)
			if !tc.wantHTTP {
				if received.Load() != 0 {
					t.Fatalf("TTL %q sent %d HTTP requests (ttl_seconds=%d); expected local rejection", tc.ttlArg, received.Load(), gotSeconds.Load())
				}
				var cliErr *cli.CLIError
				if !errors.As(err, &cliErr) || cliErr.Code != tc.wantExitCode {
					t.Fatalf("TTL %q err = %v; want CLIError with code %d", tc.ttlArg, err, tc.wantExitCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("TTL %q unexpected error: %v (stderr=%s)", tc.ttlArg, err, stderr.String())
			}
			if received.Load() != 1 || gotSeconds.Load() != tc.wantTTLSeconds {
				t.Fatalf("TTL %q requests=%d ttl_seconds=%d; want 1 and %d", tc.ttlArg, received.Load(), gotSeconds.Load(), tc.wantTTLSeconds)
			}
		})
	}
}

func TestAuthDelegationCreate_NewScopes(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		scopeArgs  []string
		wantScopes []collab.DelegationScope
	}{
		{
			name:       "events_poll",
			scopeArgs:  []string{"--scope", "events:poll"},
			wantScopes: []collab.DelegationScope{collab.DelegationScopeEventsPoll},
		},
		{
			name:       "observation_write",
			scopeArgs:  []string{"--scope", "observation:write"},
			wantScopes: []collab.DelegationScope{collab.DelegationScopeObservationWrite},
		},
		{
			name:       "comma_separated_new_scopes",
			scopeArgs:  []string{"--scope", "events:poll,observation:write"},
			wantScopes: []collab.DelegationScope{collab.DelegationScopeEventsPoll, collab.DelegationScopeObservationWrite},
		},
		{
			name:       "repeated_flags_mixed_with_existing_scope",
			scopeArgs:  []string{"--scope", "draft:read", "--scope", "events:poll", "--scope", "observation:write"},
			wantScopes: []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeEventsPoll, collab.DelegationScopeObservationWrite},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var gotScopes []collab.DelegationScope
			var received atomic.Int32
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body server.DelegationCreateReq
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				mu.Lock()
				gotScopes = append([]collab.DelegationScope(nil), body.Scopes...)
				mu.Unlock()
				received.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(collab.IssuedDelegation{
					Credential: collab.DelegationCredential{
						DelegationID: "dlg-new",
						OwnerUserID:  "user:alice",
						AgentID:      body.AgentID,
						Scopes:       body.Scopes,
						SpacePrefix:  body.SpacePrefix,
					},
					Token: "erya_dlg_secret",
				})
			}))
			defer endpoint.Close()

			args := []string{
				"--server", endpoint.URL,
				"--principal-kind", "USER",
				"--identity", "user:alice",
				"auth", "delegation", "create",
				"--agent", "agent:bot",
				"--space-prefix", "/sales",
			}
			args = append(args, tc.scopeArgs...)
			var stdout, stderr bytes.Buffer
			if err := cli.ExecuteContext(t.Context(), args, nil, &stdout, &stderr); err != nil {
				t.Fatalf("ExecuteContext: %v (stderr=%s)", err, stderr.String())
			}
			if received.Load() != 1 {
				t.Fatalf("requests = %d, want 1", received.Load())
			}
			mu.Lock()
			got := append([]collab.DelegationScope(nil), gotScopes...)
			mu.Unlock()
			if !reflect.DeepEqual(got, tc.wantScopes) {
				t.Fatalf("request scopes = %v, want %v", got, tc.wantScopes)
			}
			var resp collab.IssuedDelegation
			if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
				t.Fatalf("decode stdout: %v (stdout=%s)", err, stdout.String())
			}
			if !reflect.DeepEqual(resp.Credential.Scopes, tc.wantScopes) {
				t.Fatalf("response scopes = %v, want %v", resp.Credential.Scopes, tc.wantScopes)
			}
		})
	}
}

func TestAuthDelegationCreate_InvalidScopesRejectedLocally(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		scope string
	}{
		{"events_typo", "events:pol"},
		{"observation_typo", "observation:read"},
		{"draft_typo", "draft:rad"},
		{"wiki_typo", "wiki:published"},
		{"uppercase", "DRAFT:READ"},
		{"unknown", "admin:all"},
		{"mixed_valid_and_invalid", "events:poll,observation:read"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var received atomic.Int32
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				received.Add(1)
				w.WriteHeader(http.StatusCreated)
			}))
			defer endpoint.Close()

			args := []string{
				"--server", endpoint.URL,
				"--principal-kind", "USER",
				"--identity", "user:alice",
				"auth", "delegation", "create",
				"--agent", "agent:bot",
				"--scope", tc.scope,
				"--space-prefix", "/sales",
			}
			var stdout, stderr bytes.Buffer
			err := cli.ExecuteContext(t.Context(), args, nil, &stdout, &stderr)
			if received.Load() != 0 {
				t.Fatalf("invalid scope %q sent %d HTTP requests; want local rejection", tc.scope, received.Load())
			}
			var cliErr *cli.CLIError
			if !errors.As(err, &cliErr) || cliErr.Code != cli.ExitUsage {
				t.Fatalf("invalid scope %q err = %v, want CLIError ExitUsage", tc.scope, err)
			}
			if !strings.Contains(cliErr.Message, "events:poll") || !strings.Contains(cliErr.Message, "observation:write") {
				t.Fatalf("invalid scope %q message = %q, want both new scopes listed", tc.scope, cliErr.Message)
			}
		})
	}
}

func TestAuthDelegationListAndRevoke_NewScopesRoundTrip(t *testing.T) {
	t.Parallel()
	wantScopes := []collab.DelegationScope{collab.DelegationScopeEventsPoll, collab.DelegationScopeObservationWrite}
	revokedAt := time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC)

	var mu sync.Mutex
	var paths []string
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/delegations":
			_ = json.NewEncoder(w).Encode(server.DelegationsResp{Delegations: []collab.DelegationCredential{{
				DelegationID: "dlg-new",
				OwnerUserID:  "user:alice",
				AgentID:      "agent:bot",
				Scopes:       wantScopes,
				SpacePrefix:  "/sales",
				CreatedAt:    time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
				ExpiresAt:    time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC),
			}}})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/auth/delegations/dlg-new":
			_ = json.NewEncoder(w).Encode(collab.DelegationCredential{
				DelegationID: "dlg-new",
				OwnerUserID:  "user:alice",
				AgentID:      "agent:bot",
				Scopes:       wantScopes,
				SpacePrefix:  "/sales",
				CreatedAt:    time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
				ExpiresAt:    time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC),
				RevokedAt:    &revokedAt,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer endpoint.Close()

	baseArgs := []string{
		"--server", endpoint.URL,
		"--principal-kind", "USER",
		"--identity", "user:alice",
	}

	var stdout, stderr bytes.Buffer
	listArgs := append(append([]string{}, baseArgs...), "auth", "delegation", "list")
	if err := cli.ExecuteContext(t.Context(), listArgs, nil, &stdout, &stderr); err != nil {
		t.Fatalf("list ExecuteContext: %v (stderr=%s)", err, stderr.String())
	}
	var listed server.DelegationsResp
	if err := json.Unmarshal(stdout.Bytes(), &listed); err != nil {
		t.Fatalf("decode list stdout: %v (stdout=%s)", err, stdout.String())
	}
	if len(listed.Delegations) != 1 || !reflect.DeepEqual(listed.Delegations[0].Scopes, wantScopes) {
		t.Fatalf("listed delegations = %+v, want scopes %v", listed.Delegations, wantScopes)
	}

	stdout.Reset()
	stderr.Reset()
	revokeArgs := append(append([]string{}, baseArgs...), "auth", "delegation", "revoke", "dlg-new")
	if err := cli.ExecuteContext(t.Context(), revokeArgs, nil, &stdout, &stderr); err != nil {
		t.Fatalf("revoke ExecuteContext: %v (stderr=%s)", err, stderr.String())
	}
	var revoked collab.DelegationCredential
	if err := json.Unmarshal(stdout.Bytes(), &revoked); err != nil {
		t.Fatalf("decode revoke stdout: %v (stdout=%s)", err, stdout.String())
	}
	if revoked.RevokedAt == nil || !reflect.DeepEqual(revoked.Scopes, wantScopes) {
		t.Fatalf("revoked credential = %+v, want revoked_at and scopes %v", revoked, wantScopes)
	}

	mu.Lock()
	defer mu.Unlock()
	wantPaths := []string{"GET /api/v1/auth/delegations", "DELETE /api/v1/auth/delegations/dlg-new"}
	if !reflect.DeepEqual(paths, wantPaths) {
		t.Fatalf("requests = %v, want %v", paths, wantPaths)
	}
}
