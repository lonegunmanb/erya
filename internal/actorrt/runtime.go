package actorrt

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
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

type OutboxMessageBinder interface {
	BindOutboxMessage(messageID string)
}

type OutboxAckReclaimer interface {
	ReclaimOutbox(messageID string)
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
	Clock             func() time.Time
}

type Runtime[TCtrl any, TDom any] struct {
	cfg         Config[TCtrl, TDom]
	saveMu      sync.Mutex
	lastSave    []byte
	transformed map[string]struct{}
	liveMu      sync.Mutex
	live        map[string]int64
	cacheMu     sync.Mutex
	cachedEnv   *PersistedEnvelope[TCtrl, TDom]
	cachedVer   uint64
	cachedValid bool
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
	var raw []byte
	if r.cfg.RepairControl != nil {
		raw, err = json.Marshal(env)
	} else {
		raw, err = persistedEnvelopeBytes(ctx, sm, env)
	}
	if err != nil {
		return PersistedEnvelope[TCtrl, TDom]{}, err
	}
	r.saveMu.Lock()
	r.lastSave = raw
	r.transformed = outboxIDSet(env.Outbox)
	r.saveMu.Unlock()
	return env, nil
}

type stateVersionProvider interface {
	stateVersion(ctx context.Context, stateName string) (uint64, bool, error)
}

// LoadEnvelopeReadOnly returns a snapshot envelope for read-only query actions.
// When the state manager exposes a monotonic version, the decoded envelope is
// cached until that version changes; callers must not mutate the returned domain.
func (r *Runtime[TCtrl, TDom]) LoadEnvelopeReadOnly(ctx context.Context, sm actor.StateManagerContext, initCtrl func() TCtrl, initDom func() TDom) (PersistedEnvelope[TCtrl, TDom], error) {
	if provider, ok := sm.(stateVersionProvider); ok {
		version, exists, err := provider.stateVersion(ctx, KeyActorEnvelope)
		if err == nil && exists {
			r.cacheMu.Lock()
			if r.cachedValid && r.cachedVer == version && r.cachedEnv != nil {
				env := *r.cachedEnv
				r.cacheMu.Unlock()
				return env, nil
			}
			r.cacheMu.Unlock()
			env, loadErr := r.LoadEnvelope(ctx, sm, initCtrl, initDom)
			if loadErr != nil {
				return env, loadErr
			}
			afterVersion, afterExists, afterErr := provider.stateVersion(ctx, KeyActorEnvelope)
			if afterErr == nil && afterExists && afterVersion == version {
				copyEnv := env
				r.cacheMu.Lock()
				r.cachedEnv = &copyEnv
				r.cachedVer = version
				r.cachedValid = true
				r.cacheMu.Unlock()
			}
			return env, nil
		}
	}
	return r.LoadEnvelope(ctx, sm, initCtrl, initDom)
}

func (r *Runtime[TCtrl, TDom]) invalidateReadOnlyCache() {
	r.cacheMu.Lock()
	r.cachedEnv = nil
	r.cachedValid = false
	r.cacheMu.Unlock()
}

type rawStateProvider interface {
	RawState(ctx context.Context, stateName string) ([]byte, bool, error)
}

func persistedEnvelopeBytes[TCtrl any, TDom any](
	ctx context.Context,
	sm actor.StateManagerContext,
	env PersistedEnvelope[TCtrl, TDom],
) ([]byte, error) {
	if provider, ok := sm.(rawStateProvider); ok {
		raw, found, err := provider.RawState(ctx, KeyActorEnvelope)
		if err == nil && found {
			return raw, nil
		}
	}
	return json.Marshal(env)
}

func outboxIDSet(outbox []protocol.OutboxEnvelope) map[string]struct{} {
	seen := make(map[string]struct{}, len(outbox))
	for i := range outbox {
		if outbox[i].MessageID != "" {
			seen[outbox[i].MessageID] = struct{}{}
		}
	}
	return seen
}

func (r *Runtime[TCtrl, TDom]) StageOutbox(env *PersistedEnvelope[TCtrl, TDom], actorID string, boundary protocol.HandoffBoundary, targetActor, targetID, targetMethod string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	env.NextOutboxSeq++
	messageID := fmt.Sprintf("%s:%s:%d", r.cfg.ActorType, actorID, env.NextOutboxSeq)
	if binder, ok := any(&env.Domain).(OutboxMessageBinder); ok {
		binder.BindOutboxMessage(messageID)
	}
	env.Outbox = append(env.Outbox, protocol.OutboxEnvelope{
		MessageID:       messageID,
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
	r.invalidateReadOnlyCache()
	r.saveMu.Lock()
	defer r.saveMu.Unlock()

	if r.cfg.BeforeSave != nil {
		if err := r.cfg.BeforeSave(ctx, &nextEnv); err != nil {
			r.failSave(ctx, sm, &nextEnv, err)
			return err
		}
	}
	if r.cfg.TransformOutgoing != nil {
		for i := range nextEnv.Outbox {
			if _, ok := r.transformed[nextEnv.Outbox[i].MessageID]; ok {
				continue
			}
			nextEnv.Outbox[i] = r.cfg.TransformOutgoing(nextEnv.Control, nextEnv.Domain, nextEnv.Outbox[i])
		}
	}
	raw, err := json.Marshal(nextEnv)
	if err != nil {
		r.failSave(ctx, sm, &nextEnv, err)
		return err
	}
	if r.cfg.SkipUnchangedSave && bytes.Equal(raw, r.lastSave) {
		r.transformed = outboxIDSet(nextEnv.Outbox)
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
	r.transformed = outboxIDSet(nextEnv.Outbox)
	EmitTransitionTrace(r.cfg.ActorType, actorID, action, nextEnv.Control, len(nextEnv.Outbox))
	return nil
}

func (r *Runtime[TCtrl, TDom]) failSave(ctx context.Context, sm actor.StateManagerContext, env *PersistedEnvelope[TCtrl, TDom], cause error) {
	r.invalidateReadOnlyCache()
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
	if reclaimer, ok := any(&env.Domain).(OutboxAckReclaimer); ok {
		reclaimer.ReclaimOutbox(messageID)
	}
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

func (r *Runtime[TCtrl, TDom]) now() time.Time {
	if r.cfg.Clock != nil {
		return r.cfg.Clock()
	}
	return time.Now()
}

func (r *Runtime[TCtrl, TDom]) ArmReminderDeadline(env *PersistedEnvelope[TCtrl, TDom], name string, ttl time.Duration) bool {
	if _, exists := env.ReminderDeadlines[name]; exists {
		return false
	}
	deadlines := make(map[string]int64, len(env.ReminderDeadlines)+1)
	for existing, deadline := range env.ReminderDeadlines {
		deadlines[existing] = deadline
	}
	deadlines[name] = r.now().Add(ttl).UnixNano()
	env.ReminderDeadlines = deadlines
	return true
}

func (r *Runtime[TCtrl, TDom]) ClearReminderDeadline(env *PersistedEnvelope[TCtrl, TDom], name string) bool {
	if _, exists := env.ReminderDeadlines[name]; !exists {
		return false
	}
	if len(env.ReminderDeadlines) == 1 {
		env.ReminderDeadlines = nil
		return true
	}
	deadlines := make(map[string]int64, len(env.ReminderDeadlines)-1)
	for existing, deadline := range env.ReminderDeadlines {
		if existing != name {
			deadlines[existing] = deadline
		}
	}
	env.ReminderDeadlines = deadlines
	return true
}

type reminderDispatchKey struct{}

func WithReminderDispatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, reminderDispatchKey{}, true)
}

func IsReminderDispatch(ctx context.Context) bool {
	_, ok := ctx.Value(reminderDispatchKey{}).(bool)
	return ok
}

func (r *Runtime[TCtrl, TDom]) ReminderRemaining(env PersistedEnvelope[TCtrl, TDom], name string) (time.Duration, bool) {
	deadline, ok := env.ReminderDeadlines[name]
	if !ok {
		return 0, false
	}
	return time.Unix(0, deadline).Sub(r.now()), true
}

// PendingReminderDurations returns each persisted reminder with its remaining duration.
func (r *Runtime[TCtrl, TDom]) PendingReminderDurations(env PersistedEnvelope[TCtrl, TDom]) map[string]time.Duration {
	out := make(map[string]time.Duration, len(env.ReminderDeadlines))
	for name, deadline := range env.ReminderDeadlines {
		out[name] = time.Unix(0, deadline).Sub(r.now())
	}
	return out
}

// MarkReminderRegistered records that the scheduler acknowledged a reminder for
// the given absolute Unix-nano deadline on this actor activation.
func (r *Runtime[TCtrl, TDom]) MarkReminderRegistered(name string, deadline int64) {
	r.liveMu.Lock()
	if r.live == nil {
		r.live = make(map[string]int64)
	}
	r.live[name] = deadline
	r.liveMu.Unlock()
}

// ReminderRegistered reports whether the scheduler already acknowledged the
// reminder for exactly this persisted deadline on this actor activation.
func (r *Runtime[TCtrl, TDom]) ReminderRegistered(name string, deadline int64) bool {
	r.liveMu.Lock()
	defer r.liveMu.Unlock()
	got, ok := r.live[name]
	return ok && got == deadline
}

// ClearReminderRegistered forgets any acknowledged live reminder state.
func (r *Runtime[TCtrl, TDom]) ClearReminderRegistered(name string) {
	r.liveMu.Lock()
	delete(r.live, name)
	r.liveMu.Unlock()
}

// ClearReminderRegisteredIf forgets acknowledged live reminder state only when
// it still belongs to the given persisted deadline, preserving a successor
// lease's scheduler acknowledgement.
func (r *Runtime[TCtrl, TDom]) ClearReminderRegisteredIf(name string, deadline int64) {
	r.liveMu.Lock()
	if r.live != nil && r.live[name] == deadline {
		delete(r.live, name)
	}
	r.liveMu.Unlock()
}

// CompensateReminderRegistration reverts only the control fields and reminder
// deadline changed by a failed reminder-armed action, and only while the
// current persisted envelope still matches that action's post-state (lease
// fencing). Concurrent domain mutations, outbox entries, and sequence numbers
// are preserved.
func (r *Runtime[TCtrl, TDom]) CompensateReminderRegistration(
	current, preEnv, postEnv PersistedEnvelope[TCtrl, TDom],
	reminderName string,
	fields []string,
) (PersistedEnvelope[TCtrl, TDom], bool, error) {
	curCtrl := reflect.ValueOf(current.Control)
	preCtrl := reflect.ValueOf(preEnv.Control)
	postCtrl := reflect.ValueOf(postEnv.Control)
	if curCtrl.Kind() != reflect.Struct || preCtrl.Kind() != reflect.Struct || postCtrl.Kind() != reflect.Struct {
		return current, false, fmt.Errorf("actorrt: control type must be a struct")
	}
	for _, field := range fields {
		curField := curCtrl.FieldByName(field)
		postField := postCtrl.FieldByName(field)
		preField := preCtrl.FieldByName(field)
		if !curField.IsValid() || !postField.IsValid() || !preField.IsValid() {
			return current, false, fmt.Errorf("actorrt: unknown control field %q", field)
		}
		if !curField.CanInterface() || !postField.CanInterface() {
			return current, false, fmt.Errorf("actorrt: unexported control field %q", field)
		}
		if !reflect.DeepEqual(curField.Interface(), postField.Interface()) {
			return current, false, nil
		}
	}
	postDeadline, postHas := postEnv.ReminderDeadlines[reminderName]
	preDeadline, preHas := preEnv.ReminderDeadlines[reminderName]
	deadlineChanged := postHas && (!preHas || preDeadline != postDeadline)
	if deadlineChanged {
		curDeadline, curHas := current.ReminderDeadlines[reminderName]
		if !curHas || curDeadline != postDeadline {
			return current, false, nil
		}
	}
	next := detachEnvelope(current)
	nextCtrl := reflect.ValueOf(&next.Control).Elem()
	for _, field := range fields {
		nextCtrl.FieldByName(field).Set(preCtrl.FieldByName(field))
	}
	if deadlineChanged {
		delete(next.ReminderDeadlines, reminderName)
		if len(next.ReminderDeadlines) == 0 {
			next.ReminderDeadlines = nil
		}
	}
	return next, true, nil
}
