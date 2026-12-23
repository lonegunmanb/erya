package domain_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/lonegunmanb/erya/internal/actor/journal"
	journaldomain "github.com/lonegunmanb/erya/internal/actor/journal/domain"
	"github.com/lonegunmanb/erya/internal/actor/space"
	spacedomain "github.com/lonegunmanb/erya/internal/actor/space/domain"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/tools/specgen"
)

func TestGeneratedGoMatchesSpec(t *testing.T) {
	t.Parallel()
	ir, err := specgen.LoadAndValidate("../../../../contracts/actors/space/space_spec.go")
	if err != nil {
		t.Fatalf("LoadAndValidate: %v", err)
	}
	files, err := specgen.GenerateGo(ir, specgen.GoGenOptions{})
	if err != nil {
		t.Fatalf("GenerateGo: %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("expected 2 generated files, got %d", len(files))
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join("..", name))
		if err != nil {
			t.Fatalf("read generated %s: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("generated file %s drifted from spec; re-run specgen", name)
		}
	}
	tlaBytes, cfgBytes, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
	if err != nil {
		t.Fatalf("GenerateTLA: %v", err)
	}
	for _, check := range []struct {
		name string
		want []byte
	}{
		{name: "Space.tla", want: tlaBytes},
		{name: "Space.cfg", want: cfgBytes},
	} {
		got, readErr := os.ReadFile(filepath.Join(
			"..", "..", "..", "..", "verification", "tla", "generated", check.name,
		))
		if readErr != nil {
			t.Fatalf("read generated %s: %v", check.name, readErr)
		}
		if !bytes.Equal(got, check.want) {
			t.Fatalf("generated %s drifted from spec; re-run specgen", check.name)
		}
	}
}

func TestSpaceActor_ThreeGearModesReviewAndBotRollback(t *testing.T) {
	f := newSpaceFixture(t)
	assertReadOnlyRejected(t, f)
	pendingID := queueReviewMutation(t, f)
	approvedRev := approvePendingRevision(t, f, pendingID)
	f.cat = mustSetSpaceMode(t, f.cat, f.admin, "/ops", domain.AgentModeAutopilot)
	badRev := commitBotMutationAndSeedReceipt(t, f)
	assertBotRollback(t, f, approvedRev, badRev)
}

func TestSpaceActor_Adversarial(t *testing.T) {
	cases := []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "all_query_modes_and_cold_state", run: adversarialQueryModes},
		{name: "cold_state_and_deactivate_recovery", run: adversarialColdAndRecovery},
		{name: "fail_closed_and_zero_pollution", run: adversarialFailClosed},
		{name: "utf8_retraction_and_sibling_isolation", run: adversarialRetractionAndUTF8},
		{name: "blank_review_comment_guard", run: adversarialReviewCommentGuard},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(t)
		})
	}
}

func spaceAdmin() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
}

func spaceUser(id string) protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: id}
}

func spaceAgent(onBehalfOf, batchID string) protocol.CallerPrincipal {
	return protocol.CallerPrincipal{
		Kind:           protocol.PrincipalAgent,
		IdentityID:     "agent:extractor",
		OnBehalfOfUser: onBehalfOf,
		BatchID:        batchID,
	}
}

type spaceFixture struct {
	t        *testing.T
	harness  *actorrt.MemHarness[*space.SpaceActor]
	journal  *actorrt.MemHarness[*journal.EventJournalActor]
	pub      *spacePublisher
	cat      domain.CatalogState
	layers   []domain.OntologyLayer
	admin    protocol.CallerPrincipal
	reviewer protocol.CallerPrincipal
	agent    protocol.CallerPrincipal
}

func newSpaceFixture(t *testing.T) *spaceFixture {
	t.Helper()
	fix := &spaceFixture{
		t:        t,
		cat:      spaceFixtureCatalog(t),
		layers:   []domain.OntologyLayer{spaceRootLayer(t)},
		admin:    spaceAdmin(),
		reviewer: spaceUser("user:alice"),
		agent:    spaceAgent("user:alice", ""),
	}
	pub := &spacePublisher{}
	fix.journal = actorrt.NewMemHarness(func() *journal.EventJournalActor {
		return journal.NewEventJournalActor(
			actorrt.Config[journal.JournalCtrl, journal.JournalDomain]{},
			&journaldomain.Logic{MaxCapacity: 256},
		)
	})
	pub.journal = fix.journal
	var harness *actorrt.MemHarness[*space.SpaceActor]
	harness = actorrt.NewMemHarness(func() *space.SpaceActor {
		return space.NewSpaceActor(actorrt.Config[space.SpaceCtrl, space.SpaceDomain]{
			ReminderScheduler: harness.Reminders(),
			RelayPublisher:    pub,
			TransformOutgoing: spaceTestOutboxTransformer,
		}, &spacedomain.Logic{})
	})
	pub.harness = harness
	fix.harness = harness
	fix.pub = pub
	return fix
}

func spaceTestOutboxTransformer(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	env protocol.OutboxEnvelope,
) protocol.OutboxEnvelope {
	original := bytes.Clone(env.Payload)
	out := actorhost.SpaceOutboxTransformer(ctrl, dom, env)
	var raw map[string]any
	if err := json.Unmarshal(original, &raw); err != nil {
		return out
	}
	epoch, ok := raw["rev_epoch"]
	if !ok {
		return out
	}
	var payload map[string]any
	if err := json.Unmarshal(out.Payload, &payload); err != nil {
		return out
	}
	payload["rev_epoch"] = epoch
	if data, err := json.Marshal(payload); err == nil {
		out.Payload = data
	}
	return out
}

func spaceFixtureCatalog(t *testing.T) domain.CatalogState {
	t.Helper()
	admin := spaceAdmin()
	cat, err := domain.NewBootstrapCatalogState(admin.IdentityID)
	if err != nil {
		t.Fatalf("NewBootstrapCatalogState: %v", err)
	}
	for _, sp := range []struct {
		path string
		mode domain.AgentMode
	}{
		{path: "/ops", mode: domain.AgentModeReviewRequired},
		{path: "/ro", mode: domain.AgentModeReadOnly},
		{path: "/china", mode: domain.AgentModeAutopilot},
		{path: "/overseas", mode: domain.AgentModeReadOnly},
		{path: "/overseas/sg", mode: domain.AgentModeReadOnly},
	} {
		cat = mustCreateSpace(t, cat, admin, sp.path, sp.mode)
	}
	cat = mustGrantSpace(t, cat, admin, "/", "user:alice", domain.PermAll)
	next, err := domain.SetAgentCeiling(cat, admin, domain.AgentCeiling{
		AgentID:         "agent:extractor",
		MaxPerm:         domain.PermRead | domain.PermWrite,
		AllowedPrefixes: []string{"/ops", "/ro", "/china", "/overseas/sg"},
	})
	if err != nil {
		t.Fatalf("SetAgentCeiling: %v", err)
	}
	return next
}

func mustCreateSpace(
	t *testing.T,
	cat domain.CatalogState,
	admin protocol.CallerPrincipal,
	path string,
	mode domain.AgentMode,
) domain.CatalogState {
	t.Helper()
	next, err := domain.CreateSpace(cat, admin, path, &mode, false)
	if err != nil {
		t.Fatalf("CreateSpace(%s): %v", path, err)
	}
	return next
}

func mustGrantSpace(
	t *testing.T,
	cat domain.CatalogState,
	admin protocol.CallerPrincipal,
	path, subject string,
	mask domain.PermissionMask,
) domain.CatalogState {
	t.Helper()
	next, err := domain.GrantPermission(cat, admin, path, subject, mask)
	if err != nil {
		t.Fatalf("GrantPermission(%s, %s): %v", path, subject, err)
	}
	return next
}

func mustSetSpaceMode(
	t *testing.T,
	cat domain.CatalogState,
	admin protocol.CallerPrincipal,
	path string,
	mode domain.AgentMode,
) domain.CatalogState {
	t.Helper()
	next, err := domain.SetSpaceAgentMode(cat, admin, path, &mode)
	if err != nil {
		t.Fatalf("SetSpaceAgentMode(%s): %v", path, err)
	}
	return next
}

func spaceRootLayer(t *testing.T) domain.OntologyLayer {
	t.Helper()
	layer := domain.NewOntologyLayer()
	terms := []domain.TermDef{
		{
			Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive,
			OriginSpace: "/", Version: 1,
		},
		spacePredicateTerm("flagged", false),
		spacePredicateTerm("public_flag", true),
		spacePredicateTerm("secret_flag", false),
		spacePredicateTerm("danger", false),
	}
	for _, term := range terms {
		next, err := domain.RegisterTerm(nil, layer, term)
		if err != nil {
			t.Fatalf("RegisterTerm(%s): %v", term.Name, err)
		}
		layer = next
	}
	return layer
}

func spacePredicateTerm(name string, publicBaseline bool) domain.TermDef {
	return domain.TermDef{
		Name: name, Kind: domain.TermPredicate,
		Roles:          []domain.RoleDef{{Name: "who", EntityKind: "person"}},
		PublicBaseline: publicBaseline,
		Lifecycle:      domain.LifecycleActive,
		OriginSpace:    "/",
		Version:        1,
	}
}

type spacePublisher struct {
	mu      sync.Mutex
	harness *actorrt.MemHarness[*space.SpaceActor]
	journal *actorrt.MemHarness[*journal.EventJournalActor]
	outbox  []protocol.OutboxEnvelope
	wakes   []protocol.WakeEnvelope
}

func (p *spacePublisher) PublishOutbox(ctx context.Context, env protocol.OutboxEnvelope) error {
	p.mu.Lock()
	p.outbox = append(p.outbox, cloneOutboxEnvelope(env))
	journalHarness := p.journal
	p.mu.Unlock()
	if env.TargetActorType == "EventJournalActor" && env.TargetMethod == "AppendBatch" &&
		journalHarness != nil {
		var req journal.AppendBatchReq
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			return err
		}
		if _, err := journalHarness.GetOrActivate(env.TargetActorID).AppendBatch(ctx, req); err != nil {
			return err
		}
	}
	sender := p.harness.GetOrActivate(env.SenderActorID)
	_, err := sender.AckOutbox(ctx, &protocol.AckOutboxReq{
		MessageID: env.MessageID,
		Verdict:   protocol.AckAccepted,
	})
	return err
}

func (p *spacePublisher) PublishWake(_ context.Context, wake protocol.WakeEnvelope) error {
	p.mu.Lock()
	p.wakes = append(p.wakes, wake)
	p.mu.Unlock()
	return nil
}

func (p *spacePublisher) snapshotOutbox() []protocol.OutboxEnvelope {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]protocol.OutboxEnvelope, len(p.outbox))
	for i, env := range p.outbox {
		out[i] = cloneOutboxEnvelope(env)
	}
	return out
}

func (p *spacePublisher) snapshotWakes() []protocol.WakeEnvelope {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.wakes)
}

func (p *spacePublisher) clear() {
	p.mu.Lock()
	p.outbox = nil
	p.wakes = nil
	p.mu.Unlock()
}

func cloneOutboxEnvelope(env protocol.OutboxEnvelope) protocol.OutboxEnvelope {
	env.Payload = bytes.Clone(env.Payload)
	if env.Principal != nil {
		copied := *env.Principal
		env.Principal = &copied
	}
	return env
}

func (f *spaceFixture) actor(spacePath string) *space.SpaceActor {
	return f.harness.GetOrActivate(spacePath)
}

func (f *spaceFixture) envelope(
	spacePath string,
) actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain] {
	f.t.Helper()
	var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
	err := f.harness.StateManager(spacePath).Get(
		context.Background(), actorrt.KeyActorEnvelope, &env,
	)
	if err != nil {
		f.t.Fatalf("load envelope %s: %v", spacePath, err)
	}
	return env
}

func (f *spaceFixture) journalEnvelope() actorrt.PersistedEnvelope[journal.JournalCtrl, journal.JournalDomain] {
	f.t.Helper()
	var env actorrt.PersistedEnvelope[journal.JournalCtrl, journal.JournalDomain]
	if err := f.journal.StateManager("global").Get(
		context.Background(), actorrt.KeyActorEnvelope, &env,
	); err != nil {
		f.t.Fatalf("load persisted journal envelope: %v", err)
	}
	return env
}

func (f *spaceFixture) saveEnvelope(
	spacePath string,
	env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain],
) {
	f.t.Helper()
	ctx := context.Background()
	sm := f.harness.StateManager(spacePath)
	if err := sm.Set(ctx, actorrt.KeyActorEnvelope, env); err != nil {
		f.t.Fatalf("Set envelope %s: %v", spacePath, err)
	}
	if err := sm.Save(ctx); err != nil {
		f.t.Fatalf("Save envelope %s: %v", spacePath, err)
	}
}

func (f *spaceFixture) apply(req space.ApplyMutationReq) *space.ApplyMutationResp {
	f.t.Helper()
	resp, err := f.actor(req.SpacePath).ApplyMutation(context.Background(), req)
	if err != nil {
		f.t.Fatalf("ApplyMutation(%s): %v", req.SpacePath, err)
	}
	return resp
}

func spaceMutation(
	spacePath, obsID, mentionID, claimID, predicate, surface, excerpt string,
	author protocol.CallerPrincipal,
) domain.WriteMutation {
	return domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: obsID, SpacePath: spacePath, SourceID: "src-" + obsID,
			SourceKind: domain.SourceDirectRecord, Excerpt: excerpt, Author: author,
		}},
		Mentions: []domain.ScopedMention{{
			ID: mentionID, ObsID: obsID, EntityKind: "person", SurfaceText: surface,
		}},
		Claims: []domain.Claim{{
			ID: claimID, ObsID: obsID, Predicate: predicate,
			ArgMentionIDs: []string{mentionID}, Polarity: domain.PolarityPositive,
			Author: author,
		}},
	}
}

func spaceMutationReq(
	f *spaceFixture,
	spacePath, obsID, mentionID, claimID, predicate, surface, excerpt string,
	principal protocol.CallerPrincipal,
) space.ApplyMutationReq {
	return space.ApplyMutationReq{
		SpacePath:          spacePath,
		Catalog:            f.cat,
		AncestorOntologies: f.layers,
		Principal:          principal,
		Summary:            "space write",
		Mutation: spaceMutation(
			spacePath, obsID, mentionID, claimID, predicate, surface, excerpt, principal,
		),
	}
}

func assertReadOnlyRejected(t *testing.T, f *spaceFixture) {
	t.Helper()
	f.pub.clear()
	req := spaceMutationReq(
		f, "/ro", "obs:ro:1", "person:ro", "claim:ro:1", "flagged",
		"只读实体", "只读模式写入", spaceAgent("user:alice", "batch-ro"),
	)
	resp := f.apply(req)
	if resp.Accepted || resp.ErrorCode != "AGENT_MODE_READ_ONLY" {
		t.Fatalf("read-only mutation = %+v, want AGENT_MODE_READ_ONLY", resp)
	}
	env := f.envelope("/ro")
	if env.Domain.State.SpacePath != "" || env.Control.RevisionEpoch != 0 {
		t.Fatalf("read-only rejection polluted state: %+v", env)
	}
	if len(f.pub.snapshotOutbox()) != 0 {
		t.Fatal("read-only rejection staged outbox")
	}
}

func queueReviewMutation(t *testing.T, f *spaceFixture) string {
	t.Helper()
	f.pub.clear()
	req := spaceMutationReq(
		f, "/ops", "obs:ops:approved", "person:approved", "claim:ops:approved",
		"flagged", "批准实体", "批准实体的事实", spaceAgent("user:alice", "batch-review"),
	)
	resp := f.apply(req)
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeQueuedForReview ||
		resp.Result.Pending == nil {
		t.Fatalf("review-required mutation = %+v, want queued pending", resp)
	}
	if countEvent(resp.Events, string(domain.EventPendingQueued)) != 1 {
		t.Fatalf("queued events = %+v, want EventPendingQueued", resp.Events)
	}
	outbox := f.pub.snapshotOutbox()
	if len(outbox) != 1 || string(outbox[0].Boundary) != "SPACE_TO_JOURNAL" ||
		outbox[0].TargetMethod != "AppendBatch" {
		t.Fatalf("queued outbox = %+v, want one journal AppendBatch", outbox)
	}
	var batch journal.AppendBatchReq
	if err := json.Unmarshal(outbox[0].Payload, &batch); err != nil {
		t.Fatalf("decode queued outbox payload: %v", err)
	}
	if len(batch.Events) != 1 || batch.Events[0].Type != domain.EventPendingQueued ||
		batch.Events[0].PendingID == "" {
		t.Fatalf("queued outbox batch = %+v, want EventPendingQueued with pending id", batch)
	}
	env := f.envelope("/ops")
	if len(env.Domain.State.PendingQueue) != 1 || len(env.Domain.State.Ledger.Claims) != 0 ||
		env.Control.RevisionEpoch != 0 {
		t.Fatalf("queued state = %+v, want pending only with no claim/rev", env)
	}
	return resp.Result.Pending.ID
}

func approvePendingRevision(t *testing.T, f *spaceFixture, pendingID string) uint64 {
	t.Helper()
	f.pub.clear()
	const comment = "人工审核：批准写入"
	resp, err := f.actor("/ops").ReviewPending(context.Background(), space.ReviewPendingReq{
		SpacePath:          "/ops",
		Catalog:            f.cat,
		AncestorOntologies: f.layers,
		Reviewer:           f.reviewer,
		PendingID:          pendingID,
		Approve:            true,
		Comment:            comment,
	})
	if err != nil {
		t.Fatalf("ReviewPending(approve): %v", err)
	}
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted ||
		resp.Result.Revision == nil {
		t.Fatalf("approve response = %+v, want committed revision", resp)
	}
	if resp.Result.Revision.ApprovedBy == nil ||
		resp.Result.Revision.ApprovedBy.Comment != comment {
		t.Fatalf("approved annotation = %+v, want comment %q", resp.Result.Revision.ApprovedBy, comment)
	}
	if countEvent(resp.Events, string(domain.EventPendingReviewed)) != 1 ||
		countEvent(resp.Events, string(domain.EventRevisionCommitted)) != 1 {
		t.Fatalf("approve events = %+v, want reviewed + revision committed", resp.Events)
	}
	env := f.envelope("/ops")
	if len(env.Domain.State.Revisions) != 1 || len(env.Domain.State.PendingQueue) != 1 ||
		env.Domain.State.PendingQueue[0].Status != domain.PendingApproved ||
		env.Control.RevisionEpoch != 1 {
		t.Fatalf("approved state = %+v, want one approved revision", env)
	}
	if _, ok := env.Domain.State.Ledger.Claims["claim:ops:approved"]; !ok {
		t.Fatal("approved claim missing from ledger")
	}
	outbox := f.pub.snapshotOutbox()
	if countBoundary(outbox, "SPACE_TO_JOURNAL") != 1 ||
		countBoundary(outbox, "SPACE_TO_CATALOG") != 1 {
		t.Fatalf("approve outbox = %+v, want journal + catalog", outbox)
	}
	assertOutboxRevEpoch(t, outbox, 1)
	return resp.Result.Revision.RevID
}

func commitBotMutationAndSeedReceipt(t *testing.T, f *spaceFixture) uint64 {
	t.Helper()
	f.pub.clear()
	req := spaceMutationReq(
		f, "/ops", "obs:ops:bad", "person:badbot", "claim:ops:bad",
		"flagged", "机器人实体", "机器人错误事实", spaceAgent("user:alice", "batch-bad"),
	)
	resp := f.apply(req)
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted ||
		resp.Result.Revision == nil || !resp.Result.Revision.IsBot {
		t.Fatalf("autopilot bot write = %+v, want committed bot revision", resp)
	}
	factKey := domain.CanonicalFactKey("flagged", []string{"person:badbot"})
	env := f.envelope("/ops")
	if env.Control.RevisionEpoch != 2 {
		t.Fatalf("revision epoch after bot commit = %d, want 2", env.Control.RevisionEpoch)
	}
	assertOutboxRevEpoch(t, f.pub.snapshotOutbox(), 2)
	if env.Domain.State.Receipts == nil {
		env.Domain.State.Receipts = map[string]domain.JudgmentReceipt{}
	}
	if env.Domain.State.Inquiries == nil {
		env.Domain.State.Inquiries = map[string]domain.Inquiry{}
	}
	env.Domain.State.Receipts["receipt:badbot"] = domain.JudgmentReceipt{
		ID:               "receipt:badbot",
		Summary:          "depends on bot fact",
		DependedFactKeys: []string{factKey},
	}
	env.Domain.State.Inquiries["inquiry:badbot"] = domain.Inquiry{
		ID:               "inquiry:badbot",
		Question:         "badbot flagged?",
		TargetFactKey:    factKey,
		Status:           domain.InquiryAnswered,
		AnsweredByObsIDs: []string{"obs:ops:bad"},
	}
	f.saveEnvelope("/ops", env)
	return resp.Result.Revision.RevID
}

func assertBotRollback(t *testing.T, f *spaceFixture, approvedRev, badRev uint64) {
	t.Helper()
	f.pub.clear()
	resp, err := f.actor("/ops").RollbackBotBatch(context.Background(), space.RollbackBotReq{
		SpacePath:          "/ops",
		Catalog:            f.cat,
		AncestorOntologies: f.layers,
		Admin:              f.admin,
		Req: domain.BotRollbackReq{
			AgentIdentity: "agent:extractor",
			FromRevID:     approvedRev,
			ToRevID:       badRev,
			Reason:        "撤销错误机器人批次",
		},
	})
	if err != nil {
		t.Fatalf("RollbackBotBatch: %v", err)
	}
	if !resp.Accepted || resp.Result.RollbackRevision == nil ||
		!slices.Contains(resp.Result.RolledBackRevIDs, badRev) ||
		!slices.Contains(resp.Result.SkippedApprovedIDs, approvedRev) ||
		resp.Result.TombstoneCount == 0 ||
		!slices.Contains(resp.Result.FlaggedReceiptIDs, "receipt:badbot") ||
		!slices.Contains(resp.Result.ReopenedInquiries, "inquiry:badbot") {
		t.Fatalf("rollback response = %+v, want bad rev rolled back, approved skipped, dependencies flagged", resp)
	}
	if len(resp.Events) == 0 ||
		string(resp.Events[0].Type) != string(domain.EventBotBatchRolledBack) ||
		countEvent(resp.Events, string(domain.EventRevisionCommitted)) != 1 ||
		countEvent(resp.Events, string(domain.EventReceiptFlagged)) != 1 ||
		countEvent(resp.Events, string(domain.EventInquiryReopened)) != 1 {
		t.Fatalf("rollback events = %+v, want rollback header + revision + receipt + inquiry events", resp.Events)
	}
	outbox := f.pub.snapshotOutbox()
	if countBoundary(outbox, "SPACE_TO_JOURNAL") != 1 ||
		countBoundary(outbox, "SPACE_TO_CATALOG") != 1 {
		t.Fatalf("rollback outbox = %+v, want journal + catalog", outbox)
	}
	assertOutboxRevEpoch(t, outbox, 3)
	env := f.envelope("/ops")
	if env.Control.RevisionEpoch != 3 {
		t.Fatalf("revision epoch after rollback = %d, want 3", env.Control.RevisionEpoch)
	}
	receipt := env.Domain.State.Receipts["receipt:badbot"]
	if !receipt.NeedsReview || !strings.Contains(receipt.ReviewReason, "depended fact") {
		t.Fatalf("receipt after rollback = %+v, want NeedsReview with reason", receipt)
	}
	inquiry := env.Domain.State.Inquiries["inquiry:badbot"]
	if inquiry.Status != domain.InquiryReopenedNeedsReview {
		t.Fatalf("inquiry after rollback = %+v, want REOPENED_NEEDS_REVIEW", inquiry)
	}
	eval := queryEvalSnapshot(t, f, "/ops")
	if domain.QueryFactStatus(*eval.Snapshot, "flagged", "person:approved").Status != domain.StatusSupported {
		t.Fatalf("human-approved fact withdrawn: %+v", eval.Snapshot.Facts)
	}
	if domain.QueryFactStatus(*eval.Snapshot, "flagged", "person:badbot").Status == domain.StatusSupported {
		t.Fatalf("bad bot fact still supported: %+v", eval.Snapshot.Facts)
	}
}

func countEvent(events []domain.CognitiveEvent, want string) int {
	count := 0
	for _, event := range events {
		if string(event.Type) == want {
			count++
		}
	}
	return count
}

func countBoundary(outbox []protocol.OutboxEnvelope, want string) int {
	count := 0
	for _, env := range outbox {
		if string(env.Boundary) == want {
			count++
		}
	}
	return count
}

func queryEvalSnapshot(t *testing.T, f *spaceFixture, spacePath string) *space.QuerySpaceResp {
	t.Helper()
	resp, err := f.actor(spacePath).QuerySpace(context.Background(), space.QuerySpaceReq{
		SpacePath:          spacePath,
		Kind:               space.QueryEvalSnapshot,
		AncestorOntologies: f.layers,
	})
	if err != nil {
		t.Fatalf("QuerySpace(EVAL_SNAPSHOT %s): %v", spacePath, err)
	}
	if resp == nil || resp.Snapshot == nil {
		t.Fatalf("EVAL_SNAPSHOT %s = %+v, want snapshot", spacePath, resp)
	}
	return resp
}

func applyAdminMutation(
	t *testing.T,
	f *spaceFixture,
	spacePath, obsID, mentionID, claimID, predicate, surface, excerpt string,
) uint64 {
	t.Helper()
	resp := f.apply(spaceMutationReq(
		f, spacePath, obsID, mentionID, claimID, predicate, surface, excerpt, f.admin,
	))
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted ||
		resp.Result.Revision == nil {
		t.Fatalf("admin mutation = %+v, want committed revision", resp)
	}
	return resp.Result.Revision.RevID
}

func adversarialQueryModes(t *testing.T) {
	f := newSpaceFixture(t)
	rev1 := applyAdminMutation(t, f, "/ops", "obs:q:1", "person:a", "claim:q:1", "flagged", "甲", "中文摘录：甲")
	rev2 := applyAdminMutation(t, f, "/ops", "obs:q:2", "person:b", "claim:q:2", "public_flag", "乙", "中文摘录：乙")
	ctx := context.Background()
	raw, err := f.actor("/ops").QuerySpace(ctx, space.QuerySpaceReq{
		SpacePath: "/ops", Kind: space.QueryRawState, AncestorOntologies: f.layers,
	})
	if err != nil || raw == nil || raw.State == nil || raw.Snapshot != nil || raw.Diff != nil || raw.ReplayReport != nil {
		t.Fatalf("RAW_STATE = %+v err=%v", raw, err)
	}
	if raw.State.SpacePath != "/ops" || len(raw.State.Revisions) != 2 ||
		raw.State.Ledger.Observations["obs:q:1"].Excerpt != "中文摘录：甲" {
		t.Fatalf("RAW_STATE state = %+v", raw.State)
	}
	obs := raw.State.Ledger.Observations["obs:q:1"]
	obs.Excerpt = "tampered"
	raw.State.Ledger.Observations["obs:q:1"] = obs
	rawAgain, err := f.actor("/ops").QuerySpace(ctx, space.QuerySpaceReq{
		SpacePath: "/ops", Kind: space.QueryRawState, AncestorOntologies: f.layers,
	})
	if err != nil || rawAgain.State.Ledger.Observations["obs:q:1"].Excerpt != "中文摘录：甲" {
		t.Fatal("RAW_STATE returned shallow clone; persisted excerpt mutated")
	}
	eval := queryEvalSnapshot(t, f, "/ops")
	if domain.QueryFactStatus(*eval.Snapshot, "flagged", "person:a").Status != domain.StatusSupported {
		t.Fatalf("EVAL_SNAPSHOT missing flagged fact: %+v", eval.Snapshot.Facts)
	}
	diff, err := f.actor("/ops").QuerySpace(ctx, space.QuerySpaceReq{
		SpacePath: "/ops", Kind: space.QueryRevisionDiff, AncestorOntologies: f.layers,
		FromRevID: rev1, ToRevID: rev2,
	})
	if err != nil || diff == nil || diff.Diff == nil ||
		diff.Diff.FromRevID != rev1 || diff.Diff.ToRevID != rev2 || len(diff.Diff.Changes) == 0 {
		t.Fatalf("REVISION_DIFF = %+v err=%v", diff, err)
	}
	candidate := domain.RuleDef{
		ID: "candidate-danger", MangleClause: "danger(X) :- flagged(X).",
		Lifecycle: domain.LifecycleActive,
	}
	replay, err := f.actor("/ops").QuerySpace(ctx, space.QuerySpaceReq{
		SpacePath: "/ops", Kind: space.QueryReplayRule, AncestorOntologies: f.layers,
		CandidateRule: &candidate,
	})
	if err != nil || replay == nil || replay.ReplayReport == nil ||
		!slices.Contains(replay.ReplayReport.NewlyDerivedFacts, domain.CanonicalFactKey("danger", []string{"person:a"})) {
		t.Fatalf("REPLAY_RULE = %+v err=%v", replay, err)
	}
}

func adversarialColdAndRecovery(t *testing.T) {
	f := newSpaceFixture(t)
	ctx := context.Background()
	cold, err := f.actor("/ops-cold").QuerySpace(ctx, space.QuerySpaceReq{
		SpacePath: "/ops-cold", Kind: space.QueryRawState, AncestorOntologies: f.layers,
	})
	if err != nil || cold == nil || cold.State == nil || cold.State.SpacePath != "/ops-cold" ||
		cold.State.NextSeq != 1 {
		t.Fatalf("cold RAW_STATE = %+v err=%v", cold, err)
	}
	contains, err := f.harness.StateManager("/ops-cold").Contains(ctx, actorrt.KeyActorEnvelope)
	if err != nil || contains {
		t.Fatalf("cold query persisted envelope: contains=%v err=%v", contains, err)
	}
	applyAdminMutation(t, f, "/ops", "obs:cold:1", "person:cold", "claim:cold:1", "flagged", "冷启动", "空状态激活")
	beforeEnv := f.envelope("/ops")
	beforeEval := queryEvalSnapshot(t, f, "/ops")
	f.harness.SimulateDeactivate("/ops")
	afterRaw, err := f.actor("/ops").QuerySpace(ctx, space.QuerySpaceReq{
		SpacePath: "/ops", Kind: space.QueryRawState, AncestorOntologies: f.layers,
	})
	if err != nil || afterRaw == nil || afterRaw.State == nil {
		t.Fatalf("recovery RAW_STATE = %+v err=%v", afterRaw, err)
	}
	if !reflect.DeepEqual(beforeEnv.Domain.State.Clone(), afterRaw.State.Clone()) {
		t.Fatal("state after SimulateDeactivate recovery differs")
	}
	afterEval := queryEvalSnapshot(t, f, "/ops")
	if !reflect.DeepEqual(beforeEval.Snapshot, afterEval.Snapshot) {
		t.Fatal("inference snapshot after SimulateDeactivate recovery differs")
	}
}

func adversarialFailClosed(t *testing.T) {
	f := newSpaceFixture(t)
	ctx := context.Background()
	applyAdminMutation(t, f, "/ops", "obs:fc:1", "person:fc", "claim:fc:1", "flagged", "有效", "基线事实")
	before := f.envelope("/ops")
	outBefore := len(f.pub.snapshotOutbox())
	if _, err := f.actor("/ops").QuerySpace(ctx, space.QuerySpaceReq{
		SpacePath: "/ops", Kind: space.QueryKind("BOGUS"), AncestorOntologies: f.layers,
	}); err == nil || !strings.Contains(err.Error(), "unknown query kind") {
		t.Fatalf("unknown query err = %v, want fail-closed error", err)
	}
	if _, err := f.actor("/ops").QuerySpace(ctx, space.QuerySpaceReq{
		SpacePath: "/ops", Kind: space.QueryReplayRule, AncestorOntologies: f.layers,
	}); !errors.Is(err, domain.ErrInvalidMangleRule) {
		t.Fatalf("missing candidate rule err = %v, want ErrInvalidMangleRule", err)
	}
	badReq := spaceMutationReq(
		f, "/ops", "obs:bad:1", "person:bad", "claim:bad:1", "ghost", "坏", "未知谓词",
		f.admin,
	)
	badResp := f.apply(badReq)
	if badResp.Accepted || badResp.ErrorCode != "INVALID_INPUT" {
		t.Fatalf("unknown predicate mutation = %+v, want INVALID_INPUT", badResp)
	}
	rollbackResp, err := f.actor("/ops").RollbackBotBatch(ctx, space.RollbackBotReq{
		SpacePath: "/ops", Catalog: f.cat, AncestorOntologies: f.layers,
		Admin: f.agent, Req: domain.BotRollbackReq{AgentIdentity: "agent:extractor"},
	})
	if err != nil || rollbackResp.Accepted || rollbackResp.ErrorCode != "GOVERNANCE_HUMAN_ONLY" {
		t.Fatalf("non-human rollback = %+v err=%v, want GOVERNANCE_HUMAN_ONLY", rollbackResp, err)
	}
	after := f.envelope("/ops")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("fail-closed operations polluted state: before=%+v after=%+v", before, after)
	}
	if len(f.pub.snapshotOutbox()) != outBefore {
		t.Fatal("fail-closed operations staged outbox")
	}
	f.pub.clear()
	roResp := f.apply(spaceMutationReq(
		f, "/ro", "obs:ro:adv", "person:ro", "claim:ro:adv", "flagged",
		"只读", "只读拒绝", spaceAgent("user:alice", "batch-ro-adv"),
	))
	if roResp.Accepted || roResp.ErrorCode != "AGENT_MODE_READ_ONLY" {
		t.Fatalf("read-only adversarial write = %+v", roResp)
	}
	if env := f.envelope("/ro"); env.Domain.State.SpacePath != "" ||
		len(f.pub.snapshotOutbox()) != 0 {
		t.Fatalf("read-only adversarial pollution: env=%+v outbox=%+v", env, f.pub.snapshotOutbox())
	}
}

func adversarialRetractionAndUTF8(t *testing.T) {
	f := newSpaceFixture(t)
	author := f.admin
	mut := domain.WriteMutation{
		Observations: []domain.Observation{
			{
				ID: "obs:r:1", SpacePath: "/ops", SourceID: "src:r:1",
				SourceKind: domain.SourceDirectRecord, Excerpt: "中文摘录：张伟可疑", Author: author,
			},
			{
				ID: "obs:r:2", SpacePath: "/ops", SourceID: "src:r:2",
				SourceKind: domain.SourceDirectRecord, Excerpt: "independent keeper", Author: author,
			},
		},
		Mentions: []domain.ScopedMention{
			{ID: "person:zhang", ObsID: "obs:r:1", EntityKind: "person", SurfaceText: "张伟"},
			{ID: "person:keeper", ObsID: "obs:r:2", EntityKind: "person", SurfaceText: "keeper"},
		},
		Claims: []domain.Claim{
			{
				ID: "claim:r:1", ObsID: "obs:r:1", Predicate: "flagged",
				ArgMentionIDs: []string{"person:zhang"}, Polarity: domain.PolarityPositive,
				Author: author,
			},
			{
				ID: "claim:r:2", ObsID: "obs:r:2", Predicate: "public_flag",
				ArgMentionIDs: []string{"person:keeper"}, Polarity: domain.PolarityPositive,
				Author: author,
			},
		},
	}
	resp := f.apply(space.ApplyMutationReq{
		SpacePath: "/ops", Catalog: f.cat, AncestorOntologies: f.layers,
		Principal: author, Summary: "retraction seed", Mutation: mut,
	})
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("retraction seed = %+v", resp)
	}
	factKey := domain.CanonicalFactKey("flagged", []string{"person:zhang"})
	env := f.envelope("/ops")
	if env.Domain.State.Receipts == nil {
		env.Domain.State.Receipts = map[string]domain.JudgmentReceipt{}
	}
	if env.Domain.State.Inquiries == nil {
		env.Domain.State.Inquiries = map[string]domain.Inquiry{}
	}
	env.Domain.State.Receipts["receipt:r"] = domain.JudgmentReceipt{
		ID: "receipt:r", Summary: "retraction dependency", DependedFactKeys: []string{factKey},
	}
	env.Domain.State.Inquiries["inquiry:r"] = domain.Inquiry{
		ID: "inquiry:r", Question: "zhang flagged?", TargetFactKey: factKey,
		Status: domain.InquiryAnswered, AnsweredByObsIDs: []string{"obs:r:1"},
	}
	f.saveEnvelope("/ops", env)
	retract := domain.WriteMutation{Tombstones: []domain.Tombstone{{
		ID: "tomb:r:1", TargetKind: domain.TargetClaim, TargetID: "claim:r:1",
		Reason: "撤回", Author: author,
	}}}
	rr := f.apply(space.ApplyMutationReq{
		SpacePath: "/ops", Catalog: f.cat, AncestorOntologies: f.layers,
		Principal: author, Summary: "retract claim", Mutation: retract,
	})
	if !rr.Accepted || rr.Result.Outcome != domain.OutcomeCommitted ||
		!slices.Contains(rr.Result.FlaggedReceiptIDs, "receipt:r") ||
		!slices.Contains(rr.Result.ReopenedInquiries, "inquiry:r") {
		t.Fatalf("retraction = %+v, want committed with flagged receipt/reopened inquiry", rr)
	}
	if countEvent(rr.Events, string(domain.EventReceiptFlagged)) != 1 ||
		countEvent(rr.Events, string(domain.EventInquiryReopened)) != 1 {
		t.Fatalf("retraction events = %+v", rr.Events)
	}
	eval := queryEvalSnapshot(t, f, "/ops")
	if domain.QueryFactStatus(*eval.Snapshot, "flagged", "person:zhang").Status == domain.StatusSupported {
		t.Fatal("retracted claim still supported")
	}
	if domain.QueryFactStatus(*eval.Snapshot, "public_flag", "person:keeper").Status != domain.StatusSupported {
		t.Fatal("independent sibling fact lost during retraction")
	}
	env = f.envelope("/ops")
	if env.Domain.State.Ledger.Observations["obs:r:1"].Excerpt != "中文摘录：张伟可疑" ||
		env.Domain.State.Ledger.Mentions["person:zhang"].SurfaceText != "张伟" {
		t.Fatalf("UTF-8 excerpt/surface mutated: %+v %+v",
			env.Domain.State.Ledger.Observations["obs:r:1"],
			env.Domain.State.Ledger.Mentions["person:zhang"])
	}
	if !env.Domain.State.Receipts["receipt:r"].NeedsReview ||
		env.Domain.State.Inquiries["inquiry:r"].Status != domain.InquiryReopenedNeedsReview {
		t.Fatalf("retraction dependencies not reconciled: %+v %+v",
			env.Domain.State.Receipts["receipt:r"], env.Domain.State.Inquiries["inquiry:r"])
	}
}

func adversarialReviewCommentGuard(t *testing.T) {
	f := newSpaceFixture(t)
	pendingID := queueReviewMutation(t, f)
	beforeReview := f.envelope("/ops")
	reviewResp, err := f.actor("/ops").ReviewPending(context.Background(), space.ReviewPendingReq{
		SpacePath: "/ops", Catalog: f.cat, AncestorOntologies: f.layers,
		Reviewer: f.reviewer, PendingID: pendingID, Approve: true, Comment: "   ",
	})
	if err != nil || reviewResp.Accepted || reviewResp.ErrorCode != "REVIEW_COMMENT_REQUIRED" {
		t.Fatalf("blank comment review = %+v err=%v, want REVIEW_COMMENT_REQUIRED", reviewResp, err)
	}
	if afterReview := f.envelope("/ops"); !reflect.DeepEqual(beforeReview, afterReview) {
		t.Fatal("blank comment review polluted pending state")
	}
}

func assertOutboxRevEpoch(t *testing.T, outbox []protocol.OutboxEnvelope, want uint64) {
	t.Helper()
	seen := map[string]int{}
	for _, env := range outbox {
		boundary := string(env.Boundary)
		if boundary != "SPACE_TO_JOURNAL" && boundary != "SPACE_TO_CATALOG" {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			t.Fatalf("decode %s payload: %v", boundary, err)
		}
		raw, ok := payload["rev_epoch"]
		if !ok {
			continue
		}
		val, ok := raw.(float64)
		if !ok || uint64(val) != want {
			t.Fatalf("%s payload = %+v, want rev_epoch %d", boundary, payload, want)
		}
		seen[boundary]++
	}
	if seen["SPACE_TO_JOURNAL"] != 1 || seen["SPACE_TO_CATALOG"] != 1 {
		t.Fatalf("outbox rev_epoch counts = %+v, want one journal + one catalog epoch %d", seen, want)
	}
}
