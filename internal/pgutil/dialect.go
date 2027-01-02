package pgutil

import (
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// Dialect identifies the SQL dialect targeted by a storage backend.
type Dialect string

const (
	DialectSQLite   Dialect = "sqlite"
	DialectPostgres Dialect = "postgres"
)

// Rebind rewrites positional '?' placeholders into PostgreSQL $1..$N
// placeholders for DialectPostgres. DialectSQLite queries are returned
// unchanged. The scanner skips single-quoted and E'...' strings (including
// newline continuations), dollar-quoted strings, double-quoted identifiers,
// identifiers containing '$', line comments, and nested block comments.
func Rebind(dialect Dialect, query string) string {
	if dialect != DialectPostgres {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 8)
	argIndex := 1
	for i := 0; i < len(query); {
		c := query[i]
		switch {
		case c == '?':
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(argIndex))
			argIndex++
			i++
		case c == '\'':
			i = copySingleQuoted(&b, query, i, false)
		case (c == 'e' || c == 'E') && i+1 < len(query) && query[i+1] == '\'' && isEscapeStringPrefix(query, i):
			b.WriteByte(c)
			i = copySingleQuoted(&b, query, i+1, true)
		case c == '"':
			i = copyDoubleQuoted(&b, query, i)
		case c == '-' && i+1 < len(query) && query[i+1] == '-':
			i = copyLineComment(&b, query, i)
		case c == '/' && i+1 < len(query) && query[i+1] == '*':
			i = copyBlockComment(&b, query, i)
		case c == '$':
			end, ok := dollarQuoteEnd(query, i)
			if !ok {
				b.WriteByte(c)
				i++
				continue
			}
			if end < 0 {
				end = len(query)
			}
			b.WriteString(query[i:end])
			i = end
		case isIdentifierStart(c):
			i = copyIdentifier(&b, query, i)
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

func isEscapeStringPrefix(query string, idx int) bool {
	if idx == 0 {
		return true
	}
	return !isIdentifierByte(query[idx-1])
}

func isIdentifierStart(c byte) bool {
	return c == '_' || c >= 0x80 || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentifierByte(c byte) bool {
	return isIdentifierStart(c) || (c >= '0' && c <= '9') || c == '$'
}

func copyIdentifier(b *strings.Builder, query string, start int) int {
	i := start + 1
	for i < len(query) && isIdentifierByte(query[i]) {
		i++
	}
	b.WriteString(query[start:i])
	return i
}

func copySingleQuoted(b *strings.Builder, query string, quoteIdx int, escape bool) int {
	i := quoteIdx + 1
	for {
		for i < len(query) {
			c := query[i]
			if escape && c == '\\' {
				i += 2
				if i > len(query) {
					i = len(query)
				}
				continue
			}
			if c == '\'' {
				if i+1 < len(query) && query[i+1] == '\'' {
					i += 2
					continue
				}
				i++
				if next, ok := stringContinuation(query, i); ok {
					i = next + 1
					continue
				}
				b.WriteString(query[quoteIdx:i])
				return i
			}
			i++
		}
		b.WriteString(query[quoteIdx:])
		return len(query)
	}
}

func stringContinuation(query string, i int) (int, bool) {
	j := i
	hasNewline := false
	for j < len(query) && isSpaceByte(query[j]) {
		if query[j] == '\n' || query[j] == '\r' {
			hasNewline = true
		}
		j++
	}
	if hasNewline && j < len(query) && query[j] == '\'' {
		return j, true
	}
	return 0, false
}

func copyDoubleQuoted(b *strings.Builder, query string, quoteIdx int) int {
	i := quoteIdx + 1
	for i < len(query) {
		if query[i] == '"' {
			if i+1 < len(query) && query[i+1] == '"' {
				i += 2
				continue
			}
			i++
			b.WriteString(query[quoteIdx:i])
			return i
		}
		i++
	}
	b.WriteString(query[quoteIdx:])
	return len(query)
}

func copyLineComment(b *strings.Builder, query string, dashIdx int) int {
	i := dashIdx + len("--")
	for i < len(query) && query[i] != '\n' && query[i] != '\r' {
		i++
	}
	if i < len(query) {
		i++
	}
	b.WriteString(query[dashIdx:i])
	return i
}

func copyBlockComment(b *strings.Builder, query string, slashIdx int) int {
	depth := 0
	i := slashIdx
	for i < len(query) {
		if query[i] == '/' && i+1 < len(query) && query[i+1] == '*' {
			depth++
			i += 2
			continue
		}
		if query[i] == '*' && i+1 < len(query) && query[i+1] == '/' {
			depth--
			i += 2
			if depth == 0 {
				break
			}
			continue
		}
		i++
	}
	b.WriteString(query[slashIdx:i])
	return i
}

// dollarQuoteEnd returns the end offset of the dollar-quoted string starting
// at dollarIdx. ok is false when the '$' does not open a dollar quote; end is
// -1 when the dollar quote is unterminated and consumes the rest of query.
func dollarQuoteEnd(query string, dollarIdx int) (end int, ok bool) {
	j := dollarIdx + 1
	for j < len(query) && isDollarTagByte(query[j]) {
		j++
	}
	if j >= len(query) || query[j] != '$' {
		return 0, false
	}
	if j > dollarIdx+1 && query[dollarIdx+1] >= '0' && query[dollarIdx+1] <= '9' {
		return 0, false
	}
	delim := query[dollarIdx : j+1]
	offset := strings.Index(query[j+1:], delim)
	if offset < 0 {
		return -1, true
	}
	return j + 1 + offset + len(delim), true
}

func isDollarTagByte(c byte) bool {
	return c == '_' || c >= 0x80 ||
		(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

const (
	sqliteConstraintPrimaryKey = 1555
	sqliteConstraintForeignKey = 787
	sqliteConstraintUnique     = 2067
)

type driverCode struct {
	pgState    string
	sqliteCode int
	hasPG      bool
	hasSQLite  bool
}

func driverErrorCode(err error) driverCode {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr != nil && pgErr.Code != "" {
		return driverCode{pgState: pgErr.Code, hasPG: true}
	}
	var stateful interface{ SQLState() string }
	if errors.As(err, &stateful) && stateful != nil {
		if state := stateful.SQLState(); state != "" {
			return driverCode{pgState: state, hasPG: true}
		}
	}
	var coder interface{ Code() int }
	if errors.As(err, &coder) && coder != nil {
		if code := coder.Code(); code != 0 {
			return driverCode{sqliteCode: code, hasSQLite: true}
		}
	}
	return driverCode{}
}

// IsUniqueViolation reports whether err is a PostgreSQL 23505 or SQLite
// UNIQUE/PRIMARY KEY constraint violation. Driver codes are authoritative;
// message text is only consulted when no driver code is present.
func IsUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	code := driverErrorCode(err)
	if code.hasPG {
		return code.pgState == "23505"
	}
	if code.hasSQLite {
		return code.sqliteCode == sqliteConstraintUnique || code.sqliteCode == sqliteConstraintPrimaryKey
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint failed") ||
		strings.Contains(msg, "primary key constraint failed") ||
		strings.Contains(msg, "sqlite_constraint_unique") ||
		strings.Contains(msg, "sqlite_constraint_primarykey") ||
		strings.Contains(msg, "duplicate key value violates unique constraint")
}

// IsForeignKeyViolation reports whether err is a PostgreSQL 23503 or SQLite
// FOREIGN KEY constraint violation. Driver codes are authoritative.
func IsForeignKeyViolation(err error) bool {
	if err == nil {
		return false
	}
	code := driverErrorCode(err)
	if code.hasPG {
		return code.pgState == "23503"
	}
	if code.hasSQLite {
		return code.sqliteCode == sqliteConstraintForeignKey
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "foreign key constraint failed") ||
		strings.Contains(msg, "sqlite_constraint_foreignkey")
}

// IsRetryable reports whether err is a PostgreSQL serialization failure or
// deadlock, or a SQLite busy/locked condition. Driver codes are authoritative.
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	code := driverErrorCode(err)
	if code.hasPG {
		return code.pgState == "40001" || code.pgState == "40P01"
	}
	if code.hasSQLite {
		primary := code.sqliteCode & 0xff
		return code.sqliteCode > 0 && (primary == 5 || primary == 6)
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") ||
		strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked") ||
		strings.Contains(msg, "database schema is locked") ||
		strings.Contains(msg, "could not serialize access") ||
		strings.Contains(msg, "deadlock detected")
}
