package actorrt

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/dapr/go-sdk/actor"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type ReminderScheduler interface {
	RegisterReminder(ctx context.Context, actorType, actorID, reminderName string, dueTime, period time.Duration) error
	UnregisterReminder(ctx context.Context, actorType, actorID, reminderName string) error
}

type FallbackHandler struct {
	DeliverOutbox func(ctx context.Context, env protocol.OutboxEnvelope) protocol.AckVerdict
}

type Config[TCtrl any, TDom any] struct {
	ActorType         string
	Boundary          protocol.HandoffBoundary
	AckReminderName   string
	AckRetryPeriod    time.Duration
	ReminderScheduler ReminderScheduler
	RelayPublisher    protocol.Publisher
	TransformOutgoing func(ctrl TCtrl, dom TDom, env protocol.OutboxEnvelope) protocol.OutboxEnvelope
	Fallback          FallbackHandler
	SkipUnchangedSave bool
	RepairControl     func(ctrl *TCtrl)
	BeforeSave        func(ctx context.Context, env *PersistedEnvelope[TCtrl, TDom]) error
	AfterCommit       func(ctx context.Context)
	AfterSaveError    func(ctx context.Context, env *PersistedEnvelope[TCtrl, TDom], err error)
}

type Runtime[TCtrl any, TDom any] struct {
	cfg      Config[TCtrl, TDom]
	saveMu   sync.Mutex
	lastSave []byte
}

func NewRuntime[TCtrl any, TDom any](cfg Config[TCtrl, TDom]) *Runtime[TCtrl, TDom] {
	return &Runtime[TCtrl, TDom]{cfg: cfg}
}

func (r *Runtime[TCtrl, TDom]) Config() Config[TCtrl, TDom] {
	return r.cfg
}

func (r *Runtime[TCtrl, TDom]) LoadEnvelope(ctx context.Context, sm actor.StateManagerContext, initCtrl func() TCtrl, initDom func() TDom) (PersistedEnvelope[TCtrl, TDom], error) {
	exists, err := sm.Contains(ctx, KeyActorEnvelope)
	if err != nil {
		return PersistedEnvelope[TCtrl, TDom]{}, err
	}
	if !exists {
		return PersistedEnvelope[TCtrl, TDom]{Control: initCtrl(), Domain: initDom()}, nil
	}
	env := PersistedEnvelope[TCtrl, TDom]{Control: initCtrl(), Domain: initDom()}
	if err := sm.Get(ctx, KeyActorEnvelope, &env); err != nil {
		invalidateEnvelopeCache(ctx, sm)
		return PersistedEnvelope[TCtrl, TDom]{}, err
	}
	env = detachEnvelope(env)
	if r.cfg.RepairControl != nil {
		r.cfg.RepairControl(&env.Control)
	}
	for i := range env.Outbox {
		if string(env.Outbox[i].Payload) == "null" {
			env.Outbox[i].Payload = nil
		}
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return PersistedEnvelope[TCtrl, TDom]{}, err
	}
	r.saveMu.Lock()
	r.lastSave = raw
	r.saveMu.Unlock()
	return env, nil
}

func (r *Runtime[TCtrl, TDom]) StageOutbox(env *PersistedEnvelope[TCtrl, TDom], actorID string, boundary protocol.HandoffBoundary, targetActor, targetID, targetMethod string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	env.NextOutboxSeq++
	env.Outbox = append(env.Outbox, protocol.OutboxEnvelope{
		MessageID:       fmt.Sprintf("%s:%s:%d", r.cfg.ActorType, actorID, env.NextOutboxSeq),
		Boundary:        boundary,
		SenderActorType: r.cfg.ActorType,
		SenderActorID:   actorID,
		TargetActorType: targetActor,
		TargetActorID:   targetID,
		TargetMethod:    targetMethod,
		Payload:         raw,
		CreatedAt:       time.Time{},
	})
	return nil
}

func (r *Runtime[TCtrl, TDom]) SaveAtomic(ctx context.Context, sm actor.StateManagerContext, actorID, action string, nextEnv PersistedEnvelope[TCtrl, TDom]) error {
	r.saveMu.Lock()
	defer r.saveMu.Unlock()

	if r.cfg.BeforeSave != nil {
		if err := r.cfg.BeforeSave(ctx, &nextEnv); err != nil {
			r.failSave(ctx, sm, &nextEnv, err)
			return err
		}
	}
	raw, err := json.Marshal(nextEnv)
	if err != nil {
		r.failSave(ctx, sm, &nextEnv, err)
		return err
	}
	if r.cfg.SkipUnchangedSave && bytes.Equal(raw, r.lastSave) {
		return nil
	}
	if err := sm.Set(ctx, KeyActorEnvelope, nextEnv); err != nil {
		r.failSave(ctx, sm, &nextEnv, err)
		return err
	}
	if err := sm.Save(ctx); err != nil {
		r.failSave(ctx, sm, &nextEnv, err)
		return err
	}
	r.lastSave = raw
	EmitTransitionTrace(r.cfg.ActorType, actorID, action, nextEnv.Control, len(nextEnv.Outbox))
	return nil
}

func (r *Runtime[TCtrl, TDom]) failSave(ctx context.Context, sm actor.StateManagerContext, env *PersistedEnvelope[TCtrl, TDom], cause error) {
	sm.Flush(ctx)
	invalidateEnvelopeCache(ctx, sm)
	if r.cfg.AfterSaveError != nil {
		r.cfg.AfterSaveError(ctx, env, cause)
	}
}

func invalidateEnvelopeCache(ctx context.Context, sm actor.StateManagerContext) {
	_ = sm.Remove(ctx, KeyActorEnvelope)
	sm.Flush(ctx)
}

func (r *Runtime[TCtrl, TDom]) FlushHeadOutbox(ctx context.Context, turnMu *sync.Mutex, sm actor.StateManagerContext, actorID string, initCtrl func() TCtrl, initDom func() TDom) error {
	turnMu.Lock()
	env, err := r.LoadEnvelope(ctx, sm, initCtrl, initDom)
	if err != nil {
		turnMu.Unlock()
		return err
	}
	if len(env.Outbox) == 0 {
		r.unregisterAckReminder(ctx, actorID)
		turnMu.Unlock()
		r.afterCommit(ctx)
		return nil
	}
	head := env.Outbox[0]
	if r.cfg.TransformOutgoing != nil {
		head = r.cfg.TransformOutgoing(env.Control, env.Domain, head)
	}
	turnMu.Unlock()

	r.afterCommit(ctx)
	r.registerAckReminder(ctx, actorID)
	return r.deliverHead(ctx, turnMu, sm, actorID, initCtrl, initDom, head)
}

func (r *Runtime[TCtrl, TDom]) deliverHead(ctx context.Context, turnMu *sync.Mutex, sm actor.StateManagerContext, actorID string, initCtrl func() TCtrl, initDom func() TDom, head protocol.OutboxEnvelope) error {
	if r.cfg.RelayPublisher != nil {
		_ = r.cfg.RelayPublisher.PublishOutbox(ctx, head)
		return nil
	}
	if r.cfg.Fallback.DeliverOutbox != nil {
		verdict := r.cfg.Fallback.DeliverOutbox(ctx, head)
		_, err := r.AckOutbox(ctx, turnMu, sm, actorID, initCtrl, initDom, &protocol.AckOutboxReq{
			MessageID: head.MessageID,
			Verdict:   verdict,
		})
		return err
	}
	return nil
}

func (r *Runtime[TCtrl, TDom]) AckOutbox(ctx context.Context, turnMu *sync.Mutex, sm actor.StateManagerContext, actorID string, initCtrl func() TCtrl, initDom func() TDom, req *protocol.AckOutboxReq) (*protocol.AckOutboxResp, error) {
	if req == nil || req.MessageID == "" {
		return &protocol.AckOutboxResp{}, nil
	}
	directive, err := r.resolveAckDirective(ctx, turnMu, sm, actorID, initCtrl, initDom, req.Verdict)
	if err != nil {
		return nil, err
	}
	if !directive.ClearOutboxItem {
		return r.ackRetryable(ctx, turnMu, sm, actorID, initCtrl, initDom)
	}
	return r.ackClear(ctx, turnMu, sm, actorID, initCtrl, initDom, req.MessageID)
}

func (r *Runtime[TCtrl, TDom]) resolveAckDirective(ctx context.Context, turnMu *sync.Mutex, sm actor.StateManagerContext, actorID string, initCtrl func() TCtrl, initDom func() TDom, verdict protocol.AckVerdict) (protocol.OutboxDirective, error) {
	if directive, ok := protocol.LookupOutboxTransition(r.cfg.Boundary, protocol.OutboxPendingAck, verdict); ok {
		return directive, nil
	}
	turnMu.Lock()
	env, err := r.LoadEnvelope(ctx, sm, initCtrl, initDom)
	turnMu.Unlock()
	if err != nil {
		return protocol.OutboxDirective{}, err
	}
	if len(env.Outbox) == 0 {
		return protocol.OutboxDirective{}, fmt.Errorf("actorrt: unknown boundary %q and empty outbox", r.cfg.Boundary)
	}
	headBoundary := env.Outbox[0].Boundary
	directive, ok := protocol.LookupOutboxTransition(headBoundary, protocol.OutboxPendingAck, verdict)
	if !ok {
		return protocol.OutboxDirective{}, fmt.Errorf("actorrt: unknown boundary %q", headBoundary)
	}
	return directive, nil
}

func (r *Runtime[TCtrl, TDom]) ackRetryable(ctx context.Context, turnMu *sync.Mutex, sm actor.StateManagerContext, actorID string, initCtrl func() TCtrl, initDom func() TDom) (*protocol.AckOutboxResp, error) {
	turnMu.Lock()
	env, err := r.LoadEnvelope(ctx, sm, initCtrl, initDom)
	turnMu.Unlock()
	if err != nil {
		return nil, err
	}
	isEmpty := len(env.Outbox) == 0
	if !isEmpty {
		r.registerAckReminder(ctx, actorID)
	}
	return &protocol.AckOutboxResp{Cleared: false, Empty: isEmpty}, nil
}

func (r *Runtime[TCtrl, TDom]) ackClear(ctx context.Context, turnMu *sync.Mutex, sm actor.StateManagerContext, actorID string, initCtrl func() TCtrl, initDom func() TDom, messageID string) (*protocol.AckOutboxResp, error) {
	turnMu.Lock()
	env, err := r.LoadEnvelope(ctx, sm, initCtrl, initDom)
	if err != nil {
		turnMu.Unlock()
		return nil, err
	}
	idx := slices.IndexFunc(env.Outbox, func(e protocol.OutboxEnvelope) bool { return e.MessageID == messageID })
	if idx < 0 {
		empty := len(env.Outbox) == 0
		turnMu.Unlock()
		return &protocol.AckOutboxResp{Cleared: false, Empty: empty}, nil
	}
	wasHead := idx == 0
	env.Outbox = slices.Delete(env.Outbox, idx, idx+1)
	remaining := len(env.Outbox)
	if err := r.SaveAtomic(ctx, sm, actorID, "AckOutbox", env); err != nil {
		turnMu.Unlock()
		return nil, err
	}
	if remaining == 0 {
		r.unregisterAckReminder(ctx, actorID)
	}
	turnMu.Unlock()
	if wasHead && remaining > 0 {
		_ = r.FlushHeadOutbox(ctx, turnMu, sm, actorID, initCtrl, initDom)
	}
	return &protocol.AckOutboxResp{Cleared: true, Empty: remaining == 0}, nil
}

func (r *Runtime[TCtrl, TDom]) PublishWake(ctx context.Context, actorID, targetMethod, reason string) {
	if r.cfg.RelayPublisher == nil {
		return
	}
	_ = r.cfg.RelayPublisher.PublishWake(ctx, protocol.WakeEnvelope{
		TargetActorType: r.cfg.ActorType,
		TargetActorID:   actorID,
		TargetMethod:    targetMethod,
		Reason:          reason,
	})
}

func (r *Runtime[TCtrl, TDom]) retryPeriod() time.Duration {
	if r.cfg.AckRetryPeriod > 0 {
		return r.cfg.AckRetryPeriod
	}
	return protocol.DefaultOutboxRetryPeriod
}

func (r *Runtime[TCtrl, TDom]) registerAckReminder(ctx context.Context, actorID string) {
	if r.cfg.AckReminderName == "" || r.cfg.ReminderScheduler == nil {
		return
	}
	period := r.retryPeriod()
	_ = r.cfg.ReminderScheduler.RegisterReminder(ctx, r.cfg.ActorType, actorID, r.cfg.AckReminderName, period, period)
}

func (r *Runtime[TCtrl, TDom]) unregisterAckReminder(ctx context.Context, actorID string) {
	if r.cfg.AckReminderName == "" || r.cfg.ReminderScheduler == nil {
		return
	}
	_ = r.cfg.ReminderScheduler.UnregisterReminder(ctx, r.cfg.ActorType, actorID, r.cfg.AckReminderName)
}

func (r *Runtime[TCtrl, TDom]) afterCommit(ctx context.Context) {
	if r.cfg.AfterCommit != nil {
		r.cfg.AfterCommit(ctx)
	}
}
