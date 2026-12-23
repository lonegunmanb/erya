package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"sync"
	"testing"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/server"
)

func TestArchiveCLI_SpaceArchive(t *testing.T) {
	t.Skip("pending implementation in next worker")
	const path, reason = "/cli-research", "研究完成：保留原始记录"
	env, wire := newArchiveCLIEnv(t, path)
	out, req := archiveCLIRun(t, env, wire, http.MethodPost, "/api/v1/spaces/archive",
		"space", "archive", path, "--confirm-path", path, "--reason", reason)
	if got := decodeCLIJSON[server.ArchiveSpaceHTTPReq](t, string(req.body)); got != (server.ArchiveSpaceHTTPReq{
		SpacePath: path, ConfirmPath: path, Reason: reason,
	}) {
		t.Fatalf("space archive request = %+v", got)
	}
	node := archiveCLICatalog(t, env).Spaces[path]
	if !node.Archived || node.ArchiveMode != domain.ArchiveModeDirect {
		t.Fatalf("space archive did not commit: %+v", node)
	}
	archiveCLIAssertBatch(t, out, node.ArchiveBatchID)
}

func TestArchiveCLI_EntityArchive(t *testing.T) {
	t.Skip("pending implementation in next worker")
	const path, reason = "/cli-records", "source corrections"
	ids := []string{"person:原文%?#", "person:second"}
	env, wire := newArchiveCLIEnv(t, path)
	v2CLISeedMutation(t, env, path, "first original", v2CLIFact(path, "first", ids[0], "First", cliAdminPrincipal))
	v2CLISeedMutation(t, env, path, "second original", v2CLIFact(path, "second", ids[1], "Second", cliAdminPrincipal))
	out, req := archiveCLIRun(t, env, wire, http.MethodPost, "/api/v1/entities/archive",
		"entity", "archive", ids[0], ids[1], "--space", path, "--reason", reason)
	want := server.ArchiveEntitiesHTTPReq{SpacePath: path, EntityIDs: ids, Reason: reason}
	if got := decodeCLIJSON[server.ArchiveEntitiesHTTPReq](t, string(req.body)); !reflect.DeepEqual(got, want) {
		t.Fatalf("entity archive request = %+v, want %+v", got, want)
	}
	cat := archiveCLICatalog(t, env)
	batch := cat.EntityRegistry[ids[0]].ArchiveBatchID
	for _, id := range ids {
		if meta := cat.EntityRegistry[id]; !meta.Archived || meta.ArchiveBatchID != batch || meta.OwnerSpacePath != path {
			t.Fatalf("entity %q was not archived in the shared batch: %+v", id, meta)
		}
	}
	if cat.Spaces[path].Archived {
		t.Fatal("entity archive also archived its space")
	}
	archiveCLIAssertBatch(t, out, batch)
}

func TestArchiveCLI_List(t *testing.T) {
	t.Skip("pending implementation in next worker")
	const match, other = "/cli-secret-room", "/cli-unmatched-room"
	env, wire := newArchiveCLIEnv(t, match, other)
	for _, path := range []string{match, other} {
		resp, err := archiveCLIClient(t, env).ApplyCatalogCommand(t.Context(), catalog.CatalogCommandReq{
			Actor: cliAdminPrincipal, Kind: catalog.CmdArchiveSpace,
			ArchiveSpaceReq: &domain.ArchiveSpaceReq{SpacePath: path, ConfirmPath: path, Reason: "retired"},
		})
		if err != nil || !resp.Accepted {
			t.Fatalf("seed archived space %s: response=%+v error=%v", path, resp, err)
		}
	}
	out, req := archiveCLIRun(t, env, wire, http.MethodGet, "/api/v1/archive-bin",
		"archive", "list", "--kind", "SPACE", "--q", "secret", "--limit", "1")
	want := url.Values{"kind": {"SPACE"}, "q": {"secret"}, "limit": {"1"}}
	if !reflect.DeepEqual(req.query, want) || len(req.body) != 0 {
		t.Fatalf("archive list query=%v body=%q, want query=%v and no body", req.query, req.body, want)
	}
	rows := decodeCLIJSON[server.ArchiveBinResp](t, out).Items
	if len(rows) != 1 || rows[0].Kind != domain.ArchiveKindSpace || rows[0].ID != match || rows[0].SpacePath != match {
		t.Fatalf("archive list output = %+v, want one SPACE at %s", rows, match)
	}
}

func TestArchiveCLI_Restore(t *testing.T) {
	t.Skip("pending implementation in next worker")
	const parent, source, destination = "/cli-archive", "/cli-archive/child", "/cli-restore"
	const id, claim = "person:restore-me", "claim-restore-me"
	env, wire := newArchiveCLIEnv(t, parent, source, destination)
	v2CLISeedMutation(t, env, source, "local evidence", v2CLIFact(source, "restore-me", id, "Original evidence", cliAdminPrincipal))
	status, raw := env.do(t, http.MethodPost, "/api/v1/spaces/archive", userHeaders(v2Admin), server.ArchiveSpaceHTTPReq{
		SpacePath: parent, ConfirmPath: parent, Reason: "retired",
	})
	if status < 200 || status >= 300 {
		t.Fatalf("seed archived subtree: HTTP %d: %s", status, raw)
	}
	before := archiveCLICatalog(t, env)
	batch := before.EntityRegistry[id].ArchiveBatchID
	if !before.Spaces[parent].Archived || !before.Spaces[source].Archived || !before.EntityRegistry[id].Archived || batch == "" {
		t.Fatal("restore fixture has no archived entity with archived parents")
	}
	archiveCLIClaimActive(t, env, source, claim, false)
	out, req := archiveCLIRun(t, env, wire, http.MethodPost, "/api/v1/archive-bin/restore",
		"archive", "restore", "--kind", "ENTITY", id, "--to-space", destination, "--with-parents", "--restore-local-claims")
	want := server.RestoreArchivedHTTPReq{Kind: domain.ArchiveKindEntity, ID: id, ToSpacePath: destination, WithParents: true, RestoreLocalClaims: true}
	if got := decodeCLIJSON[server.RestoreArchivedHTTPReq](t, string(req.body)); got != want {
		t.Fatalf("restore request = %+v, want %+v", got, want)
	}
	cat := archiveCLICatalog(t, env)
	if meta := cat.EntityRegistry[id]; meta.Archived || meta.OwnerSpacePath != destination {
		t.Fatalf("restore did not redirect entity to %s: %+v", destination, meta)
	}
	for _, path := range []string{parent, source} {
		if node, ok := cat.Spaces[path]; !ok || node.Archived {
			t.Fatalf("restore did not reactivate %s: %+v", path, node)
		}
	}
	archiveCLIClaimActive(t, env, source, claim, true)
	archiveCLIAssertBatch(t, out, batch)
}

type archiveCLIRequest struct {
	method, path, identity, kind string
	query                        url.Values
	body                         []byte
}

type archiveCLIWire struct {
	mu    sync.Mutex
	calls []archiveCLIRequest
}

func newArchiveCLIEnv(t *testing.T, paths ...string) (*cliTestEnv, *archiveCLIWire) {
	t.Helper()
	clearCatalogEnv(t)
	wire := &archiveCLIWire{}
	// This existing CLI fixture uses httptest.NewServer around the production
	// control plane. The wrapper only observes requests; the real router handles
	// auth and writes and the real CLI renders the control plane's response.
	env := newCLIEnvWithHandlerWrap(t, nil, wire.wrap)
	for _, path := range paths {
		createSpace(t, env, userHeaders(v2Admin), path, false)
	}
	seedCLIOntology(t, env)
	return env, wire
}

func (w *archiveCLIWire) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
		var data []byte
		if req.Body != nil {
			var err error
			data, err = io.ReadAll(req.Body)
			if err != nil {
				http.Error(out, err.Error(), http.StatusBadRequest)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(data))
		}
		w.mu.Lock()
		w.calls = append(w.calls, archiveCLIRequest{
			method: req.Method, path: req.URL.Path, identity: req.Header.Get(server.HeaderIdentityID),
			kind: req.Header.Get(server.HeaderPrincipalKind), query: req.URL.Query(), body: data,
		})
		w.mu.Unlock()
		next.ServeHTTP(out, req)
	})
}

func archiveCLIRun(t *testing.T, env *cliTestEnv, wire *archiveCLIWire, method, path string, args ...string) (string, archiveCLIRequest) {
	t.Helper()
	wire.mu.Lock()
	wire.calls = nil
	wire.mu.Unlock()
	out := v2CLIOK(t, env, v2Admin, "", append([]string{"--json"}, args...)...)
	wire.mu.Lock()
	defer wire.mu.Unlock()
	if len(wire.calls) != 1 {
		t.Fatalf("%v issued %d HTTP requests, want 1", args, len(wire.calls))
	}
	got := wire.calls[0]
	if got.method != method || got.path != path || got.identity != v2Admin || got.kind != "USER" {
		t.Fatalf("request = %s %s (%s %s), want %s %s (USER %s)", got.method, got.path, got.kind, got.identity, method, path, v2Admin)
	}
	return out, got
}

func archiveCLIAssertBatch(t *testing.T, output, want string) {
	t.Helper()
	type archiveOutput struct {
		ArchiveBatchID string                        `json:"archive_batch_id"`
		Result         *domain.ArchiveMutationResult `json:"result"`
	}
	resp := decodeCLIJSON[archiveOutput](t, output)
	got := resp.ArchiveBatchID
	if got == "" && resp.Result != nil {
		got = resp.Result.ArchiveBatchID
	}
	if want == "" || got != want {
		t.Fatalf("archive batch in stdout = %q, want committed batch %q: %s", got, want, output)
	}
}

func archiveCLIClient(t *testing.T, env *cliTestEnv) *server.ActorClient {
	t.Helper()
	client, err := server.NewActorClient(env.cluster.Invoker())
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func archiveCLICatalog(t *testing.T, env *cliTestEnv) domain.CatalogState {
	t.Helper()
	resp, err := archiveCLIClient(t, env).GetCatalogSnapshot(t.Context(), catalog.GetCatalogReq{})
	if err != nil {
		t.Fatalf("catalog snapshot: %v", err)
	}
	return resp.Catalog
}

func archiveCLIClaimActive(t *testing.T, env *cliTestEnv, path, id string, want bool) {
	t.Helper()
	resp, err := archiveCLIClient(t, env).QuerySpace(t.Context(), path, space.QuerySpaceReq{SpacePath: path, Kind: space.QueryRawState})
	if err != nil || resp.State == nil {
		t.Fatalf("inspect ledger for %s: response=%+v error=%v", path, resp, err)
	}
	ledger := resp.State.Ledger
	active := domain.NewLedgerActivityIndex(ledger, 0).IsClaimActive(id)
	if _, ok := ledger.Claims[id]; !ok || active != want {
		t.Fatalf("claim %q: present=%t active=%t, want present=true active=%t", id, ok, active, want)
	}
}
