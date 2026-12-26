package collab

import (
	"errors"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lonegunmanb/erya/internal/domain"
)

const (
	validationCodeInvalidWikiSyntax = "INVALID_WIKI_SYNTAX"
	redactedReference               = "[REDACTED]"
)

const (
	PrimitiveTypeMeta    PrimitiveKind = "type_meta"
	PrimitiveProp        PrimitiveKind = "prop"
	PrimitiveProcessMeta PrimitiveKind = "process_meta"
	PrimitiveProcessBind PrimitiveKind = "process_bind"
	PrimitiveRole        PrimitiveKind = "role"
	PrimitiveState       PrimitiveKind = "state"
	PrimitiveTransition  PrimitiveKind = "transition"
	PrimitiveSpawn       PrimitiveKind = "spawn"
)

const (
	primitiveArgVersion     PrimitiveArgKind = "VERSION"
	primitiveArgStateMode   PrimitiveArgKind = "STATE_MODE"
	primitiveArgFrom        PrimitiveArgKind = "FROM"
	primitiveArgTo          PrimitiveArgKind = "TO"
	primitiveArgMatchRole   PrimitiveArgKind = "MATCH_ROLE"
	primitiveArgGuard       PrimitiveArgKind = "GUARD"
	primitiveArgKeyRole     PrimitiveArgKind = "KEY_ROLE"
	primitiveArgInitState   PrimitiveArgKind = "INIT_STATE"
	primitiveArgWorkspaceID PrimitiveArgKind = "WORKSPACE_ID"
	primitiveArgURIEntityID PrimitiveArgKind = "URI_ENTITY_ID"
	primitiveArgURIVersion  PrimitiveArgKind = "URI_VERSION"
	primitiveArgURIFragment PrimitiveArgKind = "URI_FRAGMENT"
)

// WorkspaceID returns the explicit workspace authority parsed from an external
// or cross-workspace erya:// object reference, if present.
func (p ParsedPrimitive) WorkspaceID() (domain.WorkspaceID, bool) {
	for _, arg := range p.Args {
		if arg.Kind == primitiveArgWorkspaceID && arg.Value != "" {
			wsID, err := domain.ParseWorkspaceID(arg.Value)
			if err != nil {
				return "", false
			}
			return wsID, true
		}
	}
	return "", false
}

// CanonicalRef returns the typed workspace-qualified object reference (including
// any version and fragment selectors) when the primitive was parsed from an erya:// URI.
func (p ParsedPrimitive) CanonicalRef() (domain.CanonicalRef, bool) {
	wsID, ok := p.WorkspaceID()
	if !ok {
		return domain.CanonicalRef{}, false
	}
	var entityID, version, fragment string
	for _, arg := range p.Args {
		switch arg.Kind {
		case primitiveArgURIEntityID:
			entityID = arg.Value
		case primitiveArgURIVersion:
			version = arg.Value
		case primitiveArgURIFragment:
			fragment = arg.Value
		}
	}
	if entityID == "" {
		if ref, err := domain.ParseEryaURI(p.EntityID); err == nil && ref.Kind == domain.ResourceKindObjects {
			entityID = ref.EntityID
		} else {
			entityID = p.EntityID
		}
	}
	if err := domain.ValidateEntityID(entityID); err != nil {
		return domain.CanonicalRef{}, false
	}
	return domain.CanonicalRef{
		WorkspaceID: wsID,
		Kind:        domain.ResourceKindObjects,
		EntityID:    entityID,
		Version:     version,
		Fragment:    fragment,
	}, true
}

// StructuralReference holds the parsed target of a type, property, or process
// declaration. Name is set for prop and Version for process_bind.
type StructuralReference struct {
	TargetID string `json:"target_id"`
	Name     string `json:"name,omitempty"`
	Version  uint64 `json:"version,omitempty"`
}

// StructuralReference returns the decoded structural payload from the AST,
// without consulting the source.
func (p ParsedPrimitive) StructuralReference() (StructuralReference, bool) {
	switch p.Kind {
	case PrimitiveTypeMeta, PrimitiveProcessMeta:
		if p.EntityID == "" {
			return StructuralReference{}, false
		}
		return StructuralReference{TargetID: p.EntityID}, true
	case PrimitiveProp:
		if p.EntityID == "" || p.Predicate == "" {
			return StructuralReference{}, false
		}
		return StructuralReference{TargetID: p.EntityID, Name: p.Predicate}, true
	case PrimitiveProcessBind:
		version, ok := stage7Version(p)
		if p.EntityID == "" || !ok {
			return StructuralReference{}, false
		}
		return StructuralReference{TargetID: p.EntityID, Version: version}, true
	default:
		return StructuralReference{}, false
	}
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
	case PrimitiveEntity, PrimitiveObservation, PrimitiveTypeMeta, PrimitiveProp,
		PrimitiveProcessMeta, PrimitiveProcessBind, PrimitiveRole, PrimitiveState, PrimitiveTransition, PrimitiveSpawn:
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
	out.WriteString(relationBackfillTarget(raw, p))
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

func relationBackfillTarget(raw string, p ParsedPrimitive) string {
	if orig, ok := extractRawRelationTarget(raw); ok && relationTargetMatchesPrimitive(orig, p) {
		return orig
	}
	if ref, ok := p.CanonicalRef(); ok {
		if uri, err := domain.FormatCanonicalURI(ref); err == nil {
			return escapeMarkdownURIFragmentBindings(uri)
		}
	}
	return p.EntityID
}

func extractRawRelationTarget(raw string) (string, bool) {
	if !strings.HasPrefix(raw, "[[") || !strings.HasSuffix(raw, "]]") {
		return "", false
	}
	body := raw[2 : len(raw)-2]
	body = strings.TrimPrefix(body, "!")
	if !strings.HasPrefix(body, "rel:") {
		return "", false
	}
	body = body[len("rel:"):]
	head := body
	if pipe := findUnescapedPipe(body); pipe >= 0 {
		head = body[:pipe]
	}
	_, _, rest, ok := splitRelationHead(head)
	if !ok {
		return "", false
	}
	target, _ := splitEntityBindings(rest)
	return target, target != ""
}

func relationTargetMatchesPrimitive(origTarget string, p ParsedPrimitive) bool {
	origID, origRef, ok := parseEntityRef(origTarget)
	if !ok {
		return false
	}
	pRef, hasPRef := p.CanonicalRef()
	if origRef == nil {
		return !hasPRef && origID == p.EntityID
	}
	return hasPRef && origRef.EqualCanonical(pRef)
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
	diagnostics []scannerDiagnostic
	lineStarts  []int
}

type scannerDiagnostic struct {
	pos     int
	line    int
	col     int
	message string
}

func scanPrimitives(markdown string, arity func(string) (int, bool), strict bool) ([]ParsedPrimitive, []ValidationError) {
	primitives, positioned := scanPrimitivesWithPositions(markdown, arity, strict)
	diagnostics := make([]ValidationError, len(positioned))
	for i, d := range positioned {
		diagnostics[i] = ValidationError{
			Line: d.line, Col: d.col, Code: validationCodeInvalidWikiSyntax, Message: d.message,
		}
	}
	return primitives, diagnostics
}

func scanPrimitivesWithPositions(markdown string, arity func(string) (int, bool), strict bool) ([]ParsedPrimitive, []scannerDiagnostic) {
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
	s.diagnostics = append(s.diagnostics, scannerDiagnostic{
		pos: pos, line: line, col: col, message: message,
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
	containers    []containerMarker
	contentStart  int
	virtualIndent int
	blank         bool
	listStart     bool
}

func (c lineContainer) content(markdown string, contentEnd int) string {
	if c.contentStart >= contentEnd {
		return ""
	}
	raw := markdown[c.contentStart:contentEnd]
	if c.virtualIndent == 0 {
		return raw
	}
	return strings.Repeat(" ", c.virtualIndent) + raw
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

type lineCursor struct {
	s       string
	pos     int
	end     int
	col     int
	virtual int
}

func newLineCursor(s string, line sourceLine) lineCursor {
	return lineCursor{s: s, pos: line.start, end: line.contentEnd}
}

func (c *lineCursor) consumeWhitespace(want int) int {
	consumed := 0
	for consumed < want {
		if c.virtual > 0 {
			take := min(c.virtual, want-consumed)
			c.virtual -= take
			c.col += take
			consumed += take
			continue
		}
		if c.pos >= c.end {
			break
		}
		switch c.s[c.pos] {
		case ' ':
			c.pos++
			c.col++
			consumed++
		case '\t':
			width := 4 - (c.col % 4)
			c.pos++
			if width <= want-consumed {
				c.col += width
				consumed += width
			} else {
				take := want - consumed
				c.col += take
				c.virtual += width - take
				consumed += take
			}
		default:
			return consumed
		}
	}
	return consumed
}

func (c *lineCursor) content() string {
	if c.pos >= c.end {
		return strings.Repeat(" ", c.virtual)
	}
	if c.virtual == 0 {
		return c.s[c.pos:c.end]
	}
	return strings.Repeat(" ", c.virtual) + c.s[c.pos:c.end]
}

func (c *lineCursor) atIndentLimit() bool {
	if c.virtual > 0 {
		return true
	}
	return c.pos < c.end && (c.s[c.pos] == ' ' || c.s[c.pos] == '\t')
}

func matchQuoteMarkerCursor(c *lineCursor) bool {
	saved := *c
	c.consumeWhitespace(3)
	if c.atIndentLimit() || c.pos >= c.end || c.s[c.pos] != '>' {
		*c = saved
		return false
	}
	c.pos++
	c.col++
	c.consumeWhitespace(1)
	return true
}

func detectListMarkerCursor(c *lineCursor) (bool, int) {
	saved := *c
	startCol := c.col
	c.consumeWhitespace(3)
	if c.atIndentLimit() || c.pos >= c.end {
		*c = saved
		return false, 0
	}
	markerLen := 0
	switch c.s[c.pos] {
	case '-', '*', '+':
		c.pos++
		c.col++
		markerLen = 1
	default:
		if c.s[c.pos] >= '0' && c.s[c.pos] <= '9' {
			j := c.pos
			for j < c.end && c.s[j] >= '0' && c.s[j] <= '9' && j-c.pos < 9 {
				j++
			}
			if j < c.end && (c.s[j] == '.' || c.s[j] == ')') && j-c.pos <= 9 {
				markerLen = (j - c.pos) + 1
				c.col += markerLen
				c.pos = j + 1
			}
		}
	}
	if markerLen == 0 {
		*c = saved
		return false, 0
	}
	if c.pos >= c.end {
		return true, c.col - startCol
	}
	if c.s[c.pos] != ' ' && c.s[c.pos] != '\t' {
		*c = saved
		return false, 0
	}
	wsStart := *c
	consumed := c.consumeWhitespace(5)
	if consumed == 0 {
		*c = saved
		return false, 0
	}
	if consumed > 4 {
		*c = wsStart
		c.consumeWhitespace(1)
	}
	return true, c.col - startCol
}

func matchActiveContainersCursor(c *lineCursor, active []containerMarker) (int, bool) {
	rawBlank := strings.Trim(c.s[c.pos:c.end], " \t") == ""
	matched := 0
	for _, marker := range active {
		if marker.kind == containerList {
			if rawBlank {
				matched++
				continue
			}
			saved := *c
			if c.consumeWhitespace(marker.indent) < marker.indent {
				*c = saved
				break
			}
			matched++
			continue
		}
		if !matchQuoteMarkerCursor(c) {
			break
		}
		matched++
	}
	return matched, rawBlank
}

func parseNewContainers(c *lineCursor) ([]containerMarker, bool) {
	var containers []containerMarker
	listStarted := false
	for c.pos < c.end || c.virtual > 0 {
		if isThematicBreak(c.content()) {
			break
		}
		saved := *c
		if matchQuoteMarkerCursor(c) {
			containers = append(containers, containerMarker{kind: containerQuote})
			continue
		}
		*c = saved
		if ok, indent := detectListMarkerCursor(c); ok {
			if indent <= 0 {
				break
			}
			containers = append(containers, containerMarker{kind: containerList, indent: indent})
			listStarted = true
			continue
		}
		*c = saved
		break
	}
	return containers, listStarted
}

func parseLineState(markdown string, line sourceLine, tracker []containerMarker) (lineContainer, []containerMarker) {
	cursor := newLineCursor(markdown, line)
	matched, rawBlank := matchActiveContainersCursor(&cursor, tracker)
	base := append([]containerMarker(nil), tracker[:matched]...)
	if rawBlank {
		return lineContainer{containers: base, contentStart: line.contentEnd, blank: true}, base
	}
	newContainers, listStarted := parseNewContainers(&cursor)
	base = append(base, newContainers...)
	blank := strings.Trim(cursor.content(), " \t") == ""
	state := lineContainer{
		containers:    append([]containerMarker(nil), base...),
		contentStart:  cursor.pos,
		virtualIndent: cursor.virtual,
		blank:         blank,
		listStart:     listStarted,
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
			cursor := newLineCursor(markdown, line)
			matched, rawBlank := matchActiveContainersCursor(&cursor, active.containers)
			if matched == len(active.containers) {
				tail := cursor.content()
				blank := rawBlank || strings.Trim(tail, " \t") == ""
				containers := append([]containerMarker(nil), active.containers...)
				state := lineContainer{containers: containers, contentStart: cursor.pos, virtualIndent: cursor.virtual, blank: blank}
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
		content := state.content(markdown, line.contentEnd)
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
		content := state.content(markdown, line.contentEnd)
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
	case string(PrimitiveTypeMeta):
		return PrimitiveTypeMeta, pos + 1, "", true
	case string(PrimitiveProp):
		return PrimitiveProp, pos + 1, "", true
	case string(PrimitiveProcessMeta):
		return PrimitiveProcessMeta, pos + 1, "", true
	case string(PrimitiveProcessBind):
		return PrimitiveProcessBind, pos + 1, "", true
	case string(PrimitiveRole):
		return PrimitiveRole, pos + 1, "", true
	case string(PrimitiveState):
		return PrimitiveState, pos + 1, "", true
	case string(PrimitiveTransition):
		return PrimitiveTransition, pos + 1, "", true
	case string(PrimitiveSpawn):
		return PrimitiveSpawn, pos + 1, "", true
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
	case PrimitiveTypeMeta:
		return parseTypeMetaBody(body)
	case PrimitiveProp:
		return parsePropBody(body)
	case PrimitiveProcessMeta:
		return parseProcessMetaBody(body)
	case PrimitiveProcessBind:
		return parseProcessBindBody(body)
	case PrimitiveRole:
		return parseRoleBody(body)
	case PrimitiveState:
		return parseStateBody(body)
	case PrimitiveTransition:
		return parseTransitionBody(body)
	case PrimitiveSpawn:
		return parseSpawnBody(body)
	default:
		return ParsedPrimitive{}, "unknown wiki primitive kind", false
	}
}

func isStage7Kind(kind PrimitiveKind) bool {
	switch kind {
	case PrimitiveTypeMeta, PrimitiveProp, PrimitiveProcessMeta, PrimitiveProcessBind,
		PrimitiveRole, PrimitiveState, PrimitiveTransition, PrimitiveSpawn:
		return true
	default:
		return false
	}
}

func splitStage7Label(body string) (string, string) {
	pipe := findUnescapedPipe(body)
	if pipe >= 0 {
		return body[:pipe], body[pipe+1:]
	}
	return body, ""
}

func splitStage7RequiredLabel(body string) (string, string, bool) {
	pipe := findUnescapedPipe(body)
	if pipe < 0 {
		return "", "", false
	}
	return body[:pipe], body[pipe+1:], true
}

func parseTypeMetaBody(body string) (ParsedPrimitive, string, bool) {
	head, labelRaw := splitStage7Label(body)
	if !validStage7RefID(head) {
		return ParsedPrimitive{}, "invalid type metadata target", false
	}
	return ParsedPrimitive{EntityID: head, Text: unescapeText(labelRaw)}, "", true
}

func parseProcessMetaBody(body string) (ParsedPrimitive, string, bool) {
	head, labelRaw := splitStage7Label(body)
	if !validStage7RefID(head) {
		return ParsedPrimitive{}, "invalid process metadata target", false
	}
	return ParsedPrimitive{EntityID: head, Text: unescapeText(labelRaw)}, "", true
}

func parsePropBody(body string) (ParsedPrimitive, string, bool) {
	head, labelRaw := splitStage7Label(body)
	idx := strings.Index(head, "->")
	if idx <= 0 || idx+2 >= len(head) {
		return ParsedPrimitive{}, "invalid property declaration", false
	}
	name, target := head[:idx], head[idx+2:]
	if !validStage7ID(name) || !validStage7RefID(target) {
		return ParsedPrimitive{}, "invalid property name or target type", false
	}
	return ParsedPrimitive{Predicate: name, EntityID: target, Text: unescapeText(labelRaw)}, "", true
}

func parseRoleBody(body string) (ParsedPrimitive, string, bool) {
	head, labelRaw, ok := splitStage7RequiredLabel(body)
	if !ok {
		return ParsedPrimitive{}, "role declaration requires a label separator", false
	}
	idx := strings.Index(head, "->")
	if idx <= 0 || idx+2 >= len(head) {
		return ParsedPrimitive{}, "invalid role declaration", false
	}
	name, typeID := head[:idx], head[idx+2:]
	if !validStage7ID(name) || !validStage7RefID(typeID) {
		return ParsedPrimitive{}, "invalid role name or type", false
	}
	return ParsedPrimitive{Predicate: name, EntityID: typeID, Text: unescapeText(labelRaw)}, "", true
}

func parseProcessBindBody(body string) (ParsedPrimitive, string, bool) {
	head, labelRaw := splitStage7Label(body)
	at := strings.IndexByte(head, '@')
	if at <= 0 || at+1 >= len(head) {
		return ParsedPrimitive{}, "invalid process binding syntax", false
	}
	target, versionRaw := head[:at], head[at+1:]
	if !validStage7RefID(target) {
		return ParsedPrimitive{}, "invalid process binding target", false
	}
	version, err := strconv.ParseUint(versionRaw, 10, 64)
	if err != nil || version == 0 {
		return ParsedPrimitive{}, "invalid process binding version", false
	}
	return ParsedPrimitive{
		EntityID: target,
		Args:     []PrimitiveArg{{Kind: primitiveArgVersion, Value: strconv.FormatUint(version, 10)}},
		Text:     unescapeText(labelRaw),
	}, "", true
}

func parseStateBody(body string) (ParsedPrimitive, string, bool) {
	head, labelRaw, ok := splitStage7RequiredLabel(body)
	if !ok {
		return ParsedPrimitive{}, "state declaration requires a label separator", false
	}
	id := head
	mode := ""
	if star := strings.IndexByte(head, '*'); star >= 0 {
		id = head[:star]
		mode = head[star+1:]
		if mode != "initial" && mode != "terminal" {
			return ParsedPrimitive{}, "unknown state marker", false
		}
	}
	if !validStage7ID(id) {
		return ParsedPrimitive{}, "invalid state identifier", false
	}
	var args []PrimitiveArg
	if mode != "" {
		args = []PrimitiveArg{{Kind: primitiveArgStateMode, Value: mode}}
	}
	return ParsedPrimitive{Predicate: id, Args: args, Text: unescapeText(labelRaw)}, "", true
}

func parseTransitionBody(body string) (ParsedPrimitive, string, bool) {
	head, labelRaw, ok := splitStage7RequiredLabel(body)
	if !ok {
		return ParsedPrimitive{}, "transition declaration requires a label separator", false
	}
	open := strings.IndexByte(head, '(')
	if open <= 0 {
		return ParsedPrimitive{}, "transition is missing its state pair", false
	}
	id := head[:open]
	if !validStage7ID(id) {
		return ParsedPrimitive{}, "invalid transition identifier", false
	}
	rest := head[open:]
	closeRel, ok := findMatchingParen(rest)
	if !ok {
		return ParsedPrimitive{}, "unclosed transition state pair", false
	}
	from, to, ok := splitTransitionPair(rest[1:closeRel])
	if !ok {
		return ParsedPrimitive{}, "invalid transition state pair", false
	}
	rest = rest[closeRel+1:]
	if !strings.HasPrefix(rest, "@on:") {
		return ParsedPrimitive{}, "transition requires @on:<event_type_id>", false
	}
	rest = rest[len("@on:"):]
	eventID, markers := rest, ""
	if cut := strings.IndexByte(rest, '#'); cut >= 0 {
		eventID, markers = rest[:cut], rest[cut:]
	}
	if !validStage7RefID(eventID) {
		return ParsedPrimitive{}, "invalid transition event type", false
	}
	matchRoles, guard, ok := parseTransitionMarkers(markers)
	if !ok {
		return ParsedPrimitive{}, "invalid transition marker", false
	}
	args := make([]PrimitiveArg, 0, 3+len(matchRoles))
	args = append(args,
		PrimitiveArg{Kind: primitiveArgFrom, Value: from},
		PrimitiveArg{Kind: primitiveArgTo, Value: to},
	)
	for _, role := range matchRoles {
		args = append(args, PrimitiveArg{Kind: primitiveArgMatchRole, Value: role})
	}
	if guard != "" {
		args = append(args, PrimitiveArg{Kind: primitiveArgGuard, Value: guard})
	}
	return ParsedPrimitive{
		Predicate: id,
		EntityID:  eventID,
		Args:      args,
		Text:      unescapeText(labelRaw),
	}, "", true
}

func splitTransitionPair(pair string) (string, string, bool) {
	idx := strings.Index(pair, "->")
	if idx <= 0 || idx+2 >= len(pair) {
		return "", "", false
	}
	from, to := pair[:idx], pair[idx+2:]
	if !validStage7ID(from) || !validStage7ID(to) {
		return "", "", false
	}
	return from, to, true
}

func parseTransitionMarkers(markers string) ([]string, string, bool) {
	var matchRoles []string
	guard := ""
	seenMatch := false
	seenGuard := false
	rest := markers
	for len(rest) > 0 {
		switch {
		case strings.HasPrefix(rest, "#match:"):
			if seenMatch || seenGuard {
				return nil, "", false
			}
			seenMatch = true
			roles, remaining, ok := parseTransitionMatch(rest[len("#match:"):])
			if !ok {
				return nil, "", false
			}
			matchRoles = roles
			rest = remaining
		case strings.HasPrefix(rest, "#guard:"):
			if seenGuard {
				return nil, "", false
			}
			seenGuard = true
			parsedGuard, ok := parseTransitionGuard(rest[len("#guard:"):])
			if !ok {
				return nil, "", false
			}
			guard = parsedGuard
			rest = ""
		default:
			return nil, "", false
		}
	}
	return matchRoles, guard, true
}

func parseTransitionMatch(input string) ([]string, string, bool) {
	raw := input
	rest := ""
	if cut := strings.IndexByte(input, '#'); cut >= 0 {
		raw = input[:cut]
		rest = input[cut:]
	}
	if raw == "" {
		return nil, "", false
	}
	roles, ok := parseUniqueMatchRoles(raw)
	if !ok {
		return nil, "", false
	}
	return roles, rest, true
}

func parseUniqueMatchRoles(raw string) ([]string, bool) {
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	roles := make([]string, 0, len(parts))
	for _, role := range parts {
		if !validStage7ID(role) {
			return nil, false
		}
		if _, duplicate := seen[role]; duplicate {
			return nil, false
		}
		seen[role] = struct{}{}
		roles = append(roles, role)
	}
	return roles, true
}

func parseTransitionGuard(raw string) (string, bool) {
	if raw == "" || strings.ContainsRune(raw, '#') || !validStage7ID(raw) {
		return "", false
	}
	return raw, true
}

func stage7Version(p ParsedPrimitive) (uint64, bool) {
	for _, arg := range p.Args {
		if arg.Kind != primitiveArgVersion {
			continue
		}
		version, err := strconv.ParseUint(arg.Value, 10, 64)
		if err != nil || version == 0 {
			return 0, false
		}
		return version, true
	}
	return 0, false
}

func stage7StateMode(p ParsedPrimitive) string {
	for _, arg := range p.Args {
		if arg.Kind == primitiveArgStateMode {
			return arg.Value
		}
	}
	return ""
}

type stage7TransitionFields struct {
	From        string
	To          string
	EventTypeID string
	MatchRoles  []string
	Guard       string
}

func decodeStage7Transition(p ParsedPrimitive) (stage7TransitionFields, bool) {
	fields := stage7TransitionFields{EventTypeID: p.EntityID}
	haveFrom, haveTo := false, false
	for _, arg := range p.Args {
		switch arg.Kind {
		case primitiveArgFrom:
			fields.From, haveFrom = arg.Value, true
		case primitiveArgTo:
			fields.To, haveTo = arg.Value, true
		case primitiveArgMatchRole:
			fields.MatchRoles = append(fields.MatchRoles, arg.Value)
		case primitiveArgGuard:
			fields.Guard = arg.Value
		}
	}
	if !haveFrom || !haveTo || fields.From == "" || fields.To == "" || fields.EventTypeID == "" {
		return stage7TransitionFields{}, false
	}
	return fields, true
}

// SpawnPrimitiveFields holds the decoded AST payload of a [[spawn:...]] primitive.
type SpawnPrimitiveFields struct {
	RuleID         string   `json:"rule_id"`
	EventTypeID    string   `json:"event_type_id"`
	KeyRoles       []string `json:"key_roles"`
	GuardPredicate string   `json:"guard_predicate,omitempty"`
	InitStateID    string   `json:"init_state_id,omitempty"`
	Label          string   `json:"label,omitempty"`
}

// ToSpec converts decoded spawn primitive fields into a domain.SpawnRuleSpec.
func (f SpawnPrimitiveFields) ToSpec(processDefID, definitionOriginSpace, instanceOwnerSpace string) domain.SpawnRuleSpec {
	keyRoles := make([]string, len(f.KeyRoles))
	copy(keyRoles, f.KeyRoles)
	return domain.SpawnRuleSpec{
		RuleID:                f.RuleID,
		ProcessDefID:          processDefID,
		EventTypeID:           f.EventTypeID,
		KeyRoles:              keyRoles,
		GuardPredicate:        f.GuardPredicate,
		InitStateID:           f.InitStateID,
		Label:                 f.Label,
		DefinitionOriginSpace: definitionOriginSpace,
		InstanceOwnerSpace:    instanceOwnerSpace,
	}
}

// SpawnFields decodes a PrimitiveSpawn AST node into SpawnPrimitiveFields.
func (p ParsedPrimitive) SpawnFields() (SpawnPrimitiveFields, bool) {
	if p.Kind != PrimitiveSpawn || p.Predicate == "" || p.EntityID == "" {
		return SpawnPrimitiveFields{}, false
	}
	fields := SpawnPrimitiveFields{
		RuleID:      p.Predicate,
		EventTypeID: p.EntityID,
		Label:       p.Text,
	}
	for _, arg := range p.Args {
		switch arg.Kind {
		case primitiveArgKeyRole:
			fields.KeyRoles = append(fields.KeyRoles, arg.Value)
		case primitiveArgGuard:
			fields.GuardPredicate = arg.Value
		case primitiveArgInitState:
			fields.InitStateID = arg.Value
		}
	}
	if len(fields.KeyRoles) == 0 {
		return SpawnPrimitiveFields{}, false
	}
	return fields, true
}

func parseSpawnBody(body string) (ParsedPrimitive, string, bool) {
	head, labelRaw, ok := splitStage7RequiredLabel(body)
	if !ok {
		return ParsedPrimitive{}, "spawn declaration requires a label separator", false
	}
	onIdx := strings.Index(head, "@on:")
	if onIdx <= 0 {
		return ParsedPrimitive{}, "spawn declaration requires <rule_id>@on:<event_type_id>", false
	}
	ruleID := head[:onIdx]
	if !validStage7ID(ruleID) {
		return ParsedPrimitive{}, "invalid spawn rule identifier", false
	}
	rest := head[onIdx+len("@on:"):]
	cut := strings.IndexByte(rest, '#')
	if cut < 0 {
		return ParsedPrimitive{}, "spawn declaration requires #key:<role1,role2>", false
	}
	eventID, markers := rest[:cut], rest[cut:]
	if !validStage7RefID(eventID) {
		return ParsedPrimitive{}, "invalid spawn event type", false
	}
	keyRoles, guard, initState, msg, ok := parseSpawnMarkers(markers)
	if !ok {
		return ParsedPrimitive{}, msg, false
	}
	args := make([]PrimitiveArg, 0, len(keyRoles)+2)
	for _, role := range keyRoles {
		args = append(args, PrimitiveArg{Kind: primitiveArgKeyRole, Value: role})
	}
	if guard != "" {
		args = append(args, PrimitiveArg{Kind: primitiveArgGuard, Value: guard})
	}
	if initState != "" {
		args = append(args, PrimitiveArg{Kind: primitiveArgInitState, Value: initState})
	}
	return ParsedPrimitive{
		Predicate: ruleID,
		EntityID:  eventID,
		Args:      args,
		Text:      unescapeText(labelRaw),
	}, "", true
}

func parseSpawnMarkers(markers string) (keyRoles []string, guard, initState, msg string, ok bool) {
	if !strings.HasPrefix(markers, "#key:") {
		return nil, "", "", "spawn declaration requires #key:<role1,role2>", false
	}
	rawKey, rest := splitSpawnMarkerValue(markers[len("#key:"):])
	roles, msg, ok := parseSpawnKeyRoles(rawKey)
	if !ok {
		return nil, "", "", msg, false
	}
	seenGuard, seenInit := false, false
	for len(rest) > 0 {
		switch {
		case strings.HasPrefix(rest, "#guard:"):
			if seenGuard || seenInit {
				return nil, "", "", "duplicate or out-of-order spawn #guard marker", false
			}
			seenGuard = true
			val, tail := splitSpawnMarkerValue(rest[len("#guard:"):])
			if !validStage7ID(val) {
				return nil, "", "", "invalid spawn #guard predicate", false
			}
			guard, rest = val, tail
		case strings.HasPrefix(rest, "#init:"):
			if seenInit {
				return nil, "", "", "duplicate spawn #init marker", false
			}
			seenInit = true
			val, tail := splitSpawnMarkerValue(rest[len("#init:"):])
			if !validStage7ID(val) {
				return nil, "", "", "invalid spawn #init state", false
			}
			initState, rest = val, tail
		default:
			return nil, "", "", "invalid spawn marker", false
		}
	}
	return roles, guard, initState, "", true
}

func splitSpawnMarkerValue(input string) (string, string) {
	if cut := strings.IndexByte(input, '#'); cut >= 0 {
		return input[:cut], input[cut:]
	}
	return input, ""
}

func parseSpawnKeyRoles(raw string) ([]string, string, bool) {
	if raw == "" {
		return nil, "spawn #key requires at least one role", false
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	roles := make([]string, 0, len(parts))
	for _, role := range parts {
		if role == "" {
			return nil, "spawn #key contains an empty role segment", false
		}
		if !validStage7ID(role) {
			return nil, "invalid spawn #key role identifier", false
		}
		if _, dup := seen[role]; dup {
			return nil, "duplicate role in spawn #key", false
		}
		seen[role] = struct{}{}
		roles = append(roles, role)
	}
	return roles, "", true
}

// SpawnPokaYokeOptions extends PokaYokeOptions with spawn static validation context.
type SpawnPokaYokeOptions struct {
	PokaYokeOptions
	ProcessDefID           string
	DefinitionSpace        string
	InstanceOwnerSpace     string
	AllowCrossSpaceTrigger bool
	ProcessRoles           []domain.RoleSpec
	EventTypeRoles         map[string][]domain.RoleSpec
	GuardRules             map[string]domain.SpawnGuardRule
	TypeHierarchy          domain.TypeHierarchy
}

// AnalyzeWikiMarkdownWithSpawn runs the four-axis poka-yoke analysis and validates
// all [[spawn:...]] rules against the trusted parsed process definition and spawn context.
// Executable SpawnRuleSpec records are returned only on the trusted (opts.Redaction == nil) path.
func AnalyzeWikiMarkdownWithSpawn(markdown string, opts SpawnPokaYokeOptions) (PokaYokeResult, []domain.SpawnRuleSpec) {
	result := AnalyzeWikiMarkdown(markdown, opts.PokaYokeOptions)
	parsed, syntax := scanPrimitivesWithPositions(markdown, nil, true)
	if len(syntax) > 0 {
		return result, nil
	}
	trustedIR := buildProcessModel(markdown, parsed).ir()
	processDefID := trustedIR.ProcessDefID
	if processDefID == "" {
		processDefID = opts.ProcessDefID
	}
	specs, positions := extractSpawnSpecs(markdown, parsed, processDefID, opts)
	if len(specs) == 0 {
		return result, nil
	}
	if opts.Redaction != nil && spawnSpecsContainDeniedRef(specs, opts.Redaction) {
		result.SemanticDigest = ""
	}
	if processDefID == "" || domain.ValidateEntityID(processDefID) != nil {
		for i := range specs {
			result.Diagnostics = append(result.Diagnostics, PokaYokeDiagnostic{
				Axis:     2,
				Code:     domain.SpawnIssueInvalidSpec,
				Severity: pokaYokeSeverityError,
				Message:  "spawn rule requires a resolved process definition identity",
				Position: positions[i],
			})
		}
	}
	ctx := buildSpawnValidationContext(trustedIR, processDefID, opts)
	issues := domain.CollectSpawnValidationIssues(specs, ctx)
	firstByRuleID := firstSpawnRulePositions(specs, positions)
	for _, issue := range issues {
		diag := spawnIssueToPokaYokeDiagnostic(issue, specs, positions, firstByRuleID, opts.Redaction)
		result.Diagnostics = append(result.Diagnostics, diag)
	}
	result.Publishable = !hasBlockingDiagnostic(result.Diagnostics)
	if opts.Redaction != nil {
		return result, nil
	}
	return result, specs
}

func spawnSpecsContainDeniedRef(specs []domain.SpawnRuleSpec, redaction *RedactionContext) bool {
	for _, spec := range specs {
		if spec.ProcessDefID != "" && !canReadEntity(*redaction, spec.ProcessDefID) {
			return true
		}
		if spec.EventTypeID != "" && !canReadEntity(*redaction, spec.EventTypeID) {
			return true
		}
		if spec.GuardPredicate != "" && !canReadRule(*redaction, spec.GuardPredicate) {
			return true
		}
	}
	return false
}

func extractSpawnSpecs(
	markdown string,
	parsed []ParsedPrimitive,
	processDefID string,
	opts SpawnPokaYokeOptions,
) ([]domain.SpawnRuleSpec, []SourcePosition) {
	ownerSpace := opts.InstanceOwnerSpace
	if ownerSpace == "" {
		ownerSpace = opts.DefinitionSpace
	}
	var specs []domain.SpawnRuleSpec
	var positions []SourcePosition
	for _, p := range parsed {
		if p.Kind != PrimitiveSpawn {
			continue
		}
		fields, ok := p.SpawnFields()
		if !ok {
			continue
		}
		specs = append(specs, fields.ToSpec(processDefID, opts.DefinitionSpace, ownerSpace))
		positions = append(positions, primitivePosition(markdown, p))
	}
	return specs, positions
}

func buildSpawnValidationContext(ir StateMachineIR, processDefID string, opts SpawnPokaYokeOptions) domain.SpawnValidationContext {
	rolesByName := make(map[string]domain.RoleSpec, len(ir.Roles)+len(opts.ProcessRoles))
	orderedNames := make([]string, 0, len(ir.Roles)+len(opts.ProcessRoles))
	for _, r := range ir.Roles {
		rolesByName[r.Name] = domain.RoleSpec{Name: r.Name, TargetType: r.TypeID}
		orderedNames = append(orderedNames, r.Name)
	}
	for _, r := range opts.ProcessRoles {
		if _, exists := rolesByName[r.Name]; !exists {
			orderedNames = append(orderedNames, r.Name)
		}
		rolesByName[r.Name] = r
	}
	processRoles := make([]domain.RoleSpec, 0, len(orderedNames))
	for _, name := range orderedNames {
		processRoles = append(processRoles, rolesByName[name])
	}
	var declaredStates, initialStates []string
	for _, node := range ir.Nodes {
		if node.Ghost {
			continue
		}
		declaredStates = append(declaredStates, node.ID)
		if node.Initial {
			initialStates = append(initialStates, node.ID)
		}
	}
	return domain.SpawnValidationContext{
		ProcessDefID:           processDefID,
		DefinitionSpace:        opts.DefinitionSpace,
		AllowCrossSpaceTrigger: opts.AllowCrossSpaceTrigger,
		ProcessRoles:           processRoles,
		EventTypeRoles:         opts.EventTypeRoles,
		DeclaredStates:         declaredStates,
		InitialStates:          initialStates,
		GuardRules:             opts.GuardRules,
		TypeHierarchy:          opts.TypeHierarchy,
	}
}

func firstSpawnRulePositions(specs []domain.SpawnRuleSpec, positions []SourcePosition) map[string]SourcePosition {
	first := make(map[string]SourcePosition, len(specs))
	for i, spec := range specs {
		if spec.RuleID == "" {
			continue
		}
		if _, exists := first[spec.RuleID]; !exists {
			first[spec.RuleID] = positions[i]
		}
	}
	return first
}

func spawnIssueToPokaYokeDiagnostic(
	issue domain.SpawnValidationIssue,
	specs []domain.SpawnRuleSpec,
	positions []SourcePosition,
	firstByRuleID map[string]SourcePosition,
	redaction *RedactionContext,
) PokaYokeDiagnostic {
	var pos SourcePosition
	if issue.RuleIndex >= 0 && issue.RuleIndex < len(positions) {
		pos = positions[issue.RuleIndex]
	}
	var related []SourcePosition
	if issue.Code == domain.SpawnIssueDuplicateRuleID {
		if firstPos, ok := firstByRuleID[issue.RuleID]; ok && firstPos != pos {
			related = []SourcePosition{firstPos}
		}
	}
	msg := issue.Message
	if redaction != nil {
		msg = redactSpawnDiagnosticMessage(issue, specs, redaction)
	}
	return PokaYokeDiagnostic{
		Axis:     spawnIssueAxis(issue.Code),
		Code:     issue.Code,
		Severity: pokaYokeSeverityError,
		Message:  msg,
		Position: pos,
		Related:  related,
	}
}

func redactSpawnDiagnosticMessage(
	issue domain.SpawnValidationIssue,
	specs []domain.SpawnRuleSpec,
	redaction *RedactionContext,
) string {
	msg := issue.Message
	if issue.RuleIndex < 0 || issue.RuleIndex >= len(specs) {
		return msg
	}
	spec := specs[issue.RuleIndex]
	if spec.ProcessDefID != "" && !canReadEntity(*redaction, spec.ProcessDefID) {
		msg = strings.ReplaceAll(msg, spec.ProcessDefID, redactedReference)
	}
	if spec.EventTypeID != "" && !canReadEntity(*redaction, spec.EventTypeID) {
		msg = strings.ReplaceAll(msg, spec.EventTypeID, redactedReference)
	}
	if spec.GuardPredicate != "" && !canReadRule(*redaction, spec.GuardPredicate) {
		msg = strings.ReplaceAll(msg, spec.GuardPredicate, redactedReference)
		if issue.Code == domain.SpawnIssueCircularDependency || issue.Code == domain.SpawnIssueInvalidGuard {
			return "spawn rule guard failed static validation (" + redactedReference + ")"
		}
	}
	return msg
}

func spawnIssueAxis(code string) int {
	switch code {
	case domain.SpawnIssueInvalidInitState:
		return 3
	case domain.SpawnIssueCircularDependency, domain.SpawnIssueInvalidGuard, domain.SpawnIssueCrossSpaceDenied:
		return 4
	default:
		return 2
	}
}

func parseEntityBody(body string) (ParsedPrimitive, string, bool) {
	pipe := findUnescapedPipe(body)
	idPart, textPart := body, ""
	if pipe >= 0 {
		idPart, textPart = body[:pipe], body[pipe+1:]
	}
	entityID, ref, ok := parseEntityRef(idPart)
	if !ok {
		return ParsedPrimitive{}, "invalid entity ID", false
	}
	prim := ParsedPrimitive{EntityID: entityID, Text: unescapeText(textPart)}
	if ref != nil {
		prim.Args = canonicalRefArgs(*ref)
	}
	return prim, "", true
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
	entityRaw, bindings := splitEntityBindings(rest)
	entityID, ref, ok := parseEntityRef(entityRaw)
	if !ok {
		return ParsedPrimitive{}, "invalid relation target entity ID", false
	}
	prim := ParsedPrimitive{Predicate: pred, Direction: dir, EntityID: entityID, Text: unescapeText(phraseRaw)}
	if ref != nil {
		prim.Args = canonicalRefArgs(*ref)
	}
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
	if strings.HasPrefix(rest, domain.EryaURIScheme+"://") {
		if cut := findRelationBindingStart(rest); cut >= 0 {
			return rest[:cut], rest[cut:]
		}
		return rest, ""
	}
	cut := strings.IndexAny(rest, "#@")
	if cut < 0 {
		return rest, ""
	}
	return rest[:cut], rest[cut:]
}

func findRelationBindingStart(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] != '#' && s[i] != '@' {
			continue
		}
		if strings.HasPrefix(s[i:], "#clm:") ||
			strings.HasPrefix(s[i:], "#lnk:") ||
			strings.HasPrefix(s[i:], "@obs:") {
			return i
		}
	}
	return -1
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

func parseEntityRef(raw string) (string, *domain.CanonicalRef, bool) {
	if strings.HasPrefix(raw, domain.EryaURIScheme+"://") {
		ref, err := domain.ParseEryaURI(raw)
		if err != nil || ref.Kind != domain.ResourceKindObjects || ref.EntityID == "" {
			return "", nil, false
		}
		qualifiedID, err := domain.FormatCanonicalURI(domain.CanonicalRef{
			WorkspaceID: ref.WorkspaceID,
			Kind:        domain.ResourceKindObjects,
			EntityID:    ref.EntityID,
		})
		if err != nil {
			return "", nil, false
		}
		norm := ref.Normalized()
		return qualifiedID, &norm, true
	}
	if !validEntityID(raw) {
		return "", nil, false
	}
	return raw, nil, true
}

func canonicalRefArgs(ref domain.CanonicalRef) []PrimitiveArg {
	args := []PrimitiveArg{
		{Kind: primitiveArgWorkspaceID, Value: string(ref.WorkspaceID)},
		{Kind: primitiveArgURIEntityID, Value: ref.EntityID},
	}
	if ref.Version != "" {
		args = append(args, PrimitiveArg{Kind: primitiveArgURIVersion, Value: ref.Version})
	}
	if ref.Fragment != "" {
		args = append(args, PrimitiveArg{Kind: primitiveArgURIFragment, Value: ref.Fragment})
	}
	return args
}

func validEntityID(s string) bool {
	if !validID(s) || !strings.Contains(s, ":") {
		return false
	}
	return domain.ValidateEntityID(s) == nil
}

func validStage7ID(s string) bool {
	if s == "" {
		return false
	}
	if s == redactedReference {
		return true
	}
	for _, r := range s {
		if !isStage7IDRune(r) {
			return false
		}
	}
	return true
}

func validStage7RefID(s string) bool {
	if s == redactedReference {
		return true
	}
	if !validStage7ID(s) {
		return false
	}
	idx := strings.IndexByte(s, ':')
	if idx <= 0 || idx >= len(s)-1 {
		return false
	}
	return domain.ValidateEntityID(s) == nil
}

func isStage7IDRune(r rune) bool {
	if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
		return true
	}
	switch r {
	case '.', '_', ':', '/', '-':
		return true
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}

func utf16Offset(markdown string, pos int) int {
	if pos < 0 {
		pos = 0
	}
	if pos > len(markdown) {
		pos = len(markdown)
	}
	units := 0
	for _, r := range markdown[:pos] {
		if r > 0xFFFF {
			units += 2
		} else {
			units++
		}
	}
	return units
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
