package server

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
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
	DelegationStore   collab.DelegationStore
	Now               func() time.Time
	SessionTTL        time.Duration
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
	handler     http.Handler
	coordinator *EvalCoordinator
	client      *ActorClient
	draftAuthz  *draftAuthzHandlers
	spawnSaga   *SpawnSagaCoordinator
	spawnGov    *SpawnGovernance
}

// NewServer builds the HTTP control plane over relay.ActorInvoker.
func NewServer(invoker relay.ActorInvoker, opts Options) (*Server, error) {
	client, err := newActorClientWithOptions(
		invoker,
		opts.StateDir,
		opts.BootstrapAdmin,
		opts.BackendID,
		opts.BackendGeneration,
		opts.EphemeralBackend,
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
	delegationStore := opts.DelegationStore
	if delegationStore == nil && opts.CollabStore != nil {
		delegationStore, _ = opts.CollabStore.(collab.DelegationStore)
	}
	authzCollabStore := newDraftAuthzStore(opts.CollabStore, client, opts.Now)
	wikiStore := newWikiManifestCommitStore(authzCollabStore, client)
	registerWikiStoreForClient(client, wikiStore)
	spawnSaga, spawnGov, wiki := initSpawnAndWiki(client, wikiStore, coordinator, opts)
	draftAuthz := newDraftAuthzHandlers(client, opts.CollabStore, delegationStore, origins, opts.Now)
	wiki.draftAuthz = draftAuthz
	draftCollab := newDraftCollabHandlers(draftAuthz, opts.CollabStore)
	replay := newProcessReplayHandler(client, coordinator, wikiStore)
	inbox := newInboxHandlers(client, wikiStore, wiki)
	router := chi.NewRouter()
	configureWebUI(router)
	router.Get("/healthz", handleHealthz)
	router.Route("/api/v1", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(PrincipalOrReadOnlySessionMiddleware(opts.Authenticator, sessions))
			r.Use(DelegationMiddleware(delegationStore, opts.Now))
			r.Get("/ws", draftCollab.wrapWebSocket(draftAuthz.wrapWebSocket(events.handleWebSocket)))
			r.Get("/blobs/{blobID}", blobHandlers.handleDownload)
		})
		r.Group(func(r chi.Router) {
			r.Use(PrincipalMiddleware(opts.Authenticator))
			r.Use(DelegationMiddleware(delegationStore, opts.Now))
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
			registerV2AndCollabRoutes(r, v2, sessionHandlers, blobHandlers, wiki, draftAuthz, draftCollab, replay, spawnSaga, spawnGov)
		})
	})
	return &Server{handler: router, coordinator: coordinator, client: client, draftAuthz: draftAuthz, spawnSaga: spawnSaga, spawnGov: spawnGov}, nil
}

func initSpawnAndWiki(
	client *ActorClient,
	wikiStore collab.Store,
	coordinator *EvalCoordinator,
	opts Options,
) (*SpawnSagaCoordinator, *SpawnGovernance, *wikiHandlers) {
	durable := strings.TrimSpace(opts.StateDir) != "" && !opts.EphemeralBackend
	spawnSaga := attachNewSpawnSaga(client, wikiStore, coordinator, durable)
	// Route post-commit auto-spawns through SpawnGovernance instead of raw
	// wikiManifestCommitStore so 3-way conjunctive policy & strict mode apply.
	attachSpawnSaga(wikiStore, nil)
	spawnGov := newSpawnGovernance(client, wikiStore, spawnSaga)
	wiki := newWikiHandlers(client, wikiStore)
	wiki.spawnGov = spawnGov
	return spawnSaga, spawnGov, wiki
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
	r.Get("/drafts", draftCollab.wrapGetDrafts(draftAuthz.wrapGetDrafts(wiki.handleGetDrafts)))
	r.Get("/drafts/{draftID}", draftCollab.wrapGetDrafts(draftAuthz.wrapGetDrafts(wiki.handleGetDrafts)))
	r.Put("/drafts", draftCollab.wrapPutDraft(draftAuthz.wrapPutDraft(wiki.handlePutDraft)))
	r.Put("/drafts/{draftID}", draftCollab.wrapPutDraft(draftAuthz.wrapPutDraft(wiki.handlePutDraft)))
	r.Delete("/drafts", draftCollab.wrapDeleteDraft(draftAuthz.wrapDeleteDraft(wiki.handleDeleteDraft)))
	r.Delete("/drafts/{draftID}", draftCollab.wrapDeleteDraft(draftAuthz.wrapDeleteDraft(wiki.handleDeleteDraft)))
	r.Post("/drafts/{draftID}/deltas", draftCollab.handleSubmitDelta)
	r.Get("/drafts/{draftID}/deltas", draftCollab.handleListDeltas)
	r.Get("/drafts/{draftID}/receipts/{opID}", draftCollab.handleGetReceipt)
	r.Post("/drafts/{draftID}/patch", draftCollab.handleSemanticPatch)
}

func registerProcessPublishRoutes(r chi.Router, wiki *wikiHandlers, replay *processReplayHandler, spawnSaga *SpawnSagaCoordinator) {
	r.Post("/wiki/{entityID}/validate", wiki.handleValidateWiki)
	r.Post("/processes/{entityID}/diff-upgrade", spawnSaga.wrapEntityVisibility(wiki.handleDiffUpgrade))
	r.Post("/processes/{entityID}/replay", spawnSaga.wrapEntityVisibility(replay.handleProcessReplay))
}

func configureWebUI(router chi.Router) {
	webHandler := webui.Handler()
	router.NotFound(func(w http.ResponseWriter, r *http.Request) {
		if webui.IsReservedPath(r.URL.Path) {
			writeWebUIGuardError(w, http.StatusNotFound, "NOT_FOUND", "not found")
			return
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
// recovery and the durable observation projection catch-up loop.
func (s *Server) Close() {
	if s == nil {
		return
	}
	if s.spawnSaga != nil {
		s.spawnSaga.Close()
	}
	if s.client != nil {
		s.client.Close()
	}
}

func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
