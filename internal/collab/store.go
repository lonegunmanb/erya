package collab

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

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
		content_markdown TEXT NOT NULL,
		summary TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		PRIMARY KEY (owner_user_id, entity_id)
	)`,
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
}

const proposalApprovalLeaseTTL = 30 * time.Second

const proposalSelectColumns = `SELECT proposal_id, entity_id, linked_pending_id, base_version,
	proposed_markdown, retract_links_json, pending_adds_json, summary, author_principal,
	status, review_comment, reviewed_by, created_at, lease_token FROM wiki_proposals`

const reviewCommentSelectColumns = `SELECT comment_id, space_path, target_kind, target_id,
	parent_comment_id, anchor_ref, body, author_principal, resolved, resolved_by, created_at
	FROM review_comments`

type sqliteStore struct {
	db *sql.DB
}

type rowScanner interface {
	Scan(dest ...any) error
}

// OpenSQLiteStore opens the collaboration store at dbPath.
func OpenSQLiteStore(ctx context.Context, dbPath string) (Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("collab: sqlite path must not be empty")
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
	if err := initCollabSchema(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &sqliteStore{db: db}, nil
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

func initCollabSchema(ctx context.Context, db *sql.DB) error {
	for _, stmt := range collabSchema {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("collab: init sqlite schema: %w", err)
		}
	}
	if err := ensureProposalLeaseExpiryColumn(ctx, db); err != nil {
		return err
	}
	return nil
}

func ensureProposalLeaseExpiryColumn(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(wiki_proposals)`)
	if err != nil {
		return fmt.Errorf("collab: inspect wiki_proposals columns: %w", err)
	}
	defer func() { _ = rows.Close() }()
	hasLeaseExpiry := false
	for rows.Next() {
		var cid, notNull, pk int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &pk); err != nil {
			return fmt.Errorf("collab: scan wiki_proposals columns: %w", err)
		}
		if name == "lease_expires_at" {
			hasLeaseExpiry = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("collab: iterate wiki_proposals columns: %w", err)
	}
	if hasLeaseExpiry {
		return nil
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE wiki_proposals ADD COLUMN lease_expires_at TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("collab: add wiki_proposals lease expiry column: %w", err)
	}
	return nil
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
		row = s.db.QueryRowContext(ctx, `SELECT entity_id, version, content_markdown, author_principal, summary, created_at
			FROM wiki_documents WHERE entity_id = ? ORDER BY version DESC LIMIT 1`, entityID)
	} else {
		row = s.db.QueryRowContext(ctx, `SELECT entity_id, version, content_markdown, author_principal, summary, created_at
			FROM wiki_documents WHERE entity_id = ? AND version = ?`, entityID, version)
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WikiDocument{}, fmt.Errorf("collab: begin put document: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	doc, err := putDocumentTx(ctx, tx, baseVersion, document)
	if err != nil {
		return WikiDocument{}, err
	}
	if err := tx.Commit(); err != nil {
		return WikiDocument{}, fmt.Errorf("collab: commit put document: %w", err)
	}
	return doc, nil
}

func putDocumentTx(ctx context.Context, tx *sql.Tx, baseVersion uint64, document WikiDocument) (WikiDocument, error) {
	if strings.TrimSpace(document.EntityID) == "" {
		return WikiDocument{}, errors.New("collab: document entity_id is required")
	}
	current, err := currentDocumentVersion(ctx, tx, document.EntityID)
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
	_, err = tx.ExecContext(ctx, `INSERT INTO wiki_documents(entity_id, version, content_markdown, author_principal, summary, created_at)
		VALUES(?, ?, ?, ?, ?, ?)`, document.EntityID, nextVersion, document.ContentMarkdown, authorRaw, document.Summary, formatTime(created))
	if err != nil {
		return WikiDocument{}, fmt.Errorf("collab: insert wiki document: %w", err)
	}
	document.Version, document.CreatedAt = nextVersion, created
	return document, nil
}

func currentDocumentVersion(ctx context.Context, tx *sql.Tx, entityID string) (uint64, error) {
	var raw int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM wiki_documents WHERE entity_id = ?`, entityID).Scan(&raw); err != nil {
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
	_, err = s.db.ExecContext(ctx, `INSERT INTO wiki_proposals(proposal_id, entity_id, linked_pending_id, base_version,
		proposed_markdown, retract_links_json, pending_adds_json, summary, author_principal, status,
		review_comment, reviewed_by, created_at, lease_token)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')`,
		proposal.ProposalID, proposal.EntityID, proposal.LinkedPendingID, proposal.BaseVersion,
		proposal.ProposedMarkdown, string(retractJSON), string(addsJSON), proposal.Summary,
		authorRaw, string(proposal.Status), proposal.ReviewComment, reviewedArg, formatTime(proposal.CreatedAt))
	if err != nil {
		return WikiProposal{}, fmt.Errorf("collab: insert wiki proposal: %w", err)
	}
	return proposal, nil
}

func (s *sqliteStore) GetWikiProposal(ctx context.Context, proposalID string) (WikiProposal, error) {
	row := s.db.QueryRowContext(ctx, proposalSelectColumns+` WHERE proposal_id = ?`, proposalID)
	proposal, _, err := scanProposal(row)
	if errors.Is(err, sql.ErrNoRows) {
		return WikiProposal{}, ErrNotFound
	}
	if err != nil {
		return WikiProposal{}, err
	}
	return proposal, nil
}

func getProposalTx(ctx context.Context, tx *sql.Tx, proposalID string) (WikiProposal, string, error) {
	row := tx.QueryRowContext(ctx, proposalSelectColumns+` WHERE proposal_id = ?`, proposalID)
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
	rows, err := s.db.QueryContext(ctx, proposalSelectColumns+`
		WHERE (? = 0 OR entity_id IN (SELECT value FROM json_each(?)))
		  AND (? = '' OR status = ?)
		ORDER BY created_at ASC, proposal_id ASC
		LIMIT CASE WHEN ? > 0 THEN ? ELSE -1 END`,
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

func (s *sqliteStore) AcquireProposalApproval(ctx context.Context, proposalID string) (WikiProposal, ProposalApprovalLease, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WikiProposal{}, ProposalApprovalLease{}, fmt.Errorf("collab: begin acquire approval: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	proposal, _, err := getProposalTx(ctx, tx, proposalID)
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
	res, err := tx.ExecContext(ctx, `UPDATE wiki_proposals SET status = ?, lease_token = ?, lease_expires_at = ?
		WHERE proposal_id = ? AND status = ?`,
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("collab: begin release approval: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE wiki_proposals SET status = ?, lease_token = '', lease_expires_at = ''
		WHERE proposal_id = ? AND status = ? AND lease_token = ?`,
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("collab: begin reclaim approval lease: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var token, expiresRaw string
	err = tx.QueryRowContext(ctx, `SELECT lease_token, lease_expires_at FROM wiki_proposals
		WHERE proposal_id = ? AND status = ?`, proposalID, string(ProposalApproving)).Scan(&token, &expiresRaw)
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
	res, err := tx.ExecContext(ctx, `UPDATE wiki_proposals
		SET status = ?, lease_token = '', lease_expires_at = ''
		WHERE proposal_id = ? AND status = ? AND lease_token = ? AND lease_expires_at = ?`,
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
	_, err = s.db.ExecContext(ctx, `INSERT INTO wiki_saga_operations(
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
			updated_at = excluded.updated_at`,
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
	err := s.db.QueryRowContext(ctx, `SELECT operation_id, proposal_id, entity_id, base_version,
		target_version, owner_space_path, revision_id, observation_ids_json, claim_ids_json,
		tombstone_ids_json, link_ids_json FROM wiki_saga_operations WHERE operation_id = ?`,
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WikiDocument{}, WikiProposal{}, fmt.Errorf("collab: begin commit approval: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	proposal, token, err := getProposalTx(ctx, tx, lease.ProposalID)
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
	committed, err := putDocumentTx(ctx, tx, proposal.BaseVersion, document)
	if err != nil {
		return WikiDocument{}, WikiProposal{}, err
	}
	reviewedArg, err := principalArg(&reviewer)
	if err != nil {
		return WikiDocument{}, WikiProposal{}, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE wiki_proposals SET status = ?, review_comment = ?, reviewed_by = ?,
		lease_token = '', lease_expires_at = ''
		WHERE proposal_id = ? AND status = ? AND lease_token = ?`,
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WikiProposal{}, fmt.Errorf("collab: begin reject proposal: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	proposal, _, err := getProposalTx(ctx, tx, proposalID)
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
	res, err := tx.ExecContext(ctx, `UPDATE wiki_proposals SET status = ?, review_comment = ?, reviewed_by = ?,
		lease_token = '', lease_expires_at = ''
		WHERE proposal_id = ? AND status = ?`,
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

func (s *sqliteStore) GetUserDraft(ctx context.Context, ownerUserID, entityID string) (UserDraft, error) {
	row := s.db.QueryRowContext(ctx, `SELECT owner_user_id, entity_id, content_markdown, summary, updated_at
		FROM user_drafts WHERE owner_user_id = ? AND entity_id = ?`, ownerUserID, entityID)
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
	var updatedRaw string
	if err := row.Scan(&draft.OwnerUserID, &draft.EntityID, &draft.ContentMarkdown, &draft.Summary, &updatedRaw); err != nil {
		return UserDraft{}, err
	}
	updated, err := parseTime(updatedRaw)
	if err != nil {
		return UserDraft{}, err
	}
	draft.UpdatedAt = updated
	return draft, nil
}

func (s *sqliteStore) ListUserDrafts(ctx context.Context, ownerUserID string) ([]UserDraft, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT owner_user_id, entity_id, content_markdown, summary, updated_at
		FROM user_drafts WHERE owner_user_id = ? ORDER BY entity_id ASC`, ownerUserID)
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
	_, err := s.db.ExecContext(ctx, `INSERT INTO user_drafts(owner_user_id, entity_id, content_markdown, summary, updated_at)
		VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(owner_user_id, entity_id) DO UPDATE SET
			content_markdown = excluded.content_markdown,
			summary = excluded.summary,
			updated_at = excluded.updated_at`,
		draft.OwnerUserID, draft.EntityID, draft.ContentMarkdown, draft.Summary, formatTime(draft.UpdatedAt))
	if err != nil {
		return UserDraft{}, fmt.Errorf("collab: put user draft: %w", err)
	}
	return draft, nil
}

func (s *sqliteStore) DeleteUserDraft(ctx context.Context, ownerUserID, entityID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM user_drafts WHERE owner_user_id = ? AND entity_id = ?`, ownerUserID, entityID)
	if err != nil {
		return fmt.Errorf("collab: delete user draft: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("collab: check delete draft rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *sqliteStore) CreateReviewComment(ctx context.Context, comment ReviewComment) (ReviewComment, error) {
	if comment.CommentID == "" {
		token, err := randomToken()
		if err != nil {
			return ReviewComment{}, err
		}
		comment.CommentID = token
	}
	if comment.ParentCommentID != "" {
		if err := s.validateCommentParent(ctx, comment); err != nil {
			return ReviewComment{}, err
		}
	}
	comment.CreatedAt = normalizeTime(comment.CreatedAt)
	if !comment.Resolved {
		comment.ResolvedBy = nil
	}
	authorRaw, err := marshalPrincipal(comment.AuthorPrincipal)
	if err != nil {
		return ReviewComment{}, err
	}
	resolvedByArg, err := principalArg(comment.ResolvedBy)
	if err != nil {
		return ReviewComment{}, err
	}
	resolved := 0
	if comment.Resolved {
		resolved = 1
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO review_comments(comment_id, space_path, target_kind, target_id,
		parent_comment_id, anchor_ref, body, author_principal, resolved, resolved_by, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		comment.CommentID, comment.SpacePath, string(comment.TargetKind), comment.TargetID,
		comment.ParentCommentID, comment.AnchorRef, comment.Body, authorRaw, resolved, resolvedByArg,
		formatTime(comment.CreatedAt))
	if err != nil {
		return ReviewComment{}, fmt.Errorf("collab: insert review comment: %w", err)
	}
	return comment, nil
}

func (s *sqliteStore) validateCommentParent(ctx context.Context, comment ReviewComment) error {
	row := s.db.QueryRowContext(ctx, `SELECT target_kind, target_id, space_path FROM review_comments WHERE comment_id = ?`,
		comment.ParentCommentID)
	var kind, targetID, spacePath string
	if err := row.Scan(&kind, &targetID, &spacePath); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("collab: read parent comment: %w", err)
	}
	if CommentTargetKind(kind) != comment.TargetKind || targetID != comment.TargetID {
		return ErrNotFound
	}
	if comment.TargetKind != CommentTargetWikiProposal && spacePath != comment.SpacePath {
		return ErrNotFound
	}
	return nil
}

const reviewCommentTargetFilter = `target_kind = ? AND target_id = ? AND (? = 'WIKI_PROPOSAL' OR space_path = ?)`

func reviewCommentTargetArgs(target CommentTarget) []any {
	kind := string(target.Kind)
	return []any{kind, target.ID, kind, target.SpacePath}
}

func (s *sqliteStore) ListReviewComments(ctx context.Context, target CommentTarget) ([]ReviewComment, error) {
	rows, err := s.db.QueryContext(ctx, reviewCommentSelectColumns+`
		WHERE `+reviewCommentTargetFilter+`
		ORDER BY created_at ASC, comment_id ASC`, reviewCommentTargetArgs(target)...)
	if err != nil {
		return nil, fmt.Errorf("collab: list review comments: %w", err)
	}
	defer func() { _ = rows.Close() }()
	comments := make([]ReviewComment, 0)
	for rows.Next() {
		comment, scanErr := scanReviewComment(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		comments = append(comments, comment)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collab: iterate review comments: %w", err)
	}
	return comments, nil
}

func scanReviewComment(row rowScanner) (ReviewComment, error) {
	var comment ReviewComment
	var kind, authorRaw, createdRaw string
	var resolvedRaw int64
	var resolvedByRaw sql.NullString
	if err := row.Scan(&comment.CommentID, &comment.SpacePath, &kind, &comment.TargetID,
		&comment.ParentCommentID, &comment.AnchorRef, &comment.Body, &authorRaw,
		&resolvedRaw, &resolvedByRaw, &createdRaw); err != nil {
		return ReviewComment{}, err
	}
	author, err := unmarshalPrincipal(authorRaw)
	if err != nil {
		return ReviewComment{}, err
	}
	resolvedBy, err := unmarshalOptionalPrincipal(resolvedByRaw)
	if err != nil {
		return ReviewComment{}, err
	}
	created, err := parseTime(createdRaw)
	if err != nil {
		return ReviewComment{}, err
	}
	comment.TargetKind = CommentTargetKind(kind)
	comment.AuthorPrincipal = author
	comment.Resolved = resolvedRaw != 0
	comment.ResolvedBy = resolvedBy
	comment.CreatedAt = created
	return comment, nil
}

func (s *sqliteStore) SetReviewCommentResolved(
	ctx context.Context,
	target CommentTarget,
	commentID string,
	resolved bool,
	by protocol.CallerPrincipal,
) (ReviewComment, error) {
	resolvedArg := 0
	var resolvedByArg any
	if resolved {
		resolvedArg = 1
		raw, err := principalArg(&by)
		if err != nil {
			return ReviewComment{}, err
		}
		resolvedByArg = raw
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ReviewComment{}, fmt.Errorf("collab: begin resolve review comment: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	targetArgs := reviewCommentTargetArgs(target)
	updateArgs := append([]any{resolvedArg, resolvedByArg, commentID}, targetArgs...)
	res, err := tx.ExecContext(ctx, `UPDATE review_comments SET resolved = ?, resolved_by = ?
		WHERE comment_id = ? AND `+reviewCommentTargetFilter, updateArgs...)
	if err != nil {
		return ReviewComment{}, fmt.Errorf("collab: resolve review comment: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return ReviewComment{}, fmt.Errorf("collab: check resolve rows: %w", err)
	}
	if affected != 1 {
		return ReviewComment{}, ErrNotFound
	}
	selectArgs := append([]any{commentID}, targetArgs...)
	row := tx.QueryRowContext(ctx, reviewCommentSelectColumns+`
		WHERE comment_id = ? AND `+reviewCommentTargetFilter, selectArgs...)
	comment, err := scanReviewComment(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ReviewComment{}, ErrNotFound
	}
	if err != nil {
		return ReviewComment{}, err
	}
	if err := tx.Commit(); err != nil {
		return ReviewComment{}, fmt.Errorf("collab: commit resolve review comment: %w", err)
	}
	return comment, nil
}

func (s *sqliteStore) CountUnresolvedReviewComments(ctx context.Context, target CommentTarget) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM review_comments
		WHERE `+reviewCommentTargetFilter+` AND resolved = 0`, reviewCommentTargetArgs(target)...).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("collab: count unresolved review comments: %w", err)
	}
	return count, nil
}
