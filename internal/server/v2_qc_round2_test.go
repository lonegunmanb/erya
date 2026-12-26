package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

func newWrappedTestAPI(
	t *testing.T,
	opts server.Options,
	wrap func(relayInvoker) relayInvoker,
) *testAPI {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	inv := wrap(cluster.Invoker())
	srv, err := server.NewServer(inv, opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		httpServer.Close()
		if drainErr := cluster.WaitOutboxDrained(testOutboxDrainTimeout); drainErr != nil {
			t.Errorf("WaitOutboxDrained: %v", drainErr)
		}
		if closeErr := cluster.Close(); closeErr != nil {
			t.Errorf("Close: %v", closeErr)
		}
	})
	return &testAPI{cluster: cluster, server: httpServer, client: httpServer.Client()}
}

type queryCallRecord struct {
	method       string
	spacePath    string
	kind         space.QueryKind
	reqBytes     int
	respBytes    int
	rows         int
	allowedCount int
	maxRows      int
	err          error
}

type accountingQueryInvoker struct {
	inner      relayInvoker
	mu         sync.Mutex
	calls      []queryCallRecord
	occ        map[string]int
	delay      time.Duration
	blockAt    int64
	seq        atomic.Int64
	inflight   sync.WaitGroup
	tamper     func(spacePath string, kind space.QueryKind, occurrence int, raw []byte) ([]byte, error)
	afterQuery func(ctx context.Context, req space.QuerySpaceReq) error
}

func (a *accountingQueryInvoker) reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = nil
	a.occ = make(map[string]int)
	a.seq.Store(0)
}

func (a *accountingQueryInvoker) record(
	req space.QuerySpaceReq,
	payload, raw []byte,
	err error,
) queryCallRecord {
	rec := queryCallRecord{
		method:       "QuerySpace",
		spacePath:    req.SpacePath,
		kind:         req.Kind,
		reqBytes:     len(payload),
		respBytes:    len(raw),
		allowedCount: len(req.AllowedClaimIDs),
		maxRows:      req.MaxRows,
		err:          err,
	}
	if err == nil {
		var resp space.QuerySpaceResp
		if unmarshalErr := json.Unmarshal(raw, &resp); unmarshalErr == nil {
			if req.Kind == space.QueryRawState {
				if resp.State != nil {
					rec.rows = 1
				}
			} else {
				rec.rows = resp.RowsRead
			}
		}
	}
	a.mu.Lock()
	a.calls = append(a.calls, rec)
	a.mu.Unlock()
	return rec
}

func (a *accountingQueryInvoker) recordCatalog(req catalog.GetCatalogReq, payload, raw []byte, err error) {
	rec := queryCallRecord{
		method:    "GetCatalogSnapshot",
		reqBytes:  len(payload),
		respBytes: len(raw),
		err:       err,
	}
	if err == nil {
		var resp catalog.GetCatalogResp
		if unmarshalErr := json.Unmarshal(raw, &resp); unmarshalErr == nil {
			switch {
			case req.GenerationOnly:
			case req.Scoped:
				rec.rows = len(resp.ScopedEntityIDs)
			default:
				rec.rows = len(resp.Catalog.EntityRegistry)
			}
		}
	}
	a.mu.Lock()
	a.calls = append(a.calls, rec)
	a.mu.Unlock()
}

func (a *accountingQueryInvoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	if actorType == "SpaceCatalogActor" && method == "GetCatalogSnapshot" {
		var req catalog.GetCatalogReq
		_ = json.Unmarshal(payload, &req)
		raw, err := a.inner.InvokeActor(ctx, actorType, actorID, method, payload)
		a.recordCatalog(req, payload, raw, err)
		return raw, err
	}
	if actorType != "SpaceActor" || method != "QuerySpace" {
		return a.inner.InvokeActor(ctx, actorType, actorID, method, payload)
	}
	var req space.QuerySpaceReq
	_ = json.Unmarshal(payload, &req)
	if a.blockAt > 0 && a.seq.Add(1) >= a.blockAt {
		a.inflight.Add(1)
		defer a.inflight.Done()
		<-ctx.Done()
		a.record(req, payload, nil, ctx.Err())
		return nil, ctx.Err()
	}
	if a.delay > 0 {
		select {
		case <-time.After(a.delay):
		case <-ctx.Done():
			a.record(req, payload, nil, ctx.Err())
			return nil, ctx.Err()
		}
	}
	raw, err := a.inner.InvokeActor(ctx, actorType, actorID, method, payload)
	if err == nil && a.tamper != nil {
		key := req.SpacePath + "|" + string(req.Kind)
		a.mu.Lock()
		if a.occ == nil {
			a.occ = make(map[string]int)
		}
		a.occ[key]++
		occurrence := a.occ[key]
		a.mu.Unlock()
		raw, err = a.tamper(req.SpacePath, req.Kind, occurrence, raw)
	}
	if a.afterQuery != nil {
		_ = a.afterQuery(ctx, req)
	}
	a.record(req, payload, raw, err)
	return raw, err
}

func (a *accountingQueryInvoker) expected() (rows, payload, calls int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, rec := range a.calls {
		rows += rec.rows
		payload += rec.reqBytes + rec.respBytes
		calls++
	}
	return rows, payload, calls
}

func (a *accountingQueryInvoker) snapshotCalls() []queryCallRecord {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]queryCallRecord, len(a.calls))
	copy(out, a.calls)
	return out
}

func padQueryResponse(raw []byte, padding int) ([]byte, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	pad, err := json.Marshal(strings.Repeat("x", padding))
	if err != nil {
		return nil, err
	}
	obj["padding"] = pad
	return json.Marshal(obj)
}

func tamperEpochRaw(raw []byte) ([]byte, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	changed := false
	if stateRaw, ok := obj["state"]; ok {
		var state map[string]json.RawMessage
		if err := json.Unmarshal(stateRaw, &state); err != nil {
			return nil, err
		}
		var nextSeq uint64
		if rawSeq, ok := state["next_seq"]; ok {
			if err := json.Unmarshal(rawSeq, &nextSeq); err != nil {
				return nil, err
			}
		}
		tamperedSeq, err := json.Marshal(nextSeq + 1)
		if err != nil {
			return nil, err
		}
		state["next_seq"] = tamperedSeq
		nextState, err := json.Marshal(state)
		if err != nil {
			return nil, err
		}
		obj["state"] = nextState
		changed = true
	}
	if epochRaw, ok := obj["epoch"]; ok {
		var epoch uint64
		if err := json.Unmarshal(epochRaw, &epoch); err != nil {
			return nil, err
		}
		tamperedEpoch, err := json.Marshal(epoch + 1)
		if err != nil {
			return nil, err
		}
		obj["epoch"] = tamperedEpoch
		changed = true
	}
	if !changed {
		return raw, nil
	}
	return json.Marshal(obj)
}

func addScalarNoticeTerm(t *testing.T, api *testAPI, admin map[string]string) {
	t.Helper()
	term := spaceTerm("notice", domain.TermPredicate, []domain.RoleDef{
		{Name: "text", EntityKind: "string"},
	}, false)
	v2ApplyMutation(t, api, admin, "/", "scalar notice predicate",
		domain.WriteMutation{Terms: []domain.TermDef{term}}, http.StatusOK)
}

func applyScalarNotice(
	t *testing.T,
	api *testAPI,
	admin map[string]string,
	spacePath, obsID, claimID, value string,
) {
	t.Helper()
	obs := spaceTestObservation(obsID, spacePath, "scalar "+obsID, adminPrincipal)
	claim := spaceTestClaim(claimID, obsID, "notice", []string{value}, domain.PolarityPositive, adminPrincipal)
	claim.ScalarArgIndexes = []int{0}
	v2ApplyMutation(t, api, admin, spacePath, "scalar notice "+claimID,
		domain.WriteMutation{Observations: []domain.Observation{obs}, Claims: []domain.Claim{claim}},
		http.StatusOK)
}

func TestV2API_QC022_NativeSnapshotRevalidateRoundTrip(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	v2ApplyFact(t, api, admin, "/public", "obs-rt", "claim-rt", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:rt", "RoundTrip"))

	reqBody := v2EvalReq("ROOTS", "/public", []string{"person:rt"}, map[string]any{"max_hops": 1})
	evalRaw := v2Call(t, api, http.MethodPost, "/api/v1/eval", admin, reqBody, http.StatusOK)
	if strings.Contains(string(evalRaw), `"canonical_by_mention":null`) ||
		strings.Contains(string(evalRaw), `"cluster_members":null`) {
		t.Fatalf("server-produced snapshot contains null mention maps: %s", evalRaw)
	}
	var initial v2EvalEnvelope
	if err := json.Unmarshal(evalRaw, &initial); err != nil {
		t.Fatalf("decode eval: %v body=%s", err, evalRaw)
	}
	if initial.Status != domain.EvalComplete || !initial.Publishable || initial.Snapshot == nil {
		t.Fatalf("initial eval=%+v", initial)
	}

	// Forward the server-produced fields unchanged, without helper map filling.
	revalBody := map[string]any{
		"current_request": reqBody,
		"async_result": map[string]any{
			"prior_manifest":        initial.Manifest,
			"referenced_entity_ids": []string{"person:rt"},
			"snapshot":              initial.Snapshot,
		},
	}
	status, revalRaw := api.do(t, http.MethodPost, "/api/v1/eval/revalidate", admin, revalBody)
	if status != http.StatusOK {
		t.Fatalf("native revalidate status=%d body=%s", status, revalRaw)
	}
	var verdict v2RevalidateEnvelope
	if err := json.Unmarshal(revalRaw, &verdict); err != nil {
		t.Fatalf("decode revalidate: %v body=%s", err, revalRaw)
	}
	if !verdict.Valid || verdict.Verdict != domain.VerdictValid {
		t.Fatalf("native snapshot revalidate=%+v body=%s", verdict, revalRaw)
	}

	badBody := map[string]any{
		"current_request": reqBody,
		"async_result": map[string]any{
			"prior_manifest": initial.Manifest,
			"snapshot": map[string]any{
				"mentions": nil,
			},
		},
	}
	badStatus, badRaw := api.do(t, http.MethodPost, "/api/v1/eval/revalidate", admin, badBody)
	if badStatus != http.StatusBadRequest {
		t.Fatalf("nested null revalidate status=%d body=%s", badStatus, badRaw)
	}
	if env := v2DecodeError(t, badRaw); env.Code != "INVALID_INPUT" {
		t.Fatalf("nested null code=%q body=%s", env.Code, badRaw)
	}
}

func TestV2API_QC024_LegacyNestedNullDecoding(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)

	mut := v2FactMutation("/public", "obs-legacy", "claim-legacy", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:legacy", "Legacy"))
	legacyBody := map[string]any{
		"space_path": "/public",
		"summary":    "legacy nested null optionals",
		"mutation": map[string]any{
			"observations": mut.Observations,
			"mentions":     mut.Mentions,
			"claims":       mut.Claims,
			"terms":        nil,
			"rules":        nil,
			"tombstones":   nil,
		},
	}
	rawBody, err := json.Marshal(legacyBody)
	if err != nil {
		t.Fatalf("marshal legacy body: %v", err)
	}
	status, raw := v2DoRaw(t, api, http.MethodPost, "/api/v1/spaces/mutations", admin, string(rawBody))
	if status != http.StatusOK {
		t.Fatalf("legacy nested null status=%d body=%s", status, raw)
	}
	var resp space.ApplyMutationResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode legacy mutation: %v body=%s", err, raw)
	}
	if !resp.Accepted {
		t.Fatalf("legacy mutation rejected: %+v body=%s", resp, raw)
	}
	waitEventsOutboxDrained(t, api)

	v2Body := map[string]any{
		"mode":              "ROOTS",
		"viewer_space_path": "/public",
		"root_entity_ids":   []string{"person:legacy"},
		"budget":            map[string]any{"max_hops": nil},
	}
	badStatus, badRaw := api.do(t, http.MethodPost, "/api/v1/eval", admin, v2Body)
	if badStatus != http.StatusBadRequest {
		t.Fatalf("v2 nested null status=%d body=%s", badStatus, badRaw)
	}
	if env := v2DecodeError(t, badRaw); env.Code != "INVALID_INPUT" {
		t.Fatalf("v2 nested null code=%q body=%s", env.Code, badRaw)
	}
}

func TestV2API_QC002_ScalarOnlyDirectoryAndImport(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/consumer")
	v2SetupRootOntology(t, api, admin)
	addScalarNoticeTerm(t, api, admin)
	for _, path := range []string{"/public", "/consumer"} {
		v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
	}
	applyScalarNotice(t, api, admin, "/public", "obs-scalar-a", "claim-scalar-a", "note:alpha")
	applyScalarNotice(t, api, admin, "/public", "obs-scalar-b", "claim-scalar-b", "note:beta")

	direct := v2Eval(t, api, admin,
		v2EvalReq("DIRECTORY", "/public", []string{}, map[string]any{"max_hops": 1}), http.StatusOK)
	if direct.Status != domain.EvalComplete || !direct.Publishable || direct.Snapshot == nil {
		t.Fatalf("scalar DIRECTORY eval=%+v", direct)
	}
	fact := v2RequireFact(t, direct.Snapshot, `notice("note:alpha")`)
	if fact.Status != domain.StatusSupported || len(fact.SupportingRootObsIDs) == 0 ||
		!strings.Contains(strings.Join(fact.SupportingRootObsIDs, ","), "/public#obs-scalar-a") {
		t.Fatalf("scalar DIRECTORY fact=%+v", fact)
	}

	v2ApplyFact(t, api, admin, "/consumer", "obs-cons", "claim-cons", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:consumer", "Consumer"))
	v2SetImports(t, api, admin, "/consumer", []map[string]any{
		v2RootImport(),
		{"space_path": "/public", "mode": "ONTOLOGY_RULES_AND_FACTS"},
	}, http.StatusOK)
	imported := v2RootsEval(t, api, admin, "/consumer", []string{"person:consumer"},
		map[string]any{"max_hops": 1})
	if imported.Status != domain.EvalComplete || !imported.Publishable || imported.Snapshot == nil {
		t.Fatalf("scalar import eval=%+v", imported)
	}
	importedFact := v2RequireFact(t, imported.Snapshot, `notice("note:alpha")`)
	if importedFact.Status != domain.StatusSupported || len(importedFact.SupportingRootObsIDs) == 0 ||
		!strings.Contains(strings.Join(importedFact.SupportingRootObsIDs, ","), "/public#obs-scalar-a") {
		t.Fatalf("scalar imported fact=%+v", importedFact)
	}

	limited := v2Eval(t, api, admin,
		v2EvalReq("DIRECTORY", "/public", []string{}, map[string]any{
			"max_hops": 1, "max_facts_read": 1,
		}), http.StatusOK)
	if limited.Status != domain.EvalIncompleteBudgetExceeded || limited.Publishable ||
		!limited.Usage.Truncated {
		t.Fatalf("scalar DIRECTORY truncation=%+v", limited)
	}
}

func TestV2API_QC023_SettingsMaskedAuthorization(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/vault")
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	v2SetupRootOntology(t, api, admin)
	for _, path := range []string{"/public", "/vault"} {
		v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
	}
	v2ApplyFact(t, api, admin, "/public", "obs-masked", "claim-masked", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:masked", "Masked"))
	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:masked/settings", admin, map[string]any{
		"space_path": "/public", "visibility": "PUBLIC",
	}, http.StatusOK)
	v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
		"entity_id": "person:masked", "from_space_path": "/public", "to_space_path": "/vault",
		"new_visibility": "PRIVATE",
	}, http.StatusOK)
	setTestVaultFence(t, api, admin, "/vault", true)

	bob := headersFor(protocol.PrincipalUser, "user:bob")
	bobBody := map[string]any{"space_path": "/public", "visibility": "PRIVATE", "auto_accept_links": false}
	restrictedStatus, restrictedRaw := api.do(t, http.MethodPut,
		"/api/v1/entities/person:masked/settings", bob, bobBody)
	missingStatus, missingRaw := api.do(t, http.MethodPut,
		"/api/v1/entities/person:ghost/settings", bob, bobBody)
	if restrictedStatus != http.StatusNotFound || missingStatus != http.StatusNotFound {
		t.Fatalf("masked settings restricted=%d/%s missing=%d/%s",
			restrictedStatus, restrictedRaw, missingStatus, missingRaw)
	}
	restrictedErr := v2DecodeError(t, restrictedRaw)
	missingErr := v2DecodeError(t, missingRaw)
	if restrictedErr.Code != "ENTITY_NOT_FOUND" || missingErr.Code != "ENTITY_NOT_FOUND" ||
		restrictedErr.Message != missingErr.Message {
		t.Fatalf("masked settings errors differ: restricted=%+v missing=%+v",
			restrictedErr, missingErr)
	}

	mismatchStatus, mismatchRaw := api.do(t, http.MethodPut,
		"/api/v1/entities/person:masked/settings", admin, bobBody)
	if mismatchStatus != http.StatusBadRequest {
		t.Fatalf("admin stale settings status=%d body=%s", mismatchStatus, mismatchRaw)
	}
	if env := v2DecodeError(t, mismatchRaw); env.Code != "INVALID_INPUT" {
		t.Fatalf("admin stale settings code=%q body=%s", env.Code, mismatchRaw)
	}

	okRaw := v2Call(t, api, http.MethodPut, "/api/v1/entities/person:masked/settings", admin,
		map[string]any{"space_path": "/vault", "visibility": "PRIVATE", "auto_accept_links": false},
		http.StatusOK)
	_ = okRaw
	cat, _ := fetchCatalog(t, api, admin)
	if got := cat.Catalog.EntityRegistry["person:masked"]; got.OwnerSpacePath != "/vault" {
		t.Fatalf("authoritative owner after settings=%+v", got)
	}

	grantTestPermission(t, api, admin, "/vault", "user:alice", 1)
	alice := headersFor(protocol.PrincipalUser, "user:alice")
	aliceStatus, aliceRaw := api.do(t, http.MethodPut,
		"/api/v1/entities/person:masked/settings", alice, bobBody)
	if aliceStatus != http.StatusForbidden {
		t.Fatalf("readable non-govern stale settings status=%d body=%s", aliceStatus, aliceRaw)
	}
}

func TestV2API_QC001_ExactActorAccountingAndRetry(t *testing.T) {
	t.Parallel()
	var a *accountingQueryInvoker
	var tampered atomic.Int32
	var armed atomic.Bool
	api := newWrappedTestAPI(t, server.Options{}, func(inner relayInvoker) relayInvoker {
		a = &accountingQueryInvoker{
			inner: inner,
			delay: 2 * time.Millisecond,
			tamper: func(spacePath string, kind space.QueryKind, occurrence int, raw []byte) ([]byte, error) {
				if armed.Load() && spacePath == "/public" && kind == space.QueryEpoch && occurrence == 1 {
					tampered.Add(1)
					return tamperEpochRaw(raw)
				}
				return raw, nil
			},
		}
		return a
	})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	v2ApplyFact(t, api, admin, "/public", "obs-acct", "claim-acct", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:acct", "Accounted"))
	a.reset()
	armed.Store(true)

	result := v2RootsEval(t, api, admin, "/public", []string{"person:acct"},
		map[string]any{"max_hops": 1})
	if result.Status != domain.EvalComplete || !result.Publishable {
		t.Fatalf("accounted eval=%+v", result)
	}
	if tampered.Load() != 1 {
		t.Fatalf("tampered retry probes=%d want 1", tampered.Load())
	}
	rows, payload, calls := a.expected()
	if calls == 0 {
		t.Fatalf("expected SpaceActor QuerySpace calls")
	}
	if result.CostMetrics.RowsRead != rows || result.CostMetrics.PayloadBytes != payload {
		t.Fatalf("cost metrics=%+v expected rows=%d payload=%d calls=%d",
			result.CostMetrics, rows, payload, calls)
	}
	if result.CostMetrics.ActorWaitMs <= 0 || result.CostMetrics.TotalElapsedMs <= 0 ||
		result.CostMetrics.TotalElapsedMs >= 5000 {
		t.Fatalf("unexpected timing metrics=%+v", result.CostMetrics)
	}
	publicMetaCalls := 0
	publicEpochCalls := 0
	for _, call := range a.snapshotCalls() {
		if call.spacePath != "/public" {
			continue
		}
		switch call.kind {
		case space.QueryOntology:
			publicMetaCalls++
		case space.QueryEpoch:
			publicEpochCalls++
		}
	}
	if publicMetaCalls < 2 || publicEpochCalls < 2 {
		t.Fatalf("retry did not repeat metadata probes: ontology=%d epoch=%d calls=%+v",
			publicMetaCalls, publicEpochCalls, a.snapshotCalls())
	}
}

func TestV2API_QC001_TimeoutAccountingIncludesFailedCall(t *testing.T) {
	var a *accountingQueryInvoker
	api := newWrappedTestAPI(t, server.Options{
		EvalTimeout: 50 * time.Millisecond,
	}, func(inner relayInvoker) relayInvoker {
		a = &accountingQueryInvoker{inner: inner}
		return a
	})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	v2ApplyFact(t, api, admin, "/public", "obs-failacct", "claim-failacct", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:failacct", "FailAcct"))
	a.reset()
	a.blockAt = 2

	result := v2RootsEval(t, api, admin, "/public", []string{"person:failacct"},
		map[string]any{"max_hops": 1})
	if result.Status != domain.EvalIncompleteBudgetExceeded || result.Publishable {
		t.Fatalf("timeout accounted eval=%+v", result)
	}
	a.inflight.Wait()
	rows, payload, calls := a.expected()
	if calls < 2 {
		t.Fatalf("expected at least two attempted calls, got %+v", a.snapshotCalls())
	}
	if result.CostMetrics.RowsRead != rows || result.CostMetrics.PayloadBytes != payload {
		t.Fatalf("timeout metrics=%+v expected rows=%d payload=%d calls=%+v",
			result.CostMetrics, rows, payload, a.snapshotCalls())
	}
	if result.CostMetrics.ActorWaitMs < 20 {
		t.Fatalf("blocked-only wait not recorded: %+v", result.CostMetrics)
	}
	foundFailed := false
	for _, call := range a.snapshotCalls() {
		if call.err != nil {
			foundFailed = true
			if call.respBytes != 0 || call.reqBytes == 0 {
				t.Fatalf("failed call accounting=%+v", call)
			}
		}
	}
	if !foundFailed {
		t.Fatalf("blocked actor error not recorded: %+v", a.snapshotCalls())
	}
}

func TestV2API_QC001_FreshReplyPayloadOverageStopsNonPublishably(t *testing.T) {
	var a *accountingQueryInvoker
	api := newWrappedTestAPI(t, server.Options{}, func(inner relayInvoker) relayInvoker {
		a = &accountingQueryInvoker{inner: inner}
		return a
	})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	v2ApplyFact(t, api, admin, "/public", "obs-overage", "claim-overage", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:overage", "Overage"))
	a.reset()
	dry := v2RootsEval(t, api, admin, "/public", []string{"person:overage"},
		map[string]any{"max_hops": 0})
	if dry.Status != domain.EvalComplete || !dry.Publishable {
		t.Fatalf("dry run eval=%+v", dry)
	}
	dryCalls := a.snapshotCalls()
	if len(dryCalls) < 2 {
		t.Fatalf("dry run calls=%+v", dryCalls)
	}
	last := dryCalls[len(dryCalls)-1]
	prev := dryCalls[len(dryCalls)-2]
	if last.spacePath != "/public" || last.kind != space.QueryEpoch ||
		prev.spacePath != "/" || prev.kind != space.QueryEpoch {
		t.Fatalf("unexpected probe order: %+v", dryCalls)
	}
	targetOcc := 0
	for _, call := range dryCalls {
		if call.spacePath == "/" && call.kind == space.QueryEpoch {
			targetOcc++
		}
	}
	a.reset()
	a.tamper = func(spacePath string, kind space.QueryKind, occurrence int, raw []byte) ([]byte, error) {
		if spacePath == "/" && kind == space.QueryEpoch && occurrence == targetOcc {
			return padQueryResponse(raw, 512*1024)
		}
		return raw, nil
	}
	result := v2RootsEval(t, api, admin, "/public", []string{"person:overage"},
		map[string]any{"max_hops": 0, "max_payload_bytes": 256 * 1024})
	if result.Status != domain.EvalIncompleteBudgetExceeded || result.Publishable {
		t.Fatalf("overage eval=%+v", result)
	}
	calls := a.snapshotCalls()
	if len(calls) != len(dryCalls)-1 {
		t.Fatalf("overage issued %d calls, want %d (no post-overage probe): %+v",
			len(calls), len(dryCalls)-1, calls)
	}
	over := calls[len(calls)-1]
	if over.spacePath != "/" || over.kind != space.QueryEpoch || over.respBytes <= 512*1024 {
		t.Fatalf("overage probe=%+v", over)
	}
	rows, payload, _ := a.expected()
	if result.CostMetrics.RowsRead != rows || result.CostMetrics.PayloadBytes != payload {
		t.Fatalf("overage metrics=%+v expected rows=%d payload=%d calls=%+v",
			result.CostMetrics, rows, payload, calls)
	}
	if payload <= 256*1024 {
		t.Fatalf("overage payload not measured: %d", payload)
	}
}

func TestV2API_QC001_SparseAllowlistClipping(t *testing.T) {
	t.Parallel()
	var a *accountingQueryInvoker
	api := newWrappedTestAPI(t, server.Options{}, func(inner relayInvoker) relayInvoker {
		a = &accountingQueryInvoker{inner: inner}
		return a
	})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)

	claims := make([]domain.Claim, 0, 64)
	observations := make([]domain.Observation, 0, 64)
	mentions := make([]domain.ScopedMention, 0, 64)
	for i := 0; i < 64; i++ {
		obsID := "obs-sparse-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		claimID := "claim-sparse-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		observations = append(observations,
			spaceTestObservation(obsID, "/public", "sparse", adminPrincipal))
		mentions = append(mentions,
			spaceTestMention("person:sparse-"+string(rune('a'+i/26))+string(rune('a'+i%26)),
				obsID, "person", "Sparse"))
		claims = append(claims, spaceTestClaim(claimID, obsID, "flagged",
			[]string{"person:sparse-" + string(rune('a'+i/26)) + string(rune('a'+i%26))},
			domain.PolarityPositive, adminPrincipal))
	}
	// One shared entity with 64 active candidate claims in the allowlist.
	mentions = mentions[:0]
	claims = claims[:0]
	for i := 0; i < 64; i++ {
		obsID := "obs-sparse-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		claimID := "claim-sparse-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		mentions = append(mentions,
			spaceTestMention("person:sparse", obsID, "person", "Sparse"))
		claims = append(claims, spaceTestClaim(claimID, obsID, "flagged",
			[]string{"person:sparse"}, domain.PolarityPositive, adminPrincipal))
	}
	// Register one shared mention backed by the first observation only.
	mentions = mentions[:1]
	v2ApplyMutation(t, api, admin, "/public", "sparse candidates",
		domain.WriteMutation{Observations: observations, Mentions: mentions, Claims: claims},
		http.StatusOK)
	a.reset()

	limited := v2RootsEval(t, api, admin, "/public", []string{"person:sparse"},
		map[string]any{"max_hops": 1, "max_rows_scanned": 4})
	if limited.Status != domain.EvalIncompleteBudgetExceeded || limited.Publishable ||
		!limited.Usage.Truncated {
		t.Fatalf("sparse clipped eval=%+v", limited)
	}
	calls := a.snapshotCalls()
	sliceCalls, sliceRows := 0, 0
	for _, call := range calls {
		if call.kind == space.QueryEntitySlice {
			sliceCalls++
			sliceRows += call.rows
			if call.allowedCount > 4 || call.maxRows > 4 || call.allowedCount > call.maxRows {
				t.Fatalf("ENTITY_SLICE exceeded remaining scan budget: %+v", call)
			}
		}
	}
	if sliceCalls == 0 {
		t.Fatalf("expected clipped ENTITY_SLICE call, got %+v", calls)
	}
	rows, payload, _ := a.expected()
	if sliceRows > 4 {
		t.Fatalf("candidate rows over budget: rows=%d calls=%+v", sliceRows, calls)
	}
	if limited.CostMetrics.RowsRead != rows || limited.CostMetrics.PayloadBytes != payload {
		t.Fatalf("sparse metrics=%+v expected rows=%d payload=%d",
			limited.CostMetrics, rows, payload)
	}
}

func TestV2API_QC003_RetryHandoffExactlyOnce(t *testing.T) {
	t.Parallel()
	var a *accountingQueryInvoker
	var tampered atomic.Int32
	var armed atomic.Bool
	delegator := &validatingV2NibDelegator{}
	api := newWrappedTestAPI(t, server.Options{
		EvalTimeout:  5 * time.Second,
		NibDelegator: delegator,
	}, func(inner relayInvoker) relayInvoker {
		a = &accountingQueryInvoker{
			inner: inner,
			tamper: func(spacePath string, kind space.QueryKind, occurrence int, raw []byte) ([]byte, error) {
				if armed.Load() && spacePath == "/public" && kind == space.QueryEpoch && occurrence == 1 {
					tampered.Add(1)
					return tamperEpochRaw(raw)
				}
				return raw, nil
			},
		}
		return a
	})
	v2SetupBlockEvalFixture(t, api)
	a.reset()
	armed.Store(true)

	result := v2Eval(t, api, adminHeaders(),
		v2EvalReq("ROOTS", "/public", []string{"person:jordan"}, map[string]any{"max_visited_entities": 1}),
		http.StatusOK)
	if result.Status != domain.EvalDelegatedToNib || result.Publishable ||
		result.DelegationTaskID != "task-nib-verified" {
		t.Fatalf("retry verified handoff eval=%+v", result)
	}
	if tampered.Load() != 1 {
		t.Fatalf("retry drift probes=%d want 1", tampered.Load())
	}
	delegator.mu.Lock()
	calls := delegator.calls
	delegator.mu.Unlock()
	if calls != 1 {
		t.Fatalf("delegator calls=%d want 1", calls)
	}
}

func TestV2API_QC004_ProjectionDriftRevalidate(t *testing.T) {
	t.Parallel()
	var a *accountingQueryInvoker
	var injectErr error
	var injectMu sync.Mutex
	var armed atomic.Bool
	var once sync.Once
	var api *testAPI
	var roots []domain.OntologyLayer
	var catSnap domain.CatalogState
	api = newWrappedTestAPI(t, server.Options{}, func(inner relayInvoker) relayInvoker {
		a = &accountingQueryInvoker{
			inner: inner,
			afterQuery: func(ctx context.Context, req space.QuerySpaceReq) error {
				if !armed.Load() || req.SpacePath != "/public" || req.Kind != space.QueryOntology {
					return nil
				}
				once.Do(func() {
					resp, err := api.cluster.Space("/public").ApplyMutation(context.Background(),
						space.ApplyMutationReq{
							SpacePath:          "/public",
							Catalog:            catSnap,
							AncestorOntologies: roots,
							Principal:          adminPrincipal,
							Summary:            "drift injection",
							Mutation: v2FactMutation("/public", "obs-proj-drift", "claim-proj-drift", "flagged",
								domain.PolarityPositive, adminPrincipal, v2Person("person:late-drift", "Late Drift")),
						})
					injectMu.Lock()
					if err != nil {
						injectErr = err
					} else if resp == nil || !resp.Accepted {
						if resp != nil {
							injectErr = fmt.Errorf("mutation was not accepted: %s", resp.ErrorCode)
						} else {
							injectErr = errors.New("mutation was not accepted")
						}
					}
					injectMu.Unlock()
				})
				return nil
			},
		}
		return a
	})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	v2ApplyFact(t, api, admin, "/public", "obs-late", "claim-late", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:late", "Late"))

	ctx := context.Background()
	rootResp, err := api.cluster.Space("/").QuerySpace(ctx, space.QuerySpaceReq{
		SpacePath: "/", Kind: space.QueryRawState,
	})
	if err != nil || rootResp == nil || rootResp.State == nil {
		t.Fatalf("root raw state=%+v err=%v", rootResp, err)
	}
	pubResp, err := api.cluster.Space("/public").QuerySpace(ctx, space.QuerySpaceReq{
		SpacePath: "/public", Kind: space.QueryRawState,
	})
	if err != nil || pubResp == nil || pubResp.State == nil {
		t.Fatalf("public raw state=%+v err=%v", pubResp, err)
	}
	roots = []domain.OntologyLayer{rootResp.State.Ontology, pubResp.State.Ontology}
	catResp, err := api.cluster.Catalog().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{
		Caller: &adminPrincipal,
	})
	if err != nil || catResp == nil {
		t.Fatalf("catalog snapshot=%+v err=%v", catResp, err)
	}
	catSnap = catResp.Catalog

	reqBody := v2EvalReq("ROOTS", "/public", []string{"person:late"}, map[string]any{"max_hops": 1})
	initial := v2Eval(t, api, admin, reqBody, http.StatusOK)
	if initial.Status != domain.EvalComplete || !initial.Publishable {
		t.Fatalf("projection initial eval=%+v", initial)
	}
	a.reset()
	armed.Store(true)
	revalBody := map[string]any{
		"current_request": reqBody,
		"async_result": map[string]any{
			"prior_manifest":        initial.Manifest,
			"referenced_entity_ids": []string{"person:late"},
			"snapshot":              initial.Snapshot,
		},
	}
	revalRaw := v2Call(t, api, http.MethodPost, "/api/v1/eval/revalidate", admin, revalBody, http.StatusOK)
	armed.Store(false)
	injectMu.Lock()
	err = injectErr
	injectMu.Unlock()
	if err != nil {
		t.Fatalf("projection delivery failed: %v", err)
	}
	var verdict v2RevalidateEnvelope
	if err := json.Unmarshal(revalRaw, &verdict); err != nil {
		t.Fatalf("decode revalidate: %v body=%s", err, revalRaw)
	}
	if verdict.Valid || verdict.Verdict != domain.VerdictStaleMustReeval {
		t.Fatalf("projection drift revalidate=%+v body=%s", verdict, revalRaw)
	}
}

func TestV2API_QC007_OpaqueEvidenceAtUnreadablePeer(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/vault")
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	v2SetupRootOntology(t, api, admin)
	for _, path := range []string{"/public", "/vault"} {
		v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
	}
	v2ApplyFact(t, api, admin, "/public", "obs-opaque-src", "claim-opaque-src", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:opaque-src", "公开源"))
	v2ApplyFact(t, api, admin, "/vault", "obs-opaque-tgt", "claim-opaque-tgt", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:opaque-tgt", "机密目标"))
	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:opaque-tgt/settings", admin, map[string]any{
		"space_path": "/vault", "visibility": "PUBLIC",
	}, http.StatusOK)
	v2Call(t, api, http.MethodPost, "/api/v1/links", admin, map[string]any{
		"link_id": "link-opaque-v2", "source_space_path": "/public", "source_entity_id": "person:opaque-src",
		"target_space_path": "/vault", "target_entity_id": "person:opaque-tgt",
		"predicate": "flagged", "evidence_origin_space": "/vault", "evidence_claim_id": "claim-opaque-tgt",
	}, http.StatusCreated)
	cat, _ := fetchCatalog(t, api, admin)
	link := cat.Catalog.PeerLinks["link-opaque-v2"]
	if link.Status != domain.PeerLinkActive {
		v2Call(t, api, http.MethodPost, "/api/v1/links/link-opaque-v2/review", admin, map[string]any{
			"side": "TARGET", "expected_version": link.Version, "approve": true, "comment": "activate",
		}, http.StatusOK)
	}
	setTestVaultFence(t, api, admin, "/vault", true)
	grantTestPermission(t, api, admin, "/public", "user:bob", 1)

	bob := headersFor(protocol.PrincipalUser, "user:bob")
	status, previewRaw := api.do(t, http.MethodPost, "/api/v1/entities/preview", bob,
		map[string]any{"entity_id": "person:opaque-src"})
	if status != http.StatusOK {
		t.Fatalf("bob opaque preview status=%d body=%s", status, previewRaw)
	}
	var preview domain.GraphPreviewResp
	if err := json.Unmarshal(previewRaw, &preview); err != nil {
		t.Fatalf("decode opaque preview: %v body=%s", err, previewRaw)
	}
	opaqueNodes := make([]domain.GraphNode, 0, 1)
	for _, node := range preview.Nodes {
		if strings.HasPrefix(node.EntityID, "opaque:") {
			opaqueNodes = append(opaqueNodes, node)
		}
	}
	if len(opaqueNodes) != 1 || opaqueNodes[0].EntityID != "opaque:link-opaque-v2" ||
		!opaqueNodes[0].Opaque || opaqueNodes[0].Label != "[REDACTED]" {
		t.Fatalf("opaque preview nodes=%+v", preview.Nodes)
	}
	for _, forbidden := range []string{"/vault", "person:opaque-tgt", "claim-opaque-tgt", "obs-opaque-tgt"} {
		if strings.Contains(string(previewRaw), forbidden) {
			t.Fatalf("opaque preview leaked %q: %s", forbidden, previewRaw)
		}
	}
	evalStatus, evalRaw := api.do(t, http.MethodPost, "/api/v1/eval", bob,
		v2EvalReq("ROOTS", "/public", []string{"person:opaque-src"}, map[string]any{"max_hops": 1}))
	if evalStatus != http.StatusOK {
		t.Fatalf("bob opaque eval status=%d body=%s", evalStatus, evalRaw)
	}
	for _, forbidden := range []string{"/vault", "person:opaque-tgt", "claim-opaque-tgt", "obs-opaque-tgt"} {
		if strings.Contains(string(evalRaw), forbidden) {
			t.Fatalf("bob opaque eval leaked %q: %s", forbidden, evalRaw)
		}
	}

	adminPreview := v2Call(t, api, http.MethodPost, "/api/v1/entities/preview", admin,
		map[string]any{"entity_id": "person:opaque-src"}, http.StatusOK)
	if !strings.Contains(string(adminPreview), "person:opaque-tgt") {
		t.Fatalf("admin readable peer missing before retract: %s", adminPreview)
	}
	v2ApplyMutation(t, api, admin, "/vault", "retract opaque evidence",
		domain.WriteMutation{Tombstones: []domain.Tombstone{{
			ID: "tomb-opaque", TargetKind: domain.TargetClaim, TargetID: "claim-opaque-tgt",
			Reason: "evidence retracted", Author: adminPrincipal,
		}}}, http.StatusOK)
	afterRaw := v2Call(t, api, http.MethodPost, "/api/v1/entities/preview", admin,
		map[string]any{"entity_id": "person:opaque-src"}, http.StatusOK)
	var after domain.GraphPreviewResp
	if err := json.Unmarshal(afterRaw, &after); err != nil {
		t.Fatalf("decode post-retract preview: %v body=%s", err, afterRaw)
	}
	for _, edge := range after.Edges {
		if edge.FromEntity == "person:opaque-tgt" || edge.ToEntity == "person:opaque-tgt" {
			t.Fatalf("retracted readable peer still previewed: %+v", after.Edges)
		}
	}
}

func TestV2API_QC001_BudgetEdgeNoOverBudgetProbe(t *testing.T) {
	t.Parallel()
	var a *accountingQueryInvoker
	api := newWrappedTestAPI(t, server.Options{}, func(inner relayInvoker) relayInvoker {
		a = &accountingQueryInvoker{inner: inner}
		return a
	})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	v2ApplyFact(t, api, admin, "/public", "obs-edge", "claim-edge", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:edge", "Edge"))
	a.reset()

	result := v2RootsEval(t, api, admin, "/public", []string{"person:edge"},
		map[string]any{"max_rows_scanned": 1})
	if result.Status != domain.EvalIncompleteBudgetExceeded || result.Publishable {
		t.Fatalf("budget edge eval=%+v", result)
	}
	calls := a.snapshotCalls()
	if len(calls) != 1 {
		t.Fatalf("budget edge issued %d calls, want only the catalog read: %+v",
			len(calls), calls)
	}
	if calls[0].method != "GetCatalogSnapshot" || calls[0].rows != 1 {
		t.Fatalf("budget edge first call=%+v", calls[0])
	}
	rows, payload, _ := a.expected()
	if rows != 1 || result.CostMetrics.RowsRead != rows || result.CostMetrics.PayloadBytes != payload {
		t.Fatalf("budget edge metrics=%+v expected rows=%d payload=%d calls=%+v",
			result.CostMetrics, rows, payload, calls)
	}
	if payload != calls[0].reqBytes+calls[0].respBytes {
		t.Fatalf("budget edge payload=%d want %d", payload, calls[0].reqBytes+calls[0].respBytes)
	}

	a.reset()
	roomy := v2RootsEval(t, api, admin, "/public", []string{"person:edge"},
		map[string]any{"max_rows_scanned": 2})
	if roomy.Status != domain.EvalIncompleteBudgetExceeded || roomy.Publishable {
		t.Fatalf("budget edge roomy eval=%+v", roomy)
	}
	roomyCalls := a.snapshotCalls()
	if len(roomyCalls) < 2 || roomyCalls[0].method != "GetCatalogSnapshot" ||
		roomyCalls[1].kind != space.QueryOntology || roomyCalls[1].spacePath != "/public" {
		t.Fatalf("budget edge roomy calls=%+v", roomyCalls)
	}
	rows, payload, _ = a.expected()
	if rows > 2 || roomy.CostMetrics.RowsRead != rows || roomy.CostMetrics.PayloadBytes != payload {
		t.Fatalf("budget edge roomy metrics=%+v expected rows=%d payload=%d calls=%+v",
			roomy.CostMetrics, rows, payload, roomyCalls)
	}
}

func TestV2API_QC003_PopulatedDirectoryTimeoutBeforeCollection(t *testing.T) {
	t.Parallel()
	var a *accountingQueryInvoker
	delegator := &validatingV2NibDelegator{}
	api := newWrappedTestAPI(t, server.Options{
		EvalTimeout:  350 * time.Millisecond,
		NibDelegator: delegator,
	}, func(inner relayInvoker) relayInvoker {
		a = &accountingQueryInvoker{inner: inner}
		return a
	})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	for i := 0; i < 8; i++ {
		v2ApplyFact(t, api, admin, "/public",
			fmt.Sprintf("obs-dir-%d", i), fmt.Sprintf("claim-dir-%d", i), "flagged",
			domain.PolarityPositive, adminPrincipal,
			v2Person(fmt.Sprintf("person:dir-%d", i), fmt.Sprintf("Dir%d", i)))
	}
	a.reset()
	a.blockAt = 2
	start := time.Now()
	result := v2Eval(t, api, admin,
		v2EvalReq("DIRECTORY", "/public", []string{}, map[string]any{"max_hops": 1}),
		http.StatusOK)
	elapsed := time.Since(start)
	if result.Status != domain.EvalIncompleteBudgetExceeded || result.Publishable ||
		result.DelegationTaskID != "" {
		t.Fatalf("populated directory timeout eval=%+v", result)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("populated directory timeout exceeded deadline: %s", elapsed)
	}
	delegator.mu.Lock()
	calls := delegator.calls
	delegator.mu.Unlock()
	if calls != 0 {
		t.Fatalf("timeout before collection delegated %d times", calls)
	}
}

func TestV2API_QC003_FinalProbeTimeoutBounded(t *testing.T) {
	var a *accountingQueryInvoker
	delegator := &validatingV2NibDelegator{}
	api := newWrappedTestAPI(t, server.Options{
		EvalTimeout:  350 * time.Millisecond,
		NibDelegator: delegator,
	}, func(inner relayInvoker) relayInvoker {
		a = &accountingQueryInvoker{inner: inner}
		return a
	})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	for i := 0; i < 8; i++ {
		v2ApplyFact(t, api, admin, "/public",
			fmt.Sprintf("obs-final-%d", i), fmt.Sprintf("claim-final-%d", i), "flagged",
			domain.PolarityPositive, adminPrincipal,
			v2Person(fmt.Sprintf("person:final-%d", i), fmt.Sprintf("Final%d", i)))
	}
	a.reset()
	dry := v2Eval(t, api, admin,
		v2EvalReq("DIRECTORY", "/public", []string{}, map[string]any{"max_hops": 1}),
		http.StatusOK)
	if dry.Status != domain.EvalComplete || !dry.Publishable {
		t.Fatalf("dry final probe eval=%+v", dry)
	}
	spaceCalls := 0
	for _, call := range a.snapshotCalls() {
		if call.method == "QuerySpace" {
			spaceCalls++
		}
	}
	if spaceCalls < 3 {
		t.Fatalf("dry final probe calls=%+v", a.snapshotCalls())
	}
	a.reset()
	a.blockAt = int64(spaceCalls)
	start := time.Now()
	result := v2Eval(t, api, admin,
		v2EvalReq("DIRECTORY", "/public", []string{}, map[string]any{"max_hops": 1}),
		http.StatusOK)
	elapsed := time.Since(start)
	if result.Publishable || result.Status == domain.EvalComplete {
		t.Fatalf("final probe timeout published: %+v", result)
	}
	if result.Status != domain.EvalIncompleteBudgetExceeded &&
		result.Status != domain.EvalDelegatedToNib {
		t.Fatalf("final probe timeout status=%+v", result)
	}
	if result.Status == domain.EvalDelegatedToNib && result.DelegationTaskID == "" {
		t.Fatalf("delegated final probe missing task id: %+v", result)
	}
	if elapsed > time.Second {
		t.Fatalf("final probe timeout exceeded configured limit: %s", elapsed)
	}
	if result.CostMetrics.ActorWaitMs <= 0 {
		t.Fatalf("final probe wait not recorded: %+v", result.CostMetrics)
	}
}

func TestV2API_QC007_OpaqueMovedPeerEvidence(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/vault")
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	v2SetupRootOntology(t, api, admin)
	for _, path := range []string{"/public", "/vault"} {
		v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
	}
	v2ApplyFact(t, api, admin, "/public", "obs-moved-src", "claim-moved-src", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:moved-src", "公开源"))
	// Evidence claim lives in the readable /public origin but names only the
	// peer that moves behind the vault fence.
	v2ApplyFact(t, api, admin, "/public", "obs-moved-ev", "claim-moved-ev", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:moved-tgt", "机密目标"))
	v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
		"entity_id": "person:moved-tgt", "from_space_path": "/public",
		"to_space_path": "/vault", "new_visibility": "PUBLIC",
	}, http.StatusOK)
	v2Call(t, api, http.MethodPost, "/api/v1/links", admin, map[string]any{
		"link_id": "link-moved-v2", "source_space_path": "/public",
		"source_entity_id":  "person:moved-src",
		"target_space_path": "/vault", "target_entity_id": "person:moved-tgt",
		"predicate": "flagged", "evidence_origin_space": "/public",
		"evidence_claim_id": "claim-moved-ev",
	}, http.StatusCreated)
	cat, _ := fetchCatalog(t, api, admin)
	link := cat.Catalog.PeerLinks["link-moved-v2"]
	if link.Status != domain.PeerLinkActive {
		v2Call(t, api, http.MethodPost, "/api/v1/links/link-moved-v2/review", admin, map[string]any{
			"side": "TARGET", "expected_version": link.Version, "approve": true, "comment": "activate",
		}, http.StatusOK)
	}
	setTestVaultFence(t, api, admin, "/vault", true)
	grantTestPermission(t, api, admin, "/public", "user:bob", 1)

	bob := headersFor(protocol.PrincipalUser, "user:bob")
	status, previewRaw := api.do(t, http.MethodPost, "/api/v1/entities/preview", bob,
		map[string]any{"entity_id": "person:moved-src"})
	if status != http.StatusOK {
		t.Fatalf("bob moved-peer preview status=%d body=%s", status, previewRaw)
	}
	var preview domain.GraphPreviewResp
	if err := json.Unmarshal(previewRaw, &preview); err != nil {
		t.Fatalf("decode moved-peer preview: %v body=%s", err, previewRaw)
	}
	opaqueNodes := make([]domain.GraphNode, 0, 1)
	for _, node := range preview.Nodes {
		if strings.HasPrefix(node.EntityID, "opaque:") {
			opaqueNodes = append(opaqueNodes, node)
		}
	}
	if len(opaqueNodes) != 1 || opaqueNodes[0].EntityID != "opaque:link-moved-v2" ||
		!opaqueNodes[0].Opaque || opaqueNodes[0].Label != "[REDACTED]" {
		t.Fatalf("moved-peer opaque preview nodes=%+v", preview.Nodes)
	}
	for _, forbidden := range []string{"/vault", "person:moved-tgt", "claim-moved-ev", "obs-moved-ev"} {
		if strings.Contains(string(previewRaw), forbidden) {
			t.Fatalf("moved-peer preview leaked %q: %s", forbidden, previewRaw)
		}
	}
	evalStatus, evalRaw := api.do(t, http.MethodPost, "/api/v1/eval", bob,
		v2EvalReq("ROOTS", "/public", []string{"person:moved-src"}, map[string]any{"max_hops": 1}))
	if evalStatus != http.StatusOK {
		t.Fatalf("bob moved-peer eval status=%d body=%s", evalStatus, evalRaw)
	}
	for _, forbidden := range []string{"/vault", "person:moved-tgt", "claim-moved-ev", "obs-moved-ev", "opaque:"} {
		if strings.Contains(string(evalRaw), forbidden) {
			t.Fatalf("bob moved-peer eval leaked %q: %s", forbidden, evalRaw)
		}
	}
}

func TestV2API_Adversarial(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		run  func(*testing.T)
	}{
		{"CE01_split_proof_directory_invariance", v2API_CE01_SplitProofDirectoryInvariance},
		{"CE02_zero_hop_and_import_modes", v2API_CE02_ZeroHopsImportModesAndDirectoryClaims},
		{"CE03_move_retract_preview_and_settings", v2API_CE03_MoveRetractPreviewAndSettings},
		{"CE04_canonical_grounding_and_shared_witness", v2API_CE04_CrossDirRefutationDedupAndProvenance},
		{"CE05_CE06_budget_and_revalidate_stale", v2API_CE05_CE06_BudgetAndRevalidateStale},
		{"CE07_links_evidence_and_retraction", v2API_CE07_LinksEvidenceAndRetraction},
		{"CE08_bounded_cost_and_unrelated_facts", v2API_CE08_BoundedCostAndUnrelatedFacts},
		{"catalog_privacy_imports_and_case_ontology", v2API_CatalogPrivacyImportsAndCaseOntology},
		{"write_gate_and_zero_vault_leak", v2API_WriteGateAndZeroVaultLeak},
		{"search_alias_paging_and_strict_payloads", v2API_SearchAliasPagingAndStrictPayloads},
	}
	for _, tc := range cases {
		t.Run(tc.name, tc.run)
	}
}

func TestV2API_QC013_PeerLinkIndependentEvidence(t *testing.T) {
	t.Parallel()
	t.Run("readable_independent_evidence_and_retraction", func(t *testing.T) {
		t.Parallel()
		api := newTestAPI(t, server.Options{})
		admin := adminHeaders()
		createTestSpaces(t, api, admin, "/public", "/vault")
		grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
		v2SetupRootOntology(t, api, admin)
		for _, path := range []string{"/public", "/vault"} {
			v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
		}
		v2ApplyFact(t, api, admin, "/public", "obs-qc013-src", "claim-qc013-src", "flagged",
			domain.PolarityPositive, adminPrincipal, v2Person("person:qc013-src", "公开源"))
		v2ApplyFact(t, api, admin, "/public", "obs-qc013-ev", "claim-qc013-ev", "flagged",
			domain.PolarityPositive, adminPrincipal, v2Person("person:qc013-ev", "独立证据"))
		v2ApplyFact(t, api, admin, "/vault", "obs-qc013-tgt", "claim-qc013-tgt", "flagged",
			domain.PolarityPositive, adminPrincipal, v2Person("person:qc013-tgt", "目标"))
		for entity, spacePath := range map[string]string{
			"person:qc013-src": "/public",
			"person:qc013-ev":  "/public",
			"person:qc013-tgt": "/vault",
		} {
			v2Call(t, api, http.MethodPut, "/api/v1/entities/"+entity+"/settings", admin, map[string]any{
				"space_path": spacePath, "visibility": "PUBLIC",
			}, http.StatusOK)
		}
		v2Call(t, api, http.MethodPost, "/api/v1/links", admin, map[string]any{
			"link_id": "link-qc013", "source_space_path": "/public", "source_entity_id": "person:qc013-src",
			"target_space_path": "/vault", "target_entity_id": "person:qc013-tgt",
			"predicate": "flagged", "evidence_origin_space": "/public", "evidence_claim_id": "claim-qc013-ev",
		}, http.StatusCreated)
		activateTestPeerLink(t, api, admin, "link-qc013")

		before := v2RootsEval(t, api, admin, "/public", []string{"person:qc013-src"},
			map[string]any{"max_hops": 1})
		if before.Status != domain.EvalComplete || !before.Publishable || before.Snapshot == nil {
			t.Fatalf("independent evidence peer eval=%+v", before)
		}
		v2RequireFact(t, before.Snapshot, `flagged("person:qc013-tgt")`)
		if before.CostMetrics.RowsRead <= 0 || before.CostMetrics.PayloadBytes <= 0 {
			t.Fatalf("independent evidence lookup I/O not counted: %+v", before.CostMetrics)
		}

		v2ApplyMutation(t, api, admin, "/public", "retract independent evidence",
			domain.WriteMutation{Tombstones: []domain.Tombstone{{
				ID: "tomb-qc013-ev", TargetKind: domain.TargetClaim, TargetID: "claim-qc013-ev",
				Reason: "evidence retracted", Author: adminPrincipal,
			}}}, http.StatusOK)
		afterRetract := v2RootsEval(t, api, admin, "/public", []string{"person:qc013-src"},
			map[string]any{"max_hops": 1})
		if afterRetract.Status != domain.EvalComplete || afterRetract.Snapshot == nil {
			t.Fatalf("post-retract eval=%+v", afterRetract)
		}
		if _, ok := v2FactByKey(afterRetract.Snapshot, `flagged("person:qc013-tgt")`); ok {
			t.Fatalf("retracted independent evidence still traversed: %+v", afterRetract.Snapshot)
		}
	})

	t.Run("unreadable_evidence_excluded_without_leak", func(t *testing.T) {
		t.Parallel()
		api := newTestAPI(t, server.Options{})
		admin := adminHeaders()
		createTestSpaces(t, api, admin, "/public", "/other", "/vault")
		grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
		v2SetupRootOntology(t, api, admin)
		for _, path := range []string{"/public", "/other", "/vault"} {
			v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
		}
		v2ApplyFact(t, api, admin, "/public", "obs-qc013-u-src", "claim-qc013-u-src", "flagged",
			domain.PolarityPositive, adminPrincipal, v2Person("person:qc013-u-src", "公开源"))
		v2ApplyFact(t, api, admin, "/other", "obs-qc013-u-tgt", "claim-qc013-u-tgt", "flagged",
			domain.PolarityPositive, adminPrincipal, v2Person("person:qc013-u-tgt", "可见目标"))
		// Independent evidence entity owned by the vault-fenced directory.
		v2ApplyFact(t, api, admin, "/vault", "obs-qc013-vault-ev", "claim-qc013-vault-ev", "flagged",
			domain.PolarityPositive, adminPrincipal, v2Person("person:qc013-vault-ev", "机密证据"))
		// Evidence claim in the readable directory naming the vault-owned entity.
		v2ApplyFact(t, api, admin, "/public", "obs-qc013-hidden-ev", "claim-qc013-hidden-ev", "flagged",
			domain.PolarityPositive, adminPrincipal, v2Person("person:qc013-vault-ev", "机密证据"))
		for entity, spacePath := range map[string]string{
			"person:qc013-u-src":    "/public",
			"person:qc013-u-tgt":    "/other",
			"person:qc013-vault-ev": "/vault",
		} {
			v2Call(t, api, http.MethodPut, "/api/v1/entities/"+entity+"/settings", admin, map[string]any{
				"space_path": spacePath, "visibility": "PUBLIC",
			}, http.StatusOK)
		}
		v2Call(t, api, http.MethodPost, "/api/v1/links", admin, map[string]any{
			"link_id": "link-qc013-vault-origin", "source_space_path": "/public",
			"source_entity_id": "person:qc013-u-src", "target_space_path": "/other",
			"target_entity_id": "person:qc013-u-tgt", "predicate": "flagged",
			"evidence_origin_space": "/vault", "evidence_claim_id": "claim-qc013-vault-ev",
		}, http.StatusCreated)
		v2Call(t, api, http.MethodPost, "/api/v1/links", admin, map[string]any{
			"link_id": "link-qc013-hidden-entity", "source_space_path": "/public",
			"source_entity_id": "person:qc013-u-src", "target_space_path": "/other",
			"target_entity_id": "person:qc013-u-tgt", "predicate": "flagged",
			"evidence_origin_space": "/public", "evidence_claim_id": "claim-qc013-hidden-ev",
		}, http.StatusCreated)
		activateTestPeerLink(t, api, admin, "link-qc013-vault-origin")
		activateTestPeerLink(t, api, admin, "link-qc013-hidden-entity")
		adminEval := v2RootsEval(t, api, admin, "/public", []string{"person:qc013-u-src"},
			map[string]any{"max_hops": 1})
		if adminEval.Status != domain.EvalComplete || adminEval.Snapshot == nil {
			t.Fatalf("admin independent evidence eval=%+v", adminEval)
		}
		v2RequireFact(t, adminEval.Snapshot, `flagged("person:qc013-u-tgt")`)

		setTestVaultFence(t, api, admin, "/vault", true)
		grantTestPermission(t, api, admin, "/public", "user:bob", 1)
		grantTestPermission(t, api, admin, "/other", "user:bob", 1)
		bob := headersFor(protocol.PrincipalUser, "user:bob")
		bobEval := v2RootsEval(t, api, bob, "/public", []string{"person:qc013-u-src"},
			map[string]any{"max_hops": 1})
		if bobEval.Status != domain.EvalComplete || !bobEval.Publishable || bobEval.Snapshot == nil {
			t.Fatalf("bob unreadable evidence eval=%+v", bobEval)
		}
		if _, ok := v2FactByKey(bobEval.Snapshot, `flagged("person:qc013-u-tgt")`); ok {
			t.Fatalf("unreadable evidence still traversed: %+v", bobEval.Snapshot)
		}
		if bobEval.CostMetrics.RowsRead <= 0 || bobEval.CostMetrics.PayloadBytes <= 0 {
			t.Fatalf("bob unreadable evidence I/O not counted: %+v", bobEval.CostMetrics)
		}
		raw := v2Call(t, api, http.MethodPost, "/api/v1/eval", bob,
			v2EvalReq("ROOTS", "/public", []string{"person:qc013-u-src"}, map[string]any{"max_hops": 1}),
			http.StatusOK)
		for _, forbidden := range []string{
			"/vault", "person:qc013-vault-ev", "claim-qc013-vault-ev", "obs-qc013-vault-ev",
			"claim-qc013-hidden-ev", "obs-qc013-hidden-ev",
		} {
			if strings.Contains(string(raw), forbidden) {
				t.Fatalf("bob unreadable evidence eval leaked %q: %s", forbidden, raw)
			}
		}
	})

	t.Run("three_hop_independent_evidence_frontier", func(t *testing.T) {
		t.Parallel()
		api := newTestAPI(t, server.Options{})
		admin := adminHeaders()
		createTestSpaces(t, api, admin, "/public", "/other", "/vault")
		grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
		v2SetupRootOntology(t, api, admin)
		for _, path := range []string{"/public", "/other", "/vault"} {
			v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
		}
		for _, fact := range []struct {
			space, obs, claim, entity, label string
		}{
			{"/public", "obs-qc015-a", "claim-qc015-a", "person:qc015-a", "起点"},
			{"/other", "obs-qc015-b", "claim-qc015-b", "person:qc015-b", "二跳"},
			{"/vault", "obs-qc015-c", "claim-qc015-c", "person:qc015-c", "三跳"},
			{"/other", "obs-qc015-d", "claim-qc015-d", "person:qc015-d", "终点"},
		} {
			v2ApplyFact(t, api, admin, fact.space, fact.obs, fact.claim, "flagged",
				domain.PolarityPositive, adminPrincipal, v2Person(fact.entity, fact.label))
		}
		for entity, spacePath := range map[string]string{
			"person:qc015-a": "/public",
			"person:qc015-b": "/other",
			"person:qc015-c": "/vault",
			"person:qc015-d": "/other",
		} {
			v2Call(t, api, http.MethodPut, "/api/v1/entities/"+entity+"/settings", admin, map[string]any{
				"space_path": spacePath, "visibility": "PUBLIC",
			}, http.StatusOK)
		}
		links := []struct {
			id, srcSpace, src, tgtSpace, tgt, evSpace, evClaim string
		}{
			{"link-qc015-ab", "/public", "person:qc015-a", "/other", "person:qc015-b", "/vault", "claim-qc015-c"},
			{"link-qc015-bc", "/other", "person:qc015-b", "/vault", "person:qc015-c", "/other", "claim-qc015-b"},
			{"link-qc015-cd", "/vault", "person:qc015-c", "/other", "person:qc015-d", "/public", "claim-qc015-a"},
		}
		for _, link := range links {
			v2Call(t, api, http.MethodPost, "/api/v1/links", admin, map[string]any{
				"link_id": link.id, "source_space_path": link.srcSpace,
				"source_entity_id": link.src, "target_space_path": link.tgtSpace,
				"target_entity_id": link.tgt, "predicate": "flagged",
				"evidence_origin_space": link.evSpace, "evidence_claim_id": link.evClaim,
			}, http.StatusCreated)
			activateTestPeerLink(t, api, admin, link.id)
		}
		eval := v2RootsEval(t, api, admin, "/public", []string{"person:qc015-a"},
			map[string]any{"max_hops": 3})
		if eval.Status != domain.EvalComplete || !eval.Publishable || eval.Snapshot == nil {
			t.Fatalf("three-hop independent evidence eval=%+v", eval)
		}
		for _, want := range []string{
			`flagged("person:qc015-b")`,
			`flagged("person:qc015-c")`,
			`flagged("person:qc015-d")`,
		} {
			v2RequireFact(t, eval.Snapshot, want)
		}
	})
}
