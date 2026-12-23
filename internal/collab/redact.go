package collab

// RedactWikiMarkdown renders primitive references according to the caller's visibility policy.
func RedactWikiMarkdown(_ string, _ RedactionContext) (string, bool) {
	return "", false // TODO: implement Slice 040 redaction.
}

// ExtractHeadings builds a table of contents from already redacted Markdown.
func ExtractHeadings(_ string) []Heading {
	return nil // TODO: implement Slice 040 heading extraction.
}
