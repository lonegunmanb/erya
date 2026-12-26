package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const (
	testLocalWS     = domain.WorkspaceID("ws_local01")
	testForeignWS   = domain.WorkspaceID("ws_foreign")
	testObjCanonID  = "obj:01j9x5q7r8s9t0v1w2x3y4z5a6"
	testObjSecretID = "obj:01j9x5q7r8s9t0v1w2x3y4z5b7"
	testObjPubAID   = "obj:01j9x5q7r8s9t0v1w2x3y4z5c8"
	testObjPubBID   = "obj:01j9x5q7r8s9t0v1w2x3y4z5d9"
	testObjTypeID   = "obj:01j9x5q7r8s9t0v1w2x3y4z5e0"
	testObjProcID   = "obj:01j9x5q7r8s9t0v1w2x3y4z5f1"
	testBlobSHA     = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testSecretBlob  = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	testManifestDig = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testSecretManif = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type spyURIBackend struct {
	mu           sync.RWMutex
	cat          domain.CatalogState
	catErr       error
	wikiDocs     map[string]map[uint64]collab.WikiDocument
	draftsByID   map[string]collab.UserDraft
	manifests    map[string]domain.SemanticManifest
	observations map[string]domain.Observation
	blobs        map[string]blob.BlobMeta
	relations    map[string][]server.EntityRelationInput

	catalogCalls atomic.Int64
	wikiCalls    atomic.Int64
	draftCalls   atomic.Int64
	manifestCall atomic.Int64
	obsCalls     atomic.Int64
	blobCalls    atomic.Int64
}

func newSpyURIBackend() *spyURIBackend {
	cat := domain.CatalogState{
		Spaces: map[string]domain.SpaceNode{
			"/": {
				Path:              "/",
				PackageVisibility: domain.VisibilityPublic,
				UserGrants: map[string]domain.PermissionMask{
					"user:admin": domain.PermAll,
					"user:alice": domain.PermRead | domain.PermWrite,
					"user:bob":   domain.PermRead,
				},
			},
			"/public": {
				Path:              "/public",
				PackageVisibility: domain.VisibilityPublic,
				UserGrants: map[string]domain.PermissionMask{
					"user:admin": domain.PermAll,
					"user:alice": domain.PermRead | domain.PermWrite,
					"user:bob":   domain.PermRead,
				},
			},
			"/secret": {
				Path:              "/secret",
				VaultFence:        true,
				PackageVisibility: domain.VisibilityPrivate,
				UserGrants: map[string]domain.PermissionMask{
					"user:admin": domain.PermAll,
				},
			},
		},
		AgentCeilings: map[string]domain.AgentCeiling{
			"agent:helper": {
				AgentID:         "agent:helper",
				MaxPerm:         domain.PermRead | domain.PermWrite,
				AllowedPrefixes: []string{"/public"},
			},
		},
		EntityRegistry: map[string]domain.EntityMeta{
			testObjCanonID: {
				EntityID:       testObjCanonID,
				OwnerSpacePath: "/public",
				Visibility:     domain.VisibilityPublic,
				ObjectKind:     domain.ObjectKindEntity,
			},
			testObjTypeID: {
				EntityID:       testObjTypeID,
				OwnerSpacePath: "/public",
				Visibility:     domain.VisibilityPublic,
				ObjectKind:     domain.ObjectKindType,
			},
			testObjProcID: {
				EntityID:       testObjProcID,
				OwnerSpacePath: "/public",
				Visibility:     domain.VisibilityPublic,
				ObjectKind:     domain.ObjectKindProcessDefinition,
			},
			"proc:secret": {
				EntityID:       "proc:secret",
				OwnerSpacePath: "/secret",
				Visibility:     domain.VisibilityPrivate,
				ObjectKind:     domain.ObjectKindProcessDefinition,
			},
			testObjPubAID: {
				EntityID:       testObjPubAID,
				OwnerSpacePath: "/public",
				Visibility:     domain.VisibilityPublic,
				ObjectKind:     domain.ObjectKindEntity,
			},
			testObjPubBID: {
				EntityID:       testObjPubBID,
				OwnerSpacePath: "/public",
				Visibility:     domain.VisibilityPublic,
				ObjectKind:     domain.ObjectKindEntity,
			},
			testObjSecretID: {
				EntityID:       testObjSecretID,
				OwnerSpacePath: "/secret",
				Visibility:     domain.VisibilityPrivate,
				ObjectKind:     domain.ObjectKindEntity,
			},
		},
		PeerLinks: map[string]domain.PeerLink{
			"link-alpha": {
				LinkID:         "link-alpha",
				SourceEntityID: testObjPubAID,
				TargetEntityID: testObjSecretID,
				Predicate:      "references",
				Status:         domain.PeerLinkActive,
			},
			"link-beta": {
				LinkID:         "link-beta",
				SourceEntityID: testObjPubBID,
				TargetEntityID: testObjSecretID,
				Predicate:      "references",
				Status:         domain.PeerLinkActive,
			},
			"link-revoked": {
				LinkID:         "link-revoked",
				SourceEntityID: testObjPubAID,
				TargetEntityID: testObjSecretID,
				Predicate:      "legacy_ref",
				Status:         domain.PeerLinkRevoked,
			},
			"link-pub": {
				LinkID:         "link-pub",
				SourceEntityID: testObjCanonID,
				TargetEntityID: testObjPubAID,
				Predicate:      "related_to",
				Status:         domain.PeerLinkActive,
			},
		},
	}
	return &spyURIBackend{
		cat: cat,
		wikiDocs: map[string]map[uint64]collab.WikiDocument{
			testObjCanonID: {
				1: {EntityID: testObjCanonID, Version: 1, ContentMarkdown: "# Unit 301 Draft"},
				2: {EntityID: testObjCanonID, Version: 2, ContentMarkdown: "# Unit 301 Shop"},
			},
			testObjSecretID: {
				1: {EntityID: testObjSecretID, Version: 1, ContentMarkdown: "# Top Secret Vault Plan"},
			},
			testObjPubAID: {
				1: {EntityID: testObjPubAID, Version: 1, ContentMarkdown: "# Public Node A"},
			},
			testObjPubBID: {
				1: {EntityID: testObjPubBID, Version: 1, ContentMarkdown: "# Public Node B"},
			},
		},
		draftsByID: map[string]collab.UserDraft{
			"draft-alice-1": {
				DraftID:     "draft-alice-1",
				OwnerUserID: "user:alice",
				EntityID:    testObjCanonID,
				DraftRev:    3,
			},
			"draft-alice-2": {
				DraftID:     "draft-alice-2",
				OwnerUserID: "user:alice",
				EntityID:    testObjPubAID,
				DraftRev:    1,
			},
			"draft-admin-secret": {
				DraftID:     "draft-admin-secret",
				OwnerUserID: "user:admin",
				EntityID:    testObjSecretID,
				DraftRev:    2,
			},
		},
		manifests: map[string]domain.SemanticManifest{
			testManifestDig: {
				ProcessDefID:   testObjProcID,
				Version:        1,
				SemanticDigest: testManifestDig,
			},
			testSecretManif: {
				ProcessDefID:   "proc:secret",
				Version:        1,
				SemanticDigest: testSecretManif,
			},
		},
		observations: map[string]domain.Observation{
			"obs:public-1": {
				ID:        "obs:public-1",
				SpacePath: "/public",
			},
			"obs:secret-1": {
				ID:        "obs:secret-1",
				SpacePath: "/secret",
			},
		},
		blobs: map[string]blob.BlobMeta{
			testBlobSHA: {
				BlobID:      testBlobSHA,
				SpacePath:   "/public",
				Visibility:  domain.VisibilityPublic,
				Filename:    "floorplan.png",
				ContentType: "image/png",
				SizeBytes:   2048,
			},
			testSecretBlob: {
				BlobID:      testSecretBlob,
				SpacePath:   "/secret",
				Visibility:  domain.VisibilityPrivate,
				Filename:    "secret.pdf",
				ContentType: "application/pdf",
				SizeBytes:   4096,
			},
		},
		relations: map[string][]server.EntityRelationInput{
			testObjCanonID: {
				{SourceEntityID: testObjCanonID, TargetEntityID: testObjTypeID, Predicate: "instance_of"},
				{SourceEntityID: testObjCanonID, TargetEntityID: testObjPubAID, Predicate: "related_to", LinkID: "link-pub"},
				{SourceEntityID: testObjCanonID, TargetEntityID: testObjSecretID, Predicate: "hidden_local_edge"},
			},
			testObjPubAID: {
				{SourceEntityID: testObjPubAID, TargetEntityID: testObjSecretID, Predicate: "references", LinkID: "link-alpha"},
				{SourceEntityID: testObjPubAID, TargetEntityID: testObjSecretID, Predicate: "legacy_ref", LinkID: "link-revoked"},
				{SourceEntityID: testObjPubAID, TargetEntityID: testObjSecretID, Predicate: "unlinked_secret"},
			},
			testObjPubBID: {
				{SourceEntityID: testObjPubBID, TargetEntityID: testObjSecretID, Predicate: "references", LinkID: "link-beta"},
			},
		},
	}
}

func (b *spyURIBackend) GetCatalogSnapshot(_ context.Context, _ protocol.CallerPrincipal) (domain.CatalogState, error) {
	b.catalogCalls.Add(1)
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.catErr != nil {
		return domain.CatalogState{}, b.catErr
	}
	return b.cat, nil
}

func (b *spyURIBackend) GetWikiDocument(_ context.Context, entityID string, version uint64) (collab.WikiDocument, error) {
	b.wikiCalls.Add(1)
	b.mu.RLock()
	defer b.mu.RUnlock()
	versions, ok := b.wikiDocs[entityID]
	if !ok {
		return collab.WikiDocument{}, collab.ErrNotFound
	}
	if version == 0 {
		var latest collab.WikiDocument
		for v, doc := range versions {
			if v >= latest.Version {
				latest = doc
			}
		}
		if latest.Version == 0 {
			return collab.WikiDocument{}, collab.ErrNotFound
		}
		return latest, nil
	}
	doc, ok := versions[version]
	if !ok {
		return collab.WikiDocument{}, collab.ErrNotFound
	}
	return doc, nil
}

func (b *spyURIBackend) GetUserDraftByID(_ context.Context, draftID string) (collab.UserDraft, error) {
	b.draftCalls.Add(1)
	b.mu.RLock()
	defer b.mu.RUnlock()
	d, ok := b.draftsByID[draftID]
	if !ok {
		return collab.UserDraft{}, collab.ErrNotFound
	}
	return d, nil
}

func (b *spyURIBackend) ListUserDrafts(_ context.Context, ownerUserID string) ([]collab.UserDraft, error) {
	b.draftCalls.Add(1)
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]collab.UserDraft, 0)
	for _, d := range b.draftsByID {
		if d.OwnerUserID == ownerUserID {
			out = append(out, d)
		}
	}
	return out, nil
}

func (b *spyURIBackend) GetManifestByDigest(_ context.Context, _ domain.CatalogState, digest string) (domain.SemanticManifest, bool, error) {
	b.manifestCall.Add(1)
	b.mu.RLock()
	defer b.mu.RUnlock()
	m, ok := b.manifests[digest]
	return m, ok, nil
}

func (b *spyURIBackend) LookupObservation(_ context.Context, _ domain.CatalogState, _ protocol.CallerPrincipal, obsID string) (domain.Observation, bool, error) {
	b.obsCalls.Add(1)
	b.mu.RLock()
	defer b.mu.RUnlock()
	obs, ok := b.observations[obsID]
	return obs, ok, nil
}

func (b *spyURIBackend) LookupBlobsBySHA256(_ context.Context, sha256Hex string) ([]blob.BlobMeta, error) {
	b.blobCalls.Add(1)
	b.mu.RLock()
	defer b.mu.RUnlock()
	meta, ok := b.blobs[sha256Hex]
	if !ok {
		return nil, nil
	}
	return []blob.BlobMeta{meta}, nil
}

func (b *spyURIBackend) ListEntityRelations(
	_ context.Context,
	_ domain.CatalogState,
	_ protocol.CallerPrincipal,
	entityID string,
) ([]server.EntityRelationInput, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return append([]server.EntityRelationInput(nil), b.relations[entityID]...), nil
}

func (b *spyURIBackend) totalCalls() int64 {
	return b.catalogCalls.Load() + b.wikiCalls.Load() + b.draftCalls.Load() +
		b.manifestCall.Load() + b.obsCalls.Load() + b.blobCalls.Load()
}

func userAuthCtx(userID string) server.AuthContext {
	return server.AuthContext{
		ActualPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: userID},
		OwnerUserID:     userID,
		Now:             time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
	}
}

func delegatedAgentAuthCtx(agentID, ownerUserID, draftID string, expiresAt time.Time, revokedAt *time.Time) server.AuthContext {
	cred := &collab.DelegationCredential{
		DelegationID: "dlg-1",
		OwnerUserID:  ownerUserID,
		AgentID:      agentID,
		Scopes:       []collab.DelegationScope{collab.DelegationScopeDraftRead},
		DraftID:      draftID,
		ExpiresAt:    expiresAt,
		RevokedAt:    revokedAt,
	}
	return server.AuthContext{
		ActualPrincipal: protocol.CallerPrincipal{
			Kind:           protocol.PrincipalAgent,
			IdentityID:     agentID,
			OnBehalfOfUser: ownerUserID,
		},
		OwnerUserID:            ownerUserID,
		DelegationID:           cred.DelegationID,
		Delegation:             cred,
		DelegationTokenPresent: true,
		Now:                    time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
	}
}

func TestURIResolver_ResolvesAllSevenCollections(t *testing.T) {
	t.Parallel()
	backend := newSpyURIBackend()
	resolver, err := server.NewURIResolver(testLocalWS, backend)
	if err != nil {
		t.Fatalf("NewURIResolver: %v", err)
	}
	ctx := context.Background()
	alice := userAuthCtx("user:alice")

	t.Run("resolves_authorized_uris_across_objects_versions_manifests_blobs_and_drafts", func(t *testing.T) {
		// 1. Object with stale display slug normalizes to canonical URI and returns current display_uri.
		objRes, err := resolver.Resolve(ctx, alice, "erya://ws_local01/objects/renamed-old-slug~"+testObjCanonID+"?version=2#primitive:p1")
		if err != nil {
			t.Fatalf("resolve object: %v", err)
		}
		wantCanon := "erya://ws_local01/objects/" + testObjCanonID + "?version=2#primitive:p1"
		wantDisplay := "erya://ws_local01/objects/Unit-301-Shop~" + testObjCanonID + "?version=2#primitive:p1"
		if objRes.CanonicalURI != wantCanon {
			t.Fatalf("object CanonicalURI = %q, want %q", objRes.CanonicalURI, wantCanon)
		}
		if objRes.DisplayURI != wantDisplay {
			t.Fatalf("object DisplayURI = %q, want %q", objRes.DisplayURI, wantDisplay)
		}
		if objRes.OwnerSpacePath != "/public" || objRes.ObjectKind != domain.ObjectKindEntity || objRes.Title != "Unit 301 Shop" {
			t.Fatalf("unexpected object metadata: %+v", objRes)
		}

		// 2. Space
		spaceRes, err := resolver.Resolve(ctx, alice, "erya://ws_local01/spaces/%2Fpublic")
		if err != nil {
			t.Fatalf("resolve space: %v", err)
		}
		if spaceRes.Kind != domain.ResourceKindSpaces || spaceRes.SpacePath != "/public" {
			t.Fatalf("unexpected space resolution: %+v", spaceRes)
		}

		// 3. Draft by ID
		draftRes, err := resolver.Resolve(ctx, alice, "erya://ws_local01/drafts/draft-alice-1")
		if err != nil {
			t.Fatalf("resolve draft: %v", err)
		}
		if draftRes.Kind != domain.ResourceKindDrafts || draftRes.DraftID != "draft-alice-1" || draftRes.DraftRev != 3 {
			t.Fatalf("unexpected draft resolution: %+v", draftRes)
		}

		// 4. Active drafts (owner sees both; single-draft delegated agent sees only scoped draft).
		activeRes, err := resolver.Resolve(ctx, alice, "erya://ws_local01/drafts/active")
		if err != nil {
			t.Fatalf("resolve active drafts: %v", err)
		}
		if len(activeRes.ActiveDrafts) != 2 {
			t.Fatalf("alice active drafts = %d, want 2", len(activeRes.ActiveDrafts))
		}
		delegated := delegatedAgentAuthCtx("agent:helper", "user:alice", "draft-alice-1", time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC), nil)
		agentActive, err := resolver.Resolve(ctx, delegated, "erya://ws_local01/drafts/active")
		if err != nil {
			t.Fatalf("resolve delegated active drafts: %v", err)
		}
		if len(agentActive.ActiveDrafts) != 1 || agentActive.ActiveDrafts[0].DraftID != "draft-alice-1" {
			t.Fatalf("delegated active drafts = %+v, want only draft-alice-1", agentActive.ActiveDrafts)
		}

		// 5. Manifest
		manRes, err := resolver.Resolve(ctx, alice, "erya://ws_local01/manifests/"+testManifestDig)
		if err != nil {
			t.Fatalf("resolve manifest: %v", err)
		}
		if manRes.Kind != domain.ResourceKindManifests || manRes.ProcessDefID != testObjProcID || manRes.ManifestVersion != 1 {
			t.Fatalf("unexpected manifest resolution: %+v", manRes)
		}

		// 6. Observation
		obsRes, err := resolver.Resolve(ctx, alice, "erya://ws_local01/observations/obs:public-1")
		if err != nil {
			t.Fatalf("resolve observation: %v", err)
		}
		if obsRes.Kind != domain.ResourceKindObservations || obsRes.ObservationID != "obs:public-1" || obsRes.SpacePath != "/public" {
			t.Fatalf("unexpected observation resolution: %+v", obsRes)
		}

		// 7. Blob
		blobRes, err := resolver.Resolve(ctx, alice, "erya://ws_local01/blobs/"+testBlobSHA)
		if err != nil {
			t.Fatalf("resolve blob: %v", err)
		}
		if blobRes.Kind != domain.ResourceKindBlobs || blobRes.BlobSHA256 != testBlobSHA || blobRes.ContentType != "image/png" {
			t.Fatalf("unexpected blob resolution: %+v", blobRes)
		}
	})
}

func TestJSONLD_ExportsCanonicalIDAndNodeRefs(t *testing.T) {
	t.Parallel()
	backend := newSpyURIBackend()
	resolver, err := server.NewURIResolver(testLocalWS, backend)
	if err != nil {
		t.Fatalf("NewURIResolver: %v", err)
	}
	exporter, err := server.NewJSONLDExporter(resolver, backend)
	if err != nil {
		t.Fatalf("NewJSONLDExporter: %v", err)
	}

	t.Run("exports_valid_jsonld_with_canonical_id_and_node_ref_in_space", func(t *testing.T) {
		doc, err := exporter.ExportEntity(context.Background(), userAuthCtx("user:bob"), testObjCanonID)
		if err != nil {
			t.Fatalf("ExportEntity: %v", err)
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		idVal, _ := decoded["@id"].(string)
		wantID := "erya://ws_local01/objects/" + testObjCanonID
		if idVal != wantID {
			t.Fatalf("@id = %q, want %q", idVal, wantID)
		}
		if strings.Contains(idVal, "~") {
			t.Fatalf("@id must not contain display slug: %q", idVal)
		}
		inSpace, ok := decoded["erya:inSpace"].(map[string]any)
		if !ok || inSpace["@id"] != "erya://ws_local01/spaces/%2Fpublic" {
			t.Fatalf("erya:inSpace must be a node reference object, got %#v", decoded["erya:inSpace"])
		}
		rdfTypes, ok := decoded["rdf:type"].([]any)
		if !ok || len(rdfTypes) != 2 {
			t.Fatalf("rdf:type = %#v, want 2 node reference objects", decoded["rdf:type"])
		}
		for _, item := range rdfTypes {
			refObj, ok := item.(map[string]any)
			if !ok || strings.TrimSpace(refObj["@id"].(string)) == "" {
				t.Fatalf("rdf:type entry must be node reference object, got %#v", item)
			}
		}
		if decoded["rdfs:label"] != "Unit 301 Shop" {
			t.Fatalf("rdfs:label = %#v, want %q", decoded["rdfs:label"], "Unit 301 Shop")
		}
		if decoded["erya:objectKind"] != string(domain.ObjectKindEntity) {
			t.Fatalf("erya:objectKind = %#v, want %q", decoded["erya:objectKind"], domain.ObjectKindEntity)
		}
		// Unlinked secret relation on testObjCanonID must be pruned completely (zero secret ID leakage).
		if strings.Contains(string(raw), testObjSecretID) {
			t.Fatalf("JSON-LD export leaked unauthorized entity ID: %s", string(raw))
		}
		if len(doc.Relations) != 1 || doc.Relations[0].Target.ID != "erya://ws_local01/objects/"+testObjPubAID {
			t.Fatalf("unexpected exported relations: %+v", doc.Relations)
		}
	})
}

func TestURIResolver_UnauthorizedDirectResolveIndistinguishableFromNotFound(t *testing.T) {
	t.Parallel()
	backend := newSpyURIBackend()
	resolver, err := server.NewURIResolver(testLocalWS, backend)
	if err != nil {
		t.Fatalf("NewURIResolver: %v", err)
	}
	exporter, err := server.NewJSONLDExporter(resolver, backend)
	if err != nil {
		t.Fatalf("NewJSONLDExporter: %v", err)
	}

	router := chi.NewRouter()
	router.Get("/api/v1/resolve", func(w http.ResponseWriter, r *http.Request) {
		authCtx, _ := server.AuthContextFromContext(r.Context())
		res, err := resolver.Resolve(r.Context(), authCtx, r.URL.Query().Get("uri"))
		if err != nil {
			server.WriteURIResolveError(w, err)
			return
		}
		server.WriteJSON(w, http.StatusOK, res)
	})
	router.Get("/api/v1/entities/{entityID}/export.jsonld", func(w http.ResponseWriter, r *http.Request) {
		authCtx, _ := server.AuthContextFromContext(r.Context())
		doc, err := exporter.ExportEntity(r.Context(), authCtx, chi.URLParam(r, "entityID"))
		if err != nil {
			server.WriteURIResolveError(w, err)
			return
		}
		w.Header().Set("Content-Type", server.JSONLDContentType)
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(doc)
	})

	doGet := func(authCtx server.AuthContext, path string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = req.WithContext(server.WithAuthContext(req.Context(), authCtx))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	bob := userAuthCtx("user:bob")
	unbondedAgent := server.AuthContext{
		ActualPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:helper"},
		Now:             time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
	}

	cases := []struct {
		name            string
		authCtx         server.AuthContext
		unauthorizedURL string
		missingURL      string
	}{
		{
			name:            "object",
			authCtx:         bob,
			unauthorizedURL: "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/objects/"+testObjSecretID),
			missingURL:      "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/objects/obj:01j9x5q7r8s9t0v1w2x3y4z5z9"),
		},
		{
			name:            "object_version",
			authCtx:         bob,
			unauthorizedURL: "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/objects/"+testObjSecretID+"?version=1"),
			missingURL:      "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/objects/"+testObjCanonID+"?version=99"),
		},
		{
			name:            "space",
			authCtx:         bob,
			unauthorizedURL: "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/spaces/%2Fsecret"),
			missingURL:      "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/spaces/%2Fnonexistent"),
		},
		{
			name:            "manifest",
			authCtx:         bob,
			unauthorizedURL: "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/manifests/"+testSecretManif),
			missingURL:      "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/manifests/sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"),
		},
		{
			name:            "observation",
			authCtx:         bob,
			unauthorizedURL: "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/observations/obs:secret-1"),
			missingURL:      "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/observations/obs:missing-1"),
		},
		{
			name:            "blob",
			authCtx:         bob,
			unauthorizedURL: "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/blobs/"+testSecretBlob),
			missingURL:      "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/blobs/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"),
		},
		{
			name:            "draft_other_user",
			authCtx:         bob,
			unauthorizedURL: "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/drafts/draft-alice-1"),
			missingURL:      "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/drafts/draft-does-not-exist"),
		},
		{
			name:            "draft_unbonded_agent",
			authCtx:         unbondedAgent,
			unauthorizedURL: "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/drafts/draft-alice-1"),
			missingURL:      "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/drafts/draft-does-not-exist"),
		},
		{
			name:            "jsonld_export",
			authCtx:         bob,
			unauthorizedURL: "/api/v1/entities/" + testObjSecretID + "/export.jsonld",
			missingURL:      "/api/v1/entities/obj:01j9x5q7r8s9t0v1w2x3y4z5z9/export.jsonld",
		},
	}

	for _, tc := range cases {
		t.Run("unauthorized_direct_resolve_indistinguishable_from_not_found/"+tc.name, func(t *testing.T) {
			unauthStatus, unauthBody := doGet(tc.authCtx, tc.unauthorizedURL)
			missStatus, missBody := doGet(tc.authCtx, tc.missingURL)
			if unauthStatus != http.StatusNotFound || missStatus != http.StatusNotFound {
				t.Fatalf("statuses = (%d, %d), want (404, 404)", unauthStatus, missStatus)
			}
			if unauthBody != missBody {
				t.Fatalf("response bodies differ!\nunauthorized: %s\nmissing:      %s", unauthBody, missBody)
			}
			for _, forbidden := range []string{"/secret", "Top Secret", testObjSecretID, "object_kind", "owner_space_path"} {
				if strings.Contains(unauthBody, forbidden) {
					t.Fatalf("unauthorized response leaked %q: %s", forbidden, unauthBody)
				}
			}
		})
	}
}

func TestWorkspaceMetadata_InitLoadAndImmutableConflict(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// 1. Fresh initialization generates a durable 128-bit workspace_id.
	generated, err := server.InitOrLoadWorkspaceID(dir, "", false)
	if err != nil {
		t.Fatalf("InitOrLoadWorkspaceID(fresh): %v", err)
	}
	if err := generated.Validate(); err != nil || !strings.HasPrefix(string(generated), "ws_") {
		t.Fatalf("unexpected generated workspace_id: %q (err=%v)", generated, err)
	}

	// 2. Subsequent startup without configured ID reloads the exact same immutable ID.
	reloaded, err := server.InitOrLoadWorkspaceID(dir, "", false)
	if err != nil {
		t.Fatalf("InitOrLoadWorkspaceID(reload): %v", err)
	}
	if reloaded != generated {
		t.Fatalf("reloaded workspace_id = %q, want %q", reloaded, generated)
	}

	// 3. Matching configured ID succeeds.
	matched, err := server.InitOrLoadWorkspaceID(dir, generated, false)
	if err != nil || matched != generated {
		t.Fatalf("InitOrLoadWorkspaceID(matching) = (%q, %v), want (%q, nil)", matched, err, generated)
	}

	// 4. Conflicting configured ID is rejected to preserve workspace immutability.
	if _, err := server.InitOrLoadWorkspaceID(dir, testForeignWS, false); !errors.Is(err, server.ErrWorkspaceIDConflict) {
		t.Fatalf("InitOrLoadWorkspaceID(conflict) err = %v, want ErrWorkspaceIDConflict", err)
	}

	// 5. Ephemeral mode ignores disk metadata and uses configured or default ID.
	ephemDir := filepath.Join(dir, "ephem")
	ephemID, err := server.InitOrLoadWorkspaceID(ephemDir, testLocalWS, true)
	if err != nil || ephemID != testLocalWS {
		t.Fatalf("InitOrLoadWorkspaceID(ephemeral) = (%q, %v), want (%q, nil)", ephemID, err, testLocalWS)
	}
}

// TestURIResolver_Adversarial exercises all 5 adversarial probes:
//   - Probe 1 (Sibling Entrypoints & Concurrency): concurrent_resolve_redact_and_export_race
//   - Probe 2 (Shared Container / Key-Space & Cross-Workspace Collision): opaque_anti_correlation_inference_and_cross_workspace_rejection
//   - Probe 3 (Independent Oracles & Lifecycle Survival): zero_backend_calls_on_foreign_or_malformed_uris
//   - Probe 4 (Fault-Rollback Purity & Principal Switch): principal_switch_and_backend_fault_isolation
//   - Probe 5 (Zero-Bypass External Seam & Production Assembly): real_server_http_seam_and_hostile_inputs
func TestURIResolver_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("opaque_anti_correlation_inference_and_cross_workspace_rejection", func(t *testing.T) {
		backend := newSpyURIBackend()
		resolver, err := server.NewURIResolver(testLocalWS, backend)
		if err != nil {
			t.Fatalf("NewURIResolver: %v", err)
		}
		exporter, err := server.NewJSONLDExporter(resolver, backend)
		if err != nil {
			t.Fatalf("NewJSONLDExporter: %v", err)
		}
		bob := userAuthCtx("user:bob")

		// Two public entities point to the SAME secret entity via distinct active PeerLinks.
		docA, err := exporter.ExportEntity(context.Background(), bob, testObjPubAID)
		if err != nil {
			t.Fatalf("ExportEntity(pubA): %v", err)
		}
		docB, err := exporter.ExportEntity(context.Background(), bob, testObjPubBID)
		if err != nil {
			t.Fatalf("ExportEntity(pubB): %v", err)
		}
		rawA, _ := json.Marshal(docA)
		rawB, _ := json.Marshal(docB)

		// Hard gate: secret entity stable ID and minimal erya:// URI must NEVER appear.
		for _, payload := range []string{string(rawA), string(rawB)} {
			if strings.Contains(payload, testObjSecretID) {
				t.Fatalf("anti-inference breach: secret entity ID leaked in %s", payload)
			}
			if strings.Contains(payload, "erya://ws_local01/objects/"+testObjSecretID) {
				t.Fatalf("anti-inference breach: minimal canonical URI leaked in %s", payload)
			}
		}
		// pubA had 3 edges to secret: active link-alpha (opaque), revoked link-revoked (pruned), unlinked (pruned).
		if len(docA.Relations) != 1 {
			t.Fatalf("pubA relations = %+v, want exactly 1 opaque relation (revoked & unlinked pruned)", docA.Relations)
		}
		if len(docB.Relations) != 1 {
			t.Fatalf("pubB relations = %+v, want exactly 1 opaque relation", docB.Relations)
		}
		tokA := docA.Relations[0].Target.ID
		tokB := docB.Relations[0].Target.ID
		if tokA != "opaque:link-alpha" || tokB != "opaque:link-beta" {
			t.Fatalf("opaque tokens = (%q, %q), want (opaque:link-alpha, opaque:link-beta)", tokA, tokB)
		}
		if tokA == tokB {
			t.Fatalf("opaque tokens must differ across links to prevent correlation inference")
		}
		if !docA.Relations[0].Target.Redacted || docA.Relations[0].Target.Label != server.RedactedLabel {
			t.Fatalf("opaque target metadata incomplete: %+v", docA.Relations[0].Target)
		}

		// Cross-workspace rejection: same entity ID under foreign workspace must NEVER hit local record.
		before := backend.totalCalls()
		_, err = resolver.Resolve(context.Background(), userAuthCtx("user:admin"), "erya://"+string(testForeignWS)+"/objects/"+testObjCanonID)
		if !errors.Is(err, domain.ErrURIWorkspaceMismatch) {
			t.Fatalf("foreign workspace resolve err = %v, want ErrURIWorkspaceMismatch", err)
		}
		if after := backend.totalCalls(); after != before {
			t.Fatalf("foreign workspace URI triggered %d backend calls, want 0", after-before)
		}
	})

	t.Run("zero_backend_calls_on_foreign_or_malformed_uris", func(t *testing.T) {
		backend := newSpyURIBackend()
		resolver, err := server.NewURIResolver(testLocalWS, backend)
		if err != nil {
			t.Fatalf("NewURIResolver: %v", err)
		}
		admin := userAuthCtx("user:admin")
		hostile := []string{
			"",
			"http://ws_local01/objects/" + testObjCanonID,
			"erya://ws_local01/objects/../" + testObjCanonID,
			"erya://ws_local01/objects/%2e%2e",
			"erya://ws_local01/objects/a%252fb",
			"erya://ws_local01/objects/bad\x00id",
			"erya://ws_foreign/objects/" + testObjCanonID,
		}
		for _, uri := range hostile {
			if _, err := resolver.Resolve(context.Background(), admin, uri); err == nil {
				t.Fatalf("expected error for hostile URI %q", uri)
			}
		}
		if calls := backend.totalCalls(); calls != 0 {
			t.Fatalf("hostile URIs triggered %d backend calls, want 0", calls)
		}
	})

	t.Run("principal_switch_and_backend_fault_isolation", func(t *testing.T) {
		backend := newSpyURIBackend()
		resolver, err := server.NewURIResolver(testLocalWS, backend)
		if err != nil {
			t.Fatalf("NewURIResolver: %v", err)
		}
		ctx := context.Background()

		// Admin can resolve secret object.
		if _, err := resolver.Resolve(ctx, userAuthCtx("user:admin"), "erya://ws_local01/objects/"+testObjSecretID); err != nil {
			t.Fatalf("admin resolve secret failed: %v", err)
		}
		// Immediately switching to bob must fail closed with indistinguishable 404.
		var resolveErr *server.URIResolveError
		_, err = resolver.Resolve(ctx, userAuthCtx("user:bob"), "erya://ws_local01/objects/"+testObjSecretID)
		if !errors.As(err, &resolveErr) || resolveErr.Status != http.StatusNotFound || resolveErr.Code != server.ErrCodeResourceNotFound {
			t.Fatalf("bob resolve secret err = %v, want 404 NOT_FOUND", err)
		}
		// Revoked delegation must fail closed with indistinguishable 404.
		revokedAt := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)
		revokedAgent := delegatedAgentAuthCtx("agent:helper", "user:alice", "draft-alice-1", time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC), &revokedAt)
		_, err = resolver.Resolve(ctx, revokedAgent, "erya://ws_local01/drafts/draft-alice-1")
		if !errors.As(err, &resolveErr) || resolveErr.Status != http.StatusNotFound {
			t.Fatalf("revoked delegation draft err = %v, want 404 NOT_FOUND", err)
		}
		// Injected backend fault returns 500 without leaking raw backend error text.
		backend.mu.Lock()
		backend.catErr = errors.New("sensitive internal db connection string")
		backend.mu.Unlock()
		_, err = resolver.Resolve(ctx, userAuthCtx("user:admin"), "erya://ws_local01/objects/"+testObjCanonID)
		if !errors.As(err, &resolveErr) || resolveErr.Status != http.StatusInternalServerError {
			t.Fatalf("backend fault err = %v, want 500", err)
		}
		if strings.Contains(resolveErr.Message, "sensitive internal") {
			t.Fatalf("backend fault leaked internal message: %q", resolveErr.Message)
		}
	})

	t.Run("concurrent_resolve_redact_and_export_race", func(t *testing.T) {
		backend := newSpyURIBackend()
		resolver, err := server.NewURIResolver(testLocalWS, backend)
		if err != nil {
			t.Fatalf("NewURIResolver: %v", err)
		}
		exporter, err := server.NewJSONLDExporter(resolver, backend)
		if err != nil {
			t.Fatalf("NewJSONLDExporter: %v", err)
		}
		ctx := context.Background()
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				if idx%2 == 0 {
					_, _ = resolver.Resolve(ctx, userAuthCtx("user:alice"), "erya://ws_local01/objects/slug-a~"+testObjCanonID)
					_, _ = exporter.ExportEntity(ctx, userAuthCtx("user:bob"), testObjPubAID)
				} else {
					_, _ = resolver.Resolve(ctx, userAuthCtx("user:bob"), "erya://ws_local01/objects/"+testObjSecretID)
					_, _ = exporter.ExportEntity(ctx, userAuthCtx("user:bob"), testObjPubBID)
				}
			}(i)
		}
		wg.Wait()
	})

	t.Run("real_server_http_seam_and_hostile_inputs", func(t *testing.T) {
		f := newWikiFixture(t)
		srv, err := server.NewServer(f.actor, server.Options{
			CollabStore: f.store,
			StateDir:    t.TempDir(),
			WorkspaceID: testLocalWS,
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer srv.Close()
		if srv.WorkspaceID() != testLocalWS {
			t.Fatalf("Server.WorkspaceID() = %q, want %q", srv.WorkspaceID(), testLocalWS)
		}

		doAdmin := func(path string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set(server.HeaderPrincipalKind, string(protocol.PrincipalUser))
			req.Header.Set(server.HeaderIdentityID, "user:admin")
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			return rec
		}
		doAlice := func(path string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set(server.HeaderPrincipalKind, string(protocol.PrincipalUser))
			req.Header.Set(server.HeaderIdentityID, "user:alice")
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			return rec
		}

		// 1. Resolve existing space /a via real HTTP router.
		rec := doAdmin("/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/spaces/%2Fa"))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/resolve(space) = %d: %s", rec.Code, rec.Body.String())
		}
		var resolved server.ResolvedResource
		if err := json.Unmarshal(rec.Body.Bytes(), &resolved); err != nil {
			t.Fatalf("decode resolved space: %v", err)
		}
		if resolved.CanonicalURI != "erya://ws_local01/spaces/%2Fa" {
			t.Fatalf("CanonicalURI = %q, want erya://ws_local01/spaces/%%2Fa", resolved.CanonicalURI)
		}

		// 2. Resolve existing entity with stale display slug via real HTTP router.
		objRec := doAdmin("/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/objects/old-name~"+wikiPage))
		if objRec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/resolve(object) = %d: %s", objRec.Code, objRec.Body.String())
		}
		var objResolved server.ResolvedResource
		if err := json.Unmarshal(objRec.Body.Bytes(), &objResolved); err != nil {
			t.Fatalf("decode resolved object: %v", err)
		}
		if objResolved.CanonicalURI != "erya://ws_local01/objects/"+wikiPage {
			t.Fatalf("object CanonicalURI = %q, want erya://ws_local01/objects/%s", objResolved.CanonicalURI, wikiPage)
		}

		// 3. Export existing entity as JSON-LD 1.1 via real HTTP router.
		ldRec := doAdmin("/api/v1/entities/" + wikiPage + "/export.jsonld")
		if ldRec.Code != http.StatusOK {
			t.Fatalf("GET export.jsonld = %d: %s", ldRec.Code, ldRec.Body.String())
		}
		if ct := ldRec.Header().Get("Content-Type"); ct != server.JSONLDContentType {
			t.Fatalf("export.jsonld Content-Type = %q, want %q", ct, server.JSONLDContentType)
		}
		var ldDoc server.JSONLDDocument
		if err := json.Unmarshal(ldRec.Body.Bytes(), &ldDoc); err != nil {
			t.Fatalf("decode JSON-LD: %v", err)
		}
		if ldDoc.ID != "erya://ws_local01/objects/"+wikiPage || ldDoc.InSpace.ID != "erya://ws_local01/spaces/%2Fa" {
			t.Fatalf("unexpected JSON-LD doc: %+v", ldDoc)
		}

		// 4. Unauthorized vault space vs missing space must be byte-for-byte indistinguishable.
		vaultRec := doAlice("/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/spaces/%2Fvault"))
		missRec := doAlice("/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_local01/spaces/%2Fmissing"))
		if vaultRec.Code != http.StatusNotFound || missRec.Code != http.StatusNotFound || vaultRec.Body.String() != missRec.Body.String() {
			t.Fatalf("vault vs missing mismatch: (%d %q) vs (%d %q)", vaultRec.Code, vaultRec.Body.String(), missRec.Code, missRec.Body.String())
		}

		// 5. Foreign workspace via real HTTP router returns 400 WORKSPACE_MISMATCH.
		foreignRec := doAdmin("/api/v1/resolve?uri=" + url.QueryEscape("erya://ws_foreign/spaces/%2Fa"))
		if foreignRec.Code != http.StatusBadRequest {
			t.Fatalf("foreign workspace status = %d, want 400: %s", foreignRec.Code, foreignRec.Body.String())
		}
		if !strings.Contains(foreignRec.Body.String(), domain.URIErrCodeWorkspaceMismatch) {
			t.Fatalf("foreign workspace body = %s, want %s", foreignRec.Body.String(), domain.URIErrCodeWorkspaceMismatch)
		}

		// 6. JSON-LD export on missing entity via real HTTP router returns 404 NOT_FOUND.
		exportRec := doAdmin("/api/v1/entities/obj:01j9x5q7r8s9t0v1w2x3y4z5z9/export.jsonld")
		if exportRec.Code != http.StatusNotFound {
			t.Fatalf("missing JSON-LD export status = %d, want 404: %s", exportRec.Code, exportRec.Body.String())
		}
	})
}

type pureCollabStoreDecorator struct {
	collab.Store
}

func TestQC074_BlobDigestAndManifestHistory(t *testing.T) {
	t.Run("qc001_blob_digest_lookup_per_row_authz", func(t *testing.T) {
		f := newWikiFixture(t)
		dir := t.TempDir()
		bs, err := blob.OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = bs.Close() })
		contents := "%PDF-1.7 identical bytes across spaces"
		if _, err := bs.Put(t.Context(), strings.NewReader(contents), blob.UploadOptions{
			SpacePath: "/vault", Visibility: domain.VisibilityPrivate, Filename: "secret.pdf", MaxBytes: 1024,
		}); err != nil {
			t.Fatal(err)
		}
		readableMeta, err := bs.Put(t.Context(), strings.NewReader(contents), blob.UploadOptions{
			SpacePath: "/a", Visibility: domain.VisibilityPublic, Filename: "public.pdf", MaxBytes: 1024,
		})
		if err != nil {
			t.Fatal(err)
		}
		srv, err := server.NewServer(f.actor, server.Options{BlobStore: bs, StateDir: dir, WorkspaceID: testLocalWS})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srv.Close)
		f.handler = srv.Handler()
		digestHex := fmt.Sprintf("%x", sha256.Sum256([]byte(contents)))
		uri := fmt.Sprintf("erya://%s/blobs/%s", srv.WorkspaceID(), digestHex)
		alice := headersFor(protocol.PrincipalUser, "user:alice")
		status, body := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(uri), alice, nil)
		if status != http.StatusOK || !strings.Contains(string(body), readableMeta.BlobID) || !strings.Contains(string(body), `"/a"`) {
			t.Fatalf("alice readable digest resolution = %d %s", status, body)
		}
		// Caller denied access to both /vault and /a gets identical response to missing digest.
		outsider := headersFor(protocol.PrincipalUser, "user:outsider")
		deniedStatus, deniedBody := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(uri), outsider, nil)
		missURI := fmt.Sprintf("erya://%s/blobs/%s", srv.WorkspaceID(), strings.Repeat("0", 64))
		missStatus, missBody := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(missURI), outsider, nil)
		if deniedStatus != http.StatusNotFound || missStatus != http.StatusNotFound || string(deniedBody) != string(missBody) {
			t.Fatalf("denied vs missing blob mismatch: (%d %q) vs (%d %q)", deniedStatus, deniedBody, missStatus, missBody)
		}
	})

	t.Run("qc002_historical_manifest_resolution", func(t *testing.T) {
		f := newProcessPublishFixture(t)
		seedLeasingGuard(t, f)
		f.publish(t, leasingDef, 0, leasingMarkdown)
		v1, err := processPublishManifest(t, f, 1)
		if err != nil {
			t.Fatal(err)
		}
		registerLeasingDiffTarget(t, f, v1.Manifest)
		v2, err := processPublishManifest(t, f, 0)
		if err != nil || v2.Manifest.Version != 2 || v2.Manifest.SemanticDigest == v1.Manifest.SemanticDigest {
			t.Fatalf("unexpected manifest fixtures: v1=%+v v2=%+v err=%v", v1, v2, err)
		}
		for _, tc := range []struct {
			digest  string
			version string
		}{{v1.Manifest.SemanticDigest, "1"}, {v2.Manifest.SemanticDigest, "2"}} {
			uri := "erya://ws/manifests/" + tc.digest
			status, body := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(uri), adminHeaders(), nil)
			if status != http.StatusOK || !strings.Contains(string(body), `"manifest_version":`+tc.version) {
				t.Fatalf("manifest v%s resolution = %d %s", tc.version, status, body)
			}
		}
		outsider := headersFor(protocol.PrincipalUser, "user:outsider")
		resStatus, resBody := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape("erya://ws/manifests/"+v1.Manifest.SemanticDigest), outsider, nil)
		missStatus, missBody := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape("erya://ws/manifests/sha256:"+strings.Repeat("f", 64)), outsider, nil)
		if resStatus != http.StatusNotFound || missStatus != http.StatusNotFound || string(resBody) != string(missBody) {
			t.Fatalf("restricted vs missing manifest mismatch: (%d %q) vs (%d %q)", resStatus, resBody, missStatus, missBody)
		}
	})
}

func TestQC074_WorkspaceConcurrencyAndEphemeralIsolation(t *testing.T) {
	t.Run("qc003_concurrent_first_starts_share_winner", func(t *testing.T) {
		dir := t.TempDir()
		type res struct {
			id  domain.WorkspaceID
			err error
		}
		const workers = 16
		results := make(chan res, workers)
		start := make(chan struct{})
		for range workers {
			go func() {
				<-start
				id, err := server.InitOrLoadWorkspaceID(dir, "", false)
				results <- res{id, err}
			}()
		}
		close(start)
		winner, err := server.InitOrLoadWorkspaceID(dir, "", false)
		if err != nil {
			t.Fatal(err)
		}
		for range workers {
			got := <-results
			if got.err != nil || got.id != winner {
				t.Fatalf("concurrent initializer = (%q, %v), want (%q, nil)", got.id, got.err, winner)
			}
		}
	})

	t.Run("qc003_conflicting_configured_ids_cannot_both_succeed", func(t *testing.T) {
		dir := t.TempDir()
		start := make(chan struct{})
		errs := make(chan error, 2)
		for _, cfg := range []domain.WorkspaceID{"ws_alpha01", "ws_beta002"} {
			go func(id domain.WorkspaceID) {
				<-start
				_, err := server.InitOrLoadWorkspaceID(dir, id, false)
				errs <- err
			}(cfg)
		}
		close(start)
		err1, err2 := <-errs, <-errs
		if (err1 == nil) == (err2 == nil) {
			t.Fatalf("conflicting concurrent configured IDs must have exactly 1 winner and 1 conflict: err1=%v err2=%v", err1, err2)
		}
		loser := err1
		if loser == nil {
			loser = err2
		}
		if !errors.Is(loser, server.ErrWorkspaceIDConflict) {
			t.Fatalf("loser err = %v, want ErrWorkspaceIDConflict", loser)
		}
	})

	t.Run("qc003_unrelated_ephemeral_servers_reject_each_other", func(t *testing.T) {
		f1 := newWikiFixture(t)
		srv1, err := server.NewServer(f1.actor, server.Options{EphemeralBackend: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srv1.Close)
		srv2, err := server.NewServer(f1.actor, server.Options{EphemeralBackend: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srv2.Close)
		if srv1.WorkspaceID() == srv2.WorkspaceID() {
			t.Fatalf("unrelated ephemeral servers share authority %q", srv1.WorkspaceID())
		}
		foreignURI := fmt.Sprintf("erya://%s/spaces/%%2Fa", srv1.WorkspaceID())
		req := httptest.NewRequest(http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(foreignURI), nil)
		req.Header.Set(server.HeaderPrincipalKind, string(protocol.PrincipalUser))
		req.Header.Set(server.HeaderIdentityID, "user:admin")
		rec := httptest.NewRecorder()
		srv2.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), domain.URIErrCodeWorkspaceMismatch) {
			t.Fatalf("ephemeral server accepted foreign authority: %d %s", rec.Code, rec.Body.String())
		}
	})
}

func TestQC074_DraftRevisionStoreContractAndArchive(t *testing.T) {
	t.Run("qc005_draft_revision_selector", func(t *testing.T) {
		f := newWikiFixture(t)
		store, err := collab.OpenSQLiteStore(t.Context(), ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		draft, err := store.PutUserDraft(t.Context(), collab.UserDraft{OwnerUserID: "user:admin", EntityID: wikiPage, ContentMarkdown: "# Draft v1"})
		if err != nil {
			t.Fatal(err)
		}
		srv, err := server.NewServer(f.actor, server.Options{CollabStore: store, WorkspaceID: testLocalWS})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srv.Close)
		f.handler = srv.Handler()
		baseURI := "erya://ws_local01/drafts/" + draft.DraftID
		if status, body := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(baseURI+"?version=1"), adminHeaders(), nil); status != http.StatusOK {
			t.Fatalf("current rev 1 = %d %s", status, body)
		}
		if status, body := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(baseURI+"?version=999"), adminHeaders(), nil); status != http.StatusNotFound {
			t.Fatalf("nonexistent rev 999 = %d %s", status, body)
		}
		updated, err := store.PutUserDraft(t.Context(), collab.UserDraft{OwnerUserID: "user:admin", EntityID: wikiPage, ContentMarkdown: "# Draft v2"})
		if err != nil || updated.DraftRev < 2 {
			t.Fatalf("update draft = (%+v, %v)", updated, err)
		}
		if status, body := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(baseURI+"?version=1"), adminHeaders(), nil); status != http.StatusNotFound {
			t.Fatalf("stale rev 1 after update = %d %s", status, body)
		}
		newRevURI := fmt.Sprintf("%s?version=%d", baseURI, updated.DraftRev)
		if status, body := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(newRevURI), adminHeaders(), nil); status != http.StatusOK {
			t.Fatalf("updated rev %d = %d %s", updated.DraftRev, status, body)
		}
	})

	t.Run("qc006_draft_store_contract_decorator", func(t *testing.T) {
		f := newWikiFixture(t)
		rawStore, err := collab.OpenSQLiteStore(t.Context(), ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rawStore.Close() })
		decorated := pureCollabStoreDecorator{Store: rawStore}
		draft, err := decorated.PutUserDraft(t.Context(), collab.UserDraft{OwnerUserID: "user:admin", EntityID: wikiPage, ContentMarkdown: "# Decorated"})
		if err != nil {
			t.Fatal(err)
		}
		srv, err := server.NewServer(f.actor, server.Options{CollabStore: decorated, WorkspaceID: testLocalWS})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srv.Close)
		f.handler = srv.Handler()
		status, body := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape("erya://ws_local01/drafts/active"), adminHeaders(), nil)
		if status != http.StatusOK || !strings.Contains(string(body), draft.DraftID) {
			t.Fatalf("active drafts = %d %s", status, body)
		}
		draftURI := "erya://ws_local01/drafts/" + draft.DraftID
		if status, body := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(draftURI), adminHeaders(), nil); status != http.StatusOK || !strings.Contains(string(body), draft.DraftID) {
			t.Fatalf("owner follow emitted draft link = %d %s", status, body)
		}
		alice := headersFor(protocol.PrincipalUser, "user:alice")
		otherStatus, otherBody := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(draftURI), alice, nil)
		missStatus, missBody := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape("erya://ws_local01/drafts/draft-missing"), alice, nil)
		if otherStatus != http.StatusNotFound || missStatus != http.StatusNotFound || string(otherBody) != string(missBody) {
			t.Fatalf("other caller vs missing draft mismatch: (%d %q) vs (%d %q)", otherStatus, otherBody, missStatus, missBody)
		}
	})

	t.Run("qc007_archived_draft_visibility", func(t *testing.T) {
		f := newWikiFixture(t)
		draft, err := f.store.PutUserDraft(t.Context(), collab.UserDraft{OwnerUserID: "user:admin", EntityID: wikiPage, ContentMarkdown: "# Draft"})
		if err != nil {
			t.Fatal(err)
		}
		draftURI := "erya://ws/drafts/" + draft.DraftID
		if status, body := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(draftURI), adminHeaders(), nil); status != http.StatusOK {
			t.Fatalf("pre-archive draft = %d %s", status, body)
		}
		if status, body := f.do(t, http.MethodPost, "/api/v1/entities/archive", adminHeaders(), archiveEntitiesBody("/a", wikiPage)); status != http.StatusOK {
			t.Fatalf("archive entity = %d %s", status, body)
		}
		archStatus, archBody := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(draftURI), adminHeaders(), nil)
		missStatus, missBody := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape("erya://ws/drafts/draft-nonexistent"), adminHeaders(), nil)
		if archStatus != http.StatusNotFound || string(archBody) != string(missBody) {
			t.Fatalf("archived draft vs missing mismatch: (%d %q) vs (%d %q)", archStatus, archBody, missStatus, missBody)
		}
		activeStatus, activeBody := f.do(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape("erya://ws/drafts/active"), adminHeaders(), nil)
		if activeStatus != http.StatusOK || strings.Contains(string(activeBody), draft.DraftID) {
			t.Fatalf("active drafts still listed archived entity draft: %d %s", activeStatus, activeBody)
		}
	})
}

func TestQC074_HeadingRedactionObservationCollisionAndJSONLD(t *testing.T) {
	t.Run("qc004_jsonld_legacy_escaped_id", func(t *testing.T) {
		f := newWikiFixture(t)
		legacyID := "org:mall/lease"
		processPublishRegister(t, f, legacyID, "/a", domain.ObjectKindEntity, domain.VisibilityPublic)
		wantURI := "erya://ws/objects/org:mall%2Flease"
		status, body := f.do(t, http.MethodGet, "/api/v1/entities/"+url.PathEscape(legacyID)+"/export.jsonld", adminHeaders(), nil)
		if status != http.StatusOK || !strings.Contains(string(body), wantURI) {
			t.Fatalf("legacy escaped export = %d %s", status, body)
		}
		if status, body := f.do(t, http.MethodGet, "/api/v1/entities/"+wikiPage+"/export.jsonld", adminHeaders(), nil); status != http.StatusOK {
			t.Fatalf("ordinary colon ID export = %d %s", status, body)
		}
		if status, body := f.do(t, http.MethodGet, "/api/v1/entities/org:mall%252Flease/export.jsonld", adminHeaders(), nil); status != http.StatusBadRequest {
			t.Fatalf("double-encoded legacy ID must be 400, got %d %s", status, body)
		}
	})

	t.Run("qc008_heading_projection_redaction", func(t *testing.T) {
		f := newWikiFixture(t)
		const restricted = "person:qc074-restricted"
		processPublishRegister(t, f, restricted, "/vault", domain.ObjectKindEntity, domain.VisibilityPrivate)
		f.publish(t, wikiPage, 0, "# Visible heading [[entity:"+restricted+"|Confidential alias]]")
		alice := headersFor(protocol.PrincipalUser, "user:alice")
		for _, route := range []string{
			"/api/v1/resolve?uri=" + url.QueryEscape("erya://ws/objects/"+wikiPage),
			"/api/v1/entities/" + wikiPage + "/export.jsonld",
		} {
			status, body := f.do(t, http.MethodGet, route, alice, nil)
			if status != http.StatusOK || !strings.Contains(string(body), "Visible heading") {
				t.Fatalf("route %s missing visible heading: %d %s", route, status, body)
			}
			if strings.Contains(string(body), restricted) || strings.Contains(string(body), "Confidential alias") {
				t.Fatalf("route %s leaked restricted heading reference: %s", route, body)
			}
		}
	})

	t.Run("qc009_observation_uri_rebinding", func(t *testing.T) {
		f := newWikiFixture(t)
		const obsID = "obs:qc074-collision"
		grantTestPermission(t, f.testAPI, adminHeaders(), "/b", "user:bob", 1)
		uri := "/api/v1/resolve?uri=" + url.QueryEscape("erya://ws/observations/"+obsID)
		obsB := spaceTestObservation(obsID, "/b", "row in /b", adminPrincipal)
		v2ApplyMutation(t, f.testAPI, adminHeaders(), "/b", "seed /b", domain.WriteMutation{Observations: []domain.Observation{obsB}}, http.StatusOK)
		if status, body := f.do(t, http.MethodGet, uri, adminHeaders(), nil); status != http.StatusOK || !strings.Contains(string(body), `"/b"`) {
			t.Fatalf("initial /b observation = %d %s", status, body)
		}
		obsA := spaceTestObservation(obsID, "/a", "row in /a", adminPrincipal)
		v2ApplyMutation(t, f.testAPI, adminHeaders(), "/a", "seed /a", domain.WriteMutation{Observations: []domain.Observation{obsA}}, http.StatusOK)
		if status, body := f.do(t, http.MethodGet, uri, adminHeaders(), nil); status != http.StatusNotFound {
			t.Fatalf("reader of both /a and /b must get 404 on collision, got %d %s", status, body)
		}
		bob := headersFor(protocol.PrincipalUser, "user:bob")
		if status, body := f.do(t, http.MethodGet, uri, bob, nil); status != http.StatusOK || !strings.Contains(string(body), `"/b"`) {
			t.Fatalf("reader of /b alone must still resolve /b row, got %d %s", status, body)
		}
	})

	t.Run("qc010_jsonld_local_instance_of_membership", func(t *testing.T) {
		f := newProcessPublishFixture(t)
		processPublishRegister(t, f, leasingEvent, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
		const secretType = "type:qc074-secret"
		processPublishRegister(t, f, secretType, "/vault", domain.ObjectKindType, domain.VisibilityPrivate)
		m := v2FactMutation(leasingSpace, "obs-qc074-mem", "claim-qc074-mem", "instance_of", domain.PolarityPositive, adminPrincipal,
			v2Arg{ID: leasingEvent, Kind: "event", Surface: "Viewing"}, v2Arg{ID: leasingType, Kind: "type", Surface: "Viewing Type"})
		m.Terms = []domain.TermDef{spaceTerm("instance_of", domain.TermPredicate, []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "type", EntityKind: "type"}}, false)}
		v2ApplyMutation(t, f.testAPI, adminHeaders(), leasingSpace, "active type membership", m, http.StatusOK)
		mSecret := v2FactMutation(leasingSpace, "obs-qc074-mem2", "claim-qc074-mem2", "instance_of", domain.PolarityPositive, adminPrincipal,
			v2Arg{ID: leasingEvent, Kind: "event", Surface: "Viewing"}, v2Arg{ID: secretType, Kind: "type", Surface: "Secret Type"})
		mSecret.Mentions = mSecret.Mentions[1:]
		v2ApplyMutation(t, f.testAPI, adminHeaders(), leasingSpace, "unreadable type membership", mSecret, http.StatusOK)

		wantType := `"@id":"erya://ws/objects/` + leasingType + `"`
		alice := headersFor(protocol.PrincipalUser, "user:alice")
		grantTestPermission(t, f.testAPI, adminHeaders(), leasingSpace, "user:alice", 1)
		status, body := f.do(t, http.MethodGet, "/api/v1/entities/"+leasingEvent+"/export.jsonld", alice, nil)
		if status != http.StatusOK || !strings.Contains(string(body), wantType) {
			t.Fatalf("alice export missing active readable type: %d %s", status, body)
		}
		if strings.Contains(string(body), secretType) {
			t.Fatalf("alice export leaked unreadable type: %s", body)
		}
		// Withdraw the active instance_of claim and verify it is excluded.
		withdraw := domain.WriteMutation{
			Tombstones: []domain.Tombstone{{
				ID: "tomb-qc074-mem", TargetKind: domain.TargetClaim, TargetID: "claim-qc074-mem", Reason: "retracted", Author: adminPrincipal,
			}},
		}
		v2ApplyMutation(t, f.testAPI, adminHeaders(), leasingSpace, "withdraw type membership", withdraw, http.StatusOK)
		status, body = f.do(t, http.MethodGet, "/api/v1/entities/"+leasingEvent+"/export.jsonld", adminHeaders(), nil)
		if status != http.StatusOK || strings.Contains(string(body), wantType) {
			t.Fatalf("withdrawn instance_of must be excluded: %d %s", status, body)
		}
	})

	t.Run("qc011_jsonld_directed_peer_link", func(t *testing.T) {
		f := newWikiFixture(t)
		f.publish(t, wikiPage, 0, wikiRel)
		statusA, bodyA := f.do(t, http.MethodGet, "/api/v1/entities/"+wikiPage+"/export.jsonld", adminHeaders(), nil)
		if statusA != http.StatusOK || !strings.Contains(string(bodyA), `"erya:predicate":"partners"`) {
			t.Fatalf("source A export missing outgoing partners link: %d %s", statusA, bodyA)
		}
		statusB, bodyB := f.do(t, http.MethodGet, "/api/v1/entities/"+wikiPeer+"/export.jsonld", adminHeaders(), nil)
		if statusB != http.StatusOK || strings.Contains(string(bodyB), `"erya:predicate":"partners"`) {
			t.Fatalf("target B export must not assert reversed partners link: %d %s", statusB, bodyB)
		}
	})
}
