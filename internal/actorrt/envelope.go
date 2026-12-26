package actorrt

import (
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/lonegunmanb/erya/internal/protocol"
)

const KeyActorEnvelope = "erya:actor:envelope"

var (
	ErrGuardRejected           = errors.New("actorrt: precondition guard rejected")
	ErrBranchContractViolation = errors.New("actorrt: domain outcome violated BranchRequire contract")
	ErrUndeclaredOutcome       = errors.New("actorrt: undeclared domain outcome enum value")
	ErrReminderExpired         = errors.New("actorrt: reminder deadline expired")
)

type PersistedEnvelope[TCtrl any, TDom any] struct {
	Control       TCtrl                     `json:"control"`
	Domain        TDom                      `json:"domain"`
	Outbox        []protocol.OutboxEnvelope `json:"outbox,omitempty"` //nolint:tmgocheck // internal actor persistence envelope, not an API response DTO; omitempty keeps nil/empty outbox identical on disk
	NextOutboxSeq uint64                    `json:"next_outbox_seq,omitempty"`
	// ReminderDeadlines stores absolute Unix-nano deadlines for scheduled reminders
	// so retries, contention, and cold activation preserve the original expiry.
	ReminderDeadlines map[string]int64 `json:"reminder_deadlines,omitempty"` //nolint:tmgocheck // internal actor persistence envelope, not an API response DTO; omitempty keeps nil/empty deadlines identical on disk
}

// CloneDomain returns a deep copy of dom, preferring a domain Clone method over JSON round-tripping.
func CloneDomain[TDom any](dom TDom) (TDom, error) {
	if cloner, ok := any(dom).(interface{ Clone() TDom }); ok {
		return cloner.Clone(), nil
	}
	raw, err := json.Marshal(dom)
	if err != nil {
		var zero TDom
		return zero, err
	}
	var out TDom
	if err := json.Unmarshal(raw, &out); err != nil {
		var zero TDom
		return zero, err
	}
	return out, nil
}

func detachEnvelope[TCtrl any, TDom any](env PersistedEnvelope[TCtrl, TDom]) PersistedEnvelope[TCtrl, TDom] {
	var outbox []protocol.OutboxEnvelope
	if len(env.Outbox) > 0 {
		outbox = make([]protocol.OutboxEnvelope, len(env.Outbox))
		for i := range env.Outbox {
			outbox[i] = env.Outbox[i]
			outbox[i].Payload = slices.Clone(env.Outbox[i].Payload)
		}
	}
	env.Outbox = outbox
	if len(env.ReminderDeadlines) > 0 {
		deadlines := make(map[string]int64, len(env.ReminderDeadlines))
		for k, v := range env.ReminderDeadlines {
			deadlines[k] = v
		}
		env.ReminderDeadlines = deadlines
	}
	return env
}

// SortedKeys returns the keys of m in ascending order, or nil when m is empty.
func SortedKeys[K cmp.Ordered, V any](m map[K]V) []K {
	if len(m) == 0 {
		return nil
	}
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func SetHas[T cmp.Ordered](set []T, item T) bool {
	return slices.Contains(set, item)
}

func SetLen[T cmp.Ordered](set []T) int {
	return len(set)
}

func SetPeek[T cmp.Ordered](set []T) T {
	if len(set) == 0 {
		var zero T
		return zero
	}
	return set[0]
}

func SetInsert[T cmp.Ordered](set []T, item T) []T {
	out := slices.Clone(set)
	if !slices.Contains(out, item) {
		out = append(out, item)
	}
	slices.Sort(out)
	return out
}

func SetRemove[T cmp.Ordered](set []T, item T) []T {
	out := slices.Clone(set)
	return slices.DeleteFunc(out, func(v T) bool { return v == item })
}

func SeqLen[T comparable](seq []T) int {
	return len(seq)
}

func SeqHas[T comparable](seq []T, item T) bool {
	return slices.Contains(seq, item)
}

func SeqHead[T comparable](seq []T) T {
	if len(seq) == 0 {
		var zero T
		return zero
	}
	return seq[0]
}

func SeqTail[T comparable](seq []T) []T {
	if len(seq) <= 1 {
		return nil
	}
	return slices.Clone(seq[1:])
}

func SeqAppend[T comparable](seq []T, item T) []T {
	out := slices.Clone(seq)
	return append(out, item)
}

func SeqPrepend[T comparable](item T, seq []T) []T {
	out := make([]T, 0, len(seq)+1)
	out = append(out, item)
	out = append(out, seq...)
	return out
}

func SeqRemove[T comparable](seq []T, item T) []T {
	out := slices.Clone(seq)
	return slices.DeleteFunc(out, func(v T) bool { return v == item })
}

func MapGet[K cmp.Ordered, V any](m map[K]V, key K) V {
	if m == nil {
		var zero V
		return zero
	}
	return m[key]
}

func MapSet[K cmp.Ordered, V any](m map[K]V, key K, val V) map[K]V {
	out := maps.Clone(m)
	if out == nil {
		out = make(map[K]V, 1)
	}
	out[key] = val
	return out
}
