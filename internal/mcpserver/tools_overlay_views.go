package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type overlayEvalInput struct {
	OverlayID       string  `json:"overlay_id" jsonschema:"Target overlay ID"`
	Rev             *uint64 `json:"rev,omitempty" jsonschema:"Overlay revision to dry-run evaluate (omit or 0 for latest)"`
	IncludeWorking  *bool   `json:"include_working,omitempty" jsonschema:"Include uncommitted Working Buffer changes"`
	MaxCreatedFacts *int    `json:"max_created_facts,omitempty" jsonschema:"Maximum number of created facts before truncating"`
}

type overlayGraphDiffInput struct {
	OverlayID      string  `json:"overlay_id" jsonschema:"Target overlay ID"`
	Rev            *uint64 `json:"rev,omitempty" jsonschema:"Overlay revision to diff against the base space"`
	IncludeWorking *bool   `json:"include_working,omitempty" jsonschema:"Include uncommitted Working Buffer changes"`
	DiffOnly       *bool   `json:"diff_only,omitempty" jsonschema:"Return only changed nodes and edges"`
	MaxNodes       *int    `json:"max_nodes,omitempty" jsonschema:"Maximum number of graph nodes to return"`
	CenterEntityID string  `json:"center_entity_id,omitempty" jsonschema:"Optional center entity ID for a bounded graph window"`
}

type overlayEntityGetInput struct {
	OverlayID      string  `json:"overlay_id" jsonschema:"Target overlay ID"`
	EntityID       string  `json:"entity_id" jsonschema:"Target entity ID"`
	Rev            *uint64 `json:"rev,omitempty" jsonschema:"Overlay revision to read (omit or 0 for latest)"`
	IncludeWorking *bool   `json:"include_working,omitempty" jsonschema:"Include uncommitted Working Buffer changes"`
}

type overlayItemsListInput struct {
	OverlayID      string  `json:"overlay_id" jsonschema:"Target overlay ID"`
	Rev            *uint64 `json:"rev,omitempty" jsonschema:"Overlay revision to read (omit or 0 for latest)"`
	IncludeWorking *bool   `json:"include_working,omitempty" jsonschema:"Include uncommitted Working Buffer changes"`
	Kind           string  `json:"kind,omitempty" jsonschema:"Optional uppercase overlay item kind filter"`
	Limit          *int    `json:"limit,omitempty" jsonschema:"Maximum number of items to return (default 200, max 500)"`
	Offset         *int    `json:"offset,omitempty" jsonschema:"Number of filtered items to skip (default 0)"`
	KindSet        bool    `json:"-"`
}

func overlayItemsListSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"overlay_id":      map[string]any{"type": "string", "description": "Target overlay ID"},
			"rev":             map[string]any{"type": "integer", "description": "Overlay revision to read (omit or 0 for latest)"},
			"include_working": map[string]any{"type": "boolean", "description": "Include uncommitted Working Buffer changes"},
			"kind":            map[string]any{"type": "string", "description": "Optional uppercase overlay item kind filter"},
			"limit":           map[string]any{"type": "integer", "description": "Maximum number of items to return (default 200, max 500)"},
			"offset":          map[string]any{"type": "integer", "description": "Number of filtered items to skip (default 0)"},
		},
		"required": []string{"overlay_id"},
	}
}

type overlayCommentListInput struct {
	OverlayID string `json:"overlay_id" jsonschema:"Target overlay ID"`
}

type overlayCommentAddInput struct {
	OverlayID       string `json:"overlay_id" jsonschema:"Target overlay ID"`
	Body            string `json:"body" jsonschema:"Comment text"`
	ParentCommentID string `json:"parent_comment_id,omitempty" jsonschema:"Optional parent comment ID for threaded replies"`
	AnchorRef       string `json:"anchor_ref,omitempty" jsonschema:"Optional anchor reference such as an entity ID or revision"`
	TargetKind      string `json:"target_kind,omitempty" jsonschema:"Optional comment target kind; must be OVERLAY when provided"`
	SpacePath       string `json:"space_path,omitempty" jsonschema:"Optional space path"`
}

func overlayCommentAddSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"overlay_id":        map[string]any{"type": "string", "description": "Target overlay ID"},
			"body":              map[string]any{"type": "string", "description": "Comment text"},
			"parent_comment_id": map[string]any{"type": "string", "description": "Optional parent comment ID for threaded replies"},
			"anchor_ref":        map[string]any{"type": "string", "description": "Optional anchor reference such as an entity ID or revision"},
			"target_kind":       map[string]any{"type": "string", "description": "Optional comment target kind; must be OVERLAY when provided"},
			"space_path":        map[string]any{"type": "string", "description": "Optional space path"},
		},
		"required": []string{"overlay_id", "body"},
	}
}

type overlayCommentResolveInput struct {
	OverlayID  string `json:"overlay_id" jsonschema:"Target overlay ID"`
	CommentID  string `json:"comment_id" jsonschema:"Comment ID to resolve or unresolve"`
	Resolved   *bool  `json:"resolved,omitempty" jsonschema:"Resolution state; defaults to true when omitted"`
	TargetKind string `json:"target_kind,omitempty" jsonschema:"Optional comment target kind; must be OVERLAY when provided"`
	SpacePath  string `json:"space_path,omitempty" jsonschema:"Optional space path"`
}

func registerOverlayViewTools(s *mcp.Server, api *restPassthrough) {
	registerOverlayReadTools(s, api)
	registerOverlayItemsListTool(s, api)
	registerOverlayCommentTools(s, api)
}

func registerOverlayReadTools(s *mcp.Server, api *restPassthrough) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_eval",
		Description: "Dry-run evaluate an overlay revision in memory and return fact status diffs and static diagnostics (POST /api/v1/overlays/{overlayID}/eval)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayEvalInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		body := make(map[string]any)
		if in.Rev != nil {
			body["rev"] = *in.Rev
		}
		if in.IncludeWorking != nil {
			body["include_working"] = *in.IncludeWorking
		}
		if in.MaxCreatedFacts != nil {
			body["max_created_facts"] = *in.MaxCreatedFacts
		}
		return api.callTool(ctx, req.Extra, http.MethodPost, overlayPath(id)+"/eval", nil, body)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_graph_diff",
		Description: "Compute a bounded four-state graph diff of an overlay against the base space (GET /api/v1/overlays/{overlayID}/graph-diff)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayGraphDiffInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		q := make(url.Values)
		if in.Rev != nil {
			q.Set("rev", strconv.FormatUint(*in.Rev, 10))
		}
		if in.IncludeWorking != nil {
			q.Set("include_working", strconv.FormatBool(*in.IncludeWorking))
		}
		if in.DiffOnly != nil {
			q.Set("diff_only", strconv.FormatBool(*in.DiffOnly))
		}
		if in.MaxNodes != nil {
			q.Set("max_nodes", strconv.Itoa(*in.MaxNodes))
		}
		setQueryIfNonEmpty(q, "center_entity_id", in.CenterEntityID)
		return api.callTool(ctx, req.Extra, http.MethodGet, overlayPath(id)+"/graph-diff", q, nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_entity_get",
		Description: "Read an entity's overlay overlay_status, Markdown, and diff metadata at a revision (GET /api/v1/overlays/{overlayID}/entities/{entityID})",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayEntityGetInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		entityID := strings.TrimSpace(in.EntityID)
		if entityID == "" {
			return overlayValidationError("entity_id")
		}
		q := make(url.Values)
		if in.Rev != nil {
			q.Set("rev", strconv.FormatUint(*in.Rev, 10))
		}
		if in.IncludeWorking != nil {
			q.Set("include_working", strconv.FormatBool(*in.IncludeWorking))
		}
		path := overlayPath(id) + "/entities/" + url.PathEscape(entityID)
		return api.callTool(ctx, req.Extra, http.MethodGet, path, q, nil)
	})

}

func registerOverlayItemsListTool(s *mcp.Server, api *restPassthrough) {
	s.AddTool(&mcp.Tool{
		Name:        "overlay_items_list",
		Description: "List redacted overlay items with kind filter and post-filter pagination (GET /api/v1/overlays/{overlayID}/items)",
		InputSchema: overlayItemsListSchema(),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		in, bad := decodeOverlayItemsListInput(req)
		if bad != nil {
			return bad, nil
		}
		id, res, _, _ := requireOverlayID(in.OverlayID)
		if res != nil {
			return res, nil
		}
		res, _, err := api.callTool(ctx, req.Extra, http.MethodGet, overlayPath(id)+"/items", overlayItemsListQuery(in), nil)
		return res, err
	})
}

func decodeOverlayItemsListInput(req *mcp.CallToolRequest) (overlayItemsListInput, *mcp.CallToolResult) {
	var in overlayItemsListInput
	if req.Params == nil || len(req.Params.Arguments) == 0 {
		return in, nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(req.Params.Arguments, &raw); err != nil || raw == nil {
		return overlayItemsListInput{}, overlayItemsListSchemaError()
	}
	if value, ok := raw["overlay_id"]; ok {
		parsed, valid := overlayJSONString(value)
		if !valid {
			return overlayItemsListInput{}, overlayItemsListSchemaError()
		}
		in.OverlayID = parsed
	}
	if value, ok := raw["rev"]; ok {
		parsed, valid := overlayJSONUint(value)
		if !valid {
			return overlayItemsListInput{}, overlayItemsListSchemaError()
		}
		in.Rev = &parsed
	}
	if value, ok := raw["include_working"]; ok {
		parsed, valid := overlayJSONBool(value)
		if !valid {
			return overlayItemsListInput{}, overlayItemsListSchemaError()
		}
		in.IncludeWorking = &parsed
	}
	if value, ok := raw["kind"]; ok {
		parsed, valid := overlayJSONString(value)
		if !valid {
			return overlayItemsListInput{}, overlayItemsListSchemaError()
		}
		in.Kind = parsed
		in.KindSet = true
	}
	if value, ok := raw["limit"]; ok {
		parsed, valid := overlayJSONInt(value)
		if !valid {
			return overlayItemsListInput{}, overlayItemsListSchemaError()
		}
		in.Limit = &parsed
	}
	if value, ok := raw["offset"]; ok {
		parsed, valid := overlayJSONInt(value)
		if !valid {
			return overlayItemsListInput{}, overlayItemsListSchemaError()
		}
		in.Offset = &parsed
	}
	return in, nil
}

func overlayItemsListSchemaError() *mcp.CallToolResult {
	res, _, _ := jsonToolResult(map[string]any{
		"status":  http.StatusBadRequest,
		"code":    "INVALID_INPUT",
		"message": "overlay_items_list arguments must match the advertised schema",
	}, true)
	return res
}

func overlayJSONString(raw json.RawMessage) (string, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var value string
	if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
		return "", false
	}
	return value, true
}

func overlayJSONBool(raw json.RawMessage) (bool, bool) {
	switch strings.TrimSpace(string(raw)) {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

func overlayJSONUint(raw json.RawMessage) (uint64, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return 0, false
	}
	value, err := strconv.ParseUint(trimmed, 10, 64)
	if err != nil {
		return 0, false
	}
	return value, true
}

func overlayJSONInt(raw json.RawMessage) (int, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return 0, false
	}
	value, err := strconv.Atoi(trimmed)
	if err != nil {
		return 0, false
	}
	return value, true
}

func overlayItemsListQuery(in overlayItemsListInput) url.Values {
	q := make(url.Values)
	if in.Rev != nil {
		q.Set("rev", strconv.FormatUint(*in.Rev, 10))
	}
	if in.IncludeWorking != nil {
		q.Set("include_working", strconv.FormatBool(*in.IncludeWorking))
	}
	if in.KindSet {
		q.Set("kind", in.Kind)
	}
	if in.Limit != nil {
		q.Set("limit", strconv.Itoa(*in.Limit))
	}
	if in.Offset != nil {
		q.Set("offset", strconv.Itoa(*in.Offset))
	}
	return q
}

func registerOverlayCommentTools(s *mcp.Server, api *restPassthrough) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_comment_list",
		Description: "List multi-party review comments on an overlay (GET /api/v1/overlays/{overlayID}/comments)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayCommentListInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		return api.callTool(ctx, req.Extra, http.MethodGet, overlayPath(id)+"/comments", nil, nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_comment_add",
		Description: "Add a review comment to an overlay; the author is always derived from the authenticated principal or delegation token (POST /api/v1/overlays/{overlayID}/comments)",
		InputSchema: overlayCommentAddSchema(),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayCommentAddInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		body := map[string]any{"body": in.Body}
		if in.ParentCommentID != "" {
			body["parent_comment_id"] = in.ParentCommentID
		}
		if in.AnchorRef != "" {
			body["anchor_ref"] = in.AnchorRef
		}
		if in.TargetKind != "" {
			body["target_kind"] = in.TargetKind
		}
		if in.SpacePath != "" {
			body["space_path"] = in.SpacePath
		}
		return api.callTool(ctx, req.Extra, http.MethodPost, overlayPath(id)+"/comments", nil, body)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_comment_resolve",
		Description: "Resolve or unresolve a review comment on an overlay (POST /api/v1/overlays/{overlayID}/comments/{commentID}/resolve)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayCommentResolveInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		commentID := strings.TrimSpace(in.CommentID)
		if commentID == "" {
			return overlayValidationError("comment_id")
		}
		resolved := true
		if in.Resolved != nil {
			resolved = *in.Resolved
		}
		body := map[string]any{"resolved": resolved}
		if in.TargetKind != "" {
			body["target_kind"] = in.TargetKind
		}
		if in.SpacePath != "" {
			body["space_path"] = in.SpacePath
		}
		path := overlayPath(id) + "/comments/" + url.PathEscape(commentID) + "/resolve"
		return api.callTool(ctx, req.Extra, http.MethodPost, path, nil, body)
	})
}
