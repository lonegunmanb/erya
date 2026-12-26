package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const (
	replayBooked   = "2026-12-24T13:00:00Z"
	replayBusiness = "2026-12-24T14:35:00Z"
	replayReported = "2026-12-24T14:40:00Z"
	replayFixed    = "2026-12-25T09:10:00Z"
	replayRoom     = "claim-061-room-301"
	replayViewObs  = "obs-061-viewing"
	replayBookObs  = "obs-061-booking"
	replayBook     = "event:061-booking"
)

type replayRequest061 struct {
	EffectiveAt        string `json:"effective_at"`
	KnownAt            string `json:"known_at"`
	VerifiedSnapshotID string `json:"verified_snapshot_id,omitempty"`
	Dimension          string `json:"dimension,omitempty"`
}

type replayResponse061 struct {
	State              string                        `json:"state"`
	Projections        []domain.TransitionProjection `json:"projections"`
	CoverageProof      *domain.CoverageProof         `json:"coverage_proof"`
	InputCoverage      *domain.InputCoverage         `json:"input_coverage"`
	GuardTruth         map[string]domain.GuardTruth  `json:"guard_truth"`
	HeldCandidates     []string                      `json:"held_candidates"`
	DisputedRootObsIDs []string                      `json:"disputed_root_obs_ids"`
	Conflict           bool                          `json:"conflict"`
	CostMetrics        *replayCost061                `json:"cost_metrics"`
}

type replayCost061 struct {
	server.EvalCostMetrics
	SchemaRowsRead int `json:"schema_rows_read"`
}

func replayPath061(id string) string { return "/api/v1/processes/" + url.PathEscape(id) + "/replay" }

func replayPost061(t *testing.T, f *wikiFixture, id string, headers map[string]string, req replayRequest061) (int, []byte) {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return processPublishRaw(t, f, http.MethodPost, replayPath061(id), headers, string(body))
}

func replayMounted061(handler http.Handler, id string) bool {
	routes, ok := handler.(chi.Routes)
	return !ok || routes.Match(chi.NewRouteContext(), http.MethodPost, replayPath061(id))
}

func requireReplay061(t *testing.T, f *wikiFixture, id string, status int, invariant string) {
	t.Helper()
	// Never hide a 404 produced by a mounted replay handler.
	if status == http.StatusNotFound && !replayMounted061(f.handler, id) {
		t.Fatalf("replay route is not mounted for %s: %s", id, invariant)
	}
}

func replayOK061(t *testing.T, status int, raw []byte) replayResponse061 {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("replay status=%d, want 200: %s", status, raw)
	}
	return stage6Decode[replayResponse061](t, raw)
}

func replayTime061(t *testing.T, stamp string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func replayManifest061(t *testing.T, f *wikiFixture, version uint64) domain.SemanticManifest {
	t.Helper()
	stored, err := processPublishManifest(t, f, version)
	if err != nil || stored == nil || stored.Manifest.Version != version || stored.Manifest.Validate() != nil {
		t.Fatalf("invalid frozen manifest v%d: %+v, %v", version, stored, err)
	}
	return stored.Manifest
}

func replaySnapshot061(t *testing.T, f *wikiFixture, m domain.SemanticManifest, id, known string, cuts map[string]uint64) domain.VerifiedSnapshot {
	t.Helper()
	proof := domain.CoverageProof{WindowClosed: true, PermissionsComplete: true, NotTruncated: true, RequiredWatermarks: cuts, SourceWatermarks: cuts}
	return replaySnapshotWithCoverage061(t, f, m, id, known, cuts, proof)
}

func replaySnapshotWithCoverage061(t *testing.T, f *wikiFixture, m domain.SemanticManifest, id, known string, cuts map[string]uint64, proof domain.CoverageProof) domain.VerifiedSnapshot {
	t.Helper()
	times := make(map[string]domain.SnapshotSequence, len(cuts))
	for path, seq := range cuts {
		if seq == 0 {
			t.Fatalf("%s has no committed sequence", path)
		}
		times[path] = domain.NewSnapshotSequence(seq)
	}
	snap := domain.VerifiedSnapshot{SnapshotID: id, ProcessDefID: m.ProcessDefID, ManifestVersion: m.Version, SemanticDigest: m.SemanticDigest,
		KnownAt: replayTime061(t, known), VersionVector: cuts, TimeMapping: times, Coverage: proof}
	stored, err := f.cluster.Catalog().RegisterVerifiedSnapshot(t.Context(), catalog.RegisterVerifiedSnapshotReq{Snapshot: snap})
	if err != nil || stored == nil || stored.Snapshot.SnapshotID != id || !reflect.DeepEqual(stored.Snapshot.Coverage, proof) {
		t.Fatalf("register verified snapshot %s: %+v, %v", id, stored, err)
	}
	return stored.Snapshot
}

func replayPersist061(t *testing.T, f *wikiFixture, path string, m domain.WriteMutation) domain.SpaceLedger {
	t.Helper()
	before := f.ledger(t, path)
	m.Mentions = slices.DeleteFunc(m.Mentions, func(mention domain.ScopedMention) bool {
		_, exists := before.Mentions[mention.ID]
		return exists
	})
	v2ApplyMutation(t, f.testAPI, adminHeaders(), path, "Record replay evidence", m, http.StatusOK)
	ledger := f.ledger(t, path)
	for _, claim := range m.Claims {
		got := ledger.Claims[claim.ID]
		if got.Seq == 0 || got.Polarity != claim.Polarity || !slices.Equal(got.ArgMentionIDs, claim.ArgMentionIDs) || !domain.IsClaimActive(ledger, claim.ID, 0) {
			t.Fatalf("claim %s was not committed as intended: %+v", claim.ID, got)
		}
	}
	return ledger
}

func replayTimestamp061(t *testing.T, f *wikiFixture, path string, ledger domain.SpaceLedger, obsID, effective, known string) {
	t.Helper()
	at, noticed := replayTime061(t, effective), replayTime061(t, known)
	interval, err := domain.NewDurationInterval(at, at)
	if err != nil {
		t.Fatal(err)
	}
	cat, _ := fetchCatalog(t, f.testAPI, adminHeaders())
	actor := f.cluster.Space(path)
	obs := ledger.Observations[obsID]
	ack, err := actor.IngestObservation(t.Context(), space.IngestObservationReq{Observation: obs, Catalog: &cat.Catalog, EffectiveInterval: &interval, KnownAt: &noticed})
	if err != nil || ack == nil || !ack.Accepted || ack.Seq != obs.Seq || obs.Seq == 0 {
		t.Fatalf("timestamp observation %s: %+v, %v", obsID, ack, err)
	}
	for _, claim := range ledger.Claims {
		if claim.ObsID != obsID {
			continue
		}
		ack, err := actor.IngestClaim(t.Context(), space.IngestClaimReq{Claim: claim, Catalog: &cat.Catalog, EffectiveInterval: &interval, KnownAt: &noticed})
		if err != nil || ack == nil || !ack.Accepted || ack.Seq != claim.Seq {
			t.Fatalf("timestamp claim %s: %+v, %v", claim.ID, ack, err)
		}
	}
}

func replayRoomClaim061(id, obs, event, room string, polarity domain.Polarity) domain.Claim {
	c := spaceTestClaim(id, obs, "room", []string{event, room}, polarity, adminPrincipal)
	c.ScalarArgIndexes = []int{1}
	return c
}

func replayViewing061(t *testing.T, f *wikiFixture, path string, visibility domain.Visibility) domain.SpaceLedger {
	t.Helper()
	processPublishRegister(t, f, leasingEvent, path, domain.ObjectKindEvent, visibility)
	m := domain.WriteMutation{Terms: processPublishReplayBaseTerms()}
	appendProcessPublishReplayEvent(&m, path, replayViewObs, leasingEvent, leasingInstance, leasingType, replayBusiness, nil,
		[]domain.Claim{replayRoomClaim061(replayRoom, replayViewObs, leasingEvent, "301", domain.PolarityPositive)})
	ledger := replayPersist061(t, f, path, m)
	replayTimestamp061(t, f, path, ledger, replayViewObs, replayBusiness, replayReported)
	return ledger
}

func replayPublish061(t *testing.T, f *wikiFixture, definition string) domain.SemanticManifest {
	t.Helper()
	seedLeasingGuard(t, f)
	f.publish(t, leasingDef, 0, definition)
	f.publish(t, leasingInstance, 0, leasingBinding)
	return replayManifest061(t, f, 1)
}

func TestProcessReplayAPI(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"replay_reproduces_three_knowledge_answers_for_1435", testReplayKnowledge061},
		{"replay_uses_bounded_reads_and_exact_cost", testReplayBounded061},
		{"two_phase_eval_high_fanout_row_count_bounded", testReplayFanout061},
		{"missing_historical_manifest_dependency_returns_explicit_error", testReplayMissingDependency061},
		{"unlocatable_cross_space_snapshot_returns_422", testReplayCrossSpace061},
		{"replay_ledger_bounded_under_unrelated_growth", testReplayLedgerBounded061},
		{"replay_dapr_host_dispatch_parity", testReplayDaprHostDispatch061},
		{"replay_historical_cut_ignores_later_withdrawals", testReplayHistoricalCut061},
		{"replay_tombstone_restore_and_truncation", testReplayTombstoneRestore061},
		{"replay_saved_snapshot_survives_later_directory", testReplaySavedSnapshotLaterDirectory061},
		{"replay_cross_directory_claim_identity", testReplayCrossDirectoryClaimIdentity061},
		{"replay_inaccessible_root_same_not_found", testReplayInaccessibleRoot061},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func testReplayBounded061(t *testing.T) {
	f := newProcessPublishFixture(t)
	manifest := replayBooking061(t, f)
	replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)
	const other = "process:" + replayNoise061 + "leasing"
	processPublishRegister(t, f, other, leasingSpace, domain.ObjectKindProcessInstance, domain.VisibilityPublic)
	f.publish(t, other, 0, leasingBinding)
	m := domain.WriteMutation{Terms: processPublishReplayBaseTerms()}
	for i := range 32 {
		event := fmt.Sprintf("event:%s%02d", replayNoise061, i)
		obs := fmt.Sprintf("obs-%s%02d", replayNoise061, i)
		processPublishRegister(t, f, event, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
		appendProcessPublishReplayEvent(&m, leasingSpace, obs, event, other, leasingType, replayBusiness, nil,
			[]domain.Claim{replayRoomClaim061(obs+"-room", obs, event, "301", domain.PolarityPositive)})
	}
	replayPersist061(t, f, leasingSpace, m)
	if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
	cut := replayCut061(t, f, leasingSpace)
	snap := replaySnapshot061(t, f, manifest, "snapshot-061-bounded-viewing", replayReported, map[string]uint64{leasingSpace: cut})
	// Verify that the noise is indexed at the saved cut, under the target event type.
	cat, err := f.cluster.Catalog().GetCatalogSnapshot(t.Context(), catalog.GetCatalogReq{Scoped: true, EntityIDs: []string{leasingType}})
	if err != nil || cat == nil || len(cat.Catalog.EntityFactIndex[leasingType]) < 33 {
		t.Fatalf("expected the viewing and 32 unrelated same-type events in the cut: %v", err)
	}
	trace := &replayTrace061{relayInvoker: f.cluster.Invoker()}
	srv, err := server.NewServer(trace, server.Options{CollabStore: f.store})
	if err != nil {
		t.Fatal(err)
	}
	f.handler = srv.Handler()
	status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{replayBusiness, replayReported, snap.SnapshotID, "state"})
	reads := trace.takeReads()
	requireReplay061(t, f, leasingInstance, status, "replay must read rooted business facts then bounded schema dependencies with exact cost")
	got := replayOK061(t, status, raw)
	if got.State != "viewed" || len(got.Projections) != 2 || got.CoverageProof == nil || !got.CoverageProof.Complete() {
		t.Fatalf("unrelated events changed the viewing replay: %s", raw)
	}
	assertReplayProjection061(t, got.Projections, "view", leasingInstance, leasingEvent, "pending_viewing", "viewed", replayRoom)
	assertReplayPhaseReads061(t, reads, got.CostMetrics)
}

func assertReplayPhaseReads061(t *testing.T, reads []replayRead061, cost *replayCost061) {
	t.Helper()
	if err := replayReadScope061(reads); err != nil {
		t.Fatal(err)
	}
	var sawBusiness, sawViewingKind bool
	var total, schemaRows int
	for _, r := range reads {
		switch r.method {
		case string(space.QueryEntitySlice):
			sawBusiness = sawBusiness || slices.Contains(r.claimIDs, replayViewObs+"-part")
		case schemaRead061:
			if !sawBusiness {
				t.Fatalf("replay loaded schema before reading viewing membership in the instance: %+v", reads)
			}
			schemaRows += r.rows
			sawViewingKind = sawViewingKind || slices.Contains(r.claimIDs, replayViewObs+"-kind")
		}
		total += r.meteredRows()
	}
	if !sawBusiness || !sawViewingKind || schemaRows < 1 || total > 64 || cost == nil || cost.RowsRead != total || cost.SchemaRowsRead != schemaRows {
		t.Fatalf("expected exact bounded replay cost: business=%t viewing schema=%t wire rows=%d schema rows=%d metrics=%+v reads=%+v",
			sawBusiness, sawViewingKind, total, schemaRows, cost, reads)
	}
}

func replayBooking061(t *testing.T, f *wikiFixture) domain.SemanticManifest {
	t.Helper()
	const appointment = "type:Appointment061"
	processPublishRegister(t, f, appointment, leasingSpace, domain.ObjectKindType, domain.VisibilityPublic)
	f.publish(t, appointment, 0, "[[type_meta:type:Appointment061|Appointment]]")
	manifest := replayPublish061(t, f, `[[process_meta:process_def:leasing|Leasing]]
[[state:inquiry*initial|Inquiry]]
[[state:pending_viewing|Pending viewing]]
[[state:viewed*terminal|Viewed]]
[[transition:book(inquiry->pending_viewing)@on:type:Appointment061|Book]]
[[transition:view(pending_viewing->viewed)@on:type:Viewing#guard:eligible_viewing|View]]`)
	processPublishRegister(t, f, replayBook, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
	m := domain.WriteMutation{Terms: processPublishReplayBaseTerms()}
	appendProcessPublishReplayEvent(&m, leasingSpace, replayBookObs, replayBook, leasingInstance, appointment, replayBooked, nil, nil)
	ledger := replayPersist061(t, f, leasingSpace, m)
	replayTimestamp061(t, f, leasingSpace, ledger, replayBookObs, replayBooked, replayBooked)
	return manifest
}

func replayCut061(t *testing.T, f *wikiFixture, path string) uint64 {
	t.Helper()
	return f.spaceState(t, path).NextSeq - 1
}

func testReplayKnowledge061(t *testing.T) {
	f := newProcessPublishFixture(t)
	manifest := replayBooking061(t, f)
	requireFrozenProcessRule(t, manifest, leasingGuard, 1, leasingV1Clause)
	bookedCut := replayCut061(t, f, leasingSpace)
	viewing := replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)
	viewedCut := replayCut061(t, f, leasingSpace)
	const fixObs = "obs-061-correction"
	const withdrawal = "tombstone-061-room-301"
	m := domain.WriteMutation{
		Observations: []domain.Observation{spaceTestObservation(fixObs, leasingSpace, "Correction: the viewing was of room 302", adminPrincipal)},
		Claims:       []domain.Claim{replayRoomClaim061("claim-061-room-302", fixObs, leasingEvent, "302", domain.PolarityPositive)},
		Tombstones:   []domain.Tombstone{{ID: withdrawal, TargetID: replayRoom, TargetKind: domain.TargetClaim, Reason: "wrong room", Author: adminPrincipal}},
	}
	ledger := replayPersist061(t, f, leasingSpace, m)
	replayTimestamp061(t, f, leasingSpace, ledger, fixObs, replayBusiness, replayFixed)
	fixedCut := replayCut061(t, f, leasingSpace)
	if seq := viewing.Claims[replayRoom].Seq; seq <= bookedCut || seq > viewedCut || ledger.Tombstones[withdrawal].Seq <= viewedCut ||
		!domain.IsClaimActive(ledger, replayRoom, viewedCut) || domain.IsClaimActive(ledger, replayRoom, fixedCut) {
		t.Fatalf("cuts do not bracket the room claim and its withdrawal: %d, %d, %d", bookedCut, viewedCut, fixedCut)
	}
	early := replaySnapshot061(t, f, manifest, "snapshot-061-before-report", replayBusiness, map[string]uint64{leasingSpace: bookedCut})
	reported := replaySnapshot061(t, f, manifest, "snapshot-061-viewed", replayReported, map[string]uint64{leasingSpace: viewedCut})
	corrected := replaySnapshot061(t, f, manifest, "snapshot-061-corrected", replayFixed, map[string]uint64{leasingSpace: fixedCut})
	for _, tc := range []struct {
		name, known, state string
		snap               domain.VerifiedSnapshot
		viewed             bool
	}{
		{"as_known_at_1435", replayBusiness, "pending_viewing", early, false},
		{"as_known_at_1440", replayReported, "viewed", reported, true},
		{"next_day_correction", replayFixed, "pending_viewing", corrected, false},
		{"yesterday_still_explains_viewed", replayReported, "viewed", reported, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{replayBusiness, tc.known, tc.snap.SnapshotID, "state"})
			requireReplay061(t, f, leasingInstance, status, "reproduce the saved knowledge cut with causal claims and coverage")
			got := replayOK061(t, status, raw)
			if got.State != tc.state || got.Conflict || got.CoverageProof == nil || !reflect.DeepEqual(*got.CoverageProof, tc.snap.Coverage) {
				t.Fatalf("state/coverage for %s = %s; want %s with %+v", tc.known, raw, tc.state, tc.snap.Coverage)
			}
			if tc.viewed {
				assertReplayProjection061(t, got.Projections, "view", leasingInstance, leasingEvent, "pending_viewing", "viewed", replayRoom)
				if len(got.Projections) != 2 {
					t.Fatalf("expected booking and viewing, got %s", raw)
				}
			} else if len(got.Projections) != 1 || bytes.Contains(raw, []byte(replayRoom)) {
				t.Fatalf("unexpected room-301 projection or causal claim: %s", raw)
			}
			assertReplayProjection061(t, got.Projections, "book", leasingInstance, replayBook, "inquiry", "pending_viewing", replayBookObs+"-part")
			if got.CostMetrics == nil || got.CostMetrics.RowsRead <= 0 {
				t.Fatalf("missing measured replay cost: %s", raw)
			}
		})
	}
}

func assertReplayProjection061(t *testing.T, projections []domain.TransitionProjection, rule, instance, event, prev, next, causalClaim string) {
	t.Helper()
	for _, p := range projections {
		if p.RuleID != rule {
			continue
		}
		if p.EventID != event || p.InstanceID != instance || p.ProcessDefVersion != 1 || p.Dimension != "state" || p.PrevStateID != prev ||
			p.NextStateID != next || p.GuardTruth != domain.GuardTrue || !p.InputCoverage.Complete || !slices.Contains(p.SupportingClaimIDs, causalClaim) {
			t.Fatalf("wrong causal projection for %s: %+v, want event %s, %s -> %s from %s", rule, p, event, prev, next, causalClaim)
		}
		return
	}
	t.Fatalf("projection %s missing from %+v", rule, projections)
}

type replayFault061 struct {
	relayInvoker
	mu        sync.Mutex
	corrupt   bool
	requested []uint64
}

func (w *replayFault061) InvokeActor(ctx context.Context, actorType, id, method string, body []byte) ([]byte, error) {
	raw, err := w.relayInvoker.InvokeActor(ctx, actorType, id, method, body)
	if err != nil || actorType != "SpaceCatalogActor" || method != "GetManifest" {
		return raw, err
	}
	var req catalog.GetManifestReq
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	if req.ProcessDefID != leasingDef {
		return raw, nil
	}
	w.mu.Lock()
	w.requested = append(w.requested, req.Version)
	corrupt := w.corrupt
	w.mu.Unlock()
	if !corrupt || req.Version != 1 {
		return raw, nil
	}
	var resp catalog.GetManifestResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	resp.Manifest.ExecutableDefinitions = slices.DeleteFunc(resp.Manifest.ExecutableDefinitions, func(d domain.ExecutableDefinition) bool { return d.DefinitionID == leasingGuard })
	if err := resp.Manifest.Validate(); !errors.Is(err, domain.ErrMissingDependency) {
		return nil, fmt.Errorf("fixture failed to remove the pinned dependency: %w", err)
	}
	return json.Marshal(resp)
}

func testReplayMissingDependency061(t *testing.T) {
	f := newProcessPublishFixture(t)
	manifest := replayPublish061(t, f, leasingMarkdown)
	replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)
	v2 := manifest.Clone()
	v2.Version = 2
	v2.SemanticDigest = ""
	v2, err := domain.BuildSemanticManifest(v2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.cluster.Catalog().RegisterManifest(t.Context(), catalog.RegisterManifestReq{Manifest: v2}); err != nil {
		t.Fatal(err)
	}
	latest, err := processPublishManifest(t, f, 0)
	if err != nil || latest == nil || latest.Manifest.Version != 2 {
		t.Fatalf("latest must be a valid fallback decoy: %+v %v", latest, err)
	}
	snap := replaySnapshot061(t, f, manifest, "snapshot-061-v1", replayReported, map[string]uint64{leasingSpace: replayCut061(t, f, leasingSpace)})
	before := f.ledger(t, leasingSpace)
	fault := &replayFault061{relayInvoker: f.cluster.Invoker(), corrupt: true}
	srv, err := server.NewServer(fault, server.Options{CollabStore: f.store})
	if err != nil {
		t.Fatal(err)
	}
	f.handler = srv.Handler()
	req := replayRequest061{replayBusiness, replayReported, snap.SnapshotID, "state"}
	status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), req)
	if after := f.ledger(t, leasingSpace); !reflect.DeepEqual(before, after) {
		t.Fatal("failed replay changed the evidence ledger")
	}
	if got := replayManifest061(t, f, 1); got.SemanticDigest != manifest.SemanticDigest {
		t.Fatal("failed replay changed the registered manifest")
	}
	requireReplay061(t, f, leasingInstance, status, "reject the missing historical rule without falling back to the latest manifest")
	got := stage6Decode[v2ErrorEnvelope](t, raw)
	if status < 400 || (!strings.Contains(got.Code, "MISSING_DEPENDENCY") && !strings.Contains(strings.ToLower(got.Message), "missing manifest dependency")) {
		t.Fatalf("missing pinned dependency was not reported explicitly: %d %s", status, raw)
	}
	fault.mu.Lock()
	requested := slices.Clone(fault.requested)
	fault.corrupt = false
	fault.mu.Unlock()
	if !slices.Contains(requested, uint64(1)) || slices.Contains(requested, uint64(0)) || slices.Contains(requested, uint64(2)) {
		t.Fatalf("manifest lookup must use pinned version 1 without a latest-version fallback: %v", requested)
	}
	status, raw = replayPost061(t, f, leasingInstance, adminHeaders(), req)
	if recovered := replayOK061(t, status, raw); recovered.State != "viewed" {
		t.Fatalf("retry after clearing the fault did not recover: %s", raw)
	}
}

func testReplayCrossSpace061(t *testing.T) {
	f := newProcessPublishFixture(t)
	manifest := replayBooking061(t, f)
	replayViewing061(t, f, "/vault", domain.VisibilityPublic)
	local := replayCut061(t, f, leasingSpace)
	remote := replayCut061(t, f, "/vault")
	partial := replaySnapshot061(t, f, manifest, "snapshot-061-local-only", replayReported, map[string]uint64{leasingSpace: local})
	full := replaySnapshot061(t, f, manifest, "snapshot-061-cross-space", replayReported, map[string]uint64{leasingSpace: local, "/vault": remote})
	if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
	cat, _ := fetchCatalog(t, f.testAPI, adminHeaders())
	if cat.Catalog.EntityRegistry[leasingEvent].OwnerSpacePath != "/vault" || cat.Catalog.EntityRegistry[leasingInstance].OwnerSpacePath != leasingSpace {
		t.Fatal("the fixture must span two directories")
	}
	for _, snapshotID := range []string{"", partial.SnapshotID, "snapshot-061-unregistered"} {
		t.Run("snapshot="+snapshotID, func(t *testing.T) {
			status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{replayBusiness, replayReported, snapshotID, "state"})
			requireReplay061(t, f, leasingInstance, status, "fail closed with 422 when the cross-directory cut cannot be located")
			got := stage6Decode[v2ErrorEnvelope](t, raw)
			if status != http.StatusUnprocessableEntity || got.Code != domain.ErrSnapshotUnlocatable.Error() {
				t.Fatalf("unlocatable snapshot: %d %s", status, raw)
			}
		})
	}
	t.Run("fully_located_control", func(t *testing.T) {
		status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{replayBusiness, replayReported, full.SnapshotID, "state"})
		requireReplay061(t, f, leasingInstance, status, "a complete snapshot must allow the matching cross-directory replay")
		got := replayOK061(t, status, raw)
		if got.State != "viewed" {
			t.Fatalf("complete cross-directory cut did not see the viewing: %s", raw)
		}
		assertReplayProjection061(t, got.Projections, "view", leasingInstance, leasingEvent, "pending_viewing", "viewed", replayRoom)
	})
}

const (
	fanoutDir061    = "/fanout"
	fanoutRoot061   = "person:061-root"
	fanoutType061   = "type:Person"
	fanoutParent061 = "type:Agent"
)

const (
	personNoise061 = "person:061-noise-"
	replayNoise061 = "061-replay-noise-"
	schemaRead061  = "QuerySchemaDependencies"
	catalogRead061 = "GetCatalogSnapshot"
)

type replayRead061 struct {
	method                       string
	space                        string
	ids, claimIDs                []string
	broad                        bool
	truncated                    bool
	rows, limit, records         int
	catalogKeys, catalogPostings int
	payloadBytes                 int
	noise                        string
}

// Scope checks count catalog postings and footprints. Eval meters catalog keys
// and actor-reported scan rows; keep these measures separate.
func (r replayRead061) meteredRows() int {
	if r.method == catalogRead061 {
		return r.catalogKeys
	}
	return r.rows
}

func (r *replayRead061) trackIDs(ids ...string) {
	for _, id := range ids {
		if strings.Contains(id, personNoise061) || strings.Contains(id, replayNoise061) {
			r.noise = id
			return
		}
	}
}

func (r *replayRead061) trackFacts(facts []domain.SignedFactRecord) {
	for _, fact := range facts {
		r.claimIDs = append(r.claimIDs, fact.ClaimID)
		r.trackIDs(fact.ClaimID)
		r.trackIDs(fact.Args...)
	}
}

func (r *replayRead061) trackCatalog(resp catalog.GetCatalogResp) {
	r.catalogKeys = len(resp.ScopedEntityIDs)
	r.trackIDs(resp.ScopedEntityIDs...)
	for id := range resp.Catalog.EntityRegistry {
		r.trackIDs(id)
	}
	for id, entries := range resp.Catalog.EntityFootprints {
		r.trackIDs(id)
		r.rows += len(entries)
	}
	for id, postings := range resp.Catalog.EntityFactIndex {
		r.trackIDs(id)
		r.catalogPostings += len(postings)
		for _, posting := range postings {
			r.trackIDs(posting.ClaimID)
			r.trackIDs(posting.EntityArgIDs...)
		}
	}
	r.rows += r.catalogPostings
}

func replayReadScope061(reads []replayRead061) error {
	for _, r := range reads {
		if r.broad {
			return fmt.Errorf("full-table or unbounded actor read: %+v", r)
		}
		if r.noise != "" {
			return fmt.Errorf("actor read %s touched unrelated ID %s (%d catalog postings)", r.method, r.noise, r.catalogPostings)
		}
		if r.method == catalogRead061 && r.rows > 64 {
			return fmt.Errorf("catalog read returned %d postings and footprints for %v", r.rows, r.ids)
		}
	}
	return nil
}

type replayFanoutNoise061 struct {
	spacePath string
	count     int
}

// replaySyntheticNoiseInvoker061 wraps a real ActorInvoker with an in-memory
// synthetic noise overlay so O(1)/bounded-read complexity proofs can simulate
// 1,024+ unrelated entities, claims, and tombstones in milliseconds while
// exercising the real HTTP -> EvalCoordinator / processReplayHandler wire seam.
type replaySyntheticNoiseInvoker061 struct {
	relayInvoker
	mu                sync.Mutex
	fanoutByType      map[string]replayFanoutNoise061
	ledgerBulkBySpace map[string]int
}

func newReplaySyntheticNoiseInvoker061(inner relayInvoker) *replaySyntheticNoiseInvoker061 {
	return &replaySyntheticNoiseInvoker061{
		relayInvoker:      inner,
		fanoutByType:      make(map[string]replayFanoutNoise061),
		ledgerBulkBySpace: make(map[string]int),
	}
}

func (w *replaySyntheticNoiseInvoker061) addFanoutNoise(spacePath, typ string, n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.fanoutByType[typ] = replayFanoutNoise061{spacePath: spacePath, count: n}
}

func (w *replaySyntheticNoiseInvoker061) addLedgerBulkNoise(spacePath string, n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ledgerBulkBySpace[spacePath] += n
}

func (w *replaySyntheticNoiseInvoker061) syntheticLedgerRows(spacePath string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	// Each bulk noise entity contributes 1 mention + 1 claim + 1 tombstone.
	return w.ledgerBulkBySpace[spacePath] * 3
}

func (w *replaySyntheticNoiseInvoker061) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	clear(w.fanoutByType)
	clear(w.ledgerBulkBySpace)
}

func (w *replaySyntheticNoiseInvoker061) InvokeActor(ctx context.Context, actor, id, method string, body []byte) ([]byte, error) {
	raw, err := w.relayInvoker.InvokeActor(ctx, actor, id, method, body)
	if err != nil {
		return raw, err
	}
	w.mu.Lock()
	hasFanout := len(w.fanoutByType) > 0
	hasBulk := len(w.ledgerBulkBySpace) > 0
	var fanoutCopy map[string]replayFanoutNoise061
	if hasFanout {
		fanoutCopy = make(map[string]replayFanoutNoise061, len(w.fanoutByType))
		for k, v := range w.fanoutByType {
			fanoutCopy[k] = v
		}
	}
	bulkCount := w.ledgerBulkBySpace[id]
	w.mu.Unlock()
	if !hasFanout && !hasBulk {
		return raw, nil
	}
	switch {
	case actor == "SpaceCatalogActor" && (method == catalogRead061 || method == "GetEvaluationCatalogSnapshot") && hasFanout:
		return w.injectCatalogNoise(method, body, raw, fanoutCopy)
	case actor == "SpaceActor" && (method == "QuerySpace" || method == "QueryBusinessClaims"):
		return w.injectSpaceQueryNoise(id, body, raw, fanoutCopy, bulkCount)
	case actor == "SpaceActor" && method == schemaRead061 && hasFanout:
		return w.injectSchemaNoise(id, body, raw, fanoutCopy)
	case actor == "SpaceActor" && method == "QueryReplayLedger" && bulkCount > 0:
		return w.injectReplayLedgerNoise(body, raw, bulkCount)
	default:
		return raw, nil
	}
}

func (w *replaySyntheticNoiseInvoker061) injectCatalogNoise(method string, body, raw []byte, fanout map[string]replayFanoutNoise061) ([]byte, error) {
	req, resp, err := replayDecodeRead061[catalog.GetCatalogReq, catalog.GetCatalogResp](body, raw)
	if err != nil || req.GenerationOnly {
		return raw, err
	}
	modified := false
	phaseAware := method == "GetEvaluationCatalogSnapshot" || (req.Scoped && req.Caller != nil && req.EvidenceClaimID == "")
	for typ, noise := range fanout {
		// Unscoped catalog reads always leak all noise postings.
		// Raw scoped GetCatalogSnapshot for the type key (Caller == nil) leaks all
		// reverse instance_of postings (exercising the negative control); phase-aware
		// scoped evaluation reads strip reverse schema postings unless a noise entity
		// ID is explicitly requested.
		shouldInject := !req.Scoped
		if !shouldInject && !phaseAware && slices.Contains(req.EntityIDs, typ) {
			shouldInject = true
		}
		if !shouldInject && slices.ContainsFunc(req.EntityIDs, func(eid string) bool { return strings.HasPrefix(eid, personNoise061) }) {
			shouldInject = true
		}
		if !shouldInject {
			continue
		}
		if resp.Catalog.EntityFactIndex == nil {
			resp.Catalog.EntityFactIndex = make(map[string][]domain.FactLocator)
		}
		postings := resp.Catalog.EntityFactIndex[typ]
		for i := range noise.count {
			entityID := fmt.Sprintf("%s%04d", personNoise061, i)
			postings = append(postings, domain.FactLocator{
				OriginSpacePath: noise.spacePath,
				ClaimID:         "member-" + entityID,
				Predicate:       "instance_of",
				Polarity:        domain.PolarityPositive,
				EntityArgIDs:    []string{entityID, typ},
			})
		}
		resp.Catalog.EntityFactIndex[typ] = postings
		modified = true
	}
	if !modified {
		return raw, nil
	}
	return json.Marshal(resp)
}

func (w *replaySyntheticNoiseInvoker061) injectSpaceQueryNoise(spacePath string, body, raw []byte, fanout map[string]replayFanoutNoise061, bulkCount int) ([]byte, error) {
	req, resp, err := replayDecodeRead061[space.QuerySpaceReq, space.QuerySpaceResp](body, raw)
	if err != nil {
		return raw, err
	}
	broad := req.Kind == space.QueryRawState || req.Kind == space.QueryEvalSnapshot || req.Kind == space.QueryActiveClaims
	modified := false
	for typ, noise := range fanout {
		if noise.spacePath != spacePath {
			continue
		}
		touchesNoise := broad || slices.Contains(req.EntityIDs, typ) ||
			slices.ContainsFunc(req.EntityIDs, func(eid string) bool { return strings.HasPrefix(eid, personNoise061) })
		if !touchesNoise {
			continue
		}
		entityID := fmt.Sprintf("%s%04d", personNoise061, 0)
		resp.Claims = append(resp.Claims, spaceTestClaim("member-"+entityID, "obs-061-same-type-noise", "instance_of", []string{entityID, typ}, domain.PolarityPositive, adminPrincipal))
		resp.RowsRead += noise.count * 2
		modified = true
	}
	if bulkCount > 0 && (broad || slices.ContainsFunc(req.EntityIDs, func(eid string) bool { return strings.Contains(eid, "061-bulk") })) {
		entityID := "person:061-bulk-0000"
		resp.Claims = append(resp.Claims, spaceTestClaim("claim-061-bulk-0000", "obs-061-bulk-noise", "flagged", []string{entityID}, domain.PolarityPositive, adminPrincipal))
		resp.RowsRead += bulkCount
		modified = true
	}
	if !modified {
		return raw, nil
	}
	return json.Marshal(resp)
}

func (w *replaySyntheticNoiseInvoker061) injectSchemaNoise(spacePath string, body, raw []byte, fanout map[string]replayFanoutNoise061) ([]byte, error) {
	req, resp, err := replayDecodeRead061[space.QuerySchemaDepsReq, space.QuerySchemaDepsResp](body, raw)
	if err != nil {
		return raw, err
	}
	touchesNoise := len(req.EntityIDs) == 0 || slices.ContainsFunc(req.EntityIDs, func(eid string) bool { return strings.HasPrefix(eid, personNoise061) })
	if !touchesNoise {
		return raw, nil
	}
	for typ, noise := range fanout {
		if noise.spacePath != spacePath {
			continue
		}
		entityID := fmt.Sprintf("%s%04d", personNoise061, 0)
		resp.Facts = append(resp.Facts, domain.SignedFactRecord{
			ClaimID:   "member-" + entityID,
			Predicate: "instance_of",
			Args:      []string{entityID, typ},
			Polarity:  domain.PolarityPositive,
		})
		resp.RowsRead += noise.count
	}
	return json.Marshal(resp)
}

func (w *replaySyntheticNoiseInvoker061) injectReplayLedgerNoise(body, raw []byte, bulkCount int) ([]byte, error) {
	req, resp, err := replayDecodeRead061[server.ReplayLedgerReq, server.ReplayLedgerResp](body, raw)
	if err != nil {
		return raw, err
	}
	broad := len(req.ClaimIDs) == 0 && len(req.EntityIDs) == 0
	touchesBulk := broad ||
		slices.ContainsFunc(req.ClaimIDs, func(cid string) bool { return strings.Contains(cid, "061-bulk") }) ||
		slices.ContainsFunc(req.EntityIDs, func(eid string) bool { return strings.Contains(eid, "061-bulk") })
	if !touchesBulk {
		return raw, nil
	}
	if resp.Ledger.Claims == nil {
		resp.Ledger.Claims = make(map[string]domain.Claim)
	}
	resp.Ledger.Claims["claim-061-bulk-0000"] = spaceTestClaim("claim-061-bulk-0000", "obs-061-bulk-noise", "flagged", []string{"person:061-bulk-0000"}, domain.PolarityPositive, adminPrincipal)
	resp.RowsRead += bulkCount * 3
	return json.Marshal(resp)
}

type replayTrace061 struct {
	relayInvoker
	noise     *replaySyntheticNoiseInvoker061
	mu        sync.Mutex
	reads     []replayRead061
	wireBytes int
}

func replayDecodeRead061[Req, Resp any](body, raw []byte) (Req, Resp, error) {
	var req Req
	var resp Resp
	if err := json.Unmarshal(body, &req); err != nil {
		return req, resp, err
	}
	return req, resp, json.Unmarshal(raw, &resp)
}

func (w *replayTrace061) InvokeActor(ctx context.Context, actor, id, method string, body []byte) ([]byte, error) {
	raw, err := w.relayInvoker.InvokeActor(ctx, actor, id, method, body)
	wire := len(body) + len(raw)
	w.mu.Lock()
	w.wireBytes += wire
	w.mu.Unlock()
	if err != nil {
		return raw, err
	}
	var rec replayRead061
	switch {
	case actor == "SpaceActor" && method == schemaRead061:
		req, resp, decodeErr := replayDecodeRead061[space.QuerySchemaDepsReq, space.QuerySchemaDepsResp](body, raw)
		if decodeErr != nil {
			return nil, decodeErr
		}
		rec = replayRead061{method: method, space: id, ids: req.EntityIDs, broad: len(req.EntityIDs) == 0 || req.Limit <= 0,
			rows: resp.RowsRead, limit: req.Limit, records: len(resp.Facts), truncated: resp.Truncated, payloadBytes: wire}
		rec.trackFacts(resp.Facts)
	case actor == "SpaceActor" && method == "QuerySpace":
		req, resp, decodeErr := replayDecodeRead061[space.QuerySpaceReq, space.QuerySpaceResp](body, raw)
		if decodeErr != nil {
			return nil, decodeErr
		}
		broad := req.Kind == space.QueryRawState || req.Kind == space.QueryEvalSnapshot || req.Kind == space.QueryReplayRule ||
			resp.State != nil || resp.Snapshot != nil
		if req.Kind == space.QueryActiveClaims {
			broad = broad || !req.IncludeGroundedFacts || req.Limit <= 0
		}
		if req.Kind == space.QueryEntitySlice {
			broad = broad || req.AllowedClaimIDs == nil || req.MaxRows <= 0 || len(req.EntityIDs) == 0
		}
		rec = replayRead061{method: string(req.Kind), space: id, ids: req.EntityIDs, broad: broad, rows: resp.RowsRead, limit: req.MaxRows,
			records: len(resp.Claims) + len(resp.GroundedFacts), payloadBytes: wire}
		rec.trackIDs(req.AllowedClaimIDs...)
		rec.trackFacts(resp.GroundedFacts)
		for _, claim := range resp.Claims {
			rec.claimIDs = append(rec.claimIDs, claim.ID)
			rec.trackIDs(claim.ID)
			rec.trackIDs(claim.ArgMentionIDs...)
		}
	case actor == "SpaceActor" && method == "QueryBusinessClaims":
		req, resp, decodeErr := replayDecodeRead061[space.QuerySpaceReq, space.QuerySpaceResp](body, raw)
		if decodeErr != nil {
			return nil, decodeErr
		}
		broad := req.Kind == space.QueryRawState || req.Kind == space.QueryEvalSnapshot || req.Kind == space.QueryReplayRule ||
			resp.State != nil || resp.Snapshot != nil || req.Limit <= 0
		rec = replayRead061{method: method, space: id, ids: req.EntityIDs, broad: broad, rows: resp.RowsRead, limit: req.Limit,
			records: len(resp.Claims) + len(resp.GroundedFacts), payloadBytes: wire}
		rec.trackFacts(resp.GroundedFacts)
		for _, claim := range resp.Claims {
			rec.claimIDs = append(rec.claimIDs, claim.ID)
			rec.trackIDs(claim.ID)
			rec.trackIDs(claim.ArgMentionIDs...)
		}
	case actor == "SpaceActor" && method == "QueryReplayLedger":
		req, resp, decodeErr := replayDecodeRead061[server.ReplayLedgerReq, server.ReplayLedgerResp](body, raw)
		if decodeErr != nil {
			return nil, decodeErr
		}
		broad := req.MaxRows <= 0 || req.MaxRecords <= 0 || req.MaxPayloadBytes <= 0
		rec = replayRead061{method: method, space: id, ids: req.EntityIDs, broad: broad, rows: resp.RowsRead,
			limit: req.MaxRows, records: len(resp.Ledger.Claims) + len(resp.Ledger.Observations) + len(resp.Ledger.Mentions) + len(resp.Ledger.Tombstones),
			truncated: resp.Truncated, payloadBytes: wire}
		for claimID := range resp.Ledger.Claims {
			rec.claimIDs = append(rec.claimIDs, claimID)
		}
	case actor == "SpaceCatalogActor" && method == catalogRead061:
		req, resp, decodeErr := replayDecodeRead061[catalog.GetCatalogReq, catalog.GetCatalogResp](body, raw)
		if decodeErr != nil {
			return nil, decodeErr
		}
		rec = replayRead061{method: method, ids: req.EntityIDs, broad: !req.GenerationOnly && !req.Scoped, payloadBytes: wire}
		rec.trackCatalog(resp)
	case actor == "SpaceCatalogActor" && method == "GetEvaluationCatalogSnapshot":
		req, resp, decodeErr := replayDecodeRead061[catalog.GetCatalogReq, catalog.GetCatalogResp](body, raw)
		if decodeErr != nil {
			return nil, decodeErr
		}
		rec = replayRead061{method: catalogRead061, ids: req.EntityIDs, broad: !req.GenerationOnly && !req.Scoped, payloadBytes: wire}
		rec.trackCatalog(resp)
	default:
		return raw, nil
	}
	rec.trackIDs(rec.ids...)
	w.mu.Lock()
	w.reads = append(w.reads, rec)
	w.mu.Unlock()
	return raw, nil
}

func (w *replayTrace061) takeReads() []replayRead061 {
	w.mu.Lock()
	defer w.mu.Unlock()
	reads := w.reads
	w.reads = nil
	return reads
}

func (w *replayTrace061) takeWireBytes() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	total := w.wireBytes
	w.wireBytes = 0
	return total
}

func replayFanoutFixture061(t *testing.T) (*testAPI, *replayTrace061) {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
			t.Error(err)
		}
		if err := cluster.Close(); err != nil {
			t.Error(err)
		}
	})
	noise := newReplaySyntheticNoiseInvoker061(cluster.Invoker())
	trace := &replayTrace061{relayInvoker: noise, noise: noise}
	srv, err := server.NewServer(trace, server.Options{})
	if err != nil {
		t.Fatal(err)
	}
	api := &testAPI{cluster: cluster, handler: srv.Handler()}
	stage6Setup(t, api, fanoutDir061)
	fixture := &wikiFixture{testAPI: api}
	for _, id := range []string{fanoutType061, fanoutParent061} {
		processPublishRegister(t, fixture, id, fanoutDir061, domain.ObjectKindType, domain.VisibilityPublic)
	}
	const obs = "obs-061-person-schema"
	role := func(name, kind string) domain.RoleDef { return domain.RoleDef{Name: name, EntityKind: kind} }
	m := domain.WriteMutation{
		Observations: []domain.Observation{spaceTestObservation(obs, fanoutDir061, "Person classification and parent", adminPrincipal)},
		Mentions:     []domain.ScopedMention{spaceTestMention(fanoutRoot061, obs, "person", "Target"), spaceTestMention(fanoutType061, obs, "type", "Person"), spaceTestMention(fanoutParent061, obs, "type", "Agent")},
		Terms: []domain.TermDef{spaceTerm("type", domain.TermEntityKind, nil, false),
			spaceTerm("instance_of", domain.TermPredicate, []domain.RoleDef{role("member", "person"), role("type", "type")}, false),
			spaceTerm("subtype_of", domain.TermPredicate, []domain.RoleDef{role("child", "type"), role("parent", "type")}, false)},
		Claims: []domain.Claim{
			spaceTestClaim("claim-061-target-type", obs, "instance_of", []string{fanoutRoot061, fanoutType061}, domain.PolarityPositive, adminPrincipal),
			spaceTestClaim("claim-061-parent-type", obs, "subtype_of", []string{fanoutType061, fanoutParent061}, domain.PolarityPositive, adminPrincipal),
			spaceTestClaim("claim-061-target-flag", obs, "flagged", []string{fanoutRoot061}, domain.PolarityPositive, adminPrincipal)},
	}
	replayPersist061(t, fixture, fanoutDir061, m)
	if err := cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
	schema, err := cluster.Space(fanoutDir061).QuerySchemaDependencies(t.Context(), space.QuerySchemaDepsReq{EntityIDs: []string{fanoutRoot061, fanoutType061}, Limit: 8})
	if err != nil || schema == nil || len(schema.Facts) != 2 || schema.RowsRead != 2 || schema.Truncated {
		t.Fatalf("actor fixture must have exactly the root membership and parent postings: %+v %v", schema, err)
	}
	trace.takeReads()
	return api, trace
}

func replayGrowFanout061(t *testing.T, api *testAPI, n int) {
	t.Helper()
	const obs = "obs-061-same-type-noise"
	m := domain.WriteMutation{Observations: []domain.Observation{spaceTestObservation(obs, fanoutDir061, "Unrelated members of Person", adminPrincipal)}}
	for i := range n {
		id := fmt.Sprintf("%s%04d", personNoise061, i)
		m.Mentions = append(m.Mentions, spaceTestMention(id, obs, "person", id))
		m.Claims = append(m.Claims, spaceTestClaim("member-"+id, obs, "instance_of", []string{id, fanoutType061}, domain.PolarityPositive, adminPrincipal),
			spaceTestClaim("flag-"+id, obs, "flagged", []string{id}, domain.PolarityPositive, adminPrincipal))
	}
	replayPersist061(t, &wikiFixture{testAPI: api}, fanoutDir061, m)
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
}

func replayEval061(t *testing.T, api *testAPI, trace *replayTrace061, extra map[string]any) (v2EvalEnvelope, replayCost061, []replayRead061) {
	t.Helper()
	budget := map[string]any{"max_hops": 2}
	for k, v := range extra {
		budget[k] = v
	}
	trace.takeReads()
	raw := v2Call(t, api, http.MethodPost, "/api/v1/eval", adminHeaders(), v2EvalReq("ROOTS", fanoutDir061, []string{fanoutRoot061}, budget), http.StatusOK)
	reads := trace.takeReads()
	return stage6Decode[v2EvalEnvelope](t, raw), stage6Decode[replayCost061](t, rawJSONObject(t, raw)["cost_metrics"]), reads
}

func requireSchemaPhase061(t *testing.T, api *testAPI, reads []replayRead061, invariant string) {
	t.Helper()
	if !slices.ContainsFunc(reads, func(r replayRead061) bool { return r.method == schemaRead061 }) {
		t.Fatalf("schema phase read missing: %s", invariant)
	}
}

func testReplayFanout061(t *testing.T) {
	api, trace := replayFanoutFixture061(t)
	_, small, smallReads := replayEval061(t, api, trace, nil)
	smallType := replayReadTypeCatalog061(t, trace)
	// Fast O(1) complexity proof against 1,024 synthetic same-type noise members
	// through the real HTTP -> EvalCoordinator -> spy ActorInvoker seam.
	trace.noise.addFanoutNoise(fanoutDir061, fanoutType061, 1024)
	t.Run("scoped_type_reply_exposes_unrelated_postings", func(t *testing.T) {
		largeType := replayReadTypeCatalog061(t, trace)
		if smallType.broad || largeType.broad || smallType.catalogKeys != 1 || largeType.catalogKeys != 1 ||
			smallType.catalogPostings != 2 || largeType.catalogPostings != smallType.catalogPostings+1024 {
			t.Fatalf("type-key control must ship all noise memberships under one scoped key: small=%+v large=%+v", smallType, largeType)
		}
		if err := replayReadScope061([]replayRead061{smallType}); err != nil {
			t.Fatalf("small type-key control has only the two legitimate postings: %v", err)
		}
		if err := replayReadScope061([]replayRead061{largeType}); err == nil || !strings.Contains(err.Error(), personNoise061) {
			t.Fatalf("scope oracle must reject unrelated Person postings from a real one-key reply: %v", err)
		}
	})
	t.Run("rooted_eval_preserves_scope_and_cost", func(t *testing.T) {
		assertReplayFanoutEval061(t, api, trace, small, smallReads)
	})
	// Small-dataset real full-stack E2E wiring smoke test (real SpaceActor + Outbox + SpaceCatalogActor).
	t.Run("full_stack_wiring_smoke", func(t *testing.T) {
		trace.noise.reset()
		replayGrowFanout061(t, api, 8)
		e2eType := replayReadTypeCatalog061(t, trace)
		if e2eType.catalogPostings != smallType.catalogPostings+8 {
			t.Fatalf("full-stack type-key control missing persisted noise postings: small=%+v e2e=%+v", smallType, e2eType)
		}
		assertReplayFanoutEval061(t, api, trace, small, smallReads)
	})
}

func replayReadTypeCatalog061(t *testing.T, trace *replayTrace061) replayRead061 {
	t.Helper()
	body, err := json.Marshal(catalog.GetCatalogReq{Scoped: true, EntityIDs: []string{fanoutType061}})
	if err != nil {
		t.Fatal(err)
	}
	trace.takeReads()
	if _, err := trace.InvokeActor(t.Context(), "SpaceCatalogActor", "global", catalogRead061, body); err != nil {
		t.Fatal(err)
	}
	reads := trace.takeReads()
	if len(reads) != 1 || !slices.Equal(reads[0].ids, []string{fanoutType061}) {
		t.Fatalf("negative control must make one type-key lookup: %+v", reads)
	}
	return reads[0]
}

func assertReplayFanoutEval061(t *testing.T, api *testAPI, trace *replayTrace061, small replayCost061, smallReads []replayRead061) {
	t.Helper()
	large, wide, bigReads := replayEval061(t, api, trace, nil)
	requireSchemaPhase061(t, api, bigReads, "derive type and supertype without scanning same-type people")
	snap := stage6Snapshot(t, large)
	for _, key := range []string{`flagged("person:061-root")`, `instance_of("person:061-root","type:Person")`, `subtype_of("type:Person","type:Agent")`} {
		stage6AssertGrounded(t, snap, key, domain.StatusSupported, "obs-061-person-schema")
	}
	if bytes, err := json.Marshal(snap); err != nil || strings.Contains(string(bytes), personNoise061) {
		t.Fatalf("evaluation escaped the selected entity's scope: %v", err)
	}
	assertReplayReads061(t, smallReads, small)
	assertReplayReads061(t, bigReads, wide)
	if wide.RowsRead != small.RowsRead || wide.SchemaRowsRead != small.SchemaRowsRead {
		t.Fatalf("growing from 1 to 1025 Person members changed read cost: small=%+v large=%+v", small, wide)
	}
}

func assertReplayReads061(t *testing.T, reads []replayRead061, cost replayCost061) {
	t.Helper()
	if err := replayReadScope061(reads); err != nil {
		t.Fatal(err)
	}
	phaseOne := false
	schemaRows, total := 0, 0
	var schemaIDs []string
	for _, r := range reads {
		switch r.method {
		case schemaRead061:
			if !phaseOne {
				t.Fatalf("schema read preceded rooted business read: %+v", reads)
			}
			schemaRows += r.rows
			schemaIDs = append(schemaIDs, r.ids...)
		case string(space.QueryEntitySlice):
			phaseOne = phaseOne || slices.Contains(r.ids, fanoutRoot061)
			if slices.Contains(r.ids, fanoutType061) || slices.Contains(r.ids, fanoutParent061) {
				t.Fatalf("type targets entered the business traversal: %+v", r)
			}
		}
		total += r.meteredRows()
	}
	if !slices.Contains(schemaIDs, fanoutRoot061) || !slices.Contains(schemaIDs, fanoutType061) || schemaRows != 2 || cost.SchemaRowsRead != schemaRows ||
		cost.RowsRead < total || cost.RowsRead > 64 {
		t.Fatalf("unexpected bounded read accounting: wire rows=%d schema rows=%d, metrics=%+v, reads=%+v", total, schemaRows, cost, reads)
	}
}

func testReplayBudget061(t *testing.T) {
	api, trace := replayFanoutFixture061(t)
	tight, tc, reads := replayEval061(t, api, trace, map[string]any{"max_schema_rows_read": 1})
	roomy, rc, roomyReads := replayEval061(t, api, trace, map[string]any{"max_schema_rows_read": 8})
	requireSchemaPhase061(t, api, roomyReads, "charge schema reads against the budget and never publish a truncated result")
	if tight.Status != domain.EvalIncompleteBudgetExceeded || tight.Publishable || tight.Manifest.Complete || !tight.Usage.Truncated ||
		tight.Usage.TruncationReason != "max_schema_rows_read" || tc.SchemaRowsRead > 1 {
		t.Fatalf("schema budget must stop a non-publishable read, got %+v, cost %+v, wire %+v", tight, tc, reads)
	}
	stage6Snapshot(t, roomy)
	assertReplayReads061(t, roomyReads, rc)
}

func testReplaySharedRecordBudget061(t *testing.T) {
	api, trace := replayFanoutFixture061(t)
	tight, tightCost, tightReads := replayEval061(t, api, trace, map[string]any{"max_facts_read": 2, "max_schema_rows_read": 8})
	roomy, roomyCost, roomyReads := replayEval061(t, api, trace, map[string]any{"max_facts_read": 8, "max_schema_rows_read": 8})
	requireSchemaPhase061(t, api, roomyReads, "phase two must use only the remaining shared fact budget")
	if tight.Status != domain.EvalIncompleteBudgetExceeded || tight.Publishable || tight.Manifest.Complete || !tight.Usage.Truncated {
		t.Fatalf("shared fact budget must return a truncated, non-publishable result: %+v", tight)
	}
	assertReplaySharedAllowance061(t, tightReads, tightCost, 2)
	stage6Snapshot(t, roomy)
	claims := assertReplaySharedAllowance061(t, roomyReads, roomyCost, 8)
	slices.Sort(claims)
	if !slices.Equal(claims, []string{"claim-061-parent-type", "claim-061-target-type"}) {
		t.Fatalf("roomy budget must read both dependencies: %v", claims)
	}
}

func assertReplaySharedAllowance061(t *testing.T, reads []replayRead061, cost replayCost061, maxFacts int) []string {
	t.Helper()
	if err := replayReadScope061(reads); err != nil {
		t.Fatal(err)
	}
	business := make(map[string]bool)
	var schemaClaims []string
	var schemaRows int
	for _, r := range reads {
		switch r.method {
		case string(space.QueryEntitySlice):
			for _, id := range r.claimIDs {
				business[id] = true
			}
		case schemaRead061:
			remaining := maxFacts - len(business) - len(schemaClaims)
			if len(business) != 1 || !business["claim-061-target-flag"] || r.limit > remaining || r.rows > remaining || r.records > r.limit {
				t.Fatalf("schema read must follow one business record and use at most %d remaining records: %+v; wire=%+v", remaining, r, reads)
			}
			schemaRows += r.rows
			schemaClaims = append(schemaClaims, r.claimIDs...)
		}
	}
	if len(business) != 1 || !business["claim-061-target-flag"] || len(business)+schemaRows > maxFacts || cost.SchemaRowsRead != schemaRows {
		t.Fatalf("shared budget %d: business=%v schema rows=%d metrics=%+v wire=%+v", maxFacts, business, schemaRows, cost, reads)
	}
	return schemaClaims
}

func TestProcessReplayAPI_Adversarial(t *testing.T) {
	// Probe 1 (Sibling Entrypoints): diff_upgrade_and_replay_agree_on_frozen_binding.
	// Probe 2 (Key/Quota Collision): sixteen_guard_combinations, schema_budget_exhaustion, and shared_record_budget.
	// Probe 3 (Independent Oracles): contested_completion checks independent observations; external_miss_with_lagging_watermark varies only coverage.
	// Probe 4 (Fault-Rollback Purity): missing_dependency_does_not_alter_stored_state checks ledger, pinned manifest, and retry.
	// Probe 5 (Zero-Bypass External Seam): permission_redaction checks the authenticated HTTP bytes for private canaries.
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"diff_upgrade_and_replay_agree_on_frozen_binding", testReplaySibling061},
		{"sixteen_guard_combinations", testReplayCompetition061},
		{"contested_completion", testReplayContested061},
		{"external_miss_with_lagging_watermark", testReplayExternalMiss061},
		{"missing_dependency_does_not_alter_stored_state", testReplayMissingDependency061},
		{"permission_redaction", testReplayRedaction061},
		{"schema_budget_exhaustion", testReplayBudget061},
		{"shared_record_budget", testReplaySharedRecordBudget061},
		{"schema_physical_scan_budget", testReplaySchemaPhysicalBudget061},
		{"imported_schema_parent_without_fanout", testReplayImportedSchemaParent061},
		{"explicit_type_root_without_member_fanout", testReplayExplicitTypeRoot061},
		{"directory_phase_one_excludes_schema", testReplayDirectoryPhaseOne061},
		{"persistent_phase_one_business_page_parity", testReplayPersistentBusinessPage061},
		{"schema_wire_payload_budget", testReplaySchemaWirePayload061},
		{"negative_schema_budget_rejected", testReplayNegativeSchemaBudget061},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func testReplaySibling061(t *testing.T) {
	f := newProcessPublishFixture(t)
	manifest := replayPublish061(t, f, leasingMarkdown)
	replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)
	applyProcessPublishRules(t, f, "/", nil, processPublishRule(leasingGuard, leasingV2Clause, "/", 2, domain.VisibilityPublic))
	target := manifest.Clone()
	target.Version, target.RuleVersions[leasingGuard] = 2, 2
	for i := range target.ExecutableDefinitions {
		d := &target.ExecutableDefinitions[i]
		if d.DefinitionID == leasingGuard {
			d.Version = 2
			if d.Rule == nil {
				d.Clause = leasingV2Clause
			} else {
				d.Rule.Version, d.Rule.MangleClause = 2, leasingV2Clause
			}
		}
	}
	target, err := domain.BuildSemanticManifest(target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.cluster.Catalog().RegisterManifest(t.Context(), catalog.RegisterManifestReq{Manifest: target}); err != nil {
		t.Fatal(err)
	}
	requireFrozenProcessRule(t, target, leasingGuard, 2, leasingV2Clause)
	cut := replayCut061(t, f, leasingSpace)
	snap := replaySnapshot061(t, f, manifest, "snapshot-061-sibling", replayReported, map[string]uint64{leasingSpace: cut})
	body, err := json.Marshal(map[string]any{"target_def_version": 2, "effective_at": replayBusiness, "known_at": replayReported})
	if err != nil {
		t.Fatal(err)
	}
	siblingStatus, siblingRaw := processPublishRaw(t, f, http.MethodPost, processPublishDiffPath(leasingInstance), adminHeaders(), string(body))
	if siblingStatus != http.StatusOK {
		t.Fatalf("diff-upgrade control returned %d: %s", siblingStatus, siblingRaw)
	}
	sibling := stage6Decode[processPublishDiffView](t, siblingRaw)
	if sibling.Replay.Pinned == nil || sibling.Replay.Pinned.State != "viewed" || sibling.Replay.Target == nil || sibling.Replay.Target.State != "pending" {
		t.Fatalf("sibling control did not distinguish the pinned guard from the live guard: %s", siblingRaw)
	}
	status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{replayBusiness, replayReported, snap.SnapshotID, "state"})
	requireReplay061(t, f, leasingInstance, status, "replay must keep the same pinned definition as diff-upgrade")
	got := replayOK061(t, status, raw)
	if got.State != sibling.Replay.Pinned.State || got.State == sibling.Replay.Target.State {
		t.Fatalf("pinned binding changed across HTTP entrypoints: %s", raw)
	}
	assertReplayProjection061(t, got.Projections, "view", leasingInstance, leasingEvent, "pending", "viewed", replayRoom)
}

func testReplayRedaction061(t *testing.T) {
	f := newProcessPublishFixture(t)
	manifest := replayBooking061(t, f)
	replayViewing061(t, f, "/vault", domain.VisibilityPrivate)
	snap := replaySnapshot061(t, f, manifest, "snapshot-061-redacted", replayReported, map[string]uint64{leasingSpace: replayCut061(t, f, leasingSpace), "/vault": replayCut061(t, f, "/vault")})
	adminCat, _ := fetchCatalog(t, f.testAPI, adminHeaders())
	aliceCat, _ := fetchCatalog(t, f.testAPI, wikiEditor)
	if adminCat.Catalog.EntityRegistry[leasingEvent].OwnerSpacePath != "/vault" || aliceCat.Catalog.EntityRegistry[leasingEvent].EntityID != "" ||
		aliceCat.Catalog.EntityRegistry[leasingInstance].EntityID != leasingInstance {
		t.Fatal("fixture must hide the viewing evidence while exposing the instance to Alice")
	}
	req := replayRequest061{replayBusiness, replayReported, snap.SnapshotID, "state"}
	fullStatus, fullRaw := replayPost061(t, f, leasingInstance, adminHeaders(), req)
	limitedStatus, limitedRaw := replayPost061(t, f, leasingInstance, wikiEditor, req)
	requireReplay061(t, f, leasingInstance, limitedStatus, "trim unreadable evidence and report incomplete coverage, never withdrawal")
	full := replayOK061(t, fullStatus, fullRaw)
	limited := replayOK061(t, limitedStatus, limitedRaw)
	if full.State != "viewed" || full.CoverageProof == nil || !full.CoverageProof.Complete() {
		t.Fatalf("authorized control failed: %s", fullRaw)
	}
	assertReplayProjection061(t, full.Projections, "view", leasingInstance, leasingEvent, "pending_viewing", "viewed", replayRoom)
	if limited.State != "pending_viewing" || limited.CoverageProof == nil || limited.CoverageProof.PermissionsComplete || limited.InputCoverage == nil ||
		limited.InputCoverage.Complete || limited.InputCoverage.Outcome != domain.CoverageOutcomeInsufficientCoverage {
		t.Fatalf("redaction lost the explicit insufficient coverage outcome: %s", limitedRaw)
	}
	for _, canary := range []string{leasingEvent, replayViewObs, replayRoom, "/vault", string(domain.StatusWithdrawn)} {
		if bytes.Contains(limitedRaw, []byte(canary)) {
			t.Fatalf("restricted response included %q: %s", canary, limitedRaw)
		}
	}
}

func testReplayContested061(t *testing.T) {
	f := newProcessPublishFixture(t)
	manifest := replayPublish061(t, f, leasingMarkdown)
	replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)
	const denialObs, denialClaim = "obs-061-customer-denial", "claim-061-customer-denial"
	denial := spaceTestObservation(denialObs, leasingSpace, "Customer disputes the reported viewing", adminPrincipal)
	ledger := replayPersist061(t, f, leasingSpace, domain.WriteMutation{Observations: []domain.Observation{denial},
		Claims: []domain.Claim{replayRoomClaim061(denialClaim, denialObs, leasingEvent, "301", domain.PolarityNegative)}})
	replayTimestamp061(t, f, leasingSpace, ledger, denialObs, replayBusiness, replayReported)
	if ledger.Claims[replayRoom].Polarity != domain.PolarityPositive || ledger.Observations[replayViewObs].SourceID == ledger.Observations[denialObs].SourceID {
		t.Fatal("fixture must contain independent support and denial")
	}
	snap := replaySnapshot061(t, f, manifest, "snapshot-061-contested", replayReported, map[string]uint64{leasingSpace: replayCut061(t, f, leasingSpace)})
	status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{replayBusiness, replayReported, snap.SnapshotID, "state"})
	requireReplay061(t, f, leasingInstance, status, "opposing completion evidence must be contested, never advance")
	got := replayOK061(t, status, raw)
	obs := slices.Collect(func(yield func(string) bool) {
		for _, id := range got.DisputedRootObsIDs {
			if !yield(stage6ObservationID(id)) {
				return
			}
		}
	})
	slices.Sort(obs)
	if got.GuardTruth["view"] != domain.GuardContested || got.State != "pending" || len(got.Projections) != 0 || got.Conflict ||
		!slices.Equal(obs, []string{denialObs, replayViewObs}) || got.CoverageProof == nil || !got.CoverageProof.Complete() {
		t.Fatalf("opposing completion evidence did not suspend with both dispute roots: %s", raw)
	}
}

func testReplayExternalMiss061(t *testing.T) {
	f := newProcessPublishFixture(t)
	manifest := replayPublish061(t, f, `[[process_meta:process_def:leasing|Leasing]]
[[state:pending*initial|Pending]]
[[state:fallback_done*terminal|Fallback]]
[[state:viewed*terminal|Viewed]]
[[transition:fallback(pending->fallback_done)@on:type:Viewing|Fallback]]
[[transition:view(pending->viewed)@on:type:Viewing#guard:eligible_viewing|View]]`)
	requireFrozenProcessRule(t, manifest, leasingGuard, 1, leasingV1Clause)
	processPublishRegister(t, f, leasingEvent, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
	m := domain.WriteMutation{Terms: processPublishReplayBaseTerms()}
	appendProcessPublishReplayEvent(&m, leasingSpace, replayViewObs, leasingEvent, leasingInstance, leasingType, replayBusiness, nil, nil)
	ledger := replayPersist061(t, f, leasingSpace, m)
	replayTimestamp061(t, f, leasingSpace, ledger, replayViewObs, replayBusiness, replayReported)
	for _, c := range ledger.Claims {
		if c.Predicate == "room" && slices.Contains(c.ArgMentionIDs, leasingEvent) {
			t.Fatal("fixture must have a known viewing without the room fact required by the frozen guard")
		}
	}
	cut := replayCut061(t, f, leasingSpace)
	cuts := map[string]uint64{leasingSpace: cut}
	complete := replaySnapshot061(t, f, manifest, "snapshot-061-external-complete", replayReported, cuts)
	proof := complete.Coverage
	proof.SourceWatermarks = map[string]uint64{leasingSpace: cut - 1}
	lagging := replaySnapshotWithCoverage061(t, f, manifest, "snapshot-061-external-lagging", replayReported, cuts, proof)
	for _, tc := range []struct {
		name string
		snap domain.VerifiedSnapshot
		want domain.GuardTruth
	}{
		{"lagging_holds_both", lagging, domain.GuardUnknown},
		{"complete_advances_fallback", complete, domain.GuardFalse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{replayBusiness, replayReported, tc.snap.SnapshotID, "state"})
			requireReplay061(t, f, leasingInstance, status, "an external guard miss is unknown until the relevant source watermark reaches the cut")
			got := replayOK061(t, status, raw)
			wantTruth := map[string]domain.GuardTruth{"fallback": domain.GuardTrue, "view": tc.want}
			if got.Conflict || !reflect.DeepEqual(got.GuardTruth, wantTruth) || got.CoverageProof == nil || !reflect.DeepEqual(*got.CoverageProof, tc.snap.Coverage) {
				t.Fatalf("external miss must reflect the selected proof: want guards %v, got %s", wantTruth, raw)
			}
			if tc.want == domain.GuardUnknown {
				slices.Sort(got.HeldCandidates)
				if got.State != "pending" || len(got.Projections) != 0 || !slices.Equal(got.HeldCandidates, []string{"fallback", "view"}) ||
					got.InputCoverage == nil || got.InputCoverage.Complete || got.InputCoverage.Outcome != domain.CoverageOutcomeInsufficientCoverage {
					t.Fatalf("the uncovered miss must suspend both candidates without advancing: %s", raw)
				}
				return
			}
			if got.State != "fallback_done" || len(got.Projections) != 1 || len(got.HeldCandidates) != 0 {
				t.Fatalf("the covered miss must let only the fallback advance: %s", raw)
			}
			assertReplayProjection061(t, got.Projections, "fallback", leasingInstance, leasingEvent, "pending", "fallback_done", replayViewObs+"-part")
		})
	}
}

type replayMatrixCase061 struct {
	left, right domain.GuardTruth
	outcome     string
}

func testReplayCompetition061(t *testing.T) {
	const yes, no, unknown, contested = domain.GuardTrue, domain.GuardFalse, domain.GuardUnknown, domain.GuardContested
	cases := []replayMatrixCase061{
		{yes, yes, "conflict"}, {yes, no, "left"}, {yes, unknown, "held"}, {yes, contested, "held"},
		{no, yes, "right"}, {no, no, "idle"}, {no, unknown, "idle"}, {no, contested, "idle"},
		{unknown, yes, "held"}, {unknown, no, "idle"}, {unknown, unknown, "idle"}, {unknown, contested, "idle"},
		{contested, yes, "held"}, {contested, no, "idle"}, {contested, unknown, "idle"}, {contested, contested, "idle"},
	}
	f := newProcessPublishFixture(t)
	manifest := replayMatrixManifest061(t, f)
	m := domain.WriteMutation{Terms: append(processPublishReplayBaseTerms(), processPublishRoleTerm("string", "person"))}
	for i, tc := range cases {
		replayMatrixSeed061(t, f, &m, i, tc)
	}
	ledger := replayPersist061(t, f, leasingSpace, m)
	if len(ledger.Observations) < len(cases) {
		t.Fatal("guard cases were not separately recorded")
	}
	snap := replaySnapshot061(t, f, manifest, "snapshot-061-guard-matrix", replayReported, map[string]uint64{leasingSpace: replayCut061(t, f, leasingSpace)})
	req := replayRequest061{replayBusiness, replayReported, snap.SnapshotID, "state"}
	for i, tc := range cases {
		t.Run(string(tc.left)+"_"+string(tc.right), func(t *testing.T) {
			instance := fmt.Sprintf("process:061-case-%02d", i)
			status, raw := replayPost061(t, f, instance, adminHeaders(), req)
			requireReplay061(t, f, instance, status, "preserve all four guard values and hold competing unknown or contested branches")
			got := replayOK061(t, status, raw)
			assertReplayMatrix061(t, got, tc, instance, fmt.Sprintf("event:061-case-%02d", i))
		})
	}
}

func replayMatrixManifest061(t *testing.T, f *wikiFixture) domain.SemanticManifest {
	t.Helper()
	processPublishRegister(t, f, "type:Person", leasingSpace, domain.ObjectKindType, domain.VisibilityPublic)
	f.publish(t, "type:Person", 0, "[[type_meta:type:Person|Person]]")
	seedLeasingGuard(t, f)
	roles := []domain.RoleDef{{Name: "event", EntityKind: "event"}}
	terms := []domain.TermDef{spaceTerm("approved", domain.TermPredicate, roles, false),
		spaceTerm("left_eligible", domain.TermPredicate, roles, false), spaceTerm("right_eligible", domain.TermPredicate, roles, false)}
	applyProcessPublishRules(t, f, leasingSpace, terms,
		processPublishRule("left_eligible", "left_eligible(E) :- approved(E).", leasingSpace, 1, domain.VisibilityPublic),
		processPublishRule("right_eligible", "right_eligible(E) :- approved(E).", leasingSpace, 1, domain.VisibilityPublic))
	f.publish(t, leasingDef, 0, `[[process_meta:process_def:leasing|Leasing]]
[[role:left->type:Person|Left reviewer]]
[[role:right->type:Person|Right reviewer]]
[[state:pending*initial|Pending]]
[[state:accepted_left*terminal|Left accepted]]
[[state:accepted_right*terminal|Right accepted]]
[[transition:left(pending->accepted_left)@on:type:Viewing#match:left#guard:left_eligible|Left]]
[[transition:right(pending->accepted_right)@on:type:Viewing#match:right#guard:right_eligible|Right]]`)
	f.publish(t, leasingInstance, 0, leasingBinding)
	return replayManifest061(t, f, 1)
}

func replayMatrixSeed061(t *testing.T, f *wikiFixture, m *domain.WriteMutation, i int, tc replayMatrixCase061) {
	t.Helper()
	instance, event := fmt.Sprintf("process:061-case-%02d", i), fmt.Sprintf("event:061-case-%02d", i)
	obs := fmt.Sprintf("obs-061-case-%02d", i)
	actor, other := fmt.Sprintf("person:061-reviewer-%02d", i), fmt.Sprintf("person:061-other-%02d", i)
	processPublishRegister(t, f, instance, leasingSpace, domain.ObjectKindProcessInstance, domain.VisibilityPublic)
	f.publish(t, instance, 0, leasingBinding)
	processPublishRegister(t, f, event, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
	mentions := []domain.ScopedMention{spaceTestMention(actor, obs, "person", actor), spaceTestMention(other, obs, "person", other)}
	var claims []domain.Claim
	for _, branch := range []struct {
		role  string
		truth domain.GuardTruth
	}{{"left", tc.left}, {"right", tc.right}} {
		addRole := func(suffix, subject, object string, polarity domain.Polarity) domain.Claim {
			claim := spaceTestClaim(obs+"-"+branch.role+"-"+suffix, obs, "role", []string{subject, branch.role, object}, polarity, adminPrincipal)
			claim.ScalarArgIndexes = []int{1}
			return claim
		}
		claims = append(claims, addRole("expected", instance, actor, domain.PolarityPositive))
		switch branch.truth {
		case domain.GuardTrue:
			claims = append(claims, addRole("event", event, actor, domain.PolarityPositive))
		case domain.GuardFalse:
			claims = append(claims, addRole("event", event, other, domain.PolarityPositive))
		case domain.GuardContested:
			claims = append(claims, addRole("event", event, actor, domain.PolarityPositive))
			denial := addRole("denial", event, actor, domain.PolarityNegative)
			denial.ObsID = denial.ID + "-obs"
			m.Observations = append(m.Observations, spaceTestObservation(denial.ObsID, leasingSpace, "Independent denial", adminPrincipal))
			m.Claims = append(m.Claims, denial)
		}
	}
	claims = append(claims,
		spaceTestClaim(obs+"-approved-left", obs, "approved", []string{event}, domain.PolarityPositive, adminPrincipal),
		spaceTestClaim(obs+"-approved-right", obs, "approved", []string{event}, domain.PolarityPositive, adminPrincipal))
	appendProcessPublishReplayEvent(m, leasingSpace, obs, event, instance, leasingType, replayBusiness, mentions, claims)
}

func assertReplayMatrix061(t *testing.T, got replayResponse061, tc replayMatrixCase061, instance, event string) {
	t.Helper()
	if !reflect.DeepEqual(got.GuardTruth, map[string]domain.GuardTruth{"left": tc.left, "right": tc.right}) || got.Conflict != (tc.outcome == "conflict") ||
		got.CoverageProof == nil || !got.CoverageProof.Complete() {
		t.Fatalf("wrong guard values, conflict, or coverage for %s/%s: %+v", tc.left, tc.right, got)
	}
	var held []string
	if tc.outcome == "held" {
		held = []string{"left", "right"}
	}
	slices.Sort(got.HeldCandidates)
	if !slices.Equal(got.HeldCandidates, held) {
		t.Fatalf("held candidates=%v, want %v", got.HeldCandidates, held)
	}
	if tc.outcome == "left" || tc.outcome == "right" {
		if got.State != "accepted_"+tc.outcome || len(got.Projections) != 1 || got.Projections[0].RuleID != tc.outcome ||
			got.Projections[0].EventID != event || got.Projections[0].InstanceID != instance || got.Projections[0].NextStateID != got.State {
			t.Fatalf("winner must belong to this exact instance and event: %+v", got)
		}
	} else if got.State != "pending" || len(got.Projections) > 0 {
		t.Fatalf("case %s unexpectedly advanced: %+v", tc.outcome, got)
	}
}

func replayBackingRows061(ledger domain.SpaceLedger) int {
	return len(ledger.Claims) + len(ledger.Observations) + len(ledger.Mentions) + len(ledger.MentionLinks) + len(ledger.Tombstones)
}

type replayEvidenceStats061 struct {
	calls        int
	rows         int
	records      int
	payloadBytes int
	overLimit    bool
}

func replayEvidenceReads061(reads []replayRead061) replayEvidenceStats061 {
	var stats replayEvidenceStats061
	for _, read := range reads {
		if read.method != "QueryReplayLedger" {
			continue
		}
		stats.calls++
		stats.rows += read.rows
		stats.records += read.records
		stats.payloadBytes += read.payloadBytes
		if read.limit <= 0 || read.rows > read.limit {
			stats.overLimit = true
		}
	}
	return stats
}

func replayReadSummary061(reads []replayRead061) []string {
	out := make([]string, 0, len(reads))
	for _, read := range reads {
		out = append(out, fmt.Sprintf("%s(%s) rows=%d records=%d payload=%d", read.method, read.space, read.rows, read.records, read.payloadBytes))
	}
	return out
}

func replayReadShape061(reads []replayRead061) []replayRead061 {
	out := make([]replayRead061, len(reads))
	for i, read := range reads {
		read.payloadBytes = 0
		out[i] = read
	}
	return out
}

func replayReadVolumeInvariant061(
	t *testing.T,
	small, large replayCost061,
	smallReads, largeReads []replayRead061,
	label string,
) {
	t.Helper()
	if small.RowsRead != large.RowsRead || small.SchemaRowsRead != large.SchemaRowsRead {
		t.Fatalf("%s read volume changed: small=%+v large=%+v smallReads=%v largeReads=%v",
			label, small, large, replayReadSummary061(smallReads), replayReadSummary061(largeReads))
	}
	if !reflect.DeepEqual(replayReadShape061(smallReads), replayReadShape061(largeReads)) {
		t.Fatalf("%s read shape changed with unrelated members: smallReads=%v largeReads=%v",
			label, replayReadSummary061(smallReads), replayReadSummary061(largeReads))
	}
	for i := range smallReads {
		if diff := largeReads[i].payloadBytes - smallReads[i].payloadBytes; diff < -4 || diff > 4 {
			t.Fatalf("%s read payload grew beyond epoch metadata digits: small=%v large=%v",
				label, replayReadSummary061(smallReads), replayReadSummary061(largeReads))
		}
	}
}

func replayProjection061(projections []domain.TransitionProjection, eventID, ruleID string) (domain.TransitionProjection, bool) {
	for _, projection := range projections {
		if projection.EventID == eventID && projection.RuleID == ruleID {
			return projection, true
		}
	}
	return domain.TransitionProjection{}, false
}

func replayRecordBulkNoise061(t *testing.T, f *wikiFixture, n int) {
	t.Helper()
	const obs = "obs-061-bulk-noise"
	m := domain.WriteMutation{Observations: []domain.Observation{spaceTestObservation(obs, leasingSpace, "Unrelated bulk evidence", adminPrincipal)}}
	claimIDs := make([]string, 0, n)
	for i := range n {
		entity := fmt.Sprintf("person:061-bulk-%04d", i)
		claimID := fmt.Sprintf("claim-061-bulk-%04d", i)
		m.Mentions = append(m.Mentions, spaceTestMention(entity, obs, "person", entity))
		m.Claims = append(m.Claims, spaceTestClaim(claimID, obs, "flagged", []string{entity}, domain.PolarityPositive, adminPrincipal))
		claimIDs = append(claimIDs, claimID)
	}
	replayPersist061(t, f, leasingSpace, m)
	tombstones := domain.WriteMutation{}
	for i, claimID := range claimIDs {
		tombstones.Tombstones = append(tombstones.Tombstones, domain.Tombstone{
			ID:         fmt.Sprintf("tomb-061-bulk-%04d", i),
			TargetID:   claimID,
			TargetKind: domain.TargetClaim,
			Reason:     "unrelated withdrawal",
			Author:     adminPrincipal,
		})
	}
	replayPersist061(t, f, leasingSpace, tombstones)
}

type replayLedgerBudget061 struct {
	relayInvoker
	maxRows   int
	calls     int
	overLimit bool
}

func (w *replayLedgerBudget061) InvokeActor(ctx context.Context, actor, id, method string, body []byte) ([]byte, error) {
	if actor != "SpaceActor" || method != "QueryReplayLedger" {
		return w.relayInvoker.InvokeActor(ctx, actor, id, method, body)
	}
	var req server.ReplayLedgerReq
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	req.MaxRows = w.maxRows
	req.MaxRecords = w.maxRows
	forwarded, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	raw, err := w.relayInvoker.InvokeActor(ctx, actor, id, method, forwarded)
	if err != nil {
		return raw, err
	}
	var resp server.ReplayLedgerResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	w.calls++
	if resp.RowsRead > w.maxRows {
		w.overLimit = true
	}
	return raw, nil
}

func testReplayLedgerBounded061(t *testing.T) {
	f := newProcessPublishFixture(t)
	replayBooking061(t, f)
	replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)
	if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
	baselineRows := replayBackingRows061(f.ledger(t, leasingSpace))
	baseHandler := f.handler
	noise := newReplaySyntheticNoiseInvoker061(f.cluster.Invoker())
	trace := &replayTrace061{relayInvoker: noise, noise: noise}
	srv, err := server.NewServer(trace, server.Options{CollabStore: f.store})
	if err != nil {
		t.Fatal(err)
	}
	f.handler = srv.Handler()
	req := replayRequest061{replayBusiness, replayReported, "", "state"}
	status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), req)
	baseline := replayOK061(t, status, raw)
	baselineReads := trace.takeReads()
	baselineWire := trace.takeWireBytes()
	baselineEvidence := replayEvidenceReads061(baselineReads)
	if baseline.State != "viewed" || baselineEvidence.calls == 0 || baselineEvidence.overLimit || baselineEvidence.rows <= 0 || baselineEvidence.payloadBytes <= 0 {
		t.Fatalf("baseline replay must select bounded evidence: state=%s evidence=%+v reads=%+v", baseline.State, baselineEvidence, baselineReads)
	}
	if err := replayReadScope061(baselineReads); err != nil {
		t.Fatal(err)
	}
	assertReplayProjection061(t, baseline.Projections, "view", leasingInstance, leasingEvent, "pending_viewing", "viewed", replayRoom)

	// Fast O(1) complexity proof against 1,024 synthetic unrelated claims + mentions + tombstones
	// (+3,072 backing rows) through the real HTTP -> processReplayHandler -> spy seam.
	noise.addLedgerBulkNoise(leasingSpace, 1024)
	grownRows := baselineRows + noise.syntheticLedgerRows(leasingSpace)
	if grownRows < baselineRows+2048 {
		t.Fatalf("fixture did not grow backing rows by at least 2048: before=%d after=%d", baselineRows, grownRows)
	}
	status, raw = replayPost061(t, f, leasingInstance, adminHeaders(), req)
	grown := replayOK061(t, status, raw)
	grownReads := trace.takeReads()
	grownWire := trace.takeWireBytes()
	grownEvidence := replayEvidenceReads061(grownReads)
	if grown.State != "viewed" || !reflect.DeepEqual(grown.Projections, baseline.Projections) {
		t.Fatalf("unrelated growth changed replay: %s", raw)
	}
	if grownEvidence != baselineEvidence || grownWire != baselineWire {
		t.Fatalf("unrelated growth changed selected evidence reads or wire bytes: baseline=%+v/%d grown=%+v/%d baselineReads=%v grownReads=%v",
			baselineEvidence, baselineWire, grownEvidence, grownWire, replayReadSummary061(baselineReads), replayReadSummary061(grownReads))
	}
	if err := replayReadScope061(grownReads); err != nil {
		t.Fatal(err)
	}
	for _, canary := range []string{"061-bulk", personNoise061, replayNoise061} {
		if bytes.Contains(raw, []byte(canary)) {
			t.Fatalf("replay response leaked unrelated evidence %q: %s", canary, raw)
		}
	}
	if baseline.CostMetrics == nil || grown.CostMetrics == nil || grown.CostMetrics.RowsRead != baseline.CostMetrics.RowsRead ||
		grown.CostMetrics.PayloadBytes != baseline.CostMetrics.PayloadBytes {
		t.Fatalf("unrelated growth changed CostMetrics: baseline=%+v grown=%+v", baseline.CostMetrics, grown.CostMetrics)
	}
	if grown.CostMetrics.PayloadBytes < grownEvidence.payloadBytes {
		t.Fatalf("CostMetrics omitted evidence payload: cost=%+v evidence=%+v", grown.CostMetrics, grownEvidence)
	}

	// Small-dataset real full-stack E2E wiring smoke test (16 persisted bulk claims + tombstones
	// through real HTTP -> SpaceActor -> Outbox -> QueryReplayLedger).
	noise.reset()
	f.handler = baseHandler
	replayRecordBulkNoise061(t, f, 16)
	f.handler = srv.Handler()
	if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
	e2eRows := replayBackingRows061(f.ledger(t, leasingSpace))
	if e2eRows < baselineRows+32 {
		t.Fatalf("full-stack fixture did not grow backing rows by at least 32: before=%d after=%d", baselineRows, e2eRows)
	}
	status, raw = replayPost061(t, f, leasingInstance, adminHeaders(), req)
	e2e := replayOK061(t, status, raw)
	e2eReads := trace.takeReads()
	e2eWire := trace.takeWireBytes()
	e2eEvidence := replayEvidenceReads061(e2eReads)
	if e2e.State != "viewed" || !reflect.DeepEqual(e2e.Projections, baseline.Projections) ||
		e2eEvidence != baselineEvidence || e2eWire != baselineWire {
		t.Fatalf("full-stack unrelated growth changed replay evidence: baseline=%+v/%d e2e=%+v/%d",
			baselineEvidence, baselineWire, e2eEvidence, e2eWire)
	}
	if err := replayReadScope061(e2eReads); err != nil {
		t.Fatal(err)
	}

	clamp := &replayLedgerBudget061{relayInvoker: f.cluster.Invoker(), maxRows: 1}
	tightTrace := &replayTrace061{relayInvoker: clamp}
	tightSrv, err := server.NewServer(tightTrace, server.Options{CollabStore: f.store})
	if err != nil {
		t.Fatal(err)
	}
	f.handler = tightSrv.Handler()
	status, raw = replayPost061(t, f, leasingInstance, adminHeaders(), req)
	tight := replayOK061(t, status, raw)
	tightReads := tightTrace.takeReads()
	tightEvidence := replayEvidenceReads061(tightReads)
	if tight.InputCoverage == nil || tight.InputCoverage.Complete || tight.InputCoverage.Outcome != domain.CoverageOutcomeInsufficientCoverage ||
		tight.CoverageProof == nil || tight.CoverageProof.Complete() || tight.CoverageProof.NotTruncated {
		t.Fatalf("exhausted replay ledger budget must be incomplete and non-publishable: %s", raw)
	}
	if clamp.calls == 0 || clamp.overLimit || tightEvidence.overLimit || tightEvidence.rows > 1 || tightEvidence.records > 1 ||
		!slices.ContainsFunc(tightReads, func(r replayRead061) bool { return r.method == "QueryReplayLedger" && r.truncated }) {
		t.Fatalf("tight replay ledger exceeded its allowance or failed to signal truncation: clamp=%+v evidence=%+v reads=%+v", clamp, tightEvidence, tightReads)
	}
}

type replayDaprHost061 struct {
	relayInvoker
	cluster *actorhost.MemCluster
	mu      sync.Mutex
	servers map[string]*actorhost.PersistentSpaceActorServerForTest
	calls   int
}

func (w *replayDaprHost061) InvokeActor(ctx context.Context, actor, id, method string, body []byte) ([]byte, error) {
	if actor != "SpaceActor" || method != "QueryReplayLedger" {
		return w.relayInvoker.InvokeActor(ctx, actor, id, method, body)
	}
	w.mu.Lock()
	srv := w.servers[id]
	if srv == nil {
		srv = actorhost.NewPersistentSpaceActorServerForTest(w.cluster.Space(id), id)
		w.servers[id] = srv
	}
	w.calls++
	w.mu.Unlock()
	return actorhost.DispatchPersistentSpaceActorMethodForTest(ctx, srv, method, body)
}

func testReplayDaprHostDispatch061(t *testing.T) {
	f := newProcessPublishFixture(t)
	manifest := replayBooking061(t, f)
	replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)
	snap := replaySnapshot061(t, f, manifest, "snapshot-061-dapr-parity", replayReported, map[string]uint64{leasingSpace: replayCut061(t, f, leasingSpace)})
	if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
	req := replayRequest061{replayBusiness, replayReported, snap.SnapshotID, "state"}
	memStatus, memRaw := replayPost061(t, f, leasingInstance, adminHeaders(), req)
	mem := replayOK061(t, memStatus, memRaw)

	host := &replayDaprHost061{relayInvoker: f.cluster.Invoker(), cluster: f.cluster, servers: make(map[string]*actorhost.PersistentSpaceActorServerForTest)}
	trace := &replayTrace061{relayInvoker: host}
	srv, err := server.NewServer(trace, server.Options{CollabStore: f.store})
	if err != nil {
		t.Fatal(err)
	}
	f.handler = srv.Handler()
	status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), req)
	got := replayOK061(t, status, raw)
	reads := trace.takeReads()
	if host.calls == 0 {
		t.Fatal("replay did not dispatch QueryReplayLedger through the registered persistent SpaceActorServer")
	}
	if got.State != "viewed" || !reflect.DeepEqual(got.Projections, mem.Projections) {
		t.Fatalf("persistent Dapr host replay diverged from the mem host: %s", raw)
	}
	assertReplayProjection061(t, got.Projections, "view", leasingInstance, leasingEvent, "pending_viewing", "viewed", replayRoom)
	if got.CostMetrics == nil || mem.CostMetrics == nil || got.CostMetrics.RowsRead != mem.CostMetrics.RowsRead ||
		got.CostMetrics.PayloadBytes != mem.CostMetrics.PayloadBytes {
		t.Fatalf("host paths reported different measured cost: mem=%+v dapr=%+v", mem.CostMetrics, got.CostMetrics)
	}
	if !slices.ContainsFunc(reads, func(r replayRead061) bool { return r.method == "QueryReplayLedger" && r.rows > 0 && r.payloadBytes > 0 }) {
		t.Fatalf("Dapr dispatch did not record bounded replay evidence: %+v", reads)
	}
}

func testReplayHistoricalCut061(t *testing.T) {
	t.Run("verified_cut_ignores_later_part_of_withdrawal", func(t *testing.T) {
		t.Parallel()
		f := newProcessPublishFixture(t)
		manifest := replayBooking061(t, f)
		replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)
		if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
			t.Fatal(err)
		}
		cut := replayCut061(t, f, leasingSpace)
		snap := replaySnapshot061(t, f, manifest, "snapshot-061-before-part-of-withdrawal", replayReported, map[string]uint64{leasingSpace: cut})
		req := replayRequest061{replayBusiness, replayReported, snap.SnapshotID, "state"}
		status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), req)
		before := replayOK061(t, status, raw)
		beforeProjection, ok := replayProjection061(before.Projections, leasingEvent, "view")
		if before.State != "viewed" || !ok {
			t.Fatalf("pre-withdrawal control did not include the viewing projection: %s", raw)
		}
		stage6Retract(t, f.testAPI, leasingSpace, domain.TargetClaim, replayViewObs+"-part")
		if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
			t.Fatal(err)
		}
		status, raw = replayPost061(t, f, leasingInstance, adminHeaders(), req)
		after := replayOK061(t, status, raw)
		afterProjection, ok := replayProjection061(after.Projections, leasingEvent, "view")
		if after.State != "viewed" || !ok || !reflect.DeepEqual(afterProjection, beforeProjection) {
			t.Fatalf("later part_of withdrawal changed the verified cut's viewing provenance: before=%+v after=%+v raw=%s", beforeProjection, afterProjection, raw)
		}
	})
	t.Run("snapshotless_next_day_correction_respects_knowledge_cut", func(t *testing.T) {
		t.Parallel()
		f := newProcessPublishFixture(t)
		replayBooking061(t, f)
		replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)
		earlyReq := replayRequest061{replayBusiness, replayReported, "", "state"}
		status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), earlyReq)
		early := replayOK061(t, status, raw)
		earlyProjection, ok := replayProjection061(early.Projections, leasingEvent, "view")
		if early.State != "viewed" || !ok || !slices.Contains(earlyProjection.SupportingClaimIDs, replayRoom) {
			t.Fatalf("pre-correction snapshotless cut must show room-301 support: %s", raw)
		}
		const fixObs = "obs-061-next-day-room-fix"
		const fixClaim = "claim-061-next-day-room-302"
		const fixTombstone = "tomb-061-next-day-room-301"
		ledger := replayPersist061(t, f, leasingSpace, domain.WriteMutation{
			Observations: []domain.Observation{spaceTestObservation(fixObs, leasingSpace, "Next-day correction: room 302", adminPrincipal)},
			Claims:       []domain.Claim{replayRoomClaim061(fixClaim, fixObs, leasingEvent, "302", domain.PolarityPositive)},
			Tombstones:   []domain.Tombstone{{ID: fixTombstone, TargetID: replayRoom, TargetKind: domain.TargetClaim, Reason: "wrong room", Author: adminPrincipal}},
		})
		replayTimestamp061(t, f, leasingSpace, ledger, fixObs, replayBusiness, replayFixed)
		if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
			t.Fatal(err)
		}
		status, raw = replayPost061(t, f, leasingInstance, adminHeaders(), earlyReq)
		repeat := replayOK061(t, status, raw)
		repeatProjection, ok := replayProjection061(repeat.Projections, leasingEvent, "view")
		if repeat.State != "viewed" || !ok || !reflect.DeepEqual(repeatProjection, earlyProjection) {
			t.Fatalf("later correction changed the earlier snapshotless cut: %s", raw)
		}
		status, raw = replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{replayBusiness, replayFixed, "", "state"})
		late := replayOK061(t, status, raw)
		_, hasView := replayProjection061(late.Projections, leasingEvent, "view")
		if late.State == "viewed" || hasView || bytes.Contains(raw, []byte(replayRoom)) {
			t.Fatalf("later cut did not remove room-301 support: %s", raw)
		}
	})
}

type replayLedgerClamp061 struct {
	relayInvoker
	maxRows     int
	maxRowsRead int
	calls       int
}

func (w *replayLedgerClamp061) InvokeActor(ctx context.Context, actor, id, method string, body []byte) ([]byte, error) {
	if actor != "SpaceActor" || method != "QueryReplayLedger" {
		return w.relayInvoker.InvokeActor(ctx, actor, id, method, body)
	}
	var req server.ReplayLedgerReq
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	req.MaxRows = w.maxRows
	req.MaxRecords = w.maxRows
	forwarded, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	raw, err := w.relayInvoker.InvokeActor(ctx, actor, id, method, forwarded)
	if err != nil {
		return raw, err
	}
	var resp server.ReplayLedgerResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	w.calls++
	if resp.RowsRead > w.maxRowsRead {
		w.maxRowsRead = resp.RowsRead
	}
	return raw, nil
}

func replayRestoreCut061(t *testing.T, f *wikiFixture, req replayRequest061, clamp *replayLedgerClamp061, maxRows int) (replayResponse061, []byte) {
	t.Helper()
	clamp.maxRows = maxRows
	status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), req)
	return replayOK061(t, status, raw), raw
}

func testReplayTombstoneRestore061(t *testing.T) {
	f := newProcessPublishFixture(t)
	manifest := replayBooking061(t, f)
	replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)
	stage6Retract(t, f.testAPI, leasingSpace, domain.TargetClaim, replayRoom)
	if domain.IsClaimActive(f.ledger(t, leasingSpace), replayRoom, 0) {
		t.Fatal("withdrawal did not commit")
	}
	withdrawn := replaySnapshot061(t, f, manifest, "qc-r2-withdrawn", replayFixed, map[string]uint64{leasingSpace: replayCut061(t, f, leasingSpace)})
	stage6Retract(t, f.testAPI, leasingSpace, domain.TargetTombstone, "tomb-"+replayRoom)
	if !domain.IsClaimActive(f.ledger(t, leasingSpace), replayRoom, 0) {
		t.Fatal("second withdrawal did not restore the claim")
	}
	restored := replaySnapshot061(t, f, manifest, "qc-r2-restored", replayFixed, map[string]uint64{leasingSpace: replayCut061(t, f, leasingSpace)})
	if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}

	status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{replayBusiness, replayFixed, withdrawn.SnapshotID, "state"})
	before := replayOK061(t, status, raw)
	if before.State == "viewed" {
		t.Fatalf("earlier cut must still show the withdrawal: %s", raw)
	}
	if projection, ok := replayProjection061(before.Projections, leasingEvent, "view"); ok && projection.NextStateID == "viewed" {
		t.Fatalf("withdrawn cut must not project the viewing: %+v", projection)
	}
	if bytes.Contains(raw, []byte(replayRoom)) {
		t.Fatalf("withdrawn cut leaked room-301 provenance: %s", raw)
	}

	restoredReq := replayRequest061{replayBusiness, replayFixed, restored.SnapshotID, "state"}
	status, raw = replayPost061(t, f, leasingInstance, adminHeaders(), restoredReq)
	after := replayOK061(t, status, raw)
	if after.State != "viewed" {
		t.Fatalf("later verified cut must restore room 301: state=%s coverage=%+v truth=%v", after.State, after.InputCoverage, after.GuardTruth)
	}
	assertReplayProjection061(t, after.Projections, "view", leasingInstance, leasingEvent, "pending_viewing", "viewed", replayRoom)
	if !bytes.Contains(raw, []byte(replayRoom)) {
		t.Fatalf("restored cut must carry room-301 provenance: %s", raw)
	}

	baseHandler := f.handler
	clamp := &replayLedgerClamp061{relayInvoker: f.cluster.Invoker(), maxRows: 4096}
	clampSrv, err := server.NewServer(clamp, server.Options{CollabStore: f.store})
	if err != nil {
		t.Fatal(err)
	}
	f.handler = clampSrv.Handler()
	defer func() { f.handler = baseHandler }()

	full, fullRaw := replayRestoreCut061(t, f, restoredReq, clamp, 4096)
	if full.State != "viewed" || full.InputCoverage == nil || !full.InputCoverage.Complete || full.CoverageProof == nil || !full.CoverageProof.Complete() {
		t.Fatalf("roomy clamp must reproduce the restored replay: %s", fullRaw)
	}
	roomyRows := clamp.maxRowsRead
	if roomyRows <= 1 {
		t.Fatalf("restored replay must read more than one row: %d", roomyRows)
	}
	low, high := 1, roomyRows
	for low < high {
		mid := (low + high) / 2
		got, _ := replayRestoreCut061(t, f, restoredReq, clamp, mid)
		if got.State == "viewed" && got.InputCoverage != nil && got.InputCoverage.Complete && got.CoverageProof != nil && got.CoverageProof.Complete() {
			high = mid
		} else {
			low = mid + 1
		}
	}
	threshold := low
	if threshold <= 1 {
		t.Fatalf("tombstone restoration completed within one row; chain not exercised: %d", threshold)
	}
	tight, tightRaw := replayRestoreCut061(t, f, restoredReq, clamp, threshold-1)
	if tight.InputCoverage == nil || tight.InputCoverage.Complete || tight.InputCoverage.Outcome != domain.CoverageOutcomeInsufficientCoverage ||
		tight.CoverageProof == nil || tight.CoverageProof.Complete() || tight.CoverageProof.NotTruncated {
		t.Fatalf("truncated tombstone chain must report incomplete coverage: %s", tightRaw)
	}
	if tight.State == "viewed" {
		t.Fatalf("truncated tombstone chain must not report the restored viewing: %s", tightRaw)
	}
}

func testReplaySavedSnapshotLaterDirectory061(t *testing.T) {
	f := newProcessPublishFixture(t)
	manifest := replayBooking061(t, f)
	saved := replaySnapshot061(t, f, manifest, "snapshot-061-saved-1435", replayBusiness, map[string]uint64{leasingSpace: replayCut061(t, f, leasingSpace)})
	savedReq := replayRequest061{replayBusiness, replayBusiness, saved.SnapshotID, "state"}
	status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), savedReq)
	before := replayOK061(t, status, raw)
	if before.State != "pending_viewing" || len(before.Projections) != 1 {
		t.Fatalf("saved 14:35 booking cut control failed: %s", raw)
	}
	replayViewing061(t, f, "/vault", domain.VisibilityPublic)
	if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
	status, raw = replayPost061(t, f, leasingInstance, adminHeaders(), savedReq)
	after := replayOK061(t, status, raw)
	if after.State != "pending_viewing" || !reflect.DeepEqual(after.Projections, before.Projections) || bytes.Contains(raw, []byte(leasingEvent)) {
		t.Fatalf("later remote report invalidated the saved 14:35 snapshot: %s", raw)
	}
	partial := replaySnapshot061(t, f, manifest, "snapshot-061-partial-1440", replayReported, map[string]uint64{leasingSpace: replayCut061(t, f, leasingSpace)})
	status, raw = replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{replayBusiness, replayReported, partial.SnapshotID, "state"})
	errEnv := stage6Decode[v2ErrorEnvelope](t, raw)
	if status != http.StatusUnprocessableEntity || errEnv.Code != domain.ErrSnapshotUnlocatable.Error() {
		t.Fatalf("14:40 cut missing the remote directory must be 422: %d %s", status, raw)
	}
	full := replaySnapshot061(t, f, manifest, "snapshot-061-full-1440", replayReported, map[string]uint64{leasingSpace: replayCut061(t, f, leasingSpace), "/vault": replayCut061(t, f, "/vault")})
	status, raw = replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{replayBusiness, replayReported, full.SnapshotID, "state"})
	gotFull := replayOK061(t, status, raw)
	if gotFull.State != "viewed" {
		t.Fatalf("fully located 14:40 cross-directory snapshot failed: %s", raw)
	}
	assertReplayProjection061(t, gotFull.Projections, "view", leasingInstance, leasingEvent, "pending_viewing", "viewed", replayRoom)
}

func testReplayCrossDirectoryClaimIdentity061(t *testing.T) {
	f := newProcessPublishFixture(t)
	manifest := replayBooking061(t, f)
	replayViewing061(t, f, leasingSpace, domain.VisibilityPublic)
	const remote = "/vault"
	const remoteEvent = "event:061-remote-other-room"
	const remoteObs = "obs-061-remote-other-room"
	processPublishRegister(t, f, remoteEvent, remote, domain.ObjectKindEvent, domain.VisibilityPublic)
	mutation := domain.WriteMutation{Terms: processPublishReplayBaseTerms()}
	appendProcessPublishReplayEvent(&mutation, remote, remoteObs, remoteEvent, leasingInstance, leasingType, replayFixed, nil,
		[]domain.Claim{replayRoomClaim061(replayRoom, remoteObs, remoteEvent, "302", domain.PolarityPositive)})
	ledger := replayPersist061(t, f, remote, mutation)
	replayTimestamp061(t, f, remote, ledger, remoteObs, replayFixed, replayFixed)
	if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
	snap := replaySnapshot061(t, f, manifest, "snapshot-061-cross-directory-ids", replayFixed, map[string]uint64{
		leasingSpace: replayCut061(t, f, leasingSpace), remote: replayCut061(t, f, remote),
	})
	req := replayRequest061{replayFixed, replayFixed, snap.SnapshotID, "state"}
	status, raw := replayPost061(t, f, leasingInstance, adminHeaders(), req)
	before := replayOK061(t, status, raw)
	beforeView, ok := replayProjection061(before.Projections, leasingEvent, "view")
	if before.State != "viewed" || !ok || !slices.Contains(beforeView.SupportingClaimIDs, replayRoom) {
		t.Fatalf("remote claim with the same space-local ID displaced local room-301 support: %s", raw)
	}
	stage6Retract(t, f.testAPI, remote, domain.TargetClaim, replayRoom)
	if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
	afterSnap := replaySnapshot061(t, f, manifest, "snapshot-061-cross-directory-ids-after-tombstone", replayFixed, map[string]uint64{
		leasingSpace: replayCut061(t, f, leasingSpace), remote: replayCut061(t, f, remote),
	})
	status, raw = replayPost061(t, f, leasingInstance, adminHeaders(), replayRequest061{replayFixed, replayFixed, afterSnap.SnapshotID, "state"})
	after := replayOK061(t, status, raw)
	afterView, ok := replayProjection061(after.Projections, leasingEvent, "view")
	if after.State != "viewed" || !ok || !slices.Contains(afterView.SupportingClaimIDs, replayRoom) {
		t.Fatalf("remote tombstone in %s affected local claim identity: %s", remote, raw)
	}
}

func testReplayInaccessibleRoot061(t *testing.T) {
	f := newProcessPublishFixture(t)
	manifest := replayBooking061(t, f)
	const hidden = "process:061-hidden-instance"
	const hiddenUnbound = "process:061-hidden-unbound"
	const hiddenBadBinding = "process:061-hidden-bad-binding"
	processPublishRegister(t, f, hidden, leasingSpace, domain.ObjectKindProcessInstance, domain.VisibilityPrivate)
	f.publish(t, hidden, 0, leasingBinding)
	processPublishRegister(t, f, hiddenUnbound, leasingSpace, domain.ObjectKindProcessInstance, domain.VisibilityPrivate)
	processPublishRegister(t, f, hiddenBadBinding, leasingSpace, domain.ObjectKindProcessInstance, domain.VisibilityPrivate)
	f.publish(t, hiddenBadBinding, 0, "# Not a process binding")
	snap := replaySnapshot061(t, f, manifest, "snapshot-061-hidden", replayReported, map[string]uint64{leasingSpace: replayCut061(t, f, leasingSpace)})
	if err := f.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
	adminStatus, adminRaw := replayPost061(t, f, hidden, adminHeaders(), replayRequest061{replayBusiness, replayReported, snap.SnapshotID, "state"})
	if adminStatus != http.StatusOK {
		t.Fatalf("admin control for private root failed: %d %s", adminStatus, adminRaw)
	}
	type restrictedCase struct {
		name string
		id   string
		req  replayRequest061
	}
	cases := []restrictedCase{
		{"private_binding_and_snapshot", hidden, replayRequest061{replayBusiness, replayReported, snap.SnapshotID, "state"}},
		{"no_binding_or_snapshot", hiddenUnbound, replayRequest061{replayBusiness, replayReported, "snapshot-061-does-not-exist", "state"}},
		{"invalid_binding_and_snapshot", hiddenBadBinding, replayRequest061{replayBusiness, replayReported, "snapshot-061-does-not-exist", "state"}},
	}
	var firstErr v2ErrorEnvelope
	for i, tc := range cases {
		status, raw := replayPost061(t, f, tc.id, headersFor(protocol.PrincipalUser, "user:bob"), tc.req)
		if status != http.StatusNotFound {
			t.Fatalf("inaccessible root %s must return 404, got %d %s", tc.name, status, raw)
		}
		got := stage6Decode[v2ErrorEnvelope](t, raw)
		if got.Code != "NOT_FOUND" || (i > 0 && (got.Code != firstErr.Code || got.Message != firstErr.Message)) {
			t.Fatalf("inaccessible root outcome depends on private binding/snapshot state: first=%+v got=%+v raw=%s", firstErr, got, raw)
		}
		if i == 0 {
			firstErr = got
		}
		for _, canary := range []string{tc.id, leasingBinding, manifest.SemanticDigest, snap.SnapshotID, "process_def:leasing"} {
			if bytes.Contains(raw, []byte(canary)) {
				t.Fatalf("inaccessible root response leaked private state %q: %s", canary, raw)
			}
		}
	}
}

func testReplaySchemaPhysicalBudget061(t *testing.T) {
	api, trace := replayFanoutFixture061(t)
	f := &wikiFixture{testAPI: api}
	stage6Retract(t, api, fanoutDir061, domain.TargetClaim, "claim-061-target-type")
	const obs = "obs-061-schema-physical"
	m := domain.WriteMutation{Observations: []domain.Observation{spaceTestObservation(obs, fanoutDir061, "Reclassification after three withdrawn postings", adminPrincipal)}}
	for i := range 3 {
		m.Claims = append(m.Claims, spaceTestClaim(fmt.Sprintf("claim-061-schema-physical-%d", i), obs, "instance_of", []string{fanoutRoot061, fanoutType061}, domain.PolarityPositive, adminPrincipal))
	}
	replayPersist061(t, f, fanoutDir061, m)
	for i := range 2 {
		stage6Retract(t, api, fanoutDir061, domain.TargetClaim, fmt.Sprintf("claim-061-schema-physical-%d", i))
	}
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
	ledger := f.ledger(t, fanoutDir061)
	active := 0
	for id, claim := range ledger.Claims {
		if claim.Predicate == "instance_of" && domain.IsClaimActive(ledger, id, 0) {
			active++
		}
	}
	if active != 1 {
		t.Fatalf("fixture must have three withdrawn and one active instance_of posting, active=%d", active)
	}
	trace.takeReads()
	tight, cost, reads := replayEval061(t, api, trace, map[string]any{"max_schema_rows_read": 1})
	var schemaRows, schemaLimit int
	var schemaTruncated bool
	for _, r := range reads {
		if r.method == schemaRead061 {
			schemaRows += r.rows
			schemaLimit = r.limit
			schemaTruncated = schemaTruncated || r.truncated
		}
	}
	if tight.Status != domain.EvalIncompleteBudgetExceeded || tight.Publishable || tight.Manifest.Complete || !tight.Usage.Truncated ||
		tight.Usage.TruncationReason != "max_schema_rows_read" || cost.SchemaRowsRead != schemaRows || cost.SchemaRowsRead > 1 || schemaRows > 1 ||
		schemaLimit > 1 || !schemaTruncated {
		t.Fatalf("schema physical scan exceeded max_schema_rows_read=1: eval=%+v cost=%+v schemaRows=%d limit=%d truncated=%t reads=%+v",
			tight, cost, schemaRows, schemaLimit, schemaTruncated, reads)
	}
	roomy, roomyCost, roomyReads := replayEval061(t, api, trace, map[string]any{"max_schema_rows_read": 8})
	snap := stage6Snapshot(t, roomy)
	stage6AssertGrounded(t, snap, `instance_of("person:061-root","type:Person")`, domain.StatusSupported, obs)
	if roomyCost.SchemaRowsRead < 4 {
		t.Fatalf("roomy schema budget must scan all three withdrawn postings and reach the active posting: cost=%+v reads=%+v", roomyCost, roomyReads)
	}
	if !slices.ContainsFunc(roomyReads, func(r replayRead061) bool {
		return r.method == schemaRead061 && slices.Contains(r.claimIDs, "claim-061-schema-physical-2")
	}) {
		t.Fatalf("roomy schema query did not reach the active posting after three withdrawn postings: %+v", roomyReads)
	}
}

func testReplayDirectoryPhaseOne061(t *testing.T) {
	api, trace := replayFanoutFixture061(t)
	replayGrowFanout061(t, api, 12)
	const imported = "/facts-qc"
	stage6Setup(t, api, imported)
	f := &wikiFixture{testAPI: api}
	const importedRoot = "person:061-imported-fact"
	const importedType = "type:ImportedFact061"
	const importedParent = "type:ImportedFactParent061"
	processPublishRegister(t, f, importedType, imported, domain.ObjectKindType, domain.VisibilityPublic)
	processPublishRegister(t, f, importedParent, imported, domain.ObjectKindType, domain.VisibilityPublic)
	v2Call(t, api, http.MethodPut, "/api/v1/spaces/visibility", adminHeaders(), map[string]any{
		"space_path": imported, "package_visibility": "PUBLIC", "default_object_visibility": "PUBLIC",
	}, http.StatusOK)
	const importedObs = "obs-061-imported-fact"
	replayPersist061(t, f, imported, domain.WriteMutation{
		Observations: []domain.Observation{spaceTestObservation(importedObs, imported, "Imported fact directory", adminPrincipal)},
		Mentions: []domain.ScopedMention{
			spaceTestMention(importedRoot, importedObs, "person", "Imported"),
			spaceTestMention(importedType, importedObs, "type", "ImportedType"),
			spaceTestMention(importedParent, importedObs, "type", "ImportedParent"),
		},
		Terms: []domain.TermDef{
			spaceTerm("type", domain.TermEntityKind, nil, false),
			spaceTerm("instance_of", domain.TermPredicate, []domain.RoleDef{{Name: "member", EntityKind: "person"}, {Name: "type", EntityKind: "type"}}, false),
			spaceTerm("subtype_of", domain.TermPredicate, []domain.RoleDef{{Name: "child", EntityKind: "type"}, {Name: "parent", EntityKind: "type"}}, false),
		},
		Claims: []domain.Claim{
			spaceTestClaim("claim-061-imported-instance", importedObs, "instance_of", []string{importedRoot, importedType}, domain.PolarityPositive, adminPrincipal),
			spaceTestClaim("claim-061-imported-parent", importedObs, "subtype_of", []string{importedType, importedParent}, domain.PolarityPositive, adminPrincipal),
			spaceTestClaim("claim-061-imported-flag", importedObs, "flagged", []string{importedRoot}, domain.PolarityPositive, adminPrincipal),
		},
	})
	v2SetImports(t, api, adminHeaders(), fanoutDir061, append(v2RootImports(), map[string]any{
		"space_path": imported, "mode": "ONTOLOGY_RULES_AND_FACTS",
	}), http.StatusOK)
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
	trace.takeReads()
	trace.takeWireBytes()
	raw := v2Call(t, api, http.MethodPost, "/api/v1/eval", adminHeaders(), v2EvalReq("DIRECTORY", fanoutDir061, []string{}, map[string]any{"max_hops": 0}), http.StatusOK)
	got := stage6Decode[v2EvalEnvelope](t, raw)
	reads := trace.takeReads()
	schemaClaims := map[string]bool{
		"claim-061-target-type": true, "claim-061-parent-type": true,
		"claim-061-imported-instance": true, "claim-061-imported-parent": true,
	}
	sawImportedBusiness := false
	firstSchema := -1
	for i, r := range reads {
		if r.method == schemaRead061 {
			if firstSchema < 0 {
				firstSchema = i
			}
			continue
		}
		for _, claimID := range r.claimIDs {
			if schemaClaims[claimID] {
				t.Fatalf("Phase 1 read %s shipped schema claim %s: %+v", r.method, claimID, r)
			}
			if claimID == "claim-061-imported-flag" {
				sawImportedBusiness = true
			}
		}
		if firstSchema < 0 {
			for _, id := range r.ids {
				if id == fanoutType061 || id == fanoutParent061 || id == importedType || id == importedParent {
					t.Fatalf("Phase 1 read %s touched schema entity %s: %+v", r.method, id, r)
				}
			}
		}
	}
	if firstSchema < 0 {
		t.Fatalf("Phase 2 schema dependency read did not run after Phase 1 business collection: %+v", reads)
	}
	if !sawImportedBusiness {
		t.Fatalf("DIRECTORY eval did not read imported business facts from %s: %+v", imported, reads)
	}
	var schemaIDs []string
	for _, r := range reads {
		if r.method == schemaRead061 {
			schemaIDs = append(schemaIDs, r.ids...)
			schemaIDs = append(schemaIDs, r.claimIDs...)
		}
	}
	if !slices.Contains(schemaIDs, fanoutRoot061) || !slices.Contains(schemaIDs, fanoutType061) {
		t.Fatalf("Phase 2 did not derive selected local types: %v", schemaIDs)
	}
	snap := stage6Snapshot(t, got)
	stage6AssertGrounded(t, snap, `flagged("person:061-imported-fact")`, domain.StatusSupported, importedObs)
}

type replayPersistentSpaceHost061 struct {
	relayInvoker
	cluster *actorhost.MemCluster
	mu      sync.Mutex
	servers map[string]*actorhost.PersistentSpaceActorServerForTest
	calls   map[string]int
}

func (w *replayPersistentSpaceHost061) InvokeActor(ctx context.Context, actor, id, method string, body []byte) ([]byte, error) {
	if actor != "SpaceActor" {
		return w.relayInvoker.InvokeActor(ctx, actor, id, method, body)
	}
	w.mu.Lock()
	srv := w.servers[id]
	if srv == nil {
		srv = actorhost.NewPersistentSpaceActorServerForTest(w.cluster.Space(id), id)
		w.servers[id] = srv
	}
	w.calls[method]++
	w.mu.Unlock()
	return actorhost.DispatchPersistentSpaceActorMethodForTest(ctx, srv, method, body)
}

func (w *replayPersistentSpaceHost061) callCount(method string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls[method]
}

func assertReplayPersistentPhase061(t *testing.T, reads []replayRead061, label string) {
	t.Helper()
	schemaClaims := map[string]bool{
		"claim-061-target-type":       true,
		"claim-061-parent-type":       true,
		"claim-061-imported-instance": true,
		"claim-061-imported-parent":   true,
	}
	firstSchema := -1
	sawBusiness := map[string]bool{}
	for i, r := range reads {
		if r.method == schemaRead061 {
			if firstSchema < 0 {
				firstSchema = i
			}
			continue
		}
		for _, claimID := range r.claimIDs {
			if schemaClaims[claimID] {
				t.Fatalf("%s Phase 1 read %s shipped schema claim %s: %+v", label, r.method, claimID, r)
			}
			if claimID == "claim-061-target-flag" || claimID == "claim-061-imported-flag" {
				sawBusiness[claimID] = true
			}
		}
		if firstSchema < 0 {
			for _, id := range r.ids {
				if id == fanoutType061 || id == fanoutParent061 || id == "type:ImportedFact061" || id == "type:ImportedFactParent061" {
					t.Fatalf("%s Phase 1 read %s touched schema entity %s: %+v", label, r.method, id, r)
				}
			}
		}
	}
	if firstSchema < 0 {
		t.Fatalf("%s Phase 2 schema dependency read did not run: %+v", label, reads)
	}
	if !sawBusiness["claim-061-target-flag"] || !sawBusiness["claim-061-imported-flag"] {
		t.Fatalf("%s Phase 1 did not read both business flags: %v reads=%+v", label, sawBusiness, reads)
	}
	if !slices.ContainsFunc(reads, func(r replayRead061) bool { return r.method == "QueryBusinessClaims" }) {
		t.Fatalf("%s Phase 1 did not use the dedicated QueryBusinessClaims contract: %+v", label, reads)
	}
	var schemaIDs []string
	for _, r := range reads {
		if r.method == schemaRead061 {
			schemaIDs = append(schemaIDs, r.ids...)
			schemaIDs = append(schemaIDs, r.claimIDs...)
		}
	}
	if !slices.Contains(schemaIDs, fanoutRoot061) || !slices.Contains(schemaIDs, fanoutType061) {
		t.Fatalf("%s Phase 2 did not derive selected local types: %v", label, schemaIDs)
	}
	if !slices.Contains(schemaIDs, "type:ImportedFact061") && !slices.Contains(schemaIDs, "claim-061-imported-parent") {
		t.Fatalf("%s Phase 2 did not derive the imported type parent: %v", label, schemaIDs)
	}
}

func testReplayPersistentBusinessPage061(t *testing.T) {
	api, memoryTrace := replayFanoutFixture061(t)
	f := &wikiFixture{testAPI: api}
	const imported = "/facts-qc"
	stage6Setup(t, api, imported)
	const importedRoot = "person:061-imported-fact"
	const importedType = "type:ImportedFact061"
	const importedParent = "type:ImportedFactParent061"
	processPublishRegister(t, f, importedType, imported, domain.ObjectKindType, domain.VisibilityPublic)
	processPublishRegister(t, f, importedParent, imported, domain.ObjectKindType, domain.VisibilityPublic)
	v2Call(t, api, http.MethodPut, "/api/v1/spaces/visibility", adminHeaders(), map[string]any{
		"space_path": imported, "package_visibility": "PUBLIC", "default_object_visibility": "PUBLIC",
	}, http.StatusOK)
	const importedObs = "obs-061-imported-fact"
	replayPersist061(t, f, imported, domain.WriteMutation{
		Observations: []domain.Observation{spaceTestObservation(importedObs, imported, "Imported fact directory", adminPrincipal)},
		Mentions: []domain.ScopedMention{
			spaceTestMention(importedRoot, importedObs, "person", "Imported"),
			spaceTestMention(importedType, importedObs, "type", "ImportedType"),
			spaceTestMention(importedParent, importedObs, "type", "ImportedParent"),
		},
		Terms: []domain.TermDef{
			spaceTerm("type", domain.TermEntityKind, nil, false),
			spaceTerm("instance_of", domain.TermPredicate, []domain.RoleDef{{Name: "member", EntityKind: "person"}, {Name: "type", EntityKind: "type"}}, false),
			spaceTerm("subtype_of", domain.TermPredicate, []domain.RoleDef{{Name: "child", EntityKind: "type"}, {Name: "parent", EntityKind: "type"}}, false),
		},
		Claims: []domain.Claim{
			spaceTestClaim("claim-061-imported-instance", importedObs, "instance_of", []string{importedRoot, importedType}, domain.PolarityPositive, adminPrincipal),
			spaceTestClaim("claim-061-imported-parent", importedObs, "subtype_of", []string{importedType, importedParent}, domain.PolarityPositive, adminPrincipal),
			spaceTestClaim("claim-061-imported-flag", importedObs, "flagged", []string{importedRoot}, domain.PolarityPositive, adminPrincipal),
		},
	})
	v2SetImports(t, api, adminHeaders(), fanoutDir061, append(v2RootImports(), map[string]any{
		"space_path": imported, "mode": "ONTOLOGY_RULES_AND_FACTS",
	}), http.StatusOK)
	replayPersist061(t, f, fanoutDir061, domain.WriteMutation{
		Terms: []domain.TermDef{
			spaceTerm("noted", domain.TermPredicate, []domain.RoleDef{{Name: "subject", EntityKind: "person"}}, false),
		},
	})
	const localImportedObs = "obs-061-local-imported-fact"
	replayPersist061(t, f, fanoutDir061, domain.WriteMutation{
		Observations: []domain.Observation{spaceTestObservation(localImportedObs, fanoutDir061, "Local business reference to the imported entity", adminPrincipal)},
		Mentions:     []domain.ScopedMention{spaceTestMention(importedRoot, localImportedObs, "person", "Imported")},
		Claims:       []domain.Claim{spaceTestClaim("claim-061-local-imported-note", localImportedObs, "noted", []string{importedRoot}, domain.PolarityPositive, adminPrincipal)},
	})
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}

	memoryTrace.takeReads()
	memRaw := v2Call(t, api, http.MethodPost, "/api/v1/eval", adminHeaders(), v2EvalReq("DIRECTORY", fanoutDir061, []string{}, map[string]any{"max_hops": 2}), http.StatusOK)
	memGot := stage6Decode[v2EvalEnvelope](t, memRaw)
	memReads := memoryTrace.takeReads()
	assertReplayPersistentPhase061(t, memReads, "memory")

	host := &replayPersistentSpaceHost061{
		relayInvoker: api.cluster.Invoker(),
		cluster:      api.cluster,
		servers:      make(map[string]*actorhost.PersistentSpaceActorServerForTest),
		calls:        make(map[string]int),
	}
	persistentTrace := &replayTrace061{relayInvoker: host}
	persistentSrv, err := server.NewServer(persistentTrace, server.Options{})
	if err != nil {
		t.Fatal(err)
	}
	persistentAPI := &testAPI{cluster: api.cluster, handler: persistentSrv.Handler()}
	persistentTrace.takeReads()
	persistRaw := v2Call(t, persistentAPI, http.MethodPost, "/api/v1/eval", adminHeaders(), v2EvalReq("DIRECTORY", fanoutDir061, []string{}, map[string]any{"max_hops": 2}), http.StatusOK)
	persistGot := stage6Decode[v2EvalEnvelope](t, persistRaw)
	persistReads := persistentTrace.takeReads()
	assertReplayPersistentPhase061(t, persistReads, "persistent")
	if host.callCount("QueryBusinessClaims") == 0 {
		t.Fatalf("persistent dispatch did not invoke QueryBusinessClaims: calls=%v reads=%+v", host.calls, persistReads)
	}

	for label, got := range map[string]v2EvalEnvelope{"memory": memGot, "persistent": persistGot} {
		snap := stage6Snapshot(t, got)
		stage6AssertGrounded(t, snap, `flagged("person:061-root")`, domain.StatusSupported, "obs-061-person-schema")
		stage6AssertGrounded(t, snap, `flagged("person:061-imported-fact")`, domain.StatusSupported, importedObs)
		stage6AssertGrounded(t, snap, `instance_of("person:061-root","type:Person")`, domain.StatusSupported, "obs-061-person-schema")
		stage6AssertGrounded(t, snap, `subtype_of("type:Person","type:Agent")`, domain.StatusSupported, "obs-061-person-schema")
		stage6AssertGrounded(t, snap, `instance_of("person:061-imported-fact","type:ImportedFact061")`, domain.StatusSupported, importedObs)
		stage6AssertGrounded(t, snap, `subtype_of("type:ImportedFact061","type:ImportedFactParent061")`, domain.StatusSupported, importedObs)
		if got.Status != domain.EvalComplete || !got.Publishable {
			t.Fatalf("%s DIRECTORY eval must be complete and publishable: %+v", label, got)
		}
	}
}

func testReplaySchemaWirePayload061(t *testing.T) {
	api, trace := replayFanoutFixture061(t)
	roomy, cost, reads := replayEval061(t, api, trace, nil)
	stage6Snapshot(t, roomy)
	var totalWire, schemaWire int
	for _, r := range reads {
		totalWire += r.payloadBytes
		if r.method == schemaRead061 {
			schemaWire += r.payloadBytes
		}
	}
	if schemaWire <= 0 || cost.PayloadBytes < schemaWire {
		t.Fatalf("schema response bytes were not included in CostMetrics: schema=%d cost=%+v reads=%+v", schemaWire, cost, reads)
	}
	if totalWire != cost.PayloadBytes {
		t.Fatalf("measured payload bytes do not match actor wire traffic: wire=%d cost=%+v reads=%+v", totalWire, cost, reads)
	}
	tight, tightCost, tightReads := replayEval061(t, api, trace, map[string]any{"max_payload_bytes": cost.PayloadBytes - 1})
	if tight.Status != domain.EvalIncompleteBudgetExceeded || tight.Publishable || tight.Manifest.Complete || !tight.Usage.Truncated {
		t.Fatalf("payload budget below full traffic must stop non-publishably: eval=%+v cost=%+v reads=%+v", tight, tightCost, tightReads)
	}
}

func replayGrowTypeMembers061(t *testing.T, api *testAPI, typ string, n int) {
	t.Helper()
	const obs = "obs-061-imported-type-noise"
	m := domain.WriteMutation{Observations: []domain.Observation{spaceTestObservation(obs, fanoutDir061, "Unrelated members of imported type", adminPrincipal)}}
	for i := range n {
		id := fmt.Sprintf("%s%04d", personNoise061, i)
		m.Mentions = append(m.Mentions, spaceTestMention(id, obs, "person", id))
		m.Claims = append(m.Claims, spaceTestClaim("import-member-"+id, obs, "instance_of", []string{id, typ}, domain.PolarityPositive, adminPrincipal))
	}
	replayPersist061(t, &wikiFixture{testAPI: api}, fanoutDir061, m)
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
}

func testReplayImportedSchemaParent061(t *testing.T) {
	api, trace := replayFanoutFixture061(t)
	f := &wikiFixture{testAPI: api}
	const schema = "/schema-qc"
	const typ = "type:ImportedQC"
	const parent = "type:ImportedParentQC"
	stage6Setup(t, api, schema)
	processPublishRegister(t, f, typ, schema, domain.ObjectKindType, domain.VisibilityPublic)
	processPublishRegister(t, f, parent, schema, domain.ObjectKindType, domain.VisibilityPublic)
	v2SetImports(t, api, adminHeaders(), fanoutDir061, append(v2RootImports(), map[string]any{
		"space_path": schema, "mode": "ONTOLOGY_AND_RULES",
	}), http.StatusOK)
	const localObs = "obs-061-import-member"
	replayPersist061(t, f, fanoutDir061, domain.WriteMutation{
		Observations: []domain.Observation{spaceTestObservation(localObs, fanoutDir061, "Member of imported type", adminPrincipal)},
		Mentions:     []domain.ScopedMention{spaceTestMention(typ, localObs, "type", "ImportedQC")},
		Claims:       []domain.Claim{spaceTestClaim("claim-061-import-member", localObs, "instance_of", []string{fanoutRoot061, typ}, domain.PolarityPositive, adminPrincipal)},
	})
	const remoteObs = "obs-061-import-parent"
	replayPersist061(t, f, schema, domain.WriteMutation{
		Observations: []domain.Observation{spaceTestObservation(remoteObs, schema, "Imported parent", adminPrincipal)},
		Mentions:     []domain.ScopedMention{spaceTestMention(typ, remoteObs, "type", "ImportedQC"), spaceTestMention(parent, remoteObs, "type", "ImportedParentQC")},
		Terms: []domain.TermDef{
			spaceTerm("type", domain.TermEntityKind, nil, false),
			spaceTerm("subtype_of", domain.TermPredicate, []domain.RoleDef{{Name: "child", EntityKind: "type"}, {Name: "parent", EntityKind: "type"}}, false),
		},
		Claims: []domain.Claim{spaceTestClaim("claim-061-import-parent", remoteObs, "subtype_of", []string{typ, parent}, domain.PolarityPositive, adminPrincipal)},
	})
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatal(err)
	}
	small, smallCost, smallReads := replayEval061(t, api, trace, nil)
	smallSnap := stage6Snapshot(t, small)
	stage6AssertGrounded(t, smallSnap, `instance_of("person:061-root","type:ImportedQC")`, domain.StatusSupported, localObs)
	stage6AssertGrounded(t, smallSnap, `subtype_of("type:ImportedQC","type:ImportedParentQC")`, domain.StatusSupported, remoteObs)
	sawForward := slices.ContainsFunc(smallReads, func(r replayRead061) bool {
		return r.method == schemaRead061 && r.space == schema && slices.Contains(r.claimIDs, "claim-061-import-parent")
	})
	if !sawForward {
		t.Fatalf("root eval did not issue a forward schema query in %s for the imported type: %+v", schema, smallReads)
	}
	if err := replayReadScope061(smallReads); err != nil {
		t.Fatal(err)
	}
	// Fast O(1) complexity proof against 1,024 synthetic imported-type members.
	trace.noise.addFanoutNoise(fanoutDir061, typ, 1024)
	large, largeCost, largeReads := replayEval061(t, api, trace, nil)
	largeSnap := stage6Snapshot(t, large)
	stage6AssertGrounded(t, largeSnap, `instance_of("person:061-root","type:ImportedQC")`, domain.StatusSupported, localObs)
	stage6AssertGrounded(t, largeSnap, `subtype_of("type:ImportedQC","type:ImportedParentQC")`, domain.StatusSupported, remoteObs)
	if err := replayReadScope061(largeReads); err != nil {
		t.Fatal(err)
	}
	replayReadVolumeInvariant061(t, smallCost, largeCost, smallReads, largeReads, "imported schema parent")

	// Small-dataset real full-stack E2E wiring smoke test.
	trace.noise.reset()
	replayGrowTypeMembers061(t, api, typ, 8)
	e2e, e2eCost, e2eReads := replayEval061(t, api, trace, nil)
	e2eSnap := stage6Snapshot(t, e2e)
	stage6AssertGrounded(t, e2eSnap, `instance_of("person:061-root","type:ImportedQC")`, domain.StatusSupported, localObs)
	stage6AssertGrounded(t, e2eSnap, `subtype_of("type:ImportedQC","type:ImportedParentQC")`, domain.StatusSupported, remoteObs)
	if err := replayReadScope061(e2eReads); err != nil {
		t.Fatal(err)
	}
	replayReadVolumeInvariant061(t, smallCost, e2eCost, smallReads, e2eReads, "imported schema parent full-stack")
}

func testReplayExplicitTypeRoot061(t *testing.T) {
	api, trace := replayFanoutFixture061(t)
	run := func() (v2EvalEnvelope, replayCost061, []replayRead061) {
		trace.takeReads()
		raw := v2Call(t, api, http.MethodPost, "/api/v1/eval", adminHeaders(), v2EvalReq("ROOTS", fanoutDir061, []string{fanoutType061}, map[string]any{"max_hops": 2}), http.StatusOK)
		return stage6Decode[v2EvalEnvelope](t, raw), stage6Decode[replayCost061](t, rawJSONObject(t, raw)["cost_metrics"]), trace.takeReads()
	}
	small, smallCost, smallReads := run()
	smallSnap := stage6Snapshot(t, small)
	if fact := domain.QueryFactStatus(*smallSnap, "subtype_of", fanoutType061, fanoutParent061); fact.Status != domain.StatusSupported {
		t.Fatalf("explicit type root did not derive parent subtype_of: %+v reads=%+v", fact, smallReads)
	}
	if err := replayReadScope061(smallReads); err != nil {
		t.Fatal(err)
	}
	// Fast O(1) complexity proof against 1,024 synthetic same-type members.
	trace.noise.addFanoutNoise(fanoutDir061, fanoutType061, 1024)
	large, largeCost, largeReads := run()
	largeSnap := stage6Snapshot(t, large)
	if fact := domain.QueryFactStatus(*largeSnap, "subtype_of", fanoutType061, fanoutParent061); fact.Status != domain.StatusSupported {
		t.Fatalf("explicit type root lost parent subtype_of after member growth: %+v reads=%+v", fact, largeReads)
	}
	if err := replayReadScope061(largeReads); err != nil {
		t.Fatal(err)
	}
	replayReadVolumeInvariant061(t, smallCost, largeCost, smallReads, largeReads, "explicit type root")

	// Small-dataset real full-stack E2E wiring smoke test.
	trace.noise.reset()
	replayGrowFanout061(t, api, 8)
	e2e, e2eCost, e2eReads := run()
	e2eSnap := stage6Snapshot(t, e2e)
	if fact := domain.QueryFactStatus(*e2eSnap, "subtype_of", fanoutType061, fanoutParent061); fact.Status != domain.StatusSupported {
		t.Fatalf("explicit type root lost parent subtype_of after persisted member growth: %+v reads=%+v", fact, e2eReads)
	}
	if err := replayReadScope061(e2eReads); err != nil {
		t.Fatal(err)
	}
	replayReadVolumeInvariant061(t, smallCost, e2eCost, smallReads, e2eReads, "explicit type root full-stack")
}

func testReplayNegativeSchemaBudget061(t *testing.T) {
	api, _ := replayFanoutFixture061(t)
	raw := v2Call(t, api, http.MethodPost, "/api/v1/eval", adminHeaders(),
		v2EvalReq("ROOTS", fanoutDir061, []string{fanoutRoot061}, map[string]any{"max_schema_rows_read": -1}), http.StatusBadRequest)
	got := stage6Decode[v2ErrorEnvelope](t, raw)
	if got.Code != "INVALID_INPUT" {
		t.Fatalf("negative max_schema_rows_read must return INVALID_INPUT: %s", raw)
	}
	zero := v2RootsEval(t, api, adminHeaders(), fanoutDir061, []string{fanoutRoot061}, map[string]any{"max_schema_rows_read": 0})
	if !zero.Publishable || !zero.Manifest.Complete {
		t.Fatalf("zero max_schema_rows_read must use the default budget: %+v", zero)
	}
	omitted := v2RootsEval(t, api, adminHeaders(), fanoutDir061, []string{fanoutRoot061}, map[string]any{"max_hops": 2})
	if !omitted.Publishable || !omitted.Manifest.Complete {
		t.Fatalf("omitted max_schema_rows_read must use the default budget: %+v", omitted)
	}
}
