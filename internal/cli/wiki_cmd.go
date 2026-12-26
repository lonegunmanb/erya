package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

func newWikiCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("wiki", "Read and edit entity wiki documents")
	cmd.AddCommand(
		newWikiGetCmd(rt),
		newWikiPutCmd(rt),
		newWikiProposalsCmd(rt),
		newWikiReviewCmd(rt),
		newWikiValidateCmd(rt),
		newWikiExportCmd(rt),
		newWikiImportCmd(rt),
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

type wikiFrontMatter struct {
	ID           string `yaml:"id"`
	Kind         string `yaml:"kind"`
	BaseRevision uint64 `yaml:"base_revision"`
}

type wikiImportResult struct {
	EntityID       string  `json:"entity_id"`
	ObjectKind     string  `json:"object_kind"`
	BaseRevision   uint64  `json:"base_revision"`
	Version        *uint64 `json:"version,omitempty"`
	ProposalID     string  `json:"proposal_id,omitempty"`
	ProposalStatus string  `json:"proposal_status,omitempty"`
}

type wikiExportJSON struct {
	ID              string `json:"id"`
	Kind            string `json:"kind"`
	BaseRevision    uint64 `json:"base_revision"`
	ContentMarkdown string `json:"content_markdown"`
}

type catalogRegistryResponse struct {
	Catalog struct {
		EntityRegistry map[string]domain.EntityMeta `json:"entity_registry"`
	} `json:"catalog"`
}

type entityCatalogMeta struct {
	Kind       domain.ObjectKind
	OwnerSpace string
}

func newWikiValidateCmd(rt *Runtime) *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "validate <entity-id>",
		Short: "Validate wiki Markdown against ontology and process rules",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entityID := args[0]
			if strings.TrimSpace(entityID) == "" {
				return usageError("entity id must not be blank")
			}
			rawMarkdown, err := readMarkdownPayload(file, cmd)
			if err != nil {
				return err
			}
			markdown := stripOptionalFrontMatter(rawMarkdown)
			client, err := rt.Client()
			if err != nil {
				return err
			}
			raw, err := client.ValidateWiki(cmd.Context(), entityID, markdown)
			if err != nil {
				return err
			}
			if rt.opts.JSON {
				return writeRawJSON(cmd, raw)
			}
			return writeWikiValidationText(cmd.OutOrStdout(), raw)
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "path to Markdown content, or - for stdin (required)")
	return cmd
}

func newWikiExportCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "export <entity-id>",
		Short: "Export an entity wiki document with YAML Front Matter",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entityID := args[0]
			if strings.TrimSpace(entityID) == "" {
				return usageError("entity id must not be blank")
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var doc server.WikiReadResp
			if err := client.DoJSON(
				cmd.Context(),
				http.MethodGet,
				"/api/v1/wiki/"+url.PathEscape(entityID),
				nil,
				nil,
				&doc,
			); err != nil {
				return err
			}
			meta, err := fetchEntityCatalogMeta(cmd.Context(), client, entityID)
			if err != nil {
				return err
			}
			kind := meta.Kind
			if kind == "" {
				kind = domain.ObjectKindEntity
			}
			if rt.opts.JSON {
				return writeJSONOutput(cmd, wikiExportJSON{
					ID:              entityID,
					Kind:            string(kind),
					BaseRevision:    doc.Version,
					ContentMarkdown: doc.ContentMarkdown,
				})
			}
			header, err := yaml.Marshal(wikiFrontMatter{
				ID:           entityID,
				Kind:         string(kind),
				BaseRevision: doc.Version,
			})
			if err != nil {
				return generalError(err, "failed to encode front matter")
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "---\n%s---\n%s", header, doc.ContentMarkdown); err != nil {
				return generalError(err, "failed to write export")
			}
			return nil
		},
	}
}

func newWikiImportCmd(rt *Runtime) *cobra.Command {
	var file string
	var asNew bool
	cmd := &cobra.Command{
		Use:   "import <entity-id>",
		Short: "Import an entity wiki document with strict YAML Front Matter binding",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entityID := args[0]
			if strings.TrimSpace(entityID) == "" {
				return usageError("entity id must not be blank")
			}
			raw, err := readMarkdownPayload(file, cmd)
			if err != nil {
				return err
			}
			meta, body, err := parseWikiFrontMatter(raw)
			if err != nil {
				return err
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			if asNew {
				return importWikiAsNew(cmd, rt, client, entityID, meta, body)
			}
			return importWikiInPlace(cmd, rt, client, entityID, meta, body)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&file, "file", "", "path to Markdown content, or - for stdin (required)")
	flags.BoolVar(&asNew, "as-new", false, "clone the file as a new entity with the given id")
	return cmd
}

func importWikiInPlace(
	cmd *cobra.Command,
	rt *Runtime,
	client *Client,
	entityID string,
	meta wikiFrontMatter,
	body string,
) error {
	if meta.ID != entityID {
		return usageError("Front Matter id %q does not match target entity %q", meta.ID, entityID)
	}
	ctx := cmd.Context()
	current, exists, err := readWikiPage(ctx, client, entityID)
	if err != nil {
		return err
	}
	if !exists {
		return usageError("target entity %q does not exist; pass --as-new to create it", entityID)
	}
	catMeta, err := fetchEntityCatalogMeta(ctx, client, entityID)
	if err != nil {
		return err
	}
	kind := catMeta.Kind
	if kind == "" {
		kind = domain.ObjectKindEntity
	}
	if meta.Kind != string(kind) {
		return usageError("Front Matter kind %q does not match target entity kind %q", meta.Kind, kind)
	}
	if meta.BaseRevision != current.Version {
		return usageError(
			"Front Matter base_revision %d does not match current revision %d",
			meta.BaseRevision,
			current.Version,
		)
	}
	req := server.WikiPutReq{BaseVersion: current.Version, ContentMarkdown: body}
	var resp server.WikiPutResp
	if err := client.DoJSON(
		ctx,
		http.MethodPut,
		"/api/v1/wiki/"+url.PathEscape(entityID),
		nil,
		req,
		&resp,
	); err != nil {
		return err
	}
	result, err := wikiImportResultFromPut(entityID, meta.Kind, current.Version, resp)
	if err != nil {
		return err
	}
	return writeWikiImportResult(cmd, rt, result)
}

func importWikiAsNew(
	cmd *cobra.Command,
	rt *Runtime,
	client *Client,
	entityID string,
	meta wikiFrontMatter,
	body string,
) error {
	ctx := cmd.Context()
	_, exists, err := readWikiPage(ctx, client, entityID)
	if err != nil {
		return err
	}
	if exists {
		return usageError("target entity %q already exists; --as-new requires a new entity id", entityID)
	}
	kind, err := domain.ParseObjectKind(meta.Kind)
	if err != nil {
		return usageError("Front Matter kind %q is not a valid ObjectKind", meta.Kind)
	}
	source, sourceExists, err := readWikiPage(ctx, client, meta.ID)
	if err != nil {
		return err
	}
	if !sourceExists {
		return usageError("Front Matter source entity %q does not exist; cannot clone with --as-new", meta.ID)
	}
	sourceMeta, err := fetchEntityCatalogMeta(ctx, client, meta.ID)
	if err != nil {
		return err
	}
	if sourceMeta.Kind != "" && sourceMeta.Kind != kind {
		return usageError(
			"Front Matter kind %q does not match source entity kind %q",
			meta.Kind,
			sourceMeta.Kind,
		)
	}
	if meta.BaseRevision != source.Version {
		return usageError(
			"Front Matter base_revision %d does not match source revision %d",
			meta.BaseRevision,
			source.Version,
		)
	}
	ownerSpace := sourceMeta.OwnerSpace
	if ownerSpace == "" {
		ownerSpace = source.OwnerSpacePath
	}
	regReq := catalog.RegisterEntityReq{
		EntityID:       entityID,
		OwnerSpacePath: ownerSpace,
		ObjectKind:     kind,
	}
	if _, err := client.RegisterEntity(ctx, regReq); err != nil {
		return err
	}
	putReq := server.WikiPutReq{BaseVersion: 0, ContentMarkdown: body}
	var putResp server.WikiPutResp
	if err := client.DoJSON(
		ctx,
		http.MethodPut,
		"/api/v1/wiki/"+url.PathEscape(entityID),
		nil,
		putReq,
		&putResp,
	); err != nil {
		return err
	}
	result, err := wikiImportResultFromPut(entityID, meta.Kind, meta.BaseRevision, putResp)
	if err != nil {
		return err
	}
	return writeWikiImportResult(cmd, rt, result)
}

func wikiImportResultFromPut(
	entityID, kind string,
	baseRevision uint64,
	resp server.WikiPutResp,
) (wikiImportResult, error) {
	result := wikiImportResult{
		EntityID:     entityID,
		ObjectKind:   kind,
		BaseRevision: baseRevision,
	}
	switch {
	case resp.Document != nil:
		version := resp.Document.Version
		result.Version = &version
	case resp.Proposal != nil:
		if strings.TrimSpace(resp.Proposal.ProposalID) == "" {
			return wikiImportResult{}, generalError(nil, "wiki import proposal is missing proposal_id")
		}
		result.ProposalID = resp.Proposal.ProposalID
		result.ProposalStatus = string(resp.Proposal.Status)
		if result.ProposalStatus == "" {
			result.ProposalStatus = string(collab.ProposalPending)
		}
	default:
		return wikiImportResult{}, generalError(nil, "wiki import response contained neither document nor proposal")
	}
	return result, nil
}

func writeWikiImportResult(cmd *cobra.Command, rt *Runtime, result wikiImportResult) error {
	if rt.opts.JSON {
		return writeJSONOutput(cmd, result)
	}
	if result.ProposalID != "" {
		if _, err := fmt.Fprintf(
			cmd.OutOrStdout(),
			"imported %s kind=%s base_revision=%d proposal=%s status=%s\n",
			escapeTextValue(result.EntityID),
			result.ObjectKind,
			result.BaseRevision,
			escapeTextValue(result.ProposalID),
			escapeTextValue(result.ProposalStatus),
		); err != nil {
			return generalError(err, "failed to write import result")
		}
		return nil
	}
	version := uint64(0)
	if result.Version != nil {
		version = *result.Version
	}
	if _, err := fmt.Fprintf(
		cmd.OutOrStdout(),
		"imported %s kind=%s base_revision=%d version=%d\n",
		escapeTextValue(result.EntityID),
		result.ObjectKind,
		result.BaseRevision,
		version,
	); err != nil {
		return generalError(err, "failed to write import result")
	}
	return nil
}

func readWikiPage(ctx context.Context, client *Client, entityID string) (server.WikiReadResp, bool, error) {
	var resp server.WikiReadResp
	err := client.DoJSON(
		ctx,
		http.MethodGet,
		"/api/v1/wiki/"+url.PathEscape(entityID),
		nil,
		nil,
		&resp,
	)
	if err != nil {
		var cliErr *CLIError
		if errors.As(err, &cliErr) && cliErr.Code == ExitNotFound {
			return server.WikiReadResp{}, false, nil
		}
		return server.WikiReadResp{}, false, err
	}
	return resp, true, nil
}

func fetchEntityCatalogMeta(ctx context.Context, client *Client, entityID string) (entityCatalogMeta, error) {
	var resp catalogRegistryResponse
	if err := client.DoJSON(ctx, http.MethodGet, "/api/v1/catalog", nil, nil, &resp); err != nil {
		return entityCatalogMeta{}, err
	}
	meta, ok := resp.Catalog.EntityRegistry[entityID]
	if !ok {
		return entityCatalogMeta{}, nil
	}
	return entityCatalogMeta{
		Kind:       meta.EffectiveObjectKind(),
		OwnerSpace: meta.OwnerSpacePath,
	}, nil
}

func stripOptionalFrontMatter(raw string) string {
	_, body, err := parseWikiFrontMatter(raw)
	if err != nil {
		return raw
	}
	return body
}

func parseWikiFrontMatter(raw string) (wikiFrontMatter, string, error) {
	header, body, ok := splitWikiFrontMatter(raw)
	if !ok {
		if !strings.HasPrefix(raw, "---\n") && !strings.HasPrefix(raw, "---\r\n") {
			return wikiFrontMatter{}, "", usageError("wiki import requires YAML Front Matter starting with ---")
		}
		return wikiFrontMatter{}, "", usageError("wiki import Front Matter is missing a closing --- delimiter")
	}
	meta, err := decodeWikiFrontMatter(header)
	if err != nil {
		return wikiFrontMatter{}, "", err
	}
	return meta, body, nil
}

// splitWikiFrontMatter locates LF or CRLF Front Matter delimiters while
// preserving the body bytes exactly as supplied.
func splitWikiFrontMatter(raw string) (string, string, bool) {
	var rest string
	switch {
	case strings.HasPrefix(raw, "---\r\n"):
		rest = raw[len("---\r\n"):]
	case strings.HasPrefix(raw, "---\n"):
		rest = raw[len("---\n"):]
	default:
		return "", "", false
	}
	pos := 0
	for pos <= len(rest) {
		lineEnd := strings.IndexByte(rest[pos:], '\n')
		line := rest[pos:]
		next := len(rest)
		if lineEnd >= 0 {
			line = rest[pos : pos+lineEnd]
			next = pos + lineEnd + 1
		}
		if strings.TrimSuffix(line, "\r") == "---" {
			header := strings.TrimSuffix(rest[:pos], "\n")
			header = strings.TrimSuffix(header, "\r")
			return header, rest[next:], true
		}
		if lineEnd < 0 {
			break
		}
		pos = next
	}
	return "", "", false
}

func decodeWikiFrontMatter(header string) (wikiFrontMatter, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(header), &doc); err != nil {
		return wikiFrontMatter{}, usageError("invalid YAML Front Matter")
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return wikiFrontMatter{}, usageError("invalid YAML Front Matter")
	}
	mapping := doc.Content[0]
	fields := make(map[string]*yaml.Node, len(mapping.Content)/2)
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		key := mapping.Content[i]
		if key.Kind != yaml.ScalarNode {
			return wikiFrontMatter{}, usageError("invalid YAML Front Matter")
		}
		if _, exists := fields[key.Value]; exists {
			return wikiFrontMatter{}, usageError("invalid YAML Front Matter: duplicate field %s", key.Value)
		}
		fields[key.Value] = mapping.Content[i+1]
	}
	idNode := fields["id"]
	kindNode := fields["kind"]
	revisionNode := fields["base_revision"]
	if idNode == nil {
		return wikiFrontMatter{}, usageError("Front Matter is missing required field id")
	}
	if kindNode == nil {
		return wikiFrontMatter{}, usageError("Front Matter is missing required field kind")
	}
	if revisionNode == nil {
		return wikiFrontMatter{}, usageError("Front Matter is missing required field base_revision")
	}
	id, err := frontMatterString(idNode, "id")
	if err != nil {
		return wikiFrontMatter{}, err
	}
	kind, err := frontMatterString(kindNode, "kind")
	if err != nil {
		return wikiFrontMatter{}, err
	}
	if strings.TrimSpace(id) == "" {
		return wikiFrontMatter{}, usageError("Front Matter id must not be blank")
	}
	if strings.TrimSpace(kind) == "" {
		return wikiFrontMatter{}, usageError("Front Matter kind must not be blank")
	}
	revision, err := frontMatterRevision(revisionNode)
	if err != nil {
		return wikiFrontMatter{}, err
	}
	return wikiFrontMatter{ID: id, Kind: kind, BaseRevision: revision}, nil
}

func frontMatterString(node *yaml.Node, field string) (string, error) {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return "", usageError("Front Matter %s must be a string", field)
	}
	return node.Value, nil
}

func frontMatterRevision(node *yaml.Node) (uint64, error) {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!int" {
		return 0, usageError("Front Matter base_revision must be a nonnegative integer")
	}
	var revision uint64
	if err := node.Decode(&revision); err != nil {
		return 0, usageError("Front Matter base_revision must be a nonnegative integer")
	}
	return revision, nil
}

func writeWikiValidationText(w io.Writer, raw json.RawMessage) error {
	var result struct {
		Publishable  bool                        `json:"publishable"`
		Diagnostics  []collab.PokaYokeDiagnostic `json:"diagnostics"`
		StateMachine collab.StateMachineIR       `json:"state_machine"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return generalError(err, "failed to decode validation response")
	}
	if len(result.Diagnostics) == 0 {
		if _, err := fmt.Fprintf(w, "publishable=%t diagnostics=0\n", result.Publishable); err != nil {
			return generalError(err, "failed to write validation output")
		}
		return nil
	}
	rows := make([][]string, 0, len(result.Diagnostics))
	for _, d := range result.Diagnostics {
		rows = append(rows, []string{
			strconv.Itoa(d.Axis),
			d.Code,
			strconv.Itoa(d.Position.Line),
			strconv.Itoa(d.Position.Col),
			d.Message,
		})
	}
	if err := WriteTable(w, []string{"AXIS", "CODE", "LINE", "COL", "MESSAGE"}, rows); err != nil {
		return generalError(err, "failed to write validation diagnostics")
	}
	return nil
}
