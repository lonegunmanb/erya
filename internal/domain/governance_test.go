package domain_test

import (
	"errors"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func gov013BaseCatalog(t *testing.T) (domain.CatalogState, protocol.CallerPrincipal) {
	t.Helper()
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, admin.IdentityID)
	cat = mustGrant(t, cat, admin, "/", "user:alice", domain.PermAll)
	cat = mustSetCeiling(t, cat, admin, domain.AgentCeiling{
		AgentID:         "agent:extractor",
		MaxPerm:         domain.PermRead | domain.PermWrite,
		AllowedPrefixes: []string{"/"},
	})
	return cat, admin
}

func gov013BaseState(t *testing.T, spacePath string) domain.SpaceState {
	t.Helper()
	st, err := domain.NewSpaceState(spacePath)
	if err != nil {
		t.Fatalf("NewSpaceState(%q): %v", spacePath, err)
	}
	st.Ontology = mustRegisterTerm(t, nil, st.Ontology, domain.TermDef{
		Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive,
		OriginSpace: spacePath, Version: 1,
	})
	st.Ontology = mustRegisterTerm(t, nil, st.Ontology, domain.TermDef{
		Name:        "flagged",
		Kind:        domain.TermPredicate,
		Roles:       []domain.RoleDef{{Name: "who", EntityKind: "person"}},
		Lifecycle:   domain.LifecycleActive,
		OriginSpace: spacePath,
		Version:     1,
	})
	return st
}

func gov013Agent(onBehalfOf, batchID string) protocol.CallerPrincipal {
	principal := agentPrincipal("agent:extractor", onBehalfOf)
	principal.BatchID = batchID
	return principal
}

func gov013Write(
	spacePath string,
	obsID string,
	mentionID string,
	claimID string,
	excerpt string,
	author protocol.CallerPrincipal,
) domain.WriteMutation {
	return domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: obsID, SpacePath: spacePath, SourceID: "src-" + obsID,
			SourceKind: domain.SourceDirectRecord, Excerpt: excerpt, Author: author,
		}},
		Mentions: []domain.ScopedMention{{
			ID: mentionID, ObsID: obsID, EntityKind: "person", SurfaceText: "实体 " + mentionID,
		}},
		Claims: []domain.Claim{{
			ID: claimID, ObsID: obsID, Predicate: "flagged",
			ArgMentionIDs: []string{mentionID}, Polarity: domain.PolarityPositive, Author: author,
		}},
	}
}

func gov013Snapshot(t *testing.T, state domain.SpaceState) domain.EvalSnapshot {
	t.Helper()
	onto := domain.ResolveEffectiveOntology(nil, state.Ontology, nil, "")
	snap, err := domain.EvaluateSpace(onto, domain.EffectiveBaselineFacts(state), state.Ledger, domain.EvalOptions{})
	if err != nil {
		t.Fatalf("EvaluateSpace: %v", err)
	}
	return snap
}

func gov013FactStatus(t *testing.T, state domain.SpaceState, predicate, arg string) domain.EpistemicStatus {
	t.Helper()
	snap := gov013Snapshot(t, state)
	return domain.QueryFactStatus(snap, predicate, arg).Status
}

func gov013FindChange(changes []domain.FactStatusDiff, factKey string) (domain.FactStatusDiff, bool) {
	for _, change := range changes {
		if change.FactKey == factKey {
			return change, true
		}
	}
	return domain.FactStatusDiff{}, false
}

func TestGovernance_ThreeGearAgentModesAndHumanAnnotation(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	alice := userPrincipal("user:alice")
	agent := gov013Agent(alice.IdentityID, "")
	cat = mustCreateSpace(t, cat, admin, "/ops-ro", newModePtr(domain.AgentModeReadOnly), false)
	cat = mustCreateSpace(t, cat, admin, "/ops-review", newModePtr(domain.AgentModeReviewRequired), false)
	roState := gov013BaseState(t, "/ops-ro")
	reviewState := gov013BaseState(t, "/ops-review")

	roMut := gov013Write("/ops-ro", "obs-ro", "person:ro", "claim-ro", "只读空间尝试写入", agent)
	_, _, err := domain.ApplySpaceMutation(cat, nil, roState, agent, "", "只读拒绝", roMut)
	if !errors.Is(err, domain.ErrAgentModeReadOnly) {
		t.Fatalf("READ_ONLY agent write error = %v, want ErrAgentModeReadOnly", err)
	}

	firstMut := gov013Write("/ops-review", "obs-r1", "person:r1", "claim-r1", "中文证据：证词一", agent)
	queued, queuedRes, err := domain.ApplySpaceMutation(cat, nil, reviewState, agent, "", "待审提取", firstMut)
	if err != nil {
		t.Fatalf("REVIEW_REQUIRED submit error: %v", err)
	}
	if queuedRes.Outcome != domain.OutcomeQueuedForReview || queuedRes.Pending == nil {
		t.Fatalf("unexpected queued result: %+v", queuedRes)
	}
	if queuedRes.Pending.ID != "pend-1" || queuedRes.Pending.Status != domain.PendingQueued {
		t.Fatalf("unexpected pending revision: %+v", queuedRes.Pending)
	}
	if len(queued.PendingQueue) != 1 || len(queued.Ledger.Claims) != 0 || len(queued.Ledger.Observations) != 0 {
		t.Fatalf("queued mutation leaked into ledger: %+v", queued)
	}
	if got := gov013FactStatus(t, queued, "flagged", "person:r1"); got != domain.StatusUnknown {
		t.Fatalf("fact before approval = %s, want UNKNOWN", got)
	}

	_, _, err = domain.ReviewPendingRevision(cat, nil, queued, alice, "pend-1", true, "   ")
	if !errors.Is(err, domain.ErrReviewCommentEmpty) {
		t.Fatalf("blank annotation error = %v, want ErrReviewCommentEmpty", err)
	}

	approved, approveRes, err := domain.ReviewPendingRevision(cat, nil, queued, alice, "pend-1", true, "证据链完整，批准入库")
	if err != nil {
		t.Fatalf("approve error: %v", err)
	}
	if approveRes.Outcome != domain.OutcomeCommitted || approveRes.Revision == nil || approveRes.Pending == nil {
		t.Fatalf("unexpected approve result: %+v", approveRes)
	}
	if approveRes.Revision.ApprovedBy == nil || approveRes.Revision.ApprovedBy.Comment != "证据链完整，批准入库" {
		t.Fatalf("approved annotation missing: %+v", approveRes.Revision.ApprovedBy)
	}
	if !approveRes.Revision.IsBot || approveRes.Revision.Author.IdentityID != agent.IdentityID {
		t.Fatalf("approved revision lost bot authorship: %+v", approveRes.Revision)
	}
	if approveRes.Pending.Status != domain.PendingApproved || approveRes.Pending.Annotation == nil {
		t.Fatalf("pending not marked approved: %+v", approveRes.Pending)
	}
	if got := gov013FactStatus(t, approved, "flagged", "person:r1"); got != domain.StatusSupported {
		t.Fatalf("fact after approval = %s, want SUPPORTED", got)
	}
	if approved.Ledger.Observations["obs-r1"].Excerpt != "中文证据：证词一" {
		t.Fatalf("UTF-8 excerpt mutated: %q", approved.Ledger.Observations["obs-r1"].Excerpt)
	}

	_, _, err = domain.ReviewPendingRevision(cat, nil, approved, alice, "pend-1", true, "重复批准")
	if !errors.Is(err, domain.ErrPendingNotFound) {
		t.Fatalf("duplicate approval error = %v, want ErrPendingNotFound", err)
	}

	secondMut := gov013Write("/ops-review", "obs-r2", "person:r2", "claim-r2", "第二条证词", agent)
	pendingSecond, secondRes, err := domain.ApplySpaceMutation(cat, nil, approved, agent, "", "第二条待审", secondMut)
	if err != nil {
		t.Fatalf("second submit error: %v", err)
	}
	if secondRes.Pending == nil || secondRes.Pending.ID != "pend-2" {
		t.Fatalf("second pending ID = %+v", secondRes.Pending)
	}
	rejected, rejectRes, err := domain.ReviewPendingRevision(cat, nil, pendingSecond, alice, "pend-2", false, "证据不足，驳回")
	if err != nil {
		t.Fatalf("reject error: %v", err)
	}
	if rejectRes.Outcome != domain.OutcomeRejected || rejectRes.Pending == nil || rejectRes.Pending.Status != domain.PendingRejected {
		t.Fatalf("unexpected reject result: %+v", rejectRes)
	}
	if rejectRes.Pending.Annotation == nil || rejectRes.Pending.Annotation.Comment != "证据不足，驳回" {
		t.Fatalf("rejection annotation missing: %+v", rejectRes.Pending.Annotation)
	}
	if len(rejected.Ledger.Claims) != 1 {
		t.Fatalf("rejected mutation reached ledger: %d claims", len(rejected.Ledger.Claims))
	}
	foundRejected := false
	for _, pending := range rejected.PendingQueue {
		if pending.ID == "pend-2" && pending.Status == domain.PendingRejected &&
			pending.Annotation != nil && pending.Annotation.Comment == "证据不足，驳回" {
			foundRejected = true
		}
	}
	if !foundRejected {
		t.Fatalf("rejected pending annotation was not retained: %+v", rejected.PendingQueue)
	}
	if got := gov013FactStatus(t, rejected, "flagged", "person:r2"); got != domain.StatusUnknown {
		t.Fatalf("rejected fact status = %s, want UNKNOWN", got)
	}
}

func TestGovernance_CrossDirectoryTwoGateRule(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	alice := userPrincipal("user:alice")
	agent := gov013Agent(alice.IdentityID, "")
	cat = mustCreateSpace(t, cat, admin, "/portal", newModePtr(domain.AgentModeReadOnly), false)
	cat = mustCreateSpace(t, cat, admin, "/portal-review", newModePtr(domain.AgentModeReviewRequired), false)
	cat = mustCreateSpace(t, cat, admin, "/host", newModePtr(domain.AgentModeAutopilot), false)
	cat = mustCreateSpace(t, cat, admin, "/host-ro", newModePtr(domain.AgentModeReadOnly), false)

	hostState := gov013BaseState(t, "/host")
	entryMut := gov013Write("/host", "obs-entry", "person:entry", "claim-entry", "经只读入口写入", agent)
	afterEntry, _, err := domain.ApplySpaceMutation(cat, nil, hostState, agent, "/portal", "只读入口阻断", entryMut)
	if !errors.Is(err, domain.ErrAgentModeReadOnly) {
		t.Fatalf("READ_ONLY entry gate error = %v, want ErrAgentModeReadOnly", err)
	}
	if len(afterEntry.Ledger.Claims) != 0 || len(afterEntry.Revisions) != 0 {
		t.Fatalf("entry-gate rejection mutated state: %+v", afterEntry)
	}

	hostROState := gov013BaseState(t, "/host-ro")
	hostGateMut := gov013Write("/host-ro", "obs-host-ro", "person:host-ro", "claim-host-ro", "经自动入口写入只读宿主", agent)
	_, _, err = domain.ApplySpaceMutation(cat, nil, hostROState, agent, "/host", "只读宿主阻断", hostGateMut)
	if !errors.Is(err, domain.ErrAgentModeReadOnly) {
		t.Fatalf("READ_ONLY host gate error = %v, want ErrAgentModeReadOnly", err)
	}

	crossMut := gov013Write("/host", "obs-cross", "person:cross", "claim-cross", "跨目录批准后自动放行", agent)
	committed, res, err := domain.ApplySpaceMutation(cat, nil, hostState, agent, "/portal-review", "宿主自动放行", crossMut)
	if err != nil {
		t.Fatalf("two-gate autopilot write error: %v", err)
	}
	if res.Outcome != domain.OutcomeCommitted || res.Revision == nil || res.Pending != nil {
		t.Fatalf("REVIEW_REQUIRED via + AUTOPILOT host should commit directly: %+v", res)
	}
	if res.Revision.ViaSymlink != "/portal-review" {
		t.Fatalf("revision via_symlink = %q, want /portal-review", res.Revision.ViaSymlink)
	}
	if len(committed.PendingQueue) != 0 {
		t.Fatalf("autopilot host unexpectedly queued pending: %+v", committed.PendingQueue)
	}
	if got := gov013FactStatus(t, committed, "flagged", "person:cross"); got != domain.StatusSupported {
		t.Fatalf("cross-directory fact = %s, want SUPPORTED", got)
	}
}

func TestGovernance_RevisionDiffAndBotBatchRollback(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	alice := userPrincipal("user:alice")
	agent := gov013Agent(alice.IdentityID, "batch-bad-99")
	cat = mustCreateSpace(t, cat, admin, "/ops", newModePtr(domain.AgentModeAutopilot), false)
	state := gov013BaseState(t, "/ops")

	seedMut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "seed-obs", SpacePath: "/ops", SourceID: "seed-src",
			SourceKind: domain.SourceDirectRecord, Excerpt: "共享种子观测", Author: admin,
		}},
		Mentions: []domain.ScopedMention{
			{ID: "person:a", ObsID: "seed-obs", EntityKind: "person", SurfaceText: "甲"},
			{ID: "person:b", ObsID: "seed-obs", EntityKind: "person", SurfaceText: "乙"},
			{ID: "person:c", ObsID: "seed-obs", EntityKind: "person", SurfaceText: "丙"},
			{ID: "person:d", ObsID: "seed-obs", EntityKind: "person", SurfaceText: "丁"},
		},
	}
	state, _, err := domain.ApplySpaceMutation(cat, nil, state, admin, "", "种子观测", seedMut)
	if err != nil {
		t.Fatalf("seed mutation error: %v", err)
	}

	botMut := domain.WriteMutation{Claims: []domain.Claim{
		{ID: "bot-claim-1", ObsID: "seed-obs", Predicate: "flagged", ArgMentionIDs: []string{"person:a"}, Polarity: domain.PolarityPositive, Author: agent},
		{ID: "bot-claim-2", ObsID: "seed-obs", Predicate: "flagged", ArgMentionIDs: []string{"person:b"}, Polarity: domain.PolarityPositive, Author: agent},
		{ID: "bot-claim-3", ObsID: "seed-obs", Predicate: "flagged", ArgMentionIDs: []string{"person:c"}, Polarity: domain.PolarityPositive, Author: agent},
	}}
	state, botRes, err := domain.ApplySpaceMutation(cat, nil, state, agent, "", "故障批次误写", botMut)
	if err != nil {
		t.Fatalf("bot autopilot mutation error: %v", err)
	}
	if botRes.Outcome != domain.OutcomeCommitted || botRes.Revision == nil || !botRes.Revision.IsBot ||
		botRes.Revision.BatchID != "batch-bad-99" {
		t.Fatalf("unexpected bot revision: %+v", botRes.Revision)
	}
	botRev := *botRes.Revision
	if len(botRev.AddedClaimIDs) != 3 {
		t.Fatalf("bot revision added claims = %v, want 3", botRev.AddedClaimIDs)
	}

	cat = mustSetMode(t, cat, admin, "/ops", newModePtr(domain.AgentModeReviewRequired))
	approvedMut := domain.WriteMutation{Claims: []domain.Claim{{
		ID: "human-approved-claim", ObsID: "seed-obs", Predicate: "flagged",
		ArgMentionIDs: []string{"person:d"}, Polarity: domain.PolarityPositive, Author: agent,
	}}}
	state, queuedRes, err := domain.ApplySpaceMutation(cat, nil, state, agent, "", "人工复核保留", approvedMut)
	if err != nil {
		t.Fatalf("agent submit for review error: %v", err)
	}
	if queuedRes.Outcome != domain.OutcomeQueuedForReview || queuedRes.Pending == nil {
		t.Fatalf("expected pending review, got %+v", queuedRes)
	}
	state, approvedRes, err := domain.ReviewPendingRevision(cat, nil, state, alice, queuedRes.Pending.ID, true, "人工复核通过，保留该条")
	if err != nil {
		t.Fatalf("human approval error: %v", err)
	}
	if approvedRes.Revision == nil || approvedRes.Revision.ApprovedBy == nil || !approvedRes.Revision.IsBot {
		t.Fatalf("unexpected approved bot revision: %+v", approvedRes.Revision)
	}
	approvedRev := *approvedRes.Revision
	factKeyA := domain.CanonicalFactKey("flagged", []string{"person:a"})
	factKeyD := domain.CanonicalFactKey("flagged", []string{"person:d"})
	if got := gov013FactStatus(t, state, "flagged", "person:d"); got != domain.StatusSupported {
		t.Fatalf("human-approved claim fact = %s, want SUPPORTED", got)
	}
	state.Receipts = map[string]domain.JudgmentReceipt{
		"rcpt-1": {
			ID: "rcpt-1", Summary: "依赖故障批次声明的收据",
			DependedFactKeys: []string{factKeyA}, DependedObsIDs: []string{"seed-obs"},
		},
	}

	rolled, rollbackRes, err := domain.RollbackAgentBatch(cat, nil, state, admin, domain.BotRollbackReq{
		AgentIdentity: agent.IdentityID,
		BatchID:       "batch-bad-99",
		Reason:        "批量回退故障 Agent 批次",
	})
	if err != nil {
		t.Fatalf("RollbackAgentBatch error: %v", err)
	}
	if rollbackRes.RollbackRevision == nil || rollbackRes.RollbackRevision.IsBot {
		t.Fatalf("unexpected rollback audit revision: %+v", rollbackRes.RollbackRevision)
	}
	if rollbackRes.TombstoneCount != 3 {
		t.Fatalf("tombstone count = %d, want 3", rollbackRes.TombstoneCount)
	}
	if len(rollbackRes.RolledBackRevIDs) != 1 || rollbackRes.RolledBackRevIDs[0] != botRev.RevID {
		t.Fatalf("rolled back rev IDs = %v, want [%d]", rollbackRes.RolledBackRevIDs, botRev.RevID)
	}
	if len(rollbackRes.SkippedApprovedIDs) != 1 || rollbackRes.SkippedApprovedIDs[0] != approvedRev.RevID {
		t.Fatalf("skipped approved IDs = %v, want [%d]", rollbackRes.SkippedApprovedIDs, approvedRev.RevID)
	}
	if len(rollbackRes.FlaggedReceiptIDs) == 0 || rollbackRes.FlaggedReceiptIDs[0] != "rcpt-1" {
		t.Fatalf("flagged receipts = %v, want rcpt-1", rollbackRes.FlaggedReceiptIDs)
	}
	receipt := rolled.Receipts["rcpt-1"]
	if !receipt.NeedsReview || receipt.ReviewReason == "" {
		t.Fatalf("receipt not flagged for review: %+v", receipt)
	}
	for _, person := range []string{"person:a", "person:b", "person:c"} {
		status := gov013FactStatus(t, rolled, "flagged", person)
		if status != domain.StatusWithdrawn && status != domain.StatusUnknown {
			t.Fatalf("rolled back fact %s = %s, want WITHDRAWN/UNKNOWN", person, status)
		}
	}
	if got := gov013FactStatus(t, rolled, "flagged", "person:d"); got != domain.StatusSupported {
		t.Fatalf("human-approved fact after rollback = %s, want SUPPORTED", got)
	}

	diffBot, err := domain.DiffSpaceRevisions(nil, rolled, 0, botRev.RevID)
	if err != nil {
		t.Fatalf("DiffSpaceRevisions(0, bot): %v", err)
	}
	changeA, ok := gov013FindChange(diffBot.Changes, factKeyA)
	if !ok || changeA.BeforeStatus != domain.StatusUnknown || changeA.AfterStatus != domain.StatusSupported {
		t.Fatalf("diff 0->bot change = %+v (ok=%v)", changeA, ok)
	}
	if len(changeA.AddedRoots) != 1 || changeA.AddedRoots[0] != "seed-obs" {
		t.Fatalf("diff 0->bot added roots = %v, want [seed-obs]", changeA.AddedRoots)
	}

	diffRollback, err := domain.DiffSpaceRevisions(nil, rolled, approvedRev.RevID, rollbackRes.RollbackRevision.RevID)
	if err != nil {
		t.Fatalf("DiffSpaceRevisions(approved, rollback): %v", err)
	}
	for i := 1; i < len(diffRollback.Changes); i++ {
		if diffRollback.Changes[i-1].FactKey > diffRollback.Changes[i].FactKey {
			t.Fatalf("diff changes not sorted by fact key: %+v", diffRollback.Changes)
		}
	}
	changeA, ok = gov013FindChange(diffRollback.Changes, factKeyA)
	if !ok || changeA.BeforeStatus != domain.StatusSupported || changeA.AfterStatus != domain.StatusWithdrawn {
		t.Fatalf("diff approved->rollback change = %+v (ok=%v)", changeA, ok)
	}
	if _, ok := gov013FindChange(diffRollback.Changes, factKeyD); ok {
		t.Fatalf("human-approved fact unexpectedly changed in rollback diff: %+v", diffRollback.Changes)
	}

	if _, err := domain.DiffSpaceRevisions(nil, rolled, 9999, botRev.RevID); !errors.Is(err, domain.ErrRevisionNotFound) {
		t.Fatalf("missing from revision error = %v, want ErrRevisionNotFound", err)
	}
	if _, err := domain.DiffSpaceRevisions(nil, rolled, 0, 9999); !errors.Is(err, domain.ErrRevisionNotFound) {
		t.Fatalf("missing to revision error = %v, want ErrRevisionNotFound", err)
	}

	revCount := len(rolled.Revisions)
	again, secondRes, err := domain.RollbackAgentBatch(cat, nil, rolled, admin, domain.BotRollbackReq{
		AgentIdentity: agent.IdentityID,
		BatchID:       "batch-bad-99",
		Reason:        "幂等重复回退",
	})
	if err != nil {
		t.Fatalf("idempotent rollback error: %v", err)
	}
	if secondRes.TombstoneCount != 0 || secondRes.RollbackRevision != nil {
		t.Fatalf("idempotent rollback created tombstones/revision: %+v", secondRes)
	}
	if len(again.Revisions) != revCount {
		t.Fatalf("idempotent rollback changed revision count: %d -> %d", revCount, len(again.Revisions))
	}
}

func TestGovernance_Adversarial(t *testing.T) {
	t.Parallel()
	t.Run("human_only_governance_and_duplicate_pending", func(t *testing.T) {
		t.Parallel()
		cat, admin := gov013BaseCatalog(t)
		alice := userPrincipal("user:alice")
		agent := gov013Agent(alice.IdentityID, "batch-human-only")
		cat = mustCreateSpace(t, cat, admin, "/ops-rev", newModePtr(domain.AgentModeReviewRequired), false)
		state := gov013BaseState(t, "/ops-rev")
		state, queuedRes, err := domain.ApplySpaceMutation(
			cat, nil, state, agent, "", "待审",
			gov013Write("/ops-rev", "obs-h", "person:h", "claim-h", "人工专属治理", agent),
		)
		if err != nil || queuedRes.Pending == nil {
			t.Fatalf("submit pending: res=%+v err=%v", queuedRes, err)
		}
		_, _, err = domain.ReviewPendingRevision(cat, nil, state, agent, queuedRes.Pending.ID, true, "agent 越权批准")
		if !errors.Is(err, domain.ErrGovernanceHumanOnly) {
			t.Fatalf("agent review error = %v, want ErrGovernanceHumanOnly", err)
		}
		_, _, err = domain.RollbackAgentBatch(cat, nil, state, agent, domain.BotRollbackReq{
			AgentIdentity: agent.IdentityID, BatchID: "batch-human-only", Reason: "agent 越权回退",
		})
		if !errors.Is(err, domain.ErrGovernanceHumanOnly) {
			t.Fatalf("agent rollback error = %v, want ErrGovernanceHumanOnly", err)
		}
		if _, _, err := domain.ReviewPendingRevision(cat, nil, state, alice, "pend-missing", true, "不存在"); !errors.Is(err, domain.ErrPendingNotFound) {
			t.Fatalf("missing pending error = %v, want ErrPendingNotFound", err)
		}
	})

	t.Run("review_required_shadow_rejects_invalid_rule_and_claim", func(t *testing.T) {
		t.Parallel()
		cat, admin := gov013BaseCatalog(t)
		alice := userPrincipal("user:alice")
		agent := gov013Agent(alice.IdentityID, "batch-invalid")
		cat = mustCreateSpace(t, cat, admin, "/ops-inv", newModePtr(domain.AgentModeReviewRequired), false)
		state := gov013BaseState(t, "/ops-inv")
		badRule := domain.WriteMutation{Rules: []domain.RuleDef{{
			ID: "bad-neg-cycle", MangleClause: "flagged(X) :- !flagged(X).",
			Lifecycle: domain.LifecycleActive, OriginSpace: "/ops-inv", Version: 1,
		}}}
		next, _, err := domain.ApplySpaceMutation(cat, nil, state, agent, "", "非法规则", badRule)
		if !errors.Is(err, domain.ErrInvalidMangleRule) {
			t.Fatalf("invalid mangle rule error = %v, want ErrInvalidMangleRule", err)
		}
		if len(next.PendingQueue) != 0 || len(next.Revisions) != 0 || next.NextSeq != state.NextSeq {
			t.Fatalf("invalid rule mutated/enqueued state: %+v", next)
		}
		badClaim := domain.WriteMutation{Claims: []domain.Claim{{
			ID: "bad-claim", ObsID: "obs-x", Predicate: "flagged",
			ArgMentionIDs: nil, Polarity: domain.PolarityPositive, Author: agent,
		}}}
		next, _, err = domain.ApplySpaceMutation(cat, nil, state, agent, "", "非法声明", badClaim)
		if !errors.Is(err, domain.ErrInvalidClaim) {
			t.Fatalf("invalid claim error = %v, want ErrInvalidClaim", err)
		}
		if len(next.PendingQueue) != 0 || next.NextSeq != state.NextSeq {
			t.Fatalf("invalid claim leaked into queue: %+v", next)
		}
	})

	t.Run("rollback_validation_include_human_approved_and_inquiry_reopen", func(t *testing.T) {
		t.Parallel()
		cat, admin := gov013BaseCatalog(t)
		alice := userPrincipal("user:alice")
		agent := gov013Agent(alice.IdentityID, "batch-adv")
		cat = mustCreateSpace(t, cat, admin, "/ops-rb", newModePtr(domain.AgentModeAutopilot), false)
		state := gov013BaseState(t, "/ops-rb")
		botMut := domain.WriteMutation{
			Observations: []domain.Observation{{
				ID: "bot-obs", SpacePath: "/ops-rb", SourceID: "bot-src",
				SourceKind: domain.SourceDirectRecord, Excerpt: "机器人观测", Author: agent,
			}},
			Mentions: []domain.ScopedMention{{ID: "person:bot", ObsID: "bot-obs", EntityKind: "person", SurfaceText: "机"}},
			Claims: []domain.Claim{{
				ID: "bot-adv-claim", ObsID: "bot-obs", Predicate: "flagged",
				ArgMentionIDs: []string{"person:bot"}, Polarity: domain.PolarityPositive, Author: agent,
			}},
		}
		state, botRes, err := domain.ApplySpaceMutation(cat, nil, state, agent, "", "机器人批次", botMut)
		if err != nil || botRes.Revision == nil {
			t.Fatalf("bot autopilot: res=%+v err=%v", botRes, err)
		}
		cat = mustSetMode(t, cat, admin, "/ops-rb", newModePtr(domain.AgentModeReviewRequired))
		approvedMut := gov013Write("/ops-rb", "obs-appr", "person:appr", "claim-appr", "人工批准声明", agent)
		state, pendingRes, err := domain.ApplySpaceMutation(cat, nil, state, agent, "", "人工待审", approvedMut)
		if err != nil || pendingRes.Pending == nil {
			t.Fatalf("submit approved: res=%+v err=%v", pendingRes, err)
		}
		state, approveRes, err := domain.ReviewPendingRevision(cat, nil, state, alice, pendingRes.Pending.ID, true, "批准")
		if err != nil || approveRes.Revision == nil {
			t.Fatalf("approve: res=%+v err=%v", approveRes, err)
		}
		state.Inquiries = map[string]domain.Inquiry{
			"inq-1": {
				ID: "inq-1", Question: "机器人观测是否可靠？", Status: domain.InquiryAnswered,
				AnsweredByObsIDs: []string{"bot-obs"},
			},
		}

		if _, _, err := domain.RollbackAgentBatch(cat, nil, state, admin, domain.BotRollbackReq{
			AgentIdentity: "not-an-agent", BatchID: "batch-adv", Reason: "非法身份",
		}); !errors.Is(err, protocol.ErrInvalidPrincipal) {
			t.Fatalf("invalid agent identity error = %v, want ErrInvalidPrincipal", err)
		}
		if _, _, err := domain.RollbackAgentBatch(cat, nil, state, admin, domain.BotRollbackReq{
			AgentIdentity: agent.IdentityID, Reason: "缺少选择器",
		}); !errors.Is(err, domain.ErrEmptyMutation) {
			t.Fatalf("empty rollback selector error = %v, want ErrEmptyMutation", err)
		}

		once, onceRes, err := domain.RollbackAgentBatch(cat, nil, state, admin, domain.BotRollbackReq{
			AgentIdentity: agent.IdentityID, BatchID: "batch-adv", Reason: "仅回退自动批次",
		})
		if err != nil {
			t.Fatalf("rollback once: %v", err)
		}
		if len(onceRes.SkippedApprovedIDs) != 1 || onceRes.TombstoneCount != 2 {
			t.Fatalf("rollback once result = %+v, want skip=1 tombstone=2", onceRes)
		}
		if len(onceRes.ReopenedInquiries) != 1 || onceRes.ReopenedInquiries[0] != "inq-1" {
			t.Fatalf("reopened inquiries = %v, want [inq-1]", onceRes.ReopenedInquiries)
		}
		if once.Inquiries["inq-1"].Status != domain.InquiryReopenedNeedsReview {
			t.Fatalf("inquiry status = %s, want REOPENED_NEEDS_REVIEW", once.Inquiries["inq-1"].Status)
		}
		if got := gov013FactStatus(t, once, "flagged", "person:appr"); got != domain.StatusSupported {
			t.Fatalf("approved fact after skipping rollback = %s, want SUPPORTED", got)
		}

		withHuman, humanRes, err := domain.RollbackAgentBatch(cat, nil, once, admin, domain.BotRollbackReq{
			AgentIdentity: agent.IdentityID, BatchID: "batch-adv",
			Reason: "包含人工批准项", IncludeHumanApproved: true,
		})
		if err != nil {
			t.Fatalf("rollback include human approved: %v", err)
		}
		if len(humanRes.SkippedApprovedIDs) != 0 || humanRes.TombstoneCount != 2 {
			t.Fatalf("include-human rollback result = %+v, want skip=0 tombstone=2", humanRes)
		}
		if got := gov013FactStatus(t, withHuman, "flagged", "person:appr"); got != domain.StatusWithdrawn && got != domain.StatusUnknown {
			t.Fatalf("approved fact after include-human rollback = %s, want WITHDRAWN/UNKNOWN", got)
		}
	})

	t.Run("case_overlay_routing_empty_mutation_and_baseline_determinism", func(t *testing.T) {
		t.Parallel()
		cat, admin := gov013BaseCatalog(t)
		cat = mustCreateSpace(t, cat, admin, "/ops-case", newModePtr(domain.AgentModeAutopilot), false)
		state := gov013BaseState(t, "/ops-case")
		if _, _, err := domain.ApplySpaceMutation(cat, nil, state, admin, "", "空变更", domain.WriteMutation{CaseID: "case-A"}); !errors.Is(err, domain.ErrEmptyMutation) {
			t.Fatalf("case-only empty mutation error = %v, want ErrEmptyMutation", err)
		}
		caseMut := domain.WriteMutation{
			CaseID: "case-A",
			Terms: []domain.TermDef{{
				Name: "container", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleDraftLocal,
				BoundCaseID: "case-A", Version: 1,
			}},
		}
		next, res, err := domain.ApplySpaceMutation(cat, nil, state, admin, "", "专案词表", caseMut)
		if err != nil || res.Outcome != domain.OutcomeCommitted {
			t.Fatalf("case overlay mutation: res=%+v err=%v", res, err)
		}
		if _, ok := next.Ontology.Terms["container"]; ok {
			t.Fatal("case-bound term leaked into base space ontology")
		}
		if _, ok := next.CaseOverlays["case-A"].Terms["container"]; !ok {
			t.Fatalf("case-bound term missing from CaseOverlays: %+v", next.CaseOverlays)
		}

		st, err := domain.NewSpaceState("/ops-case")
		if err != nil {
			t.Fatalf("NewSpaceState: %v", err)
		}
		if _, err := domain.NewSpaceState("bad-path"); !errors.Is(err, domain.ErrInvalidSpacePath) {
			t.Fatalf("invalid space path error = %v, want ErrInvalidSpacePath", err)
		}
		if st.NextSeq != 1 || st.NextRevID != 1 || st.NextPendingID != 1 {
			t.Fatalf("NewSpaceState counters not 1-indexed: seq=%d rev=%d pend=%d", st.NextSeq, st.NextRevID, st.NextPendingID)
		}
		var zero domain.SpaceState
		clonedZero := zero.Clone()
		clonedZero.CaseOverlays["case-X"] = domain.NewOntologyLayer()
		clonedZero.SymlinkProjections["/x"] = []domain.BaselineFact{{Predicate: "p", Args: []string{"a"}}}
		st.InheritedBaseline = []domain.BaselineFact{{
			Predicate: "inherited", Args: []string{"base"}, RootObsIDs: []string{"o0"}, OriginSpace: "/",
		}}
		st.SymlinkProjections = map[string][]domain.BaselineFact{
			"/z": {{Predicate: "projected", Args: []string{"z"}, RootObsIDs: []string{"oz"}, OriginSpace: "/z"}},
			"/a": {{Predicate: "projected", Args: []string{"a"}, RootObsIDs: []string{"oa"}, OriginSpace: "/a"}},
		}
		facts := domain.EffectiveBaselineFacts(st)
		if len(facts) != 3 || facts[0].OriginSpace != "/" || facts[1].OriginSpace != "/a" || facts[2].OriginSpace != "/z" {
			t.Fatalf("EffectiveBaselineFacts order not deterministic: %+v", facts)
		}
		cloned := st.Clone()
		cloned.SymlinkProjections["/a"][0].Args[0] = "mutated"
		if st.SymlinkProjections["/a"][0].Args[0] != "a" {
			t.Fatal("SpaceState.Clone did not deep-copy symlink projection args")
		}
	})

	t.Run("zero_value_state_and_mutation_terms_commit", func(t *testing.T) {
		t.Parallel()
		cat, admin := gov013BaseCatalog(t)
		cat = mustCreateSpace(t, cat, admin, "/ops-zero", newModePtr(domain.AgentModeAutopilot), false)
		zero := domain.SpaceState{SpacePath: "/ops-zero"}
		mut := domain.WriteMutation{
			Terms: []domain.TermDef{
				{Name: "widget", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: "/ops-zero", Version: 1},
				{Name: "broken", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "w", EntityKind: "widget"}},
					Lifecycle: domain.LifecycleActive, OriginSpace: "/ops-zero", Version: 1},
			},
			Observations: []domain.Observation{{
				ID: "obs-zero", SpacePath: "/ops-zero", SourceID: "src-zero",
				SourceKind: domain.SourceDirectRecord, Excerpt: "零值状态提交", Author: admin,
			}},
			Mentions: []domain.ScopedMention{{ID: "widget:1", ObsID: "obs-zero", EntityKind: "widget", SurfaceText: "部件一"}},
			Claims: []domain.Claim{{
				ID: "claim-zero", ObsID: "obs-zero", Predicate: "broken",
				ArgMentionIDs: []string{"widget:1"}, Polarity: domain.PolarityPositive, Author: admin,
			}},
		}
		next, res, err := domain.ApplySpaceMutation(cat, nil, zero, admin, "", "零值初始化", mut)
		if err != nil {
			t.Fatalf("zero-value state mutation error: %v", err)
		}
		if res.Revision == nil || res.Revision.RevID != 1 || res.Revision.CommittedAtSeq != 1 {
			t.Fatalf("zero-value counters not patched to 1: %+v", res.Revision)
		}
		if next.NextSeq != 2 || next.NextRevID != 2 {
			t.Fatalf("counters after commit: seq=%d rev=%d", next.NextSeq, next.NextRevID)
		}
		if got := gov013FactStatus(t, next, "broken", "widget:1"); got != domain.StatusSupported {
			t.Fatalf("zero-value committed fact = %s, want SUPPORTED", got)
		}
	})
}

func TestGovernance_RevisionDiffHistoricalOntologyAndServerSequence(t *testing.T) {
	t.Parallel()
	t.Run("revision_diff_uses_historical_ontology_snapshot", func(t *testing.T) {
		t.Parallel()
		cat, admin := gov013BaseCatalog(t)
		cat = mustCreateSpace(t, cat, admin, "/ops-hist", newModePtr(domain.AgentModeAutopilot), false)
		state := gov013BaseState(t, "/ops-hist")
		state, rev1Res, err := domain.ApplySpaceMutation(
			cat, nil, state, admin, "", "支持词表事实",
			gov013Write("/ops-hist", "obs-hist", "person:hist", "claim-hist", "历史词表事实", admin),
		)
		if err != nil || rev1Res.Revision == nil || rev1Res.Revision.EffectiveOntology == nil {
			t.Fatalf("rev1 commit: res=%+v err=%v", rev1Res, err)
		}
		deprecate := domain.WriteMutation{Terms: []domain.TermDef{{
			Name:        "flagged",
			Kind:        domain.TermPredicate,
			Roles:       []domain.RoleDef{{Name: "who", EntityKind: "person"}},
			Lifecycle:   domain.LifecycleDeprecated,
			OriginSpace: "/ops-hist",
			Version:     2,
		}}}
		state, rev2Res, err := domain.ApplySpaceMutation(cat, nil, state, admin, "", "废弃谓词", deprecate)
		if err != nil || rev2Res.Revision == nil || rev2Res.Revision.EffectiveOntology == nil {
			t.Fatalf("rev2 deprecation: res=%+v err=%v", rev2Res, err)
		}
		if got := rev1Res.Revision.EffectiveOntology.Terms["flagged"].Lifecycle; got != domain.LifecycleActive {
			t.Fatalf("rev1 snapshot flagged lifecycle = %s, want ACTIVE", got)
		}
		if _, ok := rev2Res.Revision.EffectiveOntology.Terms["flagged"]; ok {
			t.Fatalf("rev2 snapshot unexpectedly retains deprecated predicate: %+v", rev2Res.Revision.EffectiveOntology.Terms["flagged"])
		}
		factKey := domain.CanonicalFactKey("flagged", []string{"person:hist"})
		diff01, err := domain.DiffSpaceRevisions(nil, state, 0, rev1Res.Revision.RevID)
		if err != nil {
			t.Fatalf("DiffSpaceRevisions(0, rev1): %v", err)
		}
		change01, ok := gov013FindChange(diff01.Changes, factKey)
		if !ok || change01.BeforeStatus != domain.StatusUnknown || change01.AfterStatus != domain.StatusSupported {
			t.Fatalf("diff(0, rev1) fact change = %+v (ok=%v), want UNKNOWN->SUPPORTED", change01, ok)
		}
		diff12, err := domain.DiffSpaceRevisions(nil, state, rev1Res.Revision.RevID, rev2Res.Revision.RevID)
		if err != nil {
			t.Fatalf("DiffSpaceRevisions(rev1, rev2): %v", err)
		}
		change12, ok := gov013FindChange(diff12.Changes, factKey)
		if !ok || change12.BeforeStatus != domain.StatusSupported || change12.AfterStatus != domain.StatusUnknown {
			t.Fatalf("diff(rev1, rev2) fact change = %+v (ok=%v), want SUPPORTED->UNKNOWN", change12, ok)
		}
	})

	t.Run("commit_assigns_server_sequence_over_caller_seq", func(t *testing.T) {
		t.Parallel()
		cat, admin := gov013BaseCatalog(t)
		cat = mustCreateSpace(t, cat, admin, "/ops-seq", newModePtr(domain.AgentModeAutopilot), false)
		state := gov013BaseState(t, "/ops-seq")
		seed := domain.WriteMutation{
			Observations: []domain.Observation{{
				ID: "seq-seed-obs", SpacePath: "/ops-seq", SourceID: "seq-seed-src",
				SourceKind: domain.SourceDirectRecord, Excerpt: "序号种子证据", Author: admin,
			}},
			Mentions: []domain.ScopedMention{
				{ID: "person:seed", ObsID: "seq-seed-obs", EntityKind: "person", SurfaceText: "种子甲"},
				{ID: "person:old", ObsID: "seq-seed-obs", EntityKind: "person", SurfaceText: "种子乙"},
			},
			Claims: []domain.Claim{{
				ID: "claim-old", ObsID: "seq-seed-obs", Predicate: "flagged",
				ArgMentionIDs: []string{"person:old"}, Polarity: domain.PolarityPositive, Author: admin,
			}},
		}
		state, seedRes, err := domain.ApplySpaceMutation(cat, nil, state, admin, "", "种子提交", seed)
		if err != nil || seedRes.Revision == nil || seedRes.Revision.CommittedAtSeq != 1 {
			t.Fatalf("seed commit: res=%+v err=%v", seedRes, err)
		}
		seq2 := domain.WriteMutation{
			Observations: []domain.Observation{{
				ID: "seq-new-obs", SpacePath: "/ops-seq", SourceID: "seq-new-src",
				SourceKind: domain.SourceDirectRecord, Excerpt: "新证据", Seq: 99, Author: admin,
			}},
			Mentions: []domain.ScopedMention{{
				ID: "person:new", ObsID: "seq-new-obs", EntityKind: "person", SurfaceText: "新实体", Seq: 99,
			}},
			Claims: []domain.Claim{{
				ID: "claim-new", ObsID: "seq-new-obs", Predicate: "flagged",
				ArgMentionIDs: []string{"person:new"}, Polarity: domain.PolarityPositive, Seq: 99, Author: admin,
			}},
			MentionLinks: []domain.MentionLink{{
				ID: "link-new", ObsID: "seq-seed-obs", LeftMentionID: "person:seed",
				RightMentionID: "person:old", Kind: domain.MentionPossiblySame, Seq: 99, Author: admin,
			}},
			Tombstones: []domain.Tombstone{{
				ID: "tb-new", TargetKind: domain.TargetClaim, TargetID: "claim-old",
				Reason: "旧声明错误", Seq: 99, Author: admin,
			}},
		}
		state, rev2Res, err := domain.ApplySpaceMutation(cat, nil, state, admin, "", "覆盖调用方序号", seq2)
		if err != nil || rev2Res.Revision == nil || rev2Res.Revision.CommittedAtSeq != 2 {
			t.Fatalf("rev2 commit: res=%+v err=%v", rev2Res, err)
		}
		if got := state.Ledger.Observations["seq-seed-obs"].Seq; got != 1 {
			t.Fatalf("existing observation Seq = %d, want 1", got)
		}
		if got := state.Ledger.Observations["seq-new-obs"].Seq; got != 2 {
			t.Fatalf("new observation Seq = %d, want 2", got)
		}
		if got := state.Ledger.Mentions["person:new"].Seq; got != 2 {
			t.Fatalf("new mention Seq = %d, want 2", got)
		}
		if got := state.Ledger.Claims["claim-new"].Seq; got != 2 {
			t.Fatalf("new claim Seq = %d, want 2", got)
		}
		if got := state.Ledger.MentionLinks["link-new"].Seq; got != 2 {
			t.Fatalf("new mention link Seq = %d, want 2", got)
		}
		if got := state.Ledger.Tombstones["tb-new"].Seq; got != 2 {
			t.Fatalf("new tombstone Seq = %d, want 2", got)
		}
		factKey := domain.CanonicalFactKey("flagged", []string{"person:new"})
		diff, err := domain.DiffSpaceRevisions(nil, state, 0, rev2Res.Revision.RevID)
		if err != nil {
			t.Fatalf("DiffSpaceRevisions(0, rev2): %v", err)
		}
		change, ok := gov013FindChange(diff.Changes, factKey)
		if !ok || change.AfterStatus != domain.StatusSupported {
			t.Fatalf("diff(0, rev2) fact change = %+v (ok=%v), want SUPPORTED", change, ok)
		}
	})
}
