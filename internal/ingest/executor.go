package ingest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/lonegunmanb/sofa/nib/model"
	sandboxruntime "github.com/lonegunmanb/sofa/nib/sandbox/runtime"
	"github.com/lonegunmanb/sofa/nib/worker/executor"

	"github.com/lonegunmanb/erya/internal/domain"
)

// ExecutorName is the nib executor name registered for erya ingest tasks.
const ExecutorName = "erya.ingest.v1"

const (
	maxWorkingChunkBytes               = 3 << 20 // keep request bodies safely below the 4 MiB server limit
	maxHarnessRepairRuns               = 1
	maxOverlayDescriptionWriteAttempts = 3
	conformancePlainEnvKey             = "NIB_CONFORMANCE_PLAIN"
)

var (
	// HarnessEnvExtraKeys lists host secret keys stripped before spawning the harness.
	HarnessEnvExtraKeys = []string{"GITHUB_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "KUBECONFIG"}
	// HarnessEnvExtraPrefixes lists host prefixes stripped before spawning the harness.
	HarnessEnvExtraPrefixes = []string{"ERYA_", "DAPR_", "NIB_", "AWS_", "PG", "AZURE_", "OPENAI_", "ANTHROPIC_"}
)

// HarnessConfig configures the harness subprocess used for one extraction.
type HarnessConfig struct {
	BinPath        string            `json:"bin_path,omitempty"`
	WorkDir        string            `json:"work_dir,omitempty"`
	Model          string            `json:"model,omitempty"`
	Profile        string            `json:"profile,omitempty"`
	PermissionMode string            `json:"permission_mode,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	EnvRefs        map[string]string `json:"env_refs,omitempty"`
}

// IngestTaskPayload is the nib task payload consumed by erya.ingest.v1.
type IngestTaskPayload struct {
	Spec            IngestTaskSpec `json:"spec"`
	ServerURL       string         `json:"server_url"`
	DelegationToken string         `json:"delegation_token"`
	Harness         HarnessConfig  `json:"harness"`
}

// DecodeIngestTaskPayload strictly decodes the nib task payload.
func DecodeIngestTaskPayload(raw json.RawMessage) (IngestTaskPayload, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return IngestTaskPayload{}, fmt.Errorf("%w: ingest task payload must be a JSON object", domain.ErrInvalidInput)
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	var payload IngestTaskPayload
	if err := decoder.Decode(&payload); err != nil {
		return IngestTaskPayload{}, fmt.Errorf("%w: decode ingest task payload: %w", domain.ErrInvalidInput, err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return IngestTaskPayload{}, fmt.Errorf("%w: ingest task payload contains trailing JSON data", domain.ErrInvalidInput)
	}
	return payload, nil
}

// HarnessRunRequest is one harness extraction invocation.
type HarnessRunRequest struct {
	Prompt     string
	BaseEnv    []string
	Config     HarnessConfig
	SessionEnv map[string]string
}

// HarnessRunner executes a single extraction turn and returns the raw JSON IR.
type HarnessRunner interface {
	Run(ctx context.Context, req HarnessRunRequest) (string, error)
}

// OpenHarnessFunc opens a harness plugin opener for a sanitized host subprocess.
type OpenHarnessFunc func(binPath, workDir string, baseEnv []string, opts runtime.OpenerOptions) (runtime.Opener, error)

type subprocessHarnessRunner struct {
	open OpenHarnessFunc
	opts runtime.OpenerOptions
}

func defaultOpenHarness(binPath, workDir string, baseEnv []string, opts runtime.OpenerOptions) (runtime.Opener, error) {
	return runtime.NewHostSubprocessOpener(binPath, workDir, baseEnv, opts)
}

func (r *subprocessHarnessRunner) Run(ctx context.Context, req HarnessRunRequest) (string, error) {
	binPath := strings.TrimSpace(req.Config.BinPath)
	if binPath == "" {
		return "", fmt.Errorf("%w: harness bin_path is required", domain.ErrInvalidInput)
	}
	sessionEnv := req.SessionEnv
	if sessionEnv == nil {
		resolved, err := ResolveHarnessSessionEnv(req.Config, os.Environ())
		if err != nil {
			return "", fmt.Errorf("ingest: resolve harness session environment: %w", err)
		}
		sessionEnv = resolved
	}
	open := r.open
	if open == nil {
		open = defaultOpenHarness
	}
	baseEnv := req.BaseEnv
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	opener, err := open(binPath, req.Config.WorkDir, SanitizeHarnessBaseEnv(baseEnv), r.opts)
	if err != nil {
		return "", fmt.Errorf("ingest: open harness subprocess: %w", err)
	}
	if closer, ok := opener.(io.Closer); ok {
		defer func() { _ = closer.Close() }()
	}
	session, err := opener.Open(ctx, runtime.SessionConfig{
		SessionID:        "erya-ingest-" + shortDigest(req.Prompt),
		Model:            req.Config.Model,
		Profile:          req.Config.Profile,
		WorkingDirectory: req.Config.WorkDir,
		PermissionMode:   req.Config.PermissionMode,
		HarnessEnv:       cloneStringMap(sessionEnv),
	})
	if err != nil {
		return "", fmt.Errorf("ingest: open harness session: %w", err)
	}
	defer func() { _ = session.Close(ctx) }()
	summary, err := session.RunTurn(ctx, req.Prompt, nil)
	if err != nil {
		return "", fmt.Errorf("ingest: harness turn failed: %w", err)
	}
	return summary.FinalContent, nil
}

// Executor implements nib's TaskExecutor for erya.ingest.v1.
type Executor struct {
	httpClient    *http.Client
	environ       func() []string
	runner        HarnessRunner
	harnessOpener OpenHarnessFunc
	openerOptions runtime.OpenerOptions
	resolver      HostResolver
	fetchClient   *http.Client
	fetchTimeout  time.Duration
	externalFetch *ExternalFetcher
}

// ExecutorOption customizes an Executor.
type ExecutorOption func(*Executor)

// WithHTTPClient injects the control-plane HTTP client.
func WithHTTPClient(client *http.Client) ExecutorOption {
	return func(e *Executor) { e.httpClient = client }
}

// WithHostEnviron injects the host environment source (defaults to os.Environ).
func WithHostEnviron(environ func() []string) ExecutorOption {
	return func(e *Executor) { e.environ = environ }
}

// WithHarnessRunner injects a harness runner (used by tests and embedded hosts).
func WithHarnessRunner(runner HarnessRunner) ExecutorOption {
	return func(e *Executor) { e.runner = runner }
}

// WithHarnessOpener overrides the host subprocess opener used by the default runner.
func WithHarnessOpener(open OpenHarnessFunc) ExecutorOption {
	return func(e *Executor) { e.harnessOpener = open }
}

// WithExternalFetcher injects the 106b-backed external URL fetcher.
func WithExternalFetcher(fetcher *ExternalFetcher) ExecutorOption {
	return func(e *Executor) { e.externalFetch = fetcher }
}

// WithExternalResolver injects the DNS resolver used for external URL validation.
func WithExternalResolver(resolver HostResolver) ExecutorOption {
	return func(e *Executor) { e.resolver = resolver }
}

// WithExternalHTTPClient overrides the external fetch HTTP client after validation.
func WithExternalHTTPClient(client *http.Client) ExecutorOption {
	return func(e *Executor) { e.fetchClient = client }
}

// NewExecutor constructs the erya.ingest.v1 TaskExecutor.
func NewExecutor(opts ...ExecutorOption) *Executor {
	e := &Executor{
		environ:      os.Environ,
		fetchTimeout: defaultExternalFetchTimeout,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(e)
		}
	}
	return e
}

var _ executor.TaskExecutor = (*Executor)(nil)

// Execute runs one ingest task end-to-end. It creates/recovers an idempotent
// overlay, stages a compiled revision, evals with at most one repair round,
// and submits for human review without ever calling Apply.
func (e *Executor) Execute(ctx context.Context, task executor.AssignedTask, rt executor.Runtime) (executor.Outcome, error) {
	payload, spec, client, err := decodeTaskForExecution(task, e.httpClient)
	if err != nil {
		return executor.Outcome{}, err
	}
	emitEvent(ctx, rt, "ingest.read_context", map[string]any{"task_id": spec.TaskID, "space_path": spec.SpacePath})
	spaceCtx, err := LoadSpaceContext(ctx, client, spec)
	if err != nil {
		return e.finishError(ctx, payload.DelegationToken, err), nil
	}
	materials, workDir, cleanup, err := e.loadMaterials(ctx, client, spec, payload.Harness)
	if err != nil {
		return e.finishError(ctx, payload.DelegationToken, err), nil
	}
	defer cleanup()
	queries := CandidateSearchQueries(spec, materials)
	candidates, err := GatherCandidateWikis(ctx, client, spec, queries)
	if err != nil {
		return e.finishError(ctx, payload.DelegationToken, err), nil
	}
	spaceCtx.CandidateWikis = candidates
	detail, doneOutcome, err := e.ensureOverlay(ctx, client, spec, rt, payload.DelegationToken)
	if err != nil {
		return e.finishError(ctx, payload.DelegationToken, err), nil
	}
	if doneOutcome != nil {
		return *doneOutcome, nil
	}
	overlayID := detail.OverlayID
	baseRev := detail.CurrentRev
	if detail.HasWorkingChanges {
		if err := client.ClearWorking(ctx, overlayID); err != nil {
			return e.finishError(ctx, payload.DelegationToken, err), nil
		}
	}
	harnessConfig := payload.Harness
	if harnessConfig.WorkDir == "" && workDir != "" {
		harnessConfig.WorkDir = workDir
	}
	baseEnv := SanitizeHarnessBaseEnv(e.hostEnviron())
	hc, err := e.runHarnessAndCompile(ctx, client, spec, spaceCtx, materials, candidates, harnessConfig, baseEnv, rt, task.Attempt)
	if err != nil {
		return e.finishError(ctx, payload.DelegationToken, err), nil
	}
	v1Ops := orderOverlayOps(hc.compiled.Ops)
	currentRev, detail, err := e.stageCheckpointV1(ctx, client, spec, overlayID, baseRev, detail, v1Ops, hc.compiled, rt)
	if err != nil {
		return e.finishError(ctx, payload.DelegationToken, err), nil
	}
	currentRev, detail, err = e.selfCheckAndRepair(ctx, client, spec, spaceCtx, hc, overlayID, currentRev, detail, v1Ops, rt)
	if err != nil {
		return e.finishError(ctx, payload.DelegationToken, err), nil
	}
	emitEvent(ctx, rt, "ingest.submit_review", map[string]any{"overlay_id": overlayID, "rev": currentRev})
	if _, err := client.SubmitReview(ctx, overlayID, currentRev); err != nil {
		return e.finishError(ctx, payload.DelegationToken, err), nil
	}
	emitEvent(ctx, rt, "ingest.succeeded", map[string]any{"overlay_id": overlayID, "rev": currentRev})
	return succeededOutcome(), nil
}

func decodeTaskForExecution(task executor.AssignedTask, httpClient *http.Client) (IngestTaskPayload, IngestTaskSpec, *Client, error) {
	payload, err := DecodeIngestTaskPayload(task.Spec.Payload)
	if err != nil {
		return IngestTaskPayload{}, IngestTaskSpec{}, nil,
			fmt.Errorf("%w: ingest task payload is invalid", domain.ErrInvalidInput)
	}
	spec, err := payload.Spec.Normalize()
	if err != nil {
		return payload, IngestTaskSpec{}, nil,
			fmt.Errorf("%w: ingest task spec is invalid", domain.ErrInvalidInput)
	}
	for index, src := range spec.Sources {
		if err := ValidateSourceMaterial(src); err != nil {
			return payload, IngestTaskSpec{}, nil,
				fmt.Errorf("%w: ingest source %d is invalid", domain.ErrInvalidInput, index)
		}
	}
	client, err := NewClient(payload.ServerURL, payload.DelegationToken, httpClient)
	if err != nil {
		if errors.Is(err, ErrInvalidDelegationToken) {
			return payload, IngestTaskSpec{}, nil, fmt.Errorf("%w: delegation token is invalid", ErrInvalidDelegationToken)
		}
		return payload, IngestTaskSpec{}, nil, fmt.Errorf("%w: control plane server_url is invalid", ErrControlPlane)
	}
	return payload, spec, client, err
}

func (e *Executor) ensureOverlay(ctx context.Context, client *Client, spec IngestTaskSpec, rt executor.Runtime, token string) (OverlayDetail, *executor.Outcome, error) {
	emitEvent(ctx, rt, "ingest.create_overlay", map[string]any{"task_id": spec.TaskID})
	detail, _, err := client.CreateOverlay(ctx, CreateOverlayRequest{
		IdempotencyKey:      spec.IdempotencyKey,
		SpacePath:           spec.SpacePath,
		Title:               DeterministicOverlayTitle(spec),
		DescriptionMarkdown: DeterministicOverlayDescription(spec),
	})
	if err != nil {
		return OverlayDetail{}, nil, err
	}
	switch detail.Status {
	case domain.OverlayPendingReview, domain.OverlayApplied:
		emitEvent(ctx, rt, "ingest.already_submitted", map[string]any{"overlay_id": detail.OverlayID, "status": detail.Status})
		outcome := succeededOutcome()
		return detail, &outcome, nil
	case domain.OverlayDiscarded:
		outcome := e.failedOutcome(token, fmt.Errorf("ingest: overlay %s is DISCARDED for idempotency key %q", detail.OverlayID, spec.IdempotencyKey))
		return detail, &outcome, nil
	case domain.OverlayDraft:
		return detail, nil, nil
	default:
		outcome := e.failedOutcome(token, fmt.Errorf("ingest: overlay %s has unexpected status %q", detail.OverlayID, detail.Status))
		return detail, &outcome, nil
	}
}

type harnessCompile struct {
	compiled   IngestCompileResult
	baseWikis  map[string]BaseWikiSnapshot
	prompt     string
	runner     HarnessRunner
	baseEnv    []string
	sessionEnv map[string]string
	config     HarnessConfig
}

func (e *Executor) runHarnessAndCompile(
	ctx context.Context,
	client *Client,
	spec IngestTaskSpec,
	spaceCtx SpaceContext,
	materials []SourceMaterial,
	candidates []BaseWikiSnapshot,
	harnessConfig HarnessConfig,
	baseEnv []string,
	rt executor.Runtime,
	attempt uint64,
) (harnessCompile, error) {
	baseWikis := make(map[string]BaseWikiSnapshot, len(candidates))
	for _, wiki := range candidates {
		baseWikis[wiki.EntityID] = wiki
	}
	prompt := BuildExtractionPrompt(PromptInput{Spec: spec, Space: spaceCtx, Materials: materials, ExistingWikis: candidates})
	emitEvent(ctx, rt, "ingest.run_harness", map[string]any{"task_id": spec.TaskID, "attempt": attempt})
	runner := e.harnessRunner()
	sessionEnv, err := ResolveHarnessSessionEnv(harnessConfig, e.hostEnviron())
	if err != nil {
		return harnessCompile{}, err
	}
	rawIR, err := runner.Run(ctx, HarnessRunRequest{Prompt: prompt, BaseEnv: baseEnv, Config: harnessConfig, SessionEnv: sessionEnv})
	if err != nil {
		return harnessCompile{}, err
	}
	ir, err := ParseAndValidateExtractionIR(normalizeHarnessJSON(rawIR), spaceCtx.EffectiveOntology)
	if err != nil {
		return harnessCompile{}, err
	}
	if err := ResolveBaseWikis(ctx, client, spaceCtx.Catalog, spec.SpacePath, CollectIRReferencedEntityIDs(ir), baseWikis); err != nil {
		return harnessCompile{}, err
	}
	compiled, err := CompileExtractionIR(spec, ir, spaceCtx.Catalog, spaceCtx.BaseSpace, baseWikis, spaceCtx.AnchorOntologyForCompile())
	if err != nil {
		return harnessCompile{}, err
	}
	return harnessCompile{compiled: compiled, baseWikis: baseWikis, prompt: prompt, runner: runner, baseEnv: baseEnv, sessionEnv: sessionEnv, config: harnessConfig}, nil
}

func (e *Executor) stageCheckpointV1(
	ctx context.Context,
	client *Client,
	spec IngestTaskSpec,
	overlayID string,
	baseRev uint64,
	detail OverlayDetail,
	ops []domain.OverlayItemOp,
	compiled IngestCompileResult,
	rt executor.Runtime,
) (uint64, OverlayDetail, error) {
	emitEvent(ctx, rt, "ingest.stage_v1", map[string]any{"overlay_id": overlayID, "ops": len(ops)})
	if err := stageOverlayOps(ctx, client, overlayID, ops); err != nil {
		return 0, detail, err
	}
	revision, err := client.Checkpoint(ctx, overlayID, baseRev, checkpointSummary(spec, "v1"))
	if err != nil {
		return 0, detail, err
	}
	detail, err = applyOverlayDescription(ctx, client, detail, compiled.SummaryMarkdown)
	if err != nil {
		return revision.Rev, detail, err
	}
	detail, err = addOverlayComments(ctx, client, detail, compiled.ReviewComments)
	return revision.Rev, detail, err
}

func (e *Executor) selfCheckAndRepair(
	ctx context.Context,
	client *Client,
	spec IngestTaskSpec,
	spaceCtx SpaceContext,
	hc harnessCompile,
	overlayID string,
	currentRev uint64,
	detail OverlayDetail,
	v1Ops []domain.OverlayItemOp,
	rt executor.Runtime,
) (uint64, OverlayDetail, error) {
	emitEvent(ctx, rt, "ingest.eval", map[string]any{"overlay_id": overlayID, "rev": currentRev})
	evalResp, evalErr := client.EvalOverlay(ctx, overlayID)
	failed, fatalErr := evalFailure(evalResp, evalErr)
	if fatalErr != nil {
		return currentRev, detail, fatalErr
	}
	if !failed {
		return currentRev, detail, nil
	}
	diagnostics := FormatEvalDiagnostics(evalResp.StaticDiagnostics, evalErr)
	return e.repairOverlayOnce(ctx, client, spec, spaceCtx, hc.baseWikis, hc.prompt, hc.baseEnv, hc.sessionEnv, hc.config, hc.runner, overlayID, currentRev, detail, v1Ops, diagnostics, rt)
}

func (e *Executor) repairOverlayOnce(
	ctx context.Context,
	client *Client,
	spec IngestTaskSpec,
	spaceCtx SpaceContext,
	baseWikis map[string]BaseWikiSnapshot,
	basePrompt string,
	baseEnv []string,
	sessionEnv map[string]string,
	harnessConfig HarnessConfig,
	runner HarnessRunner,
	overlayID string,
	v1Rev uint64,
	detail OverlayDetail,
	v1Ops []domain.OverlayItemOp,
	diagnostics string,
	rt executor.Runtime,
) (uint64, OverlayDetail, error) {
	repairPrompt := BuildRepairPrompt(basePrompt, diagnostics)
	rawIR, err := runner.Run(ctx, HarnessRunRequest{Prompt: repairPrompt, BaseEnv: baseEnv, Config: harnessConfig, SessionEnv: sessionEnv})
	if err != nil {
		return v1Rev, detail, err
	}
	ir, err := ParseAndValidateExtractionIR(normalizeHarnessJSON(rawIR), spaceCtx.EffectiveOntology)
	if err != nil {
		return v1Rev, detail, err
	}
	if err := ResolveBaseWikis(ctx, client, spaceCtx.Catalog, spec.SpacePath, CollectIRReferencedEntityIDs(ir), baseWikis); err != nil {
		return v1Rev, detail, err
	}
	compiled, err := CompileExtractionIR(spec, ir, spaceCtx.Catalog, spaceCtx.BaseSpace, baseWikis, spaceCtx.AnchorOntologyForCompile())
	if err != nil {
		return v1Rev, detail, err
	}
	repairOps := diffOverlayOps(v1Ops, orderOverlayOps(compiled.Ops))
	if err := client.ClearWorking(ctx, overlayID); err != nil {
		return v1Rev, detail, err
	}
	if err := stageOverlayOps(ctx, client, overlayID, repairOps); err != nil {
		return v1Rev, detail, err
	}
	revision, err := client.Checkpoint(ctx, overlayID, v1Rev, checkpointSummary(spec, "v2"))
	if err != nil {
		return v1Rev, detail, err
	}
	detail, err = applyOverlayDescription(ctx, client, detail, compiled.SummaryMarkdown)
	if err != nil {
		return revision.Rev, detail, err
	}
	detail, err = addOverlayComments(ctx, client, detail, compiled.ReviewComments)
	if err != nil {
		return revision.Rev, detail, err
	}
	emitEvent(ctx, rt, "ingest.eval_repair", map[string]any{"overlay_id": overlayID, "rev": revision.Rev})
	evalResp, evalErr := client.EvalOverlay(ctx, overlayID)
	failed, fatalErr := evalFailure(evalResp, evalErr)
	if fatalErr != nil {
		return revision.Rev, detail, fatalErr
	}
	if failed {
		failureDiagnostics := FormatEvalDiagnostics(evalResp.StaticDiagnostics, evalErr)
		failedMarkdown := compiled.SummaryMarkdown + "\n\n## Ingest self-check failed after repair\n\n" + failureDiagnostics
		updatedDetail, writeErr := applyOverlayDescriptionWithRetry(ctx, client, detail, failedMarkdown)
		writeStatus := "stored"
		if writeErr != nil {
			writeStatus = "write failed: " + writeErr.Error()
		} else {
			detail = updatedDetail
		}
		return revision.Rev, detail, fmt.Errorf("ingest: overlay %s eval failed after %d repair round: %s (terminal diagnostics %s)", overlayID, maxHarnessRepairRuns, strings.TrimSpace(failureDiagnostics), writeStatus)
	}
	return revision.Rev, detail, nil
}

func (e *Executor) loadMaterials(ctx context.Context, client *Client, spec IngestTaskSpec, harness HarnessConfig) ([]SourceMaterial, string, func(), error) {
	workDir := strings.TrimSpace(harness.WorkDir)
	cleanup := func() {}
	if workDir == "" {
		tmp, err := os.MkdirTemp("", "erya-ingest-")
		if err != nil {
			return nil, "", cleanup, fmt.Errorf("ingest: create material workdir: %w", err)
		}
		workDir = tmp
		cleanup = func() { _ = os.RemoveAll(tmp) }
	} else if err := os.MkdirAll(workDir, 0o700); err != nil {
		return nil, "", cleanup, fmt.Errorf("ingest: create material workdir: %w", err)
	}
	materialDir := filepath.Join(workDir, "materials")
	if err := os.MkdirAll(materialDir, 0o700); err != nil {
		cleanup()
		return nil, "", func() {}, fmt.Errorf("ingest: create material dir: %w", err)
	}
	materials := make([]SourceMaterial, 0, len(spec.Sources))
	for _, src := range spec.Sources {
		material := SourceMaterial{Source: src}
		if IsExternalSource(src) {
			fetcher := e.externalFetcher()
			fetched, err := fetcher.Fetch(ctx, src.ExternalURL)
			if err != nil {
				cleanup()
				return nil, "", func() {}, fmt.Errorf("ingest: fetch external source %q: %w", src.SourceID, err)
			}
			material.Text = fetched.Markdown
			material.FetchedTitle = fetched.Title
			material.FetchedURL = fetched.FinalURL
			meta, err := client.UploadBlob(ctx, spec.SpacePath, externalBlobTitle(fetched, src), ExternalMarkdownFilename(src.ExternalURL), []byte(fetched.Markdown))
			if err != nil {
				cleanup()
				return nil, "", func() {}, fmt.Errorf("ingest: upload fetched markdown for %q: %w", src.SourceID, err)
			}
			material.UploadedBlobID = meta.BlobID
			material.AttachmentPath = writeMaterialFile(materialDir, src.SourceID, ExternalMarkdownFilename(src.ExternalURL), []byte(fetched.Markdown))
			materials = append(materials, material)
			continue
		}
		data, err := client.GetBlob(ctx, src.BlobID)
		if err != nil {
			cleanup()
			return nil, "", func() {}, fmt.Errorf("ingest: load blob %q for source %q: %w", src.BlobID, src.SourceID, err)
		}
		filename := safeMaterialFilename(src.Filename, src.SourceID)
		material.AttachmentPath = writeMaterialFile(materialDir, src.SourceID, filename, data)
		if isLikelyTextBlob(data) {
			material.Text = strings.TrimSpace(string(data))
		} else {
			material.Binary = true
		}
		materials = append(materials, material)
	}
	return materials, workDir, cleanup, nil
}

func (e *Executor) externalFetcher() *ExternalFetcher {
	if e.externalFetch != nil {
		return e.externalFetch
	}
	return &ExternalFetcher{
		Resolver: e.resolver,
		Timeout:  e.fetchTimeout,
		Client:   e.fetchClient,
	}
}

func (e *Executor) harnessRunner() HarnessRunner {
	if e.runner != nil {
		return e.runner
	}
	return &subprocessHarnessRunner{open: e.harnessOpener, opts: e.openerOptions}
}

func (e *Executor) hostEnviron() []string {
	if e.environ != nil {
		return e.environ()
	}
	return os.Environ()
}

func (e *Executor) finishError(ctx context.Context, token string, err error) executor.Outcome {
	if err != nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	return e.failedOutcome(token, err)
}

// SanitizeHarnessBaseEnv strips control-plane, cloud, and model credentials
// from the host environment before launching the harness subprocess.
func SanitizeHarnessBaseEnv(environ []string) []string {
	plain := make([]string, 0, 1)
	filtered := make([]string, 0, len(environ))
	for _, entry := range environ {
		if key, _, ok := strings.Cut(entry, "="); ok && key == conformancePlainEnvKey {
			plain = append(plain, entry)
			continue
		}
		filtered = append(filtered, entry)
	}
	sanitized := sandboxruntime.SanitizeHostBaseEnvWithPolicy(filtered, HarnessEnvExtraKeys, HarnessEnvExtraPrefixes)
	for _, entry := range plain {
		if !slicesContains(sanitized, entry) {
			sanitized = append(sanitized, entry)
		}
	}
	return sanitized
}

func slicesContains(entries []string, target string) bool {
	for _, entry := range entries {
		if entry == target {
			return true
		}
	}
	return false
}

// SanitizeHarnessSessionEnv applies the same credential-stripping policy to an
// explicit harness session environment map supplied by a task payload.
func SanitizeHarnessSessionEnv(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	entries := make([]string, 0, len(env))
	for key, value := range env {
		if !validEnvironmentName(key) {
			continue
		}
		entries = append(entries, key+"="+value)
	}
	sort.Strings(entries)
	sanitized := SanitizeHarnessBaseEnv(entries)
	out := make(map[string]string, len(sanitized))
	for _, entry := range sanitized {
		if key, value, ok := strings.Cut(entry, "="); ok {
			out[key] = value
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ResolveHarnessSessionEnv builds the in-memory Harness session environment.
// Reserved credential keys and prefixes are stripped from explicit Env values,
// while explicitly approved task-level EnvRefs are materialized from the host
// environment and take precedence. Control-plane token references (ERYA_,
// DAPR_, NIB_) are rejected even through EnvRefs.
func ResolveHarnessSessionEnv(config HarnessConfig, hostEnviron []string) (map[string]string, error) {
	env := SanitizeHarnessSessionEnv(config.Env)
	if len(config.EnvRefs) == 0 {
		return env, nil
	}
	hostEnv := environEntriesMap(hostEnviron)
	resolved := make(map[string]string, len(config.EnvRefs))
	for _, dstKey := range sortedStringMapKeys(config.EnvRefs) {
		srcEnv := config.EnvRefs[dstKey]
		if !validEnvironmentName(dstKey) || !validEnvironmentName(srcEnv) {
			return nil, fmt.Errorf("%w: harness env_refs[%q] (%q) must be valid environment variable names", domain.ErrInvalidInput, dstKey, srcEnv)
		}
		if isReservedControlPlaneEnvName(srcEnv) {
			return nil, fmt.Errorf("%w: harness env_refs[%q] must not reference reserved control-plane credential %q", domain.ErrInvalidInput, dstKey, srcEnv)
		}
		value, ok := hostEnv[srcEnv]
		if !ok || strings.TrimSpace(value) == "" {
			return nil, fmt.Errorf("%w: harness env_refs[%q] (%q) is not set or empty", domain.ErrInvalidInput, dstKey, srcEnv)
		}
		resolved[dstKey] = value
	}
	if env == nil {
		env = make(map[string]string, len(resolved))
	}
	for key, value := range resolved {
		env[key] = value
	}
	return env, nil
}

func environEntriesMap(environ []string) map[string]string {
	out := make(map[string]string, len(environ))
	for _, entry := range environ {
		if key, value, ok := strings.Cut(entry, "="); ok {
			out[key] = value
		}
	}
	return out
}

func sortedStringMapKeys(in map[string]string) []string {
	keys := make([]string, 0, len(in))
	for key := range in {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func validEnvironmentName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'A' && r <= 'Z':
		case r >= 'a' && r <= 'z':
		case r == '_':
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}

func isReservedControlPlaneEnvName(name string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	for _, prefix := range []string{"ERYA_", "DAPR_", "NIB_"} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	for _, key := range HarnessEnvExtraKeys {
		if upper == strings.ToUpper(key) {
			return true
		}
	}
	return false
}

// DeterministicOverlayTitle derives the replay-stable overlay title from the
// task spec only.
func DeterministicOverlayTitle(spec IngestTaskSpec) string {
	if title := strings.TrimSpace(spec.BatchTitle); title != "" {
		return "Ingest: " + title
	}
	if len(spec.Sources) == 1 {
		if name := strings.TrimSpace(spec.Sources[0].Filename); name != "" {
			return "Ingest: " + name
		}
	}
	return "Ingest: " + spec.TaskID
}

// DeterministicOverlayDescription derives the replay-stable initial overlay
// description from the task spec only.
func DeterministicOverlayDescription(spec IngestTaskSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Ingest task `%s` for space `%s` (mode `%s`).\n\n", spec.TaskID, spec.SpacePath, spec.Mode)
	b.WriteString("Sources:\n")
	for _, src := range spec.Sources {
		fmt.Fprintf(&b, "- `%s`", src.SourceID)
		if src.Filename != "" {
			fmt.Fprintf(&b, " filename=`%s`", src.Filename)
		}
		if src.BlobID != "" {
			fmt.Fprintf(&b, " blob_id=`%s`", src.BlobID)
		}
		if src.ExternalURL != "" {
			fmt.Fprintf(&b, " external_url=`%s`", src.ExternalURL)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func checkpointSummary(spec IngestTaskSpec, version string) string {
	return fmt.Sprintf("ingest task %s (%s)", spec.TaskID, version)
}

func orderOverlayOps(ops []domain.OverlayItemOp) []domain.OverlayItemOp {
	ordered := append([]domain.OverlayItemOp(nil), ops...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return overlayOpRank(ordered[i]) < overlayOpRank(ordered[j])
	})
	return ordered
}

func overlayOpRank(op domain.OverlayItemOp) int {
	if op.Kind == domain.OverlayDelete {
		return -1
	}
	if op.Item == nil {
		return 9
	}
	switch op.Item.Kind {
	case domain.ItemTermDef, domain.ItemRuleDef:
		return 0
	case domain.ItemEntityReg:
		return 1
	case domain.ItemObservation, domain.ItemMention, domain.ItemMentionLink:
		return 2
	case domain.ItemClaim, domain.ItemPeerLinkPropose, domain.ItemPeerLinkRevoke:
		return 3
	case domain.ItemWikiDoc:
		return 4
	default:
		return 8
	}
}

func stageOverlayOps(ctx context.Context, client *Client, overlayID string, ops []domain.OverlayItemOp) error {
	chunks, err := chunkOverlayOps(ops)
	if err != nil {
		return err
	}
	for _, chunk := range chunks {
		if _, err := client.StageWorking(ctx, overlayID, chunk); err != nil {
			return err
		}
	}
	return nil
}

func chunkOverlayOps(ops []domain.OverlayItemOp) ([][]domain.OverlayItemOp, error) {
	if len(ops) == 0 {
		return nil, nil
	}
	chunks := make([][]domain.OverlayItemOp, 0, 1)
	current := make([]domain.OverlayItemOp, 0)
	currentSize := len(`{"ops":[]}`)
	for _, op := range ops {
		encoded, err := json.Marshal(op)
		if err != nil {
			return nil, fmt.Errorf("ingest: marshal overlay op: %w", err)
		}
		if len(encoded)+64 > maxWorkingChunkBytes {
			return nil, fmt.Errorf("%w: overlay op %q exceeds staging chunk budget", domain.ErrInvalidInput, op.ItemKey)
		}
		if len(current) > 0 && currentSize+len(encoded)+1 > maxWorkingChunkBytes {
			chunks = append(chunks, current)
			current = make([]domain.OverlayItemOp, 0)
			currentSize = len(`{"ops":[]}`)
		}
		current = append(current, op)
		currentSize += len(encoded) + 1
	}
	if len(current) > 0 {
		chunks = append(chunks, current)
	}
	return chunks, nil
}

func diffOverlayOps(oldOps, newOps []domain.OverlayItemOp) []domain.OverlayItemOp {
	oldItems := make(map[string]string, len(oldOps))
	for _, op := range oldOps {
		if op.Kind != domain.OverlayUpsert || op.Item == nil {
			continue
		}
		key := overlayOpKey(op)
		oldItems[key] = canonicalOverlayItem(op.Item)
	}
	newKeys := make(map[string]bool, len(newOps))
	for _, op := range newOps {
		if op.Kind == domain.OverlayUpsert && op.Item != nil {
			newKeys[overlayOpKey(op)] = true
		}
	}
	oldKeys := make([]string, 0, len(oldItems))
	for key := range oldItems {
		oldKeys = append(oldKeys, key)
	}
	sort.Strings(oldKeys)
	deletes := make([]domain.OverlayItemOp, 0)
	for _, key := range oldKeys {
		if !newKeys[key] {
			deletes = append(deletes, domain.OverlayItemOp{Kind: domain.OverlayDelete, ItemKey: key})
			continue
		}
		for _, op := range newOps {
			if op.Kind == domain.OverlayUpsert && op.Item != nil && overlayOpKey(op) == key {
				if canonicalOverlayItem(op.Item) != oldItems[key] {
					deletes = append(deletes, domain.OverlayItemOp{Kind: domain.OverlayDelete, ItemKey: key})
				}
				break
			}
		}
	}
	out := make([]domain.OverlayItemOp, 0, len(deletes)+len(newOps))
	out = append(out, deletes...)
	out = append(out, orderOverlayOps(newOps)...)
	return out
}

func overlayOpKey(op domain.OverlayItemOp) string {
	if op.ItemKey != "" {
		return op.ItemKey
	}
	if op.Item != nil {
		return op.Item.ItemKey()
	}
	return ""
}

func canonicalOverlayItem(item *domain.OverlayItem) string {
	encoded, err := json.Marshal(item)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func applyOverlayDescription(ctx context.Context, client *Client, detail OverlayDetail, markdown string) (OverlayDetail, error) {
	if detail.DescriptionMarkdown == markdown {
		return detail, nil
	}
	updated, err := client.UpdateDescription(ctx, detail.OverlayID, detail.DescriptionVersion, markdown)
	if err != nil {
		if IsClientError(err) {
			// Optimistic-lock drift on a resumed attempt: re-read comments/catalog
			// is not available without GET overlay, so fail closed with context.
			return detail, fmt.Errorf("ingest: update overlay description: %w", err)
		}
		return detail, err
	}
	return updated, nil
}

func applyOverlayDescriptionWithRetry(ctx context.Context, client *Client, detail OverlayDetail, markdown string) (OverlayDetail, error) {
	var lastErr error
	for attempt := 1; attempt <= maxOverlayDescriptionWriteAttempts; attempt++ {
		updated, err := applyOverlayDescription(ctx, client, detail, markdown)
		if err == nil {
			return updated, nil
		}
		lastErr = err
		if attempt == maxOverlayDescriptionWriteAttempts || IsClientError(err) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
			return detail, ctx.Err()
		case <-time.After(time.Duration(attempt) * 10 * time.Millisecond):
		}
	}
	return detail, lastErr
}

func addOverlayComments(ctx context.Context, client *Client, detail OverlayDetail, pending []PendingOverlayComment) (OverlayDetail, error) {
	if len(pending) == 0 {
		return detail, nil
	}
	existing, err := client.ListComments(ctx, detail.OverlayID)
	if err != nil {
		return detail, err
	}
	seen := make(map[string]bool, len(existing))
	for _, comment := range existing {
		seen[commentDedupeKey(comment.AnchorRef, comment.Body)] = true
	}
	for _, comment := range pending {
		body := strings.TrimSpace(comment.Body)
		if body == "" {
			continue
		}
		key := commentDedupeKey(comment.AnchorRef, body)
		if seen[key] {
			continue
		}
		if _, err := client.AddComment(ctx, detail.OverlayID, comment.AnchorRef, body); err != nil {
			return detail, err
		}
		seen[key] = true
	}
	return detail, nil
}

func commentDedupeKey(anchorRef, body string) string {
	return strings.TrimSpace(anchorRef) + "\x00" + strings.TrimSpace(body)
}

func evalFailure(resp EvalResponse, err error) (bool, error) {
	if err != nil {
		if IsClientError(err) {
			return true, nil
		}
		return false, err
	}
	return len(resp.StaticDiagnostics) > 0, nil
}

func normalizeHarnessJSON(raw string) []byte {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "```") {
		lines := strings.Split(trimmed, "\n")
		if len(lines) >= 2 {
			lines = lines[1:]
			if last := strings.TrimSpace(lines[len(lines)-1]); last == "```" {
				lines = lines[:len(lines)-1]
			}
			trimmed = strings.TrimSpace(strings.Join(lines, "\n"))
		}
	}
	return []byte(trimmed)
}

func (e *Executor) failedOutcome(token string, err error) executor.Outcome {
	var environ []string
	if e != nil {
		environ = e.hostEnviron()
	}
	return failedOutcomeWithSecrets(token, err, strippedHarnessEnvSecrets(environ))
}

func failedOutcomeWithSecrets(token string, err error, secrets []string) executor.Outcome {
	message := "ingest: failed"
	if err != nil {
		message = err.Error()
	}
	redactions := make([]string, 0, len(secrets)+1)
	if token != "" {
		redactions = append(redactions, token)
	}
	redactions = append(redactions, secrets...)
	sort.SliceStable(redactions, func(i, j int) bool {
		return len(redactions[i]) > len(redactions[j])
	})
	for _, secret := range redactions {
		if secret == "" {
			continue
		}
		message = strings.ReplaceAll(message, secret, "[REDACTED]")
	}
	return executor.Outcome{
		Status:       model.TaskStatusFailed,
		ErrorMessage: message,
		FinishedAt:   time.Now().UTC(),
	}
}

func strippedHarnessEnvSecrets(environ []string) []string {
	if len(environ) == 0 {
		return nil
	}
	sanitized := SanitizeHarnessBaseEnv(environ)
	kept := make(map[string]struct{}, len(sanitized))
	for _, entry := range sanitized {
		kept[entry] = struct{}{}
	}
	seen := make(map[string]struct{})
	var secrets []string
	for _, entry := range environ {
		if _, ok := kept[entry]; ok {
			continue
		}
		_, value, ok := strings.Cut(entry, "=")
		if !ok || value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		secrets = append(secrets, value)
	}
	return secrets
}

func succeededOutcome() executor.Outcome {
	return executor.Outcome{
		Status:     model.TaskStatusSucceeded,
		FinishedAt: time.Now().UTC(),
	}
}

func emitEvent(ctx context.Context, rt executor.Runtime, eventType string, payload any) {
	if executor.IsNilCapability(rt) {
		return
	}
	sink := rt.Events()
	if executor.IsNilCapability(sink) {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_ = sink.Emit(ctx, executor.Event{Type: eventType, Payload: raw, CreatedAt: time.Now().UTC()})
}

// AnchorOntologyForCompile returns the ancestor ontology layers used by the
// compiler (the local layer is supplied separately through BaseSpace).
func (c SpaceContext) AnchorOntologyForCompile() []domain.OntologyLayer {
	return c.AncestorOntology
}

func externalBlobTitle(fetched ExternalFetchResult, src IngestSource) string {
	if title := strings.TrimSpace(fetched.Title); title != "" {
		return title
	}
	if name := strings.TrimSpace(src.Filename); name != "" {
		return name
	}
	return "External Document"
}

func writeMaterialFile(dir, sourceID, filename string, data []byte) string {
	safeSource := sanitizeFileComponent(sourceID)
	safeName := sanitizeFileComponent(filename)
	target := filepath.Join(dir, safeSource+"-"+safeName)
	if err := os.WriteFile(target, data, 0o600); err != nil {
		return ""
	}
	return target
}

func safeMaterialFilename(filename, sourceID string) string {
	base := filepath.Base(strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/"))
	if base == "." || base == "/" || base == "" {
		base = sanitizeFileComponent(sourceID) + ".txt"
	}
	return base
}

func sanitizeFileComponent(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "material"
	}
	var b strings.Builder
	for _, r := range trimmed {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._")
	if out == "" {
		return "material"
	}
	if len(out) > 80 {
		out = out[:80]
	}
	return out
}

func isLikelyTextBlob(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return false
	}
	for _, b := range data {
		if b < 0x09 || (b > 0x0d && b < 0x20) {
			return false
		}
	}
	return strings.ToValidUTF8(string(data), "") == string(data)
}

func shortDigest(input string) string {
	sum := sha256Hex(input)
	return sum[:16]
}

func sha256Hex(input string) string {
	// small indirection keeps hash usage in one place for session IDs
	const hexDigits = "0123456789abcdef"
	hashed := sha256.Sum256([]byte(input))
	sum := hashed[:]
	out := make([]byte, len(sum)*2)
	for i, b := range sum {
		out[i*2] = hexDigits[b>>4]
		out[i*2+1] = hexDigits[b&0x0f]
	}
	return string(out)
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
