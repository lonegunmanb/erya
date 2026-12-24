package domain_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
)

type contractSchemaReader struct{}

func (contractSchemaReader) ReadSpaceEpochAndOntology(spacePath, caseID string) (uint64, domain.OntologyLayer, error) {
	return 0, domain.OntologyLayer{}, nil
}

func (contractSchemaReader) BatchReadEntityNeighbors(entityIDs []string, maxEdges int) ([]domain.EntityNeighborEdge, int, bool, error) {
	return nil, 0, false, nil
}

func (contractSchemaReader) BatchReadEntityFacts(entityIDs []string, maxFacts int) ([]domain.SignedFactRecord, int, bool, error) {
	return nil, 0, false, nil
}

func (contractSchemaReader) ReadSpaceFacts(spacePath, caseID string, maxFacts int) ([]domain.SignedFactRecord, int, bool, error) {
	return nil, 0, false, nil
}

func (contractSchemaReader) LoadSchemaDependencies(entityIDs []string, maxRecords int) ([]domain.SignedFactRecord, int, bool, error) {
	if len(entityIDs) == 0 {
		return nil, 0, false, nil
	}
	if maxRecords > 0 && len(entityIDs) > maxRecords {
		return []domain.SignedFactRecord{{Predicate: "instance_of", Args: []string{entityIDs[0], "type:Thing"}}}, maxRecords, true, nil
	}
	return []domain.SignedFactRecord{{Predicate: "instance_of", Args: []string{entityIDs[0], "type:Thing"}}}, len(entityIDs), false, nil
}

type contractBoundedSchemaReader struct {
	contractSchemaReader
}

func (contractBoundedSchemaReader) LoadSchemaDependenciesBounded(entityIDs []string, limits domain.ReadLimits) ([]domain.SignedFactRecord, int, int, bool, error) {
	facts, rows, truncated, err := (contractSchemaReader{}).LoadSchemaDependencies(entityIDs, limits.MaxRecords)
	if rows > limits.MaxRows && limits.MaxRows > 0 {
		return facts, limits.MaxRows, len(facts) * 8, true, err
	}
	return facts, rows, len(facts) * 8, truncated, err
}

type contractPlainReader struct {
	inner contractSchemaReader
}

func (r contractPlainReader) ReadSpaceEpochAndOntology(spacePath, caseID string) (uint64, domain.OntologyLayer, error) {
	return r.inner.ReadSpaceEpochAndOntology(spacePath, caseID)
}

func (r contractPlainReader) BatchReadEntityNeighbors(entityIDs []string, maxEdges int) ([]domain.EntityNeighborEdge, int, bool, error) {
	return r.inner.BatchReadEntityNeighbors(entityIDs, maxEdges)
}

func (r contractPlainReader) BatchReadEntityFacts(entityIDs []string, maxFacts int) ([]domain.SignedFactRecord, int, bool, error) {
	return r.inner.BatchReadEntityFacts(entityIDs, maxFacts)
}

func (r contractPlainReader) ReadSpaceFacts(spacePath, caseID string, maxFacts int) ([]domain.SignedFactRecord, int, bool, error) {
	return r.inner.ReadSpaceFacts(spacePath, caseID, maxFacts)
}

func roundTripJSON[T any](t *testing.T, value T) (T, string) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %T: %v", value, err)
	}
	var decoded T
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal %T from %s: %v", value, raw, err)
	}
	return decoded, string(raw)
}

func TestStage7WaveAContracts_RoundTripAndComposition(t *testing.T) {
	t.Parallel()

	kinds := domain.AllObjectKinds()
	if len(kinds) != 5 {
		t.Fatalf("expected 5 object kinds, got %v", kinds)
	}
	for _, kind := range kinds {
		if !kind.Valid() {
			t.Fatalf("object kind %q should be valid", kind)
		}
	}
	if got, err := domain.NormalizeObjectKind(""); err != nil || got != domain.ObjectKindEntity {
		t.Fatalf("empty object kind should default to entity: got=%q err=%v", got, err)
	}
	if got, err := domain.ParseObjectKind("process_instance"); err != nil || got != domain.ObjectKindProcessInstance {
		t.Fatalf("ParseObjectKind process_instance failed: got=%q err=%v", got, err)
	}
	if _, err := domain.NormalizeObjectKind("Process"); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("invalid object kind should fail closed, got %v", err)
	}
	if domain.ObjectKind("").Effective() != domain.ObjectKindEntity {
		t.Fatal("empty object kind Effective() must default to entity")
	}

	legacyMeta := domain.EntityMeta{EntityID: "org:a", OwnerSpacePath: "/research"}
	_, legacyRaw := roundTripJSON(t, legacyMeta)
	if legacyRaw != `{"entity_id":"org:a","owner_space_path":"/research"}` {
		t.Fatalf("legacy EntityMeta wire shape changed: %s", legacyRaw)
	}
	meta := domain.EntityMeta{
		EntityID:       "proc:expense",
		OwnerSpacePath: "/research",
		ObjectKind:     domain.ObjectKindProcessDefinition,
	}
	decodedMeta, metaRaw := roundTripJSON(t, meta)
	if decodedMeta.ObjectKind != domain.ObjectKindProcessDefinition || !strings.Contains(metaRaw, `"object_kind":"process_definition"`) {
		t.Fatalf("ObjectKind did not round-trip: meta=%+v raw=%s", decodedMeta, metaRaw)
	}

	hierarchy := domain.NewTypeHierarchy()
	if err := hierarchy.AddInstanceOf("entity:alice", "type:Employee"); err != nil {
		t.Fatalf("AddInstanceOf: %v", err)
	}
	if err := hierarchy.AddSubtypeOf("type:Employee", "type:Person"); err != nil {
		t.Fatalf("AddSubtypeOf Employee->Person: %v", err)
	}
	if err := hierarchy.AddSubtypeOf("type:Person", "type:Agent"); err != nil {
		t.Fatalf("AddSubtypeOf Person->Agent: %v", err)
	}
	if hierarchy.Validate() != nil {
		t.Fatalf("hierarchy should be acyclic: %v", hierarchy.Validate())
	}
	if !domain.IsA(hierarchy, "entity:alice", "type:Agent") || !hierarchy.IsA("entity:alice", "type:Person") {
		t.Fatalf("IsA subtype closure failed: types=%v", hierarchy.TypesOf("entity:alice"))
	}
	if err := hierarchy.AddSubtypeOf("type:Agent", "type:Employee"); !errors.Is(err, domain.ErrTypeCycle) {
		t.Fatalf("cycle insertion should fail with ErrTypeCycle, got %v", err)
	}

	roleFact := domain.NewRoleFact("entity:team", "member", "entity:alice")
	if roleFact.Predicate() != domain.RolePredicate || roleFact.Arity() != domain.RoleArity || len(roleFact.Args()) != domain.RoleArity {
		t.Fatalf("role/3 projection mismatch: %+v", roleFact)
	}
	roleSpec := domain.RoleSpec{Name: "member", TargetType: "type:Person", Required: true, MaxCardinality: 1}
	if err := domain.ValidateRoleFacts(hierarchy, []domain.RoleFact{roleFact}, []domain.RoleSpec{roleSpec}); err != nil {
		t.Fatalf("valid role facts rejected: %v", err)
	}
	_, roleRaw := roundTripJSON(t, roleFact)
	if !strings.Contains(roleRaw, `"role_name":"member"`) {
		t.Fatalf("RoleFact wire shape mismatch: %s", roleRaw)
	}
	if err := domain.ValidateRoleFact(hierarchy, domain.NewRoleFact("entity:team", "member", "entity:unknown"), roleSpec); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("unknown role target type should be rejected, got %v", err)
	}

	disambiguation := domain.EventDisambiguation{
		ID:            "disamb:1",
		LeftEventID:   "event:1",
		RightEventID:  "event:2",
		Kind:          domain.DisambiguationSameAs,
		Basis:         "same receipt",
		PerspectiveID: "process:expense",
	}
	if err := disambiguation.Validate(); err != nil || !disambiguation.IsSymmetric() {
		t.Fatalf("valid disambiguation rejected: err=%v symmetric=%v", err, disambiguation.IsSymmetric())
	}
	partOf := domain.PartOfEdge{ID: "part:1", PerspectiveID: "p:1", ChildID: "event:child", ParentID: "process:parent", Basis: "containment"}
	if err := domain.ValidatePartOfEdges([]domain.PartOfEdge{partOf}); err != nil {
		t.Fatalf("acyclic part_of rejected: %v", err)
	}

	manifest := domain.SemanticManifest{
		ProcessDefID:  "process:expense",
		Version:       1,
		TypeVersions:  map[string]uint64{"type:Agent": 1, "type:Employee": 1, "type:Person": 3},
		RuleVersions:  map[string]uint64{"rule:approve": 2},
		TypeHierarchy: hierarchy,
		PredicateSignatures: map[string]domain.PredicateSignature{
			"role": {Predicate: "role", Arity: 3, Version: 1},
		},
		ImportAliases: map[string]string{"hr": "space:/hr"},
		Imports: []domain.ManifestImportAlias{{
			Alias:            "hr",
			TargetSpacePath:  "space:/hr",
			PredicateAliases: map[string]string{"emp": "employee"},
		}},
		ExecutableDefinitions: []domain.ExecutableDefinition{{
			DefinitionID: "rule:approve",
			Kind:         "rule",
			Predicate:    "approved",
			Version:      2,
			Clause:       "approved(X) :- role(X, approver, _).",
		}},
		RoleSpecs: []domain.RoleSpec{roleSpec},
	}
	digest, err := manifest.ComputeSemanticDigest()
	if err != nil || digest == "" {
		t.Fatalf("ComputeSemanticDigest: digest=%q err=%v", digest, err)
	}
	manifest.SemanticDigest = digest
	if err := manifest.Validate(); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	if again, err := domain.ComputeSemanticManifestDigest(manifest); err != nil || again != digest {
		t.Fatalf("manifest digest not deterministic: %q vs %q err=%v", again, digest, err)
	}
	manifestClone := manifest.Clone()
	manifestClone.RuleVersions["rule:approve"] = 99
	manifestClone.Imports[0].PredicateAliases["emp"] = "tampered"
	if manifest.RuleVersions["rule:approve"] != 2 || manifest.Imports[0].PredicateAliases["emp"] != "employee" {
		t.Fatal("SemanticManifest.Clone did not isolate maps")
	}
	manifestWire, manifestRaw := roundTripJSON(t, manifest)
	if err := manifestWire.Validate(); err != nil {
		t.Fatalf("round-tripped manifest invalid: %v raw=%s", err, manifestRaw)
	}
	if manifestWire.SemanticDigest != digest || manifestWire.TypeVersions["type:Person"] != 3 {
		t.Fatalf("manifest round-trip lost frozen fields: %+v", manifestWire)
	}

	catalogEntityReq := catalog.RegisterEntityReq{
		EntityID:       "entity:alice",
		OwnerSpacePath: "/research",
		Visibility:     domain.VisibilityInternal,
		ObjectKind:     domain.ObjectKindEntity,
	}
	catalogEntityReqWire, catalogEntityRaw := roundTripJSON(t, catalogEntityReq)
	if catalogEntityReqWire.ObjectKind != domain.ObjectKindEntity || !strings.Contains(catalogEntityRaw, `"object_kind":"entity"`) {
		t.Fatalf("catalog entity registration DTO lost ObjectKind: %s", catalogEntityRaw)
	}
	if _, raw := roundTripJSON(t, catalog.RegisterEntityResp{Entity: meta}); !strings.Contains(raw, `"object_kind":"process_definition"`) {
		t.Fatalf("catalog entity registration response lost ObjectKind: %s", raw)
	}
	registerManifestWire, _ := roundTripJSON(t, catalog.RegisterManifestReq{Manifest: manifest})
	if registerManifestWire.Manifest.SemanticDigest != digest {
		t.Fatalf("catalog RegisterManifestReq round-trip mismatch: %+v", registerManifestWire)
	}
	if _, raw := roundTripJSON(t, catalog.RegisterManifestResp{Manifest: manifest, Idempotent: true}); !strings.Contains(raw, `"idempotent":true`) {
		t.Fatalf("catalog RegisterManifestResp wire mismatch: %s", raw)
	}
	if _, raw := roundTripJSON(t, catalog.GetManifestReq{ProcessDefID: "process:expense", Version: 1}); !strings.Contains(raw, `"process_def_id":"process:expense"`) {
		t.Fatalf("catalog GetManifestReq wire mismatch: %s", raw)
	}
	if _, raw := roundTripJSON(t, catalog.GetManifestResp{Manifest: manifest}); !strings.Contains(raw, `"semantic_digest":"`+digest+`"`) {
		t.Fatalf("catalog GetManifestResp wire mismatch: %s", raw)
	}

	windowStart := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	windowEnd := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)
	effective, err := domain.NewDurationInterval(windowStart, windowEnd)
	if err != nil || effective.Validate() != nil {
		t.Fatalf("duration interval failed: interval=%+v err=%v", effective, err)
	}
	if !effective.Contains(time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)) || effective.Contains(windowEnd.Add(time.Second)) {
		t.Fatal("EffectiveInterval.Contains bounds mismatch")
	}
	normalized, err := domain.NormalizeEffectiveInterval(domain.EffectiveInterval{Start: windowStart, End: windowEnd})
	if err != nil || normalized.Kind != domain.IntervalKindDuration {
		t.Fatalf("empty interval kind should default to DURATION: %+v err=%v", normalized, err)
	}
	otherEffective, _ := domain.NewDurationInterval(windowEnd, windowEnd.Add(24*time.Hour))
	if !effective.Overlaps(otherEffective) {
		t.Fatal("adjacent closed intervals should overlap at the boundary")
	}
	if order, ok := domain.CompareEffectiveIntervals(effective, otherEffective); !ok || order != -1 {
		t.Fatalf("duration intervals should be orderable: order=%d ok=%v", order, ok)
	}
	uncertain, err := domain.NewUncertainInterval(windowStart, windowEnd)
	if err != nil || !uncertain.IsUncertain() {
		t.Fatalf("uncertain interval failed: interval=%+v err=%v", uncertain, err)
	}
	if _, ok := domain.CompareEffectiveIntervals(uncertain, effective); ok {
		t.Fatal("uncertain intervals must be unorderable (no arrival-order fallback)")
	}

	for _, truth := range []domain.GuardTruth{
		domain.GuardTruthTrue,
		domain.GuardTruthFalse,
		domain.GuardTruthUnknown,
		domain.GuardTruthContested,
	} {
		if !truth.Valid() {
			t.Fatalf("guard truth %q should be valid", truth)
		}
	}
	if domain.GuardTruth("").Effective() != domain.GuardTruthUnknown {
		t.Fatal("empty guard truth must default to UNKNOWN")
	}
	if !domain.GuardTruthTrue.Known() || !domain.GuardTruthFalse.Known() || domain.GuardTruthUnknown.Known() || domain.GuardTruthContested.Known() {
		t.Fatal("GuardTruth.Known mismatch")
	}
	completeInput := domain.CompleteInputCoverage()
	if !completeInput.Complete || completeInput.Effective().Reason != "" {
		t.Fatalf("complete InputCoverage mismatch: %+v", completeInput)
	}
	incompleteInput := domain.IncompleteInputCoverage("missing_source")
	if incompleteInput.Complete || incompleteInput.Effective().Reason != "missing_source" || domain.IncompleteInputCoverage("").Effective().Reason == "" {
		t.Fatalf("incomplete InputCoverage mismatch: %+v", incompleteInput)
	}
	projection := domain.TransitionProjection{
		InstanceID:        "instance:1",
		ProcessDefVersion: 2,
		Dimension:         "viewing",
		RuleID:            "rule:view",
		EventID:           "event:1",
		PrevStateID:       "state:pending",
		NextStateID:       "state:viewed",
		GuardTruth:        domain.GuardTruthTrue,
		InputCoverage:     completeInput,
	}
	if err := projection.Validate(); err != nil {
		t.Fatalf("valid TransitionProjection rejected: %v", err)
	}
	projectionKey := projection.DedupKey()
	if projectionKey != domain.TransitionProjectionDedupKey("instance:1", 2, "viewing", "rule:view", "event:1", "state:pending") {
		t.Fatalf("TransitionProjection dedup key mismatch: %s", projectionKey)
	}
	_, projectionRaw := roundTripJSON(t, projection)
	if !strings.Contains(projectionRaw, `"guard_truth":"TRUE"`) {
		t.Fatalf("TransitionProjection wire shape mismatch: %s", projectionRaw)
	}

	coverage := domain.CoverageProof{
		WindowClosed:        true,
		SourceWatermarks:    map[string]uint64{"crm": 42},
		RequiredWatermarks:  map[string]uint64{"crm": 42},
		PermissionsComplete: true,
		NotTruncated:        true,
	}
	coverageInput := coverage.ToInputCoverage()
	if !coverageInput.Complete || coverageInput.Reason != domain.CoverageReasonComplete || !coverage.Complete() {
		t.Fatalf("complete coverage proof mismatch: %+v", coverageInput)
	}

	knownAt := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	snapshot := domain.VerifiedSnapshot{
		SnapshotID:      "snapshot:1",
		ProcessDefID:    manifest.ProcessDefID,
		ManifestVersion: manifest.Version,
		SemanticDigest:  manifest.SemanticDigest,
		CatalogEpoch:    9,
		KnownAt:         knownAt,
		VersionVector:   map[string]uint64{"/research": 7},
		TimeMapping:     map[string]domain.SnapshotSequence{"/research": domain.NewSnapshotSequence(11)},
		Coverage:        coverage,
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("valid snapshot rejected: %v", err)
	}
	snapshotClone := snapshot.Clone()
	snapshotClone.VersionVector["/research"] = 999
	if snapshot.VersionVector["/research"] != 7 {
		t.Fatal("VerifiedSnapshot.Clone did not isolate version vector")
	}
	snapshotWire, snapshotRaw := roundTripJSON(t, snapshot)
	if snapshotWire.VersionVector["/research"] != 7 || snapshotWire.TimeMapping["/research"].Sequence != 11 ||
		!snapshotWire.TimeMapping["/research"].Resolved || snapshotWire.Coverage.ToInputCoverage().Complete != true {
		t.Fatalf("snapshot round-trip mismatch: %+v raw=%s", snapshotWire, snapshotRaw)
	}
	if _, raw := roundTripJSON(t, catalog.RegisterVerifiedSnapshotReq{Snapshot: snapshot}); !strings.Contains(raw, `"snapshot_id":"snapshot:1"`) {
		t.Fatalf("catalog RegisterVerifiedSnapshotReq wire mismatch: %s", raw)
	}
	if _, raw := roundTripJSON(t, catalog.RegisterVerifiedSnapshotResp{Snapshot: snapshot, Idempotent: true}); !strings.Contains(raw, `"idempotent":true`) {
		t.Fatalf("catalog RegisterVerifiedSnapshotResp wire mismatch: %s", raw)
	}
	if _, raw := roundTripJSON(t, catalog.GetVerifiedSnapshotReq{SnapshotID: "snapshot:1"}); !strings.Contains(raw, `"snapshot_id":"snapshot:1"`) {
		t.Fatalf("catalog GetVerifiedSnapshotReq wire mismatch: %s", raw)
	}
	if _, raw := roundTripJSON(t, catalog.GetVerifiedSnapshotResp{Snapshot: snapshot}); !strings.Contains(raw, `"snapshot_id":"snapshot:1"`) {
		t.Fatalf("catalog GetVerifiedSnapshotResp wire mismatch: %s", raw)
	}

	replay := domain.ReplayReport{
		MaskAfterSeq:            5,
		BaselineFactCount:       2,
		CandidateFactCount:      3,
		NewlyDerivedFacts:       []string{"approved(expense:1)"},
		RuleFireCount:           1,
		EffectiveAt:             &windowStart,
		KnownAt:                 &knownAt,
		VerifiedSnapshotID:      snapshot.SnapshotID,
		SemanticManifestVersion: manifest.Version,
		SemanticDigest:          manifest.SemanticDigest,
		Coverage:                &coverage,
		SnapshotMetadata: &domain.BitemporalSnapshotMetadata{
			EffectiveAt:        &windowStart,
			KnownAt:            &knownAt,
			VerifiedSnapshotID: snapshot.SnapshotID,
			VersionVector:      snapshot.VersionVector,
			TimeMapping:        map[string]uint64{"/research": 11},
			Coverage:           &coverage,
		},
	}
	replayWire, replayRaw := roundTripJSON(t, replay)
	if replayWire.VerifiedSnapshotID != snapshot.SnapshotID || replayWire.SnapshotMetadata == nil ||
		replayWire.SnapshotMetadata.VersionVector["/research"] != 7 || !strings.Contains(replayRaw, `"semantic_digest":"`+digest+`"`) {
		t.Fatalf("ReplayReport bitemporal metadata round-trip mismatch: %+v raw=%s", replayWire, replayRaw)
	}
	if _, raw := roundTripJSON(t, domain.ReplayReport{MaskAfterSeq: 1}); strings.Contains(raw, "effective_at") || strings.Contains(raw, "coverage") {
		t.Fatalf("legacy ReplayReport wire shape gained zero metadata fields: %s", raw)
	}

	obsReq := space.IngestObservationReq{
		SpacePath:         "/research",
		EffectiveInterval: &effective,
		KnownAt:           &knownAt,
	}
	obsWire, obsRaw := roundTripJSON(t, obsReq)
	if obsWire.EffectiveInterval == nil || obsWire.EffectiveInterval.Kind != domain.IntervalKindDuration ||
		obsWire.KnownAt == nil || !obsWire.KnownAt.Equal(knownAt) ||
		!strings.Contains(obsRaw, `"known_at":"2026-02-01T12:00:00Z"`) {
		t.Fatalf("IngestObservationReq metadata round-trip mismatch: %+v raw=%s", obsWire, obsRaw)
	}
	claimReq := space.IngestClaimReq{
		SpacePath:         "/research",
		EffectiveInterval: &uncertain,
		KnownAt:           &knownAt,
	}
	claimWire, claimRaw := roundTripJSON(t, claimReq)
	if claimWire.EffectiveInterval == nil || !claimWire.EffectiveInterval.IsUncertain() || claimWire.KnownAt == nil {
		t.Fatalf("IngestClaimReq metadata round-trip mismatch: %+v raw=%s", claimWire, claimRaw)
	}
	if _, raw := roundTripJSON(t, space.IngestObservationReq{}); strings.Contains(raw, "effective_interval") || strings.Contains(raw, "known_at") {
		t.Fatalf("optional ingestion metadata should be omitted when absent: %s", raw)
	}

	schemaReq := space.QuerySchemaDepsReq{EntityIDs: []string{"entity:alice"}, Limit: 2, Cursor: "c1"}
	schemaReqWire, schemaReqRaw := roundTripJSON(t, schemaReq)
	if len(schemaReqWire.EntityIDs) != 1 || schemaReqWire.Limit != 2 || schemaReqWire.Cursor != "c1" ||
		!strings.Contains(schemaReqRaw, `"entity_ids":["entity:alice"]`) {
		t.Fatalf("QuerySchemaDepsReq wire mismatch: %+v raw=%s", schemaReqWire, schemaReqRaw)
	}
	schemaResp := space.QuerySchemaDepsResp{
		Facts:      []domain.SignedFactRecord{{Predicate: "instance_of", Args: []string{"entity:alice", "type:Person"}}},
		NextCursor: "c2",
		Truncated:  true,
		RowsRead:   4,
	}
	schemaRespWire, schemaRespRaw := roundTripJSON(t, schemaResp)
	if len(schemaRespWire.Facts) != 1 || schemaRespWire.NextCursor != "c2" || !schemaRespWire.Truncated || schemaRespWire.RowsRead != 4 ||
		!strings.Contains(schemaRespRaw, `"rows_read":4`) || !strings.Contains(schemaRespRaw, `"next_cursor":"c2"`) {
		t.Fatalf("QuerySchemaDepsResp wire mismatch: %+v raw=%s", schemaRespWire, schemaRespRaw)
	}

	if domain.HasSchemaDependencyReader(nil) {
		t.Fatal("nil reader must not report schema dependency capability")
	}
	if domain.HasSchemaDependencyReader(contractPlainReader{}) {
		t.Fatal("reader without LoadSchemaDependencies must not report schema capability")
	}
	if !domain.HasSchemaDependencyReader(contractSchemaReader{}) {
		t.Fatal("SchemaDependencyReader adapter should be detected")
	}
	if !domain.HasSchemaDependencyReader(contractBoundedSchemaReader{}) {
		t.Fatal("BoundedSchemaDependencyReader adapter should be detected")
	}
	facts, rows, truncated, err := contractSchemaReader{}.LoadSchemaDependencies([]string{"entity:alice"}, 1)
	if err != nil || len(facts) != 1 || rows != 1 || truncated {
		t.Fatalf("mock schema dependency loading mismatch: facts=%v rows=%d truncated=%v err=%v", facts, rows, truncated, err)
	}
	usage := domain.BudgetUsage{RowsRead: 10, SchemaRowsRead: 3, PayloadBytes: 100, EntitiesVisited: 1, FactsLoaded: 1}
	usageWire, usageRaw := roundTripJSON(t, usage)
	if usageWire.SchemaRowsRead != 3 || !strings.Contains(usageRaw, `"schema_rows_read":3`) {
		t.Fatalf("BudgetUsage.SchemaRowsRead wire mismatch: %+v raw=%s", usageWire, usageRaw)
	}
}

func TestStage7WaveAContracts_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("ObjectKindInvalidAndLegacy", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name  string
			raw   domain.ObjectKind
			valid bool
			err   bool
		}{
			{name: "emptyDefaults", raw: "", valid: false, err: false},
			{name: "entity", raw: domain.ObjectKindEntity, valid: true, err: false},
			{name: "process_definition", raw: domain.ObjectKindProcessDefinition, valid: true, err: false},
			{name: "uppercaseRejected", raw: "ENTITY", valid: false, err: true},
			{name: "shortProcessRejected", raw: "process", valid: false, err: true},
			{name: "whitespaceRejected", raw: " entity ", valid: false, err: true},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if tc.raw.Valid() != tc.valid {
					t.Fatalf("Valid(%q) = %v, want %v", tc.raw, tc.raw.Valid(), tc.valid)
				}
				got, err := domain.NormalizeObjectKind(tc.raw)
				if tc.err {
					if !errors.Is(err, domain.ErrInvalidInput) {
						t.Fatalf("NormalizeObjectKind(%q) err = %v, want ErrInvalidInput", tc.raw, err)
					}
					return
				}
				if err != nil || got != tc.raw.Effective() {
					t.Fatalf("NormalizeObjectKind(%q) = %q, %v", tc.raw, got, err)
				}
			})
		}
	})

	t.Run("CoverageProofAllFourConditions", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name     string
			proof    domain.CoverageProof
			complete bool
			reason   string
		}{
			{
				name:     "complete",
				proof:    domain.CoverageProof{WindowClosed: true, SourceWatermarks: map[string]uint64{"crm": 1}, RequiredWatermarks: map[string]uint64{"crm": 1}, PermissionsComplete: true, NotTruncated: true},
				complete: true,
				reason:   domain.CoverageReasonComplete,
			},
			{
				name:     "windowOpen",
				proof:    domain.CoverageProof{WindowClosed: false, SourceWatermarks: map[string]uint64{"crm": 1}, RequiredWatermarks: map[string]uint64{"crm": 1}, PermissionsComplete: true, NotTruncated: true},
				complete: false,
				reason:   domain.CoverageReasonWindowOpen,
			},
			{
				name:     "watermarksMissing",
				proof:    domain.CoverageProof{WindowClosed: true, PermissionsComplete: true, NotTruncated: true},
				complete: false,
				reason:   domain.CoverageReasonWatermarksMissing,
			},
			{
				name:     "requiredWatermarksEmptyFailsClosed",
				proof:    domain.CoverageProof{WindowClosed: true, SourceWatermarks: map[string]uint64{"crm": 1}, RequiredWatermarks: map[string]uint64{}, PermissionsComplete: true, NotTruncated: true},
				complete: false,
				reason:   domain.CoverageReasonWatermarksMissing,
			},
			{
				name:     "permissionsIncomplete",
				proof:    domain.CoverageProof{WindowClosed: true, SourceWatermarks: map[string]uint64{"crm": 1}, RequiredWatermarks: map[string]uint64{"crm": 1}, PermissionsComplete: false, NotTruncated: true},
				complete: false,
				reason:   domain.CoverageReasonPermissionsIncomplete,
			},
			{
				name:     "truncated",
				proof:    domain.CoverageProof{WindowClosed: true, SourceWatermarks: map[string]uint64{"crm": 1}, RequiredWatermarks: map[string]uint64{"crm": 1}, PermissionsComplete: true, NotTruncated: false},
				complete: false,
				reason:   domain.CoverageReasonTruncated,
			},
			{
				name:     "windowClosedTakesPrecedence",
				proof:    domain.CoverageProof{},
				complete: false,
				reason:   domain.CoverageReasonWindowOpen,
			},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got := tc.proof.ToInputCoverage()
				if got.Complete != tc.complete || got.Reason != tc.reason {
					t.Fatalf("ToInputCoverage() = %+v, want complete=%v reason=%q", got, tc.complete, tc.reason)
				}
				if tc.proof.Complete() != tc.complete {
					t.Fatalf("Complete() = %v, want %v", tc.proof.Complete(), tc.complete)
				}
			})
		}
	})

	t.Run("EffectiveIntervalBoundsAndUnorderable", func(t *testing.T) {
		t.Parallel()
		t0 := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
		t1 := t0.Add(time.Hour)
		t2 := t1.Add(time.Hour)

		if interval, err := domain.NewDurationInterval(t0, t0); err != nil || !interval.Contains(t0) {
			t.Fatalf("closed instant duration should be valid: interval=%+v err=%v", interval, err)
		}
		if _, err := domain.NewDurationInterval(t1, t0); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("reversed duration should fail closed, got %v", err)
		}
		if interval, err := domain.NewUncertainInterval(t0, t0); err != nil || !interval.IsUncertain() {
			t.Fatalf("singleton uncertain interval should be valid: interval=%+v err=%v", interval, err)
		}
		if _, err := domain.NewUncertainInterval(t1, t0); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("reversed uncertain interval should fail closed, got %v", err)
		}
		if _, err := domain.NormalizeEffectiveInterval(domain.EffectiveInterval{Kind: domain.IntervalKindDuration, Start: t0, End: t1, Earliest: t0, Latest: t1}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("mixed duration/uncertain bounds should fail closed, got %v", err)
		}
		if _, err := domain.NormalizeEffectiveInterval(domain.EffectiveInterval{Kind: "elapsed", Start: t0, End: t1}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("unknown interval kind should fail closed, got %v", err)
		}

		first, _ := domain.NewDurationInterval(t0, t1)
		second, _ := domain.NewDurationInterval(t2, t2.Add(time.Hour))
		if first.Overlaps(second) {
			t.Fatal("disjoint duration intervals must not overlap")
		}
		uncertain, _ := domain.NewUncertainInterval(t0, t2)
		if _, ok := domain.CompareEffectiveIntervals(uncertain, first); ok {
			t.Fatal("uncertain interval comparison must be rejected")
		}
	})

	t.Run("EventDisambiguationAndPartOfCycles", func(t *testing.T) {
		t.Parallel()
		badDisambiguations := []domain.EventDisambiguation{
			{LeftEventID: "event:1", RightEventID: "event:1", Kind: domain.DisambiguationSameAs, Basis: "self"},
			{LeftEventID: "event:1", RightEventID: "event:2", Kind: "MAYBE", Basis: "unknown kind"},
			{LeftEventID: "event:1", RightEventID: "event:2", Kind: domain.DisambiguationDistinctFrom},
			{LeftEventID: "", RightEventID: "event:2", Kind: domain.DisambiguationPossiblySame, Basis: "missing left"},
		}
		for i, disambiguation := range badDisambiguations {
			if err := disambiguation.Validate(); !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatalf("case %d: expected ErrInvalidInput, got %v", i, err)
			}
		}
		possible := domain.EventDisambiguation{
			LeftEventID:  "event:1",
			RightEventID: "event:2",
			Kind:         domain.DisambiguationPossiblySame,
			Basis:        "same amount",
		}
		if err := possible.Validate(); err != nil || possible.IsSymmetric() {
			t.Fatalf("POSSIBLY_SAME should be valid and asymmetric: err=%v", err)
		}

		validOtherPerspective := []domain.PartOfEdge{
			{ID: "e1", PerspectiveID: "p:a", ChildID: "x", ParentID: "y"},
			{ID: "e2", PerspectiveID: "p:b", ChildID: "y", ParentID: "x"},
		}
		if err := domain.ValidatePartOfEdges(validOtherPerspective); err != nil {
			t.Fatalf("cycles across different perspectives should be allowed: %v", err)
		}
		cyclic := []domain.PartOfEdge{
			{ID: "e1", PerspectiveID: "p:a", ChildID: "x", ParentID: "y"},
			{ID: "e2", PerspectiveID: "p:a", ChildID: "y", ParentID: "x"},
		}
		if err := domain.ValidatePartOfEdges(cyclic); !errors.Is(err, domain.ErrPartOfCycle) {
			t.Fatalf("same-perspective cycle should fail with ErrPartOfCycle, got %v", err)
		}
		if err := domain.ValidatePartOfEdges([]domain.PartOfEdge{{PerspectiveID: "p:a", ChildID: "x", ParentID: "x"}}); !errors.Is(err, domain.ErrPartOfCycle) {
			t.Fatalf("self part_of edge should fail with ErrPartOfCycle, got %v", err)
		}
	})

	t.Run("ManifestDigestSensitivityAndFailClosed", func(t *testing.T) {
		t.Parallel()
		base := domain.SemanticManifest{
			ProcessDefID: "process:review",
			Version:      1,
			TypeVersions: map[string]uint64{"type:Document": 1},
			RuleVersions: map[string]uint64{"rule:approve": 1},
			PredicateSignatures: map[string]domain.PredicateSignature{
				"role": {Predicate: "role", Arity: 3},
			},
			ExecutableDefinitions: []domain.ExecutableDefinition{{DefinitionID: "rule:approve"}},
		}
		baseDigest, err := base.ComputeSemanticDigest()
		if err != nil {
			t.Fatalf("base digest: %v", err)
		}
		variantVersion := base.Clone()
		variantVersion.Version = 2
		variantSignature := base.Clone()
		variantSignature.PredicateSignatures["role"] = domain.PredicateSignature{Predicate: "role", Arity: 4}
		variantRule := base.Clone()
		variantRule.RuleVersions["rule:approve"] = 2
		variants := []struct {
			name     string
			manifest domain.SemanticManifest
		}{
			{name: "version", manifest: variantVersion},
			{name: "signature", manifest: variantSignature},
			{name: "rule", manifest: variantRule},
		}
		for _, tc := range variants {
			digest, err := tc.manifest.ComputeSemanticDigest()
			if err != nil {
				t.Fatalf("%s digest: %v", tc.name, err)
			}
			if digest == baseDigest {
				t.Fatalf("%s mutation failed to change semantic digest", tc.name)
			}
		}

		missingDigest := base.Clone()
		if err := missingDigest.Validate(); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("manifest without digest must fail closed, got %v", err)
		}
		mismatched := base.Clone()
		mismatched.SemanticDigest = "sha256:deadbeef"
		mismatched.ExecutableDefinitions[0].Version = 1
		mismatched.ExecutableDefinitions[0].Rule = &domain.RuleDef{Version: 2}
		if err := mismatched.Validate(); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("mismatched executable/rule versions must fail closed, got %v", err)
		}
	})
}

func stage7WaveAContainsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func stage7WaveAManifestWithDigest(t *testing.T, manifest domain.SemanticManifest) domain.SemanticManifest {
	t.Helper()
	digest, err := manifest.ComputeSemanticDigest()
	if err != nil {
		t.Fatalf("ComputeSemanticDigest: %v", err)
	}
	manifest.SemanticDigest = digest
	return manifest
}

func TestStage7WaveAContracts_QCWaveARegressions(t *testing.T) {
	t.Parallel()

	t.Run("RoleCardinalityAndBlankTargets", func(t *testing.T) {
		t.Parallel()
		hierarchy := domain.NewTypeHierarchy()
		if err := hierarchy.AddInstanceOf("person:wang", "type:Person"); err != nil {
			t.Fatalf("AddInstanceOf wang: %v", err)
		}
		if err := hierarchy.AddInstanceOf("person:li", "type:Person"); err != nil {
			t.Fatalf("AddInstanceOf li: %v", err)
		}
		spec := domain.RoleSpec{
			Name:           "customer",
			TargetType:     "type:Person",
			Required:       true,
			MaxCardinality: 1,
		}
		if err := domain.ValidateRoleFactsForSubjects(hierarchy, []string{"lease:301"}, nil, []domain.RoleSpec{spec}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("missing required customer must fail with ErrInvalidInput, got %v", err)
		}
		if err := domain.ValidateRoleFacts(hierarchy, nil, []domain.RoleSpec{spec}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("required role with no facts or subjects must fail, got %v", err)
		}
		sameCustomer := []domain.RoleFact{
			domain.NewRoleFact("lease:301", "customer", "person:wang"),
			domain.NewRoleFact("lease:301", "customer", "person:wang"),
		}
		if err := domain.ValidateRoleFactsForSubjects(hierarchy, []string{"lease:301"}, sameCustomer, []domain.RoleSpec{spec}); err != nil {
			t.Fatalf("duplicate bindings to the same customer must satisfy max=1, got %v", err)
		}
		twoCustomers := []domain.RoleFact{
			domain.NewRoleFact("lease:301", "customer", "person:wang"),
			domain.NewRoleFact("lease:301", "customer", "person:li"),
		}
		if err := domain.ValidateRoleFactsForSubjects(hierarchy, []string{"lease:301"}, twoCustomers, []domain.RoleSpec{spec}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("two distinct customers must violate max=1, got %v", err)
		}
		oneCustomer := []domain.RoleFact{domain.NewRoleFact("lease:301", "customer", "person:wang")}
		if err := domain.ValidateRoleFactsForSubjects(hierarchy, []string{"lease:301", "lease:302"}, oneCustomer, []domain.RoleSpec{spec}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("second scoped subject with no facts must fail, got %v", err)
		}

		var blankList domain.RoleSpec
		if err := json.Unmarshal([]byte(`{"name":"customer","target_types":[""]}`), &blankList); err != nil {
			t.Fatalf("decode blank target list: %v", err)
		}
		if err := blankList.Validate(); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("blank target_types entry must be rejected, got %v", err)
		}
		var blankScalar domain.RoleSpec
		if err := json.Unmarshal([]byte(`{"name":"customer","target_type":" "}`), &blankScalar); err != nil {
			t.Fatalf("decode blank scalar target: %v", err)
		}
		if err := blankScalar.Validate(); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("whitespace target_type must be rejected, got %v", err)
		}
		var unrestricted domain.RoleSpec
		if err := json.Unmarshal([]byte(`{"name":"customer"}`), &unrestricted); err != nil {
			t.Fatalf("decode unrestricted role: %v", err)
		}
		if err := unrestricted.Validate(); err != nil {
			t.Fatalf("omitting target fields must preserve unrestricted role, got %v", err)
		}
		if err := domain.ValidateRoleFactsForSubjects(hierarchy, []string{"lease:301"}, oneCustomer, []domain.RoleSpec{unrestricted}); err != nil {
			t.Fatalf("unrestricted role should accept customer binding, got %v", err)
		}
	})

	t.Run("TypeHierarchyDecodedInsertion", func(t *testing.T) {
		t.Parallel()
		var empty domain.TypeHierarchy
		if err := json.Unmarshal([]byte(`{}`), &empty); err != nil {
			t.Fatalf("decode empty hierarchy: %v", err)
		}
		if err := empty.AddInstanceOf("person:wang", "type:Employee"); err != nil {
			t.Fatalf("AddInstanceOf on decoded empty hierarchy: %v", err)
		}
		if err := empty.AddSubtypeOf("type:Employee", "type:Person"); err != nil {
			t.Fatalf("AddSubtypeOf on decoded empty hierarchy: %v", err)
		}
		types := empty.TypesOf("person:wang")
		if !stage7WaveAContainsString(types, "type:Employee") || !stage7WaveAContainsString(types, "type:Person") || !domain.IsA(empty, "person:wang", "type:Person") {
			t.Fatalf("decoded hierarchy lost inserts: types=%v", types)
		}

		var partial domain.TypeHierarchy
		if err := json.Unmarshal([]byte(`{"instance_of":{"person:wang":["type:Employee"]}}`), &partial); err != nil {
			t.Fatalf("decode partial hierarchy: %v", err)
		}
		if err := partial.AddSubtypeOf("type:Employee", "type:Person"); err != nil {
			t.Fatalf("AddSubtypeOf on decoded partial hierarchy: %v", err)
		}
		roundTripped, _ := roundTripJSON(t, partial)
		if !domain.IsA(roundTripped, "person:wang", "type:Person") {
			t.Fatalf("subtype closure did not survive JSON round-trip: %+v", roundTripped)
		}
	})

	t.Run("ManifestCanonicalDigestAndClone", func(t *testing.T) {
		t.Parallel()
		guard := &domain.RuleDef{
			ID:           "eligible",
			Version:      2,
			MangleClause: "eligible(X) :- referred(X).",
			Telemetry:    domain.RuleTelemetry{EvalRuns: 7},
		}
		manifest := domain.SemanticManifest{
			ProcessDefID: "process:leasing",
			Version:      1,
			RuleVersions: map[string]uint64{"eligible": 2},
			ExecutableDefinitions: []domain.ExecutableDefinition{
				{DefinitionID: "state:new", Kind: "state", Clause: "state(new)."},
				{DefinitionID: "transition:view", Kind: "transition", Clause: "transition(view)."},
				{DefinitionID: "eligible", Kind: "guard", Version: 2, Rule: guard},
			},
			RoleSpecs: []domain.RoleSpec{{
				Name:           "customer",
				TargetType:     "type:Person",
				TargetTypes:    []string{"type:Org"},
				Required:       true,
				MaxCardinality: 1,
			}},
		}
		digest, err := manifest.ComputeSemanticDigest()
		if err != nil {
			t.Fatalf("ComputeSemanticDigest: %v", err)
		}
		if manifest.ExecutableDefinitions[2].Rule.Telemetry.EvalRuns != 7 {
			t.Fatal("ComputeSemanticDigest mutated input rule telemetry")
		}
		manifest.SemanticDigest = digest
		if err := manifest.Validate(); err != nil {
			t.Fatalf("valid leasing manifest rejected: %v", err)
		}

		reversed := manifest.Clone()
		defs := reversed.ExecutableDefinitions
		reversed.ExecutableDefinitions = []domain.ExecutableDefinition{defs[2], defs[1], defs[0]}
		reversedDigest, err := reversed.ComputeSemanticDigest()
		if err != nil || reversedDigest != digest {
			t.Fatalf("declaration order changed digest: got %q want %q err=%v", reversedDigest, digest, err)
		}
		if err := reversed.Validate(); err != nil {
			t.Fatalf("reversed declarations should validate with same digest: %v", err)
		}

		telemetryCopy := manifest.Clone()
		telemetryCopy.ExecutableDefinitions[2].Rule.Telemetry.EvalRuns = 99
		telemetryDigest, err := telemetryCopy.ComputeSemanticDigest()
		if err != nil || telemetryDigest != digest {
			t.Fatalf("runtime telemetry changed digest: got %q want %q err=%v", telemetryDigest, digest, err)
		}
		if manifest.ExecutableDefinitions[2].Rule.Telemetry.EvalRuns != 7 {
			t.Fatal("cloned telemetry mutation leaked into original")
		}

		changedBody := manifest.Clone()
		changedBody.ExecutableDefinitions[2].Rule.MangleClause = "eligible(X) :- approved(X)."
		bodyDigest, err := changedBody.ComputeSemanticDigest()
		if err != nil || bodyDigest == digest {
			t.Fatalf("changed guard body must change digest: got %q want != %q err=%v", bodyDigest, digest, err)
		}
		changedTarget := manifest.Clone()
		changedTarget.ExecutableDefinitions[1].Clause = "transition(approve)."
		targetDigest, err := changedTarget.ComputeSemanticDigest()
		if err != nil || targetDigest == digest {
			t.Fatalf("changed transition target must change digest: got %q want != %q err=%v", targetDigest, digest, err)
		}
		if manifest.ExecutableDefinitions[0].DefinitionID != "state:new" ||
			manifest.ExecutableDefinitions[2].Rule.MangleClause != "eligible(X) :- referred(X)." ||
			manifest.SemanticDigest != digest {
			t.Fatal("digest computation or clones mutated the published manifest")
		}

		originalTargets := manifest.RoleSpecs[0].AllowedTargetTypes()
		cloned := manifest.Clone()
		cloned.RoleSpecs[0].TargetTypes[0] = "type:Company"
		cloned.RoleSpecs[0].TargetTypes = append(cloned.RoleSpecs[0].TargetTypes, "type:Bot")
		if got := manifest.RoleSpecs[0].AllowedTargetTypes(); len(got) != len(originalTargets) ||
			!stage7WaveAContainsString(got, "type:Org") || !stage7WaveAContainsString(got, "type:Person") {
			t.Fatalf("clone mutation leaked into original RoleSpec targets: got=%v want=%v", got, originalTargets)
		}
		afterDigest, err := manifest.ComputeSemanticDigest()
		if err != nil || afterDigest != digest {
			t.Fatalf("original digest changed after clone edits: got %q want %q err=%v", afterDigest, digest, err)
		}
		clonedTargets := cloned.RoleSpecs[0].AllowedTargetTypes()
		if !stage7WaveAContainsString(clonedTargets, "type:Company") || !stage7WaveAContainsString(clonedTargets, "type:Bot") ||
			stage7WaveAContainsString(clonedTargets, "type:Org") {
			t.Fatalf("clone edits not isolated: got=%v", clonedTargets)
		}
	})

	t.Run("ManifestCanonicalImportRepresentations", func(t *testing.T) {
		t.Parallel()
		manifestRaw := func(imports string) string {
			return `{"manifest":{"process_def_id":"process:leasing","version":1,` + imports + `}}`
		}
		decodeManifest := func(raw string) domain.SemanticManifest {
			t.Helper()
			var req catalog.RegisterManifestReq
			if err := json.Unmarshal([]byte(raw), &req); err != nil {
				t.Fatalf("decode manifest %s: %v", raw, err)
			}
			return stage7WaveAManifestWithDigest(t, req.Manifest)
		}
		forms := []struct {
			name string
			raw  string
		}{
			{name: "aliasOnly", raw: manifestRaw(`"import_aliases":{"crm":"/crm"}`)},
			{name: "importsOnly", raw: manifestRaw(`"imports":[{"alias":"crm","target_space_path":"/crm"}]`)},
			{name: "bothAgreeing", raw: manifestRaw(`"import_aliases":{"crm":"/crm"},"imports":[{"alias":"crm","target_space_path":"/crm"}]`)},
		}
		var canonicalDigest string
		for _, form := range forms {
			manifest := decodeManifest(form.raw)
			if err := manifest.Validate(); err != nil {
				t.Fatalf("%s manifest rejected: %v", form.name, err)
			}
			if canonicalDigest == "" {
				canonicalDigest = manifest.SemanticDigest
				continue
			}
			if manifest.SemanticDigest != canonicalDigest {
				t.Fatalf("%s digest = %q, want canonical %q", form.name, manifest.SemanticDigest, canonicalDigest)
			}
		}
		retargeted := decodeManifest(manifestRaw(`"import_aliases":{"crm":"/crm-archive"}`))
		if retargeted.SemanticDigest == canonicalDigest {
			t.Fatalf("changed import destination must change digest: %q", retargeted.SemanticDigest)
		}
		if err := retargeted.Validate(); err != nil {
			t.Fatalf("retargeted manifest should remain structurally valid: %v", err)
		}
		remapped := decodeManifest(manifestRaw(`"imports":[{"alias":"crm","target_space_path":"/crm","predicate_aliases":{"customer":"crm.customer"}}]`))
		if remapped.SemanticDigest == canonicalDigest {
			t.Fatalf("predicate remapping must change digest: %q", remapped.SemanticDigest)
		}
		if err := remapped.Validate(); err != nil {
			t.Fatalf("predicate-remapped manifest should remain structurally valid: %v", err)
		}
	})

	t.Run("ManifestDigestValidationAndSignatureArity", func(t *testing.T) {
		t.Parallel()
		roleDefs := []domain.RoleDef{
			{Name: "subject", EntityKind: "entity"},
			{Name: "role", EntityKind: "role"},
			{Name: "object", EntityKind: "entity"},
		}
		base := stage7WaveAManifestWithDigest(t, domain.SemanticManifest{
			ProcessDefID: "process:leasing",
			Version:      1,
			RuleVersions: map[string]uint64{"eligible": 2},
			PredicateSignatures: map[string]domain.PredicateSignature{
				"role": {
					Predicate: "role",
					Arity:     3,
					ArgTypes:  []string{"entity", "role", "entity"},
					Roles:     roleDefs,
					Version:   1,
				},
			},
			ExecutableDefinitions: []domain.ExecutableDefinition{{
				DefinitionID: "eligible",
				Kind:         "guard",
				Predicate:    "eligible",
				Version:      2,
				Rule: &domain.RuleDef{
					ID:           "eligible",
					Version:      2,
					MangleClause: "eligible(X) :- referred(X).",
				},
			}},
		})
		baseWire, _ := roundTripJSON(t, catalog.RegisterManifestReq{Manifest: base})
		if err := baseWire.Manifest.Validate(); err != nil {
			t.Fatalf("round-tripped valid role/3 manifest rejected: %v", err)
		}

		edited := base.Clone()
		edited.ExecutableDefinitions[0].Rule.MangleClause = "eligible(X) :- approved(X)."
		editedWire, _ := roundTripJSON(t, catalog.RegisterManifestReq{Manifest: edited})
		if err := editedWire.Manifest.Validate(); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("stale digest after guard body edit must be rejected, got %v", err)
		}
		recomputed := stage7WaveAManifestWithDigest(t, edited)
		recomputedWire, _ := roundTripJSON(t, catalog.RegisterManifestReq{Manifest: recomputed})
		if err := recomputedWire.Manifest.Validate(); err != nil {
			t.Fatalf("recomputed edited manifest should validate: %v", err)
		}

		roleArity2 := base.Clone()
		sig := roleArity2.PredicateSignatures["role"]
		sig.Arity = 2
		sig.ArgTypes = []string{"entity", "role"}
		sig.Roles = sig.Roles[:2]
		roleArity2.PredicateSignatures["role"] = sig
		roleArity2 = stage7WaveAManifestWithDigest(t, roleArity2)
		if err := roleArity2.Validate(); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("binary role signature must be rejected, got %v", err)
		}

		shortRoles := base.Clone()
		sig = shortRoles.PredicateSignatures["role"]
		sig.Roles = sig.Roles[:2]
		shortRoles.PredicateSignatures["role"] = sig
		shortRoles = stage7WaveAManifestWithDigest(t, shortRoles)
		if err := shortRoles.Validate(); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("role list shorter than arity must be rejected, got %v", err)
		}

		zeroArity := base.Clone()
		zeroArity.PredicateSignatures["marker"] = domain.PredicateSignature{
			Predicate: "marker",
			Arity:     0,
			ArgTypes:  []string{"entity"},
		}
		zeroArity = stage7WaveAManifestWithDigest(t, zeroArity)
		if err := zeroArity.Validate(); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("zero-arity predicate with arg types must be rejected, got %v", err)
		}

		decodeSignatureManifest := func(signature string) domain.SemanticManifest {
			t.Helper()
			raw := `{"manifest":{"process_def_id":"process:leasing","version":1,"predicate_signatures":{"role":` + signature + `}}}`
			var req catalog.RegisterManifestReq
			if err := json.Unmarshal([]byte(raw), &req); err != nil {
				t.Fatalf("decode signature manifest %s: %v", raw, err)
			}
			return stage7WaveAManifestWithDigest(t, req.Manifest)
		}
		explicitEmptyArgTypes := decodeSignatureManifest(`{"predicate":"role","arity":3,"arg_types":[]}`)
		if err := explicitEmptyArgTypes.Validate(); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("explicit empty arg_types for role/3 must be rejected, got %v", err)
		}
		explicitEmptyRoles := decodeSignatureManifest(`{"predicate":"role","arity":3,"roles":[]}`)
		if err := explicitEmptyRoles.Validate(); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("explicit empty roles for role/3 must be rejected, got %v", err)
		}
		omittedShapes := decodeSignatureManifest(`{"predicate":"role","arity":3}`)
		if err := omittedShapes.Validate(); err != nil {
			t.Fatalf("omitted optional shape lists must remain valid: %v", err)
		}
		explicitShapes := decodeSignatureManifest(`{"predicate":"role","arity":3,"arg_types":["entity","role","entity"],"roles":[{"name":"subject","entity_kind":"entity"},{"name":"role","entity_kind":"role"},{"name":"object","entity_kind":"entity"}]}`)
		if err := explicitShapes.Validate(); err != nil {
			t.Fatalf("explicit correctly sized role/3 shapes must remain valid: %v", err)
		}
	})

	t.Run("ManifestDependencyClosure", func(t *testing.T) {
		t.Parallel()
		hierarchy := domain.NewTypeHierarchy()
		if err := hierarchy.AddSubtypeOf("Employee", "Person"); err != nil {
			t.Fatalf("AddSubtypeOf Employee->Person: %v", err)
		}
		complete := stage7WaveAManifestWithDigest(t, domain.SemanticManifest{
			ProcessDefID:  "process:lease",
			Version:       1,
			RuleVersions:  map[string]uint64{"ready": 1, "eligible": 2},
			TypeVersions:  map[string]uint64{"Employee": 1, "Person": 1},
			TypeHierarchy: hierarchy,
			ExecutableDefinitions: []domain.ExecutableDefinition{
				{
					DefinitionID: "ready",
					Kind:         "guard",
					Predicate:    "ready",
					Version:      1,
					Rule: &domain.RuleDef{
						ID:           "ready",
						Version:      1,
						MangleClause: "ready(X) :- eligible(X).",
					},
				},
				{
					DefinitionID: "eligible",
					Kind:         "guard",
					Predicate:    "eligible",
					Version:      2,
					Rule: &domain.RuleDef{
						ID:           "eligible",
						Version:      2,
						MangleClause: "eligible(X) :- referred(X).",
					},
				},
			},
		})
		if err := complete.Validate(); err != nil {
			t.Fatalf("complete dependency fixture rejected: %v", err)
		}

		missingEligible := complete.Clone()
		filtered := make([]domain.ExecutableDefinition, 0, len(missingEligible.ExecutableDefinitions))
		for _, definition := range missingEligible.ExecutableDefinitions {
			if definition.DefinitionID != "eligible" {
				filtered = append(filtered, definition)
			}
		}
		missingEligible.ExecutableDefinitions = filtered
		missingEligible = stage7WaveAManifestWithDigest(t, missingEligible)
		err := missingEligible.Validate()
		if !errors.Is(err, domain.ErrMissingDependency) || !strings.Contains(err.Error(), "eligible") {
			t.Fatalf("missing pinned guard must fail with dependency error, got %v", err)
		}
		var depErr *domain.MissingDependencyError
		if !errors.As(err, &depErr) || depErr.ID != "eligible" || depErr.Version != 2 {
			t.Fatalf("missing dependency error details mismatch: %+v", depErr)
		}

		wrongVersion := complete.Clone()
		for i := range wrongVersion.ExecutableDefinitions {
			if wrongVersion.ExecutableDefinitions[i].DefinitionID == "eligible" {
				wrongVersion.ExecutableDefinitions[i].Version = 3
				if wrongVersion.ExecutableDefinitions[i].Rule != nil {
					wrongVersion.ExecutableDefinitions[i].Rule.Version = 3
				}
			}
		}
		wrongVersion = stage7WaveAManifestWithDigest(t, wrongVersion)
		err = wrongVersion.Validate()
		if !errors.Is(err, domain.ErrMissingDependency) || !strings.Contains(err.Error(), "eligible") {
			t.Fatalf("substituted eligible@3 must fail closure for eligible@2, got %v", err)
		}

		duplicate := complete.Clone()
		duplicate.ExecutableDefinitions = append(duplicate.ExecutableDefinitions, duplicate.ExecutableDefinitions[1].Clone())
		duplicate = stage7WaveAManifestWithDigest(t, duplicate)
		err = duplicate.Validate()
		if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "eligible") {
			t.Fatalf("duplicate eligible identity must be rejected, got %v", err)
		}

		missingParent := complete.Clone()
		missingParent.TypeVersions = map[string]uint64{"Employee": 1}
		missingParent = stage7WaveAManifestWithDigest(t, missingParent)
		err = missingParent.Validate()
		if !errors.Is(err, domain.ErrMissingDependency) || !strings.Contains(err.Error(), "Person") {
			t.Fatalf("unpinned parent type must fail with dependency error, got %v", err)
		}

		workingClause := complete.Clone()
		for i := range workingClause.ExecutableDefinitions {
			if workingClause.ExecutableDefinitions[i].DefinitionID == "eligible" {
				workingClause.ExecutableDefinitions[i].Rule = nil
				workingClause.ExecutableDefinitions[i].Clause = "eligible(X) :- referred(X)."
			}
		}
		workingClause = stage7WaveAManifestWithDigest(t, workingClause)
		if err := workingClause.Validate(); err != nil {
			t.Fatalf("ready@1 with working eligible clause must pass: %v", err)
		}

		noBody := workingClause.Clone()
		for i := range noBody.ExecutableDefinitions {
			if noBody.ExecutableDefinitions[i].DefinitionID == "eligible" {
				noBody.ExecutableDefinitions[i].Rule = nil
				noBody.ExecutableDefinitions[i].Clause = ""
			}
		}
		noBody = stage7WaveAManifestWithDigest(t, noBody)
		err = noBody.Validate()
		if !errors.Is(err, domain.ErrMissingDependency) || !strings.Contains(err.Error(), "eligible@2") {
			t.Fatalf("metadata-only eligible@2 must return MissingDependencyError, got %v", err)
		}
		var noBodyDepErr *domain.MissingDependencyError
		if !errors.As(err, &noBodyDepErr) || noBodyDepErr.ID != "eligible" || noBodyDepErr.Version != 2 {
			t.Fatalf("metadata-only dependency details mismatch: %+v", noBodyDepErr)
		}

		whitespaceBody := workingClause.Clone()
		for i := range whitespaceBody.ExecutableDefinitions {
			if whitespaceBody.ExecutableDefinitions[i].DefinitionID == "eligible" {
				whitespaceBody.ExecutableDefinitions[i].Clause = ""
				whitespaceBody.ExecutableDefinitions[i].Rule = &domain.RuleDef{
					ID:           "eligible",
					Version:      2,
					MangleClause: "   ",
				}
			}
		}
		whitespaceBody = stage7WaveAManifestWithDigest(t, whitespaceBody)
		err = whitespaceBody.Validate()
		if !errors.Is(err, domain.ErrMissingDependency) || !strings.Contains(err.Error(), "eligible@2") {
			t.Fatalf("whitespace-only eligible@2 rule must return MissingDependencyError, got %v", err)
		}
		var whitespaceDepErr *domain.MissingDependencyError
		if !errors.As(err, &whitespaceDepErr) || whitespaceDepErr.ID != "eligible" || whitespaceDepErr.Version != 2 {
			t.Fatalf("whitespace dependency details mismatch: %+v", whitespaceDepErr)
		}
	})

	t.Run("ManifestImportAliasConflict", func(t *testing.T) {
		t.Parallel()
		manifest := stage7WaveAManifestWithDigest(t, domain.SemanticManifest{
			ProcessDefID:  "process:leasing",
			Version:       1,
			ImportAliases: map[string]string{"crm": "/crm-active"},
			Imports: []domain.ManifestImportAlias{{
				Alias:           "crm",
				TargetSpacePath: "/crm-active",
			}},
		})
		if err := manifest.Validate(); err != nil {
			t.Fatalf("consistent import alias manifest rejected: %v", err)
		}
		wireReq, raw := roundTripJSON(t, catalog.RegisterManifestReq{Manifest: manifest})
		if err := wireReq.Manifest.Validate(); err != nil {
			t.Fatalf("round-tripped import alias manifest rejected: %v", err)
		}
		if len(wireReq.Manifest.ImportAliases) != 1 || wireReq.Manifest.ImportAliases["crm"] != "/crm-active" ||
			len(wireReq.Manifest.Imports) != 1 || wireReq.Manifest.Imports[0].TargetSpacePath != "/crm-active" ||
			strings.Contains(raw, "/crm-archive") {
			t.Fatalf("import alias wire shape ambiguous: %s", raw)
		}

		conflictingAlias := manifest.Clone()
		conflictingAlias.ImportAliases["crm"] = "/crm-archive"
		conflictingAlias = stage7WaveAManifestWithDigest(t, conflictingAlias)
		err := conflictingAlias.Validate()
		if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "crm") {
			t.Fatalf("cross-representation alias conflict must identify crm, got %v", err)
		}

		conflictingImport := manifest.Clone()
		conflictingImport.Imports = append(conflictingImport.Imports, domain.ManifestImportAlias{
			Alias:           "crm",
			TargetSpacePath: "/crm-archive",
		})
		conflictingImport = stage7WaveAManifestWithDigest(t, conflictingImport)
		err = conflictingImport.Validate()
		if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "crm") {
			t.Fatalf("duplicate conflicting Imports entry must identify crm, got %v", err)
		}

		decodeDetailedImport := func(imports string) domain.SemanticManifest {
			t.Helper()
			raw := `{"manifest":{"process_def_id":"process:leasing","version":1,"imports":` + imports + `}}`
			var req catalog.RegisterManifestReq
			if err := json.Unmarshal([]byte(raw), &req); err != nil {
				t.Fatalf("decode detailed import manifest %s: %v", raw, err)
			}
			return stage7WaveAManifestWithDigest(t, req.Manifest)
		}
		unresolvedDetailed := decodeDetailedImport(`[{"alias":"crm","predicate_aliases":{"customer":"crm.customer"}}]`)
		err = unresolvedDetailed.Validate()
		if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "crm") {
			t.Fatalf("detailed-only unresolved crm target must be rejected naming crm, got %v", err)
		}
		whitespaceDetailed := decodeDetailedImport(`[{"alias":"crm","target_space_path":"   ","predicate_aliases":{"customer":"crm.customer"}}]`)
		err = whitespaceDetailed.Validate()
		if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "crm") {
			t.Fatalf("detailed-only whitespace crm target must be rejected naming crm, got %v", err)
		}
		resolvedDetailed := decodeDetailedImport(`[{"alias":"crm","target_space_path":"/crm-active","predicate_aliases":{"customer":"crm.customer"}}]`)
		if err := resolvedDetailed.Validate(); err != nil {
			t.Fatalf("detailed-only crm with resolved target should succeed: %v", err)
		}
	})

	t.Run("CoverageWatermarkProof", func(t *testing.T) {
		t.Parallel()
		required := map[string]uint64{"crm": 42, "mail": 42}
		base := domain.CoverageProof{
			WindowClosed:        true,
			RequiredWatermarks:  required,
			PermissionsComplete: true,
			NotTruncated:        true,
		}
		missingMail := base
		missingMail.SourceWatermarks = map[string]uint64{"crm": 42}
		got := missingMail.ToInputCoverage()
		if got.Complete || got.Reason != domain.CoverageReasonWatermarksMissing {
			t.Fatalf("missing required mail source must be incomplete, got %+v", got)
		}
		laggingCRM := base
		laggingCRM.SourceWatermarks = map[string]uint64{"crm": 41, "mail": 42}
		got = laggingCRM.ToInputCoverage()
		if got.Complete || got.Reason != domain.CoverageReasonWatermarksBehind {
			t.Fatalf("lagging CRM watermark must be incomplete, got %+v", got)
		}
		current := base
		current.SourceWatermarks = map[string]uint64{"crm": 42, "mail": 42}
		got = current.ToInputCoverage()
		if !got.Complete || got.Reason != domain.CoverageReasonComplete {
			t.Fatalf("all required watermarks at cut must be complete, got %+v", got)
		}

		decodeCoverage := func(reachedCRM, requiredField string) domain.CoverageProof {
			t.Helper()
			raw := `{"snapshot":{"snapshot_id":"snapshot:coverage-wire","process_def_id":"process:leasing","manifest_version":1,"semantic_digest":"sha256:coverage","known_at":"2026-02-01T12:00:00Z","version_vector":{"/leases":10,"/crm":20},"time_mapping":{"/leases":42,"/crm":42},"coverage":{"window_closed":true,"source_watermarks":{"crm":` + reachedCRM + `},` + requiredField + `"permissions_complete":true,"not_truncated":true}}}`
			var req catalog.RegisterVerifiedSnapshotReq
			if err := json.Unmarshal([]byte(raw), &req); err != nil {
				t.Fatalf("decode coverage snapshot %s: %v", raw, err)
			}
			return req.Snapshot.Coverage
		}
		omittedRequired := decodeCoverage("41", "")
		if got := omittedRequired.ToInputCoverage(); got.Complete || got.Reason != domain.CoverageReasonWatermarksMissing {
			t.Fatalf("omitted required_watermarks must fail closed as incomplete, got %+v", got)
		}
		emptyRequired := decodeCoverage("41", `"required_watermarks":{},`)
		if got := emptyRequired.ToInputCoverage(); got.Complete || got.Reason != domain.CoverageReasonWatermarksMissing {
			t.Fatalf("empty required_watermarks must fail closed as incomplete, got %+v", got)
		}
		behindRequired := decodeCoverage("41", `"required_watermarks":{"crm":42},`)
		if got := behindRequired.ToInputCoverage(); got.Complete || got.Reason != domain.CoverageReasonWatermarksBehind {
			t.Fatalf("reached CRM=41 with required CRM=42 must be incomplete, got %+v", got)
		}
		metRequired := decodeCoverage("42", `"required_watermarks":{"crm":42},`)
		if got := metRequired.ToInputCoverage(); !got.Complete || got.Reason != domain.CoverageReasonComplete {
			t.Fatalf("reached CRM=42 with required CRM=42 must be complete, got %+v", got)
		}

		snapshot := domain.VerifiedSnapshot{
			SnapshotID:      "snapshot:coverage",
			ProcessDefID:    "process:leasing",
			ManifestVersion: 1,
			SemanticDigest:  "sha256:coverage",
			KnownAt:         time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC),
			VersionVector:   map[string]uint64{"/leases": 10, "/crm": 20},
			TimeMapping: map[string]domain.SnapshotSequence{
				"/leases": domain.NewSnapshotSequence(42),
				"/crm":    domain.NewSnapshotSequence(42),
			},
			Coverage: laggingCRM,
		}
		if err := snapshot.Validate(); err != nil {
			t.Fatalf("coverage snapshot fixture invalid: %v", err)
		}
		laggingWire, _ := roundTripJSON(t, catalog.RegisterVerifiedSnapshotReq{Snapshot: snapshot})
		got = laggingWire.Snapshot.Coverage.ToInputCoverage()
		if got.Complete || got.Reason != domain.CoverageReasonWatermarksBehind {
			t.Fatalf("lagging watermark lost after snapshot DTO round-trip: %+v", got)
		}
		snapshot.Coverage = current
		completeWire, _ := roundTripJSON(t, catalog.RegisterVerifiedSnapshotReq{Snapshot: snapshot})
		got = completeWire.Snapshot.Coverage.ToInputCoverage()
		if !got.Complete || got.Reason != domain.CoverageReasonComplete {
			t.Fatalf("complete watermark lost after snapshot DTO round-trip: %+v", got)
		}
	})

	t.Run("VerifiedSnapshotLocatability", func(t *testing.T) {
		t.Parallel()
		snapshot := domain.VerifiedSnapshot{
			SnapshotID:      "snapshot:locatable",
			ProcessDefID:    "process:leasing",
			ManifestVersion: 1,
			SemanticDigest:  "sha256:leasing",
			KnownAt:         time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC),
			VersionVector:   map[string]uint64{"/leases": 10, "/crm": 20},
			TimeMapping: map[string]domain.SnapshotSequence{
				"/leases": domain.NewSnapshotSequence(42),
				"/crm":    domain.NewSnapshotSequence(42),
			},
			Coverage: domain.CoverageProof{
				WindowClosed:        true,
				SourceWatermarks:    map[string]uint64{"crm": 42},
				RequiredWatermarks:  map[string]uint64{"crm": 42},
				PermissionsComplete: true,
				NotTruncated:        true,
			},
		}
		wireReq, _ := roundTripJSON(t, catalog.RegisterVerifiedSnapshotReq{Snapshot: snapshot})
		if err := wireReq.Snapshot.Validate(); err != nil {
			t.Fatalf("round-tripped locatable snapshot rejected: %v", err)
		}

		missingMapping := snapshot.Clone()
		delete(missingMapping.TimeMapping, "/crm")
		err := missingMapping.Validate()
		if !errors.Is(err, domain.ErrSnapshotUnlocatable) || !strings.Contains(err.Error(), "/crm") {
			t.Fatalf("missing CRM time mapping must be unlocatable, got %v", err)
		}

		missingBinding := snapshot.Clone()
		missingBinding.ProcessDefID = ""
		if err := missingBinding.Validate(); !errors.Is(err, domain.ErrSnapshotUnlocatable) {
			t.Fatalf("snapshot without manifest binding must be unlocatable, got %v", err)
		}
		missingVersion := snapshot.Clone()
		missingVersion.ManifestVersion = 0
		if err := missingVersion.Validate(); !errors.Is(err, domain.ErrSnapshotUnlocatable) {
			t.Fatalf("snapshot without manifest version must be unlocatable, got %v", err)
		}
		missingDigest := snapshot.Clone()
		missingDigest.SemanticDigest = ""
		if err := missingDigest.Validate(); !errors.Is(err, domain.ErrSnapshotUnlocatable) {
			t.Fatalf("snapshot without semantic digest must be unlocatable, got %v", err)
		}

		emptyDirectory := snapshot.Clone()
		emptyDirectory.VersionVector = map[string]uint64{"/leases": 10, "/empty": 0}
		emptyDirectory.TimeMapping = map[string]domain.SnapshotSequence{
			"/leases": domain.NewSnapshotSequence(42),
			"/empty":  domain.NewSnapshotSequence(0),
		}
		if err := emptyDirectory.Validate(); err != nil {
			t.Fatalf("present zero sequence for empty directory must be valid: %v", err)
		}
		missingEmptyMapping := emptyDirectory.Clone()
		delete(missingEmptyMapping.TimeMapping, "/empty")
		if err := missingEmptyMapping.Validate(); !errors.Is(err, domain.ErrSnapshotUnlocatable) {
			t.Fatalf("empty directory missing mapping must be unlocatable, got %v", err)
		}
		nullEmptyMapping := emptyDirectory.Clone()
		nullEmptyMapping.TimeMapping["/empty"] = domain.SnapshotSequence{}
		if err := nullEmptyMapping.Validate(); !errors.Is(err, domain.ErrSnapshotUnlocatable) {
			t.Fatalf("null empty directory mapping must be unlocatable, got %v", err)
		}

		decodeSnapshot := func(timeMapping string) domain.VerifiedSnapshot {
			t.Helper()
			raw := `{"snapshot":{"snapshot_id":"snapshot:wire","process_def_id":"process:leasing","manifest_version":1,"semantic_digest":"sha256:leases","known_at":"2026-02-01T12:00:00Z","version_vector":{"/leases":10,"/crm":0},"time_mapping":` + timeMapping + `,"coverage":{"window_closed":true,"source_watermarks":{"crm":42},"required_watermarks":{"crm":42},"permissions_complete":true,"not_truncated":true}}}`
			var req catalog.RegisterVerifiedSnapshotReq
			if err := json.Unmarshal([]byte(raw), &req); err != nil {
				t.Fatalf("decode snapshot %s: %v", raw, err)
			}
			return req.Snapshot
		}
		numericZero := decodeSnapshot(`{"/leases":42,"/crm":0}`)
		if err := numericZero.Validate(); err != nil {
			t.Fatalf("numeric zero CRM sequence must pass validation: %v", err)
		}
		if !numericZero.TimeMapping["/crm"].Resolved || numericZero.TimeMapping["/crm"].Sequence != 0 {
			t.Fatalf("numeric zero CRM coordinate lost presence: %+v", numericZero.TimeMapping["/crm"])
		}
		nullCRM := decodeSnapshot(`{"/leases":42,"/crm":null}`)
		if err := nullCRM.Validate(); !errors.Is(err, domain.ErrSnapshotUnlocatable) || !strings.Contains(err.Error(), "/crm") {
			t.Fatalf("null CRM coordinate must be unlocatable naming /crm, got %v", err)
		}
		omittedCRM := decodeSnapshot(`{"/leases":42}`)
		if err := omittedCRM.Validate(); !errors.Is(err, domain.ErrSnapshotUnlocatable) || !strings.Contains(err.Error(), "/crm") {
			t.Fatalf("omitted CRM coordinate must be unlocatable naming /crm, got %v", err)
		}
		missingKnownAt := numericZero.Clone()
		missingKnownAt.KnownAt = time.Time{}
		if err := missingKnownAt.Validate(); !errors.Is(err, domain.ErrSnapshotUnlocatable) {
			t.Fatalf("snapshot without known_at instant must be unlocatable, got %v", err)
		}
	})

	t.Run("IntervalOrderingAndWire", func(t *testing.T) {
		t.Parallel()
		base := time.Date(2026, 4, 1, 14, 0, 0, 0, time.UTC)
		first, err := domain.NewUncertainInterval(base, base.Add(time.Minute))
		if err != nil {
			t.Fatalf("first uncertain interval: %v", err)
		}
		second, err := domain.NewUncertainInterval(base.Add(10*time.Minute), base.Add(11*time.Minute))
		if err != nil {
			t.Fatalf("second uncertain interval: %v", err)
		}
		if order, ok := domain.CompareEffectiveIntervals(first, second); !ok || order != -1 {
			t.Fatalf("disjoint uncertain intervals should order first<second: order=%d ok=%v", order, ok)
		}
		if order, ok := domain.CompareEffectiveIntervals(second, first); !ok || order != 1 {
			t.Fatalf("disjoint uncertain intervals should order second>first: order=%d ok=%v", order, ok)
		}
		durationLater, err := domain.NewDurationInterval(base.Add(10*time.Minute), base.Add(11*time.Minute))
		if err != nil {
			t.Fatalf("later duration interval: %v", err)
		}
		if order, ok := domain.CompareEffectiveIntervals(first, durationLater); !ok || order != -1 {
			t.Fatalf("uncertain before later duration should order: order=%d ok=%v", order, ok)
		}
		if order, ok := domain.CompareEffectiveIntervals(durationLater, first); !ok || order != 1 {
			t.Fatalf("later duration after uncertain should order: order=%d ok=%v", order, ok)
		}
		durationEarlier, err := domain.NewDurationInterval(base.Add(-10*time.Minute), base.Add(-time.Minute))
		if err != nil {
			t.Fatalf("earlier duration interval: %v", err)
		}
		if order, ok := domain.CompareEffectiveIntervals(durationEarlier, first); !ok || order != -1 {
			t.Fatalf("earlier duration before uncertain should order: order=%d ok=%v", order, ok)
		}
		if order, ok := domain.CompareEffectiveIntervals(first, durationEarlier); !ok || order != 1 {
			t.Fatalf("uncertain after earlier duration should order: order=%d ok=%v", order, ok)
		}
		touching, err := domain.NewUncertainInterval(base.Add(time.Minute), base.Add(2*time.Minute))
		if err != nil {
			t.Fatalf("touching uncertain interval: %v", err)
		}
		if _, ok := domain.CompareEffectiveIntervals(first, touching); ok {
			t.Fatal("touching uncertain intervals must remain unorderable")
		}
		if _, ok := domain.CompareEffectiveIntervals(touching, first); ok {
			t.Fatal("touching uncertain intervals must remain unorderable in reverse")
		}
		overlapping, err := domain.NewUncertainInterval(base.Add(30*time.Second), base.Add(2*time.Minute))
		if err != nil {
			t.Fatalf("overlapping uncertain interval: %v", err)
		}
		if _, ok := domain.CompareEffectiveIntervals(first, overlapping); ok {
			t.Fatal("overlapping uncertain intervals must remain unorderable")
		}

		duration, err := domain.NewDurationInterval(base, base.Add(time.Minute))
		if err != nil {
			t.Fatalf("duration interval: %v", err)
		}
		knownAt := base.Add(2 * time.Hour)
		obsReq := space.IngestObservationReq{
			SpacePath: "/leases",
			Observation: domain.Observation{
				ID:        "obs:duration",
				SpacePath: "/leases",
				Excerpt:   "viewing",
			},
			EffectiveInterval: &duration,
			KnownAt:           &knownAt,
		}
		obsWire, obsRaw := roundTripJSON(t, obsReq)
		var obsEnvelope struct {
			Interval map[string]json.RawMessage `json:"effective_interval"`
		}
		if err := json.Unmarshal([]byte(obsRaw), &obsEnvelope); err != nil {
			t.Fatalf("decode duration observation wire: %v", err)
		}
		for _, key := range []string{"kind", "start", "end"} {
			if _, ok := obsEnvelope.Interval[key]; !ok {
				t.Fatalf("duration interval missing %q: %s", key, obsRaw)
			}
		}
		for _, key := range []string{"earliest", "latest"} {
			if _, ok := obsEnvelope.Interval[key]; ok {
				t.Fatalf("duration interval must omit %q: %s", key, obsRaw)
			}
		}
		if obsWire.EffectiveInterval == nil || obsWire.EffectiveInterval.Kind != domain.IntervalKindDuration ||
			!obsWire.EffectiveInterval.Start.Equal(base) || !obsWire.EffectiveInterval.End.Equal(base.Add(time.Minute)) ||
			obsWire.EffectiveInterval.Validate() != nil {
			t.Fatalf("duration interval round-trip mismatch: %+v raw=%s", obsWire.EffectiveInterval, obsRaw)
		}

		uncertainStart := base.Add(3 * time.Minute)
		uncertainEnd := uncertainStart.Add(time.Minute)
		uncertain, err := domain.NewUncertainInterval(uncertainStart, uncertainEnd)
		if err != nil {
			t.Fatalf("uncertain claim interval: %v", err)
		}
		claimReq := space.IngestClaimReq{
			SpacePath: "/leases",
			Claim: domain.Claim{
				ID:        "claim:uncertain",
				ObsID:     "obs:duration",
				Predicate: "related",
			},
			EffectiveInterval: &uncertain,
			KnownAt:           &knownAt,
		}
		claimWire, claimRaw := roundTripJSON(t, claimReq)
		var claimEnvelope struct {
			Interval map[string]json.RawMessage `json:"effective_interval"`
		}
		if err := json.Unmarshal([]byte(claimRaw), &claimEnvelope); err != nil {
			t.Fatalf("decode uncertain claim wire: %v", err)
		}
		for _, key := range []string{"kind", "earliest", "latest"} {
			if _, ok := claimEnvelope.Interval[key]; !ok {
				t.Fatalf("uncertain interval missing %q: %s", key, claimRaw)
			}
		}
		for _, key := range []string{"start", "end"} {
			if _, ok := claimEnvelope.Interval[key]; ok {
				t.Fatalf("uncertain interval must omit %q: %s", key, claimRaw)
			}
		}
		if claimWire.EffectiveInterval == nil || !claimWire.EffectiveInterval.IsUncertain() ||
			!claimWire.EffectiveInterval.Earliest.Equal(uncertainStart) ||
			!claimWire.EffectiveInterval.Latest.Equal(uncertainEnd) ||
			claimWire.EffectiveInterval.Validate() != nil {
			t.Fatalf("uncertain interval round-trip mismatch: %+v raw=%s", claimWire.EffectiveInterval, claimRaw)
		}
	})

	t.Run("TransitionVersion", func(t *testing.T) {
		t.Parallel()
		const baseJSON = `{"instance_id":"lease:301","dimension":"viewing","rule_id":"rule:view","event_id":"event:1","prev_state_id":"state:pending","next_state_id":"state:viewed","guard_truth":"TRUE","input_coverage":{"complete":true}}`
		var missingVersion domain.TransitionProjection
		if err := json.Unmarshal([]byte(baseJSON), &missingVersion); err != nil {
			t.Fatalf("decode missing version projection: %v", err)
		}
		if err := missingVersion.Validate(); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("missing process_def_version must fail validation, got %v", err)
		}
		const zeroJSON = `{"instance_id":"lease:301","process_def_version":0,"dimension":"viewing","rule_id":"rule:view","event_id":"event:1","prev_state_id":"state:pending","next_state_id":"state:viewed","guard_truth":"TRUE","input_coverage":{"complete":true}}`
		var explicitZero domain.TransitionProjection
		if err := json.Unmarshal([]byte(zeroJSON), &explicitZero); err != nil {
			t.Fatalf("decode explicit zero projection: %v", err)
		}
		if err := explicitZero.Validate(); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("explicit zero process_def_version must fail validation, got %v", err)
		}

		keys := make([]string, 0, 2)
		for _, version := range []uint64{1, 2} {
			projection := missingVersion
			projection.ProcessDefVersion = version
			if err := projection.Validate(); err != nil {
				t.Fatalf("valid version %d projection rejected: %v", version, err)
			}
			wire, _ := roundTripJSON(t, projection)
			if wire.ProcessDefVersion != version || wire.DedupKey() != projection.DedupKey() {
				t.Fatalf("version %d dedup key lost across wire: got=%q want=%q", version, wire.DedupKey(), projection.DedupKey())
			}
			keys = append(keys, wire.DedupKey())
		}
		if keys[0] == keys[1] {
			t.Fatalf("distinct definition versions collapsed to same dedup key: %q", keys[0])
		}
	})

	t.Run("SchemaNegativeLimit", func(t *testing.T) {
		t.Parallel()
		cat := scCatalogWithEntities(
			map[string]domain.SpaceNode{"/public": scPublicSpace("/public")},
			scEntity("/public", "root", domain.VisibilityPublic),
		)
		viewer := userPrincipal("user:viewer")
		reader := NewMemGraphReader()
		_, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode:            domain.ScopeModeRoots,
			ViewerSpacePath: "/public",
			RootEntityIDs:   []string{"root"},
			Budget:          domain.EvalBudget{MaxSchemaRowsRead: -1},
		})
		if !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("negative max_schema_rows_read must fail with ErrInvalidInput, got %v", err)
		}
		if len(reader.OntologyCalls) != 0 || len(reader.NeighborCalls) != 0 || len(reader.FactCalls) != 0 ||
			len(reader.SpaceFactCalls) != 0 || len(reader.BudgetCalls) != 0 {
			t.Fatalf("negative budget must fail before any reader I/O: ontology=%v neighbor=%v fact=%v space=%v budget=%v",
				reader.OntologyCalls, reader.NeighborCalls, reader.FactCalls, reader.SpaceFactCalls, reader.BudgetCalls)
		}
		dirReader := NewMemGraphReader()
		_, err = domain.CollectEvalScope(dirReader, cat, viewer, domain.ScopeRequest{
			Mode:            domain.ScopeModeDirectory,
			ViewerSpacePath: "/public",
			Budget:          domain.EvalBudget{MaxSchemaRowsRead: -1},
		})
		if !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("DIRECTORY negative max_schema_rows_read must fail with ErrInvalidInput, got %v", err)
		}
		if len(dirReader.OntologyCalls) != 0 {
			t.Fatalf("DIRECTORY negative budget must fail before reader I/O: %v", dirReader.OntologyCalls)
		}
		for _, limit := range []int{0, 1} {
			got, err := domain.CollectEvalScope(NewMemGraphReader(), cat, viewer, domain.ScopeRequest{
				Mode:            domain.ScopeModeRoots,
				ViewerSpacePath: "/public",
				RootEntityIDs:   []string{"root"},
				Budget:          domain.EvalBudget{MaxSchemaRowsRead: limit},
			})
			if err != nil {
				t.Fatalf("max_schema_rows_read=%d should normalize successfully: %v", limit, err)
			}
			if got.Manifest.Budget.MaxSchemaRowsRead != limit {
				t.Fatalf("max_schema_rows_read=%d normalized to %d", limit, got.Manifest.Budget.MaxSchemaRowsRead)
			}
		}
	})

	t.Run("ManifestExecutableBody", func(t *testing.T) {
		t.Parallel()
		decodeManifest := func(raw string) domain.SemanticManifest {
			t.Helper()
			var req catalog.RegisterManifestReq
			if err := json.Unmarshal([]byte(raw), &req); err != nil {
				t.Fatalf("decode manifest %s: %v", raw, err)
			}
			return stage7WaveAManifestWithDigest(t, req.Manifest)
		}
		guardPrefix := `{"manifest":{"process_def_id":"process:leasing","version":1,"rule_versions":{"eligible":2},"executable_definitions":[`
		manifestSuffix := `]}}`
		valid := decodeManifest(guardPrefix + `{"definition_id":"eligible","kind":"guard","predicate":"eligible","version":2,"rule":{"id":"eligible","version":2,"mangle_clause":"eligible(X) :- referred(X)."}}` + manifestSuffix)
		if err := valid.Validate(); err != nil {
			t.Fatalf("single valid guard body must validate: %v", err)
		}
		conflicting := decodeManifest(guardPrefix + `{"definition_id":"eligible","kind":"guard","predicate":"eligible","version":2,"clause":"eligible(X) :- approved(X).","rule":{"id":"eligible","version":2,"mangle_clause":"eligible(X) :- referred(X)."}}` + manifestSuffix)
		err := conflicting.Validate()
		if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "eligible") {
			t.Fatalf("conflicting rule and clause bodies must fail naming eligible, got %v", err)
		}
		typedConflict := decodeManifest(guardPrefix + `{"definition_id":"eligible","kind":"guard","predicate":"eligible","version":2,"clause":"eligible(X) :- referred(X), X = 1.0.","rule":{"id":"eligible","version":2,"mangle_clause":"eligible(X) :- referred(X), X = 1."}}` + manifestSuffix)
		err = typedConflict.Validate()
		if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "eligible") {
			t.Fatalf("integer rule with float clause must fail naming eligible, got %v", err)
		}
		singleBodies := []struct {
			name   string
			rule   string
			clause string
		}{
			{name: "integerRuleOnly", rule: `{"id":"eligible","version":2,"mangle_clause":"eligible(X) :- referred(X), X = 1."}`},
			{name: "floatRuleOnly", rule: `{"id":"eligible","version":2,"mangle_clause":"eligible(X) :- referred(X), X = 1.0."}`},
			{name: "integerClauseOnly", clause: `"eligible(X) :- referred(X), X = 1."`},
			{name: "floatClauseOnly", clause: `"eligible(X) :- referred(X), X = 1.0."`},
		}
		for _, body := range singleBodies {
			entry := `{"definition_id":"eligible","kind":"guard","predicate":"eligible","version":2`
			if body.rule != "" {
				entry += `,"rule":` + body.rule
			}
			if body.clause != "" {
				entry += `,"clause":` + body.clause
			}
			entry += `}`
			single := decodeManifest(guardPrefix + entry + manifestSuffix)
			if err := single.Validate(); err != nil {
				t.Fatalf("%s must validate: %v", body.name, err)
			}
		}
		transitionPrefix := `{"manifest":{"process_def_id":"process:leasing","version":1,"executable_definitions":[`
		emptyTransition := decodeManifest(transitionPrefix + `{"definition_id":"transition:view","kind":"transition"}` + manifestSuffix)
		err = emptyTransition.Validate()
		if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "transition:view") {
			t.Fatalf("transition without content must fail naming the transition, got %v", err)
		}
		withTransitionBody := decodeManifest(transitionPrefix + `{"definition_id":"transition:view","kind":"transition","clause":"transition(view)."}` + manifestSuffix)
		if err := withTransitionBody.Validate(); err != nil {
			t.Fatalf("transition with supported body must validate: %v", err)
		}
	})

	t.Run("ManifestDuplicateRole", func(t *testing.T) {
		t.Parallel()
		decode := func(rolesJSON string) domain.SemanticManifest {
			t.Helper()
			raw := `{"manifest":{"process_def_id":"process:leasing","version":1,"type_versions":{"type:Person":1,"type:Org":1},"role_specs":` + rolesJSON + `}}`
			var req catalog.RegisterManifestReq
			if err := json.Unmarshal([]byte(raw), &req); err != nil {
				t.Fatalf("decode role manifest %s: %v", raw, err)
			}
			return stage7WaveAManifestWithDigest(t, req.Manifest)
		}
		for _, order := range []struct {
			name  string
			roles string
		}{
			{name: "personFirst", roles: `[{"name":"customer","target_types":["type:Person"]},{"name":"customer","target_types":["type:Org"]}]`},
			{name: "orgFirst", roles: `[{"name":"customer","target_types":["type:Org"]},{"name":"customer","target_types":["type:Person"]}]`},
		} {
			manifest := decode(order.roles)
			err := manifest.Validate()
			if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "customer") {
				t.Fatalf("%s duplicate customer roles must fail naming customer, got %v", order.name, err)
			}
		}
		renamed := decode(`[{"name":"customer","target_types":["type:Person"]},{"name":"tenant_company","target_types":["type:Org"]}]`)
		if err := renamed.Validate(); err != nil {
			t.Fatalf("renamed second role should validate: %v", err)
		}
	})

	t.Run("SchemaHistoricalCut", func(t *testing.T) {
		t.Parallel()
		seq := func(v uint64) *uint64 { return &v }
		cases := []struct {
			name     string
			req      space.QuerySchemaDepsReq
			present  bool
			sequence uint64
			wantAsOf string
		}{
			{name: "omittedCurrent", req: space.QuerySchemaDepsReq{EntityIDs: []string{"lease:301"}, Limit: 5}},
			{name: "explicitZero", req: space.QuerySchemaDepsReq{EntityIDs: []string{"lease:301"}, Limit: 5, AsOfSeq: seq(0)}, present: true, sequence: 0, wantAsOf: `"as_of_seq":0`},
			{name: "sequenceSeven", req: space.QuerySchemaDepsReq{EntityIDs: []string{"lease:301"}, Limit: 5, AsOfSeq: seq(7)}, present: true, sequence: 7, wantAsOf: `"as_of_seq":7`},
			{name: "sequenceNine", req: space.QuerySchemaDepsReq{EntityIDs: []string{"lease:301"}, Limit: 5, AsOfSeq: seq(9)}, present: true, sequence: 9, wantAsOf: `"as_of_seq":9`},
		}
		raws := make(map[string]string, len(cases))
		for _, tc := range cases {
			wire, raw := roundTripJSON(t, tc.req)
			gotSeq, gotPresent := wire.AsOfSequence()
			if gotPresent != tc.present || gotSeq != tc.sequence {
				t.Fatalf("%s selector round-trip mismatch: present=%v seq=%d raw=%s", tc.name, gotPresent, gotSeq, raw)
			}
			if tc.present {
				if wire.AsOfSeq == nil || *wire.AsOfSeq != tc.sequence || !strings.Contains(raw, tc.wantAsOf) {
					t.Fatalf("%s explicit selector %d lost on wire: raw=%s", tc.name, tc.sequence, raw)
				}
			} else if wire.AsOfSeq != nil || strings.Contains(raw, "as_of_seq") {
				t.Fatalf("%s omitted selector must mean current state: raw=%s", tc.name, raw)
			}
			raws[tc.name] = raw
		}
		seen := make(map[string]string, len(raws))
		for name, raw := range raws {
			if other, dup := seen[raw]; dup {
				t.Fatalf("schema contracts %q and %q collapsed to identical payload %s", other, name, raw)
			}
			seen[raw] = name
		}
		continuation := space.QuerySchemaDepsReq{EntityIDs: []string{"lease:301"}, Limit: 5, Cursor: "cursor:2", AsOfSeq: seq(7)}
		contWire, contRaw := roundTripJSON(t, continuation)
		contSeq, contPresent := contWire.AsOfSequence()
		if contWire.Cursor != "cursor:2" || !contPresent || contSeq != 7 || !strings.Contains(contRaw, `"as_of_seq":7`) {
			t.Fatalf("continuation must carry the same bound cut: %+v raw=%s", contWire, contRaw)
		}
		resp := space.QuerySchemaDepsResp{
			Facts:      []domain.SignedFactRecord{{Predicate: "process_bind", Args: []string{"lease:301", "process:leasing@1"}}},
			NextCursor: "cursor:2",
			Truncated:  true,
			RowsRead:   3,
			AsOfSeq:    seq(7),
		}
		respWire, _ := roundTripJSON(t, resp)
		if respSeq, respPresent := respWire.AsOfSequence(); !respPresent || respSeq != 7 {
			t.Fatalf("schema response must echo bound cut: %+v", respWire)
		}
	})

	t.Run("CoverageOutcome", func(t *testing.T) {
		t.Parallel()
		baseSnapshot := domain.VerifiedSnapshot{
			SnapshotID:      "snapshot:outcome",
			ProcessDefID:    "process:leasing",
			ManifestVersion: 1,
			SemanticDigest:  "sha256:outcome",
			KnownAt:         time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC),
			VersionVector:   map[string]uint64{"/leases": 10, "/crm": 20},
			TimeMapping: map[string]domain.SnapshotSequence{
				"/leases": domain.NewSnapshotSequence(42),
				"/crm":    domain.NewSnapshotSequence(42),
			},
		}
		roundTripProof := func(proof domain.CoverageProof) domain.CoverageProof {
			t.Helper()
			snapshot := baseSnapshot.Clone()
			snapshot.Coverage = proof
			wire, _ := roundTripJSON(t, catalog.RegisterVerifiedSnapshotReq{Snapshot: snapshot})
			return wire.Snapshot.Coverage
		}
		completeProof := domain.CoverageProof{
			WindowClosed:        true,
			SourceWatermarks:    map[string]uint64{"crm": 42},
			RequiredWatermarks:  map[string]uint64{"crm": 42},
			PermissionsComplete: true,
			NotTruncated:        true,
		}
		openProof := completeProof
		openProof.WindowClosed = false
		openCoverage := roundTripProof(openProof).ToInputCoverage()
		if openCoverage.Complete || openCoverage.Outcome != domain.CoverageOutcomePendingObservation {
			t.Fatalf("open window must yield PENDING_OBSERVATION, got %+v", openCoverage)
		}
		lagging := completeProof
		lagging.SourceWatermarks = map[string]uint64{"crm": 41}
		laggingCoverage := roundTripProof(lagging).ToInputCoverage()
		if laggingCoverage.Complete || laggingCoverage.Outcome != domain.CoverageOutcomeInsufficientCoverage {
			t.Fatalf("closed lagging CRM 41/42 must yield INSUFFICIENT_COVERAGE, got %+v", laggingCoverage)
		}
		unpermitted := completeProof
		unpermitted.PermissionsComplete = false
		if got := roundTripProof(unpermitted).ToInputCoverage(); got.Complete || got.Outcome != domain.CoverageOutcomeInsufficientCoverage {
			t.Fatalf("closed proof lacking permissions must yield INSUFFICIENT_COVERAGE, got %+v", got)
		}
		truncated := completeProof
		truncated.NotTruncated = false
		if got := roundTripProof(truncated).ToInputCoverage(); got.Complete || got.Outcome != domain.CoverageOutcomeInsufficientCoverage {
			t.Fatalf("closed truncated proof must yield INSUFFICIENT_COVERAGE, got %+v", got)
		}
		completeCoverage := roundTripProof(completeProof).ToInputCoverage()
		if !completeCoverage.Complete || completeCoverage.Outcome != "" {
			t.Fatalf("closed authorized untruncated CRM 42/42 must remain complete, got %+v", completeCoverage)
		}
	})
}
