package domain_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/lonegunmanb/erya/internal/actor/journal"
	journaldomain "github.com/lonegunmanb/erya/internal/actor/journal/domain"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/tools/specgen"
)

func journalTestUser(id string) protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: id}
}

func newJournalHarness(maxCapacity int) *actorrt.MemHarness[*journal.EventJournalActor] {
	return actorrt.NewMemHarness(func() *journal.EventJournalActor {
		return journal.NewEventJournalActor(
			actorrt.Config[journal.JournalCtrl, journal.JournalDomain]{},
			&journaldomain.Logic{MaxCapacity: maxCapacity},
		)
	})
}

func journalTestEvent(spacePath, summary string) domain.CognitiveEvent {
	return domain.CognitiveEvent{
		Type:      domain.EventBeliefChanged,
		SpacePath: spacePath,
		Actor:     journalTestUser("user:admin"),
		Summary:   summary,
	}
}

func journalMustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal(%T): %v", v, err)
	}
	return raw
}

func journalMustBootstrap(t *testing.T, adminID string) domain.CatalogState {
	t.Helper()
	cat, err := domain.NewBootstrapCatalogState(adminID)
	if err != nil {
		t.Fatalf("NewBootstrapCatalogState(%q): %v", adminID, err)
	}
	return cat
}

func journalMustCreateSpace(
	t *testing.T,
	cat domain.CatalogState,
	actor protocol.CallerPrincipal,
	path string,
	fence bool,
) domain.CatalogState {
	t.Helper()
	next, err := domain.CreateSpace(cat, actor, path, nil, fence)
	if err != nil {
		t.Fatalf("CreateSpace(%q): %v", path, err)
	}
	return next
}

func journalMustGrant(
	t *testing.T,
	cat domain.CatalogState,
	actor protocol.CallerPrincipal,
	path, subjectID string,
	mask domain.PermissionMask,
) domain.CatalogState {
	t.Helper()
	next, err := domain.GrantPermission(cat, actor, path, subjectID, mask)
	if err != nil {
		t.Fatalf("GrantPermission(%q, %q): %v", path, subjectID, err)
	}
	return next
}

func journalMustSetFence(
	t *testing.T,
	cat domain.CatalogState,
	actor protocol.CallerPrincipal,
	path string,
	enabled bool,
) domain.CatalogState {
	t.Helper()
	next, err := domain.SetVaultFence(cat, actor, path, enabled)
	if err != nil {
		t.Fatalf("SetVaultFence(%q, %v): %v", path, enabled, err)
	}
	return next
}

func journalStoredEnvelope(
	t *testing.T,
	h *actorrt.MemHarness[*journal.EventJournalActor],
) actorrt.PersistedEnvelope[journal.JournalCtrl, journal.JournalDomain] {
	t.Helper()
	var env actorrt.PersistedEnvelope[journal.JournalCtrl, journal.JournalDomain]
	if err := h.StateManager("global").Get(context.Background(), actorrt.KeyActorEnvelope, &env); err != nil {
		t.Fatalf("read persisted journal envelope: %v", err)
	}
	return env
}

func journalSeenIDsHas(ids []string, target string) bool {
	for _, id := range ids {
		if id == target {
			return true
		}
	}
	return false
}

func TestGeneratedGoMatchesSpec(t *testing.T) {
	t.Parallel()
	ir, err := specgen.LoadAndValidate("../../../../contracts/actors/journal/event_journal_spec.go")
	if err != nil {
		t.Fatalf("LoadAndValidate: %v", err)
	}
	files, err := specgen.GenerateGo(ir, specgen.GoGenOptions{})
	if err != nil {
		t.Fatalf("GenerateGo: %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("generated file count = %d, want 2", len(files))
	}
	for name, want := range files {
		got, readErr := os.ReadFile(filepath.Join("..", name))
		if readErr != nil {
			t.Fatalf("read generated %s: %v", name, readErr)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s drifted from specgen output; regenerate via specgen", name)
		}
	}
}

func TestEventJournalActor_AppendIdempotentAndClassifyAckVerdict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	admin := journalTestUser("user:admin")
	cat := journalMustBootstrap(t, admin.IdentityID)
	h := newJournalHarness(4096)
	act := h.GetOrActivate("global")
	req := journal.AppendBatchReq{
		MessageID: "msg-1",
		Events:    []domain.CognitiveEvent{journalTestEvent("/general", "第一条中文证据")},
	}

	first, err := act.AppendBatch(ctx, req)
	if err != nil {
		t.Fatalf("first AppendBatch: %v", err)
	}
	if !first.Accepted || first.Duplicate || first.FirstCursor != 1 || first.JournalEpoch != 1 {
		t.Fatalf("first response = %+v", first)
	}
	firstRaw := journalMustJSON(t, first)
	if bytes.Contains(firstRaw, []byte(`"duplicate"`)) {
		t.Fatalf("first response must omit duplicate, got %s", firstRaw)
	}
	if got := protocol.ClassifyAckVerdict(protocol.BoundarySpaceToJournal, firstRaw, nil); got != protocol.AckAccepted {
		t.Fatalf("first verdict = %s, want AckAccepted", got)
	}

	second, err := act.AppendBatch(ctx, req)
	if err != nil {
		t.Fatalf("duplicate AppendBatch: %v", err)
	}
	if !second.Accepted || !second.Duplicate || second.FirstCursor != 1 || second.JournalEpoch != 1 {
		t.Fatalf("duplicate response = %+v", second)
	}
	secondRaw := journalMustJSON(t, second)
	if !bytes.Contains(secondRaw, []byte(`"duplicate":true`)) ||
		!bytes.Contains(secondRaw, []byte(`"first_cursor":1`)) ||
		!bytes.Contains(secondRaw, []byte(`"journal_epoch":1`)) {
		t.Fatalf("duplicate response JSON shape = %s", secondRaw)
	}
	if got := protocol.ClassifyAckVerdict(protocol.BoundarySpaceToJournal, secondRaw, nil); got != protocol.AckDuplicateNoOp {
		t.Fatalf("duplicate verdict = %s, want AckDuplicateNoOp", got)
	}

	poll, err := act.PollEvents(ctx, journal.PollEventsReq{
		CatalogSnapshot: cat,
		Subscriber:      admin,
		Poll:            domain.JournalPollReq{ExpectedEpoch: 1, AfterCursor: 0, Limit: 100},
	})
	if err != nil {
		t.Fatalf("PollEvents: %v", err)
	}
	if poll.Result.GapDetected || poll.Result.NextCursor != 1 || len(poll.Result.Records) != 1 {
		t.Fatalf("poll result = %+v, want single record at cursor 1", poll.Result)
	}
	if poll.Result.Records[0].Event.Summary != "第一条中文证据" {
		t.Fatalf("record summary = %q", poll.Result.Records[0].Event.Summary)
	}
}

func TestEventJournalActor_RotateEpochTriggersGapAndDeactivateRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	admin := journalTestUser("user:admin")
	cat := journalMustBootstrap(t, admin.IdentityID)
	h := newJournalHarness(4096)
	act := h.GetOrActivate("global")
	req := journal.AppendBatchReq{
		MessageID: "msg-rotate",
		Events:    []domain.CognitiveEvent{journalTestEvent("/general", "纪元轮转前事件")},
	}
	if _, err := act.AppendBatch(ctx, req); err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}

	rot, err := act.RotateEpoch(ctx, journal.RotateEpochReq{Reason: "epoch rotation"})
	if err != nil {
		t.Fatalf("RotateEpoch: %v", err)
	}
	if !rot.Accepted || rot.JournalEpoch != 2 {
		t.Fatalf("RotateEpoch response = %+v, want epoch 2", rot)
	}
	rotRaw := journalMustJSON(t, rot)
	if !bytes.Contains(rotRaw, []byte(`"journal_epoch":2`)) {
		t.Fatalf("RotateEpoch JSON shape = %s", rotRaw)
	}
	if got := protocol.ClassifyAckVerdict(protocol.BoundarySpaceToJournal, rotRaw, nil); got != protocol.AckAccepted {
		t.Fatalf("RotateEpoch verdict = %s, want AckAccepted", got)
	}

	oldEpochPoll, err := act.PollEvents(ctx, journal.PollEventsReq{
		CatalogSnapshot: cat,
		Subscriber:      admin,
		Poll:            domain.JournalPollReq{ExpectedEpoch: 1, AfterCursor: 0, Limit: 100},
	})
	if err != nil {
		t.Fatalf("old epoch PollEvents: %v", err)
	}
	if !oldEpochPoll.Result.GapDetected || oldEpochPoll.Result.GapReason != domain.GapEpochMismatch {
		t.Fatalf("old epoch poll = %+v, want gap EPOCH_MISMATCH", oldEpochPoll.Result)
	}

	h.SimulateDeactivate("global")
	revived := h.GetOrActivate("global")
	replay, err := revived.AppendBatch(ctx, req)
	if err != nil {
		t.Fatalf("replay after restart: %v", err)
	}
	if !replay.Duplicate || replay.FirstCursor != 1 || replay.JournalEpoch != 2 {
		t.Fatalf("replay after restart = %+v, want duplicate cursor 1 epoch 2", replay)
	}
	recoveredPoll, err := revived.PollEvents(ctx, journal.PollEventsReq{
		CatalogSnapshot: cat,
		Subscriber:      admin,
		Poll:            domain.JournalPollReq{ExpectedEpoch: 2, AfterCursor: 0, Limit: 100},
	})
	if err != nil {
		t.Fatalf("recovered PollEvents: %v", err)
	}
	if recoveredPoll.Result.GapDetected || recoveredPoll.Result.NextCursor != 1 || len(recoveredPoll.Result.Records) != 1 {
		t.Fatalf("recovered poll = %+v, want preserved single record", recoveredPoll.Result)
	}
	if recoveredPoll.Result.Records[0].Event.Summary != "纪元轮转前事件" {
		t.Fatalf("recovered summary = %q", recoveredPoll.Result.Records[0].Event.Summary)
	}
}

func TestEventJournalActor_LateReplayAfterDedupeExpiry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newJournalHarness(2)
	act := h.GetOrActivate("global")
	original := journal.AppendBatchReq{
		MessageID: "late-replay",
		Events:    []domain.CognitiveEvent{journalTestEvent("/general", "原始批次")},
	}
	first, err := act.AppendBatch(ctx, original)
	if err != nil {
		t.Fatalf("initial AppendBatch: %v", err)
	}
	if !first.Accepted || first.Duplicate || first.FirstCursor != 1 || first.JournalEpoch != 1 {
		t.Fatalf("initial response = %+v, want committed cursor 1 epoch 1", first)
	}

	unrelatedIDs := []string{"unrelated-1", "unrelated-2", "unrelated-3", "unrelated-4", "unrelated-5", "unrelated-6"}
	for i, id := range unrelatedIDs {
		resp, appendErr := act.AppendBatch(ctx, journal.AppendBatchReq{
			MessageID: id,
			Events:    []domain.CognitiveEvent{journalTestEvent("/general", "独立生产者活动")},
		})
		if appendErr != nil {
			t.Fatalf("append %s: %v", id, appendErr)
		}
		wantCursor := uint64(i + 2)
		if !resp.Accepted || resp.Duplicate || resp.FirstCursor != wantCursor {
			t.Fatalf("append %s = %+v, want committed cursor %d", id, resp, wantCursor)
		}
	}

	afterBatches := journalStoredEnvelope(t, h)
	if afterBatches.Control.Cursor != 7 || len(afterBatches.Control.SeenMsgIDs) != 7 {
		t.Fatalf("control after six unrelated batches = cursor %d seen %v, want cursor 7 and seven ids",
			afterBatches.Control.Cursor, afterBatches.Control.SeenMsgIDs)
	}
	if len(afterBatches.Domain.Records) != 2 {
		t.Fatalf("retained records = %d, want 2", len(afterBatches.Domain.Records))
	}
	if _, retained := afterBatches.Domain.SeenMessageFirst["late-replay"]; retained {
		t.Fatalf("test setup failed: domain dedupe entry for late-replay should have expired")
	}

	rot, err := act.RotateEpoch(ctx, journal.RotateEpochReq{Reason: "rotate before delayed replay"})
	if err != nil || !rot.Accepted || rot.JournalEpoch != 2 {
		t.Fatalf("RotateEpoch = %+v err=%v, want epoch 2", rot, err)
	}
	h.SimulateDeactivate("global")
	preReplay := journalStoredEnvelope(t, h)
	if preReplay.Control.Epoch != 2 || preReplay.Domain.JournalEpoch != 2 {
		t.Fatalf("persisted epochs = control %d domain %d, want both 2",
			preReplay.Control.Epoch, preReplay.Domain.JournalEpoch)
	}

	revived := h.GetOrActivate("global")
	replay, err := revived.AppendBatch(ctx, original)
	if err != nil {
		t.Fatalf("delayed replay after restart: %v", err)
	}
	if !replay.Accepted || !replay.Duplicate || replay.FirstCursor != 0 || replay.JournalEpoch != 2 {
		t.Fatalf("delayed replay response = %+v, want duplicate ack epoch 2", replay)
	}
	replayRaw := journalMustJSON(t, replay)
	if got := protocol.ClassifyAckVerdict(protocol.BoundarySpaceToJournal, replayRaw, nil); got != protocol.AckDuplicateNoOp {
		t.Fatalf("delayed replay verdict = %s, want AckDuplicateNoOp (raw %s)", got, replayRaw)
	}

	afterReplay := journalStoredEnvelope(t, h)
	if afterReplay.Control.Cursor != 7 || len(afterReplay.Control.SeenMsgIDs) != 7 || afterReplay.Control.Epoch != 2 {
		t.Fatalf("control after late replay = cursor %d seen %v epoch %d, want unchanged 7/7/2",
			afterReplay.Control.Cursor, afterReplay.Control.SeenMsgIDs, afterReplay.Control.Epoch)
	}
	if len(afterReplay.Domain.Records) != 2 || afterReplay.Domain.JournalEpoch != 2 {
		t.Fatalf("domain after late replay = records %d epoch %d, want unchanged 2/2",
			len(afterReplay.Domain.Records), afterReplay.Domain.JournalEpoch)
	}
	if afterReplay.Domain.Records[0].Cursor != 6 || afterReplay.Domain.Records[1].Cursor != 7 {
		t.Fatalf("retained cursors after late replay = %d,%d, want 6,7",
			afterReplay.Domain.Records[0].Cursor, afterReplay.Domain.Records[1].Cursor)
	}
	if _, recorded := afterReplay.Domain.SeenMessageFirst["late-replay"]; recorded {
		t.Fatalf("delayed replay must not re-record expired domain dedupe entry")
	}

	poll, err := revived.PollEvents(ctx, journal.PollEventsReq{
		CatalogSnapshot: journalMustBootstrap(t, "user:admin"),
		Subscriber:      journalTestUser("user:admin"),
		Poll:            domain.JournalPollReq{ExpectedEpoch: 2, AfterCursor: 0, Limit: 100},
	})
	if err != nil {
		t.Fatalf("PollEvents after delayed replay: %v", err)
	}
	if poll.Result.GapDetected || len(poll.Result.Records) != 2 || poll.Result.NextCursor != 7 {
		t.Fatalf("poll after delayed replay = %+v, want two retained records ending at 7", poll.Result)
	}
}

func TestEventJournalActor_EmptyBatchRetrySettlesAcrossRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newJournalHarness(2)
	act := h.GetOrActivate("global")
	req := journal.AppendBatchReq{
		MessageID: "empty-batch",
		Events:    []domain.CognitiveEvent{},
	}
	first, err := act.AppendBatch(ctx, req)
	if err != nil {
		t.Fatalf("first empty AppendBatch: %v", err)
	}
	if !first.Accepted || first.Duplicate || first.FirstCursor != 0 || first.JournalEpoch != 1 {
		t.Fatalf("first empty response = %+v, want accepted no-op epoch 1", first)
	}
	firstRaw := journalMustJSON(t, first)
	if bytes.Contains(firstRaw, []byte(`"duplicate"`)) {
		t.Fatalf("empty response must omit duplicate, got %s", firstRaw)
	}
	if got := protocol.ClassifyAckVerdict(protocol.BoundarySpaceToJournal, firstRaw, nil); got != protocol.AckAccepted {
		t.Fatalf("first empty verdict = %s, want AckAccepted", got)
	}

	afterFirst := journalStoredEnvelope(t, h)
	if afterFirst.Control.Cursor != 0 || len(afterFirst.Control.SeenMsgIDs) != 0 {
		t.Fatalf("control after empty batch = cursor %d seen %v, want 0/empty",
			afterFirst.Control.Cursor, afterFirst.Control.SeenMsgIDs)
	}
	if len(afterFirst.Domain.Records) != 0 || len(afterFirst.Domain.SeenMessageFirst) != 0 || afterFirst.Domain.NextCursor != 1 {
		t.Fatalf("domain after empty batch = records %d seen %v next %d, want 0/empty/1",
			len(afterFirst.Domain.Records), afterFirst.Domain.SeenMessageFirst, afterFirst.Domain.NextCursor)
	}

	h.SimulateDeactivate("global")
	revived := h.GetOrActivate("global")
	retry, err := revived.AppendBatch(ctx, req)
	if err != nil {
		t.Fatalf("empty retry after restart: %v", err)
	}
	if !retry.Accepted || retry.Duplicate || retry.FirstCursor != 0 || retry.JournalEpoch != 1 {
		t.Fatalf("empty retry response = %+v, want accepted no-op epoch 1", retry)
	}
	retryRaw := journalMustJSON(t, retry)
	if got := protocol.ClassifyAckVerdict(protocol.BoundarySpaceToJournal, retryRaw, nil); got != protocol.AckAccepted {
		t.Fatalf("empty retry verdict = %s, want AckAccepted (raw %s)", got, retryRaw)
	}

	afterRetry := journalStoredEnvelope(t, h)
	if afterRetry.Control.Cursor != 0 || len(afterRetry.Control.SeenMsgIDs) != 0 ||
		journalSeenIDsHas(afterRetry.Control.SeenMsgIDs, req.MessageID) {
		t.Fatalf("control after empty retry = cursor %d seen %v, want unchanged 0/empty",
			afterRetry.Control.Cursor, afterRetry.Control.SeenMsgIDs)
	}
	if len(afterRetry.Domain.Records) != 0 || len(afterRetry.Domain.SeenMessageFirst) != 0 || afterRetry.Domain.NextCursor != 1 {
		t.Fatalf("domain after empty retry = records %d seen %v next %d, want unchanged 0/empty/1",
			len(afterRetry.Domain.Records), afterRetry.Domain.SeenMessageFirst, afterRetry.Domain.NextCursor)
	}
}

func TestEventJournalActor_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("blank_message_id_rejected_and_state_unchanged", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		admin := journalTestUser("user:admin")
		cat := journalMustBootstrap(t, admin.IdentityID)
		h := newJournalHarness(16)
		act := h.GetOrActivate("global")
		for _, id := range []string{"", "   ", "\t"} {
			_, err := act.AppendBatch(ctx, journal.AppendBatchReq{
				MessageID: id,
				Events:    []domain.CognitiveEvent{journalTestEvent("/general", "bad id")},
			})
			if !errors.Is(err, domain.ErrInvalidJournalConfig) {
				t.Errorf("MessageID %q error = %v, want ErrInvalidJournalConfig", id, err)
			}
		}
		_, err := act.AppendBatch(ctx, journal.AppendBatchReq{
			MessageID: " ",
			Events:    []domain.CognitiveEvent{},
		})
		if !errors.Is(err, domain.ErrInvalidJournalConfig) {
			t.Fatalf("blank MessageID on empty batch error = %v, want ErrInvalidJournalConfig", err)
		}
		poll, err := act.PollEvents(ctx, journal.PollEventsReq{
			CatalogSnapshot: cat,
			Subscriber:      admin,
			Poll:            domain.JournalPollReq{ExpectedEpoch: 1, AfterCursor: 0, Limit: 100},
		})
		if err != nil {
			t.Fatalf("PollEvents after rejected appends: %v", err)
		}
		if poll.Result.GapDetected || len(poll.Result.Records) != 0 {
			t.Fatalf("rejected appends mutated journal: %+v", poll.Result)
		}
	})

	t.Run("distinct_message_ids_with_identical_payload_not_collapsed", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		h := newJournalHarness(16)
		act := h.GetOrActivate("global")
		events := []domain.CognitiveEvent{journalTestEvent("/general", "same payload")}
		for i, id := range []string{"msg-a", "msg-b"} {
			resp, err := act.AppendBatch(ctx, journal.AppendBatchReq{MessageID: id, Events: events})
			if err != nil {
				t.Fatalf("append %s: %v", id, err)
			}
			wantCursor := uint64(i + 1)
			if !resp.Accepted || resp.Duplicate || resp.FirstCursor != wantCursor {
				t.Fatalf("append %s = %+v, want committed cursor %d", id, resp, wantCursor)
			}
		}
	})

	t.Run("vault_fence_events_silently_filtered_for_unauthorized_subscriber", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		admin := journalTestUser("user:admin")
		alice := journalTestUser("user:alice")
		cat := journalMustBootstrap(t, admin.IdentityID)
		cat = journalMustCreateSpace(t, cat, admin, "/internal", false)
		cat = journalMustGrant(t, cat, admin, "/internal", alice.IdentityID, domain.PermRead|domain.PermWrite)
		cat = journalMustCreateSpace(t, cat, admin, "/internal/hr", false)
		cat = journalMustGrant(t, cat, admin, "/internal/hr", admin.IdentityID, domain.PermAll)
		cat = journalMustSetFence(t, cat, admin, "/internal/hr", true)
		cat = journalMustGrant(t, cat, admin, "/internal/hr", "user:hr_lead", domain.PermRead|domain.PermWrite)

		h := newJournalHarness(100)
		act := h.GetOrActivate("global")
		events := []domain.CognitiveEvent{
			journalTestEvent("/internal", "公开一"),
			journalTestEvent("/internal/hr", "绝密一"),
			journalTestEvent("/internal", "公开二"),
			journalTestEvent("/internal/hr", "绝密二"),
			journalTestEvent("/internal", "公开三"),
		}
		app, err := act.AppendBatch(ctx, journal.AppendBatchReq{MessageID: "fence-batch", Events: events})
		if err != nil || !app.Accepted || app.FirstCursor != 1 {
			t.Fatalf("append fence batch = %+v err=%v", app, err)
		}
		poll, err := act.PollEvents(ctx, journal.PollEventsReq{
			CatalogSnapshot: cat,
			Subscriber:      alice,
			Poll:            domain.JournalPollReq{SpacePrefix: "/internal", Limit: 100},
		})
		if err != nil {
			t.Fatalf("PollEvents alice: %v", err)
		}
		if poll.Result.GapDetected || poll.Result.NextCursor != 5 || len(poll.Result.Records) != 3 {
			t.Fatalf("alice poll = %+v, want 3 visible records and cursor 5", poll.Result)
		}
		wantCursors := []uint64{1, 3, 5}
		for i, rec := range poll.Result.Records {
			if rec.Cursor != wantCursors[i] {
				t.Errorf("record %d cursor = %d, want %d", i, rec.Cursor, wantCursors[i])
			}
			if rec.Event.SpacePath == "/internal/hr" {
				t.Fatalf("VaultFence event leaked to alice: %+v", rec)
			}
		}
	})

	t.Run("ring_eviction_beyond_max_capacity_reports_gap_cursor_evicted", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		admin := journalTestUser("user:admin")
		cat := journalMustBootstrap(t, admin.IdentityID)
		h := newJournalHarness(2)
		act := h.GetOrActivate("global")
		events := []domain.CognitiveEvent{
			journalTestEvent("/general", "e1"),
			journalTestEvent("/general", "e2"),
			journalTestEvent("/general", "e3"),
			journalTestEvent("/general", "e4"),
		}
		app, err := act.AppendBatch(ctx, journal.AppendBatchReq{MessageID: "evict-1", Events: events})
		if err != nil || !app.Accepted || app.FirstCursor != 1 {
			t.Fatalf("append eviction batch = %+v err=%v", app, err)
		}
		slow, err := act.PollEvents(ctx, journal.PollEventsReq{
			CatalogSnapshot: cat,
			Subscriber:      admin,
			Poll:            domain.JournalPollReq{ExpectedEpoch: 1, AfterCursor: 1, Limit: 100},
		})
		if err != nil {
			t.Fatalf("slow PollEvents: %v", err)
		}
		if !slow.Result.GapDetected || slow.Result.GapReason != domain.GapCursorEvicted || slow.Result.NextCursor != 2 {
			t.Fatalf("slow poll = %+v, want CURSOR_EVICTED next cursor 2", slow.Result)
		}
		fast, err := act.PollEvents(ctx, journal.PollEventsReq{
			CatalogSnapshot: cat,
			Subscriber:      admin,
			Poll:            domain.JournalPollReq{ExpectedEpoch: 1, AfterCursor: 2, Limit: 100},
		})
		if err != nil {
			t.Fatalf("fast PollEvents: %v", err)
		}
		if fast.Result.GapDetected || fast.Result.NextCursor != 4 || len(fast.Result.Records) != 2 {
			t.Fatalf("fast poll = %+v, want cursors 3..4", fast.Result)
		}
		if fast.Result.Records[0].Cursor != 3 || fast.Result.Records[1].Cursor != 4 {
			t.Fatalf("fast poll cursors = %d,%d, want 3,4",
				fast.Result.Records[0].Cursor, fast.Result.Records[1].Cursor)
		}
	})

	t.Run("multi_prefix_poll_flows_through_actor_with_bounds", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		admin := journalTestUser("user:admin")
		cat := journalMustBootstrap(t, admin.IdentityID)
		h := newJournalHarness(32)
		act := h.GetOrActivate("global")
		_, err := act.AppendBatch(ctx, journal.AppendBatchReq{
			MessageID: "multi-prefix-actor",
			Events: []domain.CognitiveEvent{
				journalTestEvent("/sales", "sales-1"),
				journalTestEvent("/support", "support-1"),
				journalTestEvent("/other", "other-1"),
			},
		})
		if err != nil {
			t.Fatalf("AppendBatch: %v", err)
		}
		poll, err := act.PollEvents(ctx, journal.PollEventsReq{
			CatalogSnapshot: cat,
			Subscriber:      admin,
			Poll: domain.JournalPollReq{
				SpacePrefixes: []string{"/sales", "/support", "/sales"},
				Limit:         100,
			},
		})
		if err != nil {
			t.Fatalf("PollEvents multi-prefix: %v", err)
		}
		if poll.Result.GapDetected || len(poll.Result.Records) != 2 || poll.Result.NextCursor != 3 {
			t.Fatalf("multi-prefix actor poll = %+v, want 2 records next=3", poll.Result)
		}
		if poll.Result.Records[0].Event.SpacePath != "/sales" ||
			poll.Result.Records[1].Event.SpacePath != "/support" {
			t.Fatalf("multi-prefix actor records = %+v", poll.Result.Records)
		}

		tooMany := make([]string, 65)
		for i := range tooMany {
			tooMany[i] = fmt.Sprintf("/p%02d", i)
		}
		_, err = act.PollEvents(ctx, journal.PollEventsReq{
			CatalogSnapshot: cat,
			Subscriber:      admin,
			Poll:            domain.JournalPollReq{SpacePrefixes: tooMany},
		})
		if !errors.Is(err, domain.ErrInvalidJournalConfig) {
			t.Fatalf("65 prefixes actor error = %v, want ErrInvalidJournalConfig", err)
		}
	})
}
