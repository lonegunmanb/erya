package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxPassthroughResponseBytes = 16 << 20

var forwardedAuthHeaders = []string{
	"Authorization",
	"X-Erya-Principal-Kind",
	"X-Erya-Identity-ID",
	"X-Erya-On-Behalf-Of",
	"X-Erya-Batch-ID",
	"X-Erya-Delegation-Token",
}

func extraHeaders(extra *mcp.RequestExtra) http.Header {
	if extra == nil {
		return nil
	}
	return extra.Header
}

func copyAuthHeaders(dst, src http.Header) {
	if dst == nil || src == nil {
		return
	}
	for _, key := range forwardedAuthHeaders {
		if val := src.Get(key); val != "" {
			dst.Set(key, val)
		}
	}
}

type responseBuffer struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func newResponseBuffer() *responseBuffer {
	return &responseBuffer{
		header: make(http.Header),
		code:   http.StatusOK,
	}
}

func (b *responseBuffer) Header() http.Header {
	return b.header
}

func (b *responseBuffer) WriteHeader(statusCode int) {
	b.code = statusCode
}

func (b *responseBuffer) Write(p []byte) (int, error) {
	if b.body.Len()+len(p) > maxPassthroughResponseBytes {
		return 0, errors.New("mcpserver: response exceeds maximum size")
	}
	return b.body.Write(p)
}

type restPassthrough struct {
	handler http.Handler
}

func (p *restPassthrough) invoke(
	ctx context.Context,
	extra *mcp.RequestExtra,
	method, rawPath string,
	query url.Values,
	payload any,
) (int, []byte, error) {
	if p == nil || p.handler == nil {
		return 0, nil, errors.New("mcpserver: api handler is not configured")
	}
	var bodyReader io.Reader = http.NoBody
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, fmt.Errorf("mcpserver: encode request payload: %w", err)
		}
		bodyReader = bytes.NewReader(encoded)
	}
	target := rawPath
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://erya.internal"+target, bodyReader)
	if err != nil {
		return 0, nil, fmt.Errorf("mcpserver: build passthrough request: %w", err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	copyAuthHeaders(req.Header, callerHeaders(ctx, extra))
	rec := newResponseBuffer()
	p.handler.ServeHTTP(rec, req)
	return rec.code, rec.body.Bytes(), nil
}

func (p *restPassthrough) callTool(
	ctx context.Context,
	extra *mcp.RequestExtra,
	method, rawPath string,
	query url.Values,
	payload any,
) (*mcp.CallToolResult, any, error) {
	status, raw, err := p.invoke(ctx, extra, method, rawPath, query, payload)
	if err != nil {
		return nil, nil, err
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		text = fmt.Sprintf(`{"status":%d}`, status)
	}
	res := &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
		IsError: status >= http.StatusBadRequest,
	}
	return res, nil, nil
}

type emptyInput struct{}

type rawBodyInput struct {
	Body map[string]any `json:"body" jsonschema:"JSON request body matching the 1:1 Erya REST API schema"`
}

type entityBodyInput struct {
	EntityID string         `json:"entity_id" jsonschema:"Target entity ID"`
	Body     map[string]any `json:"body,omitempty" jsonschema:"Optional JSON request body"`
}

type entityRegisterInput struct {
	EntityID        string `json:"entity_id" jsonschema:"Target entity ID to register (e.g. type:Person, event:e1, process_def:p1, process:inst1, person:alice)"`
	OwnerSpacePath  string `json:"owner_space_path" jsonschema:"Canonical owning space path (e.g. /poi/s1e04) or erya://<ws>/spaces/... URI"`
	ObjectKind      string `json:"object_kind,omitempty" jsonschema:"Immutable object kind: entity, type, event, process_definition, or process_instance (defaults to entity)"`
	Visibility      string `json:"visibility,omitempty" jsonschema:"Optional visibility: PUBLIC, INTERNAL, or PRIVATE (defaults to space default_object_visibility)"`
	AutoAcceptLinks *bool  `json:"auto_accept_links,omitempty" jsonschema:"Optional flag to auto-accept incoming peer links"`
}

type wikiGetInput struct {
	EntityID string  `json:"entity_id" jsonschema:"Target entity ID"`
	Version  *uint64 `json:"version,omitempty" jsonschema:"Optional specific revision version number"`
	Rev      *uint64 `json:"rev,omitempty" jsonschema:"Alias for version"`
}

type wikiProposalsListInput struct {
	EntityID string `json:"entity_id,omitempty" jsonschema:"Filter proposals by entity_id"`
	Space    string `json:"space,omitempty" jsonschema:"Filter proposals by space path"`
	Status   string `json:"status,omitempty" jsonschema:"Filter proposals by status"`
}

type inboxListInput struct {
	Space    string `json:"space,omitempty" jsonschema:"Filter inbox items by space path"`
	EntityID string `json:"entity_id,omitempty" jsonschema:"Filter inbox items by entity_id"`
	Kind     string `json:"kind,omitempty" jsonschema:"Filter inbox items by kind"`
	Limit    *int   `json:"limit,omitempty" jsonschema:"Maximum number of inbox items to return"`
}

type archiveBinListInput struct {
	Kind  string `json:"kind,omitempty" jsonschema:"Archive item kind: ALL, SPACE, ENTITY, or CLAIM"`
	Limit *int   `json:"limit,omitempty" jsonschema:"Maximum number of archived items to return"`
	Query string `json:"q,omitempty" jsonschema:"Optional search query within archived items"`
}

type linkActionInput struct {
	LinkID string         `json:"link_id" jsonschema:"Peer link ID"`
	Body   map[string]any `json:"body,omitempty" jsonschema:"JSON request body"`
}

type proposalReviewInput struct {
	ProposalID string         `json:"proposal_id" jsonschema:"Wiki proposal ID"`
	Body       map[string]any `json:"body" jsonschema:"Review decision payload"`
}

type pendingReviewInput struct {
	PendingID string         `json:"pending_id" jsonschema:"Pending mutation ID"`
	Body      map[string]any `json:"body" jsonschema:"Review decision payload"`
}

type pendingCommentsListInput struct {
	PendingID  string `json:"pending_id" jsonschema:"Pending mutation or proposal ID"`
	Space      string `json:"space" jsonschema:"Space path owning the pending item"`
	TargetKind string `json:"target_kind,omitempty" jsonschema:"Optional comment target_kind"`
}

type pendingCommentAddInput struct {
	PendingID string         `json:"pending_id" jsonschema:"Pending mutation or proposal ID"`
	Body      map[string]any `json:"body" jsonschema:"Comment payload"`
}

type pendingCommentResolveInput struct {
	PendingID string         `json:"pending_id" jsonschema:"Pending mutation or proposal ID"`
	CommentID string         `json:"comment_id" jsonschema:"Comment ID to resolve"`
	Body      map[string]any `json:"body,omitempty" jsonschema:"Resolution payload"`
}

type searchQueryInput struct {
	Query       string `json:"q,omitempty" jsonschema:"Full-text search query"`
	Space       string `json:"space,omitempty" jsonschema:"Filter by canonical space path prefix"`
	SpacePrefix string `json:"space_prefix,omitempty" jsonschema:"Alias for space"`
	Kind        string `json:"kind,omitempty" jsonschema:"Comma-separated document kinds: ENTITY, TERM, OBSERVATION, REVISION"`
	Limit       *int   `json:"limit,omitempty" jsonschema:"Maximum number of hits to return"`
}

type blobMetaInput struct {
	BlobID string `json:"blob_id" jsonschema:"Content-addressed blob ID"`
}

type eventsPollInput struct {
	AfterCursor   *uint64 `json:"after_cursor,omitempty" jsonschema:"Journal cursor to poll after"`
	ExpectedEpoch string  `json:"expected_epoch,omitempty" jsonschema:"Expected journal epoch for gap detection"`
	Space         string  `json:"space,omitempty" jsonschema:"Filter events by space path prefix"`
	SpacePrefix   string  `json:"space_prefix,omitempty" jsonschema:"Alias for space"`
	Types         string  `json:"types,omitempty" jsonschema:"Comma-separated cognitive event types"`
	EventTypes    string  `json:"event_types,omitempty" jsonschema:"Alias for types"`
	Limit         *int    `json:"limit,omitempty" jsonschema:"Maximum number of events to return"`
	TailOnly      *bool   `json:"tail_only,omitempty" jsonschema:"Start from latest tail cursor"`
}

type eventsStreamInput struct {
	AfterCursor   *uint64 `json:"after_cursor,omitempty" jsonschema:"Journal cursor to start from"`
	ExpectedEpoch string  `json:"expected_epoch,omitempty" jsonschema:"Expected journal epoch"`
	Space         string  `json:"space,omitempty" jsonschema:"Filter events by space path prefix"`
	SpacePrefix   string  `json:"space_prefix,omitempty" jsonschema:"Alias for space"`
	Types         string  `json:"types,omitempty" jsonschema:"Comma-separated cognitive event types"`
	EventTypes    string  `json:"event_types,omitempty" jsonschema:"Alias for types"`
	Limit         *int    `json:"limit,omitempty" jsonschema:"Maximum number of events per batch"`
	TailOnly      *bool   `json:"tail_only,omitempty" jsonschema:"Start from latest tail cursor"`
}

func registerV2Tools(s *mcp.Server, api *restPassthrough) {
	registerSpaceAndCatalogTools(s, api)
	registerGovernanceTools(s, api)
	registerGraphAndEvalTools(s, api)
	registerWikiAndProcessTools(s, api)
	registerArchiveAndBlobTools(s, api)
	registerSEP3415EventTools(s, api)
}

func registerSpaceAndCatalogTools(s *mcp.Server, api *restPassthrough) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "catalog_get",
		Description: "Fetch the caller-visible catalog snapshot (GET /api/v1/catalog)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, any, error) {
		return api.callTool(ctx, req.Extra, http.MethodGet, "/api/v1/catalog", nil, nil)
	})
	registerBodyTool(s, api, "space_create", "Create a space (POST /api/v1/spaces)", http.MethodPost, "/api/v1/spaces")
	registerBodyTool(s, api, "space_query", "Query entities and facts in a space (POST /api/v1/spaces/query)", http.MethodPost, "/api/v1/spaces/query")
	registerBodyTool(s, api, "space_mutate", "Apply a mutation to a space (POST /api/v1/spaces/mutations)", http.MethodPost, "/api/v1/spaces/mutations")
	registerBodyTool(s, api, "space_set_visibility", "Update space visibility (PUT /api/v1/spaces/visibility)", http.MethodPut, "/api/v1/spaces/visibility")
	registerBodyTool(s, api, "space_set_imports", "Update space imports (PUT /api/v1/spaces/imports)", http.MethodPut, "/api/v1/spaces/imports")
}

func registerGovernanceTools(s *mcp.Server, api *restPassthrough) {
	registerBodyTool(s, api, "space_set_mode", "Configure directory AgentMode (PUT /api/v1/spaces/mode)", http.MethodPut, "/api/v1/spaces/mode")
	registerBodyTool(s, api, "space_set_vault_fence", "Configure directory vault fence (PUT /api/v1/spaces/vault-fence)", http.MethodPut, "/api/v1/spaces/vault-fence")
	registerBodyTool(s, api, "space_grant_permission", "Grant directory space permission (PUT /api/v1/spaces/grants)", http.MethodPut, "/api/v1/spaces/grants")
	registerBodyTool(s, api, "agent_set_ceiling", "Configure agent permission ceiling (PUT /api/v1/agents/ceilings)", http.MethodPut, "/api/v1/agents/ceilings")
	registerBodyTool(s, api, "space_rollback_bot", "Preview (dry_run:true) or execute batch bot rollback (POST /api/v1/spaces/rollback-bot)", http.MethodPost, "/api/v1/spaces/rollback-bot")

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pending_comments_list",
		Description: "List comments on a pending mutation or proposal (GET /api/v1/spaces/pending/{pendingID}/comments)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in pendingCommentsListInput) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(in.PendingID) == "" {
			return nil, nil, errors.New("pending_id is required")
		}
		q := make(url.Values)
		setQueryIfNonEmpty(q, "space", in.Space)
		setQueryIfNonEmpty(q, "target_kind", in.TargetKind)
		path := "/api/v1/spaces/pending/" + url.PathEscape(in.PendingID) + "/comments"
		return api.callTool(ctx, req.Extra, http.MethodGet, path, q, nil)
	})
	mcp.AddTool(s, &mcp.Tool{
		Name:        "pending_comment_add",
		Description: "Add a review comment to a pending item (POST /api/v1/spaces/pending/{pendingID}/comments)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in pendingCommentAddInput) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(in.PendingID) == "" {
			return nil, nil, errors.New("pending_id is required")
		}
		path := "/api/v1/spaces/pending/" + url.PathEscape(in.PendingID) + "/comments"
		return api.callTool(ctx, req.Extra, http.MethodPost, path, nil, in.Body)
	})
	mcp.AddTool(s, &mcp.Tool{
		Name:        "pending_comment_resolve",
		Description: "Resolve a pending review comment (POST /api/v1/spaces/pending/{pendingID}/comments/{commentID}/resolve)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in pendingCommentResolveInput) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(in.PendingID) == "" || strings.TrimSpace(in.CommentID) == "" {
			return nil, nil, errors.New("pending_id and comment_id are required")
		}
		path := "/api/v1/spaces/pending/" + url.PathEscape(in.PendingID) + "/comments/" + url.PathEscape(in.CommentID) + "/resolve"
		return api.callTool(ctx, req.Extra, http.MethodPost, path, nil, in.Body)
	})
}

func registerGraphAndEvalTools(s *mcp.Server, api *restPassthrough) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "search_query",
		Description: "Security-trimmed full-text and metadata search (GET /api/v1/search)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in searchQueryInput) (*mcp.CallToolResult, any, error) {
		q := make(url.Values)
		setQueryIfNonEmpty(q, "q", in.Query)
		setQueryIfNonEmpty(q, "space", firstNonEmpty(in.Space, in.SpacePrefix))
		setQueryIfNonEmpty(q, "kind", in.Kind)
		setQueryIntPtr(q, "limit", in.Limit)
		return api.callTool(ctx, req.Extra, http.MethodGet, "/api/v1/search", q, nil)
	})
	mcp.AddTool(s, &mcp.Tool{
		Name:        "entity_register",
		Description: "Register an entity with an immutable Stage 7 object_kind (entity, type, event, process_definition, process_instance) (POST /api/v1/entities)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in entityRegisterInput) (*mcp.CallToolResult, any, error) {
		return api.callTool(ctx, req.Extra, http.MethodPost, "/api/v1/entities", nil, in)
	})
	registerBodyTool(s, api, "entity_preview", "Preview entity graph neighborhood (POST /api/v1/entities/preview)", http.MethodPost, "/api/v1/entities/preview")
	registerBodyTool(s, api, "entity_move", "Move entity to another space (POST /api/v1/entities/move)", http.MethodPost, "/api/v1/entities/move")
	mcp.AddTool(s, &mcp.Tool{
		Name:        "entity_update_settings",
		Description: "Update entity governance/visibility settings (PUT /api/v1/entities/{entityID}/settings)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in entityBodyInput) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(in.EntityID) == "" {
			return nil, nil, errors.New("entity_id is required")
		}
		path := "/api/v1/entities/" + url.PathEscape(in.EntityID) + "/settings"
		return api.callTool(ctx, req.Extra, http.MethodPut, path, nil, in.Body)
	})
	registerBodyTool(s, api, "link_propose", "Propose a peer link (POST /api/v1/links)", http.MethodPost, "/api/v1/links")
	registerLinkActionTool(s, api, "link_modify", "Modify a peer link (POST /api/v1/links/{linkID}/modify)", "modify")
	registerLinkActionTool(s, api, "link_review", "Review a peer link (POST /api/v1/links/{linkID}/review)", "review")
	registerLinkActionTool(s, api, "link_revoke", "Revoke a peer link (POST /api/v1/links/{linkID}/revoke)", "revoke")
	registerBodyTool(s, api, "eval_run", "Run Mangle/epistemic evaluation (POST /api/v1/eval)", http.MethodPost, "/api/v1/eval")
	registerBodyTool(s, api, "eval_revalidate", "Revalidate an evaluation snapshot (POST /api/v1/eval/revalidate)", http.MethodPost, "/api/v1/eval/revalidate")
}

func registerWikiAndProcessTools(s *mcp.Server, api *restPassthrough) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "wiki_get",
		Description: "Read wiki Markdown page for an entity (GET /api/v1/wiki/{entityID})",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in wikiGetInput) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(in.EntityID) == "" {
			return nil, nil, errors.New("entity_id is required")
		}
		q := make(url.Values)
		ver := in.Version
		if ver == nil {
			ver = in.Rev
		}
		if ver != nil {
			q.Set("version", strconv.FormatUint(*ver, 10))
		}
		return api.callTool(ctx, req.Extra, http.MethodGet, "/api/v1/wiki/"+url.PathEscape(in.EntityID), q, nil)
	})
	registerEntityBodyTool(s, api, "wiki_put", "Update or propose wiki page changes (PUT /api/v1/wiki/{entityID})", http.MethodPut, "/api/v1/wiki/%s")
	registerEntityBodyTool(s, api, "wiki_validate", "Validate wiki Markdown inline primitives and 4-axis diagnostics (POST /api/v1/wiki/{entityID}/validate)", http.MethodPost, "/api/v1/wiki/%s/validate")
	mcp.AddTool(s, &mcp.Tool{
		Name:        "wiki_proposals_list",
		Description: "List pending wiki proposals (GET /api/v1/wiki/proposals)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in wikiProposalsListInput) (*mcp.CallToolResult, any, error) {
		q := make(url.Values)
		setQueryIfNonEmpty(q, "entity_id", in.EntityID)
		setQueryIfNonEmpty(q, "space", in.Space)
		setQueryIfNonEmpty(q, "status", in.Status)
		return api.callTool(ctx, req.Extra, http.MethodGet, "/api/v1/wiki/proposals", q, nil)
	})
	mcp.AddTool(s, &mcp.Tool{
		Name:        "wiki_proposal_review",
		Description: "Approve or reject a wiki proposal (POST /api/v1/wiki/proposals/{proposalID}/review)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in proposalReviewInput) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(in.ProposalID) == "" {
			return nil, nil, errors.New("proposal_id is required")
		}
		path := "/api/v1/wiki/proposals/" + url.PathEscape(in.ProposalID) + "/review"
		return api.callTool(ctx, req.Extra, http.MethodPost, path, nil, in.Body)
	})
	mcp.AddTool(s, &mcp.Tool{
		Name:        "inbox_list",
		Description: "List governance review inbox items (GET /api/v1/inbox)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in inboxListInput) (*mcp.CallToolResult, any, error) {
		q := make(url.Values)
		setQueryIfNonEmpty(q, "space", in.Space)
		setQueryIfNonEmpty(q, "entity_id", in.EntityID)
		setQueryIfNonEmpty(q, "kind", in.Kind)
		setQueryIntPtr(q, "limit", in.Limit)
		return api.callTool(ctx, req.Extra, http.MethodGet, "/api/v1/inbox", q, nil)
	})
	mcp.AddTool(s, &mcp.Tool{
		Name:        "pending_review",
		Description: "Approve or reject a pending space mutation (POST /api/v1/spaces/pending/{pendingID}/review)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in pendingReviewInput) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(in.PendingID) == "" {
			return nil, nil, errors.New("pending_id is required")
		}
		path := "/api/v1/spaces/pending/" + url.PathEscape(in.PendingID) + "/review"
		return api.callTool(ctx, req.Extra, http.MethodPost, path, nil, in.Body)
	})
	registerEntityBodyTool(s, api, "process_replay", "Run bi-temporal process replay with coverage proof (POST /api/v1/processes/{entityID}/replay)", http.MethodPost, "/api/v1/processes/%s/replay")
	registerEntityBodyTool(s, api, "process_diff_upgrade", "Compute semantic manifest upgrade diff for a process (POST /api/v1/processes/{entityID}/diff-upgrade)", http.MethodPost, "/api/v1/processes/%s/diff-upgrade")
}

func registerArchiveAndBlobTools(s *mcp.Server, api *restPassthrough) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "blob_meta",
		Description: "Read blob metadata without downloading binary bytes (GET /api/v1/blobs/{blobID}/meta)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in blobMetaInput) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(in.BlobID) == "" {
			return nil, nil, errors.New("blob_id is required")
		}
		path := "/api/v1/blobs/" + url.PathEscape(in.BlobID) + "/meta"
		return api.callTool(ctx, req.Extra, http.MethodGet, path, nil, nil)
	})
	registerBodyTool(s, api, "space_archive", "Archive a space (POST /api/v1/spaces/archive)", http.MethodPost, "/api/v1/spaces/archive")
	registerBodyTool(s, api, "entities_archive", "Archive entities (POST /api/v1/entities/archive)", http.MethodPost, "/api/v1/entities/archive")
	mcp.AddTool(s, &mcp.Tool{
		Name:        "archive_bin_list",
		Description: "List archived spaces and entities (GET /api/v1/archive-bin)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in archiveBinListInput) (*mcp.CallToolResult, any, error) {
		q := make(url.Values)
		setQueryIfNonEmpty(q, "kind", in.Kind)
		setQueryIntPtr(q, "limit", in.Limit)
		setQueryIfNonEmpty(q, "q", in.Query)
		return api.callTool(ctx, req.Extra, http.MethodGet, "/api/v1/archive-bin", q, nil)
	})
	registerBodyTool(s, api, "archive_bin_restore", "Restore archived spaces or entities (POST /api/v1/archive-bin/restore)", http.MethodPost, "/api/v1/archive-bin/restore")
}

func registerSEP3415EventTools(s *mcp.Server, api *restPassthrough) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "events_list",
		Description: "SEP-3415 formal cognitive events list from EventJournalActor (GET /api/v1/events/poll)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in eventsPollInput) (*mcp.CallToolResult, any, error) {
		return api.callTool(ctx, req.Extra, http.MethodGet, "/api/v1/events/poll", buildEventsQuery(in), nil)
	})
	mcp.AddTool(s, &mcp.Tool{
		Name:        "events_poll",
		Description: "SEP-3415 cursor-based formal cognitive event poll from EventJournalActor (GET /api/v1/events/poll)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in eventsPollInput) (*mcp.CallToolResult, any, error) {
		return api.callTool(ctx, req.Extra, http.MethodGet, "/api/v1/events/poll", buildEventsQuery(in), nil)
	})
	mcp.AddTool(s, &mcp.Tool{
		Name:        "events_stream",
		Description: "SEP-3415 formal cognitive event stream snapshot and subscribable resource URI (isolated from L3 draft channel)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in eventsStreamInput) (*mcp.CallToolResult, any, error) {
		pollIn := eventsPollInput(in)
		q := buildEventsQuery(pollIn)
		status, raw, err := api.invoke(ctx, req.Extra, http.MethodGet, "/api/v1/events/poll", q, nil)
		if err != nil {
			return nil, nil, err
		}
		if status >= http.StatusBadRequest {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: strings.TrimSpace(string(raw))}},
				IsError: true,
			}, nil, nil
		}
		resourceURI := FormalEventsDefaultURI
		if len(q) > 0 {
			resourceURI += "?" + q.Encode()
		}
		envelope := map[string]any{
			"channel":      "formal_cognitive_events",
			"resource_uri": resourceURI,
			"batch":        json.RawMessage(raw),
		}
		encoded, marshalErr := json.Marshal(envelope)
		if marshalErr != nil {
			return nil, nil, fmt.Errorf("mcpserver: encode events_stream response: %w", marshalErr)
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(encoded)}},
		}, nil, nil
	})
}

func registerFormalEventResources(s *mcp.Server, api *restPassthrough) {
	readFormalEvents := func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		uri := FormalEventsDefaultURI
		if req != nil && req.Params != nil && req.Params.URI != "" {
			uri = req.Params.URI
		}
		q := make(url.Values)
		if parsed, err := url.Parse(uri); err == nil {
			q = parsed.Query()
		}
		status, raw, err := api.invoke(ctx, req.Extra, http.MethodGet, "/api/v1/events/poll", q, nil)
		if err != nil {
			return nil, err
		}
		if status >= http.StatusBadRequest {
			return nil, fmt.Errorf("mcpserver: read formal events failed with status %d: %s", status, strings.TrimSpace(string(raw)))
		}
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{{
				URI:      uri,
				MIMEType: "application/json",
				Text:     strings.TrimSpace(string(raw)),
			}},
		}, nil
	}
	s.AddResource(&mcp.Resource{
		URI:         FormalEventsDefaultURI,
		Name:        "formal-cognitive-events",
		Description: "SEP-3415 formal cognitive event journal stream (EventJournalActor)",
		MIMEType:    "application/json",
	}, readFormalEvents)
	s.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: FormalEventsResourcePrefix + "{channel}",
		Name:        "formal-cognitive-events-channel",
		Description: "Scoped SEP-3415 formal cognitive event journal stream",
		MIMEType:    "application/json",
	}, readFormalEvents)
	s.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: FormalEventsResourcePrefix + "{channel}{?after_cursor,expected_epoch,limit,space,tail_only,types}",
		Name:        "formal-cognitive-events-filtered",
		Description: "Filtered SEP-3415 formal cognitive event journal stream",
		MIMEType:    "application/json",
	}, readFormalEvents)
	s.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: FormalEventsResourcePrefix + "{channel}?{+query}",
		Name:        "formal-cognitive-events-query",
		Description: "Filtered SEP-3415 formal cognitive event journal stream with arbitrary query order",
		MIMEType:    "application/json",
	}, readFormalEvents)
}

func registerBodyTool(s *mcp.Server, api *restPassthrough, name, desc, method, path string) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        name,
		Description: desc,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in rawBodyInput) (*mcp.CallToolResult, any, error) {
		return api.callTool(ctx, req.Extra, method, path, nil, in.Body)
	})
}

func registerEntityBodyTool(s *mcp.Server, api *restPassthrough, name, desc, method, pathFmt string) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        name,
		Description: desc,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in entityBodyInput) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(in.EntityID) == "" {
			return nil, nil, errors.New("entity_id is required")
		}
		path := fmt.Sprintf(pathFmt, url.PathEscape(in.EntityID))
		return api.callTool(ctx, req.Extra, method, path, nil, in.Body)
	})
}

func registerLinkActionTool(s *mcp.Server, api *restPassthrough, name, desc, action string) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        name,
		Description: desc,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in linkActionInput) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(in.LinkID) == "" {
			return nil, nil, errors.New("link_id is required")
		}
		path := "/api/v1/links/" + url.PathEscape(in.LinkID) + "/" + action
		return api.callTool(ctx, req.Extra, http.MethodPost, path, nil, in.Body)
	})
}

func buildEventsQuery(in eventsPollInput) url.Values {
	q := make(url.Values)
	if in.AfterCursor != nil {
		q.Set("after_cursor", strconv.FormatUint(*in.AfterCursor, 10))
	}
	setQueryIfNonEmpty(q, "expected_epoch", in.ExpectedEpoch)
	setQueryIfNonEmpty(q, "space", firstNonEmpty(in.Space, in.SpacePrefix))
	setQueryIfNonEmpty(q, "types", firstNonEmpty(in.Types, in.EventTypes))
	setQueryIntPtr(q, "limit", in.Limit)
	if in.TailOnly != nil {
		q.Set("tail_only", strconv.FormatBool(*in.TailOnly))
	}
	return q
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func setQueryIfNonEmpty(q url.Values, key, val string) {
	if trimmed := strings.TrimSpace(val); trimmed != "" {
		q.Set(key, trimmed)
	}
}

func setQueryIntPtr(q url.Values, key string, val *int) {
	if val != nil {
		q.Set(key, strconv.Itoa(*val))
	}
}
