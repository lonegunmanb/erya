package ingest

import (
	"github.com/lonegunmanb/erya/internal/domain"
)

// CompileExtractionIR is a signature stub for the Slice 107 compiler.
func CompileExtractionIR(spec IngestTaskSpec, ir ExtractionIR, baseCatalog domain.CatalogState, baseSpace domain.SpaceState, baseWikis map[string]BaseWikiSnapshot, ancOnto []domain.OntologyLayer) (IngestCompileResult, error) {
	return IngestCompileResult{}, ErrPendingImplementation
}
