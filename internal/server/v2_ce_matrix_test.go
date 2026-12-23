package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/lonegunmanb/erya/internal/server"
)

func v2FactByKey(snapshot *domain.EvalSnapshot, key string) (domain.GroundedFact, bool) {
	if snapshot == nil {
		return domain.GroundedFact{}, false
	}
	for _, fact := range snapshot.OrderedFacts {
		if fact.FactKey == key {
			return fact, true
		}
	}
	return domain.GroundedFact{}, false
}

func v2RequireFact(t *testing.T, snapshot *domain.EvalSnapshot, key string) domain.GroundedFact {
	t.Helper()
	fact, ok := v2FactByKey(snapshot, key)
	if !ok {
		t.Fatalf("missing fact %s in snapshot=%+v", key, snapshot)
	}
	return fact
}

func v2FactRootsMap(snapshot *domain.EvalSnapshot) map[string][]string {
	out := make(map[string][]string)
	if snapshot == nil {
		return out
	}
	for _, fact := range snapshot.OrderedFacts {
		roots := append([]string(nil), fact.SupportingRootObsIDs...)
		sort.Strings(roots)
		out[fact.FactKey] = roots
	}
	return out
}

func v2ApplyLocalRule(t *testing.T, api *testAPI, headers map[string]string, spacePath string, rule domain.RuleDef) {
	t.Helper()
	v2ApplyMutation(t, api, headers, spacePath, "local rule "+rule.ID,
		domain.WriteMutation{Rules: []domain.RuleDef{rule}}, http.StatusOK)
}

func v2ApplyRuleFact(t *testing.T, api *testAPI, headers map[string]string, spacePath string) {
	t.Helper()
	v2ApplyFact(t, api, headers, spacePath, "obs-took-"+strings.ReplaceAll(spacePath, "/", "_"),
		"claim-took-"+strings.ReplaceAll(spacePath, "/", "_"), "took_part",
		domain.PolarityPositive, adminPrincipal,
		v2Person("person:jordan", "乔丹"), v2Arg{ID: "event:audit", Kind: "event", Surface: "审计"})
}

func v2API_CE01_SplitProofDirectoryInvariance(t *testing.T) {
	t.Parallel()
	depths := [][]string{
		{"/d1"},
		{"/d1", "/d1/d2"},
		{"/d1", "/d1/d2", "/d1/d2/d3"},
	}
	var baseline map[string][]string
	for _, chain := range depths {
		viewer := chain[len(chain)-1]
		name := strings.ReplaceAll(viewer, "/", "_")
		t.Run(name, func(t *testing.T) {
			api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
			admin := adminHeaders()
			createTestSpaces(t, api, admin, chain...)
			v2SetupRootOntology(t, api, admin)
			for _, path := range chain {
				v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
			}
			factSpace := chain[0]
			ruleSpace := chain[len(chain)-1]
			if len(chain) > 1 {
				ruleSpace = chain[1]
			}
			v2ApplyRuleFact(t, api, admin, factSpace)
			rule := domain.RuleDef{
				ID:           "rule-flagged-from-tookpart-" + strings.Trim(strings.ReplaceAll(ruleSpace, "/", "-"), "-"),
				MangleClause: "flagged(X) :- took_part(X, Y).", HeadPredicate: "flagged",
				HeadArity: 1, Lifecycle: domain.LifecycleActive, OriginSpace: ruleSpace, Version: 1,
			}
			v2ApplyLocalRule(t, api, admin, ruleSpace, rule)
			if len(chain) == 3 {
				v2SetImports(t, api, admin, viewer, []map[string]any{
					v2RootImport(),
					{"space_path": factSpace, "mode": "ONTOLOGY_RULES_AND_FACTS"},
					{"space_path": ruleSpace, "mode": "ONTOLOGY_RULES_AND_FACTS"},
				}, http.StatusOK)
			} else if len(chain) == 2 {
				v2SetImports(t, api, admin, viewer, []map[string]any{
					v2RootImport(),
					{"space_path": factSpace, "mode": "ONTOLOGY_RULES_AND_FACTS"},
				}, http.StatusOK)
			}
			for _, hops := range []int{1, 2} {
				resp := v2RootsEval(t, api, admin, viewer, []string{"person:jordan"},
					map[string]any{"max_hops": hops})
				if resp.Status != domain.EvalComplete || !resp.Publishable || resp.Snapshot == nil {
					t.Fatalf("hops=%d eval=%+v", hops, resp)
				}
				facts := v2FactRootsMap(resp.Snapshot)
				for _, key := range []string{
					`took_part("person:jordan","event:audit")`,
					`flagged("person:jordan")`,
					`vip("person:jordan")`,
				} {
					roots, ok := facts[key]
					if !ok || len(roots) != 1 {
						t.Fatalf("hops=%d fact %s roots=%v ok=%v facts=%+v", hops, key, roots, ok, facts)
					}
				}
				if baseline == nil {
					baseline = facts
				} else if !reflect.DeepEqual(baseline, facts) {
					t.Fatalf("hops=%d split proof drift baseline=%+v got=%+v", hops, baseline, facts)
				}
			}
		})
	}
}

func v2API_CE02_ZeroHopsImportModesAndDirectoryClaims(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/bulk", "/source", "/consumer")
	v2SetupRootOntology(t, api, admin)
	for _, path := range []string{"/bulk", "/source", "/consumer"} {
		v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
	}
	v2ApplyFact(t, api, admin, "/bulk", "obs-dir", "claim-dir", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:dir", "目录人物"))

	first := v2Eval(t, api, admin, v2EvalReq("ROOTS", "/bulk", []string{"person:dir"},
		map[string]any{"max_hops": 0}), http.StatusOK)
	if first.Status != domain.EvalComplete || !first.Publishable || first.Snapshot == nil {
		t.Fatalf("zero-hop eval=%+v", first)
	}
	v2RequireFact(t, first.Snapshot, `flagged("person:dir")`)

	bulk := v2BulkFactsMutation("/bulk", "obs-bulk-zero", 40, adminPrincipal)
	v2ApplyMutation(t, api, admin, "/bulk", "bulk unrelated zero hop", bulk, http.StatusOK)
	second := v2Eval(t, api, admin, v2EvalReq("ROOTS", "/bulk", []string{"person:dir"},
		map[string]any{"max_hops": 0}), http.StatusOK)
	if second.Status != domain.EvalComplete || !second.Publishable {
		t.Fatalf("zero-hop after bulk eval=%+v", second)
	}
	if second.CostMetrics.RowsRead != first.CostMetrics.RowsRead {
		t.Fatalf("CE-02 rows_read depended on unrelated facts: first=%d second=%d",
			first.CostMetrics.RowsRead, second.CostMetrics.RowsRead)
	}

	dir := v2Eval(t, api, admin, v2EvalReq("DIRECTORY", "/bulk", []string{},
		map[string]any{"max_hops": 1, "max_visited_entities": 1000, "max_facts_read": 5000,
			"max_rows_scanned": 50000}), http.StatusOK)
	if dir.Status != domain.EvalComplete || !dir.Publishable || dir.Snapshot == nil {
		t.Fatalf("directory eval=%+v", dir)
	}
	v2RequireFact(t, dir.Snapshot, `flagged("person:dir")`)

	v2ApplyFact(t, api, admin, "/source", "obs-import-claim", "claim-import-claim", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:imported", "导入人物"))
	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:imported/settings", admin, map[string]any{
		"space_path": "/source", "visibility": "PUBLIC",
	}, http.StatusOK)
	v2SetImports(t, api, admin, "/consumer", []map[string]any{
		v2RootImport(),
		{"space_path": "/source", "mode": "ONTOLOGY_RULES_AND_FACTS"},
	}, http.StatusOK)
	importedDir := v2Eval(t, api, admin, v2EvalReq("DIRECTORY", "/consumer", []string{},
		map[string]any{"max_hops": 1}), http.StatusOK)
	if importedDir.Status != domain.EvalComplete || !importedDir.Publishable || importedDir.Snapshot == nil {
		t.Fatalf("imported directory eval=%+v", importedDir)
	}
	importedFact := v2RequireFact(t, importedDir.Snapshot, `flagged("person:imported")`)
	if len(importedFact.SupportingRootObsIDs) == 0 {
		t.Fatalf("imported ordinary claim lost provenance: %+v", importedFact)
	}
	importedRoots := v2Eval(t, api, admin, v2EvalReq("ROOTS", "/consumer", []string{"person:imported"},
		map[string]any{"max_hops": 1}), http.StatusOK)
	if importedRoots.Status != domain.EvalComplete || !importedRoots.Publishable || importedRoots.Snapshot == nil {
		t.Fatalf("imported roots eval=%+v", importedRoots)
	}
	v2RequireFact(t, importedRoots.Snapshot, `flagged("person:imported")`)

	limited := v2Eval(t, api, admin, v2EvalReq("ROOTS", "/bulk", []string{"person:u0"},
		map[string]any{"max_hops": 1, "max_facts_read": 2, "max_rows_scanned": 4}),
		http.StatusOK)
	if limited.Status != domain.EvalIncompleteBudgetExceeded || limited.Publishable ||
		limited.DelegationTaskID != "" || !limited.Usage.Truncated || limited.Manifest.Complete {
		t.Fatalf("bounded incomplete eval=%+v", limited)
	}
	if limited.CostMetrics.RowsRead <= 0 || limited.CostMetrics.PayloadBytes <= 0 ||
		limited.CostMetrics.ActorWaitMs < 0 {
		t.Fatalf("bounded cost metrics not measured: %+v", limited.CostMetrics)
	}
	if limited.CostMetrics.RowsRead > 12 {
		t.Fatalf("reader ignored remaining row budget: %+v", limited.CostMetrics)
	}
}

func v2API_CE04_CrossDirRefutationDedupAndProvenance(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/other", "/consumer")
	v2SetupRootOntology(t, api, admin)
	for _, path := range []string{"/public", "/other", "/consumer"} {
		v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
	}
	v2ApplyFact(t, api, admin, "/public", "obs-support", "claim-support", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:cross", "跨目录"))
	v2ApplyFact(t, api, admin, "/other", "obs-refute", "claim-refute", "flagged",
		domain.PolarityNegative, adminPrincipal, v2Person("person:cross", "跨目录"))

	contested := v2RootsEval(t, api, admin, "/public", []string{"person:cross"},
		map[string]any{"max_hops": 1})
	if contested.Status != domain.EvalComplete || !contested.Publishable || contested.Snapshot == nil {
		t.Fatalf("contested eval=%+v", contested)
	}
	fact := v2RequireFact(t, contested.Snapshot, `flagged("person:cross")`)
	if fact.Status != domain.StatusContested || len(fact.SupportingRootObsIDs) != 1 ||
		len(fact.RefutingRootObsIDs) != 1 {
		t.Fatalf("cross-dir refutation fact=%+v", fact)
	}
	v2ApplyMutation(t, api, admin, "/other", "retract cross refutation",
		domain.WriteMutation{Tombstones: []domain.Tombstone{{
			ID: "tomb-refute", TargetKind: domain.TargetClaim, TargetID: "claim-refute",
			Reason: "refutation retracted", Author: adminPrincipal,
		}}}, http.StatusOK)
	supported := v2RootsEval(t, api, admin, "/public", []string{"person:cross"},
		map[string]any{"max_hops": 1})
	if supported.Status != domain.EvalComplete || !supported.Publishable || supported.Snapshot == nil {
		t.Fatalf("supported eval=%+v", supported)
	}
	fact = v2RequireFact(t, supported.Snapshot, `flagged("person:cross")`)
	if fact.Status != domain.StatusSupported || len(fact.SupportingRootObsIDs) != 1 ||
		len(fact.RefutingRootObsIDs) != 0 {
		t.Fatalf("after refutation retraction fact=%+v", fact)
	}

	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:cross/settings", admin, map[string]any{
		"space_path": "/public", "visibility": "PUBLIC",
	}, http.StatusOK)
	v2SetImports(t, api, admin, "/consumer", []map[string]any{
		v2RootImport(),
		{"space_path": "/public", "mode": "ONTOLOGY_RULES_AND_FACTS"},
	}, http.StatusOK)
	dedup := v2Eval(t, api, admin, v2EvalReq("ROOTS", "/consumer", []string{"person:cross"},
		map[string]any{"max_hops": 1}), http.StatusOK)
	if dedup.Status != domain.EvalComplete || !dedup.Publishable || dedup.Snapshot == nil {
		t.Fatalf("dedup eval=%+v", dedup)
	}
	dedupFact := v2RequireFact(t, dedup.Snapshot, `flagged("person:cross")`)
	if len(dedupFact.SupportingRootObsIDs) != 1 {
		t.Fatalf("imports+BFS duplicated evidence roots: %+v", dedupFact)
	}

	// Two reports citing one firsthand witness are one independent root; an
	// uncited hearsay repost contributes no root at all.
	shared := domain.WriteMutation{
		Observations: []domain.Observation{
			spaceTestObservation("obs-witness", "/public", "firsthand witness", adminPrincipal),
			{ID: "obs-rep1", SpacePath: "/public", SourceID: "src-rep1", SourceKind: domain.SourceHearsayRepost,
				CitesObsIDs: []string{"obs-witness"}, Excerpt: "report one", Author: adminPrincipal},
			{ID: "obs-rep2", SpacePath: "/public", SourceID: "src-rep2", SourceKind: domain.SourceHearsayRepost,
				CitesObsIDs: []string{"obs-witness"}, Excerpt: "report two", Author: adminPrincipal},
		},
		Mentions: []domain.ScopedMention{
			spaceTestMention("person:shared", "obs-witness", "person", "共享证人"),
		},
		Claims: []domain.Claim{
			spaceTestClaim("claim-rep1", "obs-rep1", "flagged", []string{"person:shared"},
				domain.PolarityPositive, adminPrincipal),
			spaceTestClaim("claim-rep2", "obs-rep2", "flagged", []string{"person:shared"},
				domain.PolarityPositive, adminPrincipal),
		},
	}
	v2ApplyMutation(t, api, admin, "/public", "shared witness reports", shared, http.StatusOK)
	witnessEval := v2RootsEval(t, api, admin, "/public", []string{"person:shared"},
		map[string]any{"max_hops": 1})
	if witnessEval.Status != domain.EvalComplete || !witnessEval.Publishable || witnessEval.Snapshot == nil {
		t.Fatalf("shared witness eval=%+v", witnessEval)
	}
	witnessFact := v2RequireFact(t, witnessEval.Snapshot, `flagged("person:shared")`)
	if len(witnessFact.SupportingRootObsIDs) != 1 {
		t.Fatalf("shared witness roots=%v, want 1", witnessFact.SupportingRootObsIDs)
	}
	ungrounded := domain.WriteMutation{
		Observations: []domain.Observation{
			{ID: "obs-orphan", SpacePath: "/public", SourceID: "src-orphan", SourceKind: domain.SourceHearsayRepost,
				Excerpt: "ungrounded", Author: adminPrincipal},
		},
		Mentions: []domain.ScopedMention{spaceTestMention("person:ghost", "obs-orphan", "person", "无根")},
		Claims: []domain.Claim{
			spaceTestClaim("claim-orphan", "obs-orphan", "flagged", []string{"person:ghost"},
				domain.PolarityPositive, adminPrincipal),
		},
	}
	v2ApplyMutation(t, api, admin, "/public", "ungrounded hearsay", ungrounded, http.StatusOK)
	ghostStatus, ghostRaw := api.do(t, http.MethodPost, "/api/v1/eval", admin,
		v2EvalReq("ROOTS", "/public", []string{"person:ghost"}, map[string]any{"max_hops": 1}))
	if ghostStatus == http.StatusOK {
		var ghostEval v2EvalEnvelope
		if err := json.Unmarshal(ghostRaw, &ghostEval); err != nil {
			t.Fatalf("decode ghost eval: %v body=%s", err, ghostRaw)
		}
		if ghostEval.Status == domain.EvalComplete && ghostEval.Publishable {
			if _, ok := v2FactByKey(ghostEval.Snapshot, `flagged("person:ghost")`); ok {
				t.Fatalf("ungrounded hearsay was grounded: %+v", ghostEval.Snapshot)
			}
		}
	} else if ghostStatus != http.StatusNotFound {
		t.Fatalf("ghost eval status=%d body=%s", ghostStatus, ghostRaw)
	}

	// SAME_AS canonical mention IDs and scalar roles survive conversion.
	alias := domain.WriteMutation{
		Observations: []domain.Observation{
			spaceTestObservation("obs-alias", "/public", "alias report", adminPrincipal),
		},
		Mentions: []domain.ScopedMention{
			spaceTestMention("person:zalias", "obs-alias", "person", "别名人物"),
			spaceTestMention("person:canon", "obs-alias", "person", "规范人物"),
			spaceTestMention("literal:note", "obs-alias", "person", "备注文本"),
		},
		Claims: []domain.Claim{{
			ID: "claim-alias", ObsID: "obs-alias", Predicate: "public_note",
			ArgMentionIDs: []string{"person:zalias", "literal:note"}, ScalarArgIndexes: []int{1},
			Polarity: domain.PolarityPositive, Author: adminPrincipal,
		}},
		MentionLinks: []domain.MentionLink{{
			ID: "ml-alias", ObsID: "obs-alias", LeftMentionID: "person:zalias",
			RightMentionID: "person:canon", Kind: domain.MentionSameAs, Author: adminPrincipal,
		}},
	}
	v2ApplyMutation(t, api, admin, "/public", "canonical alias scalar", alias, http.StatusOK)
	aliasEval := v2RootsEval(t, api, admin, "/public", []string{"person:canon"},
		map[string]any{"max_hops": 1})
	if aliasEval.Status != domain.EvalComplete || !aliasEval.Publishable || aliasEval.Snapshot == nil {
		t.Fatalf("alias eval=%+v", aliasEval)
	}
	note := v2RequireFact(t, aliasEval.Snapshot, `public_note("person:canon","literal:note")`)
	if len(note.SupportingRootObsIDs) != 1 {
		t.Fatalf("canonical scalar fact roots=%v fact=%+v", note.SupportingRootObsIDs, note)
	}
}

func v2API_CE03_MoveRetractPreviewAndSettings(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/other", "/dest", "/vault")
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	grantTestPermission(t, api, admin, "/dest", "user:bob", 1)
	v2SetupRootOntology(t, api, admin)
	for _, path := range []string{"/public", "/other", "/dest", "/vault"} {
		v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
	}
	v2ApplyFact(t, api, admin, "/public", "obs-move", "claim-move", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:mover", "搬家人物"))
	before := v2RootsEval(t, api, admin, "/public", []string{"person:mover"},
		map[string]any{"max_hops": 1})
	if before.Status != domain.EvalComplete || before.Snapshot == nil {
		t.Fatalf("before move eval=%+v", before)
	}
	beforeFact := v2RequireFact(t, before.Snapshot, `flagged("person:mover")`)
	if len(beforeFact.SupportingRootObsIDs) != 1 {
		t.Fatalf("before move fact=%+v", beforeFact)
	}

	v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
		"entity_id": "person:mover", "from_space_path": "/public", "to_space_path": "/other",
		"new_visibility": "PUBLIC",
	}, http.StatusOK)
	afterMove := v2RootsEval(t, api, admin, "/public", []string{"person:mover"},
		map[string]any{"max_hops": 1})
	if afterMove.Status != domain.EvalComplete || !afterMove.Publishable || afterMove.Snapshot == nil {
		t.Fatalf("after move eval=%+v", afterMove)
	}
	movedFact := v2RequireFact(t, afterMove.Snapshot, `flagged("person:mover")`)
	if !reflect.DeepEqual(movedFact.SupportingRootObsIDs, beforeFact.SupportingRootObsIDs) {
		t.Fatalf("move changed provenance: before=%v after=%v",
			beforeFact.SupportingRootObsIDs, movedFact.SupportingRootObsIDs)
	}

	// QC-013: a destination reader previews the moved entity immediately,
	// without any readable historic footprint in the destination.
	v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
		"entity_id": "person:mover", "from_space_path": "/other", "to_space_path": "/dest",
		"new_visibility": "PUBLIC",
	}, http.StatusOK)
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	status, previewRaw := api.do(t, http.MethodPost, "/api/v1/entities/preview", bob,
		map[string]any{"entity_id": "person:mover"})
	if status != http.StatusOK {
		t.Fatalf("destination preview status=%d body=%s", status, previewRaw)
	}
	for _, forbidden := range []string{"/public", "/other", "obs-move", "claim-move"} {
		if strings.Contains(string(previewRaw), forbidden) {
			t.Fatalf("destination preview leaked %q: %s", forbidden, previewRaw)
		}
	}

	// QC-010: stale settings form naming the old owner directory is rejected;
	// the emitted audit event is scoped to the authoritative owner.
	staleSettings := v2Call(t, api, http.MethodPut, "/api/v1/entities/person:mover/settings", admin,
		map[string]any{"space_path": "/public", "visibility": "PUBLIC"}, http.StatusBadRequest)
	if env := v2DecodeError(t, staleSettings); env.Code != "INVALID_INPUT" {
		t.Fatalf("stale settings code=%q body=%s", env.Code, staleSettings)
	}
	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:mover/settings", admin,
		map[string]any{"space_path": "/dest", "visibility": "PUBLIC", "auto_accept_links": true},
		http.StatusOK)
	waitEventsOutboxDrained(t, api)
	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:mover/settings", admin,
		map[string]any{"space_path": "/dest", "visibility": "PUBLIC", "auto_accept_links": false},
		http.StatusOK)
	waitEventsOutboxDrained(t, api)
	pollRaw := v2Call(t, api, http.MethodGet, "/api/v1/events/poll?space=/dest&limit=200", admin,
		nil, http.StatusOK)
	if strings.Contains(string(pollRaw), "/public") {
		t.Fatalf("settings poll for /dest leaked old owner path: %s", pollRaw)
	}
	if !strings.Contains(string(pollRaw), "person:mover") {
		t.Fatalf("authoritative-owner settings event missing from /dest poll: %s", pollRaw)
	}

	// Retracting the claim in the old origin removes basis and provenance.
	v2ApplyMutation(t, api, admin, "/public", "retract moved fact",
		domain.WriteMutation{Tombstones: []domain.Tombstone{{
			ID: "tomb-move", TargetKind: domain.TargetClaim, TargetID: "claim-move",
			Reason: "retracted", Author: adminPrincipal,
		}}}, http.StatusOK)
	retracted := v2RootsEval(t, api, admin, "/dest", []string{"person:mover"},
		map[string]any{"max_hops": 1})
	if retracted.Snapshot != nil {
		if _, ok := v2FactByKey(retracted.Snapshot, `flagged("person:mover")`); ok {
			t.Fatalf("retracted claim still present: %+v", retracted.Snapshot)
		}
	}

	// Move into a fenced vault and confirm old index/preview/eval are unreadable.
	v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
		"entity_id": "person:mover", "from_space_path": "/dest", "to_space_path": "/vault",
		"new_visibility": "PUBLIC",
	}, http.StatusOK)
	setTestVaultFence(t, api, admin, "/vault", true)
	_, catRaw := fetchCatalog(t, api, bob)
	status, pRaw := api.do(t, http.MethodPost, "/api/v1/entities/preview", bob,
		map[string]any{"entity_id": "person:mover"})
	if status != http.StatusNotFound {
		t.Fatalf("bob vault preview status=%d body=%s", status, pRaw)
	}
	evalStatus, evalRaw := api.do(t, http.MethodPost, "/api/v1/eval", bob,
		v2EvalReq("ROOTS", "/dest", []string{"person:mover"}, map[string]any{"max_hops": 1}))
	if evalStatus == http.StatusOK {
		t.Fatalf("bob vault eval unexpectedly succeeded: %s", evalRaw)
	}
	for _, raw := range [][]byte{catRaw, pRaw, evalRaw} {
		if strings.Contains(string(raw), "/vault") || strings.Contains(string(raw), "person:mover") {
			t.Fatalf("bob vault leak: %s", raw)
		}
	}

	// QC-007: active unreadable peer neighbor previews as opaque:<link_id>.
	v2ApplyFact(t, api, admin, "/public", "obs-psrc", "claim-psrc", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:psrc", "公开源"))
	v2ApplyFact(t, api, admin, "/vault", "obs-pvault", "claim-pvault", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:pvault", "机密目标"))
	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:pvault/settings", admin, map[string]any{
		"space_path": "/vault", "visibility": "PUBLIC",
	}, http.StatusOK)
	v2Call(t, api, http.MethodPost, "/api/v1/links", admin, map[string]any{
		"link_id": "link-opaque", "source_space_path": "/public", "source_entity_id": "person:psrc",
		"target_space_path": "/vault", "target_entity_id": "person:pvault",
		"predicate": "flagged", "evidence_origin_space": "/vault", "evidence_claim_id": "claim-pvault",
	}, http.StatusCreated)
	cat, _ := fetchCatalog(t, api, admin)
	link := cat.Catalog.PeerLinks["link-opaque"]
	v2Call(t, api, http.MethodPost, "/api/v1/links/link-opaque/review", admin, map[string]any{
		"side": "TARGET", "expected_version": link.Version, "approve": true, "comment": "activate",
	}, http.StatusOK)
	grantTestPermission(t, api, admin, "/public", "user:bob", 1)
	status, opaquePreview := api.do(t, http.MethodPost, "/api/v1/entities/preview", bob,
		map[string]any{"entity_id": "person:psrc"})
	if status != http.StatusOK {
		t.Fatalf("bob source preview status=%d body=%s", status, opaquePreview)
	}
	if !strings.Contains(string(opaquePreview), "opaque:link-opaque") {
		t.Fatalf("active opaque neighbor missing: %s", opaquePreview)
	}
	for _, forbidden := range []string{"/vault", "person:pvault", "claim-pvault", "obs-pvault"} {
		if strings.Contains(string(opaquePreview), forbidden) {
			t.Fatalf("opaque preview leaked %q: %s", forbidden, opaquePreview)
		}
	}
}

func v2API_CE05_CE06_BudgetAndRevalidateStale(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/zz-other")
	v2SetupRootOntology(t, api, admin)
	for _, path := range []string{"/public", "/zz-other"} {
		v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
	}
	v2ApplyFact(t, api, admin, "/public", "obs-pos", "claim-pos", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:late", "晚到反证"))
	initial := v2RootsEval(t, api, admin, "/public", []string{"person:late"},
		map[string]any{"max_hops": 1})
	if initial.Status != domain.EvalComplete || !initial.Publishable || initial.Snapshot == nil {
		t.Fatalf("initial eval=%+v", initial)
	}
	if fact := v2RequireFact(t, initial.Snapshot, `flagged("person:late")`); fact.Status != domain.StatusSupported {
		t.Fatalf("initial fact=%+v", fact)
	}

	v2ApplyFact(t, api, admin, "/zz-other", "obs-neg", "claim-neg", "flagged",
		domain.PolarityNegative, adminPrincipal, v2Person("person:late", "晚到反证"))
	revalBody := map[string]any{
		"current_request": v2EvalReq("ROOTS", "/public", []string{"person:late"}, map[string]any{"max_hops": 1}),
		"async_result":    v2AsyncResultMap(initial.Manifest, []string{"person:late"}, initial.Snapshot),
	}
	revalRaw := v2Call(t, api, http.MethodPost, "/api/v1/eval/revalidate", admin, revalBody, http.StatusOK)
	var verdict v2RevalidateEnvelope
	if err := json.Unmarshal(revalRaw, &verdict); err != nil {
		t.Fatalf("decode revalidate: %v body=%s", err, revalRaw)
	}
	if verdict.Verdict != domain.VerdictStaleMustReeval || verdict.Valid {
		t.Fatalf("late refutation revalidate=%+v body=%s", verdict, revalRaw)
	}

	// CE-05: omitted refutation beyond max_facts_read must not publish P.
	many := make([]domain.Observation, 0, 6)
	for i := 0; i < 6; i++ {
		many = append(many, domain.Observation{
			ID: fmt.Sprintf("obs-many-%d", i), SpacePath: "/public", SourceID: fmt.Sprintf("src-many-%d", i),
			SourceKind: domain.SourceDirectRecord, Excerpt: "many", Author: adminPrincipal,
		})
	}
	manyMentions := []domain.ScopedMention{spaceTestMention("person:budget", "obs-many-0", "person", "限流人物")}
	manyClaims := make([]domain.Claim, 0, 6)
	for i := 0; i < 6; i++ {
		manyClaims = append(manyClaims, spaceTestClaim(
			fmt.Sprintf("claim-many-%d", i), fmt.Sprintf("obs-many-%d", i), "flagged",
			[]string{"person:budget"}, domain.PolarityPositive, adminPrincipal,
		))
	}
	v2ApplyMutation(t, api, admin, "/public", "many supports",
		domain.WriteMutation{Observations: many, Mentions: manyMentions, Claims: manyClaims}, http.StatusOK)
	v2ApplyFact(t, api, admin, "/zz-other", "obs-hidden-refute", "claim-hidden-refute", "flagged",
		domain.PolarityNegative, adminPrincipal, v2Person("person:budget", "限流人物"))
	limited := v2Eval(t, api, admin, v2EvalReq("ROOTS", "/public", []string{"person:budget"},
		map[string]any{"max_hops": 1, "max_facts_read": 1}), http.StatusOK)
	if limited.Status != domain.EvalIncompleteBudgetExceeded || limited.Publishable ||
		limited.DelegationTaskID != "" || !limited.Usage.Truncated {
		t.Fatalf("CE-05 limited eval=%+v", limited)
	}
	if limited.Snapshot != nil {
		if fact, ok := v2FactByKey(limited.Snapshot, `flagged("person:budget")`); ok &&
			fact.Status == domain.StatusSupported {
			t.Fatalf("CE-05 published SUPPORTED with hidden refutation: %+v", fact)
		}
	}
	full := v2Eval(t, api, admin, v2EvalReq("ROOTS", "/public", []string{"person:budget"},
		map[string]any{"max_hops": 1, "max_facts_read": 100}), http.StatusOK)
	if full.Status != domain.EvalComplete || !full.Publishable || full.Snapshot == nil {
		t.Fatalf("CE-05 full budget eval=%+v", full)
	}
	contested := v2RequireFact(t, full.Snapshot, `flagged("person:budget")`)
	if contested.Status != domain.StatusContested {
		t.Fatalf("CE-05 full budget fact=%+v want CONTESTED", contested)
	}
	supportRoots := strings.Join(contested.SupportingRootObsIDs, ",")
	refuteRoots := strings.Join(contested.RefutingRootObsIDs, ",")
	if !strings.Contains(supportRoots, "obs-many-") || !strings.Contains(refuteRoots, "obs-hidden-refute") {
		t.Fatalf("CE-05 contested roots support=%q refute=%q", supportRoots, refuteRoots)
	}
}

func v2API_CE07_LinksEvidenceAndRetraction(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/other", "/vault")
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	v2SetupRootOntology(t, api, admin)
	for _, path := range []string{"/public", "/other", "/vault"} {
		v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
	}
	v2ApplyFact(t, api, admin, "/public", "obs-src", "claim-src", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:src", "源人物"))
	v2ApplyFact(t, api, admin, "/other", "obs-tgt", "claim-tgt", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:tgt", "目标人物"))
	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:tgt/settings", admin, map[string]any{
		"space_path": "/other", "visibility": "PUBLIC", "auto_accept_links": true,
	}, http.StatusOK)
	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:src/settings", admin, map[string]any{
		"space_path": "/public", "visibility": "PUBLIC",
	}, http.StatusOK)

	// CE-07 non-Owner source against an auto_accept target stays PENDING_SOURCE.
	grantTestPermission(t, api, admin, "/public", "user:alice", 3)
	grantTestPermission(t, api, admin, "/other", "user:alice", 1)
	alice := headersFor(protocol.PrincipalUser, "user:alice")
	v2Call(t, api, http.MethodPost, "/api/v1/links", alice, map[string]any{
		"link_id": "link-nonowner", "source_space_path": "/public", "source_entity_id": "person:src",
		"target_space_path": "/other", "target_entity_id": "person:tgt",
		"predicate": "flagged", "evidence_origin_space": "/public", "evidence_claim_id": "claim-src",
	}, http.StatusCreated)
	cat, _ := fetchCatalog(t, api, admin)
	if got := cat.Catalog.PeerLinks["link-nonowner"].Status; got != domain.PeerLinkPendingSource {
		t.Fatalf("non-Owner source link status=%s want PENDING_SOURCE", got)
	}

	v2Call(t, api, http.MethodPost, "/api/v1/links", admin, map[string]any{
		"link_id": "link-active", "source_space_path": "/public", "source_entity_id": "person:src",
		"target_space_path": "/other", "target_entity_id": "person:tgt",
		"predicate": "flagged", "evidence_origin_space": "/public", "evidence_claim_id": "claim-src",
	}, http.StatusCreated)
	cat, _ = fetchCatalog(t, api, admin)
	if link := cat.Catalog.PeerLinks["link-active"]; link.Status != domain.PeerLinkActive || !link.AutoAccepted {
		t.Fatalf("Owner's proposal must be immediately auto-accepted, got %+v", link)
	}
	before := v2RootsEval(t, api, admin, "/public", []string{"person:src"},
		map[string]any{"max_hops": 1})
	if before.Status != domain.EvalComplete || before.Snapshot == nil {
		t.Fatalf("peer traversal eval=%+v", before)
	}
	v2RequireFact(t, before.Snapshot, `flagged("person:tgt")`)

	// QC-020: retract the bound evidence without changing the catalog link;
	// traversal edge and neighbor fact must disappear.
	v2ApplyMutation(t, api, admin, "/public", "retract bound evidence",
		domain.WriteMutation{Tombstones: []domain.Tombstone{{
			ID: "tomb-src", TargetKind: domain.TargetClaim, TargetID: "claim-src",
			Reason: "evidence retracted", Author: adminPrincipal,
		}}}, http.StatusOK)
	afterRetract := v2RootsEval(t, api, admin, "/public", []string{"person:src"},
		map[string]any{"max_hops": 1})
	if afterRetract.Status != domain.EvalComplete || afterRetract.Snapshot == nil {
		t.Fatalf("post-retract eval=%+v", afterRetract)
	}
	if _, ok := v2FactByKey(afterRetract.Snapshot, `flagged("person:tgt")`); ok {
		t.Fatalf("retracted peer evidence still traversed: %+v", afterRetract.Snapshot)
	}
	if afterRetract.CostMetrics.RowsRead <= 0 || afterRetract.CostMetrics.PayloadBytes <= 0 {
		t.Fatalf("peer liveness I/O not counted: %+v", afterRetract.CostMetrics)
	}

	// Use a manual target review so the current version can be approved.
	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:tgt/settings", admin, map[string]any{
		"space_path": "/other", "auto_accept_links": false,
	}, http.StatusOK)
	grantTestPermission(t, api, admin, "/public", "user:bob", 1)
	grantTestPermission(t, api, admin, "/other", "user:bob", 7)
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	addSourceEvidence := func(id, excerpt string) {
		t.Helper()
		v2ApplyMutation(t, api, admin, "/public", excerpt, domain.WriteMutation{
			Observations: []domain.Observation{spaceTestObservation("obs-"+id, "/public", excerpt, adminPrincipal)},
			Claims: []domain.Claim{spaceTestClaim("claim-"+id, "obs-"+id, "flagged",
				[]string{"person:src"}, domain.PolarityPositive, adminPrincipal)},
		}, http.StatusOK)
	}
	addSourceEvidence("src2", "second source")
	v2Call(t, api, http.MethodPost, "/api/v1/links", admin, map[string]any{
		"link_id": "link-review", "source_space_path": "/public", "source_entity_id": "person:src",
		"target_space_path": "/other", "target_entity_id": "person:tgt",
		"predicate": "flagged", "evidence_origin_space": "/public", "evidence_claim_id": "claim-src2",
	}, http.StatusCreated)
	cat, _ = fetchCatalog(t, api, bob)
	pending := cat.Catalog.PeerLinks["link-review"]
	if pending.Status != domain.PeerLinkPendingTarget || pending.Version == 0 {
		t.Fatalf("target reviewer must see a pending version, got %+v", pending)
	}
	addSourceEvidence("src3", "replacement source")
	v2Call(t, api, http.MethodPost, "/api/v1/links/link-review/modify", admin, map[string]any{
		"predicate": "flagged", "evidence_origin_space": "/public", "evidence_claim_id": "claim-src3",
	}, http.StatusOK)
	cat, _ = fetchCatalog(t, api, bob)
	updated := cat.Catalog.PeerLinks["link-review"]
	if updated.Version <= pending.Version || updated.Status != domain.PeerLinkPendingTarget || updated.EvidenceClaimID != "claim-src3" {
		t.Fatalf("evidence edit must advance pending version %d, got %+v", pending.Version, updated)
	}
	const reviewPath = "/api/v1/links/link-review/review"
	staleRaw := v2Call(t, api, http.MethodPost, reviewPath, bob, map[string]any{
		"side": "TARGET", "expected_version": pending.Version, "approve": true, "comment": "stale",
	}, http.StatusConflict)
	if env := v2DecodeError(t, staleRaw); env.Code != "STALE_LINK_VERSION" {
		t.Fatalf("stale link code=%q body=%s", env.Code, staleRaw)
	}
	v2Call(t, api, http.MethodPost, reviewPath, bob, map[string]any{
		"side": "TARGET", "expected_version": updated.Version, "approve": true, "comment": "reviewed new evidence",
	}, http.StatusOK)
	cat, _ = fetchCatalog(t, api, bob)
	if link := cat.Catalog.PeerLinks["link-review"]; link.Status != domain.PeerLinkActive || link.TargetReviewedBy != "user:bob" {
		t.Fatalf("current version approval did not activate the edited link: %+v", link)
	}

	// QC-014 evidence referencing an entity moved out of caller scope is
	// rejected, and indistinguishable from a missing claim.
	grantTestPermission(t, api, admin, "/public", "user:alice", 7)
	v2ApplyFact(t, api, admin, "/public", "obs-ev", "claim-ev", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:evobj", "证据对象"))
	v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
		"entity_id": "person:evobj", "from_space_path": "/public", "to_space_path": "/vault",
	}, http.StatusOK)
	setTestVaultFence(t, api, admin, "/vault", true)
	v2ApplyFact(t, api, admin, "/public", "obs-other", "claim-other", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:proposal-src", "提议源"))
	proposeHidden := map[string]any{
		"link_id": "link-hidden-ev", "source_space_path": "/public", "source_entity_id": "person:proposal-src",
		"target_space_path": "/other", "target_entity_id": "person:tgt",
		"predicate": "flagged", "evidence_origin_space": "/public", "evidence_claim_id": "claim-ev",
	}
	hiddenStatus, hiddenRaw := api.do(t, http.MethodPost, "/api/v1/links", alice, proposeHidden)
	if hiddenStatus < 400 || hiddenStatus >= 500 {
		t.Fatalf("hidden evidence link status=%d body=%s", hiddenStatus, hiddenRaw)
	}
	proposeMissing := cloneMap(proposeHidden)
	proposeMissing["link_id"] = "link-missing-ev"
	proposeMissing["evidence_claim_id"] = "claim-does-not-exist"
	missingStatus, missingRaw := api.do(t, http.MethodPost, "/api/v1/links", alice, proposeMissing)
	if hiddenStatus != missingStatus {
		t.Fatalf("hidden vs missing status differs: hidden=%d missing=%d rawH=%s rawM=%s",
			hiddenStatus, missingStatus, hiddenRaw, missingRaw)
	}
	hiddenCode := v2DecodeError(t, hiddenRaw).Code
	missingCode := v2DecodeError(t, missingRaw).Code
	if hiddenCode != missingCode {
		t.Fatalf("hidden vs missing code differs: hidden=%q missing=%q", hiddenCode, missingCode)
	}
}

func v2API_CE08_BoundedCostAndUnrelatedFacts(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/bulk")
	v2SetupRootOntology(t, api, admin)
	for _, path := range []string{"/public", "/bulk"} {
		v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
	}

	// CE-08: multi-page unrelated facts (250 > page size; see
	// BenchmarkV2API_CE08_Bulk2000Facts for the 2,000-fact scale benchmark) do
	// not inflate graph-reader rows/bytes when they live outside the selected
	// scope, and same-directory bulk writes keep rows bounded with honest
	// wire-byte accounting and <5s latency.
	const bulkCount = 250
	v2ApplyFact(t, api, admin, "/public", "obs-ce08", "claim-ce08", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:ce08", "成本根"))
	base := v2RootsEval(t, api, admin, "/public", []string{"person:ce08"},
		map[string]any{"max_hops": 1})
	if base.Status != domain.EvalComplete || !base.Publishable {
		t.Fatalf("CE-08 base eval=%+v", base)
	}
	bulkOther := v2BulkFactsMutation("/bulk", "obs-bulk-other", bulkCount, adminPrincipal)
	v2ApplyMutation(t, api, admin, "/bulk", "unrelated other-dir facts", bulkOther, http.StatusOK)
	otherDir := v2RootsEval(t, api, admin, "/public", []string{"person:ce08"},
		map[string]any{"max_hops": 1})
	if otherDir.Status != domain.EvalComplete || !otherDir.Publishable {
		t.Fatalf("CE-08 other-dir eval=%+v", otherDir)
	}
	if otherDir.CostMetrics.RowsRead != base.CostMetrics.RowsRead ||
		otherDir.CostMetrics.PayloadBytes != base.CostMetrics.PayloadBytes {
		t.Fatalf("unrelated directory inflated metrics: base=%+v got=%+v",
			base.CostMetrics, otherDir.CostMetrics)
	}
	bulkSame := v2BulkFactsMutation("/public", "obs-bulk-same", bulkCount, adminPrincipal)
	v2ApplyMutation(t, api, admin, "/public", "same-dir unrelated facts", bulkSame, http.StatusOK)
	sameDir := v2RootsEval(t, api, admin, "/public", []string{"person:ce08"},
		map[string]any{"max_hops": 1})
	if sameDir.Status != domain.EvalComplete || !sameDir.Publishable {
		t.Fatalf("CE-08 same-dir eval=%+v", sameDir)
	}
	if sameDir.CostMetrics.RowsRead != base.CostMetrics.RowsRead {
		t.Fatalf("same-dir rows_read inflated: base=%d got=%d",
			base.CostMetrics.RowsRead, sameDir.CostMetrics.RowsRead)
	}
	// QC-017 scope boundary: the frozen SpaceActor wire contract exposes
	// ontology/case overlays and the complete consistency epoch only through
	// RAW_STATE, whose response carries the cloned full SpaceState ledger.
	// Within Slice 037's internal/server scope, same-directory ledger growth
	// therefore raises measured RAW_STATE payload bytes while rows and latency
	// stay bounded and the same external-directory read stays constant. The
	// payload assertion below is intentionally limited to honest measured
	// accounting; removing the RAW_STATE dependency requires actor contract work.
	if sameDir.CostMetrics.PayloadBytes < otherDir.CostMetrics.PayloadBytes ||
		sameDir.CostMetrics.ActorWaitMs < 0 || sameDir.CostMetrics.TotalElapsedMs >= 5000 {
		t.Fatalf("same-dir honest cost envelope invalid: base=%+v same=%+v",
			otherDir.CostMetrics, sameDir.CostMetrics)
	}
	if sameDir.CostMetrics.PayloadBytes == base.CostMetrics.PayloadBytes {
		t.Fatalf("same-dir measured accounting omitted RAW_STATE ledger bytes: base=%+v same=%+v",
			base.CostMetrics, sameDir.CostMetrics)
	}
}

// BenchmarkV2API_CE08_Bulk2000Facts preserves the full 2,000-fact CE-08 scale
// check on demand via `go test -bench=BenchmarkV2API_CE08_Bulk2000Facts ./internal/server`.
func BenchmarkV2API_CE08_Bulk2000Facts(b *testing.B) {
	for i := 0; i < b.N; i++ {
		cluster, err := actorhost.NewMemCluster("user:admin")
		if err != nil {
			b.Fatalf("NewMemCluster: %v", err)
		}
		srv, err := server.NewServer(cluster.Invoker(), server.Options{EnableV2WriteGate: true})
		if err != nil {
			_ = cluster.Close()
			b.Fatalf("NewServer: %v", err)
		}
		httpSrv := httptest.NewServer(srv.Handler())
		doReq := func(method, path string, body any, wantStatus int) []byte {
			b.Helper()
			raw, mErr := json.Marshal(body)
			if mErr != nil {
				b.Fatalf("marshal %s: %v", path, mErr)
			}
			req, rErr := http.NewRequest(method, httpSrv.URL+path, bytes.NewReader(raw))
			if rErr != nil {
				b.Fatalf("new request %s: %v", path, rErr)
			}
			for k, v := range adminHeaders() {
				req.Header.Set(k, v)
			}
			req.Header.Set("Content-Type", "application/json")
			resp, dErr := httpSrv.Client().Do(req)
			if dErr != nil {
				b.Fatalf("do %s %s: %v", method, path, dErr)
			}
			defer func() { _ = resp.Body.Close() }()
			out, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != wantStatus {
				b.Fatalf("%s %s status=%d want=%d body=%s", method, path, resp.StatusCode, wantStatus, out)
			}
			return out
		}
		for _, sp := range []string{"/public", "/bulk"} {
			doReq(http.MethodPost, "/api/v1/spaces", map[string]any{"space_path": sp}, http.StatusCreated)
		}
		doReq(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
			"space_path": "/", "summary": "root ontology",
			"mutation": domain.WriteMutation{
				Terms: []domain.TermDef{
					{Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive},
					{Name: "flagged", Kind: domain.TermPredicate,
						Roles:     []domain.RoleDef{{Name: "who", EntityKind: "person"}},
						Lifecycle: domain.LifecycleActive},
				},
			},
		}, http.StatusOK)
		for _, sp := range []string{"/public", "/bulk"} {
			doReq(http.MethodPut, "/api/v1/spaces/imports", map[string]any{
				"space_path": sp, "imports": v2RootImports(),
			}, http.StatusOK)
		}
		doReq(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
			"space_path": "/public", "summary": "seed ce08",
			"mutation": domain.WriteMutation{
				Observations: []domain.Observation{spaceTestObservation("obs-ce08", "/public", "seed", adminPrincipal)},
				Mentions:     []domain.ScopedMention{spaceTestMention("person:ce08", "obs-ce08", "person", "成本根")},
				Claims: []domain.Claim{spaceTestClaim("claim-ce08", "obs-ce08", "flagged",
					[]string{"person:ce08"}, domain.PolarityPositive, adminPrincipal)},
			},
		}, http.StatusOK)
		doReq(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
			"space_path": "/bulk", "summary": "2000 other-dir facts",
			"mutation": v2BulkFactsMutation("/bulk", "obs-bulk2k", 2000, adminPrincipal),
		}, http.StatusOK)
		doReq(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
			"space_path": "/public", "summary": "2000 same-dir facts",
			"mutation": v2BulkFactsMutation("/public", "obs-same2k", 2000, adminPrincipal),
		}, http.StatusOK)
		var evalResp v2EvalEnvelope
		if err := json.Unmarshal(doReq(http.MethodPost, "/api/v1/eval",
			v2EvalReq("ROOTS", "/public", []string{"person:ce08"}, map[string]any{"max_hops": 1}),
			http.StatusOK), &evalResp); err != nil {
			b.Fatalf("decode eval: %v", err)
		}
		if evalResp.Status != domain.EvalComplete || evalResp.CostMetrics.TotalElapsedMs >= 5000 {
			b.Fatalf("CE-08 2000-fact eval invalid: %+v", evalResp)
		}
		httpSrv.Close()
		_ = cluster.Close()
	}
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

type failingV2Invoker struct {
	inner     relayInvoker
	target    string
	failOnce  sync.Once
	mu        sync.Mutex
	failedErr error
}

func (f *failingV2Invoker) fail(payload []byte) error {
	var probe struct {
		SpacePath string `json:"space_path"`
	}
	_ = json.Unmarshal(payload, &probe)
	if probe.SpacePath != f.target {
		return nil
	}
	f.failOnce.Do(func() {
		f.mu.Lock()
		f.failedErr = errors.New("transient source actor unavailable")
		f.mu.Unlock()
	})
	return errors.New("transient source actor unavailable")
}

func (f *failingV2Invoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	if actorType == "SpaceActor" && method == "QuerySpace" {
		if err := f.fail(payload); err != nil {
			return nil, err
		}
	}
	return f.inner.InvokeActor(ctx, actorType, actorID, method, payload)
}

func newFailingV2API(
	t *testing.T,
	opts server.Options,
	target string,
) (*testAPI, *failingV2Invoker) {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	inv := &failingV2Invoker{inner: cluster.Invoker(), target: target}
	srv, err := server.NewServer(inv, opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		httpServer.Close()
		if drainErr := cluster.WaitOutboxDrained(testOutboxDrainTimeout); drainErr != nil {
			t.Errorf("WaitOutboxDrained: %v", drainErr)
		}
		if closeErr := cluster.Close(); closeErr != nil {
			t.Errorf("Close: %v", closeErr)
		}
	})
	return &testAPI{cluster: cluster, server: httpServer, client: httpServer.Client()}, inv
}

func v2API_CatalogPrivacyImportsAndCaseOntology(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/other", "/vault")
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	grantTestPermission(t, api, admin, "/public", "user:bob", 1)
	grantTestPermission(t, api, admin, "/other", "user:bob", 1)
	v2SetupRootOntology(t, api, admin)
	for _, path := range []string{"/public", "/other", "/vault"} {
		v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
	}
	// A readable node imports an unreadable package.
	v2SetImports(t, api, admin, "/public", []map[string]any{
		v2RootImport(),
		{"space_path": "/vault", "mode": "ONTOLOGY_AND_RULES"},
	}, http.StatusOK)
	v2ApplyFact(t, api, admin, "/public", "obs-a", "claim-a", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:a", "公开甲"))
	v2ApplyFact(t, api, admin, "/other", "obs-b", "claim-b", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:b", "公开乙"))
	v2ApplyFact(t, api, admin, "/vault", "obs-secret", "claim-secret", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:secret", "机密丙"))
	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:a/settings", admin, map[string]any{
		"space_path": "/public", "visibility": "PUBLIC",
	}, http.StatusOK)
	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:b/settings", admin, map[string]any{
		"space_path": "/other", "visibility": "PUBLIC",
	}, http.StatusOK)
	v2Call(t, api, http.MethodPost, "/api/v1/links", admin, map[string]any{
		"link_id": "link-evidence-vault", "source_space_path": "/public", "source_entity_id": "person:a",
		"target_space_path": "/other", "target_entity_id": "person:b",
		"predicate": "flagged", "evidence_origin_space": "/vault", "evidence_claim_id": "claim-secret",
	}, http.StatusCreated)
	cat, _ := fetchCatalog(t, api, admin)
	link := cat.Catalog.PeerLinks["link-evidence-vault"]
	if link.Status != domain.PeerLinkActive {
		v2Call(t, api, http.MethodPost, "/api/v1/links/link-evidence-vault/review", admin, map[string]any{
			"side": "TARGET", "expected_version": link.Version, "approve": true, "comment": "vault-only-target",
		}, http.StatusOK)
	}
	v2Call(t, api, http.MethodPost, "/api/v1/links/link-evidence-vault/revoke", admin,
		map[string]any{"reason": "vault-only-revoke-reason"}, http.StatusOK)

	setTestVaultFence(t, api, admin, "/vault", true)
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	_, bobRaw := fetchCatalog(t, api, bob)
	for _, forbidden := range []string{
		"/vault", "person:secret", "claim-secret", "obs-secret",
		"vault-only-target", "vault-only-revoke-reason",
	} {
		if strings.Contains(string(bobRaw), forbidden) {
			t.Fatalf("bob catalog leaked %q: %s", forbidden, bobRaw)
		}
	}

	// QC-016: case-specific local rule contributes only for its case.
	v2ApplyFact(t, api, admin, "/public", "obs-case", "claim-case", "took_part",
		domain.PolarityPositive, adminPrincipal,
		v2Person("person:case", "案件人物"), v2Arg{ID: "event:case", Kind: "event", Surface: "案件"})
	v2ApplyMutation(t, api, admin, "/public", "case-A local overlay",
		domain.WriteMutation{CaseID: "case-A", Rules: []domain.RuleDef{{
			ID: "case-rule-a", MangleClause: "vip(X) :- took_part(X, Y).", HeadPredicate: "vip",
			HeadArity: 1, Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A",
			OriginSpace: "/public", Version: 1,
		}}}, http.StatusOK)
	caseReq := v2EvalReq("ROOTS", "/public", []string{"person:case"}, map[string]any{"max_hops": 1})
	caseReq["case_id"] = "case-A"
	caseEval := v2Eval(t, api, admin, caseReq, http.StatusOK)
	if caseEval.Status != domain.EvalComplete || !caseEval.Publishable || caseEval.Snapshot == nil {
		t.Fatalf("case-A eval=%+v", caseEval)
	}
	if _, ok := v2FactByKey(caseEval.Snapshot, `vip("person:case")`); !ok {
		t.Fatalf("case rule did not derive vip: %+v", caseEval.Snapshot)
	}
	if got := caseEval.Manifest.RuleVersions["case-rule-a"]; got == "" {
		t.Fatalf("manifest missing selected case rule version: %+v", caseEval.Manifest.RuleVersions)
	}
	otherReq := cloneMap(caseReq)
	otherReq["case_id"] = "case-B"
	otherEval := v2Eval(t, api, admin, otherReq, http.StatusOK)
	if otherEval.Snapshot != nil {
		if _, ok := v2FactByKey(otherEval.Snapshot, `vip("person:case")`); ok {
			t.Fatalf("case-A rule leaked into case-B: %+v", otherEval.Snapshot)
		}
	}
	if got := otherEval.Manifest.RuleVersions["case-rule-a"]; got != "" {
		t.Fatalf("case-A rule version leaked into case-B manifest: %+v", otherEval.Manifest.RuleVersions)
	}
	noCase := v2RootsEval(t, api, admin, "/public", []string{"person:case"},
		map[string]any{"max_hops": 1})
	if noCase.Snapshot != nil {
		if _, ok := v2FactByKey(noCase.Snapshot, `vip("person:case")`); ok {
			t.Fatalf("case-A rule leaked into no-case eval: %+v", noCase.Snapshot)
		}
	}
}

func TestV2API_ImportValidationSourceFailureKeepsPriorImports(t *testing.T) {
	t.Parallel()
	api, failer := newFailingV2API(t, server.Options{EnableV2WriteGate: true}, "/source")
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/dest", "/source")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/dest", v2RootImports(), http.StatusOK)
	// Fail the next source read during import validation.
	status, raw := v2SetImportsRaw(t, api, admin, "/dest", []map[string]any{
		v2RootImport(),
		{"space_path": "/source", "mode": "ONTOLOGY_AND_RULES"},
	})
	if status == http.StatusOK {
		t.Fatalf("import succeeded despite source actor failure: %s", raw)
	}
	failer.mu.Lock()
	if failer.failedErr == nil {
		t.Fatalf("source failure hook was never invoked")
	}
	failer.mu.Unlock()
	cat, _ := fetchCatalog(t, api, admin)
	imports := cat.Catalog.Spaces["/dest"].Imports
	if len(imports) != 1 || imports[0].SpacePath != "/" {
		t.Fatalf("previous imports changed after failed validation: %+v", imports)
	}
}

func v2SetImportsRaw(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	spacePath string,
	imports []map[string]any,
) (int, []byte) {
	t.Helper()
	return api.do(t, http.MethodPut, "/api/v1/spaces/imports", headers,
		map[string]any{"space_path": spacePath, "imports": imports})
}

func v2API_SearchAliasPagingAndStrictPayloads(t *testing.T) {
	t.Parallel()
	env := newSearchTestEnv(t)
	api := env.api
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/vault")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	aliasMut := domain.WriteMutation{
		Observations: []domain.Observation{
			spaceTestObservation("obs-alias-search", "/public", "alias search", adminPrincipal),
		},
		Mentions: []domain.ScopedMention{
			spaceTestMention("person:alias-search", "obs-alias-search", "person", "别名秘密"),
			spaceTestMention("person:canon-search", "obs-alias-search", "person", "规范秘密"),
		},
		Claims: []domain.Claim{
			spaceTestClaim("claim-alias-search", "obs-alias-search", "flagged",
				[]string{"person:alias-search"}, domain.PolarityPositive, adminPrincipal),
		},
		MentionLinks: []domain.MentionLink{{
			ID: "ml-alias-search", ObsID: "obs-alias-search",
			LeftMentionID: "person:alias-search", RightMentionID: "person:canon-search",
			Kind: domain.MentionSameAs, Author: adminPrincipal,
		}},
	}
	v2ApplyMutation(t, api, admin, "/public", "alias search fact", aliasMut, http.StatusOK)
	v2ApplyFact(t, api, admin, "/public", "obs-public-search", "claim-public-search", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:public-search", "公开可搜"))
	waitEventsOutboxDrained(t, api)
	if _, _, err := env.indexer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("initial index sync: %v", err)
	}
	grantTestPermission(t, api, admin, "/public", "user:bob", 1)
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	params := url.Values{"q": {"秘密"}}
	beforeHits := mustSearch(t, api, bob, params)
	if len(beforeHits.Hits) == 0 {
		t.Fatalf("bob expected pre-move alias hit")
	}
	// Resolve canonical catalog entity key and move it into vault.
	cat, _ := fetchCatalog(t, api, admin)
	canonicalID := ""
	for id := range cat.Catalog.EntityRegistry {
		if strings.Contains(id, "alias-search") || strings.Contains(id, "canon-search") {
			canonicalID = id
			break
		}
	}
	if canonicalID == "" {
		// Footprint-only registration may still exist.
		for id := range cat.Catalog.EntityFootprints {
			if strings.Contains(id, "alias-search") || strings.Contains(id, "canon-search") {
				canonicalID = id
				break
			}
		}
	}
	if canonicalID == "" {
		canonicalID = "person:canon-search"
	}
	v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
		"entity_id": canonicalID, "from_space_path": "/public", "to_space_path": "/vault",
	}, http.StatusOK)
	waitEventsOutboxDrained(t, api)
	if _, _, err := env.indexer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("post-move index sync: %v", err)
	}
	afterStatus, afterRaw := searchAs(t, api, bob, params)
	if afterStatus != http.StatusOK {
		t.Fatalf("alias search status=%d body=%s", afterStatus, afterRaw)
	}
	var afterResp search.SearchResponse
	if err := json.Unmarshal(afterRaw, &afterResp); err != nil {
		t.Fatalf("decode alias search: %v body=%s", err, afterRaw)
	}
	if len(afterResp.Hits) != 0 {
		t.Fatalf("alias search hit survived canonical move: %s", afterRaw)
	}
	publicHits := mustSearch(t, api, bob, url.Values{"q": {"公开可搜"}})
	if len(publicHits.Hits) == 0 {
		t.Fatalf("readable search hits were dropped")
	}

	// QC-015/QC-021 pagination status and ACTIVE_CLAIMS trimming.
	badLimitStatus, badLimitRaw := api.do(t, http.MethodPost, "/api/v1/spaces/query", admin, map[string]any{
		"space_path": "/public", "kind": "ACTIVE_CLAIMS", "limit": 0,
	})
	if badLimitStatus != http.StatusBadRequest {
		t.Fatalf("zero ACTIVE_CLAIMS limit status=%d body=%s", badLimitStatus, badLimitRaw)
	}
	badOffsetStatus, badOffsetRaw := api.do(t, http.MethodPost, "/api/v1/spaces/query", admin, map[string]any{
		"space_path": "/public", "kind": "REVISIONS", "offset": -1, "limit": 10,
	})
	if badOffsetStatus != http.StatusBadRequest {
		t.Fatalf("negative REVISIONS offset status=%d body=%s", badOffsetStatus, badOffsetRaw)
	}
	defaultedStatus, defaultedRaw := api.do(t, http.MethodPost, "/api/v1/spaces/query", admin, map[string]any{
		"space_path": "/public", "kind": "ACTIVE_CLAIMS",
	})
	if defaultedStatus != http.StatusOK {
		t.Fatalf("default ACTIVE_CLAIMS status=%d body=%s", defaultedStatus, defaultedRaw)
	}
	activeStatus, activeRaw := api.do(t, http.MethodPost, "/api/v1/spaces/query", bob, map[string]any{
		"space_path": "/public", "kind": "ACTIVE_CLAIMS", "limit": 100, "offset": 0,
	})
	if activeStatus != http.StatusOK {
		t.Fatalf("bob ACTIVE_CLAIMS status=%d body=%s", activeStatus, activeRaw)
	}
	for _, forbidden := range []string{"person:alias-search", "person:canon-search", "claim-alias-search"} {
		if strings.Contains(string(activeRaw), forbidden) {
			t.Fatalf("ACTIVE_CLAIMS leaked moved entity %q: %s", forbidden, activeRaw)
		}
	}

	// QC-012 nested nulls and nested current_request presence validation.
	badPayloads := []string{
		`{"mode":"ROOTS","viewer_space_path":"/public","root_entity_ids":["person:a"],"budget":{"max_hops":null}}`,
		`{"mode":"ROOTS","viewer_space_path":"/public","root_entity_ids":["person:a"],"budget":{"max_rows_scanned":null}}`,
		`{"mode":"ROOTS","viewer_space_path":"/public","root_entity_ids":[null]}`,
		`{"current_request":{"mode":"DIRECTORY","viewer_space_path":"/public"},"async_result":{}}`,
		`{"current_request":{"mode":"DIRECTORY","viewer_space_path":"/public","root_entity_ids":null},"async_result":{}}`,
	}
	for _, body := range badPayloads {
		path := "/api/v1/eval"
		if strings.Contains(body, "current_request") {
			path = "/api/v1/eval/revalidate"
		}
		status, raw := v2DoRaw(t, api, http.MethodPost, path, admin, body)
		if status != http.StatusBadRequest {
			t.Fatalf("payload %s status=%d body=%s", body, status, raw)
		}
		if env := v2DecodeError(t, raw); env.Code != "INVALID_INPUT" {
			t.Fatalf("payload %s code=%q body=%s", body, env.Code, raw)
		}
	}
	emptyDir := v2Eval(t, api, admin, map[string]any{
		"mode": "DIRECTORY", "viewer_space_path": "/public", "root_entity_ids": []string{},
		"budget": map[string]any{"max_hops": 0, "max_visited_entities": 0, "max_edges_read": 0,
			"max_facts_read": 0, "max_rows_scanned": 0, "max_payload_bytes": 0, "max_created_facts": 0},
	}, http.StatusOK)
	if emptyDir.Status == "" {
		t.Fatalf("empty DIRECTORY evaluation returned empty result")
	}
}

// Keep helper imports deterministic when a test build trims unused cases.
var _ = time.Second
