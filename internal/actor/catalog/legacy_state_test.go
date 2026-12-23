package catalog

import (
	"encoding/json"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
)

func TestCatalogDomain_LegacyFootprintsNormalizedAndRollbackReadable(t *testing.T) {
	legacy := []byte(`{
		"state": {
			"generation": 4,
			"spaces": {"/a": {"path": "/a", "user_grants": {"user:admin": 7}}},
			"entity_footprints": {
				"person:native": [{"space_path": "/a", "link_kind": "NATIVE", "edge_count": 2}],
				"person:retired": [
					{"space_path": "/a", "link_kind": "SYMLINK_RO", "edge_count": 1},
					{"space_path": "/a", "link_kind": "SYMLINK_RW", "edge_count": 1},
					{"space_path": "/a", "link_kind": "HOISTED_BASELINE", "edge_count": 1}
				],
				"person:mixed": [
					{"space_path": "/a", "link_kind": "HOISTED_BASELINE", "edge_count": 3},
					{"space_path": "/b", "link_kind": "NATIVE", "edge_count": 1}
				]
			},
			"entity_registry": {
				"person:native": {"entity_id": "person:native", "owner_space_path": "/a", "visibility": "PUBLIC"}
			},
			"entity_fact_index": {
				"person:native": [{"origin_space_path": "/a", "claim_id": "claim-1", "predicate": "flagged", "polarity": "POSITIVE", "entity_arg_ids": ["person:native"]}]
			}
		}
	}`)
	var dom CatalogDomain
	if err := json.Unmarshal(legacy, &dom); err != nil {
		t.Fatalf("unmarshal legacy catalog: %v", err)
	}
	if got := dom.State.EntityFootprints["person:native"]; len(got) != 1 || got[0].LinkKind != domain.FootprintNative {
		t.Fatalf("native footprint = %+v, want single NATIVE entry", got)
	}
	if _, ok := dom.State.EntityFootprints["person:retired"]; ok {
		t.Fatalf("retired-only entity footprint survived: %+v", dom.State.EntityFootprints["person:retired"])
	}
	mixed := dom.State.EntityFootprints["person:mixed"]
	if len(mixed) != 1 || mixed[0].SpacePath != "/b" || mixed[0].LinkKind != domain.FootprintNative {
		t.Fatalf("mixed footprint = %+v, want only /b NATIVE", mixed)
	}
	if got := dom.State.Spaces["/a"].UserGrants["user:admin"]; got != domain.PermAll {
		t.Fatalf("space grant = %v, want %v", got, domain.PermAll)
	}
	if got := dom.State.EntityRegistry["person:native"].Visibility; got != domain.VisibilityPublic {
		t.Fatalf("registry visibility = %q, want PUBLIC", got)
	}
	if got := dom.State.EntityFactIndex["person:native"]; len(got) != 1 || got[0].ClaimID != "claim-1" {
		t.Fatalf("fact index = %+v, want claim-1", got)
	}

	encoded, err := json.Marshal(dom)
	if err != nil {
		t.Fatalf("marshal normalized catalog: %v", err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &envelope); err != nil {
		t.Fatalf("decode marshaled catalog envelope: %v", err)
	}
	if _, ok := envelope["state"]; !ok {
		t.Fatalf("marshaled catalog missing state envelope: %s", encoded)
	}
	if _, ok := envelope["encoding"]; ok {
		t.Fatalf("marshaled catalog unexpectedly uses binary encoding: %s", encoded)
	}
	if _, ok := envelope["payload"]; ok {
		t.Fatalf("marshaled catalog unexpectedly uses binary payload: %s", encoded)
	}
	var rollback struct {
		State domain.CatalogState `json:"state"`
	}
	if err := json.Unmarshal(encoded, &rollback); err != nil {
		t.Fatalf("rollback decode failed: %v", err)
	}
	if got := rollback.State.Spaces["/a"].UserGrants["user:admin"]; got != domain.PermAll {
		t.Fatalf("rollback lost catalog configuration: %+v", rollback.State.Spaces)
	}
}

func TestCatalogState_CompactPersistNormalizesLegacyFootprints(t *testing.T) {
	state := domain.CatalogState{
		Generation: 1,
		EntityFootprints: map[string][]domain.FootprintEntry{
			"person:native":  {{SpacePath: "/a", LinkKind: domain.FootprintNative, EdgeCount: 1}},
			"person:retired": {{SpacePath: "/a", LinkKind: domain.FootprintLinkKind("SYMLINK_RO"), EdgeCount: 1}},
		},
	}
	payload, err := state.EncodePersist()
	if err != nil {
		t.Fatalf("encode persist: %v", err)
	}
	decoded, err := domain.DecodeCatalogStatePersist(payload)
	if err != nil {
		t.Fatalf("decode persist: %v", err)
	}
	if _, ok := decoded.EntityFootprints["person:retired"]; ok {
		t.Fatalf("retired footprint survived compact persist decode: %+v", decoded.EntityFootprints)
	}
	if got := decoded.EntityFootprints["person:native"]; len(got) != 1 || got[0].LinkKind != domain.FootprintNative {
		t.Fatalf("native footprint = %+v, want NATIVE", got)
	}
}
