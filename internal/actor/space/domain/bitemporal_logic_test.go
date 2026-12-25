package domain_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/dapr/go-sdk/actor"
	actorerr "github.com/dapr/go-sdk/actor/error"
	"github.com/dapr/go-sdk/actor/manager"

	"github.com/lonegunmanb/erya/internal/actor/space"
	spacedomain "github.com/lonegunmanb/erya/internal/actor/space/domain"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func btSchemaTerm(name string) domain.TermDef {
	return domain.TermDef{
		Name: name,
		Kind: domain.TermPredicate,
		Roles: []domain.RoleDef{
			{Name: "subject", EntityKind: "entity"},
			{Name: "object", EntityKind: "type"},
		},
		Lifecycle:   domain.LifecycleActive,
		OriginSpace: "/",
		Version:     1,
	}
}

func btNewDomain(t *testing.T) (space.SpaceDomain, *spacedomain.Logic) {
	t.Helper()
	state, err := domain.NewSpaceState("/test")
	if err != nil {
		t.Fatalf("NewSpaceState: %v", err)
	}
	layer := domain.NewOntologyLayer()
	for _, kind := range []string{"entity", "type"} {
		next, err := domain.RegisterTerm(nil, layer, domain.TermDef{
			Name: kind, Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive,
			OriginSpace: "/", Version: 1,
		})
		if err != nil {
			t.Fatalf("RegisterTerm(%s): %v", kind, err)
		}
		layer = next
	}
	for _, name := range []string{"instance_of", "subtype_of", "process_bind", "note"} {
		next, err := domain.RegisterTerm(nil, layer, btSchemaTerm(name))
		if err != nil {
			t.Fatalf("RegisterTerm(%s): %v", name, err)
		}
		layer = next
	}
	state.Ontology = layer
	return space.SpaceDomain{State: state}, &spacedomain.Logic{}
}

func btCaller() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"}
}

func btObservation(id string) domain.Observation {
	return domain.Observation{
		ID:         id,
		SpacePath:  "/test",
		SourceID:   "src:" + id,
		SourceKind: domain.SourceDirectRecord,
		Excerpt:    "excerpt " + id,
		Author:     btCaller(),
	}
}

func btClaim(id, obsID, predicate, subject, object string) domain.Claim {
	return domain.Claim{
		ID:            id,
		ObsID:         obsID,
		Predicate:     predicate,
		ArgMentionIDs: []string{subject, object},
		Polarity:      domain.PolarityPositive,
		Author:        btCaller(),
	}
}

func btIngestSeedObservation(t *testing.T, logic *spacedomain.Logic, dom space.SpaceDomain) space.SpaceDomain {
	t.Helper()
	next, err := logic.IngestObservation(space.SpaceCtrl{}, dom, space.IngestObservationReq{
		SpacePath:   "/test",
		Observation: btObservation("obs:seed"),
	})
	if err != nil {
		t.Fatalf("IngestObservation(obs:seed): %v", err)
	}
	return next
}

func TestSpaceBitemporal_PersistsEffectiveIntervalAndKnownAt(t *testing.T) {
	t.Parallel()
	dom, logic := btNewDomain(t)
	ctrl := space.SpaceCtrl{}

	durationStart := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	durationEnd := time.Date(2024, 6, 7, 8, 9, 10, 0, time.UTC)
	durationKnownAt := time.Date(2024, 7, 1, 12, 0, 0, 0, time.UTC)
	duration := domain.EffectiveInterval{
		Kind: domain.IntervalKindDuration, Start: durationStart, End: durationEnd,
	}
	dom, err := logic.IngestObservation(ctrl, dom, space.IngestObservationReq{
		SpacePath:         "/test",
		Observation:       btObservation("obs:duration"),
		EffectiveInterval: &duration,
		KnownAt:           &durationKnownAt,
	})
	if err != nil {
		t.Fatalf("IngestObservation(duration): %v", err)
	}

	uncertainEarliest := time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)
	uncertainLatest := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	uncertainKnownAt := time.Date(2024, 8, 1, 0, 0, 0, 0, time.UTC)
	uncertain := domain.EffectiveInterval{
		Kind: domain.IntervalKindUncertain, Earliest: uncertainEarliest, Latest: uncertainLatest,
	}
	dom, err = logic.IngestObservation(ctrl, dom, space.IngestObservationReq{
		SpacePath:         "/test",
		Observation:       btObservation("obs:uncertain"),
		EffectiveInterval: &uncertain,
		KnownAt:           &uncertainKnownAt,
	})
	if err != nil {
		t.Fatalf("IngestObservation(uncertain): %v", err)
	}

	claimKnownAt := time.Date(2024, 7, 2, 0, 0, 0, 0, time.UTC)
	dom, err = logic.IngestClaim(ctrl, dom, space.IngestClaimReq{
		SpacePath:         "/test",
		Claim:             btClaim("claim:duration", "obs:duration", "instance_of", "person:zhang", "type:person"),
		EffectiveInterval: &duration,
		KnownAt:           &claimKnownAt,
	})
	if err != nil {
		t.Fatalf("IngestClaim(duration): %v", err)
	}
	if len(dom.SchemaSubjectIndex["person:zhang"]) != 1 {
		t.Fatalf("schema subject index was not refreshed on claim ingestion: %v", dom.SchemaSubjectIndex)
	}

	raw, err := json.Marshal(dom)
	if err != nil {
		t.Fatalf("marshal SpaceDomain: %v", err)
	}
	if !strings.Contains(string(raw), `"effective_interval"`) || !strings.Contains(string(raw), `"known_at"`) {
		t.Fatalf("persisted JSON missing bitemporal fields: %s", raw)
	}
	var restored space.SpaceDomain
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatalf("unmarshal SpaceDomain: %v", err)
	}

	gotDuration := restored.ObservationMetadata["obs:duration"]
	if gotDuration.EffectiveInterval == nil || gotDuration.KnownAt == nil {
		t.Fatalf("duration metadata lost on restart: %+v", gotDuration)
	}
	if gotDuration.EffectiveInterval.Kind != domain.IntervalKindDuration ||
		!gotDuration.EffectiveInterval.Start.Equal(durationStart) ||
		!gotDuration.EffectiveInterval.End.Equal(durationEnd) ||
		!gotDuration.KnownAt.Equal(durationKnownAt) {
		t.Fatalf("duration metadata changed on restart: %+v", gotDuration)
	}

	gotUncertain := restored.ObservationMetadata["obs:uncertain"]
	if gotUncertain.EffectiveInterval == nil || gotUncertain.KnownAt == nil {
		t.Fatalf("uncertain metadata lost on restart: %+v", gotUncertain)
	}
	if gotUncertain.EffectiveInterval.Kind != domain.IntervalKindUncertain ||
		!gotUncertain.EffectiveInterval.Earliest.Equal(uncertainEarliest) ||
		!gotUncertain.EffectiveInterval.Latest.Equal(uncertainLatest) ||
		!gotUncertain.KnownAt.Equal(uncertainKnownAt) {
		t.Fatalf("uncertain metadata changed on restart: %+v", gotUncertain)
	}

	gotClaim := restored.ClaimMetadata["claim:duration"]
	if gotClaim.EffectiveInterval == nil || gotClaim.KnownAt == nil ||
		gotClaim.EffectiveInterval.Kind != domain.IntervalKindDuration ||
		!gotClaim.EffectiveInterval.Start.Equal(durationStart) ||
		!gotClaim.EffectiveInterval.End.Equal(durationEnd) ||
		!gotClaim.KnownAt.Equal(claimKnownAt) {
		t.Fatalf("claim metadata changed on restart: %+v", gotClaim)
	}

	sameReq := space.IngestObservationReq{
		SpacePath:         "/test",
		Observation:       btObservation("obs:duration"),
		EffectiveInterval: &duration,
		KnownAt:           &durationKnownAt,
	}
	if _, err := logic.IngestObservation(ctrl, dom, sameReq); err != nil {
		t.Fatalf("idempotent re-ingest rejected: %v", err)
	}
	conflictKnownAt := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := logic.IngestObservation(ctrl, dom, space.IngestObservationReq{
		SpacePath:         "/test",
		Observation:       btObservation("obs:duration"),
		EffectiveInterval: &duration,
		KnownAt:           &conflictKnownAt,
	}); !errors.Is(err, domain.ErrConflictingID) {
		t.Fatalf("conflicting bitemporal metadata must fail closed, got %v", err)
	}

	badInterval := domain.EffectiveInterval{
		Kind: domain.IntervalKindDuration, Start: durationEnd, End: durationStart,
	}
	if _, err := logic.IngestObservation(ctrl, dom, space.IngestObservationReq{
		SpacePath:         "/test",
		Observation:       btObservation("obs:bad-interval"),
		EffectiveInterval: &badInterval,
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("invalid effective interval must fail closed, got %v", err)
	}
	zeroKnownAt := time.Time{}
	if _, err := logic.IngestObservation(ctrl, dom, space.IngestObservationReq{
		SpacePath:   "/test",
		Observation: btObservation("obs:zero-known"),
		KnownAt:     &zeroKnownAt,
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("zero known_at must fail closed, got %v", err)
	}

	dom, err = logic.DecideIngestObservation(ctrl, dom, space.IngestObservationReq{
		SpacePath:   "/test",
		Observation: btObservation("obs:alias"),
	})
	if err != nil {
		t.Fatalf("DecideIngestObservation alias: %v", err)
	}
	if _, err := logic.DecideIngestClaim(ctrl, dom, space.IngestClaimReq{
		SpacePath: "/test",
		Claim:     btClaim("claim:alias", "obs:alias", "subtype_of", "type:dog", "type:animal"),
	}); err != nil {
		t.Fatalf("DecideIngestClaim alias: %v", err)
	}
}

func TestSpaceBitemporal_BoundedSchemaDepQueryReturnsExactTargets(t *testing.T) {
	t.Parallel()
	dom, logic := btNewDomain(t)
	ctrl := space.SpaceCtrl{}
	dom = btIngestSeedObservation(t, logic, dom)

	const bulk = 5000
	for i := 0; i < bulk; i++ {
		subject := fmt.Sprintf("person:p%04d", i)
		claimID := fmt.Sprintf("claim:bulk:%04d", i)
		claim := btClaim(claimID, "obs:seed", "instance_of", subject, "type:person")
		claim.Seq = 2
		dom.State.Ledger.Claims[claimID] = claim
	}
	targetClaims := []domain.Claim{
		btClaim("claim:target:instance", "obs:seed", "instance_of", "person:zhang", "type:person"),
		btClaim("claim:target:subtype", "obs:seed", "subtype_of", "person:zhang", "type:employee"),
		btClaim("claim:target:process", "obs:seed", "process_bind", "person:zhang", "process:onboard"),
		btClaim("claim:target:note", "obs:seed", "note", "person:zhang", "scalar:x"),
	}
	for i := range targetClaims {
		targetClaims[i].Seq = 2
		dom.State.Ledger.Claims[targetClaims[i].ID] = targetClaims[i]
	}

	dom.SchemaSubjectIndex = nil
	dom = btIngestSeedObservation(t, logic, dom)
	if got := len(dom.SchemaSubjectIndex["person:zhang"]); got != 3 {
		t.Fatalf("schema index for person:zhang = %d, want 3 (%v)", got, dom.SchemaSubjectIndex["person:zhang"])
	}
	if got := len(dom.SchemaSubjectIndex["type:person"]); got != 0 {
		t.Fatalf("schema index must not reverse-index type targets, got %d entries", got)
	}

	beforeRaw, err := json.Marshal(dom)
	if err != nil {
		t.Fatalf("marshal domain before query: %v", err)
	}
	resp, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:zhang"},
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("QuerySchemaDependencies: %v", err)
	}
	if len(resp.Facts) != 3 || resp.RowsRead != 3 || resp.Truncated || resp.NextCursor != "" {
		t.Fatalf("unexpected response: facts=%d rows=%d truncated=%v cursor=%q",
			len(resp.Facts), resp.RowsRead, resp.Truncated, resp.NextCursor)
	}
	wantPredicates := []string{"instance_of", "process_bind", "subtype_of"}
	gotPredicates := make([]string, 0, len(resp.Facts))
	for _, fact := range resp.Facts {
		gotPredicates = append(gotPredicates, fact.Predicate)
		if len(fact.Args) != 2 || fact.Args[0] != "person:zhang" {
			t.Fatalf("fact args not scoped to target: %+v", fact)
		}
		if fact.OriginSpacePath != "/test" || !slices.Equal(fact.NamespacedRoots, []string{"/test#obs:seed"}) {
			t.Fatalf("fact provenance mismatch: %+v", fact)
		}
	}
	slices.Sort(gotPredicates)
	if !slices.Equal(gotPredicates, wantPredicates) {
		t.Fatalf("predicates = %v, want %v", gotPredicates, wantPredicates)
	}

	again, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:zhang"},
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("QuerySchemaDependencies repeat: %v", err)
	}
	if !reflect.DeepEqual(resp, again) {
		t.Fatalf("schema dependency query is not deterministic:\n%+v\n%+v", resp, again)
	}
	afterRaw, err := json.Marshal(dom)
	if err != nil {
		t.Fatalf("marshal domain after query: %v", err)
	}
	if !reflect.DeepEqual(beforeRaw, afterRaw) {
		t.Fatal("QuerySchemaDependencies mutated the domain")
	}
	if len(dom.SchemaSubjectIndex["type:person"]) != 0 {
		t.Fatal("query mutated schema index")
	}

	typeResp, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: []string{"type:person"},
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("QuerySchemaDependencies(type:person): %v", err)
	}
	if len(typeResp.Facts) != 0 || typeResp.RowsRead != 0 || typeResp.Truncated {
		t.Fatalf("type target triggered reverse scan: %+v", typeResp)
	}
}

func TestSpaceBitemporal_SchemaDepQueryExceedingLimitReturnsCursorAndTruncated(t *testing.T) {
	t.Parallel()
	dom, logic := btNewDomain(t)
	ctrl := space.SpaceCtrl{}
	dom = btIngestSeedObservation(t, logic, dom)

	seedClaims := []domain.Claim{
		btClaim("claim:li:1", "obs:seed", "instance_of", "person:li", "type:person"),
		btClaim("claim:li:2", "obs:seed", "subtype_of", "person:li", "type:employee"),
		btClaim("claim:li:3", "obs:seed", "process_bind", "person:li", "process:onboard"),
		btClaim("claim:li:4", "obs:seed", "instance_of", "person:li", "type:manager"),
		btClaim("claim:li:5", "obs:seed", "subtype_of", "person:li", "type:leader"),
		btClaim("claim:li:future", "obs:seed", "instance_of", "person:li", "type:future"),
		btClaim("claim:li:note", "obs:seed", "note", "person:li", "scalar:x"),
	}
	for i := range seedClaims {
		seedClaims[i].Seq = 2
		if seedClaims[i].ID == "claim:li:future" {
			seedClaims[i].Seq = 10
		}
		dom.State.Ledger.Claims[seedClaims[i].ID] = seedClaims[i]
	}
	dom = btIngestSeedObservation(t, logic, dom)

	cut := uint64(7)
	req := space.QuerySchemaDepsReq{EntityIDs: []string{"person:li"}, Limit: 2, AsOfSeq: &cut}
	var collected []string
	var rowsRead int
	cursor := ""
	for page := 0; page < 3; page++ {
		req.Cursor = cursor
		resp, err := logic.QuerySchemaDependencies(ctrl, dom, req)
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		if resp.AsOfSeq == nil || *resp.AsOfSeq != cut {
			t.Fatalf("page %d did not echo as_of_seq: %+v", page, resp.AsOfSeq)
		}
		rowsRead += resp.RowsRead
		for _, fact := range resp.Facts {
			if fact.ClaimID == "claim:li:future" {
				t.Fatalf("historical cut leaked future claim: %+v", fact)
			}
			collected = append(collected, fact.ClaimID)
		}
		if page < 2 {
			if !resp.Truncated || resp.NextCursor == "" {
				t.Fatalf("page %d should be truncated with cursor: %+v", page, resp)
			}
			if resp.RowsRead != 2 {
				t.Fatalf("page %d rows_read = %d, want 2", page, resp.RowsRead)
			}
			cursor = resp.NextCursor
			continue
		}
		if resp.Truncated || resp.NextCursor != "" {
			t.Fatalf("final page should not be truncated: %+v", resp)
		}
		if resp.RowsRead != 1 {
			t.Fatalf("final page rows_read = %d, want 1 (must stop before post-cut posting)", resp.RowsRead)
		}
	}
	if len(collected) != 5 || rowsRead != 5 {
		t.Fatalf("collected %d facts with %d rows read, want 5 facts / 5 rows", len(collected), rowsRead)
	}
	slices.Sort(collected)
	wantIDs := []string{
		"claim:li:1", "claim:li:2", "claim:li:3", "claim:li:4", "claim:li:5",
	}
	if !slices.Equal(collected, wantIDs) {
		t.Fatalf("collected claim ids = %v, want %v", collected, wantIDs)
	}

	firstReq := space.QuerySchemaDepsReq{EntityIDs: []string{"person:li"}, Limit: 2, AsOfSeq: &cut}
	firstPage, err := logic.QuerySchemaDependencies(ctrl, dom, firstReq)
	if err != nil || firstPage.NextCursor == "" {
		t.Fatalf("first page failed: resp=%+v err=%v", firstPage, err)
	}
	otherCut := uint64(9)
	if _, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:li"}, Limit: 2, Cursor: firstPage.NextCursor, AsOfSeq: &otherCut,
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("cursor cut mismatch must fail closed, got %v", err)
	}
	if _, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:li"}, Limit: 2, Cursor: firstPage.NextCursor,
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("cursor cut presence mismatch must fail closed, got %v", err)
	}
	if _, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:li"}, Limit: 2, Cursor: "not-a-valid-cursor",
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("malformed cursor must fail closed, got %v", err)
	}

	zeroCut := uint64(0)
	zeroResp, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:li"}, Limit: 2, AsOfSeq: &zeroCut,
	})
	if err != nil {
		t.Fatalf("explicit zero cut: %v", err)
	}
	if len(zeroResp.Facts) != 0 || zeroResp.RowsRead != 0 || zeroResp.AsOfSeq == nil || *zeroResp.AsOfSeq != 0 {
		t.Fatalf("explicit zero cut should be empty and echoed: %+v", zeroResp)
	}

	if _, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:li"}, Limit: 0,
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("zero limit must fail closed, got %v", err)
	}
	if _, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: nil, Limit: 2,
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("empty entity ids must fail closed, got %v", err)
	}
	if _, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: []string{"   "}, Limit: 2,
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("blank entity id must fail closed, got %v", err)
	}
}

func TestSpaceBitemporal_Adversarial(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "zero_reverse_scan_on_type_target", run: btAdversarialZeroReverseScan},
		{name: "same_as_cluster_subject", run: btAdversarialSameAsSubject},
		{name: "blank_and_malformed_inputs", run: btAdversarialInputs},
		{name: "explicit_metadata_only_no_wall_clock", run: btAdversarialMetadata},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(t)
		})
	}
}

func btAdversarialZeroReverseScan(t *testing.T) {
	dom, logic := btNewDomain(t)
	ctrl := space.SpaceCtrl{}
	dom = btIngestSeedObservation(t, logic, dom)

	for i := 0; i < 50; i++ {
		subject := fmt.Sprintf("person:rev%02d", i)
		claimID := fmt.Sprintf("claim:rev:%02d", i)
		claim := btClaim(claimID, "obs:seed", "instance_of", subject, "type:person")
		claim.Seq = 2
		dom.State.Ledger.Claims[claimID] = claim
	}
	subtype := btClaim("claim:rev:subtype", "obs:seed", "subtype_of", "type:dog", "type:animal")
	subtype.Seq = 2
	dom.State.Ledger.Claims[subtype.ID] = subtype
	dom.SchemaSubjectIndex = nil
	dom = btIngestSeedObservation(t, logic, dom)

	for _, target := range []string{"type:person", "type:animal"} {
		resp, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
			EntityIDs: []string{target}, Limit: 10,
		})
		if err != nil {
			t.Fatalf("query(%s): %v", target, err)
		}
		if len(resp.Facts) != 0 || resp.RowsRead != 0 || resp.Truncated {
			t.Fatalf("reverse scan for %s: facts=%d rows=%d truncated=%v",
				target, len(resp.Facts), resp.RowsRead, resp.Truncated)
		}
	}
	resp, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: []string{"type:dog"}, Limit: 10,
	})
	if err != nil {
		t.Fatalf("query(type:dog): %v", err)
	}
	if len(resp.Facts) != 1 || resp.Facts[0].ClaimID != "claim:rev:subtype" || resp.RowsRead != 1 {
		t.Fatalf("subject type:dog should return its own subtype_of claim: %+v", resp)
	}
}

func btAdversarialSameAsSubject(t *testing.T) {
	dom, logic := btNewDomain(t)
	ctrl := space.SpaceCtrl{}
	dom = btIngestSeedObservation(t, logic, dom)

	claim := btClaim("claim:same", "obs:seed", "instance_of", "person:zhang_raw", "type:person")
	claim.Seq = 2
	dom.State.Ledger.Claims[claim.ID] = claim
	dom.State.Ledger.MentionLinks["link:same"] = domain.MentionLink{
		ID:             "link:same",
		ObsID:          "obs:seed",
		LeftMentionID:  "person:zhang",
		RightMentionID: "person:zhang_raw",
		Kind:           domain.MentionSameAs,
		Seq:            2,
		Author:         btCaller(),
	}
	dom = btIngestSeedObservation(t, logic, dom)

	resp, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:zhang"}, Limit: 10,
	})
	if err != nil {
		t.Fatalf("query same_as canonical: %v", err)
	}
	if len(resp.Facts) != 1 || resp.Facts[0].ClaimID != "claim:same" || resp.RowsRead != 1 {
		t.Fatalf("same_as canonical subject query failed: %+v", resp)
	}
	if resp.Facts[0].Args[0] != "person:zhang" {
		t.Fatalf("fact args not canonicalized: %+v", resp.Facts[0])
	}
}

func btAdversarialInputs(t *testing.T) {
	dom, logic := btNewDomain(t)
	ctrl := space.SpaceCtrl{}
	dom = btIngestSeedObservation(t, logic, dom)

	badInterval := domain.EffectiveInterval{
		Kind:     domain.IntervalKindUncertain,
		Earliest: time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC),
		Latest:   time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC),
	}
	if _, err := logic.IngestClaim(ctrl, dom, space.IngestClaimReq{
		SpacePath:         "/test",
		Claim:             btClaim("claim:bad", "obs:seed", "instance_of", "person:bad", "type:person"),
		EffectiveInterval: &badInterval,
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("invalid claim interval must fail closed, got %v", err)
	}
	if _, err := logic.IngestObservation(ctrl, dom, space.IngestObservationReq{
		SpacePath:   "/test",
		Observation: btObservation("obs:bad-space"),
		KnownAt:     func() *time.Time { zero := time.Time{}; return &zero }(),
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("zero known_at must fail closed, got %v", err)
	}
	cut := uint64(1)
	if _, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:any"}, Limit: 1, AsOfSeq: &cut, Cursor: "bogus",
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("bogus cursor must fail closed, got %v", err)
	}
}

func btAdversarialMetadata(t *testing.T) {
	dom, logic := btNewDomain(t)
	ctrl := space.SpaceCtrl{}
	fixedStart := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	fixedEnd := time.Date(2024, 5, 7, 7, 8, 9, 0, time.UTC)
	fixedKnown := time.Date(2024, 5, 8, 7, 8, 9, 0, time.UTC)
	interval := domain.EffectiveInterval{Kind: domain.IntervalKindDuration, Start: fixedStart, End: fixedEnd}
	dom, err := logic.IngestObservation(ctrl, dom, space.IngestObservationReq{
		SpacePath:         "/test",
		Observation:       btObservation("obs:fixed"),
		EffectiveInterval: &interval,
		KnownAt:           &fixedKnown,
	})
	if err != nil {
		t.Fatalf("IngestObservation fixed: %v", err)
	}
	meta := dom.ObservationMetadata["obs:fixed"]
	if meta.KnownAt == nil || !meta.KnownAt.Equal(fixedKnown) {
		t.Fatalf("known_at must be exactly the caller value: %+v", meta.KnownAt)
	}
	if meta.EffectiveInterval == nil || !meta.EffectiveInterval.Start.Equal(fixedStart) || !meta.EffectiveInterval.End.Equal(fixedEnd) {
		t.Fatalf("effective_interval must be exactly the caller value: %+v", meta.EffectiveInterval)
	}
}

func btActorHarness() *actorrt.MemHarness[*space.SpaceActor] {
	return actorrt.NewMemHarness(func() *space.SpaceActor {
		return space.NewSpaceActor(actorrt.Config[space.SpaceCtrl, space.SpaceDomain]{}, &spacedomain.Logic{})
	})
}

func btLoadPersistedEnvelope(
	t *testing.T,
	h *actorrt.MemHarness[*space.SpaceActor],
	actorID string,
) actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain] {
	t.Helper()
	var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
	if err := h.StateManager(actorID).Get(
		context.Background(), actorrt.KeyActorEnvelope, &env,
	); err != nil {
		t.Fatalf("load persisted envelope %s: %v", actorID, err)
	}
	return env
}

func btAssertBitemporalMetadata(
	t *testing.T,
	label string,
	got space.BitemporalMetadata,
	wantInterval domain.EffectiveInterval,
	wantKnown time.Time,
) {
	t.Helper()
	if got.EffectiveInterval == nil {
		t.Fatalf("%s: missing effective_interval", label)
	}
	gi := *got.EffectiveInterval
	if gi.Kind != wantInterval.Kind ||
		!gi.Start.Equal(wantInterval.Start) ||
		!gi.End.Equal(wantInterval.End) ||
		!gi.Earliest.Equal(wantInterval.Earliest) ||
		!gi.Latest.Equal(wantInterval.Latest) {
		t.Fatalf("%s: effective_interval = %+v, want %+v", label, gi, wantInterval)
	}
	if got.KnownAt == nil || !got.KnownAt.Equal(wantKnown) {
		t.Fatalf("%s: known_at = %v, want %v", label, got.KnownAt, wantKnown)
	}
}

func btLegacyJSONLoad(t *testing.T, dom space.SpaceDomain) space.SpaceDomain {
	t.Helper()
	legacy := dom
	legacy.SchemaSubjectIndex = nil
	legacy.SchemaMentionLinkIndex = nil
	legacy.SchemaTombstoneIndex = nil
	legacy.SchemaIndexVersion = 0
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal legacy domain: %v", err)
	}
	var loaded space.SpaceDomain
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatalf("unmarshal legacy domain: %v", err)
	}
	return loaded
}

func btQueryAllocBytes(
	t *testing.T,
	dom space.SpaceDomain,
	logic *spacedomain.Logic,
	req space.QuerySchemaDepsReq,
	check func(*space.QuerySchemaDepsResp),
) uint64 {
	t.Helper()
	ctrl := space.SpaceCtrl{}
	warm, err := logic.QuerySchemaDependencies(ctrl, dom, req)
	if err != nil {
		t.Fatalf("warm query: %v", err)
	}
	if check != nil {
		check(warm)
	}
	const reps = 50
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < reps; i++ {
		resp, err := logic.QuerySchemaDependencies(ctrl, dom, req)
		if err != nil {
			t.Fatalf("query[%d]: %v", i, err)
		}
		if check != nil {
			check(resp)
		}
	}
	runtime.ReadMemStats(&after)
	return (after.TotalAlloc - before.TotalAlloc) / reps
}

func btAssertBoundedAlloc(t *testing.T, label string, small, large uint64) {
	t.Helper()
	t.Logf("%s alloc: small=%d B/op large=%d B/op", label, small, large)
	if large > small+16*1024 {
		t.Fatalf("%s allocation grows with unrelated rows: 32 rows %d B/op, 5000 rows %d B/op",
			label, small, large)
	}
}

func btColdQueryAllocBytes(
	t *testing.T,
	dom space.SpaceDomain,
	logic *spacedomain.Logic,
	req space.QuerySchemaDepsReq,
	check func(*space.QuerySchemaDepsResp),
) uint64 {
	t.Helper()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	resp, err := logic.QuerySchemaDependencies(space.SpaceCtrl{}, dom, req)
	if err != nil {
		t.Fatalf("cold query: %v", err)
	}
	if check != nil {
		check(resp)
	}
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func btBuildInboundInstanceDomain(
	t *testing.T,
	n int,
) (space.SpaceDomain, *spacedomain.Logic) {
	t.Helper()
	dom, logic := btNewDomain(t)
	dom = btIngestSeedObservation(t, logic, dom)
	for i := 0; i < n; i++ {
		subject := fmt.Sprintf("person:%05d", i)
		claim := btClaim(fmt.Sprintf("claim:%05d", i), "obs:seed", "instance_of", subject, "type:person")
		claim.Seq = 2
		dom.State.Ledger.Claims[claim.ID] = claim
	}
	dom.RebuildSchemaIndexes()
	return dom, logic
}

// QC-001: a type target page must not traverse inbound instance_of rows.
func TestSpaceBitemporal_QC001TypeTargetPageBoundedAndLegacyPrepared(t *testing.T) {
	type allocCosts struct {
		current, historical                  uint64
		legacyCurrent, legacyHistorical      uint64
		coldCurrent, coldHistorical          uint64
		coldLegacyCurrent, coldLegacyHistory uint64
	}
	cost := func(label string, n int) allocCosts {
		t.Helper()
		dom, logic := btBuildInboundInstanceDomain(t, n)
		if got := len(dom.SchemaSubjectIndex["type:person"]); got != 0 {
			t.Fatalf("%s: type target indexed as subject with %d postings", label, got)
		}
		cut := uint64(2)
		req := space.QuerySchemaDepsReq{EntityIDs: []string{"type:person"}, Limit: 1}
		zeroCheck := func(wantCut *uint64) func(*space.QuerySchemaDepsResp) {
			return func(resp *space.QuerySchemaDepsResp) {
				if len(resp.Facts) != 0 || resp.RowsRead != 0 || resp.Truncated {
					t.Fatalf("%s type target page traversed inbound rows: %+v", label, resp)
				}
				if wantCut == nil {
					if resp.AsOfSeq != nil {
						t.Fatalf("%s current response echoed cut %v", label, *resp.AsOfSeq)
					}
				} else if resp.AsOfSeq == nil || *resp.AsOfSeq != *wantCut {
					t.Fatalf("%s historical response cut = %v, want %d", label, resp.AsOfSeq, *wantCut)
				}
			}
		}
		var out allocCosts
		out.coldCurrent = btColdQueryAllocBytes(t, dom, logic, req, zeroCheck(nil))
		histReq := req
		histReq.AsOfSeq = &cut
		out.coldHistorical = btColdQueryAllocBytes(t, dom, logic, histReq, zeroCheck(&cut))
		out.current = btQueryAllocBytes(t, dom, logic, req, zeroCheck(nil))
		out.historical = btQueryAllocBytes(t, dom, logic, histReq, zeroCheck(&cut))

		legacy := btLegacyJSONLoad(t, dom)
		if legacy.SchemaIndexVersion == 0 || len(legacy.SchemaSubjectIndex) != n {
			t.Fatalf("%s: legacy load did not prepare subject index: version=%d keys=%d want=%d",
				label, legacy.SchemaIndexVersion, len(legacy.SchemaSubjectIndex), n)
		}
		versionBefore := legacy.SchemaIndexVersion
		out.coldLegacyCurrent = btColdQueryAllocBytes(t, legacy, logic, req, zeroCheck(nil))
		out.coldLegacyHistory = btColdQueryAllocBytes(t, legacy, logic, histReq, zeroCheck(&cut))
		if legacy.SchemaIndexVersion != versionBefore || len(legacy.SchemaSubjectIndex) != n {
			t.Fatalf("%s: page rebuilt or mutated prepared legacy index", label)
		}
		out.legacyCurrent = btQueryAllocBytes(t, legacy, logic, req, zeroCheck(nil))
		out.legacyHistorical = btQueryAllocBytes(t, legacy, logic, histReq, zeroCheck(&cut))
		return out
	}

	small := cost("small", 32)
	large := cost("large", 5000)
	btAssertBoundedAlloc(t, "QC001 current", small.current, large.current)
	btAssertBoundedAlloc(t, "QC001 historical", small.historical, large.historical)
	btAssertBoundedAlloc(t, "QC001 legacy current", small.legacyCurrent, large.legacyCurrent)
	btAssertBoundedAlloc(t, "QC001 legacy historical", small.legacyHistorical, large.legacyHistorical)
	btAssertBoundedAlloc(t, "QC001 cold current", small.coldCurrent, large.coldCurrent)
	btAssertBoundedAlloc(t, "QC001 cold historical", small.coldHistorical, large.coldHistorical)
	btAssertBoundedAlloc(t, "QC001 cold legacy current", small.coldLegacyCurrent, large.coldLegacyCurrent)
	btAssertBoundedAlloc(t, "QC001 cold legacy historical", small.coldLegacyHistory, large.coldLegacyHistory)
}

func btBuildSameSubjectDomain(
	t *testing.T,
	n int,
) (space.SpaceDomain, *spacedomain.Logic) {
	t.Helper()
	dom, logic := btNewDomain(t)
	dom = btIngestSeedObservation(t, logic, dom)
	for i := 0; i < n; i++ {
		claim := btClaim(fmt.Sprintf("claim:%05d", i), "obs:seed", "instance_of", "person:target", "type:person")
		claim.Seq = 2
		dom.State.Ledger.Claims[claim.ID] = claim
	}
	dom.RebuildSchemaIndexes()
	return dom, logic
}

// QC-002: page work is bounded by Limit, not by remaining bucket size.
func TestSpaceBitemporal_QC002SameSubjectPagesBoundedAndNoDuplicate(t *testing.T) {
	cost := func(label string, n int) uint64 {
		t.Helper()
		dom, logic := btBuildSameSubjectDomain(t, n)
		ctrl := space.SpaceCtrl{}
		req := space.QuerySchemaDepsReq{EntityIDs: []string{"person:target"}, Limit: 1}
		first, err := logic.QuerySchemaDependencies(ctrl, dom, req)
		if err != nil {
			t.Fatalf("%s first page: %v", label, err)
		}
		if len(first.Facts) != 1 || first.Facts[0].ClaimID != "claim:00000" ||
			first.RowsRead != 1 || !first.Truncated || first.NextCursor == "" {
			t.Fatalf("%s first page = %+v", label, first)
		}
		secondReq := space.QuerySchemaDepsReq{
			EntityIDs: []string{"person:target"}, Limit: 1, Cursor: first.NextCursor,
		}
		second, err := logic.QuerySchemaDependencies(ctrl, dom, secondReq)
		if err != nil {
			t.Fatalf("%s second page: %v", label, err)
		}
		if len(second.Facts) != 1 || second.Facts[0].ClaimID != "claim:00001" ||
			second.Facts[0].ClaimID == first.Facts[0].ClaimID ||
			second.RowsRead != 1 || !second.Truncated {
			t.Fatalf("%s second page = %+v (first=%+v)", label, second, first)
		}
		const reps = 50
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for i := 0; i < reps; i++ {
			p1, err := logic.QuerySchemaDependencies(ctrl, dom, req)
			if err != nil || len(p1.Facts) != 1 || p1.Facts[0].ClaimID != "claim:00000" ||
				p1.RowsRead != 1 || !p1.Truncated {
				t.Fatalf("%s page1[%d] = %+v, %v", label, i, p1, err)
			}
			p2, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
				EntityIDs: []string{"person:target"}, Limit: 1, Cursor: p1.NextCursor,
			})
			if err != nil || len(p2.Facts) != 1 || p2.Facts[0].ClaimID != "claim:00001" ||
				p2.RowsRead != 1 {
				t.Fatalf("%s page2[%d] = %+v, %v", label, i, p2, err)
			}
		}
		runtime.ReadMemStats(&after)
		return (after.TotalAlloc - before.TotalAlloc) / reps
	}
	small := cost("small", 32)
	large := cost("large", 5000)
	btAssertBoundedAlloc(t, "QC002 first+continuation", small, large)
}

// QC-003: activated SpaceActor ingestion persists explicit metadata across reactivation.
func TestSpaceBitemporal_QC003ActorPersistsBitemporalMetadata(t *testing.T) {
	h := btActorHarness()
	ctx := context.Background()
	actor := h.GetOrActivate("/test")
	base, _ := btNewDomain(t)
	ancestors := []domain.OntologyLayer{base.State.Ontology}

	obsStart := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	obsEnd := time.Date(2024, 6, 7, 8, 9, 10, 0, time.UTC)
	obsKnown := time.Date(2024, 7, 1, 12, 0, 0, 0, time.UTC)
	obsInterval := domain.EffectiveInterval{Kind: domain.IntervalKindDuration, Start: obsStart, End: obsEnd}
	obsResp, err := actor.IngestObservation(ctx, space.IngestObservationReq{
		SpacePath:         "/test",
		Observation:       btObservation("obs:actor"),
		EffectiveInterval: &obsInterval,
		KnownAt:           &obsKnown,
	})
	if err != nil || !obsResp.Accepted || obsResp.Seq == 0 {
		t.Fatalf("actor IngestObservation: resp=%+v err=%v", obsResp, err)
	}

	claimEarliest := time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)
	claimLatest := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	claimKnown := time.Date(2024, 8, 1, 0, 0, 0, 0, time.UTC)
	claimInterval := domain.EffectiveInterval{
		Kind: domain.IntervalKindUncertain, Earliest: claimEarliest, Latest: claimLatest,
	}
	claimResp, err := actor.IngestClaim(ctx, space.IngestClaimReq{
		SpacePath:          "/test",
		Claim:              btClaim("claim:actor", "obs:actor", "instance_of", "person:actor", "type:person"),
		EffectiveInterval:  &claimInterval,
		KnownAt:            &claimKnown,
		AncestorOntologies: ancestors,
	})
	if err != nil || !claimResp.Accepted || claimResp.Seq <= obsResp.Seq {
		t.Fatalf("actor IngestClaim: resp=%+v err=%v (obs seq %d)", claimResp, err, obsResp.Seq)
	}

	h.SimulateDeactivate("/test")
	reactivated := h.GetOrActivate("/test")
	env := btLoadPersistedEnvelope(t, h, "/test")
	if _, ok := env.Domain.State.Ledger.Observations["obs:actor"]; !ok {
		t.Fatal("obs:actor missing from reactivated actor envelope")
	}
	if _, ok := env.Domain.State.Ledger.Claims["claim:actor"]; !ok {
		t.Fatal("claim:actor missing from reactivated actor envelope")
	}
	btAssertBitemporalMetadata(t, "actor obs:actor", env.Domain.ObservationMetadata["obs:actor"], obsInterval, obsKnown)
	btAssertBitemporalMetadata(t, "actor claim:actor", env.Domain.ClaimMetadata["claim:actor"], claimInterval, claimKnown)

	savesBefore := h.StateManager("/test").SaveCount()
	query, err := reactivated.QuerySchemaDependencies(ctx, space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:actor"}, Limit: 10,
	})
	if err != nil {
		t.Fatalf("reactivated QuerySchemaDependencies: %v", err)
	}
	if len(query.Facts) != 1 || query.Facts[0].ClaimID != "claim:actor" ||
		query.RowsRead != 1 || query.Truncated {
		t.Fatalf("reactivated schema query = %+v", query)
	}
	fact := query.Facts[0]
	if fact.OriginSpacePath != "/test" || !slices.Equal(fact.NamespacedRoots, []string{"/test#obs:actor"}) {
		t.Fatalf("reactivated fact provenance = %+v", fact)
	}
	if got := h.StateManager("/test").SaveCount(); got != savesBefore {
		t.Fatalf("read-only actor query saved state: saves %d -> %d", savesBefore, got)
	}
}

// QC-004: continuation at one historical cut is stable across post-cut writes.
func TestSpaceBitemporal_QC004HistoricalCursorStable(t *testing.T) {
	dom, logic := btNewDomain(t)
	ctrl := space.SpaceCtrl{}
	dom = btIngestSeedObservation(t, logic, dom)
	put := func(id string) {
		t.Helper()
		next, err := logic.IngestClaim(ctrl, dom, space.IngestClaimReq{
			SpacePath: "/test",
			Claim:     btClaim(id, "obs:seed", "instance_of", "person:lee", "type:person"),
		})
		if err != nil {
			t.Fatalf("IngestClaim(%s): %v", id, err)
		}
		dom = next
	}
	put("claim:b")
	put("claim:c")
	cut := dom.State.NextSeq - 1
	req := space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:lee"}, Limit: 1, AsOfSeq: &cut,
	}
	first, err := logic.QuerySchemaDependencies(ctrl, dom, req)
	if err != nil || len(first.Facts) != 1 || first.Facts[0].ClaimID != "claim:b" ||
		!first.Truncated || first.NextCursor == "" {
		t.Fatalf("first historical page = %+v, %v", first, err)
	}
	put("claim:a")
	req.Cursor = first.NextCursor
	second, err := logic.QuerySchemaDependencies(ctrl, dom, req)
	if err != nil {
		t.Fatalf("second historical page: %v", err)
	}
	if len(second.Facts) != 1 || second.Facts[0].ClaimID != "claim:c" {
		t.Fatalf("second historical page = %+v, want only claim:c", second)
	}
	if second.Facts[0].ClaimID == first.Facts[0].ClaimID {
		t.Fatalf("historical cursor replayed %s", second.Facts[0].ClaimID)
	}
	if second.Truncated || second.NextCursor != "" {
		t.Fatalf("historical continuation must not expose post-cut claim:a: %+v", second)
	}
}

// QC-005: ingestion rejects cross-space paths and namespaces accepted evidence correctly.
func TestSpaceBitemporal_QC005IngestRejectsWrongSpace(t *testing.T) {
	h := btActorHarness()
	ctx := context.Background()
	actor := h.GetOrActivate("/test")
	base, _ := btNewDomain(t)
	ancestors := []domain.OntologyLayer{base.State.Ontology}

	seed, err := actor.IngestObservation(ctx, space.IngestObservationReq{
		SpacePath: "/test", Observation: btObservation("obs:seed"),
	})
	if err != nil || !seed.Accepted {
		t.Fatalf("seed observation: resp=%+v err=%v", seed, err)
	}
	before := btLoadPersistedEnvelope(t, h, "/test")
	savesBefore := h.StateManager("/test").SaveCount()

	foreignObs := btObservation("obs:foreign")
	foreignObs.SpacePath = "/other"
	if _, err := actor.IngestObservation(ctx, space.IngestObservationReq{
		SpacePath: "/test", Observation: foreignObs,
	}); err == nil {
		t.Fatal("observation sourced from /other was accepted into /test ledger")
	}
	if _, err := actor.IngestClaim(ctx, space.IngestClaimReq{
		SpacePath:          "/other",
		Claim:              btClaim("claim:foreign", "obs:seed", "instance_of", "person:zhang", "type:person"),
		AncestorOntologies: ancestors,
	}); err == nil {
		t.Fatal("claim routed to /other was accepted into /test ledger")
	}
	afterRejected := btLoadPersistedEnvelope(t, h, "/test")
	if afterRejected.Domain.State.NextSeq != before.Domain.State.NextSeq {
		t.Fatalf("rejected cross-space ingest moved NextSeq: %d -> %d",
			before.Domain.State.NextSeq, afterRejected.Domain.State.NextSeq)
	}
	if len(afterRejected.Domain.State.Ledger.Observations) != len(before.Domain.State.Ledger.Observations) ||
		len(afterRejected.Domain.State.Ledger.Claims) != len(before.Domain.State.Ledger.Claims) {
		t.Fatalf("rejected cross-space ingest mutated ledger: %+v", afterRejected.Domain.State.Ledger)
	}
	if got := h.StateManager("/test").SaveCount(); got != savesBefore {
		t.Fatalf("rejected cross-space ingest saved state: saves %d -> %d", savesBefore, got)
	}
	if _, ok := afterRejected.Domain.State.Ledger.Observations["obs:foreign"]; ok {
		t.Fatal("foreign observation persisted in /test ledger")
	}
	if _, ok := afterRejected.Domain.State.Ledger.Claims["claim:foreign"]; ok {
		t.Fatal("foreign claim persisted in /test ledger")
	}

	sameObs, err := actor.IngestObservation(ctx, space.IngestObservationReq{
		SpacePath: "/test", Observation: btObservation("obs:same"),
	})
	if err != nil || !sameObs.Accepted || sameObs.Seq == 0 {
		t.Fatalf("same-space observation: resp=%+v err=%v", sameObs, err)
	}
	sameClaim, err := actor.IngestClaim(ctx, space.IngestClaimReq{
		SpacePath:          "/test",
		Claim:              btClaim("claim:same", "obs:same", "instance_of", "person:zhang", "type:person"),
		AncestorOntologies: ancestors,
	})
	if err != nil || !sameClaim.Accepted || sameClaim.Seq <= sameObs.Seq {
		t.Fatalf("same-space claim: resp=%+v err=%v", sameClaim, err)
	}
	query, err := actor.QuerySchemaDependencies(ctx, space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:zhang"}, Limit: 10,
	})
	if err != nil || len(query.Facts) != 1 || query.Facts[0].ClaimID != "claim:same" {
		t.Fatalf("same-space schema query = %+v, %v", query, err)
	}
	fact := query.Facts[0]
	if fact.OriginSpacePath != "/test" || !slices.Equal(fact.NamespacedRoots, []string{"/test#obs:same"}) {
		t.Fatalf("same-space fact not /test-namespaced: %+v", fact)
	}
}

// QC-006: fresh ingestion never backdates an already issued knowledge cut.
func TestSpaceBitemporal_QC006FreshIngestNeverBackdatesCut(t *testing.T) {
	dom, logic := btNewDomain(t)
	ctrl := space.SpaceCtrl{}
	dom = btIngestSeedObservation(t, logic, dom)
	cut := dom.State.NextSeq - 1
	if cut == 0 {
		t.Fatalf("seed observation did not establish a cut: %+v", dom.State)
	}

	obsStart := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	obsEnd := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	obsKnown := time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)
	obsInterval := domain.EffectiveInterval{Kind: domain.IntervalKindDuration, Start: obsStart, End: obsEnd}
	lateObs := btObservation("obs:late")
	lateObs.Seq = cut
	dom, err := logic.IngestObservation(ctrl, dom, space.IngestObservationReq{
		SpacePath:         "/test",
		Observation:       lateObs,
		EffectiveInterval: &obsInterval,
		KnownAt:           &obsKnown,
	})
	if err != nil {
		t.Fatalf("IngestObservation(obs:late): %v", err)
	}
	savedObs := dom.State.Ledger.Observations["obs:late"]
	if savedObs.Seq <= cut {
		t.Fatalf("fresh observation inserted at issued cut: seq=%d cut=%d", savedObs.Seq, cut)
	}

	claimEarliest := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	claimLatest := time.Date(2024, 4, 1, 0, 0, 0, 0, time.UTC)
	claimKnown := time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC)
	claimInterval := domain.EffectiveInterval{
		Kind: domain.IntervalKindUncertain, Earliest: claimEarliest, Latest: claimLatest,
	}
	lateClaim := btClaim("claim:late", "obs:late", "instance_of", "person:late", "type:person")
	lateClaim.Seq = cut
	dom, err = logic.IngestClaim(ctrl, dom, space.IngestClaimReq{
		SpacePath:         "/test",
		Claim:             lateClaim,
		EffectiveInterval: &claimInterval,
		KnownAt:           &claimKnown,
	})
	if err != nil {
		t.Fatalf("IngestClaim(claim:late): %v", err)
	}
	savedClaim := dom.State.Ledger.Claims["claim:late"]
	if savedClaim.Seq <= cut {
		t.Fatalf("fresh claim inserted at issued cut: seq=%d cut=%d", savedClaim.Seq, cut)
	}
	if dom.State.NextSeq <= savedClaim.Seq {
		t.Fatalf("NextSeq=%d must advance past late claim seq=%d", dom.State.NextSeq, savedClaim.Seq)
	}
	historical, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:late"}, Limit: 10, AsOfSeq: &cut,
	})
	if err != nil {
		t.Fatalf("historical query at issued cut: %v", err)
	}
	if len(historical.Facts) != 0 {
		t.Fatalf("post-cut claim visible at earlier issued cut %d: %+v", cut, historical)
	}
	current, err := logic.QuerySchemaDependencies(ctrl, dom, space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:late"}, Limit: 10,
	})
	if err != nil || len(current.Facts) != 1 || current.Facts[0].ClaimID != "claim:late" {
		t.Fatalf("post-cut claim missing from current state: %+v, %v", current, err)
	}
	btAssertBitemporalMetadata(t, "late obs:late", dom.ObservationMetadata["obs:late"], obsInterval, obsKnown)
	btAssertBitemporalMetadata(t, "late claim:late", dom.ClaimMetadata["claim:late"], claimInterval, claimKnown)
}

// QC-008: timed claim ingestion resolves the inherited ancestor ontology.
func TestSpaceBitemporal_QC008TimedClaimUsesInheritedOntology(t *testing.T) {
	f := newSpaceFixture(t)
	ctx := context.Background()
	baseReq := spaceMutationReq(
		f, "/china", "obs:seed", "person:seed", "claim:seed",
		"flagged", "person", "record", f.admin,
	)
	if resp := f.apply(baseReq); !resp.Accepted {
		t.Fatalf("ordinary root-predicate mutation on child /china rejected: %+v", resp)
	}
	claim := baseReq.Mutation.Claims[0]
	claim.ID = "claim:timed"
	earliest := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
	latest := time.Date(2025, 2, 3, 0, 0, 0, 0, time.UTC)
	known := time.Date(2025, 3, 4, 0, 0, 0, 0, time.UTC)
	interval := domain.EffectiveInterval{
		Kind: domain.IntervalKindUncertain, Earliest: earliest, Latest: latest,
	}
	resp, err := f.actor("/china").IngestClaim(ctx, space.IngestClaimReq{
		SpacePath:         "/china",
		Claim:             claim,
		EffectiveInterval: &interval,
		KnownAt:           &known,
		Catalog:           &f.cat,
	})
	if err != nil || !resp.Accepted {
		t.Fatalf("timed inherited claim rejected: resp=%+v err=%v", resp, err)
	}

	f.harness.SimulateDeactivate("/china")
	reactivated := f.actor("/china")
	env := f.envelope("/china")
	if _, ok := env.Domain.State.Ledger.Claims["claim:timed"]; !ok {
		t.Fatal("claim:timed missing after actor reactivation")
	}
	btAssertBitemporalMetadata(t, "inherited claim:timed", env.Domain.ClaimMetadata["claim:timed"], interval, known)

	unknown := claim
	unknown.ID = "claim:unknown"
	unknown.Predicate = "definitely_unknown_predicate"
	if _, err := reactivated.IngestClaim(ctx, space.IngestClaimReq{
		SpacePath: "/china", Claim: unknown, Catalog: &f.cat,
	}); err == nil {
		t.Fatal("timed claim with truly unknown predicate was accepted")
	}
	after := f.envelope("/china")
	if _, ok := after.Domain.State.Ledger.Claims["claim:unknown"]; ok {
		t.Fatal("rejected unknown-predicate claim persisted")
	}
}

func btWarmActorTypePageAllocBytes(t *testing.T, n int) uint64 {
	t.Helper()
	h := btActorHarness()
	ctx := context.Background()
	dom, _ := btBuildInboundInstanceDomain(t, n)
	var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
	env.Domain = dom
	sm := h.StateManager("/test")
	if err := sm.Set(ctx, actorrt.KeyActorEnvelope, env); err != nil {
		t.Fatalf("persist %d-instance envelope: %v", n, err)
	}
	if err := sm.Save(ctx); err != nil {
		t.Fatalf("save %d-instance envelope: %v", n, err)
	}
	a := h.GetOrActivate("/test")
	req := space.QuerySchemaDepsReq{EntityIDs: []string{"type:person"}, Limit: 1}
	check := func(resp *space.QuerySchemaDepsResp) {
		t.Helper()
		if len(resp.Facts) != 0 || resp.RowsRead != 0 || resp.Truncated || resp.NextCursor != "" {
			t.Fatalf("%d-instance warm type page = %+v", n, resp)
		}
	}
	savesBefore := sm.SaveCount()
	warm, err := a.QuerySchemaDependencies(ctx, req)
	if err != nil {
		t.Fatalf("warm actor page (n=%d): %v", n, err)
	}
	check(warm)
	const reps = 50
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < reps; i++ {
		resp, err := a.QuerySchemaDependencies(ctx, req)
		if err != nil {
			t.Fatalf("warm actor page[%d] (n=%d): %v", i, n, err)
		}
		check(resp)
	}
	runtime.ReadMemStats(&after)
	if got := sm.SaveCount(); got != savesBefore {
		t.Fatalf("warm actor query saved state: saves %d -> %d", savesBefore, got)
	}
	return (after.TotalAlloc - before.TotalAlloc) / reps
}

// QC-010: warm actor pages use a cached query view independent of inbound rows.
func TestSpaceBitemporal_QC010ActorWarmPageBoundedAndInvalidated(t *testing.T) {
	small := btWarmActorTypePageAllocBytes(t, 32)
	large := btWarmActorTypePageAllocBytes(t, 5000)
	btAssertBoundedAlloc(t, "QC010 warm actor page", small, large)

	h := btActorHarness()
	ctx := context.Background()
	dom, logic := btNewDomain(t)
	dom = btIngestSeedObservation(t, logic, dom)
	var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
	env.Domain = dom
	sm := h.StateManager("/test")
	if err := sm.Set(ctx, actorrt.KeyActorEnvelope, env); err != nil {
		t.Fatalf("persist mutation envelope: %v", err)
	}
	if err := sm.Save(ctx); err != nil {
		t.Fatalf("save mutation envelope: %v", err)
	}
	a := h.GetOrActivate("/test")
	ancestors := []domain.OntologyLayer{dom.State.Ontology}
	req := space.QuerySchemaDepsReq{EntityIDs: []string{"person:actor"}, Limit: 10}
	empty, err := a.QuerySchemaDependencies(ctx, req)
	if err != nil || len(empty.Facts) != 0 || empty.RowsRead != 0 {
		t.Fatalf("initial actor page = %+v, %v", empty, err)
	}

	if _, err := a.IngestObservation(ctx, space.IngestObservationReq{
		SpacePath: "/test", Observation: btObservation("obs:actor"),
	}); err != nil {
		t.Fatalf("actor observation mutation: %v", err)
	}
	if _, err := a.IngestClaim(ctx, space.IngestClaimReq{
		SpacePath:          "/test",
		Claim:              btClaim("claim:actor-1", "obs:actor", "instance_of", "person:actor", "type:person"),
		AncestorOntologies: ancestors,
	}); err != nil {
		t.Fatalf("actor claim mutation: %v", err)
	}
	afterMutation, err := a.QuerySchemaDependencies(ctx, req)
	if err != nil || len(afterMutation.Facts) != 1 ||
		afterMutation.Facts[0].ClaimID != "claim:actor-1" || afterMutation.RowsRead != 1 {
		t.Fatalf("actor page after committed mutation = %+v, %v", afterMutation, err)
	}

	sm.FailNextSave(errors.New("forced save failure"))
	if _, err := a.IngestClaim(ctx, space.IngestClaimReq{
		SpacePath:          "/test",
		Claim:              btClaim("claim:actor-2", "obs:actor", "instance_of", "person:actor", "type:person"),
		AncestorOntologies: ancestors,
	}); err == nil {
		t.Fatal("failed save mutation unexpectedly succeeded")
	}
	afterFailure, err := a.QuerySchemaDependencies(ctx, req)
	if err != nil || len(afterFailure.Facts) != 1 ||
		afterFailure.Facts[0].ClaimID != "claim:actor-1" || afterFailure.RowsRead != 1 {
		t.Fatalf("actor page after failed save = %+v, %v", afterFailure, err)
	}
	persisted := btLoadPersistedEnvelope(t, h, "/test")
	if _, ok := persisted.Domain.State.Ledger.Claims["claim:actor-2"]; ok {
		t.Fatal("failed save unexpectedly persisted claim:actor-2")
	}
}

// QC-011: explicit-cut pages stop at the first posting newer than the cut.
func TestSpaceBitemporal_QC011HistoricalPageStopsAtCut(t *testing.T) {
	dom, logic := btNewDomain(t)
	ctrl := space.SpaceCtrl{}
	dom = btIngestSeedObservation(t, logic, dom)
	cut := dom.State.NextSeq - 1
	req := space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:lee"}, Limit: 1, AsOfSeq: &cut,
	}
	before, err := logic.QuerySchemaDependencies(ctrl, dom, req)
	if err != nil || len(before.Facts) != 0 || before.RowsRead != 0 ||
		before.Truncated || before.NextCursor != "" {
		t.Fatalf("empty saved-cut page before claims = %+v, %v", before, err)
	}
	for i := 1; i <= 2; i++ {
		claim := btClaim(
			fmt.Sprintf("claim:lee:%d", i), "obs:seed",
			"instance_of", "person:lee", "type:person",
		)
		dom, err = logic.IngestClaim(ctrl, dom, space.IngestClaimReq{
			SpacePath: "/test", Claim: claim,
		})
		if err != nil {
			t.Fatalf("IngestClaim(person:lee #%d): %v", i, err)
		}
	}
	after, err := logic.QuerySchemaDependencies(ctrl, dom, req)
	if err != nil || len(after.Facts) != 0 || after.RowsRead != 0 ||
		after.Truncated || after.NextCursor != "" {
		t.Fatalf("saved-cut page consumed post-cut postings = %+v, %v", after, err)
	}

	inCutDom, inCutLogic := btNewDomain(t)
	inCutDom = btIngestSeedObservation(t, inCutLogic, inCutDom)
	inCutDom, err = inCutLogic.IngestClaim(ctrl, inCutDom, space.IngestClaimReq{
		SpacePath: "/test",
		Claim:     btClaim("claim:lee:in", "obs:seed", "instance_of", "person:lee", "type:person"),
	})
	if err != nil {
		t.Fatalf("IngestClaim(claim:lee:in): %v", err)
	}
	inCut := inCutDom.State.NextSeq - 1
	for i := 1; i <= 2; i++ {
		inCutDom, err = inCutLogic.IngestClaim(ctrl, inCutDom, space.IngestClaimReq{
			SpacePath: "/test",
			Claim: btClaim(
				fmt.Sprintf("claim:lee:later:%d", i), "obs:seed",
				"instance_of", "person:lee", "type:person",
			),
		})
		if err != nil {
			t.Fatalf("IngestClaim(later #%d): %v", i, err)
		}
	}
	oneReq := space.QuerySchemaDepsReq{
		EntityIDs: []string{"person:lee"}, Limit: 2, AsOfSeq: &inCut,
	}
	one, err := inCutLogic.QuerySchemaDependencies(ctrl, inCutDom, oneReq)
	if err != nil || len(one.Facts) != 1 || one.Facts[0].ClaimID != "claim:lee:in" ||
		one.RowsRead != 1 || one.Truncated || one.NextCursor != "" {
		t.Fatalf("saved-cut page with one eligible result = %+v, %v", one, err)
	}
}

// QC-012: deactivated query actors and their cached views must be collectible.
func TestSpaceBitemporal_QC012DeactivatedQueryActorsCollectible(t *testing.T) {
	ctx := context.Background()
	h := btActorHarness()
	dom, _ := btBuildInboundInstanceDomain(t, 32)
	var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
	env.Domain = dom
	sm := h.StateManager("/test")
	if err := sm.Set(ctx, actorrt.KeyActorEnvelope, env); err != nil {
		t.Fatalf("persist lifetime envelope: %v", err)
	}
	if err := sm.Save(ctx); err != nil {
		t.Fatalf("save lifetime envelope: %v", err)
	}
	activateQueryDeactivate := func() weak.Pointer[space.SpaceActor] {
		a := h.GetOrActivate("/test")
		resp, err := a.QuerySchemaDependencies(ctx, space.QuerySchemaDepsReq{
			EntityIDs: []string{"type:person"},
			Limit:     1,
		})
		if err != nil || resp.RowsRead != 0 || len(resp.Facts) != 0 {
			t.Fatalf("warm lifetime query = %+v, %v", resp, err)
		}
		ref := weak.Make(a)
		h.SimulateDeactivate("/test")
		return ref
	}
	var refs [3]weak.Pointer[space.SpaceActor]
	for i := range refs {
		refs[i] = activateQueryDeactivate()
	}
	for range 3 {
		runtime.GC()
	}
	retained := 0
	for _, ref := range refs {
		if ref.Value() != nil {
			retained++
		}
	}
	runtime.KeepAlive(h)
	if retained != 0 {
		t.Fatalf("%d of %d warmed activations remain reachable after deactivation", retained, len(refs))
	}
}

type QC013EnvelopeReads struct {
	actor.StateManagerContext
	reads int
}

func (m *QC013EnvelopeReads) Get(ctx context.Context, key string, reply any) error {
	if key == actorrt.KeyActorEnvelope {
		m.reads++
	}
	return m.StateManagerContext.Get(ctx, key, reply)
}

type QC013DaprQueryActor struct {
	*space.SpaceActor
	store actor.StateManagerContext
}

func (a *QC013DaprQueryActor) SetStateManager(actor.StateManagerContext) {
	a.SpaceActor.SetStateManager(a.store)
}

// QC-013: Dapr's post-RPC no-op SaveState must preserve the warm query view.
func TestSpaceBitemporal_QC013DaprReadOnlyAutosaveKeepsWarmView(t *testing.T) {
	ctx := context.Background()
	const id = "/test"
	dom, _ := btBuildInboundInstanceDomain(t, 32)
	sm := btActorHarness().StateManager(id)
	if err := sm.Set(ctx, actorrt.KeyActorEnvelope, actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]{Domain: dom}); err != nil {
		t.Fatalf("persist Dapr envelope: %v", err)
	}
	if err := sm.Save(ctx); err != nil {
		t.Fatalf("save Dapr envelope: %v", err)
	}
	store := &QC013EnvelopeReads{StateManagerContext: sm}
	mgr, errCode := manager.NewDefaultActorManagerContext("json")
	if errCode != actorerr.Success {
		t.Fatalf("new actor manager: %v", errCode)
	}
	mgr.RegisterActorImplFactory(func() actor.ServerContext {
		return &QC013DaprQueryActor{
			SpaceActor: space.NewSpaceActor(actorrt.Config[space.SpaceCtrl, space.SpaceDomain]{}, &spacedomain.Logic{}),
			store:      store,
		}
	})
	req, err := json.Marshal(space.QuerySchemaDepsReq{EntityIDs: []string{"type:person"}, Limit: 1})
	if err != nil {
		t.Fatalf("marshal Dapr query: %v", err)
	}
	query := func() {
		t.Helper()
		data, e := mgr.InvokeMethod(ctx, id, "QuerySchemaDependencies", req)
		if e != actorerr.Success {
			t.Fatalf("invoke QuerySchemaDependencies: %v", e)
		}
		var page space.QuerySchemaDepsResp
		if err := json.Unmarshal(data, &page); err != nil || page.RowsRead != 0 || len(page.Facts) != 0 {
			t.Fatalf("Dapr page = %s, %v", data, err)
		}
	}
	query()
	reads := store.reads
	if reads == 0 {
		t.Fatal("first Dapr query did not load the envelope")
	}
	query()
	if store.reads != reads {
		t.Fatalf("warm Dapr query reloaded the envelope: read count %d -> %d", reads, store.reads)
	}
}
