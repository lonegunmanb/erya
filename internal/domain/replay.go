package domain

import (
	"slices"
	"strings"
	"time"
)

type ReplayReport struct {
	MaskAfterSeq            uint64                      `json:"mask_after_seq"`
	BaselineFactCount       int                         `json:"baseline_fact_count"`
	CandidateFactCount      int                         `json:"candidate_fact_count"`
	NewlyDerivedFacts       []string                    `json:"newly_derived_facts,omitempty"`
	RuleFireCount           uint64                      `json:"rule_fire_count"`
	EffectiveAt             *time.Time                  `json:"effective_at,omitempty"`
	KnownAt                 *time.Time                  `json:"known_at,omitempty"`
	VerifiedSnapshotID      string                      `json:"verified_snapshot_id,omitempty"`
	SemanticManifestVersion uint64                      `json:"semantic_manifest_version,omitempty"`
	SemanticDigest          string                      `json:"semantic_digest,omitempty"`
	Coverage                *CoverageProof              `json:"coverage,omitempty"`
	SnapshotMetadata        *BitemporalSnapshotMetadata `json:"snapshot_metadata,omitempty"`
}

// BitemporalSnapshotMetadata freezes the replay metadata used when a report is
// bound to a verified snapshot and an explicit effective/known time cut.
type BitemporalSnapshotMetadata struct {
	EffectiveAt        *time.Time        `json:"effective_at,omitempty"`
	KnownAt            *time.Time        `json:"known_at,omitempty"`
	VerifiedSnapshotID string            `json:"verified_snapshot_id,omitempty"`
	VersionVector      map[string]uint64 `json:"version_vector,omitempty"`
	TimeMapping        map[string]uint64 `json:"time_mapping,omitempty"`
	Coverage           *CoverageProof    `json:"coverage,omitempty"`
}

func cloneEffectiveOntology(onto EffectiveOntology) EffectiveOntology {
	out := EffectiveOntology{
		Terms:      make(map[string]TermDef, len(onto.Terms)),
		Rules:      make(map[string]RuleDef, len(onto.Rules)),
		Principles: make(map[string]PrincipleCard, len(onto.Principles)),
	}
	for name, term := range onto.Terms {
		out.Terms[name] = cloneTermDef(term)
	}
	for id, rule := range onto.Rules {
		out.Rules[id] = cloneRuleDef(rule)
	}
	for id, card := range onto.Principles {
		out.Principles[id] = clonePrincipleCard(card)
	}
	return out
}

func ReplayCandidateRule(
	onto EffectiveOntology,
	baseline []BaselineFact,
	ledger SpaceLedger,
	candidate RuleDef,
	maskAfterSeq uint64,
) (ReplayReport, EvalSnapshot, error) {
	existing := sortedExistingRules(onto.Rules, candidate.ID)
	headPred, headArity, err := ValidateMangleRuleClause(candidate.MangleClause, onto.Terms, existing)
	if err != nil {
		return ReplayReport{}, EvalSnapshot{}, err
	}
	candidate.HeadPredicate = headPred
	candidate.HeadArity = headArity
	if candidate.Lifecycle == "" {
		candidate.Lifecycle = LifecycleActive
	}
	if strings.TrimSpace(candidate.ID) == "" {
		candidate.ID = "candidate"
	}
	baseSnap, err := EvaluateSpace(onto, baseline, ledger, EvalOptions{AsOfSeq: maskAfterSeq})
	if err != nil {
		return ReplayReport{}, EvalSnapshot{}, err
	}
	candidateOnto := cloneEffectiveOntology(onto)
	candidateOnto.Rules[candidate.ID] = cloneRuleDef(candidate)
	candSnap, err := EvaluateSpace(candidateOnto, baseline, ledger, EvalOptions{AsOfSeq: maskAfterSeq})
	if err != nil {
		return ReplayReport{}, EvalSnapshot{}, err
	}
	newly := computeNewlyDerivedFacts(baseSnap, candSnap)
	report := ReplayReport{
		MaskAfterSeq:       maskAfterSeq,
		BaselineFactCount:  len(baseSnap.Facts),
		CandidateFactCount: len(candSnap.Facts),
		NewlyDerivedFacts:  newly,
		RuleFireCount:      candSnap.RuleHitCounts[candidate.ID],
	}
	return report, candSnap, nil
}

func computeNewlyDerivedFacts(base, candidate EvalSnapshot) []string {
	newly := make([]string, 0)
	for key, fact := range candidate.Facts {
		if fact.Status != StatusSupported && fact.Status != StatusContested {
			continue
		}
		if baseFact, ok := base.Facts[key]; ok {
			if baseFact.Status == StatusSupported || baseFact.Status == StatusContested {
				continue
			}
		}
		newly = append(newly, key)
	}
	slices.Sort(newly)
	if len(newly) == 0 {
		return nil
	}
	return newly
}
