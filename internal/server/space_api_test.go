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

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/server"
)

const (
	spaceTestBatchID    = "batch-bad-1"
	spaceTestSummary    = "公开偏好摘要：客户偏好素食"
	spaceTestAnchorID   = "anchor:client_zhang"
	spaceTestAgentID    = "agent:bot1"
	spaceTestReviewNote = "证据链完整，批准入库"
)

var (
	adminPrincipal = protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
	alicePrincipal = protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"}
	botPrincipal   = protocol.CallerPrincipal{
		Kind:           protocol.PrincipalAgent,
		IdentityID:     spaceTestAgentID,
		OnBehalfOfUser: "user:alice",
		BatchID:        spaceTestBatchID,
	}
)

type actorCall struct {
	actorType string
	actorID   string
	method    string
}

type recordingInvoker struct {
	inner  relay.ActorInvoker
	mu     sync.Mutex
	calls  []actorCall
	before func(actorType, actorID, method string)
	after  func(actorType, actorID, method string, resp []byte, err error) ([]byte, error)
}

func (r *recordingInvoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	r.mu.Lock()
	r.calls = append(r.calls, actorCall{actorType: actorType, actorID: actorID, method: method})
	before, after := r.before, r.after
	r.mu.Unlock()
	if before != nil {
		before(actorType, actorID, method)
	}
	resp, err := r.inner.InvokeActor(ctx, actorType, actorID, method, payload)
	if after != nil {
		return after(actorType, actorID, method, resp, err)
	}
	return resp, err
}

func (r *recordingInvoker) setBefore(fn func(actorType, actorID, method string)) {
	r.mu.Lock()
	r.before = fn
	r.mu.Unlock()
}

func (r *recordingInvoker) setAfter(
	fn func(actorType, actorID, method string, resp []byte, err error) ([]byte, error),
) {
	r.mu.Lock()
	r.after = fn
	r.mu.Unlock()
}

func (r *recordingInvoker) reset() {
	r.mu.Lock()
	r.calls = nil
	r.before, r.after = nil, nil
	r.mu.Unlock()
}

func (r *recordingInvoker) count(actorType, actorID, method string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	total := 0
	for _, call := range r.calls {
		if call.actorType == actorType && call.actorID == actorID && call.method == method {
			total++
		}
	}
	return total
}

func newSpyTestAPI(t *testing.T, opts server.Options) (*testAPI, *recordingInvoker) {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	spy := &recordingInvoker{inner: cluster.Invoker()}
	srv, err := server.NewServer(spy, opts)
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
	api := &testAPI{cluster: cluster, server: httpServer, client: httpServer.Client()}
	return api, spy
}

func agentHeaders(batchID string) map[string]string {
	headers := headersFor(protocol.PrincipalAgent, spaceTestAgentID)
	headers[server.HeaderOnBehalfOf] = "user:alice"
	if batchID != "" {
		headers[server.HeaderBatchID] = batchID
	}
	return headers
}

func seedSpaceOntology(t *testing.T, api *testAPI, admin map[string]string) {
	t.Helper()
	terms := []domain.TermDef{
		spaceTerm("person", domain.TermEntityKind, nil, false),
		spaceTerm("event", domain.TermEntityKind, nil, false),
		spaceTerm("property", domain.TermEntityKind, nil, false),
		spaceTerm("took_part", domain.TermPredicate, []domain.RoleDef{
			{Name: "who", EntityKind: "person"},
			{Name: "what", EntityKind: "event"},
		}, false),
		spaceTerm("flagged", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false),
		spaceTerm("public_note", domain.TermPredicate, []domain.RoleDef{
			{Name: "who", EntityKind: "person"},
			{Name: "what", EntityKind: "string"},
		}, true),
		spaceTerm("prefers", domain.TermPredicate, []domain.RoleDef{
			{Name: "who", EntityKind: "person"},
			{Name: "what", EntityKind: "string"},
		}, false),
		spaceTerm("private_call", domain.TermPredicate, []domain.RoleDef{
			{Name: "who", EntityKind: "person"},
			{Name: "what", EntityKind: "string"},
		}, false),
		spaceTerm("vip", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false),
	}
	rules := []domain.RuleDef{{
		ID:            "rule-vip-from-flagged",
		MangleClause:  "vip(X) :- flagged(X).",
		HeadPredicate: "vip",
		HeadArity:     1,
		Lifecycle:     domain.LifecycleActive,
		OriginSpace:   "/",
		Version:       1,
	}}
	body := map[string]any{
		"space_path": "/",
		"summary":    "种子本体与规则",
		"mutation":   domain.WriteMutation{Terms: terms, Rules: rules},
	}
	mustApplyMutation(t, api, admin, body, http.StatusOK)
}

func spaceTerm(name string, kind domain.TermKind, roles []domain.RoleDef, public bool) domain.TermDef {
	return domain.TermDef{
		Name:           name,
		Kind:           kind,
		Roles:          roles,
		PublicBaseline: public,
		Lifecycle:      domain.LifecycleActive,
		OriginSpace:    "/",
		Version:        1,
	}
}

func mustApplyMutation(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	body any,
	wantStatus int,
) space.ApplyMutationResp {
	t.Helper()
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/mutations", headers, body)
	if status != wantStatus {
		t.Fatalf("mutation status = %d body=%s, want %d", status, raw, wantStatus)
	}
	var resp space.ApplyMutationResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode mutation response: %v body=%s", err, raw)
	}
	if !resp.Accepted {
		t.Fatalf("mutation rejected: %+v body=%s", resp, raw)
	}
	return resp
}

func mustHoist(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	body any,
	wantStatus int,
) space.ApplyMutationResp {
	t.Helper()
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/hoist", headers, body)
	if status != wantStatus {
		t.Fatalf("hoist status = %d body=%s, want %d", status, raw, wantStatus)
	}
	var resp space.ApplyMutationResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode hoist response: %v body=%s", err, raw)
	}
	if !resp.Accepted {
		t.Fatalf("hoist rejected: %+v body=%s", resp, raw)
	}
	return resp
}

func mustQuerySpace(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	body map[string]any,
) space.QuerySpaceResp {
	t.Helper()
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/query", headers, body)
	if status != http.StatusOK {
		t.Fatalf("query status = %d body=%s, want 200", status, raw)
	}
	var resp space.QuerySpaceResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode query response: %v body=%s", err, raw)
	}
	return resp
}

func factStatus(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	spacePath, predicate string,
	args ...string,
) domain.EpistemicStatus {
	t.Helper()
	resp := mustQuerySpace(t, api, headers, map[string]any{
		"space_path": spacePath,
		"kind":       "EVAL_SNAPSHOT",
	})
	if resp.Snapshot == nil {
		t.Fatalf("query %s EVAL_SNAPSHOT returned nil snapshot", spacePath)
	}
	return domain.QueryFactStatus(*resp.Snapshot, predicate, args...).Status
}

func TestSpaceAPI_FourNumbersAndWikipediaGovernanceOverHTTP(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/ops")
	seedSpaceOntology(t, api, admin)
	mustAPICommand(t, api, http.MethodPut, "/api/v1/spaces/mode", admin,
		map[string]any{"space_path": "/ops", "explicit_mode": "REVIEW_REQUIRED"}, http.StatusOK)
	grantTestPermission(t, api, admin, "/", "user:alice", 7)
	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin,
		map[string]any{"agent_id": spaceTestAgentID, "max_perm": 3, "allowed_prefixes": []string{"/"}},
		http.StatusOK)

	agentPending := spaceTestAgentPendingMutation()
	resp := mustApplyMutation(t, api, agentHeaders(spaceTestBatchID), map[string]any{
		"space_path": "/ops",
		"summary":    "Agent 提取待审证据",
		"mutation":   agentPending,
	}, http.StatusAccepted)
	if resp.Result.Outcome != domain.OutcomeQueuedForReview {
		t.Fatalf("agent mutation outcome = %s, want QUEUED_FOR_REVIEW", resp.Result.Outcome)
	}
	if resp.Result.Pending == nil || resp.Result.Pending.ID == "" {
		t.Fatalf("agent mutation missing pending id: %+v", resp.Result)
	}
	pendingID := resp.Result.Pending.ID
	if got := factStatus(t, api, admin, "/ops", "took_part", "person:a", "event:kickoff"); got != domain.StatusUnknown {
		t.Fatalf("unapproved fact status = %s, want UNKNOWN", got)
	}

	status, raw := api.do(t, http.MethodPost,
		"/api/v1/spaces/pending/"+pendingID+"/review", admin,
		map[string]any{"space_path": "/ops", "approve": true, "comment": spaceTestReviewNote})
	if status != http.StatusOK {
		t.Fatalf("review status = %d body=%s, want 200", status, raw)
	}
	var reviewResp space.ReviewPendingResp
	if err := json.Unmarshal(raw, &reviewResp); err != nil {
		t.Fatalf("decode review response: %v body=%s", err, raw)
	}
	if !reviewResp.Accepted || reviewResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("review response = %+v, want accepted committed", reviewResp)
	}
	if reviewResp.Result.Revision == nil || reviewResp.Result.Revision.ApprovedBy == nil ||
		reviewResp.Result.Revision.ApprovedBy.Comment != spaceTestReviewNote {
		t.Fatalf("approved revision missing human annotation: %+v", reviewResp.Result.Revision)
	}
	for _, person := range []string{"person:a", "person:b", "person:c", "person:d"} {
		if got := factStatus(t, api, admin, "/ops", "took_part", person, "event:kickoff"); got != domain.StatusSupported {
			t.Fatalf("took_part(%s) status = %s, want SUPPORTED", person, got)
		}
	}
	if got := factStatus(t, api, admin, "/ops", "flagged", "person:keep"); got != domain.StatusSupported {
		t.Fatalf("approved keep fact status = %s, want SUPPORTED", got)
	}

	contested := spaceTestContestedMutation()
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/ops",
		"summary":    "3:1 正反证报道",
		"mutation":   contested,
	}, http.StatusOK)
	if got := factStatus(t, api, admin, "/ops", "flagged", "person:target"); got != domain.StatusContested {
		t.Fatalf("3:1 reported fact status = %s, want CONTESTED", got)
	}

	seedSpaceReceipt(t, api, "/ops", "rcpt-ops-1", "依赖启动会参与事实",
		domain.CanonicalFactKey("took_part", []string{"person:a", "event:kickoff"}))
	tombstoneResp := mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/ops",
		"summary":    "撤回 Agent 观察",
		"mutation": domain.WriteMutation{Tombstones: []domain.Tombstone{{
			ID:         "tb-agent-obs",
			TargetKind: domain.TargetObservation,
			TargetID:   "obs-agent-1",
			Reason:     "原始观察撤回",
			Author:     adminPrincipal,
		}}},
	}, http.StatusOK)
	if !slices.Contains(tombstoneResp.Result.FlaggedReceiptIDs, "rcpt-ops-1") {
		t.Fatalf("tombstone flagged receipts = %v, want rcpt-ops-1", tombstoneResp.Result.FlaggedReceiptIDs)
	}
	withdrawn := factStatus(t, api, admin, "/ops", "took_part", "person:a", "event:kickoff")
	if withdrawn != domain.StatusUnknown && withdrawn != domain.StatusWithdrawn {
		t.Fatalf("tombstoned fact status = %s, want UNKNOWN or WITHDRAWN", withdrawn)
	}
	rawResp := mustQuerySpace(t, api, admin, map[string]any{"space_path": "/ops", "kind": "RAW_STATE"})
	if rawResp.State == nil || !rawResp.State.Receipts["rcpt-ops-1"].NeedsReview {
		t.Fatalf("persisted receipt not flagged for review: %+v", rawResp.State)
	}
	if got := factStatus(t, api, admin, "/ops", "flagged", "person:keep"); got != domain.StatusSupported {
		t.Fatalf("independent approved fact after tombstone = %s, want SUPPORTED", got)
	}

	mustAPICommand(t, api, http.MethodPut, "/api/v1/spaces/mode", admin,
		map[string]any{"space_path": "/ops", "explicit_mode": "AUTOPILOT"}, http.StatusOK)
	botResp := mustApplyMutation(t, api, agentHeaders(spaceTestBatchID), map[string]any{
		"space_path": "/ops",
		"summary":    "AUTOPILOT 故障批次写入",
		"mutation":   spaceTestBotMutation(),
	}, http.StatusOK)
	if botResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("autopilot outcome = %s, want COMMITTED", botResp.Result.Outcome)
	}
	if botResp.Result.Revision == nil || !botResp.Result.Revision.IsBot ||
		botResp.Result.Revision.BatchID != spaceTestBatchID {
		t.Fatalf("autopilot revision not attributed to bot batch: %+v", botResp.Result.Revision)
	}
	if got := factStatus(t, api, admin, "/ops", "flagged", "person:bot1"); got != domain.StatusSupported {
		t.Fatalf("bot fact before rollback = %s, want SUPPORTED", got)
	}

	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/rollback-bot", admin, map[string]any{
		"space_path": "/ops",
		"req": map[string]any{
			"agent_identity": spaceTestAgentID,
			"batch_id":       spaceTestBatchID,
			"reason":         "回退故障 Agent 批次",
		},
	})
	if status != http.StatusOK {
		t.Fatalf("rollback status = %d body=%s, want 200", status, raw)
	}
	var rollbackResp space.RollbackBotResp
	if err := json.Unmarshal(raw, &rollbackResp); err != nil {
		t.Fatalf("decode rollback response: %v body=%s", err, raw)
	}
	if !rollbackResp.Accepted {
		t.Fatalf("rollback rejected: %+v body=%s", rollbackResp, raw)
	}
	if rollbackResp.Result.TombstoneCount == 0 || len(rollbackResp.Result.RolledBackRevIDs) == 0 {
		t.Fatalf("rollback did not tombstone bot revision: %+v", rollbackResp.Result)
	}
	if len(rollbackResp.Result.SkippedApprovedIDs) == 0 {
		t.Fatalf("rollback did not preserve human-approved revision: %+v", rollbackResp.Result)
	}
	if got := factStatus(t, api, admin, "/ops", "flagged", "person:bot1"); got == domain.StatusSupported {
		t.Fatalf("bot fact still SUPPORTED after rollback")
	}
	if got := factStatus(t, api, admin, "/ops", "flagged", "person:keep"); got != domain.StatusSupported {
		t.Fatalf("human-approved fact status after rollback = %s, want SUPPORTED", got)
	}
}

func spaceTestAgentPendingMutation() domain.WriteMutation {
	return domain.WriteMutation{
		Observations: []domain.Observation{
			spaceTestObservation("obs-agent-1", "/ops", "启动会记录：四人参加", botPrincipal),
			spaceTestObservation("obs-agent-keep", "/ops", "保留事实记录", botPrincipal),
		},
		Mentions: []domain.ScopedMention{
			spaceTestMention("person:a", "obs-agent-1", "person", "甲"),
			spaceTestMention("person:b", "obs-agent-1", "person", "乙"),
			spaceTestMention("person:c", "obs-agent-1", "person", "丙"),
			spaceTestMention("person:d", "obs-agent-1", "person", "丁"),
			spaceTestMention("event:kickoff", "obs-agent-1", "event", "启动会"),
			spaceTestMention("person:keep", "obs-agent-keep", "person", "保留人员"),
		},
		Claims: []domain.Claim{
			spaceTestClaim("claim-took-a", "obs-agent-1", "took_part", []string{"person:a", "event:kickoff"}, domain.PolarityPositive, botPrincipal),
			spaceTestClaim("claim-took-b", "obs-agent-1", "took_part", []string{"person:b", "event:kickoff"}, domain.PolarityPositive, botPrincipal),
			spaceTestClaim("claim-took-c", "obs-agent-1", "took_part", []string{"person:c", "event:kickoff"}, domain.PolarityPositive, botPrincipal),
			spaceTestClaim("claim-took-d", "obs-agent-1", "took_part", []string{"person:d", "event:kickoff"}, domain.PolarityPositive, botPrincipal),
			spaceTestClaim("claim-keep", "obs-agent-keep", "flagged", []string{"person:keep"}, domain.PolarityPositive, botPrincipal),
		},
	}
}

func spaceTestContestedMutation() domain.WriteMutation {
	return domain.WriteMutation{
		Observations: []domain.Observation{
			spaceTestObservation("obs-c1", "/ops", "报道一：目标被标记", adminPrincipal),
			spaceTestObservation("obs-c2", "/ops", "报道二：目标被标记", adminPrincipal),
			spaceTestObservation("obs-c3", "/ops", "报道三：目标被标记", adminPrincipal),
			spaceTestObservation("obs-c4", "/ops", "报道四：目标未被标记", adminPrincipal),
		},
		Mentions: []domain.ScopedMention{
			spaceTestMention("person:target", "obs-c1", "person", "目标人物"),
		},
		Claims: []domain.Claim{
			spaceTestClaim("claim-t1", "obs-c1", "flagged", []string{"person:target"}, domain.PolarityPositive, adminPrincipal),
			spaceTestClaim("claim-t2", "obs-c2", "flagged", []string{"person:target"}, domain.PolarityPositive, adminPrincipal),
			spaceTestClaim("claim-t3", "obs-c3", "flagged", []string{"person:target"}, domain.PolarityPositive, adminPrincipal),
			spaceTestClaim("claim-t4", "obs-c4", "flagged", []string{"person:target"}, domain.PolarityNegative, adminPrincipal),
		},
	}
}

func spaceTestBotMutation() domain.WriteMutation {
	return domain.WriteMutation{
		Observations: []domain.Observation{
			spaceTestObservation("obs-bot-1", "/ops", "机器人误报", botPrincipal),
		},
		Mentions: []domain.ScopedMention{
			spaceTestMention("person:bot1", "obs-bot-1", "person", "误报人物"),
		},
		Claims: []domain.Claim{
			spaceTestClaim("claim-bot-1", "obs-bot-1", "flagged", []string{"person:bot1"}, domain.PolarityPositive, botPrincipal),
		},
	}
}

func spaceTestObservation(id, spacePath, excerpt string, author protocol.CallerPrincipal) domain.Observation {
	return domain.Observation{
		ID:         id,
		SpacePath:  spacePath,
		SourceID:   "src-" + id,
		SourceKind: domain.SourceDirectRecord,
		Excerpt:    excerpt,
		Author:     author,
	}
}

func spaceTestMention(id, obsID, kind, surface string) domain.ScopedMention {
	return domain.ScopedMention{
		ID:          id,
		ObsID:       obsID,
		EntityKind:  kind,
		SurfaceText: surface,
	}
}

func spaceTestClaim(
	id, obsID, predicate string,
	args []string,
	polarity domain.Polarity,
	author protocol.CallerPrincipal,
) domain.Claim {
	return domain.Claim{
		ID:            id,
		ObsID:         obsID,
		Predicate:     predicate,
		ArgMentionIDs: args,
		Polarity:      polarity,
		Author:        author,
	}
}

func seedSpaceReceipt(t *testing.T, api *testAPI, spacePath, receiptID, summary, factKey string) {
	t.Helper()
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatalf("drain outbox before receipt seed: %v", err)
	}
	ctx := context.Background()
	sm := api.cluster.Space(spacePath).GetStateManager()
	var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
	if err := sm.Get(ctx, actorrt.KeyActorEnvelope, &env); err != nil {
		t.Fatalf("load %s actor envelope: %v", spacePath, err)
	}
	if env.Domain.State.Receipts == nil {
		env.Domain.State.Receipts = make(map[string]domain.JudgmentReceipt)
	}
	env.Domain.State.Receipts[receiptID] = domain.JudgmentReceipt{
		ID:               receiptID,
		Summary:          summary,
		DependedFactKeys: []string{factKey},
	}
	if err := sm.Set(ctx, actorrt.KeyActorEnvelope, &env); err != nil {
		t.Fatalf("set %s actor envelope: %v", spacePath, err)
	}
	if err := sm.Save(ctx); err != nil {
		t.Fatalf("save %s actor envelope: %v", spacePath, err)
	}
}

func TestSpaceAPI_RWSymlinkDirectWriteThroughAndPreviewZeroLeakage(t *testing.T) {
	api, spy := newSpyTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin,
		"/china", "/china/pudong", "/overseas", "/overseas/sg", "/china/other", "/overseas/ro",
		"/sales", "/sales/pudong", "/internal", "/internal/hr")
	seedSpaceOntology(t, api, admin)
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, map[string]any{
		"link_id":            "link-zhang",
		"via_space_path":     "/overseas/sg",
		"host_space_path":    "/china/pudong",
		"entity_id":          "person:zhang",
		"mode":               "RW",
		"allowed_predicates": []string{"public_note"},
		"epoch":              1,
	}, http.StatusCreated)
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, map[string]any{
		"link_id":         "link-ro",
		"via_space_path":  "/overseas/ro",
		"host_space_path": "/china/other",
		"entity_id":       "person:other",
		"mode":            "RO",
		"epoch":           1,
	}, http.StatusCreated)
	grantTestPermission(t, api, admin, "/", "user:alice", 7)

	spy.reset()
	writeThrough := domain.WriteMutation{
		Observations: []domain.Observation{
			spaceTestObservation("obs-host-public", "/china/pudong", "公开备注：安全信息", alicePrincipal),
		},
		Mentions: []domain.ScopedMention{
			spaceTestMention("person:zhang", "obs-host-public", "person", "张先生"),
		},
		Claims: []domain.Claim{
			spaceTestClaim("claim-host-public", "obs-host-public", "public_note",
				[]string{"person:zhang", "public-safe"}, domain.PolarityPositive, alicePrincipal),
		},
	}
	writeResp := mustApplyMutation(t, api, headersFor(protocol.PrincipalUser, "user:alice"), map[string]any{
		"space_path":             "/overseas/sg",
		"via_symlink_link_id":    "link-zhang",
		"expected_symlink_epoch": 1,
		"summary":                "通过写穿链接写入",
		"mutation":               writeThrough,
	}, http.StatusOK)
	if writeResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("write-through outcome = %s, want COMMITTED", writeResp.Result.Outcome)
	}
	if spy.count("SpaceActor", "/china/pudong", "ApplyMutation") == 0 {
		t.Fatal("RW write-through did not invoke host SpaceActor(/china/pudong) ApplyMutation")
	}
	if spy.count("SpaceActor", "/overseas/sg", "ApplyMutation") != 0 {
		t.Fatal("RW write-through re-entered via SpaceActor(/overseas/sg) ApplyMutation")
	}
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}

	viaRaw := mustQuerySpace(t, api, admin, map[string]any{"space_path": "/overseas/sg", "kind": "RAW_STATE"})
	assertProjectedPublicNote(t, viaRaw.State, "link-zhang")
	hostRaw := mustQuerySpace(t, api, admin, map[string]any{"space_path": "/china/pudong", "kind": "RAW_STATE"})
	assertHostViaSymlink(t, hostRaw.State, "/overseas/sg")

	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/mutations",
		headersFor(protocol.PrincipalUser, "user:alice"), map[string]any{
			"space_path":             "/overseas/ro",
			"via_symlink_link_id":    "link-ro",
			"expected_symlink_epoch": 1,
			"summary":                "只读链接写入",
			"mutation":               domain.WriteMutation{},
		})
	assertAPIError(t, status, http.StatusForbidden, "SYMLINK_READ_ONLY", raw)

	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/mutations",
		headersFor(protocol.PrincipalUser, "user:alice"), map[string]any{
			"space_path":             "/overseas/sg",
			"via_symlink_link_id":    "link-zhang",
			"expected_symlink_epoch": 99,
			"summary":                "过期 epoch 写入",
			"mutation":               domain.WriteMutation{},
		})
	assertAPIError(t, status, http.StatusConflict, "STALE_EPOCH", raw)

	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/mutations", admin, map[string]any{
		"space_path":             "/china",
		"via_symlink_link_id":    "link-missing",
		"expected_symlink_epoch": 1,
		"summary":                "未知链接写入",
		"mutation":               domain.WriteMutation{},
	})
	assertAPIError(t, status, http.StatusBadRequest, "INVALID_SYMLINK", raw)

	seedPreviewEvidence(t, api, admin)
	waitForFootprint(t, api, admin, "person:candidate_z")
	setTestVaultFence(t, api, admin, "/internal/hr", true)
	grantTestPermission(t, api, admin, "/sales/pudong", "user:bob", 1)
	bob := headersFor(protocol.PrincipalUser, "user:bob")

	status, raw = api.do(t, http.MethodPost, "/api/v1/entities/preview", bob,
		map[string]any{"entity_id": "person:secret_only"})
	assertAPIError(t, status, http.StatusNotFound, "ENTITY_NOT_FOUND", raw)
	if strings.Contains(string(raw), "restricted") {
		t.Fatalf("restricted-only preview leaked restricted refs: %s", raw)
	}

	status, raw = api.do(t, http.MethodPost, "/api/v1/entities/preview", bob,
		map[string]any{"entity_id": "person:candidate_z"})
	if status != http.StatusOK {
		t.Fatalf("preview status = %d body=%s, want 200", status, raw)
	}
	var preview domain.GraphPreviewResp
	if err := json.Unmarshal(raw, &preview); err != nil {
		t.Fatalf("decode preview: %v body=%s", err, raw)
	}
	if preview.RestrictedRefs != 1 || !preview.HoistBlockedByRestrictedRefs {
		t.Fatalf("preview restricted refs = %+v, want restricted_refs=1 blocked=true", preview)
	}
	if preview.Recommendation != domain.RecommendBlockedByPermissions {
		t.Fatalf("preview recommendation = %s, want %s", preview.Recommendation, domain.RecommendBlockedByPermissions)
	}
	if !strings.Contains(string(raw), "/sales/pudong") || strings.Contains(string(raw), "/internal/hr") {
		t.Fatalf("preview visible footprints leaked fenced space: %s", raw)
	}

	status, raw = api.do(t, http.MethodPost, "/api/v1/entities/preview", bob,
		map[string]any{"entity_id": "person:ghost"})
	assertAPIError(t, status, http.StatusNotFound, "ENTITY_NOT_FOUND", raw)

	measurePreviewLatency(t, api, bob)
}

func assertProjectedPublicNote(t *testing.T, state *domain.SpaceState, linkID string) {
	t.Helper()
	if state == nil {
		t.Fatal("via raw state is nil")
	}
	found := false
	for _, fact := range state.SymlinkProjections[linkID] {
		if fact.Predicate == "public_note" && slices.Equal(fact.Args, []string{"person:zhang", "public-safe"}) {
			found = true
		}
	}
	if !found {
		t.Fatalf("via SymlinkProjections[%s] = %+v, want projected public_note", linkID, state.SymlinkProjections[linkID])
	}
}

func assertHostViaSymlink(t *testing.T, state *domain.SpaceState, viaPath string) {
	t.Helper()
	if state == nil {
		t.Fatal("host raw state is nil")
	}
	for _, rev := range state.Revisions {
		if rev.ViaSymlink == viaPath {
			return
		}
	}
	t.Fatalf("host revisions missing ViaSymlink=%s: %+v", viaPath, state.Revisions)
}

func seedPreviewEvidence(t *testing.T, api *testAPI, admin map[string]string) {
	t.Helper()
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/sales/pudong",
		"summary":    "可见区候选实体",
		"mutation": domain.WriteMutation{
			Observations: []domain.Observation{
				spaceTestObservation("obs-sales-cand", "/sales/pudong", "华东区候选实体", adminPrincipal),
			},
			Mentions: []domain.ScopedMention{
				spaceTestMention("person:candidate_z", "obs-sales-cand", "person", "候选实体"),
			},
			Claims: []domain.Claim{
				spaceTestClaim("claim-sales-cand", "obs-sales-cand", "flagged",
					[]string{"person:candidate_z"}, domain.PolarityPositive, adminPrincipal),
			},
		},
	}, http.StatusOK)
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/internal/hr",
		"summary":    "隔离区敏感实体",
		"mutation": domain.WriteMutation{
			Observations: []domain.Observation{
				spaceTestObservation("obs-hr-secret", "/internal/hr", "隔离区机密实体", adminPrincipal),
				spaceTestObservation("obs-hr-cand", "/internal/hr", "隔离区同名候选实体", adminPrincipal),
			},
			Mentions: []domain.ScopedMention{
				spaceTestMention("person:secret_only", "obs-hr-secret", "person", "机密实体"),
				spaceTestMention("person:candidate_z", "obs-hr-cand", "person", "候选实体"),
			},
			Claims: []domain.Claim{
				spaceTestClaim("claim-hr-secret", "obs-hr-secret", "flagged",
					[]string{"person:secret_only"}, domain.PolarityPositive, adminPrincipal),
				spaceTestClaim("claim-hr-cand", "obs-hr-cand", "flagged",
					[]string{"person:candidate_z"}, domain.PolarityPositive, adminPrincipal),
			},
		},
	}, http.StatusOK)
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
}

func waitForFootprint(t *testing.T, api *testAPI, admin map[string]string, entityID string) {
	t.Helper()
	status, raw := api.do(t, http.MethodGet, "/api/v1/catalog", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("catalog status = %d body=%s", status, raw)
	}
	var envelope catalogEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode catalog: %v body=%s", err, raw)
	}
	if len(envelope.Catalog.EntityFootprints[entityID]) == 0 {
		t.Fatalf("catalog missing footprints for %s: %+v", entityID, envelope.Catalog.EntityFootprints)
	}
}

func measurePreviewLatency(t *testing.T, api *testAPI, headers map[string]string) {
	t.Helper()
	status, raw := api.do(t, http.MethodGet, "/api/v1/catalog", headers, nil)
	if status != http.StatusOK {
		t.Fatalf("catalog status = %d body=%s", status, raw)
	}
	var envelope catalogEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode catalog: %v body=%s", err, raw)
	}
	visible := mustQuerySpace(t, api, headers, map[string]any{
		"space_path": "/sales/pudong",
		"kind":       "RAW_STATE",
	})
	if visible.State == nil {
		t.Fatal("visible raw state is nil")
	}
	spaces := map[string]domain.SpaceState{"/sales/pudong": *visible.State}
	bobPrincipal := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:bob"}
	req := domain.GraphPreviewReq{EntityID: "person:candidate_z"}
	start := time.Now()
	const rounds = 7
	for range rounds {
		if _, err := domain.PreviewEntityGraph(envelope.Catalog, spaces, bobPrincipal, req); err != nil {
			t.Fatalf("PreviewEntityGraph: %v", err)
		}
	}
	if avg := time.Since(start) / rounds; avg >= 5*time.Millisecond {
		t.Fatalf("graph preview average latency = %v, want <5ms", avg)
	}
}

func TestSpaceAPI_RWReviewApprovalEnqueuesProjection(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/china", "/china/pudong", "/overseas", "/overseas/sg")
	seedSpaceOntology(t, api, admin)
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, map[string]any{
		"link_id":            "link-qc-rw",
		"via_space_path":     "/overseas/sg",
		"host_space_path":    "/china/pudong",
		"entity_id":          "person:zhang",
		"mode":               "RW",
		"allowed_predicates": []string{"public_note"},
		"epoch":              1,
	}, http.StatusCreated)
	grantTestPermission(t, api, admin, "/", "user:alice", 7)
	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin,
		map[string]any{"agent_id": spaceTestAgentID, "max_perm": 3, "allowed_prefixes": []string{"/"}},
		http.StatusOK)
	mustAPICommand(t, api, http.MethodPut, "/api/v1/spaces/mode", admin,
		map[string]any{"space_path": "/overseas/sg", "explicit_mode": "REVIEW_REQUIRED"}, http.StatusOK)
	mustAPICommand(t, api, http.MethodPut, "/api/v1/spaces/mode", admin,
		map[string]any{"space_path": "/china/pudong", "explicit_mode": "REVIEW_REQUIRED"}, http.StatusOK)

	writeThrough := domain.WriteMutation{
		Observations: []domain.Observation{
			spaceTestObservation("obs-qc-rw", "/china/pudong", "经写穿提交的公开备注", alicePrincipal),
		},
		Mentions: []domain.ScopedMention{
			spaceTestMention("person:zhang", "obs-qc-rw", "person", "张先生"),
		},
		Claims: []domain.Claim{
			spaceTestClaim("claim-qc-rw", "obs-qc-rw", "public_note",
				[]string{"person:zhang", "public-safe"}, domain.PolarityPositive, alicePrincipal),
		},
	}
	resp := mustApplyMutation(t, api, agentHeaders(spaceTestBatchID), map[string]any{
		"space_path":             "/overseas/sg",
		"via_symlink_link_id":    "link-qc-rw",
		"expected_symlink_epoch": 1,
		"summary":                "待审写穿投影",
		"mutation":               writeThrough,
	}, http.StatusAccepted)
	if resp.Result.Outcome != domain.OutcomeQueuedForReview ||
		resp.Result.Pending == nil || resp.Result.Pending.ID == "" {
		t.Fatalf("queued RW write = %+v, want pending review", resp.Result)
	}
	if resp.Result.Pending.NotifyViaSpace != "/overseas/sg" ||
		resp.Result.Pending.NotifyLinkID != "link-qc-rw" {
		t.Fatalf("pending notify metadata = %+v, want linked RW target", resp.Result.Pending)
	}
	pendingID := resp.Result.Pending.ID
	status, raw := api.do(t, http.MethodPost,
		"/api/v1/spaces/pending/"+pendingID+"/review", admin,
		map[string]any{"space_path": "/china/pudong", "approve": true, "comment": spaceTestReviewNote})
	if status != http.StatusOK {
		t.Fatalf("review status = %d body=%s, want 200", status, raw)
	}
	var reviewResp space.ReviewPendingResp
	if err := json.Unmarshal(raw, &reviewResp); err != nil {
		t.Fatalf("decode review response: %v body=%s", err, raw)
	}
	if !reviewResp.Accepted || reviewResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("review response = %+v, want accepted committed", reviewResp)
	}
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
	viaRaw := mustQuerySpace(t, api, admin, map[string]any{"space_path": "/overseas/sg", "kind": "RAW_STATE"})
	assertProjectedPublicNote(t, viaRaw.State, "link-qc-rw")
	hostRaw := mustQuerySpace(t, api, admin, map[string]any{"space_path": "/china/pudong", "kind": "RAW_STATE"})
	assertHostViaSymlink(t, hostRaw.State, "/overseas/sg")
}

func TestSpaceAPI_HoistTwoPhaseAndCoordination(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/sales", "/sales/pudong")
	seedSpaceOntology(t, api, admin)
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/sales/pudong",
		"summary":    "销售子空间原始证据",
		"mutation": domain.WriteMutation{
			Observations: []domain.Observation{
				spaceTestObservation("obs-private-call", "/sales/pudong", "私密通话：客户提及饮食偏好", adminPrincipal),
			},
			Mentions: []domain.ScopedMention{
				spaceTestMention("person:zhang", "obs-private-call", "person", "张先生"),
			},
			Claims: []domain.Claim{
				spaceTestClaim("claim-public", "obs-private-call", "prefers",
					[]string{"person:zhang", "vegetarian"}, domain.PolarityPositive, adminPrincipal),
				spaceTestClaim("claim-private", "obs-private-call", "private_call",
					[]string{"person:zhang", "secret"}, domain.PolarityPositive, adminPrincipal),
				spaceTestClaim("claim-public-2", "obs-private-call", "prefers",
					[]string{"person:zhang", "vegan"}, domain.PolarityPositive, adminPrincipal),
				spaceTestClaim("claim-public-3", "obs-private-call", "prefers",
					[]string{"person:zhang", "organic"}, domain.PolarityPositive, adminPrincipal),
			},
		},
	}, http.StatusOK)

	hoist := map[string]any{
		"canonical_entity_id": "person:zhang",
		"global_anchor_id":    spaceTestAnchorID,
		"selected_claim_ids":  []string{"claim-public"},
		"summary":             spaceTestSummary,
	}
	hoistResp := mustHoist(t, api, admin, map[string]any{
		"child_space_path":    "/sales/pudong",
		"ancestor_space_path": "/sales",
		"op_id":               "op-1",
		"hoist":               hoist,
	}, http.StatusOK)
	if hoistResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("hoist outcome = %s, want COMMITTED", hoistResp.Result.Outcome)
	}
	ancestorRaw := mustQuerySpace(t, api, admin, map[string]any{"space_path": "/sales", "kind": "RAW_STATE"})
	assertAncestorHoistState(t, ancestorRaw.State)
	childRaw := mustQuerySpace(t, api, admin, map[string]any{"space_path": "/sales/pudong", "kind": "RAW_STATE"})
	if childRaw.State == nil {
		t.Fatal("child raw state is nil")
	}
	if _, ok := childRaw.State.Ledger.Claims["claim-private"]; !ok {
		t.Fatal("hoist removed unselected private claim from child")
	}

	mustAPICommand(t, api, http.MethodPut, "/api/v1/spaces/mode", admin,
		map[string]any{"space_path": "/sales", "explicit_mode": "REVIEW_REQUIRED"}, http.StatusOK)
	grantTestPermission(t, api, admin, "/", "user:alice", 7)
	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin,
		map[string]any{"agent_id": spaceTestAgentID, "max_perm": 3, "allowed_prefixes": []string{"/sales"}},
		http.StatusOK)

	for idx, opID := range []string{"op-review", "op-after"} {
		hoistReq := map[string]any{
			"canonical_entity_id": "person:zhang",
			"global_anchor_id":    spaceTestAnchorID,
			"selected_claim_ids":  []string{"claim-public-" + string(rune('2'+idx))},
			"summary":             "复审上提摘要-" + opID,
		}
		resp := mustHoist(t, api, agentHeaders(""), map[string]any{
			"child_space_path":    "/sales/pudong",
			"ancestor_space_path": "/sales",
			"op_id":               opID,
			"hoist":               hoistReq,
		}, http.StatusAccepted)
		if resp.Result.Outcome != domain.OutcomeQueuedForReview {
			t.Fatalf("hoist %s outcome = %s, want QUEUED_FOR_REVIEW", opID, resp.Result.Outcome)
		}
		if resp.Result.Pending == nil || resp.Result.Pending.ID == "" {
			t.Fatalf("hoist %s missing ancestor pending: %+v", opID, resp.Result)
		}
		if resp.Result.Pending.FromSpace != "/sales/pudong" {
			t.Fatalf("hoist %s pending from_space = %q, want /sales/pudong", opID, resp.Result.Pending.FromSpace)
		}
	}
	queuedRaw := mustQuerySpace(t, api, admin, map[string]any{"space_path": "/sales", "kind": "RAW_STATE"})
	if queuedRaw.State == nil || len(queuedRaw.State.PendingQueue) != 2 {
		t.Fatalf("ancestor pending queue = %+v, want 2 reviewed hoists", queuedRaw.State)
	}
	for _, pending := range queuedRaw.State.PendingQueue {
		if pending.FromSpace != "/sales/pudong" {
			t.Fatalf("persisted pending %s from_space = %q, want /sales/pudong", pending.ID, pending.FromSpace)
		}
	}
}

func assertAncestorHoistState(t *testing.T, state *domain.SpaceState) {
	t.Helper()
	if state == nil {
		t.Fatal("ancestor raw state is nil")
	}
	if len(state.Ledger.Claims) != 1 {
		t.Fatalf("ancestor claim count = %d, want 1: %+v", len(state.Ledger.Claims), state.Ledger.Claims)
	}
	foundClaim := false
	for _, claim := range state.Ledger.Claims {
		if claim.Predicate == "prefers" &&
			slices.Equal(claim.ArgMentionIDs, []string{spaceTestAnchorID, "vegetarian"}) {
			foundClaim = true
		}
	}
	if !foundClaim {
		t.Fatalf("ancestor missing hoisted prefers claim: %+v", state.Ledger.Claims)
	}
	foundSummary := false
	for _, obs := range state.Ledger.Observations {
		if strings.Contains(obs.Excerpt, "私密通话") {
			t.Fatalf("private child excerpt leaked into ancestor: %+v", obs)
		}
		if obs.Excerpt == spaceTestSummary {
			foundSummary = true
		}
	}
	if !foundSummary {
		t.Fatalf("ancestor missing sanitized summary observation: %+v", state.Ledger.Observations)
	}
	if _, ok := state.Ledger.Mentions[spaceTestAnchorID]; !ok {
		t.Fatalf("ancestor missing global anchor mention %s: %+v", spaceTestAnchorID, state.Ledger.Mentions)
	}
	for id := range state.Ledger.Claims {
		if id == "claim-private" {
			t.Fatal("private claim leaked into ancestor")
		}
	}
}

func setupHoistDurabilityFixture(t *testing.T) (*testAPI, *recordingInvoker) {
	t.Helper()
	api, spy := newSpyTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/sales", "/sales/pudong", "/overseas", "/overseas/sg")
	seedSpaceOntology(t, api, admin)
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, map[string]any{
		"link_id":            "link-hoist-qc",
		"via_space_path":     "/overseas/sg",
		"host_space_path":    "/sales/pudong",
		"entity_id":          "person:zhang",
		"mode":               "RW",
		"allowed_predicates": []string{"public_note"},
		"epoch":              1,
	}, http.StatusCreated)
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/sales/pudong",
		"summary":    "销售子空间原始证据",
		"mutation": domain.WriteMutation{
			Observations: []domain.Observation{
				spaceTestObservation("obs-hoist-durable", "/sales/pudong", "客户偏好素食", adminPrincipal),
			},
			Mentions: []domain.ScopedMention{
				spaceTestMention("person:zhang", "obs-hoist-durable", "person", "张先生"),
			},
			Claims: []domain.Claim{
				spaceTestClaim("claim-public", "obs-hoist-durable", "prefers",
					[]string{"person:zhang", "vegetarian"}, domain.PolarityPositive, adminPrincipal),
			},
		},
	}, http.StatusOK)
	return api, spy
}

func hoistDurabilityBody(opID string) map[string]any {
	return map[string]any{
		"child_space_path":    "/sales/pudong",
		"ancestor_space_path": "/sales",
		"op_id":               opID,
		"hoist": map[string]any{
			"canonical_entity_id": "person:zhang",
			"global_anchor_id":    spaceTestAnchorID,
			"selected_claim_ids":  []string{"claim-public"},
			"summary":             spaceTestSummary,
		},
	}
}

func assertHoistLinkRedirected(t *testing.T, api *testAPI) {
	t.Helper()
	status, raw := api.do(t, http.MethodGet, "/api/v1/catalog", adminHeaders(), nil)
	envelope := decodeCatalog(t, status, raw)
	link, ok := envelope.Catalog.Symlinks["link-hoist-qc"]
	if !ok {
		t.Fatalf("catalog missing link-hoist-qc: %+v", envelope.Catalog.Symlinks)
	}
	if !link.Active || link.HostSpacePath != "/sales" || link.EntityID != spaceTestAnchorID || link.Epoch != 2 {
		t.Fatalf("hoist link = %+v, want active host /sales anchor %s epoch 2", link, spaceTestAnchorID)
	}
}

func TestSpaceAPI_HoistCommitSurvivesClientCancellation(t *testing.T) {
	api, spy := setupHoistDurabilityFixture(t)
	requestCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	spy.setBefore(func(actorType, actorID, method string) {
		if actorType == "SpaceActor" && actorID == "/sales" && method == "ApplyMutation" {
			cancel()
		}
	})
	body, err := json.Marshal(hoistDurabilityBody("op-cancel"))
	if err != nil {
		t.Fatalf("marshal hoist body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/spaces/hoist", strings.NewReader(string(body)))
	req = req.WithContext(requestCtx)
	for key, value := range adminHeaders() {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	api.server.Config.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("canceled-client hoist status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
	assertHoistLinkRedirected(t, api)
	ancestorRaw := mustQuerySpace(t, api, adminHeaders(), map[string]any{"space_path": "/sales", "kind": "RAW_STATE"})
	assertAncestorHoistState(t, ancestorRaw.State)
}

func TestSpaceAPI_HoistFinishRecoversAmbiguousResponse(t *testing.T) {
	api, spy := setupHoistDurabilityFixture(t)
	spy.setAfter(func(actorType, actorID, method string, resp []byte, err error) ([]byte, error) {
		if method == "FinishCoordination" && err == nil {
			return nil, errors.New("simulated lost finish response")
		}
		return resp, err
	})
	resp := mustHoist(t, api, adminHeaders(), hoistDurabilityBody("op-ambiguous"), http.StatusOK)
	if resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("hoist outcome = %s, want COMMITTED", resp.Result.Outcome)
	}
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
	assertHoistLinkRedirected(t, api)
}

func setupHoistReviewFixture(t *testing.T) (*testAPI, map[string]string, map[string]string) {
	t.Helper()
	api, _ := setupHoistDurabilityFixture(t)
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/ops")
	seedSpaceOntology(t, api, admin)
	grantTestPermission(t, api, admin, "/", "user:alice", 7)
	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin,
		map[string]any{"agent_id": spaceTestAgentID, "max_perm": 3, "allowed_prefixes": []string{"/"}},
		http.StatusOK)
	mustAPICommand(t, api, http.MethodPut, "/api/v1/spaces/mode", admin, map[string]any{
		"space_path": "/sales", "explicit_mode": "REVIEW_REQUIRED",
	}, http.StatusOK)
	return api, admin, agentHeaders(spaceTestBatchID)
}

func TestSpaceAPI_HoistReviewApprovalRedirectsSymlink(t *testing.T) {
	api, admin, agent := setupHoistReviewFixture(t)
	resp := mustHoist(t, api, agent, hoistDurabilityBody("op-review-hoist"), http.StatusAccepted)
	if resp.Result.Outcome != domain.OutcomeQueuedForReview || resp.Result.Pending == nil {
		t.Fatalf("hoist response = %+v, want queued pending", resp)
	}
	if resp.Result.Pending.FromSpace != "/sales/pudong" {
		t.Fatalf("pending from_space = %q, want /sales/pudong", resp.Result.Pending.FromSpace)
	}
	pendingID := resp.Result.Pending.ID
	reviewStatus, reviewRaw := api.do(t, http.MethodPost, "/api/v1/spaces/pending/"+pendingID+"/review",
		admin, map[string]any{"space_path": "/sales", "approve": true, "comment": "批准提升"})
	if reviewStatus != http.StatusOK {
		t.Fatalf("review status = %d body=%s, want 200", reviewStatus, reviewRaw)
	}
	var reviewResp space.ReviewPendingResp
	if err := json.Unmarshal(reviewRaw, &reviewResp); err != nil {
		t.Fatalf("decode review response: %v body=%s", err, reviewRaw)
	}
	if !reviewResp.Accepted || reviewResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("review response = %+v, want accepted committed", reviewResp)
	}
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
	assertHoistLinkRedirected(t, api)
}

func TestSpaceAPI_HoistReviewRejectionLeavesSymlinkUnchanged(t *testing.T) {
	api, admin, agent := setupHoistReviewFixture(t)
	resp := mustHoist(t, api, agent, hoistDurabilityBody("op-review-reject"), http.StatusAccepted)
	pendingID := resp.Result.Pending.ID
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/pending/"+pendingID+"/review",
		admin, map[string]any{"space_path": "/sales", "approve": false, "comment": "证据不足，拒绝提升"})
	if status != http.StatusOK {
		t.Fatalf("review status = %d body=%s, want 200", status, raw)
	}
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
	catStatus, catRaw := api.do(t, http.MethodGet, "/api/v1/catalog", admin, nil)
	envelope := decodeCatalog(t, catStatus, catRaw)
	link := envelope.Catalog.Symlinks["link-hoist-qc"]
	if !link.Active || link.HostSpacePath != "/sales/pudong" || link.EntityID != "person:zhang" || link.Epoch != 1 {
		t.Fatalf("rejected hoist changed link: %+v", link)
	}
}

func TestSpaceAPI_RWInFlightWriteRejectedAfterUnlink(t *testing.T) {
	api, spy := newSpyTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/china", "/china/pudong", "/overseas", "/overseas/sg")
	seedSpaceOntology(t, api, admin)
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, map[string]any{
		"link_id":            "link-zhang",
		"via_space_path":     "/overseas/sg",
		"host_space_path":    "/china/pudong",
		"entity_id":          "person:zhang",
		"mode":               "RW",
		"allowed_predicates": []string{"public_note"},
		"epoch":              1,
	}, http.StatusCreated)
	grantTestPermission(t, api, admin, "/", "user:alice", 7)
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseFn()
	spy.setBefore(func(actorType, actorID, method string) {
		if actorType == "SpaceActor" && actorID == "/china/pudong" && method == "ApplyMutation" {
			close(entered)
			<-release
		}
	})
	body, err := json.Marshal(map[string]any{
		"space_path":             "/overseas/sg",
		"via_symlink_link_id":    "link-zhang",
		"expected_symlink_epoch": 1,
		"summary":                "在途写穿链接写入",
		"mutation": domain.WriteMutation{
			Observations: []domain.Observation{
				spaceTestObservation("obs-inflight", "/china/pudong", "在途公开备注", alicePrincipal),
			},
			Mentions: []domain.ScopedMention{
				spaceTestMention("person:zhang", "obs-inflight", "person", "张先生"),
			},
			Claims: []domain.Claim{
				spaceTestClaim("claim-inflight", "obs-inflight", "public_note",
					[]string{"person:zhang", "inflight"}, domain.PolarityPositive, alicePrincipal),
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal mutation: %v", err)
	}
	type mutationResult struct {
		status int
		code   string
		err    error
	}
	resultCh := make(chan mutationResult, 1)
	go func() {
		req, reqErr := http.NewRequest(http.MethodPost, api.server.URL+"/api/v1/spaces/mutations",
			strings.NewReader(string(body)))
		if reqErr != nil {
			resultCh <- mutationResult{err: reqErr}
			return
		}
		for key, value := range headersFor(protocol.PrincipalUser, "user:alice") {
			req.Header.Set(key, value)
		}
		httpResp, doErr := api.client.Do(req)
		if doErr != nil {
			resultCh <- mutationResult{err: doErr}
			return
		}
		defer func() { _ = httpResp.Body.Close() }()
		var envelope apiErrorEnvelope
		decErr := json.NewDecoder(httpResp.Body).Decode(&envelope)
		resultCh <- mutationResult{status: httpResp.StatusCode, code: envelope.Code, err: decErr}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-flight host ApplyMutation")
	}
	mustAPICommand(t, api, http.MethodDelete, "/api/v1/symlinks/link-zhang", admin, nil, http.StatusOK)
	releaseFn()
	select {
	case res := <-resultCh:
		if res.err != nil {
			t.Fatalf("in-flight request error: %v", res.err)
		}
		if res.status != http.StatusConflict || res.code != "STALE_EPOCH" {
			t.Fatalf("in-flight write status=%d code=%s, want 409 STALE_EPOCH", res.status, res.code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-flight mutation rejection")
	}
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
	hostRaw := mustQuerySpace(t, api, admin, map[string]any{"space_path": "/china/pudong", "kind": "RAW_STATE"})
	if hostRaw.State != nil {
		if _, ok := hostRaw.State.Ledger.Claims["claim-inflight"]; ok {
			t.Fatalf("stale in-flight write committed after unlink: %+v", hostRaw.State.Ledger.Claims)
		}
	}
	viaRaw := mustQuerySpace(t, api, admin, map[string]any{"space_path": "/overseas/sg", "kind": "RAW_STATE"})
	if viaRaw.State != nil && len(viaRaw.State.SymlinkProjections["link-zhang"]) > 0 {
		t.Fatalf("stale in-flight write projected after unlink: %+v", viaRaw.State.SymlinkProjections)
	}
}

func TestSpaceAPI_Adversarial(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/ops", "/sales", "/sales/pudong", "/china", "/secretspace")
	seedSpaceOntology(t, api, admin)
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	hoist := map[string]any{
		"canonical_entity_id": "person:zhang",
		"global_anchor_id":    spaceTestAnchorID,
		"summary":             spaceTestSummary,
	}
	cases := []struct {
		name       string
		path       string
		headers    map[string]string
		body       any
		wantStatus int
		wantCode   string
	}{
		{
			name:       "query without read grant",
			path:       "/api/v1/spaces/query",
			headers:    bob,
			body:       map[string]any{"space_path": "/secretspace", "kind": "RAW_STATE"},
			wantStatus: http.StatusForbidden,
			wantCode:   "PERMISSION_DENIED",
		},
		{
			name:       "invalid query kind",
			path:       "/api/v1/spaces/query",
			headers:    admin,
			body:       map[string]any{"space_path": "/ops", "kind": "BOGUS"},
			wantStatus: http.StatusBadRequest,
			wantCode:   "INVALID_INPUT",
		},
		{
			name:       "blank mutation summary",
			path:       "/api/v1/spaces/mutations",
			headers:    admin,
			body:       map[string]any{"space_path": "/ops", "summary": "   ", "mutation": domain.WriteMutation{}},
			wantStatus: http.StatusBadRequest,
			wantCode:   "INVALID_INPUT",
		},
		{
			name:    "unknown symlink link",
			path:    "/api/v1/spaces/mutations",
			headers: admin,
			body: map[string]any{
				"space_path":             "/china",
				"via_symlink_link_id":    "link-missing",
				"expected_symlink_epoch": 1,
				"summary":                "未知链接",
				"mutation":               domain.WriteMutation{},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "INVALID_SYMLINK",
		},
		{
			name:    "blank review comment",
			path:    "/api/v1/spaces/pending/pend-x/review",
			headers: admin,
			body: map[string]any{
				"space_path": "/ops",
				"approve":    true,
				"comment":    "  ",
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "REVIEW_COMMENT_REQUIRED",
		},
		{
			name:    "agent cannot review",
			path:    "/api/v1/spaces/pending/pend-x/review",
			headers: agentHeaders(""),
			body: map[string]any{
				"space_path": "/ops",
				"approve":    true,
				"comment":    "同意",
			},
			wantStatus: http.StatusForbidden,
			wantCode:   "GOVERNANCE_HUMAN_ONLY",
		},
		{
			name:    "agent cannot rollback",
			path:    "/api/v1/spaces/rollback-bot",
			headers: agentHeaders(""),
			body: map[string]any{
				"space_path": "/ops",
				"req": map[string]any{
					"agent_identity": spaceTestAgentID,
					"reason":         "越权回退",
				},
			},
			wantStatus: http.StatusForbidden,
			wantCode:   "GOVERNANCE_HUMAN_ONLY",
		},
		{
			name:    "hoist demotion forbidden",
			path:    "/api/v1/spaces/hoist",
			headers: admin,
			body: map[string]any{
				"child_space_path":    "/sales",
				"ancestor_space_path": "/sales/pudong",
				"op_id":               "op-down",
				"hoist":               hoist,
			},
			wantStatus: http.StatusForbidden,
			wantCode:   "DEMOTION_FORBIDDEN",
		},
		{
			name:    "hoist parallel spaces",
			path:    "/api/v1/spaces/hoist",
			headers: admin,
			body: map[string]any{
				"child_space_path":    "/china",
				"ancestor_space_path": "/sales",
				"op_id":               "op-parallel",
				"hoist":               hoist,
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "INVALID_INPUT",
		},
		{
			name:    "hoist blank op id",
			path:    "/api/v1/spaces/hoist",
			headers: admin,
			body: map[string]any{
				"child_space_path":    "/sales/pudong",
				"ancestor_space_path": "/sales",
				"op_id":               "  ",
				"hoist":               hoist,
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "INVALID_INPUT",
		},
		{
			name:       "preview unknown entity",
			path:       "/api/v1/entities/preview",
			headers:    admin,
			body:       map[string]any{"entity_id": "person:ghost"},
			wantStatus: http.StatusNotFound,
			wantCode:   "ENTITY_NOT_FOUND",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := api.do(t, http.MethodPost, tc.path, tc.headers, tc.body)
			assertAPIError(t, status, tc.wantStatus, tc.wantCode, raw)
		})
	}
}
