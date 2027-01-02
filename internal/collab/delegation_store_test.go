package collab_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/lonegunmanb/erya/internal/collab"
)

func TestSQLiteDelegationStore_LifecycleAndDraftIDRotation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "collab.db")
	store, err := collab.OpenSQLiteStore(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	delegations, ok := store.(collab.DelegationStore)
	if !ok {
		t.Fatal("sqlite store does not implement DelegationStore")
	}
	lookup, ok := store.(collab.DraftLookupStore)
	if !ok {
		t.Fatal("sqlite store does not implement DraftLookupStore")
	}

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	d1, err := store.PutUserDraft(ctx, collab.UserDraft{
		OwnerUserID:         "user:alice",
		EntityID:            "ent:alpha",
		ContentMarkdown:     "# v1",
		Summary:             "first",
		LastEditorPrincipal: "user:alice",
		UpdatedAt:           now,
	})
	if err != nil {
		t.Fatalf("PutUserDraft initial: %v", err)
	}
	if d1.DraftID == "" {
		t.Fatal("expected generated draft_id")
	}

	d1Updated, err := store.PutUserDraft(ctx, collab.UserDraft{
		OwnerUserID:         "user:alice",
		EntityID:            "ent:alpha",
		ContentMarkdown:     "# v2",
		Summary:             "second",
		LastEditorPrincipal: "agent:bot",
		DelegationID:        "dlg-test",
		UpdatedAt:           now.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("PutUserDraft update: %v", err)
	}
	if d1Updated.DraftID != d1.DraftID {
		t.Fatalf("update changed draft_id: got %q want %q", d1Updated.DraftID, d1.DraftID)
	}
	if d1Updated.OwnerUserID != "user:alice" || d1Updated.LastEditorPrincipal != "agent:bot" || d1Updated.DelegationID != "dlg-test" {
		t.Fatalf("unexpected audit fields: %+v", d1Updated)
	}

	byID, err := lookup.GetUserDraftByID(ctx, d1.DraftID)
	if err != nil || byID.EntityID != "ent:alpha" {
		t.Fatalf("GetUserDraftByID = %+v, %v", byID, err)
	}

	if err := store.DeleteUserDraft(ctx, "user:alice", "ent:alpha"); err != nil {
		t.Fatalf("DeleteUserDraft: %v", err)
	}
	if _, err := lookup.GetUserDraftByID(ctx, d1.DraftID); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("deleted draft still found by id: %v", err)
	}

	d2, err := store.PutUserDraft(ctx, collab.UserDraft{
		OwnerUserID:         "user:alice",
		EntityID:            "ent:alpha",
		ContentMarkdown:     "# recreated",
		Summary:             "recreated",
		LastEditorPrincipal: "user:alice",
		UpdatedAt:           now.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("PutUserDraft recreate: %v", err)
	}
	if d2.DraftID == "" || d2.DraftID == d1.DraftID {
		t.Fatalf("recreated draft reused draft_id: old=%q new=%q", d1.DraftID, d2.DraftID)
	}

	issued, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID: "user:alice",
		AgentID:     "agent:bot",
		Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftWrite, collab.DelegationScopeDraftRead},
		DraftID:     d2.DraftID,
		Now:         now,
		ExpiresAt:   now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation: %v", err)
	}
	if !strings.HasPrefix(issued.Token, "erya_dlg_") || issued.Credential.DelegationID == "" {
		t.Fatalf("unexpected issued delegation: %+v", issued)
	}

	verified, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("VerifyDelegationToken: %v", err)
	}
	if verified.DelegationID != issued.Credential.DelegationID || verified.OwnerUserID != "user:alice" {
		t.Fatalf("verified mismatch: %+v", verified)
	}

	if _, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(time.Hour)); !errors.Is(err, collab.ErrDelegationExpired) {
		t.Fatalf("expected ErrDelegationExpired, got %v", err)
	}

	// Independent SQLite oracle: raw token must never be stored in plaintext.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer func() { _ = rawDB.Close() }()
	var storedHash string
	if err := rawDB.QueryRowContext(ctx, `SELECT token_hash FROM delegation_credentials WHERE delegation_id = ?`, issued.Credential.DelegationID).Scan(&storedHash); err != nil {
		t.Fatalf("query token_hash: %v", err)
	}
	if storedHash == issued.Token || strings.Contains(storedHash, issued.Token) || len(storedHash) != 64 {
		t.Fatalf("token_hash is not a 64-hex SHA-256 digest: %q", storedHash)
	}

	if _, err := delegations.RevokeDelegation(ctx, "user:bob", issued.Credential.DelegationID, now.Add(10*time.Minute)); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("cross-user revoke should fail with ErrNotFound, got %v", err)
	}
	revoked, err := delegations.RevokeDelegation(ctx, "user:alice", issued.Credential.DelegationID, now.Add(10*time.Minute))
	if err != nil || revoked.RevokedAt == nil {
		t.Fatalf("RevokeDelegation: %+v, %v", revoked, err)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(11*time.Minute)); !errors.Is(err, collab.ErrDelegationRevoked) {
		t.Fatalf("expected ErrDelegationRevoked, got %v", err)
	}
}

func TestOpenSQLiteStore_BackfillsLegacyDraftIDs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	_, err = db.ExecContext(ctx, `
		CREATE TABLE user_drafts (
			owner_user_id TEXT NOT NULL,
			entity_id TEXT NOT NULL,
			content_markdown TEXT NOT NULL,
			summary TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (owner_user_id, entity_id)
		);
		INSERT INTO user_drafts VALUES ('user:alice', 'person:a', 'legacy content a', 'sum a', '2026-06-01T12:00:00.000000000Z');
		INSERT INTO user_drafts VALUES ('user:alice', 'person:b', 'legacy content b', 'sum b', '2026-06-01T12:01:00.000000000Z');
	`)
	_ = db.Close()
	if err != nil {
		t.Fatalf("seed legacy db: %v", err)
	}

	store, err := collab.OpenSQLiteStore(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStore upgrade: %v", err)
	}
	dA, err := store.GetUserDraft(ctx, "user:alice", "person:a")
	if err != nil {
		t.Fatalf("GetUserDraft a: %v", err)
	}
	dB, err := store.GetUserDraft(ctx, "user:alice", "person:b")
	if err != nil {
		t.Fatalf("GetUserDraft b: %v", err)
	}
	if dA.DraftID == "" || dB.DraftID == "" {
		t.Fatalf("expected nonempty backfilled IDs: a=%q b=%q", dA.DraftID, dB.DraftID)
	}
	if dA.DraftID == dB.DraftID {
		t.Fatalf("expected distinct backfilled IDs, both=%q", dA.DraftID)
	}
	lookup := store.(collab.DraftLookupStore)
	gotA, err := lookup.GetUserDraftByID(ctx, dA.DraftID)
	if err != nil || gotA.ContentMarkdown != "legacy content a" || gotA.Summary != "sum a" {
		t.Fatalf("GetUserDraftByID(a) = %+v, %v", gotA, err)
	}
	gotB, err := lookup.GetUserDraftByID(ctx, dB.DraftID)
	if err != nil || gotB.ContentMarkdown != "legacy content b" || gotB.Summary != "sum b" {
		t.Fatalf("GetUserDraftByID(b) = %+v, %v", gotB, err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close first open: %v", err)
	}

	// Reopen and verify idempotency: IDs and content must remain identical.
	reopened, err := collab.OpenSQLiteStore(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStore reopen: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	reA, err := reopened.GetUserDraft(ctx, "user:alice", "person:a")
	if err != nil || reA.DraftID != dA.DraftID || reA.ContentMarkdown != "legacy content a" {
		t.Fatalf("reopened a = %+v, %v (want draft_id=%q)", reA, err, dA.DraftID)
	}
	reB, err := reopened.GetUserDraft(ctx, "user:alice", "person:b")
	if err != nil || reB.DraftID != dB.DraftID || reB.ContentMarkdown != "legacy content b" {
		t.Fatalf("reopened b = %+v, %v (want draft_id=%q)", reB, err, dB.DraftID)
	}
}

func TestSQLiteStore_DraftMutationConditionedOnDraftID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := collab.OpenSQLiteStore(ctx, filepath.Join(t.TempDir(), "collab.db"))
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	lookup := store.(collab.DraftLookupStore)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	orig, err := store.PutUserDraft(ctx, collab.UserDraft{
		OwnerUserID:     "user:alice",
		EntityID:        "person:a",
		ContentMarkdown: "original",
		UpdatedAt:       now,
	})
	if err != nil {
		t.Fatalf("PutUserDraft orig: %v", err)
	}
	if err := store.DeleteUserDraft(ctx, "user:alice", "person:a"); err != nil {
		t.Fatalf("DeleteUserDraft: %v", err)
	}
	replacement, err := store.PutUserDraft(ctx, collab.UserDraft{
		OwnerUserID:     "user:alice",
		EntityID:        "person:a",
		ContentMarkdown: "replacement content",
		Summary:         "replacement",
		UpdatedAt:       now.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("PutUserDraft replacement: %v", err)
	}
	if replacement.DraftID == orig.DraftID {
		t.Fatalf("expected rotated draft_id, got %q", replacement.DraftID)
	}

	// Outdated expected ID must fail on both conditional update and delete.
	if _, err := lookup.UpdateUserDraftByID(ctx, orig.DraftID, collab.UserDraft{
		OwnerUserID:     "user:alice",
		EntityID:        "person:a",
		ContentMarkdown: "stale overwrite",
		UpdatedAt:       now.Add(2 * time.Minute),
	}); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("UpdateUserDraftByID with stale ID = %v, want ErrNotFound", err)
	}
	if err := lookup.DeleteUserDraftByID(ctx, "user:alice", orig.DraftID); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("DeleteUserDraftByID with stale ID = %v, want ErrNotFound", err)
	}

	// Replacement draft must be completely untouched.
	got, err := store.GetUserDraft(ctx, "user:alice", "person:a")
	if err != nil {
		t.Fatalf("GetUserDraft replacement: %v", err)
	}
	if got.DraftID != replacement.DraftID || got.ContentMarkdown != "replacement content" || got.Summary != "replacement" {
		t.Fatalf("replacement mutated by stale ID: %+v", got)
	}

	// Matching expected ID succeeds.
	updated, err := lookup.UpdateUserDraftByID(ctx, replacement.DraftID, collab.UserDraft{
		OwnerUserID:     "user:alice",
		EntityID:        "person:a",
		ContentMarkdown: "authorized update",
		Summary:         "ok",
		UpdatedAt:       now.Add(3 * time.Minute),
	})
	if err != nil || updated.DraftID != replacement.DraftID || updated.ContentMarkdown != "authorized update" {
		t.Fatalf("UpdateUserDraftByID with current ID = %+v, %v", updated, err)
	}
}

func TestSQLiteDelegationStore_NewScopesRoundTripAndIsolation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "collab.db")
	store, err := collab.OpenSQLiteStore(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	delegations := store.(collab.DelegationStore)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	issued, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID: "user:alice",
		AgentID:     "agent:bot",
		Scopes: []collab.DelegationScope{
			collab.DelegationScopeObservationWrite,
			collab.DelegationScopeEventsPoll,
			collab.DelegationScopeEventsPoll,
		},
		SpacePrefix: "/sales",
		Now:         now,
		ExpiresAt:   now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation: %v", err)
	}
	wantScopes := []collab.DelegationScope{
		collab.DelegationScopeEventsPoll,
		collab.DelegationScopeObservationWrite,
	}
	if !reflect.DeepEqual(issued.Credential.Scopes, wantScopes) {
		t.Fatalf("issued scopes = %v, want %v", issued.Credential.Scopes, wantScopes)
	}

	verified, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("VerifyDelegationToken: %v", err)
	}
	if !reflect.DeepEqual(verified.Scopes, wantScopes) {
		t.Fatalf("verified scopes = %v, want %v", verified.Scopes, wantScopes)
	}
	for _, granted := range wantScopes {
		if !verified.HasScope(granted) {
			t.Fatalf("verified HasScope(%q) = false, want true", granted)
		}
	}
	for _, denied := range []collab.DelegationScope{
		collab.DelegationScopeDraftRead,
		collab.DelegationScopeDraftWrite,
		collab.DelegationScopeWikiPublish,
	} {
		if verified.HasScope(denied) {
			t.Fatalf("verified HasScope(%q) = true, want false", denied)
		}
	}

	got, err := delegations.GetDelegation(ctx, "user:alice", issued.Credential.DelegationID)
	if err != nil {
		t.Fatalf("GetDelegation: %v", err)
	}
	if !reflect.DeepEqual(got.Scopes, wantScopes) {
		t.Fatalf("GetDelegation scopes = %v, want %v", got.Scopes, wantScopes)
	}

	listed, err := delegations.ListDelegations(ctx, "user:alice")
	if err != nil {
		t.Fatalf("ListDelegations: %v", err)
	}
	if len(listed) != 1 || !reflect.DeepEqual(listed[0].Scopes, wantScopes) {
		t.Fatalf("ListDelegations = %+v, want one with scopes %v", listed, wantScopes)
	}

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer func() { _ = rawDB.Close() }()
	var scopesJSON string
	if err := rawDB.QueryRowContext(ctx, `SELECT scopes_json FROM delegation_credentials WHERE delegation_id = ?`, issued.Credential.DelegationID).Scan(&scopesJSON); err != nil {
		t.Fatalf("query scopes_json: %v", err)
	}
	if !strings.Contains(scopesJSON, `"events:poll"`) || !strings.Contains(scopesJSON, `"observation:write"`) {
		t.Fatalf("persisted scopes_json = %q, want both new scopes", scopesJSON)
	}

	revoked, err := delegations.RevokeDelegation(ctx, "user:alice", issued.Credential.DelegationID, now.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("RevokeDelegation: %v", err)
	}
	if revoked.RevokedAt == nil || !reflect.DeepEqual(revoked.Scopes, wantScopes) {
		t.Fatalf("RevokeDelegation = %+v, want revoked_at and scopes %v", revoked, wantScopes)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(6*time.Minute)); !errors.Is(err, collab.ErrDelegationRevoked) {
		t.Fatalf("VerifyDelegationToken after revoke = %v, want ErrDelegationRevoked", err)
	}
}

func TestSQLiteDelegationStore_UnknownScopesFailClosed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := collab.OpenSQLiteStore(ctx, filepath.Join(t.TempDir(), "collab.db"))
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	delegations := store.(collab.DelegationStore)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	for _, bad := range []collab.DelegationScope{
		"events:pol",
		"events:poll ",
		"observation:read",
		"observation:write ",
		"draft:rad",
		"wiki:published",
		"DRAFT:READ",
		"admin:all",
		"",
	} {
		_, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
			OwnerUserID: "user:alice",
			AgentID:     "agent:bot",
			Scopes:      []collab.DelegationScope{collab.DelegationScopeEventsPoll, bad},
			SpacePrefix: "/sales",
			Now:         now,
			ExpiresAt:   now.Add(time.Hour),
		})
		if !errors.Is(err, collab.ErrInvalidDelegation) {
			t.Fatalf("CreateDelegation with bad scope %q = %v, want ErrInvalidDelegation", bad, err)
		}
	}
	if _, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID: "user:alice",
		AgentID:     "agent:bot",
		SpacePrefix: "/sales",
		Now:         now,
		ExpiresAt:   now.Add(time.Hour),
	}); !errors.Is(err, collab.ErrInvalidDelegation) {
		t.Fatalf("CreateDelegation without scopes = %v, want ErrInvalidDelegation", err)
	}
	listed, err := delegations.ListDelegations(ctx, "user:alice")
	if err != nil {
		t.Fatalf("ListDelegations: %v", err)
	}
	if len(listed) != 0 {
		t.Fatalf("invalid scope requests persisted delegations: %+v", listed)
	}
}

func TestSQLiteDelegationStore_CorruptStoredScopesFailClosed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "collab.db")
	store, err := collab.OpenSQLiteStore(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	delegations := store.(collab.DelegationStore)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	issued, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID: "user:alice",
		AgentID:     "agent:bot",
		Scopes:      []collab.DelegationScope{collab.DelegationScopeEventsPoll},
		SpacePrefix: "/sales",
		Now:         now,
		ExpiresAt:   now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation: %v", err)
	}
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer func() { _ = rawDB.Close() }()
	if _, err := rawDB.ExecContext(ctx, `UPDATE delegation_credentials SET scopes_json = ? WHERE delegation_id = ?`,
		`["events:poll","events:pol"]`, issued.Credential.DelegationID); err != nil {
		t.Fatalf("corrupt scopes_json: %v", err)
	}

	if _, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(time.Minute)); !errors.Is(err, collab.ErrInvalidDelegation) {
		t.Fatalf("VerifyDelegationToken with corrupt scopes = %v, want ErrInvalidDelegation", err)
	}
	if _, err := delegations.GetDelegation(ctx, "user:alice", issued.Credential.DelegationID); !errors.Is(err, collab.ErrInvalidDelegation) {
		t.Fatalf("GetDelegation with corrupt scopes = %v, want ErrInvalidDelegation", err)
	}
	if _, err := delegations.ListDelegations(ctx, "user:alice"); !errors.Is(err, collab.ErrInvalidDelegation) {
		t.Fatalf("ListDelegations with corrupt scopes = %v, want ErrInvalidDelegation", err)
	}
}
