package collab_test

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/protocol"
	_ "modernc.org/sqlite"
)

func TestGrammar_ImplicitSelfRequiresKnownArity(t *testing.T) {
	t.Parallel()
	markdown := "[[claim:mystery(org:a, org:b)]]"
	lookups := []struct {
		name  string
		arity func(string) (int, bool)
	}{
		{name: "nil_lookup", arity: nil},
		{name: "unknown_predicate", arity: func(string) (int, bool) { return 0, false }},
	}
	for _, tc := range lookups {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, diagnostics := collab.ParseWikiMarkdown(markdown, tc.arity)
			if len(got) != 0 || len(diagnostics) != 1 || diagnostics[0].Code != "INVALID_WIKI_SYNTAX" {
				t.Fatalf("parse = %+v, diagnostics = %+v, want one INVALID_WIKI_SYNTAX", got, diagnostics)
			}
		})
	}
	t.Run("known_arity_inserts_self", func(t *testing.T) {
		t.Parallel()
		got, diagnostics := collab.ParseWikiMarkdown("[[claim:partners(org:b)]]", func(string) (int, bool) { return 2, true })
		if len(diagnostics) != 0 || len(got) != 1 {
			t.Fatalf("parse = %+v, diagnostics = %+v", got, diagnostics)
		}
		want := []collab.PrimitiveArg{
			{Kind: collab.PrimitiveArgSelf, Value: "self"},
			{Kind: collab.PrimitiveArgEntity, Value: "org:b"},
		}
		if !slices.Equal(got[0].Args, want) {
			t.Fatalf("args = %+v, want %+v", got[0].Args, want)
		}
	})
}

func TestStore_SQLiteWALAndMemory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	normalPath := filepath.Join(dir, "normal.sqlite")
	normalStore := openStore(t, normalPath)
	if info, err := os.Stat(normalPath); err != nil || info.IsDir() {
		t.Fatalf("configured SQLite path %q was not created exactly: info=%v err=%v", normalPath, info, err)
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
	write(normalStore, "normal version")
	if doc := getDocument(t, normalStore, "org:isolated", 0); doc.ContentMarkdown != "normal version" {
		t.Fatalf("normal document = %q, want normal version", doc.ContentMarkdown)
	}

	raw, err := sql.Open("sqlite", normalPath)
	if err != nil {
		t.Fatalf("open raw sqlite for journal check: %v", err)
	}
	defer func() {
		if err := raw.Close(); err != nil {
			t.Errorf("close raw sqlite: %v", err)
		}
	}()
	var journalMode string
	if err := raw.QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Fatalf("normal file journal_mode = %q, want wal", journalMode)
	}

	memoryStore := openStore(t, ":memory:")
	write(memoryStore, "memory version")
	if doc := getDocument(t, memoryStore, "org:isolated", 0); doc.ContentMarkdown != "memory version" {
		t.Fatalf("memory document = %q, want memory version", doc.ContentMarkdown)
	}
}

func TestGrammar_DiagnosticColumnCountsCharacters(t *testing.T) {
	t.Parallel()
	markdown := "中文 [[entity:person:bad?key]]"
	got, diagnostics := collab.ParseWikiMarkdown(markdown, nil)
	if len(got) != 0 || len(diagnostics) != 1 {
		t.Fatalf("parse = %+v, diagnostics = %+v, want one diagnostic", got, diagnostics)
	}
	if diagnostics[0].Line != 1 || diagnostics[0].Col != 4 {
		t.Fatalf("diagnostic location = %d:%d, want 1:4", diagnostics[0].Line, diagnostics[0].Col)
	}
}

func TestStore_ReviewCommentStableWikiTarget(t *testing.T) {
	t.Parallel()
	store := openStore(t, filepath.Join(t.TempDir(), "comments.sqlite"))
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:commenter"}
	reviewer := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:reviewer"}
	oldTarget := collab.CommentTarget{Kind: collab.CommentTargetWikiProposal, ID: "pr:wiki-move", SpacePath: "/old"}
	newTarget := collab.CommentTarget{Kind: collab.CommentTargetWikiProposal, ID: "pr:wiki-move", SpacePath: "/new"}
	createdAt := time.Date(2026, time.December, 23, 10, 0, 0, 0, time.UTC)

	first, err := store.CreateReviewComment(t.Context(), collab.ReviewComment{
		SpacePath: "/old", TargetKind: oldTarget.Kind, TargetID: oldTarget.ID,
		AnchorRef: "entity", Body: "first", AuthorPrincipal: author, CreatedAt: createdAt,
	})
	if err != nil || first.CommentID == "" {
		t.Fatalf("create root comment = %+v, %v", first, err)
	}
	reply, err := store.CreateReviewComment(t.Context(), collab.ReviewComment{
		SpacePath: "/new", TargetKind: newTarget.Kind, TargetID: newTarget.ID,
		ParentCommentID: first.CommentID, Body: "reply", AuthorPrincipal: author, CreatedAt: createdAt.Add(time.Second),
	})
	if err != nil || reply.CommentID == "" {
		t.Fatalf("create reply after move = %+v, %v", reply, err)
	}
	listed, err := store.ListReviewComments(t.Context(), newTarget)
	if err != nil || len(listed) != 2 {
		t.Fatalf("list comments after move = %+v, %v, want 2", listed, err)
	}
	if listed[0].CommentID != first.CommentID || listed[1].CommentID != reply.CommentID {
		t.Fatalf("comment order = %+v", listed)
	}
	unresolved, err := store.CountUnresolvedReviewComments(t.Context(), newTarget)
	if err != nil || unresolved != 2 {
		t.Fatalf("unresolved count after move = %d, %v, want 2", unresolved, err)
	}
	resolved, err := store.SetReviewCommentResolved(t.Context(), newTarget, first.CommentID, true, reviewer)
	if err != nil || !resolved.Resolved || resolved.ResolvedBy == nil || *resolved.ResolvedBy != reviewer {
		t.Fatalf("resolve after move = %+v, %v", resolved, err)
	}
	unresolved, err = store.CountUnresolvedReviewComments(t.Context(), newTarget)
	if err != nil || unresolved != 1 {
		t.Fatalf("unresolved count after resolve = %d, %v, want 1", unresolved, err)
	}

	wrongWikiTarget := collab.CommentTarget{Kind: collab.CommentTargetWikiProposal, ID: "pr:other", SpacePath: "/new"}
	if _, err := store.CreateReviewComment(t.Context(), collab.ReviewComment{
		SpacePath: "/new", TargetKind: wrongWikiTarget.Kind, TargetID: wrongWikiTarget.ID,
		ParentCommentID: first.CommentID, Body: "cross-thread", AuthorPrincipal: author,
	}); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("cross-thread reply error = %v, want ErrNotFound", err)
	}
	if _, err := store.SetReviewCommentResolved(t.Context(), wrongWikiTarget, first.CommentID, false, reviewer); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("wrong-target resolve error = %v, want ErrNotFound", err)
	}

	spaceA := collab.CommentTarget{Kind: collab.CommentTargetSpacePending, ID: "pending:1", SpacePath: "/space-a"}
	spaceB := collab.CommentTarget{Kind: collab.CommentTargetSpacePending, ID: "pending:1", SpacePath: "/space-b"}
	pendingComment, err := store.CreateReviewComment(t.Context(), collab.ReviewComment{
		SpacePath: spaceA.SpacePath, TargetKind: spaceA.Kind, TargetID: spaceA.ID,
		Body: "space pending", AuthorPrincipal: author,
	})
	if err != nil {
		t.Fatalf("create space pending comment: %v", err)
	}
	if listed, err := store.ListReviewComments(t.Context(), spaceB); err != nil || len(listed) != 0 {
		t.Fatalf("space pending threads leaked across spaces: %+v, %v", listed, err)
	}
	if _, err := store.CreateReviewComment(t.Context(), collab.ReviewComment{
		SpacePath: spaceB.SpacePath, TargetKind: spaceB.Kind, TargetID: spaceB.ID,
		ParentCommentID: pendingComment.CommentID, Body: "cross-space reply", AuthorPrincipal: author,
	}); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("cross-space parent error = %v, want ErrNotFound", err)
	}
	if _, err := store.SetReviewCommentResolved(t.Context(), spaceB, pendingComment.CommentID, true, reviewer); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("cross-space resolve error = %v, want ErrNotFound", err)
	}
}

func TestStore_ReviewCommentResolveResultIsAtomic(t *testing.T) {
	t.Parallel()
	store := openStore(t, filepath.Join(t.TempDir(), "resolve.sqlite"))
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:commenter"}
	reviewer := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:reviewer"}
	target := collab.CommentTarget{Kind: collab.CommentTargetWikiProposal, ID: "pr:resolve-race", SpacePath: "/space"}
	comment, err := store.CreateReviewComment(t.Context(), collab.ReviewComment{
		SpacePath: target.SpacePath, TargetKind: target.Kind, TargetID: target.ID,
		Body: "race", AuthorPrincipal: author,
	})
	if err != nil {
		t.Fatalf("create comment: %v", err)
	}

	var wg sync.WaitGroup
	for _, desired := range []bool{true, false} {
		wg.Add(1)
		go func(resolved bool) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				got, err := store.SetReviewCommentResolved(t.Context(), target, comment.CommentID, resolved, reviewer)
				if err != nil {
					t.Errorf("resolve to %t: %v", resolved, err)
					return
				}
				if got.Resolved != resolved {
					t.Errorf("resolve to %t returned resolved=%t", resolved, got.Resolved)
					return
				}
				if !resolved && got.ResolvedBy != nil {
					t.Errorf("reopen retained resolved_by=%+v", got.ResolvedBy)
					return
				}
			}
		}(desired)
	}
	wg.Wait()
}

func TestStore_ProposalTimeOrderingWithLimit(t *testing.T) {
	t.Parallel()
	store := openStore(t, filepath.Join(t.TempDir(), "ordering.sqlite"))
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:author"}
	base := time.Date(2026, time.December, 23, 10, 0, 0, 0, time.UTC)
	for _, proposal := range []collab.WikiProposal{
		{ProposalID: "pr:fraction", EntityID: "ent:ordering", BaseVersion: 1, Status: collab.ProposalPending,
			AuthorPrincipal: author, CreatedAt: base.Add(100 * time.Millisecond)},
		{ProposalID: "pr:exact", EntityID: "ent:ordering", BaseVersion: 1, Status: collab.ProposalPending,
			AuthorPrincipal: author, CreatedAt: base},
		{ProposalID: "pr:next-second", EntityID: "ent:ordering", BaseVersion: 1, Status: collab.ProposalPending,
			AuthorPrincipal: author, CreatedAt: base.Add(time.Second)},
	} {
		if _, err := store.CreateWikiProposal(t.Context(), proposal); err != nil {
			t.Fatalf("create proposal %q: %v", proposal.ProposalID, err)
		}
	}
	filter := collab.WikiProposalFilter{EntityIDs: []string{"ent:ordering"}, Limit: 1}
	listed, err := store.ListWikiProposals(t.Context(), filter)
	if err != nil || len(listed) != 1 || listed[0].ProposalID != "pr:exact" {
		t.Fatalf("limited proposal list = %+v, %v, want pr:exact first", listed, err)
	}
	filter.Limit = 3
	listed, err = store.ListWikiProposals(t.Context(), filter)
	if err != nil || len(listed) != 3 {
		t.Fatalf("full proposal list = %+v, %v", listed, err)
	}
	wantOrder := []string{"pr:exact", "pr:fraction", "pr:next-second"}
	for i, want := range wantOrder {
		if listed[i].ProposalID != want {
			t.Fatalf("proposal order = %+v, want %v", listed, wantOrder)
		}
	}
}
