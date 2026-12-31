package ingest

import (
	"errors"

	"github.com/lonegunmanb/erya/internal/domain"
)

var ErrPendingImplementation = errors.New("ingest compiler implementation pending")

type ExtractedSource struct {
	SourceID    string                  `json:"source_id"`
	SourceKind  domain.SourceKind       `json:"source_kind,omitempty"`
	BlobID      string                  `json:"blob_id,omitempty"`
	ExternalURL string                  `json:"external_url,omitempty"`
	Excerpt     string                  `json:"excerpt"`
	Timestamps  []domain.MediaTimestamp `json:"timestamps,omitempty"`
}

type ExtractedEntity struct {
	Action              string            `json:"action"`
	EntityID            string            `json:"entity_id,omitempty"`
	SurfaceText         string            `json:"surface_text,omitempty"`
	ObjectKind          domain.ObjectKind `json:"object_kind,omitempty"`
	PossiblySameTargets []string          `json:"possibly_same_targets,omitempty"`
}

type ExtractedArg struct {
	EntityID string `json:"entity_id,omitempty"`
	Scalar   string `json:"scalar,omitempty"`
}

type ExtractedClaim struct {
	Predicate  string                  `json:"predicate"`
	Args       []ExtractedArg          `json:"args"`
	Polarity   string                  `json:"polarity"`
	SourceRef  string                  `json:"source_ref"`
	Excerpt    string                  `json:"excerpt"`
	Timestamps []domain.MediaTimestamp `json:"timestamps,omitempty"`
}

type ExtractedRelation struct {
	Predicate       string `json:"predicate"`
	Dir             string `json:"dir"`
	Polarity        string `json:"polarity"`
	TargetSpacePath string `json:"target_space_path,omitempty"`
	TargetEntityID  string `json:"target_entity_id"`
	SourceRef       string `json:"source_ref"`
	Excerpt         string `json:"excerpt"`
}

type ExtractionIR struct {
	Sources       []ExtractedSource   `json:"sources"`
	Entities      []ExtractedEntity   `json:"entities"`
	Claims        []ExtractedClaim    `json:"claims"`
	Relations     []ExtractedRelation `json:"relations"`
	ProposedTerms []domain.TermDef    `json:"proposed_terms,omitempty"`
	ProposedRules []domain.RuleDef    `json:"proposed_rules,omitempty"`
}

// ParseAndValidateExtractionIR is a signature stub for the Slice 107 compiler.
func ParseAndValidateExtractionIR(raw []byte, effectiveOnto domain.EffectiveOntology) (ExtractionIR, error) {
	return ExtractionIR{}, ErrPendingImplementation
}
