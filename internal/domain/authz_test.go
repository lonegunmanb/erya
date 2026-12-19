package domain_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func newModePtr(mode domain.AgentMode) *domain.AgentMode {
	return &mode
}

func userPrincipal(id string) protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: id}
}

func agentPrincipal(id, onBehalfOf string) protocol.CallerPrincipal {
	return protocol.CallerPrincipal{
		Kind:           protocol.PrincipalAgent,
		IdentityID:     id,
		OnBehalfOfUser: onBehalfOf,
	}
}

func systemPrincipal(id string) protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalSystem, IdentityID: id}
}

func mustBootstrap(t *testing.T, adminID string) domain.CatalogState {
	t.Helper()
	cat, err := domain.NewBootstrapCatalogState(adminID)
	if err != nil {
		t.Fatalf("NewBootstrapCatalogState(%q) error: %v", adminID, err)
	}
	return cat
}

func mustCreateSpace(
	t *testing.T,
	cat domain.CatalogState,
	actor protocol.CallerPrincipal,
	path string,
	mode *domain.AgentMode,
	fence bool,
) domain.CatalogState {
	t.Helper()
	next, err := domain.CreateSpace(cat, actor, path, mode, fence)
	if err != nil {
		t.Fatalf("CreateSpace(%q) error: %v", path, err)
	}
	return next
}

func mustSetMode(
	t *testing.T,
	cat domain.CatalogState,
	actor protocol.CallerPrincipal,
	path string,
	mode *domain.AgentMode,
) domain.CatalogState {
	t.Helper()
	next, err := domain.SetSpaceAgentMode(cat, actor, path, mode)
	if err != nil {
		t.Fatalf("SetSpaceAgentMode(%q) error: %v", path, err)
	}
	return next
}

func mustSetFence(
	t *testing.T,
	cat domain.CatalogState,
	actor protocol.CallerPrincipal,
	path string,
	enabled bool,
) domain.CatalogState {
	t.Helper()
	next, err := domain.SetVaultFence(cat, actor, path, enabled)
	if err != nil {
		t.Fatalf("SetVaultFence(%q, %v) error: %v", path, enabled, err)
	}
	return next
}

func mustGrant(
	t *testing.T,
	cat domain.CatalogState,
	actor protocol.CallerPrincipal,
	path string,
	subjectID string,
	mask domain.PermissionMask,
) domain.CatalogState {
	t.Helper()
	next, err := domain.GrantPermission(cat, actor, path, subjectID, mask)
	if err != nil {
		t.Fatalf("GrantPermission(%q, %q) error: %v", path, subjectID, err)
	}
	return next
}

func mustSetCeiling(
	t *testing.T,
	cat domain.CatalogState,
	actor protocol.CallerPrincipal,
	ceiling domain.AgentCeiling,
) domain.CatalogState {
	t.Helper()
	next, err := domain.SetAgentCeiling(cat, actor, ceiling)
	if err != nil {
		t.Fatalf("SetAgentCeiling(%q) error: %v", ceiling.AgentID, err)
	}
	return next
}

func assertPerm(
	t *testing.T,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	space string,
	want domain.PermissionMask,
) {
	t.Helper()
	got, err := domain.EffectivePermissions(cat, principal, space)
	if err != nil {
		t.Fatalf("EffectivePermissions(%s, %q) error: %v", principal.IdentityID, space, err)
	}
	if got != want {
		t.Fatalf("EffectivePermissions(%s, %q) = %d, want %d", principal.IdentityID, space, got, want)
	}
}

func TestSpacePath_NormalizeAncestorsAndLCA(t *testing.T) {
	t.Parallel()

	normalizeCases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "root", raw: "/", want: "/"},
		{name: "general", raw: "/general", want: "/general"},
		{name: "nested", raw: "/china/shanghai/pudong", want: "/china/shanghai/pudong"},
		{name: "allowed punctuation", raw: "/a/b_c-d/0z", want: "/a/b_c-d/0z"},
		{name: "exact max length", raw: "/" + strings.Repeat("a", 255), want: "/" + strings.Repeat("a", 255)},
	}
	for _, tc := range normalizeCases {
		t.Run("normalize/"+tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := domain.NormalizeSpacePath(tc.raw)
			if err != nil {
				t.Fatalf("NormalizeSpacePath(%q) error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("NormalizeSpacePath(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	target, err := domain.ParseSpaceTarget("/china/shanghai/pudong@case-42")
	if err != nil {
		t.Fatalf("ParseSpaceTarget case target error: %v", err)
	}
	if target.BasePath != "/china/shanghai/pudong" || target.CaseID != "case-42" {
		t.Fatalf("ParseSpaceTarget case target = %+v, want BasePath=/china/shanghai/pudong CaseID=case-42", target)
	}
	if _, err := domain.NormalizeSpacePath("/china/shanghai/pudong@case-42"); !errors.Is(err, domain.ErrInvalidSpacePath) {
		t.Fatalf("NormalizeSpacePath(case target) error = %v, want ErrInvalidSpacePath", err)
	}

	rootCase, err := domain.ParseSpaceTarget("/@case-7")
	if err != nil {
		t.Fatalf("ParseSpaceTarget(/@case-7) error: %v", err)
	}
	if rootCase.BasePath != "/" || rootCase.CaseID != "case-7" {
		t.Fatalf("ParseSpaceTarget(/@case-7) = %+v, want BasePath=/ CaseID=case-7", rootCase)
	}

	ancestorCases := []struct {
		path string
		want []string
	}{
		{path: "/", want: []string{"/"}},
		{path: "/a", want: []string{"/", "/a"}},
		{path: "/a/b", want: []string{"/", "/a", "/a/b"}},
		{path: "/a/b/c", want: []string{"/", "/a", "/a/b", "/a/b/c"}},
	}
	for _, tc := range ancestorCases {
		got, err := domain.AncestorChain(tc.path)
		if err != nil {
			t.Fatalf("AncestorChain(%q) error: %v", tc.path, err)
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("AncestorChain(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
	if _, err := domain.AncestorChain("/a@case-1"); !errors.Is(err, domain.ErrInvalidSpacePath) {
		t.Fatalf("AncestorChain(case target) error = %v, want ErrInvalidSpacePath", err)
	}

	ancestorBoolCases := []struct {
		ancestor string
		child    string
		want     bool
	}{
		{ancestor: "/", child: "/a", want: true},
		{ancestor: "/a", child: "/a/b", want: true},
		{ancestor: "/a", child: "/a/b/c", want: true},
		{ancestor: "/a/b", child: "/a", want: false},
		{ancestor: "/a", child: "/a", want: false},
		{ancestor: "/a", child: "/ab", want: false},
		{ancestor: "/", child: "/", want: false},
		{ancestor: "/A", child: "/a/b", want: false},
		{ancestor: "/a", child: "/a@case-1", want: false},
		{ancestor: "", child: "/a", want: false},
	}
	for _, tc := range ancestorBoolCases {
		if got := domain.IsStrictAncestor(tc.ancestor, tc.child); got != tc.want {
			t.Fatalf("IsStrictAncestor(%q, %q) = %v, want %v", tc.ancestor, tc.child, got, tc.want)
		}
	}

	lcaCases := []struct {
		name  string
		paths []string
		want  string
	}{
		{name: "siblings", paths: []string{"/sales/pudong", "/sales/xuhui"}, want: "/sales"},
		{name: "disjoint", paths: []string{"/sales/pudong", "/hr/payroll"}, want: "/"},
		{name: "prefix chain", paths: []string{"/a/b/c", "/a/b/d", "/a/b"}, want: "/a/b"},
		{name: "root", paths: []string{"/"}, want: "/"},
		{name: "single nested", paths: []string{"/a/b"}, want: "/a/b"},
	}
	for _, tc := range lcaCases {
		t.Run("lca/"+tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := domain.LowestCommonAncestor(tc.paths)
			if err != nil {
				t.Fatalf("LowestCommonAncestor(%v) error: %v", tc.paths, err)
			}
			if got != tc.want {
				t.Fatalf("LowestCommonAncestor(%v) = %q, want %q", tc.paths, got, tc.want)
			}
		})
	}
	if _, err := domain.LowestCommonAncestor(nil); !errors.Is(err, domain.ErrInvalidSpacePath) {
		t.Fatalf("LowestCommonAncestor(nil) error = %v, want ErrInvalidSpacePath", err)
	}
	if _, err := domain.LowestCommonAncestor([]string{"/a", "/a/../b"}); !errors.Is(err, domain.ErrInvalidSpacePath) {
		t.Fatalf("LowestCommonAncestor(invalid) error = %v, want ErrInvalidSpacePath", err)
	}
	if _, err := domain.LowestCommonAncestor([]string{"/a@case-1"}); !errors.Is(err, domain.ErrInvalidSpacePath) {
		t.Fatalf("LowestCommonAncestor(case target) error = %v, want ErrInvalidSpacePath", err)
	}
}

func TestEffectivePermissions_DualPrincipalIntersectionAndVaultFence(t *testing.T) {
	t.Parallel()

	admin := userPrincipal("user:admin")
	alice := userPrincipal("user:alice")
	hrLead := userPrincipal("user:hr_lead")
	cat := mustBootstrap(t, "user:admin")

	cat = mustCreateSpace(t, cat, admin, "/internal", nil, false)
	cat = mustGrant(t, cat, admin, "/internal", "user:alice", domain.PermRead|domain.PermWrite)
	cat = mustCreateSpace(t, cat, admin, "/internal/eng", nil, false)
	cat = mustCreateSpace(t, cat, admin, "/internal/hr", nil, false)
	cat = mustGrant(t, cat, admin, "/internal/hr", "user:admin", domain.PermAll)
	cat = mustSetFence(t, cat, admin, "/internal/hr", true)
	cat = mustGrant(t, cat, admin, "/internal/hr", "user:hr_lead", domain.PermRead|domain.PermWrite)

	assertPerm(t, cat, alice, "/internal", domain.PermRead|domain.PermWrite)
	assertPerm(t, cat, alice, "/internal/eng", domain.PermRead|domain.PermWrite)
	assertPerm(t, cat, alice, "/internal/hr", domain.PermNone)
	assertPerm(t, cat, hrLead, "/internal/hr", domain.PermRead|domain.PermWrite)
	assertPerm(t, cat, alice, "/internal@case-42", domain.PermRead|domain.PermWrite)

	cat = mustSetCeiling(t, cat, admin, domain.AgentCeiling{
		AgentID:         "agent:assistant",
		MaxPerm:         domain.PermAll,
		AllowedPrefixes: []string{"/internal"},
	})
	assistantOnAlice := agentPrincipal("agent:assistant", "user:alice")
	assertPerm(t, cat, assistantOnAlice, "/internal", domain.PermRead|domain.PermWrite)
	assertPerm(t, cat, assistantOnAlice, "/internal/hr", domain.PermNone)
	assertPerm(t, cat, assistantOnAlice, "/general", domain.PermNone)

	cat = mustGrant(t, cat, admin, "/internal", "user:alice", domain.PermAll)
	assertPerm(t, cat, alice, "/internal", domain.PermAll)

	cat = mustSetCeiling(t, cat, admin, domain.AgentCeiling{
		AgentID:         "agent:readonly_bot",
		MaxPerm:         domain.PermRead,
		AllowedPrefixes: []string{"/internal"},
	})
	readonlyOnAlice := agentPrincipal("agent:readonly_bot", "user:alice")
	got := mustEffectivePerm(t, cat, readonlyOnAlice, "/internal")
	if got != domain.PermRead || got.Has(domain.PermWrite) || got.Has(domain.PermGovern) {
		t.Fatalf("readonly bot effective perm = %d, want PermRead only", got)
	}

	cat = mustSetCeiling(t, cat, admin, domain.AgentCeiling{
		AgentID:         "agent:collector",
		MaxPerm:         domain.PermAll,
		AllowedPrefixes: []string{"/internal"},
	})
	if stored := cat.AgentCeilings["agent:collector"]; stored.MaxPerm.Has(domain.PermGovern) {
		t.Fatalf("stored ceiling max perm = %d, must strip PermGovern", stored.MaxPerm)
	}
	cat = mustGrant(t, cat, admin, "/internal", "agent:collector", domain.PermAll)
	assertPerm(t, cat, agentPrincipal("agent:collector", ""), "/internal", domain.PermRead|domain.PermWrite)
	assertPerm(t, cat, agentPrincipal("agent:unregistered", ""), "/internal", domain.PermNone)
	assertPerm(t, cat, agentPrincipal("agent:unregistered", "user:alice"), "/internal", domain.PermNone)

	system := systemPrincipal("system:sync")
	assertPerm(t, cat, system, "/internal/hr", domain.PermRead|domain.PermWrite)
	if mustEffectivePerm(t, cat, system, "/internal/hr").Has(domain.PermGovern) {
		t.Fatalf("SYSTEM must never receive PermGovern")
	}

	if _, err := domain.EffectivePermissions(cat, alice, "/missing"); !errors.Is(err, domain.ErrSpaceNotFound) {
		t.Fatalf("EffectivePermissions(missing) error = %v, want ErrSpaceNotFound", err)
	}
	if _, err := domain.EffectivePermissions(cat, protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "bad"}, "/internal"); !errors.Is(err, protocol.ErrInvalidPrincipal) {
		t.Fatalf("EffectivePermissions(invalid principal) error = %v, want ErrInvalidPrincipal", err)
	}
	if _, err := domain.EffectivePermissions(cat, alice, "/internal/../escape"); !errors.Is(err, domain.ErrInvalidSpacePath) {
		t.Fatalf("EffectivePermissions(invalid path) error = %v, want ErrInvalidSpacePath", err)
	}

	mode, err := domain.EffectiveAgentMode(cat, "/")
	if err != nil || mode != domain.AgentModeReadOnly {
		t.Fatalf("EffectiveAgentMode(/) = (%q, %v), want READ_ONLY", mode, err)
	}
	mode, err = domain.EffectiveAgentMode(cat, "/general")
	if err != nil || mode != domain.AgentModeReviewRequired {
		t.Fatalf("EffectiveAgentMode(/general) = (%q, %v), want REVIEW_REQUIRED", mode, err)
	}
	cat = mustCreateSpace(t, cat, admin, "/general/sandbox", nil, false)
	mode, err = domain.EffectiveAgentMode(cat, "/general/sandbox")
	if err != nil || mode != domain.AgentModeReviewRequired {
		t.Fatalf("EffectiveAgentMode(/general/sandbox) = (%q, %v), want inherited REVIEW_REQUIRED", mode, err)
	}
	cat = mustSetMode(t, cat, admin, "/general/sandbox", newModePtr(domain.AgentModeAutopilot))
	mode, err = domain.EffectiveAgentMode(cat, "/general/sandbox@case-9")
	if err != nil || mode != domain.AgentModeAutopilot {
		t.Fatalf("EffectiveAgentMode(case target) = (%q, %v), want AUTOPILOT", mode, err)
	}
	cat = mustSetMode(t, cat, admin, "/general/sandbox", nil)
	mode, err = domain.EffectiveAgentMode(cat, "/general/sandbox")
	if err != nil || mode != domain.AgentModeReviewRequired {
		t.Fatalf("EffectiveAgentMode(cleared override) = (%q, %v), want REVIEW_REQUIRED", mode, err)
	}
	if _, err := domain.EffectiveAgentMode(cat, "/missing"); !errors.Is(err, domain.ErrSpaceNotFound) {
		t.Fatalf("EffectiveAgentMode(missing) error = %v, want ErrSpaceNotFound", err)
	}
	if _, err := domain.EffectiveAgentMode(cat, "/general/../x"); !errors.Is(err, domain.ErrInvalidSpacePath) {
		t.Fatalf("EffectiveAgentMode(invalid path) error = %v, want ErrInvalidSpacePath", err)
	}

	corrupt := cat.Clone()
	node := corrupt.Spaces["/general"]
	node.ExplicitAgentMode = newModePtr(domain.AgentMode("BOGUS"))
	corrupt.Spaces["/general"] = node
	if _, err := domain.EffectiveAgentMode(corrupt, "/general"); !errors.Is(err, domain.ErrInvalidAgentMode) {
		t.Fatalf("EffectiveAgentMode(corrupt mode) error = %v, want ErrInvalidAgentMode", err)
	}
}

func mustEffectivePerm(
	t *testing.T,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	space string,
) domain.PermissionMask {
	t.Helper()
	got, err := domain.EffectivePermissions(cat, principal, space)
	if err != nil {
		t.Fatalf("EffectivePermissions(%s, %q) error: %v", principal.IdentityID, space, err)
	}
	return got
}

func TestAllowedSearchScope_ExcludesVaultFenceSubtrees(t *testing.T) {
	t.Parallel()

	admin := userPrincipal("user:admin")
	alice := userPrincipal("user:alice")
	cat := mustBootstrap(t, "user:admin")

	cat = mustCreateSpace(t, cat, admin, "/internal", nil, false)
	cat = mustGrant(t, cat, admin, "/internal", "user:alice", domain.PermRead)
	cat = mustCreateSpace(t, cat, admin, "/internal/hr", nil, false)
	cat = mustGrant(t, cat, admin, "/internal/hr", "user:admin", domain.PermAll)
	cat = mustSetFence(t, cat, admin, "/internal/hr", true)
	cat = mustCreateSpace(t, cat, admin, "/internal/hr/secret", nil, false)
	cat = mustCreateSpace(t, cat, admin, "/internal/hr/public_jobs", nil, false)

	allowed, denied, err := domain.AllowedSearchScope(cat, alice)
	if err != nil {
		t.Fatalf("AllowedSearchScope(alice) error: %v", err)
	}
	if want := []string{"/internal"}; !slices.Equal(allowed, want) {
		t.Fatalf("allowedPrefixes = %v, want %v", allowed, want)
	}
	if want := []string{"/internal/hr"}; !slices.Equal(denied, want) {
		t.Fatalf("deniedVaultFencePrefixes = %v, want %v", denied, want)
	}

	matchCases := []struct {
		space string
		want  bool
	}{
		{space: "/internal", want: true},
		{space: "/internal/eng", want: true},
		{space: "/internal/hr", want: false},
		{space: "/internal/hr/secret", want: false},
		{space: "/internal/hr2", want: true},
		{space: "/general", want: false},
		{space: "/", want: false},
		{space: "/A", want: false},
		{space: "/internal/../hr", want: false},
	}
	for _, tc := range matchCases {
		if got := domain.MatchSearchScope(tc.space, allowed, denied); got != tc.want {
			t.Fatalf("MatchSearchScope(%q) = %v, want %v", tc.space, got, tc.want)
		}
	}

	cat = mustGrant(t, cat, admin, "/internal/hr/public_jobs", "user:alice", domain.PermRead)
	allowed, denied, err = domain.AllowedSearchScope(cat, alice)
	if err != nil {
		t.Fatalf("AllowedSearchScope(alice after regrant) error: %v", err)
	}
	if want := []string{"/internal", "/internal/hr/public_jobs"}; !slices.Equal(allowed, want) {
		t.Fatalf("allowedPrefixes after regrant = %v, want %v", allowed, want)
	}
	if want := []string{"/internal/hr"}; !slices.Equal(denied, want) {
		t.Fatalf("deniedVaultFencePrefixes after regrant = %v, want %v", denied, want)
	}
	if !domain.MatchSearchScope("/internal/hr/public_jobs", allowed, denied) {
		t.Fatalf("MatchSearchScope(public_jobs) = false, want true after explicit regrant")
	}
	if !domain.MatchSearchScope("/internal/hr/public_jobs/team", allowed, denied) {
		t.Fatalf("MatchSearchScope(public_jobs/team) = false, want true after explicit regrant")
	}
	if domain.MatchSearchScope("/internal/hr", allowed, denied) {
		t.Fatalf("MatchSearchScope(/internal/hr) = true, want false while fence denied")
	}
	if domain.MatchSearchScope("/internal/hr/secret", allowed, denied) {
		t.Fatalf("MatchSearchScope(/internal/hr/secret) = true, want false while fence denied")
	}
	if domain.MatchSearchScope("/internal/hr/public_jobs_evil", allowed, denied) {
		t.Fatalf("MatchSearchScope(prefix confusion) = true, want false")
	}

	adminAllowed, adminDenied, err := domain.AllowedSearchScope(cat, admin)
	if err != nil {
		t.Fatalf("AllowedSearchScope(admin) error: %v", err)
	}
	if want := []string{"/"}; !slices.Equal(adminAllowed, want) || len(adminDenied) != 0 {
		t.Fatalf("admin scope = (%v, %v), want ([/], [])", adminAllowed, adminDenied)
	}

	systemAllowed, systemDenied, err := domain.AllowedSearchScope(cat, systemPrincipal("system:probe"))
	if err != nil {
		t.Fatalf("AllowedSearchScope(system) error: %v", err)
	}
	if want := []string{"/"}; !slices.Equal(systemAllowed, want) || len(systemDenied) != 0 {
		t.Fatalf("system scope = (%v, %v), want ([/], [])", systemAllowed, systemDenied)
	}

	if _, _, err := domain.AllowedSearchScope(cat, protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "alice"}); !errors.Is(err, protocol.ErrInvalidPrincipal) {
		t.Fatalf("AllowedSearchScope(invalid principal) error = %v, want ErrInvalidPrincipal", err)
	}
}

func TestSpaceAuthz_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("Axis1_GovernanceHumanOnlyAndPermissionBoundaries", func(t *testing.T) {
		t.Parallel()
		admin := userPrincipal("user:admin")
		base := mustBootstrap(t, "user:admin")

		governanceOps := []struct {
			name string
			run  func(actor protocol.CallerPrincipal) error
		}{
			{
				name: "CreateSpace",
				run: func(actor protocol.CallerPrincipal) error {
					_, err := domain.CreateSpace(base, actor, "/new", nil, false)
					return err
				},
			},
			{
				name: "SetSpaceAgentMode",
				run: func(actor protocol.CallerPrincipal) error {
					_, err := domain.SetSpaceAgentMode(base, actor, "/general", newModePtr(domain.AgentModeAutopilot))
					return err
				},
			},
			{
				name: "SetVaultFence",
				run: func(actor protocol.CallerPrincipal) error {
					_, err := domain.SetVaultFence(base, actor, "/general", true)
					return err
				},
			},
			{
				name: "GrantPermission",
				run: func(actor protocol.CallerPrincipal) error {
					_, err := domain.GrantPermission(base, actor, "/general", "user:bob", domain.PermRead)
					return err
				},
			},
			{
				name: "SetAgentCeiling",
				run: func(actor protocol.CallerPrincipal) error {
					_, err := domain.SetAgentCeiling(base, actor, domain.AgentCeiling{
						AgentID:         "agent:bot",
						MaxPerm:         domain.PermRead,
						AllowedPrefixes: []string{"/general"},
					})
					return err
				},
			},
		}
		actors := []struct {
			name string
			p    protocol.CallerPrincipal
		}{
			{name: "AGENT", p: agentPrincipal("agent:bot", "")},
			{name: "AGENT_DELEGATED", p: agentPrincipal("agent:bot", "user:admin")},
			{name: "SYSTEM", p: systemPrincipal("system:sync")},
		}
		for _, actor := range actors {
			for _, op := range governanceOps {
				t.Run("human_only/"+actor.name+"/"+op.name, func(t *testing.T) {
					t.Parallel()
					err := op.run(actor.p)
					if !errors.Is(err, domain.ErrGovernanceHumanOnly) {
						t.Fatalf("error = %v, want ErrGovernanceHumanOnly", err)
					}
				})
			}
		}

		cat := base
		cat = mustCreateSpace(t, cat, admin, "/dept", nil, false)
		cat = mustCreateSpace(t, cat, admin, "/other", nil, false)
		cat = mustGrant(t, cat, admin, "/dept", "user:alice", domain.PermRead|domain.PermWrite)
		alice := userPrincipal("user:alice")
		deniedOps := []struct {
			name string
			run  func() error
		}{
			{
				name: "CreateSpace",
				run: func() error {
					_, err := domain.CreateSpace(cat, alice, "/dept/sub", nil, false)
					return err
				},
			},
			{
				name: "SetSpaceAgentMode",
				run: func() error {
					_, err := domain.SetSpaceAgentMode(cat, alice, "/dept", newModePtr(domain.AgentModeAutopilot))
					return err
				},
			},
			{
				name: "SetVaultFence",
				run: func() error {
					_, err := domain.SetVaultFence(cat, alice, "/dept", true)
					return err
				},
			},
			{
				name: "GrantPermission",
				run: func() error {
					_, err := domain.GrantPermission(cat, alice, "/dept", "user:bob", domain.PermRead)
					return err
				},
			},
			{
				name: "SetAgentCeiling",
				run: func() error {
					_, err := domain.SetAgentCeiling(cat, alice, domain.AgentCeiling{
						AgentID:         "agent:bot",
						MaxPerm:         domain.PermRead,
						AllowedPrefixes: []string{"/dept", "/other"},
					})
					return err
				},
			},
		}
		for _, op := range deniedOps {
			t.Run("permission_denied/"+op.name, func(t *testing.T) {
				t.Parallel()
				if err := op.run(); !errors.Is(err, domain.ErrPermissionDenied) {
					t.Fatalf("error = %v, want ErrPermissionDenied", err)
				}
			})
		}

		scoped := mustGrant(t, cat, admin, "/dept", "user:alice", domain.PermRead|domain.PermWrite|domain.PermGovern)
		scoped, err := domain.SetAgentCeiling(scoped, alice, domain.AgentCeiling{
			AgentID:         "agent:scoped",
			MaxPerm:         domain.PermRead,
			AllowedPrefixes: []string{"/dept"},
		})
		if err != nil {
			t.Fatalf("SetAgentCeiling by scoped governor error: %v", err)
		}
		if _, ok := scoped.AgentCeilings["agent:scoped"]; !ok {
			t.Fatalf("agent:scoped ceiling not stored")
		}
	})

	t.Run("Axis2_VaultFenceAndSearchScopeAntiProbe", func(t *testing.T) {
		t.Parallel()
		admin := userPrincipal("user:admin")
		alice := userPrincipal("user:alice")
		cat := mustBootstrap(t, "user:admin")

		if _, err := domain.SetVaultFence(cat, admin, "/", true); !errors.Is(err, domain.ErrInvalidSpacePath) {
			t.Fatalf("SetVaultFence(root, true) error = %v, want ErrInvalidSpacePath", err)
		}
		cat, err := domain.SetVaultFence(cat, admin, "/", false)
		if err != nil {
			t.Fatalf("SetVaultFence(root, false) error: %v", err)
		}

		cat = mustCreateSpace(t, cat, admin, "/vault", nil, false)
		cat = mustGrant(t, cat, admin, "/vault", "user:admin", domain.PermAll)
		cat = mustGrant(t, cat, admin, "/vault", "user:alice", domain.PermRead)
		cat = mustCreateSpace(t, cat, admin, "/vault/secret", nil, false)
		cat = mustGrant(t, cat, admin, "/vault/secret", "user:admin", domain.PermAll)
		assertPerm(t, cat, alice, "/vault/secret", domain.PermRead)
		cat = mustSetFence(t, cat, admin, "/vault/secret", true)
		assertPerm(t, cat, alice, "/vault/secret", domain.PermNone)
		cat = mustSetFence(t, cat, admin, "/vault/secret", false)
		assertPerm(t, cat, alice, "/vault/secret", domain.PermRead)

		allowed, denied, err := domain.AllowedSearchScope(cat, alice)
		if err != nil {
			t.Fatalf("AllowedSearchScope(alice) error: %v", err)
		}
		if !domain.MatchSearchScope("/vault", allowed, denied) {
			t.Fatalf("MatchSearchScope(/vault) = false, want true after fence disabled")
		}
		probes := []string{"", "/", "/X", "/a/../b", `\a`, "/a//b", "/a@case-1"}
		for _, probe := range probes {
			if domain.MatchSearchScope(probe, allowed, denied) {
				t.Fatalf("MatchSearchScope(%q) = true, want fail-closed false", probe)
			}
		}
	})

	t.Run("Axis3_InvalidIdentityModesAndDanglingParents", func(t *testing.T) {
		t.Parallel()
		admin := userPrincipal("user:admin")
		cat := mustBootstrap(t, "user:admin")

		badSubjects := []string{
			"", "alice", "user:", "agent:", "system:root", "User:alice",
			"user:alice ", " user:alice", "user:ali\nce",
		}
		for _, subject := range badSubjects {
			if _, err := domain.GrantPermission(cat, admin, "/general", subject, domain.PermRead); !errors.Is(err, protocol.ErrInvalidPrincipal) {
				t.Fatalf("GrantPermission(subject=%q) error = %v, want ErrInvalidPrincipal", subject, err)
			}
		}
		cat = mustGrant(t, cat, admin, "/general", "user:bob", domain.PermRead)
		cat = mustGrant(t, cat, admin, "/general", "agent:bot", domain.PermWrite)
		assertPerm(t, cat, userPrincipal("user:bob"), "/general", domain.PermRead)

		badAgents := []string{"", "bot", "user:bot", "agent:", "agent:bo\nt", " agent:bot"}
		for _, agentID := range badAgents {
			_, err := domain.SetAgentCeiling(cat, admin, domain.AgentCeiling{
				AgentID:         agentID,
				MaxPerm:         domain.PermRead,
				AllowedPrefixes: []string{"/general"},
			})
			if !errors.Is(err, protocol.ErrInvalidPrincipal) {
				t.Fatalf("SetAgentCeiling(agent=%q) error = %v, want ErrInvalidPrincipal", agentID, err)
			}
		}
		for _, prefix := range []string{"", "/General", "/a/../b", "/a/", "/a@case-1", `\a`} {
			_, err := domain.SetAgentCeiling(cat, admin, domain.AgentCeiling{
				AgentID:         "agent:bot",
				MaxPerm:         domain.PermRead,
				AllowedPrefixes: []string{prefix},
			})
			if !errors.Is(err, domain.ErrInvalidSpacePath) {
				t.Fatalf("SetAgentCeiling(prefix=%q) error = %v, want ErrInvalidSpacePath", prefix, err)
			}
		}

		badMode := domain.AgentMode("BOGUS")
		for _, mode := range []domain.AgentMode{"", "BOGUS", "read_only"} {
			if mode.Valid() {
				t.Fatalf("AgentMode(%q).Valid() = true, want false", mode)
			}
		}
		for _, mode := range []domain.AgentMode{domain.AgentModeReadOnly, domain.AgentModeReviewRequired, domain.AgentModeAutopilot} {
			if !mode.Valid() {
				t.Fatalf("AgentMode(%q).Valid() = false, want true", mode)
			}
		}
		if _, err := domain.CreateSpace(cat, admin, "/new", &badMode, false); !errors.Is(err, domain.ErrInvalidAgentMode) {
			t.Fatalf("CreateSpace(bad mode) error = %v, want ErrInvalidAgentMode", err)
		}
		if _, err := domain.SetSpaceAgentMode(cat, admin, "/general", &badMode); !errors.Is(err, domain.ErrInvalidAgentMode) {
			t.Fatalf("SetSpaceAgentMode(bad mode) error = %v, want ErrInvalidAgentMode", err)
		}
		if _, err := domain.SetSpaceAgentMode(cat, admin, "/", nil); !errors.Is(err, domain.ErrInvalidAgentMode) {
			t.Fatalf("SetSpaceAgentMode(root, nil) error = %v, want ErrInvalidAgentMode", err)
		}

		if _, err := domain.CreateSpace(cat, admin, "/a/b/c", nil, false); !errors.Is(err, domain.ErrSpaceNotFound) {
			t.Fatalf("CreateSpace(/a/b/c) error = %v, want ErrSpaceNotFound", err)
		}
		if _, err := domain.CreateSpace(cat, admin, "/missing/child", nil, false); !errors.Is(err, domain.ErrSpaceNotFound) {
			t.Fatalf("CreateSpace(/missing/child) error = %v, want ErrSpaceNotFound", err)
		}
		if _, err := domain.CreateSpace(cat, admin, "/general", nil, false); !errors.Is(err, domain.ErrSpaceAlreadyExists) {
			t.Fatalf("CreateSpace(/general) error = %v, want ErrSpaceAlreadyExists", err)
		}
		if _, err := domain.CreateSpace(cat, admin, "/", nil, false); !errors.Is(err, domain.ErrSpaceAlreadyExists) {
			t.Fatalf("CreateSpace(/) error = %v, want ErrSpaceAlreadyExists", err)
		}
		if _, err := domain.CreateSpace(domain.CatalogState{}, admin, "/a", nil, false); !errors.Is(err, domain.ErrSpaceNotFound) {
			t.Fatalf("CreateSpace(empty catalog) error = %v, want ErrSpaceNotFound", err)
		}

		if _, err := domain.SetSpaceAgentMode(cat, admin, "/missing", newModePtr(domain.AgentModeReadOnly)); !errors.Is(err, domain.ErrSpaceNotFound) {
			t.Fatalf("SetSpaceAgentMode(missing) error = %v, want ErrSpaceNotFound", err)
		}
		if _, err := domain.SetVaultFence(cat, admin, "/missing", true); !errors.Is(err, domain.ErrSpaceNotFound) {
			t.Fatalf("SetVaultFence(missing) error = %v, want ErrSpaceNotFound", err)
		}
		if _, err := domain.GrantPermission(cat, admin, "/missing", "user:bob", domain.PermRead); !errors.Is(err, domain.ErrSpaceNotFound) {
			t.Fatalf("GrantPermission(missing) error = %v, want ErrSpaceNotFound", err)
		}
	})

	t.Run("Axis4_PathEncodingAndFailClosedParsing", func(t *testing.T) {
		t.Parallel()
		invalidPaths := []string{
			"", " ", "/a/", "/a//b", "/a/./b", "/a/../b", "/A", "/a/B",
			"/a/-b", "/a/_b", "/a/b.c", "/a/b c", `\a`, `/a\b`, `a/b`,
			" /a", "/a ", "//a", "//", "/a@", "/a@case-", "/a@case-42@case-43",
			"/a@Case-42", "/a@case-42 ", "/a/@case-42", "/a@case-42/extra",
			"/a@case-42.x", "/a@case-AB", "/a/Ä", "/a\x00b",
			"/" + strings.Repeat("a", 256),
		}
		for _, raw := range invalidPaths {
			if _, err := domain.ParseSpaceTarget(raw); !errors.Is(err, domain.ErrInvalidSpacePath) {
				t.Fatalf("ParseSpaceTarget(%q) error = %v, want ErrInvalidSpacePath", raw, err)
			}
			if _, err := domain.NormalizeSpacePath(raw); !errors.Is(err, domain.ErrInvalidSpacePath) {
				t.Fatalf("NormalizeSpacePath(%q) error = %v, want ErrInvalidSpacePath", raw, err)
			}
		}

		validCase := []string{"case-1", "case-42", "case-_1-x"}
		for _, caseID := range validCase {
			okTarget, okErr := domain.ParseSpaceTarget("/sales/pudong@" + caseID)
			if okErr != nil {
				t.Fatalf("ParseSpaceTarget(/sales/pudong@%s) error: %v", caseID, okErr)
			}
			if okTarget.CaseID != caseID || okTarget.BasePath != "/sales/pudong" {
				t.Fatalf("ParseSpaceTarget(/sales/pudong@%s) = %+v", caseID, okTarget)
			}
		}

		target, err := domain.ParseSpaceTarget("/china/shanghai/pudong@case-42")
		if err != nil {
			t.Fatalf("ParseSpaceTarget case target error: %v", err)
		}
		raw, err := json.Marshal(target)
		if err != nil {
			t.Fatalf("json.Marshal(SpaceTarget) error: %v", err)
		}
		encoded := string(raw)
		if !strings.Contains(encoded, `"base_path":"/china/shanghai/pudong"`) ||
			!strings.Contains(encoded, `"case_id":"case-42"`) {
			t.Fatalf("SpaceTarget JSON = %s, want base_path and case_id fields", encoded)
		}
		plain, err := json.Marshal(domain.SpaceTarget{BasePath: "/general"})
		if err != nil {
			t.Fatalf("json.Marshal(plain SpaceTarget) error: %v", err)
		}
		if strings.Contains(string(plain), "case_id") {
			t.Fatalf("plain SpaceTarget JSON = %s, want case_id omitted", string(plain))
		}

		for _, bad := range []string{"/a/../b", `\a`, "", "/A", "//a", "/a/"} {
			if domain.IsStrictAncestor("/", bad) {
				t.Fatalf("IsStrictAncestor(/, %q) = true, want false", bad)
			}
			if domain.IsStrictAncestor(bad, "/a/b") {
				t.Fatalf("IsStrictAncestor(%q, /a/b) = true, want false", bad)
			}
			if _, err := domain.LowestCommonAncestor([]string{"/ok", bad}); !errors.Is(err, domain.ErrInvalidSpacePath) {
				t.Fatalf("LowestCommonAncestor with %q error = %v, want ErrInvalidSpacePath", bad, err)
			}
		}
	})

	t.Run("Axis5_CloneJSONIsolationAndPointerDefense", func(t *testing.T) {
		t.Parallel()
		var zero domain.CatalogState
		clonedZero := zero.Clone()
		if clonedZero.Spaces == nil || clonedZero.AgentCeilings == nil {
			t.Fatalf("zero Clone maps = (%v, %v), want non-nil", clonedZero.Spaces, clonedZero.AgentCeilings)
		}
		clonedZero.Spaces["/x"] = domain.SpaceNode{Path: "/x"}
		clonedZero.AgentCeilings["agent:x"] = domain.AgentCeiling{AgentID: "agent:x"}
		if zeroNodeClone := (domain.SpaceNode{}).Clone(); zeroNodeClone.UserGrants == nil {
			t.Fatalf("zero SpaceNode.Clone().UserGrants = nil, want non-nil map")
		}
		if zeroCeilingClone := (domain.AgentCeiling{}).Clone(); zeroCeilingClone.AgentID != "" {
			t.Fatalf("zero AgentCeiling.Clone() = %+v, want zero value", zeroCeilingClone)
		}

		bootstrap := mustBootstrap(t, "user:admin")
		raw, err := json.Marshal(bootstrap)
		if err != nil {
			t.Fatalf("json.Marshal(bootstrap) error: %v", err)
		}
		encoded := string(raw)
		if !strings.Contains(encoded, `"explicit_agent_mode":"READ_ONLY"`) ||
			!strings.Contains(encoded, `"explicit_agent_mode":"REVIEW_REQUIRED"`) ||
			!strings.Contains(encoded, `"user_grants":{"user:admin":7}`) {
			t.Fatalf("bootstrap JSON = %s, want pinned enum and grant field shapes", encoded)
		}
		var decoded domain.CatalogState
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("json.Unmarshal(bootstrap) error: %v", err)
		}
		if decoded.AgentCeilings != nil {
			t.Fatalf("decoded AgentCeilings = %v, want nil after omitempty omission", decoded.AgentCeilings)
		}
		cloned := decoded.Clone()
		if cloned.AgentCeilings == nil {
			t.Fatalf("Clone after JSON omission left AgentCeilings nil")
		}
		admin := userPrincipal("user:admin")
		cloned, err = domain.GrantPermission(cloned, admin, "/general", "user:bob", domain.PermRead)
		if err != nil {
			t.Fatalf("GrantPermission on decoded clone error: %v", err)
		}
		cloned, err = domain.SetAgentCeiling(cloned, admin, domain.AgentCeiling{
			AgentID:         "agent:bot",
			MaxPerm:         domain.PermRead | domain.PermGovern,
			AllowedPrefixes: []string{"/general"},
		})
		if err != nil {
			t.Fatalf("SetAgentCeiling on decoded clone error: %v", err)
		}
		assertPerm(t, cloned, userPrincipal("user:bob"), "/general", domain.PermRead)
		if stored := cloned.AgentCeilings["agent:bot"]; stored.MaxPerm != domain.PermRead {
			t.Fatalf("stored ceiling max perm = %d, want PermRead", stored.MaxPerm)
		}
		if _, err := domain.GrantPermission(decoded, admin, "/general", "user:carol", domain.PermRead); err != nil {
			t.Fatalf("GrantPermission on decoded nil-map state should not panic: %v", err)
		}

		mode := domain.AgentModeAutopilot
		cat := mustCreateSpace(t, bootstrap, admin, "/mode_space", &mode, false)
		mode = domain.AgentModeReadOnly
		if got, err := domain.EffectiveAgentMode(cat, "/mode_space"); err != nil || got != domain.AgentModeAutopilot {
			t.Fatalf("stored mode after caller pointer mutation = (%q, %v), want AUTOPILOT", got, err)
		}
		deepClone := cat.Clone()
		node := deepClone.Spaces["/mode_space"]
		if node.ExplicitAgentMode == nil || node.ExplicitAgentMode == cat.Spaces["/mode_space"].ExplicitAgentMode {
			t.Fatalf("Clone did not deep-copy ExplicitAgentMode pointer")
		}
		*node.ExplicitAgentMode = domain.AgentModeReadOnly
		deepClone.Spaces["/mode_space"] = node
		if got, err := domain.EffectiveAgentMode(cat, "/mode_space"); err != nil || got != domain.AgentModeAutopilot {
			t.Fatalf("original mode mutated by clone edit = (%q, %v), want AUTOPILOT", got, err)
		}
		if got, err := domain.EffectiveAgentMode(deepClone, "/mode_space"); err != nil || got != domain.AgentModeReadOnly {
			t.Fatalf("cloned mode = (%q, %v), want READ_ONLY", got, err)
		}
	})

	t.Run("Axis2_DeepTreeDeniedPrefixesKeepTopmostFences", func(t *testing.T) {
		t.Parallel()
		admin := userPrincipal("user:admin")
		alice := userPrincipal("user:alice")
		cat := mustBootstrap(t, "user:admin")

		cat = mustCreateSpace(t, cat, admin, "/internal", nil, false)
		cat = mustGrant(t, cat, admin, "/internal", "user:alice", domain.PermRead)
		cat = mustCreateSpace(t, cat, admin, "/internal/locked", nil, false)
		cat = mustGrant(t, cat, admin, "/internal/locked", "user:admin", domain.PermAll)
		cat = mustSetFence(t, cat, admin, "/internal/locked", true)
		cat = mustCreateSpace(t, cat, admin, "/internal/locked/deep", nil, false)
		cat = mustCreateSpace(t, cat, admin, "/internal/locked/deep/deeper", nil, false)
		cat = mustCreateSpace(t, cat, admin, "/internal/locked/deep/deeper/island", nil, false)
		cat = mustGrant(t, cat, admin, "/internal/locked/deep/deeper/island", "user:alice", domain.PermRead)
		cat = mustCreateSpace(t, cat, admin, "/internal/locked/deep/deeper/island/private", nil, false)
		cat = mustGrant(t, cat, admin, "/internal/locked/deep/deeper/island/private", "user:admin", domain.PermAll)
		cat = mustSetFence(t, cat, admin, "/internal/locked/deep/deeper/island/private", true)
		cat = mustCreateSpace(t, cat, admin, "/internal/locked/deep/deeper/island/private/deep2", nil, false)
		cat = mustCreateSpace(t, cat, admin, "/internal/locked/deep/deeper/island/private/deep2/leaf", nil, false)

		allowed, denied, err := domain.AllowedSearchScope(cat, alice)
		if err != nil {
			t.Fatalf("AllowedSearchScope(alice) error: %v", err)
		}
		wantAllowed := []string{"/internal", "/internal/locked/deep/deeper/island"}
		if !slices.Equal(allowed, wantAllowed) {
			t.Fatalf("allowedPrefixes = %v, want %v", allowed, wantAllowed)
		}
		wantDenied := []string{"/internal/locked", "/internal/locked/deep/deeper/island/private"}
		if !slices.Equal(denied, wantDenied) {
			t.Fatalf("deniedVaultFencePrefixes = %v, want %v", denied, wantDenied)
		}
		if !domain.MatchSearchScope("/internal/locked/deep/deeper/island", allowed, denied) {
			t.Fatalf("MatchSearchScope(readable island) = false, want true")
		}
		if domain.MatchSearchScope("/internal/locked/deep/deeper", allowed, denied) {
			t.Fatalf("MatchSearchScope(skipped deep denied) = true, want false")
		}
		if domain.MatchSearchScope("/internal/locked/deep/deeper/island/private", allowed, denied) {
			t.Fatalf("MatchSearchScope(island private fence) = true, want false")
		}
		if domain.MatchSearchScope("/internal/locked/deep/deeper/island/private/deep2/leaf", allowed, denied) {
			t.Fatalf("MatchSearchScope(island private deep leaf) = true, want false")
		}
	})

	t.Run("Axis1_AgentCeilingUpdateRequiresGovernanceOverExistingAndProposedScope", func(t *testing.T) {
		t.Parallel()
		admin := userPrincipal("user:admin")
		deptGovernor := userPrincipal("user:dept_governor")
		cat := mustBootstrap(t, "user:admin")

		cat = mustCreateSpace(t, cat, admin, "/dept", nil, false)
		cat = mustCreateSpace(t, cat, admin, "/dept/team", nil, false)
		cat = mustCreateSpace(t, cat, admin, "/other", nil, false)
		cat = mustGrant(t, cat, admin, "/dept", "user:dept_governor", domain.PermAll)

		cat = mustSetCeiling(t, cat, admin, domain.AgentCeiling{
			AgentID:         "agent:shared",
			MaxPerm:         domain.PermRead,
			AllowedPrefixes: []string{"/dept", "/other"},
		})
		sharedBefore := cat.AgentCeilings["agent:shared"]
		if _, err := domain.SetAgentCeiling(cat, deptGovernor, domain.AgentCeiling{
			AgentID:         "agent:shared",
			MaxPerm:         domain.PermRead,
			AllowedPrefixes: []string{"/dept"},
		}); !errors.Is(err, domain.ErrPermissionDenied) {
			t.Fatalf("scoped governor dropping ungoverned prefix error = %v, want ErrPermissionDenied", err)
		}
		if _, err := domain.SetAgentCeiling(cat, deptGovernor, domain.AgentCeiling{
			AgentID:         "agent:shared",
			MaxPerm:         domain.PermAll,
			AllowedPrefixes: []string{"/dept", "/other"},
		}); !errors.Is(err, domain.ErrPermissionDenied) {
			t.Fatalf("scoped governor altering shared MaxPerm error = %v, want ErrPermissionDenied", err)
		}
		if _, err := domain.SetAgentCeiling(cat, deptGovernor, domain.AgentCeiling{
			AgentID:         "agent:shared",
			MaxPerm:         domain.PermRead,
			AllowedPrefixes: nil,
		}); !errors.Is(err, domain.ErrPermissionDenied) {
			t.Fatalf("scoped governor clearing shared ceiling error = %v, want ErrPermissionDenied", err)
		}
		sharedAfter := cat.AgentCeilings["agent:shared"]
		if sharedAfter.MaxPerm != sharedBefore.MaxPerm || !slices.Equal(sharedAfter.AllowedPrefixes, sharedBefore.AllowedPrefixes) {
			t.Fatalf("shared ceiling mutated on failed updates: got %+v want %+v", sharedAfter, sharedBefore)
		}

		cat = mustSetCeiling(t, cat, admin, domain.AgentCeiling{
			AgentID:         "agent:local",
			MaxPerm:         domain.PermRead,
			AllowedPrefixes: []string{"/dept"},
		})
		cat = mustSetCeiling(t, cat, deptGovernor, domain.AgentCeiling{
			AgentID:         "agent:local",
			MaxPerm:         domain.PermWrite | domain.PermGovern,
			AllowedPrefixes: []string{"/dept", "/dept/team"},
		})
		local := cat.AgentCeilings["agent:local"]
		if local.MaxPerm != domain.PermWrite || !slices.Equal(local.AllowedPrefixes, []string{"/dept", "/dept/team"}) {
			t.Fatalf("scoped governor update = %+v, want MaxPerm=PermWrite prefixes=[/dept /dept/team]", local)
		}
		cat = mustSetCeiling(t, cat, deptGovernor, domain.AgentCeiling{
			AgentID: "agent:local",
			MaxPerm: domain.PermRead,
		})
		if stored := cat.AgentCeilings["agent:local"]; len(stored.AllowedPrefixes) != 0 {
			t.Fatalf("empty replacement by governor of all existing prefixes = %v, want empty", stored.AllowedPrefixes)
		}

		if _, err := domain.SetAgentCeiling(cat, deptGovernor, domain.AgentCeiling{
			AgentID:         "agent:new_ungoverned",
			MaxPerm:         domain.PermRead,
			AllowedPrefixes: []string{"/other"},
		}); !errors.Is(err, domain.ErrPermissionDenied) {
			t.Fatalf("scoped governor creating ceiling on ungoverned prefix error = %v, want ErrPermissionDenied", err)
		}
	})

	t.Run("Axis2_FenceTransitionsLeaveExplicitLocalHumanGovernor", func(t *testing.T) {
		t.Parallel()
		admin := userPrincipal("user:admin")
		alice := userPrincipal("user:alice")
		cat := mustBootstrap(t, "user:admin")
		cat = mustGrant(t, cat, admin, "/", "user:alice", domain.PermRead)

		cat = mustCreateSpace(t, cat, admin, "/inherited", nil, false)
		cat = mustSetFence(t, cat, admin, "/inherited", true)
		assertPerm(t, cat, admin, "/inherited", domain.PermGovern)
		if localGrant := cat.Spaces["/inherited"].UserGrants["user:admin"]; localGrant != domain.PermGovern {
			t.Fatalf("local human grant after SetVaultFence = %d, want PermGovern", localGrant)
		}
		assertPerm(t, cat, alice, "/inherited", domain.PermNone)
		cat = mustGrant(t, cat, admin, "/inherited", "user:bob", domain.PermRead)
		cat = mustSetFence(t, cat, admin, "/inherited", false)
		assertPerm(t, cat, admin, "/inherited", domain.PermAll)

		cat = mustCreateSpace(t, cat, admin, "/created_fence", nil, true)
		assertPerm(t, cat, admin, "/created_fence", domain.PermGovern)
		if localGrant := cat.Spaces["/created_fence"].UserGrants["user:admin"]; localGrant != domain.PermGovern {
			t.Fatalf("local human grant after fenced CreateSpace = %d, want PermGovern", localGrant)
		}
		assertPerm(t, cat, alice, "/created_fence", domain.PermNone)
		cat = mustGrant(t, cat, admin, "/created_fence", "user:bob", domain.PermRead)
		cat = mustSetMode(t, cat, admin, "/created_fence", newModePtr(domain.AgentModeAutopilot))
		cat = mustSetFence(t, cat, admin, "/created_fence", false)
		assertPerm(t, cat, admin, "/created_fence", domain.PermAll)

		cat = mustCreateSpace(t, cat, admin, "/rich", nil, false)
		cat = mustGrant(t, cat, admin, "/rich", "user:admin", domain.PermRead)
		cat = mustSetFence(t, cat, admin, "/rich", true)
		assertPerm(t, cat, admin, "/rich", domain.PermRead|domain.PermGovern)
		if localGrant := cat.Spaces["/rich"].UserGrants["user:admin"]; localGrant != domain.PermRead|domain.PermGovern {
			t.Fatalf("local grant preserving prior bits = %d, want PermRead|PermGovern", localGrant)
		}
		assertPerm(t, cat, alice, "/rich", domain.PermNone)
	})
}

func TestCatalogState_ClonePreservesAndIsolatesMaps(t *testing.T) {
	t.Parallel()
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, "user:admin")
	cat = mustGrant(t, cat, admin, "/", "user:bob", domain.PermRead)

	cloned := cat.Clone()
	cloned = mustGrant(t, cloned, admin, "/", "user:carol", domain.PermRead)
	assertPerm(t, cloned, userPrincipal("user:carol"), "/", domain.PermRead)
	assertPerm(t, cat, userPrincipal("user:carol"), "/", domain.PermNone)

	catNode := cat.Spaces["/"]
	cloneNode := cloned.Spaces["/"]
	if catNode.UserGrants == nil || cloneNode.UserGrants == nil {
		t.Fatalf("Clone produced nil UserGrants map")
	}
	catNode.UserGrants["user:dave"] = domain.PermWrite
	cloneNode.UserGrants["user:erin"] = domain.PermWrite
	if _, leaked := cat.Spaces["/"].UserGrants["user:erin"]; leaked {
		t.Fatalf("mutating clone UserGrants leaked into original")
	}
	if _, leaked := cloned.Spaces["/"].UserGrants["user:dave"]; leaked {
		t.Fatalf("mutating original UserGrants leaked into clone")
	}
}
