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
	actorerr "github.com/dapr/go-sdk/actor/error"
	"github.com/dapr/go-sdk/actor/state"
	daprclient "github.com/dapr/go-sdk/client"
	"github.com/dapr/go-sdk/service/common"

	depgatert "github.com/lonegunmanb/sofa/nib/actor/depgate/runtime"
	genregistry "github.com/lonegunmanb/sofa/nib/actor/gen/registry"
	gentask "github.com/lonegunmanb/sofa/nib/actor/gen/task"
	"github.com/lonegunmanb/sofa/nib/actor/registry"
	nibrelay "github.com/lonegunmanb/sofa/nib/actor/relay"
	nibdaprhost "github.com/lonegunmanb/sofa/nib/daprhost"
	nibprotocol "github.com/lonegunmanb/sofa/nib/protocol"
	"github.com/lonegunmanb/sofa/nib/sched"
	nibserver "github.com/lonegunmanb/sofa/nib/server"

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
	// EnableEmbeddedNib mounts nib's Dapr components and (with
	// ExtraServiceRegistrar) its actors on this single host.
	EnableEmbeddedNib bool
	// ExtraServiceRegistrar mounts additional actor factories and PubSub
	// subscriptions on the host's callback service before it starts.
	ExtraServiceRegistrar HostServiceRegistrar
	// BeforeStop runs first during Stop, before embedded nib cleanup and actor
	// deactivation, so callers can drain workers while daprd is still up.
	BeforeStop func(context.Context) error
}

// HostServiceRegistrar mounts additional services (nib actors and PubSub
// subscriptions) onto the single Dapr callback service before it starts.
type HostServiceRegistrar = func(svc common.Service, provider func() daprclient.Client) (cleanup func(context.Context) error, err error)

// EmbeddedNibOptions configures the nib actors mounted by
// EmbeddedNibServiceRegistrar.
type EmbeddedNibOptions struct {
	BaseContext       func() context.Context
	SchedulerAlg      sched.ScoringStrategy
	TerminalNotifier  gentask.TerminalNotifier
	ReadinessNotifier gentask.ReadinessNotifier
	JournalNotifier   gentask.JournalNotifier
	WorkerEventsTopic string
}

type DaprActorHost struct {
	manager        *daprhost.Manager
	invoker        relay.ActorInvoker
	bus            *relay.InMemoryBus
	service        common.Service
	tracker        *actorActivationTracker
	relayAdmission *callbackAdmission
	actorAdmission *callbackAdmission
	beforeStop     func(context.Context) error
	extraCleanup   func(context.Context) error
	releaseLease   func()

	// Test seams for ordered teardown assertions.
	processStop func(context.Context) error
	serviceStop func() error

	teardown     hostTeardown
	stopMu       sync.Mutex
	stopStarted  bool
	deferStarted bool
	teardownDone chan struct{}
	stopComplete bool
	finalStopErr error
}

type hostTeardown struct {
	mu            sync.Mutex
	beforeDone    bool
	relayDrained  bool
	actorDrained  bool
	cleanupDone   bool
	trackerDone   bool
	serviceDone   bool
	busDone       bool
	processDone   bool
	leaseDone     bool
	permanentErrs []error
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
	if err := validateHostOptions(opts); err != nil {
		return nil, err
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
		EnableEmbeddedNib:     opts.EnableEmbeddedNib,
	})
	if err != nil {
		return nil, fmt.Errorf("actorhost: create dapr manager: %w", err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", appPort)
	invoker := &daprClientInvoker{provider: mgr}
	bus := relay.NewInMemoryBus(invoker, relay.BusOptions{})
	tracker := newActorActivationTracker()
	relayAdmission := newCallbackAdmission(mgr)
	actorAdmission := newCallbackAdmission(mgr)
	svc, extraCleanup, err := startHostCallbackService(
		ctx,
		addr,
		mgr,
		bus,
		opts.BootstrapAdminUserID,
		tracker,
		relayAdmission,
		actorAdmission,
		opts.ExtraServiceRegistrar,
	)
	if err != nil {
		_ = bus.Close()
		return nil, err
	}
	if _, err := mgr.Start(ctx); err != nil {
		_ = svc.Stop()
		if extraCleanup != nil {
			_ = extraCleanup(context.Background())
		}
		tracker.deactivateAll(context.Background())
		_ = bus.Close()
		return nil, fmt.Errorf("actorhost: start dapr manager: %w", err)
	}
	host := &DaprActorHost{
		manager:        mgr,
		invoker:        invoker,
		bus:            bus,
		service:        svc,
		tracker:        tracker,
		relayAdmission: relayAdmission,
		actorAdmission: actorAdmission,
		beforeStop:     opts.BeforeStop,
		extraCleanup:   extraCleanup,
		releaseLease:   releaseLease,
	}
	leaseHeld = false
	return host, nil
}

func validateHostOptions(opts HostOptions) error {
	if strings.TrimSpace(opts.StateDir) == "" {
		if opts.EnableEmbeddedNib {
			return errors.New("actorhost: EnableEmbeddedNib requires a StateDir")
		}
		return errors.New("actorhost: StateDir is required")
	}
	if opts.EnableEmbeddedNib && opts.ExtraServiceRegistrar == nil {
		return errors.New("actorhost: EnableEmbeddedNib requires ExtraServiceRegistrar")
	}
	return nil
}

func startHostCallbackService(
	ctx context.Context,
	addr string,
	mgr *daprhost.Manager,
	bus *relay.InMemoryBus,
	adminID string,
	tracker *actorActivationTracker,
	relayAdmission *callbackAdmission,
	actorAdmission *callbackAdmission,
	registrar HostServiceRegistrar,
) (*hostCallbackService, func(context.Context) error, error) {
	svc, cleanup, err := newHostCallbackService(
		addr,
		mgr.AppAPIToken(),
		mgr,
		bus,
		adminID,
		tracker,
		relayAdmission,
		actorAdmission,
		registrar,
	)
	if err != nil {
		return nil, nil, err
	}
	callbackErr := make(chan error, 1)
	go func() {
		callbackErr <- svc.Start()
	}()
	if err := waitForCallback(ctx, addr, callbackErr); err != nil {
		_ = svc.Stop()
		if cleanup != nil {
			_ = cleanup(context.Background())
		}
		return nil, nil, err
	}
	return svc, cleanup, nil
}

func newHostCallbackService(
	addr string,
	appAPIToken string,
	provider daprClientProvider,
	bus *relay.InMemoryBus,
	adminID string,
	tracker *actorActivationTracker,
	relayAdmission *callbackAdmission,
	actorAdmission *callbackAdmission,
	registrar HostServiceRegistrar,
) (*hostCallbackService, func(context.Context) error, error) {
	svc := newHostCallbackServiceImpl(addr, appAPIToken, provider, relayAdmission, actorAdmission)
	registerProductionActors(svc, provider, bus, adminID, tracker)
	bindTrackerToService(tracker, svc)
	var cleanup func(context.Context) error
	if registrar != nil {
		var clientProvider func() daprclient.Client
		if provider != nil {
			clientProvider = provider.Client
		}
		registeredCleanup, err := registrar(svc, clientProvider)
		if err != nil {
			return nil, nil, fmt.Errorf("actorhost: register extra services: %w", err)
		}
		cleanup = registeredCleanup
	}
	return svc, cleanup, nil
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
	if g.closing || g.provider == nil || g.provider.Client() == nil {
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
	if g.active == 0 {
		g.mu.Unlock()
		return nil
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
	h.stopMu.Lock()
	if !h.stopStarted {
		h.stopStarted = true
		h.teardownDone = make(chan struct{})
		h.stopMu.Unlock()
		return h.runStop(ctx)
	}
	if h.stopComplete {
		err := h.finalStopErr
		h.stopMu.Unlock()
		return err
	}
	done := h.teardownDone
	h.stopMu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		h.stopMu.Lock()
		defer h.stopMu.Unlock()
		return h.finalStopErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

const deferredTeardownTimeout = 30 * time.Second

func (h *DaprActorHost) runStop(ctx context.Context) error {
	if err := h.runBeforeStop(ctx); err != nil {
		h.recordTeardownErr(fmt.Errorf("actorhost: before stop: %w", err))
	}
	if err := h.drainRelay(ctx); err != nil {
		drainErr := fmt.Errorf("actorhost: drain relay callbacks: %w", err)
		h.scheduleDeferredStop()
		return errors.Join(drainErr, h.teardownErr())
	}
	if err := h.drainActors(ctx); err != nil {
		drainErr := fmt.Errorf("actorhost: drain actor callbacks: %w", err)
		h.scheduleDeferredStop()
		return errors.Join(drainErr, h.teardownErr())
	}
	teardownCtx, cancel := context.WithTimeout(context.Background(), deferredTeardownTimeout)
	defer cancel()
	if err := h.runRemainingTeardown(teardownCtx); err != nil {
		h.scheduleDeferredStop()
		return errors.Join(err, h.teardownErr())
	}
	h.completeTeardown()
	return h.teardownErr()
}

func (h *DaprActorHost) runBeforeStop(ctx context.Context) error {
	h.teardown.mu.Lock()
	if h.teardown.beforeDone {
		h.teardown.mu.Unlock()
		return nil
	}
	h.teardown.beforeDone = true
	h.teardown.mu.Unlock()
	if h.beforeStop == nil {
		return nil
	}
	return h.beforeStop(ctx)
}

func (h *DaprActorHost) drainRelay(ctx context.Context) error {
	h.teardown.mu.Lock()
	if h.teardown.relayDrained {
		h.teardown.mu.Unlock()
		return nil
	}
	h.teardown.mu.Unlock()
	if h.relayAdmission == nil {
		h.teardown.mu.Lock()
		h.teardown.relayDrained = true
		h.teardown.mu.Unlock()
		return nil
	}
	if err := h.relayAdmission.stopAndDrain(ctx); err != nil {
		return err
	}
	h.teardown.mu.Lock()
	h.teardown.relayDrained = true
	h.teardown.mu.Unlock()
	return nil
}

func (h *DaprActorHost) drainActors(ctx context.Context) error {
	h.teardown.mu.Lock()
	if h.teardown.actorDrained {
		h.teardown.mu.Unlock()
		return nil
	}
	h.teardown.mu.Unlock()
	if h.actorAdmission == nil {
		h.teardown.mu.Lock()
		h.teardown.actorDrained = true
		h.teardown.mu.Unlock()
		return nil
	}
	if err := h.actorAdmission.stopAndDrain(ctx); err != nil {
		return err
	}
	h.teardown.mu.Lock()
	h.teardown.actorDrained = true
	h.teardown.mu.Unlock()
	return nil
}

func (h *DaprActorHost) runRemainingTeardown(ctx context.Context) error {
	h.teardown.mu.Lock()
	cleanupDone := h.teardown.cleanupDone
	h.teardown.mu.Unlock()
	if !cleanupDone {
		h.teardown.mu.Lock()
		h.teardown.cleanupDone = true
		h.teardown.mu.Unlock()
		if h.extraCleanup != nil {
			if err := h.extraCleanup(ctx); err != nil {
				h.recordTeardownErr(fmt.Errorf("actorhost: cleanup embedded nib: %w", err))
			}
		}
	}

	h.teardown.mu.Lock()
	trackerDone := h.teardown.trackerDone
	h.teardown.mu.Unlock()
	if !trackerDone {
		h.teardown.mu.Lock()
		h.teardown.trackerDone = true
		h.teardown.mu.Unlock()
		if h.tracker != nil {
			h.tracker.deactivateAll(ctx)
		}
	}

	h.teardown.mu.Lock()
	serviceDone := h.teardown.serviceDone
	h.teardown.mu.Unlock()
	if !serviceDone {
		if err := h.stopCallbackService(); err != nil {
			return fmt.Errorf("actorhost: stop callback service: %w", err)
		}
		h.teardown.mu.Lock()
		h.teardown.serviceDone = true
		h.teardown.mu.Unlock()
	}

	h.teardown.mu.Lock()
	busDone := h.teardown.busDone
	h.teardown.mu.Unlock()
	if !busDone {
		h.teardown.mu.Lock()
		h.teardown.busDone = true
		h.teardown.mu.Unlock()
		if h.bus != nil {
			if err := h.bus.Close(); err != nil {
				h.recordTeardownErr(fmt.Errorf("actorhost: close relay bus: %w", err))
			}
		}
	}

	h.teardown.mu.Lock()
	processDone := h.teardown.processDone
	h.teardown.mu.Unlock()
	if !processDone {
		h.teardown.mu.Lock()
		h.teardown.processDone = true
		h.teardown.mu.Unlock()
		if err := h.stopProcess(ctx); err != nil {
			h.recordTeardownErr(fmt.Errorf("actorhost: stop dapr manager: %w", err))
		}
	}

	h.teardown.mu.Lock()
	leaseDone := h.teardown.leaseDone
	h.teardown.mu.Unlock()
	if !leaseDone {
		h.teardown.mu.Lock()
		h.teardown.leaseDone = true
		h.teardown.mu.Unlock()
		if h.releaseLease != nil {
			h.releaseLease()
		}
	}
	return nil
}

func (h *DaprActorHost) stopCallbackService() error {
	if h.serviceStop != nil {
		err := h.serviceStop()
		if err == nil || errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
	if h.service == nil {
		return nil
	}
	err := h.service.Stop()
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (h *DaprActorHost) stopProcess(ctx context.Context) error {
	if h.processStop != nil {
		return h.processStop(ctx)
	}
	if h.manager != nil {
		return h.manager.Stop(ctx)
	}
	return nil
}

func (h *DaprActorHost) scheduleDeferredStop() {
	h.stopMu.Lock()
	if h.deferStarted {
		h.stopMu.Unlock()
		return
	}
	h.deferStarted = true
	h.stopMu.Unlock()
	go h.finishDeferredStop()
}

// finishDeferredStop owns the remaining ordered teardown after Stop's caller
// deadline expires. The single-host lease stays held until every admitted
// callback has drained, cleanup and deactivation ran with the manager client
// still live, the callback service shut down, daprd/scheduler stopped, and the
// lease was released.
func (h *DaprActorHost) finishDeferredStop() {
	if err := h.drainRelay(context.Background()); err != nil {
		h.recordTeardownErr(fmt.Errorf("actorhost: drain relay callbacks: %w", err))
	}
	if err := h.drainActors(context.Background()); err != nil {
		h.recordTeardownErr(fmt.Errorf("actorhost: drain actor callbacks: %w", err))
	}
	for {
		ctx, cancel := context.WithTimeout(context.Background(), deferredTeardownTimeout)
		err := h.runRemainingTeardown(ctx)
		cancel()
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.completeTeardown()
}

func (h *DaprActorHost) completeTeardown() {
	h.stopMu.Lock()
	if h.stopComplete {
		h.stopMu.Unlock()
		return
	}
	h.stopComplete = true
	h.finalStopErr = h.teardownErr()
	done := h.teardownDone
	h.stopMu.Unlock()
	if done != nil {
		close(done)
	}
}

func (h *DaprActorHost) recordTeardownErr(err error) {
	if err == nil {
		return
	}
	h.teardown.mu.Lock()
	h.teardown.permanentErrs = append(h.teardown.permanentErrs, err)
	h.teardown.mu.Unlock()
}

func (h *DaprActorHost) teardownErr() error {
	h.teardown.mu.Lock()
	defer h.teardown.mu.Unlock()
	errs := make([]error, len(h.teardown.permanentErrs))
	copy(errs, h.teardown.permanentErrs)
	return errors.Join(errs...)
}

type actorActivationKey struct {
	actorType   string
	transportID string
}

// actorActivationTracker records every actor container the SDK runtime creates
// for this host so Stop can explicitly deactivate them before a cold restart
// re-registers factories in the same process.
type actorActivationTracker struct {
	mu         sync.Mutex
	active     map[actorActivationKey]struct{}
	deactivate func(context.Context, string, string) actorerr.ActorErr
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

func (t *actorActivationTracker) bindDeactivator(fn func(context.Context, string, string) actorerr.ActorErr) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.deactivate = fn
	t.mu.Unlock()
}

type sessionActorDeactivator interface {
	deactivateSessionActor(context.Context, string, string) actorerr.ActorErr
}

func bindTrackerToService(tracker *actorActivationTracker, svc common.Service) {
	if tracker == nil {
		return
	}
	if deactivator, ok := svc.(sessionActorDeactivator); ok {
		tracker.bindDeactivator(deactivator.deactivateSessionActor)
	}
}

func (t *actorActivationTracker) deactivateAll(ctx context.Context) {
	if t == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t.mu.Lock()
	keys := make([]actorActivationKey, 0, len(t.active))
	for key := range t.active {
		keys = append(keys, key)
	}
	t.active = make(map[actorActivationKey]struct{})
	deactivate := t.deactivate
	t.mu.Unlock()
	if deactivate == nil {
		return
	}
	for _, key := range keys {
		_ = deactivate(ctx, key.actorType, key.transportID)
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
		srv := &CatalogActorServer{binding: managedStateBinder{provider: provider, tracker: tracker}}
		srv.SpaceCatalogActor = catalog.NewSpaceCatalogActor(
			actorrt.Config[catalog.CatalogCtrl, catalog.CatalogDomain]{
				ReminderScheduler: scheduler,
				RelayPublisher:    publisher,
				TransformOutgoing: CatalogOutboxTransformer,
			},
			&catalogdomain.Logic{BootstrapAdminUserID: adminID},
		)
		return srv
	})
	svc.RegisterActorImplFactoryContext(func() actor.ServerContext {
		srv := &SpaceActorServer{binding: managedStateBinder{provider: provider, tracker: tracker}}
		srv.SpaceActor = space.NewSpaceActor(
			actorrt.Config[space.SpaceCtrl, space.SpaceDomain]{
				ReminderScheduler: scheduler,
				RelayPublisher:    publisher,
				TransformOutgoing: SpaceOutboxTransformer,
			},
			&spacedomain.Logic{},
		)
		return srv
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

// EmbeddedNibServiceRegistrar merges nib's TaskActor, ProcessRegistryActor and
// DependencyGateActor plus the sofa-pubsub relay subscriptions into the single
// erya DaprActorHost callback service. The returned cleanup deactivates every
// nib actor container activated through this host and shuts the relay bus down
// so a cold restart cannot reuse a stale process-wide SDK ClientProvider.
func EmbeddedNibServiceRegistrar(opts EmbeddedNibOptions) HostServiceRegistrar {
	return func(svc common.Service, provider func() daprclient.Client) (func(context.Context) error, error) {
		if svc == nil {
			return nil, errors.New("actorhost: embedded nib registrar requires a dapr service")
		}
		wiring, err := newEmbeddedNibWiring(opts, provider)
		if err != nil {
			return nil, err
		}
		registerEmbeddedNibActors(svc, provider, opts, wiring)
		bindTrackerToService(wiring.tracker, svc)
		if err := subscribeEmbeddedNibRelayTopics(svc, wiring.bus); err != nil {
			wiring.bus.Shutdown()
			return nil, err
		}
		var cleanupOnce sync.Once
		cleanup := func(ctx context.Context) error {
			cleanupOnce.Do(func() {
				if ctx == nil {
					ctx = context.Background()
				}
				wiring.tracker.deactivateAll(ctx)
				wiring.bus.Shutdown()
			})
			return nil
		}
		return cleanup, nil
	}
}

type embeddedNibWiring struct {
	tracker   *actorActivationTracker
	publisher *nibserver.DaprEventPublisher
	invoker   *nibserver.DaprActorInvoker
	bus       *nibrelay.DaprRelayBus
	reminders *nibserver.DaprReminderScheduler
}

func newEmbeddedNibWiring(opts EmbeddedNibOptions, provider func() daprclient.Client) (*embeddedNibWiring, error) {
	publisher := &nibserver.DaprEventPublisher{ClientProvider: provider}
	invoker := &nibserver.DaprActorInvoker{ClientProvider: provider}
	var eventProvider func() nibrelay.EventPublisher
	if provider != nil {
		eventProvider = func() nibrelay.EventPublisher { return publisher }
	}
	bus, err := nibrelay.NewDaprRelayBus(eventProvider, invoker)
	if err != nil {
		return nil, fmt.Errorf("actorhost: create nib relay bus: %w", err)
	}
	return &embeddedNibWiring{
		tracker:   newActorActivationTracker(),
		publisher: publisher,
		invoker:   invoker,
		bus:       bus,
		reminders: &nibserver.DaprReminderScheduler{ClientProvider: provider},
	}, nil
}

func registerEmbeddedNibActors(svc common.Service, provider func() daprclient.Client, opts EmbeddedNibOptions, wiring *embeddedNibWiring) {
	beat, suspect, probe, deadThreshold := registry.LivenessDefaultsFromEnv()
	workerEventsTopic := strings.TrimSpace(opts.WorkerEventsTopic)
	if workerEventsTopic == "" {
		workerEventsTopic = registry.DefaultWorkerEventsTopic
	}
	svc.RegisterActorImplFactoryContext(func() actor.ServerContext {
		return &NibProcessRegistryActorServer{
			ProcessRegistryActor: genregistry.NewProcessRegistryActor(genregistry.Options{
				ClientProvider:    provider,
				ReminderScheduler: wiring.reminders,
				RelayPublisher:    wiring.bus,
				SchedulerAlg:      opts.SchedulerAlg,
				HeartbeatInterval: beat,
				SuspectTimeout:    suspect,
				ProbeInterval:     probe,
				DeadThreshold:     deadThreshold,
				BaseContext:       opts.BaseContext,
				EventPublisher:    wiring.publisher,
				PubSubName:        daprhost.NibPubSubName,
				WorkerEventsTopic: workerEventsTopic,
			}),
			tracker: wiring.tracker,
		}
	})
	svc.RegisterActorImplFactoryContext(func() actor.ServerContext {
		return &NibTaskActorServer{
			TaskActor: gentask.NewTaskActor(gentask.Options{
				ClientProvider:        provider,
				ReminderScheduler:     wiring.reminders,
				Releaser:              gentask.InvokerClaimReleaser{Invoker: wiring.invoker},
				RelayPublisher:        wiring.bus,
				TerminalNotifier:      opts.TerminalNotifier,
				ReadinessNotifier:     opts.ReadinessNotifier,
				JournalNotifier:       opts.JournalNotifier,
				HasDaprClient:         provider != nil,
				SuppressNonDaprOutbox: true,
				BaseContext:           opts.BaseContext,
			}),
			tracker: wiring.tracker,
		}
	})
	svc.RegisterActorImplFactoryContext(func() actor.ServerContext {
		return &NibDependencyGateActorServer{
			DependencyGateActor: depgatert.NewDependencyGateActor(depgatert.Options{}),
			provider:            provider,
			tracker:             wiring.tracker,
		}
	})
}

func subscribeEmbeddedNibRelayTopics(svc common.Service, bus *nibrelay.DaprRelayBus) error {
	subscriptions := []struct {
		topic   string
		route   string
		handler common.TopicEventHandler
	}{
		{topic: nibprotocol.TopicActorBus, route: "/pubsub/nib-actor-bus", handler: bus.HandleOutboxEvent},
		{topic: nibprotocol.TopicActorWake, route: "/pubsub/nib-actor-wake", handler: bus.HandleWakeEvent},
	}
	for _, sub := range subscriptions {
		if err := svc.AddTopicEventHandler(&common.Subscription{
			PubsubName: daprhost.NibPubSubName,
			Topic:      sub.topic,
			Route:      sub.route,
		}, sub.handler); err != nil {
			return fmt.Errorf("actorhost: subscribe nib topic %q: %w", sub.topic, err)
		}
	}
	return nil
}

// NibTaskActorServer wraps nib's TaskActor with activation tracking so the
// host can deactivate it before releasing the single-host lease.
type NibTaskActorServer struct {
	*gentask.TaskActor
	tracker *actorActivationTracker
}

func (a *NibTaskActorServer) SetID(id string) {
	a.tracker.track(a.Type(), id)
	a.TaskActor.SetID(id)
}

// NibProcessRegistryActorServer wraps nib's ProcessRegistryActor with
// activation tracking.
type NibProcessRegistryActorServer struct {
	*genregistry.ProcessRegistryActor
	tracker *actorActivationTracker
}

func (a *NibProcessRegistryActorServer) SetID(id string) {
	a.tracker.track(a.Type(), id)
	a.ProcessRegistryActor.SetID(id)
}

// NibDependencyGateActorServer wraps nib's DependencyGateActor and binds the
// rollback-safe nib state manager whenever a Dapr client is available.
type NibDependencyGateActorServer struct {
	*depgatert.DependencyGateActor
	provider             func() daprclient.Client
	tracker              *actorActivationTracker
	fallbackStateManager actor.StateManagerContext
}

func (a *NibDependencyGateActorServer) SetID(id string) {
	a.tracker.track(a.Type(), id)
	a.DependencyGateActor.SetID(id)
	if a.fallbackStateManager != nil {
		a.installNibStateManager(a.fallbackStateManager)
	}
}

func (a *NibDependencyGateActorServer) SetStateManager(sm actor.StateManagerContext) {
	a.fallbackStateManager = sm
	a.installNibStateManager(sm)
}

func (a *NibDependencyGateActorServer) installNibStateManager(sm actor.StateManagerContext) {
	if a.provider != nil && a.ID() != "" {
		if c := a.provider(); c != nil {
			if bound := nibdaprhost.NewActorStateManager(a.Type(), a.ID(), c); bound != nil {
				a.DependencyGateActor.SetStateManager(bound)
				return
			}
		}
	}
	a.DependencyGateActor.SetStateManager(sm)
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
	binding   managedStateBinder
	snapshots catalogSnapshotCache

	migrateMu      sync.Mutex
	outboxMigrated bool
}

func (s *CatalogActorServer) SetID(id string) {
	s.binding.transportID = id
	s.binding.tracker.track(s.Type(), id)
	s.SpaceCatalogActor.SetID(decodeActorID(id))
	s.snapshots.reset()
	s.resetOutboxMigration()
}

func (s *CatalogActorServer) SetStateManager(actor.StateManagerContext) {
	inner := installManagedStateManager(s.binding.provider, s.Type(), s.binding.transportID)
	s.SpaceCatalogActor.SetStateManager(newPublishingStateManager[catalog.CatalogCtrl, catalog.CatalogDomain](
		inner,
		func(dom catalog.CatalogDomain) {
			s.snapshots.publish(decodeActorID(s.binding.transportID), dom.State)
		},
	))
	s.snapshots.reset()
	s.resetOutboxMigration()
	_ = s.migrateLegacyOutbox(context.Background())
}

func (s *CatalogActorServer) resetOutboxMigration() {
	s.migrateMu.Lock()
	s.outboxMigrated = false
	s.migrateMu.Unlock()
}

func (s *CatalogActorServer) migrateLegacyOutbox(ctx context.Context) error {
	s.migrateMu.Lock()
	defer s.migrateMu.Unlock()
	if s.outboxMigrated {
		return nil
	}
	if err := migrateRetiredOutbox(ctx, s.GetStateManager()); err != nil {
		return err
	}
	s.outboxMigrated = true
	return nil
}

func (s *CatalogActorServer) ApplyCatalogCommand(ctx context.Context, req catalog.CatalogCommandReq) (*catalog.CatalogCommandResp, error) {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return nil, err
	}
	resp, err := s.SpaceCatalogActor.ApplyCatalogCommand(ctx, req)
	if err != nil {
		s.snapshots.invalidate(decodeActorID(s.binding.transportID))
	}
	return resp, err
}

func (s *CatalogActorServer) SyncFootprint(ctx context.Context, req catalog.SyncFootprintReq) (*catalog.SyncFootprintResp, error) {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return nil, err
	}
	resp, err := s.SpaceCatalogActor.SyncFootprint(ctx, req)
	if err != nil {
		s.snapshots.invalidate(decodeActorID(s.binding.transportID))
	}
	return resp, err
}

func (s *CatalogActorServer) GetCatalogSnapshot(ctx context.Context, req catalog.GetCatalogReq) (*catalog.GetCatalogResp, error) {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return nil, err
	}
	id := decodeActorID(s.binding.transportID)
	return s.snapshots.query(id, func() (*catalog.GetCatalogResp, error) {
		return s.SpaceCatalogActor.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	}, req)
}

func (s *CatalogActorServer) AckOutbox(ctx context.Context, req *protocol.AckOutboxReq) (*protocol.AckOutboxResp, error) {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return nil, err
	}
	return s.SpaceCatalogActor.AckOutbox(ctx, req)
}

func (s *CatalogActorServer) DispatchReminder(ctx context.Context, reminderName string) error {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return err
	}
	return s.SpaceCatalogActor.DispatchReminder(ctx, reminderName)
}

func (s *CatalogActorServer) ReminderCall(reminderName string, state []byte, dueTime string, period string) {
	_ = s.migrateLegacyOutbox(context.Background())
	s.SpaceCatalogActor.ReminderCall(reminderName, state, dueTime, period)
}

// SpaceActorServer wraps the generated space actor with managed state binding.
type SpaceActorServer struct {
	*space.SpaceActor
	binding   managedStateBinder
	snapshots spaceSnapshotCache

	migrateMu      sync.Mutex
	outboxMigrated bool
}

func (s *SpaceActorServer) SetID(id string) {
	s.binding.transportID = id
	s.binding.tracker.track(s.Type(), id)
	s.SpaceActor.SetID(decodeActorID(id))
	s.snapshots.reset()
	s.resetOutboxMigration()
}

func (s *SpaceActorServer) SetStateManager(actor.StateManagerContext) {
	inner := installManagedStateManager(s.binding.provider, s.Type(), s.binding.transportID)
	s.SpaceActor.SetStateManager(newPublishingStateManager[space.SpaceCtrl, space.SpaceDomain](
		inner,
		func(dom space.SpaceDomain) {
			s.snapshots.publish(decodeActorID(s.binding.transportID), dom)
		},
	))
	s.snapshots.reset()
	s.resetOutboxMigration()
	_ = s.migrateLegacyOutbox(context.Background())
}

func (s *SpaceActorServer) resetOutboxMigration() {
	s.migrateMu.Lock()
	s.outboxMigrated = false
	s.migrateMu.Unlock()
}

func (s *SpaceActorServer) migrateLegacyOutbox(ctx context.Context) error {
	s.migrateMu.Lock()
	defer s.migrateMu.Unlock()
	if s.outboxMigrated {
		return nil
	}
	if err := migrateRetiredOutbox(ctx, s.GetStateManager()); err != nil {
		return err
	}
	s.outboxMigrated = true
	return nil
}

func (s *SpaceActorServer) ApplyMutation(ctx context.Context, req space.ApplyMutationReq) (*space.ApplyMutationResp, error) {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return nil, err
	}
	resp, err := s.SpaceActor.ApplyMutation(ctx, req)
	if err != nil {
		s.snapshots.invalidate(decodeActorID(s.binding.transportID))
	}
	return resp, err
}

func (s *SpaceActorServer) ReviewPending(ctx context.Context, req space.ReviewPendingReq) (*space.ReviewPendingResp, error) {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return nil, err
	}
	resp, err := s.SpaceActor.ReviewPending(ctx, req)
	if err != nil {
		s.snapshots.invalidate(decodeActorID(s.binding.transportID))
	}
	return resp, err
}

func (s *SpaceActorServer) RollbackBotBatch(ctx context.Context, req space.RollbackBotReq) (*space.RollbackBotResp, error) {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return nil, err
	}
	resp, err := s.SpaceActor.RollbackBotBatch(ctx, req)
	if err != nil {
		s.snapshots.invalidate(decodeActorID(s.binding.transportID))
	}
	return resp, err
}

func (s *SpaceActorServer) QuerySpace(ctx context.Context, req space.QuerySpaceReq) (*space.QuerySpaceResp, error) {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return nil, err
	}
	id := decodeActorID(s.binding.transportID)
	return s.snapshots.query(id, func() (*space.QuerySpaceResp, error) {
		return s.SpaceActor.QuerySpace(ctx, space.QuerySpaceReq{Kind: space.QueryRawState, SpacePath: req.SpacePath})
	}, req)
}

func (s *SpaceActorServer) AckOutbox(ctx context.Context, req *protocol.AckOutboxReq) (*protocol.AckOutboxResp, error) {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return nil, err
	}
	return s.SpaceActor.AckOutbox(ctx, req)
}

func (s *SpaceActorServer) DispatchReminder(ctx context.Context, reminderName string) error {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return err
	}
	return s.SpaceActor.DispatchReminder(ctx, reminderName)
}

func (s *SpaceActorServer) ReminderCall(reminderName string, state []byte, dueTime string, period string) {
	_ = s.migrateLegacyOutbox(context.Background())
	s.SpaceActor.ReminderCall(reminderName, state, dueTime, period)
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
