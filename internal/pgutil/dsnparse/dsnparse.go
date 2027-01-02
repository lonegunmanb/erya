// Package dsnparse implements PostgreSQL connection string tokenization rules
// compatible with libpq and pgx. Redaction and schema-binding helpers share it
// so both layers recognize exactly the same URI and keyword/value boundaries.
package dsnparse

import (
	"errors"
	"fmt"
	"strings"
)

const keywordSpace = " \t\n\r\v\f"

var (
	errInvalidPercentEncoding = errors.New("invalid percent-encoded token")
	errForbiddenPercentNUL    = errors.New("forbidden value %00 in percent-encoded value")
	errUnexpectedSpace        = errors.New("unexpected space in percent-encoded value")
)

// IsURL reports whether dsn begins with a PostgreSQL URI scheme.
func IsURL(dsn string) bool {
	_, _, ok := SplitScheme(dsn)
	return ok
}

// SplitScheme splits a PostgreSQL URI into its scheme and post-scheme text.
func SplitScheme(dsn string) (scheme, rest string, ok bool) {
	i := strings.Index(dsn, "://")
	if i < 0 {
		return "", "", false
	}
	scheme = dsn[:i]
	if !strings.EqualFold(scheme, "postgres") && !strings.EqualFold(scheme, "postgresql") {
		return "", "", false
	}
	return scheme, dsn[i+len("://"):], true
}

// SplitUserinfo mirrors pgx/libpq's URI credential lookahead: only '/' stops
// the search, so a '@' anywhere before the first '/' terminates userinfo.
func SplitUserinfo(rest string) (userinfo, remainder string, ok bool) {
	i := strings.IndexAny(rest, "@/")
	if i < 0 || rest[i] != '@' {
		return "", rest, false
	}
	return rest[:i], rest[i+1:], true
}

// QueryStart returns the index of the '?' beginning the query component in
// pgx's post-userinfo URI text, or -1 when there is no query.
func QueryStart(rest string) int {
	i := 0
	for {
		if i < len(rest) && rest[i] == '[' {
			end := strings.IndexByte(rest[i:], ']')
			if end < 0 {
				return strings.IndexByte(rest, '?')
			}
			i += end + 1
		}
		for i < len(rest) && rest[i] != '/' && rest[i] != '?' && rest[i] != ',' {
			i++
		}
		if i < len(rest) && rest[i] == ',' {
			i++
			continue
		}
		break
	}
	if i == len(rest) {
		return -1
	}
	if rest[i] == '?' {
		return i
	}
	if j := strings.IndexByte(rest[i:], '?'); j >= 0 {
		return i + j
	}
	return -1
}

// QueryPairs splits a raw URI query string on '&' only, matching libpq/pgx.
func QueryPairs(rawQuery string) []string {
	if rawQuery == "" {
		return nil
	}
	return strings.Split(rawQuery, "&")
}

// SplitQueryPair splits a raw URI query pair at its first '='.
func SplitQueryPair(pair string) (rawKey, rawValue string, ok bool) {
	return strings.Cut(pair, "=")
}

// DecodeURI percent-decodes a URI component using libpq's rules: exactly two
// case-insensitive hex digits after '%', no %00, leading/trailing spaces
// trimmed, and interior spaces rejected.
func DecodeURI(raw string) (string, error) {
	var b strings.Builder
	b.Grow(len(raw))
	i := 0
	for i < len(raw) && raw[i] == ' ' {
		i++
	}
	for i < len(raw) && raw[i] != ' ' {
		if raw[i] != '%' {
			b.WriteByte(raw[i])
			i++
			continue
		}
		var hi, lo byte
		var ok1, ok2 bool
		if i+1 < len(raw) {
			hi, ok1 = hexDigit(raw[i+1])
		}
		if i+2 < len(raw) {
			lo, ok2 = hexDigit(raw[i+2])
		}
		if !ok1 || !ok2 {
			return "", errInvalidPercentEncoding
		}
		c := hi<<4 | lo
		if c == 0 {
			return "", errForbiddenPercentNUL
		}
		b.WriteByte(c)
		i += 3
	}
	for i < len(raw) && raw[i] == ' ' {
		i++
	}
	if i < len(raw) {
		return "", errUnexpectedSpace
	}
	return b.String(), nil
}

// DecodeURILenient is the non-failing best-effort decoder pgx uses for
// redaction: valid percent encodings are decoded and malformed input passes
// through unchanged so redaction can still recognize encoded keys.
func DecodeURILenient(raw string) string {
	raw = strings.Trim(raw, " ")
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); {
		if raw[i] == '%' && i+2 < len(raw) {
			hi, ok1 := hexDigit(raw[i+1])
			lo, ok2 := hexDigit(raw[i+2])
			if ok1 && ok2 {
				b.WriteByte(hi<<4 | lo)
				i += 3
				continue
			}
		}
		b.WriteByte(raw[i])
		i++
	}
	return b.String()
}

func hexDigit(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	}
	return 0, false
}

// KeywordToken is one libpq key=value pair. RawValue is the value bytes
// without surrounding quotes, escapes intact; DecodedValue is libpq-unescaped.
type KeywordToken struct {
	Key          string
	RawValue     string
	DecodedValue string
	Quoted       bool
	Raw          string
	Start        int
	End          int
}

// ScanKeywords tokenizes a libpq key=value connection string with pgx's
// escape rules. On malformed input it returns tokens parsed so far (including
// any partially scanned secret token) alongside the error so redaction can
// still mask credential material.
func ScanKeywords(s string) ([]KeywordToken, error) {
	if strings.IndexByte(s, 0) >= 0 {
		return nil, errors.New("forbidden NUL byte in connection string")
	}
	var tokens []KeywordToken
	i := 0
	for {
		i = skipKeywordSpace(s, i)
		if i >= len(s) {
			return tokens, nil
		}
		token, next, err := scanKeywordToken(s, i)
		if token != nil {
			tokens = append(tokens, *token)
		}
		if err != nil {
			return tokens, err
		}
		i = next
	}
}

func scanKeywordToken(s string, start int) (*KeywordToken, int, error) {
	eq := strings.IndexByte(s[start:], '=')
	if eq < 0 {
		return nil, len(s), errors.New(`invalid keyword/value: missing "="`)
	}
	eq += start
	key := strings.Trim(s[start:eq], keywordSpace)
	if key == "" {
		return nil, len(s), errors.New("invalid keyword/value: empty key")
	}
	if idx := strings.IndexAny(key, keywordSpace); idx >= 0 {
		return nil, len(s), fmt.Errorf(`missing "=" after %q in connection info string`, key[:idx])
	}
	valueStart := skipKeywordSpace(s, eq+1)
	if valueStart >= len(s) {
		tok := &KeywordToken{Key: key, Raw: s[start:], Start: start, End: len(s)}
		return tok, len(s), nil
	}
	if s[valueStart] == '\'' {
		return scanQuotedKeywordValue(s, start, key, valueStart)
	}
	tok := scanUnquotedKeywordValue(s, start, key, valueStart)
	return tok, tok.End, nil
}

func scanQuotedKeywordValue(s string, start int, key string, quoteIdx int) (*KeywordToken, int, error) {
	innerStart := quoteIdx + 1
	j := innerStart
	for j < len(s) {
		if s[j] == '\'' {
			raw := s[innerStart:j]
			tok := &KeywordToken{
				Key: key, RawValue: raw, DecodedValue: unescapeKeywordValue(raw),
				Quoted: true, Raw: s[start : j+1], Start: start, End: j + 1,
			}
			return tok, j + 1, nil
		}
		if s[j] == '\\' {
			j++
			if j >= len(s) {
				return nil, len(s), errors.New("unterminated quoted string in connection info string")
			}
		}
		j++
	}
	raw := s[innerStart:]
	tok := &KeywordToken{
		Key: key, RawValue: raw, DecodedValue: unescapeKeywordValue(raw),
		Quoted: true, Raw: s[start:], Start: start, End: len(s),
	}
	return tok, len(s), errors.New("unterminated quoted string in connection info string")
}

func scanUnquotedKeywordValue(s string, start int, key string, valueStart int) *KeywordToken {
	j := valueStart
	for j < len(s) {
		if isKeywordSpace(s[j]) {
			break
		}
		if s[j] == '\\' {
			j++
			if j >= len(s) {
				break
			}
		}
		j++
	}
	raw := s[valueStart:j]
	return &KeywordToken{
		Key: key, RawValue: raw, DecodedValue: unescapeKeywordValue(raw),
		Quoted: false, Raw: s[start:j], Start: start, End: j,
	}
}

func unescapeKeywordValue(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			if i == len(s) {
				break
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func skipKeywordSpace(s string, i int) int {
	for i < len(s) && isKeywordSpace(s[i]) {
		i++
	}
	return i
}

func isKeywordSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}
