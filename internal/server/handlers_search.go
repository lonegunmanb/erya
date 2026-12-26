package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/search"
)

const (
	defaultSearchResultLimit = 20
	maxSearchResultLimit     = 200
)

var (
	errInvalidSearchInput = errors.New("invalid search query parameter")
	errInvalidSearchSpace = errors.New("invalid search space prefix")
)

type searchServer struct {
	client  *ActorClient
	backend search.ProjectionBackend
}

func newSearchHandlers(client *ActorClient, backend search.ProjectionBackend) *searchServer {
	return &searchServer{client: client, backend: backend}
}

func (s *searchServer) handleSearch(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	if s.backend == nil {
		WriteError(
			w,
			http.StatusServiceUnavailable,
			"SEARCH_UNAVAILABLE",
			"search projection backend is not configured",
		)
		return
	}
	query, err := parseSearchQuery(r)
	if err != nil {
		writeSearchQueryError(w, err)
		return
	}
	snapshot, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	allowed := snapshot.AllowedPrefixes
	denied := snapshot.DeniedVaultFences
	if query.SpacePrefix != "" && !domain.MatchSearchScope(query.SpacePrefix, allowed, denied) {
		WriteJSON(w, http.StatusOK, search.SearchResponse{Hits: []search.SearchHit{}})
		return
	}
	resultLimit := normalizeSearchResultLimit(query.Limit)
	query.Limit = maxSearchResultLimit
	query.AllowedSpacePrefixes = allowed
	query.DeniedVaultFencePrefixes = denied
	resp, err := s.backend.Query(r.Context(), query)
	if err != nil {
		writeInternalError(w)
		return
	}
	resp.Hits = filterSearchHits(
		r.Context(), s.client, resp.Hits, snapshot.Catalog, principal, query, allowed, denied,
	)
	resp.Hits = rankSearchHits(resp.Hits, query.Query, resultLimit)
	WriteJSON(w, http.StatusOK, resp)
}

func parseRequestQuery(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid query string")
		return nil, false
	}
	return values, true
}

func parseSearchQuery(r *http.Request) (search.SearchQuery, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return search.SearchQuery{}, fmt.Errorf("%w: %w", errInvalidSearchInput, err)
	}
	q := strings.TrimSpace(values.Get("q"))
	if q == "" {
		return search.SearchQuery{}, fmt.Errorf("%w: q is required", errInvalidSearchInput)
	}
	query := search.SearchQuery{Query: q}
	if values.Has("space") {
		normalized, err := domain.NormalizeSpacePath(values.Get("space"))
		if err != nil {
			return search.SearchQuery{}, fmt.Errorf("%w: %w", errInvalidSearchSpace, err)
		}
		query.SpacePrefix = normalized
	}
	kinds, err := parseSearchKinds(values.Get("kind"))
	if err != nil {
		return search.SearchQuery{}, err
	}
	query.Kinds = kinds
	limit, err := parseSearchLimit(values.Get("limit"))
	if err != nil {
		return search.SearchQuery{}, err
	}
	query.Limit = limit
	return query, nil
}

func parseSearchKinds(raw string) ([]search.DocumentKind, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	kinds := make([]search.DocumentKind, 0, len(parts))
	for _, part := range parts {
		value := strings.TrimSpace(part)
		kind := search.DocumentKind(strings.ToUpper(value))
		switch kind {
		case search.DocEntity, search.DocTerm, search.DocObservation, search.DocRevision:
			kinds = append(kinds, kind)
		default:
			return nil, fmt.Errorf("%w: unknown kind %q", errInvalidSearchInput, value)
		}
	}
	return kinds, nil
}

func parseSearchLimit(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, nil
	}
	limit, err := strconv.Atoi(trimmed)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errInvalidSearchInput, err)
	}
	if limit < 0 {
		return 0, fmt.Errorf("%w: limit must be non-negative", errInvalidSearchInput)
	}
	return limit, nil
}

func writeSearchQueryError(w http.ResponseWriter, err error) {
	if errors.Is(err, errInvalidSearchSpace) {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid search space prefix")
		return
	}
	WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid search query parameters")
}

func normalizeSearchResultLimit(limit int) int {
	if limit <= 0 {
		return defaultSearchResultLimit
	}
	if limit > maxSearchResultLimit {
		return maxSearchResultLimit
	}
	return limit
}

func rankSearchHits(hits []search.SearchHit, query string, limit int) []search.SearchHit {
	for i := range hits {
		hits[i].Score = documentLocalScore(hits[i], query)
	}
	slices.SortStableFunc(hits, func(a, b search.SearchHit) int {
		if a.Score > b.Score {
			return -1
		}
		if a.Score < b.Score {
			return 1
		}
		if a.DocID < b.DocID {
			return -1
		}
		if a.DocID > b.DocID {
			return 1
		}
		return 0
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

// documentLocalScore derives a deterministic score solely from the candidate's own
// fields so corpus statistics from fenced or unauthorized spaces cannot influence it.
func documentLocalScore(hit search.SearchHit, query string) float64 {
	needle := strings.ToLower(strings.TrimSpace(query))
	if needle == "" {
		return 0
	}
	title := strings.ToLower(hit.Title)
	snippet := strings.ToLower(hit.Snippet)
	score := 1.0
	score += 4 * float64(strings.Count(title, needle))
	score += 2 * float64(strings.Count(snippet, needle))
	if tokens := strings.Fields(needle); len(tokens) > 1 {
		for _, token := range tokens {
			score += 2 * float64(strings.Count(title, token))
			score += float64(strings.Count(snippet, token))
		}
	}
	return score
}

func filterSearchHits(
	ctx context.Context,
	client *ActorClient,
	hits []search.SearchHit,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	query search.SearchQuery,
	allowed, denied []string,
) []search.SearchHit {
	filtered := make([]search.SearchHit, 0, len(hits))
	ledgers := make(map[string]domain.SpaceLedger)
	for _, hit := range hits {
		if !domain.MatchSearchScope(hit.SpacePath, allowed, denied) {
			continue
		}
		if !searchHitWithinPrefix(query.SpacePrefix, hit.SpacePath) {
			continue
		}
		if cat.Spaces[hit.SpacePath].Archived {
			continue
		}
		if hit.EntityID != "" {
			if meta, ok := cat.EntityRegistry[hit.EntityID]; ok && meta.Archived {
				continue
			}
		}
		if !searchHitObjectReadable(ctx, client, ledgers, cat, principal, hit) {
			continue
		}
		filtered = append(filtered, hit)
	}
	return filtered
}

func searchHitObjectReadable(
	ctx context.Context,
	client *ActorClient,
	ledgers map[string]domain.SpaceLedger,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	hit search.SearchHit,
) bool {
	if hit.Kind == search.DocEntity {
		canonical, ok := searchCanonicalEntityID(ctx, client, ledgers, hit)
		if !ok {
			return false
		}
		meta, exists := cat.EntityRegistry[canonical]
		if !exists || meta.Archived {
			return false
		}
		readable, err := domain.CanCallerReadObject(
			cat, principal, hit.SpacePath, meta.OwnerSpacePath, meta.Visibility,
		)
		return err == nil && readable
	}
	meta, ok := cat.EntityRegistry[hit.EntityID]
	if !ok {
		return true
	}
	if meta.Archived {
		return false
	}
	readable, err := domain.CanCallerReadObject(
		cat, principal, hit.SpacePath, meta.OwnerSpacePath, meta.Visibility,
	)
	return err == nil && readable
}

func searchCanonicalEntityID(
	ctx context.Context,
	client *ActorClient,
	ledgers map[string]domain.SpaceLedger,
	hit search.SearchHit,
) (string, bool) {
	if hit.EntityID == "" || client == nil {
		return "", false
	}
	ledger, ok := ledgers[hit.SpacePath]
	if !ok {
		resp, err := client.QuerySpace(ctx, hit.SpacePath, space.QuerySpaceReq{
			SpacePath: hit.SpacePath,
			Kind:      space.QueryRawState,
		})
		if err != nil || resp == nil || resp.State == nil {
			return "", false
		}
		ledger = resp.State.Ledger
		ledgers[hit.SpacePath] = ledger
	}
	canonical := domain.ResolveCanonicalMentions(ledger, 0).CanonicalByMention[hit.EntityID]
	if canonical == "" {
		canonical = hit.EntityID
	}
	return canonical, true
}

func searchHitWithinPrefix(prefix, spacePath string) bool {
	if prefix == "" || prefix == "/" {
		return true
	}
	return spacePath == prefix || strings.HasPrefix(spacePath, prefix+"/")
}

type actorJournalSource struct {
	client *ActorClient
}

// NewJournalSource adapts the control-plane ActorClient to the search indexer's JournalSource.
func NewJournalSource(invoker relay.ActorInvoker) (search.JournalSource, error) {
	client, err := NewActorClient(invoker)
	if err != nil {
		return nil, err
	}
	return actorJournalSource{client: client}, nil
}

func (s actorJournalSource) ListCatalogSpaces(ctx context.Context) (domain.CatalogState, error) {
	resp, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil {
		return domain.CatalogState{}, fmt.Errorf("search journal source: get catalog snapshot: %w", err)
	}
	return resp.Catalog, nil
}

func (s actorJournalSource) FetchSpaceState(ctx context.Context, spacePath string) (domain.SpaceState, error) {
	resp, err := s.client.QuerySpace(ctx, spacePath, space.QuerySpaceReq{
		SpacePath: spacePath,
		Kind:      space.QueryRawState,
	})
	if err != nil {
		return domain.SpaceState{}, fmt.Errorf("search journal source: query space %q: %w", spacePath, err)
	}
	if resp.State == nil {
		return domain.SpaceState{}, fmt.Errorf("search journal source: space %q returned no state", spacePath)
	}
	return *resp.State, nil
}

func (s actorJournalSource) PollJournal(
	ctx context.Context,
	cat domain.CatalogState,
	sub protocol.CallerPrincipal,
	req domain.JournalPollReq,
) (domain.JournalPollResp, error) {
	resp, err := s.client.PollEvents(ctx, journal.PollEventsReq{
		CatalogSnapshot: cat,
		Subscriber:      sub,
		Poll:            req,
	})
	if err != nil {
		return domain.JournalPollResp{}, fmt.Errorf("search journal source: poll journal: %w", err)
	}
	return resp.Result, nil
}
