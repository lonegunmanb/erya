package domain

import (
	"fmt"
	"strconv"
	"strings"
)

// GuardTruth is the five-state adjudication projection used by process guards.
type GuardTruth string

const (
	GuardTruthTrue      GuardTruth = "TRUE"
	GuardTruthFalse     GuardTruth = "FALSE"
	GuardTruthUnknown   GuardTruth = "UNKNOWN"
	GuardTruthContested GuardTruth = "CONTESTED"

	GuardTrue      = GuardTruthTrue
	GuardFalse     = GuardTruthFalse
	GuardUnknown   = GuardTruthUnknown
	GuardContested = GuardTruthContested
)

func (t GuardTruth) Valid() bool {
	switch t {
	case GuardTruthTrue, GuardTruthFalse, GuardTruthUnknown, GuardTruthContested:
		return true
	default:
		return false
	}
}

func (t GuardTruth) Effective() GuardTruth {
	if t == "" {
		return GuardTruthUnknown
	}
	return t
}

func (t GuardTruth) Known() bool {
	return t == GuardTruthTrue || t == GuardTruthFalse
}

// Coverage outcome tokens required by slice 056 for incomplete inputs.
const (
	CoverageOutcomePendingObservation   = "PENDING_OBSERVATION"
	CoverageOutcomeInsufficientCoverage = "INSUFFICIENT_COVERAGE"
)

// InputCoverage describes whether an input set was complete for adjudication.
// Outcome carries the caller-facing outcome token (PENDING_OBSERVATION or
// INSUFFICIENT_COVERAGE), while Reason retains the detailed diagnostic cause.
type InputCoverage struct {
	Complete bool   `json:"complete"`
	Outcome  string `json:"outcome,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

func CompleteInputCoverage() InputCoverage {
	return InputCoverage{Complete: true}
}

func IncompleteInputCoverage(reason string) InputCoverage {
	return InputCoverage{Complete: false, Outcome: CoverageOutcomeInsufficientCoverage, Reason: reason}
}

func (c InputCoverage) Effective() InputCoverage {
	if c.Complete {
		out := c
		out.Outcome = ""
		return out
	}
	if strings.TrimSpace(c.Reason) == "" {
		c.Reason = "INCOMPLETE"
	}
	if strings.TrimSpace(c.Outcome) == "" {
		c.Outcome = CoverageOutcomeInsufficientCoverage
	}
	return c
}

// TransitionProjection is an adjudicated process transition projection.
// The stable dedup tuple is (InstanceID, ProcessDefVersion, Dimension, RuleID,
// EventID, PrevStateID).
type TransitionProjection struct {
	InstanceID         string        `json:"instance_id"`
	ProcessDefID       string        `json:"process_def_id,omitempty"`
	ProcessDefVersion  uint64        `json:"process_def_version"`
	Dimension          string        `json:"dimension,omitempty"`
	RuleID             string        `json:"rule_id"`
	EventID            string        `json:"event_id"`
	PrevStateID        string        `json:"prev_state_id,omitempty"`
	NextStateID        string        `json:"next_state_id,omitempty"`
	GuardTruth         GuardTruth    `json:"guard_truth,omitempty"`
	InputCoverage      InputCoverage `json:"input_coverage"`
	SupportingClaimIDs []string      `json:"supporting_claim_ids,omitempty"`
}

func (p TransitionProjection) DedupKey() string {
	return TransitionProjectionDedupKey(
		p.InstanceID,
		p.ProcessDefVersion,
		p.Dimension,
		p.RuleID,
		p.EventID,
		p.PrevStateID,
	)
}

func TransitionProjectionDedupKey(
	instanceID string,
	processDefVersion uint64,
	dimension, ruleID, eventID, prevStateID string,
) string {
	parts := []string{
		strconv.Quote(instanceID),
		strconv.FormatUint(processDefVersion, 10),
		strconv.Quote(dimension),
		strconv.Quote(ruleID),
		strconv.Quote(eventID),
		strconv.Quote(prevStateID),
	}
	return strings.Join(parts, "|")
}

func (p TransitionProjection) Validate() error {
	if strings.TrimSpace(p.InstanceID) == "" {
		return fmt.Errorf("%w: transition projection instance_id is required", ErrInvalidInput)
	}
	if p.ProcessDefVersion == 0 {
		return fmt.Errorf("%w: transition projection process_def_version must be positive", ErrInvalidInput)
	}
	if strings.TrimSpace(p.RuleID) == "" {
		return fmt.Errorf("%w: transition projection rule_id is required", ErrInvalidInput)
	}
	if strings.TrimSpace(p.EventID) == "" {
		return fmt.Errorf("%w: transition projection event_id is required", ErrInvalidInput)
	}
	if p.GuardTruth != "" && !p.GuardTruth.Valid() {
		return fmt.Errorf("%w: guard truth must be TRUE, FALSE, UNKNOWN, or CONTESTED", ErrInvalidInput)
	}
	return nil
}
