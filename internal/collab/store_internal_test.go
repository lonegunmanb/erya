package collab

import (
	"net/url"
	"strings"
	"testing"
)

func TestSQLiteFileURI_WindowsDriveHasEmptyAuthority(t *testing.T) {
	t.Parallel()
	const want = "file:///C:/Users/test/state/collab.sqlite"
	got := sqliteFileURI("C:/Users/test/state/collab.sqlite")
	if got != want {
		t.Fatalf("sqliteFileURI = %q, want %q", got, want)
	}
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatalf("parse file URI: %v", err)
	}
	if parsed.Host != "" || parsed.Opaque != "" {
		t.Fatalf("drive letter became URI authority: host=%q opaque=%q", parsed.Host, parsed.Opaque)
	}
	if parsed.Path != "/C:/Users/test/state/collab.sqlite" {
		t.Fatalf("file URI path = %q, want /C:/Users/test/state/collab.sqlite", parsed.Path)
	}
}

func TestSQLiteCollabDSN_EncodesLiteralQuestionMark(t *testing.T) {
	t.Parallel()
	dsn := sqliteCollabDSN("fallback?archive.sqlite")
	if !strings.HasPrefix(dsn, "file:///") {
		t.Fatalf("dsn = %q, want file:/// URI", dsn)
	}
	if !strings.Contains(dsn, "fallback%3Farchive.sqlite?") {
		t.Fatalf("dsn = %q, literal question mark was not encoded before query", dsn)
	}
	if mem := sqliteCollabDSN(":memory:"); !strings.HasPrefix(mem, "file::memory:?") {
		t.Fatalf("memory dsn = %q, want file::memory: URI", mem)
	}
}
