package domain

import (
	"maps"
	"slices"
)

// QueryIndex is a materialized claim lookup index derived from a SpaceState.
// It is immutable for a given state revision and can be cached alongside a
// decoded domain until the next mutation invalidates it.
type QueryIndex struct {
	CanonicalByMention map[string]string
	EntityClaims       map[string][]string
	SortedClaimIDs     []string
	ActiveClaimIDs     []string
	ActiveClaimCount   int
}

// BuildQueryIndex materializes the bounded entity query index from a state.
func BuildQueryIndex(state SpaceState) *QueryIndex {
	canon := ResolveCanonicalMentions(state.Ledger, 0)
	activity := NewLedgerActivityIndex(state.Ledger, 0)
	sortedIDs := slices.Sorted(maps.Keys(state.Ledger.Claims))
	activeIDs := collectActiveClaimIDs(activity, sortedIDs)
	return &QueryIndex{
		CanonicalByMention: canon.CanonicalByMention,
		EntityClaims:       buildEntityClaimIndex(state.Ledger, canon, sortedIDs),
		SortedClaimIDs:     sortedIDs,
		ActiveClaimIDs:     activeIDs,
		ActiveClaimCount:   len(activeIDs),
	}
}
