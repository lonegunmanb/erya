package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/lonegunmanb/erya/internal/server"
)

type v2ErrorEnvelope struct {
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Details json.RawMessage `json:"details"`
}

type v2EvalEnvelope struct {
	domain.UnionEvalResult
	CostMetrics server.EvalCostMetrics `json:"cost_metrics"`
}

type v2RevalidateEnvelope struct {
	Verdict domain.RevalidationVerdict `json:"verdict"`
	Valid   bool                       `json:"valid"`
}

type v2Arg struct {
	ID      string
	Kind    string
	Surface string
}

func v2Person(id, surface string) v2Arg {
	return v2Arg{ID: id, Kind: "person", Surface: surface}
}

func v2RootImport() map[string]any {
	return map[string]any{"space_path": "/", "mode": "ONTOLOGY_AND_RULES"}
}

func v2RootImports() []map[string]any {
	return []map[string]any{v2RootImport()}
}

func v2Call(
	t *testing.T,
	api *testAPI,
	method, path string,
	headers map[string]string,
	body any,
	wantStatus int,
) []byte {
	t.Helper()
	status, raw := api.do(t, method, path, headers, body)
	if status != wantStatus {
		t.Fatalf("%s %s status=%d body=%s want=%d", method, path, status, raw, wantStatus)
	}
	return raw
}

func v2DoRaw(
	t *testing.T,
	api *testAPI,
	method, path string,
	headers map[string]string,
	body string,
) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(
		context.Background(), method, api.server.URL+path, strings.NewReader(body),
	)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := api.client.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw := make([]byte, 0, 1024)
	buf := make([]byte, 512)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			raw = append(raw, buf[:n]...)
		}
		if readErr != nil {
			break
		}
	}
	return resp.StatusCode, raw
}

func v2DecodeError(t *testing.T, raw []byte) v2ErrorEnvelope {
	t.Helper()
	var env v2ErrorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode error envelope: %v body=%s", err, raw)
	}
	return env
}

func v2ApplyMutation(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	spacePath, summary string,
	mut domain.WriteMutation,
	wantStatus int,
) {
	t.Helper()
	raw := v2Call(t, api, http.MethodPost, "/api/v1/spaces/mutations", headers, map[string]any{
		"space_path": spacePath,
		"summary":    summary,
		"mutation":   mut,
	}, wantStatus)
	var resp struct {
		Accepted bool `json:"accepted"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode mutation response: %v body=%s", err, raw)
	}
	if !resp.Accepted {
		t.Fatalf("mutation rejected: body=%s", raw)
	}
	waitEventsOutboxDrained(t, api)
}

func v2FactMutation(
	spacePath, obsID, claimID, predicate string,
	pol domain.Polarity,
	author protocol.CallerPrincipal,
	args ...v2Arg,
) domain.WriteMutation {
	mentionIDs := make([]string, 0, len(args))
	mentions := make([]domain.ScopedMention, 0, len(args))
	for _, arg := range args {
		mentionIDs = append(mentionIDs, arg.ID)
		mentions = append(mentions, spaceTestMention(arg.ID, obsID, arg.Kind, arg.Surface))
	}
	return domain.WriteMutation{
		Observations: []domain.Observation{
			spaceTestObservation(obsID, spacePath, "excerpt "+obsID, author),
		},
		Mentions: mentions,
		Claims: []domain.Claim{
			spaceTestClaim(claimID, obsID, predicate, mentionIDs, pol, author),
		},
	}
}

func v2ApplyFact(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	spacePath, obsID, claimID, predicate string,
	pol domain.Polarity,
	author protocol.CallerPrincipal,
	args ...v2Arg,
) {
	t.Helper()
	v2ApplyMutation(t, api, headers, spacePath, "v2 fact "+claimID,
		v2FactMutation(spacePath, obsID, claimID, predicate, pol, author, args...),
		http.StatusOK)
}

func v2SetImports(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	spacePath string,
	imports []map[string]any,
	wantStatus int,
) []byte {
	t.Helper()
	return v2Call(t, api, http.MethodPut, "/api/v1/spaces/imports", headers,
		map[string]any{"space_path": spacePath, "imports": imports}, wantStatus)
}

func v2AsyncResultMap(manifest domain.SnapshotManifest, referenced []string, snapshot *domain.EvalSnapshot) map[string]any {
	body := map[string]any{
		"prior_manifest":        manifest,
		"referenced_entity_ids": referenced,
	}
	if snapshot != nil {
		copied := *snapshot
		if copied.Facts == nil {
			copied.Facts = map[string]domain.GroundedFact{}
		}
		if copied.OrderedFacts == nil {
			copied.OrderedFacts = []domain.GroundedFact{}
		}
		if copied.Mentions.CanonicalByMention == nil {
			copied.Mentions.CanonicalByMention = map[string]string{}
		}
		if copied.Mentions.ClusterMembers == nil {
			copied.Mentions.ClusterMembers = map[string][]string{}
		}
		body["snapshot"] = &copied
	}
	return body
}

func v2EvalReq(mode, viewer string, roots []string, budget map[string]any) map[string]any {
	body := map[string]any{
		"mode":              mode,
		"viewer_space_path": viewer,
		"root_entity_ids":   roots,
	}
	if budget != nil {
		body["budget"] = budget
	}
	return body
}

func v2Eval(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	body any,
	wantStatus int,
) v2EvalEnvelope {
	t.Helper()
	raw := v2Call(t, api, http.MethodPost, "/api/v1/eval", headers, body, wantStatus)
	var env v2EvalEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode eval response: %v body=%s", err, raw)
	}
	return env
}

func v2RootsEval(t *testing.T, api *testAPI, headers map[string]string, viewer string, roots []string, budget map[string]any) v2EvalEnvelope {
	t.Helper()
	return v2Eval(t, api, headers, v2EvalReq("ROOTS", viewer, roots, budget), http.StatusOK)
}

func v2SetupRootOntology(t *testing.T, api *testAPI, admin map[string]string) {
	t.Helper()
	seedSpaceOntology(t, api, admin)
}

func TestV2API_VisibilityImportsConflict(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/public/team", "/vault")
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	v2SetImports(t, api, admin, "/public/team", v2RootImports(), http.StatusOK)

	v2Call(t, api, http.MethodPut, "/api/v1/spaces/visibility", admin, map[string]any{
		"space_path":                "/public/team",
		"package_visibility":        "PUBLIC",
		"default_object_visibility": "PUBLIC",
	}, http.StatusOK)

	conflictTerms := []domain.TermDef{
		{
			Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive,
			OriginSpace: "/vault", Version: 1, Visibility: domain.VisibilityPublic,
		},
		{
			Name: "event", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive,
			OriginSpace: "/vault", Version: 1, Visibility: domain.VisibilityPublic,
		},
		{
			Name: "flagged", Kind: domain.TermPredicate, Lifecycle: domain.LifecycleActive,
			OriginSpace: "/vault", Version: 1, Visibility: domain.VisibilityPublic,
			Roles: []domain.RoleDef{
				{Name: "who", EntityKind: "person"},
				{Name: "what", EntityKind: "event"},
			},
		},
	}
	v2ApplyMutation(t, api, admin, "/vault", "vault conflicting ontology",
		domain.WriteMutation{Terms: conflictTerms}, http.StatusOK)

	raw := v2SetImports(t, api, admin, "/public", []map[string]any{
		v2RootImport(),
		{"space_path": "/vault", "mode": "ONTOLOGY_AND_RULES"},
	}, http.StatusConflict)
	env := v2DecodeError(t, raw)
	if env.Code != "PREDICATE_CONFLICT" {
		t.Fatalf("conflict code=%q body=%s", env.Code, raw)
	}
	var details struct {
		Conflicts []domain.PredicateConflict `json:"conflicts"`
	}
	if err := json.Unmarshal(env.Details, &details); err != nil {
		t.Fatalf("decode conflict details: %v details=%s", err, env.Details)
	}
	found := false
	for _, conflict := range details.Conflicts {
		if conflict.Predicate == "flagged" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing flagged conflict in details: %+v", details.Conflicts)
	}
}

func TestV2API_PeerLinkLifecycleStaleVersionAndGovernance(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/other", "/vault")
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	for _, path := range []string{"/public", "/other"} {
		grantTestPermission(t, api, admin, path, "user:alice", 7)
	}
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	v2SetImports(t, api, admin, "/other", v2RootImports(), http.StatusOK)
	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin, map[string]any{
		"agent_id": "agent:bot1", "max_perm": 7,
		"allowed_prefixes": []string{"/public", "/other"},
	}, http.StatusOK)

	v2ApplyFact(t, api, admin, "/public", "obs-src", "claim-src", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:src", "张三"))
	v2ApplyFact(t, api, admin, "/other", "obs-tgt", "claim-tgt", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:tgt", "李四"))
	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:tgt/settings", admin, map[string]any{
		"space_path": "/other", "visibility": "PUBLIC",
	}, http.StatusOK)

	propose := map[string]any{
		"link_id": "link-v2", "source_space_path": "/public", "source_entity_id": "person:src",
		"target_space_path": "/other", "target_entity_id": "person:tgt",
		"predicate": "flagged", "evidence_origin_space": "/public", "evidence_claim_id": "claim-missing",
	}
	v2Call(t, api, http.MethodPost, "/api/v1/links", admin, propose, http.StatusBadRequest)

	propose["evidence_claim_id"] = "claim-src"
	v2Call(t, api, http.MethodPost, "/api/v1/links", admin, propose, http.StatusCreated)
	cat, _ := fetchCatalog(t, api, admin)
	link, ok := cat.Catalog.PeerLinks["link-v2"]
	if !ok || link.Status != domain.PeerLinkPendingTarget {
		t.Fatalf("proposed link=%+v ok=%v", link, ok)
	}

	review := map[string]any{
		"side": "TARGET", "expected_version": link.Version, "approve": true, "comment": "agent attempt",
	}
	agentRaw := v2Call(t, api, http.MethodPost, "/api/v1/links/link-v2/review",
		agentHeaders(spaceTestBatchID), review, http.StatusForbidden)
	if env := v2DecodeError(t, agentRaw); env.Code != "GOVERNANCE_HUMAN_ONLY" {
		t.Fatalf("agent review code=%q body=%s", env.Code, agentRaw)
	}

	review["comment"] = "approved by human"
	v2Call(t, api, http.MethodPost, "/api/v1/links/link-v2/review", admin, review, http.StatusOK)
	cat, _ = fetchCatalog(t, api, admin)
	link = cat.Catalog.PeerLinks["link-v2"]
	if link.Status != domain.PeerLinkActive {
		t.Fatalf("link after review=%+v", link)
	}
	oldVersion := link.Version

	v2ApplyMutation(t, api, admin, "/public", "second source fact",
		domain.WriteMutation{
			Observations: []domain.Observation{
				spaceTestObservation("obs-src2", "/public", "excerpt obs-src2", adminPrincipal),
			},
			Claims: []domain.Claim{
				spaceTestClaim("claim-src2", "obs-src2", "flagged",
					[]string{"person:src"}, domain.PolarityPositive, adminPrincipal),
			},
		}, http.StatusOK)
	v2Call(t, api, http.MethodPost, "/api/v1/links/link-v2/modify", admin, map[string]any{
		"predicate": "flagged", "evidence_origin_space": "/public", "evidence_claim_id": "claim-src2",
	}, http.StatusOK)
	cat, _ = fetchCatalog(t, api, admin)
	link = cat.Catalog.PeerLinks["link-v2"]
	if link.Version <= oldVersion {
		t.Fatalf("modify did not bump link version: %+v", link)
	}
	staleReview := map[string]any{
		"side": "TARGET", "expected_version": oldVersion, "approve": true, "comment": "stale",
	}
	staleRaw := v2Call(t, api, http.MethodPost, "/api/v1/links/link-v2/review", admin, staleReview, http.StatusConflict)
	if env := v2DecodeError(t, staleRaw); env.Code != "STALE_LINK_VERSION" {
		t.Fatalf("stale review code=%q body=%s", env.Code, staleRaw)
	}
	currentReview := map[string]any{
		"side": "TARGET", "expected_version": link.Version, "approve": true, "comment": "reapproved",
	}
	v2Call(t, api, http.MethodPost, "/api/v1/links/link-v2/review", admin, currentReview, http.StatusOK)
	v2Call(t, api, http.MethodPost, "/api/v1/links/link-v2/revoke", admin,
		map[string]any{"reason": "cleanup"}, http.StatusOK)
	cat, _ = fetchCatalog(t, api, admin)
	if cat.Catalog.PeerLinks["link-v2"].Status != domain.PeerLinkRevoked {
		t.Fatalf("link after revoke=%+v", cat.Catalog.PeerLinks["link-v2"])
	}
}

func TestV2API_MoveSettingsPrivacyReclaim(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/other", "/vault")
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	grantTestPermission(t, api, admin, "/public", "user:bob", 1)
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	v2SetImports(t, api, admin, "/other", v2RootImports(), http.StatusOK)

	v2ApplyFact(t, api, admin, "/public", "obs-jordan", "claim-jordan", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:jordan", "乔丹"))
	baseEval := v2RootsEval(t, api, admin, "/public", []string{"person:jordan"}, map[string]any{"max_hops": 1})
	if baseEval.Status != domain.EvalComplete || !baseEval.Publishable {
		t.Fatalf("base eval=%+v", baseEval)
	}

	v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
		"entity_id": "person:jordan", "from_space_path": "/public",
		"to_space_path": "/other", "new_visibility": "PUBLIC",
	}, http.StatusOK)
	cat, _ := fetchCatalog(t, api, admin)
	meta := cat.Catalog.EntityRegistry["person:jordan"]
	if meta.OwnerSpacePath != "/other" || meta.Visibility != domain.VisibilityPublic {
		t.Fatalf("moved entity meta=%+v", meta)
	}
	movedEval := v2RootsEval(t, api, admin, "/public", []string{"person:jordan"}, map[string]any{"max_hops": 1})
	if movedEval.Status != domain.EvalComplete || !movedEval.Publishable {
		t.Fatalf("moved eval=%+v", movedEval)
	}

	agentMove := map[string]any{
		"entity_id": "person:jordan", "from_space_path": "/other", "to_space_path": "/vault",
	}
	agentRaw := v2Call(t, api, http.MethodPost, "/api/v1/entities/move",
		agentHeaders(spaceTestBatchID), agentMove, http.StatusForbidden)
	if env := v2DecodeError(t, agentRaw); env.Code != "GOVERNANCE_HUMAN_ONLY" {
		t.Fatalf("agent move code=%q body=%s", env.Code, agentRaw)
	}

	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:jordan/settings", admin, map[string]any{
		"space_path": "/other", "visibility": "PUBLIC", "auto_accept_links": true,
	}, http.StatusOK)
	cat, _ = fetchCatalog(t, api, admin)
	meta = cat.Catalog.EntityRegistry["person:jordan"]
	if !meta.AutoAcceptLinks || meta.Visibility != domain.VisibilityPublic {
		t.Fatalf("updated settings meta=%+v", meta)
	}
	agentSettingsRaw := v2Call(t, api, http.MethodPut, "/api/v1/entities/person:jordan/settings",
		agentHeaders(spaceTestBatchID), map[string]any{
			"space_path": "/other", "visibility": "PRIVATE", "auto_accept_links": false,
		}, http.StatusForbidden)
	if env := v2DecodeError(t, agentSettingsRaw); env.Code != "GOVERNANCE_HUMAN_ONLY" {
		t.Fatalf("agent settings code=%q body=%s", env.Code, agentSettingsRaw)
	}

	tombstone := domain.WriteMutation{Tombstones: []domain.Tombstone{{
		ID: "tomb-jordan", TargetKind: domain.TargetClaim, TargetID: "claim-jordan",
		Reason: "retracted", Author: adminPrincipal,
	}}}
	v2ApplyMutation(t, api, admin, "/public", "retract claim", tombstone, http.StatusOK)
	retractedRaw := v2Call(t, api, http.MethodPost, "/api/v1/eval", admin,
		v2EvalReq("ROOTS", "/public", []string{"person:jordan"}, map[string]any{"max_hops": 1}),
		http.StatusOK)
	if strings.Contains(string(retractedRaw), "obs-jordan") {
		t.Fatalf("retracted observation still in eval: %s", retractedRaw)
	}

	v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
		"entity_id": "person:jordan", "from_space_path": "/other",
		"to_space_path": "/vault", "new_visibility": "PUBLIC",
	}, http.StatusOK)
	setTestVaultFence(t, api, admin, "/vault", true)

	bob := headersFor(protocol.PrincipalUser, "user:bob")
	bobCat, bobRaw := fetchCatalog(t, api, bob)
	if _, exists := bobCat.Catalog.EntityRegistry["person:jordan"]; exists {
		t.Fatalf("bob catalog leaked moved entity: %s", bobRaw)
	}
	for _, forbidden := range []string{"/vault", "person:jordan", "claim-jordan", "obs-jordan"} {
		if strings.Contains(string(bobRaw), forbidden) {
			t.Fatalf("bob catalog leaked %q: %s", forbidden, bobRaw)
		}
	}
	previewStatus, previewRaw := api.do(t, http.MethodPost, "/api/v1/entities/preview", bob,
		map[string]any{"entity_id": "person:jordan"})
	if previewStatus != http.StatusNotFound {
		t.Fatalf("bob preview status=%d body=%s", previewStatus, previewRaw)
	}
	if strings.Contains(string(previewRaw), "/vault") || strings.Contains(string(previewRaw), "person:jordan") {
		t.Fatalf("bob preview leaked: %s", previewRaw)
	}
	evalStatus, evalRaw := api.do(t, http.MethodPost, "/api/v1/eval", bob,
		v2EvalReq("ROOTS", "/public", []string{"person:jordan"}, map[string]any{"max_hops": 1}))
	if evalStatus == http.StatusOK {
		t.Fatalf("bob eval unexpectedly succeeded: %s", evalRaw)
	}
	for _, forbidden := range []string{"/vault", "person:jordan", "claim-jordan", "obs-jordan"} {
		if strings.Contains(string(evalRaw), forbidden) {
			t.Fatalf("bob eval leaked %q: %s", forbidden, evalRaw)
		}
	}
}

func TestV2API_EvalBudgetMetricsAndRevalidate(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/vault")
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	v2ApplyFact(t, api, admin, "/public", "obs-jordan", "claim-jordan", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:jordan", "乔丹"))

	req := v2EvalReq("ROOTS", "/public", []string{"person:jordan"}, map[string]any{"max_hops": 1})
	first := v2Eval(t, api, admin, req, http.StatusOK)
	if first.Status != domain.EvalComplete || !first.Publishable || first.Snapshot == nil {
		t.Fatalf("first eval=%+v", first)
	}
	if first.Manifest.CoverageStatus != domain.ScopeCoverageComplete || !first.Manifest.Complete {
		t.Fatalf("first manifest=%+v", first.Manifest)
	}
	if len(first.Snapshot.OrderedFacts) == 0 || first.CostMetrics.RowsRead <= 0 {
		t.Fatalf("missing facts/cost: facts=%d cost=%+v", len(first.Snapshot.OrderedFacts), first.CostMetrics)
	}

	revalidateBody := map[string]any{
		"current_request": req,
		"async_result":    v2AsyncResultMap(first.Manifest, []string{"person:jordan"}, first.Snapshot),
	}
	validRaw := v2Call(t, api, http.MethodPost, "/api/v1/eval/revalidate", admin,
		revalidateBody, http.StatusOK)
	var validResp v2RevalidateEnvelope
	if err := json.Unmarshal(validRaw, &validResp); err != nil {
		t.Fatalf("decode revalidate: %v body=%s", err, validRaw)
	}
	if validResp.Verdict != domain.VerdictValid || !validResp.Valid {
		t.Fatalf("valid revalidate=%+v body=%s", validResp, validRaw)
	}

	bulk := v2BulkFactsMutation("/public", "obs-bulk", 120, adminPrincipal)
	v2ApplyMutation(t, api, admin, "/public", "bulk unrelated facts", bulk, http.StatusOK)
	second := v2Eval(t, api, admin, req, http.StatusOK)
	if second.Status != domain.EvalComplete || !second.Publishable {
		t.Fatalf("second eval=%+v", second)
	}
	if second.CostMetrics.RowsRead != first.CostMetrics.RowsRead {
		t.Fatalf("rows_read changed with unrelated facts: first=%d second=%d",
			first.CostMetrics.RowsRead, second.CostMetrics.RowsRead)
	}
	if second.CostMetrics.TotalElapsedMs >= 5000 {
		t.Fatalf("eval exceeded 5s budget: %dms", second.CostMetrics.TotalElapsedMs)
	}

	staleRaw := v2Call(t, api, http.MethodPost, "/api/v1/eval/revalidate", admin,
		revalidateBody, http.StatusOK)
	var staleResp v2RevalidateEnvelope
	if err := json.Unmarshal(staleRaw, &staleResp); err != nil {
		t.Fatalf("decode stale revalidate: %v body=%s", err, staleRaw)
	}
	if staleResp.Verdict != domain.VerdictStaleMustReeval || staleResp.Valid {
		t.Fatalf("stale revalidate=%+v body=%s", staleResp, staleRaw)
	}

	v2ApplyMutation(t, api, admin, "/public", "second jordan fact",
		domain.WriteMutation{
			Observations: []domain.Observation{
				spaceTestObservation("obs-jordan2", "/public", "excerpt obs-jordan2", adminPrincipal),
			},
			Claims: []domain.Claim{
				spaceTestClaim("claim-jordan2", "obs-jordan2", "flagged",
					[]string{"person:jordan"}, domain.PolarityPositive, adminPrincipal),
			},
		}, http.StatusOK)
	limited := v2Eval(t, api, admin,
		v2EvalReq("ROOTS", "/public", []string{"person:jordan"},
			map[string]any{"max_hops": 1, "max_facts_read": 1}),
		http.StatusOK)
	if limited.Status != domain.EvalIncompleteBudgetExceeded || limited.Publishable ||
		limited.DelegationTaskID != "" || !limited.Usage.Truncated || limited.Manifest.Complete {
		t.Fatalf("limited eval=%+v", limited)
	}
	dir := v2Eval(t, api, admin, v2EvalReq("DIRECTORY", "/public", []string{}, map[string]any{"max_hops": 1}),
		http.StatusOK)
	if dir.Status != domain.EvalComplete || !dir.Publishable {
		t.Fatalf("directory eval=%+v", dir)
	}

	bob := headersFor(protocol.PrincipalUser, "user:bob")
	grantTestPermission(t, api, admin, "/public", "user:bob", 1)
	bobReq := v2EvalReq("ROOTS", "/public", []string{"person:jordan"}, map[string]any{"max_hops": 1})
	bobEval := v2Eval(t, api, bob, bobReq, http.StatusOK)
	bobRevalidateBody := map[string]any{
		"current_request": bobReq,
		"async_result":    v2AsyncResultMap(bobEval.Manifest, []string{"person:jordan"}, bobEval.Snapshot),
	}
	v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
		"entity_id": "person:jordan", "from_space_path": "/public", "to_space_path": "/vault",
	}, http.StatusOK)
	deniedRaw := v2Call(t, api, http.MethodPost, "/api/v1/eval/revalidate", bob,
		bobRevalidateBody, http.StatusOK)
	var deniedResp v2RevalidateEnvelope
	if err := json.Unmarshal(deniedRaw, &deniedResp); err != nil {
		t.Fatalf("decode denied revalidate: %v body=%s", err, deniedRaw)
	}
	if deniedResp.Verdict != domain.VerdictPermissionDenied || deniedResp.Valid {
		t.Fatalf("denied revalidate=%+v body=%s", deniedResp, deniedRaw)
	}
}

func v2BulkFactsMutation(
	spacePath, obsID string,
	count int,
	author protocol.CallerPrincipal,
) domain.WriteMutation {
	mentions := make([]domain.ScopedMention, 0, count)
	claims := make([]domain.Claim, 0, count)
	for i := 0; i < count; i++ {
		entityID := fmt.Sprintf("person:u%d", i)
		mentions = append(mentions, spaceTestMention(entityID, obsID, "person", fmt.Sprintf("用户%d", i)))
		claims = append(claims, spaceTestClaim(
			fmt.Sprintf("claim-bulk-%d", i), obsID, "flagged", []string{entityID},
			domain.PolarityPositive, author,
		))
	}
	return domain.WriteMutation{
		Observations: []domain.Observation{
			spaceTestObservation(obsID, spacePath, "bulk observations", author),
		},
		Mentions: mentions,
		Claims:   claims,
	}
}

func TestV2API_MalformedNullAndEmptyRoots(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public")
	v2SetupRootOntology(t, api, admin)

	rawCases := []struct {
		name string
		body string
	}{
		{"malformed", `{`},
		{"top level null", `null`},
		{"null field", `{"mode":null,"viewer_space_path":"/public","root_entity_ids":["person:x"]}`},
	}
	for _, tc := range rawCases {
		status, raw := v2DoRaw(t, api, http.MethodPost, "/api/v1/eval", admin, tc.body)
		if status != http.StatusBadRequest {
			t.Fatalf("%s status=%d body=%s", tc.name, status, raw)
		}
		if env := v2DecodeError(t, raw); env.Code != "INVALID_INPUT" {
			t.Fatalf("%s code=%q body=%s", tc.name, env.Code, raw)
		}
	}

	mutCases := []struct {
		name         string
		method, path string
		body         map[string]any
	}{
		{"missing mode", http.MethodPost, "/api/v1/eval",
			map[string]any{"viewer_space_path": "/public", "root_entity_ids": []string{"person:x"}}},
		{"empty roots", http.MethodPost, "/api/v1/eval",
			v2EvalReq("ROOTS", "/public", []string{}, nil)},
		{"blank root", http.MethodPost, "/api/v1/eval",
			v2EvalReq("ROOTS", "/public", []string{"  "}, nil)},
		{"directory with roots", http.MethodPost, "/api/v1/eval",
			v2EvalReq("DIRECTORY", "/public", []string{"person:x"}, nil)},
		{"missing roots key", http.MethodPost, "/api/v1/eval",
			map[string]any{"mode": "DIRECTORY", "viewer_space_path": "/public"}},
		{"hops too large", http.MethodPost, "/api/v1/eval",
			v2EvalReq("ROOTS", "/public", []string{"person:x"}, map[string]any{"max_hops": 7})},
		{"visibility missing", http.MethodPut, "/api/v1/spaces/visibility",
			map[string]any{"space_path": "/public", "package_visibility": "PUBLIC"}},
		{"imports missing", http.MethodPut, "/api/v1/spaces/imports",
			map[string]any{"space_path": "/public"}},
		{"link missing field", http.MethodPost, "/api/v1/links",
			map[string]any{"link_id": "x", "source_space_path": "/public"}},
		{"review missing comment", http.MethodPost, "/api/v1/links/x/review",
			map[string]any{"side": "TARGET", "expected_version": 1, "approve": true}},
		{"settings missing space", http.MethodPut, "/api/v1/entities/person:x/settings",
			map[string]any{"visibility": "PUBLIC"}},
		{"revalidate missing async", http.MethodPost, "/api/v1/eval/revalidate",
			map[string]any{"current_request": v2EvalReq("ROOTS", "/public", []string{"person:x"}, nil)}},
	}
	for _, tc := range mutCases {
		status, raw := api.do(t, tc.method, tc.path, admin, tc.body)
		if status != http.StatusBadRequest {
			t.Fatalf("%s status=%d body=%s", tc.name, status, raw)
		}
		if env := v2DecodeError(t, raw); env.Code != "INVALID_INPUT" {
			t.Fatalf("%s code=%q body=%s", tc.name, env.Code, raw)
		}
	}

	status, raw := api.do(t, http.MethodPost, "/api/v1/eval", admin,
		v2EvalReq("ROOTS", "/ghost", []string{"person:x"}, nil))
	if status != http.StatusNotFound {
		t.Fatalf("unknown space status=%d body=%s", status, raw)
	}
	if env := v2DecodeError(t, raw); env.Code != "SPACE_NOT_FOUND" {
		t.Fatalf("unknown space code=%q body=%s", env.Code, raw)
	}
}

func TestV2API_WriteGateAndZeroVaultLeak(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/vault")
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	v2SetImports(t, api, admin, "/vault", v2RootImports(), http.StatusOK)
	grantTestPermission(t, api, admin, "/public", "user:alice", 3)
	grantTestPermission(t, api, admin, "/public", "user:bob", 1)

	alice := headersFor(protocol.PrincipalUser, "user:alice")
	aliceMut := v2FactMutation("/public", "obs-alice", "claim-alice", "flagged",
		domain.PolarityPositive, alicePrincipal, v2Person("person:alice", "Alice"))
	aliceBody := map[string]any{
		"space_path": "/public", "summary": "alice tries to bypass gate",
		"mutation": aliceMut, "use_v2_write_gate": false,
	}
	forgedRaw := v2Call(t, api, http.MethodPost, "/api/v1/spaces/mutations", alice,
		aliceBody, http.StatusAccepted)
	if !strings.Contains(string(forgedRaw), "QUEUED_FOR_REVIEW") {
		t.Fatalf("alice gate bypass body=%s", forgedRaw)
	}

	control := newTestAPI(t, server.Options{})
	cAdmin := adminHeaders()
	createTestSpaces(t, control, cAdmin, "/public")
	v2SetupRootOntology(t, control, cAdmin)
	grantTestPermission(t, control, cAdmin, "/public", "user:alice", 3)
	controlMut := v2FactMutation("/public", "obs-alice", "claim-alice", "flagged",
		domain.PolarityPositive, alicePrincipal, v2Person("person:alice", "Alice"))
	v2Call(t, control, http.MethodPost, "/api/v1/spaces/mutations", alice, map[string]any{
		"space_path": "/public", "summary": "control v1 write", "mutation": controlMut,
	}, http.StatusOK)

	v2ApplyFact(t, api, admin, "/public", "obs-src", "claim-src", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:src", "公开源"))
	v2ApplyFact(t, api, admin, "/vault", "obs-secret", "claim-secret", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:secret", "机密"))
	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:secret/settings", admin, map[string]any{
		"space_path": "/vault", "visibility": "PUBLIC",
	}, http.StatusOK)
	v2Call(t, api, http.MethodPost, "/api/v1/links", admin, map[string]any{
		"link_id": "link-vault", "source_space_path": "/public", "source_entity_id": "person:src",
		"target_space_path": "/vault", "target_entity_id": "person:secret",
		"predicate": "flagged", "evidence_origin_space": "/public", "evidence_claim_id": "claim-src",
	}, http.StatusCreated)
	setTestVaultFence(t, api, admin, "/vault", true)

	bob := headersFor(protocol.PrincipalUser, "user:bob")
	_, bobCatRaw := fetchCatalog(t, api, bob)
	for _, forbidden := range []string{"/vault", "person:secret", "claim-secret", "obs-secret"} {
		if strings.Contains(string(bobCatRaw), forbidden) {
			t.Fatalf("bob catalog leaked %q: %s", forbidden, bobCatRaw)
		}
	}
	if !strings.Contains(string(bobCatRaw), "opaque:link-vault") {
		t.Fatalf("bob catalog did not redact peer link: %s", bobCatRaw)
	}

	status, previewRaw := api.do(t, http.MethodPost, "/api/v1/entities/preview", bob,
		map[string]any{"entity_id": "person:secret"})
	if status != http.StatusNotFound {
		t.Fatalf("bob preview status=%d body=%s", status, previewRaw)
	}
	if strings.Contains(string(previewRaw), "/vault") || strings.Contains(string(previewRaw), "person:secret") {
		t.Fatalf("bob preview leaked: %s", previewRaw)
	}

	status, srcPreviewRaw := api.do(t, http.MethodPost, "/api/v1/entities/preview", bob,
		map[string]any{"entity_id": "person:src"})
	if status != http.StatusOK {
		t.Fatalf("bob src preview status=%d body=%s", status, srcPreviewRaw)
	}
	for _, forbidden := range []string{"/vault", "person:secret", "claim-secret"} {
		if strings.Contains(string(srcPreviewRaw), forbidden) {
			t.Fatalf("bob src preview leaked %q: %s", forbidden, srcPreviewRaw)
		}
	}

	srcEval := v2RootsEval(t, api, bob, "/public", []string{"person:src"}, map[string]any{"max_hops": 1})
	if srcEval.Status != domain.EvalComplete || !srcEval.Publishable {
		t.Fatalf("bob src eval=%+v", srcEval)
	}
	srcEvalRaw := v2Call(t, api, http.MethodPost, "/api/v1/eval", bob,
		v2EvalReq("ROOTS", "/public", []string{"person:src"}, map[string]any{"max_hops": 1}),
		http.StatusOK)
	for _, forbidden := range []string{"/vault", "person:secret", "claim-secret", "obs-secret"} {
		if strings.Contains(string(srcEvalRaw), forbidden) {
			t.Fatalf("bob eval leaked %q: %s", forbidden, srcEvalRaw)
		}
	}
}

func TestV2API_CE03_SearchPrivacyAfterMove(t *testing.T) {
	t.Parallel()
	env := newSearchTestEnv(t)
	admin := adminHeaders()
	createTestSpaces(t, env.api, admin, "/public", "/vault")
	v2SetupRootOntology(t, env.api, admin)
	v2ApplyFact(t, env.api, admin, "/public", "obs-secret", "claim-secret", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:secret", "秘密代号"))
	waitEventsOutboxDrained(t, env.api)
	if _, _, err := env.indexer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("index sync: %v", err)
	}
	params := url.Values{"q": {"秘密代号"}}
	adminHits := mustSearch(t, env.api, admin, params)
	if len(adminHits.Hits) == 0 {
		t.Fatalf("admin search returned no hits")
	}

	grantTestPermission(t, env.api, admin, "/public", "user:bob", 1)
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	bobHits := mustSearch(t, env.api, bob, params)
	if len(bobHits.Hits) == 0 {
		t.Fatalf("bob search before move returned no hits")
	}

	v2Call(t, env.api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
		"entity_id": "person:secret", "from_space_path": "/public", "to_space_path": "/vault",
	}, http.StatusOK)
	waitEventsOutboxDrained(t, env.api)
	if _, _, err := env.indexer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("index sync after move: %v", err)
	}
	afterStatus, afterRaw := searchAs(t, env.api, bob, params)
	if afterStatus != http.StatusOK {
		t.Fatalf("bob search after move status=%d body=%s", afterStatus, afterRaw)
	}
	var afterResp search.SearchResponse
	if err := json.Unmarshal(afterRaw, &afterResp); err != nil {
		t.Fatalf("decode bob search: %v body=%s", err, afterRaw)
	}
	if len(afterResp.Hits) != 0 || strings.Contains(string(afterRaw), "person:secret") {
		t.Fatalf("bob search leaked moved entity: %s", afterRaw)
	}
}

func TestV2API_CE01_DirectoryRearrangementInvariance(t *testing.T) {
	t.Parallel()
	depths := [][]string{
		{"/d1"},
		{"/d1", "/d1/d2"},
		{"/d1", "/d1/d2", "/d1/d2/d3"},
	}
	var baseline map[string]int
	for _, chain := range depths {
		path := chain[len(chain)-1]
		name := strings.ReplaceAll(path, "/", "_")
		t.Run(name, func(t *testing.T) {
			api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
			admin := adminHeaders()
			createTestSpaces(t, api, admin, chain...)
			v2SetupRootOntology(t, api, admin)
			v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
			v2ApplyFact(t, api, admin, path, "obs-jordan", "claim-jordan", "flagged",
				domain.PolarityPositive, adminPrincipal, v2Person("person:jordan", "乔丹"))

			for _, hops := range []int{1, 2} {
				resp := v2RootsEval(t, api, admin, path, []string{"person:jordan"},
					map[string]any{"max_hops": hops})
				if resp.Status != domain.EvalComplete || !resp.Publishable || resp.Snapshot == nil {
					t.Fatalf("hops=%d eval=%+v", hops, resp)
				}
				facts := make(map[string]int)
				for _, fact := range resp.Snapshot.OrderedFacts {
					facts[fact.FactKey] = len(fact.SupportingRootObsIDs)
				}
				for _, required := range []string{`flagged("person:jordan")`, `vip("person:jordan")`} {
					if roots, ok := facts[required]; !ok || roots != 1 {
						t.Fatalf("hops=%d fact %s roots=%d ok=%v facts=%+v",
							hops, required, roots, ok, facts)
					}
				}
				if baseline == nil {
					baseline = facts
				} else if !reflect.DeepEqual(baseline, facts) {
					t.Fatalf("hops=%d invariance drift baseline=%+v got=%+v", hops, baseline, facts)
				}
			}
		})
	}
}

type fakeV2NibDelegator struct {
	taskID string
}

func (f fakeV2NibDelegator) Delegate(domain.NibHandoffPayload) (string, error) {
	return f.taskID, nil
}

type slowV2NibDelegator struct {
	delay   time.Duration
	started chan struct{}
}

func (d slowV2NibDelegator) Delegate(domain.NibHandoffPayload) (string, error) {
	if d.started != nil {
		select {
		case d.started <- struct{}{}:
		default:
		}
	}
	time.Sleep(d.delay)
	return "late-nib-task", nil
}

type validatingV2NibDelegator struct {
	mu    sync.Mutex
	last  domain.NibHandoffPayload
	calls int
}

func (d *validatingV2NibDelegator) Delegate(payload domain.NibHandoffPayload) (string, error) {
	if _, err := domain.ResolveNibHandoffInput(payload); err != nil {
		return "", err
	}
	d.mu.Lock()
	d.last = payload
	d.calls++
	d.mu.Unlock()
	return "task-nib-verified", nil
}

type blockingV2Invoker struct {
	inner      relayInvoker
	armed      atomic.Bool
	started    chan struct{}
	canceled   chan struct{}
	cancelOnce sync.Once
}

type relayInvoker interface {
	InvokeActor(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error)
}

func (b *blockingV2Invoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	if b.armed.Load() && actorType == "SpaceActor" {
		select {
		case b.started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		b.cancelOnce.Do(func() { close(b.canceled) })
		return nil, ctx.Err()
	}
	return b.inner.InvokeActor(ctx, actorType, actorID, method, payload)
}

func newV2BlockingAPI(
	t *testing.T,
	opts server.Options,
) (*testAPI, *blockingV2Invoker) {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	inv := &blockingV2Invoker{
		inner: cluster.Invoker(), started: make(chan struct{}, 1), canceled: make(chan struct{}),
	}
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

func v2SetupBlockEvalFixture(t *testing.T, api *testAPI) {
	t.Helper()
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	v2ApplyFact(t, api, admin, "/public", "obs-jordan", "claim-jordan", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:jordan", "乔丹"))
}

func TestV2API_TimeoutDelegationAndCancel(t *testing.T) {
	t.Parallel()
	api, inv := newV2BlockingAPI(t, server.Options{
		EnableV2WriteGate: true,
		EvalTimeout:       25 * time.Millisecond,
		NibDelegator:      fakeV2NibDelegator{taskID: "task-nib-1"},
	})
	v2SetupBlockEvalFixture(t, api)
	admin := adminHeaders()
	inv.armed.Store(true)
	incompleteBlocked := v2Eval(t, api, admin, v2EvalReq("ROOTS", "/public", []string{"person:jordan"}, nil),
		http.StatusOK)
	if incompleteBlocked.Status != domain.EvalIncompleteBudgetExceeded || incompleteBlocked.Publishable ||
		incompleteBlocked.DelegationTaskID != "" {
		t.Fatalf("blocked timeout eval=%+v", incompleteBlocked)
	}
	inv.armed.Store(false)

	// A slow acknowledging delegator must not extend the HTTP deadline.
	slow := slowV2NibDelegator{delay: 800 * time.Millisecond, started: make(chan struct{}, 1)}
	apiSlow, _ := newV2BlockingAPI(t, server.Options{
		EnableV2WriteGate: true,
		EvalTimeout:       120 * time.Millisecond,
		NibDelegator:      slow,
	})
	v2SetupBlockEvalFixture(t, apiSlow)
	slowStart := time.Now()
	slowResult := v2Eval(t, apiSlow, admin,
		v2EvalReq("ROOTS", "/public", []string{"person:jordan"}, map[string]any{"max_visited_entities": 1}),
		http.StatusOK)
	if slowResult.Status != domain.EvalIncompleteBudgetExceeded || slowResult.Publishable ||
		slowResult.DelegationTaskID != "" {
		t.Fatalf("slow delegator eval=%+v", slowResult)
	}
	if elapsed := time.Since(slowStart); elapsed > 700*time.Millisecond {
		t.Fatalf("slow delegator blocked HTTP for %s", elapsed)
	}

	// A verified incomplete scope is handed off with a resolvable replay descriptor.
	validating := &validatingV2NibDelegator{}
	apiVerified, _ := newV2BlockingAPI(t, server.Options{
		EnableV2WriteGate: true,
		EvalTimeout:       5 * time.Second,
		NibDelegator:      validating,
	})
	v2SetupBlockEvalFixture(t, apiVerified)
	verified := v2Eval(t, apiVerified, admin,
		v2EvalReq("ROOTS", "/public", []string{"person:jordan"}, map[string]any{"max_visited_entities": 1}),
		http.StatusOK)
	if verified.Status != domain.EvalDelegatedToNib || verified.Publishable ||
		verified.DelegationTaskID != "task-nib-verified" {
		t.Fatalf("verified delegation eval=%+v", verified)
	}
	validating.mu.Lock()
	calls := validating.calls
	validating.mu.Unlock()
	if calls != 1 {
		t.Fatalf("verified delegator calls=%d want 1", calls)
	}

	apiNoNib, invNoNib := newV2BlockingAPI(t, server.Options{
		EnableV2WriteGate: true,
		EvalTimeout:       25 * time.Millisecond,
	})
	v2SetupBlockEvalFixture(t, apiNoNib)
	invNoNib.armed.Store(true)
	incomplete := v2Eval(t, apiNoNib, admin,
		v2EvalReq("ROOTS", "/public", []string{"person:jordan"}, nil), http.StatusOK)
	if incomplete.Status != domain.EvalIncompleteBudgetExceeded || incomplete.Publishable ||
		incomplete.DelegationTaskID != "" {
		t.Fatalf("incomplete eval=%+v", incomplete)
	}
	invNoNib.armed.Store(false)

	apiCancel, invCancel := newV2BlockingAPI(t, server.Options{
		EnableV2WriteGate: true,
		EvalTimeout:       5 * time.Second,
	})
	v2SetupBlockEvalFixture(t, apiCancel)
	body, err := json.Marshal(v2EvalReq("ROOTS", "/public", []string{"person:jordan"}, nil))
	if err != nil {
		t.Fatalf("marshal eval req: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		apiCancel.server.URL+"/api/v1/eval", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("new cancel request: %v", err)
	}
	for key, value := range admin {
		req.Header.Set(key, value)
	}
	req.Header.Set("Content-Type", "application/json")
	invCancel.armed.Store(true)
	errCh := make(chan error, 1)
	start := time.Now()
	go func() {
		resp, doErr := apiCancel.client.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		errCh <- doErr
	}()
	select {
	case <-invCancel.started:
	case <-time.After(2 * time.Second):
		t.Fatalf("eval did not reach blocked actor call")
	}
	cancel()
	select {
	case doErr := <-errCh:
		if doErr == nil {
			t.Fatalf("canceled eval returned success")
		}
		if time.Since(start) > 1500*time.Millisecond {
			t.Fatalf("canceled eval took %s", time.Since(start))
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("canceled eval did not return promptly")
	}
	select {
	case <-invCancel.canceled:
	case <-time.After(time.Second):
		t.Fatalf("actor invocation context was not canceled")
	}
	invCancel.armed.Store(false)
}
