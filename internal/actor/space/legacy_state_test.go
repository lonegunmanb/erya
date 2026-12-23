package space

import (
	"encoding/json"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
)

func TestSpaceDomain_LegacyStateDropsStaleAdjacencyAndRollbackReadable(t *testing.T) {
	legacy := []byte(`{
		"state": {
			"space_path": "/a",
			"ontology": {"terms": {"flagged": {"name": "flagged", "kind": "PREDICATE", "roles": [{"name": "entity", "entity_kind": "person"}]}}},
			"ledger": {
				"observations": {"obs-1": {"id": "obs-1", "space_path": "/a", "excerpt": "evidence", "seq": 1}},
				"mentions": {"person:x": {"id": "person:x", "obs_id": "obs-1", "entity_kind": "person", "surface_text": "X", "seq": 1}},
				"claims": {"claim-1": {"id": "claim-1", "obs_id": "obs-1", "predicate": "flagged", "arg_mention_ids": ["person:x"], "polarity": "POSITIVE", "seq": 1}}
			},
			"next_seq": 2,
			"next_rev_id": 2,
			"next_pending_id": 1,
			"adjacency": {
				"neighbors_by_entity": {"person:x": [{"from_entity": "person:x", "to_entity": "person:legacy", "predicate": "hoist"}]},
				"degree_by_entity": {"person:x": 1}
			}
		}
	}`)
	var dom SpaceDomain
	if err := json.Unmarshal(legacy, &dom); err != nil {
		t.Fatalf("unmarshal legacy space: %v", err)
	}
	if len(dom.State.Adjacency.NeighborsByEntity) != 0 || len(dom.State.Adjacency.DegreeByEntity) != 0 {
		t.Fatalf("legacy derived adjacency survived load: %+v", dom.State.Adjacency)
	}
	if _, ok := dom.State.Ledger.Claims["claim-1"]; !ok {
		t.Fatalf("surviving claim missing after legacy load: %+v", dom.State.Ledger)
	}

	encoded, err := json.Marshal(dom)
	if err != nil {
		t.Fatalf("marshal normalized space: %v", err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &envelope); err != nil {
		t.Fatalf("decode marshaled space envelope: %v", err)
	}
	if _, ok := envelope["state"]; !ok {
		t.Fatalf("marshaled space missing state envelope: %s", encoded)
	}
	if _, ok := envelope["encoding"]; ok {
		t.Fatalf("marshaled space unexpectedly uses binary encoding: %s", encoded)
	}
	if _, ok := envelope["payload"]; ok {
		t.Fatalf("marshaled space unexpectedly uses binary payload: %s", encoded)
	}
	var rollback struct {
		State domain.SpaceState `json:"state"`
	}
	if err := json.Unmarshal(encoded, &rollback); err != nil {
		t.Fatalf("rollback decode failed: %v", err)
	}
	if _, ok := rollback.State.Ledger.Claims["claim-1"]; !ok {
		t.Fatalf("rollback lost surviving claim: %+v", rollback.State.Ledger)
	}
}
