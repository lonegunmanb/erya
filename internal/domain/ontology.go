package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

type ArtifactLifecycle string

const (
	LifecycleDraftLocal ArtifactLifecycle = "DRAFT_LOCAL"
	LifecycleActive     ArtifactLifecycle = "ACTIVE"
	LifecycleDeprecated ArtifactLifecycle = "DEPRECATED"
)

func (l ArtifactLifecycle) valid() bool {
	switch l {
	case LifecycleDraftLocal, LifecycleActive, LifecycleDeprecated:
		return true
	default:
		return false
	}
}

type TermKind string

const (
	TermEntityKind TermKind = "ENTITY_KIND"
	TermPredicate  TermKind = "PREDICATE"
)

func (k TermKind) valid() bool {
	switch k {
	case TermEntityKind, TermPredicate:
		return true
	default:
		return false
	}
}

type RoleDef struct {
	Name       string `json:"name"`
	EntityKind string `json:"entity_kind"`
}

type TermDef struct {
	Name           string            `json:"name"`
	Kind           TermKind          `json:"kind"`
	Roles          []RoleDef         `json:"roles,omitempty"`
	PublicBaseline bool              `json:"public_baseline,omitempty"`
	Lifecycle      ArtifactLifecycle `json:"lifecycle"`
	OriginSpace    string            `json:"origin_space"`
	BoundCaseID    string            `json:"bound_case_id,omitempty"`
	Version        uint64            `json:"version"`
	Visibility     Visibility        `json:"visibility,omitempty"`
}

type RuleTelemetry struct {
	EvalRuns         uint64 `json:"eval_runs"`
	DerivedFactCount uint64 `json:"derived_fact_count"`
	WakeTriggerCount uint64 `json:"wake_trigger_count"`
}

type RuleDef struct {
	ID             string            `json:"id"`
	MangleClause   string            `json:"mangle_clause"`
	HeadPredicate  string            `json:"head_predicate"`
	HeadArity      int               `json:"head_arity"`
	WatchesInquiry bool              `json:"watches_inquiry,omitempty"`
	Lifecycle      ArtifactLifecycle `json:"lifecycle"`
	OriginSpace    string            `json:"origin_space"`
	BoundCaseID    string            `json:"bound_case_id,omitempty"`
	Version        uint64            `json:"version"`
	Telemetry      RuleTelemetry     `json:"telemetry"`
	Visibility     Visibility        `json:"visibility,omitempty"`
}

type OntologyLayer struct {
	Terms      map[string]TermDef       `json:"terms,omitempty"`
	Rules      map[string]RuleDef       `json:"rules,omitempty"`
	Principles map[string]PrincipleCard `json:"principles,omitempty"`
}

func NewOntologyLayer() OntologyLayer {
	return OntologyLayer{
		Terms:      make(map[string]TermDef),
		Rules:      make(map[string]RuleDef),
		Principles: make(map[string]PrincipleCard),
	}
}

func (l OntologyLayer) Clone() OntologyLayer {
	cloned := OntologyLayer{
		Terms:      make(map[string]TermDef, len(l.Terms)),
		Rules:      make(map[string]RuleDef, len(l.Rules)),
		Principles: make(map[string]PrincipleCard, len(l.Principles)),
	}
	for name, term := range l.Terms {
		cloned.Terms[name] = cloneTermDef(term)
	}
	for id, rule := range l.Rules {
		cloned.Rules[id] = cloneRuleDef(rule)
	}
	for id, card := range l.Principles {
		cloned.Principles[id] = clonePrincipleCard(card)
	}
	return cloned
}

func cloneTermDef(term TermDef) TermDef {
	term.Roles = slices.Clone(term.Roles)
	return term
}

func cloneRuleDef(rule RuleDef) RuleDef {
	return rule
}

// ImmutableRule returns a copy of the rule with runtime-only telemetry cleared
// so it can be frozen inside a SemanticManifest without leaking execution
// counters.
func (r RuleDef) ImmutableRule() RuleDef {
	r.Telemetry = RuleTelemetry{}
	return r
}

// VersionSignature returns a canonical SHA-256 signature over the rule's frozen
// semantic content (identity, version, head, clause, lifecycle, origin, and
// case binding). Runtime telemetry and access visibility are excluded so
// re-running the rule never changes its version signature while editing the
// clause always does.
func (r RuleDef) VersionSignature() string {
	type ruleSignatureWire struct {
		ID             string            `json:"id"`
		MangleClause   string            `json:"mangle_clause"`
		HeadPredicate  string            `json:"head_predicate"`
		HeadArity      int               `json:"head_arity"`
		WatchesInquiry bool              `json:"watches_inquiry,omitempty"`
		Lifecycle      ArtifactLifecycle `json:"lifecycle"`
		OriginSpace    string            `json:"origin_space"`
		BoundCaseID    string            `json:"bound_case_id,omitempty"`
		Version        uint64            `json:"version"`
	}
	payload, err := json.Marshal(ruleSignatureWire{
		ID:             r.ID,
		MangleClause:   r.MangleClause,
		HeadPredicate:  r.HeadPredicate,
		HeadArity:      r.HeadArity,
		WatchesInquiry: r.WatchesInquiry,
		Lifecycle:      r.Lifecycle,
		OriginSpace:    r.OriginSpace,
		BoundCaseID:    r.BoundCaseID,
		Version:        r.Version,
	})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// HasSameVersionSignature reports whether two rules share the same identity,
// version, and frozen semantic content.
func (r RuleDef) HasSameVersionSignature(other RuleDef) bool {
	return r.ID == other.ID && r.Version == other.Version && r.VersionSignature() == other.VersionSignature()
}

func clonePrincipleCard(card PrincipleCard) PrincipleCard {
	card.AllowedPurposes = slices.Clone(card.AllowedPurposes)
	card.CounterexampleTriggers = slices.Clone(card.CounterexampleTriggers)
	return card
}
