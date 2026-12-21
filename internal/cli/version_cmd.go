package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

// Build metadata overridable via `go build -ldflags`.
var (
	Version   = "dev"
	Commit    = "none"
	BuildDate = "unknown"
)

func newVersionCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print erya CLI version",
		Args:  noPositionalArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			info := rt.buildInfo
			if rt.opts.JSON {
				if err := WriteJSON(cmd.OutOrStdout(), info); err != nil {
					return generalError(err, "failed to write version output")
				}
				return nil
			}
			if _, err := fmt.Fprintf(
				cmd.OutOrStdout(),
				"erya %s (commit=%s, built=%s)\n",
				info.Version,
				info.Commit,
				info.BuildDate,
			); err != nil {
				return generalError(err, "failed to write version output")
			}
			return nil
		},
	}
}
