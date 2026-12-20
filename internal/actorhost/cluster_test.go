package actorhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	daprclient "github.com/dapr/go-sdk/client"
	"github.com/dapr/go-sdk/service/common"
	"github.com/go-chi/chi/v5"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	catalogdomain "github.com/lonegunmanb/erya/internal/actor/catalog/domain"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/actor/space"
	spacedomain "github.com/lonegunmanb/erya/internal/actor/space/domain"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
)

const (
	utf8Excerpt = "《四个号码出现之前》"
	utf8Surface = "张三"
)

func TestMemCluster_EndToEndCognitivePipelineAndSymlinkProjection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cluster := mustNewCluster(t)
	admin := adminPrincipal()
	snapshot := seedSymlinkCluster(t, ctx, cluster, admin)

	hostResp := applyHostEvidence(t, ctx, cluster, admin, snapshot.Catalog)
	if !hostResp.Accepted || hostResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("host mutation not committed: %+v", hostResp)
	}
	if hostResp.Result.Revision == nil || hostResp.Result.Revision.ViaSymlink != "/overseas/sg" {
		t.Fatalf("host revision did not record via_symlink: %+v", hostResp.Result.Revision)
	}
	mustDrain(t, cluster)

	records := pollRecords(t, ctx, cluster, admin)
	assertOrderedRecords(t, records)
	assertHostRevisionRecord(t, records, "/china/pudong")
	latest := mustCatalogSnapshot(t, ctx, cluster)
	assertEntityFootprints(t, latest)
	assertViaProjection(t, ctx, cluster, true)
	assertHostRawEvidence(t, ctx, cluster)

	unlink := applyCatalog(t, ctx, cluster, catalog.CatalogCommandReq{
		Kind: catalog.CmdUnlinkSymlink, Actor: admin,
		SpacePath: "/overseas/sg", ViaSpacePath: "/overseas/sg", LinkID: "link-zhang",
	})
	if !unlink.Accepted {
		t.Fatalf("unlink rejected: %+v", unlink)
	}
	mustDrain(t, cluster)
	assertViaProjection(t, ctx, cluster, false)
}

func TestMemCluster_TwoLinksSameViaDeliverEachDirtyLink(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cluster := mustNewCluster(t)
	admin := adminPrincipal()
	seedSymlinkCluster(t, ctx, cluster, admin)

	second := applyCatalog(t, ctx, cluster, catalog.CatalogCommandReq{
		Kind: catalog.CmdRegisterSymlink, Actor: admin, SpacePath: "/overseas/sg",
		Symlink: &domain.SymlinkDef{
			LinkID: "link-zz", HostSpacePath: "/china/pudong", ViaSpacePath: "/overseas/sg",
			EntityID: "person:zz", Mode: domain.SymlinkRW,
			AllowedPredicates: []string{"public_note", "prefers", "private_call"}, Epoch: 1,
		},
	})
	if !second.Accepted {
		t.Fatalf("register second symlink rejected: %+v", second)
	}
	mustDrain(t, cluster)

	cat := mustCatalogSnapshot(t, ctx, cluster).Catalog
	firstMutation := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs-both", SpacePath: "/china/pudong", SourceID: "src-both",
			SourceKind: domain.SourceDirectRecord, Excerpt: "双实体证据", Author: admin,
		}},
		Mentions: []domain.ScopedMention{
			{ID: "person:zhang", ObsID: "obs-both", EntityKind: "person", SurfaceText: "张三"},
			{ID: "person:zz", ObsID: "obs-both", EntityKind: "person", SurfaceText: "赵六"},
		},
		Claims: []domain.Claim{
			{ID: "claim-zhang", ObsID: "obs-both", Predicate: "public_note", ArgMentionIDs: []string{"person:zhang", "note-zhang"}, Polarity: domain.PolarityPositive, Author: admin},
			{ID: "claim-zz", ObsID: "obs-both", Predicate: "public_note", ArgMentionIDs: []string{"person:zz", "note-zz"}, Polarity: domain.PolarityPositive, Author: admin},
		},
	}
	resp, err := cluster.Space("/china/pudong").ApplyMutation(ctx, space.ApplyMutationReq{
		SpacePath: "/china/pudong", Catalog: cat, Principal: admin,
		NotifyViaSpace: "/overseas/sg", NotifyLinkID: "link-zhang",
		Summary: "投影张三", Mutation: firstMutation,
	})
	if err != nil || resp == nil || !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("first projected mutation failed: resp=%+v err=%v", resp, err)
	}
	mustDrain(t, cluster)
	raw := queryRawState(t, ctx, cluster, "/overseas/sg")
	if _, ok := raw.SymlinkProjections["link-zhang"]; !ok {
		t.Fatalf("link-zhang projection missing: %+v", raw.SymlinkProjections)
	}
	if _, ok := raw.SymlinkProjections["link-zz"]; ok {
		t.Fatalf("link-zz unexpectedly projected before its link was dirty")
	}

	cat = mustCatalogSnapshot(t, ctx, cluster).Catalog
	secondMutation := domain.WriteMutation{Claims: []domain.Claim{{
		ID: "claim-zz2", ObsID: "obs-both", Predicate: "public_note",
		ArgMentionIDs: []string{"person:zz", "note-zz-2"}, Polarity: domain.PolarityPositive, Author: admin,
	}}}
	resp, err = cluster.Space("/china/pudong").ApplyMutation(ctx, space.ApplyMutationReq{
		SpacePath: "/china/pudong", Catalog: cat, Principal: admin,
		NotifyViaSpace: "/overseas/sg", NotifyLinkID: "link-zz",
		Summary: "投影赵六", Mutation: secondMutation,
	})
	if err != nil || resp == nil || !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("second projected mutation failed: resp=%+v err=%v", resp, err)
	}
	mustDrain(t, cluster)
	raw = queryRawState(t, ctx, cluster, "/overseas/sg")
	facts, ok := raw.SymlinkProjections["link-zz"]
	if !ok {
		t.Fatalf("link-zz projection missing after dirty write: %+v", raw.SymlinkProjections)
	}
	if !hasFact(facts, "public_note", "person:zz") {
		t.Fatalf("link-zz projection missing public_note(person:zz): %+v", facts)
	}
	if _, ok := raw.SymlinkProjections["link-zhang"]; !ok {
		t.Fatalf("link-zhang projection lost after second dirty link: %+v", raw.SymlinkProjections)
	}
}

func TestMemCluster_UnlinkRetractsWhenHostRevisionAhead(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cluster := mustNewCluster(t)
	admin := adminPrincipal()
	seedSymlinkCluster(t, ctx, cluster, admin)

	for i := 0; i < 3; i++ {
		cat := mustCatalogSnapshot(t, ctx, cluster).Catalog
		letter := string(rune('a' + i))
		obsID := "obs-plain-" + letter
		claimID := "claim-plain-" + letter
		resp, err := cluster.Space("/china/pudong").ApplyMutation(ctx, space.ApplyMutationReq{
			SpacePath: "/china/pudong", Catalog: cat, Principal: admin,
			Summary: "推进主机修订", Mutation: evidenceMutationFor(admin, "/china/pudong", obsID, "person:plain-"+letter, "张三"+letter, claimID, "public_note", "plain-note"),
		})
		if err != nil || resp == nil || !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
			t.Fatalf("plain mutation %d failed: resp=%+v err=%v", i, resp, err)
		}
	}
	mustDrain(t, cluster)

	resp := applyHostEvidence(t, ctx, cluster, admin, mustCatalogSnapshot(t, ctx, cluster).Catalog)
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("projection mutation failed: %+v", resp)
	}
	mustDrain(t, cluster)
	assertViaProjection(t, ctx, cluster, true)

	unlink := applyCatalog(t, ctx, cluster, catalog.CatalogCommandReq{
		Kind: catalog.CmdUnlinkSymlink, Actor: admin,
		SpacePath: "/overseas/sg", ViaSpacePath: "/overseas/sg", LinkID: "link-zhang",
	})
	if !unlink.Accepted {
		t.Fatalf("unlink rejected: %+v", unlink)
	}
	latest := mustCatalogSnapshot(t, ctx, cluster)
	if link := latest.Catalog.Symlinks["link-zhang"]; link.Active || link.Epoch != 2 {
		t.Fatalf("catalog link must be inactive at epoch 2: %+v", link)
	}
	mustDrain(t, cluster)
	assertViaProjection(t, ctx, cluster, false)

	stale, err := cluster.Space("/overseas/sg").ReceiveProjection(ctx, space.ReceiveProjReq{
		SpacePath: "/overseas/sg", LinkID: "link-zhang", Epoch: 1,
		Facts: []domain.BaselineFact{{Predicate: "public_note", Args: []string{"person:zhang", "stale-note"}}},
	})
	if err != nil || stale == nil {
		t.Fatalf("stale projection call failed: resp=%+v err=%v", stale, err)
	}
	if stale.Accepted || !stale.StaleEpoch {
		t.Fatalf("delayed old-generation snapshot must be rejected stale: %+v", stale)
	}
	assertViaProjection(t, ctx, cluster, false)
}

func evidenceMutationFor(admin protocol.CallerPrincipal, spacePath, obsID, mentionID, surface, claimID, predicate, value string) domain.WriteMutation {
	return domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: obsID, SpacePath: spacePath, SourceID: "src-" + obsID,
			SourceKind: domain.SourceDirectRecord, Excerpt: "excerpt-" + obsID, Author: admin,
		}},
		Mentions: []domain.ScopedMention{{
			ID: mentionID, ObsID: obsID, EntityKind: "person", SurfaceText: surface,
		}},
		Claims: []domain.Claim{{
			ID: claimID, ObsID: obsID, Predicate: predicate,
			ArgMentionIDs: []string{mentionID, value}, Polarity: domain.PolarityPositive, Author: admin,
		}},
	}
}

func queryRawState(t *testing.T, ctx context.Context, cluster *MemCluster, path string) *domain.SpaceState {
	t.Helper()
	rawResp, err := cluster.Space(path).QuerySpace(ctx, space.QuerySpaceReq{
		Kind: space.QueryRawState, SpacePath: path,
	})
	if err != nil || rawResp == nil || rawResp.State == nil {
		t.Fatalf("raw query %s failed: resp=%+v err=%v", path, rawResp, err)
	}
	return rawResp.State
}

func hasFact(facts []domain.BaselineFact, predicate, firstArg string) bool {
	for _, fact := range facts {
		if fact.Predicate == predicate && len(fact.Args) > 0 && fact.Args[0] == firstArg {
			return true
		}
	}
	return false
}

func TestActorHost_Adversarial(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"empty_state_dir_fails_closed", adversarialEmptyStateDir},
		{"agent_governance_denied", adversarialAgentGovernanceDenied},
		{"utf8_evidence_roundtrip", adversarialUTF8Evidence},
		{"stale_epoch_projection_rejected", adversarialStaleEpoch},
		{"empty_link_projection_fails_closed", adversarialEmptyLinkProjection},
		{"deterministic_multi_link_selection", adversarialMultiLinkSelection},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func adversarialEmptyStateDir(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	host, err := StartDaprActorHost(ctx, HostOptions{StateDir: "  \t\n"})
	if err == nil {
		t.Fatal("expected empty StateDir to fail closed")
	}
	if host != nil {
		t.Fatalf("expected nil host on error, got %#v", host)
	}
}

func adversarialAgentGovernanceDenied(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cluster := mustNewCluster(t)
	admin := adminPrincipal()
	seedSymlinkCluster(t, ctx, cluster, admin)
	agent := protocol.CallerPrincipal{
		Kind: protocol.PrincipalAgent, IdentityID: "agent:bot", OnBehalfOfUser: admin.IdentityID,
	}
	createResp := applyCatalog(t, ctx, cluster, catalog.CatalogCommandReq{
		Kind: catalog.CmdCreateSpace, Actor: agent, SpacePath: "/agent-escape",
		ExplicitMode: autoMode(),
	})
	if createResp.Accepted || createResp.ErrorCode != "PERMISSION_DENIED" {
		t.Fatalf("agent create space should be denied: %+v", createResp)
	}
	unlinkResp := applyCatalog(t, ctx, cluster, catalog.CatalogCommandReq{
		Kind: catalog.CmdUnlinkSymlink, Actor: agent,
		SpacePath: "/overseas/sg", ViaSpacePath: "/overseas/sg", LinkID: "link-zhang",
	})
	if unlinkResp.Accepted || unlinkResp.ErrorCode != "PERMISSION_DENIED" {
		t.Fatalf("agent unlink should be denied: %+v", unlinkResp)
	}
	latest := mustCatalogSnapshot(t, ctx, cluster)
	if link, ok := latest.Catalog.Symlinks["link-zhang"]; !ok || !link.Active {
		t.Fatalf("link must remain active after denied unlink: %+v", latest.Catalog.Symlinks)
	}
}

func adversarialUTF8Evidence(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cluster := mustNewCluster(t)
	admin := adminPrincipal()
	resp := applyCatalog(t, ctx, cluster, catalog.CatalogCommandReq{
		Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: "/utf8", ExplicitMode: autoMode(),
	})
	if !resp.Accepted {
		t.Fatalf("create utf8 space rejected: %+v", resp)
	}
	applyOntologyMutation(t, ctx, cluster, admin, "/utf8")
	mutResp, err := cluster.Space("/utf8").ApplyMutation(ctx, space.ApplyMutationReq{
		SpacePath: "/utf8", Catalog: mustCatalogSnapshot(t, ctx, cluster).Catalog,
		Principal: admin, Summary: "多字节证据", Mutation: hostEvidenceMutation(admin),
	})
	if err != nil || mutResp == nil || !mutResp.Accepted {
		t.Fatalf("utf8 mutation failed: resp=%+v err=%v", mutResp, err)
	}
	mustDrain(t, cluster)
	rawResp, err := cluster.Space("/utf8").QuerySpace(ctx, space.QuerySpaceReq{
		Kind: space.QueryRawState, SpacePath: "/utf8",
	})
	if err != nil || rawResp == nil || rawResp.State == nil {
		t.Fatalf("raw query failed: resp=%+v err=%v", rawResp, err)
	}
	if got := rawResp.State.Ledger.Observations["obs-host"].Excerpt; got != utf8Excerpt {
		t.Fatalf("excerpt=%q want %q", got, utf8Excerpt)
	}
	if got := rawResp.State.Ledger.Mentions["person:zhang"].SurfaceText; got != utf8Surface {
		t.Fatalf("surface=%q want %q", got, utf8Surface)
	}
	if strings.ContainsRune(rawResp.State.Ledger.Observations["obs-host"].Excerpt, '\uFFFD') {
		t.Fatal("unexpected replacement character in excerpt")
	}
	evalResp, err := cluster.Space("/utf8").QuerySpace(ctx, space.QuerySpaceReq{
		Kind: space.QueryEvalSnapshot, SpacePath: "/utf8",
	})
	if err != nil || evalResp == nil || evalResp.Snapshot == nil {
		t.Fatalf("eval query failed: resp=%+v err=%v", evalResp, err)
	}
	if got := domain.QueryFactStatus(*evalResp.Snapshot, "public_note", "person:zhang", "safe").Status; got != domain.StatusSupported {
		t.Fatalf("public_note status=%s want SUPPORTED", got)
	}
	assertHostRevisionRecord(t, pollRecords(t, ctx, cluster, admin), "/utf8")
}

func adversarialStaleEpoch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cluster := mustNewCluster(t)
	fresh, err := cluster.Space("/via").ReceiveProjection(ctx, space.ReceiveProjReq{
		SpacePath: "/via", LinkID: "link-epoch", Epoch: 5,
	})
	if err != nil || fresh == nil || !fresh.Accepted || fresh.StaleEpoch {
		t.Fatalf("fresh projection rejected: resp=%+v err=%v", fresh, err)
	}
	stale, err := cluster.Space("/via").ReceiveProjection(ctx, space.ReceiveProjReq{
		SpacePath: "/via", LinkID: "link-epoch", Epoch: 3,
	})
	if err != nil || stale == nil || stale.Accepted || !stale.StaleEpoch {
		t.Fatalf("stale projection should be rejected: resp=%+v err=%v", stale, err)
	}
}

func adversarialEmptyLinkProjection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cluster := mustNewCluster(t)
	resp, err := cluster.Space("/empty-link").ReceiveProjection(ctx, space.ReceiveProjReq{
		SpacePath: "/empty-link", Epoch: 1,
	})
	if err != nil || resp == nil || resp.Accepted || resp.StaleEpoch {
		t.Fatalf("empty link projection should fail closed: resp=%+v err=%v", resp, err)
	}
}

func adversarialMultiLinkSelection(t *testing.T) {
	dom := space.SpaceDomain{
		State: domain.SpaceState{SpacePath: "/host"},
		PendingProjections: map[string]map[string]space.PendingProjPayload{
			"/via": {
				"b": {LinkID: "b", Epoch: 1},
				"a": {LinkID: "a", Epoch: 2},
			},
		},
	}
	ctrl := space.SpaceCtrl{RevisionEpoch: 7}
	cases := []struct {
		name      string
		payload   json.RawMessage
		want      string
		wantEpoch uint64
	}{
		{"greatest_epoch_wins", json.RawMessage(`{"via_space":"/via"}`), "a", 2},
		{"explicit_hint_wins", json.RawMessage(`{"via_space":"/via","link_id":"b"}`), "b", 1},
		{"empty_payload_uses_target_actor", nil, "a", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := protocol.OutboxEnvelope{
				MessageID: "msg-link", TargetActorID: "/via",
				TargetMethod: "ReceiveProjection", Payload: tc.payload,
			}
			got := SpaceOutboxTransformer(ctrl, dom, env)
			var req space.ReceiveProjReq
			if err := json.Unmarshal(got.Payload, &req); err != nil {
				t.Fatalf("unmarshal transformer payload: %v", err)
			}
			if req.LinkID != tc.want || req.Epoch != tc.wantEpoch || req.SpacePath != "/via" {
				t.Fatalf("transformed request=%+v want link=%q epoch=%d path=/via", req, tc.want, tc.wantEpoch)
			}
			again := SpaceOutboxTransformer(ctrl, dom, env)
			if !bytes.Equal(got.Payload, again.Payload) {
				t.Fatalf("non-deterministic payload: %s vs %s", got.Payload, again.Payload)
			}
		})
	}
	tie := space.SpaceDomain{
		State: domain.SpaceState{SpacePath: "/host"},
		PendingProjections: map[string]map[string]space.PendingProjPayload{
			"/via": {
				"b": {LinkID: "b", Epoch: 3},
				"a": {LinkID: "a", Epoch: 3},
			},
		},
	}
	env := protocol.OutboxEnvelope{
		MessageID: "msg-tie", TargetActorID: "/via",
		TargetMethod: "ReceiveProjection", Payload: json.RawMessage(`{"via_space":"/via"}`),
	}
	got := SpaceOutboxTransformer(ctrl, tie, env)
	var req space.ReceiveProjReq
	if err := json.Unmarshal(got.Payload, &req); err != nil {
		t.Fatalf("unmarshal tie payload: %v", err)
	}
	if req.LinkID != "a" || req.Epoch != 3 {
		t.Fatalf("tie must pick lexicographically smallest link at epoch 3, got %+v", req)
	}
}

func adminPrincipal() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
}

func autoMode() *domain.AgentMode {
	mode := domain.AgentModeAutopilot
	return &mode
}

func mustNewCluster(t *testing.T) *MemCluster {
	t.Helper()
	cluster, err := NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	t.Cleanup(func() {
		if err := cluster.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return cluster
}

func applyCatalog(t *testing.T, ctx context.Context, cluster *MemCluster, req catalog.CatalogCommandReq) *catalog.CatalogCommandResp {
	t.Helper()
	resp, err := cluster.Catalog().ApplyCatalogCommand(ctx, req)
	if err != nil {
		t.Fatalf("ApplyCatalogCommand(%s): %v", req.Kind, err)
	}
	if resp == nil {
		t.Fatalf("ApplyCatalogCommand(%s): nil response", req.Kind)
	}
	return resp
}

func mustCatalogSnapshot(t *testing.T, ctx context.Context, cluster *MemCluster) catalog.GetCatalogResp {
	t.Helper()
	resp, err := cluster.Catalog().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil {
		t.Fatalf("GetCatalogSnapshot: %v", err)
	}
	if resp == nil {
		t.Fatal("GetCatalogSnapshot: nil response")
	}
	return *resp
}

func mustDrain(t *testing.T, cluster *MemCluster) {
	t.Helper()
	if err := cluster.WaitOutboxDrained(10 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
}

func seedSymlinkCluster(t *testing.T, ctx context.Context, cluster *MemCluster, admin protocol.CallerPrincipal) catalog.GetCatalogResp {
	t.Helper()
	for _, path := range []string{"/china", "/china/pudong", "/overseas", "/overseas/sg"} {
		resp := applyCatalog(t, ctx, cluster, catalog.CatalogCommandReq{
			Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: path, ExplicitMode: autoMode(),
		})
		if !resp.Accepted {
			t.Fatalf("create space %s rejected: %+v", path, resp)
		}
	}
	mustDrain(t, cluster)
	linkResp := applyCatalog(t, ctx, cluster, catalog.CatalogCommandReq{
		Kind: catalog.CmdRegisterSymlink, Actor: admin, SpacePath: "/overseas/sg",
		Symlink: &domain.SymlinkDef{
			LinkID: "link-zhang", ViaSpacePath: "/overseas/sg", HostSpacePath: "/china/pudong",
			EntityID: "person:zhang", Mode: domain.SymlinkRW,
			AllowedPredicates: []string{"public_note", "prefers", "private_call"}, Epoch: 1,
		},
	})
	if !linkResp.Accepted {
		t.Fatalf("register symlink rejected: %+v", linkResp)
	}
	mustDrain(t, cluster)
	for _, path := range []string{"/china/pudong", "/overseas/sg"} {
		applyOntologyMutation(t, ctx, cluster, admin, path)
	}
	mustDrain(t, cluster)
	return mustCatalogSnapshot(t, ctx, cluster)
}

func applyOntologyMutation(t *testing.T, ctx context.Context, cluster *MemCluster, admin protocol.CallerPrincipal, path string) {
	t.Helper()
	resp, err := cluster.Space(path).ApplyMutation(ctx, space.ApplyMutationReq{
		SpacePath: path, Catalog: mustCatalogSnapshot(t, ctx, cluster).Catalog,
		Principal: admin, Summary: "注册领域本体", Mutation: standardOntology(path),
	})
	if err != nil || resp == nil || !resp.Accepted {
		t.Fatalf("ontology mutation on %s failed: resp=%+v err=%v", path, resp, err)
	}
}

func standardOntology(path string) domain.WriteMutation {
	who := []domain.RoleDef{{Name: "who", EntityKind: "person"}, {Name: "what", EntityKind: "string"}}
	return domain.WriteMutation{
		Terms: []domain.TermDef{
			{Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: path, Version: 1},
			{Name: "public_note", Kind: domain.TermPredicate, Roles: who, PublicBaseline: true, Lifecycle: domain.LifecycleActive, OriginSpace: path, Version: 1},
			{Name: "prefers", Kind: domain.TermPredicate, Roles: who, Lifecycle: domain.LifecycleActive, OriginSpace: path, Version: 1},
			{Name: "private_call", Kind: domain.TermPredicate, Roles: who, Lifecycle: domain.LifecycleActive, OriginSpace: path, Version: 1},
			{Name: "vip", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "who", EntityKind: "person"}}, Lifecycle: domain.LifecycleActive, OriginSpace: path, Version: 1},
		},
		Rules: []domain.RuleDef{{
			ID: "vip_from_public", MangleClause: "vip(X) :- public_note(X, Y).",
			Lifecycle: domain.LifecycleActive, OriginSpace: path, Version: 1,
		}},
	}
}

func applyHostEvidence(t *testing.T, ctx context.Context, cluster *MemCluster, admin protocol.CallerPrincipal, cat domain.CatalogState) *space.ApplyMutationResp {
	t.Helper()
	resp, err := cluster.Space("/china/pudong").ApplyMutation(ctx, space.ApplyMutationReq{
		SpacePath: "/china/pudong", Catalog: cat, Principal: admin,
		ViaSymlink:     "/overseas/sg",
		NotifyViaSpace: "/overseas/sg", NotifyLinkID: "link-zhang",
		Summary: "境内证据入库", Mutation: hostEvidenceMutation(admin),
	})
	if err != nil {
		t.Fatalf("host ApplyMutation: %v", err)
	}
	if resp == nil {
		t.Fatal("host ApplyMutation: nil response")
	}
	return resp
}

func hostEvidenceMutation(admin protocol.CallerPrincipal) domain.WriteMutation {
	return domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs-host", SpacePath: "/china/pudong", SourceID: "src-host",
			SourceKind: domain.SourceDirectRecord, Excerpt: utf8Excerpt, Author: admin,
		}},
		Mentions: []domain.ScopedMention{{
			ID: "person:zhang", ObsID: "obs-host", EntityKind: "person", SurfaceText: utf8Surface,
		}},
		Claims: []domain.Claim{
			{ID: "claim-note", ObsID: "obs-host", Predicate: "public_note", ArgMentionIDs: []string{"person:zhang", "safe"}, Polarity: domain.PolarityPositive, Author: admin},
			{ID: "claim-pref", ObsID: "obs-host", Predicate: "prefers", ArgMentionIDs: []string{"person:zhang", "vegetarian"}, Polarity: domain.PolarityPositive, Author: admin},
			{ID: "claim-private", ObsID: "obs-host", Predicate: "private_call", ArgMentionIDs: []string{"person:zhang", "secret"}, Polarity: domain.PolarityPositive, Author: admin},
		},
	}
}

func pollRecords(t *testing.T, ctx context.Context, cluster *MemCluster, admin protocol.CallerPrincipal) []domain.JournalRecord {
	t.Helper()
	cat := mustCatalogSnapshot(t, ctx, cluster)
	resp, err := cluster.Journal().PollEvents(ctx, journal.PollEventsReq{
		CatalogSnapshot: cat.Catalog, Subscriber: admin,
		Poll: domain.JournalPollReq{AfterCursor: 0},
	})
	if err != nil {
		t.Fatalf("PollEvents: %v", err)
	}
	if resp == nil {
		t.Fatal("PollEvents: nil response")
	}
	return resp.Result.Records
}

func assertOrderedRecords(t *testing.T, records []domain.JournalRecord) {
	t.Helper()
	if len(records) == 0 {
		t.Fatal("expected non-empty journal records")
	}
	var prev uint64
	for i, record := range records {
		if record.Cursor == 0 || record.Cursor <= prev {
			t.Fatalf("record[%d] cursor=%d not strictly increasing after %d", i, record.Cursor, prev)
		}
		prev = record.Cursor
	}
}

func assertHostRevisionRecord(t *testing.T, records []domain.JournalRecord, spacePath string) {
	t.Helper()
	for _, record := range records {
		if record.Event.SpacePath == spacePath && record.Event.RevID > 0 {
			if record.Event.Type == "" {
				t.Fatalf("host revision record missing event type: %+v", record)
			}
			return
		}
	}
	t.Fatalf("no revision journal record found for %s in %d records", spacePath, len(records))
}

func assertEntityFootprints(t *testing.T, snapshot catalog.GetCatalogResp) {
	t.Helper()
	for _, entries := range snapshot.Catalog.EntityFootprints {
		for _, entry := range entries {
			if entry.SpacePath == "/china/pudong" {
				return
			}
		}
	}
	t.Fatalf("no entity footprint synced for /china/pudong: %+v", snapshot.Catalog.EntityFootprints)
}

func assertViaProjection(t *testing.T, ctx context.Context, cluster *MemCluster, linked bool) {
	t.Helper()
	resp, err := cluster.Space("/overseas/sg").QuerySpace(ctx, space.QuerySpaceReq{
		Kind: space.QueryEvalSnapshot, SpacePath: "/overseas/sg",
	})
	if err != nil || resp == nil || resp.Snapshot == nil {
		t.Fatalf("via QuerySpace: resp=%+v err=%v", resp, err)
	}
	wantPublic := domain.StatusUnknown
	if linked {
		wantPublic = domain.StatusSupported
	}
	checks := []struct {
		pred string
		args []string
		want domain.EpistemicStatus
	}{
		{"public_note", []string{"person:zhang", "safe"}, wantPublic},
		{"vip", []string{"person:zhang"}, wantPublic},
		{"private_call", []string{"person:zhang", "secret"}, domain.StatusUnknown},
		{"prefers", []string{"person:zhang", "vegetarian"}, domain.StatusUnknown},
	}
	for _, check := range checks {
		got := domain.QueryFactStatus(*resp.Snapshot, check.pred, check.args...).Status
		if got != check.want {
			t.Fatalf("%s%v status=%s want %s", check.pred, check.args, got, check.want)
		}
	}
}

func assertHostRawEvidence(t *testing.T, ctx context.Context, cluster *MemCluster) {
	t.Helper()
	resp, err := cluster.Space("/china/pudong").QuerySpace(ctx, space.QuerySpaceReq{
		Kind: space.QueryRawState, SpacePath: "/china/pudong",
	})
	if err != nil || resp == nil || resp.State == nil {
		t.Fatalf("host QuerySpace: resp=%+v err=%v", resp, err)
	}
	if got := resp.State.Ledger.Observations["obs-host"].Excerpt; got != utf8Excerpt {
		t.Fatalf("host excerpt=%q want %q", got, utf8Excerpt)
	}
	if got := resp.State.Ledger.Mentions["person:zhang"].SurfaceText; got != utf8Surface {
		t.Fatalf("host surface=%q want %q", got, utf8Surface)
	}
}

func TestActorIDTransportEncodingRoundTrip(t *testing.T) {
	ids := []string{"/china/pudong", "/overseas/sg", "/persist/child", "global", "/", "nested/a/b/c"}
	seen := make(map[string]string, len(ids))
	for _, id := range ids {
		encoded := encodeActorID(id)
		if encoded == "" || strings.Contains(encoded, "/") {
			t.Fatalf("encoded actor ID %q must be a single non-empty segment, got %q", id, encoded)
		}
		if other, dup := seen[encoded]; dup {
			t.Fatalf("actor ID mapping collision: %q and %q -> %q", other, id, encoded)
		}
		seen[encoded] = id
		if decoded := decodeActorID(encoded); decoded != id {
			t.Fatalf("round trip %q -> %q -> %q", id, encoded, decoded)
		}
	}
}

type rejectingInvoker struct{}

func (rejectingInvoker) InvokeActor(context.Context, string, string, string, []byte) ([]byte, error) {
	return nil, errors.New("actorhost test: publication unavailable")
}

func newRejectingBus(t *testing.T) *relay.InMemoryBus {
	t.Helper()
	bus := relay.NewInMemoryBus(rejectingInvoker{}, relay.BusOptions{DisableWakeWait: true})
	t.Cleanup(func() {
		if err := bus.Close(); err != nil {
			t.Errorf("bus.Close: %v", err)
		}
	})
	return bus
}

func testAdmin() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
}

func autopilot() *domain.AgentMode {
	mode := domain.AgentModeAutopilot
	return &mode
}

func TestCatalogOutbox_BacklogPreservesMessagePayloads(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	bus := newRejectingBus(t)
	var harness *actorrt.MemHarness[*catalog.SpaceCatalogActor]
	harness = actorrt.NewMemHarness(func() *catalog.SpaceCatalogActor {
		return catalog.NewSpaceCatalogActor(actorrt.Config[catalog.CatalogCtrl, catalog.CatalogDomain]{
			ReminderScheduler: harness.Reminders(),
			RelayPublisher:    bus,
			TransformOutgoing: CatalogOutboxTransformer,
		}, &catalogdomain.Logic{BootstrapAdminUserID: "user:admin"})
	})
	actor := harness.GetOrActivate(globalActorID)
	admin := testAdmin()
	commands := []catalog.CatalogCommandReq{
		{Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: "/host", ExplicitMode: autopilot()},
		{Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: "/via", ExplicitMode: autopilot()},
		{Kind: catalog.CmdRegisterSymlink, Actor: admin, SpacePath: "/via", Symlink: &domain.SymlinkDef{
			LinkID: "link-a", HostSpacePath: "/host", ViaSpacePath: "/via",
			EntityID: "person:a", Mode: domain.SymlinkRW, AllowedPredicates: []string{"public_note"}, Epoch: 1,
		}},
		{Kind: catalog.CmdUnlinkSymlink, Actor: admin, SpacePath: "/via", ViaSpacePath: "/via", LinkID: "link-a"},
		{Kind: catalog.CmdRegisterSymlink, Actor: admin, SpacePath: "/via", Symlink: &domain.SymlinkDef{
			LinkID: "link-b", HostSpacePath: "/host", ViaSpacePath: "/via",
			EntityID: "person:b", Mode: domain.SymlinkRW, AllowedPredicates: []string{"public_note"}, Epoch: 1,
		}},
		{Kind: catalog.CmdUnlinkSymlink, Actor: admin, SpacePath: "/via", ViaSpacePath: "/via", LinkID: "link-b"},
	}
	for i, req := range commands {
		resp, err := actor.ApplyCatalogCommand(ctx, req)
		if err != nil || resp == nil || !resp.Accepted {
			t.Fatalf("command %d (%s) failed: resp=%+v err=%v", i, req.Kind, resp, err)
		}
	}

	var env actorrt.PersistedEnvelope[catalog.CatalogCtrl, catalog.CatalogDomain]
	if err := harness.StateManager(globalActorID).Get(ctx, actorrt.KeyActorEnvelope, &env); err != nil {
		t.Fatalf("read catalog envelope: %v", err)
	}
	appendPayloads := make(map[string]struct{})
	projectedLinks := make(map[string]uint64)
	for _, entry := range env.Outbox {
		switch entry.TargetMethod {
		case "AppendBatch":
			var req journal.AppendBatchReq
			if err := json.Unmarshal(entry.Payload, &req); err != nil {
				t.Fatalf("unmarshal AppendBatch %s: %v", entry.MessageID, err)
			}
			if req.MessageID != entry.MessageID || len(req.Events) != 1 {
				t.Fatalf("AppendBatch payload not bound to message %s: %+v", entry.MessageID, req)
			}
			appendPayloads[string(entry.Payload)] = struct{}{}
			if req.Events[0].SpacePath == "/host" {
				appendPayloads["host-create"] = struct{}{}
			}
		case "ReceiveProjection":
			var req space.ReceiveProjReq
			if err := json.Unmarshal(entry.Payload, &req); err != nil {
				t.Fatalf("unmarshal ReceiveProjection %s: %v", entry.MessageID, err)
			}
			projectedLinks[req.LinkID] = req.Epoch
		}
	}
	if _, ok := appendPayloads["host-create"]; !ok {
		t.Fatalf("original /host AppendBatch payload was rewritten during backlog: %d distinct payloads", len(appendPayloads))
	}
	if _, ok := projectedLinks["link-a"]; !ok || projectedLinks["link-a"] != 2 {
		t.Fatalf("original link-a unlink payload not preserved: %+v", projectedLinks)
	}
	if _, ok := projectedLinks["link-b"]; !ok || projectedLinks["link-b"] != 2 {
		t.Fatalf("link-b unlink payload missing: %+v", projectedLinks)
	}
	if len(projectedLinks) != 2 {
		t.Fatalf("expected exactly two unlink payloads, got %+v", projectedLinks)
	}
}

func TestSpaceOutbox_BacklogPreservesRevisionPayloads(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	admin := testAdmin()

	var catalogHarness *actorrt.MemHarness[*catalog.SpaceCatalogActor]
	catalogHarness = actorrt.NewMemHarness(func() *catalog.SpaceCatalogActor {
		return catalog.NewSpaceCatalogActor(actorrt.Config[catalog.CatalogCtrl, catalog.CatalogDomain]{
			ReminderScheduler: catalogHarness.Reminders(),
			TransformOutgoing: CatalogOutboxTransformer,
		}, &catalogdomain.Logic{BootstrapAdminUserID: "user:admin"})
	})
	catalogActor := catalogHarness.GetOrActivate(globalActorID)
	createResp, err := catalogActor.ApplyCatalogCommand(ctx, catalog.CatalogCommandReq{
		Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: "/host", ExplicitMode: autopilot(),
	})
	if err != nil || createResp == nil || !createResp.Accepted {
		t.Fatalf("create /host failed: resp=%+v err=%v", createResp, err)
	}
	snap, err := catalogActor.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil || snap == nil {
		t.Fatalf("catalog snapshot: resp=%+v err=%v", snap, err)
	}

	bus := newRejectingBus(t)
	var spaceHarness *actorrt.MemHarness[*space.SpaceActor]
	spaceHarness = actorrt.NewMemHarness(func() *space.SpaceActor {
		return space.NewSpaceActor(actorrt.Config[space.SpaceCtrl, space.SpaceDomain]{
			ReminderScheduler: spaceHarness.Reminders(),
			RelayPublisher:    bus,
			TransformOutgoing: SpaceOutboxTransformer,
			BeforeSave:        assignSpaceProjectionLink,
		}, &spacedomain.Logic{})
	})
	actor := spaceHarness.GetOrActivate("/host")
	summaries := []string{"rev-one-unique", "rev-two-unique"}
	for i, summary := range summaries {
		obsID := "obs-" + string(rune('a'+i))
		resp, err := actor.ApplyMutation(ctx, space.ApplyMutationReq{
			SpacePath: "/host", Catalog: snap.Catalog, Principal: admin, Summary: summary,
			Mutation: domain.WriteMutation{Observations: []domain.Observation{{
				ID: obsID, SpacePath: "/host", SourceID: "src-" + obsID,
				SourceKind: domain.SourceDirectRecord, Excerpt: summary, Author: admin,
			}}},
		})
		if err != nil || resp == nil || !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
			t.Fatalf("mutation %d failed: resp=%+v err=%v", i, resp, err)
		}
	}

	var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
	if err := spaceHarness.StateManager("/host").Get(ctx, actorrt.KeyActorEnvelope, &env); err != nil {
		t.Fatalf("read space envelope: %v", err)
	}
	payloads := make(map[string]struct{})
	appendCount := 0
	sawSummary := map[string]bool{}
	for _, entry := range env.Outbox {
		if entry.TargetMethod != "AppendBatch" {
			continue
		}
		appendCount++
		payloads[string(entry.Payload)] = struct{}{}
		var req journal.AppendBatchReq
		if err := json.Unmarshal(entry.Payload, &req); err != nil {
			t.Fatalf("unmarshal space AppendBatch: %v", err)
		}
		for _, ev := range req.Events {
			for _, summary := range summaries {
				if ev.Summary == summary {
					sawSummary[summary] = true
				}
			}
		}
	}
	if appendCount < 2 || len(payloads) != appendCount {
		t.Fatalf("pending revision payloads were rewritten: count=%d distinct=%d", appendCount, len(payloads))
	}
	for _, summary := range summaries {
		if !sawSummary[summary] {
			t.Fatalf("append payloads missing summary %q: %+v", summary, sawSummary)
		}
	}
}

type duplicatingInvoker struct {
	base    relay.ActorInvoker
	enabled atomic.Bool
	mu      sync.Mutex
	pairs   [][2]journal.AppendBatchResp
}

func (d *duplicatingInvoker) InvokeActor(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
	raw, err := d.base.InvokeActor(ctx, actorType, actorID, method, payload)
	if err != nil {
		return raw, err
	}
	if !d.enabled.Load() || actorType != journalActorType || method != "AppendBatch" {
		return raw, nil
	}
	replayed, replayErr := d.base.InvokeActor(ctx, actorType, actorID, method, payload)
	if replayErr != nil {
		return raw, replayErr
	}
	var first, second journal.AppendBatchResp
	if err := json.Unmarshal(raw, &first); err != nil {
		return raw, err
	}
	if err := json.Unmarshal(replayed, &second); err != nil {
		return raw, err
	}
	d.mu.Lock()
	d.pairs = append(d.pairs, [2]journal.AppendBatchResp{first, second})
	d.mu.Unlock()
	return raw, nil
}

func TestMemCluster_DuplicateReplayThroughOutboxAckPath(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cluster, err := NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	t.Cleanup(func() {
		if err := cluster.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	admin := testAdmin()
	create := func(path string) {
		resp, err := cluster.Catalog().ApplyCatalogCommand(ctx, catalog.CatalogCommandReq{
			Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: path, ExplicitMode: autopilot(),
		})
		if err != nil || resp == nil || !resp.Accepted {
			t.Fatalf("create %s failed: resp=%+v err=%v", path, resp, err)
		}
	}
	create("/audit-seed")
	if err := cluster.WaitOutboxDrained(10 * time.Second); err != nil {
		t.Fatalf("drain seed: %v", err)
	}
	before := journalRecordCount(t, ctx, cluster, admin)

	dup := &duplicatingInvoker{base: cluster.invoker}
	nextBus := relay.NewInMemoryBus(dup, relay.BusOptions{DisableWakeWait: true})
	oldBus := cluster.bus
	cluster.bus = nextBus
	cluster.pub.setBus(nextBus)
	if err := oldBus.Close(); err != nil {
		t.Fatalf("close old bus: %v", err)
	}

	dup.enabled.Store(true)
	create("/audit-replay")
	if err := cluster.WaitOutboxDrained(10 * time.Second); err != nil {
		t.Fatalf("drain replay: %v", err)
	}
	after := journalRecordCount(t, ctx, cluster, admin)
	if after != before+1 {
		t.Fatalf("duplicate delivery changed journal count: before=%d after=%d", before, after)
	}
	dup.mu.Lock()
	pairs := append([][2]journal.AppendBatchResp(nil), dup.pairs...)
	dup.mu.Unlock()
	if len(pairs) == 0 {
		t.Fatal("expected duplicate replay through outbox delivery")
	}
	for _, pair := range pairs {
		if !pair[0].Accepted || pair[0].Duplicate {
			t.Fatalf("first delivery not accepted fresh: %+v", pair[0])
		}
		if !pair[1].Accepted || !pair[1].Duplicate {
			t.Fatalf("replayed delivery not flagged duplicate: %+v", pair[1])
		}
		if pair[0].FirstCursor != pair[1].FirstCursor {
			t.Fatalf("duplicate FirstCursor drift: %d != %d", pair[0].FirstCursor, pair[1].FirstCursor)
		}
	}

	var env actorrt.PersistedEnvelope[catalog.CatalogCtrl, catalog.CatalogDomain]
	if err := cluster.catalogHarness.StateManager(globalActorID).Get(ctx, actorrt.KeyActorEnvelope, &env); err != nil {
		t.Fatalf("read catalog envelope: %v", err)
	}
	if len(env.Outbox) != 0 {
		t.Fatalf("ACK did not clear catalog outbox after duplicate replay: %+v", env.Outbox)
	}
}

func journalRecordCount(t *testing.T, ctx context.Context, cluster *MemCluster, admin protocol.CallerPrincipal) int {
	t.Helper()
	snap, err := cluster.Catalog().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil || snap == nil {
		t.Fatalf("catalog snapshot: resp=%+v err=%v", snap, err)
	}
	resp, err := cluster.Journal().PollEvents(ctx, journal.PollEventsReq{
		CatalogSnapshot: snap.Catalog, Subscriber: admin,
		Poll: domain.JournalPollReq{AfterCursor: 0},
	})
	if err != nil || resp == nil {
		t.Fatalf("PollEvents: resp=%+v err=%v", resp, err)
	}
	return len(resp.Result.Records)
}

type stubDaprClient struct {
	daprclient.Client
}

type mutableClientProvider struct {
	mu     sync.Mutex
	client daprclient.Client
}

func (p *mutableClientProvider) Client() daprclient.Client {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.client
}

func (p *mutableClientProvider) set(client daprclient.Client) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.client = client
}

func TestActorHost_CallbackStartupGateRejectsActivationBeforeClientReady(t *testing.T) {
	t.Parallel()
	const token = "startup-gate-token"
	provider := &mutableClientProvider{}
	router := chi.NewRouter()
	router.Use(callbackAuthMiddleware(token))
	router.Use(callbackStartupGate(provider))
	var configHits, healthHits, actorHits atomic.Int32
	router.Get("/dapr/config", func(w http.ResponseWriter, _ *http.Request) {
		configHits.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	router.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		healthHits.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	activate := func(w http.ResponseWriter, _ *http.Request) {
		actorHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}
	router.Put("/actors/{actorType}/{actorId}/method/{methodName}", activate)
	router.Put("/actors/{actorType}/{actorId}/method/remind/{reminderName}", activate)
	router.Put("/actors/{actorType}/{actorId}/method/timer/{timerName}", activate)
	router.Delete("/actors/{actorType}/{actorId}", activate)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	status, _ := callbackRequest(t, http.MethodGet, server.URL+"/dapr/config", "", "")
	if status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated config status=%d, want 401", status)
	}
	if configHits.Load() != 0 {
		t.Fatal("unauthenticated config reached handler")
	}

	status, _ = callbackRequest(t, http.MethodGet, server.URL+"/dapr/config", token, "")
	if status != http.StatusOK || configHits.Load() != 1 {
		t.Fatalf("config while client nil status=%d hits=%d", status, configHits.Load())
	}
	status, _ = callbackRequest(t, http.MethodGet, server.URL+"/healthz", token, "")
	if status != http.StatusOK || healthHits.Load() != 1 {
		t.Fatalf("healthz while client nil status=%d hits=%d", status, healthHits.Load())
	}

	blocked := []struct {
		method string
		path   string
	}{
		{http.MethodPut, "/actors/SpaceActor/abc/method/ApplyMutation"},
		{http.MethodPut, "/actors/SpaceActor/abc/method/remind/space-outbox-ack"},
		{http.MethodPut, "/actors/SpaceActor/abc/method/timer/tick"},
		{http.MethodDelete, "/actors/SpaceActor/abc"},
	}
	for _, req := range blocked {
		status, headers := callbackRequest(t, req.method, server.URL+req.path, token, `{}`)
		if status != http.StatusServiceUnavailable {
			t.Fatalf("%s %s while client nil status=%d, want 503", req.method, req.path, status)
		}
		if headers.Get("Retry-After") != "1" {
			t.Fatalf("%s %s Retry-After=%q, want 1", req.method, req.path, headers.Get("Retry-After"))
		}
	}
	// Repeating the overdue reminder callback must keep returning retryable
	// responses without constructing or caching any actor container.
	status, _ = callbackRequest(t, http.MethodPut, server.URL+blocked[1].path, token, `{}`)
	if status != http.StatusServiceUnavailable || actorHits.Load() != 0 {
		t.Fatalf("repeat reminder while client nil status=%d actorHits=%d", status, actorHits.Load())
	}

	provider.set(&stubDaprClient{})
	status, _ = callbackRequest(t, http.MethodPut, server.URL+blocked[0].path, token, `{}`)
	if status != http.StatusOK || actorHits.Load() != 1 {
		t.Fatalf("method after client ready status=%d actorHits=%d", status, actorHits.Load())
	}
	status, _ = callbackRequest(t, http.MethodPut, server.URL+blocked[1].path, token, `{}`)
	if status != http.StatusOK || actorHits.Load() != 2 {
		t.Fatalf("reminder after client ready status=%d actorHits=%d", status, actorHits.Load())
	}
}

func callbackRequest(t *testing.T, method, url, token, body string) (int, http.Header) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("dapr-api-token", token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp.StatusCode, resp.Header.Clone()
}

func TestActorHost_StopDrainsAdmittedCallbacksBeforeClientClears(t *testing.T) {
	t.Parallel()
	provider := &mutableClientProvider{}
	provider.set(&stubDaprClient{})
	gate := newCallbackAdmission(provider)
	router := chi.NewRouter()
	router.Use(callbackGateMiddleware(gate))
	entered := make(chan struct{})
	releaseHandler := make(chan struct{})
	router.Put("/actors/{actorType}/{actorId}/method/{methodName}", func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-releaseHandler
		w.WriteHeader(http.StatusOK)
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	type callbackResult struct {
		status int
		err    error
	}
	first := make(chan callbackResult, 1)
	go func() {
		req, err := http.NewRequestWithContext(
			context.Background(), http.MethodPut,
			server.URL+"/actors/SpaceActor/abc/method/ApplyMutation", strings.NewReader(`{}`),
		)
		if err != nil {
			first <- callbackResult{err: err}
			return
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			first <- callbackResult{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, resp.Body)
		first <- callbackResult{status: resp.StatusCode}
	}()
	<-entered

	drainDone := make(chan error, 1)
	go func() {
		drainDone <- gate.stopAndDrain(context.Background())
	}()
	select {
	case <-gate.stopping:
	case <-time.After(2 * time.Second):
		t.Fatal("stopAndDrain did not stop admitting callbacks")
	}
	select {
	case err := <-drainDone:
		t.Fatalf("stopAndDrain returned while callback was still active: %v", err)
	default:
	}
	if provider.Client() == nil {
		t.Fatal("managed client was cleared before admitted callback drained")
	}
	status, _ := callbackRequest(t, http.MethodPut, server.URL+"/actors/SpaceActor/abc/method/ApplyMutation", "", `{}`)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("new callback during drain status=%d, want 503", status)
	}

	close(releaseHandler)
	select {
	case result := <-first:
		if result.err != nil || result.status != http.StatusOK {
			t.Fatalf("admitted callback during stop result=%+v, want 200", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("admitted callback did not finish")
	}
	select {
	case err := <-drainDone:
		if err != nil {
			t.Fatalf("stopAndDrain: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stopAndDrain did not finish after admitted callback completed")
	}

	// Only after admitted work drains may teardown clear the state client.
	provider.set(nil)
	status, _ = callbackRequest(t, http.MethodPut, server.URL+"/actors/SpaceActor/abc/method/ApplyMutation", "", `{}`)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("callback after client cleared status=%d, want 503", status)
	}
}

func TestActorHost_ActivationRefusesNilClientStateManager(t *testing.T) {
	t.Parallel()
	provider := &mutableClientProvider{}
	sm := installManagedStateManager(provider, "SpaceActor", "abc")
	if err := sm.Save(context.Background()); !errors.Is(err, errManagedClientUnavailable) {
		t.Fatalf("activation save with nil client error=%v, want errManagedClientUnavailable", err)
	}
	if _, err := sm.Contains(context.Background(), "envelope"); !errors.Is(err, errManagedClientUnavailable) {
		t.Fatalf("contains with nil client error=%v, want errManagedClientUnavailable", err)
	}
	if err := sm.Set(context.Background(), "envelope", "value"); !errors.Is(err, errManagedClientUnavailable) {
		t.Fatalf("set with nil client error=%v, want errManagedClientUnavailable", err)
	}
	provider.set(&stubDaprClient{})
	live := installManagedStateManager(provider, "SpaceActor", "abc")
	if _, ok := live.(unavailableStateManager); ok {
		t.Fatal("state manager stayed unavailable after managed client became ready")
	}
}

func TestActorHost_ActivationDuringStopTimeoutFailsWithoutNilProvider(t *testing.T) {
	t.Parallel()
	provider := &mutableClientProvider{}
	provider.set(&stubDaprClient{})
	gate := newCallbackAdmission(provider)
	router := chi.NewRouter()
	router.Use(callbackGateMiddleware(gate))
	entered := make(chan struct{})
	releaseActivation := make(chan struct{})
	activationErr := make(chan error, 1)
	router.Put("/actors/{actorType}/{actorId}/method/{methodName}", func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-releaseActivation
		sm := installManagedStateManager(provider, "SpaceActor", "abc")
		activationErr <- sm.Save(context.Background())
		w.WriteHeader(http.StatusOK)
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	go func() {
		req, err := http.NewRequestWithContext(
			context.Background(), http.MethodPut,
			server.URL+"/actors/SpaceActor/abc/method/ApplyMutation", strings.NewReader(`{}`),
		)
		if err == nil {
			if resp, doErr := http.DefaultClient.Do(req); doErr == nil {
				_ = resp.Body.Close()
			}
		}
	}()
	<-entered

	expired, cancel := context.WithDeadline(context.Background(), time.Now())
	defer cancel()
	if err := gate.stopAndDrain(expired); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stopAndDrain expired ctx error=%v, want deadline exceeded", err)
	}
	// Manager teardown can clear the client after the drain deadline, while the
	// admitted SDK activation still has not called SetStateManager.
	provider.set(nil)
	close(releaseActivation)
	if err := <-activationErr; !errors.Is(err, errManagedClientUnavailable) {
		t.Fatalf("activation save after client cleared error=%v, want errManagedClientUnavailable", err)
	}
	select {
	case <-gate.idle:
	case <-time.After(2 * time.Second):
		t.Fatal("admitted callback did not release admission after timeout")
	}
}

type stopTimeoutTestService struct {
	common.Service
	firstStop     chan struct{}
	secondEntered chan struct{}
	secondRelease chan struct{}
	calls         atomic.Int32
}

func newStopTimeoutTestService() *stopTimeoutTestService {
	return &stopTimeoutTestService{
		firstStop:     make(chan struct{}),
		secondEntered: make(chan struct{}),
		secondRelease: make(chan struct{}),
	}
}

func (s *stopTimeoutTestService) Stop() error {
	if s.calls.Add(1) == 1 {
		close(s.firstStop)
		return context.DeadlineExceeded
	}
	select {
	case <-s.secondEntered:
	default:
		close(s.secondEntered)
	}
	<-s.secondRelease
	return nil
}

func TestActorHost_StopTimeoutRetainsLeaseUntilDeferredDrainCompletes(t *testing.T) {
	provider := &mutableClientProvider{}
	provider.set(&stubDaprClient{})
	gate := newCallbackAdmission(provider)
	router := chi.NewRouter()
	router.Use(callbackGateMiddleware(gate))
	entered := make(chan struct{})
	releaseHandler := make(chan struct{})
	var releaseOnce sync.Once
	unblockHandler := func() { releaseOnce.Do(func() { close(releaseHandler) }) }
	router.Put("/actors/{actorType}/{actorId}/method/{methodName}", func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-releaseHandler
		w.WriteHeader(http.StatusOK)
	})
	server := httptest.NewServer(router)
	svc := newStopTimeoutTestService()
	var releaseSecondOnce sync.Once
	releaseSecond := func() { releaseSecondOnce.Do(func() { close(svc.secondRelease) }) }
	releaseLease, err := acquireProcessActorHostLease()
	if err != nil {
		t.Fatalf("acquire process lease: %v", err)
	}
	tracker := newActorActivationTracker()
	tracker.track("SpaceActor", "abc")
	t.Cleanup(func() {
		unblockHandler()
		releaseSecond()
		deadline := time.Now().Add(2 * time.Second)
		for {
			nextRelease, leaseErr := acquireProcessActorHostLease()
			if leaseErr == nil {
				nextRelease()
				break
			}
			if time.Now().After(deadline) {
				break
			}
			time.Sleep(time.Millisecond)
		}
		server.Close()
	})
	host := &DaprActorHost{
		service:      svc,
		tracker:      tracker,
		admission:    gate,
		releaseLease: releaseLease,
	}

	resultErr := make(chan error, 1)
	go func() {
		req, reqErr := http.NewRequestWithContext(
			context.Background(), http.MethodPut,
			server.URL+"/actors/SpaceActor/abc/method/ApplyMutation", strings.NewReader(`{}`),
		)
		if reqErr != nil {
			resultErr <- reqErr
			return
		}
		resp, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			resultErr <- doErr
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			resultErr <- fmt.Errorf("callback status=%d, want 200", resp.StatusCode)
			return
		}
		resultErr <- nil
	}()
	<-entered

	expired, cancel := context.WithDeadline(context.Background(), time.Now())
	defer cancel()
	stopErr := host.Stop(expired)
	if !errors.Is(stopErr, context.DeadlineExceeded) {
		t.Fatalf("Stop error=%v, want deadline exceeded", stopErr)
	}
	if !strings.Contains(stopErr.Error(), "drain actor callbacks") ||
		!strings.Contains(stopErr.Error(), "stop callback service") {
		t.Fatalf("Stop error=%q, want drain and service timeout details", stopErr)
	}
	<-svc.firstStop
	if _, err := acquireProcessActorHostLease(); err == nil || !strings.Contains(err.Error(), "single-host lease") {
		t.Fatalf("lease was released while admitted callback remained active: err=%v", err)
	}
	replacementCtx, replacementCancel := context.WithTimeout(context.Background(), time.Second)
	_, replacementErr := StartDaprActorHost(replacementCtx, HostOptions{StateDir: t.TempDir()})
	replacementCancel()
	if replacementErr == nil || !strings.Contains(replacementErr.Error(), "single-host lease") {
		t.Fatalf("replacement StartDaprActorHost error=%v, want single-host lease rejection", replacementErr)
	}
	select {
	case <-svc.secondEntered:
		t.Fatal("deferred service teardown proceeded before admitted callback drained")
	default:
	}

	unblockHandler()
	select {
	case err := <-resultErr:
		if err != nil {
			t.Fatalf("admitted callback result: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("admitted callback did not finish")
	}
	select {
	case <-svc.secondEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("deferred finalizer did not reach callback service teardown")
	}
	if _, err := acquireProcessActorHostLease(); err == nil || !strings.Contains(err.Error(), "single-host lease") {
		t.Fatalf("lease was released before callback service teardown completed: err=%v", err)
	}
	replacementCtx2, replacementCancel2 := context.WithTimeout(context.Background(), time.Second)
	_, replacementErr2 := StartDaprActorHost(replacementCtx2, HostOptions{StateDir: t.TempDir()})
	replacementCancel2()
	if replacementErr2 == nil || !strings.Contains(replacementErr2.Error(), "single-host lease") {
		t.Fatalf("replacement StartDaprActorHost error=%v, want single-host lease rejection during service teardown", replacementErr2)
	}

	releaseSecond()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		nextRelease, leaseErr := acquireProcessActorHostLease()
		if leaseErr == nil {
			nextRelease()
			break
		}
		select {
		case <-deadline.C:
			t.Fatalf("lease was not released after deferred teardown: %v", leaseErr)
		default:
			time.Sleep(time.Millisecond)
		}
	}
	tracker.mu.Lock()
	active := len(tracker.active)
	tracker.mu.Unlock()
	if active != 0 {
		t.Fatalf("tracker still has %d containers after deferred final deactivation", active)
	}
}

func TestActorHost_ProcessHostLeaseRejectsSecondHostAndReleases(t *testing.T) {
	release, err := acquireProcessActorHostLease()
	if err != nil {
		t.Fatalf("acquire first lease: %v", err)
	}
	defer release()

	if _, err := acquireProcessActorHostLease(); err == nil {
		t.Fatal("second lease acquisition succeeded while first host held lease")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err = StartDaprActorHost(ctx, HostOptions{StateDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "single-host lease") {
		t.Fatalf("second concurrent StartDaprActorHost error=%v, want single-host lease rejection", err)
	}
	release()
	nextRelease, err := acquireProcessActorHostLease()
	if err != nil {
		t.Fatalf("lease not released after teardown: %v", err)
	}
	nextRelease()
}
