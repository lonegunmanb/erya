package collab

import (
	"errors"
	"sort"
	"strings"
	"unicode/utf8"
)

const validationCodeInvalidWikiSyntax = "INVALID_WIKI_SYNTAX"

// StructuralReference holds the parsed target of a type, property, or process
// declaration. Name is set for prop and Version for process_bind.
type StructuralReference struct {
	TargetID string `json:"target_id"`
	Name     string `json:"name,omitempty"`
	Version  uint64 `json:"version,omitempty"`
}

// StructuralReference returns the decoded structural payload from the AST,
// without consulting the source. The test scaffold has no Stage 7 payloads yet.
func (ParsedPrimitive) StructuralReference() (StructuralReference, bool) {
	return StructuralReference{}, false
}

// ParseWikiMarkdown scans the four collaboration primitives and reports syntax diagnostics.
func ParseWikiMarkdown(markdown string, arity func(predicate string) (int, bool)) ([]ParsedPrimitive, []ValidationError) {
	return scanPrimitives(markdown, arity, true)
}

// BackfillWikiMarkdown writes assigned IDs into the parsed source spans while preserving the other Markdown bytes.
func BackfillWikiMarkdown(markdown string, primitives []ParsedPrimitive) (string, error) {
	ordered := make([]ParsedPrimitive, len(primitives))
	copy(ordered, primitives)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Start < ordered[j].Start })
	var out strings.Builder
	last := 0
	for _, p := range ordered {
		if p.Start < last || p.End <= p.Start || p.End > len(markdown) {
			return "", errors.New("collab: invalid primitive span for backfill")
		}
		replacement, err := backfillPrimitive(markdown[p.Start:p.End], p)
		if err != nil {
			return "", err
		}
		out.WriteString(markdown[last:p.Start])
		out.WriteString(replacement)
		last = p.End
	}
	out.WriteString(markdown[last:])
	return out.String(), nil
}

func backfillPrimitive(raw string, p ParsedPrimitive) (string, error) {
	switch p.Kind {
	case PrimitiveEntity, PrimitiveObservation:
		return raw, nil
	case PrimitiveRelation:
		return backfillRelation(raw, p), nil
	case PrimitiveClaim:
		return backfillClaim(raw, p), nil
	default:
		return "", errors.New("collab: unsupported primitive kind for backfill")
	}
}

func backfillRelation(raw string, p ParsedPrimitive) string {
	var out strings.Builder
	out.WriteString("[[")
	if p.Negative {
		out.WriteByte('!')
	}
	out.WriteString("rel:")
	out.WriteString(p.Predicate)
	out.WriteString(string(p.Direction))
	out.WriteString(p.EntityID)
	if p.ClaimID != "" {
		out.WriteString("#clm:")
		out.WriteString(p.ClaimID)
	}
	if p.LinkID != "" {
		out.WriteString("#lnk:")
		out.WriteString(p.LinkID)
	}
	if p.ObservationID != "" {
		out.WriteString("@obs:")
		out.WriteString(p.ObservationID)
	}
	out.WriteString(phraseSuffix(raw, PrimitiveRelation))
	return out.String()
}

func backfillClaim(raw string, p ParsedPrimitive) string {
	var out strings.Builder
	out.WriteString(claimHead(raw))
	if p.ClaimID != "" {
		out.WriteString("#clm:")
		out.WriteString(p.ClaimID)
	}
	if p.ObservationID != "" {
		out.WriteString("@obs:")
		out.WriteString(p.ObservationID)
	}
	out.WriteString(phraseSuffix(raw, PrimitiveClaim))
	return out.String()
}

func phraseSuffix(raw string, kind PrimitiveKind) string {
	var pipe int
	if kind == PrimitiveClaim {
		pipe = findClaimPipe(raw)
	} else {
		pipe = findUnescapedPipe(raw)
	}
	if pipe >= 0 {
		return raw[pipe:]
	}
	return "]]"
}

func claimHead(raw string) string {
	idx := strings.Index(raw, "claim:")
	if idx < 0 {
		return raw
	}
	pos := idx + len("claim:")
	for pos < len(raw) && isIDChar(raw[pos]) {
		pos++
	}
	if pos < len(raw) && raw[pos] == '(' {
		if closeIdx, ok := findMatchingParen(raw[pos:]); ok {
			return raw[:pos+closeIdx+1]
		}
	}
	return raw[:pos]
}

type fenceRange struct {
	start int
	end   int
}

type inlineBlock struct {
	start int
	end   int
}

type markdownLayout struct {
	fences []fenceRange
	blocks []inlineBlock
	lines  []lineContainer
}

type wikiScanner struct {
	markdown    string
	arity       func(string) (int, bool)
	primitives  []ParsedPrimitive
	diagnostics []ValidationError
	lineStarts  []int
}

func scanPrimitives(markdown string, arity func(string) (int, bool), strict bool) ([]ParsedPrimitive, []ValidationError) {
	sc := &wikiScanner{markdown: markdown, arity: arity, lineStarts: computeLineStarts(markdown)}
	sc.scan(strict)
	return sc.primitives, sc.diagnostics
}

func (s *wikiScanner) scan(strict bool) {
	layout := analyzeMarkdown(s.markdown)
	for _, block := range layout.blocks {
		if !s.scanSegment(block.start, block.end, strict) {
			return
		}
	}
}

func (s *wikiScanner) scanSegment(start, end int, strict bool) bool {
	for i := start; i < end; {
		switch {
		case s.markdown[i] == '\\':
			i = skipEscape(s.markdown, i, end)
		case s.markdown[i] == '`':
			i = skipInlineCode(s.markdown, i, end)
		case s.markdown[i] == '[' && i+1 < end && s.markdown[i+1] == '[':
			prim, msg, next, ok := parsePrimitiveAt(s.markdown, i, end, s.arity, s.lineStarts, !strict)
			if !ok {
				s.addDiagnostic(i, msg)
				return false
			}
			s.primitives = append(s.primitives, prim)
			i = next
		default:
			i++
		}
	}
	return true
}

func (s *wikiScanner) addDiagnostic(pos int, message string) {
	line, col := lineCol(s.markdown, s.lineStarts, pos)
	s.diagnostics = append(s.diagnostics, ValidationError{
		Line: line, Col: col, Code: validationCodeInvalidWikiSyntax, Message: message,
	})
}

func computeLineStarts(markdown string) []int {
	starts := []int{0}
	for i := 0; i < len(markdown); i++ {
		switch markdown[i] {
		case '\r':
			if i+1 < len(markdown) && markdown[i+1] == '\n' {
				i++
			}
			starts = append(starts, i+1)
		case '\n':
			starts = append(starts, i+1)
		}
	}
	return starts
}

func lineCol(markdown string, starts []int, pos int) (int, int) {
	idx := sort.Search(len(starts), func(i int) bool { return starts[i] > pos }) - 1
	if idx < 0 {
		idx = 0
	}
	if pos > len(markdown) {
		pos = len(markdown)
	}
	if pos < starts[idx] {
		pos = starts[idx]
	}
	return idx + 1, utf8.RuneCountInString(markdown[starts[idx]:pos]) + 1
}

func skipEscape(s string, i, end int) int {
	n := 0
	for i+n < end && s[i+n] == '\\' {
		n++
	}
	next := i + n
	if next >= end {
		return end
	}
	if n%2 == 1 {
		if s[next] == '`' {
			return next + 1
		}
		if s[next] == '[' && next+1 < end && s[next+1] == '[' {
			return next + 2
		}
	}
	return next
}

func skipInlineCode(s string, i, end int) int {
	n := backtickRun(s, i, end)
	closeStart := findBacktickRun(s, i+n, end, n)
	if closeStart < 0 {
		return i + n
	}
	return closeStart + n
}

func backtickRun(s string, i, end int) int {
	n := 0
	for i+n < end && s[i+n] == '`' {
		n++
	}
	return n
}

func findBacktickRun(s string, i, end, want int) int {
	for i < end {
		if s[i] != '`' {
			i++
			continue
		}
		n := backtickRun(s, i, end)
		if n == want {
			return i
		}
		i += n
	}
	return -1
}

type sourceLine struct {
	start      int
	contentEnd int
	next       int
}

type containerKind byte

const (
	containerQuote containerKind = '>'
	containerList  containerKind = '-'
)

type containerMarker struct {
	kind   containerKind
	indent int
}

type lineContainer struct {
	containers   []containerMarker
	contentStart int
	blank        bool
	listStart    bool
}

type activeFenceState struct {
	start      int
	containers []containerMarker
	char       byte
	length     int
}

func analyzeMarkdown(markdown string) markdownLayout {
	lines := splitLines(markdown)
	states, fences := analyzeContainersAndFences(markdown, lines)
	return markdownLayout{
		fences: fences,
		blocks: buildInlineBlocks(markdown, lines, states, fences),
		lines:  states,
	}
}

func splitLines(markdown string) []sourceLine {
	var lines []sourceLine
	for pos := 0; pos < len(markdown); {
		i := pos
		for i < len(markdown) && markdown[i] != '\n' && markdown[i] != '\r' {
			i++
		}
		next := i
		if i < len(markdown) {
			if markdown[i] == '\r' && i+1 < len(markdown) && markdown[i+1] == '\n' {
				next = i + 2
			} else {
				next = i + 1
			}
		}
		lines = append(lines, sourceLine{start: pos, contentEnd: i, next: next})
		pos = next
	}
	return lines
}

func matchQuoteMarker(s string, pos, end int) (int, bool) {
	q := pos
	spaces := 0
	for q < end && s[q] == ' ' && spaces < 4 {
		q++
		spaces++
	}
	if spaces > 3 || q >= end || s[q] != '>' {
		return pos, false
	}
	q++
	if q < end && (s[q] == ' ' || s[q] == '\t') {
		q++
	}
	return q, true
}

func matchActiveContainers(markdown string, line sourceLine, active []containerMarker) (int, int, bool) {
	rawBlank := strings.Trim(markdown[line.start:line.contentEnd], " \t") == ""
	pos := line.start
	matched := 0
	for _, marker := range active {
		if marker.kind == containerList {
			if rawBlank {
				matched++
				continue
			}
			spaces := 0
			for pos+spaces < line.contentEnd && markdown[pos+spaces] == ' ' {
				spaces++
			}
			if spaces < marker.indent {
				break
			}
			pos += marker.indent
			matched++
			continue
		}
		next, ok := matchQuoteMarker(markdown, pos, line.contentEnd)
		if !ok {
			break
		}
		pos = next
		matched++
	}
	return pos, matched, rawBlank
}

func parseNewContainers(markdown string, line sourceLine, pos int) ([]containerMarker, int, bool) {
	var containers []containerMarker
	listStarted := false
	for pos < line.contentEnd {
		if isThematicBreak(markdown[pos:line.contentEnd]) {
			break
		}
		if next, ok := matchQuoteMarker(markdown, pos, line.contentEnd); ok {
			containers = append(containers, containerMarker{kind: containerQuote})
			pos = next
			continue
		}
		if ok, listContent := detectListMarker(markdown, pos, line.contentEnd); ok {
			indent := listContent - pos
			if indent <= 0 {
				break
			}
			containers = append(containers, containerMarker{kind: containerList, indent: indent})
			pos = listContent
			listStarted = true
			continue
		}
		break
	}
	return containers, pos, listStarted
}

func parseLineState(markdown string, line sourceLine, tracker []containerMarker) (lineContainer, []containerMarker) {
	pos, matched, rawBlank := matchActiveContainers(markdown, line, tracker)
	base := append([]containerMarker(nil), tracker[:matched]...)
	if rawBlank {
		return lineContainer{containers: base, contentStart: line.contentEnd, blank: true}, base
	}
	newContainers, contentStart, listStarted := parseNewContainers(markdown, line, pos)
	base = append(base, newContainers...)
	blank := strings.Trim(markdown[contentStart:line.contentEnd], " \t") == ""
	state := lineContainer{
		containers:   append([]containerMarker(nil), base...),
		contentStart: contentStart,
		blank:        blank,
		listStart:    listStarted,
	}
	return state, append([]containerMarker(nil), base...)
}

func analyzeContainersAndFences(markdown string, lines []sourceLine) ([]lineContainer, []fenceRange) {
	states := make([]lineContainer, len(lines))
	var fences []fenceRange
	var tracker []containerMarker
	var active *activeFenceState
	for idx, line := range lines {
		if active != nil {
			pos, matched, rawBlank := matchActiveContainers(markdown, line, active.containers)
			if matched == len(active.containers) {
				tail := markdown[pos:line.contentEnd]
				blank := rawBlank || strings.Trim(tail, " \t") == ""
				containers := append([]containerMarker(nil), active.containers...)
				state := lineContainer{containers: containers, contentStart: pos, blank: blank}
				states[idx] = state
				tracker = append([]containerMarker(nil), containers...)
				if blank {
					continue
				}
				if isClosingFence(tail, active.char, active.length) {
					end := min(line.next, len(markdown))
					fences = append(fences, fenceRange{start: active.start, end: end})
					active = nil
				}
				continue
			}
			fences = append(fences, fenceRange{start: active.start, end: line.start})
			tracker = append([]containerMarker(nil), active.containers...)
			active = nil
		}
		state, newTracker := parseLineState(markdown, line, tracker)
		states[idx] = state
		tracker = newTracker
		if state.blank {
			continue
		}
		content := markdown[state.contentStart:line.contentEnd]
		if ch, n, ok := openingFence(content); ok {
			active = &activeFenceState{
				start:      line.start,
				containers: append([]containerMarker(nil), state.containers...),
				char:       ch,
				length:     n,
			}
		}
	}
	if active != nil {
		fences = append(fences, fenceRange{start: active.start, end: len(markdown)})
	}
	return states, fences
}

func detectListMarker(s string, start, end int) (bool, int) {
	i := start
	spaces := 0
	for i < end && s[i] == ' ' && spaces < 4 {
		i++
		spaces++
	}
	if spaces > 3 || i >= end {
		return false, 0
	}
	markerEnd := -1
	switch s[i] {
	case '-', '*', '+':
		markerEnd = i + 1
	default:
		if s[i] >= '0' && s[i] <= '9' {
			j := i
			for j < end && s[j] >= '0' && s[j] <= '9' && j-i < 9 {
				j++
			}
			if j < end && (s[j] == '.' || s[j] == ')') && j-i <= 9 {
				markerEnd = j + 1
			}
		}
	}
	if markerEnd < 0 {
		return false, 0
	}
	if markerEnd < end && s[markerEnd] != ' ' && s[markerEnd] != '\t' {
		return false, 0
	}
	if markerEnd >= end {
		return true, markerEnd
	}
	j := markerEnd
	count := 0
	for j < end && (s[j] == ' ' || s[j] == '\t') && count < 5 {
		j++
		count++
	}
	if count == 0 {
		return false, 0
	}
	if count > 4 {
		return true, markerEnd + 1
	}
	return true, j
}

func sameContainers(a, b []containerMarker) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func canLazyQuoteContinuation(open, cur []containerMarker) bool {
	if len(cur) >= len(open) {
		return false
	}
	for i := range cur {
		if cur[i] != open[i] {
			return false
		}
	}
	for _, marker := range open[len(cur):] {
		if marker.kind != containerQuote {
			return false
		}
	}
	return true
}

func isThematicBreak(line string) bool {
	spaces := leadingSpaces(line)
	if spaces > 3 {
		return false
	}
	rest := strings.TrimRight(line[spaces:], " \t")
	if len(rest) < 3 {
		return false
	}
	marker := byte(0)
	count := 0
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if c == ' ' || c == '\t' {
			continue
		}
		if c != '*' && c != '_' && c != '-' {
			return false
		}
		if marker == 0 {
			marker = c
		} else if c != marker {
			return false
		}
		count++
	}
	return count >= 3
}

func buildInlineBlocks(markdown string, lines []sourceLine, states []lineContainer, fences []fenceRange) []inlineBlock {
	var blocks []inlineBlock
	open := false
	curStart, curEnd := 0, 0
	var curContainers []containerMarker
	closeBlock := func() {
		if open && curEnd > curStart {
			blocks = append(blocks, inlineBlock{start: curStart, end: curEnd})
		}
		open = false
		curContainers = nil
	}
	fenceIdx := 0
	for idx, line := range lines {
		for fenceIdx < len(fences) && fences[fenceIdx].end <= line.start {
			fenceIdx++
		}
		if fenceIdx < len(fences) && line.start >= fences[fenceIdx].start && line.start < fences[fenceIdx].end {
			closeBlock()
			continue
		}
		state := states[idx]
		content := markdown[state.contentStart:line.contentEnd]
		if state.blank || strings.Trim(content, " \t") == "" {
			closeBlock()
			continue
		}
		if _, _, isHeading := parseHeadingLine(content); isHeading {
			closeBlock()
			blocks = append(blocks, inlineBlock{start: line.start, end: line.contentEnd})
			continue
		}
		if isThematicBreak(content) || isSetextUnderline(content) {
			closeBlock()
			continue
		}
		if state.listStart {
			closeBlock()
		}
		if open && !sameContainers(curContainers, state.containers) {
			if !state.listStart && canLazyQuoteContinuation(curContainers, state.containers) {
				curEnd = line.contentEnd
				continue
			}
			closeBlock()
		}
		if !open {
			curStart, curEnd = line.start, line.contentEnd
			curContainers = append([]containerMarker(nil), state.containers...)
			open = true
		} else {
			curEnd = line.contentEnd
		}
	}
	closeBlock()
	return blocks
}

func isSetextUnderline(line string) bool {
	spaces := leadingSpaces(line)
	if spaces > 3 {
		return false
	}
	rest := strings.TrimRight(line[spaces:], " \t")
	if rest == "" || (rest[0] != '=' && rest[0] != '-') {
		return false
	}
	for i := 1; i < len(rest); i++ {
		if rest[i] != rest[0] {
			return false
		}
	}
	return true
}

func openingFence(line string) (byte, int, bool) {
	spaces := leadingSpaces(line)
	if spaces > 3 {
		return 0, 0, false
	}
	rest := line[spaces:]
	if len(rest) < 3 || (rest[0] != '`' && rest[0] != '~') {
		return 0, 0, false
	}
	ch := rest[0]
	n := 0
	for n < len(rest) && rest[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	if ch == '`' && strings.IndexByte(rest[n:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, n, true
}

func isClosingFence(line string, ch byte, minLen int) bool {
	spaces := leadingSpaces(line)
	if spaces > 3 {
		return false
	}
	rest := line[spaces:]
	n := 0
	for n < len(rest) && rest[n] == ch {
		n++
	}
	if n < minLen {
		return false
	}
	return strings.Trim(rest[n:], " \t") == ""
}

func leadingSpaces(line string) int {
	n := 0
	for n < len(line) && line[n] == ' ' {
		n++
	}
	return n
}

func parsePrimitiveAt(markdown string, start, limit int, arity func(string) (int, bool), lineStarts []int, lexical bool) (ParsedPrimitive, string, int, bool) {
	pos := start + 2
	negative := false
	if pos < limit && markdown[pos] == '!' {
		negative = true
		pos++
	}
	kind, next, msg, ok := readPrimitiveKind(markdown, pos, limit)
	if !ok {
		return ParsedPrimitive{}, msg, 0, false
	}
	if negative && kind != PrimitiveRelation && kind != PrimitiveClaim {
		return ParsedPrimitive{}, "negative marker is only valid for rel and claim", 0, false
	}
	bodyEnd, end, ok := scanToClosing(markdown, next, limit, kind == PrimitiveClaim)
	if !ok {
		return ParsedPrimitive{}, "unclosed wiki primitive", 0, false
	}
	prim, msg, ok := parsePrimitiveBody(kind, markdown[next:bodyEnd], arity, lexical)
	if !ok {
		return ParsedPrimitive{}, msg, 0, false
	}
	prim.Kind = kind
	prim.Start, prim.End = start, end
	prim.Line, prim.Col = lineCol(markdown, lineStarts, start)
	prim.Negative = negative
	return prim, "", end, true
}

func readPrimitiveKind(markdown string, pos, limit int) (PrimitiveKind, int, string, bool) {
	start := pos
	for pos < limit && markdown[pos] != ':' && markdown[pos] != ']' && markdown[pos] != '|' && markdown[pos] != '\n' {
		pos++
	}
	if pos >= limit || markdown[pos] != ':' {
		return "", 0, "wiki primitive is missing its kind separator", false
	}
	switch markdown[start:pos] {
	case string(PrimitiveEntity):
		return PrimitiveEntity, pos + 1, "", true
	case string(PrimitiveRelation):
		return PrimitiveRelation, pos + 1, "", true
	case string(PrimitiveClaim):
		return PrimitiveClaim, pos + 1, "", true
	case string(PrimitiveObservation):
		return PrimitiveObservation, pos + 1, "", true
	default:
		return "", 0, "unknown or forged wiki primitive kind", false
	}
}

type closingScanState struct {
	inQuote  bool
	inArgs   bool
	seenPipe bool
	depth    int
}

func (st *closingScanState) consumeClaim(c byte, claim bool) bool {
	if !claim || st.seenPipe {
		return false
	}
	if !st.inArgs {
		switch c {
		case '(':
			st.inArgs, st.depth = true, 1
			return true
		case '|':
			st.seenPipe = true
			return true
		default:
			return false
		}
	}
	if st.inQuote {
		if c == '"' {
			st.inQuote = false
		}
		return true
	}
	switch c {
	case '"':
		st.inQuote = true
		return true
	case '(':
		st.depth++
		return true
	case ')':
		st.depth--
		if st.depth == 0 {
			st.inArgs = false
		}
		return true
	default:
		return false
	}
}

func scanToClosing(s string, i, limit int, claim bool) (int, int, bool) {
	var state closingScanState
	for j := i; j < limit; j++ {
		c := s[j]
		if c == '\\' {
			if j+1 < limit {
				j++
			}
			continue
		}
		if state.consumeClaim(c, claim) {
			continue
		}
		if !state.inQuote && c == ']' && j+1 < limit && s[j+1] == ']' {
			return j, j + 2, true
		}
	}
	return 0, 0, false
}
func parsePrimitiveBody(kind PrimitiveKind, body string, arity func(string) (int, bool), lexical bool) (ParsedPrimitive, string, bool) {
	switch kind {
	case PrimitiveEntity:
		return parseEntityBody(body)
	case PrimitiveObservation:
		return parseObservationBody(body)
	case PrimitiveRelation:
		return parseRelationBody(body)
	case PrimitiveClaim:
		return parseClaimBody(body, arity, lexical)
	default:
		return ParsedPrimitive{}, "unknown wiki primitive kind", false
	}
}

func parseEntityBody(body string) (ParsedPrimitive, string, bool) {
	pipe := findUnescapedPipe(body)
	idPart, textPart := body, ""
	if pipe >= 0 {
		idPart, textPart = body[:pipe], body[pipe+1:]
	}
	if !validEntityID(idPart) {
		return ParsedPrimitive{}, "invalid entity ID", false
	}
	return ParsedPrimitive{EntityID: idPart, Text: unescapeText(textPart)}, "", true
}

func parseObservationBody(body string) (ParsedPrimitive, string, bool) {
	pipe := findUnescapedPipe(body)
	idPart, textPart := body, ""
	if pipe >= 0 {
		idPart, textPart = body[:pipe], body[pipe+1:]
	}
	if !validID(idPart) {
		return ParsedPrimitive{}, "invalid observation ID", false
	}
	return ParsedPrimitive{ObservationID: idPart, Text: unescapeText(textPart)}, "", true
}

func parseRelationBody(body string) (ParsedPrimitive, string, bool) {
	pipe := findUnescapedPipe(body)
	head, phraseRaw := body, ""
	if pipe >= 0 {
		head, phraseRaw = body[:pipe], body[pipe+1:]
	}
	pred, dir, rest, ok := splitRelationHead(head)
	if !ok {
		return ParsedPrimitive{}, "invalid relation syntax", false
	}
	entityID, bindings := splitEntityBindings(rest)
	if !validEntityID(entityID) {
		return ParsedPrimitive{}, "invalid relation target entity ID", false
	}
	prim := ParsedPrimitive{Predicate: pred, Direction: dir, EntityID: entityID, Text: unescapeText(phraseRaw)}
	if msg, ok := parseRelationBindings(bindings, &prim); !ok {
		return ParsedPrimitive{}, msg, false
	}
	return prim, "", true
}

func splitRelationHead(head string) (string, RelationDirection, string, bool) {
	outIdx := strings.Index(head, "->")
	inIdx := strings.Index(head, "<-")
	idx := -1
	if outIdx >= 0 && (inIdx < 0 || outIdx < inIdx) {
		idx = outIdx
	} else if inIdx >= 0 {
		idx = inIdx
	}
	if idx < 0 {
		return "", "", "", false
	}
	pred := head[:idx]
	if !validID(pred) {
		return "", "", "", false
	}
	dir := RelationDirection(head[idx : idx+2])
	return pred, dir, head[idx+2:], true
}

func splitEntityBindings(rest string) (string, string) {
	cut := strings.IndexAny(rest, "#@")
	if cut < 0 {
		return rest, ""
	}
	return rest[:cut], rest[cut:]
}

func parseRelationBindings(bindings string, prim *ParsedPrimitive) (string, bool) {
	lastRank := -1
	for len(bindings) > 0 {
		kind, rest, ok := readBindingPrefix(bindings)
		if !ok {
			return "invalid relation binding", false
		}
		rank := 0
		switch kind {
		case "#clm:":
			rank = 0
		case "#lnk:":
			rank = 1
		case "@obs:":
			rank = 2
		}
		if rank < lastRank {
			return "relation bindings must appear in #clm, #lnk, @obs order", false
		}
		value, tail := splitBindingValue(rest)
		if !validID(value) {
			return "invalid relation binding ID", false
		}
		switch kind {
		case "#clm:":
			if prim.ClaimID != "" {
				return "duplicate claim binding", false
			}
			prim.ClaimID = value
		case "#lnk:":
			if prim.LinkID != "" {
				return "duplicate link binding", false
			}
			prim.LinkID = value
		case "@obs:":
			if prim.ObservationID != "" {
				return "duplicate observation binding", false
			}
			prim.ObservationID = value
		}
		lastRank = rank
		bindings = tail
	}
	return "", true
}

func readBindingPrefix(bindings string) (string, string, bool) {
	for _, prefix := range []string{"#clm:", "#lnk:", "@obs:"} {
		if strings.HasPrefix(bindings, prefix) {
			return prefix, bindings[len(prefix):], true
		}
	}
	return "", "", false
}

func splitBindingValue(rest string) (string, string) {
	cut := strings.IndexAny(rest, "#@")
	if cut < 0 {
		return rest, ""
	}
	return rest[:cut], rest[cut:]
}

func parseClaimBody(body string, arity func(string) (int, bool), lexical bool) (ParsedPrimitive, string, bool) {
	pipe := findClaimPipe(body)
	head, phraseRaw := body, ""
	if pipe >= 0 {
		head, phraseRaw = body[:pipe], body[pipe+1:]
	}
	pred, args, rest, msg, ok := splitClaimHead(head)
	if !ok {
		return ParsedPrimitive{}, msg, false
	}
	prim := ParsedPrimitive{Predicate: pred, Args: args, Text: unescapeText(phraseRaw)}
	if msg, ok := parseClaimBindings(rest, &prim); !ok {
		return ParsedPrimitive{}, msg, false
	}
	if msg, ok := enforceClaimSelf(prim.Predicate, &prim.Args, arity, lexical); !ok {
		return ParsedPrimitive{}, msg, false
	}
	return prim, "", true
}

func splitClaimHead(head string) (string, []PrimitiveArg, string, string, bool) {
	cut := strings.IndexAny(head, "(#@")
	pred, rest := head, ""
	if cut >= 0 {
		pred, rest = head[:cut], head[cut:]
	}
	if !validID(pred) {
		return "", nil, "", "invalid claim predicate", false
	}
	var args []PrimitiveArg
	if strings.HasPrefix(rest, "(") {
		closeIdx, ok := findMatchingParen(rest)
		if !ok {
			return "", nil, "", "unclosed claim argument list", false
		}
		parsed, msg, ok := parseClaimArgs(rest[1:closeIdx])
		if !ok {
			return "", nil, "", msg, false
		}
		args, rest = parsed, rest[closeIdx+1:]
	}
	return pred, args, rest, "", true
}

func parseClaimBindings(bindings string, prim *ParsedPrimitive) (string, bool) {
	lastRank := -1
	for len(bindings) > 0 {
		if strings.HasPrefix(bindings, "#clm:") {
			if lastRank > 0 {
				return "claim bindings must appear in #clm, @obs order", false
			}
			value, tail := splitBindingValue(bindings[len("#clm:"):])
			if !validID(value) || prim.ClaimID != "" {
				return "invalid claim binding", false
			}
			prim.ClaimID, lastRank, bindings = value, 0, tail
			continue
		}
		if strings.HasPrefix(bindings, "@obs:") {
			value, tail := splitBindingValue(bindings[len("@obs:"):])
			if !validID(value) || prim.ObservationID != "" {
				return "invalid observation binding", false
			}
			prim.ObservationID, lastRank, bindings = value, 1, tail
			continue
		}
		return "invalid claim binding", false
	}
	return "", true
}

func enforceClaimSelf(pred string, args *[]PrimitiveArg, arity func(string) (int, bool), lexical bool) (string, bool) {
	hasSelf := false
	for _, arg := range *args {
		if arg.Kind == PrimitiveArgSelf {
			hasSelf = true
		}
	}
	if lexical {
		if !hasSelf {
			*args = append([]PrimitiveArg{{Kind: PrimitiveArgSelf, Value: "self"}}, *args...)
		}
		return "", true
	}
	var expected int
	known := false
	if arity != nil {
		expected, known = arity(pred)
	}
	if hasSelf {
		if known && len(*args) != expected {
			return "claim argument count does not match predicate arity", false
		}
		return "", true
	}
	if !known {
		return "claim must reference self or match predicate arity", false
	}
	if expected < 1 || len(*args) != expected-1 {
		return "claim must reference self or match predicate arity", false
	}
	*args = append([]PrimitiveArg{{Kind: PrimitiveArgSelf, Value: "self"}}, *args...)
	return "", true
}

func parseClaimArgs(raw string) ([]PrimitiveArg, string, bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, "", true
	}
	parts := splitClaimArgs(raw)
	args := make([]PrimitiveArg, 0, len(parts))
	for _, part := range parts {
		arg, msg, ok := parseClaimArg(strings.TrimSpace(part))
		if !ok {
			return nil, msg, false
		}
		args = append(args, arg)
	}
	return args, "", true
}

func splitClaimArgs(raw string) []string {
	var parts []string
	start := 0
	inQuote := false
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' {
			i++
			continue
		}
		if raw[i] == '"' {
			inQuote = !inQuote
			continue
		}
		if !inQuote && raw[i] == ',' {
			parts = append(parts, raw[start:i])
			start = i + 1
		}
	}
	return append(parts, raw[start:])
}

func parseClaimArg(token string) (PrimitiveArg, string, bool) {
	if token == "" {
		return PrimitiveArg{}, "empty claim argument", false
	}
	if token[0] == '"' {
		value, ok := parseQuotedScalar(token)
		if !ok {
			return PrimitiveArg{}, "invalid quoted claim scalar", false
		}
		return PrimitiveArg{Kind: PrimitiveArgScalar, Value: value}, "", true
	}
	if token == "self" {
		return PrimitiveArg{Kind: PrimitiveArgSelf, Value: "self"}, "", true
	}
	if !validEntityID(token) {
		return PrimitiveArg{}, "unquoted claim argument must be a valid entity ID", false
	}
	return PrimitiveArg{Kind: PrimitiveArgEntity, Value: token}, "", true
}

func parseQuotedScalar(token string) (string, bool) {
	if len(token) < 2 || token[0] != '"' || token[len(token)-1] != '"' {
		return "", false
	}
	inner := token[1 : len(token)-1]
	var out strings.Builder
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if c == '\\' {
			if i+1 >= len(inner) {
				return "", false
			}
			next := inner[i+1]
			if next == '"' || next == '\\' {
				out.WriteByte(next)
			} else {
				out.WriteByte('\\')
				out.WriteByte(next)
			}
			i++
			continue
		}
		if c == '"' {
			return "", false
		}
		out.WriteByte(c)
	}
	return out.String(), true
}

func findMatchingParen(s string) (int, bool) {
	depth := 0
	inQuote := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' {
			i++
			continue
		}
		if c == '"' {
			inQuote = !inQuote
			continue
		}
		if inQuote {
			continue
		}
		switch c {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return 0, false
}

func findUnescapedPipe(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '|' {
			return i
		}
	}
	return -1
}

func findClaimPipe(s string) int {
	depth := 0
	inQuote := false
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if depth > 0 {
			if inQuote {
				if s[i] == '"' {
					inQuote = false
				}
				continue
			}
			switch s[i] {
			case '"':
				inQuote = true
			case '(':
				depth++
			case ')':
				depth--
			}
			continue
		}
		if s[i] == '(' {
			depth = 1
			continue
		}
		if s[i] == '|' {
			return i
		}
	}
	return -1
}

func findPipeOutsideQuotes(s string) int {
	inQuote := false
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '"' {
			inQuote = !inQuote
			continue
		}
		if !inQuote && s[i] == '|' {
			return i
		}
	}
	return -1
}

func unescapeText(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			next := s[i+1]
			if next == '|' || next == ']' || next == '\\' {
				out.WriteByte(next)
				i++
				continue
			}
		}
		out.WriteByte(s[i])
	}
	return out.String()
}

func validID(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isIDChar(s[i]) {
			return false
		}
	}
	return true
}

func validEntityID(s string) bool {
	return validID(s) && strings.Contains(s, ":")
}

func isIDChar(b byte) bool {
	switch {
	case b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z', b >= '0' && b <= '9':
		return true
	case b == '.', b == '_', b == ':', b == '/', b == '-':
		return true
	default:
		return false
	}
}
