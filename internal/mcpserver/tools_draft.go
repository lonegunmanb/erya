package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// DefaultWorkspaceID is the canonical workspace authority used when
	// Options.WorkspaceID is not explicitly configured.
	DefaultWorkspaceID domain.WorkspaceID = "ws"

	// ErrCodeFocusRefStale indicates an expired, unknown, or disconnected focus_ref.
	ErrCodeFocusRefStale = "FOCUS_REF_STALE"
	// ErrCodeFocusTargetDrifted indicates the frozen focus_ref target changed,
	// was deleted, duplicated, fenced, or mismatched by the requested patch.
	ErrCodeFocusTargetDrifted = "FOCUS_TARGET_DRIFTED"
	// ErrCodeFocusUnsyncedLocalInput indicates the frozen focus_ref covers unsynced
	// local browser edits and cannot be patched directly.
	ErrCodeFocusUnsyncedLocalInput = "FOCUS_UNSYNCED_LOCAL_INPUT"
)

// ErrFocusRefStale is returned by AwarenessProvider.ResolveFocusRef when a
// focus_ref is unknown, expired, belongs to another owner, or its originating
// editor_session_id is no longer active.
var ErrFocusRefStale = errors.New("mcpserver: focus_ref is stale or expired")

// UTF16Range represents a half-open [From, To) UTF-16 code-unit selection range.
type UTF16Range struct {
	From int `json:"from"`
	To   int `json:"to"`
}

// FocusTarget identifies the primitive frozen inside a focus_ref snapshot.
type FocusTarget struct {
	Kind        collab.PrimitiveKind `json:"kind"`
	ID          string               `json:"id"`
	Fingerprint string               `json:"fingerprint,omitempty"`
}

// FocusSnapshot is an immutable focus_ref snapshot issued to MCP callers.
type FocusSnapshot struct {
	FocusRef              string       `json:"focus_ref"`
	EditorSessionID       string       `json:"editor_session_id"`
	DraftID               string       `json:"draft_id"`
	DraftRev              uint64       `json:"draft_rev"`
	CursorUTF16           int          `json:"cursor_utf16"`
	SelectionUTF16        *UTF16Range  `json:"selection_utf16,omitempty"`
	Target                *FocusTarget `json:"target,omitempty"`
	HasUnsyncedLocalEdits bool         `json:"has_unsynced_local_edits"`
	Editable              bool         `json:"editable"`
	Reason                string       `json:"reason,omitempty"`
	IssuedAt              time.Time    `json:"issued_at"`
	ExpiresAt             time.Time    `json:"expires_at"`
}

// HumanAwarenessSummary summarizes live browser presence for a draft.
type HumanAwarenessSummary struct {
	Online                bool         `json:"online"`
	SessionCount          int          `json:"session_count"`
	EditorSessionIDs      []string     `json:"editor_session_ids,omitempty"`
	LatestDraftRev        uint64       `json:"latest_draft_rev,omitempty"`
	FocusedTarget         *FocusTarget `json:"focused_target,omitempty"`
	HasUnsyncedLocalEdits bool         `json:"has_unsynced_local_edits,omitempty"`
	UpdatedAt             *time.Time   `json:"updated_at,omitempty"`
}

// AwarenessProvider decouples internal/mcpserver from internal/server's
// in-memory AwarenessHub while preserving strict owner_user_id isolation.
type AwarenessProvider interface {
	DraftAwareness(ctx context.Context, headers http.Header, draftID string) (HumanAwarenessSummary, error)
	IssueFocusSnapshots(ctx context.Context, headers http.Header, draftID string) ([]FocusSnapshot, error)
	ResolveFocusRef(ctx context.Context, headers http.Header, focusRef string) (FocusSnapshot, error)
}

type draftListInput struct{}

type draftGetInput struct {
	DraftID  string `json:"draft_id,omitempty" jsonschema:"Target draft ID"`
	EntityID string `json:"entity_id,omitempty" jsonschema:"Optional entity ID when looking up a draft by entity"`
}

type draftPatchInput struct {
	DraftID     string                  `json:"draft_id" jsonschema:"Target draft ID"`
	BaseRev     uint64                  `json:"base_rev" jsonschema:"Base draft revision for 4-condition semantic patch"`
	OperationID string                  `json:"operation_id,omitempty" jsonschema:"Client idempotency key"`
	FocusRef    string                  `json:"focus_ref,omitempty" jsonschema:"Optional frozen focus_ref snapshot ID; omit in headless mode"`
	Operations  []collab.PatchOperation `json:"operations" jsonschema:"Atomic semantic patch operations"`
	Summary     string                  `json:"summary,omitempty" jsonschema:"Optional edit summary"`
}

type draftPutInput struct {
	DraftID         string  `json:"draft_id,omitempty" jsonschema:"Target draft ID"`
	EntityID        string  `json:"entity_id,omitempty" jsonschema:"Target entity ID (required when creating a new draft)"`
	ExpectedRev     *uint64 `json:"expected_rev" jsonschema:"Strict expected_rev for optimistic locking (0 for initial creation)"`
	ContentMarkdown string  `json:"content_markdown" jsonschema:"Full Markdown content"`
	Summary         string  `json:"summary,omitempty" jsonschema:"Optional draft summary"`
	OperationID     string  `json:"operation_id,omitempty" jsonschema:"Optional idempotency key"`
}

type wikiPublishDraftInput struct {
	EntityID                string                   `json:"entity_id" jsonschema:"Target wiki entity ID"`
	DraftID                 string                   `json:"draft_id" jsonschema:"Draft ID to publish"`
	ExpectedDraftRev        uint64                   `json:"expected_draft_rev" jsonschema:"Expected draft revision (CAS)"`
	ExpectedDocumentVersion uint64                   `json:"expected_document_version" jsonschema:"Expected official wiki document version (CAS)"`
	Summary                 string                   `json:"summary,omitempty" jsonschema:"Optional publish summary"`
	RetractLinks            []collab.RetractLinkSpec `json:"retract_links,omitempty" jsonschema:"Optional peer links to retract during publish"`
}

type draftListEntry struct {
	collab.UserDraft
	CanonicalURI   string                `json:"canonical_uri"`
	HumanAwareness HumanAwarenessSummary `json:"human_awareness"`
}

type draftListEnvelope struct {
	Drafts []draftListEntry `json:"drafts"`
}

type draftRESTListPayload struct {
	Drafts []collab.UserDraft `json:"drafts"`
}

type draftRESTGetPayload struct {
	DraftID         string                         `json:"draft_id"`
	EntityID        string                         `json:"entity_id"`
	DraftRev        uint64                         `json:"draft_rev"`
	ContentMarkdown string                         `json:"content_markdown"`
	Outline         []collab.PrimitiveOutlineEntry `json:"outline"`
}

type restErrorEnvelope struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type draftToolSet struct {
	api         *restPassthrough
	awareness   AwarenessProvider
	workspaceID domain.WorkspaceID
}

func registerDraftTools(s *mcp.Server, api *restPassthrough, awareness AwarenessProvider, wsID domain.WorkspaceID) {
	dt := &draftToolSet{
		api:         api,
		awareness:   awareness,
		workspaceID: resolveWorkspaceID(wsID),
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "erya_draft_list",
		Description: "List drafts visible under caller's delegation credential, pinned with human_awareness.online first",
	}, dt.handleDraftList)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "erya_draft_get",
		Description: "Read authoritative draft Markdown, primitive outline, 4-axis diagnostics, publishable flag, and frozen focus_ref snapshots",
	}, dt.handleDraftGet)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "erya_draft_patch",
		Description: "Apply atomic 4-condition semantic patch with operation_id idempotency and optional focus_ref validation (headless mode supported)",
	}, dt.handleDraftPatch)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "erya_draft_put",
		Description: "Full-document draft write with strict expected_rev optimistic locking",
	}, dt.handleDraftPut)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "erya_wiki_publish_draft",
		Description: "Publish a specific draft revision against a specific wiki document version with dual-CAS and independent wiki:publish authorization",
	}, dt.handleWikiPublishDraft)
}

func (dt *draftToolSet) handleDraftList(
	ctx context.Context,
	req *mcp.CallToolRequest,
	_ draftListInput,
) (*mcp.CallToolResult, any, error) {
	headers := callerHeaders(ctx, req.Extra)
	entries, status, rawErr, err := dt.listVisibleDrafts(ctx, req.Extra, headers)
	if err != nil {
		return nil, nil, err
	}
	if status >= http.StatusBadRequest {
		return rawErrorToolResult(status, rawErr), nil, nil
	}
	return jsonToolResult(draftListEnvelope{Drafts: entries}, false)
}

func (dt *draftToolSet) handleDraftGet(
	ctx context.Context,
	req *mcp.CallToolRequest,
	in draftGetInput,
) (*mcp.CallToolResult, any, error) {
	draftID := strings.TrimSpace(in.DraftID)
	entityID := strings.TrimSpace(in.EntityID)
	if draftID == "" && entityID == "" {
		return nil, nil, errors.New("draft_id or entity_id is required")
	}
	headers := callerHeaders(ctx, req.Extra)
	enriched, status, rawErr, err := dt.getEnrichedDraft(ctx, req.Extra, headers, draftID, entityID)
	if err != nil {
		return nil, nil, err
	}
	if status >= http.StatusBadRequest {
		return rawErrorToolResult(status, rawErr), nil, nil
	}
	return jsonToolResult(enriched, false)
}

func (dt *draftToolSet) handleDraftPatch(
	ctx context.Context,
	req *mcp.CallToolRequest,
	in draftPatchInput,
) (*mcp.CallToolResult, any, error) {
	draftID := strings.TrimSpace(in.DraftID)
	if draftID == "" {
		return nil, nil, errors.New("draft_id is required")
	}
	ops := make([]collab.PatchOperation, len(in.Operations))
	copy(ops, in.Operations)
	focusRef := strings.TrimSpace(in.FocusRef)
	if focusRef != "" {
		errRes, err := dt.validateAndBindFocusRef(ctx, req.Extra, draftID, focusRef, strings.TrimSpace(in.OperationID), ops)
		if err != nil {
			return nil, nil, err
		}
		if errRes != nil {
			return errRes, nil, nil
		}
	}
	body := map[string]any{
		"base_rev":   in.BaseRev,
		"operations": ops,
	}
	if opID := strings.TrimSpace(in.OperationID); opID != "" {
		body["operation_id"] = opID
	}
	if in.Summary != "" {
		body["summary"] = in.Summary
	}
	path := "/api/v1/drafts/" + url.PathEscape(draftID) + "/patch"
	status, raw, err := dt.api.invoke(ctx, req.Extra, http.MethodPost, path, nil, body)
	if err != nil {
		return nil, nil, err
	}
	if status == http.StatusConflict && focusRef != "" && isDriftConflictResponse(raw) {
		return focusErrorToolResult(ErrCodeFocusTargetDrifted, "focus_ref target drifted in authoritative draft", map[string]any{
			"focus_ref": focusRef,
		})
	}
	if status >= http.StatusBadRequest {
		return rawErrorToolResult(status, raw), nil, nil
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: strings.TrimSpace(string(raw))}},
	}, nil, nil
}

func (dt *draftToolSet) validateAndBindFocusRef(
	ctx context.Context,
	extra *mcp.RequestExtra,
	draftID, focusRef, operationID string,
	ops []collab.PatchOperation,
) (*mcp.CallToolResult, error) {
	// Authorize and load authoritative draft first so unauthorized callers cannot probe focus_ref IDs.
	getPath := "/api/v1/drafts/" + url.PathEscape(draftID)
	status, raw, err := dt.api.invoke(ctx, extra, http.MethodGet, getPath, nil, nil)
	if err != nil {
		return nil, err
	}
	if status >= http.StatusBadRequest {
		return rawErrorToolResult(status, raw), nil
	}
	if dt.awareness == nil {
		res, _, err := focusErrorToolResult(ErrCodeFocusRefStale, "focus_ref expired or editor session is no longer active", map[string]any{
			"focus_ref": focusRef,
		})
		return res, err
	}
	headers := callerHeaders(ctx, extra)
	snap, err := dt.awareness.ResolveFocusRef(ctx, headers, focusRef)
	if err != nil || snap.DraftID != draftID {
		res, _, encErr := focusErrorToolResult(ErrCodeFocusRefStale, "focus_ref expired or editor session is no longer active", map[string]any{
			"focus_ref": focusRef,
		})
		return res, encErr
	}
	if snap.HasUnsyncedLocalEdits {
		res, _, encErr := focusErrorToolResult(ErrCodeFocusUnsyncedLocalInput, "focus_ref contains unsynced local edits", map[string]any{
			"focus_ref": focusRef,
			"reason":    "UNSYNCED_LOCAL_INPUT",
		})
		return res, encErr
	}
	if !snap.Editable || snap.Target == nil || strings.TrimSpace(snap.Target.Fingerprint) == "" {
		res, _, encErr := focusErrorToolResult(ErrCodeFocusTargetDrifted, "focus_ref does not have an editable bound target fingerprint", map[string]any{
			"focus_ref": focusRef,
			"reason":    snap.Reason,
		})
		return res, encErr
	}
	if errRes, bindErr := bindOpsToFocusTarget(snap, ops); bindErr != nil || errRes != nil {
		return errRes, bindErr
	}
	var current draftRESTGetPayload
	if unmarshalErr := json.Unmarshal(raw, &current); unmarshalErr != nil {
		return nil, fmt.Errorf("mcpserver: decode draft for focus_ref check: %w", unmarshalErr)
	}
	driftRes, driftErr := checkFocusTargetDrift(snap, current)
	if driftErr != nil || driftRes == nil {
		return driftRes, driftErr
	}
	// Preserve lost-ACK idempotent replay: if a durable receipt exists for
	// operationID, forward the frozen normalized operations to POST /patch so
	// SQLite enforces exact payload-hash equality (replay or IDEMPOTENCY_CONFLICT).
	if operationID != "" && dt.hasDurableReceipt(ctx, extra, draftID, operationID) {
		return nil, nil
	}
	return driftRes, nil
}

func (dt *draftToolSet) hasDurableReceipt(
	ctx context.Context,
	extra *mcp.RequestExtra,
	draftID, operationID string,
) bool {
	path := "/api/v1/drafts/" + url.PathEscape(draftID) + "/receipts/" + url.PathEscape(operationID)
	status, _, err := dt.api.invoke(ctx, extra, http.MethodGet, path, nil, nil)
	return err == nil && status == http.StatusOK
}

func checkFocusTargetDrift(
	snap FocusSnapshot,
	current draftRESTGetPayload,
) (*mcp.CallToolResult, error) {
	outline := current.Outline
	if len(outline) == 0 && current.ContentMarkdown != "" {
		outline = collab.ExtractPrimitiveOutline(current.ContentMarkdown)
	}
	var matched *collab.PrimitiveOutlineEntry
	matchCount := 0
	for i := range outline {
		entry := &outline[i]
		if entry.Kind == snap.Target.Kind && entry.ID == snap.Target.ID {
			matchCount++
			matched = entry
		}
	}
	if matchCount != 1 || matched == nil {
		res, _, err := focusErrorToolResult(ErrCodeFocusTargetDrifted, "focus_ref target was removed, duplicated, or moved into a code fence", map[string]any{
			"focus_ref": snap.FocusRef,
			"target":    snap.Target,
		})
		return res, err
	}
	if matched.Fingerprint != snap.Target.Fingerprint {
		res, _, err := focusErrorToolResult(ErrCodeFocusTargetDrifted, "focus_ref target fingerprint no longer matches authoritative draft", map[string]any{
			"focus_ref":            snap.FocusRef,
			"target":               snap.Target,
			"expected_fingerprint": snap.Target.Fingerprint,
			"current_fingerprint":  matched.Fingerprint,
		})
		return res, err
	}
	return nil, nil
}

func bindOpsToFocusTarget(
	snap FocusSnapshot,
	ops []collab.PatchOperation,
) (*mcp.CallToolResult, error) {
	if len(ops) == 0 {
		res, _, err := focusErrorToolResult(ErrCodeFocusTargetDrifted, "focused patch requires at least one bound primitive operation", map[string]any{
			"focus_ref": snap.FocusRef,
		})
		return res, err
	}
	frozenFP := strings.TrimSpace(snap.Target.Fingerprint)
	for i := range ops {
		op := &ops[i]
		if op.Op != collab.PatchOpReplacePrimitive && op.Op != collab.PatchOpDeletePrimitive {
			res, _, err := focusErrorToolResult(ErrCodeFocusTargetDrifted, "focused patch only allows bound replace_primitive or delete_primitive operations", map[string]any{
				"focus_ref": snap.FocusRef,
				"op":        op.Op,
			})
			return res, err
		}
		if op.Target == nil {
			op.Target = &collab.PrimitiveTarget{
				Kind: snap.Target.Kind,
				ID:   snap.Target.ID,
			}
		} else if op.Target.Kind != snap.Target.Kind || op.Target.ID != snap.Target.ID {
			res, _, err := focusErrorToolResult(ErrCodeFocusTargetDrifted, "patch target does not match frozen focus_ref target", map[string]any{
				"focus_ref":    snap.FocusRef,
				"focus_target": snap.Target,
				"patch_target": op.Target,
			})
			return res, err
		}
		if existingFP := strings.TrimSpace(op.ExpectedFingerprint); existingFP == "" {
			op.ExpectedFingerprint = frozenFP
		} else if existingFP != frozenFP {
			res, _, err := focusErrorToolResult(ErrCodeFocusTargetDrifted, "patch expected_fingerprint does not match frozen focus_ref fingerprint", map[string]any{
				"focus_ref":            snap.FocusRef,
				"expected_fingerprint": existingFP,
				"frozen_fingerprint":   frozenFP,
			})
			return res, err
		}
	}
	return nil, nil
}

func (dt *draftToolSet) handleDraftPut(
	ctx context.Context,
	req *mcp.CallToolRequest,
	in draftPutInput,
) (*mcp.CallToolResult, any, error) {
	draftID := strings.TrimSpace(in.DraftID)
	entityID := strings.TrimSpace(in.EntityID)
	if draftID == "" && entityID == "" {
		return nil, nil, errors.New("draft_id or entity_id is required")
	}
	path := "/api/v1/drafts"
	q := make(url.Values)
	if draftID != "" {
		path = "/api/v1/drafts/" + url.PathEscape(draftID)
	} else {
		q.Set("entity_id", entityID)
	}
	body := map[string]any{
		"content_markdown": in.ContentMarkdown,
	}
	if in.ExpectedRev != nil {
		body["expected_rev"] = *in.ExpectedRev
	}
	if in.Summary != "" {
		body["summary"] = in.Summary
	}
	if opID := strings.TrimSpace(in.OperationID); opID != "" {
		body["operation_id"] = opID
	}
	return dt.api.callTool(ctx, req.Extra, http.MethodPut, path, q, body)
}

func (dt *draftToolSet) handleWikiPublishDraft(
	ctx context.Context,
	req *mcp.CallToolRequest,
	in wikiPublishDraftInput,
) (*mcp.CallToolResult, any, error) {
	entityID := strings.TrimSpace(in.EntityID)
	draftID := strings.TrimSpace(in.DraftID)
	if entityID == "" || draftID == "" {
		return nil, nil, errors.New("entity_id and draft_id are required")
	}
	body := map[string]any{
		"draft_id":                  draftID,
		"expected_draft_rev":        in.ExpectedDraftRev,
		"expected_document_version": in.ExpectedDocumentVersion,
	}
	if in.Summary != "" {
		body["summary"] = in.Summary
	}
	if len(in.RetractLinks) > 0 {
		body["retract_links"] = in.RetractLinks
	}
	path := "/api/v1/wiki/" + url.PathEscape(entityID) + "/publish-draft"
	return dt.api.callTool(ctx, req.Extra, http.MethodPost, path, nil, body)
}

func (dt *draftToolSet) listVisibleDrafts(
	ctx context.Context,
	extra *mcp.RequestExtra,
	headers http.Header,
) ([]draftListEntry, int, []byte, error) {
	status, raw, err := dt.api.invoke(ctx, extra, http.MethodGet, "/api/v1/drafts", nil, nil)
	if err != nil {
		return nil, 0, nil, err
	}
	if status >= http.StatusBadRequest {
		return nil, status, raw, nil
	}
	var payload draftRESTListPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, 0, nil, fmt.Errorf("mcpserver: decode draft list: %w", err)
	}
	entries := make([]draftListEntry, 0, len(payload.Drafts))
	for _, draft := range payload.Drafts {
		var awareness HumanAwarenessSummary
		if dt.awareness != nil {
			if summary, aErr := dt.awareness.DraftAwareness(ctx, headers, draft.DraftID); aErr == nil {
				awareness = summary
			}
		}
		entries = append(entries, draftListEntry{
			UserDraft:      draft,
			CanonicalURI:   formatDraftCanonicalURI(dt.workspaceID, draft.DraftID),
			HumanAwareness: awareness,
		})
	}
	sortDraftListEntries(entries)
	return entries, status, nil, nil
}

func (dt *draftToolSet) getEnrichedDraft(
	ctx context.Context,
	extra *mcp.RequestExtra,
	headers http.Header,
	draftID, entityID string,
) (map[string]any, int, []byte, error) {
	path := "/api/v1/drafts"
	q := make(url.Values)
	if draftID != "" {
		path = "/api/v1/drafts/" + url.PathEscape(draftID)
	} else {
		q.Set("entity_id", entityID)
	}
	status, raw, err := dt.api.invoke(ctx, extra, http.MethodGet, path, q, nil)
	if err != nil {
		return nil, 0, nil, err
	}
	if status >= http.StatusBadRequest {
		return nil, status, raw, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, 0, nil, fmt.Errorf("mcpserver: decode draft get response: %w", err)
	}
	resolvedID, _ := doc["draft_id"].(string)
	if resolvedID == "" {
		resolvedID = draftID
	}
	doc["canonical_uri"] = formatDraftCanonicalURI(dt.workspaceID, resolvedID)
	snapshots := []FocusSnapshot{}
	var awareness HumanAwarenessSummary
	if dt.awareness != nil && resolvedID != "" {
		if issued, aErr := dt.awareness.IssueFocusSnapshots(ctx, headers, resolvedID); aErr == nil && issued != nil {
			snapshots = issued
		}
		if summary, aErr := dt.awareness.DraftAwareness(ctx, headers, resolvedID); aErr == nil {
			awareness = summary
		}
	}
	doc["human_awareness"] = awareness
	doc["focus_refs"] = snapshots
	if len(snapshots) > 0 {
		primary := snapshots[0]
		doc["focus_ref"] = primary
	}
	return doc, status, nil, nil
}

func sortDraftListEntries(entries []draftListEntry) {
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].HumanAwareness.Online != entries[j].HumanAwareness.Online {
			return entries[i].HumanAwareness.Online
		}
		if entries[i].HumanAwareness.Online {
			ti := entries[i].HumanAwareness.UpdatedAt
			tj := entries[j].HumanAwareness.UpdatedAt
			if ti != nil && tj != nil && !ti.Equal(*tj) {
				return ti.After(*tj)
			}
		}
		if !entries[i].UpdatedAt.Equal(entries[j].UpdatedAt) {
			return entries[i].UpdatedAt.After(entries[j].UpdatedAt)
		}
		return entries[i].DraftID < entries[j].DraftID
	})
}

func isDriftConflictResponse(raw []byte) bool {
	var env restErrorEnvelope
	if json.Unmarshal(raw, &env) != nil {
		return false
	}
	switch env.Code {
	case "TARGET_TOUCHED", "SCOPE_CHANGED", "TARGET_NOT_FOUND",
		"AMBIGUOUS_PRIMITIVE_TARGET", "FINGERPRINT_MISMATCH",
		"TARGET_MODIFIED", "TARGET_DUPLICATED", "TARGET_FENCED",
		"PRIMITIVE_FINGERPRINT_MISMATCH":
		return true
	default:
		return false
	}
}

func focusErrorToolResult(code, message string, details map[string]any) (*mcp.CallToolResult, any, error) {
	payload := map[string]any{
		"status":  http.StatusConflict,
		"code":    code,
		"message": message,
	}
	if len(details) > 0 {
		payload["details"] = details
	}
	return jsonToolResult(payload, true)
}

func rawErrorToolResult(status int, raw []byte) *mcp.CallToolResult {
	text := strings.TrimSpace(string(raw))
	if text == "" {
		text = fmt.Sprintf(`{"status":%d}`, status)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
		IsError: true,
	}
}

func jsonToolResult(payload any, isError bool) (*mcp.CallToolResult, any, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, fmt.Errorf("mcpserver: encode tool response: %w", err)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(encoded)}},
		IsError: isError,
	}, nil, nil
}

func callerHeaders(ctx context.Context, extra *mcp.RequestExtra) http.Header {
	if h := extraHeaders(extra); len(h) > 0 {
		return h
	}
	return requestAuthHeadersFromContext(ctx)
}

func resolveWorkspaceID(wsID domain.WorkspaceID) domain.WorkspaceID {
	if wsID != "" && wsID.Validate() == nil {
		return wsID
	}
	return DefaultWorkspaceID
}

func formatDraftCanonicalURI(wsID domain.WorkspaceID, draftID string) string {
	wsID = resolveWorkspaceID(wsID)
	uri, err := domain.FormatCanonicalURI(domain.CanonicalRef{
		WorkspaceID: wsID,
		Kind:        domain.ResourceKindDrafts,
		DraftID:     draftID,
	})
	if err != nil {
		return fmt.Sprintf("erya://%s/drafts/%s", wsID, url.PathEscape(draftID))
	}
	return uri
}

func formatActiveDraftsCanonicalURI(wsID domain.WorkspaceID) string {
	wsID = resolveWorkspaceID(wsID)
	uri, err := domain.FormatCanonicalURI(domain.CanonicalRef{
		WorkspaceID: wsID,
		Kind:        domain.ResourceKindActiveDraft,
	})
	if err != nil {
		return fmt.Sprintf("erya://%s/drafts/active", wsID)
	}
	return uri
}
