package collab

import "errors"

// ParseWikiMarkdown scans the four collaboration primitives and reports syntax diagnostics.
func ParseWikiMarkdown(_ string, _ func(predicate string) (arity int, ok bool)) ([]ParsedPrimitive, []ValidationError) {
	return nil, nil // TODO: implement Slice 040 grammar and validation.
}

// BackfillWikiMarkdown writes assigned IDs into the parsed source spans while preserving the other Markdown bytes.
func BackfillWikiMarkdown(_ string, _ []ParsedPrimitive) (string, error) {
	return "", errors.New("collab: wiki backfill is not implemented")
}
