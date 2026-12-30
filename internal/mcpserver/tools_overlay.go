package mcpserver

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const overlaysBasePath = "/api/v1/overlays"

func overlayPath(overlayID string) string {
	return overlaysBasePath + "/" + url.PathEscape(overlayID)
}

func overlayValidationError(field string) (*mcp.CallToolResult, any, error) {
	return jsonToolResult(map[string]any{
		"status":  http.StatusBadRequest,
		"code":    "INVALID_INPUT",
		"message": field + " is required",
	}, true)
}

func requireOverlayID(raw string) (string, *mcp.CallToolResult, any, error) {
	id := strings.TrimSpace(raw)
	if id == "" {
		res, value, err := overlayValidationError("overlay_id")
		return "", res, value, err
	}
	return id, nil, nil, nil
}

func requireOverlayCAS(field string, value *uint64) (*mcp.CallToolResult, any, error) {
	if value == nil {
		return overlayValidationError(field)
	}
	return nil, nil, nil
}

type overlayCreateInput struct {
	SpacePath           string `json:"space_path" jsonschema:"Canonical owning space path for the new overlay"`
	Title               string `json:"title" jsonschema:"Overlay title"`
	DescriptionMarkdown string `json:"description_markdown,omitempty" jsonschema:"Optional overlay description Markdown"`
}

type overlayListInput struct {
	SpacePath string `json:"space_path,omitempty" jsonschema:"Filter overlays by canonical space path"`
	Space     string `json:"space,omitempty" jsonschema:"Alias for space_path"`
	Status    string `json:"status,omitempty" jsonschema:"Filter by overlay status: DRAFT, PENDING_REVIEW, APPLIED, or DISCARDED (comma-separated)"`
}

type overlayIDInput struct {
	OverlayID string `json:"overlay_id" jsonschema:"Target overlay ID"`
}

type overlayUpdateDescriptionInput struct {
	OverlayID                  string  `json:"overlay_id" jsonschema:"Target overlay ID"`
	ExpectedDescriptionVersion *uint64 `json:"expected_description_version,omitempty" jsonschema:"Strict expected description version for CAS (0 for initial description)"`
	DescriptionMarkdown        string  `json:"description_markdown" jsonschema:"New overlay description Markdown"`
}

type overlaySubmitReviewInput struct {
	OverlayID          string `json:"overlay_id" jsonschema:"Target overlay ID"`
	ExpectedOverlayRev uint64 `json:"expected_overlay_rev" jsonschema:"Expected overlay revision for CAS"`
}

type overlayApplyInput struct {
	OverlayID          string  `json:"overlay_id" jsonschema:"Target overlay ID"`
	ExpectedOverlayRev *uint64 `json:"expected_overlay_rev,omitempty" jsonschema:"Strict expected overlay revision for CAS"`
	OperationID        string  `json:"operation_id,omitempty" jsonschema:"Optional idempotency key for the Apply saga"`
	ApplySummary       string  `json:"apply_summary,omitempty" jsonschema:"Optional summary recorded with the Apply saga"`
}

type overlayWorkingPutInput struct {
	OverlayID string                 `json:"overlay_id" jsonschema:"Target overlay ID"`
	Ops       []domain.OverlayItemOp `json:"ops" jsonschema:"Working buffer item operations (UPSERT or DELETE)"`
}

type overlayBatchWriteInput struct {
	OverlayID          string               `json:"overlay_id" jsonschema:"Target overlay ID"`
	Items              []domain.OverlayItem `json:"items" jsonschema:"Overlay items to stage or commit atomically"`
	StageOnly          bool                 `json:"stage_only,omitempty" jsonschema:"Stage items into the Working Buffer without creating a revision"`
	ExpectedOverlayRev *uint64              `json:"expected_overlay_rev,omitempty" jsonschema:"Strict expected overlay revision for CAS when stage_only is false"`
	Summary            string               `json:"summary,omitempty" jsonschema:"Optional revision summary"`
}

type overlayCheckpointInput struct {
	OverlayID          string  `json:"overlay_id" jsonschema:"Target overlay ID"`
	ExpectedOverlayRev *uint64 `json:"expected_overlay_rev,omitempty" jsonschema:"Strict expected overlay revision for CAS"`
	Summary            string  `json:"summary,omitempty" jsonschema:"Optional checkpoint summary"`
}

type overlayDiffInput struct {
	OverlayID string  `json:"overlay_id" jsonschema:"Target overlay ID"`
	FromRev   *uint64 `json:"from_rev,omitempty" jsonschema:"Source overlay revision"`
	ToRev     *uint64 `json:"to_rev,omitempty" jsonschema:"Target overlay revision"`
}

type overlayRollbackInput struct {
	OverlayID          string  `json:"overlay_id" jsonschema:"Target overlay ID"`
	ExpectedOverlayRev *uint64 `json:"expected_overlay_rev,omitempty" jsonschema:"Strict expected overlay revision for CAS"`
	TargetRev          *uint64 `json:"target_rev,omitempty" jsonschema:"Revision to restore as a new non-destructive revision"`
	Summary            string  `json:"summary,omitempty" jsonschema:"Optional rollback summary"`
}

func registerOverlayTools(s *mcp.Server, api *restPassthrough) {
	registerOverlayCRUDTools(s, api)
	registerOverlayReviewTools(s, api)
	registerOverlayWorkingTools(s, api)
	registerOverlayVersionTools(s, api)
	registerOverlayRollbackTool(s, api)
	registerOverlayViewTools(s, api)
}

func registerOverlayCRUDTools(s *mcp.Server, api *restPassthrough) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_create",
		Description: "Create a new space-scoped overlay draft (POST /api/v1/overlays)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayCreateInput) (*mcp.CallToolResult, any, error) {
		body := map[string]any{
			"space_path": in.SpacePath,
			"title":      in.Title,
		}
		if in.DescriptionMarkdown != "" {
			body["description_markdown"] = in.DescriptionMarkdown
		}
		return api.callTool(ctx, req.Extra, http.MethodPost, overlaysBasePath, nil, body)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_list",
		Description: "List overlays visible to the caller, optionally filtered by space and status (GET /api/v1/overlays)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayListInput) (*mcp.CallToolResult, any, error) {
		q := make(url.Values)
		setQueryIfNonEmpty(q, "space_path", firstNonEmpty(in.SpacePath, in.Space))
		setQueryIfNonEmpty(q, "status", in.Status)
		return api.callTool(ctx, req.Extra, http.MethodGet, overlaysBasePath, q, nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_get",
		Description: "Fetch overlay metadata, current revision, and Working Buffer summary (GET /api/v1/overlays/{overlayID})",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayIDInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		return api.callTool(ctx, req.Extra, http.MethodGet, overlayPath(id), nil, nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_update_description",
		Description: "Update overlay description Markdown with strict expected_description_version CAS (PATCH /api/v1/overlays/{overlayID}/description)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayUpdateDescriptionInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		if res, value, err := requireOverlayCAS("expected_description_version", in.ExpectedDescriptionVersion); res != nil || err != nil {
			return res, value, err
		}
		body := map[string]any{
			"expected_description_version": *in.ExpectedDescriptionVersion,
			"description_markdown":         in.DescriptionMarkdown,
		}
		return api.callTool(ctx, req.Extra, http.MethodPatch, overlayPath(id)+"/description", nil, body)
	})
}

func registerOverlayReviewTools(s *mcp.Server, api *restPassthrough) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_submit_review",
		Description: "Submit an overlay revision for review into the Inbox workflow (POST /api/v1/overlays/{overlayID}/submit-review)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlaySubmitReviewInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		body := map[string]any{"expected_overlay_rev": in.ExpectedOverlayRev}
		return api.callTool(ctx, req.Extra, http.MethodPost, overlayPath(id)+"/submit-review", nil, body)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_apply",
		Description: "Apply an overlay revision to the base space with strict expected_overlay_rev CAS and idempotent operation_id (POST /api/v1/overlays/{overlayID}/apply)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayApplyInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		if res, value, err := requireOverlayCAS("expected_overlay_rev", in.ExpectedOverlayRev); res != nil || err != nil {
			return res, value, err
		}
		body := map[string]any{"expected_overlay_rev": *in.ExpectedOverlayRev}
		if in.OperationID != "" {
			body["operation_id"] = in.OperationID
		}
		if in.ApplySummary != "" {
			body["apply_summary"] = in.ApplySummary
		}
		return api.callTool(ctx, req.Extra, http.MethodPost, overlayPath(id)+"/apply", nil, body)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_discard",
		Description: "Discard an overlay without mutating the base space (POST /api/v1/overlays/{overlayID}/discard)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayIDInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		return api.callTool(ctx, req.Extra, http.MethodPost, overlayPath(id)+"/discard", nil, nil)
	})
}

func registerOverlayWorkingTools(s *mcp.Server, api *restPassthrough) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_working_put",
		Description: "Stage incremental item operations into the overlay Working Buffer without full-space inference (PUT /api/v1/overlays/{overlayID}/working)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayWorkingPutInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		body := map[string]any{"ops": in.Ops}
		return api.callTool(ctx, req.Extra, http.MethodPut, overlayPath(id)+"/working", nil, body)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_working_discard",
		Description: "Clear all uncommitted Working Buffer changes for an overlay (DELETE /api/v1/overlays/{overlayID}/working)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayIDInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		return api.callTool(ctx, req.Extra, http.MethodDelete, overlayPath(id)+"/working", nil, nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_batch_write",
		Description: "Write a batch of overlay items atomically; stage_only=true uses the Working Buffer and requires no CAS, otherwise expected_overlay_rev is required (POST /api/v1/overlays/{overlayID}/items:batch)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayBatchWriteInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		if !in.StageOnly {
			if res, value, err := requireOverlayCAS("expected_overlay_rev", in.ExpectedOverlayRev); res != nil || err != nil {
				return res, value, err
			}
		}
		body := map[string]any{
			"items":      in.Items,
			"stage_only": in.StageOnly,
		}
		if in.ExpectedOverlayRev != nil {
			body["expected_overlay_rev"] = *in.ExpectedOverlayRev
		}
		if in.Summary != "" {
			body["summary"] = in.Summary
		}
		return api.callTool(ctx, req.Extra, http.MethodPost, overlayPath(id)+"/items:batch", nil, body)
	})
}

func registerOverlayVersionTools(s *mcp.Server, api *restPassthrough) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_checkpoint",
		Description: "Commit the Working Buffer as a new incremental revision with strict expected_overlay_rev CAS (POST /api/v1/overlays/{overlayID}/checkpoint)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayCheckpointInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		if res, value, err := requireOverlayCAS("expected_overlay_rev", in.ExpectedOverlayRev); res != nil || err != nil {
			return res, value, err
		}
		body := map[string]any{"expected_overlay_rev": *in.ExpectedOverlayRev}
		if in.Summary != "" {
			body["summary"] = in.Summary
		}
		return api.callTool(ctx, req.Extra, http.MethodPost, overlayPath(id)+"/checkpoint", nil, body)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_revisions",
		Description: "List the incremental revision chain of an overlay (GET /api/v1/overlays/{overlayID}/revisions)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayIDInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		return api.callTool(ctx, req.Extra, http.MethodGet, overlayPath(id)+"/revisions", nil, nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_diff",
		Description: "Diff two overlay revisions to see added, modified, and removed overlay items (GET /api/v1/overlays/{overlayID}/diff)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayDiffInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		q := make(url.Values)
		if in.FromRev != nil {
			q.Set("from_rev", strconv.FormatUint(*in.FromRev, 10))
		}
		if in.ToRev != nil {
			q.Set("to_rev", strconv.FormatUint(*in.ToRev, 10))
		}
		return api.callTool(ctx, req.Extra, http.MethodGet, overlayPath(id)+"/diff", q, nil)
	})
}

func registerOverlayRollbackTool(s *mcp.Server, api *restPassthrough) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_rollback",
		Description: "Restore an earlier overlay revision as a new non-destructive revision with strict CAS on expected_overlay_rev and target_rev (POST /api/v1/overlays/{overlayID}/rollback)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayRollbackInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayID(in.OverlayID)
		if res != nil || err != nil {
			return res, value, err
		}
		if res, value, err := requireOverlayCAS("expected_overlay_rev", in.ExpectedOverlayRev); res != nil || err != nil {
			return res, value, err
		}
		if res, value, err := requireOverlayCAS("target_rev", in.TargetRev); res != nil || err != nil {
			return res, value, err
		}
		body := map[string]any{
			"expected_overlay_rev": *in.ExpectedOverlayRev,
			"target_rev":           *in.TargetRev,
		}
		if in.Summary != "" {
			body["summary"] = in.Summary
		}
		return api.callTool(ctx, req.Extra, http.MethodPost, overlayPath(id)+"/rollback", nil, body)
	})
}
