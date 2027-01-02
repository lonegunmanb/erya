package search

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/lonegunmanb/erya/internal/dbmigrate"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/pgutil"
	"github.com/lonegunmanb/erya/internal/pgutil/pgtest"
)

const searchTestPostgresSecret = "erya_search_secret_pw_42"

func TestSearchSQLiteAutoMigrateFalseAndMigrationsReachability(t *testing.T) {
	t.Run("migrations_contract", testSearchMigrationsContract)
	t.Run("empty_path_auto_migrate_false_creates_no_file", testSQLiteEmptyPathAutoMigrateFalse)
	t.Run("memory_auto_migrate_false_rejected", testSQLiteMemoryAutoMigrateFalse)
	t.Run("auto_migrate_true_then_check_ready_reopen", testSQLiteAutoMigrateThenCheckReady)
	t.Run("legacy_sqlite_adoption", testSQLiteLegacyAdoption)
	t.Run("open_sqlite_wrapper_auto_migrates", testOpenSQLiteWrapperAutoMigrates)
}

func testSearchMigrationsContract(t *testing.T) {
	t.Helper()
	migrations := Migrations()
	if len(migrations) != 1 {
		t.Fatalf("Migrations() returned %d migrations, want 1", len(migrations))
	}
	migration := migrations[0]
	if migration.Version != 1 || strings.TrimSpace(migration.Name) == "" {
		t.Fatalf("Migrations()[0] = %+v, want named v1 migration", migration)
	}
	if migration.Checksum(pgutil.DialectSQLite) == "" || migration.Checksum(pgutil.DialectPostgres) == "" {
		t.Fatalf("Migrations()[0] returned empty dialect checksums")
	}
	sqliteDDL := strings.Join(migration.UpSQLite, "\n")
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS documents_meta",
		"CREATE VIRTUAL TABLE IF NOT EXISTS documents_fts USING fts5",
		"tokenize='unicode61'",
		"CREATE TABLE IF NOT EXISTS projection_checkpoint",
	} {
		if !strings.Contains(sqliteDDL, want) {
			t.Fatalf("SQLite DDL missing %q:\n%s", want, sqliteDDL)
		}
	}
	postgresDDL := strings.Join(migration.UpPostgres, "\n")
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS search_documents",
		"doc_id TEXT PRIMARY KEY",
		"space_path TEXT NOT NULL",
		"kind TEXT NOT NULL",
		"entity_id TEXT NOT NULL DEFAULT ''",
		"title TEXT NOT NULL",
		"body TEXT NOT NULL",
		"stemmed_text TEXT NOT NULL DEFAULT ''",
		"rev_id BIGINT NOT NULL DEFAULT 0",
		"updated_cursor BIGINT NOT NULL DEFAULT 0",
		"search_tsv TSVECTOR GENERATED ALWAYS AS (to_tsvector('simple', stemmed_text)) STORED",
		"CREATE INDEX IF NOT EXISTS idx_search_documents_tsv",
		"USING GIN (search_tsv)",
		"CREATE INDEX IF NOT EXISTS idx_search_documents_space_kind",
		"(space_path, kind)",
		"CREATE TABLE IF NOT EXISTS projection_checkpoint",
		"journal_epoch BIGINT NOT NULL",
		"last_cursor BIGINT NOT NULL",
	} {
		if !strings.Contains(postgresDDL, want) {
			t.Fatalf("PostgreSQL DDL missing %q:\n%s", want, postgresDDL)
		}
	}
}

func testSQLiteEmptyPathAutoMigrateFalse(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "search.sqlite")
	backend, err := OpenSQLiteFTS5WithOptions(context.Background(), path, false)
	if backend != nil {
		_ = backend.Close()
	}
	if !errors.Is(err, dbmigrate.ErrSchemaNotInitialized) {
		t.Fatalf("OpenSQLiteFTS5WithOptions(autoMigrate=false) err = %v, want ErrSchemaNotInitialized", err)
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("autoMigrate=false created %s: stat err = %v", path, statErr)
	}
}

func testSQLiteMemoryAutoMigrateFalse(t *testing.T) {
	t.Helper()
	backend, err := OpenSQLiteFTS5WithOptions(context.Background(), ":memory:", false)
	if backend != nil {
		_ = backend.Close()
	}
	if !errors.Is(err, dbmigrate.ErrSchemaNotInitialized) {
		t.Fatalf("OpenSQLiteFTS5WithOptions(:memory:, false) err = %v, want ErrSchemaNotInitialized", err)
	}
}

func testSQLiteAutoMigrateThenCheckReady(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "search.sqlite")
	ctx := context.Background()
	created, err := OpenSQLiteFTS5WithOptions(ctx, path, true)
	if err != nil {
		t.Fatalf("OpenSQLiteFTS5WithOptions(autoMigrate=true): %v", err)
	}
	if err := created.UpsertDocuments(ctx, []SearchDocument{{
		DocID: "ready_doc", SpacePath: "/ready", Kind: DocEntity,
		Title: "ready", Body: "checkready marker", UpdatedCursor: 1,
	}}); err != nil {
		t.Fatalf("UpsertDocuments: %v", err)
	}
	if err := created.Close(); err != nil {
		t.Fatalf("Close created backend: %v", err)
	}
	reopened, err := OpenSQLiteFTS5WithOptions(ctx, path, false)
	if err != nil {
		t.Fatalf("OpenSQLiteFTS5WithOptions(autoMigrate=false) after migrate: %v", err)
	}
	defer func() {
		if closeErr := reopened.Close(); closeErr != nil {
			t.Errorf("Close reopened backend: %v", closeErr)
		}
	}()
	resp, err := reopened.Query(ctx, SearchQuery{
		Query: "checkready", AllowedSpacePrefixes: []string{"/ready"},
	})
	if err != nil {
		t.Fatalf("Query after reopen: %v", err)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].DocID != "ready_doc" {
		t.Fatalf("Query after reopen hits = %+v, want ready_doc", resp.Hits)
	}
}

func testSQLiteLegacyAdoption(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legacy-search.sqlite")
	legacyDB, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open legacy sqlite: %v", err)
	}
	for _, stmt := range schemaStatements {
		if _, execErr := legacyDB.ExecContext(context.Background(), stmt); execErr != nil {
			_ = legacyDB.Close()
			t.Fatalf("create legacy schema: %v", execErr)
		}
	}
	if _, err := legacyDB.ExecContext(context.Background(),
		`INSERT INTO documents_meta
		 (doc_id, space_path, kind, entity_id, title, body, rev_id, updated_cursor)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		"legacy_doc", "/legacy", string(DocEntity), "ent_legacy", "legacy", "legacy_adoption_marker", 4, 9,
	); err != nil {
		_ = legacyDB.Close()
		t.Fatalf("insert legacy meta row: %v", err)
	}
	if _, err := legacyDB.ExecContext(context.Background(),
		`INSERT INTO documents_fts (doc_id, title, body) VALUES (?, ?, ?)`,
		"legacy_doc", stemSearchText("legacy"), stemSearchText("legacy_adoption_marker"),
	); err != nil {
		_ = legacyDB.Close()
		t.Fatalf("insert legacy fts row: %v", err)
	}
	if _, err := legacyDB.ExecContext(context.Background(),
		`INSERT INTO projection_checkpoint (id, journal_epoch, last_cursor) VALUES (1, ?, ?)`,
		int64(3), int64(21),
	); err != nil {
		_ = legacyDB.Close()
		t.Fatalf("insert legacy checkpoint: %v", err)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatalf("close legacy sqlite: %v", err)
	}

	ctx := context.Background()
	notReady, err := OpenSQLiteFTS5WithOptions(ctx, path, false)
	if notReady != nil {
		_ = notReady.Close()
	}
	if !errors.Is(err, dbmigrate.ErrSchemaNotInitialized) {
		t.Fatalf("autoMigrate=false on legacy sqlite err = %v, want ErrSchemaNotInitialized", err)
	}

	adopted, err := OpenSQLiteFTS5WithOptions(ctx, path, true)
	if err != nil {
		t.Fatalf("autoMigrate=true adopt legacy sqlite: %v", err)
	}
	resp, err := adopted.Query(ctx, SearchQuery{
		Query: "legacy_adoption_marker", AllowedSpacePrefixes: []string{"/legacy"},
	})
	if err != nil {
		t.Fatalf("Query adopted legacy sqlite: %v", err)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].DocID != "legacy_doc" || resp.Hits[0].RevID != 4 {
		t.Fatalf("adopted legacy hits = %+v, want legacy_doc", resp.Hits)
	}
	cp, err := adopted.LoadCheckpoint(ctx)
	if err != nil {
		t.Fatalf("LoadCheckpoint adopted legacy sqlite: %v", err)
	}
	if cp.JournalEpoch != 3 || cp.LastCursor != 21 {
		t.Fatalf("adopted legacy checkpoint = %+v, want {3 21}", cp)
	}
	var applied int
	if err := adopted.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM erya_schema_migrations WHERE component = ? AND version = 1`,
		string(dbmigrate.ComponentSearch),
	).Scan(&applied); err != nil {
		t.Fatalf("query search migration record: %v", err)
	}
	if applied != 1 {
		t.Fatalf("search migration rows = %d, want 1", applied)
	}
	if err := adopted.Close(); err != nil {
		t.Fatalf("Close adopted backend: %v", err)
	}

	reopened, err := OpenSQLiteFTS5WithOptions(ctx, path, false)
	if err != nil {
		t.Fatalf("autoMigrate=false reopen after adoption: %v", err)
	}
	defer func() {
		if closeErr := reopened.Close(); closeErr != nil {
			t.Errorf("Close reopened adopted backend: %v", closeErr)
		}
	}()
	cp, err = reopened.LoadCheckpoint(ctx)
	if err != nil || cp.JournalEpoch != 3 || cp.LastCursor != 21 {
		t.Fatalf("reopened adopted checkpoint = %+v, err = %v", cp, err)
	}
}

func testOpenSQLiteWrapperAutoMigrates(t *testing.T) {
	t.Helper()
	backend, err := OpenSQLiteFTS5(context.Background(), filepath.Join(t.TempDir(), "wrapper.sqlite"))
	if err != nil {
		t.Fatalf("OpenSQLiteFTS5 wrapper: %v", err)
	}
	if err := backend.Close(); err != nil {
		t.Fatalf("Close wrapper backend: %v", err)
	}
}

func TestPostgresSearch_QueryPlanAndRedaction(t *testing.T) {
	t.Run("query_plan_fts_and_substring_rebinding", testPostgresQueryPlanFTS)
	t.Run("query_plan_plain_branch_for_symbol_only", testPostgresQueryPlanPlain)
	t.Run("query_plan_invalid_space_prefix_fails_closed", testPostgresQueryPlanInvalidPrefix)
	t.Run("query_empty_allowed_prefixes_fails_closed_without_db", testPostgresEmptyAllowedNoDB)
	t.Run("open_postgres_rejects_empty_and_redacts_unreachable_dsn", testPostgresOpenRedaction)
	t.Run("nil_and_zero_backend_close_is_idempotent", testPostgresCloseIdempotent)
}

func testPostgresQueryPlanFTS(t *testing.T) {
	t.Helper()
	query := `running 黑色手提箱 100% _ \ '`
	q := SearchQuery{
		Query:                    query,
		SpacePrefix:              "/internal",
		Kinds:                    []DocumentKind{DocEntity, DocObservation},
		Limit:                    500,
		AllowedSpacePrefixes:     []string{"/internal", "/internal/hr/public_jobs"},
		DeniedVaultFencePrefixes: []string{"/internal/hr"},
	}
	tokens := strings.Fields(strings.TrimSpace(q.Query))
	allowed, denied := normalizeScopePrefixes(q.AllowedSpacePrefixes, q.DeniedVaultFencePrefixes)
	plan, ok := buildPostgresQueryPlan(q, tokens, allowed, denied)
	if !ok {
		t.Fatal("buildPostgresQueryPlan returned ok=false")
	}
	if strings.Contains(plan.sql, "?") {
		t.Fatalf("PostgreSQL query still contains ? placeholders:\n%s", plan.sql)
	}
	if strings.Contains(plan.sql, "INSTR(") {
		t.Fatalf("PostgreSQL query unexpectedly uses SQLite INSTR:\n%s", plan.sql)
	}
	maxPlaceholder := maxPostgresPlaceholder(t, plan.sql)
	if maxPlaceholder != len(plan.args) {
		t.Fatalf("max placeholder $%d != arg count %d\nSQL:\n%s", maxPlaceholder, len(plan.args), plan.sql)
	}
	if plan.args[0] != stemSearchText(query) || plan.args[1] != stemSearchText(query) {
		t.Fatalf("tsquery args = %#v, want stemmed query %q twice", plan.args[:2], stemSearchText(query))
	}
	for _, want := range []string{
		"plainto_tsquery('simple', $1)",
		"plainto_tsquery('simple', $2)",
		"ts_rank(m.search_tsv, plainto_tsquery('simple', $1), 1)",
		"STRPOS(LOWER(m.title || ' ' || m.body), LOWER($",
		"ESCAPE '\\'",
		"ORDER BY merged.score DESC, m.doc_id ASC",
		"NOT (",
	} {
		if !strings.Contains(plan.sql, want) {
			t.Fatalf("PostgreSQL FTS query missing %q:\n%s", want, plan.sql)
		}
	}
	if got := plan.args[len(plan.args)-1]; got != maxQueryLimit {
		t.Fatalf("clamped limit arg = %#v, want %d", got, maxQueryLimit)
	}
	if plan.spacePrefix != "/internal" || plan.query != query {
		t.Fatalf("plan metadata = {spacePrefix:%q query:%q}, want {/internal %q}", plan.spacePrefix, plan.query, query)
	}
	if strings.Count(plan.sql, "NOT (") != 2 {
		t.Fatalf("expected one fenced NOT term per CTE, got %d:\n%s", strings.Count(plan.sql, "NOT ("), plan.sql)
	}

	underscorePlan, ok := buildPostgresQueryPlan(SearchQuery{
		Query: "policy", SpacePrefix: "/team_alpha", AllowedSpacePrefixes: []string{"/team_alpha"},
	}, []string{"policy"}, []string{"/team_alpha"}, nil)
	if !ok {
		t.Fatal("buildPostgresQueryPlan for underscore prefix returned ok=false")
	}
	foundEscapedPattern := false
	for _, arg := range underscorePlan.args {
		if value, isString := arg.(string); isString && value == `/team\_alpha/%` {
			foundEscapedPattern = true
		}
	}
	if !foundEscapedPattern {
		t.Fatalf("underscore prefix pattern was not escaped; args = %#v", underscorePlan.args)
	}
}

func maxPostgresPlaceholder(t *testing.T, query string) int {
	t.Helper()
	maxValue := 0
	for i := 0; i < len(query); i++ {
		if query[i] != '$' || i+1 >= len(query) || query[i+1] < '0' || query[i+1] > '9' {
			continue
		}
		value := 0
		for i+1 < len(query) && query[i+1] >= '0' && query[i+1] <= '9' {
			i++
			value = value*10 + int(query[i]-'0')
		}
		if value > maxValue {
			maxValue = value
		}
	}
	return maxValue
}

func testPostgresQueryPlanPlain(t *testing.T) {
	t.Helper()
	q := SearchQuery{Query: "*** % _", AllowedSpacePrefixes: []string{"/"}}
	tokens := strings.Fields(q.Query)
	plan, ok := buildPostgresQueryPlan(q, tokens, []string{"/"}, nil)
	if !ok {
		t.Fatal("buildPostgresQueryPlan plain returned ok=false")
	}
	for _, forbidden := range []string{"plainto_tsquery", "ts_rank", "fts_hits"} {
		if strings.Contains(plan.sql, forbidden) {
			t.Fatalf("plain query unexpectedly contains %q:\n%s", forbidden, plan.sql)
		}
	}
	for _, want := range []string{"0.0::double precision", "ORDER BY m.doc_id ASC", "STRPOS("} {
		if !strings.Contains(plan.sql, want) {
			t.Fatalf("plain query missing %q:\n%s", want, plan.sql)
		}
	}
	if strings.Count(plan.sql, "STRPOS(") != len(tokens) {
		t.Fatalf("plain query STRPOS count = %d, want %d:\n%s", strings.Count(plan.sql, "STRPOS("), len(tokens), plan.sql)
	}
	if got := maxPostgresPlaceholder(t, plan.sql); got != len(plan.args) {
		t.Fatalf("plain query max placeholder $%d != arg count %d", got, len(plan.args))
	}
}

func testPostgresQueryPlanInvalidPrefix(t *testing.T) {
	t.Helper()
	q := SearchQuery{
		Query: "policy", SpacePrefix: "not-a-space", AllowedSpacePrefixes: []string{"/"},
	}
	if _, ok := buildPostgresQueryPlan(q, []string{"policy"}, []string{"/"}, nil); ok {
		t.Fatal("buildPostgresQueryPlan with invalid SpacePrefix returned ok=true, want false")
	}
}

func testPostgresEmptyAllowedNoDB(t *testing.T) {
	t.Helper()
	backend := &PostgresBackend{}
	for _, allowed := range [][]string{nil, {}} {
		resp, err := backend.Query(context.Background(), SearchQuery{
			Query: "policy", AllowedSpacePrefixes: allowed,
		})
		if err != nil {
			t.Fatalf("Query with empty allowed prefixes error: %v", err)
		}
		if resp.Hits == nil || len(resp.Hits) != 0 {
			t.Fatalf("Query with empty allowed prefixes hits = %#v, want non-nil empty", resp.Hits)
		}
	}
	resp, err := backend.Query(context.Background(), SearchQuery{
		Query: "   ", AllowedSpacePrefixes: []string{"/"},
	})
	if err != nil || resp.Hits == nil || len(resp.Hits) != 0 {
		t.Fatalf("Query with empty query = (%#v, %v), want non-nil empty", resp.Hits, err)
	}
}

func testPostgresOpenRedaction(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if backend, err := OpenPostgresProjection(ctx, ""); backend != nil || err == nil {
		t.Fatalf("OpenPostgresProjection(empty DSN) = (%v, %v), want error", backend, err)
	}
	if backend, err := OpenPostgresProjectionWithOptions(ctx, "   ", false); backend != nil || err == nil {
		t.Fatalf("OpenPostgresProjectionWithOptions(blank DSN) = (%v, %v), want error", backend, err)
	}
	dsns := []string{
		fmt.Sprintf("postgres://erya_user:%s@127.0.0.1:1/erya?sslmode=disable&connect_timeout=1", searchTestPostgresSecret),
		fmt.Sprintf("host=127.0.0.1 port=1 user=erya_user password='%s' dbname=erya connect_timeout=1 sslmode=disable", searchTestPostgresSecret),
	}
	for _, dsn := range dsns {
		backend, err := OpenPostgresProjectionWithOptions(ctx, dsn, false)
		if backend != nil {
			_ = backend.Close()
			t.Fatalf("OpenPostgresProjectionWithOptions(%q) returned backend, want error", dsn)
		}
		if err == nil {
			t.Fatalf("OpenPostgresProjectionWithOptions(%q) error = nil, want error", dsn)
		}
		if strings.Contains(err.Error(), searchTestPostgresSecret) {
			t.Fatalf("error leaked DSN password: %v", err)
		}
		if !strings.Contains(err.Error(), "xxxxx") {
			t.Fatalf("error did not contain redacted marker: %v", err)
		}
	}
}

func testPostgresCloseIdempotent(t *testing.T) {
	t.Helper()
	var nilBackend *PostgresBackend
	if err := nilBackend.Close(); err != nil {
		t.Fatalf("nil PostgresBackend.Close() error: %v", err)
	}
	zero := &PostgresBackend{}
	if err := zero.Close(); err != nil {
		t.Fatalf("zero PostgresBackend.Close() error: %v", err)
	}
	if err := zero.Close(); err != nil {
		t.Fatalf("second zero PostgresBackend.Close() error: %v", err)
	}
}

func TestPostgresSearch(t *testing.T) {
	t.Run("postgres_search_parity_with_sqlite_fts5_for_cjk_english_stems_and_vault_fence", testPostgresSearchParity)
	t.Run("postgres_search_replace_space_and_reset_all_atomic", testPostgresSearchReplaceAndReset)
	t.Run("postgres_search_empty_allowed_prefixes_fails_closed_and_redacts_dsn", testPostgresSearchEmptyAllowedAndRedaction)
	t.Run("postgres_search_rejects_uint64_overflow_and_negative_checkpoint", testPostgresSearchOverflowAndNegativeCheckpoint)
	t.Run("postgres_search_auto_migrate_false_and_reopen", testPostgresSearchAutoMigrateFalseAndReopen)
}

func openSearchSQLiteBackend(t *testing.T, path string) *SQLiteFTS5Backend {
	t.Helper()
	backend, err := OpenSQLiteFTS5WithOptions(t.Context(), path, true)
	if err != nil {
		t.Fatalf("OpenSQLiteFTS5WithOptions(%q): %v", path, err)
	}
	t.Cleanup(func() {
		if closeErr := backend.Close(); closeErr != nil {
			t.Errorf("SQLite Close(): %v", closeErr)
		}
	})
	return backend
}

func openSearchPostgresBackend(t *testing.T, dsn string, autoMigrate bool) *PostgresBackend {
	t.Helper()
	backend, err := OpenPostgresProjectionWithOptions(t.Context(), dsn, autoMigrate)
	if err != nil {
		t.Fatalf("OpenPostgresProjectionWithOptions(autoMigrate=%v): %v", autoMigrate, err)
	}
	t.Cleanup(func() {
		if closeErr := backend.Close(); closeErr != nil {
			t.Errorf("Postgres Close(): %v", closeErr)
		}
	})
	return backend
}

func mustSearchUpsert(t *testing.T, backend ProjectionBackend, docs ...SearchDocument) {
	t.Helper()
	if err := backend.UpsertDocuments(t.Context(), docs); err != nil {
		t.Fatalf("UpsertDocuments: %v", err)
	}
}

func mustSearchQuery(t *testing.T, backend ProjectionBackend, q SearchQuery) SearchResponse {
	t.Helper()
	resp, err := backend.Query(t.Context(), q)
	if err != nil {
		t.Fatalf("Query(%+v): %v", q, err)
	}
	if resp.Hits == nil {
		t.Fatalf("Query(%+v) returned nil Hits", q)
	}
	return resp
}

func searchHitIDs(hits []SearchHit) []string {
	ids := make([]string, len(hits))
	for i, hit := range hits {
		ids[i] = hit.DocID
	}
	return ids
}

func assertSearchHitOrdering(t *testing.T, hits []SearchHit) {
	t.Helper()
	for i := 1; i < len(hits); i++ {
		prev, cur := hits[i-1], hits[i]
		if prev.Score < cur.Score {
			t.Fatalf("hits not ordered by descending score: %v", searchHitIDs(hits))
		}
		if prev.Score == cur.Score && prev.DocID > cur.DocID {
			t.Fatalf("equal-score hits not ordered by ascending doc_id: %v", searchHitIDs(hits))
		}
	}
}

func searchHitMap(hits []SearchHit) map[string]SearchHit {
	out := make(map[string]SearchHit, len(hits))
	for _, hit := range hits {
		out[hit.DocID] = hit
	}
	return out
}

func assertSearchHitSetsEqual(t *testing.T, want, got []SearchHit) {
	t.Helper()
	wantIDs := searchHitIDs(want)
	gotIDs := searchHitIDs(got)
	if len(wantIDs) != len(gotIDs) {
		t.Fatalf("hit count mismatch: sqlite=%v postgres=%v", wantIDs, gotIDs)
	}
	wantMap := searchHitMap(want)
	gotMap := searchHitMap(got)
	for id, wantHit := range wantMap {
		gotHit, ok := gotMap[id]
		if !ok {
			t.Fatalf("postgres missing hit %q (sqlite=%v postgres=%v)", id, wantIDs, gotIDs)
		}
		wantHit.Score = 0
		gotHit.Score = 0
		if wantHit != gotHit {
			t.Fatalf("hit %q mismatch: sqlite=%+v postgres=%+v", id, wantHit, gotHit)
		}
	}
}

func parityCorpus() []SearchDocument {
	return []SearchDocument{
		{
			DocID: "doc_cn_finance", SpacePath: "/internal", Kind: DocObservation,
			EntityID: "ent_finance", Title: "星海科技财报重述",
			Body: "星海科技财报重述 显示营收下调", RevID: 11, UpdatedCursor: 1,
		},
		{
			DocID: "doc_en_run", SpacePath: "/internal", Kind: DocEntity,
			EntityID: "ent_run", Title: "running", Body: "the team run a review",
			RevID: 12, UpdatedCursor: 2,
		},
		{
			DocID: "doc_en_studies", SpacePath: "/internal/hr", Kind: DocObservation,
			Title: "studies", Body: "case studies on salary_policy", RevID: 13, UpdatedCursor: 3,
		},
		{
			DocID: "doc_hr_secret", SpacePath: "/internal/hr/secret", Kind: DocObservation,
			Title: "secret", Body: "salary_policy confidential", RevID: 14, UpdatedCursor: 4,
		},
		{
			DocID: "doc_hr_public_jobs", SpacePath: "/internal/hr/public_jobs", Kind: DocObservation,
			Title: "jobs", Body: "salary_policy public", RevID: 15, UpdatedCursor: 5,
		},
		{
			DocID: "doc_internal_other", SpacePath: "/internal/other", Kind: DocObservation,
			Title: "handbook", Body: "salary_policy overview", RevID: 16, UpdatedCursor: 6,
		},
		{
			DocID: "doc_symbol", SpacePath: "/legal", Kind: DocRevision,
			Title: "Form 10-K/A", Body: "annual filing Form 10-K/A 100% marker",
			RevID: 17, UpdatedCursor: 7,
		},
		{
			DocID: "doc_sales", SpacePath: "/sales", Kind: DocEntity,
			Title: "Sales 100% *** policy", Body: `a:b "unclosed alpha beta 黑色手提箱`,
			RevID: 18, UpdatedCursor: 8,
		},
		{
			DocID: "doc_sales_archive", SpacePath: "/sales_archive", Kind: DocEntity,
			Title: "Archive policy", Body: "sales policy archive copy", RevID: 19, UpdatedCursor: 9,
		},
		{
			DocID: "doc_sales_private", SpacePath: "/sales/private", Kind: DocEntity,
			Title: "Private policy", Body: "sales policy confidential", RevID: 20, UpdatedCursor: 10,
		},
		{
			DocID: "doc_underscore", SpacePath: "/legal", Kind: DocEntity,
			EntityID: "ent_waiver", Title: "custody_waiver",
			Body: "signed custody_waiver form obs_w1", RevID: 21, UpdatedCursor: 11,
		},
		{
			DocID: "doc_cjk_space", SpacePath: "/knowledge", Kind: DocObservation,
			Title: "现场记录", Body: "晚上八点 黑色手提箱", RevID: 22, UpdatedCursor: 12,
		},
	}
}

func testPostgresSearchParity(t *testing.T) {
	t.Helper()
	sqliteBackend := openSearchSQLiteBackend(t, ":memory:")
	_, schemaDSN := pgtest.OpenTestSchemaDB(t)
	postgresBackend := openSearchPostgresBackend(t, schemaDSN, true)
	docs := parityCorpus()
	mustSearchUpsert(t, sqliteBackend, docs...)
	mustSearchUpsert(t, postgresBackend, docs...)

	for _, backend := range []ProjectionBackend{sqliteBackend, postgresBackend} {
		if err := backend.SaveCheckpoint(t.Context(), ProjectionCheckpoint{JournalEpoch: 5, LastCursor: 77}); err != nil {
			t.Fatalf("SaveCheckpoint: %v", err)
		}
		cp, err := backend.LoadCheckpoint(t.Context())
		if err != nil {
			t.Fatalf("LoadCheckpoint: %v", err)
		}
		if cp.JournalEpoch != 5 || cp.LastCursor != 77 {
			t.Fatalf("checkpoint = %+v, want {5 77}", cp)
		}
	}
	mustSearchUpsert(t, sqliteBackend, SearchDocument{
		DocID: "doc_en_run", SpacePath: "/internal", Kind: DocEntity,
		EntityID: "ent_run", Title: "running", Body: "the team run a review",
		RevID: 12, UpdatedCursor: 2,
	})
	mustSearchUpsert(t, postgresBackend, SearchDocument{
		DocID: "doc_en_run", SpacePath: "/internal", Kind: DocEntity,
		EntityID: "ent_run", Title: "running", Body: "the team run a review",
		RevID: 12, UpdatedCursor: 2,
	})

	queries := []struct {
		name      string
		query     SearchQuery
		wantOrder []string
	}{
		{
			name: "cjk_title",
			query: SearchQuery{
				Query: "星海科技财报重述", AllowedSpacePrefixes: []string{"/internal"},
			},
			wantOrder: []string{"doc_cn_finance"},
		},
		{
			name: "cjk_fallback_and_fts",
			query: SearchQuery{
				Query: "黑色手提箱", AllowedSpacePrefixes: []string{"/"},
			},
			wantOrder: []string{"doc_cjk_space", "doc_sales"},
		},
		{
			name: "english_gerund_stem",
			query: SearchQuery{
				Query: "running", AllowedSpacePrefixes: []string{"/internal"},
			},
			wantOrder: []string{"doc_en_run"},
		},
		{
			name: "english_plural_stem",
			query: SearchQuery{
				Query: "studies", AllowedSpacePrefixes: []string{"/internal"},
			},
			wantOrder: []string{"doc_en_studies"},
		},
		{
			name: "english_lemma_stem",
			query: SearchQuery{
				Query: "study", AllowedSpacePrefixes: []string{"/"},
			},
			wantOrder: []string{"doc_en_studies"},
		},
		{
			name: "symbol_filing",
			query: SearchQuery{
				Query: "Form 10-K/A", AllowedSpacePrefixes: []string{"/"},
			},
			wantOrder: []string{"doc_symbol"},
		},
		{
			name: "symbol_percent_marker",
			query: SearchQuery{
				Query: "100% marker", AllowedSpacePrefixes: []string{"/"},
			},
			wantOrder: []string{"doc_symbol"},
		},
		{
			name: "underscore_exact_id",
			query: SearchQuery{
				Query: "obs_w1", AllowedSpacePrefixes: []string{"/"},
			},
			wantOrder: []string{"doc_underscore"},
		},
		{
			name: "underscore_waiver",
			query: SearchQuery{
				Query: "custody_waiver", AllowedSpacePrefixes: []string{"/"},
			},
			wantOrder: []string{"doc_underscore"},
		},
		{
			name: "vault_fence_regrant",
			query: SearchQuery{
				Query:                    "salary_policy",
				AllowedSpacePrefixes:     []string{"/internal", "/internal/hr/public_jobs"},
				DeniedVaultFencePrefixes: []string{"/internal/hr"},
			},
			wantOrder: []string{"doc_hr_public_jobs", "doc_internal_other"},
		},
		{
			name: "vault_fence_without_regrant",
			query: SearchQuery{
				Query:                    "salary_policy",
				AllowedSpacePrefixes:     []string{"/internal"},
				DeniedVaultFencePrefixes: []string{"/internal/hr"},
			},
			wantOrder: []string{"doc_internal_other"},
		},
		{
			name: "vault_fence_limit_does_not_leak_fenced_rows",
			query: SearchQuery{
				Query:                    "salary_policy",
				Limit:                    1,
				AllowedSpacePrefixes:     []string{"/internal", "/internal/hr/public_jobs"},
				DeniedVaultFencePrefixes: []string{"/internal/hr"},
			},
			wantOrder: []string{"doc_hr_public_jobs"},
		},
		{
			name: "prefix_confusion_sales",
			query: SearchQuery{
				Query: "policy", AllowedSpacePrefixes: []string{"/sales"},
			},
			wantOrder: []string{"doc_sales_private", "doc_sales"},
		},
		{
			name: "kind_filter",
			query: SearchQuery{
				Query: "salary_policy", Kinds: []DocumentKind{DocEntity},
				AllowedSpacePrefixes: []string{"/internal"},
			},
			wantOrder: []string{},
		},
		{
			name: "empty_allowed_prefixes",
			query: SearchQuery{
				Query: "policy", AllowedSpacePrefixes: []string{},
			},
			wantOrder: []string{},
		},
		{
			name: "special_a_colon_b",
			query: SearchQuery{
				Query: "a:b", AllowedSpacePrefixes: []string{"/sales"},
			},
			wantOrder: []string{"doc_sales"},
		},
		{
			name: "special_unclosed_quote",
			query: SearchQuery{
				Query: `"unclosed`, AllowedSpacePrefixes: []string{"/sales"},
			},
			wantOrder: []string{"doc_sales"},
		},
		{
			name: "special_stars_plain_branch",
			query: SearchQuery{
				Query: "***", AllowedSpacePrefixes: []string{"/sales"},
			},
			wantOrder: []string{"doc_sales"},
		},
		{
			name: "special_percent_underscore_and_fts",
			query: SearchQuery{
				Query: "100% _ %", AllowedSpacePrefixes: []string{"/sales"},
			},
			wantOrder: []string{"doc_sales"},
		},
		{
			name: "boolean_words_are_plain_text",
			query: SearchQuery{
				Query: "AND OR NOT ()", AllowedSpacePrefixes: []string{"/"},
			},
			wantOrder: []string{},
		},
	}
	for _, tc := range queries {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			sqliteResp := mustSearchQuery(t, sqliteBackend, tc.query)
			postgresResp := mustSearchQuery(t, postgresBackend, tc.query)
			assertSearchHitOrdering(t, sqliteResp.Hits)
			assertSearchHitOrdering(t, postgresResp.Hits)
			assertSearchHitSetsEqual(t, sqliteResp.Hits, postgresResp.Hits)
			wantOrder := strings.Join(tc.wantOrder, ",")
			if got := strings.Join(searchHitIDs(sqliteResp.Hits), ","); got != wantOrder {
				t.Fatalf("sqlite order = %q, want %q", got, wantOrder)
			}
			if got := strings.Join(searchHitIDs(postgresResp.Hits), ","); got != wantOrder {
				t.Fatalf("postgres order = %q, want %q", got, wantOrder)
			}
			for i := range sqliteResp.Hits {
				sqliteZero := sqliteResp.Hits[i].Score == 0
				postgresZero := postgresResp.Hits[i].Score == 0
				if sqliteZero != postgresZero {
					t.Fatalf("hit %q score class mismatch: sqlite=%v postgres=%v",
						sqliteResp.Hits[i].DocID, sqliteResp.Hits[i].Score, postgresResp.Hits[i].Score)
				}
			}
		})
	}
}

func testPostgresSearchReplaceAndReset(t *testing.T) {
	t.Helper()
	db, schemaDSN := pgtest.OpenTestSchemaDB(t)
	backend := openSearchPostgresBackend(t, schemaDSN, true)
	ctx := t.Context()
	mustSearchUpsert(t, backend,
		SearchDocument{
			DocID: "old_a", SpacePath: "/space_a", Kind: DocObservation,
			Title: "old", Body: "legacy_token", UpdatedCursor: 1,
		},
		SearchDocument{
			DocID: "old_b", SpacePath: "/space_a", Kind: DocObservation,
			Title: "old", Body: "legacy_token", UpdatedCursor: 2,
		},
		SearchDocument{
			DocID: "keep_b", SpacePath: "/space_b", Kind: DocObservation,
			Title: "keep", Body: "legacy_token", UpdatedCursor: 3,
		},
	)
	if err := backend.ReplaceSpaceDocuments(ctx, "/space_a", []SearchDocument{{
		DocID: "new_a", SpacePath: "/space_a", Kind: DocObservation,
		Title: "new", Body: "fresh_token", UpdatedCursor: 4,
	}}); err != nil {
		t.Fatalf("ReplaceSpaceDocuments: %v", err)
	}
	legacy := mustSearchQuery(t, backend, SearchQuery{
		Query: "legacy_token", AllowedSpacePrefixes: []string{"/"},
	})
	if got := strings.Join(searchHitIDs(legacy.Hits), ","); got != "keep_b" {
		t.Fatalf("legacy hits after replace = %q, want keep_b", got)
	}
	fresh := mustSearchQuery(t, backend, SearchQuery{
		Query: "fresh_token", AllowedSpacePrefixes: []string{"/space_a"},
	})
	if got := strings.Join(searchHitIDs(fresh.Hits), ","); got != "new_a" {
		t.Fatalf("fresh hits after replace = %q, want new_a", got)
	}
	if err := backend.ReplaceSpaceDocuments(ctx, "/space_a", []SearchDocument{{
		DocID: "wrong", SpacePath: "/space_b", Kind: DocObservation,
		Title: "wrong", Body: "wrong_token", UpdatedCursor: 5,
	}}); err == nil {
		t.Fatal("ReplaceSpaceDocuments with mismatched doc.SpacePath succeeded, want error")
	}
	preserved := mustSearchQuery(t, backend, SearchQuery{
		Query: "fresh_token", AllowedSpacePrefixes: []string{"/"},
	})
	if got := strings.Join(searchHitIDs(preserved.Hits), ","); got != "new_a" {
		t.Fatalf("failed replace did not roll back delete: hits = %q, want new_a", got)
	}
	if err := backend.ReplaceSpaceDocuments(ctx, "/space_a", nil); err != nil {
		t.Fatalf("ReplaceSpaceDocuments empty: %v", err)
	}
	afterEmpty := mustSearchQuery(t, backend, SearchQuery{
		Query: "fresh_token", AllowedSpacePrefixes: []string{"/"},
	})
	if len(afterEmpty.Hits) != 0 {
		t.Fatalf("after empty replace hits = %v, want none", searchHitIDs(afterEmpty.Hits))
	}
	if err := backend.SaveCheckpoint(ctx, ProjectionCheckpoint{JournalEpoch: 4, LastCursor: 44}); err != nil {
		t.Fatalf("SaveCheckpoint before ResetAll: %v", err)
	}
	if err := backend.ResetAll(ctx); err != nil {
		t.Fatalf("ResetAll: %v", err)
	}
	for _, query := range []string{`SELECT COUNT(*) FROM search_documents`, `SELECT COUNT(*) FROM projection_checkpoint`} {
		var count int
		if err := db.QueryRowContext(ctx, query).Scan(&count); err != nil {
			t.Fatalf("query %q: %v", query, err)
		}
		if count != 0 {
			t.Fatalf("%q = %d, want 0", query, count)
		}
	}
	cp, err := backend.LoadCheckpoint(ctx)
	if err != nil || cp.JournalEpoch != 0 || cp.LastCursor != 0 {
		t.Fatalf("checkpoint after ResetAll = %+v, err = %v, want zero", cp, err)
	}
	if err := backend.UpsertDocuments(ctx, nil); err != nil {
		t.Fatalf("UpsertDocuments(nil): %v", err)
	}
	if err := backend.ReplaceSpaceDocuments(ctx, "not a space", nil); err == nil {
		t.Fatal("ReplaceSpaceDocuments with invalid space path succeeded, want error")
	}
}

func testPostgresSearchEmptyAllowedAndRedaction(t *testing.T) {
	t.Helper()
	_, schemaDSN := pgtest.OpenTestSchemaDB(t)
	backend := openSearchPostgresBackend(t, schemaDSN, true)
	mustSearchUpsert(t, backend, SearchDocument{
		DocID: "policy_doc", SpacePath: "/sales", Kind: DocEntity,
		Title: "policy", Body: "policy", UpdatedCursor: 1,
	})
	for _, allowed := range [][]string{nil, {}} {
		resp := mustSearchQuery(t, backend, SearchQuery{
			Query: "policy", AllowedSpacePrefixes: allowed,
		})
		if resp.Hits == nil || len(resp.Hits) != 0 {
			t.Fatalf("empty allowed prefixes hits = %#v, want non-nil empty", resp.Hits)
		}
	}
	testPostgresOpenRedaction(t)
	opened, err := OpenPostgresProjection(t.Context(), schemaDSN)
	if err != nil {
		t.Fatalf("OpenPostgresProjection(schemaDSN): %v", err)
	}
	if err := opened.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := opened.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func testPostgresSearchOverflowAndNegativeCheckpoint(t *testing.T) {
	t.Helper()
	db, schemaDSN := pgtest.OpenTestSchemaDB(t)
	backend := openSearchPostgresBackend(t, schemaDSN, true)
	ctx := t.Context()
	const outOfRange = uint64(math.MaxInt64) + 1

	if err := backend.SaveCheckpoint(ctx, ProjectionCheckpoint{JournalEpoch: 3, LastCursor: 9}); err != nil {
		t.Fatalf("seed SaveCheckpoint: %v", err)
	}
	for _, cp := range []ProjectionCheckpoint{
		{JournalEpoch: outOfRange, LastCursor: 9},
		{JournalEpoch: 3, LastCursor: outOfRange},
	} {
		if err := backend.SaveCheckpoint(ctx, cp); err == nil {
			t.Fatalf("SaveCheckpoint(%+v) error = nil, want range error", cp)
		}
	}
	got, err := backend.LoadCheckpoint(ctx)
	if err != nil || got.JournalEpoch != 3 || got.LastCursor != 9 {
		t.Fatalf("checkpoint after rejected saves = %+v, err = %v, want {3 9}", got, err)
	}

	mustSearchUpsert(t, backend, SearchDocument{
		DocID: "seed", SpacePath: "/team", Kind: DocEntity,
		Title: "seed", Body: "seedmarker", UpdatedCursor: 1,
	})
	for _, bad := range []SearchDocument{
		{
			DocID: "bad_rev", SpacePath: "/team", Kind: DocEntity,
			Title: "badrev", Body: "badrevmarker", RevID: outOfRange, UpdatedCursor: 2,
		},
		{
			DocID: "bad_cursor", SpacePath: "/team", Kind: DocEntity,
			Title: "badcursor", Body: "badcursormarker", UpdatedCursor: outOfRange,
		},
	} {
		err := backend.UpsertDocuments(ctx, []SearchDocument{
			{
				DocID: "transient", SpacePath: "/team", Kind: DocEntity,
				Title: "transient", Body: "transientmarker", UpdatedCursor: 5,
			},
			bad,
		})
		if err == nil {
			t.Fatalf("UpsertDocuments(%s) error = nil, want range error", bad.DocID)
		}
		if resp := mustSearchQuery(t, backend, SearchQuery{
			Query: "transientmarker", AllowedSpacePrefixes: []string{"/"},
		}); len(resp.Hits) != 0 {
			t.Fatalf("partial upsert leaked transient doc: %v", searchHitIDs(resp.Hits))
		}
		if resp := mustSearchQuery(t, backend, SearchQuery{
			Query: "seedmarker", AllowedSpacePrefixes: []string{"/"},
		}); len(resp.Hits) != 1 || resp.Hits[0].DocID != "seed" {
			t.Fatalf("seed doc missing after rejected upsert: %v", searchHitIDs(resp.Hits))
		}
	}
	err = backend.ReplaceSpaceDocuments(ctx, "/team", []SearchDocument{
		{
			DocID: "new_team", SpacePath: "/team", Kind: DocEntity,
			Title: "new", Body: "newteammarker", UpdatedCursor: 2,
		},
		{
			DocID: "bad_team", SpacePath: "/team", Kind: DocEntity,
			Title: "bad", Body: "badteammarker", UpdatedCursor: outOfRange,
		},
	})
	if err == nil {
		t.Fatal("ReplaceSpaceDocuments with overflow succeeded, want error")
	}
	if resp := mustSearchQuery(t, backend, SearchQuery{
		Query: "seedmarker", AllowedSpacePrefixes: []string{"/team"},
	}); len(resp.Hits) != 1 || resp.Hits[0].DocID != "seed" {
		t.Fatalf("failed replace lost original doc: %v", searchHitIDs(resp.Hits))
	}
	if resp := mustSearchQuery(t, backend, SearchQuery{
		Query: "newteammarker", AllowedSpacePrefixes: []string{"/team"},
	}); len(resp.Hits) != 0 {
		t.Fatalf("failed replace leaked new doc: %v", searchHitIDs(resp.Hits))
	}

	for _, seed := range [][2]int64{{-1, 0}, {0, -1}} {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO projection_checkpoint (id, journal_epoch, last_cursor) VALUES (1, $1, $2)
			 ON CONFLICT (id) DO UPDATE SET journal_epoch = EXCLUDED.journal_epoch, last_cursor = EXCLUDED.last_cursor`,
			seed[0], seed[1],
		); err != nil {
			t.Fatalf("seed negative checkpoint (%d,%d): %v", seed[0], seed[1], err)
		}
		if _, err := backend.LoadCheckpoint(ctx); err == nil {
			t.Fatalf("LoadCheckpoint(%d,%d) error = nil, want negative rejection", seed[0], seed[1])
		}
	}
}

func testPostgresSearchAutoMigrateFalseAndReopen(t *testing.T) {
	t.Helper()
	db, schemaDSN := pgtest.OpenTestSchemaDB(t)
	ctx := t.Context()
	notReady, err := OpenPostgresProjectionWithOptions(ctx, schemaDSN, false)
	if notReady != nil {
		_ = notReady.Close()
	}
	if !errors.Is(err, dbmigrate.ErrSchemaNotInitialized) {
		t.Fatalf("autoMigrate=false on empty schema err = %v, want ErrSchemaNotInitialized", err)
	}
	for _, table := range []string{"erya_schema_migrations", "search_documents", "projection_checkpoint"} {
		var exists bool
		if err := db.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
			t.Fatalf("probe table %s: %v", table, err)
		}
		if exists {
			t.Fatalf("autoMigrate=false created table %s", table)
		}
	}

	created := openSearchPostgresBackend(t, schemaDSN, true)
	mustSearchUpsert(t, created, SearchDocument{
		DocID: "persisted", SpacePath: "/persist", Kind: DocEntity,
		Title: "persisted", Body: "persistent postgres marker", RevID: 8, UpdatedCursor: 12,
	})
	if err := created.SaveCheckpoint(ctx, ProjectionCheckpoint{JournalEpoch: 2, LastCursor: 12}); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	if err := created.Close(); err != nil {
		t.Fatalf("Close created backend: %v", err)
	}
	if err := created.Close(); err != nil {
		t.Fatalf("second Close created backend: %v", err)
	}

	var migrationRows int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM erya_schema_migrations WHERE component = $1 AND version = 1`,
		string(dbmigrate.ComponentSearch),
	).Scan(&migrationRows); err != nil {
		t.Fatalf("query search migration row: %v", err)
	}
	if migrationRows != 1 {
		t.Fatalf("search migration rows = %d, want 1", migrationRows)
	}
	for column, wantType := range map[string]string{
		"stemmed_text":   "text",
		"rev_id":         "bigint",
		"updated_cursor": "bigint",
		"search_tsv":     "tsvector",
	} {
		var dataType string
		if err := db.QueryRowContext(ctx,
			`SELECT data_type FROM information_schema.columns
			 WHERE table_schema = current_schema() AND table_name = 'search_documents' AND column_name = $1`,
			column,
		).Scan(&dataType); err != nil {
			t.Fatalf("query column type %s: %v", column, err)
		}
		if dataType != wantType {
			t.Fatalf("column %s type = %q, want %q", column, dataType, wantType)
		}
	}
	var generated string
	if err := db.QueryRowContext(ctx,
		`SELECT is_generated FROM information_schema.columns
		 WHERE table_schema = current_schema() AND table_name = 'search_documents' AND column_name = 'search_tsv'`,
	).Scan(&generated); err != nil {
		t.Fatalf("query search_tsv generated flag: %v", err)
	}
	if generated != "ALWAYS" {
		t.Fatalf("search_tsv is_generated = %q, want ALWAYS", generated)
	}
	for _, index := range []string{"idx_search_documents_tsv", "idx_search_documents_space_kind"} {
		var exists bool
		if err := db.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM pg_indexes
			 WHERE schemaname = current_schema() AND tablename = 'search_documents' AND indexname = $1)`,
			index,
		).Scan(&exists); err != nil {
			t.Fatalf("probe index %s: %v", index, err)
		}
		if !exists {
			t.Fatalf("expected index %s on search_documents", index)
		}
	}

	reopened := openSearchPostgresBackend(t, schemaDSN, false)
	cp, err := reopened.LoadCheckpoint(ctx)
	if err != nil || cp.JournalEpoch != 2 || cp.LastCursor != 12 {
		t.Fatalf("reopened checkpoint = %+v, err = %v, want {2 12}", cp, err)
	}
	resp := mustSearchQuery(t, reopened, SearchQuery{
		Query: "persistent", AllowedSpacePrefixes: []string{"/persist"},
	})
	if len(resp.Hits) != 1 || resp.Hits[0].DocID != "persisted" {
		t.Fatalf("reopened query hits = %+v, want persisted", resp.Hits)
	}
}

func TestPostgresSearch_Adversarial(t *testing.T) {
	t.Run("query_plan_wildcard_and_prefix_escaping", testPostgresQueryPlanAdversarial)
	t.Run("wildcard_and_multi_token_escaping", testPostgresAdversarialWildcards)
	t.Run("prefix_confusion_and_vault_fence_regrant", testPostgresAdversarialPrefixes)
}

func testPostgresQueryPlanAdversarial(t *testing.T) {
	t.Helper()
	query := `100%_literal \ 'quoted' %`
	q := SearchQuery{
		Query: query, AllowedSpacePrefixes: []string{"/sales"},
		DeniedVaultFencePrefixes: []string{"/sales/private"},
	}
	tokens := strings.Fields(query)
	plan, ok := buildPostgresQueryPlan(q, tokens, []string{"/sales"}, []string{"/sales/private"})
	if !ok {
		t.Fatal("buildPostgresQueryPlan adversarial returned ok=false")
	}
	if strings.Contains(plan.sql, "ILIKE") {
		t.Fatalf("adversarial plan unexpectedly uses ILIKE wildcard matching:\n%s", plan.sql)
	}
	if strings.Count(plan.sql, "STRPOS(") != len(tokens) {
		t.Fatalf("STRPOS count = %d, want %d:\n%s", strings.Count(plan.sql, "STRPOS("), len(tokens), plan.sql)
	}
	if !strings.Contains(plan.sql, `LIKE $`) || !strings.Contains(plan.sql, `ESCAPE '\'`) {
		t.Fatalf("scope prefix does not use escaped LIKE:\n%s", plan.sql)
	}
	if got := maxPostgresPlaceholder(t, plan.sql); got != len(plan.args) {
		t.Fatalf("max placeholder $%d != arg count %d", got, len(plan.args))
	}
}

func testPostgresAdversarialWildcards(t *testing.T) {
	t.Helper()
	_, schemaDSN := pgtest.OpenTestSchemaDB(t)
	sqliteBackend := openSearchSQLiteBackend(t, ":memory:")
	postgresBackend := openSearchPostgresBackend(t, schemaDSN, true)
	docs := []SearchDocument{
		{
			DocID: "doc_literal", SpacePath: "/sales", Kind: DocEntity,
			Title:         `Sales 100% *** policy`,
			Body:          `a:b "unclosed alpha beta 黑色手提箱 100%_literal \ path 'quoted'`,
			UpdatedCursor: 1,
		},
		{
			DocID: "doc_other", SpacePath: "/sales", Kind: DocEntity,
			Title: "other", Body: "alpha beta gamma delta", UpdatedCursor: 2,
		},
		{
			DocID: "doc_wildcard_decoy", SpacePath: "/sales", Kind: DocEntity,
			Title: "decoy", Body: "100Xliteral", UpdatedCursor: 3,
		},
	}
	mustSearchUpsert(t, sqliteBackend, docs...)
	mustSearchUpsert(t, postgresBackend, docs...)
	queries := []struct {
		name  string
		query string
		want  []string
	}{
		{name: "percent_underscore_literal", query: "100%_literal", want: []string{"doc_literal"}},
		{name: "multi_token_and", query: "alpha beta", want: []string{"doc_other", "doc_literal"}},
		{name: "multi_token_and_no_or", query: "gamma 黑色手提箱", want: []string{}},
		{name: "colon_token", query: "a:b", want: []string{"doc_literal"}},
		{name: "unclosed_quote", query: `"unclosed`, want: []string{"doc_literal"}},
		{name: "backslash_literal", query: `\`, want: []string{"doc_literal"}},
		{name: "single_quote_literal", query: `'quoted'`, want: []string{"doc_literal"}},
		{name: "percent_token", query: `%`, want: []string{"doc_literal"}},
		{name: "stars_plain_branch", query: "***", want: []string{"doc_literal"}},
	}
	for _, tc := range queries {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			q := SearchQuery{Query: tc.query, AllowedSpacePrefixes: []string{"/sales"}}
			sqliteResp := mustSearchQuery(t, sqliteBackend, q)
			postgresResp := mustSearchQuery(t, postgresBackend, q)
			assertSearchHitOrdering(t, sqliteResp.Hits)
			assertSearchHitOrdering(t, postgresResp.Hits)
			assertSearchHitSetsEqual(t, sqliteResp.Hits, postgresResp.Hits)
			want := strings.Join(tc.want, ",")
			if got := strings.Join(searchHitIDs(sqliteResp.Hits), ","); got != want {
				t.Fatalf("sqlite hits = %q, want %q", got, want)
			}
			if got := strings.Join(searchHitIDs(postgresResp.Hits), ","); got != want {
				t.Fatalf("postgres hits = %q, want %q", got, want)
			}
		})
	}
}

func testPostgresAdversarialPrefixes(t *testing.T) {
	t.Helper()
	_, schemaDSN := pgtest.OpenTestSchemaDB(t)
	sqliteBackend := openSearchSQLiteBackend(t, ":memory:")
	postgresBackend := openSearchPostgresBackend(t, schemaDSN, true)
	docs := []SearchDocument{
		{DocID: "doc_sales", SpacePath: "/sales", Kind: DocEntity, Title: "Sales policy", Body: "sales policy", UpdatedCursor: 1},
		{DocID: "doc_sales_archive", SpacePath: "/sales_archive", Kind: DocEntity, Title: "Archive policy", Body: "sales policy", UpdatedCursor: 2},
		{DocID: "doc_sales_private", SpacePath: "/sales/private", Kind: DocEntity, Title: "Private policy", Body: "sales policy", UpdatedCursor: 3},
		{DocID: "doc_internal", SpacePath: "/internal", Kind: DocEntity, Title: "Internal policy", Body: "salary_policy", UpdatedCursor: 4},
		{DocID: "doc_internal_other", SpacePath: "/internal/other", Kind: DocEntity, Title: "Other policy", Body: "salary_policy", UpdatedCursor: 5},
		{DocID: "doc_hr", SpacePath: "/internal/hr", Kind: DocEntity, Title: "HR policy", Body: "salary_policy", UpdatedCursor: 6},
		{DocID: "doc_hr_secret", SpacePath: "/internal/hr/secret", Kind: DocEntity, Title: "Secret policy", Body: "salary_policy", UpdatedCursor: 7},
		{DocID: "doc_hr_public_jobs", SpacePath: "/internal/hr/public_jobs", Kind: DocEntity, Title: "Jobs policy", Body: "salary_policy", UpdatedCursor: 8},
	}
	mustSearchUpsert(t, sqliteBackend, docs...)
	mustSearchUpsert(t, postgresBackend, docs...)
	cases := []struct {
		name  string
		query SearchQuery
		want  []string
	}{
		{
			name: "allowed_prefix_does_not_match_sibling_prefix",
			query: SearchQuery{
				Query: "policy", AllowedSpacePrefixes: []string{"/sales"},
			},
			want: []string{"doc_sales", "doc_sales_private"},
		},
		{
			name: "allowed_sibling_prefix_is_distinct",
			query: SearchQuery{
				Query: "policy", AllowedSpacePrefixes: []string{"/sales_archive"},
			},
			want: []string{"doc_sales_archive"},
		},
		{
			name: "denied_child_fence",
			query: SearchQuery{
				Query: "policy", AllowedSpacePrefixes: []string{"/sales"},
				DeniedVaultFencePrefixes: []string{"/sales/private"},
			},
			want: []string{"doc_sales"},
		},
		{
			name: "vault_fence_with_regranted_child",
			query: SearchQuery{
				Query:                    "salary_policy",
				AllowedSpacePrefixes:     []string{"/internal", "/internal/hr/public_jobs"},
				DeniedVaultFencePrefixes: []string{"/internal/hr"},
			},
			want: []string{"doc_hr_public_jobs", "doc_internal", "doc_internal_other"},
		},
		{
			name: "vault_fence_without_regrant_blocks_child",
			query: SearchQuery{
				Query:                    "salary_policy",
				AllowedSpacePrefixes:     []string{"/internal"},
				DeniedVaultFencePrefixes: []string{"/internal/hr"},
			},
			want: []string{"doc_internal", "doc_internal_other"},
		},
		{
			name: "vault_fence_limit_consumed_only_by_visible_rows",
			query: SearchQuery{
				Query:                    "salary_policy",
				Limit:                    1,
				AllowedSpacePrefixes:     []string{"/internal", "/internal/hr/public_jobs"},
				DeniedVaultFencePrefixes: []string{"/internal/hr"},
			},
			want: []string{"doc_hr_public_jobs"},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			sqliteResp := mustSearchQuery(t, sqliteBackend, tc.query)
			postgresResp := mustSearchQuery(t, postgresBackend, tc.query)
			assertSearchHitOrdering(t, sqliteResp.Hits)
			assertSearchHitOrdering(t, postgresResp.Hits)
			assertSearchHitSetsEqual(t, sqliteResp.Hits, postgresResp.Hits)
			for _, hit := range postgresResp.Hits {
				if !domain.MatchSearchScope(
					hit.SpacePath,
					tc.query.AllowedSpacePrefixes,
					tc.query.DeniedVaultFencePrefixes,
				) {
					t.Fatalf("postgres leaked out-of-scope hit %+v", hit)
				}
			}
			wantSet := append([]string(nil), tc.want...)
			gotSet := append([]string(nil), searchHitIDs(postgresResp.Hits)...)
			if len(wantSet) != len(gotSet) {
				t.Fatalf("postgres hits = %v, want set %v", gotSet, wantSet)
			}
			gotMap := make(map[string]bool, len(gotSet))
			for _, id := range gotSet {
				gotMap[id] = true
			}
			for _, id := range wantSet {
				if !gotMap[id] {
					t.Fatalf("postgres hits = %v, want set %v", gotSet, wantSet)
				}
			}
		})
	}
}
