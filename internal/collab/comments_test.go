package collab_test

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func TestReviewComments_SQLiteThreadLifecycle(t *testing.T) {
	t.Parallel()
	db := filepath.Join(t.TempDir(), "comments.db")
	target := collab.CommentTarget{Kind: collab.CommentTargetSpacePending, ID: "pending-1", SpacePath: "/research"}
	root, reply, reviewer := seedReviewThread(t, openStore(t, db), target)
	// Read through a separate connection to check the persisted thread.
	store := openStore(t, db)
	assertStoredReviewThread(t, store, target, 2, root, reply)
	for _, tc := range []struct {
		resolved bool
		count    int
		by       *protocol.CallerPrincipal
	}{{true, 1, &reviewer}, {false, 2, nil}} {
		got, err := store.SetReviewCommentResolved(t.Context(), target, root.CommentID, tc.resolved, reviewer)
		root.Resolved, root.ResolvedBy = tc.resolved, tc.by
		if err != nil || !reflect.DeepEqual(got, root) {
			t.Fatalf("set resolved=%t: got %+v, want %+v (error: %v)", tc.resolved, got, root, err)
		}
		assertStoredReviewThread(t, store, target, tc.count, root, reply)
	}
}

func TestReviewComments_TargetIsolation(t *testing.T) {
	t.Parallel()
	store := openStore(t, ":memory:")
	target := collab.CommentTarget{Kind: collab.CommentTargetSpacePending, ID: "pending-1", SpacePath: "/research"}
	root, reply, reviewer := seedReviewThread(t, store, target)
	for _, tc := range []struct {
		name   string
		target collab.CommentTarget
	}{
		{"same ID in sibling space", collab.CommentTarget{Kind: target.Kind, ID: target.ID, SpacePath: "/sibling"}},
		{"same ID with other kind", collab.CommentTarget{Kind: collab.CommentTargetWikiProposal, ID: target.ID, SpacePath: target.SpacePath}},
		{"different ID", collab.CommentTarget{Kind: target.Kind, ID: "pending-2", SpacePath: target.SpacePath}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			foreign := collab.ReviewComment{TargetKind: tc.target.Kind, TargetID: tc.target.ID, SpacePath: tc.target.SpacePath,
				ParentCommentID: root.CommentID, Body: "Foreign reply", AuthorPrincipal: reviewer}
			if _, err := store.CreateReviewComment(t.Context(), foreign); !errors.Is(err, collab.ErrNotFound) {
				t.Errorf("create reply across threads: got %v, want ErrNotFound", err)
			}
			if _, err := store.SetReviewCommentResolved(t.Context(), tc.target, root.CommentID, true, reviewer); !errors.Is(err, collab.ErrNotFound) {
				t.Errorf("resolve across threads: got %v, want ErrNotFound", err)
			}
			assertStoredReviewThread(t, store, tc.target, 0)
			assertStoredReviewThread(t, store, target, 2, root, reply)
		})
	}
}

func TestReviewComments_WikiThreadFollowsProposalAcrossSpaces(t *testing.T) {
	t.Parallel()
	store := openStore(t, ":memory:")
	original := collab.CommentTarget{Kind: collab.CommentTargetWikiProposal, ID: "proposal:O'Brien/研究?notes", SpacePath: "/old"}
	root, reply, reviewer := seedReviewThread(t, store, original)
	moved := original
	moved.SpacePath = "/new"
	assertStoredReviewThread(t, store, moved, 2, root, reply)
	followUp, err := store.CreateReviewComment(t.Context(), collab.ReviewComment{
		TargetKind: moved.Kind, TargetID: moved.ID, SpacePath: moved.SpacePath, ParentCommentID: root.CommentID,
		Body: "Follow-up after move", AuthorPrincipal: reviewer, CreatedAt: reply.CreatedAt.Add(time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetReviewCommentResolved(t.Context(), moved, root.CommentID, true, reviewer); err != nil {
		t.Fatal(err)
	}
	root.Resolved, root.ResolvedBy = true, &reviewer
	assertStoredReviewThread(t, store, moved, 2, root, reply, followUp)
	other := moved
	other.ID = "proposal:OBrien/研究?notes"
	assertStoredReviewThread(t, store, other, 0)
}

func seedReviewThread(t *testing.T, store collab.Store, target collab.CommentTarget) (collab.ReviewComment, collab.ReviewComment, protocol.CallerPrincipal) {
	t.Helper()
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:editor"}
	reviewer := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:reviewer"}
	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	draft := collab.ReviewComment{TargetKind: target.Kind, TargetID: target.ID, SpacePath: target.SpacePath,
		AnchorRef: "section:引用#1", Body: "O'Brien said:\n\"请核对原文。\"", CreatedAt: at, AuthorPrincipal: author}
	root, err := store.CreateReviewComment(t.Context(), draft)
	draft.CommentID = root.CommentID
	if err != nil || root.CommentID == "" || !reflect.DeepEqual(root, draft) {
		t.Fatalf("create root: got %+v, want %+v (error: %v)", root, draft, err)
	}
	draft = collab.ReviewComment{TargetKind: target.Kind, TargetID: target.ID, SpacePath: target.SpacePath, ParentCommentID: root.CommentID,
		Body: "Checked the source", CreatedAt: at.Add(time.Second), AuthorPrincipal: reviewer}
	reply, err := store.CreateReviewComment(t.Context(), draft)
	draft.CommentID = reply.CommentID
	if err != nil || reply.CommentID == "" || reply.CommentID == root.CommentID || !reflect.DeepEqual(reply, draft) {
		t.Fatalf("create reply: got %+v, want %+v (error: %v)", reply, draft, err)
	}
	return root, reply, reviewer
}

func assertStoredReviewThread(t *testing.T, store collab.Store, target collab.CommentTarget, count int, want ...collab.ReviewComment) {
	t.Helper()
	got, err := store.ListReviewComments(t.Context(), target)
	if err != nil || len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
		t.Fatalf("list %+v: got %+v, want %+v (error: %v)", target, got, want, err)
	}
	unresolved, err := store.CountUnresolvedReviewComments(t.Context(), target)
	if err != nil || unresolved != count {
		t.Fatalf("unresolved count for %+v: got %d, want %d (error: %v)", target, unresolved, count, err)
	}
}
