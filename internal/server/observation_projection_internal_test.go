package server

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
)

// EvictObservationProjectionForStateDirForTest removes the cached durable
// projection for one state directory to simulate a fresh API process.
func EvictObservationProjectionForStateDirForTest(t testing.TB, stateDir string) {
	t.Helper()
	abs, err := filepath.Abs(stateDir)
	if err != nil {
		t.Fatalf("resolve state dir: %v", err)
	}
	suffix := ":" + abs
	sharedProjectionRegistry.mu.Lock()
	for key := range sharedProjectionRegistry.byKey {
		if key == "dir:"+abs || strings.HasSuffix(key, suffix) {
			delete(sharedProjectionRegistry.byKey, key)
		}
	}
	sharedProjectionRegistry.mu.Unlock()
}

// ObservationProjectionPathForTest returns the durable projection file path.
func ObservationProjectionPathForTest(stateDir string) string {
	return filepath.Join(stateDir, observationProjectionFileName)
}

func TestQC012_StaleStateDoesNotOverwriteCommittedMedia(t *testing.T) {
	projection := newObservationProjection()
	spacePath := "/team"
	projection.recordCommittedMutation(spacePath, domain.WriteMutation{
		Observations: []domain.Observation{{ID: "obs-1", SpacePath: spacePath, Title: "committed"}},
		Claims:       []domain.Claim{{ID: "claim-1", ObsID: "obs-1"}},
	}, &domain.Revision{CommittedAtSeq: 5, AddedObsIDs: []string{"obs-1"}, AddedClaimIDs: []string{"claim-1"}})

	stale := &domain.SpaceState{
		SpacePath: spacePath,
		NextSeq:   5,
		Ledger: domain.SpaceLedger{
			Observations: map[string]domain.Observation{
				"obs-1": {ID: "obs-1", SpacePath: spacePath, Title: "stale"},
			},
			Claims: map[string]domain.Claim{
				"claim-1": {ID: "claim-1", ObsID: "obs-1"},
			},
		},
	}
	projection.recordState(spacePath, stale)
	if got := projection.observations[spacePath]["obs-1"].Title; got != "committed" {
		t.Fatalf("stale state overwrote committed media: got %q", got)
	}
	if got := projection.claims[spacePath]["claim-1"]; got != "obs-1" {
		t.Fatalf("stale state overwrote committed claim: got %q", got)
	}

	fresh := *stale
	fresh.NextSeq = 6
	fresh.Ledger.Observations = map[string]domain.Observation{
		"obs-1": {ID: "obs-1", SpacePath: spacePath, Title: "committed"},
	}
	projection.recordState(spacePath, &fresh)
	if got := projection.observations[spacePath]["obs-1"].Title; got != "committed" {
		t.Fatalf("fresh state did not apply: got %q", got)
	}
}

func TestQC012_TombstoneChainOutOfOrderDeliveryRestoresActive(t *testing.T) {
	projection := newObservationProjection()
	spacePath := "/media"
	projection.recordCommittedMutation(spacePath, domain.WriteMutation{
		Observations: []domain.Observation{{
			ID:            "obs-restore",
			SpacePath:     spacePath,
			SourceID:      "src-restore",
			SourceKind:    domain.SourceDirectRecord,
			Excerpt:       "restored excerpt",
			Title:         "restored media",
			BlobID:        "blob-restore",
			ExternalURL:   "https://example.test/restored",
			MediaCategory: domain.MediaAudio,
			Timestamps:    []domain.MediaTimestamp{{Label: "t", OffsetSec: 3}},
		}},
		Claims: []domain.Claim{{ID: "claim-restore", ObsID: "obs-restore"}},
	}, &domain.Revision{
		CommittedAtSeq: 1,
		RevID:          1,
		AddedObsIDs:    []string{"obs-restore"},
		AddedClaimIDs:  []string{"claim-restore"},
	})

	// The reversal reply (seq 3) reaches the facade before the retraction (seq 2).
	projection.recordCommittedMutation(spacePath, domain.WriteMutation{
		Tombstones: []domain.Tombstone{{
			ID: "t-rev", TargetKind: domain.TargetTombstone, TargetID: "t-ret",
		}},
	}, &domain.Revision{CommittedAtSeq: 3, RevID: 3, AddedTombstoneIDs: []string{"t-rev"}})
	projection.recordCommittedMutation(spacePath, domain.WriteMutation{
		Tombstones: []domain.Tombstone{{
			ID: "t-ret", TargetKind: domain.TargetObservation, TargetID: "obs-restore",
		}},
	}, &domain.Revision{CommittedAtSeq: 2, RevID: 2, AddedTombstoneIDs: []string{"t-ret"}})

	if !projection.activeObs[spacePath]["obs-restore"] {
		t.Fatal("out-of-order tombstone chain left restored observation inactive")
	}
	node := &domain.GraphObservationNode{
		SpacePath: spacePath,
		ObsID:     "/media#obs-restore",
		ClaimID:   "claim-restore",
	}
	projection.hydrateObservationMedia(node)
	if node.Title != "restored media" || node.BlobID != "blob-restore" ||
		node.ExternalURL != "https://example.test/restored" ||
		node.MediaCategory != domain.MediaAudio ||
		len(node.Timestamps) != 1 || node.Timestamps[0].OffsetSec != 3 {
		t.Fatalf("out-of-order tombstone chain did not hydrate restored media: %+v", node)
	}
	if node.SourceID != "src-restore" || node.SourceKind != domain.SourceDirectRecord ||
		node.Excerpt != "restored excerpt" {
		t.Fatalf("out-of-order tombstone chain did not hydrate restored source: %+v", node)
	}
}

func TestQC023_ProjectionRegistryPartitionsDurableGeneration(t *testing.T) {
	stateDir := t.TempDir()
	first := observationProjectionForBackend(nil, stateDir, "sqlite:generation-test", 1, false)
	second := observationProjectionForBackend(nil, stateDir, "sqlite:generation-test", 2, false)
	if first == second {
		t.Fatal("projection registry reused projection across backend generations")
	}
	if first.generation != 1 || second.generation != 2 {
		t.Fatalf("projection generations = %d/%d, want 1/2", first.generation, second.generation)
	}
	t.Cleanup(func() {
		EvictObservationProjectionForStateDirForTest(t, stateDir)
	})
}
