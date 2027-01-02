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

	"github.com/lonegunmanb/erya/internal/domain"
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
	maxDelegationPrefixes = 64
	maxDelegationDepth    = 8
)

var (
	ErrInvalidDelegation = errors.New("collab: invalid delegation credential")
	ErrDelegationRevoked = errors.New("collab: delegation credential revoked")
	ErrDelegationExpired = errors.New("collab: delegation credential expired")
)

// DelegationCredential is the server-stored personal delegation record bound
// to a specific owner user and target agent. Plaintext tokens are never stored.
type DelegationCredential struct {
	DelegationID       string            `json:"delegation_id"`
	OwnerUserID        string            `json:"owner_user_id"`
	AgentID            string            `json:"agent_id"`
	Scopes             []DelegationScope `json:"scopes"`
	DraftID            string            `json:"draft_id,omitempty"`
	SpacePrefix        string            `json:"space_prefix,omitempty"`
	ReadSpacePrefixes  []string          `json:"read_space_prefixes"`
	WriteSpacePrefixes []string          `json:"write_space_prefixes"`
	ParentDelegationID string            `json:"parent_delegation_id,omitempty"`
	Depth              int               `json:"depth"`
	// LegacyPrefixInput records that neither explicit prefix array was supplied
	// when the credential was issued. It keeps legacy draft-pin-only spatial
	// compatibility separate from credentials with explicit empty arrays.
	LegacyPrefixInput bool       `json:"-"`
	CreatedAt         time.Time  `json:"created_at"`
	ExpiresAt         time.Time  `json:"expires_at"`
	RevokedAt         *time.Time `json:"revoked_at,omitempty"`
}

// HasScope reports whether the delegation explicitly grants the given scope.
func (c DelegationCredential) HasScope(scope DelegationScope) bool {
	return slices.Contains(c.Scopes, scope)
}

// EffectiveReadSpacePrefixes returns the normalized read prefixes for this
// credential. Legacy credentials that only carry SpacePrefix fall back to it.
func (c DelegationCredential) EffectiveReadSpacePrefixes() []string {
	if len(c.ReadSpacePrefixes) > 0 {
		return append([]string(nil), c.ReadSpacePrefixes...)
	}
	if len(c.WriteSpacePrefixes) == 0 {
		if prefix := strings.TrimSpace(c.SpacePrefix); prefix != "" {
			return []string{prefix}
		}
	}
	return nil
}

// EffectiveWriteSpacePrefixes returns the normalized write prefixes for this
// credential. A credential that declares read prefixes but no write prefixes is
// a pure read-only credential; only legacy credentials with no read prefixes
// fall back to SpacePrefix for writes.
func (c DelegationCredential) EffectiveWriteSpacePrefixes() []string {
	if len(c.WriteSpacePrefixes) > 0 {
		return append([]string(nil), c.WriteSpacePrefixes...)
	}
	if len(c.ReadSpacePrefixes) == 0 {
		if prefix := strings.TrimSpace(c.SpacePrefix); prefix != "" {
			return []string{prefix}
		}
	}
	return nil
}

// CoversReadSpace reports whether any read prefix covers spacePath.
func (c DelegationCredential) CoversReadSpace(spacePath string) bool {
	return delegationPrefixesCoverSpace(c.EffectiveReadSpacePrefixes(), spacePath)
}

// CoversWriteSpace reports whether any write prefix covers spacePath.
func (c DelegationCredential) CoversWriteSpace(spacePath string) bool {
	return delegationPrefixesCoverSpace(c.EffectiveWriteSpacePrefixes(), spacePath)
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
	OwnerUserID        string
	AgentID            string
	Scopes             []DelegationScope
	DraftID            string
	SpacePrefix        string
	ReadSpacePrefixes  []string
	WriteSpacePrefixes []string
	ParentDelegationID string
	LegacyPrefixInput  bool
	Now                time.Time
	ExpiresAt          time.Time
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
	if trimmed != "/" {
		trimmed = strings.TrimRight(trimmed, "/")
		if trimmed == "" {
			trimmed = "/"
		}
	}
	norm, err := domain.NormalizeSpacePath(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: invalid space_prefix %q", ErrInvalidDelegation, raw)
	}
	return norm, nil
}

func normalizeExplicitDelegationSpacePrefix(raw, field string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: invalid %s entry %q", ErrInvalidDelegation, field, raw)
	}
	if strings.Contains(trimmed, "//") {
		return "", fmt.Errorf("%w: invalid %s entry %q", ErrInvalidDelegation, field, raw)
	}
	if trimmed != "/" {
		trimmed = strings.TrimSuffix(trimmed, "/")
	}
	norm, err := domain.NormalizeSpacePath(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: invalid %s entry %q", ErrInvalidDelegation, field, raw)
	}
	return norm, nil
}

func normalizeDelegationSpacePrefixes(raw []string, field string) ([]string, error) {
	if len(raw) == 0 {
		return []string{}, nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		norm, err := normalizeExplicitDelegationSpacePrefix(item, field)
		if err != nil {
			return nil, err
		}
		if _, duplicate := seen[norm]; duplicate {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	if len(out) > maxDelegationPrefixes {
		return nil, fmt.Errorf("%w: %s exceeds %d prefixes", ErrInvalidDelegation, field, maxDelegationPrefixes)
	}
	return out, nil
}

func delegationSpacePrefixWithin(parentPrefix, childPrefix string) bool {
	if parentPrefix == "/" {
		return true
	}
	return childPrefix == parentPrefix || strings.HasPrefix(childPrefix, parentPrefix+"/")
}

func delegationPrefixCoveredByAny(prefix string, parents []string) bool {
	normPrefix, err := normalizeDelegationSpacePrefix(prefix)
	if err != nil || normPrefix == "" {
		return false
	}
	for _, parent := range parents {
		normParent, err := normalizeDelegationSpacePrefix(parent)
		if err != nil || normParent == "" {
			continue
		}
		if delegationSpacePrefixWithin(normParent, normPrefix) {
			return true
		}
	}
	return false
}

func delegationPrefixesCoverSpace(prefixes []string, spacePath string) bool {
	normSpace, err := normalizeDelegationSpacePrefix(spacePath)
	if err != nil || normSpace == "" {
		return false
	}
	for _, prefix := range prefixes {
		normPrefix, err := normalizeDelegationSpacePrefix(prefix)
		if err != nil || normPrefix == "" {
			continue
		}
		if delegationSpacePrefixWithin(normPrefix, normSpace) {
			return true
		}
	}
	return false
}

func decodeStoredDelegationPrefixes(raw, field string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return []string{}, nil
	}
	var prefixes []string
	if err := json.Unmarshal([]byte(trimmed), &prefixes); err != nil {
		return nil, fmt.Errorf("%w: unmarshal stored %s: %w", ErrInvalidDelegation, field, err)
	}
	if len(prefixes) == 0 {
		return []string{}, nil
	}
	seen := make(map[string]struct{}, len(prefixes))
	out := make([]string, 0, len(prefixes))
	for _, item := range prefixes {
		norm, err := domain.NormalizeSpacePath(item)
		if err != nil || norm != item {
			return nil, fmt.Errorf("%w: corrupt stored %s entry %q", ErrInvalidDelegation, field, item)
		}
		if _, duplicate := seen[norm]; duplicate {
			return nil, fmt.Errorf("%w: duplicate stored %s entry %q", ErrInvalidDelegation, field, item)
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	if len(out) > maxDelegationPrefixes {
		return nil, fmt.Errorf("%w: stored %s exceeds %d prefixes", ErrInvalidDelegation, field, maxDelegationPrefixes)
	}
	return out, nil
}

func validateDelegationAttenuation(child, parent DelegationCredential) error {
	if child.ExpiresAt.After(parent.ExpiresAt) {
		return fmt.Errorf("%w: child expiry exceeds parent expiry", ErrInvalidDelegation)
	}
	for _, scope := range child.Scopes {
		if !slices.Contains(parent.Scopes, scope) {
			return fmt.Errorf("%w: child scope %q is not granted by parent", ErrInvalidDelegation, scope)
		}
	}
	parentRead := parent.EffectiveReadSpacePrefixes()
	childRead := child.EffectiveReadSpacePrefixes()
	for _, prefix := range childRead {
		if !delegationPrefixCoveredByAny(prefix, parentRead) {
			return fmt.Errorf("%w: child read prefix %q is not covered by parent", ErrInvalidDelegation, prefix)
		}
	}
	parentWrite := parent.EffectiveWriteSpacePrefixes()
	childWrite := child.EffectiveWriteSpacePrefixes()
	for _, prefix := range childWrite {
		if !delegationPrefixCoveredByAny(prefix, parentWrite) {
			return fmt.Errorf("%w: child write prefix %q is not covered by parent", ErrInvalidDelegation, prefix)
		}
	}
	needsRead, needsWrite := delegationScopeSpaceClasses(child.Scopes)
	needsRead = needsRead || len(child.ReadSpacePrefixes) > 0
	needsWrite = needsWrite || len(child.WriteSpacePrefixes) > 0
	if needsRead && len(childRead) == 0 {
		return fmt.Errorf("%w: child read-class scope has empty covered intersection", ErrInvalidDelegation)
	}
	if needsWrite && len(childWrite) == 0 {
		return fmt.Errorf("%w: child write-class scope has empty covered intersection", ErrInvalidDelegation)
	}
	if parent.DraftID != "" && child.DraftID != parent.DraftID {
		return fmt.Errorf("%w: child draft scope widens parent draft pin", ErrInvalidDelegation)
	}
	return nil
}

func delegationScopeSpaceClasses(scopes []DelegationScope) (needsRead, needsWrite bool) {
	for _, scope := range scopes {
		switch scope {
		case DelegationScopeDraftRead, DelegationScopeEventsPoll:
			needsRead = true
		case DelegationScopeDraftWrite, DelegationScopeWikiPublish, DelegationScopeObservationWrite:
			needsWrite = true
		}
	}
	return needsRead, needsWrite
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
	readPrefixes, err := normalizeDelegationSpacePrefixes(req.ReadSpacePrefixes, "read_space_prefixes")
	if err != nil {
		return CreateDelegationRequest{}, err
	}
	writePrefixes, err := normalizeDelegationSpacePrefixes(req.WriteSpacePrefixes, "write_space_prefixes")
	if err != nil {
		return CreateDelegationRequest{}, err
	}
	hasExplicitPrefixScopes := req.ReadSpacePrefixes != nil || req.WriteSpacePrefixes != nil
	if spacePrefix != "" && hasExplicitPrefixScopes {
		return CreateDelegationRequest{}, fmt.Errorf("%w: space_prefix cannot be combined with read/write space prefixes", ErrInvalidDelegation)
	}
	if !hasExplicitPrefixScopes && spacePrefix != "" {
		readPrefixes = []string{spacePrefix}
		writePrefixes = []string{spacePrefix}
	}
	if draftID == "" && len(readPrefixes) == 0 && len(writePrefixes) == 0 && spacePrefix == "" {
		return CreateDelegationRequest{}, fmt.Errorf("%w: draft_id, space_prefix, or read/write space prefixes are required", ErrInvalidDelegation)
	}
	storedSpacePrefix := spacePrefix
	if storedSpacePrefix == "" && len(readPrefixes) == 1 && len(writePrefixes) == 1 && writePrefixes[0] == readPrefixes[0] {
		storedSpacePrefix = readPrefixes[0]
	}
	parentDelegationID := strings.TrimSpace(req.ParentDelegationID)
	if parentDelegationID != "" {
		if len(parentDelegationID) > 128 || strings.ContainsAny(parentDelegationID, " \t\r\n") {
			return CreateDelegationRequest{}, fmt.Errorf("%w: invalid parent_delegation_id", ErrInvalidDelegation)
		}
	}
	now := normalizeTime(req.Now)
	expiresAt := req.ExpiresAt.UTC()
	if req.ExpiresAt.IsZero() || !expiresAt.After(now) {
		return CreateDelegationRequest{}, fmt.Errorf("%w: expires_at must be in the future", ErrInvalidDelegation)
	}
	return CreateDelegationRequest{
		OwnerUserID:        req.OwnerUserID,
		AgentID:            req.AgentID,
		Scopes:             scopes,
		DraftID:            draftID,
		SpacePrefix:        storedSpacePrefix,
		ReadSpacePrefixes:  readPrefixes,
		WriteSpacePrefixes: writePrefixes,
		ParentDelegationID: parentDelegationID,
		LegacyPrefixInput:  !hasExplicitPrefixScopes,
		Now:                now,
		ExpiresAt:          expiresAt,
	}, nil
}

const delegationSelectColumns = `SELECT delegation_id, owner_user_id, agent_id, token_hash,
	scopes_json, draft_id, space_prefix, read_space_prefixes_json, write_space_prefixes_json, legacy_prefix_input,
	parent_delegation_id, delegation_depth, created_at, expires_at, revoked_at FROM delegation_credentials`

type delegationRowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func scanDelegationRow(row rowScanner) (DelegationCredential, string, error) {
	var cred DelegationCredential
	var tokenHash, scopesRaw, readRaw, writeRaw, createdRaw, expiresRaw, revokedRaw string
	var legacyPrefixInput int
	if err := row.Scan(
		&cred.DelegationID,
		&cred.OwnerUserID,
		&cred.AgentID,
		&tokenHash,
		&scopesRaw,
		&cred.DraftID,
		&cred.SpacePrefix,
		&readRaw,
		&writeRaw,
		&legacyPrefixInput,
		&cred.ParentDelegationID,
		&cred.Depth,
		&createdRaw,
		&expiresRaw,
		&revokedRaw,
	); err != nil {
		return DelegationCredential{}, "", err
	}
	if legacyPrefixInput != 0 && legacyPrefixInput != 1 {
		return DelegationCredential{}, "", fmt.Errorf("%w: invalid legacy_prefix_input %d", ErrInvalidDelegation, legacyPrefixInput)
	}
	cred.LegacyPrefixInput = legacyPrefixInput == 1
	if err := json.Unmarshal([]byte(scopesRaw), &cred.Scopes); err != nil {
		return DelegationCredential{}, "", fmt.Errorf("collab: unmarshal delegation scopes: %w", err)
	}
	if err := validateDelegationScopes(cred.Scopes); err != nil {
		return DelegationCredential{}, "", err
	}
	readPrefixes, err := decodeStoredDelegationPrefixes(readRaw, "read_space_prefixes")
	if err != nil {
		return DelegationCredential{}, "", err
	}
	writePrefixes, err := decodeStoredDelegationPrefixes(writeRaw, "write_space_prefixes")
	if err != nil {
		return DelegationCredential{}, "", err
	}
	cred.SpacePrefix = strings.TrimSpace(cred.SpacePrefix)
	cred.ParentDelegationID = strings.TrimSpace(cred.ParentDelegationID)
	if cred.SpacePrefix != "" {
		normLegacy, legacyErr := normalizeDelegationSpacePrefix(cred.SpacePrefix)
		if legacyErr != nil || normLegacy == "" {
			return DelegationCredential{}, "", fmt.Errorf("%w: invalid stored space_prefix %q", ErrInvalidDelegation, cred.SpacePrefix)
		}
		cred.SpacePrefix = normLegacy
	}
	if len(readPrefixes) == 0 && len(writePrefixes) == 0 && cred.SpacePrefix != "" {
		readPrefixes = []string{cred.SpacePrefix}
		writePrefixes = []string{cred.SpacePrefix}
	}
	cred.ReadSpacePrefixes = readPrefixes
	cred.WriteSpacePrefixes = writePrefixes
	if cred.ParentDelegationID == "" {
		if cred.Depth != 0 {
			return DelegationCredential{}, "", fmt.Errorf("%w: root delegation has non-zero depth %d", ErrInvalidDelegation, cred.Depth)
		}
	} else if cred.ParentDelegationID == cred.DelegationID || cred.Depth <= 0 || cred.Depth > maxDelegationDepth {
		return DelegationCredential{}, "", fmt.Errorf("%w: invalid delegation parent or depth %d", ErrInvalidDelegation, cred.Depth)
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

func (s *sqliteStore) loadDelegationByID(
	ctx context.Context,
	q delegationRowQueryer,
	ownerUserID, delegationID string,
	forUpdate bool,
) (DelegationCredential, error) {
	query := delegationSelectColumns + ` WHERE owner_user_id = ? AND delegation_id = ?`
	if forUpdate && s.dialect == pgutil.DialectPostgres {
		query += ` FOR UPDATE`
	}
	row := q.QueryRowContext(ctx, s.rebind(query), ownerUserID, delegationID)
	cred, _, err := scanDelegationRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return DelegationCredential{}, ErrNotFound
	}
	if err != nil {
		return DelegationCredential{}, err
	}
	return cred, nil
}

func (s *sqliteStore) verifyDelegationAncestors(
	ctx context.Context,
	q delegationRowQueryer,
	cred DelegationCredential,
	now time.Time,
) (int, error) {
	seen := map[string]struct{}{cred.DelegationID: {}}
	child := cred
	depth := 0
	for child.ParentDelegationID != "" {
		if depth >= maxDelegationDepth {
			return 0, fmt.Errorf("%w: delegation derivation depth exceeds %d", ErrInvalidDelegation, maxDelegationDepth)
		}
		parentID := child.ParentDelegationID
		if _, cycle := seen[parentID]; cycle {
			return 0, fmt.Errorf("%w: delegation parent cycle detected", ErrInvalidDelegation)
		}
		seen[parentID] = struct{}{}
		parent, err := s.loadDelegationByID(ctx, q, cred.OwnerUserID, parentID, false)
		if errors.Is(err, ErrNotFound) {
			return 0, fmt.Errorf("%w: parent delegation %q not found", ErrInvalidDelegation, parentID)
		}
		if err != nil {
			return 0, err
		}
		if parent.RevokedAt != nil {
			return 0, ErrDelegationRevoked
		}
		if !normalizeTime(now).Before(parent.ExpiresAt) {
			return 0, ErrDelegationExpired
		}
		if err := validateDelegationAttenuation(child, parent); err != nil {
			return 0, err
		}
		depth++
		if depth > maxDelegationDepth {
			return 0, fmt.Errorf("%w: delegation derivation depth exceeds %d", ErrInvalidDelegation, maxDelegationDepth)
		}
		child = parent
	}
	return depth, nil
}

func marshalDelegationCreatePayload(valid CreateDelegationRequest) (string, string, string, error) {
	scopesJSON, err := json.Marshal(valid.Scopes)
	if err != nil {
		return "", "", "", fmt.Errorf("collab: marshal delegation scopes: %w", err)
	}
	readJSON, err := json.Marshal(valid.ReadSpacePrefixes)
	if err != nil {
		return "", "", "", fmt.Errorf("collab: marshal delegation read prefixes: %w", err)
	}
	writeJSON, err := json.Marshal(valid.WriteSpacePrefixes)
	if err != nil {
		return "", "", "", fmt.Errorf("collab: marshal delegation write prefixes: %w", err)
	}
	return string(scopesJSON), string(readJSON), string(writeJSON), nil
}

func delegationCredentialFromRequest(valid CreateDelegationRequest, depth int) DelegationCredential {
	return DelegationCredential{
		OwnerUserID:        valid.OwnerUserID,
		AgentID:            valid.AgentID,
		Scopes:             valid.Scopes,
		DraftID:            valid.DraftID,
		SpacePrefix:        valid.SpacePrefix,
		ReadSpacePrefixes:  valid.ReadSpacePrefixes,
		WriteSpacePrefixes: valid.WriteSpacePrefixes,
		ParentDelegationID: valid.ParentDelegationID,
		Depth:              depth,
		LegacyPrefixInput:  valid.LegacyPrefixInput,
		ExpiresAt:          valid.ExpiresAt,
	}
}

func issuedDelegationCredential(delegationID string, valid CreateDelegationRequest, depth int) DelegationCredential {
	cred := delegationCredentialFromRequest(valid, depth)
	cred.DelegationID = delegationID
	cred.CreatedAt = valid.Now
	return cred
}

func (s *sqliteStore) resolveDelegationDepthTx(
	ctx context.Context,
	tx *sql.Tx,
	valid CreateDelegationRequest,
) (int, error) {
	if valid.ParentDelegationID == "" {
		return 0, nil
	}
	parent, err := s.loadDelegationByID(ctx, tx, valid.OwnerUserID, valid.ParentDelegationID, true)
	if errors.Is(err, ErrNotFound) {
		return 0, fmt.Errorf("%w: parent delegation %q not found", ErrInvalidDelegation, valid.ParentDelegationID)
	}
	if err != nil {
		return 0, err
	}
	if parent.RevokedAt != nil {
		return 0, fmt.Errorf("%w: %w", ErrInvalidDelegation, ErrDelegationRevoked)
	}
	if !valid.Now.Before(parent.ExpiresAt) {
		return 0, fmt.Errorf("%w: %w", ErrInvalidDelegation, ErrDelegationExpired)
	}
	parentDepth, err := s.verifyDelegationAncestors(ctx, tx, parent, valid.Now)
	if err != nil {
		return 0, err
	}
	if parentDepth != parent.Depth {
		return 0, fmt.Errorf("%w: parent delegation depth mismatch", ErrInvalidDelegation)
	}
	if parentDepth >= maxDelegationDepth {
		return 0, fmt.Errorf("%w: delegation derivation depth exceeds %d", ErrInvalidDelegation, maxDelegationDepth)
	}
	depth := parentDepth + 1
	child := delegationCredentialFromRequest(valid, depth)
	if err := validateDelegationAttenuation(child, parent); err != nil {
		return 0, err
	}
	return depth, nil
}

func (s *sqliteStore) insertDelegationTx(
	ctx context.Context,
	tx *sql.Tx,
	delegationID, tokenHash string,
	valid CreateDelegationRequest,
	scopesJSON, readJSON, writeJSON string,
	depth int,
) error {
	legacyPrefixInput := 0
	if valid.LegacyPrefixInput {
		legacyPrefixInput = 1
	}
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO delegation_credentials(
			delegation_id, owner_user_id, agent_id, token_hash, scopes_json, draft_id, space_prefix,
			read_space_prefixes_json, write_space_prefixes_json, legacy_prefix_input, parent_delegation_id, delegation_depth,
			created_at, expires_at, revoked_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')`),
		delegationID,
		valid.OwnerUserID,
		valid.AgentID,
		tokenHash,
		scopesJSON,
		valid.DraftID,
		valid.SpacePrefix,
		readJSON,
		writeJSON,
		legacyPrefixInput,
		valid.ParentDelegationID,
		depth,
		formatTime(valid.Now),
		formatTime(valid.ExpiresAt),
	)
	if err != nil {
		return fmt.Errorf("collab: insert delegation credential: %w", err)
	}
	return nil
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
	scopesJSON, readJSON, writeJSON, err := marshalDelegationCreatePayload(valid)
	if err != nil {
		return IssuedDelegation{}, err
	}
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return IssuedDelegation{}, fmt.Errorf("collab: begin create delegation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if valid.ParentDelegationID != "" {
		if err := s.lockDelegationOwnerTx(ctx, tx, valid.OwnerUserID); err != nil {
			return IssuedDelegation{}, err
		}
	}
	depth, err := s.resolveDelegationDepthTx(ctx, tx, valid)
	if err != nil {
		return IssuedDelegation{}, err
	}
	if err := s.insertDelegationTx(ctx, tx, delegationID, tokenHash, valid, scopesJSON, readJSON, writeJSON, depth); err != nil {
		return IssuedDelegation{}, err
	}
	if err := tx.Commit(); err != nil {
		return IssuedDelegation{}, fmt.Errorf("collab: commit create delegation: %w", err)
	}
	return IssuedDelegation{
		Credential: issuedDelegationCredential(delegationID, valid, depth),
		Token:      token,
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
	depth, err := s.verifyDelegationAncestors(ctx, s.db, cred, now)
	if err != nil {
		return DelegationCredential{}, err
	}
	if cred.Depth != depth {
		return DelegationCredential{}, fmt.Errorf("%w: delegation depth %d does not match lineage depth %d", ErrInvalidDelegation, cred.Depth, depth)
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
	return s.loadDelegationByID(ctx, s.db, ownerUserID, delegationID, false)
}

func (s *sqliteStore) RevokeDelegation(ctx context.Context, ownerUserID, delegationID string, revokedAt time.Time) (DelegationCredential, error) {
	now := normalizeTime(revokedAt)
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return DelegationCredential{}, fmt.Errorf("collab: begin revoke delegation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockDelegationOwnerTx(ctx, tx, ownerUserID); err != nil {
		return DelegationCredential{}, err
	}
	cred, err := s.loadDelegationByID(ctx, tx, ownerUserID, delegationID, true)
	if errors.Is(err, ErrNotFound) {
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
			cred, err = s.loadDelegationByID(ctx, tx, ownerUserID, delegationID, true)
			if errors.Is(err, ErrNotFound) {
				return DelegationCredential{}, ErrNotFound
			}
			if err != nil {
				return DelegationCredential{}, err
			}
		}
	}
	if err := s.cascadeRevokeDescendantsTx(ctx, tx, ownerUserID, delegationID, now); err != nil {
		return DelegationCredential{}, err
	}
	if err := tx.Commit(); err != nil {
		return DelegationCredential{}, fmt.Errorf("collab: commit revoke delegation: %w", err)
	}
	return cred, nil
}

type delegationRevocationNode struct {
	id        string
	parentID  string
	revokedAt string
}

func (s *sqliteStore) lockDelegationOwnerTx(ctx context.Context, tx *sql.Tx, ownerUserID string) error {
	if s.dialect != pgutil.DialectPostgres {
		return nil
	}
	rows, err := tx.QueryContext(ctx, s.rebind(`SELECT delegation_id FROM delegation_credentials
		WHERE owner_user_id = ? ORDER BY delegation_id COLLATE "C" FOR UPDATE`), ownerUserID)
	if err != nil {
		return fmt.Errorf("collab: lock delegation owner: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var delegationID string
		if scanErr := rows.Scan(&delegationID); scanErr != nil {
			return fmt.Errorf("collab: scan delegation owner lock: %w", scanErr)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("collab: iterate delegation owner lock: %w", err)
	}
	return nil
}

func (s *sqliteStore) loadDelegationRevocationGraphTx(
	ctx context.Context,
	tx *sql.Tx,
	ownerUserID string,
) (map[string]delegationRevocationNode, map[string][]string, error) {
	query := `SELECT delegation_id, parent_delegation_id, revoked_at FROM delegation_credentials WHERE owner_user_id = ?`
	if s.dialect == pgutil.DialectPostgres {
		query += ` FOR UPDATE`
	}
	rows, err := tx.QueryContext(ctx, s.rebind(query), ownerUserID)
	if err != nil {
		return nil, nil, fmt.Errorf("collab: load delegation descendants: %w", err)
	}
	defer func() { _ = rows.Close() }()
	nodes := make(map[string]delegationRevocationNode)
	children := make(map[string][]string)
	for rows.Next() {
		var node delegationRevocationNode
		if scanErr := rows.Scan(&node.id, &node.parentID, &node.revokedAt); scanErr != nil {
			return nil, nil, fmt.Errorf("collab: scan delegation descendant: %w", scanErr)
		}
		nodes[node.id] = node
		if node.parentID != "" {
			children[node.parentID] = append(children[node.parentID], node.id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("collab: iterate delegation descendants: %w", err)
	}
	return nodes, children, nil
}

func (s *sqliteStore) cascadeRevokeDescendantsTx(
	ctx context.Context,
	tx *sql.Tx,
	ownerUserID, rootID string,
	revokedAt time.Time,
) error {
	nodes, children, err := s.loadDelegationRevocationGraphTx(ctx, tx, ownerUserID)
	if err != nil {
		return err
	}
	seen := map[string]struct{}{rootID: {}}
	queue := append([]string(nil), children[rootID]...)
	activeDescendants := make([]string, 0)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if _, visited := seen[id]; visited {
			continue
		}
		seen[id] = struct{}{}
		if node, exists := nodes[id]; exists && node.revokedAt == "" {
			activeDescendants = append(activeDescendants, id)
		}
		queue = append(queue, children[id]...)
	}
	for _, id := range activeDescendants {
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE delegation_credentials SET revoked_at = ?
			WHERE owner_user_id = ? AND delegation_id = ? AND revoked_at = ''`),
			formatTime(revokedAt), ownerUserID, id); err != nil {
			return fmt.Errorf("collab: cascade revoke delegation %q: %w", id, err)
		}
	}
	return nil
}
