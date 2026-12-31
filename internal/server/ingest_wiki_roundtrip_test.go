package server_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/ingest"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

func ce31WikiArity(predicate string) (int, bool) {
	switch predicate {
	case "metric", "supports":
		return 2, true
	default:
		return 0, false
	}
}

// TestIngestWikiRoundtrip_CE31 exercises the production overlay Apply path and
// then the ordinary second-save Wiki PUT path. The compiler receives live
// catalog, ontology, and base Wiki snapshots from the server, appends to an
// existing v1 page, and emits a real cross-space peer link and #lnk binding.
func TestIngestWikiRoundtrip_CE31(t *testing.T) {
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	stage6Setup(t, api, "/research", "/suppliers")
	overlayViewGrant(t, api, adminPrincipal.IdentityID, "/research", domain.PermRead|domain.PermWrite|domain.PermGovern)
	overlayViewGrant(t, api, adminPrincipal.IdentityID, "/suppliers", domain.PermRead|domain.PermWrite|domain.PermGovern)

	status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath, map[string]any{
		"space_path": "/research", "title": "CE-31 overlay", "description_markdown": "CE-31 roundtrip",
	})
	if status != http.StatusCreated {
		t.Fatalf("create overlay = %d %s, want 201", status, raw)
	}
	var created struct {
		OverlayID string `json:"overlay_id"`
	}
	if err := json.Unmarshal(raw, &created); err != nil || created.OverlayID == "" {
		t.Fatalf("decode created overlay %s: %v", raw, err)
	}
	overlayID := created.OverlayID

	metric := spaceTerm("metric", domain.TermPredicate, []domain.RoleDef{
		{Name: "subject", EntityKind: "person"},
		{Name: "value", EntityKind: "string"},
	}, true)
	metric.OriginSpace = "/research"
	supports := spaceTerm("supports", domain.TermPredicate, []domain.RoleDef{
		{Name: "source", EntityKind: "person"},
		{Name: "target", EntityKind: "person"},
	}, true)
	supports.OriginSpace = "/research"
	v2Call(t, api, http.MethodPost, "/api/v1/spaces/mutations", adminHeaders(), map[string]any{
		"space_path": "/research",
		"summary":    "seed CE-31 ontology",
		"mutation":   domain.WriteMutation{Terms: []domain.TermDef{metric, supports}},
	}, http.StatusOK)

	overlayRegisterEntity(t, api, "/research", "person:ce31", domain.VisibilityPublic)
	overlayRegisterEntity(t, api, "/research", "person:legacy", domain.VisibilityPublic)
	overlayRegisterEntity(t, api, "/suppliers", "person:peer", domain.VisibilityPublic)

	baseMarkdown := "# CE-31 source\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n```text\nexample\n```\n[[entity:person:legacy|legacy]]\n"
	overlayPublishBaseWiki(t, api, "person:ce31", baseMarkdown, 0)
	readRaw := v2Call(t, api, http.MethodGet, wikiAPI+url.PathEscape("person:ce31"), adminHeaders(), nil, http.StatusOK)
	baseRead := stage6Decode[server.WikiReadResp](t, readRaw)
	if baseRead.Version != 1 || baseRead.ContentMarkdown != baseMarkdown {
		t.Fatalf("base wiki seed = v%d %q", baseRead.Version, baseRead.ContentMarkdown)
	}

	catalogRaw := v2Call(t, api, http.MethodGet, "/api/v1/catalog", adminHeaders(), nil, http.StatusOK)
	catalogResp := stage6Decode[struct {
		Catalog domain.CatalogState `json:"catalog"`
	}](t, catalogRaw)
	researchOnto := mustQuerySpace(t, api, adminHeaders(), map[string]any{"space_path": "/research", "kind": "ONTOLOGY"})
	rootOnto := mustQuerySpace(t, api, adminHeaders(), map[string]any{"space_path": "/", "kind": "ONTOLOGY"})
	baseSpace := domain.SpaceState{SpacePath: "/research"}
	if researchOnto.Ontology != nil {
		baseSpace.Ontology = *researchOnto.Ontology
	}
	var ancestorOntologies []domain.OntologyLayer
	if rootOnto.Ontology != nil {
		ancestorOntologies = append(ancestorOntologies, *rootOnto.Ontology)
	}

	spec := ingest.IngestTaskSpec{
		TaskID: "task:ce31", SpacePath: "/research", Mode: ingest.IngestModeSingleDoc,
		Sources:         []ingest.IngestSource{{SourceID: "source:ce31", Filename: "ce31.md"}},
		AuthorPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		OwnerUserID:     "user:admin", IdempotencyKey: "ingest:ce31",
	}
	ir := ingest.ExtractionIR{
		Sources: []ingest.ExtractedSource{{
			SourceID: "source:ce31", Excerpt: "CE-31 positive and negative scalar evidence",
			Timestamps: []domain.MediaTimestamp{{Label: "ce31", OffsetSec: 1}},
		}},
		Entities: []ingest.ExtractedEntity{{Action: "APPEND_EXISTING", EntityID: "person:ce31"}},
		Claims: []ingest.ExtractedClaim{
			{Predicate: "metric", Args: []ingest.ExtractedArg{{EntityID: "person:ce31"}, {Scalar: "metric:positive"}}, Polarity: "SUPPORT", SourceRef: "source:ce31", Excerpt: "positive"},
			{Predicate: "metric", Args: []ingest.ExtractedArg{{EntityID: "person:ce31"}, {Scalar: "metric:negative"}}, Polarity: "REFUTE", SourceRef: "source:ce31", Excerpt: "negative"},
		},
		Relations: []ingest.ExtractedRelation{{
			Predicate: "supports", Dir: "->", Polarity: "SUPPORT", SubjectEntityID: "person:ce31",
			TargetSpacePath: "/suppliers", TargetEntityID: "person:peer", SourceRef: "source:ce31", Excerpt: "cross-space support",
		}},
	}
	baseWikis := map[string]ingest.BaseWikiSnapshot{
		"person:ce31": {EntityID: "person:ce31", BaseVersion: baseRead.Version, ContentMarkdown: baseRead.ContentMarkdown},
	}
	compiled, compileErr := ingest.CompileExtractionIR(spec, ir, catalogResp.Catalog, baseSpace, baseWikis, ancestorOntologies)
	if compileErr != nil {
		t.Fatalf("compile CE-31 extraction: %v", compileErr)
	}

	items := make([]domain.OverlayItem, 0, len(compiled.Ops))
	for _, op := range compiled.Ops {
		if op.Item != nil {
			items = append(items, *op.Item)
		}
	}
	if len(items) == 0 {
		t.Fatal("compiler emitted no overlay operations")
	}

	var wikiDoc domain.OverlayWikiDoc
	var peerLink domain.ProposePeerLinkReq
	var relationClaim domain.Claim
	for _, item := range items {
		switch item.Kind {
		case domain.ItemWikiDoc:
			if item.WikiDoc != nil && item.WikiDoc.EntityID == "person:ce31" {
				wikiDoc = *item.WikiDoc
			}
		case domain.ItemPeerLinkPropose:
			if item.PeerLinkPropose != nil {
				peerLink = *item.PeerLinkPropose
			}
		case domain.ItemClaim:
			if item.Claim != nil && item.Claim.Predicate == "supports" {
				relationClaim = *item.Claim
			}
		}
	}
	if wikiDoc.EntityID != "person:ce31" {
		t.Fatal("compiler emitted no wiki document for person:ce31")
	}
	if wikiDoc.BaseVersion != 1 {
		t.Fatalf("compiled wiki BaseVersion = %d, want 1", wikiDoc.BaseVersion)
	}
	if !strings.HasPrefix(wikiDoc.ContentMarkdown, baseMarkdown) {
		t.Fatalf("compiled wiki did not preserve base prefix:\n%s", wikiDoc.ContentMarkdown)
	}
	if peerLink.LinkID == "" || peerLink.SourceSpacePath != "/research" || peerLink.SourceEntityID != "person:ce31" ||
		peerLink.TargetSpacePath != "/suppliers" || peerLink.TargetEntityID != "person:peer" ||
		peerLink.Predicate != "supports" || peerLink.EvidenceOriginSpace != "/research" {
		t.Fatalf("compiled peer link = %+v", peerLink)
	}
	if relationClaim.ID == "" || relationClaim.ID != peerLink.EvidenceClaimID || !slices.Equal(relationClaim.ArgMentionIDs, []string{"person:ce31", "person:peer"}) {
		t.Fatalf("compiled relation claim = %+v, peer link evidence = %q", relationClaim, peerLink.EvidenceClaimID)
	}

	parsed, diagnostics := collab.ParseWikiMarkdown(wikiDoc.ContentMarkdown, ce31WikiArity)
	if len(diagnostics) != 0 {
		t.Fatalf("compiled wiki diagnostics = %+v\n%s", diagnostics, wikiDoc.ContentMarkdown)
	}
	foundLegacy := false
	foundLink := false
	foundPositive := false
	foundNegative := false
	for _, primitive := range parsed {
		switch {
		case primitive.Kind == collab.PrimitiveEntity && primitive.EntityID == "person:legacy":
			foundLegacy = true
		case primitive.Kind == collab.PrimitiveRelation:
			if primitive.ClaimID != relationClaim.ID || primitive.LinkID != peerLink.LinkID ||
				primitive.EntityID != "person:peer" || primitive.Direction != collab.DirectionOutgoing {
				t.Fatalf("relation primitive = %+v, want claim %q link %q target person:peer", primitive, relationClaim.ID, peerLink.LinkID)
			}
			foundLink = true
		case primitive.Kind == collab.PrimitiveClaim && primitive.Predicate == "metric":
			if len(primitive.Args) != 2 || primitive.Args[1].Kind != collab.PrimitiveArgScalar {
				t.Fatalf("metric primitive args = %+v", primitive.Args)
			}
			if !primitive.Negative && primitive.Args[1].Value == "metric:positive" {
				foundPositive = true
			}
			if primitive.Negative && primitive.Args[1].Value == "metric:negative" {
				foundNegative = true
			}
		}
	}
	if !foundLegacy || !foundLink || !foundPositive || !foundNegative {
		t.Fatalf("parsed wiki missing expected primitives: legacy=%v link=%v positive=%v negative=%v\n%s",
			foundLegacy, foundLink, foundPositive, foundNegative, wikiDoc.ContentMarkdown)
	}

	batchStatus, batchRaw := overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+overlayID+"/items:batch", overlayItemBatch(items, false, 0))
	if batchStatus != http.StatusOK && batchStatus != http.StatusCreated {
		t.Fatalf("overlay item batch = %d %s", batchStatus, batchRaw)
	}
	applyStatus, applyRaw := triggerOverlayApply(t, api, overlayID, 1)
	if applyStatus != http.StatusOK {
		t.Fatalf("overlay apply = %d %s", applyStatus, applyRaw)
	}

	appliedRaw := v2Call(t, api, http.MethodGet, wikiAPI+url.PathEscape("person:ce31"), adminHeaders(), nil, http.StatusOK)
	applied := stage6Decode[server.WikiReadResp](t, appliedRaw)
	if applied.Version != 2 || applied.ContentMarkdown != wikiDoc.ContentMarkdown {
		t.Fatalf("applied wiki = v%d\n%s", applied.Version, applied.ContentMarkdown)
	}

	postCatalogRaw := v2Call(t, api, http.MethodGet, "/api/v1/catalog", adminHeaders(), nil, http.StatusOK)
	postCatalog := stage6Decode[struct {
		Catalog domain.CatalogState `json:"catalog"`
	}](t, postCatalogRaw)
	persistedLink, ok := postCatalog.Catalog.PeerLinks[peerLink.LinkID]
	if !ok {
		t.Fatalf("peer link %q was not persisted in the catalog", peerLink.LinkID)
	}
	if persistedLink.SourceEntityID != "person:ce31" || persistedLink.TargetEntityID != "person:peer" ||
		persistedLink.Predicate != "supports" || persistedLink.EvidenceClaimID != relationClaim.ID ||
		persistedLink.EvidenceOriginSpace != "/research" {
		t.Fatalf("persisted peer link = %+v", persistedLink)
	}

	secondSaveMarkdown := applied.ContentMarkdown + "\n\nHuman editor second save.\n"
	putStatus, putRaw := overlayRequest(t, api, http.MethodPut, wikiAPI+url.PathEscape("person:ce31"), server.WikiPutReq{
		BaseVersion: applied.Version, ContentMarkdown: secondSaveMarkdown, Summary: "ordinary second save",
	})
	if putStatus != http.StatusOK {
		t.Fatalf("ordinary second Wiki PUT = %d %s", putStatus, putRaw)
	}
	for _, response := range [][]byte{batchRaw, applyRaw, putRaw} {
		text := string(response)
		for _, forbidden := range []string{"MISMATCHED_BINDING", "MISSING_LINK_BINDING", "ROLE_MISMATCH"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("CE-31 response contains %s: %s", forbidden, text)
			}
		}
	}
}
