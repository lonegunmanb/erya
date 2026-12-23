package collab

import (
	"errors"
	"sort"
	"strings"
)

const validationCodeInvalidWikiSyntax = "INVALID_WIKI_SYNTAX"

// ParseWikiMarkdown scans the four collaboration primitives and reports syntax diagnostics.
func ParseWikiMarkdown(markdown string, arity func(predicate string) (int, bool)) ([]ParsedPrimitive, []ValidationError) {
	return scanPrimitives(markdown, arity)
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
		pipe = findPipeOutsideQuotes(raw)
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

type wikiScanner struct {
	markdown    string
	arity       func(string) (int, bool)
	primitives  []ParsedPrimitive
	diagnostics []ValidationError
	lineStarts  []int
}

func scanPrimitives(markdown string, arity func(string) (int, bool)) ([]ParsedPrimitive, []ValidationError) {
	sc := &wikiScanner{markdown: markdown, arity: arity, lineStarts: computeLineStarts(markdown)}
	sc.scan()
	return sc.primitives, sc.diagnostics
}

func (s *wikiScanner) scan() {
	fences := fencedRanges(s.markdown)
	pos := 0
	for pos < len(s.markdown) {
		fence, ok := nextFence(fences, pos)
		if ok && pos >= fence.start {
			pos = fence.end
			continue
		}
		segEnd := len(s.markdown)
		if ok {
			segEnd = fence.start
		}
		if !s.scanSegment(pos, segEnd) {
			return
		}
		pos = segEnd
	}
}

func nextFence(fences []fenceRange, pos int) (fenceRange, bool) {
	for _, f := range fences {
		if f.end > pos {
			return f, true
		}
	}
	return fenceRange{}, false
}

func (s *wikiScanner) scanSegment(start, end int) bool {
	for i := start; i < end; {
		switch {
		case s.markdown[i] == '\\':
			i = skipEscape(s.markdown, i, end)
		case s.markdown[i] == '`':
			i = skipInlineCode(s.markdown, i, end)
		case s.markdown[i] == '[' && i+1 < end && s.markdown[i+1] == '[':
			prim, msg, next, ok := parsePrimitiveAt(s.markdown, i, end, s.arity, s.lineStarts)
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
	line, col := lineCol(s.lineStarts, pos)
	s.diagnostics = append(s.diagnostics, ValidationError{
		Line: line, Col: col, Code: validationCodeInvalidWikiSyntax, Message: message,
	})
}

func computeLineStarts(markdown string) []int {
	starts := []int{0}
	for i := 0; i < len(markdown); i++ {
		if markdown[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func lineCol(starts []int, pos int) (int, int) {
	idx := sort.Search(len(starts), func(i int) bool { return starts[i] > pos }) - 1
	if idx < 0 {
		idx = 0
	}
	return idx + 1, pos - starts[idx] + 1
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

func fencedRanges(markdown string) []fenceRange {
	var ranges []fenceRange
	inFence, fenceStart, fenceLen := false, 0, 0
	var fenceChar byte
	offset := 0
	for offset <= len(markdown) {
		lineEnd := strings.IndexByte(markdown[offset:], '\n')
		next := len(markdown) + 1
		line := markdown[offset:]
		if lineEnd >= 0 {
			line = markdown[offset : offset+lineEnd]
			next = offset + lineEnd + 1
		}
		line = strings.TrimSuffix(line, "\r")
		if inFence {
			if isClosingFence(line, fenceChar, fenceLen) {
				inFence = false
				ranges = append(ranges, fenceRange{start: fenceStart, end: min(next, len(markdown))})
			}
		} else if ch, n, ok := openingFence(line); ok {
			inFence, fenceChar, fenceLen, fenceStart = true, ch, n, offset
		}
		if next > len(markdown) {
			break
		}
		offset = next
	}
	if inFence {
		ranges = append(ranges, fenceRange{start: fenceStart, end: len(markdown)})
	}
	return ranges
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

func parsePrimitiveAt(markdown string, start, limit int, arity func(string) (int, bool), lineStarts []int) (ParsedPrimitive, string, int, bool) {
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
	prim, msg, ok := parsePrimitiveBody(kind, markdown[next:bodyEnd], arity)
	if !ok {
		return ParsedPrimitive{}, msg, 0, false
	}
	prim.Kind = kind
	prim.Start, prim.End = start, end
	prim.Line, prim.Col = lineCol(lineStarts, start)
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

func scanToClosing(s string, i, limit int, quoteAware bool) (int, int, bool) {
	inQuote := false
	for j := i; j < limit; j++ {
		c := s[j]
		if c == '\\' {
			if j+1 < limit {
				j++
			}
			continue
		}
		if quoteAware && c == '"' {
			inQuote = !inQuote
			continue
		}
		if !inQuote && c == ']' && j+1 < limit && s[j+1] == ']' {
			return j, j + 2, true
		}
	}
	return 0, 0, false
}

func parsePrimitiveBody(kind PrimitiveKind, body string, arity func(string) (int, bool)) (ParsedPrimitive, string, bool) {
	switch kind {
	case PrimitiveEntity:
		return parseEntityBody(body)
	case PrimitiveObservation:
		return parseObservationBody(body)
	case PrimitiveRelation:
		return parseRelationBody(body)
	case PrimitiveClaim:
		return parseClaimBody(body, arity)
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
	for len(bindings) > 0 {
		kind, rest, ok := readBindingPrefix(bindings)
		if !ok {
			return "invalid relation binding", false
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

func parseClaimBody(body string, arity func(string) (int, bool)) (ParsedPrimitive, string, bool) {
	pipe := findPipeOutsideQuotes(body)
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
	if msg, ok := enforceClaimSelf(prim.Predicate, &prim.Args, arity); !ok {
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
	for len(bindings) > 0 {
		if strings.HasPrefix(bindings, "#clm:") {
			value, tail := splitBindingValue(bindings[len("#clm:"):])
			if !validID(value) || prim.ClaimID != "" {
				return "invalid claim binding", false
			}
			prim.ClaimID, bindings = value, tail
			continue
		}
		if strings.HasPrefix(bindings, "@obs:") {
			value, tail := splitBindingValue(bindings[len("@obs:"):])
			if !validID(value) || prim.ObservationID != "" {
				return "invalid observation binding", false
			}
			prim.ObservationID, bindings = value, tail
			continue
		}
		return "invalid claim binding", false
	}
	return "", true
}

func enforceClaimSelf(pred string, args *[]PrimitiveArg, arity func(string) (int, bool)) (string, bool) {
	hasSelf := false
	for _, arg := range *args {
		if arg.Kind == PrimitiveArgSelf {
			hasSelf = true
		}
	}
	if arity == nil {
		if !hasSelf {
			*args = append([]PrimitiveArg{{Kind: PrimitiveArgSelf, Value: "self"}}, *args...)
		}
		return "", true
	}
	expected, known := arity(pred)
	if !known {
		if !hasSelf {
			*args = append([]PrimitiveArg{{Kind: PrimitiveArgSelf, Value: "self"}}, *args...)
		}
		return "", true
	}
	if hasSelf {
		if len(*args) != expected {
			return "claim argument count does not match predicate arity", false
		}
		return "", true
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
