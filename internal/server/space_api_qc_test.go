package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/server"
)

type qcInvokerFunc struct {
	fn func(context.Context, string, string, string, []byte) ([]byte, error)
}

func (f qcInvokerFunc) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	return f.fn(ctx, actorType, actorID, method, payload)
}

func newQCAPI(
	t *testing.T,
	wrap func(*actorhost.MemCluster, relay.ActorInvoker) relay.ActorInvoker,
) *testAPI {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	invoker := cluster.Invoker()
	if wrap != nil {
		invoker = wrap(cluster, invoker)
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

func sp023SeedReceipt(
	t *testing.T,
	api *testAPI,
	spacePath string,
	receipt domain.JudgmentReceipt,
) {
	t.Helper()
	sm := api.cluster.SpaceStateManager(spacePath)
	env := actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]{}
	if err := sm.Get(context.Background(), actorrt.KeyActorEnvelope, &env); err != nil {
		t.Fatalf("load actor envelope for %s: %v", spacePath, err)
	}
	if env.Domain.State.Receipts == nil {
		env.Domain.State.Receipts = map[string]domain.JudgmentReceipt{}
	}
	env.Domain.State.Receipts[receipt.ID] = receipt
	if err := sm.Set(context.Background(), actorrt.KeyActorEnvelope, env); err != nil {
		t.Fatalf("stage receipt in %s: %v", spacePath, err)
	}
	if err := sm.Save(context.Background()); err != nil {
		t.Fatalf("commit receipt in %s: %v", spacePath, err)
	}
	var verify actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
	if err := sm.Get(context.Background(), actorrt.KeyActorEnvelope, &verify); err != nil {
		t.Fatalf("reload actor envelope for %s: %v", spacePath, err)
	}
	if _, ok := verify.Domain.State.Receipts[receipt.ID]; !ok {
		t.Fatalf("receipt %s lost after Save in %s", receipt.ID, spacePath)
	}
}

func waitQCSignal[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(8 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func assertQCCoordinationFree(t *testing.T, api *testAPI) {
	t.Helper()
	begin, err := api.cluster.Catalog().BeginCoordination(context.Background(), catalog.BeginCoordReq{
		OpID: "op-qc-free-check", Actor: sp023AdminPrincipal(), SpacePath: "/org",
	})
	if err != nil || !begin.Started {
		t.Fatalf("coordination remained occupied: begin=%+v err=%v", begin, err)
	}
	_, _ = api.cluster.Catalog().FinishCoordination(context.Background(),
		catalog.FinishCoordReq{OpID: "op-qc-free-check", Abort: true})
}

func qcHoistBody(opID string) map[string]any {
	return map[string]any{
		"child_space_path": "/org/team", "ancestor_space_path": "/org", "op_id": opID,
		"hoist": domain.HoistEntityReq{
			CanonicalEntityID: "person:zhang", GlobalAnchorID: "anchor:client_zhang",
			SelectedClaimIDs: []string{"claim-team-1"}, Summary: "公开事实上提",
		},
	}
}

type qcHoistWorld struct {
	admin  map[string]string
	agent  map[string]string
	linkID string
}

func seedQCHoistWorld(t *testing.T, api *testAPI, ancestorMode domain.AgentMode) qcHoistWorld {
	t.Helper()
	admin := adminHeaders()
	adminP := sp023AdminPrincipal()
	sp023CreateSpace(t, api, admin, "/org", ancestorMode)
	sp023CreateSpace(t, api, admin, "/org/team", domain.AgentModeAutopilot)
	sp023CreateSpace(t, api, admin, "/portal", domain.AgentModeAutopilot)
	for _, path := range []string{"/org", "/org/team"} {
		sp023PostMutation(t, api, admin, sp023MutationBody(path, "register ontology",
			sp023OntologyWrite(path)), http.StatusOK)
	}
	childSeed := sp023SeedObservationAndMention("/org/team", "team_zhang", "person:zhang",
		adminP, "claim-team-1", "public_note", []string{"person:zhang", "safe"})
	sp023PostMutation(t, api, admin, sp023MutationBody("/org/team", "seed child entity", childSeed), http.StatusOK)
	link := domain.SymlinkDef{
		LinkID: "link-portal", ViaSpacePath: "/portal", HostSpacePath: "/org/team",
		EntityID: "person:zhang", Mode: domain.SymlinkRW,
		AllowedPredicates: []string{"public_note"}, Epoch: 1,
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, link, http.StatusCreated)
	agent := sp023SetupAgent(t, api, admin, "qc-hoist-agent")
	return qcHoistWorld{admin: admin, agent: agent, linkID: "link-portal"}
}

func sendCancelableHoist(
	api *testAPI,
	headers map[string]string,
	body map[string]any,
	ctx context.Context,
) <-chan error {
	errCh := make(chan error, 1)
	payload, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		api.server.URL+"/api/v1/spaces/hoist", bytes.NewReader(payload))
	if err != nil {
		errCh <- err
		close(errCh)
		return errCh
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	go func() {
		defer close(errCh)
		resp, doErr := api.client.Do(req)
		if resp != nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		errCh <- doErr
	}()
	return errCh
}

func TestSpaceAPI_QC001_ReviewedRWProjectionRefreshesAfterApproval(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	adminP := sp023AdminPrincipal()
	sp023CreateSpace(t, api, admin, "/host", domain.AgentModeReviewRequired)
	sp023CreateSpace(t, api, admin, "/via", domain.AgentModeAutopilot)
	for _, path := range []string{"/host", "/via"} {
		sp023PostMutation(t, api, admin, sp023MutationBody(path, "register ontology",
			sp023OntologyWrite(path)), http.StatusOK)
	}
	hostSeed := sp023SeedObservationAndMention("/host", "host_zhang", "person:zhang",
		adminP, "claim_host_public", "public_note", []string{"person:zhang", "safe"})
	sp023PostMutation(t, api, admin, sp023MutationBody("/host", "seed host", hostSeed), http.StatusOK)
	link := domain.SymlinkDef{
		LinkID: "link-review", ViaSpacePath: "/via", HostSpacePath: "/host",
		EntityID: "person:zhang", Mode: domain.SymlinkRW,
		AllowedPredicates: []string{"public_note"}, Epoch: 1,
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, link, http.StatusCreated)
	agent := sp023SetupAgent(t, api, admin, "review-proj-1")
	agentP := sp023AgentPrincipal("review-proj-1")
	mutation := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs_agent_via", SpacePath: "/via", SourceID: "src-agent",
			SourceKind: domain.SourceDirectRecord, Excerpt: "agent via", Author: agentP,
		}},
		Claims: []domain.Claim{{
			ID: "claim_agent_via", ObsID: "obs_agent_via", Predicate: "public_note",
			ArgMentionIDs: []string{"person:zhang", "reviewed"},
			Polarity:      domain.PolarityPositive, Author: agentP,
		}},
	}
	body := map[string]any{
		"space_path": "/via", "via_symlink_link_id": "link-review",
		"expected_symlink_epoch": 1, "summary": "agent write via RW", "mutation": mutation,
	}
	queued := sp023PostMutation(t, api, agent, body, http.StatusAccepted)
	if queued.Result.Outcome != domain.OutcomeQueuedForReview || queued.Result.Pending == nil {
		t.Fatalf("queued write-through = %+v", queued.Result)
	}
	if queued.Result.Pending.NotifyViaSpace != "/via" ||
		queued.Result.Pending.NotifyLinkID != "link-review" {
		t.Fatalf("pending notification context = %+v", queued.Result.Pending)
	}
	pendingID := queued.Result.Pending.ID
	status, raw := api.do(t, http.MethodPost,
		"/api/v1/spaces/pending/"+pendingID+"/review", admin,
		map[string]any{"space_path": "/host", "approve": true, "comment": "approved via link"})
	if status != http.StatusOK {
		t.Fatalf("review approval status = %d body=%s", status, raw)
	}
	if err := api.cluster.WaitOutboxDrained(10 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
	hostSnap := sp023EvalSnapshot(t, api, admin, "/host")
	if got := domain.QueryFactStatus(hostSnap, "public_note", "person:zhang", "reviewed").Status; got != domain.StatusSupported {
		t.Fatalf("host reviewed public_note = %s, want SUPPORTED", got)
	}
	viaSnap := sp023EvalSnapshot(t, api, admin, "/via")
	if got := domain.QueryFactStatus(viaSnap, "public_note", "person:zhang", "reviewed").Status; got != domain.StatusSupported {
		t.Fatalf("via mounted reviewed public_note = %s, want SUPPORTED", got)
	}
}

func TestSpaceAPI_QC002_WriteThroughLeaseFencesCatalogUnlink(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	var intercepted atomic.Bool
	var unlinkResp catalog.CatalogCommandResp
	var unlinkErr error
	api := newQCAPI(t, func(_ *actorhost.MemCluster, inner relay.ActorInvoker) relay.ActorInvoker {
		return qcInvokerFunc{fn: func(
			ctx context.Context,
			actorType, actorID, method string,
			payload []byte,
		) ([]byte, error) {
			if armed.Load() && actorType == "SpaceActor" && method == "ApplyMutation" &&
				intercepted.CompareAndSwap(false, true) {
				var probe struct {
					SpacePath string `json:"space_path"`
				}
				_ = json.Unmarshal(payload, &probe)
				if probe.SpacePath == "/host" {
					cmdPayload, _ := json.Marshal(catalog.CatalogCommandReq{
						Kind: catalog.CmdUnlinkSymlink, Actor: sp023AdminPrincipal(),
						SpacePath: "/via", ViaSpacePath: "/via", LinkID: "link-fence",
					})
					raw, err := inner.InvokeActor(ctx, "SpaceCatalogActor", "global",
						"ApplyCatalogCommand", cmdPayload)
					unlinkErr = err
					if err == nil {
						_ = json.Unmarshal(raw, &unlinkResp)
					}
				}
			}
			return inner.InvokeActor(ctx, actorType, actorID, method, payload)
		}}
	})
	admin := adminHeaders()
	adminP := sp023AdminPrincipal()
	sp023CreateSpace(t, api, admin, "/host", domain.AgentModeAutopilot)
	sp023CreateSpace(t, api, admin, "/via", domain.AgentModeAutopilot)
	for _, path := range []string{"/host", "/via"} {
		sp023PostMutation(t, api, admin, sp023MutationBody(path, "register ontology",
			sp023OntologyWrite(path)), http.StatusOK)
	}
	seed := sp023SeedObservationAndMention("/host", "host_fence", "person:zhang",
		adminP, "claim_host_fence", "public_note", []string{"person:zhang", "safe"})
	sp023PostMutation(t, api, admin, sp023MutationBody("/host", "seed host", seed), http.StatusOK)
	link := domain.SymlinkDef{
		LinkID: "link-fence", ViaSpacePath: "/via", HostSpacePath: "/host",
		EntityID: "person:zhang", Mode: domain.SymlinkRW,
		AllowedPredicates: []string{"public_note"}, Epoch: 1,
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, link, http.StatusCreated)
	writeMut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs_fence_agent", SpacePath: "/via", SourceID: "src-fence",
			SourceKind: domain.SourceDirectRecord, Excerpt: "fence write", Author: adminP,
		}},
		Claims: []domain.Claim{{
			ID: "claim_fence_agent", ObsID: "obs_fence_agent", Predicate: "public_note",
			ArgMentionIDs: []string{"person:zhang", "fenced"}, Polarity: domain.PolarityPositive, Author: adminP,
		}},
	}
	body := map[string]any{
		"space_path": "/via", "via_symlink_link_id": "link-fence",
		"expected_symlink_epoch": 1, "summary": "write under lease", "mutation": writeMut,
	}
	armed.Store(true)
	resp := sp023PostMutation(t, api, admin, body, http.StatusOK)
	armed.Store(false)
	if !intercepted.Load() {
		t.Fatalf("write-through host ApplyMutation was not intercepted")
	}
	if unlinkErr != nil {
		t.Fatalf("catalog unlink probe error: %v", unlinkErr)
	}
	if unlinkResp.Accepted || unlinkResp.ErrorCode != "COORDINATION_BUSY" {
		t.Fatalf("unlink during write-through = %+v, want COORDINATION_BUSY rejection", unlinkResp)
	}
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("write-through resp = %+v", resp)
	}
	if err := api.cluster.WaitOutboxDrained(10 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
	catEnv, _ := fetchCatalog(t, api, admin)
	gotLink, ok := catEnv.Catalog.Symlinks["link-fence"]
	if !ok || !gotLink.Active || gotLink.Epoch != 1 {
		t.Fatalf("link changed during fenced write-through: %+v ok=%v", gotLink, ok)
	}
	hostSnap := sp023EvalSnapshot(t, api, admin, "/host")
	if got := domain.QueryFactStatus(hostSnap, "public_note", "person:zhang", "fenced").Status; got != domain.StatusSupported {
		t.Fatalf("host fenced write fact = %s, want SUPPORTED", got)
	}
}

func TestSpaceAPI_QC003_QueuedHoistRedirectsOnApproval(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	world := seedQCHoistWorld(t, api, domain.AgentModeReviewRequired)
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/hoist", world.agent, qcHoistBody("op-qhoist-1"))
	if status != http.StatusAccepted {
		t.Fatalf("queued hoist status = %d body=%s, want 202", status, raw)
	}
	var hoistResp space.ApplyMutationResp
	if err := json.Unmarshal(raw, &hoistResp); err != nil {
		t.Fatalf("decode queued hoist: %v body=%s", err, raw)
	}
	pending := hoistResp.Result.Pending
	if hoistResp.Result.Outcome != domain.OutcomeQueuedForReview || pending == nil {
		t.Fatalf("queued hoist resp = %+v", hoistResp.Result)
	}
	if pending.FromSpace != "/org/team" || pending.Hoist == nil ||
		pending.Hoist.FromSpace != "/org/team" || pending.Hoist.AnchorID != "anchor:client_zhang" {
		t.Fatalf("queued hoist lost origin metadata: %+v hoist=%+v", pending, pending.Hoist)
	}
	stored := sp023Query(t, api, world.admin, map[string]any{"space_path": "/org", "kind": "RAW_STATE"})
	foundStored := false
	for _, p := range stored.State.PendingQueue {
		if p.ID == pending.ID {
			foundStored = p.FromSpace == "/org/team" && p.Hoist != nil && p.Hoist.FromSpace == "/org/team"
		}
	}
	if !foundStored {
		t.Fatalf("stored pending hoist metadata missing: %+v", stored.State.PendingQueue)
	}
	catEnv, _ := fetchCatalog(t, api, world.admin)
	beforeLink := catEnv.Catalog.Symlinks[world.linkID]
	if beforeLink.HostSpacePath != "/org/team" || beforeLink.Epoch != 1 {
		t.Fatalf("link changed before approval: %+v", beforeLink)
	}
	status, raw = api.do(t, http.MethodPost,
		"/api/v1/spaces/pending/"+pending.ID+"/review", world.admin,
		map[string]any{"space_path": "/org", "approve": true, "comment": "批准上提"})
	if status != http.StatusOK {
		t.Fatalf("approve queued hoist status = %d body=%s", status, raw)
	}
	if err := api.cluster.WaitOutboxDrained(10 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
	catEnv, _ = fetchCatalog(t, api, world.admin)
	afterLink := catEnv.Catalog.Symlinks[world.linkID]
	if !afterLink.Active || afterLink.HostSpacePath != "/org" ||
		afterLink.EntityID != "anchor:client_zhang" || afterLink.Epoch != 2 {
		t.Fatalf("approved hoist link = %+v, want /org anchor:client_zhang epoch 2", afterLink)
	}
	ancestorSnap := sp023EvalSnapshot(t, api, world.admin, "/org")
	if got := domain.QueryFactStatus(ancestorSnap, "public_note", "anchor:client_zhang", "safe").Status; got != domain.StatusSupported {
		t.Fatalf("approved ancestor hoist fact = %s, want SUPPORTED", got)
	}
}

func TestSpaceAPI_QC003_RejectedHoistLeavesLinkUnchanged(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	world := seedQCHoistWorld(t, api, domain.AgentModeReviewRequired)
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/hoist", world.agent, qcHoistBody("op-qhoist-reject"))
	if status != http.StatusAccepted {
		t.Fatalf("queued hoist status = %d body=%s, want 202", status, raw)
	}
	var hoistResp space.ApplyMutationResp
	if err := json.Unmarshal(raw, &hoistResp); err != nil || hoistResp.Result.Pending == nil {
		t.Fatalf("queued hoist decode err=%v resp=%+v body=%s", err, hoistResp, raw)
	}
	status, raw = api.do(t, http.MethodPost,
		"/api/v1/spaces/pending/"+hoistResp.Result.Pending.ID+"/review", world.admin,
		map[string]any{"space_path": "/org", "approve": false, "comment": "证据不足"})
	if status != http.StatusOK {
		t.Fatalf("reject queued hoist status = %d body=%s", status, raw)
	}
	catEnv, _ := fetchCatalog(t, api, world.admin)
	link := catEnv.Catalog.Symlinks[world.linkID]
	if !link.Active || link.HostSpacePath != "/org/team" ||
		link.EntityID != "person:zhang" || link.Epoch != 1 {
		t.Fatalf("rejected hoist mutated link: %+v", link)
	}
	ancestorSnap := sp023EvalSnapshot(t, api, world.admin, "/org")
	if got := domain.QueryFactStatus(ancestorSnap, "public_note", "anchor:client_zhang", "safe").Status; got == domain.StatusSupported {
		t.Fatalf("rejected hoist still published ancestor anchor: %s", got)
	}
}

func TestSpaceAPI_QC004_CanceledHoistCleansUpAndCompletesRedirect(t *testing.T) {
	t.Parallel()
	t.Run("cancel after begin coordination", func(t *testing.T) {
		t.Parallel()
		var cancelReq context.CancelFunc
		var canceled atomic.Bool
		var signalOnce sync.Once
		redirected := make(chan struct{})
		api := newQCAPI(t, func(_ *actorhost.MemCluster, inner relay.ActorInvoker) relay.ActorInvoker {
			return qcInvokerFunc{fn: func(
				ctx context.Context,
				actorType, actorID, method string,
				payload []byte,
			) ([]byte, error) {
				raw, err := inner.InvokeActor(ctx, actorType, actorID, method, payload)
				if err == nil && actorType == "SpaceCatalogActor" &&
					method == "BeginCoordination" &&
					strings.Contains(string(payload), "op-cancel-begin") &&
					canceled.CompareAndSwap(false, true) {
					cancelReq()
				}
				if err == nil && actorType == "SpaceCatalogActor" && method == "FinishCoordination" {
					var probe struct {
						Abort bool `json:"abort"`
					}
					_ = json.Unmarshal(payload, &probe)
					if !probe.Abort {
						signalOnce.Do(func() { close(redirected) })
					}
				}
				return raw, err
			}}
		})
		world := seedQCHoistWorld(t, api, domain.AgentModeAutopilot)
		reqCtx, cancel := context.WithCancel(context.Background())
		cancelReq = cancel
		defer cancel()
		errCh := sendCancelableHoist(api, world.admin, qcHoistBody("op-cancel-begin"), reqCtx)
		waitQCSignal(t, redirected, "hoist redirect after canceled request")
		waitQCSignal(t, errCh, "canceled HTTP request return")
		catEnv, _ := fetchCatalog(t, api, world.admin)
		link := catEnv.Catalog.Symlinks[world.linkID]
		if !link.Active || link.HostSpacePath != "/org" || link.Epoch != 2 {
			t.Fatalf("link after canceled hoist = %+v, want redirected /org epoch 2", link)
		}
		assertQCCoordinationFree(t, api)
	})
	t.Run("cancel after ancestor commit loses reply", func(t *testing.T) {
		t.Parallel()
		var cancelReq context.CancelFunc
		var armed atomic.Bool
		var signalOnce sync.Once
		redirected := make(chan struct{})
		api := newQCAPI(t, func(_ *actorhost.MemCluster, inner relay.ActorInvoker) relay.ActorInvoker {
			return qcInvokerFunc{fn: func(
				ctx context.Context,
				actorType, actorID, method string,
				payload []byte,
			) ([]byte, error) {
				if armed.Load() && actorType == "SpaceActor" && method == "ApplyMutation" {
					var probe struct {
						SpacePath string `json:"space_path"`
					}
					_ = json.Unmarshal(payload, &probe)
					if probe.SpacePath == "/org" {
						raw, err := inner.InvokeActor(ctx, actorType, actorID, method, payload)
						if err == nil {
							cancelReq()
							return nil, errors.New("injected lost reply after commit")
						}
						return raw, err
					}
				}
				raw, err := inner.InvokeActor(ctx, actorType, actorID, method, payload)
				if err == nil && actorType == "SpaceCatalogActor" && method == "FinishCoordination" {
					var probe struct {
						Abort bool `json:"abort"`
					}
					_ = json.Unmarshal(payload, &probe)
					if !probe.Abort {
						signalOnce.Do(func() { close(redirected) })
					}
				}
				return raw, err
			}}
		})
		world := seedQCHoistWorld(t, api, domain.AgentModeAutopilot)
		reqCtx, cancel := context.WithCancel(context.Background())
		cancelReq = cancel
		defer cancel()
		armed.Store(true)
		errCh := sendCancelableHoist(api, world.admin, qcHoistBody("op-cancel-commit"), reqCtx)
		waitQCSignal(t, redirected, "hoist redirect after committed outcome recovery")
		waitQCSignal(t, errCh, "canceled HTTP request return")
		armed.Store(false)
		catEnv, _ := fetchCatalog(t, api, world.admin)
		link := catEnv.Catalog.Symlinks[world.linkID]
		if !link.Active || link.HostSpacePath != "/org" || link.Epoch != 2 {
			t.Fatalf("link after lost reply hoist = %+v, want redirected /org epoch 2", link)
		}
		ancestorSnap := sp023EvalSnapshot(t, api, world.admin, "/org")
		if got := domain.QueryFactStatus(ancestorSnap, "public_note", "anchor:client_zhang", "safe").Status; got != domain.StatusSupported {
			t.Fatalf("recovered ancestor fact = %s, want SUPPORTED", got)
		}
		assertQCCoordinationFree(t, api)
	})
}

func TestSpaceAPI_QC005_PreviewHidesUnreadableUnrelatedSiblings(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	adminP := sp023AdminPrincipal()
	for _, path := range []string{"/branch", "/branch/a", "/branch/b", "/branch/c"} {
		sp023CreateSpace(t, api, admin, path, domain.AgentModeAutopilot)
	}
	for _, path := range []string{"/branch/a", "/branch/b"} {
		sp023PostMutation(t, api, admin, sp023MutationBody(path, "register ontology",
			sp023OntologyWrite(path)), http.StatusOK)
		seed := sp023SeedObservationAndMention(path, "shared_"+path, "person:shared",
			adminP, "claim_shared_"+path, "public_note", []string{"person:shared", "safe"})
		sp023PostMutation(t, api, admin, sp023MutationBody(path, "seed shared", seed), http.StatusOK)
	}
	if err := api.cluster.WaitOutboxDrained(10 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
	grantTestPermission(t, api, admin, "/branch", "user:reader", int(domain.PermRead))
	reader := headersFor(protocol.PrincipalUser, "user:reader")
	before := qcPreview(t, api, reader, "person:shared")
	if before.AffectedSiblingSpaces != 1 || before.RestrictedRefs != 0 {
		t.Fatalf("preview before fenced space = %+v, want affected=1 restricted=0", before)
	}
	sp023CreateSpace(t, api, admin, "/branch/secret", domain.AgentModeAutopilot)
	setTestVaultFence(t, api, admin, "/branch/secret", true)
	after := qcPreview(t, api, reader, "person:shared")
	if after.AffectedSiblingSpaces != 1 || after.RestrictedRefs != 0 {
		t.Fatalf("preview after unrelated fenced space = %+v, want affected=1 restricted=0", after)
	}
}

func qcPreview(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	entityID string,
) domain.GraphPreviewResp {
	t.Helper()
	status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", headers,
		map[string]any{"entity_id": entityID})
	if status != http.StatusOK {
		t.Fatalf("preview status = %d body=%s", status, raw)
	}
	var resp domain.GraphPreviewResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode preview: %v body=%s", err, raw)
	}
	return resp
}

func TestSpaceAPI_QC006_HoistRejectsRestrictedFootprint(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	adminP := sp023AdminPrincipal()
	for _, path := range []string{"/org", "/org/team", "/fenced"} {
		sp023CreateSpace(t, api, admin, path, domain.AgentModeAutopilot)
		sp023PostMutation(t, api, admin, sp023MutationBody(path, "register ontology",
			sp023OntologyWrite(path)), http.StatusOK)
	}
	childSeed := sp023SeedObservationAndMention("/org/team", "team_zhang", "person:zhang",
		adminP, "claim-team-1", "public_note", []string{"person:zhang", "safe"})
	sp023PostMutation(t, api, admin, sp023MutationBody("/org/team", "seed child entity", childSeed), http.StatusOK)
	fencedSeed := sp023SeedObservationAndMention("/fenced", "fenced_zhang", "person:zhang",
		adminP, "claim_fenced", "public_note", []string{"person:zhang", "secret"})
	sp023PostMutation(t, api, admin, sp023MutationBody("/fenced", "seed fenced entity", fencedSeed), http.StatusOK)
	setTestVaultFence(t, api, admin, "/fenced", true)
	if err := api.cluster.WaitOutboxDrained(10 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
	grantTestPermission(t, api, admin, "/", "user:alice", int(domain.PermAll))
	alice := headersFor(protocol.PrincipalUser, "user:alice")
	preview := qcPreview(t, api, alice, "person:zhang")
	if !preview.HoistBlockedByRestrictedRefs || preview.RestrictedRefs != 1 {
		t.Fatalf("restricted preview = %+v, want blocked with restricted_refs=1", preview)
	}
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/hoist", alice, qcHoistBody("op-restricted"))
	assertAPIError(t, status, http.StatusForbidden, "PERMISSION_DENIED", raw)
	if strings.Contains(string(raw), "fenced") {
		t.Fatalf("restricted hoist denial disclosed fenced space: %s", raw)
	}
	ancestorSnap := sp023EvalSnapshot(t, api, admin, "/org")
	if got := domain.QueryFactStatus(ancestorSnap, "public_note", "anchor:client_zhang", "safe").Status; got == domain.StatusSupported {
		t.Fatalf("restricted hoist committed ancestor anchor: %s", got)
	}
}

func TestSpaceAPI_QC007_WriteThroughPrecheckHidesFencedLinkState(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	adminP := sp023AdminPrincipal()
	sp023CreateSpace(t, api, admin, "/host", domain.AgentModeAutopilot)
	sp023CreateSpace(t, api, admin, "/via", domain.AgentModeAutopilot)
	sp023CreateSpace(t, api, admin, "/via2", domain.AgentModeAutopilot)
	for _, path := range []string{"/host", "/via"} {
		sp023PostMutation(t, api, admin, sp023MutationBody(path, "register ontology",
			sp023OntologyWrite(path)), http.StatusOK)
	}
	link := domain.SymlinkDef{
		LinkID: "link-visibility", ViaSpacePath: "/via", HostSpacePath: "/host",
		EntityID: "person:zhang", Mode: domain.SymlinkRO,
		AllowedPredicates: []string{"public_note"}, Epoch: 1,
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, link, http.StatusCreated)
	staleLink := domain.SymlinkDef{
		LinkID: "link-stale", ViaSpacePath: "/via2", HostSpacePath: "/host",
		EntityID: "person:zhang", Mode: domain.SymlinkRW,
		AllowedPredicates: []string{"public_note"}, Epoch: 1,
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, staleLink, http.StatusCreated)
	mutation := domain.WriteMutation{Observations: []domain.Observation{{
		ID: "obs_probe", SpacePath: "/via", SourceID: "src-probe",
		SourceKind: domain.SourceDirectRecord, Excerpt: "probe", Author: adminP,
	}}}
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	body := map[string]any{
		"space_path": "/via", "via_symlink_link_id": "link-visibility",
		"expected_symlink_epoch": 1, "summary": "unauthorized cached link", "mutation": mutation,
	}
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/mutations", bob, body)
	assertAPIError(t, status, http.StatusForbidden, "PERMISSION_DENIED", raw)
	missing := map[string]any{
		"space_path": "/via", "via_symlink_link_id": "link-does-not-exist",
		"expected_symlink_epoch": 1, "summary": "missing cached link", "mutation": mutation,
	}
	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/mutations", bob, missing)
	assertAPIError(t, status, http.StatusForbidden, "PERMISSION_DENIED", raw)
	grantTestPermission(t, api, admin, "/via", "user:bob", int(domain.PermRead))
	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/mutations", bob, body)
	assertAPIError(t, status, http.StatusForbidden, "PERMISSION_DENIED", raw)

	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/mutations", admin, body)
	assertAPIError(t, status, http.StatusForbidden, "SYMLINK_READ_ONLY", raw)
	stale := map[string]any{
		"space_path": "/via2", "via_symlink_link_id": "link-stale",
		"expected_symlink_epoch": 99, "summary": "authorized stale", "mutation": mutation,
	}
	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/mutations", admin, stale)
	assertAPIError(t, status, http.StatusConflict, "STALE_EPOCH", raw)
}

func TestSpaceAPI_QC008_QueryClientErrorsSurviveDaprErrorWrapping(t *testing.T) {
	t.Parallel()
	api := newQCAPI(t, func(_ *actorhost.MemCluster, inner relay.ActorInvoker) relay.ActorInvoker {
		return qcInvokerFunc{fn: func(
			ctx context.Context,
			actorType, actorID, method string,
			payload []byte,
		) ([]byte, error) {
			raw, err := inner.InvokeActor(ctx, actorType, actorID, method, payload)
			if err != nil {
				return nil, errors.New("actor invocation failed over dapr")
			}
			return raw, nil
		}}
	})
	admin := adminHeaders()
	sp023CreateSpace(t, api, admin, "/case", domain.AgentModeAutopilot)
	sp023PostMutation(t, api, admin, sp023MutationBody("/case", "register ontology",
		sp023OntologyWrite("/case")), http.StatusOK)
	seed := sp023SeedObservationAndMention("/case", "seed", "m:seed",
		sp023AdminPrincipal(), "claim_seed", "flagged", []string{"m:seed"})
	sp023PostMutation(t, api, admin, sp023MutationBody("/case", "seed", seed), http.StatusOK)
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/query", admin,
		map[string]any{"space_path": "/case", "kind": "REVISION_DIFF", "to_rev_id": 999})
	assertAPIError(t, status, http.StatusNotFound, "REVISION_NOT_FOUND", raw)
	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces/query", admin,
		map[string]any{"space_path": "/case", "kind": "REPLAY_RULE"})
	assertAPIError(t, status, http.StatusBadRequest, "INVALID_MANGLE_RULE", raw)
}

func TestSpaceAPI_QC010_WhitespaceOpIDRejectedBeforeCoordination(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	world := seedQCHoistWorld(t, api, domain.AgentModeAutopilot)
	body := qcHoistBody("   ")
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/hoist", world.admin, body)
	assertAPIError(t, status, http.StatusBadRequest, "INVALID_INPUT", raw)
	assertQCCoordinationFree(t, api)
}
