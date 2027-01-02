package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/lonegunmanb/erya/internal/server"
	"github.com/spf13/cobra"
)

// BuildInfo is the version metadata rendered by `erya version`.
type BuildInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildDate string `json:"build_date"`
}

// Runtime carries resolved options and lazily initialized clients per CLI tree.
type Runtime struct {
	opts        GlobalOptions
	buildInfo   BuildInfo
	client      *Client
	onListening func(string)
}

// Client lazily validates the caller principal and builds the wire client.
func (r *Runtime) Client() (*Client, error) {
	if err := r.opts.validatePrincipal(); err != nil {
		return nil, err
	}
	return r.ensureClient()
}

func (r *Runtime) healthClient() (*Client, error) {
	return r.ensureClient()
}

func (r *Runtime) ensureClient() (*Client, error) {
	if r.client != nil {
		return r.client, nil
	}
	client, err := NewClient(r.opts)
	if err != nil {
		return nil, err
	}
	r.client = client
	return client, nil
}

type rootOptions struct {
	buildInfo   *BuildInfo
	onListening func(string)
}

// RootOption customizes command construction without global state.
type RootOption func(*rootOptions)

// WithBuildInfo injects version metadata (used by tests and release builds).
func WithBuildInfo(info BuildInfo) RootOption {
	return func(o *rootOptions) {
		o.buildInfo = &info
	}
}

// WithOnListening injects a callback invoked with the bound host:port once
// `erya server` starts listening.
func WithOnListening(fn func(addr string)) RootOption {
	return func(o *rootOptions) {
		o.onListening = fn
	}
}

func newRuntime(opts ...RootOption) *Runtime {
	resolved := rootOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&resolved)
		}
	}
	info := BuildInfo{Version: Version, Commit: Commit, BuildDate: BuildDate}
	if resolved.buildInfo != nil {
		info = *resolved.buildInfo
	}
	return &Runtime{buildInfo: info, onListening: resolved.onListening}
}

// NewRootCmd builds a fresh, isolated erya command tree.
func NewRootCmd(opts ...RootOption) *cobra.Command {
	return buildRootCmd(newRuntime(opts...))
}

func buildRootCmd(rt *Runtime) *cobra.Command {
	root := &cobra.Command{
		Use:           "erya",
		Short:         "erya control-plane CLI",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if isCompletionRequestCommand(cmd) {
				return usageError("shell completion is not supported")
			}
			cfg, err := ResolveConfig(cmd, os.Getenv)
			if err != nil {
				return err
			}
			rt.opts = cfg
			rt.client = nil
			if f := cmd.Flags().Lookup("case"); f != nil && f.Changed && f.Deprecated != "" {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Flag --%s has been deprecated, %s\n", f.Name, f.Deprecated)
			}
			return nil
		},
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetFlagErrorFunc(func(cmd *cobra.Command, _ error) error {
		return usageError("invalid command-line arguments for %s", cmd.CommandPath())
	})
	registerGlobalFlags(root)
	root.AddCommand(
		newHealthCmd(rt),
		newVersionCmd(rt),
		newServerCmd(rt),
		newDBCmd(rt),
		newAuthCmd(rt),
		newCatalogCmd(rt),
		newSpaceCmd(rt),
		newAgentCmd(rt),
		newLinkCmd(rt),
		extendEntityURICmd(newEntityCmd(rt), rt),
		newArchiveCmd(rt),
		newEvalCmd(rt),
		newSearchCmd(rt),
		newEventsCmd(rt),
		newBlobCmd(rt),
		extendWikiURICmd(newWikiCmd(rt), rt),
		extendDraftCollabCmd(newDraftCmd(rt), rt),
		newProcessCmd(rt),
		newInboxCmd(rt),
		newResolveCmd(rt),
		newMCPCmd(rt),
		newOverlayCmd(rt),
		newNibExecutorCmd(rt),
	)
	root.SetHelpCommand(newHelpCmd(root))
	return root
}

func newHelpCmd(root *cobra.Command) *cobra.Command {
	return &cobra.Command{
		Use:   "help [command]",
		Short: "Help about any command",
		Args:  cobra.ArbitraryArgs,
		RunE: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 {
				_ = root.Help()
				return nil
			}
			target, remaining, err := root.Find(args)
			if err != nil || target == nil || len(remaining) > 0 {
				return usageError("unknown help topic")
			}
			target.InitDefaultHelpFlag()
			target.InitDefaultVersionFlag()
			_ = target.Help()
			return nil
		},
	}
}

func noPositionalArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return usageError("unexpected positional arguments for %s", cmd.CommandPath())
	}
	return nil
}

func newGroupCommand(use, short string) *cobra.Command {
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usageError("unknown command %q for %q", args[0], cmd.CommandPath())
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
}

func isCompletionRequestCommand(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	for _, name := range []string{cmd.Name(), cmd.CalledAs()} {
		if name == cobra.ShellCompRequestCmd || name == cobra.ShellCompNoDescRequestCmd {
			return true
		}
	}
	return false
}

func registerGlobalFlags(root *cobra.Command) {
	flags := root.PersistentFlags()
	flags.String("server", DefaultServerURL, "control plane base URL (env ERYA_SERVER)")
	flags.String("principal-kind", DefaultPrincipalKind, "caller principal kind: USER or AGENT (env ERYA_PRINCIPAL_KIND)")
	flags.String("identity", "", "caller identity id (env ERYA_IDENTITY)")
	flags.String("on-behalf-of", "", "user identity an agent acts for (env ERYA_ON_BEHALF_OF)")
	flags.String("batch-id", "", "caller batch id (env ERYA_BATCH_ID)")
	flags.String("token", "", "bearer token for authenticated servers (env ERYA_TOKEN)")
	flags.String("delegation-token", "", "delegation credential token")
	flags.String("state-dir", "", "server state directory used to locate server.token (env ERYA_STATE_DIR)")
	flags.Bool("json", false, "render output as JSON (env ERYA_JSON)")
	flags.Duration("timeout", DefaultTimeout, "HTTP request timeout (env ERYA_TIMEOUT)")
}

// ExecuteContext runs the CLI with isolated writers and maps errors to exit codes.
func ExecuteContext(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout, stderr io.Writer,
	opts ...RootOption,
) error {
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	rt := newRuntime(opts...)
	cmd := buildRootCmd(rt)
	cmd.SetArgs(args)
	cmd.SetIn(stdin)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	executed, err := cmd.ExecuteContextC(ctx)
	if err == nil {
		return nil
	}
	safeErr := sanitizeReturnedError(err, executed, cmd, collectTokenCandidates(args, rt.opts.Token))
	_, _ = fmt.Fprintln(stderr, "erya: "+safeErr.Error())
	return safeErr
}

func sanitizeReturnedError(err error, executed, root *cobra.Command, tokens []string) *CLIError {
	var cliErr *CLIError
	if errors.As(err, &cliErr) && cliErr != nil {
		message := cliErr.Message
		if message == "" && cliErr.Cause != nil {
			message = cliErr.Cause.Error()
		}
		apiCode := cliErr.APICode
		if containsToken(apiCode, tokens) {
			apiCode = ""
		}
		details := make([]string, 0, len(cliErr.Details))
		for _, detail := range cliErr.Details {
			details = append(details, redactTokens(detail, tokens))
		}
		message = redactTokens(message, tokens)
		if cliErr.APICode != server.ErrCodeInvalidWikiSyntax {
			message = sanitizeErrorText(message, "")
		}
		return &CLIError{
			Code:    cliErr.Code,
			APICode: apiCode,
			Message: message,
			Details: details,
		}
	}
	path := root.CommandPath()
	if executed != nil {
		path = executed.CommandPath()
	}
	return invalidArgsError(path)
}

func invalidArgsError(commandPath string) *CLIError {
	return &CLIError{
		Code:    ExitUsage,
		Message: "invalid command-line arguments for " + commandPath,
	}
}

func collectTokenCandidates(args []string, resolved string) []string {
	var tokens []string
	addOne := func(value string) {
		if value == "" {
			return
		}
		for _, existing := range tokens {
			if existing == value {
				return
			}
		}
		tokens = append(tokens, value)
	}
	add := func(value string) {
		addOne(value)
		addOne(strings.Trim(value, " \t"))
	}
	add(os.Getenv(envToken))
	add(resolved)
	for i, arg := range args {
		switch {
		case arg == "--token" && i+1 < len(args):
			add(args[i+1])
		case strings.HasPrefix(arg, "--token="):
			add(strings.TrimPrefix(arg, "--token="))
		}
	}
	sort.Slice(tokens, func(i, j int) bool { return len(tokens[i]) > len(tokens[j]) })
	return tokens
}

func containsToken(text string, tokens []string) bool {
	for _, token := range tokens {
		if token != "" && strings.Contains(text, token) {
			return true
		}
	}
	return false
}

func redactTokens(text string, tokens []string) string {
	for _, token := range tokens {
		if token != "" {
			text = strings.ReplaceAll(text, token, "[REDACTED]")
		}
	}
	return text
}
