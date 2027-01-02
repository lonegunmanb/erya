// Package pgutil provides shared pure-Go PostgreSQL plumbing for erya: pool
// opening with ping probing, fail-closed DSN redaction, SQL placeholder
// rebinding, and cross-dialect error classification.
package pgutil

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/lonegunmanb/erya/internal/pgutil/dsnparse"
)

const (
	redactedValue = "xxxxx"

	defaultMaxOpenConns    = 10
	defaultMaxIdleConns    = 5
	defaultConnMaxLifetime = 30 * time.Minute
	defaultPingTimeout     = 5 * time.Second
)

// PoolOptions configures the database/sql pool opened by OpenDB. Zero values
// are replaced by deterministic defaults.
type PoolOptions struct {
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	PingTimeout     time.Duration
}

func (o PoolOptions) withDefaults() PoolOptions {
	if o.MaxOpenConns <= 0 {
		o.MaxOpenConns = defaultMaxOpenConns
	}
	if o.MaxIdleConns <= 0 {
		o.MaxIdleConns = defaultMaxIdleConns
	}
	if o.ConnMaxLifetime <= 0 {
		o.ConnMaxLifetime = defaultConnMaxLifetime
	}
	if o.PingTimeout <= 0 {
		o.PingTimeout = defaultPingTimeout
	}
	return o
}

// OpenDB opens a pgx-backed *sql.DB for dsn, applies PoolOptions defaults,
// and verifies connectivity with a bounded PingContext. Failures are
// sanitized so no credential material escapes to callers or logs.
func OpenDB(ctx context.Context, dsn string, opts PoolOptions) (*sql.DB, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("pgutil: PostgreSQL DSN is required")
	}
	opts = opts.withDefaults()

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, sanitizeOpenError("pgutil: open postgres database", err, dsn)
	}
	db.SetMaxOpenConns(opts.MaxOpenConns)
	db.SetMaxIdleConns(opts.MaxIdleConns)
	db.SetConnMaxLifetime(opts.ConnMaxLifetime)

	pingCtx, cancel := context.WithTimeout(ctx, opts.PingTimeout)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, sanitizeOpenError("pgutil: ping postgres database", err, dsn)
	}
	return db, nil
}

func sanitizeOpenError(prefix string, err error, dsn string) error {
	var parseErr *pgconn.ParseConfigError
	if errors.As(err, &parseErr) || urlCredentialBoundariesAmbiguous(dsn) {
		return fmt.Errorf("%s (%s): invalid PostgreSQL connection string", prefix, RedactDSN(dsn))
	}
	return SanitizeError(fmt.Errorf("%s (%s): %w", prefix, RedactDSN(dsn), err), dsn)
}

// RedactDSN masks password material in PostgreSQL URL and libpq key=value
// DSNs. Malformed or ambiguous URLs fail closed by stripping credential and
// host text so an unparseable credential can never be echoed verbatim.
func RedactDSN(dsn string) string {
	if dsn == "" {
		return dsn
	}
	if dsnparse.IsURL(dsn) {
		return redactURLDSN(dsn)
	}
	return redactKeywordValueDSN(dsn)
}

func redactURLDSN(dsn string) string {
	scheme, rest, ok := dsnparse.SplitScheme(dsn)
	if !ok {
		return redactedValue
	}
	userinfo, afterUser, hasUser := dsnparse.SplitUserinfo(rest)
	if !hasUser {
		if hasForbiddenURLBytes(rest) || hasInvalidPercentEscape(rest) || hasAtBeforeQuery(rest) {
			return scheme + "://" + redactedValue
		}
		return scheme + "://" + redactURLTail(rest)
	}
	if hasAtBeforeQuery(afterUser) {
		return scheme + "://" + redactedValue
	}
	tail := urlTailFrom(afterUser)
	if hasForbiddenURLBytes(tail) || hasInvalidPercentEscape(tail) {
		return scheme + "://" + redactedValue
	}
	authorityRest := afterUser[:len(afterUser)-len(tail)]
	if hasForbiddenURLBytes(userinfo) || hasInvalidPercentEscape(userinfo) ||
		hasForbiddenURLBytes(authorityRest) || hasInvalidPercentEscape(authorityRest) ||
		!validUserinfo(userinfo) {
		return scheme + "://" + redactedValue + redactURLTail(tail)
	}
	return scheme + "://" + redactUserinfo(userinfo) + "@" + redactURLTail(afterUser)
}

func urlCredentialBoundariesAmbiguous(dsn string) bool {
	if !dsnparse.IsURL(dsn) {
		return false
	}
	_, rest, ok := dsnparse.SplitScheme(dsn)
	if !ok {
		return true
	}
	userinfo, afterUser, hasUser := dsnparse.SplitUserinfo(rest)
	if !hasUser {
		return hasForbiddenURLBytes(rest) || hasInvalidPercentEscape(rest) || hasAtBeforeQuery(rest)
	}
	if hasAtBeforeQuery(afterUser) {
		return true
	}
	tail := urlTailFrom(afterUser)
	authorityRest := afterUser[:len(afterUser)-len(tail)]
	return hasForbiddenURLBytes(tail) || hasInvalidPercentEscape(tail) ||
		hasForbiddenURLBytes(userinfo) || hasInvalidPercentEscape(userinfo) ||
		hasForbiddenURLBytes(authorityRest) || hasInvalidPercentEscape(authorityRest) ||
		!validUserinfo(userinfo)
}

func hasForbiddenURLBytes(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c == 0x7f || c == '"' || c == '\\' {
			return true
		}
	}
	return false
}

func hasInvalidPercentEscape(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			continue
		}
		if i+2 >= len(s) || !isHexDigit(s[i+1]) || !isHexDigit(s[i+2]) {
			return true
		}
		if s[i+1] == '0' && s[i+2] == '0' {
			return true
		}
		i += 2
	}
	return false
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func hasAtBeforeQuery(s string) bool {
	pre := s
	if q := dsnparse.QueryStart(s); q >= 0 {
		pre = s[:q]
	}
	return strings.Contains(pre, "@")
}

func urlTailFrom(s string) string {
	if idx := strings.IndexAny(s, "/?"); idx >= 0 {
		return s[idx:]
	}
	return ""
}

func validUserinfo(userinfo string) bool {
	user, pass, hasPass := strings.Cut(userinfo, ":")
	if _, err := dsnparse.DecodeURI(user); err != nil {
		return false
	}
	if hasPass {
		if _, err := dsnparse.DecodeURI(pass); err != nil {
			return false
		}
	}
	return true
}

func redactUserinfo(userinfo string) string {
	user, _, hasPass := strings.Cut(userinfo, ":")
	if !hasPass {
		return userinfo
	}
	return user + ":" + redactedValue
}

func redactURLTail(tail string) string {
	q := strings.IndexByte(tail, '?')
	if q < 0 {
		return tail
	}
	return tail[:q+1] + redactRawQuery(tail[q+1:])
}

func redactRawQuery(rawQuery string) string {
	pairs := dsnparse.QueryPairs(rawQuery)
	changed := false
	for i, pair := range pairs {
		rawKey, _, ok := dsnparse.SplitQueryPair(pair)
		if !ok {
			continue
		}
		if isPasswordKey(dsnparse.DecodeURILenient(rawKey)) {
			pairs[i] = rawKey + "=" + redactedValue
			changed = true
		}
	}
	if !changed {
		return rawQuery
	}
	return strings.Join(pairs, "&")
}

func redactKeywordValueDSN(dsn string) string {
	tokens, err := dsnparse.ScanKeywords(dsn)
	if err != nil {
		return redactedValue
	}
	var b strings.Builder
	last := 0
	for _, tok := range tokens {
		b.WriteString(dsn[last:tok.Start])
		if isPasswordKey(tok.Key) {
			b.WriteString(tok.Key + "='" + redactedValue + "'")
		} else {
			b.WriteString(tok.Raw)
		}
		last = tok.End
	}
	b.WriteString(dsn[last:])
	return b.String()
}

func isSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

func isPasswordKey(key string) bool {
	return strings.EqualFold(key, "password") || strings.EqualFold(key, "sslpassword")
}

// SanitizeError removes credential material derived from dsn from err's text.
// It preserves error wrapping while returning the original error unchanged
// when nothing sensitive appears.
func SanitizeError(err error, dsn string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	sanitized := msg
	if dsn != "" {
		sanitized = strings.ReplaceAll(sanitized, dsn, RedactDSN(dsn))
	}
	for _, secret := range dsnSecretVariants(dsn) {
		sanitized = strings.ReplaceAll(sanitized, secret, redactedValue)
	}
	if sanitized == msg {
		return err
	}
	return &sanitizedError{msg: sanitized, err: err}
}

type sanitizedError struct {
	msg string
	err error
}

func (e *sanitizedError) Error() string { return e.msg }

func (e *sanitizedError) Unwrap() error { return e.err }

func dsnSecretVariants(dsn string) []string {
	if dsn == "" {
		return nil
	}
	var raw []string
	if dsnparse.IsURL(dsn) {
		raw = append(raw, urlDSNSecrets(dsn)...)
	} else {
		raw = append(raw, keywordValueDSNSecrets(dsn)...)
	}
	return expandSecretVariants(raw)
}

func urlDSNSecrets(dsn string) []string {
	_, rest, ok := dsnparse.SplitScheme(dsn)
	if !ok {
		return nil
	}
	var secrets []string
	userinfo, afterUser, hasUser := dsnparse.SplitUserinfo(rest)
	if hasUser {
		if _, pass, hasPass := strings.Cut(userinfo, ":"); hasPass && pass != "" {
			secrets = appendSecretForms(secrets, pass)
		}
	}
	scan := rest
	if hasUser {
		scan = afterUser
	}
	q := dsnparse.QueryStart(scan)
	if q < 0 {
		return secrets
	}
	for _, pair := range dsnparse.QueryPairs(scan[q+1:]) {
		rawKey, rawValue, hasValue := dsnparse.SplitQueryPair(pair)
		if !hasValue || rawValue == "" {
			continue
		}
		if isPasswordKey(dsnparse.DecodeURILenient(rawKey)) {
			secrets = appendSecretForms(secrets, rawValue)
		}
	}
	return secrets
}

func appendSecretForms(secrets []string, raw string) []string {
	secrets = append(secrets, raw)
	if decoded, err := dsnparse.DecodeURI(raw); err == nil {
		return append(secrets, decoded)
	}
	return append(secrets, dsnparse.DecodeURILenient(raw))
}

func keywordValueDSNSecrets(dsn string) []string {
	tokens, _ := dsnparse.ScanKeywords(dsn)
	var secrets []string
	for _, tok := range tokens {
		if !isPasswordKey(tok.Key) || tok.RawValue == "" {
			continue
		}
		secrets = append(secrets, tok.RawValue)
		if tok.DecodedValue != "" {
			secrets = append(secrets, tok.DecodedValue)
		}
	}
	return secrets
}

func expandSecretVariants(raw []string) []string {
	seen := make(map[string]struct{}, len(raw))
	var out []string
	add := func(s string) {
		if s == "" {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	for _, secret := range raw {
		if secret == "" {
			continue
		}
		candidates := []string{secret}
		if unescaped, err := url.QueryUnescape(secret); err == nil && unescaped != secret {
			candidates = append(candidates, unescaped)
		}
		for _, candidate := range candidates {
			quoted := strconv.Quote(candidate)
			add(candidate)
			add(url.QueryEscape(candidate))
			add(url.PathEscape(candidate))
			add(quoted[1 : len(quoted)-1])
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}
