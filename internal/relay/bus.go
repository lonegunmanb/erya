package relay

import (
	"context"
	"encoding/json"
	"time"

	"github.com/lonegunmanb/erya/internal/protocol"
)

// NoWakeDelay explicitly disables the wake coalescing delay.
const NoWakeDelay time.Duration = -1

type BusOptions struct {
	StepRPCTimeout  time.Duration // <=0 时默认 protocol.DefaultStepRPCTimeout (30s)
	AckRPCTimeout   time.Duration // <=0 时默认 protocol.DefaultFastActorRPCTimeout (5s)
	WakeDelay       time.Duration // <0 时置 0；==0 时默认 protocol.DefaultRelayWakeDelay (10ms)；测试可显式传 NoWakeDelay
	DisableWakeWait bool          // true 时 WakeDelay 强制为 0，单测零等待
}

type RelayBus struct {
	invoker ActorInvoker
	opts    BusOptions
}

func normalizeBusOptions(opts BusOptions) BusOptions {
	if opts.StepRPCTimeout <= 0 {
		opts.StepRPCTimeout = protocol.DefaultStepRPCTimeout
	}
	if opts.AckRPCTimeout <= 0 {
		opts.AckRPCTimeout = protocol.DefaultFastActorRPCTimeout
	}
	switch {
	case opts.DisableWakeWait || opts.WakeDelay < 0:
		opts.WakeDelay = 0
	case opts.WakeDelay == 0:
		opts.WakeDelay = protocol.DefaultRelayWakeDelay
	}
	return opts
}

func NewRelayBus(invoker ActorInvoker, opts BusOptions) *RelayBus {
	return &RelayBus{invoker: invoker, opts: normalizeBusOptions(opts)}
}

func (b *RelayBus) HandleOutbox(ctx context.Context, env protocol.OutboxEnvelope) protocol.AckVerdict {
	if env.MessageID == "" || env.TargetActorType == "" || env.TargetMethod == "" {
		return protocol.AckStaleOrDeleted
	}

	stepCtx, cancel := context.WithTimeout(ctx, b.opts.StepRPCTimeout)
	rawResp, invokeErr := b.invoker.InvokeActor(stepCtx, env.TargetActorType, env.TargetActorID, env.TargetMethod, env.Payload)
	cancel()

	verdict := protocol.ClassifyAckVerdict(env.Boundary, rawResp, invokeErr)
	b.writeBackAck(ctx, env, verdict)
	return verdict
}

func (b *RelayBus) writeBackAck(ctx context.Context, env protocol.OutboxEnvelope, verdict protocol.AckVerdict) {
	if env.SenderActorType == "" || env.SenderActorID == "" {
		return
	}
	ackBytes, _ := json.Marshal(protocol.AckOutboxReq{MessageID: env.MessageID, Verdict: verdict})
	ackCtx, ackCancel := context.WithTimeout(context.WithoutCancel(ctx), b.opts.AckRPCTimeout)
	defer ackCancel()
	_, _ = b.invoker.InvokeActor(ackCtx, env.SenderActorType, env.SenderActorID, "AckOutbox", ackBytes)
}
