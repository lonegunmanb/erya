package cli

import (
	"crypto/sha256"
	"encoding/binary"
	"path/filepath"
)

// backendGenerationForStore derives a durable generation for the actor backend
// stored under stateDir. Replacing the backend database changes its file
// identity, invalidating any persisted observation projection.
func backendGenerationForStore(store, stateDir string) uint64 {
	if store == "postgresql" || stateDir == "" {
		return 1
	}
	identity, ok := stateDBIdentity(filepath.Join(stateDir, "erya-state.db"))
	if !ok {
		return 1
	}
	sum := sha256.Sum256([]byte(identity))
	generation := binary.BigEndian.Uint64(sum[:8])
	if generation == 0 {
		generation = 1
	}
	return generation
}
