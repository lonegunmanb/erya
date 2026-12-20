package server

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/relay"
)

// Options configures the REST control-plane server.
type Options struct {
	Authenticator PrincipalAuthenticator
}

// Server hosts the L3 control-plane HTTP API.
type Server struct {
	handler http.Handler
}

// NewServer builds the HTTP control plane over relay.ActorInvoker.
func NewServer(invoker relay.ActorInvoker, opts Options) (*Server, error) {
	client, err := NewActorClient(invoker)
	if err != nil {
		return nil, err
	}
	handlers := newCatalogHandlers(client)
	spaceHandlers := newSpaceHandlers(client)
	graphHandlers := newGraphHandlers(client)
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
		r.Post("/symlinks", handlers.handleRegisterSymlink)
		r.Delete("/symlinks/{linkID}", handlers.handleUnlinkSymlink)
		r.Post("/spaces/mutations", spaceHandlers.handleApplyMutation)
		r.Post("/spaces/pending/{pendingID}/review", spaceHandlers.handleReviewPending)
		r.Post("/spaces/rollback-bot", spaceHandlers.handleRollbackBot)
		r.Post("/spaces/query", spaceHandlers.handleQuerySpace)
		r.Post("/spaces/hoist", spaceHandlers.handleHoist)
		r.Post("/entities/preview", graphHandlers.handlePreviewEntityGraph)
	})
	return &Server{handler: router}, nil
}

// Handler returns the HTTP handler for the control-plane router.
func (s *Server) Handler() http.Handler {
	return s.handler
}

func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
