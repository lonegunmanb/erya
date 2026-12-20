package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/relay"
)

const (
	catalogActorType = "SpaceCatalogActor"
	catalogActorID   = "global"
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

// BeginCoordination acquires the catalog hoist coordination lease.
func (c *ActorClient) BeginCoordination(
	ctx context.Context,
	req catalog.BeginCoordReq,
) (*catalog.BeginCoordResp, error) {
	var resp catalog.BeginCoordResp
	if err := c.invoke(ctx, "BeginCoordination", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// FinishCoordination commits or aborts the active coordination lease.
func (c *ActorClient) FinishCoordination(
	ctx context.Context,
	req catalog.FinishCoordReq,
) (*catalog.FinishCoordResp, error) {
	var resp catalog.FinishCoordResp
	if err := c.invoke(ctx, "FinishCoordination", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ApplySpaceMutation routes a mutation directly to the target space host actor.
func (c *ActorClient) ApplySpaceMutation(
	ctx context.Context,
	req space.ApplyMutationReq,
) (*space.ApplyMutationResp, error) {
	actorID, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		return nil, err
	}
	var resp space.ApplyMutationResp
	if err := c.invokeActor(ctx, spaceActorType, actorID, "ApplyMutation", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ReviewPending dispatches a human review decision to a space actor.
func (c *ActorClient) ReviewPending(
	ctx context.Context,
	req space.ReviewPendingReq,
) (*space.ReviewPendingResp, error) {
	actorID, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		return nil, err
	}
	var resp space.ReviewPendingResp
	if err := c.invokeActor(ctx, spaceActorType, actorID, "ReviewPending", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// RollbackBotBatch dispatches a governance bot-batch rollback to a space actor.
func (c *ActorClient) RollbackBotBatch(
	ctx context.Context,
	req space.RollbackBotReq,
) (*space.RollbackBotResp, error) {
	actorID, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		return nil, err
	}
	var resp space.RollbackBotResp
	if err := c.invokeActor(ctx, spaceActorType, actorID, "RollbackBotBatch", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// QuerySpace dispatches a read query to a space actor.
func (c *ActorClient) QuerySpace(
	ctx context.Context,
	req space.QuerySpaceReq,
) (*space.QuerySpaceResp, error) {
	actorID, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		return nil, err
	}
	var resp space.QuerySpaceResp
	if err := c.invokeActor(ctx, spaceActorType, actorID, "QuerySpace", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// CollectAncestorOntologies fetches the effective ontology layers of every
// existing strict ancestor of spacePath in root-to-parent order.
func (c *ActorClient) CollectAncestorOntologies(
	ctx context.Context,
	cat domain.CatalogState,
	spacePath string,
) ([]domain.OntologyLayer, error) {
	norm, err := domain.NormalizeSpacePath(spacePath)
	if err != nil {
		return nil, err
	}
	chain, err := domain.AncestorChain(norm)
	if err != nil {
		return nil, err
	}
	layers := make([]domain.OntologyLayer, 0, len(chain))
	for _, ancestor := range chain[:len(chain)-1] {
		if _, exists := cat.Spaces[ancestor]; !exists {
			continue
		}
		resp, err := c.QuerySpace(ctx, space.QuerySpaceReq{
			SpacePath: ancestor,
			Kind:      space.QueryRawState,
		})
		if err != nil {
			return nil, err
		}
		if resp == nil || resp.State == nil {
			continue
		}
		layers = append(layers, resp.State.Ontology)
	}
	return layers, nil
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
