package server

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/search"
)

// Options configures the REST control-plane server.
type Options struct {
	Authenticator     PrincipalAuthenticator
	EventPollInterval time.Duration
	SearchBackend     search.ProjectionBackend
	EvalTimeout       time.Duration
	NibDelegator      domain.NibDelegator
	CollabStore       collab.Store
}

// Server hosts the L3 control-plane HTTP API.
type Server struct {
	handler     http.Handler
	coordinator *EvalCoordinator
}

// NewServer builds the HTTP control plane over relay.ActorInvoker.
func NewServer(invoker relay.ActorInvoker, opts Options) (*Server, error) {
	client, err := NewActorClient(invoker)
	if err != nil {
		return nil, err
	}
	coordinator := newEvalCoordinator(client, opts)
	handlers := newCatalogHandlers(client)
	spaces := newSpaceHandlers(client)
	graph := newGraphHandlers(client)
	graph.coordinator = coordinator
	events := newEventServer(client, opts.EventPollInterval)
	searchHandlers := newSearchHandlers(client, opts.SearchBackend)
	v2 := newV2Handlers(client, coordinator)
	wiki := newWikiHandlers(client, opts.CollabStore)
	inbox := newInboxHandlers(client, opts.CollabStore, wiki)
	router := chi.NewRouter()
	router.Get("/healthz", handleHealthz)
	router.Route("/api/v1", func(r chi.Router) {
		r.Use(PrincipalMiddleware(opts.Authenticator))
		r.Get("/catalog", handlers.handleGetCatalog)
		r.Post("/spaces", handlers.handleCreateSpace)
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
		r.Post("/entities/preview", graph.handlePreview)
		r.Get("/events/poll", events.handlePoll)
		r.Get("/events/stream", events.handleStream)
		r.Get("/ws", events.handleWebSocket)
		r.Get("/search", searchHandlers.handleSearch)
		r.Put("/spaces/visibility", v2.handleSetVisibility)
		r.Put("/spaces/imports", v2.handleSetImports)
		r.Post("/links", v2.handleProposePeerLink)
		r.Post("/links/{linkID}/modify", v2.handleModifyPeerLink)
		r.Post("/links/{linkID}/review", v2.handleReviewPeerLink)
		r.Post("/links/{linkID}/revoke", v2.handleRevokePeerLink)
		r.Post("/entities/move", v2.handleMoveEntity)
		r.Put("/entities/{entityID}/settings", v2.handleUpdateEntitySettings)
		r.Post("/eval", v2.handleEval)
		r.Post("/eval/revalidate", v2.handleRevalidate)
		r.Get("/wiki/proposals", wiki.handleListProposals)
		r.Post("/wiki/proposals/{proposalID}/review", wiki.handleReviewProposal)
		r.Get("/wiki/{entityID}", wiki.handleGetWiki)
		r.Put("/wiki/{entityID}", wiki.handlePutWiki)
		r.Get("/drafts", wiki.handleGetDrafts)
		r.Put("/drafts", wiki.handlePutDraft)
		r.Delete("/drafts", wiki.handleDeleteDraft)
	})
	return &Server{handler: router, coordinator: coordinator}, nil
}

// Handler returns the HTTP handler for the control-plane router.
func (s *Server) Handler() http.Handler {
	return s.handler
}

func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
