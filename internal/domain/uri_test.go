package domain_test

import (
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	catalogdomain "github.com/lonegunmanb/erya/internal/actor/catalog/domain"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type uriVectorFile struct {
	SchemaVersion      int                     `json:"schema_version"`
	LocalWorkspaceID   string                  `json:"local_workspace_id"`
	Valid              []uriValidVector        `json:"valid"`
	Invalid            []uriInvalidVector      `json:"invalid"`
	CrossWorkspace     []uriCrossWorkspaceCase `json:"cross_workspace"`
	ObjectIDValidation []uriObjectIDVector     `json:"object_id_validation"`
}

type uriValidVector struct {
	Name     string `json:"name"`
	Input    string `json:"input"`
	Expected struct {
		WorkspaceID    string `json:"workspace_id"`
		Kind           string `json:"kind"`
		EntityID       string `json:"entity_id"`
		SpacePath      string `json:"space_path"`
		DraftID        string `json:"draft_id"`
		ManifestDigest string `json:"manifest_digest"`
		ObservationID  string `json:"observation_id"`
		BlobSHA256     string `json:"blob_sha256"`
		DisplaySlug    string `json:"display_slug"`
		Version        string `json:"version"`
		Fragment       string `json:"fragment"`
		CanonicalURI   string `json:"canonical_uri"`
	} `json:"expected"`
}

type uriInvalidVector struct {
	Name      string `json:"name"`
	Input     string `json:"input"`
	ErrorCode string `json:"error_code"`
}

type uriCrossWorkspaceCase struct {
	Name                string `json:"name"`
	LocalWorkspaceID    string `json:"local_workspace_id"`
	Input               string `json:"input"`
	ExpectedWorkspaceID string `json:"expected_workspace_id"`
	ExpectedEntityID    string `json:"expected_entity_id"`
	ErrorCode           string `json:"error_code"`
}

type uriObjectIDVector struct {
	Name  string `json:"name"`
	ID    string `json:"id"`
	Valid bool   `json:"valid"`
}

func loadURIVectors(t *testing.T) uriVectorFile {
	t.Helper()
	path := filepath.Join("..", "..", "testdata", "uri_vectors.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read shared uri vectors %s: %v", path, err)
	}
	var vf uriVectorFile
	if err := json.Unmarshal(raw, &vf); err != nil {
		t.Fatalf("unmarshal shared uri vectors: %v", err)
	}
	if vf.SchemaVersion != 1 {
		t.Fatalf("unexpected schema_version=%d, want 1", vf.SchemaVersion)
	}
	if len(vf.Valid) == 0 || len(vf.Invalid) == 0 || len(vf.CrossWorkspace) == 0 || len(vf.ObjectIDValidation) == 0 {
		t.Fatalf("shared uri vectors missing required sections")
	}
	return vf
}

func TestEryaURI_SharedVectors(t *testing.T) {
	t.Parallel()
	vf := loadURIVectors(t)

	t.Run("valid_vectors", func(t *testing.T) {
		t.Parallel()
		for _, tc := range vf.Valid {
			t.Run(tc.Name, func(t *testing.T) {
				t.Parallel()
				ref, err := domain.ParseEryaURI(tc.Input)
				if err != nil {
					t.Fatalf("ParseEryaURI(%q) unexpected error: %v", tc.Input, err)
				}
				if string(ref.WorkspaceID) != tc.Expected.WorkspaceID {
					t.Fatalf("WorkspaceID = %q, want %q", ref.WorkspaceID, tc.Expected.WorkspaceID)
				}
				if string(ref.Kind) != tc.Expected.Kind {
					t.Fatalf("Kind = %q, want %q", ref.Kind, tc.Expected.Kind)
				}
				if ref.EntityID != tc.Expected.EntityID {
					t.Fatalf("EntityID = %q, want %q", ref.EntityID, tc.Expected.EntityID)
				}
				if ref.SpacePath != tc.Expected.SpacePath {
					t.Fatalf("SpacePath = %q, want %q", ref.SpacePath, tc.Expected.SpacePath)
				}
				if ref.DraftID != tc.Expected.DraftID {
					t.Fatalf("DraftID = %q, want %q", ref.DraftID, tc.Expected.DraftID)
				}
				if ref.ManifestDigest != tc.Expected.ManifestDigest {
					t.Fatalf("ManifestDigest = %q, want %q", ref.ManifestDigest, tc.Expected.ManifestDigest)
				}
				if ref.ObservationID != tc.Expected.ObservationID {
					t.Fatalf("ObservationID = %q, want %q", ref.ObservationID, tc.Expected.ObservationID)
				}
				if ref.BlobSHA256 != tc.Expected.BlobSHA256 {
					t.Fatalf("BlobSHA256 = %q, want %q", ref.BlobSHA256, tc.Expected.BlobSHA256)
				}
				if ref.DisplaySlug != tc.Expected.DisplaySlug {
					t.Fatalf("DisplaySlug = %q, want %q", ref.DisplaySlug, tc.Expected.DisplaySlug)
				}
				if ref.Version != tc.Expected.Version {
					t.Fatalf("Version = %q, want %q", ref.Version, tc.Expected.Version)
				}
				if ref.Fragment != tc.Expected.Fragment {
					t.Fatalf("Fragment = %q, want %q", ref.Fragment, tc.Expected.Fragment)
				}

				gotCanonical, err := domain.FormatCanonicalURI(ref)
				if err != nil {
					t.Fatalf("FormatCanonicalURI unexpected error: %v", err)
				}
				if gotCanonical != tc.Expected.CanonicalURI {
					t.Fatalf("FormatCanonicalURI = %q, want %q", gotCanonical, tc.Expected.CanonicalURI)
				}

				reparsed, err := domain.ParseEryaURI(gotCanonical)
				if err != nil {
					t.Fatalf("reparse canonical URI %q failed: %v", gotCanonical, err)
				}
				if !ref.EqualCanonical(reparsed) {
					t.Fatalf("canonical roundtrip mismatch: %+v != %+v", ref, reparsed)
				}
				if reparsed.DisplaySlug != "" {
					t.Fatalf("canonical URI must not carry DisplaySlug, got %q", reparsed.DisplaySlug)
				}
			})
		}
	})

	t.Run("invalid_vectors", func(t *testing.T) {
		t.Parallel()
		for _, tc := range vf.Invalid {
			t.Run(tc.Name, func(t *testing.T) {
				t.Parallel()
				_, err := domain.ParseEryaURI(tc.Input)
				if err == nil {
					t.Fatalf("ParseEryaURI(%q) succeeded, want error code %s", tc.Input, tc.ErrorCode)
				}
				if !errors.Is(err, domain.ErrInvalidURI) {
					t.Fatalf("error %v does not wrap ErrInvalidURI", err)
				}
				var uriErr *domain.URIError
				if !errors.As(err, &uriErr) {
					t.Fatalf("error %T is not *domain.URIError", err)
				}
				if uriErr.Code != tc.ErrorCode {
					t.Fatalf("error code = %q, want %q (err=%v)", uriErr.Code, tc.ErrorCode, err)
				}
			})
		}
	})

	t.Run("cross_workspace_vectors", func(t *testing.T) {
		t.Parallel()
		for _, tc := range vf.CrossWorkspace {
			t.Run(tc.Name, func(t *testing.T) {
				t.Parallel()
				ref, err := domain.ParseEryaURIForWorkspace(tc.Input, domain.WorkspaceID(tc.LocalWorkspaceID))
				if err == nil {
					t.Fatalf("ParseEryaURIForWorkspace(%q, %q) succeeded, want mismatch error", tc.Input, tc.LocalWorkspaceID)
				}
				if !errors.Is(err, domain.ErrURIWorkspaceMismatch) {
					t.Fatalf("error = %v, want ErrURIWorkspaceMismatch", err)
				}
				var uriErr *domain.URIError
				if !errors.As(err, &uriErr) || uriErr.Code != tc.ErrorCode {
					t.Fatalf("error code mismatch: got %v, want %q", err, tc.ErrorCode)
				}
				if !ref.IsExternal {
					t.Fatalf("foreign ref must be marked IsExternal=true")
				}
				if string(ref.WorkspaceID) != tc.ExpectedWorkspaceID || ref.EntityID != tc.ExpectedEntityID {
					t.Fatalf("foreign ref identity = (%q, %q), want (%q, %q)", ref.WorkspaceID, ref.EntityID, tc.ExpectedWorkspaceID, tc.ExpectedEntityID)
				}
			})
		}
	})

	t.Run("object_id_validation_vectors", func(t *testing.T) {
		t.Parallel()
		for _, tc := range vf.ObjectIDValidation {
			t.Run(tc.Name, func(t *testing.T) {
				t.Parallel()
				got := domain.IsCanonicalObjectID(tc.ID)
				if got != tc.Valid {
					t.Fatalf("IsCanonicalObjectID(%q) = %v, want %v", tc.ID, got, tc.Valid)
				}
				err := domain.ValidateObjectID(tc.ID)
				if tc.Valid && err != nil {
					t.Fatalf("ValidateObjectID(%q) unexpected error: %v", tc.ID, err)
				}
				if !tc.Valid && !errors.Is(err, domain.ErrInvalidObjectID) {
					t.Fatalf("ValidateObjectID(%q) error = %v, want ErrInvalidObjectID", tc.ID, err)
				}
			})
		}
	})
}

func TestEryaURI_ParsesDisplayURIByLastTildeAndNormalizesToCanonical(t *testing.T) {
	t.Parallel()
	const objID = "obj:01j9x7k2m9a1b2c3d4e5f6g7h8"
	original, err := domain.ParseEryaURI("erya://ws_01/objects/unit-301~" + objID)
	if err != nil {
		t.Fatalf("parse original display URI: %v", err)
	}
	renamed, err := domain.ParseEryaURI("erya://ws_01/objects/shop-a~" + objID)
	if err != nil {
		t.Fatalf("parse renamed display URI: %v", err)
	}
	if original.DisplaySlug != "unit-301" || renamed.DisplaySlug != "shop-a" {
		t.Fatalf("unexpected slugs: %q / %q", original.DisplaySlug, renamed.DisplaySlug)
	}
	if !original.EqualCanonical(renamed) {
		t.Fatalf("renamed slug changed canonical equality: %+v vs %+v", original, renamed)
	}
	if original.Normalized() != renamed.Normalized() {
		t.Fatalf("Normalized() mismatch: %+v vs %+v", original.Normalized(), renamed.Normalized())
	}
	wantCanon := "erya://ws_01/objects/" + objID
	gotOrig, err := domain.FormatCanonicalURI(original)
	if err != nil || gotOrig != wantCanon {
		t.Fatalf("FormatCanonicalURI(original) = (%q, %v), want %q", gotOrig, err, wantCanon)
	}
	gotRen, err := domain.FormatCanonicalURI(renamed)
	if err != nil || gotRen != wantCanon {
		t.Fatalf("FormatCanonicalURI(renamed) = (%q, %v), want %q", gotRen, err, wantCanon)
	}
}

func TestEryaURI_RoundtripsAllSevenResourceCollectionsAndVersionQuery(t *testing.T) {
	t.Parallel()
	const digestHex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	refs := []domain.CanonicalRef{
		{
			WorkspaceID: "ws_01",
			Kind:        domain.ResourceKindObjects,
			EntityID:    "obj:01j9x7k2m9a1b2c3d4e5f6g7h8",
			Version:     "7",
			Fragment:    "primitive:transition:0",
		},
		{
			WorkspaceID: "ws_01",
			Kind:        domain.ResourceKindSpaces,
			SpacePath:   "/ops/leasing",
			Version:     "2",
		},
		{
			WorkspaceID: "ws_01",
			Kind:        domain.ResourceKindDrafts,
			DraftID:     "draft_01j9x7k2",
			Version:     "12",
			Fragment:    "primitive:state:booked",
		},
		{
			WorkspaceID: "ws_01",
			Kind:        domain.ResourceKindActiveDraft,
		},
		{
			WorkspaceID:    "ws_01",
			Kind:           domain.ResourceKindManifests,
			ManifestDigest: "sha256:" + digestHex,
		},
		{
			WorkspaceID:   "ws_01",
			Kind:          domain.ResourceKindObservations,
			ObservationID: "obs:01j9x7k2",
		},
		{
			WorkspaceID: "ws_01",
			Kind:        domain.ResourceKindBlobs,
			BlobSHA256:  digestHex,
		},
	}

	for _, ref := range refs {
		uri, err := domain.FormatCanonicalURI(ref)
		if err != nil {
			t.Fatalf("FormatCanonicalURI(%s) error: %v", ref.Kind, err)
		}
		parsed, err := domain.ParseEryaURI(uri)
		if err != nil {
			t.Fatalf("ParseEryaURI(%q) error: %v", uri, err)
		}
		if !ref.EqualCanonical(parsed) {
			t.Fatalf("roundtrip mismatch for %s: got %+v, want %+v", ref.Kind, parsed, ref)
		}
		if parsed.ResourceID() == "" {
			t.Fatalf("ResourceID() empty for %s", ref.Kind)
		}
	}
}

func TestEryaURI_RejectsCrossWorkspaceAuthorityCollision(t *testing.T) {
	t.Parallel()
	const id = "obj:01j9x7k2m9a1b2c3d4e5f6g7h8"
	localRef, err := domain.ParseEryaURIForWorkspace("erya://ws_01/objects/"+id, "ws_01")
	if err != nil {
		t.Fatalf("local workspace URI rejected: %v", err)
	}
	if localRef.IsExternal || !localRef.IsLocalTo("ws_01") {
		t.Fatalf("local ref misclassified: %+v", localRef)
	}

	foreignRef, err := domain.ParseEryaURIForWorkspace("erya://ws_other/objects/"+id, "ws_01")
	if !errors.Is(err, domain.ErrURIWorkspaceMismatch) {
		t.Fatalf("foreign workspace error = %v, want ErrURIWorkspaceMismatch", err)
	}
	if !foreignRef.IsExternal || foreignRef.IsLocalTo("ws_01") {
		t.Fatalf("foreign ref must be explicitly marked external: %+v", foreignRef)
	}
	if localRef.EqualCanonical(foreignRef) {
		t.Fatalf("same entity_id in different workspaces must not be canonically equal")
	}
}

func TestEryaURI_RejectsDotSegmentsDoubleEncodingAndControlChars(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		uri      string
		sentinel error
	}{
		{"encoded_dot_dot", "erya://ws_01/objects/%2e%2e", domain.ErrURIDotSegment},
		{"double_encoded_slash", "erya://ws_01/objects/org:mall%252flease", domain.ErrURIDoubleEncoding},
		{"nul_control_char", "erya://ws_01/objects/person:wang\x00", domain.ErrURIControlChar},
		{"encoded_nul", "erya://ws_01/objects/person:wang%00", domain.ErrURIControlChar},
		{"invalid_scheme", "http://ws_01/objects/person:wang", domain.ErrURISchemeUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := domain.ParseEryaURI(tc.uri)
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("ParseEryaURI(%q) error = %v, want %v", tc.uri, err, tc.sentinel)
			}
		})
	}
}

func TestEryaURI_DisplayURISanitizationAndEntropyHelpers(t *testing.T) {
	t.Parallel()
	ws := domain.FormatWorkspaceIDFromEntropy([16]byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x10, 0x20, 0x30, 0x40, 0x50, 0x60, 0x70, 0x80})
	if err := ws.Validate(); err != nil {
		t.Fatalf("FormatWorkspaceIDFromEntropy produced invalid WorkspaceID %q: %v", ws, err)
	}
	if parsedWS, err := domain.ParseWorkspaceID(ws.String()); err != nil || parsedWS != ws {
		t.Fatalf("ParseWorkspaceID(%q) = (%q, %v)", ws, parsedWS, err)
	}

	objID := domain.FormatObjectIDFromEntropy([16]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	if objID != "obj:7zzzzzzzzzzzzzzzzzzzzzzzzz" {
		t.Fatalf("max 128-bit obj ID = %q, want obj:7zzzzzzzzzzzzzzzzzzzzzzzzz", objID)
	}
	if err := domain.ValidateObjectID(objID); err != nil {
		t.Fatalf("ValidateObjectID(max) failed: %v", err)
	}

	ref := domain.CanonicalRef{
		WorkspaceID: ws,
		Kind:        domain.ResourceKindObjects,
		EntityID:    objID,
		Version:     "4",
	}
	display, err := domain.FormatDisplayURI(ref, "商铺~301/A\\B")
	if err != nil {
		t.Fatalf("FormatDisplayURI failed: %v", err)
	}
	if strings.Count(display, "~") != 1 {
		t.Fatalf("FormatDisplayURI must contain exactly one '~' separator, got %q", display)
	}
	parsed, err := domain.ParseEryaURI(display)
	if err != nil {
		t.Fatalf("ParseEryaURI(FormatDisplayURI) failed: %v", err)
	}
	if parsed.DisplaySlug != "商铺-301-A-B" {
		t.Fatalf("sanitized DisplaySlug = %q, want %q", parsed.DisplaySlug, "商铺-301-A-B")
	}
	if !parsed.EqualCanonical(ref) {
		t.Fatalf("display URI roundtrip broke canonical equality")
	}

	// Empty or dot-only slug falls back to canonical URI without '~'.
	fallback, err := domain.FormatDisplayURI(ref, "..")
	if err != nil {
		t.Fatalf("FormatDisplayURI(dot-dot) failed: %v", err)
	}
	if strings.Contains(fallback, "~") {
		t.Fatalf("dot-only slug should fall back to canonical URI without '~', got %q", fallback)
	}

	// Non-object collections ignore slug.
	spaceRef := domain.CanonicalRef{WorkspaceID: ws, Kind: domain.ResourceKindSpaces, SpacePath: "/ops"}
	spaceDisp, err := domain.FormatDisplayURI(spaceRef, "ignored-slug")
	if err != nil || strings.Contains(spaceDisp, "~") {
		t.Fatalf("space FormatDisplayURI should ignore slug, got (%q, %v)", spaceDisp, err)
	}
}

// TestEryaURI_Adversarial exercises the 5-probe adversarial testing matrix:
// - Probe 1 (Sibling Entrypoints & Concurrency): concurrent_stateless_parse_and_format_race
// - Probe 2 (Shared Container & Key-Space Collision): workspace_and_collection_keyspace_isolation
// - Probe 3 (Independent Oracles & Lifecycle Survival): json_wire_roundtrip_and_bigint_base32_oracle
// - Probe 4 (Fault Purity, Idempotent Replay & Context Switch): context_switch_and_alternate_encoding_idempotency
// - Probe 5 (Zero-Bypass External Seam & Hostile Inputs): chinese_multi_tilde_legacy_slash_and_hostile_boundaries
func TestEryaURI_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("concurrent_stateless_parse_and_format_race", func(t *testing.T) {
		t.Parallel()
		inputs := []string{
			"erya://ws_01/objects/%E5%95%86%E9%93%BA~A~301~obj:01j9x7k2m9a1b2c3d4e5f6g7h8?version=9#state:open",
			"erya://ws_01/objects/org:mall%2Flease",
			"erya://ws_other/spaces/%2Fops%2Fleasing",
			"erya://ws_01/drafts/active",
			"erya://ws_01/objects/%2e%2e",
		}
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for _, in := range inputs {
					ref, err := domain.ParseEryaURI(in)
					if err == nil {
						_, _ = domain.FormatCanonicalURI(ref)
						_, _ = domain.FormatDisplayURI(ref, "商铺~并发")
						_, _ = ref.CheckLocalWorkspace("ws_01")
					}
				}
			}()
		}
		wg.Wait()
	})

	t.Run("workspace_and_collection_keyspace_isolation", func(t *testing.T) {
		t.Parallel()
		const sharedRawID = "person:wang"
		objWS1, err := domain.ParseEryaURI("erya://ws_01/objects/" + sharedRawID)
		if err != nil {
			t.Fatalf("parse obj ws_01: %v", err)
		}
		objWS2, err := domain.ParseEryaURI("erya://ws_02/objects/" + sharedRawID)
		if err != nil {
			t.Fatalf("parse obj ws_02: %v", err)
		}
		draftWS1, err := domain.ParseEryaURI("erya://ws_01/drafts/" + sharedRawID)
		if err != nil {
			t.Fatalf("parse draft ws_01: %v", err)
		}
		obsWS1, err := domain.ParseEryaURI("erya://ws_01/observations/" + sharedRawID)
		if err != nil {
			t.Fatalf("parse obs ws_01: %v", err)
		}

		// All four must produce distinct canonical URIs and never compare equal.
		seen := make(map[string]struct{}, 4)
		for _, r := range []domain.CanonicalRef{objWS1, objWS2, draftWS1, obsWS1} {
			u, err := domain.FormatCanonicalURI(r)
			if err != nil {
				t.Fatalf("format %+v: %v", r, err)
			}
			if _, dup := seen[u]; dup {
				t.Fatalf("keyspace collision on canonical URI %q", u)
			}
			seen[u] = struct{}{}
		}
		if objWS1.EqualCanonical(objWS2) || objWS1.EqualCanonical(draftWS1) || draftWS1.EqualCanonical(obsWS1) {
			t.Fatalf("distinct workspace/collection refs falsely compared equal")
		}
	})

	t.Run("json_wire_roundtrip_and_bigint_base32_oracle", func(t *testing.T) {
		t.Parallel()
		// Independent math oracle: verify FormatObjectIDFromEntropy matches big.Int base-32 conversion.
		const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"
		samples := [][16]byte{
			{},
			{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1},
			{0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
			{0x01, 0x8f, 0x9c, 0x3a, 0x7b, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb},
			{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
		}
		thirtyTwo := big.NewInt(32)
		for _, entropy := range samples {
			got := domain.FormatObjectIDFromEntropy(entropy)
			n := new(big.Int).SetBytes(entropy[:])
			var want [26]byte
			rem := new(big.Int)
			for i := 25; i >= 0; i-- {
				n.QuoRem(n, thirtyTwo, rem)
				want[i] = alphabet[rem.Int64()]
			}
			wantID := "obj:" + string(want[:])
			if got != wantID {
				t.Fatalf("entropy %x: got %q, independent big.Int oracle wants %q", entropy, got, wantID)
			}
			if !domain.IsCanonicalObjectID(got) {
				t.Fatalf("generated ID %q failed IsCanonicalObjectID", got)
			}
		}

		// JSON wire roundtrip survival.
		orig, err := domain.ParseEryaURI("erya://ws_01/objects/%E7%A7%9F%E8%B5%81~org:mall%2Flease?version=8#primitive:prop:rent")
		if err != nil {
			t.Fatalf("parse orig: %v", err)
		}
		wire, err := json.Marshal(orig)
		if err != nil {
			t.Fatalf("marshal CanonicalRef: %v", err)
		}
		var decoded domain.CanonicalRef
		if err := json.Unmarshal(wire, &decoded); err != nil {
			t.Fatalf("unmarshal CanonicalRef: %v", err)
		}
		if !orig.EqualCanonical(decoded) || decoded.DisplaySlug != "租赁" {
			t.Fatalf("JSON wire roundtrip lost fields: orig=%+v decoded=%+v", orig, decoded)
		}
		canon, err := domain.FormatCanonicalURI(decoded)
		if err != nil || canon != "erya://ws_01/objects/org:mall%2Flease?version=8#primitive:prop:rent" {
			t.Fatalf("post-wire FormatCanonicalURI = (%q, %v)", canon, err)
		}
	})

	t.Run("context_switch_and_alternate_encoding_idempotency", func(t *testing.T) {
		t.Parallel()
		// Alternate percent-encoding case (%2f vs %2F, lowercase vs uppercase UTF-8 hex) must normalize identically.
		u1 := "erya://ws_01/objects/%e5%95%86%e9%93%ba~org:mall%2flease?version=2"
		u2 := "erya://ws_01/objects/%E5%95%86%E9%93%BA~org:mall%2Flease?version=2"
		r1, err := domain.ParseEryaURI(u1)
		if err != nil {
			t.Fatalf("parse u1: %v", err)
		}
		r2, err := domain.ParseEryaURI(u2)
		if err != nil {
			t.Fatalf("parse u2: %v", err)
		}
		if r1 != r2 {
			t.Fatalf("alternate encoding case produced different refs: %+v vs %+v", r1, r2)
		}
		c1, _ := domain.FormatCanonicalURI(r1)
		c2, _ := domain.FormatCanonicalURI(r2)
		if c1 != c2 || c1 != "erya://ws_01/objects/org:mall%2Flease?version=2" {
			t.Fatalf("canonical normalization not idempotent: %q vs %q", c1, c2)
		}

		// Context switch between ws_01 and ws_other on the same URI must never leak IsExternal state.
		for _, ws := range []domain.WorkspaceID{"ws_01", "ws_other", "ws_01"} {
			checked, err := domain.ParseEryaURIForWorkspace(u1, ws)
			if ws == "ws_01" {
				if err != nil || checked.IsExternal {
					t.Fatalf("ws_01 context failed: err=%v external=%v", err, checked.IsExternal)
				}
			} else {
				if !errors.Is(err, domain.ErrURIWorkspaceMismatch) || !checked.IsExternal {
					t.Fatalf("ws_other context failed: err=%v external=%v", err, checked.IsExternal)
				}
			}
		}
	})

	t.Run("chinese_multi_tilde_legacy_slash_and_hostile_boundaries", func(t *testing.T) {
		t.Parallel()
		// Chinese UTF-8 slug with multiple '~' characters: only the LAST '~' separates slug from entity_id.
		ref, err := domain.ParseEryaURI("erya://ws_01/objects/%E4%B8%AD%E6%96%87~%E5%88%AB%E5%90%8D~org:mall%2Flease")
		if err != nil {
			t.Fatalf("parse chinese multi-tilde legacy slash URI: %v", err)
		}
		if ref.DisplaySlug != "中文~别名" {
			t.Fatalf("DisplaySlug = %q, want %q", ref.DisplaySlug, "中文~别名")
		}
		if ref.EntityID != "org:mall/lease" {
			t.Fatalf("EntityID = %q, want %q", ref.EntityID, "org:mall/lease")
		}
		// Ensure single-pass decoding did NOT split on %2F or lose the slash in legacy ID.
		canon, err := domain.FormatCanonicalURI(ref)
		if err != nil || canon != "erya://ws_01/objects/org:mall%2Flease" {
			t.Fatalf("canonical URI = (%q, %v)", canon, err)
		}

		// Boundary-hostile inputs: zero-value CanonicalRef, >4096-byte URI, C1 control char, percent-encoded '~' in entity_id.
		if _, err := domain.FormatCanonicalURI(domain.CanonicalRef{}); !errors.Is(err, domain.ErrInvalidWorkspaceID) {
			t.Fatalf("zero-value CanonicalRef format error = %v, want ErrInvalidWorkspaceID", err)
		}
		oversized := "erya://ws_01/objects/" + strings.Repeat("a", 4100) + "~obj:01j9x7k2m9a1b2c3d4e5f6g7h8"
		if _, err := domain.ParseEryaURI(oversized); !errors.Is(err, domain.ErrInvalidURI) {
			t.Fatalf("oversized URI error = %v, want ErrInvalidURI", err)
		}
		c1Ctrl := "erya://ws_01/objects/person:wang\u0085"
		if _, err := domain.ParseEryaURI(c1Ctrl); !errors.Is(err, domain.ErrURIControlChar) {
			t.Fatalf("C1 control char URI error = %v, want ErrURIControlChar", err)
		}
		encodedTildeInID := "erya://ws_01/objects/person:wang%7Eent-B"
		// Escaped '%7E' must never act as a literal '~' delimiter; decoded '~' inside entity_id is rejected.
		if _, err := domain.ParseEryaURI(encodedTildeInID); !errors.Is(err, domain.ErrInvalidURI) {
			t.Fatalf("encoded tilde inside entity ID must be rejected, got err=%v", err)
		}
		if _, err := domain.ParseEryaURI("erya://ws_01/objects/person:wang~.."); !errors.Is(err, domain.ErrURIDotSegment) {
			t.Fatalf("literal tilde followed by dot segment must be rejected, got err=%v", err)
		}
		if err := domain.ValidateEntityID("person:wang~2"); !errors.Is(err, domain.ErrInvalidURI) {
			t.Fatalf("tilde inside entity ID must be rejected, got err=%v", err)
		}
	})
}

func TestEryaURI_QC072Regressions(t *testing.T) {
	t.Parallel()
	const base = "erya://ws_01/objects/person:wang"
	object := domain.CanonicalRef{WorkspaceID: "ws_01", Kind: domain.ResourceKindObjects, EntityID: "person:wang"}

	t.Run("qc001_legacy_bare_entity_id", func(t *testing.T) {
		t.Parallel()
		_, registered, err := (&catalogdomain.Logic{}).RegisterEntity(catalog.CatalogDomain{}, catalog.RegisterEntityReq{
			EntityID:       "ent-B",
			OwnerSpacePath: "/",
		})
		if err != nil {
			t.Fatalf("RegisterEntity(ent-B): %v", err)
		}
		ref := domain.CanonicalRef{
			WorkspaceID: "ws_01",
			Kind:        domain.ResourceKindObjects,
			EntityID:    registered.Entity.EntityID,
		}
		uri, err := domain.FormatCanonicalURI(ref)
		if err != nil {
			t.Fatalf("FormatCanonicalURI(ent-B): %v", err)
		}
		if uri != "erya://ws_01/objects/ent-B" {
			t.Fatalf("uri = %q, want erya://ws_01/objects/ent-B", uri)
		}
		parsed, err := domain.ParseEryaURI(uri)
		if err != nil || parsed.EntityID != "ent-B" || !ref.EqualCanonical(parsed) {
			t.Fatalf("ParseEryaURI(%q) = (%+v, %v)", uri, parsed, err)
		}
		// Retain strict checks for malformed obj: and dot components.
		if _, err := domain.ParseEryaURI("erya://ws_01/objects/obj:bad"); !errors.Is(err, domain.ErrInvalidObjectID) {
			t.Fatalf("malformed obj: error = %v, want ErrInvalidObjectID", err)
		}
		if _, err := domain.ParseEryaURI("erya://ws_01/objects/ent-B%2F..%2Fsecret"); !errors.Is(err, domain.ErrURIDotSegment) {
			t.Fatalf("dot component in bare legacy ID error = %v, want ErrURIDotSegment", err)
		}
	})

	t.Run("qc002_observation_slash_id", func(t *testing.T) {
		t.Parallel()
		obs := domain.Observation{
			ID:         "obs:crm/lease-301",
			SpacePath:  "/",
			SourceID:   "crm",
			Excerpt:    "Lease signed",
			SourceKind: domain.SourceDirectRecord,
			Author:     protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"},
		}
		ledger, err := domain.AppendObservation(domain.SpaceLedger{}, obs)
		if err != nil {
			t.Fatalf("AppendObservation: %v", err)
		}
		ref := domain.CanonicalRef{
			WorkspaceID:   "ws_01",
			Kind:          domain.ResourceKindObservations,
			ObservationID: ledger.Observations[obs.ID].ID,
		}
		uri, err := domain.FormatCanonicalURI(ref)
		if err != nil {
			t.Fatalf("FormatCanonicalURI(obs:crm/lease-301): %v", err)
		}
		const wantURI = "erya://ws_01/observations/obs:crm%2Flease-301"
		if uri != wantURI {
			t.Fatalf("uri = %q, want %q", uri, wantURI)
		}
		parsed, err := domain.ParseEryaURI(uri)
		if err != nil || parsed.ObservationID != "obs:crm/lease-301" || !ref.EqualCanonical(parsed) {
			t.Fatalf("ParseEryaURI(%q) = (%+v, %v)", uri, parsed, err)
		}
		// Reject unescaped extra path segment and encoded dot components.
		if _, err := domain.ParseEryaURI("erya://ws_01/observations/obs:crm/lease-301"); !errors.Is(err, domain.ErrInvalidURI) {
			t.Fatalf("unescaped observation path error = %v, want ErrInvalidURI", err)
		}
		if _, err := domain.ParseEryaURI("erya://ws_01/observations/obs:crm%2F..%2Flease-301"); !errors.Is(err, domain.ErrURIDotSegment) {
			t.Fatalf("encoded dot component in observation error = %v, want ErrURIDotSegment", err)
		}
	})

	t.Run("qc003_fragment_roundtrip_and_double_encoding", func(t *testing.T) {
		t.Parallel()
		for _, frag := range []string{"primitive:discount%2550", "primitive:discount%25%35%30"} {
			_, err := domain.ParseEryaURI(base + "#" + frag)
			if !errors.Is(err, domain.ErrURIDoubleEncoding) {
				t.Fatalf("ParseEryaURI fragment %q: got %v, want ErrURIDoubleEncoding", frag, err)
			}
			var uriErr *domain.URIError
			if !errors.As(err, &uriErr) || uriErr.Code != domain.URIErrCodeDoubleEncoding {
				t.Fatalf("fragment %q error code = %v, want DOUBLE_ENCODING", frag, err)
			}
		}

		badFrag := object
		badFrag.Fragment = "primitive:discount%50"
		if uri, err := domain.FormatCanonicalURI(badFrag); err == nil {
			t.Fatalf("FormatCanonicalURI accepted residual %%HH fragment as %q", uri)
		}
		if uri, err := domain.FormatDisplayURI(badFrag, "wang"); err == nil {
			t.Fatalf("FormatDisplayURI accepted residual %%HH fragment as %q", uri)
		}

		invalidUTF8 := object
		invalidUTF8.Fragment = "primitive:label" + string([]byte{0xff})
		if uri, err := domain.FormatCanonicalURI(invalidUTF8); err == nil {
			t.Fatalf("FormatCanonicalURI accepted invalid UTF-8 fragment as %q", uri)
		}
		if uri, err := domain.FormatDisplayURI(invalidUTF8, "wang"); err == nil {
			t.Fatalf("FormatDisplayURI accepted invalid UTF-8 fragment as %q", uri)
		}

		// Literal '%' not followed by two hex digits must round-trip cleanly.
		literalPct := object
		literalPct.Fragment = "primitive:50%off"
		uri, err := domain.FormatCanonicalURI(literalPct)
		if err != nil {
			t.Fatalf("FormatCanonicalURI(50%%off): %v", err)
		}
		parsed, err := domain.ParseEryaURI(uri)
		if err != nil || parsed.Fragment != "primitive:50%off" || !literalPct.EqualCanonical(parsed) {
			t.Fatalf("literal percent fragment roundtrip failed: uri=%q parsed=%+v err=%v", uri, parsed, err)
		}
	})

	t.Run("qc004_display_uri_length_cap", func(t *testing.T) {
		t.Parallel()
		// 460 Chinese runes expand beyond 4096 bytes when percent-encoded.
		uri, err := domain.FormatDisplayURI(object, strings.Repeat("商", 460))
		if err == nil {
			if len(uri) > 4096 {
				t.Fatalf("FormatDisplayURI exceeded 4096 bytes: len=%d", len(uri))
			}
			got, parseErr := domain.ParseEryaURI(uri)
			if parseErr != nil || !object.EqualCanonical(got) {
				t.Fatalf("formatted long Chinese display URI (%d bytes) did not round-trip: %+v, %v", len(uri), got, parseErr)
			}
		}

		// ASCII slug at exact 4096-byte cap and 1 byte above cap.
		// Base canonical URI is "erya://ws_01/objects/person:wang" (32 bytes); adding "<slug>~" adds len(slug)+1 bytes.
		exactSlugLen := 4096 - len(base) - 1
		exactURI, err := domain.FormatDisplayURI(object, strings.Repeat("a", exactSlugLen))
		if err != nil {
			t.Fatalf("exact-cap ASCII slug failed: %v", err)
		}
		if len(exactURI) != 4096 {
			t.Fatalf("exact-cap ASCII URI len = %d, want 4096", len(exactURI))
		}
		if got, err := domain.ParseEryaURI(exactURI); err != nil || !object.EqualCanonical(got) {
			t.Fatalf("exact-cap ASCII URI failed reparse: %+v, %v", got, err)
		}

		overURI, err := domain.FormatDisplayURI(object, strings.Repeat("a", exactSlugLen+1))
		if err == nil {
			if len(overURI) > 4096 {
				t.Fatalf("over-cap ASCII URI len = %d, want <= 4096", len(overURI))
			}
			if got, parseErr := domain.ParseEryaURI(overURI); parseErr != nil || !object.EqualCanonical(got) {
				t.Fatalf("over-cap ASCII URI failed reparse: %+v, %v", got, parseErr)
			}
		}
	})

	t.Run("qc005_revision_version_uint64_bounds", func(t *testing.T) {
		t.Parallel()
		const maxUint64 = "18446744073709551615"
		const overUint64 = "18446744073709551616"

		got, err := domain.ParseEryaURI(base + "?version=" + maxUint64)
		if err != nil || got.Version != maxUint64 {
			t.Fatalf("ParseEryaURI(MaxUint64) = (%+v, %v)", got, err)
		}
		maxRef := object
		maxRef.Version = maxUint64
		if uri, err := domain.FormatCanonicalURI(maxRef); err != nil || uri != base+"?version="+maxUint64 {
			t.Fatalf("FormatCanonicalURI(MaxUint64) = (%q, %v)", uri, err)
		}

		for _, badVer := range []string{overUint64, "0"} {
			_, err := domain.ParseEryaURI(base + "?version=" + badVer)
			var uriErr *domain.URIError
			if !errors.Is(err, domain.ErrInvalidURI) || !errors.As(err, &uriErr) || uriErr.Code != domain.URIErrCodeInvalidQuery {
				t.Fatalf("ParseEryaURI(version=%s) = %v, want INVALID_QUERY", badVer, err)
			}
			badRef := object
			badRef.Version = badVer
			_, err = domain.FormatCanonicalURI(badRef)
			if !errors.Is(err, domain.ErrInvalidURI) || !errors.As(err, &uriErr) || uriErr.Code != domain.URIErrCodeInvalidQuery {
				t.Fatalf("FormatCanonicalURI(version=%s) = %v, want INVALID_QUERY", badVer, err)
			}
		}
	})

	t.Run("qc006_encoded_tilde_does_not_retarget_bare_object", func(t *testing.T) {
		t.Parallel()
		const prefix = "erya://ws_01/objects/"
		for _, path := range []string{"person:wang%7Eent-B", "profile~person:wang%7eent-B"} {
			if ref, err := domain.ParseEryaURI(prefix + path); err == nil {
				t.Fatalf("encoded tilde in %q selected object %q; want ErrInvalidURI", path, ref.EntityID)
			} else if !errors.Is(err, domain.ErrInvalidURI) {
				t.Fatalf("encoded tilde in %q error = %v, want ErrInvalidURI", path, err)
			}
		}
		for _, tc := range []struct {
			path     string
			wantSlug string
		}{
			{path: "ent-B", wantSlug: ""},
			{path: "profile~v2~ent-B", wantSlug: "profile~v2"},
		} {
			ref, err := domain.ParseEryaURI(prefix + tc.path)
			if err != nil || ref.EntityID != "ent-B" || ref.DisplaySlug != tc.wantSlug {
				t.Fatalf("ParseEryaURI(%q) = (%+v, %v), want EntityID=ent-B DisplaySlug=%q", tc.path, ref, err, tc.wantSlug)
			}
		}
	})
}
