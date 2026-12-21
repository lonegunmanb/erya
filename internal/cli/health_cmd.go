package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

type healthResponse struct {
	Status string `json:"status"`
}

func newHealthCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "health",
		Short: "Check control-plane health",
		Args:  noPositionalArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := rt.healthClient()
			if err != nil {
				return err
			}
			if err := client.DoHealth(cmd.Context()); err != nil {
				return err
			}
			if rt.opts.JSON {
				if err := WriteJSON(cmd.OutOrStdout(), healthResponse{Status: "ok"}); err != nil {
					return generalError(err, "failed to write health output")
				}
				return nil
			}
			if _, err := fmt.Fprintln(cmd.OutOrStdout(), "ok"); err != nil {
				return generalError(err, "failed to write health output")
			}
			return nil
		},
	}
}
