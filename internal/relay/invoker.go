package relay

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

var ErrReentrantTurnDeadlock = errors.New("relay: synchronous re-entrant actor turn deadlock detected")

// ActorInvoker abstracts Dapr InvokeActor and in-memory test routers.
type ActorInvoker interface {
	InvokeActor(ctx context.Context, actorType, actorID, method string, jsonPayload []byte) ([]byte, error)
}

// EnterTurnFunc marks (actorType, actorID) as held on the returned context until release() is called.
type EnterTurnFunc func(ctx context.Context, actorType, actorID string) (context.Context, func())

type heldTurnsKey struct{}

func heldTurnsFromContext(ctx context.Context) []string {
	held, _ := ctx.Value(heldTurnsKey{}).([]string)
	return held
}

func contextWithHeldTurn(ctx context.Context, actorType, actorID string) context.Context {
	held := heldTurnsFromContext(ctx)
	next := append(slices.Clone(held), actorType+"/"+actorID)
	return context.WithValue(ctx, heldTurnsKey{}, next)
}

type turnLockedInvoker struct {
	base ActorInvoker
}

// NewTurnLockedInvoker wraps base to reject synchronous re-entrant actor turns.
func NewTurnLockedInvoker(base ActorInvoker) (ActorInvoker, EnterTurnFunc) {
	invoker := &turnLockedInvoker{base: base}
	enter := func(ctx context.Context, actorType, actorID string) (context.Context, func()) {
		return contextWithHeldTurn(ctx, actorType, actorID), func() {}
	}
	return invoker, enter
}

func (i *turnLockedInvoker) InvokeActor(ctx context.Context, actorType, actorID, method string, jsonPayload []byte) ([]byte, error) {
	held := heldTurnsFromContext(ctx)
	targetKey := actorType + "/" + actorID
	if slices.Contains(held, targetKey) {
		return nil, fmt.Errorf("%w: chain %v -> %s.%s", ErrReentrantTurnDeadlock, held, targetKey, method)
	}
	childCtx := contextWithHeldTurn(ctx, actorType, actorID)
	return i.base.InvokeActor(childCtx, actorType, actorID, method, jsonPayload)
}
