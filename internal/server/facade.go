package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/persistcodec"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
)

const (
	catalogActorType = "SpaceCatalogActor"
	catalogActorID   = "global"
	journalActorType = "EventJournalActor"
	journalActorID   = "global"
	spaceActorType   = "SpaceActor"
)

const (
	observationCatchUpInterval   = 50 * time.Millisecond
	observationCatchUpMaxBackoff = time.Second
	observationCatchUpTimeout    = 10 * time.Second
)

// ActorClient is the typed control-plane facade over relay.ActorInvoker.
type ActorClient struct {
	invoker      relay.ActorInvoker
	observations *observationProjection

	catchUpCancel context.CancelFunc
	catchUpWG     sync.WaitGroup
	closeOnce     sync.Once
}

// NewActorClient constructs a typed actor client over the unified invoker.
func NewActorClient(invoker relay.ActorInvoker) (*ActorClient, error) {
	if invoker == nil {
		return nil, errors.New("server: nil actor invoker")
	}
	return &ActorClient{invoker: invoker, observations: observationProjectionForInvoker(invoker)}, nil
}

// newActorClientWithOptions constructs the server's actor client with the
// projection scoped to the configured durable backend identity. Durable
// projections are reconciled against authoritative actor epochs at construction
// time, never inside a graph preview request.
func newActorClientWithOptions(
	invoker relay.ActorInvoker,
	stateDir string,
	bootstrapAdmin string,
	backendID string,
	generation uint64,
	ephemeral bool,
) (*ActorClient, error) {
	if invoker == nil {
		return nil, errors.New("server: nil actor invoker")
	}
	projection := observationProjectionForBackend(invoker, stateDir, backendID, generation, ephemeral)
	client := &ActorClient{invoker: invoker, observations: projection}
	if projection.durable() {
		adminID := strings.TrimSpace(bootstrapAdmin)
		if adminID == "" {
			adminID = "user:admin"
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if projection.ephemeralInvoker {
			client.reconcileObservationProjection(ctx, adminID)
		} else {
			// A durable backend cannot prove its identity at equal epochs (for
			// example PostgreSQL reuses the same DSN and generation), so
			// invalidate and rebuild authoritatively before serving previews.
			client.rebuildObservationProjection(ctx, adminID)
		}
		cancel()
		client.startObservationCatchUp(adminID)
	}
	return client, nil
}

// Close stops the background observation catch-up loop.
func (c *ActorClient) Close() {
	if c == nil {
		return
	}
	c.closeOnce.Do(func() {
		if c.catchUpCancel != nil {
			c.catchUpCancel()
		}
		c.catchUpWG.Wait()
	})
}

// rebuildObservationProjection authoritatively reloads every space from the
// actor backend at construction, before any preview can be served. The caller
// supplied backend identity cannot be verified for every durable store (for
// example PostgreSQL reuses the same DSN and state directory at equal
// epochs), so the persisted projection is invalidated and rebuilt outside the
// preview request path instead of being trusted.
func (c *ActorClient) rebuildObservationProjection(ctx context.Context, adminID string) {
	if c == nil || c.observations == nil || !c.observations.durable() {
		return
	}
	c.observations.resetForRebuild()
	admin := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: adminID}
	snap, err := c.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &admin})
	if err != nil {
		return
	}
	present := make(map[string]bool, len(snap.Catalog.Spaces))
	for spacePath := range snap.Catalog.Spaces {
		present[spacePath] = true
	}
	if c.observations.retainSpaces(present) {
		c.observations.persist()
	}
	for spacePath := range snap.Catalog.Spaces {
		raw, _, err := c.QuerySpaceRawMeasured(ctx, spacePath, space.QuerySpaceReq{
			SpacePath: spacePath,
			Kind:      space.QueryRawState,
		})
		if err != nil {
			continue
		}
		var resp space.QuerySpaceResp
		if err := json.Unmarshal(raw, &resp); err != nil || resp.State == nil {
			continue
		}
		c.observations.replaceState(spacePath, resp.State)
	}
}

// startObservationCatchUp keeps a durable replica's compact projection in
// sync with authoritative actor state outside any preview request, so media
// committed through another server or with a lost RPC reply is visible without
// a full-ledger read in preview.
func (c *ActorClient) startObservationCatchUp(adminID string) {
	if c == nil || c.observations == nil || !c.observations.durable() {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.catchUpCancel = cancel
	c.catchUpWG.Add(1)
	go func() {
		defer c.catchUpWG.Done()
		interval := observationCatchUpInterval
		timer := time.NewTimer(interval)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			iterCtx, iterCancel := context.WithTimeout(ctx, observationCatchUpTimeout)
			ok := c.reconcileObservationProjection(iterCtx, adminID)
			iterCancel()
			if ok {
				interval = observationCatchUpInterval
			} else {
				interval *= 2
				if interval > observationCatchUpMaxBackoff {
					interval = observationCatchUpMaxBackoff
				}
			}
			timer.Reset(interval)
		}
	}()
}

func (c *ActorClient) reconcileObservationProjection(ctx context.Context, adminID string) bool {
	if c == nil || c.observations == nil || !c.observations.durable() {
		return false
	}
	admin := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: adminID}
	snap, err := c.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &admin})
	if err != nil {
		return false
	}
	present := make(map[string]bool, len(snap.Catalog.Spaces))
	for spacePath := range snap.Catalog.Spaces {
		present[spacePath] = true
	}
	if c.observations.retainSpaces(present) {
		c.observations.persist()
	}
	for spacePath := range snap.Catalog.Spaces {
		epochResp, _, err := c.QuerySpaceMeasured(ctx, spacePath, space.QuerySpaceReq{
			SpacePath: spacePath,
			Kind:      space.QueryEpoch,
		})
		if err != nil {
			continue
		}
		if c.observations.spaceEpochMatches(spacePath, epochResp.Epoch) {
			continue
		}
		_, _, err = c.QuerySpaceMeasured(ctx, spacePath, space.QuerySpaceReq{
			SpacePath: spacePath,
			Kind:      space.QueryRawState,
		})
		if err != nil {
			continue
		}
	}
	return true
}

// ApplyCatalogCommand dispatches a catalog governance command.
func (c *ActorClient) ApplyCatalogCommand(
	ctx context.Context,
	req catalog.CatalogCommandReq,
) (*catalog.CatalogCommandResp, error) {
	var resp catalog.CatalogCommandResp
	if err := c.invoke(ctx, "ApplyCatalogCommand", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetCatalogSnapshot fetches the rendered catalog snapshot for the caller.
func (c *ActorClient) GetCatalogSnapshot(
	ctx context.Context,
	req catalog.GetCatalogReq,
) (*catalog.GetCatalogResp, error) {
	var resp catalog.GetCatalogResp
	if err := c.invoke(ctx, "GetCatalogSnapshot", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetCatalogSnapshotPreservingArchived fetches a catalog snapshot without the
// shared decoded-catalog clone cache, which predates SpaceNode archival fields
// and would otherwise drop Archived on repeated compact replies.
func (c *ActorClient) GetCatalogSnapshotPreservingArchived(
	ctx context.Context,
	req catalog.GetCatalogReq,
) (*catalog.GetCatalogResp, error) {
	raw, _, err := c.GetCatalogSnapshotRawMeasured(ctx, req)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Encoding   string          `json:"encoding"`
		CatalogBin []byte          `json:"catalog_bin"`
		Catalog    json.RawMessage `json:"catalog"`
		Generation uint64          `json:"generation"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("server: decode catalog raw envelope: %w", err)
	}
	if envelope.CatalogBin == nil {
		var resp catalog.GetCatalogResp
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("server: decode catalog snapshot: %w", err)
		}
		return &resp, nil
	}
	payload := envelope.CatalogBin
	switch envelope.Encoding {
	case "", "bin-v1":
	case "bin-v1-flate":
		payload, err = persistcodec.Decompress(payload)
		if err != nil {
			return nil, fmt.Errorf("server: decompress catalog snapshot: %w", err)
		}
	default:
		return nil, fmt.Errorf("server: unsupported catalog snapshot encoding %q", envelope.Encoding)
	}
	state, err := domain.DecodeCatalogStatePersist(payload)
	if err != nil {
		return nil, fmt.Errorf("server: decode catalog persist payload: %w", err)
	}
	return &catalog.GetCatalogResp{Catalog: state, Generation: envelope.Generation}, nil
}

// GetCatalogSnapshotRawMeasured returns the raw catalog actor reply alongside
// transport metrics captured before local response decoding.
func (c *ActorClient) GetCatalogSnapshotRawMeasured(
	ctx context.Context,
	req catalog.GetCatalogReq,
) ([]byte, SpaceQueryAccounting, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, SpaceQueryAccounting{}, fmt.Errorf("server: marshal GetCatalogSnapshot request: %w", err)
	}
	start := time.Now()
	raw, err := c.invoker.InvokeActor(ctx, catalogActorType, catalogActorID, "GetCatalogSnapshot", payload)
	acct := SpaceQueryAccounting{Wait: time.Since(start), WireBytes: len(payload) + len(raw)}
	if err != nil {
		return nil, acct, fmt.Errorf("server: invoke GetCatalogSnapshot: %w", err)
	}
	return raw, acct, nil
}

// PollEvents polls the EventJournalActor with a fresh catalog snapshot.
func (c *ActorClient) PollEvents(
	ctx context.Context,
	req journal.PollEventsReq,
) (*journal.PollEventsResp, error) {
	var resp journal.PollEventsResp
	if err := c.invokeActor(ctx, journalActorType, journalActorID, "PollEvents", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ApplySpaceMutation dispatches a write mutation to a SpaceActor.
func (c *ActorClient) ApplySpaceMutation(
	ctx context.Context,
	spacePath string,
	req space.ApplyMutationReq,
) (*space.ApplyMutationResp, error) {
	var resp space.ApplyMutationResp
	if err := c.invokeActor(ctx, spaceActorType, spacePath, "ApplyMutation", req, &resp); err != nil {
		return nil, err
	}
	if resp.Accepted && resp.Result.Outcome == domain.OutcomeCommitted && c.observations != nil {
		c.observations.recordCommittedMutation(spacePath, req.Mutation, resp.Result.Revision)
	}
	return &resp, nil
}

// AppendObservations dispatches a dedicated observation append with a
// persisted idempotency receipt to the owning SpaceActor.
func (c *ActorClient) AppendObservations(
	ctx context.Context,
	spacePath string,
	req space.AppendObservationsReq,
) (*space.ApplyMutationResp, error) {
	var resp space.ApplyMutationResp
	if err := c.invokeActor(ctx, spaceActorType, spacePath, "AppendObservations", req, &resp); err != nil {
		return nil, err
	}
	if resp.Accepted && resp.Result.Outcome == domain.OutcomeCommitted && c.observations != nil {
		c.observations.recordCommittedMutation(spacePath, req.Mutation, resp.Result.Revision)
	}
	return &resp, nil
}

// GetObservation performs a lightweight direct lookup of one persisted
// observation from its owning SpaceActor.
func (c *ActorClient) GetObservation(
	ctx context.Context,
	spacePath, observationID string,
) (*space.GetObservationResp, error) {
	var resp space.GetObservationResp
	if err := c.invokeActor(ctx, spaceActorType, spacePath, "GetObservation", space.GetObservationReq{
		ObservationID: observationID,
	}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ReviewPending dispatches a human review decision to a SpaceActor.
func (c *ActorClient) ReviewPending(
	ctx context.Context,
	spacePath string,
	req space.ReviewPendingReq,
) (*space.ReviewPendingResp, error) {
	var resp space.ReviewPendingResp
	if err := c.invokeActor(ctx, spaceActorType, spacePath, "ReviewPending", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// RollbackBotBatch rolls back an agent batch on a SpaceActor.
func (c *ActorClient) RollbackBotBatch(
	ctx context.Context,
	spacePath string,
	req space.RollbackBotReq,
) (*space.RollbackBotResp, error) {
	var resp space.RollbackBotResp
	if err := c.invokeActor(ctx, spaceActorType, spacePath, "RollbackBotBatch", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// SpaceQueryAccounting captures actual wire bytes and actor wait for one RPC.
type SpaceQueryAccounting struct {
	WireBytes int
	Wait      time.Duration
}

// QuerySpace executes a read-only query against a SpaceActor.
func (c *ActorClient) QuerySpace(
	ctx context.Context,
	spacePath string,
	req space.QuerySpaceReq,
) (*space.QuerySpaceResp, error) {
	resp, _, err := c.QuerySpaceMeasured(ctx, spacePath, req)
	return resp, err
}

func (c *ActorClient) invokeQuerySpaceRaw(
	ctx context.Context,
	spacePath string,
	req space.QuerySpaceReq,
) ([]byte, SpaceQueryAccounting, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, SpaceQueryAccounting{}, fmt.Errorf("server: marshal QuerySpace request: %w", err)
	}
	start := time.Now()
	raw, err := c.invoker.InvokeActor(ctx, spaceActorType, spacePath, "QuerySpace", payload)
	acct := SpaceQueryAccounting{Wait: time.Since(start), WireBytes: len(payload) + len(raw)}
	if err != nil {
		return nil, acct, fmt.Errorf("server: invoke QuerySpace: %w", err)
	}
	return raw, acct, nil
}

// QuerySpaceRawMeasured returns the raw reply alongside the transport
// metrics captured immediately when the actor invoker returned, before local
// JSON decoding or epoch hashing.
func (c *ActorClient) QuerySpaceRawMeasured(
	ctx context.Context,
	spacePath string,
	req space.QuerySpaceReq,
) ([]byte, SpaceQueryAccounting, error) {
	return c.invokeQuerySpaceRaw(ctx, spacePath, req)
}

// QuerySpaceMeasured executes a SpaceActor query and reports actual wire bytes
// and actor wait time at the control-plane facade.
func (c *ActorClient) QuerySpaceMeasured(
	ctx context.Context,
	spacePath string,
	req space.QuerySpaceReq,
) (*space.QuerySpaceResp, SpaceQueryAccounting, error) {
	raw, acct, err := c.invokeQuerySpaceRaw(ctx, spacePath, req)
	if err != nil {
		return nil, acct, err
	}
	var resp space.QuerySpaceResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, acct, fmt.Errorf("server: decode QuerySpace response: %w", err)
	}
	if c.observations != nil && resp.State != nil {
		c.observations.recordState(spacePath, resp.State)
	}
	return &resp, acct, nil
}

// CollectImportedOntologies merges a space's local ontology and its explicit
// SpaceNode.Imports via domain.MergeImportedOntologies.
func (c *ActorClient) CollectImportedOntologies(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	spacePath string,
) ([]domain.OntologyLayer, error) {
	norm, err := domain.NormalizeSpacePath(spacePath)
	if err != nil {
		return nil, err
	}
	state, err := c.rawState(ctx, norm)
	if err != nil {
		return nil, err
	}
	var local domain.OntologyLayer
	if state != nil {
		local = state.Ontology
	}
	merged, err := c.mergeSpaceImports(ctx, cat, principal, norm, local, nil)
	if err != nil {
		return nil, err
	}
	return []domain.OntologyLayer{merged}, nil
}

func (c *ActorClient) mergeSpaceImports(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	norm string,
	local domain.OntologyLayer,
	importsOverride []domain.PackageImport,
) (domain.OntologyLayer, error) {
	node, ok := cat.Spaces[norm]
	imports := importsOverride
	if imports == nil && ok {
		imports = node.Imports
	}
	layers := make([]domain.ImportedOntology, 0, len(imports))
	for _, imp := range imports {
		target, normErr := domain.NormalizeSpacePath(imp.SpacePath)
		if normErr != nil {
			return domain.OntologyLayer{}, normErr
		}
		if !importReadable(cat, principal, target) {
			continue
		}
		st, stateErr := c.rawState(ctx, target)
		if stateErr != nil {
			return domain.OntologyLayer{}, fmt.Errorf(
				"server: read import %q: %w", target, stateErr,
			)
		}
		if st == nil {
			return domain.OntologyLayer{}, fmt.Errorf(
				"server: read import %q: missing actor state", target,
			)
		}
		layers = append(layers, domain.ImportedOntology{
			SpacePath: target,
			Import:    imp,
			Layer:     st.Ontology,
		})
	}
	return domain.MergeImportedOntologies(cat, principal, norm, local, layers)
}

func importReadable(cat domain.CatalogState, principal protocol.CallerPrincipal, target string) bool {
	perm, err := domain.EffectivePermissions(cat, principal, target)
	if err != nil {
		return false
	}
	return perm.Has(domain.PermRead)
}

func (c *ActorClient) rawState(ctx context.Context, spacePath string) (*domain.SpaceState, error) {
	resp, err := c.QuerySpace(ctx, spacePath, space.QuerySpaceReq{
		SpacePath: spacePath,
		Kind:      space.QueryRawState,
	})
	if err != nil {
		return nil, err
	}
	return resp.State, nil
}

func (c *ActorClient) invoke(ctx context.Context, method string, req, resp any) error {
	return c.invokeActor(ctx, catalogActorType, catalogActorID, method, req, resp)
}

func (c *ActorClient) invokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	req, resp any,
) error {
	payload, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("server: marshal %s request: %w", method, err)
	}
	raw, err := c.invoker.InvokeActor(ctx, actorType, actorID, method, payload)
	if err != nil {
		return fmt.Errorf("server: invoke %s: %w", method, err)
	}
	if err := json.Unmarshal(raw, resp); err != nil {
		return fmt.Errorf("server: decode %s response: %w", method, err)
	}
	return nil
}
