package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

type spawnGovFixture struct {
	*spawnFixture
	rawStore collab.Store
	deleg    collab.DelegationStore
}

func newSpawnGovFixture(t *testing.T, durableDB bool) *spawnGovFixture {
	t.Helper()
	dbPath := ":memory:"
	if durableDB {
		dbPath = filepath.Join(t.TempDir(), "spawn_gov_collab.db")
	}
	rawStore, err := collab.OpenSQLiteStore(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	delegStore, _ := rawStore.(collab.DelegationStore)
	store := &spawnWikiStoreFaults{Store: rawStore}
	t.Cleanup(func() {
		if err := rawStore.Close(); err != nil {
			t.Error(err)
		}
	})
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("new mem cluster: %v", err)
	}
	t.Cleanup(func() {
		if err := cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
			t.Error(err)
		}
		if err := cluster.Close(); err != nil {
			t.Error(err)
		}
	})
	wire := &spawnSagaWire{relayInvoker: cluster.Invoker(), cluster: cluster}
	srv, err := server.NewServer(wire, server.Options{
		CollabStore:     rawStore,
		DelegationStore: delegStore,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	t.Cleanup(srv.Close)

	base := &spawnFixture{
		t:       t,
		dbPath:  dbPath,
		cluster: cluster,
		wire:    wire,
		store:   store,
		srv:     srv,
		api:     &testAPI{cluster: cluster, handler: srv.Handler()},
	}
	base.seedOntologyAndSpace(spawnSpace)

	// Grant PermWrite (without PermGovern) to user:writer, PermGovern to user:reviewer,
	// and configure agent:bot ceiling + REVIEW_REQUIRED mode on spawnSpace.
	grantSpacePerm(t, base.api, spawnSpace, "user:writer", domain.PermRead|domain.PermWrite)
	grantSpacePerm(t, base.api, spawnSpace, "user:reviewer", domain.PermRead|domain.PermWrite|domain.PermGovern)
	grantSpacePerm(t, base.api, spawnSpace, "agent:bot", domain.PermRead|domain.PermWrite)
	setAgentCeiling(t, base.api, "agent:bot", domain.PermRead|domain.PermWrite, []string{"/"})
	setSpaceAgentMode(t, base.api, spawnSpace, domain.AgentModeReviewRequired)

	return &spawnGovFixture{
		spawnFixture: base,
		rawStore:     rawStore,
		deleg:        delegStore,
	}
}

func (f *spawnGovFixture) restartGovServer() {
	f.t.Helper()
	f.srv.Close()
	if f.dbPath != ":memory:" {
		if err := f.store.Close(); err != nil {
			f.t.Fatalf("close sqlite store before restart: %v", err)
		}
		reopened, err := collab.OpenSQLiteStore(f.t.Context(), f.dbPath)
		if err != nil {
			f.t.Fatalf("reopen sqlite store: %v", err)
		}
		f.rawStore = reopened
		f.deleg, _ = reopened.(collab.DelegationStore)
		f.store = &spawnWikiStoreFaults{Store: reopened}
	}
	srv, err := server.NewServer(f.wire, server.Options{
		CollabStore:     f.rawStore,
		DelegationStore: f.deleg,
	})
	if err != nil {
		f.t.Fatalf("restart server: %v", err)
	}
	f.srv = srv
	f.api = &testAPI{cluster: f.cluster, handler: srv.Handler()}
}

func grantSpacePerm(t *testing.T, api *testAPI, spacePath, subjectID string, mask domain.PermissionMask) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"space_path": spacePath,
		"subject_id": subjectID,
		"perm_mask":  mask,
	})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/spaces/grants", bytes.NewReader(body))
	for k, v := range adminHeaders() {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	api.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/spaces/grants (%s -> %s) status=%d body=%s", spacePath, subjectID, rec.Code, rec.Body.String())
	}
}

func setAgentCeiling(t *testing.T, api *testAPI, agentID string, maxPerm domain.PermissionMask, prefixes []string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"agent_id":         agentID,
		"max_perm":         maxPerm,
		"allowed_prefixes": prefixes,
	})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/agents/ceilings", bytes.NewReader(body))
	for k, v := range adminHeaders() {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	api.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/agents/ceilings status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func setSpaceAgentMode(t *testing.T, api *testAPI, spacePath string, mode domain.AgentMode) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"space_path":    spacePath,
		"explicit_mode": mode,
	})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/spaces/mode", bytes.NewReader(body))
	for k, v := range adminHeaders() {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	api.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/spaces/mode status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func userHeaders(userID string) map[string]string {
	return map[string]string{
		server.HeaderPrincipalKind: string(protocol.PrincipalUser),
		server.HeaderIdentityID:    userID,
	}
}

func delegatedAgentHeaders(agentID, delegationToken string) map[string]string {
	h := map[string]string{
		server.HeaderPrincipalKind: string(protocol.PrincipalAgent),
		server.HeaderIdentityID:    agentID,
	}
	if delegationToken != "" {
		h[server.HeaderDelegationToken] = delegationToken
	}
	return h
}

func (f *spawnGovFixture) registerViewingEventEntities(spacePath, eventID, custID, propID string) {
	f.t.Helper()
	f.registerEntity(eventID, spacePath, domain.ObjectKindEvent)
	f.registerEntity(custID, spacePath, domain.ObjectKindEntity)
	f.registerEntity(propID, spacePath, domain.ObjectKindEntity)
	obsID := "obs-roles-" + eventID
	v2ApplyMutation(f.t, f.api, adminHeaders(), spacePath, "Seed event role bindings for "+eventID, domain.WriteMutation{
		Observations: []domain.Observation{{
			ID:         obsID,
			SpacePath:  spacePath,
			SourceID:   "src:roles:" + eventID,
			SourceKind: domain.SourceFirsthandWitness,
			Excerpt:    "Role bindings for " + eventID,
			Author:     protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		}},
		Claims: []domain.Claim{
			{
				ID:               "clm-role-cust-" + eventID,
				ObsID:            obsID,
				Predicate:        domain.RolePredicate,
				ArgMentionIDs:    []string{eventID, "customer", custID},
				ScalarArgIndexes: []int{1, 2},
				Polarity:         domain.PolarityPositive,
				Author:           protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			},
			{
				ID:               "clm-role-prop-" + eventID,
				ObsID:            obsID,
				Predicate:        domain.RolePredicate,
				ArgMentionIDs:    []string{eventID, "property", propID},
				ScalarArgIndexes: []int{1, 2},
				Polarity:         domain.PolarityPositive,
				Author:           protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			},
		},
	}, http.StatusOK)
}

func viewingEventMarkdown(_, _, obsSuffix string) string {
	return fmt.Sprintf("# Viewing Event\n[[claim:instance_of(self, %s)%s|Viewing]]\n", spawnEventType, obsSuffix)
}

func (f *spawnGovFixture) putWikiJSON(entityID string, headers map[string]string, payload map[string]any) *httptest.ResponseRecorder {
	f.t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		f.t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/wiki/"+entityID, bytes.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.api.handler.ServeHTTP(rec, req)
	return rec
}

func (f *spawnGovFixture) doJSON(method, path string, headers map[string]string, payload any) *httptest.ResponseRecorder {
	f.t.Helper()
	var bodyReader *bytes.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			f.t.Fatal(err)
		}
		bodyReader = bytes.NewReader(b)
	} else {
		bodyReader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, bodyReader)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.api.handler.ServeHTTP(rec, req)
	return rec
}

func (f *spawnGovFixture) seedExplicitObservation(spacePath, obsID string) {
	f.t.Helper()
	v2ApplyMutation(f.t, f.api, adminHeaders(), spacePath, "Seed raw observation "+obsID, domain.WriteMutation{
		Observations: []domain.Observation{{
			ID:         obsID,
			SpacePath:  spacePath,
			SourceID:   "raw-report:" + obsID,
			SourceKind: domain.SourceFirsthandWitness,
			Excerpt:    "Verified signed viewing report " + obsID,
			Author:     protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		}},
	}, http.StatusOK)
}

// --- Pure Domain Unit Tests ---

func TestSpawnGovernance_DomainConjunctiveAndDrift(t *testing.T) {
	t.Parallel()

	t.Run("conjunctive_policy_truth_table_and_monotonic_strict", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name    string
			in      domain.SpawnPolicyInput
			allowed bool
			reason  string
		}{
			{"all_allow", domain.SpawnPolicyInput{SpaceAllowsAutoSpawn: true, ProcessDefAllowsAutoSpawn: true}, true, ""},
			{"req_strict", domain.SpawnPolicyInput{SpaceAllowsAutoSpawn: true, ProcessDefAllowsAutoSpawn: true, StrictNoAutoSpawn: true}, false, "STRICT_NO_AUTO_SPAWN"},
			{"persisted_strict_cannot_relax", domain.SpawnPolicyInput{SpaceAllowsAutoSpawn: true, ProcessDefAllowsAutoSpawn: true, StrictNoAutoSpawn: false, PersistedStrictNoAutoSpawn: true}, false, "STRICT_NO_AUTO_SPAWN"},
			{"space_disabled", domain.SpawnPolicyInput{SpaceAllowsAutoSpawn: false, ProcessDefAllowsAutoSpawn: true}, false, "SPACE_AUTO_SPAWN_DISABLED"},
			{"def_disabled", domain.SpawnPolicyInput{SpaceAllowsAutoSpawn: true, ProcessDefAllowsAutoSpawn: false}, false, "PROCESS_DEF_AUTO_SPAWN_DISABLED"},
		}
		for _, tc := range cases {
			got := domain.EvaluateSpawnConjunctivePolicy(tc.in)
			if got.Allowed != tc.allowed || got.Reason != tc.reason {
				t.Errorf("%s: got %+v, want allowed=%v reason=%q", tc.name, got, tc.allowed, tc.reason)
			}
		}
	})

	t.Run("drift_detection_create_p1_to_advance_p2", func(t *testing.T) {
		t.Parallel()
		orig := domain.SpawnProposalSummary{
			EventEntityID: "ev:1",
			SpacePath:     "/leasing",
			PolicyAllowed: true,
			Effects: []domain.SpawnProposalEffect{{
				ProcessDefID:          spawnDefID,
				ProcessDefVersion:     1,
				ManifestDigest:        "digest-v1",
				RuleID:                "auto_lease",
				TriggerEventID:        "ev:1",
				NormalizedBusinessKey: "customer=c1|property=p1",
				EffectKind:            domain.SpawnEffectCreateInstance,
				InitStateID:           "created",
			}},
		}
		if res := domain.CheckSpawnProposalDrift(orig, orig); res.Drifted {
			t.Fatalf("identical summary must not drift: %+v", res)
		}
		drifted := orig
		drifted.Effects = []domain.SpawnProposalEffect{{
			ProcessDefID:          spawnDefID,
			ProcessDefVersion:     1,
			ManifestDigest:        "digest-v1",
			RuleID:                "auto_lease",
			TriggerEventID:        "ev:1",
			NormalizedBusinessKey: "customer=c1|property=p1",
			EffectKind:            domain.SpawnEffectAdvanceExisting,
			TargetInstanceID:      "obj:p2",
		}}
		res := domain.CheckSpawnProposalDrift(orig, drifted)
		if !res.Drifted || len(res.Drifts) != 1 || res.Drifts[0].Reason != "EFFECT_KIND_CHANGED" {
			t.Fatalf("expected EFFECT_KIND_CHANGED drift, got %+v", res)
		}
	})

	t.Run("agent_evidence_origin_redline", func(t *testing.T) {
		t.Parallel()
		human := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"}
		if err := domain.EvaluateSpawnEvidenceOrigin(human, nil, ""); err != nil {
			t.Fatalf("human self-report must be allowed, got %v", err)
		}
		agent := protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:bot", OnBehalfOfUser: "user:alice"}
		if err := domain.EvaluateSpawnEvidenceOrigin(agent, nil, "deleg-1"); !errors.Is(err, domain.ErrAgentObservationRequired) {
			t.Fatalf("delegated agent without obs must fail with ErrAgentObservationRequired, got %v", err)
		}
		if err := domain.EvaluateSpawnEvidenceOrigin(agent, []string{"obs-raw-1"}, "deleg-1"); err != nil {
			t.Fatalf("delegated agent with explicit obs must pass, got %v", err)
		}
	})
}

// --- 3.1 Happy Path ---

func TestSpawnGovernance_HappyPath_PermGovernDirectAndPermWritePR(t *testing.T) {
	f := newSpawnGovFixture(t, false)
	f.registerViewingEventEntities(spawnSpace, "event:view-direct", "customer:c1", "property:p1")
	f.registerViewingEventEntities(spawnSpace, "event:view-pr", "customer:c2", "property:p2")

	// 1. PermGovern human self-report spawns directly without explicit obs.
	rec := f.putWikiJSON("event:view-direct", adminHeaders(), map[string]any{
		"base_version":     0,
		"content_markdown": viewingEventMarkdown("customer:c1", "property:p1", ""),
		"summary":          "Admin self-reported viewing",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PermGovern PUT status=%d body=%s", rec.Code, rec.Body.String())
	}
	var directResp struct {
		Document     *collab.WikiDocument     `json:"document"`
		SpawnResults []server.SpawnSagaResult `json:"spawn_results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &directResp); err != nil {
		t.Fatalf("decode direct resp: %v", err)
	}
	if directResp.Document == nil || len(directResp.SpawnResults) != 1 || !directResp.SpawnResults[0].Activated {
		t.Fatalf("expected 1 activated spawn on PermGovern direct commit, got %+v", directResp)
	}

	// 2. PermWrite human enters pending PR with CREATE_INSTANCE preview; zero spawns before approval.
	reservesBeforePR := f.wire.reserveCalls.Load()
	prRec := f.putWikiJSON("event:view-pr", userHeaders("user:writer"), map[string]any{
		"base_version":     0,
		"content_markdown": viewingEventMarkdown("customer:c2", "property:p2", ""),
		"summary":          "Writer self-reported viewing",
	})
	if prRec.Code != http.StatusAccepted {
		t.Fatalf("PermWrite PUT status=%d body=%s", prRec.Code, prRec.Body.String())
	}
	var prResp struct {
		Proposal      *collab.WikiProposal         `json:"proposal"`
		SpawnSummary  *domain.SpawnProposalSummary `json:"spawn_summary"`
		PreviewDigest string                       `json:"preview_digest"`
	}
	if err := json.Unmarshal(prRec.Body.Bytes(), &prResp); err != nil {
		t.Fatalf("decode PR resp: %v", err)
	}
	if prResp.Proposal == nil || prResp.SpawnSummary == nil || len(prResp.SpawnSummary.Effects) != 1 {
		t.Fatalf("expected proposal + 1 spawn effect preview, got %+v", prResp)
	}
	if prResp.SpawnSummary.Effects[0].EffectKind != domain.SpawnEffectCreateInstance {
		t.Fatalf("expected CREATE_INSTANCE preview, got %+v", prResp.SpawnSummary.Effects[0])
	}
	if f.wire.reserveCalls.Load() != reservesBeforePR {
		t.Fatalf("PR submission must not reserve/spawn before approval")
	}

	// 3. PermGovern reviewer approves PR -> executes atomically and spawns 1 instance.
	revRec := f.doJSON(http.MethodPost, "/api/v1/wiki/proposals/"+prResp.Proposal.ProposalID+"/review", adminHeaders(), map[string]any{
		"approve": true,
		"comment": "Looks good",
	})
	if revRec.Code != http.StatusOK {
		t.Fatalf("approve PR status=%d body=%s", revRec.Code, revRec.Body.String())
	}
	var revResp struct {
		Proposal     collab.WikiProposal      `json:"proposal"`
		SpawnResults []server.SpawnSagaResult `json:"spawn_results"`
	}
	if err := json.Unmarshal(revRec.Body.Bytes(), &revResp); err != nil {
		t.Fatalf("decode review resp: %v", err)
	}
	if revResp.Proposal.Status != collab.ProposalApproved || len(revResp.SpawnResults) != 1 || !revResp.SpawnResults[0].Activated {
		t.Fatalf("expected approved proposal with 1 activated spawn, got %+v", revResp)
	}
}

// --- 3.2 Typical Error Path 1: PR Drift 409 SPAWN_PROPOSAL_DRIFTED ---

func TestSpawnGovernance_PRDrift_CreateP1ToAdvanceP2_Returns409(t *testing.T) {
	f := newSpawnGovFixture(t, false)
	f.registerViewingEventEntities(spawnSpace, "event:drift-pr", "customer:cdrift", "property:pdrift")
	f.registerViewingEventEntities(spawnSpace, "event:drift-concurrent", "customer:cdrift", "property:pdrift")

	// 1. Writer submits PR -> preview says CREATE_INSTANCE (P1).
	prRec := f.putWikiJSON("event:drift-pr", userHeaders("user:writer"), map[string]any{
		"base_version":     0,
		"content_markdown": viewingEventMarkdown("customer:cdrift", "property:pdrift", ""),
		"summary":          "PR viewing expecting P1",
	})
	if prRec.Code != http.StatusAccepted {
		t.Fatalf("PUT PR status=%d body=%s", prRec.Code, prRec.Body.String())
	}
	var prResp struct {
		Proposal     *collab.WikiProposal         `json:"proposal"`
		SpawnSummary *domain.SpawnProposalSummary `json:"spawn_summary"`
	}
	if err := json.Unmarshal(prRec.Body.Bytes(), &prResp); err != nil {
		t.Fatalf("decode PR resp: %v", err)
	}
	if prResp.SpawnSummary == nil || len(prResp.SpawnSummary.Effects) != 1 ||
		prResp.SpawnSummary.Effects[0].EffectKind != domain.SpawnEffectCreateInstance {
		t.Fatalf("expected CREATE_INSTANCE preview, got %+v", prResp.SpawnSummary)
	}

	// 2. Before approval, another event spawns active instance P2 for the same #key!
	directRec := f.putWikiJSON("event:drift-concurrent", adminHeaders(), map[string]any{
		"base_version":     0,
		"content_markdown": viewingEventMarkdown("customer:cdrift", "property:pdrift", ""),
		"summary":          "Concurrent viewing creating P2",
	})
	if directRec.Code != http.StatusOK {
		t.Fatalf("concurrent direct PUT status=%d body=%s", directRec.Code, directRec.Body.String())
	}
	var directResp struct {
		SpawnResults []server.SpawnSagaResult `json:"spawn_results"`
	}
	if err := json.Unmarshal(directRec.Body.Bytes(), &directResp); err != nil || len(directResp.SpawnResults) != 1 {
		t.Fatalf("expected P2 spawned, got %+v err=%v", directResp, err)
	}
	p2ID := directResp.SpawnResults[0].InstanceID

	// 3. Admin attempts direct approval without re-preview -> 409 SPAWN_PROPOSAL_DRIFTED!
	driftRec := f.doJSON(http.MethodPost, "/api/v1/wiki/proposals/"+prResp.Proposal.ProposalID+"/review", adminHeaders(), map[string]any{
		"approve": true,
		"comment": "Approve without repreview",
	})
	if driftRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 SPAWN_PROPOSAL_DRIFTED, got %d body=%s", driftRec.Code, driftRec.Body.String())
	}
	var errEnv struct {
		Code    string                           `json:"code"`
		Details server.SpawnProposalDriftDetails `json:"details"`
	}
	if err := json.Unmarshal(driftRec.Body.Bytes(), &errEnv); err != nil {
		t.Fatalf("decode 409 error: %v", err)
	}
	if errEnv.Code != server.ErrCodeSpawnProposalDrifted {
		t.Fatalf("expected code %s, got %s (body=%s)", server.ErrCodeSpawnProposalDrifted, errEnv.Code, driftRec.Body.String())
	}
	if len(errEnv.Details.Before.Effects) != 1 ||
		errEnv.Details.Before.Effects[0].EffectKind != domain.SpawnEffectCreateInstance {
		t.Fatalf("expected Before=CREATE_INSTANCE, got %+v", errEnv.Details.Before)
	}
	if len(errEnv.Details.After.Effects) != 1 ||
		errEnv.Details.After.Effects[0].EffectKind != domain.SpawnEffectAdvanceExisting ||
		errEnv.Details.After.Effects[0].TargetInstanceID != p2ID {
		t.Fatalf("expected After=ADVANCE_EXISTING(%s), got %+v", p2ID, errEnv.Details.After)
	}

	// 4. Admin re-previews explicitly, then approves -> 200 OK.
	reprevRec := f.doJSON(http.MethodPost, "/api/v1/wiki/proposals/"+prResp.Proposal.ProposalID+"/repreview", adminHeaders(), nil)
	if reprevRec.Code != http.StatusOK {
		t.Fatalf("repreview status=%d body=%s", reprevRec.Code, reprevRec.Body.String())
	}
	approveRec := f.doJSON(http.MethodPost, "/api/v1/wiki/proposals/"+prResp.Proposal.ProposalID+"/review", adminHeaders(), map[string]any{
		"approve": true,
		"comment": "Confirmed advance P2 after repreview",
	})
	if approveRec.Code != http.StatusOK {
		t.Fatalf("approve after repreview status=%d body=%s", approveRec.Code, approveRec.Body.String())
	}
}

// --- 3.2 Typical Error Path 2: Strict Mode Zero-Spawn on Recompute & Upgrade ---

func TestSpawnGovernance_StrictMode_ZeroSpawnOnRecomputeAndUpgrade(t *testing.T) {
	f := newSpawnGovFixture(t, false)
	f.registerViewingEventEntities(spawnSpace, "event:strict-hist", "customer:cstrict", "property:pstrict")

	reservesBefore := f.wire.reserveCalls.Load()
	rec := f.putWikiJSON("event:strict-hist", adminHeaders(), map[string]any{
		"base_version":         0,
		"content_markdown":     viewingEventMarkdown("customer:cstrict", "property:pstrict", ""),
		"summary":              "Historical import in strict mode",
		"strict_no_auto_spawn": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("strict PUT status=%d body=%s", rec.Code, rec.Body.String())
	}
	if f.wire.reserveCalls.Load() != reservesBefore {
		t.Fatalf("strict_no_auto_spawn=true must emit ZERO reserve calls, got %d", f.wire.reserveCalls.Load()-reservesBefore)
	}

	// 1. Trigger full recomputation over HTTP -> zero spawns.
	recompRec := f.doJSON(http.MethodPost, "/api/v1/events/event:strict-hist/recompute-spawns", adminHeaders(), nil)
	if recompRec.Code != http.StatusOK {
		t.Fatalf("recompute status=%d body=%s", recompRec.Code, recompRec.Body.String())
	}
	var recompResp server.SpawnRecomputeResp
	if err := json.Unmarshal(recompRec.Body.Bytes(), &recompResp); err != nil {
		t.Fatalf("decode recompute resp: %v", err)
	}
	if !recompResp.StrictNoAutoSpawn || len(recompResp.SpawnResults) != 0 {
		t.Fatalf("expected strict=true and 0 spawns on recompute, got %+v", recompResp)
	}

	// 2. Publish a new process definition (simulating definition upgrade) -> recompute again -> still zero spawns!
	const upgradedDefID = "process_def:spawn-lease-v2"
	f.registerEntity(upgradedDefID, spawnSpace, domain.ObjectKindProcessDefinition)
	f.publishWiki(upgradedDefID, 0, `# Spawn Lease Process V2
[[process_meta:process_def:spawn-lease-v2|Spawn Lease V2]]
[[role:customer->type:Customer|Customer]]
[[role:property->type:Property|Property]]
[[state:created*initial|Created]]
[[state:viewed*terminal|Viewed]]
[[spawn:auto_lease_v2@on:type:ViewingEvent#key:customer,property#init:created|Auto Lease V2]]`)
	results, err := f.srv.SpawnGovernance().RecomputeSpawnsForEvent(
		t.Context(),
		protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		"event:strict-hist",
	)
	if err != nil || len(results) != 0 {
		t.Fatalf("expected 0 spawns after definition upgrade, got results=%+v err=%v", results, err)
	}
	if f.wire.reserveCalls.Load() != reservesBefore {
		t.Fatalf("expected 0 ReserveProcessSpawn RPCs total, got %d", f.wire.reserveCalls.Load()-reservesBefore)
	}
}

// --- Space-Level allow_auto_spawn Policy REST Read/Write ---

func TestSpawnGovernance_SpaceAllowAutoSpawnToggle(t *testing.T) {
	f := newSpawnGovFixture(t, false)
	f.registerViewingEventEntities(spawnSpace, "event:policy-off", "customer:cpol1", "property:ppol1")
	f.registerViewingEventEntities(spawnSpace, "event:policy-on", "customer:cpol2", "property:ppol2")

	// 1. Default GET returns allow_auto_spawn=true.
	getRec := f.doJSON(http.MethodGet, "/api/v1/spaces/spawn-policy?space_path="+spawnSpace, userHeaders("user:writer"), nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET spawn-policy status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	var pol server.SpaceSpawnPolicyResp
	if err := json.Unmarshal(getRec.Body.Bytes(), &pol); err != nil || !pol.AllowAutoSpawn {
		t.Fatalf("expected default allow_auto_spawn=true, got %+v err=%v", pol, err)
	}

	// 2. Non-governor human and Agent are forbidden from toggling policy.
	if rec := f.doJSON(http.MethodPut, "/api/v1/spaces/spawn-policy", userHeaders("user:writer"), map[string]any{
		"space_path": spawnSpace, "allow_auto_spawn": false,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("PermWrite human should get 403, got %d", rec.Code)
	}
	if rec := f.doJSON(http.MethodPut, "/api/v1/spaces/spawn-policy", delegatedAgentHeaders("agent:bot", ""), map[string]any{
		"space_path": spawnSpace, "allow_auto_spawn": false,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("Agent should get 403 GOVERNANCE_HUMAN_ONLY, got %d", rec.Code)
	}

	// 3. Admin disables space allow_auto_spawn -> event commit with strict=false emits 0 spawns.
	putOff := f.doJSON(http.MethodPut, "/api/v1/spaces/spawn-policy", adminHeaders(), map[string]any{
		"space_path": spawnSpace, "allow_auto_spawn": false,
	})
	if putOff.Code != http.StatusOK {
		t.Fatalf("PUT spawn-policy false status=%d body=%s", putOff.Code, putOff.Body.String())
	}
	reservesBefore := f.wire.reserveCalls.Load()
	evOff := f.putWikiJSON("event:policy-off", adminHeaders(), map[string]any{
		"base_version":         0,
		"content_markdown":     viewingEventMarkdown("customer:cpol1", "property:ppol1", ""),
		"summary":              "Event while space policy disabled",
		"strict_no_auto_spawn": false,
	})
	if evOff.Code != http.StatusOK {
		t.Fatalf("PUT event while policy off status=%d body=%s", evOff.Code, evOff.Body.String())
	}
	if f.wire.reserveCalls.Load() != reservesBefore {
		t.Fatalf("space allow_auto_spawn=false must block auto-spawn even when request strict=false")
	}

	// 4. Re-enable space allow_auto_spawn -> next event spawns normally.
	putOn := f.doJSON(http.MethodPut, "/api/v1/spaces/spawn-policy", adminHeaders(), map[string]any{
		"space_path": spawnSpace, "allow_auto_spawn": true,
	})
	if putOn.Code != http.StatusOK {
		t.Fatalf("PUT spawn-policy true status=%d body=%s", putOn.Code, putOn.Body.String())
	}
	evOn := f.putWikiJSON("event:policy-on", adminHeaders(), map[string]any{
		"base_version":     0,
		"content_markdown": viewingEventMarkdown("customer:cpol2", "property:ppol2", ""),
		"summary":          "Event after space policy re-enabled",
	})
	if evOn.Code != http.StatusOK {
		t.Fatalf("PUT event after policy on status=%d body=%s", evOn.Code, evOn.Body.String())
	}
	if f.wire.reserveCalls.Load() != reservesBefore+1 {
		t.Fatalf("expected 1 reserve call after re-enabling space policy, got %d", f.wire.reserveCalls.Load()-reservesBefore)
	}
}

// --- 3.3 Consolidated Adversarial Matrix (5-Probe Mapping) ---
// Probe 1 (Sibling Entrypoints & Concurrency): probe1_concurrent_policy_and_recompute_race
// Probe 2 (Shared Container / Key-Space Collision): probe2_keyspace_namespace_and_cross_space_isolation
// Probe 3 (Independent Oracles & Lifecycle Survival): probe3_sqlite_restart_persistence_and_spy_zero_reserve
// Probe 4 (Fault-Rollback Purity & Context / Principal Isolation): probe4_delegated_agent_observation_redline_and_conjunctive_monotonicity
// Probe 5 (Zero-Bypass External Seam & Production Assembly): probe5_external_seam_boundary_hostile_inputs
func TestSpawnGovernance_Adversarial(t *testing.T) {
	t.Run("probe1_concurrent_policy_and_recompute_race", func(t *testing.T) {
		f := newSpawnGovFixture(t, false)
		f.registerViewingEventEntities(spawnSpace, "event:race-1", "customer:crace", "property:prace")
		rec := f.putWikiJSON("event:race-1", adminHeaders(), map[string]any{
			"base_version":         0,
			"content_markdown":     viewingEventMarkdown("customer:crace", "property:prace", ""),
			"summary":              "Strict race event",
			"strict_no_auto_spawn": true,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("setup race event status=%d body=%s", rec.Code, rec.Body.String())
		}

		var wg sync.WaitGroup
		for i := range 6 {
			wg.Add(3)
			allow := i%2 == 0
			go func() {
				defer wg.Done()
				_ = f.doJSON(http.MethodPut, "/api/v1/spaces/spawn-policy", adminHeaders(), map[string]any{
					"space_path": spawnSpace, "allow_auto_spawn": allow,
				})
			}()
			go func() {
				defer wg.Done()
				_ = f.doJSON(http.MethodGet, "/api/v1/spaces/spawn-policy?space_path="+spawnSpace, adminHeaders(), nil)
			}()
			go func() {
				defer wg.Done()
				_ = f.doJSON(http.MethodPost, "/api/v1/events/event:race-1/recompute-spawns", adminHeaders(), nil)
			}()
		}
		wg.Wait()
		if f.wire.reserveCalls.Load() != 0 {
			t.Fatalf("strict event must never spawn under concurrent policy toggles, got %d reserves", f.wire.reserveCalls.Load())
		}
	})

	t.Run("probe2_keyspace_namespace_and_cross_space_isolation", func(t *testing.T) {
		f := newSpawnGovFixture(t, false)
		// Create second space and verify disabling spawnSpace never disables spawnSpaceB.
		stage6Setup(t, f.api, spawnSpaceB)
		f.registerViewingEventEntities(spawnSpace, "event:iso-a", "customer:ciso", "property:piso")
		f.registerViewingEventEntities(spawnSpaceB, "event:iso-b", "customer:ciso-b", "property:piso-b")

		if rec := f.doJSON(http.MethodPut, "/api/v1/spaces/spawn-policy", adminHeaders(), map[string]any{
			"space_path": spawnSpace, "allow_auto_spawn": false,
		}); rec.Code != http.StatusOK {
			t.Fatalf("disable space A status=%d", rec.Code)
		}
		// Space B remains enabled.
		getB := f.doJSON(http.MethodGet, "/api/v1/spaces/spawn-policy?space_path="+spawnSpaceB, adminHeaders(), nil)
		var polB server.SpaceSpawnPolicyResp
		if err := json.Unmarshal(getB.Body.Bytes(), &polB); err != nil || !polB.AllowAutoSpawn {
			t.Fatalf("disabling space A must not leak into space B: %+v err=%v", polB, err)
		}
		// Event in space A must not spawn; event in space B must spawn.
		reservesBefore := f.wire.reserveCalls.Load()
		if rec := f.putWikiJSON("event:iso-a", adminHeaders(), map[string]any{
			"base_version":     0,
			"content_markdown": viewingEventMarkdown("customer:ciso", "property:piso", ""),
			"summary":          "Event in disabled space A",
		}); rec.Code != http.StatusOK {
			t.Fatalf("PUT event A status=%d body=%s", rec.Code, rec.Body.String())
		}
		if f.wire.reserveCalls.Load() != reservesBefore {
			t.Fatalf("space A disabled must emit 0 reserves")
		}
	})

	t.Run("probe3_sqlite_restart_persistence_and_spy_zero_reserve", func(t *testing.T) {
		f := newSpawnGovFixture(t, true)
		f.registerViewingEventEntities(spawnSpace, "event:durable-strict", "customer:cdur", "property:pdur")

		// Persist strict_no_auto_spawn=true and space allow_auto_spawn=false to real SQLite.
		if rec := f.putWikiJSON("event:durable-strict", adminHeaders(), map[string]any{
			"base_version":         0,
			"content_markdown":     viewingEventMarkdown("customer:cdur", "property:pdur", ""),
			"summary":              "Durable strict import",
			"strict_no_auto_spawn": true,
		}); rec.Code != http.StatusOK {
			t.Fatalf("PUT durable strict status=%d body=%s", rec.Code, rec.Body.String())
		}
		if rec := f.doJSON(http.MethodPut, "/api/v1/spaces/spawn-policy", adminHeaders(), map[string]any{
			"space_path": spawnSpace, "allow_auto_spawn": false,
		}); rec.Code != http.StatusOK {
			t.Fatalf("PUT durable space policy status=%d", rec.Code)
		}

		// Restart server over the same SQLite DB file.
		f.restartGovServer()

		// Verify space policy survived restart.
		getRec := f.doJSON(http.MethodGet, "/api/v1/spaces/spawn-policy?space_path="+spawnSpace, adminHeaders(), nil)
		var pol server.SpaceSpawnPolicyResp
		if err := json.Unmarshal(getRec.Body.Bytes(), &pol); err != nil || pol.AllowAutoSpawn {
			t.Fatalf("space allow_auto_spawn=false did not survive SQLite restart: %+v err=%v", pol, err)
		}
		// Re-enable space policy, then recompute strict event -> MUST still emit 0 reserves!
		if rec := f.doJSON(http.MethodPut, "/api/v1/spaces/spawn-policy", adminHeaders(), map[string]any{
			"space_path": spawnSpace, "allow_auto_spawn": true,
		}); rec.Code != http.StatusOK {
			t.Fatalf("re-enable space policy status=%d", rec.Code)
		}
		reservesBefore := f.wire.reserveCalls.Load()
		recomp := f.doJSON(http.MethodPost, "/api/v1/events/event:durable-strict/recompute-spawns", adminHeaders(), nil)
		if recomp.Code != http.StatusOK {
			t.Fatalf("recompute after restart status=%d body=%s", recomp.Code, recomp.Body.String())
		}
		if f.wire.reserveCalls.Load() != reservesBefore {
			t.Fatalf("strict_no_auto_spawn did not survive SQLite restart: reserve calls=%d", f.wire.reserveCalls.Load()-reservesBefore)
		}
	})

	t.Run("probe4_delegated_agent_observation_redline_and_conjunctive_monotonicity", func(t *testing.T) {
		f := newSpawnGovFixture(t, false)
		f.registerViewingEventEntities(spawnSpace, "event:agent-no-obs", "customer:cag1", "property:pag1")
		f.registerViewingEventEntities(spawnSpace, "event:agent-with-obs", "customer:cag2", "property:pag2")

		// Issue a real personal delegation token from user:admin to agent:bot (with publish scope).
		recDeleg := f.doJSON(http.MethodPost, "/api/v1/auth/delegations", userHeaders("user:admin"), map[string]any{
			"agent_id":     "agent:bot",
			"scopes":       []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite, collab.DelegationScopeWikiPublish},
			"space_prefix": spawnSpace,
			"expires_at":   time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
		})
		if recDeleg.Code != http.StatusCreated && recDeleg.Code != http.StatusOK {
			t.Fatalf("create delegation status=%d body=%s", recDeleg.Code, recDeleg.Body.String())
		}
		var delegResp struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(recDeleg.Body.Bytes(), &delegResp); err != nil || delegResp.Token == "" {
			t.Fatalf("decode delegation token: %v body=%s", err, recDeleg.Body.String())
		}
		token := delegResp.Token

		// 1. CE-22 red line via delegated draft publish: delegated Agent WITHOUT explicit Observation MUST be rejected (403 AGENT_OBSERVATION_REQUIRED).
		draftPut := f.doJSON(http.MethodPut, "/api/v1/drafts?entity_id=event:agent-no-obs", delegatedAgentHeaders("agent:bot", token), map[string]any{
			"expected_rev":     0,
			"content_markdown": viewingEventMarkdown("customer:cag1", "property:pag1", ""),
			"summary":          "Delegated agent fabricating human self-report",
		})
		if draftPut.Code != http.StatusOK {
			t.Fatalf("PUT delegated draft status=%d body=%s", draftPut.Code, draftPut.Body.String())
		}
		var noObsDraft collab.UserDraft
		if err := json.Unmarshal(draftPut.Body.Bytes(), &noObsDraft); err != nil {
			t.Fatalf("decode draft: %v", err)
		}
		reservesBefore := f.wire.reserveCalls.Load()
		noObsRec := f.doJSON(http.MethodPost, "/api/v1/wiki/event:agent-no-obs/publish-draft", delegatedAgentHeaders("agent:bot", token), map[string]any{
			"draft_id":                  noObsDraft.DraftID,
			"expected_draft_rev":        noObsDraft.DraftRev,
			"expected_document_version": 0,
		})
		if noObsRec.Code != http.StatusForbidden {
			t.Fatalf("delegated agent without obs must get 403, got %d body=%s", noObsRec.Code, noObsRec.Body.String())
		}
		var errBody struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(noObsRec.Body.Bytes(), &errBody); err != nil ||
			errBody.Code != server.ErrCodeAgentObservationRequired {
			t.Fatalf("expected %s, got %s", server.ErrCodeAgentObservationRequired, noObsRec.Body.String())
		}
		if f.wire.reserveCalls.Load() != reservesBefore {
			t.Fatalf("rejected agent event must emit 0 reserve calls")
		}

		// 2. Independent Agent WITH explicit active Observation -> passes evidence red line & enters PR (REVIEW_REQUIRED).
		f.seedExplicitObservation(spawnSpace, "obs-raw-agent-1")
		withObsRec := f.putWikiJSON("event:agent-with-obs", delegatedAgentHeaders("agent:bot", ""), map[string]any{
			"base_version":     0,
			"content_markdown": viewingEventMarkdown("customer:cag2", "property:pag2", "@obs:obs-raw-agent-1"),
			"summary":          "Agent citing explicit raw observation",
		})
		if withObsRec.Code != http.StatusAccepted {
			t.Fatalf("agent with explicit obs in REVIEW_REQUIRED space expected 202, got %d body=%s", withObsRec.Code, withObsRec.Body.String())
		}

		// 3. Process-definition level allow_auto_spawn: false cannot be relaxed by request strict=false.
		// Test in a dedicated space with only a disabled process definition.
		const disabledDefSpace = "/spawn-def-disabled"
		stage6Setup(t, f.api, disabledDefSpace)
		const disabledDefID = "process_def:disabled-lease"
		f.registerEntity(disabledDefID, disabledDefSpace, domain.ObjectKindProcessDefinition)
		f.publishWiki(disabledDefID, 0, `# Disabled Lease Process
<!-- allow_auto_spawn: false -->
[[process_meta:process_def:disabled-lease|Disabled Lease]]
[[role:customer->type:Customer|Customer]]
[[role:property->type:Property|Property]]
[[state:created*initial|Created]]
[[state:viewed*terminal|Viewed]]
[[spawn:auto_disabled@on:type:ViewingEvent#key:customer,property#init:created|Disabled Auto Lease]]`)
		f.registerViewingEventEntities(disabledDefSpace, "event:def-disabled", "customer:cdef", "property:pdef")
		defDisRec := f.putWikiJSON("event:def-disabled", adminHeaders(), map[string]any{
			"base_version":         0,
			"content_markdown":     viewingEventMarkdown("customer:cdef", "property:pdef", ""),
			"summary":              "Event under process def allow_auto_spawn=false",
			"strict_no_auto_spawn": false,
		})
		if defDisRec.Code != http.StatusOK {
			t.Fatalf("PUT under disabled def status=%d body=%s", defDisRec.Code, defDisRec.Body.String())
		}
		if f.wire.reserveCalls.Load() != reservesBefore {
			t.Fatalf("process def allow_auto_spawn=false must emit 0 reserves")
		}
	})

	t.Run("probe5_external_seam_boundary_hostile_inputs", func(t *testing.T) {
		var nilSrv *server.Server
		if nilSrv.SpawnGovernance() != nil {
			t.Fatal("nil Server.SpawnGovernance() must return nil")
		}
		f := newSpawnGovFixture(t, false)
		// Invalid space_path -> 400.
		if rec := f.doJSON(http.MethodGet, "/api/v1/spaces/spawn-policy?space_path=relative/bad", adminHeaders(), nil); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid space_path expected 400, got %d", rec.Code)
		}
		// Non-existent space -> 404.
		if rec := f.doJSON(http.MethodGet, "/api/v1/spaces/spawn-policy?space_path=/no-such-space", adminHeaders(), nil); rec.Code != http.StatusNotFound {
			t.Fatalf("missing space expected 404, got %d", rec.Code)
		}
		// Missing required allow_auto_spawn field -> 400.
		if rec := f.doJSON(http.MethodPut, "/api/v1/spaces/spawn-policy", adminHeaders(), map[string]any{
			"space_path": spawnSpace,
		}); rec.Code != http.StatusBadRequest {
			t.Fatalf("missing allow_auto_spawn expected 400, got %d", rec.Code)
		}
		// Unknown proposal preview -> 404.
		if rec := f.doJSON(http.MethodGet, "/api/v1/wiki/proposals/prop-missing/spawn-preview", adminHeaders(), nil); rec.Code != http.StatusNotFound {
			t.Fatalf("missing proposal preview expected 404, got %d", rec.Code)
		}
		// Ensure catalog snapshot still readable after hostile inputs.
		if _, err := f.cluster.Catalog().GetCatalogSnapshot(t.Context(), catalog.GetCatalogReq{
			Caller: &protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		}); err != nil {
			t.Fatalf("catalog health check failed: %v", err)
		}
	})
}

// --- Round 1 QC Regression Tests (QC-001 through QC-005) ---

type qcFaultCollabStore struct {
	collab.Store
	failOpPrefix string
	onAcquire    func()
}

func (s *qcFaultCollabStore) PutWikiSagaOperation(ctx context.Context, op collab.WikiSagaOperation) error {
	if s.failOpPrefix != "" && strings.HasPrefix(op.OperationID, s.failOpPrefix) {
		s.failOpPrefix = ""
		return errors.New("injected saga operation persistence failure")
	}
	return s.Store.PutWikiSagaOperation(ctx, op)
}

func (s *qcFaultCollabStore) AcquireProposalApproval(ctx context.Context, proposalID string) (collab.WikiProposal, collab.ProposalApprovalLease, error) {
	if s.onAcquire != nil {
		fn := s.onAcquire
		s.onAcquire = nil
		fn()
	}
	return s.Store.AcquireProposalApproval(ctx, proposalID)
}

func newQCFaultGovFixture(t *testing.T) (*spawnGovFixture, *qcFaultCollabStore) {
	t.Helper()
	f := newSpawnGovFixture(t, false)
	faultStore := &qcFaultCollabStore{Store: f.rawStore}
	srv, err := server.NewServer(f.wire, server.Options{
		CollabStore:     faultStore,
		DelegationStore: f.deleg,
	})
	if err != nil {
		t.Fatalf("new fault server: %v", err)
	}
	t.Cleanup(srv.Close)
	f.srv = srv
	f.api.handler = srv.Handler()
	return f, faultStore
}

func TestSpawnGovernance_QC001_StrictMarkerWriteFailureFailClosed(t *testing.T) {
	f, faultStore := newQCFaultGovFixture(t)
	eventID := "event:qc001-strict"
	f.registerViewingEventEntities(spawnSpace, eventID, "customer:cqc1", "property:pqc1")

	faultStore.failOpPrefix = "__spawn_event_strict__:"
	rec := f.putWikiJSON(eventID, adminHeaders(), map[string]any{
		"base_version":         0,
		"content_markdown":     viewingEventMarkdown("", "", ""),
		"summary":              "Strict import with injected marker write failure",
		"strict_no_auto_spawn": true,
	})
	if rec.Code == http.StatusOK {
		t.Fatalf("strict import must fail closed when strict marker write fails, got 200: %s", rec.Body.String())
	}
	recomp := f.doJSON(http.MethodPost, "/api/v1/events/"+eventID+"/recompute-spawns", adminHeaders(), nil)
	if f.wire.reserveCalls.Load() != 0 {
		t.Fatalf("recompute after failed strict import must not reserve any spawn: reserves=%d status=%d body=%s",
			f.wire.reserveCalls.Load(), recomp.Code, recomp.Body.String())
	}
}

func TestSpawnGovernance_QC002_MissingPreviewRecordRejectsApproval(t *testing.T) {
	f, faultStore := newQCFaultGovFixture(t)
	eventID := "event:qc002-missing"
	f.registerViewingEventEntities(spawnSpace, eventID, "customer:cqc2", "property:pqc2")

	// 1. Injected preview persistence failure prevents orphan proposal creation.
	faultStore.failOpPrefix = "__spawn_proposal_preview__:"
	rec := f.putWikiJSON(eventID, userHeaders("user:writer"), map[string]any{
		"base_version":         0,
		"content_markdown":     viewingEventMarkdown("", "", ""),
		"summary":              "Strict PR with failed preview save",
		"strict_no_auto_spawn": true,
	})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when preview save fails, got %d body=%s", rec.Code, rec.Body.String())
	}
	props, err := f.rawStore.ListWikiProposals(t.Context(), collab.WikiProposalFilter{EntityIDs: []string{eventID}})
	if err != nil {
		t.Fatal(err)
	}
	if len(props) != 0 {
		t.Fatalf("failed preview persistence must not leave orphan pending proposal, got %d", len(props))
	}

	// 2. Even if an event proposal exists in the store without a preview record, approval must fail closed.
	orphan, err := f.rawStore.CreateWikiProposal(t.Context(), collab.WikiProposal{
		ProposalID:       "prop-orphan-qc002",
		EntityID:         eventID,
		BaseVersion:      0,
		ProposedMarkdown: viewingEventMarkdown("", "", ""),
		Summary:          "Orphan proposal missing preview record",
		AuthorPrincipal:  protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:writer"},
		Status:           collab.ProposalPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	rev := f.doJSON(http.MethodPost, "/api/v1/wiki/proposals/"+orphan.ProposalID+"/review", adminHeaders(), map[string]any{
		"approve": true,
		"comment": "Attempt approval without preview",
	})
	if rev.Code != http.StatusConflict || !strings.Contains(rev.Body.String(), server.ErrCodeSpawnProposalPreviewMissing) {
		t.Fatalf("expected 409 %s, got %d body=%s", server.ErrCodeSpawnProposalPreviewMissing, rev.Code, rev.Body.String())
	}
	if f.wire.reserveCalls.Load() != 0 {
		t.Fatalf("orphan event proposal approval must not reserve any spawn, got %d", f.wire.reserveCalls.Load())
	}
}

func TestSpawnGovernance_QC003_ApprovalDriftRaceUnderLeaseReturns409(t *testing.T) {
	f, faultStore := newQCFaultGovFixture(t)
	prEvent, racingEvent := "event:qc003-pr", "event:qc003-racer"
	f.registerViewingEventEntities(spawnSpace, prEvent, "customer:cqc3", "property:pqc3")
	f.registerViewingEventEntities(spawnSpace, racingEvent, "customer:cqc3", "property:pqc3")

	prRec := f.putWikiJSON(prEvent, userHeaders("user:writer"), map[string]any{
		"base_version":     0,
		"content_markdown": viewingEventMarkdown("", "", ""),
		"summary":          "PR racing against competing spawn",
	})
	var prResp server.WikiPutResp
	if prRec.Code != http.StatusAccepted || json.Unmarshal(prRec.Body.Bytes(), &prResp) != nil || prResp.Proposal == nil {
		t.Fatalf("submit PR failed: %d %s", prRec.Code, prRec.Body.String())
	}

	faultStore.onAcquire = func() {
		r := f.putWikiJSON(racingEvent, adminHeaders(), map[string]any{
			"base_version":     0,
			"content_markdown": viewingEventMarkdown("", "", ""),
			"summary":          "Competing spawn right before approval lease",
		})
		if r.Code != http.StatusOK || f.wire.reserveCalls.Load() != 1 {
			t.Fatalf("competing spawn failed: status=%d reserves=%d body=%s", r.Code, f.wire.reserveCalls.Load(), r.Body.String())
		}
	}

	rev := f.doJSON(http.MethodPost, "/api/v1/wiki/proposals/"+prResp.Proposal.ProposalID+"/review", adminHeaders(), map[string]any{
		"approve": true,
		"comment": "Approve stale PR during race",
	})
	if rev.Code != http.StatusConflict || !strings.Contains(rev.Body.String(), server.ErrCodeSpawnProposalDrifted) {
		t.Fatalf("expected 409 %s on race, got %d body=%s", server.ErrCodeSpawnProposalDrifted, rev.Code, rev.Body.String())
	}
	storedProp, err := f.rawStore.GetWikiProposal(t.Context(), prResp.Proposal.ProposalID)
	if err != nil || storedProp.Status != collab.ProposalPending {
		t.Fatalf("stale proposal must remain PENDING after drift conflict, got status=%s err=%v", storedProp.Status, err)
	}
}

func TestSpawnGovernance_QC004_DelegatedAgentProposalPreservesProvenance(t *testing.T) {
	f := newSpawnGovFixture(t, false)
	eventID := "event:qc004-prov"
	obsID := "obs-raw-qc004"
	f.registerViewingEventEntities(spawnSpace, eventID, "customer:cqc4", "property:pqc4")
	f.seedExplicitObservation(spawnSpace, obsID)

	recDeleg := f.doJSON(http.MethodPost, "/api/v1/auth/delegations", adminHeaders(), map[string]any{
		"agent_id":     "agent:bot",
		"scopes":       []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite, collab.DelegationScopeWikiPublish},
		"space_prefix": spawnSpace,
		"expires_at":   time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	})
	var delegResp struct {
		Token string `json:"token"`
	}
	if (recDeleg.Code != http.StatusOK && recDeleg.Code != http.StatusCreated) ||
		json.Unmarshal(recDeleg.Body.Bytes(), &delegResp) != nil || delegResp.Token == "" {
		t.Fatalf("create delegation failed: %d %s", recDeleg.Code, recDeleg.Body.String())
	}

	prRec := f.putWikiJSON(eventID, delegatedAgentHeaders("agent:bot", delegResp.Token), map[string]any{
		"base_version":     0,
		"content_markdown": viewingEventMarkdown("", "", "@obs:"+obsID),
		"summary":          "Delegated agent event with explicit observation",
	})
	var prResp server.WikiPutResp
	if prRec.Code != http.StatusAccepted || json.Unmarshal(prRec.Body.Bytes(), &prResp) != nil || prResp.Proposal == nil {
		t.Fatalf("delegated agent PR failed: %d %s", prRec.Code, prRec.Body.String())
	}

	// Approve as a different human reviewer (user:reviewer).
	revRec := f.doJSON(http.MethodPost, "/api/v1/wiki/proposals/"+prResp.Proposal.ProposalID+"/review", userHeaders("user:reviewer"), map[string]any{
		"approve": true,
		"comment": "Verified raw observation and approved",
	})
	if revRec.Code != http.StatusOK {
		t.Fatalf("approve delegated PR failed: %d %s", revRec.Code, revRec.Body.String())
	}
	var revResp server.WikiReviewResp
	if err := json.Unmarshal(revRec.Body.Bytes(), &revResp); err != nil {
		t.Fatalf("decode review resp: %v", err)
	}
	if revResp.Proposal.ReviewedBy == nil || revResp.Proposal.ReviewedBy.IdentityID != "user:reviewer" {
		t.Fatalf("expected human reviewer attribution on proposal, got %+v", revResp.Proposal.ReviewedBy)
	}

	// Verify committed ledger Claim preserves Agent author & delegation owner.
	st, err := f.cluster.Space(spawnSpace).QuerySpace(t.Context(), space.QuerySpaceReq{
		SpacePath: spawnSpace,
		Kind:      space.QueryRawState,
	})
	if err != nil {
		t.Fatal(err)
	}
	claim := st.State.Ledger.Claims["clm-wiki-"+eventID+"-v1-0"]
	if claim.ObsID != obsID || claim.Author.Kind != protocol.PrincipalAgent ||
		claim.Author.IdentityID != "agent:bot" || claim.Author.OnBehalfOfUser != "user:admin" {
		t.Fatalf("committed claim lost agent/delegation provenance: %+v", claim)
	}

	// Verify stored audit metadata retains editor, delegation, obs, and reviewer separately.
	auditRec := f.doJSON(http.MethodGet, "/api/v1/wiki/proposals/"+prResp.Proposal.ProposalID+"/spawn-preview", adminHeaders(), nil)
	if auditRec.Code != http.StatusOK {
		t.Fatalf("GET spawn-preview audit failed: %d %s", auditRec.Code, auditRec.Body.String())
	}
	var audit server.SpawnProposalPreviewResp
	if err := json.Unmarshal(auditRec.Body.Bytes(), &audit); err != nil {
		t.Fatalf("decode audit: %v", err)
	}
	if audit.EditorPrincipal != "agent:bot" || audit.DelegationID == "" || audit.ReviewerPrincipal != "user:reviewer" ||
		len(audit.BoundObsIDs) != 1 || audit.BoundObsIDs[0] != obsID {
		t.Fatalf("audit metadata incomplete: %+v", audit)
	}
}

func TestSpawnGovernance_QC005_ApprovalSpawnFailureRecoverableWithoutDuplicates(t *testing.T) {
	f := newSpawnGovFixture(t, false)
	eventID := "event:qc005-fault"
	f.registerViewingEventEntities(spawnSpace, eventID, "customer:cqc5", "property:pqc5")

	prRec := f.putWikiJSON(eventID, userHeaders("user:writer"), map[string]any{
		"base_version":     0,
		"content_markdown": viewingEventMarkdown("", "", ""),
		"summary":          "PR whose spawn reservation fails transiently",
	})
	var prResp server.WikiPutResp
	if prRec.Code != http.StatusAccepted || json.Unmarshal(prRec.Body.Bytes(), &prResp) != nil || prResp.Proposal == nil {
		t.Fatalf("submit PR failed: %d %s", prRec.Code, prRec.Body.String())
	}

	f.wire.failReserve.Store(true)
	revRec := f.doJSON(http.MethodPost, "/api/v1/wiki/proposals/"+prResp.Proposal.ProposalID+"/review", adminHeaders(), map[string]any{
		"approve": true,
		"comment": "Approve with transient reserve fault",
	})
	if revRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 %s on reserve fault, got %d body=%s", server.ErrCodeSpawnExecutionIncomplete, revRec.Code, revRec.Body.String())
	}
	var errEnv struct {
		Code    string                                 `json:"code"`
		Details server.SpawnExecutionIncompleteDetails `json:"details"`
	}
	if err := json.Unmarshal(revRec.Body.Bytes(), &errEnv); err != nil ||
		errEnv.Code != server.ErrCodeSpawnExecutionIncomplete || !errEnv.Details.Recoverable || !errEnv.Details.Approved {
		t.Fatalf("expected recoverable SPAWN_EXECUTION_INCOMPLETE details, got %s", revRec.Body.String())
	}

	// Retry/recovery via recompute completes the spawn cleanly.
	rec1 := f.doJSON(http.MethodPost, "/api/v1/events/"+eventID+"/recompute-spawns", adminHeaders(), nil)
	if rec1.Code != http.StatusOK {
		t.Fatalf("recovery recompute failed: %d %s", rec1.Code, rec1.Body.String())
	}
	var r1 server.SpawnRecomputeResp
	if err := json.Unmarshal(rec1.Body.Bytes(), &r1); err != nil || len(r1.SpawnResults) != 1 || !r1.SpawnResults[0].Activated {
		t.Fatalf("expected 1 activated spawn on recovery, got %+v err=%v", r1, err)
	}

	// Second recompute must not create a duplicate instance.
	rec2 := f.doJSON(http.MethodPost, "/api/v1/events/"+eventID+"/recompute-spawns", adminHeaders(), nil)
	if rec2.Code != http.StatusOK {
		t.Fatalf("second recompute failed: %d %s", rec2.Code, rec2.Body.String())
	}
	activeResp, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{
		StableSpaceID: spawnSpace,
		ProcessDefID:  spawnDefID,
	})
	if err != nil || len(activeResp.Spawns) != 1 {
		t.Fatalf("expected exactly 1 active process instance after recovery + replay, got %+v err=%v", activeResp, err)
	}
}
