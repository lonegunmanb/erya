//go:build unix

package blob

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func lockStoreDir(stateDir string) (func(), error) {
	path := filepath.Join(stateDir, "blobmeta.lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // lock file lives inside the managed store directory
	if err != nil {
		return nil, fmt.Errorf("blob: open store lock: %w", err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("blob: secure store lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, errStoreAlreadyOpen
		}
		return nil, fmt.Errorf("blob: lock store dir: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}, nil
}
