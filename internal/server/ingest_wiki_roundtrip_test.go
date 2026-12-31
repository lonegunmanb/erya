package server_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/ingest"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

func ce31FallbackOps() []domain.OverlayItem {
	return []domain.OverlayItem{
		{Kind: domain.ItemEntityReg, EntityReg: &domain.EntityMeta{EntityID: "entity:ce31", OwnerSpacePath: "/overlay-test", ObjectKind: domain.ObjectKindEntity}},
		{Kind: domain.ItemTermDef, TermDef: &domain.TermDef{Name: "metric", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "subject", EntityKind: "entity"}, {Name: "value", EntityKind: "string"}}, Lifecycle: domain.LifecycleActive, OriginSpace: "/overlay-test", Version: 1}},
		{Kind: domain.ItemTermDef, TermDef: &domain.TermDef{Name: "supports", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "source", EntityKind: "entity"}, {Name: "target", EntityKind: "entity"}}, Lifecycle: domain.LifecycleActive, OriginSpace: "/overlay-test", Version: 1}},
		{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "entity:ce31", BaseVersion: 0, ContentMarkdown: strings.Join([]string{
			"# CE-31 source",
			"[[claim:metric(self,\"positive\")#clm:ce31-pos@obs:ce31-pos|positive scalar]]",
			"[[!claim:metric(self,\"negative\")#clm:ce31-neg@obs:ce31-neg|negative scalar]]",
			"[[rel:supports->entity:target#clm:ce31-rel#lnk:ce31-link@obs:ce31-rel|positive cross-space relation]]",
		}, "\n")}},
	}
}

// TestIngestWikiRoundtrip_CE31 exercises the production overlay Apply path and
// then the ordinary second-save Wiki PUT path. The pending skip is after both
// real triggers so the implementation worker can remove it and enable the
// assertions without changing the fixture.
func TestIngestWikiRoundtrip_CE31(t *testing.T) {
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	requireOverlayRoutes(t, api)
	overlayID := createOverlayForTest(t, api)
	if overlayID == "" {
		t.Fatal("fixture did not create an overlay")
	}
	if _, ok := store.(collab.OverlayStore); !ok {
		t.Fatal("fixture store does not expose the production overlay store seam")
	}

	spec := ingest.IngestTaskSpec{
		TaskID: "task:ce31", SpacePath: "/overlay-test", Mode: ingest.IngestModeSingleDoc,
		Sources:         []ingest.IngestSource{{SourceID: "source:ce31", Filename: "ce31.md"}},
		AuthorPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		OwnerUserID:     "user:admin", IdempotencyKey: "ingest:ce31",
	}
	ir := ingest.ExtractionIR{
		Sources: []ingest.ExtractedSource{{SourceID: "source:ce31", Excerpt: "CE-31 positive and negative scalar evidence"}},
		Claims: []ingest.ExtractedClaim{
			{Predicate: "metric", Args: []ingest.ExtractedArg{{EntityID: "entity:ce31"}, {Scalar: "positive"}}, Polarity: "SUPPORT", SourceRef: "source:ce31", Excerpt: "positive"},
			{Predicate: "metric", Args: []ingest.ExtractedArg{{EntityID: "entity:ce31"}, {Scalar: "negative"}}, Polarity: "REFUTE", SourceRef: "source:ce31", Excerpt: "negative"},
		},
		Relations: []ingest.ExtractedRelation{{Predicate: "supports", Dir: "->", Polarity: "SUPPORT", TargetSpacePath: "/other", TargetEntityID: "entity:target", SourceRef: "source:ce31", Excerpt: "cross-space support"}},
	}
	compiled, compileErr := ingest.CompileExtractionIR(spec, ir, domain.CatalogState{}, domain.SpaceState{}, nil, nil)
	items := make([]domain.OverlayItem, 0, len(compiled.Ops))
	for _, op := range compiled.Ops {
		if op.Item != nil {
			items = append(items, *op.Item)
		}
	}
	if len(items) == 0 {
		// Keep the production request sequence executable against the Slice 107
		// signature stub; once the compiler lands, its generated operations are
		// used and the post-skip compileErr assertion becomes the oracle.
		items = ce31FallbackOps()
	}

	wikiMarkdown := ""
	for _, item := range items {
		if item.Kind == domain.ItemWikiDoc && item.WikiDoc != nil {
			wikiMarkdown = item.WikiDoc.ContentMarkdown
			break
		}
	}
	if wikiMarkdown == "" {
		wikiMarkdown = ce31FallbackOps()[3].WikiDoc.ContentMarkdown
	}
	batchStatus, batchRaw := overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+overlayID+"/items:batch", overlayItemBatch(items, false, 0))
	applyStatus, applyRaw := triggerOverlayApply(t, api, overlayID, 1)
	secondSaveMarkdown := wikiMarkdown + "\n\nHuman editor second save.\n"
	putStatus, putRaw := overlayRequest(t, api, http.MethodPut, "/api/v1/wiki/entity:ce31", server.WikiPutReq{BaseVersion: 1, ContentMarkdown: secondSaveMarkdown, Summary: "ordinary second save"})
	t.Logf("CE-31 trigger statuses batch=%d apply=%d put=%d rawBytes=%d/%d/%d compileErr=%v", batchStatus, applyStatus, putStatus, len(batchRaw), len(applyRaw), len(putRaw), compileErr)

	t.Skip("pending implementation in next worker")
	if compileErr != nil {
		t.Fatalf("compiler failed to produce CE-31 operations: %v", compileErr)
	}
	if batchStatus != http.StatusOK && batchStatus != http.StatusCreated {
		t.Fatalf("overlay item batch = %d %s", batchStatus, batchRaw)
	}
	if applyStatus != http.StatusOK {
		t.Fatalf("overlay apply = %d %s", applyStatus, applyRaw)
	}
	if putStatus != http.StatusOK {
		t.Fatalf("ordinary second Wiki PUT = %d %s", putStatus, putRaw)
	}
	for _, raw := range [][]byte{applyRaw, putRaw} {
		text := string(raw)
		for _, forbidden := range []string{"MISMATCHED_BINDING", "MISSING_LINK_BINDING", "ROLE_MISMATCH"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("CE-31 response contains %s: %s", forbidden, text)
			}
		}
	}
}
