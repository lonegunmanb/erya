package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

func TestV2API_QC026_CatalogSymlinkEntityIDAfterMove(t *testing.T) {
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/source", "/via", "/vault")
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/source", v2RootImports(), http.StatusOK)
	v2SetImports(t, api, admin, "/via", v2RootImports(), http.StatusOK)
	for _, entity := range []string{"person:sym", "person:keep"} {
		v2ApplyFact(t, api, admin, "/source", "obs-"+entity, "claim-"+entity, "flagged",
			domain.PolarityPositive, adminPrincipal, v2Person(entity, entity))
		v2Call(t, api, http.MethodPut, "/api/v1/entities/"+entity+"/settings", admin, map[string]any{
			"space_path": "/source", "visibility": "PUBLIC",
		}, http.StatusOK)
	}
	for _, link := range []struct{ id, entity string }{
		{"link-sym", "person:sym"},
		{"link-keep", "person:keep"},
	} {
		mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, map[string]any{
			"link_id": link.id, "via_space_path": "/via", "host_space_path": "/source",
			"entity_id": link.entity, "mode": "RO", "allowed_predicates": []string{"flagged"}, "epoch": 1,
		}, http.StatusCreated)
	}
	grantTestPermission(t, api, admin, "/source", "user:bob", 1)
	grantTestPermission(t, api, admin, "/via", "user:bob", 1)
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	before, _ := fetchCatalog(t, api, bob)
	if _, ok := before.Catalog.Symlinks["link-sym"]; !ok {
		t.Fatalf("readable symlink missing before move: %+v", before.Catalog.Symlinks)
	}

	v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
		"entity_id": "person:sym", "from_space_path": "/source",
		"to_space_path": "/vault", "new_visibility": "PUBLIC",
	}, http.StatusOK)
	setTestVaultFence(t, api, admin, "/vault", true)

	after, raw := fetchCatalog(t, api, bob)
	if _, ok := after.Catalog.Symlinks["link-sym"]; ok {
		t.Fatalf("moved entity symlink leaked: %+v", after.Catalog.Symlinks["link-sym"])
	}
	if _, ok := after.Catalog.Symlinks["link-keep"]; !ok {
		t.Fatalf("readable symlink disappeared after move: %+v", after.Catalog.Symlinks)
	}
	if strings.Contains(string(raw), "link-sym") || strings.Contains(string(raw), "person:sym") {
		t.Fatalf("catalog response leaked moved entity symlink: %s", raw)
	}
}

func TestV2API_QC027_PeerRevokeEndpointOwnerAfterTargetUnreadable(t *testing.T) {
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/vault")
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	grantTestPermission(t, api, admin, "/public", "user:alice", 7)
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	v2SetImports(t, api, admin, "/vault", v2RootImports(), http.StatusOK)
	v2ApplyFact(t, api, admin, "/public", "obs-q027-src", "claim-q027-src", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:q027-src", "公开源"))
	v2ApplyFact(t, api, admin, "/vault", "obs-q027-tgt", "claim-q027-tgt", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:q027-tgt", "机密目标"))
	for entity, spacePath := range map[string]string{
		"person:q027-src": "/public", "person:q027-tgt": "/vault",
	} {
		v2Call(t, api, http.MethodPut, "/api/v1/entities/"+entity+"/settings", admin, map[string]any{
			"space_path": spacePath, "visibility": "PUBLIC",
		}, http.StatusOK)
	}
	v2Call(t, api, http.MethodPost, "/api/v1/links", admin, map[string]any{
		"link_id": "link-qc027", "source_space_path": "/public", "source_entity_id": "person:q027-src",
		"target_space_path": "/vault", "target_entity_id": "person:q027-tgt",
		"predicate": "flagged", "evidence_origin_space": "/public", "evidence_claim_id": "claim-q027-src",
	}, http.StatusCreated)
	activateTestPeerLink(t, api, admin, "link-qc027")
	setTestVaultFence(t, api, admin, "/vault", true)
	grantTestPermission(t, api, admin, "/public", "user:bob", 1)

	for _, user := range []string{"user:bob", "user:carol"} {
		headers := headersFor(protocol.PrincipalUser, user)
		status, raw := api.do(t, http.MethodPost, "/api/v1/links/link-qc027/revoke", headers,
			map[string]any{"reason": "unauthorized"})
		if status != http.StatusNotFound || !strings.Contains(string(raw), "link not found") {
			t.Fatalf("%s revoke status=%d body=%s want masked 404", user, status, raw)
		}
	}
	alice := headersFor(protocol.PrincipalUser, "user:alice")
	status, raw := api.do(t, http.MethodPost, "/api/v1/links/link-qc027/revoke", alice,
		map[string]any{"reason": "source-owner-cleanup"})
	if status != http.StatusOK {
		t.Fatalf("alice endpoint revoke status=%d body=%s", status, raw)
	}
	for _, hidden := range []string{"/vault", "person:q027-tgt", "obs-q027-tgt", "claim-q027-tgt"} {
		if strings.Contains(string(raw), hidden) {
			t.Fatalf("revoke response leaked %q: %s", hidden, raw)
		}
	}
	cat, _ := fetchCatalog(t, api, admin)
	if got := cat.Catalog.PeerLinks["link-qc027"].Status; got != domain.PeerLinkRevoked {
		t.Fatalf("link status=%s want REVOKED", got)
	}
}

func activateTestPeerLink(t *testing.T, api *testAPI, admin map[string]string, linkID string) {
	t.Helper()
	for i := 0; i < 3; i++ {
		cat, _ := fetchCatalog(t, api, admin)
		link := cat.Catalog.PeerLinks[linkID]
		if link.Status == domain.PeerLinkActive {
			return
		}
		side := "TARGET"
		if link.Status == domain.PeerLinkPendingSource {
			side = "SOURCE"
		}
		v2Call(t, api, http.MethodPost, "/api/v1/links/"+linkID+"/review", admin, map[string]any{
			"side": side, "expected_version": link.Version, "approve": true, "comment": "activate",
		}, http.StatusOK)
	}
	cat, _ := fetchCatalog(t, api, admin)
	if cat.Catalog.PeerLinks[linkID].Status != domain.PeerLinkActive {
		t.Fatalf("link %s not active: %+v", linkID, cat.Catalog.PeerLinks[linkID])
	}
}

func TestV2API_QC028_PreviewProjectedBaselineEdges(t *testing.T) {
	api := newTestAPI(t, server.Options{EnableV2WriteGate: true})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public", "/via", "/vault")
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	v2SetupRootOntology(t, api, admin)
	v2ApplyMutation(t, api, admin, "/", "add associated term", domain.WriteMutation{
		Terms: []domain.TermDef{spaceTerm("associated", domain.TermPredicate, []domain.RoleDef{
			{Name: "left", EntityKind: "person"}, {Name: "right", EntityKind: "person"},
		}, false)},
	}, http.StatusOK)
	for _, path := range []string{"/public", "/via", "/vault"} {
		v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
	}
	v2ApplyFact(t, api, admin, "/via", "obs-proj-a", "claim-proj-a", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:proj-a", "投影源"))
	v2ApplyFact(t, api, admin, "/public", "obs-proj-b", "claim-proj-b", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:proj-b", "投影目标"))
	v2ApplyFact(t, api, admin, "/vault", "obs-hidden", "claim-hidden", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:hidden", "隐藏目标"))
	for entity, spacePath := range map[string]string{
		"person:proj-a": "/via", "person:proj-b": "/public",
	} {
		v2Call(t, api, http.MethodPut, "/api/v1/entities/"+entity+"/settings", admin, map[string]any{
			"space_path": spacePath, "visibility": "PUBLIC",
		}, http.StatusOK)
	}
	grantTestPermission(t, api, admin, "/via", "user:bob", 1)
	grantTestPermission(t, api, admin, "/public", "user:bob", 1)
	setTestVaultFence(t, api, admin, "/vault", true)

	ctx := context.Background()
	rootResp, err := api.cluster.Space("/").QuerySpace(ctx, space.QuerySpaceReq{
		SpacePath: "/", Kind: space.QueryRawState,
	})
	if err != nil || rootResp == nil || rootResp.State == nil {
		t.Fatalf("root raw state=%+v err=%v", rootResp, err)
	}
	viaResp, err := api.cluster.Space("/via").QuerySpace(ctx, space.QuerySpaceReq{
		SpacePath: "/via", Kind: space.QueryRawState,
	})
	if err != nil || viaResp == nil || viaResp.State == nil {
		t.Fatalf("via raw state=%+v err=%v", viaResp, err)
	}
	roots := []domain.OntologyLayer{rootResp.State.Ontology, viaResp.State.Ontology}
	projResp, err := api.cluster.Space("/via").ReceiveProjection(ctx, space.ReceiveProjReq{
		SpacePath:          "/via",
		AncestorOntologies: roots,
		LinkID:             "link-proj-preview",
		Epoch:              1,
		Facts: []domain.BaselineFact{
			{
				Predicate: "associated", Args: []string{"person:proj-a", "person:proj-b"},
				RootObsIDs: []string{"obs-proj-visible"}, OriginSpace: "/public",
				EntityRoleIndexes: []int{0, 1}, EntityRoleKinds: []string{"person", "person"},
			},
			{
				Predicate: "associated", Args: []string{"person:proj-a", "person:hidden"},
				RootObsIDs: []string{"obs-proj-hidden"}, OriginSpace: "/public",
				EntityRoleIndexes: []int{0, 1}, EntityRoleKinds: []string{"person", "person"},
			},
		},
	})
	if err != nil || projResp == nil || !projResp.Accepted {
		t.Fatalf("receive projection resp=%+v err=%v", projResp, err)
	}

	bob := headersFor(protocol.PrincipalUser, "user:bob")
	status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", bob,
		map[string]any{"entity_id": "person:proj-a", "max_hops": 1})
	if status != http.StatusOK {
		t.Fatalf("projected preview status=%d body=%s", status, raw)
	}
	if strings.Contains(string(raw), "person:hidden") || strings.Contains(string(raw), "obs-proj-hidden") {
		t.Fatalf("preview leaked unreadable projection: %s", raw)
	}
	var preview domain.GraphPreviewResp
	if err := json.Unmarshal(raw, &preview); err != nil {
		t.Fatalf("decode projected preview: %v body=%s", err, raw)
	}
	found := false
	for _, edge := range preview.Edges {
		if edge.Predicate == "associated" && edge.FromEntity == "person:proj-a" &&
			edge.ToEntity == "person:proj-b" && edge.SpacePath == "/public" {
			found = true
		}
		if edge.ToEntity == "person:hidden" {
			t.Fatalf("hidden projected edge present: %+v", edge)
		}
	}
	if !found {
		t.Fatalf("projected baseline edge missing: %s", raw)
	}
}

func TestV2API_QC003_RuleFanoutVerifiedHandoff(t *testing.T) {
	var a *accountingQueryInvoker
	var armed atomic.Bool
	var persistentDrift atomic.Bool
	var tampered atomic.Int32
	var targetOcc atomic.Int32
	var rawCount atomic.Int32
	delegator := &validatingV2NibDelegator{}
	api := newWrappedTestAPI(t, server.Options{
		EnableV2WriteGate: true, EvalTimeout: 5 * time.Second, NibDelegator: delegator,
	}, func(inner relayInvoker) relayInvoker {
		a = &accountingQueryInvoker{
			inner: inner,
			tamper: func(spacePath string, kind space.QueryKind, occurrence int, raw []byte) ([]byte, error) {
				if !armed.Load() || spacePath != "/public" || kind != space.QueryRawState {
					return raw, nil
				}
				hit := occurrence == int(targetOcc.Load())
				if persistentDrift.Load() && occurrence == 2*int(rawCount.Load()) {
					hit = true
				}
				if !hit {
					return raw, nil
				}
				tampered.Add(1)
				return tamperProjectionRaw(raw)
			},
		}
		return a
	})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/public")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/public", v2RootImports(), http.StatusOK)
	for _, slot := range []string{"a", "b"} {
		v2ApplyFact(t, api, admin, "/public", "obs-fan-"+slot, "claim-fan-"+slot, "flagged",
			domain.PolarityPositive, adminPrincipal, v2Person("person:fan-"+slot, "Fanout "+slot))
	}
	roots := []string{"person:fan-a", "person:fan-b"}
	a.reset()
	dry := v2Eval(t, api, admin,
		v2EvalReq("ROOTS", "/public", roots, map[string]any{"max_hops": 0, "max_created_facts": 10}),
		http.StatusOK)
	if dry.Status != domain.EvalComplete || !dry.Publishable {
		t.Fatalf("fanout dry eval=%+v", dry)
	}
	for _, call := range a.snapshotCalls() {
		if call.spacePath == "/public" && call.kind == space.QueryRawState {
			rawCount.Add(1)
			targetOcc.Store(int32(rawCount.Load()))
		}
	}
	if rawCount.Load() < 2 {
		t.Fatalf("fanout dry raw calls=%d", rawCount.Load())
	}

	a.reset()
	resetValidatingDelegator(delegator)
	armed.Store(true)
	result := v2Eval(t, api, admin,
		v2EvalReq("ROOTS", "/public", roots, map[string]any{"max_hops": 0, "max_created_facts": 1}),
		http.StatusOK)
	armed.Store(false)
	if result.Status != domain.EvalDelegatedToNib || result.Publishable ||
		result.DelegationTaskID != "task-nib-verified" {
		t.Fatalf("fanout verified handoff eval=%+v", result)
	}
	if tampered.Load() != 1 || validatingDelegatorCalls(delegator) != 1 {
		t.Fatalf("fanout drift=%d delegator calls=%d, want 1/1",
			tampered.Load(), validatingDelegatorCalls(delegator))
	}

	a.reset()
	resetValidatingDelegator(delegator)
	tampered.Store(0)
	persistentDrift.Store(true)
	armed.Store(true)
	status, persistentRaw := api.do(t, http.MethodPost, "/api/v1/eval", admin,
		v2EvalReq("ROOTS", "/public", roots, map[string]any{"max_hops": 0, "max_created_facts": 1}))
	armed.Store(false)
	if status != http.StatusConflict || !strings.Contains(string(persistentRaw), "SNAPSHOT_CONFLICT") {
		t.Fatalf("persistent drift status=%d body=%s want 409 SNAPSHOT_CONFLICT", status, persistentRaw)
	}
	if validatingDelegatorCalls(delegator) != 0 {
		t.Fatalf("persistent drift enqueued stale input: calls=%d",
			validatingDelegatorCalls(delegator))
	}
	if tampered.Load() != 2 {
		t.Fatalf("persistent drift probes=%d want 2", tampered.Load())
	}
}

func resetValidatingDelegator(d *validatingV2NibDelegator) {
	d.mu.Lock()
	d.calls = 0
	d.last = domain.NibHandoffPayload{}
	d.mu.Unlock()
}

func validatingDelegatorCalls(d *validatingV2NibDelegator) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}
