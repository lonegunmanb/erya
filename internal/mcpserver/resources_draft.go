package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type activeDraftsResourcePayload struct {
	WorkspaceID    domain.WorkspaceID `json:"workspace_id"`
	CanonicalURI   string             `json:"canonical_uri"`
	Drafts         []draftListEntry   `json:"drafts"`
	ActiveSessions []FocusSnapshot    `json:"active_sessions"`
}

func registerDraftResources(s *mcp.Server, api *restPassthrough, awareness AwarenessProvider, wsID domain.WorkspaceID) {
	wsID = resolveWorkspaceID(wsID)
	dt := &draftToolSet{
		api:         api,
		awareness:   awareness,
		workspaceID: wsID,
	}
	activeURI := formatActiveDraftsCanonicalURI(wsID)

	s.AddResource(&mcp.Resource{
		URI:         activeURI,
		Name:        "active-drafts",
		Description: "Authorized private drafts with live human awareness presence (erya://<ws_id>/drafts/active)",
		MIMEType:    "application/json",
	}, dt.readDraftResource)

	s.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: "erya://{ws_id}/drafts/active",
		Name:        "active-drafts-workspace",
		Description: "Workspace-scoped authorized active drafts resource",
		MIMEType:    "application/json",
	}, dt.readDraftResource)

	s.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: "erya://{ws_id}/drafts/{draft_id}",
		Name:        "draft-document",
		Description: "Authorized private draft content, outline, diagnostics, and frozen focus_ref snapshot",
		MIMEType:    "application/json",
	}, dt.readDraftResource)
}

func (dt *draftToolSet) readDraftResource(
	ctx context.Context,
	req *mcp.ReadResourceRequest,
) (*mcp.ReadResourceResult, error) {
	if req == nil || req.Params == nil || strings.TrimSpace(req.Params.URI) == "" {
		return nil, errors.New("mcpserver: draft resource URI is required")
	}
	rawURI := strings.TrimSpace(req.Params.URI)
	ref, err := domain.ParseEryaURIForWorkspace(rawURI, dt.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("mcpserver: invalid draft resource URI: %w", err)
	}
	headers := callerHeaders(ctx, req.Extra)
	switch ref.Kind {
	case domain.ResourceKindActiveDraft:
		return dt.readActiveDraftsResource(ctx, req.Extra, headers, rawURI)
	case domain.ResourceKindDrafts:
		return dt.readSingleDraftResource(ctx, req.Extra, headers, rawURI, ref.DraftID)
	default:
		return nil, fmt.Errorf("mcpserver: unsupported draft resource kind %q", ref.Kind)
	}
}

func (dt *draftToolSet) readActiveDraftsResource(
	ctx context.Context,
	extra *mcp.RequestExtra,
	headers http.Header,
	rawURI string,
) (*mcp.ReadResourceResult, error) {
	entries, status, rawErr, err := dt.listVisibleDrafts(ctx, extra, headers)
	if err != nil {
		return nil, err
	}
	if status >= http.StatusBadRequest {
		return nil, fmt.Errorf("mcpserver: read active drafts failed with status %d: %s", status, strings.TrimSpace(string(rawErr)))
	}
	// Only issue focus snapshots for drafts already visible to this caller (zero cross-draft leakage).
	activeSessions := []FocusSnapshot{}
	if dt.awareness != nil {
		for _, entry := range entries {
			if !entry.HumanAwareness.Online {
				continue
			}
			snaps, sErr := dt.awareness.IssueFocusSnapshots(ctx, headers, entry.DraftID)
			if sErr == nil && len(snaps) > 0 {
				activeSessions = append(activeSessions, snaps...)
			}
		}
	}
	payload := activeDraftsResourcePayload{
		WorkspaceID:    dt.workspaceID,
		CanonicalURI:   formatActiveDraftsCanonicalURI(dt.workspaceID),
		Drafts:         entries,
		ActiveSessions: activeSessions,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("mcpserver: encode active drafts resource: %w", err)
	}
	return &mcp.ReadResourceResult{
		Contents: []*mcp.ResourceContents{{
			URI:      rawURI,
			MIMEType: "application/json",
			Text:     string(encoded),
		}},
	}, nil
}

func (dt *draftToolSet) readSingleDraftResource(
	ctx context.Context,
	extra *mcp.RequestExtra,
	headers http.Header,
	rawURI, draftID string,
) (*mcp.ReadResourceResult, error) {
	doc, status, rawErr, err := dt.getEnrichedDraft(ctx, extra, headers, draftID, "")
	if err != nil {
		return nil, err
	}
	if status >= http.StatusBadRequest {
		return nil, fmt.Errorf("mcpserver: read draft %q failed with status %d: %s", draftID, status, strings.TrimSpace(string(rawErr)))
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("mcpserver: encode draft resource: %w", err)
	}
	return &mcp.ReadResourceResult{
		Contents: []*mcp.ResourceContents{{
			URI:      rawURI,
			MIMEType: "application/json",
			Text:     string(encoded),
		}},
	}, nil
}

func newDraftSubscriptionAuthorizer(
	api *restPassthrough,
	wsID domain.WorkspaceID,
	next SubscriptionAuthorizer,
) SubscriptionAuthorizer {
	wsID = resolveWorkspaceID(wsID)
	return func(ctx context.Context, headers http.Header, uri string) error {
		if isDraftResourceURI(uri) {
			if err := authorizeDraftSubscriptionURI(ctx, api, wsID, headers, uri); err != nil {
				return err
			}
		}
		if next != nil {
			return next(ctx, headers, uri)
		}
		return nil
	}
}

func isDraftResourceURI(uri string) bool {
	if !strings.HasPrefix(uri, domain.EryaURIScheme+"://") {
		return false
	}
	if strings.HasPrefix(uri, FormalEventsResourcePrefix) {
		return false
	}
	return strings.Contains(uri, "/drafts/")
}

func authorizeDraftSubscriptionURI(
	ctx context.Context,
	api *restPassthrough,
	wsID domain.WorkspaceID,
	headers http.Header,
	uri string,
) error {
	ref, err := domain.ParseEryaURIForWorkspace(uri, wsID)
	if err != nil {
		return fmt.Errorf("mcpserver: unauthorized or invalid draft subscription URI: %w", err)
	}
	extra := &mcp.RequestExtra{Header: headers}
	switch ref.Kind {
	case domain.ResourceKindActiveDraft:
		status, raw, invErr := api.invoke(ctx, extra, http.MethodGet, "/api/v1/drafts", nil, nil)
		if invErr != nil {
			return invErr
		}
		if status >= http.StatusBadRequest {
			return fmt.Errorf("mcpserver: draft subscription denied (%d): %s", status, strings.TrimSpace(string(raw)))
		}
		return nil
	case domain.ResourceKindDrafts:
		path := "/api/v1/drafts/" + url.PathEscape(ref.DraftID)
		status, raw, invErr := api.invoke(ctx, extra, http.MethodGet, path, nil, nil)
		if invErr != nil {
			return invErr
		}
		if status < http.StatusBadRequest {
			return nil
		}
		if status == http.StatusNotFound && isHumanUserHeaders(headers) {
			listStatus, _, listErr := api.invoke(ctx, extra, http.MethodGet, "/api/v1/drafts", nil, nil)
			if listErr == nil && listStatus < http.StatusBadRequest {
				return nil
			}
		}
		return fmt.Errorf("mcpserver: draft subscription denied (%d): %s", status, strings.TrimSpace(string(raw)))
	default:
		return fmt.Errorf("mcpserver: unsupported draft subscription kind %q", ref.Kind)
	}
}

func isHumanUserHeaders(headers http.Header) bool {
	if headers == nil {
		return false
	}
	if strings.TrimSpace(headers.Get("X-Erya-Delegation-Token")) != "" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(headers.Get("X-Erya-Principal-Kind")), "USER")
}
