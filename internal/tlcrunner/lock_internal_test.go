package tlcrunner

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWriteProofLock_NewLockUsesSharedReadableMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits are not represented on Windows")
	}
	path := filepath.Join(t.TempDir(), "nested", "proofs.lock.json")
	lock := &ProofLock{
		Proofs: map[string]ProofEntry{
			"WorkerTicket": {SpecName: "WorkerTicket", SHA256: "abc", VerifiedAtUTC: "2026-12-19T00:00:00Z"},
		},
	}
	if err := writeProofLock(path, lock); err != nil {
		t.Fatalf("writeProofLock new lock: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat new lock: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("new lock mode = %04o, want shared readable 0644", got)
	}
	if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary lock file must be renamed away: %v", err)
	}
}

func TestWriteProofLock_PreservesExistingReadablePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits are not represented on Windows")
	}
	for _, mode := range []os.FileMode{0o600, 0o640, 0o644} {
		t.Run(mode.String(), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "proofs.lock.json")
			initial := []byte(`{"version":1,"proofs":{}}` + "\n")
			if err := os.WriteFile(path, initial, 0o600); err != nil {
				t.Fatalf("prepare existing lock: %v", err)
			}
			if err := os.Chmod(path, mode); err != nil {
				t.Fatalf("set existing lock mode: %v", err)
			}
			lock := &ProofLock{
				Proofs: map[string]ProofEntry{
					"WorkerTicket": {SpecName: "WorkerTicket", SHA256: "abc", VerifiedAtUTC: "2026-12-19T00:00:00Z"},
				},
			}
			if err := writeProofLock(path, lock); err != nil {
				t.Fatalf("writeProofLock replacement: %v", err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("stat replaced lock: %v", err)
			}
			if got := info.Mode().Perm(); got != mode {
				t.Fatalf("replaced lock mode = %04o, want preserved %04o", got, mode)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read replaced lock: %v", err)
			}
			var parsed ProofLock
			if err := json.Unmarshal(raw, &parsed); err != nil {
				t.Fatalf("parse replaced lock: %v", err)
			}
			if _, ok := parsed.Proofs["WorkerTicket"]; !ok {
				t.Fatalf("replaced lock missing updated entry: %s", raw)
			}
			if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("temporary lock file must be renamed away: %v", err)
			}
		})
	}
}

func TestWriteProofLock_UpdatesPortable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proofs.lock.json")
	for i, sha := range []string{"first", "second"} {
		lock := &ProofLock{
			Proofs: map[string]ProofEntry{
				"WorkerTicket": {SpecName: "WorkerTicket", SHA256: sha, VerifiedAtUTC: "2026-12-19T00:00:00Z"},
			},
		}
		if err := writeProofLock(path, lock); err != nil {
			t.Fatalf("writeProofLock pass %d: %v", i, err)
		}
		read, exists, err := readProofLock(path)
		if err != nil {
			t.Fatalf("readProofLock pass %d: %v", i, err)
		}
		if !exists || read.Proofs["WorkerTicket"].SHA256 != sha {
			t.Fatalf("pass %d lock = %+v exists=%t, want sha %q", i, read, exists, sha)
		}
	}
}

func TestWriteProofLockTemp_IsPrivateBeforePublish(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits are not represented on Windows")
	}
	path := filepath.Join(t.TempDir(), "proofs.lock.json.tmp")
	if err := writeProofLockTemp(path, []byte(`{"version":1}`)); err != nil {
		t.Fatalf("writeProofLockTemp: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat private temp lock: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("temp lock mode = %04o, want private 0600", got)
	}
}

func TestUpdateProofLock_PreservesSharedReadableMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits are not represented on Windows")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o775); err != nil {
		t.Fatalf("set shared dir mode: %v", err)
	}
	path := filepath.Join(dir, "proofs.lock.json")
	if err := writeProofLock(path, &ProofLock{Proofs: map[string]ProofEntry{}}); err != nil {
		t.Fatalf("create shared lock: %v", err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatalf("set existing shared lock mode: %v", err)
	}
	if err := updateProofLock(path, ProofEntry{
		SpecName:      "WorkerTicket",
		SHA256:        "updated",
		VerifiedAtUTC: "2026-12-19T00:00:00Z",
	}); err != nil {
		t.Fatalf("updateProofLock: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat updated lock: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o640 {
		t.Fatalf("updated shared lock mode = %04o, want preserved 0640", got)
	}
	lock, exists, err := readProofLock(path)
	if err != nil {
		t.Fatalf("read updated shared lock after update: %v", err)
	}
	if !exists || lock.Proofs["WorkerTicket"].SHA256 != "updated" {
		t.Fatalf("updated lock = %+v exists=%t, want updated entry", lock, exists)
	}
}
