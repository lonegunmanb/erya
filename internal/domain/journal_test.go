package domain_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func j016Event(spacePath string, seq int) domain.CognitiveEvent {
	return domain.CognitiveEvent{
		Type:      domain.EventBeliefChanged,
		SpacePath: spacePath,
		Actor:     userPrincipal("user:admin"),
		Summary:   fmt.Sprintf("event-%d", seq),
	}
}

func j016EventTypes(events []domain.CognitiveEvent) []domain.EventType {
	out := make([]domain.EventType, len(events))
	for i, ev := range events {
		out[i] = ev.Type
	}
	return out
}

func TestDiffCognitiveEvents_PendingVsCommittedAndRetraction(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	alice := userPrincipal("user:alice")
	agent := gov013Agent(alice.IdentityID, "batch-j016")
	cat = mustCreateSpace(t, cat, admin, "/journal-diff", newModePtr(domain.AgentModeReviewRequired), false)
	state := gov013BaseState(t, "/journal-diff")

	beforeSnap := gov013Snapshot(t, state)
	mut := gov013Write("/journal-diff", "obs-pos", "person:a", "claim-pos", "第一条中文证据", agent)
	queued, queuedRes, err := domain.ApplySpaceMutation(cat, nil, state, agent, "", "待审提取", mut)
	if err != nil {
		t.Fatalf("enqueue review mutation: %v", err)
	}
	if queuedRes.Outcome != domain.OutcomeQueuedForReview || queuedRes.Pending == nil {
		t.Fatalf("unexpected queued result: %+v", queuedRes)
	}
	queuedSnap := gov013Snapshot(t, queued)
	diffQueued := domain.DiffCognitiveEvents("/journal-diff", agent, beforeSnap, queuedSnap, queuedRes)
	if got := j016EventTypes(diffQueued); !slices.Equal(got, []domain.EventType{domain.EventPendingQueued}) {
		t.Fatalf("queued event types = %v, want [queued]", got)
	}
	if diffQueued[0].PendingID != queuedRes.Pending.ID || diffQueued[0].Summary != "待审提取" {
		t.Fatalf("queued event payload = %+v", diffQueued[0])
	}

	approved, approveRes, err := domain.ReviewPendingRevision(cat, nil, queued, alice, queuedRes.Pending.ID, true, "证据链完整")
	if err != nil {
		t.Fatalf("approve pending revision: %v", err)
	}
	if approveRes.Revision == nil || approveRes.Revision.ApprovedBy == nil {
		t.Fatalf("approved revision missing annotation: %+v", approveRes.Revision)
	}
	approvedSnap := gov013Snapshot(t, approved)
	factKey := domain.CanonicalFactKey("flagged", []string{"person:a"})
	if got := domain.QueryFactStatus(approvedSnap, "flagged", "person:a").Status; got != domain.StatusSupported {
		t.Fatalf("approved fact status = %s, want SUPPORTED", got)
	}
	diffApproved := domain.DiffCognitiveEvents("/journal-diff", alice, queuedSnap, approvedSnap, approveRes)
	wantTypes := []domain.EventType{
		domain.EventPendingReviewed,
		domain.EventRevisionCommitted,
		domain.EventBeliefChanged,
	}
	if got := j016EventTypes(diffApproved); !slices.Equal(got, wantTypes) {
		t.Fatalf("approved event types = %v, want %v", got, wantTypes)
	}
	if diffApproved[0].PendingID != queuedRes.Pending.ID {
		t.Fatalf("pending reviewed event pending id = %q", diffApproved[0].PendingID)
	}
	if diffApproved[1].RevID != approveRes.Revision.RevID {
		t.Fatalf("revision committed event rev id = %d, want %d", diffApproved[1].RevID, approveRes.Revision.RevID)
	}
	belief := diffApproved[2]
	if belief.FactKey != factKey || belief.BeforeStatus != domain.StatusUnknown || belief.AfterStatus != domain.StatusSupported {
		t.Fatalf("belief changed event = %+v, want %s UNKNOWN->SUPPORTED", belief, factKey)
	}
	if !slices.Contains(belief.RootObsIDs, "obs-pos") {
		t.Fatalf("belief changed roots = %v, want obs-pos", belief.RootObsIDs)
	}

	negMut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs-neg", SpacePath: "/journal-diff", SourceID: "src-neg",
			SourceKind: domain.SourceFirsthandWitness, Excerpt: "相反证词", Author: admin,
		}},
		Claims: []domain.Claim{{
			ID: "claim-neg", ObsID: "obs-neg", Predicate: "flagged",
			ArgMentionIDs: []string{"person:a"}, Polarity: domain.PolarityNegative, Author: admin,
		}},
	}
	contested, _, err := domain.ApplySpaceMutation(cat, nil, approved, admin, "", "反证入库", negMut)
	if err != nil {
		t.Fatalf("append negative claim: %v", err)
	}
	if got := gov013FactStatus(t, contested, "flagged", "person:a"); got != domain.StatusContested {
		t.Fatalf("contested fact status = %s, want CONTESTED", got)
	}
	contested.Inquiries = map[string]domain.Inquiry{
		"inq-1": {
			ID: "inq-1", Question: "flag 是否成立？", Status: domain.InquiryAnswered,
			AnsweredByObsIDs: []string{"obs-pos"},
		},
	}
	contested.Receipts = map[string]domain.JudgmentReceipt{
		"rcpt-1": {
			ID: "rcpt-1", Summary: "依赖 flag 的收据",
			DependedFactKeys: []string{factKey}, DependedObsIDs: []string{"obs-pos"},
		},
	}
	contestedSnap := gov013Snapshot(t, contested)

	retractMut := domain.WriteMutation{Tombstones: []domain.Tombstone{{
		ID: "tb-obs-pos", TargetKind: domain.TargetObservation, TargetID: "obs-pos",
		Reason: "证人撤回", Author: admin,
	}}}
	retracted, retractRes, err := domain.ApplySpaceMutation(cat, nil, contested, admin, "", "撤回证人", retractMut)
	if err != nil {
		t.Fatalf("retract observation: %v", err)
	}
	if retractRes.Revision == nil || retractRes.Outcome != domain.OutcomeCommitted {
		t.Fatalf("retraction result = %+v", retractRes)
	}
	if !slices.Contains(retractRes.ReopenedInquiries, "inq-1") {
		t.Fatalf("reopened inquiries = %v, want inq-1", retractRes.ReopenedInquiries)
	}
	if !slices.Contains(retractRes.FlaggedReceiptIDs, "rcpt-1") {
		t.Fatalf("flagged receipts = %v, want rcpt-1", retractRes.FlaggedReceiptIDs)
	}
	retractedSnap := gov013Snapshot(t, retracted)
	afterStatus := domain.QueryFactStatus(retractedSnap, "flagged", "person:a").Status
	if afterStatus != domain.StatusRefuted && afterStatus != domain.StatusWithdrawn {
		t.Fatalf("retracted fact status = %s, want REFUTED/WITHDRAWN", afterStatus)
	}
	diffRetract := domain.DiffCognitiveEvents("/journal-diff", admin, contestedSnap, retractedSnap, retractRes)
	wantRetractTypes := []domain.EventType{
		domain.EventRevisionCommitted,
		domain.EventBeliefChanged,
		domain.EventInquiryReopened,
		domain.EventReceiptFlagged,
	}
	if got := j016EventTypes(diffRetract); !slices.Equal(got, wantRetractTypes) {
		t.Fatalf("retraction event types = %v, want %v", got, wantRetractTypes)
	}
	retractBelief := diffRetract[1]
	if retractBelief.FactKey != factKey || retractBelief.BeforeStatus != domain.StatusContested || retractBelief.AfterStatus != afterStatus {
		t.Fatalf("retraction belief event = %+v", retractBelief)
	}
	if diffRetract[2].TargetID != "inq-1" || diffRetract[3].TargetID != "rcpt-1" {
		t.Fatalf("retraction target ids = %q / %q", diffRetract[2].TargetID, diffRetract[3].TargetID)
	}

	rejectMut := gov013Write("/journal-diff", "obs-rej", "person:b", "claim-rej", "待驳回证据", agent)
	rejectedState, rejectRes, err := domain.ApplySpaceMutation(cat, nil, retracted, agent, "", "待驳回", rejectMut)
	if err != nil || rejectRes.Pending == nil {
		t.Fatalf("enqueue reject candidate: res=%+v err=%v", rejectRes, err)
	}
	rejectedState, rejectRes, err = domain.ReviewPendingRevision(cat, nil, rejectedState, alice, rejectRes.Pending.ID, false, "证据不足驳回")
	if err != nil || rejectRes.Outcome != domain.OutcomeRejected {
		t.Fatalf("reject pending: res=%+v err=%v", rejectRes, err)
	}
	diffRejected := domain.DiffCognitiveEvents("/journal-diff", alice, retractedSnap, gov013Snapshot(t, rejectedState), rejectRes)
	if got := j016EventTypes(diffRejected); !slices.Equal(got, []domain.EventType{domain.EventPendingReviewed}) {
		t.Fatalf("rejected event types = %v, want [pending_reviewed]", got)
	}
	if diffRejected[0].PendingID != rejectRes.Pending.ID || diffRejected[0].Summary != "证据不足驳回" {
		t.Fatalf("rejected event = %+v", diffRejected[0])
	}
}

func TestJournal_IdempotentOutboxReplayAndRingEvictionGap(t *testing.T) {
	t.Parallel()
	if _, err := domain.NewJournalState(0, 5); !errors.Is(err, domain.ErrInvalidJournalConfig) {
		t.Fatalf("zero epoch error = %v, want ErrInvalidJournalConfig", err)
	}
	if _, err := domain.NewJournalState(7, 0); !errors.Is(err, domain.ErrInvalidJournalConfig) {
		t.Fatalf("zero capacity error = %v, want ErrInvalidJournalConfig", err)
	}
	journal, err := domain.NewJournalState(7, 5)
	if err != nil {
		t.Fatalf("NewJournalState: %v", err)
	}
	cat := mustBootstrap(t, "user:admin")
	subscriber := userPrincipal("user:admin")

	firstBatch := make([]domain.CognitiveEvent, 5)
	for i := range firstBatch {
		firstBatch[i] = j016Event("/general", i+1)
	}
	journal, firstCursor, duplicate, err := domain.AppendJournalBatch(journal, "msg-1", firstBatch)
	if err != nil || duplicate || firstCursor != 1 {
		t.Fatalf("first append = first %d dup %v err %v", firstCursor, duplicate, err)
	}
	for i := 0; i < 3; i++ {
		replayed, replayCursor, replayDup, replayErr := domain.AppendJournalBatch(journal, "msg-1", firstBatch[:2])
		if replayErr != nil || !replayDup || replayCursor != 1 {
			t.Fatalf("replay %d = cursor %d dup %v err %v", i, replayCursor, replayDup, replayErr)
		}
		if replayed.NextCursor != 6 || len(replayed.Records) != 5 {
			t.Fatalf("replay %d mutated journal: next=%d records=%d", i, replayed.NextCursor, len(replayed.Records))
		}
		journal = replayed
	}

	secondBatch := make([]domain.CognitiveEvent, 3)
	for i := range secondBatch {
		secondBatch[i] = j016Event("/general", i+6)
	}
	journal, secondCursor, duplicate, err := domain.AppendJournalBatch(journal, "msg-2", secondBatch)
	if err != nil || duplicate || secondCursor != 6 {
		t.Fatalf("second append = cursor %d dup %v err %v", secondCursor, duplicate, err)
	}
	if journal.OldestCursor != 4 || len(journal.Records) != 5 || journal.Records[0].Cursor != 4 || journal.Records[4].Cursor != 8 {
		t.Fatalf("ring eviction state = oldest %d records %+v", journal.OldestCursor, journal.Records)
	}

	slow, err := domain.PollJournal(cat, journal, subscriber, domain.JournalPollReq{AfterCursor: 1})
	if err != nil {
		t.Fatalf("slow poll: %v", err)
	}
	if !slow.GapDetected || slow.GapReason != domain.GapCursorEvicted || slow.NextCursor != 3 {
		t.Fatalf("slow poll gap = %+v, want CURSOR_EVICTED next=3", slow)
	}

	fast, err := domain.PollJournal(cat, journal, subscriber, domain.JournalPollReq{AfterCursor: 4})
	if err != nil {
		t.Fatalf("fast poll: %v", err)
	}
	if fast.GapDetected || len(fast.Records) != 4 || fast.Records[0].Cursor != 5 || fast.Records[3].Cursor != 8 {
		t.Fatalf("fast poll = %+v, want cursors 5..8", fast)
	}
	if fast.NextCursor != 8 || fast.HasMore {
		t.Fatalf("fast poll cursor = %d has_more=%v", fast.NextCursor, fast.HasMore)
	}
	caughtUp, err := domain.PollJournal(cat, journal, subscriber, domain.JournalPollReq{AfterCursor: 8})
	if err != nil {
		t.Fatalf("caught-up poll: %v", err)
	}
	if caughtUp.GapDetected || len(caughtUp.Records) != 0 || caughtUp.NextCursor != 8 {
		t.Fatalf("caught-up poll = %+v, want empty next=8", caughtUp)
	}
}

func TestJournal_VaultFenceSilentEventFilteringAndCursorAdvance(t *testing.T) {
	t.Parallel()
	admin := userPrincipal("user:admin")
	alice := userPrincipal("user:alice")
	cat := mustBootstrap(t, admin.IdentityID)
	cat = mustCreateSpace(t, cat, admin, "/internal", nil, false)
	cat = mustGrant(t, cat, admin, "/internal", alice.IdentityID, domain.PermRead|domain.PermWrite)
	cat = mustCreateSpace(t, cat, admin, "/internal/hr", nil, false)
	cat = mustGrant(t, cat, admin, "/internal/hr", admin.IdentityID, domain.PermAll)
	cat = mustSetFence(t, cat, admin, "/internal/hr", true)
	cat = mustGrant(t, cat, admin, "/internal/hr", "user:hr_lead", domain.PermRead|domain.PermWrite)

	journal, err := domain.NewJournalState(3, 100)
	if err != nil {
		t.Fatalf("NewJournalState: %v", err)
	}
	events := []domain.CognitiveEvent{
		j016Event("/internal", 1),
		j016Event("/internal/hr", 2),
		j016Event("/internal", 3),
		j016Event("/internal/hr", 4),
		j016Event("/internal", 5),
	}
	journal, _, _, err = domain.AppendJournalBatch(journal, "msg-fence", events)
	if err != nil {
		t.Fatalf("append fence batch: %v", err)
	}
	resp, err := domain.PollJournal(cat, journal, alice, domain.JournalPollReq{
		SpacePrefix: "/internal",
		Limit:       100,
	})
	if err != nil {
		t.Fatalf("poll alice: %v", err)
	}
	if resp.GapDetected {
		t.Fatalf("unexpected gap: %+v", resp)
	}
	if resp.NextCursor != 5 {
		t.Fatalf("NextCursor = %d, want 5 after skipping fence events", resp.NextCursor)
	}
	if len(resp.Records) != 3 {
		t.Fatalf("alice visible records = %d, want 3", len(resp.Records))
	}
	for _, rec := range resp.Records {
		if rec.Event.SpacePath == "/internal/hr" {
			t.Fatalf("VaultFence event leaked to alice: %+v", rec)
		}
	}
	if resp.Records[0].Cursor != 1 || resp.Records[1].Cursor != 3 || resp.Records[2].Cursor != 5 {
		t.Fatalf("visible cursors = %d,%d,%d, want 1,3,5",
			resp.Records[0].Cursor, resp.Records[1].Cursor, resp.Records[2].Cursor)
	}
}

func TestJournal_OversizedBatchRetainsIdempotencyWhileRecordsRemain(t *testing.T) {
	t.Parallel()
	journal, err := domain.NewJournalState(3, 4)
	if err != nil {
		t.Fatalf("NewJournalState: %v", err)
	}
	events := make([]domain.CognitiveEvent, 16)
	for i := range events {
		events[i] = j016Event("/oversized", i)
	}
	journal, firstCursor, duplicate, err := domain.AppendJournalBatch(journal, "oversized-msg", events)
	if err != nil || duplicate {
		t.Fatalf("first append = cursor %d dup %v err %v", firstCursor, duplicate, err)
	}
	// The batch exceeds 3*MaxCapacity, so the old first-cursor threshold would prune it
	// even though records with this key remain in the ring.
	if firstCursor != 1 || journal.OldestCursor != 13 || len(journal.Records) != 4 {
		t.Fatalf("after oversized append first=%d oldest=%d records=%d", firstCursor, journal.OldestCursor, len(journal.Records))
	}
	if got, exists := journal.SeenMessageFirst["oversized-msg"]; !exists || got != firstCursor {
		t.Fatalf("idempotency key missing after oversized append: seen=%v", journal.SeenMessageFirst)
	}

	replayed, replayCursor, replayDuplicate, replayErr := domain.AppendJournalBatch(journal, "oversized-msg", events[:1])
	if replayErr != nil {
		t.Fatalf("replay: %v", replayErr)
	}
	if !replayDuplicate || replayCursor != firstCursor {
		t.Fatalf("replay = cursor %d dup %v, want cursor %d dup true", replayCursor, replayDuplicate, firstCursor)
	}
	if replayed.NextCursor != journal.NextCursor || len(replayed.Records) != len(journal.Records) {
		t.Fatalf("replay mutated journal: before next=%d len=%d after next=%d len=%d",
			journal.NextCursor, len(journal.Records), replayed.NextCursor, len(replayed.Records))
	}

	nextBatch := make([]domain.CognitiveEvent, 4)
	for i := range nextBatch {
		nextBatch[i] = j016Event("/oversized", i+100)
	}
	evicted, _, _, err := domain.AppendJournalBatch(journal, "next-msg", nextBatch)
	if err != nil {
		t.Fatalf("next append: %v", err)
	}
	if _, exists := evicted.SeenMessageFirst["oversized-msg"]; exists {
		t.Fatalf("idempotency key should prune once no records remain in ring: %v", evicted.SeenMessageFirst)
	}
}

func TestJournal_Adversarial(t *testing.T) {
	t.Parallel()
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, admin.IdentityID)
	cat = mustCreateSpace(t, cat, admin, "/sales", nil, false)
	cat = mustCreateSpace(t, cat, admin, "/sales_archive", nil, false)
	cat = mustCreateSpace(t, cat, admin, "/sales/pudong", nil, false)

	journal, err := domain.NewJournalState(7, 10)
	if err != nil {
		t.Fatalf("NewJournalState: %v", err)
	}
	events := []domain.CognitiveEvent{
		{Type: domain.EventBeliefChanged, SpacePath: "/sales", Actor: admin, RootObsIDs: []string{"obs-1"}},
		{Type: domain.EventBeliefChanged, SpacePath: "/sales/pudong", Actor: admin},
		{Type: domain.EventBeliefChanged, SpacePath: "/sales_archive", Actor: admin},
		{Type: domain.EventInquiryReopened, SpacePath: "/sales", Actor: admin, TargetID: "inq-9"},
	}
	journal, _, _, err = domain.AppendJournalBatch(journal, "adv-1", events)
	if err != nil {
		t.Fatalf("append adversarial batch: %v", err)
	}

	t.Run("epoch_mismatch_fence", func(t *testing.T) {
		t.Parallel()
		resp, pollErr := domain.PollJournal(cat, journal, admin, domain.JournalPollReq{
			ExpectedEpoch: 6, AfterCursor: 0,
		})
		if pollErr != nil {
			t.Fatalf("poll: %v", pollErr)
		}
		if !resp.GapDetected || resp.GapReason != domain.GapEpochMismatch || resp.NextCursor != 4 {
			t.Fatalf("epoch mismatch response = %+v", resp)
		}
	})

	t.Run("cursor_in_future_fence", func(t *testing.T) {
		t.Parallel()
		resp, pollErr := domain.PollJournal(cat, journal, admin, domain.JournalPollReq{AfterCursor: 99})
		if pollErr != nil {
			t.Fatalf("poll: %v", pollErr)
		}
		if !resp.GapDetected || resp.GapReason != domain.GapCursorInFuture || resp.NextCursor != 4 {
			t.Fatalf("future cursor response = %+v", resp)
		}
	})

	t.Run("strict_segment_prefix_and_event_type_filter", func(t *testing.T) {
		t.Parallel()
		resp, pollErr := domain.PollJournal(cat, journal, admin, domain.JournalPollReq{SpacePrefix: "/sales"})
		if pollErr != nil {
			t.Fatalf("poll prefix: %v", pollErr)
		}
		if resp.GapDetected || len(resp.Records) != 3 {
			t.Fatalf("prefix poll = %+v, want 3 records", resp)
		}
		for _, rec := range resp.Records {
			if rec.Event.SpacePath == "/sales_archive" {
				t.Fatalf("sibling directory matched /sales prefix: %+v", rec)
			}
		}
		filtered, pollErr := domain.PollJournal(cat, journal, admin, domain.JournalPollReq{
			SpacePrefix: "/sales",
			EventTypes:  []domain.EventType{domain.EventInquiryReopened},
		})
		if pollErr != nil {
			t.Fatalf("poll filtered: %v", pollErr)
		}
		if len(filtered.Records) != 1 || filtered.Records[0].Cursor != 4 || filtered.NextCursor != 4 {
			t.Fatalf("event type filtered poll = %+v", filtered)
		}
	})

	t.Run("clone_zero_shared_backing_and_zero_value_normalization", func(t *testing.T) {
		t.Parallel()
		var zero domain.JournalState
		normalized := zero.Clone()
		if normalized.JournalEpoch != 1 || normalized.MaxCapacity != domain.DefaultJournalMaxCapacity ||
			normalized.NextCursor != 1 || normalized.OldestCursor != 1 || normalized.SeenMessageFirst == nil {
			t.Fatalf("zero-value normalized clone = %+v", normalized)
		}
		zeroAppended, first, dup, appendErr := domain.AppendJournalBatch(zero, "zero-key", []domain.CognitiveEvent{events[0]})
		if appendErr != nil || dup || first != 1 || zeroAppended.NextCursor != 2 || len(zeroAppended.Records) != 1 {
			t.Fatalf("zero-value append = first %d dup %v err %v state %+v", first, dup, appendErr, zeroAppended)
		}

		cloned := journal.Clone()
		cloned.Records[0].Event.RootObsIDs[0] = "mutated-root"
		cloned.Records[0].Cursor = 999
		cloned.Records[0].Event.SpacePath = "/mutated"
		cloned.SeenMessageFirst["adv-1"] = 999
		cloned.SeenMessageFirst["extra"] = 1
		cloned.Records = append(cloned.Records, cloned.Records[0])
		if journal.Records[0].Event.RootObsIDs[0] != "obs-1" ||
			journal.Records[0].Cursor != 1 ||
			journal.Records[0].Event.SpacePath != "/sales" ||
			journal.SeenMessageFirst["adv-1"] != 1 ||
			len(journal.SeenMessageFirst) != 1 ||
			len(journal.Records) != 4 {
			t.Fatalf("clone shares backing state: original=%+v seen=%v", journal.Records[0], journal.SeenMessageFirst)
		}
	})

	t.Run("invalid_append_and_subscriber_inputs", func(t *testing.T) {
		t.Parallel()
		unchanged, cursor, dup, appendErr := domain.AppendJournalBatch(journal, "   ", events[:1])
		if !errors.Is(appendErr, domain.ErrInvalidJournalConfig) || dup || cursor != 0 || len(unchanged.Records) != 4 {
			t.Fatalf("blank key append = cursor %d dup %v err %v", cursor, dup, appendErr)
		}
		noOp, cursor, dup, appendErr := domain.AppendJournalBatch(journal, "empty-batch", nil)
		if appendErr != nil || dup || cursor != 0 || noOp.NextCursor != journal.NextCursor {
			t.Fatalf("empty batch append = cursor %d dup %v err %v", cursor, dup, appendErr)
		}
		if _, pollErr := domain.PollJournal(cat, journal, protocol.CallerPrincipal{}, domain.JournalPollReq{}); !errors.Is(pollErr, protocol.ErrInvalidPrincipal) {
			t.Fatalf("invalid subscriber error = %v, want ErrInvalidPrincipal", pollErr)
		}
	})
}
