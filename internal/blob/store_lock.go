package blob

import (
	"errors"
	"path/filepath"
	"sync"
)

var errStoreAlreadyOpen = errors.New("blob: store already open for state dir")

var openStoreDirs = struct {
	mu sync.Mutex
	m  map[string]struct{}
}{m: make(map[string]struct{})}

func acquireStoreLock(stateDir string) (func(), error) {
	key := filepath.Clean(stateDir)
	if abs, err := filepath.Abs(key); err == nil {
		key = abs
	}
	openStoreDirs.mu.Lock()
	if _, exists := openStoreDirs.m[key]; exists {
		openStoreDirs.mu.Unlock()
		return nil, errStoreAlreadyOpen
	}
	openStoreDirs.m[key] = struct{}{}
	openStoreDirs.mu.Unlock()
	releaseOS, err := lockStoreDir(stateDir)
	if err != nil {
		openStoreDirs.mu.Lock()
		delete(openStoreDirs.m, key)
		openStoreDirs.mu.Unlock()
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			if releaseOS != nil {
				releaseOS()
			}
			openStoreDirs.mu.Lock()
			delete(openStoreDirs.m, key)
			openStoreDirs.mu.Unlock()
		})
	}, nil
}
