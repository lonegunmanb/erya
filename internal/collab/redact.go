package collab

import (
	"fmt"
	"strings"
)

// RedactWikiMarkdown renders primitive references according to the caller's visibility policy.
func RedactWikiMarkdown(markdown string, ctx RedactionContext) (string, bool) {
	layout := analyzeMarkdown(markdown)
	lineStarts := computeLineStarts(markdown)
	var out strings.Builder
	last := 0
	anon := 0
	redactedAny := false
	nextAnon := func() string {
		anon++
		return fmt.Sprintf("anon-%d", anon)
	}
	for _, block := range layout.blocks {
		redactedBlock, changed := redactBlock(markdown, block.start, block.end, ctx, nextAnon, lineStarts)
		out.WriteString(markdown[last:block.start])
		out.WriteString(redactedBlock)
		last = block.end
		if changed {
			redactedAny = true
		}
	}
	if !redactedAny {
		return markdown, false
	}
	out.WriteString(markdown[last:])
	return out.String(), true
}

func redactBlock(markdown string, start, end int, ctx RedactionContext, nextAnon func() string, lineStarts []int) (string, bool) {
	var out strings.Builder
	last := start
	changed := false
	for i := start; i < end; {
		switch {
		case markdown[i] == '\\':
			i = skipEscape(markdown, i, end)
		case markdown[i] == '`':
			i = skipInlineCode(markdown, i, end)
		case markdown[i] == '[' && i+1 < end && markdown[i+1] == '[':
			prim, _, next, ok := parsePrimitiveAt(markdown, i, end, nil, lineStarts, true)
			if ok {
				rendered, ch := renderPrimitive(markdown[i:next], prim, ctx, nextAnon)
				if ch {
					out.WriteString(markdown[last:i])
					out.WriteString(rendered)
					last = next
					changed = true
				}
				i = next
				continue
			}
			spanEnd := malformedSpanEnd(markdown, i, end, lineStarts)
			out.WriteString(markdown[last:i])
			out.WriteString(malformedPlaceholder(markdown[i:spanEnd], nextAnon))
			last = spanEnd
			changed = true
			i = spanEnd
		default:
			i++
		}
	}
	if !changed {
		return markdown[start:end], false
	}
	out.WriteString(markdown[last:end])
	return out.String(), true
}

func malformedSpanEnd(markdown string, start, end int, lineStarts []int) int {
	endpoint := end
	for i := start + 2; i+1 < end; i++ {
		if markdown[i] == '\\' {
			i++
			continue
		}
		if markdown[i] == ']' && markdown[i+1] == ']' {
			endpoint = i + 2
			break
		}
	}
	if kind, next, _, ok := readPrimitiveKind(markdown, start+2, end); ok {
		if _, kindEnd, ok := scanToClosing(markdown, next, end, kind == PrimitiveClaim); ok && kindEnd > endpoint {
			endpoint = kindEnd
		}
	}
	for j := start + 2; j+1 < endpoint; j++ {
		if markdown[j] == '\\' {
			j++
			continue
		}
		if markdown[j] == '[' && markdown[j+1] == '[' {
			if _, _, next, ok := parsePrimitiveAt(markdown, j, end, nil, lineStarts, true); ok && next <= end {
				return next
			}
		}
	}
	return endpoint
}

func malformedPlaceholder(raw string, nextAnon func() string) string {
	inner := strings.TrimPrefix(raw, "[[")
	inner = strings.TrimPrefix(inner, "!")
	keyword := inner
	if cut := strings.IndexAny(inner, ":|] \t\r\n"); cut >= 0 {
		keyword = inner[:cut]
	}
	switch keyword {
	case "obs":
		return "[[redacted_obs|[受限依据]]]"
	case "claim":
		return fmt.Sprintf("[[redacted_claim:%s|[受限声明]]]", nextAnon())
	default:
		return fmt.Sprintf("[[opaque:%s|[无权查看]]]", nextAnon())
	}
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
	phrase := phraseSuffix(raw, PrimitiveRelation)
	if canReadEntity(ctx, p.EntityID) {
		obsPart, obsChanged := relationObservationPart(p, ctx)
		if !obsChanged {
			return raw, false
		}
		return buildRelation(p, p.EntityID, p.ClaimID, p.LinkID, obsPart, phrase), true
	}
	obsPart := ""
	if p.ObservationID != "" {
		obsPart = "@obs:redacted"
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
	layout := analyzeMarkdown(markdown)
	lines := splitLines(markdown)
	counters := map[int]int{}
	var headings []Heading
	add := func(level int, text string) {
		counters[level]++
		headings = append(headings, Heading{
			Level: level,
			ID:    fmt.Sprintf("h%d-%d", level, counters[level]),
			Text:  renderDisplayText(text),
		})
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if inFenceRange(layout.fences, line.start) {
			continue
		}
		state := layout.lines[i]
		if state.blank {
			continue
		}
		content := markdown[state.contentStart:line.contentEnd]
		if level, text, ok := parseHeadingLine(content); ok {
			add(level, text)
			continue
		}
		if isThematicBreak(content) || isSetextUnderline(content) {
			continue
		}
		if level, text, last, ok := collectSetextHeading(markdown, lines, layout, i, content); ok {
			add(level, text)
			i = last
		}
	}
	return headings
}

func collectSetextHeading(markdown string, lines []sourceLine, layout markdownLayout, start int, first string) (int, string, int, bool) {
	parts := []string{first}
	state := layout.lines[start]
	for j := start + 1; j < len(lines); j++ {
		if inFenceRange(layout.fences, lines[j].start) {
			break
		}
		nextState := layout.lines[j]
		if nextState.blank || !sameContainers(nextState.containers, state.containers) {
			break
		}
		nextContent := markdown[nextState.contentStart:lines[j].contentEnd]
		if isSetextUnderline(nextContent) {
			level := 1
			if strings.HasPrefix(strings.TrimLeft(nextContent, " \t"), "-") {
				level = 2
			}
			return level, strings.Join(parts, "\n"), j, true
		}
		if isThematicBreak(nextContent) || nextState.listStart {
			break
		}
		if _, _, ok := parseHeadingLine(nextContent); ok {
			break
		}
		parts = append(parts, nextContent)
	}
	return 0, "", start, false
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
	lineStarts := computeLineStarts(s)
	for i := 0; i < len(s); {
		c := s[i]
		if c == '\r' || c == '\n' {
			out.WriteByte(' ')
			if c == '\r' && i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
			i++
			continue
		}
		if c == '\\' && i+1 < len(s) && isASCIIPunctuation(s[i+1]) {
			out.WriteByte(s[i+1])
			i += 2
			continue
		}
		if c == '`' {
			n := backtickRun(s, i, len(s))
			if closeStart := findBacktickRun(s, i+n, len(s), n); closeStart >= 0 {
				out.WriteString(collapseLineBreaks(s[i+n : closeStart]))
				i = closeStart + n
				continue
			}
			out.WriteString(s[i : i+n])
			i += n
			continue
		}
		if c == '[' && i+1 < len(s) && s[i+1] == '[' {
			if prim, _, next, ok := parsePrimitiveAt(s, i, len(s), nil, lineStarts, true); ok {
				out.WriteString(parsedPrimitiveDisplay(prim))
				i = next
				continue
			}
			if display, next, ok := placeholderDisplay(s, i); ok {
				out.WriteString(display)
				i = next
				continue
			}
		}
		out.WriteByte(c)
		i++
	}
	return strings.TrimSpace(out.String())
}

func isASCIIPunctuation(b byte) bool {
	return (b >= '!' && b <= '/') || (b >= ':' && b <= '@') || (b >= '[' && b <= '`') || (b >= '{' && b <= '~')
}

func collapseLineBreaks(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\r' || s[i] == '\n' {
			out.WriteByte(' ')
			if s[i] == '\r' && i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
			continue
		}
		out.WriteByte(s[i])
	}
	return out.String()
}

func placeholderDisplay(s string, i int) (string, int, bool) {
	bodyEnd, end, ok := scanToClosing(s, i+2, len(s), false)
	if !ok {
		return "", 0, false
	}
	inner := s[i+2 : bodyEnd]
	switch {
	case strings.HasPrefix(inner, "opaque:"):
		return placeholderAlias(inner, "[无权查看]"), end, true
	case inner == "redacted_obs" || strings.HasPrefix(inner, "redacted_obs|"):
		return placeholderAlias(inner, "[受限依据]"), end, true
	case strings.HasPrefix(inner, "redacted_claim:"):
		return placeholderAlias(inner, "[受限声明]"), end, true
	default:
		return "", 0, false
	}
}

func parsedPrimitiveDisplay(prim ParsedPrimitive) string {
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
