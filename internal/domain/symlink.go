package domain

import (
	"fmt"
	"slices"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type SymlinkMode string

const (
	SymlinkRO SymlinkMode = "RO"
	SymlinkRW SymlinkMode = "RW"
)

type SymlinkDef struct {
	LinkID            string      `json:"link_id"`
	ViaSpacePath      string      `json:"via_space_path"`
	HostSpacePath     string      `json:"host_space_path"`
	EntityID          string      `json:"entity_id"`
	Mode              SymlinkMode `json:"mode"`
	AllowedPredicates []string    `json:"allowed_predicates,omitempty"`
	Epoch             uint64      `json:"epoch"`
	Active            bool        `json:"active"`
	ApprovedByUser    string      `json:"approved_by_user"`
}

func cloneSymlinkDef(def SymlinkDef) SymlinkDef {
	def.AllowedPredicates = slices.Clone(def.AllowedPredicates)
	return def
}

func RegisterSymlink(cat CatalogState, approver protocol.CallerPrincipal, def SymlinkDef) (CatalogState, error) {
	if !approver.IsHumanGovernanceAuthorized() {
		return cat, ErrGovernanceHumanOnly
	}
	norm, err := normalizeSymlinkDef(def)
	if err != nil {
		return cat, err
	}
	if err := validateSymlinkExistence(cat, norm); err != nil {
		return cat, err
	}
	if err := authorizeSymlinkGovernance(cat, approver, norm.HostSpacePath, norm.ViaSpacePath); err != nil {
		return cat, err
	}
	if err := rejectChainedSymlink(cat, norm); err != nil {
		return cat, err
	}
	next := cat.Clone()
	stored := cloneSymlinkDef(norm)
	stored.ApprovedByUser = approver.IdentityID
	stored.Active = true
	if stored.Epoch == 0 {
		stored.Epoch = 1
	}
	next.Symlinks[stored.LinkID] = stored
	return next, nil
}

func normalizeSymlinkDef(def SymlinkDef) (SymlinkDef, error) {
	if evidenceIsBlank(def.LinkID) || evidenceIsBlank(def.EntityID) || !validSymlinkMode(def.Mode) {
		return def, fmt.Errorf("%w: missing or malformed field", ErrInvalidSymlink)
	}
	via, err := NormalizeSpacePath(def.ViaSpacePath)
	if err != nil {
		return def, fmt.Errorf("%w: invalid via space: %w", ErrInvalidSymlink, err)
	}
	host, err := NormalizeSpacePath(def.HostSpacePath)
	if err != nil {
		return def, fmt.Errorf("%w: invalid host space: %w", ErrInvalidSymlink, err)
	}
	if via == host || IsStrictAncestor(via, host) || IsStrictAncestor(host, via) {
		return def, fmt.Errorf("%w: host and via must not be equal or ancestor-related", ErrInvalidSymlink)
	}
	for _, predicate := range def.AllowedPredicates {
		if evidenceIsBlank(predicate) {
			return def, fmt.Errorf("%w: blank allowed predicate", ErrInvalidSymlink)
		}
	}
	def.ViaSpacePath = via
	def.HostSpacePath = host
	def.AllowedPredicates = slices.Clone(def.AllowedPredicates)
	return def, nil
}

func validSymlinkMode(mode SymlinkMode) bool {
	return mode == SymlinkRO || mode == SymlinkRW
}

func validateSymlinkExistence(cat CatalogState, def SymlinkDef) error {
	if _, ok := cat.Spaces[def.ViaSpacePath]; !ok {
		return spaceNotFound(def.ViaSpacePath)
	}
	if _, ok := cat.Spaces[def.HostSpacePath]; !ok {
		return spaceNotFound(def.HostSpacePath)
	}
	if _, exists := cat.Symlinks[def.LinkID]; exists {
		return fmt.Errorf("%w: duplicate link_id %q", ErrInvalidSymlink, def.LinkID)
	}
	return nil
}

func authorizeSymlinkGovernance(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	paths ...string,
) error {
	for _, path := range paths {
		perm, err := EffectivePermissions(cat, actor, path)
		if err != nil {
			return err
		}
		if !perm.Has(PermGovern) {
			return fmt.Errorf("%w: %s lacks PermGovern on %q", ErrPermissionDenied, actor.IdentityID, path)
		}
	}
	return nil
}

func rejectChainedSymlink(cat CatalogState, def SymlinkDef) error {
	for _, id := range sortedSymlinkIDs(cat.Symlinks) {
		link := cat.Symlinks[id]
		if !link.Active || link.EntityID != def.EntityID {
			continue
		}
		if link.ViaSpacePath == def.HostSpacePath || link.HostSpacePath == def.ViaSpacePath {
			return fmt.Errorf("%w: link %q would chain entity %q", ErrInvalidSymlink, id, def.EntityID)
		}
		if link.ViaSpacePath == def.ViaSpacePath {
			return fmt.Errorf("%w: link %q already mounts entity %q at %q", ErrInvalidSymlink, id, def.EntityID, def.ViaSpacePath)
		}
		if link.HostSpacePath != def.HostSpacePath {
			return fmt.Errorf("%w: link %q gives entity %q a competing host %q", ErrInvalidSymlink, id, def.EntityID, def.HostSpacePath)
		}
	}
	return nil
}

func RedirectSymlinksAfterHoist(
	cat CatalogState,
	oldHostPath, newAncestorHostPath, oldEntityID, newAnchorID string,
) CatalogState {
	next := cat.Clone()
	oldHost := normalizeSpaceIfValid(oldHostPath)
	newHost := normalizeSpaceIfValid(newAncestorHostPath)
	for _, id := range sortedSymlinkIDs(next.Symlinks) {
		link := next.Symlinks[id]
		if !link.Active || link.HostSpacePath != oldHost || link.EntityID != oldEntityID {
			continue
		}
		updated := cloneSymlinkDef(link)
		updated.Epoch++
		if newHost == link.ViaSpacePath || IsStrictAncestor(newHost, link.ViaSpacePath) {
			updated.Active = false
		} else {
			updated.HostSpacePath = newHost
			updated.EntityID = newAnchorID
		}
		next.Symlinks[id] = updated
	}
	return next
}

func ResolveWriteThroughTarget(
	cat CatalogState,
	viaSpacePath, linkID string,
	expectedEpoch uint64,
	caller protocol.CallerPrincipal,
) (SymlinkDef, error) {
	via, err := NormalizeSpacePath(viaSpacePath)
	if err != nil {
		return SymlinkDef{}, err
	}
	link, ok := cat.Symlinks[linkID]
	if !ok {
		if !symlinkSpaceObservable(cat, caller, via) {
			return SymlinkDef{}, fmt.Errorf("%w: link %q is not observable", ErrPermissionDenied, linkID)
		}
		return SymlinkDef{}, fmt.Errorf("%w: link %q not found", ErrInvalidSymlink, linkID)
	}
	if !symlinkEndpointObservable(cat, caller, link) {
		return SymlinkDef{}, fmt.Errorf("%w: link %q is not observable", ErrPermissionDenied, linkID)
	}
	if link.ViaSpacePath != via {
		return SymlinkDef{}, fmt.Errorf("%w: link %q is not mounted at %q", ErrInvalidSymlink, linkID, via)
	}
	if !link.Active {
		return SymlinkDef{}, fmt.Errorf("%w: link %q is inactive", ErrStaleSymlinkEpoch, linkID)
	}
	if err := validateWriteThroughLink(link); err != nil {
		return SymlinkDef{}, err
	}
	if link.Epoch != expectedEpoch {
		return SymlinkDef{}, fmt.Errorf("%w: link %q epoch %d != %d", ErrStaleSymlinkEpoch, linkID, link.Epoch, expectedEpoch)
	}
	if err := authorizeWriteThroughCaller(cat, caller, link); err != nil {
		return SymlinkDef{}, err
	}
	return cloneSymlinkDef(link), nil
}

func symlinkEndpointObservable(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	link SymlinkDef,
) bool {
	return symlinkSpaceObservable(cat, caller, link.HostSpacePath) &&
		symlinkSpaceObservable(cat, caller, link.ViaSpacePath)
}

func symlinkSpaceObservable(cat CatalogState, caller protocol.CallerPrincipal, path string) bool {
	perm, err := EffectivePermissions(cat, caller, path)
	return err == nil && (perm.Has(PermRead) || perm.Has(PermGovern))
}

func validateWriteThroughLink(link SymlinkDef) error {
	switch link.Mode {
	case SymlinkRO:
		return fmt.Errorf("%w: link %q", ErrSymlinkReadOnly, link.LinkID)
	case SymlinkRW:
		return nil
	default:
		return fmt.Errorf("%w: unknown mode %q", ErrInvalidSymlink, link.Mode)
	}
}

func authorizeWriteThroughCaller(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	link SymlinkDef,
) error {
	for _, path := range []string{link.HostSpacePath, link.ViaSpacePath} {
		perm, err := EffectivePermissions(cat, caller, path)
		if err != nil {
			return err
		}
		if !perm.Has(PermWrite) {
			return fmt.Errorf("%w: %s lacks PermWrite on %q", ErrPermissionDenied, caller.IdentityID, path)
		}
	}
	if caller.Kind != protocol.PrincipalAgent {
		return nil
	}
	mode, err := EffectiveAgentMode(cat, link.ViaSpacePath)
	if err != nil {
		return err
	}
	if mode == AgentModeReadOnly {
		return fmt.Errorf("%w: via %q", ErrAgentModeReadOnly, link.ViaSpacePath)
	}
	return nil
}

func BuildSymlinkProjection(
	hostOnto EffectiveOntology,
	host SpaceState,
	link SymlinkDef,
) ([]BaselineFact, error) {
	if !link.Active {
		return nil, fmt.Errorf("%w: link %q is inactive", ErrStaleSymlinkEpoch, link.LinkID)
	}
	snap, err := EvaluateSpace(hostOnto, EffectiveBaselineFacts(host), host.Ledger, EvalOptions{})
	if err != nil {
		return nil, err
	}
	var out []BaselineFact
	for _, fact := range snap.OrderedFacts {
		if fact.Status != StatusSupported || !slices.Contains(fact.Args, link.EntityID) {
			continue
		}
		if !symlinkPredicateAllowed(hostOnto, link, fact) {
			continue
		}
		projected := BaselineFact{
			Predicate:   fact.Predicate,
			Args:        slices.Clone(fact.Args),
			RootObsIDs:  slices.Clone(fact.SupportingRootObsIDs),
			OriginSpace: host.SpacePath,
		}
		out = append(out, withBaselineRoleMetadata(hostOnto, projected))
	}
	return out, nil
}

func symlinkPredicateAllowed(
	hostOnto EffectiveOntology,
	link SymlinkDef,
	fact GroundedFact,
) bool {
	term, ok := findOntologyTerm(hostOnto, fact.Predicate)
	public := ok && term.PublicBaseline
	if len(link.AllowedPredicates) == 0 {
		return public
	}
	if !slices.Contains(link.AllowedPredicates, fact.Predicate) {
		return false
	}
	if public {
		return true
	}
	return symlinkProjectionPermitsFact(hostOnto, link, fact)
}

func symlinkProjectionPermitsFact(
	onto EffectiveOntology,
	link SymlinkDef,
	fact GroundedFact,
) bool {
	decision, err := EvaluateAccessRequest(onto, "", AccessRequest{
		Question: "build symlink projection",
		Purpose:  "symlink_projection",
		Options: []AccessOption{{
			OptionID:          "projection",
			Purpose:           "symlink_projection",
			Sensitivity:       symlinkFactSensitivity(link, fact),
			SufficientForGoal: true,
		}},
	})
	return err == nil && decision.Permitted
}

func symlinkFactSensitivity(link SymlinkDef, fact GroundedFact) SensitivityTier {
	tier := SensitivityAnonymousBool
	for _, arg := range fact.Args {
		if arg == link.EntityID || isValidScopedMentionID(arg) {
			tier = SensitivityNamedIdentity
			break
		}
	}
	if tier < SensitivityRedactedMeta && len(fact.SupportingRootObsIDs) > 0 {
		tier = SensitivityRedactedMeta
	}
	return tier
}

func ApplySymlinkProjection(via SpaceState, linkID string, facts []BaselineFact) SpaceState {
	next := via.Clone()
	next.Adjacency = AdjacencyIndex{}
	if len(facts) == 0 {
		delete(next.SymlinkProjections, linkID)
		return next
	}
	next.SymlinkProjections[linkID] = cloneBaselineFacts(facts)
	return next
}

func UnlinkSymlink(
	cat CatalogState,
	viaOnto EffectiveOntology,
	via SpaceState,
	actor protocol.CallerPrincipal,
	linkID string,
) (CatalogState, SpaceState, []string, error) {
	if !actor.IsHumanGovernanceAuthorized() {
		return cat, via, nil, ErrGovernanceHumanOnly
	}
	link, ok := cat.Symlinks[linkID]
	if !ok {
		return cat, via, nil, fmt.Errorf("%w: link %q not found", ErrInvalidSymlink, linkID)
	}
	if err := authorizeUnlinkActor(cat, actor, link); err != nil {
		return cat, via, nil, err
	}
	nextCat := cat.Clone()
	updated := cloneSymlinkDef(nextCat.Symlinks[linkID])
	updated.Active = false
	updated.Epoch++
	nextCat.Symlinks[linkID] = updated
	nextVia := via.Clone()
	delete(nextVia.SymlinkProjections, linkID)
	snap, err := EvaluateSpace(viaOnto, EffectiveBaselineFacts(nextVia), nextVia.Ledger, EvalOptions{})
	if err != nil {
		return cat, via, nil, err
	}
	inquiries, receipts, flagged, _, _ := ReconcileInquiriesAndReceipts(
		nextVia.Ledger, snap, nextVia.Inquiries, nextVia.Receipts,
	)
	nextVia.Inquiries = inquiries
	nextVia.Receipts = receipts
	slices.Sort(flagged)
	nextVia.Adjacency = RebuildSpaceAdjacency(viaOnto, nextVia)
	nextCat = SyncCatalogFootprint(nextCat, nextVia)
	return nextCat, nextVia, flagged, nil
}

func authorizeUnlinkActor(cat CatalogState, actor protocol.CallerPrincipal, link SymlinkDef) error {
	for _, path := range []string{link.HostSpacePath, link.ViaSpacePath} {
		perm, err := EffectivePermissions(cat, actor, path)
		if err != nil {
			continue
		}
		if perm.Has(PermGovern) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s lacks PermGovern on host or via of link %q", ErrPermissionDenied, actor.IdentityID, link.LinkID)
}

func sortedSymlinkIDs(symlinks map[string]SymlinkDef) []string {
	ids := make([]string, 0, len(symlinks))
	for id := range symlinks {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func normalizeSpaceIfValid(raw string) string {
	norm, err := NormalizeSpacePath(raw)
	if err != nil {
		return raw
	}
	return norm
}
