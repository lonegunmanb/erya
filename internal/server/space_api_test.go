package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/server"
)

func adminPrincipal() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
}

func agentTestPrincipal(identity, onBehalfOf, batchID string) protocol.CallerPrincipal {
	return protocol.CallerPrincipal{
		Kind:           protocol.PrincipalAgent,
		IdentityID:     identity,
		OnBehalfOfUser: onBehalfOf,
		BatchID:        batchID,
	}
}

func agentTestHeaders(identity, onBehalfOf, batchID string) map[string]string {
	headers := headersFor(protocol.PrincipalAgent, identity)
	if onBehalfOf != "" {
		headers[server.HeaderOnBehalfOf] = onBehalfOf
	}
	if batchID != "" {
		headers[server.HeaderBatchID] = batchID
	}
	return headers
}

func setTestMode(t *testing.T, api *testAPI, admin map[string]string, path, mode string) {
	t.Helper()
	mustAPICommand(t, api, http.MethodPut, "/api/v1/spaces/mode", admin,
		map[string]any{"space_path": path, "explicit_mode": mode}, http.StatusOK)
}

func registerTestCeiling(
	t *testing.T,
	api *testAPI,
	admin map[string]string,
	agentID string,
	maxPerm int,
	prefixes []string,
) {
	t.Helper()
	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin,
		map[string]any{
			"agent_id":         agentID,
			"max_perm":         maxPerm,
			"allowed_prefixes": prefixes,
		}, http.StatusOK)
}

func mustApplyMutation(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	req map[string]any,
	wantStatus int,
) space.ApplyMutationResp {
	t.Helper()
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/mutations", headers, req)
	if status != wantStatus {
		t.Fatalf("apply mutation status = %d body=%s, want %d", status, raw, wantStatus)
	}
	var resp space.ApplyMutationResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode apply mutation response: %v body=%s", err, raw)
	}
	if !resp.Accepted {
		t.Fatalf("apply mutation not accepted: %+v body=%s", resp, raw)
	}
	return resp
}

func mustQuerySpace(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	req map[string]any,
) space.QuerySpaceResp {
	t.Helper()
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/query", headers, req)
	if status != http.StatusOK {
		t.Fatalf("query space status = %d body=%s, want 200", status, raw)
	}
	var resp space.QuerySpaceResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode query space response: %v body=%s", err, raw)
	}
	return resp
}

func mustSnapshot(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	spacePath string,
) domain.EvalSnapshot {
	t.Helper()
	resp := mustQuerySpace(t, api, headers, map[string]any{
		"space_path": spacePath,
		"kind":       space.QueryEvalSnapshot,
	})
	if resp.Snapshot == nil {
		t.Fatalf("query snapshot for %s returned nil snapshot", spacePath)
	}
	return *resp.Snapshot
}

func mustRawState(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	spacePath string,
) domain.SpaceState {
	t.Helper()
	resp := mustQuerySpace(t, api, headers, map[string]any{
		"space_path": spacePath,
		"kind":       space.QueryRawState,
	})
	if resp.State == nil {
		t.Fatalf("query raw state for %s returned nil state", spacePath)
	}
	return *resp.State
}

func assertFactStatus(
	t *testing.T,
	snap domain.EvalSnapshot,
	predicate string,
	args []string,
	want domain.EpistemicStatus,
) domain.GroundedFact {
	t.Helper()
	fact := domain.QueryFactStatus(snap, predicate, args...)
	if fact.Status != want {
		t.Fatalf("%s%v status = %s, want %s (fact=%+v)",
			predicate, args, fact.Status, want, fact)
	}
	return fact
}

func assertFactRoots(
	t *testing.T,
	fact domain.GroundedFact,
	wantSupport, wantRefute []string,
) {
	t.Helper()
	if !slices.Equal(fact.SupportingRootObsIDs, wantSupport) {
		t.Fatalf("supporting roots = %v, want %v", fact.SupportingRootObsIDs, wantSupport)
	}
	if !slices.Equal(fact.RefutingRootObsIDs, wantRefute) {
		t.Fatalf("refuting roots = %v, want %v", fact.RefutingRootObsIDs, wantRefute)
	}
}

func scalarTerm(origin, name string, arity int) domain.TermDef {
	roles := make([]domain.RoleDef, arity)
	for i := range roles {
		roles[i] = domain.RoleDef{Name: string(rune('a' + i)), EntityKind: "string"}
	}
	return domain.TermDef{
		Name: name, Kind: domain.TermPredicate, Roles: roles,
		Lifecycle: domain.LifecycleActive, OriginSpace: origin, Version: 1,
	}
}

func fourNumbersOntology(origin string) domain.WriteMutation {
	return domain.WriteMutation{
		Terms: []domain.TermDef{
			{Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: origin, Version: 1},
			scalarTerm(origin, "removal", 2),
			scalarTerm(origin, "actor", 2),
			scalarTerm(origin, "passed_by", 2),
			scalarTerm(origin, "took_part", 2),
			scalarTerm(origin, "custody_authorized", 2),
			scalarTerm(origin, "received_money", 2),
			scalarTerm(origin, "risk", 1),
			scalarTerm(origin, "incident", 1),
			scalarTerm(origin, "exposure", 1),
			scalarTerm(origin, "derived", 1),
			scalarTerm(origin, "marker", 1),
			scalarTerm(origin, "flagged", 1),
		},
		Rules: []domain.RuleDef{{
			ID: "r_took_part", MangleClause: "took_part(P, I) :- removal(E, I), actor(E, P).",
			Lifecycle: domain.LifecycleActive, OriginSpace: origin, Version: 1,
		}},
	}
}

func fourNumbersStoryMutation(origin string, author protocol.CallerPrincipal) domain.WriteMutation {
	return domain.WriteMutation{
		Observations: []domain.Observation{
			{
				ID: "obs_removal", SpacePath: origin, SourceID: "src-removal",
				SourceKind: domain.SourceDirectRecord, Excerpt: "证据：obs_removal", Author: author,
			},
			{
				ID: "obs_actor", SpacePath: origin, SourceID: "src-actor",
				SourceKind: domain.SourceFirsthandWitness, Excerpt: "证据：obs_actor", Author: author,
			},
		},
		Mentions: []domain.ScopedMention{
			{ID: "m:r1", ObsID: "obs_actor", EntityKind: "person", SurfaceText: "m:r1"},
			{ID: "m:a", ObsID: "obs_actor", EntityKind: "person", SurfaceText: "m:a"},
			{ID: "m:b", ObsID: "obs_actor", EntityKind: "person", SurfaceText: "m:b"},
			{ID: "m:c", ObsID: "obs_actor", EntityKind: "person", SurfaceText: "m:c"},
			{ID: "m:d", ObsID: "obs_actor", EntityKind: "person", SurfaceText: "m:d"},
			{ID: "m:e", ObsID: "obs_actor", EntityKind: "person", SurfaceText: "m:e"},
		},
		Claims: []domain.Claim{
			{ID: "c_removal", ObsID: "obs_removal", Predicate: "removal", ArgMentionIDs: []string{"m:r1", "B1"}, Polarity: domain.PolarityPositive, Author: author},
			{ID: "c_actor_a", ObsID: "obs_actor", Predicate: "actor", ArgMentionIDs: []string{"m:r1", "m:a"}, Polarity: domain.PolarityPositive, Author: author},
			{ID: "c_actor_b", ObsID: "obs_actor", Predicate: "actor", ArgMentionIDs: []string{"m:r1", "m:b"}, Polarity: domain.PolarityPositive, Author: author},
			{ID: "c_actor_c", ObsID: "obs_actor", Predicate: "actor", ArgMentionIDs: []string{"m:r1", "m:c"}, Polarity: domain.PolarityPositive, Author: author},
			{ID: "c_actor_d", ObsID: "obs_actor", Predicate: "actor", ArgMentionIDs: []string{"m:r1", "m:d"}, Polarity: domain.PolarityPositive, Author: author},
			{ID: "c_passed_e", ObsID: "obs_actor", Predicate: "passed_by", ArgMentionIDs: []string{"m:r1", "m:e"}, Polarity: domain.PolarityPositive, Author: author},
		},
	}
}

func TestSpaceAPI_FourNumbersAndWikipediaGovernanceOverHTTP(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	adminP := adminPrincipal()
	aliceHeaders := headersFor(protocol.PrincipalUser, "user:alice")
	agent := agentTestPrincipal("agent:extractor", "user:alice", "batch-bad-99")
	agentHeaders := agentTestHeaders("agent:extractor", "user:alice", "batch-bad-99")

	grantTestPermission(t, api, admin, "/", "user:alice", int(domain.PermAll))
	grantTestPermission(t, api, admin, "/general", "agent:extractor", int(domain.PermRead|domain.PermWrite))
	registerTestCeiling(t, api, admin, "agent:extractor", int(domain.PermRead|domain.PermWrite), []string{"/general"})
	setTestMode(t, api, admin, "/general", "REVIEW_REQUIRED")

	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/general",
		"summary":    "注册四幕剧词表与规则",
		"mutation":   fourNumbersOntology("/general"),
	}, http.StatusOK)
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/general",
		"summary":    "写入四幕剧基础证据",
		"mutation":   fourNumbersStoryMutation("/general", adminP),
	}, http.StatusOK)

	queuedMutation := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs_agent", SpacePath: "/general", SourceID: "src-agent",
			SourceKind: domain.SourceDirectRecord, Excerpt: "Agent 提取证据", Author: agent,
		}},
		Mentions: []domain.ScopedMention{{
			ID: "m:agent", ObsID: "obs_agent", EntityKind: "person", SurfaceText: "代理实体",
		}},
		Claims: []domain.Claim{{
			ID: "c_agent_flag", ObsID: "obs_agent", Predicate: "flagged",
			ArgMentionIDs: []string{"m:agent"}, Polarity: domain.PolarityPositive, Author: agent,
		}},
	}
	queued := mustApplyMutation(t, api, agentHeaders, map[string]any{
		"space_path": "/general",
		"summary":    "Agent 提交待审提取",
		"mutation":   queuedMutation,
	}, http.StatusAccepted)
	if queued.Result.Outcome != domain.OutcomeQueuedForReview || queued.Result.Pending == nil {
		t.Fatalf("agent submission outcome = %+v, want queued pending", queued.Result)
	}
	pendingID := queued.Result.Pending.ID

	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/pending/"+pendingID+"/review", admin,
		map[string]any{"space_path": "/general", "approve": true, "comment": "   "})
	assertAPIError(t, status, http.StatusBadRequest, "REVIEW_COMMENT_REQUIRED", raw)

	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/pending/"+pendingID+"/review", aliceHeaders,
		map[string]any{"space_path": "/general", "approve": true, "comment": "人审通过：保留代理提取"})
	if status != http.StatusOK {
		t.Fatalf("review approve status = %d body=%s, want 200", status, raw)
	}
	var reviewed space.ReviewPendingResp
	if err := json.Unmarshal(raw, &reviewed); err != nil || !reviewed.Accepted {
		t.Fatalf("review decode err=%v resp=%+v body=%s", err, reviewed, raw)
	}

	snap := mustSnapshot(t, api, aliceHeaders, "/general")
	for _, actorID := range []string{"m:a", "m:b", "m:c", "m:d"} {
		fact := assertFactStatus(t, snap, "took_part", []string{actorID, "B1"}, domain.StatusSupported)
		assertFactRoots(t, fact, []string{"obs_actor", "obs_removal"}, nil)
	}
	assertFactStatus(t, snap, "took_part", []string{"m:e", "B1"}, domain.StatusUnknown)
	assertFactStatus(t, snap, "flagged", []string{"m:agent"}, domain.StatusSupported)

	runHearsayAndRetractionAct(t, api, admin, adminP, aliceHeaders)
	runBotRollbackAct(t, api, admin, aliceHeaders, agent, agentHeaders)
}

func runHearsayAndRetractionAct(
	t *testing.T,
	api *testAPI,
	admin map[string]string,
	adminP protocol.CallerPrincipal,
	aliceHeaders map[string]string,
) {
	t.Helper()
	hearsay := domain.WriteMutation{
		Observations: []domain.Observation{
			{ID: "obs_w1", SpacePath: "/general", SourceID: "src-w1", SourceKind: domain.SourceFirsthandWitness, Excerpt: "目击者一", Author: adminP},
			{ID: "rep_1", SpacePath: "/general", SourceID: "src-r1", SourceKind: domain.SourceHearsayRepost, CitesObsIDs: []string{"obs_w1"}, Excerpt: "转述一", Author: adminP},
			{ID: "rep_2", SpacePath: "/general", SourceID: "src-r2", SourceKind: domain.SourceHearsayRepost, CitesObsIDs: []string{"obs_w1"}, Excerpt: "转述二", Author: adminP},
			{ID: "rep_3", SpacePath: "/general", SourceID: "src-r3", SourceKind: domain.SourceHearsayRepost, CitesObsIDs: []string{"obs_w1"}, Excerpt: "转述三", Author: adminP},
			{ID: "obs_w2", SpacePath: "/general", SourceID: "src-w2", SourceKind: domain.SourceFirsthandWitness, Excerpt: "否认目击者", Author: adminP},
		},
		Claims: []domain.Claim{
			{ID: "c_money_pos", ObsID: "obs_w1", Predicate: "received_money", ArgMentionIDs: []string{"m:d", "B1"}, Polarity: domain.PolarityPositive, Author: adminP},
			{ID: "c_money_rep", ObsID: "rep_1", Predicate: "received_money", ArgMentionIDs: []string{"m:d", "B1"}, Polarity: domain.PolarityPositive, Author: adminP},
			{ID: "c_money_neg", ObsID: "obs_w2", Predicate: "received_money", ArgMentionIDs: []string{"m:d", "B1"}, Polarity: domain.PolarityNegative, Author: adminP},
		},
	}
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/general",
		"summary":    "写入传闻与否认",
		"mutation":   hearsay,
	}, http.StatusOK)

	snap := mustSnapshot(t, api, aliceHeaders, "/general")
	contested := assertFactStatus(t, snap, "received_money", []string{"m:d", "B1"}, domain.StatusContested)
	assertFactRoots(t, contested, []string{"obs_w1"}, []string{"obs_w2"})

	retract := domain.WriteMutation{Tombstones: []domain.Tombstone{{
		ID: "tb_w1", TargetKind: domain.TargetObservation, TargetID: "obs_w1",
		Reason: "目击者撤回", Author: adminP,
	}}}
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/general",
		"summary":    "撤回目击者一",
		"mutation":   retract,
	}, http.StatusOK)

	retractedSnap := mustSnapshot(t, api, aliceHeaders, "/general")
	refuted := assertFactStatus(t, retractedSnap, "received_money", []string{"m:d", "B1"}, domain.StatusRefuted)
	assertFactRoots(t, refuted, nil, []string{"obs_w2"})
	assertFactStatus(t, retractedSnap, "took_part", []string{"m:d", "B1"}, domain.StatusSupported)
}

func runBotRollbackAct(
	t *testing.T,
	api *testAPI,
	admin map[string]string,
	aliceHeaders map[string]string,
	agent protocol.CallerPrincipal,
	agentHeaders map[string]string,
) {
	t.Helper()
	setTestMode(t, api, admin, "/general", "AUTOPILOT")
	botMutation := domain.WriteMutation{Claims: []domain.Claim{
		{ID: "bot-claim-1", ObsID: "obs_actor", Predicate: "flagged", ArgMentionIDs: []string{"m:a"}, Polarity: domain.PolarityPositive, Author: agent},
		{ID: "bot-claim-2", ObsID: "obs_actor", Predicate: "flagged", ArgMentionIDs: []string{"m:b"}, Polarity: domain.PolarityPositive, Author: agent},
		{ID: "bot-claim-3", ObsID: "obs_actor", Predicate: "flagged", ArgMentionIDs: []string{"m:c"}, Polarity: domain.PolarityPositive, Author: agent},
	}}
	botResp := mustApplyMutation(t, api, agentHeaders, map[string]any{
		"space_path": "/general",
		"summary":    "故障批次误写",
		"mutation":   botMutation,
	}, http.StatusOK)
	if botResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("autopilot bot outcome = %s, want COMMITTED", botResp.Result.Outcome)
	}
	before := mustSnapshot(t, api, aliceHeaders, "/general")
	assertFactStatus(t, before, "flagged", []string{"m:a"}, domain.StatusSupported)

	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/rollback-bot", admin, map[string]any{
		"space_path": "/general",
		"req": domain.BotRollbackReq{
			AgentIdentity: "agent:extractor",
			BatchID:       "batch-bad-99",
			Reason:        "回滚故障 Agent 批次",
		},
	})
	if status != http.StatusOK {
		t.Fatalf("rollback-bot status = %d body=%s, want 200", status, raw)
	}
	var rollback space.RollbackBotResp
	if err := json.Unmarshal(raw, &rollback); err != nil || !rollback.Accepted {
		t.Fatalf("rollback decode err=%v resp=%+v body=%s", err, rollback, raw)
	}
	if len(rollback.Result.RolledBackRevIDs) == 0 {
		t.Fatalf("rollback did not record rolled back revisions: %+v", rollback.Result)
	}
	if len(rollback.Result.SkippedApprovedIDs) == 0 {
		t.Fatalf("rollback did not preserve human-approved revision: %+v", rollback.Result)
	}
	if rollback.Result.TombstoneCount != 3 {
		t.Fatalf("rollback tombstone count = %d, want 3", rollback.Result.TombstoneCount)
	}

	after := mustSnapshot(t, api, aliceHeaders, "/general")
	if got := domain.QueryFactStatus(after, "flagged", "m:a").Status; got == domain.StatusSupported {
		t.Fatalf("rolled back flagged(m:a) still SUPPORTED")
	}
	assertFactStatus(t, after, "flagged", []string{"m:agent"}, domain.StatusSupported)
	assertFactStatus(t, after, "took_part", []string{"m:d", "B1"}, domain.StatusSupported)
}

func entityTerm(origin, name string, publicBaseline bool) domain.TermDef {
	return domain.TermDef{
		Name: name, Kind: domain.TermEntityKind, PublicBaseline: publicBaseline,
		Lifecycle: domain.LifecycleActive, OriginSpace: origin, Version: 1,
	}
}

func relationTerm(origin, name string, publicBaseline bool) domain.TermDef {
	return domain.TermDef{
		Name: name, Kind: domain.TermPredicate,
		Roles: []domain.RoleDef{
			{Name: "left", EntityKind: "entity"},
			{Name: "right", EntityKind: "entity"},
		},
		PublicBaseline: publicBaseline,
		Lifecycle:      domain.LifecycleActive, OriginSpace: origin, Version: 1,
	}
}

func TestSpaceAPI_RWSymlinkDirectWriteThroughAndPreviewZeroLeakage(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	adminP := adminPrincipal()
	bobHeaders := headersFor(protocol.PrincipalUser, "user:bob")

	createTestSpaces(t, api, admin,
		"/china", "/china/pudong", "/overseas", "/overseas/sg", "/overseas/ro",
		"/internal", "/internal/hr")
	grantTestPermission(t, api, admin, "/", "user:bob", int(domain.PermRead))

	secretMut := domain.WriteMutation{
		Terms: []domain.TermDef{
			entityTerm("/internal/hr", "entity", false),
			relationTerm("/internal/hr", "related", false),
		},
		Observations: []domain.Observation{{
			ID: "obs-hr", SpacePath: "/internal/hr", SourceID: "src-hr",
			SourceKind: domain.SourceDirectRecord, Excerpt: "隔离区人事证据", Author: adminP,
		}},
		Mentions: []domain.ScopedMention{
			{ID: "secret:proj_x", ObsID: "obs-hr", EntityKind: "entity", SurfaceText: "项目X"},
			{ID: "person:secret_owner", ObsID: "obs-hr", EntityKind: "entity", SurfaceText: "负责人"},
			{ID: "person:candidate_z", ObsID: "obs-hr", EntityKind: "entity", SurfaceText: "候选人Z"},
			{ID: "secret:s1", ObsID: "obs-hr", EntityKind: "entity", SurfaceText: "秘密S1"},
		},
		Claims: []domain.Claim{
			{ID: "hr-claim-1", ObsID: "obs-hr", Predicate: "related", ArgMentionIDs: []string{"secret:proj_x", "person:secret_owner"}, Polarity: domain.PolarityPositive, Author: adminP},
			{ID: "hr-claim-2", ObsID: "obs-hr", Predicate: "related", ArgMentionIDs: []string{"person:candidate_z", "secret:s1"}, Polarity: domain.PolarityPositive, Author: adminP},
		},
	}
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/internal/hr", "summary": "隔离区证据", "mutation": secretMut,
	}, http.StatusOK)

	hostMut := domain.WriteMutation{
		Terms: []domain.TermDef{
			entityTerm("/china/pudong", "entity", false),
			relationTerm("/china/pudong", "related", true),
		},
		Observations: []domain.Observation{{
			ID: "obs-host", SpacePath: "/china/pudong", SourceID: "src-host",
			SourceKind: domain.SourceDirectRecord, Excerpt: "境内主空间证据", Author: adminP,
		}},
		Mentions: []domain.ScopedMention{
			{ID: "person:zhang", ObsID: "obs-host", EntityKind: "entity", SurfaceText: "张三"},
			{ID: "property:p1", ObsID: "obs-host", EntityKind: "entity", SurfaceText: "属性一"},
			{ID: "person:candidate_z", ObsID: "obs-host", EntityKind: "entity", SurfaceText: "候选人Z"},
		},
		Claims: []domain.Claim{
			{ID: "host-claim-1", ObsID: "obs-host", Predicate: "related", ArgMentionIDs: []string{"person:zhang", "property:p1"}, Polarity: domain.PolarityPositive, Author: adminP},
			{ID: "host-claim-2", ObsID: "obs-host", Predicate: "related", ArgMentionIDs: []string{"person:candidate_z", "property:p1"}, Polarity: domain.PolarityPositive, Author: adminP},
		},
	}
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/china/pudong", "summary": "境内主空间证据", "mutation": hostMut,
	}, http.StatusOK)
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after seed: %v", err)
	}

	setTestVaultFence(t, api, admin, "/internal/hr", true)
	registerSymlinksForWriteThrough(t, api, admin)
	runSymlinkWriteThroughScenarios(t, api, admin, adminP)
	runPreviewScenarios(t, api, bobHeaders)
}

func registerSymlinksForWriteThrough(t *testing.T, api *testAPI, admin map[string]string) {
	t.Helper()
	status, raw := api.do(t, http.MethodPost, "/api/v1/symlinks", admin, domain.SymlinkDef{
		LinkID: "link-zhang", ViaSpacePath: "/overseas/sg", HostSpacePath: "/china/pudong",
		EntityID: "person:zhang", Mode: domain.SymlinkRW, Epoch: 1,
	})
	mustCommand(t, status, http.StatusCreated, raw)
	status, raw = api.do(t, http.MethodPost, "/api/v1/symlinks", admin, domain.SymlinkDef{
		LinkID: "link-ro", ViaSpacePath: "/overseas/ro", HostSpacePath: "/china/pudong",
		EntityID: "person:zhang", Mode: domain.SymlinkRO, Epoch: 1,
	})
	mustCommand(t, status, http.StatusCreated, raw)
}

func runSymlinkWriteThroughScenarios(
	t *testing.T,
	api *testAPI,
	admin map[string]string,
	adminP protocol.CallerPrincipal,
) {
	t.Helper()
	writeMut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs-write", SpacePath: "/china/pudong", SourceID: "src-write",
			SourceKind: domain.SourceDirectRecord, Excerpt: "经软链接写穿证据", Author: adminP,
		}},
		Mentions: []domain.ScopedMention{{
			ID: "property:p2", ObsID: "obs-write", EntityKind: "entity", SurfaceText: "属性二",
		}},
		Claims: []domain.Claim{{
			ID: "write-claim", ObsID: "obs-write", Predicate: "related",
			ArgMentionIDs: []string{"person:zhang", "property:p2"},
			Polarity:      domain.PolarityPositive, Author: adminP,
		}},
	}
	resp := mustApplyMutation(t, api, admin, map[string]any{
		"space_path":             "/overseas/sg",
		"via_symlink_link_id":    "link-zhang",
		"expected_symlink_epoch": 1,
		"summary":                "经RW软链接写穿宿主",
		"mutation":               writeMut,
	}, http.StatusOK)
	if resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("write-through outcome = %s, want COMMITTED", resp.Result.Outcome)
	}
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after write-through: %v", err)
	}

	hostState := mustRawState(t, api, admin, "/china/pudong")
	if _, ok := hostState.Ledger.Observations["obs-write"]; !ok {
		t.Fatalf("host state missing write-through observation: %+v", hostState.Ledger.Observations)
	}
	viaSnap := mustSnapshot(t, api, admin, "/overseas/sg")
	assertFactStatus(t, viaSnap, "related", []string{"person:zhang", "property:p2"}, domain.StatusSupported)

	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/mutations", admin, map[string]any{
		"space_path":             "/overseas/ro",
		"via_symlink_link_id":    "link-ro",
		"expected_symlink_epoch": 1,
		"summary":                "RO 软链接写穿",
		"mutation":               writeMut,
	})
	assertAPIError(t, status, http.StatusForbidden, "SYMLINK_READ_ONLY", raw)

	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/mutations", admin, map[string]any{
		"space_path":             "/overseas/sg",
		"via_symlink_link_id":    "link-zhang",
		"expected_symlink_epoch": 99,
		"summary":                "过期 epoch 写穿",
		"mutation":               writeMut,
	})
	assertAPIError(t, status, http.StatusConflict, "STALE_EPOCH", raw)
}

func runPreviewScenarios(t *testing.T, api *testAPI, bobHeaders map[string]string) {
	t.Helper()
	status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", bobHeaders,
		map[string]any{"entity_id": "secret:proj_x"})
	assertAPIError(t, status, http.StatusNotFound, "ENTITY_NOT_FOUND", raw)
	assertNoPreviewLeak(t, raw)

	status, raw = api.do(t, http.MethodPost, "/api/v1/entities/preview", bobHeaders,
		map[string]any{"entity_id": "person:candidate_z"})
	if status != http.StatusOK {
		t.Fatalf("preview person:candidate_z status = %d body=%s, want 200", status, raw)
	}
	assertNoRestrictedSpaceLeak(t, raw)
	var preview domain.GraphPreviewResp
	if err := json.Unmarshal(raw, &preview); err != nil {
		t.Fatalf("decode preview: %v body=%s", err, raw)
	}
	if preview.RestrictedRefs != 1 {
		t.Fatalf("preview restricted_refs = %d, want 1", preview.RestrictedRefs)
	}
	for _, footprint := range preview.VisibleFootprints {
		if footprint.SpacePath == "/internal/hr" {
			t.Fatalf("preview leaked restricted footprint: %+v", preview)
		}
	}
}

func assertNoPreviewLeak(t *testing.T, raw []byte) {
	t.Helper()
	body := string(raw)
	if strings.Contains(body, "restricted_refs") {
		t.Fatalf("preview error response leaked restricted_refs: %s", body)
	}
	assertNoRestrictedSpaceLeak(t, raw)
}

func assertNoRestrictedSpaceLeak(t *testing.T, raw []byte) {
	t.Helper()
	if strings.Contains(string(raw), "/internal/hr") {
		t.Fatalf("preview response leaked restricted space path: %s", raw)
	}
}

func TestSpaceAPI_HoistUpwardAndSymlinkRedirect(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	hoist := seedHoistFixture(t, api, admin)

	hoistStatus, raw := api.do(t, http.MethodPost, "/api/v1/spaces/hoist", admin,
		hoistBody("/team/sub", "/team", "op-hoist-1", hoist))
	if hoistStatus != http.StatusOK {
		t.Fatalf("hoist status = %d body=%s, want 200", hoistStatus, raw)
	}
	var hoistResp space.ApplyMutationResp
	if err := json.Unmarshal(raw, &hoistResp); err != nil || !hoistResp.Accepted {
		t.Fatalf("hoist decode err=%v resp=%+v body=%s", err, hoistResp, raw)
	}
	if hoistResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("hoist outcome = %s, want COMMITTED", hoistResp.Result.Outcome)
	}

	assertHoistAncestorAndChild(t, api, admin)
	assertHoistLinkHost(t, api, admin, "/team")
}

func hoistBody(child, ancestor, opID string, hoist domain.HoistEntityReq) map[string]any {
	return map[string]any{
		"child_space_path":    child,
		"ancestor_space_path": ancestor,
		"op_id":               opID,
		"hoist":               hoist,
	}
}

func seedHoistFixture(t *testing.T, api *testAPI, admin map[string]string) domain.HoistEntityReq {
	t.Helper()
	adminP := adminPrincipal()
	createTestSpaces(t, api, admin, "/team", "/team/sub", "/mirror")

	ontology := domain.WriteMutation{
		Terms: []domain.TermDef{
			{Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: "/team", Version: 1},
			{Name: "property", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: "/team", Version: 1},
			{
				Name: "prefers", Kind: domain.TermPredicate,
				Roles: []domain.RoleDef{
					{Name: "who", EntityKind: "person"}, {Name: "what", EntityKind: "string"},
				},
				Lifecycle: domain.LifecycleActive, OriginSpace: "/team", Version: 1,
			},
			{
				Name: "private_call", Kind: domain.TermPredicate,
				Roles: []domain.RoleDef{
					{Name: "who", EntityKind: "person"}, {Name: "what", EntityKind: "string"},
				},
				Lifecycle: domain.LifecycleActive, OriginSpace: "/team", Version: 1,
			},
			{
				Name: "vip", Kind: domain.TermPredicate,
				Roles:     []domain.RoleDef{{Name: "who", EntityKind: "person"}},
				Lifecycle: domain.LifecycleActive, OriginSpace: "/team", Version: 1,
			},
		},
		Rules: []domain.RuleDef{{
			ID: "vip_from_prefers", MangleClause: "vip(X) :- prefers(X, Y).",
			Lifecycle: domain.LifecycleActive, OriginSpace: "/team", Version: 1,
		}},
	}
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/team", "summary": "注册团队词表", "mutation": ontology,
	}, http.StatusOK)

	childMut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs-private-call", SpacePath: "/team/sub", SourceID: "src-call",
			SourceKind: domain.SourceDirectRecord,
			Excerpt:    "私密通话：客户张三提到家庭住址与私人行程", Author: adminP,
		}},
		Mentions: []domain.ScopedMention{{
			ID: "person:zhang", ObsID: "obs-private-call", EntityKind: "person", SurfaceText: "张三",
		}},
		Claims: []domain.Claim{
			{
				ID: "claim-public", ObsID: "obs-private-call", Predicate: "prefers",
				ArgMentionIDs: []string{"person:zhang", "vegetarian"},
				Polarity:      domain.PolarityPositive, Author: adminP,
			},
			{
				ID: "claim-private", ObsID: "obs-private-call", Predicate: "private_call",
				ArgMentionIDs: []string{"person:zhang", "secret"},
				Polarity:      domain.PolarityPositive, Author: adminP,
			},
		},
	}
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/team/sub", "summary": "种子证据", "mutation": childMut,
	}, http.StatusOK)

	status, raw := api.do(t, http.MethodPost, "/api/v1/symlinks", admin, domain.SymlinkDef{
		LinkID: "link-team", ViaSpacePath: "/mirror", HostSpacePath: "/team/sub",
		EntityID: "person:zhang", Mode: domain.SymlinkRW, Epoch: 1,
	})
	mustCommand(t, status, http.StatusCreated, raw)

	return domain.HoistEntityReq{
		CanonicalEntityID: "person:zhang",
		GlobalAnchorID:    "anchor:client_zhang",
		SelectedClaimIDs:  []string{"claim-public"},
		Summary:           "公开偏好摘要：客户偏好素食",
	}
}

func assertHoistLinkHost(t *testing.T, api *testAPI, admin map[string]string, wantHost string) {
	t.Helper()
	catalogEnv, _ := fetchCatalog(t, api, admin)
	link, ok := catalogEnv.Catalog.Symlinks["link-team"]
	if !ok {
		t.Fatalf("link-team missing from catalog: %+v", catalogEnv.Catalog.Symlinks)
	}
	if link.HostSpacePath != wantHost {
		t.Fatalf("link-team host = %q, want %q", link.HostSpacePath, wantHost)
	}
}

type finishFaultMode string

const (
	failFinishOnce                  finishFaultMode = "fail_once_before_forward"
	commitFinishThenReportErrorOnce finishFaultMode = "forward_then_fail_once"
	alwaysFailFinish                finishFaultMode = "always_fail"
)

type finishFaultInvoker struct {
	base           relay.ActorInvoker
	mode           finishFaultMode
	mu             sync.Mutex
	commitAttempts int
	abortAttempts  int
}

func (f *finishFaultInvoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	if actorType != "SpaceCatalogActor" || method != "FinishCoordination" {
		return f.base.InvokeActor(ctx, actorType, actorID, method, payload)
	}
	var req catalog.FinishCoordReq
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, err
	}
	f.mu.Lock()
	if req.Abort {
		f.abortAttempts++
		f.mu.Unlock()
		return f.base.InvokeActor(ctx, actorType, actorID, method, payload)
	}
	f.commitAttempts++
	attempt := f.commitAttempts
	mode := f.mode
	f.mu.Unlock()
	switch mode {
	case failFinishOnce:
		if attempt == 1 {
			return nil, errors.New("transient FinishCoordination failure")
		}
		return f.base.InvokeActor(ctx, actorType, actorID, method, payload)
	case commitFinishThenReportErrorOnce:
		raw, err := f.base.InvokeActor(ctx, actorType, actorID, method, payload)
		if attempt == 1 && err == nil {
			return nil, errors.New("lost FinishCoordination response")
		}
		return raw, err
	case alwaysFailFinish:
		return nil, errors.New("persistent FinishCoordination failure")
	default:
		return f.base.InvokeActor(ctx, actorType, actorID, method, payload)
	}
}

func (f *finishFaultInvoker) counts() (commitAttempts, abortAttempts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.commitAttempts, f.abortAttempts
}

func newFaultTestAPI(
	t *testing.T,
	wrap func(relay.ActorInvoker) relay.ActorInvoker,
) *testAPI {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	srv, err := server.NewServer(wrap(cluster.Invoker()), server.Options{})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		httpServer.Close()
		if drainErr := cluster.WaitOutboxDrained(5 * time.Second); drainErr != nil {
			t.Errorf("WaitOutboxDrained: %v", drainErr)
		}
		if closeErr := cluster.Close(); closeErr != nil {
			t.Errorf("Close: %v", closeErr)
		}
	})
	return &testAPI{cluster: cluster, server: httpServer, client: httpServer.Client()}
}

func TestSpaceAPI_HoistFinishCoordinationRetryAndReconcile(t *testing.T) {
	cases := []struct {
		name       string
		mode       finishFaultMode
		wantStatus int
		wantBusy   bool
	}{
		{
			name:       "retries transient finish failure then commits",
			mode:       failFinishOnce,
			wantStatus: http.StatusOK,
		},
		{
			name:       "reconciles lost finish commit response",
			mode:       commitFinishThenReportErrorOnce,
			wantStatus: http.StatusOK,
		},
		{
			name:       "never aborts after ancestor commit on persistent finish failure",
			mode:       alwaysFailFinish,
			wantStatus: http.StatusInternalServerError,
			wantBusy:   true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fault := &finishFaultInvoker{mode: tc.mode}
			api := newFaultTestAPI(t, func(base relay.ActorInvoker) relay.ActorInvoker {
				fault.base = base
				return fault
			})
			admin := adminHeaders()
			hoist := seedHoistFixture(t, api, admin)
			status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/hoist", admin,
				hoistBody("/team/sub", "/team", "op-finish-fault", hoist))
			if status != tc.wantStatus {
				t.Fatalf("hoist status = %d body=%s, want %d", status, raw, tc.wantStatus)
			}
			commits, aborts := fault.counts()
			if commits < 2 {
				t.Fatalf("FinishCoordination commit attempts = %d, want retry >= 2", commits)
			}
			if aborts != 0 {
				t.Fatalf("FinishCoordination abort attempts = %d, want 0", aborts)
			}
			if tc.wantStatus == http.StatusOK {
				if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
					t.Fatalf("WaitOutboxDrained: %v", err)
				}
				assertHoistLinkHost(t, api, admin, "/team")
			}
			if tc.wantBusy {
				busyStatus, busyRaw := api.do(t, http.MethodPost, "/api/v1/spaces/hoist", admin,
					hoistBody("/team/sub", "/team", "op-finish-next", hoist))
				assertAPIError(t, busyStatus, http.StatusConflict, "COORDINATION_BUSY", busyRaw)
				if _, abortsAfter := fault.counts(); abortsAfter != 0 {
					t.Fatalf("abort attempts after busy check = %d, want 0", abortsAfter)
				}
			}
		})
	}
}

func assertHoistAncestorAndChild(t *testing.T, api *testAPI, admin map[string]string) {
	t.Helper()
	ancestor := mustRawState(t, api, admin, "/team")
	foundPublic := false
	for _, claim := range ancestor.Ledger.Claims {
		if claim.Predicate == "private_call" {
			t.Fatalf("private claim leaked into ancestor: %+v", claim)
		}
		if claim.Predicate == "prefers" &&
			slices.Equal(claim.ArgMentionIDs, []string{"anchor:client_zhang", "vegetarian"}) {
			foundPublic = true
		}
	}
	if !foundPublic {
		t.Fatalf("ancestor missing hoisted prefers claim: %+v", ancestor.Ledger.Claims)
	}
	foundSummary := false
	for _, obs := range ancestor.Ledger.Observations {
		if strings.Contains(obs.Excerpt, "私密通话") {
			t.Fatalf("private excerpt leaked into ancestor: %+v", obs)
		}
		if obs.Excerpt == "公开偏好摘要：客户偏好素食" {
			foundSummary = true
		}
	}
	if !foundSummary {
		t.Fatalf("ancestor missing sanitized summary observation: %+v", ancestor.Ledger.Observations)
	}
	ancestorSnap := mustSnapshot(t, api, admin, "/team")
	assertFactStatus(t, ancestorSnap, "vip", []string{"anchor:client_zhang"}, domain.StatusSupported)

	child := mustRawState(t, api, admin, "/team/sub")
	if _, ok := child.Ledger.Claims["claim-private"]; !ok {
		t.Fatalf("child lost private claim after hoist: %+v", child.Ledger.Claims)
	}
	if _, ok := child.Ledger.Claims["claim-public"]; !ok {
		t.Fatalf("child lost public claim after hoist: %+v", child.Ledger.Claims)
	}
}

func TestSpaceAPI_Adversarial(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/team", "/team/sub", "/other")
	setTestMode(t, api, admin, "/general", "REVIEW_REQUIRED")

	t.Run("query denies caller without read permission", func(t *testing.T) {
		nobody := headersFor(protocol.PrincipalUser, "user:nobody")
		status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/query", nobody,
			map[string]any{"space_path": "/general", "kind": space.QueryEvalSnapshot})
		assertAPIError(t, status, http.StatusForbidden, "PERMISSION_DENIED", raw)
	})
	t.Run("preview zero leak for unauthorized caller", func(t *testing.T) {
		nobody := headersFor(protocol.PrincipalUser, "user:nobody")
		status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", nobody,
			map[string]any{"entity_id": "person:missing"})
		assertAPIError(t, status, http.StatusNotFound, "ENTITY_NOT_FOUND", raw)
		assertNoPreviewLeak(t, raw)
	})
	t.Run("hoist demotion and invalid targets", func(t *testing.T) {
		for _, body := range []map[string]any{
			{"child_space_path": "/team", "ancestor_space_path": "/team/sub", "op_id": "op-1", "hoist": domain.HoistEntityReq{}},
			{"child_space_path": "/team", "ancestor_space_path": "/team", "op_id": "op-2", "hoist": domain.HoistEntityReq{}},
		} {
			status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/hoist", admin, body)
			assertAPIError(t, status, http.StatusForbidden, "DEMOTION_FORBIDDEN", raw)
		}
		status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/hoist", admin, map[string]any{
			"child_space_path": "/team/sub", "ancestor_space_path": "/other",
			"op_id": "op-3", "hoist": domain.HoistEntityReq{},
		})
		assertAPIError(t, status, http.StatusBadRequest, "INVALID_INPUT", raw)
	})
	t.Run("review comment and agent governance denials", func(t *testing.T) {
		status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/pending/pend-1/review", admin,
			map[string]any{"space_path": "/general", "approve": true, "comment": "  "})
		assertAPIError(t, status, http.StatusBadRequest, "REVIEW_COMMENT_REQUIRED", raw)

		agentHeaders := agentTestHeaders("agent:extractor", "user:alice", "b1")
		status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/pending/pend-1/review", agentHeaders,
			map[string]any{"space_path": "/general", "approve": true, "comment": "agent 审批"})
		assertAPIError(t, status, http.StatusForbidden, "GOVERNANCE_HUMAN_ONLY", raw)

		status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/rollback-bot", agentHeaders,
			map[string]any{"space_path": "/general", "req": domain.BotRollbackReq{}})
		assertAPIError(t, status, http.StatusForbidden, "GOVERNANCE_HUMAN_ONLY", raw)
	})
	t.Run("invalid query kind and missing required fields", func(t *testing.T) {
		status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/query", admin,
			map[string]any{"space_path": "/general", "kind": "NOT_A_KIND"})
		assertAPIError(t, status, http.StatusBadRequest, "INVALID_INPUT", raw)

		cases := []struct {
			path string
			body map[string]any
		}{
			{"/api/v1/spaces/mutations", map[string]any{"space_path": "/general"}},
			{"/api/v1/spaces/query", map[string]any{"space_path": "/general"}},
			{"/api/v1/spaces/pending/pend-1/review", map[string]any{"space_path": "/general", "approve": true}},
			{"/api/v1/spaces/rollback-bot", map[string]any{"space_path": "/general"}},
			{"/api/v1/spaces/hoist", map[string]any{"child_space_path": "/team/sub", "ancestor_space_path": "/team"}},
			{"/api/v1/entities/preview", map[string]any{}},
		}
		for _, tc := range cases {
			status, raw := api.do(t, http.MethodPost, tc.path, admin, tc.body)
			assertAPIError(t, status, http.StatusBadRequest, "INVALID_INPUT", raw)
		}
	})
	t.Run("preview blank entity id returns zero-leak not found", func(t *testing.T) {
		status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", admin,
			map[string]any{"entity_id": ""})
		assertAPIError(t, status, http.StatusNotFound, "ENTITY_NOT_FOUND", raw)
		assertNoPreviewLeak(t, raw)
	})
}
