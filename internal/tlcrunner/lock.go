package tlcrunner

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const (
	fingerprintVersionTag = "erya-tlc-v1"
	proofLockVersion      = 1
)

// ProofEntry records the locked fingerprint and state counts for one TLA+ spec.
type ProofEntry struct {
	SpecName        string `json:"spec_name"`
	SHA256          string `json:"sha256"`
	StatesGenerated int64  `json:"states_generated,omitempty"`
	DistinctStates  int64  `json:"distinct_states,omitempty"`
	VerifiedAtUTC   string `json:"verified_at_utc"`
}

// ProofLock is the on-disk proofs.lock.json document.
type ProofLock struct {
	Version int                   `json:"version"`
	Proofs  map[string]ProofEntry `json:"proofs"`
}

var proofLockMu sync.Mutex

// ComputeFingerprint computes a deterministic SHA-256 fingerprint with LF
// normalization for both the TLA+ module and its TLC configuration.
func ComputeFingerprint(tlaBytes, cfgBytes []byte, jarSHA256 string) string {
	normTLA := normalizeLF(tlaBytes)
	normCFG := normalizeLF(cfgBytes)

	h := sha256.New()
	_, _ = h.Write([]byte(fingerprintVersionTag + "\n"))
	_, _ = h.Write([]byte(jarSHA256))
	_, _ = h.Write([]byte("\n---TLA---\n"))
	_, _ = h.Write(normTLA)
	_, _ = h.Write([]byte("\n---CFG---\n"))
	_, _ = h.Write(normCFG)
	return hex.EncodeToString(h.Sum(nil))
}

func normalizeLF(data []byte) []byte {
	return bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
}

func readProofLock(path string) (*ProofLock, bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &ProofLock{Version: proofLockVersion, Proofs: map[string]ProofEntry{}}, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read proofs lock %s: %w", path, err)
	}

	var lock ProofLock
	if err := json.Unmarshal(raw, &lock); err != nil {
		return nil, true, fmt.Errorf("parse proofs lock %s: %w", path, err)
	}
	if lock.Version != proofLockVersion {
		return nil, true, fmt.Errorf("unsupported proofs lock version %d in %s (want %d)", lock.Version, path, proofLockVersion)
	}
	if lock.Proofs == nil {
		lock.Proofs = map[string]ProofEntry{}
	}
	return &lock, true, nil
}

func writeProofLock(path string, lock *ProofLock) error {
	if lock.Version == 0 {
		lock.Version = proofLockVersion
	}
	if lock.Proofs == nil {
		lock.Proofs = map[string]ProofEntry{}
	}

	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return fmt.Errorf("encode proofs lock %s: %w", path, err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create proofs lock directory %s: %w", dir, err)
	}
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		return fmt.Errorf("write proofs lock temp %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replace proofs lock %s: %w", path, err)
	}
	return nil
}

func lookupLockHit(path, specName, fingerprint string) (*ProofEntry, error) {
	proofLockMu.Lock()
	defer proofLockMu.Unlock()

	lock, _, err := readProofLock(path)
	if err != nil {
		return nil, err
	}
	entry, ok := lock.Proofs[specName]
	if !ok || entry.SHA256 != fingerprint {
		return nil, nil
	}
	copied := entry
	return &copied, nil
}

func updateProofLock(path string, entry ProofEntry) error {
	proofLockMu.Lock()
	defer proofLockMu.Unlock()

	lock, _, err := readProofLock(path)
	if err != nil {
		return err
	}
	lock.Version = proofLockVersion
	lock.Proofs[entry.SpecName] = entry
	return writeProofLock(path, lock)
}
