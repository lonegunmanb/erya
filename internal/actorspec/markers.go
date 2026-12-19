package actorspec

import (
	"cmp"
	"time"
)

type Domain interface{ IsActorDomain() }
type Effects interface{ IsActorEffects() }

type Ctx struct{}

func (c *Ctx) Require(cond bool)                                                    {}
func (c *Ctx) BranchRequire(cond bool)                                              {}
func (c *Ctx) SingleFlight()                                                        {}
func (c *Ctx) Emit(boundary, targetActor, targetID, targetMethod string, kv ...any) {}
func (c *Ctx) WakeSelf(targetMethod, reason string)                                 {}
func (c *Ctx) ScheduleReminder(name string, ttl time.Duration)                      {}
func (c *Ctx) CancelReminder(name string)                                           {}

func Eval[TOut comparable](call TOut, err ...error) TOut { return call }
func DomainResp[TResp any]() TResp                       { var z TResp; return z }
func PinID[T comparable](id T) T                         { return id }

func SetHas[T cmp.Ordered](set []T, item T) bool { return false }
func SetLen[T cmp.Ordered](set []T) int          { return 0 }
func SetPeek[T cmp.Ordered](set []T) T           { var z T; return z }
func SetAdd[T cmp.Ordered](set *[]T, item T)     {}
func SetDel[T cmp.Ordered](set *[]T, item T)     {}

func SeqLen[T comparable](seq []T) int             { return 0 }
func SeqHas[T comparable](seq []T, item T) bool    { return false }
func SeqHead[T comparable](seq []T) T              { var z T; return z }
func SeqTail[T comparable](seq []T) []T            { return nil }
func SeqAppend[T comparable](seq []T, item T) []T  { return nil }
func SeqPrepend[T comparable](item T, seq []T) []T { return nil }
func SeqRemove[T comparable](seq []T, item T) []T  { return nil }

func MapGet[K cmp.Ordered, V any](m map[K]V, key K) V       { var z V; return z }
func MapSet[K cmp.Ordered, V any](m *map[K]V, key K, val V) {}

func Implies(lhs, rhs bool) bool { return !lhs || rhs }
func OutboxEmpty() bool          { return true }
