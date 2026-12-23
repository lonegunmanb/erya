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
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	getter "github.com/hashicorp/go-getter/v2"
)

const (
	// PinnedURL is the official TLA+ v1.7.1 tools jar release used by erya.
	PinnedURL = "https://github.com/tlaplus/tlaplus/releases/download/v1.7.1/tla2tools.jar"
	// PinnedSHA256 is the SHA-256 digest of the pinned tla2tools.jar.
	PinnedSHA256 = "d532ba31aafe17afba1130f92410d9257454ff7393d1eb2fe032f0c07f352da5"
	// URLEnvVar optionally overrides the download URL for mirrors or tests.
	// The pinned SHA-256 is always enforced regardless of the URL source.
	URLEnvVar = "ERYA_TLA2TOOLS_URL"
	// PathEnvVar optionally points to a pre-baked pinned tla2tools.jar (for
	// example `/usr/local/share/tla/tla2tools.jar` in a sandbox image). When
	// set and SHA-256 verified, ResolveJarPath returns it so callers never need
	// to write into a read-only checkout.
	PathEnvVar = "TLA2TOOLS_JAR"

	downloadTimeout = 2 * time.Minute
	tempPattern     = "tla2tools-*.tmp"
	tempFileMode    = 0o600
	publishedMode   = 0o644
	dirMode         = 0o750
	// metadataSource is a synthetic go-getter source that carries only the
	// pinned checksum metadata; the literal configured HTTP locator is applied
	// to the request by locatorGetter immediately before HttpGetter runs.
	metadataSource = "https://erya-tla2tools.invalid/tla2tools.jar"
)

// ResolveJarPath returns the TLA2TOOLS_JAR environment override when set (for
// example a pre-baked read-only jar in a sandbox image), otherwise fallback.
func ResolveJarPath(fallback string) string {
	if env := strings.TrimSpace(os.Getenv(PathEnvVar)); env != "" {
		return env
	}
	return fallback
}

// Ensure ensures jarPath exists and matches PinnedSHA256, downloading from
// ERYA_TLA2TOOLS_URL (or PinnedURL) via go-getter when the jar is absent or
// corrupted.
func Ensure(ctx context.Context, jarPath string, out io.Writer) error {
	if strings.TrimSpace(jarPath) == "" {
		return errors.New("tla2tools: jar path is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	downloadURL := strings.TrimSpace(os.Getenv(URLEnvVar))
	if downloadURL == "" {
		downloadURL = PinnedURL
	}
	return ensureJar(ctx, jarPath, downloadURL, PinnedSHA256, out)
}

// EnsurePinnedJar is a backward-compatible alias for Ensure.
func EnsurePinnedJar(ctx context.Context, jarPath string, out io.Writer) error {
	return Ensure(ctx, jarPath, out)
}

func ensureJar(ctx context.Context, jarPath, downloadURL, expectedSHA string, out io.Writer) error {
	existingSHA, err := fileSHA256(jarPath)
	switch {
	case err == nil && existingSHA == expectedSHA:
		// A digest-verified jar is already usable by the caller for local Java
		// and proof-cache hits. Never chmod an existing inode: it may be shared
		// group-readable, owned by another user, or on a read-only mount.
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

	tmpPath, cleanup, err := tempJarPath(filepath.Dir(jarPath))
	if err != nil {
		return err
	}
	defer cleanup()

	if err := fetchJar(ctx, downloadURL, tmpPath, expectedSHA); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, tempFileMode); err != nil {
		return fmt.Errorf("chmod temp jar: %w", err)
	}
	if err := verifyFileSHA256(tmpPath, expectedSHA); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, jarPath); err != nil {
		return fmt.Errorf("install %s: %w", jarPath, err)
	}
	if err := publishJar(jarPath); err != nil {
		_ = os.Remove(jarPath)
		return err
	}
	logf(out, "tla2tools.jar downloaded and verified (SHA-256 OK)")
	return nil
}

// publishJar gives a freshly downloaded, verified pinned jar readable
// permissions for bind-mount container runtimes that may execute Java under a
// different host UID. Only newly installed jars are published here; existing
// verified jars are never chmodded.
func publishJar(jarPath string) error {
	//nolint:gosec // G302: freshly downloaded pinned TLC jar must be readable across container UID boundaries; download staging remains 0600.
	if err := os.Chmod(jarPath, publishedMode); err != nil {
		return fmt.Errorf("publish %s: %w", jarPath, err)
	}
	return nil
}

func tempJarPath(dir string) (string, func(), error) {
	tmp, err := os.CreateTemp(dir, tempPattern)
	if err != nil {
		return "", nil, fmt.Errorf("create temp jar: %w", err)
	}
	tmpPath := tmp.Name()
	if closeErr := tmp.Close(); closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", nil, fmt.Errorf("close temp jar: %w", closeErr)
	}
	return tmpPath, func() { _ = os.Remove(tmpPath) }, nil
}

func fetchJar(ctx context.Context, rawURL, dst, expectedSHA string) error {
	locator, err := parseDownloadURL(rawURL)
	if err != nil {
		return err
	}
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment}
	defer transport.CloseIdleConnections()
	httpGetter := &getter.HttpGetter{
		Client:                &http.Client{Transport: transport, Timeout: downloadTimeout},
		DoNotCheckHeadFirst:   true,
		ReadTimeout:           downloadTimeout,
		XTerraformGetDisabled: true,
	}
	getterImpl := &locatorGetter{HttpGetter: httpGetter, locator: locator}
	client := &getter.Client{
		Decompressors: map[string]getter.Decompressor{},
		Getters:       []getter.Getter{getterImpl},
	}
	if _, err := client.Get(ctx, &getter.Request{
		Src:     checksumMetadataSource(expectedSHA),
		Dst:     dst,
		GetMode: getter.ModeFile,
	}); err != nil {
		return wrapFetchError(rawURL, expectedSHA, err)
	}
	return nil
}

// locatorGetter keeps go-getter's source metadata (the pinned checksum)
// separate from the literal configured HTTP locator. Swapping the parsed URL
// in place preserves reserved query keys, double slashes, and archive-like
// filename suffixes that go-getter would otherwise interpret as magic source
// syntax.
type locatorGetter struct {
	*getter.HttpGetter
	locator *url.URL
}

func (g *locatorGetter) Get(ctx context.Context, req *getter.Request) error {
	if err := g.useLiteralLocator(req); err != nil {
		return err
	}
	return g.HttpGetter.Get(ctx, req)
}

func (g *locatorGetter) GetFile(ctx context.Context, req *getter.Request) error {
	if err := g.useLiteralLocator(req); err != nil {
		return err
	}
	return g.HttpGetter.GetFile(ctx, req)
}

func (g *locatorGetter) useLiteralLocator(req *getter.Request) error {
	target := req.URL()
	if target == nil {
		return errors.New("tla2tools: go-getter request has no URL")
	}
	*target = *g.locator
	return nil
}

func parseDownloadURL(rawURL string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, errors.New("tla2tools: download URL is required")
	}
	locator, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("tla2tools: parse download URL %q: %w", trimmed, err)
	}
	if locator.Scheme != "http" && locator.Scheme != "https" {
		return nil, fmt.Errorf("tla2tools: download URL %q must use http or https", trimmed)
	}
	if locator.Host == "" {
		return nil, fmt.Errorf("tla2tools: download URL %q is missing a host", trimmed)
	}
	return locator, nil
}

func checksumMetadataSource(expectedSHA string) string {
	return metadataSource + "?checksum=sha256:" + expectedSHA
}

func wrapFetchError(rawURL, expectedSHA string, err error) error {
	var checksumErr *getter.ChecksumError
	if errors.As(err, &checksumErr) {
		return fmt.Errorf("tla2tools.jar SHA-256 mismatch: expected %s, got %s",
			expectedSHA, hex.EncodeToString(checksumErr.Actual))
	}
	return fmt.Errorf("download %s: %w", rawURL, err)
}

func verifyFileSHA256(path, expectedSHA string) error {
	actualSHA, err := fileSHA256(path)
	if err != nil {
		return fmt.Errorf("hash temp jar: %w", err)
	}
	if actualSHA != expectedSHA {
		return fmt.Errorf("tla2tools.jar SHA-256 mismatch: expected %s, got %s", expectedSHA, actualSHA)
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	//nolint:gosec // G304: path is the caller-supplied jar path or an internally created temp file always hash-verified.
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

func logf(out io.Writer, msg string) {
	if out == nil {
		return
	}
	_, _ = fmt.Fprintln(out, "tla2tools: "+msg)
}
