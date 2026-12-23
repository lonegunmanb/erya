package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const (
	wikiCLIEntity     = "person:研究/notes"
	wikiCLIAuthor     = "user:wiki-author"
	wikiCLIOwner      = "user:wiki-owner"
	wikiCLIDraftsPath = "/api/v1/drafts"
	wikiCLIWikisPath  = "/api/v1/wiki/"
)

type wikiCLIRequest struct {
	method, path string
	query        url.Values
	body         any
}

type wikiCLIStep struct {
	name            string
	args            []string
	identity, stdin string
	request         wikiCLIRequest
	code            int
	response        any
}

func (s wikiCLIStep) checkRequest(r *http.Request) error {
	if r.Method != s.request.method || r.URL.EscapedPath() != s.request.path || r.URL.Query().Encode() != s.request.query.Encode() {
		return fmt.Errorf("request was %s %s, want %s %s query %s", r.Method, r.URL.RequestURI(), s.request.method, s.request.path, s.request.query.Encode())
	}
	if r.Header.Get(server.HeaderPrincipalKind) != string(protocol.PrincipalUser) || r.Header.Get(server.HeaderIdentityID) != s.identity {
		return fmt.Errorf("principal was %q %q, want USER %q", r.Header.Get(server.HeaderPrincipalKind), r.Header.Get(server.HeaderIdentityID), s.identity)
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if s.request.body == nil {
		if len(raw) != 0 {
			return fmt.Errorf("unexpected request body %q", raw)
		}
		return nil
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		return fmt.Errorf("content type was %q", r.Header.Get("Content-Type"))
	}
	return wikiCLICompareJSON(raw, s.request.body)
}

func wikiCLICompareJSON(raw []byte, want any) error {
	var got, expected any
	if err := json.Unmarshal(raw, &got); err != nil {
		return fmt.Errorf("decode JSON: %w (body %q)", err, raw)
	}
	encoded, err := json.Marshal(want)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(encoded, &expected); err != nil {
		return err
	}
	if !reflect.DeepEqual(got, expected) {
		return fmt.Errorf("JSON was %s, want %s", raw, encoded)
	}
	return nil
}

// Only these end-to-end CLI cases open a TCP listener. Each invocation builds
// a fresh root, using the existing client config, JSON renderer and transport.
func runWikiCLIStep(t *testing.T, step wikiCLIStep) {
	t.Helper()
	root := NewRootCmd()
	path := "erya " + strings.Join(step.args[:2], " ")
	cmd, rest, err := root.Find(step.args[:2])
	if err != nil || cmd == nil || cmd.CommandPath() != path || len(rest) != 0 {
		t.Fatalf("command not registered: %s (remaining=%v, error=%v)", path, rest, err)
	}
	var calls atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if err := step.checkRequest(r); err != nil {
			t.Error(err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if step.code == http.StatusNoContent {
			w.WriteHeader(step.code)
			return
		}
		server.WriteJSON(w, step.code, step.response)
	}))
	t.Cleanup(endpoint.Close)
	args := append([]string{"--server", endpoint.URL, "--principal-kind", "USER", "--identity", step.identity, "--json"}, step.args...)
	var stdout, stderr bytes.Buffer
	root.SetArgs(args)
	root.SetIn(strings.NewReader(step.stdin))
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := root.ExecuteContext(ctx); err != nil || stderr.Len() != 0 {
		t.Fatalf("%v: error=%v stderr=%q", step.args, err, stderr.String())
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("%v made %d HTTP calls, want exactly one", step.args, got)
	}
	if step.response != nil {
		if err := wikiCLICompareJSON(stdout.Bytes(), step.response); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWikiCLI_Commands(t *testing.T) {
	const pid, summary, reviewComment = "proposal-wiki-1", "Update entry", "Reviewed sources"
	markdown := "## 证据\n" + strings.Repeat("Notes on editorial review.\n", 24)
	path := wikiCLIWikisPath + url.PathEscape(wikiCLIEntity)
	proposalsPath := wikiCLIWikisPath + "proposals"
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: wikiCLIAuthor}
	owner := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: wikiCLIOwner}
	pending := collab.WikiProposal{ProposalID: pid, EntityID: wikiCLIEntity, BaseVersion: 3, ProposedMarkdown: markdown, AuthorPrincipal: author, Status: collab.ProposalPending, Summary: summary}
	retract := collab.RetractLinkSpec{Kind: collab.RetractPeerLink, LinkID: "lnk-1", Reason: "superseded"}
	pendingRetract := pending
	pendingRetract.ProposalID, pendingRetract.RetractLinks = "proposal-wiki-retract", []collab.RetractLinkSpec{retract}
	approved := pending
	approved.Status, approved.ReviewedBy, approved.ReviewComment = collab.ProposalApproved, &owner, reviewComment
	doc := collab.WikiDocument{EntityID: wikiCLIEntity, Version: 4, ContentMarkdown: markdown, AuthorPrincipal: owner, Summary: summary}
	read := server.WikiReadResp{EntityID: wikiCLIEntity, OwnerSpacePath: "/notes", Version: doc.Version, ContentMarkdown: doc.ContentMarkdown,
		Headings: []collab.Heading{{Level: 2, ID: "h2-1", Text: "证据"}}, HasUserDraft: true,
		Entities: map[string]server.WikiEntity{}, Claims: map[string]server.WikiClaim{}, Links: map[string]server.WikiLink{}, Observations: map[string]server.WikiObservation{},
	}
	for _, step := range []wikiCLIStep{
		{name: "put queues contributor proposal", args: []string{"wiki", "put", wikiCLIEntity, "--base-version", "3", "--summary", summary, "--file", "-"}, identity: wikiCLIAuthor, stdin: markdown,
			request: wikiCLIRequest{method: http.MethodPut, path: path, body: server.WikiPutReq{BaseVersion: 3, ContentMarkdown: markdown, Summary: summary}}, code: http.StatusAccepted, response: server.WikiPutResp{Proposal: &pending}},
		{name: "put forwards structured retractions", args: []string{"wiki", "put", wikiCLIEntity, "--base-version", "3", "--summary", summary, "--file", "-", "--retract-links", `[{"kind":"peer_link","link_id":"lnk-1","reason":"superseded"}]`}, identity: wikiCLIAuthor, stdin: markdown,
			request: wikiCLIRequest{method: http.MethodPut, path: path, body: server.WikiPutReq{BaseVersion: 3, ContentMarkdown: markdown, Summary: summary, RetractLinks: []collab.RetractLinkSpec{retract}}}, code: http.StatusAccepted, response: server.WikiPutResp{Proposal: &pendingRetract}},
		{name: "proposals finds queued edit", args: []string{"wiki", "proposals", "--entity-id", wikiCLIEntity, "--space", "/notes", "--status", "PENDING"}, identity: wikiCLIOwner,
			request: wikiCLIRequest{method: http.MethodGet, path: proposalsPath, query: url.Values{"entity_id": {wikiCLIEntity}, "space": {"/notes"}, "status": {"PENDING"}}}, code: http.StatusOK, response: server.WikiProposalsResp{Proposals: []collab.WikiProposal{pending}}},
		{name: "review approves queued edit", args: []string{"wiki", "review", pid, "--approve", "--comment", reviewComment}, identity: wikiCLIOwner,
			request: wikiCLIRequest{method: http.MethodPost, path: proposalsPath + "/" + pid + "/review", body: server.WikiReviewReq{Approve: true, Comment: reviewComment}}, code: http.StatusOK, response: server.WikiReviewResp{Proposal: approved, Document: &doc}},
		{name: "get reads approved version", args: []string{"wiki", "get", wikiCLIEntity, "--version", "4"}, identity: wikiCLIAuthor,
			request: wikiCLIRequest{method: http.MethodGet, path: path, query: url.Values{"version": {"4"}}}, code: http.StatusOK, response: read},
	} {
		t.Run(step.name, func(t *testing.T) {
			runWikiCLIStep(t, step)
		})
	}
}

func TestDraftCLI_Commands(t *testing.T) {
	draft := collab.UserDraft{EntityID: wikiCLIEntity, OwnerUserID: wikiCLIAuthor, ContentMarkdown: "## 研究\nunfinished [[rel:", Summary: "Working copy"}
	id := url.Values{"entity_id": {wikiCLIEntity}}
	for _, step := range []wikiCLIStep{
		{name: "put saves unfinished markdown", args: []string{"draft", "put", wikiCLIEntity, "--file", "-", "--summary", draft.Summary}, identity: wikiCLIAuthor, stdin: draft.ContentMarkdown,
			request: wikiCLIRequest{method: http.MethodPut, path: wikiCLIDraftsPath, query: id, body: server.DraftPutReq{ContentMarkdown: draft.ContentMarkdown, Summary: draft.Summary}}, code: http.StatusOK, response: draft},
		{name: "list shows own saved draft", args: []string{"draft", "list"}, identity: wikiCLIAuthor,
			request: wikiCLIRequest{method: http.MethodGet, path: wikiCLIDraftsPath}, code: http.StatusOK, response: server.DraftsResp{Drafts: []collab.UserDraft{draft}}},
		{name: "get restores unfinished markdown", args: []string{"draft", "get", wikiCLIEntity}, identity: wikiCLIAuthor,
			request: wikiCLIRequest{method: http.MethodGet, path: wikiCLIDraftsPath, query: id}, code: http.StatusOK, response: draft},
		{name: "rm deletes only selected draft", args: []string{"draft", "rm", wikiCLIEntity}, identity: wikiCLIAuthor,
			request: wikiCLIRequest{method: http.MethodDelete, path: wikiCLIDraftsPath, query: id}, code: http.StatusNoContent},
	} {
		t.Run(step.name, func(t *testing.T) {
			runWikiCLIStep(t, step)
		})
	}
}
