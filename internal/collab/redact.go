package collab

import (
	"fmt"
	"sort"
	"strings"
)

// RedactWikiMarkdown renders primitive references according to the caller's visibility policy.
func RedactWikiMarkdown(markdown string, ctx RedactionContext) (string, bool) {
	layout := analyzeMarkdown(markdown)
	lineStarts := computeLineStarts(markdown)
	segments := make([]redactionSegment, 0, len(layout.blocks)+len(layout.fences))
	for _, block := range layout.blocks {
		segments = append(segments, redactionSegment{start: block.start, end: block.end})
	}
	for _, fence := range layout.fences {
		segments = append(segments, redactionSegment{start: fence.start, end: fence.end, fence: true})
	}
	sort.SliceStable(segments, func(i, j int) bool { return segments[i].start < segments[j].start })
	var out strings.Builder
	last := 0
	anon := 0
	redactedAny := false
	nextAnon := func() string {
		anon++
		return fmt.Sprintf("anon-%d", anon)
	}
	for _, segment := range segments {
		var replacement string
		var changed bool
		if segment.fence {
			replacement, changed = redactFence(markdown, segment.start, segment.end, ctx, lineStarts)
		} else {
			replacement, changed = redactBlock(markdown, segment.start, segment.end, ctx, nextAnon, lineStarts)
		}
		out.WriteString(markdown[last:segment.start])
		out.WriteString(replacement)
		last = segment.end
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

type redactionSegment struct {
	start int
	end   int
	fence bool
}

func redactFence(markdown string, start, end int, ctx RedactionContext, lineStarts []int) (string, bool) {
	var out strings.Builder
	last := start
	changed := false
	for i := start; i < end; {
		if markdown[i] == '[' && i+1 < end && markdown[i+1] == '[' {
			if prim, _, next, ok := parsePrimitiveAt(markdown, i, end, nil, lineStarts, true); ok && isStage7Kind(prim.Kind) {
				rendered, ch := redactStage7Primitive(markdown[i:next], ctx)
				if ch {
					out.WriteString(markdown[last:i])
					out.WriteString(rendered)
					last = next
					changed = true
				}
				i = next
				continue
			}
			if next, ok := stage7CapsuleSpanEnd(markdown, i, end); ok {
				rendered, ch := redactStage7Primitive(markdown[i:next], ctx)
				if ch {
					out.WriteString(markdown[last:i])
					out.WriteString(rendered)
					last = next
					changed = true
				}
				i = next
				continue
			}
		}
		i++
	}
	if !changed {
		return markdown[start:end], false
	}
	out.WriteString(markdown[last:end])
	return out.String(), true
}

func stage7CapsuleSpanEnd(markdown string, start, end int) (int, bool) {
	kind, _, _, ok := readPrimitiveKind(markdown, start+2, end)
	if !ok || !isStage7Kind(kind) {
		return 0, false
	}
	for i := start + 2; i+1 < end; i++ {
		switch markdown[i] {
		case '\\':
			i++
		case '\r', '\n':
			return 0, false
		case ']':
			if markdown[i+1] == ']' {
				return i + 2, true
			}
		}
	}
	return 0, false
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
	case PrimitiveTypeMeta, PrimitiveProp, PrimitiveProcessMeta, PrimitiveProcessBind,
		PrimitiveRole, PrimitiveState, PrimitiveTransition:
		return redactStage7Primitive(raw, ctx)
	default:
		return raw, false
	}
}

type redactionSlot struct {
	start int
	end   int
	rule  bool
}

type redactionSpan struct {
	start int
	end   int
}

func redactStage7Primitive(raw string, ctx RedactionContext) (string, bool) {
	kind, bodyStart, _, ok := readPrimitiveKind(raw, 2, len(raw))
	if !ok || !isStage7Kind(kind) || len(raw) < 4 {
		return raw, false
	}
	headEnd := len(raw) - 2
	if pipe := findUnescapedPipe(raw); pipe >= 0 && pipe < headEnd {
		headEnd = pipe
	}
	if bodyStart > headEnd {
		return raw, false
	}
	slots, ok := stage7RedactionSlots(kind, raw, bodyStart, headEnd)
	if !ok {
		return raw, false
	}
	denied := deniedRedactionSpans(raw, slots, ctx)
	if len(denied) == 0 {
		return raw, false
	}
	sort.Slice(denied, func(i, j int) bool { return denied[i].start < denied[j].start })
	var out strings.Builder
	last := 0
	for _, s := range denied {
		if s.start < last {
			continue
		}
		out.WriteString(raw[last:s.start])
		out.WriteString(redactedReference)
		last = s.end
	}
	out.WriteString(raw[last:])
	return out.String(), true
}

func stage7RedactionSlots(kind PrimitiveKind, raw string, bodyStart, headEnd int) ([]redactionSlot, bool) {
	switch kind {
	case PrimitiveTypeMeta, PrimitiveProcessMeta:
		return []redactionSlot{{start: bodyStart, end: headEnd}}, true
	case PrimitiveProp, PrimitiveRole:
		arrow := strings.Index(raw[bodyStart:headEnd], "->")
		if arrow < 0 {
			return nil, false
		}
		return []redactionSlot{{start: bodyStart + arrow + 2, end: headEnd}}, true
	case PrimitiveProcessBind:
		at := strings.IndexByte(raw[bodyStart:headEnd], '@')
		if at <= 0 {
			return nil, false
		}
		return []redactionSlot{{start: bodyStart, end: bodyStart + at}}, true
	case PrimitiveState:
		return nil, false
	case PrimitiveTransition:
		return transitionRedactionSlots(raw, bodyStart, headEnd)
	default:
		return nil, false
	}
}

func transitionRedactionSlots(raw string, bodyStart, headEnd int) ([]redactionSlot, bool) {
	on := strings.Index(raw[bodyStart:headEnd], "@on:")
	if on < 0 {
		return nil, false
	}
	eventStart := bodyStart + on + len("@on:")
	eventEnd := headEnd
	if hash := strings.IndexByte(raw[eventStart:headEnd], '#'); hash >= 0 {
		eventEnd = eventStart + hash
	}
	slots := []redactionSlot{{start: eventStart, end: eventEnd}}
	if guard := strings.Index(raw[bodyStart:headEnd], "#guard:"); guard >= 0 {
		guardStart := bodyStart + guard + len("#guard:")
		if guardStart <= headEnd {
			slots = append(slots, redactionSlot{start: guardStart, end: headEnd, rule: true})
		}
	}
	return slots, true
}

func deniedRedactionSpans(raw string, slots []redactionSlot, ctx RedactionContext) []redactionSpan {
	var denied []redactionSpan
	for _, s := range slots {
		if s.end <= s.start || s.end > len(raw) {
			continue
		}
		value := raw[s.start:s.end]
		if value == redactedReference {
			continue
		}
		readable := canReadEntity(ctx, value)
		if s.rule {
			readable = canReadRule(ctx, value)
		}
		if !readable {
			denied = append(denied, redactionSpan{start: s.start, end: s.end})
		}
	}
	return denied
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

func canReadRule(ctx RedactionContext, predicate string) bool {
	if ctx.Policy == nil {
		return false
	}
	policy, ok := ctx.Policy.(RuleRedactionPolicy)
	return ok && policy.CanReadRule(predicate)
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
		content := state.content(markdown, line.contentEnd)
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
		nextContent := nextState.content(markdown, lines[j].contentEnd)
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
	case PrimitiveTypeMeta, PrimitiveProcessMeta:
		if prim.Text != "" {
			return prim.Text
		}
		return prim.EntityID
	case PrimitiveProp, PrimitiveRole, PrimitiveState, PrimitiveTransition:
		if prim.Text != "" {
			return prim.Text
		}
		return prim.Predicate
	case PrimitiveProcessBind:
		if prim.Text != "" {
			return prim.Text
		}
		return prim.EntityID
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
