package ingest

import (
	"fmt"
	"strings"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
)

type WikiSupplement struct {
	SourceLabel string   `json:"source_label"`
	Capsules    []string `json:"capsules"`
}

type wikiCapsuleSpan struct {
	start int
	end   int
}

// AppendWikiSupplement appends a new source supplement section to an existing
// wiki entry while preserving every byte of the base markdown.
func AppendWikiSupplement(baseMarkdown string, sup WikiSupplement, arity map[string]int) (string, error) {
	var out strings.Builder
	out.WriteString(baseMarkdown)
	if baseMarkdown != "" {
		switch {
		case strings.HasSuffix(baseMarkdown, "\n\n"):
		case strings.HasSuffix(baseMarkdown, "\r\n\r\n"):
		case strings.HasSuffix(baseMarkdown, "\n"):
			out.WriteString("\n")
		default:
			out.WriteString("\n\n")
		}
	}
	sectionStart := out.Len()
	out.WriteString("## 新来源补充（")
	out.WriteString(escapeWikiHeadingText(sup.SourceLabel))
	out.WriteString("）\n\n")
	spans := make([]wikiCapsuleSpan, 0, len(sup.Capsules))
	for i, capsule := range sup.Capsules {
		if i > 0 {
			out.WriteString("\n")
		}
		start := out.Len()
		out.WriteString(capsule)
		end := out.Len()
		spans = append(spans, wikiCapsuleSpan{start: start, end: end})
	}
	if len(sup.Capsules) > 0 {
		out.WriteString("\n")
	}
	final := out.String()

	arityFn := func(predicate string) (int, bool) {
		if arity == nil {
			return 0, false
		}
		n, ok := arity[predicate]
		return n, ok
	}
	parsed, diagnostics := collab.ParseWikiMarkdown(final, arityFn)
	if len(diagnostics) != 0 {
		return "", fmt.Errorf("%w: appended wiki markdown failed validation: %+v", domain.ErrInvalidInput, diagnostics)
	}
	matched := make([]int, len(spans))
	for _, primitive := range parsed {
		if primitive.Start < sectionStart {
			continue
		}
		index := -1
		for i, span := range spans {
			if primitive.Start >= span.start && primitive.End <= span.end {
				index = i
				break
			}
		}
		if index < 0 {
			return "", fmt.Errorf("%w: appended wiki markdown produced a primitive outside the supplied capsules", domain.ErrInvalidInput)
		}
		if primitive.Start != spans[index].start || primitive.End != spans[index].end {
			return "", fmt.Errorf("%w: appended capsule %d did not parse as exactly one primitive", domain.ErrInvalidInput, index)
		}
		matched[index]++
	}
	for i, count := range matched {
		if count != 1 {
			return "", fmt.Errorf("%w: appended capsule %d parsed as %d nodes, want 1", domain.ErrInvalidInput, i, count)
		}
	}
	return final, nil
}

// escapeWikiHeadingText renders arbitrary text as literal Markdown heading
// content without allowing the wiki scanner to interpret bracket sequences.
func escapeWikiHeadingText(raw string) string {
	var out strings.Builder
	out.Grow(len(raw))
	for _, r := range raw {
		switch r {
		case '\\':
			out.WriteString(`\\`)
		case '[':
			out.WriteString(`\[`)
		case ']':
			out.WriteString(`\]`)
		case '|':
			out.WriteString(`\|`)
		case '\r', '\n':
			out.WriteByte(' ')
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

func escapeWikiDisplayText(raw string) string {
	var out strings.Builder
	out.Grow(len(raw))
	for _, r := range raw {
		switch r {
		case '\\':
			out.WriteString(`\\`)
		case '|':
			out.WriteString(`\|`)
		case ']':
			out.WriteString(`\]`)
		case '\r', '\n':
			out.WriteByte(' ')
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

func escapeWikiScalar(raw string) string {
	var out strings.Builder
	out.Grow(len(raw))
	for _, r := range raw {
		switch r {
		case '\\':
			out.WriteString(`\\`)
		case '"':
			out.WriteString(`\"`)
		case '\r', '\n':
			out.WriteByte(' ')
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

type wikiCapsuleArg struct {
	entityID string
	scalar   string
	self     bool
}

func formatClaimCapsule(predicate string, args []wikiCapsuleArg, polarity domain.Polarity, claimID, obsID, display string) string {
	var out strings.Builder
	out.WriteString("[[")
	if polarity == domain.PolarityNegative {
		out.WriteByte('!')
	}
	out.WriteString("claim:")
	out.WriteString(predicate)
	out.WriteByte('(')
	for i, arg := range args {
		if i > 0 {
			out.WriteByte(',')
		}
		switch {
		case arg.self:
			out.WriteString("self")
		case arg.entityID != "":
			out.WriteString(arg.entityID)
		default:
			out.WriteByte('"')
			out.WriteString(escapeWikiScalar(arg.scalar))
			out.WriteByte('"')
		}
	}
	out.WriteByte(')')
	out.WriteString("#clm:")
	out.WriteString(claimID)
	out.WriteString("@obs:")
	out.WriteString(obsID)
	out.WriteByte('|')
	out.WriteString(escapeWikiDisplayText(display))
	out.WriteString("]]")
	return out.String()
}

func formatRelationCapsule(predicate, dir, targetID string, polarity domain.Polarity, claimID, linkID, obsID, display string) string {
	var out strings.Builder
	out.WriteString("[[")
	if polarity == domain.PolarityNegative {
		out.WriteByte('!')
	}
	out.WriteString("rel:")
	out.WriteString(predicate)
	out.WriteString(dir)
	out.WriteString(targetID)
	out.WriteString("#clm:")
	out.WriteString(claimID)
	if linkID != "" {
		out.WriteString("#lnk:")
		out.WriteString(linkID)
	}
	out.WriteString("@obs:")
	out.WriteString(obsID)
	out.WriteByte('|')
	out.WriteString(escapeWikiDisplayText(display))
	out.WriteString("]]")
	return out.String()
}
