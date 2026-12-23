package domain_test

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
)

func ueRule(id, clause, head string, arity int, origin string) domain.RuleDef {
	rule := scRule(id, clause, head, arity, domain.VisibilityPublic)
	rule.OriginSpace = origin
	return rule
}

type ueStubDelegator struct {
	taskID   string
	err      error
	payloads []domain.NibHandoffPayload
}

func (d *ueStubDelegator) Delegate(payload domain.NibHandoffPayload) (string, error) {
	d.payloads = append(d.payloads, payload)
	return d.taskID, d.err
}

type ueLayout struct {
	name     string
	spaces   map[string]domain.SpaceNode
	owners   map[string]string
	useLinks bool
}

func ueLayouts() []ueLayout {
	return []ueLayout{
		{
			name: "one_directory",
			spaces: map[string]domain.SpaceNode{
				"/": scPublicSpace("/"), "/u": scPublicSpace("/u"),
			},
			owners: map[string]string{"jordan": "/u", "account": "/u", "firm": "/u"},
		},
		{
			name: "two_directories",
			spaces: map[string]domain.SpaceNode{
				"/": scPublicSpace("/"), "/u": scPublicSpace("/u"),
				"/u/people": scPublicSpace("/u/people"), "/u/org": scPublicSpace("/u/org"),
			},
			owners:   map[string]string{"jordan": "/u/people", "account": "/u/org", "firm": "/u/org"},
			useLinks: true,
		},
		{
			name: "three_directories",
			spaces: map[string]domain.SpaceNode{
				"/": scPublicSpace("/"), "/u": scPublicSpace("/u"),
				"/u/people": scPublicSpace("/u/people"), "/u/org": scPublicSpace("/u/org"),
				"/u/firms": scPublicSpace("/u/firms"),
			},
			owners:   map[string]string{"jordan": "/u/people", "account": "/u/org", "firm": "/u/firms"},
			useLinks: true,
		},
	}
}

type ueConclusion struct {
	Key      string
	Status   domain.EpistemicStatus
	Roots    []string
	Rules    []string
	ProofCnt int
}

func ueSnapshotConclusions(snap domain.EvalSnapshot) []ueConclusion {
	out := make([]ueConclusion, 0, len(snap.OrderedFacts))
	for _, fact := range snap.OrderedFacts {
		roots := append(slices.Clone(fact.SupportingRootObsIDs), fact.RefutingRootObsIDs...)
		slices.Sort(roots)
		out = append(out, ueConclusion{
			Key:      fact.FactKey,
			Status:   fact.Status,
			Roots:    roots,
			Rules:    slices.Clone(fact.TriggeredRuleIDs),
			ProofCnt: fact.ProofCount,
		})
	}
	return out
}

func ueInstallLayout(
	t *testing.T,
	lay ueLayout,
) (domain.CatalogState, *MemGraphReader) {
	t.Helper()
	entities := []domain.EntityMeta{
		scEntity(lay.owners["jordan"], "jordan", domain.VisibilityPublic),
		scEntity(lay.owners["account"], "account", domain.VisibilityPublic),
		scEntity(lay.owners["firm"], "firm", domain.VisibilityPublic),
	}
	cat := scCatalogWithEntities(lay.spaces, entities...)
	linkJA, linkAF := "", ""
	if lay.useLinks {
		linkJA = "link-ja"
		cat.PeerLinks[linkJA] = domain.PeerLink{
			LinkID: linkJA, SourceSpacePath: lay.owners["jordan"], SourceEntityID: "jordan",
			TargetSpacePath: lay.owners["account"], TargetEntityID: "account",
			Predicate: "related", EvidenceOriginSpace: "/u", EvidenceClaimID: "claim-ja",
			Version: 1, Status: domain.PeerLinkActive,
		}
		if lay.owners["account"] != lay.owners["firm"] {
			linkAF = "link-af"
			cat.PeerLinks[linkAF] = domain.PeerLink{
				LinkID: linkAF, SourceSpacePath: lay.owners["account"], SourceEntityID: "account",
				TargetSpacePath: lay.owners["firm"], TargetEntityID: "firm",
				Predicate: "related", EvidenceOriginSpace: "/u", EvidenceClaimID: "claim-af",
				Version: 1, Status: domain.PeerLinkActive,
			}
		}
	}
	reader := newScReader()
	layer := scLayer(
		[]domain.TermDef{
			scPredicateTerm("related", 2, domain.VisibilityPublic),
			scPredicateTerm("reachable1", 2, domain.VisibilityPublic),
			scPredicateTerm("reachable2", 2, domain.VisibilityPublic),
		},
		ueRule("r_reach1", "reachable1(X, Y) :- related(X, Y).", "reachable1", 2, "/u"),
		ueRule("r_reach2", "reachable2(X, Z) :- related(X, Y), related(Y, Z).", "reachable2", 2, "/u"),
	)
	reader.EpochOntology["/u"] = MemOntologyEntry{Epoch: 7, Layer: layer}
	reader.NeighborEdges["jordan"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-jordan-account", NeighborEntityID: "account",
		NeighborSpacePath: lay.owners["account"], Predicate: "related",
		OriginSpacePath: "/u", ClaimID: "claim-ja", PeerLinkID: linkJA,
	}}
	reader.NeighborEdges["account"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-account-firm", NeighborEntityID: "firm",
		NeighborSpacePath: lay.owners["firm"], Predicate: "related",
		OriginSpacePath: "/u", ClaimID: "claim-af", PeerLinkID: linkAF,
	}, {
		EdgeID: "edge-account-jordan", NeighborEntityID: "jordan",
		NeighborSpacePath: lay.owners["jordan"], Predicate: "related",
		OriginSpacePath: "/u", ClaimID: "claim-ja", PeerLinkID: linkJA,
	}}
	reader.NeighborEdges["firm"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-firm-account", NeighborEntityID: "account",
		NeighborSpacePath: lay.owners["account"], Predicate: "related",
		OriginSpacePath: "/u", ClaimID: "claim-af", PeerLinkID: linkAF,
	}}
	factJA := scFact("related", []string{"jordan", "account"}, []int{0, 1}, []string{"/u#obs-ja"}, "/u", "claim-ja")
	factJA.PeerLinkID = linkJA
	factAF := scFact("related", []string{"account", "firm"}, []int{0, 1}, []string{"/u#obs-af"}, "/u", "claim-af")
	factAF.PeerLinkID = linkAF
	reader.EntityFacts["jordan"] = []domain.SignedFactRecord{factJA}
	reader.EntityFacts["account"] = []domain.SignedFactRecord{factAF}
	return cat, reader
}

func TestUnionEval_CE01_DirectoryRearrangementProducesEquivalentConclusions(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	seen := make(map[int][]ueConclusion)
	for _, lay := range ueLayouts() {
		t.Run(lay.name, func(t *testing.T) {
			cat, reader := ueInstallLayout(t, lay)
			for _, hops := range []int{1, 2} {
				scope, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
					Mode: domain.ScopeModeRoots, ViewerSpacePath: "/u",
					RootEntityIDs: []string{"jordan"},
					Budget:        domain.EvalBudget{MaxHops: scHops(hops)},
				})
				if err != nil {
					t.Fatalf("hops=%d CollectEvalScope: %v", hops, err)
				}
				res, err := domain.EvaluateCollectedScope(scope, nil)
				if err != nil {
					t.Fatalf("hops=%d EvaluateCollectedScope: %v", hops, err)
				}
				if res.Status != domain.EvalComplete || !res.Publishable || res.Snapshot == nil {
					t.Fatalf("hops=%d unexpected result status=%s publishable=%v", hops, res.Status, res.Publishable)
				}
				jordanAccount := domain.QueryFactStatus(*res.Snapshot, "reachable1", "jordan", "account")
				if jordanAccount.Status != domain.StatusSupported ||
					!slices.Equal(jordanAccount.SupportingRootObsIDs, []string{"/u#obs-ja"}) ||
					!slices.Equal(jordanAccount.TriggeredRuleIDs, []string{"r_reach1"}) {
					t.Fatalf("hops=%d reachable1(jordan,account) mismatch: %+v", hops, jordanAccount)
				}
				if hops == 1 {
					if slices.Contains(scope.SelectedEntities, "firm") {
						t.Fatalf("hops=1 must not select firm: %v", scope.SelectedEntities)
					}
					if got := domain.QueryFactStatus(*res.Snapshot, "reachable1", "account", "firm"); got.Status == domain.StatusSupported {
						t.Fatalf("hops=1 must not derive reachable1(account,firm): %+v", got)
					}
					if got := domain.QueryFactStatus(*res.Snapshot, "reachable2", "jordan", "firm"); got.Status == domain.StatusSupported {
						t.Fatalf("hops=1 must not derive reachable2(jordan,firm): %+v", got)
					}
				} else {
					if !slices.Contains(scope.SelectedEntities, "firm") {
						t.Fatalf("hops=2 must select firm: %v", scope.SelectedEntities)
					}
					accountFirm := domain.QueryFactStatus(*res.Snapshot, "reachable1", "account", "firm")
					if accountFirm.Status != domain.StatusSupported ||
						!slices.Equal(accountFirm.SupportingRootObsIDs, []string{"/u#obs-af"}) ||
						!slices.Equal(accountFirm.TriggeredRuleIDs, []string{"r_reach1"}) {
						t.Fatalf("hops=2 reachable1(account,firm) mismatch: %+v", accountFirm)
					}
					jordanFirm := domain.QueryFactStatus(*res.Snapshot, "reachable2", "jordan", "firm")
					if jordanFirm.Status != domain.StatusSupported ||
						!slices.Equal(jordanFirm.SupportingRootObsIDs, []string{"/u#obs-af", "/u#obs-ja"}) ||
						!slices.Equal(jordanFirm.TriggeredRuleIDs, []string{"r_reach2"}) {
						t.Fatalf("hops=2 reachable2(jordan,firm) mismatch: %+v", jordanFirm)
					}
				}
				conclusions := ueSnapshotConclusions(*res.Snapshot)
				if prev, ok := seen[hops]; ok {
					if len(prev) != len(conclusions) {
						t.Fatalf("hops=%d conclusion count changed: %d vs %d", hops, len(prev), len(conclusions))
					}
					for i := range prev {
						p, c := prev[i], conclusions[i]
						if p.Key != c.Key || p.Status != c.Status ||
							!slices.Equal(p.Roots, c.Roots) || !slices.Equal(p.Rules, c.Rules) || p.ProofCnt != c.ProofCnt {
							t.Fatalf("hops=%d conclusion drift: %+v vs %+v", hops, p, c)
						}
					}
					continue
				}
				seen[hops] = conclusions
			}
		})
	}
}

func ueCE04Fact(polarity domain.Polarity, root, origin, claim string) domain.SignedFactRecord {
	return domain.SignedFactRecord{
		Predicate: "trusts", Args: []string{"acct"}, EntityArgIndexes: []int{0},
		Polarity: polarity, NamespacedRoots: []string{root},
		OriginSpacePath: origin, ClaimID: claim,
	}
}

func ueCE04Catalog() domain.CatalogState {
	return scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": scPublicSpace("/a"), "/b": scPublicSpace("/b"),
	}, scEntity("/a", "acct", domain.VisibilityPublic))
}

func ueCE04Reader(refute bool) *MemGraphReader {
	reader := newScReader()
	reader.RegisterLedgerClaim("/a", "claim-a", "obs1")
	reader.RegisterLedgerClaim("/b", "claim-b", "obs2")
	facts := []domain.SignedFactRecord{
		ueCE04Fact(domain.PolarityPositive, "/a#obs1", "/a", "claim-a"),
	}
	if refute {
		facts = append(facts, ueCE04Fact(domain.PolarityNegative, "/b#obs2", "/b", "claim-b"))
	}
	reader.EntityFacts["acct"] = facts
	return reader
}

func ueCheckCE04States(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	cat := ueCE04Catalog()
	reader := ueCE04Reader(true)
	scope, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
		RootEntityIDs: []string{"acct"}, Budget: domain.EvalBudget{MaxHops: scHops(0)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	res, err := domain.EvaluateCollectedScope(scope, nil)
	if err != nil || res.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope: err=%v res=%+v", err, res)
	}
	contested := domain.QueryFactStatus(*res.Snapshot, "trusts", "acct")
	if contested.Status != domain.StatusContested ||
		!slices.Equal(contested.SupportingRootObsIDs, []string{"/a#obs1"}) ||
		!slices.Equal(contested.RefutingRootObsIDs, []string{"/b#obs2"}) {
		t.Fatalf("expected CONTESTED with both roots, got %+v", contested)
	}
	reader.WithdrawClaim("/b", "claim-b")
	scope, err = domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
		RootEntityIDs: []string{"acct"}, Budget: domain.EvalBudget{MaxHops: scHops(0)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope after withdrawal: %v", err)
	}
	res, err = domain.EvaluateCollectedScope(scope, nil)
	if err != nil || res.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope after withdrawal: err=%v res=%+v", err, res)
	}
	supported := domain.QueryFactStatus(*res.Snapshot, "trusts", "acct")
	if supported.Status != domain.StatusSupported || len(supported.RefutingRootObsIDs) != 0 {
		t.Fatalf("expected SUPPORTED after withdrawal, got %+v", supported)
	}
}

func ueDedupFact(origin, claim, peerLinkID string) domain.SignedFactRecord {
	return domain.SignedFactRecord{
		Predicate: "trusts", Args: []string{"acct", "peer"}, EntityArgIndexes: []int{0, 1},
		Polarity: domain.PolarityPositive, NamespacedRoots: []string{"/a#obs1"},
		OriginSpacePath: origin, ClaimID: claim, PeerLinkID: peerLinkID,
	}
}

func ueCheckCE04RootDedup(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	imported := scPublicSpace("/a")
	imported.Imports = []domain.PackageImport{{
		SpacePath: "/b", Mode: domain.ImportOntologyRulesAndFacts,
	}}
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": imported, "/b": scPublicSpace("/b"),
	}, scEntity("/a", "acct", domain.VisibilityPublic),
		scEntity("/b", "peer", domain.VisibilityPublic))
	cat.PeerLinks["link-ap"] = domain.PeerLink{
		LinkID: "link-ap", SourceSpacePath: "/a", SourceEntityID: "acct",
		TargetSpacePath: "/b", TargetEntityID: "peer", Predicate: "trusts",
		EvidenceOriginSpace: "/b", EvidenceClaimID: "claim-link",
		Version: 1, Status: domain.PeerLinkActive,
	}
	reader := newScReader()
	reader.SetSpaceFacts("/b", ueDedupFact("/b", "claim-import", ""))
	reader.SetEntityFacts("peer", ueDedupFact("/b", "claim-link", "link-ap"))
	reader.SetNeighbors("acct", domain.EntityNeighborEdge{
		EdgeID: "edge-acct-peer", NeighborEntityID: "peer", NeighborSpacePath: "/b",
		Predicate: "trusts", OriginSpacePath: "/b", ClaimID: "claim-link", PeerLinkID: "link-ap",
	})
	scope, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
		RootEntityIDs: []string{"acct"}, Budget: domain.EvalBudget{MaxHops: scHops(1)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if !slices.Contains(scope.SelectedEntities, "peer") {
		t.Fatalf("expected active PeerLink BFS to select peer: %v", scope.SelectedEntities)
	}
	deliveries := 0
	for _, fact := range scope.Facts {
		if fact.Predicate == "trusts" && slices.Equal(fact.Args, []string{"acct", "peer"}) &&
			slices.Equal(fact.NamespacedRoots, []string{"/a#obs1"}) {
			deliveries++
		}
	}
	if deliveries != 2 {
		t.Fatalf("expected import and BFS deliveries in scope, got %d facts=%+v", deliveries, scope.Facts)
	}
	res, err := domain.EvaluateCollectedScope(scope, nil)
	if err != nil || res.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope: err=%v res=%+v", err, res)
	}
	fact := domain.QueryFactStatus(*res.Snapshot, "trusts", "acct", "peer")
	if fact.Status != domain.StatusSupported ||
		!slices.Equal(fact.SupportingRootObsIDs, []string{"/a#obs1"}) ||
		len(fact.RefutingRootObsIDs) != 0 {
		t.Fatalf("expected deduplicated single root, got %+v", fact)
	}
}

func TestUnionEval_CE04_CrossDirectoryRefutationAndRootDeduplication(t *testing.T) {
	t.Run("cross_directory_refutation_five_states", ueCheckCE04States)
	t.Run("imports_and_bfs_same_root_deduplicates", ueCheckCE04RootDedup)
}

func ueCE05Fixture(t *testing.T) (domain.CatalogState, *MemGraphReader) {
	t.Helper()
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": scPublicSpace("/a"),
	}, scEntity("/a", "acct", domain.VisibilityPublic))
	reader := newScReader()
	pos := scFact("trusts", []string{"acct"}, []int{0}, []string{"/a#obs-pos"}, "/a", "claim-pos")
	neg := scFact("trusts", []string{"acct"}, []int{0}, []string{"/a#obs-neg"}, "/a", "claim-neg")
	neg.Polarity = domain.PolarityNegative
	reader.SetEntityFacts("acct", pos, neg)
	return cat, reader
}

func ueTruncatedScope(t *testing.T) domain.CollectedScope {
	t.Helper()
	cat, reader := ueCE05Fixture(t)
	scope, err := domain.CollectEvalScope(reader, cat, userPrincipal("user:viewer"), domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
		RootEntityIDs: []string{"acct"},
		Budget:        domain.EvalBudget{MaxHops: scHops(0), MaxFactsRead: 1},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if scope.Manifest.Complete || !scope.Usage.Truncated {
		t.Fatalf("expected truncated scope manifest, got %+v usage=%+v", scope.Manifest, scope.Usage)
	}
	if len(scope.Facts) != 1 || scope.Facts[0].Polarity != domain.PolarityPositive {
		t.Fatalf("expected positive prefix within budget, got %+v", scope.Facts)
	}
	return scope
}

func TestUnionEval_DelegatorPresentVsAbsent(t *testing.T) {
	scope := ueTruncatedScope(t)
	absent, err := domain.EvaluateCollectedScope(scope, nil)
	if err != nil {
		t.Fatalf("EvaluateCollectedScope without delegator: %v", err)
	}
	if absent.Status != domain.EvalIncompleteBudgetExceeded || absent.Publishable ||
		absent.DelegationTaskID != "" || absent.RetryHint == "" {
		t.Fatalf("unexpected absent-delegator result: %+v", absent)
	}
	stub := &ueStubDelegator{taskID: "task-123"}
	present, err := domain.EvaluateCollectedScope(scope, stub)
	if err != nil {
		t.Fatalf("EvaluateCollectedScope with delegator: %v", err)
	}
	if present.Status != domain.EvalDelegatedToNib || present.Publishable ||
		present.DelegationTaskID != "task-123" {
		t.Fatalf("unexpected delegator result: %+v", present)
	}
	if len(stub.payloads) != 1 {
		t.Fatalf("expected one handoff payload, got %d", len(stub.payloads))
	}
	payload := stub.payloads[0]
	if payload.Manifest.InputDigest != scope.Manifest.InputDigest ||
		payload.Request.Mode != domain.ScopeModeRoots || payload.InputRef == "" {
		t.Fatalf("unexpected handoff payload: %+v", payload)
	}
}

func TestUnionEval_PermissionTighteningNotReportedAsWithdrawn(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	publicCatalog := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": scPublicSpace("/a"),
	}, scEntity("/a", "root", domain.VisibilityPublic),
		scEntity("/a", "secret", domain.VisibilityPublic))
	reader := newScReader()
	reader.EpochOntology["/a"] = MemOntologyEntry{Epoch: 3, Layer: domain.NewOntologyLayer()}
	reader.SetNeighbors("root", domain.EntityNeighborEdge{
		EdgeID: "edge-root-secret", NeighborEntityID: "secret", NeighborSpacePath: "/a",
		Predicate: "sees", OriginSpacePath: "/a", ClaimID: "claim-see",
	})
	reader.SetEntityFacts("root", scFact(
		"sees", []string{"root", "secret"}, []int{0, 1}, []string{"/a#obs-see"}, "/a", "claim-see",
	))
	request := domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
		RootEntityIDs: []string{"root"}, Budget: domain.EvalBudget{MaxHops: scHops(1)},
	}
	scope, err := domain.CollectEvalScope(reader, publicCatalog, viewer, request)
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	before, err := domain.EvaluateCollectedScope(scope, nil)
	if err != nil || before.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope before: err=%v res=%+v", err, before)
	}
	if got := domain.QueryFactStatus(*before.Snapshot, "sees", "root", "secret"); got.Status != domain.StatusSupported {
		t.Fatalf("expected SUPPORTED before tightening, got %+v", got)
	}
	tightCatalog := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": scPublicSpace("/a"), "/vault": scVaultSpace("/vault"),
	}, scEntity("/a", "root", domain.VisibilityPublic),
		scEntity("/vault", "secret", domain.VisibilityPrivate))
	scope, err = domain.CollectEvalScope(reader, tightCatalog, viewer, request)
	if err != nil {
		t.Fatalf("CollectEvalScope after tightening: %v", err)
	}
	after, err := domain.EvaluateCollectedScope(scope, nil)
	if err != nil || after.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope after: err=%v res=%+v", err, after)
	}
	got := domain.QueryFactStatus(*after.Snapshot, "sees", "root", "secret")
	if got.Status != domain.StatusUnknown || got.Status == domain.StatusWithdrawn {
		t.Fatalf("permission tightening must surface as UNKNOWN, got %+v", got)
	}
}

func TestUnionEval_NilScopeOrInvalidManifest_ReturnsError(t *testing.T) {
	if _, err := domain.EvaluateCollectedScope(domain.CollectedScope{}, nil); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for zero scope, got %v", err)
	}
	invalidCoverage := domain.CollectedScope{Manifest: domain.SnapshotManifest{
		ScopeMode: domain.ScopeModeRoots, ViewerSpace: "/",
		RootEntityIDs: []string{"root"}, CoverageStatus: domain.ScopeCoverageComplete, Complete: false,
	}}
	if _, err := domain.EvaluateCollectedScope(invalidCoverage, nil); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for contradicting manifest, got %v", err)
	}
	unknownCoverage := domain.CollectedScope{Manifest: domain.SnapshotManifest{
		ScopeMode: domain.ScopeModeRoots, ViewerSpace: "/",
		RootEntityIDs: []string{"root"}, CoverageStatus: "BOGUS",
	}}
	if _, err := domain.EvaluateCollectedScope(unknownCoverage, nil); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for bogus coverage, got %v", err)
	}
}

func ueDriftedRevalidation(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": scPublicSpace("/a"), "/b": scPublicSpace("/b"),
	}, scEntity("/a", "acct", domain.VisibilityPublic),
		scEntity("/b", "witness", domain.VisibilityPublic))
	reader := newScReader()
	reader.SetSpaceOntology("/a", 1, domain.NewOntologyLayer())
	reader.SetSpaceOntology("/b", 1, domain.NewOntologyLayer())
	reader.SetEntityFacts("acct",
		ueCE04Fact(domain.PolarityPositive, "/a#obs1", "/a", "claim-a"))
	request := domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
		RootEntityIDs: []string{"acct"}, Budget: domain.EvalBudget{MaxHops: scHops(1)},
	}
	priorScope, err := domain.CollectEvalScope(reader, cat, viewer, request)
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	priorRes, err := domain.EvaluateCollectedScope(priorScope, nil)
	if err != nil || priorRes.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope: err=%v res=%+v", err, priorRes)
	}
	priorFact := domain.QueryFactStatus(*priorRes.Snapshot, "trusts", "acct")
	if priorFact.Status != domain.StatusSupported ||
		!slices.Equal(priorFact.SupportingRootObsIDs, []string{"/a#obs1"}) {
		t.Fatalf("expected prior SUPPORTED, got %+v", priorFact)
	}
	async := domain.AsyncEvalResult{
		PriorManifest: priorScope.Manifest, ReferencedEntityIDs: []string{"acct"},
		Snapshot: priorRes.Snapshot,
	}
	valid, err := domain.RevalidateAsyncResult(priorScope.Manifest, async, cat, viewer)
	if err != nil || valid != domain.VerdictValid {
		t.Fatalf("expected VALID before drift, got verdict=%s err=%v", valid, err)
	}
	catNext := cat.Clone()
	catNext.Generation = cat.Generation + 1
	catNext.PeerLinks["link-refute"] = domain.PeerLink{
		LinkID: "link-refute", SourceSpacePath: "/a", SourceEntityID: "acct",
		TargetSpacePath: "/b", TargetEntityID: "witness", Predicate: "trusts",
		EvidenceOriginSpace: "/b", EvidenceClaimID: "claim-b",
		Version: 1, Status: domain.PeerLinkActive,
	}
	reader.SetNeighbors("acct", domain.EntityNeighborEdge{
		EdgeID: "edge-acct-witness", NeighborEntityID: "witness", NeighborSpacePath: "/b",
		Predicate: "trusts", OriginSpacePath: "/b", ClaimID: "claim-b", PeerLinkID: "link-refute",
	})
	reader.SetEntityFacts("witness",
		ueCE04Fact(domain.PolarityNegative, "/b#obs2", "/b", "claim-b"))
	reader.SetSpaceOntology("/b", 2, domain.NewOntologyLayer())
	currentScope, err := domain.CollectEvalScope(reader, catNext, viewer, request)
	if err != nil {
		t.Fatalf("CollectEvalScope drifted: %v", err)
	}
	if !slices.Contains(currentScope.SelectedEntities, "witness") {
		t.Fatalf("expected traversable refutation edge to select witness: %v", currentScope.SelectedEntities)
	}
	currentRes, err := domain.EvaluateCollectedScope(currentScope, nil)
	if err != nil || currentRes.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope drifted: err=%v res=%+v", err, currentRes)
	}
	contested := domain.QueryFactStatus(*currentRes.Snapshot, "trusts", "acct")
	if contested.Status != domain.StatusContested ||
		!slices.Equal(contested.SupportingRootObsIDs, []string{"/a#obs1"}) ||
		!slices.Equal(contested.RefutingRootObsIDs, []string{"/b#obs2"}) {
		t.Fatalf("expected current CONTESTED conclusion, got %+v", contested)
	}
	verdict, err := domain.RevalidateAsyncResult(currentScope.Manifest, async, catNext, viewer)
	if err != nil || verdict != domain.VerdictStaleMustReeval {
		t.Fatalf("expected STALE_MUST_REEVAL, got verdict=%s err=%v", verdict, err)
	}
}

func uePermissionTightenedRevalidation(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": scPublicSpace("/a"), "/b": scPublicSpace("/b"),
	}, scEntity("/a", "acct", domain.VisibilityPublic),
		scEntity("/b", "witness", domain.VisibilityPublic))
	reader := newScReader()
	reader.SetEntityFacts("acct",
		ueCE04Fact(domain.PolarityPositive, "/a#obs1", "/a", "claim-a"))
	request := domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
		RootEntityIDs: []string{"acct"}, Budget: domain.EvalBudget{MaxHops: scHops(0)},
	}
	scope, err := domain.CollectEvalScope(reader, cat, viewer, request)
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	res, err := domain.EvaluateCollectedScope(scope, nil)
	if err != nil {
		t.Fatalf("EvaluateCollectedScope: %v", err)
	}
	async := domain.AsyncEvalResult{
		PriorManifest: scope.Manifest, ReferencedEntityIDs: []string{"acct", "witness"},
		Snapshot: res.Snapshot,
	}
	if valid, err := domain.RevalidateAsyncResult(scope.Manifest, async, cat, viewer); err != nil ||
		valid != domain.VerdictValid {
		t.Fatalf("expected VALID before tightening, got verdict=%s err=%v", valid, err)
	}
	tight := cat.Clone()
	tight.Spaces["/b"] = scVaultSpace("/b")
	tight.EntityRegistry["witness"] = scEntity("/b", "witness", domain.VisibilityPrivate)
	if _, err := domain.CollectEvalScope(reader, tight, viewer, request); err != nil {
		t.Fatalf("viewer access to /a must remain intact: %v", err)
	}
	verdict, err := domain.RevalidateAsyncResult(scope.Manifest, async, tight, viewer)
	if err != nil || verdict != domain.VerdictPermissionDenied {
		t.Fatalf("expected PERMISSION_DENIED, got verdict=%s err=%v", verdict, err)
	}
}

func ueCE05OutsideBudget(t *testing.T) {
	cat, reader := ueCE05Fixture(t)
	fullScope, err := domain.CollectEvalScope(reader, cat, userPrincipal("user:viewer"), domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
		RootEntityIDs: []string{"acct"},
		Budget:        domain.EvalBudget{MaxHops: scHops(0), MaxFactsRead: 10},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope full: %v", err)
	}
	fullRes, err := domain.EvaluateCollectedScope(fullScope, nil)
	if err != nil || fullRes.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope full: err=%v res=%+v", err, fullRes)
	}
	contested := domain.QueryFactStatus(*fullRes.Snapshot, "trusts", "acct")
	if contested.Status != domain.StatusContested ||
		!slices.Equal(contested.SupportingRootObsIDs, []string{"/a#obs-pos"}) ||
		!slices.Equal(contested.RefutingRootObsIDs, []string{"/a#obs-neg"}) {
		t.Fatalf("full budget must yield CONTESTED, got %+v", contested)
	}
	scope := ueTruncatedScope(t)
	prefix := domain.MergeSignedFacts(scope.Facts)
	if len(prefix) != 1 || !slices.Equal(prefix[0].SupportingRootObsIDs, []string{"/a#obs-pos"}) ||
		len(prefix[0].RefutingRootObsIDs) != 0 {
		t.Fatalf("truncated prefix should support trusts(acct), got %+v", prefix)
	}
	res, err := domain.EvaluateCollectedScope(scope, nil)
	if err != nil {
		t.Fatalf("EvaluateCollectedScope: %v", err)
	}
	if res.Status != domain.EvalIncompleteBudgetExceeded || res.Publishable {
		t.Fatalf("expected non-publishable INCOMPLETE_BUDGET_EXCEEDED, got %+v", res)
	}
	if res.Snapshot != nil {
		t.Fatalf("incomplete evaluation must not publish a conclusion snapshot")
	}
	if !strings.Contains(res.RetryHint, "max_facts_read") {
		t.Fatalf("retry hint should identify truncation reason, got %q", res.RetryHint)
	}
}

func ueSameObsDifferentSpaces(t *testing.T) {
	merged := domain.MergeSignedFacts([]domain.SignedFactRecord{
		ueCE04Fact(domain.PolarityPositive, "/a#obs-1", "/a", "claim-a"),
		ueCE04Fact(domain.PolarityPositive, "/b#obs-1", "/b", "claim-b"),
	})
	if len(merged) != 1 {
		t.Fatalf("expected one merged fact, got %d", len(merged))
	}
	want := []string{"/a#obs-1", "/b#obs-1"}
	if !slices.Equal(merged[0].SupportingRootObsIDs, want) {
		t.Fatalf("expected two distinct namespaced roots %v, got %v", want, merged[0].SupportingRootObsIDs)
	}
	imported := scPublicSpace("/a")
	imported.Imports = []domain.PackageImport{{
		SpacePath: "/b", Mode: domain.ImportOntologyRulesAndFacts,
	}}
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": imported, "/b": scPublicSpace("/b"),
	}, scEntity("/a", "acct", domain.VisibilityPublic))
	reader := newScReader()
	reader.SetEntityFacts("acct", ueCE04Fact(domain.PolarityPositive, "/a#obs-1", "/a", "claim-a"))
	reader.SetSpaceFacts("/b", ueCE04Fact(domain.PolarityPositive, "/b#obs-1", "/b", "claim-b"))
	scope, err := domain.CollectEvalScope(reader, cat, userPrincipal("user:viewer"), domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
		RootEntityIDs: []string{"acct"}, Budget: domain.EvalBudget{MaxHops: scHops(0)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	res, err := domain.EvaluateCollectedScope(scope, nil)
	if err != nil || res.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope: err=%v res=%+v", err, res)
	}
	fact := domain.QueryFactStatus(*res.Snapshot, "trusts", "acct")
	if !slices.Equal(fact.SupportingRootObsIDs, want) {
		t.Fatalf("pipeline must preserve both namespaced roots %v, got %v", want, fact.SupportingRootObsIDs)
	}
}

func ueDelegatorEmptyTask(t *testing.T) {
	scope := ueTruncatedScope(t)
	res, err := domain.EvaluateCollectedScope(scope, &ueStubDelegator{taskID: "   "})
	if err != nil {
		t.Fatalf("EvaluateCollectedScope: %v", err)
	}
	if res.Status != domain.EvalIncompleteBudgetExceeded || res.Publishable || res.DelegationTaskID != "" {
		t.Fatalf("empty task id must degrade to INCOMPLETE_BUDGET_EXCEEDED, got %+v", res)
	}
}

func ueWithdrawalFinalRoot(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": scPublicSpace("/a"), "/b": scPublicSpace("/b"),
	}, scEntity("/a", "acct", domain.VisibilityPublic))
	reader := newScReader()
	reader.RegisterLedgerClaim("/b", "claim-b", "obs-b")
	reader.SetEntityFacts("acct",
		ueCE04Fact(domain.PolarityPositive, "/b#obs-b", "/b", "claim-b"))
	request := domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
		RootEntityIDs: []string{"acct"}, Budget: domain.EvalBudget{MaxHops: scHops(0)},
	}
	beforeScope, err := domain.CollectEvalScope(reader, cat, viewer, request)
	if err != nil {
		t.Fatalf("CollectEvalScope before: %v", err)
	}
	beforeRes, err := domain.EvaluateCollectedScope(beforeScope, nil)
	if err != nil || beforeRes.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope before: err=%v res=%+v", err, beforeRes)
	}
	before := domain.QueryFactStatus(*beforeRes.Snapshot, "trusts", "acct")
	if before.Status != domain.StatusSupported ||
		!slices.Equal(before.SupportingRootObsIDs, []string{"/b#obs-b"}) {
		t.Fatalf("expected SUPPORTED before withdrawal, got %+v", before)
	}
	reader.WithdrawClaim("/b", "claim-b")
	afterScope, err := domain.CollectEvalScope(reader, cat, viewer, request)
	if err != nil {
		t.Fatalf("CollectEvalScope after withdrawal: %v", err)
	}
	if len(afterScope.Facts) != 0 || len(afterScope.WithdrawnFacts) != 1 {
		t.Fatalf("expected no active facts and one withdrawn fact, facts=%+v withdrawn=%+v",
			afterScope.Facts, afterScope.WithdrawnFacts)
	}
	afterRes, err := domain.EvaluateCollectedScope(afterScope, nil)
	if err != nil || afterRes.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope after withdrawal: err=%v res=%+v", err, afterRes)
	}
	after := domain.QueryFactStatus(*afterRes.Snapshot, "trusts", "acct")
	if after.Status != domain.StatusWithdrawn {
		t.Fatalf("final-root retraction must surface as WITHDRAWN, got %+v", after)
	}
	tight := cat.Clone()
	tight.Spaces["/b"] = scVaultSpace("/b")
	tightScope, err := domain.CollectEvalScope(reader, tight, viewer, request)
	if err != nil {
		t.Fatalf("CollectEvalScope with revoked origin: %v", err)
	}
	tightRes, err := domain.EvaluateCollectedScope(tightScope, nil)
	if err != nil || tightRes.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope with revoked origin: err=%v res=%+v", err, tightRes)
	}
	revoked := domain.QueryFactStatus(*tightRes.Snapshot, "trusts", "acct")
	if revoked.Status != domain.StatusUnknown || revoked.Status == domain.StatusWithdrawn {
		t.Fatalf("unauthorized withdrawal history must surface as UNKNOWN, got %+v", revoked)
	}
}

func TestUnionEval_WithdrawalHistoryCaseOverlayFilter(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": scPublicSpace("/a"),
	}, scEntity("/a", "acct", domain.VisibilityPublic))
	reader := newScReader()
	reader.RegisterLedgerClaim("/a", "claim-case", "obs-case")
	seed := domain.SignedFactRecord{
		Predicate: "member", Args: []string{"acct"}, EntityArgIndexes: []int{0},
		Polarity: domain.PolarityPositive, NamespacedRoots: []string{"/a#obs-base"},
		OriginSpacePath: "/a", ClaimID: "claim-base",
	}
	caseFact := ueCE04Fact(domain.PolarityPositive, "/a#obs-case", "/a", "claim-case")
	caseFact.CaseID = "case-overlay"
	reader.SetSpaceFacts("/a", seed, caseFact)
	reader.WithdrawClaim("/a", "claim-case")
	baseReq := domain.ScopeRequest{
		Mode: domain.ScopeModeDirectory, ViewerSpacePath: "/a",
		Budget: domain.EvalBudget{MaxHops: scHops(0)},
	}
	baseScope, err := domain.CollectEvalScope(reader, cat, viewer, baseReq)
	if err != nil {
		t.Fatalf("CollectEvalScope base: %v", err)
	}
	if len(baseScope.WithdrawnFacts) != 0 {
		t.Fatalf("base DIRECTORY query must exclude case-only withdrawal history, got %+v",
			baseScope.WithdrawnFacts)
	}
	baseRes, err := domain.EvaluateCollectedScope(baseScope, nil)
	if err != nil || baseRes.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope base: err=%v res=%+v", err, baseRes)
	}
	if got := domain.QueryFactStatus(*baseRes.Snapshot, "trusts", "acct"); got.Status != domain.StatusUnknown {
		t.Fatalf("base query must not report case-only retraction as WITHDRAWN, got %+v", got)
	}
	caseReq := baseReq
	caseReq.CaseID = "case-overlay"
	caseScope, err := domain.CollectEvalScope(reader, cat, viewer, caseReq)
	if err != nil {
		t.Fatalf("CollectEvalScope case: %v", err)
	}
	if len(caseScope.WithdrawnFacts) != 1 || caseScope.WithdrawnFacts[0].CaseID != "case-overlay" {
		t.Fatalf("matching case overlay query must include its withdrawal, got %+v",
			caseScope.WithdrawnFacts)
	}
	caseRes, err := domain.EvaluateCollectedScope(caseScope, nil)
	if err != nil || caseRes.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope case: err=%v res=%+v", err, caseRes)
	}
	if got := domain.QueryFactStatus(*caseRes.Snapshot, "trusts", "acct"); got.Status != domain.StatusWithdrawn {
		t.Fatalf("matching case overlay retraction must surface as WITHDRAWN, got %+v", got)
	}
}

func TestUnionEval_NeverGroundedWithdrawalStaysUnknown(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": scPublicSpace("/a"), "/b": scPublicSpace("/b"),
	}, scEntity("/a", "acct", domain.VisibilityPublic))
	reader := newScReader()
	reader.RegisterLedgerClaim("/b", "claim-grounded", "obs-grounded")
	reader.Ledgers["/b"].Claims["claim-noroots"] = domain.Claim{
		ID: "claim-noroots", ObsID: "obs-grounded", Predicate: "related",
		Polarity: domain.PolarityPositive, Seq: 1,
		Author: reader.Ledgers["/b"].Claims["claim-grounded"].Author,
	}
	grounded := ueCE04Fact(domain.PolarityPositive, "/b#obs-grounded", "/b", "claim-grounded")
	neverGrounded := ueCE04Fact(domain.PolarityPositive, "", "/b", "claim-noroots")
	neverGrounded.Predicate = "watches"
	neverGrounded.NamespacedRoots = nil
	reader.SetEntityFacts("acct", grounded, neverGrounded)
	reader.WithdrawClaim("/b", "claim-grounded")
	reader.WithdrawClaim("/b", "claim-noroots")
	request := domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
		RootEntityIDs: []string{"acct"}, Budget: domain.EvalBudget{MaxHops: scHops(0)},
	}
	scope, err := domain.CollectEvalScope(reader, cat, viewer, request)
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if len(scope.WithdrawnFacts) != 2 {
		t.Fatalf("expected both retracted claims collected, got %+v", scope.WithdrawnFacts)
	}
	res, err := domain.EvaluateCollectedScope(scope, nil)
	if err != nil || res.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope: err=%v res=%+v", err, res)
	}
	if groundedStatus := domain.QueryFactStatus(*res.Snapshot, "trusts", "acct"); groundedStatus.Status != domain.StatusWithdrawn {
		t.Fatalf("previously grounded retraction must remain WITHDRAWN, got %+v", groundedStatus)
	}
	if neverStatus := domain.QueryFactStatus(*res.Snapshot, "watches", "acct"); neverStatus.Status != domain.StatusUnknown {
		t.Fatalf("never-grounded retraction must remain UNKNOWN, got %+v", neverStatus)
	}
}

func ueRootWhitespacePreserved(t *testing.T) {
	merged := domain.MergeSignedFacts([]domain.SignedFactRecord{
		ueCE04Fact(domain.PolarityPositive, "/a#obs1", "/a", "claim-a"),
		ueCE04Fact(domain.PolarityPositive, "/a#obs1 ", "/a", "claim-b"),
	})
	if len(merged) != 1 {
		t.Fatalf("expected one merged fact, got %d", len(merged))
	}
	want := []string{"/a#obs1", "/a#obs1 "}
	if !slices.Equal(merged[0].SupportingRootObsIDs, want) {
		t.Fatalf("exact observation IDs must be preserved: want %q got %q", want, merged[0].SupportingRootObsIDs)
	}
}

func ueGroupedFixture(t *testing.T) (domain.CatalogState, *MemGraphReader) {
	t.Helper()
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": scPublicSpace("/a"),
	}, scEntity("/a", "root", domain.VisibilityPublic))
	reader := newScReader()
	layer := scLayer(
		[]domain.TermDef{
			scPredicateTerm("item", 2, domain.VisibilityPublic),
			scPredicateTerm("grp_count", 2, domain.VisibilityPublic),
		},
		ueRule("r_group_count",
			"grp_count(G, N) :- item(G, _) |> do fn:group_by(G), let N = fn:count().",
			"grp_count", 2, "/a"),
	)
	reader.SetSpaceOntology("/a", 1, layer)
	mk := func(g, v, claim, root string) domain.SignedFactRecord {
		return domain.SignedFactRecord{
			Predicate: "item", Args: []string{g, v}, Polarity: domain.PolarityPositive,
			NamespacedRoots: []string{root}, OriginSpacePath: "/a", ClaimID: claim,
		}
	}
	reader.SetEntityFacts("root",
		mk("g1", "a", "c1", "/a#o1"),
		mk("g1", "b", "c2", "/a#o2"),
		mk("g2", "c", "c3", "/a#o3"))
	return cat, reader
}

func ueGroupedRequest(maxCreated int) domain.ScopeRequest {
	return domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
		RootEntityIDs: []string{"root"},
		Budget:        domain.EvalBudget{MaxHops: scHops(0), MaxCreatedFacts: maxCreated},
	}
}

func ueGroupedTransformRespectsCreatedFactBudget(t *testing.T) {
	cat, reader := ueGroupedFixture(t)
	viewer := userPrincipal("user:viewer")
	lowScope, err := domain.CollectEvalScope(reader, cat, viewer, ueGroupedRequest(1))
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if !lowScope.Manifest.Complete {
		t.Fatalf("collection should fit budget, got %+v", lowScope.Manifest)
	}
	lowRes, err := domain.EvaluateCollectedScope(lowScope, nil)
	if err != nil {
		t.Fatalf("EvaluateCollectedScope low: %v", err)
	}
	if lowRes.Status != domain.EvalIncompleteBudgetExceeded || lowRes.Publishable ||
		lowRes.Snapshot != nil || !strings.Contains(lowRes.RetryHint, "max_created_facts") {
		t.Fatalf("grouped transform overrun must route through incomplete branch, got %+v", lowRes)
	}
	highScope, err := domain.CollectEvalScope(reader, cat, viewer, ueGroupedRequest(4))
	if err != nil {
		t.Fatalf("CollectEvalScope high: %v", err)
	}
	highRes, err := domain.EvaluateCollectedScope(highScope, nil)
	if err != nil || highRes.Status != domain.EvalComplete ||
		!highRes.Publishable || highRes.Snapshot == nil {
		t.Fatalf("expected COMPLETE under sufficient budget: err=%v res=%+v", err, highRes)
	}
	created := 0
	for _, fact := range highRes.Snapshot.OrderedFacts {
		if fact.Predicate != "grp_count" {
			continue
		}
		created++
		if fact.Status != domain.StatusSupported {
			t.Fatalf("grouped fact should be supported: %+v", fact)
		}
	}
	if created != 2 {
		t.Fatalf("expected two grouped facts, got %d", created)
	}
}

func TestUnionEval_NibReplayDescriptorBindsAuthorizedInputVersions(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	cat, reader := ueCE05Fixture(t)
	request := domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
		RootEntityIDs: []string{"acct"},
		Budget:        domain.EvalBudget{MaxHops: scHops(0), MaxFactsRead: 1},
	}
	reader.SetSpaceOntology("/a", 1, domain.NewOntologyLayer())
	lowScope, err := domain.CollectEvalScope(reader, cat, viewer, request)
	if err != nil {
		t.Fatalf("CollectEvalScope with epoch: %v", err)
	}
	stub := &ueStubDelegator{taskID: "task-replay"}
	res, err := domain.EvaluateCollectedScope(lowScope, stub)
	if err != nil || res.Status != domain.EvalDelegatedToNib || len(stub.payloads) != 1 {
		t.Fatalf("EvaluateCollectedScope: err=%v res=%+v payloads=%d", err, res, len(stub.payloads))
	}
	replay := stub.payloads[0].Replay
	if replay.ReplayID == "" || replay.InputRef != stub.payloads[0].InputRef ||
		!strings.HasPrefix(replay.InputRef, "erya://nib/replay/") ||
		!strings.HasSuffix(replay.InputRef, replay.ReplayID) {
		t.Fatalf("replay descriptor must carry resolvable reference, got %+v", replay)
	}
	if replay.CatalogEpoch != lowScope.Manifest.CatalogEpoch ||
		!maps.Equal(replay.SpaceEpochs, lowScope.Manifest.SpaceEpochs) ||
		!maps.Equal(replay.RuleVersions, lowScope.Manifest.RuleVersions) ||
		replay.InputDigest != lowScope.Manifest.InputDigest ||
		replay.Complete != lowScope.Manifest.Complete ||
		replay.TruncatedBy != lowScope.Manifest.TruncatedBy {
		t.Fatalf("replay descriptor must bind manifest versions: replay=%+v manifest=%+v",
			replay, lowScope.Manifest)
	}
	if replay.Request.Mode != domain.ScopeModeRoots ||
		replay.Request.ViewerSpacePath != "/a" ||
		!slices.Equal(replay.Request.RootEntityIDs, []string{"acct"}) ||
		replay.Request.Budget.MaxHops == nil || *replay.Request.Budget.MaxHops != 0 ||
		replay.Request.Budget.MaxFactsRead != 1 {
		t.Fatalf("replay descriptor request mismatch: %+v", replay.Request)
	}
	resolved, err := domain.ResolveNibHandoffInput(stub.payloads[0])
	if err != nil {
		t.Fatalf("ResolveNibHandoffInput: %v", err)
	}
	if resolved.ContentDigest != replay.CapturedInput.ContentDigest ||
		resolved.Manifest.InputDigest != replay.InputDigest ||
		resolved.Request.Budget.MaxFactsRead != 1 ||
		len(resolved.Facts) != 1 || len(resolved.WithdrawnFacts) != 0 ||
		!slices.Equal(resolved.Facts[0].NamespacedRoots, []string{"/a#obs-pos"}) {
		t.Fatalf("resolved handoff must expose captured truncated prefix and budget, got %+v", resolved)
	}
	tampered := stub.payloads[0]
	tampered.InputRef = "erya://nib/replay/forged"
	if _, err := domain.ResolveNibHandoffInput(tampered); err == nil {
		t.Fatalf("tampered input_ref must fail resolution")
	}
	reader.SetSpaceOntology("/a", 2, domain.NewOntologyLayer())
	changedScope, err := domain.CollectEvalScope(reader, cat, viewer, request)
	if err != nil {
		t.Fatalf("CollectEvalScope changed: %v", err)
	}
	changedStub := &ueStubDelegator{taskID: "task-replay-2"}
	if _, err := domain.EvaluateCollectedScope(changedScope, changedStub); err != nil {
		t.Fatalf("EvaluateCollectedScope changed: %v", err)
	}
	changedReplay := changedStub.payloads[0].Replay
	if changedReplay.ReplayID == replay.ReplayID || changedReplay.InputRef == replay.InputRef {
		t.Fatalf("changed input versions must produce new replay identity: old=%+v new=%+v",
			replay, changedReplay)
	}
	if changedScope.Manifest.SpaceEpochs["/a"] == lowScope.Manifest.SpaceEpochs["/a"] ||
		!maps.Equal(replay.SpaceEpochs, lowScope.Manifest.SpaceEpochs) ||
		replay.CatalogEpoch != lowScope.Manifest.CatalogEpoch ||
		replay.InputDigest != lowScope.Manifest.InputDigest {
		t.Fatalf("handoff must retain captured input versions after input change: replay=%+v old=%+v new=%+v",
			replay, lowScope.Manifest, changedScope.Manifest)
	}
	request.Budget.MaxFactsRead = 10
	fullChanged, err := domain.CollectEvalScope(reader, cat, viewer, request)
	if err != nil {
		t.Fatalf("CollectEvalScope full changed: %v", err)
	}
	fullRes, err := domain.EvaluateCollectedScope(fullChanged, nil)
	if err != nil || fullRes.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope full changed: err=%v res=%+v", err, fullRes)
	}
	async := domain.AsyncEvalResult{
		PriorManifest: stub.payloads[0].Manifest, ReferencedEntityIDs: []string{"acct"},
		Snapshot: fullRes.Snapshot,
	}
	verdict, err := domain.RevalidateAsyncResult(fullChanged.Manifest, async, cat, viewer)
	if err != nil || verdict != domain.VerdictStaleMustReeval {
		t.Fatalf("handoff across real input change must be STALE_MUST_REEVAL, got verdict=%s err=%v", verdict, err)
	}
}

func TestUnionEval_ReplayRevalidationAcceptsCompletedHigherBudgetReplay(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	cat, reader := ueCE05Fixture(t)
	request := func(maxFacts int) domain.ScopeRequest {
		return domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
			RootEntityIDs: []string{"acct"},
			Budget:        domain.EvalBudget{MaxHops: scHops(0), MaxFactsRead: maxFacts},
		}
	}
	lowScope, err := domain.CollectEvalScope(reader, cat, viewer, request(1))
	if err != nil {
		t.Fatalf("CollectEvalScope low: %v", err)
	}
	stub := &ueStubDelegator{taskID: "task-replay"}
	if res, err := domain.EvaluateCollectedScope(lowScope, stub); err != nil ||
		res.Status != domain.EvalDelegatedToNib || len(stub.payloads) != 1 {
		t.Fatalf("EvaluateCollectedScope low: err=%v res=%+v", err, res)
	}
	payload := stub.payloads[0]
	fullScope, err := domain.CollectEvalScope(reader, cat, viewer, request(10))
	if err != nil || !fullScope.Manifest.Complete {
		t.Fatalf("CollectEvalScope full: err=%v manifest=%+v", err, fullScope.Manifest)
	}
	fullRes, err := domain.EvaluateCollectedScope(fullScope, nil)
	if err != nil || fullRes.Snapshot == nil {
		t.Fatalf("EvaluateCollectedScope full: err=%v res=%+v", err, fullRes)
	}
	replay := domain.AsyncEvalResult{
		PriorManifest: payload.Manifest, ReplayManifest: fullScope.Manifest,
		ReferencedEntityIDs: []string{"acct"},
		Snapshot:            fullRes.Snapshot,
	}
	if verdict, err := domain.RevalidateAsyncResult(fullScope.Manifest, replay, cat, viewer); err != nil ||
		verdict != domain.VerdictValid {
		t.Fatalf("completed higher-budget replay must revalidate VALID, got verdict=%s err=%v", verdict, err)
	}
	completeReplay := domain.AsyncEvalResult{
		PriorManifest: fullScope.Manifest, ReplayManifest: fullScope.Manifest,
		ReferencedEntityIDs: []string{"acct"},
		Snapshot:            fullRes.Snapshot,
	}
	if verdict, err := domain.RevalidateAsyncResult(fullScope.Manifest, completeReplay, cat, viewer); err != nil ||
		verdict != domain.VerdictValid {
		t.Fatalf("matched complete manifests must revalidate VALID, got verdict=%s err=%v", verdict, err)
	}
	if verdict, err := domain.RevalidateAsyncResult(lowScope.Manifest, replay, cat, viewer); err != nil ||
		verdict != domain.VerdictStaleMustReeval {
		t.Fatalf("incomplete current manifest must be stale, got verdict=%s err=%v", verdict, err)
	}
	missing := replay
	missing.Snapshot = nil
	if verdict, err := domain.RevalidateAsyncResult(fullScope.Manifest, missing, cat, viewer); err != nil ||
		verdict != domain.VerdictStaleMustReeval {
		t.Fatalf("missing replay snapshot must be stale, got verdict=%s err=%v", verdict, err)
	}
	shrinkScope, err := domain.CollectEvalScope(reader, cat, viewer, request(3))
	if err != nil || !shrinkScope.Manifest.Complete {
		t.Fatalf("CollectEvalScope shrink: err=%v manifest=%+v", err, shrinkScope.Manifest)
	}
	if verdict, err := domain.RevalidateAsyncResult(shrinkScope.Manifest, completeReplay, cat, viewer); err != nil ||
		verdict != domain.VerdictStaleMustReeval {
		t.Fatalf("shrunken budget must be stale, got verdict=%s err=%v", verdict, err)
	}
	catNext := cat.Clone()
	catNext.Generation = cat.Generation + 1
	driftedScope, err := domain.CollectEvalScope(reader, catNext, viewer, request(10))
	if err != nil {
		t.Fatalf("CollectEvalScope drifted: %v", err)
	}
	if verdict, err := domain.RevalidateAsyncResult(driftedScope.Manifest, replay, catNext, viewer); err != nil ||
		verdict != domain.VerdictStaleMustReeval {
		t.Fatalf("graph drift must be stale, got verdict=%s err=%v", verdict, err)
	}
}

func TestUnionEval_ReplayRevalidationAcceptsCreatedFactLimitReplay(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	cat, reader := ueGroupedFixture(t)
	lowScope, err := domain.CollectEvalScope(reader, cat, viewer, ueGroupedRequest(1))
	if err != nil || !lowScope.Manifest.Complete {
		t.Fatalf("CollectEvalScope low: err=%v manifest=%+v", err, lowScope.Manifest)
	}
	stub := &ueStubDelegator{taskID: "task-created"}
	lowRes, err := domain.EvaluateCollectedScope(lowScope, stub)
	if err != nil || lowRes.Status != domain.EvalDelegatedToNib || len(stub.payloads) != 1 {
		t.Fatalf("EvaluateCollectedScope low: err=%v res=%+v", err, lowRes)
	}
	payload := stub.payloads[0]
	if payload.Manifest.Complete || payload.Manifest.TruncatedBy != "max_created_facts" {
		t.Fatalf("delegation manifest must record created-fact truncation: %+v", payload.Manifest)
	}
	highScope, err := domain.CollectEvalScope(reader, cat, viewer, ueGroupedRequest(4))
	if err != nil || !highScope.Manifest.Complete {
		t.Fatalf("CollectEvalScope high: err=%v manifest=%+v", err, highScope.Manifest)
	}
	highRes, err := domain.EvaluateCollectedScope(highScope, nil)
	if err != nil || highRes.Snapshot == nil || highRes.Status != domain.EvalComplete {
		t.Fatalf("EvaluateCollectedScope high: err=%v res=%+v", err, highRes)
	}
	replay := domain.AsyncEvalResult{
		PriorManifest: payload.Manifest, ReplayManifest: highScope.Manifest,
		ReferencedEntityIDs: []string{"root"},
		Snapshot:            highRes.Snapshot,
	}
	if verdict, err := domain.RevalidateAsyncResult(highScope.Manifest, replay, cat, viewer); err != nil ||
		verdict != domain.VerdictValid {
		t.Fatalf("created-fact limit replay must revalidate VALID, got verdict=%s err=%v", verdict, err)
	}
	if verdict, err := domain.RevalidateAsyncResult(lowScope.Manifest, replay, cat, viewer); err != nil ||
		verdict != domain.VerdictStaleMustReeval {
		t.Fatalf("incomplete current created-fact manifest must be stale, got verdict=%s err=%v", verdict, err)
	}
}

func ueReplayOnlySpaceFixture() (domain.CatalogState, *MemGraphReader, func(int) domain.ScopeRequest) {
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": scPublicSpace("/a"), "/b": scPublicSpace("/b"),
	}, scEntity("/a", "acct", domain.VisibilityPublic),
		scEntity("/b", "witness", domain.VisibilityPublic))
	cat.PeerLinks["link-aw"] = domain.PeerLink{
		LinkID: "link-aw", SourceSpacePath: "/a", SourceEntityID: "acct",
		TargetSpacePath: "/b", TargetEntityID: "witness", Predicate: "trusts",
		EvidenceOriginSpace: "/b", EvidenceClaimID: "claim-link",
		Version: 1, Status: domain.PeerLinkActive,
	}
	reader := newScReader()
	reader.SetSpaceOntology("/a", 1, domain.NewOntologyLayer())
	reader.SetSpaceOntology("/b", 1, domain.NewOntologyLayer())
	reader.SetSpaceFacts("/a", scFact("trusts", []string{"acct"}, []int{0},
		[]string{"/a#obs-a"}, "/a", "claim-a"))
	reader.SetNeighbors("acct", domain.EntityNeighborEdge{
		EdgeID: "edge-acct-witness", NeighborEntityID: "witness", NeighborSpacePath: "/b",
		Predicate: "trusts", OriginSpacePath: "/b", ClaimID: "claim-link", PeerLinkID: "link-aw",
	})
	request := func(maxFacts int) domain.ScopeRequest {
		return domain.ScopeRequest{
			Mode: domain.ScopeModeDirectory, ViewerSpacePath: "/a",
			Budget: domain.EvalBudget{MaxHops: scHops(1), MaxFactsRead: maxFacts},
		}
	}
	return cat, reader, request
}

func TestUnionEval_ReplayRevalidationRejectsDriftInReplayOnlySpace(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	cat, reader, request := ueReplayOnlySpaceFixture()
	handoffScope, err := domain.CollectEvalScope(reader, cat, viewer, request(1))
	if err != nil || handoffScope.Manifest.Complete {
		t.Fatalf("expected truncated handoff scope: err=%v manifest=%+v", err, handoffScope.Manifest)
	}
	if _, ok := handoffScope.Manifest.SpaceEpochs["/b"]; ok {
		t.Fatalf("handoff must not reach /b: %+v", handoffScope.Manifest.SpaceEpochs)
	}
	stub := &ueStubDelegator{taskID: "task-replay-space"}
	if res, err := domain.EvaluateCollectedScope(handoffScope, stub); err != nil ||
		res.Status != domain.EvalDelegatedToNib || len(stub.payloads) != 1 {
		t.Fatalf("delegate handoff: err=%v res=%+v", err, res)
	}
	replayScope, err := domain.CollectEvalScope(reader, cat, viewer, request(10))
	if err != nil || !replayScope.Manifest.Complete ||
		replayScope.Manifest.SpaceEpochs["/b"] != 1 {
		t.Fatalf("replay scope: err=%v manifest=%+v", err, replayScope.Manifest)
	}
	replayRes, err := domain.EvaluateCollectedScope(replayScope, nil)
	if err != nil || replayRes.Snapshot == nil ||
		domain.QueryFactStatus(*replayRes.Snapshot, "trusts", "acct").Status != domain.StatusSupported {
		t.Fatalf("replay evaluation must be SUPPORTED: err=%v res=%+v", err, replayRes)
	}
	async := domain.AsyncEvalResult{
		PriorManifest: stub.payloads[0].Manifest, ReplayManifest: replayScope.Manifest,
		ReferencedEntityIDs: []string{"acct", "witness"}, Snapshot: replayRes.Snapshot,
	}
	if verdict, err := domain.RevalidateAsyncResult(replayScope.Manifest, async, cat, viewer); err != nil ||
		verdict != domain.VerdictValid {
		t.Fatalf("unchanged replay must revalidate VALID, got verdict=%s err=%v", verdict, err)
	}
	reader.SetSpaceOntology("/b", 2, domain.NewOntologyLayer())
	reader.SetEntityFacts("witness", ueCE04Fact(
		domain.PolarityNegative, "/b#obs-refute", "/b", "claim-refute"))
	currentScope, err := domain.CollectEvalScope(reader, cat, viewer, request(10))
	if err != nil {
		t.Fatalf("current scope: %v", err)
	}
	currentRes, err := domain.EvaluateCollectedScope(currentScope, nil)
	if err != nil || currentRes.Snapshot == nil ||
		domain.QueryFactStatus(*currentRes.Snapshot, "trusts", "acct").Status != domain.StatusContested {
		t.Fatalf("refutation in replay-only space must be CONTESTED: err=%v res=%+v", err, currentRes)
	}
	if verdict, err := domain.RevalidateAsyncResult(currentScope.Manifest, async, cat, viewer); err != nil ||
		verdict != domain.VerdictStaleMustReeval {
		t.Fatalf("replay-only space drift must be STALE_MUST_REEVAL, got verdict=%s err=%v", verdict, err)
	}
}

func ueCaseOverlayFixture() (domain.CatalogState, *MemGraphReader, domain.ScopeRequest) {
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": scPublicSpace("/a"),
	}, scEntity("/a", "acct", domain.VisibilityPublic))
	reader := newScReader()
	reader.RegisterLedgerClaim("/a", "claim-case", "obs-case")
	seed := domain.SignedFactRecord{
		Predicate: "member", Args: []string{"acct"}, EntityArgIndexes: []int{0},
		Polarity: domain.PolarityPositive, NamespacedRoots: []string{"/a#obs-base"},
		OriginSpacePath: "/a", ClaimID: "claim-base",
	}
	caseFact := ueCE04Fact(domain.PolarityPositive, "/a#obs-case", "/a", "claim-case")
	caseFact.CaseID = "case-overlay"
	reader.SetSpaceFacts("/a", seed, caseFact)
	reader.WithdrawClaim("/a", "claim-case")
	return cat, reader, domain.ScopeRequest{
		Mode: domain.ScopeModeDirectory, ViewerSpacePath: "/a",
		Budget: domain.EvalBudget{MaxHops: scHops(0)},
	}
}

func TestUnionEval_CaseReplayRejectsBaseManifestRevalidation(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	cat, reader, baseReq := ueCaseOverlayFixture()
	baseScope, err := domain.CollectEvalScope(reader, cat, viewer, baseReq)
	if err != nil {
		t.Fatalf("CollectEvalScope base: %v", err)
	}
	caseReq := baseReq
	caseReq.CaseID = "case-overlay"
	caseScope, err := domain.CollectEvalScope(reader, cat, viewer, caseReq)
	if err != nil {
		t.Fatalf("CollectEvalScope case: %v", err)
	}
	if baseScope.Manifest.CaseID != "" || caseScope.Manifest.CaseID != "case-overlay" ||
		baseScope.Manifest.InputDigest == caseScope.Manifest.InputDigest {
		t.Fatalf("case manifest must bind case identity and withdrawal inputs: base=%+v case=%+v",
			baseScope.Manifest, caseScope.Manifest)
	}
	caseRes, err := domain.EvaluateCollectedScope(caseScope, nil)
	if err != nil || caseRes.Snapshot == nil ||
		domain.QueryFactStatus(*caseRes.Snapshot, "trusts", "acct").Status != domain.StatusWithdrawn {
		t.Fatalf("case scope must evaluate WITHDRAWN: err=%v res=%+v", err, caseRes)
	}
	asyncCase := domain.AsyncEvalResult{
		PriorManifest: caseScope.Manifest, ReplayManifest: caseScope.Manifest,
		ReferencedEntityIDs: []string{"acct"}, Snapshot: caseRes.Snapshot,
	}
	if verdict, err := domain.RevalidateAsyncResult(baseScope.Manifest, asyncCase, cat, viewer); err != nil ||
		verdict != domain.VerdictStaleMustReeval {
		t.Fatalf("case result revalidated against base manifest must be STALE, got verdict=%s err=%v",
			verdict, err)
	}
	if verdict, err := domain.RevalidateAsyncResult(caseScope.Manifest, asyncCase, cat, viewer); err != nil ||
		verdict != domain.VerdictValid {
		t.Fatalf("matching case manifest must revalidate VALID, got verdict=%s err=%v", verdict, err)
	}
}

func TestUnionEval_BaseOnlyImportExcludesCaseWithdrawal(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	imported := scPublicSpace("/a")
	imported.Imports = []domain.PackageImport{{
		SpacePath: "/b", Mode: domain.ImportOntologyRulesAndFacts,
	}}
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": imported, "/b": scPublicSpace("/b"),
	}, scEntity("/a", "acct", domain.VisibilityPublic))
	reader := newScReader()
	reader.RegisterLedgerClaim("/a", "claim-local", "obs-local")
	reader.RegisterLedgerClaim("/b", "claim-b", "obs-b")
	localFact := ueCE04Fact(domain.PolarityPositive, "/a#obs-local", "/a", "claim-local")
	localFact.CaseID = "case-x"
	importFact := ueCE04Fact(domain.PolarityPositive, "/b#obs-b", "/b", "claim-b")
	importFact.CaseID = "case-x"
	reader.SetEntityFacts("acct", localFact)
	reader.SetSpaceFacts("/b", importFact)
	reader.WithdrawClaim("/a", "claim-local")
	reader.WithdrawClaim("/b", "claim-b")
	scope, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/a",
		RootEntityIDs: []string{"acct"}, CaseID: "case-x",
		Budget: domain.EvalBudget{MaxHops: scHops(0)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if len(scope.WithdrawnFacts) != 1 || scope.WithdrawnFacts[0].OriginSpacePath != "/a" {
		t.Fatalf("base-only import must exclude case-only tombstone from /b, got %+v", scope.WithdrawnFacts)
	}
	res, err := domain.EvaluateCollectedScope(scope, nil)
	if err != nil || res.Snapshot == nil ||
		domain.QueryFactStatus(*res.Snapshot, "trusts", "acct").Status != domain.StatusWithdrawn {
		t.Fatalf("local case overlay must remain WITHDRAWN: err=%v res=%+v", err, res)
	}
}

func ueSoleEntityFactWithdrawal(
	t *testing.T,
	cat domain.CatalogState,
	reader *MemGraphReader,
	req domain.ScopeRequest,
) domain.UnionEvalResult {
	t.Helper()
	viewer := userPrincipal("user:viewer")
	scope, err := domain.CollectEvalScope(reader, cat, viewer, req)
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	res, err := domain.EvaluateCollectedScope(scope, nil)
	if err != nil {
		t.Fatalf("EvaluateCollectedScope: %v", err)
	}
	return res
}

func TestUnionEval_SoleEntityFactRetractionLosesWithdrawnFixed(t *testing.T) {
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/a": scPublicSpace("/a"), "/vault": scVaultSpace("/vault"),
	}, scEntity("/a", "acct", domain.VisibilityPublic))
	reader := newScReader()
	reader.RegisterLedgerClaim("/a", "claim-only", "obs-only")
	reader.SetSpaceFacts("/a",
		ueCE04Fact(domain.PolarityPositive, "/a#obs-only", "/a", "claim-only"))
	req := domain.ScopeRequest{
		Mode: domain.ScopeModeDirectory, ViewerSpacePath: "/a",
		Budget: domain.EvalBudget{MaxHops: scHops(0)},
	}
	before := ueSoleEntityFactWithdrawal(t, cat, reader, req)
	if before.Snapshot == nil ||
		domain.QueryFactStatus(*before.Snapshot, "trusts", "acct").Status != domain.StatusSupported {
		t.Fatalf("expected SUPPORTED before retraction, got %+v", before)
	}
	reader.WithdrawClaim("/a", "claim-only")
	afterScope, err := domain.CollectEvalScope(reader, cat, userPrincipal("user:viewer"), req)
	if err != nil {
		t.Fatalf("CollectEvalScope after retraction: %v", err)
	}
	if len(afterScope.Facts) != 0 || len(afterScope.WithdrawnFacts) != 1 {
		t.Fatalf("expected one sole-fact tombstone, facts=%+v withdrawn=%+v",
			afterScope.Facts, afterScope.WithdrawnFacts)
	}
	after := ueSoleEntityFactWithdrawal(t, cat, reader, req)
	if after.Snapshot == nil ||
		domain.QueryFactStatus(*after.Snapshot, "trusts", "acct").Status != domain.StatusWithdrawn {
		t.Fatalf("sole entity fact retraction must be WITHDRAWN, got %+v", after)
	}
	tight := cat.Clone()
	tight.EntityRegistry["acct"] = scEntity("/vault", "acct", domain.VisibilityPrivate)
	tight.EntityFootprints["acct"] = []domain.FootprintEntry{
		{SpacePath: "/vault", LinkKind: domain.FootprintNative},
	}
	revoked := ueSoleEntityFactWithdrawal(t, tight, reader, req)
	if revoked.Snapshot == nil {
		t.Fatalf("revoked evaluation must still produce a snapshot")
	}
	if got := domain.QueryFactStatus(*revoked.Snapshot, "trusts", "acct"); got.Status != domain.StatusUnknown {
		t.Fatalf("revoked entity access must remain UNKNOWN, got %+v", got)
	}
}

func TestUnionEval_Adversarial(t *testing.T) {
	cases := []struct {
		name string
		fn   func(*testing.T)
	}{
		{"ce05_refutation_just_outside_budget_never_publishes_supported", ueCE05OutsideBudget},
		{"ce06_late_nib_result_after_new_refutation_edge_rejected", ueDriftedRevalidation},
		{"ce06_late_nib_result_after_permission_tightened_denied", uePermissionTightenedRevalidation},
		{"same_obs_id_in_different_spaces_not_collapsed", ueSameObsDifferentSpaces},
		{"root_whitespace_preserved_exact_identity", ueRootWhitespacePreserved},
		{"final_root_withdrawal_surfaces_withdrawn_not_unknown", ueWithdrawalFinalRoot},
		{"grouped_transform_created_fact_budget_enforced", ueGroupedTransformRespectsCreatedFactBudget},
		{"delegator_returning_empty_task_id_fails_closed", ueDelegatorEmptyTask},
	}
	for _, tc := range cases {
		t.Run(tc.name, tc.fn)
	}
}
