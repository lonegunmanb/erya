package relay

import (
	"context"
	"sync"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type outboxQueue struct {
	items  []protocol.OutboxEnvelope
	notify chan struct{}
}

type InMemoryBus struct {
	relay *RelayBus
	wake  *WakeCoalescer
	bgCtx context.Context

	mu        sync.Mutex
	queues    map[string]*outboxQueue
	closed    bool
	stopCh    chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

var _ protocol.Publisher = (*InMemoryBus)(nil)

func NewInMemoryBus(invoker ActorInvoker, opts BusOptions) *InMemoryBus {
	normalized := normalizeBusOptions(opts)
	return &InMemoryBus{
		relay:  &RelayBus{invoker: invoker, opts: normalized},
		wake:   NewWakeCoalescer(invoker, normalized),
		bgCtx:  context.Background(),
		queues: make(map[string]*outboxQueue),
		stopCh: make(chan struct{}),
	}
}

func (b *InMemoryBus) PublishOutbox(_ context.Context, env protocol.OutboxEnvelope) error {
	key := env.TargetActorType + "/" + env.TargetActorID

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return ErrBusClosed
	}
	queue, ok := b.queues[key]
	if !ok {
		queue = &outboxQueue{notify: make(chan struct{}, 1)}
		b.queues[key] = queue
		b.wg.Add(1)
		go b.outboxWorker(key, queue)
	}
	queue.items = append(queue.items, env)
	select {
	case queue.notify <- struct{}{}:
	default:
	}
	b.mu.Unlock()
	return nil
}

func (b *InMemoryBus) outboxWorker(key string, queue *outboxQueue) {
	defer b.wg.Done()
	for {
		env, ok := b.popOutbox(key, queue)
		if !ok {
			return
		}
		if env != nil {
			b.relay.HandleOutbox(b.bgCtx, *env)
			continue
		}
		select {
		case <-queue.notify:
		case <-b.stopCh:
		}
	}
}

func (b *InMemoryBus) popOutbox(key string, queue *outboxQueue) (*protocol.OutboxEnvelope, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(queue.items) > 0 {
		env := queue.items[0]
		queue.items[0] = protocol.OutboxEnvelope{}
		queue.items = queue.items[1:]
		return &env, true
	}
	if b.closed {
		delete(b.queues, key)
		return nil, false
	}
	return nil, true
}

func (b *InMemoryBus) PublishWake(ctx context.Context, wake protocol.WakeEnvelope) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return ErrBusClosed
	}
	return b.wake.Trigger(ctx, wake)
}

func (b *InMemoryBus) Close() error {
	b.closeOnce.Do(func() {
		b.mu.Lock()
		b.closed = true
		close(b.stopCh)
		b.mu.Unlock()
	})
	_ = b.wake.Close()
	b.wg.Wait()
	return nil
}
