package mcpserver

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const ingestBasePath = "/api/v1/overlays/ingest"

func ingestTaskPath(taskID, suffix string) string {
	return ingestBasePath + "/" + url.PathEscape(taskID) + suffix
}

type overlayIngestSourceInput struct {
	SourceID    string `json:"source_id,omitempty" jsonschema:"Optional stable source identifier; defaults to source-N"`
	BlobID      string `json:"blob_id,omitempty" jsonschema:"Uploaded attachment blob ID for a local document source"`
	Filename    string `json:"filename,omitempty" jsonschema:"Display filename paired with blob_id"`
	ExternalURL string `json:"external_url,omitempty" jsonschema:"Public HTTP(S) URL source; validated against SSRF rules by the server"`
}

type overlayIngestSubmitInput struct {
	SpacePath      string                     `json:"space_path" jsonschema:"Canonical target space path"`
	BatchTitle     string                     `json:"batch_title,omitempty" jsonschema:"Optional batch title"`
	Mode           string                     `json:"mode,omitempty" jsonschema:"Ingest mode: SINGLE_DOC (default) or TOPIC_BATCH"`
	Sources        []overlayIngestSourceInput `json:"sources" jsonschema:"One or more sources; each sets exactly one of blob_id+filename or external_url"`
	IdempotencyKey string                     `json:"idempotency_key,omitempty" jsonschema:"Optional space-scoped idempotency key"`
}

type overlayIngestTaskIDInput struct {
	TaskID string `json:"task_id" jsonschema:"Ingest task ID"`
}

func requireOverlayIngestTaskID(raw string) (string, *mcp.CallToolResult, any, error) {
	id := strings.TrimSpace(raw)
	if id == "" {
		res, value, err := overlayValidationError("task_id")
		return "", res, value, err
	}
	return id, nil, nil, nil
}

func registerIngestTools(s *mcp.Server, api *restPassthrough) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_ingest_submit",
		Description: "Submit a single-document or topic-batch knowledge compilation task to the nib ingest pipeline (POST /api/v1/overlays/ingest). Delegation credentials are forbidden",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayIngestSubmitInput) (*mcp.CallToolResult, any, error) {
		body := map[string]any{
			"space_path": in.SpacePath,
			"sources":    in.Sources,
		}
		if in.BatchTitle != "" {
			body["batch_title"] = in.BatchTitle
		}
		if in.Mode != "" {
			body["mode"] = in.Mode
		}
		if in.IdempotencyKey != "" {
			body["idempotency_key"] = in.IdempotencyKey
		}
		return api.callTool(ctx, req.Extra, http.MethodPost, ingestBasePath, nil, body)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_ingest_status",
		Description: "Fetch the status, overlay_id, and sanitized error summary of an ingest task (GET /api/v1/overlays/ingest/{taskID})",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayIngestTaskIDInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayIngestTaskID(in.TaskID)
		if res != nil || err != nil {
			return res, value, err
		}
		return api.callTool(ctx, req.Extra, http.MethodGet, ingestTaskPath(id, ""), nil, nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "overlay_ingest_cancel",
		Description: "Cancel a queued or running ingest task and revoke its worker delegation (POST /api/v1/overlays/ingest/{taskID}/cancel)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in overlayIngestTaskIDInput) (*mcp.CallToolResult, any, error) {
		id, res, value, err := requireOverlayIngestTaskID(in.TaskID)
		if res != nil || err != nil {
			return res, value, err
		}
		return api.callTool(ctx, req.Extra, http.MethodPost, ingestTaskPath(id, "/cancel"), nil, nil)
	})
}
