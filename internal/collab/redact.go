package collab

import (
	"fmt"
	"strings"
)

// RedactWikiMarkdown renders primitive references according to the caller's visibility policy.
func RedactWikiMarkdown(markdown string, ctx RedactionContext) (string, bool) {
	primitives, _ := scanPrimitives(markdown, nil)
	if len(primitives) == 0 {
		return markdown, false
	}
	var out strings.Builder
	last := 0
	anon := 0
	redactedAny := false
	nextAnon := func() string {
		anon++
		return fmt.Sprintf("anon-%d", anon)
	}
	for _, p := range primitives {
		if p.Start < last || p.End <= p.Start || p.End > len(markdown) {
			continue
		}
		rendered, changed := renderPrimitive(markdown[p.Start:p.End], p, ctx, nextAnon)
		out.WriteString(markdown[last:p.Start])
		out.WriteString(rendered)
		last = p.End
		if changed {
			redactedAny = true
		}
	}
	out.WriteString(markdown[last:])
	return out.String(), redactedAny
}

func renderPrimitive(raw string, p ParsedPrimitive, ctx RedactionContext, nextAnon func() string) (string, bool) {
	switch p.Kind {
	case PrimitiveEntity:
		return renderEntity(raw, p, ctx, nextAnon)
	case PrimitiveObservation:
		return renderObservation(raw, p, ctx)
	case PrimitiveRelation:
		return renderRelation(raw, p, ctx, nextAnon)
	case PrimitiveClaim:
		return renderClaim(raw, p, ctx, nextAnon)
	default:
		return raw, false
	}
}

func renderEntity(raw string, p ParsedPrimitive, ctx RedactionContext, nextAnon func() string) (string, bool) {
	if canReadEntity(ctx, p.EntityID) {
		return raw, false
	}
	return fmt.Sprintf("[[opaque:%s|[无权查看]]]", nextAnon()), true
}

func renderObservation(raw string, p ParsedPrimitive, ctx RedactionContext) (string, bool) {
	if canReadObservation(ctx, p.ObservationID) {
		return raw, false
	}
	return "[[redacted_obs|[受限依据]]]", true
}

func renderRelation(raw string, p ParsedPrimitive, ctx RedactionContext, nextAnon func() string) (string, bool) {
	obsPart, obsChanged := relationObservationPart(p, ctx)
	phrase := phraseSuffix(raw, PrimitiveRelation)
	if canReadEntity(ctx, p.EntityID) {
		if !obsChanged {
			return raw, false
		}
		return buildRelation(p, p.EntityID, p.ClaimID, p.LinkID, obsPart, phrase), true
	}
	if p.LinkID != "" && canSeeActiveLink(ctx, p.LinkID) {
		return buildRelation(p, "opaque:"+p.LinkID, "", p.LinkID, obsPart, phrase), true
	}
	return buildRelation(p, "opaque:"+nextAnon(), "", "", obsPart, phrase), true
}

func relationObservationPart(p ParsedPrimitive, ctx RedactionContext) (string, bool) {
	if p.ObservationID == "" {
		return "", false
	}
	if canReadObservation(ctx, p.ObservationID) {
		return "@obs:" + p.ObservationID, false
	}
	return "@obs:redacted", true
}

func buildRelation(p ParsedPrimitive, target, claimID, linkID, obsPart, phrase string) string {
	var out strings.Builder
	out.WriteString("[[")
	if p.Negative {
		out.WriteByte('!')
	}
	out.WriteString("rel:")
	out.WriteString(p.Predicate)
	out.WriteString(string(p.Direction))
	out.WriteString(target)
	if claimID != "" {
		out.WriteString("#clm:")
		out.WriteString(claimID)
	}
	if linkID != "" {
		out.WriteString("#lnk:")
		out.WriteString(linkID)
	}
	out.WriteString(obsPart)
	out.WriteString(phrase)
	return out.String()
}

func renderClaim(raw string, p ParsedPrimitive, ctx RedactionContext, nextAnon func() string) (string, bool) {
	if !claimEntitiesReadable(p, ctx) {
		return fmt.Sprintf("[[redacted_claim:%s|[受限声明]]]", nextAnon()), true
	}
	if p.ObservationID == "" || canReadObservation(ctx, p.ObservationID) {
		return raw, false
	}
	var out strings.Builder
	out.WriteString(claimHead(raw))
	if p.ClaimID != "" {
		out.WriteString("#clm:")
		out.WriteString(p.ClaimID)
	}
	out.WriteString("@obs:redacted")
	out.WriteString(phraseSuffix(raw, PrimitiveClaim))
	return out.String(), true
}

func claimEntitiesReadable(p ParsedPrimitive, ctx RedactionContext) bool {
	if !canReadEntity(ctx, ctx.EntityID) {
		return false
	}
	for _, arg := range p.Args {
		if arg.Kind == PrimitiveArgEntity && !canReadEntity(ctx, arg.Value) {
			return false
		}
	}
	return true
}

func canReadEntity(ctx RedactionContext, id string) bool {
	return ctx.Policy != nil && ctx.Policy.CanReadEntity(id)
}

func canReadObservation(ctx RedactionContext, id string) bool {
	return ctx.Policy != nil && ctx.Policy.CanReadObservation(id)
}

func canSeeActiveLink(ctx RedactionContext, id string) bool {
	return ctx.Policy != nil && ctx.Policy.CanSeeActiveLink(id)
}

// ExtractHeadings builds a table of contents from already redacted Markdown.
func ExtractHeadings(markdown string) []Heading {
	fences := fencedRanges(markdown)
	counters := map[int]int{}
	var headings []Heading
	offset := 0
	for offset < len(markdown) {
		lineEnd := strings.IndexByte(markdown[offset:], '\n')
		line := markdown[offset:]
		next := len(markdown)
		if lineEnd >= 0 {
			line = markdown[offset : offset+lineEnd]
			next = offset + lineEnd + 1
		}
		line = strings.TrimSuffix(line, "\r")
		if level, text, ok := parseHeadingLine(line); ok && !inFenceRange(fences, offset) {
			counters[level]++
			headings = append(headings, Heading{
				Level: level,
				ID:    fmt.Sprintf("h%d-%d", level, counters[level]),
				Text:  renderDisplayText(text),
			})
		}
		offset = next
	}
	return headings
}

func inFenceRange(fences []fenceRange, offset int) bool {
	for _, f := range fences {
		if offset >= f.start && offset < f.end {
			return true
		}
	}
	return false
}

func parseHeadingLine(line string) (int, string, bool) {
	spaces := leadingSpaces(line)
	if spaces > 3 {
		return 0, "", false
	}
	rest := line[spaces:]
	level := 0
	for level < len(rest) && rest[level] == '#' {
		level++
	}
	if level < 1 || level > 6 {
		return 0, "", false
	}
	rest = rest[level:]
	if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		return 0, "", false
	}
	rest = strings.Trim(rest, " \t")
	trimmed := strings.TrimRight(rest, "#")
	if len(trimmed) < len(rest) && (trimmed == "" || strings.HasSuffix(trimmed, " ") || strings.HasSuffix(trimmed, "\t")) {
		rest = strings.TrimRight(trimmed, " \t")
	}
	return level, rest, true
}

func renderDisplayText(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '[' && i+1 < len(s) && s[i+1] == '[' {
			_, next, ok := scanToClosing(s, i+2, len(s), true)
			if ok {
				out.WriteString(primitiveDisplayText(s[i:next]))
				i = next
				continue
			}
		}
		out.WriteByte(s[i])
		i++
	}
	return strings.TrimSpace(out.String())
}

func primitiveDisplayText(raw string) string {
	if len(raw) < 4 {
		return raw
	}
	inner := raw[2 : len(raw)-2]
	inner = strings.TrimPrefix(inner, "!")
	keyword := inner
	if cut := strings.IndexAny(inner, ":|"); cut >= 0 {
		keyword = inner[:cut]
	}
	switch keyword {
	case "opaque":
		return placeholderAlias(inner, "[无权查看]")
	case "redacted_obs":
		return placeholderAlias(inner, "[受限依据]")
	case "redacted_claim":
		return placeholderAlias(inner, "[受限声明]")
	}
	prim, _, _, ok := parsePrimitiveAt(raw, 0, len(raw), nil, computeLineStarts(raw))
	if !ok {
		return placeholderAlias(inner, "")
	}
	switch prim.Kind {
	case PrimitiveEntity:
		if prim.Text != "" {
			return prim.Text
		}
		return prim.EntityID
	case PrimitiveRelation, PrimitiveClaim:
		if prim.Text != "" {
			return prim.Text
		}
		return prim.Predicate
	case PrimitiveObservation:
		if prim.Text != "" {
			return prim.Text
		}
		return prim.ObservationID
	default:
		return ""
	}
}

func placeholderAlias(inner, fallback string) string {
	pipe := findPipeOutsideQuotes(inner)
	if pipe < 0 {
		return fallback
	}
	alias := unescapeText(inner[pipe+1:])
	if alias == "" {
		return fallback
	}
	return alias
}
