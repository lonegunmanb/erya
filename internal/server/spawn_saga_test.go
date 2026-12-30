package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const (
	spawnSpace     = "/spawn-leasing"
	spawnSpaceB    = "/spawn-leasing-b"
	spawnDefID     = "process_def:spawn-lease"
	spawnEventType = "type:ViewingEvent"
	spawnCustType  = "type:Customer"
	spawnPropType  = "type:Property"
	spawnGuardName = "viewing_room_ok"
	spawnGuardRule = `viewing_room_ok(E) :- confirmed_room(E, "301").`
)

const spawnProcessMarkdown = `# Spawn Lease Process
[[process_meta:process_def:spawn-lease|Spawn Lease]]
[[role:customer->type:Customer|Customer]]
[[role:property->type:Property|Property]]
[[state:created*initial|Created]]
[[state:viewed*terminal|Viewed]]
[[spawn:auto_lease@on:type:ViewingEvent#key:customer,property#init:created|Auto Lease]]
[[transition:first_view(created->viewed)@on:type:ViewingEvent#match:customer,property#guard:viewing_room_ok|First View]]`

var errSpawnInjectedFault = errors.New("injected spawn saga fault")

// spawnSagaWire forwards SpaceActor spawn reservation RPCs to MemCluster
// and provides deterministic fault injection and independent RPC spy counters.
type spawnSagaWire struct {
	relayInvoker
	cluster *actorhost.MemCluster

	failReserve         atomic.Bool
	failRegisterEntity  atomic.Bool
	failRegisterManif   atomic.Bool
	failMarkActivated   atomic.Bool
	blockMarkActivated  atomic.Bool
	reserveCalls        atomic.Int32
	registerEntityCalls atomic.Int32
	markActivatedCalls  atomic.Int32
}

func (w *spawnSagaWire) InvokeActor(ctx context.Context, actorType, id, method string, body []byte) ([]byte, error) {
	if actorType == "SpaceCatalogActor" && id == "global" {
		switch method {
		case "RegisterEntity":
			w.registerEntityCalls.Add(1)
			if w.failRegisterEntity.Swap(false) {
				return nil, errSpawnInjectedFault
			}
			return processPublishActorCall(ctx, body, w.cluster.Catalog().RegisterEntity)
		case "RegisterManifest":
			if w.failRegisterManif.Swap(false) {
				return nil, errSpawnInjectedFault
			}
			return processPublishActorCall(ctx, body, w.cluster.Catalog().RegisterManifest)
		case "GetManifest":
			return processPublishActorCall(ctx, body, w.cluster.Catalog().GetManifest)
		}
	}
	if actorType == "SpaceActor" {
		switch method {
		case "ReserveProcessSpawn":
			w.reserveCalls.Add(1)
			if w.failReserve.Swap(false) {
				return nil, errSpawnInjectedFault
			}
			return processPublishActorCall(ctx, body, w.cluster.Space(id).ReserveProcessSpawn)
		case "MarkProcessSpawnActivated":
			w.markActivatedCalls.Add(1)
			if w.blockMarkActivated.Load() || w.failMarkActivated.Swap(false) {
				return nil, errSpawnInjectedFault
			}
			return processPublishActorCall(ctx, body, w.cluster.Space(id).MarkProcessSpawnActivated)
		case "ReleaseFailedSpawnReservation":
			return processPublishActorCall(ctx, body, w.cluster.Space(id).ReleaseFailedSpawnReservation)
		case "MarkProcessSpawnTerminated":
			return processPublishActorCall(ctx, body, w.cluster.Space(id).MarkProcessSpawnTerminated)
		case "ListActiveProcessSpawns":
			return processPublishActorCall(ctx, body, w.cluster.Space(id).ListActiveProcessSpawns)
		case "ListPendingProcessSpawns":
			return processPublishActorCall(ctx, body, w.cluster.Space(id).ListPendingProcessSpawns)
		case "QuerySchemaDependencies":
			return processPublishActorCall(ctx, body, w.cluster.Space(id).QuerySchemaDependencies)
		}
	}
	return w.relayInvoker.InvokeActor(ctx, actorType, id, method, body)
}

type spawnWikiStoreFaults struct {
	collab.Store
	failPutInstance atomic.Bool
	putInstanceHits atomic.Int32
}

func (s *spawnWikiStoreFaults) PutWikiDocument(ctx context.Context, base uint64, doc collab.WikiDocument) (collab.WikiDocument, error) {
	if strings.HasPrefix(doc.EntityID, "obj:") {
		s.putInstanceHits.Add(1)
		if s.failPutInstance.Swap(false) {
			return collab.WikiDocument{}, errSpawnInjectedFault
		}
	}
	return s.Store.PutWikiDocument(ctx, base, doc)
}

type spawnFixture struct {
	t       *testing.T
	dbPath  string
	cluster *actorhost.MemCluster
	wire    *spawnSagaWire
	store   *spawnWikiStoreFaults
	srv     *server.Server
	api     *testAPI
}

func newSpawnFixture(t *testing.T, durableDB bool) *spawnFixture {
	t.Helper()
	dbPath := ":memory:"
	if durableDB {
		dbPath = filepath.Join(t.TempDir(), "spawn_collab.db")
	}
	rawStore, err := collab.OpenSQLiteStore(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	store := &spawnWikiStoreFaults{Store: rawStore}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("new mem cluster: %v", err)
	}
	t.Cleanup(func() {
		if err := cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
			t.Error(err)
		}
		if err := cluster.Close(); err != nil {
			t.Error(err)
		}
	})
	wire := &spawnSagaWire{relayInvoker: cluster.Invoker(), cluster: cluster}
	srv, err := server.NewServer(wire, server.Options{CollabStore: store})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	t.Cleanup(srv.Close)

	f := &spawnFixture{
		t:       t,
		dbPath:  dbPath,
		cluster: cluster,
		wire:    wire,
		store:   store,
		srv:     srv,
		api:     &testAPI{cluster: cluster, handler: srv.Handler()},
	}
	f.seedOntologyAndSpace(spawnSpace)
	return f
}

func (f *spawnFixture) restartServer() {
	f.t.Helper()
	f.srv.Close()
	if f.dbPath != ":memory:" {
		if err := f.store.Close(); err != nil {
			f.t.Fatalf("close sqlite store before restart: %v", err)
		}
		reopened, err := collab.OpenSQLiteStore(f.t.Context(), f.dbPath)
		if err != nil {
			f.t.Fatalf("reopen sqlite store: %v", err)
		}
		f.store = &spawnWikiStoreFaults{Store: reopened}
	}
	srv, err := server.NewServer(f.wire, server.Options{CollabStore: f.store})
	if err != nil {
		f.t.Fatalf("restart server: %v", err)
	}
	f.srv = srv
	f.api = &testAPI{cluster: f.cluster, handler: srv.Handler()}
}

func (f *spawnFixture) seedOntologyAndSpace(spacePath string) {
	f.t.Helper()
	stage6Setup(f.t, f.api, spacePath)
	roles2 := []domain.RoleDef{{Name: "subject", EntityKind: "event"}, {Name: "room", EntityKind: "string"}}
	instRoles := []domain.RoleDef{{Name: "subject", EntityKind: "event"}, {Name: "type", EntityKind: "type"}}
	role3 := []domain.RoleDef{
		{Name: "subject", EntityKind: "event"},
		{Name: "role_name", EntityKind: "string"},
		{Name: "object", EntityKind: "string"},
	}
	v2ApplyMutation(f.t, f.api, adminHeaders(), "/", "Seed spawn ontology terms and guard", domain.WriteMutation{
		Terms: []domain.TermDef{
			spaceTerm("type", domain.TermEntityKind, nil, false),
			spaceTerm("event", domain.TermEntityKind, nil, false),
			spaceTerm("process", domain.TermEntityKind, nil, false),
			spaceTerm("process_def", domain.TermEntityKind, nil, false),
			spaceTerm("customer", domain.TermEntityKind, nil, false),
			spaceTerm("property", domain.TermEntityKind, nil, false),
			spaceTerm("instance_of", domain.TermPredicate, instRoles, false),
			spaceTerm("role", domain.TermPredicate, role3, false),
			spaceTerm("room", domain.TermPredicate, roles2, false),
			spaceTerm("confirmed_room", domain.TermPredicate, roles2, false),
			spaceTerm(spawnGuardName, domain.TermPredicate, roles2[:1], false),
		},
		Rules: []domain.RuleDef{{
			ID:            spawnGuardName,
			HeadPredicate: spawnGuardName,
			HeadArity:     1,
			MangleClause:  spawnGuardRule,
			Lifecycle:     domain.LifecycleActive,
			OriginSpace:   "/",
			Version:       1,
			Visibility:    domain.VisibilityPublic,
		}},
	}, http.StatusOK)

	f.registerEntity(spawnEventType, spacePath, domain.ObjectKindType)
	f.registerEntity(spawnCustType, spacePath, domain.ObjectKindType)
	f.registerEntity(spawnPropType, spacePath, domain.ObjectKindType)
	f.registerEntity(spawnDefID, spacePath, domain.ObjectKindProcessDefinition)
	f.publishWiki(spawnEventType, 0, "[[type_meta:type:ViewingEvent|ViewingEvent]]")
	f.publishWiki(spawnCustType, 0, "[[type_meta:type:Customer|Customer]]")
	f.publishWiki(spawnPropType, 0, "[[type_meta:type:Property|Property]]")
	f.publishWiki(spawnDefID, 0, spawnProcessMarkdown)
}

func (f *spawnFixture) registerEntity(entityID, spacePath string, kind domain.ObjectKind) {
	f.t.Helper()
	resp, err := f.cluster.Catalog().RegisterEntity(f.t.Context(), catalog.RegisterEntityReq{
		EntityID:       entityID,
		OwnerSpacePath: spacePath,
		ObjectKind:     kind,
		Visibility:     domain.VisibilityPublic,
	})
	if err != nil || resp == nil {
		f.t.Fatalf("register %s in %s: resp=%+v err=%v", entityID, spacePath, resp, err)
	}
}

func (f *spawnFixture) publishWiki(entityID string, baseVersion uint64, markdown string) {
	f.t.Helper()
	body, err := json.Marshal(map[string]any{
		"base_version":     baseVersion,
		"content_markdown": markdown,
		"summary":          "publish " + entityID,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/wiki/"+entityID, bytes.NewReader(body))
	for k, v := range adminHeaders() {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.api.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		f.t.Fatalf("PUT /api/v1/wiki/%s status=%d body=%s", entityID, rec.Code, rec.Body.String())
	}
}

func (f *spawnFixture) seedEventClaims(spacePath, eventID, customerID, propertyID, roomVal string, contested bool) {
	f.t.Helper()
	f.registerEntity(eventID, spacePath, domain.ObjectKindEvent)
	obsID := "obs-" + eventID
	claims := []domain.Claim{
		{
			ID:            "clm-type-" + eventID,
			ObsID:         obsID,
			Predicate:     "instance_of",
			ArgMentionIDs: []string{eventID, spawnEventType},
			Polarity:      domain.PolarityPositive,
			Author:        protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		},
		{
			ID:               "clm-cust-" + eventID,
			ObsID:            obsID,
			Predicate:        domain.RolePredicate,
			ArgMentionIDs:    []string{eventID, "customer", customerID},
			ScalarArgIndexes: []int{1, 2},
			Polarity:         domain.PolarityPositive,
			Author:           protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		},
		{
			ID:               "clm-prop-" + eventID,
			ObsID:            obsID,
			Predicate:        domain.RolePredicate,
			ArgMentionIDs:    []string{eventID, "property", propertyID},
			ScalarArgIndexes: []int{1, 2},
			Polarity:         domain.PolarityPositive,
			Author:           protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		},
	}
	if roomVal != "" {
		claims = append(claims, domain.Claim{
			ID:               "clm-room-" + eventID,
			ObsID:            obsID,
			Predicate:        "room",
			ArgMentionIDs:    []string{eventID, roomVal},
			ScalarArgIndexes: []int{1},
			Polarity:         domain.PolarityPositive,
			Author:           protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		})
	}
	if contested {
		claims = append(claims, domain.Claim{
			ID:            "clm-refute-" + eventID,
			ObsID:         obsID,
			Predicate:     "instance_of",
			ArgMentionIDs: []string{eventID, spawnEventType},
			Polarity:      domain.PolarityNegative,
			Author:        protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		})
	}
	v2ApplyMutation(f.t, f.api, adminHeaders(), spacePath, "Seed event claims for "+eventID, domain.WriteMutation{
		Observations: []domain.Observation{{
			ID:         obsID,
			SpacePath:  spacePath,
			SourceID:   "src:" + eventID,
			SourceKind: domain.SourceFirsthandWitness,
			Excerpt:    "event " + eventID,
			Author:     protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		}},
		Claims: claims,
	}, http.StatusOK)
}

func (f *spawnFixture) getCatalogHTTP() (int, domain.CatalogState) {
	f.t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/catalog", nil)
	for k, v := range adminHeaders() {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.api.handler.ServeHTTP(rec, req)
	var resp struct {
		Catalog domain.CatalogState `json:"catalog"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	return rec.Code, resp.Catalog
}

func (f *spawnFixture) previewHTTP(entityID string) (int, domain.GraphPreviewResp) {
	f.t.Helper()
	body, _ := json.Marshal(map[string]any{"entity_id": entityID})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/entities/preview", bytes.NewReader(body))
	for k, v := range adminHeaders() {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.api.handler.ServeHTTP(rec, req)
	var resp domain.GraphPreviewResp
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	return rec.Code, resp
}

func (f *spawnFixture) getWikiHTTP(entityID string) int {
	f.t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/wiki/"+entityID, nil)
	for k, v := range adminHeaders() {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.api.handler.ServeHTTP(rec, req)
	return rec.Code
}

func TestSpawnSaga_CompletesFourStepAndEvaluatesFirstTransitionSeparately(t *testing.T) {
	t.Run("event_publish_completes_four_step_saga_and_advances_when_guard_true", func(t *testing.T) {
		f := newSpawnFixture(t, false)
		eventID := "event:view-301"
		f.seedEventClaims(spawnSpace, eventID, "customer:alice", "property:apt-301", "301", false)

		// Publishing the event Wiki triggers the wiki_sync -> spawn_saga hook.
		f.publishWiki(eventID, 0, "# Viewing 301\nCustomer visited apartment 301.")

		active, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(active.Spawns) != 1 {
			t.Fatalf("active spawns = %+v, err=%v; want 1 active instance", active, err)
		}
		inst := active.Spawns[0]
		if inst.Status != space.SpawnStatusActive || inst.TriggerEventID != eventID || inst.ProcessDefID != spawnDefID {
			t.Fatalf("unexpected active reservation: %+v", inst)
		}

		// Verify Step 2 catalog registration with ObjectKindProcessInstance.
		code, cat := f.getCatalogHTTP()
		if code != http.StatusOK {
			t.Fatalf("GET /api/v1/catalog status=%d", code)
		}
		meta, ok := cat.EntityRegistry[inst.ReservedInstanceID]
		if !ok || meta.EffectiveObjectKind() != domain.ObjectKindProcessInstance || meta.OwnerSpacePath != spawnSpace {
			t.Fatalf("catalog entity meta = %+v (ok=%v); want process_instance in %s", meta, ok, spawnSpace)
		}

		// Verify Step 3 Wiki document contains [[process_bind:...]] and spawned_by_event_id provenance.
		doc, err := f.store.GetWikiDocument(t.Context(), inst.ReservedInstanceID, 0)
		if err != nil {
			t.Fatalf("GetWikiDocument(%s): %v", inst.ReservedInstanceID, err)
		}
		if !strings.Contains(doc.ContentMarkdown, "[[process_bind:"+spawnDefID+"@1|") ||
			!strings.Contains(doc.ContentMarkdown, "spawned_by_event_id: "+eventID) ||
			!strings.Contains(doc.ContentMarkdown, "spawn_operation_id: "+inst.OperationID) {
			t.Fatalf("unexpected spawned wiki markdown:\n%s", doc.ContentMarkdown)
		}

		// Verify Step 4 external visibility on preview and wiki endpoints.
		if previewCode, _ := f.previewHTTP(inst.ReservedInstanceID); previewCode != http.StatusOK {
			t.Fatalf("preview activated instance status=%d, want 200", previewCode)
		}
		if wikiCode := f.getWikiHTTP(inst.ReservedInstanceID); wikiCode != http.StatusOK {
			t.Fatalf("GET /api/v1/wiki activated instance status=%d, want 200", wikiCode)
		}
	})

	t.Run("first_transition_does_not_unconditionally_advance_when_guard_unsatisfied", func(t *testing.T) {
		f := newSpawnFixture(t, false)
		// Room 302 does NOT satisfy viewing_room_ok(E) :- confirmed_room(E, "301").
		eventID := "event:view-302-no-advance"
		f.seedEventClaims(spawnSpace, eventID, "customer:bob", "property:apt-302", "302", false)

		results, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			eventID,
		)
		if err != nil || len(results) != 1 {
			t.Fatalf("EvaluateAndSpawnForEvent = %+v, err=%v; want 1 result", results, err)
		}
		res := results[0]
		if !res.Activated || res.Status != space.SpawnStatusActive {
			t.Fatalf("expected activated instance, got %+v", res)
		}
		if res.FirstTransition == nil {
			t.Fatalf("expected first transition evaluation result, got nil (err=%q)", res.FirstTransitionError)
		}
		if res.FirstTransition.Advanced || res.FirstTransition.FinalStateID != "created" {
			t.Fatalf("first transition must not advance when guard is unsatisfied: %+v", res.FirstTransition)
		}
	})

	t.Run("first_transition_advances_when_guard_satisfied", func(t *testing.T) {
		f := newSpawnFixture(t, false)
		eventID := "event:view-301-advance"
		f.seedEventClaims(spawnSpace, eventID, "customer:carol", "property:apt-301", "301", false)

		results, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			eventID,
		)
		if err != nil || len(results) != 1 {
			t.Fatalf("EvaluateAndSpawnForEvent = %+v, err=%v; want 1 result", results, err)
		}
		res := results[0]
		if res.FirstTransition == nil {
			t.Fatalf("expected first transition result, got nil (err=%q)", res.FirstTransitionError)
		}
		if !res.FirstTransition.Advanced || res.FirstTransition.InitialStateID != "created" || res.FirstTransition.FinalStateID != "viewed" {
			t.Fatalf("first transition = %+v; want Advanced=true created->viewed", res.FirstTransition)
		}
	})
}

func TestSpawnSaga_CrashBeforeAndAfterCatalogRegisterRecoversIdempotently(t *testing.T) {
	t.Run("crash_at_step1_reserve_leaves_no_orphan_and_retry_succeeds", func(t *testing.T) {
		f := newSpawnFixture(t, true)
		eventID := "event:crash-step1"
		f.seedEventClaims(spawnSpace, eventID, "customer:s1", "property:p1", "301", false)

		f.wire.failReserve.Store(true)
		_, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			eventID,
		)
		if !errors.Is(err, errSpawnInjectedFault) {
			t.Fatalf("step 1 fault err = %v; want %v", err, errSpawnInjectedFault)
		}
		pending, err := f.cluster.Space(spawnSpace).ListPendingProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(pending.Spawns) != 0 {
			t.Fatalf("pending spawns after step 1 failure = %+v, err=%v; want 0", pending, err)
		}

		// Retry succeeds cleanly.
		results, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			eventID,
		)
		if err != nil || len(results) != 1 || !results[0].Activated {
			t.Fatalf("retry after step 1 failure = %+v, err=%v", results, err)
		}
	})

	t.Run("crash_before_step2_catalog_register_recovers_idempotently", func(t *testing.T) {
		f := newSpawnFixture(t, true)
		eventID := "event:crash-before-step2"
		f.seedEventClaims(spawnSpace, eventID, "customer:s2", "property:p2", "301", false)

		f.wire.failRegisterEntity.Store(true)
		_, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			eventID,
		)
		if !errors.Is(err, errSpawnInjectedFault) {
			t.Fatalf("step 2 fault err = %v; want %v", err, errSpawnInjectedFault)
		}

		f.restartServer()
		report, err := f.srv.RecoverPendingSpawns(t.Context(), spawnSpace)
		if err != nil {
			t.Fatalf("RecoverPendingSpawns err=%v", err)
		}
		if report.PendingFound == 1 {
			if len(report.Recovered) != 1 || !report.Recovered[0].Activated {
				t.Fatalf("RecoverPendingSpawns = %+v", report)
			}
		} else if report.PendingFound != 0 || len(report.Failed) != 0 {
			t.Fatalf("RecoverPendingSpawns = %+v, err=%v", report, err)
		}

		// Second recovery pass is an idempotent no-op.
		report2, err := f.srv.RecoverPendingSpawns(t.Context(), spawnSpace)
		if err != nil || report2.PendingFound != 0 || len(report2.Recovered) != 0 {
			t.Fatalf("second RecoverPendingSpawns = %+v, err=%v; want 0 pending", report2, err)
		}
		active, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(active.Spawns) != 1 {
			t.Fatalf("active spawns = %+v, err=%v; want exactly 1", active, err)
		}
	})

	t.Run("crash_after_step2_before_step3_wiki_write_recovers_idempotently", func(t *testing.T) {
		f := newSpawnFixture(t, true)
		eventID := "event:crash-step3"
		f.seedEventClaims(spawnSpace, eventID, "customer:s3", "property:p3", "301", false)

		f.store.failPutInstance.Store(true)
		_, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			eventID,
		)
		if !errors.Is(err, errSpawnInjectedFault) {
			t.Fatalf("step 3 fault err = %v; want %v", err, errSpawnInjectedFault)
		}

		f.restartServer()
		report, err := f.srv.RecoverPendingSpawns(t.Context())
		if err != nil {
			t.Fatalf("RecoverPendingSpawns err=%v", err)
		}
		var instID string
		if report.PendingFound == 1 {
			if len(report.Recovered) != 1 || !report.Recovered[0].Activated {
				t.Fatalf("RecoverPendingSpawns = %+v", report)
			}
			instID = report.Recovered[0].InstanceID
		} else {
			if report.PendingFound != 0 || len(report.Failed) != 0 {
				t.Fatalf("RecoverPendingSpawns = %+v", report)
			}
			active, aerr := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
			if aerr != nil || len(active.Spawns) != 1 {
				t.Fatalf("active spawns after automatic startup recovery = %+v, err=%v; want 1", active, aerr)
			}
			instID = active.Spawns[0].ReservedInstanceID
		}
		doc, err := f.store.GetWikiDocument(t.Context(), instID, 0)
		if err != nil || doc.Version != 1 {
			t.Fatalf("recovered wiki doc = %+v, err=%v; want v1", doc, err)
		}
	})

	t.Run("crash_after_step3_before_step4_activate_recovers_idempotently", func(t *testing.T) {
		f := newSpawnFixture(t, true)
		eventID := "event:crash-step4"
		f.seedEventClaims(spawnSpace, eventID, "customer:s4", "property:p4", "301", false)

		f.wire.failMarkActivated.Store(true)
		_, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			eventID,
		)
		if !errors.Is(err, errSpawnInjectedFault) {
			t.Fatalf("step 4 fault err = %v; want %v", err, errSpawnInjectedFault)
		}

		putsBeforeRecovery := f.store.putInstanceHits.Load()
		f.restartServer()
		report, err := f.srv.RecoverPendingSpawns(t.Context(), spawnSpace)
		if err != nil {
			t.Fatalf("RecoverPendingSpawns err=%v", err)
		}
		var instID string
		if report.PendingFound == 1 {
			if len(report.Recovered) != 1 || !report.Recovered[0].Activated {
				t.Fatalf("RecoverPendingSpawns = %+v", report)
			}
			instID = report.Recovered[0].InstanceID
		} else {
			if report.PendingFound != 0 || len(report.Failed) != 0 {
				t.Fatalf("RecoverPendingSpawns = %+v", report)
			}
			active, aerr := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
			if aerr != nil || len(active.Spawns) != 1 {
				t.Fatalf("active spawns after automatic startup recovery = %+v, err=%v; want 1", active, aerr)
			}
			instID = active.Spawns[0].ReservedInstanceID
		}
		// Wiki doc was already written before crash; recovery MUST NOT rewrite it.
		if gotPuts := f.store.putInstanceHits.Load(); gotPuts != 0 {
			t.Fatalf("recovery after step 3 wrote wiki doc %d times; want 0 (idempotent reuse of existing doc, pre-restart puts=%d)", gotPuts, putsBeforeRecovery)
		}
		doc, err := f.store.GetWikiDocument(t.Context(), instID, 0)
		if err != nil || doc.Version != 1 {
			t.Fatalf("wiki doc after step 4 recovery = %+v, err=%v; want v1", doc, err)
		}
	})
}

// TestSpawnSaga_Adversarial covers the 5 mechanical adversarial probes:
// - Probe 1 (Sibling Entrypoints & Concurrency): pending_activation_invisible_to_catalog_preview_wiki_and_concurrent_recovery
// - Probe 2 (Shared Container & Key-Space Collision): concurrent_same_key_dedup_and_cross_space_isolation
// - Probe 3 (Independent Oracles & Lifecycle Survival): independent_spy_verifies_zero_duplicate_writes_across_restart
// - Probe 4 (Fault-Rollback Purity & Replay): terminated_instance_replay_blocked_and_contested_event_blocked
// - Probe 5 (Zero-Bypass External Seam & Boundary Inputs): boundary_inputs_and_non_event_zero_rpc_overhead
func TestSpawnSaga_Adversarial(t *testing.T) {
	t.Run("pending_activation_invisible_to_catalog_preview_wiki_and_concurrent_recovery", func(t *testing.T) {
		f := newSpawnFixture(t, false)
		eventID := "event:half-built-invisible"
		f.seedEventClaims(spawnSpace, eventID, "customer:inv", "property:inv-301", "301", false)

		// Block Step 4 so Steps 1, 2 (catalog register), and 3 (wiki write) succeed
		// while the reservation stays PENDING_ACTIVATION.
		f.wire.blockMarkActivated.Store(true)
		_, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			eventID,
		)
		if !errors.Is(err, errSpawnInjectedFault) {
			t.Fatalf("expected step 4 block fault, got %v", err)
		}

		pending, err := f.cluster.Space(spawnSpace).ListPendingProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(pending.Spawns) != 1 {
			t.Fatalf("pending spawns = %+v, err=%v; want 1", pending, err)
		}
		instID := pending.Spawns[0].ReservedInstanceID

		// 1. Active spawn list must NOT expose PENDING_ACTIVATION.
		active, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(active.Spawns) != 0 {
			t.Fatalf("ListActiveProcessSpawns leaked pending instance: %+v, err=%v", active, err)
		}

		// 2. GET /api/v1/catalog must NOT expose the PENDING_ACTIVATION instance.
		catCode, cat := f.getCatalogHTTP()
		if catCode != http.StatusOK {
			t.Fatalf("GET /api/v1/catalog status=%d", catCode)
		}
		if _, leaked := cat.EntityRegistry[instID]; leaked {
			t.Fatalf("GET /api/v1/catalog leaked PENDING_ACTIVATION instance %s", instID)
		}

		// 3. POST /api/v1/entities/preview must return 404 for the PENDING_ACTIVATION instance.
		if previewCode, _ := f.previewHTTP(instID); previewCode != http.StatusNotFound {
			t.Fatalf("POST /api/v1/entities/preview(%s) status=%d; want 404 while PENDING_ACTIVATION", instID, previewCode)
		}

		// 4. GET /api/v1/wiki/{instID} must return 404 while PENDING_ACTIVATION.
		if wikiCode := f.getWikiHTTP(instID); wikiCode != http.StatusNotFound {
			t.Fatalf("GET /api/v1/wiki/%s status=%d; want 404 while PENDING_ACTIVATION", instID, wikiCode)
		}

		// Unblock Step 4 and interleave concurrent sibling reads with RecoverPendingSpawns under -race.
		f.wire.blockMarkActivated.Store(false)
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			_, _ = f.srv.RecoverPendingSpawns(t.Context(), spawnSpace)
		}()
		go func() {
			defer wg.Done()
			_, _ = f.getCatalogHTTP()
		}()
		go func() {
			defer wg.Done()
			_, _ = f.previewHTTP(instID)
		}()
		wg.Wait()

		// After activation completes, catalog, preview, and wiki MUST expose the instance.
		catCode, cat = f.getCatalogHTTP()
		if catCode != http.StatusOK {
			t.Fatalf("GET /api/v1/catalog post-activation status=%d", catCode)
		}
		if _, visible := cat.EntityRegistry[instID]; !visible {
			t.Fatalf("activated instance %s missing from GET /api/v1/catalog", instID)
		}
		if previewCode, _ := f.previewHTTP(instID); previewCode != http.StatusOK {
			t.Fatalf("preview(%s) post-activation status=%d; want 200", instID, previewCode)
		}
	})

	t.Run("concurrent_same_key_dedup_and_cross_space_isolation", func(t *testing.T) {
		f := newSpawnFixture(t, false)
		stage6Setup(t, f.api, spawnSpaceB)
		const defB = "process_def:spawn-lease-b"
		f.registerEntity(defB, spawnSpaceB, domain.ObjectKindProcessDefinition)
		f.publishWiki(defB, 0, strings.ReplaceAll(spawnProcessMarkdown, spawnDefID, defB))

		f.seedEventClaims(spawnSpace, "event:dup-1", "customer:shared", "property:apt-1", "301", false)
		f.seedEventClaims(spawnSpace, "event:dup-2", "customer:shared", "property:apt-1", "301", false)
		f.seedEventClaims(spawnSpaceB, "event:other-space", "customer:shared", "property:apt-1", "301", false)

		// Publish both events in spawnSpace concurrently under -race.
		var wg sync.WaitGroup
		wg.Add(2)
		for _, id := range []string{"event:dup-1", "event:dup-2"} {
			evID := id
			go func() {
				defer wg.Done()
				_, _ = f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
					t.Context(),
					protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
					evID,
				)
			}()
		}
		wg.Wait()

		activeA, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(activeA.Spawns) != 1 {
			t.Fatalf("same-key concurrent events in %s produced %d active spawns; want 1", spawnSpace, len(activeA.Spawns))
		}

		// Same business key in spawnSpaceB must produce an independent instance.
		resB, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			"event:other-space",
		)
		if err != nil || len(resB) != 1 || !resB[0].Activated {
			t.Fatalf("spawn in %s = %+v, err=%v; want 1 activated", spawnSpaceB, resB, err)
		}
		if resB[0].InstanceID == activeA.Spawns[0].ReservedInstanceID {
			t.Fatalf("cross-space collision: both spaces returned identical instance %s", resB[0].InstanceID)
		}
	})

	t.Run("independent_spy_verifies_zero_duplicate_writes_across_restart", func(t *testing.T) {
		f := newSpawnFixture(t, true)
		eventID := "event:spy-oracle"
		f.seedEventClaims(spawnSpace, eventID, "customer:spy", "property:spy-1", "301", false)

		results, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			eventID,
		)
		if err != nil || len(results) != 1 || !results[0].Activated {
			t.Fatalf("initial spawn = %+v, err=%v", results, err)
		}
		regBefore := f.wire.registerEntityCalls.Load()
		actBefore := f.wire.markActivatedCalls.Load()

		// Restart and replay the exact same event + run RecoverPendingSpawns.
		f.restartServer()
		report, err := f.srv.RecoverPendingSpawns(t.Context(), spawnSpace)
		if err != nil || report.PendingFound != 0 {
			t.Fatalf("post-restart recovery = %+v, err=%v; want 0 pending", report, err)
		}
		replayResults, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			eventID,
		)
		if err != nil {
			t.Fatalf("replay err = %v", err)
		}
		if len(replayResults) != 0 {
			// EvaluateSpawn sees active instance -> REUSE_ACTIVE, not SPAWN.
			t.Fatalf("replay should not re-spawn; got %+v", replayResults)
		}
		if f.wire.registerEntityCalls.Load() != regBefore || f.wire.markActivatedCalls.Load() != actBefore {
			t.Fatalf("unexpected duplicate RPCs on replay: register=%d->%d activate=%d->%d",
				regBefore, f.wire.registerEntityCalls.Load(), actBefore, f.wire.markActivatedCalls.Load())
		}
	})

	t.Run("terminated_instance_replay_blocked_and_contested_event_blocked", func(t *testing.T) {
		f := newSpawnFixture(t, false)
		// 1. Contested event must be blocked by five-state gate before Step 1.
		contestedID := "event:contested-ev"
		f.seedEventClaims(spawnSpace, contestedID, "customer:con", "property:con-1", "301", true)
		resBefore := f.wire.reserveCalls.Load()
		contestedRes, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			contestedID,
		)
		if err != nil || len(contestedRes) != 0 || f.wire.reserveCalls.Load() != resBefore {
			t.Fatalf("contested event should not reserve: res=%+v err=%v reserveCalls=%d->%d",
				contestedRes, err, resBefore, f.wire.reserveCalls.Load())
		}

		// 2. Spawn P1, terminate it, replay E1 -> RECEIPT_HIT must NOT spawn P2; new E2 CAN spawn P2.
		e1 := "event:term-e1"
		f.seedEventClaims(spawnSpace, e1, "customer:term", "property:term-1", "301", false)
		r1, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			e1,
		)
		if err != nil || len(r1) != 1 || !r1[0].Activated {
			t.Fatalf("spawn E1 = %+v, err=%v", r1, err)
		}
		p1ID := r1[0].InstanceID
		if _, err := f.cluster.Space(spawnSpace).MarkProcessSpawnTerminated(t.Context(), space.MarkProcessSpawnTerminatedReq{
			OperationID:     r1[0].OperationID,
			TerminalStateID: "viewed",
		}); err != nil {
			t.Fatalf("MarkProcessSpawnTerminated: %v", err)
		}

		// Replaying old E1 after P1 terminated hits RECEIPT_HIT -> must NOT spawn P2.
		replayR1, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			e1,
		)
		if err != nil {
			t.Fatalf("replay E1 after termination err = %v", err)
		}
		if len(replayR1) != 1 || replayR1[0].ReserveOutcome != space.SpawnReserveReceiptHit || replayR1[0].Status != space.SpawnStatusTerminated || replayR1[0].InstanceID != p1ID {
			t.Fatalf("replay E1 after termination = %+v; want RECEIPT_HIT TERMINATED %s", replayR1, p1ID)
		}
		activeAfterReplay, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(activeAfterReplay.Spawns) != 0 {
			t.Fatalf("active spawns after replaying old E1 = %+v, err=%v; want 0", activeAfterReplay, err)
		}

		// New event E2 on same business key CAN open P2.
		e2 := "event:term-e2"
		f.seedEventClaims(spawnSpace, e2, "customer:term", "property:term-1", "301", false)
		r2, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			e2,
		)
		if err != nil || len(r2) != 1 || !r2[0].Activated || r2[0].InstanceID == p1ID {
			t.Fatalf("new event E2 after termination = %+v, err=%v; want new active P2 != %s", r2, err, p1ID)
		}
	})

	t.Run("boundary_inputs_and_non_event_zero_rpc_overhead", func(t *testing.T) {
		f := newSpawnFixture(t, false)
		// Invalid space path rejected cleanly.
		if _, err := f.srv.RecoverPendingSpawns(t.Context(), "not-a-valid-path"); err == nil {
			t.Fatal("expected error for invalid space path in RecoverPendingSpawns")
		}
		// Publishing a non-event entity performs zero spawn reserve RPCs.
		f.registerEntity("person:plain-user", spawnSpace, domain.ObjectKindEntity)
		resBefore := f.wire.reserveCalls.Load()
		f.publishWiki("person:plain-user", 0, "# Plain User\nNo event here.")
		if got := f.wire.reserveCalls.Load(); got != resBefore {
			t.Fatalf("non-event publish triggered %d reserve calls; want 0", got-resBefore)
		}
		// Nil coordinator safety.
		var nilServer *server.Server
		if report, err := nilServer.RecoverPendingSpawns(t.Context()); err != nil || report.SpacesScanned != 0 {
			t.Fatalf("nil Server.RecoverPendingSpawns = %+v, %v; want zero report, nil err", report, err)
		}
		if nilServer.SpawnSaga() != nil {
			t.Fatal("nil Server.SpawnSaga() should return nil")
		}
	})
}

type spawnStatusReadFaultWire struct {
	relayInvoker
	failPendingRead atomic.Bool
}

func (w *spawnStatusReadFaultWire) InvokeActor(ctx context.Context, actorType, id, method string, body []byte) ([]byte, error) {
	if actorType == "SpaceActor" && method == "ListPendingProcessSpawns" && w.failPendingRead.Load() {
		return nil, errSpawnInjectedFault
	}
	return w.relayInvoker.InvokeActor(ctx, actorType, id, method, body)
}

type spawnActivationNotifyWire struct {
	relayInvoker
	activated chan string
}

func (w *spawnActivationNotifyWire) InvokeActor(ctx context.Context, actorType, id, method string, body []byte) ([]byte, error) {
	raw, err := w.relayInvoker.InvokeActor(ctx, actorType, id, method, body)
	if actorType == "SpaceActor" && method == "MarkProcessSpawnActivated" && err == nil {
		var resp space.MarkProcessSpawnActivatedResp
		if json.Unmarshal(raw, &resp) == nil && resp.ReservedInstanceID != "" {
			select {
			case w.activated <- resp.ReservedInstanceID:
			default:
			}
		}
	}
	return raw, err
}

func (f *spawnFixture) createPendingAfterStep3(eventID string) string {
	f.t.Helper()
	f.seedEventClaims(spawnSpace, eventID, "customer:qc", "property:qc", "301", false)
	f.wire.failMarkActivated.Store(true)
	_, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
		f.t.Context(),
		protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		eventID,
	)
	if !errors.Is(err, errSpawnInjectedFault) {
		f.t.Fatalf("expected activation fault for %s, got %v", eventID, err)
	}
	pending, err := f.cluster.Space(spawnSpace).ListPendingProcessSpawns(f.t.Context(), space.ListProcessSpawnsReq{})
	if err != nil || len(pending.Spawns) != 1 {
		f.t.Fatalf("expected 1 pending spawn, got %+v err=%v", pending, err)
	}
	return pending.Spawns[0].ReservedInstanceID
}

func TestSpawnSaga_QCRegressions(t *testing.T) {
	t.Run("qc001_automatic_startup_recovery_without_manual_call", func(t *testing.T) {
		f := newSpawnFixture(t, true)
		origID := f.createPendingAfterStep3("event:qc001-auto-restart")

		f.srv.Close()
		notifyWire := &spawnActivationNotifyWire{
			relayInvoker: f.wire,
			activated:    make(chan string, 1),
		}
		restarted, err := server.NewServer(notifyWire, server.Options{CollabStore: f.store})
		if err != nil {
			t.Fatalf("restart NewServer: %v", err)
		}
		defer restarted.Close()
		f.api.handler = restarted.Handler()

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		select {
		case gotID := <-notifyWire.activated:
			if gotID != origID {
				t.Fatalf("auto-activated instance %q, want %q", gotID, origID)
			}
		case <-ctx.Done():
			t.Fatal("startup recovery did not automatically activate durable pending intent")
		}

		active, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(active.Spawns) != 1 || active.Spawns[0].ReservedInstanceID != origID {
			t.Fatalf("active spawns after auto-restart = %+v, err=%v; want single %s", active, err, origID)
		}
		doc, err := f.store.GetWikiDocument(t.Context(), origID, 0)
		if err != nil || doc.Version != 1 {
			t.Fatalf("wiki doc after auto-restart = %+v, err=%v; want v1", doc, err)
		}
	})

	t.Run("qc003_pending_status_read_fault_fails_closed_until_activated", func(t *testing.T) {
		f := newSpawnFixture(t, true)
		id := f.createPendingAfterStep3("event:qc003-read-fault")

		f.srv.Close()
		faultWire := &spawnStatusReadFaultWire{relayInvoker: f.wire}
		faultWire.failPendingRead.Store(true)
		srv, err := server.NewServer(faultWire, server.Options{CollabStore: f.store})
		if err != nil {
			t.Fatalf("NewServer with read fault: %v", err)
		}
		defer srv.Close()
		f.api.handler = srv.Handler()

		_, cat := f.getCatalogHTTP()
		if _, leaked := cat.EntityRegistry[id]; leaked {
			t.Fatalf("catalog leaked pending instance %s while ListPendingProcessSpawns failed", id)
		}
		if code, _ := f.previewHTTP(id); code == http.StatusOK {
			t.Fatalf("preview returned 200 for %s while ListPendingProcessSpawns failed", id)
		}
		if code := f.getWikiHTTP(id); code == http.StatusOK {
			t.Fatalf("wiki returned 200 for %s while ListPendingProcessSpawns failed", id)
		}

		// Clear fault, recover and activate, then verify all three routes expose the instance.
		faultWire.failPendingRead.Store(false)
		report, err := srv.RecoverPendingSpawns(t.Context(), spawnSpace)
		if err != nil {
			t.Fatalf("RecoverPendingSpawns after fault cleared err=%v", err)
		}
		if report.PendingFound == 1 {
			if len(report.Recovered) != 1 || !report.Recovered[0].Activated {
				t.Fatalf("RecoverPendingSpawns after fault cleared = %+v", report)
			}
		} else {
			if report.PendingFound != 0 || len(report.Failed) != 0 {
				t.Fatalf("RecoverPendingSpawns after fault cleared = %+v", report)
			}
			active, aerr := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
			if aerr != nil || len(active.Spawns) != 1 || active.Spawns[0].ReservedInstanceID != id {
				t.Fatalf("active spawns after automatic startup recovery = %+v, err=%v; want %s", active, aerr, id)
			}
		}
		_, cat = f.getCatalogHTTP()
		if _, ok := cat.EntityRegistry[id]; !ok {
			t.Fatalf("activated instance %s missing from catalog", id)
		}
		if code, _ := f.previewHTTP(id); code != http.StatusOK {
			t.Fatalf("activated preview(%s) = %d, want 200", id, code)
		}
		if code := f.getWikiHTTP(id); code != http.StatusOK {
			t.Fatalf("activated wiki(%s) = %d, want 200", id, code)
		}
	})

	t.Run("qc004_process_replay_and_diff_upgrade_hide_pending_until_activated", func(t *testing.T) {
		f := newSpawnFixture(t, false)
		id := f.createPendingAfterStep3("event:qc004-process-routes")

		callProcessRoute := func(route, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/processes/"+id+"/"+route, strings.NewReader(body))
			for k, v := range adminHeaders() {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			f.api.handler.ServeHTTP(rec, req)
			return rec
		}

		replayBody := `{"effective_at":"2026-12-26T00:00:00Z","known_at":"2026-12-26T00:00:00Z"}`
		diffBody := `{"target_def_version":1,"effective_at":"2026-12-26T00:00:00Z","known_at":"2026-12-26T00:00:00Z"}`
		if rec := callProcessRoute("replay", replayBody); rec.Code != http.StatusNotFound {
			t.Fatalf("pending replay status=%d body=%s; want 404", rec.Code, rec.Body.String())
		}
		if rec := callProcessRoute("diff-upgrade", diffBody); rec.Code != http.StatusNotFound {
			t.Fatalf("pending diff-upgrade status=%d body=%s; want 404", rec.Code, rec.Body.String())
		}

		report, err := f.srv.RecoverPendingSpawns(t.Context(), spawnSpace)
		if err != nil || len(report.Recovered) != 1 || !report.Recovered[0].Activated {
			t.Fatalf("RecoverPendingSpawns = %+v, err=%v", report, err)
		}
		if rec := callProcessRoute("replay", replayBody); rec.Code != http.StatusOK {
			t.Fatalf("activated replay status=%d body=%s; want 200", rec.Code, rec.Body.String())
		}
		if rec := callProcessRoute("diff-upgrade", diffBody); rec.Code != http.StatusOK {
			t.Fatalf("activated diff-upgrade status=%d body=%s; want 200", rec.Code, rec.Body.String())
		}
	})

	t.Run("qc005_recovery_evaluates_first_transition_using_frozen_v1_manifest", func(t *testing.T) {
		f := newSpawnFixture(t, true)
		origID := f.createPendingAfterStep3("event:qc005-frozen-v1")

		// Publish v2 of the process definition with created -> reviewed while v1 intent is still pending.
		v2Markdown := strings.ReplaceAll(spawnProcessMarkdown, "viewed", "reviewed")
		if _, err := f.store.PutWikiDocument(t.Context(), 1, collab.WikiDocument{
			EntityID:        spawnDefID,
			Version:         2,
			AuthorPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			ContentMarkdown: v2Markdown,
		}); err != nil {
			t.Fatalf("PutWikiDocument v2: %v", err)
		}

		report, err := f.srv.RecoverPendingSpawns(t.Context(), spawnSpace)
		if err != nil || len(report.Recovered) != 1 {
			t.Fatalf("RecoverPendingSpawns = %+v, err=%v", report, err)
		}
		got := report.Recovered[0]
		if got.InstanceID != origID || got.ProcessDefVersion != 1 {
			t.Fatalf("recovered = %+v; want original v1 instance %s", got, origID)
		}
		if got.FirstTransition == nil || !got.FirstTransition.Advanced || got.FirstTransition.FinalStateID != "viewed" {
			t.Fatalf("expected frozen v1 first transition to viewed, got %+v (err=%q)", got.FirstTransition, got.FirstTransitionError)
		}
	})

	t.Run("qc006_spawn_only_guard_is_pinned_and_enforced", func(t *testing.T) {
		f := newSpawnFixture(t, false)
		md := strings.Replace(spawnProcessMarkdown, "#init:created", "#guard:"+spawnGuardName+"#init:created", 1)
		md = strings.Replace(md, "#guard:"+spawnGuardName+"|First View", "|First View", 1)
		const guardDef = "process_def:qc006-spawn-guard"
		f.registerEntity(guardDef, spawnSpace, domain.ObjectKindProcessDefinition)
		f.publishWiki(guardDef, 0, strings.ReplaceAll(md, spawnDefID, guardDef))

		manifestResp, err := f.cluster.Catalog().GetManifest(t.Context(), catalog.GetManifestReq{ProcessDefID: guardDef})
		if err != nil || manifestResp == nil {
			t.Fatalf("GetManifest(%s): %v", guardDef, err)
		}
		if _, pinned := manifestResp.Manifest.ResolveExecutableDefinition(spawnGuardName); !pinned {
			t.Fatalf("spawn-only guard %q was not pinned in frozen manifest: %+v", spawnGuardName, manifestResp.Manifest.RuleVersions)
		}

		// Matching event satisfying viewing_room_ok (room 301) produces one reservation for guardDef.
		evOK := "event:qc006-ok"
		f.seedEventClaims(spawnSpace, evOK, "customer:g1", "property:g1", "301", false)
		resOK, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			evOK,
		)
		if err != nil {
			t.Fatalf("EvaluateAndSpawnForEvent(%s) err=%v", evOK, err)
		}
		foundGuardDef := false
		for _, r := range resOK {
			if r.ProcessDefID == guardDef && r.Activated {
				foundGuardDef = true
			}
		}
		if !foundGuardDef {
			t.Fatalf("expected spawn for %s when guard satisfied; got %+v", guardDef, resOK)
		}

		// Distinct matching event failing viewing_room_ok (room 302) produces zero reservations for guardDef.
		evFail := "event:qc006-fail"
		f.seedEventClaims(spawnSpace, evFail, "customer:g2", "property:g2", "302", false)
		resFail, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
			t.Context(),
			protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
			evFail,
		)
		if err != nil {
			t.Fatalf("EvaluateAndSpawnForEvent(%s) err=%v", evFail, err)
		}
		for _, r := range resFail {
			if r.ProcessDefID == guardDef {
				t.Fatalf("expected no spawn for %s when spawn-only guard fails; got %+v", guardDef, r)
			}
		}
	})

	t.Run("qc007_read_only_spawn_provenance_preserved_and_conflict_rejected", func(t *testing.T) {
		f := newSpawnFixture(t, false)
		eventA := "event:qc007-event-a"
		f.registerEntity("customer:prov", spawnSpace, domain.ObjectKindEntity)
		f.registerEntity("property:prov", spawnSpace, domain.ObjectKindEntity)
		f.seedEventClaims(spawnSpace, eventA, "customer:prov", "property:prov", "301", false)
		f.publishWiki(eventA, 0, "# Event A")

		active, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(active.Spawns) != 1 {
			t.Fatalf("active spawns = %+v, err=%v", active, err)
		}
		id := active.Spawns[0].ReservedInstanceID

		// 1. Normal title edit omitting provenance comments must carry forward eventA.
		f.publishWiki(id, 1, "# Edited Title\n\n[[process_bind:"+spawnDefID+"@1|Spawn Lease]]\n")
		doc, err := f.store.GetWikiDocument(t.Context(), id, 0)
		if err != nil || doc.Version != 2 || !strings.Contains(doc.ContentMarkdown, "spawned_by_event_id: "+eventA) {
			t.Fatalf("v2 doc lost read-only provenance: doc=%+v err=%v", doc, err)
		}

		// 2. Conflicting spawned_by_event_id must be rejected and stored provenance must remain eventA.
		conflictBody, _ := json.Marshal(map[string]any{
			"base_version":     2,
			"content_markdown": "# Conflicting\n\n[[process_bind:" + spawnDefID + "@1|Spawn Lease]]\n\n<!-- spawned_by_event_id: event:qc007-event-b -->\n",
			"summary":          "attempt provenance tamper",
		})
		req := httptest.NewRequest(http.MethodPut, "/api/v1/wiki/"+id, bytes.NewReader(conflictBody))
		for k, v := range adminHeaders() {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		f.api.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("conflicting provenance edit status=%d body=%s; want 400", rec.Code, rec.Body.String())
		}
		docAfter, err := f.store.GetWikiDocument(t.Context(), id, 0)
		if err != nil || docAfter.Version != 2 || !strings.Contains(docAfter.ContentMarkdown, "spawned_by_event_id: "+eventA) {
			t.Fatalf("stored provenance mutated after rejected edit: doc=%+v err=%v", docAfter, err)
		}
	})

	t.Run("qc008_recovery_skips_redundant_catalog_register_when_committed", func(t *testing.T) {
		f := newSpawnFixture(t, true)
		origID := f.createPendingAfterStep3("event:qc008-committed-reg")

		regCountBefore := f.wire.registerEntityCalls.Load()
		report, err := f.srv.RecoverPendingSpawns(t.Context(), spawnSpace)
		if err != nil || len(report.Recovered) != 1 || !report.Recovered[0].Activated || report.Recovered[0].InstanceID != origID {
			t.Fatalf("RecoverPendingSpawns = %+v, err=%v", report, err)
		}
		if got := f.wire.registerEntityCalls.Load() - regCountBefore; got != 0 {
			t.Fatalf("recovery reissued RegisterEntity %d time(s); want 0 for already-committed catalog row", got)
		}
	})
}
