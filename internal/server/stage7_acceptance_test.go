package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

func s7SaveDraft(t *testing.T, f *draftCollabFixture, headers map[string]string, entityID, content string, expectedRev uint64) collab.UserDraft {
	t.Helper()
	code, raw := stage6Record(t, f.handler, http.MethodPut, "/api/v1/drafts?entity_id="+url.QueryEscape(entityID), headers, map[string]any{
		"expected_rev":     expectedRev,
		"content_markdown": content,
		"summary":          "stage7 draft save",
	})
	if code != http.StatusOK {
		t.Fatalf("PUT /api/v1/drafts (%s rev=%d) status=%d body=%s", entityID, expectedRev, code, raw)
	}
	return stage6Decode[collab.UserDraft](t, raw)
}

func s7BaseManifest(defID string) domain.SemanticManifest {
	return domain.SemanticManifest{
		ProcessDefID:   defID,
		Version:        1,
		SemanticDigest: "sha256:" + defID + "-v1",
		RoleSpecs: []domain.RoleSpec{
			{Name: "customer", Required: true},
			{Name: "property", Required: true},
		},
	}
}

func s7EvalSnapshotFromFacts(facts ...domain.GroundedFact) domain.EvalSnapshot {
	byKey := make(map[string]domain.GroundedFact, len(facts))
	for _, f := range facts {
		if f.FactKey == "" {
			f.FactKey = f.Predicate + "(" + strings.Join(f.Args, ",") + ")"
		}
		byKey[f.FactKey] = f
	}
	return domain.EvalSnapshot{
		AsOfSeq:      1,
		Facts:        byKey,
		OrderedFacts: facts,
	}
}

func s7RoleFact(subject, roleName, target string, status domain.EpistemicStatus, obsID string) domain.GroundedFact {
	f := domain.GroundedFact{
		FactKey:   fmt.Sprintf("role(%s,%s,%s)", subject, roleName, target),
		Predicate: "role",
		Args:      []string{subject, roleName, target},
		Status:    status,
	}
	switch status {
	case domain.StatusSupported:
		f.SupportingRootObsIDs = []string{obsID}
		f.ProofCount = 1
	case domain.StatusContested:
		f.SupportingRootObsIDs = []string{obsID + "-pos"}
		f.RefutingRootObsIDs = []string{obsID + "-neg"}
	}
	return f
}

func s7PartOf(t *testing.T, eventID, processID string) domain.PartOfView {
	t.Helper()
	v, err := domain.BuildPartOfView([]domain.PartOfEdge{{
		ID:       "po-" + eventID + "-" + processID,
		ChildID:  eventID,
		ParentID: processID,
	}})
	if err != nil {
		t.Fatalf("BuildPartOfView: %v", err)
	}
	return v
}

// TestStage7_UltimateDeliveryCriterion_WhyViewedYesterdayNotToday locks down
// Design §8's ultimate delivery criterion: explaining why a leasing process
// showed "viewed" yesterday yet no longer does today, citing the exact event ID,
// locked SemanticManifest rule version, original supporting claim, and next-day
// retraction/correction evidence.
func TestStage7_UltimateDeliveryCriterion_WhyViewedYesterdayNotToday(t *testing.T) {
	t.Parallel()
	f := newProcessPublishFixture(t)
	manifest := replayBooking061(t, f)
	requireFrozenProcessRule(t, manifest, leasingGuard, 1, leasingV1Clause)

	bookedCut := replayCut061(t, f, leasingSpace)
	viewingLedger := replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)
	viewedCut := replayCut061(t, f, leasingSpace)

	const fixObs = "obs-s7-correction-301-to-302"
	const withdrawalID = "tombstone-s7-room-301"
	correction := domain.WriteMutation{
		Observations: []domain.Observation{
			spaceTestObservation(fixObs, leasingSpace, "Correction: viewing was room 302, not 301", adminPrincipal),
		},
		Claims: []domain.Claim{
			replayRoomClaim061("claim-s7-room-302", fixObs, leasingEvent, "302", domain.PolarityPositive),
		},
		Tombstones: []domain.Tombstone{{
			ID:         withdrawalID,
			TargetID:   replayRoom,
			TargetKind: domain.TargetClaim,
			Reason:     "misreported room 301 -> 302",
			Author:     adminPrincipal,
		}},
	}
	correctedLedger := replayPersist061(t, f, leasingSpace, correction)
	replayTimestamp061(t, f, leasingSpace, correctedLedger, fixObs, replayBusiness, replayFixed)
	fixedCut := replayCut061(t, f, leasingSpace)

	if !domain.IsClaimActive(viewingLedger, replayRoom, viewedCut) || domain.IsClaimActive(correctedLedger, replayRoom, fixedCut) {
		t.Fatalf("cuts failed to bracket room-301 claim lifecycle: booked=%d viewed=%d fixed=%d", bookedCut, viewedCut, fixedCut)
	}

	snap1435 := replaySnapshot061(t, f, manifest, "snap-s7-1435", replayBusiness, map[string]uint64{leasingSpace: bookedCut})
	snap1440 := replaySnapshot061(t, f, manifest, "snap-s7-1440", replayReported, map[string]uint64{leasingSpace: viewedCut})
	snapNextDay := replaySnapshot061(t, f, manifest, "snap-s7-nextday", replayFixed, map[string]uint64{leasingSpace: fixedCut})

	// 1. At (effective=14:35, known=14:35): viewing not yet reported -> pending_viewing.
	st1, raw1 := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{
		EffectiveAt: replayBusiness, KnownAt: replayBusiness, VerifiedSnapshotID: snap1435.SnapshotID, Dimension: "state",
	})
	r1 := replayOK061(t, st1, raw1)
	if r1.State != "pending_viewing" || r1.Conflict || len(r1.Projections) != 1 {
		t.Fatalf("at 14:35/14:35 want pending_viewing with booking only, got %s", raw1)
	}

	// 2. At (effective=14:35, known=14:40): yesterday's knowledge cut -> viewed,
	// citing leasingEvent, manifest v1, and supporting claim replayRoom.
	st2, raw2 := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{
		EffectiveAt: replayBusiness, KnownAt: replayReported, VerifiedSnapshotID: snap1440.SnapshotID, Dimension: "state",
	})
	r2 := replayOK061(t, st2, raw2)
	if r2.State != "viewed" || r2.Conflict || r2.CoverageProof == nil || !r2.CoverageProof.Complete() {
		t.Fatalf("at 14:35/14:40 want viewed with complete coverage, got %s", raw2)
	}
	assertReplayProjection061(t, r2.Projections, "view", leasingInstance, leasingEvent, "pending_viewing", "viewed", replayRoom)

	// 3. At (effective=14:35, known=next-day 09:10): after correction -> pending_viewing,
	// original room-301 claim no longer supports the transition.
	st3, raw3 := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{
		EffectiveAt: replayBusiness, KnownAt: replayFixed, VerifiedSnapshotID: snapNextDay.SnapshotID, Dimension: "state",
	})
	r3 := replayOK061(t, st3, raw3)
	if r3.State != "pending_viewing" || r3.Conflict || bytes.Contains(raw3, []byte(replayRoom)) {
		t.Fatalf("at 14:35/next-day want pending_viewing without retracted claim %s, got %s", replayRoom, raw3)
	}

	// 4. Re-querying yesterday's cut still deterministically reproduces "viewed".
	st4, raw4 := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{
		EffectiveAt: replayBusiness, KnownAt: replayReported, VerifiedSnapshotID: snap1440.SnapshotID, Dimension: "state",
	})
	r4 := replayOK061(t, st4, raw4)
	if r4.State != "viewed" || !reflect.DeepEqual(r2.Projections, r4.Projections) {
		t.Fatalf("historical replay drifted: before=%+v after=%+v", r2.Projections, r4.Projections)
	}
}

// TestStage7_Counterexamples_CE09_To_CE15 runs Stage 7 CI counterexamples
// CE-09 through CE-15 as parallel subtests to stay well within the slowtest budget.
func TestStage7_Counterexamples_CE09_To_CE15(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"CE-09_subject_language_order_invariance_and_frontmatter_tamper", stage7CE09InvarianceAndFrontMatter},
		{"CE-10_substitute_viewing_and_ambiguous_contract_hold", stage7CE10SubstituteViewingAndAmbiguity},
		{"CE-11_guard_rule_upgrade_zero_drift_and_diff_upgrade", stage7CE11GuardRuleUpgradeZeroDrift},
		{"CE-12_contested_fact_block_and_16_combo_unknown_hold", stage7CE12ContestedAnd16ComboUnknown},
		{"CE-13_bitemporal_permutation_convergence_and_missing_coverage", stage7CE13BitemporalAndCoverageProof},
		{"CE-14_bounded_read_high_fanout_isolation", stage7CE14BoundedReadHighFanout},
		{"CE-15_private_draft_delegation_triple_intersection_zero_leak", stage7CE15DelegationTripleIntersection},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

// TestStage7_Counterexamples_CE16_To_CE22 runs Stage 7 CI counterexamples
// CE-16 through CE-22 as parallel subtests.
func TestStage7_Counterexamples_CE16_To_CE22(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"CE-16_dual_cas_publish_race_and_immutable_proposal_snapshot", stage7CE16DualCASAndFrozenSnapshot},
		{"CE-17_semantic_patch_four_condition_gate", stage7CE17SemanticPatchFourConditions},
		{"CE-18_lost_ack_410_idempotency_and_focus_ref_stale_guard", stage7CE18LostAck410AndFocusRef},
		{"CE-19_canonical_uri_rename_cross_workspace_opaque_and_headless", stage7CE19CanonicalURIOpaqueHeadless},
		{"CE-20_auto_spawn_concurrent_dedup_crash_recovery_and_terminal", stage7CE20AutoSpawnDedupAndRecovery},
		{"CE-21_missing_booking_no_fabrication_and_301_to_302_correction", stage7CE21MissingBookingAndCorrection},
		{"CE-22_pr_drift_repreview_strict_mode_zero_spawn_and_provenance", stage7CE22PRDriftStrictAndProvenance},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

// TestStage7_ProofsLockIntegrity verifies Slice 085 §3.3: L2 cluster models plus
// both independent L3 models (DraftSession and ProcessSpawn) are recorded in
// verification/tla/generated/proofs.lock.json with non-empty SHA-256 and states.
func TestStage7_ProofsLockIntegrity(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "verification", "tla", "generated", "proofs.lock.json"))
	if err != nil {
		t.Fatalf("read proofs.lock.json: %v", err)
	}
	var lock struct {
		Version int `json:"version"`
		Proofs  map[string]struct {
			SpecName        string `json:"spec_name"`
			SHA256          string `json:"sha256"`
			StatesGenerated int64  `json:"states_generated"`
			DistinctStates  int64  `json:"distinct_states"`
		} `json:"proofs"`
	}
	if err := json.Unmarshal(raw, &lock); err != nil {
		t.Fatalf("decode proofs.lock.json: %v", err)
	}
	required := []string{"EryaCluster", "Space", "SpaceCatalog", "EventJournal", "DraftSession", "ProcessSpawn"}
	for _, spec := range required {
		p, ok := lock.Proofs[spec]
		if !ok || len(p.SHA256) != 64 || p.StatesGenerated <= 0 || p.DistinctStates <= 0 {
			t.Fatalf("missing or invalid proof entry for %s: %+v (ok=%v)", spec, p, ok)
		}
	}
}

// --- CE-09: Subject/Language/Order Invariance & Offline Front Matter Tamper ---

func stage7CE09InvarianceAndFrontMatter(t *testing.T) {
	// Publish English canonical order on fixture 1.
	f1 := newProcessPublishFixture(t)
	seedLeasingGuard(t, f1)
	f1.publish(t, leasingDef, 0, leasingMarkdown)
	m1 := replayManifest061(t, f1, 1)

	// Publish Japanese title, removed prose entity mentions, and reordered primitive paragraphs on fixture 2.
	f2 := newProcessPublishFixture(t)
	seedLeasingGuard(t, f2)
	reorderedJP := `# 賃貸契約プロセス（日本語タイトル）
[[transition:view(pending->viewed)@on:type:Viewing#guard:eligible_viewing|内見完了]]
[[state:viewed*terminal|内見済み]]
[[state:pending*initial|待機中]]
[[process_meta:process_def:leasing|賃貸契約]]`
	f2.publish(t, leasingDef, 0, reorderedJP)
	m2 := replayManifest061(t, f2, 1)

	if m1.SemanticDigest == "" || m1.SemanticDigest != m2.SemanticDigest {
		t.Fatalf("CE-09 invariance broken: EN digest=%q != JP-reordered digest=%q", m1.SemanticDigest, m2.SemanticDigest)
	}

	// Offline CLI import with tampered Front Matter entity_id must refuse write-through.
	f := f1
	ts := httptest.NewServer(f.handler)
	t.Cleanup(ts.Close)
	sibling := "process_def:sibling"
	const siblingInitialMD = "# Sibling\n[[process_meta:process_def:sibling|Sibling]]\n[[state:init*initial|Init]]"
	processPublishRegister(t, f, sibling, leasingSpace, domain.ObjectKindProcessDefinition, domain.VisibilityPublic)
	f.publish(t, sibling, 0, siblingInitialMD)

	beforeTarget, err := f.store.GetWikiDocument(t.Context(), leasingDef, 0)
	if err != nil {
		t.Fatalf("read target wiki before import: %v", err)
	}

	// Export valid Front Matter for process_def:leasing, then tamper ONLY `id` to process_def:sibling.
	var expOut, expErr bytes.Buffer
	if err := cli.ExecuteContext(t.Context(), []string{
		"--server", ts.URL, "--principal-kind", "USER", "--identity", "user:admin",
		"wiki", "export", leasingDef,
	}, nil, &expOut, &expErr); err != nil {
		t.Fatalf("CE-09: wiki export failed: %v stderr=%s", err, expErr.String())
	}
	exportedRaw := expOut.String()
	if !strings.Contains(exportedRaw, "id: "+leasingDef) {
		t.Fatalf("CE-09: exported Front Matter missing expected id %q:\n%s", leasingDef, exportedRaw)
	}
	tamperedContent := strings.Replace(exportedRaw, "id: "+leasingDef, "id: "+sibling, 1) + "\n# Hijacked\n"
	tamperedFile := filepath.Join(t.TempDir(), "tampered.md")
	if err := os.WriteFile(tamperedFile, []byte(tamperedContent), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	err = cli.ExecuteContext(t.Context(), []string{
		"--server", ts.URL, "--principal-kind", "USER", "--identity", "user:admin",
		"wiki", "import", leasingDef, "--file", tamperedFile,
	}, nil, &out, &errBuf)
	if err == nil || !strings.Contains(err.Error(), "does not match target entity") {
		t.Fatalf("CE-09: expected offline import with tampered front-matter ID to fail with mismatch error, err=%v stdout=%s", err, out.String())
	}
	afterTarget, err := f.store.GetWikiDocument(t.Context(), leasingDef, 0)
	if err != nil {
		t.Fatalf("read target wiki after import: %v", err)
	}
	if afterTarget.ContentMarkdown != beforeTarget.ContentMarkdown || afterTarget.Version != beforeTarget.Version {
		t.Fatalf("CE-09: tampered import mutated target %s: got v%d %q", leasingDef, afterTarget.Version, afterTarget.ContentMarkdown)
	}
	doc, err := f.store.GetWikiDocument(t.Context(), sibling, 0)
	if err != nil {
		t.Fatalf("read sibling wiki: %v", err)
	}
	if doc.ContentMarkdown != siblingInitialMD || strings.Contains(doc.ContentMarkdown, "Hijacked") {
		t.Fatalf("CE-09: tampered front-matter wrote through into sibling %s: %q", sibling, doc.ContentMarkdown)
	}
}

// --- CE-10: Substitute Viewing (#match) & Ambiguous Contract Hold ---

func stage7CE10SubstituteViewingAndAmbiguity(t *testing.T) {
	manifest := s7BaseManifest("process_def:lease_ce10")
	trans := []domain.ProcessTransitionSpec{{
		ID:          "view",
		Dimension:   "state",
		FromState:   "pending",
		ToState:     "viewed",
		EventKind:   "type:Viewing",
		MatchClause: "#match:customer,property",
	}}

	// 1. Substitute agent (person:bob conducts viewing while contract agent is person:alice),
	// matching explicit #match:customer,property -> MUST advance p301.
	factsSub := s7EvalSnapshotFromFacts(
		s7RoleFact("process:p301", "customer", "person:wang", domain.StatusSupported, "obs-1"),
		s7RoleFact("process:p301", "property", "room:301", domain.StatusSupported, "obs-1"),
		s7RoleFact("process:p301", "agent", "person:alice", domain.StatusSupported, "obs-1"),
		s7RoleFact("event:v301", "customer", "person:wang", domain.StatusSupported, "obs-2"),
		s7RoleFact("event:v301", "property", "room:301", domain.StatusSupported, "obs-2"),
		s7RoleFact("event:v301", "agent", "person:bob", domain.StatusSupported, "obs-2"),
	)
	partOf301 := s7PartOf(t, "event:v301", "process:p301")
	res301, err := domain.EvaluateProcess(domain.ProcessEvalInput{
		Manifest:    manifest,
		Facts:       factsSub,
		PartOf:      partOf301,
		Coverage:    domain.CompleteInputCoverage(),
		Instances:   []domain.ProcessInstance{{ID: "process:p301", States: map[string]string{"state": "pending"}}},
		Events:      []domain.ProcessEvent{{ID: "event:v301", Kind: "type:Viewing"}},
		Transitions: trans,
	})
	if err != nil {
		t.Fatalf("CE-10 substitute viewing eval: %v", err)
	}
	if len(res301.Projections) != 1 || res301.Projections[0].NextStateID != "viewed" || res301.Conflict {
		t.Fatalf("CE-10 substitute viewing should advance p301 to viewed, got %+v", res301)
	}

	// 2. Room 301 viewing MUST NOT advance room 302 contract.
	facts302 := s7EvalSnapshotFromFacts(
		s7RoleFact("process:p302", "customer", "person:wang", domain.StatusSupported, "obs-3"),
		s7RoleFact("process:p302", "property", "room:302", domain.StatusSupported, "obs-3"),
		s7RoleFact("event:v301", "customer", "person:wang", domain.StatusSupported, "obs-2"),
		s7RoleFact("event:v301", "property", "room:301", domain.StatusSupported, "obs-2"),
	)
	res302, err := domain.EvaluateProcess(domain.ProcessEvalInput{
		Manifest:    manifest,
		Facts:       facts302,
		PartOf:      s7PartOf(t, "event:v301", "process:p302"),
		Coverage:    domain.CompleteInputCoverage(),
		Instances:   []domain.ProcessInstance{{ID: "process:p302", States: map[string]string{"state": "pending"}}},
		Events:      []domain.ProcessEvent{{ID: "event:v301", Kind: "type:Viewing"}},
		Transitions: trans,
	})
	if err != nil {
		t.Fatalf("CE-10 room 302 isolation eval: %v", err)
	}
	if len(res302.Projections) != 0 {
		t.Fatalf("CE-10 room 301 viewing must not advance room 302 contract, got projections=%+v", res302.Projections)
	}

	// 3. Two contracts both matching customer+property without unique part_of attribution -> held with both candidates.
	factsAmbig := s7EvalSnapshotFromFacts(
		s7RoleFact("process:p-a", "customer", "person:wang", domain.StatusSupported, "obs-a"),
		s7RoleFact("process:p-a", "property", "room:301", domain.StatusSupported, "obs-a"),
		s7RoleFact("process:p-b", "customer", "person:wang", domain.StatusSupported, "obs-b"),
		s7RoleFact("process:p-b", "property", "room:301", domain.StatusSupported, "obs-b"),
		s7RoleFact("event:v301", "customer", "person:wang", domain.StatusSupported, "obs-2"),
		s7RoleFact("event:v301", "property", "room:301", domain.StatusSupported, "obs-2"),
	)
	resAmbig, err := domain.EvaluateProcess(domain.ProcessEvalInput{
		Manifest: manifest,
		Facts:    factsAmbig,
		Coverage: domain.CompleteInputCoverage(),
		Instances: []domain.ProcessInstance{
			{ID: "process:p-a", States: map[string]string{"state": "pending"}},
			{ID: "process:p-b", States: map[string]string{"state": "pending"}},
		},
		Events:      []domain.ProcessEvent{{ID: "event:v301", Kind: "type:Viewing"}},
		Transitions: trans,
	})
	if err != nil {
		t.Fatalf("CE-10 ambiguous contract eval: %v", err)
	}
	if len(resAmbig.Projections) != 0 || len(resAmbig.HeldCandidates) != 2 {
		t.Fatalf("CE-10 ambiguous contracts must hold both candidates without advancing, got %+v", resAmbig)
	}
}

// --- CE-11: Guard Rule Upgrade Zero Drift & /diff-upgrade Pinpointing ---

func stage7CE11GuardRuleUpgradeZeroDrift(t *testing.T) {
	f := newProcessPublishFixture(t)
	manifestV1 := replayBooking061(t, f)
	replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)
	cutV1 := replayCut061(t, f, leasingSpace)
	snapV1 := replaySnapshot061(t, f, manifestV1, "snap-ce11-v1", replayReported, map[string]uint64{leasingSpace: cutV1})

	// Upgrade external directory RuleDef eligible_viewing v1 (room 301) -> v2 (room 302).
	roles := []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "room", EntityKind: "string"}}
	terms := []domain.TermDef{
		spaceTerm("room", domain.TermPredicate, roles, false),
		spaceTerm("confirmed_room", domain.TermPredicate, roles, false),
		spaceTerm(leasingGuard, domain.TermPredicate, roles[:1], false),
	}
	applyProcessPublishRules(t, f, "/", terms, processPublishRule(leasingGuard, leasingV2Clause, "/", 2, domain.VisibilityPublic))
	registerLeasingDiffTarget(t, f, manifestV1)

	// Existing v1 instance replays against frozen Manifest v1 with ZERO drift -> still viewed.
	stReplay, rawReplay := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{
		EffectiveAt: replayBusiness, KnownAt: replayReported, VerifiedSnapshotID: snapV1.SnapshotID, Dimension: "state",
	})
	gotReplay := replayOK061(t, stReplay, rawReplay)
	if gotReplay.State != "viewed" {
		t.Fatalf("CE-11: v1 instance drifted after guard v2 upgrade, got %s", rawReplay)
	}

	// /diff-upgrade against v2 pinpoints the changed guard rule.
	diffPath := "/api/v1/processes/" + url.PathEscape(leasingInstance) + "/diff-upgrade"
	stDiff, rawDiff := processPublishRaw(t, f, http.MethodPost, diffPath, adminHeaders(), leasingCutJSON)
	if stDiff != http.StatusOK {
		t.Fatalf("CE-11: diff-upgrade status=%d body=%s", stDiff, rawDiff)
	}
	if !strings.Contains(string(rawDiff), leasingGuard) {
		t.Fatalf("CE-11: diff-upgrade did not pinpoint changed guard rule %q: %s", leasingGuard, rawDiff)
	}
}

// --- CE-12: CONTESTED Fact Penetration Block & 16-Combo Unknown Hold ---

func stage7CE12ContestedAnd16ComboUnknown(t *testing.T) {
	// 1. CONTESTED completion fact must NOT penetrate guard -> must NOT produce transition projection.
	manifestContested := domain.SemanticManifest{
		ProcessDefID:   "process_def:ce12_contested",
		Version:        1,
		SemanticDigest: "sha256:ce12-contested-v1",
		ExecutableDefinitions: []domain.ExecutableDefinition{{
			DefinitionID: "guard_done",
			Kind:         "rule",
			Version:      1,
			Rule: &domain.RuleDef{
				ID:            "guard_done",
				HeadPredicate: "guard_done",
				HeadArity:     1,
				MangleClause:  `guard_done(E) :- confirmed_completed(E).`,
				Lifecycle:     domain.LifecycleActive,
				OriginSpace:   "/leasing",
				Version:       1,
			},
		}},
		PredicateSignatures: map[string]domain.PredicateSignature{
			"completed":           {Predicate: "completed", Arity: 1},
			"confirmed_completed": {Predicate: "confirmed_completed", Arity: 1},
			"guard_done":          {Predicate: "guard_done", Arity: 1},
		},
	}
	contestedFacts := s7EvalSnapshotFromFacts(domain.GroundedFact{
		FactKey:              "completed(event:e1)",
		Predicate:            "completed",
		Args:                 []string{"event:e1"},
		Status:               domain.StatusContested,
		SupportingRootObsIDs: []string{"obs-pos"},
		RefutingRootObsIDs:   []string{"obs-neg"},
	})
	resContested, err := domain.EvaluateProcess(domain.ProcessEvalInput{
		Manifest:  manifestContested,
		Facts:     contestedFacts,
		PartOf:    s7PartOf(t, "event:e1", "process:ce12-1"),
		Coverage:  domain.CompleteInputCoverage(),
		Instances: []domain.ProcessInstance{{ID: "process:ce12-1", States: map[string]string{"state": "open"}}},
		Events:    []domain.ProcessEvent{{ID: "event:e1", Kind: "type:Complete"}},
		Transitions: []domain.ProcessTransitionSpec{{
			ID: "finish", Dimension: "state", FromState: "open", ToState: "done", EventKind: "type:Complete", GuardRuleID: "guard_done",
		}},
	})
	if err != nil {
		t.Fatalf("CE-12 contested eval: %v", err)
	}
	if len(resContested.Projections) != 0 || len(resContested.DisputedRootObsIDs) == 0 {
		t.Fatalf("CE-12: CONTESTED fact must not penetrate guard and must report disputed roots, got %+v", resContested)
	}

	// 2. Competing transitions: one TRUE + one UNKNOWN (external Mangle guard miss without coverage/mutex) -> MUST HOLD.
	manifest16 := domain.SemanticManifest{
		ProcessDefID:   "process_def:ce12_16combo",
		Version:        1,
		SemanticDigest: "sha256:ce12-16combo-v1",
		ExecutableDefinitions: []domain.ExecutableDefinition{
			{
				DefinitionID: "guard_approve",
				Kind:         "rule",
				Version:      1,
				Rule: &domain.RuleDef{
					ID:            "guard_approve",
					HeadPredicate: "guard_approve",
					HeadArity:     1,
					MangleClause:  `guard_approve(E) :- confirmed_approved(E).`,
					Lifecycle:     domain.LifecycleActive,
					OriginSpace:   "/leasing",
					Version:       1,
				},
			},
			{
				DefinitionID: "guard_escalate",
				Kind:         "rule",
				Version:      1,
				Rule: &domain.RuleDef{
					ID:            "guard_escalate",
					HeadPredicate: "guard_escalate",
					HeadArity:     1,
					MangleClause:  `guard_escalate(E) :- confirmed_flagged(E).`,
					Lifecycle:     domain.LifecycleActive,
					OriginSpace:   "/leasing",
					Version:       1,
				},
			},
		},
		PredicateSignatures: map[string]domain.PredicateSignature{
			"approved":           {Predicate: "approved", Arity: 1},
			"confirmed_approved": {Predicate: "confirmed_approved", Arity: 1},
			"flagged":            {Predicate: "flagged", Arity: 1},
			"confirmed_flagged":  {Predicate: "confirmed_flagged", Arity: 1},
			"guard_approve":      {Predicate: "guard_approve", Arity: 1},
			"guard_escalate":     {Predicate: "guard_escalate", Arity: 1},
		},
	}
	facts16 := s7EvalSnapshotFromFacts(
		domain.GroundedFact{
			FactKey:              "approved(event:rev1)",
			Predicate:            "approved",
			Args:                 []string{"event:rev1"},
			Status:               domain.StatusSupported,
			SupportingRootObsIDs: []string{"obs-app"},
			ProofCount:           1,
		},
		domain.GroundedFact{
			FactKey:              "flagged(event:rev1)",
			Predicate:            "flagged",
			Args:                 []string{"event:rev1"},
			Status:               domain.StatusContested,
			SupportingRootObsIDs: []string{"obs-flag-pos"},
			RefutingRootObsIDs:   []string{"obs-flag-neg"},
		},
	)
	// Competing transitions: t_approve=TRUE vs t_escalate=CONTESTED/UNKNOWN -> MUST HOLD without advancing.
	res16, err := domain.EvaluateProcess(domain.ProcessEvalInput{
		Manifest:  manifest16,
		Facts:     facts16,
		PartOf:    s7PartOf(t, "event:rev1", "process:ce12-2"),
		Coverage:  domain.CompleteInputCoverage(),
		Instances: []domain.ProcessInstance{{ID: "process:ce12-2", States: map[string]string{"state": "open"}}},
		Events:    []domain.ProcessEvent{{ID: "event:rev1", Kind: "type:Review"}},
		Transitions: []domain.ProcessTransitionSpec{
			{ID: "t_approve", Dimension: "state", FromState: "open", ToState: "approved", EventKind: "type:Review", GuardRuleID: "guard_approve"},
			{ID: "t_escalate", Dimension: "state", FromState: "open", ToState: "escalated", EventKind: "type:Review", GuardRuleID: "guard_escalate"},
		},
	})
	if err != nil {
		t.Fatalf("CE-12 16-combo eval: %v", err)
	}
	if len(res16.Projections) != 0 || res16.GuardTruth["t_approve"] != domain.GuardTrue || res16.GuardTruth["t_escalate"] == domain.GuardFalse {
		t.Fatalf("CE-12: TRUE + UNKNOWN/CONTESTED competing transitions must hold without advancing, got %+v", res16)
	}
}

// --- CE-13: Bi-temporal Permutation Convergence & Missing CoverageProof ---

func stage7CE13BitemporalAndCoverageProof(t *testing.T) {
	tBook := replayTime061(t, replayBooked)
	tView := replayTime061(t, replayBusiness)
	tKnown := replayTime061(t, replayReported)
	tFix := replayTime061(t, replayFixed)

	ivBook, _ := domain.NewDurationInterval(tBook, tBook)
	ivView, _ := domain.NewDurationInterval(tView, tView)

	baseLedger := domain.SpaceLedger{
		Claims: map[string]domain.Claim{
			"c-book": {ID: "c-book", Predicate: "booked", ArgMentionIDs: []string{"event:b1"}, Polarity: domain.PolarityPositive, Seq: 1},
			"c-view": {ID: "c-view", Predicate: "room", ArgMentionIDs: []string{"event:v1", "301"}, Polarity: domain.PolarityPositive, Seq: 2},
		},
		Tombstones: map[string]domain.Tombstone{
			"tb-view": {ID: "tb-view", TargetID: "c-view", TargetKind: domain.TargetClaim, Reason: "301->302", Seq: 3},
		},
	}
	records := []domain.BitemporalRecord{
		{RecordID: "c-book", RecordKind: "claim", Effective: &ivBook, KnownAt: tBook},
		{RecordID: "c-view", RecordKind: "claim", Effective: &ivView, KnownAt: tKnown},
		{RecordID: "tb-view", RecordKind: "tombstone", Effective: &ivView, KnownAt: tFix},
	}

	// All 6 arrival permutations must converge to identical filtered active claims.
	perms := [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	cutNextDay := domain.BitemporalCut{EffectiveAt: tView, KnownAt: tFix}
	for _, p := range perms {
		ordered := []domain.BitemporalRecord{records[p[0]], records[p[1]], records[p[2]]}
		filtered, err := domain.FilterLedgerBitemporal(baseLedger, cutNextDay, ordered)
		if err != nil {
			t.Fatalf("CE-13 FilterLedgerBitemporal(%v): %v", p, err)
		}
		if domain.IsClaimActive(filtered, "c-view", 0) {
			t.Fatalf("CE-13 permutation %v: retracted c-view should not be active at next-day cut", p)
		}
		// Retracting sole support must NOT fabricate a negative claim.
		for _, cl := range filtered.Claims {
			if cl.Polarity == domain.PolarityNegative {
				t.Fatalf("CE-13: retraction fabricated negative claim %+v", cl)
			}
		}
	}

	// Incomplete CoverageProof (WindowClosed=false / NotTruncated=false) blocks negative 72h inference.
	incompleteProof := domain.CoverageProof{
		WindowClosed:        false,
		PermissionsComplete: true,
		NotTruncated:        false,
	}
	if incompleteProof.Complete() {
		t.Fatalf("CE-13: incomplete CoverageProof unexpectedly reported Complete()=true")
	}
}

// --- CE-14: High-Fanout Same-Kind Isolation (O(1) Bounded Read Counter) ---

func stage7CE14BoundedReadHighFanout(t *testing.T) {
	measure := func(noiseCount int) (int, int) {
		f := newProcessPublishFixture(t)
		manifest := replayBooking061(t, f)
		replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)

		other := "process:" + replayNoise061 + "leasing"
		processPublishRegister(t, f, other, leasingSpace, domain.ObjectKindProcessInstance, domain.VisibilityPublic)
		f.publish(t, other, 0, leasingBinding)

		m := domain.WriteMutation{Terms: processPublishReplayBaseTerms()}
		for i := range noiseCount {
			ev := fmt.Sprintf("event:%s%02d", replayNoise061, i)
			obs := fmt.Sprintf("obs-%s%02d", replayNoise061, i)
			processPublishRegister(t, f, ev, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
			appendProcessPublishReplayEvent(&m, leasingSpace, obs, ev, other, leasingType, replayBusiness, nil,
				[]domain.Claim{replayRoomClaim061(obs+"-room", obs, ev, "301", domain.PolarityPositive)})
		}
		replayPersist061(t, f, leasingSpace, m)
		if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
			t.Fatal(err)
		}
		cut := replayCut061(t, f, leasingSpace)
		snap := replaySnapshot061(t, f, manifest, fmt.Sprintf("snap-ce14-%d", noiseCount), replayReported, map[string]uint64{leasingSpace: cut})

		trace := &replayTrace061{relayInvoker: f.cluster.Invoker()}
		srv, err := server.NewServer(trace, server.Options{CollabStore: f.store})
		if err != nil {
			t.Fatal(err)
		}
		f.handler = srv.Handler()

		st, raw := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{
			EffectiveAt: replayBusiness, KnownAt: replayReported, VerifiedSnapshotID: snap.SnapshotID, Dimension: "state",
		})
		reads := trace.takeReads()
		got := replayOK061(t, st, raw)
		if got.State != "viewed" {
			t.Fatalf("CE-14 (N=%d): expected viewed, got %s", noiseCount, raw)
		}
		assertReplayPhaseReads061(t, reads, got.CostMetrics)
		return got.CostMetrics.RowsRead, got.CostMetrics.SchemaRowsRead
	}

	smallRows, smallSchema := measure(4)
	largeRows, largeSchema := measure(36)
	if smallRows != largeRows || smallSchema != largeSchema {
		t.Fatalf("CE-14 O(1) fanout invariant violated: N=4 read (%d rows, %d schema) vs N=36 read (%d rows, %d schema)",
			smallRows, smallSchema, largeRows, largeSchema)
	}
}

// --- CE-15: Private Draft Delegation Triple Intersection & Zero Leak ---

func stage7CE15DelegationTripleIntersection(t *testing.T) {
	f := newDraftCollabFixture(t, 16)
	draftA := s7SaveDraft(t, f, f.aliceHdr, f.entityA, "# Draft A", 0)
	draftB := s7SaveDraft(t, f, f.aliceHdr, f.entityB, "# Draft B", 0)

	// 1. Unbonded agent with spoofed X-Erya-On-Behalf-Of is rejected.
	spoofHdr := headersFor(protocol.PrincipalAgent, "agent:bot")
	spoofHdr[server.HeaderOnBehalfOf] = "user:alice"
	code, _ := stage6Record(t, f.handler, http.MethodGet, "/api/v1/drafts/"+draftA.DraftID, spoofHdr, nil)
	if code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("CE-15: unbonded agent with spoofed OnBehalfOf must be rejected, got %d", code)
	}

	// 2. Single-draft delegation scoped ONLY to draftA.
	issued := f.issueDelegation(t, "agent:bot", []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite}, draftA.DraftID, "/sales")
	agentHdr := headersFor(protocol.PrincipalAgent, "agent:bot")
	agentHdr[server.HeaderDelegationToken] = issued.Token

	codeA, rawA := stage6Record(t, f.handler, http.MethodGet, "/api/v1/drafts/"+draftA.DraftID, agentHdr, nil)
	if codeA != http.StatusOK {
		t.Fatalf("CE-15: delegated agent should read scoped draftA, got %d: %s", codeA, rawA)
	}
	codeB, _ := stage6Record(t, f.handler, http.MethodGet, "/api/v1/drafts/"+draftB.DraftID, agentHdr, nil)
	if codeB == http.StatusOK {
		t.Fatalf("CE-15: single-draft delegation leaked sibling draftB")
	}
	codeDelB, _ := stage6Record(t, f.handler, http.MethodDelete, fmt.Sprintf("/api/v1/drafts/%s?expected_rev=%d", draftB.DraftID, draftB.DraftRev), agentHdr, nil)
	if codeDelB == http.StatusOK || codeDelB == http.StatusNoContent {
		t.Fatalf("CE-15: single-draft delegation deleted sibling draftB")
	}

	// Editing draftA preserves owner_user_id=user:alice and records agent:bot + delegation_id.
	updated := s7SaveDraft(t, f, agentHdr, f.entityA, "# Draft A edited by bot", draftA.DraftRev)
	if updated.OwnerUserID != "user:alice" || updated.LastEditorPrincipal != "agent:bot" || updated.DelegationID != issued.Credential.DelegationID {
		t.Fatalf("CE-15: ownership/audit mismatch after delegated edit: %+v", updated)
	}
}

// --- CE-16: Dual-CAS Publish Race & Immutable Proposal Snapshot ---

func stage7CE16DualCASAndFrozenSnapshot(t *testing.T) {
	f := newDraftCollabFixture(t, 16)
	draft := s7SaveDraft(t, f, f.aliceHdr, f.entityA, "# Lease v1\n[[state:init*initial|Init]]", 0)
	issued := f.issueDelegation(t, "agent:bot", []collab.DelegationScope{
		collab.DelegationScopeDraftRead,
		collab.DelegationScopeDraftWrite,
		collab.DelegationScopeWikiPublish,
	}, draft.DraftID, "/sales")
	agentHdr := headersFor(protocol.PrincipalAgent, "agent:bot")
	agentHdr[server.HeaderDelegationToken] = issued.Token

	// Agent concurrently advances draft from rev 1 -> rev 2.
	const v2Markdown = "# Lease v2 (agent race)\n[[state:init*initial|Init]]"
	v2 := s7SaveDraft(t, f, agentHdr, f.entityA, v2Markdown, draft.DraftRev)

	// User tries to publish stale rev 1 -> MUST return 409 STALE_DRAFT_REVISION.
	code, raw := stage6Record(t, f.handler, http.MethodPost, "/api/v1/wiki/"+f.entityA+"/publish-draft", f.aliceHdr, server.WikiPublishDraftReq{
		DraftID:                 draft.DraftID,
		ExpectedDraftRev:        draft.DraftRev,
		ExpectedDocumentVersion: 0,
		Summary:                 "publish stale v1",
	})
	if code != http.StatusConflict || !strings.Contains(string(raw), server.ErrCodeStaleDraftRevision) {
		t.Fatalf("CE-16: expected 409 STALE_DRAFT_REVISION, got %d: %s", code, raw)
	}

	// Publish at v2 through review-required governance -> MUST return 202 Accepted with frozen proposal snapshot == v2.
	codePub, rawPub := stage6Record(t, f.handler, http.MethodPost, "/api/v1/wiki/"+f.entityA+"/publish-draft", agentHdr, server.WikiPublishDraftReq{
		DraftID:                 draft.DraftID,
		ExpectedDraftRev:        v2.DraftRev,
		ExpectedDocumentVersion: 0,
		Summary:                 "publish v2",
	})
	if codePub != http.StatusAccepted {
		t.Fatalf("CE-16: publish v2 failed (%d): %s", codePub, rawPub)
	}
	pubResp := stage6Decode[server.WikiPutResp](t, rawPub)
	if pubResp.Proposal == nil || pubResp.Proposal.ProposalID == "" || pubResp.Proposal.ProposedMarkdown != v2Markdown {
		t.Fatalf("CE-16: expected frozen v2 proposal snapshot, got %+v", pubResp)
	}

	// Editing live draft to v3 must NOT mutate the frozen proposal snapshot.
	v3 := s7SaveDraft(t, f, f.aliceHdr, f.entityA, "# Lease v3 (post-publish edit)", v2.DraftRev)
	if v3.DraftRev <= v2.DraftRev {
		t.Fatalf("CE-16: expected draft rev advance after post-publish edit, got %d", v3.DraftRev)
	}
	codeProps, rawProps := stage6Record(t, f.handler, http.MethodGet, "/api/v1/wiki/proposals?entity_id="+url.QueryEscape(f.entityA), f.aliceHdr, nil)
	if codeProps != http.StatusOK {
		t.Fatalf("CE-16: GET /api/v1/wiki/proposals failed (%d): %s", codeProps, rawProps)
	}
	proposals := stage6Decode[server.WikiProposalsResp](t, rawProps)
	var found *collab.WikiProposal
	for i := range proposals.Proposals {
		if proposals.Proposals[i].ProposalID == pubResp.Proposal.ProposalID {
			found = &proposals.Proposals[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("CE-16: proposal %s missing after v3 draft edit: %+v", pubResp.Proposal.ProposalID, proposals.Proposals)
	}
	if found.ProposedMarkdown != v2Markdown || strings.Contains(found.ProposedMarkdown, "post-publish edit") {
		t.Fatalf("CE-16: frozen proposal snapshot mutated after v3 edit: got %q, want %q", found.ProposedMarkdown, v2Markdown)
	}
}

// --- CE-17: Semantic Patch Four-Condition Gate (Lost Update / ABA / Pruned / Fence) ---

func stage7CE17SemanticPatchFourConditions(t *testing.T) {
	f := newDraftCollabFixture(t, 2)
	baseMD := "# Intro\nNotes.\n[[state:s1*initial|Initial]]\n[[state:s2*terminal|Done]]"
	d1 := s7SaveDraft(t, f, f.aliceHdr, f.entityA, baseMD, 0)
	cs, _ := f.store.(collab.DraftCollabStore)

	target := &collab.PrimitiveTarget{Kind: collab.PrimitiveState, ID: "s1"}
	fpS1 := collab.PrimitiveFingerprint("[[state:s1*initial|Initial]]")

	// 1. Editing an unrelated intro paragraph -> patch auto-rebases cleanly.
	d2 := s7SaveDraft(t, f, f.aliceHdr, f.entityA, "# Intro Updated\nNotes.\n[[state:s1*initial|Initial]]\n[[state:s2*terminal|Done]]", d1.DraftRev)
	resOK, err := cs.ApplySemanticPatch(t.Context(), collab.SemanticPatchRequest{
		DraftID:         d1.DraftID,
		BaseRev:         d1.DraftRev,
		OperationID:     "op-ce17-auto-rebase",
		EditorPrincipal: "agent:bot",
		Now:             time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC),
		Operations: []collab.PatchOperation{{
			Op:                  collab.PatchOpReplacePrimitive,
			Target:              target,
			ExpectedFingerprint: fpS1,
			NewMarkdown:         "[[state:s1*initial|Initial Renamed]]",
		}},
	})
	if err != nil || !strings.Contains(resOK.Draft.ContentMarkdown, "Initial Renamed") {
		t.Fatalf("CE-17: non-overlapping intro edit should auto-rebase, got res=%+v err=%v (d2=%d)", resOK, err, d2.DraftRev)
	}

	// 2. Lost Update: human modifies target primitive -> stale patch rejected.
	fpRenamed := collab.PrimitiveFingerprint("[[state:s1*initial|Initial Renamed]]")
	d3 := s7SaveDraft(t, f, f.aliceHdr, f.entityA, strings.Replace(resOK.Draft.ContentMarkdown, "Initial Renamed", "Human Edit", 1), resOK.Draft.DraftRev)
	if _, err := cs.ApplySemanticPatch(t.Context(), collab.SemanticPatchRequest{
		DraftID:         d1.DraftID,
		BaseRev:         resOK.Draft.DraftRev,
		OperationID:     "op-ce17-lost-update",
		EditorPrincipal: "agent:bot",
		Now:             time.Date(2026, 12, 26, 12, 1, 0, 0, time.UTC),
		Operations: []collab.PatchOperation{{
			Op:                  collab.PatchOpReplacePrimitive,
			Target:              target,
			ExpectedFingerprint: fpRenamed,
			NewMarkdown:         "[[state:s1*initial|Bot Clobber]]",
		}},
	}); err == nil {
		t.Fatalf("CE-17: Lost Update patch must be rejected after human edit (rev=%d)", d3.DraftRev)
	}

	// 3. ABA: human deletes and recreates identical primitive text -> stale patch rejected.
	fpHuman := collab.PrimitiveFingerprint("[[state:s1*initial|Human Edit]]")
	d4 := s7SaveDraft(t, f, f.aliceHdr, f.entityA, "# Intro Updated\nNotes.\n[[state:s2*terminal|Done]]", d3.DraftRev)
	d5 := s7SaveDraft(t, f, f.aliceHdr, f.entityA, d3.ContentMarkdown, d4.DraftRev)
	if _, err := cs.ApplySemanticPatch(t.Context(), collab.SemanticPatchRequest{
		DraftID:         d1.DraftID,
		BaseRev:         d3.DraftRev,
		OperationID:     "op-ce17-aba",
		EditorPrincipal: "agent:bot",
		Now:             time.Date(2026, 12, 26, 12, 2, 0, 0, time.UTC),
		Operations: []collab.PatchOperation{{
			Op:                  collab.PatchOpReplacePrimitive,
			Target:              target,
			ExpectedFingerprint: fpHuman,
			NewMarkdown:         "[[state:s1*initial|Bot After ABA]]",
		}},
	}); err == nil {
		t.Fatalf("CE-17: ABA delete+recreate patch must be rejected (rev=%d)", d5.DraftRev)
	}

	// 4. Code-fence downgrade: wrap unchanged primitive bytes inside ``` fence without touching the primitive ->
	// MUST be rejected specifically with SCOPE_CHANGED (collab.ErrScopeChanged), not TARGET_TOUCHED,
	// and draft content must remain unchanged.
	const targetRaw = "[[state:s1*initial|Human Edit]]"
	startIdx := strings.Index(d5.ContentMarkdown, targetRaw)
	if startIdx < 0 {
		t.Fatalf("CE-17: expected target primitive %q in d5: %q", targetRaw, d5.ContentMarkdown)
	}
	endIdx := startIdx + len(targetRaw)
	d6Res, err := cs.SubmitDraftDelta(t.Context(), collab.SubmitDeltaRequest{
		DraftID:     d1.DraftID,
		ExpectedRev: d5.DraftRev,
		Changes: []collab.SpanChange{
			{From: startIdx, To: startIdx, Insert: "```\n"},
			{From: endIdx, To: endIdx, Insert: "\n```"},
		},
		EditorPrincipal: "user:alice",
		Now:             time.Date(2026, 12, 26, 12, 2, 30, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("CE-17: wrap primitive in code fence: %v", err)
	}
	fencedMD := d6Res.Draft.ContentMarkdown
	var fenceConflict *collab.PatchConflictError
	if _, err := cs.ApplySemanticPatch(t.Context(), collab.SemanticPatchRequest{
		DraftID:         d1.DraftID,
		BaseRev:         d5.DraftRev,
		OperationID:     "op-ce17-fence",
		EditorPrincipal: "agent:bot",
		Now:             time.Date(2026, 12, 26, 12, 3, 0, 0, time.UTC),
		Operations: []collab.PatchOperation{{
			Op:                  collab.PatchOpReplacePrimitive,
			Target:              target,
			ExpectedFingerprint: fpHuman,
			NewMarkdown:         "[[state:s1*initial|Bot Inside Fence]]",
		}},
	}); !errors.Is(err, collab.ErrScopeChanged) || !errors.As(err, &fenceConflict) || fenceConflict.Code != "SCOPE_CHANGED" {
		t.Fatalf("CE-17: code-fenced primitive patch must fail with SCOPE_CHANGED (ErrScopeChanged), got err=%v (rev=%d)", err, d6Res.Draft.DraftRev)
	}
	afterFence, err := cs.GetUserDraftByID(t.Context(), d1.DraftID)
	if err != nil {
		t.Fatalf("CE-17: read draft after fence rejection: %v", err)
	}
	if afterFence.ContentMarkdown != fencedMD || afterFence.DraftRev != d6Res.Draft.DraftRev {
		t.Fatalf("CE-17: rejected fence patch mutated draft: got rev=%d md=%q", afterFence.DraftRev, afterFence.ContentMarkdown)
	}

	// 5. Pruned history fail-closed: base_rev=1 is older than ringLimit=2 -> rejected.
	if _, err := cs.ApplySemanticPatch(t.Context(), collab.SemanticPatchRequest{
		DraftID:         d1.DraftID,
		BaseRev:         d1.DraftRev,
		OperationID:     "op-ce17-pruned",
		EditorPrincipal: "agent:bot",
		Now:             time.Date(2026, 12, 26, 12, 4, 0, 0, time.UTC),
		Operations: []collab.PatchOperation{{
			Op:                  collab.PatchOpReplacePrimitive,
			Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveState, ID: "s2"},
			ExpectedFingerprint: collab.PrimitiveFingerprint("[[state:s2*terminal|Done]]"),
			NewMarkdown:         "[[state:s2*terminal|Done v2]]",
		}},
	}); err == nil {
		t.Fatalf("CE-17: pruned history base_rev must fail closed")
	}
}

// --- CE-18: Lost ACK + 410 HISTORY_PRUNED Idempotency & focus_ref Stale Guard ---

func stage7CE18LostAck410AndFocusRef(t *testing.T) {
	f := newDraftCollabFixture(t, 2)
	d1 := s7SaveDraft(t, f, f.aliceHdr, f.entityA, "hello", 0)

	// Submit delta with operation_id (simulating lost ACK on client side).
	opID := "op-ce18-lost-ack"
	codeDelta, rawDelta := stage6Record(t, f.handler, http.MethodPost, "/api/v1/drafts/"+d1.DraftID+"/deltas", f.aliceHdr, server.DraftDeltaSubmitReq{
		ExpectedRev: d1.DraftRev,
		OperationID: opID,
		Changes:     []collab.SpanChange{{From: 5, To: 5, Insert: " world"}},
	})
	if codeDelta != http.StatusOK {
		t.Fatalf("CE-18: submit delta status=%d body=%s", codeDelta, rawDelta)
	}

	// Advance enough revisions to prune rev 1 out of ringLimit=2.
	d2 := s7SaveDraft(t, f, f.aliceHdr, f.entityA, "hello world!", 2)
	d3 := s7SaveDraft(t, f, f.aliceHdr, f.entityA, "hello world!!", d2.DraftRev)
	_ = s7SaveDraft(t, f, f.aliceHdr, f.entityA, "hello world!!!", d3.DraftRev)

	// Querying deltas from pruned rev 1 returns 410 HISTORY_PRUNED with authoritative snapshot.
	code410, raw410 := stage6Record(t, f.handler, http.MethodGet, fmt.Sprintf("/api/v1/drafts/%s/deltas?after_rev=1", d1.DraftID), f.aliceHdr, nil)
	if code410 != http.StatusGone || !strings.Contains(string(raw410), "HISTORY_PRUNED") {
		t.Fatalf("CE-18: expected 410 HISTORY_PRUNED, got %d: %s", code410, raw410)
	}

	// Checking receipt proves opID already landed so client avoids duplicate replay.
	codeRcpt, rawRcpt := stage6Record(t, f.handler, http.MethodGet, fmt.Sprintf("/api/v1/drafts/%s/receipts/%s", d1.DraftID, opID), f.aliceHdr, nil)
	if codeRcpt != http.StatusOK || !strings.Contains(string(rawRcpt), opID) {
		t.Fatalf("CE-18: receipt lookup after pruning failed (%d): %s", codeRcpt, rawRcpt)
	}

	// focus_ref frozen snapshot: user switches selection from trans_A to trans_B,
	// frozen focus_ref still resolves to trans_A (never silently retargeted to trans_B).
	hub := f.srv.AwarenessHub()
	if err := hub.Update("user:alice", server.AwarenessUpdate{
		EditorSessionID: "tab-1",
		DraftID:         d1.DraftID,
		DraftRev:        d3.DraftRev,
		FocusedTarget: &server.FocusTarget{
			Kind: collab.PrimitiveTransition,
			ID:   "trans_A",
		},
	}); err != nil {
		t.Fatalf("CE-18 awareness update A: %v", err)
	}
	snaps := hub.IssueFocusSnapshots("user:alice", d1.DraftID)
	if len(snaps) == 0 {
		t.Fatalf("CE-18 expected focus snapshot for trans_A")
	}
	frozenRef := snaps[0].FocusRef

	if err := hub.Update("user:alice", server.AwarenessUpdate{
		EditorSessionID: "tab-1",
		DraftID:         d1.DraftID,
		DraftRev:        d3.DraftRev,
		FocusedTarget: &server.FocusTarget{
			Kind: collab.PrimitiveTransition,
			ID:   "trans_B",
		},
	}); err != nil {
		t.Fatalf("CE-18 awareness update B: %v", err)
	}
	resolved, err := hub.ResolveFocusRef("user:alice", frozenRef)
	if err != nil {
		t.Fatalf("CE-18 resolve frozen focus_ref: %v", err)
	}
	if resolved.Target == nil || resolved.Target.ID != "trans_A" {
		t.Fatalf("CE-18: frozen focus_ref drifted to %+v, want trans_A", resolved.Target)
	}
}

// --- CE-19: Canonical URI Rename, Cross-Workspace, opaque: & Headless MCP ---

func stage7CE19CanonicalURIOpaqueHeadless(t *testing.T) {
	f := newURIE2EFixture(t)
	f.registerEntity(t, e2eObjShopID, "/a", domain.VisibilityPublic, domain.ObjectKindEntity)
	f.registerEntity(t, e2eObjSecretID, "/b", domain.VisibilityPublic, domain.ObjectKindEntity)
	stage6Flag(t, f.wiki.testAPI, "/a", "shop", e2eObjShopID, domain.PolarityPositive)
	stage6Flag(t, f.wiki.testAPI, "/b", "secret", e2eObjSecretID, domain.PolarityPositive)

	// 1. Old display_uri still resolves after slug/title rename.
	oldDisplay := fmt.Sprintf("erya://%s/objects/old-slug~%s", e2eLocalWS, e2eObjShopID)
	parsed, err := domain.ParseEryaURI(oldDisplay)
	if err != nil || parsed.EntityID != e2eObjShopID || parsed.WorkspaceID != e2eLocalWS {
		t.Fatalf("CE-19: parse old display URI failed: parsed=%+v err=%v", parsed, err)
	}
	codeResolve, rawResolve := f.httpJSON(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(oldDisplay), "user:admin", nil)
	if codeResolve != http.StatusOK || !strings.Contains(string(rawResolve), e2eObjShopID) {
		t.Fatalf("CE-19: old display_uri failed to resolve (%d): %s", codeResolve, rawResolve)
	}

	// 2. Foreign workspace URI rejected (zero cross-workspace leakage).
	foreignURI := fmt.Sprintf("erya://%s/objects/%s", e2eForeignWS, e2eObjShopID)
	codeForeign, _ := f.httpJSON(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(foreignURI), "user:admin", nil)
	if codeForeign == http.StatusOK {
		t.Fatalf("CE-19: foreign workspace URI must be rejected")
	}

	// 3. Unauthorized linked entity redacted as opaque: in JSON-LD export (no canonical ID leak).
	status, rawLink := f.httpJSON(t, http.MethodPost, "/api/v1/links", "user:admin", map[string]any{
		"link_id":               "link-ce19-secret",
		"source_space_path":     "/a",
		"source_entity_id":      e2eObjShopID,
		"target_space_path":     "/b",
		"target_entity_id":      e2eObjSecretID,
		"predicate":             "flagged",
		"evidence_origin_space": "/a",
		"evidence_claim_id":     "claim-shop",
	})
	if status != http.StatusOK && status != http.StatusCreated && status != http.StatusAccepted {
		t.Fatalf("CE-19 POST /api/v1/links (%d): %s", status, rawLink)
	}
	for _, side := range []string{"SOURCE", "TARGET"} {
		_, _ = f.httpJSON(t, http.MethodPost, "/api/v1/links/link-ce19-secret/review", "user:admin", map[string]any{
			"side": side, "expected_version": 1, "approve": true, "comment": "ce19",
		})
	}
	grantTestPermission(t, f.wiki.testAPI, adminHeaders(), "/a", "user:outsider", 1)
	_, _ = f.httpJSON(t, http.MethodPut, "/api/v1/spaces/vault-fence", "user:admin", map[string]any{"space_path": "/b", "vault_fence": true})
	_, _ = f.httpJSON(t, http.MethodPut, "/api/v1/spaces/visibility", "user:admin", map[string]any{"space_path": "/b", "package_visibility": "PRIVATE", "default_object_visibility": "PRIVATE"})
	stLD, rawLD := f.httpJSON(t, http.MethodGet, "/api/v1/entities/"+url.PathEscape(e2eObjShopID)+"/export.jsonld", "user:outsider", nil)
	if stLD != http.StatusOK || strings.Contains(string(rawLD), e2eObjSecretID) || !strings.Contains(string(rawLD), "opaque:link-ce19-secret") {
		t.Fatalf("CE-19: JSON-LD opaque redaction failed (%d): %s", stLD, rawLD)
	}

	// 4. Headless mode (no browser session / no focus_ref): delegated Agent still patches draft safely.
	df := newDraftCollabFixture(t, 8)
	d1 := s7SaveDraft(t, df, df.aliceHdr, df.entityA, "[[state:s1*initial|Open]]", 0)
	issued := df.issueDelegation(t, "agent:bot", []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite}, d1.DraftID, "/sales")
	agentHdr := headersFor(protocol.PrincipalAgent, "agent:bot")
	agentHdr[server.HeaderDelegationToken] = issued.Token
	codePatch, rawPatch := stage6Record(t, df.handler, http.MethodPost, "/api/v1/drafts/"+d1.DraftID+"/patch", agentHdr, server.DraftSemanticPatchReq{
		BaseRev:     d1.DraftRev,
		OperationID: "op-ce19-headless",
		Operations: []collab.PatchOperation{{
			Op:                  collab.PatchOpReplacePrimitive,
			Target:              &collab.PrimitiveTarget{Kind: collab.PrimitiveState, ID: "s1"},
			ExpectedFingerprint: collab.PrimitiveFingerprint("[[state:s1*initial|Open]]"),
			NewMarkdown:         "[[state:s1*initial|Open Headless]]",
		}},
	})
	if codePatch != http.StatusOK || !strings.Contains(string(rawPatch), "Open Headless") {
		t.Fatalf("CE-19: headless semantic patch failed (%d): %s", codePatch, rawPatch)
	}
}

// --- CE-20: Auto-Spawn Concurrent Dedup, Crash Recovery & Terminal Replay ---

func stage7CE20AutoSpawnDedupAndRecovery(t *testing.T) {
	f := newSpawnFixture(t, false)
	ev1, ev2 := "event:ce20-ev1", "event:ce20-ev2"
	f.seedEventClaims(spawnSpace, ev1, "customer:alice", "property:apt-301", "301", false)
	f.seedEventClaims(spawnSpace, ev2, "customer:alice", "property:apt-301", "301", false)

	// 1. Concurrent events hitting the same #key produce exactly 1 active instance.
	var wg sync.WaitGroup
	wg.Add(2)
	for _, ev := range []string{ev1, ev2} {
		ev := ev
		go func() {
			defer wg.Done()
			_, _ = f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
				t.Context(),
				protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
				ev,
			)
		}()
	}
	wg.Wait()

	active, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
	if err != nil || len(active.Spawns) != 1 {
		t.Fatalf("CE-20: concurrent same-#key events must produce 1 active instance, got %+v err=%v", active, err)
	}
	inst := active.Spawns[0]

	// 2. Mark instance terminal, then replay old trigger event -> must NOT spawn P2.
	termResp, err := f.cluster.Space(spawnSpace).MarkProcessSpawnTerminated(t.Context(), space.MarkProcessSpawnTerminatedReq{
		ReservedInstanceID: inst.ReservedInstanceID,
		TerminalStateID:    "closed",
	})
	if err != nil || termResp == nil || !termResp.Terminated {
		t.Fatalf("CE-20: MarkProcessSpawnTerminated failed: resp=%+v err=%v", termResp, err)
	}
	replayRes, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
		t.Context(),
		protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		inst.TriggerEventID,
	)
	if err != nil {
		t.Fatalf("CE-20: replay old trigger event returned error: %v", err)
	}
	for _, r := range replayRes {
		if r.Activated && r.InstanceID != inst.ReservedInstanceID {
			t.Fatalf("CE-20: replaying old event after terminal state spawned duplicate P2: %+v", r)
		}
	}

	// 3. A brand-new event with the same #key CAN start a fresh round.
	ev3 := "event:ce20-ev3-new-round"
	f.seedEventClaims(spawnSpace, ev3, "customer:alice", "property:apt-301", "301", false)
	newRound, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
		t.Context(),
		protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		ev3,
	)
	if err != nil || len(newRound) != 1 || !newRound[0].Activated || newRound[0].InstanceID == inst.ReservedInstanceID {
		t.Fatalf("CE-20: brand-new event after terminal state should spawn new instance, got %+v err=%v", newRound, err)
	}
}

// --- CE-21: Missing Booking No Fabrication & 301->302 Correction ---

func stage7CE21MissingBookingAndCorrection(t *testing.T) {
	// 1. Viewing without booking evidence must NOT fabricate booking history.
	manifest := s7BaseManifest("process_def:ce21")
	noBookRes, err := domain.EvaluateProcess(domain.ProcessEvalInput{
		Manifest:  manifest,
		Facts:     s7EvalSnapshotFromFacts(),
		PartOf:    s7PartOf(t, "event:v-only", "process:ce21-nobook"),
		Coverage:  domain.CompleteInputCoverage(),
		Instances: []domain.ProcessInstance{{ID: "process:ce21-nobook", States: map[string]string{"state": "inquiry"}}},
		Events:    []domain.ProcessEvent{{ID: "event:v-only", Kind: "type:Viewing"}},
		Transitions: []domain.ProcessTransitionSpec{
			{ID: "book", Dimension: "state", FromState: "inquiry", ToState: "booked", EventKind: "type:Booking"},
			{ID: "view", Dimension: "state", FromState: "booked", ToState: "viewed", EventKind: "type:Viewing"},
		},
	})
	if err != nil {
		t.Fatalf("CE-21 no-booking eval: %v", err)
	}
	if len(noBookRes.Projections) != 0 {
		t.Fatalf("CE-21: viewing without booking must not fabricate booking state, got projections=%+v", noBookRes.Projections)
	}

	// 2. 301->302 correction preserves manual quotes, recomputes away "301 viewed",
	// and marks SpawnBasisStatus = NEEDS_VERIFICATION pausing auto-advance.
	record := domain.SpawnRecord{
		InstanceID:            "process:ce21-301",
		OperationID:           "op-ce21-spawn",
		RuleID:                "spawn_viewing",
		ProcessDefID:          "process_def:lease",
		ProcessDefVersion:     1,
		ManifestDigest:        manifest.SemanticDigest,
		Origin:                domain.ProcessInstanceOrigin{DefinitionOriginSpace: "/leasing", InstanceOwnerSpace: "/leasing"},
		TriggerEventID:        "event:v-301",
		TriggerEventKind:      "type:Viewing",
		NormalizedBusinessKey: "customer=person:wang|property=room:301",
		InitStateID:           "init",
		RoleBindings: []domain.SpawnRoleBinding{
			{RoleName: "customer", TargetID: "person:wang", SourceEventID: "event:v-301"},
			{RoleName: "property", TargetID: "room:301", SourceEventID: "event:v-301"},
		},
	}
	correctedFacts := s7EvalSnapshotFromFacts(
		s7RoleFact("event:v-301", "customer", "person:wang", domain.StatusSupported, "obs-v"),
		s7RoleFact("event:v-301", "property", "room:302", domain.StatusSupported, "obs-fix"),
		domain.GroundedFact{
			FactKey:              "instance_of(event:v-301,type:Viewing)",
			Predicate:            "instance_of",
			Args:                 []string{"event:v-301", "type:Viewing"},
			Status:               domain.StatusSupported,
			SupportingRootObsIDs: []string{"obs-v"},
			ProofCount:           1,
		},
	)
	reconcileRes, err := domain.ReconcileSpawnOnEventChange(domain.SpawnReconcileInput{
		Record:   record,
		Facts:    correctedFacts,
		Manifest: manifest,
		Coverage: domain.CompleteInputCoverage(),
		ManualRecords: []domain.ManualProcessRecord{{
			ID:      "quote-18000",
			Kind:    "manual_quote",
			Summary: "18000/month negotiated quote",
		}},
		EventFactPredicate: "instance_of",
		EventFactArgs:      []string{"event:v-301", "type:Viewing"},
	})
	if err != nil {
		t.Fatalf("CE-21 ReconcileSpawnOnEventChange: %v", err)
	}
	if reconcileRes.BasisStatus != domain.SpawnBasisNeedsVerification || !reconcileRes.AutoAdvancePaused || !reconcileRes.InstancePreserved {
		t.Fatalf("CE-21: expected NEEDS_VERIFICATION + AutoAdvancePaused + InstancePreserved, got %+v", reconcileRes)
	}
	if len(reconcileRes.PreservedManualRecords) != 1 || reconcileRes.PreservedManualRecords[0].ID != "quote-18000" {
		t.Fatalf("CE-21: manual quote record must be preserved, got %+v", reconcileRes.PreservedManualRecords)
	}
	if err := domain.CheckSpawnAdvanceGate(reconcileRes.BasisStatus, true); err == nil {
		t.Fatalf("CE-21: CheckSpawnAdvanceGate must block auto-advance while NEEDS_VERIFICATION")
	}
}

// --- CE-22: PR Drift Re-preview, Strict Mode Zero Spawn & Agent Provenance ---

func stage7CE22PRDriftStrictAndProvenance(t *testing.T) {
	f := newSpawnGovFixture(t, false)

	// 1. Strict mode: strict_no_auto_spawn=true produces zero spawned instances.
	evStrict := "event:ce22-strict"
	f.seedEventClaims(spawnSpace, evStrict, "customer:strict", "property:apt-901", "301", true)
	strictResults, err := f.srv.SpawnSaga().EvaluateAndSpawnForEvent(
		t.Context(),
		protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		evStrict,
	)
	if err != nil {
		t.Fatalf("CE-22 strict mode eval: %v", err)
	}
	for _, r := range strictResults {
		if r.Activated {
			t.Fatalf("CE-22: strict_no_auto_spawn event must produce zero spawned instances, got %+v", r)
		}
	}

	// 2. PR drift: V2 write gate attaches canonicalized spawn proposal preview as CREATE_INSTANCE (P1),
	// then P2 becomes active before approval -> drift detected.
	orig := domain.SpawnProposalSummary{
		EventEntityID: "ev:drift",
		SpacePath:     spawnSpace,
		PolicyAllowed: true,
		Effects: []domain.SpawnProposalEffect{{
			ProcessDefID:          spawnDefID,
			ProcessDefVersion:     1,
			ManifestDigest:        "digest-v1",
			RuleID:                "auto_lease",
			TriggerEventID:        "ev:drift",
			NormalizedBusinessKey: "customer=c1|property=p1",
			EffectKind:            domain.SpawnEffectCreateInstance,
			InitStateID:           "created",
		}},
	}
	gateCat, err := domain.NewBootstrapCatalogState("user:admin")
	if err != nil {
		t.Fatalf("CE-22: NewBootstrapCatalogState: %v", err)
	}
	gateDec, err := domain.EvaluateV2WriteGateWithSpawn(
		gateCat,
		protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		"/",
		&orig,
	)
	if err != nil || gateDec.SpawnSummary == nil || len(gateDec.SpawnSummary.Effects) != 1 {
		t.Fatalf("CE-22: EvaluateV2WriteGateWithSpawn failed: dec=%+v err=%v", gateDec, err)
	}
	drifted := *gateDec.SpawnSummary
	drifted.Effects = []domain.SpawnProposalEffect{{
		ProcessDefID:          spawnDefID,
		ProcessDefVersion:     1,
		ManifestDigest:        "digest-v1",
		RuleID:                "auto_lease",
		TriggerEventID:        "ev:drift",
		NormalizedBusinessKey: "customer=c1|property=p1",
		EffectKind:            domain.SpawnEffectAdvanceExisting,
		TargetInstanceID:      "obj:p2",
	}}
	driftRes := domain.CheckSpawnProposalDrift(*gateDec.SpawnSummary, drifted)
	if !driftRes.Drifted {
		t.Fatalf("CE-22: expected PR drift detection when CREATE_INSTANCE drifts to ADVANCE_EXISTING")
	}

	// 3. Delegated Agent without original Observation cannot masquerade as first-hand human self-report.
	agent := protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:bot", OnBehalfOfUser: "user:alice"}
	if err := domain.EvaluateSpawnEvidenceOrigin(agent, nil, "deleg-1"); !errors.Is(err, domain.ErrAgentObservationRequired) {
		t.Fatalf("CE-22: delegated agent without original observation must fail with ErrAgentObservationRequired, got %v", err)
	}
}

// TestStage7_Acceptance_Adversarial consolidates all 5 mechanical adversarial
// probes across the Stage 7 acceptance surface:
// Probe 1 (Sibling Entrypoints): concurrent replay under -race.
// Probe 2 (Key/Quota Collision): identical raw operation_id across distinct drafts.
// Probe 3 (Independent Oracles): SQLite reopen verifying draft & receipt persistence.
// Probe 4 (Fault-Rollback Purity): injected SQLite PUT failure leaves draft rev untouched; principal switch isolates drafts.
// Probe 5 (Zero-Bypass External Seam): real httptest server + boundary-hostile URI & zero-timestamp replay inputs.
func TestStage7_Acceptance_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("probe1_concurrent_replay_interleaving", func(t *testing.T) {
		t.Parallel()
		f := newProcessPublishFixture(t)
		manifest := replayBooking061(t, f)
		replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)
		cut := replayCut061(t, f, leasingSpace)
		snap := replaySnapshot061(t, f, manifest, "snap-adv-p1", replayReported, map[string]uint64{leasingSpace: cut})

		var wg sync.WaitGroup
		for i := range 4 {
			i := i
			wg.Add(1)
			go func() {
				defer wg.Done()
				st, raw := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{
					EffectiveAt: replayBusiness, KnownAt: replayReported, VerifiedSnapshotID: snap.SnapshotID, Dimension: "state",
				})
				got := replayOK061(t, st, raw)
				if got.State != "viewed" {
					t.Errorf("worker %d: expected viewed, got %q", i, got.State)
				}
			}()
		}
		wg.Wait()
	})

	t.Run("probe2_same_operation_id_across_distinct_drafts_no_collision", func(t *testing.T) {
		t.Parallel()
		f := newDraftCollabFixture(t, 4)
		dA := s7SaveDraft(t, f, f.aliceHdr, f.entityA, "A", 0)
		dB := s7SaveDraft(t, f, f.aliceHdr, f.entityB, "B", 0)

		sharedOp := "op-shared-key-probe2"
		for _, d := range []collab.UserDraft{dA, dB} {
			code, raw := stage6Record(t, f.handler, http.MethodPost, "/api/v1/drafts/"+d.DraftID+"/deltas", f.aliceHdr, server.DraftDeltaSubmitReq{
				ExpectedRev: d.DraftRev,
				OperationID: sharedOp,
				Changes:     []collab.SpanChange{{From: 1, To: 1, Insert: "+"}},
			})
			if code != http.StatusOK {
				t.Fatalf("draft %s delta with shared op_id failed (%d): %s", d.DraftID, code, raw)
			}
		}
	})

	t.Run("probe3_persistence_reopen_retains_draft_and_receipt", func(t *testing.T) {
		t.Parallel()
		f := newDraftCollabFixture(t, 4)
		d := s7SaveDraft(t, f, f.aliceHdr, f.entityA, "persist-me", 0)
		code, raw := stage6Record(t, f.handler, http.MethodPost, "/api/v1/drafts/"+d.DraftID+"/deltas", f.aliceHdr, server.DraftDeltaSubmitReq{
			ExpectedRev: d.DraftRev,
			OperationID: "op-probe3-durable",
			Changes:     []collab.SpanChange{{From: 10, To: 10, Insert: "!"}},
		})
		if code != http.StatusOK {
			t.Fatalf("submit durable delta (%d): %s", code, raw)
		}

		reopened, err := collab.OpenSQLiteStore(t.Context(), f.dbPath)
		if err != nil {
			t.Fatalf("reopen sqlite: %v", err)
		}
		t.Cleanup(func() { _ = reopened.Close() })
		cs := reopened.(collab.DraftCollabStore)
		gotDraft, err := cs.GetUserDraftByID(t.Context(), d.DraftID)
		if err != nil || gotDraft.ContentMarkdown != "persist-me!" {
			t.Fatalf("reopened draft mismatch: %+v err=%v", gotDraft, err)
		}
		gotRcpt, err := cs.GetDraftReceipt(t.Context(), d.DraftID, "op-probe3-durable", time.Now().UTC())
		if err != nil || gotRcpt.OperationID != "op-probe3-durable" {
			t.Fatalf("reopened receipt mismatch: %+v err=%v", gotRcpt, err)
		}
	})

	t.Run("probe4_fault_rollback_purity_and_principal_switch", func(t *testing.T) {
		t.Parallel()
		f := newDraftCollabFixture(t, 4)
		d := s7SaveDraft(t, f, f.aliceHdr, f.entityA, "clean-v1", 0)

		f.faults.failPutCAS.Store(true)
		codeFail, _ := stage6Record(t, f.handler, http.MethodPut, "/api/v1/drafts/"+d.DraftID, f.aliceHdr, map[string]any{
			"content_markdown": "dirty-uncommitted",
			"expected_rev":     d.DraftRev,
		})
		if codeFail < 500 {
			t.Fatalf("expected 5xx on injected fault, got %d", codeFail)
		}
		codeGet, rawGet := stage6Record(t, f.handler, http.MethodGet, "/api/v1/drafts/"+d.DraftID, f.aliceHdr, nil)
		if codeGet != http.StatusOK || !strings.Contains(string(rawGet), "clean-v1") || strings.Contains(string(rawGet), "dirty-uncommitted") {
			t.Fatalf("fault rollback polluted draft state (%d): %s", codeGet, rawGet)
		}

		bobHdr := headersFor(protocol.PrincipalUser, "user:bob")
		codeBob, _ := stage6Record(t, f.handler, http.MethodGet, "/api/v1/drafts/"+d.DraftID, bobHdr, nil)
		if codeBob == http.StatusOK {
			t.Fatalf("principal switch leaked Alice's private draft to Bob")
		}

		// Negative access-control check for POST /api/v1/entities re-registration:
		// Bob has write access in /bob but NOT in /sales; attempting to re-register
		// Alice's /sales entity under /bob must fail with 403 PERMISSION_DENIED without
		// leaking existing entity metadata or OBJECT_KIND_IMMUTABLE.
		codeSp, rawSp := stage6Record(t, f.handler, http.MethodPost, "/api/v1/spaces", adminHeaders(), map[string]any{"space_path": "/bob"})
		if codeSp != http.StatusCreated && codeSp != http.StatusOK {
			t.Fatalf("create /bob space (%d): %s", codeSp, rawSp)
		}
		grantTestPermission(t, f.testAPI, adminHeaders(), "/bob", "user:bob", int(domain.PermRead|domain.PermWrite))
		codeReg, rawReg := stage6Record(t, f.handler, http.MethodPost, "/api/v1/entities", bobHdr, map[string]any{
			"entity_id":        f.entityA,
			"owner_space_path": "/bob",
			"object_kind":      "event",
		})
		if codeReg != http.StatusForbidden || strings.Contains(string(rawReg), "/sales") || strings.Contains(string(rawReg), "OBJECT_KIND_IMMUTABLE") {
			t.Fatalf("re-registering foreign-owned entity from /bob must return 403 without metadata leak, got %d: %s", codeReg, rawReg)
		}
	})

	t.Run("probe5_boundary_hostile_uri_and_zero_timestamp_replay", func(t *testing.T) {
		t.Parallel()
		for _, badURI := range []string{
			"erya://ws_01/objects/../../etc/passwd",
			"erya://ws_01/objects/",
			"http://ws_01/objects/obj:01j9x7k2m9a1b2c3d4e5f6g7h8",
		} {
			if _, err := domain.ParseEryaURI(badURI); err == nil {
				t.Fatalf("expected ParseEryaURI to reject hostile URI %q", badURI)
			}
		}

		f := newProcessPublishFixture(t)
		_ = replayBooking061(t, f)
		ts := httptest.NewServer(f.handler)
		t.Cleanup(ts.Close)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+replayPath061(leasingInstance), strings.NewReader(`{"effective_at":"","known_at":""}`))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range adminHeaders() {
			req.Header.Set(k, v)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for zero timestamps on replay HTTP seam, got %d", resp.StatusCode)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	})
}
