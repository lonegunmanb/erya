package collab_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/protocol"
	_ "modernc.org/sqlite"
)

type grammarCorpus struct {
	Version    int              `json:"version"`
	Parsing    []parseCase      `json:"parsing"`
	CommonMark []parseCase      `json:"commonmark"`
	Invalid    []diagnosticCase `json:"invalid"`
	Redaction  []redactionCase  `json:"redaction"`
}

type parseCase struct {
	Name       string         `json:"name"`
	Markdown   string         `json:"markdown"`
	Arities    map[string]int `json:"predicate_arities"`
	Primitives []primitive    `json:"primitives"`
	Backfill   *struct {
		Bindings []struct {
			Primitive     int    `json:"primitive"`
			ClaimID       string `json:"claim_id"`
			LinkID        string `json:"link_id"`
			ObservationID string `json:"observation_id"`
		} `json:"bindings"`
		Markdown string `json:"markdown"`
	} `json:"backfill"`
}

type primitive struct {
	Raw           string                   `json:"raw"`
	Kind          collab.PrimitiveKind     `json:"kind"`
	Start         int                      `json:"start"`
	End           int                      `json:"end"`
	Line          int                      `json:"line"`
	Col           int                      `json:"col"`
	EntityID      string                   `json:"entity_id"`
	Predicate     string                   `json:"predicate"`
	Direction     collab.RelationDirection `json:"direction"`
	Args          []collab.PrimitiveArg    `json:"args"`
	Negative      bool                     `json:"negative"`
	ClaimID       string                   `json:"claim_id"`
	LinkID        string                   `json:"link_id"`
	ObservationID string                   `json:"observation_id"`
	Text          string                   `json:"text"`
}

func (want primitive) parsed() collab.ParsedPrimitive {
	return collab.ParsedPrimitive{
		Kind: want.Kind, Start: want.Start, End: want.End, Line: want.Line, Col: want.Col,
		EntityID: want.EntityID, Predicate: want.Predicate, Direction: want.Direction, Args: want.Args,
		Negative: want.Negative, ClaimID: want.ClaimID, LinkID: want.LinkID,
		ObservationID: want.ObservationID, Text: want.Text,
	}
}

type diagnosticCase struct {
	Name       string                 `json:"name"`
	Markdown   string                 `json:"markdown"`
	Arities    map[string]int         `json:"predicate_arities"`
	Diagnostic collab.ValidationError `json:"diagnostic"`
}

type redactionCase struct {
	Name                 string           `json:"name"`
	Markdown             string           `json:"markdown"`
	EntityID             string           `json:"entity_id"`
	ReadableEntities     []string         `json:"readable_entities"`
	ReadableObservations []string         `json:"readable_observations"`
	VisibleActiveLinks   []string         `json:"visible_active_links"`
	NilPolicy            bool             `json:"nil_policy"`
	RedactedMarkdown     string           `json:"redacted_markdown"`
	HasRedacted          bool             `json:"has_redacted"`
	Forbidden            []string         `json:"forbidden"`
	Headings             []collab.Heading `json:"headings"`
	Rerender             *struct {
		Markdown         string   `json:"markdown"`
		RedactedMarkdown string   `json:"redacted_markdown"`
		Forbidden        []string `json:"forbidden"`
	} `json:"rerender"`
}

func loadCorpus(t *testing.T) grammarCorpus {
	t.Helper()
	raw, err := os.ReadFile("testdata/grammar_corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus grammarCorpus
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&corpus); err != nil {
		t.Fatalf("decode shared grammar corpus: %v", err)
	}
	return corpus
}

func TestGrammarCorpus_FixtureIntegrity(t *testing.T) {
	t.Parallel()
	corpus := loadCorpus(t)
	if corpus.Version != 1 || len(corpus.Parsing) == 0 || len(corpus.CommonMark) == 0 ||
		len(corpus.Invalid) == 0 || len(corpus.Redaction) == 0 {
		t.Fatalf("missing version 1 corpus groups")
	}
	for _, group := range [][]parseCase{corpus.Parsing, corpus.CommonMark} {
		for _, tc := range group {
			end := 0
			for _, want := range tc.Primitives {
				if want.Start < end || want.End <= want.Start || want.End > len(tc.Markdown) ||
					tc.Markdown[want.Start:want.End] != want.Raw {
					t.Fatalf("%s: invalid source span [%d:%d] for %q", tc.Name, want.Start, want.End, want.Raw)
				}
				end = want.End
			}
			if tc.Backfill != nil {
				for _, binding := range tc.Backfill.Bindings {
					if binding.Primitive < 0 || binding.Primitive >= len(tc.Primitives) {
						t.Fatalf("%s: binding points to missing primitive %d", tc.Name, binding.Primitive)
					}
				}
			}
		}
	}
	for _, tc := range corpus.Redaction {
		if tc.HasRedacted != (tc.Markdown != tc.RedactedMarkdown) {
			t.Errorf("%s: has_redacted disagrees with the golden Markdown", tc.Name)
		}
		for _, forbidden := range tc.Forbidden {
			if forbidden == "" || !strings.Contains(tc.Markdown, forbidden) || strings.Contains(tc.RedactedMarkdown, forbidden) {
				t.Errorf("%s: ineffective forbidden substring %q", tc.Name, forbidden)
			}
		}
	}
}

func withArities(arities map[string]int) func(string) (int, bool) {
	return func(predicate string) (int, bool) {
		arity, ok := arities[predicate]
		return arity, ok
	}
}

func assertParsed(t *testing.T, tc parseCase) []collab.ParsedPrimitive {
	t.Helper()
	got, diagnostics := collab.ParseWikiMarkdown(tc.Markdown, withArities(tc.Arities))
	if len(diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diagnostics)
	}
	if len(got) != len(tc.Primitives) {
		t.Fatalf("parsed %d primitives, want %d: %+v", len(got), len(tc.Primitives), got)
	}
	for i, want := range tc.Primitives {
		actual, expected := got[i], want.parsed()
		if !slices.Equal(actual.Args, expected.Args) {
			t.Errorf("primitive %d args = %+v, want %+v", i, actual.Args, expected.Args)
		}
		actual.Args, expected.Args = nil, nil
		if !reflect.DeepEqual(actual, expected) {
			t.Errorf("primitive %d for %q\n got %+v\nwant %+v", i, want.Raw, actual, expected)
		}
	}
	return got
}

func TestGrammar_ParseAllFourPrimitivesAndBackfill(t *testing.T) {
	t.Parallel()
	for _, tc := range loadCorpus(t).Parsing {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			t.Skip("pending implementation in next worker")
			parsed := assertParsed(t, tc)
			if tc.Backfill == nil {
				return
			}
			assertBackfill(t, tc, parsed)
		})
	}
}

func assertBackfill(t *testing.T, tc parseCase, parsed []collab.ParsedPrimitive) {
	t.Helper()
	for _, binding := range tc.Backfill.Bindings {
		p := &parsed[binding.Primitive]
		p.ClaimID, p.LinkID = binding.ClaimID, binding.LinkID
		if binding.ObservationID != "" {
			p.ObservationID = binding.ObservationID
		}
	}
	got, err := collab.BackfillWikiMarkdown(tc.Markdown, parsed)
	if err != nil || got != tc.Backfill.Markdown {
		t.Fatalf("backfill error = %v\n got %q\nwant %q", err, got, tc.Backfill.Markdown)
	}

	// Reparse fresh source spans and ensure a second rewrite is byte identical.
	reparsed, diagnostics := collab.ParseWikiMarkdown(got, withArities(tc.Arities))
	if len(diagnostics) != 0 || len(reparsed) != len(parsed) {
		t.Fatalf("backfill did not reparse: primitives = %+v, diagnostics = %+v", reparsed, diagnostics)
	}
	for i, want := range parsed {
		p := reparsed[i]
		if p.ClaimID != want.ClaimID || p.LinkID != want.LinkID || p.ObservationID != want.ObservationID {
			t.Errorf("reparsed binding %d = (%q, %q, %q), want (%q, %q, %q)", i,
				p.ClaimID, p.LinkID, p.ObservationID, want.ClaimID, want.LinkID, want.ObservationID)
		}
	}
	if replay, err := collab.BackfillWikiMarkdown(got, reparsed); err != nil || replay != got {
		t.Fatalf("replaying backfill = %q, %v, want %q", replay, err, got)
	}
}

func TestGrammar_SyntaxErrorsReportExactLineCol(t *testing.T) {
	t.Parallel()
	for _, tc := range loadCorpus(t).Invalid {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			t.Skip("pending implementation in next worker")
			_, diagnostics := collab.ParseWikiMarkdown(tc.Markdown, withArities(tc.Arities))
			if len(diagnostics) != 1 {
				t.Fatalf("got %d diagnostics, want one: %+v", len(diagnostics), diagnostics)
			}
			got, want := diagnostics[0], tc.Diagnostic
			if got.Line != want.Line || got.Col != want.Col {
				t.Errorf("diagnostic location = %d:%d, want %d:%d", got.Line, got.Col, want.Line, want.Col)
			}
			if got.Code == "" || strings.TrimSpace(got.Message) == "" || (want.Code != "" && got.Code != want.Code) {
				t.Errorf("diagnostic code/message = %q/%q, want code %q (or nonempty if unspecified) and a message", got.Code, got.Message, want.Code)
			}
		})
	}
}

func TestGrammar_CommonMarkFencesAndEscapesSkipped(t *testing.T) {
	t.Parallel()
	for _, tc := range loadCorpus(t).CommonMark {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			t.Skip("pending implementation in next worker")
			assertParsed(t, tc)
		})
	}
}

type fixturePolicy struct {
	entities, observations, links []string
}

func (p fixturePolicy) CanReadEntity(id string) bool      { return slices.Contains(p.entities, id) }
func (p fixturePolicy) CanReadObservation(id string) bool { return slices.Contains(p.observations, id) }
func (p fixturePolicy) CanSeeActiveLink(id string) bool   { return slices.Contains(p.links, id) }

func TestCollabCore_Adversarial(t *testing.T) {
	t.Parallel()
	for _, tc := range loadCorpus(t).Redaction {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			t.Skip("pending implementation in next worker")
			ctx := collab.RedactionContext{EntityID: tc.EntityID}
			if !tc.NilPolicy {
				ctx.Policy = fixturePolicy{entities: tc.ReadableEntities, observations: tc.ReadableObservations, links: tc.VisibleActiveLinks}
			}
			got := assertRedaction(t, ctx, tc.Markdown, tc.RedactedMarkdown, tc.HasRedacted, tc.Forbidden)
			if tc.Headings != nil {
				if headings := collab.ExtractHeadings(got); !slices.Equal(headings, tc.Headings) {
					t.Errorf("headings = %+v, want %+v", headings, tc.Headings)
				}
			}
			if tc.Rerender != nil {
				assertRedaction(t, ctx, tc.Rerender.Markdown, tc.Rerender.RedactedMarkdown, true, tc.Rerender.Forbidden)
			}
		})
	}
}

func assertRedaction(t *testing.T, ctx collab.RedactionContext, markdown, want string, wantRedacted bool, forbidden []string) string {
	t.Helper()
	got, redacted := collab.RedactWikiMarkdown(markdown, ctx)
	if got != want || redacted != wantRedacted {
		t.Errorf("redaction flag = %t, want %t\n got %q\nwant %q", redacted, wantRedacted, got, want)
	}
	for _, secret := range forbidden {
		if strings.Contains(got, secret) {
			t.Errorf("redaction retained %q", secret)
		}
	}
	if strings.Contains(got, "opaque:opaque:") {
		t.Error("redaction produced a double opaque prefix")
	}
	return got
}

func TestStore_ProposalsLeaseAndDraftIsolation(t *testing.T) {
	t.Parallel()
	const entityID = "org:stable"
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:author"}
	reviewer := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:reviewer"}
	stages := []struct {
		name string
		run  func(*testing.T, string)
	}{
		{"commit_and_reopen", func(t *testing.T, path string) {
			if t.Run("write", func(t *testing.T) {
				store := openStore(t, path)
				seedDocument(t, store, entityID, author)
				seedProposal(t, store, entityID, "pr:race", author)
				approvalRace(t, store, openStore(t, path), entityID, reviewer)
				doc := getDocument(t, store, entityID, 1)
				if doc.Version != 1 || doc.ContentMarkdown != "version one" || doc.AuthorPrincipal != author {
					t.Fatalf("immutable v1 = %+v", doc)
				}
			}) {
				checkReopenedStore(t, path, entityID)
			}
		}},
		{"stale_base_rolls_back_and_released_lease_is_fenced", func(t *testing.T, path string) {
			store := openStore(t, path)
			seedDocument(t, store, entityID, author)
			seedProposal(t, store, entityID, "pr:stale", author)
			staleApproval(t, store, entityID, reviewer)
		}},
		{"retired_lease_cannot_commit_while_replacement_is_held", func(t *testing.T, path string) {
			store := openStore(t, path)
			seedDocument(t, store, entityID, author)
			seedProposal(t, store, entityID, "pr:renewed", author)
			checkRetiredLeaseCommit(t, store, entityID, "pr:renewed", reviewer)
		}},
		{"direct_writes_reject_stale_nonzero_base", func(t *testing.T, path string) {
			store := openStore(t, path)
			seedDocument(t, store, entityID, author)
			checkStaleDirectWrite(t, store, entityID, author, reviewer)
		}},
		{"documents_and_proposals_are_scoped_by_entity", func(t *testing.T, path string) {
			checkEntityIsolation(t, openStore(t, path), author)
		}},
		{"drafts_are_isolated_by_user_and_entity", func(t *testing.T, path string) {
			checkDraftIsolation(t, path, entityID)
		}},
	}
	for _, stage := range stages {
		t.Run(stage.name, func(t *testing.T) {
			t.Parallel()
			t.Skip("pending implementation in next worker")
			path := filepath.Join(t.TempDir(), "collab.sqlite")
			stage.run(t, path)
		})
	}
}

func openStore(t *testing.T, path string) collab.Store {
	t.Helper()
	store, err := collab.OpenSQLiteStore(t.Context(), path)
	if err != nil {
		t.Fatalf("open SQLite store: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close SQLite store: %v", err)
		}
	})
	return store
}

func seedDocument(t *testing.T, store collab.Store, entityID string, author protocol.CallerPrincipal) {
	t.Helper()
	input := collab.WikiDocument{
		EntityID: entityID, ContentMarkdown: "version one", AuthorPrincipal: author, Summary: "initial",
		CreatedAt: time.Date(2026, time.December, 23, 10, 0, 0, 0, time.UTC),
	}
	doc, err := store.PutWikiDocument(t.Context(), 0, input)
	if err != nil || doc.Version != 1 || doc.EntityID != entityID {
		t.Fatalf("initial version = %+v, %v", doc, err)
	}
	input.ContentMarkdown = "must never overwrite"
	if _, err := store.PutWikiDocument(t.Context(), 0, input); !errors.Is(err, collab.ErrStaleWikiVersion) {
		t.Fatalf("duplicate base 0 error = %v, want ErrStaleWikiVersion", err)
	}
	if current := getDocument(t, store, entityID, 0); current.Version != 1 || current.ContentMarkdown != "version one" {
		t.Fatalf("stale write changed the head: %+v", current)
	}
}

func seedProposal(t *testing.T, store collab.Store, entityID, proposalID string, author protocol.CallerPrincipal) {
	t.Helper()
	input := collab.WikiProposal{
		ProposalID: proposalID, EntityID: entityID, BaseVersion: 1, Status: collab.ProposalPending,
		LinkedPendingID: "pending:wiki", Summary: "add evidence", AuthorPrincipal: author,
		ProposedMarkdown: "version two", RetractLinks: []collab.RetractLinkSpec{
			{Kind: collab.RetractPeerLink, LinkID: "lnk:outdated", Reason: "superseded"},
		},
		PendingLedgerAdds: []collab.PendingLedgerAddSpec{
			{Kind: collab.PrimitiveRelation, EntityID: "person:new", Predicate: "partners", Direction: collab.DirectionOutgoing},
		},
	}
	got, err := store.CreateWikiProposal(t.Context(), input)
	if err != nil || got.Status != collab.ProposalPending || got.ProposalID != proposalID || got.BaseVersion != 1 {
		t.Fatalf("create proposal = %+v, %v", got, err)
	}
	persisted := getProposal(t, store, proposalID, collab.ProposalPending)
	if persisted.EntityID != entityID || persisted.LinkedPendingID != input.LinkedPendingID ||
		persisted.AuthorPrincipal != author || persisted.ProposedMarkdown != input.ProposedMarkdown ||
		!slices.Equal(persisted.RetractLinks, input.RetractLinks) || len(persisted.PendingLedgerAdds) != 1 ||
		persisted.PendingLedgerAdds[0].EntityID != "person:new" || persisted.PendingLedgerAdds[0].Direction != collab.DirectionOutgoing {
		t.Fatalf("proposal fields did not round trip: %+v", persisted)
	}
}

func checkStaleDirectWrite(t *testing.T, store collab.Store, entityID string, author, reviewer protocol.CallerPrincipal) {
	t.Helper()
	ctx := t.Context()
	base := getDocument(t, store, entityID, 0).Version
	winner := collab.WikiDocument{EntityID: entityID, AuthorPrincipal: author, ContentMarkdown: "first edit"}
	if doc, err := store.PutWikiDocument(ctx, base, winner); err != nil || doc.Version != 2 {
		t.Fatalf("first direct edit = %+v, %v, want version 2", doc, err)
	}
	stale := collab.WikiDocument{EntityID: entityID, AuthorPrincipal: reviewer, ContentMarkdown: "second edit"}
	if _, err := store.PutWikiDocument(ctx, base, stale); !errors.Is(err, collab.ErrStaleWikiVersion) {
		t.Fatalf("second direct edit from base %d = %v, want ErrStaleWikiVersion", base, err)
	}
	if head := getDocument(t, store, entityID, 0); head.Version != 2 || head.ContentMarkdown != winner.ContentMarkdown || head.AuthorPrincipal != author {
		t.Fatalf("head after stale direct edit = %+v, want first edit at version 2", head)
	}
}

func checkEntityIsolation(t *testing.T, store collab.Store, author protocol.CallerPrincipal) {
	t.Helper()
	ctx := t.Context()
	pages := []struct{ entityID, proposalID, markdown string }{
		{"org:stable", "pr:stable", "first page"},
		{"org:sibling", "pr:sibling", "sibling page"},
	}
	for _, page := range pages {
		input := collab.WikiDocument{EntityID: page.entityID, ContentMarkdown: page.markdown, AuthorPrincipal: author}
		if doc, err := store.PutWikiDocument(ctx, 0, input); err != nil || doc.Version != 1 {
			t.Fatalf("publish %s = %+v, %v, want version 1", page.entityID, doc, err)
		}
		seedProposal(t, store, page.entityID, page.proposalID, author)
	}
	for _, page := range pages {
		if doc := getDocument(t, store, page.entityID, 1); doc.Version != 1 || doc.ContentMarkdown != page.markdown {
			t.Errorf("document for %s = %+v, want version 1 with %q", page.entityID, doc, page.markdown)
		}
		filter := collab.WikiProposalFilter{EntityIDs: []string{page.entityID}, Status: collab.ProposalPending}
		proposals, err := store.ListWikiProposals(ctx, filter)
		if err != nil || len(proposals) != 1 || proposals[0].ProposalID != page.proposalID || proposals[0].EntityID != page.entityID {
			t.Errorf("pending proposals for %s = %+v, %v, want only %s", page.entityID, proposals, err, page.proposalID)
		}
	}
}

func getDocument(t *testing.T, store collab.Store, entityID string, version uint64) collab.WikiDocument {
	t.Helper()
	doc, err := store.GetWikiDocument(t.Context(), entityID, version)
	if err != nil || doc.EntityID != entityID {
		t.Fatalf("get document %s version %d = %+v, %v", entityID, version, doc, err)
	}
	return doc
}

func getProposal(t *testing.T, store collab.Store, proposalID string, status collab.ProposalStatus) collab.WikiProposal {
	t.Helper()
	p, err := store.GetWikiProposal(t.Context(), proposalID)
	if err != nil || p.Status != status || p.ProposalID != proposalID {
		t.Fatalf("get proposal %s = %+v, %v, want status %s", proposalID, p, err, status)
	}
	return p
}

func approvalRace(t *testing.T, first, second collab.Store, entityID string, reviewer protocol.CallerPrincipal) {
	t.Helper()
	const proposalID = "pr:race"
	ctx := t.Context()
	type result struct {
		proposal collab.WikiProposal
		lease    collab.ProposalApprovalLease
		err      error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, store := range []collab.Store{first, second} {
		go func() {
			<-start
			p, lease, err := store.AcquireProposalApproval(ctx, proposalID)
			results <- result{p, lease, err}
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a.err != nil {
		a, b = b, a
	}
	if a.err != nil || !errors.Is(b.err, collab.ErrProposalNotPending) ||
		a.proposal.Status != collab.ProposalApproving || a.lease.ProposalID != proposalID || a.lease.Token == "" {
		t.Fatalf("concurrent approval attempts = %+v / %+v, want one lease and one ErrProposalNotPending", a, b)
	}
	getProposal(t, second, proposalID, collab.ProposalApproving)
	if _, err := second.RejectWikiProposal(ctx, proposalID, reviewer, "race"); !errors.Is(err, collab.ErrProposalNotPending) {
		t.Fatalf("reject during approval = %v, want ErrProposalNotPending", err)
	}
	input := collab.WikiDocument{EntityID: entityID, ContentMarkdown: a.proposal.ProposedMarkdown, AuthorPrincipal: reviewer}
	doc, proposal, err := first.CommitProposalApproval(ctx, a.lease, input, reviewer, "checked")
	if err != nil || doc.Version != 2 || doc.ContentMarkdown != "version two" || proposal.Status != collab.ProposalApproved ||
		proposal.ReviewedBy == nil || *proposal.ReviewedBy != reviewer || proposal.ReviewComment != "checked" {
		t.Fatalf("commit = (%+v, %+v, %v), want approved with version 2 and reviewer", doc, proposal, err)
	}
	if _, _, err := second.CommitProposalApproval(ctx, a.lease, input, reviewer, "replay"); !errors.Is(err, collab.ErrProposalNotPending) {
		t.Fatalf("replayed commit = %v, want ErrProposalNotPending", err)
	}
}

func checkReopenedStore(t *testing.T, path, entityID string) {
	t.Helper()
	store := openStore(t, path)
	p := getProposal(t, store, "pr:race", collab.ProposalApproved)
	if p.EntityID != entityID || p.ReviewComment != "checked" || p.ReviewedBy == nil || p.ReviewedBy.IdentityID != "user:reviewer" {
		t.Errorf("persisted approval = %+v", p)
	}
	if doc := getDocument(t, store, entityID, 0); doc.Version != 2 || doc.ContentMarkdown != "version two" {
		t.Errorf("persisted head = %+v, want version 2 once", doc)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close SQLite metadata connection: %v", err)
		}
	})
	var journalMode string
	if err := db.QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&journalMode); err != nil || journalMode != "wal" {
		t.Errorf("SQLite journal mode = %q, %v, want wal", journalMode, err)
	}
}

func staleApproval(t *testing.T, store collab.Store, entityID string, reviewer protocol.CallerPrincipal) {
	t.Helper()
	const proposalID = "pr:stale"
	ctx := t.Context()
	_, oldLease, err := store.AcquireProposalApproval(ctx, proposalID)
	if err != nil {
		t.Fatalf("acquire original lease: %v", err)
	}
	competing := collab.WikiDocument{EntityID: entityID, ContentMarkdown: "competing edit", AuthorPrincipal: reviewer}
	if doc, err := store.PutWikiDocument(ctx, 1, competing); err != nil || doc.Version != 2 {
		t.Fatalf("competing edit = %+v, %v", doc, err)
	}
	proposed := collab.WikiDocument{EntityID: entityID, ContentMarkdown: "stale proposal", AuthorPrincipal: reviewer}
	if _, _, err := store.CommitProposalApproval(ctx, oldLease, proposed, reviewer, "stale"); !errors.Is(err, collab.ErrStaleWikiVersion) {
		t.Fatalf("commit with stale base = %v, want ErrStaleWikiVersion", err)
	}
	getProposal(t, store, proposalID, collab.ProposalApproving)
	if doc := getDocument(t, store, entityID, 0); doc.Version != 2 || doc.ContentMarkdown != "competing edit" {
		t.Fatalf("stale approval changed the head: %+v", doc)
	}
	if err := store.ReleaseProposalApproval(ctx, oldLease); err != nil {
		t.Fatalf("release original lease: %v", err)
	}
	getProposal(t, store, proposalID, collab.ProposalPending)
	_, newLease, err := store.AcquireProposalApproval(ctx, proposalID)
	if err != nil || newLease.Token == "" || newLease.Token == oldLease.Token {
		t.Fatalf("reacquired lease = %+v, %v, want a different token", newLease, err)
	}
	if err := store.ReleaseProposalApproval(ctx, oldLease); !errors.Is(err, collab.ErrProposalNotPending) {
		t.Fatalf("release stale lease = %v, want ErrProposalNotPending", err)
	}
	getProposal(t, store, proposalID, collab.ProposalApproving)
	if err := store.ReleaseProposalApproval(ctx, newLease); err != nil {
		t.Fatalf("release current lease: %v", err)
	}
	if rejected, err := store.RejectWikiProposal(ctx, proposalID, reviewer, "outdated"); err != nil || rejected.Status != collab.ProposalRejected {
		t.Fatalf("reject pending proposal = %+v, %v", rejected, err)
	}
}

func checkRetiredLeaseCommit(t *testing.T, store collab.Store, entityID, proposalID string, reviewer protocol.CallerPrincipal) {
	t.Helper()
	ctx := t.Context()
	_, retired, err := store.AcquireProposalApproval(ctx, proposalID)
	if err != nil || retired.Token == "" {
		t.Fatalf("acquire original lease = %+v, %v", retired, err)
	}
	if err := store.ReleaseProposalApproval(ctx, retired); err != nil {
		t.Fatalf("release original lease: %v", err)
	}
	_, current, err := store.AcquireProposalApproval(ctx, proposalID)
	if err != nil || current.Token == "" || current.Token == retired.Token {
		t.Fatalf("acquire replacement lease = %+v, %v, want a different token", current, err)
	}

	before := getProposal(t, store, proposalID, collab.ProposalApproving)
	head := getDocument(t, store, entityID, 0)
	if head.Version != 1 || before.BaseVersion != head.Version {
		t.Fatalf("proposal base %d and document head %d must both be version 1", before.BaseVersion, head.Version)
	}
	input := collab.WikiDocument{EntityID: entityID, AuthorPrincipal: reviewer, ContentMarkdown: before.ProposedMarkdown}
	if _, _, err := store.CommitProposalApproval(ctx, retired, input, reviewer, "retired attempt"); !errors.Is(err, collab.ErrProposalNotPending) {
		t.Fatalf("commit with retired lease = %v, want ErrProposalNotPending", err)
	}
	if got := getProposal(t, store, proposalID, collab.ProposalApproving); !reflect.DeepEqual(got, before) {
		t.Fatalf("retired lease changed the proposal from %+v to %+v", before, got)
	}
	if got := getDocument(t, store, entityID, 0); !reflect.DeepEqual(got, head) {
		t.Fatalf("retired lease changed the head from %+v to %+v", head, got)
	}
	doc, approved, err := store.CommitProposalApproval(ctx, current, input, reviewer, "replacement attempt")
	if err != nil || doc.Version != 2 || approved.Status != collab.ProposalApproved {
		t.Fatalf("commit with replacement lease = (%+v, %+v, %v), want version 2 and APPROVED", doc, approved, err)
	}
	if got := getDocument(t, store, entityID, 0); got.Version != 2 || got.ContentMarkdown != input.ContentMarkdown {
		t.Errorf("head after replacement commit = %+v, want proposed Markdown at version 2", got)
	}
	if got := getProposal(t, store, proposalID, collab.ProposalApproved); got.ReviewComment != "replacement attempt" {
		t.Errorf("review comment after replacement commit = %q, want replacement attempt", got.ReviewComment)
	}
}

func checkDraftIsolation(t *testing.T, path, entityID string) {
	t.Helper()
	const alice, bob, outsider = "user:alice", "user:bob", "user:outsider"
	const sibling = "org:sibling"
	aliceBody := strings.Repeat("草稿 line\n", 70)
	drafts := []collab.UserDraft{
		{OwnerUserID: alice, EntityID: entityID, ContentMarkdown: aliceBody, Summary: "Alice only"},
		{OwnerUserID: bob, EntityID: entityID, ContentMarkdown: "Bob only"},
		{OwnerUserID: alice, EntityID: sibling, ContentMarkdown: "Alice sibling"},
	}
	if !t.Run("save_before_close", func(t *testing.T) {
		store := openStore(t, path)
		for _, draft := range drafts {
			if _, err := store.PutUserDraft(t.Context(), draft); err != nil {
				t.Fatalf("save draft for %s/%s: %v", draft.OwnerUserID, draft.EntityID, err)
			}
		}
	}) {
		return
	}
	store := openStore(t, path)
	ctx := t.Context()
	for _, draft := range drafts {
		got, err := store.GetUserDraft(ctx, draft.OwnerUserID, draft.EntityID)
		if err != nil || got.OwnerUserID != draft.OwnerUserID || got.EntityID != draft.EntityID ||
			got.ContentMarkdown != draft.ContentMarkdown || got.Summary != draft.Summary {
			t.Fatalf("reopen: draft for %s/%s did not round trip: %+v, %v", draft.OwnerUserID, draft.EntityID, got, err)
		}
	}
	if _, err := store.GetUserDraft(ctx, outsider, entityID); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("outsider get = %v, want ErrNotFound", err)
	}
	if drafts, err := store.ListUserDrafts(ctx, outsider); err != nil || len(drafts) != 0 {
		t.Fatalf("outsider list = %+v, %v, want empty", drafts, err)
	}
	if err := store.DeleteUserDraft(ctx, alice, entityID); err != nil {
		t.Fatalf("delete Alice's draft: %v", err)
	}
	if _, err := store.GetUserDraft(ctx, alice, entityID); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("deleted draft read = %v, want ErrNotFound", err)
	}
	assertOneDraft(t, store, alice, sibling, "Alice sibling")
	assertOneDraft(t, store, bob, entityID, "Bob only")
}

func assertOneDraft(t *testing.T, store collab.Store, user, entityID, body string) {
	t.Helper()
	drafts, err := store.ListUserDrafts(t.Context(), user)
	if err != nil || len(drafts) != 1 || drafts[0].OwnerUserID != user || drafts[0].EntityID != entityID || drafts[0].ContentMarkdown != body {
		t.Fatalf("list drafts for %s = %+v, %v, want only draft for %s", user, drafts, err, entityID)
	}
}
