package server_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/server"
)

// catchUpBlockedInvoker fails EPOCH queries so background projection catch-up
// cannot reconcile while normal mutation preflights (which read RAW_STATE)
// still succeed.
type catchUpBlockedInvoker struct {
	inner relay.ActorInvoker
}

func (f *catchUpBlockedInvoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	if method == "QuerySpace" && bytes.Contains(payload, []byte(`"EPOCH"`)) {
		return nil, errors.New("epoch unavailable")
	}
	return f.inner.InvokeActor(ctx, actorType, actorID, method, payload)
}

// durableFakeInvoker delegates to an in-process actor cluster but presents a
// non-ephemeral invoker identity, mirroring a durable backend such as
// PostgreSQL whose endpoint and generation can be reused after replacement.
type durableFakeInvoker struct {
	invoke func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error)
}

func (d *durableFakeInvoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	return d.invoke(ctx, actorType, actorID, method, payload)
}

func qc6AssertMediaNode(
	t *testing.T,
	node domain.GraphObservationNode,
	want domain.Observation,
) {
	t.Helper()
	if node.Title != want.Title || node.BlobID != want.BlobID ||
		node.ExternalURL != want.ExternalURL || node.MediaCategory != want.MediaCategory ||
		!slices.Equal(node.Timestamps, want.Timestamps) {
		t.Fatalf("preview media mismatch: got %+v want title=%q blob=%q url=%q cat=%q ts=%v",
			node, want.Title, want.BlobID, want.ExternalURL, want.MediaCategory, want.Timestamps)
	}
	if node.SourceID != want.SourceID || node.SourceKind != want.SourceKind || node.Excerpt != want.Excerpt {
		t.Fatalf("preview source mismatch: got %+v want source=%q kind=%q excerpt=%q",
			node, want.SourceID, want.SourceKind, want.Excerpt)
	}
}

func qc6FindNode(
	t *testing.T,
	raw []byte,
	spacePath, claimID string,
) (domain.GraphObservationNode, bool) {
	t.Helper()
	preview := stage6Decode[domain.GraphPreviewResp](t, raw)
	for _, node := range preview.Observations {
		if node.ClaimID == claimID && node.SpacePath == spacePath {
			return node, true
		}
	}
	return domain.GraphObservationNode{}, false
}

// TestQC011_PartialReplyOutOfOrderRestartHydratesBothSources reproduces two
// preflight reads completing before commits A (seq 1) and B (seq 2), where only
// B's reply reaches the facade. The persisted checkpoint must stay behind so a
// cache-cleared restart reconciles A's media from authoritative state.
func TestQC011_PartialReplyOutOfOrderRestartHydratesBothSources(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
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
	admin := adminHeaders()
	const spacePath = "/media"
	srv1, err := server.NewServer(&catchUpBlockedInvoker{inner: cluster.Invoker()}, server.Options{
		EventPollInterval: 5 * time.Millisecond,
		StateDir:          stateDir,
		BootstrapAdmin:    "user:admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv1.Close)
	api1 := &testAPI{cluster: cluster, handler: srv1.Handler()}
	stage6Setup(t, api1, spacePath)

	first := v2FactMutation(spacePath, "obs-partial-a", "claim-partial-a", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:partial-a", "先提交证据"))
	firstObs := &first.Observations[0]
	firstObs.Title = "Partial A Title"
	firstObs.BlobID = "partial-a-blob"
	firstObs.ExternalURL = "https://example.test/partial-a"
	firstObs.MediaCategory = domain.MediaAudio
	firstObs.Timestamps = []domain.MediaTimestamp{{Label: "a", OffsetSec: 1}}
	// Commit A directly so its reply never reaches the facade projection.
	directCommitMutation(t, cluster, adminPrincipal, spacePath, "partial commit A", first)

	second := v2FactMutation(spacePath, "obs-partial-b", "claim-partial-b", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:partial-b", "后提交证据"))
	secondObs := &second.Observations[0]
	secondObs.Title = "Partial B Title"
	secondObs.BlobID = "partial-b-blob"
	secondObs.ExternalURL = "https://example.test/partial-b"
	secondObs.MediaCategory = domain.MediaVideo
	secondObs.Timestamps = []domain.MediaTimestamp{{Label: "b", OffsetSec: 2}}
	v2ApplyMutation(t, api1, admin, spacePath, "partial commit B", second, http.StatusOK)
	waitEventsOutboxDrained(t, api1)

	server.EvictObservationProjectionForStateDirForTest(t, stateDir)
	counter := &rawStateCountingInvoker{inner: cluster.Invoker()}
	srv2, err := server.NewServer(counter, server.Options{
		EventPollInterval: 5 * time.Millisecond,
		StateDir:          stateDir,
		BootstrapAdmin:    "user:admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv2.Close)
	api2 := &testAPI{cluster: cluster, handler: srv2.Handler()}

	before := counter.rawStateCount()
	status, raw := api2.do(t, http.MethodPost, "/api/v1/entities/preview", admin,
		domain.GraphPreviewReq{EntityID: "person:partial-a"})
	if status != http.StatusOK {
		t.Fatalf("partial-reply restart preview status = %d: %s", status, raw)
	}
	if delta := counter.rawStateCount() - before; delta != 0 {
		t.Fatalf("partial-reply restart preview issued %d RAW_STATE reads, want 0", delta)
	}
	node, ok := qc6FindNode(t, raw, spacePath, "claim-partial-a")
	if !ok {
		t.Fatalf("partial-reply restart preview missing earlier source: %s", raw)
	}
	qc6AssertMediaNode(t, node, *firstObs)

	status, raw = api2.do(t, http.MethodPost, "/api/v1/entities/preview", admin,
		domain.GraphPreviewReq{EntityID: "person:partial-b"})
	if status != http.StatusOK {
		t.Fatalf("partial-reply later preview status = %d: %s", status, raw)
	}
	node, ok = qc6FindNode(t, raw, spacePath, "claim-partial-b")
	if !ok {
		t.Fatalf("partial-reply preview missing later source: %s", raw)
	}
	qc6AssertMediaNode(t, node, *secondObs)
}

// TestQC011_SecondServerOwnStateDirCatchesUpMedia verifies a running replica
// with its own state directory hydrates media committed through another server
// via background authoritative catch-up, without RAW_STATE reads in preview.
func TestQC011_SecondServerOwnStateDirCatchesUpMedia(t *testing.T) {
	t.Parallel()
	dir1, dir2 := t.TempDir(), t.TempDir()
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
	admin := adminHeaders()
	const spacePath, entityID = "/media", "person:replica-catchup"

	srv1, err := server.NewServer(cluster.Invoker(), server.Options{
		EventPollInterval: 5 * time.Millisecond,
		StateDir:          dir1,
		BootstrapAdmin:    "user:admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv1.Close)
	api1 := &testAPI{cluster: cluster, handler: srv1.Handler()}
	stage6Setup(t, api1, spacePath)

	counter := &rawStateCountingInvoker{inner: cluster.Invoker()}
	srv2, err := server.NewServer(counter, server.Options{
		EventPollInterval: 5 * time.Millisecond,
		StateDir:          dir2,
		BootstrapAdmin:    "user:admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv2.Close)
	api2 := &testAPI{cluster: cluster, handler: srv2.Handler()}

	mutation := v2FactMutation(spacePath, "obs-replica", "claim-replica", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person(entityID, "副本证据"))
	obs := &mutation.Observations[0]
	obs.Title = "Replica Catchup Title"
	obs.BlobID = "replica-blob"
	obs.ExternalURL = "https://example.test/replica"
	obs.MediaCategory = domain.MediaImage
	obs.Timestamps = []domain.MediaTimestamp{{Label: "replica", OffsetSec: 4}}
	v2ApplyMutation(t, api1, admin, spacePath, "replica media commit", mutation, http.StatusOK)
	waitEventsOutboxDrained(t, api1)

	deadline := time.Now().Add(5 * time.Second)
	var lastRaw []byte
	for {
		status, raw := api2.do(t, http.MethodPost, "/api/v1/entities/preview", admin,
			domain.GraphPreviewReq{EntityID: entityID})
		if status != http.StatusOK {
			t.Fatalf("replica preview status = %d: %s", status, raw)
		}
		lastRaw = raw
		if node, ok := qc6FindNode(t, raw, spacePath, "claim-replica"); ok && node.Title == obs.Title {
			qc6AssertMediaNode(t, node, *obs)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("replica never caught up committed media: %s", lastRaw)
		}
		time.Sleep(20 * time.Millisecond)
	}

	before := counter.rawStateCount()
	status, raw := api2.do(t, http.MethodPost, "/api/v1/entities/preview", admin,
		domain.GraphPreviewReq{EntityID: entityID})
	if status != http.StatusOK {
		t.Fatalf("replica settled preview status = %d: %s", status, raw)
	}
	if delta := counter.rawStateCount() - before; delta != 0 {
		t.Fatalf("replica settled preview issued %d RAW_STATE reads, want 0", delta)
	}
}

// TestQC012_TombstoneOfRetractionRestoresMedia commits a source, retracts it,
// then commits a tombstone of that retraction. The preview must immediately
// return the restored source's five media fields.
func TestQC012_TombstoneOfRetractionRestoresMedia(t *testing.T) {
	t.Parallel()
	api := newStage6APIWithOptions(t, server.Options{})
	admin := adminHeaders()
	const spacePath, entityID = "/media", "person:tombstone-restore"
	stage6Setup(t, api, spacePath)

	mutation := v2FactMutation(spacePath, "obs-restore", "claim-restore", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person(entityID, "恢复证据"))
	obs := &mutation.Observations[0]
	obs.Title = "Restored Title"
	obs.BlobID = "restored-blob"
	obs.ExternalURL = "https://example.test/restored"
	obs.MediaCategory = domain.MediaAudio
	obs.Timestamps = []domain.MediaTimestamp{{Label: "start", OffsetSec: 1}, {Label: "quote", OffsetSec: 5}}
	v2ApplyMutation(t, api, admin, spacePath, "record restored media", mutation, http.StatusOK)

	stage6Retract(t, api, spacePath, domain.TargetObservation, "obs-restore")
	v2ApplyMutation(t, api, admin, spacePath, "reverse retraction", domain.WriteMutation{
		Tombstones: []domain.Tombstone{{
			ID:         "tomb-rev-obs-restore",
			TargetKind: domain.TargetTombstone,
			TargetID:   "tomb-obs-restore",
			Reason:     "retraction reversed",
			Author:     adminPrincipal,
		}},
	}, http.StatusOK)

	status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", admin,
		domain.GraphPreviewReq{EntityID: entityID})
	if status != http.StatusOK {
		t.Fatalf("restored preview status = %d: %s", status, raw)
	}
	node, ok := qc6FindNode(t, raw, spacePath, "claim-restore")
	if !ok {
		t.Fatalf("restored preview missing active claim source: %s", raw)
	}
	qc6AssertMediaNode(t, node, *obs)
}

// TestQC023_ReplacementAtEqualEpochSameEndpointReturnsNewMedia verifies that a
// replacement backend reusing the same state directory, backend ID and
// generation with matching revision counters cannot reuse prior media.
func TestQC023_ReplacementAtEqualEpochSameEndpointReturnsNewMedia(t *testing.T) {
	t.Parallel()

	run := func(t *testing.T, wrap func(relay.ActorInvoker) relay.ActorInvoker) {
		t.Helper()
		stateDir := t.TempDir()
		const backendID = "postgres:dsn-shared-endpoint"
		admin := adminHeaders()
		const spacePath, entityID = "/media", "person:replacement-equal-epoch"

		cluster1, err := actorhost.NewMemCluster("user:admin")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := cluster1.WaitOutboxDrained(4 * time.Second); err != nil {
				t.Error(err)
			}
			if err := cluster1.Close(); err != nil {
				t.Error(err)
			}
		})
		srv1, err := server.NewServer(wrap(cluster1.Invoker()), server.Options{
			EventPollInterval: 5 * time.Millisecond,
			StateDir:          stateDir,
			BootstrapAdmin:    "user:admin",
			BackendID:         backendID,
			BackendGeneration: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srv1.Close)
		api1 := &testAPI{cluster: cluster1, handler: srv1.Handler()}
		stage6Setup(t, api1, spacePath)
		first := v2FactMutation(spacePath, "obs-reused", "claim-reused", "flagged",
			domain.PolarityPositive, adminPrincipal, v2Person(entityID, "替换证据"))
		firstObs := &first.Observations[0]
		firstObs.Title = "First backend media"
		firstObs.BlobID = "first-backend-blob"
		firstObs.ExternalURL = "https://example.test/backend-one"
		firstObs.MediaCategory = domain.MediaAudio
		firstObs.Timestamps = []domain.MediaTimestamp{{Label: "one", OffsetSec: 1}}
		v2ApplyMutation(t, api1, admin, spacePath, "first backend media", first, http.StatusOK)
		waitEventsOutboxDrained(t, api1)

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
		setupSrv, err := server.NewServer(cluster2.Invoker(), server.Options{EventPollInterval: 5 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(setupSrv.Close)
		api2Setup := &testAPI{cluster: cluster2, handler: setupSrv.Handler()}
		stage6Setup(t, api2Setup, spacePath)
		second := v2FactMutation(spacePath, "obs-reused", "claim-reused", "flagged",
			domain.PolarityPositive, adminPrincipal, v2Person(entityID, "替换证据"))
		secondObs := &second.Observations[0]
		secondObs.Title = "Second backend media"
		secondObs.BlobID = "second-backend-blob"
		secondObs.ExternalURL = "https://example.test/backend-two"
		secondObs.MediaCategory = domain.MediaVideo
		secondObs.Timestamps = []domain.MediaTimestamp{{Label: "two", OffsetSec: 2}}
		directCommitMutation(t, cluster2, adminPrincipal, spacePath, "second backend direct commit", second)
		waitEventsOutboxDrained(t, api2Setup)

		server.EvictObservationProjectionForStateDirForTest(t, stateDir)
		srv2, err := server.NewServer(wrap(cluster2.Invoker()), server.Options{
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

		status, raw := api2.do(t, http.MethodPost, "/api/v1/entities/preview", admin,
			domain.GraphPreviewReq{EntityID: entityID})
		if status != http.StatusOK {
			t.Fatalf("replacement preview status = %d: %s", status, raw)
		}
		node, ok := qc6FindNode(t, raw, spacePath, "claim-reused")
		if !ok {
			t.Fatalf("replacement preview missing claim source: %s", raw)
		}
		if node.Title == firstObs.Title || node.BlobID == firstObs.BlobID ||
			node.ExternalURL == firstObs.ExternalURL || node.MediaCategory == firstObs.MediaCategory {
			t.Fatalf("replacement backend leaked prior backend media: %+v", node)
		}
		qc6AssertMediaNode(t, node, *secondObs)
	}

	t.Run("in_process_shared_state_dir_same_backend_id", func(t *testing.T) {
		run(t, func(inner relay.ActorInvoker) relay.ActorInvoker { return inner })
	})
	t.Run("durable_unverifiable_equal_generation", func(t *testing.T) {
		run(t, func(inner relay.ActorInvoker) relay.ActorInvoker {
			return &durableFakeInvoker{invoke: inner.InvokeActor}
		})
	})
}
