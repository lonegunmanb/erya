package server

import (
	"context"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
)

// RegisterEntity registers immutable entity metadata through the catalog actor.
func (c *ActorClient) RegisterEntity(ctx context.Context, req catalog.RegisterEntityReq) (*catalog.RegisterEntityResp, error) {
	var resp catalog.RegisterEntityResp
	if err := c.invoke(ctx, "RegisterEntity", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// RegisterManifest freezes an immutable SemanticManifest version through the
// catalog actor.
func (c *ActorClient) RegisterManifest(ctx context.Context, req catalog.RegisterManifestReq) (*catalog.RegisterManifestResp, error) {
	var resp catalog.RegisterManifestResp
	if err := c.invoke(ctx, "RegisterManifest", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetManifest resolves an exact SemanticManifest version, or the highest
// registered version when req.Version is zero.
func (c *ActorClient) GetManifest(ctx context.Context, req catalog.GetManifestReq) (*catalog.GetManifestResp, error) {
	var resp catalog.GetManifestResp
	if err := c.invoke(ctx, "GetManifest", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// RegisterVerifiedSnapshot stores a VerifiedSnapshot through the catalog actor.
func (c *ActorClient) RegisterVerifiedSnapshot(ctx context.Context, req catalog.RegisterVerifiedSnapshotReq) (*catalog.RegisterVerifiedSnapshotResp, error) {
	var resp catalog.RegisterVerifiedSnapshotResp
	if err := c.invoke(ctx, "RegisterVerifiedSnapshot", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetVerifiedSnapshot loads a registered VerifiedSnapshot by ID.
func (c *ActorClient) GetVerifiedSnapshot(ctx context.Context, req catalog.GetVerifiedSnapshotReq) (*catalog.GetVerifiedSnapshotResp, error) {
	var resp catalog.GetVerifiedSnapshotResp
	if err := c.invoke(ctx, "GetVerifiedSnapshot", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// QuerySchemaDependencies reads bounded schema dependency rows from a SpaceActor.
func (c *ActorClient) QuerySchemaDependencies(
	ctx context.Context,
	spacePath string,
	req space.QuerySchemaDepsReq,
) (*space.QuerySchemaDepsResp, error) {
	var resp space.QuerySchemaDepsResp
	if err := c.invokeActor(ctx, spaceActorType, spacePath, "QuerySchemaDependencies", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
