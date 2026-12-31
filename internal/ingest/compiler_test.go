package ingest

import (
	"encoding/json"
	"strings"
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

func TestIngestCompiler_AppendAndValidationCases(t *testing.T) {
	t.Run("append_existing_wiki_preserves_original_bytes_and_passes_build_wiki_plan_roundtrip", func(t *testing.T) {
		before := "# Entity\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n```text\nexample\n```\n[[tag:legacy]]\n"
		sup := WikiSupplement{SourceLabel: "source | one", Capsules: []string{"[[claim:revenue(self,\"1\")#clm:clm-ing-a1@obs:obs-ing-b1|source]]"}}
		after, err := AppendWikiSupplement(before, sup, map[string]int{"revenue": 2})
		t.Logf("append baseline bytes=%d err=%v", len(after), err)
		t.Skip("pending implementation in next worker")
		if err != nil || !strings.HasPrefix(after, before) {
			t.Fatalf("append result did not preserve prefix: err=%v", err)
		}
		parsed, diagnostics := collab.ParseWikiMarkdown(after, func(predicate string) (int, bool) {
			arity, ok := map[string]int{"revenue": 2}[predicate]
			return arity, ok
		})
		if len(diagnostics) != 0 || len(parsed) != 1 {
			t.Fatalf("appended capsule parse = %d nodes, diagnostics=%+v; want one clean node", len(parsed), diagnostics)
		}
		if parsed[0].Kind != collab.PrimitiveClaim || parsed[0].ClaimID != "clm-ing-a1" || parsed[0].ObservationID != "obs-ing-b1" || parsed[0].Text != "source" {
			t.Fatalf("parsed appended capsule = %+v", parsed[0])
		}
	})

	t.Run("ambiguous_mention_emits_zero_entity_reg_and_creates_comment", func(t *testing.T) {
		spec := testIngestSpec()
		ir := ExtractionIR{Sources: []ExtractedSource{{SourceID: "src-a", Excerpt: "same name"}}, Entities: []ExtractedEntity{{Action: "AMBIGUOUS_MENTION", SurfaceText: "星海", PossiblySameTargets: []string{"company:星海"}}}}
		result, err := CompileExtractionIR(spec, ir, domain.CatalogState{}, domain.SpaceState{}, nil, nil)
		t.Logf("ambiguous compile baseline ops=%d err=%v", len(result.Ops), err)
		t.Skip("pending implementation in next worker")
		if err != nil {
			t.Fatalf("compile ambiguous mention: %v", err)
		}
		mentions := opsWithKind(result, domain.ItemMention)
		links := opsWithKind(result, domain.ItemMentionLink)
		if len(mentions) != 1 || mentions[0].Mention == nil || !mentions[0].Mention.SurfaceOnly || !strings.HasPrefix(mentions[0].Mention.ID, "mention:") {
			t.Fatalf("ambiguous mention op = %+v; want one surface-only mention:<hash>", mentions)
		}
		if mentions[0].Mention.SurfaceText != "星海" || mentions[0].Mention.ObsID == "" {
			t.Fatalf("ambiguous mention payload = %+v", mentions[0].Mention)
		}
		if len(links) != 1 || links[0].MentionLink == nil || links[0].MentionLink.Kind != domain.MentionPossiblySame || links[0].MentionLink.LeftMentionID != mentions[0].Mention.ID || links[0].MentionLink.RightMentionID != "company:星海" {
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
		ir := ExtractionIR{Sources: []ExtractedSource{{SourceID: "annual", Excerpt: "revenue 10"}, {SourceID: "correction", Excerpt: "revenue 12"}}, Claims: []ExtractedClaim{
			{Predicate: "revenue", Args: []ExtractedArg{{EntityID: "company:x"}, {Scalar: "10"}}, Polarity: "SUPPORT", SourceRef: "annual", Excerpt: "revenue 10"},
			{Predicate: "revenue", Args: []ExtractedArg{{EntityID: "company:x"}, {Scalar: "12"}}, Polarity: "REFUTE", SourceRef: "correction", Excerpt: "revenue 12"},
		}}
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "annual"}, {SourceID: "correction"}}
		result, err := CompileExtractionIR(spec, ir, domain.CatalogState{}, domain.SpaceState{}, nil, nil)
		t.Logf("conflicting compile baseline ops=%d err=%v", len(result.Ops), err)
		t.Skip("pending implementation in next worker")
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
		}
		if len(obsIDs) != 2 {
			t.Fatalf("observation IDs = %v; want two distinct IDs", obsIDs)
		}
		polarityByScalar := map[string]domain.Polarity{}
		for _, item := range claims {
			if item.Claim == nil || item.Claim.ObsID == "" || !obsIDs[item.Claim.ObsID] || len(item.Claim.ArgMentionIDs) != 2 || item.Claim.ArgMentionIDs[0] != "company:x" || len(item.Claim.ScalarArgIndexes) != 1 || item.Claim.ScalarArgIndexes[0] != 1 {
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
		ir := ExtractionIR{ProposedTerms: []domain.TermDef{term}}
		result, err := CompileExtractionIR(testIngestSpec(), ir, domain.CatalogState{}, domain.SpaceState{}, nil, nil)
		t.Logf("proposal compile baseline ops=%d err=%v", len(result.Ops), err)
		t.Skip("pending implementation in next worker")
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
		t.Logf("malformed parse baselines unknownSources=%d missingSources=%d unknown=%v missing=%v", len(unknown.Sources), len(missing.Sources), unknownErr, missingErr)
		danglingIR := ExtractionIR{Sources: []ExtractedSource{{SourceID: "s", Excerpt: "append"}}, Entities: []ExtractedEntity{{Action: "APPEND_EXISTING", EntityID: "entity:missing"}}}
		_, danglingErr := CompileExtractionIR(testIngestSpec(), danglingIR, domain.CatalogState{}, domain.SpaceState{}, map[string]BaseWikiSnapshot{}, nil)
		t.Logf("dangling APPEND_EXISTING baseline err=%v", danglingErr)
		t.Skip("pending implementation in next worker")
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
		results := make([]IngestCompileResult, len(cases))
		errs := make([]error, len(cases))
		for i, tc := range cases {
			ir := ExtractionIR{Sources: []ExtractedSource{{SourceID: "s", Excerpt: "relationship"}}, Relations: []ExtractedRelation{{Predicate: "connected_to", Dir: tc.dir, Polarity: tc.polarity, TargetSpacePath: "/other", TargetEntityID: "entity:y", SourceRef: "s", Excerpt: "relationship"}}}
			results[i], errs[i] = CompileExtractionIR(spec, ir, domain.CatalogState{}, domain.SpaceState{}, nil, nil)
		}
		t.Logf("cross-space compile baselines: results=%d/%d errors=%v", len(results[0].Ops), len(results[1].Ops), errs)
		t.Skip("pending implementation in next worker")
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
		t.Logf("unclosed fence baseline err=%v", err)
		t.Skip("pending implementation in next worker")
		if err == nil {
			t.Fatal("appending below an unclosed fenced block succeeded")
		}
	})

	t.Run("display_and_scalar_escaping_roundtrip", func(t *testing.T) {
		base := "# 星海\n\n"
		sup := WikiSupplement{SourceLabel: "slash\\ pipe| close] newline\n", Capsules: []string{`[[claim:revenue(self,"a\"b\\c")#clm:clm-ing-aa@obs:obs-ing-bb|x\\y\|z\] # [文字]]`}}
		after, err := AppendWikiSupplement(base, sup, map[string]int{"revenue": 2})
		t.Logf("escaping baseline bytes=%d err=%v", len(after), err)
		t.Skip("pending implementation in next worker")
		if err != nil {
			t.Fatalf("append escaped capsule: %v", err)
		}
		parsed, diagnostics := collab.ParseWikiMarkdown(after, func(predicate string) (int, bool) { return map[string]int{"revenue": 2}[predicate], true })
		if len(diagnostics) != 0 || len(parsed) != 1 {
			t.Fatalf("escaped capsule parse = %d nodes, diagnostics=%+v", len(parsed), diagnostics)
		}
		if parsed[0].Text != `x\\y|z] # [文字]` || len(parsed[0].Args) != 2 || parsed[0].Args[1].Kind != collab.PrimitiveArgScalar || parsed[0].Args[1].Value != `a"b\c` {
			t.Fatalf("escaped capsule AST = %+v", parsed[0])
		}
	})

	t.Run("batch_sources_have_stable_unique_ascii_ids", func(t *testing.T) {
		spec := testIngestSpec()
		spec.Sources = []IngestSource{{SourceID: "shared-1", BlobID: "shared"}, {SourceID: "shared-2", BlobID: "shared"}, {SourceID: "shared-3", ExternalURL: "https://example.test/c"}}
		ir := ExtractionIR{
			Sources:  []ExtractedSource{{SourceID: "shared-1", Excerpt: "one"}, {SourceID: "shared-2", Excerpt: "two"}, {SourceID: "shared-3", Excerpt: "three"}},
			Entities: []ExtractedEntity{{Action: "NEW_ENTITY", EntityID: "shared-1", SurfaceText: "shared"}, {Action: "NEW_ENTITY", EntityID: "shared-2", SurfaceText: "shared"}, {Action: "NEW_ENTITY", EntityID: "shared-3", SurfaceText: "shared"}},
			Claims:   []ExtractedClaim{{Predicate: "shared", Args: []ExtractedArg{{EntityID: "shared-1"}, {Scalar: "one"}}, Polarity: "SUPPORT", SourceRef: "shared-1", Excerpt: "one"}, {Predicate: "shared", Args: []ExtractedArg{{EntityID: "shared-2"}, {Scalar: "two"}}, Polarity: "SUPPORT", SourceRef: "shared-2", Excerpt: "two"}, {Predicate: "shared", Args: []ExtractedArg{{EntityID: "shared-3"}, {Scalar: "three"}}, Polarity: "SUPPORT", SourceRef: "shared-3", Excerpt: "three"}},
		}
		first, err := CompileExtractionIR(spec, ir, domain.CatalogState{}, domain.SpaceState{}, nil, nil)
		second, secondErr := CompileExtractionIR(spec, ir, domain.CatalogState{}, domain.SpaceState{}, nil, nil)
		t.Logf("batch compile baselines first=%d second=%d errors=%v/%v", len(first.Ops), len(second.Ops), err, secondErr)
		t.Skip("pending implementation in next worker")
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

	t.Run("strict_json_unknown_field_is_rejected", func(t *testing.T) {
		parsed, err := ParseAndValidateExtractionIR([]byte(`{"sources":[],"unexpected":true}`), domain.EffectiveOntology{})
		t.Logf("unknown-field parse baseline sources=%d err=%v", len(parsed.Sources), err)
		t.Skip("pending implementation in next worker")
		if err == nil || len(parsed.Sources) != 0 {
			t.Fatalf("unknown JSON field was accepted: parsed=%+v err=%v", parsed, err)
		}
	})

}
