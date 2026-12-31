package collab

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/protocol"
	_ "modernc.org/sqlite"
)

func openSlice040Store(t *testing.T, path string) Store {
	t.Helper()
	store, err := OpenSQLiteStore(t.Context(), path)
	if err != nil {
		t.Fatalf("open SQLite store: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close SQLite store: %v", err)
		}
	})
	return store
}

func getSlice040Document(t *testing.T, store Store, entityID string, version uint64) WikiDocument {
	t.Helper()
	doc, err := store.GetWikiDocument(t.Context(), entityID, version)
	if err != nil || doc.EntityID != entityID {
		t.Fatalf("get document %s version %d = %+v, %v", entityID, version, doc, err)
	}
	return doc
}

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
			got, diagnostics := ParseWikiMarkdown(markdown, tc.arity)
			if len(got) != 0 || len(diagnostics) != 1 || diagnostics[0].Code != "INVALID_WIKI_SYNTAX" {
				t.Fatalf("parse = %+v, diagnostics = %+v, want one INVALID_WIKI_SYNTAX", got, diagnostics)
			}
		})
	}
	t.Run("known_arity_inserts_self", func(t *testing.T) {
		t.Parallel()
		got, diagnostics := ParseWikiMarkdown("[[claim:partners(org:b)]]", func(string) (int, bool) { return 2, true })
		if len(diagnostics) != 0 || len(got) != 1 {
			t.Fatalf("parse = %+v, diagnostics = %+v", got, diagnostics)
		}
		want := []PrimitiveArg{
			{Kind: PrimitiveArgSelf, Value: "self"},
			{Kind: PrimitiveArgEntity, Value: "org:b"},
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
	normalStore := openSlice040Store(t, normalPath)
	if info, err := os.Stat(normalPath); err != nil || info.IsDir() {
		t.Fatalf("configured SQLite path %q was not created exactly: info=%v err=%v", normalPath, info, err)
	}

	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:isolation"}
	write := func(store Store, content string) {
		t.Helper()
		doc := WikiDocument{
			EntityID: "org:isolated", ContentMarkdown: content, AuthorPrincipal: author,
			Summary: "isolated", CreatedAt: time.Date(2026, time.December, 23, 10, 0, 0, 0, time.UTC),
		}
		if _, err := store.PutWikiDocument(t.Context(), 0, doc); err != nil {
			t.Fatalf("put isolated document: %v", err)
		}
	}
	write(normalStore, "normal version")
	if doc := getSlice040Document(t, normalStore, "org:isolated", 0); doc.ContentMarkdown != "normal version" {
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

	memoryStore := openSlice040Store(t, ":memory:")
	write(memoryStore, "memory version")
	if doc := getSlice040Document(t, memoryStore, "org:isolated", 0); doc.ContentMarkdown != "memory version" {
		t.Fatalf("memory document = %q, want memory version", doc.ContentMarkdown)
	}
}

func TestGrammar_DiagnosticColumnCountsCharacters(t *testing.T) {
	t.Parallel()
	markdown := "中文 [[entity:person:bad?key]]"
	got, diagnostics := ParseWikiMarkdown(markdown, nil)
	if len(got) != 0 || len(diagnostics) != 1 {
		t.Fatalf("parse = %+v, diagnostics = %+v, want one diagnostic", got, diagnostics)
	}
	if diagnostics[0].Line != 1 || diagnostics[0].Col != 4 {
		t.Fatalf("diagnostic location = %d:%d, want 1:4", diagnostics[0].Line, diagnostics[0].Col)
	}
}

func TestStore_ReviewCommentStableWikiTarget(t *testing.T) {
	t.Parallel()
	store := openSlice040Store(t, filepath.Join(t.TempDir(), "comments.sqlite"))
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:commenter"}
	reviewer := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:reviewer"}
	oldTarget := CommentTarget{Kind: CommentTargetWikiProposal, ID: "pr:wiki-move", SpacePath: "/old"}
	newTarget := CommentTarget{Kind: CommentTargetWikiProposal, ID: "pr:wiki-move", SpacePath: "/new"}
	createdAt := time.Date(2026, time.December, 23, 10, 0, 0, 0, time.UTC)

	first, err := store.CreateReviewComment(t.Context(), ReviewComment{
		SpacePath: "/old", TargetKind: oldTarget.Kind, TargetID: oldTarget.ID,
		AnchorRef: "entity", Body: "first", AuthorPrincipal: author, CreatedAt: createdAt,
	})
	if err != nil || first.CommentID == "" {
		t.Fatalf("create root comment = %+v, %v", first, err)
	}
	reply, err := store.CreateReviewComment(t.Context(), ReviewComment{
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

	wrongWikiTarget := CommentTarget{Kind: CommentTargetWikiProposal, ID: "pr:other", SpacePath: "/new"}
	if _, err := store.CreateReviewComment(t.Context(), ReviewComment{
		SpacePath: "/new", TargetKind: wrongWikiTarget.Kind, TargetID: wrongWikiTarget.ID,
		ParentCommentID: first.CommentID, Body: "cross-thread", AuthorPrincipal: author,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-thread reply error = %v, want ErrNotFound", err)
	}
	if _, err := store.SetReviewCommentResolved(t.Context(), wrongWikiTarget, first.CommentID, false, reviewer); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong-target resolve error = %v, want ErrNotFound", err)
	}

	spaceA := CommentTarget{Kind: CommentTargetSpacePending, ID: "pending:1", SpacePath: "/space-a"}
	spaceB := CommentTarget{Kind: CommentTargetSpacePending, ID: "pending:1", SpacePath: "/space-b"}
	pendingComment, err := store.CreateReviewComment(t.Context(), ReviewComment{
		SpacePath: spaceA.SpacePath, TargetKind: spaceA.Kind, TargetID: spaceA.ID,
		Body: "space pending", AuthorPrincipal: author,
	})
	if err != nil {
		t.Fatalf("create space pending comment: %v", err)
	}
	if listed, err := store.ListReviewComments(t.Context(), spaceB); err != nil || len(listed) != 0 {
		t.Fatalf("space pending threads leaked across spaces: %+v, %v", listed, err)
	}
	if _, err := store.CreateReviewComment(t.Context(), ReviewComment{
		SpacePath: spaceB.SpacePath, TargetKind: spaceB.Kind, TargetID: spaceB.ID,
		ParentCommentID: pendingComment.CommentID, Body: "cross-space reply", AuthorPrincipal: author,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-space parent error = %v, want ErrNotFound", err)
	}
	if _, err := store.SetReviewCommentResolved(t.Context(), spaceB, pendingComment.CommentID, true, reviewer); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-space resolve error = %v, want ErrNotFound", err)
	}
}

const reviewCommentResolveTestRounds = 2

func TestStore_ReviewCommentResolveResultIsAtomic(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "resolve.sqlite")
	seedStore := openSlice040Store(t, dbPath)
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:commenter"}
	reviewer := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:reviewer"}
	target := CommentTarget{Kind: CommentTargetWikiProposal, ID: "pr:resolve-race", SpacePath: "/space"}
	comment, err := seedStore.CreateReviewComment(t.Context(), ReviewComment{
		SpacePath: target.SpacePath, TargetKind: target.Kind, TargetID: target.ID,
		Body: "race", AuthorPrincipal: author,
	})
	if err != nil {
		t.Fatalf("create comment: %v", err)
	}

	committed, release := make(chan struct{}), make(chan struct{})
	var gateOnce sync.Once
	resolver := openGatedSQLiteStore(t, dbPath, &gatedSQLiteHooks{
		AfterCommit: func() {
			gateOnce.Do(func() {
				close(committed)
				<-release
			})
		},
	})
	reopener := openSlice040Store(t, dbPath)

	type resolveOutcome struct {
		comment ReviewComment
		err     error
	}
	resolveDone := make(chan resolveOutcome, 1)
	go func() {
		got, err := resolver.SetReviewCommentResolved(t.Context(), target, comment.CommentID, true, reviewer)
		resolveDone <- resolveOutcome{comment: got, err: err}
	}()
	<-committed

	reopened, err := reopener.SetReviewCommentResolved(t.Context(), target, comment.CommentID, false, reviewer)
	if err != nil {
		t.Fatalf("reopen after resolve commit: %v", err)
	}
	if reopened.Resolved || reopened.ResolvedBy != nil {
		t.Fatalf("reopen response = %+v, want Resolved=false with nil ResolvedBy", reopened)
	}
	close(release)

	resolved := <-resolveDone
	if resolved.err != nil {
		t.Fatalf("resolve at commit gate: %v", resolved.err)
	}
	if !resolved.comment.Resolved || resolved.comment.ResolvedBy == nil || *resolved.comment.ResolvedBy != reviewer {
		t.Fatalf("resolve response = %+v, want Resolved=true with ResolvedBy=%+v", resolved.comment, reviewer)
	}

	thread, err := reopener.ListReviewComments(t.Context(), target)
	if err != nil || len(thread) != 1 {
		t.Fatalf("final thread = %+v, err=%v, want one comment", thread, err)
	}
	if thread[0].Resolved || thread[0].ResolvedBy != nil {
		t.Fatalf("persisted final state = %+v, want reopened with nil ResolvedBy", thread[0])
	}

	runReviewCommentResolveRace(t, reopener, target, comment.CommentID, reviewer, reviewCommentResolveTestRounds)
}

func runReviewCommentResolveRace(tb testing.TB, store Store, target CommentTarget, commentID string, reviewer protocol.CallerPrincipal, rounds int) {
	tb.Helper()
	ctx := tb.Context()
	ready, start := make(chan struct{}, 2), make(chan struct{})
	var wg sync.WaitGroup
	for _, desired := range []bool{true, false} {
		wg.Add(1)
		go func(resolved bool) {
			defer wg.Done()
			ready <- struct{}{}
			<-start
			for i := 0; i < rounds; i++ {
				got, err := store.SetReviewCommentResolved(ctx, target, commentID, resolved, reviewer)
				if err != nil {
					tb.Errorf("resolve to %t: %v", resolved, err)
					return
				}
				if got.Resolved != resolved {
					tb.Errorf("resolve to %t returned resolved=%t", resolved, got.Resolved)
					return
				}
				if !resolved && got.ResolvedBy != nil {
					tb.Errorf("reopen retained resolved_by=%+v", got.ResolvedBy)
					return
				}
			}
		}(desired)
	}
	<-ready
	<-ready
	close(start)
	wg.Wait()
}

// BenchmarkStore_ReviewCommentResolveResultIsAtomic preserves the original
// 40-round concurrent resolve/reopen race check on demand via:
//
//	go test -bench=BenchmarkStore_ReviewCommentResolveResultIsAtomic ./internal/collab
func BenchmarkStore_ReviewCommentResolveResultIsAtomic(b *testing.B) {
	store, err := OpenSQLiteStore(b.Context(), filepath.Join(b.TempDir(), "resolve-race.sqlite"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := store.Close(); err != nil {
			b.Error(err)
		}
	})
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:commenter"}
	reviewer := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:reviewer"}
	target := CommentTarget{Kind: CommentTargetWikiProposal, ID: "pr:resolve-bench-race", SpacePath: "/space"}
	comment, err := store.CreateReviewComment(b.Context(), ReviewComment{
		SpacePath: target.SpacePath, TargetKind: target.Kind, TargetID: target.ID,
		Body: "race", AuthorPrincipal: author,
	})
	if err != nil {
		b.Fatalf("create comment: %v", err)
	}
	b.ReportAllocs()
	for b.Loop() {
		runReviewCommentResolveRace(b, store, target, comment.CommentID, reviewer, 40)
	}
}

func TestStore_ProposalTimeOrderingWithLimit(t *testing.T) {
	t.Parallel()
	store := openSlice040Store(t, filepath.Join(t.TempDir(), "ordering.sqlite"))
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:author"}
	base := time.Date(2026, time.December, 23, 10, 0, 0, 0, time.UTC)
	for _, proposal := range []WikiProposal{
		{ProposalID: "pr:fraction", EntityID: "ent:ordering", BaseVersion: 1, Status: ProposalPending,
			AuthorPrincipal: author, CreatedAt: base.Add(100 * time.Millisecond)},
		{ProposalID: "pr:exact", EntityID: "ent:ordering", BaseVersion: 1, Status: ProposalPending,
			AuthorPrincipal: author, CreatedAt: base},
		{ProposalID: "pr:next-second", EntityID: "ent:ordering", BaseVersion: 1, Status: ProposalPending,
			AuthorPrincipal: author, CreatedAt: base.Add(time.Second)},
	} {
		if _, err := store.CreateWikiProposal(t.Context(), proposal); err != nil {
			t.Fatalf("create proposal %q: %v", proposal.ProposalID, err)
		}
	}
	filter := WikiProposalFilter{EntityIDs: []string{"ent:ordering"}, Limit: 1}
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
