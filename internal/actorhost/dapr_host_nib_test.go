package actorhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dapr/go-sdk/actor"
	"github.com/dapr/go-sdk/actor/config"
	actorErr "github.com/dapr/go-sdk/actor/error"
	daprclient "github.com/dapr/go-sdk/client"
	"github.com/dapr/go-sdk/service/common"

	"github.com/lonegunmanb/sofa/nib/actor/depgate"
	nibdaprhost "github.com/lonegunmanb/sofa/nib/daprhost"
	"github.com/lonegunmanb/sofa/nib/protocol"

	daprhost "github.com/lonegunmanb/erya/internal/daprhost"
	"github.com/lonegunmanb/erya/internal/relay"
)

type staticClientProvider struct {
	client daprclient.Client
}

func (p staticClientProvider) Client() daprclient.Client { return p.client }

type mutableStaticClientProvider struct {
	mu     sync.Mutex
	client daprclient.Client
}

func (p *mutableStaticClientProvider) Client() daprclient.Client {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.client
}

func (p *mutableStaticClientProvider) set(client daprclient.Client) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.client = client
}

type sharedActorStateClient struct {
	daprclient.Client
	mu           sync.Mutex
	remote       map[string][]byte
	savesByActor map[string]int
	getsByActor  map[string]int
	totalCalls   atomic.Int32
}

func newSharedActorStateClient() *sharedActorStateClient {
	return &sharedActorStateClient{
		remote:       make(map[string][]byte),
		savesByActor: make(map[string]int),
		getsByActor:  make(map[string]int),
	}
}

func actorStateStoreKey(actorType, actorID, key string) string {
	return actorType + "||" + actorID + "||" + key
}

func (s *sharedActorStateClient) GetActorState(_ context.Context, req *daprclient.GetActorStateRequest) (*daprclient.GetActorStateResponse, error) {
	s.totalCalls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if req == nil {
		return nil, errors.New("nil get actor state request")
	}
	if s.getsByActor == nil {
		s.getsByActor = make(map[string]int)
	}
	s.getsByActor[req.ActorType+"||"+req.ActorID]++
	data, ok := s.remote[actorStateStoreKey(req.ActorType, req.ActorID, req.KeyName)]
	if !ok {
		return &daprclient.GetActorStateResponse{}, nil
	}
	return &daprclient.GetActorStateResponse{Data: append([]byte(nil), data...)}, nil
}

func (s *sharedActorStateClient) SaveStateTransactionally(_ context.Context, actorType, actorID string, operations []*daprclient.ActorStateOperation) error {
	s.totalCalls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.remote == nil {
		s.remote = make(map[string][]byte)
	}
	if s.savesByActor == nil {
		s.savesByActor = make(map[string]int)
	}
	s.savesByActor[actorType+"||"+actorID]++
	for _, op := range operations {
		if op == nil {
			return errors.New("nil actor state operation")
		}
		key := actorStateStoreKey(actorType, actorID, op.Key)
		switch op.OperationType {
		case "upsert":
			s.remote[key] = append([]byte(nil), op.Value...)
		case "delete":
			delete(s.remote, key)
		default:
			return fmt.Errorf("unexpected actor state operation %q", op.OperationType)
		}
	}
	return nil
}

func (s *sharedActorStateClient) snapshot() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.remote))
	for key, value := range s.remote {
		out[key] = string(value)
	}
	return out
}

func (s *sharedActorStateClient) savesFor(actorType, actorID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.savesByActor[actorType+"||"+actorID]
}

func (s *sharedActorStateClient) getsFor(actorType, actorID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getsByActor[actorType+"||"+actorID]
}

type callbackHTTPResult struct {
	status int
	header http.Header
	body   []byte
}

func callbackDo(t *testing.T, ctx context.Context, method, url, token, body string) callbackHTTPResult {
	t.Helper()
	if ctx == nil {
		ctx = context.Background()
	}
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		t.Fatalf("new %s %s: %v", method, url, err)
	}
	if token != "" {
		req.Header.Set("dapr-api-token", token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s body: %v", url, err)
	}
	return callbackHTTPResult{status: resp.StatusCode, header: resp.Header.Clone(), body: respBody}
}

func callbackGet(t *testing.T, url, token string) (int, []byte) {
	t.Helper()
	res := callbackDo(t, context.Background(), http.MethodGet, url, token, "")
	return res.status, res.body
}

type testCallbackEnv struct {
	svc       *hostCallbackService
	addr      string
	token     string
	bus       *relay.InMemoryBus
	tracker   *actorActivationTracker
	relayAdm  *callbackAdmission
	actorAdm  *callbackAdmission
	cleanup   func(context.Context) error
	closeOnce sync.Once
}

func (e *testCallbackEnv) close() {
	e.closeOnce.Do(func() {
		_ = e.svc.Stop()
		if e.cleanup != nil {
			_ = e.cleanup(context.Background())
		}
		if e.bus != nil {
			_ = e.bus.Close()
		}
	})
}

func startTestCallbackService(t *testing.T, provider daprClientProvider, registrar HostServiceRegistrar) *testCallbackEnv {
	t.Helper()
	port, err := allocateLoopbackPort()
	if err != nil {
		t.Fatalf("allocate loopback port: %v", err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	const token = "nib-merge-test-token"
	bus := relay.NewInMemoryBus(&daprClientInvoker{provider: provider}, relay.BusOptions{})
	tracker := newActorActivationTracker()
	relayAdmission := newCallbackAdmission(provider)
	actorAdmission := newCallbackAdmission(provider)
	svc, cleanup, err := newHostCallbackService(
		addr, token, provider, bus, "user:admin", tracker, relayAdmission, actorAdmission, registrar,
	)
	if err != nil {
		t.Fatalf("newHostCallbackService: %v", err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- svc.Start() }()
	if err := waitForCallback(context.Background(), addr, errCh); err != nil {
		t.Fatalf("waitForCallback: %v", err)
	}
	env := &testCallbackEnv{
		svc:      svc,
		addr:     addr,
		token:    token,
		bus:      bus,
		tracker:  tracker,
		relayAdm: relayAdmission,
		actorAdm: actorAdmission,
		cleanup:  cleanup,
	}
	t.Cleanup(env.close)
	return env
}

func decodeActorConfig(t *testing.T, addr, token string) []string {
	t.Helper()
	status, body := callbackGet(t, "http://"+addr+"/dapr/config", token)
	if status != http.StatusOK {
		t.Fatalf("/dapr/config status=%d body=%s", status, body)
	}
	var runtimeConfig struct {
		Entities []string `json:"entities"`
	}
	if err := json.Unmarshal(body, &runtimeConfig); err != nil {
		t.Fatalf("decode /dapr/config: %v\n%s", err, body)
	}
	return runtimeConfig.Entities
}

func decodeSubscriptions(t *testing.T, addr, token string) []struct {
	PubsubName string `json:"pubsubname"`
	Topic      string `json:"topic"`
	Route      string `json:"route"`
} {
	t.Helper()
	status, body := callbackGet(t, "http://"+addr+"/dapr/subscribe", token)
	if status != http.StatusOK {
		t.Fatalf("/dapr/subscribe status=%d body=%s", status, body)
	}
	var subscriptions []struct {
		PubsubName string `json:"pubsubname"`
		Topic      string `json:"topic"`
		Route      string `json:"route"`
	}
	if err := json.Unmarshal(body, &subscriptions); err != nil {
		t.Fatalf("decode /dapr/subscribe: %v\n%s", err, body)
	}
	return subscriptions
}

func TestDaprActorHost_MergesEryaAndNibActorsAndPubSubInSingleService(t *testing.T) {
	// The host must remain the process's only lease holder.
	releaseLease, err := acquireProcessActorHostLease()
	if err != nil {
		t.Fatalf("acquire first process lease: %v", err)
	}
	t.Cleanup(releaseLease)
	if _, err := acquireProcessActorHostLease(); err == nil {
		t.Fatal("second process lease was granted while merge host lease was held")
	}

	client := newSharedActorStateClient()
	provider := staticClientProvider{client: client}
	env := startTestCallbackService(t, provider, EmbeddedNibServiceRegistrar(EmbeddedNibOptions{}))
	if env.cleanup == nil {
		t.Fatal("embedded nib registrar returned a nil cleanup")
	}

	if status, _ := callbackGet(t, "http://"+env.addr+"/dapr/config", ""); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /dapr/config status=%d, want 401", status)
	}
	entities := decodeActorConfig(t, env.addr, env.token)
	wantEntities := []string{
		"SpaceCatalogActor", "SpaceActor", "EventJournalActor",
		"TaskActor", "ProcessRegistryActor", "DependencyGateActor",
	}
	if len(entities) != len(wantEntities) {
		t.Fatalf("/dapr/config entities = %v, want exactly %v", entities, wantEntities)
	}
	for _, want := range wantEntities {
		if !slices.Contains(entities, want) {
			t.Errorf("/dapr/config entities missing %q: %v", want, entities)
		}
	}

	subscriptions := decodeSubscriptions(t, env.addr, env.token)
	subscribed := make(map[string]string)
	for _, sub := range subscriptions {
		if sub.PubsubName == daprhost.NibPubSubName {
			subscribed[sub.Topic] = sub.Route
		}
	}
	for _, topic := range []string{protocol.TopicActorBus, protocol.TopicActorWake} {
		route, ok := subscribed[topic]
		if !ok || strings.TrimSpace(route) == "" {
			t.Errorf("/dapr/subscribe missing %s subscription on %s: %v", topic, daprhost.NibPubSubName, subscriptions)
		}
	}
}

func TestHostOptions_RejectsEmbeddedNibWithoutRegistrarOrStateDir(t *testing.T) {
	cases := []struct {
		name string
		opts HostOptions
	}{
		{
			name: "missing_registrar",
			opts: HostOptions{StateDir: t.TempDir(), EnableEmbeddedNib: true},
		},
		{
			name: "missing_state_dir",
			opts: HostOptions{EnableEmbeddedNib: true, ExtraServiceRegistrar: EmbeddedNibServiceRegistrar(EmbeddedNibOptions{})},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			host, err := StartDaprActorHost(ctx, tc.opts)
			if err == nil {
				_ = host.Stop(context.Background())
				t.Fatal("StartDaprActorHost must fail closed for invalid embedded nib options")
			}
			release, leaseErr := acquireProcessActorHostLease()
			if leaseErr != nil {
				t.Fatalf("failed Start leaked the process actor host lease: %v", leaseErr)
			}
			release()
			if tc.opts.StateDir != "" {
				if _, statErr := os.Stat(tc.opts.StateDir + "/components"); !os.IsNotExist(statErr) {
					t.Fatalf("failed validation created components dir before daprd startup: stat err=%v", statErr)
				}
			}
		})
	}
}

type captureNibService struct {
	common.Service
	factories []actor.FactoryContext
	subs      []*common.Subscription
}

func (s *captureNibService) RegisterActorImplFactoryContext(f actor.FactoryContext, _ ...config.Option) {
	s.factories = append(s.factories, f)
}

func (s *captureNibService) AddTopicEventHandler(sub *common.Subscription, fn common.TopicEventHandler) error {
	if sub == nil || fn == nil {
		return errors.New("nil subscription or handler")
	}
	s.subs = append(s.subs, sub)
	return nil
}

func TestEmbeddedNibServiceRegistrar_RegistersThreeActorsAndRelayTopics(t *testing.T) {
	svc := &captureNibService{}
	provider := func() daprclient.Client { return newSharedActorStateClient() }
	cleanup, err := EmbeddedNibServiceRegistrar(EmbeddedNibOptions{})(svc, provider)
	if err != nil {
		t.Fatalf("EmbeddedNibServiceRegistrar: %v", err)
	}
	if cleanup == nil {
		t.Fatal("registrar returned nil cleanup")
	}
	var actorTypes []string
	for _, factory := range svc.factories {
		actorTypes = append(actorTypes, factory().Type())
	}
	slices.Sort(actorTypes)
	want := []string{"DependencyGateActor", "ProcessRegistryActor", "TaskActor"}
	if !slices.Equal(actorTypes, want) {
		t.Fatalf("registered nib actor types = %v, want %v", actorTypes, want)
	}
	if len(svc.subs) != 2 {
		t.Fatalf("nib topic subscriptions = %d, want 2", len(svc.subs))
	}
	topics := map[string]bool{}
	for _, sub := range svc.subs {
		if sub.PubsubName != daprhost.NibPubSubName {
			t.Fatalf("subscription %s pubsubname = %q, want %q", sub.Topic, sub.PubsubName, daprhost.NibPubSubName)
		}
		if strings.TrimSpace(sub.Route) == "" {
			t.Fatalf("subscription %s has empty route", sub.Topic)
		}
		topics[sub.Topic] = true
	}
	for _, topic := range []string{protocol.TopicActorBus, protocol.TopicActorWake} {
		if !topics[topic] {
			t.Fatalf("missing subscription for topic %q: %v", topic, svc.subs)
		}
	}
	if err := cleanup(context.Background()); err != nil {
		t.Fatalf("first cleanup: %v", err)
	}
	if err := cleanup(context.Background()); err != nil {
		t.Fatalf("idempotent second cleanup: %v", err)
	}
}

// QC-001 regression: a clean install has no DAPR_GRPC_ENDPOINT/PORT and no
// listener on the SDK's default :50001 endpoint. Cold activation of a nib actor
// must bind the managed client directly and finish inside the 5s fast-call
// budget instead of blocking on the SDK default dial.
func TestDaprActorHostNibMerge_ColdActivationAvoidsDefaultDial(t *testing.T) {
	unsetEnv(t, "DAPR_GRPC_PORT", "DAPR_GRPC_ENDPOINT", "DAPR_CLIENT_TIMEOUT_SECONDS")
	if conn, err := net.DialTimeout("tcp", "127.0.0.1:50001", 100*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Skip("default Dapr gRPC endpoint 127.0.0.1:50001 is occupied; cannot prove default-dial avoidance")
	}

	client := newSharedActorStateClient()
	provider := staticClientProvider{client: client}
	env := startTestCallbackService(t, provider, EmbeddedNibServiceRegistrar(EmbeddedNibOptions{}))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	taskRes := callbackDo(t, ctx, http.MethodPut,
		"http://"+env.addr+"/actors/TaskActor/task-cold/method/GetTask", env.token, `{}`)
	if taskRes.status != http.StatusOK {
		t.Fatalf("cold TaskActor GetTask status=%d body=%s", taskRes.status, taskRes.body)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("cold TaskActor activation took %s; expected managed client without default dial", elapsed)
	}
	if got := client.getsFor("TaskActor", "task-cold"); got == 0 {
		t.Fatal("cold TaskActor state did not route through the managed sidecar client")
	}

	gatePayload, err := json.Marshal(depgate.RegisterBatchReq{
		Namespace:    "ns-cold",
		Tasks:        []depgate.BatchTaskNode{{TaskID: "task-1", Generation: 1}},
		RegisteredAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("marshal RegisterBatchReq: %v", err)
	}
	start = time.Now()
	gateRes := callbackDo(t, ctx, http.MethodPut,
		"http://"+env.addr+"/actors/DependencyGateActor/ns-cold/method/RegisterBatch", env.token, string(gatePayload))
	if gateRes.status != http.StatusOK {
		t.Fatalf("cold DependencyGateActor RegisterBatch status=%d body=%s", gateRes.status, gateRes.body)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("cold DependencyGateActor activation took %s; expected managed client without default dial", elapsed)
	}
	if got := client.savesFor("DependencyGateActor", "ns-cold"); got == 0 {
		t.Fatal("cold DependencyGateActor state did not persist through the managed sidecar client")
	}
}

func unsetEnv(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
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

// QC-002 regression: stopping an enabled host and starting a disabled
// replacement in the same process must advertise only the current session's
// registrations; stale nib factories must be unreachable.
func TestDaprActorHostNibMerge_RestartDisabledThenReenabled(t *testing.T) {
	enabled1 := newSharedActorStateClient()
	env1 := startTestCallbackService(t, staticClientProvider{client: enabled1}, EmbeddedNibServiceRegistrar(EmbeddedNibOptions{}))
	if got := len(decodeActorConfig(t, env1.addr, env1.token)); got != 6 {
		t.Fatalf("first enabled host entities = %d, want 6", got)
	}
	if got := len(decodeSubscriptions(t, env1.addr, env1.token)); got != 2 {
		t.Fatalf("first enabled host subscriptions = %d, want 2", got)
	}
	gatePayload, err := json.Marshal(depgate.RegisterBatchReq{
		Namespace:    "ns-restart",
		Tasks:        []depgate.BatchTaskNode{{TaskID: "task-1", Generation: 1}},
		RegisteredAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("marshal RegisterBatchReq: %v", err)
	}
	res := callbackDo(t, context.Background(), http.MethodPut,
		"http://"+env1.addr+"/actors/DependencyGateActor/ns-restart/method/RegisterBatch", env1.token, string(gatePayload))
	if res.status != http.StatusOK {
		t.Fatalf("first enabled DependencyGateActor status=%d body=%s", res.status, res.body)
	}
	if enabled1.savesFor("DependencyGateActor", "ns-restart") == 0 {
		t.Fatal("first enabled host did not persist nib state")
	}
	env1.close()
	enabled1Calls := enabled1.totalCalls.Load()

	disabledClient := newSharedActorStateClient()
	env2 := startTestCallbackService(t, staticClientProvider{client: disabledClient}, nil)
	disabledEntities := decodeActorConfig(t, env2.addr, env2.token)
	wantDisabled := []string{"EventJournalActor", "SpaceActor", "SpaceCatalogActor"}
	sortedDisabled := append([]string(nil), disabledEntities...)
	slices.Sort(sortedDisabled)
	if !slices.Equal(sortedDisabled, wantDisabled) {
		t.Fatalf("disabled replacement entities = %v, want exactly %v", disabledEntities, wantDisabled)
	}
	if len(disabledEntities) != len(wantDisabled) {
		t.Fatalf("disabled replacement entities contain duplicates: %v", disabledEntities)
	}
	if subs := decodeSubscriptions(t, env2.addr, env2.token); len(subs) != 0 {
		t.Fatalf("disabled replacement subscriptions = %v, want none", subs)
	}
	for _, actorType := range []string{"TaskActor", "DependencyGateActor", "ProcessRegistryActor"} {
		nibRes := callbackDo(t, context.Background(), http.MethodPut,
			"http://"+env2.addr+"/actors/"+actorType+"/shared/method/GetTask", env2.token, `{}`)
		if nibRes.status != http.StatusNotFound {
			t.Fatalf("disabled replacement %s callback status=%d body=%s, want 404", actorType, nibRes.status, nibRes.body)
		}
	}
	if got := disabledClient.totalCalls.Load(); got != 0 {
		t.Fatalf("disabled replacement touched its provider %d times for unknown nib actors", got)
	}
	if got := enabled1.totalCalls.Load(); got != enabled1Calls {
		t.Fatalf("stopped host provider was reused after restart: calls %d -> %d", enabled1Calls, got)
	}
	env2.close()

	reenabledClient := newSharedActorStateClient()
	env3 := startTestCallbackService(t, staticClientProvider{client: reenabledClient}, EmbeddedNibServiceRegistrar(EmbeddedNibOptions{}))
	reenabledEntities := decodeActorConfig(t, env3.addr, env3.token)
	if len(reenabledEntities) != 6 {
		t.Fatalf("re-enabled host entities = %v, want six unique entities", reenabledEntities)
	}
	unique := map[string]struct{}{}
	for _, entity := range reenabledEntities {
		unique[entity] = struct{}{}
	}
	if len(unique) != 6 {
		t.Fatalf("re-enabled host entities contain duplicates: %v", reenabledEntities)
	}
	res = callbackDo(t, context.Background(), http.MethodPut,
		"http://"+env3.addr+"/actors/DependencyGateActor/ns-restart/method/RegisterBatch", env3.token, string(gatePayload))
	if res.status != http.StatusOK {
		t.Fatalf("re-enabled DependencyGateActor status=%d body=%s", res.status, res.body)
	}
	if reenabledClient.savesFor("DependencyGateActor", "ns-restart") == 0 {
		t.Fatal("re-enabled host did not persist through the new provider")
	}
	if got := disabledClient.totalCalls.Load(); got != 0 {
		t.Fatalf("disabled replacement provider was reused by re-enabled host: calls=%d", got)
	}
}

// QC-003 regression: when Stop's caller context expires during callback drain,
// the deferred owner must finish cleanup and deactivation while the managed
// client is still live, then stop processes and release the lease.
func TestDaprActorHostNibMerge_StopDeadlinePreservesOrderedTeardown(t *testing.T) {
	releaseLease, err := acquireProcessActorHostLease()
	if err != nil {
		t.Fatalf("acquire process lease: %v", err)
	}
	client := &blockingStateClient{
		sharedActorStateClient: newSharedActorStateClient(),
		entered:                make(chan struct{}),
		release:                make(chan struct{}),
	}
	provider := &mutableStaticClientProvider{client: client}
	port, err := allocateLoopbackPort()
	if err != nil {
		t.Fatalf("allocate loopback port: %v", err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	const token = "stop-order-token"
	bus := relay.NewInMemoryBus(&daprClientInvoker{provider: provider}, relay.BusOptions{})
	tracker := newActorActivationTracker()
	relayAdmission := newCallbackAdmission(provider)
	actorAdmission := newCallbackAdmission(provider)
	svc, nibCleanup, err := newHostCallbackService(
		addr, token, provider, bus, "user:admin", tracker, relayAdmission, actorAdmission,
		EmbeddedNibServiceRegistrar(EmbeddedNibOptions{}),
	)
	if err != nil {
		t.Fatalf("newHostCallbackService: %v", err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- svc.Start() }()
	if err := waitForCallback(context.Background(), addr, errCh); err != nil {
		t.Fatalf("waitForCallback: %v", err)
	}

	var mu sync.Mutex
	var events []string
	record := func(event string) {
		mu.Lock()
		events = append(events, event)
		mu.Unlock()
	}
	snapshotEvents := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), events...)
	}
	clientLive := func(stage string) {
		if provider.Client() == nil {
			t.Errorf("%s observed a cleared manager client", stage)
		}
	}

	tracker.track("SpaceActor", "space-stop")
	tracker.bindDeactivator(func(ctx context.Context, actorType, actorID string) actorErr.ActorErr {
		clientLive("tracker")
		record("tracker")
		return svc.deactivateSessionActor(ctx, actorType, actorID)
	})
	host := &DaprActorHost{
		manager:        nil,
		service:        svc,
		tracker:        tracker,
		relayAdmission: relayAdmission,
		actorAdmission: actorAdmission,
		beforeStop: func(context.Context) error {
			record("before-stop")
			return nil
		},
		extraCleanup: func(ctx context.Context) error {
			clientLive("cleanup")
			record("cleanup")
			return nibCleanup(ctx)
		},
		serviceStop: func() error {
			clientLive("service-stop")
			record("service-stop")
			return svc.Stop()
		},
		processStop: func(context.Context) error {
			clientLive("process-stop")
			record("process-stop")
			provider.set(nil)
			return nil
		},
		releaseLease: func() {
			if provider.Client() != nil {
				t.Errorf("releaseLease observed a live manager client; process stop must precede lease release")
			}
			record("release-lease")
			releaseLease()
		},
	}
	t.Cleanup(func() {
		_ = nibCleanup(context.Background())
		_ = svc.Stop()
		_ = bus.Close()
		release, leaseErr := acquireProcessActorHostLease()
		if leaseErr == nil {
			release()
		}
	})

	turnDone := make(chan callbackHTTPResult, 1)
	go func() {
		turnDone <- callbackDo(t, context.Background(), http.MethodPut,
			"http://"+addr+"/actors/TaskActor/task-stop/method/GetTask", token, `{}`)
	}()
	select {
	case <-client.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("actor turn did not enter the managed client")
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stopCancel()
	stopErr := host.Stop(stopCtx)
	if !errors.Is(stopErr, context.DeadlineExceeded) {
		t.Fatalf("Stop error=%v, want deadline exceeded", stopErr)
	}
	if got := snapshotEvents(); !slices.Equal(got, []string{"before-stop"}) {
		t.Fatalf("events before drain completed = %v, want [before-stop]", got)
	}
	if _, leaseErr := acquireProcessActorHostLease(); leaseErr == nil || !strings.Contains(leaseErr.Error(), "single-host lease") {
		t.Fatalf("lease released before deferred teardown completed: %v", leaseErr)
	}
	replacementCtx, replacementCancel := context.WithTimeout(context.Background(), time.Second)
	_, replacementErr := StartDaprActorHost(replacementCtx, HostOptions{StateDir: t.TempDir()})
	replacementCancel()
	if replacementErr == nil || !strings.Contains(replacementErr.Error(), "single-host lease") {
		t.Fatalf("replacement Start error=%v, want single-host lease rejection", replacementErr)
	}

	close(client.release)
	select {
	case res := <-turnDone:
		if res.status != http.StatusOK {
			t.Fatalf("admitted actor turn status=%d body=%s", res.status, res.body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("admitted actor turn did not finish after release")
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		select {
		case <-host.teardownDone:
		case <-time.After(10 * time.Millisecond):
			if time.Now().After(deadline) {
				t.Fatalf("deferred teardown did not complete; events=%v", snapshotEvents())
			}
			continue
		}
		break
	}
	wantOrder := []string{"before-stop", "cleanup", "tracker", "service-stop", "process-stop", "release-lease"}
	if got := snapshotEvents(); !slices.Equal(got, wantOrder) {
		t.Fatalf("ordered teardown events = %v, want %v", got, wantOrder)
	}
	nextRelease, leaseErr := acquireProcessActorHostLease()
	if leaseErr != nil {
		t.Fatalf("lease not released after deferred teardown: %v", leaseErr)
	}
	nextRelease()
}

type blockingStateClient struct {
	*sharedActorStateClient
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (c *blockingStateClient) GetActorState(ctx context.Context, req *daprclient.GetActorStateRequest) (*daprclient.GetActorStateResponse, error) {
	if req != nil && req.ActorType == "TaskActor" {
		c.once.Do(func() { close(c.entered) })
		select {
		case <-c.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return c.sharedActorStateClient.GetActorState(ctx, req)
}

// QC-005 regression: a callback-service shutdown retry must not invoke the
// registrar cleanup a second time, and the lease must remain held until the
// service shutdown finally succeeds.
func TestDaprActorHostNibMerge_CleanupOnceAcrossServiceStopRetry(t *testing.T) {
	releaseLease, err := acquireProcessActorHostLease()
	if err != nil {
		t.Fatalf("acquire process lease: %v", err)
	}
	provider := staticClientProvider{client: newSharedActorStateClient()}
	gate := newCallbackAdmission(provider)
	svc := newFlakyStopService()
	var cleanupCalls atomic.Int32
	var processCalls atomic.Int32
	host := &DaprActorHost{
		service:        svc,
		tracker:        newActorActivationTracker(),
		actorAdmission: gate,
		extraCleanup: func(context.Context) error {
			cleanupCalls.Add(1)
			return nil
		},
		processStop: func(context.Context) error {
			processCalls.Add(1)
			return nil
		},
		releaseLease: releaseLease,
	}
	t.Cleanup(func() {
		svc.releaseSecond()
		release, leaseErr := acquireProcessActorHostLease()
		if leaseErr == nil {
			release()
		}
	})

	firstErr := host.Stop(context.Background())
	if !errors.Is(firstErr, context.DeadlineExceeded) || !strings.Contains(firstErr.Error(), "stop callback service") {
		t.Fatalf("first Stop error=%v, want callback service deadline exceeded", firstErr)
	}
	select {
	case <-svc.secondEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("deferred retry did not enter callback service Stop")
	}
	if got := cleanupCalls.Load(); got != 1 {
		t.Fatalf("cleanup calls after service stop retry = %d, want 1", got)
	}
	if _, leaseErr := acquireProcessActorHostLease(); leaseErr == nil || !strings.Contains(leaseErr.Error(), "single-host lease") {
		t.Fatalf("lease was released before callback service shutdown succeeded: %v", leaseErr)
	}
	if got := processCalls.Load(); got != 0 {
		t.Fatalf("process stop ran before callback service shutdown succeeded: %d", got)
	}
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer waitCancel()
	if err := host.Stop(waitCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop during blocked retry error=%v, want deadline exceeded", err)
	}

	svc.releaseSecond()
	select {
	case <-host.teardownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("teardown did not complete after callback service retry succeeded")
	}
	if got := cleanupCalls.Load(); got != 1 {
		t.Fatalf("cleanup calls after retry completed = %d, want 1", got)
	}
	if got := processCalls.Load(); got != 1 {
		t.Fatalf("process stop calls = %d, want 1", got)
	}
	if err := host.Stop(context.Background()); err != nil {
		t.Fatalf("repeated Stop after completion error=%v, want nil", err)
	}
	if got := cleanupCalls.Load(); got != 1 {
		t.Fatalf("repeated Stop reran cleanup: count=%d", got)
	}
	nextRelease, leaseErr := acquireProcessActorHostLease()
	if leaseErr != nil {
		t.Fatalf("lease not released after service shutdown succeeded: %v", leaseErr)
	}
	nextRelease()
}

type flakyStopService struct {
	common.Service
	calls         atomic.Int32
	secondEntered chan struct{}
	secondRelease chan struct{}
	releaseOnce   sync.Once
}

func newFlakyStopService() *flakyStopService {
	return &flakyStopService{
		secondEntered: make(chan struct{}),
		secondRelease: make(chan struct{}),
	}
}

func (s *flakyStopService) releaseSecond() {
	s.releaseOnce.Do(func() { close(s.secondRelease) })
}

func (s *flakyStopService) Stop() error {
	if s.calls.Add(1) == 1 {
		return context.DeadlineExceeded
	}
	close(s.secondEntered)
	<-s.secondRelease
	return nil
}

// QC-004 regression: nib relay deliveries on both relay routes must be fenced
// and drained before relay cleanup and process stop.
func TestDaprActorHostNibMerge_RelayDeliveriesDrainedBeforeCleanup(t *testing.T) {
	releaseLease, err := acquireProcessActorHostLease()
	if err != nil {
		t.Fatalf("acquire process lease: %v", err)
	}
	invoker := &blockingInvokeClient{
		started: make(chan string, 8),
		release: make(chan struct{}),
	}
	provider := staticClientProvider{client: invoker}
	port, err := allocateLoopbackPort()
	if err != nil {
		t.Fatalf("allocate loopback port: %v", err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	const token = "relay-drain-token"
	bus := relay.NewInMemoryBus(&daprClientInvoker{provider: provider}, relay.BusOptions{})
	tracker := newActorActivationTracker()
	relayAdmission := newCallbackAdmission(provider)
	actorAdmission := newCallbackAdmission(provider)
	svc, nibCleanup, err := newHostCallbackService(
		addr, token, provider, bus, "user:admin", tracker, relayAdmission, actorAdmission,
		EmbeddedNibServiceRegistrar(EmbeddedNibOptions{}),
	)
	if err != nil {
		t.Fatalf("newHostCallbackService: %v", err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- svc.Start() }()
	if err := waitForCallback(context.Background(), addr, errCh); err != nil {
		t.Fatalf("waitForCallback: %v", err)
	}
	var mu sync.Mutex
	var events []string
	record := func(event string) {
		mu.Lock()
		events = append(events, event)
		mu.Unlock()
	}
	host := &DaprActorHost{
		service:        svc,
		tracker:        tracker,
		relayAdmission: relayAdmission,
		actorAdmission: actorAdmission,
		extraCleanup: func(ctx context.Context) error {
			record("cleanup")
			return nibCleanup(ctx)
		},
		serviceStop: func() error {
			record("service-stop")
			return svc.Stop()
		},
		processStop: func(context.Context) error {
			record("process-stop")
			return nil
		},
		releaseLease: func() {
			record("release-lease")
			releaseLease()
		},
	}
	t.Cleanup(func() {
		invoker.releaseOnce.Do(func() { close(invoker.release) })
		_ = nibCleanup(context.Background())
		_ = svc.Stop()
		_ = bus.Close()
		release, leaseErr := acquireProcessActorHostLease()
		if leaseErr == nil {
			release()
		}
	})

	outboxEnvelope := protocol.OutboxEnvelope{
		MessageID:       "msg-relay-drain",
		Boundary:        protocol.BoundaryWorkerToActor,
		SenderActorType: "TaskActor",
		SenderActorID:   "sender-1",
		TargetActorType: "TaskActor",
		TargetActorID:   "target-1",
		TargetMethod:    "GetTask",
		Payload:         json.RawMessage(`{}`),
		CreatedAt:       time.Now().UTC(),
	}
	wakeEnvelope := protocol.WakeEnvelope{
		TargetActorType: "TaskActor",
		TargetActorID:   "wake-1",
		TargetMethod:    "GetTask",
		Reason:          "relay-drain",
	}
	postEvent := func(topic, eventID string, payload any) <-chan callbackHTTPResult {
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal %s payload: %v", topic, err)
		}
		cloudEvent, err := json.Marshal(map[string]any{
			"id":              eventID,
			"specversion":     "1.0",
			"type":            "com.dapr.event.sent",
			"source":          "relay-drain-test",
			"datacontenttype": "application/json",
			"data":            json.RawMessage(data),
		})
		if err != nil {
			t.Fatalf("marshal cloud event: %v", err)
		}
		result := make(chan callbackHTTPResult, 1)
		go func() {
			result <- callbackDo(t, context.Background(), http.MethodPost,
				"http://"+addr+"/pubsub/"+topic, token, string(cloudEvent))
		}()
		return result
	}

	outboxDone := postEvent("nib-actor-bus", "evt-outbox-drain", outboxEnvelope)
	wakeDone := postEvent("nib-actor-wake", "evt-wake-drain", wakeEnvelope)
	for i := 0; i < 2; i++ {
		select {
		case <-invoker.started:
		case <-time.After(2 * time.Second):
			t.Fatal("accepted relay delivery did not start its target RPC")
		}
	}

	stopResult := make(chan error, 1)
	go func() { stopResult <- host.Stop(context.Background()) }()

	deadline := time.Now().Add(2 * time.Second)
	var rejected callbackHTTPResult
	for {
		rejected = callbackDo(t, context.Background(), http.MethodPost,
			"http://"+addr+"/pubsub/nib-actor-bus", token,
			`{"id":"evt-after-stop","specversion":"1.0","source":"test","data":{}}`)
		if rejected.status == http.StatusServiceUnavailable {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("new relay delivery status=%d body=%s, want retriable 503", rejected.status, rejected.body)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if rejected.header.Get("Retry-After") == "" {
		t.Fatal("retriable relay rejection missing Retry-After header")
	}
	var retryResp common.SubscriptionResponse
	if err := json.Unmarshal(rejected.body, &retryResp); err != nil {
		t.Fatalf("decode retry response %q: %v", rejected.body, err)
	}
	if retryResp.Status != common.SubscriptionResponseStatusRetry {
		t.Fatalf("rejected relay delivery status=%q, want RETRY", retryResp.Status)
	}
	mu.Lock()
	if len(events) != 0 {
		mu.Unlock()
		t.Fatalf("cleanup started while accepted relay deliveries were still active: %v", events)
	}
	mu.Unlock()

	invoker.releaseOnce.Do(func() { close(invoker.release) })
	for name, done := range map[string]<-chan callbackHTTPResult{"outbox": outboxDone, "wake": wakeDone} {
		select {
		case res := <-done:
			if res.status != http.StatusOK {
				t.Fatalf("accepted %s delivery status=%d body=%s", name, res.status, res.body)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("accepted %s delivery did not finish", name)
		}
	}
	select {
	case err := <-stopResult:
		if err != nil {
			t.Fatalf("Stop error=%v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Stop did not complete after accepted relay deliveries drained")
	}
	mu.Lock()
	gotEvents := append([]string(nil), events...)
	mu.Unlock()
	wantEvents := []string{"cleanup", "service-stop", "process-stop", "release-lease"}
	if !slices.Equal(gotEvents, wantEvents) {
		t.Fatalf("relay teardown order = %v, want %v", gotEvents, wantEvents)
	}
}

type blockingInvokeClient struct {
	daprclient.Client
	started     chan string
	release     chan struct{}
	releaseOnce sync.Once
}

func (c *blockingInvokeClient) InvokeActor(ctx context.Context, req *daprclient.InvokeActorRequest) (*daprclient.InvokeActorResponse, error) {
	if req == nil {
		return nil, errors.New("nil invoke actor request")
	}
	select {
	case c.started <- req.ActorType + "/" + req.Method:
	default:
	}
	select {
	case <-c.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &daprclient.InvokeActorResponse{Data: []byte(`{"accepted":true}`)}, nil
}

func TestDaprActorHostNibMerge_Adversarial(t *testing.T) {
	// Adversarial probe map (.agents/skills/adversarial-testing):
	// 1. Sibling-method interference: TestDaprActorHostNibMerge_RelayDeliveriesDrainedBeforeCleanup
	//    exercises both outbox and wake relay routes together;
	//    single_statestore_concurrent_multi_actor_no_key_collision exercises SpaceActor/TaskActor isolation.
	// 2. Key/quota collisions: single_statestore_concurrent_multi_actor_no_key_collision shares one
	//    transport ID across both actor types and asserts disjoint persisted keys.
	// 3. Weak oracles: TestDaprActorHostNibMerge_ColdActivationAvoidsDefaultDial and
	//    TestDaprActorHostNibMerge_RestartDisabledThenReenabled assert HTTP status, timing, entity
	//    inventory, and provider routing rather than error absence.
	// 4. Fault/rollback pollution: TestDaprActorHostNibMerge_StopDeadlinePreservesOrderedTeardown and
	//    TestDaprActorHostNibMerge_CleanupOnceAcrossServiceStopRetry force teardown failures and
	//    assert ordered recovery.
	// 5. In-memory seam bypass: TestDaprActorHostNibIntegration_RealSidecarMergeAndRestart
	//    (//go:build integration) drives the real daprd sidecar; these unit subtests drive the same
	//    HTTP callback surface end to end.
	t.Run("stop_order_beforestop_cleanup_tracker_lease", func(t *testing.T) {
		releaseLease, err := acquireProcessActorHostLease()
		if err != nil {
			t.Fatalf("acquire process lease: %v", err)
		}
		tracker := newActorActivationTracker()
		tracker.track("SpaceActor", "abc")
		tracker.track("TaskActor", "task-1")
		trackerCount := func() int {
			tracker.mu.Lock()
			defer tracker.mu.Unlock()
			return len(tracker.active)
		}
		var mu sync.Mutex
		var events []string
		record := func(event string) {
			mu.Lock()
			events = append(events, event)
			mu.Unlock()
		}
		var releaseCalls atomic.Int32
		host := &DaprActorHost{
			tracker: tracker,
			beforeStop: func(context.Context) error {
				if got := trackerCount(); got != 2 {
					t.Errorf("BeforeStop saw %d active actors, want 2", got)
				}
				record("before-stop")
				return nil
			},
			extraCleanup: func(context.Context) error {
				if got := trackerCount(); got != 2 {
					t.Errorf("cleanup saw %d active actors, want 2 (cleanup must precede tracker deactivation)", got)
				}
				record("cleanup")
				return nil
			},
			releaseLease: func() {
				if got := trackerCount(); got != 0 {
					t.Errorf("releaseLease saw %d active actors, want 0 (tracker must deactivate before lease release)", got)
				}
				record("release-lease")
				releaseCalls.Add(1)
				releaseLease()
			},
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := host.Stop(ctx); err != nil {
			t.Fatalf("first Stop: %v", err)
		}
		if err := host.Stop(ctx); err != nil {
			t.Fatalf("second Stop: %v", err)
		}
		wantEvents := []string{"before-stop", "cleanup", "release-lease"}
		if !slices.Equal(events, wantEvents) {
			t.Fatalf("stop hook order = %v, want %v", events, wantEvents)
		}
		if releaseCalls.Load() != 1 {
			t.Fatalf("releaseLease calls = %d, want 1 across repeated Stop", releaseCalls.Load())
		}
		if got := trackerCount(); got != 0 {
			t.Fatalf("actor tracker still holds %d containers after Stop", got)
		}
		nextRelease, err := acquireProcessActorHostLease()
		if err != nil {
			t.Fatalf("lease was not released after Stop: %v", err)
		}
		nextRelease()
	})

	t.Run("stop_collects_hook_errors_and_releases_lease", func(t *testing.T) {
		releaseLease, err := acquireProcessActorHostLease()
		if err != nil {
			t.Fatalf("acquire process lease: %v", err)
		}
		beforeErr := errors.New("before stop boom")
		cleanupErr := errors.New("cleanup boom")
		host := &DaprActorHost{
			tracker:      newActorActivationTracker(),
			beforeStop:   func(context.Context) error { return beforeErr },
			extraCleanup: func(context.Context) error { return cleanupErr },
			releaseLease: releaseLease,
		}
		stopErr := host.Stop(context.Background())
		if !errors.Is(stopErr, beforeErr) || !errors.Is(stopErr, cleanupErr) {
			t.Fatalf("Stop error = %v, want joined beforeStop and cleanup errors", stopErr)
		}
		nextRelease, leaseErr := acquireProcessActorHostLease()
		if leaseErr != nil {
			t.Fatalf("lease was not released even though hooks failed: %v", leaseErr)
		}
		nextRelease()
	})

	t.Run("restart_clears_nib_actor_cache_and_client_provider", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		client1 := newSharedActorStateClient()
		provider1 := staticClientProvider{client: client1}
		env1 := startTestCallbackService(t, provider1, EmbeddedNibServiceRegistrar(EmbeddedNibOptions{}))
		reqPayload, err := json.Marshal(depgate.RegisterBatchReq{
			Namespace:    "ns-restart-cache",
			Tasks:        []depgate.BatchTaskNode{{TaskID: "task-1", Generation: 1}},
			RegisteredAt: time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("marshal RegisterBatchReq: %v", err)
		}
		if _, aerr := env1.svc.runtime.invokeActorMethod(ctx, "DependencyGateActor", "ns-restart-cache", "RegisterBatch", reqPayload); aerr != actorErr.Success {
			t.Fatalf("first DependencyGateActor invocation err=%v, want success", aerr)
		}
		if saves := client1.savesFor("DependencyGateActor", "ns-restart-cache"); saves == 0 {
			t.Fatal("first DependencyGateActor activation did not persist to provider 1")
		}
		if err := env1.cleanup(ctx); err != nil {
			t.Fatalf("first cleanup: %v", err)
		}
		if aerr := env1.svc.runtime.deactivate("DependencyGateActor", "ns-restart-cache"); aerr != actorErr.ErrActorIDNotFound {
			t.Fatalf("nib actor container remained cached after cleanup: deactivate err=%v", aerr)
		}
		firstSaves := client1.savesFor("DependencyGateActor", "ns-restart-cache")
		env1.close()

		client2 := newSharedActorStateClient()
		provider2 := staticClientProvider{client: client2}
		env2 := startTestCallbackService(t, provider2, EmbeddedNibServiceRegistrar(EmbeddedNibOptions{}))
		if _, aerr := env2.svc.runtime.invokeActorMethod(ctx, "DependencyGateActor", "ns-restart-cache", "RegisterBatch", reqPayload); aerr != actorErr.Success {
			t.Fatalf("second DependencyGateActor invocation err=%v, want success", aerr)
		}
		if saves := client2.savesFor("DependencyGateActor", "ns-restart-cache"); saves == 0 {
			t.Fatal("restarted DependencyGateActor did not bind to the new provider client")
		}
		if saves := client1.savesFor("DependencyGateActor", "ns-restart-cache"); saves != firstSaves {
			t.Fatalf("old client provider was reused after restart: saves %d -> %d", firstSaves, saves)
		}
	})

	t.Run("single_statestore_concurrent_multi_actor_no_key_collision", func(t *testing.T) {
		client := newSharedActorStateClient()
		const iterations = 16
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var wg sync.WaitGroup
		errCh := make(chan error, iterations*2)
		for i := 0; i < iterations; i++ {
			i := i
			key := fmt.Sprintf("state-%d", i)
			wg.Add(2)
			go func() {
				defer wg.Done()
				mgr := daprhost.NewActorStateManager(client, "SpaceActor", "shared")
				payload := map[string]string{"owner": "erya", "iter": fmt.Sprint(i)}
				if err := mgr.Set(ctx, key, payload); err != nil {
					errCh <- fmt.Errorf("erya Set %s: %w", key, err)
					return
				}
				if err := mgr.Save(ctx); err != nil {
					errCh <- fmt.Errorf("erya Save %s: %w", key, err)
					return
				}
				var got map[string]string
				if err := mgr.Get(ctx, key, &got); err != nil {
					errCh <- fmt.Errorf("erya Get %s: %w", key, err)
					return
				}
				if got["owner"] != "erya" {
					errCh <- fmt.Errorf("erya read %s got owner %q, want erya", key, got["owner"])
				}
			}()
			go func() {
				defer wg.Done()
				mgr := nibdaprhost.NewActorStateManager("TaskActor", "shared", client)
				payload := map[string]string{"owner": "nib", "iter": fmt.Sprint(i)}
				if err := mgr.Set(ctx, key, payload); err != nil {
					errCh <- fmt.Errorf("nib Set %s: %w", key, err)
					return
				}
				if err := mgr.Save(ctx); err != nil {
					errCh <- fmt.Errorf("nib Save %s: %w", key, err)
					return
				}
				var got map[string]string
				if err := mgr.Get(ctx, key, &got); err != nil {
					errCh <- fmt.Errorf("nib Get %s: %w", key, err)
					return
				}
				if got["owner"] != "nib" {
					errCh <- fmt.Errorf("nib read %s got owner %q, want nib", key, got["owner"])
				}
			}()
		}
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("concurrent actor state persistence deadlocked")
		}
		close(errCh)
		for err := range errCh {
			t.Error(err)
		}
		snapshot := client.snapshot()
		for i := 0; i < iterations; i++ {
			key := fmt.Sprintf("state-%d", i)
			eryaKey := actorStateStoreKey("SpaceActor", "shared", key)
			nibKey := actorStateStoreKey("TaskActor", "shared", key)
			if !strings.Contains(snapshot[eryaKey], `"owner":"erya"`) {
				t.Errorf("key %s value = %q, want erya payload", eryaKey, snapshot[eryaKey])
			}
			if !strings.Contains(snapshot[nibKey], `"owner":"nib"`) {
				t.Errorf("key %s value = %q, want nib payload", nibKey, snapshot[nibKey])
			}
		}
		if got, want := len(snapshot), iterations*2; got != want {
			t.Fatalf("shared statestore keys = %d, want %d (no cross-type overwrite)", got, want)
		}
	})
}
