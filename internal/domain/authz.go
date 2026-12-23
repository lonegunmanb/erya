package domain

import (
	"fmt"
	"slices"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
)

func EffectiveAgentMode(cat CatalogState, spaceOrTarget string) (AgentMode, error) {
	target, err := ParseSpaceTarget(spaceOrTarget)
	if err != nil {
		return "", err
	}
	if _, ok := cat.Spaces[target.BasePath]; !ok {
		return "", spaceNotFound(target.BasePath)
	}
	chain, err := AncestorChain(target.BasePath)
	if err != nil {
		return "", err
	}
	mode := AgentModeReadOnly
	for _, path := range chain {
		node, ok := cat.Spaces[path]
		if !ok || node.ExplicitAgentMode == nil {
			continue
		}
		if !node.ExplicitAgentMode.Valid() {
			return "", fmt.Errorf("%w: %q at %q", ErrInvalidAgentMode, *node.ExplicitAgentMode, path)
		}
		mode = *node.ExplicitAgentMode
	}
	return mode, nil
}

func EffectivePermissions(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	spaceOrTarget string,
) (PermissionMask, error) {
	if err := principal.Validate(); err != nil {
		return PermNone, err
	}
	target, err := ParseSpaceTarget(spaceOrTarget)
	if err != nil {
		return PermNone, err
	}
	if _, ok := cat.Spaces[target.BasePath]; !ok {
		return PermNone, spaceNotFound(target.BasePath)
	}
	switch principal.Kind {
	case protocol.PrincipalUser:
		return resolveGrantAlongTree(cat, principal.IdentityID, target.BasePath), nil
	case protocol.PrincipalSystem:
		return PermRead | PermWrite, nil
	case protocol.PrincipalAgent:
		return effectiveAgentPermissions(cat, principal, target.BasePath), nil
	default:
		return PermNone, fmt.Errorf("%w: unknown principal kind", protocol.ErrInvalidPrincipal)
	}
}

func AllowedSearchScope(
	cat CatalogState,
	principal protocol.CallerPrincipal,
) ([]string, []string, error) {
	if err := principal.Validate(); err != nil {
		return nil, nil, err
	}
	paths := sortedSpacePaths(cat)
	readable, err := readableSpaces(cat, principal, paths)
	if err != nil {
		return nil, nil, err
	}
	allowed := minimalReadablePrefixes(paths, readable)
	denied := topmostDeniedPrefixes(paths, readable, allowed)
	return allowed, denied, nil
}

func MatchSearchScope(spacePath string, allowedPrefixes, deniedVaultFencePrefixes []string) bool {
	normalized, err := NormalizeSpacePath(spacePath)
	if err != nil {
		return false
	}
	for _, allowed := range allowedPrefixes {
		if !pathWithinPrefix(allowed, normalized) {
			continue
		}
		if !blockedByDeniedFence(allowed, normalized, deniedVaultFencePrefixes) {
			return true
		}
	}
	return false
}

func CreateSpace(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	spacePath string,
	explicitMode *AgentMode,
	vaultFence bool,
) (CatalogState, error) {
	if err := requireHumanGovernance(actor); err != nil {
		return cat, err
	}
	norm, err := NormalizeSpacePath(spacePath)
	if err != nil {
		return cat, err
	}
	if explicitMode != nil && !explicitMode.Valid() {
		return cat, fmt.Errorf("%w: %q", ErrInvalidAgentMode, *explicitMode)
	}
	existing, exists := cat.Spaces[norm]
	if exists && !existing.Archived {
		return cat, fmt.Errorf("%w: %q", ErrSpaceAlreadyExists, norm)
	}
	if norm == "/" {
		return cat, invalidSpacePath("root space is created only by bootstrap")
	}
	parent := directParentPath(norm)
	if _, ok := cat.Spaces[parent]; !ok {
		return cat, fmt.Errorf("%w: parent %q", ErrSpaceNotFound, parent)
	}
	for _, ancestor := range archiveAncestorChain(parent) {
		if node, ok := cat.Spaces[ancestor]; ok && node.Archived {
			return cat, fmt.Errorf("%w: parent space %q is archived", ErrInvalidInput, ancestor)
		}
	}
	if err := authorizeGovernance(cat, actor, parent); err != nil {
		return cat, err
	}
	next := cat.Clone()
	if exists && existing.Archived {
		archiveRememberSpace(&next, existing)
	}
	node := SpaceNode{
		Path:              norm,
		VaultFence:        vaultFence,
		ExplicitAgentMode: cloneAgentMode(explicitMode),
		UserGrants:        make(map[string]PermissionMask),
	}
	if vaultFence {
		node = grantLocalGovernance(node, actor.IdentityID)
	}
	next.Spaces[norm] = node
	next.Generation++
	return next, nil
}

func SetSpaceAgentMode(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	spacePath string,
	explicitMode *AgentMode,
) (CatalogState, error) {
	if err := requireHumanGovernance(actor); err != nil {
		return cat, err
	}
	norm, err := NormalizeSpacePath(spacePath)
	if err != nil {
		return cat, err
	}
	if explicitMode == nil && norm == "/" {
		return cat, fmt.Errorf("%w: root space requires an explicit mode", ErrInvalidAgentMode)
	}
	if explicitMode != nil && !explicitMode.Valid() {
		return cat, fmt.Errorf("%w: %q", ErrInvalidAgentMode, *explicitMode)
	}
	node, ok := cat.Spaces[norm]
	if !ok {
		return cat, spaceNotFound(norm)
	}
	if err := authorizeGovernance(cat, actor, norm); err != nil {
		return cat, err
	}
	next := cat.Clone()
	node = node.Clone()
	node.ExplicitAgentMode = cloneAgentMode(explicitMode)
	next.Spaces[norm] = node
	next.Generation++
	return next, nil
}

func SetVaultFence(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	spacePath string,
	enabled bool,
) (CatalogState, error) {
	if err := requireHumanGovernance(actor); err != nil {
		return cat, err
	}
	norm, err := NormalizeSpacePath(spacePath)
	if err != nil {
		return cat, err
	}
	if norm == "/" && enabled {
		return cat, invalidSpacePath("root space cannot enable vault fence")
	}
	if _, ok := cat.Spaces[norm]; !ok {
		return cat, spaceNotFound(norm)
	}
	if err := authorizeGovernance(cat, actor, norm); err != nil {
		return cat, err
	}
	next := cat.Clone()
	node := next.Spaces[norm]
	node.VaultFence = enabled
	if enabled {
		node = grantLocalGovernance(node, actor.IdentityID)
	}
	next.Spaces[norm] = node
	next.Generation++
	return next, nil
}

func grantLocalGovernance(node SpaceNode, userID string) SpaceNode {
	node = node.Clone()
	node.UserGrants[userID] |= PermGovern
	return node
}

func GrantPermission(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	spacePath string,
	subjectID string,
	mask PermissionMask,
) (CatalogState, error) {
	if err := requireHumanGovernance(actor); err != nil {
		return cat, err
	}
	norm, err := NormalizeSpacePath(spacePath)
	if err != nil {
		return cat, err
	}
	if _, ok := cat.Spaces[norm]; !ok {
		return cat, spaceNotFound(norm)
	}
	if err := validateGrantSubject(subjectID); err != nil {
		return cat, err
	}
	if err := authorizeGovernance(cat, actor, norm); err != nil {
		return cat, err
	}
	next := cat.Clone()
	node := next.Spaces[norm]
	if node.UserGrants == nil {
		node.UserGrants = make(map[string]PermissionMask)
	}
	node.UserGrants[subjectID] = mask
	next.Spaces[norm] = node
	next.Generation++
	return next, nil
}

func SetAgentCeiling(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	ceiling AgentCeiling,
) (CatalogState, error) {
	if err := requireHumanGovernance(actor); err != nil {
		return cat, err
	}
	if err := validateCeilingAgentID(ceiling.AgentID); err != nil {
		return cat, err
	}
	prefixes, err := validateCeilingPrefixes(ceiling.AllowedPrefixes)
	if err != nil {
		return cat, err
	}
	existingPrefixes := existingCeilingPrefixes(cat, ceiling.AgentID)
	if err := authorizeCeilingUpdate(cat, actor, existingPrefixes, prefixes); err != nil {
		return cat, err
	}
	sanitized := ceiling.Clone()
	sanitized.MaxPerm &^= PermGovern
	sanitized.AllowedPrefixes = prefixes
	next := cat.Clone()
	next.AgentCeilings[sanitized.AgentID] = sanitized
	next.Generation++
	return next, nil
}

func spaceNotFound(path string) error {
	return fmt.Errorf("%w: %q", ErrSpaceNotFound, path)
}

func effectiveAgentPermissions(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	basePath string,
) PermissionMask {
	ceiling, ok := cat.AgentCeilings[principal.IdentityID]
	if !ok || !ceilingCoversPath(ceiling, basePath) {
		return PermNone
	}
	identityID := principal.OnBehalfOfUser
	if identityID == "" {
		identityID = principal.IdentityID
	}
	baseMask := resolveGrantAlongTree(cat, identityID, basePath)
	return (baseMask & ceiling.MaxPerm) &^ PermGovern
}

func ceilingCoversPath(ceiling AgentCeiling, basePath string) bool {
	for _, prefix := range ceiling.AllowedPrefixes {
		if pathWithinPrefix(prefix, basePath) {
			return true
		}
	}
	return false
}

func pathWithinPrefix(prefix, path string) bool {
	normPrefix, err := NormalizeSpacePath(prefix)
	if err != nil {
		return false
	}
	if normPrefix == "/" {
		return true
	}
	return path == normPrefix || strings.HasPrefix(path, normPrefix+"/")
}

func resolveGrantAlongTree(cat CatalogState, identityID, basePath string) PermissionMask {
	chain, err := AncestorChain(basePath)
	if err != nil {
		return PermNone
	}
	mask := PermNone
	for _, path := range chain {
		node, ok := cat.Spaces[path]
		if !ok {
			continue
		}
		if path != "/" && node.VaultFence {
			mask = PermNone
		}
		mask |= node.UserGrants[identityID]
	}
	return mask
}

func sortedSpacePaths(cat CatalogState) []string {
	paths := make([]string, 0, len(cat.Spaces))
	for path := range cat.Spaces {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return paths
}

func readableSpaces(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	paths []string,
) (map[string]bool, error) {
	readable := make(map[string]bool, len(paths))
	for _, path := range paths {
		perm, err := EffectivePermissions(cat, principal, path)
		if err != nil {
			return nil, err
		}
		readable[path] = perm.Has(PermRead) && archiveSpaceVisible(cat, path)
	}
	return readable, nil
}

func minimalReadablePrefixes(paths []string, readable map[string]bool) []string {
	allowed := make([]string, 0)
	for _, path := range paths {
		if !readable[path] {
			continue
		}
		if path == "/" || !readable[directParentPath(path)] {
			allowed = append(allowed, path)
		}
	}
	return allowed
}

func topmostDeniedPrefixes(paths []string, readable map[string]bool, allowed []string) []string {
	denied := make([]string, 0)
	for _, path := range paths {
		if readable[path] || path == "/" || !isUnderAnyAllowed(path, allowed) {
			continue
		}
		if deniedCoversPath(path, allowed, denied) {
			continue
		}
		denied = append(denied, path)
	}
	return denied
}

func deniedCoversPath(path string, allowed, denied []string) bool {
	anchor := deepestAllowedAncestor(path, allowed)
	for _, fence := range denied {
		if !IsStrictAncestor(anchor, fence) {
			continue
		}
		if fence == path || IsStrictAncestor(fence, path) {
			return true
		}
	}
	return false
}

func deepestAllowedAncestor(path string, allowed []string) string {
	best := ""
	for _, candidate := range allowed {
		if !IsStrictAncestor(candidate, path) {
			continue
		}
		if best == "" || IsStrictAncestor(best, candidate) {
			best = candidate
		}
	}
	return best
}

func isUnderAnyAllowed(path string, allowed []string) bool {
	for _, prefix := range allowed {
		if IsStrictAncestor(prefix, path) {
			return true
		}
	}
	return false
}

func blockedByDeniedFence(allowed, spacePath string, denied []string) bool {
	for _, fence := range denied {
		if !pathWithinPrefix(fence, spacePath) {
			continue
		}
		if IsStrictAncestor(allowed, fence) {
			return true
		}
	}
	return false
}

func directParentPath(path string) string {
	if path == "/" {
		return ""
	}
	idx := strings.LastIndex(path, "/")
	if idx <= 0 {
		return "/"
	}
	return path[:idx]
}

func requireHumanGovernance(actor protocol.CallerPrincipal) error {
	if !actor.IsHumanGovernanceAuthorized() {
		return ErrGovernanceHumanOnly
	}
	return nil
}

func authorizeGovernance(cat CatalogState, actor protocol.CallerPrincipal, path string) error {
	perm, err := EffectivePermissions(cat, actor, path)
	if err != nil {
		return err
	}
	if !perm.Has(PermGovern) {
		return fmt.Errorf("%w: %s lacks PermGovern on %q", ErrPermissionDenied, actor.IdentityID, path)
	}
	return nil
}

func validateGrantSubject(subjectID string) error {
	var principal protocol.CallerPrincipal
	switch {
	case strings.HasPrefix(subjectID, "user:"):
		principal = protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: subjectID}
	case strings.HasPrefix(subjectID, "agent:"):
		principal = protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: subjectID}
	default:
		return fmt.Errorf("%w: subject %q must be user:<id> or agent:<id>", protocol.ErrInvalidPrincipal, subjectID)
	}
	return principal.Validate()
}

func validateCeilingAgentID(agentID string) error {
	if !strings.HasPrefix(agentID, "agent:") {
		return fmt.Errorf("%w: agent_id %q must use the agent prefix", protocol.ErrInvalidPrincipal, agentID)
	}
	principal := protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: agentID}
	return principal.Validate()
}

func validateCeilingPrefixes(raw []string) ([]string, error) {
	prefixes := make([]string, 0, len(raw))
	for _, prefix := range raw {
		norm, err := NormalizeSpacePath(prefix)
		if err != nil {
			return nil, err
		}
		prefixes = append(prefixes, norm)
	}
	return prefixes, nil
}

func existingCeilingPrefixes(cat CatalogState, agentID string) []string {
	existing, ok := cat.AgentCeilings[agentID]
	if !ok {
		return nil
	}
	return existing.AllowedPrefixes
}

func authorizeCeilingUpdate(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	existingPrefixes, proposedPrefixes []string,
) error {
	targets := make([]string, 0, len(existingPrefixes)+len(proposedPrefixes))
	for _, prefix := range existingPrefixes {
		norm, err := NormalizeSpacePath(prefix)
		if err != nil {
			return err
		}
		if !slices.Contains(targets, norm) {
			targets = append(targets, norm)
		}
	}
	for _, prefix := range proposedPrefixes {
		if !slices.Contains(targets, prefix) {
			targets = append(targets, prefix)
		}
	}
	if !actorGovernsCeilingTargets(cat, actor, targets) {
		return fmt.Errorf("%w: actor %s lacks PermGovern on ceiling targets", ErrPermissionDenied, actor.IdentityID)
	}
	return nil
}

func actorGovernsCeilingTargets(cat CatalogState, actor protocol.CallerPrincipal, prefixes []string) bool {
	if perm, err := EffectivePermissions(cat, actor, "/"); err == nil && perm.Has(PermGovern) {
		return true
	}
	if len(prefixes) == 0 {
		return false
	}
	for _, prefix := range prefixes {
		perm, err := EffectivePermissions(cat, actor, prefix)
		if err != nil || !perm.Has(PermGovern) {
			return false
		}
	}
	return true
}
