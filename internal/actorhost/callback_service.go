package actorhost

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dapr/go-sdk/actor"
	"github.com/dapr/go-sdk/actor/api"
	"github.com/dapr/go-sdk/actor/config"
	actorerr "github.com/dapr/go-sdk/actor/error"
	"github.com/dapr/go-sdk/service/common"
	"github.com/go-chi/chi/v5"
)

// hostCallbackService is the host-owned Dapr app callback service. It keeps
// actor discovery, dispatch, topic subscriptions, and admission gates scoped to
// one host session instead of the go-sdk process-global actor runtime.
type hostCallbackService struct {
	addr      string
	authToken string
	router    *chi.Mux

	runtime        *sessionActorRuntime
	relayAdmission *callbackAdmission
	actorAdmission *callbackAdmission

	mu            sync.Mutex
	subscriptions []*common.Subscription
	topicRoutes   map[string]struct{}

	serverMu   sync.Mutex
	httpServer *http.Server
	started    bool
}

func newHostCallbackServiceImpl(
	addr string,
	authToken string,
	provider daprClientProvider,
	relayAdmission *callbackAdmission,
	actorAdmission *callbackAdmission,
) *hostCallbackService {
	service := &hostCallbackService{
		addr:           addr,
		authToken:      authToken,
		runtime:        newSessionActorRuntime(provider),
		relayAdmission: relayAdmission,
		actorAdmission: actorAdmission,
		topicRoutes:    make(map[string]struct{}),
	}
	router := chi.NewRouter()
	router.Use(callbackAuthMiddleware(authToken))
	router.Use(service.admissionMiddleware)
	router.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	router.Get("/dapr/config", service.handleActorConfig)
	router.Get("/dapr/subscribe", service.handleSubscribe)
	router.Put("/actors/{actorType}/{actorId}/method/remind/{reminderName}", service.handleActorReminder)
	router.Put("/actors/{actorType}/{actorId}/method/timer/{timerName}", service.handleActorTimer)
	router.Put("/actors/{actorType}/{actorId}/method/{methodName}", service.handleActorMethod)
	router.Delete("/actors/{actorType}/{actorId}", service.handleActorDeactivate)
	service.router = router
	return service
}

func (s *hostCallbackService) RegisterActorImplFactory(f actor.Factory, opts ...config.Option) {
	if f == nil {
		return
	}
	s.RegisterActorImplFactoryContext(func() actor.ServerContext {
		server := f()
		if server == nil {
			return nil
		}
		return server.WithContext()
	}, opts...)
}

func (s *hostCallbackService) RegisterActorImplFactoryContext(f actor.FactoryContext, opts ...config.Option) {
	if s == nil || s.runtime == nil {
		return
	}
	s.runtime.register(f, opts...)
}

func (s *hostCallbackService) AddTopicEventHandler(sub *common.Subscription, fn common.TopicEventHandler) error {
	if fn == nil {
		return errors.New("topic handler required")
	}
	return s.AddTopicEventSubscriber(sub, fn)
}

func (s *hostCallbackService) AddTopicEventSubscriber(sub *common.Subscription, subscriber common.TopicEventSubscriber) error {
	if sub == nil {
		return errors.New("subscription required")
	}
	if subscriber == nil {
		return errors.New("topic subscriber required")
	}
	if strings.TrimSpace(sub.Route) == "" {
		return errors.New("handler route name")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.topicRoutes[sub.Route]; exists {
		return fmt.Errorf("actorhost: topic route %q is already registered", sub.Route)
	}
	s.topicRoutes[sub.Route] = struct{}{}
	s.subscriptions = append(s.subscriptions, sub)
	s.router.Handle(sub.Route, s.topicHandler(sub, subscriber))
	return nil
}

func (s *hostCallbackService) AddHealthCheckHandler(string, common.HealthCheckHandler) error {
	return errors.New("actorhost: health check handlers are not supported on the host callback service")
}

func (s *hostCallbackService) AddServiceInvocationHandler(string, common.ServiceInvocationHandler) error {
	return errors.New("actorhost: service invocation handlers are not supported on the host callback service")
}

func (s *hostCallbackService) AddBindingInvocationHandler(string, common.BindingInvocationHandler) error {
	return errors.New("actorhost: binding handlers are not supported on the host callback service")
}

func (s *hostCallbackService) AddJobEventHandler(string, common.JobEventHandler) error {
	return errors.New("actorhost: job handlers are not supported on the host callback service")
}

func (s *hostCallbackService) Start() error {
	s.serverMu.Lock()
	if s.started {
		s.serverMu.Unlock()
		return errors.New("actorhost: callback service already started")
	}
	s.started = true
	server := &http.Server{
		Addr:              s.addr,
		Handler:           s.router,
		ReadHeaderTimeout: 5 * time.Second,
	}
	s.httpServer = server
	s.serverMu.Unlock()
	return server.ListenAndServe()
}

func (s *hostCallbackService) Stop() error {
	s.serverMu.Lock()
	server := s.httpServer
	s.serverMu.Unlock()
	if server == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return server.Shutdown(ctx)
}

func (s *hostCallbackService) GracefulStop() error {
	return s.Stop()
}

func (s *hostCallbackService) isTopicRoute(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.topicRoutes[path]
	return ok
}

func (s *hostCallbackService) admissionMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/actors/"):
			admitCallbackHTTP(w, r, next, s.actorAdmission)
		case s.isTopicRoute(r.URL.Path):
			admitCallbackHTTP(w, r, next, s.relayAdmission)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func admitCallbackHTTP(w http.ResponseWriter, r *http.Request, next http.Handler, gate *callbackAdmission) {
	if gate == nil {
		next.ServeHTTP(w, r)
		return
	}
	release, admitted := gate.admit()
	if !admitted {
		w.Header().Set("Retry-After", "1")
		if strings.HasPrefix(r.URL.Path, "/actors/") {
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(common.SubscriptionResponse{
			Status: common.SubscriptionResponseStatusRetry,
		})
		return
	}
	defer release()
	next.ServeHTTP(w, r)
}

func (s *hostCallbackService) handleActorConfig(w http.ResponseWriter, _ *http.Request) {
	data, err := json.Marshal(api.ActorRuntimeConfig{
		RegisteredActorTypes: s.runtime.registeredTypes(),
	})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *hostCallbackService) handleSubscribe(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	subs := make([]*common.Subscription, len(s.subscriptions))
	copy(subs, s.subscriptions)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(subs)
}

func (s *hostCallbackService) handleActorMethod(w http.ResponseWriter, r *http.Request) {
	actorType := chi.URLParam(r, "actorType")
	actorID := chi.URLParam(r, "actorId")
	methodName := chi.URLParam(r, "methodName")
	reqData, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	rspData, aerr := s.runtime.invokeActorMethod(r.Context(), actorType, actorID, methodName, reqData)
	if aerr == actorerr.ErrActorTypeNotFound {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if aerr != actorerr.Success {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(rspData) //nolint:gosec // G705: actor method responses are serialized protocol JSON, not HTML
}

func (s *hostCallbackService) handleActorDeactivate(w http.ResponseWriter, r *http.Request) {
	actorType := chi.URLParam(r, "actorType")
	actorID := chi.URLParam(r, "actorId")
	aerr := s.runtime.deactivate(actorType, actorID)
	if aerr == actorerr.ErrActorTypeNotFound || aerr == actorerr.ErrActorIDNotFound {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if aerr != actorerr.Success {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *hostCallbackService) handleActorReminder(w http.ResponseWriter, r *http.Request) {
	actorType := chi.URLParam(r, "actorType")
	actorID := chi.URLParam(r, "actorId")
	reminderName := chi.URLParam(r, "reminderName")
	reqData, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	aerr := s.runtime.invokeReminder(r.Context(), actorType, actorID, reminderName, reqData)
	if aerr == actorerr.ErrActorTypeNotFound {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if aerr != actorerr.Success {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *hostCallbackService) handleActorTimer(w http.ResponseWriter, r *http.Request) {
	actorType := chi.URLParam(r, "actorType")
	actorID := chi.URLParam(r, "actorId")
	timerName := chi.URLParam(r, "timerName")
	reqData, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	aerr := s.runtime.invokeTimer(r.Context(), actorType, actorID, timerName, reqData)
	if aerr == actorerr.ErrActorTypeNotFound {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if aerr != actorerr.Success {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *hostCallbackService) deactivateSessionActor(_ context.Context, actorType, actorID string) actorerr.ActorErr {
	return s.runtime.deactivate(actorType, actorID)
}

type topicEventJSON struct {
	ID              string          `json:"id"`
	SpecVersion     string          `json:"specversion"`
	Type            string          `json:"type"`
	Source          string          `json:"source"`
	DataContentType string          `json:"datacontenttype"`
	Data            json.RawMessage `json:"data"`
	DataBase64      string          `json:"data_base64,omitempty"`
	Subject         string          `json:"subject"`
	Topic           string          `json:"topic"`
	PubsubName      string          `json:"pubsubname"`
	TraceID         string          `json:"traceid"`
	TraceParent     string          `json:"traceparent"`
}

func (in topicEventJSON) getData() (any, []byte) {
	var (
		err error
		v   any
	)
	if len(in.Data) > 0 {
		rawData := []byte(in.Data)
		data := any(rawData)
		if err = json.Unmarshal(rawData, &v); err == nil {
			data = v
			if str, ok := v.(string); ok {
				var vString any
				var decoded []byte
				if err = json.Unmarshal([]byte(str), &vString); err == nil {
					data = vString
				} else if decoded, err = base64.StdEncoding.DecodeString(str); err == nil {
					var vBase64 any
					if err = json.Unmarshal(decoded, &vBase64); err == nil {
						data = vBase64
					}
				}
			}
		}
		return data, rawData
	}
	if in.DataBase64 != "" {
		rawData, err := base64.StdEncoding.DecodeString(in.DataBase64)
		if err == nil {
			data := any(rawData)
			if in.DataContentType == "application/json" {
				var v any
				if err = json.Unmarshal(rawData, &v); err == nil {
					data = v
				}
			}
			return data, rawData
		}
	}
	return nil, nil
}

func (s *hostCallbackService) topicHandler(sub *common.Subscription, subscriber common.TopicEventSubscriber) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "POST,OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "authorization, origin, content-type, accept")
			w.Header().Set("Allow", "POST,OPTIONS")
			return
		}
		var body []byte
		var err error
		if r.Body != nil {
			body, err = io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusSeeOther)
				return
			}
		}
		if len(body) == 0 {
			http.Error(w, "nil content", http.StatusSeeOther)
			return
		}
		var in topicEventJSON
		if err = json.Unmarshal(body, &in); err != nil {
			http.Error(w, err.Error(), http.StatusSeeOther)
			return
		}
		if in.PubsubName == "" {
			in.PubsubName = sub.PubsubName
		}
		if in.Topic == "" {
			in.Topic = sub.Topic
		}
		data, rawData := in.getData()
		event := common.TopicEvent{
			ID:              in.ID,
			SpecVersion:     in.SpecVersion,
			Type:            in.Type,
			Source:          in.Source,
			DataContentType: in.DataContentType,
			Data:            data,
			RawData:         rawData,
			DataBase64:      in.DataBase64,
			Subject:         in.Subject,
			PubsubName:      in.PubsubName,
			Topic:           in.Topic,
			Metadata:        customTopicMetadata(r),
			TraceID:         in.TraceID,
			TraceParent:     in.TraceParent,
		}
		retry, handleErr := subscriber.Handle(r.Context(), &event)
		status := common.SubscriptionResponseStatusSuccess
		if handleErr != nil {
			if retry {
				status = common.SubscriptionResponseStatusRetry
			} else {
				status = common.SubscriptionResponseStatusDrop
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(common.SubscriptionResponse{Status: status})
	})
}

func customTopicMetadata(r *http.Request) map[string]string {
	metadata := make(map[string]string)
	for key, values := range r.Header {
		if strings.HasPrefix(strings.ToLower(key), "metadata.") && len(values) > 0 {
			metadata[key[9:]] = values[0]
		}
	}
	return metadata
}
