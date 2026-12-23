package domain_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/tlcrunner"
	"github.com/lonegunmanb/erya/tools/specgen"
	"github.com/lonegunmanb/erya/tools/tla2tools"
)

// The wire values keep this suite compilable before the generated constants
// and payload fields are added. Decoding exercises the real command envelope.
const (
	archiveSpaceCommand    catalog.CatalogCmdKind = "ARCHIVE_SPACE"
	archiveEntitiesCommand catalog.CatalogCmdKind = "ARCHIVE_ENTITIES"
	restoreArchivedCommand catalog.CatalogCmdKind = "RESTORE_ARCHIVED"
)

func archiveActorReq(t *testing.T, actor protocol.CallerPrincipal, kind catalog.CatalogCmdKind, path, payloadField string, payload any) catalog.CatalogCommandReq {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"kind": kind, "actor": actor, "space_path": path, payloadField: payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	var req catalog.CatalogCommandReq
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		t.Fatalf("decode %s command: %v", kind, err)
	}
	return req
}

func archiveActorSpaceReq(t *testing.T, caller protocol.CallerPrincipal, path, confirm string) catalog.CatalogCommandReq {
	t.Helper()
	return archiveActorReq(t, caller, archiveSpaceCommand, path, "archive_space_req", domain.ArchiveSpaceReq{
		SpacePath: path, ConfirmPath: confirm, Reason: "retired",
	})
}

func archiveActorEntitiesReq(t *testing.T, caller protocol.CallerPrincipal) catalog.CatalogCommandReq {
	t.Helper()
	return archiveActorReq(t, caller, archiveEntitiesCommand, "/tgt", "archive_entities_req", domain.ArchiveEntitiesReq{
		SpacePath: "/tgt", EntityIDs: []string{"entity:tgt"}, Reason: "retired",
	})
}

func restoreActorReq(t *testing.T, caller protocol.CallerPrincipal, path string, req domain.RestoreArchivedReq) catalog.CatalogCommandReq {
	t.Helper()
	return archiveActorReq(t, caller, restoreArchivedCommand, path, "restore_archived_req", req)
}

func TestCatalogActor_ArchiveAndRestore_TLAVerified(t *testing.T) {
	t.Parallel()
	skipCatalogArchivePending(t)
	t.Run("commits_survive_reactivation_and_link_stays_revoked", testCatalogArchiveRoundTrip)
	t.Run("peer_link_archive_restore_transitions_have_current_proof", testArchivePeerLinkProof)
}

func testCatalogArchiveRoundTrip(t *testing.T) {
	t.Parallel()
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	for _, path := range []string{"/src", "/src/child", "/tgt", "/alt", "/landing"} {
		v2RequireAccepted(t, fix, catalog.CatalogCommandReq{Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: path})
	}
	seedArchiveActorSource(t, fix, "/src", "entity:src")
	seedArchiveActorSource(t, fix, "/src/child", "entity:child")
	seedArchiveActorSource(t, fix, "/alt", "entity:alt")
	v2SyncFootprint(t, fix, "/tgt", v2SeedSpaceState(t, "/tgt", map[string]string{"claim:tgt": "exists"}))
	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
		Kind: catalog.CmdUpdateEntitySettings, Actor: admin, SpacePath: "/tgt",
		EntitySettingsReq: &domain.UpdateEntitySettingsReq{EntityID: "entity:tgt", Visibility: domain.VisibilityPublic},
	})
	const cascadeLink = "link:cascade"
	const directLink = "link:direct"
	activateArchiveActorLink(t, fix, cascadeLink, "/src/child", "entity:child")
	activateArchiveActorLink(t, fix, directLink, "/alt", "entity:alt")
	before := v2Snapshot(t, fix)
	assertArchiveActorLinkStatus(t, before, cascadeLink, domain.PeerLinkActive)
	assertArchiveActorLinkStatus(t, before, directLink, domain.PeerLinkActive)

	cascade := commitArchiveActorCommand(t, fix, archiveActorSpaceReq(t, admin, "/src", "/src"))
	paths := []string{"/src", "/src/child"}
	if cascade.ArchiveBatchID == "" || !slices.Equal(cascade.AffectedSpacePaths, paths) ||
		!slices.Equal(cascade.AffectedEntityIDs, []string{"entity:child", "entity:src"}) || !slices.Equal(cascade.RevokedLinkIDs, []string{cascadeLink}) {
		t.Fatalf("cascade reply = %+v, want batch, both paths and entities, and link %q", cascade, cascadeLink)
	}
	assertArchiveActorScopes(t, cascade, []domain.ArchiveClaimScope{
		{ArchiveBatchID: cascade.ArchiveBatchID, SpacePath: "/src", EntityIDs: []string{"entity:src"}},
		{ArchiveBatchID: cascade.ArchiveBatchID, SpacePath: "/src/child", EntityIDs: []string{"entity:child"}},
	})
	archived := v2Snapshot(t, fix)
	for _, path := range paths {
		if node := archived.Spaces[path]; !node.Archived || node.ArchivedBy != admin.IdentityID || node.ArchiveBatchID != cascade.ArchiveBatchID {
			t.Fatalf("space %s after reactivation = %+v, want archived in batch %q", path, node, cascade.ArchiveBatchID)
		}
	}
	assertActorArchivedEntity(t, archived, "entity:src", true)
	assertActorArchivedEntity(t, archived, "entity:child", true)
	assertActorArchivedEntity(t, archived, "entity:tgt", false)
	assertArchiveActorLinkStatus(t, archived, cascadeLink, domain.PeerLinkRevoked)
	assertArchiveActorLinkStatus(t, archived, directLink, domain.PeerLinkActive)

	direct := commitArchiveActorCommand(t, fix, archiveActorEntitiesReq(t, admin))
	target := []string{"entity:tgt"}
	if direct.ArchiveBatchID == "" || !slices.Equal(direct.AffectedEntityIDs, target) || !slices.Equal(direct.RevokedLinkIDs, []string{directLink}) {
		t.Fatalf("direct archive reply = %+v, want batch, entity:tgt, and link %q", direct, directLink)
	}
	originalScope := []domain.ArchiveClaimScope{{ArchiveBatchID: direct.ArchiveBatchID, SpacePath: "/tgt", EntityIDs: target}}
	assertArchiveActorScopes(t, direct, originalScope)
	archived = v2Snapshot(t, fix)
	if archived.Spaces["/tgt"].Archived {
		t.Fatal("direct entity archive also archived its containing space")
	}
	if batch := assertActorArchivedEntity(t, archived, "entity:tgt", true); batch != direct.ArchiveBatchID {
		t.Fatalf("direct archive reply batch = %q, persisted entity batch = %q", direct.ArchiveBatchID, batch)
	}
	assertArchiveActorLinkStatus(t, archived, directLink, domain.PeerLinkRevoked)

	restore := commitArchiveActorCommand(t, fix, restoreActorReq(t, admin, "/tgt", domain.RestoreArchivedReq{
		Kind: domain.ArchiveKindEntity, ID: "entity:tgt", ToSpacePath: "/landing",
	}))
	if !slices.Equal(restore.AffectedEntityIDs, target) {
		t.Fatalf("restore reply = %+v, want entity:tgt", restore)
	}
	assertArchiveActorScopes(t, restore, originalScope)
	restored := v2Snapshot(t, fix)
	assertActorArchivedEntity(t, restored, "entity:tgt", false)
	assertActorArchivedEntity(t, restored, "entity:src", true)
	if got := restored.EntityRegistry["entity:tgt"].OwnerSpacePath; got != "/landing" {
		t.Errorf("restored entity owner = %q, want /landing", got)
	}
	assertArchiveActorLinkStatus(t, restored, cascadeLink, domain.PeerLinkRevoked)
	assertArchiveActorLinkStatus(t, restored, directLink, domain.PeerLinkRevoked)

	commitArchiveActorCommand(t, fix, restoreActorReq(t, admin, "/src", domain.RestoreArchivedReq{Kind: domain.ArchiveKindSpace, ID: "/src"}))
	restored = v2Snapshot(t, fix)
	if node, ok := restored.Spaces["/src"]; !ok || node.Archived {
		t.Errorf("source space after restore = %+v, present=%t", node, ok)
	}
	assertArchiveActorLinkStatus(t, restored, cascadeLink, domain.PeerLinkRevoked)
}

func seedArchiveActorSource(t *testing.T, fix *catalogFixture, path, entityID string) {
	t.Helper()
	state := v2SeedSpaceState(t, path, map[string]string{"claim:related": "related"})
	claim := state.Ledger.Claims["claim:related"]
	claim.ArgMentionIDs = []string{entityID}
	state.Ledger.Claims[claim.ID] = claim
	v2SyncFootprint(t, fix, path, state)
}

func activateArchiveActorLink(t *testing.T, fix *catalogFixture, linkID, path, entityID string) {
	t.Helper()
	admin := catalogAdmin()
	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
		Kind: catalog.CmdProposePeerLink, Actor: admin, SpacePath: path,
		ProposePeerLinkReq: &domain.ProposePeerLinkReq{
			LinkID: linkID, SourceSpacePath: path, SourceEntityID: entityID, TargetSpacePath: "/tgt", TargetEntityID: "entity:tgt",
			Predicate: "related", EvidenceOriginSpace: path, EvidenceClaimID: "claim:related",
		},
	})
	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
		Kind: catalog.CmdReviewPeerLink, Actor: admin, SpacePath: "/tgt",
		ReviewPeerLinkReq: &domain.ReviewPeerLinkReq{
			LinkID: linkID, Side: domain.PeerReviewTarget, ExpectedVersion: 1, Approve: true, Comment: "approved",
		},
	})
}

func assertArchiveActorLinkStatus(t *testing.T, snapshot domain.CatalogState, id string, want domain.PeerLinkStatus) {
	t.Helper()
	if link, ok := snapshot.PeerLinks[id]; !ok || link.Status != want {
		t.Fatalf("persisted link %q status = %s, present=%t, want %s", id, link.Status, ok, want)
	}
}

func assertArchiveActorScopes(t *testing.T, result domain.ArchiveMutationResult, want []domain.ArchiveClaimScope) {
	t.Helper()
	if !slices.EqualFunc(result.ClaimScopes, want, func(got, want domain.ArchiveClaimScope) bool {
		return got.ArchiveBatchID == want.ArchiveBatchID && got.SpacePath == want.SpacePath && slices.Equal(got.EntityIDs, want.EntityIDs)
	}) {
		t.Errorf("reply claim scopes = %+v, want %+v", result.ClaimScopes, want)
	}
}

func commitArchiveActorCommand(t *testing.T, fix *catalogFixture, req catalog.CatalogCommandReq) domain.ArchiveMutationResult {
	t.Helper()
	epoch := fix.persistedEnvelope(t).Control.Epoch
	batches := len(fix.inv.appendedSnapshot())
	resp := v2RequireAccepted(t, fix, req)
	if resp.ErrorCode != "" || resp.Event == nil || resp.Epoch != epoch+1 {
		t.Fatalf("response to %s = %+v, want event and committed epoch %d", req.Kind, resp, epoch+1)
	}
	if after := fix.inv.appendedSnapshot()[batches:]; len(after) != 1 || len(after[0].Events) != 1 {
		t.Fatalf("journal delivery for %s = %+v, want one batch with one event", req.Kind, after)
	}
	fix.catalog.SimulateDeactivate("global")
	if after := fix.persistedEnvelope(t).Control.Epoch; after != resp.Epoch {
		t.Fatalf("persisted epoch after %s = %d, want %d", req.Kind, after, resp.Epoch)
	}
	var wire struct {
		Result *domain.ArchiveMutationResult `json:"result"`
	}
	if err := json.Unmarshal([]byte(archiveActorJSON(t, resp)), &wire); err != nil {
		t.Fatalf("decode %s reply result: %v", req.Kind, err)
	}
	if wire.Result == nil {
		t.Fatalf("reply to %s omitted the archive mutation result", req.Kind)
	}
	return *wire.Result
}

func assertActorArchivedEntity(t *testing.T, cat domain.CatalogState, id string, want bool) string {
	t.Helper()
	meta, ok := cat.EntityRegistry[id]
	if !ok {
		t.Fatalf("snapshot lost stable entity %q", id)
	}
	var wire struct {
		Archived       bool   `json:"archived"`
		ArchiveBatchID string `json:"archive_batch_id"`
	}
	if err := json.Unmarshal([]byte(archiveActorJSON(t, meta)), &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Archived != want {
		t.Errorf("persisted entity %q archived=%t, want %t", id, wire.Archived, want)
	}
	return wire.ArchiveBatchID
}

func TestCatalogActor_ArchiveErrorCodes(t *testing.T) {
	t.Parallel()
	skipCatalogArchivePending(t)
	for _, tc := range []struct {
		name, code string
		prepare    func(*testing.T, *catalogFixture) catalog.CatalogCommandReq
	}{
		{"root", "INVALID_INPUT", func(t *testing.T, _ *catalogFixture) catalog.CatalogCommandReq {
			t.Helper()
			return archiveActorSpaceReq(t, catalogAdmin(), "/", "/")
		}},
		{"confirmation_mismatch", "INVALID_INPUT", func(t *testing.T, _ *catalogFixture) catalog.CatalogCommandReq {
			t.Helper()
			return archiveActorSpaceReq(t, catalogAdmin(), "/src", "/tgt")
		}},
		{"agent_archive_space", "GOVERNANCE_HUMAN_ONLY", func(t *testing.T, _ *catalogFixture) catalog.CatalogCommandReq {
			t.Helper()
			return archiveActorSpaceReq(t, catalogAgent("agent:archiver"), "/src", "/src")
		}},
		{"agent_archive_entity", "GOVERNANCE_HUMAN_ONLY", func(t *testing.T, fix *catalogFixture) catalog.CatalogCommandReq {
			t.Helper()
			v2SyncFootprint(t, fix, "/tgt", v2SeedSpaceState(t, "/tgt", map[string]string{"claim:tgt": "exists"}))
			return archiveActorEntitiesReq(t, catalogAgent("agent:archiver"))
		}},
		{"agent_restore", "GOVERNANCE_HUMAN_ONLY", func(t *testing.T, fix *catalogFixture) catalog.CatalogCommandReq {
			t.Helper()
			v2RequireAccepted(t, fix, archiveActorSpaceReq(t, catalogAdmin(), "/src", "/src"))
			return restoreActorReq(t, catalogAgent("agent:archiver"), "/src", domain.RestoreArchivedReq{Kind: domain.ArchiveKindSpace, ID: "/src"})
		}},
		{"occupied_original_path", "PATH_CONFLICT", func(t *testing.T, fix *catalogFixture) catalog.CatalogCommandReq {
			t.Helper()
			admin := catalogAdmin()
			v2RequireAccepted(t, fix, archiveActorSpaceReq(t, admin, "/src", "/src"))
			v2RequireAccepted(t, fix, catalog.CatalogCommandReq{Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: "/src"})
			return restoreActorReq(t, admin, "/src", domain.RestoreArchivedReq{Kind: domain.ArchiveKindSpace, ID: "/src"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fix := newCatalogFixture(t)
			for _, path := range []string{"/src", "/tgt"} {
				v2RequireAccepted(t, fix, catalog.CatalogCommandReq{Kind: catalog.CmdCreateSpace, Actor: catalogAdmin(), SpacePath: path})
			}
			v2RequireAccepted(t, fix, catalog.CatalogCommandReq{
				Kind: catalog.CmdSetAgentCeiling, Actor: catalogAdmin(), SpacePath: "/",
				Ceiling: &domain.AgentCeiling{AgentID: "agent:archiver", MaxPerm: domain.PermAll, AllowedPrefixes: []string{"/"}},
			})
			assertArchiveActorRejected(t, fix, tc.prepare(t, fix), tc.code)
		})
	}
}

func TestCatalogActor_ArchiveMissingPayloads(t *testing.T) {
	t.Parallel()
	skipCatalogArchivePending(t)
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	v2RequireAccepted(t, fix, catalog.CatalogCommandReq{Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: "/src"})
	for _, kind := range []catalog.CatalogCmdKind{archiveSpaceCommand, archiveEntitiesCommand, restoreArchivedCommand} {
		assertArchiveActorRejected(t, fix, catalog.CatalogCommandReq{Kind: kind, Actor: admin, SpacePath: "/src"}, "INVALID_INPUT")
	}
}

func assertArchiveActorRejected(t *testing.T, fix *catalogFixture, req catalog.CatalogCommandReq, code string) {
	t.Helper()
	before := fix.persistedEnvelope(t)
	snapshot := archiveActorJSON(t, before)
	batches := len(fix.inv.appendedSnapshot())
	resp := fix.runCommand(t, req)
	if resp == nil || resp.Accepted || resp.ErrorCode != code || resp.Event != nil || resp.Epoch != before.Control.Epoch {
		t.Fatalf("response to %s = %+v, want %s at unchanged epoch %d", req.Kind, resp, code, before.Control.Epoch)
	}
	if after := archiveActorJSON(t, fix.persistedEnvelope(t)); after != snapshot {
		t.Fatalf("rejected %s changed the persisted catalog or outbox", req.Kind)
	}
	if after := len(fix.inv.appendedSnapshot()); after != batches {
		t.Fatalf("rejected %s published a journal batch", req.Kind)
	}
}

func archiveActorJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

const noPeerLinkResurrection = "NoPeerLinkResurrection"

func testArchivePeerLinkProof(t *testing.T) {
	t.Parallel()
	ir, err := specgen.LoadAndValidate("../../../../contracts/actors/peerlink/peer_link_spec.go")
	if err != nil {
		t.Fatal(err)
	}
	model, cfg, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	modelText := string(model)
	_, afterNext, _ := strings.Cut(modelText, "\nNext ==\n")
	next, _, _ := strings.Cut(afterNext, "\n\n")
	for _, transition := range []string{"ArchiveRevoke_RPC", "RestoreEntity_RPC"} {
		if !strings.Contains(modelText, "\n"+transition+" ==\n") || !slices.Contains(strings.Split(next, "\n"), "    \\/ "+transition) {
			t.Errorf("generated PeerLink model does not execute %s in Next", transition)
		}
	}
	assertArchivePeerLinkProperty(t, modelText, string(cfg))
	raw, err := os.ReadFile("../../../../verification/tla/generated/proofs.lock.json")
	if err != nil {
		t.Fatal(err)
	}
	var lock tlcrunner.ProofLock
	if err := json.Unmarshal(raw, &lock); err != nil {
		t.Fatal(err)
	}
	proof := lock.Proofs["PeerLink"]
	want := tlcrunner.ComputeFingerprint(model, cfg, tla2tools.PinnedSHA256)
	if proof.SHA256 != want || proof.DistinctStates <= 0 || proof.VerifiedAtUTC == "" {
		t.Fatalf("PeerLink proof is missing or stale: entry=%+v, want fingerprint %s; run scripts/verify-tla.go", proof, want)
	}
	if !t.Failed() && os.Getenv("ERYA_TLC_RUNTIME") != "" {
		t.Run("TLC_rejects_restore_of_revoked_link", func(t *testing.T) {
			checkArchivePeerLinkCounterexample(t, modelText, cfg)
		})
	}
}

func assertArchivePeerLinkProperty(t *testing.T, model, cfg string) {
	t.Helper()
	if !strings.Contains(model, "\n"+noPeerLinkResurrection+" ==\n") {
		t.Errorf("generated PeerLink model must define %s", noPeerLinkResurrection)
	}
	lines := strings.Split(strings.ReplaceAll(cfg, "\r\n", "\n"), "\n")
	if !slices.Contains(lines, "INVARIANT "+noPeerLinkResurrection) && !slices.Contains(lines, "PROPERTY "+noPeerLinkResurrection) {
		t.Errorf("generated PeerLink TLC configuration must check %s", noPeerLinkResurrection)
	}
}

func checkArchivePeerLinkCounterexample(t *testing.T, model string, cfg []byte) {
	t.Helper()
	// Preserve every control field except status, including any history field
	// used in the property. The mutant still satisfies the existing ACTIVE invariants.
	_, varsText, _ := strings.Cut(model, "\nvars == <<")
	varsText, _, _ = strings.Cut(varsText, ">>")
	vars := strings.Split(varsText, ",")
	for i := range vars {
		vars[i] = strings.TrimSpace(vars[i])
	}
	if !slices.Contains(vars, "status") || len(vars) < 2 {
		t.Fatalf("cannot find PeerLink state variables in vars: %q", varsText)
	}
	vars = slices.DeleteFunc(vars, func(name string) bool { return name == "status" })
	mutant := strings.Replace(model, "\nRestoreEntity_RPC ==\n", "\nOriginalRestoreEntity_RPC ==\n", 1)
	mutant = strings.Replace(mutant, "\nNext ==\n", `
RestoreEntity_RPC ==
    \/ OriginalRestoreEntity_RPC
    \/ /\ status = "REVOKED"
       /\ status' = "ACTIVE"
       /\ version > 0
       /\ source_approved
       /\ UNCHANGED <<`+strings.Join(vars, ", ")+`>>

Next ==
`, 1)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "PeerLink.tla"), []byte(mutant), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "PeerLink.cfg"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := tlcrunner.Verify(ctx, tlcrunner.Options{
		SpecName: "PeerLink", SpecDir: dir,
		JarPath: tla2tools.ResolveJarPath("../../../../tools/tla/tla2tools.jar"),
	})
	if err == nil {
		t.Fatal("TLC accepted a restore that reactivated a revoked link")
	}
	report := err.Error()
	violatedProperty := strings.Contains(report, noPeerLinkResurrection+" is violated") ||
		strings.Contains(report, "Temporal properties were violated")
	revoked := strings.LastIndex(report, `status = "REVOKED"`)
	active := strings.LastIndex(report, `status = "ACTIVE"`)
	if !violatedProperty || revoked < 0 || active <= revoked {
		t.Fatalf("want a no-resurrection counterexample from REVOKED to ACTIVE: %v", err)
	}

}

// Remove this marker once the actor commands and PeerLink proof land.
func skipCatalogArchivePending(t *testing.T) {
	t.Helper()
	t.Skip("pending implementation in next worker")
}
