package ingest

import (
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type IngestMode string

const (
	IngestModeSingleDoc  IngestMode = "SINGLE_DOC"
	IngestModeTopicBatch IngestMode = "TOPIC_BATCH"
)

type IngestSource struct {
	SourceID    string `json:"source_id"`
	BlobID      string `json:"blob_id,omitempty"`
	Filename    string `json:"filename,omitempty"`
	ExternalURL string `json:"external_url,omitempty"`
}

type IngestTaskSpec struct {
	TaskID          string                   `json:"task_id"`
	SpacePath       string                   `json:"space_path"`
	BatchTitle      string                   `json:"batch_title,omitempty"`
	Mode            IngestMode               `json:"mode"`
	Sources         []IngestSource           `json:"sources"`
	AuthorPrincipal protocol.CallerPrincipal `json:"author_principal"`
	OwnerUserID     string                   `json:"owner_user_id"`
	IdempotencyKey  string                   `json:"idempotency_key,omitempty"`
}

type BaseWikiSnapshot struct {
	EntityID        string `json:"entity_id"`
	BaseVersion     uint64 `json:"base_version"`
	ContentMarkdown string `json:"content_markdown"`
}

type PendingOverlayComment struct {
	AnchorRef string `json:"anchor_ref"`
	Body      string `json:"body"`
	Resolved  bool   `json:"resolved"`
}

type IngestCompileStats struct {
	Entities          int `json:"entities"`
	WikiAppends       int `json:"wiki_appends"`
	Observations      int `json:"observations"`
	Claims            int `json:"claims"`
	Relations         int `json:"relations"`
	AmbiguousMentions int `json:"ambiguous_mentions"`
	ProposedTerms     int `json:"proposed_terms"`
	ProposedRules     int `json:"proposed_rules"`
}

type IngestCompileResult struct {
	Ops             []domain.OverlayItemOp  `json:"ops"`
	ReviewComments  []PendingOverlayComment `json:"review_comments"`
	SummaryMarkdown string                  `json:"summary_markdown"`
	Stats           IngestCompileStats      `json:"stats"`
}
