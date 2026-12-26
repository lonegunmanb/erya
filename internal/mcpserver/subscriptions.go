package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// ProtocolVersion20260728 is the MCP protocol version introducing unified
	// subscriptions/listen with per-stream subscriptionId metadata.
	ProtocolVersion20260728 = "2026-07-28"

	// MetaKeySubscriptionID is the MCP _meta key tagging notifications for a
	// specific subscriptions/listen stream.
	MetaKeySubscriptionID = mcp.MetaKeySubscriptionID

	// FormalEventsResourcePrefix identifies SEP-3415 formal cognitive event
	// resources backed by EventJournalActor, strictly isolated from L3 drafts.
	FormalEventsResourcePrefix = "erya://events/"

	// FormalEventsDefaultURI is the default formal cognitive event resource URI.
	FormalEventsDefaultURI = "erya://events/formal"

	headerMCPProtocolVersion = "Mcp-Protocol-Version"
	headerMCPSessionID       = "Mcp-Session-Id"
	maxPeekBodyBytes         = 4 << 20

	methodNotificationResourceUpdated = "notifications/resources/updated"
	metaKeyInternalDeliveryID         = "_erya_internal_delivery_id"
)

// SubscriptionMode identifies which MCP subscription wire mechanism a peer uses.
type SubscriptionMode string

const (
	// SubscriptionModeListen uses MCP 2026-07-28 subscriptions/listen.
	SubscriptionModeListen SubscriptionMode = "subscriptions/listen"
	// SubscriptionModeLegacy uses pre-2026-07-28 resources/subscribe.
	SubscriptionModeLegacy SubscriptionMode = "resources/subscribe"
)

// SubscriptionAuthorizer validates whether a caller may subscribe to uri.
type SubscriptionAuthorizer func(ctx context.Context, headers http.Header, uri string) error

// FormalEventWatcher is invoked when a formal event URI (erya://events/...)
// transitions from 0 to 1 active subscribers. It receives a context canceled
// when the last subscriber disconnects/unsubscribes or the hub closes, the
// verified caller headers, and a ready callback that may be closed once the
// initial journal cursor is aligned (before subscription acknowledgment).
type FormalEventWatcher func(ctx context.Context, headers http.Header, uri string, ready func())

// NegotiatedMode returns the subscription wire mode for the negotiated MCP
// protocol version.
func NegotiatedMode(protocolVersion string) SubscriptionMode {
	if protocolVersion >= ProtocolVersion20260728 {
		return SubscriptionModeListen
	}
	return SubscriptionModeLegacy
}

// SubscriptionHub is the internal notification dispatch adapter decoupling
// Erya domain/event producers from MCP protocol version differences
// (2026-07-28 subscriptions/listen vs legacy resources/subscribe).
type SubscriptionHub struct {
	mu                sync.RWMutex
	server            *mcp.Server
	authorizer        SubscriptionAuthorizer
	onFormalSubscribe FormalEventWatcher
	subscribers       map[string]map[*mcp.ServerSession]struct{}
	subscriberHeaders map[string]map[*mcp.ServerSession]http.Header
	watchedSessions   map[*mcp.ServerSession]struct{}
	watchers          map[string]context.CancelFunc
	deliverySeq       atomic.Uint64
	activeDeliveries  map[uint64]map[*mcp.ServerSession]struct{}
	baseCtx           context.Context
	baseCancel        context.CancelFunc
}

func newSubscriptionHub(authorizer SubscriptionAuthorizer, onFormalSubscribe FormalEventWatcher) *SubscriptionHub {
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &SubscriptionHub{
		authorizer:        authorizer,
		onFormalSubscribe: onFormalSubscribe,
		subscribers:       make(map[string]map[*mcp.ServerSession]struct{}),
		subscriberHeaders: make(map[string]map[*mcp.ServerSession]http.Header),
		watchedSessions:   make(map[*mcp.ServerSession]struct{}),
		watchers:          make(map[string]context.CancelFunc),
		activeDeliveries:  make(map[uint64]map[*mcp.ServerSession]struct{}),
		baseCtx:           baseCtx,
		baseCancel:        baseCancel,
	}
}

func (h *SubscriptionHub) bindServer(s *mcp.Server) {
	h.mu.Lock()
	h.server = s
	h.mu.Unlock()
	if s != nil {
		s.AddSendingMiddleware(h.sendingMiddleware)
	}
}

// Close cancels all active formal event watchers owned by the hub.
func (h *SubscriptionHub) Close() {
	if h == nil {
		return
	}
	h.baseCancel()
	h.mu.Lock()
	for uri, cancel := range h.watchers {
		cancel()
		delete(h.watchers, uri)
	}
	h.mu.Unlock()
}

// SubscribeHandler implements mcp.ServerOptions.SubscribeHandler.
func (h *SubscriptionHub) SubscribeHandler(ctx context.Context, req *mcp.SubscribeRequest) error {
	if req == nil || req.Params == nil || strings.TrimSpace(req.Params.URI) == "" {
		return errors.New("mcpserver: subscription uri must not be empty")
	}
	uri := req.Params.URI
	headers := extraHeaders(req.Extra)
	if len(headers) == 0 {
		headers = requestAuthHeadersFromContext(ctx)
	}
	if h.authorizer != nil {
		if err := h.authorizer(ctx, headers, uri); err != nil {
			return err
		}
	}
	var startWatcher bool
	var watchCtx context.Context
	var watchSession *mcp.ServerSession

	clonedHeaders := make(http.Header, len(forwardedAuthHeaders))
	copyAuthHeaders(clonedHeaders, headers)

	h.mu.Lock()
	if h.subscribers[uri] == nil {
		h.subscribers[uri] = make(map[*mcp.ServerSession]struct{})
	}
	h.subscribers[uri][req.Session] = struct{}{}
	if h.subscriberHeaders[uri] == nil {
		h.subscriberHeaders[uri] = make(map[*mcp.ServerSession]http.Header)
	}
	h.subscriberHeaders[uri][req.Session] = clonedHeaders
	if req.Session != nil {
		if _, watched := h.watchedSessions[req.Session]; !watched {
			h.watchedSessions[req.Session] = struct{}{}
			watchSession = req.Session
		}
	}
	if h.onFormalSubscribe != nil && strings.HasPrefix(uri, FormalEventsResourcePrefix) {
		if _, active := h.watchers[uri]; !active {
			var cancel context.CancelFunc
			watchCtx, cancel = context.WithCancel(h.baseCtx)
			h.watchers[uri] = cancel
			startWatcher = true
		}
	}
	h.mu.Unlock()

	if watchSession != nil {
		go h.watchSessionDisconnect(watchSession)
	}
	if startWatcher {
		cloned := make(http.Header, len(forwardedAuthHeaders))
		copyAuthHeaders(cloned, headers)
		readyCh := make(chan struct{})
		var readyOnce sync.Once
		markReady := func() { readyOnce.Do(func() { close(readyCh) }) }
		go func() {
			defer markReady()
			h.onFormalSubscribe(watchCtx, cloned, uri, markReady)
		}()
		select {
		case <-readyCh:
		case <-ctx.Done():
		}
	}
	return nil
}

// UnsubscribeHandler implements mcp.ServerOptions.UnsubscribeHandler.
func (h *SubscriptionHub) UnsubscribeHandler(_ context.Context, req *mcp.UnsubscribeRequest) error {
	if req == nil || req.Params == nil || strings.TrimSpace(req.Params.URI) == "" {
		return nil
	}
	h.removeSubscription(req.Params.URI, req.Session)
	return nil
}

func (h *SubscriptionHub) watchSessionDisconnect(sess *mcp.ServerSession) {
	_ = sess.Wait()
	h.mu.Lock()
	delete(h.watchedSessions, sess)
	var emptyURIs []string
	for uri, sessions := range h.subscribers {
		delete(sessions, sess)
		if hdrs, ok := h.subscriberHeaders[uri]; ok {
			delete(hdrs, sess)
			if len(hdrs) == 0 {
				delete(h.subscriberHeaders, uri)
			}
		}
		if len(sessions) == 0 {
			delete(h.subscribers, uri)
			emptyURIs = append(emptyURIs, uri)
		}
	}
	for _, uri := range emptyURIs {
		if cancel, ok := h.watchers[uri]; ok {
			cancel()
			delete(h.watchers, uri)
		}
	}
	h.mu.Unlock()
}

func (h *SubscriptionHub) removeSubscription(uri string, sess *mcp.ServerSession) {
	h.mu.Lock()
	if sessions, ok := h.subscribers[uri]; ok {
		delete(sessions, sess)
		if hdrs, hok := h.subscriberHeaders[uri]; hok {
			delete(hdrs, sess)
			if len(hdrs) == 0 {
				delete(h.subscriberHeaders, uri)
			}
		}
		if len(sessions) == 0 {
			delete(h.subscribers, uri)
			if cancel, active := h.watchers[uri]; active {
				cancel()
				delete(h.watchers, uri)
			}
		}
	}
	h.mu.Unlock()
}

// NotifyAuthorizedResourceUpdated dispatches a resource update notification
// strictly to individually authorized active subscribers for uri, preserving
// per-stream subscriptionId metadata on 2026-07-28 and legacy wire format.
func (h *SubscriptionHub) NotifyAuthorizedResourceUpdated(
	ctx context.Context,
	uri string,
	allow func(headers http.Header) bool,
) error {
	if strings.TrimSpace(uri) == "" {
		return errors.New("mcpserver: notification uri must not be empty")
	}
	h.mu.RLock()
	srv := h.server
	hdrsMap := h.subscriberHeaders[uri]
	if len(hdrsMap) == 0 {
		h.mu.RUnlock()
		return nil
	}
	snapshot := make(map[*mcp.ServerSession]http.Header, len(hdrsMap))
	for sess, hdr := range hdrsMap {
		snapshot[sess] = hdr.Clone()
	}
	h.mu.RUnlock()
	if srv == nil {
		return errors.New("mcpserver: subscription hub is not bound to a server")
	}
	allowed := make(map[*mcp.ServerSession]struct{}, len(snapshot))
	for sess, hdr := range snapshot {
		if allow == nil || allow(hdr) {
			allowed[sess] = struct{}{}
		}
	}
	if len(allowed) == 0 {
		return nil
	}
	deliveryID := h.deliverySeq.Add(1)
	h.mu.Lock()
	h.activeDeliveries[deliveryID] = allowed
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.activeDeliveries, deliveryID)
		h.mu.Unlock()
	}()
	return srv.ResourceUpdated(ctx, &mcp.ResourceUpdatedNotificationParams{
		URI:  uri,
		Meta: mcp.Meta{metaKeyInternalDeliveryID: deliveryID},
	})
}

func (h *SubscriptionHub) sendingMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method != methodNotificationResourceUpdated || req == nil {
			return next(ctx, method, req)
		}
		params, ok := req.GetParams().(*mcp.ResourceUpdatedNotificationParams)
		if !ok || params == nil || params.Meta == nil {
			return next(ctx, method, req)
		}
		rawID, tagged := params.Meta[metaKeyInternalDeliveryID]
		if !tagged {
			return next(ctx, method, req)
		}
		deliveryID, _ := rawID.(uint64)
		sess, _ := req.GetSession().(*mcp.ServerSession)
		if !h.isSessionAllowedForDelivery(deliveryID, sess) {
			return nil, nil
		}
		var cleanMeta mcp.Meta
		if len(params.Meta) > 1 {
			cleanMeta = make(mcp.Meta, len(params.Meta)-1)
			for k, v := range params.Meta {
				if k != metaKeyInternalDeliveryID {
					cleanMeta[k] = v
				}
			}
		}
		clonedReq := &mcp.ServerRequest[*mcp.ResourceUpdatedNotificationParams]{
			Session: sess,
			Params: &mcp.ResourceUpdatedNotificationParams{
				URI:  params.URI,
				Meta: cleanMeta,
			},
		}
		return next(ctx, method, clonedReq)
	}
}

func (h *SubscriptionHub) isSessionAllowedForDelivery(deliveryID uint64, sess *mcp.ServerSession) bool {
	if sess == nil {
		return false
	}
	h.mu.RLock()
	allowed := h.activeDeliveries[deliveryID]
	_, ok := allowed[sess]
	h.mu.RUnlock()
	return ok
}

// NotifyResourceUpdated dispatches a resource update notification to all active
// subscribers for uri across both MCP 2026-07-28 (subscriptions/listen with
// subscriptionId metadata) and legacy (resources/subscribe) sessions.
func (h *SubscriptionHub) NotifyResourceUpdated(ctx context.Context, uri string) error {
	if strings.TrimSpace(uri) == "" {
		return errors.New("mcpserver: notification uri must not be empty")
	}
	h.mu.RLock()
	srv := h.server
	h.mu.RUnlock()
	if srv == nil {
		return errors.New("mcpserver: subscription hub is not bound to a server")
	}
	return srv.ResourceUpdated(ctx, &mcp.ResourceUpdatedNotificationParams{URI: uri})
}

// ActiveSubscribers reports the number of active subscribed sessions for uri.
func (h *SubscriptionHub) ActiveSubscribers(uri string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.subscribers[uri])
}

type requestAuthHeadersKey struct{}

func withRequestAuthHeaders(ctx context.Context, headers http.Header) context.Context {
	if len(headers) == 0 {
		return ctx
	}
	cloned := make(http.Header, len(forwardedAuthHeaders))
	copyAuthHeaders(cloned, headers)
	if len(cloned) == 0 {
		return ctx
	}
	return context.WithValue(ctx, requestAuthHeadersKey{}, cloned)
}

func requestAuthHeadersFromContext(ctx context.Context) http.Header {
	h, _ := ctx.Value(requestAuthHeadersKey{}).(http.Header)
	return h
}

type rpcEnvelopePeek struct {
	Method string `json:"method"`
	Params struct {
		Meta map[string]any `json:"_meta"`
	} `json:"params"`
}

// routeToStatelessHTTP determines whether an incoming Streamable HTTP request
// should be handled by the stateless 2026-07-28 handler (true) or the stateful
// legacy <2026-07-28 handler (false). When peeking the POST body, r.Body is
// restored so downstream handlers read the exact original bytes.
func routeToStatelessHTTP(r *http.Request) (bool, error) {
	if r.Method != http.MethodPost {
		return false, nil
	}
	if strings.TrimSpace(r.Header.Get(headerMCPSessionID)) != "" {
		return false, nil
	}
	if version := strings.TrimSpace(r.Header.Get(headerMCPProtocolVersion)); version != "" {
		return version >= ProtocolVersion20260728, nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxPeekBodyBytes+1))
	if err != nil {
		return false, fmt.Errorf("mcpserver: read request body: %w", err)
	}
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	if len(body) > maxPeekBodyBytes {
		// Let the SDK handler enforce 413 Request Entity Too Large.
		return true, nil
	}
	return peekUseStateless(body), nil
}

func peekUseStateless(body []byte) bool {
	var peek rpcEnvelopePeek
	if json.Unmarshal(body, &peek) != nil {
		// Malformed JSON is forwarded to the SDK handler for standard JSON-RPC parse error.
		return true
	}
	if peek.Method == "initialize" {
		return false
	}
	if v, ok := peek.Params.Meta[mcp.MetaKeyProtocolVersion].(string); ok && v != "" {
		return v >= ProtocolVersion20260728
	}
	return true
}
