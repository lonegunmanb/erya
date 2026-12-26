package collab_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
)

const (
	testLocalWS   = domain.WorkspaceID("ws_01")
	testForeignWS = domain.WorkspaceID("ws_ext")
	testObj128ID  = "obj:01j9x7k2m9a1b2c3d4e5f6g7h8"
)

type spyRedactionPolicy struct {
	mu               sync.Mutex
	allowedEntities  map[string]bool
	allowedObs       map[string]bool
	visibleLinks     map[string]bool
	entityCheckCalls map[string]int
}

func (p *spyRedactionPolicy) CanReadEntity(entityID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.entityCheckCalls == nil {
		p.entityCheckCalls = make(map[string]int)
	}
	p.entityCheckCalls[entityID]++
	return p.allowedEntities[entityID]
}

func (p *spyRedactionPolicy) CanReadObservation(obsID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.allowedObs[obsID]
}

func (p *spyRedactionPolicy) CanSeeActiveLink(linkID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.visibleLinks[linkID]
}

func (p *spyRedactionPolicy) entityChecks(entityID string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.entityCheckCalls[entityID]
}

func TestCollabURIRoundtrip_HappyPath(t *testing.T) {
	t.Parallel()

	t.Run("roundtrips_obj128_legacy_colon_and_slash_ids_in_markdown_and_uri", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name            string
			entityID        string
			label           string
			slug            string
			wantCanonical   string
			wantDisplayPart string
		}{
			{
				name:            "obj128",
				entityID:        testObj128ID,
				label:           "301 商铺",
				slug:            "unit-301",
				wantCanonical:   "erya://ws_01/objects/obj:01j9x7k2m9a1b2c3d4e5f6g7h8",
				wantDisplayPart: "unit-301~obj:01j9x7k2m9a1b2c3d4e5f6g7h8",
			},
			{
				name:            "legacy_colon_person",
				entityID:        "person:wang",
				label:           "王先生",
				slug:            "wang",
				wantCanonical:   "erya://ws_01/objects/person:wang",
				wantDisplayPart: "wang~person:wang",
			},
			{
				name:            "legacy_colon_unit",
				entityID:        "unit:301",
				label:           "301 单元",
				slug:            "unit-301",
				wantCanonical:   "erya://ws_01/objects/unit:301",
				wantDisplayPart: "unit-301~unit:301",
			},
			{
				name:            "legacy_slash_single_segment_encoded",
				entityID:        "org:mall/lease",
				label:           "商场租赁部",
				slug:            "leasing-dept",
				wantCanonical:   "erya://ws_01/objects/org:mall%2Flease",
				wantDisplayPart: "leasing-dept~org:mall%2Flease",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				srcMarkdown := "引用 [[entity:" + tc.entityID + "|" + tc.label + "]] 与 [[rel:partners->" + tc.entityID + "|合作]]"
				parsed, diags := collab.ParseWikiMarkdown(srcMarkdown, nil)
				if len(diags) != 0 {
					t.Fatalf("unexpected diagnostics: %+v", diags)
				}
				if len(parsed) != 2 {
					t.Fatalf("parsed %d primitives, want 2", len(parsed))
				}
				for idx, prim := range parsed {
					if prim.EntityID != tc.entityID {
						t.Fatalf("primitive %d EntityID = %q, want %q", idx, prim.EntityID, tc.entityID)
					}
					if wsID, ok := prim.WorkspaceID(); ok {
						t.Fatalf("primitive %d unexpected WorkspaceID = %q", idx, wsID)
					}
					canonURI, err := collab.PrimitiveToCanonicalURI(prim, testLocalWS)
					if err != nil {
						t.Fatalf("PrimitiveToCanonicalURI(%d): %v", idx, err)
					}
					if canonURI != tc.wantCanonical {
						t.Fatalf("canonical URI = %q, want %q", canonURI, tc.wantCanonical)
					}
					directCanon, err := collab.EntityIDToCanonicalURI(testLocalWS, tc.entityID)
					if err != nil || directCanon != tc.wantCanonical {
						t.Fatalf("EntityIDToCanonicalURI = %q, %v, want %q", directCanon, err, tc.wantCanonical)
					}
					displayURI, err := collab.PrimitiveToDisplayURI(prim, testLocalWS, tc.slug, false)
					if err != nil {
						t.Fatalf("PrimitiveToDisplayURI(%d): %v", idx, err)
					}
					if !strings.HasSuffix(displayURI, "/objects/"+tc.wantDisplayPart) {
						t.Fatalf("display URI = %q, want suffix %q", displayURI, "/objects/"+tc.wantDisplayPart)
					}
					directDisplay, err := collab.EntityIDToDisplayURI(testLocalWS, tc.entityID, tc.slug)
					if err != nil || directDisplay != displayURI {
						t.Fatalf("EntityIDToDisplayURI = %q, %v, want %q", directDisplay, err, displayURI)
					}
					ref, err := collab.URIToEntityRef(displayURI, testLocalWS)
					if err != nil {
						t.Fatalf("URIToEntityRef(%q): %v", displayURI, err)
					}
					if ref.EntityID != tc.entityID || ref.WorkspaceID != testLocalWS || ref.IsExternal {
						t.Fatalf("URIToEntityRef = %+v, want local %q", ref, tc.entityID)
					}
					rebuilt, err := collab.FormatEntityPrimitiveFromURI(displayURI, testLocalWS, tc.label, false)
					if err != nil {
						t.Fatalf("FormatEntityPrimitiveFromURI: %v", err)
					}
					wantPrim := "[[entity:" + tc.entityID + "|" + tc.label + "]]"
					if rebuilt != wantPrim {
						t.Fatalf("rebuilt primitive = %q, want %q", rebuilt, wantPrim)
					}
				}

				parsed[1].ClaimID = "c-100"
				parsed[1].LinkID = "l-100"
				backfilled, err := collab.BackfillWikiMarkdown(srcMarkdown, parsed)
				if err != nil {
					t.Fatalf("BackfillWikiMarkdown: %v", err)
				}
				wantBackfill := "引用 [[entity:" + tc.entityID + "|" + tc.label + "]] 与 [[rel:partners->" + tc.entityID + "#clm:c-100#lnk:l-100|合作]]"
				if backfilled != wantBackfill {
					t.Fatalf("backfilled = %q, want %q", backfilled, wantBackfill)
				}
				reparsed, diags := collab.ParseWikiMarkdown(backfilled, nil)
				if len(diags) != 0 || len(reparsed) != 2 || reparsed[1].EntityID != tc.entityID || reparsed[1].ClaimID != "c-100" {
					t.Fatalf("reparse after backfill = %+v, diags=%+v", reparsed, diags)
				}
			})
		}
	})

	t.Run("preserves_cross_workspace_erya_uri_in_entity_and_relation_primitives", func(t *testing.T) {
		t.Parallel()
		md := "外部对象 [[entity:erya://ws_ext/objects/unit-301~" + testObj128ID + "|301 商铺]] 与外部关系 [[rel:partners->erya://ws_ext/objects/leasing~org:mall%2Flease|跨区租赁]]"
		parsed, diags := collab.ParseWikiMarkdown(md, nil)
		if len(diags) != 0 {
			t.Fatalf("unexpected diagnostics: %+v", diags)
		}
		if len(parsed) != 2 {
			t.Fatalf("parsed %d primitives, want 2", len(parsed))
		}
		wantEntity0 := "erya://ws_ext/objects/" + testObj128ID
		if parsed[0].EntityID != wantEntity0 || parsed[0].Text != "301 商铺" {
			t.Fatalf("entity primitive = %+v, want qualified EntityID %q", parsed[0], wantEntity0)
		}
		if wsID, ok := parsed[0].WorkspaceID(); !ok || wsID != testForeignWS {
			t.Fatalf("entity WorkspaceID = (%q, %v), want (%q, true)", wsID, ok, testForeignWS)
		}
		if ref, ok := parsed[0].CanonicalRef(); !ok || ref.EntityID != testObj128ID || ref.WorkspaceID != testForeignWS {
			t.Fatalf("entity CanonicalRef = (%+v, %v)", ref, ok)
		}
		wantEntity1 := "erya://ws_ext/objects/org:mall%2Flease"
		if parsed[1].EntityID != wantEntity1 || parsed[1].Text != "跨区租赁" {
			t.Fatalf("relation primitive = %+v, want qualified EntityID %q", parsed[1], wantEntity1)
		}
		if wsID, ok := parsed[1].WorkspaceID(); !ok || wsID != testForeignWS {
			t.Fatalf("relation WorkspaceID = (%q, %v), want (%q, true)", wsID, ok, testForeignWS)
		}

		ref0, err := collab.PrimitiveToCanonicalRef(parsed[0], testLocalWS)
		if err != nil {
			t.Fatalf("PrimitiveToCanonicalRef(0): %v", err)
		}
		if ref0.WorkspaceID != testForeignWS || !ref0.IsExternal || ref0.EntityID != testObj128ID {
			t.Fatalf("ref0 = %+v, want external ws_ext", ref0)
		}

		parsed[1].ClaimID = "c-ext"
		parsed[1].LinkID = "l-ext"
		parsed[1].ObservationID = "o-ext"
		backfilled, err := collab.BackfillWikiMarkdown(md, parsed)
		if err != nil {
			t.Fatalf("BackfillWikiMarkdown: %v", err)
		}
		// Ordinary backfill preserves the author's untouched target spelling while inserting bindings.
		wantRel := "[[rel:partners->erya://ws_ext/objects/leasing~org:mall%2Flease#clm:c-ext#lnk:l-ext@obs:o-ext|跨区租赁]]"
		if !strings.Contains(backfilled, wantRel) {
			t.Fatalf("backfilled = %q, want substring %q", backfilled, wantRel)
		}
		reparsed, diags := collab.ParseWikiMarkdown(backfilled, nil)
		if len(diags) != 0 || len(reparsed) != 2 {
			t.Fatalf("reparse failed: %+v, %+v", reparsed, diags)
		}
		if ref1, ok := reparsed[1].CanonicalRef(); !ok || ref1.WorkspaceID != testForeignWS || ref1.EntityID != "org:mall/lease" {
			t.Fatalf("reparsed relation lost workspace/entity: %+v, ref=(%+v,%v)", reparsed[1], ref1, ok)
		}
		replay, err := collab.BackfillWikiMarkdown(backfilled, reparsed)
		if err != nil || replay != backfilled {
			t.Fatalf("idempotent replay mismatch: %q vs %q, err=%v", replay, backfilled, err)
		}
	})

	t.Run("stage7_primitives_and_claims_accept_obj128_and_legacy_slash_ids", func(t *testing.T) {
		t.Parallel()
		md := strings.Join([]string{
			"[[type_meta:" + testObj128ID + "|商铺类型]]",
			"[[process_meta:org:mall/lease|租赁流程]]",
			"[[role:owner->" + testObj128ID + "|业主]]",
			"[[claim:leases(self, org:mall/lease)|租约]]",
		}, "\n")
		parsed, diags := collab.ParseWikiMarkdown(md, func(pred string) (int, bool) {
			if pred == "leases" {
				return 2, true
			}
			return 0, false
		})
		if len(diags) != 0 {
			t.Fatalf("unexpected diagnostics: %+v", diags)
		}
		if len(parsed) != 4 {
			t.Fatalf("parsed %d primitives, want 4", len(parsed))
		}
		if parsed[0].EntityID != testObj128ID || parsed[1].EntityID != "org:mall/lease" || parsed[2].EntityID != testObj128ID {
			t.Fatalf("unexpected stage7 entity IDs: %+v", parsed)
		}
		if len(parsed[3].Args) != 2 || parsed[3].Args[1].Value != "org:mall/lease" {
			t.Fatalf("unexpected claim args: %+v", parsed[3].Args)
		}
	})

	t.Run("redaction_safe_uri_and_backfill_strip_slugs_and_labels", func(t *testing.T) {
		t.Parallel()
		displayURI := "erya://ws_01/objects/%E7%A7%98%E5%AF%86%E5%95%86%E9%93%BA~" + testObj128ID + "?version=4#sec-1"
		stripped, err := collab.StripURIDisplaySlug(displayURI)
		if err != nil {
			t.Fatalf("StripURIDisplaySlug: %v", err)
		}
		wantStripped := "erya://ws_01/objects/" + testObj128ID + "?version=4#sec-1"
		if stripped != wantStripped {
			t.Fatalf("StripURIDisplaySlug = %q, want %q", stripped, wantStripped)
		}

		// Local URI with version/fragment stays as slug-free canonical URI in primitive target.
		primRedacted, err := collab.FormatEntityPrimitiveFromURI(displayURI, testLocalWS, "机密商铺标题", true)
		if err != nil {
			t.Fatalf("FormatEntityPrimitiveFromURI(redacted): %v", err)
		}
		if primRedacted != "[[entity:"+wantStripped+"]]" {
			t.Fatalf("redacted primitive = %q, want %q", primRedacted, "[[entity:"+wantStripped+"]]")
		}
		if strings.Contains(primRedacted, "机密商铺标题") || strings.Contains(primRedacted, "%E7%A7%98%E5%AF%86") {
			t.Fatalf("redacted primitive leaked label or slug: %q", primRedacted)
		}

		// Local slash ID without version/fragment strips slug and label in redacted mode.
		slashDisplayURI := "erya://ws_01/objects/%E7%A7%98%E5%AF%86%E9%83%A8%E9%97%A8~org:mall%2Flease"
		primLocalRedacted, err := collab.FormatEntityPrimitiveFromURI(slashDisplayURI, testLocalWS, "秘密租赁部", true)
		if err != nil {
			t.Fatalf("FormatEntityPrimitiveFromURI(local redacted): %v", err)
		}
		if primLocalRedacted != "[[entity:org:mall/lease]]" {
			t.Fatalf("local redacted primitive = %q, want [[entity:org:mall/lease]]", primLocalRedacted)
		}

		// PrimitiveToDisplayURI in redacted mode ignores both slug argument and p.Text.
		parsed, diags := collab.ParseWikiMarkdown("[[entity:org:mall/lease|秘密标题]]", nil)
		if len(diags) != 0 || len(parsed) != 1 {
			t.Fatalf("parse failed: %+v, %+v", parsed, diags)
		}
		redactedURI, err := collab.PrimitiveToDisplayURI(parsed[0], testLocalWS, "秘密slug", true)
		if err != nil {
			t.Fatalf("PrimitiveToDisplayURI(redacted): %v", err)
		}
		if redactedURI != "erya://ws_01/objects/org:mall%2Flease" {
			t.Fatalf("redacted display URI = %q", redactedURI)
		}

		// BackfillWikiMarkdownRedacted with nil ctx performs normal backfill, with policy redacts secret entity.
		md := "公开 [[entity:person:wang|王先生]] 与秘密 [[entity:erya://ws_ext/objects/secret-shop~" + testObj128ID + "|秘密商铺]]"
		prims, diags := collab.ParseWikiMarkdown(md, nil)
		if len(diags) != 0 || len(prims) != 2 {
			t.Fatalf("parse failed: %+v, %+v", prims, diags)
		}
		unredacted, err := collab.BackfillWikiMarkdownRedacted(md, prims, nil)
		if err != nil || unredacted != md {
			t.Fatalf("BackfillWikiMarkdownRedacted(nil) = %q, %v", unredacted, err)
		}
		policy := &spyRedactionPolicy{allowedEntities: map[string]bool{"person:wang": true}}
		redactedMD, err := collab.BackfillWikiMarkdownRedacted(md, prims, &collab.RedactionContext{
			EntityID: "person:wang",
			Policy:   policy,
		})
		if err != nil {
			t.Fatalf("BackfillWikiMarkdownRedacted(ctx): %v", err)
		}
		for _, forbidden := range []string{"secret-shop", testObj128ID, "秘密商铺", "ws_ext"} {
			if strings.Contains(redactedMD, forbidden) {
				t.Fatalf("redacted backfill leaked %q in %q", forbidden, redactedMD)
			}
		}
		if !strings.Contains(redactedMD, "[[entity:person:wang|王先生]]") {
			t.Fatalf("redacted backfill damaged readable entity: %q", redactedMD)
		}
	})
}

func TestCollabURIRoundtrip_ErrorPaths(t *testing.T) {
	t.Parallel()

	t.Run("rejects_tilde_inside_entity_id_and_malformed_cross_workspace_ref", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name     string
			markdown string
			wantLine int
			wantCol  int
		}{
			{
				name:     "tilde_in_entity_id",
				markdown: "prefix [[entity:person:wang~bad|bad]]",
				wantLine: 1,
				wantCol:  8,
			},
			{
				name:     "display_slug_in_bare_entity_slot",
				markdown: "line1\n  [[entity:unit-301~" + testObj128ID + "|301]]",
				wantLine: 2,
				wantCol:  3,
			},
			{
				name:     "tilde_in_relation_target",
				markdown: "[[rel:partners->person:wang~bad|works]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "tilde_in_claim_arg",
				markdown: "[[claim:leases(self, person:wang~bad)|bad]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "tilde_in_stage7_type_meta",
				markdown: "[[type_meta:type:bad~id|bad]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "nul_control_char_in_entity_id",
				markdown: "[[entity:person:wang\x00|nul]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "del_control_char_in_entity_id",
				markdown: "[[entity:person:wang\x7f|del]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "invalid_short_obj128",
				markdown: "[[entity:obj:short|bad]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "invalid_obj128_overflow_first_char",
				markdown: "[[entity:obj:81j9x7k2m9a1b2c3d4e5f6g7h8|overflow]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "invalid_obj128_forbidden_crockford_char",
				markdown: "[[entity:obj:01j9x7k2m9a1b2c3d4e5f6g7i8|badchar]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "dot_dot_segment_in_legacy_slash_id",
				markdown: "[[entity:org:mall/../secret|traversal]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "double_slash_in_legacy_id",
				markdown: "[[entity:org:mall//lease|emptyseg]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "leading_colon_entity_id",
				markdown: "[[entity::wang|bad]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "trailing_colon_entity_id",
				markdown: "[[entity:person:|bad]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "malformed_cross_workspace_uppercase_authority",
				markdown: "ref\n[[entity:erya://WS_UPPER/objects/person:wang|bad]]",
				wantLine: 2,
				wantCol:  1,
			},
			{
				name:     "malformed_cross_workspace_userinfo_at",
				markdown: "[[entity:erya://admin@ws_ext/objects/person:wang|bad]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "malformed_cross_workspace_userinfo_in_relation",
				markdown: "[[rel:partners->erya://admin@ws_ext/objects/person:wang|bad]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "cross_workspace_non_object_collection",
				markdown: "[[entity:erya://ws_ext/spaces/%2Fops|space]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "cross_workspace_double_encoded_slash",
				markdown: "[[entity:erya://ws_ext/objects/org:mall%252flease|double]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "cross_workspace_percent_encoded_tilde_in_entity_id",
				markdown: "[[entity:erya://ws_ext/objects/person:wang%7Ebad|tilde]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "cross_workspace_http_scheme_rejected",
				markdown: "[[entity:https://ws_ext/objects/person:wang|http]]",
				wantLine: 1,
				wantCol:  1,
			},
			{
				name:     "cross_workspace_uppercase_scheme_rejected",
				markdown: "[[entity:ERYA://ws_ext/objects/person:wang|upper]]",
				wantLine: 1,
				wantCol:  1,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, diags := collab.ParseWikiMarkdown(tc.markdown, nil)
				if len(diags) != 1 {
					t.Fatalf("got %d diagnostics for %q, want 1: %+v", len(diags), tc.markdown, diags)
				}
				if diags[0].Line != tc.wantLine || diags[0].Col != tc.wantCol {
					t.Fatalf("diagnostic location = %d:%d, want %d:%d (msg=%q)",
						diags[0].Line, diags[0].Col, tc.wantLine, tc.wantCol, diags[0].Message)
				}
				if diags[0].Code != "INVALID_WIKI_SYNTAX" || diags[0].Message == "" {
					t.Fatalf("unexpected diagnostic: %+v", diags[0])
				}
			})
		}
	})

	t.Run("roundtrip_helpers_reject_invalid_inputs", func(t *testing.T) {
		t.Parallel()
		if _, err := collab.URIToEntityRef("erya://ws_01/spaces/%2Fops", testLocalWS); !errors.Is(err, collab.ErrNonObjectURI) {
			t.Fatalf("URIToEntityRef(space) err = %v, want ErrNonObjectURI", err)
		}
		if _, err := collab.URIToEntityRef("erya://ws_01/objects/person:wang", "WS_BAD"); !errors.Is(err, domain.ErrInvalidWorkspaceID) {
			t.Fatalf("URIToEntityRef(bad localWS) err = %v, want ErrInvalidWorkspaceID", err)
		}
		if _, _, err := collab.URIToPrimitiveTarget("erya://ws_01/blobs/abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789", testLocalWS); !errors.Is(err, collab.ErrNonObjectURI) {
			t.Fatalf("URIToPrimitiveTarget(blob) err = %v, want ErrNonObjectURI", err)
		}
		if _, err := collab.FormatEntityPrimitiveFromURI("erya://ws_01/objects/..", testLocalWS, "x", false); !errors.Is(err, domain.ErrURIDotSegment) {
			t.Fatalf("FormatEntityPrimitiveFromURI(dot) err = %v, want ErrURIDotSegment", err)
		}
		if _, err := collab.PrimitiveToCanonicalRef(collab.ParsedPrimitive{Kind: collab.PrimitiveObservation, ObservationID: "obs:1"}, testLocalWS); !errors.Is(err, collab.ErrMissingEntityRef) {
			t.Fatalf("PrimitiveToCanonicalRef(obs) err = %v, want ErrMissingEntityRef", err)
		}
		if _, err := collab.PrimitiveToCanonicalRef(collab.ParsedPrimitive{Kind: collab.PrimitiveEntity, EntityID: "person:wang"}, ""); !errors.Is(err, domain.ErrInvalidWorkspaceID) {
			t.Fatalf("PrimitiveToCanonicalRef(empty ws) err = %v, want ErrInvalidWorkspaceID", err)
		}
		if _, err := collab.PrimitiveToCanonicalURI(collab.ParsedPrimitive{Kind: collab.PrimitiveEntity, EntityID: "person:wang~bad"}, testLocalWS); !errors.Is(err, domain.ErrInvalidURI) {
			t.Fatalf("PrimitiveToCanonicalURI(tilde) err = %v, want ErrInvalidURI", err)
		}
		if _, err := collab.PrimitiveToDisplayURI(collab.ParsedPrimitive{Kind: collab.PrimitiveEntity, EntityID: "person:wang"}, "BAD_WS", "slug", false); !errors.Is(err, domain.ErrInvalidWorkspaceID) {
			t.Fatalf("PrimitiveToDisplayURI(bad ws) err = %v, want ErrInvalidWorkspaceID", err)
		}
		if _, err := collab.EntityIDToCanonicalURI(testLocalWS, "person:wang~bad"); !errors.Is(err, domain.ErrInvalidURI) {
			t.Fatalf("EntityIDToCanonicalURI(tilde) err = %v, want ErrInvalidURI", err)
		}
		if _, err := collab.EntityIDToDisplayURI(testLocalWS, "obj:bad", "slug"); !errors.Is(err, domain.ErrInvalidObjectID) {
			t.Fatalf("EntityIDToDisplayURI(bad obj) err = %v, want ErrInvalidObjectID", err)
		}
		if _, err := collab.StripURIDisplaySlug("https://ws_01/objects/person:wang"); !errors.Is(err, domain.ErrURISchemeUnsupported) {
			t.Fatalf("StripURIDisplaySlug(https) err = %v, want ErrURISchemeUnsupported", err)
		}
		// Invalid WorkspaceID stored manually in Args falls back safely to false.
		bogus := collab.ParsedPrimitive{
			Kind:     collab.PrimitiveEntity,
			EntityID: "person:wang",
			Args:     []collab.PrimitiveArg{{Kind: "WORKSPACE_ID", Value: "BAD_WS"}},
		}
		if _, ok := bogus.WorkspaceID(); ok {
			t.Fatalf("bogus WorkspaceID should return false")
		}
	})
}

// TestCollabURIRoundtrip_Adversarial exercises the 5 mechanical adversarial probes:
// Probe 1 (Sibling entrypoints & concurrency): sibling_entrypoints_and_concurrent_roundtrip
// Probe 2 (Key-space collision & rename/move): rename_and_move_roundtrip_and_cross_workspace_isolation
// Probe 3 (Independent oracle & lifecycle survival): independent_redaction_spy_and_backfill_survival
// Probe 4 (Fault-rollback purity & idempotent replay): fault_purity_and_idempotent_percent_case_replay
// Probe 5 (Zero-bypass shared vectors & boundary-hostile inputs): shared_uri_vectors_and_hostile_markdown_boundaries
func TestCollabURIRoundtrip_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("sibling_entrypoints_and_concurrent_roundtrip", func(t *testing.T) {
		t.Parallel()
		md := "# 租约 [[entity:" + testObj128ID + "|301 商铺]]\n" +
			"合作 [[rel:partners->erya://ws_ext/objects/old-slug~org:mall%2Flease|跨区租赁]]\n" +
			"本地 [[entity:org:mall/lease|租赁部]]"

		const workers = 12
		var wg sync.WaitGroup
		errCh := make(chan error, workers)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				parsed, diags := collab.ParseWikiMarkdown(md, nil)
				if len(diags) != 0 || len(parsed) != 3 {
					errCh <- errors.New("unexpected parse result")
					return
				}
				uri0, err := collab.PrimitiveToCanonicalURI(parsed[0], testLocalWS)
				if err != nil || uri0 != "erya://ws_01/objects/"+testObj128ID {
					errCh <- errors.New("canonical uri0 mismatch")
					return
				}
				uri1, err := collab.PrimitiveToCanonicalURI(parsed[1], testLocalWS)
				if err != nil || uri1 != "erya://ws_ext/objects/org:mall%2Flease" {
					errCh <- errors.New("canonical uri1 mismatch")
					return
				}
				parsed[1].ClaimID = "c-par"
				backfilled, err := collab.BackfillWikiMarkdown(md, parsed)
				if err != nil || !strings.Contains(backfilled, "erya://ws_ext/objects/old-slug~org:mall%2Flease#clm:c-par") {
					errCh <- errors.New("backfill mismatch")
					return
				}
				headings := collab.ExtractHeadings(backfilled)
				if len(headings) != 1 || headings[0].Text != "租约 301 商铺" {
					errCh <- errors.New("heading extraction mismatch")
					return
				}
			}()
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
	})

	t.Run("rename_and_move_roundtrip_and_cross_workspace_isolation", func(t *testing.T) {
		t.Parallel()
		// Same object referenced under original slug, renamed Chinese slug, moved-space slug, and bare canonical URI.
		variants := []struct {
			uri   string
			label string
		}{
			{"erya://ws_01/objects/unit-301~" + testObj128ID, "301 商铺"},
			{"erya://ws_01/objects/%E5%95%86%E9%93%BA-A~" + testObj128ID, "商铺 A"},
			{"erya://ws_01/objects/north-wing-shop-a~" + testObj128ID, "北区商铺 A"},
			{"erya://ws_01/objects/" + testObj128ID, "无 slug 引用"},
		}
		var canonicalRefs []domain.CanonicalRef
		for _, v := range variants {
			md := "引用 [[entity:" + v.uri + "|" + v.label + "]]"
			parsed, diags := collab.ParseWikiMarkdown(md, nil)
			if len(diags) != 0 || len(parsed) != 1 {
				t.Fatalf("variant %q failed parse: %+v, %+v", v.uri, parsed, diags)
			}
			ref, err := collab.PrimitiveToCanonicalRef(parsed[0], testLocalWS)
			if err != nil {
				t.Fatalf("PrimitiveToCanonicalRef(%q): %v", v.uri, err)
			}
			if ref.EntityID != testObj128ID {
				t.Fatalf("variant %q ref.EntityID = %q, want %q", v.uri, ref.EntityID, testObj128ID)
			}
			canonicalRefs = append(canonicalRefs, ref)

			// Converting back to local Markdown primitive restores compact obj128 ID regardless of slug history.
			rebuilt, err := collab.FormatEntityPrimitiveFromURI(v.uri, testLocalWS, v.label, false)
			if err != nil {
				t.Fatalf("FormatEntityPrimitiveFromURI(%q): %v", v.uri, err)
			}
			if rebuilt != "[[entity:"+testObj128ID+"|"+v.label+"]]" {
				t.Fatalf("rebuilt(%q) = %q", v.uri, rebuilt)
			}
		}
		for i := 1; i < len(canonicalRefs); i++ {
			if !canonicalRefs[0].EqualCanonical(canonicalRefs[i]) {
				t.Fatalf("renamed/moved variant %d diverged: %+v vs %+v", i, canonicalRefs[0], canonicalRefs[i])
			}
		}

		// Cross-workspace identical raw EntityID collision: ws_01 vs ws_ext must never collide.
		collisionMD := "本地 [[entity:person:wang|本地王]] 外部 [[entity:erya://ws_ext/objects/wang~person:wang|外部王]]"
		parsed, diags := collab.ParseWikiMarkdown(collisionMD, nil)
		if len(diags) != 0 || len(parsed) != 2 {
			t.Fatalf("collision parse failed: %+v, %+v", parsed, diags)
		}
		localRef, err := collab.PrimitiveToCanonicalRef(parsed[0], testLocalWS)
		if err != nil {
			t.Fatalf("localRef: %v", err)
		}
		extRef, err := collab.PrimitiveToCanonicalRef(parsed[1], testLocalWS)
		if err != nil {
			t.Fatalf("extRef: %v", err)
		}
		if localRef.EqualCanonical(extRef) {
			t.Fatalf("cross-workspace collision: %+v == %+v", localRef, extRef)
		}
		if localRef.IsExternal || !extRef.IsExternal {
			t.Fatalf("IsExternal flags wrong: local=%v ext=%v", localRef.IsExternal, extRef.IsExternal)
		}
	})

	t.Run("independent_redaction_spy_and_backfill_survival", func(t *testing.T) {
		t.Parallel()
		md := "# 报告 [[entity:erya://ws_ext/objects/secret-title-slug~" + testObj128ID + "|绝密标题]]\n" +
			"关系 [[rel:owns->erya://ws_ext/objects/secret-dept~org:mall%2Flease|关联]]"
		parsed, diags := collab.ParseWikiMarkdown(md, nil)
		if len(diags) != 0 || len(parsed) != 2 {
			t.Fatalf("parse failed: %+v, %+v", parsed, diags)
		}
		parsed[1].ClaimID = "c-secret"
		spy := &spyRedactionPolicy{
			allowedEntities: map[string]bool{"person:viewer": true},
		}
		redacted, err := collab.BackfillWikiMarkdownRedacted(md, parsed, &collab.RedactionContext{
			EntityID: "person:viewer",
			Policy:   spy,
		})
		if err != nil {
			t.Fatalf("BackfillWikiMarkdownRedacted: %v", err)
		}
		wantObjKey := "erya://ws_ext/objects/" + testObj128ID
		wantSlashKey := "erya://ws_ext/objects/org:mall%2Flease"
		if spy.entityChecks(wantObjKey) == 0 || spy.entityChecks(wantSlashKey) == 0 {
			t.Fatalf("independent policy spy was bypassed: obj128=%d slash=%d",
				spy.entityChecks(wantObjKey), spy.entityChecks(wantSlashKey))
		}
		if spy.entityChecks(testObj128ID) != 0 || spy.entityChecks("org:mall/lease") != 0 {
			t.Fatalf("policy spy unexpectedly received bare local keys for foreign refs: obj128=%d slash=%d",
				spy.entityChecks(testObj128ID), spy.entityChecks("org:mall/lease"))
		}
		for _, secret := range []string{"secret-title-slug", "绝密标题", testObj128ID, "secret-dept", "org:mall/lease", "org:mall%2Flease", "c-secret"} {
			if strings.Contains(redacted, secret) {
				t.Fatalf("redacted output leaked %q: %q", secret, redacted)
			}
		}
		headings := collab.ExtractHeadings(redacted)
		if len(headings) != 1 || strings.Contains(headings[0].Text, "绝密标题") || strings.Contains(headings[0].Text, "secret-title-slug") {
			t.Fatalf("headings leaked secret: %+v", headings)
		}
	})

	t.Run("fault_purity_and_idempotent_percent_case_replay", func(t *testing.T) {
		t.Parallel()
		// Fault purity: invalid primitive span must return error and empty string (never partial unredacted leak).
		out, err := collab.BackfillWikiMarkdownRedacted("[[entity:person:secret|绝密]]", []collab.ParsedPrimitive{
			{Kind: collab.PrimitiveEntity, Start: 10, End: 5, EntityID: "person:secret"},
		}, &collab.RedactionContext{EntityID: "person:viewer", Policy: nil})
		if err == nil || out != "" {
			t.Fatalf("expected error and empty output on bad span, got out=%q err=%v", out, err)
		}

		// Semantically equivalent URIs (lowercase %2f vs uppercase %2F, different slugs) converge identically.
		u1 := "erya://ws_ext/objects/slug-a~org:mall%2flease"
		u2 := "erya://ws_ext/objects/slug-b~org:mall%2Flease"
		t1, ext1, err1 := collab.URIToPrimitiveTarget(u1, testLocalWS)
		t2, ext2, err2 := collab.URIToPrimitiveTarget(u2, testLocalWS)
		if err1 != nil || err2 != nil || !ext1 || !ext2 || t1 != t2 || t1 != "erya://ws_ext/objects/org:mall%2Flease" {
			t.Fatalf("idempotent replay diverged: (%q,%v,%v) vs (%q,%v,%v)", t1, ext1, err1, t2, ext2, err2)
		}
	})

	t.Run("shared_uri_vectors_and_hostile_markdown_boundaries", func(t *testing.T) {
		t.Parallel()
		raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "uri_vectors.json"))
		if err != nil {
			t.Fatalf("read shared uri_vectors.json: %v", err)
		}
		var doc struct {
			LocalWorkspaceID string `json:"local_workspace_id"`
			Valid            []struct {
				Name     string `json:"name"`
				Input    string `json:"input"`
				Expected struct {
					WorkspaceID  string `json:"workspace_id"`
					Kind         string `json:"kind"`
					EntityID     string `json:"entity_id"`
					Version      string `json:"version"`
					Fragment     string `json:"fragment"`
					CanonicalURI string `json:"canonical_uri"`
				} `json:"expected"`
			} `json:"valid"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal uri_vectors.json: %v", err)
		}
		localWS := domain.WorkspaceID(doc.LocalWorkspaceID)
		objectCount := 0
		for _, v := range doc.Valid {
			if v.Expected.Kind != string(domain.ResourceKindObjects) {
				continue
			}
			objectCount++
			primMD, err := collab.FormatEntityPrimitiveFromURI(v.Input, localWS, "标签|含]和\\字符", false)
			if err != nil {
				t.Fatalf("vector %s FormatEntityPrimitiveFromURI: %v", v.Name, err)
			}
			parsed, diags := collab.ParseWikiMarkdown(primMD, nil)
			if len(diags) != 0 || len(parsed) != 1 {
				t.Fatalf("vector %s reparse failed for %q: %+v, %+v", v.Name, primMD, parsed, diags)
			}
			ref, err := collab.PrimitiveToCanonicalRef(parsed[0], localWS)
			if err != nil {
				t.Fatalf("vector %s PrimitiveToCanonicalRef: %v", v.Name, err)
			}
			if ref.EntityID != v.Expected.EntityID {
				t.Fatalf("vector %s ref.EntityID = %q, want %q", v.Name, ref.EntityID, v.Expected.EntityID)
			}
			if ref.Version != v.Expected.Version || ref.Fragment != v.Expected.Fragment {
				t.Fatalf("vector %s selectors = (ver=%q, frag=%q), want (ver=%q, frag=%q)",
					v.Name, ref.Version, ref.Fragment, v.Expected.Version, v.Expected.Fragment)
			}
			if parsed[0].Text != "标签|含]和\\字符" {
				t.Fatalf("vector %s escaped label roundtrip = %q", v.Name, parsed[0].Text)
			}
			gotCanon, err := collab.PrimitiveToCanonicalURI(parsed[0], localWS)
			if err != nil || gotCanon != v.Expected.CanonicalURI {
				t.Fatalf("vector %s canonical = %q, %v, want %q", v.Name, gotCanon, err, v.Expected.CanonicalURI)
			}
		}
		if objectCount == 0 {
			t.Fatal("expected object vectors in shared uri_vectors.json")
		}

		// Code fence exemption: malformed tilde ID inside fenced code block must NOT trigger syntax error.
		fenced := "```\n[[entity:person:wang~bad|in-fence]]\n```\n[[entity:" + testObj128ID + "|live]]"
		parsed, diags := collab.ParseWikiMarkdown(fenced, nil)
		if len(diags) != 0 || len(parsed) != 1 || parsed[0].EntityID != testObj128ID {
			t.Fatalf("fenced parse = %+v, diags=%+v", parsed, diags)
		}
	})
}

func TestQC073_URISelectorsRoundtrip(t *testing.T) {
	t.Parallel()
	const base = "erya://ws_ext/objects/org:mall%2Flease"
	for _, tc := range []struct {
		name         string
		input        string
		wantURI      string
		wantVersion  string
		wantFragment string
		wantBackfill string
		wantLinkID   string
	}{
		{
			name:         "entity_with_version_and_fragment",
			input:        "[[entity:" + base + "?version=12#primitive:state:0|Archive]]",
			wantURI:      base + "?version=12#primitive:state:0",
			wantVersion:  "12",
			wantFragment: "primitive:state:0",
		},
		{
			name:         "relation_with_version",
			input:        "[[rel:owns->" + base + "?version=12|Archive]]",
			wantURI:      base + "?version=12",
			wantVersion:  "12",
			wantBackfill: "[[rel:owns->" + base + "?version=12#clm:c-1|Archive]]",
		},
		{
			name:         "relation_with_version_fragment_and_link_binding",
			input:        "[[rel:owns->" + base + "?version=12#primitive:state:0#lnk:l-1|Archive]]",
			wantURI:      base + "?version=12#primitive:state:0",
			wantVersion:  "12",
			wantFragment: "primitive:state:0",
			wantBackfill: "[[rel:owns->" + base + "?version=12#primitive:state:0#clm:c-1#lnk:l-1|Archive]]",
			wantLinkID:   "l-1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ps, ds := collab.ParseWikiMarkdown(tc.input, nil)
			if len(ds) != 0 || len(ps) != 1 {
				t.Fatalf("parse: %+v, diags=%+v", ps, ds)
			}
			ref, err := collab.PrimitiveToCanonicalRef(ps[0], testLocalWS)
			if err != nil {
				t.Fatalf("PrimitiveToCanonicalRef: %v", err)
			}
			if ref.WorkspaceID != testForeignWS || ref.EntityID != "org:mall/lease" ||
				ref.Version != tc.wantVersion || ref.Fragment != tc.wantFragment {
				t.Fatalf("ref = %+v, want ws=%q entity=org:mall/lease ver=%q frag=%q",
					ref, testForeignWS, tc.wantVersion, tc.wantFragment)
			}
			uri, err := collab.PrimitiveToCanonicalURI(ps[0], testLocalWS)
			if err != nil || uri != tc.wantURI {
				t.Fatalf("canonical URI = %q, %v; want %q", uri, err, tc.wantURI)
			}
			if tc.wantBackfill == "" {
				return
			}
			ps[0].ClaimID = "c-1"
			got, err := collab.BackfillWikiMarkdown(tc.input, ps)
			if err != nil || got != tc.wantBackfill {
				t.Fatalf("backfill = %q, %v; want %q", got, err, tc.wantBackfill)
			}
			reparsed, rdiags := collab.ParseWikiMarkdown(got, nil)
			if len(rdiags) != 0 || len(reparsed) != 1 {
				t.Fatalf("reparse: %+v, diags=%+v", reparsed, rdiags)
			}
			rRef, err := collab.PrimitiveToCanonicalRef(reparsed[0], testLocalWS)
			if err != nil || rRef.Version != tc.wantVersion || rRef.Fragment != tc.wantFragment {
				t.Fatalf("reparsed ref = %+v, %v", rRef, err)
			}
			rURI, err := collab.PrimitiveToCanonicalURI(reparsed[0], testLocalWS)
			if err != nil || rURI != tc.wantURI {
				t.Fatalf("reparsed canonical URI = %q, %v; want %q", rURI, err, tc.wantURI)
			}
			if reparsed[0].ClaimID != "c-1" || reparsed[0].LinkID != tc.wantLinkID {
				t.Fatalf("reparsed bindings = (clm=%q, lnk=%q), want (c-1, %q)",
					reparsed[0].ClaimID, reparsed[0].LinkID, tc.wantLinkID)
			}
		})
	}
}

func TestQC073_RelationBackfillPreservesSourceBytes(t *testing.T) {
	t.Parallel()
	const head = "[[rel:owns->erya://ws_ext/objects/warehouse~org:mall%2flease"
	const tail = "|leases]]"
	ps, ds := collab.ParseWikiMarkdown(head+tail, nil)
	if len(ds) != 0 || len(ps) != 1 {
		t.Fatalf("parse: %+v, diags=%+v", ps, ds)
	}
	ps[0].ClaimID = "c-1"
	want := head + "#clm:c-1" + tail
	got, err := collab.BackfillWikiMarkdown(head+tail, ps)
	if err != nil || got != want {
		t.Fatalf("backfill = %q, %v; want %q", got, err, want)
	}
	reparsed, rdiags := collab.ParseWikiMarkdown(got, nil)
	if len(rdiags) != 0 || len(reparsed) != 1 {
		t.Fatalf("reparse: %+v, diags=%+v", reparsed, rdiags)
	}
	repeat, err := collab.BackfillWikiMarkdown(got, reparsed)
	if err != nil || repeat != want {
		t.Fatalf("repeat backfill = %q, %v; want %q", repeat, err, want)
	}
}

func TestQC073_WorkspaceScopedLookupKeys(t *testing.T) {
	t.Parallel()
	const md = "[[entity:person:fixture]] [[entity:erya://ws_ext/objects/person:fixture|Foreign]] [[rel:knows->erya://ws_ext/objects/person:fixture|Link]]"
	ps, ds := collab.ParseWikiMarkdown(md, nil)
	if len(ds) != 0 || len(ps) != 3 {
		t.Fatalf("parse: %+v, diags=%+v", ps, ds)
	}
	// Publishing parse must not expose a bare local lookup key for foreign references.
	if ps[0].EntityID != "person:fixture" {
		t.Fatalf("compact local mention EntityID = %q, want person:fixture", ps[0].EntityID)
	}
	if ps[1].EntityID == "person:fixture" || !strings.HasPrefix(ps[1].EntityID, "erya://ws_ext/objects/") {
		t.Fatalf("foreign mention EntityID = %q, must be workspace-qualified", ps[1].EntityID)
	}
	if ps[2].EntityID == "person:fixture" || !strings.HasPrefix(ps[2].EntityID, "erya://ws_ext/objects/") {
		t.Fatalf("foreign relation EntityID = %q, must be workspace-qualified", ps[2].EntityID)
	}

	// Local policy allows local person:fixture only; foreign refs must never inherit bare local permission.
	for _, backfill := range []bool{false, true} {
		spy := &spyRedactionPolicy{allowedEntities: map[string]bool{"person:fixture": true}}
		ctx := collab.RedactionContext{EntityID: "person:viewer", Policy: spy}
		var out string
		var err error
		if backfill {
			out, err = collab.BackfillWikiMarkdownRedacted(md, ps, &ctx)
			if err != nil {
				t.Fatalf("backfill redaction: %v", err)
			}
		} else {
			out, _ = collab.RedactWikiMarkdown(md, ctx)
		}
		if got := spy.entityChecks("person:fixture"); got != 1 {
			t.Fatalf("backfill=%v: policy received %d bare lookups for person:fixture, want 1", backfill, got)
		}
		if !strings.Contains(out, "[[entity:person:fixture]]") {
			t.Fatalf("backfill=%v: compact local mention should remain visible: %q", backfill, out)
		}
		if strings.Contains(out, "ws_ext") || strings.Contains(out, "Foreign") {
			t.Fatalf("backfill=%v: unresolved foreign references must stay opaque: %q", backfill, out)
		}
		if !strings.Contains(out, "[[opaque:") || !strings.Contains(out, "[[rel:knows->opaque:") {
			t.Fatalf("backfill=%v: expected opaque placeholders for foreign refs: %q", backfill, out)
		}
	}
}

func TestQC073_RelationSelectorBindingCollision(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		input        string
		wantFragment string
	}{
		{
			name:         "fragment_lnk_prefix",
			input:        "erya://ws_ext/objects/person:fixture?version=12#lnk%3Al-1",
			wantFragment: "lnk:l-1",
		},
		{
			name:         "fragment_clm_prefix",
			input:        "erya://ws_ext/objects/person:fixture?version=12#clm%3Ac-0",
			wantFragment: "clm:c-0",
		},
		{
			name:         "fragment_embedded_obs_marker",
			input:        "erya://ws_ext/objects/person:fixture?version=12#sec%40obs%3Ao-0",
			wantFragment: "sec@obs:o-0",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want, err := domain.ParseEryaURI(tc.input)
			if err != nil || want.Fragment != tc.wantFragment || want.Version != "12" {
				t.Fatalf("URI fixture invalid: %+v, %v", want, err)
			}
			readRel := func(md string) collab.ParsedPrimitive {
				t.Helper()
				ps, ds := collab.ParseWikiMarkdown(md, nil)
				if len(ps) != 1 || len(ds) != 0 {
					t.Fatalf("parse of %q: %+v, %v", md, ps, ds)
				}
				return ps[0]
			}
			p := readRel("[[rel:owns->" + tc.input + "|Archive]]")
			ref, err := collab.PrimitiveToCanonicalRef(p, testLocalWS)
			if err != nil || !ref.EqualCanonical(want) || p.LinkID != "" || p.ClaimID != "" || p.ObservationID != "" {
				t.Fatalf("initial parse: ref=%+v, clm=%q, lnk=%q, obs=%q, err=%v",
					ref, p.ClaimID, p.LinkID, p.ObservationID, err)
			}

			// Standalone canonical URI keeps RFC 3986 form.
			canonURI, err := collab.PrimitiveToCanonicalURI(p, testLocalWS)
			if err != nil {
				t.Fatalf("PrimitiveToCanonicalURI: %v", err)
			}
			wantCanon, err := domain.FormatCanonicalURI(want)
			if err != nil || canonURI != wantCanon {
				t.Fatalf("canonical URI = %q, want %q (err=%v)", canonURI, wantCanon, err)
			}

			// Markdown target conversion escapes binding-colliding fragment sequences.
			target, isExt, err := collab.URIToPrimitiveTarget(canonURI, testLocalWS)
			if err != nil || !isExt {
				t.Fatalf("URIToPrimitiveTarget = (%q, %v, %v)", target, isExt, err)
			}
			reparsed := readRel("[[rel:owns->" + target + "|Archive]]")
			ref2, err := collab.PrimitiveToCanonicalRef(reparsed, testLocalWS)
			if err != nil || !ref2.EqualCanonical(want) || reparsed.LinkID != "" || reparsed.ClaimID != "" || reparsed.ObservationID != "" {
				t.Fatalf("after target roundtrip: target=%q ref=%+v clm=%q lnk=%q obs=%q err=%v",
					target, ref2, reparsed.ClaimID, reparsed.LinkID, reparsed.ObservationID, err)
			}

			// Append #lnk:l-2 and backfill #clm:c-1; both bindings and original selectors must survive.
			withLinkMD := "[[rel:owns->" + target + "#lnk:l-2|Archive]]"
			withLink := readRel(withLinkMD)
			if withLink.LinkID != "l-2" {
				t.Fatalf("withLink.LinkID = %q, want l-2", withLink.LinkID)
			}
			withLink.ClaimID = "c-1"
			backfilled, err := collab.BackfillWikiMarkdown(withLinkMD, []collab.ParsedPrimitive{withLink})
			if err != nil {
				t.Fatalf("BackfillWikiMarkdown: %v", err)
			}
			finalP := readRel(backfilled)
			finalRef, err := collab.PrimitiveToCanonicalRef(finalP, testLocalWS)
			if err != nil || !finalRef.EqualCanonical(want) {
				t.Fatalf("final ref = %+v, err=%v, want %+v (md=%q)", finalRef, err, want, backfilled)
			}
			if finalP.ClaimID != "c-1" || finalP.LinkID != "l-2" || finalP.ObservationID != "" {
				t.Fatalf("final bindings = (clm=%q, lnk=%q, obs=%q), want (c-1, l-2, \"\")",
					finalP.ClaimID, finalP.LinkID, finalP.ObservationID)
			}
		})
	}
}
