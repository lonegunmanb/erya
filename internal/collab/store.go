package collab

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/lonegunmanb/erya/internal/dbmigrate"
	"github.com/lonegunmanb/erya/internal/pgutil"
	"github.com/lonegunmanb/erya/internal/protocol"
)

var collabSchema = []string{
	`CREATE TABLE IF NOT EXISTS wiki_documents (
		entity_id TEXT NOT NULL,
		version INTEGER NOT NULL,
		content_markdown TEXT NOT NULL,
		author_principal TEXT NOT NULL,
		summary TEXT NOT NULL,
		created_at TEXT NOT NULL,
		PRIMARY KEY (entity_id, version)
	)`,
	`CREATE TABLE IF NOT EXISTS wiki_proposals (
		proposal_id TEXT PRIMARY KEY,
		entity_id TEXT NOT NULL,
		linked_pending_id TEXT NOT NULL DEFAULT '',
		base_version INTEGER NOT NULL,
		proposed_markdown TEXT NOT NULL,
		retract_links_json TEXT NOT NULL,
		pending_adds_json TEXT NOT NULL,
		summary TEXT NOT NULL,
		author_principal TEXT NOT NULL,
		status TEXT NOT NULL,
		review_comment TEXT NOT NULL DEFAULT '',
		reviewed_by TEXT,
		created_at TEXT NOT NULL,
		lease_token TEXT NOT NULL DEFAULT '',
		lease_expires_at TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE TABLE IF NOT EXISTS wiki_saga_operations (
		operation_id TEXT PRIMARY KEY,
		proposal_id TEXT NOT NULL DEFAULT '',
		entity_id TEXT NOT NULL,
		base_version INTEGER NOT NULL,
		target_version INTEGER NOT NULL,
		owner_space_path TEXT NOT NULL,
		revision_id INTEGER NOT NULL DEFAULT 0,
		observation_ids_json TEXT NOT NULL DEFAULT '[]',
		claim_ids_json TEXT NOT NULL DEFAULT '[]',
		tombstone_ids_json TEXT NOT NULL DEFAULT '[]',
		link_ids_json TEXT NOT NULL DEFAULT '[]',
		updated_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS user_drafts (
		owner_user_id TEXT NOT NULL,
		entity_id TEXT NOT NULL,
		draft_id TEXT NOT NULL DEFAULT '',
		draft_rev INTEGER NOT NULL DEFAULT 1,
		content_markdown TEXT NOT NULL,
		summary TEXT NOT NULL,
		last_editor_principal TEXT NOT NULL DEFAULT '',
		delegation_id TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL,
		PRIMARY KEY (owner_user_id, entity_id)
	)`,
	`CREATE TABLE IF NOT EXISTS draft_deltas (
		draft_id TEXT NOT NULL,
		rev INTEGER NOT NULL,
		base_rev INTEGER NOT NULL,
		changes_json TEXT NOT NULL,
		inverse_changes_json TEXT NOT NULL,
		editor_principal TEXT NOT NULL DEFAULT '',
		delegation_id TEXT NOT NULL DEFAULT '',
		operation_id TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		PRIMARY KEY (draft_id, rev)
	)`,
	`CREATE TABLE IF NOT EXISTS draft_idempotency_receipts (
		draft_id TEXT NOT NULL,
		operation_id TEXT NOT NULL,
		request_hash TEXT NOT NULL,
		result_rev INTEGER NOT NULL,
		response_json TEXT NOT NULL,
		created_at TEXT NOT NULL,
		expires_at TEXT NOT NULL,
		PRIMARY KEY (draft_id, operation_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_draft_idempotency_receipts_expires ON draft_idempotency_receipts(draft_id, expires_at)`,
	`CREATE INDEX IF NOT EXISTS idx_draft_idempotency_receipts_expires_at ON draft_idempotency_receipts(expires_at)`,
	`CREATE TABLE IF NOT EXISTS delegation_credentials (
		delegation_id TEXT PRIMARY KEY,
		owner_user_id TEXT NOT NULL,
		agent_id TEXT NOT NULL,
		token_hash TEXT NOT NULL UNIQUE,
		scopes_json TEXT NOT NULL,
		draft_id TEXT NOT NULL DEFAULT '',
		space_prefix TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		expires_at TEXT NOT NULL,
		revoked_at TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_delegation_credentials_owner ON delegation_credentials(owner_user_id)`,
	`CREATE TABLE IF NOT EXISTS review_comments (
		comment_id TEXT PRIMARY KEY,
		space_path TEXT NOT NULL,
		target_kind TEXT NOT NULL,
		target_id TEXT NOT NULL,
		parent_comment_id TEXT NOT NULL DEFAULT '',
		anchor_ref TEXT NOT NULL DEFAULT '',
		body TEXT NOT NULL,
		author_principal TEXT NOT NULL,
		resolved INTEGER NOT NULL DEFAULT 0,
		resolved_by TEXT,
		created_at TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_wiki_proposals_entity_status ON wiki_proposals(entity_id, status)`,
	`CREATE INDEX IF NOT EXISTS idx_review_comments_target ON review_comments(target_kind, target_id, space_path)`,
	`CREATE TABLE IF NOT EXISTS overlays (
		overlay_id TEXT PRIMARY KEY,
		space_path TEXT NOT NULL,
		idempotency_key TEXT NOT NULL DEFAULT '',
		title TEXT NOT NULL,
		description_markdown TEXT NOT NULL DEFAULT '',
		description_version INTEGER NOT NULL DEFAULT 1,
		author_principal TEXT NOT NULL,
		base_rev_id INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL,
		current_rev INTEGER NOT NULL DEFAULT 0,
		applied_revision_id INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		updated_by TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_overlays_space_status ON overlays(space_path, status)`,
	`CREATE TABLE IF NOT EXISTS overlay_revisions (
		overlay_id TEXT NOT NULL,
		rev INTEGER NOT NULL,
		parent_rev INTEGER NOT NULL,
		restored_from_rev INTEGER NOT NULL DEFAULT 0,
		author_principal TEXT NOT NULL,
		summary TEXT NOT NULL,
		item_count INTEGER NOT NULL,
		created_at TEXT NOT NULL,
		PRIMARY KEY (overlay_id, rev)
	)`,
	`CREATE TABLE IF NOT EXISTS overlay_revision_items (
		overlay_id TEXT NOT NULL,
		rev INTEGER NOT NULL,
		item_key TEXT NOT NULL,
		op TEXT NOT NULL,
		item_json TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (overlay_id, rev, item_key)
	)`,
	`CREATE TABLE IF NOT EXISTS overlay_working_items (
		overlay_id TEXT NOT NULL,
		item_key TEXT NOT NULL,
		op TEXT NOT NULL,
		item_json TEXT NOT NULL DEFAULT '',
		editor TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL,
		PRIMARY KEY (overlay_id, item_key)
	)`,
	`CREATE TABLE IF NOT EXISTS overlay_apply_sagas (
		overlay_id TEXT PRIMARY KEY,
		operation_id TEXT NOT NULL,
		space_path TEXT NOT NULL,
		overlay_rev INTEGER NOT NULL,
		phase TEXT NOT NULL,
		applied_revision_id INTEGER NOT NULL DEFAULT 0,
		base_rev_before INTEGER NOT NULL DEFAULT 0,
		soft_drift INTEGER NOT NULL DEFAULT 0,
		registered_entity_ids_json TEXT NOT NULL DEFAULT '[]',
		applied_wiki_entities_json TEXT NOT NULL DEFAULT '[]',
		last_error TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
}

const proposalApprovalLeaseTTL = 30 * time.Second

const proposalSelectColumns = `SELECT proposal_id, entity_id, linked_pending_id, base_version,
	proposed_markdown, retract_links_json, pending_adds_json, summary, author_principal,
	status, review_comment, reviewed_by, created_at, lease_token FROM wiki_proposals`

// SQLiteStoreOptions configures optional retention bounds and schema
// auto-migration for the SQLite collab store.
type SQLiteStoreOptions struct {
	DeltaRingLimit     int
	ReceiptTTL         time.Duration
	ReceiptMaxPerDraft int
	AutoMigrate        *bool
}

// PostgresStoreOptions configures optional retention bounds and schema
// auto-migration for the PostgreSQL collab store.
type PostgresStoreOptions struct {
	DeltaRingLimit     int
	ReceiptTTL         time.Duration
	ReceiptMaxPerDraft int
	AutoMigrate        *bool
}

type sqliteStore struct {
	db                 *sql.DB
	dialect            pgutil.Dialect
	deltaRingLimit     int
	receiptTTL         time.Duration
	receiptMaxPerDraft int
}

type rowScanner interface {
	Scan(dest ...any) error
}

// OpenSQLiteStore opens the collaboration store at dbPath with default options.
func OpenSQLiteStore(ctx context.Context, dbPath string) (Store, error) {
	return OpenSQLiteStoreWithOptions(ctx, dbPath, SQLiteStoreOptions{})
}

// OpenSQLiteStoreWithOptions opens the collaboration store with custom retention limits.
func OpenSQLiteStoreWithOptions(ctx context.Context, dbPath string, opts SQLiteStoreOptions) (Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("collab: sqlite path must not be empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	autoMigrate := opts.AutoMigrate == nil || *opts.AutoMigrate
	if !autoMigrate && dbPath != ":memory:" {
		if _, err := os.Stat(dbPath); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, dbmigrate.ErrSchemaNotInitialized
			}
			return nil, fmt.Errorf("collab: stat sqlite store %q: %w", dbPath, err)
		}
	}
	db, err := sql.Open("sqlite", sqliteCollabDSN(dbPath))
	if err != nil {
		return nil, fmt.Errorf("collab: open sqlite store %q: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("collab: ping sqlite store %q: %w", dbPath, err)
	}
	if err := migrateCollabSchema(ctx, db, pgutil.DialectSQLite, autoMigrate); err != nil {
		_ = db.Close()
		return nil, err
	}
	return newCollabStore(db, pgutil.DialectSQLite, opts.DeltaRingLimit, opts.ReceiptTTL, opts.ReceiptMaxPerDraft), nil
}

// OpenPostgresStore opens the collaboration store on PostgreSQL with automatic
// schema migration enabled.
func OpenPostgresStore(ctx context.Context, dsn string) (Store, error) {
	return OpenPostgresStoreWithOptions(ctx, dsn, PostgresStoreOptions{})
}

// OpenPostgresStoreWithOptions opens the collaboration store on PostgreSQL with
// custom retention limits and schema migration behavior.
func OpenPostgresStoreWithOptions(ctx context.Context, dsn string, opts PostgresStoreOptions) (Store, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("collab: postgres DSN must not be empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := pgutil.OpenDB(ctx, dsn, pgutil.PoolOptions{})
	if err != nil {
		return nil, pgutil.SanitizeError(fmt.Errorf("collab: open postgres store: %w", err), dsn)
	}
	autoMigrate := opts.AutoMigrate == nil || *opts.AutoMigrate
	if err := migrateCollabSchema(ctx, db, pgutil.DialectPostgres, autoMigrate); err != nil {
		_ = db.Close()
		return nil, pgutil.SanitizeError(err, dsn)
	}
	return newCollabStore(db, pgutil.DialectPostgres, opts.DeltaRingLimit, opts.ReceiptTTL, opts.ReceiptMaxPerDraft), nil
}

func migrateCollabSchema(ctx context.Context, db *sql.DB, dialect pgutil.Dialect, autoMigrate bool) error {
	migrations := Migrations()
	if autoMigrate {
		if _, err := dbmigrate.Migrate(ctx, db, dialect, dbmigrate.ComponentCollab, migrations, dbmigrate.MigrateOptions{}); err != nil {
			return fmt.Errorf("collab: migrate %s schema: %w", dialect, err)
		}
		return nil
	}
	if err := dbmigrate.CheckReady(ctx, db, dialect, dbmigrate.ComponentCollab, migrations); err != nil {
		return fmt.Errorf("collab: check %s schema: %w", dialect, err)
	}
	return nil
}

func initCollabSchema(ctx context.Context, db *sql.DB) error {
	return migrateCollabSchema(ctx, db, pgutil.DialectSQLite, true)
}

func newCollabStore(
	db *sql.DB,
	dialect pgutil.Dialect,
	deltaRingLimit int,
	receiptTTL time.Duration,
	receiptMaxPerDraft int,
) *sqliteStore {
	if deltaRingLimit <= 0 {
		deltaRingLimit = DefaultDeltaRingLimit
	}
	if receiptTTL <= 0 {
		receiptTTL = DefaultReceiptTTL
	}
	if receiptMaxPerDraft <= 0 {
		receiptMaxPerDraft = DefaultReceiptMaxPerDraft
	}
	return &sqliteStore{
		db:                 db,
		dialect:            dialect,
		deltaRingLimit:     deltaRingLimit,
		receiptTTL:         receiptTTL,
		receiptMaxPerDraft: receiptMaxPerDraft,
	}
}

func (s *sqliteStore) rebind(query string) string {
	return pgutil.Rebind(s.dialect, query)
}

func (s *sqliteStore) beginWriteTx(ctx context.Context) (*sql.Tx, error) {
	if s.dialect == pgutil.DialectPostgres {
		return s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	}
	return s.db.BeginTx(ctx, nil)
}

func sqliteCollabDSN(dbPath string) string {
	const pragmas = "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_txlock=immediate"
	if dbPath == ":memory:" {
		return "file::memory:?" + pragmas
	}
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		abs = dbPath
	}
	return sqliteFileURI(abs) + "?" + pragmas
}

func sqliteFileURI(filePath string) string {
	normalized := filepath.ToSlash(filePath)
	if len(normalized) >= 2 && isASCIIAlpha(normalized[0]) && normalized[1] == ':' {
		normalized = "/" + normalized
	}
	u := &url.URL{Scheme: "file", Path: normalized}
	return u.String()
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func (s *sqliteStore) Close() error {
	return s.db.Close()
}

func normalizeTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now().UTC()
	}
	return t.UTC()
}

const storedTimeLayout = "2006-01-02T15:04:05.000000000Z"

func formatTime(t time.Time) string {
	return t.UTC().Format(storedTimeLayout)
}

func parseTime(raw string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("collab: parse stored time %q: %w", raw, err)
	}
	return t.UTC(), nil
}

func versionFromInt64(raw int64) (uint64, error) {
	if raw < 0 {
		return 0, errors.New("collab: negative version in store")
	}
	return uint64(raw), nil
}

func marshalPrincipal(p protocol.CallerPrincipal) (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("collab: marshal principal: %w", err)
	}
	return string(raw), nil
}

func unmarshalPrincipal(raw string) (protocol.CallerPrincipal, error) {
	var p protocol.CallerPrincipal
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return p, fmt.Errorf("collab: unmarshal principal: %w", err)
	}
	return p, nil
}

func principalArg(p *protocol.CallerPrincipal) (any, error) {
	if p == nil {
		return nil, nil
	}
	raw, err := marshalPrincipal(*p)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func unmarshalOptionalPrincipal(raw sql.NullString) (*protocol.CallerPrincipal, error) {
	if !raw.Valid || raw.String == "" {
		return nil, nil
	}
	p, err := unmarshalPrincipal(raw.String)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func randomToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("collab: generate approval token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func (s *sqliteStore) GetWikiDocument(ctx context.Context, entityID string, version uint64) (WikiDocument, error) {
	var row *sql.Row
	if version == 0 {
		row = s.db.QueryRowContext(ctx, s.rebind(`SELECT entity_id, version, content_markdown, author_principal, summary, created_at
			FROM wiki_documents WHERE entity_id = ? ORDER BY version DESC LIMIT 1`), entityID)
	} else {
		row = s.db.QueryRowContext(ctx, s.rebind(`SELECT entity_id, version, content_markdown, author_principal, summary, created_at
			FROM wiki_documents WHERE entity_id = ? AND version = ?`), entityID, version)
	}
	doc, err := scanWikiDocument(row)
	if errors.Is(err, sql.ErrNoRows) {
		return WikiDocument{}, ErrNotFound
	}
	if err != nil {
		return WikiDocument{}, err
	}
	return doc, nil
}

func scanWikiDocument(row rowScanner) (WikiDocument, error) {
	var doc WikiDocument
	var authorRaw, createdRaw string
	var versionRaw int64
	if err := row.Scan(&doc.EntityID, &versionRaw, &doc.ContentMarkdown, &authorRaw, &doc.Summary, &createdRaw); err != nil {
		return WikiDocument{}, err
	}
	version, err := versionFromInt64(versionRaw)
	if err != nil {
		return WikiDocument{}, err
	}
	author, err := unmarshalPrincipal(authorRaw)
	if err != nil {
		return WikiDocument{}, err
	}
	created, err := parseTime(createdRaw)
	if err != nil {
		return WikiDocument{}, err
	}
	doc.Version, doc.AuthorPrincipal, doc.CreatedAt = version, author, created
	return doc, nil
}

func (s *sqliteStore) PutWikiDocument(ctx context.Context, baseVersion uint64, document WikiDocument) (WikiDocument, error) {
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return WikiDocument{}, fmt.Errorf("collab: begin put document: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	doc, err := s.putDocumentTx(ctx, tx, baseVersion, document)
	if err != nil {
		return WikiDocument{}, err
	}
	if err := tx.Commit(); err != nil {
		return WikiDocument{}, fmt.Errorf("collab: commit put document: %w", err)
	}
	return doc, nil
}

func (s *sqliteStore) putDocumentTx(ctx context.Context, tx *sql.Tx, baseVersion uint64, document WikiDocument) (WikiDocument, error) {
	if strings.TrimSpace(document.EntityID) == "" {
		return WikiDocument{}, errors.New("collab: document entity_id is required")
	}
	current, err := s.currentDocumentVersion(ctx, tx, document.EntityID)
	if err != nil {
		return WikiDocument{}, err
	}
	if current != baseVersion {
		return WikiDocument{}, ErrStaleWikiVersion
	}
	nextVersion := baseVersion + 1
	created := normalizeTime(document.CreatedAt)
	authorRaw, err := marshalPrincipal(document.AuthorPrincipal)
	if err != nil {
		return WikiDocument{}, err
	}
	_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO wiki_documents(entity_id, version, content_markdown, author_principal, summary, created_at)
		VALUES(?, ?, ?, ?, ?, ?)`), document.EntityID, nextVersion, document.ContentMarkdown, authorRaw, document.Summary, formatTime(created))
	if err != nil {
		if pgutil.IsUniqueViolation(err) {
			return WikiDocument{}, ErrStaleWikiVersion
		}
		return WikiDocument{}, fmt.Errorf("collab: insert wiki document: %w", err)
	}
	document.Version, document.CreatedAt = nextVersion, created
	return document, nil
}

func (s *sqliteStore) currentDocumentVersion(ctx context.Context, tx *sql.Tx, entityID string) (uint64, error) {
	var raw int64
	if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COALESCE(MAX(version), 0) FROM wiki_documents WHERE entity_id = ?`), entityID).Scan(&raw); err != nil {
		return 0, fmt.Errorf("collab: read current document version: %w", err)
	}
	return versionFromInt64(raw)
}

func (s *sqliteStore) CreateWikiProposal(ctx context.Context, proposal WikiProposal) (WikiProposal, error) {
	if strings.TrimSpace(proposal.ProposalID) == "" {
		return WikiProposal{}, errors.New("collab: proposal_id is required")
	}
	if proposal.Status == "" {
		proposal.Status = ProposalPending
	}
	proposal.CreatedAt = normalizeTime(proposal.CreatedAt)
	retractJSON, err := json.Marshal(proposal.RetractLinks)
	if err != nil {
		return WikiProposal{}, fmt.Errorf("collab: marshal retract links: %w", err)
	}
	addsJSON, err := json.Marshal(proposal.PendingLedgerAdds)
	if err != nil {
		return WikiProposal{}, fmt.Errorf("collab: marshal pending ledger adds: %w", err)
	}
	authorRaw, err := marshalPrincipal(proposal.AuthorPrincipal)
	if err != nil {
		return WikiProposal{}, err
	}
	reviewedArg, err := principalArg(proposal.ReviewedBy)
	if err != nil {
		return WikiProposal{}, err
	}
	_, err = s.db.ExecContext(ctx, s.rebind(`INSERT INTO wiki_proposals(proposal_id, entity_id, linked_pending_id, base_version,
		proposed_markdown, retract_links_json, pending_adds_json, summary, author_principal, status,
		review_comment, reviewed_by, created_at, lease_token)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')`),
		proposal.ProposalID, proposal.EntityID, proposal.LinkedPendingID, proposal.BaseVersion,
		proposal.ProposedMarkdown, string(retractJSON), string(addsJSON), proposal.Summary,
		authorRaw, string(proposal.Status), proposal.ReviewComment, reviewedArg, formatTime(proposal.CreatedAt))
	if err != nil {
		return WikiProposal{}, fmt.Errorf("collab: insert wiki proposal: %w", err)
	}
	return proposal, nil
}

func (s *sqliteStore) GetWikiProposal(ctx context.Context, proposalID string) (WikiProposal, error) {
	row := s.db.QueryRowContext(ctx, s.rebind(proposalSelectColumns+` WHERE proposal_id = ?`), proposalID)
	proposal, _, err := scanProposal(row)
	if errors.Is(err, sql.ErrNoRows) {
		return WikiProposal{}, ErrNotFound
	}
	if err != nil {
		return WikiProposal{}, err
	}
	return proposal, nil
}

func (s *sqliteStore) getProposalTx(ctx context.Context, tx *sql.Tx, proposalID string) (WikiProposal, string, error) {
	query := proposalSelectColumns + ` WHERE proposal_id = ?`
	if s.dialect == pgutil.DialectPostgres {
		query += ` FOR UPDATE`
	}
	row := tx.QueryRowContext(ctx, s.rebind(query), proposalID)
	proposal, token, err := scanProposal(row)
	if errors.Is(err, sql.ErrNoRows) {
		return WikiProposal{}, "", ErrNotFound
	}
	if err != nil {
		return WikiProposal{}, "", err
	}
	return proposal, token, nil
}

func scanProposal(row rowScanner) (WikiProposal, string, error) {
	var p WikiProposal
	var baseRaw int64
	var retractJSON, addsJSON, authorRaw, statusRaw, createdRaw, leaseToken string
	var reviewedRaw sql.NullString
	if err := row.Scan(&p.ProposalID, &p.EntityID, &p.LinkedPendingID, &baseRaw, &p.ProposedMarkdown,
		&retractJSON, &addsJSON, &p.Summary, &authorRaw, &statusRaw, &p.ReviewComment, &reviewedRaw,
		&createdRaw, &leaseToken); err != nil {
		return WikiProposal{}, "", err
	}
	base, err := versionFromInt64(baseRaw)
	if err != nil {
		return WikiProposal{}, "", err
	}
	if err := json.Unmarshal([]byte(retractJSON), &p.RetractLinks); err != nil {
		return WikiProposal{}, "", fmt.Errorf("collab: unmarshal retract links: %w", err)
	}
	if err := json.Unmarshal([]byte(addsJSON), &p.PendingLedgerAdds); err != nil {
		return WikiProposal{}, "", fmt.Errorf("collab: unmarshal pending ledger adds: %w", err)
	}
	author, err := unmarshalPrincipal(authorRaw)
	if err != nil {
		return WikiProposal{}, "", err
	}
	reviewed, err := unmarshalOptionalPrincipal(reviewedRaw)
	if err != nil {
		return WikiProposal{}, "", err
	}
	created, err := parseTime(createdRaw)
	if err != nil {
		return WikiProposal{}, "", err
	}
	p.BaseVersion, p.AuthorPrincipal, p.Status = base, author, ProposalStatus(statusRaw)
	p.ReviewedBy, p.CreatedAt = reviewed, created
	return p, leaseToken, nil
}

func (s *sqliteStore) ListWikiProposals(ctx context.Context, filter WikiProposalFilter) ([]WikiProposal, error) {
	if filter.EntityIDs != nil && len(filter.EntityIDs) == 0 {
		return []WikiProposal{}, nil
	}
	idsJSON := "[]"
	entityFlag := 0
	if filter.EntityIDs != nil {
		raw, err := json.Marshal(filter.EntityIDs)
		if err != nil {
			return nil, fmt.Errorf("collab: marshal entity filter: %w", err)
		}
		idsJSON, entityFlag = string(raw), 1
	}
	status := string(filter.Status)
	query := proposalSelectColumns + `
		WHERE (? = 0 OR entity_id IN (SELECT value FROM json_each(?)))
		  AND (? = '' OR status = ?)
		ORDER BY created_at ASC, proposal_id ASC
		LIMIT CASE WHEN ? > 0 THEN ? ELSE -1 END`
	if s.dialect == pgutil.DialectPostgres {
		query = proposalSelectColumns + `
		WHERE (? = 0 OR entity_id IN (SELECT jsonb_array_elements_text(?::jsonb)))
		  AND (? = '' OR status = ?)
		ORDER BY created_at ASC, proposal_id ASC
		LIMIT CASE WHEN ? > 0 THEN ? ELSE NULL END`
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(query),
		entityFlag, idsJSON, status, status, filter.Limit, filter.Limit)
	if err != nil {
		return nil, fmt.Errorf("collab: list wiki proposals: %w", err)
	}
	defer func() { _ = rows.Close() }()
	proposals := make([]WikiProposal, 0)
	for rows.Next() {
		p, _, scanErr := scanProposal(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		proposals = append(proposals, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collab: iterate wiki proposals: %w", err)
	}
	return proposals, nil
}

// wikiProposalCandidatesQuery builds the candidate SELECT. A scoped query
// always carries an unconditional indexed entity_id predicate so SQLite seeks
// idx_wiki_proposals_entity_status instead of scanning the full backlog.
// Candidates are ordered by proposal_id, matching the inbox presentation order
// within a single owner space.
func wikiProposalCandidatesQuery(entityScoped bool) string {
	query := `
		SELECT proposal_id, entity_id, status, created_at
		FROM wiki_proposals
		WHERE (
			status = ?
			OR (status = ? AND lease_token != '' AND lease_expires_at != '' AND lease_expires_at <= ?)
		)`
	if entityScoped {
		query += `
		  AND entity_id IN (SELECT value FROM json_each(?))`
	}
	return query + `
		ORDER BY proposal_id ASC
		LIMIT CASE WHEN ? > 0 THEN ? ELSE -1 END`
}

func wikiProposalCandidatesQueryPostgres(entityScoped bool) string {
	query := `
		SELECT proposal_id, entity_id, status, created_at
		FROM wiki_proposals
		WHERE (
			status = ?
			OR (status = ? AND lease_token != '' AND lease_expires_at != '' AND lease_expires_at <= ?)
		)`
	if entityScoped {
		query += `
		  AND entity_id IN (SELECT jsonb_array_elements_text(?::jsonb))`
	}
	return query + `
		ORDER BY proposal_id ASC
		LIMIT CASE WHEN ? > 0 THEN ? ELSE NULL END`
}

func (s *sqliteStore) ListWikiProposalCandidates(ctx context.Context, entityIDs []string, limit int) ([]WikiProposalCandidate, error) {
	if entityIDs != nil && len(entityIDs) == 0 {
		return []WikiProposalCandidate{}, nil
	}
	now := formatTime(time.Now().UTC())
	buildQuery := wikiProposalCandidatesQuery
	if s.dialect == pgutil.DialectPostgres {
		buildQuery = wikiProposalCandidatesQueryPostgres
	}
	var rows *sql.Rows
	var err error
	if entityIDs == nil {
		rows, err = s.db.QueryContext(ctx, s.rebind(buildQuery(false)),
			string(ProposalPending), string(ProposalApproving), now, limit, limit)
	} else {
		raw, marshalErr := json.Marshal(entityIDs)
		if marshalErr != nil {
			return nil, fmt.Errorf("collab: marshal candidate entity filter: %w", marshalErr)
		}
		rows, err = s.db.QueryContext(ctx, s.rebind(buildQuery(true)),
			string(ProposalPending), string(ProposalApproving), now, string(raw), limit, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("collab: list wiki proposal candidates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	candidates := make([]WikiProposalCandidate, 0)
	for rows.Next() {
		var c WikiProposalCandidate
		var statusRaw, createdRaw string
		if err := rows.Scan(&c.ProposalID, &c.EntityID, &statusRaw, &createdRaw); err != nil {
			return nil, fmt.Errorf("collab: scan wiki proposal candidate: %w", err)
		}
		created, err := parseTime(createdRaw)
		if err != nil {
			return nil, err
		}
		c.Status, c.CreatedAt = ProposalStatus(statusRaw), created
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collab: iterate wiki proposal candidates: %w", err)
	}
	return candidates, nil
}

func (s *sqliteStore) AcquireProposalApproval(ctx context.Context, proposalID string) (WikiProposal, ProposalApprovalLease, error) {
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return WikiProposal{}, ProposalApprovalLease{}, fmt.Errorf("collab: begin acquire approval: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	proposal, _, err := s.getProposalTx(ctx, tx, proposalID)
	if err != nil {
		return WikiProposal{}, ProposalApprovalLease{}, err
	}
	if proposal.Status != ProposalPending {
		return WikiProposal{}, ProposalApprovalLease{}, ErrProposalNotPending
	}
	token, err := randomToken()
	if err != nil {
		return WikiProposal{}, ProposalApprovalLease{}, err
	}
	expiresAt := formatTime(time.Now().UTC().Add(proposalApprovalLeaseTTL))
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE wiki_proposals SET status = ?, lease_token = ?, lease_expires_at = ?
		WHERE proposal_id = ? AND status = ?`),
		string(ProposalApproving), token, expiresAt, proposalID, string(ProposalPending))
	if err != nil {
		return WikiProposal{}, ProposalApprovalLease{}, fmt.Errorf("collab: acquire proposal approval: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return WikiProposal{}, ProposalApprovalLease{}, fmt.Errorf("collab: check acquire rows: %w", err)
	}
	if affected != 1 {
		return WikiProposal{}, ProposalApprovalLease{}, ErrProposalNotPending
	}
	if err := tx.Commit(); err != nil {
		return WikiProposal{}, ProposalApprovalLease{}, fmt.Errorf("collab: commit acquire approval: %w", err)
	}
	proposal.Status = ProposalApproving
	return proposal, ProposalApprovalLease{ProposalID: proposalID, Token: token}, nil
}

func (s *sqliteStore) ReleaseProposalApproval(ctx context.Context, lease ProposalApprovalLease) error {
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return fmt.Errorf("collab: begin release approval: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE wiki_proposals SET status = ?, lease_token = '', lease_expires_at = ''
		WHERE proposal_id = ? AND status = ? AND lease_token = ?`),
		string(ProposalPending), lease.ProposalID, string(ProposalApproving), lease.Token)
	if err != nil {
		return fmt.Errorf("collab: release proposal approval: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("collab: check release rows: %w", err)
	}
	if affected != 1 {
		return ErrProposalNotPending
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("collab: commit release approval: %w", err)
	}
	return nil
}

func (s *sqliteStore) ReclaimStaleProposalApproval(ctx context.Context, proposalID string) (bool, error) {
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return false, fmt.Errorf("collab: begin reclaim approval lease: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var token, expiresRaw string
	err = tx.QueryRowContext(ctx, s.rebind(`SELECT lease_token, lease_expires_at FROM wiki_proposals
		WHERE proposal_id = ? AND status = ?`), proposalID, string(ProposalApproving)).Scan(&token, &expiresRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("collab: read stale approval lease: %w", err)
	}
	if token == "" || expiresRaw == "" {
		return false, nil
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, expiresRaw)
	if err != nil {
		return false, fmt.Errorf("collab: parse approval lease expiry: %w", err)
	}
	if expiresAt.After(time.Now().UTC()) {
		return false, nil
	}
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE wiki_proposals
		SET status = ?, lease_token = '', lease_expires_at = ''
		WHERE proposal_id = ? AND status = ? AND lease_token = ? AND lease_expires_at = ?`),
		string(ProposalPending), proposalID, string(ProposalApproving), token, expiresRaw)
	if err != nil {
		return false, fmt.Errorf("collab: reclaim stale proposal approval: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("collab: check reclaim rows: %w", err)
	}
	if affected != 1 {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("collab: commit reclaim approval: %w", err)
	}
	return true, nil
}

func (s *sqliteStore) PutWikiSagaOperation(ctx context.Context, operation WikiSagaOperation) error {
	if strings.TrimSpace(operation.OperationID) == "" {
		return errors.New("collab: saga operation id must not be empty")
	}
	obsJSON, err := json.Marshal(append([]string(nil), operation.ObservationIDs...))
	if err != nil {
		return fmt.Errorf("collab: marshal saga observations: %w", err)
	}
	claimJSON, err := json.Marshal(append([]string(nil), operation.ClaimIDs...))
	if err != nil {
		return fmt.Errorf("collab: marshal saga claims: %w", err)
	}
	tombJSON, err := json.Marshal(append([]string(nil), operation.TombstoneIDs...))
	if err != nil {
		return fmt.Errorf("collab: marshal saga tombstones: %w", err)
	}
	linkJSON, err := json.Marshal(append([]string(nil), operation.LinkIDs...))
	if err != nil {
		return fmt.Errorf("collab: marshal saga links: %w", err)
	}
	_, err = s.db.ExecContext(ctx, s.rebind(`INSERT INTO wiki_saga_operations(
		operation_id, proposal_id, entity_id, base_version, target_version, owner_space_path,
		revision_id, observation_ids_json, claim_ids_json, tombstone_ids_json, link_ids_json, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(operation_id) DO UPDATE SET
			proposal_id = excluded.proposal_id,
			entity_id = excluded.entity_id,
			base_version = excluded.base_version,
			target_version = excluded.target_version,
			owner_space_path = excluded.owner_space_path,
			revision_id = excluded.revision_id,
			observation_ids_json = excluded.observation_ids_json,
			claim_ids_json = excluded.claim_ids_json,
			tombstone_ids_json = excluded.tombstone_ids_json,
			link_ids_json = excluded.link_ids_json,
			updated_at = excluded.updated_at`),
		operation.OperationID, operation.ProposalID, operation.EntityID, operation.BaseVersion,
		operation.TargetVersion, operation.OwnerSpacePath, operation.RevisionID,
		string(obsJSON), string(claimJSON), string(tombJSON), string(linkJSON), formatTime(time.Now()))
	if err != nil {
		return fmt.Errorf("collab: put wiki saga operation: %w", err)
	}
	return nil
}

func (s *sqliteStore) GetWikiSagaOperation(ctx context.Context, operationID string) (WikiSagaOperation, error) {
	var operation WikiSagaOperation
	var baseRaw, targetRaw, revisionRaw int64
	var obsJSON, claimJSON, tombJSON, linkJSON string
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT operation_id, proposal_id, entity_id, base_version,
		target_version, owner_space_path, revision_id, observation_ids_json, claim_ids_json,
		tombstone_ids_json, link_ids_json FROM wiki_saga_operations WHERE operation_id = ?`),
		operationID).Scan(&operation.OperationID, &operation.ProposalID, &operation.EntityID,
		&baseRaw, &targetRaw, &operation.OwnerSpacePath, &revisionRaw,
		&obsJSON, &claimJSON, &tombJSON, &linkJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return WikiSagaOperation{}, ErrNotFound
	}
	if err != nil {
		return WikiSagaOperation{}, fmt.Errorf("collab: get wiki saga operation: %w", err)
	}
	base, err := versionFromInt64(baseRaw)
	if err != nil {
		return WikiSagaOperation{}, err
	}
	target, err := versionFromInt64(targetRaw)
	if err != nil {
		return WikiSagaOperation{}, err
	}
	revision, err := versionFromInt64(revisionRaw)
	if err != nil {
		return WikiSagaOperation{}, err
	}
	operation.BaseVersion, operation.TargetVersion, operation.RevisionID = base, target, revision
	if err := json.Unmarshal([]byte(obsJSON), &operation.ObservationIDs); err != nil {
		return WikiSagaOperation{}, fmt.Errorf("collab: unmarshal saga observations: %w", err)
	}
	if err := json.Unmarshal([]byte(claimJSON), &operation.ClaimIDs); err != nil {
		return WikiSagaOperation{}, fmt.Errorf("collab: unmarshal saga claims: %w", err)
	}
	if err := json.Unmarshal([]byte(tombJSON), &operation.TombstoneIDs); err != nil {
		return WikiSagaOperation{}, fmt.Errorf("collab: unmarshal saga tombstones: %w", err)
	}
	if err := json.Unmarshal([]byte(linkJSON), &operation.LinkIDs); err != nil {
		return WikiSagaOperation{}, fmt.Errorf("collab: unmarshal saga links: %w", err)
	}
	return operation, nil
}

func (s *sqliteStore) CommitProposalApproval(
	ctx context.Context,
	lease ProposalApprovalLease,
	document WikiDocument,
	reviewer protocol.CallerPrincipal,
	comment string,
) (WikiDocument, WikiProposal, error) {
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return WikiDocument{}, WikiProposal{}, fmt.Errorf("collab: begin commit approval: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	proposal, token, err := s.getProposalTx(ctx, tx, lease.ProposalID)
	if err != nil {
		return WikiDocument{}, WikiProposal{}, err
	}
	if lease.Token == "" || proposal.Status != ProposalApproving || token != lease.Token {
		return WikiDocument{}, WikiProposal{}, ErrProposalNotPending
	}
	if document.EntityID == "" {
		document.EntityID = proposal.EntityID
	}
	if document.EntityID != proposal.EntityID {
		return WikiDocument{}, WikiProposal{}, errors.New("collab: document entity does not match proposal")
	}
	committed, err := s.putDocumentTx(ctx, tx, proposal.BaseVersion, document)
	if err != nil {
		return WikiDocument{}, WikiProposal{}, err
	}
	reviewedArg, err := principalArg(&reviewer)
	if err != nil {
		return WikiDocument{}, WikiProposal{}, err
	}
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE wiki_proposals SET status = ?, review_comment = ?, reviewed_by = ?,
		lease_token = '', lease_expires_at = ''
		WHERE proposal_id = ? AND status = ? AND lease_token = ?`),
		string(ProposalApproved), comment, reviewedArg, lease.ProposalID, string(ProposalApproving), lease.Token)
	if err != nil {
		return WikiDocument{}, WikiProposal{}, fmt.Errorf("collab: commit proposal approval: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return WikiDocument{}, WikiProposal{}, fmt.Errorf("collab: check commit rows: %w", err)
	}
	if affected != 1 {
		return WikiDocument{}, WikiProposal{}, ErrProposalNotPending
	}
	if err := tx.Commit(); err != nil {
		return WikiDocument{}, WikiProposal{}, fmt.Errorf("collab: commit approval transaction: %w", err)
	}
	reviewerCopy := reviewer
	proposal.Status, proposal.ReviewComment, proposal.ReviewedBy = ProposalApproved, comment, &reviewerCopy
	return committed, proposal, nil
}

func (s *sqliteStore) RejectWikiProposal(
	ctx context.Context,
	proposalID string,
	reviewer protocol.CallerPrincipal,
	comment string,
) (WikiProposal, error) {
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return WikiProposal{}, fmt.Errorf("collab: begin reject proposal: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	proposal, _, err := s.getProposalTx(ctx, tx, proposalID)
	if err != nil {
		return WikiProposal{}, err
	}
	if proposal.Status != ProposalPending {
		return WikiProposal{}, ErrProposalNotPending
	}
	reviewedArg, err := principalArg(&reviewer)
	if err != nil {
		return WikiProposal{}, err
	}
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE wiki_proposals SET status = ?, review_comment = ?, reviewed_by = ?,
		lease_token = '', lease_expires_at = ''
		WHERE proposal_id = ? AND status = ?`),
		string(ProposalRejected), comment, reviewedArg, proposalID, string(ProposalPending))
	if err != nil {
		return WikiProposal{}, fmt.Errorf("collab: reject proposal: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return WikiProposal{}, fmt.Errorf("collab: check reject rows: %w", err)
	}
	if affected != 1 {
		return WikiProposal{}, ErrProposalNotPending
	}
	if err := tx.Commit(); err != nil {
		return WikiProposal{}, fmt.Errorf("collab: commit reject proposal: %w", err)
	}
	reviewerCopy := reviewer
	proposal.Status, proposal.ReviewComment, proposal.ReviewedBy = ProposalRejected, comment, &reviewerCopy
	return proposal, nil
}

const userDraftSelectColumns = `SELECT owner_user_id, entity_id, draft_id, draft_rev, content_markdown, summary,
	last_editor_principal, delegation_id, updated_at FROM user_drafts`

func (s *sqliteStore) GetUserDraft(ctx context.Context, ownerUserID, entityID string) (UserDraft, error) {
	row := s.db.QueryRowContext(ctx, s.rebind(userDraftSelectColumns+` WHERE owner_user_id = ? AND entity_id = ?`), ownerUserID, entityID)
	draft, err := scanUserDraft(row)
	if errors.Is(err, sql.ErrNoRows) {
		return UserDraft{}, ErrNotFound
	}
	if err != nil {
		return UserDraft{}, err
	}
	return draft, nil
}

func (s *sqliteStore) GetUserDraftByID(ctx context.Context, draftID string) (UserDraft, error) {
	if strings.TrimSpace(draftID) == "" {
		return UserDraft{}, ErrNotFound
	}
	row := s.db.QueryRowContext(ctx, s.rebind(userDraftSelectColumns+` WHERE draft_id = ?`), draftID)
	draft, err := scanUserDraft(row)
	if errors.Is(err, sql.ErrNoRows) {
		return UserDraft{}, ErrNotFound
	}
	if err != nil {
		return UserDraft{}, err
	}
	return draft, nil
}

func scanUserDraft(row rowScanner) (UserDraft, error) {
	var draft UserDraft
	var revRaw int64
	var updatedRaw string
	if err := row.Scan(
		&draft.OwnerUserID,
		&draft.EntityID,
		&draft.DraftID,
		&revRaw,
		&draft.ContentMarkdown,
		&draft.Summary,
		&draft.LastEditorPrincipal,
		&draft.DelegationID,
		&updatedRaw,
	); err != nil {
		return UserDraft{}, err
	}
	rev, err := versionFromInt64(revRaw)
	if err != nil {
		return UserDraft{}, err
	}
	updated, err := parseTime(updatedRaw)
	if err != nil {
		return UserDraft{}, err
	}
	draft.DraftRev = rev
	draft.UpdatedAt = updated
	return draft, nil
}

func (s *sqliteStore) ListUserDrafts(ctx context.Context, ownerUserID string) ([]UserDraft, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(userDraftSelectColumns+` WHERE owner_user_id = ? ORDER BY entity_id ASC`), ownerUserID)
	if err != nil {
		return nil, fmt.Errorf("collab: list user drafts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	drafts := make([]UserDraft, 0)
	for rows.Next() {
		draft, scanErr := scanUserDraft(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		drafts = append(drafts, draft)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collab: iterate user drafts: %w", err)
	}
	return drafts, nil
}

func (s *sqliteStore) PutUserDraft(ctx context.Context, draft UserDraft) (UserDraft, error) {
	if strings.TrimSpace(draft.OwnerUserID) == "" || strings.TrimSpace(draft.EntityID) == "" {
		return UserDraft{}, errors.New("collab: draft owner_user_id and entity_id are required")
	}
	draft.UpdatedAt = normalizeTime(draft.UpdatedAt)
	draft.ContentMarkdown = NormalizeNewlines(draft.ContentMarkdown)
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return UserDraft{}, fmt.Errorf("collab: begin put user draft: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	stored, err := s.upsertUserDraftTx(ctx, tx, draft)
	if err != nil {
		return UserDraft{}, err
	}
	if err := tx.Commit(); err != nil {
		return UserDraft{}, fmt.Errorf("collab: commit put user draft: %w", err)
	}
	return stored, nil
}

func (s *sqliteStore) upsertUserDraftTx(ctx context.Context, tx *sql.Tx, draft UserDraft) (UserDraft, error) {
	query := userDraftSelectColumns + ` WHERE owner_user_id = ? AND entity_id = ?`
	if s.dialect == pgutil.DialectPostgres {
		query += ` FOR UPDATE`
	}
	existing, err := scanUserDraft(tx.QueryRowContext(
		ctx,
		s.rebind(query),
		draft.OwnerUserID,
		draft.EntityID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		if draft.DraftRev > 0 {
			return UserDraft{}, ErrStaleDraftRevision
		}
		return s.insertNewUserDraftTx(ctx, tx, draft)
	}
	if err != nil {
		return UserDraft{}, fmt.Errorf("collab: load existing user draft: %w", err)
	}
	return s.updateExistingDraftWithDeltaTx(ctx, tx, existing, draft, "")
}

func (s *sqliteStore) insertNewUserDraftTx(ctx context.Context, tx *sql.Tx, draft UserDraft) (UserDraft, error) {
	newDraftID, err := generateDraftID()
	if err != nil {
		return UserDraft{}, err
	}
	_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO user_drafts(
			owner_user_id, entity_id, draft_id, draft_rev, content_markdown, summary, last_editor_principal, delegation_id, updated_at
		) VALUES(?, ?, ?, 1, ?, ?, ?, ?, ?)`),
		draft.OwnerUserID,
		draft.EntityID,
		newDraftID,
		draft.ContentMarkdown,
		draft.Summary,
		draft.LastEditorPrincipal,
		draft.DelegationID,
		formatTime(draft.UpdatedAt),
	)
	if err != nil {
		if pgutil.IsUniqueViolation(err) {
			return UserDraft{}, ErrStaleDraftRevision
		}
		return UserDraft{}, fmt.Errorf("collab: insert user draft: %w", err)
	}
	draft.DraftID = newDraftID
	draft.DraftRev = 1
	return draft, nil
}

func (s *sqliteStore) updateExistingDraftWithDeltaTx(
	ctx context.Context,
	tx *sql.Tx,
	existing UserDraft,
	next UserDraft,
	operationID string,
) (UserDraft, error) {
	if next.DraftRev > 0 && next.DraftRev != existing.DraftRev {
		return UserDraft{}, ErrStaleDraftRevision
	}
	oldDoc := NormalizeNewlines(existing.ContentMarkdown)
	newDoc := NormalizeNewlines(next.ContentMarkdown)
	changes := ComputeMinimalDelta(oldDoc, newDoc)
	_, inverseChanges, err := applyUTF16ChangesWithInverse(oldDoc, changes)
	if err != nil {
		return UserDraft{}, err
	}
	nextRev := existing.DraftRev + 1
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE user_drafts
		SET content_markdown = ?, summary = ?, draft_rev = ?, last_editor_principal = ?, delegation_id = ?, updated_at = ?
		WHERE owner_user_id = ? AND entity_id = ? AND draft_id = ? AND draft_rev = ?`),
		newDoc,
		next.Summary,
		nextRev,
		next.LastEditorPrincipal,
		next.DelegationID,
		formatTime(next.UpdatedAt),
		existing.OwnerUserID,
		existing.EntityID,
		existing.DraftID,
		existing.DraftRev,
	)
	if err != nil {
		return UserDraft{}, fmt.Errorf("collab: update user draft: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return UserDraft{}, fmt.Errorf("collab: check update draft rows: %w", err)
	}
	if affected != 1 {
		return UserDraft{}, ErrStaleDraftRevision
	}
	delta := DraftDelta{
		DraftID:         existing.DraftID,
		Rev:             nextRev,
		BaseRev:         existing.DraftRev,
		Changes:         changes,
		EditorPrincipal: next.LastEditorPrincipal,
		DelegationID:    next.DelegationID,
		OperationID:     operationID,
		CreatedAt:       next.UpdatedAt,
	}
	if err := s.insertDraftDeltaTx(ctx, tx, delta, inverseChanges); err != nil {
		return UserDraft{}, err
	}
	existing.DraftRev = nextRev
	existing.ContentMarkdown = newDoc
	existing.Summary = next.Summary
	existing.LastEditorPrincipal = next.LastEditorPrincipal
	existing.DelegationID = next.DelegationID
	existing.UpdatedAt = next.UpdatedAt
	return existing, nil
}

func (s *sqliteStore) UpdateUserDraftByID(ctx context.Context, expectedDraftID string, draft UserDraft) (UserDraft, error) {
	if strings.TrimSpace(expectedDraftID) == "" || strings.TrimSpace(draft.OwnerUserID) == "" || strings.TrimSpace(draft.EntityID) == "" {
		return UserDraft{}, ErrNotFound
	}
	draft.UpdatedAt = normalizeTime(draft.UpdatedAt)
	draft.ContentMarkdown = NormalizeNewlines(draft.ContentMarkdown)
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return UserDraft{}, fmt.Errorf("collab: begin update user draft by id: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	query := userDraftSelectColumns + ` WHERE owner_user_id = ? AND entity_id = ? AND draft_id = ?`
	if s.dialect == pgutil.DialectPostgres {
		query += ` FOR UPDATE`
	}
	existing, err := scanUserDraft(tx.QueryRowContext(
		ctx,
		s.rebind(query),
		draft.OwnerUserID,
		draft.EntityID,
		expectedDraftID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return UserDraft{}, ErrNotFound
	}
	if err != nil {
		return UserDraft{}, fmt.Errorf("collab: load user draft by id: %w", err)
	}
	stored, err := s.updateExistingDraftWithDeltaTx(ctx, tx, existing, draft, "")
	if err != nil {
		return UserDraft{}, err
	}
	if err := tx.Commit(); err != nil {
		return UserDraft{}, fmt.Errorf("collab: commit update user draft by id: %w", err)
	}
	return stored, nil
}

func (s *sqliteStore) DeleteUserDraft(ctx context.Context, ownerUserID, entityID string) error {
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return fmt.Errorf("collab: begin delete user draft: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var draftID string
	err = tx.QueryRowContext(ctx, s.rebind(`SELECT draft_id FROM user_drafts WHERE owner_user_id = ? AND entity_id = ?`), ownerUserID, entityID).Scan(&draftID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("collab: lookup draft for delete: %w", err)
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM user_drafts WHERE owner_user_id = ? AND entity_id = ?`), ownerUserID, entityID); err != nil {
		return fmt.Errorf("collab: delete user draft: %w", err)
	}
	if draftID != "" {
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM draft_deltas WHERE draft_id = ?`), draftID); err != nil {
			return fmt.Errorf("collab: delete draft deltas: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("collab: commit delete user draft: %w", err)
	}
	return nil
}

func (s *sqliteStore) DeleteUserDraftByID(ctx context.Context, ownerUserID, draftID string) error {
	if strings.TrimSpace(draftID) == "" {
		return ErrNotFound
	}
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return fmt.Errorf("collab: begin delete user draft by id: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM user_drafts WHERE owner_user_id = ? AND draft_id = ?`), ownerUserID, draftID)
	if err != nil {
		return fmt.Errorf("collab: delete user draft by id: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("collab: check delete draft rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM draft_deltas WHERE draft_id = ?`), draftID); err != nil {
		return fmt.Errorf("collab: delete draft deltas by id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("collab: commit delete user draft by id: %w", err)
	}
	return nil
}
