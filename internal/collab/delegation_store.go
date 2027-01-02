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

	"github.com/lonegunmanb/erya/internal/pgutil"
	"github.com/lonegunmanb/erya/internal/protocol"
)

// DelegationScope restricts which operations a delegated agent may perform.
// draft:write is strictly separated from wiki:publish; events:poll and
// observation:write are independent capabilities and grant neither draft nor
// publish access.
type DelegationScope string

const (
	DelegationScopeDraftRead        DelegationScope = "draft:read"
	DelegationScopeDraftWrite       DelegationScope = "draft:write"
	DelegationScopeWikiPublish      DelegationScope = "wiki:publish"
	DelegationScopeEventsPoll       DelegationScope = "events:poll"
	DelegationScopeObservationWrite DelegationScope = "observation:write"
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
	case DelegationScopeDraftRead, DelegationScopeDraftWrite, DelegationScopeWikiPublish,
		DelegationScopeEventsPoll, DelegationScopeObservationWrite:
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

func validateDelegationScopes(raw []DelegationScope) error {
	if len(raw) == 0 {
		return fmt.Errorf("%w: at least one scope is required", ErrInvalidDelegation)
	}
	for _, scope := range raw {
		if !scope.Valid() {
			return fmt.Errorf("%w: unsupported scope %q", ErrInvalidDelegation, scope)
		}
	}
	return nil
}

func normalizeDelegationScopes(raw []DelegationScope) ([]DelegationScope, error) {
	if err := validateDelegationScopes(raw); err != nil {
		return nil, err
	}
	seen := make(map[DelegationScope]struct{}, len(raw))
	out := make([]DelegationScope, 0, len(raw))
	for _, scope := range raw {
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
	if err := validateDelegationScopes(cred.Scopes); err != nil {
		return DelegationCredential{}, "", err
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
	_, err = s.db.ExecContext(ctx, s.rebind(`INSERT INTO delegation_credentials(
			delegation_id, owner_user_id, agent_id, token_hash, scopes_json, draft_id, space_prefix, created_at, expires_at, revoked_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, '')`),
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
	row := s.db.QueryRowContext(ctx, s.rebind(delegationSelectColumns+` WHERE token_hash = ?`), expectedHash)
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
	orderBy := `created_at DESC, delegation_id ASC`
	if s.dialect == pgutil.DialectPostgres {
		orderBy = `created_at COLLATE "C" DESC, delegation_id COLLATE "C" ASC`
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(delegationSelectColumns+` WHERE owner_user_id = ? ORDER BY `+orderBy), ownerUserID)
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
	row := s.db.QueryRowContext(ctx, s.rebind(delegationSelectColumns+` WHERE owner_user_id = ? AND delegation_id = ?`), ownerUserID, delegationID)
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
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return DelegationCredential{}, fmt.Errorf("collab: begin revoke delegation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	query := delegationSelectColumns + ` WHERE owner_user_id = ? AND delegation_id = ?`
	if s.dialect == pgutil.DialectPostgres {
		query += ` FOR UPDATE`
	}
	row := tx.QueryRowContext(ctx, s.rebind(query), ownerUserID, delegationID)
	cred, _, err := scanDelegationRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return DelegationCredential{}, ErrNotFound
	}
	if err != nil {
		return DelegationCredential{}, err
	}
	if cred.RevokedAt == nil {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE delegation_credentials SET revoked_at = ?
			WHERE owner_user_id = ? AND delegation_id = ? AND revoked_at = ''`),
			formatTime(now), ownerUserID, delegationID)
		if err != nil {
			return DelegationCredential{}, fmt.Errorf("collab: revoke delegation: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return DelegationCredential{}, fmt.Errorf("collab: check revoke rows: %w", err)
		}
		if affected == 1 {
			cred.RevokedAt = &now
		} else {
			row = tx.QueryRowContext(ctx, s.rebind(query), ownerUserID, delegationID)
			cred, _, err = scanDelegationRow(row)
			if errors.Is(err, sql.ErrNoRows) {
				return DelegationCredential{}, ErrNotFound
			}
			if err != nil {
				return DelegationCredential{}, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return DelegationCredential{}, fmt.Errorf("collab: commit revoke delegation: %w", err)
	}
	return cred, nil
}
