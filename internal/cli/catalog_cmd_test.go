package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
)

func clearCatalogEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"ERYA_SERVER",
		"ERYA_PRINCIPAL_KIND",
		"ERYA_IDENTITY",
		"ERYA_ON_BEHALF_OF",
		"ERYA_BATCH_ID",
		"ERYA_TOKEN",
		"ERYA_JSON",
		"ERYA_TIMEOUT",
	} {
		t.Setenv(key, "")
	}
}

func newCatalogControlPlane(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(newRealControlPlaneHandler(t))
	t.Cleanup(ts.Close)
	return ts
}

func newCountingCatalogControlPlane(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	realHandler := newRealControlPlaneHandler(t)
	var hits atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		realHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts, &hits
}

func catalogUserArgs(serverURL, identity string, extra ...string) []string {
	args := []string{
		"--server", serverURL,
		"--principal-kind", "USER",
		"--identity", identity,
	}
	return append(args, extra...)
}

func catalogAgentArgs(serverURL, identity, onBehalfOf string, extra ...string) []string {
	args := []string{
		"--server", serverURL,
		"--principal-kind", "AGENT",
		"--identity", identity,
		"--on-behalf-of", onBehalfOf,
	}
	return append(args, extra...)
}

func mustCatalogOK(t *testing.T, args []string) runResult {
	t.Helper()
	res := runCLI(t, args)
	if res.err != nil || res.code != ExitOK {
		t.Fatalf("command %v failed: code=%d err=%v stderr=%q", args, res.code, res.err, res.stderr)
	}
	if res.stderr != "" {
		t.Fatalf("command %v wrote stderr=%q, want empty", args, res.stderr)
	}
	return res
}

func assertCatalogFailure(t *testing.T, res runResult, wantCode int) {
	t.Helper()
	if res.err == nil || res.code != wantCode {
		t.Fatalf("code=%d err=%v, want code %d", res.code, res.err, wantCode)
	}
	if res.stdout != "" {
		t.Fatalf("stdout=%q, want empty on failure", res.stdout)
	}
	if strings.TrimSpace(res.stderr) == "" {
		t.Fatalf("stderr is empty, want diagnostic")
	}
}

func decodeCatalogOutput(t *testing.T, res runResult) catalogGetResponse {
	t.Helper()
	var resp catalogGetResponse
	if err := json.Unmarshal([]byte(strings.TrimSpace(res.stdout)), &resp); err != nil {
		t.Fatalf("decode catalog json: %v (stdout=%q)", err, res.stdout)
	}
	return resp
}

func TestCatalogAndSpace_Lifecycle_HappyPath(t *testing.T) {
	clearCatalogEnv(t)
	ts := newCatalogControlPlane(t)
	admin := func(args ...string) runResult {
		return mustCatalogOK(t, catalogUserArgs(ts.URL, "user:admin", args...))
	}

	createRes := admin("space", "create", "/eng", "--mode", "REVIEW_REQUIRED")
	if !strings.Contains(createRes.stdout, "/eng") || !strings.Contains(createRes.stdout, "accepted=true") {
		t.Fatalf("space create stdout = %q, want path and accepted summary", createRes.stdout)
	}
	admin("space", "create", "/eng/secret", "--vault-fence")

	beforeMode := decodeCatalogOutput(t, admin("catalog", "get", "--json"))
	eng := beforeMode.Catalog.Spaces["/eng"]
	if eng.ExplicitAgentMode == nil || *eng.ExplicitAgentMode != domain.AgentModeReviewRequired {
		t.Fatalf("/eng mode = %v, want REVIEW_REQUIRED", eng.ExplicitAgentMode)
	}

	admin("space", "mode", "/eng", "--mode", "AUTOPILOT")
	afterAuto := decodeCatalogOutput(t, admin("catalog", "get", "--json"))
	eng = afterAuto.Catalog.Spaces["/eng"]
	if eng.ExplicitAgentMode == nil || *eng.ExplicitAgentMode != domain.AgentModeAutopilot {
		t.Fatalf("/eng mode after autopilot = %v, want AUTOPILOT", eng.ExplicitAgentMode)
	}

	admin("space", "mode", "/eng", "--inherit")
	admin("space", "vault-fence", "/eng/secret", "--enabled=false")
	admin("space", "grant", "/eng", "--subject", "user:bob", "--perm", "READ,WRITE")
	admin("space", "grant", "/eng", "--subject", "user:bob", "--perm", "NONE")
	ceilingRes := admin(
		"agent", "ceiling", "set", "agent:bot-1",
		"--max-perm", "READ,WRITE", "--prefix", "/eng",
	)
	if !strings.Contains(ceilingRes.stdout, "agent:bot-1") ||
		!strings.Contains(ceilingRes.stdout, "accepted=true") {
		t.Fatalf("agent ceiling stdout = %q", ceilingRes.stdout)
	}

	finalRes := admin("catalog", "get", "--json")
	final := decodeCatalogOutput(t, finalRes)
	engNode, ok := final.Catalog.Spaces["/eng"]
	if !ok {
		t.Fatalf("final catalog missing /eng: %+v", final.Catalog.Spaces)
	}
	if engNode.ExplicitAgentMode != nil {
		t.Fatalf("/eng explicit mode after inherit = %v, want nil", *engNode.ExplicitAgentMode)
	}
	bobMask, ok := engNode.UserGrants["user:bob"]
	if !ok || bobMask != domain.PermNone {
		t.Fatalf("/eng user:bob grant = (%d, ok=%v), want explicit 0", bobMask, ok)
	}
	secret, ok := final.Catalog.Spaces["/eng/secret"]
	if !ok || secret.VaultFence {
		t.Fatalf("/eng/secret = %+v ok=%v, want present with vault_fence=false", secret, ok)
	}
	ceiling, ok := final.Catalog.AgentCeilings["agent:bot-1"]
	if !ok || ceiling.MaxPerm != domain.PermRead|domain.PermWrite ||
		len(ceiling.AllowedPrefixes) != 1 || ceiling.AllowedPrefixes[0] != "/eng" {
		t.Fatalf("agent:bot-1 ceiling = %+v ok=%v", ceiling, ok)
	}
}

func TestSymlink_CreateAndRemove_HappyPath(t *testing.T) {
	clearCatalogEnv(t)
	ts := newCatalogControlPlane(t)
	admin := func(args ...string) runResult {
		return mustCatalogOK(t, catalogUserArgs(ts.URL, "user:admin", args...))
	}
	admin("space", "create", "/team-a")
	admin("space", "create", "/team-b")

	createRes := admin(
		"symlink", "create",
		"--id", "link-1",
		"--via", "/team-b",
		"--host", "/team-a",
		"--entity", "ent-1",
		"--mode", "RW",
	)
	if !strings.Contains(createRes.stdout, "link-1") ||
		!strings.Contains(createRes.stdout, "accepted=true") {
		t.Fatalf("symlink create stdout = %q", createRes.stdout)
	}
	afterCreate := decodeCatalogOutput(t, admin("catalog", "get", "--json"))
	link, ok := afterCreate.Catalog.Symlinks["link-1"]
	if !ok || !link.Active || link.Mode != domain.SymlinkRW ||
		link.HostSpacePath != "/team-a" || link.ViaSpacePath != "/team-b" ||
		link.EntityID != "ent-1" {
		t.Fatalf("link-1 after create = %+v ok=%v", link, ok)
	}

	rmRes := admin("symlink", "rm", "link-1")
	if !strings.Contains(rmRes.stdout, "link-1") {
		t.Fatalf("symlink rm stdout = %q, want link id", rmRes.stdout)
	}
	afterRemove := decodeCatalogOutput(t, admin("catalog", "get", "--json"))
	link, ok = afterRemove.Catalog.Symlinks["link-1"]
	if !ok || link.Active || link.Epoch != 2 {
		t.Fatalf("link-1 after remove = %+v ok=%v, want inactive epoch 2", link, ok)
	}
}

func TestSymlink_MultilineIdentifier_EscapesTextFraming(t *testing.T) {
	clearCatalogEnv(t)
	ts := newCatalogControlPlane(t)
	admin := func(args ...string) runResult {
		return mustCatalogOK(t, catalogUserArgs(ts.URL, "user:admin", args...))
	}
	admin("space", "create", "/team-a")
	admin("space", "create", "/team-b")
	const (
		linkID = "line1\nline2\tcol\\x\r"
		entity = "ent\n1\tX"
	)
	const (
		escapedID     = `line1\nline2\tcol\\x\r`
		escapedEntity = `ent\n1\tX`
	)
	createRes := admin(
		"symlink", "create", "--id", linkID, "--via", "/team-b",
		"--host", "/team-a", "--entity", entity, "--mode", "RO",
	)
	if strings.Count(createRes.stdout, "\n") != 1 || !strings.Contains(createRes.stdout, escapedID) {
		t.Fatalf("symlink create stdout = %q, want one escaped line", createRes.stdout)
	}

	listRes := admin("catalog", "get")
	if strings.Contains(listRes.stdout, linkID) || strings.Contains(listRes.stdout, entity) {
		t.Fatalf("catalog text leaked raw delimiters: %q", listRes.stdout)
	}
	if !strings.Contains(listRes.stdout, escapedID) || !strings.Contains(listRes.stdout, escapedEntity) {
		t.Fatalf("catalog text = %q, want escaped link and entity", listRes.stdout)
	}
	decoded := decodeCatalogOutput(t, admin("catalog", "get", "--json"))
	wantLines := (1 + len(decoded.Catalog.Spaces)) + 1 + (1 + len(decoded.Catalog.Symlinks))
	if got := len(strings.Split(strings.TrimSuffix(listRes.stdout, "\n"), "\n")); got != wantLines {
		t.Fatalf("catalog text lines = %d, want %d: %q", got, wantLines, listRes.stdout)
	}
	link, ok := decoded.Catalog.Symlinks[linkID]
	if !ok || link.EntityID != entity {
		t.Fatalf("json catalog link = %+v ok=%v, want raw identifiers", link, ok)
	}

	rmRes := admin("symlink", "rm", linkID)
	if strings.Count(rmRes.stdout, "\n") != 1 || !strings.Contains(rmRes.stdout, escapedID) {
		t.Fatalf("symlink rm stdout = %q, want one escaped line", rmRes.stdout)
	}
}

func TestSymlink_EscapedIdentifierRoundTrip(t *testing.T) {
	clearCatalogEnv(t)
	ts := newCatalogControlPlane(t)
	admin := func(args ...string) runResult {
		return mustCatalogOK(t, catalogUserArgs(ts.URL, "user:admin", args...))
	}
	admin("space", "create", "/sales")
	admin("space", "create", "/eng")
	links := []struct{ id, host, entity string }{
		{id: "sales/quarterly", host: "/sales", entity: "person:q1"},
		{id: "sales%2Fquarterly", host: "/eng", entity: "person:q2"},
	}
	for _, link := range links {
		admin(
			"symlink", "create", "--id", link.id, "--via", "/general",
			"--host", link.host, "--entity", link.entity, "--mode", "RO",
		)
	}
	for i, link := range links {
		admin("symlink", "rm", link.id)
		catalog := decodeCatalogOutput(t, admin("catalog", "get", "--json"))
		for j, other := range links {
			got := catalog.Catalog.Symlinks[other.id]
			wantActive := j > i
			wantEpoch := uint64(1)
			if j <= i {
				wantEpoch = 2
			}
			if got.Active != wantActive || got.Epoch != wantEpoch {
				t.Fatalf("after rm %q link %q = %+v, want active=%t epoch=%d",
					link.id, other.id, got, wantActive, wantEpoch)
			}
		}
	}
}

func TestSpaceCreate_DuplicateSpace_ReturnsExitConflict(t *testing.T) {
	clearCatalogEnv(t)
	ts := newCatalogControlPlane(t)
	mustCatalogOK(t, catalogUserArgs(ts.URL, "user:admin", "space", "create", "/eng"))

	res := runCLI(t, catalogUserArgs(ts.URL, "user:admin", "space", "create", "/eng"))
	assertCatalogFailure(t, res, ExitConflict)
	if !strings.Contains(res.stderr, "SPACE_ALREADY_EXISTS") {
		t.Fatalf("stderr = %q, want SPACE_ALREADY_EXISTS", res.stderr)
	}
}

func TestSpaceMode_MutuallyExclusiveOrMissingFlags_ReturnsExitUsage(t *testing.T) {
	clearCatalogEnv(t)
	ts := newCatalogControlPlane(t)
	mustCatalogOK(t, catalogUserArgs(ts.URL, "user:admin", "space", "create", "/eng"))

	cases := []struct {
		name string
		args []string
	}{
		{
			name: "both_mode_and_inherit",
			args: []string{"space", "mode", "/eng", "--mode", "AUTOPILOT", "--inherit"},
		},
		{
			name: "neither_mode_nor_inherit",
			args: []string{"space", "mode", "/eng"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := runCLI(t, catalogUserArgs(ts.URL, "user:admin", tc.args...))
			assertCatalogFailure(t, res, ExitUsage)
		})
	}
}

func TestPermMaskAndMode_InvalidValues_ReturnExitUsage(t *testing.T) {
	clearCatalogEnv(t)
	ts, hits := newCountingCatalogControlPlane(t)
	cases := []struct {
		name string
		args []string
	}{
		{
			name: "perm_unknown_token",
			args: []string{"space", "grant", "/eng", "--subject", "user:bob", "--perm", "READ,UNKNOWN"},
		},
		{
			name: "perm_none_combined",
			args: []string{"space", "grant", "/eng", "--subject", "user:bob", "--perm", "NONE,READ"},
		},
		{
			name: "perm_empty",
			args: []string{"space", "grant", "/eng", "--subject", "user:bob", "--perm="},
		},
		{
			name: "space_create_god_mode",
			args: []string{"space", "create", "/eng", "--mode", "GOD_MODE"},
		},
		{
			name: "space_mode_god_mode",
			args: []string{"space", "mode", "/eng", "--mode", "GOD_MODE"},
		},
		{
			name: "symlink_invalid_mode",
			args: []string{
				"symlink", "create", "--id", "l1", "--via", "/team-b",
				"--host", "/team-a", "--entity", "ent-1", "--mode", "INVALID",
			},
		},
		{
			name: "agent_ceiling_bad_perm",
			args: []string{
				"agent", "ceiling", "set", "agent:bot-1",
				"--max-perm", "READ,UNKNOWN", "--prefix", "/eng",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := runCLI(t, catalogUserArgs(ts.URL, "user:admin", tc.args...))
			assertCatalogFailure(t, res, ExitUsage)
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid local arguments sent %d HTTP requests, want 0", hits.Load())
	}
}

func TestSymlinkRm_NotFound_ReturnsExitNotFound(t *testing.T) {
	clearCatalogEnv(t)
	ts := newCatalogControlPlane(t)
	res := runCLI(t, catalogUserArgs(ts.URL, "user:admin", "symlink", "rm", "link-missing"))
	assertCatalogFailure(t, res, ExitNotFound)
	if !strings.Contains(res.stderr, "NOT_FOUND") {
		t.Fatalf("stderr = %q, want NOT_FOUND", res.stderr)
	}
}

func TestCatalogGet_MissingIdentity_ReturnsExitUsage(t *testing.T) {
	clearCatalogEnv(t)
	ts, hits := newCountingCatalogControlPlane(t)
	res := runCLI(t, []string{"catalog", "get", "--server", ts.URL})
	assertCatalogFailure(t, res, ExitUsage)
	if hits.Load() != 0 {
		t.Fatalf("missing identity sent %d HTTP requests, want 0", hits.Load())
	}
}

func TestCatalogCLI_Adversarial(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{name: "bot_governance_escalation_refused", run: testCatalogAdversarialBotGovernance},
		{name: "vault_fence_hidden_from_unauthorized_user", run: testCatalogAdversarialVaultFence},
		{name: "symlink_rm_path_traversal_escaped", run: testCatalogAdversarialSymlinkPathTraversal},
		{name: "symlink_ancestor_descendant_rejected", run: testCatalogAdversarialSymlinkAncestor},
		{name: "space_path_traversal_rejected", run: testCatalogAdversarialSpacePath},
		{name: "null_field_not_emitted_on_inherit", run: testCatalogAdversarialInheritBody},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearCatalogEnv(t)
			tc.run(t)
		})
	}
}

func TestCommandGroups_UnknownSubcommand_ReturnsExitUsage(t *testing.T) {
	clearCatalogEnv(t)
	ts, hits := newCountingCatalogControlPlane(t)
	cases := []struct {
		name       string
		args       []string
		wantStderr []string
	}{
		{name: "catalog_unknown", args: []string{"catalog", "bogus"}},
		{
			name:       "space_unknown",
			args:       []string{"space", "creat", "/eng"},
			wantStderr: []string{"unknown command", "creat", "erya space"},
		},
		{name: "agent_unknown", args: []string{"agent", "bogus"}},
		{
			name:       "agent_ceiling_unknown",
			args:       []string{"agent", "ceiling", "st", "agent:reviewer"},
			wantStderr: []string{"unknown command", "st", "erya agent ceiling"},
		},
		{name: "symlink_unknown", args: []string{"symlink", "creat"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"--server", ts.URL}, tc.args...)
			res := runCLI(t, args)
			assertCatalogFailure(t, res, ExitUsage)
			for _, want := range tc.wantStderr {
				if !strings.Contains(res.stderr, want) {
					t.Fatalf("stderr = %q, want %q", res.stderr, want)
				}
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("unknown subcommands sent %d HTTP requests, want 0", hits.Load())
	}
}

func TestCommandGroups_NoArgsAndHelp_PreserveHelp(t *testing.T) {
	clearCatalogEnv(t)
	cases := []struct {
		name string
		args []string
	}{
		{name: "catalog_no_args", args: []string{"catalog"}},
		{name: "catalog_help", args: []string{"catalog", "--help"}},
		{name: "space_no_args", args: []string{"space"}},
		{name: "space_help", args: []string{"space", "--help"}},
		{name: "agent_no_args", args: []string{"agent"}},
		{name: "agent_help", args: []string{"agent", "--help"}},
		{name: "agent_ceiling_no_args", args: []string{"agent", "ceiling"}},
		{name: "agent_ceiling_help", args: []string{"agent", "ceiling", "--help"}},
		{name: "symlink_no_args", args: []string{"symlink"}},
		{name: "symlink_help", args: []string{"symlink", "--help"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := runCLI(t, tc.args)
			if res.err != nil || res.code != ExitOK {
				t.Fatalf("help: code=%d err=%v stderr=%q", res.code, res.err, res.stderr)
			}
			if res.stderr != "" {
				t.Fatalf("stderr = %q, want empty", res.stderr)
			}
			if !strings.Contains(res.stdout, "Usage:") {
				t.Fatalf("stdout = %q, want usage help", res.stdout)
			}
		})
	}
}

func testCatalogAdversarialBotGovernance(t *testing.T) {
	ts := newCatalogControlPlane(t)
	admin := func(args ...string) runResult {
		return mustCatalogOK(t, catalogUserArgs(ts.URL, "user:admin", args...))
	}
	admin("space", "create", "/eng")
	admin(
		"symlink", "create",
		"--id", "link-1", "--via", "/general", "--host", "/eng",
		"--entity", "ent-1", "--mode", "RO",
	)
	admin("agent", "ceiling", "set", "agent:bot-1", "--max-perm", "READ", "--prefix", "/")
	before := admin("catalog", "get", "--json")

	attempts := []struct {
		name string
		args []string
	}{
		{name: "space_create", args: []string{"space", "create", "/bot-space"}},
		{name: "space_mode", args: []string{"space", "mode", "/eng", "--mode", "AUTOPILOT"}},
		{name: "space_vault_fence", args: []string{"space", "vault-fence", "/eng", "--enabled=true"}},
		{
			name: "space_grant",
			args: []string{"space", "grant", "/eng", "--subject", "user:bob", "--perm", "READ"},
		},
		{
			name: "agent_ceiling_set",
			args: []string{
				"agent", "ceiling", "set", "agent:bot-1",
				"--max-perm", "READ,WRITE", "--prefix", "/eng",
			},
		},
		{
			name: "symlink_create",
			args: []string{
				"symlink", "create", "--id", "bot-link", "--via", "/general",
				"--host", "/eng", "--entity", "ent-1", "--mode", "RO",
			},
		},
		{name: "symlink_rm", args: []string{"symlink", "rm", "link-1"}},
	}
	for _, attempt := range attempts {
		t.Run(attempt.name, func(t *testing.T) {
			res := runCLI(t, catalogAgentArgs(
				ts.URL, "agent:bot-1", "user:admin", attempt.args...,
			))
			assertCatalogFailure(t, res, ExitAuth)
			if !strings.Contains(res.stderr, "GOVERNANCE_HUMAN_ONLY") {
				t.Fatalf("stderr = %q, want GOVERNANCE_HUMAN_ONLY", res.stderr)
			}
		})
	}
	missingLink := runCLI(t, catalogAgentArgs(
		ts.URL, "agent:bot-1", "user:admin", "symlink", "rm", "missing-link",
	))
	assertCatalogFailure(t, missingLink, ExitNotFound)
	if !strings.Contains(missingLink.stderr, "NOT_FOUND") ||
		strings.Contains(missingLink.stderr, "GOVERNANCE_HUMAN_ONLY") {
		t.Fatalf("missing link stderr = %q, want masked NOT_FOUND", missingLink.stderr)
	}
	after := admin("catalog", "get", "--json")
	if after.stdout != before.stdout {
		t.Fatalf("rejected bot governance mutated catalog:\nbefore=%s\nafter=%s", before.stdout, after.stdout)
	}
}

func testCatalogAdversarialVaultFence(t *testing.T) {
	ts := newCatalogControlPlane(t)
	admin := func(args ...string) runResult {
		return mustCatalogOK(t, catalogUserArgs(ts.URL, "user:admin", args...))
	}
	admin("space", "create", "/vault", "--vault-fence")
	admin("space", "create", "/public")
	admin("space", "grant", "/public", "--subject", "user:bob", "--perm", "READ")

	bobCatalog := runCLI(t, catalogUserArgs(ts.URL, "user:bob", "catalog", "get", "--json"))
	if bobCatalog.err != nil || bobCatalog.code != ExitOK {
		t.Fatalf("bob catalog get failed: code=%d err=%v stderr=%q", bobCatalog.code, bobCatalog.err, bobCatalog.stderr)
	}
	if strings.Contains(bobCatalog.stdout, "/vault") {
		t.Fatalf("bob catalog leaked vault space: %s", bobCatalog.stdout)
	}
	if bobCatalog.stderr != "" {
		t.Fatalf("bob catalog stderr = %q, want empty", bobCatalog.stderr)
	}

	bobMode := runCLI(t, catalogUserArgs(
		ts.URL, "user:bob", "space", "mode", "/vault", "--mode", "AUTOPILOT",
	))
	if bobMode.code != ExitNotFound && bobMode.code != ExitAuth {
		t.Fatalf("bob vault mode code = %d, want 3 or 4 (err=%v)", bobMode.code, bobMode.err)
	}
	if bobMode.stdout != "" {
		t.Fatalf("bob vault mode stdout = %q, want empty", bobMode.stdout)
	}
	if strings.Contains(bobMode.stderr, "/vault") {
		t.Fatalf("bob vault mode stderr leaked space path: %q", bobMode.stderr)
	}
}

func testCatalogAdversarialSymlinkPathTraversal(t *testing.T) {
	ts := newCatalogControlPlane(t)
	for _, linkID := range []string{"../spaces", "a/b?evil=1#frag"} {
		res := runCLI(t, catalogUserArgs(ts.URL, "user:admin", "symlink", "rm", linkID))
		assertCatalogFailure(t, res, ExitNotFound)
		if !strings.Contains(res.stderr, "NOT_FOUND") {
			t.Fatalf("link %q stderr = %q, want NOT_FOUND", linkID, res.stderr)
		}
	}
}

func testCatalogAdversarialSymlinkAncestor(t *testing.T) {
	ts := newCatalogControlPlane(t)
	admin := func(args ...string) runResult {
		return mustCatalogOK(t, catalogUserArgs(ts.URL, "user:admin", args...))
	}
	admin("space", "create", "/eng")
	admin("space", "create", "/eng/sub")

	res := runCLI(t, catalogUserArgs(
		ts.URL, "user:admin", "symlink", "create",
		"--id", "link-bad", "--via", "/eng", "--host", "/eng/sub",
		"--entity", "ent-1", "--mode", "RO",
	))
	if res.code != ExitUsage && res.code != ExitAuth {
		t.Fatalf("ancestor symlink code = %d, want 2 or 3 (err=%v)", res.code, res.err)
	}
	if res.stdout != "" || strings.TrimSpace(res.stderr) == "" {
		t.Fatalf("ancestor symlink stdout=%q stderr=%q", res.stdout, res.stderr)
	}
}

func testCatalogAdversarialSpacePath(t *testing.T) {
	ts := newCatalogControlPlane(t)
	for _, badPath := range []string{"/eng/../secret", "relative/path"} {
		res := runCLI(t, catalogUserArgs(ts.URL, "user:admin", "space", "create", badPath))
		assertCatalogFailure(t, res, ExitUsage)
		if !strings.Contains(res.stderr, "INVALID_SPACE_PATH") {
			t.Fatalf("path %q stderr = %q, want INVALID_SPACE_PATH", badPath, res.stderr)
		}
	}
}

func testCatalogAdversarialInheritBody(t *testing.T) {
	realHandler := newRealControlPlaneHandler(t)
	var (
		mu     sync.Mutex
		bodies []string
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/api/v1/spaces/mode" {
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(raw))
			mu.Unlock()
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		realHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	mustCatalogOK(t, catalogUserArgs(ts.URL, "user:admin", "space", "create", "/eng"))
	mustCatalogOK(t, catalogUserArgs(ts.URL, "user:admin", "space", "mode", "/eng", "--inherit"))

	mu.Lock()
	captured := append([]string(nil), bodies...)
	mu.Unlock()
	if len(captured) != 1 {
		t.Fatalf("captured %d mode requests, want 1", len(captured))
	}
	if strings.Contains(captured[0], "explicit_mode") || strings.Contains(captured[0], "null") {
		t.Fatalf("inherit body = %q, must omit explicit_mode without null", captured[0])
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(captured[0]), &payload); err != nil {
		t.Fatalf("decode inherit body: %v (%q)", err, captured[0])
	}
	if _, ok := payload["explicit_mode"]; ok {
		t.Fatalf("inherit body contains explicit_mode key: %s", captured[0])
	}
	if string(bytes.TrimSpace(payload["space_path"])) != `"/eng"` {
		t.Fatalf("inherit body space_path = %s, want \"/eng\"", payload["space_path"])
	}
}
