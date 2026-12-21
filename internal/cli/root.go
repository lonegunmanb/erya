package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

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
	opts      GlobalOptions
	buildInfo BuildInfo
	client    *Client
}

// Client lazily validates the caller principal and builds the wire client.
func (r *Runtime) Client() (*Client, error) {
	return r.ensureClient(true)
}

func (r *Runtime) healthClient() (*Client, error) {
	return r.ensureClient(false)
}

func (r *Runtime) ensureClient(requirePrincipal bool) (*Client, error) {
	if requirePrincipal || r.opts.hasPrincipalInput() {
		if err := r.opts.validatePrincipal(); err != nil {
			return nil, err
		}
	}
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
	buildInfo *BuildInfo
}

// RootOption customizes command construction without global state.
type RootOption func(*rootOptions)

// WithBuildInfo injects version metadata (used by tests and release builds).
func WithBuildInfo(info BuildInfo) RootOption {
	return func(o *rootOptions) {
		o.buildInfo = &info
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
	return &Runtime{buildInfo: info}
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
			cfg, err := ResolveConfig(cmd, os.Getenv)
			if err != nil {
				return err
			}
			rt.opts = cfg
			rt.client = nil
			return nil
		},
	}
	registerGlobalFlags(root)
	root.AddCommand(newHealthCmd(rt), newVersionCmd(rt))
	return root
}

func registerGlobalFlags(root *cobra.Command) {
	flags := root.PersistentFlags()
	flags.String("server", DefaultServerURL, "control plane base URL (env ERYA_SERVER)")
	flags.String("principal-kind", DefaultPrincipalKind, "caller principal kind: USER or AGENT (env ERYA_PRINCIPAL_KIND)")
	flags.String("identity", "", "caller identity id (env ERYA_IDENTITY)")
	flags.String("on-behalf-of", "", "user identity an agent acts for (env ERYA_ON_BEHALF_OF)")
	flags.String("batch-id", "", "caller batch id (env ERYA_BATCH_ID)")
	flags.String("token", "", "bearer token for authenticated servers (env ERYA_TOKEN)")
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
	err := cmd.ExecuteContext(ctx)
	if err == nil {
		return nil
	}
	var cliErr *CLIError
	if !errors.As(err, &cliErr) {
		err = &CLIError{Code: ExitUsage, Message: err.Error(), Cause: err}
	}
	message := err.Error()
	if rt.opts.Token != "" {
		message = strings.ReplaceAll(message, rt.opts.Token, "[REDACTED]")
	}
	_, _ = fmt.Fprintln(stderr, "erya: "+message)
	return err
}
