package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/relay"
)

const (
	catalogActorType = "SpaceCatalogActor"
	catalogActorID   = "global"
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

func (c *ActorClient) invoke(ctx context.Context, method string, req, resp any) error {
	payload, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("server: marshal %s request: %w", method, err)
	}
	raw, err := c.invoker.InvokeActor(ctx, catalogActorType, catalogActorID, method, payload)
	if err != nil {
		return fmt.Errorf("server: invoke %s: %w", method, err)
	}
	if err := json.Unmarshal(raw, resp); err != nil {
		return fmt.Errorf("server: decode %s response: %w", method, err)
	}
	return nil
}
