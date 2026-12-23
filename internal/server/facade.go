package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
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

// ActorClient is the typed control-plane facade over relay.ActorInvoker.
type ActorClient struct {
	invoker relay.ActorInvoker
}

// NewActorClient constructs a typed actor client over the unified invoker.
func NewActorClient(invoker relay.ActorInvoker) (*ActorClient, error) {
	if invoker == nil {
		return nil, errors.New("server: nil actor invoker")
	}
	return &ActorClient{invoker: invoker}, nil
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
