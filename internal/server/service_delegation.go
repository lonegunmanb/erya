package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

// DefaultMaxServiceDelegationTTL is the default lifetime cap for root
// delegations minted by a trusted service principal.
const DefaultMaxServiceDelegationTTL = 15 * time.Minute

// DefaultServiceDelegationScopeCeiling returns the default scopes a trusted
// service principal may mint. wiki:publish is intentionally excluded.
func DefaultServiceDelegationScopeCeiling() []collab.DelegationScope {
	return []collab.DelegationScope{
		collab.DelegationScopeEventsPoll,
		collab.DelegationScopeObservationWrite,
		collab.DelegationScopeDraftRead,
		collab.DelegationScopeDraftWrite,
	}
}

// NormalizeTrustedServicePrincipals validates and normalizes configured
// service-principal identities. Bare names are treated as agent identities.
func NormalizeTrustedServicePrincipals(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, entry := range raw {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		if !strings.Contains(trimmed, ":") {
			trimmed = "agent:" + trimmed
		}
		principal := protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: trimmed}
		if err := principal.Validate(); err != nil {
			return nil, fmt.Errorf("server: invalid trusted service principal %q", entry)
		}
		if _, duplicate := seen[trimmed]; duplicate {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out, nil
}

type serviceDelegationConfig struct {
	trustedPrincipals map[string]struct{}
	maxTTL            time.Duration
	scopeCeiling      map[collab.DelegationScope]struct{}
	auditLogger       *slog.Logger
}

func resolveServiceDelegationConfig(opts Options) (serviceDelegationConfig, error) {
	cfg := serviceDelegationConfig{
		trustedPrincipals: make(map[string]struct{}),
		maxTTL:            opts.MaxServiceDelegationTTL,
		scopeCeiling:      make(map[collab.DelegationScope]struct{}),
		auditLogger:       opts.AuditLogger,
	}
	if cfg.maxTTL <= 0 {
		cfg.maxTTL = DefaultMaxServiceDelegationTTL
	}
	principals, err := NormalizeTrustedServicePrincipals(opts.TrustedServicePrincipals)
	if err != nil {
		return serviceDelegationConfig{}, err
	}
	for _, principal := range principals {
		cfg.trustedPrincipals[principal] = struct{}{}
	}
	scopes := opts.ServiceDelegationScopeCeiling
	if len(scopes) == 0 {
		scopes = DefaultServiceDelegationScopeCeiling()
	}
	for _, scope := range scopes {
		if !scope.Valid() {
			return serviceDelegationConfig{}, fmt.Errorf("server: invalid service delegation scope %q", scope)
		}
		cfg.scopeCeiling[scope] = struct{}{}
	}
	return cfg, nil
}

func (c serviceDelegationConfig) isTrustedServicePrincipal(identityID string) bool {
	_, ok := c.trustedPrincipals[strings.TrimSpace(identityID)]
	return ok
}

func (c serviceDelegationConfig) validateRequestedScopes(
	scopes []collab.DelegationScope,
) (invalid []collab.DelegationScope, denied []collab.DelegationScope) {
	for _, scope := range scopes {
		if !scope.Valid() {
			invalid = append(invalid, scope)
			continue
		}
		if _, allowed := c.scopeCeiling[scope]; !allowed {
			denied = append(denied, scope)
		}
	}
	return invalid, denied
}

// DelegationAuditEvent is the structured record emitted for every
// service-minted or derived delegation.
type DelegationAuditEvent struct {
	Event              string                   `json:"event"`
	Minter             string                   `json:"minter"`
	OwnerUserID        string                   `json:"owner_user_id"`
	AgentID            string                   `json:"agent_id"`
	ParentDelegationID string                   `json:"parent_delegation_id"`
	Scopes             []string                 `json:"scopes"`
	ReadSpacePrefixes  []string                 `json:"read_space_prefixes"`
	WriteSpacePrefixes []string                 `json:"write_space_prefixes"`
	TTL                string                   `json:"ttl"`
	TTLSeconds         int64                    `json:"ttl_seconds"`
	DelegationID       string                   `json:"delegation_id,omitempty"`
	RawScopes          []collab.DelegationScope `json:"-"`
}

func newDelegationAuditEvent(
	event, minter string,
	issued collab.IssuedDelegation,
	now time.Time,
) DelegationAuditEvent {
	cred := issued.Credential
	ttl := cred.ExpiresAt.Sub(now)
	if ttl < 0 {
		ttl = 0
	}
	scopeStrings := make([]string, 0, len(cred.Scopes))
	for _, scope := range cred.Scopes {
		scopeStrings = append(scopeStrings, string(scope))
	}
	readPrefixes := append([]string{}, cred.ReadSpacePrefixes...)
	writePrefixes := append([]string{}, cred.WriteSpacePrefixes...)
	return DelegationAuditEvent{
		Event:              event,
		Minter:             minter,
		OwnerUserID:        cred.OwnerUserID,
		AgentID:            cred.AgentID,
		ParentDelegationID: cred.ParentDelegationID,
		Scopes:             scopeStrings,
		ReadSpacePrefixes:  readPrefixes,
		WriteSpacePrefixes: writePrefixes,
		TTL:                ttl.String(),
		TTLSeconds:         int64(ttl / time.Second),
		DelegationID:       cred.DelegationID,
		RawScopes:          append([]collab.DelegationScope{}, cred.Scopes...),
	}
}

func (h *draftAuthzHandlers) logDelegationAudit(event DelegationAuditEvent) {
	logger := h.serviceDelegation.auditLogger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("delegation.minted",
		slog.String("event", event.Event),
		slog.String("minter", event.Minter),
		slog.String("owner_user_id", event.OwnerUserID),
		slog.String("agent_id", event.AgentID),
		slog.String("parent_delegation_id", event.ParentDelegationID),
		slog.Any("scopes", event.Scopes),
		slog.Any("read_space_prefixes", event.ReadSpacePrefixes),
		slog.Any("write_space_prefixes", event.WriteSpacePrefixes),
		slog.String("ttl", event.TTL),
		slog.Int64("ttl_seconds", event.TTLSeconds),
		slog.String("delegation_id", event.DelegationID),
	)
}

func resolveServiceDelegationExpiry(
	now time.Time,
	ttlSeconds int64,
	explicit *time.Time,
	maxTTL time.Duration,
) (time.Time, error) {
	if maxTTL <= 0 {
		maxTTL = DefaultMaxServiceDelegationTTL
	}
	maxExpiry := now.Add(maxTTL)
	if explicit != nil {
		expiresAt := explicit.UTC()
		if !expiresAt.After(now) {
			return time.Time{}, errors.New("expires_at must be in the future")
		}
		if expiresAt.After(maxExpiry) {
			return time.Time{}, errors.New("expires_at exceeds max service delegation ttl")
		}
		return expiresAt, nil
	}
	if ttlSeconds < 0 {
		return time.Time{}, errors.New("ttl_seconds must be positive")
	}
	if ttlSeconds == 0 {
		return maxExpiry, nil
	}
	if ttlSeconds > int64(maxTTL/time.Second) {
		return time.Time{}, errors.New("ttl_seconds exceeds max service delegation ttl")
	}
	return now.Add(time.Duration(ttlSeconds) * time.Second), nil
}

func resolveDerivedDelegationExpiry(
	now time.Time,
	ttlSeconds int64,
	explicit *time.Time,
	parentExpiresAt time.Time,
) (time.Time, error) {
	if explicit != nil {
		expiresAt := explicit.UTC()
		if !expiresAt.After(now) {
			return time.Time{}, errors.New("expires_at must be in the future")
		}
		if expiresAt.After(parentExpiresAt) {
			return time.Time{}, errors.New("expires_at exceeds parent delegation expiry")
		}
		return expiresAt, nil
	}
	if ttlSeconds < 0 {
		return time.Time{}, errors.New("ttl_seconds must be positive")
	}
	remaining := parentExpiresAt.Sub(now)
	if remaining <= 0 {
		return time.Time{}, errors.New("parent delegation has expired")
	}
	if ttlSeconds == 0 {
		if remaining < defaultDelegationTTL {
			return parentExpiresAt, nil
		}
		return now.Add(defaultDelegationTTL), nil
	}
	if ttlSeconds > math.MaxInt64/int64(time.Second) {
		return time.Time{}, errors.New("ttl_seconds exceeds parent delegation expiry")
	}
	duration := time.Duration(ttlSeconds) * time.Second
	if duration > remaining {
		return time.Time{}, errors.New("ttl_seconds exceeds parent delegation expiry")
	}
	return now.Add(duration), nil
}

func normalizeServiceDelegationPrefix(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if trimmed != "/" {
		trimmed = strings.TrimRight(trimmed, "/")
		if trimmed == "" {
			trimmed = "/"
		}
	}
	norm, err := domain.NormalizeSpacePath(trimmed)
	if err != nil {
		return "", false
	}
	return norm, true
}

func serviceDelegationScopeClasses(
	scopes []collab.DelegationScope,
) (needsRead, needsWrite, needsPublish bool) {
	for _, scope := range scopes {
		switch scope {
		case collab.DelegationScopeDraftRead, collab.DelegationScopeEventsPoll:
			needsRead = true
		case collab.DelegationScopeDraftWrite, collab.DelegationScopeObservationWrite:
			needsWrite = true
		case collab.DelegationScopeWikiPublish:
			needsWrite = true
			needsPublish = true
		}
	}
	return needsRead, needsWrite, needsPublish
}

func effectiveHumanPermissionForPrefix(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	prefix string,
) domain.PermissionMask {
	norm, ok := normalizeServiceDelegationPrefix(prefix)
	if !ok {
		return domain.PermNone
	}
	candidate := norm
	for {
		if _, exists := cat.Spaces[candidate]; exists {
			mask, err := domain.EffectivePermissions(cat, principal, candidate)
			if err != nil {
				return domain.PermNone
			}
			return mask
		}
		if candidate == "/" {
			return domain.PermNone
		}
		idx := strings.LastIndex(candidate, "/")
		if idx <= 0 {
			candidate = "/"
			continue
		}
		candidate = candidate[:idx]
	}
}

var errServiceDelegationHumanPermission = errors.New("server: service delegation exceeds on_behalf_of_user permissions")

type serviceDelegationPrefixCheck struct {
	prefix  string
	write   bool
	publish bool
}

func serviceDelegationHumanChecks(
	cat domain.CatalogState,
	req DelegationCreateReq,
	draft *collab.UserDraft,
) ([]serviceDelegationPrefixCheck, error) {
	needsRead, needsWrite, needsPublish := serviceDelegationScopeClasses(req.Scopes)
	checks := make([]serviceDelegationPrefixCheck, 0, len(req.ReadSpacePrefixes)+len(req.WriteSpacePrefixes)+2)
	for _, raw := range req.ReadSpacePrefixes {
		norm, ok := normalizeServiceDelegationPrefix(raw)
		if !ok {
			return nil, errServiceDelegationHumanPermission
		}
		checks = append(checks, serviceDelegationPrefixCheck{prefix: norm})
	}
	for _, raw := range req.WriteSpacePrefixes {
		norm, ok := normalizeServiceDelegationPrefix(raw)
		if !ok {
			return nil, errServiceDelegationHumanPermission
		}
		checks = append(checks, serviceDelegationPrefixCheck{prefix: norm, write: true, publish: needsPublish})
	}
	if req.ReadSpacePrefixes == nil && req.WriteSpacePrefixes == nil && strings.TrimSpace(req.SpacePrefix) != "" {
		norm, ok := normalizeServiceDelegationPrefix(req.SpacePrefix)
		if !ok {
			return nil, errServiceDelegationHumanPermission
		}
		if needsRead {
			checks = append(checks, serviceDelegationPrefixCheck{prefix: norm})
		}
		if needsWrite {
			checks = append(checks, serviceDelegationPrefixCheck{prefix: norm, write: true, publish: needsPublish})
		}
	}
	if draft != nil {
		meta, ok := wikiLiveMeta(cat, draft.EntityID)
		if !ok {
			return nil, errServiceDelegationHumanPermission
		}
		if needsRead {
			checks = append(checks, serviceDelegationPrefixCheck{prefix: meta.OwnerSpacePath})
		}
		if needsWrite {
			checks = append(checks, serviceDelegationPrefixCheck{prefix: meta.OwnerSpacePath, write: true, publish: needsPublish})
		}
	}
	return checks, nil
}

func serviceDelegationPermissionSatisfied(
	mask domain.PermissionMask,
	check serviceDelegationPrefixCheck,
) bool {
	if !check.write {
		return mask.Has(domain.PermRead)
	}
	if check.publish {
		return mask.Has(domain.PermWrite) || mask.Has(domain.PermGovern)
	}
	return mask.Has(domain.PermWrite)
}

func serviceDelegationHumanPrefixAllowed(
	cat domain.CatalogState,
	owner protocol.CallerPrincipal,
	check serviceDelegationPrefixCheck,
) bool {
	if !serviceDelegationPermissionSatisfied(
		effectiveHumanPermissionForPrefix(cat, owner, check.prefix),
		check,
	) {
		return false
	}
	norm, ok := normalizeServiceDelegationPrefix(check.prefix)
	if !ok {
		return false
	}
	for path := range cat.Spaces {
		if !spacePathWithinPrefix(norm, path) {
			continue
		}
		mask, err := domain.EffectivePermissions(cat, owner, path)
		if err != nil || !serviceDelegationPermissionSatisfied(mask, check) {
			return false
		}
	}
	return true
}

func (h *draftAuthzHandlers) authorizeServiceDelegationForHuman(
	ctx context.Context,
	ownerUserID string,
	req DelegationCreateReq,
	draft *collab.UserDraft,
) error {
	owner := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: ownerUserID}
	if err := owner.Validate(); err != nil {
		return errServiceDelegationHumanPermission
	}
	if h.client == nil {
		return errors.New("server: catalog client unavailable")
	}
	snap, err := h.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &owner})
	if err != nil || snap == nil {
		return errors.New("server: catalog snapshot unavailable")
	}
	cat := snap.Catalog
	checks, err := serviceDelegationHumanChecks(cat, req, draft)
	if err != nil {
		return err
	}
	for _, check := range checks {
		if !serviceDelegationHumanPrefixAllowed(cat, owner, check) {
			return errServiceDelegationHumanPermission
		}
	}
	return nil
}
