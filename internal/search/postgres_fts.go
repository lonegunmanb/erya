package search

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/lonegunmanb/erya/internal/dbmigrate"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/pgutil"
)

const upsertPostgresDocumentSQL = `INSERT INTO search_documents
	(doc_id, space_path, kind, entity_id, title, body, stemmed_text, rev_id, updated_cursor)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT (doc_id) DO UPDATE SET
	  space_path = EXCLUDED.space_path,
	  kind = EXCLUDED.kind,
	  entity_id = EXCLUDED.entity_id,
	  title = EXCLUDED.title,
	  body = EXCLUDED.body,
	  stemmed_text = EXCLUDED.stemmed_text,
	  rev_id = EXCLUDED.rev_id,
	  updated_cursor = EXCLUDED.updated_cursor`

const savePostgresCheckpointSQL = `INSERT INTO projection_checkpoint (id, journal_epoch, last_cursor)
	VALUES (1, ?, ?)
	ON CONFLICT (id) DO UPDATE SET
	  journal_epoch = EXCLUDED.journal_epoch,
	  last_cursor = EXCLUDED.last_cursor`

const postgresSearchFTSQueryTemplate = `
	WITH fts_hits AS (
	  SELECT m.doc_id AS doc_id,
	         ts_rank(m.search_tsv, plainto_tsquery('simple', ?), 1)::double precision AS score
	  FROM search_documents m
	  WHERE m.search_tsv @@ plainto_tsquery('simple', ?)
	    AND %s %s
	),
	sub_hits AS (
	  SELECT m.doc_id AS doc_id, 0.0::double precision AS score
	  FROM search_documents m
	  WHERE %s %s AND %s
	),
	merged AS (
	  SELECT doc_id, MAX(score) AS score FROM (
	    SELECT doc_id, score FROM fts_hits
	    UNION ALL
	    SELECT doc_id, score FROM sub_hits
	  ) AS combined_hits
	  GROUP BY doc_id
	)
	SELECT m.doc_id, m.space_path, m.kind, m.entity_id, m.title, m.body,
	       m.rev_id, merged.score
	FROM merged JOIN search_documents m ON m.doc_id = merged.doc_id
	ORDER BY merged.score DESC, m.doc_id ASC
	LIMIT ?`

const postgresSearchPlainQueryTemplate = `
	SELECT m.doc_id, m.space_path, m.kind, m.entity_id, m.title, m.body,
	       m.rev_id, 0.0::double precision
	FROM search_documents m
	WHERE %s %s AND %s
	ORDER BY m.doc_id ASC
	LIMIT ?`

// PostgresBackend implements ProjectionBackend on PostgreSQL using a stemmed
// tsvector index with a deterministic substring fallback for CJK and symbols.
type PostgresBackend struct {
	db  *sql.DB
	dsn string
}

var _ ProjectionBackend = (*PostgresBackend)(nil)

// OpenPostgresProjection opens the PostgreSQL search projection with automatic
// schema migration enabled.
func OpenPostgresProjection(ctx context.Context, dsn string) (*PostgresBackend, error) {
	return OpenPostgresProjectionWithOptions(ctx, dsn, true)
}

// OpenPostgresProjectionWithOptions opens the PostgreSQL search projection and
// either migrates or verifies the versioned search schema.
func OpenPostgresProjectionWithOptions(
	ctx context.Context,
	dsn string,
	autoMigrate bool,
) (*PostgresBackend, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("postgres search projection DSN must not be empty")
	}
	db, err := pgutil.OpenDB(ctx, dsn, pgutil.PoolOptions{})
	if err != nil {
		return nil, pgutil.SanitizeError(fmt.Errorf("open postgres search projection: %w", err), dsn)
	}
	if err := migratePostgresSearchSchema(ctx, db, autoMigrate); err != nil {
		_ = db.Close()
		return nil, pgutil.SanitizeError(fmt.Errorf("initialize postgres search projection: %w", err), dsn)
	}
	return &PostgresBackend{db: db, dsn: dsn}, nil
}

func migratePostgresSearchSchema(ctx context.Context, db *sql.DB, autoMigrate bool) error {
	migrations := Migrations()
	if autoMigrate {
		_, err := dbmigrate.Migrate(
			ctx,
			db,
			pgutil.DialectPostgres,
			dbmigrate.ComponentSearch,
			migrations,
			dbmigrate.MigrateOptions{},
		)
		return err
	}
	return dbmigrate.CheckReady(
		ctx,
		db,
		pgutil.DialectPostgres,
		dbmigrate.ComponentSearch,
		migrations,
	)
}

func (b *PostgresBackend) UpsertDocuments(ctx context.Context, docs []SearchDocument) error {
	if len(docs) == 0 {
		return nil
	}
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return b.sanitize(fmt.Errorf("begin postgres upsert transaction: %w", err))
	}
	defer func() { _ = tx.Rollback() }()
	for _, doc := range docs {
		norm, normErr := normalizeDocument(doc, "")
		if normErr != nil {
			return normErr
		}
		if upsertErr := upsertPostgresDocumentTx(ctx, tx, norm); upsertErr != nil {
			return b.sanitize(upsertErr)
		}
	}
	if err := tx.Commit(); err != nil {
		return b.sanitize(fmt.Errorf("commit postgres upsert transaction: %w", err))
	}
	return nil
}

func (b *PostgresBackend) ReplaceSpaceDocuments(
	ctx context.Context,
	spacePath string,
	docs []SearchDocument,
) error {
	normSpace, err := domain.NormalizeSpacePath(spacePath)
	if err != nil {
		return fmt.Errorf("normalize replace space path %q: %w", spacePath, err)
	}
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return b.sanitize(fmt.Errorf("begin postgres replace transaction: %w", err))
	}
	defer func() { _ = tx.Rollback() }()
	deleteQuery := pgutil.Rebind(pgutil.DialectPostgres, `DELETE FROM search_documents WHERE space_path = ?`)
	if _, err := tx.ExecContext(ctx, deleteQuery, normSpace); err != nil {
		return b.sanitize(fmt.Errorf("delete postgres docs for %q: %w", normSpace, err))
	}
	for _, doc := range docs {
		norm, normErr := normalizeDocument(doc, normSpace)
		if normErr != nil {
			return normErr
		}
		if upsertErr := upsertPostgresDocumentTx(ctx, tx, norm); upsertErr != nil {
			return b.sanitize(upsertErr)
		}
	}
	if err := tx.Commit(); err != nil {
		return b.sanitize(fmt.Errorf("commit postgres replace transaction: %w", err))
	}
	return nil
}

func (b *PostgresBackend) ResetAll(ctx context.Context) error {
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return b.sanitize(fmt.Errorf("begin postgres reset transaction: %w", err))
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []string{
		`DELETE FROM search_documents`,
		`DELETE FROM projection_checkpoint`,
	} {
		if _, execErr := tx.ExecContext(ctx, stmt); execErr != nil {
			return b.sanitize(fmt.Errorf("reset postgres search projection: %w", execErr))
		}
	}
	if err := tx.Commit(); err != nil {
		return b.sanitize(fmt.Errorf("commit postgres reset transaction: %w", err))
	}
	return nil
}

func (b *PostgresBackend) LoadCheckpoint(ctx context.Context) (ProjectionCheckpoint, error) {
	var epoch, cursor int64
	err := b.db.QueryRowContext(
		ctx,
		`SELECT journal_epoch, last_cursor FROM projection_checkpoint WHERE id = 1`,
	).Scan(&epoch, &cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectionCheckpoint{}, nil
	}
	if err != nil {
		return ProjectionCheckpoint{}, b.sanitize(fmt.Errorf("load postgres projection checkpoint: %w", err))
	}
	epochValue, err := int64ToUint64Checked("journal_epoch", epoch)
	if err != nil {
		return ProjectionCheckpoint{}, fmt.Errorf("load postgres projection checkpoint: %w", err)
	}
	cursorValue, err := int64ToUint64Checked("last_cursor", cursor)
	if err != nil {
		return ProjectionCheckpoint{}, fmt.Errorf("load postgres projection checkpoint: %w", err)
	}
	return ProjectionCheckpoint{
		JournalEpoch: epochValue,
		LastCursor:   cursorValue,
	}, nil
}

func (b *PostgresBackend) SaveCheckpoint(ctx context.Context, cp ProjectionCheckpoint) error {
	epoch, err := uint64ToInt64Checked("journal_epoch", cp.JournalEpoch)
	if err != nil {
		return fmt.Errorf("save postgres projection checkpoint: %w", err)
	}
	cursor, err := uint64ToInt64Checked("last_cursor", cp.LastCursor)
	if err != nil {
		return fmt.Errorf("save postgres projection checkpoint: %w", err)
	}
	query := pgutil.Rebind(pgutil.DialectPostgres, savePostgresCheckpointSQL)
	if _, err := b.db.ExecContext(ctx, query, epoch, cursor); err != nil {
		return b.sanitize(fmt.Errorf("save postgres projection checkpoint: %w", err))
	}
	return nil
}

func (b *PostgresBackend) Query(ctx context.Context, q SearchQuery) (SearchResponse, error) {
	empty := SearchResponse{Hits: []SearchHit{}}
	tokens := strings.Fields(strings.TrimSpace(q.Query))
	allowed, denied := normalizeScopePrefixes(q.AllowedSpacePrefixes, q.DeniedVaultFencePrefixes)
	if len(tokens) == 0 || len(allowed) == 0 {
		return empty, nil
	}
	plan, ok := buildPostgresQueryPlan(q, tokens, allowed, denied)
	if !ok {
		return empty, nil
	}
	rows, err := b.db.QueryContext(ctx, plan.sql, plan.args...)
	if err != nil {
		return empty, b.sanitize(fmt.Errorf("query postgres projection documents: %w", err))
	}
	defer func() { _ = rows.Close() }()
	hits, err := scanHits(rows, plan)
	if err != nil {
		return empty, b.sanitize(err)
	}
	return SearchResponse{Hits: hits}, nil
}

func (b *PostgresBackend) Close() error {
	if b == nil || b.db == nil {
		return nil
	}
	if err := b.db.Close(); err != nil {
		return b.sanitize(fmt.Errorf("close postgres search projection: %w", err))
	}
	return nil
}

func (b *PostgresBackend) sanitize(err error) error {
	if err == nil {
		return nil
	}
	return pgutil.SanitizeError(err, b.dsn)
}

func upsertPostgresDocumentTx(ctx context.Context, tx *sql.Tx, doc SearchDocument) error {
	revID, err := uint64ToInt64Checked("rev_id", doc.RevID)
	if err != nil {
		return fmt.Errorf("upsert postgres doc %q: %w", doc.DocID, err)
	}
	updatedCursor, err := uint64ToInt64Checked("updated_cursor", doc.UpdatedCursor)
	if err != nil {
		return fmt.Errorf("upsert postgres doc %q: %w", doc.DocID, err)
	}
	stemmedText := stemSearchText(doc.Title) + " " + stemSearchText(doc.Body)
	query := pgutil.Rebind(pgutil.DialectPostgres, upsertPostgresDocumentSQL)
	if _, err := tx.ExecContext(
		ctx,
		query,
		doc.DocID,
		doc.SpacePath,
		string(doc.Kind),
		doc.EntityID,
		doc.Title,
		doc.Body,
		stemmedText,
		revID,
		updatedCursor,
	); err != nil {
		return fmt.Errorf("upsert postgres doc %q: %w", doc.DocID, err)
	}
	return nil
}

func buildPostgresQueryPlan(
	q SearchQuery,
	tokens []string,
	allowed []string,
	denied []string,
) (queryPlan, bool) {
	scopeSQL, scopeArgs := buildScopeClause(allowed, denied)
	spacePrefix := ""
	if trimmed := strings.TrimSpace(q.SpacePrefix); trimmed != "" {
		norm, err := domain.NormalizeSpacePath(trimmed)
		if err != nil {
			return queryPlan{}, false
		}
		spacePrefix = norm
		prefixSQL, prefixArgs := withinClause("m.space_path", norm)
		scopeSQL = "(" + scopeSQL + " AND " + prefixSQL + ")"
		scopeArgs = append(scopeArgs, prefixArgs...)
	}
	kindSQL, kindArgs := buildKindClause(q.Kinds)
	subSQL, subArgs := buildPostgresSubstringClause(tokens)
	limit := clampLimit(q.Limit)
	ftsText := stemSearchText(q.Query)
	plan := queryPlan{
		allowed: allowed, denied: denied, spacePrefix: spacePrefix, query: q.Query,
	}
	if hasSearchableRune(ftsText) {
		plan.sql = pgutil.Rebind(
			pgutil.DialectPostgres,
			fmt.Sprintf(postgresSearchFTSQueryTemplate, scopeSQL, kindSQL, scopeSQL, kindSQL, subSQL),
		)
		plan.args = make([]any, 0, 2+2*len(scopeArgs)+2*len(kindArgs)+len(subArgs)+1)
		plan.args = append(plan.args, ftsText, ftsText)
		plan.args = append(plan.args, scopeArgs...)
		plan.args = append(plan.args, kindArgs...)
		plan.args = append(plan.args, scopeArgs...)
		plan.args = append(plan.args, kindArgs...)
		plan.args = append(plan.args, subArgs...)
		plan.args = append(plan.args, limit)
		return plan, true
	}
	plan.sql = pgutil.Rebind(
		pgutil.DialectPostgres,
		fmt.Sprintf(postgresSearchPlainQueryTemplate, scopeSQL, kindSQL, subSQL),
	)
	plan.args = make([]any, 0, len(scopeArgs)+len(kindArgs)+len(subArgs)+1)
	plan.args = append(plan.args, scopeArgs...)
	plan.args = append(plan.args, kindArgs...)
	plan.args = append(plan.args, subArgs...)
	plan.args = append(plan.args, limit)
	return plan, true
}

func buildPostgresSubstringClause(tokens []string) (string, []any) {
	parts := make([]string, len(tokens))
	args := make([]any, len(tokens))
	for i, token := range tokens {
		parts[i] = `STRPOS(LOWER(m.title || ' ' || m.body), LOWER(?)) > 0`
		args[i] = token
	}
	return strings.Join(parts, " AND "), args
}
