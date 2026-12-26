package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/mcpserver"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	// DefaultAwarenessTTL is the default in-memory expiration window for
	// transient browser awareness sessions and issued focus_ref snapshots.
	DefaultAwarenessTTL = 30 * time.Second

	// ErrCodeFocusRefStale indicates an expired, unknown, or disconnected focus_ref.
	ErrCodeFocusRefStale = "FOCUS_REF_STALE"
	// ErrCodeFocusTargetDrifted indicates the frozen focus_ref target changed or disappeared.
	ErrCodeFocusTargetDrifted = "FOCUS_TARGET_DRIFTED"
	// ErrCodeFocusUnsyncedLocalInput indicates the focus_ref covers unsynced local edits.
	ErrCodeFocusUnsyncedLocalInput = "FOCUS_UNSYNCED_LOCAL_INPUT"

	// FocusReasonUnsyncedLocalInput explains why a focus_ref is marked non-editable.
	FocusReasonUnsyncedLocalInput = "UNSYNCED_LOCAL_INPUT"
	// FocusReasonUnboundTarget explains why a focus_ref without a frozen target fingerprint is non-editable.
	FocusReasonUnboundTarget = "UNBOUND_TARGET"

	maxStoredFocusSnapshots = 4096
)

var (
	// ErrFocusRefStale is returned when a focus_ref is unknown, expired, or its
	// originating editor_session_id is no longer active.
	ErrFocusRefStale = errors.New("server: focus_ref is stale or expired")
	// ErrInvalidAwarenessUpdate is returned for malformed WS awareness_update payloads.
	ErrInvalidAwarenessUpdate = errors.New("server: invalid awareness_update payload")
)

// UTF16Range represents a half-open [From, To) UTF-16 code-unit selection range.
type UTF16Range struct {
	From int `json:"from"`
	To   int `json:"to"`
}

// FocusTarget identifies the primitive currently focused in a browser editor tab.
type FocusTarget struct {
	Kind        collab.PrimitiveKind `json:"kind"`
	ID          string               `json:"id"`
	Fingerprint string               `json:"fingerprint,omitempty"`
}

// AwarenessUpdate is the transient client-to-server WebSocket payload emitted by
// an active browser editor tab over /api/v1/ws.
type AwarenessUpdate struct {
	Type                  string       `json:"type,omitempty"`
	Kind                  string       `json:"kind,omitempty"`
	EditorSessionID       string       `json:"editor_session_id"`
	DraftID               string       `json:"draft_id"`
	DraftRev              uint64       `json:"draft_rev"`
	CursorUTF16           int          `json:"cursor_utf16"`
	SelectionUTF16        *UTF16Range  `json:"selection_utf16,omitempty"`
	FocusedTarget         *FocusTarget `json:"focused_target,omitempty"`
	HasUnsyncedLocalEdits bool         `json:"has_unsynced_local_edits"`
	Online                *bool        `json:"online,omitempty"`
}

// FocusSnapshot is an immutable focus_ref snapshot issued to MCP callers.
// Subsequent awareness updates on the same editor_session_id never mutate it.
type FocusSnapshot struct {
	FocusRef              string       `json:"focus_ref"`
	OwnerUserID           string       `json:"owner_user_id,omitempty"`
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

	sessionGeneration uint64
}

// HumanAwarenessSummary summarizes live browser presence for a single draft.
type HumanAwarenessSummary struct {
	Online                bool         `json:"online"`
	SessionCount          int          `json:"session_count"`
	EditorSessionIDs      []string     `json:"editor_session_ids,omitempty"`
	LatestDraftRev        uint64       `json:"latest_draft_rev,omitempty"`
	FocusedTarget         *FocusTarget `json:"focused_target,omitempty"`
	HasUnsyncedLocalEdits bool         `json:"has_unsynced_local_edits,omitempty"`
	UpdatedAt             *time.Time   `json:"updated_at,omitempty"`
}

type awarenessSessionKey struct {
	ownerUserID     string
	editorSessionID string
}

type awarenessSession struct {
	ownerUserID           string
	editorSessionID       string
	generation            uint64
	draftID               string
	draftRev              uint64
	cursorUTF16           int
	selectionUTF16        *UTF16Range
	focusedTarget         *FocusTarget
	hasUnsyncedLocalEdits bool
	updatedAt             time.Time
	expiresAt             time.Time
}

// AwarenessHub maintains pure in-memory, TTL-bounded multi-tab editor awareness
// and immutable focus_ref snapshots. It is never persisted to SQLite or L2
// EventJournalActor.
type AwarenessHub struct {
	mu            sync.RWMutex
	ttl           time.Duration
	nowFn         func() time.Time
	seq           atomic.Uint64
	genSeq        atomic.Uint64
	sessions      map[awarenessSessionKey]awarenessSession
	snapshots     map[string]FocusSnapshot
	snapshotOrder []string
}

// NewAwarenessHub constructs a pure in-memory AwarenessHub with bounded TTL.
func NewAwarenessHub(ttl time.Duration, nowFn func() time.Time) *AwarenessHub {
	if ttl <= 0 {
		ttl = DefaultAwarenessTTL
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &AwarenessHub{
		ttl:       ttl,
		nowFn:     nowFn,
		sessions:  make(map[awarenessSessionKey]awarenessSession),
		snapshots: make(map[string]FocusSnapshot),
	}
}

// Update records or clears a transient multi-tab awareness update for ownerUserID.
// Previously issued focus_ref snapshots remain immutable.
func (h *AwarenessHub) Update(ownerUserID string, upd AwarenessUpdate) error {
	_, err := h.updateSession(ownerUserID, upd, 0, false)
	return err
}

// UpdateOwned records or clears an awareness update owned by a specific transport
// connection generation. When ownedGen is 0 (first frame from a connection), a new
// monotonic session generation is allocated even if an older connection still holds
// the same editor_session_id, preventing pre-reconnect refs from resurrecting and
// preventing old connection cleanup from removing its replacement.
func (h *AwarenessHub) UpdateOwned(ownerUserID string, upd AwarenessUpdate, ownedGen uint64) (uint64, error) {
	return h.updateSession(ownerUserID, upd, ownedGen, true)
}

func (h *AwarenessHub) updateSession(
	ownerUserID string,
	upd AwarenessUpdate,
	ownedGen uint64,
	allocateNewIfZero bool,
) (uint64, error) {
	if h == nil {
		return 0, nil
	}
	ownerUserID = strings.TrimSpace(ownerUserID)
	sessionID := strings.TrimSpace(upd.EditorSessionID)
	if ownerUserID == "" || sessionID == "" {
		return 0, fmt.Errorf("%w: owner_user_id and editor_session_id are required", ErrInvalidAwarenessUpdate)
	}
	if upd.Online != nil && !*upd.Online {
		h.RemoveSessionGeneration(ownerUserID, sessionID, ownedGen)
		return 0, nil
	}
	draftID := strings.TrimSpace(upd.DraftID)
	if draftID == "" {
		return 0, fmt.Errorf("%w: draft_id is required when online", ErrInvalidAwarenessUpdate)
	}
	if upd.CursorUTF16 < 0 {
		return 0, fmt.Errorf("%w: cursor_utf16 must be non-negative", ErrInvalidAwarenessUpdate)
	}
	if upd.SelectionUTF16 != nil && (upd.SelectionUTF16.From < 0 || upd.SelectionUTF16.To < upd.SelectionUTF16.From) {
		return 0, fmt.Errorf("%w: selection_utf16 must satisfy 0 <= from <= to", ErrInvalidAwarenessUpdate)
	}
	now := h.nowFn().UTC()
	key := awarenessSessionKey{ownerUserID: ownerUserID, editorSessionID: sessionID}
	h.mu.Lock()
	h.purgeExpiredLocked(now)
	prev, exists := h.sessions[key]
	var gen uint64
	switch {
	case ownedGen != 0 && exists && prev.generation == ownedGen:
		gen = ownedGen
	case !allocateNewIfZero && exists:
		gen = prev.generation
	default:
		gen = h.genSeq.Add(1)
	}
	h.sessions[key] = awarenessSession{
		ownerUserID:           ownerUserID,
		editorSessionID:       sessionID,
		generation:            gen,
		draftID:               draftID,
		draftRev:              upd.DraftRev,
		cursorUTF16:           upd.CursorUTF16,
		selectionUTF16:        cloneUTF16Range(upd.SelectionUTF16),
		focusedTarget:         cloneFocusTarget(upd.FocusedTarget),
		hasUnsyncedLocalEdits: upd.HasUnsyncedLocalEdits,
		updatedAt:             now,
		expiresAt:             now.Add(h.ttl),
	}
	h.mu.Unlock()
	return gen, nil
}

// RemoveSession removes an editor tab session unconditionally.
// Existing focus_ref snapshots tied to that session stay permanently stale even
// if a later connection reconnects with the same editor_session_id.
func (h *AwarenessHub) RemoveSession(ownerUserID, editorSessionID string) {
	h.RemoveSessionGeneration(ownerUserID, editorSessionID, 0)
}

// RemoveSessionGeneration removes an editor tab session only when expectedGen is
// zero or matches the currently active session generation, preventing a closing
// connection from evicting a newer replacement connection.
func (h *AwarenessHub) RemoveSessionGeneration(ownerUserID, editorSessionID string, expectedGen uint64) {
	if h == nil {
		return
	}
	ownerUserID = strings.TrimSpace(ownerUserID)
	editorSessionID = strings.TrimSpace(editorSessionID)
	if ownerUserID == "" || editorSessionID == "" {
		return
	}
	key := awarenessSessionKey{ownerUserID: ownerUserID, editorSessionID: editorSessionID}
	h.mu.Lock()
	if expectedGen == 0 {
		delete(h.sessions, key)
	} else if cur, ok := h.sessions[key]; ok && cur.generation == expectedGen {
		delete(h.sessions, key)
	}
	h.mu.Unlock()
}

// DraftAwareness returns the live presence summary for a single draft.
func (h *AwarenessHub) DraftAwareness(ownerUserID, draftID string) HumanAwarenessSummary {
	if h == nil {
		return HumanAwarenessSummary{}
	}
	ownerUserID = strings.TrimSpace(ownerUserID)
	draftID = strings.TrimSpace(draftID)
	if ownerUserID == "" || draftID == "" {
		return HumanAwarenessSummary{}
	}
	now := h.nowFn().UTC()
	h.mu.RLock()
	matched := h.matchingSessionsLocked(ownerUserID, draftID, now)
	h.mu.RUnlock()
	if len(matched) == 0 {
		return HumanAwarenessSummary{}
	}
	sortAwarenessSessions(matched)
	ids := make([]string, 0, len(matched))
	var anyUnsynced bool
	for _, s := range matched {
		ids = append(ids, s.editorSessionID)
		if s.hasUnsyncedLocalEdits {
			anyUnsynced = true
		}
	}
	latest := matched[0]
	ts := latest.updatedAt
	return HumanAwarenessSummary{
		Online:                true,
		SessionCount:          len(matched),
		EditorSessionIDs:      ids,
		LatestDraftRev:        latest.draftRev,
		FocusedTarget:         cloneFocusTarget(latest.focusedTarget),
		HasUnsyncedLocalEdits: anyUnsynced,
		UpdatedAt:             &ts,
	}
}

// IssueFocusSnapshots creates and stores immutable focus_ref snapshots for all
// currently active browser sessions editing draftID on behalf of ownerUserID.
func (h *AwarenessHub) IssueFocusSnapshots(ownerUserID, draftID string) []FocusSnapshot {
	if h == nil {
		return []FocusSnapshot{}
	}
	ownerUserID = strings.TrimSpace(ownerUserID)
	draftID = strings.TrimSpace(draftID)
	if ownerUserID == "" || draftID == "" {
		return []FocusSnapshot{}
	}
	now := h.nowFn().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.purgeExpiredLocked(now)
	matched := h.matchingSessionsLocked(ownerUserID, draftID, now)
	if len(matched) == 0 {
		return []FocusSnapshot{}
	}
	sortAwarenessSessions(matched)
	out := make([]FocusSnapshot, 0, len(matched))
	for _, sess := range matched {
		snap := h.newSnapshotLocked(sess, now)
		h.storeSnapshotLocked(snap)
		out = append(out, cloneFocusSnapshot(snap))
	}
	return out
}

// ResolveFocusRef looks up an immutable focus_ref snapshot and verifies that
// both the snapshot and its originating editor_session_id are still active.
func (h *AwarenessHub) ResolveFocusRef(ownerUserID, focusRef string) (FocusSnapshot, error) {
	if h == nil {
		return FocusSnapshot{}, ErrFocusRefStale
	}
	ownerUserID = strings.TrimSpace(ownerUserID)
	focusRef = strings.TrimSpace(focusRef)
	if ownerUserID == "" || focusRef == "" {
		return FocusSnapshot{}, ErrFocusRefStale
	}
	now := h.nowFn().UTC()
	h.mu.RLock()
	defer h.mu.RUnlock()
	snap, ok := h.snapshots[focusRef]
	if !ok || snap.OwnerUserID != ownerUserID || !now.Before(snap.ExpiresAt) {
		return FocusSnapshot{}, ErrFocusRefStale
	}
	sess, active := h.sessions[awarenessSessionKey{
		ownerUserID:     snap.OwnerUserID,
		editorSessionID: snap.EditorSessionID,
	}]
	if !active || !now.Before(sess.expiresAt) || sess.generation != snap.sessionGeneration {
		return FocusSnapshot{}, ErrFocusRefStale
	}
	return cloneFocusSnapshot(snap), nil
}

func (h *AwarenessHub) matchingSessionsLocked(ownerUserID, draftID string, now time.Time) []awarenessSession {
	var matched []awarenessSession
	for _, sess := range h.sessions {
		if sess.ownerUserID == ownerUserID && sess.draftID == draftID && now.Before(sess.expiresAt) {
			matched = append(matched, sess)
		}
	}
	return matched
}

func (h *AwarenessHub) newSnapshotLocked(sess awarenessSession, now time.Time) FocusSnapshot {
	editable := true
	reason := ""
	switch {
	case sess.hasUnsyncedLocalEdits:
		editable = false
		reason = FocusReasonUnsyncedLocalInput
	case sess.focusedTarget == nil || strings.TrimSpace(sess.focusedTarget.Fingerprint) == "":
		editable = false
		reason = FocusReasonUnboundTarget
	}
	return FocusSnapshot{
		FocusRef:              h.nextFocusRefID(),
		OwnerUserID:           sess.ownerUserID,
		EditorSessionID:       sess.editorSessionID,
		DraftID:               sess.draftID,
		DraftRev:              sess.draftRev,
		CursorUTF16:           sess.cursorUTF16,
		SelectionUTF16:        cloneUTF16Range(sess.selectionUTF16),
		Target:                cloneFocusTarget(sess.focusedTarget),
		HasUnsyncedLocalEdits: sess.hasUnsyncedLocalEdits,
		Editable:              editable,
		Reason:                reason,
		IssuedAt:              now,
		ExpiresAt:             now.Add(h.ttl),
		sessionGeneration:     sess.generation,
	}
}

func (h *AwarenessHub) storeSnapshotLocked(snap FocusSnapshot) {
	h.snapshots[snap.FocusRef] = snap
	h.snapshotOrder = append(h.snapshotOrder, snap.FocusRef)
	for len(h.snapshotOrder) > maxStoredFocusSnapshots {
		oldest := h.snapshotOrder[0]
		h.snapshotOrder = h.snapshotOrder[1:]
		delete(h.snapshots, oldest)
	}
}

func (h *AwarenessHub) purgeExpiredLocked(now time.Time) {
	for k, sess := range h.sessions {
		if !now.Before(sess.expiresAt) {
			delete(h.sessions, k)
		}
	}
	kept := h.snapshotOrder[:0]
	for _, id := range h.snapshotOrder {
		snap, ok := h.snapshots[id]
		if !ok {
			continue
		}
		if !now.Before(snap.ExpiresAt) {
			delete(h.snapshots, id)
			continue
		}
		kept = append(kept, id)
	}
	h.snapshotOrder = kept
}

func (h *AwarenessHub) nextFocusRefID() string {
	seq := h.seq.Add(1)
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("fref_%d", seq)
	}
	return fmt.Sprintf("fref_%d_%s", seq, hex.EncodeToString(buf[:]))
}

func sortAwarenessSessions(sessions []awarenessSession) {
	sort.Slice(sessions, func(i, j int) bool {
		if !sessions[i].updatedAt.Equal(sessions[j].updatedAt) {
			return sessions[i].updatedAt.After(sessions[j].updatedAt)
		}
		return sessions[i].editorSessionID < sessions[j].editorSessionID
	})
}

func cloneUTF16Range(r *UTF16Range) *UTF16Range {
	if r == nil {
		return nil
	}
	cp := *r
	return &cp
}

func cloneFocusTarget(t *FocusTarget) *FocusTarget {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}

func cloneFocusSnapshot(s FocusSnapshot) FocusSnapshot {
	s.SelectionUTF16 = cloneUTF16Range(s.SelectionUTF16)
	s.Target = cloneFocusTarget(s.Target)
	return s
}

type mcpAwarenessAdapter struct {
	hub         *AwarenessHub
	delegations collab.DelegationStore
	nowFn       func() time.Time
}

func newMCPAwarenessAdapter(
	hub *AwarenessHub,
	delegations collab.DelegationStore,
	nowFn func() time.Time,
) mcpserver.AwarenessProvider {
	if hub == nil {
		return nil
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &mcpAwarenessAdapter{
		hub:         hub,
		delegations: delegations,
		nowFn:       nowFn,
	}
}

func (a *mcpAwarenessAdapter) DraftAwareness(
	ctx context.Context,
	headers http.Header,
	draftID string,
) (mcpserver.HumanAwarenessSummary, error) {
	ownerUserID, ok := a.verifiedOwnerUserID(ctx, headers)
	if !ok {
		return mcpserver.HumanAwarenessSummary{}, nil
	}
	s := a.hub.DraftAwareness(ownerUserID, draftID)
	return toMCPHumanAwarenessSummary(s), nil
}

func (a *mcpAwarenessAdapter) IssueFocusSnapshots(
	ctx context.Context,
	headers http.Header,
	draftID string,
) ([]mcpserver.FocusSnapshot, error) {
	ownerUserID, ok := a.verifiedOwnerUserID(ctx, headers)
	if !ok {
		return []mcpserver.FocusSnapshot{}, nil
	}
	snaps := a.hub.IssueFocusSnapshots(ownerUserID, draftID)
	out := make([]mcpserver.FocusSnapshot, 0, len(snaps))
	for _, snap := range snaps {
		out = append(out, toMCPFocusSnapshot(snap))
	}
	return out, nil
}

func (a *mcpAwarenessAdapter) ResolveFocusRef(
	ctx context.Context,
	headers http.Header,
	focusRef string,
) (mcpserver.FocusSnapshot, error) {
	ownerUserID, ok := a.verifiedOwnerUserID(ctx, headers)
	if !ok {
		return mcpserver.FocusSnapshot{}, mcpserver.ErrFocusRefStale
	}
	snap, err := a.hub.ResolveFocusRef(ownerUserID, focusRef)
	if err != nil {
		return mcpserver.FocusSnapshot{}, mcpserver.ErrFocusRefStale
	}
	return toMCPFocusSnapshot(snap), nil
}

func (a *mcpAwarenessAdapter) verifiedOwnerUserID(ctx context.Context, headers http.Header) (string, bool) {
	authCtx, ok := resolveMCPDraftAuthContext(ctx, a.delegations, headers, a.nowFn().UTC())
	if !ok || authCtx.OwnerUserID == "" {
		return "", false
	}
	return authCtx.OwnerUserID, true
}

func resolveMCPDraftAuthContext(
	ctx context.Context,
	delegations collab.DelegationStore,
	headers http.Header,
	now time.Time,
) (AuthContext, bool) {
	if headers == nil {
		return AuthContext{}, false
	}
	principal := principalFromMCPHeaders(headers)
	token := strings.TrimSpace(headers.Get(HeaderDelegationToken))
	if token != "" {
		if delegations == nil {
			return AuthContext{}, false
		}
		if principal.Kind == "" || principal.IdentityID == "" {
			authCtx, status, _, _ := verifyDelegationOnlyToken(ctx, delegations, token, now)
			return authCtx, status == 0
		}
		if err := principal.Validate(); err != nil {
			return AuthContext{}, false
		}
		authCtx, status, _, _ := verifyDelegationHeader(ctx, delegations, principal, token, now)
		return authCtx, status == 0
	}
	if err := principal.Validate(); err != nil {
		return AuthContext{}, false
	}
	if principal.Kind != protocol.PrincipalUser {
		return AuthContext{}, false
	}
	return baselineAuthContext(principal, now), true
}

func newMCPDraftNotificationBridge(
	mcpSrv *mcpserver.Server,
	delegations collab.DelegationStore,
) draftCollabObserver {
	return func(ctx context.Context, cat domain.CatalogState, now time.Time, frame DraftCollabFrame) {
		if mcpSrv == nil || mcpSrv.Subscriptions() == nil || strings.TrimSpace(frame.DraftID) == "" {
			return
		}
		wsID := mcpSrv.WorkspaceID()
		draftURI, err := domain.FormatCanonicalURI(domain.CanonicalRef{
			WorkspaceID: wsID,
			Kind:        domain.ResourceKindDrafts,
			DraftID:     frame.DraftID,
		})
		if err != nil {
			return
		}
		activeURI, err := domain.FormatCanonicalURI(domain.CanonicalRef{
			WorkspaceID: wsID,
			Kind:        domain.ResourceKindActiveDraft,
		})
		if err != nil {
			return
		}
		targetDraft := collab.UserDraft{
			DraftID:     frame.DraftID,
			OwnerUserID: frame.OwnerUserID,
			EntityID:    frame.EntityID,
		}
		allow := func(headers http.Header) bool {
			authCtx, ok := resolveMCPDraftAuthContext(ctx, delegations, headers, now)
			if !ok {
				return false
			}
			return AuthorizeDraftAccess(authCtx, cat, targetDraft, DraftActionRead) == nil
		}
		_ = mcpSrv.Subscriptions().NotifyAuthorizedResourceUpdated(ctx, draftURI, allow)
		_ = mcpSrv.Subscriptions().NotifyAuthorizedResourceUpdated(ctx, activeURI, allow)
	}
}

func toMCPHumanAwarenessSummary(s HumanAwarenessSummary) mcpserver.HumanAwarenessSummary {
	var target *mcpserver.FocusTarget
	if s.FocusedTarget != nil {
		target = &mcpserver.FocusTarget{
			Kind:        s.FocusedTarget.Kind,
			ID:          s.FocusedTarget.ID,
			Fingerprint: s.FocusedTarget.Fingerprint,
		}
	}
	return mcpserver.HumanAwarenessSummary{
		Online:                s.Online,
		SessionCount:          s.SessionCount,
		EditorSessionIDs:      s.EditorSessionIDs,
		LatestDraftRev:        s.LatestDraftRev,
		FocusedTarget:         target,
		HasUnsyncedLocalEdits: s.HasUnsyncedLocalEdits,
		UpdatedAt:             s.UpdatedAt,
	}
}

func toMCPFocusSnapshot(s FocusSnapshot) mcpserver.FocusSnapshot {
	var sel *mcpserver.UTF16Range
	if s.SelectionUTF16 != nil {
		sel = &mcpserver.UTF16Range{From: s.SelectionUTF16.From, To: s.SelectionUTF16.To}
	}
	var target *mcpserver.FocusTarget
	if s.Target != nil {
		target = &mcpserver.FocusTarget{
			Kind:        s.Target.Kind,
			ID:          s.Target.ID,
			Fingerprint: s.Target.Fingerprint,
		}
	}
	return mcpserver.FocusSnapshot{
		FocusRef:              s.FocusRef,
		EditorSessionID:       s.EditorSessionID,
		DraftID:               s.DraftID,
		DraftRev:              s.DraftRev,
		CursorUTF16:           s.CursorUTF16,
		SelectionUTF16:        sel,
		Target:                target,
		HasUnsyncedLocalEdits: s.HasUnsyncedLocalEdits,
		Editable:              s.Editable,
		Reason:                s.Reason,
		IssuedAt:              s.IssuedAt,
		ExpiresAt:             s.ExpiresAt,
	}
}
