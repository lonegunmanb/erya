package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lonegunmanb/sofa/nib/model"
	"github.com/lonegunmanb/sofa/nib/worker/executor"

	harnessruntime "github.com/lonegunmanb/sofa/nib/harness/runtime"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	testExecutorOverlayID = "ov_000000000001"
	testExecutorToken     = "erya_dlg_stage9_slice108_test"
)

// ---- fixtures ----

func executorTestSpec() IngestTaskSpec {
	return IngestTaskSpec{
		TaskID:          "task:slice108",
		SpacePath:       "/research",
		BatchTitle:      "Quarterly report",
		Mode:            IngestModeSingleDoc,
		Sources:         []IngestSource{{SourceID: "src-a", BlobID: "blob-a", Filename: "a.md"}},
		AuthorPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:author"},
		OwnerUserID:     "user:author",
		IdempotencyKey:  "ingest:task:slice108",
	}
}

func executorTestOntology() domain.OntologyLayer {
	return domain.OntologyLayer{
		Terms: map[string]domain.TermDef{
			"entity":  kindTerm("entity"),
			"revenue": predTerm("revenue", roleDef("subject", "entity"), roleDef("amount", "string")),
		},
		Rules:      map[string]domain.RuleDef{},
		Principles: map[string]domain.PrincipleCard{},
	}
}

func executorTestCatalog() domain.CatalogState {
	return catalogWith([]string{"/research"}, map[string]domain.EntityMeta{
		"entity:x": {OwnerSpacePath: "/research"},
	})
}

func executorBaseIR(withProposedTerm bool) ExtractionIR {
	ir := ExtractionIR{
		Sources: []ExtractedSource{{SourceID: "src-a", BlobID: "blob-a", Excerpt: "Acme revenue is 10"}},
		Entities: []ExtractedEntity{
			{Action: "APPEND_EXISTING", EntityID: "entity:x"},
			{Action: "AMBIGUOUS_MENTION", SurfaceText: "Acme", SourceRef: "src-a", PossiblySameTargets: []string{"entity:x"}},
		},
		Claims: []ExtractedClaim{{
			Predicate: "revenue",
			Args:      []ExtractedArg{{EntityID: "entity:x"}, {Scalar: "10"}},
			Polarity:  "SUPPORT",
			SourceRef: "src-a",
			Excerpt:   "Acme revenue is 10",
		}},
	}
	if withProposedTerm {
		ir.ProposedTerms = []domain.TermDef{{
			Name:        "revenue_legacy",
			Kind:        domain.TermPredicate,
			Roles:       []domain.RoleDef{{Name: "subject", EntityKind: "entity"}},
			Lifecycle:   domain.LifecycleActive,
			OriginSpace: "/research",
			Version:     1,
		}}
	}
	return ir
}

func mustIRJSON(t *testing.T, ir ExtractionIR) string {
	t.Helper()
	raw, err := json.Marshal(ir)
	if err != nil {
		t.Fatalf("marshal IR: %v", err)
	}
	return string(raw)
}

func executorTestBaseWikis() map[string]BaseWikiSnapshot {
	return map[string]BaseWikiSnapshot{
		"entity:x": {EntityID: "entity:x", BaseVersion: 1, ContentMarkdown: "# X\n\nExisting entity.\n"},
	}
}

func executorExpectedCompile(t *testing.T, spec IngestTaskSpec, ir ExtractionIR) IngestCompileResult {
	t.Helper()
	onto := executorTestOntology()
	effective := domain.ResolveEffectiveOntology(nil, onto, nil, "")
	parsed, err := ParseAndValidateExtractionIR([]byte(mustIRJSON(t, ir)), effective)
	if err != nil {
		t.Fatalf("parse fixture IR: %v", err)
	}
	spaceState := domain.SpaceState{SpacePath: "/research", Ontology: onto}
	compiled, err := CompileExtractionIR(spec, parsed, executorTestCatalog(), spaceState, executorTestBaseWikis(), nil)
	if err != nil {
		t.Fatalf("compile fixture IR: %v", err)
	}
	return compiled
}

// ---- fake control plane ----

type cpRecordedRequest struct {
	Method string
	Path   string
	Query  string
}

type cpUploadedBlob struct {
	SpacePath string
	Title     string
	Filename  string
	Content   string
}

type cpEvalReply struct {
	Status            int
	Message           string
	Warnings          []EvalWarning
	StaticDiagnostics []EvalDiagnostic
}

type fakeControlPlane struct {
	t  *testing.T
	mu sync.Mutex

	spacePath  string
	catalog    domain.CatalogState
	ontology   domain.OntologyLayer
	rawState   domain.SpaceState
	blobs      map[string][]byte
	wikis      map[string]WikiRead
	searchHits []SearchHit

	requests      []cpRecordedRequest
	uploadedBlobs []cpUploadedBlob
	createReqs    []CreateOverlayRequest

	overlayExists  bool
	initialCreate  *CreateOverlayRequest
	detail         OverlayDetail
	items          map[string]domain.OverlayItem
	working        []domain.OverlayItemOp
	workingPuts    [][]domain.OverlayItemOp
	putBodyBytes   []int
	clearCalls     int
	checkpointRevs []uint64
	checkpoints    []string
	comments       []Comment
	commentPosts   []Comment
	submitRevs     []uint64
	applyCalls     int
	createCalls    int
	conflictCount  int

	evalCalls  int
	evalScript []cpEvalReply

	descriptionPatchCalls    int
	descriptionPatchFailures map[int]int
}

func newFakeControlPlane(t *testing.T) *fakeControlPlane {
	t.Helper()
	return &fakeControlPlane{
		t:          t,
		spacePath:  "/research",
		catalog:    executorTestCatalog(),
		ontology:   executorTestOntology(),
		rawState:   domain.SpaceState{SpacePath: "/research"},
		blobs:      map[string][]byte{"blob-a": []byte("# Report\n\nAcme revenue is 10.\n")},
		wikis:      map[string]WikiRead{"entity:x": {EntityID: "entity:x", OwnerSpacePath: "/research", Version: 1, ContentMarkdown: "# X\n\nExisting entity.\n"}},
		searchHits: []SearchHit{{DocID: "doc:entity:x", SpacePath: "/research", Kind: "ENTITY", EntityID: "entity:x", Title: "X"}},
		items:      map[string]domain.OverlayItem{},
	}
}

func (f *fakeControlPlane) server() *httptest.Server {
	srv := httptest.NewServer(f)
	f.t.Cleanup(srv.Close)
	return srv
}

func (f *fakeControlPlane) seedOverlay(status domain.OverlayStatus, currentRev uint64, hasWorking bool, descVersion uint64, descMarkdown string, comments []Comment) {
	spec := executorTestSpec()
	initial := CreateOverlayRequest{
		IdempotencyKey:      spec.IdempotencyKey,
		SpacePath:           spec.SpacePath,
		Title:               DeterministicOverlayTitle(spec),
		DescriptionMarkdown: DeterministicOverlayDescription(spec),
	}
	f.overlayExists = true
	f.initialCreate = &initial
	f.detail = OverlayDetail{
		OverlayMeta: domain.OverlayMeta{
			IdempotencyKey:      initial.IdempotencyKey,
			OverlayID:           testExecutorOverlayID,
			SpacePath:           initial.SpacePath,
			Title:               initial.Title,
			DescriptionMarkdown: descMarkdown,
			DescriptionVersion:  descVersion,
			Status:              status,
			CurrentRev:          currentRev,
		},
		HasWorkingChanges: hasWorking,
		RevisionCount:     int(currentRev),
	}
	f.comments = append([]Comment(nil), comments...)
}

func (f *fakeControlPlane) writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (f *fakeControlPlane) writeError(w http.ResponseWriter, status int, code, message string) {
	f.writeJSON(w, status, map[string]any{
		"error": map[string]any{"code": code, "message": message},
	})
}

func (f *fakeControlPlane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, cpRecordedRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery})
	if r.Header.Get(DelegationTokenHeader) != testExecutorToken {
		f.writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "delegation token required")
		return
	}
	if r.Header.Get("Authorization") != "" {
		f.writeError(w, http.StatusBadRequest, "UNEXPECTED_AUTH_HEADER", "worker must never send Authorization")
		return
	}
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/api/v1/catalog":
		f.writeJSON(w, http.StatusOK, CatalogResponse{Catalog: f.catalog, AllowedPrefixes: []string{"/"}, DeniedVaultFences: []string{}})
	case r.Method == http.MethodPost && path == "/api/v1/spaces/query":
		var req struct {
			SpacePath string `json:"space_path"`
			Kind      string `json:"kind"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			f.writeError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid query body")
			return
		}
		switch req.Kind {
		case "ONTOLOGY":
			f.writeJSON(w, http.StatusOK, SpaceQueryResponse{Ontology: &f.ontology})
		case "RAW_STATE":
			f.writeJSON(w, http.StatusOK, SpaceQueryResponse{State: &f.rawState})
		default:
			f.writeError(w, http.StatusBadRequest, "INVALID_INPUT", "unknown query kind")
		}
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/blobs/"):
		id := strings.TrimPrefix(path, "/api/v1/blobs/")
		data, ok := f.blobs[id]
		if !ok {
			f.writeError(w, http.StatusNotFound, "NOT_FOUND", "blob not found")
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case r.Method == http.MethodPost && path == "/api/v1/blobs":
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			f.writeError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid multipart form")
			return
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			f.writeError(w, http.StatusBadRequest, "INVALID_INPUT", "file part required")
			return
		}
		defer func() { _ = file.Close() }()
		if !strings.HasSuffix(strings.ToLower(header.Filename), ".md") {
			f.writeError(w, http.StatusBadRequest, "INVALID_INPUT", "external upload must end with .md")
			return
		}
		data, err := io.ReadAll(file)
		if err != nil {
			f.writeError(w, http.StatusBadRequest, "INVALID_INPUT", "read upload failed")
			return
		}
		f.uploadedBlobs = append(f.uploadedBlobs, cpUploadedBlob{
			SpacePath: r.FormValue("space_path"),
			Title:     r.FormValue("title"),
			Filename:  header.Filename,
			Content:   string(data),
		})
		f.writeJSON(w, http.StatusCreated, BlobMeta{
			BlobID:      fmt.Sprintf("blob-fetched-%d", len(f.uploadedBlobs)),
			SpacePath:   r.FormValue("space_path"),
			Filename:    header.Filename,
			Title:       r.FormValue("title"),
			ContentType: "text/markdown",
			SizeBytes:   int64(len(data)),
		})
	case r.Method == http.MethodGet && path == "/api/v1/search":
		if strings.TrimSpace(r.URL.Query().Get("q")) == "" {
			f.writeError(w, http.StatusBadRequest, "INVALID_INPUT", "q is required")
			return
		}
		f.writeJSON(w, http.StatusOK, SearchResponse{Hits: f.searchHits})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/wiki/"):
		entityID := strings.TrimPrefix(path, "/api/v1/wiki/")
		wiki, ok := f.wikis[entityID]
		if !ok {
			f.writeError(w, http.StatusNotFound, "NOT_FOUND", "wiki not found")
			return
		}
		f.writeJSON(w, http.StatusOK, wiki)
	case r.Method == http.MethodPost && path == "/api/v1/overlays":
		f.handleCreateOverlay(w, r)
	case strings.HasPrefix(path, "/api/v1/overlays/"):
		f.handleOverlayRoute(w, r, path)
	default:
		f.writeError(w, http.StatusNotFound, "NOT_FOUND", "unknown route")
	}
}

func (f *fakeControlPlane) handleCreateOverlay(w http.ResponseWriter, r *http.Request) {
	f.createCalls++
	var req CreateOverlayRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		f.writeError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid create overlay body")
		return
	}
	f.createReqs = append(f.createReqs, req)
	if f.overlayExists {
		if f.initialCreate != nil && *f.initialCreate != req {
			f.conflictCount++
			f.writeError(w, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "idempotency key reused with different payload")
			return
		}
		f.writeJSON(w, http.StatusOK, f.detail)
		return
	}
	f.overlayExists = true
	initial := req
	f.initialCreate = &initial
	f.detail = OverlayDetail{
		OverlayMeta: domain.OverlayMeta{
			IdempotencyKey:      req.IdempotencyKey,
			OverlayID:           testExecutorOverlayID,
			SpacePath:           req.SpacePath,
			Title:               req.Title,
			DescriptionMarkdown: req.DescriptionMarkdown,
			DescriptionVersion:  1,
			Status:              domain.OverlayDraft,
		},
	}
	f.writeJSON(w, http.StatusCreated, f.detail)
}

func (f *fakeControlPlane) handleOverlayRoute(w http.ResponseWriter, r *http.Request, path string) {
	rest := strings.TrimPrefix(path, "/api/v1/overlays/")
	parts := strings.SplitN(rest, "/", 2)
	overlayID := parts[0]
	if overlayID != f.detail.OverlayID {
		f.writeError(w, http.StatusNotFound, "NOT_FOUND", "overlay not found")
		return
	}
	suffix := ""
	if len(parts) == 2 {
		suffix = parts[1]
	}
	switch r.Method + " " + suffix {
	case "DELETE working":
		f.clearCalls++
		f.working = nil
		f.detail.HasWorkingChanges = false
		f.detail.WorkingItemCount = 0
		w.WriteHeader(http.StatusNoContent)
	case "PUT working":
		raw, _ := io.ReadAll(r.Body)
		f.putBodyBytes = append(f.putBodyBytes, len(raw))
		if len(raw) >= 4<<20 {
			f.writeError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "working chunk must stay below 4 MiB")
			return
		}
		var req struct {
			Ops []domain.OverlayItemOp `json:"ops"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			f.writeError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid ops")
			return
		}
		f.workingPuts = append(f.workingPuts, append([]domain.OverlayItemOp(nil), req.Ops...))
		f.working = append(f.working, req.Ops...)
		f.detail.HasWorkingChanges = len(f.working) > 0
		f.detail.WorkingItemCount = len(f.working)
		f.writeJSON(w, http.StatusOK, map[string]int{"staged": len(req.Ops)})
	case "POST checkpoint":
		var req struct {
			ExpectedOverlayRev uint64 `json:"expected_overlay_rev"`
			Summary            string `json:"summary"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			f.writeError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid checkpoint body")
			return
		}
		if req.ExpectedOverlayRev != f.detail.CurrentRev {
			f.conflictCount++
			f.writeError(w, http.StatusConflict, "REV_CONFLICT", "expected_overlay_rev mismatch")
			return
		}
		for _, op := range f.working {
			key := overlayOpKey(op)
			if op.Kind == domain.OverlayDelete {
				delete(f.items, key)
				continue
			}
			if op.Item != nil {
				f.items[key] = *op.Item
			}
		}
		f.working = nil
		f.detail.CurrentRev++
		f.detail.HasWorkingChanges = false
		f.detail.WorkingItemCount = 0
		f.detail.RevisionCount = int(f.detail.CurrentRev)
		f.detail.ItemCount = len(f.items)
		f.checkpointRevs = append(f.checkpointRevs, req.ExpectedOverlayRev)
		f.checkpoints = append(f.checkpoints, req.Summary)
		f.writeJSON(w, http.StatusCreated, domain.OverlayRevision{
			Rev:       f.detail.CurrentRev,
			ParentRev: req.ExpectedOverlayRev,
			Summary:   req.Summary,
			ItemCount: len(f.items),
		})
	case "PATCH description":
		var req struct {
			ExpectedDescriptionVersion uint64 `json:"expected_description_version"`
			DescriptionMarkdown        string `json:"description_markdown"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			f.writeError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid description body")
			return
		}
		f.descriptionPatchCalls++
		if status, ok := f.descriptionPatchFailures[f.descriptionPatchCalls]; ok {
			f.writeError(w, status, "INJECTED_FAILURE", "injected description patch failure")
			return
		}
		if req.ExpectedDescriptionVersion != f.detail.DescriptionVersion {
			f.conflictCount++
			f.writeError(w, http.StatusConflict, "REV_CONFLICT", "expected_description_version mismatch")
			return
		}
		f.detail.DescriptionMarkdown = req.DescriptionMarkdown
		f.detail.DescriptionVersion++
		f.writeJSON(w, http.StatusOK, f.detail)
	case "GET comments":
		f.writeJSON(w, http.StatusOK, map[string]any{"comments": f.comments})
	case "POST comments":
		var req struct {
			AnchorRef string `json:"anchor_ref"`
			Body      string `json:"body"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			f.writeError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid comment body")
			return
		}
		comment := Comment{CommentID: fmt.Sprintf("cmt-%d", len(f.comments)+1), AnchorRef: req.AnchorRef, Body: req.Body}
		f.comments = append(f.comments, comment)
		f.commentPosts = append(f.commentPosts, comment)
		f.writeJSON(w, http.StatusCreated, comment)
	case "POST eval":
		f.evalCalls++
		reply := cpEvalReply{Status: http.StatusOK}
		if len(f.evalScript) > 0 {
			idx := f.evalCalls - 1
			if idx >= len(f.evalScript) {
				idx = len(f.evalScript) - 1
			}
			reply = f.evalScript[idx]
		}
		if reply.Status >= 400 {
			f.writeError(w, reply.Status, "EVAL_FAILED", reply.Message)
			return
		}
		f.writeJSON(w, http.StatusOK, EvalResponse{Warnings: reply.Warnings, StaticDiagnostics: reply.StaticDiagnostics})
	case "POST submit-review":
		var req struct {
			ExpectedOverlayRev uint64 `json:"expected_overlay_rev"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			f.writeError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid submit body")
			return
		}
		if req.ExpectedOverlayRev != f.detail.CurrentRev {
			f.conflictCount++
			f.writeError(w, http.StatusConflict, "REV_CONFLICT", "expected_overlay_rev mismatch")
			return
		}
		f.detail.Status = domain.OverlayPendingReview
		f.submitRevs = append(f.submitRevs, req.ExpectedOverlayRev)
		f.writeJSON(w, http.StatusOK, f.detail)
	case "POST apply":
		f.applyCalls++
		f.detail.Status = domain.OverlayApplied
		f.writeJSON(w, http.StatusOK, map[string]any{"applied": true})
	default:
		f.writeError(w, http.StatusNotFound, "NOT_FOUND", "unknown overlay route")
	}
}

// ---- fake harness + executor wiring ----

type scriptedHarness struct {
	responses []string
	errs      []error
	calls     []HarnessRunRequest
}

func (h *scriptedHarness) Run(_ context.Context, req HarnessRunRequest) (string, error) {
	idx := len(h.calls)
	h.calls = append(h.calls, req)
	if idx < len(h.errs) && h.errs[idx] != nil {
		return "", h.errs[idx]
	}
	if idx >= len(h.responses) {
		return "", fmt.Errorf("unexpected harness call %d", idx+1)
	}
	return h.responses[idx], nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type staticResolver map[string][]netip.Addr

func (r staticResolver) LookupNetIP(_ context.Context, _ string, host string) ([]netip.Addr, error) {
	addrs, ok := r[strings.ToLower(host)]
	if !ok {
		return nil, fmt.Errorf("unexpected DNS lookup for %q", host)
	}
	return addrs, nil
}

func executorPayload(t *testing.T, spec IngestTaskSpec, serverURL string, harness HarnessConfig) executor.AssignedTask {
	t.Helper()
	payload := IngestTaskPayload{Spec: spec, ServerURL: serverURL, DelegationToken: testExecutorToken, Harness: harness}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return executor.AssignedTask{
		TaskID:  spec.TaskID,
		Spec:    model.TaskSpec{Payload: raw},
		Attempt: 1,
	}
}

func TestIngestExecutor_InvalidServerURLDoesNotLeakPayloadSecrets(t *testing.T) {
	const hostSentinel = "erya-conformance-stripped-host-sentinel-42"
	t.Setenv("OPENAI_API_KEY", hostSentinel)

	network := &countingRoundTripper{}
	launches := 0
	exec := NewExecutor(
		WithHTTPClient(&http.Client{Transport: network}),
		WithHarnessOpener(func(string, string, []string, harnessruntime.OpenerOptions) (harnessruntime.Opener, error) {
			launches++
			return nil, errors.New("unexpected harness launch")
		}),
	)
	spec := executorTestSpec()
	raw, err := json.Marshal(IngestTaskPayload{
		Spec:            spec,
		ServerURL:       "http://127.0.0.1:43210/bad%zz?api_key=" + hostSentinel + "&token=" + testExecutorToken,
		DelegationToken: testExecutorToken,
		Harness:         HarnessConfig{BinPath: os.Args[0], WorkDir: t.TempDir()},
	})
	if err != nil {
		t.Fatalf("marshal invalid-server-url payload: %v", err)
	}
	assigned := executor.AssignedTask{
		TaskID:     spec.TaskID,
		Generation: 1,
		Attempt:    1,
		Spec: model.TaskSpec{
			TaskID:     spec.TaskID,
			Generation: 1,
			Executor:   ExecutorName,
			Payload:    raw,
		},
	}

	var firstError string
	for attempt := 0; attempt < 2; attempt++ {
		outcome, callErr := exec.Execute(context.Background(), assigned, nil)
		if callErr == nil {
			t.Fatalf("attempt %d: malformed server_url unexpectedly succeeded", attempt)
		}
		if outcome.Status != "" || outcome.OutcomeDigest != "" || outcome.ErrorMessage != "" ||
			!outcome.FinishedAt.IsZero() || len(outcome.ArtifactRefs) != 0 {
			t.Fatalf("attempt %d: outcome = %+v, want zero outcome", attempt, outcome)
		}
		if !errors.Is(callErr, ErrControlPlane) {
			t.Fatalf("attempt %d: error = %v, want ErrControlPlane classification", attempt, callErr)
		}
		if !strings.Contains(callErr.Error(), "server_url") {
			t.Fatalf("attempt %d: error = %q, want useful server_url diagnostic", attempt, callErr.Error())
		}
		if strings.Contains(callErr.Error(), testExecutorToken) || strings.Contains(callErr.Error(), hostSentinel) {
			t.Fatalf("attempt %d: public error leaked payload secret: %q", attempt, callErr.Error())
		}
		if attempt == 0 {
			firstError = callErr.Error()
		} else if callErr.Error() != firstError {
			t.Fatalf("malformed server_url errors varied: %q vs %q", firstError, callErr.Error())
		}
	}
	if network.calls != 0 {
		t.Fatalf("malformed server_url made %d network request(s), want 0", network.calls)
	}
	if launches != 0 {
		t.Fatalf("malformed server_url launched %d harness child(ren), want 0", launches)
	}
}

type countingRoundTripper struct {
	calls int
}

func (c *countingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	c.calls++
	return nil, errors.New("unexpected control-plane network request")
}

func runExecutor(t *testing.T, exec *Executor, spec IngestTaskSpec, cp *fakeControlPlane) executor.Outcome {
	t.Helper()
	task := executorPayload(t, spec, cp.server().URL, HarnessConfig{BinPath: "/bin/true", WorkDir: t.TempDir()})
	outcome, err := exec.Execute(context.Background(), task, nil)
	if err != nil {
		t.Fatalf("Execute returned Go error: %v", err)
	}
	return outcome
}

func requestCount(cp *fakeControlPlane, method, path string) int {
	count := 0
	for _, req := range cp.requests {
		if req.Method == method && req.Path == path {
			count++
		}
	}
	return count
}

func requestIndex(cp *fakeControlPlane, method, path string) int {
	for i, req := range cp.requests {
		if req.Method == method && req.Path == path {
			return i
		}
	}
	return -1
}

func assertOpsDependencyOrder(t *testing.T, ops []domain.OverlayItemOp) {
	t.Helper()
	last := -100
	for _, op := range ops {
		rank := overlayOpRank(op)
		if rank < last {
			t.Fatalf("overlay ops out of dependency order: rank %d after %d at key %q", rank, last, op.ItemKey)
		}
		last = rank
	}
}

// ---- tests ----

func TestIngestExecutor_DispatchedPayloadExecutesConfiguredHarness(t *testing.T) {
	spec := executorTestSpec()
	cp := newFakeControlPlane(t)
	srv := cp.server()
	harness := HarnessConfig{
		BinPath:        os.Args[0],
		WorkDir:        t.TempDir(),
		Model:          "configured-model",
		Profile:        "configured-profile",
		PermissionMode: "configured-safe",
	}
	store := newFakeDelegationStore()
	store.tokenOverride = testExecutorToken
	client := newFakeTaskClient()
	dispatcher := newRemoteDispatcherWithClient(client, DispatcherOptions{
		Delegations: store,
		ServerURL:   srv.URL,
		Harness:     harness,
	})
	handle, err := dispatcher.SubmitIngest(context.Background(), spec)
	if err != nil {
		t.Fatalf("SubmitIngest: %v", err)
	}
	if handle.TaskID == "" {
		t.Fatal("SubmitIngest returned empty handle")
	}
	_ = dispatcher.Close()

	client.mu.Lock()
	submitted := append([]model.TaskSpec(nil), client.submitted...)
	client.mu.Unlock()
	if len(submitted) != 1 {
		t.Fatalf("submitted tasks = %d, want 1", len(submitted))
	}
	taskSpec := submitted[0]
	payload, err := DecodeIngestTaskPayload(taskSpec.Payload)
	if err != nil {
		t.Fatalf("decode dispatched payload: %v", err)
	}
	if payload.ServerURL != srv.URL {
		t.Fatalf("payload server URL = %q, want %q", payload.ServerURL, srv.URL)
	}
	if payload.Harness.BinPath != harness.BinPath ||
		payload.Harness.WorkDir != harness.WorkDir ||
		payload.Harness.Model != harness.Model ||
		payload.Harness.Profile != harness.Profile ||
		payload.Harness.PermissionMode != harness.PermissionMode {
		t.Fatalf("payload harness = %+v, want %+v", payload.Harness, harness)
	}
	if payload.DelegationToken != testExecutorToken {
		t.Fatalf("payload delegation token = %q, want dispatched token", payload.DelegationToken)
	}

	exec := NewExecutor(WithHTTPClient(srv.Client()))
	outcome, err := exec.Execute(context.Background(), executor.AssignedTask{
		TaskID:  handle.TaskID,
		Spec:    taskSpec,
		Attempt: 1,
	}, nil)
	if err != nil {
		t.Fatalf("Execute returned Go error: %v", err)
	}
	if outcome.Status != model.TaskStatusSucceeded {
		t.Fatalf("outcome = %+v, want succeeded", outcome)
	}
}

func TestIngestExecutor_CompilesDocCreatesIdempotentOverlayEvalsAndSubmitsReview(t *testing.T) {
	spec := executorTestSpec()
	cp := newFakeControlPlane(t)
	ir := executorBaseIR(false)
	compiledExpected := executorExpectedCompile(t, spec, ir)
	if len(compiledExpected.ReviewComments) == 0 {
		t.Fatal("fixture IR must produce at least one review comment for the happy-path comments leg")
	}
	harness := &scriptedHarness{responses: []string{mustIRJSON(t, ir)}}
	srv := cp.server()
	exec := NewExecutor(WithHarnessRunner(harness), WithHTTPClient(srv.Client()))
	task := executorPayload(t, spec, srv.URL, HarnessConfig{BinPath: "/bin/true", WorkDir: t.TempDir()})
	outcome, err := exec.Execute(context.Background(), task, nil)
	if err != nil {
		t.Fatalf("Execute returned Go error: %v", err)
	}
	if outcome.Status != model.TaskStatusSucceeded {
		t.Fatalf("outcome = %+v, want succeeded", outcome)
	}
	if len(harness.calls) != 1 {
		t.Fatalf("harness calls = %d, want 1", len(harness.calls))
	}
	prompt := harness.calls[0].Prompt
	if !strings.Contains(prompt, "revenue") || !strings.Contains(prompt, "Effective Ontology") {
		t.Fatalf("prompt missing ontology context:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Acme revenue is 10") {
		t.Fatalf("prompt missing fetched document text:\n%s", prompt)
	}

	overlayPath := "/api/v1/overlays/" + testExecutorOverlayID
	order := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/overlays"},
		{http.MethodPut, overlayPath + "/working"},
		{http.MethodPost, overlayPath + "/checkpoint"},
		{http.MethodPatch, overlayPath + "/description"},
		{http.MethodPost, overlayPath + "/eval"},
		{http.MethodPost, overlayPath + "/submit-review"},
	}
	last := -1
	for _, step := range order {
		idx := requestIndex(cp, step.method, step.path)
		if idx < 0 {
			t.Fatalf("missing request %s %s; requests=%+v", step.method, step.path, cp.requests)
		}
		if idx <= last {
			t.Fatalf("request %s %s out of order (index %d after %d)", step.method, step.path, idx, last)
		}
		last = idx
	}
	if cp.applyCalls != 0 || requestCount(cp, http.MethodPost, overlayPath+"/apply") != 0 {
		t.Fatal("executor must never call Apply")
	}
	if len(cp.checkpointRevs) != 1 || cp.checkpointRevs[0] != 0 {
		t.Fatalf("checkpoint revs = %v, want single [0]", cp.checkpointRevs)
	}
	if len(cp.submitRevs) != 1 || cp.submitRevs[0] != 1 {
		t.Fatalf("submit revs = %v, want [1]", cp.submitRevs)
	}
	if len(cp.putBodyBytes) != 1 || cp.putBodyBytes[0] >= 4<<20 {
		t.Fatalf("working PUT sizes = %v, want one chunk < 4 MiB", cp.putBodyBytes)
	}
	if len(cp.workingPuts) != 1 {
		t.Fatalf("working puts = %d, want 1", len(cp.workingPuts))
	}
	assertOpsDependencyOrder(t, cp.workingPuts[0])
	if cp.detail.DescriptionMarkdown != compiledExpected.SummaryMarkdown {
		t.Fatalf("final description = %q, want compiled summary %q", cp.detail.DescriptionMarkdown, compiledExpected.SummaryMarkdown)
	}
	if len(cp.commentPosts) != len(compiledExpected.ReviewComments) {
		t.Fatalf("comment posts = %d, want %d", len(cp.commentPosts), len(compiledExpected.ReviewComments))
	}
	for _, req := range cp.requests {
		if strings.HasSuffix(req.Path, "/apply") {
			t.Fatalf("unexpected apply request %s %s", req.Method, req.Path)
		}
	}
	if cp.initialCreate == nil || cp.initialCreate.Title != DeterministicOverlayTitle(spec) || cp.initialCreate.DescriptionMarkdown != DeterministicOverlayDescription(spec) {
		t.Fatalf("initial overlay payload is not spec-deterministic: %+v", cp.initialCreate)
	}
}

func TestIngestExecutor_FetchesExternalURLViaSafeHTTPClientAndUploadsMDBlob(t *testing.T) {
	spec := executorTestSpec()
	spec.Sources = []IngestSource{{SourceID: "src-web", ExternalURL: "https://example.com/article", Filename: "article.md"}}
	cp := newFakeControlPlane(t)
	iri := ExtractionIR{
		Sources: []ExtractedSource{{SourceID: "src-web", ExternalURL: "https://example.com/article", Excerpt: "Fetched content"}},
		Claims: []ExtractedClaim{{
			Predicate: "revenue",
			Args:      []ExtractedArg{{EntityID: "entity:x"}, {Scalar: "42"}},
			Polarity:  "SUPPORT",
			SourceRef: "src-web",
			Excerpt:   "Fetched content",
		}},
	}
	harness := &scriptedHarness{responses: []string{mustIRJSON(t, iri)}}

	htmlBody := `<!doctype html><html><head><title>Example Doc</title></head><body><article><h1>Heading</h1><p>Fetched content 42</p></article></body></html>`
	fetchCalls := 0
	fetcher := NewExternalFetcher(staticResolver{"example.com": {netip.MustParseAddr("93.184.216.34")}}, 0)
	fetcher.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		fetchCalls++
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
			Body:       io.NopCloser(strings.NewReader(htmlBody)),
			Request:    req,
		}, nil
	})}
	exec := NewExecutor(WithHarnessRunner(harness), WithExternalFetcher(fetcher))
	outcome := runExecutor(t, exec, spec, cp)
	if outcome.Status != model.TaskStatusSucceeded {
		t.Fatalf("outcome = %+v, want succeeded", outcome)
	}
	if fetchCalls != 1 {
		t.Fatalf("external fetch calls = %d, want 1", fetchCalls)
	}
	if len(cp.uploadedBlobs) != 1 {
		t.Fatalf("uploaded blobs = %d, want 1", len(cp.uploadedBlobs))
	}
	uploaded := cp.uploadedBlobs[0]
	if uploaded.SpacePath != "/research" || uploaded.Title != "Example Doc" || !strings.HasSuffix(uploaded.Filename, ".md") {
		t.Fatalf("uploaded blob metadata = %+v", uploaded)
	}
	if !strings.Contains(uploaded.Content, "Fetched content 42") {
		t.Fatalf("uploaded markdown missing extracted text: %q", uploaded.Content)
	}
	if len(harness.calls) != 1 {
		t.Fatalf("harness calls = %d, want 1", len(harness.calls))
	}
	prompt := harness.calls[0].Prompt
	if !strings.Contains(prompt, "Fetched content 42") || !strings.Contains(prompt, "fetched_markdown_blob_id: blob-fetched-1") {
		t.Fatalf("harness prompt missing Go-fetched text or blob id:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Never fetch external URLs yourself") {
		t.Fatalf("harness prompt must forbid harness-side external fetching:\n%s", prompt)
	}
}

func TestIngestExecutor_RetriesOnceOnEvalFailureWithV2DeleteDiffThenSubmits(t *testing.T) {
	spec := executorTestSpec()
	cp := newFakeControlPlane(t)
	v1IR := executorBaseIR(true)
	v2IR := executorBaseIR(false)
	harness := &scriptedHarness{responses: []string{mustIRJSON(t, v1IR), mustIRJSON(t, v2IR)}}
	cp.evalScript = []cpEvalReply{
		{Status: http.StatusOK, StaticDiagnostics: []EvalDiagnostic{{Code: "TERM_NEAR_SYNONYM", ItemKey: "TERM_DEF:revenue_legacy", Message: "near synonym revenue_legacy"}}},
		{Status: http.StatusOK},
	}
	exec := NewExecutor(WithHarnessRunner(harness))
	outcome := runExecutor(t, exec, spec, cp)
	if outcome.Status != model.TaskStatusSucceeded {
		t.Fatalf("outcome = %+v, want succeeded after one repair", outcome)
	}
	if len(harness.calls) != 2 {
		t.Fatalf("harness calls = %d, want exactly 2 (v1 + one repair)", len(harness.calls))
	}
	if !strings.Contains(harness.calls[1].Prompt, "Self-Check Diagnostics") || !strings.Contains(harness.calls[1].Prompt, "near synonym revenue_legacy") {
		t.Fatalf("repair prompt missing diagnostics:\n%s", harness.calls[1].Prompt)
	}
	if cp.evalCalls != 2 {
		t.Fatalf("eval calls = %d, want 2", cp.evalCalls)
	}
	if len(cp.checkpointRevs) != 2 || cp.checkpointRevs[0] != 0 || cp.checkpointRevs[1] != 1 {
		t.Fatalf("checkpoint revs = %v, want [0 1]", cp.checkpointRevs)
	}
	if len(cp.submitRevs) != 1 || cp.submitRevs[0] != 2 {
		t.Fatalf("submit revs = %v, want [2]", cp.submitRevs)
	}
	if cp.clearCalls != 1 {
		t.Fatalf("clear working calls = %d, want 1 before v2 staging", cp.clearCalls)
	}
	if len(cp.workingPuts) != 2 {
		t.Fatalf("working puts = %d, want 2 (v1 and v2)", len(cp.workingPuts))
	}
	v1Ops := cp.workingPuts[0]
	v2Ops := cp.workingPuts[1]
	oldTermKey := ""
	for _, op := range v1Ops {
		if op.Item != nil && op.Item.Kind == domain.ItemTermDef {
			oldTermKey = overlayOpKey(op)
		}
	}
	if oldTermKey == "" {
		t.Fatalf("v1 ops did not contain the proposed term: %+v", v1Ops)
	}
	foundDelete := false
	for _, op := range v2Ops {
		if op.Kind == domain.OverlayDelete && op.ItemKey == oldTermKey {
			foundDelete = true
		}
	}
	if !foundDelete {
		t.Fatalf("v2 diff ops missing DELETE for %q: %+v", oldTermKey, v2Ops)
	}
	assertOpsDependencyOrder(t, v2Ops)
	if !strings.Contains(cp.checkpoints[1], "v2") {
		t.Fatalf("v2 checkpoint summary = %q, want version marker", cp.checkpoints[1])
	}
}

func TestIngestExecutor_PromptRedactsExternalURLSecretsAndCompilesOriginalProvenance(t *testing.T) {
	const signedURL = "https://files.example/report?token=secret"
	spec := executorTestSpec()
	spec.Sources = []IngestSource{{SourceID: "src-ext", ExternalURL: signedURL, Filename: "report.md"}}
	cp := newFakeControlPlane(t)
	iri := ExtractionIR{
		Sources: []ExtractedSource{{SourceID: "src-ext", Excerpt: "Fetched report body"}},
		Entities: []ExtractedEntity{
			{Action: "APPEND_EXISTING", EntityID: "entity:x"},
		},
		Claims: []ExtractedClaim{{
			Predicate: "revenue",
			Args:      []ExtractedArg{{EntityID: "entity:x"}, {Scalar: "42"}},
			Polarity:  "SUPPORT",
			SourceRef: "src-ext",
			Excerpt:   "Fetched report body",
		}},
	}
	harness := &scriptedHarness{responses: []string{mustIRJSON(t, iri)}}
	htmlBody := `<!doctype html><html><head><title>Signed Report</title></head><body><article><p>Fetched report body</p></article></body></html>`
	fetcher := NewExternalFetcher(staticResolver{"files.example": {netip.MustParseAddr("93.184.216.34")}}, 0)
	fetcher.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
			Body:       io.NopCloser(strings.NewReader(htmlBody)),
			Request:    req,
		}, nil
	})}
	exec := NewExecutor(WithHarnessRunner(harness), WithExternalFetcher(fetcher))
	outcome := runExecutor(t, exec, spec, cp)
	if outcome.Status != model.TaskStatusSucceeded {
		t.Fatalf("outcome = %+v, want succeeded", outcome)
	}
	if len(harness.calls) != 1 {
		t.Fatalf("harness calls = %d, want 1", len(harness.calls))
	}
	prompt := harness.calls[0].Prompt
	if !strings.Contains(prompt, "Fetched report body") || !strings.Contains(prompt, "src-ext") {
		t.Fatalf("prompt missing fetched text or source id:\n%s", prompt)
	}
	if strings.Contains(prompt, "secret") || strings.Contains(prompt, "token=") || strings.Contains(prompt, signedURL) {
		t.Fatalf("prompt leaked external URL credentials:\n%s", prompt)
	}
	found := false
	for _, item := range cp.items {
		if item.Kind == domain.ItemObservation && item.Observation != nil && item.Observation.SourceID == "src-ext" {
			found = true
			if item.Observation.ExternalURL != signedURL {
				t.Fatalf("observation external URL = %q, want original %q", item.Observation.ExternalURL, signedURL)
			}
		}
	}
	if !found {
		t.Fatal("compiled overlay missing observation for external source")
	}
}

func TestIngestExecutor_StopsAfterMaxOneRepairRoundOnPersistentEvalError(t *testing.T) {
	spec := executorTestSpec()
	cp := newFakeControlPlane(t)
	harness := &scriptedHarness{responses: []string{mustIRJSON(t, executorBaseIR(true)), mustIRJSON(t, executorBaseIR(false))}}
	cp.evalScript = []cpEvalReply{{
		Status: http.StatusOK,
		StaticDiagnostics: []EvalDiagnostic{{
			Code: "TERM_NEAR_SYNONYM", ItemKey: "TERM_DEF:revenue_legacy", Message: "persistent near synonym",
		}},
	}}
	exec := NewExecutor(WithHarnessRunner(harness))
	outcome := runExecutor(t, exec, spec, cp)
	if outcome.Status != model.TaskStatusFailed {
		t.Fatalf("outcome = %+v, want failed", outcome)
	}
	if len(harness.calls) != 2 {
		t.Fatalf("harness calls = %d, want exactly 2 (no third repair round)", len(harness.calls))
	}
	if cp.evalCalls != 2 {
		t.Fatalf("eval calls = %d, want 2", cp.evalCalls)
	}
	if len(cp.submitRevs) != 0 {
		t.Fatalf("submit-review called after failed eval: %v", cp.submitRevs)
	}
	if !strings.Contains(outcome.ErrorMessage, "failed after 1 repair round") {
		t.Fatalf("failure message = %q, want explicit repair-round exhaustion", outcome.ErrorMessage)
	}
	if !strings.Contains(cp.detail.DescriptionMarkdown, "Ingest self-check failed after repair") || !strings.Contains(cp.detail.DescriptionMarkdown, "persistent near synonym") {
		t.Fatalf("description did not record failure diagnostics: %q", cp.detail.DescriptionMarkdown)
	}
}

func TestIngestExecutor_TerminalEvalDiagnosticsRetryDescriptionPatch(t *testing.T) {
	persistentEval := []cpEvalReply{{
		Status: http.StatusOK,
		StaticDiagnostics: []EvalDiagnostic{{
			Code: "TERM_NEAR_SYNONYM", ItemKey: "TERM_DEF:revenue_legacy", Message: "persistent near synonym",
		}},
	}}

	t.Run("retries_transient_503_and_stores_diagnostics", func(t *testing.T) {
		spec := executorTestSpec()
		cp := newFakeControlPlane(t)
		cp.descriptionPatchFailures = map[int]int{3: http.StatusServiceUnavailable}
		harness := &scriptedHarness{responses: []string{mustIRJSON(t, executorBaseIR(true)), mustIRJSON(t, executorBaseIR(false))}}
		cp.evalScript = persistentEval
		exec := NewExecutor(WithHarnessRunner(harness))
		outcome := runExecutor(t, exec, spec, cp)
		if outcome.Status != model.TaskStatusFailed {
			t.Fatalf("outcome = %+v, want failed", outcome)
		}
		if cp.descriptionPatchCalls != 4 {
			t.Fatalf("description PATCH calls = %d, want 4 (v1 + v2 + 503 retry + success)", cp.descriptionPatchCalls)
		}
		if !strings.Contains(cp.detail.DescriptionMarkdown, "Ingest self-check failed after repair") ||
			!strings.Contains(cp.detail.DescriptionMarkdown, "persistent near synonym") {
			t.Fatalf("terminal diagnostics were not stored after retry: %q", cp.detail.DescriptionMarkdown)
		}
		if !strings.Contains(outcome.ErrorMessage, "persistent near synonym") ||
			!strings.Contains(outcome.ErrorMessage, "terminal diagnostics stored") {
			t.Fatalf("outcome error missing diagnostic or write status: %q", outcome.ErrorMessage)
		}
	})

	t.Run("exhausted_diagnostic_writes_surface_status", func(t *testing.T) {
		spec := executorTestSpec()
		cp := newFakeControlPlane(t)
		cp.descriptionPatchFailures = map[int]int{3: http.StatusServiceUnavailable, 4: http.StatusServiceUnavailable, 5: http.StatusServiceUnavailable}
		harness := &scriptedHarness{responses: []string{mustIRJSON(t, executorBaseIR(true)), mustIRJSON(t, executorBaseIR(false))}}
		cp.evalScript = persistentEval
		exec := NewExecutor(WithHarnessRunner(harness))
		outcome := runExecutor(t, exec, spec, cp)
		if outcome.Status != model.TaskStatusFailed {
			t.Fatalf("outcome = %+v, want failed", outcome)
		}
		if cp.descriptionPatchCalls != 5 {
			t.Fatalf("description PATCH calls = %d, want 5 (v1 + v2 + 3 bounded attempts)", cp.descriptionPatchCalls)
		}
		if !strings.Contains(outcome.ErrorMessage, "persistent near synonym") ||
			!strings.Contains(outcome.ErrorMessage, "terminal diagnostics write failed") ||
			!strings.Contains(outcome.ErrorMessage, "HTTP 503") {
			t.Fatalf("outcome error missing diagnostic or write failure: %q", outcome.ErrorMessage)
		}
	})
}

func TestIngestExecutor_StripsEryaAndDaprEnvVarsFromHarnessSubprocess(t *testing.T) {
	sensitiveKeys := []string{
		"ERYA_SERVER_AUTH_TOKEN", "ERYA_NIB_TOKEN", "DAPR_API_TOKEN",
		"AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN", "PGPASSWORD",
		"AZURE_CLIENT_SECRET", "OPENAI_API_KEY", "ANTHROPIC_API_KEY",
		"KUBECONFIG", "GOOGLE_APPLICATION_CREDENTIALS", "NIB_API_TOKEN",
	}
	hostEnv := []string{"PATH=/usr/bin:/bin", "HOME=/home/tester", "INGEST_ENV_KEEP=visible"}
	for _, key := range sensitiveKeys {
		hostEnv = append(hostEnv, key+"=must-not-leak")
	}
	sanitized := SanitizeHarnessBaseEnv(hostEnv)
	envMap := map[string]string{}
	for _, entry := range sanitized {
		key, value, _ := strings.Cut(entry, "=")
		envMap[key] = value
	}
	for _, key := range sensitiveKeys {
		if _, present := envMap[key]; present {
			t.Fatalf("%s survived SanitizeHarnessBaseEnv", key)
		}
	}
	if envMap["INGEST_ENV_KEEP"] != "visible" || envMap["PATH"] == "" || envMap["HOME"] != "/home/tester" {
		t.Fatalf("safe environment entries were dropped: %+v", envMap)
	}

	t.Run("real_subprocess_sees_zero_sensitive_env", func(t *testing.T) {
		for _, key := range sensitiveKeys {
			t.Setenv(key, "must-not-leak")
		}
		t.Setenv("INGEST_ENV_KEEP", "visible-in-subprocess")
		capture := filepath.Join(t.TempDir(), "env.txt")
		cmd := exec.Command(os.Args[0], "-test.run=^TestIngestExecutorEnvHelperProcess$")
		cmd.Env = append(append([]string(nil), SanitizeHarnessBaseEnv(os.Environ())...),
			"INGEST_ENV_HELPER=1", "INGEST_ENV_CAPTURE="+capture)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("env helper subprocess failed: %v\n%s", err, string(out))
		}
		raw, err := os.ReadFile(capture)
		if err != nil {
			t.Fatalf("read subprocess env capture: %v", err)
		}
		subEnv := map[string]string{}
		for _, line := range strings.Split(string(raw), "\n") {
			if line == "" {
				continue
			}
			key, value, _ := strings.Cut(line, "=")
			subEnv[key] = value
		}
		for _, key := range sensitiveKeys {
			if _, present := subEnv[key]; present {
				t.Fatalf("harness-like subprocess inherited sensitive %s", key)
			}
		}
		if subEnv["INGEST_ENV_KEEP"] != "visible-in-subprocess" {
			t.Fatalf("safe marker missing in subprocess env: %+v", subEnv)
		}
	})

	t.Run("subprocess_runner_hands_sanitized_base_env_to_opener", func(t *testing.T) {
		var captured []string
		runner := &subprocessHarnessRunner{open: func(binPath, workDir string, baseEnv []string, _ harnessruntime.OpenerOptions) (harnessruntime.Opener, error) {
			captured = append([]string(nil), baseEnv...)
			return nil, errors.New("stop-after-capture")
		}}
		_, err := runner.Run(context.Background(), HarnessRunRequest{
			Prompt:  "probe",
			BaseEnv: SanitizeHarnessBaseEnv(hostEnv),
			Config:  HarnessConfig{BinPath: "/bin/true"},
		})
		if err == nil {
			t.Fatal("expected opener error")
		}
		for _, entry := range captured {
			for _, key := range sensitiveKeys {
				if strings.HasPrefix(entry, key+"=") {
					t.Fatalf("opener baseEnv leaked %s", key)
				}
			}
		}
	})

	t.Run("executor_host_environ_option_is_sanitized_before_opener", func(t *testing.T) {
		var captured []string
		exec := NewExecutor(
			WithHostEnviron(func() []string { return hostEnv }),
			WithHarnessOpener(func(binPath, workDir string, baseEnv []string, _ harnessruntime.OpenerOptions) (harnessruntime.Opener, error) {
				captured = append([]string(nil), baseEnv...)
				return nil, errors.New("stop-after-capture")
			}),
		)
		spec := executorTestSpec()
		cp := newFakeControlPlane(t)
		task := executorPayload(t, spec, cp.server().URL, HarnessConfig{BinPath: "/bin/true", WorkDir: t.TempDir()})
		outcome, err := exec.Execute(context.Background(), task, nil)
		if err != nil {
			t.Fatalf("Execute returned Go error: %v", err)
		}
		if outcome.Status != model.TaskStatusFailed {
			t.Fatalf("outcome = %+v, want failed after opener capture", outcome)
		}
		if len(captured) == 0 {
			t.Fatal("harness opener was never called")
		}
		for _, entry := range captured {
			for _, key := range sensitiveKeys {
				if strings.HasPrefix(entry, key+"=") {
					t.Fatalf("executor opener baseEnv leaked %s", key)
				}
			}
		}
		if !containsEnvEntry(captured, "INGEST_ENV_KEEP=visible") {
			t.Fatalf("executor opener baseEnv lost safe host entries: %+v", captured)
		}
	})
}

type captureHarnessOpener struct {
	baseEnv     []string
	capturePath string
	sessionCfg  harnessruntime.SessionConfig
}

func (o *captureHarnessOpener) Capabilities(context.Context) (harnessruntime.Capabilities, error) {
	return harnessruntime.Capabilities{}, nil
}

func (o *captureHarnessOpener) Open(ctx context.Context, cfg harnessruntime.SessionConfig) (harnessruntime.Session, error) {
	o.sessionCfg = cfg
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestIngestExecutorEnvHelperProcess$")
	env := append([]string(nil), o.baseEnv...)
	env = append(env, "INGEST_ENV_HELPER=1", "INGEST_ENV_CAPTURE="+o.capturePath)
	for _, key := range sortedStringMapKeys(cfg.HarnessEnv) {
		env = append(env, key+"="+cfg.HarnessEnv[key])
	}
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("env helper subprocess failed: %w\n%s", err, string(out))
	}
	return nil, errors.New("stop-after-env-capture")
}

func readCapturedSubprocessEnv(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read subprocess env capture: %v", err)
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" {
			continue
		}
		key, value, _ := strings.Cut(line, "=")
		out[key] = value
	}
	return out
}

func TestIngestExecutor_HarnessSessionEnvStripsReservedKeysAndKeepsApprovedEnvRefs(t *testing.T) {
	reservedKeys := []string{"ERYA_SERVER_AUTH_TOKEN", "DAPR_API_TOKEN", "AWS_SECRET_ACCESS_KEY"}
	hostEnv := []string{"PATH=/usr/bin:/bin", "HOME=/home/tester"}
	for _, key := range reservedKeys {
		hostEnv = append(hostEnv, key+"=host-"+key)
	}
	harnessCfg := HarnessConfig{
		BinPath: "/bin/true",
		WorkDir: t.TempDir(),
		Env: map[string]string{
			"ERYA_SERVER_AUTH_TOKEN": "payload-erya-secret",
			"DAPR_API_TOKEN":         "payload-dapr-secret",
			"AWS_SECRET_ACCESS_KEY":  "payload-aws-secret",
			"SAFE_TASK_FLAG":         "safe-task-value",
		},
		EnvRefs: map[string]string{"MODEL_PROVIDER_TOKEN": "APPROVED_MODEL_TOKEN"},
	}
	assertCleanChildEnv := func(t *testing.T, subEnv map[string]string) {
		t.Helper()
		for _, key := range reservedKeys {
			if value, present := subEnv[key]; present {
				t.Fatalf("reserved env %s leaked into harness child with value %q", key, value)
			}
		}
		if subEnv["MODEL_PROVIDER_TOKEN"] != "approved-model-token" {
			t.Fatalf("approved env_refs value missing from harness child env: %+v", subEnv)
		}
		if subEnv["SAFE_TASK_FLAG"] != "safe-task-value" {
			t.Fatalf("non-reserved task env missing from harness child env: %+v", subEnv)
		}
	}

	t.Run("direct_subprocess_runner", func(t *testing.T) {
		t.Setenv("APPROVED_MODEL_TOKEN", "approved-model-token")
		capture := filepath.Join(t.TempDir(), "env.txt")
		var opener *captureHarnessOpener
		runner := &subprocessHarnessRunner{open: func(binPath, workDir string, baseEnv []string, _ harnessruntime.OpenerOptions) (harnessruntime.Opener, error) {
			opener = &captureHarnessOpener{baseEnv: baseEnv, capturePath: capture}
			return opener, nil
		}}
		_, err := runner.Run(context.Background(), HarnessRunRequest{Prompt: "probe", BaseEnv: hostEnv, Config: harnessCfg})
		if err == nil {
			t.Fatal("expected stop-after-env-capture error")
		}
		if opener == nil {
			t.Fatal("harness opener was never called")
		}
		for _, entry := range opener.baseEnv {
			for _, key := range reservedKeys {
				if strings.HasPrefix(entry, key+"=") {
					t.Fatalf("opener baseEnv leaked %s", key)
				}
			}
		}
		if opener.sessionCfg.HarnessEnv["MODEL_PROVIDER_TOKEN"] != "approved-model-token" {
			t.Fatalf("session HarnessEnv lost approved env_ref: %+v", opener.sessionCfg.HarnessEnv)
		}
		assertCleanChildEnv(t, readCapturedSubprocessEnv(t, capture))
	})

	t.Run("executor_injected_host_env", func(t *testing.T) {
		capture := filepath.Join(t.TempDir(), "env.txt")
		var opener *captureHarnessOpener
		exec := NewExecutor(
			WithHostEnviron(func() []string {
				return append(append([]string(nil), hostEnv...), "APPROVED_MODEL_TOKEN=approved-model-token")
			}),
			WithHarnessOpener(func(binPath, workDir string, baseEnv []string, _ harnessruntime.OpenerOptions) (harnessruntime.Opener, error) {
				opener = &captureHarnessOpener{baseEnv: baseEnv, capturePath: capture}
				return opener, nil
			}),
		)
		spec := executorTestSpec()
		cp := newFakeControlPlane(t)
		task := executorPayload(t, spec, cp.server().URL, harnessCfg)
		outcome, err := exec.Execute(context.Background(), task, nil)
		if err != nil {
			t.Fatalf("Execute returned Go error: %v", err)
		}
		if outcome.Status != model.TaskStatusFailed {
			t.Fatalf("outcome = %+v, want failed after opener capture", outcome)
		}
		if opener == nil {
			t.Fatal("harness opener was never called")
		}
		for _, entry := range opener.baseEnv {
			for _, key := range reservedKeys {
				if strings.HasPrefix(entry, key+"=") {
					t.Fatalf("executor baseEnv leaked %s", key)
				}
			}
		}
		for _, key := range reservedKeys {
			if _, present := opener.sessionCfg.HarnessEnv[key]; present {
				t.Fatalf("SessionConfig.HarnessEnv leaked %s: %+v", key, opener.sessionCfg.HarnessEnv)
			}
		}
		assertCleanChildEnv(t, readCapturedSubprocessEnv(t, capture))
	})

	if _, err := ResolveHarnessSessionEnv(HarnessConfig{EnvRefs: map[string]string{"X": "ERYA_SERVER_AUTH_TOKEN"}}, hostEnv); err == nil {
		t.Fatal("env_refs referencing ERYA_ host credential must be rejected")
	}
}

func TestIngestExecutorEnvHelperProcess(t *testing.T) {
	if os.Getenv("INGEST_ENV_HELPER") != "1" {
		return
	}
	capture := os.Getenv("INGEST_ENV_CAPTURE")
	if capture == "" {
		t.Fatal("INGEST_ENV_CAPTURE is required")
	}
	var b strings.Builder
	for _, entry := range os.Environ() {
		b.WriteString(entry)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(capture, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestIngestExecutor_FailsClosedOnDiscardedIdempotentOverlay(t *testing.T) {
	spec := executorTestSpec()
	cp := newFakeControlPlane(t)
	cp.seedOverlay(domain.OverlayDiscarded, 2, false, 2, "discarded", nil)
	harness := &scriptedHarness{}
	exec := NewExecutor(WithHarnessRunner(harness))
	outcome := runExecutor(t, exec, spec, cp)
	if outcome.Status != model.TaskStatusFailed {
		t.Fatalf("outcome = %+v, want failed", outcome)
	}
	if !strings.Contains(outcome.ErrorMessage, "DISCARDED") {
		t.Fatalf("failure message = %q, want DISCARDED", outcome.ErrorMessage)
	}
	if len(harness.calls) != 0 {
		t.Fatalf("harness called %d times for discarded overlay, want 0", len(harness.calls))
	}
	if cp.createCalls != 1 || cp.conflictCount != 0 {
		t.Fatalf("create calls=%d conflicts=%d, want 1/0", cp.createCalls, cp.conflictCount)
	}
	if len(cp.workingPuts) != 0 || len(cp.checkpointRevs) != 0 || len(cp.submitRevs) != 0 || cp.evalCalls != 0 {
		t.Fatalf("discarded overlay was mutated: puts=%d checkpoints=%v submits=%v evals=%d", len(cp.workingPuts), cp.checkpointRevs, cp.submitRevs, cp.evalCalls)
	}
}

func TestIngestExecutor_Adversarial(t *testing.T) {
	t.Run("sigkill_after_create_with_working_changes_clears_working_then_rewrites", func(t *testing.T) {
		spec := executorTestSpec()
		cp := newFakeControlPlane(t)
		cp.seedOverlay(domain.OverlayDraft, 0, true, 1, DeterministicOverlayDescription(spec), nil)
		cp.working = []domain.OverlayItemOp{{Kind: domain.OverlayUpsert, ItemKey: "TERM_DEF:stale", Item: &domain.OverlayItem{Kind: domain.ItemTermDef, TermDef: &domain.TermDef{Name: "stale"}}}}
		harness := &scriptedHarness{responses: []string{mustIRJSON(t, executorBaseIR(false))}}
		exec := NewExecutor(WithHarnessRunner(harness))
		outcome := runExecutor(t, exec, spec, cp)
		if outcome.Status != model.TaskStatusSucceeded {
			t.Fatalf("outcome = %+v, want succeeded", outcome)
		}
		if cp.createCalls != 1 || cp.conflictCount != 0 {
			t.Fatalf("create calls=%d conflicts=%d, want 1/0 (no 409 replay conflict)", cp.createCalls, cp.conflictCount)
		}
		if cp.clearCalls != 1 {
			t.Fatalf("clear working calls = %d, want 1", cp.clearCalls)
		}
		clearIdx := requestIndex(cp, http.MethodDelete, "/api/v1/overlays/"+testExecutorOverlayID+"/working")
		putIdx := requestIndex(cp, http.MethodPut, "/api/v1/overlays/"+testExecutorOverlayID+"/working")
		if clearIdx < 0 || putIdx < 0 || clearIdx > putIdx {
			t.Fatalf("expected DELETE /working before PUT /working; clear=%d put=%d", clearIdx, putIdx)
		}
		if len(cp.checkpointRevs) != 1 || cp.checkpointRevs[0] != 0 {
			t.Fatalf("checkpoint revs = %v, want [0]", cp.checkpointRevs)
		}
	})

	t.Run("sigkill_after_v1_reuses_current_rev_and_dedupes_comments", func(t *testing.T) {
		spec := executorTestSpec()
		ir := executorBaseIR(false)
		compiled := executorExpectedCompile(t, spec, ir)
		if len(compiled.ReviewComments) == 0 {
			t.Fatal("fixture IR must produce a review comment")
		}
		existingComments := make([]Comment, 0, len(compiled.ReviewComments))
		for i, pending := range compiled.ReviewComments {
			existingComments = append(existingComments, Comment{
				CommentID: fmt.Sprintf("cmt-existing-%d", i+1),
				AnchorRef: pending.AnchorRef,
				Body:      pending.Body,
			})
		}
		cp := newFakeControlPlane(t)
		cp.seedOverlay(domain.OverlayDraft, 1, false, 2, compiled.SummaryMarkdown, existingComments)
		harness := &scriptedHarness{responses: []string{mustIRJSON(t, ir)}}
		exec := NewExecutor(WithHarnessRunner(harness))
		outcome := runExecutor(t, exec, spec, cp)
		if outcome.Status != model.TaskStatusSucceeded {
			t.Fatalf("outcome = %+v, want succeeded", outcome)
		}
		if cp.createCalls != 1 || cp.conflictCount != 0 {
			t.Fatalf("create calls=%d conflicts=%d, want 1/0", cp.createCalls, cp.conflictCount)
		}
		if cp.clearCalls != 0 {
			t.Fatalf("clear working called on clean working state: %d", cp.clearCalls)
		}
		if len(cp.checkpointRevs) != 1 || cp.checkpointRevs[0] != 1 {
			t.Fatalf("checkpoint revs = %v, want [1] (resume from CurrentRev)", cp.checkpointRevs)
		}
		if len(cp.commentPosts) != 0 {
			t.Fatalf("duplicate comments were posted on resume: %+v", cp.commentPosts)
		}
		if len(cp.submitRevs) != 1 || cp.submitRevs[0] != 2 {
			t.Fatalf("submit revs = %v, want [2]", cp.submitRevs)
		}
	})

	t.Run("sigkill_after_submit_review_returns_succeeded_idempotently", func(t *testing.T) {
		for _, status := range []domain.OverlayStatus{domain.OverlayPendingReview, domain.OverlayApplied} {
			status := status
			t.Run(string(status), func(t *testing.T) {
				spec := executorTestSpec()
				cp := newFakeControlPlane(t)
				cp.seedOverlay(status, 2, false, 2, "done", nil)
				harness := &scriptedHarness{}
				exec := NewExecutor(WithHarnessRunner(harness))
				outcome := runExecutor(t, exec, spec, cp)
				if outcome.Status != model.TaskStatusSucceeded {
					t.Fatalf("outcome = %+v, want succeeded", outcome)
				}
				if len(harness.calls) != 0 {
					t.Fatalf("harness called %d times, want 0", len(harness.calls))
				}
				if len(cp.workingPuts) != 0 || len(cp.checkpointRevs) != 0 || cp.evalCalls != 0 || len(cp.submitRevs) != 0 || cp.clearCalls != 0 {
					t.Fatalf("terminal overlay was rewritten: puts=%d checkpoints=%v evals=%d submits=%v clears=%d",
						len(cp.workingPuts), cp.checkpointRevs, cp.evalCalls, cp.submitRevs, cp.clearCalls)
				}
				if cp.createCalls != 1 || cp.conflictCount != 0 {
					t.Fatalf("create calls=%d conflicts=%d, want 1/0", cp.createCalls, cp.conflictCount)
				}
			})
		}
	})

	t.Run("never_calls_apply_even_when_submit_succeeds", func(t *testing.T) {
		spec := executorTestSpec()
		cp := newFakeControlPlane(t)
		harness := &scriptedHarness{responses: []string{mustIRJSON(t, executorBaseIR(false))}}
		exec := NewExecutor(WithHarnessRunner(harness))
		outcome := runExecutor(t, exec, spec, cp)
		if outcome.Status != model.TaskStatusSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		if cp.applyCalls != 0 {
			t.Fatalf("apply calls = %d, want 0", cp.applyCalls)
		}
		if len(cp.submitRevs) != 1 {
			t.Fatalf("submit review calls = %v, want 1", cp.submitRevs)
		}
	})

	t.Run("warnings_only_eval_does_not_trigger_repair", func(t *testing.T) {
		spec := executorTestSpec()
		cp := newFakeControlPlane(t)
		cp.evalScript = []cpEvalReply{{Status: http.StatusOK, Warnings: []EvalWarning{{Code: "WARN", Message: "non-blocking"}}}}
		harness := &scriptedHarness{responses: []string{mustIRJSON(t, executorBaseIR(false))}}
		exec := NewExecutor(WithHarnessRunner(harness))
		outcome := runExecutor(t, exec, spec, cp)
		if outcome.Status != model.TaskStatusSucceeded {
			t.Fatalf("outcome = %+v, want succeeded", outcome)
		}
		if len(harness.calls) != 1 || cp.evalCalls != 1 {
			t.Fatalf("warnings triggered repair: harness=%d eval=%d", len(harness.calls), cp.evalCalls)
		}
	})

	t.Run("eval_http_4xx_triggers_single_repair_round", func(t *testing.T) {
		spec := executorTestSpec()
		cp := newFakeControlPlane(t)
		cp.evalScript = []cpEvalReply{
			{Status: http.StatusBadRequest, Message: "static diagnostics failed"},
			{Status: http.StatusOK},
		}
		harness := &scriptedHarness{responses: []string{mustIRJSON(t, executorBaseIR(true)), mustIRJSON(t, executorBaseIR(false))}}
		exec := NewExecutor(WithHarnessRunner(harness))
		outcome := runExecutor(t, exec, spec, cp)
		if outcome.Status != model.TaskStatusSucceeded {
			t.Fatalf("outcome = %+v, want succeeded after 4xx repair", outcome)
		}
		if len(harness.calls) != 2 || cp.evalCalls != 2 {
			t.Fatalf("4xx repair counts: harness=%d eval=%d, want 2/2", len(harness.calls), cp.evalCalls)
		}
		if len(cp.checkpointRevs) != 2 || cp.checkpointRevs[1] != 1 {
			t.Fatalf("checkpoint revs = %v, want [0 1]", cp.checkpointRevs)
		}
	})

	t.Run("external_ssrf_metadata_and_loopback_blocked_before_harness_or_upload", func(t *testing.T) {
		cases := []struct {
			name     string
			url      string
			resolver HostResolver
		}{
			{name: "metadata_ip", url: "http://169.254.169.254/latest/meta-data", resolver: staticResolver{}},
			{name: "loopback_dns", url: "http://loopback.test/private", resolver: staticResolver{"loopback.test": {netip.MustParseAddr("127.0.0.1")}}},
			{name: "private_dns", url: "https://internal.example/doc", resolver: staticResolver{"internal.example": {netip.MustParseAddr("10.0.0.5")}}},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				spec := executorTestSpec()
				spec.Sources = []IngestSource{{SourceID: "src-web", ExternalURL: tc.url, Filename: "x.md"}}
				cp := newFakeControlPlane(t)
				harness := &scriptedHarness{responses: []string{mustIRJSON(t, executorBaseIR(false))}}
				exec := NewExecutor(
					WithHarnessRunner(harness),
					WithExternalResolver(tc.resolver),
					WithExternalHTTPClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
						t.Fatalf("SSRF URL reached HTTP transport: %s", req.URL.String())
						return nil, errors.New("unreachable")
					})}),
				)
				outcome := runExecutor(t, exec, spec, cp)
				if outcome.Status != model.TaskStatusFailed {
					t.Fatalf("outcome = %+v, want failed closed", outcome)
				}
				if len(harness.calls) != 0 {
					t.Fatalf("harness called for blocked URL: %d", len(harness.calls))
				}
				if len(cp.uploadedBlobs) != 0 || cp.createCalls != 0 {
					t.Fatalf("blocked URL still uploaded=%d created=%d", len(cp.uploadedBlobs), cp.createCalls)
				}
			})
		}
	})

	t.Run("client_rejects_non_delegation_tokens_and_requires_search_query", func(t *testing.T) {
		for _, token := range []string{"", "server-main-token", "erya_dlg_", "erya_dlg_bad token"} {
			if _, err := NewClient("http://127.0.0.1:1", token, nil); !errors.Is(err, ErrInvalidDelegationToken) {
				t.Fatalf("NewClient(%q) error = %v, want ErrInvalidDelegationToken", token, err)
			}
		}
		client, err := NewClient("http://127.0.0.1:1", testExecutorToken, nil)
		if err != nil {
			t.Fatalf("NewClient valid token: %v", err)
		}
		if _, err := client.Search(context.Background(), "   ", "/research", 5); err == nil {
			t.Fatal("empty search q must be rejected before any request")
		}
	})

	t.Run("malformed_payload_fails_closed_without_network", func(t *testing.T) {
		exec := NewExecutor()
		outcome, err := exec.Execute(context.Background(), executor.AssignedTask{
			TaskID: "task:bad",
			Spec:   model.TaskSpec{Payload: json.RawMessage(`{"spec":{},"unknown":true}`)},
		}, nil)
		if err == nil {
			t.Fatal("malformed payload unexpectedly returned no error")
		}
		if outcome.Status != "" || outcome.ErrorMessage != "" {
			t.Fatalf("malformed payload outcome = %+v, want zero outcome", outcome)
		}
	})

	t.Run("token_never_leaks_into_failure_message", func(t *testing.T) {
		spec := executorTestSpec()
		spec.Sources = []IngestSource{{SourceID: "src-a", BlobID: "missing-blob", Filename: "a.md"}}
		cp := newFakeControlPlane(t)
		cp.blobs = map[string][]byte{}
		harness := &scriptedHarness{}
		exec := NewExecutor(WithHarnessRunner(harness))
		task := executorPayload(t, spec, cp.server().URL, HarnessConfig{BinPath: "/bin/true", WorkDir: t.TempDir()})
		outcome, err := exec.Execute(context.Background(), task, nil)
		if err != nil {
			t.Fatalf("Execute returned Go error: %v", err)
		}
		if outcome.Status != model.TaskStatusFailed {
			t.Fatalf("outcome = %+v, want failed", outcome)
		}
		if strings.Contains(outcome.ErrorMessage, testExecutorToken) {
			t.Fatalf("failure message leaked delegation token: %q", outcome.ErrorMessage)
		}
	})

	t.Run("fetch_markdown_extraction_strips_html_chrome_and_subtitle_timestamps", func(t *testing.T) {
		raw := []byte(`<html><head><title>Doc</title><script>evil()</script></head><body><h1>Title</h1><p>Body &amp; text</p><style>p{}</style></body></html>`)
		title, markdown, err := extractFetchMarkdown("text/html; charset=utf-8", raw)
		if err != nil {
			t.Fatalf("extract HTML: %v", err)
		}
		if title != "Doc" || !strings.Contains(markdown, "Title") || !strings.Contains(markdown, "Body & text") {
			t.Fatalf("html extraction = title=%q markdown=%q", title, markdown)
		}
		if strings.Contains(markdown, "evil") || strings.Contains(markdown, "p{}") {
			t.Fatalf("html extraction kept script/style chrome: %q", markdown)
		}
		cues := "WEBVTT\n\n1\n00:00:01.000 --> 00:00:02.000\nHello captions\n"
		_, subtitle, err := extractFetchMarkdown("text/vtt", []byte(cues))
		if err != nil {
			t.Fatalf("extract subtitle: %v", err)
		}
		if !strings.Contains(subtitle, "Hello captions") || strings.Contains(subtitle, "-->") {
			t.Fatalf("subtitle extraction = %q", subtitle)
		}
		if _, _, err := extractFetchMarkdown("application/octet-stream", []byte{0xff, 0xfe, 0xfd}); err == nil {
			t.Fatal("invalid UTF-8 external content must be rejected")
		}
	})

	t.Run("prompt_builder_includes_effective_ontology_candidates_and_disambiguation_rules", func(t *testing.T) {
		spec := executorTestSpec()
		spaceCtx := SpaceContext{
			Catalog:           executorTestCatalog(),
			BaseSpace:         domain.SpaceState{SpacePath: "/research", Ontology: executorTestOntology()},
			EffectiveOntology: domain.ResolveEffectiveOntology(nil, executorTestOntology(), nil, ""),
			ExistingEntities:  collectExistingEntities(executorTestCatalog(), "/research"),
		}
		prompt := BuildExtractionPrompt(PromptInput{
			Spec:  spec,
			Space: spaceCtx,
			Materials: []SourceMaterial{{
				Source: spec.Sources[0],
				Text:   "Acme revenue is 10",
			}},
			ExistingWikis: []BaseWikiSnapshot{{EntityID: "entity:x", BaseVersion: 1, ContentMarkdown: "# X"}},
		})
		for _, needle := range []string{
			"First tight, then loose", "NEVER invent near-synonym predicates",
			"AMBIGUOUS_MENTION", "entity:x (object_kind: entity)",
			"revenue (arity=2", "Acme revenue is 10", "Never fetch external URLs yourself",
		} {
			if !strings.Contains(prompt, needle) {
				t.Fatalf("prompt missing %q:\n%s", needle, prompt)
			}
		}
	})

	t.Run("chunking_splits_oversized_op_batches_in_order", func(t *testing.T) {
		ops := make([]domain.OverlayItemOp, 0, 64)
		big := strings.Repeat("x", 200<<10)
		for i := 0; i < 40; i++ {
			ops = append(ops, domain.OverlayItemOp{
				Kind:    domain.OverlayUpsert,
				ItemKey: fmt.Sprintf("OBSERVATION:obs-%03d", i),
				Item: &domain.OverlayItem{
					Kind: domain.ItemObservation,
					Observation: &domain.Observation{
						ID:      fmt.Sprintf("obs-%03d", i),
						Excerpt: big,
					},
				},
			})
		}
		chunks, err := chunkOverlayOps(orderOverlayOps(ops))
		if err != nil {
			t.Fatalf("chunkOverlayOps: %v", err)
		}
		if len(chunks) < 2 {
			t.Fatalf("expected oversized ops to split into multiple chunks, got %d", len(chunks))
		}
		seen := 0
		for _, chunk := range chunks {
			raw, _ := json.Marshal(map[string]any{"ops": chunk})
			if len(raw) >= 4<<20 {
				t.Fatalf("chunk payload %d bytes >= 4 MiB", len(raw))
			}
			for _, op := range chunk {
				if op.ItemKey != ops[seen].ItemKey {
					t.Fatalf("chunk order mismatch at %d: got %q want %q", seen, op.ItemKey, ops[seen].ItemKey)
				}
				seen++
			}
		}
		if seen != len(ops) {
			t.Fatalf("chunking lost ops: %d/%d", seen, len(ops))
		}
	})
}

func containsEnvEntry(environ []string, want string) bool {
	for _, entry := range environ {
		if entry == want {
			return true
		}
	}
	return false
}
