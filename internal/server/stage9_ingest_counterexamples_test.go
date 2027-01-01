package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/lonegunmanb/sofa/nib/sdk/go"
	harnessv2 "github.com/lonegunmanb/sofa/nib/sdk/go/harnessv2"

	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/ingest"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
	nibtask "github.com/lonegunmanb/sofa/nib/actor/task"
	"github.com/lonegunmanb/sofa/nib/model"
	nibexecutor "github.com/lonegunmanb/sofa/nib/worker/executor"
)

const (
	stage9MCPProtocolVersion = "2026-07-28"
	stage9ServerToken        = "stage9-server-token-fixture"
	stage9HarnessProbeIR     = `{"sources":[{"source_id":"source:ce29","excerpt":"CE-29 harness environment probe"}]}`
)

func TestMain(m *testing.M) {
	if os.Getenv("NIB_HARNESS_PLUGIN") == "nib-harness-v2" {
		sdk.Serve(&stage9HarnessProbeServer{})
		os.Exit(0)
	}
	for _, key := range []string{
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy",
	} {
		_ = os.Unsetenv(key)
	}
	if transport, ok := http.DefaultTransport.(*http.Transport); ok {
		direct := transport.Clone()
		direct.Proxy = nil
		http.DefaultTransport = direct
	}
	os.Exit(m.Run())
}

type stage9HarnessProbeServer struct {
	harnessv2.UnimplementedAgentHarnessServer

	mu              sync.RWMutex
	resultPath      string
	protectedAPIURL string
}

func (s *stage9HarnessProbeServer) GetCapabilities(context.Context, *harnessv2.GetCapabilitiesRequest) (*harnessv2.GetCapabilitiesResponse, error) {
	return &harnessv2.GetCapabilitiesResponse{
		HarnessName:     "erya-stage9-env-probe",
		ProtocolVersion: 2,
		BuiltinTools: []*harnessv2.BuiltinToolSpec{{
			Name:     "read",
			Category: harnessv2.ToolCategory_TOOL_CATEGORY_READ,
		}},
	}, nil
}

func (s *stage9HarnessProbeServer) OpenSession(_ context.Context, req *harnessv2.OpenSessionRequest) (*harnessv2.OpenSessionResponse, error) {
	env := req.GetHarnessEnv()
	s.mu.Lock()
	s.resultPath = env["STAGE9_HARNESS_RESULT"]
	s.protectedAPIURL = env["STAGE9_PROTECTED_API_URL"]
	s.mu.Unlock()
	return &harnessv2.OpenSessionResponse{SessionId: req.GetSessionId()}, nil
}

func (s *stage9HarnessProbeServer) RunTurn(stream harnessv2.AgentHarness_RunTurnServer) error {
	frame, err := stream.Recv()
	if err != nil {
		return err
	}
	turnID := ""
	if start := frame.GetStartTurn(); start != nil {
		turnID = start.GetTurnId()
	}
	if err := stream.Send(&harnessv2.PluginTurnFrame{Payload: &harnessv2.PluginTurnFrame_Event{Event: &harnessv2.SessionEvent{
		EventId: "evt-stage9-ce29",
		Kind:    harnessv2.SessionEventKind_SESSION_EVENT_KIND_MODEL_STEP_STARTED,
	}}}); err != nil {
		return err
	}
	s.mu.RLock()
	resultPath := s.resultPath
	protectedAPIURL := s.protectedAPIURL
	s.mu.RUnlock()
	if err := stage9RecordHarnessProbe(resultPath, protectedAPIURL); err != nil {
		return err
	}
	return stream.Send(&harnessv2.PluginTurnFrame{Payload: &harnessv2.PluginTurnFrame_TurnResult{
		TurnResult: &harnessv2.TurnResult{TurnId: turnID, FinalContent: stage9HarnessProbeIR},
	}})
}

func (s *stage9HarnessProbeServer) CloseSession(context.Context, *harnessv2.CloseSessionRequest) (*harnessv2.CloseSessionResponse, error) {
	return &harnessv2.CloseSessionResponse{}, nil
}

type stage9HarnessProbeRecord struct {
	SafeMarker    string   `json:"safe_marker"`
	ForbiddenKeys []string `json:"forbidden_keys"`
	DirectStatus  int      `json:"direct_status"`
}

func stage9RecordHarnessProbe(resultPath, protectedAPIURL string) error {
	if resultPath == "" {
		return fmt.Errorf("STAGE9_HARNESS_RESULT is required")
	}
	forbidden := make([]string, 0)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "NIB_") && key == "NIB_HARNESS_PLUGIN" {
			// go-plugin injects its own handshake cookie after host env sanitization.
			continue
		}
		for _, prefix := range []string{"ERYA_", "DAPR_", "NIB_"} {
			if strings.HasPrefix(key, prefix) {
				forbidden = append(forbidden, key)
				break
			}
		}
	}
	sort.Strings(forbidden)
	directStatus := 0
	if apiURL := strings.TrimRight(strings.TrimSpace(protectedAPIURL), "/"); apiURL != "" {
		req, err := http.NewRequest(http.MethodGet, apiURL+"/api/v1/catalog", nil)
		if err != nil {
			return err
		}
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			return err
		}
		directStatus = resp.StatusCode
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	raw, err := json.Marshal(stage9HarnessProbeRecord{
		SafeMarker:    os.Getenv("STAGE9_SAFE_ENV"),
		ForbiddenKeys: forbidden,
		DirectStatus:  directStatus,
	})
	if err != nil {
		return err
	}
	return os.WriteFile(resultPath, raw, 0o600)
}

type stage9RunningEryaServer struct {
	baseURL  string
	cancel   context.CancelFunc
	done     chan error
	stopOnce sync.Once
	stopErr  error
}

func stage9StartRealEryaNibServer(t *testing.T, stateDir, nibURL string) *stage9RunningEryaServer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	listening := make(chan string, 1)
	done := make(chan error, 1)
	args := []string{
		"server",
		"--in-memory",
		"--disable-search",
		"--listen", "127.0.0.1:0",
		"--state-dir", stateDir,
		"--nib-endpoint", nibURL,
		"--nib-token", "stage9-cli-nib-token",
		"--advertised-address", "192.0.2.1",
		"--ingest-harness-bin", os.Args[0],
	}
	go func() {
		done <- cli.ExecuteContext(ctx, args, strings.NewReader(""), io.Discard, io.Discard,
			cli.WithOnListening(func(addr string) { listening <- addr }))
	}()
	select {
	case addr := <-listening:
		return &stage9RunningEryaServer{
			baseURL: stage9NormalizeBaseURL(addr),
			cancel:  cancel,
			done:    done,
		}
	case err := <-done:
		cancel()
		t.Fatalf("real erya server exited before listening: %v", err)
	case <-time.After(20 * time.Second):
		cancel()
		t.Fatal("timed out waiting for real erya server to listen")
	}
	return nil
}

func stage9NormalizeBaseURL(addr string) string {
	addr = strings.TrimSpace(addr)
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		return strings.TrimRight(addr, "/")
	}
	return "http://" + strings.TrimRight(addr, "/")
}

func (s *stage9RunningEryaServer) stop() error {
	if s == nil {
		return nil
	}
	s.stopOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		select {
		case s.stopErr = <-s.done:
		case <-time.After(20 * time.Second):
			s.stopErr = fmt.Errorf("timed out stopping real erya server %s", s.baseURL)
		}
	})
	return s.stopErr
}

func (s *stage9RunningEryaServer) requireStopped(t *testing.T) {
	t.Helper()
	if err := s.stop(); err != nil {
		t.Fatalf("real erya server shutdown: %v", err)
	}
}

func stage9RequirePersistedToken(t *testing.T, stateDir string) string {
	t.Helper()
	tokenPath := filepath.Join(stateDir, "server.token")
	info, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("stat persisted server token %s: %v", tokenPath, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("persisted server token mode = %04o, want 0600", perm)
	}
	raw, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read persisted server token: %v", err)
	}
	token := strings.TrimSpace(string(raw))
	if len(token) < 64 || strings.ContainsAny(token, "\r\n\t ") {
		t.Fatalf("persisted server token has invalid length or whitespace: len=%d", len(token))
	}
	return token
}

func stage9RunRealCLI(t *testing.T, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	if err := cli.ExecuteContext(ctx, args, strings.NewReader(""), io.Discard, &stderr); err != nil {
		t.Fatalf("real erya %v failed: %v (stderr=%s)", args, err, strings.TrimSpace(stderr.String()))
	}
}

func stage9UnauthenticatedCatalog(t *testing.T, baseURL string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+"/api/v1/catalog", nil)
	if err != nil {
		t.Fatalf("build unauthenticated catalog request: %v", err)
	}
	for key, value := range adminHeaders() {
		req.Header.Set(key, value)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("unauthenticated catalog request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read unauthenticated catalog response: %v", err)
	}
	return resp.StatusCode, raw
}

type stage9AuthorizationCapture struct {
	mu      sync.Mutex
	calls   int
	authHdr int
}

func (c *stage9AuthorizationCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.calls++
	if r.Header.Get("Authorization") != "" {
		c.authHdr++
	}
	c.mu.Unlock()
	stage9WriteJSON(w, http.StatusOK, map[string]any{"catalog": map[string]any{}})
}

func (c *stage9AuthorizationCapture) snapshot() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls, c.authHdr
}

func stage9StartNonLoopbackHTTPServer(t *testing.T, handler http.Handler) string {
	t.Helper()
	hosts := make([]string, 0, 2)
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsUnspecified() {
				continue
			}
			hosts = append(hosts, ip4.String())
		}
	}
	hosts = append(hosts, "0.0.0.0")
	var lastErr error
	for _, host := range hosts {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
		if err != nil {
			lastErr = err
			continue
		}
		srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = srv.Serve(ln) }()
		t.Cleanup(func() { _ = srv.Close() })
		return "http://" + ln.Addr().String()
	}
	t.Fatalf("start non-loopback HTTP fixture: %v", lastErr)
	return ""
}

type stage9NibServer struct {
	mu          sync.Mutex
	submissions []nibtask.SubmitTaskReq
	specs       map[string]model.TaskSpec
	statuses    map[string]model.TaskStatus
}

func newStage9NibServer() *stage9NibServer {
	return &stage9NibServer{specs: map[string]model.TaskSpec{}, statuses: map[string]model.TaskStatus{}}
}

func (s *stage9NibServer) submissionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.submissions)
}

func (s *stage9NibServer) firstSubmission() (nibtask.SubmitTaskReq, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.submissions) == 0 {
		return nibtask.SubmitTaskReq{}, false
	}
	return s.submissions[0], true
}

func (s *stage9NibServer) completeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for taskID := range s.specs {
		s.statuses[taskID] = model.TaskStatusSucceeded
	}
}

func (s *stage9NibServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tasks":
		var req nibtask.SubmitTaskReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.submissions = append(s.submissions, req)
		s.specs[req.Spec.TaskID] = req.Spec
		s.statuses[req.Spec.TaskID] = model.TaskStatusQueued
		s.mu.Unlock()
		stage9WriteJSON(w, http.StatusOK, nibtask.SubmitTaskResp{
			Accepted:   true,
			TaskID:     req.Spec.TaskID,
			Generation: req.Spec.Generation,
			Status:     model.TaskStatusQueued,
		})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/tasks/"):
		taskID, _ := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/api/v1/tasks/"))
		s.mu.Lock()
		spec, ok := s.specs[taskID]
		status := s.statuses[taskID]
		s.mu.Unlock()
		if !ok {
			stage9WriteJSON(w, http.StatusNotFound, map[string]string{"code": "TASK_NOT_FOUND", "message": "task not found"})
			return
		}
		if status == "" {
			status = model.TaskStatusQueued
		}
		resp := nibtask.GetTaskResp{
			Found:      true,
			Spec:       spec,
			Status:     status,
			Generation: spec.Generation,
		}
		if status.IsTerminal() {
			resp.Terminal = &nibtask.TerminalReceipt{
				TaskID:     spec.TaskID,
				Generation: spec.Generation,
				Status:     model.TaskStatusSucceeded,
				FinishedAt: time.Now().UTC(),
			}
		}
		stage9WriteJSON(w, http.StatusOK, resp)
	case r.URL.Path == "/api/v1/ws":
		http.Error(w, "websocket disabled", http.StatusUpgradeRequired)
	default:
		http.NotFound(w, r)
	}
}

func stage9WriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// stage9MCP invokes one MCP tool through the real Streamable HTTP endpoint.
func stage9MCP(t *testing.T, h http.Handler, headers map[string]string, tool string, args map[string]any, wantError bool) []byte {
	t.Helper()
	const method = "tools/call"
	requestHeaders := map[string]string{
		"Accept":               "application/json, text/event-stream",
		"Mcp-Protocol-Version": stage9MCPProtocolVersion,
		"Mcp-Method":           method,
		"Mcp-Name":             tool,
	}
	for key, value := range headers {
		requestHeaders[key] = value
	}
	rec := stage9Request(t, h, requestHeaders, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 113, "method": method,
		"params": map[string]any{"name": tool, "arguments": args, "_meta": map[string]any{
			"io.modelcontextprotocol/protocolVersion":    stage9MCPProtocolVersion,
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
			"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "stage9-counterexamples", "version": "1"},
		}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("%s MCP HTTP %d: %s", tool, rec.Code, rec.Body.String())
	}
	raw := rec.Body.Bytes()
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		for line := range bytes.Lines(raw) {
			if data, ok := bytes.CutPrefix(line, []byte("data: ")); ok {
				raw = bytes.TrimSpace(data)
				break
			}
		}
	}
	var envelope struct {
		ID     int             `json:"id"`
		Error  json.RawMessage `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("%s decode MCP response: %v (%s)", tool, err, raw)
	}
	if envelope.ID != 113 || len(envelope.Error) != 0 || envelope.Result.IsError != wantError || len(envelope.Result.Content) != 1 ||
		envelope.Result.Content[0].Type != "text" {
		t.Fatalf("%s unexpected MCP envelope (wantError=%v): %s", tool, wantError, raw)
	}
	return []byte(envelope.Result.Content[0].Text)
}

func stage9Request(t *testing.T, h http.Handler, headers map[string]string, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal %s %s: %v", method, path, err)
		}
	}
	req := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(raw))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func stage9OverlayAPI(t *testing.T, paths ...string) (*testAPI, collab.Store) {
	t.Helper()
	store := newOverlayStore(t)
	api := newStage6APIWithOptions(t, server.Options{
		CollabStore:  store,
		OverlayStore: overlayStoreFrom(store),
	})
	stage6Setup(t, api, paths...)
	return api, store
}

func stage9CreateOverlay(t *testing.T, api *testAPI, headers map[string]string, spacePath, title string) server.OverlayDetail {
	t.Helper()
	raw := v2Call(t, api, http.MethodPost, overlayAPIPath, headers, map[string]any{
		"space_path": spacePath, "title": title, "description_markdown": "stage9 fixture",
	}, http.StatusCreated)
	detail := stage6Decode[server.OverlayDetail](t, raw)
	if detail.OverlayID == "" || detail.SpacePath != spacePath {
		t.Fatalf("create overlay detail = %+v", detail)
	}
	return detail
}

func stage9UploadBlob(
	t *testing.T,
	handler http.Handler,
	headers map[string]string,
	spacePath, filename string,
	data []byte,
) *httptest.ResponseRecorder {
	t.Helper()
	var frame bytes.Buffer
	writer := multipart.NewWriter(&frame)
	if err := writer.WriteField("space_path", spacePath); err != nil {
		t.Fatalf("write space_path: %v", err)
	}
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("write file part: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/blobs", &frame)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

type stage9IngestFixture struct {
	api        *testAPI
	store      collab.Store
	blobs      blob.BlobStore
	dispatcher *ingest.RemoteDispatcher
	nib        *stage9NibServer
	aliceHdr   map[string]string
}

func newStage9IngestFixture(t *testing.T) *stage9IngestFixture {
	t.Helper()
	store := newOverlayStore(t)
	blobStore, err := blob.OpenStore(filepath.Join(t.TempDir(), "blobs"))
	if err != nil {
		t.Fatalf("blob.OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = blobStore.Close() })
	nib := newStage9NibServer()
	nibSrv := httptest.NewServer(nib)
	t.Cleanup(nibSrv.Close)
	delegations, ok := store.(collab.DelegationStore)
	if !ok {
		t.Fatal("collab store does not implement DelegationStore")
	}
	dispatcher, err := ingest.NewRemoteDispatcher(nibSrv.URL, "nib-stage9-token", ingest.DispatcherOptions{
		Delegations: delegations,
		ServerURL:   "http://127.0.0.1:1",
		Harness:     ingest.HarnessConfig{BinPath: "/bin/true", WorkDir: t.TempDir()},
	})
	if err != nil {
		t.Fatalf("NewRemoteDispatcher: %v", err)
	}
	t.Cleanup(func() { _ = dispatcher.Close() })
	api := newStage6APIWithOptions(t, server.Options{
		CollabStore:      store,
		OverlayStore:     overlayStoreFrom(store),
		DelegationStore:  delegations,
		BlobStore:        blobStore,
		SearchBackend:    emptyDelegationSearchBackend{},
		IngestDispatcher: dispatcher,
	})
	f := &stage9IngestFixture{
		api:        api,
		store:      store,
		blobs:      blobStore,
		dispatcher: dispatcher,
		nib:        nib,
		aliceHdr:   headersFor(protocol.PrincipalUser, "user:alice"),
	}
	stage6Setup(t, api, "/sales", "/sales-other", "/hr")
	setTestVaultFence(t, api, adminHeaders(), "/hr", true)
	grantTestPermission(t, api, adminHeaders(), "/hr", "user:admin", int(domain.PermAll))
	for _, space := range []string{"/sales", "/sales-other"} {
		grantTestPermission(t, api, adminHeaders(), space, "user:alice", int(domain.PermRead|domain.PermWrite))
	}
	setIngestAgentCeiling(t, api, ingest.IngestAgentID, domain.PermRead|domain.PermWrite, "/")
	setIngestAgentCeiling(t, api, "agent:stage9", domain.PermRead|domain.PermWrite, "/")
	setIngestSpaceMode(t, api, "/sales", "REVIEW_REQUIRED")
	setIngestSpaceMode(t, api, "/sales-other", "REVIEW_REQUIRED")
	return f
}

func (f *stage9IngestFixture) issueDelegation(t *testing.T) string {
	t.Helper()
	raw := v2Call(t, f.api, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, server.DelegationCreateReq{
		AgentID: "agent:stage9",
		Scopes: []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeDraftWrite,
		},
		SpacePrefix: "/sales",
		TTLSeconds:  3600,
	}, http.StatusCreated)
	issued := stage6Decode[collab.IssuedDelegation](t, raw)
	if !strings.HasPrefix(issued.Token, ingest.DelegationTokenPrefix) {
		t.Fatalf("issued token %q missing erya_dlg_ prefix", issued.Token)
	}
	return issued.Token
}

func TestStage9SecurityMatrix_CE29_CE31_CE33(t *testing.T) {

	t.Run("CE29_real_nib_server_token_and_cli_wiring", func(t *testing.T) {
		for _, key := range []string{
			"ERYA_SERVER_AUTH_TOKEN", "ERYA_TOKEN", "ERYA_STATE_DIR", "ERYA_NIB_TOKEN",
			"ERYA_NIB_ENDPOINT", "ERYA_DISABLE_NIB", "ERYA_LISTEN", "ERYA_IN_MEMORY",
			"ERYA_DISABLE_SEARCH", "ERYA_ADVERTISED_ADDRESS", "ERYA_INGEST_HARNESS_BIN",
		} {
			t.Setenv(key, "")
		}
		root := t.TempDir()
		stateDir := filepath.Join(root, ".erya-data")
		t.Chdir(root)
		nibURI := httptest.NewServer(newStage9NibServer()).URL

		running := stage9StartRealEryaNibServer(t, stateDir, nibURI)
		t.Cleanup(func() { _ = running.stop() })
		token := stage9RequirePersistedToken(t, stateDir)
		status, raw := stage9UnauthenticatedCatalog(t, running.baseURL)
		assertIngestError(t, status, raw, http.StatusUnauthorized, "UNAUTHORIZED")

		// Loopback alone: no --token, no --state-dir, default ./.erya-data token.
		stage9RunRealCLI(t, "catalog", "get", "--server", running.baseURL, "--identity", "user:admin")
		running.requireStopped(t)
		if got := stage9RequirePersistedToken(t, stateDir); got != token {
			t.Fatalf("persisted token changed across shutdown: got len=%d want len=%d", len(got), len(token))
		}

		// Restart reuses the same 0600 token and protects the real server.
		running = stage9StartRealEryaNibServer(t, stateDir, nibURI)
		t.Cleanup(func() { _ = running.stop() })
		if got := stage9RequirePersistedToken(t, stateDir); got != token {
			t.Fatalf("restarted server did not reuse persisted token")
		}
		status, raw = stage9UnauthenticatedCatalog(t, running.baseURL)
		assertIngestError(t, status, raw, http.StatusUnauthorized, "UNAUTHORIZED")

		// Explicit --state-dir alone works from a directory without ./.erya-data.
		t.Chdir(t.TempDir())
		stage9RunRealCLI(t, "catalog", "get", "--server", running.baseURL, "--identity", "user:admin", "--state-dir", stateDir)
		running.requireStopped(t)

		// A non-loopback server never receives the local token, even when the
		// default state dir has a token and ERYA_STATE_DIR points at it.
		t.Chdir(root)
		capture := &stage9AuthorizationCapture{}
		remoteURL := stage9StartNonLoopbackHTTPServer(t, capture)
		stage9RunRealCLI(t, "catalog", "get", "--server", remoteURL, "--identity", "user:admin")
		if calls, auth := capture.snapshot(); calls != 1 || auth != 0 {
			t.Fatalf("non-loopback no-state-dir calls=%d auth=%d, want 1/0", calls, auth)
		}
		t.Setenv("ERYA_STATE_DIR", stateDir)
		stage9RunRealCLI(t, "catalog", "get", "--server", remoteURL, "--identity", "user:admin")
		if calls, auth := capture.snapshot(); calls != 2 || auth != 0 {
			t.Fatalf("non-loopback ERYA_STATE_DIR-only calls=%d auth=%d, want 2/0", calls, auth)
		}
	})

	t.Run("CE29_production_harness_env_and_direct_api", func(t *testing.T) {
		for key, value := range map[string]string{
			"ERYA_SERVER_AUTH_TOKEN": "must-not-leak",
			"ERYA_NIB_TOKEN":         "must-not-leak",
			"ERYA_STATE_DIR":         "/tmp/must-not-leak",
			"DAPR_API_TOKEN":         "must-not-leak",
			"DAPR_GRPC_PORT":         "50001",
			"NIB_API_TOKEN":          "must-not-leak",
			"NIB_EXECUTOR_ENDPOINT":  "tcp://127.0.0.1:1",
			"STAGE9_SAFE_ENV":        "kept",
		} {
			t.Setenv(key, value)
		}
		f := newStage9IngestFixture(t)
		blobRec := stage9UploadBlob(t, f.api.handler, adminHeaders(), "/sales", "ce29-harness.md", []byte("# CE-29 harness\n"))
		if blobRec.Code != http.StatusCreated {
			t.Fatalf("upload CE-29 harness blob = %d %s", blobRec.Code, blobRec.Body.String())
		}
		sourceBlob := stage6Decode[blob.BlobMeta](t, blobRec.Body.Bytes())
		token := f.issueDelegation(t)

		apiRecorder := &stage9RecordingHandler{next: f.api.handler}
		apiSrv := httptest.NewServer(apiRecorder)
		t.Cleanup(apiSrv.Close)
		protectedStore := newOverlayStore(t)
		protectedAPI := newStage6APIWithOptions(t, server.Options{
			CollabStore:   protectedStore,
			OverlayStore:  overlayStoreFrom(protectedStore),
			Authenticator: cli.NewBearerTokenAuthenticator(stage9ServerToken),
		})
		protectedSrv := httptest.NewServer(protectedAPI.handler)
		t.Cleanup(protectedSrv.Close)

		resultPath := filepath.Join(t.TempDir(), "harness-env.json")
		workDir := filepath.Join(t.TempDir(), "work")
		if err := os.MkdirAll(workDir, 0o700); err != nil {
			t.Fatalf("create harness workdir: %v", err)
		}
		harness := ingest.HarnessConfig{
			BinPath: os.Args[0],
			WorkDir: workDir,
			Env: map[string]string{
				"STAGE9_HARNESS_RESULT":    resultPath,
				"STAGE9_PROTECTED_API_URL": protectedSrv.URL,
			},
		}
		spec := ingest.IngestTaskSpec{
			TaskID: "task:ce29-harness-env", SpacePath: "/sales", Mode: ingest.IngestModeSingleDoc,
			Sources:         []ingest.IngestSource{{SourceID: "source:ce29", BlobID: sourceBlob.BlobID, Filename: "ce29-harness.md"}},
			AuthorPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"},
			OwnerUserID:     "user:alice", IdempotencyKey: "ingest:ce29-harness-env",
		}
		task := stage9ExecutorTask(t, spec, apiSrv.URL, token, harness, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		outcome, err := ingest.NewExecutor().Execute(ctx, task, nil)
		if err != nil {
			t.Fatalf("production ingest executor returned Go error: %v", err)
		}
		if outcome.Status != model.TaskStatusSucceeded {
			t.Fatalf("production ingest outcome = %+v, want succeeded", outcome)
		}
		rawProbe, err := os.ReadFile(resultPath)
		if err != nil {
			t.Fatalf("read harness probe result: %v", err)
		}
		probe := stage6Decode[stage9HarnessProbeRecord](t, rawProbe)
		if probe.SafeMarker != "kept" {
			t.Fatalf("safe env marker in harness = %q, want kept", probe.SafeMarker)
		}
		if len(probe.ForbiddenKeys) != 0 {
			t.Fatalf("harness inherited forbidden env keys: %v", probe.ForbiddenKeys)
		}
		if probe.DirectStatus != http.StatusUnauthorized {
			t.Fatalf("harness direct API status without delegation = %d, want 401", probe.DirectStatus)
		}
	})

	t.Run("CE29_delegation_allowlist_ssrf_and_terminal_revoke", func(t *testing.T) {
		t.Parallel()
		f := newStage9IngestFixture(t)
		token := f.issueDelegation(t)
		dlg := map[string]string{server.HeaderDelegationToken: token}

		// Apply and ingest are never reachable by a delegation token.
		status, raw := overlayRequest(t, f.api, http.MethodPost, overlayAPIPath, map[string]any{
			"space_path": "/sales", "title": "delegation target", "description_markdown": "x",
		})
		if status != http.StatusCreated {
			t.Fatalf("create overlay = %d %s", status, raw)
		}
		overlayID := stage6Decode[struct {
			OverlayID string `json:"overlay_id"`
		}](t, raw).OverlayID

		for _, tc := range []struct {
			name   string
			method string
			path   string
			body   any
		}{
			{"apply", http.MethodPost, overlayAPIPath + "/" + overlayID + "/apply", map[string]any{"expected_overlay_rev": 0}},
			{"ingest", http.MethodPost, ingestAPIPath, ingestSubmitPayload("/sales", map[string]any{"external_url": "https://93.184.216.34/a"})},
		} {
			status, raw := f.api.do(t, tc.method, tc.path, dlg, tc.body)
			assertIngestError(t, status, raw, http.StatusForbidden, server.ErrCodeForbidden)
		}

		// Cross-space blob/search/wiki stays forbidden under the /sales prefix.
		stage6Flag(t, f.api, "/sales-other", "other", "person:sales-other", domain.PolarityPositive)
		v2Call(t, f.api, http.MethodPut, "/api/v1/wiki/"+url.PathEscape("person:sales-other"), adminHeaders(),
			server.WikiPutReq{BaseVersion: 0, ContentMarkdown: "# Other\n"}, http.StatusOK)
		otherBlob := stage9UploadBlob(t, f.api.handler, adminHeaders(), "/sales-other", "other.txt", []byte("cross-space blob"))
		if otherBlob.Code != http.StatusCreated {
			t.Fatalf("upload cross-space blob = %d %s", otherBlob.Code, otherBlob.Body.String())
		}
		otherBlobID := stage6Decode[blob.BlobMeta](t, otherBlob.Body.Bytes()).BlobID
		for _, tc := range []struct {
			name   string
			method string
			path   string
			body   any
		}{
			{"cross_space_blob", http.MethodGet, "/api/v1/blobs/" + url.PathEscape(otherBlobID), nil},
			{"cross_space_blob_meta", http.MethodGet, "/api/v1/blobs/" + url.PathEscape(otherBlobID) + "/meta", nil},
			{"cross_space_search", http.MethodGet, "/api/v1/search?space=" + url.QueryEscape("/sales-other") + "&q=test", nil},
			{"cross_space_wiki", http.MethodGet, "/api/v1/wiki/" + url.PathEscape("person:sales-other"), nil},
		} {
			status, raw := f.api.do(t, tc.method, tc.path, dlg, tc.body)
			if status != http.StatusForbidden {
				t.Fatalf("%s: status = %d body=%s, want 403", tc.name, status, raw)
			}
			if envelope := decodeIngestError(t, raw); envelope.Code != server.ErrCodeForbidden {
				t.Fatalf("%s: code = %q, want %q", tc.name, envelope.Code, server.ErrCodeForbidden)
			}
		}

		// SSRF metadata and loopback URLs are rejected before dispatch.
		before := f.nib.submissionCount()
		for _, rawURL := range []string{
			"http://169.254.169.254/latest/meta-data/",
			"http://127.0.0.1:8080/",
		} {
			status, raw := f.api.do(t, http.MethodPost, ingestAPIPath, adminHeaders(),
				ingestSubmitPayload("/sales", map[string]any{"external_url": rawURL}))
			assertIngestError(t, status, raw, http.StatusBadRequest, server.ErrCodeForbiddenExternalURL)
		}
		if got := f.nib.submissionCount(); got != before {
			t.Fatalf("SSRF requests dispatched %d tasks, want 0", got-before)
		}

		// A valid submission reaches nib. Production queues delegation revocation
		// asynchronously when a task reaches a terminal state, so the assertion
		// below proves eventual 401 rather than a synchronous first-call guarantee.
		payload := ingestSubmitPayload("/sales", map[string]any{"external_url": "https://93.184.216.34/stage9.md"})
		payload["idempotency_key"] = "ingest:stage9-terminal"
		status, raw = f.api.do(t, http.MethodPost, ingestAPIPath, adminHeaders(), payload)
		if status != http.StatusAccepted {
			t.Fatalf("submit ingest = %d %s, want 202", status, raw)
		}
		accepted := stage6Decode[ingestAcceptedResp](t, raw)
		submission, ok := f.nib.firstSubmission()
		if !ok {
			t.Fatal("nib did not receive the ingest submission")
		}
		taskPayload, err := ingest.DecodeIngestTaskPayload(submission.Spec.Payload)
		if err != nil {
			t.Fatalf("decode submitted payload: %v", err)
		}
		if !strings.HasPrefix(taskPayload.DelegationToken, ingest.DelegationTokenPrefix) {
			t.Fatalf("submitted delegation token = %q", taskPayload.DelegationToken)
		}
		workerDlg := map[string]string{server.HeaderDelegationToken: taskPayload.DelegationToken}
		status, raw = f.api.do(t, http.MethodGet, "/api/v1/catalog", workerDlg, nil)
		if status != http.StatusOK {
			t.Fatalf("fresh worker delegation catalog = %d %s, want 200", status, raw)
		}
		f.nib.completeAll()
		status, raw = f.api.do(t, http.MethodGet, ingestAPIPath+"/"+url.PathEscape(accepted.TaskID), adminHeaders(), nil)
		if status != http.StatusOK {
			t.Fatalf("ingest status = %d %s, want 200", status, raw)
		}
		deadline := time.Now().Add(3 * time.Second)
		for {
			status, raw = f.api.do(t, http.MethodGet, "/api/v1/catalog", workerDlg, nil)
			if status == http.StatusUnauthorized {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("terminal delegation was not revoked: status=%d body=%s", status, raw)
			}
			time.Sleep(20 * time.Millisecond)
		}
		if status != http.StatusUnauthorized {
			t.Fatalf("revoked worker delegation status = %d %s, want 401", status, raw)
		}
		if envelope := decodeIngestError(t, raw); envelope.Code != "UNAUTHORIZED" && envelope.Code != "DELEGATION_REVOKED" {
			t.Fatalf("revoked worker delegation code = %q, want UNAUTHORIZED or DELEGATION_REVOKED", envelope.Code)
		}
	})

	t.Run("CE31_blob_multipart_spoof_rejection", func(t *testing.T) {
		t.Parallel()
		f := newStage9IngestFixture(t)
		for _, tc := range []struct {
			name    string
			payload []byte
		}{
			{"drawing-spoof.pdf", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)},
			{"report-spoof.pdf", []byte(`<!DOCTYPE html><html><body><script>alert(1)</script></body></html>`)},
			{"script-spoof.pdf", []byte("const benign = 1;\nconsole.log(benign);\n")},
		} {
			rec := stage9UploadBlob(t, f.api.handler, adminHeaders(), "/sales", tc.name, tc.payload)
			assertIngestError(t, rec.Code, rec.Body.Bytes(), http.StatusBadRequest, "INVALID_INPUT")
			envelope := decodeIngestError(t, rec.Body.Bytes())
			if !strings.Contains(envelope.Message, "unsupported media type") {
				t.Fatalf("%s rejection message = %q, want unsupported media type", tc.name, envelope.Message)
			}
			if bytes.Contains(rec.Body.Bytes(), []byte("blob_id")) {
				t.Fatalf("%s rejection leaked a BlobID: %s", tc.name, rec.Body.String())
			}
		}
		validPDF := append([]byte("%PDF-1.4\n"), bytes.Repeat([]byte("0"), 256)...)
		pdfRec := stage9UploadBlob(t, f.api.handler, adminHeaders(), "/sales", "valid.pdf", validPDF)
		if pdfRec.Code != http.StatusCreated {
			t.Fatalf("valid PDF upload = %d %s, want 201", pdfRec.Code, pdfRec.Body.String())
		}
		if meta := stage6Decode[blob.BlobMeta](t, pdfRec.Body.Bytes()); meta.BlobID == "" || meta.SpacePath != "/sales" {
			t.Fatalf("valid PDF blob meta = %+v", meta)
		}
		for _, tc := range []struct {
			name string
			data []byte
		}{
			{"notes.md", []byte("# Notes\n\nPlain markdown.\n")},
			{"notes.txt", []byte("Plain text.\n")},
		} {
			rec := stage9UploadBlob(t, f.api.handler, adminHeaders(), "/sales", tc.name, tc.data)
			if rec.Code != http.StatusCreated {
				t.Fatalf("%s upload = %d %s, want 201", tc.name, rec.Code, rec.Body.String())
			}
			if meta := stage6Decode[blob.BlobMeta](t, rec.Body.Bytes()); meta.BlobID == "" || meta.SpacePath != "/sales" {
				t.Fatalf("%s blob meta = %+v", tc.name, meta)
			}
		}
	})

	t.Run("CE33_overlay_items_vault_redaction_and_mcp_cas", stage9CE33OverlayItemsRedactionAndMCPCAS)
	t.Run("CE31_wiki_append_multisource_and_second_save", stage9CE31WikiAppendMultisourceAndSecondSave)
}

func stage9WaitOutbox(t *testing.T, api *testAPI) {
	t.Helper()
	if api.cluster == nil {
		return
	}
	if err := api.cluster.WaitOutboxDrained(4 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
}

func stage9IssueDelegation(t *testing.T, api *testAPI, headers map[string]string, spacePrefix string) string {
	t.Helper()
	raw := v2Call(t, api, http.MethodPost, "/api/v1/auth/delegations", headers, server.DelegationCreateReq{
		AgentID: "agent:stage9",
		Scopes: []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeDraftWrite,
		},
		SpacePrefix: spacePrefix,
		TTLSeconds:  3600,
	}, http.StatusCreated)
	issued := stage6Decode[collab.IssuedDelegation](t, raw)
	if !strings.HasPrefix(issued.Token, ingest.DelegationTokenPrefix) {
		t.Fatalf("issued token %q missing erya_dlg_ prefix", issued.Token)
	}
	return issued.Token
}

func stage9CE30SameAsCanonicalAndCandidateCatalog(t *testing.T) {
	t.Parallel()
	api, _ := stage9OverlayAPI(t, "/sales")
	const (
		canonicalID   = "公司:星海"
		lowMentionID  = "mention:aaa-star"
		ambigMention  = "mention:ambig-star"
		sameAsLinkID  = "link:same-as-star"
		possiblyLink  = "link:possibly-star"
		otherPersonID = "person:star-peer"
	)
	overlayRegisterEntity(t, api, "/sales", canonicalID, domain.VisibilityPublic)
	overlayRegisterEntity(t, api, "/sales", otherPersonID, domain.VisibilityPublic)
	factTerm := spaceTerm("stage9_related", domain.TermPredicate, []domain.RoleDef{
		{Name: "subject", EntityKind: "person"},
		{Name: "object", EntityKind: "person"},
	}, true)
	factTerm.OriginSpace = "/sales"
	v2Call(t, api, http.MethodPost, "/api/v1/spaces/mutations", adminHeaders(), map[string]any{
		"space_path": "/sales",
		"summary":    "seed CE-30 reasoning fact predicate",
		"mutation":   domain.WriteMutation{Terms: []domain.TermDef{factTerm}},
	}, http.StatusOK)

	t.Run("same_as_prefers_formal_chinese_entity_over_low_lexical_surface_only", func(t *testing.T) {
		detail := stage9CreateOverlay(t, api, adminHeaders(), "/sales", "CE-30 SAME_AS")
		obs := spaceTestObservation("obs:same-as-star", "/sales", "星海即公司:星海", adminPrincipal)
		mention := spaceTestMention(lowMentionID, obs.ID, "person", "星海")
		mention.SurfaceOnly = true
		link := domain.MentionLink{
			ID: sameAsLinkID, ObsID: obs.ID, LeftMentionID: lowMentionID, RightMentionID: canonicalID,
			Kind: domain.MentionSameAs, Author: adminPrincipal,
		}
		claim := spaceTestClaim("claim:alias-fact", obs.ID, "stage9_related",
			[]string{lowMentionID, otherPersonID}, domain.PolarityPositive, adminPrincipal)
		items := []domain.OverlayItem{
			{Kind: domain.ItemObservation, Observation: &obs},
			{Kind: domain.ItemMention, Mention: &mention},
			{Kind: domain.ItemMentionLink, MentionLink: &link},
			{Kind: domain.ItemClaim, Claim: &claim},
		}
		path := overlayAPIPath + "/" + detail.OverlayID
		overlayViewBatch(t, api, path, 0, false, items)
		graphRes := overlayViewRequest(t, api, http.MethodGet, path+"/graph-diff?include_working=true&diff_only=false", adminHeaders(), nil)
		graphRes.requireStatus(t, http.StatusOK)
		graph := stage6Decode[candidateGraph104](t, graphRes.body)
		if node := graph.node(lowMentionID); node.EntityID != "" {
			t.Fatalf("SAME_AS surface-only mention leaked as separate graph node: %+v", node)
		}
		if node := graph.node(canonicalID); node.EntityID != canonicalID {
			t.Fatalf("graph did not project the formal canonical entity %q: %s", canonicalID, graphRes.body)
		}
		if edges := candidateGraphEdges104(graph, lowMentionID, canonicalID); len(edges) != 0 {
			t.Fatalf("SAME_AS edge must not project as a candidate edge: %+v", edges)
		}
		wantEdges := [][2]string{{canonicalID, otherPersonID}, {otherPersonID, canonicalID}}
		for _, ends := range wantEdges {
			found := false
			for _, edge := range graph.Edges {
				if edge.From == ends[0] && edge.To == ends[1] && edge.Predicate == "stage9_related" {
					found = true
				}
				if edge.Predicate == "stage9_related" &&
					(edge.From == lowMentionID || edge.To == lowMentionID) {
					t.Fatalf("graph-diff fact edge leaked alias %q: %+v", lowMentionID, edge)
				}
			}
			if !found {
				t.Fatalf("graph-diff missing canonical fact edge %q --stage9_related--> %q: %s",
					ends[0], ends[1], graphRes.body)
			}
		}

		v2Call(t, api, http.MethodPost, path+"/submit-review", adminHeaders(), map[string]any{"expected_overlay_rev": 1}, http.StatusOK)
		status, raw := triggerOverlayApply(t, api, detail.OverlayID, 1)
		if status != http.StatusOK {
			t.Fatalf("apply SAME_AS overlay = %d %s", status, raw)
		}
		state := mustQuerySpace(t, api, adminHeaders(), map[string]any{"space_path": "/sales", "kind": "RAW_STATE"}).State
		resolution := domain.ResolveCanonicalMentions(state.Ledger, 0)
		if resolution.CanonicalByMention[lowMentionID] != canonicalID {
			t.Fatalf("canonical for %q = %q, want formal Chinese %q (all=%+v)", lowMentionID,
				resolution.CanonicalByMention[lowMentionID], canonicalID, resolution.CanonicalByMention)
		}
		if !slices.Contains(resolution.ClusterMembers[canonicalID], lowMentionID) {
			t.Fatalf("cluster members for %q = %v, want %q included", canonicalID, resolution.ClusterMembers[canonicalID], lowMentionID)
		}
		status, evalRaw := api.do(t, http.MethodPost, "/api/v1/spaces/query", adminHeaders(), map[string]any{
			"space_path": "/sales", "kind": "EVAL_SNAPSHOT",
		})
		if status != http.StatusOK {
			t.Fatalf("EVAL_SNAPSHOT query = %d %s, want 200", status, evalRaw)
		}
		var evalResp struct {
			Snapshot *domain.EvalSnapshot `json:"snapshot"`
		}
		if err := json.Unmarshal(evalRaw, &evalResp); err != nil || evalResp.Snapshot == nil {
			t.Fatalf("decode EVAL_SNAPSHOT %s: %v", evalRaw, err)
		}
		fact := domain.QueryFactStatus(*evalResp.Snapshot, "stage9_related", canonicalID, otherPersonID)
		if fact.Status != domain.StatusSupported || !slices.Equal(fact.Args, []string{canonicalID, otherPersonID}) {
			t.Fatalf("canonical EVAL_SNAPSHOT fact = %+v, want SUPPORTED args [%q %q]", fact, canonicalID, otherPersonID)
		}
		if wrong := domain.QueryFactStatus(*evalResp.Snapshot, "stage9_related", lowMentionID, otherPersonID); wrong.Status == domain.StatusSupported {
			t.Fatalf("EVAL_SNAPSHOT reported alias as fact entity: %+v", wrong)
		}
		foundReasoningFact := false
		for _, candidate := range evalResp.Snapshot.Facts {
			if candidate.Predicate != "stage9_related" {
				continue
			}
			foundReasoningFact = true
			if slices.Contains(candidate.Args, lowMentionID) {
				t.Fatalf("serialized reasoning fact retained alias %q: %+v", lowMentionID, candidate)
			}
			if !slices.Contains(candidate.Args, canonicalID) {
				t.Fatalf("serialized reasoning fact missing canonical %q: %+v", canonicalID, candidate)
			}
		}
		if !foundReasoningFact {
			t.Fatalf("EVAL_SNAPSHOT contains no stage9_related fact: %+v", evalResp.Snapshot.Facts)
		}
	})

	t.Run("possibly_same_unregistered_mention_is_candidate_and_never_registers_catalog_shell", func(t *testing.T) {
		detail := stage9CreateOverlay(t, api, adminHeaders(), "/sales", "CE-30 POSSIBLY_SAME")
		obs := spaceTestObservation("obs:possibly-star", "/sales", "星海可能指公司:星海", adminPrincipal)
		mention := spaceTestMention(ambigMention, obs.ID, "person", "星海")
		mention.SurfaceOnly = true
		link := domain.MentionLink{
			ID: possiblyLink, ObsID: obs.ID, LeftMentionID: ambigMention, RightMentionID: canonicalID,
			Kind: domain.MentionPossiblySame, Author: adminPrincipal,
		}
		items := []domain.OverlayItem{
			{Kind: domain.ItemObservation, Observation: &obs},
			{Kind: domain.ItemMention, Mention: &mention},
			{Kind: domain.ItemMentionLink, MentionLink: &link},
		}
		path := overlayAPIPath + "/" + detail.OverlayID
		overlayViewBatch(t, api, path, 0, false, items)
		graphRes := overlayViewRequest(t, api, http.MethodGet, path+"/graph-diff?include_working=true&diff_only=false", adminHeaders(), nil)
		graphRes.requireStatus(t, http.StatusOK)
		graph := stage6Decode[candidateGraph104](t, graphRes.body)
		node := graph.node(ambigMention)
		requireCandidateNode104(t, node, ambigMention, "ADDED", "星海")
		requireCandidateEdges104(t, graph, ambigMention, canonicalID, "ADDED")

		before, _ := fetchCatalog(t, api, adminHeaders())
		if _, found := before.Catalog.EntityRegistry[ambigMention]; found {
			t.Fatalf("catalog registered unresolved mention before apply: %+v", before.Catalog.EntityRegistry[ambigMention])
		}
		v2Call(t, api, http.MethodPost, path+"/submit-review", adminHeaders(), map[string]any{"expected_overlay_rev": 1}, http.StatusOK)
		status, raw := triggerOverlayApply(t, api, detail.OverlayID, 1)
		if status != http.StatusOK {
			t.Fatalf("apply POSSIBLY_SAME overlay = %d %s", status, raw)
		}
		stage9WaitOutbox(t, api)
		after, _ := fetchCatalog(t, api, adminHeaders())
		if entry, found := after.Catalog.EntityRegistry[ambigMention]; found {
			t.Fatalf("catalog registered empty shell for candidate mention: %+v", entry)
		}
		if footprints := after.Catalog.EntityFootprints[ambigMention]; len(footprints) != 0 {
			t.Fatalf("catalog created footprints for candidate mention: %+v", footprints)
		}
		if _, found := after.Catalog.EntityRegistry[canonicalID]; !found {
			t.Fatalf("catalog lost the formal canonical entity %q", canonicalID)
		}
		state := mustQuerySpace(t, api, adminHeaders(), map[string]any{"space_path": "/sales", "kind": "RAW_STATE"}).State
		persistedMention, ok := state.Ledger.Mentions[ambigMention]
		if !ok || !persistedMention.SurfaceOnly || persistedMention.SurfaceText != "星海" {
			t.Fatalf("persisted candidate mention = %+v (ok=%v)", persistedMention, ok)
		}
		persistedLink := state.Ledger.MentionLinks[possiblyLink]
		if persistedLink.Kind != domain.MentionPossiblySame || persistedLink.LeftMentionID != ambigMention || persistedLink.RightMentionID != canonicalID {
			t.Fatalf("persisted candidate link = %+v", persistedLink)
		}
	})
}

func stage9CE33OverlayItemsRedactionAndMCPCAS(t *testing.T) {
	t.Parallel()
	api, _ := stage9OverlayAPI(t, "/sales", "/vault")
	setTestVaultFence(t, api, adminHeaders(), "/vault", true)
	grantTestPermission(t, api, adminHeaders(), "/vault", "user:admin", int(domain.PermAll))
	grantTestPermission(t, api, adminHeaders(), "/", "user:alice", int(domain.PermRead))
	grantTestPermission(t, api, adminHeaders(), "/general", "user:alice", int(domain.PermRead))
	grantTestPermission(t, api, adminHeaders(), "/sales", "user:alice", int(domain.PermRead|domain.PermWrite))
	setIngestAgentCeiling(t, api, "agent:stage9", domain.PermRead|domain.PermWrite, "/")
	overlayRegisterEntity(t, api, "/sales", "person:public", domain.VisibilityPublic)
	overlayRegisterEntity(t, api, "/sales", "person:public2", domain.VisibilityPublic)
	overlayRegisterEntity(t, api, "/vault", "org:secret", domain.VisibilityPrivate)

	alice := headersFor(protocol.PrincipalUser, "user:alice")
	detail := stage9CreateOverlay(t, api, adminHeaders(), "/sales", "CE-33 redaction")
	const (
		vaultObsID    = "obs:vault-secret"
		hiddenLinkID  = "peerlink-hidden-vault"
		visibleLinkID = "peerlink-visible"
	)
	visibleObs := spaceTestObservation("obs:public", "/sales", "Public evidence", adminPrincipal)
	citingObs := spaceTestObservation("obs:public-citing", "/sales", "Cites a vault observation", adminPrincipal)
	citingObs.CitesObsIDs = []string{vaultObsID}
	claim := domain.Claim{
		ID: "claim:redaction", ObsID: visibleObs.ID, Predicate: "related",
		ArgMentionIDs: []string{"person:public", "org:secret"}, Polarity: domain.PolarityPositive, Author: adminPrincipal,
	}
	visibleLink := domain.ProposePeerLinkReq{
		LinkID: visibleLinkID, SourceSpacePath: "/sales", SourceEntityID: "person:public",
		TargetSpacePath: "/sales", TargetEntityID: "person:public2", Predicate: "related",
		EvidenceOriginSpace: "/sales", EvidenceClaimID: claim.ID,
	}
	hiddenLink := domain.ProposePeerLinkReq{
		LinkID: hiddenLinkID, SourceSpacePath: "/sales", SourceEntityID: "person:public",
		TargetSpacePath: "/vault", TargetEntityID: "org:secret", Predicate: "related",
		EvidenceOriginSpace: "/sales", EvidenceClaimID: claim.ID,
	}
	items := []domain.OverlayItem{
		{Kind: domain.ItemObservation, Observation: &visibleObs},
		{Kind: domain.ItemObservation, Observation: &citingObs},
		{Kind: domain.ItemClaim, Claim: &claim},
		overlayWikiItem("person:public", "# Public\n\nVisible wiki body.\n", 0, false),
		{Kind: domain.ItemPeerLinkPropose, PeerLinkPropose: &visibleLink},
		{Kind: domain.ItemPeerLinkPropose, PeerLinkPropose: &hiddenLink},
	}
	path := overlayAPIPath + "/" + detail.OverlayID
	overlayViewBatch(t, api, path, 0, false, items)

	secrets := []string{"/vault", "org:secret", vaultObsID, hiddenLinkID}
	rest := overlayItemsGET(t, api, path, "?limit=200", alice)
	rest.requireStatus(t, http.StatusOK)
	page := readOverlayItemsPage(t, rest, 5, 200, 0, 1, false)
	for _, secret := range secrets {
		if bytes.Contains(rest.body, []byte(secret)) {
			t.Fatalf("REST /items leaked %q: %s", secret, rest.body)
		}
	}
	foundHidden, foundVisible := false, false
	for _, row := range page.Items {
		if row.Item.PeerLinkPropose != nil {
			switch row.Item.PeerLinkPropose.LinkID {
			case hiddenLinkID:
				foundHidden = true
			case visibleLinkID:
				foundVisible = true
			}
		}
	}
	if foundHidden || !foundVisible {
		t.Fatalf("redacted peer links: hidden=%v visible=%v page=%+v", foundHidden, foundVisible, page.Items)
	}

	token := stage9IssueDelegation(t, api, alice, "/sales")
	delegationHeaders := map[string]string{server.HeaderDelegationToken: token}
	mcpRaw := stage9MCP(t, api.handler, delegationHeaders, "overlay_items_list", map[string]any{
		"overlay_id": detail.OverlayID, "limit": 200,
	}, false)
	for _, secret := range secrets {
		if bytes.Contains(mcpRaw, []byte(secret)) {
			t.Fatalf("MCP overlay_items_list leaked %q: %s", secret, mcpRaw)
		}
	}
	mcpPage := stage6Decode[overlayItemsPage](t, mcpRaw)
	if mcpPage.Total == nil || *mcpPage.Total != 5 || len(mcpPage.Items) != 5 ||
		page.Total == nil || *mcpPage.Total != *page.Total || len(mcpPage.Items) != len(page.Items) {
		t.Fatalf("MCP page total=%v items=%d, want filtered visible 5 (REST total=%v items=%d): %s",
			mcpPage.Total, len(mcpPage.Items), page.Total, len(page.Items), mcpRaw)
	}

	reworkObs := spaceTestObservation("obs:rework-v2", "/sales", "MCP rework evidence", adminPrincipal)
	stage9MCP(t, api.handler, adminHeaders(), "overlay_batch_write", map[string]any{
		"overlay_id": detail.OverlayID, "stage_only": true,
		"items": []domain.OverlayItem{{Kind: domain.ItemObservation, Observation: &reworkObs}},
	}, false)
	checkpointRaw := stage9MCP(t, api.handler, adminHeaders(), "overlay_checkpoint", map[string]any{
		"overlay_id": detail.OverlayID, "expected_overlay_rev": 1, "summary": "MCP rework v2",
	}, false)
	revision := stage6Decode[domain.OverlayRevision](t, checkpointRaw)
	if revision.Rev != 2 || revision.ParentRev != 1 || revision.ItemCount != 1 {
		t.Fatalf("MCP rework revision = %+v, want rev 2 parent 1 with 1 staged item", revision)
	}
	stage9MCP(t, api.handler, adminHeaders(), "overlay_submit_review", map[string]any{
		"overlay_id": detail.OverlayID, "expected_overlay_rev": 2,
	}, false)
	staleRaw := stage9MCP(t, api.handler, adminHeaders(), "overlay_apply", map[string]any{
		"overlay_id": detail.OverlayID, "expected_overlay_rev": 1,
	}, true)
	problem := stage6Decode[server.APIError](t, staleRaw)
	if problem.Code != server.ErrCodeStaleOverlayRevision {
		t.Fatalf("stale MCP Apply code = %q, want %q (%s)", problem.Code, server.ErrCodeStaleOverlayRevision, staleRaw)
	}
	restStaleStatus, restStaleRaw := overlayRequest(t, api, http.MethodPost,
		overlayAPIPath+"/"+detail.OverlayID+"/apply", map[string]any{"expected_overlay_rev": 1})
	assertIngestError(t, restStaleStatus, restStaleRaw, http.StatusConflict, server.ErrCodeStaleOverlayRevision)
	after := stage6Decode[server.OverlayDetail](t, v2Call(t, api, http.MethodGet, path, adminHeaders(), nil, http.StatusOK))
	if after.CurrentRev != 2 || after.Status != domain.OverlayPendingReview {
		t.Fatalf("stale Apply mutated overlay: %+v", after)
	}
}

// TestStage9E2E_UploadMdCompileOverlayMCPReworkAndApply follows one uploaded
// Markdown attachment through the full Stage 9 acceptance path: multipart
// upload -> POST /overlays/ingest -> deterministic executor/harness compile
// into v1 -> MCP overlay_items_list inspection -> MCP rework to v2 -> Owner
// Apply v2 -> ordinary human Wiki PUT and read-back.
func TestStage9E2E_UploadMdCompileOverlayMCPReworkAndApply(t *testing.T) {
	f := newStage9IngestFixture(t)

	const (
		entityID     = "entity:acme"
		sourceID     = "source:stage9-e2e"
		taskKey      = "ingest:stage9-e2e-upload-md"
		baseMarkdown = "# Acme\n\nExisting coverage.\n"
	)
	entityKind := spaceTerm("entity", domain.TermEntityKind, nil, true)
	entityKind.OriginSpace = "/sales"
	metric := spaceTerm("metric", domain.TermPredicate, []domain.RoleDef{
		{Name: "subject", EntityKind: "entity"},
		{Name: "value", EntityKind: "string"},
	}, true)
	metric.OriginSpace = "/sales"
	v2Call(t, f.api, http.MethodPost, "/api/v1/spaces/mutations", adminHeaders(), map[string]any{
		"space_path": "/sales",
		"summary":    "seed Stage 9 E2E ontology",
		"mutation":   domain.WriteMutation{Terms: []domain.TermDef{entityKind, metric}},
	}, http.StatusOK)
	overlayRegisterEntity(t, f.api, "/sales", entityID, domain.VisibilityPublic)
	overlayPublishBaseWiki(t, f.api, entityID, baseMarkdown, 0)

	// 1. Upload the Markdown attachment through the real multipart route.
	construct := []byte("# Acme report\n\nAcme reports metric 42.\n")
	blobRec := stage9UploadBlob(t, f.api.handler, adminHeaders(), "/sales", "acme-report.md", construct)
	if blobRec.Code != http.StatusCreated {
		t.Fatalf("multipart upload .md = %d %s", blobRec.Code, blobRec.Body.String())
	}
	sourceBlob := stage6Decode[blob.BlobMeta](t, blobRec.Body.Bytes())
	if sourceBlob.BlobID == "" || sourceBlob.SpacePath != "/sales" {
		t.Fatalf("uploaded blob meta = %+v", sourceBlob)
	}

	// 2. Submit the uploaded BlobID through POST /overlays/ingest.
	submitPayload := ingestSubmitPayload("/sales", map[string]any{
		"source_id": sourceID,
		"blob_id":   sourceBlob.BlobID,
		"filename":  "acme-report.md",
	})
	submitPayload["batch_title"] = "Stage 9 E2E upload"
	submitPayload["idempotency_key"] = taskKey
	status, submitRaw := f.api.do(t, http.MethodPost, ingestAPIPath, adminHeaders(), submitPayload)
	if status != http.StatusAccepted {
		t.Fatalf("POST %s = %d %s", ingestAPIPath, status, submitRaw)
	}
	accepted := stage6Decode[ingestAcceptedResp](t, submitRaw)
	if accepted.TaskID == "" || accepted.SpacePath != "/sales" || accepted.IdempotencyKey != taskKey {
		t.Fatalf("ingest submit response = %+v", accepted)
	}

	// 3. The dispatched nib task carries the same BlobID and a delegation token.
	submission, ok := f.nib.firstSubmission()
	if !ok {
		t.Fatal("nib did not receive the ingest submission")
	}
	if submission.Spec.Executor != ingest.ExecutorName {
		t.Fatalf("dispatched executor = %q, want %q", submission.Spec.Executor, ingest.ExecutorName)
	}
	dispatched, err := ingest.DecodeIngestTaskPayload(submission.Spec.Payload)
	if err != nil {
		t.Fatalf("decode dispatched ingest payload: %v", err)
	}
	if dispatched.Spec.TaskID == "" || len(dispatched.Spec.Sources) != 1 ||
		dispatched.Spec.Sources[0].BlobID != sourceBlob.BlobID ||
		dispatched.Spec.Sources[0].SourceID != sourceID {
		t.Fatalf("dispatched spec = %+v, want single source with blob %q (REST task %q)",
			dispatched.Spec, sourceBlob.BlobID, accepted.TaskID)
	}
	if !strings.HasPrefix(dispatched.DelegationToken, ingest.DelegationTokenPrefix) {
		t.Fatalf("dispatched delegation token = %q", dispatched.DelegationToken)
	}

	// 4. Execute the dispatched task deterministically against the real API.
	recorder := &stage9RecordingHandler{next: f.api.handler}
	srv := httptest.NewServer(recorder)
	t.Cleanup(srv.Close)

	ir := ingest.ExtractionIR{
		Sources: []ingest.ExtractedSource{{SourceID: sourceID, Excerpt: "Acme reports metric 42."}},
		Entities: []ingest.ExtractedEntity{
			{Action: "APPEND_EXISTING", EntityID: entityID},
			{Action: "AMBIGUOUS_MENTION", SurfaceText: "Acme", SourceRef: sourceID, PossiblySameTargets: []string{entityID}},
		},
		Claims: []ingest.ExtractedClaim{{
			Predicate: "metric",
			Args:      []ingest.ExtractedArg{{EntityID: entityID}, {Scalar: "42"}},
			Polarity:  "SUPPORT",
			SourceRef: sourceID,
			Excerpt:   "Acme reports metric 42.",
		}},
	}
	harness := &stage9ScriptedHarness{responses: []string{string(stage9JSONBytes(t, ir))}}
	exec := ingest.NewExecutor(ingest.WithHarnessRunner(harness))
	task := stage9ExecutorTask(t, dispatched.Spec, srv.URL, dispatched.DelegationToken,
		ingest.HarnessConfig{BinPath: "/bin/true", WorkDir: t.TempDir()}, 1)
	outcome, err := exec.Execute(context.Background(), task, nil)
	if err != nil {
		t.Fatalf("execute dispatched ingest task: %v", err)
	}
	if outcome.Status != model.TaskStatusSucceeded {
		t.Fatalf("ingest outcome = %+v, want succeeded", outcome)
	}
	if got := harness.callCount(); got != 1 {
		t.Fatalf("harness calls = %d, want 1", got)
	}

	// 5. Follow the overlay returned to the real worker.
	creates := recorder.matching(http.MethodPost, overlayAPIPath)
	if len(creates) != 1 {
		t.Fatalf("overlay create calls = %d, want 1", len(creates))
	}
	overlayID := stage9OverlayIDFromCreateExchange(t, creates[0])
	overlayPath := overlayAPIPath + "/" + overlayID
	v1Detail := stage6Decode[server.OverlayDetail](t, v2Call(t, f.api, http.MethodGet, overlayPath, adminHeaders(), nil, http.StatusOK))
	if v1Detail.OverlayID != overlayID || v1Detail.CurrentRev != 1 || v1Detail.Status != domain.OverlayPendingReview {
		t.Fatalf("v1 overlay detail = %+v, want rev 1 pending review", v1Detail)
	}

	// 6. Inspect v1 through MCP: BlobID, ambiguous candidate, wiki prefix.
	mcpV1Raw := stage9MCP(t, f.api.handler, adminHeaders(), "overlay_items_list", map[string]any{
		"overlay_id": overlayID, "limit": 200,
	}, false)
	v1Page := stage6Decode[overlayItemsPage](t, mcpV1Raw)
	var (
		v1Obs      *domain.Observation
		v1Claim    *domain.Claim
		v1Mention  *domain.ScopedMention
		v1Possible *domain.MentionLink
		v1Wiki     *domain.OverlayWikiDoc
	)
	for i := range v1Page.Items {
		item := v1Page.Items[i].Item
		switch item.Kind {
		case domain.ItemObservation:
			if item.Observation != nil && item.Observation.BlobID == sourceBlob.BlobID {
				obs := *item.Observation
				v1Obs = &obs
			}
		case domain.ItemClaim:
			if item.Claim != nil && item.Claim.Predicate == "metric" {
				claim := *item.Claim
				v1Claim = &claim
			}
		case domain.ItemMention:
			if item.Mention != nil && item.Mention.SurfaceText == "Acme" && item.Mention.SurfaceOnly {
				mention := *item.Mention
				v1Mention = &mention
			}
		case domain.ItemMentionLink:
			if item.MentionLink != nil && item.MentionLink.Kind == domain.MentionPossiblySame &&
				item.MentionLink.RightMentionID == entityID {
				link := *item.MentionLink
				v1Possible = &link
			}
		case domain.ItemWikiDoc:
			if item.WikiDoc != nil && item.WikiDoc.EntityID == entityID {
				wiki := *item.WikiDoc
				v1Wiki = &wiki
			}
		}
	}
	if v1Obs == nil || v1Claim == nil || v1Claim.ObsID != v1Obs.ID {
		t.Fatalf("v1 observation/claim binding = obs %+v claim %+v", v1Obs, v1Claim)
	}
	if v1Mention == nil || v1Possible == nil || v1Possible.LeftMentionID != v1Mention.ID ||
		v1Possible.ObsID != v1Obs.ID {
		t.Fatalf("v1 ambiguous candidate = mention %+v link %+v", v1Mention, v1Possible)
	}
	if v1Wiki == nil || v1Wiki.BaseVersion != 1 || !strings.HasPrefix(v1Wiki.ContentMarkdown, baseMarkdown) {
		t.Fatalf("v1 wiki prefix = %+v, base=%q", v1Wiki, baseMarkdown)
	}
	graphRes := overlayViewRequest(t, f.api, http.MethodGet,
		overlayPath+"/graph-diff?include_working=true&diff_only=false", adminHeaders(), nil)
	graphRes.requireStatus(t, http.StatusOK)
	graph := stage6Decode[candidateGraph104](t, graphRes.body)
	mentionNode := graph.node(v1Mention.ID)
	if mentionNode.EntityID != v1Mention.ID || mentionNode.Status != "ADDED" ||
		!mentionNode.Unregistered || mentionNode.SurfaceText != "Acme" || mentionNode.EntityKind != "entity" {
		t.Fatalf("ambiguous mention graph node = %+v, want ADDED unregistered entity mention %q", mentionNode, v1Mention.ID)
	}
	requireCandidateEdges104(t, graph, v1Mention.ID, entityID, "ADDED")

	// 7. Rework the same overlay to v2 through MCP.
	reworkedWiki := *v1Wiki
	reworkedWiki.ContentMarkdown = v1Wiki.ContentMarkdown + "\n\nMCP rework v2 note.\n"
	stage9MCP(t, f.api.handler, adminHeaders(), "overlay_batch_write", map[string]any{
		"overlay_id": overlayID, "stage_only": true,
		"items": []domain.OverlayItem{{Kind: domain.ItemWikiDoc, WikiDoc: &reworkedWiki}},
	}, false)
	checkpointRaw := stage9MCP(t, f.api.handler, adminHeaders(), "overlay_checkpoint", map[string]any{
		"overlay_id": overlayID, "expected_overlay_rev": 1, "summary": "Stage 9 E2E MCP rework v2",
	}, false)
	revision := stage6Decode[domain.OverlayRevision](t, checkpointRaw)
	if revision.Rev != 2 || revision.ParentRev != 1 || revision.ItemCount != 1 {
		t.Fatalf("MCP rework revision = %+v, want rev 2 parent 1 with 1 staged item", revision)
	}
	v2Detail := stage6Decode[server.OverlayDetail](t, v2Call(t, f.api, http.MethodGet, overlayPath, adminHeaders(), nil, http.StatusOK))
	if v2Detail.CurrentRev != 2 || v2Detail.Status != domain.OverlayPendingReview {
		t.Fatalf("v2 overlay detail = %+v, want rev 2 pending review", v2Detail)
	}

	// 8. Owner applies v2.
	applyStatus, applyRaw := triggerOverlayApply(t, f.api, overlayID, 2)
	if applyStatus != http.StatusOK {
		t.Fatalf("Owner apply v2 = %d %s", applyStatus, applyRaw)
	}
	stage9WaitOutbox(t, f.api)
	applied := stage6Decode[server.WikiReadResp](t, v2Call(t, f.api, http.MethodGet,
		wikiAPI+url.PathEscape(entityID), adminHeaders(), nil, http.StatusOK))
	if applied.Version != 2 || applied.ContentMarkdown != reworkedWiki.ContentMarkdown ||
		!strings.HasPrefix(applied.ContentMarkdown, baseMarkdown) {
		t.Fatalf("applied v2 wiki = v%d\n%s", applied.Version, applied.ContentMarkdown)
	}
	state := mustQuerySpace(t, f.api, adminHeaders(), map[string]any{"space_path": "/sales", "kind": "RAW_STATE"}).State
	if state == nil {
		t.Fatal("RAW_STATE query returned nil state")
	}
	persistedObs, ok := state.Ledger.Observations[v1Obs.ID]
	if !ok || persistedObs.BlobID != sourceBlob.BlobID {
		t.Fatalf("persisted observation %q = %+v (ok=%v), want BlobID %q",
			v1Obs.ID, persistedObs, ok, sourceBlob.BlobID)
	}
	persistedClaim, ok := state.Ledger.Claims[v1Claim.ID]
	if !ok || persistedClaim.ObsID != v1Obs.ID {
		t.Fatalf("persisted claim %q = %+v (ok=%v), want obs %q", v1Claim.ID, persistedClaim, ok, v1Obs.ID)
	}
	afterCatalog, _ := fetchCatalog(t, f.api, adminHeaders())
	if _, found := afterCatalog.Catalog.EntityRegistry[v1Mention.ID]; found {
		t.Fatalf("ambiguous mention %q registered as catalog entity", v1Mention.ID)
	}

	// 9. Human ordinary Wiki PUT after Apply and read-back without binding errors.
	humanMarkdown := applied.ContentMarkdown + "\n\nHuman editor follow-up after Owner apply.\n"
	putStatus, putRaw := overlayRequest(t, f.api, http.MethodPut, wikiAPI+url.PathEscape(entityID), server.WikiPutReq{
		BaseVersion: applied.Version, ContentMarkdown: humanMarkdown, Summary: "Stage 9 E2E human follow-up",
	})
	if putStatus != http.StatusOK {
		t.Fatalf("human Wiki PUT = %d %s", putStatus, putRaw)
	}
	readback := stage6Decode[server.WikiReadResp](t, v2Call(t, f.api, http.MethodGet,
		wikiAPI+url.PathEscape(entityID), adminHeaders(), nil, http.StatusOK))
	if readback.Version != applied.Version+1 || readback.ContentMarkdown != humanMarkdown ||
		!strings.HasPrefix(readback.ContentMarkdown, baseMarkdown) {
		t.Fatalf("human Wiki readback = v%d\n%s", readback.Version, readback.ContentMarkdown)
	}
	for _, response := range [][]byte{applyRaw, putRaw} {
		for _, forbidden := range []string{"MISMATCHED_BINDING", "MISSING_LINK_BINDING", "ROLE_MISMATCH"} {
			if bytes.Contains(response, []byte(forbidden)) {
				t.Fatalf("E2E response contains %s: %s", forbidden, response)
			}
		}
	}
}

// TestStage9Ingest_Adversarial is the consolidated CI counterexample matrix
// for Stage 9. It maps the adversarial-testing 5-probe bug-escape matrix:
//   - Probe 1 (sibling entrypoints/background loops): CE-32 (executor
//     eval/repair never calls Apply and repair only diffs the target overlay)
//     and CE-30 (production EVAL_SNAPSHOT after apply).
//   - Probe 2 (shared key-space/quota collision): CE-34 (idempotency key
//     reuses one overlay with zero 409 conflicts).
//   - Probe 3 (independent oracles/lifecycle survival): CE-31 (per-claim
//     source/observation bindings plus persisted PeerLink/Wiki IDs) and the
//     E2E happy path (single BlobID carried end to end).
//   - Probe 4 (fault-rollback/cancellation/replay): CE-32 failing second eval
//     leaves no v3/Apply, and CE-34 crash recovery leaves exactly one overlay.
//   - Probe 5 (zero-bypass external seam/production assembly): CE-29 (real
//     server/CLI token wiring and production harness launch) and CE-30
//     (canonical ID in graph-diff and EVAL_SNAPSHOT, not only a helper).
//
// CE-29, CE-31 and CE-33 security assertions live in
// TestStage9SecurityMatrix_CE29_CE31_CE33; CE-33 filtered-total and MCP CAS
// assertions live there; the happy path lives in
// TestStage9E2E_UploadMdCompileOverlayMCPReworkAndApply.
func TestStage9Ingest_Adversarial(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"CE30_chinese_same_as_and_unregistered_possibly_same", stage9CE30SameAsCanonicalAndCandidateCatalog},
		{"CE32_invalid_rule_single_repair", stage9CE32InvalidRuleSingleRepair},
		{"CE32_repair_hard_cap", stage9CE32RepairHardCap},
		{"CE34_worker_crash_idempotent_recovery", stage9CE34CrashIdempotencyRecovery},
	} {
		t.Run(tc.name, tc.run)
	}
}

type stage9HTTPExchange struct {
	Method   string
	Path     string
	Status   int
	Request  []byte
	Response []byte
}

type stage9RecordingHandler struct {
	next      http.Handler
	mu        sync.Mutex
	exchanges []stage9HTTPExchange
}

func (h *stage9RecordingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var requestBody []byte
	if r.Body != nil {
		requestBody, _ = io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(requestBody))
	}
	rec := httptest.NewRecorder()
	h.next.ServeHTTP(rec, r)
	h.mu.Lock()
	h.exchanges = append(h.exchanges, stage9HTTPExchange{
		Method:   r.Method,
		Path:     r.URL.Path,
		Status:   rec.Code,
		Request:  append([]byte(nil), requestBody...),
		Response: append([]byte(nil), rec.Body.Bytes()...),
	})
	h.mu.Unlock()
	for key, values := range rec.Header() {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

func (h *stage9RecordingHandler) snapshot() []stage9HTTPExchange {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]stage9HTTPExchange(nil), h.exchanges...)
}

func (h *stage9RecordingHandler) matching(method, path string) []stage9HTTPExchange {
	var out []stage9HTTPExchange
	for _, exchange := range h.snapshot() {
		if exchange.Method == method && exchange.Path == path {
			out = append(out, exchange)
		}
	}
	return out
}

type stage9ScriptedHarness struct {
	mu        sync.Mutex
	responses []string
	calls     []ingest.HarnessRunRequest
}

func (h *stage9ScriptedHarness) Run(_ context.Context, req ingest.HarnessRunRequest) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, req)
	index := len(h.calls) - 1
	if index >= len(h.responses) {
		return "", fmt.Errorf("stage9 harness: unexpected call %d", len(h.calls))
	}
	return h.responses[index], nil
}

func (h *stage9ScriptedHarness) callCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

func stage9JSONBytes(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %T: %v", value, err)
	}
	return raw
}

func stage9ExecutorTask(
	t *testing.T,
	spec ingest.IngestTaskSpec,
	serverURL, token string,
	harness ingest.HarnessConfig,
	attempt uint64,
) nibexecutor.AssignedTask {
	t.Helper()
	payload, err := json.Marshal(ingest.IngestTaskPayload{
		Spec:            spec,
		ServerURL:       serverURL,
		DelegationToken: token,
		Harness:         harness,
	})
	if err != nil {
		t.Fatalf("marshal ingest payload: %v", err)
	}
	owner := model.OwnerRef{
		Namespace: "erya",
		Kind:      "erya.ingest",
		ID:        spec.SpacePath + ":" + spec.IdempotencyKey,
	}
	return nibexecutor.AssignedTask{
		TaskID: spec.TaskID,
		Spec: model.TaskSpec{
			TaskID:     model.TaskID(owner, 1),
			Owner:      owner,
			Executor:   ingest.ExecutorName,
			Generation: 1,
			Payload:    payload,
		},
		Generation: 1,
		Attempt:    attempt,
	}
}

func stage9OverlayIDFromCreateExchange(t *testing.T, exchange stage9HTTPExchange) string {
	t.Helper()
	detail := stage6Decode[server.OverlayDetail](t, exchange.Response)
	if detail.OverlayID == "" {
		t.Fatalf("overlay create response missing overlay_id: %s", exchange.Response)
	}
	return detail.OverlayID
}

func stage9CE31WikiAppendMultisourceAndSecondSave(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	stage6Setup(t, api, "/research", "/suppliers")
	overlayViewGrant(t, api, adminPrincipal.IdentityID, "/research", domain.PermRead|domain.PermWrite|domain.PermGovern)
	overlayViewGrant(t, api, adminPrincipal.IdentityID, "/suppliers", domain.PermRead|domain.PermWrite|domain.PermGovern)

	detail := stage9CreateOverlay(t, api, adminHeaders(), "/research", "CE-31 multi-source overlay")
	metric := spaceTerm("metric", domain.TermPredicate, []domain.RoleDef{
		{Name: "subject", EntityKind: "person"},
		{Name: "value", EntityKind: "string"},
	}, true)
	metric.OriginSpace = "/research"
	supports := spaceTerm("supports", domain.TermPredicate, []domain.RoleDef{
		{Name: "source", EntityKind: "person"},
		{Name: "target", EntityKind: "person"},
	}, true)
	supports.OriginSpace = "/research"
	v2Call(t, api, http.MethodPost, "/api/v1/spaces/mutations", adminHeaders(), map[string]any{
		"space_path": "/research",
		"summary":    "seed CE-31 ontology",
		"mutation":   domain.WriteMutation{Terms: []domain.TermDef{metric, supports}},
	}, http.StatusOK)
	overlayRegisterEntity(t, api, "/research", "person:ce31", domain.VisibilityPublic)
	overlayRegisterEntity(t, api, "/research", "person:legacy", domain.VisibilityPublic)
	overlayRegisterEntity(t, api, "/suppliers", "person:peer", domain.VisibilityPublic)

	baseMarkdown := "# CE-31 source\n\n[[entity:person:legacy|legacy]]\n"
	overlayPublishBaseWiki(t, api, "person:ce31", baseMarkdown, 0)
	baseRead := stage6Decode[server.WikiReadResp](t, v2Call(t, api, http.MethodGet,
		wikiAPI+url.PathEscape("person:ce31"), adminHeaders(), nil, http.StatusOK))
	if baseRead.Version != 1 || baseRead.ContentMarkdown != baseMarkdown {
		t.Fatalf("base wiki seed = v%d %q", baseRead.Version, baseRead.ContentMarkdown)
	}

	catalogResp := stage6Decode[struct {
		Catalog domain.CatalogState `json:"catalog"`
	}](t, v2Call(t, api, http.MethodGet, "/api/v1/catalog", adminHeaders(), nil, http.StatusOK))
	researchOnto := mustQuerySpace(t, api, adminHeaders(), map[string]any{"space_path": "/research", "kind": "ONTOLOGY"})
	rootOnto := mustQuerySpace(t, api, adminHeaders(), map[string]any{"space_path": "/", "kind": "ONTOLOGY"})
	baseSpace := domain.SpaceState{SpacePath: "/research"}
	if researchOnto.Ontology != nil {
		baseSpace.Ontology = *researchOnto.Ontology
	}
	var ancestorOntologies []domain.OntologyLayer
	if rootOnto.Ontology != nil {
		ancestorOntologies = append(ancestorOntologies, *rootOnto.Ontology)
	}

	spec := ingest.IngestTaskSpec{
		TaskID: "task:ce31-multisource", SpacePath: "/research", Mode: ingest.IngestModeSingleDoc,
		Sources: []ingest.IngestSource{
			{SourceID: "source:ce31-a", Filename: "a.md"},
			{SourceID: "source:ce31-b", Filename: "b.md"},
		},
		AuthorPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		OwnerUserID:     "user:admin", IdempotencyKey: "ingest:ce31-multisource",
	}
	ir := ingest.ExtractionIR{
		Sources: []ingest.ExtractedSource{
			{SourceID: "source:ce31-a", Excerpt: "CE-31 first source", Timestamps: []domain.MediaTimestamp{{Label: "a", OffsetSec: 1}}},
			{SourceID: "source:ce31-b", Excerpt: "CE-31 second source", Timestamps: []domain.MediaTimestamp{{Label: "b", OffsetSec: 2}}},
		},
		Entities: []ingest.ExtractedEntity{{Action: "APPEND_EXISTING", EntityID: "person:ce31"}},
		Claims: []ingest.ExtractedClaim{
			{Predicate: "metric", Args: []ingest.ExtractedArg{{EntityID: "person:ce31"}, {Scalar: "metric:a-positive"}}, Polarity: "SUPPORT", SourceRef: "source:ce31-a", Excerpt: "a positive"},
			{Predicate: "metric", Args: []ingest.ExtractedArg{{EntityID: "person:ce31"}, {Scalar: "metric:b-positive"}}, Polarity: "SUPPORT", SourceRef: "source:ce31-b", Excerpt: "b positive"},
			{Predicate: "metric", Args: []ingest.ExtractedArg{{EntityID: "person:ce31"}, {Scalar: "metric:b-negative"}}, Polarity: "REFUTE", SourceRef: "source:ce31-b", Excerpt: "b negative"},
		},
		Relations: []ingest.ExtractedRelation{{
			Predicate: "supports", Dir: "->", Polarity: "SUPPORT", SubjectEntityID: "person:ce31",
			TargetSpacePath: "/suppliers", TargetEntityID: "person:peer", SourceRef: "source:ce31-b", Excerpt: "cross-space support",
		}},
	}
	baseWikis := map[string]ingest.BaseWikiSnapshot{
		"person:ce31": {EntityID: "person:ce31", BaseVersion: baseRead.Version, ContentMarkdown: baseRead.ContentMarkdown},
	}
	compiled, err := ingest.CompileExtractionIR(spec, ir, catalogResp.Catalog, baseSpace, baseWikis, ancestorOntologies)
	if err != nil {
		t.Fatalf("compile CE-31 multi-source extraction: %v", err)
	}
	items := make([]domain.OverlayItem, 0, len(compiled.Ops))
	for _, op := range compiled.Ops {
		if op.Item != nil {
			items = append(items, *op.Item)
		}
	}
	if len(items) == 0 {
		t.Fatal("compiler emitted no overlay operations")
	}
	obsBySource := map[string]string{}
	claimsByScalar := map[string]domain.Claim{}
	var relationClaim domain.Claim
	var relationPropose domain.ProposePeerLinkReq
	foundRelationClaim, foundRelationPropose := false, false
	for _, item := range items {
		switch item.Kind {
		case domain.ItemObservation:
			if item.Observation != nil {
				obsBySource[item.Observation.SourceID] = item.Observation.ID
			}
		case domain.ItemClaim:
			if item.Claim == nil {
				continue
			}
			switch item.Claim.Predicate {
			case "metric":
				if len(item.Claim.ArgMentionIDs) != 2 || !slices.Contains(item.Claim.ScalarArgIndexes, 1) {
					t.Fatalf("compiled metric claim shape = %+v", *item.Claim)
				}
				claimsByScalar[item.Claim.ArgMentionIDs[1]] = *item.Claim
			case "supports":
				relationClaim = *item.Claim
				foundRelationClaim = true
			}
		case domain.ItemPeerLinkPropose:
			if item.PeerLinkPropose != nil {
				relationPropose = *item.PeerLinkPropose
				foundRelationPropose = true
			}
		}
	}
	obsA, okA := obsBySource["source:ce31-a"]
	obsB, okB := obsBySource["source:ce31-b"]
	if !okA || !okB || obsA == "" || obsB == "" || obsA == obsB || len(obsBySource) != 2 {
		t.Fatalf("source observations = %+v, want distinct observations for A and B", obsBySource)
	}
	claimAPos, okAPos := claimsByScalar["metric:a-positive"]
	claimBPos, okBPos := claimsByScalar["metric:b-positive"]
	claimBNeg, okBNeg := claimsByScalar["metric:b-negative"]
	if !okAPos || !okBPos || !okBNeg {
		t.Fatalf("compiled metric claims by scalar = %+v, want a-positive, b-positive and b-negative", claimsByScalar)
	}
	if claimAPos.ObsID != obsA || claimAPos.Polarity != domain.PolarityPositive {
		t.Fatalf("A-positive claim = %+v, want obs %q and POSITIVE", claimAPos, obsA)
	}
	if claimBPos.ObsID != obsB || claimBPos.Polarity != domain.PolarityPositive {
		t.Fatalf("B-positive claim = %+v, want obs %q and POSITIVE", claimBPos, obsB)
	}
	if claimBNeg.ObsID != obsB || claimBNeg.Polarity != domain.PolarityNegative {
		t.Fatalf("B-negative claim = %+v, want obs %q and NEGATIVE", claimBNeg, obsB)
	}
	if !foundRelationClaim || !foundRelationPropose || relationClaim.ObsID != obsB ||
		relationClaim.Polarity != domain.PolarityPositive || relationPropose.EvidenceClaimID != relationClaim.ID ||
		relationPropose.SourceSpacePath != "/research" || relationPropose.TargetSpacePath != "/suppliers" ||
		relationPropose.SourceEntityID != "person:ce31" || relationPropose.TargetEntityID != "person:peer" ||
		relationPropose.Predicate != "supports" || relationPropose.LinkID == "" {
		t.Fatalf("compiled relation bindings: claim=%+v propose=%+v found=(%v,%v)",
			relationClaim, relationPropose, foundRelationClaim, foundRelationPropose)
	}
	var wikiDoc domain.OverlayWikiDoc
	for _, item := range items {
		if item.Kind == domain.ItemWikiDoc && item.WikiDoc != nil && item.WikiDoc.EntityID == "person:ce31" {
			wikiDoc = *item.WikiDoc
		}
	}
	if wikiDoc.EntityID != "person:ce31" || wikiDoc.BaseVersion != 1 {
		t.Fatalf("compiled wiki doc = %+v", wikiDoc)
	}
	if !strings.HasPrefix(wikiDoc.ContentMarkdown, baseMarkdown) {
		t.Fatalf("compiled wiki did not preserve base prefix:\n%s", wikiDoc.ContentMarkdown)
	}
	assertWikiBindings := func(stage, markdown string) {
		t.Helper()
		obsIDs := map[string]struct{}{}
		for _, part := range strings.Split(markdown, "@obs:")[1:] {
			if end := strings.IndexAny(part, "|]"); end > 0 {
				obsIDs[part[:end]] = struct{}{}
			}
		}
		_, hasObsA := obsIDs[obsA]
		_, hasObsB := obsIDs[obsB]
		if len(obsIDs) != 2 || !hasObsA || !hasObsB {
			t.Fatalf("%s wiki @obs tokens = %v, want exactly %q and %q\n%s", stage, obsIDs, obsA, obsB, markdown)
		}
		parsed, diagnostics := collab.ParseWikiMarkdown(markdown, ce31WikiArity)
		if len(diagnostics) != 0 {
			t.Fatalf("%s multi-source wiki diagnostics = %+v\n%s", stage, diagnostics, markdown)
		}
		seenScalars := map[string]bool{}
		foundRelation := false
		for _, primitive := range parsed {
			switch {
			case primitive.Kind == collab.PrimitiveClaim && primitive.Predicate == "metric" && len(primitive.Args) == 2 &&
				primitive.Args[1].Kind == collab.PrimitiveArgScalar:
				scalar := primitive.Args[1].Value
				claim, ok := claimsByScalar[scalar]
				if !ok {
					t.Fatalf("%s wiki has unknown metric capsule %q\n%s", stage, scalar, markdown)
				}
				if primitive.ClaimID != claim.ID || primitive.ObservationID != claim.ObsID ||
					primitive.Negative != (claim.Polarity == domain.PolarityNegative) {
					t.Fatalf("%s wiki capsule %q binding = {claim:%q obs:%q negative:%v}, want %+v\n%s",
						stage, scalar, primitive.ClaimID, primitive.ObservationID, primitive.Negative, claim, markdown)
				}
				seenScalars[scalar] = true
			case primitive.Kind == collab.PrimitiveRelation && primitive.Predicate == "supports":
				if primitive.EntityID != "person:peer" || primitive.ClaimID != relationClaim.ID ||
					primitive.LinkID != relationPropose.LinkID || primitive.ObservationID != obsB || primitive.Negative {
					t.Fatalf("%s wiki relation capsule = %+v, want claim %q link %q obs %q positive non-negative",
						stage, primitive, relationClaim.ID, relationPropose.LinkID, obsB)
				}
				foundRelation = true
			}
		}
		if len(seenScalars) != 3 || !seenScalars["metric:a-positive"] || !seenScalars["metric:b-positive"] ||
			!seenScalars["metric:b-negative"] || !foundRelation {
			t.Fatalf("%s wiki capsule coverage = %v relation=%v\n%s", stage, seenScalars, foundRelation, markdown)
		}
	}
	assertWikiBindings("compiled", wikiDoc.ContentMarkdown)

	batchStatus, batchRaw := overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+detail.OverlayID+"/items:batch",
		overlayItemBatch(items, false, 0))
	if batchStatus != http.StatusOK && batchStatus != http.StatusCreated {
		t.Fatalf("overlay item batch = %d %s", batchStatus, batchRaw)
	}
	applyStatus, applyRaw := triggerOverlayApply(t, api, detail.OverlayID, 1)
	if applyStatus != http.StatusOK {
		t.Fatalf("overlay apply = %d %s", applyStatus, applyRaw)
	}
	applied := stage6Decode[server.WikiReadResp](t, v2Call(t, api, http.MethodGet,
		wikiAPI+url.PathEscape("person:ce31"), adminHeaders(), nil, http.StatusOK))
	if applied.Version != 2 || applied.ContentMarkdown != wikiDoc.ContentMarkdown ||
		!strings.HasPrefix(applied.ContentMarkdown, baseMarkdown) {
		t.Fatalf("applied multi-source wiki = v%d\n%s", applied.Version, applied.ContentMarkdown)
	}
	assertWikiBindings("applied", applied.ContentMarkdown)
	appliedCatalog, _ := fetchCatalog(t, api, adminHeaders())
	peerLink, ok := appliedCatalog.Catalog.PeerLinks[relationPropose.LinkID]
	if !ok || peerLink.SourceSpacePath != "/research" || peerLink.TargetSpacePath != "/suppliers" ||
		peerLink.SourceEntityID != "person:ce31" || peerLink.TargetEntityID != "person:peer" ||
		peerLink.Predicate != "supports" || peerLink.EvidenceOriginSpace != "/research" ||
		peerLink.EvidenceClaimID != relationClaim.ID {
		t.Fatalf("applied cross-space PeerLink %q = %+v (found=%v), want CE-31 relation evidence %q",
			relationPropose.LinkID, peerLink, ok, relationClaim.ID)
	}
	rawState := mustQuerySpace(t, api, adminHeaders(), map[string]any{"space_path": "/research", "kind": "RAW_STATE"}).State
	if rawState == nil {
		t.Fatal("RAW_STATE query returned nil state")
	}
	for _, wantClaim := range []domain.Claim{claimAPos, claimBPos, claimBNeg, relationClaim} {
		persisted, ok := rawState.Ledger.Claims[wantClaim.ID]
		if !ok || persisted.ObsID != wantClaim.ObsID || persisted.Polarity != wantClaim.Polarity {
			t.Fatalf("persisted claim %q = %+v (ok=%v), want %+v", wantClaim.ID, persisted, ok, wantClaim)
		}
	}
	secondSaveMarkdown := applied.ContentMarkdown + "\n\nHuman editor second save after multi-source append.\n"
	putStatus, putRaw := overlayRequest(t, api, http.MethodPut, wikiAPI+url.PathEscape("person:ce31"), server.WikiPutReq{
		BaseVersion: applied.Version, ContentMarkdown: secondSaveMarkdown, Summary: "CE-31 second save",
	})
	if putStatus != http.StatusOK {
		t.Fatalf("ordinary second Wiki PUT = %d %s", putStatus, putRaw)
	}
	secondRead := stage6Decode[server.WikiReadResp](t, v2Call(t, api, http.MethodGet,
		wikiAPI+url.PathEscape("person:ce31"), adminHeaders(), nil, http.StatusOK))
	if secondRead.Version != applied.Version+1 || secondRead.ContentMarkdown != secondSaveMarkdown ||
		!strings.HasPrefix(secondRead.ContentMarkdown, baseMarkdown) ||
		!strings.Contains(secondRead.ContentMarkdown, "Human editor second save") {
		t.Fatalf("human second-save readback = v%d\n%s", secondRead.Version, secondRead.ContentMarkdown)
	}
	for _, response := range [][]byte{batchRaw, applyRaw, putRaw} {
		for _, forbidden := range []string{"MISMATCHED_BINDING", "MISSING_LINK_BINDING", "ROLE_MISMATCH"} {
			if bytes.Contains(response, []byte(forbidden)) {
				t.Fatalf("CE-31 response contains %s: %s", forbidden, response)
			}
		}
	}
}

func stage9CE32InvalidRuleSingleRepair(t *testing.T) {
	t.Parallel()
	f := newStage9IngestFixture(t)
	personKind := spaceTerm("person", domain.TermEntityKind, nil, true)
	draftInput := spaceTerm("ce32_draft_input", domain.TermPredicate, []domain.RoleDef{
		{Name: "subject", EntityKind: "person"},
	}, false)
	draftInput.Lifecycle = domain.LifecycleDraftLocal
	v2Call(t, f.api, http.MethodPost, "/api/v1/spaces/mutations", adminHeaders(), map[string]any{
		"space_path": "/sales",
		"summary":    "seed CE-32 entity kind and draft predicate",
		"mutation":   domain.WriteMutation{Terms: []domain.TermDef{personKind, draftInput}},
	}, http.StatusOK)
	blobRec := stage9UploadBlob(t, f.api.handler, adminHeaders(), "/sales", "ce32.md", []byte("# CE-32 source\n"))
	if blobRec.Code != http.StatusCreated {
		t.Fatalf("upload CE-32 source blob = %d %s", blobRec.Code, blobRec.Body.String())
	}
	sourceBlob := stage6Decode[blob.BlobMeta](t, blobRec.Body.Bytes())
	token := f.issueDelegation(t)

	recorder := &stage9RecordingHandler{next: f.api.handler}
	srv := httptest.NewServer(recorder)
	t.Cleanup(srv.Close)

	term := spaceTerm("ce32_metric", domain.TermPredicate, []domain.RoleDef{
		{Name: "subject", EntityKind: "person"},
	}, true)
	badRule := domain.RuleDef{
		ID: "overlay-bad-rule", Version: 1, Lifecycle: domain.LifecycleActive,
		MangleClause:  "ce32_metric(X) :- ce32_draft_input(X).",
		HeadPredicate: "ce32_metric", HeadArity: 1,
	}
	source := ingest.ExtractedSource{
		SourceID: "source:ce32", Excerpt: "CE-32 source excerpt",
		Timestamps: []domain.MediaTimestamp{{Label: "ce32", OffsetSec: 1}},
	}
	v1IR := ingest.ExtractionIR{
		Sources:       []ingest.ExtractedSource{source},
		ProposedTerms: []domain.TermDef{term},
		ProposedRules: []domain.RuleDef{badRule},
	}
	v2IR := ingest.ExtractionIR{
		Sources:       []ingest.ExtractedSource{source},
		ProposedTerms: []domain.TermDef{term},
	}
	harness := &stage9ScriptedHarness{responses: []string{
		string(stage9JSONBytes(t, v1IR)),
		string(stage9JSONBytes(t, v2IR)),
	}}
	spec := ingest.IngestTaskSpec{
		TaskID: "task:ce32", SpacePath: "/sales", Mode: ingest.IngestModeSingleDoc,
		Sources:         []ingest.IngestSource{{SourceID: "source:ce32", BlobID: sourceBlob.BlobID, Filename: "ce32.md"}},
		AuthorPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"},
		OwnerUserID:     "user:alice", IdempotencyKey: "ingest:ce32",
	}
	exec := ingest.NewExecutor(ingest.WithHarnessRunner(harness))
	task := stage9ExecutorTask(t, spec, srv.URL, token, ingest.HarnessConfig{BinPath: "/bin/true", WorkDir: t.TempDir()}, 1)
	outcome, err := exec.Execute(context.Background(), task, nil)
	if err != nil {
		t.Fatalf("Execute returned Go error: %v", err)
	}
	if outcome.Status != model.TaskStatusSucceeded {
		t.Fatalf("outcome = %+v, want succeeded after one repair", outcome)
	}
	if got := harness.callCount(); got != 2 {
		t.Fatalf("harness calls = %d, want exactly 2 (v1 + one repair)", got)
	}

	creates := recorder.matching(http.MethodPost, "/api/v1/overlays")
	if len(creates) != 1 {
		t.Fatalf("overlay create calls = %d, want 1", len(creates))
	}
	overlayID := stage9OverlayIDFromCreateExchange(t, creates[0])
	workingPuts := recorder.matching(http.MethodPut, overlayAPIPath+"/"+overlayID+"/working")
	if len(workingPuts) != 2 {
		t.Fatalf("working PUTs = %d, want 2 (v1 and repair v2)", len(workingPuts))
	}
	badRuleKey := (domain.OverlayItem{Kind: domain.ItemRuleDef, RuleDef: &badRule}).ItemKey()
	foundDelete := false
	for _, exchange := range workingPuts {
		var body struct {
			Ops []domain.OverlayItemOp `json:"ops"`
		}
		if err := json.Unmarshal(exchange.Request, &body); err != nil {
			t.Fatalf("decode working PUT body %s: %v", exchange.Request, err)
		}
		for _, op := range body.Ops {
			if op.Kind == domain.OverlayDelete && op.ItemKey == badRuleKey {
				foundDelete = true
			}
		}
	}
	if !foundDelete {
		t.Fatalf("repair PUT missing OverlayDelete for %q: %+v", badRuleKey, workingPuts)
	}
	checkpoints := recorder.matching(http.MethodPost, overlayAPIPath+"/"+overlayID+"/checkpoint")
	if len(checkpoints) != 2 {
		t.Fatalf("checkpoint calls = %d, want 2 (v1 and v2)", len(checkpoints))
	}
	for _, exchange := range recorder.snapshot() {
		if strings.HasSuffix(exchange.Path, "/apply") {
			t.Fatalf("executor must never call Apply: %s %s", exchange.Method, exchange.Path)
		}
		if exchange.Status == http.StatusConflict {
			t.Fatalf("unexpected 409 conflict: %s %s %s", exchange.Method, exchange.Path, exchange.Response)
		}
	}

	detail := stage6Decode[server.OverlayDetail](t, v2Call(t, f.api, http.MethodGet,
		overlayAPIPath+"/"+overlayID, adminHeaders(), nil, http.StatusOK))
	if detail.CurrentRev != 2 || detail.Status != domain.OverlayPendingReview {
		t.Fatalf("overlay detail = %+v, want rev 2 pending review", detail)
	}
	if !strings.HasPrefix(detail.DescriptionMarkdown, "⚠ 本描图含新本体/规则提议") {
		t.Fatalf("overlay summary missing top proposal warning: %q", detail.DescriptionMarkdown)
	}
	commentRaw := v2Call(t, f.api, http.MethodGet, overlayAPIPath+"/"+overlayID+"/comments", adminHeaders(), nil, http.StatusOK)
	var commentList struct {
		Comments []struct {
			AnchorRef string `json:"anchor_ref"`
			Resolved  bool   `json:"resolved"`
		} `json:"comments"`
	}
	if err := json.Unmarshal(commentRaw, &commentList); err != nil {
		t.Fatalf("decode comments %s: %v", commentRaw, err)
	}
	foundAnchor := false
	for _, comment := range commentList.Comments {
		if comment.AnchorRef == "item:TERM_DEF:ce32_metric" && !comment.Resolved {
			foundAnchor = true
		}
	}
	if !foundAnchor {
		t.Fatalf("missing unresolved item:TERM_DEF:ce32_metric review comment: %s", commentRaw)
	}
}

func stage9CE32RepairHardCap(t *testing.T) {
	t.Parallel()
	f := newStage9IngestFixture(t)
	personKind := spaceTerm("person", domain.TermEntityKind, nil, true)
	draftInput := spaceTerm("ce32_draft_input", domain.TermPredicate, []domain.RoleDef{
		{Name: "subject", EntityKind: "person"},
	}, false)
	draftInput.Lifecycle = domain.LifecycleDraftLocal
	v2Call(t, f.api, http.MethodPost, "/api/v1/spaces/mutations", adminHeaders(), map[string]any{
		"space_path": "/sales",
		"summary":    "seed CE-32 hard-cap fixture",
		"mutation":   domain.WriteMutation{Terms: []domain.TermDef{personKind, draftInput}},
	}, http.StatusOK)
	blobRec := stage9UploadBlob(t, f.api.handler, adminHeaders(), "/sales", "ce32-hard-cap.md", []byte("# CE-32 hard cap\n"))
	if blobRec.Code != http.StatusCreated {
		t.Fatalf("upload CE-32 source blob = %d %s", blobRec.Code, blobRec.Body.String())
	}
	sourceBlob := stage6Decode[blob.BlobMeta](t, blobRec.Body.Bytes())
	token := f.issueDelegation(t)

	recorder := &stage9RecordingHandler{next: f.api.handler}
	srv := httptest.NewServer(recorder)
	t.Cleanup(srv.Close)

	term := spaceTerm("ce32_metric", domain.TermPredicate, []domain.RoleDef{
		{Name: "subject", EntityKind: "person"},
	}, true)
	badRule := domain.RuleDef{
		ID: "overlay-bad-rule", Version: 1, Lifecycle: domain.LifecycleActive,
		MangleClause:  "ce32_metric(X) :- ce32_draft_input(X).",
		HeadPredicate: "ce32_metric", HeadArity: 1,
	}
	replacementRule := domain.RuleDef{
		ID: "overlay-replacement-rule", Version: 1, Lifecycle: domain.LifecycleActive,
		MangleClause:  "ce32_metric(X) :- ce32_draft_input(X).",
		HeadPredicate: "ce32_metric", HeadArity: 1,
	}
	source := ingest.ExtractedSource{
		SourceID: "source:ce32-hard-cap", Excerpt: "CE-32 hard cap excerpt",
		Timestamps: []domain.MediaTimestamp{{Label: "ce32", OffsetSec: 1}},
	}
	v1IR := ingest.ExtractionIR{
		Sources:       []ingest.ExtractedSource{source},
		ProposedTerms: []domain.TermDef{term},
		ProposedRules: []domain.RuleDef{badRule},
	}
	v2IR := ingest.ExtractionIR{
		Sources:       []ingest.ExtractedSource{source},
		ProposedTerms: []domain.TermDef{term},
		ProposedRules: []domain.RuleDef{replacementRule},
	}
	harness := &stage9ScriptedHarness{responses: []string{
		string(stage9JSONBytes(t, v1IR)),
		string(stage9JSONBytes(t, v2IR)),
	}}
	spec := ingest.IngestTaskSpec{
		TaskID: "task:ce32-hard-cap", SpacePath: "/sales", Mode: ingest.IngestModeSingleDoc,
		Sources:         []ingest.IngestSource{{SourceID: "source:ce32-hard-cap", BlobID: sourceBlob.BlobID, Filename: "ce32-hard-cap.md"}},
		AuthorPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"},
		OwnerUserID:     "user:alice", IdempotencyKey: "ingest:ce32-hard-cap",
	}
	exec := ingest.NewExecutor(ingest.WithHarnessRunner(harness))
	task := stage9ExecutorTask(t, spec, srv.URL, token, ingest.HarnessConfig{BinPath: "/bin/true", WorkDir: t.TempDir()}, 1)
	outcome, err := exec.Execute(context.Background(), task, nil)
	if err != nil {
		t.Fatalf("Execute returned Go error: %v", err)
	}
	if outcome.Status != model.TaskStatusFailed {
		t.Fatalf("outcome = %+v, want failed after the one allowed repair round", outcome)
	}
	if got := harness.callCount(); got != 2 {
		t.Fatalf("harness calls = %d, want exactly 2 (v1 + one repair)", got)
	}

	creates := recorder.matching(http.MethodPost, "/api/v1/overlays")
	if len(creates) != 1 {
		t.Fatalf("overlay create calls = %d, want 1", len(creates))
	}
	overlayID := stage9OverlayIDFromCreateExchange(t, creates[0])
	workingPuts := recorder.matching(http.MethodPut, overlayAPIPath+"/"+overlayID+"/working")
	if len(workingPuts) != 2 {
		t.Fatalf("working PUTs = %d, want 2 (v1 and v2 repair)", len(workingPuts))
	}
	badRuleKey := (domain.OverlayItem{Kind: domain.ItemRuleDef, RuleDef: &badRule}).ItemKey()
	replacementKey := (domain.OverlayItem{Kind: domain.ItemRuleDef, RuleDef: &replacementRule}).ItemKey()
	foundDelete, foundReplacement := false, false
	for _, exchange := range workingPuts[1:] {
		var body struct {
			Ops []domain.OverlayItemOp `json:"ops"`
		}
		if err := json.Unmarshal(exchange.Request, &body); err != nil {
			t.Fatalf("decode repair working PUT body %s: %v", exchange.Request, err)
		}
		for _, op := range body.Ops {
			switch {
			case op.Kind == domain.OverlayDelete && op.ItemKey == badRuleKey:
				foundDelete = true
			case op.Kind == domain.OverlayUpsert && op.ItemKey == replacementKey:
				foundReplacement = true
			}
		}
	}
	if !foundDelete || !foundReplacement {
		t.Fatalf("repair PUT must delete %q and add %q: foundDelete=%v foundReplacement=%v",
			badRuleKey, replacementKey, foundDelete, foundReplacement)
	}
	evalCalls := recorder.matching(http.MethodPost, overlayAPIPath+"/"+overlayID+"/eval")
	if len(evalCalls) != 2 {
		t.Fatalf("overlay eval calls = %d, want 2 failing evaluations", len(evalCalls))
	}
	checkpoints := recorder.matching(http.MethodPost, overlayAPIPath+"/"+overlayID+"/checkpoint")
	if len(checkpoints) != 2 {
		t.Fatalf("checkpoint calls = %d, want 2 (v1 and v2 only)", len(checkpoints))
	}
	if got := len(recorder.matching(http.MethodPost, overlayAPIPath+"/"+overlayID+"/submit-review")); got != 0 {
		t.Fatalf("submit-review calls = %d, want 0 after hard-cap failure", got)
	}
	for _, exchange := range recorder.snapshot() {
		if strings.HasSuffix(exchange.Path, "/apply") {
			t.Fatalf("executor must never call Apply: %s %s", exchange.Method, exchange.Path)
		}
		if exchange.Status == http.StatusConflict {
			t.Fatalf("unexpected 409 conflict: %s %s %s", exchange.Method, exchange.Path, exchange.Response)
		}
	}
	detail := stage6Decode[server.OverlayDetail](t, v2Call(t, f.api, http.MethodGet,
		overlayAPIPath+"/"+overlayID, adminHeaders(), nil, http.StatusOK))
	if detail.CurrentRev != 2 {
		t.Fatalf("overlay revision = %d, want exactly 2 with no v3 checkpoint", detail.CurrentRev)
	}
	if detail.Status == domain.OverlayPendingReview || detail.Status == domain.OverlayApplied {
		t.Fatalf("overlay detail = %+v, must not progress to review or apply after failed repair", detail)
	}
	if !strings.Contains(detail.DescriptionMarkdown, "Ingest self-check failed after repair") {
		t.Fatalf("overlay description did not record terminal eval failure: %q", detail.DescriptionMarkdown)
	}
}

func stage9CE34CrashIdempotencyRecovery(t *testing.T) {
	t.Parallel()
	f := newStage9IngestFixture(t)
	personKind := spaceTerm("person", domain.TermEntityKind, nil, true)
	v2Call(t, f.api, http.MethodPost, "/api/v1/spaces/mutations", adminHeaders(), map[string]any{
		"space_path": "/sales",
		"summary":    "seed CE-34 entity kind",
		"mutation":   domain.WriteMutation{Terms: []domain.TermDef{personKind}},
	}, http.StatusOK)
	overlayRegisterEntity(t, f.api, "/sales", "person:ce34", domain.VisibilityPublic)
	overlayPublishBaseWiki(t, f.api, "person:ce34", "# CE-34 base\n", 0)
	blobRec := stage9UploadBlob(t, f.api.handler, adminHeaders(), "/sales", "ce34.md", []byte("# CE-34 source\n"))
	if blobRec.Code != http.StatusCreated {
		t.Fatalf("upload CE-34 source blob = %d %s", blobRec.Code, blobRec.Body.String())
	}
	sourceBlob := stage6Decode[blob.BlobMeta](t, blobRec.Body.Bytes())
	token := f.issueDelegation(t)

	recorder := &stage9RecordingHandler{next: f.api.handler}
	srv := httptest.NewServer(recorder)
	t.Cleanup(srv.Close)

	spec := ingest.IngestTaskSpec{
		TaskID: "task:ce34", SpacePath: "/sales", Mode: ingest.IngestModeSingleDoc,
		Sources:         []ingest.IngestSource{{SourceID: "source:ce34", BlobID: sourceBlob.BlobID, Filename: "ce34.md"}},
		AuthorPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"},
		OwnerUserID:     "user:alice", IdempotencyKey: "ingest:ce34",
	}

	term := spaceTerm("ce34_note", domain.TermPredicate, []domain.RoleDef{
		{Name: "subject", EntityKind: "person"},
		{Name: "value", EntityKind: "string"},
	}, true)
	ir := ingest.ExtractionIR{
		Sources: []ingest.ExtractedSource{{
			SourceID: "source:ce34", Excerpt: "CE-34 source",
			Timestamps: []domain.MediaTimestamp{{Label: "ce34", OffsetSec: 1}},
		}},
		Entities: []ingest.ExtractedEntity{{Action: "APPEND_EXISTING", EntityID: "person:ce34"}},
		Claims: []ingest.ExtractedClaim{{
			Predicate: "ce34_note",
			Args:      []ingest.ExtractedArg{{EntityID: "person:ce34"}, {Scalar: "recovered"}},
			Polarity:  "SUPPORT", SourceRef: "source:ce34", Excerpt: "recovered",
		}},
		ProposedTerms: []domain.TermDef{term},
	}
	// Attempt 1 reaches the real CreateOverlay commit and is interrupted at the
	// next deterministic seam: before any working write or checkpoint.
	interruptedHarness := &stage9ScriptedHarness{} // first Run returns an error
	firstExec := ingest.NewExecutor(ingest.WithHarnessRunner(interruptedHarness))
	firstTask := stage9ExecutorTask(t, spec, srv.URL, token, ingest.HarnessConfig{BinPath: "/bin/true", WorkDir: t.TempDir()}, 1)
	firstOutcome, firstErr := firstExec.Execute(context.Background(), firstTask, nil)
	if firstErr != nil {
		t.Fatalf("attempt 1 Execute returned Go error: %v", firstErr)
	}
	if firstOutcome.Status != model.TaskStatusFailed {
		t.Fatalf("attempt 1 outcome = %+v, want failed after interrupted harness", firstOutcome)
	}
	if got := interruptedHarness.callCount(); got != 1 {
		t.Fatalf("attempt 1 harness calls = %d, want 1", got)
	}
	creates := recorder.matching(http.MethodPost, "/api/v1/overlays")
	if len(creates) != 1 || creates[0].Status != http.StatusCreated {
		t.Fatalf("attempt 1 overlay creates = %+v, want exactly one 201", creates)
	}
	existingID := stage9OverlayIDFromCreateExchange(t, creates[0])
	if got := len(recorder.matching(http.MethodPut, overlayAPIPath+"/"+existingID+"/working")); got != 0 {
		t.Fatalf("attempt 1 working PUTs = %d, want 0", got)
	}
	if got := len(recorder.matching(http.MethodPost, overlayAPIPath+"/"+existingID+"/checkpoint")); got != 0 {
		t.Fatalf("attempt 1 checkpoint calls = %d, want 0", got)
	}

	harness := &stage9ScriptedHarness{responses: []string{string(stage9JSONBytes(t, ir))}}
	exec := ingest.NewExecutor(ingest.WithHarnessRunner(harness))
	task := stage9ExecutorTask(t, spec, srv.URL, token, ingest.HarnessConfig{BinPath: "/bin/true", WorkDir: t.TempDir()}, 2)
	outcome, err := exec.Execute(context.Background(), task, nil)
	if err != nil {
		t.Fatalf("attempt 2 Execute returned Go error: %v", err)
	}
	if outcome.Status != model.TaskStatusSucceeded {
		t.Fatalf("attempt 2 outcome = %+v, want succeeded", outcome)
	}
	if got := harness.callCount(); got != 1 {
		t.Fatalf("attempt 2 harness calls = %d, want 1", got)
	}

	overlayStore, ok := f.store.(collab.OverlayStore)
	if !ok {
		t.Fatal("collab store does not implement OverlayStore")
	}
	overlays, err := overlayStore.ListOverlays(t.Context(), "/sales", nil)
	if err != nil {
		t.Fatalf("ListOverlays: %v", err)
	}
	if len(overlays) != 1 || overlays[0].OverlayID != existingID {
		t.Fatalf("overlays after crash recovery = %+v, want only %q", overlays, existingID)
	}
	creates = recorder.matching(http.MethodPost, "/api/v1/overlays")
	if len(creates) != 2 {
		t.Fatalf("overlay create calls = %d, want 2 (attempt 1 + idempotent reuse)", len(creates))
	}
	var firstReq, secondReq struct {
		IdempotencyKey      string `json:"idempotency_key"`
		SpacePath           string `json:"space_path"`
		Title               string `json:"title"`
		DescriptionMarkdown string `json:"description_markdown"`
	}
	if err := json.Unmarshal(creates[0].Request, &firstReq); err != nil {
		t.Fatalf("decode attempt 1 create request %s: %v", creates[0].Request, err)
	}
	if err := json.Unmarshal(creates[1].Request, &secondReq); err != nil {
		t.Fatalf("decode attempt 2 create request %s: %v", creates[1].Request, err)
	}
	if firstReq != secondReq {
		t.Fatalf("create request drift across attempts:\nattempt1=%+v\nattempt2=%+v", firstReq, secondReq)
	}
	if creates[1].Status != http.StatusOK {
		t.Fatalf("idempotent CreateOverlay status = %d, want 200 (%s)", creates[1].Status, creates[1].Response)
	}
	if reused := stage9OverlayIDFromCreateExchange(t, creates[1]); reused != existingID {
		t.Fatalf("reused overlay ID = %q, want %q", reused, existingID)
	}
	if len(recorder.matching(http.MethodPut, overlayAPIPath+"/"+existingID+"/working")) == 0 {
		t.Fatal("recovered attempt did not PUT /working")
	}
	if len(recorder.matching(http.MethodPost, overlayAPIPath+"/"+existingID+"/checkpoint")) == 0 {
		t.Fatal("recovered attempt did not POST /checkpoint")
	}
	if got := len(recorder.matching(http.MethodPost, overlayAPIPath+"/"+existingID+"/submit-review")); got != 1 {
		t.Fatalf("submit-review calls = %d, want 1", got)
	}
	for _, exchange := range recorder.snapshot() {
		if exchange.Status == http.StatusConflict {
			t.Fatalf("unexpected 409 conflict: %s %s %s", exchange.Method, exchange.Path, exchange.Response)
		}
		if strings.HasSuffix(exchange.Path, "/apply") {
			t.Fatalf("executor must never call Apply: %s %s", exchange.Method, exchange.Path)
		}
	}
	detail := stage6Decode[server.OverlayDetail](t, v2Call(t, f.api, http.MethodGet,
		overlayAPIPath+"/"+existingID, adminHeaders(), nil, http.StatusOK))
	if detail.Status != domain.OverlayPendingReview || detail.CurrentRev == 0 {
		t.Fatalf("recovered overlay detail = %+v, want pending review with a revision", detail)
	}
}
