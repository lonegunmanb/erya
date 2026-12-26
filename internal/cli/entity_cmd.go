package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/spf13/cobra"
)

const (
	entityPreviewPath        = "/api/v1/entities/preview"
	entityMovePath           = "/api/v1/entities/move"
	entitySettingsPathPrefix = "/api/v1/entities/"
	entityRegisterPath       = "/api/v1/entities"
)

type entitySettingsRequest struct {
	SpacePath       string            `json:"space_path"`
	Visibility      domain.Visibility `json:"visibility,omitempty"`
	AutoAcceptLinks *bool             `json:"auto_accept_links,omitempty"`
}

func newEntityCmd(rt *Runtime) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "entity",
		Short: "Inspect and manage entities across readable spaces",
	}
	cmd.AddCommand(
		newEntityCreateCmd(rt),
		newEntityPreviewCmd(rt),
		newEntityMoveCmd(rt),
		newEntitySettingsCmd(rt),
		newEntityArchiveCmd(rt),
	)
	return cmd
}

func newEntityCreateCmd(rt *Runtime) *cobra.Command {
	var spacePath, kindRaw string
	cmd := &cobra.Command{
		Use:   "create <entity-id>",
		Short: "Register a catalog entity with an explicit ObjectKind",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entityID := args[0]
			if strings.TrimSpace(entityID) == "" {
				return usageError("entity id must not be blank")
			}
			if strings.TrimSpace(spacePath) == "" {
				return usageError("--space is required")
			}
			if cmd.Flags().Changed("kind") && strings.TrimSpace(kindRaw) == "" {
				return usageError("--kind must not be blank")
			}
			kind, err := domain.ParseObjectKind(kindRaw)
			if err != nil {
				return usageError(
					"invalid --kind %q: must be entity, type, event, process_definition, or process_instance",
					kindRaw,
				)
			}
			req := catalog.RegisterEntityReq{
				EntityID:       entityID,
				OwnerSpacePath: spacePath,
				ObjectKind:     kind,
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			resp, err := client.RegisterEntity(cmd.Context(), req)
			if err != nil {
				return err
			}
			if rt.opts.JSON {
				return writeJSONOutput(cmd, resp)
			}
			if _, err := fmt.Fprintf(
				cmd.OutOrStdout(),
				"entity %s created kind=%s space=%s\n",
				escapeTextValue(entityID),
				kind,
				escapeTextValue(spacePath),
			); err != nil {
				return generalError(err, "failed to write output")
			}
			return nil
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&spacePath, "space", "", "owning space path (required)")
	flags.StringVar(
		&kindRaw,
		"kind",
		string(domain.ObjectKindEntity),
		"object kind: entity, type, event, process_definition, process_instance",
	)
	return cmd
}

func newEntityPreviewCmd(rt *Runtime) *cobra.Command {
	var maxHops, maxDegree int
	var includeNonActive bool
	cmd := &cobra.Command{
		Use:   "preview <entity-id>",
		Short: "Preview an entity's cross-space relationship graph",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entityID := args[0]
			if strings.TrimSpace(entityID) == "" {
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
				IncludeNonActiveLinks:    includeNonActive,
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
	cmd.Flags().BoolVar(&includeNonActive, "include-non-active-links", false, "include pending and non-active peer links")
	return cmd
}

func newEntityMoveCmd(rt *Runtime) *cobra.Command {
	var from, to, visibilityRaw string
	var autoAccept bool
	cmd := &cobra.Command{
		Use:   "move <entity-id>",
		Short: "Move an entity between spaces",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entityID := args[0]
			if strings.TrimSpace(entityID) == "" {
				return usageError("entity id must not be blank")
			}
			if strings.TrimSpace(from) == "" {
				return usageError("--from is required")
			}
			if strings.TrimSpace(to) == "" {
				return usageError("--to is required")
			}
			req := domain.MoveEntityReq{
				EntityID:      entityID,
				FromSpacePath: from,
				ToSpacePath:   to,
			}
			if cmd.Flags().Changed("visibility") {
				visibility, err := parseVisibility(visibilityRaw)
				if err != nil {
					return err
				}
				req.NewVisibility = &visibility
			}
			if cmd.Flags().Changed("auto-accept-links") {
				req.NewAutoAccept = &autoAccept
			}
			return runCatalogCommand(
				cmd, rt, http.MethodPost, entityMovePath, req, true,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf(
						"entity %s moved %s -> %s (accepted=%t epoch=%d)",
						escapeTextValue(entityID), escapeTextValue(from), escapeTextValue(to),
						resp.Accepted, resp.Epoch,
					)
				},
			)
		},
	}
	cmd.Flags().StringVar(&from, "from", "", "source space path (required)")
	cmd.Flags().StringVar(&to, "to", "", "target space path (required)")
	cmd.Flags().StringVar(&visibilityRaw, "visibility", "", "new visibility: PUBLIC, INTERNAL, PRIVATE")
	cmd.Flags().BoolVar(&autoAccept, "auto-accept-links", false, "new auto-accept-links setting")
	return cmd
}

func newEntitySettingsCmd(rt *Runtime) *cobra.Command {
	var spacePath, visibilityRaw string
	var autoAccept bool
	cmd := &cobra.Command{
		Use:   "settings <entity-id>",
		Short: "Update entity visibility and auto-accept settings",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entityID := args[0]
			if strings.TrimSpace(entityID) == "" {
				return usageError("entity id must not be blank")
			}
			if strings.TrimSpace(spacePath) == "" {
				return usageError("--space is required")
			}
			visibilityChanged := cmd.Flags().Changed("visibility")
			autoChanged := cmd.Flags().Changed("auto-accept-links")
			if !visibilityChanged && !autoChanged {
				return usageError("one of --visibility or --auto-accept-links is required")
			}
			req := entitySettingsRequest{SpacePath: spacePath}
			if visibilityChanged {
				visibility, err := parseVisibility(visibilityRaw)
				if err != nil {
					return err
				}
				req.Visibility = visibility
			}
			if autoChanged {
				req.AutoAcceptLinks = &autoAccept
			}
			path := entitySettingsPathPrefix + url.PathEscape(entityID) + "/settings"
			return runCatalogCommand(
				cmd, rt, http.MethodPut, path, req, true,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf(
						"entity %s settings updated (accepted=%t epoch=%d)",
						escapeTextValue(entityID), resp.Accepted, resp.Epoch,
					)
				},
			)
		},
	}
	cmd.Flags().StringVar(&spacePath, "space", "", "owning space path (required)")
	cmd.Flags().StringVar(&visibilityRaw, "visibility", "", "new visibility: PUBLIC, INTERNAL, PRIVATE")
	cmd.Flags().BoolVar(&autoAccept, "auto-accept-links", false, "new auto-accept-links setting")
	return cmd
}

func writePreviewOutput(w io.Writer, resp domain.GraphPreviewResp) error {
	rows := make([][]string, 0, len(resp.Nodes))
	for _, node := range resp.Nodes {
		rows = append(rows, previewNodeRow(node))
	}
	if err := WriteTable(w, []string{"ENTITY", "KIND", "VISIBLE_SPACES", "DEGREE"}, rows); err != nil {
		return generalError(err, "failed to write output")
	}
	if _, err := fmt.Fprintf(
		w,
		"root=%s nodes=%d edges=%d restricted_refs=%d recommendation=%s\n",
		escapeTextValue(resp.RootEntityID),
		len(resp.Nodes),
		len(resp.Edges),
		resp.RestrictedRefs,
		resp.Recommendation,
	); err != nil {
		return generalError(err, "failed to write output")
	}
	return nil
}

func previewNodeRow(node domain.GraphNode) []string {
	if node.Opaque {
		return []string{"[REDACTED]", "REDACTED", "", strconv.Itoa(node.TotalDegree)}
	}
	return []string{
		escapeTextValue(node.EntityID),
		node.EntityKind,
		strings.Join(node.VisibleSpaces, ","),
		strconv.Itoa(node.TotalDegree),
	}
}
