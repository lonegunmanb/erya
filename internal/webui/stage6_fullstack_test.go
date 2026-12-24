package webui_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

type fullstackServer struct {
	URL string
}

const fullstackPlaceholderMarker = "WebUI 尚未构建"

var (
	webUIScriptPattern = regexp.MustCompile(`<script[^>]*\bsrc="(/assets/[^"]+\.js)"`)
	webUIStylePattern  = regexp.MustCompile(`<link[^>]*\bhref="(/assets/[^"]+\.css)"`)
)

const (
	fullstackToken = "stage6-fullstack-token"
	fullstackPDF   = "%PDF-1.7\n1 0 obj\n<< /Type /Catalog >>\nendobj\n%%EOF\n"
)

var fullstackAdmin = protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}

type fullstackCatalogEnvelope struct {
	Catalog domain.CatalogState `json:"catalog"`
}

type fullstackEvalEnvelope struct {
	domain.UnionEvalResult
	CostMetrics *server.EvalCostMetrics `json:"cost_metrics,omitempty"`
}

func TestStage6_FullStack_ServerCLIRESTAndEmbeddedWebUI(t *testing.T) {
	t.Parallel()
	web := newFullstackServer(t)
	admin := fullstackHeaders()

	t.Run("embedded_webui_spa_and_security_headers", func(t *testing.T) {
		for _, target := range []string{"/", "/spaces"} {
			if err := validateEmbeddedWebUI(t.Context(), web.URL, target); err != nil {
				t.Fatalf("GET %s embedded WebUI validation failed: %v", target, err)
			}
		}
		missing := fullstackGet(t, web.URL+"/assets/missing-entry.js", nil)
		if missing.status != http.StatusNotFound {
			t.Fatalf("GET missing asset status=%d, want 404", missing.status)
		}
	})

	seedFullstackFixture(t, web.URL, admin)

	t.Run("session_cookie_ws_and_cookie_scope", func(t *testing.T) {
		cookie := issueFullstackSession(t, web.URL)
		if cookie.Value == "" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode ||
			cookie.Path != "/api/v1" || cookie.Secure || cookie.Domain != "" {
			t.Fatalf("unexpected session cookie attributes: %+v", cookie)
		}
		catalogResp := fullstackGet(t, web.URL+"/api/v1/catalog", map[string]string{"Cookie": cookie.String()})
		if catalogResp.status != http.StatusUnauthorized {
			t.Fatalf("cookie-only catalog GET status=%d, want 401", catalogResp.status)
		}
		checkFullstackWebSocket(t, web.URL, cookie, web.URL, http.StatusSwitchingProtocols)
		checkFullstackWebSocket(t, web.URL, cookie, "https://evil.example", http.StatusForbidden)
	})

	t.Run("cookie_ws_delivers_events", func(t *testing.T) {
		cookie := issueFullstackSession(t, web.URL)
		dialCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		conn, resp, err := websocket.Dial(dialCtx, web.URL+"/api/v1/ws?tail_only=true", &websocket.DialOptions{
			HTTPHeader: http.Header{
				"Cookie": {cookie.String()},
				"Origin": {web.URL},
			},
		})
		if resp != nil && resp.Body != nil {
			t.Cleanup(func() { _ = resp.Body.Close() })
		}
		if err != nil {
			t.Fatalf("dial cookie ws: %v surface=%v", err, resp)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		status, raw := fullstackDoJSON(t, http.MethodPost, web.URL+"/api/v1/spaces/mutations", admin, map[string]any{
			"space_path": "/explorer",
			"summary":    "ws-live-event",
			"mutation": domain.WriteMutation{
				Claims: []domain.Claim{{
					ID: "claim-ws-live", ObsID: "obs-gamma", Predicate: "flagged",
					ArgMentionIDs: []string{"entity:gamma"}, Polarity: domain.PolarityPositive, Author: fullstackAdmin,
				}},
			},
		})
		fullstackRequireStatus(t, status, raw, http.StatusOK, "REST space mutation for cookie WS event")
		deadline := time.Now().Add(5 * time.Second)
		for {
			readCtx, readCancel := context.WithDeadline(t.Context(), deadline)
			msgType, payload, readErr := conn.Read(readCtx)
			readCancel()
			if readErr != nil {
				t.Fatalf("read cookie WS frame: %v", readErr)
			}
			if msgType != websocket.MessageText {
				continue
			}
			var frame server.StreamFrame
			if unmarshalErr := json.Unmarshal(payload, &frame); unmarshalErr != nil {
				t.Fatalf("decode cookie WS frame %q: %v", payload, unmarshalErr)
			}
			if frame.Kind == server.FrameHeartbeat {
				continue
			}
			if frame.Kind != server.FrameEvent || frame.Record == nil {
				t.Fatalf("unexpected cookie WS frame: %+v", frame)
			}
			if frame.Record.Event.Summary != "ws-live-event" {
				t.Fatalf("cookie WS event summary=%q, want ws-live-event", frame.Record.Event.Summary)
			}
			if frame.Record.Event.Type != domain.EventRevisionCommitted {
				t.Fatalf("cookie WS event type=%q, want %q", frame.Record.Event.Type, domain.EventRevisionCommitted)
			}
			return
		}
	})

	t.Run("rest_and_cli_eval_parity", func(t *testing.T) {
		reqBody := map[string]any{
			"mode":              "ROOTS",
			"viewer_space_path": "/explorer",
			"root_entity_ids":   []string{"entity:alpha"},
			"budget":            map[string]any{"max_hops": 3},
		}
		status, raw := fullstackDoJSON(t, http.MethodPost, web.URL+"/api/v1/eval", admin, reqBody)
		fullstackRequireStatus(t, status, raw, http.StatusOK, "REST eval")
		restEval := decodeFullstackJSON[fullstackEvalEnvelope](t, raw)
		cliRaw := runFullstackCLI(t, web.URL, "", "eval", "--space", "/explorer", "--root", "entity:alpha", "--json")
		cliEval := decodeFullstackJSON[fullstackEvalEnvelope](t, cliRaw)
		if restEval.Status != domain.EvalComplete || cliEval.Status != domain.EvalComplete {
			t.Fatalf("eval status REST=%s CLI=%s, want COMPLETE", restEval.Status, cliEval.Status)
		}
		if restEval.Snapshot == nil || cliEval.Snapshot == nil || len(restEval.Snapshot.Facts) == 0 {
			t.Fatalf("expected grounded facts, REST=%+v CLI=%+v", restEval.Snapshot, cliEval.Snapshot)
		}
		if !reflect.DeepEqual(restEval.Snapshot.Facts, cliEval.Snapshot.Facts) ||
			!reflect.DeepEqual(restEval.Snapshot.OrderedFacts, cliEval.Snapshot.OrderedFacts) {
			t.Fatalf("REST and CLI eval facts diverged: REST=%+v CLI=%+v", restEval.Snapshot, cliEval.Snapshot)
		}
	})

	t.Run("link_propose_inbox_and_review_parity", func(t *testing.T) {
		runFullstackCLI(t, web.URL, "",
			"link", "propose",
			"--id", "link-1",
			"--source-space", "/explorer",
			"--source-entity", "entity:gamma",
			"--target-space", "/target",
			"--target-entity", "entity:beta",
			"--predicate", "flagged",
			"--evidence-space", "/explorer",
			"--evidence-claim", "claim-gamma",
			"--json",
		)
		cat := fullstackCatalog(t, web.URL, admin)
		link, ok := cat.Catalog.PeerLinks["link-1"]
		if !ok {
			t.Fatal("proposed link-1 missing from catalog")
		}
		if link.Status != domain.PeerLinkPendingSource && link.Status != domain.PeerLinkPendingTarget {
			t.Fatalf("link-1 status after propose = %s", link.Status)
		}
		restInbox := decodeFullstackJSON[server.InboxResp](
			t, fullstackGet(t, web.URL+"/api/v1/inbox", admin).body,
		)
		cliInboxRaw := runFullstackCLI(t, web.URL, "", "inbox", "list", "--json")
		cliInbox := decodeFullstackJSON[server.InboxResp](t, cliInboxRaw)
		if len(restInbox.Items) != len(cliInbox.Items) {
			t.Fatalf("inbox item counts REST=%d CLI=%d", len(restInbox.Items), len(cliInbox.Items))
		}
		if len(restInbox.Items) != 1 || restInbox.Items[0].LinkID != "link-1" {
			t.Fatalf("expected pending link-1 inbox item, got %+v", restInbox.Items)
		}
		runFullstackCLI(t, web.URL, "",
			"link", "review", "link-1",
			"--side", "TARGET",
			"--expected-version", fmt.Sprintf("%d", link.Version),
			"--approve",
			"--comment", "verified",
			"--json",
		)
		cat = fullstackCatalog(t, web.URL, admin)
		if cat.Catalog.PeerLinks["link-1"].Status != domain.PeerLinkActive {
			t.Fatalf("link-1 status after target approval = %s", cat.Catalog.PeerLinks["link-1"].Status)
		}
	})

	t.Run("entity_move_and_settings_cli_parity", func(t *testing.T) {
		runFullstackCLI(t, web.URL, "",
			"entity", "move", "entity:alpha",
			"--from", "/explorer",
			"--to", "/target",
			"--json",
		)
		cat := fullstackCatalog(t, web.URL, admin)
		if got := cat.Catalog.EntityRegistry["entity:alpha"].OwnerSpacePath; got != "/target" {
			t.Fatalf("entity:alpha owner space after move = %q, want /target", got)
		}
		runFullstackCLI(t, web.URL, "",
			"entity", "settings", "entity:alpha",
			"--space", "/target",
			"--visibility", "PRIVATE",
			"--json",
		)
		cat = fullstackCatalog(t, web.URL, admin)
		if got := cat.Catalog.EntityRegistry["entity:alpha"].Visibility; got != domain.VisibilityPrivate {
			t.Fatalf("entity:alpha visibility after settings = %q, want PRIVATE", got)
		}
		runFullstackCLI(t, web.URL, "",
			"entity", "settings", "entity:alpha",
			"--space", "/target",
			"--visibility", "PUBLIC",
			"--json",
		)
		cat = fullstackCatalog(t, web.URL, admin)
		if got := cat.Catalog.EntityRegistry["entity:alpha"].Visibility; got != domain.VisibilityPublic {
			t.Fatalf("entity:alpha visibility after restore = %q, want PUBLIC", got)
		}
	})

	t.Run("wiki_and_draft_rest_cli_parity", func(t *testing.T) {
		wikiPutRaw := runFullstackCLI(t, web.URL, "# Alpha\n\nEvidence body\n",
			"wiki", "put", "entity:alpha",
			"--base-version", "0",
			"--summary", "Initial notes",
			"--file", "-",
			"--json",
		)
		wikiPut := decodeFullstackJSON[server.WikiPutResp](t, wikiPutRaw)
		if wikiPut.Document == nil || wikiPut.Document.Version != 1 ||
			!strings.Contains(wikiPut.Document.ContentMarkdown, "Alpha") {
			t.Fatalf("wiki put response = %+v", wikiPut)
		}
		cliWikiRaw := runFullstackCLI(t, web.URL, "", "wiki", "get", "entity:alpha", "--json")
		cliWiki := decodeFullstackJSON[server.WikiReadResp](t, cliWikiRaw)
		restWiki := decodeFullstackJSON[server.WikiReadResp](
			t, fullstackGet(t, web.URL+"/api/v1/wiki/entity:alpha", admin).body,
		)
		if cliWiki.Version != 1 || restWiki.Version != 1 ||
			cliWiki.ContentMarkdown != restWiki.ContentMarkdown ||
			!strings.Contains(restWiki.ContentMarkdown, "Alpha") {
			t.Fatalf("wiki parity mismatch CLI=%+v REST=%+v", cliWiki, restWiki)
		}

		draftRaw := runFullstackCLI(t, web.URL, "## Draft\n",
			"draft", "put", "entity:alpha",
			"--file", "-",
			"--summary", "WIP",
			"--json",
		)
		draft := decodeFullstackJSON[collab.UserDraft](t, draftRaw)
		if draft.EntityID != "entity:alpha" || !strings.Contains(draft.ContentMarkdown, "Draft") {
			t.Fatalf("draft put response = %+v", draft)
		}
		restDrafts := decodeFullstackJSON[server.DraftsResp](
			t, fullstackGet(t, web.URL+"/api/v1/drafts", admin).body,
		)
		cliDrafts := decodeFullstackJSON[server.DraftsResp](
			t, runFullstackCLI(t, web.URL, "", "draft", "list", "--json"),
		)
		if len(restDrafts.Drafts) != 1 || len(cliDrafts.Drafts) != 1 ||
			restDrafts.Drafts[0].EntityID != "entity:alpha" || cliDrafts.Drafts[0].EntityID != "entity:alpha" {
			t.Fatalf("draft list parity REST=%+v CLI=%+v", restDrafts, cliDrafts)
		}
		runFullstackCLI(t, web.URL, "", "draft", "rm", "entity:alpha")
		afterRm := decodeFullstackJSON[server.DraftsResp](
			t, runFullstackCLI(t, web.URL, "", "draft", "list", "--json"),
		)
		if len(afterRm.Drafts) != 0 {
			t.Fatalf("expected empty drafts after rm, got %+v", afterRm)
		}
	})

	t.Run("blob_rest_cli_cookie_range_parity", func(t *testing.T) {
		filePath := filepath.Join(t.TempDir(), "evidence.pdf")
		if err := os.WriteFile(filePath, []byte(fullstackPDF), 0o600); err != nil {
			t.Fatal(err)
		}
		uploadRaw := runFullstackCLI(t, web.URL, "",
			"blob", "upload", filePath,
			"--space", "/target",
			"--title", "Evidence PDF",
			"--json",
		)
		meta := decodeFullstackJSON[blob.BlobMeta](t, uploadRaw)
		if meta.BlobID == "" || meta.SpacePath != "/target" || meta.ContentType != "application/pdf" ||
			meta.SizeBytes != int64(len(fullstackPDF)) {
			t.Fatalf("blob upload meta = %+v", meta)
		}
		restMetaResp := fullstackGet(t, web.URL+"/api/v1/blobs/"+url.PathEscape(meta.BlobID)+"/meta", admin)
		fullstackRequireStatus(t, restMetaResp.status, restMetaResp.body, http.StatusOK, "REST blob meta")
		restMeta := decodeFullstackJSON[blob.BlobMeta](t, restMetaResp.body)
		if restMeta != meta {
			t.Fatalf("REST blob meta = %+v, CLI = %+v", restMeta, meta)
		}
		cliMeta := decodeFullstackJSON[blob.BlobMeta](
			t, runFullstackCLI(t, web.URL, "", "blob", "meta", meta.BlobID, "--json"),
		)
		if cliMeta != meta {
			t.Fatalf("CLI blob meta = %+v, upload = %+v", cliMeta, meta)
		}

		cookie := issueFullstackSession(t, web.URL)
		cookieMeta := fullstackGet(t, web.URL+"/api/v1/blobs/"+url.PathEscape(meta.BlobID)+"/meta",
			map[string]string{"Cookie": cookie.String()})
		if cookieMeta.status != http.StatusUnauthorized {
			t.Fatalf("cookie-only blob meta status=%d, want 401", cookieMeta.status)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
			web.URL+"/api/v1/blobs/"+url.PathEscape(meta.BlobID), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(cookie)
		req.Header.Set("Range", "bytes=0-15")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		if resp.StatusCode != http.StatusPartialContent {
			t.Fatalf("cookie blob range status=%d body=%s", resp.StatusCode, body)
		}
		wantRange := fmt.Sprintf("bytes 0-15/%d", len(fullstackPDF))
		if got := resp.Header.Get("Content-Range"); got != wantRange {
			t.Fatalf("Content-Range=%q, want %q", got, wantRange)
		}
		if string(body) != fullstackPDF[:16] ||
			!strings.HasPrefix(resp.Header.Get("Content-Type"), "application/pdf") {
			t.Fatalf("cookie blob range body=%q content-type=%q", body, resp.Header.Get("Content-Type"))
		}

		outPath := filepath.Join(t.TempDir(), "downloaded.pdf")
		runFullstackCLI(t, web.URL, "", "blob", "download", meta.BlobID, "--out", outPath)
		downloaded, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(downloaded) != fullstackPDF {
			t.Fatalf("downloaded blob = %q, want %q", downloaded, fullstackPDF)
		}
	})

	t.Run("archive_restore_space_and_entity_cli_parity", func(t *testing.T) {
		runFullstackCLI(t, web.URL, "",
			"space", "archive", "/explorer",
			"--confirm-path", "/explorer",
			"--reason", "completed research",
			"--json",
		)
		cat := fullstackCatalog(t, web.URL, admin)
		if _, visible := cat.Catalog.Spaces["/explorer"]; visible {
			t.Fatal("archived space /explorer remained visible in projected catalog")
		}
		restBin := decodeFullstackJSON[server.ArchiveBinResp](
			t, fullstackGet(t, web.URL+"/api/v1/archive-bin?kind=SPACE", admin).body,
		)
		cliBin := decodeFullstackJSON[server.ArchiveBinResp](
			t, runFullstackCLI(t, web.URL, "", "archive", "list", "--kind", "SPACE", "--json"),
		)
		if !containsArchivedItem(restBin.Items, "/explorer") || !containsArchivedItem(cliBin.Items, "/explorer") ||
			len(restBin.Items) != len(cliBin.Items) {
			t.Fatalf("archive bin space parity REST=%+v CLI=%+v", restBin.Items, cliBin.Items)
		}
		runFullstackCLI(t, web.URL, "", "archive", "restore", "--kind", "SPACE", "/explorer", "--json")
		cat = fullstackCatalog(t, web.URL, admin)
		if cat.Catalog.Spaces["/explorer"].Archived || cat.Catalog.Spaces["/explorer"].Path != "/explorer" {
			t.Fatalf("space /explorer not restored into catalog: %+v", cat.Catalog.Spaces["/explorer"])
		}

		runFullstackCLI(t, web.URL, "",
			"entity", "archive", "entity:beta",
			"--space", "/target",
			"--reason", "cleanup",
			"--json",
		)
		cat = fullstackCatalog(t, web.URL, admin)
		if _, visible := cat.Catalog.EntityRegistry["entity:beta"]; visible {
			t.Fatal("archived entity:beta remained visible in projected catalog")
		}
		restEntityBin := decodeFullstackJSON[server.ArchiveBinResp](
			t, fullstackGet(t, web.URL+"/api/v1/archive-bin?kind=ENTITY", admin).body,
		)
		cliEntityBin := decodeFullstackJSON[server.ArchiveBinResp](
			t, runFullstackCLI(t, web.URL, "", "archive", "list", "--kind", "ENTITY", "--json"),
		)
		if !containsArchivedItem(restEntityBin.Items, "entity:beta") ||
			!containsArchivedItem(cliEntityBin.Items, "entity:beta") ||
			len(restEntityBin.Items) != len(cliEntityBin.Items) {
			t.Fatalf("archive bin entity parity REST=%+v CLI=%+v", restEntityBin.Items, cliEntityBin.Items)
		}
		runFullstackCLI(t, web.URL, "",
			"archive", "restore", "--kind", "ENTITY", "entity:beta",
			"--to-space", "/target",
			"--json",
		)
		cat = fullstackCatalog(t, web.URL, admin)
		restored := cat.Catalog.EntityRegistry["entity:beta"]
		if restored.Archived || restored.OwnerSpacePath != "/target" {
			t.Fatalf("entity:beta not restored into catalog: %+v", restored)
		}
	})
}

func TestStage6FullStack_Adversarial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"cookie_only_mutation_denied", fullstackAdversarialCookieMutation},
		{"cross_origin_ws_rejected", fullstackAdversarialCrossOriginWS},
		{"reserved_api_path_not_spa", fullstackAdversarialReservedAPI},
		{"root_and_mismatched_archive_confirmation_rejected", fullstackAdversarialArchiveGuards},
		{"unbuilt_webui_placeholder_rejected", fullstackAdversarialUnbuiltWebUIPlaceholder},
		{"missing_webui_asset_rejected", fullstackAdversarialMissingWebUIAsset},
	} {
		t.Run(tc.name, tc.run)
	}
}

func fullstackAdversarialCookieMutation(t *testing.T) {
	t.Parallel()
	web := newFullstackServer(t)
	cookie := issueFullstackSession(t, web.URL)
	status, raw := fullstackDoJSON(t, http.MethodPost, web.URL+"/api/v1/spaces",
		map[string]string{"Cookie": cookie.String()}, map[string]any{"space_path": "/denied"})
	if status != http.StatusUnauthorized {
		t.Fatalf("cookie-only space creation status=%d body=%s, want 401", status, raw)
	}
	status, raw = fullstackDoJSON(t, http.MethodPost, web.URL+"/api/v1/entities/move",
		map[string]string{"Cookie": cookie.String()},
		map[string]any{"entity_id": "entity:alpha", "from_space_path": "/a", "to_space_path": "/b"})
	if status != http.StatusUnauthorized {
		t.Fatalf("cookie-only entity move status=%d body=%s, want 401", status, raw)
	}
}

func fullstackAdversarialCrossOriginWS(t *testing.T) {
	t.Parallel()
	web := newFullstackServer(t)
	cookie := issueFullstackSession(t, web.URL)
	checkFullstackWebSocket(t, web.URL, cookie, "https://evil.example", http.StatusForbidden)
}

func fullstackAdversarialReservedAPI(t *testing.T) {
	t.Parallel()
	web := newFullstackServer(t)
	resp := fullstackGet(t, web.URL+"/api/v1/does-not-exist", fullstackHeaders())
	if resp.status != http.StatusNotFound {
		t.Fatalf("reserved unknown API status=%d body=%s, want 404", resp.status, resp.body)
	}
	if !strings.HasPrefix(resp.header.Get("Content-Type"), "application/json") ||
		strings.Contains(strings.ToLower(string(resp.body)), "<html") ||
		!strings.Contains(string(resp.body), "NOT_FOUND") {
		t.Fatalf("reserved unknown API served unexpected body=%q content-type=%q",
			resp.body, resp.header.Get("Content-Type"))
	}
}

func fullstackAdversarialArchiveGuards(t *testing.T) {
	t.Parallel()
	web := newFullstackServer(t)
	admin := fullstackHeaders()
	seedFullstackSpaces(t, web.URL, admin, "/explorer")
	for _, body := range []map[string]any{
		{"space_path": "/", "confirm_path": "/", "reason": "forbidden"},
		{"space_path": "/explorer", "confirm_path": "/wrong", "reason": "mismatch"},
	} {
		status, raw := fullstackDoJSON(t, http.MethodPost, web.URL+"/api/v1/spaces/archive", admin, body)
		if status < 400 || status >= 500 {
			t.Fatalf("archive %v status=%d body=%s, want 4xx", body, status, raw)
		}
	}
	cat := fullstackCatalog(t, web.URL, admin)
	if cat.Catalog.Spaces["/explorer"].Archived {
		t.Fatal("failed archive confirmation still archived /explorer")
	}
	status, raw := fullstackDoJSON(t, http.MethodPost, web.URL+"/api/v1/spaces/archive", admin,
		map[string]any{"space_path": "/", "confirm_path": "/", "reason": "forbidden"})
	if status != http.StatusBadRequest && status != http.StatusConflict {
		t.Fatalf("root archive status=%d body=%s", status, raw)
	}
}

func fullstackAdversarialUnbuiltWebUIPlaceholder(t *testing.T) {
	t.Parallel()
	const placeholder = `<!doctype html>
<html lang="zh-CN">
  <head>
    <meta charset="UTF-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1.0" />
    <title>ERYA // 尔雅</title>
  </head>
  <body>
    <div id="app">ERYA // 尔雅 — WebUI 尚未构建，请在 web/ 目录运行 npm run build。</div>
  </body>
</html>`
	srv := httptest.NewServer(fullstackFakeWebUIHandler(placeholder, nil))
	t.Cleanup(srv.Close)
	for _, target := range []string{"/", "/spaces"} {
		err := validateEmbeddedWebUI(t.Context(), srv.URL, target)
		if err == nil {
			t.Fatalf("validateEmbeddedWebUI accepted the unbuilt placeholder for %s", target)
		}
		if !strings.Contains(err.Error(), "placeholder") {
			t.Fatalf("validateEmbeddedWebUI rejected %s for wrong reason: %v", target, err)
		}
	}
}

func fullstackAdversarialMissingWebUIAsset(t *testing.T) {
	t.Parallel()
	const index = `<!doctype html>
<html lang="zh-CN">
  <head>
    <meta charset="UTF-8" />
    <title>ERYA // 尔雅</title>
    <script type="module" crossorigin src="/assets/index-missing.js"></script>
    <link rel="stylesheet" crossorigin href="/assets/index-missing.css" />
  </head>
  <body><div id="app"></div></body>
</html>`
	srv := httptest.NewServer(fullstackFakeWebUIHandler(index, nil))
	t.Cleanup(srv.Close)
	err := validateEmbeddedWebUI(t.Context(), srv.URL, "/")
	if err == nil {
		t.Fatal("validateEmbeddedWebUI accepted an index referencing missing assets")
	}
	if !strings.Contains(err.Error(), "status=404") {
		t.Fatalf("validateEmbeddedWebUI rejected missing asset for wrong reason: %v", err)
	}
}

func fullstackFakeWebUIHandler(
	indexHTML string, assets map[string]struct{ contentType, body string },
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "/spaces":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Referrer-Policy", "no-referrer")
			_, _ = io.WriteString(w, indexHTML)
		default:
			asset, ok := assets[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", asset.contentType)
			_, _ = io.WriteString(w, asset.body)
		}
	})
}

// builtWebUIFixture is a reproducible copy of the Vite production build output
// (`cd web && npm run build`). It lets the fullstack test compile and run the
// production erya executable on a clean checkout where internal/webui/dist
// contains only the tracked placeholder, without modifying tracked files.
const builtWebUIFixture = "internal/webui/testdata/builtwebui"

func fullstackModuleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("locate module root: %v", err)
	}
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate go.mod from %s", dir)
		}
		dir = parent
	}
}

func fullstackOverlayPath(t *testing.T, moduleRoot string) string {
	t.Helper()
	distIndex := filepath.Join(moduleRoot, "internal", "webui", "dist", "index.html")
	indexData, err := os.ReadFile(distIndex)
	if err == nil && !strings.Contains(string(indexData), fullstackPlaceholderMarker) {
		return ""
	}
	fixtureRoot := filepath.Join(moduleRoot, filepath.FromSlash(builtWebUIFixture))
	fixtureIndex := filepath.Join(fixtureRoot, "index.html")
	if _, statErr := os.Stat(fixtureIndex); statErr != nil {
		t.Fatalf("built WebUI fixture missing at %s: %v", fixtureIndex, statErr)
	}
	replace := map[string]string{
		distIndex: fixtureIndex,
	}
	assetsDir := filepath.Join(fixtureRoot, "assets")
	entries, readErr := os.ReadDir(assetsDir)
	if readErr != nil {
		t.Fatalf("read built WebUI fixture assets %s: %v", assetsDir, readErr)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		replace[filepath.Join(moduleRoot, "internal", "webui", "dist", "assets", name)] =
			filepath.Join(assetsDir, name)
	}
	payload, marshalErr := json.Marshal(struct {
		Replace map[string]string `json:"Replace"`
	}{Replace: replace})
	if marshalErr != nil {
		t.Fatalf("marshal WebUI overlay: %v", marshalErr)
	}
	overlayPath := filepath.Join(t.TempDir(), "webui-overlay.json")
	if writeErr := os.WriteFile(overlayPath, payload, 0o600); writeErr != nil {
		t.Fatalf("write WebUI overlay: %v", writeErr)
	}
	return overlayPath
}

func fullstackBinaryFilename(goos string) string {
	if goos == "windows" {
		return "erya.exe"
	}
	return "erya"
}

func TestStage6FullStack_PlatformBinaryFilename(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		goos string
		want string
	}{
		{name: "windows", goos: "windows", want: "erya.exe"},
		{name: "linux", goos: "linux", want: "erya"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := fullstackBinaryFilename(tc.goos); got != tc.want {
				t.Fatalf("fullstackBinaryFilename(%q) = %q, want %q", tc.goos, got, tc.want)
			}
		})
	}
}

func buildFullstackBinary(t *testing.T, moduleRoot, overlay string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), fullstackBinaryFilename(runtime.GOOS))
	args := []string{"build"}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	args = append(args, "-o", binary, "./cmd/erya")
	buildCmd := exec.CommandContext(t.Context(), "go", args...)
	buildCmd.Dir = moduleRoot
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	output, err := buildCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build production erya executable: %v\n%s", err, output)
	}
	return binary
}

func newFullstackServer(t *testing.T) *fullstackServer {
	t.Helper()
	moduleRoot := fullstackModuleRoot(t)
	overlay := fullstackOverlayPath(t, moduleRoot)
	binary := buildFullstackBinary(t, moduleRoot, overlay)
	cmd := exec.Command(binary,
		"server",
		"--in-memory",
		"--listen", "127.0.0.1:0",
		"--auth-token", fullstackToken,
		"--bootstrap-admin", "user:admin",
		"--disable-search",
		"--event-poll-interval", "5ms",
		"--search-poll-interval", "5ms",
	)
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatalf("production erya server stderr pipe: %v", err)
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		t.Fatalf("start production erya server: %v", err)
	}
	listening := make(chan string, 1)
	var stderrMu sync.Mutex
	var stderr bytes.Buffer
	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		scanner := bufio.NewScanner(stderrPipe)
		for scanner.Scan() {
			line := scanner.Text()
			stderrMu.Lock()
			stderr.WriteString(line)
			stderr.WriteByte('\n')
			stderrMu.Unlock()
			const prefix = "erya server listening on http://"
			if strings.HasPrefix(line, prefix) {
				select {
				case listening <- strings.TrimPrefix(line, prefix):
				default:
				}
			}
		}
	}()
	stderrText := func() string {
		stderrMu.Lock()
		defer stderrMu.Unlock()
		return stderr.String()
	}
	var addr string
	select {
	case addr = <-listening:
	case <-scanDone:
		waitErr := cmd.Wait()
		t.Fatalf("production erya server exited before listening: %v\nstdout:\n%s\nstderr:\n%s",
			waitErr, stdout.String(), stderrText())
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		<-scanDone
		waitErr := cmd.Wait()
		t.Fatalf("timed out waiting for production erya server to listen: %v\nstdout:\n%s\nstderr:\n%s",
			waitErr, stdout.String(), stderrText())
	}
	t.Cleanup(func() {
		signalErr := cmd.Process.Signal(os.Interrupt)
		if signalErr != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-scanDone:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-scanDone
		}
		waitErr := cmd.Wait()
		if waitErr != nil && signalErr == nil {
			t.Errorf("production erya server shutdown error: %v\nstderr:\n%s", waitErr, stderrText())
		}
	})
	return &fullstackServer{URL: "http://" + addr}
}

func seedFullstackFixture(t *testing.T, baseURL string, admin map[string]string) {
	t.Helper()
	seedFullstackSpaces(t, baseURL, admin, "/explorer", "/target")
	terms := []domain.TermDef{
		{
			Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive,
			OriginSpace: "/", Version: 1, Visibility: domain.VisibilityPublic,
		},
		{
			Name: "flagged", Kind: domain.TermPredicate, Lifecycle: domain.LifecycleActive,
			OriginSpace: "/", Version: 1, Visibility: domain.VisibilityPublic,
			Roles: []domain.RoleDef{{Name: "who", EntityKind: "person"}},
		},
	}
	status, raw := fullstackDoJSON(t, http.MethodPost, baseURL+"/api/v1/spaces/mutations", admin, map[string]any{
		"space_path": "/",
		"summary":    "seed ontology",
		"mutation":   domain.WriteMutation{Terms: terms},
	})
	fullstackRequireStatus(t, status, raw, http.StatusOK, "seed ontology mutation")

	for _, space := range []string{"/explorer", "/target"} {
		status, raw = fullstackDoJSON(t, http.MethodPut, baseURL+"/api/v1/spaces/imports", admin, map[string]any{
			"space_path": space,
			"imports":    []map[string]any{{"space_path": "/", "mode": "ONTOLOGY_AND_RULES"}},
		})
		fullstackRequireStatus(t, status, raw, http.StatusOK, "seed imports "+space)
		status, raw = fullstackDoJSON(t, http.MethodPut, baseURL+"/api/v1/spaces/visibility", admin, map[string]any{
			"space_path":                space,
			"package_visibility":        "PUBLIC",
			"default_object_visibility": "PUBLIC",
		})
		fullstackRequireStatus(t, status, raw, http.StatusOK, "seed visibility "+space)
	}
	seedFullstackFact(t, baseURL, admin, "/explorer", "entity:alpha", "Alpha")
	seedFullstackFact(t, baseURL, admin, "/explorer", "entity:gamma", "Gamma")
	seedFullstackFact(t, baseURL, admin, "/target", "entity:beta", "Beta")
	for _, item := range []struct{ space, entity string }{
		{"/explorer", "entity:alpha"},
		{"/explorer", "entity:gamma"},
		{"/target", "entity:beta"},
	} {
		status, raw := fullstackDoJSON(t, http.MethodPut,
			baseURL+"/api/v1/entities/"+url.PathEscape(item.entity)+"/settings", admin,
			map[string]any{"space_path": item.space, "visibility": "PUBLIC"})
		fullstackRequireStatus(t, status, raw, http.StatusOK, "seed entity visibility "+item.entity)
	}
}

func seedFullstackSpaces(t *testing.T, baseURL string, admin map[string]string, paths ...string) {
	t.Helper()
	for _, path := range paths {
		status, raw := fullstackDoJSON(t, http.MethodPost, baseURL+"/api/v1/spaces", admin,
			map[string]any{"space_path": path})
		fullstackRequireStatus(t, status, raw, http.StatusCreated, "create space "+path)
	}
}

func seedFullstackFact(t *testing.T, baseURL string, admin map[string]string, space, entity, surface string) {
	t.Helper()
	label := strings.TrimPrefix(entity, "entity:")
	obsID := "obs-" + label
	claimID := "claim-" + label
	mut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: obsID, SpacePath: space, SourceID: "src-" + obsID,
			SourceKind: domain.SourceDirectRecord, Excerpt: "excerpt " + obsID, Author: fullstackAdmin,
		}},
		Mentions: []domain.ScopedMention{{
			ID: entity, ObsID: obsID, EntityKind: "person", SurfaceText: surface,
		}},
		Claims: []domain.Claim{{
			ID: claimID, ObsID: obsID, Predicate: "flagged",
			ArgMentionIDs: []string{entity}, Polarity: domain.PolarityPositive, Author: fullstackAdmin,
		}},
	}
	status, raw := fullstackDoJSON(t, http.MethodPost, baseURL+"/api/v1/spaces/mutations", admin, map[string]any{
		"space_path": space,
		"summary":    "seed fact " + label,
		"mutation":   mut,
	})
	fullstackRequireStatus(t, status, raw, http.StatusOK, "seed fact "+entity)
}

func fullstackHeaders() map[string]string {
	return map[string]string{
		server.HeaderPrincipalKind: string(protocol.PrincipalUser),
		server.HeaderIdentityID:    fullstackAdmin.IdentityID,
		"Authorization":            "Bearer " + fullstackToken,
	}
}

func fullstackCatalog(t *testing.T, baseURL string, headers map[string]string) fullstackCatalogEnvelope {
	t.Helper()
	resp := fullstackGet(t, baseURL+"/api/v1/catalog", headers)
	fullstackRequireStatus(t, resp.status, resp.body, http.StatusOK, "GET catalog")
	return decodeFullstackJSON[fullstackCatalogEnvelope](t, resp.body)
}

type fullstackHTTPResponse struct {
	status int
	header http.Header
	body   []byte
}

func fullstackGet(t *testing.T, target string, headers map[string]string) fullstackHTTPResponse {
	t.Helper()
	status, header, raw := fullstackRequest(t, http.MethodGet, target, headers, nil)
	return fullstackHTTPResponse{status: status, header: header, body: raw}
}

func fullstackDoJSON(
	t *testing.T, method, target string, headers map[string]string, body any,
) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	status, _, respBody := fullstackRequest(t, method, target, headers, raw)
	return status, respBody
}

func fullstackRequest(
	t *testing.T, method, target string, headers map[string]string, body []byte,
) (int, http.Header, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, target, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, raw
}

func issueFullstackSession(t *testing.T, baseURL string) *http.Cookie {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/api/v1/auth/session", nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range fullstackHeaders() {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/auth/session status=%d body=%s", resp.StatusCode, body)
	}
	cookies := resp.Cookies()
	if len(cookies) != 1 {
		t.Fatalf("session returned %d cookies, want 1", len(cookies))
	}
	if strings.Contains(string(body), cookies[0].Value) {
		t.Fatal("session cookie token leaked into response body")
	}
	return cookies[0]
}

func validateEmbeddedWebUI(ctx context.Context, baseURL, target string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+target, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s status=%d body=%s", target, resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		return fmt.Errorf("GET %s Content-Type=%q", target, got)
	}
	for header, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
	} {
		if got := resp.Header.Get(header); got != want {
			return fmt.Errorf("GET %s %s=%q, want %q", target, header, got, want)
		}
	}
	html := string(body)
	if !strings.Contains(html, `<div id="app"`) || !strings.Contains(html, "ERYA") {
		return fmt.Errorf("GET %s body is not the embedded WebUI shell: %q", target, html)
	}
	if strings.Contains(html, fullstackPlaceholderMarker) {
		return fmt.Errorf("GET %s served the unbuilt WebUI placeholder", target)
	}
	scriptMatch := webUIScriptPattern.FindStringSubmatch(html)
	if len(scriptMatch) != 2 {
		return fmt.Errorf("GET %s missing emitted entry JS reference", target)
	}
	styleMatch := webUIStylePattern.FindStringSubmatch(html)
	if len(styleMatch) != 2 {
		return fmt.Errorf("GET %s missing emitted entry CSS reference", target)
	}
	if err := validateEmbeddedWebUIAsset(ctx, baseURL, scriptMatch[1], "text/javascript; charset=utf-8", "createApp"); err != nil {
		return err
	}
	return validateEmbeddedWebUIAsset(ctx, baseURL, styleMatch[1], "text/css; charset=utf-8", "--erya-")
}

func validateEmbeddedWebUIAsset(ctx context.Context, baseURL, assetPath, wantContentType, marker string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+assetPath, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s status=%d", assetPath, resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != wantContentType {
		return fmt.Errorf("GET %s Content-Type=%q, want %q", assetPath, got, wantContentType)
	}
	if len(body) == 0 {
		return fmt.Errorf("GET %s returned empty asset", assetPath)
	}
	if strings.Contains(string(body), fullstackPlaceholderMarker) {
		return fmt.Errorf("GET %s returned placeholder content", assetPath)
	}
	if !strings.Contains(string(body), marker) {
		return fmt.Errorf("GET %s missing expected built asset marker %q", assetPath, marker)
	}
	return nil
}

func checkFullstackWebSocket(t *testing.T, baseURL string, cookie *http.Cookie, origin string, want int) {
	t.Helper()
	dialCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(dialCtx, baseURL+"/api/v1/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Cookie": {cookie.String()},
			"Origin": {origin},
		},
	})
	if resp != nil && resp.Body != nil {
		t.Cleanup(func() { _ = resp.Body.Close() })
	}
	if want == http.StatusSwitchingProtocols {
		if err != nil {
			t.Fatalf("dial %s ws: %v surface=%v", origin, err, resp)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		return
	}
	if err == nil {
		_ = conn.CloseNow()
		t.Fatalf("dial %s ws unexpectedly succeeded", origin)
	}
	if resp == nil || resp.StatusCode != want {
		t.Fatalf("dial %s ws status=%v err=%v, want %d", origin, resp, err, want)
	}
}

func runFullstackCLI(t *testing.T, baseURL, stdin string, args ...string) []byte {
	t.Helper()
	out, errOut, err := executeFullstackCLI(t, baseURL, stdin, args...)
	if err != nil {
		t.Fatalf("erya %s failed: %v (stdout=%s stderr=%s)", strings.Join(args, " "), err, out, errOut)
	}
	return []byte(out)
}

func executeFullstackCLI(t *testing.T, baseURL, stdin string, args ...string) (string, string, error) {
	t.Helper()
	cmd := cli.NewRootCmd()
	allArgs := append([]string{
		"--server", baseURL,
		"--principal-kind", "USER",
		"--identity", fullstackAdmin.IdentityID,
		"--token", fullstackToken,
	}, args...)
	cmd.SetArgs(allArgs)
	cmd.SetIn(strings.NewReader(stdin))
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	err := cmd.ExecuteContext(ctx)
	return out.String(), errOut.String(), err
}

func decodeFullstackJSON[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode JSON: %v (body %s)", err, raw)
	}
	return value
}

func fullstackRequireStatus(t *testing.T, status int, raw []byte, want int, label string) {
	t.Helper()
	if status != want {
		t.Fatalf("%s status=%d body=%s, want %d", label, status, raw, want)
	}
}

func containsArchivedItem(items []domain.ArchivedCatalogItem, id string) bool {
	for _, item := range items {
		if item.ID == id {
			return true
		}
	}
	return false
}
