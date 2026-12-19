package protocol

import (
	"encoding/json"
	"fmt"
)

type OutboxState string

const (
	OutboxIdle       OutboxState = "IDLE"
	OutboxPendingAck OutboxState = "PENDING_ACK"
	OutboxSettled    OutboxState = "SETTLED"
)

type OutboxDirective struct {
	NextState       OutboxState
	ClearOutboxItem bool
}

var (
	allBoundaries = []HandoffBoundary{
		BoundarySpaceToJournal,
		BoundaryCatalogToSpace,
		BoundarySpaceToCatalog,
		BoundarySymlinkProjection,
	}
	allOutboxStates = []OutboxState{
		OutboxIdle,
		OutboxPendingAck,
		OutboxSettled,
	}
	allAckVerdicts = []AckVerdict{
		AckAccepted,
		AckDuplicateNoOp,
		AckStaleOrDeleted,
		AckRetryableError,
	}
)

var poisonAckErrorCodes = map[string]bool{
	"NOT_FOUND":           true,
	"STALE_EPOCH":         true,
	"INVALID_INPUT":       true,
	"PERMISSION_DENIED":   true,
	"AGENT_MODE_REJECTED": true,
	"INVALID_SPACE_PATH":  true,
}

// LookupOutboxTransition returns the deterministic settlement directive for a
// legal (boundary, state, verdict) triple, failing closed on unknown inputs.
func LookupOutboxTransition(boundary HandoffBoundary, state OutboxState, verdict AckVerdict) (OutboxDirective, bool) {
	if !containsBoundary(boundary) || !containsOutboxState(state) || !containsAckVerdict(verdict) {
		return OutboxDirective{}, false
	}
	switch verdict {
	case AckAccepted, AckDuplicateNoOp, AckStaleOrDeleted:
		return OutboxDirective{NextState: OutboxSettled, ClearOutboxItem: true}, true
	case AckRetryableError:
		if state == OutboxSettled {
			return OutboxDirective{NextState: OutboxSettled, ClearOutboxItem: false}, true
		}
		return OutboxDirective{NextState: OutboxPendingAck, ClearOutboxItem: false}, true
	default:
		return OutboxDirective{}, false
	}
}

// ValidateOutboxTable checks completeness and fail-closed behavior of the transition table.
func ValidateOutboxTable() error {
	for _, boundary := range allBoundaries {
		for _, state := range allOutboxStates {
			for _, verdict := range allAckVerdicts {
				got, ok := LookupOutboxTransition(boundary, state, verdict)
				if !ok {
					return fmt.Errorf("protocol: missing outbox transition for (%q, %q, %q)", boundary, state, verdict)
				}
				want := expectedOutboxDirective(state, verdict)
				if got != want {
					return fmt.Errorf("protocol: outbox transition (%q, %q, %q) = %+v, want %+v",
						boundary, state, verdict, got, want)
				}
			}
		}
	}
	probes := []struct {
		name     string
		boundary HandoffBoundary
		state    OutboxState
		verdict  AckVerdict
	}{
		{name: "unknown boundary", boundary: "UNKNOWN", state: OutboxIdle, verdict: AckAccepted},
		{name: "unknown state", boundary: BoundarySpaceToJournal, state: "UNKNOWN", verdict: AckAccepted},
		{name: "unknown verdict", boundary: BoundarySpaceToJournal, state: OutboxIdle, verdict: "UNKNOWN"},
	}
	for _, probe := range probes {
		if _, ok := LookupOutboxTransition(probe.boundary, probe.state, probe.verdict); ok {
			return fmt.Errorf("protocol: outbox table must fail closed for %s", probe.name)
		}
	}
	return nil
}

func expectedOutboxDirective(state OutboxState, verdict AckVerdict) OutboxDirective {
	switch verdict {
	case AckAccepted, AckDuplicateNoOp, AckStaleOrDeleted:
		return OutboxDirective{NextState: OutboxSettled, ClearOutboxItem: true}
	case AckRetryableError:
		if state == OutboxSettled {
			return OutboxDirective{NextState: OutboxSettled, ClearOutboxItem: false}
		}
		return OutboxDirective{NextState: OutboxPendingAck, ClearOutboxItem: false}
	default:
		return OutboxDirective{}
	}
}

func containsBoundary(b HandoffBoundary) bool {
	for _, candidate := range allBoundaries {
		if candidate == b {
			return true
		}
	}
	return false
}

func containsOutboxState(s OutboxState) bool {
	for _, candidate := range allOutboxStates {
		if candidate == s {
			return true
		}
	}
	return false
}

func containsAckVerdict(v AckVerdict) bool {
	for _, candidate := range allAckVerdicts {
		if candidate == v {
			return true
		}
	}
	return false
}

type ackProbeCamel struct {
	Accepted     *bool
	OK           *bool
	Duplicate    bool
	StaleEpoch   bool
	IgnoredStale bool
	ErrorCode    string
}

type ackProbeSnake struct {
	Accepted     *bool  `json:"accepted"`
	OK           *bool  `json:"ok"`
	Duplicate    bool   `json:"duplicate"`
	StaleEpoch   bool   `json:"stale_epoch"`
	IgnoredStale bool   `json:"ignored_stale"`
	ErrorCode    string `json:"error_code"`
}

// ClassifyAckVerdict maps a remote acknowledgement response into a deterministic verdict.
func ClassifyAckVerdict(boundary HandoffBoundary, rawResp []byte, invokeErr error) AckVerdict {
	if invokeErr != nil {
		return AckRetryableError
	}
	var camel ackProbeCamel
	if err := json.Unmarshal(rawResp, &camel); err != nil {
		return AckRetryableError
	}
	var snake ackProbeSnake
	if err := json.Unmarshal(rawResp, &snake); err != nil {
		return AckRetryableError
	}
	accepted := firstBoolPtr(camel.Accepted, snake.Accepted)
	okFlag := firstBoolPtr(camel.OK, snake.OK)
	duplicate := camel.Duplicate || snake.Duplicate
	stale := camel.StaleEpoch || snake.StaleEpoch || camel.IgnoredStale || snake.IgnoredStale
	errorCode := camel.ErrorCode
	if errorCode == "" {
		errorCode = snake.ErrorCode
	}
	if stale || poisonAckErrorCodes[errorCode] {
		return AckStaleOrDeleted
	}
	if duplicate {
		return AckDuplicateNoOp
	}
	if (accepted != nil && *accepted) || (okFlag != nil && *okFlag) {
		return AckAccepted
	}
	return AckRetryableError
}

func firstBoolPtr(a, b *bool) *bool {
	if a != nil {
		return a
	}
	return b
}
