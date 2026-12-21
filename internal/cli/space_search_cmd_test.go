package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/lonegunmanb/erya/internal/server"
)

var (
	cliAdminPrincipal = protocol.CallerPrincipal{
		Kind:       protocol.PrincipalUser,
		IdentityID: "user:admin",
	}
	cliBotPrincipal = protocol.CallerPrincipal{
		Kind:           protocol.PrincipalAgent,
		IdentityID:     "agent:bot-1",
		OnBehalfOfUser: "user:admin",
		BatchID:        "b-1",
	}
)

type cliTestEnv struct {
	cluster    *actorhost.MemCluster
	httpServer *httptest.Server
	backend    *search.SQLiteFTS5Backend
	indexer    *search.Indexer
	hits       *atomic.Int64
	recorded   chan search.SearchQuery
}

func (e *cliTestEnv) baseURL() string {
	return e.httpServer.URL
}

func (e *cliTestEnv) do(
	t *testing.T,
	method, path string,
	headers map[string]string,
	body any,
) (int, []byte) {
	t.Helper()
	var reader io.Reader
	switch value := body.(type) {
	case nil:
	case string:
		reader = strings.NewReader(value)
	case []byte:
		reader = bytes.NewReader(value)
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, e.baseURL()+path, reader)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.httpServer.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp.StatusCode, raw
}

func userHeaders(identity string) map[string]string {
	return map[string]string{
		server.HeaderPrincipalKind: string(protocol.PrincipalUser),
		server.HeaderIdentityID:    identity,
	}
}

func newCLIEnv(t *testing.T, withSearch bool) *cliTestEnv {
	t.Helper()
	var wrap func(search.ProjectionBackend) search.ProjectionBackend
	if withSearch {
		wrap = func(base search.ProjectionBackend) search.ProjectionBackend { return base }
	}
	return newCLIEnvWithBackend(t, wrap)
}

func newCLIEnvWithBackend(
	t *testing.T,
	wrap func(search.ProjectionBackend) search.ProjectionBackend,
) *cliTestEnv {
	t.Helper()
	return newCLIEnvWithHandlerWrap(t, wrap, nil)
}

func newCLIEnvWithHandlerWrap(
	t *testing.T,
	wrap func(search.ProjectionBackend) search.ProjectionBackend,
	wrapHandler func(http.Handler) http.Handler,
) *cliTestEnv {
	t.Helper()
	ctx := context.Background()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	opts := server.Options{}
	env := &cliTestEnv{cluster: cluster}
	if wrap != nil {
		backend, err := search.OpenSQLiteFTS5(ctx, ":memory:")
		if err != nil {
			_ = cluster.Close()
			t.Fatalf("OpenSQLiteFTS5: %v", err)
		}
		env.backend = backend
		opts.SearchBackend = wrap(backend)
	}
	srv, err := server.NewServer(cluster.Invoker(), opts)
	if err != nil {
		_ = cluster.Close()
		t.Fatalf("NewServer: %v", err)
	}
	handler := srv.Handler()
	if wrapHandler != nil {
		handler = wrapHandler(handler)
	}
	env.httpServer = httptest.NewServer(handler)
	if wrap != nil {
		source, err := server.NewJournalSource(cluster.Invoker())
		if err != nil {
			env.httpServer.Close()
			_ = cluster.Close()
			t.Fatalf("NewJournalSource: %v", err)
		}
		indexer, err := search.NewIndexer(source, env.backend, 5*time.Millisecond)
		if err != nil {
			env.httpServer.Close()
			_ = cluster.Close()
			t.Fatalf("NewIndexer: %v", err)
		}
		env.indexer = indexer
	}
	t.Cleanup(func() {
		env.httpServer.Close()
		if drainErr := cluster.WaitOutboxDrained(5 * time.Second); drainErr != nil {
			t.Errorf("WaitOutboxDrained: %v", drainErr)
		}
		if closeErr := cluster.Close(); closeErr != nil {
			t.Errorf("cluster.Close: %v", closeErr)
		}
		if env.backend != nil {
			if closeErr := env.backend.Close(); closeErr != nil {
				t.Errorf("backend.Close: %v", closeErr)
			}
		}
	})
	return env
}

type recordingSearchBackend struct {
	search.ProjectionBackend
	recorded chan search.SearchQuery
	hits     []search.SearchHit
}

func (b *recordingSearchBackend) Query(
	_ context.Context,
	query search.SearchQuery,
) (search.SearchResponse, error) {
	select {
	case b.recorded <- query:
	default:
	}
	return search.SearchResponse{Hits: append([]search.SearchHit(nil), b.hits...)}, nil
}

func newRecordingCLIEnv(t *testing.T, hits []search.SearchHit) *cliTestEnv {
	t.Helper()
	recorded := make(chan search.SearchQuery, 8)
	env := newCLIEnvWithBackend(t, func(base search.ProjectionBackend) search.ProjectionBackend {
		return &recordingSearchBackend{ProjectionBackend: base, recorded: recorded, hits: hits}
	})
	env.recorded = recorded
	return env
}

func mustRawHTTP(
	t *testing.T,
	env *cliTestEnv,
	method, path string,
	headers map[string]string,
	body any,
	wantStatus int,
) []byte {
	t.Helper()
	status, raw := env.do(t, method, path, headers, body)
	if status != wantStatus {
		t.Fatalf("%s %s status = %d body=%s, want %d", method, path, status, raw, wantStatus)
	}
	return raw
}

func createSpace(t *testing.T, env *cliTestEnv, admin map[string]string, path string, vaultFence bool) {
	t.Helper()
	body := map[string]any{"space_path": path}
	if vaultFence {
		body["vault_fence"] = true
	}
	mustRawHTTP(t, env, http.MethodPost, "/api/v1/spaces", admin, body, http.StatusCreated)
}

func setSpaceMode(t *testing.T, env *cliTestEnv, admin map[string]string, path, mode string) {
	t.Helper()
	mustRawHTTP(t, env, http.MethodPut, "/api/v1/spaces/mode", admin,
		map[string]any{"space_path": path, "explicit_mode": mode}, http.StatusOK)
}

func grantPermission(t *testing.T, env *cliTestEnv, admin map[string]string, path, subject string, mask int) {
	t.Helper()
	mustRawHTTP(t, env, http.MethodPut, "/api/v1/spaces/grants", admin,
		map[string]any{"space_path": path, "subject_id": subject, "perm_mask": mask}, http.StatusOK)
}

func setAgentCeiling(
	t *testing.T,
	env *cliTestEnv,
	admin map[string]string,
	agentID string,
	maxPerm int,
	prefixes []string,
) {
	t.Helper()
	mustRawHTTP(t, env, http.MethodPut, "/api/v1/agents/ceilings", admin,
		map[string]any{"agent_id": agentID, "max_perm": maxPerm, "allowed_prefixes": prefixes},
		http.StatusOK)
}

func registerSymlink(
	t *testing.T,
	env *cliTestEnv,
	admin map[string]string,
	linkID, via, host, entityID, mode string,
	allowedPredicates []string,
	epoch uint64,
) {
	t.Helper()
	if allowedPredicates == nil {
		allowedPredicates = []string{}
	}
	mustRawHTTP(t, env, http.MethodPost, "/api/v1/symlinks", admin, map[string]any{
		"link_id":            linkID,
		"via_space_path":     via,
		"host_space_path":    host,
		"entity_id":          entityID,
		"mode":               mode,
		"allowed_predicates": allowedPredicates,
		"epoch":              epoch,
	}, http.StatusCreated)
}

func seedCLIOntology(t *testing.T, env *cliTestEnv) {
	t.Helper()
	terms := []domain.TermDef{
		cliTerm("person", domain.TermEntityKind, nil, false),
		cliTerm("event", domain.TermEntityKind, nil, false),
		cliTerm("property", domain.TermEntityKind, nil, false),
		cliTerm("took_part", domain.TermPredicate, []domain.RoleDef{
			{Name: "who", EntityKind: "person"},
			{Name: "what", EntityKind: "event"},
		}, false),
		cliTerm("flagged", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false),
		cliTerm("vip", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false),
		cliTerm("danger", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false),
		cliTerm("public_note", domain.TermPredicate, []domain.RoleDef{
			{Name: "who", EntityKind: "person"},
			{Name: "what", EntityKind: "string"},
		}, true),
		cliTerm("prefers", domain.TermPredicate, []domain.RoleDef{
			{Name: "who", EntityKind: "person"},
			{Name: "what", EntityKind: "string"},
		}, false),
		cliTerm("private_call", domain.TermPredicate, []domain.RoleDef{
			{Name: "who", EntityKind: "person"},
			{Name: "what", EntityKind: "string"},
		}, false),
	}
	mustRawHTTP(t, env, http.MethodPost, "/api/v1/spaces/mutations", userHeaders("user:admin"), map[string]any{
		"space_path": "/",
		"summary":    "seed ontology",
		"mutation":   domain.WriteMutation{Terms: terms},
	}, http.StatusOK)
}

func cliTerm(name string, kind domain.TermKind, roles []domain.RoleDef, public bool) domain.TermDef {
	return domain.TermDef{
		Name:           name,
		Kind:           kind,
		Roles:          roles,
		PublicBaseline: public,
		Lifecycle:      domain.LifecycleActive,
		OriginSpace:    "/",
		Version:        1,
	}
}

func cliObservation(id, spacePath, excerpt string, author protocol.CallerPrincipal) domain.Observation {
	return domain.Observation{
		ID:         id,
		SpacePath:  spacePath,
		SourceID:   "src-" + id,
		SourceKind: domain.SourceDirectRecord,
		Excerpt:    excerpt,
		Author:     author,
	}
}

func cliMention(id, obsID, kind, surface string) domain.ScopedMention {
	return domain.ScopedMention{
		ID:          id,
		ObsID:       obsID,
		EntityKind:  kind,
		SurfaceText: surface,
	}
}

func cliClaim(
	id, obsID, predicate string,
	args []string,
	polarity domain.Polarity,
	author protocol.CallerPrincipal,
) domain.Claim {
	return domain.Claim{
		ID:            id,
		ObsID:         obsID,
		Predicate:     predicate,
		ArgMentionIDs: args,
		Polarity:      polarity,
		Author:        author,
	}
}

func runCLIOnEnv(t *testing.T, env *cliTestEnv, stdin string, args ...string) runResult {
	t.Helper()
	return runCLIOnServer(t, env.baseURL(), stdin, args...)
}

func runCLIOnServer(t *testing.T, serverURL, stdin string, args ...string) runResult {
	t.Helper()
	cmd := NewRootCmd()
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fullArgs := append([]string{"--server", serverURL}, args...)
	cmd.SetArgs(fullArgs)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	executed, err := cmd.ExecuteContextC(ctx)
	if err != nil {
		safe := sanitizeReturnedError(err, executed, cmd, nil)
		_, _ = fmt.Fprintln(&stderr, "erya: "+safe.Error())
		err = safe
	}
	return runResult{err: err, code: ExitCode(err), stdout: stdout.String(), stderr: stderr.String()}
}

func writePayloadFile(t *testing.T, dir, name string, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write payload file: %v", err)
	}
	return path
}

func decodeCLIJSON[T any](t *testing.T, output string) T {
	t.Helper()
	var value T
	if err := json.Unmarshal([]byte(output), &value); err != nil {
		t.Fatalf("decode CLI JSON output: %v output=%q", err, output)
	}
	return value
}

func requireCLIExit(t *testing.T, res runResult, want int) {
	t.Helper()
	if res.code != want {
		t.Fatalf("exit code = %d, want %d; err=%v stdout=%q stderr=%q",
			res.code, want, res.err, res.stdout, res.stderr)
	}
}

func apiCode(err error) string {
	var cliErr *CLIError
	if errors.As(err, &cliErr) && cliErr != nil {
		return cliErr.APICode
	}
	return ""
}

func TestSpaceCLI_FourActEpistemicWorkflow_AndSearch(t *testing.T) {
	env := newCLIEnv(t, true)
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/cases", false)
	createSpace(t, env, admin, "/cases/poi", false)
	seedCLIOntology(t, env)

	act1Seq := fourActIngest(t, env)
	fourActQueryAndRecant(t, env, act1Seq)
	fourActPreviewAndSearch(t, env)
}

func fourActIngest(t *testing.T, env *cliTestEnv) uint64 {
	t.Helper()
	observations := make([]domain.Observation, 0, 4)
	mentions := make([]domain.ScopedMention, 0, 5)
	claims := make([]domain.Claim, 0, 5)
	for _, suffix := range []string{"a", "b", "c", "d"} {
		pid := "person:" + suffix
		obsID := "obs-" + suffix
		observations = append(observations, cliObservation(
			obsID, "/cases/poi", "accident report witness "+suffix, cliAdminPrincipal,
		))
		mentions = append(mentions, cliMention(pid, obsID, "person", "Person "+strings.ToUpper(suffix)))
		claims = append(claims, cliClaim(
			"claim-"+suffix, obsID, "flagged", []string{pid}, domain.PolarityPositive, cliAdminPrincipal,
		))
	}
	mentions = append(mentions, cliMention("event:accident", "obs-a", "event", "Accident A"))
	claims = append(claims, cliClaim(
		"claim-took-part", "obs-a", "took_part",
		[]string{"person:a", "event:accident"}, domain.PolarityPositive, cliAdminPrincipal,
	))
	rule := domain.RuleDef{
		ID:            "rule-vip-from-flagged",
		MangleClause:  "vip(X) :- flagged(X).",
		HeadPredicate: "vip",
		HeadArity:     1,
		Lifecycle:     domain.LifecycleActive,
		OriginSpace:   "/cases/poi",
		Version:       1,
	}
	payload, err := json.Marshal(domain.WriteMutation{
		Observations: observations,
		Mentions:     mentions,
		Claims:       claims,
		Rules:        []domain.RuleDef{rule},
	})
	if err != nil {
		t.Fatalf("marshal Act 1 mutation: %v", err)
	}
	res := runCLIOnEnv(t, env, string(payload),
		"--identity", "user:admin", "--json",
		"space", "mutate", "/cases/poi",
		"--summary", "ingest accident",
		"--file", "-",
	)
	requireCLIExit(t, res, ExitOK)
	applyResp := decodeCLIJSON[space.ApplyMutationResp](t, res.stdout)
	if !applyResp.Accepted || applyResp.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("Act 1 apply response = %+v, want accepted COMMITTED", applyResp)
	}
	if applyResp.Result.Revision == nil || applyResp.Result.Revision.CommittedAtSeq == 0 {
		t.Fatalf("Act 1 revision missing CommittedAtSeq: %+v", applyResp.Result)
	}
	return applyResp.Result.Revision.CommittedAtSeq
}

func fourActQueryAndRecant(t *testing.T, env *cliTestEnv, act1Seq uint64) {
	t.Helper()
	queryLatest := runCLIOnEnv(t, env, "",
		"--identity", "user:admin", "--json",
		"space", "query", "/cases/poi", "--kind", "EVAL_SNAPSHOT",
	)
	requireCLIExit(t, queryLatest, ExitOK)
	latest := decodeCLIJSON[space.QuerySpaceResp](t, queryLatest.stdout)
	if latest.Snapshot == nil {
		t.Fatalf("Act 2 snapshot is nil: %s", queryLatest.stdout)
	}
	for _, suffix := range []string{"a", "b", "c", "d"} {
		status := domain.QueryFactStatus(*latest.Snapshot, "vip", "person:"+suffix).Status
		if status != domain.StatusSupported {
			t.Fatalf("Act 2 derived vip(person:%s) status = %s, want SUPPORTED", suffix, status)
		}
	}

	recant := domain.WriteMutation{Tombstones: []domain.Tombstone{{
		ID:         "tb-obs-d",
		TargetKind: domain.TargetObservation,
		TargetID:   "obs-d",
		Reason:     "witness d recanted",
		Author:     cliAdminPrincipal,
	}}}
	recantRaw, err := json.Marshal(recant)
	if err != nil {
		t.Fatalf("marshal recant mutation: %v", err)
	}
	recantRes := runCLIOnEnv(t, env, string(recantRaw),
		"--identity", "user:admin",
		"space", "mutate", "/cases/poi",
		"--summary", "recant witness d",
		"--file", "-",
	)
	requireCLIExit(t, recantRes, ExitOK)
	if !strings.Contains(recantRes.stdout, "COMMITTED (rev=") {
		t.Fatalf("Act 3 mutate stdout = %q, want COMMITTED output", recantRes.stdout)
	}

	after := runCLIOnEnv(t, env, "",
		"--identity", "user:admin", "--json",
		"space", "query", "/cases/poi", "--kind", "EVAL_SNAPSHOT",
	)
	requireCLIExit(t, after, ExitOK)
	afterResp := decodeCLIJSON[space.QuerySpaceResp](t, after.stdout)
	if afterResp.Snapshot == nil {
		t.Fatalf("Act 3 snapshot is nil: %s", after.stdout)
	}
	for _, suffix := range []string{"a", "b", "c"} {
		status := domain.QueryFactStatus(*afterResp.Snapshot, "vip", "person:"+suffix).Status
		if status != domain.StatusSupported {
			t.Fatalf("Act 3 independent vip(person:%s) status = %s, want SUPPORTED", suffix, status)
		}
	}
	if status := domain.QueryFactStatus(*afterResp.Snapshot, "vip", "person:d").Status; status == domain.StatusSupported {
		t.Fatalf("Act 3 retracted vip(person:d) status = %s, want not SUPPORTED", status)
	}

	historical := runCLIOnEnv(t, env, "",
		"--identity", "user:admin", "--json",
		"space", "query", "/cases/poi", "--kind", "EVAL_SNAPSHOT",
		"--as-of-seq", fmt.Sprintf("%d", act1Seq),
	)
	requireCLIExit(t, historical, ExitOK)
	historicalResp := decodeCLIJSON[space.QuerySpaceResp](t, historical.stdout)
	if historicalResp.Snapshot == nil {
		t.Fatalf("Act 3 historical snapshot is nil: %s", historical.stdout)
	}
	if status := domain.QueryFactStatus(*historicalResp.Snapshot, "vip", "person:d").Status; status != domain.StatusSupported {
		t.Fatalf("Act 3 as-of-seq=%d vip(person:d) status = %s, want SUPPORTED", act1Seq, status)
	}
}

func fourActPreviewAndSearch(t *testing.T, env *cliTestEnv) {
	t.Helper()
	if err := env.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained before preview: %v", err)
	}
	previewRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin", "--json",
		"entity", "preview", "person:a",
	)
	requireCLIExit(t, previewRes, ExitOK)
	preview := decodeCLIJSON[domain.GraphPreviewResp](t, previewRes.stdout)
	if preview.RootEntityID != "person:a" || len(preview.Nodes) == 0 {
		t.Fatalf("preview = %+v, want root person:a with nodes", preview)
	}
	if !graphNodeMentionsSpace(preview.Nodes, "person:a", "/cases/poi") {
		t.Fatalf("preview nodes = %+v, want person:a visible in /cases/poi", preview.Nodes)
	}
	if !graphNodeMentionsSpace(preview.Nodes, "event:accident", "/cases/poi") {
		t.Fatalf("preview related nodes = %+v, want event:accident visible in /cases/poi", preview.Nodes)
	}
	if !graphHasEdge(preview.Edges, "/cases/poi", "person:a", "event:accident", "took_part") {
		t.Fatalf("preview edges = %+v, want person:a took_part event:accident in /cases/poi", preview.Edges)
	}
	if !previewHasFootprint(preview.VisibleFootprints, "/cases/poi") {
		t.Fatalf("preview visible_footprints = %+v, want native /cases/poi footprint", preview.VisibleFootprints)
	}

	processed, _, err := env.indexer.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	if processed == 0 {
		t.Fatal("SyncOnce processed = 0, want > 0")
	}
	searchJSON := runCLIOnEnv(t, env, "",
		"--identity", "user:admin", "--json",
		"search", "accident", "--space", "/cases/poi",
	)
	requireCLIExit(t, searchJSON, ExitOK)
	searchResp := decodeCLIJSON[search.SearchResponse](t, searchJSON.stdout)
	if len(searchResp.Hits) == 0 {
		t.Fatalf("Act 4 search hits = [], want hits in /cases/poi; stdout=%s", searchJSON.stdout)
	}
	for _, hit := range searchResp.Hits {
		if hit.SpacePath != "/cases/poi" {
			t.Fatalf("Act 4 hit space = %q, want /cases/poi", hit.SpacePath)
		}
	}

	searchTable := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"search", "accident", "--space", "/cases/poi",
	)
	requireCLIExit(t, searchTable, ExitOK)
	if !strings.Contains(searchTable.stdout, "SPACE") || !strings.Contains(searchTable.stdout, "/cases/poi") {
		t.Fatalf("Act 4 search table output = %q, want header and space path", searchTable.stdout)
	}
}

func graphNodeMentionsSpace(nodes []domain.GraphNode, entityID, spacePath string) bool {
	for _, node := range nodes {
		if node.EntityID != entityID {
			continue
		}
		for _, visible := range node.VisibleSpaces {
			if visible == spacePath {
				return true
			}
		}
	}
	return false
}

func graphHasEdge(edges []domain.GraphEdge, spacePath, from, to, predicate string) bool {
	for _, edge := range edges {
		if edge.SpacePath == spacePath &&
			edge.FromEntity == from &&
			edge.ToEntity == to &&
			edge.Predicate == predicate {
			return true
		}
	}
	return false
}

func previewHasFootprint(entries []domain.FootprintEntry, spacePath string) bool {
	for _, entry := range entries {
		if entry.SpacePath == spacePath &&
			entry.LinkKind == domain.FootprintNative &&
			entry.EdgeCount > 0 {
			return true
		}
	}
	return false
}

func TestSpaceCLI_ReviewRequired_ApproveRejectAndBotRollback(t *testing.T) {
	env := newCLIEnv(t, false)
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/eng", false)
	seedCLIOntology(t, env)
	setSpaceMode(t, env, admin, "/eng", "REVIEW_REQUIRED")
	setAgentCeiling(t, env, admin, "agent:bot-1", 3, []string{"/eng"})

	agentFlags := []string{
		"--principal-kind", "AGENT",
		"--identity", "agent:bot-1",
		"--on-behalf-of", "user:admin",
		"--batch-id", "b-1",
	}
	pendingReject := queueAgentMutation(t, env, agentFlags, "reject_me", "obs-reject", "claim-reject")
	pendingApprove := queueAgentMutation(t, env, agentFlags, "approved_bot", "obs-approve", "claim-approve")

	rejectRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"space", "review", "/eng", pendingReject,
		"--reject", "--comment", "insufficient evidence",
	)
	requireCLIExit(t, rejectRes, ExitOK)
	if strings.Contains(rejectRes.stdout, "COMMITTED (rev=") {
		t.Fatalf("reject stdout = %q, want non-commit outcome", rejectRes.stdout)
	}

	approveRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"space", "review", "/eng", pendingApprove,
		"--approve", "--comment", "verified",
	)
	requireCLIExit(t, approveRes, ExitOK)
	if !strings.Contains(approveRes.stdout, "COMMITTED (rev=") {
		t.Fatalf("approve stdout = %q, want COMMITTED output", approveRes.stdout)
	}
	rawQuery := runCLIOnEnv(t, env, "",
		"--identity", "user:admin", "--json",
		"space", "query", "/eng", "--kind", "RAW_STATE",
	)
	requireCLIExit(t, rawQuery, ExitOK)
	rawResp := decodeCLIJSON[space.QuerySpaceResp](t, rawQuery.stdout)
	if rawResp.State == nil {
		t.Fatalf("raw state is nil: %s", rawQuery.stdout)
	}
	if got := pendingStatus(rawResp.State.PendingQueue, pendingReject); got != domain.PendingRejected {
		t.Fatalf("rejected pending status = %q, want REJECTED", got)
	}
	if got := pendingStatus(rawResp.State.PendingQueue, pendingApprove); got != domain.PendingApproved {
		t.Fatalf("approved pending status = %q, want APPROVED", got)
	}

	setSpaceMode(t, env, admin, "/eng", "AUTOPILOT")
	autoPayload, err := json.Marshal(domain.WriteMutation{
		Observations: []domain.Observation{
			cliObservation("obs-auto", "/eng", "autopilot evidence", cliBotPrincipal),
		},
		Mentions: []domain.ScopedMention{
			cliMention("person:auto_bot", "obs-auto", "person", "Auto Bot"),
		},
		Claims: []domain.Claim{
			cliClaim("claim-auto", "obs-auto", "flagged",
				[]string{"person:auto_bot"}, domain.PolarityPositive, cliBotPrincipal),
		},
	})
	if err != nil {
		t.Fatalf("marshal autopilot mutation: %v", err)
	}
	autoArgs := append(append([]string{}, agentFlags...),
		"space", "mutate", "/eng", "--summary", "autopilot evidence", "--file", "-",
	)
	autoRes := runCLIOnEnv(t, env, string(autoPayload), autoArgs...)
	requireCLIExit(t, autoRes, ExitOK)
	if !strings.Contains(autoRes.stdout, "COMMITTED (rev=") {
		t.Fatalf("autopilot mutate stdout = %q, want COMMITTED output", autoRes.stdout)
	}

	rollbackRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"space", "rollback-bot", "/eng",
		"--agent", "agent:bot-1",
		"--batch", "b-1",
		"--include-human-approved",
		"--reason", "faulty batch",
	)
	requireCLIExit(t, rollbackRes, ExitOK)
	if !strings.Contains(rollbackRes.stdout, "ROLLBACK (rev=") {
		t.Fatalf("rollback stdout = %q, want ROLLBACK output", rollbackRes.stdout)
	}
	after := runCLIOnEnv(t, env, "",
		"--identity", "user:admin", "--json",
		"space", "query", "/eng", "--kind", "EVAL_SNAPSHOT",
	)
	requireCLIExit(t, after, ExitOK)
	afterResp := decodeCLIJSON[space.QuerySpaceResp](t, after.stdout)
	if afterResp.Snapshot == nil {
		t.Fatalf("post-rollback snapshot is nil: %s", after.stdout)
	}
	for _, who := range []string{"person:approved_bot", "person:auto_bot"} {
		if got := domain.QueryFactStatus(*afterResp.Snapshot, "flagged", who).Status; got == domain.StatusSupported {
			t.Fatalf("post-rollback flagged(%s) status = %s, want rolled back", who, got)
		}
	}
}

func queueAgentMutation(
	t *testing.T,
	env *cliTestEnv,
	agentFlags []string,
	personSuffix, obsID, claimID string,
) string {
	t.Helper()
	entityID := "person:" + personSuffix
	payload, err := json.Marshal(domain.WriteMutation{
		Observations: []domain.Observation{
			cliObservation(obsID, "/eng", "agent evidence "+personSuffix, cliBotPrincipal),
		},
		Mentions: []domain.ScopedMention{
			cliMention(entityID, obsID, "person", "Agent Subject"),
		},
		Claims: []domain.Claim{
			cliClaim(claimID, obsID, "flagged",
				[]string{entityID}, domain.PolarityPositive, cliBotPrincipal),
		},
	})
	if err != nil {
		t.Fatalf("marshal agent mutation: %v", err)
	}
	args := append(append([]string{}, agentFlags...),
		"space", "mutate", "/eng", "--summary", "agent evidence", "--file", "-",
	)
	res := runCLIOnEnv(t, env, string(payload), args...)
	requireCLIExit(t, res, ExitOK)
	if !strings.Contains(res.stdout, "QUEUED_FOR_REVIEW (pending_id=") {
		t.Fatalf("agent mutate stdout = %q, want QUEUED_FOR_REVIEW output", res.stdout)
	}
	return parseQueuedPendingID(t, res.stdout)
}

func parseQueuedPendingID(t *testing.T, stdout string) string {
	t.Helper()
	const marker = "QUEUED_FOR_REVIEW (pending_id="
	idx := strings.Index(stdout, marker)
	if idx < 0 {
		t.Fatalf("stdout %q missing %q", stdout, marker)
	}
	rest := stdout[idx+len(marker):]
	id, _, found := strings.Cut(rest, ")")
	if !found || strings.TrimSpace(id) == "" {
		t.Fatalf("stdout %q has malformed pending id", stdout)
	}
	return strings.TrimSpace(id)
}

func pendingStatus(queue []domain.PendingRevision, pendingID string) domain.PendingStatus {
	for _, pending := range queue {
		if pending.ID == pendingID {
			return pending.Status
		}
	}
	return ""
}

func TestSpaceCLI_RWSymlinkWriteThrough_AndHoist(t *testing.T) {
	env := newCLIEnv(t, false)
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/team-a", false)
	createSpace(t, env, admin, "/team-b", false)
	createSpace(t, env, admin, "/eng", false)
	createSpace(t, env, admin, "/eng/sub", false)
	seedCLIOntology(t, env)
	registerSymlink(t, env, admin, "link-rw", "/team-b", "/team-a", "person:alice", "RW", []string{"public_note"}, 1)

	rwMutation := domain.WriteMutation{
		Observations: []domain.Observation{
			cliObservation("obs-rw", "/team-a", "public note via symlink", cliAdminPrincipal),
		},
		Mentions: []domain.ScopedMention{
			cliMention("person:alice", "obs-rw", "person", "Alice"),
		},
		Claims: []domain.Claim{
			cliClaim("claim-rw", "obs-rw", "public_note",
				[]string{"person:alice", "public-safe"}, domain.PolarityPositive, cliAdminPrincipal),
		},
	}
	rwFile := writePayloadFile(t, t.TempDir(), "rw.json", rwMutation)
	rwRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"space", "mutate", "/team-b",
		"--summary", "rw symlink write through",
		"--via-symlink", "link-rw",
		"--expected-epoch", "1",
		"--file", rwFile,
	)
	requireCLIExit(t, rwRes, ExitOK)
	if !strings.Contains(rwRes.stdout, "COMMITTED (rev=") {
		t.Fatalf("RW mutate stdout = %q, want COMMITTED output", rwRes.stdout)
	}
	hostRawRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin", "--json",
		"space", "query", "/team-a", "--kind", "RAW_STATE",
	)
	requireCLIExit(t, hostRawRes, ExitOK)
	hostRaw := decodeCLIJSON[space.QuerySpaceResp](t, hostRawRes.stdout)
	if hostRaw.State == nil {
		t.Fatalf("host raw state is nil: %s", hostRawRes.stdout)
	}
	if _, ok := hostRaw.State.Ledger.Claims["claim-rw"]; !ok {
		t.Fatalf("host /team-a missing write-through claim-rw: %+v", hostRaw.State.Ledger.Claims)
	}

	baseMutation := domain.WriteMutation{
		Observations: []domain.Observation{
			cliObservation("obs-hoist", "/eng/sub", "client prefers vegetarian", cliAdminPrincipal),
		},
		Mentions: []domain.ScopedMention{
			cliMention("person:zhang", "obs-hoist", "person", "Zhang"),
		},
		Claims: []domain.Claim{
			cliClaim("claim-public", "obs-hoist", "prefers",
				[]string{"person:zhang", "vegetarian"}, domain.PolarityPositive, cliAdminPrincipal),
		},
	}
	mustRawHTTP(t, env, http.MethodPost, "/api/v1/spaces/mutations", admin, map[string]any{
		"space_path": "/eng/sub",
		"summary":    "child evidence",
		"mutation":   baseMutation,
	}, http.StatusOK)
	hoistPayload := domain.HoistEntityReq{
		CanonicalEntityID: "person:zhang",
		GlobalAnchorID:    "anchor:client_zhang",
		SelectedClaimIDs:  []string{"claim-public"},
		Summary:           "hoisted client preference",
	}
	hoistFile := writePayloadFile(t, t.TempDir(), "hoist.json", hoistPayload)
	hoistRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"space", "hoist",
		"--child", "/eng/sub",
		"--ancestor", "/eng",
		"--op-id", "op-1",
		"--file", hoistFile,
	)
	requireCLIExit(t, hoistRes, ExitOK)
	if !strings.Contains(hoistRes.stdout, "COMMITTED (rev=") {
		t.Fatalf("hoist stdout = %q, want COMMITTED output", hoistRes.stdout)
	}
	ancestorRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin", "--json",
		"space", "query", "/eng", "--kind", "RAW_STATE",
	)
	requireCLIExit(t, ancestorRes, ExitOK)
	ancestor := decodeCLIJSON[space.QuerySpaceResp](t, ancestorRes.stdout)
	if ancestor.State == nil {
		t.Fatalf("ancestor raw state is nil: %s", ancestorRes.stdout)
	}
	if !ledgerHasHoistedPrefers(ancestor.State.Ledger.Claims) {
		t.Fatalf("ancestor /eng missing hoisted prefers claim: %+v", ancestor.State.Ledger.Claims)
	}
}

func ledgerHasHoistedPrefers(claims map[string]domain.Claim) bool {
	for _, claim := range claims {
		if claim.Predicate != "prefers" {
			continue
		}
		if len(claim.ArgMentionIDs) == 2 &&
			claim.ArgMentionIDs[0] == "anchor:client_zhang" &&
			claim.ArgMentionIDs[1] == "vegetarian" {
			return true
		}
	}
	return false
}

func TestSpaceMutate_PreservesExactPayloadPathWithTrailingWhitespace(t *testing.T) {
	env := newCLIEnv(t, false)
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/ops", false)
	seedCLIOntology(t, env)
	dir := t.TempDir()
	trimmedPath := filepath.Join(dir, "payload.json")
	exactPath := trimmedPath + "\u00a0"
	writeMutation := func(path, entityID, obsID, claimID string) {
		raw, err := json.Marshal(domain.WriteMutation{
			Observations: []domain.Observation{
				cliObservation(obsID, "/ops", "exact path "+entityID, cliAdminPrincipal),
			},
			Mentions: []domain.ScopedMention{
				cliMention(entityID, obsID, "person", "Person "+entityID),
			},
			Claims: []domain.Claim{
				cliClaim(claimID, obsID, "flagged",
					[]string{entityID}, domain.PolarityPositive, cliAdminPrincipal),
			},
		})
		if err != nil {
			t.Fatalf("marshal mutation: %v", err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatalf("write payload %q: %v", path, err)
		}
	}
	writeMutation(trimmedPath, "person:trimmed", "obs-trimmed", "claim-trimmed")
	writeMutation(exactPath, "person:exact", "obs-exact", "claim-exact")

	res := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"space", "mutate", "/ops",
		"--summary", "exact path payload",
		"--file", exactPath,
	)
	requireCLIExit(t, res, ExitOK)
	queryRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin", "--json",
		"space", "query", "/ops", "--kind", "EVAL_SNAPSHOT",
	)
	requireCLIExit(t, queryRes, ExitOK)
	queryResp := decodeCLIJSON[space.QuerySpaceResp](t, queryRes.stdout)
	if queryResp.Snapshot == nil {
		t.Fatalf("snapshot is nil: %s", queryRes.stdout)
	}
	if got := domain.QueryFactStatus(*queryResp.Snapshot, "flagged", "person:exact").Status; got != domain.StatusSupported {
		t.Fatalf("flagged(person:exact) status = %s, want SUPPORTED", got)
	}
	if got := domain.QueryFactStatus(*queryResp.Snapshot, "flagged", "person:trimmed").Status; got == domain.StatusSupported {
		t.Fatalf("flagged(person:trimmed) status = %s, want trimmed sibling not loaded", got)
	}
}

func TestSpaceMutate_WhitespaceOnlyPayloadFilenameAllowed(t *testing.T) {
	env := newCLIEnv(t, false)
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/ops", false)
	seedCLIOntology(t, env)
	raw, err := json.Marshal(domain.WriteMutation{
		Observations: []domain.Observation{
			cliObservation("obs-space-name", "/ops", "whitespace filename", cliAdminPrincipal),
		},
		Mentions: []domain.ScopedMention{
			cliMention("person:space-name", "obs-space-name", "person", "Person space-name"),
		},
		Claims: []domain.Claim{
			cliClaim("claim-space-name", "obs-space-name", "flagged",
				[]string{"person:space-name"}, domain.PolarityPositive, cliAdminPrincipal),
		},
	})
	if err != nil {
		t.Fatalf("marshal mutation: %v", err)
	}
	t.Chdir(t.TempDir())
	path := "\u00a0"
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write payload %q: %v", path, err)
	}
	res := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"space", "mutate", "/ops",
		"--summary", "whitespace-only filename",
		"--file", path,
	)
	requireCLIExit(t, res, ExitOK)
}

func TestSpaceMutate_InvalidJSONSurroundingWhitespace_LocalExitUsageZeroRequests(t *testing.T) {
	env := setupCountingCase(t)
	raw, err := json.Marshal(domain.WriteMutation{
		Observations: []domain.Observation{
			cliObservation("obs-nbsp", "/ops", "invalid surrounding whitespace", cliAdminPrincipal),
		},
		Mentions: []domain.ScopedMention{
			cliMention("person:nbsp", "obs-nbsp", "person", "Person nbsp"),
		},
		Claims: []domain.Claim{
			cliClaim("claim-nbsp", "obs-nbsp", "flagged",
				[]string{"person:nbsp"}, domain.PolarityPositive, cliAdminPrincipal),
		},
	})
	if err != nil {
		t.Fatalf("marshal mutation: %v", err)
	}
	cases := []struct {
		name    string
		payload string
	}{
		{name: "leading", payload: "\u00a0" + string(raw)},
		{name: "trailing", payload: string(raw) + "\u00a0"},
		{name: "both", payload: "\u00a0" + string(raw) + "\u00a0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "payload.json")
			if err := os.WriteFile(path, []byte(tc.payload), 0o600); err != nil {
				t.Fatalf("write payload: %v", err)
			}
			res := runCLIOnEnv(t, env, "",
				"--identity", "user:admin",
				"space", "mutate", "/ops",
				"--summary", "invalid JSON whitespace",
				"--file", path,
			)
			requireCLIExit(t, res, ExitUsage)
			if res.stdout != "" {
				t.Fatalf("stdout = %q, want empty", res.stdout)
			}
			if env.hits == nil || env.hits.Load() != 0 {
				t.Fatalf("invalid JSON whitespace issued network requests, want 0")
			}
		})
	}
}

func TestSpaceMutate_InvalidUTF8Payload_LocalExitUsageZeroRequests(t *testing.T) {
	env := setupCountingCase(t)
	raw, err := json.Marshal(domain.WriteMutation{
		Observations: []domain.Observation{
			cliObservation("obs-invalid-utf8", "/ops", "café", cliAdminPrincipal),
		},
		Mentions: []domain.ScopedMention{
			cliMention("person:invalid-utf8", "obs-invalid-utf8", "person", "Person invalid utf8"),
		},
		Claims: []domain.Claim{
			cliClaim("claim-invalid-utf8", "obs-invalid-utf8", "flagged",
				[]string{"person:invalid-utf8"}, domain.PolarityPositive, cliAdminPrincipal),
		},
	})
	if err != nil {
		t.Fatalf("marshal mutation: %v", err)
	}
	invalid := bytes.Replace(raw, []byte("café"), []byte{'c', 'a', 'f', 0xe9}, 1)
	if bytes.Equal(invalid, raw) {
		t.Fatal("failed to inject invalid UTF-8 byte into payload")
	}
	path := filepath.Join(t.TempDir(), "payload.json")
	if err := os.WriteFile(path, invalid, 0o600); err != nil {
		t.Fatalf("write payload: %v", err)
	}
	res := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"space", "mutate", "/ops",
		"--summary", "invalid UTF-8 payload",
		"--file", path,
	)
	requireCLIExit(t, res, ExitUsage)
	if res.stdout != "" {
		t.Fatalf("stdout = %q, want empty", res.stdout)
	}
	if env.hits == nil || env.hits.Load() != 0 {
		t.Fatalf("invalid UTF-8 payload issued network requests, want 0")
	}
}

func TestSpaceMutate_InvalidJSONOrMissingFile_ReturnsExitUsage(t *testing.T) {
	env := newCLIEnv(t, false)
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.json")
	badJSON := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badJSON, []byte("{not-json"), 0o600); err != nil {
		t.Fatalf("write bad JSON: %v", err)
	}
	emptyObject := writePayloadFile(t, dir, "empty-object.json", map[string]any{})
	cases := []struct {
		name string
		args []string
	}{
		{
			name: "missing file",
			args: []string{
				"--identity", "user:admin", "space", "mutate", "/ops",
				"--summary", "ok", "--file", missing,
			},
		},
		{
			name: "invalid JSON",
			args: []string{
				"--identity", "user:admin", "space", "mutate", "/ops",
				"--summary", "ok", "--file", badJSON,
			},
		},
		{
			name: "blank summary",
			args: []string{
				"--identity", "user:admin", "space", "mutate", "/ops",
				"--summary", "   ", "--file", emptyObject,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := runCLIOnEnv(t, env, "", tc.args...)
			requireCLIExit(t, res, ExitUsage)
			if res.stdout != "" {
				t.Fatalf("stdout = %q, want empty", res.stdout)
			}
		})
	}
}

func TestSpaceReview_BlankCommentOrMissingDecision_ReturnsExitUsage(t *testing.T) {
	env := newCLIEnv(t, false)
	cases := []struct {
		name string
		args []string
	}{
		{
			name: "blank comment",
			args: []string{
				"--identity", "user:admin", "space", "review", "/ops", "p-1",
				"--approve", "--comment", "   ",
			},
		},
		{
			name: "missing decision",
			args: []string{
				"--identity", "user:admin", "space", "review", "/ops", "p-1",
				"--comment", "ok",
			},
		},
		{
			name: "both decisions",
			args: []string{
				"--identity", "user:admin", "space", "review", "/ops", "p-1",
				"--approve", "--reject", "--comment", "ok",
			},
		},
		{
			name: "both decisions with explicit false",
			args: []string{
				"--identity", "user:admin", "space", "review", "/ops", "p-1",
				"--approve=true", "--reject=false", "--comment", "ok",
			},
		},
		{
			name: "approve explicitly false",
			args: []string{
				"--identity", "user:admin", "space", "review", "/ops", "p-1",
				"--approve=false", "--comment", "ok",
			},
		},
		{
			name: "reject explicitly false",
			args: []string{
				"--identity", "user:admin", "space", "review", "/ops", "p-1",
				"--reject=false", "--comment", "ok",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := runCLIOnEnv(t, env, "", tc.args...)
			requireCLIExit(t, res, ExitUsage)
		})
	}
}

func TestSpaceReview_DecisionFlagCollision_LeavesPendingUnchanged(t *testing.T) {
	var hits atomic.Int64
	env := newCLIEnvWithHandlerWrap(t, nil, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			next.ServeHTTP(w, r)
		})
	})
	env.hits = &hits
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/eng", false)
	seedCLIOntology(t, env)
	setSpaceMode(t, env, admin, "/eng", "REVIEW_REQUIRED")
	setAgentCeiling(t, env, admin, "agent:bot-1", 3, []string{"/eng"})
	agentFlags := []string{
		"--principal-kind", "AGENT",
		"--identity", "agent:bot-1",
		"--on-behalf-of", "user:admin",
		"--batch-id", "b-1",
	}
	pendingID := queueAgentMutation(t, env, agentFlags, "guard_me", "obs-guard", "claim-guard")
	hits.Store(0)
	cases := []struct {
		name  string
		flags []string
	}{
		{name: "both with explicit false", flags: []string{"--approve=true", "--reject=false"}},
		{name: "approve explicitly false", flags: []string{"--approve=false"}},
		{name: "reject explicitly false", flags: []string{"--reject=false"}},
	}
	for _, tc := range cases {
		args := []string{"--identity", "user:admin", "space", "review", "/eng", pendingID}
		args = append(args, tc.flags...)
		args = append(args, "--comment", "ambiguous")
		res := runCLIOnEnv(t, env, "", args...)
		requireCLIExit(t, res, ExitUsage)
		if res.stdout != "" {
			t.Fatalf("%s stdout = %q, want empty", tc.name, res.stdout)
		}
		if got := hits.Load(); got != 0 {
			t.Fatalf("%s issued %d network requests, want 0", tc.name, got)
		}
	}
	rawRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin", "--json",
		"space", "query", "/eng", "--kind", "RAW_STATE",
	)
	requireCLIExit(t, rawRes, ExitOK)
	rawResp := decodeCLIJSON[space.QuerySpaceResp](t, rawRes.stdout)
	if rawResp.State == nil {
		t.Fatalf("raw state is nil: %s", rawRes.stdout)
	}
	if got := pendingStatus(rawResp.State.PendingQueue, pendingID); got != domain.PendingQueued {
		t.Fatalf("pending status after ambiguous flags = %q, want PENDING", got)
	}
}

func TestSpaceQuery_InvalidKind_ReturnsExitUsage(t *testing.T) {
	env := newCLIEnv(t, false)
	res := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"space", "query", "/ops", "--kind", "DROP_TABLE",
	)
	requireCLIExit(t, res, ExitUsage)
}

func TestSpaceQuery_RevisionDiffRequiresPositiveToRev_LocalExitUsageZeroRequests(t *testing.T) {
	cases := []struct {
		name  string
		extra []string
	}{
		{name: "omitted"},
		{name: "explicit zero", extra: []string{"--to-rev", "0"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := setupCountingCase(t)
			args := []string{
				"--identity", "user:admin",
				"space", "query", "/ops", "--kind", "REVISION_DIFF",
			}
			args = append(args, tc.extra...)
			res := runCLIOnEnv(t, env, "", args...)
			requireCLIExit(t, res, ExitUsage)
			if res.stdout != "" {
				t.Fatalf("stdout = %q, want empty", res.stdout)
			}
			if env.hits == nil || env.hits.Load() != 0 {
				t.Fatalf("missing destination issued network requests, want 0")
			}
		})
	}
}

func TestSpaceQuery_ReplayRuleRequiresRuleFile_LocalExitUsageZeroRequests(t *testing.T) {
	cases := []struct {
		name  string
		extra []string
	}{
		{name: "omitted"},
		{name: "explicitly blank", extra: []string{"--rule-file="}},
		{name: "whitespace only", extra: []string{"--rule-file", "   "}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := setupCountingCase(t)
			args := []string{
				"--identity", "user:admin",
				"space", "query", "/ops", "--kind", "REPLAY_RULE",
			}
			args = append(args, tc.extra...)
			res := runCLIOnEnv(t, env, "", args...)
			requireCLIExit(t, res, ExitUsage)
			if res.stdout != "" {
				t.Fatalf("stdout = %q, want empty", res.stdout)
			}
			if env.hits == nil || env.hits.Load() != 0 {
				t.Fatalf("missing rule-file issued network requests, want 0")
			}
		})
	}
}

func TestSpaceCLI_QueryTextModes_RenderDiffAndReplayReport(t *testing.T) {
	env := newCLIEnv(t, false)
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/cases", false)
	createSpace(t, env, admin, "/cases/poi", false)
	seedCLIOntology(t, env)
	rev1 := applyCLINamedMutation(t, env, "obs-a", "person:a", "claim-a")
	rev2 := applyCLINamedMutation(t, env, "obs-b", "person:b", "claim-b")

	diffRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"space", "query", "/cases/poi", "--kind", "REVISION_DIFF",
		"--from-rev", fmt.Sprintf("%d", rev1),
		"--to-rev", fmt.Sprintf("%d", rev2),
	)
	requireCLIExit(t, diffRes, ExitOK)
	wantDiff := []string{
		"REVISION_DIFF",
		fmt.Sprintf("from_rev=%d", rev1),
		fmt.Sprintf("to_rev=%d", rev2),
		domain.CanonicalFactKey("flagged", []string{"person:b"}),
		"SUPPORTED",
	}
	for _, want := range wantDiff {
		if !strings.Contains(diffRes.stdout, want) {
			t.Fatalf("REVISION_DIFF text output = %q, want %q", diffRes.stdout, want)
		}
	}

	baselineRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"space", "query", "/cases/poi", "--kind", "REVISION_DIFF",
		"--from-rev", "0",
		"--to-rev", fmt.Sprintf("%d", rev1),
	)
	requireCLIExit(t, baselineRes, ExitOK)
	for _, want := range []string{
		"REVISION_DIFF",
		"from_rev=0",
		fmt.Sprintf("to_rev=%d", rev1),
		domain.CanonicalFactKey("flagged", []string{"person:a"}),
	} {
		if !strings.Contains(baselineRes.stdout, want) {
			t.Fatalf("baseline REVISION_DIFF output = %q, want %q", baselineRes.stdout, want)
		}
	}

	ruleFile := writePayloadFile(t, t.TempDir(), "candidate.json", domain.RuleDef{
		ID:            "candidate-danger",
		MangleClause:  "danger(X) :- flagged(X).",
		HeadPredicate: "danger",
		HeadArity:     1,
		Lifecycle:     domain.LifecycleActive,
		OriginSpace:   "/cases/poi",
		Version:       1,
	})
	replayRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"space", "query", "/cases/poi", "--kind", "REPLAY_RULE",
		"--rule-file", ruleFile,
	)
	requireCLIExit(t, replayRes, ExitOK)
	wantReplay := []string{
		"REPLAY_RULE",
		"newly_derived=2",
		domain.CanonicalFactKey("danger", []string{"person:a"}),
		domain.CanonicalFactKey("danger", []string{"person:b"}),
	}
	for _, want := range wantReplay {
		if !strings.Contains(replayRes.stdout, want) {
			t.Fatalf("REPLAY_RULE text output = %q, want %q", replayRes.stdout, want)
		}
	}
}

func applyCLINamedMutation(
	t *testing.T,
	env *cliTestEnv,
	obsID, entityID, claimID string,
) uint64 {
	t.Helper()
	payload, err := json.Marshal(domain.WriteMutation{
		Observations: []domain.Observation{
			cliObservation(obsID, "/cases/poi", "evidence "+entityID, cliAdminPrincipal),
		},
		Mentions: []domain.ScopedMention{
			cliMention(entityID, obsID, "person", "Person "+entityID),
		},
		Claims: []domain.Claim{
			cliClaim(claimID, obsID, "flagged",
				[]string{entityID}, domain.PolarityPositive, cliAdminPrincipal),
		},
	})
	if err != nil {
		t.Fatalf("marshal mutation: %v", err)
	}
	res := runCLIOnEnv(t, env, string(payload),
		"--identity", "user:admin", "--json",
		"space", "mutate", "/cases/poi",
		"--summary", "evidence "+entityID,
		"--file", "-",
	)
	requireCLIExit(t, res, ExitOK)
	resp := decodeCLIJSON[space.ApplyMutationResp](t, res.stdout)
	if !resp.Accepted || resp.Result.Revision == nil {
		t.Fatalf("mutation response = %+v, want accepted revision", resp)
	}
	return resp.Result.Revision.RevID
}

func TestSearch_ReservedBaseQueryRejectedAndGatewayQueryRetained(t *testing.T) {
	requests := make(chan string, 8)
	env := newCLIEnvWithHandlerWrap(t,
		func(base search.ProjectionBackend) search.ProjectionBackend { return base },
		func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == searchPath {
					requests <- r.URL.RawQuery
				}
				next.ServeHTTP(w, r)
			})
		})
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/cases", false)
	createSpace(t, env, admin, "/cases/inject", false)
	okRes := runCLIOnServer(t, env.baseURL()+"?tenant=acme", "",
		"--identity", "user:admin", "--json",
		"search", "safe", "--space", "/cases/inject", "--limit", "5", "--kind", "TERM",
	)
	requireCLIExit(t, okRes, ExitOK)
	rawQuery := awaitRequestQuery(t, requests)
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		t.Fatalf("ParseQuery(%q): %v", rawQuery, err)
	}
	wantValues := map[string]string{
		"tenant": "acme",
		"q":      "safe",
		"space":  "/cases/inject",
		"limit":  "5",
		"kind":   "TERM",
	}
	for key, want := range wantValues {
		if got := values.Get(key); got != want {
			t.Fatalf("query %s = %q, want %q; raw=%q", key, got, want, rawQuery)
		}
	}

	cases := []struct {
		name      string
		baseQuery string
		extra     []string
	}{
		{
			name:      "space collision",
			baseQuery: "?space=/cases/inject&tenant=acme",
			extra:     []string{"--space", "/cases/inject"},
		},
		{
			name:      "limit collision",
			baseQuery: "?limit=1&tenant=acme",
			extra:     []string{"--limit", "5"},
		},
		{
			name:      "kind collision",
			baseQuery: "?kind=TERM&tenant=acme",
			extra:     []string{"--kind", "OBSERVATION"},
		},
		{
			name:      "query collision",
			baseQuery: "?q=stale&tenant=acme",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"--identity", "user:admin", "--json", "search", "safe"}
			args = append(args, tc.extra...)
			res := runCLIOnServer(t, env.baseURL()+tc.baseQuery, "", args...)
			requireCLIExit(t, res, ExitUsage)
			if res.stdout != "" {
				t.Fatalf("stdout = %q, want empty", res.stdout)
			}
			select {
			case query := <-requests:
				t.Fatalf("%s reached server with query %q", tc.name, query)
			default:
			}
		})
	}
}

func awaitRequestQuery(t *testing.T, requests <-chan string) string {
	t.Helper()
	select {
	case query := <-requests:
		return query
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive request")
		return ""
	}
}

func TestSearch_BlankQueryOrNegativeLimitOrUnknownKind_ReturnsExitUsage(t *testing.T) {
	env := newCLIEnv(t, false)
	cases := []struct {
		name string
		args []string
	}{
		{
			name: "blank query",
			args: []string{"--identity", "user:admin", "search", "   "},
		},
		{
			name: "negative limit",
			args: []string{"--identity", "user:admin", "search", "foo", "--limit", "-5"},
		},
		{
			name: "unknown kind",
			args: []string{"--identity", "user:admin", "search", "foo", "--kind", "SECRET"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := runCLIOnEnv(t, env, "", tc.args...)
			requireCLIExit(t, res, ExitUsage)
		})
	}
}

func TestSearch_BackendUnavailable_ReturnsExitGeneral(t *testing.T) {
	env := newCLIEnv(t, false)
	res := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"search", "foo",
	)
	requireCLIExit(t, res, ExitGeneral)
	if !strings.Contains(res.stderr, "SEARCH_UNAVAILABLE") {
		t.Fatalf("stderr = %q, want SEARCH_UNAVAILABLE", res.stderr)
	}
	if res.stdout != "" {
		t.Fatalf("stdout = %q, want empty", res.stdout)
	}
}

type cliAttempt struct {
	res     runResult
	want    int
	wantAPI string
}

func TestSpaceSearchCLI_Adversarial(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(t *testing.T) *cliTestEnv
		run    func(t *testing.T, env *cliTestEnv) []cliAttempt
		verify func(t *testing.T, env *cliTestEnv, attempts []cliAttempt)
	}{
		{
			name:  "vault_fence_zero_leakage_preview_and_search",
			setup: setupVaultFenceCase,
			run: func(t *testing.T, env *cliTestEnv) []cliAttempt {
				preview := runCLIOnEnv(t, env, "",
					"--identity", "user:bob", "--json",
					"entity", "preview", "person:secret_only",
				)
				searchRes := runCLIOnEnv(t, env, "",
					"--identity", "user:bob", "--json",
					"search", "secret-codeword-999",
				)
				return []cliAttempt{
					{res: preview, want: ExitNotFound, wantAPI: "ENTITY_NOT_FOUND"},
					{res: searchRes, want: ExitOK},
				}
			},
			verify: verifyVaultFenceZeroLeak,
		},
		{
			name:  "bot_cannot_review_or_rollback",
			setup: setupGovernanceOnlyCase,
			run: func(t *testing.T, env *cliTestEnv) []cliAttempt {
				agentFlags := []string{
					"--principal-kind", "AGENT",
					"--identity", "agent:bot-1",
					"--on-behalf-of", "user:admin",
					"--batch-id", "b-1",
				}
				reviewArgs := append(append([]string{}, agentFlags...),
					"space", "review", "/ops", "p-1", "--approve", "--comment", "not allowed")
				rollbackArgs := append(append([]string{}, agentFlags...),
					"space", "rollback-bot", "/ops",
					"--agent", "agent:bot-1", "--batch", "b-1", "--reason", "not allowed")
				return []cliAttempt{
					{res: runCLIOnEnv(t, env, "", reviewArgs...), want: ExitAuth, wantAPI: "GOVERNANCE_HUMAN_ONLY"},
					{res: runCLIOnEnv(t, env, "", rollbackArgs...), want: ExitAuth, wantAPI: "GOVERNANCE_HUMAN_ONLY"},
				}
			},
		},
		{
			name:  "ro_symlink_write_through_refused",
			setup: setupROLinkCase,
			run: func(t *testing.T, env *cliTestEnv) []cliAttempt {
				res := runCLIOnEnv(t, env, "{}",
					"--identity", "user:admin",
					"space", "mutate", "/overseas/ro",
					"--summary", "write through ro",
					"--via-symlink", "link-ro",
					"--expected-epoch", "1",
					"--file", "-",
				)
				return []cliAttempt{{res: res, want: ExitAuth, wantAPI: "SYMLINK_READ_ONLY"}}
			},
		},
		{
			name:  "stale_symlink_epoch_conflict",
			setup: setupRWLinkCase,
			run: func(t *testing.T, env *cliTestEnv) []cliAttempt {
				res := runCLIOnEnv(t, env, "{}",
					"--identity", "user:admin",
					"space", "mutate", "/via",
					"--summary", "stale epoch write",
					"--via-symlink", "link-rw",
					"--expected-epoch", "999",
					"--file", "-",
				)
				return []cliAttempt{{res: res, want: ExitConflict, wantAPI: "STALE_EPOCH"}}
			},
		},
		{
			name:  "downward_hoist_demotion_forbidden",
			setup: setupHoistCase,
			run: func(t *testing.T, env *cliTestEnv) []cliAttempt {
				hoistFile := writePayloadFile(t, t.TempDir(), "bad-hoist.json", domain.HoistEntityReq{
					CanonicalEntityID: "person:zhang",
					GlobalAnchorID:    "anchor:client_zhang",
					SelectedClaimIDs:  []string{"claim-public"},
					Summary:           "downward hoist",
				})
				res := runCLIOnEnv(t, env, "",
					"--identity", "user:admin",
					"space", "hoist",
					"--child", "/eng",
					"--ancestor", "/eng/sub",
					"--op-id", "bad-op",
					"--file", hoistFile,
				)
				return []cliAttempt{{res: res, want: ExitAuth, wantAPI: "DEMOTION_FORBIDDEN"}}
			},
		},
		{
			name:  "oversized_payload_file_rejected_locally",
			setup: setupCountingCase,
			run: func(t *testing.T, env *cliTestEnv) []cliAttempt {
				bigPath := filepath.Join(t.TempDir(), "oversized.json")
				payload := `{"blob":"` + strings.Repeat("a", maxPayloadBytes) + `"}`
				if err := os.WriteFile(bigPath, []byte(payload), 0o600); err != nil {
					t.Fatalf("write oversized payload: %v", err)
				}
				res := runCLIOnEnv(t, env, "",
					"--identity", "user:admin",
					"space", "mutate", "/ops",
					"--summary", "oversized",
					"--file", bigPath,
				)
				return []cliAttempt{{res: res, want: ExitUsage}}
			},
			verify: func(t *testing.T, env *cliTestEnv, _ []cliAttempt) {
				if env.hits == nil || env.hits.Load() != 0 {
					t.Fatalf("oversized payload issued %d network requests, want 0", env.hits.Load())
				}
			},
		},
		{
			name:  "review_pending_id_path_traversal_escaped",
			setup: setupHoistCase,
			run: func(t *testing.T, env *cliTestEnv) []cliAttempt {
				res := runCLIOnEnv(t, env, "",
					"--identity", "user:admin",
					"space", "review", "/ops", "../../rollback-bot",
					"--approve", "--comment", "traversal probe",
				)
				return []cliAttempt{{res: res, want: ExitNotFound, wantAPI: "PENDING_NOT_FOUND"}}
			},
			verify: func(t *testing.T, env *cliTestEnv, attempts []cliAttempt) {
				if strings.Contains(attempts[0].res.stdout, "ROLLBACK") ||
					strings.Contains(attempts[0].res.stdout, "COMMITTED") {
					t.Fatalf("traversal response = %q, want non-success route", attempts[0].res.stdout)
				}
				status, raw := env.do(t, http.MethodPost, "/api/v1/spaces/query",
					userHeaders("user:admin"),
					map[string]any{"space_path": "/ops", "kind": "RAW_STATE"})
				if status != http.StatusOK {
					t.Fatalf("raw state status = %d body=%s", status, raw)
				}
				var queryResp space.QuerySpaceResp
				if err := json.Unmarshal(raw, &queryResp); err != nil {
					t.Fatalf("decode raw state: %v", err)
				}
				if queryResp.State == nil || len(queryResp.State.Revisions) != 0 {
					t.Fatalf("traversal rollback-misroute state = %+v, want zero revisions", queryResp.State)
				}
			},
		},
		{
			name:  "search_query_parameter_injection_safe",
			setup: setupInjectionCase,
			run: func(t *testing.T, env *cliTestEnv) []cliAttempt {
				res := runCLIOnEnv(t, env, "",
					"--identity", "user:bob", "--json",
					"search", "foo&space=/vault&limit=999",
				)
				return []cliAttempt{{res: res, want: ExitOK}}
			},
			verify: verifyInjectionSafe,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := tc.setup(t)
			attempts := tc.run(t, env)
			for idx, attempt := range attempts {
				if attempt.res.code != attempt.want {
					t.Fatalf("attempt %d exit = %d, want %d; err=%v stdout=%q stderr=%q",
						idx, attempt.res.code, attempt.want,
						attempt.res.err, attempt.res.stdout, attempt.res.stderr)
				}
				if attempt.wantAPI != "" {
					if got := apiCode(attempt.res.err); got != attempt.wantAPI {
						t.Fatalf("attempt %d API code = %q, want %q; err=%v",
							idx, got, attempt.wantAPI, attempt.res.err)
					}
				}
			}
			if tc.verify != nil {
				tc.verify(t, env, attempts)
			}
		})
	}
}

func setupVaultFenceCase(t *testing.T) *cliTestEnv {
	t.Helper()
	env := newCLIEnv(t, true)
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/vault", true)
	seedCLIOntology(t, env)
	grantPermission(t, env, admin, "/vault", "user:admin", 7)
	grantPermission(t, env, admin, "/", "user:bob", 3)
	mustRawHTTP(t, env, http.MethodPost, "/api/v1/spaces/mutations", admin, map[string]any{
		"space_path": "/vault",
		"summary":    "vault secret",
		"mutation": domain.WriteMutation{
			Observations: []domain.Observation{
				cliObservation("obs-secret", "/vault", "secret-codeword-999", cliAdminPrincipal),
			},
			Mentions: []domain.ScopedMention{
				cliMention("person:secret_only", "obs-secret", "person", "Secret Only"),
			},
			Claims: []domain.Claim{
				cliClaim("claim-secret", "obs-secret", "flagged",
					[]string{"person:secret_only"}, domain.PolarityPositive, cliAdminPrincipal),
			},
		},
	}, http.StatusOK)
	if err := env.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
	if _, _, err := env.indexer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	return env
}

func verifyVaultFenceZeroLeak(t *testing.T, _ *cliTestEnv, attempts []cliAttempt) {
	t.Helper()
	preview := attempts[0].res
	searchRes := attempts[1].res
	if strings.Contains(preview.err.Error(), "restricted_refs") ||
		strings.Contains(preview.stdout, "restricted_refs") ||
		strings.Contains(preview.stderr, "restricted_refs") {
		t.Fatalf("preview leaked restricted_refs: stdout=%q stderr=%q", preview.stdout, preview.stderr)
	}
	for _, output := range []string{preview.stdout, preview.stderr, searchRes.stdout, searchRes.stderr} {
		if strings.Contains(output, "secret-codeword-999") || strings.Contains(output, "/vault") {
			t.Fatalf("vault output leaked fenced secret: %q", output)
		}
	}
	searchResp := decodeCLIJSON[search.SearchResponse](t, searchRes.stdout)
	if len(searchResp.Hits) != 0 {
		t.Fatalf("vault fenced search hits = %+v, want empty", searchResp.Hits)
	}
}

func setupGovernanceOnlyCase(t *testing.T) *cliTestEnv {
	t.Helper()
	env := newCLIEnv(t, false)
	createSpace(t, env, userHeaders("user:admin"), "/ops", false)
	return env
}

func setupROLinkCase(t *testing.T) *cliTestEnv {
	t.Helper()
	env := newCLIEnv(t, false)
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/china", false)
	createSpace(t, env, admin, "/china/other", false)
	createSpace(t, env, admin, "/overseas", false)
	createSpace(t, env, admin, "/overseas/ro", false)
	seedCLIOntology(t, env)
	registerSymlink(t, env, admin, "link-ro", "/overseas/ro", "/china/other", "person:other", "RO", nil, 1)
	return env
}

func setupRWLinkCase(t *testing.T) *cliTestEnv {
	t.Helper()
	env := newCLIEnv(t, false)
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/host", false)
	createSpace(t, env, admin, "/via", false)
	seedCLIOntology(t, env)
	registerSymlink(t, env, admin, "link-rw", "/via", "/host", "person:alice", "RW", []string{"public_note"}, 1)
	return env
}

func setupHoistCase(t *testing.T) *cliTestEnv {
	t.Helper()
	env := newCLIEnv(t, false)
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/eng", false)
	createSpace(t, env, admin, "/eng/sub", false)
	createSpace(t, env, admin, "/ops", false)
	seedCLIOntology(t, env)
	return env
}

func setupCountingCase(t *testing.T) *cliTestEnv {
	t.Helper()
	var hits atomic.Int64
	env := newCLIEnvWithHandlerWrap(t, nil, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			next.ServeHTTP(w, r)
		})
	})
	env.hits = &hits
	return env
}

func setupInjectionCase(t *testing.T) *cliTestEnv {
	t.Helper()
	env := newRecordingCLIEnv(t, []search.SearchHit{
		{
			DocID:     "doc-safe",
			SpacePath: "/cases/inject",
			Kind:      search.DocObservation,
			Title:     "safe-hit",
			Snippet:   "safe-hit",
		},
		{
			DocID:     "doc-vault",
			SpacePath: "/vault",
			Kind:      search.DocObservation,
			Title:     "vault-leak-secret",
			Snippet:   "vault-leak-secret",
		},
	})
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/cases", false)
	createSpace(t, env, admin, "/cases/inject", false)
	createSpace(t, env, admin, "/vault", true)
	grantPermission(t, env, admin, "/vault", "user:admin", 7)
	grantPermission(t, env, admin, "/", "user:bob", 3)
	return env
}

func verifyInjectionSafe(t *testing.T, env *cliTestEnv, attempts []cliAttempt) {
	t.Helper()
	res := attempts[0].res
	if strings.Contains(res.stdout, "vault-leak-secret") || strings.Contains(res.stdout, "/vault") {
		t.Fatalf("search output bypassed vault fence: %q", res.stdout)
	}
	searchResp := decodeCLIJSON[search.SearchResponse](t, res.stdout)
	if len(searchResp.Hits) != 1 || searchResp.Hits[0].SpacePath != "/cases/inject" {
		t.Fatalf("search hits = %+v, want only /cases/inject", searchResp.Hits)
	}
	select {
	case query := <-env.recorded:
		if query.Query != "foo&space=/vault&limit=999" {
			t.Fatalf("recorded query = %q, want literal escaped query", query.Query)
		}
		if query.SpacePrefix != "" {
			t.Fatalf("recorded space prefix = %q, want empty (no parameter injection)", query.SpacePrefix)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("search backend did not receive query")
	}
}
