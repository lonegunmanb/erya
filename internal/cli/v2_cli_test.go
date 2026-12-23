package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const (
	v2Admin  = "user:admin"
	v2Jordan = "ent:jordan"
	v2Taylor = "ent:taylor"
	v2LinkID = "jordan-taylor"
)

type v2CLIEval struct {
	domain.UnionEvalResult
	CostMetrics *server.EvalCostMetrics `json:"cost_metrics"`
}

func v2CLIJSON(t *testing.T, body any) string {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func v2CLIFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "request.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func v2CLIRun(t *testing.T, env *cliTestEnv, identity, stdin string, args ...string) runResult {
	t.Helper()
	return runCLIOnEnv(t, env, stdin, append([]string{"--identity", identity}, args...)...)
}

func v2CLIOK(t *testing.T, env *cliTestEnv, identity, stdin string, args ...string) string {
	t.Helper()
	res := v2CLIRun(t, env, identity, stdin, args...)
	requireCLIExit(t, res, ExitOK)
	if res.stderr != "" {
		t.Fatalf("%v: unexpected stderr: %q", args, res.stderr)
	}
	return res.stdout
}

func v2CLIAdminHTTP(t *testing.T, env *cliTestEnv, method, path string, body any, status int) []byte {
	t.Helper()
	return mustRawHTTP(t, env, method, "/api/v1"+path, userHeaders(v2Admin), body, status)
}

func v2CLICatalog(t *testing.T, env *cliTestEnv) domain.CatalogState {
	t.Helper()
	raw := v2CLIAdminHTTP(t, env, http.MethodGet, "/catalog", nil, http.StatusOK)
	return decodeCLIJSON[catalogGetResponse](t, string(raw)).Catalog
}

func v2CLIEnv(t *testing.T, paths ...string) *cliTestEnv {
	t.Helper()
	cluster, err := actorhost.NewMemCluster(v2Admin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cluster.Close(); err != nil {
			t.Error(err)
		}
	})
	srv, err := server.NewServer(cluster.Invoker(), server.Options{EnableV2WriteGate: true})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := httptest.NewServer(srv.Handler())
	t.Cleanup(endpoint.Close)
	env := &cliTestEnv{cluster: cluster, httpServer: endpoint}
	for _, path := range paths {
		createSpace(t, env, userHeaders(v2Admin), path, false)
	}
	seedCLIOntology(t, env)
	return env
}

func v2CLIImportRoot(t *testing.T, env *cliTestEnv, path string) {
	t.Helper()
	v2CLIAdminHTTP(t, env, http.MethodPut, "/spaces/imports", map[string]any{
		"space_path": path, "imports": []domain.PackageImport{{SpacePath: "/", Mode: domain.ImportOntologyAndRules}},
	}, http.StatusOK)
}

func v2CLIFact(path, id, entity, surface string, caller protocol.CallerPrincipal) domain.WriteMutation {
	obs := "obs-" + id
	return domain.WriteMutation{
		Observations: []domain.Observation{cliObservation(obs, path, surface, caller)},
		Mentions:     []domain.ScopedMention{cliMention(entity, obs, "person", surface)},
		Claims:       []domain.Claim{cliClaim("claim-"+id, obs, "flagged", []string{entity}, domain.PolarityPositive, caller)},
	}
}

func v2CLISeedMutation(t *testing.T, env *cliTestEnv, path, summary string, mutation domain.WriteMutation) {
	t.Helper()
	body := map[string]any{"space_path": path, "summary": summary, "mutation": mutation}
	raw := v2CLIAdminHTTP(t, env, http.MethodPost, "/spaces/mutations", body, http.StatusOK)
	if resp := decodeCLIJSON[space.ApplyMutationResp](t, string(raw)); !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("fixture mutation %q did not commit: %s", summary, raw)
	}
	if err := env.cluster.WaitOutboxDrained(2 * time.Second); err != nil {
		t.Fatalf("drain fixture events after %q: %v", summary, err)
	}
}

func v2CLISeedPair(t *testing.T, env *cliTestEnv) {
	t.Helper()
	v2CLISeedMutation(t, env, "/d0", "Jordan evidence", v2CLIFact("/d0", "jordan", v2Jordan, "Jordan", cliAdminPrincipal))
	v2CLISeedMutation(t, env, "/d1", "Taylor evidence", v2CLIFact("/d1", "taylor", v2Taylor, "Taylor", cliAdminPrincipal))
}

func v2CLIPropose(t *testing.T, env *cliTestEnv, identity string) {
	t.Helper()
	v2CLIOK(t, env, identity, "", "link", "propose", "--id", v2LinkID,
		"--source-space", "/d0", "--source-entity", v2Jordan, "--target-space", "/d1", "--target-entity", v2Taylor,
		"--predicate", "flagged", "--evidence-space", "/d0", "--evidence-claim", "claim-jordan")
}

func v2CLIReview(t *testing.T, env *cliTestEnv, identity, version string) {
	t.Helper()
	v2CLIOK(t, env, identity, "", "link", "review", v2LinkID, "--side", "TARGET",
		"--expected-version", version, "--approve", "--comment", "verified evidence")
}

func v2CLICheckLink(t *testing.T, env *cliTestEnv, version uint64, status domain.PeerLinkStatus) domain.PeerLink {
	t.Helper()
	link := v2CLICatalog(t, env).PeerLinks[v2LinkID]
	if link.Version != version || link.Status != status {
		t.Fatalf("link = %+v, want version %d and status %s", link, version, status)
	}
	return link
}

func TestCLIV2_EvalRootsAndDirectory_HappyPath(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	env := v2CLIEnv(t, "/d0", "/d1")
	for _, path := range []string{"/d0", "/d1"} {
		v2CLIOK(t, env, v2Admin, "", "space", "visibility", path, "--package", "PUBLIC", "--default-object", "PUBLIC")
		v2CLIOK(t, env, v2Admin, "", "space", "imports", path, "--import", "/:ONTOLOGY_AND_RULES")
	}
	v2CLISeedPair(t, env)
	v2CLIPropose(t, env, v2Admin)
	v2CLIReview(t, env, v2Admin, "1")
	v2CLICheckLink(t, env, 1, domain.PeerLinkActive)
	for _, tc := range []struct {
		name  string
		mode  domain.ScopeMode
		hops  int
		flags []string
	}{
		{"roots_default_hops", domain.ScopeModeRoots, 3, []string{"--mode", "ROOTS", "--root", v2Jordan}},
		{"roots_zero_hops", domain.ScopeModeRoots, 0, []string{"--root", v2Jordan, "--max-hops", "0"}},
		{"directory_no_roots", domain.ScopeModeDirectory, 3, []string{"--mode", "DIRECTORY"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := v2CLIOK(t, env, v2Admin, "", append([]string{"eval", "--space", "/d0", "--json"}, tc.flags...)...)
			result := decodeCLIJSON[v2CLIEval](t, out)
			if result.Status != domain.EvalComplete || !result.Publishable || result.Snapshot == nil ||
				result.CostMetrics == nil || result.CostMetrics.RowsRead <= 0 || !result.Manifest.Complete ||
				result.Manifest.ViewerSpace != "/d0" || result.Manifest.ScopeMode != tc.mode || result.Manifest.ExpandHops != tc.hops {
				t.Fatalf("unexpected eval output: %s", out)
			}
			if tc.mode == domain.ScopeModeRoots && !slices.Equal(result.Manifest.RootEntityIDs, []string{v2Jordan}) {
				t.Fatalf("roots = %v, want %s", result.Manifest.RootEntityIDs, v2Jordan)
			}
		})
	}
}

func v2CLIModifiedLink(t *testing.T) *cliTestEnv {
	t.Helper()
	env := v2CLIEnv(t, "/d0", "/d1")
	for _, path := range []string{"/d0", "/d1"} {
		v2CLIImportRoot(t, env, path)
	}
	admin := userHeaders(v2Admin)
	grantPermission(t, env, admin, "/d0", "user:source", 7)
	grantPermission(t, env, admin, "/d1", "user:source", 1)
	grantPermission(t, env, admin, "/d1", "user:target", 7)
	grantPermission(t, env, admin, "/d0", "user:target", 1)
	v2CLISeedPair(t, env)
	v2CLIAdminHTTP(t, env, http.MethodPut, "/entities/"+v2Taylor+"/settings", map[string]any{
		"space_path": "/d1", "visibility": "PUBLIC",
	}, http.StatusOK)
	v2CLIPropose(t, env, "user:source")
	v2CLICheckLink(t, env, 1, domain.PeerLinkPendingTarget)
	v2CLIReview(t, env, "user:target", "1")
	mutation := v2CLIFact("/d0", "revised", v2Jordan, "Jordan", cliAdminPrincipal)
	mutation.Mentions = nil // The original observation already registered this mention.
	v2CLISeedMutation(t, env, "/d0", "updated evidence", mutation)
	v2CLIOK(t, env, "user:source", "", "link", "modify", v2LinkID,
		"--predicate", "flagged", "--evidence-space", "/d0", "--evidence-claim", "claim-revised")
	link := v2CLICheckLink(t, env, 2, domain.PeerLinkPendingTarget)
	if link.EvidenceClaimID != "claim-revised" {
		t.Fatalf("modified evidence = %q", link.EvidenceClaimID)
	}
	return env
}

func TestCLIV2_LinkModifyVersionPinnedAndRevoke(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	env := v2CLIModifiedLink(t)
	v2CLIReview(t, env, "user:target", "2")
	link := v2CLICheckLink(t, env, 2, domain.PeerLinkActive)
	if link.TargetReviewedBy != "user:target" || link.ReviewComment != "verified evidence" {
		t.Fatalf("approval attribution = %+v", link)
	}
	catalog := v2CLIOK(t, env, v2Admin, "", "catalog", "get", "--json=false")
	if !strings.Contains(catalog, v2LinkID) || !strings.Contains(catalog, string(domain.PeerLinkActive)) {
		t.Fatalf("catalog text omitted the active peer link: %q", catalog)
	}
	v2CLIOK(t, env, "user:source", "", "link", "revoke", v2LinkID, "--reason", "basis withdrawn")
	link = v2CLICheckLink(t, env, 2, domain.PeerLinkRevoked)
	if link.RevokedBySpace != "/d0" || link.RevokedByActor != "user:source" || link.RevokeReason != "basis withdrawn" {
		t.Fatalf("revocation attribution = %+v", link)
	}
}

func TestCLIV2_EntityMoveAndOpaquePreview(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	env := v2CLIEnv(t, "/d0", "/d1", "/vault", "/vault/child")
	for _, path := range []string{"/d0", "/d1"} {
		v2CLIImportRoot(t, env, path)
	}
	v2CLISeedPair(t, env)
	v2CLIAdminHTTP(t, env, http.MethodPut, "/entities/"+v2Taylor+"/settings", map[string]any{
		"space_path": "/d1", "auto_accept_links": true,
	}, http.StatusOK)
	v2CLIOK(t, env, v2Admin, "", "entity", "move", v2Taylor, "--from", "/d1", "--to", "/vault", "--visibility", "PUBLIC")
	if meta := v2CLICatalog(t, env).EntityRegistry[v2Taylor]; meta.OwnerSpacePath != "/vault" || !meta.AutoAcceptLinks {
		t.Fatalf("first move should preserve auto-accept: %+v", meta)
	}
	v2CLIOK(t, env, v2Admin, "", "entity", "move", v2Taylor, "--from", "/vault", "--to", "/vault/child", "--auto-accept-links=false")
	if meta := v2CLICatalog(t, env).EntityRegistry[v2Taylor]; meta.OwnerSpacePath != "/vault/child" || meta.AutoAcceptLinks || meta.Visibility != domain.VisibilityPublic {
		t.Fatalf("downward move should disable auto-accept and preserve visibility: %+v", meta)
	}
	v2CLIAdminHTTP(t, env, http.MethodPost, "/links", domain.ProposePeerLinkReq{
		LinkID: v2LinkID, SourceSpacePath: "/d0", SourceEntityID: v2Jordan, TargetSpacePath: "/vault/child", TargetEntityID: v2Taylor,
		Predicate: "flagged", EvidenceOriginSpace: "/d0", EvidenceClaimID: "claim-jordan",
	}, http.StatusCreated)
	v2CLICheckLink(t, env, 1, domain.PeerLinkPendingTarget)
	grantPermission(t, env, userHeaders(v2Admin), "/d0", "user:bob", 1)
	v2CLIAdminHTTP(t, env, http.MethodPut, "/spaces/vault-fence", map[string]any{"space_path": "/vault", "vault_fence": true}, http.StatusOK)
	base := v2CLIOK(t, env, "user:bob", "", "entity", "preview", v2Jordan, "--json=false")
	if strings.Contains(base, "[REDACTED]") {
		t.Fatalf("default preview included pending link: %q", base)
	}
	preview := v2CLIOK(t, env, "user:bob", "", "entity", "preview", v2Jordan, "--include-non-active-links", "--json=false")
	if !strings.Contains(preview, "[REDACTED]") || !strings.Contains(preview, v2Jordan) {
		t.Fatalf("preview missing root or opaque node: %q", preview)
	}
	v2CLINoText(t, base, "/vault", v2Taylor, "Taylor", "opaque:")
	v2CLINoText(t, preview, "/vault", v2Taylor, "Taylor", "opaque:")
}

func TestCLIV2_SpaceVisibilityAndImports(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	env := v2CLIEnv(t, "/d0")
	v2CLIOK(t, env, v2Admin, "", "space", "visibility", "/d0", "--package", "PUBLIC", "--default-object", "PRIVATE")
	node := v2CLICatalog(t, env).Spaces["/d0"]
	if node.PackageVisibility != domain.VisibilityPublic || node.DefaultObjectVisibility != domain.VisibilityPrivate {
		t.Fatalf("visibility did not persist: %+v", node)
	}
	v2CLIOK(t, env, v2Admin, "", "space", "imports", "/d0", "--import", "/:ONTOLOGY_RULES_AND_FACTS", "--alias", "/:flagged=root_flagged")
	v2CLIHasImport(t, env, domain.ImportOntologyRulesAndFacts, "root_flagged")
	catalog := v2CLIOK(t, env, v2Admin, "", "catalog", "get", "--json=false")
	if !strings.Contains(catalog, "PUBLIC") || !strings.Contains(catalog, "ONTOLOGY_RULES_AND_FACTS") {
		t.Fatalf("catalog text omitted package visibility or import mode: %q", catalog)
	}

	for _, tc := range []struct{ name, alias string }{{"file", "file_flagged"}, {"stdin", "stdin_flagged"}} {
		t.Run(tc.name, func(t *testing.T) {
			payload := v2CLIJSON(t, []domain.PackageImport{{SpacePath: "/", Mode: domain.ImportOntologyAndRules,
				PredicateAliases: map[string]string{"flagged": tc.alias}}})
			file := "-"
			if tc.name == "file" {
				file, payload = v2CLIFile(t, payload), ""
			}
			v2CLIOK(t, env, v2Admin, payload, "space", "imports", "/d0", "--file", file)
			v2CLIHasImport(t, env, domain.ImportOntologyAndRules, tc.alias)
		})
	}
	v2CLILocalUsage(t, "", "space", "imports", "/d0", "--clear", "--import", "/")
	v2CLIOK(t, env, v2Admin, "", "space", "imports", "/d0", "--clear")
	// The server rejects null for imports, so this also verifies explicit [] on the wire.
	if imports := v2CLICatalog(t, env).Spaces["/d0"].Imports; len(imports) != 0 {
		t.Fatalf("imports not cleared: %+v", imports)
	}
}

func v2CLIHasImport(t *testing.T, env *cliTestEnv, mode domain.ImportMode, alias string) {
	t.Helper()
	imports := v2CLICatalog(t, env).Spaces["/d0"].Imports
	if len(imports) != 1 || imports[0].SpacePath != "/" || imports[0].Mode != mode || imports[0].PredicateAliases["flagged"] != alias {
		t.Fatalf("imports = %+v, want root import mode %s and alias %s", imports, mode, alias)
	}
}

func TestCLIV2_EntitySettings(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	env := v2CLIEnv(t, "/d0")
	v2CLIImportRoot(t, env, "/d0")
	v2CLISeedMutation(t, env, "/d0", "Jordan evidence", v2CLIFact("/d0", "jordan", v2Jordan, "Jordan", cliAdminPrincipal))
	base := []string{"entity", "settings", v2Jordan, "--space", "/d0"}
	v2CLILocalUsage(t, "", base...)
	for _, tc := range []struct {
		flag, value string
		visibility  domain.Visibility
		autoAccept  bool
	}{
		{"--auto-accept-links=true", "", domain.VisibilityInternal, true},
		{"--visibility", "PRIVATE", domain.VisibilityPrivate, true},
		{"--auto-accept-links=false", "", domain.VisibilityPrivate, false},
	} {
		args := append(slices.Clone(base), tc.flag)
		if tc.value != "" {
			args = append(args, tc.value)
		}
		v2CLIOK(t, env, v2Admin, "", args...)
		meta := v2CLICatalog(t, env).EntityRegistry[v2Jordan]
		if meta.OwnerSpacePath != "/d0" || meta.Visibility != tc.visibility || meta.AutoAcceptLinks != tc.autoAccept {
			t.Fatalf("%v: unexpected entity settings: %+v", args, meta)
		}
	}
}

func v2CLIEvalEnv(t *testing.T) *cliTestEnv {
	t.Helper()
	env := v2CLIEnv(t, "/d0")
	v2CLIImportRoot(t, env, "/d0")
	v2CLISeedMutation(t, env, "/d0", "Jordan evidence", v2CLIFact("/d0", "jordan", v2Jordan, "Jordan", cliAdminPrincipal))
	return env
}

func TestCLIV2_EvalRevalidate(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	env := v2CLIEvalEnv(t)
	hops := 1
	request := domain.ScopeRequest{Mode: domain.ScopeModeRoots, ViewerSpacePath: "/d0", RootEntityIDs: []string{v2Jordan}, Budget: domain.EvalBudget{MaxHops: &hops}}
	raw := v2CLIAdminHTTP(t, env, http.MethodPost, "/eval", request, http.StatusOK)
	initial := decodeCLIJSON[v2CLIEval](t, string(raw))
	if initial.Status != domain.EvalComplete || initial.Snapshot == nil {
		t.Fatalf("fixture eval was not complete: %s", raw)
	}
	payload := v2CLIJSON(t, map[string]any{
		"current_request": request,
		"async_result": map[string]any{
			"prior_manifest":        initial.Manifest,
			"referenced_entity_ids": []string{v2Jordan},
			"snapshot":              initial.Snapshot,
		},
	})
	check := func(file, stdin string, verdict domain.RevalidationVerdict, valid bool) {
		t.Helper()
		out := v2CLIOK(t, env, v2Admin, stdin, "eval", "revalidate", "--file", file, "--json")
		response := decodeCLIJSON[struct {
			Verdict domain.RevalidationVerdict `json:"verdict"`
			Valid   *bool                      `json:"valid"`
		}](t, out)
		if response.Verdict != verdict || response.Valid == nil || *response.Valid != valid {
			t.Fatalf("revalidate = %s, want %s valid=%t", out, verdict, valid)
		}
	}
	check(v2CLIFile(t, payload), "", domain.VerdictValid, true)
	v2CLISeedMutation(t, env, "/d0", "new evidence", v2CLIFact("/d0", "another", "ent:another", "Another", cliAdminPrincipal))
	check("-", payload, domain.VerdictStaleMustReeval, false)
}

func TestCLIV2_SpaceRollbackBotDryRun(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	env := v2CLIEnv(t, "/d0")
	v2CLIImportRoot(t, env, "/d0")
	admin := userHeaders(v2Admin)
	setSpaceMode(t, env, admin, "/d0", "AUTOPILOT")
	// The agent needs read access to the ontology imported from root.
	setAgentCeiling(t, env, admin, cliBotPrincipal.IdentityID, 3, []string{"/"})
	payload := v2CLIJSON(t, v2CLIFact("/d0", "bot", v2Jordan, "Jordan", cliBotPrincipal))
	res := runCLIOnEnv(t, env, payload, "--principal-kind", "AGENT", "--identity", cliBotPrincipal.IdentityID,
		"--on-behalf-of", v2Admin, "--batch-id", cliBotPrincipal.BatchID,
		"space", "mutate", "/d0", "--summary", "bot evidence", "--file", "-", "--json")
	requireCLIExit(t, res, ExitOK)
	receipt := decodeCLIJSON[space.ApplyMutationResp](t, res.stdout).Result
	if receipt.Outcome != domain.OutcomeCommitted || receipt.Revision == nil {
		t.Fatalf("fixture did not commit: %s", res.stdout)
	}
	before := v2CLIRawState(t, env, "/d0")
	out := v2CLIOK(t, env, v2Admin, "", "space", "rollback-bot", "/d0", "--dry-run", "--json",
		"--agent", cliBotPrincipal.IdentityID, "--batch", cliBotPrincipal.BatchID, "--reason", "preview bot rollback")
	plan := decodeCLIJSON[space.RollbackBotResp](t, out)
	if !plan.Accepted || !slices.Equal(plan.Result.RolledBackRevIDs, []uint64{receipt.Revision.RevID}) || plan.Result.TombstoneCount == 0 {
		t.Fatalf("unexpected rollback plan: %s", out)
	}
	after := v2CLIRawState(t, env, "/d0")
	if len(after.Revisions) != len(before.Revisions) || len(after.Ledger.Tombstones) != len(before.Ledger.Tombstones) {
		t.Fatal("dry run changed revisions or tombstones")
	}
}

func v2CLIRawState(t *testing.T, env *cliTestEnv, path string) *domain.SpaceState {
	t.Helper()
	out := v2CLIOK(t, env, v2Admin, "", "space", "query", path, "--kind", "RAW_STATE", "--json")
	state := decodeCLIJSON[space.QuerySpaceResp](t, out).State
	if state == nil {
		t.Fatalf("missing raw state: %s", out)
	}
	return state
}

func TestCLIV2_SpaceQueryRevisionsAndActiveClaims(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	env := v2CLIEvalEnv(t)
	v2CLISeedMutation(t, env, "/d0", "second fact", v2CLIFact("/d0", "second", "ent:second", "Second", cliAdminPrincipal))
	v2CLISeedMutation(t, env, "/d0", "third fact", v2CLIFact("/d0", "third", "ent:third", "Third", cliAdminPrincipal))
	v2CLISeedMutation(t, env, "/d0", "retract third", domain.WriteMutation{Tombstones: []domain.Tombstone{{
		ID: "tomb-third", TargetKind: domain.TargetClaim, TargetID: "claim-third", Reason: "retracted", Author: cliAdminPrincipal,
	}}})
	for _, tc := range []struct {
		kind  string
		total int
	}{{"REVISIONS", 4}, {"ACTIVE_CLAIMS", 2}} {
		t.Run(tc.kind, func(t *testing.T) {
			for _, offset := range []string{"0", "1"} {
				out := v2CLIOK(t, env, v2Admin, "", "space", "query", "/d0", "--kind", tc.kind, "--offset", offset, "--limit", "1", "--json")
				page := decodeCLIJSON[space.QuerySpaceResp](t, out)
				if page.Total != tc.total || (offset == "0" && (!page.HasMore || page.NextOffset != 1)) {
					t.Fatalf("unexpected paging metadata: %s", out)
				}
				if tc.kind == "REVISIONS" {
					want := map[string]string{"0": "Jordan evidence", "1": "second fact"}[offset]
					if len(page.Revisions) != 1 || page.Revisions[0].Summary != want {
						t.Fatalf("revision page = %s, want %q", out, want)
					}
				} else {
					want := map[string]string{"0": "claim-jordan", "1": "claim-second"}[offset]
					if len(page.Claims) != 1 || page.Claims[0].ID != want || page.HasMore != (offset == "0") {
						t.Fatalf("active claims page = %s, want %q", out, want)
					}
				}
			}
		})
	}
}

func v2CLILocalUsage(t *testing.T, stdin string, args ...string) {
	t.Helper()
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		// An HTTP 400 also maps to ExitUsage; count requests to distinguish it.
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(endpoint.Close)
	res := runCLIOnServer(t, endpoint.URL, stdin, append([]string{"--identity", v2Admin}, args...)...)
	requireCLIExit(t, res, ExitUsage)
	if calls.Load() != 0 || res.stdout != "" || res.stderr == "" {
		t.Fatalf("%v: requests=%d, stdout=%q, stderr=%q", args, calls.Load(), res.stdout, res.stderr)
	}
}

func TestCLIV2_LegacySymlinkAndHoistRemoved_ReturnExitUsage(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	v2CLILocalUsage(t, "", "symlink", "rm", "retired-link")
	v2CLILocalUsage(t, ` {"entity_id":"ent:jordan"} `, "space", "hoist", "--child", "/d0", "--ancestor", "/", "--op-id", "retired-op", "--file", "-")
	for _, flag := range []string{"--via-symlink=retired-link", "--expected-epoch=1"} {
		v2CLILocalUsage(t, `{}`, "space", "mutate", "/d0", "--summary", "legacy invocation", "--file", "-", flag)
	}
}

func TestCLIV2_EvalEmptyRootsOrInvalidFlags_ReturnExitUsage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no_roots", []string{"eval", "--mode", "ROOTS", "--space", "/d0"}},
		{"no_viewer", []string{"eval", "--root", v2Jordan}},
		{"invalid_mode", []string{"eval", "--mode", "UNKNOWN", "--space", "/d0", "--root", v2Jordan}},
		{"negative_hops", []string{"eval", "--space", "/d0", "--root", v2Jordan, "--max-hops", "-1"}},
		{"zero_link_version", []string{"link", "review", v2LinkID, "--side", "TARGET", "--expected-version", "0", "--approve", "--comment", "a decision"}},
		{"conflicting_link_decisions", []string{"link", "review", v2LinkID, "--side", "TARGET", "--expected-version", "1", "--approve", "--reject", "--comment", "a decision"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Skip("pending implementation in next worker")
			v2CLILocalUsage(t, "", tc.args...)
		})
	}
}

func TestCLIV2_EvalBudgetExceeded_ReturnsExitIncompleteByDefault(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	env := v2CLIEvalEnv(t)
	second := v2CLIFact("/d0", "second", v2Jordan, "Jordan", cliAdminPrincipal)
	second.Mentions = nil
	v2CLISeedMutation(t, env, "/d0", "second Jordan fact", second)
	base := []string{"eval", "--space", "/d0", "--root", v2Jordan, "--max-facts", "1"}
	for _, tc := range []struct {
		name  string
		allow bool
		json  bool
		exit  int
	}{{"default", false, false, ExitIncomplete}, {"explicit_opt_in", true, true, ExitOK}} {
		t.Run(tc.name, func(t *testing.T) {
			args := slices.Clone(base)
			if tc.json {
				args = append(args, "--json")
			}
			if tc.allow {
				args = append(args, "--allow-incomplete")
			}
			res := v2CLIRun(t, env, v2Admin, "", args...)
			requireCLIExit(t, res, tc.exit)
			result := decodeCLIJSON[v2CLIEval](t, res.stdout)
			if result.Status != domain.EvalIncompleteBudgetExceeded || result.Publishable || result.Manifest.Complete || !result.Usage.Truncated || result.RetryHint == "" {
				t.Fatalf("expected non-publishable truncated JSON with retry hint: %s", res.stdout)
			}
			if !strings.Contains(res.stderr, result.RetryHint) {
				t.Fatalf("retry hint missing from stderr: %q", res.stderr)
			}
		})
	}
}

func TestCLIV2_PredicateConflictDetailsOnStderr(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	env := v2CLIEnv(t, "/d0", "/conflicts")
	const predicate = "flagged"
	terms := []domain.TermDef{
		cliTerm("person", domain.TermEntityKind, nil, false),
		cliTerm("event", domain.TermEntityKind, nil, false),
		cliTerm(predicate, domain.TermPredicate, []domain.RoleDef{
			{Name: "who", EntityKind: "person"}, {Name: "what", EntityKind: "event"},
		}, false),
	}
	for i := range terms {
		terms[i].OriginSpace, terms[i].Visibility = "/conflicts", domain.VisibilityPublic
	}
	v2CLISeedMutation(t, env, "/conflicts", "conflicting ontology", domain.WriteMutation{Terms: terms})
	res := v2CLIRun(t, env, v2Admin, "", "space", "imports", "/d0", "--import", "/", "--import", "/conflicts")
	v2CLIAPIError(t, res, ExitConflict, "PREDICATE_CONFLICT")
	if !strings.Contains(res.stderr, predicate) || !strings.Contains(res.stderr, "/conflicts") {
		t.Fatalf("predicate conflict details missing from stderr: %q", res.stderr)
	}
}

func v2CLIAPIError(t *testing.T, res runResult, exit int, code string) {
	t.Helper()
	requireCLIExit(t, res, exit)
	if apiCode(res.err) != code || !strings.Contains(res.stderr, code) || res.stdout != "" {
		t.Fatalf("want %s on stderr only: err=%v stdout=%q stderr=%q", code, res.err, res.stdout, res.stderr)
	}
}

func v2CLINoText(t *testing.T, output string, forbidden ...string) {
	t.Helper()
	for _, value := range forbidden {
		if strings.Contains(output, value) {
			t.Errorf("output leaked %q: %q", value, output)
		}
	}
}

func v2CLIWire(t *testing.T, wantPath, reply string, args ...string) (runResult, map[string]json.RawMessage) {
	t.Helper()
	type request struct {
		method, uri string
		body        map[string]json.RawMessage
		err         error
	}
	requests := make(chan request, 1)
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := request{method: r.Method, uri: r.RequestURI}
		req.err = json.NewDecoder(r.Body).Decode(&req.body)
		if calls.Add(1) == 1 {
			requests <- req
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(endpoint.Close)
	res := runCLIOnServer(t, endpoint.URL, "", append([]string{"--identity", v2Admin}, args...)...)
	requireCLIExit(t, res, ExitOK)
	if n := calls.Load(); n != 1 {
		t.Fatalf("got %d HTTP requests, want one", n)
	}
	req := <-requests
	if req.err != nil || req.method != http.MethodPost || req.uri != wantPath {
		t.Fatalf("request = %s %s, decode error %v; want POST %s", req.method, req.uri, req.err, wantPath)
	}
	return res, req.body
}

func TestCLIV2_EvalBudgetWireAndDelegatedOutput(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	const reply = `{"status":"DELEGATED_TO_NIB","publishable":false,"manifest":{},"cost_metrics":{},"delegation_task_id":"task-038"}`
	for _, tc := range []struct {
		name string
		hops []string
		want string
	}{
		{"omitted", nil, ""}, {"explicit_zero", []string{"--max-hops", "0"}, "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"eval", "--space", "/d0", "--root", v2Jordan, "--root", v2Taylor,
				"--max-entities", "11", "--max-facts", "22", "--max-rows", "33", "--case", "case-038", "--json"}
			res, req := v2CLIWire(t, "/api/v1/eval", reply, append(args, tc.hops...)...)
			scope := decodeCLIJSON[domain.ScopeRequest](t, v2CLIJSON(t, req))
			if scope.Mode != domain.ScopeModeRoots || scope.ViewerSpacePath != "/d0" || scope.CaseID != "case-038" ||
				!slices.Equal(scope.RootEntityIDs, []string{v2Jordan, v2Taylor}) || scope.Budget.MaxVisitedEntities != 11 ||
				scope.Budget.MaxFactsRead != 22 || scope.Budget.MaxRowsScanned != 33 {
				t.Fatalf("unexpected scope: %+v", scope)
			}
			budget := decodeCLIJSON[map[string]json.RawMessage](t, string(req["budget"]))
			if got := string(budget["max_hops"]); got != tc.want {
				t.Fatalf("max_hops = %q, want %q", got, tc.want)
			}
			result := decodeCLIJSON[v2CLIEval](t, res.stdout)
			if result.Status != domain.EvalDelegatedToNib || result.DelegationTaskID != "task-038" || result.Publishable || res.stderr != "" {
				t.Fatalf("unexpected delegation output: stdout=%q stderr=%q", res.stdout, res.stderr)
			}
		})
	}
}

func TestCLIV2_LinkRejectSendsExplicitFalse(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	_, req := v2CLIWire(t, "/api/v1/links/"+v2LinkID+"/review", `{"accepted":true}`,
		"link", "review", v2LinkID, "--side", "TARGET", "--expected-version", "2", "--reject", "--comment", "unsupported")
	for key, want := range map[string]string{"approve": "false", "expected_version": "2", "side": `"TARGET"`, "comment": `"unsupported"`} {
		if got := string(req[key]); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestCLIV2_Adversarial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"stale_version_link_review_returns_exit_conflict", v2CLIStaleVersion},
		{"bot_governance_refused_across_all_v2_cli", v2CLIBotGovernance},
		{"link_id_path_traversal_escaped", v2CLILinkIDSegment},
		{"vault_fence_eval_and_preview_zero_leak_cli", v2CLIVaultFence},
		{"non_owner_mutate_against_v2_server_queued_for_review", v2CLINonOwnerMutation},
	} {
		t.Run(tc.name, tc.run)
	}
}

func v2CLIStaleVersion(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	env := v2CLIModifiedLink(t)
	stale := v2CLIRun(t, env, "user:target", "", "link", "review", v2LinkID, "--side", "TARGET",
		"--expected-version", "1", "--approve", "--comment", "outdated version")
	v2CLIAPIError(t, stale, ExitConflict, "STALE_LINK_VERSION")
	v2CLICheckLink(t, env, 2, domain.PeerLinkPendingTarget)
}

func v2CLIBotGovernance(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	env := v2CLIModifiedLink(t)
	setAgentCeiling(t, env, userHeaders(v2Admin), cliBotPrincipal.IdentityID, 7, []string{"/d0", "/d1"})
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"visibility", []string{"space", "visibility", "/d0", "--package", "PUBLIC", "--default-object", "PUBLIC"}},
		{"imports", []string{"space", "imports", "/d0", "--clear"}},
		{"link_review", []string{"link", "review", v2LinkID, "--side", "TARGET", "--expected-version", "2", "--approve", "--comment", "bot decision"}},
		{"link_revoke", []string{"link", "revoke", v2LinkID, "--reason", "bot decision"}},
		{"entity_move", []string{"entity", "move", v2Jordan, "--from", "/d0", "--to", "/d1"}},
		{"entity_settings", []string{"entity", "settings", v2Jordan, "--space", "/d0", "--visibility", "PRIVATE"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"--principal-kind", "AGENT", "--identity", cliBotPrincipal.IdentityID,
				"--on-behalf-of", v2Admin, "--batch-id", cliBotPrincipal.BatchID}, tc.args...)
			res := runCLIOnEnv(t, env, "", args...)
			v2CLIAPIError(t, res, ExitAuth, "GOVERNANCE_HUMAN_ONLY")
		})
	}
	v2CLICheckLink(t, env, 2, domain.PeerLinkPendingTarget)
}

func v2CLILinkIDSegment(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	// Opaque IDs may contain slashes, spaces, and dot segments. They must remain one
	// escaped URI segment; path cleaning would silently change this identity.
	const opaqueID = "team/../review draft"
	const escapedID = "team%2F..%2Freview%20draft"
	_, body := v2CLIWire(t, "/api/v1/links/"+escapedID+"/revoke", `{"accepted":true}`,
		"link", "revoke", opaqueID, "--reason", "obsolete")
	parts := strings.Split("/api/v1/links/"+escapedID+"/revoke", "/")
	if len(parts) != 6 || parts[4] != escapedID {
		t.Fatalf("opaque link ID was not one escaped segment: %v", parts)
	}
	decoded, err := url.PathUnescape(parts[4])
	if err != nil || decoded != opaqueID {
		t.Fatalf("escaped link ID decodes to %q (err=%v), want %q", decoded, err, opaqueID)
	}
	if string(body["reason"]) != `"obsolete"` {
		t.Fatalf("unexpected revoke request: %v", body)
	}
}

func v2CLIVaultFence(t *testing.T) {
	t.Parallel()
	env := v2CLIEnv(t, "/d0", "/vault")
	admin := userHeaders(v2Admin)
	const privateID, privateName = "ent:private-fixture", "Private fixture codename"
	v2CLIImportRoot(t, env, "/vault")
	v2CLISeedMutation(t, env, "/vault", "private evidence", v2CLIFact("/vault", "private", privateID, privateName, cliAdminPrincipal))
	// Make the entity referenceable from /d0 so the fence alone hides it from Bob.
	v2CLIAdminHTTP(t, env, http.MethodPut, "/entities/"+privateID+"/settings", map[string]any{
		"space_path": "/vault", "visibility": "PUBLIC",
	}, http.StatusOK)
	grantPermission(t, env, admin, "/vault", v2Admin, 7)
	// Bob would inherit read access from the root absent the fence.
	grantPermission(t, env, admin, "/", "user:bob", 1)
	v2CLIAdminHTTP(t, env, http.MethodPut, "/spaces/vault-fence", map[string]any{"space_path": "/vault", "vault_fence": true}, http.StatusOK)
	check := func(t *testing.T, args ...string) {
		t.Helper()
		owner := v2CLIOK(t, env, v2Admin, "", args...)
		if !strings.Contains(owner, privateID) {
			t.Fatalf("owner output missing fixture: %q", owner)
		}
		denied := v2CLIRun(t, env, "user:bob", "", args...)
		requireCLIExit(t, denied, ExitNotFound)
		if denied.stdout != "" || denied.stderr == "" {
			t.Fatalf("stdout=%q stderr=%q, want denial on stderr only", denied.stdout, denied.stderr)
		}
		v2CLINoText(t, denied.stdout, "/vault", privateID, privateName, "claim-private", "obs-private")
		v2CLINoText(t, denied.stderr, "/vault", privateID, privateName, "claim-private", "obs-private")
	}
	t.Run("preview", func(t *testing.T) {
		check(t, "entity", "preview", privateID, "--json")
	})
	t.Run("eval", func(t *testing.T) {
		t.Skip("pending implementation in next worker")
		check(t, "eval", "--mode", "ROOTS", "--space", "/d0", "--root", privateID, "--json")
	})
}

func v2CLINonOwnerMutation(t *testing.T) {
	t.Parallel()
	t.Skip("pending implementation in next worker")
	live := startTestServer(t, []string{"--in-memory", "--listen", "127.0.0.1:0", "--bootstrap-admin", v2Admin, "--disable-search"})
	admin := serverAdminHeaders()
	seed := func(method, endpoint string, body any, want int) {
		t.Helper()
		status, raw := serverDoRequest(t, method, live.baseURL+"/api/v1"+endpoint, admin, body)
		if status != want {
			t.Fatalf("setup %s %s: got %d want %d: %s", method, endpoint, status, want, raw)
		}
	}
	seed(http.MethodPost, "/spaces", map[string]any{"space_path": "/d0"}, http.StatusCreated)
	seed(http.MethodPut, "/spaces/grants", map[string]any{"space_path": "/d0", "subject_id": "user:editor", "perm_mask": 3}, http.StatusOK)
	terms := []domain.TermDef{
		cliTerm("person", domain.TermEntityKind, nil, false),
		cliTerm("flagged", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false),
	}
	seed(http.MethodPost, "/spaces/mutations", map[string]any{"space_path": "/", "summary": "seed ontology", "mutation": domain.WriteMutation{Terms: terms}}, http.StatusOK)
	seed(http.MethodPut, "/spaces/imports", map[string]any{
		"space_path": "/d0", "imports": []domain.PackageImport{{SpacePath: "/", Mode: domain.ImportOntologyAndRules}},
	}, http.StatusOK)
	editor := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:editor"}
	body := v2CLIJSON(t, v2CLIFact("/d0", "editor", v2Jordan, "Jordan", editor))
	res := runCLIOnServer(t, live.baseURL, body, "--identity", editor.IdentityID, "space", "mutate", "/d0", "--summary", "submitted evidence", "--file", "-", "--json")
	requireCLIExit(t, res, ExitOK)
	applied := decodeCLIJSON[space.ApplyMutationResp](t, res.stdout)
	if !applied.Accepted || applied.Result.Outcome != domain.OutcomeQueuedForReview || applied.Result.Pending == nil || applied.Result.Revision != nil {
		t.Fatalf("non-owner write was not queued by the default server: %s", res.stdout)
	}
	assertServerStopOK(t, live)
}
