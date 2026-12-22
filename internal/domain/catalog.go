package domain

import (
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

type CatalogState struct {
	Spaces           map[string]SpaceNode        `json:"spaces"`
	AgentCeilings    map[string]AgentCeiling     `json:"agent_ceilings,omitempty"`
	Symlinks         map[string]SymlinkDef       `json:"symlinks,omitempty"`
	EntityFootprints map[string][]FootprintEntry `json:"entity_footprints,omitempty"`
	EntityRegistry   map[string]EntityMeta       `json:"entity_registry,omitempty"`
	PeerLinks        map[string]PeerLink         `json:"peer_links,omitempty"`
	EntityFactIndex  map[string][]FactLocator    `json:"entity_fact_index,omitempty"`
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
	symlinks := make(map[string]SymlinkDef, len(c.Symlinks))
	for id, def := range c.Symlinks {
		symlinks[id] = cloneSymlinkDef(def)
	}
	footprints := make(map[string][]FootprintEntry, len(c.EntityFootprints))
	for entityID, entries := range c.EntityFootprints {
		footprints[entityID] = slices.Clone(entries)
	}
	entities := make(map[string]EntityMeta, len(c.EntityRegistry))
	for entityID, meta := range c.EntityRegistry {
		entities[entityID] = meta
	}
	return CatalogState{
		Spaces:           spaces,
		AgentCeilings:    ceilings,
		Symlinks:         symlinks,
		EntityFootprints: footprints,
		EntityRegistry:   entities,
		PeerLinks:        clonePeerLinks(c.PeerLinks),
		EntityFactIndex:  cloneEntityFactIndex(c.EntityFactIndex),
	}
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
		Symlinks:        make(map[string]SymlinkDef),
		EntityRegistry:  make(map[string]EntityMeta),
		PeerLinks:       make(map[string]PeerLink),
		EntityFactIndex: make(map[string][]FactLocator),
	}, nil
}
