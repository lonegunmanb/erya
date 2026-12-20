package tla2tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func fixtureSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func serveBytes(t *testing.T, payload []byte, status int, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("request method = %s, want GET", r.Method)
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write(payload)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestEnsureJar_ValidExistingJarSkipsHTTP(t *testing.T) {
	t.Parallel()
	payload := []byte("pinned-jar-fixture")
	jarPath := filepath.Join(t.TempDir(), "tla2tools.jar")
	writeFixture(t, jarPath, payload)

	var calls atomic.Int32
	srv := serveBytes(t, payload, http.StatusOK, &calls)
	var log bytes.Buffer
	if err := ensureJar(context.Background(), jarPath, srv.URL, fixtureSHA256(payload), &log); err != nil {
		t.Fatalf("ensureJar: %v", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("HTTP calls = %d, want 0", got)
	}
	if !strings.Contains(log.String(), "already verified") {
		t.Fatalf("log = %q, want already verified", log.String())
	}
	got, err := os.ReadFile(jarPath)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("jar changed: data=%q err=%v", got, err)
	}
}

func TestEnsureJar_MissingJarDownloadsAndVerifies(t *testing.T) {
	t.Parallel()
	payload := []byte("pinned-jar-fixture-v2")
	dir := filepath.Join(t.TempDir(), "tools", "tla")
	jarPath := filepath.Join(dir, "tla2tools.jar")

	var calls atomic.Int32
	srv := serveBytes(t, payload, http.StatusOK, &calls)
	var log bytes.Buffer
	if err := ensureJar(context.Background(), jarPath, srv.URL, fixtureSHA256(payload), &log); err != nil {
		t.Fatalf("ensureJar: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("HTTP calls = %d, want 1", got)
	}
	got, err := os.ReadFile(jarPath)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("jar = %q, err=%v", got, err)
	}
	if entries := listDir(t, dir); len(entries) != 1 || entries[0] != "tla2tools.jar" {
		t.Fatalf("leftover entries in %s: %v", dir, entries)
	}
	if !strings.Contains(log.String(), "downloaded and verified") {
		t.Fatalf("log = %q, want downloaded and verified", log.String())
	}
}

func TestEnsureJar_CorruptedExistingJarReplaced(t *testing.T) {
	t.Parallel()
	payload := []byte("fresh-valid-jar")
	jarPath := filepath.Join(t.TempDir(), "tla2tools.jar")
	writeFixture(t, jarPath, []byte("corrupted-or-tampered"))

	var calls atomic.Int32
	srv := serveBytes(t, payload, http.StatusOK, &calls)
	if err := ensureJar(context.Background(), jarPath, srv.URL, fixtureSHA256(payload), &bytes.Buffer{}); err != nil {
		t.Fatalf("ensureJar: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("HTTP calls = %d, want 1", got)
	}
	got, err := os.ReadFile(jarPath)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("jar = %q, err=%v", got, err)
	}
}

func TestEnsureJar_SHA256MismatchRejectedAndCleanedUp(t *testing.T) {
	payload := []byte("unexpected-bytes")
	expected := fixtureSHA256([]byte("different-content"))
	tests := []struct {
		name        string
		preexisting []byte
	}{
		{name: "missing target"},
		{name: "corrupted existing target", preexisting: []byte("tampered")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			jarPath := filepath.Join(dir, "tla2tools.jar")
			if tc.preexisting != nil {
				writeFixture(t, jarPath, tc.preexisting)
			}
			var calls atomic.Int32
			srv := serveBytes(t, payload, http.StatusOK, &calls)
			err := ensureJar(context.Background(), jarPath, srv.URL, expected, &bytes.Buffer{})
			if err == nil {
				t.Fatal("expected SHA-256 mismatch error")
			}
			if !strings.Contains(err.Error(), "SHA-256 mismatch") {
				t.Fatalf("error = %v, want SHA-256 mismatch", err)
			}
			if _, statErr := os.Stat(jarPath); !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("jar exists after mismatch: stat err = %v", statErr)
			}
			if entries := listDir(t, dir); len(entries) != 0 {
				t.Fatalf("residue left in %s: %v", dir, entries)
			}
		})
	}
}

func TestEnsureJar_HTTPErrorStatusRejectedAndCleanedUp(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
			dir := t.TempDir()
			jarPath := filepath.Join(dir, "tla2tools.jar")
			var calls atomic.Int32
			srv := serveBytes(t, nil, status, &calls)
			err := ensureJar(context.Background(), jarPath, srv.URL, PinnedSHA256, &bytes.Buffer{})
			if err == nil {
				t.Fatalf("expected HTTP %d error", status)
			}
			if !strings.Contains(err.Error(), "status") {
				t.Fatalf("error = %v, want HTTP status detail", err)
			}
			if calls.Load() != 1 {
				t.Fatalf("HTTP calls = %d, want 1", calls.Load())
			}
			if _, statErr := os.Stat(jarPath); !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("jar exists after HTTP error: stat err = %v", statErr)
			}
			if entries := listDir(t, dir); len(entries) != 0 {
				t.Fatalf("residue left in %s: %v", dir, entries)
			}
		})
	}
}

func TestEnsurePinnedJar_EnvOverrideStillEnforcesPinnedSHA256(t *testing.T) {
	payload := []byte("not-the-pinned-jar")
	var calls atomic.Int32
	srv := serveBytes(t, payload, http.StatusOK, &calls)
	t.Setenv(URLEnvVar, "  "+srv.URL+"  ")

	dir := t.TempDir()
	jarPath := filepath.Join(dir, "tla2tools.jar")
	err := EnsurePinnedJar(context.Background(), jarPath, &bytes.Buffer{})
	if err == nil {
		t.Fatal("expected pinned SHA-256 mismatch error")
	}
	if !strings.Contains(err.Error(), "SHA-256 mismatch") || !strings.Contains(err.Error(), PinnedSHA256) {
		t.Fatalf("error = %v, want pinned SHA-256 mismatch", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("HTTP calls = %d, want 1 (env override not used)", calls.Load())
	}
	if _, statErr := os.Stat(jarPath); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("jar exists after mismatch: stat err = %v", statErr)
	}
	if entries := listDir(t, dir); len(entries) != 0 {
		t.Fatalf("residue left in %s: %v", dir, entries)
	}
}

func TestEnsurePinnedJar_RejectsEmptyPath(t *testing.T) {
	if err := EnsurePinnedJar(context.Background(), "   ", nil); err == nil {
		t.Fatal("expected empty jar path error")
	}
}

func TestEnsurePinnedJar_Adversarial(t *testing.T) {
	tests := []struct {
		name        string
		preExisting []byte
		serverBody  []byte
		expected    []byte
		status      int
		usePinned   bool
		wantErr     string
		wantCalls   int32
		wantJar     []byte
	}{
		{
			name:        "valid-existing-zero-network",
			preExisting: []byte("stable-jar"),
			serverBody:  []byte("other-jar"),
			expected:    []byte("stable-jar"),
			status:      http.StatusInternalServerError,
			wantCalls:   0,
			wantJar:     []byte("stable-jar"),
		},
		{
			name:        "corrupted-existing-replaced",
			preExisting: []byte("tampered-jar"),
			serverBody:  []byte("fresh-jar"),
			expected:    []byte("fresh-jar"),
			status:      http.StatusOK,
			wantCalls:   1,
			wantJar:     []byte("fresh-jar"),
		},
		{
			name:       "download-hash-mismatch-cleans-up",
			serverBody: []byte("wrong-jar"),
			expected:   []byte("expected-jar"),
			status:     http.StatusOK,
			wantErr:    "SHA-256 mismatch",
			wantCalls:  1,
		},
		{
			name:      "http-404-rejected",
			expected:  []byte("unused"),
			status:    http.StatusNotFound,
			wantErr:   "404",
			wantCalls: 1,
		},
		{
			name:      "http-500-rejected",
			expected:  []byte("unused"),
			status:    http.StatusInternalServerError,
			wantErr:   "500",
			wantCalls: 1,
		},
		{
			name:       "pinned-env-override-rejects-unpinned-payload",
			serverBody: []byte("unpinned-jar"),
			status:     http.StatusOK,
			usePinned:  true,
			wantErr:    "SHA-256 mismatch",
			wantCalls:  1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			jarPath := filepath.Join(dir, "tla2tools.jar")
			if tc.preExisting != nil {
				writeFixture(t, jarPath, tc.preExisting)
			}
			var calls atomic.Int32
			srv := serveBytes(t, tc.serverBody, tc.status, &calls)
			var err error
			if tc.usePinned {
				t.Setenv(URLEnvVar, srv.URL)
				err = EnsurePinnedJar(context.Background(), jarPath, &bytes.Buffer{})
			} else {
				err = ensureJar(context.Background(), jarPath, srv.URL, fixtureSHA256(tc.expected), &bytes.Buffer{})
			}
			if tc.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			}
			if got := calls.Load(); got != tc.wantCalls {
				t.Fatalf("HTTP calls = %d, want %d", got, tc.wantCalls)
			}
			entries := listDir(t, dir)
			if tc.wantJar == nil {
				if len(entries) != 0 {
					t.Fatalf("residue left in %s: %v", dir, entries)
				}
				if _, statErr := os.Stat(jarPath); !errors.Is(statErr, fs.ErrNotExist) {
					t.Fatalf("jar exists after failure: stat err = %v", statErr)
				}
				return
			}
			if len(entries) != 1 || entries[0] != "tla2tools.jar" {
				t.Fatalf("entries = %v, want [tla2tools.jar]", entries)
			}
			got, readErr := os.ReadFile(jarPath)
			if readErr != nil || !bytes.Equal(got, tc.wantJar) {
				t.Fatalf("jar = %q, err = %v, want %q", got, readErr, tc.wantJar)
			}
		})
	}
}
