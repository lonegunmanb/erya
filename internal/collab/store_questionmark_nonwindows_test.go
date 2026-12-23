//go:build !windows

package collab_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func TestStore_SQLiteQuestionMarkPathIsolation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pathA := filepath.Join(dir, "fallback?archive.sqlite")
	pathB := filepath.Join(dir, "fallback?other.sqlite")
	storeA := openStore(t, pathA)
	storeB := openStore(t, pathB)

	for _, path := range []string{pathA, pathB} {
		if info, err := os.Stat(path); err != nil || info.IsDir() {
			t.Fatalf("configured SQLite path %q was not created exactly: info=%v err=%v", path, info, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "fallback")); !os.IsNotExist(err) {
		t.Fatalf("literal question mark aliased to fallback database: err=%v", err)
	}

	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:isolation"}
	write := func(store collab.Store, content string) {
		t.Helper()
		doc := collab.WikiDocument{
			EntityID: "org:isolated", ContentMarkdown: content, AuthorPrincipal: author,
			Summary: "isolated", CreatedAt: time.Date(2026, time.December, 23, 10, 0, 0, 0, time.UTC),
		}
		if _, err := store.PutWikiDocument(t.Context(), 0, doc); err != nil {
			t.Fatalf("put isolated document: %v", err)
		}
	}
	write(storeA, "archive version")
	write(storeB, "other version")
	if doc := getDocument(t, storeA, "org:isolated", 0); doc.ContentMarkdown != "archive version" {
		t.Fatalf("store A document = %q, want archive version", doc.ContentMarkdown)
	}
	if doc := getDocument(t, storeB, "org:isolated", 0); doc.ContentMarkdown != "other version" {
		t.Fatalf("store B document = %q, want other version", doc.ContentMarkdown)
	}
}
