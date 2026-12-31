package ingest

import (
	"fmt"
	"strings"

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

// Normalize applies the task defaults and validates the ingest mode.
func (s IngestTaskSpec) Normalize() (IngestTaskSpec, error) {
	if s.TaskID == "" {
		return IngestTaskSpec{}, fmt.Errorf("%w: ingest task_id must not be empty", domain.ErrInvalidInput)
	}
	if s.SpacePath == "" {
		return IngestTaskSpec{}, fmt.Errorf("%w: ingest space_path must not be empty", domain.ErrInvalidInput)
	}
	spacePath, err := domain.NormalizeSpacePath(s.SpacePath)
	if err != nil {
		return IngestTaskSpec{}, fmt.Errorf("%w: invalid ingest space_path: %w", domain.ErrInvalidInput, err)
	}
	s.SpacePath = spacePath
	if s.Mode == "" {
		s.Mode = IngestModeSingleDoc
	}
	if s.Mode != IngestModeSingleDoc && s.Mode != IngestModeTopicBatch {
		return IngestTaskSpec{}, fmt.Errorf("%w: ingest mode %q must be SINGLE_DOC or TOPIC_BATCH", domain.ErrInvalidInput, s.Mode)
	}
	if s.IdempotencyKey == "" {
		s.IdempotencyKey = "ingest:" + s.TaskID
	}
	if len(s.Sources) > 0 {
		sources := make([]IngestSource, len(s.Sources))
		seen := make(map[string]bool, len(s.Sources))
		for i, src := range s.Sources {
			src.SourceID = strings.TrimSpace(src.SourceID)
			src.BlobID = strings.TrimSpace(src.BlobID)
			src.Filename = strings.TrimSpace(src.Filename)
			src.ExternalURL = strings.TrimSpace(src.ExternalURL)
			if src.SourceID == "" {
				return IngestTaskSpec{}, fmt.Errorf("%w: ingest source %d is missing source_id", domain.ErrInvalidInput, i)
			}
			if seen[src.SourceID] {
				return IngestTaskSpec{}, fmt.Errorf("%w: duplicate ingest source_id %q", domain.ErrInvalidInput, src.SourceID)
			}
			seen[src.SourceID] = true
			sources[i] = src
		}
		s.Sources = sources
	}
	return s, nil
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
