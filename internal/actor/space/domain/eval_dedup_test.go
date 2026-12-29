package domain_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	dedupPath  = "/ops"
	dedupLimit = 5000
)

func dedupReq(f *spaceFixture, summary string, mut domain.WriteMutation, limit int) space.ApplyMutationReq {
	return space.ApplyMutationReq{SpacePath: dedupPath, Catalog: f.cat, AncestorOntologies: f.layers, Principal: f.admin, WriteDiffMaxFacts: limit, Summary: summary, Mutation: mut}
}

func dedupClaimReq(f *spaceFixture, prefix string) space.ApplyMutationReq {
	return dedupReq(f, prefix, v2SpaceClaimsMutation(dedupPath, prefix, 1, f.admin), dedupLimit)
}

func dedupCache(t *testing.T, a *space.SpaceActor) *space.EvalSnapCache {
	t.Helper()
	var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
	if err := a.GetStateManager().Get(t.Context(), actorrt.KeyActorEnvelope, &env); err != nil {
		t.Fatalf("load live actor envelope: %v", err)
	}
	return env.Domain.EvalSnapCache
}

func dedupState(t *testing.T, f *spaceFixture) domain.SpaceState {
	t.Helper()
	exists, err := f.harness.StateManager(dedupPath).Contains(t.Context(), actorrt.KeyActorEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	if exists {
		return f.envelope(dedupPath).Domain.State
	}
	state, err := domain.NewSpaceState(dedupPath)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func dedupOntology(req space.ApplyMutationReq, state domain.SpaceState) domain.EffectiveOntology {
	var overlay *domain.OntologyLayer
	if layer, ok := state.CaseOverlays[req.Mutation.CaseID]; ok && req.Mutation.CaseID != "" {
		overlay = &layer
	}
	return domain.ResolveEffectiveOntology(req.AncestorOntologies, state.Ontology, overlay, req.Mutation.CaseID)
}

func dedupEval(req space.ApplyMutationReq, state domain.SpaceState) (domain.EvalSnapshot, error) {
	return domain.EvaluateSpace(dedupOntology(req, state), nil, state.Ledger, domain.EvalOptions{MaxCreatedFacts: req.WriteDiffMaxFacts})
}

func dedupEvalOK(t *testing.T, req space.ApplyMutationReq, state domain.SpaceState) domain.EvalSnapshot {
	t.Helper()
	snap, err := dedupEval(req, state)
	if err != nil {
		t.Fatalf("uncached evaluation for %q: %v", req.Summary, err)
	}
	return snap
}

func dedupJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func dedupEqualJSON(t *testing.T, label string, want, got []byte) {
	t.Helper()
	if !bytes.Equal(want, got) {
		t.Fatalf("%s JSON mismatch\nwant: %s\n got: %s", label, want, got)
	}
}

func dedupCommitted(t *testing.T, req space.ApplyMutationReq, resp *space.ApplyMutationResp) {
	t.Helper()
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted || resp.Result.Revision == nil {
		t.Fatalf("%q = %+v, want committed revision", req.Summary, resp)
	}
}

// Resolve and evaluate both persisted states afresh under the incoming request.
func dedupApply(t *testing.T, f *spaceFixture, a *space.SpaceActor, req space.ApplyMutationReq) (*space.ApplyMutationResp, *space.EvalSnapCache) {
	t.Helper()
	before := dedupState(t, f)
	resp, err := a.ApplyMutation(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	cache := dedupCache(t, a)
	dedupCommitted(t, req, resp)
	after := dedupState(t, f)
	if len(after.Revisions) != len(before.Revisions)+1 || resp.NeedsReeval || resp.Result.NeedsReeval {
		t.Fatalf("%q: revisions %d -> %d, reevaluation = %t/%t", req.Summary, len(before.Revisions), len(after.Revisions), resp.NeedsReeval, resp.Result.NeedsReeval)
	}
	// These fixtures have no inquiries or receipts; only the persisted
	// revision can contribute result-driven events.
	revision := &after.Revisions[len(after.Revisions)-1]
	if revision.RevID != resp.Result.Revision.RevID {
		t.Fatalf("%q returned revision %d but persisted %d", req.Summary, resp.Result.Revision.RevID, revision.RevID)
	}
	result := domain.ApplyResult{Outcome: domain.OutcomeCommitted, Revision: revision}
	prev, next := dedupEvalOK(t, req, before), dedupEvalOK(t, req, after)
	want := domain.DiffCognitiveEvents(dedupPath, req.Principal, prev, next, result)
	dedupEqualJSON(t, req.Summary+" ordered events", dedupJSON(t, want), dedupJSON(t, resp.Events))
	return resp, cache
}

func dedupWarm(t *testing.T, cache *space.EvalSnapCache) {
	t.Helper()
	if cache == nil || cache.Snapshot == nil {
		t.Fatalf("expected a committed snapshot in the wrapped manager, got %+v", cache)
	}
}

func dedupHit(t *testing.T, cache *space.EvalSnapCache) {
	t.Helper()
	dedupWarm(t, cache)
	if !cache.CacheHit || cache.LastEvalCount != 1 {
		t.Fatalf("cache = %+v, want hit with exactly one evaluation", cache)
	}
}

func dedupMiss(t *testing.T, cache *space.EvalSnapCache) {
	t.Helper()
	dedupWarm(t, cache)
	if cache.CacheHit || cache.LastEvalCount < 2 {
		t.Fatalf("cache = %+v, want miss and fresh pre/post evaluations", cache)
	}
}

func testDedupConsecutive(t *testing.T) {
	f := newSpaceFixture(t)
	a := f.actor(dedupPath)
	if a.GetStateManager() == f.harness.StateManager(dedupPath) {
		t.Fatal("MemHarness did not install the actor state manager wrapper")
	}
	for i := 1; i <= 5; i++ {
		req := dedupClaimReq(f, fmt.Sprintf("dedup%d", i))
		probeBefore := space.EvalSnapshotCount()
		resp, cache := dedupApply(t, f, a, req)
		probeDelta := space.EvalSnapshotCount() - probeBefore
		if countEvent(resp.Events, string(domain.EventBeliefChanged)) != 1 {
			t.Fatalf("write %d: expected one belief transition, got %+v", i, resp.Events)
		}
		if i == 1 {
			if probeDelta != 1 {
				t.Fatalf("write 1 snapshotState evaluations = %d, want 1 (cold pre-write)", probeDelta)
			}
			continue
		}
		t.Run(fmt.Sprintf("write_%d_cache", i), func(t *testing.T) {
			dedupHit(t, cache)
			if probeDelta != 0 {
				t.Fatalf("write %d snapshotState evaluations = %d, want 0 (warm cache and post-write reuse)", i, probeDelta)
			}
		})
	}
}

func testDedupFootprint(t *testing.T) {
	f := newSpaceFixture(t)
	a := f.actor(dedupPath)
	legacy := spacePredicateTerm("legacy_footprint", false)
	legacy.OriginSpace = dedupPath
	seed := v2SpaceEntityMutation(dedupPath, "person:legacy", "claim:legacy", legacy.Name, f.admin)
	seed.Terms = []domain.TermDef{legacy}
	dedupApply(t, f, a, dedupReq(f, "seed legacy predicate", seed, dedupLimit))
	before := dedupState(t, f)

	// The newest revision already contains the current effective ontology, so
	// an older inherited-only term cannot force an insertion. A case mask removes
	// the term from that revision while the unscoped local term remains active.
	mask := legacy
	mask.BoundCaseID, mask.Lifecycle, mask.Version = "case-A", domain.LifecycleDeprecated, 2
	req := dedupReq(f, "mask legacy predicate", domain.WriteMutation{CaseID: mask.BoundCaseID, Terms: []domain.TermDef{mask}}, dedupLimit)
	wantState, wantResult, err := domain.ApplySpaceMutationV2(req.Catalog, req.AncestorOntologies, before, req.Principal, "", req.Summary, req.Mutation, req.WriteDiffMaxFacts)
	if err != nil {
		t.Fatal(err)
	}
	gotState, gotResult, snapshot, fallback, err := domain.ApplySpaceMutationV2WithSnapshot(req.Catalog, req.AncestorOntologies, before, req.Principal, "", req.Summary, req.Mutation, req.WriteDiffMaxFacts)
	if err != nil || !reflect.DeepEqual(wantState, gotState) || !reflect.DeepEqual(wantResult, gotResult) {
		t.Fatalf("snapshot seam changed the ordinary apply result: %v", err)
	}
	resp, _ := dedupApply(t, f, a, req)
	after := dedupState(t, f)
	if _, retained := after.Ledger.Claims["claim:legacy"]; !retained {
		t.Fatal("case mask removed the underlying claim")
	}
	prev, unmerged := dedupEvalOK(t, req, before), dedupEvalOK(t, req, after)
	key := domain.CanonicalFactKey(legacy.Name, []string{"person:legacy"})
	onto := dedupOntology(req, after)
	if _, exists := onto.Terms[legacy.Name]; exists {
		t.Fatal("case overlay did not mask the local predicate")
	}
	onto.Terms[legacy.Name] = after.Ontology.Terms[legacy.Name]
	merged, err := domain.EvaluateSpace(onto, nil, after.Ledger, domain.EvalOptions{MaxCreatedFacts: dedupLimit})
	if err != nil {
		t.Fatal(err)
	}
	if prev.Facts[key].Status != domain.StatusSupported || merged.Facts[key].Status != domain.StatusSupported {
		t.Fatal("pre-write and footprint views must both support the legacy fact")
	}
	unmergedDiff := domain.DiffCognitiveEvents(dedupPath, req.Principal, prev, unmerged, wantResult)
	mergedDiff := domain.DiffCognitiveEvents(dedupPath, req.Principal, prev, merged, wantResult)
	isRetraction := func(ev domain.CognitiveEvent) bool {
		return ev.Type == domain.EventBeliefChanged && ev.FactKey == key && ev.BeforeStatus == domain.StatusSupported && ev.AfterStatus == domain.StatusUnknown
	}
	if !slices.ContainsFunc(unmergedDiff, isRetraction) || slices.ContainsFunc(mergedDiff, isRetraction) {
		t.Fatalf("merged snapshot must hide the legacy retraction: unmerged=%+v merged=%+v", unmergedDiff, mergedDiff)
	}
	dedupEqualJSON(t, "unmerged footprint events", dedupJSON(t, unmergedDiff), dedupJSON(t, resp.Events))
	if !fallback || snapshot == nil || snapshot.Facts[key].Status != domain.StatusSupported {
		t.Fatalf("snapshot seam = (%+v, %t), want merged snapshot and footprint fallback", snapshot, fallback)
	}
}

func testDedupAncestorKey(t *testing.T) {
	f := newSpaceFixture(t)
	a := f.actor(dedupPath)
	dedupApply(t, f, a, dedupClaimReq(f, "ancestor_seed"))
	_, control := dedupApply(t, f, a, dedupClaimReq(f, "ancestor_control"))
	before := dedupState(t, f)
	req := dedupClaimReq(f, "ancestor_changed")
	key := domain.CanonicalFactKey("danger", []string{"person:ancestor_seed1"})
	old := dedupEvalOK(t, req, before)
	changed := f.layers[0].Clone()
	changed.Rules["ancestor_rule"] = domain.RuleDef{ID: "ancestor_rule", MangleClause: "danger(X) :- flagged(X).", Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1}
	req.AncestorOntologies = []domain.OntologyLayer{changed}
	fresh := dedupEvalOK(t, req, before)
	if _, exists := old.Facts[key]; exists || fresh.Facts[key].Status != domain.StatusSupported {
		t.Fatal("new ancestor rule must derive a fact from retained evidence before the write")
	}
	_, miss := dedupApply(t, f, a, req)
	dedupHit(t, control)
	dedupMiss(t, miss)
}

func dedupCheckReeval(t *testing.T, f *spaceFixture, req space.ApplyMutationReq, resp *space.ApplyMutationResp) {
	t.Helper()
	dedupCommitted(t, req, resp)
	rev := resp.Result.Revision.RevID
	state := dedupState(t, f)
	if len(state.Revisions) == 0 || state.Revisions[len(state.Revisions)-1].RevID != rev || !resp.NeedsReeval || !resp.Result.NeedsReeval {
		t.Fatalf("%q did not persist revision %d with reevaluation pending: %+v", req.Summary, rev, resp)
	}
	var pending []domain.CognitiveEvent
	for _, ev := range resp.Events {
		if ev.Type == domain.EventFactCommittedReevalPending {
			pending = append(pending, ev)
		}
	}
	if len(pending) != 1 || pending[0].RevID != rev || pending[0].SpacePath != dedupPath {
		t.Fatalf("%q: reevaluation events = %+v, want one for /ops revision %d", req.Summary, pending, rev)
	}
}

func testDedupBudgetKey(t *testing.T) {
	f := newSpaceFixture(t)
	a := f.actor(dedupPath)
	warm := v2ExplodingMutation(dedupPath, "quota", 4, f.admin)
	dedupApply(t, f, a, dedupReq(f, "warm at 5000", warm, dedupLimit))
	_, control := dedupApply(t, f, a, dedupReq(f, "same budget control", dedupObservationMutation(f, "obs:quota-control"), dedupLimit))
	before := dedupState(t, f)
	disable := warm.Rules[0]
	disable.Version++
	disable.Lifecycle = domain.LifecycleDeprecated
	req := dedupReq(f, "lower budget to 10", domain.WriteMutation{Rules: []domain.RuleDef{disable}}, 10)
	if _, err := dedupEval(req, before); !errors.Is(err, domain.ErrEvalFactLimitExceeded) {
		t.Fatalf("lower budget must trip pre-write evaluation: %v", err)
	}
	probeBefore := space.EvalSnapshotCount()
	resp, err := a.ApplyMutation(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if delta := space.EvalSnapshotCount() - probeBefore; delta != 2 {
		t.Fatalf("budget_key snapshotState evaluations = %d, want 2 (pre-write cap hit plus post-write fallback)", delta)
	}
	dedupCheckReeval(t, f, req, resp)
	// The pre-write cap hit must not suppress the post-write evaluation: the
	// deprecated rule lets the committed state evaluate cleanly at budget 10.
	dedupEvalOK(t, req, dedupState(t, f))
	cleared := dedupCache(t, a)
	dedupHit(t, control)
	if cleared != nil {
		t.Fatalf("cache after lower-budget evaluation = %+v, want nil", cleared)
	}
}

func testDedupIngestRejection(t *testing.T) {
	for _, tc := range []struct {
		method  string
		wantErr error
	}{
		{"observation", domain.ErrInvalidObservation},
		{"claim", domain.ErrInvalidClaim},
	} {
		t.Run(tc.method, func(t *testing.T) {
			f := newSpaceFixture(t)
			a := f.actor(dedupPath)
			_, warm := dedupApply(t, f, a, dedupClaimReq(f, "ingest_rejection_seed"))
			dedupWarm(t, warm)
			before := dedupJSON(t, f.envelope(dedupPath))
			var err error
			switch tc.method {
			case "observation":
				obs := dedupObservationMutation(f, "obs:rejected_ingest").Observations[0]
				obs.SourceKind = "LEGACY_IMPORT"
				_, err = a.IngestObservation(t.Context(), space.IngestObservationReq{SpacePath: dedupPath, Catalog: &f.cat, Observation: obs})
			case "claim":
				claim := v2SpaceClaimsMutation(dedupPath, "rejected_ingest", 1, f.admin).Claims[0]
				claim.Predicate = "obsolete_predicate"
				_, err = a.IngestClaim(t.Context(), space.IngestClaimReq{SpacePath: dedupPath, Catalog: &f.cat, AncestorOntologies: f.layers, Claim: claim})
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("%s rejection error = %v, want %v", tc.method, err, tc.wantErr)
			}
			dedupEqualJSON(t, "persisted envelope after rejected ingestion", before, dedupJSON(t, f.envelope(dedupPath)))
			if retained := dedupCache(t, a); retained != nil {
				t.Fatalf("%s rejection left a live eval cache: %+v", tc.method, retained)
			}
			_, follow := dedupApply(t, f, a, dedupClaimReq(f, "after_rejected_ingest"))
			dedupMiss(t, follow)
		})
	}
}

func testDedupCaseKey(t *testing.T) {
	f := newSpaceFixture(t)
	a := f.actor(dedupPath)
	caseSeed := func(caseID, suffix, head string) space.ApplyMutationReq {
		term := spacePredicateTerm("case_fact_"+suffix, false)
		term.OriginSpace, term.BoundCaseID, term.Lifecycle = dedupPath, caseID, domain.LifecycleDraftLocal
		mut := v2SpaceEntityMutation(dedupPath, "person:case_"+suffix, "claim:case_"+suffix, term.Name, f.admin)
		mut.CaseID = caseID
		mut.Terms = []domain.TermDef{term}
		mut.Rules = []domain.RuleDef{{ID: "shared_rule", MangleClause: head + "(X) :- " + term.Name + "(X).", Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: caseID, OriginSpace: dedupPath, Version: 1}}
		return dedupReq(f, "seed "+caseID, mut, dedupLimit)
	}
	dedupApply(t, f, a, caseSeed("case-B", "b", "danger"))
	dedupApply(t, f, a, caseSeed("case-A", "a", "secret_flag"))
	req := dedupClaimReq(f, "case_control")
	req.Mutation.CaseID = "case-A"
	_, control := dedupApply(t, f, a, req)
	state := dedupState(t, f)
	caseA := dedupEvalOK(t, req, state)
	req = dedupClaimReq(f, "case_switch")
	req.Mutation.CaseID = "case-B"
	caseB := dedupEvalOK(t, req, state)
	keyA := domain.CanonicalFactKey("case_fact_a", []string{"person:case_a"})
	keyB := domain.CanonicalFactKey("case_fact_b", []string{"person:case_b"})
	ruleA, ruleB := state.CaseOverlays["case-A"].Rules["shared_rule"], state.CaseOverlays["case-B"].Rules["shared_rule"]
	if ruleA.ID == "" || ruleA.ID != ruleB.ID || ruleA.MangleClause == ruleB.MangleClause || caseA.Facts[keyA].Status != domain.StatusSupported || caseB.Facts[keyB].Status != domain.StatusSupported {
		t.Fatal("expected colliding raw rule IDs and different supported facts")
	}
	if _, exists := caseB.Facts[keyA]; exists {
		t.Fatal("case A fact is visible in the uncached case B view")
	}
	resp, miss := dedupApply(t, f, a, req)
	if slices.ContainsFunc(resp.Events, func(ev domain.CognitiveEvent) bool { return ev.FactKey == keyA || ev.FactKey == keyB }) {
		t.Fatalf("case switch emitted a spurious transition for retained case evidence: %+v", resp.Events)
	}
	dedupHit(t, control)
	if control.NextSeq != state.NextSeq || control.NextRevID != state.NextRevID || control.CaseID != "case-A" {
		t.Fatalf("case A cache cannot collide with case B pre-state: %+v", control)
	}
	dedupMiss(t, miss)
}

func dedupObservationMutation(f *spaceFixture, id string) domain.WriteMutation {
	return domain.WriteMutation{Observations: []domain.Observation{{ID: id, SpacePath: dedupPath, SourceID: id, SourceKind: domain.SourceDirectRecord, Excerpt: id, Author: f.admin}}}
}

func testDedupSaveFailure(t *testing.T) {
	f := newSpaceFixture(t)
	a := f.actor(dedupPath)
	_, warm := dedupApply(t, f, a, dedupClaimReq(f, "save_seed"))
	before := dedupJSON(t, f.envelope(dedupPath))
	sentinel := errors.New("injected dedup save failure")
	f.harness.StateManager(dedupPath).FailNextSave(sentinel)
	if _, err := a.ApplyMutation(t.Context(), dedupClaimReq(f, "failed_claim")); !errors.Is(err, sentinel) {
		t.Fatalf("ApplyMutation error = %v, want injected Save failure", err)
	}
	dedupEqualJSON(t, "persisted envelope after failed save", before, dedupJSON(t, f.envelope(dedupPath)))
	cleared := dedupCache(t, a)
	_, fresh := dedupApply(t, f, a, dedupClaimReq(f, "after_failed_save"))
	if _, exists := dedupState(t, f).Ledger.Claims["claim:failed_claim:1"]; exists {
		t.Fatal("failed claim leaked after recovery")
	}
	dedupWarm(t, warm)
	if cleared != nil {
		t.Fatalf("failed Save left a committed cache: %+v", cleared)
	}
	dedupMiss(t, fresh)
}

func testDedupFactLimit(t *testing.T) {
	f := newSpaceFixture(t)
	a := f.actor(dedupPath)
	exploding := v2ExplodingMutation(dedupPath, "small_limit", 4, f.admin)
	ruleOnly := domain.WriteMutation{Terms: exploding.Terms, Rules: exploding.Rules}
	exploding.Terms, exploding.Rules = nil, nil
	_, warm := dedupApply(t, f, a, dedupReq(f, "warm with four claims", exploding, 4))
	req := dedupReq(f, "exceed same budget of four", ruleOnly, 4)
	dedupEvalOK(t, req, dedupState(t, f))
	resp, err := a.ApplyMutation(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	dedupCheckReeval(t, f, req, resp)
	if _, err := dedupEval(req, dedupState(t, f)); !errors.Is(err, domain.ErrEvalFactLimitExceeded) {
		t.Fatalf("post-write evaluation did not cross the four-fact budget: %v", err)
	}
	cleared := dedupCache(t, a)
	_, fresh := dedupApply(t, f, a, dedupClaimReq(f, "after_fact_limit"))
	dedupWarm(t, warm)
	if warm.MaxCreatedFacts != 4 || cleared != nil {
		t.Fatalf("fact-limit cache: warm = %+v, after = %+v", warm, cleared)
	}
	dedupMiss(t, fresh)
}

func dedupQueue(t *testing.T, f *spaceFixture, a *space.SpaceActor, req space.ApplyMutationReq) string {
	t.Helper()
	resp, err := a.ApplyMutation(t.Context(), req)
	if err != nil || !resp.Accepted || resp.Result.Outcome != domain.OutcomeQueuedForReview || resp.Result.Pending == nil {
		t.Fatalf("queue: %+v, %v", resp, err)
	}
	state := dedupState(t, f)
	id := resp.Result.Pending.ID
	if !slices.ContainsFunc(state.PendingQueue, func(p domain.PendingRevision) bool { return p.ID == id && p.Status == domain.PendingQueued }) {
		t.Fatalf("pending write %q was not persisted", id)
	}
	if _, exists := state.Ledger.Claims[req.Mutation.Claims[0].ID]; exists {
		t.Fatal("queued claim leaked into the ledger")
	}
	return id
}

func testDedupSiblings(t *testing.T) {
	for _, name := range []string{"review_pending", "rollback_bot", "ingest_observation", "ingest_claim", "queued_for_review"} {
		t.Run(name, func(t *testing.T) {
			f := newSpaceFixture(t)
			a := f.actor(dedupPath)
			var pending string
			var botRev uint64
			bot := spaceAgent("user:alice", "dedup-bot")
			warmReq := dedupClaimReq(f, "sibling_seed")
			switch name {
			case "review_pending":
				req := dedupReq(f, "queue for approval", v2SpaceClaimsMutation(dedupPath, "approved_sib", 1, bot), dedupLimit)
				req.Principal = bot
				pending = dedupQueue(t, f, a, req)
			case "rollback_bot":
				f.cat = mustSetSpaceMode(t, f.cat, f.admin, dedupPath, domain.AgentModeAutopilot)
				warmReq = dedupReq(f, "bot revision", v2SpaceClaimsMutation(dedupPath, "bot_sib", 1, bot), dedupLimit)
				warmReq.Principal = bot
			case "ingest_claim":
				// Commit a distinct observation and mention without a claim, so the
				// ingest step can change the evaluation using a persisted evidence root.
				evidence := v2SpaceClaimsMutation(dedupPath, "ingest_root", 1, f.admin)
				evidence.Claims = nil
				dedupApply(t, f, a, dedupReq(f, "persist ingestion evidence", evidence, dedupLimit))
			case "queued_for_review":
				f.cat = mustGrantSpace(t, f.cat, f.admin, dedupPath, "user:bob", domain.PermRead)
				warmReq.Catalog = f.cat
			}
			warmResp, warm := dedupApply(t, f, a, warmReq)
			if name == "rollback_bot" {
				if !warmResp.Result.Revision.IsBot {
					t.Fatal("fixture must commit a bot revision")
				}
				botRev = warmResp.Result.Revision.RevID
			}
			previous := dedupState(t, f)
			siblingEffect(t, f, a, name, pending, botRev, bot)
			afterSibling := dedupState(t, f)
			siblingCache := dedupCache(t, a)
			followReq := dedupClaimReq(f, "after_"+name)
			_, followCache := dedupApply(t, f, a, followReq)
			fresh := dedupEvalOK(t, followReq, afterSibling)
			dedupWarm(t, warm)
			if warm.NextSeq != previous.NextSeq || warm.NextRevID != previous.NextRevID {
				t.Fatalf("pre-sibling cache keyed to wrong state: %+v", warm)
			}
			if name == "queued_for_review" && siblingCache != nil {
				t.Fatalf("queue left a committed snapshot: %+v", siblingCache)
			}
			if siblingCache == nil {
				dedupMiss(t, followCache)
			} else {
				dedupWarm(t, siblingCache)
				if siblingCache.NextSeq != afterSibling.NextSeq || siblingCache.NextRevID != afterSibling.NextRevID || !reflect.DeepEqual(fresh.Facts, siblingCache.Snapshot.Facts) {
					t.Fatalf("sibling exposed a stale snapshot: %+v", siblingCache)
				}
			}
		})
	}
}

func siblingEffect(t *testing.T, f *spaceFixture, a *space.SpaceActor, name, pending string, botRev uint64, bot protocol.CallerPrincipal) {
	t.Helper()
	switch name {
	case "review_pending":
		resp, err := a.ReviewPending(t.Context(), space.ReviewPendingReq{SpacePath: dedupPath, Catalog: f.cat, AncestorOntologies: f.layers, Reviewer: f.reviewer, PendingID: pending, Approve: true, Comment: "approved"})
		if err != nil || !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted || resp.Result.Revision == nil {
			t.Fatalf("approve: %+v, %v", resp, err)
		}
		state := dedupState(t, f)
		if !slices.ContainsFunc(state.PendingQueue, func(p domain.PendingRevision) bool { return p.ID == pending && p.Status == domain.PendingApproved }) {
			t.Fatal("review did not persist approval")
		}
		if _, ok := state.Ledger.Claims["claim:approved_sib:1"]; !ok {
			t.Fatal("review did not commit the queued claim")
		}
	case "rollback_bot":
		resp, err := a.RollbackBotBatch(t.Context(), space.RollbackBotReq{SpacePath: dedupPath, Catalog: f.cat, AncestorOntologies: f.layers, Admin: f.admin, Req: domain.BotRollbackReq{AgentIdentity: bot.IdentityID, BatchID: bot.BatchID, FromRevID: botRev, ToRevID: botRev, Reason: "retract bot turn"}})
		if err != nil || !resp.Accepted || resp.Result.RollbackRevision == nil || !slices.Equal(resp.Result.RolledBackRevIDs, []uint64{botRev}) || resp.Result.TombstoneCount == 0 {
			t.Fatalf("RollbackBotBatch: %+v, %v", resp, err)
		}
		snap := dedupEvalOK(t, dedupClaimReq(f, "verify_rollback"), dedupState(t, f))
		if key := domain.CanonicalFactKey("flagged", []string{"person:bot_sib1"}); snap.Facts[key].Status == domain.StatusSupported {
			t.Fatal("rolled-back bot fact is still supported")
		}
	case "ingest_observation":
		obs := dedupObservationMutation(f, "obs:ingest_sibling").Observations[0]
		resp, err := a.IngestObservation(t.Context(), space.IngestObservationReq{SpacePath: dedupPath, Catalog: &f.cat, Observation: obs})
		if err != nil || !resp.Accepted || resp.Seq == 0 || dedupState(t, f).Ledger.Observations[obs.ID].Seq != resp.Seq {
			t.Fatalf("observation was not ingested: %+v, %v", resp, err)
		}
	case "ingest_claim":
		claim := v2SpaceClaimsMutation(dedupPath, "ingest_root", 1, f.admin).Claims[0]
		before := dedupState(t, f)
		if _, exists := before.Ledger.Observations[claim.ObsID]; !exists {
			t.Fatal("missing persisted observation")
		}
		if _, exists := before.Ledger.Mentions[claim.ArgMentionIDs[0]]; !exists {
			t.Fatal("missing persisted mention")
		}
		resp, err := a.IngestClaim(t.Context(), space.IngestClaimReq{SpacePath: dedupPath, Catalog: &f.cat, Claim: claim})
		if err != nil || !resp.Accepted || resp.Seq == 0 || dedupState(t, f).Ledger.Claims[claim.ID].Seq != resp.Seq {
			t.Fatalf("claim was not ingested: %+v, %v", resp, err)
		}
	case "queued_for_review":
		reader := spaceUser("user:bob")
		req := dedupReq(f, "reader queues a write", v2SpaceClaimsMutation(dedupPath, "queued_sib", 1, reader), dedupLimit)
		req.Principal = reader
		dedupQueue(t, f, a, req)
	}
}

func testDedupManagerEviction(t *testing.T) {
	for _, name := range []string{"remove", "flush"} {
		t.Run(name, func(t *testing.T) {
			f := newSpaceFixture(t)
			a := f.actor(dedupPath)
			_, warm := dedupApply(t, f, a, dedupClaimReq(f, "eviction_seed"))
			sm := a.GetStateManager()
			if name == "remove" {
				env := f.envelope(dedupPath)
				if err := sm.Remove(t.Context(), actorrt.KeyActorEnvelope); err != nil {
					t.Fatal(err)
				}
				exists, err := sm.Contains(t.Context(), actorrt.KeyActorEnvelope)
				if err != nil || exists {
					t.Fatalf("Remove did not stage a deletion: exists=%t, error=%v", exists, err)
				}
				// Restore identical bytes through the inner store so Flush or a wrapped
				// Set/Save cannot make this an accidental test of a different eviction path.
				f.saveEnvelope(dedupPath, env)
			} else {
				sm.Flush(t.Context())
			}
			cleared := dedupCache(t, a)
			_, fresh := dedupApply(t, f, a, dedupClaimReq(f, "eviction_follow"))
			dedupWarm(t, warm)
			if cleared != nil {
				t.Fatalf("%s left a committed snapshot: %+v", name, cleared)
			}
			dedupMiss(t, fresh)
		})
	}
}

func testDedupColdStart(t *testing.T) {
	f := newSpaceFixture(t)
	original := f.actor(dedupPath)
	_, warm := dedupApply(t, f, original, dedupClaimReq(f, "restart_seed"))
	saved := dedupJSON(t, f.envelope(dedupPath))
	f.harness.SimulateDeactivate(dedupPath)
	active := f.actor(dedupPath)
	if active == original {
		t.Fatal("MemHarness did not activate a new actor")
	}
	dedupEqualJSON(t, "persisted envelope across activation", saved, dedupJSON(t, f.envelope(dedupPath)))
	cold := dedupCache(t, active)
	_, miss := dedupApply(t, f, active, dedupClaimReq(f, "restart_first"))
	_, hit := dedupApply(t, f, active, dedupClaimReq(f, "restart_second"))
	dedupWarm(t, warm)
	if cold != nil {
		t.Fatalf("new activation started with a cache: %+v", cold)
	}
	dedupMiss(t, miss)
	dedupHit(t, hit)
}

func testDedupClone(t *testing.T) {
	makeCache := func() *space.EvalSnapCache {
		fact := func() domain.GroundedFact {
			return domain.GroundedFact{FactKey: "fact", Args: []string{"original"}, SupportingRootObsIDs: []string{"obs:original"}}
		}
		return &space.EvalSnapCache{SpacePath: dedupPath, NextSeq: 2, NextRevID: 2, MaxCreatedFacts: dedupLimit, CaseID: "case-A", AncestorOntologyDigest: "ancestor", LastEvalCount: 1, CacheHit: true, Snapshot: &domain.EvalSnapshot{
			Facts: map[string]domain.GroundedFact{"fact": fact()}, OrderedFacts: []domain.GroundedFact{fact()},
			Mentions:      domain.MentionResolution{CanonicalByMention: map[string]string{"m": "entity"}, ClusterMembers: map[string][]string{"entity": {"m"}}},
			RuleHitCounts: map[string]uint64{"rule": 1}, SafeFactKeys: map[string]bool{"fact": true}, UnsafeRootsByFactKey: map[string][]string{"fact": {"obs:unsafe"}},
		}}
	}
	source := makeCache()
	dom := space.SpaceDomain{EvalSnapCache: source}
	clone := dom.Clone()
	snapshot := source.Snapshot
	snapshot.Facts["fact"].Args[0] = "changed argument"
	snapshot.Facts["fact"].SupportingRootObsIDs[0] = "changed root"
	snapshot.Facts["added"] = domain.GroundedFact{FactKey: "added"}
	snapshot.OrderedFacts[0].Args[0] = "changed ordered argument"
	snapshot.Mentions.CanonicalByMention["m"] = "changed canonical"
	snapshot.Mentions.ClusterMembers["entity"][0] = "changed member"
	snapshot.RuleHitCounts["rule"]++
	snapshot.SafeFactKeys["fact"] = false
	snapshot.UnsafeRootsByFactKey["fact"][0] = "changed unsafe root"
	source.SpacePath, source.NextSeq, source.NextRevID = "/other", 8, 9
	source.CaseID, source.MaxCreatedFacts, source.AncestorOntologyDigest = "case-B", 4, "changed"
	source.LastEvalCount, source.CacheHit = 2, false
	if want := makeCache(); !reflect.DeepEqual(clone.EvalSnapCache, want) {
		t.Fatalf("cloned cache = %+v, want snapshot and metadata %+v", clone.EvalSnapCache, want)
	}
}

func testDedupWire(t *testing.T) {
	t.Run("apply_response", func(t *testing.T) {
		f := newSpaceFixture(t)
		req := dedupClaimReq(f, "wire")
		req.Summary = "wire parity"
		resp, _ := dedupApply(t, f, f.actor(dedupPath), req)
		raw := dedupJSON(t, resp)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if len(fields) != 3 || fields["accepted"] == nil || fields["result"] == nil || fields["events"] == nil {
			t.Fatalf("expected exactly accepted, result, events: %s", raw)
		}
		// Captured from the actor before dedup; includes the nested revision,
		// ontology, principals, and ordered events.
		const legacy = `{
    "accepted":true,
    "result":{"outcome":"COMMITTED","revision":{"rev_id":1,"space_path":"/ops","author":{"kind":"USER","identity_id":"user:admin"},"is_bot":false,"summary":"wire parity",
    "effective_ontology":{"terms":{
      "danger":{"name":"danger","kind":"PREDICATE","roles":[{"name":"who","entity_kind":"person"}],"lifecycle":"ACTIVE","origin_space":"/","version":1},
      "flagged":{"name":"flagged","kind":"PREDICATE","roles":[{"name":"who","entity_kind":"person"}],"lifecycle":"ACTIVE","origin_space":"/","version":1},
      "person":{"name":"person","kind":"ENTITY_KIND","lifecycle":"ACTIVE","origin_space":"/","version":1},
      "public_flag":{"name":"public_flag","kind":"PREDICATE","roles":[{"name":"who","entity_kind":"person"}],"public_baseline":true,"lifecycle":"ACTIVE","origin_space":"/","version":1},
      "secret_flag":{"name":"secret_flag","kind":"PREDICATE","roles":[{"name":"who","entity_kind":"person"}],"lifecycle":"ACTIVE","origin_space":"/","version":1}
    }},"committed_at_seq":1,"added_obs_ids":["obs:wire:1"],"added_claim_ids":["claim:wire:1"]},
    "flagged_receipt_ids":null,"reopened_inquiries":null,"superseded_inquiries":null},
    "events":[
      {"type":"erya.revision.committed","space_path":"/ops","rev_id":1,"root_obs_ids":null,"actor":{"kind":"USER","identity_id":"user:admin"},"summary":"wire parity"},
      {"type":"erya.belief.changed","space_path":"/ops","fact_key":"flagged(\"person:wire1\")","before_status":"UNKNOWN","after_status":"SUPPORTED","root_obs_ids":["obs:wire:1"],"actor":{"kind":"USER","identity_id":"user:admin"},"summary":"flagged(\"person:wire1\"): UNKNOWN -\u003e SUPPORTED"}
    ]}`
		var want bytes.Buffer
		if err := json.Compact(&want, []byte(legacy)); err != nil {
			t.Fatal(err)
		}
		dedupEqualJSON(t, "legacy apply response", want.Bytes(), raw)
	})
	t.Run("save_atomic", func(t *testing.T) {
		f := newSpaceFixture(t)
		a := f.actor(dedupPath)
		dedupApply(t, f, a, dedupClaimReq(f, "wire_envelope"))
		rt := actorrt.NewRuntime(actorrt.Config[space.SpaceCtrl, space.SpaceDomain]{})
		saveBytes := func(env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]) json.RawMessage {
			t.Helper()
			if err := rt.SaveAtomic(t.Context(), a.GetStateManager(), a.ID(), "wire regression", env); err != nil {
				t.Fatal(err)
			}
			var raw json.RawMessage
			if err := f.harness.StateManager(dedupPath).Get(t.Context(), actorrt.KeyActorEnvelope, &raw); err != nil {
				t.Fatal(err)
			}
			return raw
		}
		env := f.envelope(dedupPath)
		baseline := saveBytes(env)
		const sentinel = "stage086-transient-fact-sentinel"
		env.Domain.EvalSnapCache = &space.EvalSnapCache{SpacePath: a.ID(), NextSeq: env.Domain.State.NextSeq, NextRevID: env.Domain.State.NextRevID, MaxCreatedFacts: dedupLimit, Snapshot: &domain.EvalSnapshot{Facts: map[string]domain.GroundedFact{sentinel: {FactKey: sentinel}}}, LastEvalCount: 1, CacheHit: true}
		if !bytes.Contains(dedupJSON(t, env.Domain.EvalSnapCache.Snapshot), []byte(sentinel)) {
			t.Fatal("fixture sentinel must be serializable")
		}
		populated := saveBytes(env)
		dedupEqualJSON(t, "persisted envelope with populated cache", baseline, populated)
		lower := bytes.ToLower(populated)
		for _, forbidden := range []string{sentinel, `"evalsnapcache"`, `"eval_snap_cache"`, `"evalsnapshot"`, `"eval_snapshot"`, `"last_eval_count"`, `"cache_hit"`} {
			if bytes.Contains(lower, []byte(forbidden)) {
				t.Fatalf("transient marker %q leaked into actor envelope JSON", forbidden)
			}
		}
	})
}

func TestSpaceEvalDedup_Adversarial(t *testing.T) {
	// Probe 1: sibling entrypoints and teardown -> siblings, manager_eviction.
	// Probe 2: key-space and quota collisions -> case_key, ancestor_key, budget_key.
	// Probe 3: independent oracles and lifecycle survival -> cold_start, clone, footprint.
	// Probe 4: failed-write purity -> save_failure and fact_limit.
	// Probe 5: production assembly and serialization -> consecutive, wire.
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"siblings", testDedupSiblings}, {"ingest_rejection", testDedupIngestRejection},
		{"manager_eviction", testDedupManagerEviction},
		{"case_key", testDedupCaseKey}, {"ancestor_key", testDedupAncestorKey}, {"budget_key", testDedupBudgetKey},
		{"cold_start", testDedupColdStart}, {"clone", testDedupClone}, {"footprint", testDedupFootprint},
		{"save_failure", testDedupSaveFailure}, {"fact_limit", testDedupFactLimit},
		{"consecutive", testDedupConsecutive}, {"wire", testDedupWire},
	} {
		t.Run(tc.name, tc.run)
	}
}
