package domain

import "testing"

func TestTrimJournalCapacity_NonPositiveMaxCapacityReturnsUnchanged(t *testing.T) {
	t.Parallel()
	records := []JournalRecord{{Cursor: 1}, {Cursor: 2}}
	for _, capacity := range []int{0, -1} {
		j := JournalState{
			MaxCapacity:      capacity,
			Records:          records,
			OldestCursor:     1,
			SeenMessageFirst: map[string]uint64{"k": 1},
		}
		got := trimJournalCapacity(j)
		if len(got.Records) != len(records) || got.OldestCursor != 1 {
			t.Fatalf("trimJournalCapacity(capacity=%d) = records %d oldest %d, want unchanged",
				capacity, len(got.Records), got.OldestCursor)
		}
		if got.SeenMessageFirst["k"] != 1 {
			t.Fatalf("trimJournalCapacity(capacity=%d) pruned seen map: %v", capacity, got.SeenMessageFirst)
		}
	}
}
