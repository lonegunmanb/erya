package actorrt_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dapr/go-sdk/actor"

	_ "github.com/dapr/go-sdk/actor/codec/impl"
	"github.com/dapr/go-sdk/actor/state"
	daprclient "github.com/dapr/go-sdk/client"

	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const testActorType = "test-actor"

type testCtrl struct {
	Counter int               `json:"counter"`
	Tags    map[string]string `json:"tags"`
}

type testDom struct {
	Note string `json:"note"`
}

type cloneableCtrl struct {
	Counter int
	Tags    map[string]string
}

func (c cloneableCtrl) Clone() cloneableCtrl {
	out := c
	out.Tags = make(map[string]string, len(c.Tags))
	for k, v := range c.Tags {
		out.Tags[k] = v
	}
	return out
}

type testActor struct {
	actor.ServerImplBaseCtx
	actorType     string
	reminderCalls []string
}

type plainActor struct {
	actor.ServerImplBaseCtx
}

func (p *plainActor) Type() string { return "plain" }

func (a *testActor) Type() string {
	return a.actorType
}

func (a *testActor) ReminderCall(reminderName string, _ []byte, _, _ string) {
	a.reminderCalls = append(a.reminderCalls, reminderName)
}

type testPublisher struct {
	mu        sync.Mutex
	published []protocol.OutboxEnvelope
	wakes     []protocol.WakeEnvelope
	onPublish func(protocol.OutboxEnvelope)
}

func (p *testPublisher) PublishOutbox(_ context.Context, env protocol.OutboxEnvelope) error {
	p.mu.Lock()
	p.published = append(p.published, env)
	p.mu.Unlock()
	if p.onPublish != nil {
		p.onPublish(env)
	}
	return nil
}

func (p *testPublisher) PublishWake(_ context.Context, wake protocol.WakeEnvelope) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.wakes = append(p.wakes, wake)
	return nil
}

func (p *testPublisher) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.published)
}

func initCtrl() testCtrl {
	return testCtrl{Counter: 0, Tags: map[string]string{}}
}

func initDom() testDom {
	return testDom{Note: "init"}
}

func repairCtrl(ctrl *testCtrl) {
	if ctrl.Tags == nil {
		ctrl.Tags = map[string]string{}
	}
}

func TestActorRuntime_SaveFailureFlushesStagedDirtyState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	harness := actorrt.NewMemHarness(func() *testActor { return &testActor{actorType: testActorType} })
	sm := harness.StateManager("a1")

	saveErr := errors.New("simulated save failure")
	var capturedErr error
	afterSaveErrorCalls := 0
	rt := actorrt.NewRuntime(actorrt.Config[testCtrl, testDom]{
		ActorType:     testActorType,
		RepairControl: repairCtrl,
		AfterSaveError: func(_ context.Context, _ *actorrt.PersistedEnvelope[testCtrl, testDom], err error) {
			afterSaveErrorCalls++
			capturedErr = err
		},
	})

	env, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
	if err != nil {
		t.Fatalf("LoadEnvelope fresh: %v", err)
	}
	env.Control.Counter = 1
	if err := rt.SaveAtomic(ctx, sm, "a1", "Inc", env); err != nil {
		t.Fatalf("SaveAtomic first: %v", err)
	}
	if sm.SaveCount() != 1 {
		t.Fatalf("SaveCount = %d, want 1", sm.SaveCount())
	}

	env, err = rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
	if err != nil {
		t.Fatalf("LoadEnvelope second: %v", err)
	}
	env.Control.Counter = 2
	sm.FailNextSave(saveErr)
	if err := rt.SaveAtomic(ctx, sm, "a1", "Inc", env); !errors.Is(err, saveErr) {
		t.Fatalf("SaveAtomic error = %v, want %v", err, saveErr)
	}
	if sm.SaveCount() != 1 {
		t.Fatalf("SaveCount after failure = %d, want 1", sm.SaveCount())
	}
	if afterSaveErrorCalls != 1 || !errors.Is(capturedErr, saveErr) {
		t.Fatalf("AfterSaveError calls=%d err=%v", afterSaveErrorCalls, capturedErr)
	}

	reloaded, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
	if err != nil {
		t.Fatalf("LoadEnvelope after failure: %v", err)
	}
	if reloaded.Control.Counter != 1 {
		t.Fatalf("reloaded counter = %d, want committed 1 (staged dirty state must be flushed)", reloaded.Control.Counter)
	}
}

func TestActorRuntime_FlushRegistersAckReminderBeforePublish(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sched := actorrt.NewMemReminderScheduler()
	var sawReminder atomic.Bool
	pub := &testPublisher{
		onPublish: func(env protocol.OutboxEnvelope) {
			if sched.HasReminder(testActorType, env.SenderActorID, "ack-retry") {
				sawReminder.Store(true)
			}
		},
	}
	rt := actorrt.NewRuntime(actorrt.Config[testCtrl, testDom]{
		ActorType:         testActorType,
		Boundary:          protocol.BoundarySpaceToJournal,
		AckReminderName:   "ack-retry",
		AckRetryPeriod:    time.Second,
		ReminderScheduler: sched,
		RelayPublisher:    pub,
		RepairControl:     repairCtrl,
	})
	harness := actorrt.NewMemHarness(func() *testActor { return &testActor{actorType: testActorType} })
	sm := harness.StateManager("a1")

	env, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
	if err != nil {
		t.Fatalf("LoadEnvelope: %v", err)
	}
	if err := rt.StageOutbox(&env, "a1", protocol.BoundarySpaceToJournal, "journal", "j1", "Apply", map[string]int{"n": 1}); err != nil {
		t.Fatalf("StageOutbox 1: %v", err)
	}
	if err := rt.StageOutbox(&env, "a1", protocol.BoundarySpaceToJournal, "journal", "j1", "Apply", map[string]int{"n": 2}); err != nil {
		t.Fatalf("StageOutbox 2: %v", err)
	}
	if err := rt.SaveAtomic(ctx, sm, "a1", "Emit", env); err != nil {
		t.Fatalf("SaveAtomic: %v", err)
	}
	if len(env.Outbox) != 2 {
		t.Fatalf("Outbox len = %d, want 2", len(env.Outbox))
	}
	firstID, secondID := env.Outbox[0].MessageID, env.Outbox[1].MessageID

	turnMu := &sync.Mutex{}
	if err := rt.FlushHeadOutbox(ctx, turnMu, sm, "a1", initCtrl, initDom); err != nil {
		t.Fatalf("FlushHeadOutbox: %v", err)
	}
	if pub.count() != 1 {
		t.Fatalf("published = %d, want 1 (only head)", pub.count())
	}
	if !sched.HasReminder(testActorType, "a1", "ack-retry") {
		t.Fatalf("ack reminder must be registered before publish")
	}
	if !sawReminder.Load() {
		t.Fatalf("reminder was not visible at PublishOutbox time")
	}

	resp, err := rt.AckOutbox(ctx, turnMu, sm, "a1", initCtrl, initDom, &protocol.AckOutboxReq{
		MessageID: firstID,
		Verdict:   protocol.AckAccepted,
	})
	if err != nil {
		t.Fatalf("AckOutbox head: %v", err)
	}
	if !resp.Cleared || resp.Empty {
		t.Fatalf("AckOutbox head resp = %+v, want Cleared=true Empty=false", resp)
	}
	if pub.count() != 2 {
		t.Fatalf("published = %d, want 2 (next head advanced)", pub.count())
	}
	if !sched.HasReminder(testActorType, "a1", "ack-retry") {
		t.Fatalf("reminder must remain while second item pending")
	}

	resp, err = rt.AckOutbox(ctx, turnMu, sm, "a1", initCtrl, initDom, &protocol.AckOutboxReq{
		MessageID: secondID,
		Verdict:   protocol.AckAccepted,
	})
	if err != nil {
		t.Fatalf("AckOutbox second: %v", err)
	}
	if !resp.Cleared || !resp.Empty {
		t.Fatalf("AckOutbox second resp = %+v, want Cleared=true Empty=true", resp)
	}
	if sched.HasReminder(testActorType, "a1", "ack-retry") {
		t.Fatalf("reminder must be unregistered when outbox drains")
	}
	if len(sched.ListReminders(testActorType, "a1")) != 0 {
		t.Fatalf("ListReminders = %v, want empty", sched.ListReminders(testActorType, "a1"))
	}
}

func TestActorRuntime_SimulateDeactivateAndNilMapRepair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	harness := actorrt.NewMemHarness(func() *testActor { return &testActor{actorType: testActorType} })
	inst := harness.GetOrActivate("a1")
	if inst.ID() != "a1" {
		t.Fatalf("ID = %q, want a1", inst.ID())
	}
	if harness.GetOrActivate("a1") != inst {
		t.Fatalf("GetOrActivate should return active cached actor instance")
	}
	sm := harness.StateManager("a1")

	rt := actorrt.NewRuntime(actorrt.Config[testCtrl, testDom]{
		ActorType:     testActorType,
		RepairControl: repairCtrl,
	})
	env, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
	if err != nil {
		t.Fatalf("LoadEnvelope: %v", err)
	}
	env.Control.Counter = 7
	env.Control.Tags["k"] = "v"
	if err := rt.SaveAtomic(ctx, sm, "a1", "Init", env); err != nil {
		t.Fatalf("SaveAtomic: %v", err)
	}

	// Simulate JSON null overwriting the control map.
	if err := sm.Set(ctx, actorrt.KeyActorEnvelope, actorrt.PersistedEnvelope[testCtrl, testDom]{
		Control: testCtrl{Counter: 9, Tags: nil},
		Domain:  testDom{Note: "x"},
	}); err != nil {
		t.Fatalf("Set null-map envelope: %v", err)
	}
	if err := sm.Save(ctx); err != nil {
		t.Fatalf("Save null-map envelope: %v", err)
	}
	repaired, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
	if err != nil {
		t.Fatalf("LoadEnvelope repaired: %v", err)
	}
	if repaired.Control.Tags == nil {
		t.Fatalf("RepairControl must restore non-nil map after JSON null")
	}
	if repaired.Control.Counter != 9 {
		t.Fatalf("counter = %d, want 9", repaired.Control.Counter)
	}

	harness.SimulateDeactivate("a1")
	if harness.StateManager("a1") != sm {
		t.Fatalf("SimulateDeactivate must preserve underlying state manager")
	}
	reactivated := harness.GetOrActivate("a1")
	if reactivated == inst {
		t.Fatalf("SimulateDeactivate must discard active actor instance")
	}
	recovered, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
	if err != nil {
		t.Fatalf("LoadEnvelope cold recovery: %v", err)
	}
	if recovered.Control.Counter != 9 || recovered.Control.Tags == nil || recovered.Domain.Note != "x" {
		t.Fatalf("cold recovery lost state: %+v", recovered)
	}

	skipRT := actorrt.NewRuntime(actorrt.Config[testCtrl, testDom]{
		ActorType:         testActorType,
		SkipUnchangedSave: true,
		RepairControl:     repairCtrl,
	})
	env2, err := skipRT.LoadEnvelope(ctx, sm, initCtrl, initDom)
	if err != nil {
		t.Fatalf("LoadEnvelope skip: %v", err)
	}
	before := sm.SaveCount()
	if err := skipRT.SaveAtomic(ctx, sm, "a1", "Noop", env2); err != nil {
		t.Fatalf("SaveAtomic unchanged: %v", err)
	}
	if sm.SaveCount() != before {
		t.Fatalf("unchanged save incremented SaveCount: %d -> %d", before, sm.SaveCount())
	}
	env2.Control.Counter = 10
	if err := skipRT.SaveAtomic(ctx, sm, "a1", "Changed", env2); err != nil {
		t.Fatalf("SaveAtomic changed: %v", err)
	}
	if sm.SaveCount() != before+1 {
		t.Fatalf("changed save did not increment SaveCount: %d -> %d", before, sm.SaveCount())
	}
}

func TestActorRuntime_Adversarial(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		fn   func(t *testing.T)
	}{
		{
			name: "nil and empty ack requests are no-ops",
			fn: func(t *testing.T) {
				ctx := context.Background()
				harness := actorrt.NewMemHarness(func() *testActor { return &testActor{actorType: testActorType} })
				sm := harness.StateManager("a1")
				rt := actorrt.NewRuntime(actorrt.Config[testCtrl, testDom]{
					ActorType: testActorType,
					Boundary:  protocol.BoundarySpaceToJournal,
				})
				turnMu := &sync.Mutex{}
				for _, req := range []*protocol.AckOutboxReq{nil, {MessageID: ""}} {
					resp, err := rt.AckOutbox(ctx, turnMu, sm, "a1", initCtrl, initDom, req)
					if err != nil {
						t.Fatalf("AckOutbox(%v): %v", req, err)
					}
					if resp == nil || resp.Cleared || resp.Empty {
						t.Fatalf("AckOutbox(%v) resp = %+v, want zero resp", req, resp)
					}
				}
			},
		},
		{
			name: "duplicate and unknown ack ids are idempotent",
			fn: func(t *testing.T) {
				ctx := context.Background()
				harness := actorrt.NewMemHarness(func() *testActor { return &testActor{actorType: testActorType} })
				sm := harness.StateManager("a1")
				rt := actorrt.NewRuntime(actorrt.Config[testCtrl, testDom]{
					ActorType: testActorType,
					Boundary:  protocol.BoundarySpaceToJournal,
				})
				env, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
				if err != nil {
					t.Fatalf("LoadEnvelope: %v", err)
				}
				if err := rt.StageOutbox(&env, "a1", protocol.BoundarySpaceToJournal, "journal", "j1", "Apply", map[string]int{"n": 1}); err != nil {
					t.Fatalf("StageOutbox: %v", err)
				}
				if err := rt.SaveAtomic(ctx, sm, "a1", "Emit", env); err != nil {
					t.Fatalf("SaveAtomic: %v", err)
				}
				msgID := env.Outbox[0].MessageID
				turnMu := &sync.Mutex{}
				resp, err := rt.AckOutbox(ctx, turnMu, sm, "a1", initCtrl, initDom, &protocol.AckOutboxReq{MessageID: "unknown-id", Verdict: protocol.AckAccepted})
				if err != nil {
					t.Fatalf("AckOutbox unknown: %v", err)
				}
				if resp.Cleared || resp.Empty {
					t.Fatalf("unknown ack resp = %+v, want Cleared=false Empty=false", resp)
				}
				resp, err = rt.AckOutbox(ctx, turnMu, sm, "a1", initCtrl, initDom, &protocol.AckOutboxReq{MessageID: msgID, Verdict: protocol.AckAccepted})
				if err != nil || !resp.Cleared || !resp.Empty {
					t.Fatalf("first ack resp=%+v err=%v", resp, err)
				}
				resp, err = rt.AckOutbox(ctx, turnMu, sm, "a1", initCtrl, initDom, &protocol.AckOutboxReq{MessageID: msgID, Verdict: protocol.AckAccepted})
				if err != nil {
					t.Fatalf("duplicate ack: %v", err)
				}
				if resp.Cleared || !resp.Empty {
					t.Fatalf("duplicate ack resp = %+v, want Cleared=false Empty=true", resp)
				}
			},
		},
		{
			name: "before save error rolls back staged state",
			fn: func(t *testing.T) {
				ctx := context.Background()
				harness := actorrt.NewMemHarness(func() *testActor { return &testActor{actorType: testActorType} })
				sm := harness.StateManager("a1")
				base := actorrt.Config[testCtrl, testDom]{ActorType: testActorType}
				rt := actorrt.NewRuntime(base)
				env, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
				if err != nil {
					t.Fatalf("LoadEnvelope: %v", err)
				}
				env.Control.Counter = 1
				if err := rt.SaveAtomic(ctx, sm, "a1", "Init", env); err != nil {
					t.Fatalf("SaveAtomic: %v", err)
				}
				afterErr := false
				guarded := actorrt.NewRuntime(actorrt.Config[testCtrl, testDom]{
					ActorType: testActorType,
					BeforeSave: func(_ context.Context, _ *actorrt.PersistedEnvelope[testCtrl, testDom]) error {
						return fmt.Errorf("guard: %w", actorrt.ErrGuardRejected)
					},
					AfterSaveError: func(context.Context, *actorrt.PersistedEnvelope[testCtrl, testDom], error) {
						afterErr = true
					},
				})
				stale, err := guarded.LoadEnvelope(ctx, sm, initCtrl, initDom)
				if err != nil {
					t.Fatalf("guarded LoadEnvelope: %v", err)
				}
				if stale.Control.Counter != 1 {
					t.Fatalf("stale counter = %d, want 1", stale.Control.Counter)
				}
				stale.Control.Counter = 99
				err = guarded.SaveAtomic(ctx, sm, "a1", "Blocked", stale)
				if !errors.Is(err, actorrt.ErrGuardRejected) {
					t.Fatalf("SaveAtomic err = %v, want ErrGuardRejected", err)
				}
				if !afterErr {
					t.Fatalf("AfterSaveError was not invoked")
				}
				reloaded, err := guarded.LoadEnvelope(ctx, sm, initCtrl, initDom)
				if err != nil {
					t.Fatalf("reload: %v", err)
				}
				if reloaded.Control.Counter != 1 {
					t.Fatalf("counter after rollback = %d, want 1", reloaded.Control.Counter)
				}
				if actorrt.ErrBranchContractViolation == nil || actorrt.ErrUndeclaredOutcome == nil ||
					errors.Is(actorrt.ErrBranchContractViolation, actorrt.ErrUndeclaredOutcome) {
					t.Fatalf("sentinels must be distinct non-nil errors")
				}
			},
		},
		{
			name: "transform outgoing refreshes payload with latest control",
			fn: func(t *testing.T) {
				ctx := context.Background()
				harness := actorrt.NewMemHarness(func() *testActor { return &testActor{actorType: testActorType} })
				sm := harness.StateManager("a1")
				pub := &testPublisher{}
				rt := actorrt.NewRuntime(actorrt.Config[testCtrl, testDom]{
					ActorType:      testActorType,
					Boundary:       protocol.BoundarySpaceToJournal,
					RelayPublisher: pub,
					TransformOutgoing: func(ctrl testCtrl, _ testDom, env protocol.OutboxEnvelope) protocol.OutboxEnvelope {
						raw, _ := json.Marshal(ctrl)
						env.Payload = raw
						return env
					},
					RepairControl: repairCtrl,
				})
				env, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
				if err != nil {
					t.Fatalf("LoadEnvelope: %v", err)
				}
				env.Control.Counter = 5
				if err := rt.StageOutbox(&env, "a1", protocol.BoundarySpaceToJournal, "journal", "j1", "Apply", map[string]int{"stale": 1}); err != nil {
					t.Fatalf("StageOutbox: %v", err)
				}
				if err := rt.SaveAtomic(ctx, sm, "a1", "Emit", env); err != nil {
					t.Fatalf("SaveAtomic: %v", err)
				}
				turnMu := &sync.Mutex{}
				if err := rt.FlushHeadOutbox(ctx, turnMu, sm, "a1", initCtrl, initDom); err != nil {
					t.Fatalf("FlushHeadOutbox: %v", err)
				}
				pub.mu.Lock()
				if len(pub.published) != 1 {
					pub.mu.Unlock()
					t.Fatalf("published = %d, want 1", len(pub.published))
				}
				payload := slices.Clone(pub.published[0].Payload)
				pub.mu.Unlock()
				var got testCtrl
				if err := json.Unmarshal(payload, &got); err != nil {
					t.Fatalf("unmarshal refreshed payload: %v", err)
				}
				if got.Counter != 5 {
					t.Fatalf("refreshed payload counter = %d, want 5", got.Counter)
				}
			},
		},
		{
			name: "unknown boundary fails closed",
			fn: func(t *testing.T) {
				ctx := context.Background()
				harness := actorrt.NewMemHarness(func() *testActor { return &testActor{actorType: testActorType} })
				sm := harness.StateManager("a1")
				rt := actorrt.NewRuntime(actorrt.Config[testCtrl, testDom]{
					ActorType: testActorType,
					Boundary:  protocol.HandoffBoundary("unknown-boundary"),
				})
				turnMu := &sync.Mutex{}
				_, err := rt.AckOutbox(ctx, turnMu, sm, "a1", initCtrl, initDom, &protocol.AckOutboxReq{
					MessageID: "m1",
					Verdict:   protocol.AckAccepted,
				})
				if err == nil {
					t.Fatalf("unknown boundary must return error")
				}
			},
		},
		{
			name: "retryable ack keeps item and re-registers reminder",
			fn: func(t *testing.T) {
				ctx := context.Background()
				harness := actorrt.NewMemHarness(func() *testActor { return &testActor{actorType: testActorType} })
				sm := harness.StateManager("a1")
				sched := actorrt.NewMemReminderScheduler()
				pub := &testPublisher{}
				rt := actorrt.NewRuntime(actorrt.Config[testCtrl, testDom]{
					ActorType:         testActorType,
					Boundary:          protocol.BoundarySpaceToJournal,
					AckReminderName:   "ack-retry",
					ReminderScheduler: sched,
					RelayPublisher:    pub,
					RepairControl:     repairCtrl,
				})
				env, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
				if err != nil {
					t.Fatalf("LoadEnvelope: %v", err)
				}
				if err := rt.StageOutbox(&env, "a1", protocol.BoundarySpaceToJournal, "journal", "j1", "Apply", map[string]int{"n": 1}); err != nil {
					t.Fatalf("StageOutbox: %v", err)
				}
				if err := rt.SaveAtomic(ctx, sm, "a1", "Emit", env); err != nil {
					t.Fatalf("SaveAtomic: %v", err)
				}
				turnMu := &sync.Mutex{}
				if err := rt.FlushHeadOutbox(ctx, turnMu, sm, "a1", initCtrl, initDom); err != nil {
					t.Fatalf("FlushHeadOutbox: %v", err)
				}
				resp, err := rt.AckOutbox(ctx, turnMu, sm, "a1", initCtrl, initDom, &protocol.AckOutboxReq{
					MessageID: env.Outbox[0].MessageID,
					Verdict:   protocol.AckRetryableError,
				})
				if err != nil {
					t.Fatalf("AckOutbox retryable: %v", err)
				}
				if resp.Cleared || resp.Empty {
					t.Fatalf("retryable resp = %+v, want Cleared=false Empty=false", resp)
				}
				if !sched.HasReminder(testActorType, "a1", "ack-retry") {
					t.Fatalf("retryable ack must keep ack reminder registered")
				}
				after, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
				if err != nil {
					t.Fatalf("reload: %v", err)
				}
				if len(after.Outbox) != 1 {
					t.Fatalf("outbox len = %d, want 1 after retryable ack", len(after.Outbox))
				}
			},
		},
		{
			name: "config accessor and publish wake",
			fn: func(t *testing.T) {
				ctx := context.Background()
				pub := &testPublisher{}
				rt := actorrt.NewRuntime(actorrt.Config[testCtrl, testDom]{
					ActorType:      testActorType,
					RelayPublisher: pub,
				})
				if got := rt.Config(); got.ActorType != testActorType {
					t.Fatalf("Config().ActorType = %q, want %q", got.ActorType, testActorType)
				}
				rt.PublishWake(ctx, "a1", "Tick", "due")
				pub.mu.Lock()
				if len(pub.wakes) != 1 {
					pub.mu.Unlock()
					t.Fatalf("wakes = %d, want 1", len(pub.wakes))
				}
				wake := pub.wakes[0]
				pub.mu.Unlock()
				if wake.TargetActorType != testActorType || wake.TargetActorID != "a1" ||
					wake.TargetMethod != "Tick" || wake.Reason != "due" {
					t.Fatalf("wake = %+v", wake)
				}
				noPub := actorrt.NewRuntime(actorrt.Config[testCtrl, testDom]{ActorType: testActorType})
				noPub.PublishWake(ctx, "a1", "Tick", "due")
			},
		},
		{
			name: "container pure functions never mutate input",
			fn: func(t *testing.T) {
				set := []int{3, 1, 2}
				if !actorrt.SetHas(set, 2) || actorrt.SetLen(set) != 3 || actorrt.SetPeek(set) != 3 {
					t.Fatalf("set queries failed")
				}
				if got := actorrt.SetPeek([]int{}); got != 0 {
					t.Fatalf("SetPeek empty = %d, want 0", got)
				}
				ins := actorrt.SetInsert(set, 4)
				if !reflect.DeepEqual(ins, []int{1, 2, 3, 4}) || !reflect.DeepEqual(set, []int{3, 1, 2}) {
					t.Fatalf("SetInsert ins=%v orig=%v", ins, set)
				}
				if dup := actorrt.SetInsert(set, 2); !reflect.DeepEqual(dup, []int{1, 2, 3}) {
					t.Fatalf("SetInsert dedup = %v", dup)
				}
				rem := actorrt.SetRemove(set, 1)
				if !reflect.DeepEqual(rem, []int{3, 2}) || !reflect.DeepEqual(set, []int{3, 1, 2}) {
					t.Fatalf("SetRemove rem=%v orig=%v", rem, set)
				}

				seq := []string{"b", "a"}
				if actorrt.SeqLen(seq) != 2 || !actorrt.SeqHas(seq, "a") || actorrt.SeqHead(seq) != "b" {
					t.Fatalf("seq queries failed")
				}
				if actorrt.SeqHead([]string{}) != "" {
					t.Fatalf("SeqHead empty must be zero value")
				}
				if tail := actorrt.SeqTail(seq); !reflect.DeepEqual(tail, []string{"a"}) || !reflect.DeepEqual(seq, []string{"b", "a"}) {
					t.Fatalf("SeqTail tail=%v orig=%v", tail, seq)
				}
				if actorrt.SeqTail([]string{"x"}) != nil {
					t.Fatalf("SeqTail singleton must be nil")
				}
				if app := actorrt.SeqAppend(seq, "c"); !reflect.DeepEqual(app, []string{"b", "a", "c"}) || !reflect.DeepEqual(seq, []string{"b", "a"}) {
					t.Fatalf("SeqAppend app=%v orig=%v", app, seq)
				}
				if pre := actorrt.SeqPrepend("z", seq); !reflect.DeepEqual(pre, []string{"z", "b", "a"}) || !reflect.DeepEqual(seq, []string{"b", "a"}) {
					t.Fatalf("SeqPrepend pre=%v orig=%v", pre, seq)
				}
				dups := []string{"a", "b", "a"}
				if removed := actorrt.SeqRemove(dups, "a"); !reflect.DeepEqual(removed, []string{"b"}) || !reflect.DeepEqual(dups, []string{"a", "b", "a"}) {
					t.Fatalf("SeqRemove removed=%v orig=%v", removed, dups)
				}

				m := map[string]int{"a": 1}
				m2 := actorrt.MapSet(m, "b", 2)
				if !reflect.DeepEqual(m, map[string]int{"a": 1}) || actorrt.MapGet(m2, "b") != 2 || actorrt.MapGet(map[string]int(nil), "x") != 0 {
					t.Fatalf("MapSet/MapGet mutation or lookup failure: orig=%v new=%v", m, m2)
				}
				if actorrt.SortedKeys(map[string]int{}) != nil {
					t.Fatalf("SortedKeys empty must be nil")
				}
				if keys := actorrt.SortedKeys(map[string]int{"c": 1, "a": 2, "b": 3}); !reflect.DeepEqual(keys, []string{"a", "b", "c"}) {
					t.Fatalf("SortedKeys = %v", keys)
				}

				src := cloneableCtrl{Counter: 1, Tags: map[string]string{"k": "v"}}
				cloned, err := actorrt.CloneDomain(src)
				if err != nil {
					t.Fatalf("CloneDomain method: %v", err)
				}
				cloned.Tags["k"] = "changed"
				if src.Tags["k"] != "v" {
					t.Fatalf("CloneDomain method must deep copy")
				}
				jsonCloned, err := actorrt.CloneDomain(testCtrl{Counter: 2, Tags: map[string]string{"a": "b"}})
				if err != nil || jsonCloned.Counter != 2 || jsonCloned.Tags["a"] != "b" {
					t.Fatalf("CloneDomain JSON = %+v err=%v", jsonCloned, err)
				}
			},
		},
		{
			name: "multiple actor ids run concurrent turns safely",
			fn: func(t *testing.T) {
				ctx := context.Background()
				const actors = 4
				const rounds = 20
				var wg sync.WaitGroup
				errCh := make(chan error, actors)
				for i := 0; i < actors; i++ {
					actorID := fmt.Sprintf("actor-%d", i)
					wg.Add(1)
					go func(id string) {
						defer wg.Done()
						harness := actorrt.NewMemHarness(func() *testActor { return &testActor{actorType: testActorType} })
						sm := harness.StateManager(id)
						rt := actorrt.NewRuntime(actorrt.Config[testCtrl, testDom]{
							ActorType:     testActorType,
							RepairControl: repairCtrl,
						})
						env, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
						if err != nil {
							errCh <- err
							return
						}
						for r := 0; r < rounds; r++ {
							env, err = rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
							if err != nil {
								errCh <- err
								return
							}
							env.Control.Counter++
							if err := rt.SaveAtomic(ctx, sm, id, "Inc", env); err != nil {
								errCh <- err
								return
							}
						}
						final, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
						if err != nil {
							errCh <- err
							return
						}
						if final.Control.Counter != rounds {
							errCh <- fmt.Errorf("actor %s counter = %d, want %d", id, final.Control.Counter, rounds)
						}
					}(actorID)
				}
				wg.Wait()
				close(errCh)
				for err := range errCh {
					t.Fatalf("concurrent actor error: %v", err)
				}
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			tc.fn(t)
		})
	}
}

func TestMemHarness_StateAndReminders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	harness := actorrt.NewMemHarness(func() *testActor { return &testActor{actorType: testActorType} })
	sm := harness.StateManager("x")
	if sm == nil {
		t.Fatalf("StateManager returned nil")
	}
	if err := sm.Add(ctx, "", 1); err == nil {
		t.Fatalf("Add with empty state name must error")
	}
	if err := sm.Add(ctx, "k", map[string]int{"v": 1}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := sm.Add(ctx, "k", map[string]int{"v": 2}); err == nil {
		t.Fatalf("duplicate Add must error")
	}
	var got map[string]int
	if err := sm.Get(ctx, "k", &got); err != nil || got["v"] != 1 {
		t.Fatalf("Get = %v err=%v", got, err)
	}
	ok, err := sm.Contains(ctx, "k")
	if err != nil || !ok {
		t.Fatalf("Contains = %v err=%v", ok, err)
	}
	if _, err := sm.Contains(ctx, ""); err == nil {
		t.Fatalf("Contains empty must error")
	}
	if err := sm.Get(ctx, "missing", &got); err == nil {
		t.Fatalf("Get missing must error")
	}
	if err := sm.Save(ctx); err != nil {
		t.Fatalf("Save initial: %v", err)
	}
	if err := sm.SetWithTTL(ctx, "k", map[string]int{"v": 3}, -time.Second); err == nil {
		t.Fatalf("negative TTL must error")
	}
	if err := sm.SetWithTTL(ctx, "k", map[string]int{"v": 4}, time.Second); err != nil {
		t.Fatalf("SetWithTTL: %v", err)
	}
	if err := sm.Remove(ctx, "k"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	ok, _ = sm.Contains(ctx, "k")
	if ok {
		t.Fatalf("Contains after Remove must be false")
	}
	sm.Flush(ctx)
	ok, _ = sm.Contains(ctx, "k")
	if !ok {
		t.Fatalf("Flush must roll back uncommitted removal")
	}
	if err := sm.Remove(ctx, "k"); err != nil {
		t.Fatalf("Remove again: %v", err)
	}
	before := sm.SaveCount()
	if err := sm.Save(ctx); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if sm.SaveCount() != before+1 {
		t.Fatalf("SaveCount did not increment")
	}
	ok, _ = sm.Contains(ctx, "k")
	if ok {
		t.Fatalf("Contains after committed Remove must be false")
	}
	_ = sm.Set(ctx, "new", map[string]int{"v": 9})
	if err := sm.Save(ctx); err != nil {
		t.Fatalf("Save new: %v", err)
	}

	sched := harness.Reminders()
	if err := sched.RegisterReminder(ctx, testActorType, "x", "r2", 0, time.Second); err != nil {
		t.Fatalf("RegisterReminder r2: %v", err)
	}
	if err := sched.RegisterReminder(ctx, testActorType, "x", "r1", 0, time.Second); err != nil {
		t.Fatalf("RegisterReminder r1: %v", err)
	}
	if got := sched.ListReminders(testActorType, "x"); !reflect.DeepEqual(got, []string{"r1", "r2"}) {
		t.Fatalf("ListReminders = %v, want sorted [r1 r2]", got)
	}
	if !sched.HasReminder(testActorType, "x", "r1") {
		t.Fatalf("HasReminder r1 = false")
	}
	if err := harness.FireReminder("x", "r1"); err != nil {
		t.Fatalf("FireReminder r1: %v", err)
	}
	inst := harness.GetOrActivate("x")
	if !reflect.DeepEqual(inst.reminderCalls, []string{"r1"}) {
		t.Fatalf("reminderCalls = %v, want [r1]", inst.reminderCalls)
	}
	if err := harness.FireReminder("x", "missing"); err == nil {
		t.Fatalf("FireReminder missing must error")
	}
	if err := sched.UnregisterReminder(ctx, testActorType, "x", "r1"); err != nil {
		t.Fatalf("UnregisterReminder: %v", err)
	}
	if sched.HasReminder(testActorType, "x", "r1") {
		t.Fatalf("HasReminder r1 after unregister = true")
	}
	if err := sched.UnregisterReminder(ctx, testActorType, "x", "r2"); err != nil {
		t.Fatalf("UnregisterReminder r2: %v", err)
	}
	if got := sched.ListReminders(testActorType, "x"); got != nil {
		t.Fatalf("ListReminders after drain = %v, want nil", got)
	}

	plain := actorrt.NewMemHarness(func() *plainActor { return &plainActor{} })
	if err := plain.Reminders().RegisterReminder(ctx, "plain", "p1", "r", 0, time.Second); err != nil {
		t.Fatalf("RegisterReminder plain: %v", err)
	}
	if err := plain.FireReminder("p1", "r"); err == nil {
		t.Fatalf("FireReminder on non-ReminderCallee must error")
	}
}

type fakeDaprTransport struct {
	daprclient.Client
	mu          sync.Mutex
	state       map[string][]byte
	failReadAt  map[int]error
	reads       int
	saveErr     error
	saveCommits int
}

func newFakeDaprTransport() *fakeDaprTransport {
	return &fakeDaprTransport{
		state:      make(map[string][]byte),
		failReadAt: make(map[int]error),
	}
}

func fakeStateKey(actorType, actorID, stateName string) string {
	return actorType + "\x00" + actorID + "\x00" + stateName
}

func (f *fakeDaprTransport) GetActorState(_ context.Context, req *daprclient.GetActorStateRequest) (*daprclient.GetActorStateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if err, ok := f.failReadAt[f.reads]; ok {
		delete(f.failReadAt, f.reads)
		return nil, err
	}
	raw, ok := f.state[fakeStateKey(req.ActorType, req.ActorID, req.KeyName)]
	if !ok {
		return &daprclient.GetActorStateResponse{Data: []byte{}}, nil
	}
	return &daprclient.GetActorStateResponse{Data: slices.Clone(raw)}, nil
}

func (f *fakeDaprTransport) SaveStateTransactionally(_ context.Context, actorType, actorID string, operations []*daprclient.ActorStateOperation) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		err := f.saveErr
		f.saveErr = nil
		return err
	}
	for _, op := range operations {
		key := fakeStateKey(actorType, actorID, op.Key)
		switch op.OperationType {
		case "upsert":
			f.state[key] = slices.Clone(op.Value)
		case "delete":
			delete(f.state, key)
		default:
			return fmt.Errorf("fake transport: unexpected operation %q", op.OperationType)
		}
	}
	f.saveCommits++
	return nil
}

func (f *fakeDaprTransport) seed(actorType, actorID, stateName string, raw []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state[fakeStateKey(actorType, actorID, stateName)] = slices.Clone(raw)
}

func (f *fakeDaprTransport) injectSaveError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveErr = err
}

func (f *fakeDaprTransport) failReadOnCall(call int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failReadAt[call] = err
}

func (f *fakeDaprTransport) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func (f *fakeDaprTransport) commitCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.saveCommits
}

func (f *fakeDaprTransport) storedBytes(actorType, actorID, stateName string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, ok := f.state[fakeStateKey(actorType, actorID, stateName)]
	if !ok {
		return nil, false
	}
	return slices.Clone(raw), true
}

func (f *fakeDaprTransport) snapshot() map[string][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string][]byte, len(f.state))
	for k, v := range f.state {
		out[k] = slices.Clone(v)
	}
	return out
}

func initIntCtrl() int {
	return 0
}

func initStrDom() string {
	return "default"
}

func outboxMessageIDs(outbox []protocol.OutboxEnvelope) []string {
	ids := make([]string, len(outbox))
	for i := range outbox {
		ids[i] = outbox[i].MessageID
	}
	return ids
}

func TestDaprCache_FailedSaveDoesNotPublishOrSkipRetry(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name    string
		seed    bool
		wantCtl int
	}{
		{name: "store absent", seed: false, wantCtl: 0},
		{name: "seeded committed", seed: true, wantCtl: 7},
	}
	for _, row := range rows {
		row := row
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fake := newFakeDaprTransport()
			if row.seed {
				raw, err := json.Marshal(actorrt.PersistedEnvelope[int, string]{
					Control: 7,
					Domain:  "default",
				})
				if err != nil {
					t.Fatalf("marshal seed: %v", err)
				}
				fake.seed("space", "a1", actorrt.KeyActorEnvelope, raw)
			}
			before := fake.snapshot()
			sm := state.NewActorStateManagerContext("space", "a1", state.NewDaprStateAsyncProvider(fake))
			pub := &testPublisher{}
			sched := actorrt.NewMemReminderScheduler()
			rt := actorrt.NewRuntime(actorrt.Config[int, string]{
				ActorType:         "space",
				Boundary:          protocol.BoundarySpaceToJournal,
				SkipUnchangedSave: true,
				RelayPublisher:    pub,
				ReminderScheduler: sched,
				AckReminderName:   "ack-retry",
			})

			env, err := rt.LoadEnvelope(ctx, sm, initIntCtrl, initStrDom)
			if err != nil {
				t.Fatalf("LoadEnvelope: %v", err)
			}
			if env.Control != row.wantCtl {
				t.Fatalf("initial control = %d, want %d", env.Control, row.wantCtl)
			}
			env.Control = 8
			if err := rt.StageOutbox(&env, "a1", protocol.BoundarySpaceToJournal, "journal", "j1", "Apply", "uncommitted"); err != nil {
				t.Fatalf("StageOutbox: %v", err)
			}
			if env.NextOutboxSeq != 1 || len(env.Outbox) != 1 || env.Outbox[0].MessageID != "space:a1:1" {
				t.Fatalf("staged envelope unexpected: seq=%d outbox=%+v", env.NextOutboxSeq, env.Outbox)
			}

			saveErr := errors.New("transaction rejected")
			fake.injectSaveError(saveErr)
			commitsBefore := fake.commitCount()
			if err := rt.SaveAtomic(ctx, sm, "a1", "Mutate", env); !errors.Is(err, saveErr) {
				t.Fatalf("SaveAtomic error = %v, want %v", err, saveErr)
			}
			if fake.commitCount() != commitsBefore {
				t.Fatalf("commits = %d, want unchanged %d", fake.commitCount(), commitsBefore)
			}
			if after := fake.snapshot(); !reflect.DeepEqual(after, before) {
				t.Fatalf("stored bytes changed on failed transaction: before=%v after=%v", before, after)
			}

			reloaded, err := rt.LoadEnvelope(ctx, sm, initIntCtrl, initStrDom)
			if err != nil {
				t.Fatalf("LoadEnvelope after failed save: %v", err)
			}
			if reloaded.Control != row.wantCtl || reloaded.Domain != "default" ||
				reloaded.NextOutboxSeq != 0 || len(reloaded.Outbox) != 0 {
				t.Fatalf("failed save leaked into warm cache: control=%d domain=%q seq=%d outbox=%+v",
					reloaded.Control, reloaded.Domain, reloaded.NextOutboxSeq, reloaded.Outbox)
			}

			turnMu := &sync.Mutex{}
			if err := rt.FlushHeadOutbox(ctx, turnMu, sm, "a1", initIntCtrl, initStrDom); err != nil {
				t.Fatalf("FlushHeadOutbox after failed save: %v", err)
			}
			if pub.count() != 0 {
				t.Fatalf("published %d messages after failed save, want 0: %+v", pub.count(), pub.published)
			}

			if err := rt.SaveAtomic(ctx, sm, "a1", "Retry", env); err != nil {
				t.Fatalf("retry SaveAtomic: %v", err)
			}
			if fake.commitCount() != commitsBefore+1 {
				t.Fatalf("commits after retry = %d, want %d", fake.commitCount(), commitsBefore+1)
			}
			raw, ok := fake.storedBytes("space", "a1", actorrt.KeyActorEnvelope)
			if !ok {
				t.Fatalf("retry did not persist envelope")
			}
			var committed actorrt.PersistedEnvelope[int, string]
			if err := json.Unmarshal(raw, &committed); err != nil {
				t.Fatalf("unmarshal committed: %v", err)
			}
			if committed.Control != 8 || committed.NextOutboxSeq != 1 || len(committed.Outbox) != 1 ||
				committed.Outbox[0].MessageID != "space:a1:1" {
				t.Fatalf("committed envelope = %+v", committed)
			}
		})
	}
}

func TestDaprCache_FailedReadDoesNotPoisonNextTurn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := newFakeDaprTransport()
	committed := actorrt.PersistedEnvelope[int, string]{
		Control:       41,
		Domain:        "persisted",
		NextOutboxSeq: 1,
		Outbox: []protocol.OutboxEnvelope{{
			MessageID:       "space:a1:1",
			Boundary:        protocol.BoundarySpaceToJournal,
			SenderActorType: "space",
			SenderActorID:   "a1",
			TargetActorType: "journal",
			TargetActorID:   "j1",
			TargetMethod:    "Apply",
			Payload:         json.RawMessage(`"durable"`),
		}},
	}
	raw, err := json.Marshal(committed)
	if err != nil {
		t.Fatalf("marshal committed: %v", err)
	}
	fake.seed("space", "a1", actorrt.KeyActorEnvelope, raw)

	sm := state.NewActorStateManagerContext("space", "a1", state.NewDaprStateAsyncProvider(fake))
	rt := actorrt.NewRuntime(actorrt.Config[int, string]{
		ActorType: "space",
		Boundary:  protocol.BoundarySpaceToJournal,
	})
	readErr := errors.New("transient read failure")
	fake.failReadOnCall(2, readErr)

	if _, err := rt.LoadEnvelope(ctx, sm, initIntCtrl, initStrDom); !errors.Is(err, readErr) {
		t.Fatalf("first LoadEnvelope error = %v, want %v", err, readErr)
	}
	got, err := rt.LoadEnvelope(ctx, sm, initIntCtrl, initStrDom)
	if err != nil {
		t.Fatalf("second LoadEnvelope: %v", err)
	}
	if got.Control != 41 || got.Domain != "persisted" || got.NextOutboxSeq != 1 ||
		len(got.Outbox) != 1 || got.Outbox[0].MessageID != "space:a1:1" ||
		string(got.Outbox[0].Payload) != `"durable"` {
		t.Fatalf("second LoadEnvelope returned poisoned state: %+v", got)
	}
	if reads := fake.readCount(); reads != 4 {
		t.Fatalf("GetActorState reads = %d, want 4 (fresh Contains+Get after invalidation)", reads)
	}
}

func TestDaprCache_RejectedAckPreservesBothQueuedMessages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := newFakeDaprTransport()
	sm := state.NewActorStateManagerContext("space", "a1", state.NewDaprStateAsyncProvider(fake))
	pub := &testPublisher{}
	var guard atomic.Bool
	rt := actorrt.NewRuntime(actorrt.Config[int, string]{
		ActorType:      "space",
		Boundary:       protocol.BoundarySpaceToJournal,
		RelayPublisher: pub,
		BeforeSave: func(_ context.Context, _ *actorrt.PersistedEnvelope[int, string]) error {
			if guard.Load() {
				return actorrt.ErrGuardRejected
			}
			return nil
		},
	})

	env, err := rt.LoadEnvelope(ctx, sm, initIntCtrl, initStrDom)
	if err != nil {
		t.Fatalf("LoadEnvelope: %v", err)
	}
	env.Control = 7
	if err := rt.StageOutbox(&env, "a1", protocol.BoundarySpaceToJournal, "journal", "j1", "Apply", "first"); err != nil {
		t.Fatalf("StageOutbox first: %v", err)
	}
	if err := rt.StageOutbox(&env, "a1", protocol.BoundarySpaceToJournal, "journal", "j1", "Apply", "second"); err != nil {
		t.Fatalf("StageOutbox second: %v", err)
	}
	if err := rt.SaveAtomic(ctx, sm, "a1", "Seed", env); err != nil {
		t.Fatalf("SaveAtomic: %v", err)
	}

	turnMu := &sync.Mutex{}
	if err := rt.FlushHeadOutbox(ctx, turnMu, sm, "a1", initIntCtrl, initStrDom); err != nil {
		t.Fatalf("initial FlushHeadOutbox: %v", err)
	}
	pub.mu.Lock()
	if len(pub.published) != 1 || pub.published[0].MessageID != "space:a1:1" {
		pub.mu.Unlock()
		t.Fatalf("initial publications = %+v, want only first", pub.published)
	}
	pub.mu.Unlock()
	beforeReject := fake.snapshot()
	guard.Store(true)

	resp, err := rt.AckOutbox(ctx, turnMu, sm, "a1", initIntCtrl, initStrDom, &protocol.AckOutboxReq{
		MessageID: "space:a1:1",
		Verdict:   protocol.AckAccepted,
	})
	if !errors.Is(err, actorrt.ErrGuardRejected) || resp != nil {
		t.Fatalf("rejected ack resp=%+v err=%v, want nil + ErrGuardRejected", resp, err)
	}
	if after := fake.snapshot(); !reflect.DeepEqual(after, beforeReject) {
		t.Fatalf("rejected ack modified persisted bytes: before=%v after=%v", beforeReject, after)
	}
	warm, err := rt.LoadEnvelope(ctx, sm, initIntCtrl, initStrDom)
	if err != nil {
		t.Fatalf("LoadEnvelope after rejected ack: %v", err)
	}
	if ids := outboxMessageIDs(warm.Outbox); !reflect.DeepEqual(ids, []string{"space:a1:1", "space:a1:2"}) {
		t.Fatalf("warm queue after rejected ack = %v, want both in order", ids)
	}
	if err := rt.FlushHeadOutbox(ctx, turnMu, sm, "a1", initIntCtrl, initStrDom); err != nil {
		t.Fatalf("subsequent FlushHeadOutbox: %v", err)
	}
	pub.mu.Lock()
	gotIDs := make([]string, len(pub.published))
	for i := range pub.published {
		gotIDs[i] = pub.published[i].MessageID
	}
	pub.mu.Unlock()
	if !reflect.DeepEqual(gotIDs, []string{"space:a1:1", "space:a1:1"}) {
		t.Fatalf("publication order = %v, want [space:a1:1 space:a1:1]", gotIDs)
	}
	stillQueued, err := rt.LoadEnvelope(ctx, sm, initIntCtrl, initStrDom)
	if err != nil {
		t.Fatalf("LoadEnvelope final: %v", err)
	}
	if ids := outboxMessageIDs(stillQueued.Outbox); !reflect.DeepEqual(ids, []string{"space:a1:1", "space:a1:2"}) {
		t.Fatalf("committed queue after retry flush = %v, want both in order", ids)
	}
}

func TestFallbackSurfacesAckSaveFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	harness := actorrt.NewMemHarness(func() *testActor { return &testActor{actorType: "space"} })
	sm := harness.StateManager("a1")
	var delivered []string
	rt := actorrt.NewRuntime(actorrt.Config[int, string]{
		ActorType: "space",
		Boundary:  protocol.BoundarySpaceToJournal,
		Fallback: actorrt.FallbackHandler{
			DeliverOutbox: func(_ context.Context, env protocol.OutboxEnvelope) protocol.AckVerdict {
				delivered = append(delivered, env.MessageID)
				if len(delivered) == 1 {
					return protocol.AckAccepted
				}
				return protocol.AckDuplicateNoOp
			},
		},
	})
	env, err := rt.LoadEnvelope(ctx, sm, initIntCtrl, initStrDom)
	if err != nil {
		t.Fatalf("LoadEnvelope: %v", err)
	}
	env.Control = 7
	if err := rt.StageOutbox(&env, "a1", protocol.BoundarySpaceToJournal, "journal", "j1", "Apply", "durable"); err != nil {
		t.Fatalf("StageOutbox: %v", err)
	}
	if err := rt.SaveAtomic(ctx, sm, "a1", "Seed", env); err != nil {
		t.Fatalf("SaveAtomic: %v", err)
	}
	if sm.SaveCount() != 1 {
		t.Fatalf("SaveCount = %d, want 1", sm.SaveCount())
	}

	sentinel := errors.New("ack save failed")
	sm.FailNextSave(sentinel)
	turnMu := &sync.Mutex{}
	if err := rt.FlushHeadOutbox(ctx, turnMu, sm, "a1", initIntCtrl, initStrDom); !errors.Is(err, sentinel) {
		t.Fatalf("FlushHeadOutbox error = %v, want %v", err, sentinel)
	}
	if sm.SaveCount() != 1 {
		t.Fatalf("SaveCount after failed ACK = %d, want 1", sm.SaveCount())
	}
	if !reflect.DeepEqual(delivered, []string{"space:a1:1"}) {
		t.Fatalf("delivered = %v, want [space:a1:1]", delivered)
	}
	queued, err := rt.LoadEnvelope(ctx, sm, initIntCtrl, initStrDom)
	if err != nil {
		t.Fatalf("LoadEnvelope after failed ACK: %v", err)
	}
	if ids := outboxMessageIDs(queued.Outbox); !reflect.DeepEqual(ids, []string{"space:a1:1"}) {
		t.Fatalf("queue after failed ACK = %v, want [space:a1:1]", ids)
	}

	if err := rt.FlushHeadOutbox(ctx, turnMu, sm, "a1", initIntCtrl, initStrDom); err != nil {
		t.Fatalf("retry FlushHeadOutbox: %v", err)
	}
	if sm.SaveCount() != 2 {
		t.Fatalf("SaveCount after retry = %d, want 2", sm.SaveCount())
	}
	if !reflect.DeepEqual(delivered, []string{"space:a1:1", "space:a1:1"}) {
		t.Fatalf("delivered after retry = %v, want [space:a1:1 space:a1:1]", delivered)
	}
	after, err := rt.LoadEnvelope(ctx, sm, initIntCtrl, initStrDom)
	if err != nil {
		t.Fatalf("LoadEnvelope final: %v", err)
	}
	if len(after.Outbox) != 0 {
		t.Fatalf("outbox after successful retry = %+v, want empty", after.Outbox)
	}
}

type qcRound2Domain struct {
	Labels map[string]int `json:"labels,omitempty"`
	Title  string         `json:"title"`
}

type qcOptionalDomain struct {
	Label string `json:"label"`
}

func (o *qcOptionalDomain) Clone() *qcOptionalDomain {
	clone := *o
	return &clone
}

func qcRevisionToken(t *testing.T, raw []byte) string {
	t.Helper()
	var envelope struct {
		Domain struct {
			Revision json.RawMessage `json:"revision"`
		} `json:"domain"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("unmarshal committed envelope: %v", err)
	}
	return string(envelope.Domain.Revision)
}

func TestSlice002QCRound2Overlay(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "load_keeps_initialized_omitted_domain_map",
			run: func(t *testing.T) {
				initCtrl := func() int { return 0 }
				initDom := func() qcRound2Domain {
					return qcRound2Domain{Labels: make(map[string]int), Title: "initial"}
				}
				t.Run("mem_harness", func(t *testing.T) {
					ctx := context.Background()
					harness := actorrt.NewMemHarness(func() *testActor { return &testActor{actorType: "space"} })
					sm := harness.StateManager("a1")
					rt := actorrt.NewRuntime(actorrt.Config[int, qcRound2Domain]{
						ActorType: "space",
						Boundary:  protocol.BoundarySpaceToJournal,
					})
					env, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
					if err != nil {
						t.Fatalf("LoadEnvelope: %v", err)
					}
					env.Control = 7
					env.Domain = qcRound2Domain{Labels: make(map[string]int), Title: "persisted"}
					if err := rt.SaveAtomic(ctx, sm, "a1", "Save", env); err != nil {
						t.Fatalf("SaveAtomic: %v", err)
					}
					var stored struct {
						Domain map[string]json.RawMessage `json:"domain"`
					}
					if err := sm.Get(ctx, actorrt.KeyActorEnvelope, &stored); err != nil {
						t.Fatalf("read stored envelope: %v", err)
					}
					if _, ok := stored.Domain["labels"]; ok {
						t.Fatalf("stored domain unexpectedly contains labels: %s", stored.Domain["labels"])
					}
					if string(stored.Domain["title"]) != `"persisted"` {
						t.Fatalf("stored title = %s, want \"persisted\"", stored.Domain["title"])
					}
					loaded, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
					if err != nil {
						t.Fatalf("reload: %v", err)
					}
					if loaded.Control != 7 || loaded.Domain.Title != "persisted" {
						t.Fatalf("loaded control/title = %d/%q", loaded.Control, loaded.Domain.Title)
					}
					if loaded.Domain.Labels == nil {
						t.Fatalf("loaded Labels is nil after omitted field decode; want initialized nonnil map")
					}
					loaded.Domain.Labels["work"]++
					if loaded.Domain.Labels["work"] != 1 {
						t.Fatalf("Labels[work] = %d, want 1", loaded.Domain.Labels["work"])
					}
				})
				t.Run("dapr_cold", func(t *testing.T) {
					ctx := context.Background()
					fake := newFakeDaprTransport()
					rt := actorrt.NewRuntime(actorrt.Config[int, qcRound2Domain]{
						ActorType: "space",
						Boundary:  protocol.BoundarySpaceToJournal,
					})
					seedMgr := state.NewActorStateManagerContext("space", "a1", state.NewDaprStateAsyncProvider(fake))
					env, err := rt.LoadEnvelope(ctx, seedMgr, initCtrl, initDom)
					if err != nil {
						t.Fatalf("LoadEnvelope seed: %v", err)
					}
					env.Control = 7
					env.Domain = qcRound2Domain{Labels: make(map[string]int), Title: "persisted"}
					if err := rt.SaveAtomic(ctx, seedMgr, "a1", "Save", env); err != nil {
						t.Fatalf("SaveAtomic: %v", err)
					}
					raw, ok := fake.storedBytes("space", "a1", actorrt.KeyActorEnvelope)
					if !ok {
						t.Fatalf("stored envelope absent after SaveAtomic")
					}
					var stored struct {
						Domain map[string]json.RawMessage `json:"domain"`
					}
					if err := json.Unmarshal(raw, &stored); err != nil {
						t.Fatalf("unmarshal stored envelope: %v", err)
					}
					if _, ok := stored.Domain["labels"]; ok {
						t.Fatalf("stored domain unexpectedly contains labels: %s", stored.Domain["labels"])
					}
					if string(stored.Domain["title"]) != `"persisted"` {
						t.Fatalf("stored title = %s, want \"persisted\"", stored.Domain["title"])
					}
					coldMgr := state.NewActorStateManagerContext("space", "a1", state.NewDaprStateAsyncProvider(fake))
					loaded, err := rt.LoadEnvelope(ctx, coldMgr, initCtrl, initDom)
					if err != nil {
						t.Fatalf("cold reload: %v", err)
					}
					if loaded.Control != 7 || loaded.Domain.Title != "persisted" {
						t.Fatalf("loaded control/title = %d/%q", loaded.Control, loaded.Domain.Title)
					}
					if loaded.Domain.Labels == nil {
						t.Fatalf("loaded Labels is nil after omitted field decode; want initialized nonnil map")
					}
					loaded.Domain.Labels["work"]++
					if loaded.Domain.Labels["work"] != 1 {
						t.Fatalf("Labels[work] = %d, want 1", loaded.Domain.Labels["work"])
					}
				})
			},
		},
		{
			name: "warm_ack_preserves_large_integer_in_domain",
			run: func(t *testing.T) {
				ctx := context.Background()
				fake := newFakeDaprTransport()
				sm := state.NewActorStateManagerContext("space", "a1", state.NewDaprStateAsyncProvider(fake))
				rt := actorrt.NewRuntime(actorrt.Config[int, map[string]any]{
					ActorType: "space",
					Boundary:  protocol.BoundarySpaceToJournal,
				})
				env := actorrt.PersistedEnvelope[int, map[string]any]{
					Control: 7,
					Domain:  map[string]any{"revision": uint64(9007199254740993)},
				}
				if err := rt.StageOutbox(&env, "a1", protocol.BoundarySpaceToJournal, "journal", "j1", "Apply", "durable"); err != nil {
					t.Fatalf("StageOutbox: %v", err)
				}
				if err := rt.SaveAtomic(ctx, sm, "a1", "Save", env); err != nil {
					t.Fatalf("SaveAtomic: %v", err)
				}
				if fake.commitCount() != 1 {
					t.Fatalf("commits after save = %d, want 1", fake.commitCount())
				}
				raw, ok := fake.storedBytes("space", "a1", actorrt.KeyActorEnvelope)
				if !ok {
					t.Fatalf("stored envelope absent after save")
				}
				if got := qcRevisionToken(t, raw); got != "9007199254740993" {
					t.Fatalf("stored revision = %s, want 9007199254740993", got)
				}
				turnMu := &sync.Mutex{}
				initCtrl := func() int { return 0 }
				initDom := func() map[string]any { return map[string]any{} }
				resp, err := rt.AckOutbox(ctx, turnMu, sm, "a1", initCtrl, initDom, &protocol.AckOutboxReq{
					MessageID: "space:a1:1",
					Verdict:   protocol.AckAccepted,
				})
				if err != nil {
					t.Fatalf("AckOutbox: %v", err)
				}
				if resp == nil || !resp.Cleared || !resp.Empty {
					t.Fatalf("AckOutbox resp = %+v, want Cleared=true Empty=true", resp)
				}
				if fake.commitCount() != 2 {
					t.Fatalf("commits after ack = %d, want 2", fake.commitCount())
				}
				if reads := fake.readCount(); reads != 0 {
					t.Fatalf("backend reads = %d, want 0 on warm ACK", reads)
				}
				rawAfter, ok := fake.storedBytes("space", "a1", actorrt.KeyActorEnvelope)
				if !ok {
					t.Fatalf("stored envelope absent after ack")
				}
				if got := qcRevisionToken(t, rawAfter); got != "9007199254740993" {
					t.Fatalf("revision after ack = %s, want 9007199254740993", got)
				}
			},
		},
		{
			name: "load_null_optional_cloneable_domain",
			run: func(t *testing.T) {
				ctx := context.Background()
				harness := actorrt.NewMemHarness(func() *testActor { return &testActor{actorType: "space"} })
				sm := harness.StateManager("a1")
				rt := actorrt.NewRuntime(actorrt.Config[int, *qcOptionalDomain]{
					ActorType: "space",
					Boundary:  protocol.BoundarySpaceToJournal,
				})
				initCtrl := func() int { return 0 }
				initDom := func() *qcOptionalDomain { return nil }
				env, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
				if err != nil {
					t.Fatalf("LoadEnvelope seed: %v", err)
				}
				env.Control = 7
				env.Domain = nil
				if err := rt.SaveAtomic(ctx, sm, "a1", "SaveNil", env); err != nil {
					t.Fatalf("SaveAtomic: %v", err)
				}
				var raw map[string]json.RawMessage
				if err := sm.Get(ctx, actorrt.KeyActorEnvelope, &raw); err != nil {
					t.Fatalf("read stored envelope: %v", err)
				}
				if string(raw["domain"]) != "null" {
					t.Fatalf("stored domain = %s, want null", raw["domain"])
				}
				loaded, err := rt.LoadEnvelope(ctx, sm, initCtrl, initDom)
				if err != nil {
					t.Fatalf("LoadEnvelope null domain: %v", err)
				}
				if loaded.Control != 7 || loaded.Domain != nil {
					t.Fatalf("loaded control/domain = %d/%v, want 7/nil", loaded.Control, loaded.Domain)
				}
			},
		},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}
