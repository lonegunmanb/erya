package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	daprclient "github.com/dapr/go-sdk/client"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/daprhost"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/spf13/cobra"
)

const (
	serverDefaultListenAddr     = "127.0.0.1:8080"
	serverDefaultStateDir       = "./.erya-data"
	serverDefaultStore          = "sqlite"
	serverDefaultBootstrapAdmin = "user:admin"
	serverDefaultEventPoll      = 100 * time.Millisecond
	serverDefaultSearchPoll     = 200 * time.Millisecond
	serverReadHeaderTimeout     = 10 * time.Second
	serverIdleTimeout           = 60 * time.Second
	serverShutdownTimeout       = 10 * time.Second
	serverStorePostgres         = "postgresql"
	serverWebSocketPath         = "/api/v1/ws"
	serverEventStreamPath       = "/api/v1/events/stream"
	serverIndexerBackoffInitial = 100 * time.Millisecond
	serverIndexerBackoffMax     = 5 * time.Second

	envServerListen            = "ERYA_LISTEN"
	envServerAllowNonLoopback  = "ERYA_ALLOW_NON_LOOPBACK"
	envServerAllowUnauthRemote = "ERYA_ALLOW_UNAUTHENTICATED_REMOTE"
	envServerAuthToken         = "ERYA_SERVER_AUTH_TOKEN" //nolint:gosec // Environment variable name, not a credential value.
	envServerInMemory          = "ERYA_IN_MEMORY"
	envServerStateDir          = "ERYA_STATE_DIR"
	envServerStore             = "ERYA_STORE"
	envServerPostgresDSN       = "ERYA_POSTGRES_DSN"
	envServerBootstrapAdmin    = "ERYA_BOOTSTRAP_ADMIN"
	envServerSearchDB          = "ERYA_SEARCH_DB"
	envServerDisableSearch     = "ERYA_DISABLE_SEARCH"
	envServerEventPoll         = "ERYA_EVENT_POLL_INTERVAL"
	envServerSearchPoll        = "ERYA_SEARCH_POLL_INTERVAL"
	envServerDaprdBin          = "ERYA_DAPRD_BIN"
	envServerSchedulerBin      = "ERYA_SCHEDULER_BIN"
	envServerTLSCert           = "ERYA_SERVER_TLS_CERT"
	envServerTLSKey            = "ERYA_SERVER_TLS_KEY"
	envServerPublicOrigin      = "ERYA_SERVER_PUBLIC_ORIGIN"
	envServerTrustedProxies    = "ERYA_SERVER_TRUSTED_PROXIES"
)

var startDaprActorHost = actorhost.StartDaprActorHost

type serverOptions struct {
	ListenAddr                 string
	AllowNonLoopback           bool
	AllowUnauthenticatedRemote bool
	AuthToken                  string
	InMemory                   bool
	StateDir                   string
	Store                      string
	PostgresDSN                string
	BootstrapAdmin             string
	SearchDB                   string
	DisableSearch              bool
	EventPollInterval          time.Duration
	SearchPollInterval         time.Duration
	DaprdBin                   string
	SchedulerBin               string
	TLSCert                    string
	TLSKey                     string
	PublicOrigin               string
	TrustedProxies             []string
}

func newServerCmd(rt *Runtime) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "server",
		Short: "Run the erya control-plane daemon",
		Args:  noPositionalArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts, err := resolveServerOptions(cmd, os.Getenv)
			if err != nil {
				return err
			}
			return rt.runServer(cmd, opts)
		},
	}
	registerServerFlags(cmd)
	return cmd
}

func registerServerFlags(cmd *cobra.Command) {
	flags := cmd.Flags()
	flags.String("listen", serverDefaultListenAddr, "HTTP listen address (env ERYA_LISTEN)")
	flags.Bool("allow-non-loopback", false, "allow binding a non-loopback address (env ERYA_ALLOW_NON_LOOPBACK)")
	flags.Bool("allow-unauthenticated-remote", false, "allow remote listen without auth-token (env ERYA_ALLOW_UNAUTHENTICATED_REMOTE)")
	flags.String("auth-token", "", "require an exact bearer token on /api/v1/* (env ERYA_SERVER_AUTH_TOKEN)")
	flags.Bool("in-memory", false, "run on the in-memory actor cluster (env ERYA_IN_MEMORY)")
	flags.String("state-dir", serverDefaultStateDir, "Dapr actor state directory (env ERYA_STATE_DIR)")
	flags.String("store", serverDefaultStore, "state store backend: sqlite or postgresql (env ERYA_STORE)")
	flags.String("postgres-dsn", "", "PostgreSQL connection string for --store postgresql (env ERYA_POSTGRES_DSN)")
	flags.String("bootstrap-admin", serverDefaultBootstrapAdmin, "bootstrap admin user identity (env ERYA_BOOTSTRAP_ADMIN)")
	flags.String("search-db", "", "SQLite FTS5 search database path (env ERYA_SEARCH_DB)")
	flags.Bool("disable-search", false, "disable the search projection indexer (env ERYA_DISABLE_SEARCH)")
	flags.Duration("event-poll-interval", serverDefaultEventPoll, "event hub poll interval (env ERYA_EVENT_POLL_INTERVAL)")
	flags.Duration("search-poll-interval", serverDefaultSearchPoll, "search indexer poll interval (env ERYA_SEARCH_POLL_INTERVAL)")
	flags.String("daprd-bin", "", "optional custom daprd binary path (env ERYA_DAPRD_BIN)")
	flags.String("scheduler-bin", "", "optional custom scheduler binary path (env ERYA_SCHEDULER_BIN)")
	flags.String("tls-cert", "", "TLS certificate PEM path for serving HTTPS (env ERYA_SERVER_TLS_CERT)")
	flags.String("tls-key", "", "TLS private key PEM path for serving HTTPS (env ERYA_SERVER_TLS_KEY)")
	flags.String("public-origin", "", "canonical browser-facing origin, e.g. https://erya.example (env ERYA_SERVER_PUBLIC_ORIGIN)")
	flags.StringSlice("trusted-proxy", nil, "trusted reverse-proxy IP/CIDR or loopback (repeatable; env ERYA_SERVER_TRUSTED_PROXIES)")
}

func resolveServerOptions(cmd *cobra.Command, envLookup func(string) string) (serverOptions, error) {
	opts := serverOptions{
		ListenAddr:     resolveString(cmd, envLookup, "listen", envServerListen, serverDefaultListenAddr),
		AuthToken:      resolveString(cmd, envLookup, "auth-token", envServerAuthToken, ""),
		StateDir:       resolveString(cmd, envLookup, "state-dir", envServerStateDir, serverDefaultStateDir),
		Store:          resolveString(cmd, envLookup, "store", envServerStore, serverDefaultStore),
		PostgresDSN:    resolveString(cmd, envLookup, "postgres-dsn", envServerPostgresDSN, ""),
		BootstrapAdmin: resolveString(cmd, envLookup, "bootstrap-admin", envServerBootstrapAdmin, serverDefaultBootstrapAdmin),
		SearchDB:       resolveString(cmd, envLookup, "search-db", envServerSearchDB, ""),
		DaprdBin:       resolveString(cmd, envLookup, "daprd-bin", envServerDaprdBin, ""),
		SchedulerBin:   resolveString(cmd, envLookup, "scheduler-bin", envServerSchedulerBin, ""),
		TLSCert:        resolveString(cmd, envLookup, "tls-cert", envServerTLSCert, ""),
		TLSKey:         resolveString(cmd, envLookup, "tls-key", envServerTLSKey, ""),
		PublicOrigin:   resolveString(cmd, envLookup, "public-origin", envServerPublicOrigin, ""),
	}
	trustedProxies, err := resolveServerTrustedProxies(cmd, envLookup)
	if err != nil {
		return serverOptions{}, err
	}
	opts.TrustedProxies = trustedProxies
	boolOptions := []struct {
		flag, env string
		dst       *bool
		def       bool
	}{
		{"allow-non-loopback", envServerAllowNonLoopback, &opts.AllowNonLoopback, false},
		{"allow-unauthenticated-remote", envServerAllowUnauthRemote, &opts.AllowUnauthenticatedRemote, false},
		{"in-memory", envServerInMemory, &opts.InMemory, false},
		{"disable-search", envServerDisableSearch, &opts.DisableSearch, false},
	}
	for _, item := range boolOptions {
		value, err := resolveServerBool(cmd, envLookup, item.flag, item.env, item.def)
		if err != nil {
			return serverOptions{}, err
		}
		*item.dst = value
	}
	durationOptions := []struct {
		flag, env string
		dst       *time.Duration
		def       time.Duration
	}{
		{"event-poll-interval", envServerEventPoll, &opts.EventPollInterval, serverDefaultEventPoll},
		{"search-poll-interval", envServerSearchPoll, &opts.SearchPollInterval, serverDefaultSearchPoll},
	}
	for _, item := range durationOptions {
		value, err := resolveServerDuration(cmd, envLookup, item.flag, item.env, item.def)
		if err != nil {
			return serverOptions{}, err
		}
		*item.dst = value
	}
	if err := validateServerOptions(opts); err != nil {
		return serverOptions{}, err
	}
	return opts, nil
}

func resolveServerTrustedProxies(cmd *cobra.Command, envLookup func(string) string) ([]string, error) {
	if flagChanged(cmd, "trusted-proxy") {
		values, err := cmd.Flags().GetStringSlice("trusted-proxy")
		if err != nil {
			return nil, usageError("invalid --trusted-proxy value")
		}
		return normalizeTrustedProxies(values), nil
	}
	if envLookup != nil {
		if raw := envLookup(envServerTrustedProxies); strings.TrimSpace(raw) != "" {
			return normalizeTrustedProxies(strings.Split(raw, ",")), nil
		}
	}
	return nil, nil
}

func normalizeTrustedProxies(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func resolveServerBool(
	cmd *cobra.Command,
	envLookup func(string) string,
	flagName, envKey string,
	def bool,
) (bool, error) {
	if flagChanged(cmd, flagName) {
		value, err := getBoolFlag(cmd, flagName)
		if err != nil {
			return false, usageError("invalid --%s value", flagName)
		}
		return value, nil
	}
	if envLookup != nil {
		if raw := envLookup(envKey); raw != "" {
			switch strings.ToLower(strings.TrimSpace(raw)) {
			case "1", "true":
				return true, nil
			case "0", "false":
				return false, nil
			default:
				return false, usageError("invalid boolean value for %s", envKey)
			}
		}
	}
	return def, nil
}

func resolveServerDuration(
	cmd *cobra.Command,
	envLookup func(string) string,
	flagName, envKey string,
	def time.Duration,
) (time.Duration, error) {
	if flagChanged(cmd, flagName) {
		value, err := getDurationFlag(cmd, flagName)
		if err != nil {
			return 0, usageError("invalid --%s value", flagName)
		}
		return value, nil
	}
	if envLookup != nil {
		if raw := envLookup(envKey); raw != "" {
			value, err := time.ParseDuration(raw)
			if err != nil {
				return 0, usageError("invalid duration value for %s", envKey)
			}
			return value, nil
		}
	}
	return def, nil
}

func validateServerOptions(opts serverOptions) error {
	if err := validateListenPolicy(opts); err != nil {
		return err
	}
	if err := validateBearerToken(opts.AuthToken); err != nil {
		return err
	}
	if err := validateServerStore(opts); err != nil {
		return err
	}
	if err := validateServerScheduling(opts); err != nil {
		return err
	}
	if err := validateServerAdmin(opts.BootstrapAdmin); err != nil {
		return err
	}
	if !opts.InMemory && strings.TrimSpace(opts.StateDir) == "" {
		return usageError("state-dir must not be empty")
	}
	if err := validateServerTransport(opts); err != nil {
		return err
	}
	return nil
}

func validateServerTransport(opts serverOptions) error {
	cert := strings.TrimSpace(opts.TLSCert)
	key := strings.TrimSpace(opts.TLSKey)
	if (cert == "") != (key == "") {
		return usageError("tls-cert and tls-key must be provided together")
	}
	if origin := strings.TrimSpace(opts.PublicOrigin); origin != "" {
		parsed, err := url.Parse(origin)
		if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
			(parsed.Path != "" && parsed.Path != "/") ||
			(strings.ToLower(parsed.Scheme) != "http" && strings.ToLower(parsed.Scheme) != "https") ||
			parsed.Host == "" {
			return usageError("public-origin must be an absolute http or https origin")
		}
	}
	for _, raw := range opts.TrustedProxies {
		entry := strings.TrimSpace(raw)
		if strings.EqualFold(entry, "loopback") {
			continue
		}
		if strings.Contains(entry, "/") {
			if _, err := netip.ParsePrefix(entry); err != nil {
				return usageError("trusted-proxy must be an IP, CIDR, or loopback")
			}
			continue
		}
		if _, err := netip.ParseAddr(entry); err != nil {
			return usageError("trusted-proxy must be an IP, CIDR, or loopback")
		}
	}
	return nil
}

func validateListenPolicy(opts serverOptions) error {
	host, _, err := splitListenAddress(opts.ListenAddr)
	if err != nil {
		return err
	}
	if isLoopbackHost(host) {
		return nil
	}
	if !opts.AllowNonLoopback {
		return usageError("refusing to listen on non-loopback address without --allow-non-loopback")
	}
	if opts.AuthToken == "" && !opts.AllowUnauthenticatedRemote {
		return usageError("refusing non-loopback listen without --auth-token")
	}
	return nil
}

func splitListenAddress(listenAddr string) (string, string, error) {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "", "", usageError("invalid listen address")
	}
	portNum, err := strconv.Atoi(port)
	if err != nil || portNum < 0 || portNum > 65535 {
		return "", "", usageError("invalid listen port")
	}
	return host, port, nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func validateServerStore(opts serverOptions) error {
	switch opts.Store {
	case serverDefaultStore:
		return nil
	case serverStorePostgres:
		if strings.TrimSpace(opts.PostgresDSN) == "" {
			return usageError("postgres-dsn is required when store is postgresql")
		}
		return nil
	default:
		return usageError("store must be sqlite or postgresql")
	}
}

func validateServerScheduling(opts serverOptions) error {
	if opts.EventPollInterval <= 0 {
		return usageError("event-poll-interval must be greater than 0")
	}
	if opts.SearchPollInterval <= 0 {
		return usageError("search-poll-interval must be greater than 0")
	}
	return nil
}

func validateServerAdmin(bootstrapAdmin string) error {
	admin := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: bootstrapAdmin}
	if err := admin.Validate(); err != nil {
		return usageError("bootstrap-admin must be a valid user:<id> identity")
	}
	return nil
}

func (r *Runtime) runServer(cmd *cobra.Command, opts serverOptions) error {
	inst := &serverInstance{
		cmd:     cmd,
		rt:      r,
		opts:    opts,
		secrets: serverSecrets(opts),
	}
	inst.streamCtx, inst.streamCancel = context.WithCancel(context.Background())
	if err := inst.start(cmd.Context()); err != nil {
		inst.cleanupResources()
		return err
	}
	return inst.serve(cmd.Context())
}

type serverInstance struct {
	cmd           *cobra.Command
	rt            *Runtime
	opts          serverOptions
	secrets       []string
	httpSrv       *http.Server
	srv           *server.Server
	cluster       *actorhost.MemCluster
	daprHost      *actorhost.DaprActorHost
	backend       *search.SQLiteFTS5Backend
	blobStore     blob.BlobStore
	blobTempDir   string
	collabStore   collab.Store
	indexerCancel context.CancelFunc
	indexerDone   chan error
	streamCtx     context.Context
	streamCancel  context.CancelFunc
	streamMu      sync.Mutex
	streamWG      sync.WaitGroup
	streamsClosed bool
	logMu         sync.Mutex
}

func (inst *serverInstance) start(ctx context.Context) error {
	invoker, err := inst.startActorRuntime(ctx)
	if err != nil {
		return inst.wrapError("failed to start actor runtime", err)
	}
	if err := inst.openBlobStore(); err != nil {
		return inst.wrapError("failed to open blob store", err)
	}
	backend, err := inst.openSearchBackend(ctx, invoker)
	if err != nil {
		return inst.wrapError("failed to open search backend", err)
	}
	collabStore, err := inst.openCollabStore(ctx)
	if err != nil {
		return inst.wrapError("failed to open collaboration store", err)
	}
	inst.collabStore = collabStore
	handler, err := inst.buildHandler(invoker, backend)
	if err != nil {
		return inst.wrapError("failed to initialize server", err)
	}
	inst.httpSrv = &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: serverReadHeaderTimeout,
		IdleTimeout:       serverIdleTimeout,
	}
	return nil
}

func (inst *serverInstance) startActorRuntime(ctx context.Context) (relay.ActorInvoker, error) {
	if inst.opts.InMemory {
		cluster, err := actorhost.NewMemCluster(inst.opts.BootstrapAdmin)
		if err != nil {
			return nil, err
		}
		inst.cluster = cluster
		return cluster.Invoker(), nil
	}
	inst.configureDaprLogger()
	host, err := startDaprActorHost(ctx, actorhost.HostOptions{
		StateDir:              inst.opts.StateDir,
		Store:                 daprhost.StoreBackend(inst.opts.Store),
		PostgresConnectionStr: inst.opts.PostgresDSN,
		BootstrapAdminUserID:  inst.opts.BootstrapAdmin,
		DaprdBin:              inst.opts.DaprdBin,
		SchedulerBin:          inst.opts.SchedulerBin,
	})
	if err != nil {
		daprclient.SetLogger(nil)
		return nil, err
	}
	inst.daprHost = host
	return host.Invoker(), nil
}

// configureDaprLogger routes the SDK's process-global logger to the CLI's
// injected stderr writer so persistent mode never writes to process stdout.
func (inst *serverInstance) configureDaprLogger() {
	daprclient.SetLogger(log.New(serverDaprLogWriter{inst: inst}, "", 0))
}

type serverDaprLogWriter struct {
	inst *serverInstance
}

func (w serverDaprLogWriter) Write(p []byte) (int, error) {
	if w.inst == nil {
		return len(p), nil
	}
	line := w.inst.sanitize(string(p))
	if line != "" {
		w.inst.logf("%s\n", line)
	}
	return len(p), nil
}

func (inst *serverInstance) openBlobStore() error {
	stateDir := inst.opts.StateDir
	if inst.opts.InMemory && stateDir == serverDefaultStateDir {
		tempDir, err := os.MkdirTemp("", "erya-blob-*")
		if err != nil {
			return err
		}
		inst.blobTempDir = tempDir
		stateDir = tempDir
	}
	store, err := blob.OpenStore(stateDir)
	if err != nil {
		if inst.blobTempDir != "" {
			_ = os.RemoveAll(inst.blobTempDir)
			inst.blobTempDir = ""
		}
		return err
	}
	inst.blobStore = store
	return nil
}

func (inst *serverInstance) openSearchBackend(
	ctx context.Context,
	invoker relay.ActorInvoker,
) (search.ProjectionBackend, error) {
	if inst.opts.DisableSearch {
		return nil, nil
	}
	dbPath := inst.resolveSearchDBPath()
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil { //nolint:gosec // 0o755 is mandated by the slice 028 blueprint.
			return nil, fmt.Errorf("create search db directory: %w", err)
		}
	}
	backend, err := search.OpenSQLiteFTS5(ctx, dbPath)
	if err != nil {
		return nil, err
	}
	inst.backend = backend
	source, err := server.NewJournalSource(invoker)
	if err != nil {
		return nil, err
	}
	indexer, err := search.NewIndexer(source, backend, inst.opts.SearchPollInterval)
	if err != nil {
		return nil, err
	}
	inst.startIndexer(indexer)
	return backend, nil
}

func (inst *serverInstance) openCollabStore(ctx context.Context) (collab.Store, error) {
	dbPath := ":memory:"
	if !inst.opts.InMemory {
		dbPath = filepath.Join(inst.opts.StateDir, "collab.sqlite")
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o750); err != nil {
			return nil, err
		}
	}
	return collab.OpenSQLiteStore(ctx, dbPath)
}

func (inst *serverInstance) resolveSearchDBPath() string {
	if trimmed := strings.TrimSpace(inst.opts.SearchDB); trimmed != "" {
		return trimmed
	}
	if inst.opts.InMemory {
		return ":memory:"
	}
	return filepath.Join(inst.opts.StateDir, "search.sqlite")
}

func (inst *serverInstance) startIndexer(indexer *search.Indexer) {
	indexerCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	inst.indexerCancel = cancel
	inst.indexerDone = done
	go func() {
		done <- inst.runIndexerSupervised(indexerCtx, indexer)
	}()
}

func (inst *serverInstance) runIndexerSupervised(ctx context.Context, indexer *search.Indexer) error {
	backoff := serverIndexerBackoffInitial
	for {
		err := indexer.Run(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		inst.logf("erya: search indexer error: %s; retrying in %s\n",
			inst.sanitize(err.Error()), backoff)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			stopTimer(timer)
			return ctx.Err()
		case <-timer.C:
		}
		backoff *= 2
		if backoff > serverIndexerBackoffMax {
			backoff = serverIndexerBackoffMax
		}
	}
}

func stopTimer(timer *time.Timer) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

func (inst *serverInstance) buildHandler(
	invoker relay.ActorInvoker,
	backend search.ProjectionBackend,
) (http.Handler, error) {
	stateDir := inst.opts.StateDir
	if inst.opts.InMemory && stateDir == serverDefaultStateDir {
		stateDir = inst.blobTempDir
	}
	backendID := ""
	generation := uint64(0)
	if !inst.opts.InMemory {
		if inst.opts.Store == "postgresql" {
			sum := sha256.Sum256([]byte(inst.opts.PostgresDSN))
			backendID = fmt.Sprintf("postgresql:%x", sum)
		} else {
			if abs, err := filepath.Abs(stateDir); err == nil {
				stateDir = abs
			}
			backendID = "sqlite:" + stateDir
		}
		generation = backendGenerationForStore(inst.opts.Store, stateDir)
	}
	serverOpts := server.Options{
		EventPollInterval: inst.opts.EventPollInterval,
		SearchBackend:     backend,
		BlobStore:         inst.blobStore,
		CollabStore:       inst.collabStore,
		PublicOrigin:      inst.opts.PublicOrigin,
		TrustedProxies:    inst.opts.TrustedProxies,
		StateDir:          stateDir,
		BootstrapAdmin:    inst.opts.BootstrapAdmin,
		BackendID:         backendID,
		BackendGeneration: generation,
		EphemeralBackend:  inst.opts.InMemory,
	}
	if inst.opts.AuthToken != "" {
		serverOpts.Authenticator = NewBearerTokenAuthenticator(inst.opts.AuthToken)
	}
	srv, err := server.NewServer(invoker, serverOpts)
	if err != nil {
		return nil, err
	}
	inst.srv = srv
	return inst.wrapEventStreams(srv.Handler()), nil
}

func (inst *serverInstance) wrapEventStreams(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isEventStreamPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if !inst.trackEventStream() {
			http.Error(w, "server is shutting down", http.StatusServiceUnavailable)
			return
		}
		defer inst.streamWG.Done()
		streamCtx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stop := context.AfterFunc(inst.streamCtx, cancel)
		defer stop()
		next.ServeHTTP(w, r.WithContext(streamCtx))
	})
}

func isEventStreamPath(path string) bool {
	switch path {
	case serverWebSocketPath, serverEventStreamPath:
		return true
	default:
		return false
	}
}

func (inst *serverInstance) trackEventStream() bool {
	inst.streamMu.Lock()
	defer inst.streamMu.Unlock()
	if inst.streamsClosed {
		return false
	}
	inst.streamWG.Add(1)
	return true
}

func (inst *serverInstance) beginEventStreamShutdown() {
	inst.streamMu.Lock()
	inst.streamsClosed = true
	cancel := inst.streamCancel
	inst.streamMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (inst *serverInstance) waitEventStreams(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		inst.streamWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		inst.logf("erya: timed out waiting for active event streams to stop\n")
	}
}

func (inst *serverInstance) serve(ctx context.Context) error {
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "tcp", inst.opts.ListenAddr)
	if err != nil {
		inst.cleanupResources()
		return inst.wrapError("failed to listen", err)
	}
	addr := listener.Addr().String()
	scheme := "http"
	if strings.TrimSpace(inst.opts.TLSCert) != "" {
		scheme = "https"
	}
	inst.logf("erya server listening on %s://%s\n", scheme, addr)
	if inst.rt.onListening != nil {
		inst.rt.onListening(addr)
	}
	serveErr := make(chan error, 1)
	go func() {
		var serveResult error
		if strings.TrimSpace(inst.opts.TLSCert) != "" {
			serveResult = inst.httpSrv.ServeTLS(listener, inst.opts.TLSCert, inst.opts.TLSKey)
		} else {
			serveResult = inst.httpSrv.Serve(listener)
		}
		if errors.Is(serveResult, http.ErrServerClosed) {
			serveResult = nil
		}
		serveErr <- serveResult
	}()
	select {
	case <-ctx.Done():
		return inst.gracefulShutdown(serveErr)
	case err := <-serveErr:
		inst.cleanupResources()
		if err != nil {
			return inst.wrapError("http server failed", err)
		}
		return nil
	}
}

func (inst *serverInstance) gracefulShutdown(serveErr <-chan error) error {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), serverShutdownTimeout)
	defer cancel()
	inst.beginEventStreamShutdown()
	shutdownErr := inst.httpSrv.Shutdown(shutdownCtx)
	if shutdownErr != nil {
		inst.logf("erya: http shutdown error: %s\n", inst.sanitize(shutdownErr.Error()))
		_ = inst.httpSrv.Close()
	}
	inst.waitEventStreams(shutdownCtx)
	inst.cleanupResources()
	serveResult := <-serveErr
	if serveResult != nil {
		return inst.wrapError("http server failed", serveResult)
	}
	return nil
}

func (inst *serverInstance) cleanupResources() {
	inst.beginEventStreamShutdown()
	inst.closeServer()
	inst.stopIndexer()
	inst.stopActorRuntime()
	inst.closeBackend()
	inst.closeBlobStore()
	inst.closeCollabStore()
}

func (inst *serverInstance) closeServer() {
	if inst.srv != nil {
		inst.srv.Close()
		inst.srv = nil
	}
}

func (inst *serverInstance) stopIndexer() {
	if inst.indexerCancel != nil {
		inst.indexerCancel()
		inst.indexerCancel = nil
	}
	if inst.indexerDone == nil {
		return
	}
	err := <-inst.indexerDone
	inst.indexerDone = nil
	if err != nil && !errors.Is(err, context.Canceled) {
		inst.logf("erya: search indexer stopped with error: %s\n", inst.sanitize(err.Error()))
	}
}

func (inst *serverInstance) stopActorRuntime() {
	if inst.daprHost != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), serverShutdownTimeout)
		err := inst.daprHost.Stop(shutdownCtx)
		cancel()
		if err != nil {
			inst.logf("erya: actor host stop error: %s\n", inst.sanitize(err.Error()))
		}
		inst.daprHost = nil
		daprclient.SetLogger(nil)
	}
	if inst.cluster != nil {
		if err := inst.cluster.WaitOutboxDrained(serverShutdownTimeout); err != nil {
			inst.logf("erya: memory cluster drain error: %s\n", inst.sanitize(err.Error()))
		}
		if err := inst.cluster.Close(); err != nil {
			inst.logf("erya: memory cluster close error: %s\n", inst.sanitize(err.Error()))
		}
		inst.cluster = nil
	}
}

func (inst *serverInstance) closeBackend() {
	if inst.backend == nil {
		return
	}
	if err := inst.backend.Close(); err != nil {
		inst.logf("erya: search backend close error: %s\n", inst.sanitize(err.Error()))
	}
	inst.backend = nil
}

func (inst *serverInstance) closeBlobStore() {
	if inst.blobStore != nil {
		if err := inst.blobStore.Close(); err != nil {
			inst.logf("erya: blob store close error: %s\n", inst.sanitize(err.Error()))
		}
		inst.blobStore = nil
	}
	if inst.blobTempDir != "" {
		if err := os.RemoveAll(inst.blobTempDir); err != nil {
			inst.logf("erya: blob temp cleanup error: %s\n", inst.sanitize(err.Error()))
		}
		inst.blobTempDir = ""
	}
}

func (inst *serverInstance) closeCollabStore() {
	if inst.collabStore == nil {
		return
	}
	if err := inst.collabStore.Close(); err != nil {
		inst.logf("erya: collaboration store close error: %s\n", inst.sanitize(err.Error()))
	}
	inst.collabStore = nil
}

func (inst *serverInstance) wrapError(prefix string, cause error) error {
	return generalError(nil, "%s: %s", prefix, inst.sanitize(cause.Error()))
}

func (inst *serverInstance) logf(format string, args ...any) {
	inst.logMu.Lock()
	defer inst.logMu.Unlock()
	_, _ = fmt.Fprintf(inst.cmd.ErrOrStderr(), format, args...)
}

func (inst *serverInstance) sanitize(text string) string {
	return sanitizeErrorText(redactTokens(text, inst.secrets), "")
}

func serverSecrets(opts serverOptions) []string {
	secrets := make([]string, 0, 3)
	if opts.AuthToken != "" {
		secrets = append(secrets, opts.AuthToken)
	}
	if opts.PostgresDSN != "" {
		secrets = append(secrets, opts.PostgresDSN)
		if trimmed := strings.TrimSpace(opts.PostgresDSN); trimmed != "" && trimmed != opts.PostgresDSN {
			secrets = append(secrets, trimmed)
		}
	}
	return secrets
}
