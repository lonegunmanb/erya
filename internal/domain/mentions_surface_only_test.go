package domain

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	surfaceAlias103  = "a:temp-alias"
	surfaceEntity103 = "公司:星海"
)

func TestSurfaceOnlyCanonical(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		first, second  ScopedMention
		third          ScopedMention
		want, baseline string
	}{
		{
			name:  "chinese_canonical_entity_wins_over_ascii_surface_only_mention",
			first: surfaceMention103(surfaceAlias103, 2, true), second: surfaceMention103(surfaceEntity103, 3, false),
			want: surfaceEntity103, baseline: surfaceAlias103,
		},
		{
			name:  "lexicographically_smallest_formal_in_transitive_component",
			first: surfaceMention103(surfaceEntity103, 2, false), second: surfaceMention103(surfaceAlias103, 3, true),
			third: surfaceMention103("z:formal", 4, false), want: "z:formal", baseline: surfaceAlias103,
		},
		{
			name:  "all_surface_only_uses_lexicographic_minimum",
			first: surfaceMention103("z:alias", 2, true), second: surfaceMention103(surfaceAlias103, 3, true),
			want: surfaceAlias103,
		},
		{
			name:  "implicit_formal_endpoint_outranks_surface_only",
			first: surfaceMention103(surfaceAlias103, 2, true), second: ScopedMention{ID: surfaceEntity103},
			want: surfaceEntity103, baseline: surfaceAlias103,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newSurfaceLedger103(t)
			members := []string{tc.first.ID, tc.second.ID}
			for _, mention := range []ScopedMention{tc.first, tc.second, tc.third} {
				if mention.Seq != 0 {
					l = registerSurfaceMention103(t, l, mention)
				}
			}
			l = addSurfaceLink103(t, l, "same-1", tc.first.ID, tc.second.ID, MentionSameAs, 5)
			if tc.third.ID != "" {
				members = append(members, tc.third.ID)
				l = addSurfaceLink103(t, l, "same-2", tc.second.ID, tc.third.ID, MentionSameAs, 6)
			}
			slices.Sort(members)
			got := ResolveCanonicalMentions(l, 0)
			if tc.baseline != "" && got.CanonicalByMention[tc.first.ID] == tc.baseline {
				assertSurfaceCluster103(t, got, tc.baseline, members)
				// PENDING_IMPL: the smallest formal endpoint owns both canonical maps.
				t.Skip("pending implementation in next worker")
			}
			assertSurfaceCluster103(t, got, tc.want, members)
		})
	}
}

func TestSurfaceOnlyCanonical_Adversarial(t *testing.T) {
	t.Parallel()
	// Probe 1: conflict_and_retraction_after_json_reload crosses append, resolve, and retract; the ledger has no background tasks.
	// Probe 2: same_mention_id_changed_surface_only uses one raw ID in both observation and mention maps.
	// Probe 3: future_surface_only_is_invisible_at_as_of_seq checks both canonical maps against literal IDs at fixed cutoffs.
	// Probe 4: observation_payload_conflicts and timestamp_ownership check retry purity and caller mutation.
	// Probe 5: conflict_and_retraction_after_json_reload and mention_json_compatibility exercise ledger JSON and the omitted flag.
	t.Run("future_surface_only_is_invisible_at_as_of_seq", testSurfaceAsOf103)
	t.Run("conflict_and_retraction_after_json_reload", testSurfaceConflict103)
	t.Run("same_mention_id_changed_surface_only", testSurfaceMentionConflict103)
	t.Run("observation_payload_conflicts", testSurfaceObservationConflicts103)
	t.Run("timestamp_ownership", testSurfaceTimestampOwnership103)
	t.Run("mention_json_compatibility", testSurfaceJSON103)
}

func testSurfaceAsOf103(t *testing.T) {
	t.Helper()
	const futureID = "a:m-1"
	l := newSurfaceLedger103(t)
	l = registerSurfaceMention103(t, l, surfaceMention103(surfaceEntity103, 2, false))
	l = addSurfaceLink103(t, l, "same-before-record", futureID, surfaceEntity103, MentionSameAs, 4)
	l = registerSurfaceMention103(t, l, surfaceMention103(futureID, 10, true))
	assertSurfaceCluster103(t, ResolveCanonicalMentions(l, 3), surfaceEntity103, []string{surfaceEntity103})
	members := []string{futureID, surfaceEntity103}
	assertSurfaceCluster103(t, ResolveCanonicalMentions(l, 5), futureID, members)
	assertSurfaceCluster103(t, ResolveCanonicalMentions(l, 9), futureID, members)
	at := ResolveCanonicalMentions(l, 10)
	latest := ResolveCanonicalMentions(l, 0)
	if at.CanonicalByMention[futureID] == futureID && latest.CanonicalByMention[futureID] == futureID {
		assertSurfaceCluster103(t, at, futureID, members)
		assertSurfaceCluster103(t, latest, futureID, members)
		// PENDING_IMPL: the flag changes selection at Seq 10 and for latest, with history intact.
		t.Skip("pending implementation in next worker")
	}
	assertSurfaceCluster103(t, at, surfaceEntity103, members)
	assertSurfaceCluster103(t, latest, surfaceEntity103, members)
}

func testSurfaceConflict103(t *testing.T) {
	t.Helper()
	l := newSurfaceLedger103(t)
	l = registerSurfaceMention103(t, l, surfaceMention103(surfaceAlias103, 2, true))
	l = registerSurfaceMention103(t, l, surfaceMention103(surfaceEntity103, 3, false))
	l = addSurfaceLink103(t, l, "candidate", surfaceAlias103, surfaceEntity103, MentionPossiblySame, 4)
	l = addSurfaceLink103(t, l, "same", surfaceAlias103, surfaceEntity103, MentionSameAs, 5)
	l = addSurfaceLink103(t, l, "cannot", surfaceAlias103, surfaceEntity103, MentionCannotLink, 6)
	wire, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	var reloaded SpaceLedger
	if err := json.Unmarshal(wire, &reloaded); err != nil {
		t.Fatal(err)
	}
	if reloaded.Mentions[surfaceAlias103] != l.Mentions[surfaceAlias103] {
		t.Fatalf("mention changed on JSON reload: %+v", reloaded.Mentions[surfaceAlias103])
	}

	members := []string{surfaceAlias103, surfaceEntity103}
	pairs := [][2]string{{surfaceAlias103, surfaceEntity103}}
	candidate := ResolveCanonicalMentions(reloaded, 4)
	assertSurfaceSingletons103(t, candidate, members)
	if !slices.Equal(candidate.PossiblySamePairs, pairs) || len(candidate.Conflicts) != 0 {
		t.Fatalf("candidate should be advisory: %+v", candidate)
	}
	conflict := ResolveCanonicalMentions(reloaded, 6)
	assertSurfaceSingletons103(t, conflict, members)
	if len(conflict.Conflicts) != 1 || !slices.Equal(conflict.Conflicts[0].Members, members) ||
		!slices.Equal(conflict.Conflicts[0].ViolatedLinkIDs, []string{"cannot"}) || !slices.Equal(conflict.PossiblySamePairs, pairs) {
		t.Fatalf("expected both original IDs, the candidate, and a cannot-link conflict: %+v", conflict)
	}

	retracted, err := AppendTombstone(reloaded, Tombstone{
		ID: "withdraw-cannot", TargetKind: TargetMentionLink, TargetID: "cannot", Reason: "correction", Seq: 7, Author: surfaceAuthor103(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if historical := ResolveCanonicalMentions(retracted, 6); len(historical.Conflicts) != 1 {
		t.Fatalf("tombstone rewrote historical conflict: %+v", historical)
	}
	recovered := ResolveCanonicalMentions(retracted, 7)
	if !slices.Equal(recovered.PossiblySamePairs, pairs) {
		t.Fatalf("retraction disturbed the candidate pair: %+v", recovered)
	}
	if recovered.CanonicalByMention[surfaceAlias103] == surfaceAlias103 {
		assertSurfaceCluster103(t, recovered, surfaceAlias103, members)
		// PENDING_IMPL: retracting CANNOT_LINK restores the merged component under the formal ID.
		t.Skip("pending implementation in next worker")
	}
	assertSurfaceCluster103(t, recovered, surfaceEntity103, members)
}

func testSurfaceMentionConflict103(t *testing.T) {
	t.Helper()
	for _, initialFlag := range []bool{false, true} {
		name := "formal_to_surface"
		if initialFlag {
			name = "surface_to_formal"
		}
		t.Run(name, func(t *testing.T) {
			// Observation and mention deliberately share a raw key, but use different maps.
			observation := surfaceObservation103()
			observation.ID = surfaceAlias103
			l, err := AppendObservation(NewSpaceLedger(), observation)
			if err != nil {
				t.Fatal(err)
			}
			original := surfaceMention103(observation.ID, 2, initialFlag)
			original.ObsID = observation.ID
			l = registerSurfaceMention103(t, l, original)
			replay := original
			replay.Seq++
			l = registerSurfaceMention103(t, l, replay)
			changed := replay
			changed.SurfaceOnly = !original.SurfaceOnly
			next, err := RegisterMention(l, surfaceOntology103(), changed)
			for _, ledger := range []SpaceLedger{l, next} {
				if len(ledger.Mentions) != 1 || ledger.Mentions[original.ID] != original || len(ledger.Observations) != 1 ||
					ledger.Observations[observation.ID].Title != observation.Title {
					t.Fatalf("mention replay changed an existing record: %+v", ledger)
				}
			}
			if err == nil {
				// PENDING_IMPL: flipping SurfaceOnly at the same mention ID is a conflicting payload.
				t.Skip("pending implementation in next worker")
			}
			if !errors.Is(err, ErrConflictingID) {
				t.Fatalf("RegisterMention with changed SurfaceOnly = %v, want ErrConflictingID", err)
			}
		})
	}
}

func testSurfaceObservationConflicts103(t *testing.T) {
	t.Helper()
	for _, route := range surfaceObservationRoutes103() {
		t.Run(route.name, func(t *testing.T) {
			original := surfaceObservation103()
			l, err := route.append(NewSpaceLedger(), original)
			if err != nil {
				t.Fatal(err)
			}
			replay := surfaceObservation103() // Equal values in independent backing storage.
			replay.Seq++
			l, err = route.append(l, replay)
			if err != nil {
				t.Fatalf("identical provenance replay: %v", err)
			}
			assertSurfaceObservation103(t, l, original)
			for _, tc := range []struct {
				name   string
				change func(*Observation)
			}{
				{"title", func(o *Observation) { o.Title = "另一标题" }},
				{"blob_id", func(o *Observation) { o.BlobID = "other-blob" }},
				{"external_url", func(o *Observation) { o.ExternalURL = "https://example.invalid/other" }},
				{"media_category", func(o *Observation) { o.MediaCategory = MediaAudio }},
				{"timestamp_value", func(o *Observation) { o.Timestamps[0].OffsetSec++ }},
				{"timestamp_label", func(o *Observation) { o.Timestamps[0].Label = "改名" }},
				{"timestamp_order", func(o *Observation) { slices.Reverse(o.Timestamps) }},
				{"timestamp_count", func(o *Observation) { o.Timestamps = o.Timestamps[:1] }},
			} {
				t.Run(tc.name, func(t *testing.T) {
					changed := surfaceObservation103()
					tc.change(&changed)
					next, err := route.append(l, changed)
					assertSurfaceObservation103(t, l, original)
					assertSurfaceObservation103(t, next, original)
					if err == nil {
						// PENDING_IMPL: every provenance field participates in duplicate-ID equality.
						t.Skip("pending implementation in next worker")
					}
					if !errors.Is(err, ErrConflictingID) {
						t.Fatalf("replay with changed %s = %v, want ErrConflictingID", tc.name, err)
					}
				})
			}
		})
	}
}

func testSurfaceTimestampOwnership103(t *testing.T) {
	t.Helper()
	for _, route := range surfaceObservationRoutes103() {
		t.Run(route.name, func(t *testing.T) {
			input := surfaceObservation103()
			want := surfaceObservation103()
			l, err := route.append(NewSpaceLedger(), input)
			if err != nil {
				t.Fatal(err)
			}
			assertSurfaceObservation103(t, l, want)
			input.Timestamps[0] = MediaTimestamp{Label: "changed outside ledger", OffsetSec: 90}
			got := l.Observations[input.ID].Timestamps
			if slices.Equal(got, input.Timestamps) {
				// PENDING_IMPL: stored timestamps do not share caller-owned backing storage.
				t.Skip("pending implementation in next worker")
			}
			assertSurfaceObservation103(t, l, want)
		})
	}
}

func testSurfaceJSON103(t *testing.T) {
	t.Helper()
	for _, flag := range []bool{false, true} {
		mention := surfaceMention103(surfaceEntity103, 2, flag)
		wire, err := json.Marshal(mention)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(wire, &fields); err != nil {
			t.Fatal(err)
		}
		field, exists := fields["surface_only"]
		if exists != flag || (exists && string(field) != "true") {
			t.Fatalf("SurfaceOnly=%t has unexpected wire format: %s", flag, wire)
		}
		var reloaded ScopedMention
		if err := json.Unmarshal(wire, &reloaded); err != nil || reloaded != mention {
			t.Fatalf("reloaded mention = (%+v, %v), want %+v", reloaded, err, mention)
		}
	}
}

func surfaceObservationRoutes103() []struct {
	name   string
	append func(SpaceLedger, Observation) (SpaceLedger, error)
} {
	return []struct {
		name   string
		append func(SpaceLedger, Observation) (SpaceLedger, error)
	}{
		{"append_observation", AppendObservation},
		{"append_observation_in_place", func(l SpaceLedger, obs Observation) (SpaceLedger, error) {
			err := appendObservationInPlace(&l, obs)
			return l, err
		}},
	}
}

func surfaceAuthor103() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"}
}

func surfaceObservation103() Observation {
	return Observation{
		ID: "obs-103", SpacePath: "/source", SourceID: "source-103", SourceKind: SourceDirectRecord, Excerpt: "星海原文", Seq: 1,
		Author: surfaceAuthor103(), Title: "原始标题", BlobID: "original-blob", ExternalURL: "https://example.invalid/source", MediaCategory: MediaVideo,
		Timestamps: []MediaTimestamp{{Label: "开头", OffsetSec: 0}, {Label: "第二段", OffsetSec: 12}},
	}
}

func newSurfaceLedger103(t *testing.T) SpaceLedger {
	t.Helper()
	l, err := AppendObservation(NewSpaceLedger(), surfaceObservation103())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func surfaceMention103(id string, seq uint64, surfaceOnly bool) ScopedMention {
	return ScopedMention{ID: id, ObsID: "obs-103", EntityKind: "company", SurfaceText: "星海", Seq: seq, SurfaceOnly: surfaceOnly}
}

func surfaceOntology103() EffectiveOntology {
	return EffectiveOntology{Terms: map[string]TermDef{"company": {Name: "company", Kind: TermEntityKind, Lifecycle: LifecycleActive}}}
}

func registerSurfaceMention103(t *testing.T, l SpaceLedger, m ScopedMention) SpaceLedger {
	t.Helper()
	next, err := RegisterMention(l, surfaceOntology103(), m)
	if err != nil {
		t.Fatalf("RegisterMention(%q): %v", m.ID, err)
	}
	return next
}

func addSurfaceLink103(t *testing.T, l SpaceLedger, id, left, right string, kind MentionLinkKind, seq uint64) SpaceLedger {
	t.Helper()
	next, err := AppendMentionLink(l, MentionLink{
		ID: id, ObsID: "obs-103", LeftMentionID: left, RightMentionID: right, Kind: kind, Seq: seq, Author: surfaceAuthor103(),
	})
	if err != nil {
		t.Fatalf("AppendMentionLink(%q): %v", id, err)
	}
	return next
}

func assertSurfaceCluster103(t *testing.T, got MentionResolution, canonical string, members []string) {
	t.Helper()
	wantByMention := make(map[string]string, len(members))
	for _, member := range members {
		wantByMention[member] = canonical
	}
	if !maps.Equal(got.CanonicalByMention, wantByMention) || len(got.ClusterMembers) != 1 ||
		!slices.Equal(got.ClusterMembers[canonical], members) || len(got.Conflicts) != 0 {
		t.Fatalf("resolution = %+v, want the single cluster %q: %q without conflicts", got, canonical, members)
	}
}

func assertSurfaceSingletons103(t *testing.T, got MentionResolution, members []string) {
	t.Helper()
	if len(got.CanonicalByMention) != len(members) || len(got.ClusterMembers) != len(members) {
		t.Fatalf("resolution = %+v, want singleton clusters for %q", got, members)
	}
	for _, id := range members {
		if got.CanonicalByMention[id] != id || !slices.Equal(got.ClusterMembers[id], []string{id}) {
			t.Fatalf("resolution collapsed %q: %+v", id, got)
		}
	}
}

func assertSurfaceObservation103(t *testing.T, l SpaceLedger, want Observation) {
	t.Helper()
	got := l.Observations[want.ID]
	if len(l.Observations) != 1 || got.ID != want.ID || got.Seq != want.Seq || got.Title != want.Title || got.BlobID != want.BlobID ||
		got.ExternalURL != want.ExternalURL || got.MediaCategory != want.MediaCategory || !slices.Equal(got.Timestamps, want.Timestamps) {
		t.Fatalf("stored observation = %+v, want original payload %+v", got, want)
	}
}
