package search

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"strings"
	"unicode"

	_ "modernc.org/sqlite"

	"github.com/lonegunmanb/erya/internal/dbmigrate"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/pgutil"
)

const (
	defaultQueryLimit = 20
	maxQueryLimit     = 200
)

var schemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS documents_meta (
		doc_id TEXT PRIMARY KEY,
		space_path TEXT NOT NULL,
		kind TEXT NOT NULL,
		entity_id TEXT,
		title TEXT NOT NULL,
		body TEXT NOT NULL,
		rev_id INTEGER,
		updated_cursor INTEGER
	)`,
	`CREATE VIRTUAL TABLE IF NOT EXISTS documents_fts USING fts5(
		doc_id UNINDEXED,
		title,
		body,
		tokenize='unicode61'
	)`,
	`CREATE TABLE IF NOT EXISTS projection_checkpoint (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		journal_epoch INTEGER NOT NULL,
		last_cursor INTEGER NOT NULL
	)`,
}

type SQLiteFTS5Backend struct {
	db *sql.DB
}

func OpenSQLiteFTS5(ctx context.Context, dbPath string) (*SQLiteFTS5Backend, error) {
	return OpenSQLiteFTS5WithOptions(ctx, dbPath, true)
}

func OpenSQLiteFTS5WithOptions(
	ctx context.Context,
	dbPath string,
	autoMigrate bool,
) (*SQLiteFTS5Backend, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("sqlite fts5 path must not be empty")
	}
	if !autoMigrate && dbPath != ":memory:" {
		if _, err := os.Stat(dbPath); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, dbmigrate.ErrSchemaNotInitialized
			}
			return nil, fmt.Errorf("stat sqlite fts5 %q: %w", dbPath, err)
		}
	}
	db, err := sql.Open("sqlite", sqliteDSN(dbPath))
	if err != nil {
		return nil, fmt.Errorf("open sqlite fts5 %q: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite fts5 %q: %w", dbPath, err)
	}
	if err := migrateSQLiteFTS5Schema(ctx, db, autoMigrate); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &SQLiteFTS5Backend{db: db}, nil
}

func sqliteDSN(dbPath string) string {
	sep := "?"
	if strings.Contains(dbPath, "?") {
		sep = "&"
	}
	return dbPath + sep + "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
}

func migrateSQLiteFTS5Schema(ctx context.Context, db *sql.DB, autoMigrate bool) error {
	migrations := Migrations()
	if autoMigrate {
		if _, err := dbmigrate.Migrate(
			ctx,
			db,
			pgutil.DialectSQLite,
			dbmigrate.ComponentSearch,
			migrations,
			dbmigrate.MigrateOptions{},
		); err != nil {
			return fmt.Errorf("migrate sqlite fts5 schema: %w", err)
		}
		return nil
	}
	if err := dbmigrate.CheckReady(
		ctx,
		db,
		pgutil.DialectSQLite,
		dbmigrate.ComponentSearch,
		migrations,
	); err != nil {
		return fmt.Errorf("check sqlite fts5 schema: %w", err)
	}
	return nil
}

func (b *SQLiteFTS5Backend) UpsertDocuments(ctx context.Context, docs []SearchDocument) error {
	if len(docs) == 0 {
		return nil
	}
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin upsert transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, doc := range docs {
		norm, normErr := normalizeDocument(doc, "")
		if normErr != nil {
			return normErr
		}
		if upsertErr := upsertDocumentTx(ctx, tx, norm); upsertErr != nil {
			return upsertErr
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit upsert transaction: %w", err)
	}
	return nil
}

func (b *SQLiteFTS5Backend) ReplaceSpaceDocuments(
	ctx context.Context,
	spacePath string,
	docs []SearchDocument,
) error {
	normSpace, err := domain.NormalizeSpacePath(spacePath)
	if err != nil {
		return fmt.Errorf("normalize replace space path %q: %w", spacePath, err)
	}
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin replace transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := deleteSpaceDocumentsTx(ctx, tx, normSpace); err != nil {
		return err
	}
	for _, doc := range docs {
		norm, normErr := normalizeDocument(doc, normSpace)
		if normErr != nil {
			return normErr
		}
		if upsertErr := upsertDocumentTx(ctx, tx, norm); upsertErr != nil {
			return upsertErr
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit replace transaction: %w", err)
	}
	return nil
}

func (b *SQLiteFTS5Backend) ResetAll(ctx context.Context) error {
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin reset transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []string{
		`DELETE FROM documents_fts`,
		`DELETE FROM documents_meta`,
		`DELETE FROM projection_checkpoint`,
	} {
		if _, execErr := tx.ExecContext(ctx, stmt); execErr != nil {
			return fmt.Errorf("reset sqlite fts5: %w", execErr)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit reset transaction: %w", err)
	}
	return nil
}

func (b *SQLiteFTS5Backend) LoadCheckpoint(ctx context.Context) (ProjectionCheckpoint, error) {
	var epoch, cursor int64
	err := b.db.QueryRowContext(
		ctx,
		`SELECT journal_epoch, last_cursor FROM projection_checkpoint WHERE id = 1`,
	).Scan(&epoch, &cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectionCheckpoint{}, nil
	}
	if err != nil {
		return ProjectionCheckpoint{}, fmt.Errorf("load projection checkpoint: %w", err)
	}
	epochValue, err := int64ToUint64Checked("journal_epoch", epoch)
	if err != nil {
		return ProjectionCheckpoint{}, fmt.Errorf("load projection checkpoint: %w", err)
	}
	cursorValue, err := int64ToUint64Checked("last_cursor", cursor)
	if err != nil {
		return ProjectionCheckpoint{}, fmt.Errorf("load projection checkpoint: %w", err)
	}
	return ProjectionCheckpoint{
		JournalEpoch: epochValue,
		LastCursor:   cursorValue,
	}, nil
}

func (b *SQLiteFTS5Backend) SaveCheckpoint(ctx context.Context, cp ProjectionCheckpoint) error {
	epoch, err := uint64ToInt64Checked("journal_epoch", cp.JournalEpoch)
	if err != nil {
		return fmt.Errorf("save projection checkpoint: %w", err)
	}
	cursor, err := uint64ToInt64Checked("last_cursor", cp.LastCursor)
	if err != nil {
		return fmt.Errorf("save projection checkpoint: %w", err)
	}
	_, err = b.db.ExecContext(
		ctx,
		`INSERT INTO projection_checkpoint (id, journal_epoch, last_cursor) VALUES (1, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   journal_epoch = excluded.journal_epoch,
		   last_cursor = excluded.last_cursor`,
		epoch, cursor,
	)
	if err != nil {
		return fmt.Errorf("save projection checkpoint: %w", err)
	}
	return nil
}

func (b *SQLiteFTS5Backend) Close() error {
	if err := b.db.Close(); err != nil {
		return fmt.Errorf("close sqlite fts5: %w", err)
	}
	return nil
}

func (b *SQLiteFTS5Backend) Query(ctx context.Context, q SearchQuery) (SearchResponse, error) {
	empty := SearchResponse{Hits: []SearchHit{}}
	tokens := strings.Fields(strings.TrimSpace(q.Query))
	allowed, denied := normalizeScopePrefixes(q.AllowedSpacePrefixes, q.DeniedVaultFencePrefixes)
	if len(tokens) == 0 || len(allowed) == 0 {
		return empty, nil
	}
	plan, ok := buildQueryPlan(q, tokens, allowed, denied)
	if !ok {
		return empty, nil
	}
	rows, err := b.db.QueryContext(ctx, plan.sql, plan.args...)
	if err != nil {
		return empty, fmt.Errorf("query projection documents: %w", err)
	}
	defer func() { _ = rows.Close() }()
	hits, err := scanHits(rows, plan)
	if err != nil {
		return empty, err
	}
	return SearchResponse{Hits: hits}, nil
}

func upsertDocumentTx(ctx context.Context, tx *sql.Tx, doc SearchDocument) error {
	revID, err := nullableUint64(doc.RevID)
	if err != nil {
		return fmt.Errorf("insert meta doc %q: %w", doc.DocID, err)
	}
	updatedCursor, err := uint64ToInt64Checked("updated_cursor", doc.UpdatedCursor)
	if err != nil {
		return fmt.Errorf("insert meta doc %q: %w", doc.DocID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM documents_fts WHERE doc_id = ?`, doc.DocID); err != nil {
		return fmt.Errorf("delete fts doc %q: %w", doc.DocID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM documents_meta WHERE doc_id = ?`, doc.DocID); err != nil {
		return fmt.Errorf("delete meta doc %q: %w", doc.DocID, err)
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO documents_meta
		 (doc_id, space_path, kind, entity_id, title, body, rev_id, updated_cursor)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		doc.DocID, doc.SpacePath, string(doc.Kind), doc.EntityID, doc.Title, doc.Body,
		revID, updatedCursor,
	); err != nil {
		return fmt.Errorf("insert meta doc %q: %w", doc.DocID, err)
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO documents_fts (doc_id, title, body) VALUES (?, ?, ?)`,
		doc.DocID, stemSearchText(doc.Title), stemSearchText(doc.Body),
	); err != nil {
		return fmt.Errorf("insert fts doc %q: %w", doc.DocID, err)
	}
	return nil
}

func int64ToUint64Checked(field string, value int64) (uint64, error) {
	if value < 0 {
		return 0, fmt.Errorf("sqlite fts5 %s must be non-negative: %d", field, value)
	}
	return uint64(value), nil
}

func uint64ToInt64Checked(field string, value uint64) (int64, error) {
	if value > math.MaxInt64 {
		return 0, fmt.Errorf("sqlite fts5 %s exceeds signed 64-bit range: %d", field, value)
	}
	return int64(value), nil
}

func nullableUint64(v uint64) (any, error) {
	if v == 0 {
		return nil, nil
	}
	return uint64ToInt64Checked("rev_id", v)
}

func deleteSpaceDocumentsTx(ctx context.Context, tx *sql.Tx, spacePath string) error {
	if _, err := tx.ExecContext(
		ctx,
		`DELETE FROM documents_fts WHERE doc_id IN
		 (SELECT doc_id FROM documents_meta WHERE space_path = ?)`,
		spacePath,
	); err != nil {
		return fmt.Errorf("delete fts docs for %q: %w", spacePath, err)
	}
	if _, err := tx.ExecContext(
		ctx, `DELETE FROM documents_meta WHERE space_path = ?`, spacePath,
	); err != nil {
		return fmt.Errorf("delete meta docs for %q: %w", spacePath, err)
	}
	return nil
}

func normalizeDocument(doc SearchDocument, fallbackSpace string) (SearchDocument, error) {
	rawPath := doc.SpacePath
	if strings.TrimSpace(rawPath) == "" && fallbackSpace != "" {
		rawPath = fallbackSpace
	}
	norm, err := domain.NormalizeSpacePath(rawPath)
	if err != nil {
		return SearchDocument{}, fmt.Errorf("normalize document %q space path %q: %w", doc.DocID, rawPath, err)
	}
	if fallbackSpace != "" && norm != fallbackSpace {
		return SearchDocument{}, fmt.Errorf(
			"document %q space path %q does not match replace target %q",
			doc.DocID, norm, fallbackSpace,
		)
	}
	doc.SpacePath = norm
	return doc, nil
}

type queryPlan struct {
	sql         string
	args        []any
	allowed     []string
	denied      []string
	spacePrefix string
	query       string
}

type scannedHit struct {
	docID     string
	spacePath string
	kind      string
	entityID  string
	title     string
	body      string
	revID     int64
	score     float64
}

func buildQueryPlan(
	q SearchQuery,
	tokens []string,
	allowed []string,
	denied []string,
) (queryPlan, bool) {
	scopeSQL, scopeArgs := buildScopeClause(allowed, denied)
	spacePrefix := ""
	if trimmed := strings.TrimSpace(q.SpacePrefix); trimmed != "" {
		norm, err := domain.NormalizeSpacePath(trimmed)
		if err != nil {
			return queryPlan{}, false
		}
		spacePrefix = norm
		prefixSQL, prefixArgs := withinClause("m.space_path", norm)
		scopeSQL = "(" + scopeSQL + " AND " + prefixSQL + ")"
		scopeArgs = append(scopeArgs, prefixArgs...)
	}
	kindSQL, kindArgs := buildKindClause(q.Kinds)
	subSQL, subArgs := buildSubstringClause(tokens)
	limit := clampLimit(q.Limit)
	ftsExpr := buildFTSExpr(tokens)
	plan := queryPlan{
		allowed: allowed, denied: denied, spacePrefix: spacePrefix, query: q.Query,
	}
	if ftsExpr != "" {
		plan.sql = fmt.Sprintf(`
			WITH fts_hits AS (
			  SELECT documents_fts.doc_id AS doc_id, -bm25(documents_fts) AS score
			  FROM documents_fts
			  JOIN documents_meta m ON m.doc_id = documents_fts.doc_id
			  WHERE documents_fts MATCH ? AND %s %s
			),
			sub_hits AS (
			  SELECT m.doc_id AS doc_id, 0.0 AS score
			  FROM documents_meta m
			  WHERE %s %s AND %s
			),
			merged AS (
			  SELECT doc_id, MAX(score) AS score FROM (
			    SELECT doc_id, score FROM fts_hits
			    UNION ALL
			    SELECT doc_id, score FROM sub_hits
			  ) GROUP BY doc_id
			)
			SELECT m.doc_id, m.space_path, m.kind, COALESCE(m.entity_id, ''), m.title, m.body,
			       COALESCE(m.rev_id, 0), merged.score
			FROM merged JOIN documents_meta m ON m.doc_id = merged.doc_id
			ORDER BY merged.score DESC, m.doc_id ASC
			LIMIT ?`, scopeSQL, kindSQL, scopeSQL, kindSQL, subSQL)
		plan.args = append(plan.args, ftsExpr)
		plan.args = append(plan.args, scopeArgs...)
		plan.args = append(plan.args, kindArgs...)
		plan.args = append(plan.args, scopeArgs...)
		plan.args = append(plan.args, kindArgs...)
		plan.args = append(plan.args, subArgs...)
		plan.args = append(plan.args, limit)
		return plan, true
	}
	plan.sql = fmt.Sprintf(`
		SELECT m.doc_id, m.space_path, m.kind, COALESCE(m.entity_id, ''), m.title, m.body,
		       COALESCE(m.rev_id, 0), 0.0
		FROM documents_meta m
		WHERE %s %s AND %s
		ORDER BY m.doc_id ASC
		LIMIT ?`, scopeSQL, kindSQL, subSQL)
	plan.args = append(plan.args, scopeArgs...)
	plan.args = append(plan.args, kindArgs...)
	plan.args = append(plan.args, subArgs...)
	plan.args = append(plan.args, limit)
	return plan, true
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return defaultQueryLimit
	}
	if limit > maxQueryLimit {
		return maxQueryLimit
	}
	return limit
}

func normalizeScopePrefixes(allowed, denied []string) ([]string, []string) {
	normAllowed := normalizePrefixList(allowed)
	normDenied := normalizePrefixList(denied)
	return normAllowed, normDenied
}

func normalizePrefixList(prefixes []string) []string {
	out := make([]string, 0, len(prefixes))
	seen := make(map[string]bool, len(prefixes))
	for _, raw := range prefixes {
		norm, err := domain.NormalizeSpacePath(raw)
		if err != nil || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out
}

func buildScopeClause(allowed, denied []string) (string, []any) {
	parts := make([]string, 0, len(allowed))
	args := make([]any, 0)
	for _, a := range allowed {
		withinSQL, withinArgs := withinClause("m.space_path", a)
		term := "(" + withinSQL
		args = append(args, withinArgs...)
		for _, d := range denied {
			if !domain.IsStrictAncestor(a, d) {
				continue
			}
			deniedSQL, deniedArgs := withinClause("m.space_path", d)
			term += " AND NOT (" + deniedSQL + ")"
			args = append(args, deniedArgs...)
		}
		term += ")"
		parts = append(parts, term)
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

func withinClause(column, prefix string) (string, []any) {
	if prefix == "/" {
		return "1=1", nil
	}
	pattern := escapeLike(prefix) + "/%"
	return "(" + column + " = ? OR " + column + ` LIKE ? ESCAPE '\')`, []any{prefix, pattern}
}

func escapeLike(value string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(value)
}

func buildKindClause(kinds []DocumentKind) (string, []any) {
	if len(kinds) == 0 {
		return "", nil
	}
	placeholders := make([]string, len(kinds))
	args := make([]any, len(kinds))
	for i, kind := range kinds {
		placeholders[i] = "?"
		args[i] = string(kind)
	}
	return "AND m.kind IN (" + strings.Join(placeholders, ", ") + ")", args
}

func buildFTSExpr(tokens []string) string {
	quoted := make([]string, 0, len(tokens))
	for _, token := range tokens {
		token = stemSearchText(token)
		if !hasSearchableRune(token) {
			continue
		}
		escaped := strings.ReplaceAll(token, `"`, `""`)
		quoted = append(quoted, `"`+escaped+`"`)
	}
	return strings.Join(quoted, " ")
}

func hasSearchableRune(token string) bool {
	for _, r := range token {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func stemSearchText(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	var word strings.Builder
	flush := func() {
		if word.Len() == 0 {
			return
		}
		out.WriteString(stemSearchToken(word.String()))
		word.Reset()
	}
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			word.WriteRune(r)
			continue
		}
		flush()
		out.WriteRune(r)
	}
	flush()
	return out.String()
}

func stemSearchToken(word string) string {
	if len(word) < 3 || !isASCIILetters(word) {
		return word
	}
	return stemEnglishWord(strings.ToLower(word))
}

func isASCIILetters(word string) bool {
	if word == "" {
		return false
	}
	for i := 0; i < len(word); i++ {
		c := word[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			continue
		}
		return false
	}
	return true
}

type suffixRule struct {
	suffix      string
	replacement string
}

var porterStep2Rules = []suffixRule{
	{"ization", "ize"},
	{"ational", "ate"},
	{"iveness", "ive"},
	{"fulness", "ful"},
	{"ousness", "ous"},
	{"biliti", "ble"},
	{"tional", "tion"},
	{"ousli", "ous"},
	{"entli", "ent"},
	{"alism", "al"},
	{"aliti", "al"},
	{"iviti", "ive"},
	{"ation", "ate"},
	{"logi", "log"},
	{"enci", "ence"},
	{"anci", "ance"},
	{"izer", "ize"},
	{"abli", "able"},
	{"alli", "al"},
	{"ator", "ate"},
	{"eli", "e"},
}

var porterStep3Rules = []suffixRule{
	{"icate", "ic"},
	{"ative", ""},
	{"alize", "al"},
	{"iciti", "ic"},
	{"ical", "ic"},
	{"ness", ""},
	{"ful", ""},
}

var porterStep4Rules = []suffixRule{
	{"ement", ""},
	{"ance", ""},
	{"ence", ""},
	{"able", ""},
	{"ible", ""},
	{"ment", ""},
	{"ant", ""},
	{"ent", ""},
	{"ism", ""},
	{"ate", ""},
	{"iti", ""},
	{"ous", ""},
	{"ive", ""},
	{"ize", ""},
	{"al", ""},
	{"er", ""},
	{"ic", ""},
}

func stemEnglishWord(word string) string {
	w := strings.ToLower(word)
	w = porterStep1a(w)
	w = porterStep1b(w)
	w = porterStep1c(w)
	w = applySuffixRules(w, porterStep2Rules, 0)
	w = applySuffixRules(w, porterStep3Rules, 0)
	w = porterStep4(w)
	w = porterStep5a(w)
	return porterStep5b(w)
}

func porterStep1a(w string) string {
	switch {
	case strings.HasSuffix(w, "sses"):
		return w[:len(w)-2]
	case strings.HasSuffix(w, "ies"):
		return w[:len(w)-2]
	case strings.HasSuffix(w, "ss"):
		return w
	case strings.HasSuffix(w, "s"):
		return w[:len(w)-1]
	default:
		return w
	}
}

func porterStep1b(w string) string {
	if strings.HasSuffix(w, "eed") {
		stem := w[:len(w)-3]
		if measure(stem) > 0 {
			return stem + "ee"
		}
		return w
	}
	if strings.HasSuffix(w, "ed") {
		stem := w[:len(w)-2]
		if containsVowel(stem) {
			return finishPorterStep1b(stem)
		}
		return w
	}
	if strings.HasSuffix(w, "ing") {
		stem := w[:len(w)-3]
		if containsVowel(stem) {
			return finishPorterStep1b(stem)
		}
	}
	return w
}

func finishPorterStep1b(stem string) string {
	if len(stem) >= 2 {
		switch stem[len(stem)-2:] {
		case "at", "bl", "iz":
			return stem + "e"
		}
	}
	if endsDoubleConsonant(stem) {
		last := stem[len(stem)-1]
		if last != 'l' && last != 's' && last != 'z' {
			return stem[:len(stem)-1]
		}
		return stem
	}
	if measure(stem) == 1 && endsCVC(stem) {
		return stem + "e"
	}
	return stem
}

func porterStep1c(w string) string {
	if !strings.HasSuffix(w, "y") {
		return w
	}
	stem := w[:len(w)-1]
	if containsVowel(stem) {
		return stem + "i"
	}
	return w
}

func applySuffixRules(w string, rules []suffixRule, minMeasure int) string {
	for _, rule := range rules {
		if !strings.HasSuffix(w, rule.suffix) {
			continue
		}
		stem := w[:len(w)-len(rule.suffix)]
		if measure(stem) <= minMeasure {
			return w
		}
		return stem + rule.replacement
	}
	return w
}

func porterStep4(w string) string {
	if strings.HasSuffix(w, "ion") {
		stem := w[:len(w)-3]
		if measure(stem) > 1 && (strings.HasSuffix(stem, "s") || strings.HasSuffix(stem, "t")) {
			return stem
		}
		return w
	}
	return applySuffixRules(w, porterStep4Rules, 1)
}

func porterStep5a(w string) string {
	if !strings.HasSuffix(w, "e") {
		return w
	}
	stem := w[:len(w)-1]
	m := measure(stem)
	if m > 1 || (m == 1 && !endsCVC(stem)) {
		return stem
	}
	return w
}

func porterStep5b(w string) string {
	if measure(w) > 1 && strings.HasSuffix(w, "ll") {
		return w[:len(w)-1]
	}
	return w
}

func measure(w string) int {
	m := 0
	i := 0
	for i < len(w) && !isVowelAt(w, i) {
		i++
	}
	for i < len(w) {
		for i < len(w) && isVowelAt(w, i) {
			i++
		}
		if i >= len(w) {
			break
		}
		m++
		for i < len(w) && !isVowelAt(w, i) {
			i++
		}
	}
	return m
}

func isVowelAt(w string, i int) bool {
	switch w[i] {
	case 'a', 'e', 'i', 'o', 'u':
		return true
	case 'y':
		return i > 0 && !isVowelAt(w, i-1)
	default:
		return false
	}
}

func containsVowel(w string) bool {
	for i := 0; i < len(w); i++ {
		if isVowelAt(w, i) {
			return true
		}
	}
	return false
}

func endsDoubleConsonant(w string) bool {
	if len(w) < 2 || w[len(w)-1] != w[len(w)-2] {
		return false
	}
	return !isVowelAt(w, len(w)-1)
}

func endsCVC(w string) bool {
	if len(w) < 3 {
		return false
	}
	last := len(w) - 1
	if isVowelAt(w, last) || !isVowelAt(w, last-1) || isVowelAt(w, last-2) {
		return false
	}
	return w[last] != 'w' && w[last] != 'x' && w[last] != 'y'
}

func buildSubstringClause(tokens []string) (string, []any) {
	parts := make([]string, len(tokens))
	args := make([]any, len(tokens))
	for i, token := range tokens {
		parts[i] = `INSTR(lower(m.title || ' ' || m.body), lower(?)) > 0`
		args[i] = token
	}
	return strings.Join(parts, " AND "), args
}

func scanHits(rows *sql.Rows, plan queryPlan) ([]SearchHit, error) {
	hits := make([]SearchHit, 0)
	for rows.Next() {
		var row scannedHit
		if err := rows.Scan(
			&row.docID, &row.spacePath, &row.kind, &row.entityID,
			&row.title, &row.body, &row.revID, &row.score,
		); err != nil {
			return nil, fmt.Errorf("scan projection hit: %w", err)
		}
		if !rowInQueryScope(row.spacePath, plan) {
			continue
		}
		hits = append(hits, SearchHit{
			DocID:     row.docID,
			SpacePath: row.spacePath,
			Kind:      DocumentKind(row.kind),
			EntityID:  row.entityID,
			Title:     row.title,
			Snippet:   makeSnippet(row.title, row.body, plan.query),
			RevID:     uint64(max(row.revID, 0)),
			Score:     row.score,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate projection hits: %w", err)
	}
	return hits, nil
}

func rowInQueryScope(spacePath string, plan queryPlan) bool {
	if !domain.MatchSearchScope(spacePath, plan.allowed, plan.denied) {
		return false
	}
	if plan.spacePrefix == "" {
		return true
	}
	return domain.MatchSearchScope(spacePath, []string{plan.spacePrefix}, nil)
}

func makeSnippet(title, body, query string) string {
	if snippet, found := extractSnippetWindow(body, query); found {
		return snippet
	}
	if snippet, found := extractSnippetWindow(title, query); found {
		return snippet
	}
	if strings.TrimSpace(body) != "" {
		return truncateRunes(body)
	}
	return truncateRunes(title)
}

func extractSnippetWindow(text, query string) (string, bool) {
	textRunes := []rune(text)
	if len(textRunes) == 0 {
		return "", false
	}
	lowerRunes := []rune(strings.ToLower(text))
	index := findRuneIndex(lowerRunes, strings.ToLower(strings.TrimSpace(query)))
	if index < 0 {
		for _, token := range strings.Fields(strings.ToLower(query)) {
			if tokenIndex := findRuneIndex(lowerRunes, token); tokenIndex >= 0 {
				index = tokenIndex
				break
			}
		}
	}
	if index < 0 {
		return "", false
	}
	return windowAround(textRunes, index), true
}

func findRuneIndex(haystack []rune, needle string) int {
	needleRunes := []rune(needle)
	if len(needleRunes) == 0 {
		return 0
	}
	for i := 0; i+len(needleRunes) <= len(haystack); i++ {
		if runesEqual(haystack[i:i+len(needleRunes)], needleRunes) {
			return i
		}
	}
	return -1
}

func runesEqual(a, b []rune) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func windowAround(runes []rune, index int) string {
	const (
		window = 120
		lead   = 30
	)
	if len(runes) <= window {
		return string(runes)
	}
	start := max(index-lead, 0)
	end := start + window
	if end > len(runes) {
		end = len(runes)
		start = max(end-window, 0)
	}
	snippet := string(runes[start:end])
	if start > 0 {
		snippet = "…" + snippet
	}
	if end < len(runes) {
		snippet += "…"
	}
	return snippet
}

func truncateRunes(text string) string {
	return windowAround([]rune(text), 0)
}
