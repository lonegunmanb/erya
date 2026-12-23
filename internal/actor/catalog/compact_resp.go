package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"hash/maphash"
	"sync"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/persistcodec"
)

type decodedCatalogCacheEntry struct {
	raw   []byte
	state domain.CatalogState
}

var (
	decodedCatalogCacheSeed = maphash.MakeSeed()
	decodedCatalogCacheMu   sync.Mutex
	decodedCatalogCache     = map[uint64]*decodedCatalogCacheEntry{}
	decodedCatalogCacheRing []uint64
)

const maxDecodedCatalogCacheEntries = 8

func decodeCatalogPayload(payload []byte) (domain.CatalogState, error) {
	key := maphash.Bytes(decodedCatalogCacheSeed, payload)
	decodedCatalogCacheMu.Lock()
	entry := decodedCatalogCache[key]
	decodedCatalogCacheMu.Unlock()
	if entry != nil && bytes.Equal(entry.raw, payload) {
		return entry.state.Clone(), nil
	}
	state, err := domain.DecodeCatalogStatePersist(payload)
	if err != nil {
		return domain.CatalogState{}, err
	}
	stored := state.Clone()
	decodedCatalogCacheMu.Lock()
	if _, exists := decodedCatalogCache[key]; !exists {
		if len(decodedCatalogCacheRing) >= maxDecodedCatalogCacheEntries {
			old := decodedCatalogCacheRing[0]
			decodedCatalogCacheRing = decodedCatalogCacheRing[1:]
			delete(decodedCatalogCache, old)
		}
		decodedCatalogCacheRing = append(decodedCatalogCacheRing, key)
	}
	decodedCatalogCache[key] = &decodedCatalogCacheEntry{raw: bytes.Clone(payload), state: stored}
	decodedCatalogCacheMu.Unlock()
	return state, nil
}

type catalogRespEnvelope struct {
	Encoding          string   `json:"encoding,omitempty"`
	CatalogBin        []byte   `json:"catalog_bin"`
	AllowedPrefixes   []string `json:"allowed_prefixes,omitempty"`
	DeniedVaultFences []string `json:"denied_vault_fences,omitempty"`
	Generation        uint64   `json:"generation,omitempty"`
	ScopedEntityIDs   []string `json:"scoped_entity_ids,omitempty"`
}

type catalogRespDecode struct {
	Encoding          string          `json:"encoding"`
	CatalogBin        []byte          `json:"catalog_bin"`
	Catalog           json.RawMessage `json:"catalog"`
	AllowedPrefixes   []string        `json:"allowed_prefixes"`
	DeniedVaultFences []string        `json:"denied_vault_fences"`
	Generation        uint64          `json:"generation"`
	ScopedEntityIDs   []string        `json:"scoped_entity_ids"`
}

type catalogRespLegacy GetCatalogResp

type catalogBinCacheEntry struct {
	payload []byte
}

var (
	catalogBinCacheMu   sync.Mutex
	catalogBinCache     = map[uint64]catalogBinCacheEntry{}
	catalogBinCacheRing []uint64
)

const maxCatalogBinCacheEntries = 8

func encodedCatalogBin(state domain.CatalogState) ([]byte, error) {
	fp := state.PersistFingerprint()
	catalogBinCacheMu.Lock()
	if entry, ok := catalogBinCache[fp]; ok {
		payload := entry.payload
		catalogBinCacheMu.Unlock()
		return payload, nil
	}
	catalogBinCacheMu.Unlock()
	raw, err := state.EncodePersist()
	if err != nil {
		return nil, err
	}
	payload, err := persistcodec.Compress(raw)
	if err != nil {
		return nil, err
	}
	catalogBinCacheMu.Lock()
	if _, exists := catalogBinCache[fp]; !exists {
		if len(catalogBinCacheRing) >= maxCatalogBinCacheEntries {
			old := catalogBinCacheRing[0]
			catalogBinCacheRing = catalogBinCacheRing[1:]
			delete(catalogBinCache, old)
		}
		catalogBinCacheRing = append(catalogBinCacheRing, fp)
	}
	catalogBinCache[fp] = catalogBinCacheEntry{payload: payload}
	catalogBinCacheMu.Unlock()
	return payload, nil
}

// MarshalJSON uses a compact binary catalog payload on the actor transport so
// large catalogs do not incur repeated JSON map encoding for every snapshot.
func (r GetCatalogResp) MarshalJSON() ([]byte, error) {
	payload, err := encodedCatalogBin(r.Catalog)
	if err != nil {
		return nil, err
	}
	return json.Marshal(catalogRespEnvelope{
		Encoding:          "bin-v1-flate",
		CatalogBin:        payload,
		AllowedPrefixes:   r.AllowedPrefixes,
		DeniedVaultFences: r.DeniedVaultFences,
		Generation:        r.Generation,
		ScopedEntityIDs:   r.ScopedEntityIDs,
	})
}

func (r *GetCatalogResp) UnmarshalJSON(data []byte) error {
	var decoded catalogRespDecode
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if decoded.CatalogBin != nil || len(decoded.Catalog) != 0 {
		if decoded.CatalogBin != nil && len(decoded.Catalog) != 0 {
			return errors.New("catalog resp: mixed binary and legacy catalog")
		}
		if decoded.CatalogBin == nil {
			return json.Unmarshal(data, (*catalogRespLegacy)(r))
		}
		payload := decoded.CatalogBin
		switch decoded.Encoding {
		case "", "bin-v1":
		case "bin-v1-flate":
			var err error
			payload, err = persistcodec.Decompress(payload)
			if err != nil {
				return err
			}
		default:
			return errors.New("catalog resp: unsupported encoding")
		}
		r.AllowedPrefixes = decoded.AllowedPrefixes
		r.DeniedVaultFences = decoded.DeniedVaultFences
		r.Generation = decoded.Generation
		r.ScopedEntityIDs = decoded.ScopedEntityIDs
		state, err := decodeCatalogPayload(payload)
		if err != nil {
			return err
		}
		r.Catalog = state
		return nil
	}
	return json.Unmarshal(data, (*catalogRespLegacy)(r))
}
