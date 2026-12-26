package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"hash/maphash"
	"slices"
	"sync"

	"github.com/lonegunmanb/erya/internal/domain"
)

type CatalogOutboxPayload struct {
	MessageID       string          `json:"message_id,omitempty"`
	Boundary        string          `json:"boundary"`
	TargetActorType string          `json:"target_actor_type"`
	TargetActorID   string          `json:"target_actor_id"`
	TargetMethod    string          `json:"target_method"`
	Payload         json.RawMessage `json:"payload"`
}

func (p CatalogOutboxPayload) Clone() CatalogOutboxPayload {
	out := p
	out.Payload = slices.Clone(p.Payload)
	return out
}

type CatalogDomain struct {
	State             domain.CatalogState                `json:"state"`
	LastEvent         *domain.CognitiveEvent             `json:"last_event,omitempty"`
	OutboxHistory     []CatalogOutboxPayload             `json:"outbox_history,omitempty"`
	Manifests         map[string]domain.SemanticManifest `json:"manifests,omitempty"`
	VerifiedSnapshots map[string]domain.VerifiedSnapshot `json:"verified_snapshots,omitempty"`

	jsonCacheRaw []byte
}

func (d CatalogDomain) Clone() CatalogDomain {
	out := CatalogDomain{State: d.State.Clone()}
	if d.LastEvent != nil {
		ev := *d.LastEvent
		ev.RootObsIDs = slices.Clone(d.LastEvent.RootObsIDs)
		out.LastEvent = &ev
	}
	if len(d.OutboxHistory) > 0 {
		out.OutboxHistory = make([]CatalogOutboxPayload, len(d.OutboxHistory))
		for i := range d.OutboxHistory {
			out.OutboxHistory[i] = d.OutboxHistory[i].Clone()
		}
	}
	if len(d.Manifests) > 0 {
		out.Manifests = make(map[string]domain.SemanticManifest, len(d.Manifests))
		for key, manifest := range d.Manifests {
			out.Manifests[key] = manifest.Clone()
		}
	}
	if len(d.VerifiedSnapshots) > 0 {
		out.VerifiedSnapshots = make(map[string]domain.VerifiedSnapshot, len(d.VerifiedSnapshots))
		for key, snapshot := range d.VerifiedSnapshots {
			out.VerifiedSnapshots[key] = snapshot.Clone()
		}
	}
	return out
}

type catalogDomainCodecAlias CatalogDomain

type catalogDomainJSONCacheEntry struct {
	raw    []byte
	domain CatalogDomain
}

var (
	catalogDomainJSONCacheSeed = maphash.MakeSeed()
	catalogDomainJSONCacheMu   sync.Mutex
	catalogDomainJSONCache     = map[uint64]*catalogDomainJSONCacheEntry{}
	catalogDomainJSONCacheRing []uint64
)

const maxCatalogDomainJSONCacheEntries = 8

// UnmarshalJSON decodes the rollback-readable state envelope and reuses a
// read-only decoded snapshot when the exact persisted bytes repeat. Callers
// that mutate pass through Clone, which clears the raw cache.
func (d *CatalogDomain) UnmarshalJSON(data []byte) error {
	key := maphash.Bytes(catalogDomainJSONCacheSeed, data)
	catalogDomainJSONCacheMu.Lock()
	entry := catalogDomainJSONCache[key]
	if entry != nil && bytes.Equal(entry.raw, data) {
		snapshot := entry.domain.Clone()
		raw := entry.raw
		catalogDomainJSONCacheMu.Unlock()
		snapshot.jsonCacheRaw = raw
		*d = snapshot
		return nil
	}
	catalogDomainJSONCacheMu.Unlock()
	var alias catalogDomainCodecAlias
	if err := json.Unmarshal(data, &alias); err != nil {
		return err
	}
	out := CatalogDomain(alias)
	raw := bytes.Clone(data)
	catalogDomainJSONCacheMu.Lock()
	if _, exists := catalogDomainJSONCache[key]; !exists {
		if len(catalogDomainJSONCacheRing) >= maxCatalogDomainJSONCacheEntries {
			old := catalogDomainJSONCacheRing[0]
			catalogDomainJSONCacheRing = catalogDomainJSONCacheRing[1:]
			delete(catalogDomainJSONCache, old)
		}
		catalogDomainJSONCacheRing = append(catalogDomainJSONCacheRing, key)
	}
	catalogDomainJSONCache[key] = &catalogDomainJSONCacheEntry{raw: raw, domain: out.Clone()}
	catalogDomainJSONCacheMu.Unlock()
	returned := out.Clone()
	returned.jsonCacheRaw = raw
	*d = returned
	return nil
}

func (d CatalogDomain) MarshalJSON() ([]byte, error) {
	if len(d.jsonCacheRaw) > 0 {
		return d.jsonCacheRaw, nil
	}
	return json.Marshal(catalogDomainCodecAlias(d))
}

func (d *CatalogDomain) BindOutboxMessage(messageID string) {
	for i := range d.OutboxHistory {
		if d.OutboxHistory[i].MessageID == "" {
			d.OutboxHistory[i].MessageID = messageID
			d.jsonCacheRaw = nil
			return
		}
	}
}

func (d *CatalogDomain) ReclaimOutbox(messageID string) {
	d.OutboxHistory = slices.DeleteFunc(d.OutboxHistory, func(entry CatalogOutboxPayload) bool {
		return entry.MessageID == messageID
	})
	d.jsonCacheRaw = nil
}

// RegisterEntityReq is the Wave A entity registration DTO; ObjectKind is
// persisted on first registration and is immutable thereafter.
type RegisterEntityReq struct {
	EntityID        string            `json:"entity_id"`
	OwnerSpacePath  string            `json:"owner_space_path"`
	Visibility      domain.Visibility `json:"visibility,omitempty"`
	AutoAcceptLinks bool              `json:"auto_accept_links,omitempty"`
	ObjectKind      domain.ObjectKind `json:"object_kind,omitempty"`
}

type RegisterEntityResp struct {
	Entity domain.EntityMeta `json:"entity"`
}

type RegisterManifestReq struct {
	Manifest domain.SemanticManifest `json:"manifest"`
}

type RegisterManifestResp struct {
	Manifest   domain.SemanticManifest `json:"manifest"`
	Idempotent bool                    `json:"idempotent,omitempty"`
}

type GetManifestReq struct {
	ProcessDefID string `json:"process_def_id"`
	Version      uint64 `json:"version,omitempty"`
}

type GetManifestResp struct {
	Manifest domain.SemanticManifest `json:"manifest"`
}

type RegisterVerifiedSnapshotReq struct {
	Snapshot domain.VerifiedSnapshot `json:"snapshot"`
}

type RegisterVerifiedSnapshotResp struct {
	Snapshot   domain.VerifiedSnapshot `json:"snapshot"`
	Idempotent bool                    `json:"idempotent,omitempty"`
}

type GetVerifiedSnapshotReq struct {
	SnapshotID string `json:"snapshot_id"`
}

type GetVerifiedSnapshotResp struct {
	Snapshot domain.VerifiedSnapshot `json:"snapshot"`
}

// catalogRegistrationDomain is implemented by catalog domain adapters that
// support immutable ObjectKind, SemanticManifest, and VerifiedSnapshot storage.
type catalogRegistrationDomain interface {
	RegisterEntity(CatalogDomain, RegisterEntityReq) (CatalogDomain, *RegisterEntityResp, error)
	RegisterManifest(CatalogDomain, RegisterManifestReq) (CatalogDomain, *RegisterManifestResp, error)
	GetManifest(CatalogDomain, GetManifestReq) (*GetManifestResp, error)
	RegisterVerifiedSnapshot(CatalogDomain, RegisterVerifiedSnapshotReq) (CatalogDomain, *RegisterVerifiedSnapshotResp, error)
	GetVerifiedSnapshot(CatalogDomain, GetVerifiedSnapshotReq) (*GetVerifiedSnapshotResp, error)
}

func (a *SpaceCatalogActor) registrationDomainLogic() (catalogRegistrationDomain, error) {
	logic, ok := a.logic.(catalogRegistrationDomain)
	if !ok {
		return nil, errors.New("catalog: actor logic does not support registration operations")
	}
	return logic, nil
}

// RegisterEntity registers immutable ObjectKind metadata through the catalog
// actor turn lock and persists changed state atomically.
func (a *SpaceCatalogActor) RegisterEntity(ctx context.Context, req RegisterEntityReq) (*RegisterEntityResp, error) {
	logic, err := a.registrationDomainLogic()
	if err != nil {
		return nil, err
	}
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	sm := a.GetStateManager()
	env, err := a.rt.LoadEnvelope(ctx, sm, defaultCatalogCtrl, defaultCatalogDomain) //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
	if err != nil {
		return nil, err
	}
	nextDom, resp, err := logic.RegisterEntity(env.Domain.Clone(), req)
	if err != nil {
		return nil, err
	}
	if nextDom.State.Generation != env.Domain.State.Generation {
		env.Domain = nextDom
		if err := a.rt.SaveAtomic(ctx, sm, a.ID(), "RegisterEntity", env); err != nil { //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
			return nil, err
		}
	}
	return resp, nil
}

// RegisterManifest stores an immutable SemanticManifest version through the
// catalog actor turn lock and persists changed state atomically.
func (a *SpaceCatalogActor) RegisterManifest(ctx context.Context, req RegisterManifestReq) (*RegisterManifestResp, error) {
	logic, err := a.registrationDomainLogic()
	if err != nil {
		return nil, err
	}
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	sm := a.GetStateManager()
	env, err := a.rt.LoadEnvelope(ctx, sm, defaultCatalogCtrl, defaultCatalogDomain) //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
	if err != nil {
		return nil, err
	}
	nextDom, resp, err := logic.RegisterManifest(env.Domain.Clone(), req)
	if err != nil {
		return nil, err
	}
	if nextDom.State.Generation != env.Domain.State.Generation {
		env.Domain = nextDom
		if err := a.rt.SaveAtomic(ctx, sm, a.ID(), "RegisterManifest", env); err != nil { //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
			return nil, err
		}
	}
	return resp, nil
}

// GetManifest resolves an exact SemanticManifest version, or the highest
// registered version for the process when Version is zero.
func (a *SpaceCatalogActor) GetManifest(ctx context.Context, req GetManifestReq) (*GetManifestResp, error) {
	logic, err := a.registrationDomainLogic()
	if err != nil {
		return nil, err
	}
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	env, err := a.rt.LoadEnvelope(ctx, a.GetStateManager(), defaultCatalogCtrl, defaultCatalogDomain) //nolint:tmgocheck // actor turnMu serializes envelope reads per actor instance
	if err != nil {
		return nil, err
	}
	return logic.GetManifest(env.Domain, req)
}

// RegisterVerifiedSnapshot stores a VerifiedSnapshot through the catalog actor
// turn lock and persists changed state atomically.
func (a *SpaceCatalogActor) RegisterVerifiedSnapshot(ctx context.Context, req RegisterVerifiedSnapshotReq) (*RegisterVerifiedSnapshotResp, error) {
	logic, err := a.registrationDomainLogic()
	if err != nil {
		return nil, err
	}
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	sm := a.GetStateManager()
	env, err := a.rt.LoadEnvelope(ctx, sm, defaultCatalogCtrl, defaultCatalogDomain) //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
	if err != nil {
		return nil, err
	}
	nextDom, resp, err := logic.RegisterVerifiedSnapshot(env.Domain.Clone(), req)
	if err != nil {
		return nil, err
	}
	if nextDom.State.Generation != env.Domain.State.Generation {
		env.Domain = nextDom
		if err := a.rt.SaveAtomic(ctx, sm, a.ID(), "RegisterVerifiedSnapshot", env); err != nil { //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
			return nil, err
		}
	}
	return resp, nil
}

// GetVerifiedSnapshot returns a registered VerifiedSnapshot by ID.
func (a *SpaceCatalogActor) GetVerifiedSnapshot(ctx context.Context, req GetVerifiedSnapshotReq) (*GetVerifiedSnapshotResp, error) {
	logic, err := a.registrationDomainLogic()
	if err != nil {
		return nil, err
	}
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	env, err := a.rt.LoadEnvelope(ctx, a.GetStateManager(), defaultCatalogCtrl, defaultCatalogDomain) //nolint:tmgocheck // actor turnMu serializes envelope reads per actor instance
	if err != nil {
		return nil, err
	}
	return logic.GetVerifiedSnapshot(env.Domain, req)
}
