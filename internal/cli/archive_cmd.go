package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/spf13/cobra"
)

const (
	archiveSpacePath    = "/api/v1/spaces/archive"
	archiveEntitiesPath = "/api/v1/entities/archive"
	archiveBinPath      = "/api/v1/archive-bin"
	archiveRestorePath  = "/api/v1/archive-bin/restore"
)

func newArchiveCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("archive", "Browse and restore archived content")
	cmd.AddCommand(
		newArchiveListCmd(rt),
		newArchiveRestoreCmd(rt),
	)
	return cmd
}

func newSpaceArchiveCmd(rt *Runtime) *cobra.Command {
	var confirmPath, reason string
	cmd := &cobra.Command{
		Use:   "archive <space-path>",
		Short: "Archive a directory and its active descendants",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(confirmPath) == "" {
				return usageError("--confirm-path is required")
			}
			if strings.TrimSpace(reason) == "" {
				return usageError("--reason is required")
			}
			req := server.ArchiveSpaceHTTPReq{
				SpacePath:   args[0],
				ConfirmPath: confirmPath,
				Reason:      reason,
			}
			return runCatalogCommand(
				cmd, rt, http.MethodPost, archiveSpacePath, req, true,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf("space %s archived (accepted=%t epoch=%d)",
						escapeTextValue(args[0]), resp.Accepted, resp.Epoch)
				},
			)
		},
	}
	cmd.Flags().StringVar(&confirmPath, "confirm-path", "", "confirmation path matching the target space (required)")
	cmd.Flags().StringVar(&reason, "reason", "", "archive reason (required)")
	return cmd
}

func newEntityArchiveCmd(rt *Runtime) *cobra.Command {
	var spacePath, reason string
	cmd := &cobra.Command{
		Use:   "archive <entity-id>...",
		Short: "Archive one or more entities owned by a space",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(spacePath) == "" {
				return usageError("--space is required")
			}
			if strings.TrimSpace(reason) == "" {
				return usageError("--reason is required")
			}
			req := server.ArchiveEntitiesHTTPReq{
				SpacePath: spacePath,
				EntityIDs: args,
				Reason:    reason,
			}
			return runCatalogCommand(
				cmd, rt, http.MethodPost, archiveEntitiesPath, req, true,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf("archived %d entity(s) in %s (accepted=%t epoch=%d)",
						len(args), escapeTextValue(spacePath), resp.Accepted, resp.Epoch)
				},
			)
		},
	}
	cmd.Flags().StringVar(&spacePath, "space", "", "owner space path (required)")
	cmd.Flags().StringVar(&reason, "reason", "", "archive reason (required)")
	return cmd
}

func newArchiveListCmd(rt *Runtime) *cobra.Command {
	var kind, query string
	var limit int
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List archived spaces, entities, and claims visible to the caller",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			values := url.Values{}
			normalizedKind := strings.ToUpper(strings.TrimSpace(kind))
			if normalizedKind == "" {
				normalizedKind = string(domain.ArchiveKindAll)
			}
			switch domain.ArchiveKind(normalizedKind) {
			case domain.ArchiveKindAll, domain.ArchiveKindSpace,
				domain.ArchiveKindEntity, domain.ArchiveKindClaim:
			default:
				return usageError("invalid --kind value")
			}
			if cmd.Flags().Changed("kind") || normalizedKind != string(domain.ArchiveKindAll) {
				values.Set("kind", normalizedKind)
			}
			if cmd.Flags().Changed("q") || strings.TrimSpace(query) != "" {
				values.Set("q", query)
			}
			if cmd.Flags().Changed("limit") || limit != 0 {
				if limit <= 0 {
					return usageError("--limit must be positive")
				}
				values.Set("limit", strconv.Itoa(limit))
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var raw json.RawMessage
			if err := client.DoJSON(cmd.Context(), http.MethodGet, archiveBinPath, values, nil, &raw); err != nil {
				return err
			}
			if rt.opts.JSON {
				return writeRawJSON(cmd, raw)
			}
			var resp server.ArchiveBinResp
			if err := json.Unmarshal(raw, &resp); err != nil {
				return generalError(err, "failed to decode archive list")
			}
			for _, row := range resp.Items {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n",
					row.Kind, escapeTextValue(row.SpacePath), escapeTextValue(row.ID)); err != nil {
					return generalError(err, "failed to write archive list")
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&kind, "kind", string(domain.ArchiveKindAll), "archive kind: ALL, SPACE, ENTITY, CLAIM")
	cmd.Flags().StringVar(&query, "q", "", "filter text")
	cmd.Flags().IntVar(&limit, "limit", 0, "maximum rows to return")
	return cmd
}

func newArchiveRestoreCmd(rt *Runtime) *cobra.Command {
	var kind, toSpace string
	var withParents, restoreLocalClaims bool
	cmd := &cobra.Command{
		Use:   "restore <id>",
		Short: "Restore an archived space or entity",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			normalizedKind := strings.ToUpper(strings.TrimSpace(kind))
			switch domain.ArchiveKind(normalizedKind) {
			case domain.ArchiveKindSpace, domain.ArchiveKindEntity:
			default:
				return usageError("--kind must be SPACE or ENTITY")
			}
			req := server.RestoreArchivedHTTPReq{
				Kind:               domain.ArchiveKind(normalizedKind),
				ID:                 args[0],
				ToSpacePath:        toSpace,
				WithParents:        withParents,
				RestoreLocalClaims: restoreLocalClaims,
			}
			return runCatalogCommand(
				cmd, rt, http.MethodPost, archiveRestorePath, req, true,
				func(resp catalogCommandResponse) string {
					return fmt.Sprintf("restored %s %s (accepted=%t epoch=%d)",
						normalizedKind, escapeTextValue(args[0]), resp.Accepted, resp.Epoch)
				},
			)
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "archive kind: SPACE or ENTITY (required)")
	cmd.Flags().StringVar(&toSpace, "to-space", "", "destination space for entity restore")
	cmd.Flags().BoolVar(&withParents, "with-parents", false, "restore archived ancestor spaces")
	cmd.Flags().BoolVar(&restoreLocalClaims, "restore-local-claims", false, "restore locally archived claims")
	return cmd
}
