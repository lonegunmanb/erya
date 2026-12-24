package cli

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/spf13/cobra"
)

func newWikiCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("wiki", "Read and edit entity wiki documents")
	cmd.AddCommand(
		newWikiGetCmd(rt),
		newWikiPutCmd(rt),
		newWikiProposalsCmd(rt),
		newWikiReviewCmd(rt),
	)
	return cmd
}

func newDraftCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("draft", "Manage personal wiki drafts")
	cmd.AddCommand(
		newDraftListCmd(rt),
		newDraftGetCmd(rt),
		newDraftPutCmd(rt),
		newDraftRmCmd(rt),
	)
	return cmd
}

func newWikiGetCmd(rt *Runtime) *cobra.Command {
	var version uint64
	cmd := &cobra.Command{
		Use:   "get <entity-id>",
		Short: "Show a hydrated entity wiki document",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entityID := args[0]
			if strings.TrimSpace(entityID) == "" {
				return usageError("entity id must not be blank")
			}
			query := url.Values{}
			if cmd.Flags().Changed("version") {
				query.Set("version", strconv.FormatUint(version, 10))
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			path := "/api/v1/wiki/" + url.PathEscape(entityID)
			var resp server.WikiReadResp
			if err := client.DoJSON(cmd.Context(), http.MethodGet, path, query, nil, &resp); err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
	cmd.Flags().Uint64Var(&version, "version", 0, "specific wiki document version to read")
	return cmd
}

func newWikiPutCmd(rt *Runtime) *cobra.Command {
	var baseVersion uint64
	var summary, file, retractLinksJSON string
	cmd := &cobra.Command{
		Use:   "put <entity-id>",
		Short: "Create or update an entity wiki document",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entityID := args[0]
			if strings.TrimSpace(entityID) == "" {
				return usageError("entity id must not be blank")
			}
			if !cmd.Flags().Changed("base-version") {
				return usageError("--base-version is required")
			}
			markdown, err := readMarkdownPayload(file, cmd)
			if err != nil {
				return err
			}
			var retractLinks []collab.RetractLinkSpec
			if strings.TrimSpace(retractLinksJSON) != "" {
				if err := json.Unmarshal([]byte(retractLinksJSON), &retractLinks); err != nil {
					return usageError("invalid --retract-links JSON: %s", err.Error())
				}
			}
			req := server.WikiPutReq{BaseVersion: baseVersion, ContentMarkdown: markdown, Summary: summary, RetractLinks: retractLinks}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			path := "/api/v1/wiki/" + url.PathEscape(entityID)
			var resp server.WikiPutResp
			if err := client.DoJSON(cmd.Context(), http.MethodPut, path, nil, req, &resp); err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
	flags := cmd.Flags()
	flags.Uint64Var(&baseVersion, "base-version", 0, "current wiki document version (required)")
	flags.StringVar(&summary, "summary", "", "edit summary")
	flags.StringVar(&file, "file", "", "path to Markdown content, or - for stdin (required)")
	flags.StringVar(&retractLinksJSON, "retract-links", "", "JSON array of retract_links specs")
	return cmd
}

func newWikiProposalsCmd(rt *Runtime) *cobra.Command {
	var entityID, space, status string
	cmd := &cobra.Command{
		Use:   "proposals",
		Short: "List wiki edit proposals",
		Args:  noPositionalArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			query := url.Values{}
			if entityID != "" {
				query.Set("entity_id", entityID)
			}
			if space != "" {
				query.Set("space", space)
			}
			if status != "" {
				query.Set("status", status)
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp server.WikiProposalsResp
			if err := client.DoJSON(cmd.Context(), http.MethodGet, "/api/v1/wiki/proposals", query, nil, &resp); err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&entityID, "entity-id", "", "filter by entity id")
	flags.StringVar(&space, "space", "", "filter by owner space path")
	flags.StringVar(&status, "status", "", "filter by proposal status")
	return cmd
}

func newWikiReviewCmd(rt *Runtime) *cobra.Command {
	var approve, reject bool
	var comment string
	cmd := &cobra.Command{
		Use:   "review <proposal-id>",
		Short: "Approve or reject a wiki edit proposal",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			proposalID := args[0]
			if strings.TrimSpace(proposalID) == "" {
				return usageError("proposal id must not be blank")
			}
			if approve == reject {
				return usageError("exactly one of --approve or --reject is required")
			}
			req := server.WikiReviewReq{Approve: approve, Comment: comment}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			path := "/api/v1/wiki/proposals/" + url.PathEscape(proposalID) + "/review"
			var resp server.WikiReviewResp
			if err := client.DoJSON(cmd.Context(), http.MethodPost, path, nil, req, &resp); err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
	flags := cmd.Flags()
	flags.BoolVar(&approve, "approve", false, "approve the proposal")
	flags.BoolVar(&reject, "reject", false, "reject the proposal")
	flags.StringVar(&comment, "comment", "", "review comment")
	return cmd
}

func newDraftListCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List your readable wiki drafts",
		Args:  noPositionalArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp server.DraftsResp
			if err := client.DoJSON(cmd.Context(), http.MethodGet, "/api/v1/drafts", nil, nil, &resp); err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
}

func newDraftGetCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "get <entity-id>",
		Short: "Show your saved draft for an entity",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entityID := args[0]
			if strings.TrimSpace(entityID) == "" {
				return usageError("entity id must not be blank")
			}
			query := url.Values{"entity_id": {entityID}}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp collab.UserDraft
			if err := client.DoJSON(cmd.Context(), http.MethodGet, "/api/v1/drafts", query, nil, &resp); err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
}

func newDraftPutCmd(rt *Runtime) *cobra.Command {
	var summary, file string
	cmd := &cobra.Command{
		Use:   "put <entity-id>",
		Short: "Save a personal wiki draft",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entityID := args[0]
			if strings.TrimSpace(entityID) == "" {
				return usageError("entity id must not be blank")
			}
			markdown, err := readMarkdownPayload(file, cmd)
			if err != nil {
				return err
			}
			query := url.Values{"entity_id": {entityID}}
			req := server.DraftPutReq{ContentMarkdown: markdown, Summary: summary}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp collab.UserDraft
			if err := client.DoJSON(cmd.Context(), http.MethodPut, "/api/v1/drafts", query, req, &resp); err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&file, "file", "", "path to Markdown content, or - for stdin (required)")
	flags.StringVar(&summary, "summary", "", "draft summary")
	return cmd
}

func newDraftRmCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "rm <entity-id>",
		Short: "Delete your saved draft for an entity",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entityID := args[0]
			if strings.TrimSpace(entityID) == "" {
				return usageError("entity id must not be blank")
			}
			query := url.Values{"entity_id": {entityID}}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			return client.DoJSON(cmd.Context(), http.MethodDelete, "/api/v1/drafts", query, nil, nil)
		},
	}
}

func readMarkdownPayload(path string, cmd *cobra.Command) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", usageError("--file is required")
	}
	data, err := readPayloadBytes(path, cmd.InOrStdin())
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) {
		return "", usageError("markdown payload must be valid UTF-8")
	}
	return string(data), nil
}
