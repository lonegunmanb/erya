package collab

import (
	"strings"
	"testing"
	"time"
)

// TestWikiProposalCandidates_ScopedQueryUsesEntityIndex proves the scoped
// candidate query seeks idx_wiki_proposals_entity_status instead of scanning
// the global proposal backlog when a limit is applied.
func TestWikiProposalCandidates_ScopedQueryUsesEntityIndex(t *testing.T) {
	t.Parallel()
	store, err := OpenSQLiteStore(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	sqlite, ok := store.(*sqliteStore)
	if !ok {
		t.Fatalf("unexpected store type %T", store)
	}
	rows, err := sqlite.db.QueryContext(t.Context(),
		"EXPLAIN QUERY PLAN "+wikiProposalCandidatesQuery(true),
		string(ProposalPending), string(ProposalApproving),
		formatTime(time.Now().UTC()), `["person:inbox-source"]`, 1, 1)
	if err != nil {
		t.Fatalf("explain scoped candidate query: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var details []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatalf("scan query plan: %v", err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate query plan: %v", err)
	}
	plan := strings.Join(details, " | ")
	if !strings.Contains(plan, "SEARCH wiki_proposals USING") ||
		!strings.Contains(plan, "idx_wiki_proposals_entity_status") {
		t.Fatalf("scoped candidate query does not seek the entity/status index: %s", plan)
	}
}
