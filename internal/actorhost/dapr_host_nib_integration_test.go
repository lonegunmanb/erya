//go:build integration

package actorhost

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/sofa/nib/actor/depgate"
	regtypes "github.com/lonegunmanb/sofa/nib/actor/registry"
	tasktypes "github.com/lonegunmanb/sofa/nib/actor/task"
	"github.com/lonegunmanb/sofa/nib/model"
	nibprotocol "github.com/lonegunmanb/sofa/nib/protocol"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	eryaprotocol "github.com/lonegunmanb/erya/internal/protocol"
)

// TestDaprActorHostNibIntegration_RealSidecarMergeAndRestart is the Slice 109
// real-daprd smoke: it starts the actual enabled host, discovers all six actor
// types and both nib relay subscriptions, exercises cold nib activations inside
// the 5s fast RPC budget with no DAPR_GRPC default endpoint, concurrently writes
// SpaceActor and TaskActor state under the same transport ID, and verifies both
// values survive a restart on the same state directory and AppID.
func TestDaprActorHostNibIntegration_RealSidecarMergeAndRestart(t *testing.T) {
	unsetDaprDefaultGRPCEnv(t)
	if conn, err := net.DialTimeout("tcp", "127.0.0.1:50001", 100*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Skip("default Dapr gRPC endpoint 127.0.0.1:50001 is occupied; cannot prove default-dial avoidance")
	}

	stateDir := t.TempDir()
	first := startEmbeddedNibIntegrationHost(t, stateDir)
	firstStopped := false
	t.Cleanup(func() {
		if !firstStopped {
			stopEmbeddedNibIntegrationHost(t, first)
		}
	})

	entities, subscriptions := discoverEmbeddedNibCallback(t, first)
	wantEntities := []string{
		"SpaceCatalogActor", "SpaceActor", "EventJournalActor",
		"TaskActor", "ProcessRegistryActor", "DependencyGateActor",
	}
	if len(entities) != len(wantEntities) {
		t.Fatalf("enabled host entities = %v, want exactly %v", entities, wantEntities)
	}
	for _, want := range wantEntities {
		if !slices.Contains(entities, want) {
			t.Fatalf("enabled host entities missing %q: %v", want, entities)
		}
	}
	subscribed := map[string]bool{}
	for _, sub := range subscriptions {
		if sub.PubsubName == "sofa-pubsub" {
			subscribed[sub.Topic] = true
		}
	}
	for _, topic := range []string{nibprotocol.TopicActorBus, nibprotocol.TopicActorWake} {
		if !subscribed[topic] {
			t.Fatalf("enabled host missing nib subscription %q: %+v", topic, subscriptions)
		}
	}

	// Cold activation of nib actors through the real sidecar must fit inside
	// the normal 5s fast RPC budget with the SDK default endpoint absent.
	coldCtx, coldCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer coldCancel()
	gatePayload := depgate.RegisterBatchReq{
		Namespace:    "ns-nib-it",
		Tasks:        []depgate.BatchTaskNode{{TaskID: "task-1", Generation: 1}},
		RegisteredAt: time.Now().UTC(),
	}
	start := time.Now()
	var gateResp depgate.RegisterBatchResp
	invokeEmbeddedNibActor(t, coldCtx, first, "DependencyGateActor", "ns-nib-it", "RegisterBatch", gatePayload, &gateResp)
	if !gateResp.Accepted {
		t.Fatalf("cold DependencyGateActor RegisterBatch rejected: %+v", gateResp)
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("cold DependencyGateActor activation took %s, want within the 5s fast RPC budget", elapsed)
	}
	var listResp regtypes.ListProcessesResp
	invokeEmbeddedNibActor(t, coldCtx, first, "ProcessRegistryActor", "registry-it", "ListProcesses", regtypes.ListProcessesReq{}, &listResp)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	admin := eryaprotocol.CallerPrincipal{Kind: eryaprotocol.PrincipalUser, IdentityID: "user:admin"}
	mode := domain.AgentModeAutopilot
	var createResp catalog.CatalogCommandResp
	invokeEmbeddedNibActor(t, ctx, first, "SpaceCatalogActor", "global", "ApplyCatalogCommand", catalog.CatalogCommandReq{
		Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: "/nib-it", ExplicitMode: &mode,
	}, &createResp)
	if !createResp.Accepted {
		t.Fatalf("create /nib-it rejected: %+v", createResp)
	}
	var snapshot catalog.GetCatalogResp
	invokeEmbeddedNibActor(t, ctx, first, "SpaceCatalogActor", "global", "GetCatalogSnapshot", catalog.GetCatalogReq{}, &snapshot)

	const sharedTransportID = "/nib-it"
	owner := model.OwnerRef{Namespace: "ns-nib-it", Kind: "task", ID: "owner-1"}
	spec := model.TaskSpec{
		TaskID: model.TaskID(owner, 1), Owner: owner, Executor: "integration-executor", Generation: 1,
	}
	now := time.Now().UTC()
	submitReq := tasktypes.SubmitTaskReq{Spec: spec, IssuedAt: now, SubmitDeadline: now.Add(time.Minute)}
	mutationReq := space.ApplyMutationReq{
		SpacePath: "/nib-it", Catalog: snapshot.Catalog, Principal: admin, Summary: "nib integration",
		Mutation: domain.WriteMutation{Observations: []domain.Observation{{
			ID: "obs-nib-it", SpacePath: "/nib-it", SourceID: "src-nib-it",
			SourceKind: domain.SourceDirectRecord, Excerpt: "nib-it-excerpt", Author: admin,
		}}},
	}
	submitPayload := mustJSON(t, submitReq)
	mutationPayload := mustJSON(t, mutationReq)
	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	var submitResp tasktypes.SubmitTaskResp
	var mutationResp space.ApplyMutationResp
	wg.Add(2)
	go func() {
		defer wg.Done()
		raw, err := first.Invoker().InvokeActor(ctx, "TaskActor", sharedTransportID, "SubmitTask", submitPayload)
		if err != nil {
			errCh <- fmt.Errorf("TaskActor SubmitTask: %w", err)
			return
		}
		if err := json.Unmarshal(raw, &submitResp); err != nil {
			errCh <- fmt.Errorf("decode TaskActor SubmitTask: %w", err)
		}
	}()
	go func() {
		defer wg.Done()
		raw, err := first.Invoker().InvokeActor(ctx, "SpaceActor", sharedTransportID, "ApplyMutation", mutationPayload)
		if err != nil {
			errCh <- fmt.Errorf("SpaceActor ApplyMutation: %w", err)
			return
		}
		if err := json.Unmarshal(raw, &mutationResp); err != nil {
			errCh <- fmt.Errorf("decode SpaceActor ApplyMutation: %w", err)
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if !submitResp.Accepted {
		t.Fatalf("TaskActor SubmitTask rejected: %+v", submitResp)
	}
	if !mutationResp.Accepted || mutationResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("SpaceActor ApplyMutation rejected: %+v", mutationResp)
	}

	assertEmbeddedNibState := func(host *DaprActorHost) {
		t.Helper()
		var gotTask tasktypes.GetTaskResp
		invokeEmbeddedNibActor(t, ctx, host, "TaskActor", sharedTransportID, "GetTask",
			tasktypes.GetTaskReq{TaskID: spec.TaskID, Generation: 1}, &gotTask)
		if !gotTask.Found || gotTask.Spec.TaskID != spec.TaskID {
			t.Fatalf("TaskActor state mismatch for %s: %+v", sharedTransportID, gotTask)
		}
		var gotSpace space.QuerySpaceResp
		invokeEmbeddedNibActor(t, ctx, host, "SpaceActor", sharedTransportID, "QuerySpace",
			space.QuerySpaceReq{Kind: space.QueryRawState, SpacePath: "/nib-it"}, &gotSpace)
		if gotSpace.State == nil {
			t.Fatal("SpaceActor QuerySpace returned nil state")
		}
		obs, ok := gotSpace.State.Ledger.Observations["obs-nib-it"]
		if !ok || obs.Excerpt != "nib-it-excerpt" {
			t.Fatalf("SpaceActor observation mismatch: %+v", gotSpace.State.Ledger.Observations)
		}
	}
	assertEmbeddedNibState(first)

	stopEmbeddedNibIntegrationHost(t, first)
	firstStopped = true

	second := startEmbeddedNibIntegrationHost(t, stateDir)
	t.Cleanup(func() { stopEmbeddedNibIntegrationHost(t, second) })
	assertEmbeddedNibState(second)
}

func startEmbeddedNibIntegrationHost(t *testing.T, stateDir string) *DaprActorHost {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	host, err := StartDaprActorHost(ctx, HostOptions{
		AppID:                 "erya-actorhost-nib-it",
		StateDir:              stateDir,
		BootstrapAdminUserID:  "user:admin",
		DaprdBin:              os.Getenv("ERYA_DAPRD_BIN"),
		SchedulerBin:          os.Getenv("ERYA_SCHEDULER_BIN"),
		EnableEmbeddedNib:     true,
		ExtraServiceRegistrar: EmbeddedNibServiceRegistrar(EmbeddedNibOptions{}),
	})
	if err != nil {
		t.Fatalf("StartDaprActorHost with embedded nib: %v", err)
	}
	return host
}

func stopEmbeddedNibIntegrationHost(t *testing.T, host *DaprActorHost) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := host.Stop(ctx); err != nil {
		t.Fatalf("StopDaprActorHost: %v", err)
	}
}

func invokeEmbeddedNibActor(t *testing.T, ctx context.Context, host *DaprActorHost, actorType, actorID, method string, request, response any) {
	t.Helper()
	raw, err := host.Invoker().InvokeActor(ctx, actorType, actorID, method, mustJSON(t, request))
	if err != nil {
		t.Fatalf("InvokeActor %s/%s.%s: %v", actorType, actorID, method, err)
	}
	if response != nil {
		if err := json.Unmarshal(raw, response); err != nil {
			t.Fatalf("decode %s/%s.%s response %q: %v", actorType, actorID, method, string(raw), err)
		}
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %T: %v", value, err)
	}
	return raw
}

type embeddedNibSubscription struct {
	PubsubName string `json:"pubsubname"`
	Topic      string `json:"topic"`
	Route      string `json:"route"`
}

func discoverEmbeddedNibCallback(t *testing.T, host *DaprActorHost) ([]string, []embeddedNibSubscription) {
	t.Helper()
	svc, ok := host.service.(*hostCallbackService)
	if !ok {
		t.Fatalf("host service is %T, want *hostCallbackService", host.service)
	}
	get := func(path string) []byte {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("dapr-api-token", host.manager.AppAPIToken())
		rec := httptest.NewRecorder()
		svc.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	var cfg struct {
		Entities []string `json:"entities"`
	}
	if err := json.Unmarshal(get("/dapr/config"), &cfg); err != nil {
		t.Fatalf("decode /dapr/config: %v", err)
	}
	var subs []embeddedNibSubscription
	if err := json.Unmarshal(get("/dapr/subscribe"), &subs); err != nil {
		t.Fatalf("decode /dapr/subscribe: %v", err)
	}
	return cfg.Entities, subs
}

func unsetDaprDefaultGRPCEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"DAPR_GRPC_ENDPOINT", "DAPR_GRPC_PORT", "DAPR_CLIENT_TIMEOUT_SECONDS"} {
		prev, had := os.LookupEnv(name)
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
		name, prev, had := name, prev, had
		t.Cleanup(func() {
			if had {
				_ = os.Setenv(name, prev)
			}
		})
	}
}
