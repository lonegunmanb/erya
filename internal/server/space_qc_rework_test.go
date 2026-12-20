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
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

func newCustomTestAPI(
	t *testing.T,
	cluster *actorhost.MemCluster,
	wrap func(relay.ActorInvoker) relay.ActorInvoker,
) *testAPI {
	t.Helper()
	invoker := cluster.Invoker()
	if wrap != nil {
		invoker = wrap(invoker)
	}
	srv, err := server.NewServer(invoker, server.Options{})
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

func publicProjectionOntology(origin string) domain.WriteMutation {
	return domain.WriteMutation{
		Terms: []domain.TermDef{
			{Name: "person", Kind: domain.TermEntityKind, PublicBaseline: true, Lifecycle: domain.LifecycleActive, OriginSpace: origin, Version: 1},
			{Name: "property", Kind: domain.TermEntityKind, PublicBaseline: true, Lifecycle: domain.LifecycleActive, OriginSpace: origin, Version: 1},
			{
				Name: "related", Kind: domain.TermPredicate, PublicBaseline: true,
				Roles: []domain.RoleDef{
					{Name: "who", EntityKind: "person"},
					{Name: "what", EntityKind: "property"},
				},
				Lifecycle: domain.LifecycleActive, OriginSpace: origin, Version: 1,
			},
		},
	}
}

func publicFactMutation(
	spacePath, obsID, propertyID string,
	author protocol.CallerPrincipal,
) domain.WriteMutation {
	return domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: obsID, SpacePath: spacePath, SourceID: "src-" + obsID,
			SourceKind: domain.SourceDirectRecord, Excerpt: "公开证据 " + obsID, Author: author,
		}},
		Mentions: []domain.ScopedMention{
			{ID: "person:p1", ObsID: obsID, EntityKind: "person", SurfaceText: "张三"},
			{ID: propertyID, ObsID: obsID, EntityKind: "property", SurfaceText: propertyID},
		},
		Claims: []domain.Claim{{
			ID: "claim-" + obsID, ObsID: obsID, Predicate: "related",
			ArgMentionIDs: []string{"person:p1", propertyID},
			Polarity:      domain.PolarityPositive, Author: author,
		}},
	}
}

func seedHostMirrorProjection(
	t *testing.T,
	api *testAPI,
	admin map[string]string,
) {
	t.Helper()
	createTestSpaces(t, api, admin, "/host", "/mirror")
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/host", "summary": "注册投影词表",
		"mutation": publicProjectionOntology("/host"),
	}, http.StatusOK)
	status, raw := api.do(t, http.MethodPost, "/api/v1/symlinks", admin, domain.SymlinkDef{
		LinkID: "link-mirror", ViaSpacePath: "/mirror", HostSpacePath: "/host",
		EntityID: "person:p1", Mode: domain.SymlinkRW, Epoch: 1,
	})
	mustCommand(t, status, http.StatusCreated, raw)
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after link registration: %v", err)
	}
}

func TestSpaceAPI_QueuedHoistProvenanceAndGovernanceCompletion(t *testing.T) {
	for _, approve := range []bool{true, false} {
		name := "approval_redirects_link"
		if !approve {
			name = "rejection_leaves_link_unchanged"
		}
		t.Run(name, func(t *testing.T) {
			api := newTestAPI(t, server.Options{})
			admin := adminHeaders()
			hoist := seedHoistFixture(t, api, admin)
			agentHeaders := agentTestHeaders("agent:hoistor", "user:alice", "batch-hoist-1")
			grantTestPermission(t, api, admin, "/", "user:alice", int(domain.PermRead|domain.PermWrite))
			registerTestCeiling(t, api, admin, "agent:hoistor", int(domain.PermRead|domain.PermWrite), []string{"/team"})
			setTestMode(t, api, admin, "/team/sub", "AUTOPILOT")
			setTestMode(t, api, admin, "/team", "REVIEW_REQUIRED")

			opID := "op-queued-hoist-reject"
			if approve {
				opID = "op-queued-hoist-approve"
			}
			status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/hoist", agentHeaders,
				hoistBody("/team/sub", "/team", opID, hoist))
			if status != http.StatusAccepted {
				t.Fatalf("queued hoist status = %d body=%s, want 202", status, raw)
			}
			var queued space.ApplyMutationResp
			if err := json.Unmarshal(raw, &queued); err != nil || !queued.Accepted {
				t.Fatalf("queued hoist decode err=%v resp=%+v body=%s", err, queued, raw)
			}
			pending := queued.Result.Pending
			if queued.Result.Outcome != domain.OutcomeQueuedForReview || pending == nil {
				t.Fatalf("queued hoist result = %+v, want queued pending", queued.Result)
			}
			if pending.FromSpace != "/team/sub" || pending.Hoist == nil ||
				pending.Hoist.OpID != opID || pending.Hoist.FromSpace != "/team/sub" ||
				pending.Hoist.AncestorSpace != "/team" || pending.Hoist.GlobalAnchorID != hoist.GlobalAnchorID {
				t.Fatalf("queued hoist lost provenance: %+v", pending)
			}
			if !strings.Contains(string(raw), `"from_space":"/team/sub"`) {
				t.Fatalf("queued hoist wire omitted from_space: %s", raw)
			}
			if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
				t.Fatalf("WaitOutboxDrained after queued hoist: %v", err)
			}

			status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/pending/"+pending.ID+"/review", admin,
				map[string]any{"space_path": "/team", "approve": approve, "comment": "human governance review"})
			if status != http.StatusOK {
				t.Fatalf("review status = %d body=%s, want 200", status, raw)
			}
			if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
				t.Fatalf("WaitOutboxDrained after review: %v", err)
			}
			if approve {
				ancestor := mustRawState(t, api, admin, "/team")
				if !domain.HoistAppliedToState(ancestor, hoist, "/team/sub") {
					t.Fatalf("approved ancestor anchor missing: %+v", ancestor.Ledger.Observations)
				}
				assertHoistLinkHost(t, api, admin, "/team")
				return
			}
			ancestor := mustRawState(t, api, admin, "/team")
			if domain.HoistAppliedToState(ancestor, hoist, "/team/sub") {
				t.Fatalf("rejected hoist still applied ancestor mutation")
			}
			assertHoistLinkHost(t, api, admin, "/team/sub")
		})
	}
}

func TestSpaceAPI_ProjectionRefreshOnReviewApproval(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	seedHostMirrorProjection(t, api, admin)
	grantTestPermission(t, api, admin, "/", "user:alice", int(domain.PermRead|domain.PermWrite))
	registerTestCeiling(t, api, admin, "agent:writer", int(domain.PermRead|domain.PermWrite), []string{"/host", "/mirror"})
	setTestMode(t, api, admin, "/mirror", "AUTOPILOT")
	setTestMode(t, api, admin, "/host", "REVIEW_REQUIRED")
	agentHeaders := agentTestHeaders("agent:writer", "user:alice", "batch-rw-1")
	agent := agentTestPrincipal("agent:writer", "user:alice", "batch-rw-1")
	writeMut := publicFactMutation("/host", "obs-rw-approve", "property:approved", agent)

	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/mutations", agentHeaders, map[string]any{
		"space_path": "/mirror", "via_symlink_link_id": "link-mirror",
		"expected_symlink_epoch": 1, "summary": "经 RW 挂载提交公开事实", "mutation": writeMut,
	})
	if status != http.StatusAccepted {
		t.Fatalf("RW queued write status = %d body=%s, want 202", status, raw)
	}
	var queued space.ApplyMutationResp
	if err := json.Unmarshal(raw, &queued); err != nil || queued.Result.Pending == nil {
		t.Fatalf("RW queued decode err=%v resp=%+v body=%s", err, queued, raw)
	}
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after queued RW write: %v", err)
	}
	mirrorBefore := mustSnapshot(t, api, admin, "/mirror")
	assertFactStatus(t, mirrorBefore, "related", []string{"person:p1", "property:approved"}, domain.StatusUnknown)

	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/pending/"+queued.Result.Pending.ID+"/review", admin,
		map[string]any{"space_path": "/host", "approve": true, "comment": "人审通过写穿"})
	if status != http.StatusOK {
		t.Fatalf("review approve status = %d body=%s, want 200", status, raw)
	}
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after approval: %v", err)
	}
	hostSnap := mustSnapshot(t, api, admin, "/host")
	assertFactStatus(t, hostSnap, "related", []string{"person:p1", "property:approved"}, domain.StatusSupported)
	mirrorSnap := mustSnapshot(t, api, admin, "/mirror")
	assertFactStatus(t, mirrorSnap, "related", []string{"person:p1", "property:approved"}, domain.StatusSupported)
}

func TestSpaceAPI_BotRollbackWithdrawsProjection(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	seedHostMirrorProjection(t, api, admin)
	grantTestPermission(t, api, admin, "/host", "user:alice", int(domain.PermRead|domain.PermWrite))
	registerTestCeiling(t, api, admin, "agent:botwriter", int(domain.PermRead|domain.PermWrite), []string{"/host"})
	setTestMode(t, api, admin, "/host", "AUTOPILOT")
	agent := agentTestPrincipal("agent:botwriter", "user:alice", "batch-rollback")
	agentHeaders := agentTestHeaders("agent:botwriter", "user:alice", "batch-rollback")
	writeMut := publicFactMutation("/host", "obs-bot-rollback", "property:bot", agent)
	mustApplyMutation(t, api, agentHeaders, map[string]any{
		"space_path": "/host", "summary": "Agent 自动写入", "mutation": writeMut,
	}, http.StatusOK)
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after bot write: %v", err)
	}
	mirrorSnap := mustSnapshot(t, api, admin, "/mirror")
	assertFactStatus(t, mirrorSnap, "related", []string{"person:p1", "property:bot"}, domain.StatusSupported)

	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/rollback-bot", admin, map[string]any{
		"space_path": "/host",
		"req": domain.BotRollbackReq{
			AgentIdentity: "agent:botwriter", BatchID: "batch-rollback", Reason: "回滚自动批次",
		},
	})
	if status != http.StatusOK {
		t.Fatalf("rollback status = %d body=%s, want 200", status, raw)
	}
	var rollback space.RollbackBotResp
	if err := json.Unmarshal(raw, &rollback); err != nil || !rollback.Accepted || rollback.Result.RollbackRevision == nil {
		t.Fatalf("rollback decode err=%v resp=%+v body=%s", err, rollback, raw)
	}
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after rollback: %v", err)
	}
	hostSnap := mustSnapshot(t, api, admin, "/host")
	if got := domain.QueryFactStatus(hostSnap, "related", "person:p1", "property:bot").Status; got == domain.StatusSupported {
		t.Fatalf("rolled back host fact still SUPPORTED")
	}
	mirrorSnap = mustSnapshot(t, api, admin, "/mirror")
	assertFactStatus(t, mirrorSnap, "related", []string{"person:p1", "property:bot"}, domain.StatusUnknown)
}

type delayOneApplyInvoker struct {
	base    relay.ActorInvoker
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (d *delayOneApplyInvoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	if actorType == "SpaceActor" && method == "ApplyMutation" {
		var req space.ApplyMutationReq
		if err := json.Unmarshal(payload, &req); err == nil && req.ViaLinkID != "" && req.SpacePath == "/host" {
			d.once.Do(func() {
				close(d.entered)
				<-d.release
			})
		}
	}
	return d.base.InvokeActor(ctx, actorType, actorID, method, payload)
}

func rawDo(
	client *http.Client,
	method, url string,
	headers map[string]string,
	body any,
) (int, []byte, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(context.Background(), method, url, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	out, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		return 0, nil, readErr
	}
	if closeErr != nil {
		return 0, nil, closeErr
	}
	return resp.StatusCode, out, nil
}

func TestSpaceAPI_RWWriteFencedByAuthoritativeUnlink(t *testing.T) {
	delay := &delayOneApplyInvoker{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	api := newFaultTestAPI(t, func(base relay.ActorInvoker) relay.ActorInvoker {
		delay.base = base
		return delay
	})
	admin := adminHeaders()
	adminP := adminPrincipal()
	createTestSpaces(t, api, admin, "/host", "/via")
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/host", "summary": "注册宿主词表",
		"mutation": publicProjectionOntology("/host"),
	}, http.StatusOK)
	status, raw := api.do(t, http.MethodPost, "/api/v1/symlinks", admin, domain.SymlinkDef{
		LinkID: "link-rw", ViaSpacePath: "/via", HostSpacePath: "/host",
		EntityID: "person:p1", Mode: domain.SymlinkRW, Epoch: 1,
	})
	mustCommand(t, status, http.StatusCreated, raw)
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after register: %v", err)
	}
	body := map[string]any{
		"space_path": "/via", "via_symlink_link_id": "link-rw",
		"expected_symlink_epoch": 1, "summary": "并发写穿",
		"mutation": publicFactMutation("/host", "obs-raced", "property:raced", adminP),
	}
	type result struct {
		status int
		raw    []byte
		err    error
	}
	done := make(chan result, 1)
	go func() {
		status, raw, err := rawDo(api.client, http.MethodPost, api.server.URL+"/api/v1/spaces/mutations", admin, body)
		done <- result{status: status, raw: raw, err: err}
	}()
	<-delay.entered
	status, raw = api.do(t, http.MethodDelete, "/api/v1/symlinks/link-rw", admin, nil)
	mustCommand(t, status, http.StatusOK, raw)
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after unlink: %v", err)
	}
	close(delay.release)
	res := <-done
	if res.err != nil {
		t.Fatalf("delayed write request: %v", res.err)
	}
	if res.status != http.StatusConflict {
		t.Fatalf("delayed stale RW write status = %d body=%s, want 409", res.status, res.raw)
	}
	hostState := mustRawState(t, api, admin, "/host")
	if _, ok := hostState.Ledger.Observations["obs-raced"]; ok {
		t.Fatalf("stale RW write persisted after unlink: %+v", hostState.Ledger.Observations["obs-raced"])
	}
}

type lostHoistApplyInvoker struct {
	base       relay.ActorInvoker
	mu         sync.Mutex
	fired      bool
	applyCalls int
}

func (l *lostHoistApplyInvoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	if actorType == "SpaceActor" && method == "ApplyMutation" {
		var req space.ApplyMutationReq
		if err := json.Unmarshal(payload, &req); err == nil && req.Hoist != nil {
			l.mu.Lock()
			l.applyCalls++
			fire := !l.fired
			l.fired = true
			l.mu.Unlock()
			raw, err := l.base.InvokeActor(ctx, actorType, actorID, method, payload)
			if fire && err == nil {
				return nil, errors.New("lost hoist apply response")
			}
			return raw, err
		}
	}
	return l.base.InvokeActor(ctx, actorType, actorID, method, payload)
}

func (l *lostHoistApplyInvoker) calls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.applyCalls
}

func TestSpaceAPI_HoistReconcilesLostApplyResponse(t *testing.T) {
	lost := &lostHoistApplyInvoker{}
	api := newFaultTestAPI(t, func(base relay.ActorInvoker) relay.ActorInvoker {
		lost.base = base
		return lost
	})
	admin := adminHeaders()
	hoist := seedHoistFixture(t, api, admin)
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/hoist", admin,
		hoistBody("/team/sub", "/team", "op-lost-apply", hoist))
	if status != http.StatusOK {
		t.Fatalf("lost-apply hoist status = %d body=%s, want 200", status, raw)
	}
	assertHoistLinkHost(t, api, admin, "/team")
	ancestor := mustRawState(t, api, admin, "/team")
	if !domain.HoistAppliedToState(ancestor, hoist, "/team/sub") {
		t.Fatalf("lost-apply hoist missing ancestor anchor")
	}
	if got := lost.calls(); got != 1 {
		t.Fatalf("hoist apply calls = %d, want 1 (reconcile without duplicate apply)", got)
	}
}

type expireFinishInvoker struct {
	base    relay.ActorInvoker
	nowNano *atomic.Int64
	mu      sync.Mutex
	fired   bool
}

func (e *expireFinishInvoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	if actorType == "SpaceCatalogActor" && method == "FinishCoordination" {
		var req catalog.FinishCoordReq
		if err := json.Unmarshal(payload, &req); err == nil && !req.Abort {
			e.mu.Lock()
			fire := !e.fired
			e.fired = true
			e.mu.Unlock()
			if fire {
				e.nowNano.Add(int64(31 * time.Second))
			}
		}
	}
	return e.base.InvokeActor(ctx, actorType, actorID, method, payload)
}

func TestSpaceAPI_HoistRecoversAfterCoordinationLeaseExpiry(t *testing.T) {
	nowNano := &atomic.Int64{}
	nowNano.Store(time.Now().UnixNano())
	clock := func() time.Time { return time.Unix(0, nowNano.Load()) }
	cluster, err := actorhost.NewMemClusterWithClock("user:admin", clock)
	if err != nil {
		t.Fatalf("NewMemClusterWithClock: %v", err)
	}
	var expirer *expireFinishInvoker
	api := newCustomTestAPI(t, cluster, func(base relay.ActorInvoker) relay.ActorInvoker {
		expirer = &expireFinishInvoker{base: base, nowNano: nowNano}
		return expirer
	})
	admin := adminHeaders()
	hoist := seedHoistFixture(t, api, admin)
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/hoist", admin,
		hoistBody("/team/sub", "/team", "op-lease-expiry", hoist))
	if status != http.StatusOK {
		t.Fatalf("lease-expiry hoist status = %d body=%s, want 200", status, raw)
	}
	if expirer == nil {
		t.Fatal("expire wrapper not installed")
	}
	assertHoistLinkHost(t, api, admin, "/team")
	ancestor := mustRawState(t, api, admin, "/team")
	if !domain.HoistAppliedToState(ancestor, hoist, "/team/sub") {
		t.Fatalf("lease-expiry hoist missing ancestor anchor")
	}
}

func TestSpaceAPI_HoistBlockedByRestrictedFootprints(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	adminP := adminPrincipal()
	hoist := seedHoistFixture(t, api, admin)
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after hoist fixture: %v", err)
	}
	createTestSpaces(t, api, admin, "/team/vault")
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/team/vault", "summary": "隔离区同实体引用",
		"mutation": domain.WriteMutation{
			Observations: []domain.Observation{{
				ID: "obs-vault-seed", SpacePath: "/team/vault", SourceID: "src-vault",
				SourceKind: domain.SourceDirectRecord, Excerpt: "隔离区证据", Author: adminP,
			}},
			Mentions: []domain.ScopedMention{{
				ID: "person:zhang", ObsID: "obs-vault-seed", EntityKind: "person", SurfaceText: "张三",
			}},
			Claims: []domain.Claim{{
				ID: "claim-vault", ObsID: "obs-vault-seed", Predicate: "prefers",
				ArgMentionIDs: []string{"person:zhang", "vegetarian"},
				Polarity:      domain.PolarityPositive, Author: adminP,
			}},
		},
	}, http.StatusOK)
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after vault seed: %v", err)
	}
	setTestVaultFence(t, api, admin, "/team/vault", true)
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after vault fence: %v", err)
	}
	grantTestPermission(t, api, admin, "/", "user:editor", int(domain.PermAll))
	editor := headersFor(protocol.PrincipalUser, "user:editor")

	status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", editor,
		map[string]any{"entity_id": "person:zhang"})
	if status != http.StatusOK {
		t.Fatalf("editor preview status = %d body=%s, want 200", status, raw)
	}
	if strings.Contains(string(raw), "/team/vault") {
		t.Fatalf("preview leaked restricted vault path: %s", raw)
	}
	var preview domain.GraphPreviewResp
	if err := json.Unmarshal(raw, &preview); err != nil {
		t.Fatalf("preview decode: %v body=%s", err, raw)
	}
	if preview.RestrictedRefs == 0 || !preview.HoistBlockedByRestrictedRefs {
		t.Fatalf("preview did not report restricted hoist block: %+v", preview)
	}

	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/hoist", editor,
		hoistBody("/team/sub", "/team", "op-restricted-hoist", hoist))
	assertAPIError(t, status, http.StatusForbidden, "PERMISSION_DENIED", raw)
	if strings.Contains(string(raw), "/team/vault") {
		t.Fatalf("hoist rejection leaked restricted path: %s", raw)
	}
	ancestor := mustRawState(t, api, admin, "/team")
	if domain.HoistAppliedToState(ancestor, hoist, "/team/sub") {
		t.Fatalf("restricted-footprint hoist published ancestor anchor")
	}
	assertHoistLinkHost(t, api, admin, "/team/sub")
}

func previewSharedEntity(t *testing.T, api *testAPI, headers map[string]string) (domain.GraphPreviewResp, []byte) {
	t.Helper()
	status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", headers,
		map[string]any{"entity_id": "person:shared"})
	if status != http.StatusOK {
		t.Fatalf("preview status = %d body=%s, want 200", status, raw)
	}
	var preview domain.GraphPreviewResp
	if err := json.Unmarshal(raw, &preview); err != nil {
		t.Fatalf("preview decode: %v body=%s", err, raw)
	}
	return preview, raw
}

func TestSpaceAPI_PreviewDoesNotLeakFencedSiblingCount(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	adminP := adminPrincipal()
	createTestSpaces(t, api, admin, "/org", "/org/a", "/org/b")
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/org", "summary": "注册词表",
		"mutation": publicProjectionOntology("/org"),
	}, http.StatusOK)
	for _, path := range []string{"/org/a", "/org/b"} {
		mustApplyMutation(t, api, admin, map[string]any{
			"space_path": path, "summary": "共享实体证据",
			"mutation": domain.WriteMutation{
				Observations: []domain.Observation{{
					ID: "obs-shared-" + path, SpacePath: path, SourceID: "src-shared",
					SourceKind: domain.SourceDirectRecord, Excerpt: "共享实体证据", Author: adminP,
				}},
				Mentions: []domain.ScopedMention{
					{ID: "person:shared", ObsID: "obs-shared-" + path, EntityKind: "person", SurfaceText: "共享人"},
					{ID: "property:x", ObsID: "obs-shared-" + path, EntityKind: "property", SurfaceText: "属性X"},
				},
				Claims: []domain.Claim{{
					ID: "claim-shared-" + path, ObsID: "obs-shared-" + path, Predicate: "related",
					ArgMentionIDs: []string{"person:shared", "property:x"},
					Polarity:      domain.PolarityPositive, Author: adminP,
				}},
			},
		}, http.StatusOK)
	}
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after seeding shared entity: %v", err)
	}
	grantTestPermission(t, api, admin, "/", "user:bob", int(domain.PermRead))
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	before, _ := previewSharedEntity(t, api, bob)
	if before.RestrictedRefs != 0 || len(before.VisibleFootprints) < 2 {
		t.Fatalf("before fenced sibling preview = %+v", before)
	}
	createTestSpaces(t, api, admin, "/org/vault")
	setTestVaultFence(t, api, admin, "/org/vault", true)
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after vault fence: %v", err)
	}
	after, raw := previewSharedEntity(t, api, bob)
	if strings.Contains(string(raw), "/org/vault") {
		t.Fatalf("preview leaked empty fenced sibling path: %s", raw)
	}
	if after.RestrictedRefs != before.RestrictedRefs {
		t.Fatalf("restricted_refs changed from %d to %d", before.RestrictedRefs, after.RestrictedRefs)
	}
	if after.AffectedSiblingSpaces != before.AffectedSiblingSpaces ||
		after.Recommendation != before.Recommendation ||
		after.RecommendedLCA != before.RecommendedLCA {
		t.Fatalf("fenced sibling changed recommendation: before=%+v after=%+v", before, after)
	}
}

func TestSpaceAPI_PreviewPopulatedLedgerLatency(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	adminP := adminPrincipal()
	createTestSpaces(t, api, admin, "/bulk")
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/bulk", "summary": "注册词表",
		"mutation": domain.WriteMutation{Terms: []domain.TermDef{
			{Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: "/bulk", Version: 1},
			{
				Name: "linked", Kind: domain.TermPredicate,
				Roles:     []domain.RoleDef{{Name: "who", EntityKind: "person"}, {Name: "what", EntityKind: "string"}},
				Lifecycle: domain.LifecycleActive, OriginSpace: "/bulk", Version: 1,
			},
		}},
	}, http.StatusOK)
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/bulk", "summary": "目标实体",
		"mutation": domain.WriteMutation{
			Observations: []domain.Observation{{
				ID: "obs-target", SpacePath: "/bulk", SourceID: "src-target",
				SourceKind: domain.SourceDirectRecord, Excerpt: "目标实体证据", Author: adminP,
			}},
			Mentions: []domain.ScopedMention{{
				ID: "person:target", ObsID: "obs-target", EntityKind: "person", SurfaceText: "目标",
			}},
			Claims: []domain.Claim{{
				ID: "claim-target", ObsID: "obs-target", Predicate: "linked",
				ArgMentionIDs: []string{"person:target", "value"},
				Polarity:      domain.PolarityPositive, Author: adminP,
			}},
		},
	}, http.StatusOK)
	if err := api.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after target entity: %v", err)
	}
	baseline, _ := previewSharedEntityRaw(t, api, admin, "person:target")

	bulk := domain.WriteMutation{Observations: make([]domain.Observation, 0, 1600)}
	excerpt := strings.Repeat("x", 1700)
	for i := 0; i < 1600; i++ {
		bulk.Observations = append(bulk.Observations, domain.Observation{
			ID: fmt.Sprintf("obs-bulk-%04d", i), SpacePath: "/bulk", SourceID: fmt.Sprintf("src-bulk-%d", i),
			SourceKind: domain.SourceDirectRecord, Excerpt: excerpt, Author: adminP,
		})
	}
	mustApplyMutation(t, api, admin, map[string]any{
		"space_path": "/bulk", "summary": "累积历史观测", "mutation": bulk,
	}, http.StatusOK)
	if err := api.cluster.WaitOutboxDrained(10 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained after bulk: %v", err)
	}
	runtime.GC()
	for i := 0; i < 2; i++ {
		previewSharedEntityRaw(t, api, admin, "person:target")
	}
	durations := make([]time.Duration, 0, 7)
	var last domain.GraphPreviewResp
	for i := 0; i < 7; i++ {
		start := time.Now()
		preview, _ := previewSharedEntityRaw(t, api, admin, "person:target")
		durations = append(durations, time.Since(start))
		last = preview
	}
	slices.Sort(durations)
	median := durations[len(durations)/2]
	if median >= 5*time.Millisecond {
		t.Fatalf("populated-ledger preview median = %v, want <5ms (durations=%v)", median, durations)
	}
	if last.RootEntityID != "person:target" || !reflect.DeepEqual(last.Nodes, baseline.Nodes) || !reflect.DeepEqual(last.Edges, baseline.Edges) {
		t.Fatalf("compact preview diverged from baseline: baseline=%+v after=%+v", baseline, last)
	}
}

func previewSharedEntityRaw(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	entityID string,
) (domain.GraphPreviewResp, []byte) {
	t.Helper()
	status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", headers,
		map[string]any{"entity_id": entityID})
	if status != http.StatusOK {
		t.Fatalf("preview %s status = %d body=%s, want 200", entityID, status, raw)
	}
	var preview domain.GraphPreviewResp
	if err := json.Unmarshal(raw, &preview); err != nil {
		t.Fatalf("preview decode: %v body=%s", err, raw)
	}
	return preview, raw
}
