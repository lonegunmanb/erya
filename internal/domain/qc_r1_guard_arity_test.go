package domain_test

import (
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
)

func TestQCReproGuardArity65(t *testing.T) {
	clause := `external_eligible(E) :- confirmed_checklist(E` + strings.Repeat(`,"yes"`, 64) + `).`
	guard := process055RuleDef("external_eligible", clause)
	manifest := process055Manifest(t, guard)
	args := []string{view055A}
	for range 64 {
		args = append(args, "yes")
	}
	fact := domain.GroundedFact{
		FactKey:              domain.CanonicalFactKey("checklist", args),
		Predicate:            "checklist",
		Args:                 args,
		Status:               domain.StatusSupported,
		SupportingRootObsIDs: []string{"obs:completed-checklist"},
	}
	rule := process055ViewingRule()
	rule.match, rule.external = "", guard.ID

	got := evaluateProcess055(t, process055Input{
		manifest:   manifest,
		facts:      domain.EvalSnapshot{OrderedFacts: []domain.GroundedFact{fact}},
		coverage:   domain.CompleteInputCoverage(),
		instances:  []process055Instance{process055Lease(lease055A)},
		deliveries: []process055Delivery{{view055A, view055}},
		rules:      []process055Rule{rule},
	})
	if got.truth[rule.id] != domain.GuardTrue || len(got.projections) != 1 {
		t.Fatalf("supported 65-argument premise should fire transition: %+v", got)
	}

	// Deterministic check: mismatched 65th argument deterministically evaluates to GuardFalse with 0 transitions.
	mismatchArgs := append([]string(nil), args...)
	mismatchArgs[64] = "no"
	mismatchFact := domain.GroundedFact{
		FactKey:              domain.CanonicalFactKey("checklist", mismatchArgs),
		Predicate:            "checklist",
		Args:                 mismatchArgs,
		Status:               domain.StatusSupported,
		SupportingRootObsIDs: []string{"obs:completed-checklist-no"},
	}
	gotMismatch := evaluateProcess055(t, process055Input{
		manifest:   manifest,
		facts:      domain.EvalSnapshot{OrderedFacts: []domain.GroundedFact{mismatchFact}},
		coverage:   domain.CompleteInputCoverage(),
		instances:  []process055Instance{process055Lease(lease055A)},
		deliveries: []process055Delivery{{view055A, view055}},
		rules:      []process055Rule{rule},
	})
	if gotMismatch.truth[rule.id] != domain.GuardFalse || len(gotMismatch.projections) != 0 {
		t.Fatalf("mismatched 65-argument premise should deterministically not fire: %+v", gotMismatch)
	}
}
