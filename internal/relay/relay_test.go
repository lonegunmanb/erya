package relay_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
)

type invokerFunc func(ctx context.Context, actorType, actorID, method string, jsonPayload []byte) ([]byte, error)

func (f invokerFunc) InvokeActor(ctx context.Context, actorType, actorID, method string, jsonPayload []byte) ([]byte, error) {
	return f(ctx, actorType, actorID, method, jsonPayload)
}

type wakeCall struct {
	actorType string
	actorID   string
	method    string
	payload   string
}

func waitForSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestRelay_TurnLockedInvokerBlocksSelfAndCycleReentrancy(t *testing.T) {
	t.Parallel()

	t.Run("direct self invocation", func(t *testing.T) {
		t.Parallel()
		var baseCalls atomic.Int32
		base := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
			baseCalls.Add(1)
			return []byte(`{"accepted":true}`), nil
		})
		locked, enterTurn := relay.NewTurnLockedInvoker(base)
		ctx, release := enterTurn(context.Background(), "SpaceActor", "/general")
		defer release()

		_, err := locked.InvokeActor(ctx, "SpaceActor", "/general", "Emit", []byte(`{}`))
		if !errors.Is(err, relay.ErrReentrantTurnDeadlock) {
			t.Fatalf("InvokeActor() error = %v, want ErrReentrantTurnDeadlock", err)
		}
		if baseCalls.Load() != 0 {
			t.Fatalf("base invoker calls = %d, want 0", baseCalls.Load())
		}
	})

	t.Run("cycle A to B to A", func(t *testing.T) {
		t.Parallel()
		var baseCalls atomic.Int32
		var locked relay.ActorInvoker
		base := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
			baseCalls.Add(1)
			if actorType == "ActorB" && actorID == "b1" {
				_, err := locked.InvokeActor(ctx, "ActorA", "a1", "Back", payload)
				return nil, err
			}
			return []byte(`{"accepted":true}`), nil
		})
		locked, enterTurn := relay.NewTurnLockedInvoker(base)
		ctx, release := enterTurn(context.Background(), "ActorA", "a1")
		defer release()

		_, err := locked.InvokeActor(ctx, "ActorB", "b1", "Call", nil)
		if !errors.Is(err, relay.ErrReentrantTurnDeadlock) {
			t.Fatalf("nested InvokeActor() error = %v, want ErrReentrantTurnDeadlock", err)
		}
		if err == nil || !strings.Contains(err.Error(), "ActorA/a1") || !strings.Contains(err.Error(), "ActorB/b1") {
			t.Fatalf("deadlock error %v must mention held chain ActorA/a1 and ActorB/b1", err)
		}
		if baseCalls.Load() != 1 {
			t.Fatalf("base invoker calls = %d, want 1 (ActorA must not reach base)", baseCalls.Load())
		}
	})

	t.Run("allowed single hop", func(t *testing.T) {
		t.Parallel()
		var baseCalls atomic.Int32
		base := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
			baseCalls.Add(1)
			return []byte(`{"accepted":true}`), nil
		})
		locked, enterTurn := relay.NewTurnLockedInvoker(base)
		ctx, release := enterTurn(context.Background(), "ActorA", "a1")
		defer release()

		resp, err := locked.InvokeActor(ctx, "ActorB", "b1", "Call", []byte(`{"ok":true}`))
		if err != nil {
			t.Fatalf("InvokeActor() error = %v, want nil", err)
		}
		if string(resp) != `{"accepted":true}` {
			t.Fatalf("InvokeActor() response = %s, want accepted", resp)
		}
		if baseCalls.Load() != 1 {
			t.Fatalf("base invoker calls = %d, want 1", baseCalls.Load())
		}
	})

	t.Run("parallel sibling hops are race free and isolated", func(t *testing.T) {
		t.Parallel()
		var baseCalls atomic.Int32
		var locked relay.ActorInvoker
		base := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
			baseCalls.Add(1)
			if method == "Call" {
				sibling := "b1"
				if actorID == "b1" {
					sibling = "c1"
				}
				if _, err := locked.InvokeActor(ctx, "ActorB", sibling, "Sibling", payload); err != nil {
					return nil, err
				}
			}
			return []byte(`{"accepted":true}`), nil
		})
		locked, enterTurn := relay.NewTurnLockedInvoker(base)
		ctx, release := enterTurn(context.Background(), "ActorA", "a1")
		defer release()

		const goroutines = 64
		var wg sync.WaitGroup
		errCh := make(chan error, goroutines)
		for i := 0; i < goroutines; i++ {
			targetID := "b1"
			if i%2 == 1 {
				targetID = "c1"
			}
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				if _, err := locked.InvokeActor(ctx, "ActorB", id, "Call", nil); err != nil {
					errCh <- err
				}
			}(targetID)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("parallel InvokeActor() error = %v, want nil", err)
		}
		if got := baseCalls.Load(); got != goroutines*2 {
			t.Fatalf("base invoker calls = %d, want %d", got, goroutines*2)
		}
	})
}

func TestRelay_PerTargetFIFOAndCrossTargetParallelism(t *testing.T) {
	t.Parallel()

	const senderID = "sender"
	s2Started := make(chan struct{}, 1)
	s2Release := make(chan struct{})
	var s2ReleaseOnce sync.Once
	releaseS2 := func() { s2ReleaseOnce.Do(func() { close(s2Release) }) }

	var orderMu sync.Mutex
	var deliveredOrder []int
	acks := make(chan protocol.AckOutboxReq, 16)

	invoker := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
		if method == "AckOutbox" {
			var req protocol.AckOutboxReq
			if err := json.Unmarshal(payload, &req); err != nil {
				return nil, fmt.Errorf("decode ack: %w", err)
			}
			acks <- req
			return []byte(`{"cleared":true}`), nil
		}
		if actorType != "SpaceActor" {
			return nil, fmt.Errorf("unexpected target actor type %q", actorType)
		}
		if actorID == "s2" {
			s2Started <- struct{}{}
			select {
			case <-s2Release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []byte(`{"accepted":true}`), nil
		}
		var body struct {
			Seq int `json:"seq"`
		}
		if err := json.Unmarshal(payload, &body); err != nil {
			return nil, fmt.Errorf("decode payload: %w", err)
		}
		orderMu.Lock()
		deliveredOrder = append(deliveredOrder, body.Seq)
		orderMu.Unlock()
		return []byte(`{"accepted":true}`), nil
	})

	bus := relay.NewInMemoryBus(invoker, relay.BusOptions{WakeDelay: relay.NoWakeDelay})
	t.Cleanup(func() {
		releaseS2()
		_ = bus.Close()
	})

	publish := func(targetID, msgID string, seq int) error {
		payload, err := json.Marshal(struct {
			Seq int `json:"seq"`
		}{Seq: seq})
		if err != nil {
			return err
		}
		return bus.PublishOutbox(context.Background(), protocol.OutboxEnvelope{
			MessageID:       msgID,
			Boundary:        protocol.BoundarySpaceToJournal,
			SenderActorType: "SpaceActor",
			SenderActorID:   senderID,
			TargetActorType: "SpaceActor",
			TargetActorID:   targetID,
			TargetMethod:    "Deliver",
			Payload:         payload,
		})
	}

	if err := publish("s2", "m-s2", 0); err != nil {
		t.Fatalf("PublishOutbox(s2) error = %v", err)
	}
	waitForSignal(t, s2Started, "s2 worker to enter target invocation")

	for i := 1; i <= 5; i++ {
		if err := publish("s1", fmt.Sprintf("m-s1-%d", i), i); err != nil {
			t.Fatalf("PublishOutbox(s1 #%d) error = %v", i, err)
		}
	}

	ackOrder := make([]string, 0, 5)
	for len(ackOrder) < 5 {
		select {
		case req := <-acks:
			if !strings.HasPrefix(req.MessageID, "m-s1-") {
				t.Fatalf("unexpected ack while s2 blocked: %+v", req)
			}
			if req.Verdict != protocol.AckAccepted {
				t.Fatalf("ack %s verdict = %q, want %q", req.MessageID, req.Verdict, protocol.AckAccepted)
			}
			ackOrder = append(ackOrder, req.MessageID)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for s1 acks while s2 is blocked")
		}
	}

	orderMu.Lock()
	gotOrder := append([]int(nil), deliveredOrder...)
	orderMu.Unlock()
	if want := []int{1, 2, 3, 4, 5}; !slices.Equal(gotOrder, want) {
		t.Fatalf("s1 delivery order = %v, want %v", gotOrder, want)
	}
	if want := []string{"m-s1-1", "m-s1-2", "m-s1-3", "m-s1-4", "m-s1-5"}; !slices.Equal(ackOrder, want) {
		t.Fatalf("s1 ack order = %v, want %v", ackOrder, want)
	}

	releaseS2()
	select {
	case req := <-acks:
		if req.MessageID != "m-s2" || req.Verdict != protocol.AckAccepted {
			t.Fatalf("s2 ack = %+v, want message m-s2 accepted", req)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for s2 ack after release")
	}
	if err := bus.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

func TestRelay_WakeSingleFlightCoalescing(t *testing.T) {
	t.Parallel()

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondStarted := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }

	var calls atomic.Int32
	var recordMu sync.Mutex
	var records []wakeCall
	invoker := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
		recordMu.Lock()
		records = append(records, wakeCall{
			actorType: actorType,
			actorID:   actorID,
			method:    method,
			payload:   string(payload),
		})
		recordMu.Unlock()
		n := calls.Add(1)
		if n == 1 {
			close(firstEntered)
			select {
			case <-releaseFirst:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []byte(`{"accepted":true}`), nil
		}
		if n == 2 {
			close(secondStarted)
		}
		return []byte(`{"accepted":true}`), nil
	})

	bus := relay.NewInMemoryBus(invoker, relay.BusOptions{WakeDelay: relay.NoWakeDelay})
	t.Cleanup(func() {
		release()
		_ = bus.Close()
	})

	wake := protocol.WakeEnvelope{
		TargetActorType: "SpaceActor",
		TargetActorID:   "s1",
		TargetMethod:    "TryDispatch",
		Reason:          "initial",
	}
	if err := bus.PublishWake(context.Background(), wake); err != nil {
		t.Fatalf("PublishWake() error = %v", err)
	}
	waitForSignal(t, firstEntered, "first TryDispatch invocation")

	const storm = 50
	var wg sync.WaitGroup
	errCh := make(chan error, storm)
	for i := 0; i < storm; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := wake
			w.Reason = fmt.Sprintf("storm-%d", i)
			if err := bus.PublishWake(context.Background(), w); err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("PublishWake() error = %v, want nil", err)
	}

	release()
	waitForSignal(t, secondStarted, "coalesced tail TryDispatch invocation")
	if err := bus.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("InvokeActor calls = %d, want exactly 2", got)
	}

	recordMu.Lock()
	gotRecords := append([]wakeCall(nil), records...)
	recordMu.Unlock()
	if len(gotRecords) != 2 {
		t.Fatalf("recorded wake calls = %d, want 2", len(gotRecords))
	}
	want := wakeCall{actorType: "SpaceActor", actorID: "s1", method: "TryDispatch", payload: "{}"}
	for i, rec := range gotRecords {
		if rec != want {
			t.Fatalf("wake call[%d] = %+v, want %+v", i, rec, want)
		}
	}
}

func TestRelay_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("Axis1_invalid_envelopes_and_partial_sender", func(t *testing.T) {
		t.Parallel()

		t.Run("invalid envelope table", func(t *testing.T) {
			t.Parallel()
			cases := []struct {
				name string
				env  protocol.OutboxEnvelope
			}{
				{name: "zero envelope", env: protocol.OutboxEnvelope{}},
				{
					name: "missing message id",
					env: protocol.OutboxEnvelope{
						TargetActorType: "SpaceActor", TargetActorID: "s1", TargetMethod: "Apply",
					},
				},
				{
					name: "missing target actor type",
					env: protocol.OutboxEnvelope{
						MessageID: "m1", TargetActorID: "s1", TargetMethod: "Apply",
					},
				},
				{
					name: "missing target method",
					env: protocol.OutboxEnvelope{
						MessageID: "m1", TargetActorType: "SpaceActor", TargetActorID: "s1",
					},
				},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var calls atomic.Int32
					invoker := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
						calls.Add(1)
						return []byte(`{"accepted":true}`), nil
					})
					bus := relay.NewRelayBus(invoker, relay.BusOptions{})
					verdict := bus.HandleOutbox(context.Background(), tc.env)
					if verdict != protocol.AckStaleOrDeleted {
						t.Fatalf("HandleOutbox() verdict = %q, want %q", verdict, protocol.AckStaleOrDeleted)
					}
					if calls.Load() != 0 {
						t.Fatalf("InvokeActor calls = %d, want 0", calls.Load())
					}
				})
			}
		})

		t.Run("partial sender skips ack callback", func(t *testing.T) {
			t.Parallel()
			cases := []struct {
				name       string
				senderType string
				senderID   string
			}{
				{name: "sender type only", senderType: "SpaceActor"},
				{name: "sender id only", senderID: "sender"},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var calls atomic.Int32
					invoker := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
						calls.Add(1)
						if method == "AckOutbox" {
							t.Errorf("unexpected AckOutbox invocation")
						}
						return []byte(`{"accepted":true}`), nil
					})
					bus := relay.NewRelayBus(invoker, relay.BusOptions{})
					env := protocol.OutboxEnvelope{
						MessageID:       "m1",
						Boundary:        protocol.BoundarySpaceToJournal,
						SenderActorType: tc.senderType,
						SenderActorID:   tc.senderID,
						TargetActorType: "SpaceActor",
						TargetActorID:   "s1",
						TargetMethod:    "Apply",
					}
					if verdict := bus.HandleOutbox(context.Background(), env); verdict != protocol.AckAccepted {
						t.Fatalf("HandleOutbox() verdict = %q, want %q", verdict, protocol.AckAccepted)
					}
					if calls.Load() != 1 {
						t.Fatalf("InvokeActor calls = %d, want 1 (target only)", calls.Load())
					}
				})
			}
		})
	})

	t.Run("Axis2_poison_malformed_and_ack_fidelity", func(t *testing.T) {
		t.Parallel()
		networkErr := errors.New("connection reset")
		cases := []struct {
			name      string
			response  []byte
			invokeErr error
			ackErr    error
			want      protocol.AckVerdict
		}{
			{
				name:     "poison agent mode rejected",
				response: []byte(`{"error_code":"AGENT_MODE_REJECTED"}`),
				want:     protocol.AckStaleOrDeleted,
			},
			{
				name:     "poison not found",
				response: []byte(`{"error_code":"NOT_FOUND"}`),
				want:     protocol.AckStaleOrDeleted,
			},
			{
				name:     "poison stale epoch",
				response: []byte(`{"stale_epoch":true}`),
				want:     protocol.AckStaleOrDeleted,
			},
			{
				name:     "accepted",
				response: []byte(`{"accepted":true}`),
				want:     protocol.AckAccepted,
			},
			{
				name:     "duplicate no op",
				response: []byte(`{"duplicate":true}`),
				want:     protocol.AckDuplicateNoOp,
			},
			{
				name:     "malformed json",
				response: []byte(`not json`),
				want:     protocol.AckRetryableError,
			},
			{
				name:     "empty response",
				response: nil,
				want:     protocol.AckRetryableError,
			},
			{
				name:      "invoke network error",
				response:  []byte(`{"accepted":true}`),
				invokeErr: networkErr,
				want:      protocol.AckRetryableError,
			},
			{
				name:     "ack callback error ignored",
				response: []byte(`{"accepted":true}`),
				ackErr:   errors.New("ack failed"),
				want:     protocol.AckAccepted,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var targetCalls atomic.Int32
				var ackCalls atomic.Int32
				var ackReq protocol.AckOutboxReq
				invoker := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
					if method == "AckOutbox" {
						ackCalls.Add(1)
						if err := json.Unmarshal(payload, &ackReq); err != nil {
							return nil, err
						}
						if tc.ackErr != nil {
							return nil, tc.ackErr
						}
						return []byte(`{"cleared":true}`), nil
					}
					targetCalls.Add(1)
					return tc.response, tc.invokeErr
				})
				bus := relay.NewRelayBus(invoker, relay.BusOptions{})
				env := protocol.OutboxEnvelope{
					MessageID:       "m-classify",
					Boundary:        protocol.BoundarySpaceToJournal,
					SenderActorType: "SpaceActor",
					SenderActorID:   "sender",
					TargetActorType: "EventJournalActor",
					TargetActorID:   "global",
					TargetMethod:    "Append",
					Payload:         json.RawMessage(`{"event":"x"}`),
				}
				if verdict := bus.HandleOutbox(context.Background(), env); verdict != tc.want {
					t.Fatalf("HandleOutbox() verdict = %q, want %q", verdict, tc.want)
				}
				if targetCalls.Load() != 1 {
					t.Fatalf("target InvokeActor calls = %d, want 1 (no internal retry loop)", targetCalls.Load())
				}
				if ackCalls.Load() != 1 {
					t.Fatalf("AckOutbox calls = %d, want 1", ackCalls.Load())
				}
				if ackReq.MessageID != env.MessageID || ackReq.Verdict != tc.want {
					t.Fatalf("AckOutboxReq = %+v, want message %q verdict %q", ackReq, env.MessageID, tc.want)
				}
			})
		}
	})

	t.Run("Axis2_target_timeout_is_retryable", func(t *testing.T) {
		t.Parallel()
		var ackCalls atomic.Int32
		var ackReq protocol.AckOutboxReq
		invoker := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
			if method == "AckOutbox" {
				ackCalls.Add(1)
				_ = json.Unmarshal(payload, &ackReq)
				return []byte(`{"cleared":true}`), nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		})
		bus := relay.NewRelayBus(invoker, relay.BusOptions{
			StepRPCTimeout: 20 * time.Millisecond,
			AckRPCTimeout:  time.Second,
		})
		env := protocol.OutboxEnvelope{
			MessageID:       "m-timeout",
			Boundary:        protocol.BoundarySpaceToJournal,
			SenderActorType: "SpaceActor",
			SenderActorID:   "sender",
			TargetActorType: "SpaceActor",
			TargetActorID:   "s1",
			TargetMethod:    "Slow",
		}
		verdictCh := make(chan protocol.AckVerdict, 1)
		go func() {
			verdictCh <- bus.HandleOutbox(context.Background(), env)
		}()
		select {
		case verdict := <-verdictCh:
			if verdict != protocol.AckRetryableError {
				t.Fatalf("HandleOutbox() timeout verdict = %q, want %q", verdict, protocol.AckRetryableError)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for HandleOutbox step timeout")
		}
		if ackCalls.Load() != 1 {
			t.Fatalf("AckOutbox calls = %d, want 1", ackCalls.Load())
		}
		if ackReq.MessageID != env.MessageID || ackReq.Verdict != protocol.AckRetryableError {
			t.Fatalf("AckOutboxReq = %+v, want retryable verdict", ackReq)
		}
	})

	t.Run("Axis3_close_drains_queued_and_rejects_new", func(t *testing.T) {
		t.Parallel()
		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
		delivered := make(chan int, 3)
		var targetCalls atomic.Int32

		invoker := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
			if method == "AckOutbox" {
				return []byte(`{"cleared":true}`), nil
			}
			n := targetCalls.Add(1)
			if n == 1 {
				close(firstStarted)
				select {
				case <-releaseFirst:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			var body struct {
				N int `json:"n"`
			}
			if err := json.Unmarshal(payload, &body); err != nil {
				return nil, err
			}
			delivered <- body.N
			return []byte(`{"accepted":true}`), nil
		})

		bus := relay.NewInMemoryBus(invoker, relay.BusOptions{WakeDelay: relay.NoWakeDelay})
		t.Cleanup(func() {
			release()
			_ = bus.Close()
		})

		for i := 1; i <= 3; i++ {
			payload, err := json.Marshal(struct {
				N int `json:"n"`
			}{N: i})
			if err != nil {
				t.Fatalf("json.Marshal() error = %v", err)
			}
			env := protocol.OutboxEnvelope{
				MessageID:       fmt.Sprintf("m-drain-%d", i),
				Boundary:        protocol.BoundarySpaceToJournal,
				SenderActorType: "SpaceActor",
				SenderActorID:   "sender",
				TargetActorType: "SpaceActor",
				TargetActorID:   "s1",
				TargetMethod:    "Drain",
				Payload:         payload,
			}
			if err := bus.PublishOutbox(context.Background(), env); err != nil {
				t.Fatalf("PublishOutbox() error = %v", err)
			}
		}
		waitForSignal(t, firstStarted, "first queued outbox item")

		closeErrCh := make(chan error, 1)
		go func() {
			closeErrCh <- bus.Close()
		}()
		select {
		case err := <-closeErrCh:
			t.Fatalf("Close() returned before in-flight item drained: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
		release()
		select {
		case err := <-closeErrCh:
			if err != nil {
				t.Fatalf("Close() error = %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Close() to drain")
		}

		got := make([]int, 0, 3)
		for len(got) < 3 {
			select {
			case n := <-delivered:
				got = append(got, n)
			case <-time.After(time.Second):
				t.Fatalf("timed out draining delivered items, got %v", got)
			}
		}
		if want := []int{1, 2, 3}; !slices.Equal(got, want) {
			t.Fatalf("drained delivery order = %v, want %v", got, want)
		}

		if err := bus.PublishOutbox(context.Background(), protocol.OutboxEnvelope{
			MessageID: "late", TargetActorType: "SpaceActor", TargetActorID: "s1", TargetMethod: "Drain",
		}); !errors.Is(err, relay.ErrBusClosed) {
			t.Fatalf("PublishOutbox after Close error = %v, want ErrBusClosed", err)
		}
		if err := bus.PublishWake(context.Background(), protocol.WakeEnvelope{
			TargetActorType: "SpaceActor", TargetActorID: "s1", TargetMethod: "TryDispatch",
		}); !errors.Is(err, relay.ErrBusClosed) {
			t.Fatalf("PublishWake after Close error = %v, want ErrBusClosed", err)
		}
		if err := bus.Close(); err != nil {
			t.Fatalf("second Close() error = %v", err)
		}
	})

	t.Run("Axis4_utf8_payload_and_ack_fidelity", func(t *testing.T) {
		t.Parallel()
		payload := json.RawMessage(`{"text":"中文摘录\n\"引号\"\\path"}`)
		const wantID = "消息-001-✓"
		var targetPayload []byte
		var targetCalls atomic.Int32
		var ackCalls atomic.Int32
		var ackReq protocol.AckOutboxReq
		invoker := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
			if method == "AckOutbox" {
				ackCalls.Add(1)
				if err := json.Unmarshal(payload, &ackReq); err != nil {
					return nil, err
				}
				return []byte(`{"cleared":true}`), nil
			}
			targetCalls.Add(1)
			targetPayload = append([]byte(nil), payload...)
			return []byte(`{"accepted":true}`), nil
		})
		bus := relay.NewRelayBus(invoker, relay.BusOptions{})
		env := protocol.OutboxEnvelope{
			MessageID:       wantID,
			Boundary:        protocol.BoundarySpaceToJournal,
			SenderActorType: "SpaceActor",
			SenderActorID:   "发送者",
			TargetActorType: "EventJournalActor",
			TargetActorID:   "global",
			TargetMethod:    "Append",
			Payload:         payload,
		}
		if verdict := bus.HandleOutbox(context.Background(), env); verdict != protocol.AckAccepted {
			t.Fatalf("HandleOutbox() verdict = %q, want %q", verdict, protocol.AckAccepted)
		}
		if targetCalls.Load() != 1 || ackCalls.Load() != 1 {
			t.Fatalf("calls target=%d ack=%d, want 1/1", targetCalls.Load(), ackCalls.Load())
		}
		if string(targetPayload) != string(payload) {
			t.Fatalf("target payload = %s, want %s", targetPayload, payload)
		}
		if ackReq.MessageID != wantID || ackReq.Verdict != protocol.AckAccepted {
			t.Fatalf("AckOutboxReq = %+v, want id %q accepted", ackReq, wantID)
		}
	})

	t.Run("Axis5_close_idempotent_and_concurrent_publish_race_free", func(t *testing.T) {
		t.Parallel()
		invoker := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
			if method == "AckOutbox" {
				return []byte(`{"cleared":true}`), nil
			}
			return []byte(`{"accepted":true}`), nil
		})
		bus := relay.NewInMemoryBus(invoker, relay.BusOptions{DisableWakeWait: true})
		if err := bus.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		if err := bus.Close(); err != nil {
			t.Fatalf("second Close() error = %v", err)
		}
		if err := bus.PublishOutbox(context.Background(), protocol.OutboxEnvelope{
			MessageID: "m", TargetActorType: "ActorA", TargetActorID: "a1", TargetMethod: "M",
		}); !errors.Is(err, relay.ErrBusClosed) {
			t.Fatalf("PublishOutbox after Close error = %v, want ErrBusClosed", err)
		}
		if err := bus.PublishWake(context.Background(), protocol.WakeEnvelope{
			TargetActorType: "ActorA", TargetActorID: "a1", TargetMethod: "M",
		}); !errors.Is(err, relay.ErrBusClosed) {
			t.Fatalf("PublishWake after Close error = %v, want ErrBusClosed", err)
		}

		live := relay.NewInMemoryBus(invoker, relay.BusOptions{DisableWakeWait: true})
		const publishers = 16
		var wg sync.WaitGroup
		errCh := make(chan error, publishers*4)
		for i := 0; i < publishers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				for j := 0; j < 4; j++ {
					err := live.PublishOutbox(context.Background(), protocol.OutboxEnvelope{
						MessageID:       fmt.Sprintf("m-%d-%d", i, j),
						Boundary:        protocol.BoundarySpaceToJournal,
						SenderActorType: "Sender",
						SenderActorID:   "s",
						TargetActorType: "SpaceActor",
						TargetActorID:   fmt.Sprintf("t-%d", i),
						TargetMethod:    "Deliver",
					})
					if err != nil && !errors.Is(err, relay.ErrBusClosed) {
						errCh <- err
					}
					err = live.PublishWake(context.Background(), protocol.WakeEnvelope{
						TargetActorType: "SpaceActor",
						TargetActorID:   fmt.Sprintf("t-%d", i),
						TargetMethod:    "TryDispatch",
					})
					if err != nil && !errors.Is(err, relay.ErrBusClosed) {
						errCh <- err
					}
				}
			}(i)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := live.Close(); err != nil {
				errCh <- err
			}
		}()
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("concurrent publish/close error = %v", err)
		}
		if err := live.Close(); err != nil {
			t.Fatalf("repeat Close() error = %v", err)
		}
	})

	t.Run("Axis5_wake_delay_normalization", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			opts relay.BusOptions
		}{
			{name: "default delay", opts: relay.BusOptions{}},
			{name: "explicit positive delay", opts: relay.BusOptions{WakeDelay: time.Millisecond}},
			{name: "disable wake wait overrides long delay", opts: relay.BusOptions{WakeDelay: time.Hour, DisableWakeWait: true}},
			{name: "no wake delay", opts: relay.BusOptions{WakeDelay: relay.NoWakeDelay}},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				invoked := make(chan struct{}, 1)
				invoker := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
					select {
					case invoked <- struct{}{}:
					default:
					}
					return []byte(`{"accepted":true}`), nil
				})
				bus := relay.NewInMemoryBus(invoker, tc.opts)
				t.Cleanup(func() { _ = bus.Close() })
				if err := bus.PublishWake(context.Background(), protocol.WakeEnvelope{
					TargetActorType: "SpaceActor",
					TargetActorID:   "s1",
					TargetMethod:    "TryDispatch",
				}); err != nil {
					t.Fatalf("PublishWake() error = %v", err)
				}
				select {
				case <-invoked:
				case <-time.After(time.Second):
					t.Fatalf("wake not invoked with opts %+v", tc.opts)
				}
				if err := bus.Close(); err != nil {
					t.Fatalf("Close() error = %v", err)
				}
			})
		}
	})

	t.Run("Axis5_wake_coalescer_closed_contract", func(t *testing.T) {
		t.Parallel()
		invoker := invokerFunc(func(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
			return []byte(`{"accepted":true}`), nil
		})
		coalescer := relay.NewWakeCoalescer(invoker, relay.BusOptions{WakeDelay: relay.NoWakeDelay})
		wake := protocol.WakeEnvelope{
			TargetActorType: "SpaceActor",
			TargetActorID:   "s1",
			TargetMethod:    "TryDispatch",
		}
		if err := coalescer.Trigger(context.Background(), wake); err != nil {
			t.Fatalf("Trigger() error = %v", err)
		}
		if err := coalescer.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		if err := coalescer.Close(); err != nil {
			t.Fatalf("second Close() error = %v", err)
		}
		if err := coalescer.Trigger(context.Background(), wake); !errors.Is(err, relay.ErrBusClosed) {
			t.Fatalf("Trigger() after Close error = %v, want ErrBusClosed", err)
		}
	})
}
