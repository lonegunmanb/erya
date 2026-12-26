package cli

import (
	"bytes"
	"context"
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
	uriResolvePath = "/api/v1/resolve"
)

func newResolveCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "resolve <erya-uri>",
		Short: "Resolve a canonical or display erya:// URI with workspace and permission checks",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rawURI := strings.TrimSpace(args[0])
			if rawURI == "" {
				return usageError("erya URI must not be blank")
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			resolved, err := client.ResolveURI(cmd.Context(), rawURI)
			if err != nil {
				return err
			}
			if rt.opts.JSON {
				return writeJSONOutput(cmd, resolved)
			}
			return renderResolvedText(cmd, resolved)
		},
	}
}

func extendEntityURICmd(entityCmd *cobra.Command, rt *Runtime) *cobra.Command {
	if entityCmd == nil {
		return nil
	}
	entityCmd.AddCommand(newEntityExportJSONLDCmd(rt))
	return entityCmd
}

// extendWikiURICmd wraps wiki get and wiki export at the CLI command seam so:
//   - wiki get --json preserves canonical_uri and display_uri from REST byte-for-byte
//     and carries ?version= selectors (rejecting conflicting --version flags);
//   - wiki export normalizes erya:// entity URIs before metadata lookup or serialization.
func extendWikiURICmd(wikiCmd *cobra.Command, rt *Runtime) *cobra.Command {
	if wikiCmd == nil {
		return nil
	}
	for _, sub := range wikiCmd.Commands() {
		switch sub.Name() {
		case "get":
			wrapWikiGetURICmd(sub, rt)
		case "export":
			wrapWikiExportURICmd(sub, rt)
		}
	}
	return wikiCmd
}

func wrapWikiGetURICmd(sub *cobra.Command, rt *Runtime) {
	origRunE := sub.RunE
	sub.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return origRunE(cmd, args)
		}
		if !rt.opts.JSON {
			return origRunE(cmd, args)
		}
		client, err := rt.Client()
		if err != nil {
			return err
		}
		entityID, uriVer, err := normalizeCLIWikiEntityWithVersion(cmd.Context(), client, args[0])
		if err != nil {
			return err
		}
		flagVer, _ := cmd.Flags().GetUint64("version")
		effVer, err := mergeWikiVersionSelectors(uriVer, flagVer)
		if err != nil {
			return err
		}
		var query url.Values
		if effVer != "" {
			query = url.Values{"version": {effVer}}
		}
		path := "/api/v1/wiki/" + url.PathEscape(entityID)
		var raw json.RawMessage
		if err := client.DoJSON(cmd.Context(), http.MethodGet, path, query, nil, &raw); err != nil {
			return err
		}
		return writeJSONOutput(cmd, raw)
	}
}

func wrapWikiExportURICmd(sub *cobra.Command, rt *Runtime) {
	origRunE := sub.RunE
	sub.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 || !strings.Contains(args[0], "://") {
			return origRunE(cmd, args)
		}
		client, err := rt.Client()
		if err != nil {
			return err
		}
		normID, err := NormalizeCLIEntityArg(cmd.Context(), client, args[0])
		if err != nil {
			return err
		}
		cloned := append([]string(nil), args...)
		cloned[0] = normID
		return origRunE(cmd, cloned)
	}
}

func normalizeCLIWikiEntityWithVersion(ctx context.Context, client *Client, raw string) (string, string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", usageError("entity id or URI must not be blank")
	}
	if !strings.Contains(trimmed, "://") {
		return trimmed, "", nil
	}
	ref, err := domain.ParseEryaURI(trimmed)
	if err != nil {
		return "", "", usageError("invalid erya URI: %s", err.Error())
	}
	if ref.Kind != domain.ResourceKindObjects {
		return "", "", usageError("expected an erya:// object URI, got collection %q", ref.Kind)
	}
	if client != nil {
		resolved, err := client.ResolveURI(ctx, trimmed)
		if err != nil {
			return "", "", err
		}
		return resolved.EntityID, ref.Version, nil
	}
	return ref.EntityID, ref.Version, nil
}

func mergeWikiVersionSelectors(uriVer string, flagVer uint64) (string, error) {
	if flagVer > 0 {
		flagStr := strconv.FormatUint(flagVer, 10)
		if uriVer != "" && uriVer != flagStr {
			return "", usageError("URI ?version=%s conflicts with --version %s", uriVer, flagStr)
		}
		return flagStr, nil
	}
	return uriVer, nil
}

func newEntityExportJSONLDCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "export-jsonld <id-or-uri>",
		Short: "Export an entity as canonical JSON-LD 1.1 with opaque redaction",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := strings.TrimSpace(args[0])
			if target == "" {
				return usageError("entity id or URI must not be blank")
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			doc, err := client.ExportEntityJSONLD(cmd.Context(), target)
			if err != nil {
				return err
			}
			return writeJSONOutput(cmd, doc)
		},
	}
}

func renderResolvedText(cmd *cobra.Command, res server.ResolvedResource) error {
	var b strings.Builder
	fmt.Fprintf(&b, "kind=%s\n", escapeTextValue(string(res.Kind)))
	fmt.Fprintf(&b, "canonical_uri=%s\n", escapeTextValue(res.CanonicalURI))
	fmt.Fprintf(&b, "display_uri=%s\n", escapeTextValue(res.DisplayURI))
	if res.EntityID != "" {
		fmt.Fprintf(&b, "entity_id=%s\n", escapeTextValue(res.EntityID))
	}
	if res.OwnerSpacePath != "" {
		fmt.Fprintf(&b, "owner_space_path=%s\n", escapeTextValue(res.OwnerSpacePath))
	}
	if res.SpacePath != "" {
		fmt.Fprintf(&b, "space_path=%s\n", escapeTextValue(res.SpacePath))
	}
	if res.DraftID != "" {
		fmt.Fprintf(&b, "draft_id=%s\n", escapeTextValue(res.DraftID))
	}
	if res.ManifestDigest != "" {
		fmt.Fprintf(&b, "manifest_digest=%s\n", escapeTextValue(res.ManifestDigest))
	}
	if res.ObservationID != "" {
		fmt.Fprintf(&b, "observation_id=%s\n", escapeTextValue(res.ObservationID))
	}
	if res.BlobSHA256 != "" {
		fmt.Fprintf(&b, "blob_sha256=%s\n", escapeTextValue(res.BlobSHA256))
	}
	if _, err := fmt.Fprint(cmd.OutOrStdout(), b.String()); err != nil {
		return generalError(err, "failed to write output")
	}
	return nil
}

// NormalizeCLIEntityArg normalizes either a bare entity_id or a local erya://
// object URI (canonical or display) into its bare entity_id. Foreign workspace
// URIs and non-object URIs fail closed via the server resolver.
func NormalizeCLIEntityArg(ctx context.Context, client *Client, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", usageError("entity id or URI must not be blank")
	}
	if !strings.Contains(trimmed, "://") {
		return trimmed, nil
	}
	ref, err := domain.ParseEryaURI(trimmed)
	if err != nil {
		return "", usageError("invalid erya URI: %s", err.Error())
	}
	if ref.Kind != domain.ResourceKindObjects {
		return "", usageError("expected an erya:// object URI, got collection %q", ref.Kind)
	}
	if client != nil {
		resolved, err := client.ResolveURI(ctx, trimmed)
		if err != nil {
			return "", err
		}
		return resolved.EntityID, nil
	}
	return ref.EntityID, nil
}

// NormalizeCLIDraftArg normalizes either a bare draft_id or a local erya://
// draft URI into its bare draft_id.
func NormalizeCLIDraftArg(ctx context.Context, client *Client, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", usageError("draft id or URI must not be blank")
	}
	if !strings.Contains(trimmed, "://") {
		return trimmed, nil
	}
	ref, err := domain.ParseEryaURI(trimmed)
	if err != nil {
		return "", usageError("invalid erya URI: %s", err.Error())
	}
	if ref.Kind != domain.ResourceKindDrafts {
		return "", usageError("expected an erya:// draft URI, got collection %q", ref.Kind)
	}
	if client != nil {
		resolved, err := client.ResolveURI(ctx, trimmed)
		if err != nil {
			return "", err
		}
		return resolved.DraftID, nil
	}
	return ref.DraftID, nil
}

// NormalizeCLISpaceArg normalizes either a bare space path or a local erya://
// space URI into its normalized space path.
func NormalizeCLISpaceArg(ctx context.Context, client *Client, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", usageError("space path or URI must not be blank")
	}
	if !strings.Contains(trimmed, "://") {
		return trimmed, nil
	}
	ref, err := domain.ParseEryaURI(trimmed)
	if err != nil {
		return "", usageError("invalid erya URI: %s", err.Error())
	}
	if ref.Kind != domain.ResourceKindSpaces {
		return "", usageError("expected an erya:// space URI, got collection %q", ref.Kind)
	}
	if client != nil {
		resolved, err := client.ResolveURI(ctx, trimmed)
		if err != nil {
			return "", err
		}
		return resolved.SpacePath, nil
	}
	return ref.SpacePath, nil
}

// ResolveURI calls GET /api/v1/resolve?uri=<rawURI>.
func (c *Client) ResolveURI(ctx context.Context, rawURI string) (server.ResolvedResource, error) {
	query := url.Values{"uri": {strings.TrimSpace(rawURI)}}
	var resp server.ResolvedResource
	if err := c.DoJSON(ctx, http.MethodGet, uriResolvePath, query, nil, &resp); err != nil {
		return server.ResolvedResource{}, err
	}
	return resp, nil
}

// ExportEntityJSONLD calls GET /api/v1/entities/{id}/export.jsonld, normalizing
// erya:// object URIs through GET /api/v1/resolve first so foreign workspace
// authorities are rejected before export.
func (c *Client) ExportEntityJSONLD(ctx context.Context, idOrURI string) (server.JSONLDDocument, error) {
	entityID, err := NormalizeCLIEntityArg(ctx, c, idOrURI)
	if err != nil {
		return server.JSONLDDocument{}, err
	}
	path := "/api/v1/entities/" + url.PathEscape(entityID) + "/export.jsonld"
	status, raw, err := c.doRawWithHeaders(
		ctx,
		http.MethodGet,
		path,
		nil,
		map[string]string{"Accept": server.JSONLDContentType + ", application/json"},
		nil,
		true,
	)
	if err != nil {
		return server.JSONLDDocument{}, err
	}
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return server.JSONLDDocument{}, decodeAPIError(status, raw, c.opts.Token)
	}
	var doc server.JSONLDDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return server.JSONLDDocument{}, generalError(nil, "failed to decode json-ld response")
	}
	return doc, nil
}

// normalizeRequestURIs rewrites any erya:// URI passed inside dynamic path
// segments (wiki, processes, drafts, entities) or query parameters (entity_id,
// space) on existing CLI read/query commands into its verified local ID.
func (c *Client) normalizeRequestURIs(
	ctx context.Context,
	path string,
	query url.Values,
) (string, url.Values, error) {
	if path == uriResolvePath {
		return path, query, nil
	}
	normPath, uriVersion, err := c.normalizePathSegmentURI(ctx, path)
	if err != nil {
		return "", nil, err
	}
	normQuery, err := c.normalizeQueryURIs(ctx, query)
	if err != nil {
		return "", nil, err
	}
	if uriVersion != "" && strings.HasPrefix(normPath, "/api/v1/wiki/") {
		normQuery, err = applyWikiURIVersionQuery(normQuery, uriVersion)
		if err != nil {
			return "", nil, err
		}
	}
	return normPath, normQuery, nil
}

func applyWikiURIVersionQuery(query url.Values, uriVersion string) (url.Values, error) {
	if existing := strings.TrimSpace(query.Get("version")); existing != "" {
		if existing != uriVersion {
			return nil, usageError("URI ?version=%s conflicts with --version %s", uriVersion, existing)
		}
		return query, nil
	}
	cloned := make(url.Values, len(query)+1)
	for k, vals := range query {
		cloned[k] = append([]string(nil), vals...)
	}
	cloned.Set("version", uriVersion)
	return cloned, nil
}

func (c *Client) normalizePathSegmentURI(ctx context.Context, path string) (string, string, error) {
	prefixes := []struct {
		prefix string
		kind   domain.ResourceKind
	}{
		{"/api/v1/wiki/", domain.ResourceKindObjects},
		{"/api/v1/processes/", domain.ResourceKindObjects},
		{"/api/v1/entities/", domain.ResourceKindObjects},
		{"/api/v1/drafts/", domain.ResourceKindDrafts},
	}
	for _, p := range prefixes {
		if !strings.HasPrefix(path, p.prefix) {
			continue
		}
		rest := path[len(p.prefix):]
		seg, suffix, hasSuffix := strings.Cut(rest, "/")
		unescaped, isURI := extractURIPathSegment(seg)
		if !isURI {
			return path, "", nil
		}
		var (
			normalized string
			uriVer     string
			err        error
		)
		if p.kind == domain.ResourceKindDrafts {
			normalized, err = NormalizeCLIDraftArg(ctx, c, unescaped)
		} else {
			normalized, uriVer, err = normalizeCLIWikiEntityWithVersion(ctx, c, unescaped)
		}
		if err != nil {
			return "", "", err
		}
		rebuilt := p.prefix + url.PathEscape(normalized)
		if hasSuffix {
			rebuilt += "/" + suffix
		}
		return rebuilt, uriVer, nil
	}
	return path, "", nil
}

// normalizeRequestBodyURIs normalizes erya:// space and entity URIs inside
// typed POST/PUT JSON request bodies (such as `erya space query` space_path)
// and fails closed on foreign workspace authorities before dispatch.
func (c *Client) normalizeRequestBodyURIs(ctx context.Context, reqBody any) (any, error) {
	if reqBody == nil {
		return nil, nil
	}
	obj, ok := decodeJSONObjectWithURI(reqBody)
	if !ok {
		return reqBody, nil
	}
	changed, err := c.normalizeBodyMapURIs(ctx, obj)
	if err != nil {
		return nil, err
	}
	if !changed {
		return reqBody, nil
	}
	return obj, nil
}

func decodeJSONObjectWithURI(reqBody any) (map[string]any, bool) {
	raw, err := json.Marshal(reqBody)
	if err != nil || !bytes.Contains(raw, []byte("://")) {
		return nil, false
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

func (c *Client) normalizeBodyMapURIs(ctx context.Context, obj map[string]any) (bool, error) {
	spaceKeys := []string{
		"space_path", "from_space_path", "to_space_path",
		"owner_space_path", "viewer_space_path", "source_space_path", "target_space_path",
	}
	objectKeys := []string{"entity_id", "source_entity_id", "target_entity_id"}
	changed := false
	for _, key := range spaceKeys {
		raw, ok := obj[key].(string)
		if !ok || !strings.Contains(raw, "://") {
			continue
		}
		norm, err := NormalizeCLISpaceArg(ctx, c, raw)
		if err != nil {
			return false, err
		}
		obj[key] = norm
		changed = true
	}
	for _, key := range objectKeys {
		raw, ok := obj[key].(string)
		if !ok || !strings.Contains(raw, "://") {
			continue
		}
		norm, err := NormalizeCLIEntityArg(ctx, c, raw)
		if err != nil {
			return false, err
		}
		obj[key] = norm
		changed = true
	}
	return changed, nil
}

func extractURIPathSegment(seg string) (string, bool) {
	unescaped, err := url.PathUnescape(seg)
	if err != nil || !strings.Contains(unescaped, "://") {
		return "", false
	}
	return unescaped, true
}

func (c *Client) normalizeQueryURIs(ctx context.Context, query url.Values) (url.Values, error) {
	if len(query) == 0 {
		return query, nil
	}
	var cloned url.Values
	ensureClone := func() url.Values {
		if cloned == nil {
			cloned = make(url.Values, len(query))
			for k, vals := range query {
				cloned[k] = append([]string(nil), vals...)
			}
		}
		return cloned
	}
	if raw := strings.TrimSpace(query.Get("entity_id")); strings.Contains(raw, "://") {
		norm, err := NormalizeCLIEntityArg(ctx, c, raw)
		if err != nil {
			return nil, err
		}
		ensureClone().Set("entity_id", norm)
	}
	if raw := strings.TrimSpace(query.Get("space")); strings.Contains(raw, "://") {
		norm, err := NormalizeCLISpaceArg(ctx, c, raw)
		if err != nil {
			return nil, err
		}
		ensureClone().Set("space", norm)
	}
	if cloned != nil {
		return cloned, nil
	}
	return query, nil
}
