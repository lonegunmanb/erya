package server

import (
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/protocol"
)

func TestSessionManager_IssuePrunesExpiredEntries(t *testing.T) {
	t.Parallel()
	manager := newSessionManager(time.Hour)
	principal := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
	first, _, err := manager.issue(principal)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		manager.mu.Lock()
		defer manager.mu.Unlock()
		for token, entry := range manager.sessions {
			entry.expiresAt = time.Now().Add(-time.Second)
			manager.sessions[token] = entry
		}
	}()
	second, _, err := manager.issue(principal)
	if err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if _, exists := manager.sessions[first]; exists {
		t.Fatal("expired session survived new issuance")
	}
	if _, exists := manager.sessions[second]; !exists {
		t.Fatal("new session was not stored")
	}
	if len(manager.sessions) != 1 {
		t.Fatalf("session map size = %d, want 1", len(manager.sessions))
	}
}
