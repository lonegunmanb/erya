package search

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	defaultIndexerPollInterval = time.Second
	indexerPollLimit           = 200
	systemIndexerIdentity      = "system:search-indexer"
)

var systemIndexerPrincipal = protocol.CallerPrincipal{
	Kind:       protocol.PrincipalSystem,
	IdentityID: systemIndexerIdentity,
}

// JournalSource supplies catalog, per-space state, and journal events to the indexer.
type JournalSource interface {
	ListCatalogSpaces(ctx context.Context) (domain.CatalogState, error)
	FetchSpaceState(ctx context.Context, spacePath string) (domain.SpaceState, error)
	PollJournal(
		ctx context.Context,
		cat domain.CatalogState,
		sub protocol.CallerPrincipal,
		req domain.JournalPollReq,
	) (domain.JournalPollResp, error)
}

// Indexer incrementally projects journal events into the search backend.
type Indexer struct {
	source       JournalSource
	backend      ProjectionBackend
	pollInterval time.Duration
}

func NewIndexer(source JournalSource, backend ProjectionBackend, pollInterval time.Duration) (*Indexer, error) {
	if source == nil {
		return nil, errors.New("search: nil journal source")
	}
	if backend == nil {
		return nil, errors.New("search: nil projection backend")
	}
	if pollInterval <= 0 {
		pollInterval = defaultIndexerPollInterval
	}
	return &Indexer{source: source, backend: backend, pollInterval: pollInterval}, nil
}

// SyncOnce performs one deterministic synchronization step and returns the events processed
// and whether a gap-triggered full rebuild occurred.
func (idx *Indexer) SyncOnce(ctx context.Context) (int, bool, error) {
	cat, err := idx.source.ListCatalogSpaces(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("search indexer: list catalog spaces: %w", err)
	}
	cp, err := idx.backend.LoadCheckpoint(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("search indexer: load checkpoint: %w", err)
	}
	processed := 0
	for {
		resp, pollErr := idx.source.PollJournal(ctx, cat, systemIndexerPrincipal, domain.JournalPollReq{
			AfterCursor:   cp.LastCursor,
			ExpectedEpoch: cp.JournalEpoch,
			Limit:         indexerPollLimit,
		})
		if pollErr != nil {
			return processed, false, fmt.Errorf("search indexer: poll journal: %w", pollErr)
		}
		if resp.GapDetected || checkpointHistoryTruncated(cp, resp) {
			docs, rebuildErr := idx.rebuildAll(ctx)
			if rebuildErr != nil {
				return processed, false, rebuildErr
			}
			return processed + docs, true, nil
		}
		if len(resp.Records) == 0 {
			nextCP := ProjectionCheckpoint{JournalEpoch: resp.JournalEpoch, LastCursor: resp.NextCursor}
			if nextCP != cp {
				if saveErr := idx.backend.SaveCheckpoint(ctx, nextCP); saveErr != nil {
					return processed, false, fmt.Errorf("search indexer: save checkpoint: %w", saveErr)
				}
			}
			return processed, false, nil
		}
		if batchErr := idx.applyBatch(ctx, resp); batchErr != nil {
			return processed, false, batchErr
		}
		processed += len(resp.Records)
		cp = ProjectionCheckpoint{JournalEpoch: resp.JournalEpoch, LastCursor: resp.NextCursor}
		if saveErr := idx.backend.SaveCheckpoint(ctx, cp); saveErr != nil {
			return processed, false, fmt.Errorf("search indexer: save checkpoint: %w", saveErr)
		}
		if !resp.HasMore {
			return processed, false, nil
		}
	}
}

func checkpointHistoryTruncated(cp ProjectionCheckpoint, resp domain.JournalPollResp) bool {
	if cp != (ProjectionCheckpoint{}) || len(resp.Records) == 0 {
		return false
	}
	return resp.Records[0].Cursor > 1
}

// RebuildAll resets the projection and re-projects every catalog space at the journal tail.
func (idx *Indexer) RebuildAll(ctx context.Context) error {
	_, err := idx.rebuildAll(ctx)
	return err
}

func (idx *Indexer) rebuildAll(ctx context.Context) (int, error) {
	// Probe the journal tail before taking the catalog snapshot so a space created
	// concurrently after the snapshot still has its event replayed by the next sync.
	tail, err := idx.source.PollJournal(ctx, domain.CatalogState{}, systemIndexerPrincipal, domain.JournalPollReq{
		AfterCursor: math.MaxUint64,
	})
	if err != nil {
		return 0, fmt.Errorf("search indexer: probe journal tail: %w", err)
	}
	cat, err := idx.source.ListCatalogSpaces(ctx)
	if err != nil {
		return 0, fmt.Errorf("search indexer: list catalog spaces for rebuild: %w", err)
	}
	if resetErr := idx.backend.ResetAll(ctx); resetErr != nil {
		return 0, fmt.Errorf("search indexer: reset projection: %w", resetErr)
	}
	docCount := 0
	for _, path := range sortedCatalogPaths(cat) {
		state, fetchErr := idx.source.FetchSpaceState(ctx, path)
		if fetchErr != nil {
			return 0, fetchErr
		}
		docs := BuildSpaceDocuments(state, tail.NextCursor)
		if replaceErr := idx.backend.ReplaceSpaceDocuments(ctx, path, docs); replaceErr != nil {
			return 0, fmt.Errorf("search indexer: replace documents for %q: %w", path, replaceErr)
		}
		docCount += len(docs)
	}
	if err := idx.backend.SaveCheckpoint(ctx, ProjectionCheckpoint{
		JournalEpoch: tail.JournalEpoch,
		LastCursor:   tail.NextCursor,
	}); err != nil {
		return 0, fmt.Errorf("search indexer: save rebuild checkpoint: %w", err)
	}
	return docCount, nil
}

// Run continuously synchronizes the projection until ctx is canceled.
func (idx *Indexer) Run(ctx context.Context) error {
	if ctx.Err() != nil {
		return nil
	}
	ticker := time.NewTicker(idx.pollInterval)
	defer ticker.Stop()
	for {
		if _, _, err := idx.SyncOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (idx *Indexer) applyBatch(ctx context.Context, resp domain.JournalPollResp) error {
	for _, spacePath := range sortedSpacePaths(resp.Records) {
		state, err := idx.source.FetchSpaceState(ctx, spacePath)
		if err != nil {
			return err
		}
		docs := BuildSpaceDocuments(state, resp.NextCursor)
		if err := idx.backend.ReplaceSpaceDocuments(ctx, spacePath, docs); err != nil {
			return fmt.Errorf("search indexer: replace documents for %q: %w", spacePath, err)
		}
	}
	return nil
}

func sortedSpacePaths(records []domain.JournalRecord) []string {
	set := make(map[string]struct{}, len(records))
	for _, record := range records {
		if record.Event.SpacePath == "" {
			continue
		}
		set[record.Event.SpacePath] = struct{}{}
	}
	paths := make([]string, 0, len(set))
	for path := range set {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return paths
}

func sortedCatalogPaths(cat domain.CatalogState) []string {
	paths := sortedMapKeys(cat.Spaces)
	return paths
}

// BuildSpaceDocuments deterministically projects active space state into search documents.
func BuildSpaceDocuments(space domain.SpaceState, updatedCursor uint64) []SearchDocument {
	docs := make([]SearchDocument, 0)
	docs = append(docs, buildTermDocs(space, updatedCursor)...)
	docs = append(docs, buildObservationDocs(space, updatedCursor)...)
	docs = append(docs, buildMentionDocs(space, updatedCursor)...)
	docs = append(docs, buildRevisionDocs(space, updatedCursor)...)
	slices.SortFunc(docs, func(a, b SearchDocument) int {
		return strings.Compare(a.DocID, b.DocID)
	})
	return docs
}

func buildTermDocs(space domain.SpaceState, updatedCursor uint64) []SearchDocument {
	docs := make([]SearchDocument, 0, len(space.Ontology.Terms))
	for _, name := range sortedMapKeys(space.Ontology.Terms) {
		term := space.Ontology.Terms[name]
		if term.Lifecycle == domain.LifecycleDeprecated {
			continue
		}
		title := term.Name
		if title == "" {
			title = name
		}
		bodyParts := []string{string(term.Kind)}
		for _, role := range term.Roles {
			bodyParts = append(bodyParts, role.Name+" "+role.EntityKind)
		}
		docs = append(docs, SearchDocument{
			DocID:         "term:" + space.SpacePath + ":" + name,
			SpacePath:     space.SpacePath,
			Kind:          DocTerm,
			Title:         title,
			Body:          strings.Join(bodyParts, " "),
			UpdatedCursor: updatedCursor,
		})
	}
	return docs
}

func buildObservationDocs(space domain.SpaceState, updatedCursor uint64) []SearchDocument {
	docs := make([]SearchDocument, 0, len(space.Ledger.Observations))
	for _, key := range sortedMapKeys(space.Ledger.Observations) {
		obs := space.Ledger.Observations[key]
		if !domain.IsObservationActive(space.Ledger, key, 0) {
			continue
		}
		obsID := obs.ID
		if obsID == "" {
			obsID = key
		}
		title := obs.SourceID
		if title == "" {
			title = obsID
		}
		docs = append(docs, SearchDocument{
			DocID:         "obs:" + space.SpacePath + ":" + obsID,
			SpacePath:     space.SpacePath,
			Kind:          DocObservation,
			Title:         title,
			Body:          obs.Excerpt,
			UpdatedCursor: updatedCursor,
		})
	}
	return docs
}

func buildMentionDocs(space domain.SpaceState, updatedCursor uint64) []SearchDocument {
	docs := make([]SearchDocument, 0, len(space.Ledger.Mentions))
	for _, key := range sortedMapKeys(space.Ledger.Mentions) {
		mention := space.Ledger.Mentions[key]
		if !domain.IsObservationActive(space.Ledger, mention.ObsID, 0) {
			continue
		}
		mentionID := mention.ID
		if mentionID == "" {
			mentionID = key
		}
		title := mention.SurfaceText
		if strings.TrimSpace(title) == "" {
			title = mentionID
		}
		body := strings.TrimSpace(mention.EntityKind + " " + mention.SurfaceText)
		docs = append(docs, SearchDocument{
			DocID:         "ent:" + space.SpacePath + ":" + mentionID,
			SpacePath:     space.SpacePath,
			Kind:          DocEntity,
			EntityID:      mentionID,
			Title:         title,
			Body:          body,
			UpdatedCursor: updatedCursor,
		})
	}
	return docs
}

func buildRevisionDocs(space domain.SpaceState, updatedCursor uint64) []SearchDocument {
	revisions := slices.Clone(space.Revisions)
	slices.SortFunc(revisions, func(a, b domain.Revision) int {
		switch {
		case a.RevID < b.RevID:
			return -1
		case a.RevID > b.RevID:
			return 1
		default:
			return 0
		}
	})
	docs := make([]SearchDocument, 0, len(revisions))
	for _, rev := range revisions {
		id := strconv.FormatUint(rev.RevID, 10)
		docs = append(docs, SearchDocument{
			DocID:         "rev:" + space.SpacePath + ":" + id,
			SpacePath:     space.SpacePath,
			Kind:          DocRevision,
			Title:         "revision " + id,
			Body:          rev.Summary,
			RevID:         rev.RevID,
			UpdatedCursor: updatedCursor,
		})
	}
	return docs
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
