package collab

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/protocol"
)

// DelegationScope restricts which operations a delegated agent may perform.
// draft:write is strictly separated from wiki:publish.
type DelegationScope string

const (
	DelegationScopeDraftRead   DelegationScope = "draft:read"
	DelegationScopeDraftWrite  DelegationScope = "draft:write"
	DelegationScopeWikiPublish DelegationScope = "wiki:publish"
)

const (
	delegationTokenPrefix = "erya_dlg_" //nolint:gosec // G101: token format prefix, not a hardcoded secret.
	delegationTokenBytes  = 32
	delegationIDBytes     = 12
	draftIDBytes          = 6
)

var (
	ErrInvalidDelegation = errors.New("collab: invalid delegation credential")
	ErrDelegationRevoked = errors.New("collab: delegation credential revoked")
	ErrDelegationExpired = errors.New("collab: delegation credential expired")
)

// DelegationCredential is the server-stored personal delegation record bound
// to a specific owner user and target agent. Plaintext tokens are never stored.
type DelegationCredential struct {
	DelegationID string            `json:"delegation_id"`
	OwnerUserID  string            `json:"owner_user_id"`
	AgentID      string            `json:"agent_id"`
	Scopes       []DelegationScope `json:"scopes"`
	DraftID      string            `json:"draft_id,omitempty"`
	SpacePrefix  string            `json:"space_prefix,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
	ExpiresAt    time.Time         `json:"expires_at"`
	RevokedAt    *time.Time        `json:"revoked_at,omitempty"`
}

// HasScope reports whether the delegation explicitly grants the given scope.
func (c DelegationCredential) HasScope(scope DelegationScope) bool {
	return slices.Contains(c.Scopes, scope)
}

// IsActive reports whether the delegation is neither revoked nor expired at now.
func (c DelegationCredential) IsActive(now time.Time) bool {
	if c.RevokedAt != nil {
		return false
	}
	return normalizeTime(now).Before(c.ExpiresAt)
}

// CreateDelegationRequest holds parameters for issuing a personal delegation.
type CreateDelegationRequest struct {
	OwnerUserID string
	AgentID     string
	Scopes      []DelegationScope
	DraftID     string
	SpacePrefix string
	Now         time.Time
	ExpiresAt   time.Time
}

// IssuedDelegation returns the persisted metadata alongside the one-time
// plaintext bearer credential.
type IssuedDelegation struct {
	Credential DelegationCredential `json:"credential"`
	Token      string               `json:"token"`
}

// DelegationStore persists and verifies personal-bound delegation credentials.
type DelegationStore interface {
	CreateDelegation(ctx context.Context, req CreateDelegationRequest) (IssuedDelegation, error)
	VerifyDelegationToken(ctx context.Context, token string, now time.Time) (DelegationCredential, error)
	ListDelegations(ctx context.Context, ownerUserID string) ([]DelegationCredential, error)
	GetDelegation(ctx context.Context, ownerUserID, delegationID string) (DelegationCredential, error)
	RevokeDelegation(ctx context.Context, ownerUserID, delegationID string, revokedAt time.Time) (DelegationCredential, error)
}

// DraftLookupStore extends Store with draft_id-addressed lookups, conditional
// updates, and deletes.
type DraftLookupStore interface {
	GetUserDraftByID(ctx context.Context, draftID string) (UserDraft, error)
	UpdateUserDraftByID(ctx context.Context, expectedDraftID string, draft UserDraft) (UserDraft, error)
	DeleteUserDraftByID(ctx context.Context, ownerUserID, draftID string) error
}

// Valid reports whether s is a supported delegation scope.
func (s DelegationScope) Valid() bool {
	switch s {
	case DelegationScopeDraftRead, DelegationScopeDraftWrite, DelegationScopeWikiPublish:
		return true
	default:
		return false
	}
}

func generateDraftID() (string, error) {
	buf := make([]byte, draftIDBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("collab: generate draft id: %w", err)
	}
	return "drf_" + hex.EncodeToString(buf), nil
}

func generateDelegationID() (string, error) {
	buf := make([]byte, delegationIDBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("collab: generate delegation id: %w", err)
	}
	return "dlg-" + hex.EncodeToString(buf), nil
}

func generateDelegationToken() (string, string, error) {
	buf := make([]byte, delegationTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("collab: generate delegation token: %w", err)
	}
	token := delegationTokenPrefix + base64.RawURLEncoding.EncodeToString(buf)
	return token, hashDelegationToken(token), nil
}

func hashDelegationToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func ensureUserDraftMetadataColumns(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(user_drafts)`)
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
			return fmt.Errorf("collab: scan user_drafts columns: %w", err)
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("collab: iterate user_drafts columns: %w", err)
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
		if _, err := db.ExecContext(ctx, m.stmt); err != nil {
			return fmt.Errorf("collab: migrate user_drafts column %s: %w", m.col, err)
		}
	}
	if err := backfillLegacyDraftIDs(ctx, db); err != nil {
		return err
	}
	if err := normalizeLegacyDraftNewlines(ctx, db); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_user_drafts_draft_id ON user_drafts(draft_id) WHERE draft_id != ''`); err != nil {
		return fmt.Errorf("collab: create user_drafts draft_id index: %w", err)
	}
	return nil
}

func normalizeLegacyDraftNewlines(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, `UPDATE user_drafts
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

func queryLegacyDraftKeys(ctx context.Context, tx *sql.Tx) ([]legacyDraftKey, error) {
	rows, err := tx.QueryContext(ctx, `SELECT owner_user_id, entity_id FROM user_drafts WHERE draft_id = '' ORDER BY owner_user_id ASC, entity_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("collab: query legacy drafts without draft_id: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var pending []legacyDraftKey
	for rows.Next() {
		var key legacyDraftKey
		if scanErr := rows.Scan(&key.ownerUserID, &key.entityID); scanErr != nil {
			return nil, fmt.Errorf("collab: scan legacy draft key: %w", scanErr)
		}
		pending = append(pending, key)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collab: iterate legacy draft keys: %w", err)
	}
	return pending, nil
}

func backfillLegacyDraftIDs(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("collab: begin backfill legacy draft_ids: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	pending, err := queryLegacyDraftKeys(ctx, tx)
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
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("collab: commit backfill legacy draft_ids: %w", err)
	}
	return nil
}

func normalizeDelegationScopes(raw []DelegationScope) ([]DelegationScope, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w: at least one scope is required", ErrInvalidDelegation)
	}
	seen := make(map[DelegationScope]struct{}, len(raw))
	out := make([]DelegationScope, 0, len(raw))
	for _, scope := range raw {
		if !scope.Valid() {
			return nil, fmt.Errorf("%w: unsupported scope %q", ErrInvalidDelegation, scope)
		}
		if _, ok := seen[scope]; ok {
			continue
		}
		seen[scope] = struct{}{}
		out = append(out, scope)
	}
	slices.Sort(out)
	return out, nil
}

func normalizeDelegationSpacePrefix(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if !strings.HasPrefix(trimmed, "/") || strings.ContainsAny(trimmed, " \t\r\n") {
		return "", fmt.Errorf("%w: invalid space_prefix %q", ErrInvalidDelegation, raw)
	}
	if trimmed != "/" {
		trimmed = strings.TrimRight(trimmed, "/")
		if trimmed == "" {
			trimmed = "/"
		}
	}
	for _, seg := range strings.Split(strings.TrimPrefix(trimmed, "/"), "/") {
		if trimmed != "/" && (seg == "" || seg == "." || seg == "..") {
			return "", fmt.Errorf("%w: invalid space_prefix %q", ErrInvalidDelegation, raw)
		}
	}
	return trimmed, nil
}

func validateCreateDelegationRequest(req CreateDelegationRequest) (CreateDelegationRequest, error) {
	owner := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: req.OwnerUserID}
	if err := owner.Validate(); err != nil {
		return CreateDelegationRequest{}, fmt.Errorf("%w: invalid owner_user_id", ErrInvalidDelegation)
	}
	agent := protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: req.AgentID}
	if err := agent.Validate(); err != nil {
		return CreateDelegationRequest{}, fmt.Errorf("%w: invalid agent_id", ErrInvalidDelegation)
	}
	scopes, err := normalizeDelegationScopes(req.Scopes)
	if err != nil {
		return CreateDelegationRequest{}, err
	}
	draftID := strings.TrimSpace(req.DraftID)
	spacePrefix, err := normalizeDelegationSpacePrefix(req.SpacePrefix)
	if err != nil {
		return CreateDelegationRequest{}, err
	}
	if draftID == "" && spacePrefix == "" {
		return CreateDelegationRequest{}, fmt.Errorf("%w: draft_id or space_prefix is required", ErrInvalidDelegation)
	}
	now := normalizeTime(req.Now)
	expiresAt := req.ExpiresAt.UTC()
	if req.ExpiresAt.IsZero() || !expiresAt.After(now) {
		return CreateDelegationRequest{}, fmt.Errorf("%w: expires_at must be in the future", ErrInvalidDelegation)
	}
	return CreateDelegationRequest{
		OwnerUserID: req.OwnerUserID,
		AgentID:     req.AgentID,
		Scopes:      scopes,
		DraftID:     draftID,
		SpacePrefix: spacePrefix,
		Now:         now,
		ExpiresAt:   expiresAt,
	}, nil
}

const delegationSelectColumns = `SELECT delegation_id, owner_user_id, agent_id, token_hash,
	scopes_json, draft_id, space_prefix, created_at, expires_at, revoked_at FROM delegation_credentials`

func scanDelegationRow(row rowScanner) (DelegationCredential, string, error) {
	var cred DelegationCredential
	var tokenHash, scopesRaw, createdRaw, expiresRaw, revokedRaw string
	if err := row.Scan(
		&cred.DelegationID,
		&cred.OwnerUserID,
		&cred.AgentID,
		&tokenHash,
		&scopesRaw,
		&cred.DraftID,
		&cred.SpacePrefix,
		&createdRaw,
		&expiresRaw,
		&revokedRaw,
	); err != nil {
		return DelegationCredential{}, "", err
	}
	if err := json.Unmarshal([]byte(scopesRaw), &cred.Scopes); err != nil {
		return DelegationCredential{}, "", fmt.Errorf("collab: unmarshal delegation scopes: %w", err)
	}
	createdAt, err := parseTime(createdRaw)
	if err != nil {
		return DelegationCredential{}, "", err
	}
	expiresAt, err := parseTime(expiresRaw)
	if err != nil {
		return DelegationCredential{}, "", err
	}
	cred.CreatedAt = createdAt
	cred.ExpiresAt = expiresAt
	if revokedRaw != "" {
		revokedAt, parseErr := parseTime(revokedRaw)
		if parseErr != nil {
			return DelegationCredential{}, "", parseErr
		}
		cred.RevokedAt = &revokedAt
	}
	return cred, tokenHash, nil
}

func (s *sqliteStore) CreateDelegation(ctx context.Context, req CreateDelegationRequest) (IssuedDelegation, error) {
	valid, err := validateCreateDelegationRequest(req)
	if err != nil {
		return IssuedDelegation{}, err
	}
	delegationID, err := generateDelegationID()
	if err != nil {
		return IssuedDelegation{}, err
	}
	token, tokenHash, err := generateDelegationToken()
	if err != nil {
		return IssuedDelegation{}, err
	}
	scopesJSON, err := json.Marshal(valid.Scopes)
	if err != nil {
		return IssuedDelegation{}, fmt.Errorf("collab: marshal delegation scopes: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO delegation_credentials(
			delegation_id, owner_user_id, agent_id, token_hash, scopes_json, draft_id, space_prefix, created_at, expires_at, revoked_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, '')`,
		delegationID,
		valid.OwnerUserID,
		valid.AgentID,
		tokenHash,
		string(scopesJSON),
		valid.DraftID,
		valid.SpacePrefix,
		formatTime(valid.Now),
		formatTime(valid.ExpiresAt),
	)
	if err != nil {
		return IssuedDelegation{}, fmt.Errorf("collab: insert delegation credential: %w", err)
	}
	return IssuedDelegation{
		Credential: DelegationCredential{
			DelegationID: delegationID,
			OwnerUserID:  valid.OwnerUserID,
			AgentID:      valid.AgentID,
			Scopes:       valid.Scopes,
			DraftID:      valid.DraftID,
			SpacePrefix:  valid.SpacePrefix,
			CreatedAt:    valid.Now,
			ExpiresAt:    valid.ExpiresAt,
		},
		Token: token,
	}, nil
}

func (s *sqliteStore) VerifyDelegationToken(ctx context.Context, token string, now time.Time) (DelegationCredential, error) {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" || !strings.HasPrefix(trimmed, delegationTokenPrefix) {
		return DelegationCredential{}, ErrNotFound
	}
	expectedHash := hashDelegationToken(trimmed)
	row := s.db.QueryRowContext(ctx, delegationSelectColumns+` WHERE token_hash = ?`, expectedHash)
	cred, storedHash, err := scanDelegationRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return DelegationCredential{}, ErrNotFound
	}
	if err != nil {
		return DelegationCredential{}, err
	}
	if subtle.ConstantTimeCompare([]byte(storedHash), []byte(expectedHash)) != 1 {
		return DelegationCredential{}, ErrNotFound
	}
	if cred.RevokedAt != nil {
		return DelegationCredential{}, ErrDelegationRevoked
	}
	if !normalizeTime(now).Before(cred.ExpiresAt) {
		return DelegationCredential{}, ErrDelegationExpired
	}
	return cred, nil
}

func (s *sqliteStore) ListDelegations(ctx context.Context, ownerUserID string) ([]DelegationCredential, error) {
	rows, err := s.db.QueryContext(ctx, delegationSelectColumns+` WHERE owner_user_id = ? ORDER BY created_at DESC, delegation_id ASC`, ownerUserID)
	if err != nil {
		return nil, fmt.Errorf("collab: list delegations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]DelegationCredential, 0)
	for rows.Next() {
		cred, _, scanErr := scanDelegationRow(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, cred)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collab: iterate delegations: %w", err)
	}
	return out, nil
}

func (s *sqliteStore) GetDelegation(ctx context.Context, ownerUserID, delegationID string) (DelegationCredential, error) {
	row := s.db.QueryRowContext(ctx, delegationSelectColumns+` WHERE owner_user_id = ? AND delegation_id = ?`, ownerUserID, delegationID)
	cred, _, err := scanDelegationRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return DelegationCredential{}, ErrNotFound
	}
	if err != nil {
		return DelegationCredential{}, err
	}
	return cred, nil
}

func (s *sqliteStore) RevokeDelegation(ctx context.Context, ownerUserID, delegationID string, revokedAt time.Time) (DelegationCredential, error) {
	now := normalizeTime(revokedAt)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DelegationCredential{}, fmt.Errorf("collab: begin revoke delegation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	row := tx.QueryRowContext(ctx, delegationSelectColumns+` WHERE owner_user_id = ? AND delegation_id = ?`, ownerUserID, delegationID)
	cred, _, err := scanDelegationRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return DelegationCredential{}, ErrNotFound
	}
	if err != nil {
		return DelegationCredential{}, err
	}
	if cred.RevokedAt == nil {
		if _, err := tx.ExecContext(ctx, `UPDATE delegation_credentials SET revoked_at = ? WHERE owner_user_id = ? AND delegation_id = ?`,
			formatTime(now), ownerUserID, delegationID); err != nil {
			return DelegationCredential{}, fmt.Errorf("collab: revoke delegation: %w", err)
		}
		cred.RevokedAt = &now
	}
	if err := tx.Commit(); err != nil {
		return DelegationCredential{}, fmt.Errorf("collab: commit revoke delegation: %w", err)
	}
	return cred, nil
}
