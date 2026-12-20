package search

import "context"

type BackendKind string

const (
	BackendSQLiteFTS5       BackendKind = "sqlite_fts5"
	BackendPostgresHybrid   BackendKind = "postgres_hybrid"
	BackendOpenSearchHybrid BackendKind = "opensearch_hybrid"
)

type DocumentKind string

const (
	DocEntity      DocumentKind = "ENTITY"
	DocTerm        DocumentKind = "TERM"
	DocObservation DocumentKind = "OBSERVATION"
	DocRevision    DocumentKind = "REVISION"
)

type SearchDocument struct {
	DocID         string       `json:"doc_id"`
	SpacePath     string       `json:"space_path"`
	Kind          DocumentKind `json:"kind"`
	EntityID      string       `json:"entity_id,omitempty"`
	Title         string       `json:"title"`
	Body          string       `json:"body"`
	RevID         uint64       `json:"rev_id,omitempty"`
	UpdatedCursor uint64       `json:"updated_cursor"`
}

type SearchQuery struct {
	Query                    string         `json:"query"`
	SpacePrefix              string         `json:"space_prefix,omitempty"`
	Kinds                    []DocumentKind `json:"kinds,omitempty"`
	Limit                    int            `json:"limit,omitempty"` // <=0 默认 20，上限 200
	AllowedSpacePrefixes     []string       `json:"allowed_space_prefixes"`
	DeniedVaultFencePrefixes []string       `json:"denied_vault_fence_prefixes,omitempty"`
}

type SearchHit struct {
	DocID     string       `json:"doc_id"`
	SpacePath string       `json:"space_path"`
	Kind      DocumentKind `json:"kind"`
	EntityID  string       `json:"entity_id,omitempty"`
	Title     string       `json:"title"`
	Snippet   string       `json:"snippet"`
	RevID     uint64       `json:"rev_id,omitempty"`
	Score     float64      `json:"score"`
}

type SearchResponse struct {
	Hits []SearchHit `json:"hits"` // 非 nil，空结果返回 []SearchHit{}
}

type ProjectionCheckpoint struct {
	JournalEpoch uint64 `json:"journal_epoch"`
	LastCursor   uint64 `json:"last_cursor"`
}

type ProjectionBackend interface {
	UpsertDocuments(ctx context.Context, docs []SearchDocument) error
	ReplaceSpaceDocuments(ctx context.Context, spacePath string, docs []SearchDocument) error
	ResetAll(ctx context.Context) error
	Query(ctx context.Context, q SearchQuery) (SearchResponse, error)
	LoadCheckpoint(ctx context.Context) (ProjectionCheckpoint, error)
	SaveCheckpoint(ctx context.Context, cp ProjectionCheckpoint) error
	Close() error
}
