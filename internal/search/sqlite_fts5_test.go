package search_test

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/search"
)

func openTestBackend(t *testing.T, dbPath string) *search.SQLiteFTS5Backend {
	t.Helper()
	b, err := search.OpenSQLiteFTS5(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteFTS5(%q) error: %v", dbPath, err)
	}
	t.Cleanup(func() {
		if closeErr := b.Close(); closeErr != nil {
			t.Errorf("Close() error: %v", closeErr)
		}
	})
	return b
}

func mustUpsert(t *testing.T, b *search.SQLiteFTS5Backend, docs ...search.SearchDocument) {
	t.Helper()
	if err := b.UpsertDocuments(context.Background(), docs); err != nil {
		t.Fatalf("UpsertDocuments error: %v", err)
	}
}

func mustQuery(t *testing.T, b *search.SQLiteFTS5Backend, q search.SearchQuery) search.SearchResponse {
	t.Helper()
	resp, err := b.Query(context.Background(), q)
	if err != nil {
		t.Fatalf("Query(%+v) error: %v", q, err)
	}
	if resp.Hits == nil {
		t.Fatalf("Query(%+v) returned nil Hits, want non-nil slice", q)
	}
	return resp
}

func hitIDs(hits []search.SearchHit) []string {
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.DocID
	}
	return ids
}

func assertHitOrdering(t *testing.T, hits []search.SearchHit) {
	t.Helper()
	for i := 1; i < len(hits); i++ {
		prev, cur := hits[i-1], hits[i]
		if prev.Score < cur.Score {
			t.Fatalf("hits not ordered by descending score: %v", hitIDs(hits))
		}
		if prev.Score == cur.Score && prev.DocID > cur.DocID {
			t.Fatalf("equal-score hits not ordered by ascending doc_id: %v", hitIDs(hits))
		}
	}
}

func TestSQLiteFTS5_ChineseEnglishAndExactIDSearch(t *testing.T) {
	t.Parallel()
	b := openTestBackend(t, ":memory:")
	mustUpsert(t, b,
		search.SearchDocument{
			DocID: "doc_cn", SpacePath: "/knowledge", Kind: search.DocObservation,
			EntityID: "ent_suitcase", Title: "现场记录", Body: "晚上八点黑色手提箱",
			RevID: 7, UpdatedCursor: 10,
		},
		search.SearchDocument{
			DocID: "doc_en", SpacePath: "/legal", Kind: search.DocEntity,
			EntityID: "ent_waiver", Title: "custody_waiver", Body: "signed custody_waiver form",
			RevID: 8, UpdatedCursor: 11,
		},
		search.SearchDocument{
			DocID: "doc_obs_a", SpacePath: "/ops", Kind: search.DocObservation,
			Title: "obs_w1", Body: "observation obs_w1 record",
			RevID: 9, UpdatedCursor: 12,
		},
		search.SearchDocument{
			DocID: "doc_obs_b", SpacePath: "/ops", Kind: search.DocObservation,
			Title: "obs_w1 secondary", Body: "another obs_w1 record",
			RevID: 10, UpdatedCursor: 13,
		},
	)

	cn := mustQuery(t, b, search.SearchQuery{
		Query: "黑色手提箱", AllowedSpacePrefixes: []string{"/"},
	})
	if len(cn.Hits) != 1 || cn.Hits[0].DocID != "doc_cn" {
		t.Fatalf("Chinese query hits = %+v, want only doc_cn", cn.Hits)
	}
	if cn.Hits[0].SpacePath != "/knowledge" || cn.Hits[0].Kind != search.DocObservation ||
		cn.Hits[0].EntityID != "ent_suitcase" || cn.Hits[0].RevID != 7 {
		t.Fatalf("Chinese hit metadata = %+v", cn.Hits[0])
	}
	if !strings.Contains(cn.Hits[0].Snippet, "黑色手提箱") {
		t.Fatalf("Chinese hit snippet = %q, want it to contain query", cn.Hits[0].Snippet)
	}

	en := mustQuery(t, b, search.SearchQuery{
		Query: "custody_waiver", AllowedSpacePrefixes: []string{"/"},
	})
	if len(en.Hits) != 1 || en.Hits[0].DocID != "doc_en" {
		t.Fatalf("English query hits = %+v, want only doc_en", en.Hits)
	}

	idQuery := search.SearchQuery{Query: "obs_w1", AllowedSpacePrefixes: []string{"/"}}
	first := mustQuery(t, b, idQuery)
	if len(first.Hits) != 2 {
		t.Fatalf("exact ID query hits = %v, want 2 hits", hitIDs(first.Hits))
	}
	seen := map[string]bool{}
	for _, h := range first.Hits {
		seen[h.DocID] = true
	}
	if !seen["doc_obs_a"] || !seen["doc_obs_b"] {
		t.Fatalf("exact ID query hits = %v, want doc_obs_a and doc_obs_b", hitIDs(first.Hits))
	}
	assertHitOrdering(t, first.Hits)
	for i := 0; i < 3; i++ {
		again := mustQuery(t, b, idQuery)
		for j := range first.Hits {
			if again.Hits[j].DocID != first.Hits[j].DocID || again.Hits[j].Score != first.Hits[j].Score {
				t.Fatalf("non-deterministic ordering: %+v vs %+v", first.Hits, again.Hits)
			}
		}
	}

	entityOnly := mustQuery(t, b, search.SearchQuery{
		Query: "obs_w1", AllowedSpacePrefixes: []string{"/"},
		Kinds: []search.DocumentKind{search.DocEntity},
	})
	if len(entityOnly.Hits) != 0 {
		t.Fatalf("kind-filtered query hits = %+v, want none", entityOnly.Hits)
	}
	obsOnly := mustQuery(t, b, search.SearchQuery{
		Query: "obs_w1", AllowedSpacePrefixes: []string{"/"},
		Kinds: []search.DocumentKind{search.DocObservation},
	})
	if len(obsOnly.Hits) != 2 {
		t.Fatalf("observation kind query hits = %v, want 2", hitIDs(obsOnly.Hits))
	}
}

func TestSQLiteFTS5_EnglishStemMatching(t *testing.T) {
	t.Parallel()
	b := openTestBackend(t, ":memory:")
	mustUpsert(t, b,
		search.SearchDocument{
			DocID: "stem_lemma", SpacePath: "/knowledge", Kind: search.DocObservation,
			Title: "run", Body: "the team run a review", UpdatedCursor: 1,
		},
		search.SearchDocument{
			DocID: "stem_inflected", SpacePath: "/knowledge", Kind: search.DocObservation,
			Title: "running", Body: "reviewing the reviewed records", UpdatedCursor: 2,
		},
		search.SearchDocument{
			DocID: "stem_plural", SpacePath: "/knowledge", Kind: search.DocObservation,
			Title: "studies", Body: "walked and boxes", UpdatedCursor: 3,
		},
		search.SearchDocument{
			DocID: "stem_unrelated", SpacePath: "/knowledge", Kind: search.DocObservation,
			Title: "approval", Body: "unrelated content", UpdatedCursor: 4,
		},
		search.SearchDocument{
			DocID: "stem_id", SpacePath: "/knowledge", Kind: search.DocObservation,
			Title: "obs_w1", Body: "identifier obs_w1 100% marker", UpdatedCursor: 5,
		},
	)

	cases := []struct {
		name  string
		query string
		want  []string
	}{
		{name: "gerund matches lemma", query: "running", want: []string{"stem_inflected", "stem_lemma"}},
		{name: "third person matches lemma", query: "runs", want: []string{"stem_inflected", "stem_lemma"}},
		{name: "lemma matches inflected", query: "run", want: []string{"stem_inflected", "stem_lemma"}},
		{name: "review gerund", query: "reviewing", want: []string{"stem_inflected", "stem_lemma"}},
		{name: "review past", query: "reviewed", want: []string{"stem_inflected", "stem_lemma"}},
		{name: "review lemma", query: "review", want: []string{"stem_inflected", "stem_lemma"}},
		{name: "ies plural matches lemma", query: "studies", want: []string{"stem_plural"}},
		{name: "lemma matches ies plural", query: "study", want: []string{"stem_plural"}},
		{name: "past matches studies", query: "studied", want: []string{"stem_plural"}},
		{name: "past walk", query: "walked", want: []string{"stem_plural"}},
		{name: "gerund walk", query: "walking", want: []string{"stem_plural"}},
		{name: "boxes plural", query: "boxes", want: []string{"stem_plural"}},
		{name: "box lemma", query: "box", want: []string{"stem_plural"}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp := mustQuery(t, b, search.SearchQuery{
				Query: tc.query, AllowedSpacePrefixes: []string{"/knowledge"},
			})
			assertHitOrdering(t, resp.Hits)
			if len(resp.Hits) != len(tc.want) {
				t.Fatalf("query %q hits = %v, want %v", tc.query, hitIDs(resp.Hits), tc.want)
			}
			got := make(map[string]bool, len(resp.Hits))
			for _, h := range resp.Hits {
				got[h.DocID] = true
			}
			for _, wantID := range tc.want {
				if !got[wantID] {
					t.Fatalf("query %q missing %q (all=%v)", tc.query, wantID, hitIDs(resp.Hits))
				}
			}
		})
	}

	exactID := mustQuery(t, b, search.SearchQuery{
		Query: "obs_w1", AllowedSpacePrefixes: []string{"/knowledge"},
	})
	if len(exactID.Hits) != 1 || exactID.Hits[0].DocID != "stem_id" {
		t.Fatalf("exact ID query hits = %v, want only stem_id", hitIDs(exactID.Hits))
	}
	punct := mustQuery(t, b, search.SearchQuery{
		Query: "100% marker", AllowedSpacePrefixes: []string{"/knowledge"},
	})
	if len(punct.Hits) != 1 || punct.Hits[0].DocID != "stem_id" {
		t.Fatalf("punctuation query hits = %v, want only stem_id", hitIDs(punct.Hits))
	}
}

func TestSQLiteFTS5_UpsertIdempotencyAndUnderscorePrefix(t *testing.T) {
	t.Parallel()
	b := openTestBackend(t, ":memory:")
	mustUpsert(t, b,
		search.SearchDocument{
			DocID: "same_doc", SpacePath: "/team_alpha", Kind: search.DocEntity,
			Title: "before", Body: "obsolete_marker", UpdatedCursor: 1,
		},
		search.SearchDocument{
			DocID: "wildcard_probe", SpacePath: "/teamxalpha", Kind: search.DocEntity,
			Title: "probe", Body: "ops_marker", UpdatedCursor: 2,
		},
		search.SearchDocument{
			DocID: "real_team", SpacePath: "/team_alpha", Kind: search.DocEntity,
			Title: "real", Body: "ops_marker", UpdatedCursor: 3,
		},
	)
	mustUpsert(t, b, search.SearchDocument{
		DocID: "same_doc", SpacePath: "/team_alpha", Kind: search.DocEntity,
		Title: "after", Body: "fresh_marker", UpdatedCursor: 4,
	})
	old := mustQuery(t, b, search.SearchQuery{
		Query: "obsolete_marker", AllowedSpacePrefixes: []string{"/"},
	})
	if len(old.Hits) != 0 {
		t.Fatalf("stale content still searchable after upsert: %v", hitIDs(old.Hits))
	}
	fresh := mustQuery(t, b, search.SearchQuery{
		Query: "fresh_marker", AllowedSpacePrefixes: []string{"/team_alpha"},
	})
	if len(fresh.Hits) != 1 || fresh.Hits[0].DocID != "same_doc" || fresh.Hits[0].Title != "after" {
		t.Fatalf("fresh upsert hits = %+v, want same_doc with updated title", fresh.Hits)
	}
	underscore := mustQuery(t, b, search.SearchQuery{
		Query: "ops_marker", AllowedSpacePrefixes: []string{"/team_alpha"},
	})
	if len(underscore.Hits) != 1 || underscore.Hits[0].DocID != "real_team" {
		t.Fatalf("underscore prefix escaping hits = %v, want only real_team", hitIDs(underscore.Hits))
	}
}

func TestSQLiteFTS5_PreQueryVaultFenceTrimmingAndRegrantedChild(t *testing.T) {
	t.Parallel()
	b := openTestBackend(t, ":memory:")
	mustUpsert(t, b,
		search.SearchDocument{
			DocID: "doc_hr_high_score", SpacePath: "/internal/hr", Kind: search.DocObservation,
			Title: "salary_policy", Body: "salary_policy salary_policy salary_policy",
			UpdatedCursor: 1,
		},
		search.SearchDocument{
			DocID: "doc_hr_secret", SpacePath: "/internal/hr/secret", Kind: search.DocObservation,
			Title: "secret", Body: "salary_policy confidential", UpdatedCursor: 2,
		},
		search.SearchDocument{
			DocID: "doc_public_jobs", SpacePath: "/internal/hr/public_jobs", Kind: search.DocObservation,
			Title: "jobs", Body: "salary_policy public", UpdatedCursor: 3,
		},
		search.SearchDocument{
			DocID: "doc_internal", SpacePath: "/internal", Kind: search.DocObservation,
			Title: "handbook", Body: "salary_policy overview", UpdatedCursor: 4,
		},
		search.SearchDocument{
			DocID: "doc_other", SpacePath: "/internal/other", Kind: search.DocObservation,
			Title: "other", Body: "salary_policy notes", UpdatedCursor: 5,
		},
	)

	resp := mustQuery(t, b, search.SearchQuery{
		Query:                    "salary_policy",
		AllowedSpacePrefixes:     []string{"/internal", "/internal/hr/public_jobs"},
		DeniedVaultFencePrefixes: []string{"/internal/hr"},
	})
	got := map[string]bool{}
	for _, h := range resp.Hits {
		got[h.DocID] = true
		if h.SpacePath == "/internal/hr" || h.SpacePath == "/internal/hr/secret" {
			t.Fatalf("vault-fenced hit leaked: %+v", h)
		}
	}
	for _, want := range []string{"doc_internal", "doc_other", "doc_public_jobs"} {
		if !got[want] {
			t.Fatalf("missing expected hit %q in %v", want, hitIDs(resp.Hits))
		}
	}
	if got["doc_hr_high_score"] || got["doc_hr_secret"] {
		t.Fatalf("denied vault-fenced docs leaked in %v", hitIDs(resp.Hits))
	}

	limited := mustQuery(t, b, search.SearchQuery{
		Query:                    "salary_policy",
		Limit:                    1,
		AllowedSpacePrefixes:     []string{"/internal", "/internal/hr/public_jobs"},
		DeniedVaultFencePrefixes: []string{"/internal/hr"},
	})
	if len(limited.Hits) != 1 {
		t.Fatalf("limited hits = %v, want exactly 1", hitIDs(limited.Hits))
	}
	if limited.Hits[0].SpacePath == "/internal/hr" || limited.Hits[0].SpacePath == "/internal/hr/secret" {
		t.Fatalf("pre-query scope trimming failed; LIMIT was consumed by fenced row: %+v", limited.Hits[0])
	}

	withoutRegrant := mustQuery(t, b, search.SearchQuery{
		Query:                    "salary_policy",
		AllowedSpacePrefixes:     []string{"/internal"},
		DeniedVaultFencePrefixes: []string{"/internal/hr"},
	})
	for _, h := range withoutRegrant.Hits {
		if h.SpacePath == "/internal/hr" || h.SpacePath == "/internal/hr/public_jobs" || h.SpacePath == "/internal/hr/secret" {
			t.Fatalf("without regrant, fenced descendant leaked: %+v", h)
		}
	}
}

func TestSQLiteFTS5_CheckpointPersistenceAcrossReopen(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "search.db")

	b, err := search.OpenSQLiteFTS5(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteFTS5 initial error: %v", err)
	}
	if err := b.UpsertDocuments(context.Background(), []search.SearchDocument{{
		DocID: "persist_doc", SpacePath: "/persist", Kind: search.DocEntity,
		Title: "持久化文档", Body: "persistent searchable content", UpdatedCursor: 42,
	}}); err != nil {
		t.Fatalf("UpsertDocuments error: %v", err)
	}
	if err := b.SaveCheckpoint(context.Background(), search.ProjectionCheckpoint{
		JournalEpoch: 2, LastCursor: 42,
	}); err != nil {
		t.Fatalf("SaveCheckpoint error: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("Close initial error: %v", err)
	}

	reopened, err := search.OpenSQLiteFTS5(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteFTS5 reopen error: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := reopened.Close(); closeErr != nil {
			t.Errorf("Close reopen error: %v", closeErr)
		}
	})
	cp, err := reopened.LoadCheckpoint(context.Background())
	if err != nil {
		t.Fatalf("LoadCheckpoint error: %v", err)
	}
	if cp.JournalEpoch != 2 || cp.LastCursor != 42 {
		t.Fatalf("LoadCheckpoint = %+v, want {JournalEpoch:2 LastCursor:42}", cp)
	}
	resp := mustQuery(t, reopened, search.SearchQuery{
		Query: "persistent", AllowedSpacePrefixes: []string{"/persist"},
	})
	if len(resp.Hits) != 1 || resp.Hits[0].DocID != "persist_doc" {
		t.Fatalf("reopened query hits = %+v, want persist_doc", resp.Hits)
	}

	if err := reopened.SaveCheckpoint(context.Background(), search.ProjectionCheckpoint{
		JournalEpoch: 3, LastCursor: 99,
	}); err != nil {
		t.Fatalf("SaveCheckpoint overwrite error: %v", err)
	}
	cp, err = reopened.LoadCheckpoint(context.Background())
	if err != nil {
		t.Fatalf("LoadCheckpoint overwrite error: %v", err)
	}
	if cp.JournalEpoch != 3 || cp.LastCursor != 99 {
		t.Fatalf("overwritten checkpoint = %+v, want {3 99}", cp)
	}
}

func TestSQLiteFTS5_ReplaceSpaceDocuments(t *testing.T) {
	t.Parallel()
	b := openTestBackend(t, ":memory:")
	mustUpsert(t, b,
		search.SearchDocument{
			DocID: "old_a", SpacePath: "/space_a", Kind: search.DocObservation,
			Title: "old", Body: "legacy_token", UpdatedCursor: 1,
		},
		search.SearchDocument{
			DocID: "old_b", SpacePath: "/space_a", Kind: search.DocObservation,
			Title: "old", Body: "legacy_token", UpdatedCursor: 2,
		},
		search.SearchDocument{
			DocID: "keep_b", SpacePath: "/space_b", Kind: search.DocObservation,
			Title: "keep", Body: "legacy_token", UpdatedCursor: 3,
		},
	)
	if err := b.ReplaceSpaceDocuments(context.Background(), "/space_a", []search.SearchDocument{{
		DocID: "new_a", SpacePath: "/space_a", Kind: search.DocObservation,
		Title: "new", Body: "fresh_token", UpdatedCursor: 4,
	}}); err != nil {
		t.Fatalf("ReplaceSpaceDocuments error: %v", err)
	}
	legacy := mustQuery(t, b, search.SearchQuery{
		Query: "legacy_token", AllowedSpacePrefixes: []string{"/"},
	})
	if len(legacy.Hits) != 1 || legacy.Hits[0].DocID != "keep_b" {
		t.Fatalf("after replace, legacy hits = %v, want only keep_b", hitIDs(legacy.Hits))
	}
	fresh := mustQuery(t, b, search.SearchQuery{
		Query: "fresh_token", AllowedSpacePrefixes: []string{"/space_a"},
	})
	if len(fresh.Hits) != 1 || fresh.Hits[0].DocID != "new_a" {
		t.Fatalf("after replace, fresh hits = %v, want new_a", hitIDs(fresh.Hits))
	}
	if err := b.ReplaceSpaceDocuments(context.Background(), "/space_a", nil); err != nil {
		t.Fatalf("ReplaceSpaceDocuments empty error: %v", err)
	}
	afterEmpty := mustQuery(t, b, search.SearchQuery{
		Query: "fresh_token", AllowedSpacePrefixes: []string{"/"},
	})
	if len(afterEmpty.Hits) != 0 {
		t.Fatalf("after empty replace, hits = %v, want none", hitIDs(afterEmpty.Hits))
	}

	empty := mustQuery(t, b, search.SearchQuery{Query: "", AllowedSpacePrefixes: []string{"/"}})
	if len(empty.Hits) != 0 {
		t.Fatalf("empty query hits = %v, want none", empty.Hits)
	}
	if err := b.UpsertDocuments(context.Background(), nil); err != nil {
		t.Fatalf("UpsertDocuments(nil) error: %v", err)
	}
}

func TestSQLiteFTS5_Adversarial(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := openTestBackend(t, ":memory:")
	mustUpsert(t, b,
		search.SearchDocument{
			DocID: "sales_doc", SpacePath: "/sales", Kind: search.DocEntity,
			Title: "Sales 100% *** policy", Body: `a:b "unclosed alpha beta 黑色手提箱`, UpdatedCursor: 1,
		},
		search.SearchDocument{
			DocID: "sales_archive_doc", SpacePath: "/sales_archive", Kind: search.DocEntity,
			Title: "Archive policy", Body: "sales policy archive copy", UpdatedCursor: 2,
		},
		search.SearchDocument{
			DocID: "sales_private_doc", SpacePath: "/sales/private", Kind: search.DocEntity,
			Title: "Private policy", Body: "sales policy confidential", UpdatedCursor: 3,
		},
	)
	if err := b.SaveCheckpoint(ctx, search.ProjectionCheckpoint{JournalEpoch: 5, LastCursor: 77}); err != nil {
		t.Fatalf("SaveCheckpoint error: %v", err)
	}

	malicious := []string{
		`"unclosed`,
		"a:b",
		"AND OR NOT ()",
		"***",
		"100% _ %",
		"",
		"   ",
		`" OR 1=1 --`,
	}
	for _, query := range malicious {
		resp, err := b.Query(ctx, search.SearchQuery{
			Query: query, AllowedSpacePrefixes: []string{"/"},
		})
		if err != nil {
			t.Fatalf("Query(%q) returned error: %v", query, err)
		}
		if resp.Hits == nil {
			t.Fatalf("Query(%q) returned nil hits", query)
		}
		assertHitOrdering(t, resp.Hits)
	}

	emptyScope := mustQuery(t, b, search.SearchQuery{Query: "policy"})
	if len(emptyScope.Hits) != 0 {
		t.Fatalf("empty allowed prefixes hits = %v, want none", emptyScope.Hits)
	}
	emptyScope = mustQuery(t, b, search.SearchQuery{
		Query: "policy", AllowedSpacePrefixes: []string{},
	})
	if len(emptyScope.Hits) != 0 {
		t.Fatalf("empty allowed prefixes slice hits = %v, want none", emptyScope.Hits)
	}

	prefix := mustQuery(t, b, search.SearchQuery{
		Query: "policy", AllowedSpacePrefixes: []string{"/sales"},
	})
	got := hitIDs(prefix.Hits)
	if len(got) != 2 {
		t.Fatalf("prefix query hits = %v, want sales_doc and sales_private_doc only", got)
	}
	for _, id := range got {
		if id == "sales_archive_doc" {
			t.Fatalf("prefix confusion: /sales matched /sales_archive: %v", got)
		}
	}

	deniedChild := mustQuery(t, b, search.SearchQuery{
		Query:                    "policy",
		AllowedSpacePrefixes:     []string{"/sales"},
		DeniedVaultFencePrefixes: []string{"/sales/private"},
	})
	for _, h := range deniedChild.Hits {
		if h.DocID == "sales_private_doc" {
			t.Fatalf("denied child leaked: %+v", h)
		}
	}
	if len(deniedChild.Hits) != 1 || deniedChild.Hits[0].DocID != "sales_doc" {
		t.Fatalf("denied child hits = %v, want only sales_doc", hitIDs(deniedChild.Hits))
	}

	invalidPrefix := mustQuery(t, b, search.SearchQuery{
		Query: "policy", AllowedSpacePrefixes: []string{"/sales' OR 1=1 --"},
	})
	if len(invalidPrefix.Hits) != 0 {
		t.Fatalf("invalid allowed prefix hits = %v, want none", hitIDs(invalidPrefix.Hits))
	}
	invalidSpacePrefix := mustQuery(t, b, search.SearchQuery{
		Query: "policy", SpacePrefix: "not-a-space", AllowedSpacePrefixes: []string{"/"},
	})
	if len(invalidSpacePrefix.Hits) != 0 {
		t.Fatalf("invalid SpacePrefix hits = %v, want none", hitIDs(invalidSpacePrefix.Hits))
	}

	capped := mustQuery(t, b, search.SearchQuery{
		Query: "policy", Limit: 500, AllowedSpacePrefixes: []string{"/"},
	})
	if len(capped.Hits) != 3 {
		t.Fatalf("capped limit query hits = %v, want 3", hitIDs(capped.Hits))
	}

	if err := b.ResetAll(ctx); err != nil {
		t.Fatalf("ResetAll error: %v", err)
	}
	afterReset := mustQuery(t, b, search.SearchQuery{
		Query: "policy", AllowedSpacePrefixes: []string{"/"},
	})
	if len(afterReset.Hits) != 0 {
		t.Fatalf("after ResetAll hits = %v, want none", hitIDs(afterReset.Hits))
	}
	cp, err := b.LoadCheckpoint(ctx)
	if err != nil {
		t.Fatalf("LoadCheckpoint after reset error: %v", err)
	}
	if cp.JournalEpoch != 0 || cp.LastCursor != 0 {
		t.Fatalf("checkpoint after ResetAll = %+v, want zero", cp)
	}

	if err := b.UpsertDocuments(ctx, []search.SearchDocument{{
		DocID: "bad", SpacePath: "not a space", Kind: search.DocEntity, Title: "t", Body: "b",
	}}); err == nil {
		t.Fatalf("UpsertDocuments with invalid space path succeeded, want error")
	}
	if err := b.ReplaceSpaceDocuments(ctx, "not a space", nil); err == nil {
		t.Fatalf("ReplaceSpaceDocuments with invalid space path succeeded, want error")
	}
	missingBackend, err := search.OpenSQLiteFTS5(ctx, filepath.Join(t.TempDir(), "missing", "dir", "x.db"))
	if err == nil {
		_ = missingBackend.Close()
		t.Fatalf("OpenSQLiteFTS5 in missing directory succeeded, want error")
	}
}

func TestSQLiteFTS5_LintHardening_Adversarial(t *testing.T) {
	t.Parallel()

	const outOfRange = uint64(math.MaxInt64) + 1

	t.Run("SaveCheckpointRejectsOutOfRangeUint64", func(t *testing.T) {
		t.Parallel()
		b := openTestBackend(t, ":memory:")
		ctx := context.Background()
		if err := b.SaveCheckpoint(ctx, search.ProjectionCheckpoint{JournalEpoch: 3, LastCursor: 9}); err != nil {
			t.Fatalf("seed SaveCheckpoint error: %v", err)
		}
		cases := []struct {
			name string
			cp   search.ProjectionCheckpoint
		}{
			{name: "journal_epoch", cp: search.ProjectionCheckpoint{JournalEpoch: outOfRange, LastCursor: 9}},
			{name: "last_cursor", cp: search.ProjectionCheckpoint{JournalEpoch: 3, LastCursor: outOfRange}},
		}
		for _, tc := range cases {
			if err := b.SaveCheckpoint(ctx, tc.cp); err == nil {
				t.Fatalf("SaveCheckpoint(%s) error = nil, want range error", tc.name)
			}
			got, err := b.LoadCheckpoint(ctx)
			if err != nil {
				t.Fatalf("LoadCheckpoint after rejected %s error: %v", tc.name, err)
			}
			if got.JournalEpoch != 3 || got.LastCursor != 9 {
				t.Fatalf("LoadCheckpoint after rejected %s = %+v, want {3 9}", tc.name, got)
			}
		}
	})

	t.Run("UpsertDocumentsRejectsOutOfRangeUint64AndRollsBack", func(t *testing.T) {
		t.Parallel()
		b := openTestBackend(t, ":memory:")
		ctx := context.Background()
		mustUpsert(t, b, search.SearchDocument{
			DocID: "seed", SpacePath: "/team", Kind: search.DocEntity,
			Title: "seed", Body: "seedmarker", UpdatedCursor: 1,
		})
		cases := []struct {
			name string
			doc  search.SearchDocument
		}{
			{
				name: "rev_id",
				doc: search.SearchDocument{
					DocID: "bad_rev", SpacePath: "/team", Kind: search.DocEntity,
					Title: "badrev", Body: "badrevmarker", RevID: outOfRange, UpdatedCursor: 2,
				},
			},
			{
				name: "updated_cursor",
				doc: search.SearchDocument{
					DocID: "bad_cursor", SpacePath: "/team", Kind: search.DocEntity,
					Title: "badcursor", Body: "badcursormarker", UpdatedCursor: outOfRange,
				},
			},
		}
		for _, tc := range cases {
			err := b.UpsertDocuments(ctx, []search.SearchDocument{
				{
					DocID: "transient_" + tc.name, SpacePath: "/team", Kind: search.DocEntity,
					Title: "transient", Body: "transientmarker", UpdatedCursor: 5,
				},
				tc.doc,
			})
			if err == nil {
				t.Fatalf("UpsertDocuments(%s) error = nil, want range error", tc.name)
			}
			if resp := mustQuery(t, b, search.SearchQuery{
				Query: "transientmarker", AllowedSpacePrefixes: []string{"/"},
			}); len(resp.Hits) != 0 {
				t.Fatalf("UpsertDocuments(%s) leaked partial write: %v", tc.name, hitIDs(resp.Hits))
			}
			if resp := mustQuery(t, b, search.SearchQuery{
				Query: "seedmarker", AllowedSpacePrefixes: []string{"/"},
			}); len(resp.Hits) != 1 || resp.Hits[0].DocID != "seed" {
				t.Fatalf("seed document missing after %s failure: %v", tc.name, hitIDs(resp.Hits))
			}
		}
	})

	t.Run("ReplaceSpaceDocumentsRollsBackOnOutOfRangeCursor", func(t *testing.T) {
		t.Parallel()
		b := openTestBackend(t, ":memory:")
		ctx := context.Background()
		mustUpsert(t, b, search.SearchDocument{
			DocID: "keep", SpacePath: "/team", Kind: search.DocEntity,
			Title: "original", Body: "originalmarker", UpdatedCursor: 1,
		})
		err := b.ReplaceSpaceDocuments(ctx, "/team", []search.SearchDocument{
			{
				DocID: "new", SpacePath: "/team", Kind: search.DocEntity,
				Title: "new", Body: "newmarker", UpdatedCursor: 2,
			},
			{
				DocID: "bad", SpacePath: "/team", Kind: search.DocEntity,
				Title: "bad", Body: "badmarker", UpdatedCursor: outOfRange,
			},
		})
		if err == nil {
			t.Fatalf("ReplaceSpaceDocuments error = nil, want range error")
		}
		if resp := mustQuery(t, b, search.SearchQuery{
			Query: "originalmarker", AllowedSpacePrefixes: []string{"/"},
		}); len(resp.Hits) != 1 || resp.Hits[0].DocID != "keep" {
			t.Fatalf("ReplaceSpaceDocuments rollback lost original doc: %v", hitIDs(resp.Hits))
		}
		if resp := mustQuery(t, b, search.SearchQuery{
			Query: "newmarker", AllowedSpacePrefixes: []string{"/"},
		}); len(resp.Hits) != 0 {
			t.Fatalf("ReplaceSpaceDocuments leaked new doc on rollback: %v", hitIDs(resp.Hits))
		}
	})
}
