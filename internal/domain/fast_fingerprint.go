package domain

import (
	"github.com/lonegunmanb/erya/internal/persistcodec"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func hashPrincipal(h *persistcodec.Hash, p protocol.CallerPrincipal) {
	h.Str(string(p.Kind))
	h.Str(p.IdentityID)
	h.Str(p.OnBehalfOfUser)
	h.Str(p.BatchID)
}

func hashStrings(h *persistcodec.Hash, xs []string) {
	h.U64(0x5100 ^ uint64(len(xs)))
	for _, x := range xs {
		h.Str(x)
	}
}

// HashInto appends the event's structural content into h.
func (e CognitiveEvent) HashInto(h *persistcodec.Hash) {
	h.Str(string(e.Type))
	h.Str(e.SpacePath)
	h.U64(e.RevID)
	h.Str(e.PendingID)
	h.Str(e.FactKey)
	h.Str(string(e.BeforeStatus))
	h.Str(string(e.AfterStatus))
	hashStrings(h, e.RootObsIDs)
	h.Str(e.TargetID)
	h.Bool(e.HasTombstones)
	hashPrincipal(h, e.Actor)
	h.Str(e.Summary)
}

// PersistFingerprint returns a fast structural hash of every persisted field.
func (c CatalogState) PersistFingerprint() uint64 {
	h := persistcodec.NewHash()
	h.U64(c.Generation)
	h.Add(c.Spaces)
	h.Add(c.AgentCeilings)
	h.U64(0x7100 ^ uint64(len(c.EntityFootprints)))
	for entityID, entries := range c.EntityFootprints {
		e := h.StartEntry()
		e.Str(entityID)
		e.U64(0x7110 ^ uint64(len(entries)))
		for _, entry := range entries {
			e.Str(entry.SpacePath)
			e.Str(string(entry.LinkKind))
			e.I64(entry.EdgeCount)
		}
		h.CombineEntry(&e)
	}
	h.U64(0x7200 ^ uint64(len(c.EntityRegistry)))
	for entityID, meta := range c.EntityRegistry {
		e := h.StartEntry()
		e.Str(entityID)
		e.Str(meta.EntityID)
		e.Str(meta.OwnerSpacePath)
		e.Str(string(meta.Visibility))
		e.Bool(meta.AutoAcceptLinks)
		e.Bool(meta.Archived)
		e.U64(meta.ArchivedAtSeq)
		e.Str(meta.ArchivedBy)
		e.Str(meta.ArchiveBatchID)
		e.Str(meta.ArchiveMode)
		h.CombineEntry(&e)
	}
	h.Add(c.PeerLinks)
	h.U64(0x7300 ^ uint64(len(c.EntityFactIndex)))
	for entityID, locators := range c.EntityFactIndex {
		e := h.StartEntry()
		e.Str(entityID)
		e.U64(0x7310 ^ uint64(len(locators)))
		for _, locator := range locators {
			e.Str(locator.OriginSpacePath)
			e.Str(locator.ClaimID)
			e.Str(locator.Predicate)
			e.Str(string(locator.Polarity))
			hashStrings(&e, locator.EntityArgIDs)
			e.Str(locator.PeerLinkID)
		}
		h.CombineEntry(&e)
	}
	return h.Sum()
}
