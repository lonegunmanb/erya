package relay

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/lonegunmanb/erya/internal/protocol"
)

var ErrBusClosed = errors.New("relay: bus closed")

type wakeEntry struct {
	running bool
	pending bool
}

type WakeCoalescer struct {
	invoker ActorInvoker
	opts    BusOptions

	mu      sync.Mutex
	entries map[string]*wakeEntry
	closed  bool
	stopCh  chan struct{}
	wg      sync.WaitGroup
}

func NewWakeCoalescer(invoker ActorInvoker, opts BusOptions) *WakeCoalescer {
	return &WakeCoalescer{
		invoker: invoker,
		opts:    normalizeBusOptions(opts),
		entries: make(map[string]*wakeEntry),
		stopCh:  make(chan struct{}),
	}
}

func wakeKey(wake protocol.WakeEnvelope) string {
	return wake.TargetActorType + "/" + wake.TargetActorID + "/" + wake.TargetMethod
}

// Trigger schedules a single-flight wake invocation for the wake key.
func (c *WakeCoalescer) Trigger(_ context.Context, wake protocol.WakeEnvelope) error {
	key := wakeKey(wake)

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrBusClosed
	}
	if entry, ok := c.entries[key]; ok {
		entry.pending = true
		return nil
	}
	entry := &wakeEntry{running: true}
	c.entries[key] = entry
	c.wg.Add(1)
	go c.run(key, wake, entry)
	return nil
}

func (c *WakeCoalescer) waitWakeDelay() bool {
	if c.opts.WakeDelay <= 0 {
		return !c.isStopped()
	}
	timer := time.NewTimer(c.opts.WakeDelay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-c.stopCh:
		return false
	}
}

func (c *WakeCoalescer) isStopped() bool {
	select {
	case <-c.stopCh:
		return true
	default:
		return false
	}
}

func (c *WakeCoalescer) invoke(wake protocol.WakeEnvelope) {
	stepCtx, cancel := context.WithTimeout(context.Background(), c.opts.StepRPCTimeout)
	defer cancel()
	_, _ = c.invoker.InvokeActor(stepCtx, wake.TargetActorType, wake.TargetActorID, wake.TargetMethod, []byte("{}"))
}

func (c *WakeCoalescer) run(key string, wake protocol.WakeEnvelope, entry *wakeEntry) {
	defer c.wg.Done()
	for {
		if !c.waitWakeDelay() {
			c.finish(key, entry)
			return
		}
		c.invoke(wake)

		c.mu.Lock()
		if c.closed || !entry.pending {
			entry.running = false
			delete(c.entries, key)
			c.mu.Unlock()
			return
		}
		entry.pending = false
		c.mu.Unlock()
	}
}

func (c *WakeCoalescer) finish(key string, entry *wakeEntry) {
	c.mu.Lock()
	entry.running = false
	entry.pending = false
	delete(c.entries, key)
	c.mu.Unlock()
}

func (c *WakeCoalescer) Close() error {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		close(c.stopCh)
	}
	c.mu.Unlock()
	c.wg.Wait()
	return nil
}
