package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/server"
)

func TestQC011_MissedReplyReconciledOnRestartWithoutPreviewRawState(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	api1 := newStage6APIWithOptions(t, server.Options{
		StateDir:       stateDir,
		BootstrapAdmin: "user:admin",
	})
	admin := adminHeaders()
	const (
		spacePath, entityID = "/media", "person:missed-reply"
		missedObs           = "obs-missed"
		missedClaim         = "claim-missed"
	)
	stage6Setup(t, api1, spacePath)
	first := v2FactMutation(spacePath, "obs-initial", "claim-initial", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person("person:initial-media", "初始证据"))
	v2ApplyMutation(t, api1, admin, spacePath, "record initial media", first, http.StatusOK)

	missed := v2FactMutation(spacePath, missedObs, missedClaim, "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "丢失回包证据"))
	missedObsPayload := &missed.Observations[0]
	missedObsPayload.Title = "Missed Reply Title"
	missedObsPayload.BlobID = "missed-reply-blob"
	missedObsPayload.ExternalURL = "https://example.test/missed"
	missedObsPayload.MediaCategory = domain.MediaAudio
	missedObsPayload.Timestamps = []domain.MediaTimestamp{{Label: "missed", OffsetSec: 9}}
	directCommitMutation(t, api1.cluster, adminPrincipal, spacePath, "lost reply commit", missed)
	waitEventsOutboxDrained(t, api1)

	// The durable projection still exists but predates the lost-reply commit.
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
		t.Fatalf("restart preview status = %d: %s", status, raw)
	}
	if delta := counter.rawStateCount() - before; delta != 0 {
		t.Fatalf("restart preview issued %d RAW_STATE reads, want 0", delta)
	}
	preview := stage6Decode[domain.GraphPreviewResp](t, raw)
	for _, node := range preview.Observations {
		if node.ClaimID == missedClaim && node.SpacePath == spacePath {
			if node.Title != missedObsPayload.Title || node.BlobID != missedObsPayload.BlobID ||
				node.ExternalURL != missedObsPayload.ExternalURL ||
				node.MediaCategory != missedObsPayload.MediaCategory ||
				!slices.Equal(node.Timestamps, missedObsPayload.Timestamps) {
				t.Fatalf("restart preview lost missed-reply media: %+v", node)
			}
			return
		}
	}
	t.Fatalf("restart preview missing missed-reply claim source: %s", raw)
}

func TestQC012_DistinctCommitsOutOfOrderDeliveryKeepsBothMedia(t *testing.T) {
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
		spacePath = "/media"
		entityA   = "person:order-a"
		entityB   = "person:order-b"
		summaryA  = "distinct commit A"
		summaryB  = "distinct commit B"
		obsA      = "obs-a"
		obsB      = "obs-b"
		claimA    = "claim-a"
		claimB    = "claim-b"
	)
	wrapper := newDistinctOutOfOrderInvoker(cluster.Invoker(), summaryA, summaryB)
	srv, err := server.NewServer(wrapper, server.Options{EventPollInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	api := &testAPI{cluster: cluster, handler: srv.Handler()}
	admin := adminHeaders()
	stage6Setup(t, api, spacePath)

	mutationA := v2FactMutation(spacePath, obsA, claimA, "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityA, "顺序证据A"))
	obsPayloadA := &mutationA.Observations[0]
	obsPayloadA.Title = "Distinct A media"
	obsPayloadA.BlobID = "distinct-a-blob"
	obsPayloadA.ExternalURL = "https://example.test/distinct-a"
	obsPayloadA.MediaCategory = domain.MediaAudio
	obsPayloadA.Timestamps = []domain.MediaTimestamp{{Label: "a", OffsetSec: 1}}

	mutationB := v2FactMutation(spacePath, obsB, claimB, "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityB, "顺序证据B"))
	obsPayloadB := &mutationB.Observations[0]
	obsPayloadB.Title = "Distinct B media"
	obsPayloadB.BlobID = "distinct-b-blob"
	obsPayloadB.ExternalURL = "https://example.test/distinct-b"
	obsPayloadB.MediaCategory = domain.MediaVideo
	obsPayloadB.Timestamps = []domain.MediaTimestamp{{Label: "b", OffsetSec: 2}}

	wrapper.arm()
	chA, err := asyncMutation(api, admin, map[string]any{
		"space_path": spacePath, "summary": summaryA, "mutation": mutationA,
	})
	if err != nil {
		t.Fatal(err)
	}
	chB, err := asyncMutation(api, admin, map[string]any{
		"space_path": spacePath, "summary": summaryB, "mutation": mutationB,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Both preflight reads finish before either commit; B's successful reply
	// reaches the facade first while A committed earlier.
	resultB := <-chB
	if resultB.status != http.StatusOK {
		t.Fatalf("mutation B status = %d: %s", resultB.status, resultB.body)
	}
	close(wrapper.releaseA)
	resultA := <-chA
	if resultA.status != http.StatusOK {
		t.Fatalf("mutation A status = %d: %s", resultA.status, resultA.body)
	}
	waitEventsOutboxDrained(t, api)

	assertPreviewMedia := func(entityID, claimID string, want *domain.Observation) {
		t.Helper()
		status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", admin,
			domain.GraphPreviewReq{EntityID: entityID})
		if status != http.StatusOK {
			t.Fatalf("preview %s status = %d: %s", entityID, status, raw)
		}
		preview := stage6Decode[domain.GraphPreviewResp](t, raw)
		for _, node := range preview.Observations {
			if node.ClaimID == claimID && node.SpacePath == spacePath {
				if node.Title != want.Title || node.BlobID != want.BlobID ||
					node.ExternalURL != want.ExternalURL ||
					node.MediaCategory != want.MediaCategory ||
					!slices.Equal(node.Timestamps, want.Timestamps) {
					t.Fatalf("preview %s lost committed media: %+v", entityID, node)
				}
				return
			}
		}
		t.Fatalf("preview %s missing claim source: %s", entityID, raw)
	}
	assertPreviewMedia(entityA, claimA, obsPayloadA)
	assertPreviewMedia(entityB, claimB, obsPayloadB)
}

func TestQC023_ReusedStateDirIndependentBackendDoesNotReuseProjection(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	admin := adminHeaders()
	const spacePath, entityID = "/media", "person:reused-state-dir"

	api1 := newStage6APIWithOptions(t, server.Options{
		StateDir:       stateDir,
		BootstrapAdmin: "user:admin",
	})
	stage6Setup(t, api1, spacePath)
	first := v2FactMutation(spacePath, "obs-reused", "claim-reused", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "复用目录证据"))
	firstObs := &first.Observations[0]
	firstObs.Title = "First backend media"
	firstObs.BlobID = "first-backend-blob"
	firstObs.ExternalURL = "https://example.test/backend-one"
	firstObs.MediaCategory = domain.MediaAudio
	firstObs.Timestamps = []domain.MediaTimestamp{{Label: "one", OffsetSec: 1}}
	v2ApplyMutation(t, api1, admin, spacePath, "first backend media", first, http.StatusOK)

	// Simulate a fresh process against a new independent backend reusing the
	// same state directory.
	server.EvictObservationProjectionForStateDirForTest(t, stateDir)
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
	srv2, err := server.NewServer(cluster2.Invoker(), server.Options{
		EventPollInterval: 5 * time.Millisecond,
		StateDir:          stateDir,
		BootstrapAdmin:    "user:admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv2.Close)
	api2 := &testAPI{cluster: cluster2, handler: srv2.Handler()}
	stage6Setup(t, api2, spacePath)
	second := v2FactMutation(spacePath, "obs-reused", "claim-reused", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "复用目录证据"))
	secondObs := &second.Observations[0]
	secondObs.Title = "Second backend media"
	secondObs.BlobID = "second-backend-blob"
	secondObs.ExternalURL = "https://example.test/backend-two"
	secondObs.MediaCategory = domain.MediaVideo
	secondObs.Timestamps = []domain.MediaTimestamp{{Label: "two", OffsetSec: 2}}
	v2ApplyMutation(t, api2, admin, spacePath, "second backend media", second, http.StatusOK)
	waitEventsOutboxDrained(t, api2)

	status, raw := api2.do(t, http.MethodPost, "/api/v1/entities/preview", admin,
		domain.GraphPreviewReq{EntityID: entityID})
	if status != http.StatusOK {
		t.Fatalf("second backend preview status = %d: %s", status, raw)
	}
	preview := stage6Decode[domain.GraphPreviewResp](t, raw)
	for _, node := range preview.Observations {
		if node.ClaimID == "claim-reused" && node.SpacePath == spacePath {
			if node.Title == firstObs.Title || node.BlobID == firstObs.BlobID ||
				node.ExternalURL == firstObs.ExternalURL ||
				node.MediaCategory == firstObs.MediaCategory {
				t.Fatalf("reused state dir leaked first backend media: %+v", node)
			}
			if node.Title != secondObs.Title || node.BlobID != secondObs.BlobID ||
				node.ExternalURL != secondObs.ExternalURL ||
				node.MediaCategory != secondObs.MediaCategory ||
				!slices.Equal(node.Timestamps, secondObs.Timestamps) {
				t.Fatalf("second backend preview lost its own media: %+v", node)
			}
			return
		}
	}
	t.Fatalf("second backend preview missing claim source: %s", raw)
}

func TestQC023_EphemeralBackendStaysOffDurableProjection(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	api := newStage6APIWithOptions(t, server.Options{
		StateDir:         stateDir,
		BootstrapAdmin:   "user:admin",
		EphemeralBackend: true,
	})
	admin := adminHeaders()
	const spacePath, entityID = "/media", "person:ephemeral"
	stage6Setup(t, api, spacePath)
	mutation := v2FactMutation(spacePath, "obs-ephemeral", "claim-ephemeral", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person(entityID, "临时证据"))
	v2ApplyMutation(t, api, admin, spacePath, "ephemeral media", mutation, http.StatusOK)
	if _, err := os.Stat(server.ObservationProjectionPathForTest(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("ephemeral backend wrote durable projection: %v", err)
	}
}

func TestQC023_ReplacedBackendSameBackendIDDoesNotReuseMedia(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	const backendID = "sqlite:replaced-backend-same-id"
	admin := adminHeaders()
	const spacePath, entityID = "/media", "person:replaced-backend"

	api1 := newStage6APIWithOptions(t, server.Options{
		StateDir:          stateDir,
		BootstrapAdmin:    "user:admin",
		BackendID:         backendID,
		BackendGeneration: 2,
	})
	stage6Setup(t, api1, spacePath)
	first := v2FactMutation(spacePath, "obs-reused", "claim-reused", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "替换后端证据"))
	firstObs := &first.Observations[0]
	firstObs.Title = "First replacement media"
	firstObs.BlobID = "first-replacement-blob"
	firstObs.ExternalURL = "https://example.test/replacement-one"
	firstObs.MediaCategory = domain.MediaAudio
	firstObs.Timestamps = []domain.MediaTimestamp{{Label: "one", OffsetSec: 1}}
	v2ApplyMutation(t, api1, admin, spacePath, "first replacement media", first, http.StatusOK)

	// A replacement backend reuses the same state directory and backend ID.
	server.EvictObservationProjectionForStateDirForTest(t, stateDir)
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
	srv2, err := server.NewServer(cluster2.Invoker(), server.Options{
		EventPollInterval: 5 * time.Millisecond,
		StateDir:          stateDir,
		BootstrapAdmin:    "user:admin",
		BackendID:         backendID,
		BackendGeneration: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv2.Close)
	api2 := &testAPI{cluster: cluster2, handler: srv2.Handler()}
	stage6Setup(t, api2, spacePath)
	second := v2FactMutation(spacePath, "obs-reused", "claim-reused", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "替换后端证据"))
	secondObs := &second.Observations[0]
	secondObs.Title = "Second replacement media"
	secondObs.BlobID = "second-replacement-blob"
	secondObs.ExternalURL = "https://example.test/replacement-two"
	secondObs.MediaCategory = domain.MediaVideo
	secondObs.Timestamps = []domain.MediaTimestamp{{Label: "two", OffsetSec: 2}}
	v2ApplyMutation(t, api2, admin, spacePath, "second replacement media", second, http.StatusOK)
	waitEventsOutboxDrained(t, api2)

	status, raw := api2.do(t, http.MethodPost, "/api/v1/entities/preview", admin,
		domain.GraphPreviewReq{EntityID: entityID})
	if status != http.StatusOK {
		t.Fatalf("replacement backend preview status = %d: %s", status, raw)
	}
	preview := stage6Decode[domain.GraphPreviewResp](t, raw)
	for _, node := range preview.Observations {
		if node.ClaimID == "claim-reused" && node.SpacePath == spacePath {
			if node.Title == firstObs.Title || node.BlobID == firstObs.BlobID {
				t.Fatalf("replaced backend reused prior media: %+v", node)
			}
			if node.Title != secondObs.Title || node.BlobID != secondObs.BlobID ||
				node.ExternalURL != secondObs.ExternalURL ||
				node.MediaCategory != secondObs.MediaCategory ||
				!slices.Equal(node.Timestamps, secondObs.Timestamps) {
				t.Fatalf("replacement backend preview lost its own media: %+v", node)
			}
			return
		}
	}
	t.Fatalf("replacement backend preview missing claim source: %s", raw)
}

func directCommitMutation(
	t *testing.T,
	cluster *actorhost.MemCluster,
	admin protocol.CallerPrincipal,
	spacePath, summary string,
	mutation domain.WriteMutation,
) {
	t.Helper()
	directClient, err := server.NewActorClient(cluster.Invoker())
	if err != nil {
		t.Fatalf("direct actor client: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	snap, err := directClient.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &admin})
	if err != nil {
		t.Fatalf("direct catalog snapshot: %v", err)
	}
	ontos, err := directClient.CollectImportedOntologies(ctx, snap.Catalog, admin, spacePath)
	if err != nil {
		t.Fatalf("direct ontologies: %v", err)
	}
	applyReq := space.ApplyMutationReq{
		SpacePath:          spacePath,
		Catalog:            snap.Catalog,
		AncestorOntologies: ontos,
		Principal:          admin,
		Summary:            summary,
		Mutation:           mutation,
	}
	payload, err := json.Marshal(applyReq)
	if err != nil {
		t.Fatalf("marshal direct apply: %v", err)
	}
	rawResp, err := cluster.Invoker().InvokeActor(ctx, "SpaceActor", spacePath, "ApplyMutation", payload)
	if err != nil {
		t.Fatalf("direct apply: %v", err)
	}
	var applyResp space.ApplyMutationResp
	if err := json.Unmarshal(rawResp, &applyResp); err != nil {
		t.Fatalf("decode direct apply: %v", err)
	}
	if !applyResp.Accepted || applyResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("direct apply not committed: %+v", applyResp.Result)
	}
}

type distinctOutOfOrderInvoker struct {
	inner    relay.ActorInvoker
	summaryA string
	summaryB string

	mu       sync.Mutex
	armed    bool
	aArrived chan struct{}
	bArrived chan struct{}
	aDone    chan struct{}
	releaseA chan struct{}
}

func newDistinctOutOfOrderInvoker(inner relay.ActorInvoker, summaryA, summaryB string) *distinctOutOfOrderInvoker {
	return &distinctOutOfOrderInvoker{inner: inner, summaryA: summaryA, summaryB: summaryB}
}

func (c *distinctOutOfOrderInvoker) arm() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.armed = true
	c.aArrived = make(chan struct{})
	c.bArrived = make(chan struct{})
	c.aDone = make(chan struct{})
	c.releaseA = make(chan struct{})
}

func (c *distinctOutOfOrderInvoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	c.mu.Lock()
	armed := c.armed
	c.mu.Unlock()
	if armed && method == "ApplyMutation" {
		if bytes.Contains(payload, []byte(c.summaryA)) {
			close(c.aArrived)
			<-c.bArrived
			raw, err := c.inner.InvokeActor(ctx, actorType, actorID, method, payload)
			close(c.aDone)
			<-c.releaseA
			return raw, err
		}
		if bytes.Contains(payload, []byte(c.summaryB)) {
			close(c.bArrived)
			<-c.aArrived
			<-c.aDone
			return c.inner.InvokeActor(ctx, actorType, actorID, method, payload)
		}
	}
	return c.inner.InvokeActor(ctx, actorType, actorID, method, payload)
}
