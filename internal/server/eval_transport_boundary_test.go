package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
)

type transportBoundaryRecorder struct {
	inner relay.ActorInvoker
	mu    sync.Mutex
	calls int
	req   int
	resp  int
	wait  time.Duration
	delay time.Duration
}

func (r *transportBoundaryRecorder) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	if actorType == "SpaceCatalogActor" && method == "GetCatalogSnapshot" {
		start := time.Now()
		raw, err := r.inner.InvokeActor(ctx, actorType, actorID, method, payload)
		elapsed := time.Since(start)
		r.mu.Lock()
		r.req += len(payload)
		r.resp += len(raw)
		r.wait += elapsed
		r.mu.Unlock()
		return raw, err
	}
	if actorType != "SpaceActor" || method != "QuerySpace" {
		return r.inner.InvokeActor(ctx, actorType, actorID, method, payload)
	}
	start := time.Now()
	if r.delay > 0 {
		select {
		case <-time.After(r.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	raw, err := r.inner.InvokeActor(ctx, actorType, actorID, method, payload)
	elapsed := time.Since(start)
	r.mu.Lock()
	r.calls++
	r.req += len(payload)
	r.resp += len(raw)
	r.wait += elapsed
	r.mu.Unlock()
	return raw, err
}

func (r *transportBoundaryRecorder) reset() {
	r.mu.Lock()
	r.calls, r.req, r.resp, r.wait = 0, 0, 0, 0
	r.mu.Unlock()
}

func (r *transportBoundaryRecorder) totals() (calls, req, resp int, wait time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls, r.req, r.resp, r.wait
}

func boundaryDo(
	t *testing.T,
	client *http.Client,
	baseURL, method, path string,
	headers map[string]string,
	body any,
	want int,
) []byte {
	t.Helper()
	rawBody, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req, err := http.NewRequestWithContext(
		context.Background(), method, baseURL+path, bytes.NewReader(rawBody),
	)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if resp.StatusCode != want {
		t.Fatalf("%s %s status=%d want=%d body=%s", method, path, resp.StatusCode, want, raw)
	}
	return raw
}

func boundaryOntologyTerms() []domain.TermDef {
	return []domain.TermDef{
		{
			Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive,
			OriginSpace: "/", Version: 1,
		},
		{
			Name: "flagged", Kind: domain.TermPredicate, Lifecycle: domain.LifecycleActive,
			OriginSpace: "/", Version: 1,
			Roles: []domain.RoleDef{{Name: "who", EntityKind: "person"}},
		},
		{
			Name: "vip", Kind: domain.TermPredicate, Lifecycle: domain.LifecycleActive,
			OriginSpace: "/", Version: 1,
			Roles: []domain.RoleDef{{Name: "who", EntityKind: "person"}},
		},
	}
}

func seedBoundaryEvalSpace(
	t *testing.T,
	cluster *actorhost.MemCluster,
	client *http.Client,
	baseURL string,
) {
	t.Helper()
	admin := map[string]string{
		HeaderPrincipalKind: string(protocol.PrincipalUser),
		HeaderIdentityID:    "user:admin",
	}
	boundaryDo(t, client, baseURL, http.MethodPost, "/api/v1/spaces", admin,
		map[string]any{"space_path": "/public"}, http.StatusCreated)
	boundaryDo(t, client, baseURL, http.MethodPost, "/api/v1/spaces/mutations", admin,
		map[string]any{
			"space_path": "/",
			"summary":    "boundary ontology",
			"mutation": domain.WriteMutation{
				Terms: boundaryOntologyTerms(),
				Rules: []domain.RuleDef{{
					ID: "rule-vip-boundary", MangleClause: "vip(X) :- flagged(X).",
					HeadPredicate: "vip", HeadArity: 1, Lifecycle: domain.LifecycleActive,
					OriginSpace: "/", Version: 1,
				}},
			},
		}, http.StatusOK)
	boundaryDo(t, client, baseURL, http.MethodPut, "/api/v1/spaces/imports", admin,
		map[string]any{
			"space_path": "/public",
			"imports":    []map[string]any{{"space_path": "/", "mode": "ONTOLOGY_AND_RULES"}},
		}, http.StatusOK)
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
	boundaryDo(t, client, baseURL, http.MethodPost, "/api/v1/spaces/mutations", admin,
		map[string]any{
			"space_path": "/public",
			"summary":    "boundary fact",
			"mutation": domain.WriteMutation{
				Observations: []domain.Observation{{
					ID: "obs-boundary", SpacePath: "/public", SourceID: "src-obs-boundary",
					SourceKind: domain.SourceDirectRecord, Excerpt: "excerpt", Author: author,
				}},
				Mentions: []domain.ScopedMention{{
					ID: "person:boundary", ObsID: "obs-boundary",
					EntityKind: "person", SurfaceText: "Boundary",
				}},
				Claims: []domain.Claim{{
					ID: "claim-boundary", ObsID: "obs-boundary", Predicate: "flagged",
					ArgMentionIDs: []string{"person:boundary"},
					Polarity:      domain.PolarityPositive, Author: author,
				}},
			},
		}, http.StatusOK)
	if err := cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
}

type boundaryEvalEnvelope struct {
	domain.UnionEvalResult
	CostMetrics EvalCostMetrics `json:"cost_metrics"`
}

func TestEvalTransportBoundaryReplyAccounting(t *testing.T) {
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	recorder := &transportBoundaryRecorder{inner: cluster.Invoker(), delay: 10 * time.Millisecond}
	srv, err := NewServer(recorder, Options{
		EvalTimeout: 80 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		httpServer.Close()
		if drainErr := cluster.WaitOutboxDrained(5 * time.Second); drainErr != nil {
			t.Errorf("WaitOutboxDrained: %v", drainErr)
		}
		if closeErr := cluster.Close(); closeErr != nil {
			t.Errorf("Close: %v", closeErr)
		}
	})
	client := httpServer.Client()
	seedBoundaryEvalSpace(t, cluster, client, httpServer.URL)
	recorder.reset()

	const localDecodeDelay = 400 * time.Millisecond
	var hookOnce sync.Once
	releaseHook := make(chan struct{})
	hookFinished := make(chan struct{})
	srv.coordinator.afterTransport = func() {
		hookOnce.Do(func() {
			defer close(hookFinished)
			select {
			case <-releaseHook:
			case <-time.After(2 * time.Second):
			}
		})
	}
	defer func() {
		close(releaseHook)
		select {
		case <-hookFinished:
		case <-time.After(time.Second):
		}
	}()

	admin := map[string]string{
		HeaderPrincipalKind: string(protocol.PrincipalUser),
		HeaderIdentityID:    "user:admin",
	}
	started := time.Now()
	raw := boundaryDo(t, client, httpServer.URL, http.MethodPost, "/api/v1/eval", admin,
		map[string]any{
			"mode":              "ROOTS",
			"viewer_space_path": "/public",
			"root_entity_ids":   []string{"person:boundary"},
		}, http.StatusOK)
	elapsed := time.Since(started)

	var env boundaryEvalEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode eval: %v body=%s", err, raw)
	}

	if env.Status != domain.EvalIncompleteBudgetExceeded || env.Publishable {
		t.Fatalf("expected non-publishable budget timeout, got %+v", env)
	}
	calls, reqBytes, respBytes, _ := recorder.totals()
	if calls != 1 {
		t.Fatalf("expected exactly one received SpaceActor reply before timeout, got calls=%d", calls)
	}
	if respBytes <= 0 {
		t.Fatalf("expected a valid reply with wire bytes, got resp=%d", respBytes)
	}
	if env.CostMetrics.PayloadBytes != reqBytes+respBytes {
		t.Fatalf("payload bytes=%d want req=%d+resp=%d", env.CostMetrics.PayloadBytes, reqBytes, respBytes)
	}
	if env.CostMetrics.ActorWaitMs < 3 {
		t.Fatalf("completed RPC wait missing from metrics: %+v", env.CostMetrics)
	}
	if env.CostMetrics.ActorWaitMs >= 100 {
		t.Fatalf("local decode delay counted as actor wait: %+v", env.CostMetrics)
	}
	if elapsed >= localDecodeDelay || env.CostMetrics.TotalElapsedMs >= localDecodeDelay.Milliseconds() {
		t.Fatalf("local decode delayed HTTP response: elapsed=%s metrics=%+v", elapsed, env.CostMetrics)
	}
}
