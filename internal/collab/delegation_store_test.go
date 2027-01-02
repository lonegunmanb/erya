package collab_test

import (
	"database/sql"
	"errors"
	"fmt"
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

func openSQLiteDelegationStoreForTest(t *testing.T) (collab.DelegationStore, *sql.DB) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "collab.db")
	store, err := collab.OpenSQLiteStore(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	t.Cleanup(func() { _ = rawDB.Close() })
	delegations, ok := store.(collab.DelegationStore)
	if !ok {
		t.Fatal("sqlite store does not implement DelegationStore")
	}
	return delegations, rawDB
}

func TestSQLiteDelegationStore_MultiPrefixNormalizationAndLegacyFallback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	delegations, _ := openSQLiteDelegationStoreForTest(t)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	issued, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:        "user:alice",
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes:  []string{"/sales/", "/sales", "/hr", "/sales/sub/"},
		WriteSpacePrefixes: []string{"/sales/", "/sales"},
		Now:                now,
		ExpiresAt:          now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation multi-prefix: %v", err)
	}
	wantRead := []string{"/sales", "/hr", "/sales/sub"}
	wantWrite := []string{"/sales"}
	if !reflect.DeepEqual(issued.Credential.ReadSpacePrefixes, wantRead) {
		t.Fatalf("issued read prefixes = %v, want %v", issued.Credential.ReadSpacePrefixes, wantRead)
	}
	if !reflect.DeepEqual(issued.Credential.WriteSpacePrefixes, wantWrite) {
		t.Fatalf("issued write prefixes = %v, want %v", issued.Credential.WriteSpacePrefixes, wantWrite)
	}
	verified, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("VerifyDelegationToken multi-prefix: %v", err)
	}
	if !reflect.DeepEqual(verified.ReadSpacePrefixes, wantRead) || !reflect.DeepEqual(verified.WriteSpacePrefixes, wantWrite) {
		t.Fatalf("verified prefixes = read %v write %v, want read %v write %v", verified.ReadSpacePrefixes, verified.WriteSpacePrefixes, wantRead, wantWrite)
	}
	if verified.LegacyPrefixInput {
		t.Fatalf("explicit multi-prefix credential marked as legacy prefix input: %+v", verified)
	}
	if !verified.CoversReadSpace("/sales/sub/child") || !verified.CoversReadSpace("/hr") {
		t.Fatalf("read coverage missing for multi-prefix token: %+v", verified)
	}
	if verified.CoversWriteSpace("/hr") || !verified.CoversWriteSpace("/sales/sub") {
		t.Fatalf("write coverage mismatch for multi-prefix token: %+v", verified)
	}

	legacy, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID: "user:alice",
		AgentID:     "agent:bot",
		Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead},
		SpacePrefix: "/legacy/",
		Now:         now,
		ExpiresAt:   now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation legacy SpacePrefix: %v", err)
	}
	if legacy.Credential.SpacePrefix != "/legacy" ||
		!reflect.DeepEqual(legacy.Credential.ReadSpacePrefixes, []string{"/legacy"}) ||
		!reflect.DeepEqual(legacy.Credential.WriteSpacePrefixes, []string{"/legacy"}) ||
		!legacy.Credential.LegacyPrefixInput {
		t.Fatalf("legacy credential prefixes = %+v, want SpacePrefix/read/write all /legacy", legacy.Credential)
	}

	readOnly, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:       "user:alice",
		AgentID:           "agent:skeptic",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes: []string{"/sales"},
		Now:               now,
		ExpiresAt:         now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation read-only: %v", err)
	}
	if len(readOnly.Credential.WriteSpacePrefixes) != 0 {
		t.Fatalf("read-only write prefixes = %v, want empty", readOnly.Credential.WriteSpacePrefixes)
	}
	if readOnly.Credential.LegacyPrefixInput {
		t.Fatalf("explicit read-only credential marked as legacy prefix input: %+v", readOnly.Credential)
	}
	if !readOnly.Credential.CoversReadSpace("/sales/child") || readOnly.Credential.CoversWriteSpace("/sales/child") {
		t.Fatalf("read-only coverage = read %v write %v, want read true write false",
			readOnly.Credential.CoversReadSpace("/sales/child"), readOnly.Credential.CoversWriteSpace("/sales/child"))
	}

	explicitEmpty, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:        "user:alice",
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftWrite},
		DraftID:            "drf_explicit_empty",
		ReadSpacePrefixes:  []string{},
		WriteSpacePrefixes: []string{},
		Now:                now,
		ExpiresAt:          now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation explicit-empty draft pin: %v", err)
	}
	if explicitEmpty.Credential.LegacyPrefixInput || len(explicitEmpty.Credential.ReadSpacePrefixes) != 0 ||
		len(explicitEmpty.Credential.WriteSpacePrefixes) != 0 {
		t.Fatalf("explicit-empty draft pin = %+v, want non-legacy with empty prefixes", explicitEmpty.Credential)
	}
	explicitEmptyVerified, err := delegations.VerifyDelegationToken(ctx, explicitEmpty.Token, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("VerifyDelegationToken explicit-empty draft pin: %v", err)
	}
	if explicitEmptyVerified.LegacyPrefixInput {
		t.Fatalf("verified explicit-empty draft pin marked legacy: %+v", explicitEmptyVerified)
	}

	legacyDraftPin, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID: "user:alice",
		AgentID:     "agent:bot",
		Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftWrite},
		DraftID:     "drf_legacy_pin_only",
		Now:         now,
		ExpiresAt:   now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation legacy draft pin: %v", err)
	}
	if !legacyDraftPin.Credential.LegacyPrefixInput {
		t.Fatalf("legacy draft pin = %+v, want LegacyPrefixInput=true", legacyDraftPin.Credential)
	}
	legacyDraftPinVerified, err := delegations.VerifyDelegationToken(ctx, legacyDraftPin.Token, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("VerifyDelegationToken legacy draft pin: %v", err)
	}
	if !legacyDraftPinVerified.LegacyPrefixInput {
		t.Fatalf("verified legacy draft pin marked non-legacy: %+v", legacyDraftPinVerified)
	}

	for _, tc := range []struct {
		name  string
		read  []string
		write []string
	}{
		{"invalid_relative_read", []string{"sales"}, nil},
		{"invalid_traversal_read", []string{"/sales/../hr"}, nil},
		{"empty_read_entry", []string{""}, nil},
		{"uppercase_read", []string{"/Sales"}, nil},
		{"case_target_write", nil, []string{"/sales@case-q1"}},
		{"overlength_read", []string{"/" + strings.Repeat("a", 256)}, nil},
	} {
		_, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead},
			ReadSpacePrefixes:  tc.read,
			WriteSpacePrefixes: tc.write,
			Now:                now,
			ExpiresAt:          now.Add(time.Hour),
		})
		if !errors.Is(err, collab.ErrInvalidDelegation) {
			t.Fatalf("%s: CreateDelegation error = %v, want ErrInvalidDelegation", tc.name, err)
		}
	}

	split, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:        "user:alice",
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/hr"},
		Now:                now,
		ExpiresAt:          now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation split read/write: %v", err)
	}
	if !split.Credential.CoversReadSpace("/sales/x") || split.Credential.CoversReadSpace("/hr/x") ||
		!split.Credential.CoversWriteSpace("/hr/x") || split.Credential.CoversWriteSpace("/sales/x") {
		t.Fatalf("split read/write coverage = read(/sales)=%v read(/hr)=%v write(/hr)=%v write(/sales)=%v",
			split.Credential.CoversReadSpace("/sales/x"), split.Credential.CoversReadSpace("/hr/x"),
			split.Credential.CoversWriteSpace("/hr/x"), split.Credential.CoversWriteSpace("/sales/x"))
	}
	splitReloaded, err := delegations.GetDelegation(ctx, "user:alice", split.Credential.DelegationID)
	if err != nil {
		t.Fatalf("GetDelegation split read/write: %v", err)
	}
	if !reflect.DeepEqual(splitReloaded.ReadSpacePrefixes, []string{"/sales"}) ||
		!reflect.DeepEqual(splitReloaded.WriteSpacePrefixes, []string{"/hr"}) {
		t.Fatalf("split reloaded prefixes = read %v write %v, want read [/sales] write [/hr]",
			splitReloaded.ReadSpacePrefixes, splitReloaded.WriteSpacePrefixes)
	}
	splitVerified, err := delegations.VerifyDelegationToken(ctx, split.Token, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("VerifyDelegationToken split read/write: %v", err)
	}
	if !reflect.DeepEqual(splitVerified.ReadSpacePrefixes, []string{"/sales"}) ||
		!reflect.DeepEqual(splitVerified.WriteSpacePrefixes, []string{"/hr"}) {
		t.Fatalf("split verified prefixes = read %v write %v, want read [/sales] write [/hr]",
			splitVerified.ReadSpacePrefixes, splitVerified.WriteSpacePrefixes)
	}
	splitChild, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:        "user:alice",
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes:  []string{"/sales/team"},
		WriteSpacePrefixes: []string{"/hr/audit"},
		ParentDelegationID: split.Credential.DelegationID,
		Now:                now,
		ExpiresAt:          now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation narrower split child: %v", err)
	}
	splitChildReloaded, err := delegations.GetDelegation(ctx, "user:alice", splitChild.Credential.DelegationID)
	if err != nil {
		t.Fatalf("GetDelegation narrower split child: %v", err)
	}
	if !reflect.DeepEqual(splitChildReloaded.ReadSpacePrefixes, []string{"/sales/team"}) ||
		!reflect.DeepEqual(splitChildReloaded.WriteSpacePrefixes, []string{"/hr/audit"}) {
		t.Fatalf("split child reloaded prefixes = read %v write %v, want read [/sales/team] write [/hr/audit]",
			splitChildReloaded.ReadSpacePrefixes, splitChildReloaded.WriteSpacePrefixes)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, splitChild.Token, now.Add(time.Minute)); err != nil {
		t.Fatalf("VerifyDelegationToken narrower split child: %v", err)
	}

	tooMany := make([]string, 0, 65)
	for i := range 65 {
		tooMany = append(tooMany, fmt.Sprintf("/space-%02d", i))
	}
	if _, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:       "user:alice",
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes: tooMany,
		Now:               now,
		ExpiresAt:         now.Add(time.Hour),
	}); !errors.Is(err, collab.ErrInvalidDelegation) {
		t.Fatalf("65 prefixes error = %v, want ErrInvalidDelegation", err)
	}
	if _, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:       "user:alice",
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes: tooMany[:64],
		Now:               now,
		ExpiresAt:         now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("64 prefixes error = %v, want nil", err)
	}
}

func TestSQLiteDelegationStore_ChildAttenuationAndDepthLimit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	delegations, rawDB := openSQLiteDelegationStoreForTest(t)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	root, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:        "user:alice",
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite, collab.DelegationScopeEventsPoll},
		ReadSpacePrefixes:  []string{"/sales", "/sales-other"},
		WriteSpacePrefixes: []string{"/sales"},
		Now:                now,
		ExpiresAt:          now.Add(2 * time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation root: %v", err)
	}
	child, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:        "user:alice",
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales/sub"},
		ParentDelegationID: root.Credential.DelegationID,
		Now:                now,
		ExpiresAt:          now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation attenuated child: %v", err)
	}
	if child.Credential.ParentDelegationID != root.Credential.DelegationID || child.Credential.Depth != 1 {
		t.Fatalf("child lineage = parent %q depth %d, want parent %q depth 1",
			child.Credential.ParentDelegationID, child.Credential.Depth, root.Credential.DelegationID)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, child.Token, now.Add(time.Minute)); err != nil {
		t.Fatalf("VerifyDelegationToken child: %v", err)
	}

	for _, tc := range []struct {
		name      string
		parentID  string
		scopes    []collab.DelegationScope
		read      []string
		write     []string
		expiresAt time.Time
		now       time.Time
	}{
		{
			name: "widened_scope", parentID: root.Credential.DelegationID,
			scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeWikiPublish},
			read:   []string{"/sales"}, write: []string{"/sales"}, expiresAt: now.Add(time.Hour), now: now,
		},
		{
			name: "widened_read", parentID: root.Credential.DelegationID,
			scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead},
			read:   []string{"/hr"}, write: nil, expiresAt: now.Add(time.Hour), now: now,
		},
		{
			name: "widened_write", parentID: root.Credential.DelegationID,
			scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
			read:   []string{"/sales", "/sales-other"}, write: []string{"/sales-other"}, expiresAt: now.Add(time.Hour), now: now,
		},
		{
			name: "widened_expiry", parentID: root.Credential.DelegationID,
			scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead},
			read:   []string{"/sales"}, write: nil, expiresAt: now.Add(3 * time.Hour), now: now,
		},
		{
			name: "missing_parent", parentID: "dlg-missing",
			scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead},
			read:   []string{"/sales"}, write: nil, expiresAt: now.Add(time.Hour), now: now,
		},
		{
			name: "dropped_read_scope", parentID: root.Credential.DelegationID,
			scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead},
			read:   nil, write: nil, expiresAt: now.Add(time.Hour), now: now,
		},
		{
			name: "write_scope_empty_writes", parentID: root.Credential.DelegationID,
			scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
			read:   []string{"/sales"}, write: nil, expiresAt: now.Add(time.Hour), now: now,
		},
		{
			name: "events_poll_empty_read", parentID: root.Credential.DelegationID,
			scopes: []collab.DelegationScope{collab.DelegationScopeEventsPoll},
			read:   nil, write: nil, expiresAt: now.Add(time.Hour), now: now,
		},
	} {
		_, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             tc.scopes,
			ReadSpacePrefixes:  tc.read,
			WriteSpacePrefixes: tc.write,
			ParentDelegationID: tc.parentID,
			Now:                tc.now,
			ExpiresAt:          tc.expiresAt,
		})
		if !errors.Is(err, collab.ErrInvalidDelegation) {
			t.Fatalf("%s: CreateDelegation error = %v, want ErrInvalidDelegation", tc.name, err)
		}
	}

	for _, tc := range []struct {
		name   string
		scopes []collab.DelegationScope
	}{
		{"narrowed_draft_read_empty_writes", []collab.DelegationScope{collab.DelegationScopeDraftRead}},
		{"narrowed_events_poll_empty_writes", []collab.DelegationScope{collab.DelegationScopeEventsPoll}},
	} {
		issued, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             tc.scopes,
			ReadSpacePrefixes:  []string{"/sales/team"},
			ParentDelegationID: root.Credential.DelegationID,
			Now:                now,
			ExpiresAt:          now.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("%s: CreateDelegation error = %v, want nil", tc.name, err)
		}
		if len(issued.Credential.WriteSpacePrefixes) != 0 {
			t.Fatalf("%s: write prefixes = %v, want empty", tc.name, issued.Credential.WriteSpacePrefixes)
		}
		if _, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(time.Minute)); err != nil {
			t.Fatalf("%s: VerifyDelegationToken error = %v", tc.name, err)
		}
	}

	draftPinnedRoot, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:       "user:alice",
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
		DraftID:           "drf_pinnedroot",
		ReadSpacePrefixes: []string{"/sales"},
		Now:               now,
		ExpiresAt:         now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation draft-pinned root: %v", err)
	}
	if _, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:        "user:alice",
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead},
		DraftID:            "drf_pinnedroot",
		ReadSpacePrefixes:  []string{"/sales-other"},
		ParentDelegationID: draftPinnedRoot.Credential.DelegationID,
		Now:                now,
		ExpiresAt:          now.Add(time.Hour),
	}); !errors.Is(err, collab.ErrInvalidDelegation) {
		t.Fatalf("draft-pinned child with no prefix intersection error = %v, want ErrInvalidDelegation", err)
	}

	expiringParent, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:       "user:alice",
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes: []string{"/sales"},
		Now:               now,
		ExpiresAt:         now.Add(10 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateDelegation expiring parent: %v", err)
	}
	if _, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:        "user:alice",
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes:  []string{"/sales"},
		ParentDelegationID: expiringParent.Credential.DelegationID,
		Now:                now.Add(20 * time.Minute),
		ExpiresAt:          now.Add(30 * time.Minute),
	}); !errors.Is(err, collab.ErrInvalidDelegation) || !errors.Is(err, collab.ErrDelegationExpired) {
		t.Fatalf("child of expired parent error = %v, want ErrInvalidDelegation and ErrDelegationExpired", err)
	}

	if _, err := delegations.RevokeDelegation(ctx, "user:alice", child.Credential.DelegationID, now.Add(5*time.Minute)); err != nil {
		t.Fatalf("RevokeDelegation child: %v", err)
	}
	if _, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:        "user:alice",
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes:  []string{"/sales/sub"},
		ParentDelegationID: child.Credential.DelegationID,
		Now:                now.Add(6 * time.Minute),
		ExpiresAt:          now.Add(50 * time.Minute),
	}); !errors.Is(err, collab.ErrInvalidDelegation) || !errors.Is(err, collab.ErrDelegationRevoked) {
		t.Fatalf("child of revoked parent error = %v, want ErrInvalidDelegation and ErrDelegationRevoked", err)
	}

	previous := root
	for depth := 1; depth <= 8; depth++ {
		next, createErr := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             previous.Credential.Scopes,
			ReadSpacePrefixes:  previous.Credential.ReadSpacePrefixes,
			WriteSpacePrefixes: previous.Credential.WriteSpacePrefixes,
			ParentDelegationID: previous.Credential.DelegationID,
			Now:                now,
			ExpiresAt:          now.Add(time.Hour),
		})
		if createErr != nil {
			t.Fatalf("CreateDelegation depth %d: %v", depth, createErr)
		}
		if next.Credential.Depth != depth {
			t.Fatalf("depth %d credential depth = %d", depth, next.Credential.Depth)
		}
		previous = next
	}
	if _, err := delegations.VerifyDelegationToken(ctx, previous.Token, now.Add(time.Minute)); err != nil {
		t.Fatalf("VerifyDelegationToken depth 8: %v", err)
	}
	if _, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:        "user:alice",
		AgentID:            "agent:bot",
		Scopes:             previous.Credential.Scopes,
		ReadSpacePrefixes:  previous.Credential.ReadSpacePrefixes,
		WriteSpacePrefixes: previous.Credential.WriteSpacePrefixes,
		ParentDelegationID: previous.Credential.DelegationID,
		Now:                now,
		ExpiresAt:          now.Add(time.Hour),
	}); !errors.Is(err, collab.ErrInvalidDelegation) {
		t.Fatalf("depth 9 child error = %v, want ErrInvalidDelegation", err)
	}

	if _, err := rawDB.ExecContext(ctx, `UPDATE delegation_credentials SET delegation_depth = 9 WHERE delegation_id = ?`,
		previous.Credential.DelegationID); err != nil {
		t.Fatalf("tamper delegation depth: %v", err)
	}
	if _, err := delegations.GetDelegation(ctx, "user:alice", previous.Credential.DelegationID); !errors.Is(err, collab.ErrInvalidDelegation) {
		t.Fatalf("GetDelegation with tampered depth = %v, want ErrInvalidDelegation", err)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, previous.Token, now.Add(time.Minute)); !errors.Is(err, collab.ErrInvalidDelegation) {
		t.Fatalf("VerifyDelegationToken with tampered depth = %v, want ErrInvalidDelegation", err)
	}
}

func TestSQLiteDelegationStore_CascadingParentRevocation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	delegations, rawDB := openSQLiteDelegationStoreForTest(t)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	create := func(parentID string, expiresAt time.Time) collab.IssuedDelegation {
		t.Helper()
		issued, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/sales"},
			ParentDelegationID: parentID,
			Now:                now,
			ExpiresAt:          expiresAt,
		})
		if err != nil {
			t.Fatalf("CreateDelegation parent=%q: %v", parentID, err)
		}
		return issued
	}

	root := create("", now.Add(time.Hour))
	child := create(root.Credential.DelegationID, now.Add(time.Hour))
	grandchild := create(child.Credential.DelegationID, now.Add(time.Hour))
	siblingRoot := create("", now.Add(time.Hour))
	siblingChild := create(siblingRoot.Credential.DelegationID, now.Add(time.Hour))

	revoked, err := delegations.RevokeDelegation(ctx, "user:alice", root.Credential.DelegationID, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("RevokeDelegation root: %v", err)
	}
	if revoked.RevokedAt == nil {
		t.Fatalf("RevokeDelegation root missing revoked_at: %+v", revoked)
	}
	for name, token := range map[string]string{
		"root":       root.Token,
		"child":      child.Token,
		"grandchild": grandchild.Token,
	} {
		if _, err := delegations.VerifyDelegationToken(ctx, token, now.Add(2*time.Minute)); !errors.Is(err, collab.ErrDelegationRevoked) {
			t.Fatalf("VerifyDelegationToken(%s) after parent revoke = %v, want ErrDelegationRevoked", name, err)
		}
	}
	for name, id := range map[string]string{
		"child":      child.Credential.DelegationID,
		"grandchild": grandchild.Credential.DelegationID,
	} {
		cred, err := delegations.GetDelegation(ctx, "user:alice", id)
		if err != nil {
			t.Fatalf("GetDelegation(%s): %v", name, err)
		}
		if cred.RevokedAt == nil {
			t.Fatalf("cascaded %s missing revoked_at: %+v", name, cred)
		}
	}
	for name, token := range map[string]string{
		"sibling_root":  siblingRoot.Token,
		"sibling_child": siblingChild.Token,
	} {
		if _, err := delegations.VerifyDelegationToken(ctx, token, now.Add(2*time.Minute)); err != nil {
			t.Fatalf("VerifyDelegationToken(%s) unexpectedly failed: %v", name, err)
		}
	}

	missedRoot := create("", now.Add(time.Hour))
	missedChild := create(missedRoot.Credential.DelegationID, now.Add(time.Hour))
	if _, err := delegations.RevokeDelegation(ctx, "user:alice", missedRoot.Credential.DelegationID, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("RevokeDelegation missedRoot: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `UPDATE delegation_credentials SET revoked_at = '' WHERE delegation_id = ?`,
		missedChild.Credential.DelegationID); err != nil {
		t.Fatalf("clear cascaded revoked_at: %v", err)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, missedChild.Token, now.Add(3*time.Minute)); !errors.Is(err, collab.ErrDelegationRevoked) {
		t.Fatalf("VerifyDelegationToken with missed cascade = %v, want ErrDelegationRevoked", err)
	}

	middleRoot := create("", now.Add(time.Hour))
	middleChild := create(middleRoot.Credential.DelegationID, now.Add(time.Hour))
	middleGrandchild := create(middleChild.Credential.DelegationID, now.Add(time.Hour))
	if _, err := delegations.RevokeDelegation(ctx, "user:alice", middleChild.Credential.DelegationID, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("RevokeDelegation middle: %v", err)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, middleRoot.Token, now.Add(3*time.Minute)); err != nil {
		t.Fatalf("VerifyDelegationToken(middle root) = %v, want nil", err)
	}
	for name, token := range map[string]string{
		"middle_child":      middleChild.Token,
		"middle_grandchild": middleGrandchild.Token,
	} {
		if _, err := delegations.VerifyDelegationToken(ctx, token, now.Add(3*time.Minute)); !errors.Is(err, collab.ErrDelegationRevoked) {
			t.Fatalf("VerifyDelegationToken(%s) after middle revoke = %v, want ErrDelegationRevoked", name, err)
		}
	}
}

func TestSQLiteDelegationStore_CorruptStoredPrefixesAndLineageFailClosed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	delegations, rawDB := openSQLiteDelegationStoreForTest(t)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	issued, err := delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID:        "user:alice",
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales"},
		Now:                now,
		ExpiresAt:          now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `UPDATE delegation_credentials SET read_space_prefixes_json = ? WHERE delegation_id = ?`,
		`["/sales/../hr"]`, issued.Credential.DelegationID); err != nil {
		t.Fatalf("corrupt read prefixes: %v", err)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(time.Minute)); !errors.Is(err, collab.ErrInvalidDelegation) {
		t.Fatalf("VerifyDelegationToken corrupt read prefixes = %v, want ErrInvalidDelegation", err)
	}
	if _, err := delegations.GetDelegation(ctx, "user:alice", issued.Credential.DelegationID); !errors.Is(err, collab.ErrInvalidDelegation) {
		t.Fatalf("GetDelegation corrupt read prefixes = %v, want ErrInvalidDelegation", err)
	}
	if _, err := rawDB.ExecContext(ctx, `UPDATE delegation_credentials SET read_space_prefixes_json = ?, write_space_prefixes_json = ? WHERE delegation_id = ?`,
		`["/sales"]`, `["/hr"]`, issued.Credential.DelegationID); err != nil {
		t.Fatalf("split stored prefixes: %v", err)
	}
	splitStored, err := delegations.GetDelegation(ctx, "user:alice", issued.Credential.DelegationID)
	if err != nil {
		t.Fatalf("GetDelegation split stored prefixes = %v, want nil", err)
	}
	if !reflect.DeepEqual(splitStored.ReadSpacePrefixes, []string{"/sales"}) ||
		!reflect.DeepEqual(splitStored.WriteSpacePrefixes, []string{"/hr"}) {
		t.Fatalf("split stored prefixes = read %v write %v, want read [/sales] write [/hr]",
			splitStored.ReadSpacePrefixes, splitStored.WriteSpacePrefixes)
	}
	for _, corrupt := range []string{`["/Sales"]`, `["/sales@case-q1"]`, `["/` + strings.Repeat("a", 256) + `"]`} {
		if _, err := rawDB.ExecContext(ctx, `UPDATE delegation_credentials SET read_space_prefixes_json = ?, write_space_prefixes_json = ? WHERE delegation_id = ?`,
			`["/sales"]`, corrupt, issued.Credential.DelegationID); err != nil {
			t.Fatalf("corrupt write prefixes %s: %v", corrupt, err)
		}
		if _, err := delegations.GetDelegation(ctx, "user:alice", issued.Credential.DelegationID); !errors.Is(err, collab.ErrInvalidDelegation) {
			t.Fatalf("GetDelegation corrupt write prefix %s = %v, want ErrInvalidDelegation", corrupt, err)
		}
	}
	if _, err := rawDB.ExecContext(ctx, `UPDATE delegation_credentials SET read_space_prefixes_json = ?, write_space_prefixes_json = ?, parent_delegation_id = ?, delegation_depth = 1 WHERE delegation_id = ?`,
		`["/sales"]`, `["/sales"]`, "dlg-missing", issued.Credential.DelegationID); err != nil {
		t.Fatalf("corrupt lineage: %v", err)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(time.Minute)); !errors.Is(err, collab.ErrInvalidDelegation) {
		t.Fatalf("VerifyDelegationToken missing parent = %v, want ErrInvalidDelegation", err)
	}
}
