package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

// SpawnSagaStep identifies a deterministic stage in the 4-step cross-Actor
// process-spawn saga.
type SpawnSagaStep string

const (
	SpawnStepReserve         SpawnSagaStep = "RESERVE"
	SpawnStepCatalogRegister SpawnSagaStep = "CATALOG_REGISTER"
	SpawnStepWikiWrite       SpawnSagaStep = "WIKI_WRITE"
	SpawnStepActivate        SpawnSagaStep = "ACTIVATE"
)

// SpawnSagaResult captures the deterministic outcome of executing or resuming
// one 4-step cross-Actor process-spawn saga.
type SpawnSagaResult struct {
	OperationID          string                            `json:"operation_id"`
	InstanceID           string                            `json:"instance_id"`
	SpacePath            string                            `json:"space_path"`
	ProcessDefID         string                            `json:"process_def_id"`
	ProcessDefVersion    uint64                            `json:"process_def_version"`
	SpawnRuleID          string                            `json:"spawn_rule_id"`
	TriggerEventID       string                            `json:"trigger_event_id"`
	Status               space.SpawnReservationStatus      `json:"status"`
	ReserveOutcome       space.SpawnReserveOutcome         `json:"reserve_outcome,omitempty"`
	Activated            bool                              `json:"activated"`
	AlreadyActive        bool                              `json:"already_active,omitempty"`
	FirstTransition      *domain.PostSpawnTransitionResult `json:"first_transition,omitempty"`
	FirstTransitionError string                            `json:"first_transition_error,omitempty"`
}

// SpawnRecoveryReport summarizes one pass of RecoverPendingSpawns.
type SpawnRecoveryReport struct {
	SpacesScanned int               `json:"spaces_scanned"`
	PendingFound  int               `json:"pending_found"`
	Recovered     []SpawnSagaResult `json:"recovered,omitempty"`
	Failed        []string          `json:"failed,omitempty"`
}

const (
	spawnRecoveryInitialDelay = 50 * time.Millisecond
	spawnRecoveryMaxBackoff   = time.Second
	spawnRecoveryPassTimeout  = 10 * time.Second
	spawnPendingSentinelOpID  = "__spawn_recovery_pending__"
)

// SpawnSagaCoordinator orchestrates the 4-step deterministic cross-Actor spawn
// protocol (Reserve -> Catalog Register -> Wiki Write -> Activate + First
// Transition) and crash-intent recovery.
type SpawnSagaCoordinator struct {
	client         *ActorClient
	store          collab.Store
	coordinator    *EvalCoordinator
	durableBackend bool
	mu             sync.Mutex
	recoveryCancel context.CancelFunc
	recoveryWG     sync.WaitGroup
	startOnce      sync.Once
	closeOnce      sync.Once
}

// NewSpawnSagaCoordinator creates a spawn saga coordinator backed by the
// server's actor client, wiki store, and evaluation coordinator.
func NewSpawnSagaCoordinator(
	client *ActorClient,
	store collab.Store,
	coordinator *EvalCoordinator,
) *SpawnSagaCoordinator {
	return &SpawnSagaCoordinator{
		client:      client,
		store:       store,
		coordinator: coordinator,
	}
}

// attachNewSpawnSaga constructs a SpawnSagaCoordinator, attaches it to
// wikiStore when backed by wikiManifestCommitStore, and starts its cancellable
// startup pending-spawn recovery loop.
func attachNewSpawnSaga(
	client *ActorClient,
	store collab.Store,
	coordinator *EvalCoordinator,
	durableBackend bool,
) *SpawnSagaCoordinator {
	saga := NewSpawnSagaCoordinator(client, store, coordinator)
	saga.durableBackend = durableBackend
	attachSpawnSaga(store, saga)
	saga.StartRecovery()
	return saga
}

// StartRecovery starts a cancellable background pass that resumes any durable
// PENDING_ACTIVATION spawn intents on startup and retries transient failures
// with bounded backoff until clean or stopped via Close.
func (s *SpawnSagaCoordinator) StartRecovery() {
	if s == nil || s.client == nil || s.store == nil {
		return
	}
	if !s.durableBackend && !s.hasPendingRecoverySentinel(context.Background()) {
		return
	}
	s.startOnce.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		s.recoveryCancel = cancel
		s.recoveryWG.Add(1)
		go s.runStartupRecoveryLoop(ctx)
	})
}

func (s *SpawnSagaCoordinator) hasPendingRecoverySentinel(ctx context.Context) bool {
	if s == nil || s.store == nil {
		return false
	}
	marker, err := s.store.GetWikiSagaOperation(ctx, spawnPendingSentinelOpID)
	return err == nil && marker.TargetVersion > 0
}

func (s *SpawnSagaCoordinator) markPendingRecoverySentinel(ctx context.Context, dirty bool) {
	if s == nil || s.store == nil {
		return
	}
	var targetVersion uint64
	if dirty {
		targetVersion = 1
	}
	_ = s.store.PutWikiSagaOperation(ctx, collab.WikiSagaOperation{
		OperationID:    spawnPendingSentinelOpID,
		EntityID:       spawnPendingSentinelOpID,
		OwnerSpacePath: "/",
		TargetVersion:  targetVersion,
	})
}

// Close cancels and joins any running background recovery goroutine.
func (s *SpawnSagaCoordinator) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		if s.recoveryCancel != nil {
			s.recoveryCancel()
		}
		s.recoveryWG.Wait()
	})
}

func (s *SpawnSagaCoordinator) runStartupRecoveryLoop(ctx context.Context) {
	defer s.recoveryWG.Done()
	delay := spawnRecoveryInitialDelay
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		passCtx, cancel := context.WithTimeout(ctx, spawnRecoveryPassTimeout)
		report, err := s.RecoverPendingSpawns(passCtx)
		cancel()
		if err == nil && len(report.Failed) == 0 {
			return
		}
		if isSpawnMethodUnsupportedErr(err) {
			return
		}
		delay *= 2
		if delay > spawnRecoveryMaxBackoff {
			delay = spawnRecoveryMaxBackoff
		}
		timer.Reset(delay)
	}
}

// ReserveProcessSpawn invokes SpaceActor.ReserveProcessSpawn for spacePath.
func (c *ActorClient) ReserveProcessSpawn(
	ctx context.Context,
	spacePath string,
	req space.ReserveProcessSpawnReq,
) (*space.ReserveProcessSpawnResp, error) {
	var resp space.ReserveProcessSpawnResp
	if err := c.invokeSpaceJSON(ctx, spacePath, "ReserveProcessSpawn", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// MarkProcessSpawnActivated invokes SpaceActor.MarkProcessSpawnActivated.
func (c *ActorClient) MarkProcessSpawnActivated(
	ctx context.Context,
	spacePath string,
	req space.MarkProcessSpawnActivatedReq,
) (*space.MarkProcessSpawnActivatedResp, error) {
	var resp space.MarkProcessSpawnActivatedResp
	if err := c.invokeSpaceJSON(ctx, spacePath, "MarkProcessSpawnActivated", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ReleaseFailedSpawnReservation invokes SpaceActor.ReleaseFailedSpawnReservation.
func (c *ActorClient) ReleaseFailedSpawnReservation(
	ctx context.Context,
	spacePath string,
	req space.ReleaseFailedSpawnReservationReq,
) (*space.ReleaseFailedSpawnReservationResp, error) {
	var resp space.ReleaseFailedSpawnReservationResp
	if err := c.invokeSpaceJSON(ctx, spacePath, "ReleaseFailedSpawnReservation", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// MarkProcessSpawnTerminated invokes SpaceActor.MarkProcessSpawnTerminated.
func (c *ActorClient) MarkProcessSpawnTerminated(
	ctx context.Context,
	spacePath string,
	req space.MarkProcessSpawnTerminatedReq,
) (*space.MarkProcessSpawnTerminatedResp, error) {
	var resp space.MarkProcessSpawnTerminatedResp
	if err := c.invokeSpaceJSON(ctx, spacePath, "MarkProcessSpawnTerminated", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ListActiveProcessSpawns invokes SpaceActor.ListActiveProcessSpawns.
func (c *ActorClient) ListActiveProcessSpawns(
	ctx context.Context,
	spacePath string,
	req space.ListProcessSpawnsReq,
) (*space.ListProcessSpawnsResp, error) {
	var resp space.ListProcessSpawnsResp
	if err := c.invokeSpaceJSON(ctx, spacePath, "ListActiveProcessSpawns", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ListPendingProcessSpawns invokes SpaceActor.ListPendingProcessSpawns.
func (c *ActorClient) ListPendingProcessSpawns(
	ctx context.Context,
	spacePath string,
	req space.ListProcessSpawnsReq,
) (*space.ListProcessSpawnsResp, error) {
	var resp space.ListProcessSpawnsResp
	if err := c.invokeSpaceJSON(ctx, spacePath, "ListPendingProcessSpawns", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *ActorClient) invokeSpaceJSON(
	ctx context.Context,
	spacePath, method string,
	req any,
	resp any,
) error {
	if c == nil || c.invoker == nil {
		return errors.New("server: nil actor client")
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("server: marshal %s request: %w", method, err)
	}
	raw, _, err := c.InvokeSpaceRawMeasured(ctx, spacePath, method, payload)
	if err != nil {
		return err
	}
	if resp == nil {
		return nil
	}
	if err := json.Unmarshal(raw, resp); err != nil {
		return fmt.Errorf("server: decode %s response: %w", method, err)
	}
	return nil
}

// ExecuteSpawnDecision runs the deterministic 4-step cross-Actor spawn saga for
// an already-adjudicated SpawnDecision.
func (s *SpawnSagaCoordinator) ExecuteSpawnDecision(
	ctx context.Context,
	acting protocol.CallerPrincipal,
	decision domain.SpawnDecision,
	manifest domain.SemanticManifest,
	firstTransitionCtx *spawnFirstTransitionContext,
) (SpawnSagaResult, error) {
	if s == nil || s.client == nil || s.store == nil {
		return SpawnSagaResult{}, errors.New("server: spawn saga coordinator is not initialized")
	}
	ownerSpace, err := domain.NormalizeSpacePath(decision.Origin.InstanceOwnerSpace)
	if err != nil {
		return SpawnSagaResult{}, err
	}
	// Step 1: atomic intent persistence & reservation in SpaceActor.
	reserveResp, err := s.client.ReserveProcessSpawn(ctx, ownerSpace, space.ReserveProcessSpawnReq{
		StableSpaceID:         ownerSpace,
		ProcessDefID:          decision.ProcessDefID,
		ProcessDefVersion:     decision.ProcessDefVersion,
		SpawnRuleID:           decision.RuleID,
		TriggerEventID:        decision.TriggerEventID,
		NormalizedBusinessKey: decision.NormalizedBusinessKey,
		ManifestDigest:        decision.ManifestDigest,
		InitStateID:           decision.InitStateID,
		SupportingRootObsIDs:  slices.Clone(decision.SupportingRootObsIDs),
		RoleBindings:          cloneSpawnRoleBindings(decision.RoleBindings),
	})
	if err != nil {
		return SpawnSagaResult{}, fmt.Errorf("spawn saga step 1 (reserve): %w", err)
	}
	res := reserveResp.Reservation
	result := spawnResultFromReservation(res)
	result.ReserveOutcome = reserveResp.Outcome

	switch res.Status {
	case space.SpawnStatusActive:
		result.Activated = true
		result.AlreadyActive = true
		return result, nil
	case space.SpawnStatusTerminated, space.SpawnStatusReleased:
		return result, nil
	case space.SpawnStatusPendingActivation:
		s.markPendingRecoverySentinel(ctx, true)
		if firstTransitionCtx != nil && firstTransitionCtx.TriggerEventKind == "" {
			firstTransitionCtx.TriggerEventKind = decision.TriggerEventKind
		}
		return s.completeFromReservation(ctx, acting, res, &manifest, reserveResp.Outcome, firstTransitionCtx)
	default:
		return SpawnSagaResult{}, fmt.Errorf("spawn saga: unexpected reservation status %q", res.Status)
	}
}

type spawnFirstTransitionContext struct {
	TriggerEventKind string
	InitStateID      string
	Dimension        string
	Facts            domain.EvalSnapshot
	PartOf           domain.PartOfView
	Coverage         domain.InputCoverage
	Transitions      []domain.ProcessTransitionSpec
	PerspectiveID    string
	StaticExclusions []domain.StaticExclusionProof
}

func (s *SpawnSagaCoordinator) completeFromReservation(
	ctx context.Context,
	acting protocol.CallerPrincipal,
	res space.SpawnReservation,
	manifestOpt *domain.SemanticManifest,
	reserveOutcome space.SpawnReserveOutcome,
	firstTransitionCtx *spawnFirstTransitionContext,
) (SpawnSagaResult, error) {
	ownerSpace := res.StableSpaceID
	result := spawnResultFromReservation(res)
	result.ReserveOutcome = reserveOutcome

	// Step 2: idempotent catalog registration (ObjectKind: process_instance + frozen manifest).
	manifest, err := s.ensureCatalogRegistration(ctx, res, manifestOpt)
	if err != nil {
		return result, fmt.Errorf("spawn saga step 2 (catalog register): %w", err)
	}

	// Step 3: deterministic idempotent Wiki document & binding write.
	if err := s.ensureProcessInstanceWiki(ctx, acting, res, manifest); err != nil {
		return result, fmt.Errorf("spawn saga step 3 (wiki write): %w", err)
	}

	// Step 4a: atomic activation in SpaceActor so instance becomes externally visible.
	actResp, err := s.client.MarkProcessSpawnActivated(ctx, ownerSpace, space.MarkProcessSpawnActivatedReq{
		StableSpaceID:      ownerSpace,
		OperationID:        res.OperationID,
		ReservedInstanceID: res.ReservedInstanceID,
	})
	if err != nil {
		return result, fmt.Errorf("spawn saga step 4 (activate): %w", err)
	}
	result.Status = actResp.Status
	result.Activated = actResp.Activated || actResp.AlreadyActive
	result.AlreadyActive = actResp.AlreadyActive

	// Step 4b: separate first-transition evaluation (never unconditionally advances).
	s.evaluateFirstTransition(ctx, res, manifest, firstTransitionCtx, &result)
	return result, nil
}

func (s *SpawnSagaCoordinator) ensureCatalogRegistration(
	ctx context.Context,
	res space.SpawnReservation,
	manifestOpt *domain.SemanticManifest,
) (domain.SemanticManifest, error) {
	manifest, err := s.resolveOrRegisterManifest(ctx, res, manifestOpt)
	if err != nil {
		return domain.SemanticManifest{}, err
	}
	if snap, snapErr := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{
		Caller:    &wikiSystemPrincipal,
		Scoped:    true,
		EntityIDs: []string{res.ReservedInstanceID},
	}); snapErr == nil && snap != nil {
		if existing, ok := snap.Catalog.EntityRegistry[res.ReservedInstanceID]; ok &&
			existing.OwnerSpacePath == res.StableSpaceID &&
			existing.EffectiveObjectKind() == domain.ObjectKindProcessInstance {
			return manifest, nil
		}
	}
	regResp, err := s.client.RegisterEntity(ctx, catalog.RegisterEntityReq{
		EntityID:       res.ReservedInstanceID,
		OwnerSpacePath: res.StableSpaceID,
		Visibility:     domain.VisibilityInternal,
		ObjectKind:     domain.ObjectKindProcessInstance,
	})
	if err != nil {
		return domain.SemanticManifest{}, err
	}
	if regResp == nil || regResp.Entity.EntityID != res.ReservedInstanceID {
		return domain.SemanticManifest{}, errors.New("catalog register returned mismatched entity")
	}
	return manifest, nil
}

func (s *SpawnSagaCoordinator) resolveOrRegisterManifest(
	ctx context.Context,
	res space.SpawnReservation,
	manifestOpt *domain.SemanticManifest,
) (domain.SemanticManifest, error) {
	if got, err := s.client.GetManifest(ctx, catalog.GetManifestReq{
		ProcessDefID: res.ProcessDefID,
		Version:      res.ProcessDefVersion,
	}); err == nil && got != nil {
		if res.ManifestDigest != "" && got.Manifest.SemanticDigest != res.ManifestDigest {
			return domain.SemanticManifest{}, fmt.Errorf(
				"%w: registered manifest digest %q does not match reservation digest %q",
				domain.ErrSnapshotConflict, got.Manifest.SemanticDigest, res.ManifestDigest,
			)
		}
		return got.Manifest, nil
	}
	if manifestOpt == nil || manifestOpt.ProcessDefID == "" {
		return domain.SemanticManifest{}, fmt.Errorf(
			"manifest %s@%d not found in catalog", res.ProcessDefID, res.ProcessDefVersion,
		)
	}
	built, err := domain.BuildSemanticManifest(manifestOpt.Clone())
	if err != nil {
		return domain.SemanticManifest{}, err
	}
	if res.ManifestDigest != "" && built.SemanticDigest != res.ManifestDigest {
		return domain.SemanticManifest{}, fmt.Errorf(
			"%w: candidate manifest digest %q does not match reservation digest %q",
			domain.ErrSnapshotConflict, built.SemanticDigest, res.ManifestDigest,
		)
	}
	regResp, err := s.client.RegisterManifest(ctx, catalog.RegisterManifestReq{Manifest: built})
	if err != nil {
		return domain.SemanticManifest{}, err
	}
	return regResp.Manifest, nil
}

func (s *SpawnSagaCoordinator) ensureProcessInstanceWiki(
	ctx context.Context,
	acting protocol.CallerPrincipal,
	res space.SpawnReservation,
	manifest domain.SemanticManifest,
) error {
	if existing, err := s.store.GetWikiDocument(ctx, res.ReservedInstanceID, 0); err == nil {
		if wikiDocMatchesSpawnReservation(existing.ContentMarkdown, res) {
			return s.recordSpawnWikiOperation(ctx, res)
		}
		return fmt.Errorf("spawn wiki document for %s exists with mismatched provenance", res.ReservedInstanceID)
	} else if !errors.Is(err, collab.ErrNotFound) {
		return err
	}

	author := acting
	if author.IdentityID == "" {
		author = wikiSystemPrincipal
	}
	markdown := renderSpawnedProcessInstanceMarkdown(res, manifest)
	doc := collab.WikiDocument{
		EntityID:        res.ReservedInstanceID,
		Version:         1,
		ContentMarkdown: markdown,
		AuthorPrincipal: author,
		Summary:         fmt.Sprintf("Auto-spawned process instance via %s (%s)", res.SpawnRuleID, res.OperationID),
	}
	if err := s.recordSpawnWikiOperation(ctx, res); err != nil {
		return err
	}
	if _, err := s.store.PutWikiDocument(ctx, 0, doc); err != nil {
		if errors.Is(err, collab.ErrStaleWikiVersion) {
			existing, getErr := s.store.GetWikiDocument(ctx, res.ReservedInstanceID, 0)
			if getErr == nil && wikiDocMatchesSpawnReservation(existing.ContentMarkdown, res) {
				return nil
			}
		}
		return err
	}
	return nil
}

func (s *SpawnSagaCoordinator) recordSpawnWikiOperation(
	ctx context.Context,
	res space.SpawnReservation,
) error {
	marker := collab.WikiSagaOperation{
		OperationID:    res.OperationID,
		EntityID:       res.ReservedInstanceID,
		BaseVersion:    0,
		TargetVersion:  1,
		OwnerSpacePath: res.StableSpaceID,
	}
	return s.store.PutWikiSagaOperation(ctx, marker)
}

func renderSpawnedProcessInstanceMarkdown(
	res space.SpawnReservation,
	manifest domain.SemanticManifest,
) string {
	version := res.ProcessDefVersion
	if version == 0 {
		version = manifest.Version
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Process Instance %s\n\n", res.ReservedInstanceID)
	fmt.Fprintf(&b, "[[process_bind:%s@%d|%s]]\n\n", res.ProcessDefID, version, res.ProcessDefID)
	fmt.Fprintf(&b, "<!-- spawned_by_event_id: %s -->\n", res.TriggerEventID)
	fmt.Fprintf(&b, "<!-- spawn_operation_id: %s -->\n", res.OperationID)
	fmt.Fprintf(&b, "<!-- spawn_rule_id: %s -->\n", res.SpawnRuleID)
	fmt.Fprintf(&b, "<!-- manifest_digest: %s -->\n", res.ManifestDigest)
	if len(res.RoleBindings) > 0 {
		b.WriteString("\n")
		bindings := cloneSpawnRoleBindings(res.RoleBindings)
		sort.Slice(bindings, func(i, j int) bool {
			if bindings[i].RoleName != bindings[j].RoleName {
				return bindings[i].RoleName < bindings[j].RoleName
			}
			return bindings[i].TargetID < bindings[j].TargetID
		})
		for _, rb := range bindings {
			fmt.Fprintf(&b, "- Role `%s`: [[entity:%s|%s]]\n", rb.RoleName, rb.TargetID, rb.TargetID)
		}
	}
	return b.String()
}

func wikiDocMatchesSpawnReservation(markdown string, res space.SpawnReservation) bool {
	return strings.Contains(markdown, "spawn_operation_id: "+res.OperationID) &&
		strings.Contains(markdown, "spawned_by_event_id: "+res.TriggerEventID) &&
		strings.Contains(markdown, "[[process_bind:"+res.ProcessDefID+"@")
}

func (s *SpawnSagaCoordinator) evaluateFirstTransition(
	ctx context.Context,
	res space.SpawnReservation,
	manifest domain.SemanticManifest,
	ftCtx *spawnFirstTransitionContext,
	out *SpawnSagaResult,
) {
	if ftCtx == nil {
		ftCtx = s.buildDefaultFirstTransitionContext(ctx, res, manifest)
	}
	if ftCtx == nil || len(ftCtx.Transitions) == 0 {
		return
	}
	decision := spawnDecisionFromReservation(res)
	if ftCtx.TriggerEventKind != "" {
		decision.TriggerEventKind = ftCtx.TriggerEventKind
	}
	if decision.InitStateID == "" && ftCtx.InitStateID != "" {
		decision.InitStateID = ftCtx.InitStateID
	}
	if decision.TriggerEventKind == "" || decision.InitStateID == "" {
		return
	}
	dimension := ftCtx.Dimension
	if strings.TrimSpace(dimension) == "" {
		dimension = "state"
	}
	perspective := ftCtx.PerspectiveID
	if strings.TrimSpace(perspective) == "" {
		perspective = processReplayPerspective
	}
	postResult, err := domain.EvaluatePostSpawnFirstTransition(domain.PostSpawnTransitionInput{
		Decision:          decision,
		SpawnedInstanceID: res.ReservedInstanceID,
		Dimension:         dimension,
		Manifest:          manifest,
		Facts:             ftCtx.Facts,
		PartOf:            ftCtx.PartOf,
		Coverage:          ftCtx.Coverage,
		Transitions:       ftCtx.Transitions,
		PerspectiveID:     perspective,
		StaticExclusions:  ftCtx.StaticExclusions,
	})
	if err != nil {
		out.FirstTransitionError = err.Error()
		return
	}
	out.FirstTransition = &postResult
}

func (s *SpawnSagaCoordinator) buildDefaultFirstTransitionContext(
	ctx context.Context,
	res space.SpawnReservation,
	manifest domain.SemanticManifest,
) *spawnFirstTransitionContext {
	transitions, defaultInit, dimension := wikiFrozenTransitionsAndInitial(manifest)
	if len(transitions) == 0 {
		return nil
	}
	state, err := s.client.rawState(ctx, res.StableSpaceID)
	if err != nil || state == nil {
		return nil
	}
	eventInfo, ok := buildProcessEventFromLedger(res.TriggerEventID, state.Ledger)
	if !ok {
		return nil
	}
	facts := buildSpawnEvalSnapshot(state.Ledger)
	return &spawnFirstTransitionContext{
		TriggerEventKind: eventInfo.event.Kind,
		InitStateID:      defaultInit,
		Dimension:        dimension,
		Facts:            facts,
		Coverage:         domain.InputCoverage{Complete: true},
		Transitions:      transitions,
		PerspectiveID:    processReplayPerspective,
	}
}

// RecoverPendingSpawns scans all specified spaces (or every active space in the
// catalog when spacePaths is empty) for PENDING_ACTIVATION reservations and
// resumes Steps 2 -> 3 -> 4 idempotently.
func (s *SpawnSagaCoordinator) RecoverPendingSpawns(
	ctx context.Context,
	spacePaths ...string,
) (SpawnRecoveryReport, error) {
	if s == nil || s.client == nil || s.store == nil {
		return SpawnRecoveryReport{}, errors.New("server: spawn saga coordinator is not initialized")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	spaces, err := s.resolveRecoverySpaces(ctx, spacePaths)
	if err != nil {
		return SpawnRecoveryReport{}, err
	}
	report := SpawnRecoveryReport{SpacesScanned: len(spaces)}
	var firstErr error
	for _, spacePath := range spaces {
		resp, listErr := s.client.ListPendingProcessSpawns(ctx, spacePath, space.ListProcessSpawnsReq{
			StableSpaceID: spacePath,
		})
		if listErr != nil {
			report.Failed = append(report.Failed, fmt.Sprintf("%s: %v", spacePath, listErr))
			if firstErr == nil {
				firstErr = listErr
			}
			continue
		}
		if resp == nil {
			continue
		}
		for _, res := range resp.Spawns {
			report.PendingFound++
			recovered, recErr := s.completeFromReservation(ctx, wikiSystemPrincipal, res, nil, "", nil)
			if recErr != nil {
				report.Failed = append(report.Failed, fmt.Sprintf("%s/%s: %v", spacePath, res.OperationID, recErr))
				if firstErr == nil {
					firstErr = recErr
				}
				continue
			}
			report.Recovered = append(report.Recovered, recovered)
		}
	}
	if firstErr == nil && len(report.Failed) == 0 && len(spacePaths) == 0 {
		s.markPendingRecoverySentinel(ctx, false)
	}
	return report, firstErr
}

func (s *SpawnSagaCoordinator) resolveRecoverySpaces(
	ctx context.Context,
	explicit []string,
) ([]string, error) {
	if len(explicit) > 0 {
		out := make([]string, 0, len(explicit))
		seen := make(map[string]bool, len(explicit))
		for _, raw := range explicit {
			norm, err := domain.NormalizeSpacePath(raw)
			if err != nil {
				return nil, err
			}
			if seen[norm] {
				continue
			}
			seen[norm] = true
			out = append(out, norm)
		}
		sort.Strings(out)
		return out, nil
	}
	snap, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{
		Caller:    &wikiSystemPrincipal,
		Scoped:    true,
		EntityIDs: []string{"_spawn_recovery_spaces"},
	})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(snap.Catalog.Spaces))
	for spacePath, node := range snap.Catalog.Spaces {
		if node.Archived {
			continue
		}
		out = append(out, spacePath)
	}
	sort.Strings(out)
	return out, nil
}

// EvaluateAndSpawnForEvent evaluates all same-space process definitions with
// [[spawn:...]] rules after an event entity is published and runs the 4-step
// spawn saga for every eligible SpawnDecision.
func (s *SpawnSagaCoordinator) EvaluateAndSpawnForEvent(
	ctx context.Context,
	acting protocol.CallerPrincipal,
	eventEntityID string,
) ([]SpawnSagaResult, error) {
	if s == nil || s.client == nil || s.store == nil {
		return nil, nil
	}
	snap, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &wikiSystemPrincipal})
	if err != nil {
		return nil, err
	}
	eventMeta, ok := wikiLiveMeta(snap.Catalog, eventEntityID)
	if !ok || wikiObjectKind(eventMeta) != domain.ObjectKindEvent {
		return nil, nil
	}
	ownerSpace := eventMeta.OwnerSpacePath
	state, err := s.client.rawState(ctx, ownerSpace)
	if err != nil || state == nil {
		return nil, err
	}
	eventInfo, hasEvent := buildProcessEventFromLedger(eventEntityID, state.Ledger)
	if !hasEvent {
		return nil, nil
	}
	facts := buildSpawnEvalSnapshot(state.Ledger)
	defIDs := sameSpaceProcessDefinitionIDs(snap.Catalog, ownerSpace)
	if len(defIDs) == 0 {
		return nil, nil
	}

	results := make([]SpawnSagaResult, 0)
	var firstErr error
	for _, defID := range defIDs {
		defResults, defErr := s.evaluateProcessDefForEvent(ctx, acting, ownerSpace, defID, eventInfo, facts)
		results = append(results, defResults...)
		if defErr != nil && firstErr == nil {
			firstErr = defErr
		}
	}
	return results, firstErr
}

func (s *SpawnSagaCoordinator) evaluateProcessDefForEvent(
	ctx context.Context,
	acting protocol.CallerPrincipal,
	ownerSpace, defID string,
	eventInfo spawnEventInfo,
	facts domain.EvalSnapshot,
) ([]SpawnSagaResult, error) {
	defDoc, manifest, ok := s.loadProcessDefForSpawn(ctx, defID)
	if !ok {
		return nil, nil
	}
	parsed, _ := collab.ParseWikiMarkdown(defDoc.ContentMarkdown, nil)
	rules := extractSpawnRuleSpecs(parsed, defID, ownerSpace)
	if len(rules) == 0 {
		return nil, nil
	}
	transitions, defaultInit := extractProcessTransitionsFromMarkdown(defDoc.ContentMarkdown)

	results := make([]SpawnSagaResult, 0)
	var firstErr error
	for _, rule := range rules {
		if rule.EventTypeID != eventInfo.event.Kind {
			continue
		}
		lookup := s.lookupActiveCandidates(ctx, ownerSpace, defID, rule, eventInfo.roles)
		evalRes, evalErr := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:               rule,
			Manifest:           manifest,
			Event:              eventInfo.event,
			EventFactPredicate: eventInfo.predicate,
			EventFactArgs:      eventInfo.args,
			Facts:              facts,
			Coverage:           domain.InputCoverage{Complete: true},
			Lookup:             lookup,
			DefaultInitStateID: defaultInit,
			Transitions:        transitions,
			PerspectiveID:      processReplayPerspective,
		})
		if evalErr != nil {
			if firstErr == nil {
				firstErr = evalErr
			}
			continue
		}
		if evalRes.Outcome != domain.SpawnOutcomeSpawn || evalRes.Decision == nil {
			continue
		}
		ftCtx := &spawnFirstTransitionContext{
			TriggerEventKind: eventInfo.event.Kind,
			InitStateID:      defaultInit,
			Dimension:        "state",
			Facts:            facts,
			Coverage:         domain.InputCoverage{Complete: true},
			Transitions:      transitions,
			PerspectiveID:    processReplayPerspective,
		}
		sagaRes, sagaErr := s.ExecuteSpawnDecision(ctx, acting, *evalRes.Decision, manifest, ftCtx)
		if sagaErr != nil {
			if firstErr == nil {
				firstErr = sagaErr
			}
			continue
		}
		results = append(results, sagaRes)
	}
	return results, firstErr
}

func (s *SpawnSagaCoordinator) loadProcessDefForSpawn(
	ctx context.Context,
	defID string,
) (collab.WikiDocument, domain.SemanticManifest, bool) {
	defDoc, err := s.store.GetWikiDocument(ctx, defID, 0)
	if err != nil {
		return collab.WikiDocument{}, domain.SemanticManifest{}, false
	}
	manifestResp, err := s.client.GetManifest(ctx, catalog.GetManifestReq{ProcessDefID: defID})
	if err != nil || manifestResp == nil {
		return collab.WikiDocument{}, domain.SemanticManifest{}, false
	}
	return defDoc, manifestResp.Manifest, true
}

func (s *SpawnSagaCoordinator) lookupActiveCandidates(
	ctx context.Context,
	ownerSpace, defID string,
	rule domain.SpawnRuleSpec,
	eventRoles map[string][]string,
) domain.ActiveInstanceLookup {
	bindings := make(map[string]string, len(rule.KeyRoles))
	for _, roleName := range rule.KeyRoles {
		if vals := eventRoles[roleName]; len(vals) == 1 {
			bindings[roleName] = vals[0]
		}
	}
	bizKey, err := domain.ComputeNormalizedBusinessKey(rule.KeyRoles, bindings)
	if err != nil {
		// Let EvaluateSpawn report BLOCKED_ROLE_DISAMBIGUATION deterministically.
		return domain.ActiveInstanceLookup{
			Complete:            true,
			QueriedOwnerSpace:   ownerSpace,
			QueriedProcessDefID: defID,
		}
	}
	spawnKey, err := domain.ComputeNormalizedSpawnKey(ownerSpace, defID, rule.KeyRoles, bindings)
	if err != nil {
		return domain.ActiveInstanceLookup{
			Complete:            false,
			Reason:              "INVALID_SPAWN_KEY",
			QueriedOwnerSpace:   ownerSpace,
			QueriedProcessDefID: defID,
			QueriedBusinessKey:  bizKey,
		}
	}
	activeResp, err := s.client.ListActiveProcessSpawns(ctx, ownerSpace, space.ListProcessSpawnsReq{
		StableSpaceID:         ownerSpace,
		ProcessDefID:          defID,
		NormalizedBusinessKey: bizKey,
	})
	if err != nil {
		return domain.ActiveInstanceLookup{
			Complete:            false,
			Reason:              "ACTIVE_LOOKUP_FAILED",
			QueriedOwnerSpace:   ownerSpace,
			QueriedProcessDefID: defID,
			QueriedBusinessKey:  bizKey,
			QueriedSpawnKey:     spawnKey,
		}
	}
	matches := make([]domain.ActiveProcessCandidate, 0, len(activeResp.Spawns))
	for _, sp := range activeResp.Spawns {
		matches = append(matches, domain.ActiveProcessCandidate{
			InstanceID:    sp.ReservedInstanceID,
			ProcessDefID:  sp.ProcessDefID,
			OwnerSpace:    sp.StableSpaceID,
			NormalizedKey: sp.NormalizedBusinessKey,
		})
	}
	return domain.ActiveInstanceLookup{
		Complete:            true,
		QueriedOwnerSpace:   ownerSpace,
		QueriedProcessDefID: defID,
		QueriedBusinessKey:  bizKey,
		QueriedSpawnKey:     spawnKey,
		Matches:             matches,
	}
}

// --- PENDING_ACTIVATION External Invisibility HTTP Wrappers ---

// wrapGetCatalog strips PENDING_ACTIVATION process instances from GET /api/v1/catalog
// responses so unactivated half-built instances are never externally visible.
func (s *SpawnSagaCoordinator) wrapGetCatalog(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s == nil || s.client == nil {
			next(w, r)
			return
		}
		rec := httptest.NewRecorder()
		next(rec, r)
		if rec.Code != http.StatusOK {
			copyRecorderResponse(w, rec)
			return
		}
		var payload getCatalogResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			copyRecorderResponse(w, rec)
			return
		}
		pending := s.pendingInstancesForCatalog(r.Context(), payload.Catalog)
		if len(pending) == 0 {
			copyRecorderResponse(w, rec)
			return
		}
		stripPendingFromCatalog(&payload.Catalog, pending)
		WriteJSON(w, http.StatusOK, payload)
	}
}

// wrapPreview blocks direct preview of a PENDING_ACTIVATION process instance
// (returning 404 ENTITY_NOT_FOUND) and strips any PENDING_ACTIVATION neighbors
// from graph previews of other entities.
func (s *SpawnSagaCoordinator) wrapPreview(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s == nil || s.client == nil {
			next(w, r)
			return
		}
		bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodyBytes+1))
		if err != nil {
			next(w, r)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(bodyBytes))

		var previewReq struct {
			EntityID string `json:"entity_id"`
		}
		if json.Unmarshal(bodyBytes, &previewReq) == nil && strings.TrimSpace(previewReq.EntityID) != "" {
			pending, statusErr := s.checkEntityPendingActivation(r.Context(), previewReq.EntityID)
			if statusErr != nil {
				WriteError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "activation status unavailable")
				return
			}
			if pending {
				writeEntityNotFound(w)
				return
			}
		}

		rec := httptest.NewRecorder()
		next(rec, r)
		if rec.Code != http.StatusOK {
			copyRecorderResponse(w, rec)
			return
		}
		var resp domain.GraphPreviewResp
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			copyRecorderResponse(w, rec)
			return
		}
		pending := s.pendingInstancesForPreview(r.Context(), resp)
		if len(pending) == 0 {
			copyRecorderResponse(w, rec)
			return
		}
		stripPendingFromPreview(&resp, pending)
		WriteJSON(w, http.StatusOK, resp)
	}
}

// wrapEntityVisibility gates entity-addressed routes (Wiki, process replay,
// process diff-upgrade) on authoritative activation visibility, returning 404
// while PENDING_ACTIVATION and 503 if activation status cannot be verified.
func (s *SpawnSagaCoordinator) wrapEntityVisibility(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s != nil && s.client != nil {
			entityID := chi.URLParam(r, "entityID")
			if entityID != "" {
				pending, statusErr := s.checkWikiBackedEntityPending(r.Context(), entityID)
				if statusErr != nil {
					WriteError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "activation status unavailable")
					return
				}
				if pending {
					WriteError(w, http.StatusNotFound, "NOT_FOUND", "entity not found")
					return
				}
			}
		}
		next(w, r)
	}
}

// checkWikiBackedEntityPending checks activation status for routes that require
// a Wiki document (GET /wiki, /processes/replay, /processes/diff-upgrade).
// Non-spawned entities (no spawn_operation_id provenance in their Wiki doc)
// bypass actor RPCs entirely so bounded-read replay accounting stays exact.
func (s *SpawnSagaCoordinator) checkWikiBackedEntityPending(ctx context.Context, entityID string) (bool, error) {
	if s.store == nil {
		return s.checkEntityPendingActivation(ctx, entityID)
	}
	doc, err := s.store.GetWikiDocument(ctx, entityID, 0)
	if err != nil {
		if errors.Is(err, collab.ErrNotFound) {
			return false, nil
		}
		return s.checkEntityPendingActivation(ctx, entityID)
	}
	prov := extractSpawnProvenance(doc.ContentMarkdown)
	opID := prov["spawn_operation_id"]
	if opID == "" && prov["spawned_by_event_id"] == "" {
		return false, nil
	}
	var ownerSpace string
	if opID != "" {
		if marker, mErr := s.store.GetWikiSagaOperation(ctx, opID); mErr == nil && marker.OwnerSpacePath != "" {
			ownerSpace = marker.OwnerSpacePath
		}
	}
	if ownerSpace == "" {
		var ok bool
		ownerSpace, ok = s.lookupProcessInstanceOwner(ctx, entityID)
		if !ok {
			return false, nil
		}
	}
	return s.isPendingInSpace(ctx, ownerSpace, entityID)
}

func (s *SpawnSagaCoordinator) isPendingInSpace(ctx context.Context, ownerSpace, entityID string) (bool, error) {
	resp, err := s.client.ListPendingProcessSpawns(ctx, ownerSpace, space.ListProcessSpawnsReq{
		StableSpaceID: ownerSpace,
	})
	if err != nil {
		if isSpawnMethodUnsupportedErr(err) {
			return false, nil
		}
		return true, err
	}
	if resp == nil {
		return false, nil
	}
	for _, sp := range resp.Spawns {
		if sp.ReservedInstanceID == entityID && sp.Status == space.SpawnStatusPendingActivation {
			return true, nil
		}
	}
	return false, nil
}

func isSpawnMethodUnsupportedErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "unknown method") || strings.Contains(msg, "unknown SpaceActor method")
}

func (s *SpawnSagaCoordinator) lookupProcessInstanceOwner(ctx context.Context, entityID string) (string, bool) {
	snap, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{
		Caller:    &wikiSystemPrincipal,
		Scoped:    true,
		EntityIDs: []string{entityID},
	})
	if err != nil || snap == nil {
		return "", false
	}
	meta, ok := snap.Catalog.EntityRegistry[entityID]
	if !ok || meta.EffectiveObjectKind() != domain.ObjectKindProcessInstance || meta.OwnerSpacePath == "" {
		return "", false
	}
	return meta.OwnerSpacePath, true
}

func (s *SpawnSagaCoordinator) checkEntityPendingActivation(ctx context.Context, entityID string) (bool, error) {
	ownerSpace, ok := s.lookupProcessInstanceOwner(ctx, entityID)
	if !ok {
		return false, nil
	}
	return s.isPendingInSpace(ctx, ownerSpace, entityID)
}

func (s *SpawnSagaCoordinator) pendingInstancesForCatalog(
	ctx context.Context,
	cat domain.CatalogState,
) map[string]bool {
	instancesBySpace := make(map[string][]string)
	for id, meta := range cat.EntityRegistry {
		if meta.EffectiveObjectKind() == domain.ObjectKindProcessInstance && meta.OwnerSpacePath != "" {
			instancesBySpace[meta.OwnerSpacePath] = append(instancesBySpace[meta.OwnerSpacePath], id)
		}
	}
	if len(instancesBySpace) == 0 {
		return nil
	}
	pending := make(map[string]bool)
	for spacePath, candidateIDs := range instancesBySpace {
		resp, err := s.client.ListPendingProcessSpawns(ctx, spacePath, space.ListProcessSpawnsReq{
			StableSpaceID: spacePath,
		})
		if err != nil {
			if isSpawnMethodUnsupportedErr(err) {
				continue
			}
			// Fail closed: withhold all process_instance candidates whose activation
			// status could not be authoritatively verified.
			for _, id := range candidateIDs {
				pending[id] = true
			}
			continue
		}
		if resp == nil {
			continue
		}
		for _, sp := range resp.Spawns {
			if sp.Status == space.SpawnStatusPendingActivation {
				pending[sp.ReservedInstanceID] = true
			}
		}
	}
	return pending
}

func (s *SpawnSagaCoordinator) pendingInstancesForPreview(
	ctx context.Context,
	resp domain.GraphPreviewResp,
) map[string]bool {
	if len(resp.Nodes) == 0 {
		return nil
	}
	nodeIDs := make([]string, 0, len(resp.Nodes))
	for _, node := range resp.Nodes {
		nodeIDs = append(nodeIDs, node.EntityID)
	}
	snap, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{
		Caller:    &wikiSystemPrincipal,
		Scoped:    true,
		EntityIDs: nodeIDs,
	})
	if err != nil || snap == nil {
		return nil
	}
	instancesBySpace := make(map[string][]string)
	for _, node := range resp.Nodes {
		if meta, ok := snap.Catalog.EntityRegistry[node.EntityID]; ok &&
			meta.EffectiveObjectKind() == domain.ObjectKindProcessInstance &&
			meta.OwnerSpacePath != "" {
			instancesBySpace[meta.OwnerSpacePath] = append(instancesBySpace[meta.OwnerSpacePath], node.EntityID)
		}
	}
	if len(instancesBySpace) == 0 {
		return nil
	}
	pending := make(map[string]bool)
	for spacePath, candidateIDs := range instancesBySpace {
		listResp, err := s.client.ListPendingProcessSpawns(ctx, spacePath, space.ListProcessSpawnsReq{
			StableSpaceID: spacePath,
		})
		if err != nil {
			if isSpawnMethodUnsupportedErr(err) {
				continue
			}
			for _, id := range candidateIDs {
				pending[id] = true
			}
			continue
		}
		if listResp == nil {
			continue
		}
		for _, sp := range listResp.Spawns {
			if sp.Status == space.SpawnStatusPendingActivation {
				pending[sp.ReservedInstanceID] = true
			}
		}
	}
	return pending
}

func stripPendingFromCatalog(cat *domain.CatalogState, pending map[string]bool) {
	for id := range pending {
		delete(cat.EntityRegistry, id)
		delete(cat.EntityFootprints, id)
		delete(cat.EntityFactIndex, id)
	}
	for linkID, link := range cat.PeerLinks {
		if pending[link.SourceEntityID] || pending[link.TargetEntityID] {
			delete(cat.PeerLinks, linkID)
		}
	}
}

func stripPendingFromPreview(resp *domain.GraphPreviewResp, pending map[string]bool) {
	resp.Nodes = filterPendingNodes(resp.Nodes, pending)
	resp.Edges = filterPendingEdges(resp.Edges, pending)
	resp.StandaloneClaims = filterPendingClaims(resp.StandaloneClaims, pending)
	resp.Observations = filterPendingObservations(resp.Observations, pending)
}

func filterPendingNodes(nodes []domain.GraphNode, pending map[string]bool) []domain.GraphNode {
	if len(nodes) == 0 {
		return nodes
	}
	filtered := make([]domain.GraphNode, 0, len(nodes))
	for _, n := range nodes {
		if !pending[n.EntityID] {
			filtered = append(filtered, n)
		}
	}
	return filtered
}

func filterPendingEdges(edges []domain.GraphEdge, pending map[string]bool) []domain.GraphEdge {
	if len(edges) == 0 {
		return edges
	}
	filtered := make([]domain.GraphEdge, 0, len(edges))
	for _, e := range edges {
		if !pending[e.FromEntity] && !pending[e.ToEntity] {
			filtered = append(filtered, e)
		}
	}
	return filtered
}

func filterPendingClaims(claims []domain.GraphClaimNode, pending map[string]bool) []domain.GraphClaimNode {
	if len(claims) == 0 {
		return claims
	}
	filtered := make([]domain.GraphClaimNode, 0, len(claims))
	for _, c := range claims {
		if claimReferencesPending(c, pending) {
			continue
		}
		filtered = append(filtered, c)
	}
	return filtered
}

func claimReferencesPending(c domain.GraphClaimNode, pending map[string]bool) bool {
	if pending[c.EntityID] {
		return true
	}
	for _, arg := range c.Args {
		if pending[arg] {
			return true
		}
	}
	return false
}

func filterPendingObservations(obs []domain.GraphObservationNode, pending map[string]bool) []domain.GraphObservationNode {
	if len(obs) == 0 {
		return obs
	}
	filtered := make([]domain.GraphObservationNode, 0, len(obs))
	for _, o := range obs {
		if !pending[o.EntityID] {
			filtered = append(filtered, o)
		}
	}
	return filtered
}

func copyRecorderResponse(w http.ResponseWriter, rec *httptest.ResponseRecorder) {
	for k, vals := range rec.Header() {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

// --- Pure helpers for spawn evaluation & conversion ---

type spawnEventInfo struct {
	event     domain.ProcessEvent
	roles     map[string][]string
	predicate string
	args      []string
}

func buildProcessEventFromLedger(eventEntityID string, ledger domain.SpaceLedger) (spawnEventInfo, bool) {
	var eventKind string
	var eventPred string
	var eventArgs []string
	roles := make(map[string][]string)
	claimIDs := make([]string, 0, len(ledger.Claims))
	for id := range ledger.Claims {
		claimIDs = append(claimIDs, id)
	}
	sort.Strings(claimIDs)
	for _, id := range claimIDs {
		claim := ledger.Claims[id]
		if claim.Polarity != domain.PolarityPositive || !domain.IsClaimActive(ledger, id, 0) {
			continue
		}
		if claim.Predicate == "instance_of" && len(claim.ArgMentionIDs) == 2 && claim.ArgMentionIDs[0] == eventEntityID {
			if eventKind == "" {
				eventKind = claim.ArgMentionIDs[1]
				eventPred = "instance_of"
				eventArgs = slices.Clone(claim.ArgMentionIDs)
			}
		}
		if claim.Predicate == domain.RolePredicate && len(claim.ArgMentionIDs) == domain.RoleArity && claim.ArgMentionIDs[0] == eventEntityID {
			roleName := claim.ArgMentionIDs[1]
			targetID := claim.ArgMentionIDs[2]
			if !slices.Contains(roles[roleName], targetID) {
				roles[roleName] = append(roles[roleName], targetID)
			}
		}
	}
	if eventKind == "" {
		return spawnEventInfo{}, false
	}
	for roleName := range roles {
		sort.Strings(roles[roleName])
	}
	return spawnEventInfo{
		event: domain.ProcessEvent{
			ID:   eventEntityID,
			Kind: eventKind,
		},
		roles:     roles,
		predicate: eventPred,
		args:      eventArgs,
	}, true
}

func buildSpawnEvalSnapshot(ledger domain.SpaceLedger) domain.EvalSnapshot {
	grouped := make(map[string][]domain.Claim)
	claimIDs := make([]string, 0, len(ledger.Claims))
	for id := range ledger.Claims {
		claimIDs = append(claimIDs, id)
	}
	sort.Strings(claimIDs)
	for _, id := range claimIDs {
		claim := ledger.Claims[id]
		if !domain.IsClaimActive(ledger, id, 0) {
			continue
		}
		key := claim.Predicate + "\x00" + strings.Join(claim.ArgMentionIDs, "\x1f")
		grouped[key] = append(grouped[key], claim)
	}
	keys := make([]string, 0, len(grouped))
	for key := range grouped {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	factMap := make(map[string]domain.GroundedFact, len(keys))
	ordered := make([]domain.GroundedFact, 0, len(keys))
	for _, key := range keys {
		claims := grouped[key]
		first := claims[0]
		var posObs, negObs []string
		hasPos, hasNeg := false, false
		for _, c := range claims {
			switch c.Polarity {
			case domain.PolarityPositive:
				hasPos = true
				if c.ObsID != "" && !slices.Contains(posObs, c.ObsID) {
					posObs = append(posObs, c.ObsID)
				}
			case domain.PolarityNegative:
				hasNeg = true
				if c.ObsID != "" && !slices.Contains(negObs, c.ObsID) {
					negObs = append(negObs, c.ObsID)
				}
			}
		}
		sort.Strings(posObs)
		sort.Strings(negObs)
		status := domain.StatusUnknown
		switch {
		case hasPos && hasNeg:
			status = domain.StatusContested
		case hasPos:
			status = domain.StatusSupported
		case hasNeg:
			status = domain.StatusRefuted
		}
		factKey := domain.CanonicalFactKey(first.Predicate, first.ArgMentionIDs)
		fact := domain.GroundedFact{
			FactKey:              factKey,
			Predicate:            first.Predicate,
			Args:                 slices.Clone(first.ArgMentionIDs),
			Status:               status,
			SupportingRootObsIDs: posObs,
			RefutingRootObsIDs:   negObs,
		}
		factMap[factKey] = fact
		ordered = append(ordered, fact)
	}
	return domain.EvalSnapshot{Facts: factMap, OrderedFacts: ordered}
}

func sameSpaceProcessDefinitionIDs(cat domain.CatalogState, ownerSpace string) []string {
	ids := make([]string, 0)
	for id, meta := range cat.EntityRegistry {
		if meta.Archived || meta.OwnerSpacePath != ownerSpace {
			continue
		}
		if wikiObjectKind(meta) == domain.ObjectKindProcessDefinition {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func extractSpawnRuleSpecs(
	parsed []collab.ParsedPrimitive,
	processDefID, ownerSpace string,
) []domain.SpawnRuleSpec {
	rules := make([]domain.SpawnRuleSpec, 0)
	for _, p := range parsed {
		if p.Kind != collab.PrimitiveSpawn {
			continue
		}
		fields, ok := p.SpawnFields()
		if !ok {
			continue
		}
		rules = append(rules, fields.ToSpec(processDefID, ownerSpace, ownerSpace))
	}
	return rules
}

func extractProcessTransitionsFromMarkdown(markdown string) ([]domain.ProcessTransitionSpec, string) {
	ir := collab.AnalyzeWikiMarkdown(markdown, collab.PokaYokeOptions{}).StateMachine
	var defaultInit string
	for _, node := range ir.Nodes {
		if node.Initial && !node.Ghost && defaultInit == "" {
			defaultInit = node.ID
		}
	}
	transitions := make([]domain.ProcessTransitionSpec, 0, len(ir.Edges))
	for _, edge := range ir.Edges {
		if strings.TrimSpace(edge.ID) == "" {
			continue
		}
		var matchClause string
		if len(edge.MatchRoles) > 0 {
			matchClause = "#match:" + strings.Join(edge.MatchRoles, ",")
		}
		transitions = append(transitions, domain.ProcessTransitionSpec{
			ID:          edge.ID,
			Dimension:   "state",
			FromState:   edge.From,
			ToState:     edge.To,
			EventKind:   edge.EventTypeID,
			MatchClause: matchClause,
			GuardRuleID: edge.Guard,
		})
	}
	return transitions, defaultInit
}

func spawnResultFromReservation(res space.SpawnReservation) SpawnSagaResult {
	return SpawnSagaResult{
		OperationID:       res.OperationID,
		InstanceID:        res.ReservedInstanceID,
		SpacePath:         res.StableSpaceID,
		ProcessDefID:      res.ProcessDefID,
		ProcessDefVersion: res.ProcessDefVersion,
		SpawnRuleID:       res.SpawnRuleID,
		TriggerEventID:    res.TriggerEventID,
		Status:            res.Status,
	}
}

func spawnDecisionFromReservation(res space.SpawnReservation) domain.SpawnDecision {
	return domain.SpawnDecision{
		RuleID:                res.SpawnRuleID,
		ProcessDefID:          res.ProcessDefID,
		ProcessDefVersion:     res.ProcessDefVersion,
		ManifestDigest:        res.ManifestDigest,
		Origin:                domain.ProcessInstanceOrigin{DefinitionOriginSpace: res.StableSpaceID, InstanceOwnerSpace: res.StableSpaceID},
		TriggerEventID:        res.TriggerEventID,
		NormalizedBusinessKey: res.NormalizedBusinessKey,
		InitStateID:           res.InitStateID,
		RoleBindings:          cloneSpawnRoleBindings(res.RoleBindings),
		SupportingRootObsIDs:  slices.Clone(res.SupportingRootObsIDs),
	}
}

func cloneSpawnRoleBindings(in []domain.SpawnRoleBinding) []domain.SpawnRoleBinding {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.SpawnRoleBinding, len(in))
	for i, rb := range in {
		rb.SupportingRootObsIDs = slices.Clone(rb.SupportingRootObsIDs)
		out[i] = rb
	}
	return out
}
