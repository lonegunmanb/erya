package server

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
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

// GetEvaluationCatalogSnapshotRawMeasured fetches the phase-aware catalog
// projection used by evaluation. The catalog actor strips reverse schema
// postings before serialization so explicit type roots never materialize
// unrelated directory members.
func (c *ActorClient) GetEvaluationCatalogSnapshotRawMeasured(
	ctx context.Context,
	req catalog.GetCatalogReq,
) ([]byte, SpaceQueryAccounting, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, SpaceQueryAccounting{}, fmt.Errorf("server: marshal GetEvaluationCatalogSnapshot request: %w", err)
	}
	start := time.Now()
	raw, err := c.invoker.InvokeActor(ctx, catalogActorType, catalogActorID, "GetEvaluationCatalogSnapshot", payload)
	acct := SpaceQueryAccounting{Wait: time.Since(start), WireBytes: len(payload) + len(raw)}
	if err != nil {
		return nil, acct, fmt.Errorf("server: invoke GetEvaluationCatalogSnapshot: %w", err)
	}
	return raw, acct, nil
}

// QuerySchemaDependencies reads bounded schema dependency rows from a SpaceActor.
func (c *ActorClient) QuerySchemaDependencies(
	ctx context.Context,
	spacePath string,
	req space.QuerySchemaDepsReq,
) (*space.QuerySchemaDepsResp, error) {
	resp, _, err := c.QuerySchemaDependenciesMeasured(ctx, spacePath, req)
	return resp, err
}

// InvokeSpaceRawMeasured invokes one SpaceActor method and reports the exact
// request plus response wire bytes and actor wait time.
func (c *ActorClient) InvokeSpaceRawMeasured(
	ctx context.Context,
	spacePath, method string,
	payload []byte,
) ([]byte, SpaceQueryAccounting, error) {
	start := time.Now()
	raw, err := c.invoker.InvokeActor(ctx, spaceActorType, spacePath, method, payload)
	acct := SpaceQueryAccounting{Wait: time.Since(start), WireBytes: len(payload) + len(raw)}
	if err != nil {
		return nil, acct, fmt.Errorf("server: invoke %s: %w", method, err)
	}
	return raw, acct, nil
}

// QuerySchemaDependenciesMeasured reads bounded schema dependency rows and
// reports the exact transport accounting for the RPC.
func (c *ActorClient) QuerySchemaDependenciesMeasured(
	ctx context.Context,
	spacePath string,
	req space.QuerySchemaDepsReq,
) (*space.QuerySchemaDepsResp, SpaceQueryAccounting, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, SpaceQueryAccounting{}, fmt.Errorf("server: marshal QuerySchemaDependencies request: %w", err)
	}
	raw, acct, err := c.InvokeSpaceRawMeasured(ctx, spacePath, "QuerySchemaDependencies", payload)
	if err != nil {
		return nil, acct, err
	}
	var resp space.QuerySchemaDepsResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, acct, fmt.Errorf("server: decode QuerySchemaDependencies response: %w", err)
	}
	return &resp, acct, nil
}

// QueryBusinessClaimsRawMeasured invokes the dedicated phase-1 business-page
// actor method and returns the raw response plus exact transport accounting.
func (c *ActorClient) QueryBusinessClaimsRawMeasured(
	ctx context.Context,
	spacePath string,
	req space.QuerySpaceReq,
) ([]byte, SpaceQueryAccounting, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, SpaceQueryAccounting{}, fmt.Errorf("server: marshal QueryBusinessClaims request: %w", err)
	}
	return c.InvokeSpaceRawMeasured(ctx, spacePath, "QueryBusinessClaims", payload)
}

// ReplayLedgerReq selects the bounded ledger records and bitemporal metadata
// for replay from one SpaceActor.
type ReplayLedgerReq struct {
	SpacePath       string   `json:"space_path"`
	ClaimIDs        []string `json:"claim_ids,omitempty"`
	EntityIDs       []string `json:"entity_ids,omitempty"`
	MaxRows         int      `json:"max_rows,omitempty"`
	MaxRecords      int      `json:"max_records,omitempty"`
	MaxPayloadBytes int      `json:"max_payload_bytes,omitempty"`
}

// ReplayMetadataRecord carries one record's persisted effective interval and
// knowledge instant.
type ReplayMetadataRecord struct {
	ID        string                    `json:"id"`
	Effective *domain.EffectiveInterval `json:"effective,omitempty"`
	KnownAt   time.Time                 `json:"known_at,omitempty"`
}

// ReplayLedgerResp carries the bounded ledger subset plus bitemporal metadata
// for the requested claims and their observations.
type ReplayLedgerResp struct {
	Ledger       domain.SpaceLedger     `json:"ledger"`
	Observations []ReplayMetadataRecord `json:"observations,omitempty"`
	Claims       []ReplayMetadataRecord `json:"claims,omitempty"`
	RowsRead     int                    `json:"rows_read"`
	Truncated    bool                   `json:"truncated,omitempty"`
}

// QueryReplayLedger reads the selected ledger records and their bitemporal
// metadata from a SpaceActor without scanning the full ledger.
func (c *ActorClient) QueryReplayLedger(
	ctx context.Context,
	spacePath string,
	req ReplayLedgerReq,
) (*ReplayLedgerResp, error) {
	resp, _, err := c.QueryReplayLedgerMeasured(ctx, spacePath, req)
	return resp, err
}

// QueryReplayLedgerMeasured reads selected replay evidence and reports exact
// request plus response wire bytes and actor wait time.
func (c *ActorClient) QueryReplayLedgerMeasured(
	ctx context.Context,
	spacePath string,
	req ReplayLedgerReq,
) (*ReplayLedgerResp, SpaceQueryAccounting, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, SpaceQueryAccounting{}, fmt.Errorf("server: marshal QueryReplayLedger request: %w", err)
	}
	raw, acct, err := c.InvokeSpaceRawMeasured(ctx, spacePath, "QueryReplayLedger", payload)
	if err != nil {
		return nil, acct, err
	}
	var resp ReplayLedgerResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, acct, fmt.Errorf("server: decode QueryReplayLedger response: %w", err)
	}
	return &resp, acct, nil
}
