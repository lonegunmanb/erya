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
	"time"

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
	f.pub.setAutoDispatch(true)
	assertReadOnlyRejected(t, f)
	pendingID := queueReviewMutation(t, f)
	approvedRev := approvePendingRevision(t, f, pendingID)
	f.cat = mustSetSpaceMode(t, f.cat, f.admin, "/ops", domain.AgentModeAutopilot)
	badRev := commitBotMutationAndSeedReceipt(t, f)
	assertBotRollback(t, f, approvedRev, badRev)
}

func TestSpaceActor_ProjectionQueueDrainAndStaleEpochFence(t *testing.T) {
	f := newSpaceFixture(t)
	f.pub.setAutoDispatch(true)
	payload := applyHostProjection(t, f)
	assertProjectionAccepted(t, f, payload, 1, 1)
	assertProjectionAccepted(t, f, payload, 1, 1)
	assertProjectionAccepted(t, f, payload, 1, 1)
	assertProjectionAccepted(t, f, payload, 2, 2)
	assertStaleProjectionRejected(t, f, payload, 1)
	assertUnlinkClearsProjectionAndFlagsReceipt(t, f, payload, 3, 3)
	assertStaleProjectionRejected(t, f, payload, 2)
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
		{name: "branch_contract_queue_dedup_and_review_guard", run: adversarialQueueDedup},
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
	pub := &spacePublisher{autoDispatch: true}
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
	cat = next
	link := domain.SymlinkDef{
		LinkID:            "link:sg",
		ViaSpacePath:      "/overseas/sg",
		HostSpacePath:     "/china",
		EntityID:          "person:zhang",
		Mode:              domain.SymlinkRW,
		AllowedPredicates: []string{"public_flag"},
	}
	next, err = domain.RegisterSymlink(cat, admin, link)
	if err != nil {
		t.Fatalf("RegisterSymlink: %v", err)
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
	mu              sync.Mutex
	harness         *actorrt.MemHarness[*space.SpaceActor]
	journal         *actorrt.MemHarness[*journal.EventJournalActor]
	outbox          []protocol.OutboxEnvelope
	wakes           []protocol.WakeEnvelope
	autoDispatch    bool
	dispatchSaveErr error
}

func (p *spacePublisher) setAutoDispatch(enabled bool) {
	p.mu.Lock()
	p.autoDispatch = enabled
	p.mu.Unlock()
}

func (p *spacePublisher) failNextDispatch(err error) {
	p.mu.Lock()
	p.dispatchSaveErr = err
	p.mu.Unlock()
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

func (p *spacePublisher) PublishWake(ctx context.Context, wake protocol.WakeEnvelope) error {
	p.mu.Lock()
	p.wakes = append(p.wakes, wake)
	auto := p.autoDispatch
	failErr := p.dispatchSaveErr
	if wake.TargetActorType == "SpaceActor" && wake.TargetMethod == "DispatchProjection" && failErr != nil {
		p.dispatchSaveErr = nil
	} else {
		failErr = nil
	}
	p.mu.Unlock()
	if failErr != nil {
		p.harness.StateManager(wake.TargetActorID).FailNextSave(failErr)
	}
	if auto && wake.TargetActorType == "SpaceActor" && wake.TargetMethod == "DispatchProjection" {
		_, _ = p.harness.GetOrActivate(wake.TargetActorID).DispatchProjection(
			ctx, space.DispatchProjReq{},
		)
	}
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

func applyHostProjection(t *testing.T, f *spaceFixture) space.PendingProjPayload {
	t.Helper()
	f.pub.clear()
	author := f.admin
	mut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs:china:1", SpacePath: "/china", SourceID: "src:china:1",
			SourceKind: domain.SourceDirectRecord, Excerpt: "张伟在上海的记录", Author: author,
		}},
		Mentions: []domain.ScopedMention{{
			ID: "person:zhang", ObsID: "obs:china:1",
			EntityKind: "person", SurfaceText: "张伟",
		}},
		Claims: []domain.Claim{
			{
				ID: "claim:china:public", ObsID: "obs:china:1", Predicate: "public_flag",
				ArgMentionIDs: []string{"person:zhang"}, Polarity: domain.PolarityPositive,
				Author: author,
			},
			{
				ID: "claim:china:secret", ObsID: "obs:china:1", Predicate: "secret_flag",
				ArgMentionIDs: []string{"person:zhang"}, Polarity: domain.PolarityPositive,
				Author: author,
			},
		},
	}
	resp := f.apply(space.ApplyMutationReq{
		SpacePath:          "/china",
		Catalog:            f.cat,
		AncestorOntologies: f.layers,
		Principal:          author,
		NotifyViaSpace:     "/overseas/sg",
		NotifyLinkID:       "link:sg",
		Summary:            "project public flag",
		Mutation:           mut,
	})
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("host projection write = %+v, want committed", resp)
	}
	env := f.envelope("/china")
	if env.Control.RevisionEpoch != 1 {
		t.Fatalf("revision epoch after projection commit = %d, want 1", env.Control.RevisionEpoch)
	}
	payload, ok := env.Domain.PendingProjections["/overseas/sg"]["link:sg"]
	if !ok {
		t.Fatalf("pending projections = %+v, want /overseas/sg -> link:sg", env.Domain.PendingProjections)
	}
	if payload.LinkID != "link:sg" || payload.Epoch != 1 || len(payload.Facts) == 0 {
		t.Fatalf("pending projection = %+v, want link:sg epoch 1 with facts", payload)
	}
	for _, fact := range payload.Facts {
		if fact.Predicate != "public_flag" ||
			!slices.Contains(fact.Args, "person:zhang") ||
			!slices.Contains(fact.RootObsIDs, "obs:china:1") {
			t.Fatalf("projected fact = %+v, want public_flag(person:zhang) with root obs", fact)
		}
	}
	if len(env.Control.ProjectionQueue) != 0 {
		t.Fatalf("projection queue = %+v, want drained", env.Control.ProjectionQueue)
	}
	assertWake(t, f.pub.snapshotWakes(), "/china", "DispatchProjection", "host_mutated")
	projections := projectionEnvelopes(f.pub.snapshotOutbox())
	if len(projections) != 1 {
		t.Fatalf("projection outbox = %+v, want exactly one", projections)
	}
	wire := projections[0]
	if wire.SenderActorType != "SpaceActor" || wire.SenderActorID != "/china" ||
		wire.TargetActorType != "SpaceActor" || wire.TargetActorID != "/overseas/sg" ||
		wire.TargetMethod != "ReceiveProjection" {
		t.Fatalf("projection envelope metadata = %+v", wire)
	}
	var body space.ReceiveProjReq
	if err := json.Unmarshal(wire.Payload, &body); err != nil {
		t.Fatalf("decode projection payload: %v", err)
	}
	if body.SpacePath != "/overseas/sg" || body.LinkID != "link:sg" ||
		body.Epoch != 1 || len(body.Facts) == 0 {
		t.Fatalf("projection payload = %+v, want ReceiveProjReq for link:sg epoch 1", body)
	}
	assertOutboxRevEpoch(t, f.pub.snapshotOutbox(), 1)
	return payload
}

func assertProjectionAccepted(
	t *testing.T,
	f *spaceFixture,
	payload space.PendingProjPayload,
	reqEpoch, wantObservedEpoch uint64,
) {
	t.Helper()
	resp := receiveProjection(t, f, reqEpoch, payload.Facts, false)
	if !resp.Accepted || resp.StaleEpoch {
		t.Fatalf("ReceiveProjection(epoch=%d) = %+v, want accepted", reqEpoch, resp)
	}
	env := f.envelope("/overseas/sg")
	if env.Domain.LinkEpochs[payload.LinkID] != wantObservedEpoch {
		t.Fatalf("observed link epoch = %d, want %d", env.Domain.LinkEpochs[payload.LinkID], wantObservedEpoch)
	}
	gotFacts := env.Domain.State.SymlinkProjections[payload.LinkID]
	if !reflect.DeepEqual(gotFacts, payload.Facts) {
		t.Fatalf("projected facts = %+v, want %+v", gotFacts, payload.Facts)
	}
	if !env.Domain.State.Adjacency.BaselineCovered {
		t.Fatalf("adjacency not rebuilt with baseline coverage: %+v", env.Domain.State.Adjacency)
	}
}

func assertStaleProjectionRejected(
	t *testing.T,
	f *spaceFixture,
	payload space.PendingProjPayload,
	staleEpoch uint64,
) {
	t.Helper()
	before := f.envelope("/overseas/sg")
	outBefore := len(f.pub.snapshotOutbox())
	resp := receiveProjection(t, f, staleEpoch, payload.Facts, false)
	if resp.Accepted || !resp.StaleEpoch {
		t.Fatalf("stale projection = %+v, want Accepted=false StaleEpoch=true", resp)
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal stale response: %v", err)
	}
	if got := protocol.ClassifyAckVerdict(
		protocol.HandoffBoundary("SYMLINK_PROJECTION"), raw, nil,
	); got != protocol.AckStaleOrDeleted {
		t.Fatalf("ClassifyAckVerdict(stale) = %q, want %q", got, protocol.AckStaleOrDeleted)
	}
	after := f.envelope("/overseas/sg")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("stale projection mutated state: before=%+v after=%+v", before, after)
	}
	if len(f.pub.snapshotOutbox()) != outBefore {
		t.Fatal("stale projection staged unintended outbox")
	}
}

func assertUnlinkClearsProjectionAndFlagsReceipt(
	t *testing.T,
	f *spaceFixture,
	payload space.PendingProjPayload,
	unlinkEpoch, wantObservedEpoch uint64,
) {
	t.Helper()
	fact := payload.Facts[0]
	factKey := domain.CanonicalFactKey(fact.Predicate, fact.Args)
	env := f.envelope("/overseas/sg")
	if env.Domain.State.Receipts == nil {
		env.Domain.State.Receipts = map[string]domain.JudgmentReceipt{}
	}
	env.Domain.State.Receipts["receipt:proj"] = domain.JudgmentReceipt{
		ID:               "receipt:proj",
		Summary:          "depends on projected fact",
		DependedFactKeys: []string{factKey},
	}
	f.saveEnvelope("/overseas/sg", env)
	resp := receiveProjection(t, f, unlinkEpoch, nil, true)
	if !resp.Accepted || !slices.Contains(resp.FlaggedReceiptIDs, "receipt:proj") {
		t.Fatalf("unlink projection = %+v, want receipt flagged", resp)
	}
	env = f.envelope("/overseas/sg")
	if env.Domain.LinkEpochs[payload.LinkID] != wantObservedEpoch {
		t.Fatalf("observed link epoch after unlink = %d, want %d",
			env.Domain.LinkEpochs[payload.LinkID], wantObservedEpoch)
	}
	if _, ok := env.Domain.State.SymlinkProjections[payload.LinkID]; ok {
		t.Fatalf("unlink left projection: %+v", env.Domain.State.SymlinkProjections)
	}
	receipt := env.Domain.State.Receipts["receipt:proj"]
	if !receipt.NeedsReview {
		t.Fatalf("receipt after unlink = %+v, want NeedsReview", receipt)
	}
	eval := queryEvalSnapshot(t, f, "/overseas/sg")
	if domain.QueryFactStatus(*eval.Snapshot, fact.Predicate, fact.Args[0]).Status == domain.StatusSupported {
		t.Fatalf("projected fact still supported after unlink: %+v", eval.Snapshot.Facts)
	}
}

func receiveProjection(
	t *testing.T,
	f *spaceFixture,
	epoch uint64,
	facts []domain.BaselineFact,
	unlinked bool,
) *space.ReceiveProjResp {
	t.Helper()
	resp, err := f.actor("/overseas/sg").ReceiveProjection(context.Background(), space.ReceiveProjReq{
		SpacePath:          "/overseas/sg",
		AncestorOntologies: f.layers,
		LinkID:             "link:sg",
		Epoch:              epoch,
		Unlinked:           unlinked,
		Facts:              facts,
	})
	if err != nil {
		t.Fatalf("ReceiveProjection(epoch=%d): %v", epoch, err)
	}
	return resp
}

func projectionEnvelopes(outbox []protocol.OutboxEnvelope) []protocol.OutboxEnvelope {
	var out []protocol.OutboxEnvelope
	for _, env := range outbox {
		if string(env.Boundary) == "SYMLINK_PROJECTION" {
			out = append(out, env)
		}
	}
	return out
}

func assertWake(t *testing.T, wakes []protocol.WakeEnvelope, id, method, reason string) {
	t.Helper()
	for _, wake := range wakes {
		if wake.TargetActorType == "SpaceActor" && wake.TargetActorID == id &&
			wake.TargetMethod == method && wake.Reason == reason {
			return
		}
	}
	t.Fatalf("wakes = %+v, want SpaceActor/%s %s reason %s", wakes, id, method, reason)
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

func adversarialQueueDedup(t *testing.T) {
	f := newSpaceFixture(t)
	f.pub.setAutoDispatch(false)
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
	f.pub.clear()
	first := spaceMutationReq(
		f, "/china", "obs:qdup:1", "person:zhang", "claim:qdup:1", "public_flag",
		"张伟", "first projection", f.admin,
	)
	first.NotifyViaSpace = "/overseas/sg"
	first.NotifyLinkID = "link:sg"
	if resp := f.apply(first); !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("first projection write = %+v", resp)
	}
	second := spaceMutationReq(
		f, "/china", "obs:qdup:2", "person:other", "claim:qdup:2", "public_flag",
		"other", "second projection", f.admin,
	)
	second.NotifyViaSpace = "/overseas/sg"
	second.NotifyLinkID = "link:sg"
	if resp := f.apply(second); !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("second projection write = %+v", resp)
	}
	env := f.envelope("/china")
	if len(env.Control.ProjectionQueue) != 1 ||
		env.Control.ProjectionQueue[0] != "/overseas/sg" {
		t.Fatalf("projection queue = %+v, want single deduped via", env.Control.ProjectionQueue)
	}
	pendingFacts := env.Domain.PendingProjections["/overseas/sg"]["link:sg"].Facts
	if len(pendingFacts) != 1 || !containsProjectedFact(pendingFacts, "public_flag", "person:zhang") {
		t.Fatalf("pending projection after dedup = %+v, want link-filtered person:zhang fact", pendingFacts)
	}
	retract := domain.WriteMutation{Tombstones: []domain.Tombstone{
		{
			ID: "tomb:qdup:1", TargetKind: domain.TargetClaim, TargetID: "claim:qdup:1",
			Reason: "retract first projection fact", Author: f.admin,
		},
		{
			ID: "tomb:qdup:2", TargetKind: domain.TargetClaim, TargetID: "claim:qdup:2",
			Reason: "retract second projection fact", Author: f.admin,
		},
	}}
	retractResp := f.apply(space.ApplyMutationReq{
		SpacePath: "/china", Catalog: f.cat, AncestorOntologies: f.layers,
		Principal: f.admin, NotifyViaSpace: "/overseas/sg", NotifyLinkID: "link:sg",
		Summary: "retract queued projection facts", Mutation: retract,
	})
	if !retractResp.Accepted || retractResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("projection retraction write = %+v", retractResp)
	}
	env = f.envelope("/china")
	if len(env.Control.ProjectionQueue) != 1 ||
		env.Control.ProjectionQueue[0] != "/overseas/sg" {
		t.Fatalf("projection queue after retraction = %+v, want single deduped via",
			env.Control.ProjectionQueue)
	}
	if facts := env.Domain.PendingProjections["/overseas/sg"]["link:sg"].Facts; len(facts) != 0 {
		t.Fatalf("post-coalescing pending facts = %+v, want retracted facts removed", facts)
	}
	f.pub.clear()
	drainResp, err := f.actor("/china").DispatchProjection(
		context.Background(), space.DispatchProjReq{},
	)
	if err != nil {
		t.Fatalf("DispatchProjection manual drain: %v", err)
	}
	if drainResp == nil || !drainResp.Dispatched {
		t.Fatalf("DispatchProjection response = %+v, want dispatched", drainResp)
	}
	if env := f.envelope("/china"); len(env.Control.ProjectionQueue) != 0 {
		t.Fatalf("projection queue after drain = %+v, want empty", env.Control.ProjectionQueue)
	}
	if got := len(projectionEnvelopes(f.pub.snapshotOutbox())); got != 1 {
		t.Fatalf("projection envelopes after drain = %d, want 1", got)
	}
	if facts := f.envelope("/china").Domain.PendingProjections["/overseas/sg"]["link:sg"].Facts; len(facts) != 0 {
		t.Fatalf("dispatched pending facts = %+v, want retracted facts absent", facts)
	}
}

func containsProjectedFact(facts []domain.BaselineFact, predicate, arg string) bool {
	for _, fact := range facts {
		if fact.Predicate == predicate && slices.Contains(fact.Args, arg) {
			return true
		}
	}
	return false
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

func addHongKongLink(t *testing.T, cat domain.CatalogState, entityID string) domain.CatalogState {
	t.Helper()
	admin := spaceAdmin()
	next := mustCreateSpace(t, cat, admin, "/overseas/hk", domain.AgentModeReadOnly)
	next, err := domain.RegisterSymlink(next, admin, domain.SymlinkDef{
		LinkID:            "link:hk",
		ViaSpacePath:      "/overseas/hk",
		HostSpacePath:     "/china",
		EntityID:          entityID,
		Mode:              domain.SymlinkRW,
		AllowedPredicates: []string{"public_flag"},
	})
	if err != nil {
		t.Fatalf("RegisterSymlink(link:hk): %v", err)
	}
	return next
}

func addSecondSGSymlink(t *testing.T, cat domain.CatalogState, entityID string) domain.CatalogState {
	t.Helper()
	next, err := domain.RegisterSymlink(cat, spaceAdmin(), domain.SymlinkDef{
		LinkID:            "link:sg-other",
		ViaSpacePath:      "/overseas/sg",
		HostSpacePath:     "/china",
		EntityID:          entityID,
		Mode:              domain.SymlinkRW,
		AllowedPredicates: []string{"public_flag"},
	})
	if err != nil {
		t.Fatalf("RegisterSymlink(link:sg-other): %v", err)
	}
	return next
}

func TestSpaceActor_CoalescingDistinctLinksSameSubscriber(t *testing.T) {
	f := newSpaceFixture(t)
	f.pub.setAutoDispatch(false)
	f.cat = addSecondSGSymlink(t, f.cat, "person:other")
	first := spaceMutationReq(
		f, "/china", "obs:two:1", "person:zhang", "claim:two:1", "public_flag",
		"张伟", "first link", f.admin,
	)
	first.NotifyViaSpace = "/overseas/sg"
	first.NotifyLinkID = "link:sg"
	if resp := f.apply(first); !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("first distinct-link write = %+v", resp)
	}
	second := spaceMutationReq(
		f, "/china", "obs:two:2", "person:other", "claim:two:2", "public_flag",
		"other", "second link", f.admin,
	)
	second.NotifyViaSpace = "/overseas/sg"
	second.NotifyLinkID = "link:sg-other"
	if resp := f.apply(second); !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("second distinct-link write = %+v", resp)
	}
	env := f.envelope("/china")
	if len(env.Control.ProjectionQueue) != 2 {
		t.Fatalf("projection queue = %+v, want two entries for two dirty links",
			env.Control.ProjectionQueue)
	}
	pending := env.Domain.PendingProjections["/overseas/sg"]
	if len(pending) != 2 {
		t.Fatalf("pending projections = %+v, want both link:sg and link:sg-other", pending)
	}
	if !containsProjectedFact(pending["link:sg"].Facts, "public_flag", "person:zhang") {
		t.Fatalf("link:sg snapshot lost: %+v", pending["link:sg"])
	}
	if !containsProjectedFact(pending["link:sg-other"].Facts, "public_flag", "person:other") {
		t.Fatalf("link:sg-other snapshot lost: %+v", pending["link:sg-other"])
	}
	f.pub.clear()
	for i := 0; i < 2; i++ {
		resp, err := f.actor("/china").DispatchProjection(
			context.Background(), space.DispatchProjReq{},
		)
		if err != nil || resp == nil || !resp.Dispatched {
			t.Fatalf("DispatchProjection #%d = %+v err=%v", i+1, resp, err)
		}
	}
	if got := len(projectionEnvelopes(f.pub.snapshotOutbox())); got != 2 {
		t.Fatalf("projection outbox count = %d, want 2 (one per dirty link)", got)
	}
	finalEnv := f.envelope("/china")
	if len(finalEnv.Control.ProjectionQueue) != 0 {
		t.Fatalf("projection queue after drain = %+v, want empty", finalEnv.Control.ProjectionQueue)
	}
	finalPending := finalEnv.Domain.PendingProjections["/overseas/sg"]
	if len(finalPending) != 2 ||
		!containsProjectedFact(finalPending["link:sg"].Facts, "public_flag", "person:zhang") ||
		!containsProjectedFact(finalPending["link:sg-other"].Facts, "public_flag", "person:other") {
		t.Fatalf("dispatched snapshots = %+v, want both links preserved", finalPending)
	}
}

func TestSpaceActor_ReminderRegistrationFailurePreservesCommit(t *testing.T) {
	f := newSpaceFixture(t)
	f.pub.setAutoDispatch(false)
	schedulerErr := errors.New("transient scheduler registration failure")
	f.harness.Reminders().FailNextRegister(schedulerErr)
	first := spaceMutationReq(
		f, "/china", "obs:reg:1", "person:reg", "claim:reg:1", "public_flag",
		"重试实体", "registration failure", f.admin,
	)
	first.NotifyViaSpace = "/overseas/sg"
	first.NotifyLinkID = "link:sg"
	if resp := f.apply(first); !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("first write under scheduler failure = %+v, want committed", resp)
	}
	env := f.envelope("/china")
	if env.Control.RevisionEpoch != 1 {
		t.Fatalf("revision epoch after scheduler failure = %d, want 1", env.Control.RevisionEpoch)
	}
	if !reflect.DeepEqual(env.Control.ProjectionQueue, []string{"/overseas/sg"}) {
		t.Fatalf("projection queue after scheduler failure = %+v, want retained via",
			env.Control.ProjectionQueue)
	}
	if _, ok := env.ReminderDeadlines["space-proj-retry"]; !ok {
		t.Fatalf("reminder deadline lost after scheduler failure: %+v", env.ReminderDeadlines)
	}
	if _, ok := env.Domain.PendingProjections["/overseas/sg"]["link:sg"]; !ok {
		t.Fatalf("pending projection lost after scheduler failure: %+v", env.Domain.PendingProjections)
	}
	if f.harness.Reminders().HasReminder("SpaceActor", "/china", "space-proj-retry") {
		t.Fatal("reminder unexpectedly registered despite injected failure")
	}
	assertOutboxRevEpoch(t, f.pub.snapshotOutbox(), 1)
	second := spaceMutationReq(
		f, "/china", "obs:reg:2", "person:reg2", "claim:reg:2", "public_flag",
		"重试实体2", "second write", f.admin,
	)
	second.NotifyViaSpace = "/overseas/sg"
	second.NotifyLinkID = "link:sg"
	if resp := f.apply(second); !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("second write after scheduler recovery = %+v, want committed", resp)
	}
	env = f.envelope("/china")
	if env.Control.RevisionEpoch != 2 {
		t.Fatalf("revision epoch after second write = %d, want 2", env.Control.RevisionEpoch)
	}
	if !f.harness.Reminders().HasReminder("SpaceActor", "/china", "space-proj-retry") {
		t.Fatal("pending reminder was not re-registered by reconcileReminders")
	}
	epochs := make([]uint64, 0, 4)
	for _, wire := range f.pub.snapshotOutbox() {
		boundary := string(wire.Boundary)
		if boundary != "SPACE_TO_JOURNAL" && boundary != "SPACE_TO_CATALOG" {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(wire.Payload, &payload); err != nil {
			t.Fatalf("decode %s payload: %v", boundary, err)
		}
		raw, ok := payload["rev_epoch"]
		if !ok {
			continue
		}
		val, ok := raw.(float64)
		if !ok {
			t.Fatalf("%s rev_epoch = %T, want number", boundary, raw)
		}
		epochs = append(epochs, uint64(val))
	}
	wantEpochs := []uint64{1, 1, 2, 2}
	if !reflect.DeepEqual(epochs, wantEpochs) {
		t.Fatalf("serialized outbox epochs = %v, want %v (no duplicate revision epochs)", epochs, wantEpochs)
	}
}

func TestSpaceActor_ProjectionQueueRetryDurability(t *testing.T) {
	t.Run("initial wake failure recovers from durable retry", func(t *testing.T) {
		f := newSpaceFixture(t)
		f.pub.setAutoDispatch(true)
		f.pub.failNextDispatch(errors.New("transient dispatch save failure"))
		req := spaceMutationReq(
			f, "/china", "obs:retry:1", "person:retry", "claim:retry:1", "public_flag",
			"重试实体", "初始入队重试", f.admin,
		)
		req.NotifyViaSpace = "/overseas/sg"
		req.NotifyLinkID = "link:sg"
		resp := f.apply(req)
		if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
			t.Fatalf("host projection write = %+v, want committed", resp)
		}
		env := f.envelope("/china")
		if !reflect.DeepEqual(env.Control.ProjectionQueue, []string{"/overseas/sg"}) {
			t.Fatalf("projection queue = %+v, want pending /overseas/sg", env.Control.ProjectionQueue)
		}
		if _, ok := env.ReminderDeadlines["space-proj-retry"]; !ok {
			t.Fatalf("reminder deadlines = %+v, want persisted space-proj-retry", env.ReminderDeadlines)
		}
		if !f.harness.Reminders().HasReminder("SpaceActor", "/china", "space-proj-retry") {
			t.Fatal("initial enqueue did not register durable retry reminder")
		}
		if got := len(projectionEnvelopes(f.pub.snapshotOutbox())); got != 0 {
			t.Fatalf("projection envelopes after failed wake = %d, want 0", got)
		}
		f.pub.clear()
		env.ReminderDeadlines["space-proj-retry"] = time.Now().Add(-time.Second).UnixNano()
		f.saveEnvelope("/china", env)
		f.harness.SimulateDeactivate("/china")
		if err := f.harness.FireReminder("/china", "space-proj-retry"); err != nil {
			t.Fatalf("FireReminder(space-proj-retry): %v", err)
		}
		env = f.envelope("/china")
		if len(env.Control.ProjectionQueue) != 0 {
			t.Fatalf("projection queue after retry = %+v, want drained", env.Control.ProjectionQueue)
		}
		if _, ok := env.ReminderDeadlines["space-proj-retry"]; ok {
			t.Fatalf("reminder deadlines after drain = %+v, want cleared", env.ReminderDeadlines)
		}
		if f.harness.Reminders().HasReminder("SpaceActor", "/china", "space-proj-retry") {
			t.Fatal("space-proj-retry still registered after queue drain")
		}
		if got := len(projectionEnvelopes(f.pub.snapshotOutbox())); got != 1 {
			t.Fatalf("projection envelopes after retry = %d, want 1", got)
		}
	})
	t.Run("tail subscriber retry survives transient failure", func(t *testing.T) {
		f := newSpaceFixture(t)
		f.cat = addHongKongLink(t, f.cat, "person:other")
		f.pub.setAutoDispatch(false)
		first := spaceMutationReq(
			f, "/china", "obs:tail:1", "person:zhang", "claim:tail:1", "public_flag",
			"张伟", "first via", f.admin,
		)
		first.NotifyViaSpace = "/overseas/sg"
		first.NotifyLinkID = "link:sg"
		if resp := f.apply(first); !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
			t.Fatalf("first projection write = %+v", resp)
		}
		second := spaceMutationReq(
			f, "/china", "obs:tail:2", "person:other", "claim:tail:2", "public_flag",
			"other", "second via", f.admin,
		)
		second.NotifyViaSpace = "/overseas/hk"
		second.NotifyLinkID = "link:hk"
		if resp := f.apply(second); !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
			t.Fatalf("second projection write = %+v", resp)
		}
		env := f.envelope("/china")
		if !reflect.DeepEqual(env.Control.ProjectionQueue, []string{"/overseas/sg", "/overseas/hk"}) {
			t.Fatalf("projection queue = %+v, want both vias", env.Control.ProjectionQueue)
		}
		if _, ok := env.ReminderDeadlines["space-proj-retry"]; !ok {
			t.Fatalf("reminder deadlines = %+v, want persisted retry", env.ReminderDeadlines)
		}
		f.pub.clear()
		if _, err := f.actor("/china").DispatchProjection(
			context.Background(), space.DispatchProjReq{},
		); err != nil {
			t.Fatalf("first DispatchProjection: %v", err)
		}
		env = f.envelope("/china")
		if !reflect.DeepEqual(env.Control.ProjectionQueue, []string{"/overseas/hk"}) {
			t.Fatalf("projection queue after head pop = %+v, want tail /overseas/hk",
				env.Control.ProjectionQueue)
		}
		if _, ok := env.ReminderDeadlines["space-proj-retry"]; !ok {
			t.Fatalf("reminder deadline cleared while tail queued: %+v", env.ReminderDeadlines)
		}
		if !f.harness.Reminders().HasReminder("SpaceActor", "/china", "space-proj-retry") {
			t.Fatal("reminder unregistered while tail queued")
		}
		sentinel := errors.New("transient tail dispatch failure")
		f.harness.StateManager("/china").FailNextSave(sentinel)
		if _, err := f.actor("/china").DispatchProjection(
			context.Background(), space.DispatchProjReq{},
		); !errors.Is(err, sentinel) {
			t.Fatalf("second DispatchProjection err = %v, want %v", err, sentinel)
		}
		env = f.envelope("/china")
		if !reflect.DeepEqual(env.Control.ProjectionQueue, []string{"/overseas/hk"}) {
			t.Fatalf("projection queue after failed tail dispatch = %+v, want tail retained",
				env.Control.ProjectionQueue)
		}
		if _, ok := env.ReminderDeadlines["space-proj-retry"]; !ok {
			t.Fatalf("reminder deadline lost after failed tail dispatch: %+v", env.ReminderDeadlines)
		}
		env.ReminderDeadlines["space-proj-retry"] = time.Now().Add(-time.Second).UnixNano()
		f.saveEnvelope("/china", env)
		f.harness.SimulateDeactivate("/china")
		if err := f.harness.FireReminder("/china", "space-proj-retry"); err != nil {
			t.Fatalf("FireReminder(tail retry): %v", err)
		}
		env = f.envelope("/china")
		if len(env.Control.ProjectionQueue) != 0 {
			t.Fatalf("projection queue after tail retry = %+v, want drained", env.Control.ProjectionQueue)
		}
		if _, ok := env.ReminderDeadlines["space-proj-retry"]; ok {
			t.Fatalf("reminder deadlines after tail drain = %+v, want cleared", env.ReminderDeadlines)
		}
		if f.harness.Reminders().HasReminder("SpaceActor", "/china", "space-proj-retry") {
			t.Fatal("space-proj-retry still registered after tail drain")
		}
		if got := len(projectionEnvelopes(f.pub.snapshotOutbox())); got != 2 {
			t.Fatalf("projection envelopes after tail drain = %d, want 2", got)
		}
	})
}

func TestSpaceActor_UnlinkEpochFenceTombstone(t *testing.T) {
	f := newSpaceFixture(t)
	first := receiveProjection(t, f, 2, nil, true)
	if !first.Accepted {
		t.Fatalf("unlink projection = %+v, want accepted", first)
	}
	lateSame := receiveProjection(t, f, 2, []domain.BaselineFact{{
		Predicate: "public_flag", Args: []string{"person:zhang"},
	}}, false)
	if lateSame.Accepted || !lateSame.StaleEpoch {
		t.Fatalf("same-epoch post-unlink projection = %+v, want stale rejection", lateSame)
	}
	lateNewer := receiveProjection(t, f, 3, []domain.BaselineFact{{
		Predicate: "public_flag", Args: []string{"person:zhang"},
	}}, false)
	if lateNewer.Accepted || !lateNewer.StaleEpoch {
		t.Fatalf("newer non-unlink projection = %+v, want stale rejection", lateNewer)
	}
	env := f.envelope("/overseas/sg")
	if _, ok := env.Domain.State.SymlinkProjections["link:sg"]; ok {
		t.Fatalf("unlink tombstone resurrected projection: %+v", env.Domain.State.SymlinkProjections)
	}
}
