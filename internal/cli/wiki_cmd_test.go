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
	zeroRev := uint64(0)
	for _, step := range []wikiCLIStep{
		{name: "put saves unfinished markdown", args: []string{"draft", "put", wikiCLIEntity, "--file", "-", "--summary", draft.Summary}, identity: wikiCLIAuthor, stdin: draft.ContentMarkdown,
			request: wikiCLIRequest{method: http.MethodPut, path: wikiCLIDraftsPath, query: id, body: server.DraftCollabPutReq{ExpectedRev: &zeroRev, ContentMarkdown: draft.ContentMarkdown, Summary: draft.Summary}}, code: http.StatusOK, response: server.DraftCollabResp{UserDraft: draft}},
		{name: "list shows own saved draft", args: []string{"draft", "list"}, identity: wikiCLIAuthor,
			request: wikiCLIRequest{method: http.MethodGet, path: wikiCLIDraftsPath}, code: http.StatusOK, response: server.DraftsResp{Drafts: []collab.UserDraft{draft}}},
		{name: "get restores unfinished markdown", args: []string{"draft", "get", wikiCLIEntity}, identity: wikiCLIAuthor,
			request: wikiCLIRequest{method: http.MethodGet, path: wikiCLIDraftsPath, query: id}, code: http.StatusOK, response: draft},
		{name: "rm deletes only selected draft", args: []string{"draft", "rm", wikiCLIEntity, "--expected-rev", "1"}, identity: wikiCLIAuthor,
			request: wikiCLIRequest{method: http.MethodDelete, path: wikiCLIDraftsPath, query: url.Values{"entity_id": {wikiCLIEntity}, "expected_rev": {"1"}}}, code: http.StatusNoContent},
	} {
		t.Run(step.name, func(t *testing.T) {
			runWikiCLIStep(t, step)
		})
	}
}

func wikiCLIPageFixture(t *testing.T, id, markdown string, version uint64, put func(http.ResponseWriter)) *slice062HTTP {
	t.Helper()
	return newSlice062HTTP(t, func(w http.ResponseWriter, call slice062Request) {
		switch {
		case call.method == http.MethodGet && call.path == "/api/v1/catalog":
			server.WriteJSON(w, http.StatusOK, map[string]any{
				"catalog": map[string]any{
					"entity_registry": map[string]any{
						id: map[string]any{"entity_id": id, "owner_space_path": slice062Space, "object_kind": "entity"},
					},
				},
			})
		case call.method == http.MethodGet && call.path == slice062WikiPath(id):
			server.WriteJSON(w, http.StatusOK, server.WikiReadResp{
				EntityID: id, OwnerSpacePath: slice062Space, Version: version, ContentMarkdown: markdown,
			})
		case call.method == http.MethodPost && call.path == slice062WikiPath(id)+"/validate":
			server.WriteJSON(w, http.StatusOK, map[string]any{"publishable": true, "diagnostics": []any{}})
		case call.method == http.MethodPut && call.path == slice062WikiPath(id):
			put(w)
		default:
			server.WriteError(w, http.StatusNotFound, "NOT_FOUND", "not found")
		}
	})
}

func decodeWikiImportResult(t *testing.T, stdout string) map[string]json.RawMessage {
	t.Helper()
	slice062JSONObject(t, stdout)
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stdout), &object); err != nil {
		t.Fatalf("decode import result %q: %v", stdout, err)
	}
	return object
}

func TestWikiCLI_ImportProposalAndRevision(t *testing.T) {
	t.Setenv("ERYA_JSON", "")
	const id = "wiki:notes"
	raw := "---\nid: wiki:notes\nkind: entity\nbase_revision: 4\n---\n# Notes\n"
	t.Run("bound_pending_proposal", func(t *testing.T) {
		wire := wikiCLIPageFixture(t, id, "# Before\n", 4, func(w http.ResponseWriter) {
			server.WriteJSON(w, http.StatusAccepted, server.WikiPutResp{Proposal: &collab.WikiProposal{
				ProposalID: "review-42", EntityID: id, BaseVersion: 4, Status: collab.ProposalPending,
			}})
		})
		result := runSlice062(t, wire.url, raw, "wiki", "import", id, "--file", "-", "--json")
		slice062Success(t, result)
		object := decodeWikiImportResult(t, result.stdout)
		if _, exists := object["version"]; exists {
			t.Fatalf("queued import must not claim a committed revision: %q", result.stdout)
		}
		if string(object["proposal_id"]) != `"review-42"` {
			t.Fatalf("queued import proposal_id = %s, want review-42: %q", object["proposal_id"], result.stdout)
		}
		slice062CheckWikiWrite(t, wire.takeCalls(), id, "# Notes\n", 4)
	})
	t.Run("bound_committed_document", func(t *testing.T) {
		wire := wikiCLIPageFixture(t, id, "# Before\n", 4, func(w http.ResponseWriter) {
			server.WriteJSON(w, http.StatusOK, server.WikiPutResp{Document: &collab.WikiDocument{
				EntityID: id, Version: 5, ContentMarkdown: "# Notes\n",
			}})
		})
		result := runSlice062(t, wire.url, raw, "wiki", "import", id, "--file", "-", "--json")
		slice062Success(t, result)
		object := decodeWikiImportResult(t, result.stdout)
		if _, exists := object["proposal_id"]; exists {
			t.Fatalf("committed import must not report a proposal: %q", result.stdout)
		}
		if string(object["version"]) != "5" {
			t.Fatalf("committed import version = %s, want 5: %q", object["version"], result.stdout)
		}
		slice062CheckWikiWrite(t, wire.takeCalls(), id, "# Notes\n", 4)
	})

	const (
		sourceID = "wiki:source"
		copyID   = "wiki:copy"
	)
	sourceRaw := "---\nid: wiki:source\nkind: entity\nbase_revision: 4\n---\n# Source\n"
	asNewFixture := func(t *testing.T, put func(http.ResponseWriter)) *slice062HTTP {
		t.Helper()
		return newSlice062HTTP(t, func(w http.ResponseWriter, call slice062Request) {
			switch {
			case call.method == http.MethodGet && call.path == "/api/v1/catalog":
				server.WriteJSON(w, http.StatusOK, map[string]any{
					"catalog": map[string]any{
						"entity_registry": map[string]any{
							sourceID: map[string]any{"entity_id": sourceID, "owner_space_path": slice062Space, "object_kind": "entity"},
						},
					},
				})
			case call.method == http.MethodGet && call.path == slice062WikiPath(sourceID):
				server.WriteJSON(w, http.StatusOK, server.WikiReadResp{
					EntityID: sourceID, OwnerSpacePath: slice062Space, Version: 4, ContentMarkdown: "# Source\n",
				})
			case call.method == http.MethodGet && call.path == slice062WikiPath(copyID):
				server.WriteError(w, http.StatusNotFound, "NOT_FOUND", "wiki not found")
			case call.method == http.MethodPost && call.path == "/api/v1/entities":
				server.WriteJSON(w, http.StatusCreated, map[string]any{
					"entity": map[string]any{"entity_id": copyID, "object_kind": "entity", "owner_space_path": slice062Space},
				})
			case call.method == http.MethodPut && call.path == slice062WikiPath(copyID):
				put(w)
			default:
				server.WriteError(w, http.StatusNotFound, "NOT_FOUND", "not found")
			}
		})
	}
	t.Run("as_new_pending_proposal", func(t *testing.T) {
		wire := asNewFixture(t, func(w http.ResponseWriter) {
			server.WriteJSON(w, http.StatusAccepted, server.WikiPutResp{Proposal: &collab.WikiProposal{
				ProposalID: "review-42", EntityID: copyID, BaseVersion: 0, Status: collab.ProposalPending,
			}})
		})
		result := runSlice062(t, wire.url, sourceRaw, "wiki", "import", copyID, "--file", "-", "--as-new", "--json")
		slice062Success(t, result)
		object := decodeWikiImportResult(t, result.stdout)
		if _, exists := object["version"]; exists {
			t.Fatalf("queued --as-new import must not claim a committed revision: %q", result.stdout)
		}
		if string(object["proposal_id"]) != `"review-42"` {
			t.Fatalf("queued --as-new proposal_id = %s, want review-42: %q", object["proposal_id"], result.stdout)
		}
		writes := slice062Writes(wire.takeCalls())
		if len(writes) != 2 {
			t.Fatalf("--as-new should register and write once: %+v", writes)
		}
		slice062CheckRegistration(t, writes[0], copyID, "entity")
		slice062CheckWikiWrite(t, writes[1:], copyID, "# Source\n", 0)
	})
	t.Run("as_new_committed_document", func(t *testing.T) {
		wire := asNewFixture(t, func(w http.ResponseWriter) {
			server.WriteJSON(w, http.StatusOK, server.WikiPutResp{Document: &collab.WikiDocument{
				EntityID: copyID, Version: 1, ContentMarkdown: "# Source\n",
			}})
		})
		result := runSlice062(t, wire.url, sourceRaw, "wiki", "import", copyID, "--file", "-", "--as-new", "--json")
		slice062Success(t, result)
		object := decodeWikiImportResult(t, result.stdout)
		if _, exists := object["proposal_id"]; exists {
			t.Fatalf("committed --as-new import must not report a proposal: %q", result.stdout)
		}
		if string(object["version"]) != "1" {
			t.Fatalf("committed --as-new version = %s, want 1: %q", object["version"], result.stdout)
		}
		writes := slice062Writes(wire.takeCalls())
		if len(writes) != 2 {
			t.Fatalf("--as-new should register and write once: %+v", writes)
		}
		slice062CheckRegistration(t, writes[0], copyID, "entity")
		slice062CheckWikiWrite(t, writes[1:], copyID, "# Source\n", 0)
	})
}

func TestWikiCLI_CRLFFrontMatter(t *testing.T) {
	t.Setenv("ERYA_JSON", "")
	const id = "wiki:notes"
	for _, tt := range []struct{ name, lineEnding string }{
		{"lf", "\n"},
		{"crlf", "\r\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := "# Edited" + tt.lineEnding
			raw := "---" + tt.lineEnding +
				"id: wiki:notes" + tt.lineEnding +
				"kind: entity" + tt.lineEnding +
				"base_revision: 4" + tt.lineEnding +
				"---" + tt.lineEnding + body
			wire := wikiCLIPageFixture(t, id, "# Before\n", 4, func(w http.ResponseWriter) {
				server.WriteJSON(w, http.StatusOK, server.WikiPutResp{Document: &collab.WikiDocument{
					EntityID: id, Version: 5, ContentMarkdown: body,
				}})
			})
			validated := runSlice062(t, wire.url, raw, "wiki", "validate", id, "--file", "-", "--json")
			slice062Success(t, validated)
			validateCalls := wire.takeCalls()
			if len(validateCalls) != 1 || validateCalls[0].method != http.MethodPost {
				t.Fatalf("validate sent %d calls, want one POST: %+v", len(validateCalls), validateCalls)
			}
			slice062CheckCall(
				t, validateCalls[0], http.MethodPost, slice062WikiPath(id)+"/validate",
				map[string]string{"content_markdown": body},
			)
			imported := runSlice062(t, wire.url, raw, "wiki", "import", id, "--file", "-", "--json")
			slice062Success(t, imported)
			slice062CheckWikiWrite(t, wire.takeCalls(), id, body, 4)
		})
	}
}

func TestWikiCLI_ValidateFrontMatterStripping(t *testing.T) {
	t.Setenv("ERYA_JSON", "")
	for _, tt := range []struct {
		name, input, wantMarkdown string
	}{
		{
			"plain_markdown_thematic_breaks_preserved",
			"---\n\n# Notes\n\n---\n\n## More\n",
			"---\n\n# Notes\n\n---\n\n## More\n",
		},
		{
			"recognized_export_header_stripped",
			"---\nid: wiki:notes\nkind: entity\nbase_revision: 4\n---\n# Notes\n\n## More\n",
			"# Notes\n\n## More\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			wire := newSlice062HTTP(t, func(w http.ResponseWriter, _ slice062Request) {
				server.WriteJSON(w, http.StatusOK, map[string]any{"publishable": true, "diagnostics": []any{}})
			})
			result := runSlice062(t, wire.url, tt.input, "wiki", "validate", "wiki:notes", "--file", "-", "--json")
			slice062Success(t, result)
			calls := wire.takeCalls()
			if len(calls) != 1 {
				t.Fatalf("validate sent %d requests, want 1: %+v", len(calls), calls)
			}
			slice062CheckCall(
				t, calls[0], http.MethodPost, slice062WikiPath("wiki:notes")+"/validate",
				map[string]string{"content_markdown": tt.wantMarkdown},
			)
		})
	}
}

func TestWikiCLI_ImportRejectsFloatingBaseRevision(t *testing.T) {
	t.Setenv("ERYA_JSON", "")
	const id = "wiki:notes"
	wire := wikiCLIPageFixture(t, id, "# Before\n", 4, func(w http.ResponseWriter) {
		server.WriteJSON(w, http.StatusOK, server.WikiPutResp{Document: &collab.WikiDocument{
			EntityID: id, Version: 5, ContentMarkdown: "# Notes\n",
		}})
	})
	for _, value := range []string{"4", "4.5", "4.0"} {
		t.Run(value, func(t *testing.T) {
			wire.takeCalls()
			raw := "---\nid: wiki:notes\nkind: entity\nbase_revision: " + value + "\n---\n# Notes\n"
			result := runSlice062(t, wire.url, raw, "wiki", "import", id, "--file", "-", "--json")
			if value == "4" {
				slice062Success(t, result)
				slice062CheckWikiWrite(t, wire.takeCalls(), id, "# Notes\n", 4)
				return
			}
			if result.code == ExitOK || result.stdout != "" || strings.TrimSpace(result.stderr) == "" {
				t.Fatalf("base_revision %q must fail with stderr and no stdout: %+v", value, result)
			}
			if writes := slice062Writes(wire.takeCalls()); len(writes) != 0 {
				t.Fatalf("base_revision %q must not write: %+v", value, writes)
			}
		})
	}
}

func TestWikiCLI_ExportJSONAndYAML(t *testing.T) {
	t.Setenv("ERYA_JSON", "")
	const id = "wiki:notes"
	const markdown = "# Notes\n"
	wire := wikiCLIPageFixture(t, id, markdown, 4, func(w http.ResponseWriter) {
		server.WriteJSON(w, http.StatusOK, server.WikiPutResp{Document: &collab.WikiDocument{
			EntityID: id, Version: 5, ContentMarkdown: markdown,
		}})
	})
	t.Run("json_object", func(t *testing.T) {
		result := runSlice062(t, wire.url, "", "wiki", "export", id, "--json")
		slice062Success(t, result)
		slice062JSONObject(t, result.stdout)
		var got struct {
			ID              string `json:"id"`
			Kind            string `json:"kind"`
			BaseRevision    uint64 `json:"base_revision"`
			ContentMarkdown string `json:"content_markdown"`
		}
		if err := json.Unmarshal([]byte(result.stdout), &got); err != nil {
			t.Fatalf("decode export JSON %q: %v", result.stdout, err)
		}
		if got.ID != id || got.Kind != "entity" || got.BaseRevision != 4 || got.ContentMarkdown != markdown {
			t.Fatalf("export JSON = %+v, want id=%q kind=entity base_revision=4 content_markdown=%q", got, id, markdown)
		}
	})
	t.Run("yaml_front_matter_remains_importable", func(t *testing.T) {
		result := runSlice062(t, wire.url, "", "wiki", "export", id)
		slice062Success(t, result)
		if !strings.HasPrefix(result.stdout, "---\n") || !strings.Contains(result.stdout, "base_revision: 4") {
			t.Fatalf("default export must use YAML Front Matter: %q", result.stdout)
		}
		meta, body, err := parseWikiFrontMatter(result.stdout)
		if err != nil || meta != (wikiFrontMatter{ID: id, Kind: "entity", BaseRevision: 4}) || body != markdown {
			t.Fatalf("export Front Matter = (%+v, %q, %v), want (%q, entity, 4, %q)", meta, body, err, id, markdown)
		}
		wire.takeCalls()
		imported := runSlice062(t, wire.url, result.stdout, "wiki", "import", id, "--file", "-", "--json")
		slice062Success(t, imported)
		slice062CheckWikiWrite(t, wire.takeCalls(), id, markdown, 4)
	})
}

func TestWikiCLI_ValidateRejectsNonJSONSuccess(t *testing.T) {
	t.Setenv("ERYA_JSON", "")
	t.Run("html_gateway_fallback", func(t *testing.T) {
		wire := newSlice062HTTP(t, func(w http.ResponseWriter, _ slice062Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<!doctype html><title>Gateway default page</title>"))
		})
		result := runSlice062(t, wire.url, "# Notes\n", "wiki", "validate", "wiki:notes", "--file", "-", "--json")
		if result.code == ExitOK || result.stdout != "" || strings.TrimSpace(result.stderr) == "" {
			t.Fatalf("HTML success must fail with empty stdout and a stderr diagnostic: %+v", result)
		}
	})
	t.Run("real_validation_object", func(t *testing.T) {
		const payload = `{"publishable":true,"diagnostics":[{"axis":3,"code":"TERMINAL_OUTEDGE","position":{"line":6,"col":3},"message":"terminal state has outbound transition"}]}`
		wire := newSlice062HTTP(t, func(w http.ResponseWriter, _ slice062Request) {
			server.WriteJSON(w, http.StatusOK, json.RawMessage(payload))
		})
		result := runSlice062(t, wire.url, "# Notes\n", "wiki", "validate", "wiki:notes", "--file", "-", "--json")
		slice062Success(t, result)
		slice062JSONEqual(t, result.stdout, json.RawMessage(payload))
		if strings.TrimSpace(result.stdout) != payload {
			t.Fatalf("stdout = %q, want exactly %q", result.stdout, payload)
		}
	})
}
