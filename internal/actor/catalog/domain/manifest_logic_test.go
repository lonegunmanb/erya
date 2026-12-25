package domain_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	catalogdomain "github.com/lonegunmanb/erya/internal/actor/catalog/domain"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/tools/specgen"
)

func manifestTestManifest(t *testing.T, processDefID string, version uint64, clause string) domain.SemanticManifest {
	t.Helper()
	manifest := domain.SemanticManifest{
		ProcessDefID: processDefID,
		Version:      version,
		TypeVersions: map[string]uint64{"type:Lease": 1},
		RuleVersions: map[string]uint64{"rule:eligible": 1},
		PredicateSignatures: map[string]domain.PredicateSignature{
			"role": {Predicate: "role", Arity: 3, Version: 1},
		},
		ExecutableDefinitions: []domain.ExecutableDefinition{{
			DefinitionID: "rule:eligible",
			Kind:         "rule",
			Predicate:    "eligible",
			Version:      1,
			Clause:       clause,
		}},
	}
	digest, err := manifest.ComputeSemanticDigest()
	if err != nil {
		t.Fatalf("ComputeSemanticDigest: %v", err)
	}
	manifest.SemanticDigest = digest
	if err := manifest.Validate(); err != nil {
		t.Fatalf("test manifest invalid: %v", err)
	}
	return manifest
}

func manifestTestSnapshot(t *testing.T, manifest domain.SemanticManifest, snapshotID string) domain.VerifiedSnapshot {
	t.Helper()
	snapshot := domain.VerifiedSnapshot{
		SnapshotID:      snapshotID,
		ProcessDefID:    manifest.ProcessDefID,
		ManifestVersion: manifest.Version,
		SemanticDigest:  manifest.SemanticDigest,
		CatalogEpoch:    9,
		KnownAt:         time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC),
		VersionVector:   map[string]uint64{"/research": 7, "/sales": 2},
		TimeMapping: map[string]domain.SnapshotSequence{
			"/research": domain.NewSnapshotSequence(11),
			"/sales":    domain.NewSnapshotSequence(4),
		},
		Coverage: domain.CoverageProof{
			WindowClosed:        true,
			SourceWatermarks:    map[string]uint64{"crm": 42},
			RequiredWatermarks:  map[string]uint64{"crm": 42},
			PermissionsComplete: true,
			NotTruncated:        true,
		},
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("test snapshot invalid: %v", err)
	}
	return snapshot
}

func TestCatalogPersistsObjectKindAndImmutableManifest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fix := newCatalogFixture(t)
	fix.commitCommand(t, catalog.CatalogCommandReq{
		Kind:      catalog.CmdCreateSpace,
		Actor:     catalogAdmin(),
		SpacePath: "/research",
	})
	actor := fix.catalogActor()

	entityResp, err := actor.RegisterEntity(ctx, catalog.RegisterEntityReq{
		EntityID:       "process:leasing",
		OwnerSpacePath: "/research",
		Visibility:     domain.VisibilityInternal,
		ObjectKind:     domain.ObjectKindProcessDefinition,
	})
	if err != nil {
		t.Fatalf("RegisterEntity: %v", err)
	}
	if entityResp.Entity.ObjectKind != domain.ObjectKindProcessDefinition {
		t.Fatalf("registered ObjectKind = %q, want %q", entityResp.Entity.ObjectKind, domain.ObjectKindProcessDefinition)
	}

	manifest := manifestTestManifest(t, "leasing", 1, "eligible(X) :- role(X, tenant, _).")
	manifestResp, err := actor.RegisterManifest(ctx, catalog.RegisterManifestReq{Manifest: manifest})
	if err != nil {
		t.Fatalf("RegisterManifest: %v", err)
	}
	if manifestResp.Idempotent {
		t.Fatal("first manifest registration must not report idempotent")
	}
	if manifestResp.Manifest.SemanticDigest != manifest.SemanticDigest {
		t.Fatalf("registered digest = %q, want %q", manifestResp.Manifest.SemanticDigest, manifest.SemanticDigest)
	}

	fix.catalog.SimulateDeactivate("global")

	reloaded := fix.persistedEnvelope(t)
	meta, ok := reloaded.Domain.State.EntityRegistry["process:leasing"]
	if !ok {
		t.Fatal("entity missing after PersistedEnvelope restart")
	}
	if meta.ObjectKind != domain.ObjectKindProcessDefinition {
		t.Fatalf("persisted ObjectKind = %q, want %q", meta.ObjectKind, domain.ObjectKindProcessDefinition)
	}

	reactivated := fix.catalogActor()
	got, err := reactivated.GetManifest(ctx, catalog.GetManifestReq{ProcessDefID: "leasing", Version: 1})
	if err != nil {
		t.Fatalf("GetManifest after restart: %v", err)
	}
	if got.Manifest.SemanticDigest != manifest.SemanticDigest || got.Manifest.Version != 1 {
		t.Fatalf("reloaded manifest mismatch: %+v", got.Manifest)
	}

	latest, err := reactivated.GetManifest(ctx, catalog.GetManifestReq{ProcessDefID: "leasing"})
	if err != nil {
		t.Fatalf("GetManifest latest after restart: %v", err)
	}
	if latest.Manifest.Version != 1 || latest.Manifest.SemanticDigest != manifest.SemanticDigest {
		t.Fatalf("latest manifest mismatch: %+v", latest.Manifest)
	}

	snapshotResp, err := reactivated.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil {
		t.Fatalf("GetCatalogSnapshot after reactivation: %v", err)
	}
	if snapshotResp.Catalog.EntityRegistry["process:leasing"].ObjectKind != domain.ObjectKindProcessDefinition {
		t.Fatalf("reactivated actor lost ObjectKind: %+v", snapshotResp.Catalog.EntityRegistry["process:leasing"])
	}
}

func TestVerifiedSnapshotRegisterAndLookup(t *testing.T) {
	t.Parallel()
	logic := &catalogdomain.Logic{}
	manifest := manifestTestManifest(t, "leasing", 1, "eligible(X) :- role(X, tenant, _).")
	dom, _, err := logic.RegisterManifest(catalog.CatalogDomain{}, catalog.RegisterManifestReq{Manifest: manifest})
	if err != nil {
		t.Fatalf("RegisterManifest: %v", err)
	}
	snapshot := manifestTestSnapshot(t, manifest, "snapshot:1")

	dom, resp, err := logic.RegisterVerifiedSnapshot(dom, catalog.RegisterVerifiedSnapshotReq{Snapshot: snapshot})
	if err != nil {
		t.Fatalf("RegisterVerifiedSnapshot: %v", err)
	}
	if resp.Idempotent {
		t.Fatal("first snapshot registration must not report idempotent")
	}

	got, err := logic.GetVerifiedSnapshot(dom, catalog.GetVerifiedSnapshotReq{SnapshotID: "snapshot:1"})
	if err != nil {
		t.Fatalf("GetVerifiedSnapshot: %v", err)
	}
	if got.Snapshot.SnapshotID != "snapshot:1" || got.Snapshot.SemanticDigest != manifest.SemanticDigest {
		t.Fatalf("snapshot identity mismatch: %+v", got.Snapshot)
	}
	if got.Snapshot.VersionVector["/research"] != 7 || got.Snapshot.VersionVector["/sales"] != 2 {
		t.Fatalf("version vector mismatch: %+v", got.Snapshot.VersionVector)
	}
	if got.Snapshot.TimeMapping["/research"] != domain.NewSnapshotSequence(11) ||
		got.Snapshot.TimeMapping["/sales"] != domain.NewSnapshotSequence(4) {
		t.Fatalf("time mapping mismatch: %+v", got.Snapshot.TimeMapping)
	}
	if !got.Snapshot.Coverage.Complete() {
		t.Fatalf("coverage proof mismatch: %+v", got.Snapshot.Coverage)
	}

	got.Snapshot.VersionVector["/research"] = 999
	got.Snapshot.TimeMapping["/research"] = domain.NewSnapshotSequence(999)
	again, err := logic.GetVerifiedSnapshot(dom, catalog.GetVerifiedSnapshotReq{SnapshotID: "snapshot:1"})
	if err != nil {
		t.Fatalf("GetVerifiedSnapshot second read: %v", err)
	}
	if again.Snapshot.VersionVector["/research"] != 7 || again.Snapshot.TimeMapping["/research"].Sequence != 11 {
		t.Fatal("GetVerifiedSnapshot leaked mutable map references")
	}
}

func TestDuplicateManifestVersionOverwriteRejected(t *testing.T) {
	t.Parallel()
	logic := &catalogdomain.Logic{}
	manifest := manifestTestManifest(t, "leasing", 1, "eligible(X) :- role(X, tenant, _).")
	dom, _, err := logic.RegisterManifest(catalog.CatalogDomain{}, catalog.RegisterManifestReq{Manifest: manifest})
	if err != nil {
		t.Fatalf("RegisterManifest: %v", err)
	}

	tampered := manifestTestManifest(t, "leasing", 1, "eligible(X) :- role(X, owner, _).")
	if tampered.SemanticDigest == manifest.SemanticDigest {
		t.Fatal("tampered manifest digest must differ from original")
	}
	_, _, err = logic.RegisterManifest(dom, catalog.RegisterManifestReq{Manifest: tampered})
	if !errors.Is(err, domain.ErrSnapshotConflict) {
		t.Fatalf("overwrite error = %v, want ErrSnapshotConflict", err)
	}
	got, err := logic.GetManifest(dom, catalog.GetManifestReq{ProcessDefID: "leasing", Version: 1})
	if err != nil {
		t.Fatalf("GetManifest after rejected overwrite: %v", err)
	}
	if got.Manifest.SemanticDigest != manifest.SemanticDigest {
		t.Fatalf("stored manifest mutated after rejected overwrite: %q", got.Manifest.SemanticDigest)
	}

	replayed, replayResp, err := logic.RegisterManifest(dom, catalog.RegisterManifestReq{Manifest: manifest})
	if err != nil {
		t.Fatalf("idempotent manifest replay: %v", err)
	}
	if !replayResp.Idempotent {
		t.Fatal("identical digest replay must report idempotent")
	}
	if replayed.State.Generation != dom.State.Generation {
		t.Fatalf("idempotent replay changed generation: %d -> %d", dom.State.Generation, replayed.State.Generation)
	}
}

func TestMutateRegisteredObjectKindRejected(t *testing.T) {
	t.Parallel()
	logic := &catalogdomain.Logic{}
	dom, _, err := logic.RegisterEntity(catalog.CatalogDomain{}, catalog.RegisterEntityReq{
		EntityID:       "process:leasing",
		OwnerSpacePath: "/research",
		ObjectKind:     domain.ObjectKindProcessDefinition,
	})
	if err != nil {
		t.Fatalf("RegisterEntity: %v", err)
	}

	_, _, err = logic.RegisterEntity(dom, catalog.RegisterEntityReq{
		EntityID:       "process:leasing",
		OwnerSpacePath: "/research",
		ObjectKind:     domain.ObjectKindEvent,
	})
	if !errors.Is(err, catalogdomain.ErrObjectKindImmutable) || !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("object kind mutation error = %v, want ErrObjectKindImmutable wrapping ErrInvalidInput", err)
	}
	if dom.State.EntityRegistry["process:leasing"].ObjectKind != domain.ObjectKindProcessDefinition {
		t.Fatal("rejected object kind mutation altered registry")
	}

	replayed, resp, err := logic.RegisterEntity(dom, catalog.RegisterEntityReq{
		EntityID:       "process:leasing",
		OwnerSpacePath: "/research",
		ObjectKind:     domain.ObjectKindProcessDefinition,
	})
	if err != nil {
		t.Fatalf("idempotent entity replay: %v", err)
	}
	if resp.Entity.ObjectKind != domain.ObjectKindProcessDefinition || replayed.State.Generation != dom.State.Generation {
		t.Fatalf("idempotent entity replay changed state: %+v generation=%d", resp.Entity, replayed.State.Generation)
	}

	if _, _, err := logic.RegisterEntity(dom, catalog.RegisterEntityReq{
		EntityID:       "entity:bad",
		OwnerSpacePath: "/research",
		ObjectKind:     domain.ObjectKind("not_a_kind"),
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("invalid object kind error = %v, want ErrInvalidInput", err)
	}

	defaulted, defaultResp, err := logic.RegisterEntity(catalog.CatalogDomain{}, catalog.RegisterEntityReq{
		EntityID:       "entity:default",
		OwnerSpacePath: "/research",
	})
	if err != nil {
		t.Fatalf("RegisterEntity default kind: %v", err)
	}
	if defaultResp.Entity.ObjectKind != domain.ObjectKindEntity {
		t.Fatalf("empty ObjectKind normalized to %q, want %q", defaultResp.Entity.ObjectKind, domain.ObjectKindEntity)
	}
	if defaulted.State.EntityRegistry["entity:default"].Visibility != domain.VisibilityInternal {
		t.Fatalf("default visibility = %q, want internal", defaulted.State.EntityRegistry["entity:default"].Visibility)
	}
}

func TestCatalogManifest_Adversarial(t *testing.T) {
	t.Parallel()
	logic := &catalogdomain.Logic{}
	base := manifestTestManifest(t, "leasing", 1, "eligible(X) :- role(X, tenant, _).")

	t.Run("tla_and_generated_contracts_zero_regression", func(t *testing.T) {
		ir, err := specgen.LoadAndValidate("../../../../contracts/actors/catalog/space_catalog_spec.go")
		if err != nil {
			t.Fatalf("LoadAndValidate: %v", err)
		}
		goFiles, err := specgen.GenerateGo(ir, specgen.GoGenOptions{})
		if err != nil {
			t.Fatalf("GenerateGo: %v", err)
		}
		for name, want := range goFiles {
			got, err := os.ReadFile(filepath.Join("..", name))
			if err != nil {
				t.Fatalf("read generated %s: %v", name, err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("generated file %s drifted from untouched contract spec", name)
			}
		}
		tlaBytes, cfgBytes, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
		if err != nil {
			t.Fatalf("GenerateTLA: %v", err)
		}
		for name, want := range map[string][]byte{
			"SpaceCatalog.tla": tlaBytes,
			"SpaceCatalog.cfg": cfgBytes,
		} {
			got, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "verification", "tla", "generated", name))
			if err != nil {
				t.Fatalf("read generated %s: %v", name, err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("verification/tla/generated/%s drifted from untouched contract spec", name)
			}
		}
		lockRaw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "verification", "tla", "generated", "proofs.lock.json"))
		if err != nil {
			t.Fatalf("read proofs.lock.json: %v", err)
		}
		var lock struct {
			Version int `json:"version"`
			Proofs  map[string]struct {
				SHA256 string `json:"sha256"`
			} `json:"proofs"`
		}
		if err := json.Unmarshal(lockRaw, &lock); err != nil {
			t.Fatalf("parse proofs.lock.json: %v", err)
		}
		if lock.Version != 1 || lock.Proofs["SpaceCatalog"].SHA256 == "" {
			t.Fatalf("proofs.lock.json missing SpaceCatalog verification record: %+v", lock)
		}
	})

	t.Run("persisted_envelope_single_key_atomic_round_trip", func(t *testing.T) {
		ctx := context.Background()
		fix := newCatalogFixture(t)
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:      catalog.CmdCreateSpace,
			Actor:     catalogAdmin(),
			SpacePath: "/research",
		})
		actor := fix.catalogActor()
		if _, err := actor.RegisterEntity(ctx, catalog.RegisterEntityReq{
			EntityID:       "process:leasing",
			OwnerSpacePath: "/research",
			ObjectKind:     domain.ObjectKindProcessDefinition,
		}); err != nil {
			t.Fatalf("RegisterEntity: %v", err)
		}
		if _, err := actor.RegisterManifest(ctx, catalog.RegisterManifestReq{Manifest: base}); err != nil {
			t.Fatalf("RegisterManifest: %v", err)
		}
		snapshot := manifestTestSnapshot(t, base, "snapshot:base")
		if _, err := actor.RegisterVerifiedSnapshot(ctx, catalog.RegisterVerifiedSnapshotReq{Snapshot: snapshot}); err != nil {
			t.Fatalf("RegisterVerifiedSnapshot: %v", err)
		}

		stored := fix.persistedEnvelope(t)
		beforeRaw, err := json.Marshal(stored.Domain)
		if err != nil {
			t.Fatalf("marshal domain before persist: %v", err)
		}
		beforeFingerprint := stored.Domain.State.PersistFingerprint()
		envelopeRaw, err := json.Marshal(stored)
		if err != nil {
			t.Fatalf("marshal envelope: %v", err)
		}
		var decoded actorrt.PersistedEnvelope[catalog.CatalogCtrl, catalog.CatalogDomain]
		if err := json.Unmarshal(envelopeRaw, &decoded); err != nil {
			t.Fatalf("unmarshal envelope round-trip: %v", err)
		}
		decodedRaw, err := json.Marshal(decoded)
		if err != nil {
			t.Fatalf("marshal decoded envelope: %v", err)
		}
		if !bytes.Equal(envelopeRaw, decodedRaw) {
			t.Fatalf("PersistedEnvelope codec round-trip drift:\nbefore=%s\nafter=%s", envelopeRaw, decodedRaw)
		}

		fix.catalog.SimulateDeactivate("global")
		reloaded := fix.persistedEnvelope(t)
		afterRaw, err := json.Marshal(reloaded.Domain)
		if err != nil {
			t.Fatalf("marshal domain after persist: %v", err)
		}
		if !bytes.Equal(beforeRaw, afterRaw) {
			t.Fatalf("PersistedEnvelope round-trip drift:\nbefore=%s\nafter=%s", beforeRaw, afterRaw)
		}
		if reloaded.Domain.State.PersistFingerprint() != beforeFingerprint {
			t.Fatalf("PersistedEnvelope fingerprint drift: %d -> %d",
				beforeFingerprint, reloaded.Domain.State.PersistFingerprint())
		}
		if len(reloaded.Domain.Manifests) != 1 || len(reloaded.Domain.VerifiedSnapshots) != 1 {
			t.Fatalf("reloaded manifest/snapshot counts = %d/%d, want 1/1",
				len(reloaded.Domain.Manifests), len(reloaded.Domain.VerifiedSnapshots))
		}
		if _, ok := reloaded.Domain.VerifiedSnapshots["snapshot:base"]; !ok {
			t.Fatal("reloaded envelope lost verified snapshot")
		}
	})

	t.Run("identity_and_version_partitioning", func(t *testing.T) {
		dom := catalog.CatalogDomain{}
		v1 := manifestTestManifest(t, "process:leasing", 1, "eligible(X) :- role(X, tenant, _).")
		v2 := manifestTestManifest(t, "process:leasing", 2, "eligible(X) :- role(X, owner, _).")
		atV1 := manifestTestManifest(t, "process:leasing@1", 2, "eligible(X) :- role(X, tenant, _).")

		for _, manifest := range []domain.SemanticManifest{v1, v2, atV1} {
			var err error
			dom, _, err = logic.RegisterManifest(dom, catalog.RegisterManifestReq{Manifest: manifest})
			if err != nil {
				t.Fatalf("RegisterManifest(%s@%d): %v", manifest.ProcessDefID, manifest.Version, err)
			}
		}
		if len(dom.Manifests) != 3 {
			t.Fatalf("manifest count = %d, want 3 distinct keys", len(dom.Manifests))
		}
		gotLatest, err := logic.GetManifest(dom, catalog.GetManifestReq{ProcessDefID: "process:leasing"})
		if err != nil {
			t.Fatalf("GetManifest latest: %v", err)
		}
		if gotLatest.Manifest.Version != 2 || gotLatest.Manifest.SemanticDigest != v2.SemanticDigest {
			t.Fatalf("latest version mismatch: %+v", gotLatest.Manifest)
		}
		gotExact, err := logic.GetManifest(dom, catalog.GetManifestReq{ProcessDefID: "process:leasing", Version: 1})
		if err != nil {
			t.Fatalf("GetManifest exact v1: %v", err)
		}
		if gotExact.Manifest.SemanticDigest != v1.SemanticDigest {
			t.Fatalf("exact v1 digest mismatch: %q vs %q", gotExact.Manifest.SemanticDigest, v1.SemanticDigest)
		}
		gotAt, err := logic.GetManifest(dom, catalog.GetManifestReq{ProcessDefID: "process:leasing@1", Version: 2})
		if err != nil {
			t.Fatalf("GetManifest @-bearing ID: %v", err)
		}
		if gotAt.Manifest.SemanticDigest != atV1.SemanticDigest {
			t.Fatalf("@-bearing process def ID collided: %q vs %q", gotAt.Manifest.SemanticDigest, atV1.SemanticDigest)
		}
		if _, err := logic.GetManifest(dom, catalog.GetManifestReq{ProcessDefID: "process:leasing", Version: 3}); !errors.Is(err, catalogdomain.ErrManifestNotFound) {
			t.Fatalf("missing version error = %v, want ErrManifestNotFound", err)
		}
		if _, err := logic.GetManifest(dom, catalog.GetManifestReq{ProcessDefID: "process:missing"}); !errors.Is(err, catalogdomain.ErrManifestNotFound) {
			t.Fatalf("missing process error = %v, want ErrManifestNotFound", err)
		}
		if _, err := logic.GetManifest(dom, catalog.GetManifestReq{ProcessDefID: "  ", Version: 1}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("blank process error = %v, want ErrInvalidInput", err)
		}
	})

	t.Run("fail_closed_invalid_manifest", func(t *testing.T) {
		dom := catalog.CatalogDomain{}
		cases := []struct {
			name     string
			manifest domain.SemanticManifest
			want     error
		}{
			{
				name:     "empty manifest",
				manifest: domain.SemanticManifest{},
				want:     domain.ErrInvalidInput,
			},
			{
				name: "digest mismatch",
				manifest: func() domain.SemanticManifest {
					m := base.Clone()
					m.SemanticDigest = "sha256:tampered"
					return m
				}(),
				want: domain.ErrInvalidInput,
			},
			{
				name: "missing pinned rule dependency",
				manifest: func() domain.SemanticManifest {
					m := manifestTestManifest(t, "leasing", 1, "eligible(X) :- role(X, tenant, _).")
					m.RuleVersions["rule:missing"] = 1
					digest, err := m.ComputeSemanticDigest()
					if err != nil {
						t.Fatalf("ComputeSemanticDigest: %v", err)
					}
					m.SemanticDigest = digest
					return m
				}(),
				want: domain.ErrMissingDependency,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				next, resp, err := logic.RegisterManifest(dom, catalog.RegisterManifestReq{Manifest: tc.manifest})
				if !errors.Is(err, tc.want) {
					t.Fatalf("error = %v, want %v", err, tc.want)
				}
				if resp != nil {
					t.Fatalf("rejected manifest returned response: %+v", resp)
				}
				if len(next.Manifests) != 0 {
					t.Fatalf("rejected manifest mutated domain: %+v", next.Manifests)
				}
			})
		}
	})

	t.Run("manifest_idempotent_replay_and_conflict", func(t *testing.T) {
		dom, _, err := logic.RegisterManifest(catalog.CatalogDomain{}, catalog.RegisterManifestReq{Manifest: base})
		if err != nil {
			t.Fatalf("RegisterManifest: %v", err)
		}
		before, err := json.Marshal(dom)
		if err != nil {
			t.Fatalf("marshal domain: %v", err)
		}
		replayed, resp, err := logic.RegisterManifest(dom, catalog.RegisterManifestReq{Manifest: base.Clone()})
		if err != nil {
			t.Fatalf("idempotent replay: %v", err)
		}
		if !resp.Idempotent {
			t.Fatal("idempotent replay response missing Idempotent flag")
		}
		after, err := json.Marshal(replayed)
		if err != nil {
			t.Fatalf("marshal replayed domain: %v", err)
		}
		if !bytes.Equal(before, after) {
			t.Fatalf("idempotent replay mutated domain:\nbefore=%s\nafter=%s", before, after)
		}
		// A byte-for-byte digest mismatch on the same version must fail closed.
		mutated := base.Clone()
		mutated.TypeVersions["type:Lease"] = 2
		digest, err := mutated.ComputeSemanticDigest()
		if err != nil {
			t.Fatalf("ComputeSemanticDigest: %v", err)
		}
		mutated.SemanticDigest = digest
		if _, _, err := logic.RegisterManifest(dom, catalog.RegisterManifestReq{Manifest: mutated}); !errors.Is(err, domain.ErrSnapshotConflict) {
			t.Fatalf("digest conflict error = %v, want ErrSnapshotConflict", err)
		}
	})

	t.Run("snapshot_requires_registered_matching_manifest", func(t *testing.T) {
		empty := catalog.CatalogDomain{}
		snapshot := manifestTestSnapshot(t, base, "snapshot:orphan")
		if _, _, err := logic.RegisterVerifiedSnapshot(empty, catalog.RegisterVerifiedSnapshotReq{Snapshot: snapshot}); !errors.Is(err, domain.ErrMissingDependency) {
			t.Fatalf("orphan snapshot error = %v, want ErrMissingDependency", err)
		}

		dom, _, err := logic.RegisterManifest(catalog.CatalogDomain{}, catalog.RegisterManifestReq{Manifest: base})
		if err != nil {
			t.Fatalf("RegisterManifest: %v", err)
		}
		other := manifestTestManifest(t, "leasing", 1, "eligible(X) :- role(X, owner, _).")
		mismatched := manifestTestSnapshot(t, base, "snapshot:mismatch")
		mismatched.SemanticDigest = other.SemanticDigest
		if _, _, err := logic.RegisterVerifiedSnapshot(dom, catalog.RegisterVerifiedSnapshotReq{Snapshot: mismatched}); !errors.Is(err, domain.ErrSnapshotConflict) {
			t.Fatalf("digest mismatch error = %v, want ErrSnapshotConflict", err)
		}

		unresolved := manifestTestSnapshot(t, base, "snapshot:unresolved")
		unresolved.TimeMapping["/research"] = domain.SnapshotSequence{}
		if _, _, err := logic.RegisterVerifiedSnapshot(dom, catalog.RegisterVerifiedSnapshotReq{Snapshot: unresolved}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("unresolved time mapping error = %v, want ErrInvalidInput", err)
		}
		unmapped := manifestTestSnapshot(t, base, "snapshot:unmapped")
		delete(unmapped.TimeMapping, "/sales")
		if _, _, err := logic.RegisterVerifiedSnapshot(dom, catalog.RegisterVerifiedSnapshotReq{Snapshot: unmapped}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("missing time mapping error = %v, want ErrInvalidInput", err)
		}
		if _, _, err := logic.RegisterVerifiedSnapshot(dom, catalog.RegisterVerifiedSnapshotReq{Snapshot: domain.VerifiedSnapshot{}}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("empty snapshot error = %v, want ErrInvalidInput", err)
		}
	})

	t.Run("snapshot_idempotent_replay_and_conflict", func(t *testing.T) {
		dom, _, err := logic.RegisterManifest(catalog.CatalogDomain{}, catalog.RegisterManifestReq{Manifest: base})
		if err != nil {
			t.Fatalf("RegisterManifest: %v", err)
		}
		snapshot := manifestTestSnapshot(t, base, "snapshot:replay")
		dom, _, err = logic.RegisterVerifiedSnapshot(dom, catalog.RegisterVerifiedSnapshotReq{Snapshot: snapshot})
		if err != nil {
			t.Fatalf("RegisterVerifiedSnapshot: %v", err)
		}
		before, err := json.Marshal(dom)
		if err != nil {
			t.Fatalf("marshal domain: %v", err)
		}
		replayed, resp, err := logic.RegisterVerifiedSnapshot(dom, catalog.RegisterVerifiedSnapshotReq{Snapshot: snapshot.Clone()})
		if err != nil {
			t.Fatalf("idempotent snapshot replay: %v", err)
		}
		if !resp.Idempotent {
			t.Fatal("idempotent snapshot replay missing Idempotent flag")
		}
		after, err := json.Marshal(replayed)
		if err != nil {
			t.Fatalf("marshal replayed domain: %v", err)
		}
		if !bytes.Equal(before, after) {
			t.Fatalf("idempotent snapshot replay mutated domain:\nbefore=%s\nafter=%s", before, after)
		}
		conflicting := snapshot.Clone()
		conflicting.VersionVector["/research"] = 8
		if _, _, err := logic.RegisterVerifiedSnapshot(dom, catalog.RegisterVerifiedSnapshotReq{Snapshot: conflicting}); !errors.Is(err, domain.ErrSnapshotConflict) {
			t.Fatalf("conflicting snapshot error = %v, want ErrSnapshotConflict", err)
		}
		if _, err := logic.GetVerifiedSnapshot(dom, catalog.GetVerifiedSnapshotReq{SnapshotID: "snapshot:missing"}); !errors.Is(err, catalogdomain.ErrSnapshotNotFound) {
			t.Fatalf("missing snapshot error = %v, want ErrSnapshotNotFound", err)
		}
		if _, err := logic.GetVerifiedSnapshot(dom, catalog.GetVerifiedSnapshotReq{SnapshotID: "  "}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("blank snapshot ID error = %v, want ErrInvalidInput", err)
		}
	})

	t.Run("object_kind_immutability_and_validation", func(t *testing.T) {
		dom, _, err := logic.RegisterEntity(catalog.CatalogDomain{}, catalog.RegisterEntityReq{
			EntityID:       "type:Lease",
			OwnerSpacePath: "/research",
			Visibility:     domain.VisibilityPublic,
			ObjectKind:     domain.ObjectKindType,
		})
		if err != nil {
			t.Fatalf("RegisterEntity: %v", err)
		}
		for _, kind := range []domain.ObjectKind{
			domain.ObjectKindEntity,
			domain.ObjectKindEvent,
			domain.ObjectKindProcessDefinition,
			domain.ObjectKindProcessInstance,
		} {
			if _, _, err := logic.RegisterEntity(dom, catalog.RegisterEntityReq{
				EntityID:       "type:Lease",
				OwnerSpacePath: "/research",
				ObjectKind:     kind,
			}); !errors.Is(err, catalogdomain.ErrObjectKindImmutable) {
				t.Fatalf("changing type:Lease to %q error = %v, want ErrObjectKindImmutable", kind, err)
			}
		}
		if dom.State.EntityRegistry["type:Lease"].ObjectKind != domain.ObjectKindType {
			t.Fatal("rejected object kind mutations altered registry")
		}
		if _, _, err := logic.RegisterEntity(dom, catalog.RegisterEntityReq{
			EntityID:       "   ",
			OwnerSpacePath: "/research",
		}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("blank entity ID error = %v, want ErrInvalidInput", err)
		}
		if _, _, err := logic.RegisterEntity(dom, catalog.RegisterEntityReq{
			EntityID:       "entity:no-owner",
			OwnerSpacePath: "   ",
		}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("blank owner space error = %v, want ErrInvalidInput", err)
		}
		if _, _, err := logic.RegisterEntity(dom, catalog.RegisterEntityReq{
			EntityID:       "entity:bad-vis",
			OwnerSpacePath: "/research",
			Visibility:     domain.Visibility("secret"),
		}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("invalid visibility error = %v, want ErrInvalidInput", err)
		}
		if _, _, err := logic.RegisterEntity(dom, catalog.RegisterEntityReq{
			EntityID:       "entity:bad-path",
			OwnerSpacePath: "../escape",
		}); err == nil {
			t.Fatal("path traversal owner space must be rejected")
		}
	})

	t.Run("utf8_and_clone_isolation", func(t *testing.T) {
		utf8Manifest := manifestTestManifest(t, "process:租赁", 1, `eligible(X) :- role(X, "承租人", _).`)
		dom, resp, err := logic.RegisterManifest(catalog.CatalogDomain{}, catalog.RegisterManifestReq{Manifest: utf8Manifest})
		if err != nil {
			t.Fatalf("RegisterManifest UTF-8: %v", err)
		}
		resp.Manifest.ExecutableDefinitions[0].Clause = "tampered"
		resp.Manifest.TypeVersions["type:Lease"] = 99
		got, err := logic.GetManifest(dom, catalog.GetManifestReq{ProcessDefID: "process:租赁", Version: 1})
		if err != nil {
			t.Fatalf("GetManifest UTF-8: %v", err)
		}
		if got.Manifest.ExecutableDefinitions[0].Clause != `eligible(X) :- role(X, "承租人", _).` {
			t.Fatalf("stored manifest mutated through response clone: %q", got.Manifest.ExecutableDefinitions[0].Clause)
		}
		if got.Manifest.TypeVersions["type:Lease"] != 1 {
			t.Fatalf("stored manifest TypeVersions mutated through response clone: %+v", got.Manifest.TypeVersions)
		}
		raw, err := json.Marshal(dom)
		if err != nil {
			t.Fatalf("marshal UTF-8 domain: %v", err)
		}
		var restored catalog.CatalogDomain
		if err := json.Unmarshal(raw, &restored); err != nil {
			t.Fatalf("unmarshal UTF-8 domain: %v", err)
		}
		restoredGot, err := logic.GetManifest(restored, catalog.GetManifestReq{ProcessDefID: "process:租赁", Version: 1})
		if err != nil {
			t.Fatalf("GetManifest after UTF-8 JSON round-trip: %v", err)
		}
		if restoredGot.Manifest.SemanticDigest != utf8Manifest.SemanticDigest {
			t.Fatalf("UTF-8 digest changed across JSON round-trip: %q vs %q",
				restoredGot.Manifest.SemanticDigest, utf8Manifest.SemanticDigest)
		}
	})
}

func TestRegisterManifestExistingVersionDigestConflictPrecedence(t *testing.T) {
	makeManifest := func(version uint64) domain.SemanticManifest {
		t.Helper()
		m := domain.SemanticManifest{ProcessDefID: "leasing", Version: version}
		digest, err := m.ComputeSemanticDigest()
		if err != nil {
			t.Fatal(err)
		}
		m.SemanticDigest = digest
		return m
	}
	logic := &catalogdomain.Logic{}
	first := makeManifest(1)
	second := makeManifest(2)
	state, _, err := logic.RegisterManifest(catalog.CatalogDomain{}, catalog.RegisterManifestReq{Manifest: first})
	if err != nil {
		t.Fatalf("initial RegisterManifest: %v", err)
	}
	beforeRaw, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal state before retry: %v", err)
	}
	beforeGeneration := state.State.Generation

	retry := first
	retry.SemanticDigest = second.SemanticDigest
	if _, _, err := logic.RegisterManifest(state, catalog.RegisterManifestReq{Manifest: retry}); !errors.Is(err, domain.ErrSnapshotConflict) {
		t.Fatalf("existing-version mismatched digest: want ErrSnapshotConflict, got %v", err)
	}
	afterRaw, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal state after retry: %v", err)
	}
	if !bytes.Equal(beforeRaw, afterRaw) {
		t.Fatalf("conflicting retry mutated stored domain:\nbefore=%s\nafter=%s", beforeRaw, afterRaw)
	}
	if state.State.Generation != beforeGeneration {
		t.Fatalf("conflicting retry changed generation: %d -> %d", beforeGeneration, state.State.Generation)
	}

	replayed, resp, err := logic.RegisterManifest(state, catalog.RegisterManifestReq{Manifest: first})
	if err != nil {
		t.Fatalf("exact valid replay: %v", err)
	}
	if !resp.Idempotent {
		t.Fatalf("exact valid replay: want Idempotent=true, got %+v", resp)
	}
	if replayed.State.Generation != beforeGeneration {
		t.Fatalf("exact valid replay mutated generation: %d -> %d", beforeGeneration, replayed.State.Generation)
	}
	if resp.Manifest.SemanticDigest != first.SemanticDigest {
		t.Fatalf("exact valid replay digest = %q, want %q", resp.Manifest.SemanticDigest, first.SemanticDigest)
	}

	invalid := first
	invalid.SemanticDigest = "not-a-valid-digest"
	if _, _, err := logic.RegisterManifest(catalog.CatalogDomain{}, catalog.RegisterManifestReq{Manifest: invalid}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("invalid digest on initial registration: want ErrInvalidInput, got %v", err)
	}
}

func TestSpaceCatalogActor_RegistrationLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	for _, path := range []string{"/research", "/sales"} {
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:      catalog.CmdCreateSpace,
			Actor:     admin,
			SpacePath: path,
		})
	}

	actor := fix.catalogActor()
	entityReq := catalog.RegisterEntityReq{
		EntityID:       "process:leasing",
		OwnerSpacePath: "/research",
		Visibility:     domain.VisibilityInternal,
		ObjectKind:     domain.ObjectKindProcessDefinition,
	}
	entityResp, err := actor.RegisterEntity(ctx, entityReq)
	if err != nil {
		t.Fatalf("RegisterEntity: %v", err)
	}
	if entityResp.Entity.ObjectKind != domain.ObjectKindProcessDefinition {
		t.Fatalf("registered ObjectKind = %q, want %q",
			entityResp.Entity.ObjectKind, domain.ObjectKindProcessDefinition)
	}

	manifest := manifestTestManifest(t, "leasing", 1, "eligible(X) :- role(X, tenant, _).")
	manifestResp, err := actor.RegisterManifest(ctx, catalog.RegisterManifestReq{Manifest: manifest})
	if err != nil {
		t.Fatalf("RegisterManifest: %v", err)
	}
	if manifestResp.Idempotent {
		t.Fatal("first manifest registration must not report idempotent")
	}
	if manifestResp.Manifest.SemanticDigest != manifest.SemanticDigest {
		t.Fatalf("registered manifest digest = %q, want %q",
			manifestResp.Manifest.SemanticDigest, manifest.SemanticDigest)
	}

	snapshot := manifestTestSnapshot(t, manifest, "snapshot:leasing:1")
	snapshotResp, err := actor.RegisterVerifiedSnapshot(ctx, catalog.RegisterVerifiedSnapshotReq{Snapshot: snapshot})
	if err != nil {
		t.Fatalf("RegisterVerifiedSnapshot: %v", err)
	}
	if snapshotResp.Idempotent {
		t.Fatal("first snapshot registration must not report idempotent")
	}

	before := fix.persistedEnvelope(t)
	beforeGeneration := before.Domain.State.Generation
	beforeFingerprint := before.Domain.State.PersistFingerprint()
	beforeRaw, err := json.Marshal(before)
	if err != nil {
		t.Fatalf("marshal persisted envelope before restart: %v", err)
	}
	var decoded actorrt.PersistedEnvelope[catalog.CatalogCtrl, catalog.CatalogDomain]
	if err := json.Unmarshal(beforeRaw, &decoded); err != nil {
		t.Fatalf("unmarshal persisted envelope round-trip: %v", err)
	}
	decodedRaw, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("marshal decoded persisted envelope: %v", err)
	}
	if !bytes.Equal(beforeRaw, decodedRaw) {
		t.Fatalf("PersistedEnvelope round-trip mismatch:\nbefore=%s\nafter=%s", beforeRaw, decodedRaw)
	}

	fix.catalog.SimulateDeactivate("global")
	reactivated := fix.catalogActor()

	gotManifest, err := reactivated.GetManifest(ctx, catalog.GetManifestReq{ProcessDefID: "leasing", Version: 1})
	if err != nil {
		t.Fatalf("GetManifest after reactivation: %v", err)
	}
	if gotManifest.Manifest.Version != 1 || gotManifest.Manifest.SemanticDigest != manifest.SemanticDigest {
		t.Fatalf("reactivated manifest mismatch: %+v", gotManifest.Manifest)
	}
	latestManifest, err := reactivated.GetManifest(ctx, catalog.GetManifestReq{ProcessDefID: "leasing"})
	if err != nil {
		t.Fatalf("GetManifest latest after reactivation: %v", err)
	}
	if latestManifest.Manifest.Version != 1 || latestManifest.Manifest.SemanticDigest != manifest.SemanticDigest {
		t.Fatalf("reactivated latest manifest mismatch: %+v", latestManifest.Manifest)
	}

	gotSnapshot, err := reactivated.GetVerifiedSnapshot(ctx, catalog.GetVerifiedSnapshotReq{SnapshotID: "snapshot:leasing:1"})
	if err != nil {
		t.Fatalf("GetVerifiedSnapshot after reactivation: %v", err)
	}
	if gotSnapshot.Snapshot.SnapshotID != "snapshot:leasing:1" ||
		gotSnapshot.Snapshot.SemanticDigest != manifest.SemanticDigest {
		t.Fatalf("reactivated snapshot identity mismatch: %+v", gotSnapshot.Snapshot)
	}
	if gotSnapshot.Snapshot.VersionVector["/research"] != 7 || gotSnapshot.Snapshot.VersionVector["/sales"] != 2 {
		t.Fatalf("reactivated snapshot version vector mismatch: %+v", gotSnapshot.Snapshot.VersionVector)
	}
	if len(gotSnapshot.Snapshot.VersionVector) != 2 {
		t.Fatalf("reactivated snapshot vector = %+v, want /research and /sales", gotSnapshot.Snapshot.VersionVector)
	}
	if gotSnapshot.Snapshot.TimeMapping["/research"] != domain.NewSnapshotSequence(11) ||
		gotSnapshot.Snapshot.TimeMapping["/sales"] != domain.NewSnapshotSequence(4) {
		t.Fatalf("reactivated snapshot time mapping mismatch: %+v", gotSnapshot.Snapshot.TimeMapping)
	}
	if len(gotSnapshot.Snapshot.TimeMapping) != 2 {
		t.Fatalf("reactivated snapshot mapping = %+v, want /research and /sales", gotSnapshot.Snapshot.TimeMapping)
	}

	catalogSnapshot, err := reactivated.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil {
		t.Fatalf("GetCatalogSnapshot after reactivation: %v", err)
	}
	if meta, ok := catalogSnapshot.Catalog.EntityRegistry["process:leasing"]; !ok ||
		meta.ObjectKind != domain.ObjectKindProcessDefinition {
		t.Fatalf("reactivated actor entity kind mismatch: %+v (ok=%v)", meta, ok)
	}

	reloaded := fix.persistedEnvelope(t)
	if meta, ok := reloaded.Domain.State.EntityRegistry["process:leasing"]; !ok ||
		meta.ObjectKind != domain.ObjectKindProcessDefinition {
		t.Fatalf("persisted entity kind mismatch: %+v (ok=%v)", meta, ok)
	}
	reloadedRaw, err := json.Marshal(reloaded)
	if err != nil {
		t.Fatalf("marshal persisted envelope after restart: %v", err)
	}
	if !bytes.Equal(beforeRaw, reloadedRaw) {
		t.Fatalf("persisted envelope drifted across activation:\nbefore=%s\nafter=%s", beforeRaw, reloadedRaw)
	}
	if reloaded.Domain.State.PersistFingerprint() != beforeFingerprint {
		t.Fatalf("persisted fingerprint drifted across activation: %d -> %d",
			beforeFingerprint, reloaded.Domain.State.PersistFingerprint())
	}

	replayedEntity, err := reactivated.RegisterEntity(ctx, entityReq)
	if err != nil {
		t.Fatalf("idempotent RegisterEntity replay: %v", err)
	}
	if replayedEntity.Entity.ObjectKind != domain.ObjectKindProcessDefinition {
		t.Fatalf("idempotent entity replay changed ObjectKind: %+v", replayedEntity.Entity)
	}
	replayedManifest, err := reactivated.RegisterManifest(ctx, catalog.RegisterManifestReq{Manifest: manifest})
	if err != nil {
		t.Fatalf("idempotent RegisterManifest replay: %v", err)
	}
	if !replayedManifest.Idempotent || replayedManifest.Manifest.SemanticDigest != manifest.SemanticDigest {
		t.Fatalf("manifest replay not idempotent: %+v", replayedManifest)
	}
	replayedSnapshot, err := reactivated.RegisterVerifiedSnapshot(ctx,
		catalog.RegisterVerifiedSnapshotReq{Snapshot: snapshot})
	if err != nil {
		t.Fatalf("idempotent RegisterVerifiedSnapshot replay: %v", err)
	}
	if !replayedSnapshot.Idempotent || replayedSnapshot.Snapshot.SemanticDigest != manifest.SemanticDigest {
		t.Fatalf("snapshot replay not idempotent: %+v", replayedSnapshot)
	}
	afterReplay := fix.persistedEnvelope(t)
	if afterReplay.Domain.State.Generation != beforeGeneration {
		t.Fatalf("idempotent replay mutated generation: %d -> %d",
			beforeGeneration, afterReplay.Domain.State.Generation)
	}
	afterReplayRaw, err := json.Marshal(afterReplay)
	if err != nil {
		t.Fatalf("marshal persisted envelope after replay: %v", err)
	}
	if !bytes.Equal(reloadedRaw, afterReplayRaw) {
		t.Fatalf("idempotent replay mutated persisted envelope:\nbefore=%s\nafter=%s", reloadedRaw, afterReplayRaw)
	}
	if afterReplay.Domain.State.PersistFingerprint() != beforeFingerprint {
		t.Fatalf("idempotent replay mutated fingerprint: %d -> %d",
			beforeFingerprint, afterReplay.Domain.State.PersistFingerprint())
	}

	conflictingManifest := manifestTestManifest(t, "leasing", 1, "eligible(X) :- role(X, owner, _).")
	if _, err := reactivated.RegisterManifest(ctx,
		catalog.RegisterManifestReq{Manifest: conflictingManifest}); !errors.Is(err, domain.ErrSnapshotConflict) {
		t.Fatalf("conflicting manifest retry error = %v, want ErrSnapshotConflict", err)
	}
	conflictingSnapshot := snapshot.Clone()
	conflictingSnapshot.KnownAt = snapshot.KnownAt.Add(time.Hour)
	if _, err := reactivated.RegisterVerifiedSnapshot(ctx,
		catalog.RegisterVerifiedSnapshotReq{Snapshot: conflictingSnapshot}); !errors.Is(err, domain.ErrSnapshotConflict) {
		t.Fatalf("conflicting snapshot retry error = %v, want ErrSnapshotConflict", err)
	}
	conflictingEntity := entityReq
	conflictingEntity.ObjectKind = domain.ObjectKindType
	if _, err := reactivated.RegisterEntity(ctx, conflictingEntity); !errors.Is(err, catalogdomain.ErrObjectKindImmutable) {
		t.Fatalf("conflicting entity ObjectKind error = %v, want ErrObjectKindImmutable", err)
	}
	afterConflicts := fix.persistedEnvelope(t)
	afterConflictsRaw, err := json.Marshal(afterConflicts)
	if err != nil {
		t.Fatalf("marshal persisted envelope after conflicts: %v", err)
	}
	if !bytes.Equal(afterReplayRaw, afterConflictsRaw) {
		t.Fatalf("conflicting retries mutated persisted envelope:\nbefore=%s\nafter=%s", afterReplayRaw, afterConflictsRaw)
	}
}

func TestRegisterFirstEntitySurvivesBootstrap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fix := newCatalogFixture(t)
	actor := fix.catalogActor()
	initial, err := actor.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil {
		t.Fatalf("initial GetCatalogSnapshot: %v", err)
	}
	if _, ok := initial.Catalog.Spaces["/general"]; !ok {
		t.Fatal("expected built-in /general")
	}
	req := catalog.RegisterEntityReq{
		EntityID:       "process:leasing",
		OwnerSpacePath: "/general",
		ObjectKind:     domain.ObjectKindProcessDefinition,
	}
	if _, err := actor.RegisterEntity(ctx, req); err != nil {
		t.Fatalf("first RegisterEntity: %v", err)
	}
	if got := fix.persistedEnvelope(t).Domain.State.EntityRegistry[req.EntityID].ObjectKind; got != req.ObjectKind {
		t.Fatalf("first write persisted kind %q; want %q", got, req.ObjectKind)
	}
	immediate, err := actor.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil {
		t.Fatalf("immediate GetCatalogSnapshot: %v", err)
	}
	if got := immediate.Catalog.EntityRegistry[req.EntityID].ObjectKind; got != req.ObjectKind {
		t.Fatalf("immediate query returned kind %q; want %q", got, req.ObjectKind)
	}

	fix.commitCommand(t, catalog.CatalogCommandReq{
		Kind:      catalog.CmdCreateSpace,
		Actor:     catalogAdmin(),
		SpacePath: "/research",
	})
	fix.catalog.SimulateDeactivate("global")
	if got := fix.persistedEnvelope(t).Domain.State.EntityRegistry[req.EntityID].ObjectKind; got != req.ObjectKind {
		t.Fatalf("first normal command erased the committed entity kind: got %q; want %q", got, req.ObjectKind)
	}

	reactivated := fix.catalogActor()
	after, err := reactivated.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil {
		t.Fatalf("GetCatalogSnapshot after reactivation: %v", err)
	}
	if got := after.Catalog.EntityRegistry[req.EntityID].ObjectKind; got != req.ObjectKind {
		t.Fatalf("reactivated catalog kind = %q; want %q", got, req.ObjectKind)
	}
	if _, ok := after.Catalog.Spaces["/research"]; !ok {
		t.Fatal("reactivated catalog lost created /research space")
	}

	conflicting := req
	conflicting.ObjectKind = domain.ObjectKindType
	if _, err := reactivated.RegisterEntity(ctx, conflicting); !errors.Is(err, catalogdomain.ErrObjectKindImmutable) {
		t.Fatalf("conflicting retry after bootstrap: got %v; want ErrObjectKindImmutable", err)
	}
	if got := fix.persistedEnvelope(t).Domain.State.EntityRegistry[req.EntityID].ObjectKind; got != req.ObjectKind {
		t.Fatalf("conflicting retry changed persisted kind: got %q; want %q", got, req.ObjectKind)
	}
}

func TestRegisterEntityAfterFirstManifestCommits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fix := newCatalogFixture(t)
	actor := fix.catalogActor()
	manifest := manifestTestManifest(t, "leasing", 1, "eligible(X) :- role(X, tenant, _).")
	if _, err := actor.RegisterManifest(ctx, catalog.RegisterManifestReq{Manifest: manifest}); err != nil {
		t.Fatalf("register first manifest: %v", err)
	}
	before := fix.persistedEnvelope(t)
	if got := before.Domain.State.Generation; got != 1 {
		t.Fatalf("persisted generation after first manifest = %d; want 1", got)
	}
	if got := before.Domain.Manifests["leasing@1"].SemanticDigest; got != manifest.SemanticDigest {
		t.Fatalf("persisted manifest digest = %q; want %q", got, manifest.SemanticDigest)
	}

	req := catalog.RegisterEntityReq{
		EntityID:       "process:leasing",
		OwnerSpacePath: "/general",
		ObjectKind:     domain.ObjectKindProcessDefinition,
	}
	resp, err := actor.RegisterEntity(ctx, req)
	if err != nil || resp == nil || resp.Entity.ObjectKind != req.ObjectKind {
		t.Fatalf("register first entity: response=%+v error=%v", resp, err)
	}
	after := fix.persistedEnvelope(t)
	if got := after.Domain.State.Generation; got != before.Domain.State.Generation+1 {
		t.Fatalf("persisted generation after first entity = %d; want %d", got, before.Domain.State.Generation+1)
	}
	if got := after.Domain.State.EntityRegistry[req.EntityID].ObjectKind; got != req.ObjectKind {
		t.Fatalf("acknowledged entity not committed: persisted kind = %q; want %q", got, req.ObjectKind)
	}
	if got := after.Domain.Manifests["leasing@1"].SemanticDigest; got != manifest.SemanticDigest {
		t.Fatalf("bootstrap dropped or changed manifest digest: got %q; want %q", got, manifest.SemanticDigest)
	}

	immediate, err := actor.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil {
		t.Fatalf("immediate GetCatalogSnapshot: %v", err)
	}
	if got := immediate.Catalog.EntityRegistry[req.EntityID].ObjectKind; got != req.ObjectKind {
		t.Fatalf("immediate query returned kind %q; want %q", got, req.ObjectKind)
	}
	if _, ok := immediate.Catalog.Spaces["/general"]; !ok {
		t.Fatal("immediate query missing bootstrapped /general")
	}

	fix.catalog.SimulateDeactivate("global")
	persisted := fix.persistedEnvelope(t)
	if got := persisted.Domain.State.Generation; got != 2 {
		t.Fatalf("persisted generation after reactivation prep = %d; want 2", got)
	}
	if got := persisted.Domain.State.EntityRegistry[req.EntityID].ObjectKind; got != req.ObjectKind {
		t.Fatalf("reactivation prep persisted kind = %q; want %q", got, req.ObjectKind)
	}
	if got := persisted.Domain.Manifests["leasing@1"].SemanticDigest; got != manifest.SemanticDigest {
		t.Fatalf("reactivation prep persisted manifest digest = %q; want %q", got, manifest.SemanticDigest)
	}

	reactivated := fix.catalogActor()
	afterReactivation, err := reactivated.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil {
		t.Fatalf("GetCatalogSnapshot after reactivation: %v", err)
	}
	if got := afterReactivation.Catalog.EntityRegistry[req.EntityID].ObjectKind; got != req.ObjectKind {
		t.Fatalf("reactivated catalog kind = %q; want %q", got, req.ObjectKind)
	}
	gotManifest, err := reactivated.GetManifest(ctx, catalog.GetManifestReq{ProcessDefID: "leasing", Version: 1})
	if err != nil || gotManifest == nil {
		t.Fatalf("GetManifest after reactivation: resp=%+v error=%v", gotManifest, err)
	}
	if gotManifest.Manifest.SemanticDigest != manifest.SemanticDigest {
		t.Fatalf("reactivated manifest digest = %q; want %q", gotManifest.Manifest.SemanticDigest, manifest.SemanticDigest)
	}
}
