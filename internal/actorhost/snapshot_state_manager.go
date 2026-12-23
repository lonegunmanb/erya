package actorhost

import (
	"context"
	"sync"
	"time"

	"github.com/dapr/go-sdk/actor"

	"github.com/lonegunmanb/erya/internal/actorrt"
)

// publishingStateManager is an actorhost-local StateManagerContext wrapper.
// It observes the persisted actor envelope passed to Set and publishes its
// immutable domain snapshot only after the delegated Save succeeds, so the
// shared actor runtime does not need host-specific callbacks.
type publishingStateManager[TCtrl any, TDom any] struct {
	inner   actor.StateManagerContext
	publish func(TDom)

	mu      sync.Mutex
	pending *actorrt.PersistedEnvelope[TCtrl, TDom]
}

func newPublishingStateManager[TCtrl any, TDom any](
	inner actor.StateManagerContext,
	publish func(TDom),
) *publishingStateManager[TCtrl, TDom] {
	return &publishingStateManager[TCtrl, TDom]{inner: inner, publish: publish}
}

var _ actor.StateManagerContext = (*publishingStateManager[struct{}, struct{}])(nil)

func (m *publishingStateManager[TCtrl, TDom]) Add(ctx context.Context, stateName string, value any) error {
	return m.inner.Add(ctx, stateName, value)
}

func (m *publishingStateManager[TCtrl, TDom]) Get(ctx context.Context, stateName string, reply any) error {
	return m.inner.Get(ctx, stateName, reply)
}

func (m *publishingStateManager[TCtrl, TDom]) Set(ctx context.Context, stateName string, value any) error {
	if err := m.inner.Set(ctx, stateName, value); err != nil {
		if stateName == actorrt.KeyActorEnvelope {
			m.clearPending()
		}
		return err
	}
	if stateName != actorrt.KeyActorEnvelope {
		return nil
	}
	env, ok := value.(actorrt.PersistedEnvelope[TCtrl, TDom])
	if !ok {
		if ptr, ptrOK := value.(*actorrt.PersistedEnvelope[TCtrl, TDom]); ptrOK && ptr != nil {
			env = *ptr
			ok = true
		}
	}
	if !ok {
		m.clearPending()
		return nil
	}
	m.mu.Lock()
	m.pending = &env
	m.mu.Unlock()
	return nil
}

func (m *publishingStateManager[TCtrl, TDom]) SetWithTTL(ctx context.Context, stateName string, value any, ttl time.Duration) error {
	return m.inner.SetWithTTL(ctx, stateName, value, ttl)
}

func (m *publishingStateManager[TCtrl, TDom]) Remove(ctx context.Context, stateName string) error {
	if stateName == actorrt.KeyActorEnvelope {
		m.clearPending()
	}
	return m.inner.Remove(ctx, stateName)
}

func (m *publishingStateManager[TCtrl, TDom]) Contains(ctx context.Context, stateName string) (bool, error) {
	return m.inner.Contains(ctx, stateName)
}

func (m *publishingStateManager[TCtrl, TDom]) Save(ctx context.Context) error {
	m.mu.Lock()
	pending := m.pending
	m.pending = nil
	m.mu.Unlock()
	if err := m.inner.Save(ctx); err != nil {
		return err
	}
	if pending != nil && m.publish != nil {
		m.publish(pending.Domain)
	}
	return nil
}

func (m *publishingStateManager[TCtrl, TDom]) Flush(ctx context.Context) {
	m.clearPending()
	m.inner.Flush(ctx)
}

func (m *publishingStateManager[TCtrl, TDom]) clearPending() {
	m.mu.Lock()
	m.pending = nil
	m.mu.Unlock()
}
