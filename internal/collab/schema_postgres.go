package collab

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/lonegunmanb/erya/internal/dbmigrate"
	"github.com/lonegunmanb/erya/internal/pgutil"
)

var collabPostgresSchema = []string{
	`CREATE TABLE IF NOT EXISTS wiki_documents (
		entity_id TEXT NOT NULL,
		version BIGINT NOT NULL,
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
		base_version BIGINT NOT NULL,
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
		base_version BIGINT NOT NULL,
		target_version BIGINT NOT NULL,
		owner_space_path TEXT NOT NULL,
		revision_id BIGINT NOT NULL DEFAULT 0,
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
		draft_rev BIGINT NOT NULL DEFAULT 1,
		content_markdown TEXT NOT NULL,
		summary TEXT NOT NULL,
		last_editor_principal TEXT NOT NULL DEFAULT '',
		delegation_id TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL,
		PRIMARY KEY (owner_user_id, entity_id)
	)`,
	`CREATE TABLE IF NOT EXISTS draft_deltas (
		draft_id TEXT NOT NULL,
		rev BIGINT NOT NULL,
		base_rev BIGINT NOT NULL,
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
		result_rev BIGINT NOT NULL,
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
		description_version BIGINT NOT NULL DEFAULT 1,
		author_principal TEXT NOT NULL,
		base_rev_id BIGINT NOT NULL DEFAULT 0,
		status TEXT NOT NULL,
		current_rev BIGINT NOT NULL DEFAULT 0,
		applied_revision_id BIGINT NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		updated_by TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_overlays_space_status ON overlays(space_path, status)`,
	`CREATE TABLE IF NOT EXISTS overlay_revisions (
		overlay_id TEXT NOT NULL,
		rev BIGINT NOT NULL,
		parent_rev BIGINT NOT NULL,
		restored_from_rev BIGINT NOT NULL DEFAULT 0,
		author_principal TEXT NOT NULL,
		summary TEXT NOT NULL,
		item_count INTEGER NOT NULL,
		created_at TEXT NOT NULL,
		PRIMARY KEY (overlay_id, rev)
	)`,
	`CREATE TABLE IF NOT EXISTS overlay_revision_items (
		overlay_id TEXT NOT NULL,
		rev BIGINT NOT NULL,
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
		overlay_rev BIGINT NOT NULL,
		phase TEXT NOT NULL,
		applied_revision_id BIGINT NOT NULL DEFAULT 0,
		base_rev_before BIGINT NOT NULL DEFAULT 0,
		soft_drift INTEGER NOT NULL DEFAULT 0,
		registered_entity_ids_json TEXT NOT NULL DEFAULT '[]',
		applied_wiki_entities_json TEXT NOT NULL DEFAULT '[]',
		last_error TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_overlays_space_idempotency ON overlays(space_path, idempotency_key) WHERE idempotency_key <> ''`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_user_drafts_draft_id ON user_drafts(draft_id) WHERE draft_id != ''`,
}

// Migrations returns the versioned collaboration store schema migrations.
func Migrations() []dbmigrate.Migration {
	return []dbmigrate.Migration{
		{
			Version:    1,
			Name:       "create_collab_schema",
			UpSQLite:   collabSchema,
			UpPostgres: collabPostgresSchema,
			UpFunc:     adoptSQLiteLegacySchema,
		},
		{
			Version: 2,
			Name:    "delegation_multi_prefix_and_lineage",
			UpSQLite: []string{
				`ALTER TABLE delegation_credentials ADD COLUMN read_space_prefixes_json TEXT NOT NULL DEFAULT '[]'`,
				`ALTER TABLE delegation_credentials ADD COLUMN write_space_prefixes_json TEXT NOT NULL DEFAULT '[]'`,
				`ALTER TABLE delegation_credentials ADD COLUMN legacy_prefix_input INTEGER NOT NULL DEFAULT 0`,
				`ALTER TABLE delegation_credentials ADD COLUMN parent_delegation_id TEXT NOT NULL DEFAULT ''`,
				`ALTER TABLE delegation_credentials ADD COLUMN delegation_depth INTEGER NOT NULL DEFAULT 0`,
				`CREATE INDEX IF NOT EXISTS idx_delegation_credentials_parent ON delegation_credentials(parent_delegation_id)`,
			},
			UpPostgres: []string{
				`ALTER TABLE delegation_credentials ADD COLUMN read_space_prefixes_json TEXT NOT NULL DEFAULT '[]'`,
				`ALTER TABLE delegation_credentials ADD COLUMN write_space_prefixes_json TEXT NOT NULL DEFAULT '[]'`,
				`ALTER TABLE delegation_credentials ADD COLUMN legacy_prefix_input INTEGER NOT NULL DEFAULT 0`,
				`ALTER TABLE delegation_credentials ADD COLUMN parent_delegation_id TEXT NOT NULL DEFAULT ''`,
				`ALTER TABLE delegation_credentials ADD COLUMN delegation_depth INTEGER NOT NULL DEFAULT 0`,
				`CREATE INDEX IF NOT EXISTS idx_delegation_credentials_parent ON delegation_credentials(parent_delegation_id)`,
			},
			UpFunc: backfillLegacyDelegationPrefixes,
		},
	}
}

type legacyDelegationPrefixRow struct {
	delegationID string
	spacePrefix  string
}

func loadLegacyDelegationPrefixesTx(ctx context.Context, tx *sql.Tx) ([]legacyDelegationPrefixRow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT delegation_id, space_prefix FROM delegation_credentials
		WHERE space_prefix <> ''
		  AND (read_space_prefixes_json = '[]' OR read_space_prefixes_json = '')
		  AND (write_space_prefixes_json = '[]' OR write_space_prefixes_json = '')`)
	if err != nil {
		return nil, fmt.Errorf("collab: query legacy delegation prefixes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	pending := make([]legacyDelegationPrefixRow, 0)
	for rows.Next() {
		var item legacyDelegationPrefixRow
		if scanErr := rows.Scan(&item.delegationID, &item.spacePrefix); scanErr != nil {
			return nil, fmt.Errorf("collab: scan legacy delegation prefix: %w", scanErr)
		}
		pending = append(pending, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collab: iterate legacy delegation prefixes: %w", err)
	}
	return pending, nil
}

func backfillLegacyDelegationPrefixes(ctx context.Context, tx *sql.Tx, dialect pgutil.Dialect) error {
	pending, err := loadLegacyDelegationPrefixesTx(ctx, tx)
	if err != nil {
		return err
	}
	updateQuery := pgutil.Rebind(dialect, `UPDATE delegation_credentials
		SET read_space_prefixes_json = ?, write_space_prefixes_json = ?
		WHERE delegation_id = ?`)
	for _, item := range pending {
		norm, err := normalizeDelegationSpacePrefix(item.spacePrefix)
		if err != nil || norm == "" {
			continue
		}
		encoded, err := json.Marshal([]string{norm})
		if err != nil {
			return fmt.Errorf("collab: marshal legacy delegation prefixes: %w", err)
		}
		if _, err := tx.ExecContext(ctx, updateQuery, string(encoded), string(encoded), item.delegationID); err != nil {
			return fmt.Errorf("collab: backfill delegation %q prefixes: %w", item.delegationID, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delegation_credentials SET legacy_prefix_input = 1`); err != nil {
		return fmt.Errorf("collab: mark legacy delegation prefix inputs: %w", err)
	}
	return nil
}

func adoptSQLiteLegacySchema(ctx context.Context, tx *sql.Tx, dialect pgutil.Dialect) error {
	if dialect != pgutil.DialectSQLite {
		return nil
	}
	if err := ensureProposalLeaseExpiryColumnTx(ctx, tx); err != nil {
		return err
	}
	if err := ensureUserDraftMetadataColumnsTx(ctx, tx); err != nil {
		return err
	}
	if err := ensureOverlayIdempotencyColumnTx(ctx, tx); err != nil {
		return err
	}
	return nil
}

func sqliteColumnExistsTx(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return false, fmt.Errorf("collab: inspect %s columns: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	exists := false
	for rows.Next() {
		var cid, notNull, pk int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &pk); err != nil {
			_ = rows.Close()
			return false, fmt.Errorf("collab: scan %s columns: %w", table, err)
		}
		if name == column {
			exists = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, fmt.Errorf("collab: iterate %s columns: %w", table, err)
	}
	if err := rows.Close(); err != nil {
		return false, fmt.Errorf("collab: close %s column inspection: %w", table, err)
	}
	return exists, nil
}

func ensureProposalLeaseExpiryColumnTx(ctx context.Context, tx *sql.Tx) error {
	hasLeaseExpiry, err := sqliteColumnExistsTx(ctx, tx, "wiki_proposals", "lease_expires_at")
	if err != nil {
		return err
	}
	if hasLeaseExpiry {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE wiki_proposals ADD COLUMN lease_expires_at TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("collab: add wiki_proposals lease expiry column: %w", err)
	}
	return nil
}

func ensureUserDraftMetadataColumnsTx(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(user_drafts)`)
	if err != nil {
		return fmt.Errorf("collab: inspect user_drafts columns: %w", err)
	}
	defer func() { _ = rows.Close() }()
	existing := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, pk int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("collab: scan user_drafts columns: %w", err)
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("collab: iterate user_drafts columns: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("collab: close user_drafts column inspection: %w", err)
	}
	migrations := []struct {
		col  string
		stmt string
	}{
		{"draft_id", `ALTER TABLE user_drafts ADD COLUMN draft_id TEXT NOT NULL DEFAULT ''`},
		{"draft_rev", `ALTER TABLE user_drafts ADD COLUMN draft_rev INTEGER NOT NULL DEFAULT 1`},
		{"last_editor_principal", `ALTER TABLE user_drafts ADD COLUMN last_editor_principal TEXT NOT NULL DEFAULT ''`},
		{"delegation_id", `ALTER TABLE user_drafts ADD COLUMN delegation_id TEXT NOT NULL DEFAULT ''`},
	}
	for _, m := range migrations {
		if existing[m.col] {
			continue
		}
		if _, err := tx.ExecContext(ctx, m.stmt); err != nil {
			return fmt.Errorf("collab: migrate user_drafts column %s: %w", m.col, err)
		}
	}
	if err := backfillLegacyDraftIDsTx(ctx, tx); err != nil {
		return err
	}
	if err := normalizeLegacyDraftNewlinesTx(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_user_drafts_draft_id ON user_drafts(draft_id) WHERE draft_id != ''`); err != nil {
		return fmt.Errorf("collab: create user_drafts draft_id index: %w", err)
	}
	return nil
}

func normalizeLegacyDraftNewlinesTx(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `UPDATE user_drafts
		SET content_markdown = REPLACE(REPLACE(content_markdown, char(13) || char(10), char(10)), char(13), char(10))
		WHERE instr(content_markdown, char(13)) > 0`); err != nil {
		return fmt.Errorf("collab: normalize legacy draft newlines: %w", err)
	}
	return nil
}

type legacyDraftKey struct {
	ownerUserID string
	entityID    string
}

func queryLegacyDraftKeysTx(ctx context.Context, tx *sql.Tx) ([]legacyDraftKey, error) {
	rows, err := tx.QueryContext(ctx, `SELECT owner_user_id, entity_id FROM user_drafts WHERE draft_id = '' ORDER BY owner_user_id ASC, entity_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("collab: query legacy drafts without draft_id: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var pending []legacyDraftKey
	for rows.Next() {
		var key legacyDraftKey
		if scanErr := rows.Scan(&key.ownerUserID, &key.entityID); scanErr != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("collab: scan legacy draft key: %w", scanErr)
		}
		pending = append(pending, key)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("collab: iterate legacy draft keys: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("collab: close legacy draft keys: %w", err)
	}
	return pending, nil
}

func backfillLegacyDraftIDsTx(ctx context.Context, tx *sql.Tx) error {
	pending, err := queryLegacyDraftKeysTx(ctx, tx)
	if err != nil {
		return err
	}
	for _, key := range pending {
		newID, genErr := generateDraftID()
		if genErr != nil {
			return genErr
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE user_drafts SET draft_id = ? WHERE owner_user_id = ? AND entity_id = ? AND draft_id = ''`,
			newID, key.ownerUserID, key.entityID,
		); err != nil {
			return fmt.Errorf("collab: backfill draft_id for (%s, %s): %w", key.ownerUserID, key.entityID, err)
		}
	}
	return nil
}

func ensureOverlayIdempotencyColumnTx(ctx context.Context, tx *sql.Tx) error {
	hasIdempotencyKey, err := sqliteColumnExistsTx(ctx, tx, "overlays", "idempotency_key")
	if err != nil {
		return err
	}
	if !hasIdempotencyKey {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE overlays ADD COLUMN idempotency_key TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("collab: add overlays idempotency key column: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_overlays_space_idempotency ON overlays(space_path, idempotency_key) WHERE idempotency_key <> ''`); err != nil {
		return fmt.Errorf("collab: create overlays space idempotency index: %w", err)
	}
	return nil
}
