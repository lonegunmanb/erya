package catalog

import (
	"encoding/json"
	"errors"
)

type catalogRespEnvelope struct {
	CatalogBin        []byte   `json:"catalog_bin"`
	AllowedPrefixes   []string `json:"allowed_prefixes,omitempty"`
	DeniedVaultFences []string `json:"denied_vault_fences,omitempty"`
	Generation        uint64   `json:"generation,omitempty"`
}

type catalogRespLegacy GetCatalogResp

// MarshalJSON uses a compact binary catalog payload on the actor transport so
// large catalogs do not incur repeated JSON map encoding for every snapshot.
func (r GetCatalogResp) MarshalJSON() ([]byte, error) {
	payload, err := r.Catalog.EncodePersist()
	if err != nil {
		return nil, err
	}
	return json.Marshal(catalogRespEnvelope{
		CatalogBin:        payload,
		AllowedPrefixes:   r.AllowedPrefixes,
		DeniedVaultFences: r.DeniedVaultFences,
		Generation:        r.Generation,
	})
}

func (r *GetCatalogResp) UnmarshalJSON(data []byte) error {
	var probe struct {
		CatalogBin *[]byte         `json:"catalog_bin"`
		Catalog    json.RawMessage `json:"catalog"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	if probe.CatalogBin != nil {
		if len(probe.Catalog) != 0 {
			return errors.New("catalog resp: mixed binary and legacy catalog")
		}
		var envelope catalogRespEnvelope
		if err := json.Unmarshal(data, &envelope); err != nil {
			return err
		}
		var legacy catalogRespLegacy
		if err := json.Unmarshal(data, &legacy); err != nil {
			return err
		}
		r.AllowedPrefixes = legacy.AllowedPrefixes
		r.DeniedVaultFences = legacy.DeniedVaultFences
		r.Generation = legacy.Generation
		return r.Catalog.DecodePersist(envelope.CatalogBin)
	}
	return json.Unmarshal(data, (*catalogRespLegacy)(r))
}
