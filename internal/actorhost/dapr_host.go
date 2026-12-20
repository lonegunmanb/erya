package actorhost

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dapr/go-sdk/actor"
	actorruntime "github.com/dapr/go-sdk/actor/runtime"
	"github.com/dapr/go-sdk/actor/state"
	"github.com/dapr/go-sdk/service/common"
	daprhttp "github.com/dapr/go-sdk/service/http"
	"github.com/go-chi/chi/v5"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	catalogdomain "github.com/lonegunmanb/erya/internal/actor/catalog/domain"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	journaldomain "github.com/lonegunmanb/erya/internal/actor/journal/domain"
	"github.com/lonegunmanb/erya/internal/actor/space"
	spacedomain "github.com/lonegunmanb/erya/internal/actor/space/domain"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/daprhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
)

const (
	defaultHostAppID = "erya-actorhost"
	defaultAdminID   = "user:admin"
)

type HostOptions struct {
	AppID                 string
	StateDir              string
	Store                 daprhost.StoreBackend
	PostgresConnectionStr string
	BootstrapAdminUserID  string
	DaprdBin              string
	SchedulerBin          string
}

type DaprActorHost struct {
	manager      *daprhost.Manager
	invoker      relay.ActorInvoker
	bus          *relay.InMemoryBus
	service      common.Service
	tracker      *actorActivationTracker
	admission    *callbackAdmission
	releaseLease func()

	stopOnce sync.Once
	stopErr  error
}

var processActorHostLease = struct {
	mu   sync.Mutex
	held bool
}{}

func acquireProcessActorHostLease() (func(), error) {
	processActorHostLease.mu.Lock()
	defer processActorHostLease.mu.Unlock()
	if processActorHostLease.held {
		return nil, errors.New("actorhost: another DaprActorHost is already active in this process (single-host lease held)")
	}
	processActorHostLease.held = true
	var once sync.Once
	return func() {
		once.Do(func() {
			processActorHostLease.mu.Lock()
			processActorHostLease.held = false
			processActorHostLease.mu.Unlock()
		})
	}, nil
}

func StartDaprActorHost(ctx context.Context, opts HostOptions) (*DaprActorHost, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(opts.StateDir) == "" {
		return nil, errors.New("actorhost: StateDir is required")
	}
	releaseLease, err := acquireProcessActorHostLease()
	if err != nil {
		return nil, err
	}
	leaseHeld := true
	defer func() {
		if leaseHeld {
			releaseLease()
		}
	}()
	opts = normalizeHostOptions(opts)
	appPort, err := allocateLoopbackPort()
	if err != nil {
		return nil, err
	}
	mgr, err := daprhost.NewManager(daprhost.Options{
		AppID:                 opts.AppID,
		StateDir:              opts.StateDir,
		AppPort:               appPort,
		Store:                 opts.Store,
		PostgresConnectionStr: opts.PostgresConnectionStr,
		DaprdBin:              opts.DaprdBin,
		SchedulerBin:          opts.SchedulerBin,
	})
	if err != nil {
		return nil, fmt.Errorf("actorhost: create dapr manager: %w", err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", appPort)
	invoker := &daprClientInvoker{provider: mgr}
	bus := relay.NewInMemoryBus(invoker, relay.BusOptions{})
	tracker := newActorActivationTracker()
	admission := newCallbackAdmission(mgr)
	svc, err := startHostCallbackService(ctx, addr, mgr, bus, opts.BootstrapAdminUserID, tracker, admission)
	if err != nil {
		_ = bus.Close()
		return nil, err
	}
	if _, err := mgr.Start(ctx); err != nil {
		_ = svc.Stop()
		_ = bus.Close()
		tracker.deactivateAll(context.Background())
		return nil, fmt.Errorf("actorhost: start dapr manager: %w", err)
	}
	host := &DaprActorHost{
		manager:      mgr,
		invoker:      invoker,
		bus:          bus,
		service:      svc,
		tracker:      tracker,
		admission:    admission,
		releaseLease: releaseLease,
	}
	leaseHeld = false
	return host, nil
}

func startHostCallbackService(
	ctx context.Context,
	addr string,
	mgr *daprhost.Manager,
	bus *relay.InMemoryBus,
	adminID string,
	tracker *actorActivationTracker,
	admission *callbackAdmission,
) (common.Service, error) {
	router := chi.NewRouter()
	router.Use(callbackAuthMiddleware(mgr.AppAPIToken()))
	router.Use(callbackGateMiddleware(admission))
	svc := daprhttp.NewServiceWithMux(addr, router)
	registerProductionActors(svc, mgr, bus, adminID, tracker)
	callbackErr := make(chan error, 1)
	go func() {
		callbackErr <- svc.Start()
	}()
	if err := waitForCallback(ctx, addr, callbackErr); err != nil {
		_ = svc.Stop()
		return nil, err
	}
	return svc, nil
}

func normalizeHostOptions(opts HostOptions) HostOptions {
	opts.StateDir = strings.TrimSpace(opts.StateDir)
	if strings.TrimSpace(opts.AppID) == "" {
		opts.AppID = defaultHostAppID
	} else {
		opts.AppID = strings.TrimSpace(opts.AppID)
	}
	if opts.Store == "" {
		opts.Store = daprhost.StoreSQLite
	}
	if strings.TrimSpace(opts.BootstrapAdminUserID) == "" {
		opts.BootstrapAdminUserID = defaultAdminID
	} else {
		opts.BootstrapAdminUserID = strings.TrimSpace(opts.BootstrapAdminUserID)
	}
	return opts
}

func allocateLoopbackPort() (int, error) {
	var lc net.ListenConfig
	listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("actorhost: allocate callback port: %w", err)
	}
	tcpAddr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		_ = listener.Close()
		return 0, fmt.Errorf("actorhost: unexpected callback listener address %T", listener.Addr())
	}
	port := tcpAddr.Port
	if err := listener.Close(); err != nil {
		return 0, fmt.Errorf("actorhost: release callback port: %w", err)
	}
	return port, nil
}

func callbackAuthMiddleware(expected string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			provided := r.Header.Get("dapr-api-token")
			if expected == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
				http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

type callbackAdmission struct {
	mu       sync.Mutex
	provider daprClientProvider
	closing  bool
	active   int
	idle     chan struct{}
	stopping chan struct{}
}

func newCallbackAdmission(provider daprClientProvider) *callbackAdmission {
	idle := make(chan struct{})
	close(idle)
	return &callbackAdmission{
		provider: provider,
		idle:     idle,
		stopping: make(chan struct{}),
	}
}

func (g *callbackAdmission) admit() (func(), bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closing || g.provider.Client() == nil {
		return nil, false
	}
	if g.active == 0 {
		g.idle = make(chan struct{})
	}
	g.active++
	var once sync.Once
	release := func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.active--
			if g.active == 0 {
				close(g.idle)
			}
		})
	}
	return release, true
}

func (g *callbackAdmission) stopAndDrain(ctx context.Context) error {
	g.mu.Lock()
	if !g.closing {
		g.closing = true
		close(g.stopping)
	}
	idle := g.idle
	g.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *callbackAdmission) waitDrained() {
	for {
		g.mu.Lock()
		if g.active == 0 {
			g.mu.Unlock()
			return
		}
		idle := g.idle
		g.mu.Unlock()
		<-idle
	}
}

func callbackGateMiddleware(gate *callbackAdmission) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, "/actors/") {
				next.ServeHTTP(w, r)
				return
			}
			release, admitted := gate.admit()
			if !admitted {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			defer release()
			next.ServeHTTP(w, r)
		})
	}
}

// callbackStartupGate prevents Dapr actor callbacks from activating or caching
// actor containers before the host's authenticated sidecar client exists.
func callbackStartupGate(provider daprClientProvider) func(http.Handler) http.Handler {
	return callbackGateMiddleware(newCallbackAdmission(provider))
}

func waitForCallback(ctx context.Context, addr string, errCh <-chan error) error {
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	dialer := &net.Dialer{Timeout: 50 * time.Millisecond}
	for {
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		select {
		case startErr := <-errCh:
			if startErr == nil || errors.Is(startErr, http.ErrServerClosed) {
				return errors.New("actorhost: callback server exited before listening")
			}
			return fmt.Errorf("actorhost: callback server failed: %w", startErr)
		case <-ctx.Done():
			return fmt.Errorf("actorhost: wait for callback listener: %w", ctx.Err())
		case <-deadline.C:
			return fmt.Errorf("actorhost: callback listener %s did not become ready", addr)
		case <-ticker.C:
		}
	}
}

func (h *DaprActorHost) Manager() *daprhost.Manager {
	if h == nil {
		return nil
	}
	return h.manager
}

func (h *DaprActorHost) Invoker() relay.ActorInvoker {
	if h == nil {
		return nil
	}
	return h.invoker
}

func (h *DaprActorHost) Stop(ctx context.Context) error {
	if h == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	h.stopOnce.Do(func() {
		h.stopErr = h.stopWithContext(ctx)
	})
	return h.stopErr
}

func (h *DaprActorHost) stopWithContext(ctx context.Context) error {
	var errs []error
	drained := true
	if h.admission != nil {
		if err := h.admission.stopAndDrain(ctx); err != nil {
			drained = false
			errs = append(errs, fmt.Errorf("actorhost: drain actor callbacks: %w", err))
		}
	}
	serviceStopFailed := false
	if h.bus != nil {
		if err := h.bus.Close(); err != nil {
			errs = append(errs, fmt.Errorf("actorhost: close relay bus: %w", err))
		}
	}
	if h.manager != nil {
		if err := h.manager.Stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("actorhost: stop dapr manager: %w", err))
		}
	}
	if h.service != nil {
		if err := h.service.Stop(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serviceStopFailed = true
			errs = append(errs, fmt.Errorf("actorhost: stop callback service: %w", err))
		}
	}
	if !drained || serviceStopFailed {
		go h.finishDeferredStop(context.WithoutCancel(ctx))
		return errors.Join(errs...)
	}
	if h.tracker != nil {
		h.tracker.deactivateAll(context.Background())
	}
	if h.releaseLease != nil {
		h.releaseLease()
	}
	return errors.Join(errs...)
}

// finishDeferredStop keeps the single-host lease held after a timed-out Stop
// until every admitted callback has left the shared SDK actor runtime, the
// callback service has fully shut down, and a final container deactivation has
// cleared the process-wide SDK actor cache.
func (h *DaprActorHost) finishDeferredStop(ctx context.Context) {
	if h.admission != nil {
		h.admission.waitDrained()
	}
	if h.service != nil {
		for {
			err := h.service.Stop()
			if err == nil || errors.Is(err, http.ErrServerClosed) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if h.tracker != nil {
		h.tracker.deactivateAll(ctx)
	}
	if h.releaseLease != nil {
		h.releaseLease()
	}
}

type actorActivationKey struct {
	actorType   string
	transportID string
}

// actorActivationTracker records every actor container the SDK runtime creates
// for this host so Stop can explicitly deactivate them before a cold restart
// re-registers factories in the same process.
type actorActivationTracker struct {
	mu     sync.Mutex
	active map[actorActivationKey]struct{}
}

func newActorActivationTracker() *actorActivationTracker {
	return &actorActivationTracker{active: make(map[actorActivationKey]struct{})}
}

func (t *actorActivationTracker) track(actorType, transportID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.active[actorActivationKey{actorType: actorType, transportID: transportID}] = struct{}{}
}

func (t *actorActivationTracker) deactivateAll(ctx context.Context) {
	if t == nil {
		return
	}
	t.mu.Lock()
	keys := make([]actorActivationKey, 0, len(t.active))
	for key := range t.active {
		keys = append(keys, key)
	}
	t.active = make(map[actorActivationKey]struct{})
	t.mu.Unlock()
	rt := actorruntime.GetActorRuntimeInstanceContext()
	for _, key := range keys {
		_ = rt.Deactivate(ctx, key.actorType, key.transportID)
	}
}

func registerProductionActors(
	svc common.Service,
	provider daprClientProvider,
	publisher protocol.Publisher,
	adminID string,
	tracker *actorActivationTracker,
) {
	scheduler := daprReminderScheduler{provider: provider}
	svc.RegisterActorImplFactoryContext(func() actor.ServerContext {
		inner := catalog.NewSpaceCatalogActor(
			actorrt.Config[catalog.CatalogCtrl, catalog.CatalogDomain]{
				ReminderScheduler: scheduler,
				RelayPublisher:    publisher,
				TransformOutgoing: CatalogOutboxTransformer,
			},
			&catalogdomain.Logic{BootstrapAdminUserID: adminID},
		)
		return newCatalogActorServer(provider, tracker, inner)
	})
	svc.RegisterActorImplFactoryContext(func() actor.ServerContext {
		inner := space.NewSpaceActor(
			actorrt.Config[space.SpaceCtrl, space.SpaceDomain]{
				ReminderScheduler: scheduler,
				RelayPublisher:    publisher,
				TransformOutgoing: SpaceOutboxTransformer,
				BeforeSave:        assignSpaceProjectionLink,
			},
			&spacedomain.Logic{},
		)
		return newSpaceActorServer(provider, tracker, inner)
	})
	svc.RegisterActorImplFactoryContext(func() actor.ServerContext {
		inner := journal.NewEventJournalActor(
			actorrt.Config[journal.JournalCtrl, journal.JournalDomain]{
				ReminderScheduler: scheduler,
				RelayPublisher:    publisher,
			},
			&journaldomain.Logic{MaxCapacity: domain.DefaultJournalMaxCapacity},
		)
		return newJournalActorServer(provider, tracker, inner)
	})
}

// managedStateBinder records the transport-safe actor ID received from Dapr
// so the wrapper installs a state manager backed by this host's managed
// sidecar client instead of the SDK's process-wide default client.
type managedStateBinder struct {
	provider    daprClientProvider
	tracker     *actorActivationTracker
	transportID string
}

var errManagedClientUnavailable = errors.New("actorhost: dapr client is not started")

// unavailableStateManager fails every state operation instead of exposing a
// nil-client provider. The SDK activation save then fails, so no actor
// container is cached while the managed client is unavailable.
type unavailableStateManager struct{}

func (unavailableStateManager) Add(context.Context, string, any) error {
	return errManagedClientUnavailable
}

func (unavailableStateManager) Get(context.Context, string, any) error {
	return errManagedClientUnavailable
}

func (unavailableStateManager) Set(context.Context, string, any) error {
	return errManagedClientUnavailable
}

func (unavailableStateManager) SetWithTTL(context.Context, string, any, time.Duration) error {
	return errManagedClientUnavailable
}

func (unavailableStateManager) Remove(context.Context, string) error {
	return errManagedClientUnavailable
}

func (unavailableStateManager) Contains(context.Context, string) (bool, error) {
	return false, errManagedClientUnavailable
}

func (unavailableStateManager) Save(context.Context) error {
	return errManagedClientUnavailable
}

func (unavailableStateManager) Flush(context.Context) {}

func installManagedStateManager(provider daprClientProvider, actorType, transportID string) actor.StateManagerContext {
	client := provider.Client()
	if client == nil {
		return unavailableStateManager{}
	}
	return state.NewActorStateManagerContext(
		actorType,
		transportID,
		state.NewDaprStateAsyncProvider(client),
	)
}

// CatalogActorServer wraps the generated catalog actor with managed state binding.
type CatalogActorServer struct {
	*catalog.SpaceCatalogActor
	binding managedStateBinder
}

func newCatalogActorServer(provider daprClientProvider, tracker *actorActivationTracker, inner *catalog.SpaceCatalogActor) *CatalogActorServer {
	return &CatalogActorServer{SpaceCatalogActor: inner, binding: managedStateBinder{provider: provider, tracker: tracker}}
}

func (s *CatalogActorServer) SetID(id string) {
	s.binding.transportID = id
	s.binding.tracker.track(s.Type(), id)
	s.SpaceCatalogActor.SetID(decodeActorID(id))
}

func (s *CatalogActorServer) SetStateManager(actor.StateManagerContext) {
	s.SpaceCatalogActor.SetStateManager(installManagedStateManager(s.binding.provider, s.Type(), s.binding.transportID))
}

// SpaceActorServer wraps the generated space actor with managed state binding.
type SpaceActorServer struct {
	*space.SpaceActor
	binding managedStateBinder
}

func newSpaceActorServer(provider daprClientProvider, tracker *actorActivationTracker, inner *space.SpaceActor) *SpaceActorServer {
	return &SpaceActorServer{SpaceActor: inner, binding: managedStateBinder{provider: provider, tracker: tracker}}
}

func (s *SpaceActorServer) SetID(id string) {
	s.binding.transportID = id
	s.binding.tracker.track(s.Type(), id)
	s.SpaceActor.SetID(decodeActorID(id))
}

func (s *SpaceActorServer) SetStateManager(actor.StateManagerContext) {
	s.SpaceActor.SetStateManager(installManagedStateManager(s.binding.provider, s.Type(), s.binding.transportID))
}

// JournalActorServer wraps the generated journal actor with managed state binding.
type JournalActorServer struct {
	*journal.EventJournalActor
	binding managedStateBinder
}

func newJournalActorServer(provider daprClientProvider, tracker *actorActivationTracker, inner *journal.EventJournalActor) *JournalActorServer {
	return &JournalActorServer{EventJournalActor: inner, binding: managedStateBinder{provider: provider, tracker: tracker}}
}

func (s *JournalActorServer) SetID(id string) {
	s.binding.transportID = id
	s.binding.tracker.track(s.Type(), id)
	s.EventJournalActor.SetID(decodeActorID(id))
}

func (s *JournalActorServer) SetStateManager(actor.StateManagerContext) {
	s.EventJournalActor.SetStateManager(installManagedStateManager(s.binding.provider, s.Type(), s.binding.transportID))
}

var _ relay.ActorInvoker = (*daprClientInvoker)(nil)
var _ actorrt.ReminderScheduler = daprReminderScheduler{}
var _ actor.ServerContext = (*CatalogActorServer)(nil)
var _ actor.ReminderCallee = (*CatalogActorServer)(nil)
var _ actor.ServerContext = (*SpaceActorServer)(nil)
var _ actor.ReminderCallee = (*SpaceActorServer)(nil)
var _ actor.ServerContext = (*JournalActorServer)(nil)
var _ actor.ReminderCallee = (*JournalActorServer)(nil)
