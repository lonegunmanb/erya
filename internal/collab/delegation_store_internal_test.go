package collab

import (
	"errors"
	"reflect"
	"testing"
)

func TestDelegationScope_Valid(t *testing.T) {
	t.Parallel()

	if DelegationScopeEventsPoll != "events:poll" {
		t.Fatalf("DelegationScopeEventsPoll = %q, want events:poll", DelegationScopeEventsPoll)
	}
	if DelegationScopeObservationWrite != "observation:write" {
		t.Fatalf("DelegationScopeObservationWrite = %q, want observation:write", DelegationScopeObservationWrite)
	}

	for _, scope := range []DelegationScope{
		DelegationScopeDraftRead,
		DelegationScopeDraftWrite,
		DelegationScopeWikiPublish,
		DelegationScopeEventsPoll,
		DelegationScopeObservationWrite,
	} {
		if !scope.Valid() {
			t.Errorf("Valid(%q) = false, want true", scope)
		}
	}

	for _, scope := range []DelegationScope{
		"",
		"draft:delete",
		"events",
		"events:poll ",
		"events:polling",
		"observation",
		"observation:read",
		"observation:write ",
		"DRAFT:READ",
		"admin:all",
		"wiki:publish:extra",
	} {
		if scope.Valid() {
			t.Errorf("Valid(%q) = true, want false", scope)
		}
	}
}

func TestNormalizeDelegationScopes_AcceptsNewScopesAndFailsClosed(t *testing.T) {
	t.Parallel()

	got, err := normalizeDelegationScopes([]DelegationScope{
		DelegationScopeObservationWrite,
		DelegationScopeEventsPoll,
		DelegationScopeDraftRead,
		DelegationScopeEventsPoll,
		DelegationScopeObservationWrite,
	})
	if err != nil {
		t.Fatalf("normalizeDelegationScopes: %v", err)
	}
	want := []DelegationScope{
		DelegationScopeDraftRead,
		DelegationScopeEventsPoll,
		DelegationScopeObservationWrite,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalizeDelegationScopes = %v, want %v", got, want)
	}

	if _, err := normalizeDelegationScopes(nil); !errors.Is(err, ErrInvalidDelegation) {
		t.Fatalf("normalizeDelegationScopes(nil) error = %v, want ErrInvalidDelegation", err)
	}
	for _, bad := range []DelegationScope{
		"events:pol",
		"events:poll ",
		"observation:read",
		"observation:write ",
		"draft:rad",
		"wiki:published",
		"DRAFT:READ",
		"admin:all",
	} {
		if _, err := normalizeDelegationScopes([]DelegationScope{DelegationScopeEventsPoll, bad}); !errors.Is(err, ErrInvalidDelegation) {
			t.Fatalf("normalizeDelegationScopes(events:poll, %q) error = %v, want ErrInvalidDelegation", bad, err)
		}
	}
}
