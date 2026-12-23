package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/persistcodec"
	"github.com/lonegunmanb/erya/internal/server"
)

type probeInvoker struct {
	inner relayInvoker
	mu    sync.Mutex
	calls map[string]*probeCall
	seq   []string
}

type probeCall struct {
	n      int
	total  time.Duration
	max    time.Duration
	in     int
	out    int
	maxOut int
}

func (p *probeInvoker) reset() {
	p.mu.Lock()
	p.calls = map[string]*probeCall{}
	p.seq = nil
	p.mu.Unlock()
}

func (p *probeInvoker) snapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	keys := make([]string, 0, len(p.calls))
	for k := range p.calls {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		c := p.calls[k]
		out = append(out, fmt.Sprintf("%s n=%d total=%s max=%s in=%d out=%d maxOut=%d", k, c.n, c.total, c.max, c.in, c.out, c.maxOut))
	}
	return out
}

func (p *probeInvoker) InvokeActor(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
	_ = actorID
	start := time.Now()
	raw, err := p.inner.InvokeActor(ctx, actorType, actorID, method, payload)
	d := time.Since(start)
	key := actorType + "|" + actorID + "|" + method
	p.mu.Lock()
	if p.calls == nil {
		p.calls = map[string]*probeCall{}
	}
	p.seq = append(p.seq, fmt.Sprintf("%s|%s kind=%s out=%d", actorType, actorID, string(payload), len(raw)))
	c := p.calls[key]
	if c == nil {
		c = &probeCall{}
		p.calls[key] = c
	}
	c.n++
	c.total += d
	if d > c.max {
		c.max = d
	}
	c.in += len(payload)
	c.out += len(raw)
	if len(raw) > c.maxOut {
		c.maxOut = len(raw)
	}
	p.mu.Unlock()
	return raw, err
}

func TestTempProbeEvalCalls(t *testing.T) {
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cluster.WaitOutboxDrained(4 * time.Second)
		_ = cluster.Close()
	})
	inv := &probeInvoker{inner: cluster.Invoker()}
	srv, err := server.NewServer(inv, server.Options{EventPollInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	api := &testAPI{cluster: cluster, handler: srv.Handler()}
	admin := adminHeaders()
	call := func(method, path string, body any, want int) []byte {
		t.Helper()
		status, raw := stage6Record(t, api.handler, method, path, admin, body)
		if status != want {
			t.Fatalf("%s %s status=%d want=%d: %s", method, path, status, want, raw)
		}
		return raw
	}
	const path = "/cost"
	call(http.MethodPost, "/api/v1/spaces", map[string]any{"space_path": path}, http.StatusCreated)
	call(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
		"space_path": "/", "summary": "ontology", "mutation": domain.WriteMutation{Terms: []domain.TermDef{
			spaceTerm("person", domain.TermEntityKind, nil, false),
			spaceTerm("flagged", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false),
		}},
	}, http.StatusOK)
	call(http.MethodPut, "/api/v1/spaces/imports", map[string]any{"space_path": path, "imports": v2RootImports()}, http.StatusOK)
	call(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
		"space_path": path, "summary": "selected root", "mutation": v2FactMutation(path, "obs-root", "claim-root",
			"flagged", domain.PolarityPositive, adminPrincipal, v2Person("person:selected", "Selected")),
	}, http.StatusOK)
	call(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
		"space_path": path, "summary": "unrelated facts", "mutation": v2BulkFactsMutation(path, "obs-bulk", 5000, adminPrincipal),
	}, http.StatusOK)
	if err := cluster.WaitOutboxDrained(4 * time.Second); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	{
		sm := api.cluster.Space(path).GetStateManager()
		var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
		if err := sm.Get(ctx, actorrt.KeyActorEnvelope, &env); err != nil {
			t.Fatal(err)
		}
		full, _ := json.Marshal(env)
		dom, _ := json.Marshal(env.Domain)
		st, _ := json.Marshal(env.Domain.State)
		led, _ := json.Marshal(env.Domain.State.Ledger)
		adj, _ := json.Marshal(env.Domain.State.Adjacency)
		rev, _ := json.Marshal(env.Domain.State.Revisions)
		le, _ := json.Marshal(env.Domain.LastEvents)
		out, _ := json.Marshal(env.Outbox)
		c, _ := json.Marshal(env.Domain.State.Ledger.Claims)
		m, _ := json.Marshal(env.Domain.State.Ledger.Mentions)
		o, _ := json.Marshal(env.Domain.State.Ledger.Observations)
		lk, _ := json.Marshal(env.Domain.State.Ledger.MentionLinks)
		tm, _ := json.Marshal(env.Domain.State.Ledger.Tombstones)
		gb := bytes.Buffer{}
		t0 := time.Now()
		_ = gob.NewEncoder(&gb).Encode(env.Domain.State.Ledger)
		gt1 := time.Since(t0)
		b64 := base64.StdEncoding.EncodeToString(gb.Bytes())
		t0 = time.Now()
		rawb, _ := base64.StdEncoding.DecodeString(b64)
		var gld domain.SpaceLedger
		_ = gob.NewDecoder(bytes.NewReader(rawb)).Decode(&gld)
		gt2 := time.Since(t0)
		adjStart := time.Now()
		_ = domain.RebuildSpaceAdjacency(domain.ResolveEffectiveOntology(nil, env.Domain.State.Ontology, nil, ""), env.Domain.State)
		gt3 := time.Since(adjStart)
		t.Logf("GOB ledger bytes=%d b64=%d enc=%s b64dec+dec=%s rebuildAdj=%s", gb.Len(), len(b64), gt1, gt2, gt3)
		t.Logf("SPACE sizes full=%d dom=%d state=%d ledger=%d adj=%d rev=%d lastEvents=%d nLE=%d outbox=%d claims=%d mentions=%d revs=%d | claimsB=%d mentionsB=%d obsB=%d linksB=%d tomsB=%d", len(full), len(dom), len(st), len(led), len(adj), len(rev), len(le), len(env.Domain.LastEvents), len(out), len(env.Domain.State.Ledger.Claims), len(env.Domain.State.Ledger.Mentions), len(env.Domain.State.Revisions), len(c), len(m), len(o), len(lk), len(tm))
		{
			var spayload []byte
			t0 := time.Now()
			for i := 0; i < 5; i++ {
				spayload, _ = env.Domain.State.EncodePersist()
			}
			denc := time.Since(t0) / 5
			var sdec domain.SpaceState
			t0 = time.Now()
			for i := 0; i < 5; i++ {
				_ = sdec.DecodePersist(spayload)
			}
			ddec := time.Since(t0) / 5
			t0 = time.Now()
			var sdom []byte
			for i := 0; i < 5; i++ {
				sdom, _ = json.Marshal(env.Domain)
			}
			dm := time.Since(t0) / 5
			var outDom space.SpaceDomain
			t0 = time.Now()
			for i := 0; i < 5; i++ {
				_ = json.Unmarshal(sdom, &outDom)
			}
			dum := time.Since(t0) / 5
			t.Logf("CODEC space stateBin=%d enc=%s dec=%s domJSON=%d marshal=%s unmarshal=%s", len(spayload), denc, ddec, len(sdom), dm, dum)
			t0 = time.Now()
			for i := 0; i < 5; i++ {
				_ = env.Domain.State.Clone()
			}
			t.Logf("CODEC state clone=%s", time.Since(t0)/5)
			leBin, leErr := persistcodec.Marshal(env.Domain.LastEvents)
			t.Logf("CODEC lastEventsBin=%d err=%v", len(leBin), leErr)
			t0 = time.Now()
			var leOut []domain.CognitiveEvent
			for i := 0; i < 5; i++ {
				leOut = nil
				_ = persistcodec.Unmarshal(leBin, &leOut)
			}
			t.Logf("CODEC lastEventsDec=%s n=%d", time.Since(t0)/5, len(leOut))
			var pr struct {
				Encoding string          `json:"encoding"`
				Payload  []byte          `json:"payload"`
				State    json.RawMessage `json:"state"`
			}
			t0 = time.Now()
			for i := 0; i < 5; i++ {
				pr = struct {
					Encoding string          `json:"encoding"`
					Payload  []byte          `json:"payload"`
					State    json.RawMessage `json:"state"`
				}{}
				_ = json.Unmarshal(sdom, &pr)
			}
			t.Logf("CODEC probeJSON=%s payload=%d", time.Since(t0)/5, len(pr.Payload))
			var sw struct {
				State      []byte
				LastEvents []domain.CognitiveEvent
			}
			t0 = time.Now()
			for i := 0; i < 5; i++ {
				sw = struct {
					State      []byte
					LastEvents []domain.CognitiveEvent
				}{}
				_ = persistcodec.Unmarshal(pr.Payload, &sw)
			}
			t.Logf("CODEC wireDec=%s stateLen=%d", time.Since(t0)/5, len(sw.State))
			t0 = time.Now()
			for i := 0; i < 5; i++ {
				_ = env.Domain.State.DecodePersist(sw.State)
			}
			t.Logf("CODEC stateFromWireDec=%s", time.Since(t0)/5)
			uniq := map[string]int{}
			for _, ev := range env.Domain.LastEvents {
				uniq[string(ev.Type)]++
				uniq["t:"+ev.TargetID]++
				uniq["s:"+ev.Summary]++
			}
			t.Logf("EVENTS n=%d sample=%+v", len(env.Domain.LastEvents), env.Domain.LastEvents[1])
			uniqT := map[string]int{}
			for k := range uniq {
				if len(k) > 0 && k[0] == 't' {
					uniqT[k]++
				}
			}
			t.Logf("EVENTS uniqMap=%d uniqT=%d", len(uniq), len(uniqT))
		}
		var catEnv actorrt.PersistedEnvelope[catalog.CatalogCtrl, catalog.CatalogDomain]
		csm := api.cluster.Catalog().GetStateManager()
		if err := csm.Get(ctx, actorrt.KeyActorEnvelope, &catEnv); err != nil {
			t.Fatal(err)
		}
		cfull, _ := json.Marshal(catEnv)
		cst, _ := json.Marshal(catEnv.Domain.State)
		log, _ := json.Marshal(catEnv.Domain.OutboxHistory)
		er, _ := json.Marshal(catEnv.Domain.State.EntityRegistry)
		fi, _ := json.Marshal(catEnv.Domain.State.EntityFactIndex)
		fp, _ := json.Marshal(catEnv.Domain.State.EntityFootprints)
		sp, _ := json.Marshal(catEnv.Domain.State.Spaces)
		t0 = time.Now()
		var sg struct {
			E map[string]domain.EntityMeta
			F map[string][]domain.FactLocator
			P map[string][]domain.FootprintEntry
		}
		sg.E = catEnv.Domain.State.EntityRegistry
		sg.F = catEnv.Domain.State.EntityFactIndex
		sg.P = catEnv.Domain.State.EntityFootprints
		cgb := bytes.Buffer{}
		_ = gob.NewEncoder(&cgb).Encode(&sg)
		cgt1 := time.Since(t0)
		cb64 := base64.StdEncoding.EncodeToString(cgb.Bytes())
		t0 = time.Now()
		crb, _ := base64.StdEncoding.DecodeString(cb64)
		var csg struct {
			E map[string]domain.EntityMeta
			F map[string][]domain.FactLocator
			P map[string][]domain.FootprintEntry
		}
		_ = gob.NewDecoder(bytes.NewReader(crb)).Decode(&csg)
		cgt2 := time.Since(t0)
		t.Logf("GOB cat bytes=%d b64=%d enc=%s b64dec+dec=%s", cgb.Len(), len(cb64), cgt1, cgt2)
		t.Logf("CAT sizes full=%d state=%d outboxHist=%d entities=%d factIdx=%d footprints=%d | entityB=%d factIdxB=%d fpB=%d spacesB=%d", len(cfull), len(cst), len(log), len(catEnv.Domain.State.EntityRegistry), len(catEnv.Domain.State.EntityFactIndex), len(catEnv.Domain.State.EntityFootprints), len(er), len(fi), len(fp), len(sp))
		{
			var cpayload []byte
			t0 := time.Now()
			for i := 0; i < 5; i++ {
				cpayload, _ = catEnv.Domain.State.EncodePersist()
			}
			cenc := time.Since(t0) / 5
			var cdec domain.CatalogState
			t0 = time.Now()
			for i := 0; i < 5; i++ {
				_ = cdec.DecodePersist(cpayload)
			}
			cdecT := time.Since(t0) / 5
			t0 = time.Now()
			var cdom []byte
			for i := 0; i < 5; i++ {
				cdom, _ = json.Marshal(catEnv.Domain)
			}
			cm := time.Since(t0) / 5
			var outCat catalog.CatalogDomain
			t0 = time.Now()
			for i := 0; i < 5; i++ {
				_ = json.Unmarshal(cdom, &outCat)
			}
			cum := time.Since(t0) / 5
			t.Logf("CODEC cat stateBin=%d enc=%s dec=%s domJSON=%d marshal=%s unmarshal=%s", len(cpayload), cenc, cdecT, len(cdom), cm, cum)
		}
	}
	body := v2EvalReq("ROOTS", path, []string{"person:selected"}, nil)
	raw := call(http.MethodPost, "/api/v1/eval", body, http.StatusOK)
	result := stage6Decode[v2EvalEnvelope](t, raw)
	t.Logf("warmup rows=%d wire=%d totalms=%d elapsed=%d", result.CostMetrics.RowsRead, result.CostMetrics.PayloadBytes, result.CostMetrics.TotalElapsedMs, result.CostMetrics.ActorWaitMs)
	for i := 0; i < 2; i++ {
		inv.reset()
		start := time.Now()
		raw = call(http.MethodPost, "/api/v1/eval", body, http.StatusOK)
		d := time.Since(start)
		result = stage6Decode[v2EvalEnvelope](t, raw)
		t.Logf("eval %d elapsed=%s rows=%d wire=%d actorwait=%d status=%s complete=%v", i, d, result.CostMetrics.RowsRead, result.CostMetrics.PayloadBytes, result.CostMetrics.ActorWaitMs, result.Status, result.Manifest.Complete)
		for _, line := range inv.snapshot() {
			t.Logf("  %s", line)
		}
		for _, line := range inv.seq {
			t.Logf("    seq: %s", line)
		}
	}
	_ = strings.Builder{}
}

func BenchmarkTempDirectQuery(b *testing.B) {
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = cluster.Close() })
	inv := cluster.Invoker()
	srv, err := server.NewServer(inv, server.Options{EventPollInterval: 5 * time.Millisecond})
	if err != nil {
		b.Fatal(err)
	}
	api := &testAPI{cluster: cluster, handler: srv.Handler()}
	admin := adminHeaders()
	call := func(method, path string, body any, want int) []byte {
		payload, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range admin {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		api.handler.ServeHTTP(rec, req)
		if rec.Code != want {
			b.Fatalf("%s %s status=%d raw=%s", method, path, rec.Code, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	const path = "/cost"
	call(http.MethodPost, "/api/v1/spaces", map[string]any{"space_path": path}, http.StatusCreated)
	call(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
		"space_path": "/", "summary": "ontology", "mutation": domain.WriteMutation{Terms: []domain.TermDef{
			spaceTerm("person", domain.TermEntityKind, nil, false),
			spaceTerm("flagged", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false),
		}},
	}, http.StatusOK)
	call(http.MethodPut, "/api/v1/spaces/imports", map[string]any{"space_path": path, "imports": v2RootImports()}, http.StatusOK)
	call(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
		"space_path": path, "summary": "selected root", "mutation": v2FactMutation(path, "obs-root", "claim-root",
			"flagged", domain.PolarityPositive, adminPrincipal, v2Person("person:selected", "Selected")),
	}, http.StatusOK)
	call(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
		"space_path": path, "summary": "bulk unrelated", "mutation": v2BulkFactsMutation(path, "bulk", 5000, adminPrincipal),
	}, http.StatusOK)
	_ = cluster.WaitOutboxDrained(4 * time.Second)
	ctx := context.Background()
	payload := []byte(`{"space_path":"/cost","kind":"ONTOLOGY","allowed_claim_ids":null}`)
	for i := 0; i < 2; i++ {
		raw, err := inv.InvokeActor(ctx, "SpaceActor", path, "QuerySpace", payload)
		if err != nil {
			b.Fatal(err)
		}
		_ = raw
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		raw, err := inv.InvokeActor(ctx, "SpaceActor", path, "QuerySpace", payload)
		if err != nil {
			b.Fatal(err)
		}
		_ = raw
	}
}
