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

// BeginCoordination acquires the catalog coordination lock for a hoist operation.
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

// FinishCoordination commits or aborts the catalog coordination lock.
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

// ApplySpaceMutation dispatches an evidence mutation to the host SpaceActor.
func (c *ActorClient) ApplySpaceMutation(
	ctx context.Context,
	req space.ApplyMutationReq,
) (*space.ApplyMutationResp, error) {
	var resp space.ApplyMutationResp
	if err := c.invokeSpace(ctx, req.SpacePath, "ApplyMutation", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ReviewPending reviews a queued pending revision on the space actor.
func (c *ActorClient) ReviewPending(
	ctx context.Context,
	req space.ReviewPendingReq,
) (*space.ReviewPendingResp, error) {
	var resp space.ReviewPendingResp
	if err := c.invokeSpace(ctx, req.SpacePath, "ReviewPending", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// RollbackBotBatch rolls back an agent batch on the space actor.
func (c *ActorClient) RollbackBotBatch(
	ctx context.Context,
	req space.RollbackBotReq,
) (*space.RollbackBotResp, error) {
	var resp space.RollbackBotResp
	if err := c.invokeSpace(ctx, req.SpacePath, "RollbackBotBatch", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// RefreshProjection durably schedules a host projection snapshot refresh for one mounted link.
func (c *ActorClient) RefreshProjection(
	ctx context.Context,
	req space.RefreshProjReq,
) (*space.RefreshProjResp, error) {
	var resp space.RefreshProjResp
	if err := c.invokeSpace(ctx, req.SpacePath, "RefreshProjection", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// QuerySpace executes a read-only query against the space actor.
func (c *ActorClient) QuerySpace(
	ctx context.Context,
	req space.QuerySpaceReq,
) (*space.QuerySpaceResp, error) {
	var resp space.QuerySpaceResp
	if err := c.invokeSpace(ctx, req.SpacePath, "QuerySpace", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// CollectAncestorOntologies loads the ontology layers of every strict ancestor
// of spacePath in root-to-parent order.
func (c *ActorClient) CollectAncestorOntologies(
	ctx context.Context,
	cat domain.CatalogState,
	spacePath string,
) ([]domain.OntologyLayer, error) {
	chain, err := domain.AncestorChain(spacePath)
	if err != nil {
		return nil, err
	}
	layers := make([]domain.OntologyLayer, 0, len(chain))
	for _, path := range chain[:len(chain)-1] {
		if _, ok := cat.Spaces[path]; !ok {
			continue
		}
		resp, err := c.QuerySpace(ctx, space.QuerySpaceReq{
			SpacePath: path,
			Kind:      space.QueryPreviewState,
		})
		if err != nil {
			return nil, err
		}
		if resp.State == nil {
			continue
		}
		layers = append(layers, resp.State.Ontology.Clone())
	}
	return layers, nil
}

func (c *ActorClient) invokeSpace(ctx context.Context, spacePath, method string, req, resp any) error {
	actorID := spacePath
	if norm, err := domain.NormalizeSpacePath(spacePath); err == nil {
		actorID = norm
	}
	return c.invokeActor(ctx, spaceActorType, actorID, method, req, resp)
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
