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

func hashInts(h *persistcodec.Hash, xs []int) {
	h.U64(0x5200 ^ uint64(len(xs)))
	for _, x := range xs {
		h.I64(x)
	}
}

func hashObservation(h *persistcodec.Hash, obs Observation) {
	h.Str(obs.ID)
	h.Str(obs.SpacePath)
	h.Str(obs.SourceID)
	h.Str(string(obs.SourceKind))
	hashStrings(h, obs.CitesObsIDs)
	h.Str(obs.Excerpt)
	h.U64(obs.Seq)
	hashPrincipal(h, obs.Author)
}

func hashMention(h *persistcodec.Hash, m ScopedMention) {
	h.Str(m.ID)
	h.Str(m.ObsID)
	h.Str(m.EntityKind)
	h.Str(m.SurfaceText)
	h.U64(m.Seq)
}

func hashClaim(h *persistcodec.Hash, c Claim) {
	h.Str(c.ID)
	h.Str(c.ObsID)
	h.Str(c.Predicate)
	hashStrings(h, c.ArgMentionIDs)
	hashInts(h, c.ScalarArgIndexes)
	h.Str(string(c.Polarity))
	h.U64(c.Seq)
	hashPrincipal(h, c.Author)
}

func hashMentionLink(h *persistcodec.Hash, l MentionLink) {
	h.Str(l.ID)
	h.Str(l.ObsID)
	h.Str(l.LeftMentionID)
	h.Str(l.RightMentionID)
	h.Str(string(l.Kind))
	h.U64(l.Seq)
	hashPrincipal(h, l.Author)
}

func hashTombstone(h *persistcodec.Hash, t Tombstone) {
	h.Str(t.ID)
	h.Str(string(t.TargetKind))
	h.Str(t.TargetID)
	h.Str(t.Reason)
	h.U64(t.Seq)
	hashPrincipal(h, t.Author)
}

func hashLedger(h *persistcodec.Hash, l SpaceLedger) {
	h.U64(0x6100 ^ uint64(len(l.Observations)))
	for k, v := range l.Observations {
		e := h.StartEntry()
		e.Str(k)
		hashObservation(&e, v)
		h.CombineEntry(&e)
	}
	h.U64(0x6200 ^ uint64(len(l.Mentions)))
	for k, v := range l.Mentions {
		e := h.StartEntry()
		e.Str(k)
		hashMention(&e, v)
		h.CombineEntry(&e)
	}
	h.U64(0x6300 ^ uint64(len(l.Claims)))
	for k, v := range l.Claims {
		e := h.StartEntry()
		e.Str(k)
		hashClaim(&e, v)
		h.CombineEntry(&e)
	}
	h.U64(0x6400 ^ uint64(len(l.MentionLinks)))
	for k, v := range l.MentionLinks {
		e := h.StartEntry()
		e.Str(k)
		hashMentionLink(&e, v)
		h.CombineEntry(&e)
	}
	h.U64(0x6500 ^ uint64(len(l.Tombstones)))
	for k, v := range l.Tombstones {
		e := h.StartEntry()
		e.Str(k)
		hashTombstone(&e, v)
		h.CombineEntry(&e)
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
func (s SpaceState) PersistFingerprint() uint64 {
	h := persistcodec.NewHash()
	h.Str(s.SpacePath)
	h.Add(s.Ontology)
	h.Add(s.CaseOverlays)
	hashLedger(h, s.Ledger)
	h.Add(s.Inquiries)
	h.Add(s.Receipts)
	h.Add(s.Revisions)
	h.Add(s.PendingQueue)
	h.U64(s.NextSeq)
	h.U64(s.NextRevID)
	h.U64(s.NextPendingID)
	h.Add(s.Adjacency)
	return h.Sum()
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
