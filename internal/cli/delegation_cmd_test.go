package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/lonegunmanb/erya/internal/cli"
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
