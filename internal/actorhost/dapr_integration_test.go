//go:build integration

package actorhost_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const utf8Excerpt = "《四个号码出现之前》"

func adminPrincipal() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
}

func autoMode() *domain.AgentMode {
	mode := domain.AgentModeAutopilot
	return &mode
}

func TestDaprActorHost_ManagedStateRelayAndRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	defer cancel()

	stateDir := t.TempDir()
	first := startPersistentDaprHost(t, stateDir)
	t.Cleanup(func() { stopDaprHost(t, first) })
	admin := adminPrincipal()

	// The SDK actor runtime/cache is process-global, so a second concurrently
	// active host must be rejected before it can register factories or touch
	// the first host's state.
	secondCtx, secondCancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, secondErr := actorhost.StartDaprActorHost(secondCtx, actorhost.HostOptions{
		AppID: "erya-actorhost-other", StateDir: t.TempDir(), BootstrapAdminUserID: "user:admin",
		DaprdBin: os.Getenv("ERYA_DAPRD_BIN"), SchedulerBin: os.Getenv("ERYA_SCHEDULER_BIN"),
	})
	secondCancel()
	if secondErr == nil || !strings.Contains(secondErr.Error(), "single-host lease") {
		t.Fatalf("concurrent second host was not rejected by single-host lease: %v", secondErr)
	}

	for _, path := range []string{"/persist", "/persist/child"} {
		createReq := catalog.CatalogCommandReq{
			Kind: catalog.CmdCreateSpace, Actor: admin,
			SpacePath: path, ExplicitMode: autoMode(),
		}
		var createResp catalog.CatalogCommandResp
		invokeDaprMethod(t, ctx, first, "SpaceCatalogActor", "global", "ApplyCatalogCommand", createReq, &createResp)
		if !createResp.Accepted {
			t.Fatalf("create %s rejected: %+v", path, createResp)
		}
	}

	// Catalog staged AppendBatch outbox entries must reach EventJournalActor
	// automatically through the host-owned relay (no manual AppendBatch).
	waitForJournal(t, ctx, first, admin, func(records []domain.JournalRecord) bool {
		return hasSpaceRecord(records, "/persist") && hasSpaceRecord(records, "/persist/child")
	})

	var snapshot catalog.GetCatalogResp
	invokeDaprMethod(t, ctx, first, "SpaceCatalogActor", "global", "GetCatalogSnapshot", catalog.GetCatalogReq{}, &snapshot)
	mutResp := applyDaprMutation(t, ctx, first, snapshot.Catalog, admin, "/persist/child")
	if !mutResp.Accepted || mutResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("space mutation rejected: %+v", mutResp)
	}
	waitForJournal(t, ctx, first, admin, func(records []domain.JournalRecord) bool {
		return countSummary(records, "dapr 持久化事件") == 1
	})
	assertDaprObservation(t, ctx, first, "/persist/child", utf8Excerpt)
	stopDaprHost(t, first)

	// Restart in the same process with the same AppID and StateDir: factories
	// must rebind managed clients, and slash actor IDs must map to the same
	// persisted state keys.
	second := startPersistentDaprHost(t, stateDir)
	t.Cleanup(func() { stopDaprHost(t, second) })

	var restarted catalog.GetCatalogResp
	invokeDaprMethod(t, ctx, second, "SpaceCatalogActor", "global", "GetCatalogSnapshot", catalog.GetCatalogReq{}, &restarted)
	if _, ok := restarted.Catalog.Spaces["/persist"]; !ok {
		t.Fatalf("persisted /persist space missing after restart: %+v", restarted.Catalog.Spaces)
	}
	if _, ok := restarted.Catalog.Spaces["/persist/child"]; !ok {
		t.Fatalf("persisted /persist/child space missing after restart: %+v", restarted.Catalog.Spaces)
	}
	assertDaprObservation(t, ctx, second, "/persist/child", utf8Excerpt)

	records := waitForJournal(t, ctx, second, admin, func(records []domain.JournalRecord) bool {
		return countSummary(records, "dapr 持久化事件") == 1
	})
	if !hasSpaceRecord(records, "/persist") || !hasSpaceRecord(records, "/persist/child") {
		t.Fatalf("persisted catalog journal events missing after restart: %+v", records)
	}
	if count := countSummary(records, "dapr 持久化事件"); count != 1 {
		t.Fatalf("relay redelivered revision event after restart: count=%d", count)
	}
}

func startPersistentDaprHost(t *testing.T, stateDir string) *actorhost.DaprActorHost {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	host, err := actorhost.StartDaprActorHost(ctx, actorhost.HostOptions{
		AppID: "erya-actorhost-it", StateDir: stateDir, BootstrapAdminUserID: "user:admin",
		DaprdBin: os.Getenv("ERYA_DAPRD_BIN"), SchedulerBin: os.Getenv("ERYA_SCHEDULER_BIN"),
	})
	if err != nil {
		t.Fatalf("StartDaprActorHost: %v", err)
	}
	return host
}

func stopDaprHost(t *testing.T, host *actorhost.DaprActorHost) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := host.Stop(ctx); err != nil {
		t.Fatalf("StopDaprActorHost: %v", err)
	}
}

func invokeDaprMethod(t *testing.T, ctx context.Context, host *actorhost.DaprActorHost, actorType, actorID, method string, request, response any) {
	t.Helper()
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("marshal %s.%s request: %v", actorType, method, err)
	}
	raw, err := host.Invoker().InvokeActor(ctx, actorType, actorID, method, payload)
	if err != nil {
		t.Fatalf("InvokeActor %s.%s: %v", actorType, method, err)
	}
	if err := json.Unmarshal(raw, response); err != nil {
		t.Fatalf("unmarshal %s.%s response %q: %v", actorType, method, string(raw), err)
	}
}

func applyDaprMutation(t *testing.T, ctx context.Context, host *actorhost.DaprActorHost, cat domain.CatalogState, admin protocol.CallerPrincipal, path string) *space.ApplyMutationResp {
	t.Helper()
	var resp space.ApplyMutationResp
	invokeDaprMethod(t, ctx, host, "SpaceActor", path, "ApplyMutation", space.ApplyMutationReq{
		SpacePath: path, Catalog: cat, Principal: admin, Summary: "dapr 持久化事件",
		Mutation: domain.WriteMutation{Observations: []domain.Observation{{
			ID: "obs-dapr", SpacePath: path, SourceID: "src-dapr",
			SourceKind: domain.SourceDirectRecord, Excerpt: utf8Excerpt, Author: admin,
		}}},
	}, &resp)
	return &resp
}

func assertDaprObservation(t *testing.T, ctx context.Context, host *actorhost.DaprActorHost, path, excerpt string) {
	t.Helper()
	var raw space.QuerySpaceResp
	invokeDaprMethod(t, ctx, host, "SpaceActor", path, "QuerySpace", space.QuerySpaceReq{
		Kind: space.QueryRawState, SpacePath: path,
	}, &raw)
	if raw.State == nil {
		t.Fatalf("QuerySpace %s returned nil state", path)
	}
	obs, ok := raw.State.Ledger.Observations["obs-dapr"]
	if !ok || obs.Excerpt != excerpt {
		t.Fatalf("persisted observation mismatch for %s: %+v", path, raw.State.Ledger.Observations)
	}
}

func waitForJournal(t *testing.T, ctx context.Context, host *actorhost.DaprActorHost, admin protocol.CallerPrincipal, predicate func([]domain.JournalRecord) bool) []domain.JournalRecord {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var last []domain.JournalRecord
	for {
		var snapshot catalog.GetCatalogResp
		invokeDaprMethod(t, ctx, host, "SpaceCatalogActor", "global", "GetCatalogSnapshot", catalog.GetCatalogReq{}, &snapshot)
		var pollResp journal.PollEventsResp
		invokeDaprMethod(t, ctx, host, "EventJournalActor", "global", "PollEvents", journal.PollEventsReq{
			CatalogSnapshot: snapshot.Catalog, Subscriber: admin,
			Poll: domain.JournalPollReq{AfterCursor: 0},
		}, &pollResp)
		last = pollResp.Result.Records
		if predicate(last) {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for journal records: %+v", last)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("journal wait canceled: %v", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func hasSpaceRecord(records []domain.JournalRecord, path string) bool {
	for _, record := range records {
		if record.Event.SpacePath == path {
			return true
		}
	}
	return false
}

func countSummary(records []domain.JournalRecord, summary string) int {
	count := 0
	for _, record := range records {
		if record.Event.Summary == summary {
			count++
		}
	}
	return count
}
