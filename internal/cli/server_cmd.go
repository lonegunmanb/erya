package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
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
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/daprhost"
	"github.com/lonegunmanb/erya/internal/dbmigrate"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/ingest"
	"github.com/lonegunmanb/erya/internal/pgutil"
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

	envServerListen                        = "ERYA_LISTEN"
	envServerAllowNonLoopback              = "ERYA_ALLOW_NON_LOOPBACK"
	envServerAllowUnauthRemote             = "ERYA_ALLOW_UNAUTHENTICATED_REMOTE"
	envServerAuthToken                     = "ERYA_SERVER_AUTH_TOKEN" //nolint:gosec // Environment variable name, not a credential value.
	envServerInMemory                      = "ERYA_IN_MEMORY"
	envServerStateDir                      = "ERYA_STATE_DIR"
	envServerStore                         = "ERYA_STORE"
	envServerPostgresDSN                   = "ERYA_POSTGRES_DSN"
	envServerAutoMigrate                   = "ERYA_AUTO_MIGRATE"
	envServerBootstrapAdmin                = "ERYA_BOOTSTRAP_ADMIN"
	envServerSearchDB                      = "ERYA_SEARCH_DB"
	envServerDisableSearch                 = "ERYA_DISABLE_SEARCH"
	envServerEventPoll                     = "ERYA_EVENT_POLL_INTERVAL"
	envServerSearchPoll                    = "ERYA_SEARCH_POLL_INTERVAL"
	envServerDaprdBin                      = "ERYA_DAPRD_BIN"
	envServerSchedulerBin                  = "ERYA_SCHEDULER_BIN"
	envServerTLSCert                       = "ERYA_SERVER_TLS_CERT"
	envServerTLSKey                        = "ERYA_SERVER_TLS_KEY"
	envServerPublicOrigin                  = "ERYA_SERVER_PUBLIC_ORIGIN"
	envServerTrustedProxies                = "ERYA_SERVER_TRUSTED_PROXIES"
	envServerTrustedServicePrincipals      = "ERYA_SERVER_TRUSTED_SERVICE_PRINCIPALS"
	envServerMaxServiceDelegationTTL       = "ERYA_SERVER_MAX_SERVICE_DELEGATION_TTL"
	envServerServiceDelegationScopeCeiling = "ERYA_SERVER_SERVICE_DELEGATION_SCOPE_CEILING"
	envServerNibEndpoint                   = "ERYA_NIB_ENDPOINT"
	envServerNibToken                      = "ERYA_NIB_TOKEN" //nolint:gosec // Environment variable name, not a credential value.
	envServerDisableNib                    = "ERYA_DISABLE_NIB"
	envServerAdvertisedAddress             = "ERYA_ADVERTISED_ADDRESS"
	envServerHarnessBin                    = "ERYA_INGEST_HARNESS_BIN"
	envServerHarnessWorkDir                = "ERYA_INGEST_HARNESS_WORKDIR"
	envServerHarnessModel                  = "ERYA_INGEST_HARNESS_MODEL"
	envServerHarnessProfile                = "ERYA_INGEST_HARNESS_PROFILE"
	envServerHarnessPermMode               = "ERYA_INGEST_HARNESS_PERMISSION_MODE"
)

var startDaprActorHost = actorhost.StartDaprActorHost

type serverOptions struct {
	ListenAddr                    string
	AllowNonLoopback              bool
	AllowUnauthenticatedRemote    bool
	AuthToken                     string
	InMemory                      bool
	StateDir                      string
	Store                         string
	PostgresDSN                   string
	AutoMigrate                   bool
	BootstrapAdmin                string
	SearchDB                      string
	DisableSearch                 bool
	EventPollInterval             time.Duration
	SearchPollInterval            time.Duration
	DaprdBin                      string
	SchedulerBin                  string
	TLSCert                       string
	TLSKey                        string
	PublicOrigin                  string
	TrustedProxies                []string
	TrustedServicePrincipals      []string
	MaxServiceDelegationTTL       time.Duration
	ServiceDelegationScopeCeiling []collab.DelegationScope
	NibEndpoint                   string
	NibToken                      string
	DisableNib                    bool
	DisableNibExplicit            bool
	AdvertisedAddress             string
	HarnessBin                    string
	HarnessWorkDir                string
	HarnessModel                  string
	HarnessProfile                string
	HarnessPermissionMode         string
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
	flags.Bool("auto-migrate", true, "automatically migrate database schemas on startup (env ERYA_AUTO_MIGRATE)")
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
	flags.StringSlice("trusted-service-principal", nil, "trusted AGENT identity allowed to mint short-lived delegations on behalf of users (repeatable; env ERYA_SERVER_TRUSTED_SERVICE_PRINCIPALS)")
	flags.Duration("max-service-delegation-ttl", server.DefaultMaxServiceDelegationTTL, "maximum lifetime for service-principal-minted root delegations (env ERYA_SERVER_MAX_SERVICE_DELEGATION_TTL)")
	flags.StringSlice("service-delegation-scope-ceiling", nil, "scopes a trusted service principal may mint, e.g. events:poll,draft:read (default: all non-publishing scopes; env ERYA_SERVER_SERVICE_DELEGATION_SCOPE_CEILING)")
	flags.String("nib-endpoint", "", "shared nib server base URL; omit for embedded mode (env ERYA_NIB_ENDPOINT)")
	flags.String("nib-token", "", "bearer token for --nib-endpoint (env ERYA_NIB_TOKEN)")
	flags.Bool("disable-nib", false, "disable the nib ingest dispatcher (env ERYA_DISABLE_NIB)")
	flags.String("advertised-address", "", "worker-reachable host[:port] advertised to shared nib workers (env ERYA_ADVERTISED_ADDRESS)")
	flags.String("ingest-harness-bin", "", "operator-owned harness executable for ingest workers (env ERYA_INGEST_HARNESS_BIN)")
	flags.String("ingest-harness-workdir", "", "working directory for the ingest harness (env ERYA_INGEST_HARNESS_WORKDIR)")
	flags.String("ingest-harness-model", "", "model name passed to the ingest harness (env ERYA_INGEST_HARNESS_MODEL)")
	flags.String("ingest-harness-profile", "", "profile passed to the ingest harness (env ERYA_INGEST_HARNESS_PROFILE)")
	flags.String("ingest-harness-permission-mode", "", "permission mode passed to the ingest harness (env ERYA_INGEST_HARNESS_PERMISSION_MODE)")
}

func resolveServerBaseOptions(cmd *cobra.Command, envLookup func(string) string) serverOptions {
	return serverOptions{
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
		NibEndpoint:    resolveString(cmd, envLookup, "nib-endpoint", envServerNibEndpoint, ""),
		NibToken:       resolveString(cmd, envLookup, "nib-token", envServerNibToken, ""),
		AdvertisedAddress: resolveString(
			cmd, envLookup, "advertised-address", envServerAdvertisedAddress, "",
		),
		HarnessBin: resolveString(cmd, envLookup, "ingest-harness-bin", envServerHarnessBin, ""),
		HarnessWorkDir: resolveString(
			cmd, envLookup, "ingest-harness-workdir", envServerHarnessWorkDir, "",
		),
		HarnessModel: resolveString(
			cmd, envLookup, "ingest-harness-model", envServerHarnessModel, "",
		),
		HarnessProfile: resolveString(
			cmd, envLookup, "ingest-harness-profile", envServerHarnessProfile, "",
		),
		HarnessPermissionMode: resolveString(
			cmd, envLookup, "ingest-harness-permission-mode", envServerHarnessPermMode, "",
		),
	}
}

func resolveServerDelegationOptions(
	cmd *cobra.Command,
	envLookup func(string) string,
) ([]string, []collab.DelegationScope, error) {
	principals, err := resolveServerTrustedServicePrincipals(cmd, envLookup)
	if err != nil {
		return nil, nil, err
	}
	scopes, err := resolveServerServiceDelegationScopes(cmd, envLookup)
	if err != nil {
		return nil, nil, err
	}
	return principals, scopes, nil
}

func resolveServerOptions(cmd *cobra.Command, envLookup func(string) string) (serverOptions, error) {
	opts := resolveServerBaseOptions(cmd, envLookup)
	trustedProxies, err := resolveServerTrustedProxies(cmd, envLookup)
	if err != nil {
		return serverOptions{}, err
	}
	opts.TrustedProxies = trustedProxies
	trustedServicePrincipals, delegationScopes, err := resolveServerDelegationOptions(cmd, envLookup)
	if err != nil {
		return serverOptions{}, err
	}
	opts.TrustedServicePrincipals = trustedServicePrincipals
	opts.ServiceDelegationScopeCeiling = delegationScopes
	boolOptions := []struct {
		flag, env string
		dst       *bool
		def       bool
	}{
		{"allow-non-loopback", envServerAllowNonLoopback, &opts.AllowNonLoopback, false},
		{"allow-unauthenticated-remote", envServerAllowUnauthRemote, &opts.AllowUnauthenticatedRemote, false},
		{"in-memory", envServerInMemory, &opts.InMemory, false},
		{"auto-migrate", envServerAutoMigrate, &opts.AutoMigrate, true},
		{"disable-search", envServerDisableSearch, &opts.DisableSearch, false},
		{"disable-nib", envServerDisableNib, &opts.DisableNib, false},
	}
	for _, item := range boolOptions {
		value, err := resolveServerBool(cmd, envLookup, item.flag, item.env, item.def)
		if err != nil {
			return serverOptions{}, err
		}
		*item.dst = value
	}
	opts.DisableNibExplicit = flagChanged(cmd, "disable-nib") ||
		(envLookup != nil && strings.TrimSpace(envLookup(envServerDisableNib)) != "")
	durationOptions := []struct {
		flag, env string
		dst       *time.Duration
		def       time.Duration
	}{
		{"event-poll-interval", envServerEventPoll, &opts.EventPollInterval, serverDefaultEventPoll},
		{"search-poll-interval", envServerSearchPoll, &opts.SearchPollInterval, serverDefaultSearchPoll},
		{"max-service-delegation-ttl", envServerMaxServiceDelegationTTL, &opts.MaxServiceDelegationTTL, server.DefaultMaxServiceDelegationTTL},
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

func resolveServerTrustedServicePrincipals(
	cmd *cobra.Command,
	envLookup func(string) string,
) ([]string, error) {
	var raw []string
	if flagChanged(cmd, "trusted-service-principal") {
		values, err := cmd.Flags().GetStringSlice("trusted-service-principal")
		if err != nil {
			return nil, usageError("invalid --trusted-service-principal value")
		}
		raw = values
	} else if envLookup != nil {
		if value := envLookup(envServerTrustedServicePrincipals); strings.TrimSpace(value) != "" {
			raw = strings.Split(value, ",")
		}
	}
	normalized, err := server.NormalizeTrustedServicePrincipals(raw)
	if err != nil {
		return nil, usageError("%s", err.Error())
	}
	return normalized, nil
}

func resolveServerServiceDelegationScopes(
	cmd *cobra.Command,
	envLookup func(string) string,
) ([]collab.DelegationScope, error) {
	var raw []string
	if flagChanged(cmd, "service-delegation-scope-ceiling") {
		values, err := cmd.Flags().GetStringSlice("service-delegation-scope-ceiling")
		if err != nil {
			return nil, usageError("invalid --service-delegation-scope-ceiling value")
		}
		raw = values
	} else if envLookup != nil {
		if value := envLookup(envServerServiceDelegationScopeCeiling); strings.TrimSpace(value) != "" {
			raw = strings.Split(value, ",")
		}
	}
	out := make([]collab.DelegationScope, 0, len(raw))
	seen := make(map[collab.DelegationScope]struct{}, len(raw))
	for _, entry := range raw {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		scope := collab.DelegationScope(trimmed)
		if !scope.Valid() {
			return nil, usageError("invalid service-delegation-scope-ceiling %q", trimmed)
		}
		if _, duplicate := seen[scope]; duplicate {
			continue
		}
		seen[scope] = struct{}{}
		out = append(out, scope)
	}
	return out, nil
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
	if opts.MaxServiceDelegationTTL <= 0 {
		return usageError("max-service-delegation-ttl must be greater than 0")
	}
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
	if err := validateServerNib(opts); err != nil {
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

func serverNibEnabled(opts serverOptions) bool {
	if opts.DisableNib {
		return false
	}
	if strings.TrimSpace(opts.NibEndpoint) != "" {
		return true
	}
	return !opts.InMemory
}

func validateServerNib(opts serverOptions) error {
	endpoint := strings.TrimSpace(opts.NibEndpoint)
	if endpoint != "" {
		parsed, err := url.Parse(endpoint)
		if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
			(strings.ToLower(parsed.Scheme) != "http" && strings.ToLower(parsed.Scheme) != "https") {
			return usageError("nib-endpoint must be an absolute http or https URL")
		}
	}
	if opts.InMemory && endpoint == "" && opts.DisableNibExplicit && !opts.DisableNib {
		return usageError("cannot enable embedded nib with --in-memory; provide --nib-endpoint or leave nib disabled")
	}
	if !serverNibEnabled(opts) {
		return nil
	}
	if err := validateIngestHarnessConfig(opts); err != nil {
		return err
	}
	if endpoint == "" {
		if strings.TrimSpace(opts.AdvertisedAddress) != "" {
			if _, err := validateAdvertisedAddress(opts); err != nil {
				return err
			}
		}
		return nil
	}
	if strings.TrimSpace(opts.AdvertisedAddress) != "" {
		target, err := validateAdvertisedAddress(opts)
		if err != nil {
			return err
		}
		if !isRoutableWorkerHost(target.host) {
			return usageError("advertised-address must use a routable host in shared nib mode")
		}
		return nil
	}
	host, _, err := splitListenAddress(opts.ListenAddr)
	if err != nil {
		return err
	}
	if !isRoutableWorkerHost(host) {
		return usageError("shared nib mode requires --advertised-address with a routable host when --listen uses a wildcard or loopback address")
	}
	return nil
}

func validateIngestHarnessConfig(opts serverOptions) error {
	binPath := strings.TrimSpace(opts.HarnessBin)
	if binPath == "" {
		return usageError("ingest-harness-bin is required when nib is enabled")
	}
	info, err := os.Stat(binPath)
	if err != nil {
		return usageError("ingest-harness-bin is not accessible: %s", binPath)
	}
	if info.IsDir() || info.Mode().Perm()&0o111 == 0 {
		return usageError("ingest-harness-bin must be an executable file")
	}
	if workDir := strings.TrimSpace(opts.HarnessWorkDir); workDir != "" {
		workInfo, statErr := os.Stat(workDir)
		if statErr != nil || !workInfo.IsDir() {
			return usageError("ingest-harness-workdir must be an existing directory")
		}
	}
	return nil
}

type advertisedTarget struct {
	host string
	port string
}

func validateAdvertisedAddress(opts serverOptions) (advertisedTarget, error) {
	raw := strings.TrimSpace(opts.AdvertisedAddress)
	scheme := ""
	if strings.Contains(raw, "://") {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
			(parsed.Path != "" && parsed.Path != "/") {
			return advertisedTarget{}, usageError("advertised-address must be host[:port] or an http(s) URL")
		}
		scheme = strings.ToLower(parsed.Scheme)
		if scheme != "http" && scheme != "https" {
			return advertisedTarget{}, usageError("advertised-address must be host[:port] or an http(s) URL")
		}
		raw = parsed.Host
	}
	host, port, err := splitAdvertisedHostPort(raw)
	if err != nil || strings.TrimSpace(host) == "" {
		return advertisedTarget{}, usageError("advertised-address must be host[:port] or an http(s) URL")
	}
	host = strings.Trim(host, "[]")
	if strings.ContainsAny(host, " \t\r\n") || isWildcardHost(host) {
		return advertisedTarget{}, usageError("advertised-address must use a concrete host")
	}
	if port != "" {
		portNum, parseErr := strconv.Atoi(port)
		if parseErr != nil || portNum < 1 || portNum > 65535 {
			return advertisedTarget{}, usageError("advertised-address contains an invalid port")
		}
	}
	if scheme != "" {
		expected := "http"
		if strings.TrimSpace(opts.TLSCert) != "" {
			expected = "https"
		}
		if scheme != expected {
			return advertisedTarget{}, usageError("advertised-address scheme conflicts with TLS configuration")
		}
	}
	return advertisedTarget{host: host, port: port}, nil
}

func splitAdvertisedHostPort(raw string) (string, string, error) {
	raw = strings.TrimSpace(raw)
	if host, port, err := net.SplitHostPort(raw); err == nil {
		return host, port, nil
	}
	if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		inner := strings.TrimSuffix(strings.TrimPrefix(raw, "["), "]")
		if net.ParseIP(inner) == nil {
			return "", "", errors.New("invalid bracketed host")
		}
		return inner, "", nil
	}
	if net.ParseIP(raw) != nil {
		return raw, "", nil
	}
	if strings.ContainsAny(raw, ":/?[]@") {
		return "", "", errors.New("invalid host or host:port")
	}
	return raw, "", nil
}

func isWildcardHost(host string) bool {
	trimmed := strings.Trim(host, "[]")
	if trimmed == "" || trimmed == "0.0.0.0" || trimmed == "::" {
		return true
	}
	ip := net.ParseIP(trimmed)
	return ip != nil && ip.IsUnspecified()
}

func isRoutableWorkerHost(host string) bool {
	return !isWildcardHost(host) && !isLoopbackHost(strings.Trim(host, "[]"))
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
	if opts.InMemory && !opts.AutoMigrate {
		return usageError("cannot disable auto-migrate with --in-memory")
	}
	switch opts.Store {
	case serverDefaultStore:
		return nil
	case serverStorePostgres:
		if opts.InMemory {
			return usageError("cannot combine --in-memory with --store postgresql")
		}
		if strings.TrimSpace(opts.PostgresDSN) == "" {
			return usageError("postgres-dsn is required when store is postgresql")
		}
		if strings.TrimSpace(opts.SearchDB) != "" {
			return usageError("search-db cannot be combined with --store postgresql")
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
	cmd              *cobra.Command
	rt               *Runtime
	opts             serverOptions
	secrets          []string
	listener         net.Listener
	httpSrv          *http.Server
	srv              *server.Server
	cluster          *actorhost.MemCluster
	daprHost         *actorhost.DaprActorHost
	backend          search.ProjectionBackend
	blobStore        blob.BlobStore
	blobTempDir      string
	collabStore      collab.Store
	ingestDispatcher ingest.IngestDispatcher
	embeddedIngest   embeddedIngestDispatcher
	indexerCancel    context.CancelFunc
	indexerDone      chan error
	streamCtx        context.Context
	streamCancel     context.CancelFunc
	streamMu         sync.Mutex
	streamWG         sync.WaitGroup
	streamsClosed    bool
	logMu            sync.Mutex
}

type embeddedIngestDispatcher interface {
	ingest.IngestDispatcher
	HostServiceRegistrar() actorhost.HostServiceRegistrar
	BeforeStop(context.Context) error
	Start(context.Context) error
	StopAdmission()
	Drain(context.Context) error
	Stop(context.Context) error
}

func (inst *serverInstance) start(ctx context.Context) error {
	if err := inst.ensureServerToken(); err != nil {
		return inst.wrapError("failed to initialize server token", err)
	}
	collabStore, err := inst.openCollabStore(ctx)
	if err != nil {
		return inst.wrapError("failed to open collaboration store", err)
	}
	inst.collabStore = collabStore
	if err := inst.bindListener(ctx); err != nil {
		return inst.wrapError("failed to listen", err)
	}
	if err := inst.configureIngestDispatcher(); err != nil {
		return inst.wrapError("failed to configure ingest dispatcher", err)
	}
	invoker, err := inst.startActorRuntime(ctx)
	if err != nil {
		return inst.wrapError("failed to start actor runtime", err)
	}
	if serverNibEnabled(inst.opts) {
		if err := bootstrapIngestAgentCeiling(ctx, invoker, inst.opts.BootstrapAdmin); err != nil {
			return inst.wrapError("failed to bootstrap ingest agent ceiling", err)
		}
	}
	if err := inst.openBlobStore(ctx); err != nil {
		return inst.wrapError("failed to open blob store", err)
	}
	backend, err := inst.openSearchBackend(ctx, invoker)
	if err != nil {
		return inst.wrapError("failed to open search backend", err)
	}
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
	hostOpts := actorhost.HostOptions{
		StateDir:              inst.opts.StateDir,
		Store:                 daprhost.StoreBackend(inst.opts.Store),
		PostgresConnectionStr: inst.opts.PostgresDSN,
		BootstrapAdminUserID:  inst.opts.BootstrapAdmin,
		DaprdBin:              inst.opts.DaprdBin,
		SchedulerBin:          inst.opts.SchedulerBin,
	}
	if inst.embeddedIngest != nil {
		hostOpts.EnableEmbeddedNib = true
		hostOpts.ExtraServiceRegistrar = inst.embeddedIngest.HostServiceRegistrar()
		hostOpts.BeforeStop = inst.embeddedIngest.BeforeStop
	}
	host, err := startDaprActorHost(ctx, hostOpts)
	if err != nil {
		daprclient.SetLogger(nil)
		return nil, err
	}
	inst.daprHost = host
	if inst.embeddedIngest != nil {
		if err := inst.embeddedIngest.Start(ctx); err != nil {
			return nil, err
		}
	}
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

func (inst *serverInstance) openBlobStore(ctx context.Context) error {
	stateDir := inst.opts.StateDir
	if inst.opts.InMemory && stateDir == serverDefaultStateDir {
		tempDir, err := os.MkdirTemp("", "erya-blob-*")
		if err != nil {
			return err
		}
		inst.blobTempDir = tempDir
		stateDir = tempDir
	}
	autoMigrate := inst.opts.AutoMigrate
	store, err := blob.OpenStoreWithOptions(ctx, blob.StoreOptions{
		StateDir:    stateDir,
		Backend:     inst.opts.Store,
		PostgresDSN: inst.opts.PostgresDSN,
		AutoMigrate: &autoMigrate,
	})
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
	var (
		backend search.ProjectionBackend
		err     error
	)
	if inst.opts.Store == serverStorePostgres {
		backend, err = search.OpenPostgresProjectionWithOptions(ctx, inst.opts.PostgresDSN, inst.opts.AutoMigrate)
	} else {
		dbPath := inst.resolveSearchDBPath()
		if dbPath != ":memory:" && (inst.opts.AutoMigrate || pathExists(dbPath)) {
			if mkErr := os.MkdirAll(filepath.Dir(dbPath), 0o755); mkErr != nil { //nolint:gosec // 0o755 is mandated by the slice 028 blueprint.
				return nil, fmt.Errorf("create search db directory: %w", mkErr)
			}
		}
		backend, err = search.OpenSQLiteFTS5WithOptions(ctx, dbPath, inst.opts.AutoMigrate)
	}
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
	autoMigrate := inst.opts.AutoMigrate
	if inst.opts.Store == serverStorePostgres {
		return collab.OpenPostgresStoreWithOptions(ctx, inst.opts.PostgresDSN, collab.PostgresStoreOptions{
			AutoMigrate: &autoMigrate,
		})
	}
	dbPath := ":memory:"
	if !inst.opts.InMemory {
		dbPath = filepath.Join(inst.opts.StateDir, "collab.sqlite")
		if autoMigrate || pathExists(dbPath) {
			if err := os.MkdirAll(filepath.Dir(dbPath), 0o750); err != nil {
				return nil, err
			}
		}
	}
	return collab.OpenSQLiteStoreWithOptions(ctx, dbPath, collab.SQLiteStoreOptions{
		AutoMigrate: &autoMigrate,
	})
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (inst *serverInstance) ensureServerToken() error {
	if !serverNibEnabled(inst.opts) || strings.TrimSpace(inst.opts.AuthToken) != "" {
		return nil
	}
	token, _, tokenPath, err := EnsurePersistedServerToken(inst.opts.StateDir)
	if err != nil {
		return err
	}
	inst.opts.AuthToken = token
	inst.secrets = serverSecrets(inst.opts)
	inst.logf("erya: server token path: %s\n", tokenPath)
	return nil
}

func (inst *serverInstance) bindListener(ctx context.Context) error {
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "tcp", inst.opts.ListenAddr)
	if err != nil {
		return err
	}
	inst.listener = listener
	return nil
}

func (inst *serverInstance) serverURL() string {
	resolved, err := inst.resolveServerURL()
	if err != nil {
		return ""
	}
	return resolved
}

func (inst *serverInstance) resolveServerURL() (string, error) {
	if inst.listener == nil {
		return "", errors.New("server listener is not bound")
	}
	scheme := "http"
	if strings.TrimSpace(inst.opts.TLSCert) != "" {
		scheme = "https"
	}
	_, boundPort, err := net.SplitHostPort(inst.listener.Addr().String())
	if err != nil || boundPort == "" {
		return "", fmt.Errorf("resolve bound listener port: %w", err)
	}
	if advertised := strings.TrimSpace(inst.opts.AdvertisedAddress); advertised != "" {
		target, err := validateAdvertisedAddress(inst.opts)
		if err != nil {
			return "", err
		}
		port := target.port
		if port == "" {
			port = boundPort
		}
		return scheme + "://" + net.JoinHostPort(target.host, port), nil
	}
	host, _, err := splitListenAddress(inst.opts.ListenAddr)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(inst.opts.NibEndpoint) != "" {
		if !isRoutableWorkerHost(host) {
			return "", errors.New("shared nib mode requires an advertised routable worker address")
		}
	} else if isWildcardHost(host) {
		if strings.Contains(host, ":") {
			host = "::1"
		} else {
			host = "127.0.0.1"
		}
	}
	return scheme + "://" + net.JoinHostPort(host, boundPort), nil
}

func (inst *serverInstance) configureIngestDispatcher() error {
	if !serverNibEnabled(inst.opts) {
		return nil
	}
	if err := validateIngestHarnessConfig(inst.opts); err != nil {
		return err
	}
	delegations, ok := inst.collabStore.(collab.DelegationStore)
	if !ok {
		return errors.New("collaboration store does not implement DelegationStore")
	}
	serverURL, err := inst.resolveServerURL()
	if err != nil {
		return err
	}
	opts := ingest.DispatcherOptions{
		Delegations:       delegations,
		ServerURL:         serverURL,
		Harness:           inst.ingestHarnessConfig(),
		OverlayIDResolver: newOverlayIDResolver(inst.collabStore),
	}
	if endpoint := strings.TrimSpace(inst.opts.NibEndpoint); endpoint != "" {
		dispatcher, err := ingest.NewRemoteDispatcher(endpoint, inst.opts.NibToken, opts)
		if err != nil {
			return err
		}
		inst.ingestDispatcher = dispatcher
		return nil
	}
	if inst.opts.InMemory {
		return usageError("cannot enable embedded nib with --in-memory; provide --nib-endpoint")
	}
	dispatcher, err := newEmbeddedIngestDispatcher(ingest.EmbeddedDispatcherOptions{DispatcherOptions: opts})
	if err != nil {
		return err
	}
	inst.embeddedIngest = dispatcher
	inst.ingestDispatcher = dispatcher
	return nil
}

var newEmbeddedIngestDispatcher = ingest.NewEmbeddedDispatcher

func (inst *serverInstance) ingestHarnessConfig() ingest.HarnessConfig {
	return ingest.HarnessConfig{
		BinPath:        strings.TrimSpace(inst.opts.HarnessBin),
		WorkDir:        strings.TrimSpace(inst.opts.HarnessWorkDir),
		Model:          strings.TrimSpace(inst.opts.HarnessModel),
		Profile:        strings.TrimSpace(inst.opts.HarnessProfile),
		PermissionMode: strings.TrimSpace(inst.opts.HarnessPermissionMode),
	}
}

func newOverlayIDResolver(store collab.Store) ingest.OverlayIDResolver {
	overlayStore, ok := store.(collab.OverlayStore)
	if !ok {
		return nil
	}
	return func(ctx context.Context, spacePath, idempotencyKey string) (string, error) {
		overlays, err := overlayStore.ListOverlays(ctx, spacePath, nil)
		if err != nil {
			return "", err
		}
		for _, overlay := range overlays {
			if overlay.IdempotencyKey == idempotencyKey {
				return overlay.OverlayID, nil
			}
		}
		return "", nil
	}
}

func bootstrapIngestAgentCeiling(ctx context.Context, invoker relay.ActorInvoker, bootstrapAdmin string) error {
	queryPayload, err := json.Marshal(catalog.GetCatalogReq{})
	if err != nil {
		return fmt.Errorf("marshal catalog query: %w", err)
	}
	rawSnapshot, err := invoker.InvokeActor(ctx, "SpaceCatalogActor", "global", "GetCatalogSnapshot", queryPayload)
	if err != nil {
		return fmt.Errorf("read catalog snapshot: %w", err)
	}
	if len(rawSnapshot) > 0 {
		var snapshot catalog.GetCatalogResp
		if err := json.Unmarshal(rawSnapshot, &snapshot); err != nil {
			return fmt.Errorf("decode catalog snapshot: %w", err)
		}
		if existing, ok := snapshot.Catalog.AgentCeilings[ingest.IngestAgentID]; ok &&
			ingestCeilingMatches(existing) {
			return nil
		}
	}
	cmd := catalog.CatalogCommandReq{
		Kind:      catalog.CmdSetAgentCeiling,
		Actor:     protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: bootstrapAdmin},
		SpacePath: "/",
		Ceiling: &domain.AgentCeiling{
			AgentID:         ingest.IngestAgentID,
			MaxPerm:         domain.PermRead | domain.PermWrite,
			AllowedPrefixes: []string{"/"},
		},
	}
	payload, err := json.Marshal(cmd)
	if err != nil {
		return fmt.Errorf("marshal agent ceiling command: %w", err)
	}
	raw, err := invoker.InvokeActor(ctx, "SpaceCatalogActor", "global", "ApplyCatalogCommand", payload)
	if err != nil {
		return err
	}
	var resp catalog.CatalogCommandResp
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &resp); err != nil {
			return fmt.Errorf("decode agent ceiling response: %w", err)
		}
	}
	if !resp.Accepted {
		code := strings.TrimSpace(resp.ErrorCode)
		if code == "" {
			code = "REJECTED"
		}
		return fmt.Errorf("catalog rejected ingest agent ceiling: %s", code)
	}
	return nil
}

func ingestCeilingMatches(ceiling domain.AgentCeiling) bool {
	return ceiling.MaxPerm == domain.PermRead|domain.PermWrite &&
		len(ceiling.AllowedPrefixes) == 1 && ceiling.AllowedPrefixes[0] == "/"
}

func (inst *serverInstance) stopIngestDispatcher() {
	if inst.embeddedIngest != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), serverShutdownTimeout)
		if err := inst.embeddedIngest.Stop(shutdownCtx); err != nil {
			inst.logf("erya: ingest dispatcher stop error: %s\n", inst.sanitize(err.Error()))
		}
		cancel()
		inst.embeddedIngest = nil
		inst.ingestDispatcher = nil
		return
	}
	if closer, ok := inst.ingestDispatcher.(interface{ Close() error }); ok && inst.ingestDispatcher != nil {
		if err := closer.Close(); err != nil {
			inst.logf("erya: ingest dispatcher close error: %s\n", inst.sanitize(err.Error()))
		}
	}
	inst.ingestDispatcher = nil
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
		EventPollInterval:             inst.opts.EventPollInterval,
		SearchBackend:                 backend,
		BlobStore:                     inst.blobStore,
		CollabStore:                   inst.collabStore,
		IngestDispatcher:              inst.ingestDispatcher,
		PublicOrigin:                  inst.opts.PublicOrigin,
		TrustedProxies:                inst.opts.TrustedProxies,
		TrustedServicePrincipals:      inst.opts.TrustedServicePrincipals,
		MaxServiceDelegationTTL:       inst.opts.MaxServiceDelegationTTL,
		ServiceDelegationScopeCeiling: inst.opts.ServiceDelegationScopeCeiling,
		StateDir:                      stateDir,
		BootstrapAdmin:                inst.opts.BootstrapAdmin,
		BackendID:                     backendID,
		BackendGeneration:             generation,
		EphemeralBackend:              inst.opts.InMemory,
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
	listener := inst.listener
	if listener == nil {
		inst.cleanupResources()
		return inst.wrapError("failed to listen", errors.New("server listener is not bound"))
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
	if inst.embeddedIngest != nil {
		inst.embeddedIngest.StopAdmission()
		if err := inst.embeddedIngest.Drain(shutdownCtx); err != nil {
			inst.logf("erya: http drain of embedded ingest worker failed: %s\n", inst.sanitize(err.Error()))
		}
	}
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
	inst.closeListener()
	inst.stopIndexer()
	inst.stopIngestDispatcher()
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

func (inst *serverInstance) closeListener() {
	if inst.listener != nil {
		_ = inst.listener.Close()
		inst.listener = nil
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
	if cause == nil {
		return generalError(nil, "%s", prefix)
	}
	message := inst.sanitize(cause.Error())
	if errors.Is(cause, dbmigrate.ErrSchemaNotInitialized) || errors.Is(cause, dbmigrate.ErrSchemaUpgradeRequired) {
		message += "; run 'erya db migrate' first"
	}
	return generalError(nil, "%s: %s", prefix, message)
}

func (inst *serverInstance) logf(format string, args ...any) {
	inst.logMu.Lock()
	defer inst.logMu.Unlock()
	_, _ = fmt.Fprintf(inst.cmd.ErrOrStderr(), format, args...)
}

func (inst *serverInstance) sanitize(text string) string {
	if inst.opts.PostgresDSN != "" {
		text = pgutil.SanitizeError(errors.New(text), inst.opts.PostgresDSN).Error()
	}
	return sanitizeErrorText(redactTokens(text, inst.secrets), "")
}

func serverSecrets(opts serverOptions) []string {
	secrets := make([]string, 0, 4)
	if opts.AuthToken != "" {
		secrets = append(secrets, opts.AuthToken)
	}
	if opts.NibToken != "" {
		secrets = append(secrets, opts.NibToken)
	}
	if opts.PostgresDSN != "" {
		secrets = append(secrets, opts.PostgresDSN)
		if trimmed := strings.TrimSpace(opts.PostgresDSN); trimmed != "" && trimmed != opts.PostgresDSN {
			secrets = append(secrets, trimmed)
		}
	}
	return secrets
}
