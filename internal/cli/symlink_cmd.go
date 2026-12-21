package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/spf13/cobra"
)

type registerSymlinkRequest struct {
	LinkID            string             `json:"link_id"`
	ViaSpacePath      string             `json:"via_space_path"`
	HostSpacePath     string             `json:"host_space_path"`
	EntityID          string             `json:"entity_id"`
	Mode              domain.SymlinkMode `json:"mode"`
	AllowedPredicates []string           `json:"allowed_predicates,omitempty"`
}

func newSymlinkCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("symlink", "Manage cross-space symlinks")
	cmd.AddCommand(newSymlinkCreateCmd(rt), newSymlinkRmCmd(rt))
	return cmd
}

func newSymlinkCreateCmd(rt *Runtime) *cobra.Command {
	var linkID, via, host, entityID, modeRaw string
	var predicates []string
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Register a symlink between spaces",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			mode, err := parseSymlinkMode(modeRaw)
			if err != nil {
				return err
			}
			payload := registerSymlinkRequest{
				LinkID:            linkID,
				ViaSpacePath:      via,
				HostSpacePath:     host,
				EntityID:          entityID,
				Mode:              mode,
				AllowedPredicates: predicates,
			}
			return runCatalogCommand(
				cmd, rt, http.MethodPost, "/api/v1/symlinks", payload, true,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf(
						"symlink %s created (accepted=%t epoch=%d)",
						escapeTextValue(linkID), resp.Accepted, resp.Epoch,
					)
				},
			)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&linkID, "id", "", "symlink identifier")
	flags.StringVar(&via, "via", "", "via space path")
	flags.StringVar(&host, "host", "", "host space path")
	flags.StringVar(&entityID, "entity", "", "entity identifier")
	flags.StringVar(&modeRaw, "mode", "", "symlink mode: RO or RW")
	flags.StringSliceVar(&predicates, "predicate", nil, "allowed predicate (repeatable)")
	for _, name := range []string{"id", "via", "host", "entity", "mode"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}

func newSymlinkRmCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "rm <link-id>",
		Short: "Remove a symlink",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(args[0]) == "" {
				return usageError("link id must not be empty")
			}
			path := "/api/v1/symlinks/" + url.PathEscape(args[0])
			return runCatalogCommand(
				cmd, rt, http.MethodDelete, path, nil, true,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf(
						"symlink %s removed (accepted=%t epoch=%d)",
						escapeTextValue(args[0]), resp.Accepted, resp.Epoch,
					)
				},
			)
		},
	}
}

func parseSymlinkMode(raw string) (domain.SymlinkMode, error) {
	mode := domain.SymlinkMode(strings.TrimSpace(raw))
	switch mode {
	case domain.SymlinkRO, domain.SymlinkRW:
		return mode, nil
	default:
		return "", usageError("invalid symlink mode %q", raw)
	}
}
