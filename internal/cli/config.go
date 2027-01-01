package cli

import (
	"net"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/spf13/cobra"
)

// Default configuration values for every erya CLI command.
const (
	DefaultServerURL     = "http://127.0.0.1:8080"
	DefaultPrincipalKind = "USER"
	DefaultTimeout       = 15 * time.Second

	envServer        = "ERYA_SERVER"
	envPrincipalKind = "ERYA_PRINCIPAL_KIND"
	envIdentity      = "ERYA_IDENTITY"
	envOnBehalfOf    = "ERYA_ON_BEHALF_OF"
	envBatchID       = "ERYA_BATCH_ID"
	envToken         = "ERYA_TOKEN"
	envJSON          = "ERYA_JSON"
	envTimeout       = "ERYA_TIMEOUT"
)

// GlobalOptions holds the resolved Flag > ERYA_* Env > Default configuration.
type GlobalOptions struct {
	Server        string
	PrincipalKind string
	Identity      string
	OnBehalfOf    string
	BatchID       string
	Token         string
	StateDir      string
	JSON          bool
	Timeout       time.Duration
}

// ResolveConfig resolves and validates the layered CLI configuration.
func ResolveConfig(cmd *cobra.Command, envLookup func(string) string) (GlobalOptions, error) {
	var opts GlobalOptions
	server, err := ValidateServerURL(resolveString(cmd, envLookup, "server", envServer, DefaultServerURL))
	if err != nil {
		return opts, err
	}
	kind := strings.ToUpper(strings.TrimSpace(
		resolveString(cmd, envLookup, "principal-kind", envPrincipalKind, DefaultPrincipalKind),
	))
	if kind != string(protocol.PrincipalUser) && kind != string(protocol.PrincipalAgent) {
		return opts, usageError("principal-kind must be USER or AGENT")
	}
	identity := resolveString(cmd, envLookup, "identity", envIdentity, "")
	if err := ValidateHeaderValue("identity", identity); err != nil {
		return opts, err
	}
	onBehalfOf := resolveString(cmd, envLookup, "on-behalf-of", envOnBehalfOf, "")
	if err := ValidateHeaderValue("on-behalf-of", onBehalfOf); err != nil {
		return opts, err
	}
	if kind == string(protocol.PrincipalUser) && onBehalfOf != "" {
		return opts, usageError("on-behalf-of is only allowed for AGENT principals")
	}
	batchID := resolveString(cmd, envLookup, "batch-id", envBatchID, "")
	if err := ValidateHeaderValue("batch-id", batchID); err != nil {
		return opts, err
	}
	token := resolveString(cmd, envLookup, "token", envToken, "")
	stateDir := strings.TrimSpace(resolveString(cmd, envLookup, "state-dir", envServerStateDir, ""))
	if token == "" && !tokenExplicitlyConfigured(cmd, envLookup) && !delegationTokenConfigured(cmd) {
		stateDirExplicit := flagChanged(cmd, "state-dir") && stateDir != ""
		token, err = resolvePersistedServerToken(server, stateDir, stateDirExplicit)
		if err != nil {
			return opts, err
		}
	}
	if err := validateBearerToken(token); err != nil {
		return opts, err
	}
	jsonOutput, err := resolveBoolFlag(cmd, envLookup)
	if err != nil {
		return opts, err
	}
	timeout, err := resolveTimeoutFlag(cmd, envLookup)
	if err != nil {
		return opts, err
	}
	opts = GlobalOptions{
		Server:        server,
		PrincipalKind: kind,
		Identity:      identity,
		OnBehalfOf:    onBehalfOf,
		BatchID:       batchID,
		Token:         token,
		StateDir:      stateDir,
		JSON:          jsonOutput,
		Timeout:       timeout,
	}
	return opts, nil
}

func tokenExplicitlyConfigured(cmd *cobra.Command, envLookup func(string) string) bool {
	if flagChanged(cmd, "token") {
		return true
	}
	return envLookup != nil && envLookup(envToken) != ""
}

func delegationTokenConfigured(cmd *cobra.Command) bool {
	if !flagChanged(cmd, "delegation-token") {
		return false
	}
	return strings.TrimSpace(getStringFlag(cmd, "delegation-token")) != ""
}

func resolvePersistedServerToken(server, stateDir string, stateDirExplicit bool) (string, error) {
	if !stateDirExplicit && !isLoopbackServerURL(server) {
		return "", nil
	}
	if stateDir == "" {
		stateDir = serverDefaultStateDir
	}
	tokenPath := filepath.Join(stateDir, serverTokenFilename)
	token, present, err := readPersistedServerToken(tokenPath)
	if err != nil {
		return "", err
	}
	if !present {
		return "", nil
	}
	return token, nil
}

func isLoopbackServerURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ValidateServerURL rejects non-http(s) schemes, embedded credentials, and
// empty hosts, returning the normalized base URL without trailing slashes.
func ValidateServerURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", usageError("server URL must not be empty")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", usageError("invalid server URL")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", usageError("server URL scheme must be http or https")
	}
	if parsed.User != nil {
		return "", usageError("server URL must not contain embedded credentials")
	}
	if parsed.Opaque != "" || parsed.Host == "" || parsed.Hostname() == "" {
		return "", usageError("server URL must include a non-empty host")
	}
	parsed.Scheme = scheme
	escapedPath := strings.TrimRight(parsed.EscapedPath(), "/")
	decodedPath, rawPath, err := parseEscapedPath(escapedPath)
	if err != nil {
		return "", usageError("invalid server URL")
	}
	parsed.Path = decodedPath
	parsed.RawPath = rawPath
	parsed.Fragment = ""
	parsed.RawFragment = ""
	return parsed.String(), nil
}

// ValidateHeaderValue rejects control characters that could enable header
// injection. Error messages never echo the offending value.
func ValidateHeaderValue(name, value string) error {
	for i := 0; i < len(value); i++ {
		b := value[i]
		if b < 0x20 || b == 0x7f {
			return usageError("header %s contains invalid control characters", name)
		}
	}
	return nil
}

// validateBearerToken rejects tokens whose wire representation would differ
// from the configured value after HTTP header trimming.
func validateBearerToken(token string) error {
	if err := ValidateHeaderValue("token", token); err != nil {
		return err
	}
	if token != "" && strings.Trim(token, " \t") != token {
		return usageError("token must not contain leading or trailing whitespace")
	}
	return nil
}

func (o GlobalOptions) callerPrincipal() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{
		Kind:           protocol.PrincipalKind(o.PrincipalKind),
		IdentityID:     o.Identity,
		OnBehalfOfUser: o.OnBehalfOf,
		BatchID:        o.BatchID,
	}
}

func (o GlobalOptions) validatePrincipal() error {
	if err := o.callerPrincipal().Validate(); err != nil {
		return usageError("invalid caller principal: %v", err)
	}
	return nil
}

func resolveString(
	cmd *cobra.Command,
	envLookup func(string) string,
	flagName, envKey, def string,
) string {
	if flagChanged(cmd, flagName) {
		return getStringFlag(cmd, flagName)
	}
	if envLookup != nil {
		if v := envLookup(envKey); v != "" {
			return v
		}
	}
	return def
}

func resolveBoolFlag(cmd *cobra.Command, envLookup func(string) string) (bool, error) {
	if flagChanged(cmd, "json") {
		v, err := getBoolFlag(cmd, "json")
		if err != nil {
			return false, usageError("invalid --json value")
		}
		return v, nil
	}
	if envLookup != nil {
		if raw := envLookup(envJSON); raw != "" {
			switch strings.ToLower(strings.TrimSpace(raw)) {
			case "1", "true":
				return true, nil
			case "0", "false":
				return false, nil
			default:
				return false, usageError("invalid boolean value for %s", envJSON)
			}
		}
	}
	return false, nil
}

func resolveTimeoutFlag(cmd *cobra.Command, envLookup func(string) string) (time.Duration, error) {
	var timeout time.Duration
	switch {
	case flagChanged(cmd, "timeout"):
		v, err := getDurationFlag(cmd, "timeout")
		if err != nil {
			return 0, usageError("invalid --timeout value")
		}
		timeout = v
	case envLookup != nil && envLookup(envTimeout) != "":
		v, err := time.ParseDuration(envLookup(envTimeout))
		if err != nil {
			return 0, usageError("invalid duration value for %s", envTimeout)
		}
		timeout = v
	default:
		timeout = DefaultTimeout
	}
	if timeout <= 0 {
		return 0, usageError("timeout must be greater than 0")
	}
	return timeout, nil
}

func flagChanged(cmd *cobra.Command, name string) bool {
	if cmd == nil {
		return false
	}
	if f := cmd.Flags().Lookup(name); f != nil && f.Changed {
		return true
	}
	if f := cmd.InheritedFlags().Lookup(name); f != nil && f.Changed {
		return true
	}
	if root := cmd.Root(); root != nil {
		if f := root.PersistentFlags().Lookup(name); f != nil && f.Changed {
			return true
		}
	}
	return false
}

func getStringFlag(cmd *cobra.Command, name string) string {
	if f := cmd.Flags().Lookup(name); f != nil && f.Changed {
		if v, err := cmd.Flags().GetString(name); err == nil {
			return v
		}
	}
	if f := cmd.InheritedFlags().Lookup(name); f != nil && f.Changed {
		if v, err := cmd.InheritedFlags().GetString(name); err == nil {
			return v
		}
	}
	if root := cmd.Root(); root != nil {
		if f := root.PersistentFlags().Lookup(name); f != nil && f.Changed {
			if rv, rootErr := root.PersistentFlags().GetString(name); rootErr == nil {
				return rv
			}
		}
	}
	v, err := cmd.Flags().GetString(name)
	if err == nil {
		return v
	}
	if root := cmd.Root(); root != nil {
		if rv, rootErr := root.PersistentFlags().GetString(name); rootErr == nil {
			return rv
		}
	}
	return ""
}

func getBoolFlag(cmd *cobra.Command, name string) (bool, error) {
	v, err := cmd.Flags().GetBool(name)
	if err == nil {
		return v, nil
	}
	if root := cmd.Root(); root != nil {
		return root.PersistentFlags().GetBool(name)
	}
	return false, err
}

func getDurationFlag(cmd *cobra.Command, name string) (time.Duration, error) {
	v, err := cmd.Flags().GetDuration(name)
	if err == nil {
		return v, nil
	}
	if root := cmd.Root(); root != nil {
		return root.PersistentFlags().GetDuration(name)
	}
	return 0, err
}
