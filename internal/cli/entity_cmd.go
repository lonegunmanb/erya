package cli

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/spf13/cobra"
)

const entityPreviewPath = "/api/v1/entities/preview"

func newEntityCmd(rt *Runtime) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "entity",
		Short: "Inspect entities across readable spaces",
	}
	cmd.AddCommand(newEntityPreviewCmd(rt))
	return cmd
}

func newEntityPreviewCmd(rt *Runtime) *cobra.Command {
	var maxHops, maxDegree int
	cmd := &cobra.Command{
		Use:   "preview <entity-id>",
		Short: "Preview an entity's cross-space relationship graph",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entityID := strings.TrimSpace(args[0])
			if entityID == "" {
				return usageError("entity id must not be blank")
			}
			if maxHops < 0 {
				return usageError("--max-hops must be non-negative")
			}
			if maxDegree < 0 {
				return usageError("--max-degree must be non-negative")
			}
			req := domain.GraphPreviewReq{
				EntityID:                 entityID,
				MaxHops:                  maxHops,
				SuperNodeDegreeThreshold: maxDegree,
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp domain.GraphPreviewResp
			if err := client.DoJSON(cmd.Context(), http.MethodPost, entityPreviewPath, nil, req, &resp); err != nil {
				return err
			}
			if rt.opts.JSON {
				return writeJSONOutput(cmd, resp)
			}
			return writePreviewOutput(cmd.OutOrStdout(), resp)
		},
	}
	cmd.Flags().IntVar(&maxHops, "max-hops", 0, "maximum graph hops (0 uses server default)")
	cmd.Flags().IntVar(&maxDegree, "max-degree", 0, "super-node degree threshold (0 uses server default)")
	return cmd
}

func writePreviewOutput(w io.Writer, resp domain.GraphPreviewResp) error {
	rows := make([][]string, 0, len(resp.Nodes))
	for _, node := range resp.Nodes {
		rows = append(rows, []string{
			node.EntityID,
			node.EntityKind,
			strings.Join(node.VisibleSpaces, ","),
			strconv.Itoa(node.TotalDegree),
		})
	}
	if err := WriteTable(w, []string{"ENTITY", "KIND", "VISIBLE_SPACES", "DEGREE"}, rows); err != nil {
		return generalError(err, "failed to write output")
	}
	if _, err := fmt.Fprintf(
		w,
		"root=%s nodes=%d edges=%d restricted_refs=%d recommendation=%s\n",
		resp.RootEntityID,
		len(resp.Nodes),
		len(resp.Edges),
		resp.RestrictedRefs,
		resp.Recommendation,
	); err != nil {
		return generalError(err, "failed to write output")
	}
	return nil
}
