// Package mcpserver implements Erya's L3-3 MCP control plane over the official
// modelcontextprotocol/go-sdk, mounted on Streamable HTTP (/mcp) and bridged
// from local stdio via `erya mcp stdio`.
package mcpserver

import (
	"context"
	"errors"
	"net/http"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultServerName    = "erya"
	defaultServerVersion = "0.7.0"
)

// Options configures the Erya MCP server.
type Options struct {
	// APIHandler is the authoritative Erya REST control-plane handler serving
	// /api/v1/* routes. All v2, Wave B, and SEP-3415 tools pass through it 1:1.
	APIHandler http.Handler

	// AuthMiddleware validates caller credentials at the HTTP transport layer
	// before any MCP JSON-RPC message or tool handler is dispatched.
	AuthMiddleware func(http.Handler) http.Handler

	// SubscriptionAuthorizer optionally enforces access control on resource
	// subscriptions across both subscriptions/listen and resources/subscribe.
	SubscriptionAuthorizer SubscriptionAuthorizer

	// OnFormalEventSubscribe, when set, bridges live formal cognitive event
	// journal commits to NotifyResourceUpdated for subscribed erya://events/...
	// URIs without crossing into L3 draft notification channels.
	OnFormalEventSubscribe FormalEventWatcher

	// WorkspaceID is the canonical Erya workspace authority used when
	// formatting and validating erya://<ws_id>/drafts/* resource URIs.
	// Defaults to DefaultWorkspaceID ("ws") when unset.
	WorkspaceID domain.WorkspaceID

	// Awareness optionally provides live multi-tab browser focus presence and
	// immutable focus_ref snapshots. When nil, draft tools run in headless mode.
	Awareness AwarenessProvider

	// Version overrides the server implementation version reported during MCP
	// discovery/initialization.
	Version string
}

// Server hosts the unified MCP server, dual-mode Streamable HTTP transport
// (2026-07-28 stateless + legacy <2026-07-28 stateful), and subscription hub.
type Server struct {
	mcpServer        *mcp.Server
	hub              *SubscriptionHub
	workspaceID      domain.WorkspaceID
	statelessHandler *mcp.StreamableHTTPHandler
	statefulHandler  *mcp.StreamableHTTPHandler
	httpHandler      http.Handler
}

// New constructs an Erya MCP server wired to the authoritative REST handler.
func New(opts Options) (*Server, error) {
	if opts.APIHandler == nil {
		return nil, errors.New("mcpserver: APIHandler is required")
	}
	version := opts.Version
	if version == "" {
		version = defaultServerVersion
	}
	wsID := resolveWorkspaceID(opts.WorkspaceID)
	api := &restPassthrough{handler: opts.APIHandler}
	authorizer := newUnifiedURISubscriptionAuthorizer(api, wsID, newDraftSubscriptionAuthorizer(api, wsID, opts.SubscriptionAuthorizer))
	hub := newSubscriptionHub(authorizer, opts.OnFormalEventSubscribe)
	mcpSrv := mcp.NewServer(
		&mcp.Implementation{
			Name:    defaultServerName,
			Version: version,
		},
		&mcp.ServerOptions{
			SubscribeHandler:   hub.SubscribeHandler,
			UnsubscribeHandler: hub.UnsubscribeHandler,
			Capabilities: &mcp.ServerCapabilities{
				Tools: &mcp.ToolCapabilities{ListChanged: true},
				Resources: &mcp.ResourceCapabilities{
					Subscribe:   true,
					ListChanged: true,
				},
			},
		},
	)
	hub.bindServer(mcpSrv)

	registerV2Tools(mcpSrv, api)
	registerOverlayTools(mcpSrv, api)
	registerIngestTools(mcpSrv, api)
	registerFormalEventResources(mcpSrv, api)
	registerDraftTools(mcpSrv, api, opts.Awareness, wsID)
	registerDraftResources(mcpSrv, api, opts.Awareness, wsID)
	urs := registerUnifiedURIResources(mcpSrv, api, wsID)
	mcpSrv.AddReceivingMiddleware(uriNormalizationMiddleware(wsID, urs))

	getServer := func(*http.Request) *mcp.Server { return mcpSrv }
	stateless := mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		PropagateRequestCancellation: true,
	})
	stateful := mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{
		Stateless: false,
	})

	srv := &Server{
		mcpServer:        mcpSrv,
		hub:              hub,
		workspaceID:      wsID,
		statelessHandler: stateless,
		statefulHandler:  stateful,
	}
	var h http.Handler = http.HandlerFunc(srv.serveStreamableHTTP)
	if opts.AuthMiddleware != nil {
		h = opts.AuthMiddleware(h)
	}
	srv.httpHandler = h
	return srv, nil
}

// Handler returns the HTTP handler to mount at /mcp on erya server.
func (s *Server) Handler() http.Handler {
	return s.httpHandler
}

// MCPServer returns the underlying modelcontextprotocol/go-sdk Server for
// extension slices (e.g. Slice 068 draft tools/resources) and direct transport
// tests.
func (s *Server) MCPServer() *mcp.Server {
	return s.mcpServer
}

// WorkspaceID returns the canonical workspace ID configured for this MCP server.
func (s *Server) WorkspaceID() domain.WorkspaceID {
	return s.workspaceID
}

// Subscriptions returns the internal notification hub bridging domain/journal
// events to MCP 2026-07-28 subscriptions/listen and legacy resources/subscribe.
func (s *Server) Subscriptions() *SubscriptionHub {
	return s.hub
}

// NotifyResourceUpdated broadcasts a resource update to active subscribers.
func (s *Server) NotifyResourceUpdated(ctx context.Context, uri string) error {
	return s.hub.NotifyResourceUpdated(ctx, uri)
}

// Close stops all background subscription watchers owned by the MCP server.
func (s *Server) Close() {
	if s == nil || s.hub == nil {
		return
	}
	s.hub.Close()
}

func (s *Server) serveStreamableHTTP(w http.ResponseWriter, r *http.Request) {
	if err := normalizeListenRequestBody(r, s.workspaceID); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	useStateless, err := routeToStatelessHTTP(r)
	if err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	r = r.WithContext(withRequestAuthHeaders(r.Context(), r.Header))
	if useStateless {
		s.statelessHandler.ServeHTTP(w, r)
		return
	}
	s.statefulHandler.ServeHTTP(w, r)
}
