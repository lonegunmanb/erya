package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/server"
)

func TestQC011_FreshCacheColdPreviewHydratesDurableProjectionWithoutRawState(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	api1 := newStage6APIWithOptions(t, server.Options{
		StateDir:       stateDir,
		BootstrapAdmin: "user:admin",
	})
	admin := adminHeaders()
	const spacePath, entityID = "/media", "person:durable-preview"
	stage6Setup(t, api1, spacePath)
	mutation := v2FactMutation(spacePath, "obs-durable", "claim-durable", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "持久化证据"))
	obs := &mutation.Observations[0]
	obs.Title = "Durable Title"
	obs.BlobID = "durable-blob"
	obs.ExternalURL = "https://example.test/durable"
	obs.MediaCategory = domain.MediaAudio
	obs.Timestamps = []domain.MediaTimestamp{{Label: "start", OffsetSec: 0}, {Label: "quote", OffsetSec: 4}}
	v2ApplyMutation(t, api1, admin, spacePath, "record durable media", mutation, http.StatusOK)

	projectionPath := server.ObservationProjectionPathForTest(stateDir)
	if _, err := os.Stat(projectionPath); err != nil {
		t.Fatalf("durable projection was not persisted: %v", err)
	}

	// Simulate a fresh API process by dropping every in-memory projection cache.
	server.EvictObservationProjectionForStateDirForTest(t, stateDir)
	counter := &rawStateCountingInvoker{inner: api1.cluster.Invoker()}
	srv2, err := server.NewServer(counter, server.Options{
		EventPollInterval: 5 * time.Millisecond,
		StateDir:          stateDir,
		BootstrapAdmin:    "user:admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv2.Close)
	api2 := &testAPI{cluster: api1.cluster, handler: srv2.Handler()}
	status, raw := api2.do(t, http.MethodPost, "/api/v1/entities/preview", admin, domain.GraphPreviewReq{EntityID: entityID})
	if status != http.StatusOK {
		t.Fatalf("fresh-cache preview status = %d: %s", status, raw)
	}
	preview := stage6Decode[domain.GraphPreviewResp](t, raw)
	for _, node := range preview.Observations {
		if node.ClaimID == "claim-durable" && node.SpacePath == spacePath {
			if node.Title != obs.Title || node.BlobID != obs.BlobID || node.ExternalURL != obs.ExternalURL ||
				node.MediaCategory != obs.MediaCategory || !slices.Equal(node.Timestamps, obs.Timestamps) {
				t.Fatalf("fresh-cache preview lost durable media: %+v", node)
			}
			if got := counter.rawStateCount(); got != 0 {
				t.Fatalf("fresh-cache preview issued %d RAW_STATE reads, want 0", got)
			}
			return
		}
	}
	t.Fatalf("fresh-cache preview missing claim source: %s", raw)
}

func TestQC011_MissingProjectionCatchesUpOutsidePreview(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	api1 := newStage6APIWithOptions(t, server.Options{
		StateDir:       stateDir,
		BootstrapAdmin: "user:admin",
	})
	admin := adminHeaders()
	const spacePath, entityID = "/media", "person:catchup-preview"
	stage6Setup(t, api1, spacePath)
	mutation := v2FactMutation(spacePath, "obs-catchup", "claim-catchup", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "重建证据"))
	obs := &mutation.Observations[0]
	obs.Title = "Catchup Title"
	obs.BlobID = "catchup-blob"
	obs.ExternalURL = "https://example.test/catchup"
	obs.MediaCategory = domain.MediaImage
	obs.Timestamps = []domain.MediaTimestamp{{Label: "shot", OffsetSec: 7}}
	v2ApplyMutation(t, api1, admin, spacePath, "record catchup media", mutation, http.StatusOK)

	projectionPath := server.ObservationProjectionPathForTest(stateDir)
	if err := os.Remove(projectionPath); err != nil {
		t.Fatalf("remove durable projection: %v", err)
	}
	server.EvictObservationProjectionForStateDirForTest(t, stateDir)

	counter := &rawStateCountingInvoker{inner: api1.cluster.Invoker()}
	srv2, err := server.NewServer(counter, server.Options{
		EventPollInterval: 5 * time.Millisecond,
		StateDir:          stateDir,
		BootstrapAdmin:    "user:admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv2.Close)
	api2 := &testAPI{cluster: api1.cluster, handler: srv2.Handler()}
	before := counter.rawStateCount()
	status, raw := api2.do(t, http.MethodPost, "/api/v1/entities/preview", admin, domain.GraphPreviewReq{EntityID: entityID})
	if status != http.StatusOK {
		t.Fatalf("catchup preview status = %d: %s", status, raw)
	}
	if delta := counter.rawStateCount() - before; delta != 0 {
		t.Fatalf("catchup preview issued %d RAW_STATE reads, want 0", delta)
	}
	preview := stage6Decode[domain.GraphPreviewResp](t, raw)
	for _, node := range preview.Observations {
		if node.ClaimID == "claim-catchup" && node.SpacePath == spacePath {
			if node.Title != obs.Title || node.BlobID != obs.BlobID || node.ExternalURL != obs.ExternalURL ||
				node.MediaCategory != obs.MediaCategory || !slices.Equal(node.Timestamps, obs.Timestamps) {
				t.Fatalf("catchup preview lost media: %+v", node)
			}
			return
		}
	}
	t.Fatalf("catchup preview missing claim source: %s", raw)
}

func TestQC012_ConcurrentReplayDeliveryOrderKeepsFirstCommittedMedia(t *testing.T) {
	t.Parallel()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cluster.WaitOutboxDrained(4 * time.Second); err != nil {
			t.Error(err)
		}
		if err := cluster.Close(); err != nil {
			t.Error(err)
		}
	})
	const (
		spacePath, entityID = "/media", "person:order-media"
		firstSummary        = "original commit"
		retrySummary        = "retry replay"
	)
	wrapper := newOrderedDeliveryInvoker(cluster.Invoker(), firstSummary, retrySummary)
	srv, err := server.NewServer(wrapper, server.Options{EventPollInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	api := &testAPI{cluster: cluster, handler: srv.Handler()}
	admin := adminHeaders()
	stage6Setup(t, api, spacePath)

	first := v2FactMutation(spacePath, "obs-order", "claim-order", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "顺序证据"))
	firstObs := &first.Observations[0]
	firstObs.Title = "First media"
	firstObs.BlobID = "first-blob"
	firstObs.ExternalURL = "https://example.test/first"
	firstObs.MediaCategory = domain.MediaAudio
	firstObs.Timestamps = []domain.MediaTimestamp{{Label: "first", OffsetSec: 1}}

	retry := v2FactMutation(spacePath, "obs-order", "claim-order", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "顺序证据"))
	retryObs := &retry.Observations[0]
	retryObs.Title = "Retry media"
	retryObs.BlobID = "retry-blob"
	retryObs.ExternalURL = "https://example.test/retry"
	retryObs.MediaCategory = domain.MediaVideo
	retryObs.Timestamps = []domain.MediaTimestamp{{Label: "retry", OffsetSec: 99}}

	wrapper.arm()
	firstCh, err := asyncMutation(api, admin, map[string]any{
		"space_path": spacePath, "summary": firstSummary, "mutation": first,
	})
	if err != nil {
		t.Fatal(err)
	}
	retryCh, err := asyncMutation(api, admin, map[string]any{
		"space_path": spacePath, "summary": retrySummary, "mutation": retry,
	})
	if err != nil {
		t.Fatal(err)
	}

	// The retry response reaches the facade first even though the original
	// mutation committed first in the actor.
	<-wrapper.retryCommitted
	close(wrapper.releaseRetry)
	retryResult := <-retryCh
	if retryResult.status != http.StatusOK {
		t.Fatalf("retry mutation status = %d: %s", retryResult.status, retryResult.body)
	}
	close(wrapper.releaseFirst)
	firstResult := <-firstCh
	if firstResult.status != http.StatusOK {
		t.Fatalf("original mutation status = %d: %s", firstResult.status, firstResult.body)
	}
	waitEventsOutboxDrained(t, api)

	status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", admin, domain.GraphPreviewReq{EntityID: entityID})
	if status != http.StatusOK {
		t.Fatalf("preview status = %d: %s", status, raw)
	}
	preview := stage6Decode[domain.GraphPreviewResp](t, raw)
	for _, node := range preview.Observations {
		if node.ClaimID == "claim-order" && node.SpacePath == spacePath {
			if node.Title != firstObs.Title || node.BlobID != firstObs.BlobID ||
				node.ExternalURL != firstObs.ExternalURL || node.MediaCategory != firstObs.MediaCategory ||
				!slices.Equal(node.Timestamps, firstObs.Timestamps) {
				t.Fatalf("out-of-order replay delivery replaced authoritative media: %+v", node)
			}
			return
		}
	}
	t.Fatalf("preview missing claim source: %s", raw)
}

func TestQC023_TwoIndependentBackendsDoNotLeakProjectedMedia(t *testing.T) {
	t.Parallel()
	admin := adminHeaders()
	const spacePath, entityID = "/media", "person:shared-backend"

	api1, _ := newCountingStage6API(t)
	stage6Setup(t, api1, spacePath)
	first := v2FactMutation(spacePath, "obs-shared", "claim-shared", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "共享证据"))
	firstObs := &first.Observations[0]
	firstObs.Title = "First backend media"
	firstObs.BlobID = "first-backend-blob"
	firstObs.ExternalURL = "https://example.test/backend-one"
	firstObs.MediaCategory = domain.MediaAudio
	firstObs.Timestamps = []domain.MediaTimestamp{{Label: "one", OffsetSec: 1}}
	v2ApplyMutation(t, api1, admin, spacePath, "first backend media", first, http.StatusOK)

	cluster2, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cluster2.WaitOutboxDrained(4 * time.Second); err != nil {
			t.Error(err)
		}
		if err := cluster2.Close(); err != nil {
			t.Error(err)
		}
	})
	srv2, err := server.NewServer(cluster2.Invoker(), server.Options{EventPollInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	api2 := &testAPI{cluster: cluster2, handler: srv2.Handler()}
	stage6Setup(t, api2, spacePath)

	second := v2FactMutation(spacePath, "obs-shared", "claim-shared", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "共享证据"))
	secondObs := &second.Observations[0]
	secondObs.Title = "Second backend media"
	secondObs.BlobID = "second-backend-blob"
	secondObs.ExternalURL = "https://example.test/backend-two"
	secondObs.MediaCategory = domain.MediaVideo
	secondObs.Timestamps = []domain.MediaTimestamp{{Label: "two", OffsetSec: 2}}

	// Commit directly through the second backend's actor invoker so the API
	// server's projection for that backend has never observed this mutation.
	directClient, err := server.NewActorClient(cluster2.Invoker())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	snap, err := directClient.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &adminPrincipal})
	if err != nil {
		t.Fatalf("second backend catalog snapshot: %v", err)
	}
	ontos, err := directClient.CollectImportedOntologies(ctx, snap.Catalog, adminPrincipal, spacePath)
	if err != nil {
		t.Fatalf("second backend ontologies: %v", err)
	}
	applyReq := space.ApplyMutationReq{
		SpacePath:          spacePath,
		Catalog:            snap.Catalog,
		AncestorOntologies: ontos,
		Principal:          adminPrincipal,
		Summary:            "second backend direct commit",
		Mutation:           second,
	}
	payload, err := json.Marshal(applyReq)
	if err != nil {
		t.Fatal(err)
	}
	rawResp, err := cluster2.Invoker().InvokeActor(ctx, "SpaceActor", spacePath, "ApplyMutation", payload)
	if err != nil {
		t.Fatalf("second backend direct apply: %v", err)
	}
	var applyResp space.ApplyMutationResp
	if err := json.Unmarshal(rawResp, &applyResp); err != nil {
		t.Fatalf("decode direct apply response: %v", err)
	}
	if !applyResp.Accepted || applyResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("second backend direct apply not committed: %+v", applyResp.Result)
	}
	waitEventsOutboxDrained(t, api2)

	status, raw := api2.do(t, http.MethodPost, "/api/v1/entities/preview", admin, domain.GraphPreviewReq{EntityID: entityID})
	if status != http.StatusOK {
		t.Fatalf("second backend preview status = %d: %s", status, raw)
	}
	preview := stage6Decode[domain.GraphPreviewResp](t, raw)
	found := false
	for _, node := range preview.Observations {
		if node.ClaimID == "claim-shared" && node.SpacePath == spacePath {
			found = true
			if node.Title == firstObs.Title || node.BlobID == firstObs.BlobID ||
				node.ExternalURL == firstObs.ExternalURL || node.MediaCategory == firstObs.MediaCategory ||
				strings.Contains(node.Title, "First backend") {
				t.Fatalf("second backend preview leaked first backend media: %+v", node)
			}
		}
	}
	if !found {
		t.Fatalf("second backend preview missing claim source: %s", raw)
	}

	status, raw = api1.do(t, http.MethodPost, "/api/v1/entities/preview", admin, domain.GraphPreviewReq{EntityID: entityID})
	if status != http.StatusOK {
		t.Fatalf("first backend preview status = %d: %s", status, raw)
	}
	firstPreview := stage6Decode[domain.GraphPreviewResp](t, raw)
	for _, node := range firstPreview.Observations {
		if node.ClaimID == "claim-shared" && node.SpacePath == spacePath {
			if node.Title != firstObs.Title || node.BlobID != firstObs.BlobID {
				t.Fatalf("first backend preview lost its own media: %+v", node)
			}
			return
		}
	}
	t.Fatalf("first backend preview missing claim source: %s", raw)
}

type mutationResult struct {
	status int
	body   []byte
}

func asyncMutation(
	api *testAPI,
	headers map[string]string,
	body map[string]any,
) (<-chan mutationResult, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	ch := make(chan mutationResult, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/spaces/mutations", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		api.handler.ServeHTTP(w, req)
		ch <- mutationResult{status: w.Code, body: w.Body.Bytes()}
	}()
	return ch, nil
}

type orderedDeliveryInvoker struct {
	inner        relay.ActorInvoker
	firstSummary string
	retrySummary string

	mu        sync.Mutex
	armed     bool
	rawStates int
	once      *sync.Once

	rawReady       chan struct{}
	firstCommitted chan struct{}
	retryCommitted chan struct{}
	releaseRetry   chan struct{}
	releaseFirst   chan struct{}
}

func newOrderedDeliveryInvoker(inner relay.ActorInvoker, firstSummary, retrySummary string) *orderedDeliveryInvoker {
	return &orderedDeliveryInvoker{
		inner:        inner,
		firstSummary: firstSummary,
		retrySummary: retrySummary,
	}
}

func (c *orderedDeliveryInvoker) arm() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.armed = true
	c.rawStates = 0
	c.once = &sync.Once{}
	c.rawReady = make(chan struct{})
	c.firstCommitted = make(chan struct{})
	c.retryCommitted = make(chan struct{})
	c.releaseRetry = make(chan struct{})
	c.releaseFirst = make(chan struct{})
}

func (c *orderedDeliveryInvoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	c.mu.Lock()
	armed := c.armed
	c.mu.Unlock()
	if armed && method == "QuerySpace" && bytes.Contains(payload, []byte("RAW_STATE")) {
		c.mu.Lock()
		c.rawStates++
		if c.rawStates >= 2 {
			c.once.Do(func() { close(c.rawReady) })
		}
		c.mu.Unlock()
	}
	if armed && method == "ApplyMutation" {
		if bytes.Contains(payload, []byte(c.firstSummary)) {
			<-c.rawReady
			raw, err := c.inner.InvokeActor(ctx, actorType, actorID, method, payload)
			close(c.firstCommitted)
			<-c.retryCommitted
			<-c.releaseFirst
			return raw, err
		}
		if bytes.Contains(payload, []byte(c.retrySummary)) {
			<-c.firstCommitted
			raw, err := c.inner.InvokeActor(ctx, actorType, actorID, method, payload)
			close(c.retryCommitted)
			<-c.releaseRetry
			return raw, err
		}
	}
	return c.inner.InvokeActor(ctx, actorType, actorID, method, payload)
}
