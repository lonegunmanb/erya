package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const (
	inboxCLISpace  = "/research"
	inboxCLIEntity = "person:review"
	inboxCLIEditor = "user:editor"
)

func TestInboxCLI_CommentThreadAndInboxRoundTrip(t *testing.T) {
	env, pendingID := newInboxCLIEnv(t)
	run := func(identity string, args ...string) string {
		t.Helper()
		flags := []string{"--principal-kind", "USER", "--identity", identity, "--json"}
		res := runCLIOnEnv(t, env, "", append(flags, args...)...)
		if res.err != nil || res.code != 0 || res.stderr != "" {
			t.Fatalf("%v: exit=%d error=%v stderr=%q", args, res.code, res.err, res.stderr)
		}
		return res.stdout
	}
	comment := func(identity, action string, flags ...string) string {
		t.Helper()
		return run(identity, append([]string{"space", "pending", "comment", action, inboxCLISpace, pendingID}, flags...)...)
	}
	checkCount := func(want int) {
		t.Helper()
		output := run(cliAdminPrincipal.IdentityID, "inbox", "list", "--space", inboxCLISpace, "--entity", inboxCLIEntity, "--kind", "SPACE_PENDING", "--limit", "1")
		got := decodeCLIJSON[server.InboxResp](t, output).Items
		if len(got) != 1 || got[0].Kind != server.InboxSpacePending || got[0].SpacePath != inboxCLISpace || got[0].PendingID != pendingID ||
			got[0].UnresolvedCommentCount == nil || *got[0].UnresolvedCommentCount != want {
			t.Fatalf("inbox should show pending %s with %d unresolved comments: %s", pendingID, want, output)
		}
	}
	checkCount(0)
	const anchor = "section:引用"
	body := strings.Repeat("请核对 O'Brien 的原始来源。\n", 30) + "End of review."
	root := decodeCLIJSON[collab.ReviewComment](t, comment(inboxCLIEditor, "add", "--body", body, "--anchor", anchor))
	if root.CommentID == "" || root.AnchorRef != anchor || root.Body != body || root.TargetID != pendingID || root.AuthorPrincipal.IdentityID != inboxCLIEditor {
		t.Fatalf("root comment did not round trip: %+v", root)
	}
	reply := decodeCLIJSON[collab.ReviewComment](t, comment(cliAdminPrincipal.IdentityID, "add", "--body", "Checked the source", "--parent", root.CommentID))
	if reply.CommentID == "" || reply.CommentID == root.CommentID || reply.ParentCommentID != root.CommentID || reply.Body != "Checked the source" {
		t.Fatalf("reply did not round trip: %+v", reply)
	}
	checkCount(2)
	for _, tc := range []struct {
		resolved bool
		count    int
	}{{true, 1}, {false, 2}} {
		output := comment(cliAdminPrincipal.IdentityID, "resolve", root.CommentID, "--resolved="+strconv.FormatBool(tc.resolved))
		fields := decodeCLIJSON[map[string]json.RawMessage](t, output)
		if string(fields["resolved"]) != strconv.FormatBool(tc.resolved) {
			t.Fatalf("resolve output must contain explicit resolved=%t: %s", tc.resolved, output)
		}
		listed := decodeCLIJSON[server.CommentsResp](t, comment(inboxCLIEditor, "list")).Comments
		if len(listed) != 2 || listed[0].CommentID != root.CommentID || listed[0].Resolved != tc.resolved || listed[0].Body != body ||
			listed[1].CommentID != reply.CommentID || listed[1].ParentCommentID != root.CommentID || listed[1].Resolved {
			t.Fatalf("wrong comment thread after resolved=%t: %+v", tc.resolved, listed)
		}
		checkCount(tc.count)
	}
}

func newInboxCLIEnv(t *testing.T) (*cliTestEnv, string) {
	t.Helper()
	store, err := collab.OpenSQLiteStore(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	cluster, err := actorhost.NewMemCluster(cliAdminPrincipal.IdentityID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cluster.WaitOutboxDrained(5 * time.Second); err != nil {
			t.Error(err)
		}
		if err := cluster.Close(); err != nil {
			t.Error(err)
		}
	})
	srv, err := server.NewServer(cluster.Invoker(), server.Options{CollabStore: store})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := httptest.NewServer(srv.Handler())
	t.Cleanup(endpoint.Close)
	env := &cliTestEnv{cluster: cluster, httpServer: endpoint, autoImportRootOnSeed: true}
	admin := userHeaders(cliAdminPrincipal.IdentityID)
	createSpace(t, env, admin, inboxCLISpace, false)
	seedCLIOntology(t, env)
	grantPermission(t, env, admin, inboxCLISpace, inboxCLIEditor, int(domain.PermRead|domain.PermWrite))
	editor := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: inboxCLIEditor}
	mut := domain.WriteMutation{
		Observations: []domain.Observation{{ID: "obs-inbox-cli", SpacePath: inboxCLISpace, SourceID: "source-cli", SourceKind: domain.SourceDirectRecord, Excerpt: "CLI evidence", Author: editor}},
		Mentions:     []domain.ScopedMention{cliMention(inboxCLIEntity, "obs-inbox-cli", "person", "Review subject")},
		Claims:       []domain.Claim{cliClaim("claim-inbox-cli", "obs-inbox-cli", "flagged", []string{inboxCLIEntity}, domain.PolarityPositive, editor)},
	}
	raw := mustRawHTTP(t, env, http.MethodPost, "/api/v1/spaces/mutations", userHeaders(editor.IdentityID), map[string]any{
		"space_path": inboxCLISpace, "summary": "Needs human review", "mutation": mut,
	}, http.StatusAccepted)
	got := decodeCLIJSON[space.ApplyMutationResp](t, string(raw))
	if !got.Accepted || got.Result.Pending == nil || got.Result.Pending.ID == "" {
		t.Fatalf("fixture revision was not queued: %s", raw)
	}
	return env, got.Result.Pending.ID
}

func TestInboxCLI_ReopenSendsExplicitFalseAndEscapesIDs(t *testing.T) {
	const id, commentID = "pending:研究/changes?", "comment:#1/part"
	path := "/api/v1/spaces/pending/" + url.PathEscape(id) + "/comments/" + url.PathEscape(commentID) + "/resolve"
	const principal = "user:admin"
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var fields map[string]json.RawMessage
		err := json.NewDecoder(r.Body).Decode(&fields)
		if err != nil || r.Method != http.MethodPost || r.URL.RequestURI() != path || r.Header.Get(server.HeaderIdentityID) != principal ||
			string(fields["resolved"]) != "false" || string(fields["space_path"]) != strconv.Quote(inboxCLISpace) {
			t.Errorf("expected POST %s with explicit false and space path; got %s %s fields=%s error=%v", path, r.Method, r.URL.RequestURI(), fields, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		server.WriteJSON(w, http.StatusOK, collab.ReviewComment{CommentID: commentID, TargetID: id, SpacePath: inboxCLISpace, Body: "Reopened"})
	}))
	t.Cleanup(endpoint.Close)
	res := runCLIOnServer(t, endpoint.URL, "", "--principal-kind", "USER", "--identity", principal, "--json",
		"space", "pending", "comment", "resolve", inboxCLISpace, id, commentID, "--resolved=false")
	if res.err != nil || res.code != 0 || res.stderr != "" {
		t.Fatalf("reopen: exit=%d error=%v stderr=%q", res.code, res.err, res.stderr)
	}
	output := decodeCLIJSON[collab.ReviewComment](t, res.stdout)
	if output.CommentID != commentID || output.TargetID != id || output.Resolved {
		t.Fatalf("wrong reopen response: %+v", output)
	}
}

func TestInboxCLI_ListSendsAllFilters(t *testing.T) {
	const path, pendingID = "/api/v1/inbox", "pending:wire-fixture"
	want := url.Values{"space": {"/research/引用"}, "entity_id": {"person:review+1"}, "kind": {"SPACE_PENDING"}, "limit": {"17"}}
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query(); r.Method != http.MethodGet || r.URL.EscapedPath() != path || !reflect.DeepEqual(got, want) {
			t.Errorf("expected GET %s with %v, got %s %s", path, want, r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		server.WriteJSON(w, http.StatusOK, server.InboxResp{Items: []server.InboxItem{{
			Kind: server.InboxSpacePending, SpacePath: want.Get("space"), PendingID: pendingID,
			TargetEntityIDs: []string{want.Get("entity_id")},
		}}})
	}))
	t.Cleanup(endpoint.Close)
	res := runCLIOnServer(t, endpoint.URL, "", "--principal-kind", "USER", "--identity", cliAdminPrincipal.IdentityID, "--json",
		"inbox", "list", "--space", want.Get("space"), "--entity", want.Get("entity_id"), "--kind", want.Get("kind"), "--limit", want.Get("limit"))
	if res.err != nil || res.code != 0 || res.stderr != "" {
		t.Fatalf("inbox list: exit=%d error=%v stderr=%q", res.code, res.err, res.stderr)
	}
	if got := decodeCLIJSON[server.InboxResp](t, res.stdout).Items; len(got) != 1 || got[0].PendingID != pendingID {
		t.Fatalf("expected the HTTP fixture item, got %s", res.stdout)
	}
}

func TestInboxCLI_WikiProposalCommentThread(t *testing.T) {
	env, _ := newInboxCLIEnv(t)
	admin := userHeaders(cliAdminPrincipal.IdentityID)
	adminPrincipal := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: cliAdminPrincipal.IdentityID}
	mut := domain.WriteMutation{
		Observations: []domain.Observation{cliObservation("obs-wiki-cli", inboxCLISpace, "Wiki CLI evidence", adminPrincipal)},
		Mentions:     []domain.ScopedMention{cliMention(inboxCLIEntity, "obs-wiki-cli", "person", "Wiki subject")},
		Claims:       []domain.Claim{cliClaim("claim-wiki-cli", "obs-wiki-cli", "flagged", []string{inboxCLIEntity}, domain.PolarityPositive, adminPrincipal)},
	}
	mustRawHTTP(t, env, http.MethodPost, "/api/v1/spaces/mutations", admin, map[string]any{
		"space_path": inboxCLISpace, "summary": "Register wiki subject", "mutation": mut,
	}, http.StatusOK)
	if err := env.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	mustRawHTTP(t, env, http.MethodPut, "/api/v1/entities/"+url.PathEscape(inboxCLIEntity)+"/settings", admin,
		map[string]any{"space_path": inboxCLISpace, "visibility": "PUBLIC", "auto_accept_links": true}, http.StatusOK)
	wikiRoute := "/api/v1/wiki/" + url.PathEscape(inboxCLIEntity)
	baseRaw := mustRawHTTP(t, env, http.MethodPut, wikiRoute, admin,
		server.WikiPutReq{ContentMarkdown: "## Base"}, http.StatusOK)
	base := decodeCLIJSON[server.WikiPutResp](t, string(baseRaw)).Document
	if base == nil || base.Version == 0 {
		t.Fatalf("wiki base was not published: %s", baseRaw)
	}
	proposalRaw := mustRawHTTP(t, env, http.MethodPut, wikiRoute, userHeaders(inboxCLIEditor),
		server.WikiPutReq{BaseVersion: base.Version, ContentMarkdown: "## Proposed", Summary: "CLI wiki proposal"}, http.StatusAccepted)
	proposal := decodeCLIJSON[server.WikiPutResp](t, string(proposalRaw)).Proposal
	if proposal == nil || proposal.ProposalID == "" || proposal.Status != collab.ProposalPending {
		t.Fatalf("wiki edit was not queued: %s", proposalRaw)
	}
	run := func(identity string, args ...string) string {
		t.Helper()
		flags := []string{"--principal-kind", "USER", "--identity", identity, "--json"}
		res := runCLIOnEnv(t, env, "", append(flags, args...)...)
		if res.err != nil || res.code != 0 || res.stderr != "" {
			t.Fatalf("%v: exit=%d error=%v stderr=%q", args, res.code, res.err, res.stderr)
		}
		return res.stdout
	}
	comment := func(identity, action string, flags ...string) string {
		t.Helper()
		return run(identity, append([]string{"space", "pending", "comment", action, inboxCLISpace, proposal.ProposalID, "--target-kind", "WIKI_PROPOSAL"}, flags...)...)
	}
	inboxOut := run(cliAdminPrincipal.IdentityID, "inbox", "list", "--kind", "WIKI_PROPOSAL", "--space", inboxCLISpace)
	items := decodeCLIJSON[server.InboxResp](t, inboxOut).Items
	if len(items) != 1 || items[0].Kind != server.InboxWikiProposal || items[0].ProposalID != proposal.ProposalID {
		t.Fatalf("inbox list did not return the wiki proposal: %s", inboxOut)
	}
	fields := decodeCLIJSON[map[string]json.RawMessage](t, inboxOut)
	var rawItems []json.RawMessage
	if err := json.Unmarshal(fields["items"], &rawItems); err != nil || len(rawItems) != 1 {
		t.Fatalf("decode CLI inbox items: %v %s", err, inboxOut)
	}
	itemFields := decodeCLIJSON[map[string]json.RawMessage](t, string(rawItems[0]))
	for _, key := range []string{"pending_ledger_adds", "retract_links"} {
		value, ok := itemFields[key]
		if !ok {
			t.Fatalf("CLI wiki inbox item omitted %s: %s", key, inboxOut)
		}
		var list []json.RawMessage
		if err := json.Unmarshal(value, &list); err != nil || list == nil || len(list) != 0 {
			t.Fatalf("CLI wiki inbox %s must be []: %s", key, value)
		}
	}
	listed := decodeCLIJSON[server.CommentsResp](t, comment(inboxCLIEditor, "list")).Comments
	if len(listed) != 0 {
		t.Fatalf("expected empty wiki thread: %+v", listed)
	}
	created := decodeCLIJSON[collab.ReviewComment](t, comment(inboxCLIEditor, "add", "--body", "Wiki review note"))
	if created.CommentID == "" || created.TargetKind != collab.CommentTargetWikiProposal || created.TargetID != proposal.ProposalID ||
		created.SpacePath != inboxCLISpace || created.Body != "Wiki review note" {
		t.Fatalf("wiki comment add failed: %+v", created)
	}
	resolved := decodeCLIJSON[collab.ReviewComment](t, comment(cliAdminPrincipal.IdentityID, "resolve", created.CommentID, "--resolved=true"))
	if !resolved.Resolved || resolved.SpacePath != inboxCLISpace {
		t.Fatalf("wiki comment resolve failed: %+v", resolved)
	}
	reopened := decodeCLIJSON[collab.ReviewComment](t, comment(cliAdminPrincipal.IdentityID, "resolve", created.CommentID, "--resolved=false"))
	if reopened.Resolved {
		t.Fatalf("wiki comment reopen failed: %+v", reopened)
	}
	listed = decodeCLIJSON[server.CommentsResp](t, comment(inboxCLIEditor, "list")).Comments
	if len(listed) != 1 || listed[0].CommentID != created.CommentID || listed[0].Resolved {
		t.Fatalf("wiki thread list mismatch: %+v", listed)
	}
	inboxOut = run(cliAdminPrincipal.IdentityID, "inbox", "list", "--kind", "WIKI_PROPOSAL", "--entity", inboxCLIEntity)
	items = decodeCLIJSON[server.InboxResp](t, inboxOut).Items
	if len(items) != 1 || items[0].UnresolvedCommentCount == nil || *items[0].UnresolvedCommentCount != 1 {
		t.Fatalf("inbox should show one unresolved wiki comment: %s", inboxOut)
	}
}
