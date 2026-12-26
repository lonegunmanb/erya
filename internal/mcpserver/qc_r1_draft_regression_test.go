package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/mcpserver"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type staticFocusProvider struct {
	snapshot mcpserver.FocusSnapshot
}

func (p staticFocusProvider) DraftAwareness(context.Context, http.Header, string) (mcpserver.HumanAwarenessSummary, error) {
	return mcpserver.HumanAwarenessSummary{}, nil
}

func (p staticFocusProvider) IssueFocusSnapshots(context.Context, http.Header, string) ([]mcpserver.FocusSnapshot, error) {
	return []mcpserver.FocusSnapshot{p.snapshot}, nil
}

func (p staticFocusProvider) ResolveFocusRef(context.Context, http.Header, string) (mcpserver.FocusSnapshot, error) {
	return p.snapshot, nil
}

// TestQCR1_001_DraftNotificationRecipientIsolation locks in QC-001:
// Two concurrent subscribers to the same collection URI (erya://ws_iso/drafts/active)
// receive notifications strictly according to individual per-recipient authorization,
// preserving 2026-07-28 subscriptionId metadata, supporting post-registration
// revocation, maintaining legacy 2025-11-25 parity, and leaving formal events intact.
func TestQCR1_001_DraftNotificationRecipientIsolation(t *testing.T) {
	t.Parallel()
	const activeURI = "erya://ws_iso/drafts/active"

	var allowAlice atomic.Bool
	var allowBob atomic.Bool
	allowAlice.Store(true)
	allowBob.Store(false)

	api := newAPISpy(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"drafts":[]}`))
	})
	m, err := mcpserver.New(mcpserver.Options{
		APIHandler:  api,
		WorkspaceID: "ws_iso",
	})
	if err != nil {
		t.Fatalf("mcpserver.New: %v", err)
	}
	t.Cleanup(m.Close)

	ts := httptest.NewServer(m.Handler())
	t.Cleanup(ts.Close)

	// 1. Modern 2026-07-28 subscriptions/listen: two concurrent streams on the same collection URI.
	aliceBridge := startStdioBridge(t, ts.URL, "--identity", "user:alice")
	bobBridge := startStdioBridge(t, ts.URL, "--identity", "user:bob")

	for _, pair := range []struct {
		bridge *stdioHarness
		subID  string
	}{
		{aliceBridge, "sub-alice-2026"},
		{bobBridge, "sub-bob-2026"},
	} {
		pair.bridge.send(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      pair.subID,
			"method":  "subscriptions/listen",
			"params": map[string]any{
				"notifications": map[string]any{"resourceSubscriptions": []string{activeURI}},
				"_meta":         meta20260728(),
			},
		})
		ack := pair.bridge.next(t)
		if ack["method"] != "notifications/subscriptions/acknowledged" || extractSubscriptionID(ack) != pair.subID {
			t.Fatalf("expected ack for %s, got %v", pair.subID, ack)
		}
	}

	// 2. Legacy 2025-11-25 resources/subscribe parity: two concurrent legacy sessions.
	aliceLegacyCh := make(chan string, 4)
	bobLegacyCh := make(chan string, 4)
	connectLegacy := func(identity string, ch chan string) *mcp.ClientSession {
		c := mcp.NewClient(&mcp.Implementation{Name: "legacy-" + identity, Version: "1.0"}, &mcp.ClientOptions{
			ResourceUpdatedHandler: func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) {
				ch <- req.Params.URI
			},
		})
		hc := &http.Client{
			Transport: &headerInjectRoundTripper{
				base: ts.Client().Transport,
				headers: http.Header{
					server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
					server.HeaderIdentityID:    []string{identity},
				},
			},
		}
		sess, cErr := c.Connect(context.Background(), &mcp.StreamableClientTransport{
			Endpoint:   ts.URL + "/mcp",
			HTTPClient: hc,
		}, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
		if cErr != nil {
			t.Fatalf("legacy Connect(%s): %v", identity, cErr)
		}
		t.Cleanup(func() { _ = sess.Close() })
		if sErr := sess.Subscribe(context.Background(), &mcp.SubscribeParams{URI: activeURI}); sErr != nil {
			t.Fatalf("legacy Subscribe(%s): %v", identity, sErr)
		}
		return sess
	}
	_ = connectLegacy("user:alice", aliceLegacyCh)
	_ = connectLegacy("user:bob", bobLegacyCh)

	allowFn := func(hdr http.Header) bool {
		switch hdr.Get(server.HeaderIdentityID) {
		case "user:alice":
			return allowAlice.Load()
		case "user:bob":
			return allowBob.Load()
		default:
			return false
		}
	}

	// Authorize only Alice -> Alice gets tagged 2026-07-28 + legacy delivery; Bob gets NONE.
	if err := m.Subscriptions().NotifyAuthorizedResourceUpdated(context.Background(), activeURI, allowFn); err != nil {
		t.Fatalf("NotifyAuthorizedResourceUpdated(1): %v", err)
	}
	aliceNote := aliceBridge.next(t)
	if aliceNote["method"] != "notifications/resources/updated" {
		t.Fatalf("expected resource updated for alice, got %v", aliceNote)
	}
	if gotID := extractSubscriptionID(aliceNote); gotID != "sub-alice-2026" {
		t.Fatalf("expected subscriptionId sub-alice-2026, got %q (%v)", gotID, aliceNote)
	}
	if params, _ := aliceNote["params"].(map[string]any); params != nil {
		if meta, _ := params["_meta"].(map[string]any); meta != nil {
			if _, leaked := meta["_erya_internal_delivery_id"]; leaked {
				t.Fatalf("internal delivery meta key leaked onto wire: %v", meta)
			}
		}
	}
	select {
	case u := <-aliceLegacyCh:
		if u != activeURI {
			t.Fatalf("legacy alice got %q, want %q", u, activeURI)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for legacy alice notification")
	}

	// Revoke Alice and authorize Bob -> Bob gets the next update, Alice gets NONE (proving both Bob's prior silence and Alice's revocation!).
	allowAlice.Store(false)
	allowBob.Store(true)
	if err := m.Subscriptions().NotifyAuthorizedResourceUpdated(context.Background(), activeURI, allowFn); err != nil {
		t.Fatalf("NotifyAuthorizedResourceUpdated(2): %v", err)
	}
	bobNote := bobBridge.next(t)
	if bobNote["method"] != "notifications/resources/updated" || extractSubscriptionID(bobNote) != "sub-bob-2026" {
		t.Fatalf("expected tagged update for bob, got %v", bobNote)
	}
	select {
	case u := <-bobLegacyCh:
		if u != activeURI {
			t.Fatalf("legacy bob got %q, want %q", u, activeURI)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for legacy bob notification")
	}

	// Verify no extra buffered notification arrived for Bob from #1 or for Alice from #2.
	select {
	case extra := <-aliceBridge.lines:
		t.Fatalf("revoked alice unexpectedly received notification: %v", extra)
	default:
	}
	select {
	case extra := <-aliceLegacyCh:
		t.Fatalf("revoked legacy alice unexpectedly received notification: %v", extra)
	default:
	}
	select {
	case extra := <-bobBridge.lines:
		t.Fatalf("bob received more than one notification (leaked #1): %v", extra)
	default:
	}
	select {
	case extra := <-bobLegacyCh:
		t.Fatalf("legacy bob received more than one notification (leaked #1): %v", extra)
	default:
	}
}

// TestQCR1_002_FocusSessionGenerationAndReplacementCleanup locks in QC-002:
// Disconnecting and reconnecting with the same editor_session_id inside TTL
// keeps old refs permanently stale while new refs resolve; registering a
// replacement before old cleanup keeps the replacement online.
func TestQCR1_002_FocusSessionGenerationAndReplacementCleanup(t *testing.T) {
	t.Parallel()

	t.Run("unit_generation_isolation_and_conditional_cleanup", func(t *testing.T) {
		t.Parallel()
		now := time.Unix(1000, 0).UTC()
		h := server.NewAwarenessHub(30*time.Second, func() time.Time { return now })
		fp := collab.PrimitiveFingerprint("[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent|Complete Viewing]]")
		u := server.AwarenessUpdate{
			EditorSessionID: "tab_01",
			DraftID:         "drf_1",
			DraftRev:        1,
			FocusedTarget:   &server.FocusTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing", Fingerprint: fp},
		}

		gen1, err := h.UpdateOwned("user:alice", u, 0)
		if err != nil || gen1 == 0 {
			t.Fatalf("UpdateOwned(gen1): gen=%d err=%v", gen1, err)
		}
		now = now.Add(5 * time.Second)
		ref1 := h.IssueFocusSnapshots("user:alice", "drf_1")[0].FocusRef

		// Disconnect and reconnect with the same editor_session_id inside TTL.
		h.RemoveSessionGeneration("user:alice", "tab_01", gen1)
		if _, err := h.ResolveFocusRef("user:alice", ref1); err == nil {
			t.Fatal("disconnected ref1 still active")
		}
		gen2, err := h.UpdateOwned("user:alice", u, 0)
		if err != nil || gen2 == gen1 {
			t.Fatalf("UpdateOwned(gen2): gen2=%d gen1=%d err=%v", gen2, gen1, err)
		}
		if _, err := h.ResolveFocusRef("user:alice", ref1); err == nil {
			t.Fatal("reconnected tab resurrected old ref1")
		}
		ref2 := h.IssueFocusSnapshots("user:alice", "drf_1")[0].FocusRef
		if _, err := h.ResolveFocusRef("user:alice", ref2); err != nil {
			t.Fatalf("new ref2 should resolve: %v", err)
		}

		// Register replacement gen3 BEFORE old gen2 cleanup -> gen3 stays online!
		gen3, err := h.UpdateOwned("user:alice", u, 0)
		if err != nil || gen3 <= gen2 {
			t.Fatalf("UpdateOwned(gen3): gen3=%d gen2=%d err=%v", gen3, gen2, err)
		}
		h.RemoveSessionGeneration("user:alice", "tab_01", gen2)
		if summary := h.DraftAwareness("user:alice", "drf_1"); !summary.Online {
			t.Fatalf("old cleanup evicted replacement session gen3: %+v", summary)
		}
		if _, err := h.ResolveFocusRef("user:alice", ref2); err == nil {
			t.Fatal("superseded ref2 should be stale after replacement gen3")
		}
		ref3 := h.IssueFocusSnapshots("user:alice", "drf_1")[0].FocusRef
		if _, err := h.ResolveFocusRef("user:alice", ref3); err != nil {
			t.Fatalf("replacement ref3 should resolve: %v", err)
		}
	})

	t.Run("overlapping_ws_replacement_survives_old_close", func(t *testing.T) {
		t.Parallel()
		f := newDraftTestFixture(t, "ws_qc002")
		d := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
		human := http.Header{server.HeaderPrincipalKind: {"USER"}, server.HeaderIdentityID: {"user:alice"}}

		ws1 := f.dialAwarenessWS(t, human, "channel=drafts&draft_id="+d.DraftID)
		sendAwarenessUpdateAndWaitAck(t, ws1, map[string]any{
			"type":              "awareness_update",
			"editor_session_id": "tab_ws",
			"draft_id":          d.DraftID,
			"draft_rev":         d.DraftRev,
			"focused_target":    map[string]any{"kind": "transition", "id": "complete_viewing"},
		})
		oldRef := f.srv.AwarenessHub().IssueFocusSnapshots("user:alice", d.DraftID)[0].FocusRef

		// Replacement WS connects and registers tab_ws BEFORE ws1 closes.
		ws2 := f.dialAwarenessWS(t, human, "channel=drafts&draft_id="+d.DraftID)
		sendAwarenessUpdateAndWaitAck(t, ws2, map[string]any{
			"type":              "awareness_update",
			"editor_session_id": "tab_ws",
			"draft_id":          d.DraftID,
			"draft_rev":         d.DraftRev,
			"focused_target":    map[string]any{"kind": "transition", "id": "complete_viewing"},
		})
		newRef := f.srv.AwarenessHub().IssueFocusSnapshots("user:alice", d.DraftID)[0].FocusRef

		// Close ws1 and wait for its read loop to finish cleanup.
		_ = ws1.Close(websocket.StatusNormalClosure, "replaced")
		// Send one more acked frame on ws2 to ensure server processed concurrent state cleanly.
		sendAwarenessUpdateAndWaitAck(t, ws2, map[string]any{
			"type":              "awareness_update",
			"editor_session_id": "tab_ws",
			"draft_id":          d.DraftID,
			"draft_rev":         d.DraftRev,
			"cursor_utf16":      125,
			"focused_target":    map[string]any{"kind": "transition", "id": "complete_viewing"},
		})
		if summary := f.srv.AwarenessHub().DraftAwareness("user:alice", d.DraftID); !summary.Online {
			t.Fatalf("replacement ws2 was evicted by old ws1 close: %+v", summary)
		}
		if _, err := f.srv.AwarenessHub().ResolveFocusRef("user:alice", oldRef); err == nil {
			t.Fatal("old ws1 ref should be stale after replacement")
		}
		if _, err := f.srv.AwarenessHub().ResolveFocusRef("user:alice", newRef); err != nil {
			t.Fatalf("new ws2 ref should remain valid: %v", err)
		}
	})
}

// TestQCR1_003_FocusPatchLostAckReplayAndPayloadMismatch locks in QC-003:
// Retrying an identical focused replace after lost ACK returns the original
// committed revision with zero extra deltas, while reusing the operation_id
// with a changed payload is rejected with 409 IDEMPOTENCY_CONFLICT.
func TestQCR1_003_FocusPatchLostAckReplayAndPayloadMismatch(t *testing.T) {
	t.Parallel()
	f := newDraftTestFixture(t, "ws_qc003")
	d := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
	_, token := f.issueDelegation(t, "user:alice", "agent:copilot", d.DraftID, "", []collab.DelegationScope{
		collab.DelegationScopeDraftRead,
		collab.DelegationScopeDraftWrite,
	})
	human := http.Header{server.HeaderPrincipalKind: {"USER"}, server.HeaderIdentityID: {"user:alice"}}
	conn := f.dialAwarenessWS(t, human, "channel=drafts&draft_id="+d.DraftID)
	sendAwarenessUpdateAndWaitAck(t, conn, map[string]any{
		"type":              "awareness_update",
		"editor_session_id": "tab_replay",
		"draft_id":          d.DraftID,
		"draft_rev":         d.DraftRev,
		"focused_target":    map[string]any{"kind": "transition", "id": "complete_viewing"},
	})

	agent := f.connectMCP(t, http.Header{server.HeaderDelegationToken: {token}}, nil)
	got, isErr := callDraftToolJSON(t, agent, "erya_draft_get", map[string]any{"draft_id": d.DraftID})
	if isErr {
		t.Fatalf("erya_draft_get: %v", got)
	}
	focusRef := got["focus_ref"].(map[string]any)["focus_ref"].(string)

	args := map[string]any{
		"draft_id":     d.DraftID,
		"focus_ref":    focusRef,
		"base_rev":     d.DraftRev,
		"operation_id": "op-lost-ack-1",
		"operations": []any{map[string]any{
			"op":           "replace_primitive",
			"new_markdown": "[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent#match:customer|Agent edit]]",
		}},
	}
	first, isErr := callDraftToolJSON(t, agent, "erya_draft_patch", args)
	if isErr {
		t.Fatalf("initial focused patch failed: %v", first)
	}

	// Retry identical request after simulated lost ACK -> returns original rev and idempotent_replay=true.
	replay, isErr := callDraftToolJSON(t, agent, "erya_draft_patch", args)
	if isErr {
		t.Fatalf("identical lost-ACK retry failed: %v", replay)
	}
	if replay["draft_rev"] != first["draft_rev"] || replay["idempotent_replay"] != true {
		t.Fatalf("expected idempotent replay at rev %v, got %v", first["draft_rev"], replay)
	}

	// Verify exactly one delta was recorded (no duplicate mutation).
	status, deltasBody := doDirectREST(t, f.ts.URL, http.MethodGet, fmt.Sprintf("/api/v1/drafts/%s/deltas?after_rev=%d", d.DraftID, d.DraftRev), human, nil)
	if status != http.StatusOK {
		t.Fatalf("list deltas: %d %s", status, deltasBody)
	}
	var deltasResp struct {
		CurrentRev uint64              `json:"current_rev"`
		Deltas     []collab.DraftDelta `json:"deltas"`
	}
	if err := json.Unmarshal([]byte(deltasBody), &deltasResp); err != nil {
		t.Fatalf("decode deltas: %v", err)
	}
	if deltasResp.CurrentRev != d.DraftRev+1 || len(deltasResp.Deltas) != 1 {
		t.Fatalf("expected 1 delta at rev %d, got rev=%d len=%d", d.DraftRev+1, deltasResp.CurrentRev, len(deltasResp.Deltas))
	}

	// Reuse the same operation_id with a changed payload -> rejected with 409 IDEMPOTENCY_CONFLICT.
	changedArgs := map[string]any{
		"draft_id":     d.DraftID,
		"focus_ref":    focusRef,
		"base_rev":     d.DraftRev,
		"operation_id": "op-lost-ack-1",
		"operations": []any{map[string]any{
			"op":           "replace_primitive",
			"new_markdown": "[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent#match:property|Different edit]]",
		}},
	}
	conflict, isErr := callDraftToolJSON(t, agent, "erya_draft_patch", changedArgs)
	if !isErr || conflict["code"] != server.ErrCodeIdempotencyConflict {
		t.Fatalf("expected IDEMPOTENCY_CONFLICT for changed payload, got isErr=%v resp=%v", isErr, conflict)
	}
}

// TestQCR1_004_StaleFrameUnboundFingerprintRejected locks in QC-004:
// A rev-1 awareness frame delivered without a fingerprint after rev 2 is saved
// cannot bind to rev-2 content; focused replacement at rev 2 is rejected and
// the human edit remains intact.
func TestQCR1_004_StaleFrameUnboundFingerprintRejected(t *testing.T) {
	t.Parallel()
	f := newDraftTestFixture(t, "ws_qc004")
	d := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
	_, token := f.issueDelegation(t, "user:alice", "agent:copilot", d.DraftID, "", []collab.DelegationScope{
		collab.DelegationScopeDraftRead,
		collab.DelegationScopeDraftWrite,
	})
	human := http.Header{server.HeaderPrincipalKind: {"USER"}, server.HeaderIdentityID: {"user:alice"}}

	// Human edits transition from rev 1 to rev 2 BEFORE stale rev-1 awareness arrives.
	humanMD := strings.Replace(sampleProcessMarkdown, "|Complete Viewing]]", "|Human rev2 edit]]", 1)
	status, body := doDirectREST(t, f.ts.URL, http.MethodPut, "/api/v1/drafts/"+d.DraftID, human, map[string]any{
		"expected_rev":     d.DraftRev,
		"content_markdown": humanMD,
	})
	if status != http.StatusOK {
		t.Fatalf("human rev2 save: %d %s", status, body)
	}
	rev2 := d.DraftRev + 1

	conn := f.dialAwarenessWS(t, human, "channel=drafts&draft_id="+d.DraftID)
	sendAwarenessUpdateAndWaitAck(t, conn, map[string]any{
		"type":              "awareness_update",
		"editor_session_id": "tab_stale",
		"draft_id":          d.DraftID,
		"draft_rev":         d.DraftRev, // stale rev 1, no fingerprint!
		"focused_target":    map[string]any{"kind": "transition", "id": "complete_viewing"},
	})

	agent := f.connectMCP(t, http.Header{server.HeaderDelegationToken: {token}}, nil)
	got, isErr := callDraftToolJSON(t, agent, "erya_draft_get", map[string]any{"draft_id": d.DraftID})
	if isErr {
		t.Fatalf("erya_draft_get: %v", got)
	}
	fObj := got["focus_ref"].(map[string]any)
	if fObj["editable"] != false {
		t.Fatalf("expected stale unbound focus_ref to have editable=false, got %v", fObj)
	}

	patchResp, isErr := callDraftToolJSON(t, agent, "erya_draft_patch", map[string]any{
		"draft_id":     d.DraftID,
		"focus_ref":    fObj["focus_ref"],
		"base_rev":     rev2,
		"operation_id": "op-stale-unbound",
		"operations": []any{map[string]any{
			"op":           "replace_primitive",
			"new_markdown": "[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent|Agent overwrite]]",
		}},
	})
	if !isErr || patchResp["code"] != mcpserver.ErrCodeFocusTargetDrifted {
		t.Fatalf("expected 409 FOCUS_TARGET_DRIFTED for unbound stale focus_ref, got isErr=%v resp=%v", isErr, patchResp)
	}

	// Verify human rev2 edit remains untouched.
	after, isErr := callDraftToolJSON(t, agent, "erya_draft_get", map[string]any{"draft_id": d.DraftID})
	if isErr {
		t.Fatalf("post-check erya_draft_get: %v", after)
	}
	if uint64(after["draft_rev"].(float64)) != rev2 || !strings.Contains(after["content_markdown"].(string), "|Human rev2 edit]]") {
		t.Fatalf("human rev2 edit was corrupted: rev=%v md=%v", after["draft_rev"], after["content_markdown"])
	}
}

// TestQCR1_005_FocusPatchTargetConsistencyAndHeadlessHunkParity locks in QC-005:
// Unrelated replace_hunk alone or in a mixed replace+hunk batch fails atomically
// in focus mode with unchanged revision, targetless focus_refs are rejected,
// while the exact same replace_hunk succeeds in headless mode.
func TestQCR1_005_FocusPatchTargetConsistencyAndHeadlessHunkParity(t *testing.T) {
	t.Parallel()
	f := newDraftTestFixture(t, "ws_qc005")
	d := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
	_, token := f.issueDelegation(t, "user:alice", "agent:copilot", d.DraftID, "", []collab.DelegationScope{
		collab.DelegationScopeDraftRead,
		collab.DelegationScopeDraftWrite,
	})
	human := http.Header{server.HeaderPrincipalKind: {"USER"}, server.HeaderIdentityID: {"user:alice"}}
	conn := f.dialAwarenessWS(t, human, "channel=drafts&draft_id="+d.DraftID)

	// 1. Targetless focus_ref is non-editable and rejected for focused mutations.
	sendAwarenessUpdateAndWaitAck(t, conn, map[string]any{
		"type":              "awareness_update",
		"editor_session_id": "tab_notarget",
		"draft_id":          d.DraftID,
		"draft_rev":         d.DraftRev,
		"cursor_utf16":      5,
	})
	agent := f.connectMCP(t, http.Header{server.HeaderDelegationToken: {token}}, nil)
	gotNoTarget, _ := callDraftToolJSON(t, agent, "erya_draft_get", map[string]any{"draft_id": d.DraftID})
	noTargetRef := gotNoTarget["focus_ref"].(map[string]any)["focus_ref"].(string)
	noTargetResp, isErr := callDraftToolJSON(t, agent, "erya_draft_patch", map[string]any{
		"draft_id":     d.DraftID,
		"focus_ref":    noTargetRef,
		"base_rev":     d.DraftRev,
		"operation_id": "op-notarget",
		"operations":   []any{map[string]any{"op": "replace_hunk", "old_text": "Intro text for lease workflow.", "new_text": "Changed."}},
	})
	if !isErr || noTargetResp["code"] != mcpserver.ErrCodeFocusTargetDrifted {
		t.Fatalf("expected targetless focus_ref rejected, got isErr=%v resp=%v", isErr, noTargetResp)
	}

	// 2. Select transition:complete_viewing; standalone hunk and mixed replace+hunk both fail atomically.
	sendAwarenessUpdateAndWaitAck(t, conn, map[string]any{
		"type":              "awareness_update",
		"editor_session_id": "tab_notarget",
		"draft_id":          d.DraftID,
		"draft_rev":         d.DraftRev,
		"focused_target":    map[string]any{"kind": "transition", "id": "complete_viewing"},
	})
	got, _ := callDraftToolJSON(t, agent, "erya_draft_get", map[string]any{"draft_id": d.DraftID})
	focusRef := got["focus_ref"].(map[string]any)["focus_ref"].(string)

	hunkOp := map[string]any{
		"op":       "replace_hunk",
		"old_text": "Intro text for lease workflow.",
		"new_text": "Unrelated paragraph edit.",
	}
	replaceOp := map[string]any{
		"op":           "replace_primitive",
		"new_markdown": "[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent#match:customer|Mixed]]",
	}

	for _, tc := range []struct {
		name string
		ops  []any
	}{
		{"standalone_hunk", []any{hunkOp}},
		{"mixed_replace_and_hunk", []any{replaceOp, hunkOp}},
	} {
		resp, failed := callDraftToolJSON(t, agent, "erya_draft_patch", map[string]any{
			"draft_id":     d.DraftID,
			"focus_ref":    focusRef,
			"base_rev":     d.DraftRev,
			"operation_id": "op-" + tc.name,
			"operations":   tc.ops,
		})
		if !failed || resp["code"] != mcpserver.ErrCodeFocusTargetDrifted {
			t.Fatalf("%s: expected 409 FOCUS_TARGET_DRIFTED, got failed=%v resp=%v", tc.name, failed, resp)
		}
		check, _ := callDraftToolJSON(t, agent, "erya_draft_get", map[string]any{"draft_id": d.DraftID})
		if uint64(check["draft_rev"].(float64)) != d.DraftRev {
			t.Fatalf("%s: expected unchanged rev %d, got %v", tc.name, d.DraftRev, check["draft_rev"])
		}
	}

	// 3. The exact same replace_hunk succeeds in headless mode (no focus_ref).
	headlessResp, isErr := callDraftToolJSON(t, agent, "erya_draft_patch", map[string]any{
		"draft_id":     d.DraftID,
		"base_rev":     d.DraftRev,
		"operation_id": "op-headless-hunk",
		"operations":   []any{hunkOp},
	})
	if isErr {
		t.Fatalf("headless replace_hunk failed: %v", headlessResp)
	}
	if uint64(headlessResp["draft_rev"].(float64)) != d.DraftRev+1 {
		t.Fatalf("expected rev %d, got %v", d.DraftRev+1, headlessResp["draft_rev"])
	}
}

// TestQCR1_006_PostPreflightDriftConflictMapping locks in QC-006:
// Deterministic interposition between MCP preflight GET and patch POST maps
// actual Slice 064/065 target conflicts (fenced, modified, duplicated) to
// structured 409 FOCUS_TARGET_DRIFTED for focused calls while preserving raw
// conflict codes for headless calls.
func TestQCR1_006_PostPreflightDriftConflictMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		focused  bool
		mutateMD func(string) string
		wantCode string
	}{
		{
			name:    "focused_fence_between_preflight_and_commit",
			focused: true,
			mutateMD: func(md string) string {
				fenced := strings.Replace(md, "[[transition:complete_viewing", "```\n[[transition:complete_viewing", 1)
				return strings.Replace(fenced, "|Complete Viewing]]\n", "|Complete Viewing]]\n```\n", 1)
			},
			wantCode: mcpserver.ErrCodeFocusTargetDrifted,
		},
		{
			name:    "focused_modified_target_between_preflight_and_commit",
			focused: true,
			mutateMD: func(md string) string {
				return strings.Replace(md, "|Complete Viewing]]", "|Human concurrent edit]]", 1)
			},
			wantCode: mcpserver.ErrCodeFocusTargetDrifted,
		},
		{
			name:    "focused_duplicated_target_between_preflight_and_commit",
			focused: true,
			mutateMD: func(md string) string {
				return md + "\n[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent|Duplicate]]\n"
			},
			wantCode: mcpserver.ErrCodeFocusTargetDrifted,
		},
		{
			name:    "headless_fence_preserves_native_conflict_code",
			focused: false,
			mutateMD: func(md string) string {
				fenced := strings.Replace(md, "[[transition:complete_viewing", "```\n[[transition:complete_viewing", 1)
				return strings.Replace(fenced, "|Complete Viewing]]\n", "|Complete Viewing]]\n```\n", 1)
			},
			wantCode: "TARGET_TOUCHED",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newDraftTestFixture(t, "ws_qc006")
			d := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
			human := http.Header{server.HeaderPrincipalKind: {"USER"}, server.HeaderIdentityID: {"user:alice"}}
			var fp string
			for _, p := range collab.ExtractPrimitiveOutline(d.ContentMarkdown) {
				if p.Kind == collab.PrimitiveTransition && p.ID == "complete_viewing" {
					fp = p.Fingerprint
				}
			}
			snapshot := mcpserver.FocusSnapshot{
				FocusRef: "focus-seam",
				DraftID:  d.DraftID,
				DraftRev: d.DraftRev,
				Editable: true,
				Target:   &mcpserver.FocusTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing", Fingerprint: fp},
			}
			original := f.srv.Handler()
			interposed := make(chan int, 1)
			m, err := mcpserver.New(mcpserver.Options{
				WorkspaceID: "ws_qc006",
				Awareness:   staticFocusProvider{snapshot: snapshot},
				APIHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/patch") {
						body, _ := json.Marshal(map[string]any{
							"expected_rev":     d.DraftRev,
							"content_markdown": tc.mutateMD(sampleProcessMarkdown),
						})
						put := httptest.NewRequest(http.MethodPut, "/api/v1/drafts/"+d.DraftID, bytes.NewReader(body))
						for k, v := range human {
							put.Header.Set(k, v[0])
						}
						put.Header.Set("Content-Type", "application/json")
						rec := httptest.NewRecorder()
						original.ServeHTTP(rec, put)
						interposed <- rec.Code
					}
					original.ServeHTTP(w, r)
				}),
			})
			if err != nil {
				t.Fatalf("mcpserver.New: %v", err)
			}
			t.Cleanup(m.Close)
			mux := http.NewServeMux()
			mux.Handle("/mcp", m.Handler())
			ts := httptest.NewServer(mux)
			t.Cleanup(ts.Close)
			f.ts = ts

			sess := f.connectMCP(t, human, nil)
			args := map[string]any{
				"draft_id":     d.DraftID,
				"base_rev":     d.DraftRev,
				"operation_id": "op-" + tc.name,
				"operations": []any{map[string]any{
					"op":                   "replace_primitive",
					"target":               map[string]any{"kind": "transition", "id": "complete_viewing"},
					"expected_fingerprint": fp,
					"new_markdown":         "[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent|Agent edit]]",
				}},
			}
			if tc.focused {
				args["focus_ref"] = "focus-seam"
			}
			res, failed := callDraftToolJSON(t, sess, "erya_draft_patch", args)
			select {
			case code := <-interposed:
				if code != http.StatusOK {
					t.Fatalf("interposed commit status = %d", code)
				}
			default:
				t.Fatal("interposition seam did not trigger")
			}
			if !failed || res["code"] != tc.wantCode {
				t.Fatalf("got failed=%v code=%v (full=%v), want code=%s", failed, res["code"], res, tc.wantCode)
			}
			if tc.focused && res["status"] != float64(http.StatusConflict) {
				t.Fatalf("expected status=409 for focused drift, got %v", res)
			}

			// Verify agent edit was NOT committed (draft stays at interposed rev 2).
			after, _ := callDraftToolJSON(t, sess, "erya_draft_get", map[string]any{"draft_id": d.DraftID})
			if uint64(after["draft_rev"].(float64)) != d.DraftRev+1 || strings.Contains(after["content_markdown"].(string), "|Agent edit]]") {
				t.Fatalf("agent write unexpectedly committed: rev=%v md=%v", after["draft_rev"], after["content_markdown"])
			}
		})
	}
}

// TestQCR1_007_ModernListenDraftUpdateWithSubscriptionID locks in QC-007:
// Production-wired 2026-07-28 subscriptions/listen delivers a tagged
// notifications/resources/updated carrying subscriptionId for an authorized
// committed draft update.
func TestQCR1_007_ModernListenDraftUpdateWithSubscriptionID(t *testing.T) {
	t.Parallel()
	f := newDraftTestFixture(t, "ws_modern")
	draft1 := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
	_, token := f.issueDelegation(t, "user:alice", "agent:copilot", draft1.DraftID, "", []collab.DelegationScope{
		collab.DelegationScopeDraftRead,
	})

	bridge := startStdioBridge(t, f.ts.URL, "--delegation-token", token)
	draft1URI := "erya://ws_modern/drafts/" + draft1.DraftID
	bridge.send(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      "draft-listen-2026",
		"method":  "subscriptions/listen",
		"params": map[string]any{
			"notifications": map[string]any{"resourceSubscriptions": []string{draft1URI}},
			"_meta":         meta20260728(),
		},
	})
	ack := bridge.next(t)
	if ack["method"] != "notifications/subscriptions/acknowledged" || extractSubscriptionID(ack) != "draft-listen-2026" {
		t.Fatalf("expected ack for draft-listen-2026, got %v", ack)
	}

	aliceHdrs := http.Header{
		server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
		server.HeaderIdentityID:    []string{"user:alice"},
	}
	status, body := doDirectREST(t, f.ts.URL, http.MethodPut, "/api/v1/drafts/"+draft1.DraftID, aliceHdrs, map[string]any{
		"expected_rev":     draft1.DraftRev,
		"content_markdown": sampleProcessMarkdown + "\n# modern listen update\n",
	})
	if status != http.StatusOK {
		t.Fatalf("update draft1: %d %s", status, body)
	}

	note := bridge.next(t)
	if note["method"] != "notifications/resources/updated" {
		t.Fatalf("expected notifications/resources/updated, got %v", note)
	}
	if gotSubID := extractSubscriptionID(note); gotSubID != "draft-listen-2026" {
		t.Fatalf("expected subscriptionId draft-listen-2026, got %q (%v)", gotSubID, note)
	}
	params, _ := note["params"].(map[string]any)
	if params["uri"] != draft1URI {
		t.Fatalf("expected uri %s, got %v", draft1URI, params["uri"])
	}
}
