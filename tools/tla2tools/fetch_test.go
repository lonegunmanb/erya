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
	"runtime"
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

func TestChecksumMetadataSource(t *testing.T) {
	t.Parallel()
	want := "https://erya-tla2tools.invalid/tla2tools.jar?checksum=sha256:" + PinnedSHA256
	if got := checksumMetadataSource(PinnedSHA256); got != want {
		t.Fatalf("checksumMetadataSource = %q, want %q", got, want)
	}
}

func TestParseDownloadURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		rawURL  string
		wantErr bool
	}{
		{name: "plain URL", rawURL: "https://example.com/tla2tools.jar"},
		{name: "query keys", rawURL: "https://example.com/release?checksum=mirror&archive=zip"},
		{name: "literal double slash", rawURL: "https://example.com/release//v1/tla2tools.jar"},
		{name: "zip alias", rawURL: "https://example.com/release/tla2tools.zip"},
		{name: "empty URL", rawURL: "  ", wantErr: true},
		{name: "unsupported scheme", rawURL: "file:///tmp/tla2tools.jar", wantErr: true},
		{name: "missing host", rawURL: "https:///tla2tools.jar", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseDownloadURL(tc.rawURL)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseDownloadURL(%q) succeeded, want error", tc.rawURL)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseDownloadURL(%q): %v", tc.rawURL, err)
			}
		})
	}
}

func TestEnsureJar_MirrorURLCompatibility(t *testing.T) {
	payload := []byte("pinned-mirror-jar-bytes")
	expectedSHA := fixtureSHA256(payload)
	tests := []struct {
		name     string
		urlPath  func(base string) string
		validate func(t *testing.T, r *http.Request)
	}{
		{
			name:    "checksum query key preserved",
			urlPath: func(base string) string { return base + "/release/tla2tools.jar?checksum=mirror-selector" },
			validate: func(t *testing.T, r *http.Request) {
				t.Helper()
				if got := r.URL.Query().Get("checksum"); got != "mirror-selector" {
					t.Errorf("checksum query = %q, want mirror-selector", got)
				}
			},
		},
		{
			name:    "archive query key preserved",
			urlPath: func(base string) string { return base + "/release/tla2tools.jar?archive=zip" },
			validate: func(t *testing.T, r *http.Request) {
				t.Helper()
				if got := r.URL.Query().Get("archive"); got != "zip" {
					t.Errorf("archive query = %q, want zip", got)
				}
			},
		},
		{
			name:    "literal double slash path preserved",
			urlPath: func(base string) string { return base + "/release//v1/tla2tools.jar" },
			validate: func(t *testing.T, r *http.Request) {
				t.Helper()
				if r.URL.Path != "/release//v1/tla2tools.jar" {
					t.Errorf("request path = %q, want literal double slash", r.URL.Path)
				}
				if r.RequestURI != "/release//v1/tla2tools.jar" {
					t.Errorf("request URI = %q, want literal double slash", r.RequestURI)
				}
			},
		},
		{
			name:    "zip named alias not decompressed",
			urlPath: func(base string) string { return base + "/release/tla2tools.jar.zip" },
			validate: func(t *testing.T, r *http.Request) {
				t.Helper()
				if r.URL.Path != "/release/tla2tools.jar.zip" {
					t.Errorf("request path = %q, want zip alias", r.URL.Path)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tc.validate(t, r)
				_, _ = w.Write(payload)
			}))
			t.Cleanup(srv.Close)
			jarPath := filepath.Join(t.TempDir(), "tla2tools.jar")
			if err := ensureJar(context.Background(), jarPath, tc.urlPath(srv.URL), expectedSHA, &bytes.Buffer{}); err != nil {
				t.Fatalf("ensureJar: %v", err)
			}
			got, err := os.ReadFile(jarPath)
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("jar = %q, err = %v, want %q", got, err, payload)
			}
		})
	}
}

func TestEnsureJar_FollowsRelativeRedirect(t *testing.T) {
	payload := []byte("redirected-jar-bytes")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, "/final/tla2tools.jar", http.StatusFound)
		case "/final/tla2tools.jar":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	jarPath := filepath.Join(t.TempDir(), "tla2tools.jar")
	if err := ensureJar(context.Background(), jarPath, srv.URL+"/start", fixtureSHA256(payload), &bytes.Buffer{}); err != nil {
		t.Fatalf("ensureJar: %v", err)
	}
	got, err := os.ReadFile(jarPath)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("jar = %q, err = %v, want %q", got, err, payload)
	}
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

func TestEnsureJar_CacheMissPublishesCrossUIDReadableJarAndPrivateStaging(t *testing.T) {
	payload := []byte("fresh-jar")
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "tla2tools.jar")

	type stagingObservation struct {
		name string
		mode os.FileMode
		err  error
	}
	observed := make(chan stagingObservation, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		obs := stagingObservation{}
		entries, err := os.ReadDir(dir)
		if err != nil {
			obs.err = err
		} else {
			for _, entry := range entries {
				if !strings.HasPrefix(entry.Name(), "tla2tools-") || !strings.HasSuffix(entry.Name(), ".tmp") {
					continue
				}
				info, infoErr := entry.Info()
				if infoErr != nil {
					obs.err = infoErr
					break
				}
				obs.name = entry.Name()
				obs.mode = info.Mode().Perm()
				break
			}
		}
		observed <- obs
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	t.Cleanup(srv.Close)

	if err := ensureJar(context.Background(), jarPath, srv.URL, fixtureSHA256(payload), &bytes.Buffer{}); err != nil {
		t.Fatalf("ensureJar: %v", err)
	}
	obs := <-observed
	if obs.err != nil {
		t.Fatalf("inspect staging temp file: %v", obs.err)
	}
	if obs.name == "" {
		t.Fatalf("no staging temp file found in %s while download request was in flight", dir)
	}
	if runtime.GOOS != "windows" && (obs.mode != tempFileMode || obs.mode&0o077 != 0) {
		t.Fatalf("staging %s mode = %04o, want private %04o", obs.name, obs.mode, tempFileMode)
	}

	info, err := os.Stat(jarPath)
	if err != nil {
		t.Fatalf("stat published jar: %v", err)
	}
	if runtime.GOOS != "windows" {
		gotMode := info.Mode().Perm()
		if gotMode != publishedMode {
			t.Fatalf("published jar mode = %04o, want %04o", gotMode, publishedMode)
		}
		// Container runtimes bind-mount the jar read-only and may run Java under a
		// different host UID (userns-remap or non-root image); both group and other
		// read bits must be set on the published inode.
		if gotMode&0o044 != 0o044 {
			t.Fatalf("published jar mode = %04o lacks cross-UID read bits 0044", gotMode)
		}
	}
	if entries := listDir(t, dir); len(entries) != 1 || entries[0] != filepath.Base(jarPath) {
		t.Fatalf("entries = %v, want only published jar", entries)
	}
}

func TestEnsureJar_ExistingVerifiedJarPreservesAccessMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix access mode preservation is not observable on Windows")
	}
	tests := []struct {
		name string
		mode os.FileMode
	}{
		{name: "owner-only 0600", mode: 0o600},
		{name: "group-readable 0640", mode: 0o640},
		{name: "cross-UID readable read-only 0444", mode: 0o444},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			payload := []byte("stable-jar")
			dir := t.TempDir()
			jarPath := filepath.Join(dir, "tla2tools.jar")
			writeFixture(t, jarPath, payload)
			if err := os.Chmod(jarPath, tc.mode); err != nil {
				t.Fatalf("prepare verified jar mode %04o: %v", tc.mode, err)
			}
			var calls atomic.Int32
			srv := serveBytes(t, []byte("should-not-download"), http.StatusInternalServerError, &calls)
			var log bytes.Buffer
			if err := ensureJar(context.Background(), jarPath, srv.URL, fixtureSHA256(payload), &log); err != nil {
				t.Fatalf("ensureJar: %v", err)
			}
			if calls.Load() != 0 {
				t.Fatalf("HTTP calls = %d, want 0 for already verified jar", calls.Load())
			}
			info, err := os.Stat(jarPath)
			if err != nil {
				t.Fatalf("stat verified jar: %v", err)
			}
			if got := info.Mode().Perm(); got != tc.mode {
				t.Fatalf("verified jar mode mutated to %04o, want unchanged %04o", got, tc.mode)
			}
			got, err := os.ReadFile(jarPath)
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("verified jar content = %q, err=%v; want %q", got, err, payload)
			}
		})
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
			if !strings.Contains(err.Error(), "bad response code") {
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
