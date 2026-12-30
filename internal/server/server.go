package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/mcpserver"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/lonegunmanb/erya/internal/webui"
)

// Options configures the REST control-plane server.
type Options struct {
	Authenticator     PrincipalAuthenticator
	EventPollInterval time.Duration
	SearchBackend     search.ProjectionBackend
	EvalTimeout       time.Duration
	NibDelegator      domain.NibDelegator
	BlobStore         blob.BlobStore
	CollabStore       collab.Store
	OverlayStore      collab.OverlayStore
	DelegationStore   collab.DelegationStore
	Now               func() time.Time
	SessionTTL        time.Duration
	WorkspaceID       domain.WorkspaceID
	AwarenessTTL      time.Duration
	PublicOrigin      string
	TrustedProxies    []string
	// StateDir, when set, names the durable backend directory shared by the
	// actor store and the compact observation media projection.
	StateDir string
	// BootstrapAdmin is the bootstrap administrator identity used to catch up a
	// durable observation projection from authoritative actor state on startup.
	BootstrapAdmin string
	// BackendID identifies the durable actor backend that owns StateDir. A
	// changed backend ID invalidates any persisted observation projection.
	BackendID string
	// BackendGeneration distinguishes a replaced backend that reuses BackendID.
	BackendGeneration uint64
	// EphemeralBackend keeps an in-memory actor backend off durable projection.
	EphemeralBackend bool
}

// Server hosts the L3 control-plane HTTP API.
type Server struct {
	handler        http.Handler
	coordinator    *EvalCoordinator
	client         *ActorClient
	draftAuthz     *draftAuthzHandlers
	awareness      *AwarenessHub
	mcpServer      *mcpserver.Server
	workspaceID    domain.WorkspaceID
	uriResolver    *URIResolver
	jsonldExporter *JSONLDExporter
	spawnSaga      *SpawnSagaCoordinator
	spawnGov       *SpawnGovernance
}

// NewServer builds the HTTP control plane over relay.ActorInvoker.
func NewServer(invoker relay.ActorInvoker, opts Options) (*Server, error) {
	wsID, err := InitOrLoadWorkspaceID(opts.StateDir, opts.WorkspaceID, opts.EphemeralBackend)
	if err != nil {
		return nil, err
	}
	opts.WorkspaceID = wsID
	client, err := newActorClientWithOptions(
		invoker, opts.StateDir, opts.BootstrapAdmin, opts.BackendID, opts.BackendGeneration, opts.EphemeralBackend,
	)
	if err != nil {
		return nil, err
	}
	origins, err := newPublicOriginConfig(opts.PublicOrigin, opts.TrustedProxies)
	if err != nil {
		return nil, err
	}
	coordinator := newEvalCoordinator(client, opts)
	handlers := newCatalogHandlers(client)
	spaces := newSpaceHandlers(client)
	archive := newArchiveHandlers(client)
	graph := newGraphHandlers(client)
	graph.coordinator = coordinator
	events := newEventServer(client, opts.EventPollInterval, origins)
	searchHandlers := newSearchHandlers(client, opts.SearchBackend)
	v2 := newV2Handlers(client, coordinator)
	sessions := newSessionManager(opts.SessionTTL)
	sessionHandlers := newSessionHandlers(sessions, opts.Authenticator, origins)
	blobHandlers := newBlobHandlers(client, opts.BlobStore)
	delegationStore := resolveDelegationStore(opts)
	wikiStore, spawnSaga, spawnGov, wiki := initSpawnAndWiki(client, coordinator, opts)
	graph.collab = wikiStore
	draftAuthz := newDraftAuthzHandlers(client, opts.CollabStore, delegationStore, origins, opts.Now)
	wiki.draftAuthz = draftAuthz
	draftCollab := newDraftCollabHandlers(draftAuthz, opts.CollabStore)
	awarenessHub := NewAwarenessHub(opts.AwarenessTTL, opts.Now)
	replay := newProcessReplayHandler(client, coordinator, wikiStore)
	assignURIWorkspaceID(wsID, wiki, replay)
	spawnGov.workspaceID = wsID
	inbox, overlayHandlers := newServerOverlayHandlers(client, wikiStore, wiki, opts)
	uriResolver, jsonldExporter, err := newServerURIHandlers(wsID, client, opts)
	if err != nil {
		return nil, err
	}
	apiAuth := mcpDelegationAwareAuthenticator(opts.Authenticator, delegationStore, opts.Now)
	router := newConfiguredRouter()
	router.Route("/api/v1", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(PrincipalOrReadOnlySessionMiddleware(apiAuth, sessions))
			r.Use(DelegationMiddleware(delegationStore, opts.Now))
			r.Get("/ws", draftCollab.wrapWebSocketWithAwareness(awarenessHub, draftAuthz.wrapWebSocket(events.handleWebSocket)))
			r.Get("/blobs/{blobID}", blobHandlers.handleDownload)
		})
		r.Group(func(r chi.Router) {
			r.Use(PrincipalMiddleware(apiAuth))
			r.Use(DelegationMiddleware(delegationStore, opts.Now))
			registerCoreAPIRoutes(r, handlers, spaces, archive, graph, events, searchHandlers, inbox, spawnSaga)
			registerV2AndCollabRoutes(r, v2, sessionHandlers, blobHandlers, wiki, draftAuthz, draftCollab, replay, spawnSaga, spawnGov)
			registerOverlayRoutes(r, overlayHandlers)
			registerURIRoutes(r, uriResolver, jsonldExporter)
		})
	})
	mcpSrv, err := mountMCPServer(router, client, opts, delegationStore, awarenessHub, draftCollab)
	if err != nil {
		return nil, err
	}
	return &Server{
		handler:        router,
		coordinator:    coordinator,
		client:         client,
		draftAuthz:     draftAuthz,
		awareness:      awarenessHub,
		mcpServer:      mcpSrv,
		workspaceID:    wsID,
		uriResolver:    uriResolver,
		jsonldExporter: jsonldExporter,
		spawnSaga:      spawnSaga,
		spawnGov:       spawnGov,
	}, nil
}

func resolveDelegationStore(opts Options) collab.DelegationStore {
	if opts.DelegationStore != nil {
		return opts.DelegationStore
	}
	if opts.CollabStore != nil {
		delegationStore, _ := opts.CollabStore.(collab.DelegationStore)
		return delegationStore
	}
	return nil
}

func resolveOverlayStore(opts Options) collab.OverlayStore {
	if opts.OverlayStore != nil {
		return opts.OverlayStore
	}
	if opts.CollabStore != nil {
		overlayStore, _ := opts.CollabStore.(collab.OverlayStore)
		return overlayStore
	}
	return nil
}

func newConfiguredRouter() chi.Router {
	router := chi.NewRouter()
	configureWebUI(router)
	router.Get("/healthz", handleHealthz)
	return router
}

func newServerOverlayHandlers(
	client *ActorClient,
	wikiStore collab.Store,
	wiki *wikiHandlers,
	opts Options,
) (*inboxHandlers, *overlayHandlers) {
	overlayStore := resolveOverlayStore(opts)
	var comments collab.ReviewCommentStore
	if opts.CollabStore != nil {
		comments, _ = opts.CollabStore.(collab.ReviewCommentStore)
	}
	inbox := newInboxHandlers(client, wikiStore, wiki, overlayStore)
	overlay := newOverlayHandlers(newOverlayService(client, overlayStore, comments, opts.Now))
	return inbox, overlay
}

func initSpawnAndWiki(
	client *ActorClient,
	coordinator *EvalCoordinator,
	opts Options,
) (collab.Store, *SpawnSagaCoordinator, *SpawnGovernance, *wikiHandlers) {
	authzCollabStore := newDraftAuthzStore(opts.CollabStore, client, opts.Now)
	wikiStore := newWikiManifestCommitStore(authzCollabStore, client)
	registerWikiStoreForClient(client, wikiStore)
	durable := strings.TrimSpace(opts.StateDir) != "" && !opts.EphemeralBackend
	spawnSaga := attachNewSpawnSaga(client, wikiStore, coordinator, durable)
	// Route post-commit auto-spawns through SpawnGovernance instead of raw
	// wikiManifestCommitStore so 3-way conjunctive policy & strict mode apply.
	attachSpawnSaga(wikiStore, nil)
	spawnGov := newSpawnGovernance(client, wikiStore, spawnSaga)
	wiki := newWikiHandlers(client, wikiStore)
	wiki.spawnGov = spawnGov
	return wikiStore, spawnSaga, spawnGov, wiki
}

func registerCoreAPIRoutes(
	r chi.Router,
	handlers *catalogServer,
	spaces *spaceServer,
	archive *archiveServer,
	graph *graphServer,
	events *eventServer,
	searchHandlers *searchServer,
	inbox *inboxHandlers,
	spawnSaga *SpawnSagaCoordinator,
) {
	r.Get("/catalog", spawnSaga.wrapGetCatalog(handlers.handleGetCatalog))
	r.Post("/spaces", handlers.handleCreateSpace)
	r.Post("/spaces/archive", archive.handleArchiveSpace)
	r.Post("/entities/archive", archive.handleArchiveEntities)
	r.Post("/archive-bin/restore", archive.handleRestoreArchived)
	r.Get("/archive-bin", archive.handleArchiveBin)
	r.Put("/spaces/mode", handlers.handleSetAgentMode)
	r.Put("/spaces/vault-fence", handlers.handleSetVaultFence)
	r.Put("/spaces/grants", handlers.handleGrantPermission)
	r.Put("/agents/ceilings", handlers.handleSetAgentCeiling)
	r.Post("/spaces/mutations", spaces.handleApplyMutation)
	r.Post("/spaces/pending/{pendingID}/review", spaces.handleReviewPending)
	r.Get("/spaces/pending/{pendingID}/comments", inbox.handleListComments)
	r.Post("/spaces/pending/{pendingID}/comments", inbox.handleAddComment)
	r.Post("/spaces/pending/{pendingID}/comments/{commentID}/resolve", inbox.handleResolveComment)
	r.Get("/inbox", inbox.handleInbox)
	r.Post("/spaces/rollback-bot", spaces.handleRollbackBot)
	r.Post("/spaces/query", spaces.handleQuerySpace)
	r.Post("/entities/preview", spawnSaga.wrapPreview(graph.handlePreview))
	r.Get("/events/poll", events.handlePoll)
	r.Get("/events/stream", events.handleStream)
	r.Get("/search", searchHandlers.handleSearch)
}

func mountMCPServer(
	router chi.Router,
	client *ActorClient,
	opts Options,
	delegationStore collab.DelegationStore,
	awareness *AwarenessHub,
	draftCollab *draftCollabHandlers,
) (*mcpserver.Server, error) {
	var mcpSrv *mcpserver.Server
	apiHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), chi.RouteCtxKey, chi.NewRouteContext())
		if token := strings.TrimSpace(r.Header.Get(HeaderDelegationToken)); token != "" &&
			strings.TrimSpace(r.Header.Get("Authorization")) == "" {
			ctx = context.WithValue(ctx, mcpInternalDelegationDispatchKey{}, true)
		}
		router.ServeHTTP(w, r.WithContext(ctx))
	})
	var err error
	mcpSrv, err = mcpserver.New(mcpserver.Options{
		APIHandler:             apiHandler,
		AuthMiddleware:         mcpAuthMiddleware(opts.Authenticator, delegationStore, opts.Now),
		WorkspaceID:            opts.WorkspaceID,
		Awareness:              newMCPAwarenessAdapter(awareness, delegationStore, opts.Now),
		OnFormalEventSubscribe: newFormalEventJournalWatcher(client, opts.EventPollInterval, func() *mcpserver.Server { return mcpSrv }),
	})
	if err != nil {
		return nil, err
	}
	if draftCollab != nil && draftCollab.hub != nil {
		draftCollab.hub.addObserver(newMCPDraftNotificationBridge(mcpSrv, delegationStore))
	}
	router.Handle("/mcp", mcpSrv.Handler())
	router.Handle("/mcp/*", mcpSrv.Handler())
	return mcpSrv, nil
}

func registerV2AndCollabRoutes(
	r chi.Router,
	v2 *v2Handlers,
	sessionHandlers *sessionHandlers,
	blobHandlers *blobHandlers,
	wiki *wikiHandlers,
	draftAuthz *draftAuthzHandlers,
	draftCollab *draftCollabHandlers,
	replay *processReplayHandler,
	spawnSaga *SpawnSagaCoordinator,
	spawnGov *SpawnGovernance,
) {
	r.Put("/spaces/visibility", v2.handleSetVisibility)
	r.Put("/spaces/imports", v2.handleSetImports)
	r.Get("/spaces/spawn-policy", spawnGov.handleGetSpaceSpawnPolicy)
	r.Put("/spaces/spawn-policy", spawnGov.handleSetSpaceSpawnPolicy)
	r.Post("/events/{entityID}/recompute-spawns", spawnGov.handleRecomputeEventSpawns)
	r.Post("/links", v2.handleProposePeerLink)
	r.Post("/links/{linkID}/modify", v2.handleModifyPeerLink)
	r.Post("/links/{linkID}/review", v2.handleReviewPeerLink)
	r.Post("/links/{linkID}/revoke", v2.handleRevokePeerLink)
	r.Post("/entities", v2.handleRegisterEntity)
	r.Post("/entities/move", v2.handleMoveEntity)
	r.Put("/entities/{entityID}/settings", v2.handleUpdateEntitySettings)
	r.Post("/eval", v2.handleEval)
	r.Post("/eval/revalidate", v2.handleRevalidate)
	r.Post("/auth/session", sessionHandlers.handleIssue)
	r.Delete("/auth/session", sessionHandlers.handleDelete)
	r.Post("/auth/delegations", draftAuthz.handleCreateDelegation)
	r.Get("/auth/delegations", draftAuthz.handleListDelegations)
	r.Delete("/auth/delegations/{delegationID}", draftAuthz.handleRevokeDelegation)
	r.Post("/auth/delegations/{delegationID}/revoke", draftAuthz.handleRevokeDelegation)
	r.Post("/blobs", blobHandlers.handleUpload)
	r.Get("/blobs/{blobID}/meta", blobHandlers.handleMeta)
	r.Get("/wiki/proposals", wiki.handleListProposals)
	r.Post("/wiki/proposals/{proposalID}/review", wiki.handleReviewProposal)
	r.Get("/wiki/proposals/{proposalID}/spawn-preview", spawnGov.handleGetProposalSpawnPreview)
	r.Post("/wiki/proposals/{proposalID}/repreview", spawnGov.handleRepreviewProposal)
	r.Get("/wiki/{entityID}", spawnSaga.wrapEntityVisibility(draftAuthz.wrapGetWiki(wiki.handleGetWiki)))
	r.Put("/wiki/{entityID}", draftAuthz.wrapPutWiki(wiki.handlePutWiki))
	r.Post("/wiki/{entityID}/publish-draft", wiki.handlePublishDraft)
	registerProcessPublishRoutes(r, wiki, replay, spawnSaga)
	r.Get("/drafts", wrapURIEnrichment(wiki.workspaceID, draftCollab.wrapGetDrafts(draftAuthz.wrapGetDrafts(wiki.handleGetDrafts))))
	r.Get("/drafts/{draftID}", wrapURIEnrichment(wiki.workspaceID, draftCollab.wrapGetDrafts(draftAuthz.wrapGetDrafts(wiki.handleGetDrafts))))
	r.Put("/drafts", wrapURIEnrichment(wiki.workspaceID, draftCollab.wrapPutDraft(draftAuthz.wrapPutDraft(wiki.handlePutDraft))))
	r.Put("/drafts/{draftID}", wrapURIEnrichment(wiki.workspaceID, draftCollab.wrapPutDraft(draftAuthz.wrapPutDraft(wiki.handlePutDraft))))
	r.Delete("/drafts", draftCollab.wrapDeleteDraft(draftAuthz.wrapDeleteDraft(wiki.handleDeleteDraft)))
	r.Delete("/drafts/{draftID}", draftCollab.wrapDeleteDraft(draftAuthz.wrapDeleteDraft(wiki.handleDeleteDraft)))
	r.Post("/drafts/{draftID}/deltas", wrapURIEnrichment(wiki.workspaceID, draftCollab.handleSubmitDelta))
	r.Get("/drafts/{draftID}/deltas", wrapURIEnrichment(wiki.workspaceID, draftCollab.handleListDeltas))
	r.Get("/drafts/{draftID}/receipts/{opID}", draftCollab.handleGetReceipt)
	r.Post("/drafts/{draftID}/patch", wrapURIEnrichment(wiki.workspaceID, draftCollab.handleSemanticPatch))
}

func registerProcessPublishRoutes(r chi.Router, wiki *wikiHandlers, replay *processReplayHandler, spawnSaga *SpawnSagaCoordinator) {
	r.Post("/wiki/{entityID}/validate", wiki.handleValidateWiki)
	r.Post("/processes/{entityID}/diff-upgrade", spawnSaga.wrapEntityVisibility(wrapDiffUpgradeURIEnrichment(wiki.workspaceID, wiki, wiki.handleDiffUpgrade)))
	r.Post("/processes/{entityID}/replay", spawnSaga.wrapEntityVisibility(replay.handleProcessReplay))
}

func registerURIRoutes(r chi.Router, resolver *URIResolver, exporter *JSONLDExporter) {
	if resolver != nil {
		r.Get("/resolve", resolver.handleResolve)
	}
	if exporter != nil {
		r.Get("/entities/{entityID}/export.jsonld", exporter.handleExportJSONLD)
	}
}

func newServerURIHandlers(
	wsID domain.WorkspaceID,
	client *ActorClient,
	opts Options,
) (*URIResolver, *JSONLDExporter, error) {
	backend := newServerURIResolverBackend(client, opts.CollabStore, opts.BlobStore, opts.StateDir)
	uriResolver, err := NewURIResolver(wsID, backend)
	if err != nil {
		return nil, nil, err
	}
	jsonldExporter, err := NewJSONLDExporter(uriResolver, newServerExportRelationsProvider(client))
	if err != nil {
		return nil, nil, err
	}
	return uriResolver, jsonldExporter, nil
}

func configureWebUI(router chi.Router) {
	webHandler := webui.Handler()
	router.NotFound(func(w http.ResponseWriter, r *http.Request) {
		if webui.IsReservedPath(r.URL.Path) {
			writeWebUIGuardError(w, http.StatusNotFound, "NOT_FOUND", "not found")
			return
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			rawPath := r.URL.RawPath
			if rawPath == "" {
				rawPath = r.URL.Path
			}
			if isWebObjectDeepLinkPath(rawPath) {
				spaReq := r.Clone(r.Context())
				u := *r.URL
				u.Path = "/"
				u.RawPath = ""
				spaReq.URL = &u
				webHandler.ServeHTTP(w, spaReq)
				return
			}
		}
		webHandler.ServeHTTP(w, r)
	})
	router.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		if webui.IsReservedPath(r.URL.Path) {
			routePath := r.URL.RawPath
			if routePath == "" {
				routePath = r.URL.Path
			}
			if allowed := allowedMethodsForPath(router, routePath); len(allowed) > 0 {
				w.Header().Set("Allow", strings.Join(allowed, ", "))
			}
			writeWebUIGuardError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
			return
		}
		webHandler.ServeHTTP(w, r)
	})
}

func allowedMethodsForPath(router chi.Router, routePath string) []string {
	probeMethods := []string{
		http.MethodGet,
		http.MethodHead,
		http.MethodPost,
		http.MethodPut,
		http.MethodPatch,
		http.MethodDelete,
		http.MethodOptions,
		http.MethodConnect,
		http.MethodTrace,
		"QUERY",
	}
	allowed := make([]string, 0, len(probeMethods))
	for _, method := range probeMethods {
		rctx := chi.NewRouteContext()
		if router.Match(rctx, method, routePath) {
			allowed = append(allowed, method)
		}
	}
	return allowed
}

func writeWebUIGuardError(w http.ResponseWriter, status int, code, message string) {
	header := w.Header()
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Referrer-Policy", "no-referrer")
	WriteError(w, status, code, message)
}

// Handler returns the HTTP handler for the control-plane router.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// MCPServer returns the embedded L3-3 MCP control-plane server mounted on /mcp.
func (s *Server) MCPServer() *mcpserver.Server {
	return s.mcpServer
}

// AwarenessHub returns the in-memory transient browser awareness hub.
func (s *Server) AwarenessHub() *AwarenessHub {
	return s.awareness
}

// WorkspaceID returns the immutable local WorkspaceID for this server.
func (s *Server) WorkspaceID() domain.WorkspaceID {
	if s == nil {
		return ""
	}
	return s.workspaceID
}

// URIResolver returns the unified erya:// URI resolver for this server.
func (s *Server) URIResolver() *URIResolver {
	if s == nil {
		return nil
	}
	return s.uriResolver
}

// JSONLDExporter returns the canonical JSON-LD 1.1 exporter for this server.
func (s *Server) JSONLDExporter() *JSONLDExporter {
	if s == nil {
		return nil
	}
	return s.jsonldExporter
}

func mcpAuthMiddleware(
	authenticator PrincipalAuthenticator,
	delegationStore collab.DelegationStore,
	nowFn func() time.Time,
) func(http.Handler) http.Handler {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	standardChain := func(next http.Handler) http.Handler {
		return PrincipalMiddleware(authenticator)(DelegationMiddleware(delegationStore, nowFn)(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				authCtx, ok := AuthContextFromContext(r.Context())
				if !ok {
					WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication failed")
					return
				}
				clone := cloneWithVerifiedAuthHeaders(r, authCtx)
				next.ServeHTTP(w, clone)
			}),
		))
	}
	return func(next http.Handler) http.Handler {
		std := standardChain(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hasPrincipalHeaders := strings.TrimSpace(r.Header.Get(HeaderPrincipalKind)) != "" ||
				strings.TrimSpace(r.Header.Get(HeaderIdentityID)) != ""
			if !hasPrincipalHeaders {
				if token, isPersonalDelegation := extractMCPPersonalDelegation(r, authenticator == nil); isPersonalDelegation {
					now := nowFn().UTC()
					authCtx, status, code, msg := verifyDelegationOnlyToken(r.Context(), delegationStore, token, now)
					if status != 0 {
						WriteError(w, status, code, msg)
						return
					}
					ctx := context.WithValue(r.Context(), principalContextKey{}, authCtx.ActualPrincipal)
					ctx = WithAuthContext(ctx, authCtx)
					clone := cloneWithVerifiedAuthHeaders(r.WithContext(ctx), authCtx)
					clone.Header.Set(HeaderDelegationToken, token)
					clone.Header.Del("Authorization")
					next.ServeHTTP(w, clone)
					return
				}
			}
			std.ServeHTTP(w, r)
		})
	}
}

type mcpInternalDelegationDispatchKey struct{}

type delegationAwareAuthenticator struct {
	base  PrincipalAuthenticator
	store collab.DelegationStore
	nowFn func() time.Time
}

func mcpDelegationAwareAuthenticator(
	base PrincipalAuthenticator,
	store collab.DelegationStore,
	nowFn func() time.Time,
) PrincipalAuthenticator {
	if base == nil {
		return nil
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &delegationAwareAuthenticator{base: base, store: store, nowFn: nowFn}
}

func (a *delegationAwareAuthenticator) Authenticate(r *http.Request) (protocol.CallerPrincipal, error) {
	if ok, _ := r.Context().Value(mcpInternalDelegationDispatchKey{}).(bool); ok {
		token := strings.TrimSpace(r.Header.Get(HeaderDelegationToken))
		if token == "" || a.store == nil {
			return protocol.CallerPrincipal{}, errors.New("server: delegation token required")
		}
		cred, err := a.store.VerifyDelegationToken(r.Context(), token, a.nowFn().UTC())
		if err != nil {
			return protocol.CallerPrincipal{}, err
		}
		principal := protocol.CallerPrincipal{
			Kind:           protocol.PrincipalAgent,
			IdentityID:     cred.AgentID,
			OnBehalfOfUser: cred.OwnerUserID,
		}
		if err := principal.Validate(); err != nil {
			return protocol.CallerPrincipal{}, err
		}
		return principal, nil
	}
	return a.base.Authenticate(r)
}

func extractMCPPersonalDelegation(r *http.Request, allowAnyBearer bool) (string, bool) {
	if token := strings.TrimSpace(r.Header.Get(HeaderDelegationToken)); token != "" {
		return token, true
	}
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(authz, "Bearer ") {
		token := strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
		if token != "" && (allowAnyBearer || strings.HasPrefix(token, "erya_dlg_")) {
			return token, true
		}
	}
	return "", false
}

func newFormalEventJournalWatcher(
	client *ActorClient,
	pollInterval time.Duration,
	getMCP func() *mcpserver.Server,
) mcpserver.FormalEventWatcher {
	if pollInterval <= 0 {
		pollInterval = 25 * time.Millisecond
	}
	return func(ctx context.Context, headers http.Header, uri string, ready func()) {
		if client == nil {
			ready()
			return
		}
		principal := principalFromMCPHeaders(headers)
		if err := principal.Validate(); err != nil {
			ready()
			return
		}
		params := parseFormalEventURIParams(uri)
		cursor, epoch := alignFormalEventCursor(ctx, client, principal, params)
		ready()

		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				nextCursor, nextEpoch, hasUpdate := pollFormalEventUpdate(ctx, client, principal, params, cursor, epoch)
				cursor, epoch = nextCursor, nextEpoch
				if hasUpdate {
					if srv := getMCP(); srv != nil {
						_ = srv.NotifyResourceUpdated(ctx, uri)
					}
				}
			}
		}
	}
}

func principalFromMCPHeaders(headers http.Header) protocol.CallerPrincipal {
	return protocol.CallerPrincipal{
		Kind:           protocol.PrincipalKind(headers.Get(HeaderPrincipalKind)),
		IdentityID:     headers.Get(HeaderIdentityID),
		OnBehalfOfUser: headers.Get(HeaderOnBehalfOf),
		BatchID:        headers.Get(HeaderBatchID),
	}
}

func parseFormalEventURIParams(uri string) domain.JournalPollReq {
	req := domain.JournalPollReq{Limit: 1}
	parsed, err := url.Parse(uri)
	if err != nil {
		return req
	}
	q := parsed.Query()
	if raw := q.Get("after_cursor"); raw != "" {
		if v, perr := parseUintParam(raw); perr == nil {
			req.AfterCursor = v
		}
	}
	if raw := q.Get("expected_epoch"); raw != "" {
		if v, perr := parseUintParam(raw); perr == nil {
			req.ExpectedEpoch = v
		}
	}
	if raw := q.Get("space"); raw != "" {
		if norm, nerr := domain.NormalizeSpacePath(raw); nerr == nil {
			req.SpacePrefix = norm
		}
	}
	if raw := q.Get("types"); raw != "" {
		req.EventTypes = parseEventTypes(raw)
	}
	return req
}

func alignFormalEventCursor(
	ctx context.Context,
	client *ActorClient,
	principal protocol.CallerPrincipal,
	params domain.JournalPollReq,
) (uint64, uint64) {
	if params.AfterCursor > 0 {
		return params.AfterCursor, params.ExpectedEpoch
	}
	aligned, err := alignTailOnly(ctx, client, principal, StreamParams{
		ExpectedEpoch: params.ExpectedEpoch,
		SpacePrefix:   params.SpacePrefix,
		EventTypes:    params.EventTypes,
		Limit:         1,
		TailOnly:      true,
	})
	if err != nil {
		return 0, params.ExpectedEpoch
	}
	return aligned.AfterCursor, aligned.ExpectedEpoch
}

func pollFormalEventUpdate(
	ctx context.Context,
	client *ActorClient,
	principal protocol.CallerPrincipal,
	params domain.JournalPollReq,
	cursor, epoch uint64,
) (uint64, uint64, bool) {
	snap, err := client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		return cursor, epoch, false
	}
	pollReq := domain.JournalPollReq{
		AfterCursor:   cursor,
		ExpectedEpoch: epoch,
		SpacePrefix:   params.SpacePrefix,
		EventTypes:    params.EventTypes,
		Limit:         1,
	}
	resp, err := client.PollEvents(ctx, journal.PollEventsReq{
		CatalogSnapshot: snap.Catalog,
		Subscriber:      principal,
		Poll:            pollReq,
	})
	if err != nil {
		return cursor, epoch, false
	}
	if resp.Result.GapDetected || len(resp.Result.Records) > 0 {
		return resp.Result.NextCursor, resp.Result.JournalEpoch, true
	}
	return cursor, resp.Result.JournalEpoch, false
}

func verifyDelegationOnlyToken(
	ctx context.Context,
	store collab.DelegationStore,
	token string,
	now time.Time,
) (AuthContext, int, string, string) {
	if store == nil {
		return AuthContext{}, http.StatusUnauthorized, ErrCodeDelegationInvalid, "delegation store unavailable"
	}
	cred, err := store.VerifyDelegationToken(ctx, token, now)
	if err != nil {
		return AuthContext{}, http.StatusUnauthorized, delegationErrCode(err), delegationErrMessage(err)
	}
	principal := protocol.CallerPrincipal{
		Kind:           protocol.PrincipalAgent,
		IdentityID:     cred.AgentID,
		OnBehalfOfUser: cred.OwnerUserID,
	}
	if err := principal.Validate(); err != nil {
		return AuthContext{}, http.StatusUnauthorized, ErrCodeDelegationInvalid, "invalid delegation principal"
	}
	credCopy := cred
	return AuthContext{
		ActualPrincipal:        principal,
		OwnerUserID:            cred.OwnerUserID,
		DelegationID:           cred.DelegationID,
		Delegation:             &credCopy,
		DelegationTokenPresent: true,
		Now:                    now,
	}, 0, "", ""
}

func delegationErrCode(err error) string {
	switch {
	case errors.Is(err, collab.ErrDelegationRevoked):
		return ErrCodeDelegationRevoked
	case errors.Is(err, collab.ErrDelegationExpired):
		return ErrCodeDelegationExpired
	default:
		return ErrCodeDelegationInvalid
	}
}

func delegationErrMessage(err error) string {
	switch {
	case errors.Is(err, collab.ErrDelegationRevoked):
		return "delegation credential revoked"
	case errors.Is(err, collab.ErrDelegationExpired):
		return "delegation credential expired"
	default:
		return "invalid delegation credential"
	}
}

func cloneWithVerifiedAuthHeaders(r *http.Request, authCtx AuthContext) *http.Request {
	clone := r.Clone(r.Context())
	effective := authCtx.EffectiveActorPrincipal()
	clone.Header.Set(HeaderPrincipalKind, string(effective.Kind))
	clone.Header.Set(HeaderIdentityID, effective.IdentityID)
	if effective.OnBehalfOfUser != "" {
		clone.Header.Set(HeaderOnBehalfOf, effective.OnBehalfOfUser)
	} else {
		clone.Header.Del(HeaderOnBehalfOf)
	}
	if effective.BatchID != "" {
		clone.Header.Set(HeaderBatchID, effective.BatchID)
	}
	return clone
}

// SpawnSaga returns the server's cross-Actor process-spawn saga coordinator.
func (s *Server) SpawnSaga() *SpawnSagaCoordinator {
	if s == nil {
		return nil
	}
	return s.spawnSaga
}

// SpawnGovernance returns the server's auto-spawn governance coordinator.
func (s *Server) SpawnGovernance() *SpawnGovernance {
	if s == nil {
		return nil
	}
	return s.spawnGov
}

// RecoverPendingSpawns resumes any persisted PENDING_ACTIVATION process spawns
// across the specified spaces (or all active spaces when spacePaths is empty).
func (s *Server) RecoverPendingSpawns(ctx context.Context, spacePaths ...string) (SpawnRecoveryReport, error) {
	if s == nil || s.spawnSaga == nil {
		return SpawnRecoveryReport{}, nil
	}
	return s.spawnSaga.RecoverPendingSpawns(ctx, spacePaths...)
}

// Close stops background work owned by the server, such as pending-spawn
// recovery, MCP formal event watchers, and the durable observation projection catch-up loop.
func (s *Server) Close() {
	if s == nil {
		return
	}
	if s.mcpServer != nil {
		s.mcpServer.Close()
	}
	if s.spawnSaga != nil {
		s.spawnSaga.Close()
	}
	if s.client != nil {
		unregisterWikiStoreForClient(s.client)
		s.client.Close()
	}
}

func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
