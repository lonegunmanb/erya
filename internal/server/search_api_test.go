package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/lonegunmanb/erya/internal/server"
)

type countingSearchBackend struct {
	search.ProjectionBackend
	queryCount atomic.Int64
}

func (b *countingSearchBackend) Query(
	ctx context.Context,
	query search.SearchQuery,
) (search.SearchResponse, error) {
	b.queryCount.Add(1)
	return b.ProjectionBackend.Query(ctx, query)
}

type searchTestEnv struct {
	api          *testAPI
	spy          *recordingInvoker
	backend      *search.SQLiteFTS5Backend
	serverSearch *countingSearchBackend
	indexer      *search.Indexer
}

func newSearchTestEnv(t *testing.T) *searchTestEnv {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "search-projection.db")
	backend, err := search.OpenSQLiteFTS5(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteFTS5: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := backend.Close(); closeErr != nil {
			t.Errorf("close search backend: %v", closeErr)
		}
	})
	serverSearch := &countingSearchBackend{ProjectionBackend: backend}
	api, spy := newSpyTestAPI(t, server.Options{SearchBackend: serverSearch})
	source, err := server.NewJournalSource(api.cluster.Invoker())
	if err != nil {
		t.Fatalf("NewJournalSource: %v", err)
	}
	indexer, err := search.NewIndexer(source, backend, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("NewIndexer: %v", err)
	}
	return &searchTestEnv{
		api:          api,
		spy:          spy,
		backend:      backend,
		serverSearch: serverSearch,
		indexer:      indexer,
	}
}

func setupSearchCatalog(t *testing.T, api *testAPI) {
	t.Helper()
	admin := adminHeaders()
	steps := []struct {
		method     string
		path       string
		body       any
		wantStatus int
	}{
		{http.MethodPost, "/api/v1/spaces", map[string]any{"space_path": "/sales"}, http.StatusCreated},
		{http.MethodPost, "/api/v1/spaces", map[string]any{"space_path": "/sales/pudong"}, http.StatusCreated},
		{http.MethodPost, "/api/v1/spaces", map[string]any{"space_path": "/internal"}, http.StatusCreated},
		{
			http.MethodPost, "/api/v1/spaces",
			map[string]any{"space_path": "/internal/hr", "vault_fence": true},
			http.StatusCreated,
		},
		{
			http.MethodPut, "/api/v1/spaces/grants",
			map[string]any{"space_path": "/internal/hr", "subject_id": "user:admin", "perm_mask": 7},
			http.StatusOK,
		},
		{
			http.MethodPut, "/api/v1/spaces/grants",
			map[string]any{"space_path": "/", "subject_id": "user:alice", "perm_mask": 3},
			http.StatusOK,
		},
	}
	for _, step := range steps {
		status, raw := api.do(t, step.method, step.path, admin, step.body)
		mustCommand(t, status, step.wantStatus, raw)
	}
}

func writeSearchObservation(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	spacePath, obsID, excerpt string,
) {
	t.Helper()
	body := map[string]any{
		"space_path": spacePath,
		"summary":    "索引测试写入 " + obsID,
		"mutation": domain.WriteMutation{
			Observations: []domain.Observation{
				spaceTestObservation(obsID, spacePath, excerpt, adminPrincipal),
			},
		},
	}
	mustApplyMutation(t, api, headers, body, http.StatusOK)
}

func searchAs(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	params url.Values,
) (int, []byte) {
	t.Helper()
	return api.do(t, http.MethodGet, "/api/v1/search?"+params.Encode(), headers, nil)
}

func mustSearch(
	t *testing.T,
	api *testAPI,
	headers map[string]string,
	params url.Values,
) search.SearchResponse {
	t.Helper()
	status, raw := searchAs(t, api, headers, params)
	if status != http.StatusOK {
		t.Fatalf("search status = %d body=%s, want 200", status, raw)
	}
	var resp search.SearchResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode search response: %v body=%s", err, raw)
	}
	if resp.Hits == nil {
		t.Fatalf("search hits must be non-nil body=%s", raw)
	}
	return resp
}

func uniqueHitSpaces(resp search.SearchResponse) []string {
	seen := make(map[string]bool, len(resp.Hits))
	out := make([]string, 0, len(resp.Hits))
	for _, hit := range resp.Hits {
		if seen[hit.SpacePath] {
			continue
		}
		seen[hit.SpacePath] = true
		out = append(out, hit.SpacePath)
	}
	slices.Sort(out)
	return out
}

func actorCallsFor(spy *recordingInvoker, actorType string) []actorCall {
	spy.mu.Lock()
	defer spy.mu.Unlock()
	out := make([]actorCall, 0)
	for _, call := range spy.calls {
		if call.actorType == actorType {
			out = append(out, call)
		}
	}
	return out
}

func TestSearchAPI_EndToEndIndexingAndVaultFenceZeroLeakage(t *testing.T) {
	env := newSearchTestEnv(t)
	setupSearchCatalog(t, env.api)
	admin := adminHeaders()
	alice := headersFor(protocol.PrincipalUser, "user:alice")

	writeSearchObservation(t, env.api, admin, "/sales/pudong", "obs-accident", "黑色手提箱出现在车祸现场")
	writeSearchObservation(t, env.api, admin, "/internal/hr", "obs-salary", "核心高管黑色手提箱奖金方案")
	waitEventsOutboxDrained(t, env.api)

	processed, rebuilt, err := env.indexer.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	if rebuilt {
		t.Fatalf("initial SyncOnce rebuilt = true, want false")
	}
	if processed == 0 {
		t.Fatalf("initial SyncOnce processed = 0, want > 0")
	}

	env.spy.reset()
	aliceHits := mustSearch(t, env.api, alice, url.Values{"q": {"黑色手提箱"}})
	if got := uniqueHitSpaces(aliceHits); !slices.Equal(got, []string{"/sales/pudong"}) {
		t.Fatalf("alice hit spaces = %v, want [/sales/pudong]", got)
	}
	if spaceCalls := actorCallsFor(env.spy, "SpaceActor"); len(spaceCalls) != 0 {
		t.Fatalf("search must not wake SpaceActor, calls = %+v", spaceCalls)
	}
	if catalogCalls := actorCallsFor(env.spy, "SpaceCatalogActor"); len(catalogCalls) == 0 {
		t.Fatalf("search must consult SpaceCatalogActor for caller scope")
	}

	status, raw := searchAs(t, env.api, alice, url.Values{"q": {"奖金方案"}})
	if status != http.StatusOK {
		t.Fatalf("alice vault-fence search status = %d body=%s, want 200", status, raw)
	}
	if !strings.Contains(string(raw), `"hits":[]`) {
		t.Fatalf("alice vault-fence search body = %s, want explicit empty hits", raw)
	}
	aliceFenced := mustSearch(t, env.api, alice, url.Values{"q": {"奖金方案"}})
	if len(aliceFenced.Hits) != 0 {
		t.Fatalf("alice vault-fence hits = %+v, want none", aliceFenced.Hits)
	}

	adminHits := mustSearch(t, env.api, admin, url.Values{"q": {"奖金方案"}})
	if got := uniqueHitSpaces(adminHits); !slices.Equal(got, []string{"/internal/hr"}) {
		t.Fatalf("admin hit spaces = %v, want [/internal/hr]", got)
	}
}

func TestSearchAPI_EpochRotationTriggersAutomaticGapRebuild(t *testing.T) {
	env := newSearchTestEnv(t)
	setupSearchCatalog(t, env.api)
	admin := adminHeaders()

	writeSearchObservation(t, env.api, admin, "/sales/pudong", "obs-accident", "黑色手提箱出现在车祸现场")
	waitEventsOutboxDrained(t, env.api)
	processed, rebuilt, err := env.indexer.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("initial SyncOnce: %v", err)
	}
	if rebuilt || processed == 0 {
		t.Fatalf("initial SyncOnce = processed %d rebuilt %v, want >0 false", processed, rebuilt)
	}

	rotated, err := env.api.cluster.Journal().RotateEpoch(
		context.Background(),
		journal.RotateEpochReq{Reason: "search indexer gap test"},
	)
	if err != nil {
		t.Fatalf("RotateEpoch: %v", err)
	}
	if !rotated.Accepted || rotated.JournalEpoch == 0 {
		t.Fatalf("RotateEpoch response = %+v", rotated)
	}

	writeSearchObservation(t, env.api, admin, "/internal/hr", "obs-salary", "核心高管黑色手提箱奖金方案")
	waitEventsOutboxDrained(t, env.api)

	processed, rebuilt, err = env.indexer.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("gap SyncOnce: %v", err)
	}
	if !rebuilt {
		t.Fatalf("gap SyncOnce rebuilt = false, want true")
	}
	if processed == 0 {
		t.Fatalf("gap SyncOnce processed = 0, want > 0")
	}

	cp, err := env.backend.LoadCheckpoint(context.Background())
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	if cp.JournalEpoch != rotated.JournalEpoch {
		t.Fatalf("checkpoint epoch = %d, want %d", cp.JournalEpoch, rotated.JournalEpoch)
	}
	if cp.LastCursor == 0 {
		t.Fatalf("checkpoint cursor = 0, want tail cursor > 0")
	}

	adminHits := mustSearch(t, env.api, admin, url.Values{"q": {"黑色手提箱"}})
	if got := uniqueHitSpaces(adminHits); !slices.Equal(got, []string{"/internal/hr", "/sales/pudong"}) {
		t.Fatalf("post-rebuild hit spaces = %v, want both spaces", got)
	}

	processed, rebuilt, err = env.indexer.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("steady SyncOnce: %v", err)
	}
	if rebuilt || processed != 0 {
		t.Fatalf("steady SyncOnce = processed %d rebuilt %v, want 0 false", processed, rebuilt)
	}

	if err := env.indexer.RebuildAll(context.Background()); err != nil {
		t.Fatalf("explicit RebuildAll: %v", err)
	}
	cpAfterRebuild, err := env.backend.LoadCheckpoint(context.Background())
	if err != nil {
		t.Fatalf("LoadCheckpoint after RebuildAll: %v", err)
	}
	if cpAfterRebuild.JournalEpoch != rotated.JournalEpoch || cpAfterRebuild.LastCursor != cp.LastCursor {
		t.Fatalf("RebuildAll checkpoint = %+v, want epoch %d cursor %d", cpAfterRebuild, rotated.JournalEpoch, cp.LastCursor)
	}
	rebuiltHits := mustSearch(t, env.api, admin, url.Values{"q": {"奖金方案"}})
	if got := uniqueHitSpaces(rebuiltHits); !slices.Equal(got, []string{"/internal/hr"}) {
		t.Fatalf("post-explicit-rebuild hit spaces = %v, want [/internal/hr]", got)
	}
}

func TestSearchAPI_DeniedPrefixReturnsEmptyWhileGrantedChildSucceeds(t *testing.T) {
	env := newSearchTestEnv(t)
	setupSearchCatalog(t, env.api)
	admin := adminHeaders()
	alice := headersFor(protocol.PrincipalUser, "user:alice")
	steps := []struct {
		method     string
		path       string
		body       any
		wantStatus int
	}{
		{
			http.MethodPost, "/api/v1/spaces",
			map[string]any{"space_path": "/internal/hr/jobs"},
			http.StatusCreated,
		},
		{
			http.MethodPut, "/api/v1/spaces/grants",
			map[string]any{"space_path": "/internal/hr/jobs", "subject_id": "user:alice", "perm_mask": 1},
			http.StatusOK,
		},
	}
	for _, step := range steps {
		status, raw := env.api.do(t, step.method, step.path, admin, step.body)
		mustCommand(t, status, step.wantStatus, raw)
	}
	writeSearchObservation(t, env.api, admin, "/internal/hr/jobs", "obs-recruiter", "招聘黑色手提箱岗位说明")
	waitEventsOutboxDrained(t, env.api)
	if _, _, err := env.indexer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}

	child := mustSearch(t, env.api, alice, url.Values{
		"q":     {"黑色手提箱"},
		"space": {"/internal/hr/jobs"},
	})
	if len(child.Hits) != 1 || child.Hits[0].SpacePath != "/internal/hr/jobs" {
		t.Fatalf("granted child search hits = %+v, want /internal/hr/jobs hit", child.Hits)
	}
	status, raw := searchAs(t, env.api, alice, url.Values{
		"q":     {"黑色手提箱"},
		"space": {"/internal/hr"},
	})
	if status != http.StatusOK {
		t.Fatalf("denied prefix search status = %d body=%s, want 200", status, raw)
	}
	if !strings.Contains(string(raw), `"hits":[]`) {
		t.Fatalf("denied prefix body = %s, want explicit empty hits", raw)
	}
}

func TestSearchAPI_InvalidExplicitSpaceNeverQueriesBackend(t *testing.T) {
	env := newSearchTestEnv(t)
	setupSearchCatalog(t, env.api)
	admin := adminHeaders()
	mustAPICommand(t, env.api, http.MethodPost, "/api/v1/spaces", admin,
		map[string]any{"space_path": "/field"}, http.StatusCreated)
	writeSearchObservation(t, env.api, admin, "/field", "obs-field-widen", "wideningprobe from field")
	waitEventsOutboxDrained(t, env.api)
	if _, _, err := env.indexer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}

	cases := []struct {
		name     string
		path     string
		wantCode string
	}{
		{
			name:     "invalid percent escape in space",
			path:     "/api/v1/search?q=wideningprobe&space=%zz",
			wantCode: "INVALID_INPUT",
		},
		{
			name:     "whitespace-only encoded space",
			path:     "/api/v1/search?q=wideningprobe&space=%20%20",
			wantCode: "INVALID_SPACE_PATH",
		},
		{
			name:     "empty explicit space",
			path:     "/api/v1/search?q=wideningprobe&space=",
			wantCode: "INVALID_SPACE_PATH",
		},
		{
			name:     "space with trailing whitespace",
			path:     "/api/v1/search?q=wideningprobe&space=%2ffield%20",
			wantCode: "INVALID_SPACE_PATH",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := env.api.do(t, http.MethodGet, tc.path, admin, nil)
			assertAPIError(t, status, http.StatusBadRequest, tc.wantCode, raw)
			if calls := env.serverSearch.queryCount.Load(); calls != 0 {
				t.Fatalf("backend query calls = %d, want 0 for rejected search", calls)
			}
		})
	}

	status, raw := env.api.do(t, http.MethodGet, "/api/v1/search?q=wideningprobe", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("global search status = %d body=%s, want 200", status, raw)
	}
	var resp search.SearchResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode global search: %v body=%s", err, raw)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].SpacePath != "/field" {
		t.Fatalf("global search hits = %+v, want /field observation", resp.Hits)
	}
	if calls := env.serverSearch.queryCount.Load(); calls != 1 {
		t.Fatalf("backend query calls after valid search = %d, want 1", calls)
	}
}

func TestSearchAPI_Adversarial(t *testing.T) {
	t.Run("unconfigured backend returns 503", func(t *testing.T) {
		api := newTestAPI(t, server.Options{})
		status, raw := api.do(t, http.MethodGet, "/api/v1/search?q=黑色手提箱", adminHeaders(), nil)
		assertAPIError(t, status, http.StatusServiceUnavailable, "SEARCH_UNAVAILABLE", raw)
		var envelope apiErrorEnvelope
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatalf("decode error envelope: %v body=%s", err, raw)
		}
		if envelope.Message != "search projection backend is not configured" {
			t.Fatalf("503 message = %q", envelope.Message)
		}
	})

	t.Run("missing authentication returns 401", func(t *testing.T) {
		env := newSearchTestEnv(t)
		status, raw := searchAs(t, env.api, nil, url.Values{"q": {"黑色手提箱"}})
		assertAPIError(t, status, http.StatusUnauthorized, "UNAUTHORIZED", raw)
	})

	t.Run("invalid query parameters return 400", func(t *testing.T) {
		env := newSearchTestEnv(t)
		admin := adminHeaders()
		cases := []struct {
			name       string
			path       string
			wantStatus int
			wantCode   string
		}{
			{"missing q", "/api/v1/search", http.StatusBadRequest, "INVALID_INPUT"},
			{"blank q", "/api/v1/search?q=%20%20", http.StatusBadRequest, "INVALID_INPUT"},
			{"relative space", "/api/v1/search?q=x&space=sales", http.StatusBadRequest, "INVALID_SPACE_PATH"},
			{"unknown kind", "/api/v1/search?q=x&kind=BOGUS", http.StatusBadRequest, "INVALID_INPUT"},
			{"non-integer limit", "/api/v1/search?q=x&limit=abc", http.StatusBadRequest, "INVALID_INPUT"},
			{"negative limit", "/api/v1/search?q=x&limit=-1", http.StatusBadRequest, "INVALID_INPUT"},
		}
		for _, tc := range cases {
			status, raw := env.api.do(t, http.MethodGet, tc.path, admin, nil)
			assertAPIError(t, status, tc.wantStatus, tc.wantCode, raw)
		}
	})

	t.Run("valid kind and space filters stay scoped", func(t *testing.T) {
		env := newSearchTestEnv(t)
		setupSearchCatalog(t, env.api)
		admin := adminHeaders()
		writeSearchObservation(t, env.api, admin, "/sales/pudong", "obs-accident", "黑色手提箱出现在车祸现场")
		waitEventsOutboxDrained(t, env.api)
		if _, _, err := env.indexer.SyncOnce(context.Background()); err != nil {
			t.Fatalf("SyncOnce: %v", err)
		}
		params := url.Values{
			"q":     {"黑色手提箱"},
			"space": {"/sales/pudong"},
			"kind":  {"OBSERVATION"},
			"limit": {"1"},
		}
		resp := mustSearch(t, env.api, admin, params)
		if len(resp.Hits) != 1 || resp.Hits[0].Kind != search.DocObservation ||
			resp.Hits[0].SpacePath != "/sales/pudong" {
			t.Fatalf("filtered search hits = %+v", resp.Hits)
		}
		otherSpace := mustSearch(t, env.api, admin, url.Values{
			"q":     {"黑色手提箱"},
			"space": {"/internal"},
		})
		if len(otherSpace.Hits) != 0 {
			t.Fatalf("space-filtered hits = %+v, want none", otherSpace.Hits)
		}
	})

	t.Run("unauthorized space prefix silently returns empty", func(t *testing.T) {
		env := newSearchTestEnv(t)
		setupSearchCatalog(t, env.api)
		admin := adminHeaders()
		alice := headersFor(protocol.PrincipalUser, "user:alice")
		writeSearchObservation(t, env.api, admin, "/internal/hr", "obs-salary", "核心高管黑色手提箱奖金方案")
		waitEventsOutboxDrained(t, env.api)
		if _, _, err := env.indexer.SyncOnce(context.Background()); err != nil {
			t.Fatalf("SyncOnce: %v", err)
		}
		status, raw := searchAs(t, env.api, alice, url.Values{
			"q":     {"黑色手提箱"},
			"space": {"/internal/hr"},
		})
		if status != http.StatusOK {
			t.Fatalf("silent unauthorized space search status = %d body=%s, want 200", status, raw)
		}
		if !strings.Contains(string(raw), `"hits":[]`) {
			t.Fatalf("silent unauthorized space body = %s, want empty hits", raw)
		}
	})

	t.Run("retracted observation removed after resync", func(t *testing.T) {
		env := newSearchTestEnv(t)
		setupSearchCatalog(t, env.api)
		admin := adminHeaders()
		writeSearchObservation(t, env.api, admin, "/sales/pudong", "obs-rumor", "黑色手提箱谣言原文")
		waitEventsOutboxDrained(t, env.api)
		if _, _, err := env.indexer.SyncOnce(context.Background()); err != nil {
			t.Fatalf("initial SyncOnce: %v", err)
		}
		before := mustSearch(t, env.api, admin, url.Values{"q": {"黑色手提箱"}})
		if len(before.Hits) == 0 {
			t.Fatalf("expected rumor hit before retraction")
		}

		mustApplyMutation(t, env.api, admin, map[string]any{
			"space_path": "/sales/pudong",
			"summary":    "撤回谣言观测",
			"mutation": domain.WriteMutation{Tombstones: []domain.Tombstone{{
				ID:         "tb-rumor",
				TargetKind: domain.TargetObservation,
				TargetID:   "obs-rumor",
				Reason:     "原始观测已撤回",
				Author:     adminPrincipal,
			}}},
		}, http.StatusOK)
		waitEventsOutboxDrained(t, env.api)

		processed, rebuilt, err := env.indexer.SyncOnce(context.Background())
		if err != nil {
			t.Fatalf("resync after retraction: %v", err)
		}
		if rebuilt || processed == 0 {
			t.Fatalf("resync after retraction = processed %d rebuilt %v, want >0 false", processed, rebuilt)
		}
		after := mustSearch(t, env.api, admin, url.Values{"q": {"黑色手提箱"}})
		if len(after.Hits) != 0 {
			t.Fatalf("retracted observation still indexed: %+v", after.Hits)
		}
	})

	t.Run("Run exits cleanly on canceled context", func(t *testing.T) {
		env := newSearchTestEnv(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := env.indexer.Run(ctx); err != nil {
			t.Fatalf("Run(canceled ctx) = %v, want nil", err)
		}
	})
}

type cancelOnFetchSource struct {
	inner  search.JournalSource
	cancel context.CancelFunc
}

func (s *cancelOnFetchSource) ListCatalogSpaces(ctx context.Context) (domain.CatalogState, error) {
	return s.inner.ListCatalogSpaces(ctx)
}

func (s *cancelOnFetchSource) PollJournal(
	ctx context.Context,
	cat domain.CatalogState,
	sub protocol.CallerPrincipal,
	req domain.JournalPollReq,
) (domain.JournalPollResp, error) {
	return s.inner.PollJournal(ctx, cat, sub, req)
}

func (s *cancelOnFetchSource) FetchSpaceState(
	ctx context.Context,
	spacePath string,
) (domain.SpaceState, error) {
	s.cancel()
	return domain.SpaceState{}, ctx.Err()
}

func TestSearchIndexer_InterruptedRebuildResumesWithTruncatedJournal(t *testing.T) {
	ctx := context.Background()
	env := newSearchTestEnv(t)
	setupSearchCatalog(t, env.api)
	admin := adminHeaders()

	writeSearchObservation(t, env.api, admin, "/sales/pudong", "obs-quiet", "黑色手提箱安静空间证据")
	waitEventsOutboxDrained(t, env.api)
	processed, rebuilt, err := env.indexer.SyncOnce(ctx)
	if err != nil {
		t.Fatalf("initial SyncOnce: %v", err)
	}
	if rebuilt || processed == 0 {
		t.Fatalf("initial SyncOnce = processed %d rebuilt %v, want >0 false", processed, rebuilt)
	}

	events := make([]domain.CognitiveEvent, domain.DefaultJournalMaxCapacity+64)
	for i := range events {
		events[i] = domain.CognitiveEvent{
			Type:      domain.EventRevisionCommitted,
			SpacePath: "/sales",
			RevID:     uint64(i + 1),
			Actor:     adminPrincipal,
		}
	}
	if _, err := env.api.cluster.Journal().AppendBatch(ctx, journal.AppendBatchReq{
		MessageID: "evict-search-ring",
		Events:    events,
	}); err != nil {
		t.Fatalf("AppendBatch(eviction): %v", err)
	}

	interruptedSource, err := server.NewJournalSource(env.api.cluster.Invoker())
	if err != nil {
		t.Fatalf("NewJournalSource(interrupted): %v", err)
	}
	cancelCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	interruptedIndexer, err := search.NewIndexer(&cancelOnFetchSource{
		inner:  interruptedSource,
		cancel: cancel,
	}, env.backend, time.Second)
	if err != nil {
		t.Fatalf("NewIndexer(interrupted): %v", err)
	}
	if _, _, err := interruptedIndexer.SyncOnce(cancelCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted SyncOnce error = %v, want context.Canceled", err)
	}
	cp, err := env.backend.LoadCheckpoint(ctx)
	if err != nil {
		t.Fatalf("LoadCheckpoint after cancellation: %v", err)
	}
	if cp != (search.ProjectionCheckpoint{}) {
		t.Fatalf("checkpoint after interrupted rebuild = %+v, want zero", cp)
	}

	restartedSource, err := server.NewJournalSource(env.api.cluster.Invoker())
	if err != nil {
		t.Fatalf("NewJournalSource(restarted): %v", err)
	}
	restartedIndexer, err := search.NewIndexer(restartedSource, env.backend, time.Second)
	if err != nil {
		t.Fatalf("NewIndexer(restarted): %v", err)
	}
	processed, rebuilt, err = restartedIndexer.SyncOnce(ctx)
	if err != nil {
		t.Fatalf("restarted SyncOnce: %v", err)
	}
	if !rebuilt {
		t.Fatalf("restarted SyncOnce rebuilt = false, want full rebuild for truncated journal")
	}
	if processed == 0 {
		t.Fatalf("restarted SyncOnce processed = 0, want rebuilt documents")
	}
	queryResp, err := env.backend.Query(ctx, search.SearchQuery{
		Query:                "黑色手提箱",
		AllowedSpacePrefixes: []string{"/"},
	})
	if err != nil {
		t.Fatalf("Query after restart: %v", err)
	}
	if len(queryResp.Hits) != 1 || queryResp.Hits[0].SpacePath != "/sales/pudong" {
		t.Fatalf("quiet space hits after restart = %+v, want /sales/pudong observation", queryResp.Hits)
	}
	cp, err = env.backend.LoadCheckpoint(ctx)
	if err != nil {
		t.Fatalf("LoadCheckpoint after restart: %v", err)
	}
	if cp.JournalEpoch == 0 || cp.LastCursor == 0 {
		t.Fatalf("checkpoint after restart = %+v, want nonzero epoch and cursor", cp)
	}
}

func TestSearchAPI_FencedWritesDoNotChangeVisibleScoresOrOrdering(t *testing.T) {
	env := newSearchTestEnv(t)
	setupSearchCatalog(t, env.api)
	admin := adminHeaders()
	alice := headersFor(protocol.PrincipalUser, "user:alice")

	writeSearchObservation(t, env.api, admin, "/sales/pudong", "obs-policy-a", "policy alpha compact note")
	writeSearchObservation(
		t, env.api, admin, "/sales/pudong", "obs-policy-b",
		"policy beta with a deliberately longer body and more searchable terms",
	)
	waitEventsOutboxDrained(t, env.api)
	if _, _, err := env.indexer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("baseline SyncOnce: %v", err)
	}
	baseline := mustSearch(t, env.api, alice, url.Values{"q": {"policy"}, "limit": {"10"}})
	if len(baseline.Hits) < 2 {
		t.Fatalf("baseline hits = %+v, want at least 2 authorized hits", baseline.Hits)
	}

	writeSearchObservation(
		t, env.api, admin, "/internal/hr", "obs-policy-fenced",
		"policy fenced secret policy policy corpus statistics perturbation payload",
	)
	waitEventsOutboxDrained(t, env.api)
	if _, _, err := env.indexer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("fenced-change SyncOnce: %v", err)
	}
	after := mustSearch(t, env.api, alice, url.Values{"q": {"policy"}, "limit": {"10"}})
	if len(after.Hits) != len(baseline.Hits) {
		t.Fatalf("visible hit count changed after fenced write: %d vs %d", len(after.Hits), len(baseline.Hits))
	}
	for i := range baseline.Hits {
		if after.Hits[i].DocID != baseline.Hits[i].DocID ||
			after.Hits[i].Score != baseline.Hits[i].Score {
			t.Fatalf("visible hit %d changed after fenced write: %+v vs %+v",
				i, baseline.Hits[i], after.Hits[i])
		}
	}
}

type rebuildRaceSource struct {
	cat                      domain.CatalogState
	states                   map[string]domain.SpaceState
	epoch                    uint64
	records                  []domain.JournalRecord
	nextCursor               uint64
	listCalls                int
	tailProbed               bool
	tailProbedBeforeSnapshot bool
}

func newRebuildRaceSource() *rebuildRaceSource {
	return &rebuildRaceSource{
		cat: domain.CatalogState{Spaces: map[string]domain.SpaceNode{
			"/":      {Path: "/"},
			"/sales": {Path: "/sales"},
		}},
		states: map[string]domain.SpaceState{
			"/":      {SpacePath: "/"},
			"/sales": {SpacePath: "/sales"},
		},
		epoch:      2,
		nextCursor: 2,
		records: []domain.JournalRecord{{
			Cursor:         1,
			JournalEpoch:   1,
			IdempotencyKey: "msg-1",
			Event: domain.CognitiveEvent{
				Type:      domain.EventRevisionCommitted,
				SpacePath: "/sales",
				RevID:     1,
				Actor:     adminPrincipal,
			},
		}},
	}
}

func (s *rebuildRaceSource) ListCatalogSpaces(context.Context) (domain.CatalogState, error) {
	snapshot := s.cat.Clone()
	s.listCalls++
	if s.listCalls == 2 {
		s.tailProbedBeforeSnapshot = s.tailProbed
		s.addLateSpace()
	}
	return snapshot, nil
}

func (s *rebuildRaceSource) FetchSpaceState(_ context.Context, spacePath string) (domain.SpaceState, error) {
	state, ok := s.states[spacePath]
	if !ok {
		return domain.SpaceState{}, fmt.Errorf("space %q not found", spacePath)
	}
	return state, nil
}

func (s *rebuildRaceSource) PollJournal(
	_ context.Context,
	cat domain.CatalogState,
	sub protocol.CallerPrincipal,
	req domain.JournalPollReq,
) (domain.JournalPollResp, error) {
	if req.AfterCursor == math.MaxUint64 {
		s.tailProbed = true
	}
	state := domain.JournalState{
		JournalEpoch:     s.epoch,
		MaxCapacity:      4096,
		NextCursor:       s.nextCursor,
		OldestCursor:     1,
		Records:          slices.Clone(s.records),
		SeenMessageFirst: map[string]uint64{},
	}
	return domain.PollJournal(cat, state, sub, req)
}

func (s *rebuildRaceSource) addLateSpace() {
	if _, exists := s.cat.Spaces["/late"]; exists {
		return
	}
	s.cat.Spaces["/late"] = domain.SpaceNode{Path: "/late"}
	s.states["/late"] = domain.SpaceState{
		SpacePath: "/late",
		Ledger: domain.SpaceLedger{
			Observations: map[string]domain.Observation{
				"obs-late": {
					ID:        "obs-late",
					SpacePath: "/late",
					SourceID:  "src-late",
					Excerpt:   "黑色手提箱新空间观测",
					Author:    adminPrincipal,
				},
			},
		},
	}
	s.records = append(s.records, domain.JournalRecord{
		Cursor:         s.nextCursor,
		JournalEpoch:   s.epoch,
		IdempotencyKey: "msg-late",
		Event: domain.CognitiveEvent{
			Type:      domain.EventRevisionCommitted,
			SpacePath: "/late",
			RevID:     1,
			Actor:     adminPrincipal,
		},
	})
	s.nextCursor++
}

func TestSearchIndexer_RebuildProbesTailBeforeCatalogSnapshot(t *testing.T) {
	ctx := context.Background()
	backend, err := search.OpenSQLiteFTS5(ctx, filepath.Join(t.TempDir(), "rebuild-race.db"))
	if err != nil {
		t.Fatalf("OpenSQLiteFTS5: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := backend.Close(); closeErr != nil {
			t.Errorf("close search backend: %v", closeErr)
		}
	})
	if err := backend.SaveCheckpoint(ctx, search.ProjectionCheckpoint{JournalEpoch: 1, LastCursor: 1}); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	source := newRebuildRaceSource()
	indexer, err := search.NewIndexer(source, backend, time.Second)
	if err != nil {
		t.Fatalf("NewIndexer: %v", err)
	}

	_, rebuilt, err := indexer.SyncOnce(ctx)
	if err != nil {
		t.Fatalf("gap SyncOnce: %v", err)
	}
	if !rebuilt {
		t.Fatalf("gap SyncOnce rebuilt = false, want true")
	}
	if !source.tailProbedBeforeSnapshot {
		t.Fatalf("rebuild catalog snapshot was taken before journal tail probe")
	}

	processed, rebuilt, err := indexer.SyncOnce(ctx)
	if err != nil {
		t.Fatalf("recovery SyncOnce: %v", err)
	}
	if rebuilt || processed == 0 {
		t.Fatalf("recovery SyncOnce = processed %d rebuilt %v, want >0 false", processed, rebuilt)
	}
	resp, err := backend.Query(ctx, search.SearchQuery{
		Query:                "黑色手提箱",
		Limit:                10,
		AllowedSpacePrefixes: []string{"/"},
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(resp.Hits) != 1 || resp.Hits[0].SpacePath != "/late" || resp.Hits[0].Kind != search.DocObservation {
		t.Fatalf("late space hits = %+v, want /late observation", resp.Hits)
	}
	cp, err := backend.LoadCheckpoint(ctx)
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	if cp.JournalEpoch != 2 || cp.LastCursor != 2 {
		t.Fatalf("checkpoint = %+v, want epoch 2 cursor 2", cp)
	}
}
