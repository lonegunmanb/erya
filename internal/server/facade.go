package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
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

// BeginCoordination starts an exclusive hoist coordination transaction.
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

// FinishCoordination commits or aborts an active hoist coordination transaction.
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

// ReceiveSpaceProjection delivers a catalog projection or unlink fence to a
// SpaceActor.
func (c *ActorClient) ReceiveSpaceProjection(
	ctx context.Context,
	spacePath string,
	req space.ReceiveProjReq,
) (*space.ReceiveProjResp, error) {
	var resp space.ReceiveProjResp
	if err := c.invokeActor(ctx, spaceActorType, spacePath, "ReceiveProjection", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// QuerySpace executes a read-only query against a SpaceActor.
func (c *ActorClient) QuerySpace(
	ctx context.Context,
	spacePath string,
	req space.QuerySpaceReq,
) (*space.QuerySpaceResp, error) {
	var resp space.QuerySpaceResp
	if err := c.invokeActor(ctx, spaceActorType, spacePath, "QuerySpace", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// CollectAncestorOntologies gathers the ontology layers of the strict
// ancestors of spacePath from root to direct parent.
func (c *ActorClient) CollectAncestorOntologies(
	ctx context.Context,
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
	for _, ancestor := range chain {
		if ancestor == norm {
			continue
		}
		state, err := c.rawState(ctx, ancestor)
		if err != nil {
			return nil, err
		}
		if state == nil || state.SpacePath == "" {
			continue
		}
		layers = append(layers, state.Ontology)
	}
	return layers, nil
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
