package ingest

type WikiSupplement struct {
	SourceLabel string   `json:"source_label"`
	Capsules    []string `json:"capsules"`
}

// AppendWikiSupplement is a signature stub for the Slice 107 compiler.
func AppendWikiSupplement(baseMarkdown string, sup WikiSupplement, arity map[string]int) (string, error) {
	return "", ErrPendingImplementation
}
