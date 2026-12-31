package ingest

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func testIngestSpec() IngestTaskSpec {
	return IngestTaskSpec{
		TaskID: "task:stage107", SpacePath: "/research", Mode: IngestModeTopicBatch,
		Sources:         []IngestSource{{SourceID: "src-a", BlobID: "blob-a", Filename: "a.md"}},
		AuthorPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:author"},
		OwnerUserID:     "user:author", IdempotencyKey: "ingest:task-stage107",
	}
}

func opsWithKind(result IngestCompileResult, kind domain.OverlayItemKind) []domain.OverlayItem {
	items := make([]domain.OverlayItem, 0)
	for _, op := range result.Ops {
		if op.Item != nil && op.Item.Kind == kind {
			items = append(items, *op.Item)
		}
	}
	return items
}

func hasASCIIIDChars(id string) bool {
	if id == "" {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.ContainsRune("._:/-", rune(c)) {
			continue
		}
		return false
	}
	return true
}

func catalogWith(spaces []string, entities map[string]domain.EntityMeta) domain.CatalogState {
	cat, err := domain.NewBootstrapCatalogState("user:admin")
	if err != nil {
		panic(err)
	}
	if cat.Spaces == nil {
		cat.Spaces = map[string]domain.SpaceNode{}
	}
	if cat.EntityRegistry == nil {
		cat.EntityRegistry = map[string]domain.EntityMeta{}
	}
	if cat.PeerLinks == nil {
		cat.PeerLinks = map[string]domain.PeerLink{}
	}
	for _, space := range spaces {
		cat.Spaces[space] = domain.SpaceNode{
			Path:                    space,
			PackageVisibility:       domain.VisibilityPublic,
			DefaultObjectVisibility: domain.VisibilityPublic,
		}
	}
	for id, meta := range entities {
		if meta.EntityID == "" {
			meta.EntityID = id
		}
		if meta.OwnerSpacePath == "" {
			meta.OwnerSpacePath = "/research"
		}
		if meta.Visibility == "" {
			meta.Visibility = domain.VisibilityPublic
		}
		if meta.ObjectKind == "" {
			meta.ObjectKind = domain.ObjectKindEntity
		}
		cat.EntityRegistry[id] = meta
	}
	return cat
}

func spaceWithTerms(terms ...domain.TermDef) domain.SpaceState {
	termMap := make(map[string]domain.TermDef, len(terms))
	for _, term := range terms {
		termMap[term.Name] = term
	}
	return domain.SpaceState{
		SpacePath: "/research",
		Ontology: domain.OntologyLayer{
			Terms:      termMap,
			Rules:      map[string]domain.RuleDef{},
			Principles: map[string]domain.PrincipleCard{},
		},
	}
}

func kindTerm(name string) domain.TermDef {
	return domain.TermDef{Name: name, Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: "/research", Version: 1}
}

func predTerm(name string, roles ...domain.RoleDef) domain.TermDef {
	return domain.TermDef{Name: name, Kind: domain.TermPredicate, Roles: roles, Lifecycle: domain.LifecycleActive, OriginSpace: "/research", Version: 1}
}

func roleDef(name, entityKind string) domain.RoleDef {
	return domain.RoleDef{Name: name, EntityKind: entityKind}
}

func parseCompiledWiki(t *testing.T, markdown string, arity map[string]int) []collab.ParsedPrimitive {
	t.Helper()
	parsed, diagnostics := collab.ParseWikiMarkdown(markdown, func(predicate string) (int, bool) {
		n, ok := arity[predicate]
		return n, ok
	})
	if len(diagnostics) != 0 {
		t.Fatalf("wiki parse diagnostics: %+v\n%s", diagnostics, markdown)
	}
	return parsed
}

func wikiDocFor(t *testing.T, result IngestCompileResult, entityID string) domain.OverlayWikiDoc {
	t.Helper()
	for _, item := range opsWithKind(result, domain.ItemWikiDoc) {
		if item.WikiDoc != nil && item.WikiDoc.EntityID == entityID {
			return *item.WikiDoc
		}
	}
	t.Fatalf("no wiki doc op for %q in %+v", entityID, result.Ops)
	return domain.OverlayWikiDoc{}
}

func copyExtractionIR(t *testing.T, ir ExtractionIR) ExtractionIR {
	t.Helper()
	raw, err := json.Marshal(ir)
	if err != nil {
		t.Fatalf("marshal IR copy: %v", err)
	}
	var copied ExtractionIR
	if err := json.Unmarshal(raw, &copied); err != nil {
		t.Fatalf("unmarshal IR copy: %v", err)
	}
	return copied
}

func TestIngestCompiler_AppendAndValidationCases(t *testing.T) {
	t.Run("append_existing_wiki_preserves_original_bytes_and_passes_build_wiki_plan_roundtrip", func(t *testing.T) {
		before := "# Entity\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n```text\nexample\n```\n[[entity:entity:legacy|legacy]]\n"
		sup := WikiSupplement{SourceLabel: "source | one", Capsules: []string{"[[claim:revenue(self,\"1\")#clm:clm-ing-a1@obs:obs-ing-b1|source]]"}}
		after, err := AppendWikiSupplement(before, sup, map[string]int{"revenue": 2})
		if err != nil || !strings.HasPrefix(after, before) {
			t.Fatalf("append result did not preserve prefix: err=%v", err)
		}
		parsed := parseCompiledWiki(t, after, map[string]int{"revenue": 2})
		if len(parsed) != 2 {
			t.Fatalf("appended capsule parse = %d nodes, want 2 (legacy entity + claim)", len(parsed))
		}
		if parsed[0].Kind != collab.PrimitiveEntity || parsed[0].EntityID != "entity:legacy" {
			t.Fatalf("legacy entity primitive = %+v", parsed[0])
		}
		if parsed[1].Kind != collab.PrimitiveClaim || parsed[1].ClaimID != "clm-ing-a1" || parsed[1].ObservationID != "obs-ing-b1" || parsed[1].Text != "source" {
			t.Fatalf("parsed appended capsule = %+v", parsed[1])
		}
	})

	t.Run("ambiguous_mention_emits_zero_entity_reg_and_creates_comment", func(t *testing.T) {
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "src-a"}, {SourceID: "src-b"}}
		cat := catalogWith([]string{"/research"}, map[string]domain.EntityMeta{
			"entity:target": {OwnerSpacePath: "/research"},
		})
		space := spaceWithTerms(kindTerm("entity"))
		ir := ExtractionIR{
			Sources: []ExtractedSource{{SourceID: "src-a", Excerpt: "a"}, {SourceID: "src-b", Excerpt: "same name"}},
			Entities: []ExtractedEntity{{
				Action: "AMBIGUOUS_MENTION", SurfaceText: "星海", SourceRef: "src-b", PossiblySameTargets: []string{"entity:target"},
			}},
		}
		result, err := CompileExtractionIR(spec, ir, cat, space, nil, nil)
		if err != nil {
			t.Fatalf("compile ambiguous mention: %v", err)
		}
		mentions := opsWithKind(result, domain.ItemMention)
		links := opsWithKind(result, domain.ItemMentionLink)
		if len(mentions) != 1 || mentions[0].Mention == nil || !mentions[0].Mention.SurfaceOnly || !strings.HasPrefix(mentions[0].Mention.ID, "mention:") {
			t.Fatalf("ambiguous mention op = %+v; want one surface-only mention:<hash>", mentions)
		}
		obsB := ""
		for _, item := range opsWithKind(result, domain.ItemObservation) {
			if item.Observation != nil && item.Observation.SourceID == "src-b" {
				obsB = item.Observation.ID
			}
		}
		if obsB == "" || mentions[0].Mention.ObsID != obsB {
			t.Fatalf("ambiguous mention obs = %q, want src-b obs %q", mentions[0].Mention.ObsID, obsB)
		}
		if mentions[0].Mention.SurfaceText != "星海" {
			t.Fatalf("ambiguous mention payload = %+v", mentions[0].Mention)
		}
		if len(links) != 1 || links[0].MentionLink == nil || links[0].MentionLink.Kind != domain.MentionPossiblySame || links[0].MentionLink.LeftMentionID != mentions[0].Mention.ID || links[0].MentionLink.RightMentionID != "entity:target" || links[0].MentionLink.ObsID != obsB {
			t.Fatalf("ambiguous mention link = %+v", links)
		}
		for _, item := range opsWithKind(result, domain.ItemEntityReg) {
			if item.EntityReg != nil && item.EntityReg.EntityID == mentions[0].Mention.ID {
				t.Fatalf("surface-only mention was registered as an entity: %+v", item.EntityReg)
			}
		}
		if len(result.ReviewComments) != 1 || result.ReviewComments[0].Resolved || result.ReviewComments[0].AnchorRef != "entity:"+mentions[0].Mention.ID {
			t.Fatalf("ambiguous mention review comments = %+v", result.ReviewComments)
		}
	})

	t.Run("conflicting_sources_coexist_with_distinct_obs_ids", func(t *testing.T) {
		cat := catalogWith([]string{"/research"}, map[string]domain.EntityMeta{
			"entity:x": {OwnerSpacePath: "/research"},
		})
		space := spaceWithTerms(kindTerm("entity"), predTerm("revenue", roleDef("subject", "entity"), roleDef("amount", "string")))
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "annual", Filename: "annual.md"}, {SourceID: "correction", Filename: "correction.md"}}
		ir := ExtractionIR{
			Sources: []ExtractedSource{
				{SourceID: "annual", Excerpt: "revenue 10", Timestamps: []domain.MediaTimestamp{{Label: "annual", OffsetSec: 1}}},
				{SourceID: "correction", Excerpt: "revenue 12", Timestamps: []domain.MediaTimestamp{{Label: "correction", OffsetSec: 2}}},
			},
			Entities: []ExtractedEntity{{Action: "APPEND_EXISTING", EntityID: "entity:x"}},
			Claims: []ExtractedClaim{
				{Predicate: "revenue", Args: []ExtractedArg{{EntityID: "entity:x"}, {Scalar: "10"}}, Polarity: "SUPPORT", SourceRef: "annual", Excerpt: "revenue 10", Timestamps: []domain.MediaTimestamp{{Label: "annual-claim", OffsetSec: 3}}},
				{Predicate: "revenue", Args: []ExtractedArg{{EntityID: "entity:x"}, {Scalar: "12"}}, Polarity: "REFUTE", SourceRef: "correction", Excerpt: "revenue 12"},
			},
		}
		baseWikis := map[string]BaseWikiSnapshot{"entity:x": {EntityID: "entity:x", BaseVersion: 2, ContentMarkdown: "# X\n"}}
		result, err := CompileExtractionIR(spec, ir, cat, space, baseWikis, nil)
		if err != nil {
			t.Fatalf("compile conflicting claims: %v", err)
		}
		observations := opsWithKind(result, domain.ItemObservation)
		claims := opsWithKind(result, domain.ItemClaim)
		if len(observations) != 2 || len(claims) != 2 {
			t.Fatalf("observations=%d claims=%d; want two independent observations and claims", len(observations), len(claims))
		}
		obsIDs := map[string]bool{}
		for _, item := range observations {
			if item.Observation == nil || !strings.HasPrefix(item.Observation.ID, "obs-ing-") || !hasASCIIIDChars(item.Observation.ID) {
				t.Fatalf("invalid observation op = %+v", item)
			}
			obsIDs[item.Observation.ID] = true
			if item.Observation.SourceID == "annual" && len(item.Observation.Timestamps) != 2 {
				t.Fatalf("annual timestamps not merged: %+v", item.Observation.Timestamps)
			}
		}
		if len(obsIDs) != 2 {
			t.Fatalf("observation IDs = %v; want two distinct IDs", obsIDs)
		}
		polarityByScalar := map[string]domain.Polarity{}
		for _, item := range claims {
			if item.Claim == nil || item.Claim.ObsID == "" || !obsIDs[item.Claim.ObsID] || len(item.Claim.ArgMentionIDs) != 2 || item.Claim.ArgMentionIDs[0] != "entity:x" || len(item.Claim.ScalarArgIndexes) != 1 || item.Claim.ScalarArgIndexes[0] != 1 {
				t.Fatalf("claim is not formally bound to entity and scalar = %+v", item.Claim)
			}
			polarityByScalar[item.Claim.ArgMentionIDs[1]] = item.Claim.Polarity
		}
		if polarityByScalar["10"] != domain.PolarityPositive || polarityByScalar["12"] != domain.PolarityNegative {
			t.Fatalf("claim polarity/scalar bindings = %v", polarityByScalar)
		}
	})

	t.Run("proposed_term_generates_pinned_warning_and_review_comment", func(t *testing.T) {
		term := domain.TermDef{Name: "revenue", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "company", EntityKind: "string"}, {Name: "amount", EntityKind: "string"}}}
		ir := ExtractionIR{
			Sources:       []ExtractedSource{{SourceID: "src-a", Excerpt: "proposed term"}},
			ProposedTerms: []domain.TermDef{term},
		}
		result, err := CompileExtractionIR(testIngestSpec(), ir, domain.CatalogState{}, domain.SpaceState{}, nil, nil)
		if err != nil {
			t.Fatalf("compile proposed term: %v", err)
		}
		terms := opsWithKind(result, domain.ItemTermDef)
		if len(terms) != 1 || terms[0].TermDef == nil || terms[0].TermDef.OriginSpace != "/research" || terms[0].TermDef.Lifecycle != domain.LifecycleActive {
			t.Fatalf("normalized proposed term = %+v", terms)
		}
		if !strings.HasPrefix(result.SummaryMarkdown, "⚠") || !strings.Contains(result.SummaryMarkdown, "新本体") {
			t.Fatalf("summary does not pin ontology warning: %q", result.SummaryMarkdown)
		}
		if len(result.ReviewComments) != 1 || result.ReviewComments[0].Resolved || result.ReviewComments[0].AnchorRef != "item:TERM_DEF:revenue" {
			t.Fatalf("proposal review comments = %+v", result.ReviewComments)
		}
	})

	t.Run("malformed_ir_or_unknown_field_rejected_fail_closed", func(t *testing.T) {
		unknown, unknownErr := ParseAndValidateExtractionIR([]byte(`{"sources":[],"unknown":true}`), domain.EffectiveOntology{})
		missing, missingErr := ParseAndValidateExtractionIR([]byte(`{"sources":[{"source_id":"s"}]}`), domain.EffectiveOntology{})
		danglingIR := ExtractionIR{Sources: []ExtractedSource{{SourceID: "s", Excerpt: "append"}}, Entities: []ExtractedEntity{{Action: "APPEND_EXISTING", EntityID: "entity:missing"}}}
		_, danglingErr := CompileExtractionIR(testIngestSpec(), danglingIR, domain.CatalogState{}, domain.SpaceState{}, map[string]BaseWikiSnapshot{}, nil)
		if unknownErr == nil || missingErr == nil || len(unknown.Sources)+len(missing.Sources) != 0 {
			t.Fatalf("malformed IR was not rejected: unknown=%v missing=%v", unknownErr, missingErr)
		}
		if danglingErr == nil {
			t.Fatal("APPEND_EXISTING with no matching base wiki was accepted")
		}
	})

	t.Run("incoming_or_negative_cross_space_relation_emits_no_peer_link", func(t *testing.T) {
		cases := []struct{ dir, polarity string }{{"<-", "SUPPORT"}, {"->", "REFUTE"}}
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "s"}}
		cat := catalogWith([]string{"/research", "/other"}, map[string]domain.EntityMeta{
			"entity:x": {OwnerSpacePath: "/research"},
			"entity:y": {OwnerSpacePath: "/other"},
		})
		space := spaceWithTerms(kindTerm("entity"), predTerm("connected_to", roleDef("from", "entity"), roleDef("to", "entity")))
		baseWikis := map[string]BaseWikiSnapshot{"entity:x": {EntityID: "entity:x", BaseVersion: 1, ContentMarkdown: "# X\n"}}
		results := make([]IngestCompileResult, len(cases))
		errs := make([]error, len(cases))
		for i, tc := range cases {
			ir := ExtractionIR{
				Sources: []ExtractedSource{{SourceID: "s", Excerpt: "relationship"}},
				Relations: []ExtractedRelation{{
					Predicate: "connected_to", Dir: tc.dir, Polarity: tc.polarity, SubjectEntityID: "entity:x",
					TargetSpacePath: "/other", TargetEntityID: "entity:y", SourceRef: "s", Excerpt: "relationship",
				}},
			}
			results[i], errs[i] = CompileExtractionIR(spec, ir, cat, space, baseWikis, nil)
		}
		for i, result := range results {
			if errs[i] != nil {
				t.Fatalf("compile %v relation: %v", cases[i], errs[i])
			}
			if got := len(opsWithKind(result, domain.ItemPeerLinkPropose)); got != 0 {
				t.Fatalf("case %v emitted %d forbidden peer-link proposals", cases[i], got)
			}
			for _, item := range opsWithKind(result, domain.ItemWikiDoc) {
				if item.WikiDoc != nil && strings.Contains(item.WikiDoc.ContentMarkdown, "#lnk:") {
					t.Fatalf("case %v emitted forbidden #lnk capsule: %q", cases[i], item.WikiDoc.ContentMarkdown)
				}
			}
		}
	})

	t.Run("existing_entity_wiki_base_resolution", func(t *testing.T) {
		cat := catalogWith([]string{"/research"}, map[string]domain.EntityMeta{
			"entity:acme": {OwnerSpacePath: "/research"},
		})
		space := spaceWithTerms(kindTerm("entity"), predTerm("metric", roleDef("subject", "entity"), roleDef("value", "string")))
		baseMarkdown := "# Acme\n\n[[entity:entity:legacy|legacy]]\n"
		baseWikis := map[string]BaseWikiSnapshot{"entity:acme": {EntityID: "entity:acme", BaseVersion: 3, ContentMarkdown: baseMarkdown}}
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "s", Filename: "s.md"}}

		claimOnly := ExtractionIR{
			Sources: []ExtractedSource{{SourceID: "s", Excerpt: "metric"}},
			Claims:  []ExtractedClaim{{Predicate: "metric", Args: []ExtractedArg{{EntityID: "entity:acme"}, {Scalar: "v"}}, Polarity: "SUPPORT", SourceRef: "s", Excerpt: "metric"}},
		}
		result, err := CompileExtractionIR(spec, claimOnly, cat, space, baseWikis, nil)
		if err != nil {
			t.Fatalf("claim-only existing entity compile: %v", err)
		}
		doc := wikiDocFor(t, result, "entity:acme")
		if doc.BaseVersion != 3 || !strings.HasPrefix(doc.ContentMarkdown, baseMarkdown) {
			t.Fatalf("claim-only wiki base = v%d prefix=%v", doc.BaseVersion, strings.HasPrefix(doc.ContentMarkdown, baseMarkdown))
		}

		conflictingNew := claimOnly
		conflictingNew.Entities = []ExtractedEntity{{Action: "NEW_ENTITY", EntityID: "entity:acme", SurfaceText: "Acme"}}
		if _, err := CompileExtractionIR(spec, conflictingNew, cat, space, baseWikis, nil); err == nil {
			t.Fatal("NEW_ENTITY on a live catalog entity was accepted")
		}

		orphan := ExtractionIR{
			Sources:  []ExtractedSource{{SourceID: "s", Excerpt: "orphan"}},
			Entities: []ExtractedEntity{{Action: "APPEND_EXISTING", EntityID: "entity:orphan"}},
		}
		orphanWikis := map[string]BaseWikiSnapshot{"entity:orphan": {EntityID: "entity:orphan", BaseVersion: 1, ContentMarkdown: "# Orphan\n"}}
		if _, err := CompileExtractionIR(spec, orphan, cat, space, orphanWikis, nil); err == nil {
			t.Fatal("APPEND_EXISTING with only an orphan snapshot was accepted")
		}
	})

	t.Run("relation_subject_resolution", func(t *testing.T) {
		cat := catalogWith([]string{"/research"}, map[string]domain.EntityMeta{
			"entity:alpha": {OwnerSpacePath: "/research"},
			"entity:beta":  {OwnerSpacePath: "/research"},
			"entity:gamma": {OwnerSpacePath: "/research"},
		})
		space := spaceWithTerms(
			kindTerm("entity"),
			predTerm("metric", roleDef("subject", "entity"), roleDef("value", "string")),
			predTerm("connected_to", roleDef("from", "entity"), roleDef("to", "entity")),
		)
		baseWikis := map[string]BaseWikiSnapshot{
			"entity:alpha": {EntityID: "entity:alpha", BaseVersion: 1, ContentMarkdown: "# Alpha\n"},
			"entity:beta":  {EntityID: "entity:beta", BaseVersion: 1, ContentMarkdown: "# Beta\n"},
			"entity:gamma": {EntityID: "entity:gamma", BaseVersion: 1, ContentMarkdown: "# Gamma\n"},
		}
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "A", Filename: "a.md"}, {SourceID: "B", Filename: "b.md"}}
		bound := ExtractionIR{
			Sources:  []ExtractedSource{{SourceID: "A", Excerpt: "alpha claim"}, {SourceID: "B", Excerpt: "beta relation"}},
			Entities: []ExtractedEntity{{Action: "APPEND_EXISTING", EntityID: "entity:alpha"}, {Action: "APPEND_EXISTING", EntityID: "entity:beta"}},
			Claims:   []ExtractedClaim{{Predicate: "metric", Args: []ExtractedArg{{EntityID: "entity:alpha"}, {Scalar: "1"}}, Polarity: "SUPPORT", SourceRef: "A", Excerpt: "alpha claim"}},
			Relations: []ExtractedRelation{{
				Predicate: "connected_to", Dir: "->", Polarity: "SUPPORT", SubjectEntityID: "entity:beta",
				TargetEntityID: "entity:gamma", SourceRef: "B", Excerpt: "beta relation",
			}},
		}
		result, err := CompileExtractionIR(spec, bound, cat, space, baseWikis, nil)
		if err != nil {
			t.Fatalf("bound relation compile: %v", err)
		}
		foundBetaClaim := false
		for _, item := range opsWithKind(result, domain.ItemClaim) {
			if item.Claim != nil && item.Claim.Predicate == "connected_to" {
				if !reflect.DeepEqual(item.Claim.ArgMentionIDs, []string{"entity:beta", "entity:gamma"}) {
					t.Fatalf("relation claim args = %v, want beta->gamma", item.Claim.ArgMentionIDs)
				}
				foundBetaClaim = true
			}
		}
		if !foundBetaClaim {
			t.Fatal("relation claim for beta was not emitted")
		}
		if !strings.Contains(wikiDocFor(t, result, "entity:beta").ContentMarkdown, "rel:connected_to") {
			t.Fatal("beta wiki missing relation capsule")
		}
		if strings.Contains(wikiDocFor(t, result, "entity:alpha").ContentMarkdown, "rel:connected_to") {
			t.Fatal("alpha wiki incorrectly received beta's relation capsule")
		}

		ambiguous := bound
		ambiguous.Relations = []ExtractedRelation{{
			Predicate: "connected_to", Dir: "->", Polarity: "SUPPORT",
			TargetEntityID: "entity:gamma", SourceRef: "B", Excerpt: "beta relation",
		}}
		if _, err := CompileExtractionIR(spec, ambiguous, cat, space, baseWikis, nil); err == nil {
			t.Fatal("ambiguous relation without subject_entity_id was accepted")
		}

		noSubject := ExtractionIR{
			Sources: []ExtractedSource{{SourceID: "B", Excerpt: "orphan relation"}},
			Relations: []ExtractedRelation{{
				Predicate: "connected_to", Dir: "->", Polarity: "SUPPORT",
				TargetEntityID: "entity:gamma", SourceRef: "B", Excerpt: "orphan relation",
			}},
		}
		if _, err := CompileExtractionIR(spec, noSubject, cat, space, baseWikis, nil); err == nil {
			t.Fatal("relation with no possible subject was accepted")
		}

		selfLoop := bound
		selfLoop.Relations = []ExtractedRelation{{
			Predicate: "connected_to", Dir: "->", Polarity: "SUPPORT", SubjectEntityID: "entity:alpha",
			TargetEntityID: "entity:alpha", SourceRef: "B", Excerpt: "self loop",
		}}
		if _, err := CompileExtractionIR(spec, selfLoop, cat, space, baseWikis, nil); err == nil {
			t.Fatal("resolved self-loop relation was accepted")
		}
	})

	t.Run("relation_target_ownership_and_peer_link_gating", func(t *testing.T) {
		cat := catalogWith([]string{"/research", "/suppliers"}, map[string]domain.EntityMeta{
			"entity:src":       {OwnerSpacePath: "/research"},
			"entity:localpeer": {OwnerSpacePath: "/research"},
			"entity:peer":      {OwnerSpacePath: "/suppliers"},
		})
		space := spaceWithTerms(kindTerm("entity"), predTerm("supports", roleDef("source", "entity"), roleDef("target", "entity")))
		baseWikis := map[string]BaseWikiSnapshot{"entity:src": {EntityID: "entity:src", BaseVersion: 1, ContentMarkdown: "# Src\n"}}
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "s", Filename: "s.md"}}
		baseRel := ExtractedRelation{Predicate: "supports", Dir: "->", Polarity: "SUPPORT", SubjectEntityID: "entity:src", TargetSpacePath: "/suppliers", TargetEntityID: "entity:peer", SourceRef: "s", Excerpt: "support"}

		unknown := ExtractionIR{Sources: []ExtractedSource{{SourceID: "s", Excerpt: "x"}}, Relations: []ExtractedRelation{func() ExtractedRelation { rel := baseRel; rel.TargetEntityID = "entity:missing"; return rel }()}}
		if _, err := CompileExtractionIR(spec, unknown, cat, space, baseWikis, nil); err == nil {
			t.Fatal("unknown remote relation target was accepted")
		}
		mismatched := ExtractionIR{Sources: []ExtractedSource{{SourceID: "s", Excerpt: "x"}}, Relations: []ExtractedRelation{func() ExtractedRelation { rel := baseRel; rel.TargetEntityID = "entity:localpeer"; return rel }()}}
		if _, err := CompileExtractionIR(spec, mismatched, cat, space, baseWikis, nil); err == nil {
			t.Fatal("mismatched remote relation target was accepted")
		}

		outgoing := ExtractionIR{Sources: []ExtractedSource{{SourceID: "s", Excerpt: "support"}}, Relations: []ExtractedRelation{baseRel}}
		result, err := CompileExtractionIR(spec, outgoing, cat, space, baseWikis, nil)
		if err != nil {
			t.Fatalf("live remote outgoing compile: %v", err)
		}
		links := opsWithKind(result, domain.ItemPeerLinkPropose)
		if len(links) != 1 || links[0].PeerLinkPropose == nil {
			t.Fatalf("peer link proposals = %+v", links)
		}
		link := links[0].PeerLinkPropose
		if link.LinkID == "" || link.SourceSpacePath != "/research" || link.SourceEntityID != "entity:src" || link.TargetSpacePath != "/suppliers" || link.TargetEntityID != "entity:peer" || link.Predicate != "supports" || link.EvidenceOriginSpace != "/research" || link.EvidenceClaimID == "" {
			t.Fatalf("peer link proposal = %+v", link)
		}
		relationClaimID := ""
		for _, item := range opsWithKind(result, domain.ItemClaim) {
			if item.Claim != nil && item.Claim.Predicate == "supports" {
				relationClaimID = item.Claim.ID
				if !reflect.DeepEqual(item.Claim.ArgMentionIDs, []string{"entity:src", "entity:peer"}) {
					t.Fatalf("relation claim args = %v", item.Claim.ArgMentionIDs)
				}
			}
		}
		if relationClaimID == "" || link.EvidenceClaimID != relationClaimID {
			t.Fatalf("peer link evidence claim = %q, relation claim = %q", link.EvidenceClaimID, relationClaimID)
		}
		doc := wikiDocFor(t, result, "entity:src")
		if !strings.Contains(doc.ContentMarkdown, "#lnk:"+link.LinkID) {
			t.Fatalf("wiki missing #lnk:%s: %s", link.LinkID, doc.ContentMarkdown)
		}
		parsed := parseCompiledWiki(t, doc.ContentMarkdown, map[string]int{"supports": 2})
		foundLink := false
		for _, primitive := range parsed {
			if primitive.Kind == collab.PrimitiveRelation && primitive.LinkID == link.LinkID && primitive.ClaimID == relationClaimID && primitive.EntityID == "entity:peer" {
				foundLink = true
			}
		}
		if !foundLink {
			t.Fatalf("parsed wiki missing relation primitive for link %q claim %q: %+v", link.LinkID, relationClaimID, parsed)
		}
		for _, item := range opsWithKind(result, domain.ItemEntityReg) {
			if item.EntityReg != nil && item.EntityReg.EntityID == "entity:peer" {
				t.Fatalf("remote target was registered locally: %+v", item.EntityReg)
			}
		}

		omitted := ExtractionIR{Sources: []ExtractedSource{{SourceID: "s", Excerpt: "support"}}, Relations: []ExtractedRelation{func() ExtractedRelation { rel := baseRel; rel.TargetSpacePath = ""; return rel }()}}
		omittedResult, err := CompileExtractionIR(spec, omitted, cat, space, baseWikis, nil)
		if err != nil || len(opsWithKind(omittedResult, domain.ItemPeerLinkPropose)) != 1 {
			t.Fatalf("omitted target space for known foreign owner: err=%v links=%d", err, len(opsWithKind(omittedResult, domain.ItemPeerLinkPropose)))
		}

		for _, tc := range []struct{ dir, polarity string }{{"<-", "SUPPORT"}, {"->", "REFUTE"}} {
			rel := baseRel
			rel.Dir = tc.dir
			rel.Polarity = tc.polarity
			ir := ExtractionIR{Sources: []ExtractedSource{{SourceID: "s", Excerpt: "support"}}, Relations: []ExtractedRelation{rel}}
			caseResult, err := CompileExtractionIR(spec, ir, cat, space, baseWikis, nil)
			if err != nil {
				t.Fatalf("case %v/%v compile: %v", tc.dir, tc.polarity, err)
			}
			if got := len(opsWithKind(caseResult, domain.ItemPeerLinkPropose)); got != 0 {
				t.Fatalf("case %v/%v emitted %d peer links", tc.dir, tc.polarity, got)
			}
			if strings.Contains(wikiDocFor(t, caseResult, "entity:src").ContentMarkdown, "#lnk:") {
				t.Fatalf("case %v/%v emitted #lnk", tc.dir, tc.polarity)
			}
		}
	})

	t.Run("claim_entity_arguments_are_formally_resolved", func(t *testing.T) {
		cat := catalogWith([]string{"/research"}, map[string]domain.EntityMeta{
			"entity:a": {OwnerSpacePath: "/research"},
		})
		space := spaceWithTerms(kindTerm("entity"), predTerm("pairs", roleDef("left", "entity"), roleDef("right", "entity")))
		baseWikis := map[string]BaseWikiSnapshot{"entity:a": {EntityID: "entity:a", BaseVersion: 1, ContentMarkdown: "# A\n"}}
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "s", Filename: "s.md"}}

		unknown := ExtractionIR{
			Sources: []ExtractedSource{{SourceID: "s", Excerpt: "pairs"}},
			Claims:  []ExtractedClaim{{Predicate: "pairs", Args: []ExtractedArg{{EntityID: "entity:a"}, {EntityID: "entity:typo"}}, Polarity: "SUPPORT", SourceRef: "s", Excerpt: "pairs"}},
		}
		if _, err := CompileExtractionIR(spec, unknown, cat, space, baseWikis, nil); err == nil {
			t.Fatal("dangling entity argument was accepted")
		}

		mentionRef := ExtractionIR{
			Sources: []ExtractedSource{{SourceID: "s", Excerpt: "pairs"}},
			Entities: []ExtractedEntity{{
				Action: "AMBIGUOUS_MENTION", SurfaceText: "B", SourceRef: "s", PossiblySameTargets: []string{"entity:a"},
			}},
			Claims: []ExtractedClaim{{Predicate: "pairs", Args: []ExtractedArg{{EntityID: "entity:a"}, {EntityID: "mention:surface"}}, Polarity: "SUPPORT", SourceRef: "s", Excerpt: "pairs"}},
		}
		if _, err := CompileExtractionIR(spec, mentionRef, cat, space, baseWikis, nil); err == nil {
			t.Fatal("surface-only mention ID used as a formal entity argument was accepted")
		}

		positive := ExtractionIR{
			Sources:  []ExtractedSource{{SourceID: "s", Excerpt: "pairs"}},
			Entities: []ExtractedEntity{{Action: "NEW_ENTITY", EntityID: "entity:b", SurfaceText: "B", ObjectKind: domain.ObjectKindEntity}},
			Claims:   []ExtractedClaim{{Predicate: "pairs", Args: []ExtractedArg{{EntityID: "entity:a"}, {EntityID: "entity:b"}}, Polarity: "SUPPORT", SourceRef: "s", Excerpt: "pairs"}},
		}
		result, err := CompileExtractionIR(spec, positive, cat, space, baseWikis, nil)
		if err != nil {
			t.Fatalf("explicit new entity claim compile: %v", err)
		}
		claims := opsWithKind(result, domain.ItemClaim)
		if len(claims) != 1 || claims[0].Claim == nil || !reflect.DeepEqual(claims[0].Claim.ArgMentionIDs, []string{"entity:a", "entity:b"}) {
			t.Fatalf("claim formal args = %+v", claims)
		}
		parsed := parseCompiledWiki(t, wikiDocFor(t, result, "entity:a").ContentMarkdown, map[string]int{"pairs": 2})
		foundClaim := false
		for _, primitive := range parsed {
			if primitive.Kind == collab.PrimitiveClaim && primitive.Predicate == "pairs" && len(primitive.Args) == 2 {
				if primitive.Args[0].Kind != collab.PrimitiveArgSelf || primitive.Args[1].Kind != collab.PrimitiveArgEntity || primitive.Args[1].Value != "entity:b" {
					t.Fatalf("claim capsule args = %+v", primitive.Args)
				}
				foundClaim = true
			}
		}
		if !foundClaim {
			t.Fatalf("wiki missing pairs claim capsule: %s", wikiDocFor(t, result, "entity:a").ContentMarkdown)
		}
	})

	t.Run("source_provenance_reconciliation", func(t *testing.T) {
		cat := catalogWith([]string{"/research"}, map[string]domain.EntityMeta{
			"entity:x": {OwnerSpacePath: "/research"},
		})
		space := spaceWithTerms(kindTerm("entity"), predTerm("note", roleDef("subject", "entity"), roleDef("value", "string")))
		baseWikis := map[string]BaseWikiSnapshot{"entity:x": {EntityID: "entity:x", BaseVersion: 1, ContentMarkdown: "# X\n"}}
		spec := testIngestSpec()
		spec.Sources = []IngestSource{
			{SourceID: "A", Filename: "a.md"},
			{SourceID: "B", BlobID: "blob-b", Filename: "b.md"},
		}

		missingB := ExtractionIR{Sources: []ExtractedSource{{SourceID: "A", Excerpt: "a"}}}
		if _, err := CompileExtractionIR(spec, missingB, cat, space, baseWikis, nil); err == nil {
			t.Fatal("missing task material B was accepted")
		}
		extraC := ExtractionIR{Sources: []ExtractedSource{{SourceID: "A", Excerpt: "a"}, {SourceID: "B", Excerpt: "b"}, {SourceID: "C", Excerpt: "c"}}}
		if _, err := CompileExtractionIR(spec, extraC, cat, space, baseWikis, nil); err == nil {
			t.Fatal("unknown extra source C was accepted")
		}
		misattributedBlob := ExtractionIR{Sources: []ExtractedSource{{SourceID: "A", Excerpt: "a", BlobID: "blob-b"}, {SourceID: "B", Excerpt: "b", BlobID: "blob-b"}}}
		if _, err := CompileExtractionIR(spec, misattributedBlob, cat, space, baseWikis, nil); err == nil {
			t.Fatal("source A pointing at B's blob was accepted")
		}
		urlSpec := spec
		urlSpec.Sources = []IngestSource{{SourceID: "A", Filename: "a.md"}, {SourceID: "B", ExternalURL: "https://b.test/doc", Filename: "b.md"}}
		misattributedURL := ExtractionIR{Sources: []ExtractedSource{{SourceID: "A", Excerpt: "a", ExternalURL: "https://b.test/doc"}, {SourceID: "B", Excerpt: "b", ExternalURL: "https://b.test/doc"}}}
		if _, err := CompileExtractionIR(urlSpec, misattributedURL, cat, space, baseWikis, nil); err == nil {
			t.Fatal("source A pointing at B's URL was accepted")
		}

		completeSpec := spec
		completeSpec.Sources = []IngestSource{
			{SourceID: "A", BlobID: "blob-a", Filename: "a.md"},
			{SourceID: "B", ExternalURL: "https://b.test/doc", Filename: "b.md"},
		}
		complete := ExtractionIR{
			Sources: []ExtractedSource{
				{SourceID: "A", Excerpt: "a", Timestamps: []domain.MediaTimestamp{{Label: "a", OffsetSec: 1}}},
				{SourceID: "B", Excerpt: "b", Timestamps: []domain.MediaTimestamp{{Label: "b", OffsetSec: 2}}},
			},
			Claims: []ExtractedClaim{
				{Predicate: "note", Args: []ExtractedArg{{EntityID: "entity:x"}, {Scalar: "one"}}, Polarity: "SUPPORT", SourceRef: "A", Excerpt: "one"},
				{Predicate: "note", Args: []ExtractedArg{{EntityID: "entity:x"}, {Scalar: "two"}}, Polarity: "SUPPORT", SourceRef: "B", Excerpt: "two"},
			},
		}
		result, err := CompileExtractionIR(completeSpec, complete, cat, space, baseWikis, nil)
		if err != nil {
			t.Fatalf("complete provenance compile: %v", err)
		}
		observations := opsWithKind(result, domain.ItemObservation)
		if len(observations) != 2 {
			t.Fatalf("observations = %d, want 2", len(observations))
		}
		obsBySource := map[string]domain.Observation{}
		for _, item := range observations {
			if item.Observation != nil {
				obsBySource[item.Observation.SourceID] = *item.Observation
			}
		}
		if obsBySource["A"].BlobID != "blob-a" || obsBySource["A"].ExternalURL != "" || len(obsBySource["A"].Timestamps) != 1 || obsBySource["A"].Timestamps[0].Label != "a" {
			t.Fatalf("observation A = %+v", obsBySource["A"])
		}
		if obsBySource["B"].ExternalURL != "https://b.test/doc" || obsBySource["B"].BlobID != "" || len(obsBySource["B"].Timestamps) != 1 || obsBySource["B"].Timestamps[0].Label != "b" {
			t.Fatalf("observation B = %+v", obsBySource["B"])
		}
		claims := opsWithKind(result, domain.ItemClaim)
		if len(claims) != 2 {
			t.Fatalf("claims = %d, want 2", len(claims))
		}
		obsIDs := map[string]bool{}
		for _, item := range claims {
			if item.Claim == nil || item.Claim.ObsID == "" {
				t.Fatalf("claim missing obs binding: %+v", item)
			}
			obsIDs[item.Claim.ObsID] = true
		}
		if len(obsIDs) != 2 {
			t.Fatalf("claims share obs bindings: %v", obsIDs)
		}
	})

	t.Run("ontology_proposals_are_reviewed_and_normalized_conflicts_rejected", func(t *testing.T) {
		cat := catalogWith([]string{"/research"}, map[string]domain.EntityMeta{
			"entity:x": {OwnerSpacePath: "/research"},
		})
		space := spaceWithTerms(kindTerm("entity"), predTerm("revenue", roleDef("subject", "entity"), roleDef("amount", "string")))
		baseWikis := map[string]BaseWikiSnapshot{"entity:x": {EntityID: "entity:x", BaseVersion: 1, ContentMarkdown: "# X\n"}}
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "s", Filename: "s.md"}}

		variant := ExtractionIR{
			Sources: []ExtractedSource{{SourceID: "s", Excerpt: "variant"}},
			Claims:  []ExtractedClaim{{Predicate: "ReVeNuE", Args: []ExtractedArg{{EntityID: "entity:x"}, {Scalar: "5"}}, Polarity: "SUPPORT", SourceRef: "s", Excerpt: "variant"}},
		}
		if result, err := CompileExtractionIR(spec, variant, cat, space, baseWikis, nil); err == nil || len(result.Ops) != 0 {
			t.Fatalf("normalized predicate collision accepted: err=%v ops=%d", err, len(result.Ops))
		}

		implicit := ExtractionIR{
			Sources: []ExtractedSource{{SourceID: "s", Excerpt: "cost"}},
			Claims:  []ExtractedClaim{{Predicate: "cost", Args: []ExtractedArg{{EntityID: "entity:x"}, {Scalar: "5"}}, Polarity: "SUPPORT", SourceRef: "s", Excerpt: "cost"}},
		}
		if result, err := CompileExtractionIR(spec, implicit, cat, space, baseWikis, nil); err == nil || len(result.Ops) != 0 {
			t.Fatalf("implicit undeclared predicate accepted: err=%v ops=%d", err, len(result.Ops))
		}

		explicit := ExtractionIR{
			Sources:       []ExtractedSource{{SourceID: "s", Excerpt: "cost"}},
			ProposedTerms: []domain.TermDef{predTerm("cost", roleDef("subject", "entity"), roleDef("amount", "string"))},
			Claims:        []ExtractedClaim{{Predicate: "cost", Args: []ExtractedArg{{EntityID: "entity:x"}, {Scalar: "5"}}, Polarity: "SUPPORT", SourceRef: "s", Excerpt: "cost"}},
		}
		result, err := CompileExtractionIR(spec, explicit, cat, space, baseWikis, nil)
		if err != nil {
			t.Fatalf("explicit proposed predicate compile: %v", err)
		}
		terms := opsWithKind(result, domain.ItemTermDef)
		if len(terms) != 1 || terms[0].TermDef == nil || terms[0].TermDef.Name != "cost" || terms[0].TermDef.OriginSpace != "/research" || terms[0].TermDef.Lifecycle != domain.LifecycleActive {
			t.Fatalf("proposed cost term = %+v", terms)
		}
		foundComment := false
		for _, comment := range result.ReviewComments {
			if !comment.Resolved && comment.AnchorRef == "item:TERM_DEF:cost" {
				foundComment = true
			}
		}
		if !foundComment || !strings.HasPrefix(result.SummaryMarkdown, "⚠") {
			t.Fatalf("missing proposal warning/review: comments=%+v summary=%q", result.ReviewComments, result.SummaryMarkdown)
		}
		if !strings.Contains(wikiDocFor(t, result, "entity:x").ContentMarkdown, "claim:cost(") {
			t.Fatalf("wiki missing explicit cost claim capsule")
		}
	})

	t.Run("surface_mention_source_target_and_kind_validation", func(t *testing.T) {
		cat := catalogWith([]string{"/research"}, map[string]domain.EntityMeta{
			"entity:target": {OwnerSpacePath: "/research"},
			"company:x":     {OwnerSpacePath: "/research"},
		})
		space := spaceWithTerms(kindTerm("entity"))
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "a", Filename: "a.md"}, {SourceID: "b", Filename: "b.md"}}

		valid := ExtractionIR{
			Sources: []ExtractedSource{{SourceID: "a", Excerpt: "a"}, {SourceID: "b", Excerpt: "b"}},
			Entities: []ExtractedEntity{{
				Action: "AMBIGUOUS_MENTION", SurfaceText: "amb", SourceRef: "b", PossiblySameTargets: []string{"entity:target"},
			}},
		}
		result, err := CompileExtractionIR(spec, valid, cat, space, nil, nil)
		if err != nil {
			t.Fatalf("valid mention compile: %v", err)
		}
		obsB := ""
		for _, item := range opsWithKind(result, domain.ItemObservation) {
			if item.Observation != nil && item.Observation.SourceID == "b" {
				obsB = item.Observation.ID
			}
		}
		mentions := opsWithKind(result, domain.ItemMention)
		links := opsWithKind(result, domain.ItemMentionLink)
		if len(mentions) != 1 || mentions[0].Mention == nil || mentions[0].Mention.ObsID != obsB || mentions[0].Mention.EntityKind != "entity" {
			t.Fatalf("mention = %+v, want obs %q kind entity", mentions, obsB)
		}
		if len(links) != 1 || links[0].MentionLink == nil || links[0].MentionLink.ObsID != obsB || links[0].MentionLink.RightMentionID != "entity:target" {
			t.Fatalf("mention link = %+v, want obs %q target entity:target", links, obsB)
		}
		if len(result.ReviewComments) != 1 || result.ReviewComments[0].Resolved || result.ReviewComments[0].AnchorRef != "entity:"+mentions[0].Mention.ID {
			t.Fatalf("mention comments = %+v", result.ReviewComments)
		}
		for _, item := range opsWithKind(result, domain.ItemEntityReg) {
			if item.EntityReg != nil && item.EntityReg.EntityID == mentions[0].Mention.ID {
				t.Fatalf("mention registered as entity: %+v", item.EntityReg)
			}
		}

		ambiguousSource := valid
		ambiguousSource.Entities = []ExtractedEntity{{Action: "AMBIGUOUS_MENTION", SurfaceText: "amb", PossiblySameTargets: []string{"entity:target"}}}
		if _, err := CompileExtractionIR(spec, ambiguousSource, cat, space, nil, nil); err == nil {
			t.Fatal("mention without source_ref in a multi-source batch was accepted")
		}

		missingTarget := valid
		missingTarget.Entities = []ExtractedEntity{{Action: "AMBIGUOUS_MENTION", SurfaceText: "amb", SourceRef: "b", PossiblySameTargets: []string{"entity:missing"}}}
		if _, err := CompileExtractionIR(spec, missingTarget, cat, space, nil, nil); err == nil {
			t.Fatal("mention targeting a missing catalog entity was accepted")
		}

		unavailableKind := ExtractionIR{
			Sources: []ExtractedSource{{SourceID: "a", Excerpt: "a"}, {SourceID: "b", Excerpt: "b"}},
			Entities: []ExtractedEntity{{
				Action: "AMBIGUOUS_MENTION", SurfaceText: "amb", SourceRef: "b", PossiblySameTargets: []string{"company:x"},
			}},
		}
		if _, err := CompileExtractionIR(spec, unavailableKind, cat, space, nil, nil); err == nil {
			t.Fatal("mention targeting an entity with an inactive kind was accepted")
		}
	})

	t.Run("scalar_wiki_ledger_roundtrip_and_validation", func(t *testing.T) {
		cat := catalogWith([]string{"/research"}, map[string]domain.EntityMeta{
			"entity:x": {OwnerSpacePath: "/research"},
		})
		space := spaceWithTerms(kindTerm("entity"), predTerm("metric", roleDef("subject", "entity"), roleDef("value", "string")))
		baseWikis := map[string]BaseWikiSnapshot{"entity:x": {EntityID: "entity:x", BaseVersion: 1, ContentMarkdown: "# X\n"}}
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "s", Filename: "s.md"}}

		build := func(scalar string) ExtractionIR {
			return ExtractionIR{
				Sources: []ExtractedSource{{SourceID: "s", Excerpt: "metric"}},
				Claims:  []ExtractedClaim{{Predicate: "metric", Args: []ExtractedArg{{EntityID: "entity:x"}, {Scalar: scalar}}, Polarity: "SUPPORT", SourceRef: "s", Excerpt: "metric"}},
			}
		}
		for _, unsupported := range []string{"line1\nline2", "   ", "\t"} {
			result, err := CompileExtractionIR(spec, build(unsupported), cat, space, baseWikis, nil)
			if err == nil || len(result.Ops) != 0 {
				t.Fatalf("unsupported scalar %q accepted: err=%v ops=%d", unsupported, err, len(result.Ops))
			}
		}

		scalar := `a"b\c`
		result, err := CompileExtractionIR(spec, build(scalar), cat, space, baseWikis, nil)
		if err != nil {
			t.Fatalf("supported quote/backslash scalar compile: %v", err)
		}
		claims := opsWithKind(result, domain.ItemClaim)
		if len(claims) != 1 || claims[0].Claim == nil || claims[0].Claim.ArgMentionIDs[1] != scalar {
			t.Fatalf("claim scalar binding = %+v, want %q", claims, scalar)
		}
		parsed := parseCompiledWiki(t, wikiDocFor(t, result, "entity:x").ContentMarkdown, map[string]int{"metric": 2})
		found := false
		for _, primitive := range parsed {
			if primitive.Kind == collab.PrimitiveClaim && primitive.Predicate == "metric" && len(primitive.Args) == 2 {
				if primitive.Args[1].Kind != collab.PrimitiveArgScalar || primitive.Args[1].Value != scalar {
					t.Fatalf("wiki scalar arg = %+v, want %q", primitive.Args[1], scalar)
				}
				found = true
			}
		}
		if !found {
			t.Fatalf("wiki missing metric claim capsule")
		}
	})

	t.Run("new_entity_title_is_literal_and_parser_clean", func(t *testing.T) {
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "src-a", Filename: "a.md"}}
		ir := ExtractionIR{
			Sources:  []ExtractedSource{{SourceID: "src-a", Excerpt: "new entity"}},
			Entities: []ExtractedEntity{{Action: "NEW_ENTITY", EntityID: "entity:acme", SurfaceText: "Acme [[Archived]]", ObjectKind: domain.ObjectKindEntity}},
		}
		result, err := CompileExtractionIR(spec, ir, domain.CatalogState{}, spaceWithTerms(kindTerm("entity")), nil, nil)
		if err != nil {
			t.Fatalf("bracketed title compile: %v", err)
		}
		doc := wikiDocFor(t, result, "entity:acme")
		if doc.BaseVersion != 0 || !strings.HasPrefix(doc.ContentMarkdown, "# ") || !strings.Contains(doc.ContentMarkdown, "Archived") {
			t.Fatalf("title-only wiki = %+v", doc)
		}
		parsed := parseCompiledWiki(t, doc.ContentMarkdown, nil)
		if len(parsed) != 0 {
			t.Fatalf("bracketed title produced wiki primitives: %+v", parsed)
		}

		plain := ExtractionIR{
			Sources:  []ExtractedSource{{SourceID: "src-a", Excerpt: "new entity"}},
			Entities: []ExtractedEntity{{Action: "NEW_ENTITY", EntityID: "entity:plain", SurfaceText: "Plain", ObjectKind: domain.ObjectKindEntity}},
		}
		plainResult, err := CompileExtractionIR(spec, plain, domain.CatalogState{}, spaceWithTerms(kindTerm("entity")), nil, nil)
		if err != nil {
			t.Fatalf("plain title compile: %v", err)
		}
		plainDoc := wikiDocFor(t, plainResult, "entity:plain")
		if plainDoc.BaseVersion != 0 || plainDoc.ContentMarkdown != "# Plain\n" {
			t.Fatalf("plain title wiki = %+v", plainDoc)
		}
	})

	t.Run("proposed_rule_lifecycle_and_case_binding", func(t *testing.T) {
		space := spaceWithTerms(
			predTerm("p", roleDef("value", "string")),
			predTerm("q", roleDef("value", "string")),
		)
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "src-a", Filename: "a.md"}}
		draft := ExtractionIR{
			Sources: []ExtractedSource{{SourceID: "src-a", Excerpt: "rule"}},
			ProposedRules: []domain.RuleDef{{
				ID: "case-rule", MangleClause: "p(X) :- q(X).", Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-a",
			}},
		}
		result, err := CompileExtractionIR(spec, draft, domain.CatalogState{}, space, nil, nil)
		if err != nil {
			t.Fatalf("draft case rule compile: %v", err)
		}
		rules := opsWithKind(result, domain.ItemRuleDef)
		if len(rules) != 1 || rules[0].RuleDef == nil || rules[0].RuleDef.Lifecycle != domain.LifecycleDraftLocal || rules[0].RuleDef.BoundCaseID != "case-a" || rules[0].RuleDef.OriginSpace != "/research" {
			t.Fatalf("draft rule = %+v", rules)
		}
		foundComment := false
		for _, comment := range result.ReviewComments {
			if !comment.Resolved && comment.AnchorRef == "item:RULE_DEF:case-rule" {
				foundComment = true
			}
		}
		if !foundComment {
			t.Fatalf("missing rule review comment: %+v", result.ReviewComments)
		}

		active := draft
		active.ProposedRules = []domain.RuleDef{{
			ID: "case-rule", MangleClause: "p(X) :- q(X).", Lifecycle: domain.LifecycleActive, BoundCaseID: "case-a",
		}}
		if result, err := CompileExtractionIR(spec, active, domain.CatalogState{}, space, nil, nil); err == nil || len(result.Ops) != 0 {
			t.Fatalf("case-bound ACTIVE rule accepted: err=%v ops=%d", err, len(result.Ops))
		}
	})
}

func TestIngestCompiler_Adversarial(t *testing.T) {
	// Probe 1: N/A (compiler calls are pure deterministic functions with no shared state or lifecycle hooks).
	// Probe 2: same raw key is used by sources, entities, and claims in the mixed-kind batch; generated IDs are checked independently.
	// Probe 3: parsed Markdown AST fields, escaped scalar/text values, and operation IDs are independently inspected, not self-reported.
	// Probe 4: N/A (no persistence, asynchronous work, or mutable cache exists in this package contract).
	// Probe 5: strict JSON bytes and the production Markdown parser boundary are exercised directly; server production wiring is in the CE-31 test.
	t.Run("unclosed_fence_cannot_swallow_appended_capsules", func(t *testing.T) {
		base := "before\n```go\nnot closed\n"
		_, err := AppendWikiSupplement(base, WikiSupplement{SourceLabel: "x", Capsules: []string{"[[claim:p(self)#clm:clm-ing-aa@obs:obs-ing-bb|evidence]]"}}, map[string]int{"p": 1})
		if err == nil {
			t.Fatal("appending below an unclosed fenced block succeeded")
		}
	})

	t.Run("inline_code_capsule_cannot_offset_missing_capsule", func(t *testing.T) {
		base := "# Existing\n\n"
		sup := WikiSupplement{
			SourceLabel: "mixed",
			Capsules: []string{
				"`[[claim:p(self)#clm:clm-ing-aa@obs:obs-ing-bb|inline]]`",
				"[[claim:p(self)#clm:clm-ing-cc@obs:obs-ing-dd|one]]\n[[claim:p(self)#clm:clm-ing-ee@obs:obs-ing-ff|two]]",
			},
		}
		if _, err := AppendWikiSupplement(base, sup, map[string]int{"p": 1}); err == nil {
			t.Fatal("inline-code wrapped capsule offset by a two-capsule entry was accepted")
		}
	})

	t.Run("display_and_scalar_escaping_roundtrip", func(t *testing.T) {
		base := "# 星海\n\n"
		sup := WikiSupplement{SourceLabel: "slash\\ pipe| close] newline\n", Capsules: []string{`[[claim:revenue(self,"a\"b\\c")#clm:clm-ing-aa@obs:obs-ing-bb|x\\\\y\|z\] # [文字\]]]`}}
		after, err := AppendWikiSupplement(base, sup, map[string]int{"revenue": 2})
		if err != nil {
			t.Fatalf("append escaped capsule: %v", err)
		}
		parsed := parseCompiledWiki(t, after, map[string]int{"revenue": 2})
		if len(parsed) != 1 {
			t.Fatalf("escaped capsule parse = %d nodes, want 1", len(parsed))
		}
		if parsed[0].Text != `x\\y|z] # [文字]` || len(parsed[0].Args) != 2 || parsed[0].Args[1].Kind != collab.PrimitiveArgScalar || parsed[0].Args[1].Value != `a"b\c` {
			t.Fatalf("escaped capsule AST = %+v", parsed[0])
		}
	})

	t.Run("heading_source_label_with_brackets_is_literal", func(t *testing.T) {
		base := "# Existing\n"
		after, err := AppendWikiSupplement(base, WikiSupplement{
			SourceLabel: "ACME [[Q4]].md",
			Capsules:    []string{"[[claim:p(self)#clm:clm-ing-aa@obs:obs-ing-bb|evidence]]"},
		}, map[string]int{"p": 1})
		if err != nil {
			t.Fatalf("append with bracketed source label: %v", err)
		}
		if !strings.HasPrefix(after, base) {
			t.Fatalf("prefix not preserved: %q", after)
		}
		parsed := parseCompiledWiki(t, after, map[string]int{"p": 1})
		if len(parsed) != 1 || parsed[0].Kind != collab.PrimitiveClaim || parsed[0].ClaimID != "clm-ing-aa" {
			t.Fatalf("bracketed source label produced unexpected AST: %+v", parsed)
		}
	})

	t.Run("batch_sources_have_stable_unique_ascii_ids", func(t *testing.T) {
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "shared-1", BlobID: "shared"}, {SourceID: "shared-2", BlobID: "shared"}, {SourceID: "shared-3", ExternalURL: "https://example.test/c"}}
		space := spaceWithTerms(kindTerm("entity"), predTerm("shared", roleDef("subject", "entity"), roleDef("value", "string")))
		ir := ExtractionIR{
			Sources:  []ExtractedSource{{SourceID: "shared-1", Excerpt: "one"}, {SourceID: "shared-2", Excerpt: "two"}, {SourceID: "shared-3", Excerpt: "three"}},
			Entities: []ExtractedEntity{{Action: "NEW_ENTITY", EntityID: "shared-1", SurfaceText: "shared"}, {Action: "NEW_ENTITY", EntityID: "shared-2", SurfaceText: "shared"}, {Action: "NEW_ENTITY", EntityID: "shared-3", SurfaceText: "shared"}},
			Claims:   []ExtractedClaim{{Predicate: "shared", Args: []ExtractedArg{{EntityID: "shared-1"}, {Scalar: "one"}}, Polarity: "SUPPORT", SourceRef: "shared-1", Excerpt: "one"}, {Predicate: "shared", Args: []ExtractedArg{{EntityID: "shared-2"}, {Scalar: "two"}}, Polarity: "SUPPORT", SourceRef: "shared-2", Excerpt: "two"}, {Predicate: "shared", Args: []ExtractedArg{{EntityID: "shared-3"}, {Scalar: "three"}}, Polarity: "SUPPORT", SourceRef: "shared-3", Excerpt: "three"}},
		}
		first, err := CompileExtractionIR(spec, ir, domain.CatalogState{}, space, nil, nil)
		second, secondErr := CompileExtractionIR(spec, ir, domain.CatalogState{}, space, nil, nil)
		if err != nil || secondErr != nil {
			t.Fatalf("batch compilation errors: %v / %v", err, secondErr)
		}
		left, marshalErr := json.Marshal(first)
		right, secondMarshalErr := json.Marshal(second)
		if marshalErr != nil || secondMarshalErr != nil || string(left) != string(right) {
			t.Fatalf("batch compilation is not byte deterministic: %v / %v", marshalErr, secondMarshalErr)
		}
		seen := map[string]string{}
		for _, item := range first.Ops {
			if item.Item == nil {
				continue
			}
			var id, prefix string
			switch item.Item.Kind {
			case domain.ItemObservation:
				id, prefix = item.Item.Observation.ID, "obs-ing-"
			case domain.ItemClaim:
				id, prefix = item.Item.Claim.ID, "clm-ing-"
			case domain.ItemMentionLink:
				id, prefix = item.Item.MentionLink.ID, "mlk-ing-"
			case domain.ItemEntityReg:
				id = item.Item.EntityReg.EntityID
			}
			if id == "" {
				continue
			}
			if !hasASCIIIDChars(id) || (prefix != "" && !strings.HasPrefix(id, prefix)) {
				t.Fatalf("invalid generated %s ID %q", item.Item.Kind, id)
			}
			if previous, ok := seen[id]; ok {
				t.Fatalf("generated ID %q collides across %s and %s", id, previous, item.Item.Kind)
			}
			seen[id] = string(item.Item.Kind)
		}
		if len(opsWithKind(first, domain.ItemObservation)) != 3 || len(opsWithKind(first, domain.ItemClaim)) != 3 {
			t.Fatalf("mixed-kind batch lost records: observations=%d claims=%d", len(opsWithKind(first, domain.ItemObservation)), len(opsWithKind(first, domain.ItemClaim)))
		}
		if len(seen) < 6 {
			t.Fatalf("generated ID oracle saw only %d IDs: %v", len(seen), seen)
		}
	})

	t.Run("compiler_does_not_mutate_input_ir", func(t *testing.T) {
		cat := catalogWith([]string{"/research"}, map[string]domain.EntityMeta{
			"entity:x": {OwnerSpacePath: "/research"},
		})
		space := spaceWithTerms(kindTerm("entity"), predTerm("metric", roleDef("subject", "entity"), roleDef("value", "string")))
		baseWikis := map[string]BaseWikiSnapshot{"entity:x": {EntityID: "entity:x", BaseVersion: 1, ContentMarkdown: "# X\n"}}
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "s", Filename: "s.md"}}
		ir := ExtractionIR{
			Sources: []ExtractedSource{{SourceID: "  s  ", Excerpt: " metric ", Timestamps: []domain.MediaTimestamp{{Label: "t", OffsetSec: 1}}}},
			Entities: []ExtractedEntity{{
				Action: "AMBIGUOUS_MENTION", SurfaceText: " amb ", SourceRef: " s ", PossiblySameTargets: []string{" entity:x "},
			}},
			Claims: []ExtractedClaim{{
				Predicate: " metric ", Args: []ExtractedArg{{EntityID: " entity:x "}, {Scalar: "v"}}, Polarity: "SUPPORT", SourceRef: " s ", Excerpt: " metric ",
			}},
		}
		saved := copyExtractionIR(t, ir)
		if _, err := CompileExtractionIR(spec, ir, cat, space, baseWikis, nil); err != nil {
			t.Fatalf("successful compile: %v", err)
		}
		if !reflect.DeepEqual(ir, saved) {
			t.Fatalf("successful compile mutated caller IR:\n got=%+v\nwant=%+v", ir, saved)
		}

		failing := ir
		failing.Claims = []ExtractedClaim{{
			Predicate: "unknown_pred", Args: []ExtractedArg{{EntityID: " entity:x "}, {Scalar: "v"}}, Polarity: "SUPPORT", SourceRef: " s ", Excerpt: " metric ",
		}}
		failingSaved := copyExtractionIR(t, failing)
		if _, err := CompileExtractionIR(spec, failing, cat, space, baseWikis, nil); err == nil {
			t.Fatal("invalid predicate compile unexpectedly succeeded")
		}
		if !reflect.DeepEqual(failing, failingSaved) {
			t.Fatalf("failing compile mutated caller IR:\n got=%+v\nwant=%+v", failing, failingSaved)
		}

		const workers = 8
		outputs := make([]string, workers)
		errors := make([]error, workers)
		var waitGroup sync.WaitGroup
		for i := 0; i < workers; i++ {
			waitGroup.Add(1)
			go func(index int) {
				defer waitGroup.Done()
				result, err := CompileExtractionIR(spec, saved, cat, space, baseWikis, nil)
				errors[index] = err
				if err == nil {
					raw, _ := json.Marshal(result)
					outputs[index] = string(raw)
				}
			}(i)
		}
		waitGroup.Wait()
		for i := 0; i < workers; i++ {
			if errors[i] != nil {
				t.Fatalf("concurrent compile %d: %v", i, errors[i])
			}
			if outputs[i] != outputs[0] {
				t.Fatalf("concurrent compile %d output diverged", i)
			}
		}
	})

	t.Run("ids_are_stable_under_reordering_and_insertion", func(t *testing.T) {
		cat := catalogWith([]string{"/research", "/suppliers"}, map[string]domain.EntityMeta{
			"entity:a":    {OwnerSpacePath: "/research"},
			"entity:b":    {OwnerSpacePath: "/research"},
			"entity:peer": {OwnerSpacePath: "/suppliers"},
		})
		space := spaceWithTerms(
			kindTerm("entity"),
			predTerm("metric", roleDef("subject", "entity"), roleDef("value", "string")),
			predTerm("supports", roleDef("source", "entity"), roleDef("target", "entity")),
		)
		baseWikis := map[string]BaseWikiSnapshot{
			"entity:a": {EntityID: "entity:a", BaseVersion: 1, ContentMarkdown: "# A\n"},
			"entity:b": {EntityID: "entity:b", BaseVersion: 1, ContentMarkdown: "# B\n"},
		}
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "s1", Filename: "1.md"}, {SourceID: "s2", Filename: "2.md"}, {SourceID: "s3", Filename: "3.md"}}
		sources := []ExtractedSource{
			{SourceID: "s1", Excerpt: "one"},
			{SourceID: "s2", Excerpt: "two"},
			{SourceID: "s3", Excerpt: "three"},
		}
		claims := []ExtractedClaim{
			{Predicate: "metric", Args: []ExtractedArg{{EntityID: "entity:a"}, {Scalar: "one"}}, Polarity: "SUPPORT", SourceRef: "s1", Excerpt: "one"},
			{Predicate: "metric", Args: []ExtractedArg{{EntityID: "entity:b"}, {Scalar: "two"}}, Polarity: "SUPPORT", SourceRef: "s2", Excerpt: "two"},
		}
		relations := []ExtractedRelation{{
			Predicate: "supports", Dir: "->", Polarity: "SUPPORT", SubjectEntityID: "entity:a",
			TargetSpacePath: "/suppliers", TargetEntityID: "entity:peer", SourceRef: "s1", Excerpt: "support",
		}}
		ir := ExtractionIR{Sources: sources, Claims: claims, Relations: relations}
		first, err := CompileExtractionIR(spec, ir, cat, space, baseWikis, nil)
		if err != nil {
			t.Fatalf("baseline compile: %v", err)
		}

		collectIDs := func(result IngestCompileResult) (map[string]string, map[string]string, map[string]string) {
			obs := map[string]string{}
			claimsByScalar := map[string]string{}
			linksByKey := map[string]string{}
			for _, item := range result.Ops {
				if item.Item == nil {
					continue
				}
				switch item.Item.Kind {
				case domain.ItemObservation:
					obs[item.Item.Observation.SourceID] = item.Item.Observation.ID
				case domain.ItemClaim:
					if item.Item.Claim.Predicate == "metric" {
						claimsByScalar[item.Item.Claim.ArgMentionIDs[1]] = item.Item.Claim.ID
					}
					if item.Item.Claim.Predicate == "supports" {
						linksByKey["claim:"+item.Item.Claim.ArgMentionIDs[0]+"->"+item.Item.Claim.ArgMentionIDs[1]] = item.Item.Claim.ID
					}
				case domain.ItemPeerLinkPropose:
					linksByKey["link:"+item.Item.PeerLinkPropose.SourceEntityID+"->"+item.Item.PeerLinkPropose.TargetEntityID] = item.Item.PeerLinkPropose.LinkID
				}
			}
			return obs, claimsByScalar, linksByKey
		}
		firstObs, firstClaims, firstLinks := collectIDs(first)

		permuted := ExtractionIR{
			Sources: []ExtractedSource{{SourceID: "s0", Excerpt: "unrelated"}, sources[2], sources[0], sources[1]},
			Claims: append([]ExtractedClaim{
				{Predicate: "metric", Args: []ExtractedArg{{EntityID: "entity:a"}, {Scalar: "unrelated"}}, Polarity: "SUPPORT", SourceRef: "s0", Excerpt: "unrelated"},
			}, claims[1], claims[0]),
			Relations: append([]ExtractedRelation{{
				Predicate: "supports", Dir: "->", Polarity: "SUPPORT", SubjectEntityID: "entity:b",
				TargetSpacePath: "/suppliers", TargetEntityID: "entity:peer", SourceRef: "s0", Excerpt: "unrelated support",
			}}, relations...),
		}
		permutedSpec := spec
		permutedSpec.Sources = append([]IngestSource{{SourceID: "s0", Filename: "0.md"}}, spec.Sources...)
		second, err := CompileExtractionIR(permutedSpec, permuted, cat, space, baseWikis, nil)
		if err != nil {
			t.Fatalf("permuted compile: %v", err)
		}
		secondObs, secondClaims, secondLinks := collectIDs(second)
		for sourceID, id := range firstObs {
			if secondObs[sourceID] != id {
				t.Fatalf("observation ID for %s changed: %q -> %q", sourceID, id, secondObs[sourceID])
			}
		}
		for scalar, id := range firstClaims {
			if secondClaims[scalar] != id {
				t.Fatalf("claim ID for scalar %s changed: %q -> %q", scalar, id, secondClaims[scalar])
			}
		}
		for key, id := range firstLinks {
			if secondLinks[key] != id {
				t.Fatalf("link ID for %s changed: %q -> %q", key, id, secondLinks[key])
			}
		}
	})

	t.Run("wiki_appends_counts_only_existing_entries", func(t *testing.T) {
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "s", Filename: "s.md"}}
		newOnly := ExtractionIR{
			Sources:  []ExtractedSource{{SourceID: "s", Excerpt: "new"}},
			Entities: []ExtractedEntity{{Action: "NEW_ENTITY", EntityID: "entity:new", SurfaceText: "New", ObjectKind: domain.ObjectKindEntity}},
		}
		newResult, err := CompileExtractionIR(spec, newOnly, domain.CatalogState{}, spaceWithTerms(kindTerm("entity")), nil, nil)
		if err != nil {
			t.Fatalf("new-only compile: %v", err)
		}
		if newResult.Stats.WikiAppends != 0 {
			t.Fatalf("new-only WikiAppends = %d, want 0", newResult.Stats.WikiAppends)
		}

		cat := catalogWith([]string{"/research"}, map[string]domain.EntityMeta{"entity:x": {OwnerSpacePath: "/research"}})
		space := spaceWithTerms(kindTerm("entity"), predTerm("metric", roleDef("subject", "entity"), roleDef("value", "string")))
		existing := ExtractionIR{
			Sources: []ExtractedSource{{SourceID: "s", Excerpt: "metric"}},
			Claims:  []ExtractedClaim{{Predicate: "metric", Args: []ExtractedArg{{EntityID: "entity:x"}, {Scalar: "v"}}, Polarity: "SUPPORT", SourceRef: "s", Excerpt: "metric"}},
		}
		baseWikis := map[string]BaseWikiSnapshot{"entity:x": {EntityID: "entity:x", BaseVersion: 1, ContentMarkdown: "# X\n"}}
		existingResult, err := CompileExtractionIR(spec, existing, cat, space, baseWikis, nil)
		if err != nil {
			t.Fatalf("existing compile: %v", err)
		}
		if existingResult.Stats.WikiAppends != 1 {
			t.Fatalf("existing WikiAppends = %d, want 1", existingResult.Stats.WikiAppends)
		}
	})

	t.Run("duplicate_json_members_are_rejected", func(t *testing.T) {
		duplicatePolarity := []byte(`{"sources":[{"source_id":"s","excerpt":"e"}],"claims":[{"predicate":"p","args":[{"entity_id":"entity:x"}],"polarity":"SUPPORT","polarity":"REFUTE","source_ref":"s","excerpt":"e"}]}`)
		if parsed, err := ParseAndValidateExtractionIR(duplicatePolarity, domain.EffectiveOntology{}); err == nil || len(parsed.Sources)+len(parsed.Claims) != 0 {
			t.Fatalf("duplicate polarity accepted: parsed=%+v err=%v", parsed, err)
		}
		duplicateSources := []byte(`{"sources":[{"source_id":"s","excerpt":"e"}],"sources":[]}`)
		if parsed, err := ParseAndValidateExtractionIR(duplicateSources, domain.EffectiveOntology{}); err == nil || len(parsed.Sources) != 0 {
			t.Fatalf("duplicate sources accepted: parsed=%+v err=%v", parsed, err)
		}

		validIR := ExtractionIR{
			Sources:  []ExtractedSource{{SourceID: "s", Excerpt: "e"}},
			Entities: []ExtractedEntity{{Action: "NEW_ENTITY", EntityID: "entity:x", SurfaceText: "X", ObjectKind: domain.ObjectKindEntity}},
		}
		validRaw, marshalErr := json.Marshal(validIR)
		if marshalErr != nil {
			t.Fatalf("marshal valid IR: %v", marshalErr)
		}
		if _, err := ParseAndValidateExtractionIR(validRaw, domain.EffectiveOntology{}); err != nil {
			t.Fatalf("single-occurrence valid payload rejected: %v", err)
		}
	})

	t.Run("proposed_term_signatures_are_validated", func(t *testing.T) {
		suppliesWithoutVendor := ExtractionIR{ProposedTerms: []domain.TermDef{predTerm("supplies", roleDef("vendor", "vendor"))}}
		raw, err := json.Marshal(suppliesWithoutVendor)
		if err != nil {
			t.Fatalf("marshal supplies IR: %v", err)
		}
		if parsed, err := ParseAndValidateExtractionIR(raw, domain.EffectiveOntology{}); err == nil || len(parsed.ProposedTerms) != 0 {
			t.Fatalf("supplies without vendor accepted: parsed=%+v err=%v", parsed, err)
		}

		zeroRoles := ExtractionIR{ProposedTerms: []domain.TermDef{{Name: "supplies", Kind: domain.TermPredicate, Lifecycle: domain.LifecycleActive, Version: 1}}}
		raw, _ = json.Marshal(zeroRoles)
		if _, err := ParseAndValidateExtractionIR(raw, domain.EffectiveOntology{}); err == nil {
			t.Fatal("predicate with zero roles accepted")
		}

		entityWithRoles := ExtractionIR{ProposedTerms: []domain.TermDef{{
			Name: "vendor", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, Version: 1,
			Roles: []domain.RoleDef{roleDef("name", "string")},
		}}}
		raw, _ = json.Marshal(entityWithRoles)
		if _, err := ParseAndValidateExtractionIR(raw, domain.EffectiveOntology{}); err == nil {
			t.Fatal("entity kind with roles accepted")
		}

		for _, scalarKind := range []string{"", "string"} {
			scalarRole := ExtractionIR{ProposedTerms: []domain.TermDef{predTerm("label", roleDef("value", scalarKind))}}
			raw, _ = json.Marshal(scalarRole)
			parsed, err := ParseAndValidateExtractionIR(raw, domain.EffectiveOntology{})
			if err != nil || len(parsed.ProposedTerms) != 1 || len(parsed.ProposedTerms[0].Roles) != 1 || parsed.ProposedTerms[0].Roles[0].EntityKind != scalarKind {
				t.Fatalf("scalar role %q rejected: parsed=%+v err=%v", scalarKind, parsed, err)
			}
		}

		both := ExtractionIR{ProposedTerms: []domain.TermDef{
			predTerm("supplies", roleDef("vendor", "vendor")),
			{Name: "vendor", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, Version: 1},
		}}
		raw, _ = json.Marshal(both)
		if _, err := ParseAndValidateExtractionIR(raw, domain.EffectiveOntology{}); err != nil {
			t.Fatalf("vendor proposed later in same input rejected: %v", err)
		}
	})

	t.Run("proposed_empty_scalar_role_compiles_and_binds_wiki_claim", func(t *testing.T) {
		cat := catalogWith([]string{"/research"}, map[string]domain.EntityMeta{
			"entity:acme": {OwnerSpacePath: "/research"},
		})
		space := spaceWithTerms(kindTerm("entity"))
		baseWikis := map[string]BaseWikiSnapshot{"entity:acme": {EntityID: "entity:acme", BaseVersion: 1, ContentMarkdown: "# Acme\n"}}
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "s", Filename: "s.md"}}

		raw := []byte(`{
			"sources":[{"source_id":"s","excerpt":"metric 10"}],
			"proposed_terms":[{"name":"metric","kind":"PREDICATE","roles":[{"name":"subject","entity_kind":"entity"},{"name":"value","entity_kind":""}]}],
			"claims":[{"predicate":"metric","args":[{"entity_id":"entity:acme"},{"scalar":"10"}],"polarity":"SUPPORT","source_ref":"s","excerpt":"metric 10"}]
		}`)
		ir, err := ParseAndValidateExtractionIR(raw, domain.EffectiveOntology{Terms: space.Ontology.Terms})
		if err != nil {
			t.Fatalf("parse proposed empty scalar role: %v", err)
		}
		if len(ir.ProposedTerms) != 1 || len(ir.ProposedTerms[0].Roles) != 2 || ir.ProposedTerms[0].Roles[1].EntityKind != "" {
			t.Fatalf("parsed proposed metric = %+v", ir.ProposedTerms)
		}

		result, err := CompileExtractionIR(spec, ir, cat, space, baseWikis, nil)
		if err != nil {
			t.Fatalf("compile proposed empty scalar role: %v", err)
		}
		terms := opsWithKind(result, domain.ItemTermDef)
		if len(terms) != 1 || terms[0].TermDef == nil || terms[0].TermDef.Name != "metric" ||
			len(terms[0].TermDef.Roles) != 2 || terms[0].TermDef.Roles[1].EntityKind != "" {
			t.Fatalf("emitted metric term = %+v", terms)
		}
		foundComment := false
		for _, comment := range result.ReviewComments {
			if !comment.Resolved && comment.AnchorRef == "item:TERM_DEF:metric" {
				foundComment = true
			}
		}
		if !foundComment {
			t.Fatalf("missing unresolved TERM_DEF review comment: %+v", result.ReviewComments)
		}
		claims := opsWithKind(result, domain.ItemClaim)
		if len(claims) != 1 || claims[0].Claim == nil || len(claims[0].Claim.ArgMentionIDs) != 2 ||
			claims[0].Claim.ArgMentionIDs[0] != "entity:acme" || claims[0].Claim.ArgMentionIDs[1] != "10" ||
			len(claims[0].Claim.ScalarArgIndexes) != 1 || claims[0].Claim.ScalarArgIndexes[0] != 1 {
			t.Fatalf("compiled metric claim = %+v", claims)
		}
		claimID := claims[0].Claim.ID
		parsed := parseCompiledWiki(t, wikiDocFor(t, result, "entity:acme").ContentMarkdown, map[string]int{"metric": 2})
		foundCapsule := false
		for _, primitive := range parsed {
			if primitive.Kind != collab.PrimitiveClaim || primitive.Predicate != "metric" || primitive.ClaimID != claimID || len(primitive.Args) != 2 {
				continue
			}
			if primitive.Args[0].Kind != collab.PrimitiveArgSelf ||
				primitive.Args[1].Kind != collab.PrimitiveArgScalar || primitive.Args[1].Value != "10" {
				t.Fatalf("wiki metric capsule args = %+v", primitive.Args)
			}
			foundCapsule = true
		}
		if !foundCapsule {
			t.Fatalf("wiki missing metric capsule bound to claim %q", claimID)
		}
	})

	t.Run("strict_json_unknown_field_is_rejected", func(t *testing.T) {
		parsed, err := ParseAndValidateExtractionIR([]byte(`{"sources":[],"unexpected":true}`), domain.EffectiveOntology{})
		if err == nil || len(parsed.Sources) != 0 {
			t.Fatalf("unknown JSON field was accepted: parsed=%+v err=%v", parsed, err)
		}
	})
}
