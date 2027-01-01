package auth

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// ServerTokenFilename is the persisted server bearer token filename.
	ServerTokenFilename = "server.token"
	// ServerTokenBytes is the cryptographic entropy used for a generated token.
	ServerTokenBytes = 32
)

var persistedServerTokenMu sync.Mutex

// EnsurePersistedServerToken returns the persisted server bearer token from
// <stateDir>/server.token, creating it with 0600 permissions when absent or
// empty. The token is never logged or placed in the process environment.
func EnsurePersistedServerToken(stateDir string) (token string, created bool, tokenPath string, err error) {
	stateDir = strings.TrimSpace(stateDir)
	if stateDir == "" {
		return "", false, "", errors.New("state-dir must not be empty")
	}
	tokenPath = filepath.Join(stateDir, ServerTokenFilename)
	persistedServerTokenMu.Lock()
	defer persistedServerTokenMu.Unlock()

	existing, present, readErr := ReadServerTokenFile(tokenPath)
	if readErr != nil {
		return "", false, tokenPath, readErr
	}
	if present && existing != "" {
		return existing, false, tokenPath, nil
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return "", false, tokenPath, fmt.Errorf("create state directory: %w", err)
	}
	raw := make([]byte, ServerTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", false, tokenPath, fmt.Errorf("generate server token: %w", err)
	}
	token = hex.EncodeToString(raw)
	if err := writeServerTokenAtomic(tokenPath, token); err != nil {
		return "", false, tokenPath, err
	}
	return token, true, tokenPath, nil
}

// ReadPersistedServerToken reads <stateDir>/server.token without creating it.
func ReadPersistedServerToken(stateDir string) (token string, present bool, tokenPath string, err error) {
	stateDir = strings.TrimSpace(stateDir)
	if stateDir == "" {
		return "", false, "", errors.New("state-dir must not be empty")
	}
	tokenPath = filepath.Join(stateDir, ServerTokenFilename)
	token, present, err = ReadServerTokenFile(tokenPath)
	return token, present, tokenPath, err
}

// ReadServerTokenFile reads and validates a persisted server token file.
func ReadServerTokenFile(tokenPath string) (string, bool, error) {
	raw, err := os.ReadFile(tokenPath) //nolint:gosec // G304: path is derived from the trusted state-dir configuration.
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read server token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", true, nil
	}
	if err := ValidateToken(token); err != nil {
		return "", true, fmt.Errorf("invalid persisted server token: %w", err)
	}
	return token, true, nil
}

// ValidateToken rejects token values that cannot round-trip safely through an
// HTTP header without changing representation.
func ValidateToken(token string) error {
	for i := 0; i < len(token); i++ {
		b := token[i]
		if b < 0x20 || b == 0x7f {
			return errors.New("token contains invalid control characters")
		}
	}
	if token != "" && strings.Trim(token, " \t") != token {
		return errors.New("token must not contain leading or trailing whitespace")
	}
	return nil
}

func writeServerTokenAtomic(tokenPath, token string) error {
	dir := filepath.Dir(tokenPath)
	tmp, err := os.CreateTemp(dir, ".server.token-*")
	if err != nil {
		return fmt.Errorf("create server token temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("set server token permissions: %w", err)
	}
	if _, err := tmp.WriteString(token); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write server token: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync server token: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close server token: %w", err)
	}
	if err := os.Rename(tmpName, tokenPath); err != nil {
		return fmt.Errorf("persist server token: %w", err)
	}
	return nil
}
