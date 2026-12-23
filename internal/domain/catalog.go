package domain

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type AgentMode string

const (
	AgentModeReadOnly       AgentMode = "READ_ONLY"
	AgentModeReviewRequired AgentMode = "REVIEW_REQUIRED"
	AgentModeAutopilot      AgentMode = "AUTOPILOT"
)

func (m AgentMode) Valid() bool {
	switch m {
	case AgentModeReadOnly, AgentModeReviewRequired, AgentModeAutopilot:
		return true
	default:
		return false
	}
}

type PermissionMask uint8

const (
	PermNone   PermissionMask = 0
	PermRead   PermissionMask = 1 << 0
	PermWrite  PermissionMask = 1 << 1
	PermGovern PermissionMask = 1 << 2
	PermAll    PermissionMask = PermRead | PermWrite | PermGovern
)

func (p PermissionMask) Has(req PermissionMask) bool { return p&req == req }

type SpaceNode struct {
	Path                    string                    `json:"path"`
	VaultFence              bool                      `json:"vault_fence,omitempty"`
	ExplicitAgentMode       *AgentMode                `json:"explicit_agent_mode,omitempty"`
	UserGrants              map[string]PermissionMask `json:"user_grants,omitempty"`
	PackageVisibility       Visibility                `json:"package_visibility,omitempty"`
	DefaultObjectVisibility Visibility                `json:"default_object_visibility,omitempty"`
	Imports                 []PackageImport           `json:"imports,omitempty"`
	Archived                bool                      `json:"archived,omitempty"`
	ArchivedAtSeq           uint64                    `json:"archived_at_seq,omitempty"`
	ArchivedBy              string                    `json:"archived_by,omitempty"`
	ArchiveBatchID          string                    `json:"archive_batch_id,omitempty"`
	ArchiveMode             string                    `json:"archive_mode,omitempty"`
}

func (n SpaceNode) Clone() SpaceNode {
	return SpaceNode{
		Path:                    n.Path,
		VaultFence:              n.VaultFence,
		ExplicitAgentMode:       cloneAgentMode(n.ExplicitAgentMode),
		UserGrants:              cloneUserGrants(n.UserGrants),
		PackageVisibility:       n.PackageVisibility,
		DefaultObjectVisibility: n.DefaultObjectVisibility,
		Imports:                 clonePackageImports(n.Imports),
		Archived:                n.Archived,
		ArchivedAtSeq:           n.ArchivedAtSeq,
		ArchivedBy:              n.ArchivedBy,
		ArchiveBatchID:          n.ArchiveBatchID,
		ArchiveMode:             n.ArchiveMode,
	}
}

func cloneUserGrants(grants map[string]PermissionMask) map[string]PermissionMask {
	if grants == nil {
		return make(map[string]PermissionMask)
	}
	return maps.Clone(grants)
}

func cloneAgentMode(mode *AgentMode) *AgentMode {
	if mode == nil {
		return nil
	}
	copied := *mode
	return &copied
}

type AgentCeiling struct {
	AgentID         string         `json:"agent_id"`
	MaxPerm         PermissionMask `json:"max_perm"`
	AllowedPrefixes []string       `json:"allowed_prefixes,omitempty"`
}

func (a AgentCeiling) Clone() AgentCeiling {
	return AgentCeiling{
		AgentID:         a.AgentID,
		MaxPerm:         a.MaxPerm,
		AllowedPrefixes: slices.Clone(a.AllowedPrefixes),
	}
}

// catalogStateCodec keeps the persistent catalog fields generic so the codec's
// pointer-receiver UnmarshalJSON remains a pure JSON transport detail rather
// than a mutable domain service receiver.
type catalogStateCodec[
	SpacesT any,
	ArchivedSpacesT any,
	CeilingsT any,
	FootprintsT any,
	RegistryT any,
	LinksT any,
	FactsT any,
	IncidentT any,
	EvidenceT any,
] struct {
	// Generation is bumped by every domain catalog mutator and mixed into CatalogEpoch.
	// CatalogEpoch also hashes touched catalog state as a fallback for callers that
	// construct or clone catalog snapshots without bumping Generation.
	Generation uint64  `json:"generation,omitempty"`
	Spaces     SpacesT `json:"spaces"`
	// ArchivedSpaces retains archived space records displaced by path reuse so
	// the archive bin, archived entities, and original ACLs stay addressable.
	ArchivedSpaces   ArchivedSpacesT `json:"archived_spaces,omitempty"`
	AgentCeilings    CeilingsT       `json:"agent_ceilings,omitempty"`
	EntityFootprints FootprintsT     `json:"entity_footprints,omitempty"`
	EntityRegistry   RegistryT       `json:"entity_registry,omitempty"`
	PeerLinks        LinksT          `json:"peer_links,omitempty"`
	EntityFactIndex  FactsT          `json:"entity_fact_index,omitempty"`
	// peerIncident indexes link IDs by endpoint entity so preview lookups never
	// scan the full PeerLinks map. It is derived and rebuilt on Clone/mutation.
	peerIncident IncidentT
	// evidenceIndex maps origin space + claim ID to entity IDs whose fact
	// locators reference that claim. It is derived and rebuilt on Clone/decode.
	evidenceIndex EvidenceT
}

// UnmarshalJSON rebuilds the derived endpoint and evidence indexes after
// snapshot decoding so previews and scoped reads stay bounded without scanning.
func (c *catalogStateCodec[
	SpacesT, ArchivedSpacesT, CeilingsT, FootprintsT, RegistryT, LinksT, FactsT, IncidentT, EvidenceT,
]) UnmarshalJSON(data []byte) error {
	type codecAlias catalogStateCodec[
		SpacesT, ArchivedSpacesT, CeilingsT, FootprintsT, RegistryT, LinksT, FactsT, IncidentT, EvidenceT,
	]
	var decoded codecAlias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	dst := c
	*dst = catalogStateCodec[
		SpacesT, ArchivedSpacesT, CeilingsT, FootprintsT, RegistryT, LinksT, FactsT, IncidentT, EvidenceT,
	](decoded)
	if links, ok := any(dst.PeerLinks).(map[string]PeerLink); ok {
		if incident, ok := any(peerLinkIncidentIndex(links)).(IncidentT); ok {
			dst.peerIncident = incident
		}
	}
	if footprints, ok := any(dst.EntityFootprints).(map[string][]FootprintEntry); ok {
		if normalized, ok := any(normalizeFootprintMap(footprints)).(FootprintsT); ok {
			dst.EntityFootprints = normalized
		}
	}
	if facts, ok := any(dst.EntityFactIndex).(map[string][]FactLocator); ok {
		if evidence, ok := any(buildEvidenceEntityIndex(facts)).(EvidenceT); ok {
			dst.evidenceIndex = evidence
		}
	}
	return nil
}

type CatalogState struct {
	catalogStateCodec[
		map[string]SpaceNode,
		[]SpaceNode,
		map[string]AgentCeiling,
		map[string][]FootprintEntry,
		map[string]EntityMeta,
		map[string]PeerLink,
		map[string][]FactLocator,
		map[string][]string,
		map[string][]string,
	]
}

// WithDerivedIndexes returns a copy with the endpoint and evidence lookup
// indexes recomputed from the current catalog maps.
func (c CatalogState) WithDerivedIndexes() CatalogState {
	c.peerIncident = peerLinkIncidentIndex(c.PeerLinks)
	c.evidenceIndex = buildEvidenceEntityIndex(c.EntityFactIndex)
	return c
}

func buildEvidenceEntityIndex(index map[string][]FactLocator) map[string][]string {
	out := make(map[string][]string)
	for entityID, locators := range index {
		for _, loc := range locators {
			key := evidenceIndexKey(loc.OriginSpacePath, loc.ClaimID)
			out[key] = append(out[key], entityID)
		}
	}
	for key, ids := range out {
		slices.Sort(ids)
		out[key] = slices.Compact(ids)
	}
	return out
}

func evidenceIndexKey(origin, claimID string) string {
	return origin + "\x00" + claimID
}

// EvidenceEntityIDs returns the sorted entity IDs whose indexed fact locators
// reference the given evidence origin and claim ID.
func (s CatalogState) EvidenceEntityIDs(origin, claimID string) []string {
	if origin == "" || claimID == "" {
		return nil
	}
	if s.evidenceIndex != nil {
		return slices.Clone(s.evidenceIndex[evidenceIndexKey(origin, claimID)])
	}
	seen := make(map[string]bool)
	for entityID, locators := range s.EntityFactIndex {
		for _, loc := range locators {
			if loc.OriginSpacePath == origin && loc.ClaimID == claimID {
				seen[entityID] = true
				break
			}
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func ensureCatalogPeerIndex(cat CatalogState) CatalogState {
	if cat.peerIncident == nil {
		cat.peerIncident = peerLinkIncidentIndex(cat.PeerLinks)
	}
	if cat.evidenceIndex == nil {
		cat.evidenceIndex = buildEvidenceEntityIndex(cat.EntityFactIndex)
	}
	return cat
}

func (c CatalogState) Clone() CatalogState {
	spaces := make(map[string]SpaceNode, len(c.Spaces))
	for path, node := range c.Spaces {
		spaces[path] = node.Clone()
	}
	ceilings := make(map[string]AgentCeiling, len(c.AgentCeilings))
	for id, ceiling := range c.AgentCeilings {
		ceilings[id] = ceiling.Clone()
	}
	footprints := make(map[string][]FootprintEntry, len(c.EntityFootprints))
	for entityID, entries := range c.EntityFootprints {
		footprints[entityID] = slices.Clone(entries)
	}
	entities := make(map[string]EntityMeta, len(c.EntityRegistry))
	for entityID, meta := range c.EntityRegistry {
		entities[entityID] = meta
	}
	links := clonePeerLinks(c.PeerLinks)
	factIndex := cloneEntityFactIndex(c.EntityFactIndex)
	archivedSpaces := make([]SpaceNode, len(c.ArchivedSpaces))
	for i, node := range c.ArchivedSpaces {
		archivedSpaces[i] = node.Clone()
	}
	cloned := CatalogState{
		Generation:       c.Generation,
		Spaces:           spaces,
		ArchivedSpaces:   archivedSpaces,
		AgentCeilings:    ceilings,
		EntityFootprints: footprints,
		EntityRegistry:   entities,
		PeerLinks:        links,
		EntityFactIndex:  factIndex,
	}
	cloned.peerIncident = peerLinkIncidentIndex(links)
	cloned.evidenceIndex = buildEvidenceEntityIndex(factIndex)
	return cloned
}

func peerLinkIncidentIndex(links map[string]PeerLink) map[string][]string {
	index := make(map[string][]string, len(links))
	for id, link := range links {
		if link.SourceEntityID != "" {
			index[link.SourceEntityID] = append(index[link.SourceEntityID], id)
		}
		if link.TargetEntityID != "" && link.TargetEntityID != link.SourceEntityID {
			index[link.TargetEntityID] = append(index[link.TargetEntityID], id)
		}
	}
	for entityID := range index {
		slices.Sort(index[entityID])
	}
	return index
}

// putCatalogPeerLink writes a link and keeps the endpoint index consistent.
func putCatalogPeerLink(c *CatalogState, link PeerLink) {
	previous, had := c.PeerLinks[link.LinkID]
	c.PeerLinks[link.LinkID] = link
	if c.peerIncident == nil {
		c.peerIncident = peerLinkIncidentIndex(c.PeerLinks)
		return
	}
	if had {
		if previous.SourceEntityID != link.SourceEntityID {
			removePeerIncident(c, previous.SourceEntityID, link.LinkID)
		}
		if previous.TargetEntityID != link.TargetEntityID && previous.TargetEntityID != previous.SourceEntityID {
			removePeerIncident(c, previous.TargetEntityID, link.LinkID)
		}
	}
	addPeerIncident(c, link.SourceEntityID, link.LinkID)
	if link.TargetEntityID != link.SourceEntityID {
		addPeerIncident(c, link.TargetEntityID, link.LinkID)
	}
}

func removePeerIncident(c *CatalogState, entityID, linkID string) {
	if entityID == "" {
		return
	}
	ids := c.peerIncident[entityID]
	kept := ids[:0]
	for _, id := range ids {
		if id != linkID {
			kept = append(kept, id)
		}
	}
	if len(kept) == 0 {
		delete(c.peerIncident, entityID)
		return
	}
	c.peerIncident[entityID] = kept
}

func addPeerIncident(c *CatalogState, entityID, linkID string) {
	if entityID == "" || slices.Contains(c.peerIncident[entityID], linkID) {
		return
	}
	ids := c.peerIncident[entityID]
	ids = append(ids, linkID)
	slices.Sort(ids)
	c.peerIncident[entityID] = ids
}

func catalogIncidentPeerLinks(cat CatalogState, entityID string) []string {
	if entityID == "" {
		return nil
	}
	if cat.peerIncident != nil {
		return cat.peerIncident[entityID]
	}
	ids := make([]string, 0)
	for id, link := range cat.PeerLinks {
		if link.SourceEntityID == entityID || link.TargetEntityID == entityID {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func NewBootstrapCatalogState(rootAdminUserID string) (CatalogState, error) {
	admin := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: rootAdminUserID}
	if err := admin.Validate(); err != nil {
		return CatalogState{}, fmt.Errorf("bootstrap catalog: %w", err)
	}
	readOnly := AgentModeReadOnly
	reviewRequired := AgentModeReviewRequired
	return CatalogState{
		Spaces: map[string]SpaceNode{
			"/": {
				Path:              "/",
				ExplicitAgentMode: &readOnly,
				UserGrants:        map[string]PermissionMask{rootAdminUserID: PermAll},
			},
			"/general": {
				Path:              "/general",
				ExplicitAgentMode: &reviewRequired,
				UserGrants:        make(map[string]PermissionMask),
				Imports: []PackageImport{{
					SpacePath: "/",
					Mode:      ImportOntologyAndRules,
				}},
			},
		},
		AgentCeilings:   make(map[string]AgentCeiling),
		EntityRegistry:  make(map[string]EntityMeta),
		PeerLinks:       make(map[string]PeerLink),
		EntityFactIndex: make(map[string][]FactLocator),
	}, nil
}
