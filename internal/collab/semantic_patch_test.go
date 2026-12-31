package collab_test

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/lonegunmanb/erya/internal/collab"
)

const sampleProcessDraftMarkdown = `# 租房带看流程

这是流程引言。

[[process_meta:proc:lease|租房带看流程]]
[[role:customer->type:person|客户]]
[[role:property->type:property|房源]]
[[state:scheduled*initial|已预约]]
[[state:viewed*terminal|已带看]]
[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing|完成带看]]
`

func openCollabTestStore(tb testing.TB, opts ...collab.SQLiteStoreOptions) (collab.Store, collab.DraftCollabStore, string) {
	tb.Helper()
	dbPath := filepath.Join(tb.TempDir(), "collab_s064.db")
	var opt collab.SQLiteStoreOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	store, err := collab.OpenSQLiteStoreWithOptions(tb.Context(), dbPath, opt)
	if err != nil {
		tb.Fatalf("OpenSQLiteStoreWithOptions: %v", err)
	}
	tb.Cleanup(func() { _ = store.Close() })
	cs, ok := store.(collab.DraftCollabStore)
	if !ok {
		tb.Fatal("sqlite store does not implement DraftCollabStore")
	}
	return store, cs, dbPath
}

func findOutlineEntry(tb testing.TB, md string, kind collab.PrimitiveKind, id string) collab.PrimitiveOutlineEntry {
	tb.Helper()
	for _, entry := range collab.ExtractPrimitiveOutline(md) {
		if entry.Kind == kind && entry.ID == id {
			return entry
		}
	}
	tb.Fatalf("outline entry %s:%s not found", kind, id)
	return collab.PrimitiveOutlineEntry{}
}

func TestSemanticPatch_NonOverlappingIntroEditAllowsAutoRebase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, cs, dbPath := openCollabTestStore(t)
	now := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)

	created, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "proc:lease",
		ExpectedRev:     0,
		ContentMarkdown: sampleProcessDraftMarkdown,
		Summary:         "initial process draft",
		EditorPrincipal: "user:alice",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("PutUserDraftCAS create: %v", err)
	}
	draftID := created.Draft.DraftID
	if !regexp.MustCompile(`^drf_[0-9a-f]{12}$`).MatchString(draftID) {
		t.Fatalf("draft_id = %q, want drf_<12hex>", draftID)
	}
	if created.Draft.DraftRev != 1 {
		t.Fatalf("initial draft_rev = %d, want 1", created.Draft.DraftRev)
	}

	// Advance to rev=10 with harmless intro edits to mirror the blueprint scenario.
	baseRev := created.Draft.DraftRev
	for rev := uint64(2); rev <= 10; rev++ {
		res, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
			DraftID:         draftID,
			ExpectedRev:     baseRev,
			Changes:         []collab.SpanChange{{From: 0, To: 0, Insert: ""}},
			EditorPrincipal: "user:alice",
			Now:             now.Add(time.Duration(rev) * time.Second),
		})
		if err != nil {
			t.Fatalf("advance rev %d: %v", rev, err)
		}
		baseRev = res.Draft.DraftRev
	}
	if baseRev != 10 {
		t.Fatalf("expected rev=10, got %d", baseRev)
	}

	// Agent reads outline at rev=10.
	baseDraft, err := cs.GetUserDraftByID(ctx, draftID)
	if err != nil {
		t.Fatalf("GetUserDraftByID: %v", err)
	}
	targetEntry := findOutlineEntry(t, baseDraft.ContentMarkdown, collab.PrimitiveTransition, "complete_viewing")

	// Human edits unrelated intro paragraph at rev=11.
	introIdx := strings.Index(baseDraft.ContentMarkdown, "这是流程引言。")
	introStartU16, err := collab.UTF8OffsetToUTF16(baseDraft.ContentMarkdown, introIdx)
	if err != nil {
		t.Fatalf("UTF8OffsetToUTF16: %v", err)
	}
	introEndU16 := introStartU16 + collab.UTF16Len("这是流程引言。")
	humanRes, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
		DraftID:         draftID,
		ExpectedRev:     10,
		Changes:         []collab.SpanChange{{From: introStartU16, To: introEndU16, Insert: "这是人类在 rev=11 扩写的新引言段落，长度大幅增加。"}},
		EditorPrincipal: "user:alice",
		Now:             now.Add(11 * time.Second),
	})
	if err != nil {
		t.Fatalf("human intro edit rev=11: %v", err)
	}
	if humanRes.Draft.DraftRev != 11 {
		t.Fatalf("human rev = %d, want 11", humanRes.Draft.DraftRev)
	}

	// Agent submits semantic patch based on rev=10 with rev=10 fingerprint.
	newTransition := "[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing#match:customer,property|完成带看]]"
	patchRes, err := cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
		DraftID:     draftID,
		BaseRev:     10,
		OperationID: "op-agent-match-1",
		Operations: []collab.PatchOperation{{
			Op:                  collab.PatchOpReplacePrimitive,
			Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
			ExpectedFingerprint: targetEntry.Fingerprint,
			NewMarkdown:         newTransition,
		}},
		Summary:         "add explicit #match roles",
		EditorPrincipal: "agent:copilot",
		DelegationID:    "dlg-123",
		Now:             now.Add(12 * time.Second),
	})
	if err != nil {
		t.Fatalf("ApplySemanticPatch auto-rebase failed: %v", err)
	}
	if patchRes.Draft.DraftRev != 12 {
		t.Fatalf("patch rev = %d, want 12", patchRes.Draft.DraftRev)
	}
	if !strings.Contains(patchRes.Draft.ContentMarkdown, "这是人类在 rev=11 扩写的新引言段落，长度大幅增加。") {
		t.Fatalf("human intro edit was lost: %s", patchRes.Draft.ContentMarkdown)
	}
	if !strings.Contains(patchRes.Draft.ContentMarkdown, newTransition) {
		t.Fatalf("agent transition patch missing: %s", patchRes.Draft.ContentMarkdown)
	}
	if strings.Contains(patchRes.Draft.ContentMarkdown, "uuid") || strings.Contains(patchRes.Draft.ContentMarkdown, "drf_") {
		t.Fatalf("hidden ID leaked into Markdown: %s", patchRes.Draft.ContentMarkdown)
	}
	if !patchRes.Publishable {
		t.Fatalf("expected publishable=true, diagnostics=%+v", patchRes.Diagnostics)
	}
	if patchRes.Draft.OwnerUserID != "user:alice" || patchRes.Draft.LastEditorPrincipal != "agent:copilot" || patchRes.Draft.DelegationID != "dlg-123" {
		t.Fatalf("unexpected ownership/audit fields: %+v", patchRes.Draft)
	}

	// Independent SQLite check.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer func() { _ = rawDB.Close() }()
	var storedRev int64
	if err := rawDB.QueryRowContext(ctx, `SELECT draft_rev FROM user_drafts WHERE draft_id = ?`, draftID).Scan(&storedRev); err != nil {
		t.Fatalf("query user_drafts: %v", err)
	}
	if storedRev != 12 {
		t.Fatalf("sqlite draft_rev = %d, want 12", storedRev)
	}
}

func TestSemanticPatch_IdempotentReceiptSurvivesDeltaRingPruning(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, cs, dbPath := openCollabTestStore(t) // uses default 256-step ring limit
	now := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)

	created, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "proc:lease",
		ExpectedRev:     0,
		ContentMarkdown: sampleProcessDraftMarkdown,
		EditorPrincipal: "user:alice",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("create draft: %v", err)
	}
	draftID := created.Draft.DraftID
	targetEntry := findOutlineEntry(t, created.Draft.ContentMarkdown, collab.PrimitiveTransition, "complete_viewing")

	// Step 1: Agent commits a semantic patch with operation_id.
	patchReq := collab.SemanticPatchRequest{
		DraftID:     draftID,
		BaseRev:     1,
		OperationID: "op-patch-survive-prune",
		Operations: []collab.PatchOperation{{
			Op:                  collab.PatchOpReplacePrimitive,
			Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
			ExpectedFingerprint: targetEntry.Fingerprint,
			NewMarkdown:         "[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing#match:customer|完成带看]]",
		}},
		EditorPrincipal: "agent:copilot",
		Now:             now.Add(time.Second),
	}
	firstPatch, err := cs.ApplySemanticPatch(ctx, patchReq)
	if err != nil {
		t.Fatalf("initial ApplySemanticPatch: %v", err)
	}
	if firstPatch.Draft.DraftRev != 2 || firstPatch.IdempotentReplay {
		t.Fatalf("unexpected first patch result: rev=%d replay=%v", firstPatch.Draft.DraftRev, firstPatch.IdempotentReplay)
	}

	// Step 2: Browser submits a delta with operation_id (simulating ACK loss, CE-18).
	browserReq := collab.SubmitDeltaRequest{
		DraftID:         draftID,
		ExpectedRev:     2,
		Changes:         []collab.SpanChange{{From: 0, To: 0, Insert: "<!-- note -->\n"}},
		OperationID:     "op-browser-ack-lost",
		EditorPrincipal: "user:alice",
		Now:             now.Add(2 * time.Second),
	}
	firstBrowser, err := cs.SubmitDraftDelta(ctx, browserReq)
	if err != nil {
		t.Fatalf("initial browser delta: %v", err)
	}
	if firstBrowser.Draft.DraftRev != 3 {
		t.Fatalf("browser delta rev = %d, want 3", firstBrowser.Draft.DraftRev)
	}

	// Step 3: Perform 300 subsequent delta writes to prune the 256-step delta ring.
	curRev := firstBrowser.Draft.DraftRev
	for i := 0; i < 300; i++ {
		res, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
			DraftID:         draftID,
			ExpectedRev:     curRev,
			Changes:         []collab.SpanChange{{From: 0, To: 0, Insert: "x"}},
			EditorPrincipal: "user:alice",
			Now:             now.Add(time.Duration(10+i) * time.Second),
		})
		if err != nil {
			t.Fatalf("prune write %d: %v", i, err)
		}
		curRev = res.Draft.DraftRev
	}
	if curRev != 303 {
		t.Fatalf("expected rev=303 after 300 writes, got %d", curRev)
	}

	// Delta ring must have pruned rev 2 & 3 -> ListDraftDeltas(afterRev=1) returns ErrHistoryPruned + authoritative snapshot.
	_, authSnap, err := cs.ListDraftDeltas(ctx, draftID, 1)
	if !errors.Is(err, collab.ErrHistoryPruned) {
		t.Fatalf("ListDraftDeltas(afterRev=1) err = %v, want ErrHistoryPruned", err)
	}
	if authSnap.DraftRev != 303 {
		t.Fatalf("authoritative snapshot rev = %d, want 303", authSnap.DraftRev)
	}

	// Independent SQLite oracle: verify ring table is bounded at 256 rows.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer func() { _ = rawDB.Close() }()
	var deltaCount int
	if err := rawDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_deltas WHERE draft_id = ?`, draftID).Scan(&deltaCount); err != nil {
		t.Fatalf("count draft_deltas: %v", err)
	}
	if deltaCount != collab.DefaultDeltaRingLimit {
		t.Fatalf("draft_deltas row count = %d, want %d", deltaCount, collab.DefaultDeltaRingLimit)
	}

	// Retry original semantic patch after delta ring was pruned -> MUST hit independent receipt table.
	patchReq.Now = now.Add(time.Hour)
	replayedPatch, err := cs.ApplySemanticPatch(ctx, patchReq)
	if err != nil {
		t.Fatalf("idempotent patch replay after prune failed: %v", err)
	}
	if !replayedPatch.IdempotentReplay || replayedPatch.Draft.DraftRev != 2 {
		t.Fatalf("expected replayed rev=2, got rev=%d replay=%v", replayedPatch.Draft.DraftRev, replayedPatch.IdempotentReplay)
	}

	// Retry original browser delta after ACK loss + delta prune -> MUST hit receipt without duplicating "<!-- note -->\n".
	browserReq.Now = now.Add(time.Hour)
	replayedBrowser, err := cs.SubmitDraftDelta(ctx, browserReq)
	if err != nil {
		t.Fatalf("idempotent browser delta replay failed: %v", err)
	}
	if !replayedBrowser.IdempotentReplay || replayedBrowser.Draft.DraftRev != 3 {
		t.Fatalf("expected replayed browser rev=3, got rev=%d replay=%v", replayedBrowser.Draft.DraftRev, replayedBrowser.IdempotentReplay)
	}

	// Authoritative draft rev must remain 303 with zero duplicate insertions.
	latest, err := cs.GetUserDraftByID(ctx, draftID)
	if err != nil {
		t.Fatalf("GetUserDraftByID: %v", err)
	}
	if latest.DraftRev != 303 || strings.Count(latest.ContentMarkdown, "<!-- note -->") != 1 {
		t.Fatalf("idempotent replay mutated draft: rev=%d count=%d", latest.DraftRev, strings.Count(latest.ContentMarkdown, "<!-- note -->"))
	}

	// Direct receipt lookup must succeed for CE-18 client verification.
	receipt, err := cs.GetDraftReceipt(ctx, draftID, "op-browser-ack-lost", now.Add(time.Hour))
	if err != nil || receipt.ResultRev != 3 {
		t.Fatalf("GetDraftReceipt = %+v, %v", receipt, err)
	}

	// Same operation_id with different payload must return ErrIdempotencyConflict.
	conflictReq := patchReq
	conflictReq.Summary = "mutated payload"
	if _, err := cs.ApplySemanticPatch(ctx, conflictReq); !errors.Is(err, collab.ErrIdempotencyConflict) {
		t.Fatalf("same op_id with different payload err = %v, want ErrIdempotencyConflict", err)
	}
}

func TestSemanticPatch_LostUpdateAndABADeleteRecreateRejected(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)

	t.Run("lost_update_rejected", func(t *testing.T) {
		t.Parallel()
		_, cs, _ := openCollabTestStore(t)
		created, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
			OwnerUserID:     "user:alice",
			EntityID:        "proc:lease",
			ExpectedRev:     0,
			ContentMarkdown: sampleProcessDraftMarkdown,
			EditorPrincipal: "user:alice",
			Now:             now,
		})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		entry := findOutlineEntry(t, created.Draft.ContentMarkdown, collab.PrimitiveTransition, "complete_viewing")

		// Human modifies label inside the target transition at rev=2.
		edited := strings.Replace(entry.Raw, "完成带看", "完成现场带看", 1)
		if _, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
			DraftID:         created.Draft.DraftID,
			ExpectedRev:     1,
			Changes:         []collab.SpanChange{{From: entry.StartUTF16, To: entry.EndUTF16, Insert: edited}},
			EditorPrincipal: "user:alice",
			Now:             now.Add(time.Second),
		}); err != nil {
			t.Fatalf("human edit: %v", err)
		}

		// Agent patch based on rev=1 must be rejected.
		_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
			DraftID: created.Draft.DraftID,
			BaseRev: 1,
			Operations: []collab.PatchOperation{{
				Op:                  collab.PatchOpReplacePrimitive,
				Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
				ExpectedFingerprint: entry.Fingerprint,
				NewMarkdown:         "[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing#match:customer|完成带看]]",
			}},
			EditorPrincipal: "agent:copilot",
			Now:             now.Add(2 * time.Second),
		})
		if !errors.Is(err, collab.ErrTargetTouched) {
			t.Fatalf("lost update err = %v, want ErrTargetTouched", err)
		}
	})

	t.Run("aba_delete_recreate_rejected", func(t *testing.T) {
		t.Parallel()
		_, cs, _ := openCollabTestStore(t)
		created, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
			OwnerUserID:     "user:alice",
			EntityID:        "proc:lease",
			ExpectedRev:     0,
			ContentMarkdown: sampleProcessDraftMarkdown,
			EditorPrincipal: "user:alice",
			Now:             now,
		})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		entry := findOutlineEntry(t, created.Draft.ContentMarkdown, collab.PrimitiveTransition, "complete_viewing")

		// Rev 2: Human deletes the transition.
		if _, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
			DraftID:         created.Draft.DraftID,
			ExpectedRev:     1,
			Changes:         []collab.SpanChange{{From: entry.StartUTF16, To: entry.EndUTF16, Insert: ""}},
			EditorPrincipal: "user:alice",
			Now:             now.Add(time.Second),
		}); err != nil {
			t.Fatalf("human delete: %v", err)
		}

		// Rev 3: Human re-inserts the exact byte-for-byte identical transition.
		if _, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
			DraftID:         created.Draft.DraftID,
			ExpectedRev:     2,
			Changes:         []collab.SpanChange{{From: entry.StartUTF16, To: entry.StartUTF16, Insert: entry.Raw}},
			EditorPrincipal: "user:alice",
			Now:             now.Add(2 * time.Second),
		}); err != nil {
			t.Fatalf("human recreate: %v", err)
		}

		// Agent patch based on rev=1 with matching fingerprint MUST STILL BE REJECTED (ABA).
		_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
			DraftID: created.Draft.DraftID,
			BaseRev: 1,
			Operations: []collab.PatchOperation{{
				Op:                  collab.PatchOpReplacePrimitive,
				Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
				ExpectedFingerprint: entry.Fingerprint,
				NewMarkdown:         "[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing#match:customer|完成带看]]",
			}},
			EditorPrincipal: "agent:copilot",
			Now:             now.Add(3 * time.Second),
		})
		if !errors.Is(err, collab.ErrTargetTouched) {
			t.Fatalf("ABA delete-recreate err = %v, want ErrTargetTouched", err)
		}
	})

	t.Run("fingerprint_mismatch_and_pruned_history_rejected", func(t *testing.T) {
		t.Parallel()
		_, cs, _ := openCollabTestStore(t, collab.SQLiteStoreOptions{DeltaRingLimit: 2})
		created, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
			OwnerUserID:     "user:alice",
			EntityID:        "proc:lease",
			ExpectedRev:     0,
			ContentMarkdown: sampleProcessDraftMarkdown,
			EditorPrincipal: "user:alice",
			Now:             now,
		})
		if err != nil {
			t.Fatalf("create: %v", err)
		}

		// Wrong fingerprint at rev=1.
		_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
			DraftID: created.Draft.DraftID,
			BaseRev: 1,
			Operations: []collab.PatchOperation{{
				Op:                  collab.PatchOpReplacePrimitive,
				Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
				ExpectedFingerprint: "sha256:0000",
				NewMarkdown:         "[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing|完成带看]]",
			}},
			EditorPrincipal: "agent:copilot",
			Now:             now.Add(time.Second),
		})
		if !errors.Is(err, collab.ErrFingerprintMismatch) {
			t.Fatalf("wrong fingerprint err = %v, want ErrFingerprintMismatch", err)
		}

		// Advance 3 times to prune rev=2 (ring limit=2 keeps rev=3,4).
		for rev := uint64(1); rev <= 3; rev++ {
			if _, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
				DraftID:         created.Draft.DraftID,
				ExpectedRev:     rev,
				Changes:         []collab.SpanChange{{From: 0, To: 0, Insert: "a"}},
				EditorPrincipal: "user:alice",
				Now:             now.Add(time.Duration(rev+1) * time.Second),
			}); err != nil {
				t.Fatalf("advance %d: %v", rev, err)
			}
		}

		entry := findOutlineEntry(t, created.Draft.ContentMarkdown, collab.PrimitiveTransition, "complete_viewing")
		_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
			DraftID: created.Draft.DraftID,
			BaseRev: 1,
			Operations: []collab.PatchOperation{{
				Op:                  collab.PatchOpReplacePrimitive,
				Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
				ExpectedFingerprint: entry.Fingerprint,
				NewMarkdown:         "[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing#match:customer|完成带看]]",
			}},
			EditorPrincipal: "agent:copilot",
			Now:             now.Add(10 * time.Second),
		})
		if !errors.Is(err, collab.ErrHistoryPruned) {
			t.Fatalf("pruned history err = %v, want ErrHistoryPruned", err)
		}
	})
}

func TestSemanticPatch_ReplaceHunkAmbiguousOrTouchedRejected(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 7, 1, 13, 0, 0, 0, time.UTC)
	_, cs, _ := openCollabTestStore(t)

	md := "# Title\n\n重复段落\n\n唯一段落\n\n重复段落\n\n[[state:scheduled*initial|已预约]]\n"
	created, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "proc:hunk",
		ExpectedRev:     0,
		ContentMarkdown: md,
		EditorPrincipal: "user:alice",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	draftID := created.Draft.DraftID

	// 1. Not found -> TARGET_NOT_FOUND.
	_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
		DraftID: draftID,
		BaseRev: 1,
		Operations: []collab.PatchOperation{{
			Op:      collab.PatchOpReplaceHunk,
			OldText: "不存在的文本",
			NewText: "新文本",
		}},
		Now: now.Add(time.Second),
	})
	var conflict *collab.PatchConflictError
	if !errors.Is(err, collab.ErrTargetNotFound) || !errors.As(err, &conflict) || conflict.Code != "TARGET_NOT_FOUND" {
		t.Fatalf("missing hunk err = %v, want TARGET_NOT_FOUND", err)
	}

	// 2. Duplicate occurrence -> AMBIGUOUS_HUNK_MATCH.
	_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
		DraftID: draftID,
		BaseRev: 1,
		Operations: []collab.PatchOperation{{
			Op:      collab.PatchOpReplaceHunk,
			OldText: "重复段落",
			NewText: "新段落",
		}},
		Now: now.Add(2 * time.Second),
	})
	if !errors.Is(err, collab.ErrAmbiguousHunkMatch) || !errors.As(err, &conflict) || conflict.Code != "AMBIGUOUS_HUNK_MATCH" {
		t.Fatalf("ambiguous hunk err = %v, want AMBIGUOUS_HUNK_MATCH", err)
	}

	// 3. Partial crossing of protected primitive boundary -> PROTECTED_PRIMITIVE_BOUNDARY.
	_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
		DraftID: draftID,
		BaseRev: 1,
		Operations: []collab.PatchOperation{{
			Op:      collab.PatchOpReplaceHunk,
			OldText: "\n[[state:scheduled",
			NewText: "\n[[state:broken",
		}},
		Now: now.Add(3 * time.Second),
	})
	if !errors.Is(err, collab.ErrProtectedPrimitiveBoundary) {
		t.Fatalf("partial primitive crossing err = %v, want ErrProtectedPrimitiveBoundary", err)
	}

	// 4. Atomic batch failure: op 1 valid, op 2 ambiguous -> zero partial write.
	_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
		DraftID:     draftID,
		BaseRev:     1,
		OperationID: "op-atomic-rollback",
		Operations: []collab.PatchOperation{
			{Op: collab.PatchOpReplaceHunk, OldText: "唯一段落", NewText: "修改后的唯一段落"},
			{Op: collab.PatchOpReplaceHunk, OldText: "重复段落", NewText: "不应写入"},
		},
		Now: now.Add(4 * time.Second),
	})
	if !errors.Is(err, collab.ErrAmbiguousHunkMatch) {
		t.Fatalf("atomic batch err = %v, want ErrAmbiguousHunkMatch", err)
	}
	afterFail, err := cs.GetUserDraftByID(ctx, draftID)
	if err != nil {
		t.Fatalf("GetUserDraftByID: %v", err)
	}
	if afterFail.DraftRev != 1 || afterFail.ContentMarkdown != md {
		t.Fatalf("partial write leaked on failed batch: rev=%d md=%q", afterFail.DraftRev, afterFail.ContentMarkdown)
	}

	// 5. Concurrent touch of unique hunk between rev=1 and rev=2 -> ErrTargetTouched.
	idx := strings.Index(md, "唯一段落")
	u16Start, _ := collab.UTF8OffsetToUTF16(md, idx)
	if _, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
		DraftID:         draftID,
		ExpectedRev:     1,
		Changes:         []collab.SpanChange{{From: u16Start, To: u16Start + collab.UTF16Len("唯一段落"), Insert: "唯一段落"}},
		EditorPrincipal: "user:alice",
		Now:             now.Add(5 * time.Second),
	}); err != nil {
		t.Fatalf("human touch hunk: %v", err)
	}
	_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
		DraftID: draftID,
		BaseRev: 1,
		Operations: []collab.PatchOperation{{
			Op:      collab.PatchOpReplaceHunk,
			OldText: "唯一段落",
			NewText: "覆盖失败",
		}},
		Now: now.Add(6 * time.Second),
	})
	if !errors.Is(err, collab.ErrTargetTouched) {
		t.Fatalf("touched hunk err = %v, want ErrTargetTouched", err)
	}

	// 6. Unsupported upsert_primitive is rejected.
	_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
		DraftID:    draftID,
		BaseRev:    2,
		Operations: []collab.PatchOperation{{Op: "upsert_primitive"}},
		Now:        now.Add(7 * time.Second),
	})
	if !errors.Is(err, collab.ErrInvalidPatchOp) {
		t.Fatalf("upsert_primitive err = %v, want ErrInvalidPatchOp", err)
	}
}

func TestSemanticPatch_CreateDeleteAndStaleDeltaRebaseInfo(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 7, 1, 14, 0, 0, 0, time.UTC)
	_, cs, _ := openCollabTestStore(t)

	created, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "proc:lease",
		ExpectedRev:     0,
		ContentMarkdown: sampleProcessDraftMarkdown,
		EditorPrincipal: "user:alice",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	draftID := created.Draft.DraftID
	stateEntry := findOutlineEntry(t, created.Draft.ContentMarkdown, collab.PrimitiveState, "scheduled")
	transEntry := findOutlineEntry(t, created.Draft.ContentMarkdown, collab.PrimitiveTransition, "complete_viewing")

	// Atomic batch: create a new state anchored after scheduled + delete old transition.
	batchRes, err := cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
		DraftID: draftID,
		BaseRev: 1,
		Operations: []collab.PatchOperation{
			{
				Op:                collab.PatchOpCreatePrimitive,
				AnchorAfter:       &collab.PrimitiveTarget{Kind: collab.PrimitiveState, ID: "scheduled"},
				AnchorFingerprint: stateEntry.Fingerprint,
				NewMarkdown:       "[[state:in_progress|带看中]]",
			},
			{
				Op:                  collab.PatchOpDeletePrimitive,
				Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
				ExpectedFingerprint: transEntry.Fingerprint,
			},
		},
		EditorPrincipal: "agent:copilot",
		Now:             now.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("create+delete batch: %v", err)
	}
	if batchRes.Draft.DraftRev != 2 || !strings.Contains(batchRes.Draft.ContentMarkdown, "[[state:in_progress|带看中]]") ||
		strings.Contains(batchRes.Draft.ContentMarkdown, "complete_viewing") {
		t.Fatalf("unexpected batch result: rev=%d md=%s", batchRes.Draft.DraftRev, batchRes.Draft.ContentMarkdown)
	}

	// Browser submitting stale expected_rev=1 receives StaleDraftRevisionError with missing delta rev=2.
	_, err = cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
		DraftID:         draftID,
		ExpectedRev:     1,
		Changes:         []collab.SpanChange{{From: 0, To: 0, Insert: "stale"}},
		EditorPrincipal: "user:alice",
		Now:             now.Add(2 * time.Second),
	})
	var staleErr *collab.StaleDraftRevisionError
	if !errors.Is(err, collab.ErrStaleDraftRevision) || !errors.As(err, &staleErr) {
		t.Fatalf("stale delta err = %v, want StaleDraftRevisionError", err)
	}
	if staleErr.CurrentRev != 2 || len(staleErr.MissingDeltas) != 1 || staleErr.MissingDeltas[0].Rev != 2 {
		t.Fatalf("unexpected stale delta info: %+v", staleErr)
	}

	// DeleteUserDraftCAS with stale rev=1 fails; rev=2 succeeds.
	if err := cs.DeleteUserDraftCAS(ctx, "user:alice", draftID, 1); !errors.Is(err, collab.ErrStaleDraftRevision) {
		t.Fatalf("DeleteUserDraftCAS(stale rev=1) = %v, want ErrStaleDraftRevision", err)
	}
	if err := cs.DeleteUserDraftCAS(ctx, "user:alice", draftID, 2); err != nil {
		t.Fatalf("DeleteUserDraftCAS(rev=2): %v", err)
	}
	if _, err := cs.GetUserDraftByID(ctx, draftID); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("deleted draft still found: %v", err)
	}
}

// TestSemanticPatch_Adversarial covers all 5 mechanical adversarial probes:
// Probe 1 (Sibling Entrypoints & Concurrency): concurrent_sibling_delta_patch_and_list
// Probe 2 (Key-Space & Quota Collision): cross_draft_id_and_delete_recreate_isolation + ring_quota_preemption
// Probe 3 (Independent Oracles & Lifecycle Survival): restart_survival_and_raw_sqlite_oracle
// Probe 4 (Fault-Rollback, Code-Fence & Duplicate IDs): code_fence_wrapping_intercepted + duplicate_id_ambiguity + failed_batch_leaves_no_receipt
// Probe 5 (Zero-Bypass External Seam & Hostile Inputs): utf16_surrogate_pairs_and_hostile_deltas + legacy_schema_upgrade
func TestSemanticPatch_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("code_fence_wrapping_intercepted", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		now := time.Date(2026, 7, 1, 15, 0, 0, 0, time.UTC)
		_, cs, _ := openCollabTestStore(t)

		created, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
			OwnerUserID:     "user:alice",
			EntityID:        "proc:lease",
			ExpectedRev:     0,
			ContentMarkdown: sampleProcessDraftMarkdown,
			EditorPrincipal: "user:alice",
			Now:             now,
		})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		entry := findOutlineEntry(t, created.Draft.ContentMarkdown, collab.PrimitiveTransition, "complete_viewing")

		// Human does NOT modify any byte inside the primitive; only wraps it in a fenced code block.
		_, err = cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
			DraftID:     created.Draft.DraftID,
			ExpectedRev: 1,
			Changes: []collab.SpanChange{
				{From: entry.StartUTF16, To: entry.StartUTF16, Insert: "```\n"},
				{From: entry.EndUTF16, To: entry.EndUTF16, Insert: "\n```"},
			},
			EditorPrincipal: "user:alice",
			Now:             now.Add(time.Second),
		})
		if err != nil {
			t.Fatalf("wrap in code fence: %v", err)
		}

		// Condition 4 MUST reject because the primitive is now inside a code fence (display-only).
		_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
			DraftID: created.Draft.DraftID,
			BaseRev: 1,
			Operations: []collab.PatchOperation{{
				Op:                  collab.PatchOpReplacePrimitive,
				Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
				ExpectedFingerprint: entry.Fingerprint,
				NewMarkdown:         "[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing#match:customer|完成带看]]",
			}},
			EditorPrincipal: "agent:copilot",
			Now:             now.Add(2 * time.Second),
		})
		var conflict *collab.PatchConflictError
		if !errors.Is(err, collab.ErrScopeChanged) || !errors.As(err, &conflict) || conflict.Code != "SCOPE_CHANGED" {
			t.Fatalf("code fence wrap err = %v, want SCOPE_CHANGED (ErrScopeChanged)", err)
		}
	})

	t.Run("inline_code_wrapping_intercepted", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		now := time.Date(2026, 7, 1, 15, 5, 0, 0, time.UTC)
		_, cs, _ := openCollabTestStore(t)

		created, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
			OwnerUserID:     "user:alice",
			EntityID:        "proc:lease",
			ExpectedRev:     0,
			ContentMarkdown: sampleProcessDraftMarkdown,
			EditorPrincipal: "user:alice",
			Now:             now,
		})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		entry := findOutlineEntry(t, created.Draft.ContentMarkdown, collab.PrimitiveTransition, "complete_viewing")

		if _, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
			DraftID:     created.Draft.DraftID,
			ExpectedRev: 1,
			Changes: []collab.SpanChange{
				{From: entry.StartUTF16, To: entry.StartUTF16, Insert: "`"},
				{From: entry.EndUTF16, To: entry.EndUTF16, Insert: "`"},
			},
			EditorPrincipal: "user:alice",
			Now:             now.Add(time.Second),
		}); err != nil {
			t.Fatalf("wrap in inline backticks: %v", err)
		}

		_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
			DraftID: created.Draft.DraftID,
			BaseRev: 1,
			Operations: []collab.PatchOperation{{
				Op:                  collab.PatchOpReplacePrimitive,
				Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
				ExpectedFingerprint: entry.Fingerprint,
				NewMarkdown:         "[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing#match:customer|完成带看]]",
			}},
			EditorPrincipal: "agent:copilot",
			Now:             now.Add(2 * time.Second),
		})
		if !errors.Is(err, collab.ErrScopeChanged) {
			t.Fatalf("inline code wrap err = %v, want ErrScopeChanged", err)
		}
	})

	t.Run("duplicate_id_ambiguity", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		now := time.Date(2026, 7, 1, 15, 10, 0, 0, time.UTC)
		_, cs, _ := openCollabTestStore(t)

		dupMD := sampleProcessDraftMarkdown + "\n[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing|重复定义]]\n"
		created, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
			OwnerUserID:     "user:alice",
			EntityID:        "proc:dup",
			ExpectedRev:     0,
			ContentMarkdown: dupMD,
			EditorPrincipal: "user:alice",
			Now:             now,
		})
		if err != nil {
			t.Fatalf("create dup: %v", err)
		}
		entry := findOutlineEntry(t, dupMD, collab.PrimitiveTransition, "complete_viewing")
		_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
			DraftID: created.Draft.DraftID,
			BaseRev: 1,
			Operations: []collab.PatchOperation{{
				Op:                  collab.PatchOpReplacePrimitive,
				Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
				ExpectedFingerprint: entry.Fingerprint,
				NewMarkdown:         "[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing#match:customer|完成带看]]",
			}},
			EditorPrincipal: "agent:copilot",
			Now:             now.Add(time.Second),
		})
		var conflict *collab.PatchConflictError
		if !errors.Is(err, collab.ErrAmbiguousPrimitiveTarget) || !errors.As(err, &conflict) || conflict.Code != "AMBIGUOUS_PRIMITIVE_TARGET" {
			t.Fatalf("duplicate ID err = %v, want AMBIGUOUS_PRIMITIVE_TARGET", err)
		}
	})

	t.Run("utf16_surrogate_pairs_and_hostile_deltas", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		now := time.Date(2026, 7, 1, 15, 15, 0, 0, time.UTC)

		// A (1) + 😀 (2 surrogate units) + B (1) = 4 UTF-16 code units.
		sample := "A😀B中文"
		if got := collab.UTF16Len(sample); got != 6 {
			t.Fatalf("UTF16Len(%q) = %d, want 6", sample, got)
		}
		// Offset 2 lands directly in the middle of 😀's surrogate pair -> MUST reject.
		if _, err := collab.UTF16OffsetToUTF8(sample, 2); !errors.Is(err, collab.ErrSurrogateSplit) {
			t.Fatalf("UTF16OffsetToUTF8(2) err = %v, want ErrSurrogateSplit", err)
		}
		// Offset 3 lands cleanly at 'B'.
		byteIdx, err := collab.UTF16OffsetToUTF8(sample, 3)
		if err != nil || sample[byteIdx:] != "B中文" {
			t.Fatalf("UTF16OffsetToUTF8(3) = %d (%q), err=%v", byteIdx, sample[byteIdx:], err)
		}

		// ApplyUTF16Changes rejects surrogate split, CRLF insert, and overlapping spans.
		if _, err := collab.ApplyUTF16Changes(sample, []collab.SpanChange{{From: 2, To: 3, Insert: "X"}}); !errors.Is(err, collab.ErrSurrogateSplit) {
			t.Fatalf("surrogate split delta err = %v, want ErrSurrogateSplit", err)
		}
		if _, err := collab.ApplyUTF16Changes(sample, []collab.SpanChange{{From: 0, To: 1, Insert: "a\r\nb"}}); !errors.Is(err, collab.ErrInvalidDelta) {
			t.Fatalf("CRLF insert err = %v, want ErrInvalidDelta", err)
		}
		if _, err := collab.ApplyUTF16Changes(sample, []collab.SpanChange{
			{From: 0, To: 3, Insert: "X"},
			{From: 1, To: 4, Insert: "Y"},
		}); !errors.Is(err, collab.ErrInvalidDelta) {
			t.Fatalf("overlapping delta err = %v, want ErrInvalidDelta", err)
		}

		// End-to-end auto-rebase with emoji + Chinese paragraph before the primitive.
		_, cs, _ := openCollabTestStore(t)
		md := "A😀B 中文段落\n\n[[state:scheduled*initial|已预约]]\n[[transition:complete_viewing(scheduled->scheduled)@on:evt:viewing|完成带看]]\n"
		created, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
			OwnerUserID:     "user:alice",
			EntityID:        "proc:emoji",
			ExpectedRev:     0,
			ContentMarkdown: md,
			EditorPrincipal: "user:alice",
			Now:             now,
		})
		if err != nil {
			t.Fatalf("create emoji draft: %v", err)
		}
		entry := findOutlineEntry(t, md, collab.PrimitiveTransition, "complete_viewing")

		// Replace 😀 (UTF-16 [1, 3)) with 🚀🎉 (4 UTF-16 units) -> shifts primitive by +2 UTF-16 units.
		if _, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
			DraftID:         created.Draft.DraftID,
			ExpectedRev:     1,
			Changes:         []collab.SpanChange{{From: 1, To: 3, Insert: "🚀🎉"}},
			EditorPrincipal: "user:alice",
			Now:             now.Add(time.Second),
		}); err != nil {
			t.Fatalf("emoji delta: %v", err)
		}

		// Agent patches primitive based on rev=1 -> must auto-rebase across surrogate pairs cleanly.
		patched, err := cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
			DraftID: created.Draft.DraftID,
			BaseRev: 1,
			Operations: []collab.PatchOperation{{
				Op:                  collab.PatchOpReplacePrimitive,
				Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
				ExpectedFingerprint: entry.Fingerprint,
				NewMarkdown:         "[[transition:complete_viewing(scheduled->scheduled)@on:evt:viewing|完成😀带看]]",
			}},
			EditorPrincipal: "agent:copilot",
			Now:             now.Add(2 * time.Second),
		})
		if err != nil {
			t.Fatalf("emoji auto-rebase patch: %v", err)
		}
		if !strings.HasPrefix(patched.Draft.ContentMarkdown, "A🚀🎉B 中文段落") ||
			!strings.Contains(patched.Draft.ContentMarkdown, "完成😀带看") {
			t.Fatalf("unexpected emoji rebased markdown: %q", patched.Draft.ContentMarkdown)
		}
	})

	t.Run("cross_draft_id_and_delete_recreate_isolation", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		now := time.Date(2026, 7, 1, 15, 20, 0, 0, time.UTC)
		_, cs, _ := openCollabTestStore(t)

		// Same entity_id, two owners + same operation_id must never collide.
		dAlice, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
			OwnerUserID:     "user:alice",
			EntityID:        "proc:shared",
			ExpectedRev:     0,
			ContentMarkdown: sampleProcessDraftMarkdown,
			EditorPrincipal: "user:alice",
			Now:             now,
		})
		if err != nil {
			t.Fatalf("create alice: %v", err)
		}
		dBob, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
			OwnerUserID:     "user:bob",
			EntityID:        "proc:shared",
			ExpectedRev:     0,
			ContentMarkdown: sampleProcessDraftMarkdown,
			EditorPrincipal: "user:bob",
			Now:             now,
		})
		if err != nil {
			t.Fatalf("create bob: %v", err)
		}
		if dAlice.Draft.DraftID == dBob.Draft.DraftID {
			t.Fatalf("distinct owners got same draft_id %q", dAlice.Draft.DraftID)
		}

		if _, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
			DraftID:         dAlice.Draft.DraftID,
			ExpectedRev:     1,
			Changes:         []collab.SpanChange{{From: 0, To: 0, Insert: "ALICE\n"}},
			OperationID:     "op-same-id",
			EditorPrincipal: "user:alice",
			Now:             now.Add(time.Second),
		}); err != nil {
			t.Fatalf("alice delta: %v", err)
		}
		if _, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
			DraftID:         dBob.Draft.DraftID,
			ExpectedRev:     1,
			Changes:         []collab.SpanChange{{From: 0, To: 0, Insert: "BOB\n"}},
			OperationID:     "op-same-id",
			EditorPrincipal: "user:bob",
			Now:             now.Add(time.Second),
		}); err != nil {
			t.Fatalf("bob delta with same op_id: %v", err)
		}

		// Delete Alice's draft and recreate -> new draft_id must NOT inherit old deltas or receipts.
		if err := cs.DeleteUserDraftCAS(ctx, "user:alice", dAlice.Draft.DraftID, 2); err != nil {
			t.Fatalf("delete alice: %v", err)
		}
		dAliceNew, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
			OwnerUserID:     "user:alice",
			EntityID:        "proc:shared",
			ExpectedRev:     0,
			ContentMarkdown: sampleProcessDraftMarkdown,
			EditorPrincipal: "user:alice",
			Now:             now.Add(2 * time.Second),
		})
		if err != nil {
			t.Fatalf("recreate alice: %v", err)
		}
		if dAliceNew.Draft.DraftID == dAlice.Draft.DraftID || dAliceNew.Draft.DraftRev != 1 {
			t.Fatalf("recreated draft reused id or rev: old=%q new=%+v", dAlice.Draft.DraftID, dAliceNew.Draft)
		}
		if _, err := cs.GetDraftReceipt(ctx, dAliceNew.Draft.DraftID, "op-same-id", now.Add(3*time.Second)); !errors.Is(err, collab.ErrNotFound) {
			t.Fatalf("old receipt leaked into recreated draft_id: %v", err)
		}
	})

	t.Run("restart_survival_and_legacy_schema_upgrade", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		now := time.Date(2026, 7, 1, 15, 30, 0, 0, time.UTC)
		dbPath := filepath.Join(t.TempDir(), "legacy_s064.db")

		// Seed a pre-064 database without draft_rev, draft_deltas, or draft_idempotency_receipts.
		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatalf("open legacy sqlite: %v", err)
		}
		_, err = rawDB.ExecContext(ctx, `
			CREATE TABLE user_drafts (
				owner_user_id TEXT NOT NULL,
				entity_id TEXT NOT NULL,
				content_markdown TEXT NOT NULL,
				summary TEXT NOT NULL,
				updated_at TEXT NOT NULL,
				PRIMARY KEY (owner_user_id, entity_id)
			);
			INSERT INTO user_drafts VALUES ('user:alice', 'proc:lease', ?, 'legacy', '2026-07-01T15:00:00.000000000Z');
		`, sampleProcessDraftMarkdown)
		_ = rawDB.Close()
		if err != nil {
			t.Fatalf("seed legacy db: %v", err)
		}

		store1, err := collab.OpenSQLiteStore(ctx, dbPath)
		if err != nil {
			t.Fatalf("OpenSQLiteStore upgrade: %v", err)
		}
		cs1 := store1.(collab.DraftCollabStore)
		upgraded, err := store1.GetUserDraft(ctx, "user:alice", "proc:lease")
		if err != nil || upgraded.DraftRev != 1 || !strings.HasPrefix(upgraded.DraftID, "drf_") {
			t.Fatalf("upgraded draft = %+v, err=%v", upgraded, err)
		}
		if _, err := cs1.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
			DraftID:         upgraded.DraftID,
			ExpectedRev:     1,
			Changes:         []collab.SpanChange{{From: 0, To: 0, Insert: "<!-- v2 -->\n"}},
			OperationID:     "op-persist-restart",
			EditorPrincipal: "user:alice",
			Now:             now,
		}); err != nil {
			t.Fatalf("delta before restart: %v", err)
		}
		if err := store1.Close(); err != nil {
			t.Fatalf("close store1: %v", err)
		}

		// Reopen and verify draft_rev, delta, and receipt all survived restart + support sibling mutation.
		store2, err := collab.OpenSQLiteStore(ctx, dbPath)
		if err != nil {
			t.Fatalf("reopen store2: %v", err)
		}
		defer func() { _ = store2.Close() }()
		cs2 := store2.(collab.DraftCollabStore)

		reloaded, err := cs2.GetUserDraftByID(ctx, upgraded.DraftID)
		if err != nil || reloaded.DraftRev != 2 {
			t.Fatalf("reloaded draft = %+v, err=%v", reloaded, err)
		}
		if _, err := cs2.GetDraftReceipt(ctx, upgraded.DraftID, "op-persist-restart", now.Add(time.Minute)); err != nil {
			t.Fatalf("receipt lost after restart: %v", err)
		}
		entry := findOutlineEntry(t, reloaded.ContentMarkdown, collab.PrimitiveTransition, "complete_viewing")
		patched, err := cs2.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
			DraftID: upgraded.DraftID,
			BaseRev: 1, // auto-rebases across persisted rev=2 delta!
			Operations: []collab.PatchOperation{{
				Op:                  collab.PatchOpReplacePrimitive,
				Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
				ExpectedFingerprint: entry.Fingerprint,
				NewMarkdown:         "[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing#match:customer|完成带看]]",
			}},
			EditorPrincipal: "agent:copilot",
			Now:             now.Add(2 * time.Minute),
		})
		if err != nil || patched.Draft.DraftRev != 3 {
			t.Fatalf("post-restart semantic patch = rev %d, err=%v", patched.Draft.DraftRev, err)
		}
	})

	t.Run("failed_batch_leaves_no_receipt", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		now := time.Date(2026, 7, 1, 15, 40, 0, 0, time.UTC)
		_, cs, _ := openCollabTestStore(t)

		created, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
			OwnerUserID:     "user:alice",
			EntityID:        "proc:lease",
			ExpectedRev:     0,
			ContentMarkdown: sampleProcessDraftMarkdown,
			EditorPrincipal: "user:alice",
			Now:             now,
		})
		if err != nil {
			t.Fatalf("create: %v", err)
		}

		// Failed patch with operation_id must NOT persist a receipt.
		_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
			DraftID:     created.Draft.DraftID,
			BaseRev:     1,
			OperationID: "op-failed-once",
			Operations: []collab.PatchOperation{{
				Op:      collab.PatchOpReplaceHunk,
				OldText: "missing",
				NewText: "nope",
			}},
			Now: now.Add(time.Second),
		})
		if !errors.Is(err, collab.ErrTargetNotFound) {
			t.Fatalf("expected ErrTargetNotFound, got %v", err)
		}
		if _, err := cs.GetDraftReceipt(ctx, created.Draft.DraftID, "op-failed-once", now.Add(2*time.Second)); !errors.Is(err, collab.ErrNotFound) {
			t.Fatalf("failed batch persisted a ghost receipt: %v", err)
		}
	})

	t.Run("concurrent_sibling_delta_patch_and_list", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		now := time.Date(2026, 7, 1, 15, 50, 0, 0, time.UTC)
		_, cs, _ := openCollabTestStore(t)

		created, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
			OwnerUserID:     "user:alice",
			EntityID:        "proc:race",
			ExpectedRev:     0,
			ContentMarkdown: sampleProcessDraftMarkdown,
			EditorPrincipal: "user:alice",
			Now:             now,
		})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		draftID := created.Draft.DraftID
		entry := findOutlineEntry(t, created.Draft.ContentMarkdown, collab.PrimitiveTransition, "complete_viewing")
		runSemanticPatchSiblingRebase(t, cs, draftID, entry, now)
	})
}

const semanticPatchSiblingWriters = 4

const semanticPatchSiblingReplacement = "[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing#match:customer|完成带看]]"

// runSemanticPatchSiblingRebase deterministically completes the competing
// human rev-1 CAS writers before releasing the agent patch from the stale base
// rev, so the patch must rebase across a winning human edit instead of racing
// ahead of every writer.
func runSemanticPatchSiblingRebase(tb testing.TB, cs collab.DraftCollabStore, draftID string, entry collab.PrimitiveOutlineEntry, now time.Time) {
	tb.Helper()
	ctx := tb.Context()

	ready := make(chan struct{}, semanticPatchSiblingWriters)
	start := make(chan struct{})
	type deltaOutcome struct {
		writer int
		err    error
	}
	outcomes := make(chan deltaOutcome, semanticPatchSiblingWriters)
	for writer := range semanticPatchSiblingWriters {
		go func() {
			ready <- struct{}{}
			<-start
			_, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
				DraftID:         draftID,
				ExpectedRev:     1,
				Changes:         []collab.SpanChange{{From: 0, To: 0, Insert: fmt.Sprintf("w%d ", writer)}},
				EditorPrincipal: "user:alice",
				Now:             now.Add(time.Duration(writer) * time.Millisecond),
			})
			outcomes <- deltaOutcome{writer: writer, err: err}
		}()
	}
	for range semanticPatchSiblingWriters {
		<-ready
	}
	close(start)
	winner, stale := -1, 0
	for range semanticPatchSiblingWriters {
		outcome := <-outcomes
		switch {
		case outcome.err == nil:
			if winner != -1 {
				tb.Fatalf("rev-1 delta writers %d and %d both succeeded, want exactly one CAS winner", winner, outcome.writer)
			}
			winner = outcome.writer
		case errors.Is(outcome.err, collab.ErrStaleDraftRevision):
			stale++
		default:
			tb.Fatalf("rev-1 delta writer %d err = %v, want nil or ErrStaleDraftRevision", outcome.writer, outcome.err)
		}
	}
	if winner == -1 || stale != semanticPatchSiblingWriters-1 {
		tb.Fatalf("rev-1 delta writers: winner=%d stale=%d, want 1 success and %d stale", winner, stale, semanticPatchSiblingWriters-1)
	}

	patchDone := make(chan error, 1)
	go func() {
		_, err := cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
			DraftID:     draftID,
			BaseRev:     1,
			OperationID: "op-concurrent-agent",
			Operations: []collab.PatchOperation{{
				Op:                  collab.PatchOpReplacePrimitive,
				Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
				ExpectedFingerprint: entry.Fingerprint,
				NewMarkdown:         semanticPatchSiblingReplacement,
			}},
			EditorPrincipal: "agent:copilot",
			Now:             now.Add(10 * time.Millisecond),
		})
		patchDone <- err
	}()
	var readers sync.WaitGroup
	readerErrs := make(chan error, 4)
	for range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for range 2 {
				if _, _, err := cs.ListDraftDeltas(ctx, draftID, 1); err != nil {
					readerErrs <- fmt.Errorf("ListDraftDeltas: %w", err)
					return
				}
			}
		}()
	}
	if err := <-patchDone; err != nil {
		tb.Fatalf("semantic patch from base rev 1 after human CAS: %v", err)
	}
	readers.Wait()
	close(readerErrs)
	for err := range readerErrs {
		tb.Fatal(err)
	}

	deltas, latest, err := cs.ListDraftDeltas(ctx, draftID, 1)
	if err != nil {
		tb.Fatalf("ListDraftDeltas final: %v", err)
	}
	if latest.DraftRev != 3 {
		tb.Fatalf("final draft rev = %d, want 3", latest.DraftRev)
	}
	winnerPrefix := fmt.Sprintf("w%d ", winner)
	for writer := range semanticPatchSiblingWriters {
		prefix := fmt.Sprintf("w%d ", writer)
		if writer == winner {
			if !strings.HasPrefix(latest.ContentMarkdown, prefix) {
				tb.Fatalf("final document = %q, want winner prefix %q at start", latest.ContentMarkdown, prefix)
			}
			continue
		}
		if strings.Contains(latest.ContentMarkdown, prefix) {
			tb.Fatalf("final document = %q, contains stale prefix %q", latest.ContentMarkdown, prefix)
		}
	}
	wantDoc := winnerPrefix + strings.Replace(sampleProcessDraftMarkdown,
		"[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing|完成带看]]",
		semanticPatchSiblingReplacement, 1)
	if latest.ContentMarkdown != wantDoc {
		tb.Fatalf("final document mismatch:\n got=%q\nwant=%q", latest.ContentMarkdown, wantDoc)
	}
	replayed := sampleProcessDraftMarkdown
	for _, d := range deltas {
		replayed, err = collab.ApplyUTF16Changes(replayed, d.Changes)
		if err != nil {
			tb.Fatalf("replay delta rev=%d: %v", d.Rev, err)
		}
	}
	if replayed != latest.ContentMarkdown {
		tb.Fatalf("replayed doc != authoritative doc:\nreplayed=%q\nlatest=%q", replayed, latest.ContentMarkdown)
	}
}

func runSemanticPatchConcurrentSiblingRace(tb testing.TB, cs collab.DraftCollabStore, draftID string, entry collab.PrimitiveOutlineEntry, now time.Time, readerWorkers, readerRounds, deltaWriters int) {
	tb.Helper()
	ctx := tb.Context()
	workers := readerWorkers + deltaWriters + 1
	ready, start := make(chan struct{}, workers), make(chan struct{})
	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	launch := func(run func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ready <- struct{}{}
			<-start
			run()
		}()
	}

	// Concurrent readers listing deltas.
	for range readerWorkers {
		launch(func() {
			for range readerRounds {
				if _, _, err := cs.ListDraftDeltas(ctx, draftID, 1); err != nil {
					errCh <- fmt.Errorf("ListDraftDeltas: %w", err)
					return
				}
			}
		})
	}

	// Concurrent writers competing on rev=1 via delta and semantic patch.
	for idx := range deltaWriters {
		launch(func() {
			_, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
				DraftID:         draftID,
				ExpectedRev:     1,
				Changes:         []collab.SpanChange{{From: 0, To: 0, Insert: fmt.Sprintf("w%d ", idx)}},
				EditorPrincipal: "user:alice",
				Now:             now.Add(time.Duration(idx) * time.Millisecond),
			})
			if err != nil && !errors.Is(err, collab.ErrStaleDraftRevision) {
				errCh <- fmt.Errorf("unexpected delta err: %w", err)
			}
		})
	}

	// Concurrent agent semantic patch auto-rebasing from rev=1.
	launch(func() {
		_, err := cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
			DraftID:     draftID,
			BaseRev:     1,
			OperationID: "op-concurrent-agent",
			Operations: []collab.PatchOperation{{
				Op:                  collab.PatchOpReplacePrimitive,
				Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
				ExpectedFingerprint: entry.Fingerprint,
				NewMarkdown:         "[[transition:complete_viewing(scheduled->viewed)@on:evt:viewing#match:customer|完成带看]]",
			}},
			EditorPrincipal: "agent:copilot",
			Now:             now.Add(10 * time.Millisecond),
		})
		if err != nil {
			errCh <- fmt.Errorf("concurrent semantic patch: %w", err)
		}
	})

	for range workers {
		<-ready
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		tb.Fatal(err)
	}

	// Replay all deltas from rev=1 onto the initial document and verify exact match with authoritative Markdown.
	deltas, latest, err := cs.ListDraftDeltas(ctx, draftID, 1)
	if err != nil {
		tb.Fatalf("ListDraftDeltas final: %v", err)
	}
	replayed := sampleProcessDraftMarkdown
	for _, d := range deltas {
		replayed, err = collab.ApplyUTF16Changes(replayed, d.Changes)
		if err != nil {
			tb.Fatalf("replay delta rev=%d: %v", d.Rev, err)
		}
	}
	if replayed != latest.ContentMarkdown {
		tb.Fatalf("replayed doc != authoritative doc:\nreplayed=%q\nlatest=%q", replayed, latest.ContentMarkdown)
	}
}

// BenchmarkSemanticPatch_ConcurrentSiblingDeltaPatchAndList preserves the
// original 4-reader x 10-round concurrent delta-list/CAS/patch race stress
// check on demand via:
//
//	go test -bench=BenchmarkSemanticPatch_ConcurrentSiblingDeltaPatchAndList ./internal/collab
func BenchmarkSemanticPatch_ConcurrentSiblingDeltaPatchAndList(b *testing.B) {
	now := time.Date(2026, 7, 1, 15, 50, 0, 0, time.UTC)
	_, cs, _ := openCollabTestStore(b)
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		b.StopTimer()
		created, err := cs.PutUserDraftCAS(b.Context(), collab.PutDraftCASRequest{
			OwnerUserID:     "user:alice",
			EntityID:        fmt.Sprintf("proc:race-%d", i),
			ExpectedRev:     0,
			ContentMarkdown: sampleProcessDraftMarkdown,
			EditorPrincipal: "user:alice",
			Now:             now.Add(time.Duration(i) * time.Minute),
		})
		if err != nil {
			b.Fatalf("create: %v", err)
		}
		entry := findOutlineEntry(b, created.Draft.ContentMarkdown, collab.PrimitiveTransition, "complete_viewing")
		b.StartTimer()
		runSemanticPatchConcurrentSiblingRace(b, cs, created.Draft.DraftID, entry, now.Add(time.Duration(i)*time.Minute), 4, 10, 4)
	}
}

func TestQC001_StaleLegacyFullDocumentWritersRejected(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, cs, _ := openCollabTestStore(t)

	for _, byID := range []bool{false, true} {
		entity := "entity-by-owner"
		if byID {
			entity = "entity-by-id"
		}
		draft, err := store.PutUserDraft(ctx, collab.UserDraft{
			OwnerUserID:     "user:alice",
			EntityID:        entity,
			ContentMarkdown: "base",
		})
		if err != nil {
			t.Fatalf("byID=%v initial PutUserDraft: %v", byID, err)
		}
		if _, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
			DraftID:     draft.DraftID,
			ExpectedRev: 1,
			Changes:     []collab.SpanChange{{From: 4, To: 4, Insert: " + browser"}},
		}); err != nil {
			t.Fatalf("byID=%v SubmitDraftDelta: %v", byID, err)
		}

		stale := draft
		stale.ContentMarkdown = "stale full-document save"
		if byID {
			_, err = cs.UpdateUserDraftByID(ctx, draft.DraftID, stale)
		} else {
			_, err = store.PutUserDraft(ctx, stale)
		}
		if !errors.Is(err, collab.ErrStaleDraftRevision) {
			t.Fatalf("byID=%v: expected ErrStaleDraftRevision, got %v", byID, err)
		}

		deltas, live, err := cs.ListDraftDeltas(ctx, draft.DraftID, 1)
		if err != nil {
			t.Fatalf("byID=%v ListDraftDeltas: %v", byID, err)
		}
		if live.DraftRev != 2 || live.ContentMarkdown != "base + browser" {
			t.Fatalf("byID=%v: live draft mutated: rev=%d content=%q", byID, live.DraftRev, live.ContentMarkdown)
		}
		if len(deltas) != 1 || deltas[0].Rev != 2 {
			t.Fatalf("byID=%v: expected exactly 1 delta at rev 2, got %+v", byID, deltas)
		}
	}
}

func TestQC002_LegacyMigratedSnapshotNormalizesCRLFAndCR(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "legacy-lf.db")

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy sqlite: %v", err)
	}
	_, err = rawDB.ExecContext(ctx, `
		CREATE TABLE user_drafts (
			owner_user_id TEXT NOT NULL,
			entity_id TEXT NOT NULL,
			content_markdown TEXT NOT NULL,
			summary TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (owner_user_id, entity_id)
		);
		INSERT INTO user_drafts VALUES ('user:alice', 'proc:win', ?, '', '2026-07-01T00:00:00Z');
	`, "A\r\nBC\rD")
	_ = rawDB.Close()
	if err != nil {
		t.Fatalf("seed legacy draft: %v", err)
	}

	store, err := collab.OpenSQLiteStore(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	first, err := store.GetUserDraft(ctx, "user:alice", "proc:win")
	if err != nil {
		t.Fatalf("GetUserDraft: %v", err)
	}
	if first.DraftRev != 1 || first.ContentMarkdown != "A\nBC\nD" {
		t.Fatalf("upgraded snapshot = rev %d %q, want rev 1 %q", first.DraftRev, first.ContentMarkdown, "A\nBC\nD")
	}

	changes := []collab.SpanChange{{From: 2, To: 3, Insert: "X"}}
	replayed, err := collab.ApplyUTF16Changes(first.ContentMarkdown, changes)
	if err != nil {
		t.Fatalf("ApplyUTF16Changes: %v", err)
	}
	committed, err := store.(collab.DraftCollabStore).SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
		DraftID:     first.DraftID,
		ExpectedRev: first.DraftRev,
		Changes:     changes,
	})
	if err != nil {
		t.Fatalf("SubmitDraftDelta: %v", err)
	}
	if committed.Draft.ContentMarkdown != "A\nXC\nD" || replayed != committed.Draft.ContentMarkdown {
		t.Fatalf("replayed=%q committed=%q want %q", replayed, committed.Draft.ContentMarkdown, "A\nXC\nD")
	}
}

func TestQC003_PartialParseSyntaxErrorStillProtectsDownstreamPrimitives(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 7, 1, 16, 0, 0, 0, time.UTC)
	_, cs, _ := openCollabTestStore(t)

	const raw = "[[state:ready|Ready]]"
	initial, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "proc:partial",
		ContentMarkdown: raw + "\n",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("create draft: %v", err)
	}
	draftID := initial.Draft.DraftID
	appended := "\n[[state:editing\n\n[[state:ready|Copy]]"
	if _, err := cs.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
		DraftID:     draftID,
		ExpectedRev: 1,
		Changes:     []collab.SpanChange{{From: collab.UTF16Len(raw) + 1, To: collab.UTF16Len(raw) + 1, Insert: appended}},
		Now:         now.Add(time.Second),
	}); err != nil {
		t.Fatalf("append unfinished + duplicate: %v", err)
	}

	// 1. Stale replacement of original state:ready must reject due to duplicate after syntax error.
	_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
		DraftID:     draftID,
		BaseRev:     1,
		OperationID: "op-partial-replace",
		Operations: []collab.PatchOperation{{
			Op:                  collab.PatchOpReplacePrimitive,
			Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveState, ID: "ready"},
			ExpectedFingerprint: collab.PrimitiveFingerprint(raw),
			NewMarkdown:         "[[state:ready|Revised]]",
		}},
		Now: now.Add(2 * time.Second),
	})
	if !errors.Is(err, collab.ErrAmbiguousPrimitiveTarget) {
		t.Fatalf("expected ErrAmbiguousPrimitiveTarget, got %v", err)
	}

	// 2. Current replace_hunk slicing inside the later valid primitive must reject.
	_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
		DraftID:     draftID,
		BaseRev:     2,
		OperationID: "op-partial-hunk",
		Operations: []collab.PatchOperation{{
			Op:      collab.PatchOpReplaceHunk,
			OldText: "state:ready|Copy",
			NewText: "removed",
		}},
		Now: now.Add(3 * time.Second),
	})
	if !errors.Is(err, collab.ErrProtectedPrimitiveBoundary) {
		t.Fatalf("expected ErrProtectedPrimitiveBoundary, got %v", err)
	}

	deltas, live, err := cs.ListDraftDeltas(ctx, draftID, 1)
	if err != nil {
		t.Fatalf("ListDraftDeltas: %v", err)
	}
	if live.DraftRev != 2 || len(deltas) != 1 {
		t.Fatalf("rejected patches mutated state: rev=%d deltas=%d", live.DraftRev, len(deltas))
	}
	for _, opID := range []string{"op-partial-replace", "op-partial-hunk"} {
		if _, err := cs.GetDraftReceipt(ctx, draftID, opID, now.Add(4*time.Second)); !errors.Is(err, collab.ErrNotFound) {
			t.Fatalf("rejected op %s persisted receipt: %v", opID, err)
		}
	}
}

func TestQC004_SamePositionCreatesCoalesceInOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 7, 1, 16, 10, 0, 0, time.UTC)
	_, cs, _ := openCollabTestStore(t)

	cases := []struct {
		name    string
		initial string
		anchor  bool
		wantDoc string
		wantIDs []string
	}{
		{
			name:    "append_after_trailing_newline",
			initial: "Intro\n",
			wantDoc: "Intro\n[[state:ready|Ready]]\n[[state:done|Done]]",
			wantIDs: []string{"ready", "done"},
		},
		{
			name:    "append_to_empty_draft",
			initial: "",
			wantDoc: "[[state:ready|Ready]]\n[[state:done|Done]]",
			wantIDs: []string{"ready", "done"},
		},
		{
			name:    "two_creates_at_shared_explicit_anchor",
			initial: "[[state:init*initial|Init]]\nTail",
			anchor:  true,
			wantDoc: "[[state:init*initial|Init]]\n[[state:ready|Ready]]\n[[state:done|Done]]\nTail",
			wantIDs: []string{"init", "ready", "done"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
				OwnerUserID:     "user:alice",
				EntityID:        "proc:" + tc.name,
				ContentMarkdown: tc.initial,
				Now:             now,
			})
			if err != nil {
				t.Fatalf("create draft: %v", err)
			}
			var anchorTarget *collab.PrimitiveTarget
			var anchorFP string
			if tc.anchor {
				anchorTarget = &collab.PrimitiveTarget{Kind: collab.PrimitiveState, ID: "init"}
				anchorFP = collab.PrimitiveFingerprint("[[state:init*initial|Init]]")
			}
			res, err := cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
				DraftID: first.Draft.DraftID,
				BaseRev: 1,
				Operations: []collab.PatchOperation{
					{
						Op:                collab.PatchOpCreatePrimitive,
						AnchorAfter:       anchorTarget,
						AnchorFingerprint: anchorFP,
						NewMarkdown:       "[[state:ready|Ready]]",
					},
					{
						Op:                collab.PatchOpCreatePrimitive,
						AnchorAfter:       anchorTarget,
						AnchorFingerprint: anchorFP,
						NewMarkdown:       "[[state:done|Done]]",
					},
				},
				Now: now.Add(time.Second),
			})
			if err != nil {
				t.Fatalf("ApplySemanticPatch: %v", err)
			}
			if res.Draft.DraftRev != 2 || res.Draft.ContentMarkdown != tc.wantDoc {
				t.Fatalf("rev=%d doc=%q, want rev=2 doc=%q", res.Draft.DraftRev, res.Draft.ContentMarkdown, tc.wantDoc)
			}
			if len(res.Outline) != len(tc.wantIDs) {
				t.Fatalf("outline len=%d, want %d (%+v)", len(res.Outline), len(tc.wantIDs), res.Outline)
			}
			for i, wantID := range tc.wantIDs {
				if res.Outline[i].ID != wantID {
					t.Fatalf("outline[%d].ID=%q, want %q", i, res.Outline[i].ID, wantID)
				}
			}
			replayed, err := collab.ApplyUTF16Changes(tc.initial, res.Delta.Changes)
			if err != nil || replayed != tc.wantDoc {
				t.Fatalf("delta replay=%q err=%v, want %q", replayed, err, tc.wantDoc)
			}
		})
	}
}

func TestQC005_CreateInOpenFenceRejectedAndClosedFenceSucceeds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 7, 1, 16, 20, 0, 0, time.UTC)
	_, cs, _ := openCollabTestStore(t)

	// Open code fence: unanchored create must reject with SCOPE_CHANGED and leave no writes/deltas/receipts.
	openDraft, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "proc:open-fence",
		ContentMarkdown: "```md\nExample\n",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("create open-fence draft: %v", err)
	}
	_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
		DraftID:     openDraft.Draft.DraftID,
		BaseRev:     1,
		OperationID: "op-open-fence",
		Operations: []collab.PatchOperation{{
			Op:          collab.PatchOpCreatePrimitive,
			NewMarkdown: "[[state:ready|Ready]]",
		}},
		Now: now.Add(time.Second),
	})
	var conflict *collab.PatchConflictError
	if !errors.Is(err, collab.ErrScopeChanged) || !errors.As(err, &conflict) || conflict.Code != "SCOPE_CHANGED" {
		t.Fatalf("expected SCOPE_CHANGED conflict, got %v", err)
	}
	deltas, live, err := cs.ListDraftDeltas(ctx, openDraft.Draft.DraftID, 1)
	if err != nil {
		t.Fatalf("ListDraftDeltas: %v", err)
	}
	if live.DraftRev != 1 || len(deltas) != 0 {
		t.Fatalf("open-fence rejection mutated state: rev=%d deltas=%d", live.DraftRev, len(deltas))
	}
	if _, err := cs.GetDraftReceipt(ctx, openDraft.Draft.DraftID, "op-open-fence", now.Add(2*time.Second)); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("open-fence rejection persisted receipt: %v", err)
	}

	// Closed code fence: normal append succeeds and produces an active primitive.
	closedDraft, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "proc:closed-fence",
		ContentMarkdown: "```md\nExample\n```\n",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("create closed-fence draft: %v", err)
	}
	res, err := cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
		DraftID: closedDraft.Draft.DraftID,
		BaseRev: 1,
		Operations: []collab.PatchOperation{{
			Op:          collab.PatchOpCreatePrimitive,
			NewMarkdown: "[[state:ready|Ready]]",
		}},
		Now: now.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("closed-fence create failed: %v", err)
	}
	if res.Draft.DraftRev != 2 || len(res.Outline) != 1 || res.Outline[0].ID != "ready" {
		t.Fatalf("closed-fence result rev=%d outline=%+v", res.Draft.DraftRev, res.Outline)
	}
}

func TestQC006_ExpiredReceiptsForDeletedDraftReclaimedGlobally(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 7, 1, 16, 30, 0, 0, time.UTC)
	_, cs, dbPath := openCollabTestStore(t, collab.SQLiteStoreOptions{ReceiptTTL: time.Minute})

	initial, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "proc:ttl",
		ContentMarkdown: "private draft",
		OperationID:     "op-first",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("create initial: %v", err)
	}
	oldID := initial.Draft.DraftID
	if err := cs.DeleteUserDraftCAS(ctx, "user:alice", oldID, 1); err != nil {
		t.Fatalf("delete initial: %v", err)
	}

	recreated, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "proc:ttl",
		ContentMarkdown: "new draft",
		OperationID:     "op-second",
		Now:             now.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("recreate: %v", err)
	}
	if recreated.Draft.DraftID == oldID {
		t.Fatalf("expected rotated draft_id, got same %s", oldID)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = db.Close() }()
	var oldRows int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_idempotency_receipts WHERE draft_id = ?`, oldID).Scan(&oldRows); err != nil {
		t.Fatalf("count old receipts: %v", err)
	}
	if oldRows != 0 {
		t.Fatalf("expected 0 expired receipt rows for deleted draft %s, got %d", oldID, oldRows)
	}
	got, err := cs.GetDraftReceipt(ctx, recreated.Draft.DraftID, "op-second", now.Add(time.Minute+time.Second))
	if err != nil || got.ResultRev != 1 || !strings.Contains(got.ResponseJSON, "new draft") {
		t.Fatalf("new receipt lookup failed: got=%+v err=%v", got, err)
	}
}

func TestQC008_ReceiptInsertFailureRollsBackDraftAndDelta(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 7, 1, 16, 40, 0, 0, time.UTC)
	_, cs, dbPath := openCollabTestStore(t)

	initial, err := cs.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "proc:rollback",
		ContentMarkdown: "Intro\n[[state:ready|Ready]]",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("create draft: %v", err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, `
		CREATE TRIGGER fail_receipt_insert BEFORE INSERT ON draft_idempotency_receipts
		BEGIN
			SELECT RAISE(ABORT, 'injected receipt failure');
		END;
	`); err != nil {
		t.Fatalf("create fault trigger: %v", err)
	}

	_, err = cs.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
		DraftID:     initial.Draft.DraftID,
		BaseRev:     1,
		OperationID: "op-will-rollback",
		Operations: []collab.PatchOperation{{
			Op:      collab.PatchOpReplaceHunk,
			OldText: "Intro",
			NewText: "Updated",
		}},
		Now: now.Add(time.Second),
	})
	if err == nil {
		t.Fatal("expected injected receipt insert failure")
	}

	var draftRev int
	var content string
	if err := db.QueryRowContext(ctx, `SELECT draft_rev, content_markdown FROM user_drafts WHERE draft_id = ?`, initial.Draft.DraftID).Scan(&draftRev, &content); err != nil {
		t.Fatalf("query user_drafts: %v", err)
	}
	var deltaCount, receiptCount int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_deltas WHERE draft_id = ?`, initial.Draft.DraftID).Scan(&deltaCount); err != nil {
		t.Fatalf("query draft_deltas: %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_idempotency_receipts WHERE draft_id = ?`, initial.Draft.DraftID).Scan(&receiptCount); err != nil {
		t.Fatalf("query draft_idempotency_receipts: %v", err)
	}
	if draftRev != 1 || content != "Intro\n[[state:ready|Ready]]" || deltaCount != 0 || receiptCount != 0 {
		t.Fatalf("rollback polluted SQLite state: rev=%d content=%q deltas=%d receipts=%d", draftRev, content, deltaCount, receiptCount)
	}
}
