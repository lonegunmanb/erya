// Package tla2tools fetches and verifies erya's pinned TLA+ tools jar.
package tla2tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// PinnedURL is the official TLA+ v1.7.1 tools jar release used by erya.
	PinnedURL = "https://github.com/tlaplus/tlaplus/releases/download/v1.7.1/tla2tools.jar"
	// PinnedSHA256 is the SHA-256 digest of the pinned tla2tools.jar.
	PinnedSHA256 = "d532ba31aafe17afba1130f92410d9257454ff7393d1eb2fe032f0c07f352da5"
	// URLEnvVar optionally overrides the download URL for mirrors or tests.
	// The pinned SHA-256 is always enforced regardless of the URL source.
	URLEnvVar = "ERYA_TLA2TOOLS_URL"

	downloadTimeout = 2 * time.Minute
	tempPattern     = "tla2tools-*.tmp"
	tempFileMode    = 0o644
	dirMode         = 0o755
)

// EnsurePinnedJar ensures jarPath exists and matches PinnedSHA256, downloading
// from ERYA_TLA2TOOLS_URL (or PinnedURL) when the jar is absent or corrupted.
func EnsurePinnedJar(ctx context.Context, jarPath string, out io.Writer) error {
	if strings.TrimSpace(jarPath) == "" {
		return errors.New("tla2tools: jar path is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	url := strings.TrimSpace(os.Getenv(URLEnvVar))
	if url == "" {
		url = PinnedURL
	}
	return ensureJar(ctx, jarPath, url, PinnedSHA256, out)
}

func ensureJar(ctx context.Context, jarPath, url, expectedSHA string, out io.Writer) error {
	existingSHA, err := fileSHA256(jarPath)
	switch {
	case err == nil && existingSHA == expectedSHA:
		logf(out, "tla2tools.jar already verified (SHA-256 OK)")
		return nil
	case err == nil:
		if removeErr := os.Remove(jarPath); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			return fmt.Errorf("remove corrupted %s: %w", jarPath, removeErr)
		}
		logf(out, "removed corrupted tla2tools.jar (SHA-256 mismatch: "+existingSHA+")")
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("read %s: %w", jarPath, err)
	}

	if err := os.MkdirAll(filepath.Dir(jarPath), dirMode); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(jarPath), err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(jarPath), tempPattern)
	if err != nil {
		return fmt.Errorf("create temp jar: %w", err)
	}
	tmpPath := tmp.Name()
	installed := false
	defer func() {
		_ = tmp.Close()
		if !installed {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := downloadTo(ctx, url, tmp); err != nil {
		return err
	}
	if err := tmp.Chmod(tempFileMode); err != nil {
		return fmt.Errorf("chmod temp jar: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp jar: %w", err)
	}
	downloadedSHA, err := fileSHA256(tmpPath)
	if err != nil {
		return fmt.Errorf("hash temp jar: %w", err)
	}
	if downloadedSHA != expectedSHA {
		return fmt.Errorf("tla2tools.jar SHA-256 mismatch: expected %s, got %s", expectedSHA, downloadedSHA)
	}
	if err := os.Rename(tmpPath, jarPath); err != nil {
		return fmt.Errorf("install %s: %w", jarPath, err)
	}
	installed = true
	logf(out, "tla2tools.jar downloaded and verified (SHA-256 OK)")
	return nil
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func downloadTo(ctx context.Context, url string, dst io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("build request for %s: %w", url, err)
	}
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: downloadTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return fmt.Errorf("download %s: unexpected HTTP status %s", url, resp.Status)
	}
	_, copyErr := io.Copy(dst, resp.Body)
	closeErr := resp.Body.Close()
	if copyErr != nil {
		return fmt.Errorf("write downloaded jar: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close download body: %w", closeErr)
	}
	return nil
}

func logf(out io.Writer, msg string) {
	if out == nil {
		return
	}
	_, _ = fmt.Fprintln(out, "tla2tools: "+msg)
}
