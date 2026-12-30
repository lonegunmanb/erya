package server_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/mcpserver"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/lonegunmanb/erya/internal/server"
)

const stage8Space = "/markets/us-sec"

type stage8Body = map[string]any

type stage8Calls struct {
	mutations, snapshots int64
}

type stage8Invoker struct {
	relay.ActorInvoker
	mutations atomic.Int64
	snapshots atomic.Int64
}

func (s *stage8Invoker) InvokeActor(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
	if actorType == "SpaceActor" {
		switch method {
		case "ApplyMutation":
			s.mutations.Add(1)
		case "QuerySpace":
			var q space.QuerySpaceReq
			if err := json.Unmarshal(payload, &q); err != nil {
				return nil, fmt.Errorf("decode actor query for %s: %w", actorID, err)
			}
			if q.Kind == space.QueryEvalSnapshot {
				s.snapshots.Add(1)
			}
		}
	}
	return s.ActorInvoker.InvokeActor(ctx, actorType, actorID, method, payload)
}

func (s *stage8Invoker) check(tb testing.TB, phase string, before, want stage8Calls) {
	tb.Helper()
	got := stage8Calls{s.mutations.Load() - before.mutations, s.snapshots.Load() - before.snapshots}
	if got != want {
		tb.Fatalf("%s actor calls = %+v, want %+v", phase, got, want)
	}
}

func (s *stage8Invoker) counts() stage8Calls {
	return stage8Calls{s.mutations.Load(), s.snapshots.Load()}
}

type stage8Fixture struct {
	*testAPI
	spy                       *stage8Invoker
	closeServer, closeCluster func()
}

func newStage8Fixture(tb testing.TB, opts server.Options) *stage8Fixture {
	tb.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		tb.Fatal(err)
	}
	closeCluster := sync.OnceFunc(func() {
		if err := cluster.Close(); err != nil {
			tb.Error(err)
		}
	})
	tb.Cleanup(closeCluster)
	spy := &stage8Invoker{ActorInvoker: cluster.Invoker()}
	f := &stage8Fixture{testAPI: &testAPI{cluster: cluster}, spy: spy, closeCluster: closeCluster}
	f.mount(tb, opts)
	for _, path := range []string{"/markets", stage8Space} {
		f.rest(tb, http.MethodPost, "/api/v1/spaces", http.StatusCreated, stage8Body{"space_path": path})
	}
	return f
}

func (f *stage8Fixture) mount(tb testing.TB, opts server.Options) {
	tb.Helper()
	srv, err := server.NewServer(f.spy, opts)
	if err != nil {
		tb.Fatal(err)
	}
	f.handler = srv.Handler()
	f.closeServer = sync.OnceFunc(srv.Close)
	tb.Cleanup(f.closeServer)
}

func stage8OpenStore(tb testing.TB, path string) (collab.Store, func()) {
	tb.Helper()
	store, err := collab.OpenSQLiteStore(tb.Context(), path)
	if err != nil {
		tb.Fatal(err)
	}
	closeStore := sync.OnceFunc(func() {
		if err := store.Close(); err != nil {
			tb.Error(err)
		}
	})
	tb.Cleanup(closeStore)
	return store, closeStore
}

func stage8Request(tb testing.TB, handler http.Handler, headers map[string]string, method, path string, body any) *httptest.ResponseRecorder {
	tb.Helper()
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil {
			tb.Fatal(err)
		}
	}
	req := httptest.NewRequestWithContext(tb.Context(), method, path, bytes.NewReader(raw))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func (f *stage8Fixture) restAs(tb testing.TB, headers map[string]string, method, path string, want int, body any) []byte {
	tb.Helper()
	rec := stage8Request(tb, f.handler, headers, method, path, body)
	if rec.Code != want {
		tb.Fatalf("%s %s: HTTP %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
	}
	return rec.Body.Bytes()
}

func (f *stage8Fixture) rest(tb testing.TB, method, path string, want int, body any) []byte {
	tb.Helper()
	return f.restAs(tb, adminHeaders(), method, path, want, body)
}

func (f *stage8Fixture) create(tb testing.TB, headers map[string]string) server.OverlayDetail {
	tb.Helper()
	d := stage6Decode[server.OverlayDetail](tb, f.restAs(tb, headers, http.MethodPost, overlayAPIPath, http.StatusCreated,
		stage8Body{"space_path": stage8Space, "title": "Slice 095 market review"}))
	if err := domain.ValidateOverlayID(d.OverlayID); err != nil || d.CurrentRev != 0 || d.Status != domain.OverlayDraft {
		tb.Fatalf("new overlay = %+v (%v)", d, err)
	}
	return d
}

func (f *stage8Fixture) commit(t *testing.T, headers map[string]string, path string, expected uint64, items ...domain.OverlayItem) {
	t.Helper()
	r := stage6Decode[domain.OverlayRevision](t, f.restAs(t, headers, http.MethodPost, path+"/items:batch", http.StatusCreated,
		overlayItemBatch(items, false, expected)))
	if r.Rev != expected+1 || r.ParentRev != expected || r.ItemCount != len(items) {
		t.Fatalf("batch revision = %+v, expected parent %d and %d items", r, expected, len(items))
	}
}

func (f *stage8Fixture) envelope(tb testing.TB) actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain] {
	tb.Helper()
	var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
	if err := f.cluster.Space(stage8Space).GetStateManager().Get(tb.Context(), actorrt.KeyActorEnvelope, &env); err != nil {
		tb.Fatalf("read actor envelope: %v", err)
	}
	return env
}

type stage8ApplyResult struct {
	OverlayID   string                       `json:"overlay_id"`
	Status      domain.OverlayStatus         `json:"status"`
	Revision    uint64                       `json:"applied_revision_id"`
	OperationID string                       `json:"operation_id"`
	SoftDrift   bool                         `json:"soft_drift"`
	BaseBefore  uint64                       `json:"base_rev_before"`
	Phase       collab.OverlayApplySagaPhase `json:"saga_phase"`
}

func (f *stage8Fixture) apply(tb testing.TB, path string, rev uint64, operation string) stage8ApplyResult {
	tb.Helper()
	r := stage6Decode[stage8ApplyResult](tb, f.rest(tb, http.MethodPost, path+"/apply", http.StatusOK,
		stage8Body{"expected_overlay_rev": rev, "operation_id": operation}))
	if r.OverlayID != strings.TrimPrefix(path, overlayAPIPath+"/") || r.Status != domain.OverlayApplied || r.OperationID != operation || r.Phase != collab.OverlaySagaCompleted {
		tb.Fatalf("completed overlay apply = %+v", r)
	}
	return r
}

func stage8Entity(id string) domain.OverlayItem {
	return domain.OverlayItem{Kind: domain.ItemEntityReg, EntityReg: &domain.EntityMeta{
		EntityID: id, OwnerSpacePath: stage8Space, ObjectKind: domain.ObjectKindEntity, Visibility: domain.VisibilityPublic,
	}}
}

const stage8Predicate = "listed"

func stage8Evidence(id string, author protocol.CallerPrincipal) domain.WriteMutation {
	return v2FactMutation(stage8Space, "obs:"+id, "claim:"+id, stage8Predicate, domain.PolarityPositive, author, v2Person(id, id))
}

func (f *stage8Fixture) mutate(tb testing.TB, mutation domain.WriteMutation) uint64 {
	tb.Helper()
	return f.mutateAt(tb, stage8Space, mutation)
}

func (f *stage8Fixture) mutateAt(tb testing.TB, spacePath string, mutation domain.WriteMutation) uint64 {
	tb.Helper()
	r := stage6Decode[space.ApplyMutationResp](tb, f.rest(tb, http.MethodPost, "/api/v1/spaces/mutations", http.StatusOK,
		stage8Body{"space_path": spacePath, "summary": "Base evidence", "mutation": mutation}))
	if !r.Accepted || r.Result.Outcome != domain.OutcomeCommitted || r.Result.Revision == nil || r.Result.Revision.RevID == 0 {
		tb.Fatalf("base mutation did not commit: %+v", r)
	}
	return r.Result.Revision.RevID
}

func (f *stage8Fixture) warm(tb testing.TB) uint64 {
	tb.Helper()
	// Install the ontology before the measured space's first write. A warmup
	// that changes local terms would cache a different ancestor digest from Apply.
	f.mutateAt(tb, "/", domain.WriteMutation{Terms: []domain.TermDef{
		{Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1, Visibility: domain.VisibilityPublic},
		{Name: stage8Predicate, Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "subject", EntityKind: "person"}}, Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1, Visibility: domain.VisibilityPublic},
	}})
	f.rest(tb, http.MethodPut, "/api/v1/spaces/imports", http.StatusOK,
		stage8Body{"space_path": stage8Space, "imports": v2RootImports()})
	before := f.spy.counts()
	rev := f.mutate(tb, stage8Evidence("base:market", adminPrincipal))
	f.spy.check(tb, "warmup", before, stage8Calls{mutations: 1})
	cache := f.envelope(tb).Domain.EvalSnapCache
	if cache == nil || cache.Snapshot == nil || cache.NextRevID != rev+1 || len(cache.Snapshot.Facts) == 0 {
		tb.Fatalf("baseline write did not warm a populated actor cache at revision %d: %+v", rev, cache)
	}
	return rev
}

func stage8EvidenceItems(id string, author protocol.CallerPrincipal) []domain.OverlayItem {
	m := stage8Evidence(id, author)
	return []domain.OverlayItem{
		{Kind: domain.ItemObservation, Observation: &m.Observations[0]},
		{Kind: domain.ItemMention, Mention: &m.Mentions[0]},
		{Kind: domain.ItemClaim, Claim: &m.Claims[0]},
	}
}

func stage8ImportItems(start, count int) []domain.OverlayItem {
	items := make([]domain.OverlayItem, 0, 5*count)
	for i := start; i < start+count; i++ {
		id := fmt.Sprintf("entity:issuer-%04d", i)
		items = append(items, stage8Entity(id), overlayWikiItem(id, fmt.Sprintf("# Issuer %d\n\nListed on the exchange.", i), 0, false))
		items = append(items, stage8EvidenceItems(id, adminPrincipal)...)
	}
	return items
}

func (f *stage8Fixture) stage(tb testing.TB, path string, items []domain.OverlayItem) {
	tb.Helper()
	r := stage6Decode[map[string]int](tb, f.rest(tb, http.MethodPost, path+"/items:batch", http.StatusOK,
		stage8Body{"stage_only": true, "items": items}))
	if r["staged"] != len(items) {
		tb.Fatalf("staged = %v, want %d items", r, len(items))
	}
}

func (f *stage8Fixture) checkpoint(tb testing.TB, path string, itemCount int) {
	tb.Helper()
	r := stage6Decode[domain.OverlayRevision](tb, f.rest(tb, http.MethodPost, path+"/checkpoint", http.StatusCreated,
		stage8Body{"expected_overlay_rev": 0, "summary": "Market import"}))
	if r.Rev != 1 || r.ParentRev != 0 || r.ItemCount != itemCount {
		tb.Fatalf("checkpoint = %+v, want first revision with %d items", r, itemCount)
	}
}

func (f *stage8Fixture) checkImportApply(tb testing.TB, path string, baseRev uint64, entities int) {
	tb.Helper()
	before := f.spy.counts()
	r := f.apply(tb, path, 1, "stage8-market-import")
	f.spy.check(tb, "apply", before, stage8Calls{mutations: 1})
	env := f.envelope(tb)
	cache := env.Domain.EvalSnapCache
	if cache == nil || cache.Snapshot == nil || !cache.CacheHit || cache.LastEvalCount != 1 || cache.NextRevID != baseRev+2 {
		tb.Fatalf("apply must commit a warm cache with one evaluation: %+v", cache)
	}
	if r.Revision != baseRev+1 || len(env.Domain.State.Ledger.Claims) != entities+1 || len(cache.Snapshot.Facts) != entities+1 {
		tb.Fatalf("applied revision = %d (base %d), claims = %d, facts = %d, want %d imported plus baseline",
			r.Revision, baseRev, len(env.Domain.State.Ledger.Claims), len(cache.Snapshot.Facts), entities)
	}
}

func stage8CE23(t *testing.T) {
	store, _ := stage8OpenStore(t, ":memory:")
	f := newStage8Fixture(t, server.Options{CollabStore: store})
	baseRev := f.warm(t)
	overlay := f.create(t, adminHeaders())
	if overlay.BaseRevID != baseRev {
		t.Fatalf("overlay base = %d, want warmed revision %d", overlay.BaseRevID, baseRev)
	}
	path := overlayAPIPath + "/" + overlay.OverlayID
	before := f.spy.counts()
	const batches, perBatch = 5, 40
	for i := range batches {
		f.stage(t, path, stage8ImportItems(i*perBatch, perBatch))
	}
	f.checkpoint(t, path, batches*perBatch*5)
	f.spy.check(t, "stage and checkpoint", before, stage8Calls{})
	f.checkImportApply(t, path, baseRev, batches*perBatch)
	catalog := stage6Decode[catalogEnvelope](t, f.rest(t, http.MethodGet, "/api/v1/catalog", http.StatusOK, nil)).Catalog
	for i := range batches * perBatch {
		id := fmt.Sprintf("entity:issuer-%04d", i)
		if catalog.EntityRegistry[id].OwnerSpacePath != stage8Space {
			t.Fatalf("imported entity %s is missing from the base catalog", id)
		}
	}
	for _, i := range []int{0, batches*perBatch - 1} {
		id := fmt.Sprintf("entity:issuer-%04d", i)
		wiki, err := store.GetWikiDocument(t.Context(), id, 0)
		if err != nil || wiki.Version != 1 || wiki.ContentMarkdown != fmt.Sprintf("# Issuer %d\n\nListed on the exchange.", i) {
			t.Fatalf("imported Wiki %s = %+v (%v)", id, wiki, err)
		}
	}
}

func TestStage8_ProofsLockIntegrity(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "verification", "tla", "generated", "proofs.lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	lock := stage6Decode[struct {
		Proofs map[string]struct {
			Name      string `json:"spec_name"`
			SHA256    string `json:"sha256"`
			Generated int64  `json:"states_generated"`
			Distinct  int64  `json:"distinct_states"`
		} `json:"proofs"`
	}](t, raw)
	for _, name := range []string{"EryaCluster", "Space", "SpaceCatalog", "EventJournal", "PeerLink", "WorkerTicket", "DraftSession", "ProcessSpawn", "OverlayLifecycle"} {
		p, ok := lock.Proofs[name]
		if _, err := hex.DecodeString(p.SHA256); !ok || p.Name != name || len(p.SHA256) != 64 || err != nil || p.Generated <= 0 || p.Distinct <= 0 || p.Distinct > p.Generated {
			t.Errorf("invalid proof entry for %s: %+v", name, p)
		}
	}
}

const stage8Inbox = "/api/v1/inbox?kind=OVERLAY"

func (f *stage8Fixture) inbox(t *testing.T) []server.InboxItem {
	t.Helper()
	return stage6Decode[server.InboxResp](t, f.rest(t, http.MethodGet, stage8Inbox, http.StatusOK, nil)).Items
}

func (f *stage8Fixture) requireNoSaga(t *testing.T, store collab.Store, id string) {
	t.Helper()
	if saga, err := overlayStoreFrom(store).GetOverlayApplySaga(t.Context(), id); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("rejected Apply created a saga: %+v (err=%v)", saga, err)
	}
}

func TestStage8Overlay_RejectionMatrix(t *testing.T) {
	t.Parallel()
	t.Run("CE-24_stale_review_revision", stage8CE24)
	t.Run("CE-25_soft_drift_and_same_wiki_conflict", stage8CE25)
}

func stage8CE24(t *testing.T) {
	t.Parallel()
	store, _ := stage8OpenStore(t, ":memory:")
	f := newStage8Fixture(t, server.Options{CollabStore: store})
	setSpaceAgentMode(t, f.testAPI, stage8Space, domain.AgentModeReviewRequired)
	const writer = "user:stage8-author"
	grantTestPermission(t, f.testAPI, adminHeaders(), stage8Space, writer, int(domain.PermRead|domain.PermWrite))
	author := userHeaders(writer)
	id := f.create(t, author).OverlayID
	path := overlayAPIPath + "/" + id
	for rev := uint64(0); rev < 3; rev++ {
		f.commit(t, author, path, rev, stage8Entity(fmt.Sprintf("entity:review-%d", rev+1)))
	}
	pending := stage6Decode[server.OverlayDetail](t, f.restAs(t, author, http.MethodPost, path+"/submit-review", http.StatusOK,
		stage8Body{"expected_overlay_rev": 3}))
	cards := f.inbox(t)
	if pending.Status != domain.OverlayPendingReview || len(cards) != 1 || cards[0].OverlayID != id || cards[0].CurrentRev != 3 {
		t.Fatalf("reviewer did not see v3: status=%s inbox=%+v", pending.Status, cards)
	}
	const added = "entity:review-4"
	f.commit(t, author, path, 3, stage8Entity(added))
	before := f.spy.counts()
	catalogBefore := f.rest(t, http.MethodGet, "/api/v1/catalog", http.StatusOK, nil)
	rec := stage8Request(t, f.handler, adminHeaders(), http.MethodPost, path+"/apply", stage8Body{"expected_overlay_rev": cards[0].CurrentRev})
	assertAPIError(t, rec.Code, http.StatusConflict, server.ErrCodeStaleOverlayRevision, rec.Body.Bytes())
	f.spy.check(t, "stale review", before, stage8Calls{})
	f.requireNoSaga(t, store, id)
	if !bytes.Equal(catalogBefore, f.rest(t, http.MethodGet, "/api/v1/catalog", http.StatusOK, nil)) {
		t.Fatal("the stale review changed the live catalog")
	}
	cards = f.inbox(t)
	if len(cards) != 1 || cards[0].OverlayID != id || cards[0].CurrentRev != 4 {
		t.Fatalf("refreshed inbox did not show v4: %+v", cards)
	}
	f.apply(t, path, cards[0].CurrentRev, "approve-reviewed-v4")
	catalog := stage6Decode[catalogEnvelope](t, f.rest(t, http.MethodGet, "/api/v1/catalog", http.StatusOK, nil)).Catalog
	if catalog.EntityRegistry[added].OwnerSpacePath != stage8Space || len(f.inbox(t)) != 0 {
		t.Fatalf("v4 entity missing from the base or applied review still in inbox: %+v", catalog.EntityRegistry[added])
	}
}

func (f *stage8Fixture) publishWiki(t *testing.T, id string, base uint64, markdown string) collab.WikiDocument {
	t.Helper()
	r := stage6Decode[server.WikiPutResp](t, f.rest(t, http.MethodPut, wikiAPI+url.PathEscape(id), http.StatusOK,
		server.WikiPutReq{BaseVersion: base, ContentMarkdown: markdown, Summary: "Base wiki edit"}))
	if r.Document == nil || r.Document.Version != base+1 || r.Document.EntityID != id || r.Document.ContentMarkdown != markdown {
		t.Fatalf("unexpected base Wiki write: %+v", r)
	}
	return *r.Document
}

func stage8CE25(t *testing.T) {
	t.Parallel()
	store, _ := stage8OpenStore(t, ":memory:")
	f := newStage8Fixture(t, server.Options{CollabStore: store})
	f.warm(t)
	const page, unrelated = "entity:shared-wiki", "entity:unrelated"
	overlayRegisterEntity(t, f.testAPI, stage8Space, page, domain.VisibilityPublic)
	baseWiki := f.publishWiki(t, page, 0, "# Base Wiki")
	soft := f.create(t, adminHeaders())
	softPath := overlayAPIPath + "/" + soft.OverlayID
	f.commit(t, adminHeaders(), softPath, 0, overlayWikiItem(page, "# Overlay text", baseWiki.Version, false))
	overlayRegisterEntity(t, f.testAPI, stage8Space, unrelated, domain.VisibilityPublic)
	driftRev := f.mutate(t, stage8Evidence(unrelated, adminPrincipal))
	if state := f.envelope(t).Domain.State; driftRev <= soft.BaseRevID || state.NextRevID != driftRev+1 || state.Ledger.Claims["claim:"+unrelated].ID == "" {
		t.Fatalf("unrelated claim failed to advance the base from %d to %d", soft.BaseRevID, driftRev)
	}
	if r := f.apply(t, softPath, 1, "allow-unrelated-drift"); !r.SoftDrift || r.BaseBefore != driftRev {
		t.Fatalf("apply did not report real soft drift: %+v", r)
	}
	applied, err := store.GetWikiDocument(t.Context(), page, 0)
	if err != nil || applied.Version != baseWiki.Version+1 || applied.ContentMarkdown != "# Overlay text" {
		t.Fatalf("soft drift did not write the Wiki: %+v (%v)", applied, err)
	}

	conflict := f.create(t, adminHeaders())
	conflictPath := overlayAPIPath + "/" + conflict.OverlayID
	item := overlayWikiItem(page, "# This must not publish", applied.Version, false)
	f.commit(t, adminHeaders(), conflictPath, 0, item, stage8Entity("entity:must-not-register"))
	liveEdit := f.publishWiki(t, page, applied.Version, "# Owner's newer base Wiki")
	before := f.spy.counts()
	base := f.baseBytes(t, page)
	rec := stage8Request(t, f.handler, adminHeaders(), http.MethodPost, conflictPath+"/apply", stage8Body{"expected_overlay_rev": 1})
	assertAPIError(t, rec.Code, http.StatusConflict, server.ErrCodeOverlayConflict, rec.Body.Bytes())
	details := stage6Decode[struct {
		Details struct {
			Conflicts []domain.OverlayConflict `json:"conflicts"`
		} `json:"details"`
	}](t, rec.Body.Bytes()).Details
	want := domain.OverlayConflict{Kind: domain.ConflictWikiVersion, ItemKey: item.ItemKey(),
		Detail: fmt.Sprintf("wiki %q base version %d, current %d", page, applied.Version, liveEdit.Version)}
	if !slices.Equal(details.Conflicts, []domain.OverlayConflict{want}) {
		t.Fatalf("conflicts = %+v, want precisely %+v", details.Conflicts, want)
	}
	f.spy.check(t, "same-Wiki conflict", before, stage8Calls{})
	f.requireNoSaga(t, store, conflict.OverlayID)
	f.checkBaseBytes(t, page, base)
}

func (f *stage8Fixture) baseBytes(t *testing.T, wikiID string) [3][]byte {
	t.Helper()
	// Fence asynchronous catalog updates from the fixture's legitimate base writes.
	// Drain again for the comparison so an unexpected update cannot arrive later.
	if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatalf("drain base outbox before snapshot: %v", err)
	}
	return [3][]byte{
		f.rest(t, http.MethodGet, "/api/v1/catalog", http.StatusOK, nil),
		f.rest(t, http.MethodPost, "/api/v1/spaces/query", http.StatusOK, stage8Body{"space_path": stage8Space, "kind": space.QueryRawState}),
		f.rest(t, http.MethodGet, wikiAPI+url.PathEscape(wikiID), http.StatusOK, nil),
	}
}

func (f *stage8Fixture) checkBaseBytes(t *testing.T, wikiID string, before [3][]byte) {
	t.Helper()
	after := f.baseBytes(t, wikiID)
	for i, name := range []string{"catalog", "space state and ledger", "Wiki"} {
		if !bytes.Equal(before[i], after[i]) {
			t.Errorf("%s changed\nbefore: %s\n after: %s", name, before[i], after[i])
		}
	}
}

func TestStage8Overlay_Adversarial(t *testing.T) {
	// Probe 1: CE-26 interleaves revision writes, review replies, rollback and historical reads.
	// Probe 2: CE-23 keeps entity and Wiki entries with identical raw IDs through checkpoint and Apply.
	// Probe 3: CE-23 observes actor calls and the envelope; CE-27 reopens SQLite and inspects live base data.
	// Probe 4: CE-27 fails the saga checkpoint after actor commit, then recovers and checks discard purity.
	// Probe 5: CE-26 round-trips UTF-8 Markdown and anchored comments via the real REST routes.
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"CE-23_batched_import_single_eval", stage8CE23},
		{"CE-26_rollback_preserves_history_and_comment_anchors", stage8CE26},
		{"CE-27_post_commit_restart_and_discard_purity", stage8CE27},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func stage8CE26(t *testing.T) {
	store, _ := stage8OpenStore(t, ":memory:")
	f := newStage8Fixture(t, server.Options{CollabStore: store})
	const reviewer = "user:stage8-reviewer"
	grantTestPermission(t, f.testAPI, adminHeaders(), stage8Space, reviewer, int(domain.PermRead|domain.PermWrite))
	id := f.create(t, adminHeaders()).OverlayID
	path := overlayAPIPath + "/" + id
	const alpha, beta = "entity:rollback-alpha", "entity:rollback-beta"
	const original, expanded = "# 初版 — α", "# 第三版 — α"
	f.commit(t, adminHeaders(), path, 0, stage8Entity(alpha), overlayWikiItem(alpha, original, 0, false))
	first := stage8Comment(t, f, adminHeaders(), path, "初版 review", "entity:"+alpha, "", adminPrincipal)
	f.commit(t, adminHeaders(), path, 1, stage8Entity(beta))
	second := stage8Comment(t, f, userHeaders(reviewer), path, "Please keep this node", "entity:"+beta, first.CommentID,
		protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: reviewer})
	f.commit(t, adminHeaders(), path, 2, overlayWikiItem(alpha, expanded, 0, false))
	third := stage8Comment(t, f, adminHeaders(), path, "Updated the text", "entity:"+alpha, second.CommentID, adminPrincipal)
	comments := []collab.ReviewComment{first, second, third}

	revisions := func() []domain.OverlayRevision {
		t.Helper()
		return stage6Decode[[]domain.OverlayRevision](t, f.rest(t, http.MethodGet, path+"/revisions", http.StatusOK, nil))
	}
	history := revisions()
	for _, pair := range [][2]uint64{{3, 1}, {4, 3}} {
		parent, target := pair[0], pair[1]
		r := stage6Decode[domain.OverlayRevision](t, f.rest(t, http.MethodPost, path+"/rollback", http.StatusCreated,
			stage8Body{"expected_overlay_rev": parent, "target_rev": target}))
		if r.Rev != parent+1 || r.ParentRev != parent || r.RestoredFromRev != target {
			t.Fatalf("unexpected rollback revision: %+v", r)
		}
		all := revisions()
		if len(all) != int(r.Rev) || !reflect.DeepEqual(all[:len(all)-1], history) || !reflect.DeepEqual(all[len(all)-1], r) {
			t.Fatalf("rollback rewrote history: before=%+v after=%+v", history, all)
		}
		history = all
		checkStage8Rollback(t, f, path, target, r.Rev, comments)
		graph := stage6Decode[overlayGraphWire](t, f.rest(t, http.MethodGet,
			fmt.Sprintf("%s/graph-diff?rev=%d&diff_only=true", path, r.Rev), http.StatusOK, nil))
		if !slices.ContainsFunc(graph.Nodes, func(n overlayGraphNodeWire) bool { return n.EntityID == alpha && n.CommentCount == 2 }) ||
			slices.ContainsFunc(graph.Nodes, func(n overlayGraphNodeWire) bool { return n.EntityID == beta && n.CommentCount == 1 }) != (target == 3) {
			t.Fatalf("v%d graph did not reattach the comments for restored v%d: %+v", r.Rev, target, graph.Nodes)
		}
	}
	for _, v := range []struct {
		rev      uint64
		markdown string
		beta     bool
	}{{1, original, false}, {2, original, true}, {3, expanded, true}, {4, original, false}, {5, expanded, true}} {
		q := "?rev=" + strconv.FormatUint(v.rev, 10)
		view := stage6Decode[struct {
			Markdown string `json:"content_markdown"`
		}](t, f.rest(t, http.MethodGet, path+"/entities/"+url.PathEscape(alpha)+q, http.StatusOK, nil))
		if view.Markdown != v.markdown {
			t.Errorf("v%d Wiki = %q, want %q", v.rev, view.Markdown, v.markdown)
		}
		want := http.StatusNotFound
		if v.beta {
			want = http.StatusOK
		}
		f.rest(t, http.MethodGet, path+"/entities/"+url.PathEscape(beta)+q, want, nil)
	}
}

func stage8Comment(t *testing.T, f *stage8Fixture, headers map[string]string, path, body, anchor, parent string, author protocol.CallerPrincipal) collab.ReviewComment {
	t.Helper()
	c := stage6Decode[collab.ReviewComment](t, f.restAs(t, headers, http.MethodPost, path+"/comments", http.StatusCreated,
		stage8Body{"body": body, "anchor_ref": anchor, "parent_comment_id": parent}))
	if c.CommentID == "" || c.TargetID != strings.TrimPrefix(path, overlayAPIPath+"/") || c.TargetKind != collab.CommentTargetOverlay ||
		c.Body != body || c.AnchorRef != anchor || c.ParentCommentID != parent || c.AuthorPrincipal != author {
		t.Fatalf("persisted comment = %+v, want author %+v anchor %q parent %q", c, author, anchor, parent)
	}
	return c
}

func checkStage8Rollback(t *testing.T, f *stage8Fixture, path string, target, restored uint64, want []collab.ReviewComment) {
	t.Helper()
	diff := stage6Decode[domain.OverlayItemDiff](t, f.rest(t, http.MethodGet, fmt.Sprintf("%s/diff?from_rev=%d&to_rev=%d", path, target, restored), http.StatusOK, nil))
	if len(diff.Added)+len(diff.Modified)+len(diff.Removed) != 0 {
		t.Fatalf("v%d differs from rollback target v%d: %+v", restored, target, diff)
	}
	got := stage6Decode[server.CommentsResp](t, f.rest(t, http.MethodGet, path+"/comments", http.StatusOK, nil)).Comments
	if len(got) != len(want) {
		t.Fatalf("v%d comments = %+v, want %+v", restored, got, want)
	}
	for _, c := range want {
		if !slices.ContainsFunc(got, func(g collab.ReviewComment) bool { return reflect.DeepEqual(g, c) }) {
			t.Errorf("v%d lost or changed comment %+v; got %+v", restored, c, got)
		}
	}
}

// Fail before recording SPACE_MUTATED, leaving only the actor's durable receipt
// to tell the restarted service that Step 3 already committed.
type stage8CrashStore struct {
	collab.OverlayStore
	failPhase  collab.OverlayApplySagaPhase
	injections atomic.Int64
}

func (s *stage8CrashStore) UpsertOverlayApplySaga(ctx context.Context, saga collab.OverlayApplySaga) error {
	if saga.Phase == s.failPhase && s.injections.CompareAndSwap(0, 1) {
		return fmt.Errorf("injected stop before persisting %s", saga.Phase)
	}
	return s.OverlayStore.UpsertOverlayApplySaga(ctx, saga)
}

func stage8CE27(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "overlay.sqlite")
	store, closeStore := stage8OpenStore(t, dbPath)
	fault := &stage8CrashStore{OverlayStore: overlayStoreFrom(store), failPhase: collab.OverlaySagaSpaceMutated}
	f := newStage8Fixture(t, server.Options{CollabStore: store, OverlayStore: fault})
	baseRev := f.warm(t)
	const page, operation = "entity:saga-wiki", "approve-once-after-crash"
	overlayRegisterEntity(t, f.testAPI, stage8Space, page, domain.VisibilityPublic)
	original := f.publishWiki(t, page, 0, "# Before the saga")
	id := f.create(t, adminHeaders()).OverlayID
	path := overlayAPIPath + "/" + id
	items := append(stage8EvidenceItems(page, adminPrincipal), overlayWikiItem(page, "# Exactly one update", original.Version, false))
	f.commit(t, adminHeaders(), path, 0, items...)
	before := f.spy.counts()
	f.rest(t, http.MethodPost, path+"/apply", http.StatusInternalServerError,
		stage8Body{"expected_overlay_rev": 1, "operation_id": operation})
	f.spy.check(t, "before restart", before, stage8Calls{mutations: 1})
	saga, err := fault.GetOverlayApplySaga(t.Context(), id)
	if err != nil || fault.injections.Load() != 1 || saga.Phase != collab.OverlaySagaEntitiesRegistered || saga.AppliedRevisionID != 0 || saga.OperationID != operation {
		t.Fatalf("injected crash did not leave the pre-Step-3 saga: %+v, injections=%d, err=%v", saga, fault.injections.Load(), err)
	}
	committed := f.envelope(t).Domain.State
	if committed.NextRevID != baseRev+2 || committed.Ledger.Claims["claim:"+page].ID == "" {
		t.Fatalf("the actor did not commit before the crash: next revision %d, claims %+v", committed.NextRevID, committed.Ledger.Claims)
	}
	if doc, err := store.GetWikiDocument(t.Context(), page, 0); err != nil || !reflect.DeepEqual(doc, original) {
		t.Fatalf("Wiki changed before recovery: %+v (%v)", doc, err)
	}

	f.closeServer()
	closeStore()
	// The L3 process restarts over a new SQLite handle and the same actor host.
	reopened, _ := stage8OpenStore(t, dbPath)
	f.mount(t, server.Options{CollabStore: reopened})
	r := f.apply(t, path, 1, operation)
	if r.Revision != baseRev+1 || !reflect.DeepEqual(f.envelope(t).Domain.State.Revisions, committed.Revisions) {
		t.Fatalf("recovery did not reuse the committed revision: %+v", r)
	}
	updated, err := reopened.GetWikiDocument(t.Context(), page, 0)
	if err != nil || updated.Version != original.Version+1 || updated.ContentMarkdown != "# Exactly one update" {
		t.Fatalf("Wiki after recovery = %+v (%v)", updated, err)
	}
	base := f.baseBytes(t, page)
	if replay := f.apply(t, path, 1, operation); replay != r {
		t.Fatalf("replayed Apply = %+v, initial recovered Apply = %+v", replay, r)
	}
	f.spy.check(t, "recovery and duplicate replay", before, stage8Calls{mutations: 1})
	f.checkBaseBytes(t, page, base)

	const abandoned = "entity:discard-candidate"
	discard := f.create(t, adminHeaders())
	discardPath := overlayAPIPath + "/" + discard.OverlayID
	discardItems := append(stage8EvidenceItems(abandoned, adminPrincipal), stage8Entity(abandoned), overlayWikiItem(page, "# Discard this edit", updated.Version, false))
	f.commit(t, adminHeaders(), discardPath, 0, discardItems...)
	result := stage6Decode[server.OverlayDetail](t, f.rest(t, http.MethodPost, discardPath+"/discard", http.StatusOK, nil))
	if result.Status != domain.OverlayDiscarded || result.AppliedRevisionID != 0 {
		t.Fatalf("discarded overlay = %+v", result)
	}
	f.checkBaseBytes(t, page, base)
	f.spy.check(t, "through discard", before, stage8Calls{mutations: 1})
	if doc, err := reopened.GetWikiDocument(t.Context(), page, 0); err != nil || !reflect.DeepEqual(doc, updated) {
		t.Fatalf("replay or discard changed the stored Wiki document: %+v (%v)", doc, err)
	}
	// Discard must preserve every immutable base Wiki row, not just the latest.
	for version, want := range map[uint64]collab.WikiDocument{1: original, 2: updated} {
		got, err := reopened.GetWikiDocument(t.Context(), page, version)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("Discard changed base Wiki v%d: got %+v want %+v (err=%v)", version, got, want, err)
		}
	}
	if _, err := reopened.GetWikiDocument(t.Context(), page, 3); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("Discard created an unexpected base Wiki v3: %v", err)
	}
	stage8CE27WikiReplay(t)
}

// Fail after actor and Wiki commits but before the WIKI_AND_LINKS_APPLIED checkpoint.
func stage8CE27WikiReplay(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "wiki-replay.sqlite")
	store, closeStore := stage8OpenStore(t, dbPath)
	fault := &stage8CrashStore{OverlayStore: overlayStoreFrom(store), failPhase: collab.OverlaySagaWikiAndLinksApplied}
	f := newStage8Fixture(t, server.Options{CollabStore: store, OverlayStore: fault})
	baseRev := f.warm(t)
	const page, operation = "entity:saga-wiki-replay", "wiki-checkpoint-crash"
	overlayRegisterEntity(t, f.testAPI, stage8Space, page, domain.VisibilityPublic)
	v1 := f.publishWiki(t, page, 0, "# Replay base")
	id := f.create(t, adminHeaders()).OverlayID
	path := overlayAPIPath + "/" + id
	f.commit(t, adminHeaders(), path, 0, append(stage8EvidenceItems(page, adminPrincipal), overlayWikiItem(page, "# Durable v2", v1.Version, false))...)
	before := f.spy.counts()
	f.rest(t, http.MethodPost, path+"/apply", http.StatusInternalServerError,
		stage8Body{"expected_overlay_rev": 1, "operation_id": operation})
	f.spy.check(t, "Wiki checkpoint failure", before, stage8Calls{mutations: 1})
	saga, err := fault.GetOverlayApplySaga(t.Context(), id)
	v2, wikiErr := store.GetWikiDocument(t.Context(), page, 0)
	if err != nil || saga.Phase != collab.OverlaySagaSpaceMutated || saga.AppliedRevisionID != baseRev+1 || fault.injections.Load() != 1 {
		t.Fatalf("expected durable SPACE_MUTATED after Wiki checkpoint failure: %+v injections=%d err=%v", saga, fault.injections.Load(), err)
	}
	wantV2 := collab.WikiDocument{EntityID: page, Version: 2, ContentMarkdown: "# Durable v2", AuthorPrincipal: adminPrincipal}
	if wikiErr != nil || v2.Version != wantV2.Version || v2.ContentMarkdown != wantV2.ContentMarkdown {
		t.Fatalf("Wiki v2 was not committed before checkpoint failure: %+v (%v)", v2, wikiErr)
	}
	committed := f.envelope(t).Domain.State
	f.closeServer()
	closeStore()
	reopened, _ := stage8OpenStore(t, dbPath)
	f.mount(t, server.Options{CollabStore: reopened})
	r := f.apply(t, path, 1, operation)
	if r.Revision != baseRev+1 || !reflect.DeepEqual(f.envelope(t).Domain.State.Revisions, committed.Revisions) {
		t.Fatalf("Wiki replay did not reuse actor receipt: %+v", r)
	}
	gotV2, err := reopened.GetWikiDocument(t.Context(), page, 0)
	if err != nil || !reflect.DeepEqual(gotV2, v2) {
		t.Fatalf("replay rewrote stored Wiki v2: got %+v want %+v err=%v", gotV2, v2, err)
	}
	if _, err := reopened.GetWikiDocument(t.Context(), page, 3); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("replay created Wiki v3: %v", err)
	}
	f.spy.check(t, "Wiki replay", before, stage8Calls{mutations: 1})
}

func stage8MCP(t *testing.T, h http.Handler, token, tool string, args stage8Body, wantError bool) []byte {
	t.Helper()
	const method = "tools/call"
	version := mcpserver.ProtocolVersion20260728
	rec := stage8Request(t, h, map[string]string{
		server.HeaderDelegationToken: token,
		"Accept":                     "application/json, text/event-stream", "Mcp-Protocol-Version": version,
		"Mcp-Method": method, "Mcp-Name": tool,
	}, http.MethodPost, "/mcp", stage8Body{
		"jsonrpc": "2.0", "id": 95, "method": method,
		"params": stage8Body{"name": tool, "arguments": args, "_meta": stage8Body{
			"io.modelcontextprotocol/protocolVersion":    version,
			"io.modelcontextprotocol/clientCapabilities": stage8Body{},
			"io.modelcontextprotocol/clientInfo":         stage8Body{"name": "slice-095-test", "version": "1"},
		}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("%s MCP HTTP %d: %s", tool, rec.Code, rec.Body.String())
	}
	raw := rec.Body.Bytes()
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		for line := range bytes.Lines(raw) {
			if data, ok := bytes.CutPrefix(line, []byte("data: ")); ok {
				raw = bytes.TrimSpace(data)
				break
			}
		}
	}
	r := stage6Decode[struct {
		ID     int             `json:"id"`
		Error  json.RawMessage `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}](t, raw)
	if r.ID != 95 || len(r.Error) != 0 || r.Result.IsError != wantError || len(r.Result.Content) != 1 || r.Result.Content[0].Type != "text" {
		t.Fatalf("%s: expected one MCP text result (isError=%v): %s", tool, wantError, raw)
	}
	return []byte(r.Result.Content[0].Text)
}

func TestStage8Overlay_CE28_MCPImportInboxReviewCLIApply(t *testing.T) {
	t.Parallel()
	store, _ := stage8OpenStore(t, ":memory:")
	backend, err := search.OpenSQLiteFTS5(t.Context(), filepath.Join(t.TempDir(), "search.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := backend.Close(); err != nil {
			t.Error(err)
		}
	})
	f := newStage8Fixture(t, server.Options{CollabStore: store, SearchBackend: backend})
	f.warm(t)
	setSpaceAgentMode(t, f.testAPI, stage8Space, domain.AgentModeReviewRequired)
	const writer, agent = "user:stage8-writer", "agent:stage8-importer"
	grantTestPermission(t, f.testAPI, adminHeaders(), stage8Space, writer, int(domain.PermRead|domain.PermWrite))
	setAgentCeiling(t, f.testAPI, agent, domain.PermRead|domain.PermWrite, []string{stage8Space})
	issued := stage6Decode[collab.IssuedDelegation](t, f.restAs(t, userHeaders(writer), http.MethodPost, "/api/v1/auth/delegations", http.StatusCreated,
		server.DelegationCreateReq{AgentID: agent, SpacePrefix: stage8Space, TTLSeconds: 3600,
			Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite, collab.DelegationScopeWikiPublish}}))
	if issued.Token == "" {
		t.Fatal("missing Agent delegation token")
	}
	ownerIssued := stage6Decode[collab.IssuedDelegation](t, f.rest(t, http.MethodPost, "/api/v1/auth/delegations", http.StatusCreated,
		server.DelegationCreateReq{AgentID: agent, SpacePrefix: stage8Space, TTLSeconds: 3600,
			Scopes: []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite, collab.DelegationScopeWikiPublish}}))
	if ownerIssued.Token == "" || ownerIssued.Credential.OwnerUserID != adminPrincipal.IdentityID {
		t.Fatalf("missing Owner-issued Agent delegation: %+v", ownerIssued)
	}
	principal := protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: agent, OnBehalfOfUser: writer}
	const first, second = "entity:ce28quartz", "entity:ce28onyx"
	const markdown, description, note = "# Quartz prospectus", "Imported prospectuses for approval", "Checked against the source filing"
	d := stage6Decode[server.OverlayDetail](t, stage8MCP(t, f.handler, issued.Token, "overlay_create",
		stage8Body{"space_path": stage8Space, "title": "Issuer prospectuses"}, false))
	if err := domain.ValidateOverlayID(d.OverlayID); err != nil || d.AuthorPrincipal != principal || d.CurrentRev != 0 {
		t.Fatalf("MCP overlay used the wrong principal or initial state: %+v (%v)", d, err)
	}
	call := func(tool string, args stage8Body, wantError bool) []byte {
		t.Helper()
		args["overlay_id"] = d.OverlayID
		return stage8MCP(t, f.handler, issued.Token, tool, args, wantError)
	}
	batches := [][]domain.OverlayItem{
		{stage8Entity(first), overlayWikiItem(first, markdown, 0, false)},
		append([]domain.OverlayItem{stage8Entity(second)}, stage8EvidenceItems(first, principal)...),
	}
	for _, items := range batches {
		staged := stage6Decode[map[string]int](t, call("overlay_batch_write", stage8Body{"items": items, "stage_only": true}, false))
		if staged["staged"] != len(items) {
			t.Fatalf("MCP staged %v, want %d items", staged, len(items))
		}
	}
	v1 := stage6Decode[domain.OverlayRevision](t, call("overlay_checkpoint", stage8Body{"expected_overlay_rev": 0}, false))
	if v1.Rev != 1 || v1.ItemCount != len(batches[0])+len(batches[1]) || v1.AuthorPrincipal != principal {
		t.Fatalf("unexpected MCP checkpoint: %+v", v1)
	}
	updated := stage6Decode[server.OverlayDetail](t, call("overlay_update_description", stage8Body{
		"expected_description_version": d.DescriptionVersion, "description_markdown": description,
	}, false))
	if updated.DescriptionMarkdown != description || updated.DescriptionVersion != d.DescriptionVersion+1 || updated.CurrentRev != v1.Rev {
		t.Fatalf("MCP description edit = %+v", updated)
	}
	comment := stage6Decode[collab.ReviewComment](t, call("overlay_comment_add", stage8Body{"body": note, "anchor_ref": "entity:" + first}, false))
	if comment.CommentID == "" || comment.AuthorPrincipal != principal || comment.TargetID != d.OverlayID || comment.AnchorRef != "entity:"+first || comment.Body != note {
		t.Fatalf("MCP review comment = %+v", comment)
	}
	pending := stage6Decode[server.OverlayDetail](t, call("overlay_submit_review", stage8Body{"expected_overlay_rev": v1.Rev}, false))
	if pending.Status != domain.OverlayPendingReview || pending.CurrentRev != v1.Rev {
		t.Fatalf("MCP submit-review = %+v", pending)
	}
	path := overlayAPIPath + "/" + d.OverlayID
	ownerCall := func(tool string, args stage8Body, wantError bool) []byte {
		t.Helper()
		args["overlay_id"] = d.OverlayID
		return stage8MCP(t, f.handler, ownerIssued.Token, tool, args, wantError)
	}
	f.checkStage8ReviewGate(t, store, call, ownerCall, delegatedAgentHeaders(agent, issued.Token),
		delegatedAgentHeaders(agent, ownerIssued.Token), userHeaders(writer), path, d.OverlayID, first, v1.Rev)
	f.approveStage8Inbox(t, path, d.OverlayID, first, second, description, v1.Rev)
	f.checkStage8Search(t, backend, first, markdown)
}

func (f *stage8Fixture) checkStage8ReviewGate(t *testing.T, store collab.Store,
	call, ownerCall func(string, stage8Body, bool) []byte, agent, ownerAgent, writer map[string]string,
	path, id, entity string, rev uint64) {
	t.Helper()
	before := f.spy.counts()
	pendingBefore := f.inbox(t)
	for name, invoke := range map[string]func(string, stage8Body, bool) []byte{"non-owner Agent": call, "Owner-delegated Agent": ownerCall} {
		problem := stage6Decode[server.APIError](t, invoke("overlay_apply", stage8Body{"expected_overlay_rev": rev}, true))
		if problem.Code != server.ErrCodeOverlayReviewRequired || problem.Message == "" {
			t.Fatalf("%s MCP direct Apply was not blocked by the review rule: %+v", name, problem)
		}
	}
	for _, headers := range []map[string]string{agent, ownerAgent, writer} {
		rec := stage8Request(t, f.handler, headers, http.MethodPost, path+"/apply", stage8Body{"expected_overlay_rev": rev})
		assertAPIError(t, rec.Code, http.StatusForbidden, server.ErrCodeOverlayReviewRequired, rec.Body.Bytes())
	}
	f.spy.check(t, "direct Apply before owner approval", before, stage8Calls{})
	f.requireNoSaga(t, store, id)
	if pendingAfter := f.inbox(t); !reflect.DeepEqual(pendingAfter, pendingBefore) || len(pendingAfter) != 1 || pendingAfter[0].CurrentRev != rev {
		t.Fatalf("rejected Agent Apply changed pending Inbox card: before=%+v after=%+v", pendingBefore, pendingAfter)
	}
	f.rest(t, http.MethodGet, wikiAPI+url.PathEscape(entity), http.StatusNotFound, nil)
	for _, caseID := range []string{"", "old-stage8-case"} {
		rec := stage8Request(t, f.handler, adminHeaders(), http.MethodPost, "/api/v1/spaces/query", stage8Body{
			"space_path": stage8Space, "kind": space.QueryRawState, "case_id": caseID,
		})
		var want []string
		if caseID != "" {
			want = []string{"true"}
		}
		if got := rec.Header().Values("Deprecation"); rec.Code != http.StatusOK || !slices.Equal(got, want) {
			t.Fatalf("case_id=%q: HTTP %d, Deprecation=%q, want 200 and %q: %s", caseID, rec.Code, got, want, rec.Body.String())
		}
	}
}

func (f *stage8Fixture) approveStage8Inbox(t *testing.T, path, id, first, second, description string, rev uint64) {
	t.Helper()
	cards := f.inbox(t)
	if len(cards) != 1 || cards[0].Kind != server.InboxOverlay || cards[0].OverlayID != id || cards[0].CurrentRev != rev ||
		cards[0].DescriptionExcerpt != description || cards[0].UnresolvedCommentCount == nil || *cards[0].UnresolvedCommentCount != 1 {
		t.Fatalf("Owner inbox = %+v, want the submitted revision, description and comment", cards)
	}
	card := cards[0]
	graph := stage6Decode[overlayGraphWire](t, f.rest(t, http.MethodGet, fmt.Sprintf("%s/graph-diff?rev=%d&diff_only=true&max_nodes=10", path, card.CurrentRev), http.StatusOK, nil))
	if graph.Truncated || len(graph.Nodes) != 2 || !slices.ContainsFunc(graph.Nodes, func(n overlayGraphNodeWire) bool {
		return n.EntityID == first && n.Status == "ADDED" && n.WikiChanged && n.CommentCount == 1
	}) || !slices.ContainsFunc(graph.Nodes, func(n overlayGraphNodeWire) bool {
		return n.EntityID == second && n.Status == "ADDED" && !n.WikiChanged
	}) {
		t.Fatalf("Owner graph preflight did not show both additions: %+v", graph)
	}

	endpoint := httptest.NewServer(f.handler)
	t.Cleanup(endpoint.Close)
	var stdout, stderr bytes.Buffer
	const operation = "owner-approve-095"
	args := []string{"--server", endpoint.URL, "--principal-kind", "USER", "--identity", "user:admin", "--json",
		"overlay", "apply", card.OverlayID, "--expected-rev", strconv.FormatUint(card.CurrentRev, 10), "--operation-id", operation}
	if err := cli.ExecuteContext(t.Context(), args, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("Owner CLI approval: %v (stderr: %s)", err, stderr.String())
	}
	r := stage6Decode[stage8ApplyResult](t, stdout.Bytes())
	if r.OverlayID != id || r.Status != domain.OverlayApplied || r.OperationID != operation || r.Revision == 0 || r.Phase != collab.OverlaySagaCompleted {
		t.Fatalf("Owner CLI approval = %+v", r)
	}
	if cards := f.inbox(t); len(cards) != 0 {
		t.Fatalf("applied overlay still in inbox: %+v", cards)
	}
}

func (f *stage8Fixture) checkStage8Search(t *testing.T, backend search.ProjectionBackend, entity, markdown string) {
	t.Helper()
	if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
	source, err := server.NewJournalSource(f.cluster.Invoker())
	if err != nil {
		t.Fatal(err)
	}
	idx, err := search.NewIndexer(source, backend, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := idx.SyncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	query := url.Values{"q": {strings.TrimPrefix(entity, "entity:")}, "space": {stage8Space}, "kind": {string(search.DocEntity)}}
	hits := stage6Decode[search.SearchResponse](t, f.rest(t, http.MethodGet, "/api/v1/search?"+query.Encode(), http.StatusOK, nil)).Hits
	if !slices.ContainsFunc(hits, func(hit search.SearchHit) bool {
		return hit.EntityID == entity && hit.SpacePath == stage8Space && hit.Kind == search.DocEntity
	}) {
		t.Fatalf("applied entity %s absent from search: %+v", entity, hits)
	}
	wiki := stage6Decode[server.WikiReadResp](t, f.rest(t, http.MethodGet, wikiAPI+url.PathEscape(entity), http.StatusOK, nil))
	if wiki.Version != 1 || wiki.EntityID != entity || wiki.ContentMarkdown != markdown {
		t.Fatalf("applied Wiki = %+v", wiki)
	}
}
