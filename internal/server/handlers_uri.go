package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/domain"
)

type wikiReadURIResp struct {
	WikiReadResp
	WorkspaceID  domain.WorkspaceID `json:"workspace_id,omitempty"`
	CanonicalURI string             `json:"canonical_uri,omitempty"`
	DisplayURI   string             `json:"display_uri,omitempty"`
}

type wikiPutURIResp struct {
	WikiPutResp
	WorkspaceID  domain.WorkspaceID `json:"workspace_id,omitempty"`
	CanonicalURI string             `json:"canonical_uri,omitempty"`
	DisplayURI   string             `json:"display_uri,omitempty"`
}

func formatObjectURIs(wsID domain.WorkspaceID, entityID, title string, version uint64) (string, string) {
	if wsID == "" || strings.TrimSpace(entityID) == "" {
		return "", ""
	}
	ref := domain.CanonicalRef{
		WorkspaceID: wsID,
		Kind:        domain.ResourceKindObjects,
		EntityID:    entityID,
	}
	if version > 0 {
		ref.Version = strconv.FormatUint(version, 10)
	}
	canonical, err := domain.FormatCanonicalURI(ref)
	if err != nil {
		return "", ""
	}
	display, err := domain.FormatDisplayURI(ref, title)
	if err != nil || display == "" {
		display = canonical
	}
	return canonical, display
}

func formatDraftURIs(wsID domain.WorkspaceID, draftID string) (string, string) {
	if wsID == "" || strings.TrimSpace(draftID) == "" {
		return "", ""
	}
	ref := domain.CanonicalRef{
		WorkspaceID: wsID,
		Kind:        domain.ResourceKindDrafts,
		DraftID:     draftID,
	}
	canonical, err := domain.FormatCanonicalURI(ref)
	if err != nil {
		return "", ""
	}
	return canonical, canonical
}

func formatManifestURIs(wsID domain.WorkspaceID, digest string) (string, string) {
	if wsID == "" || strings.TrimSpace(digest) == "" {
		return "", ""
	}
	ref := domain.CanonicalRef{
		WorkspaceID:    wsID,
		Kind:           domain.ResourceKindManifests,
		ManifestDigest: digest,
	}
	canonical, err := domain.FormatCanonicalURI(ref)
	if err != nil {
		return "", ""
	}
	return canonical, canonical
}

func (h *wikiHandlers) writeWikiReadWithURIs(
	w http.ResponseWriter,
	resp WikiReadResp,
	requestedVersion uint64,
) {
	title := extractMarkdownTitle(resp.ContentMarkdown)
	canonical, display := formatObjectURIs(h.workspaceID, resp.EntityID, title, requestedVersion)
	WriteJSON(w, http.StatusOK, wikiReadURIResp{
		WikiReadResp: resp,
		WorkspaceID:  h.workspaceID,
		CanonicalURI: canonical,
		DisplayURI:   display,
	})
}

func (h *wikiHandlers) writeWikiPutWithURIs(
	w http.ResponseWriter,
	status int,
	resp WikiPutResp,
) {
	var entityID, title string
	switch {
	case resp.Document != nil:
		entityID = resp.Document.EntityID
		title = extractMarkdownTitle(resp.Document.ContentMarkdown)
	case resp.Proposal != nil:
		entityID = resp.Proposal.EntityID
		title = extractMarkdownTitle(resp.Proposal.ProposedMarkdown)
	}
	canonical, display := formatObjectURIs(h.workspaceID, entityID, title, 0)
	WriteJSON(w, status, wikiPutURIResp{
		WikiPutResp:  resp,
		WorkspaceID:  h.workspaceID,
		CanonicalURI: canonical,
		DisplayURI:   display,
	})
}

type uriCaptureWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newURICaptureWriter() *uriCaptureWriter {
	return &uriCaptureWriter{
		header: make(http.Header),
		status: http.StatusOK,
	}
}

func (w *uriCaptureWriter) Header() http.Header {
	return w.header
}

func (w *uriCaptureWriter) WriteHeader(code int) {
	w.status = code
}

func (w *uriCaptureWriter) Write(p []byte) (int, error) {
	return w.body.Write(p)
}

// wrapURIEnrichment injects read-only canonical_uri and display_uri fields into
// 2xx JSON responses for draft and manifest/diff-upgrade endpoints without
// altering error envelopes or non-JSON responses.
func wrapURIEnrichment(wsID domain.WorkspaceID, next http.HandlerFunc) http.HandlerFunc {
	if wsID == "" || next == nil {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		rec := newURICaptureWriter()
		next(rec, r)
		for k, vals := range rec.header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		raw := rec.body.Bytes()
		if rec.status >= http.StatusOK && rec.status < http.StatusMultipleChoices &&
			strings.Contains(rec.header.Get("Content-Type"), "application/json") {
			if enriched, ok := enrichJSONPayloadWithURIs(wsID, raw); ok {
				w.Header().Del("Content-Length")
				w.WriteHeader(rec.status)
				_, _ = w.Write(enriched)
				return
			}
		}
		w.WriteHeader(rec.status)
		_, _ = w.Write(raw)
	}
}

// wrapDiffUpgradeURIEnrichment injects manifest canonical_uri and display_uri
// onto replay.pinned and replay.target entries in 2xx diff-upgrade responses,
// leaving hidden/omitted target entries untouched.
func wrapDiffUpgradeURIEnrichment(wsID domain.WorkspaceID, wiki *wikiHandlers, next http.HandlerFunc) http.HandlerFunc {
	if wsID == "" || wiki == nil || next == nil {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		rec := newURICaptureWriter()
		next(rec, r)
		for k, vals := range rec.header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		raw := rec.body.Bytes()
		if rec.status >= http.StatusOK && rec.status < http.StatusMultipleChoices &&
			strings.Contains(rec.header.Get("Content-Type"), "application/json") {
			if enriched, ok := enrichDiffUpgradePayload(r.Context(), wsID, wiki, chi.URLParam(r, "entityID"), raw); ok {
				w.Header().Del("Content-Length")
				w.WriteHeader(rec.status)
				_, _ = w.Write(enriched)
				return
			}
		}
		w.WriteHeader(rec.status)
		_, _ = w.Write(raw)
	}
}

func enrichDiffUpgradePayload(
	ctx context.Context,
	wsID domain.WorkspaceID,
	wiki *wikiHandlers,
	instanceID string,
	raw []byte,
) ([]byte, bool) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil || root == nil {
		return nil, false
	}
	changed := enrichMapWithURIs(wsID, root)
	replayMap, ok := root["replay"].(map[string]any)
	if !ok || replayMap == nil || wiki.store == nil || wiki.client == nil {
		if !changed {
			return nil, false
		}
		out, err := json.Marshal(root)
		if err != nil {
			return nil, false
		}
		return append(out, '\n'), true
	}
	doc, err := wiki.store.GetWikiDocument(ctx, instanceID, 0)
	if err != nil {
		return nil, false
	}
	binding, ok := wikiDocProcessBinding(doc.ContentMarkdown)
	if !ok || strings.TrimSpace(binding.DefinitionID) == "" {
		return nil, false
	}
	for _, key := range []string{"pinned", "target"} {
		sub, ok := replayMap[key].(map[string]any)
		if !ok || sub == nil {
			continue
		}
		ver := extractDiffManifestVersion(sub)
		if ver == 0 {
			continue
		}
		resp, err := wiki.client.GetManifest(ctx, catalog.GetManifestReq{
			ProcessDefID: binding.DefinitionID,
			Version:      ver,
		})
		if err != nil || resp == nil || strings.TrimSpace(resp.Manifest.SemanticDigest) == "" {
			continue
		}
		canonical, display := formatManifestURIs(wsID, resp.Manifest.SemanticDigest)
		if setMissingURIPair(sub, canonical, display) {
			changed = true
		}
	}
	if !changed {
		return nil, false
	}
	out, err := json.Marshal(root)
	if err != nil {
		return nil, false
	}
	return append(out, '\n'), true
}

func extractDiffManifestVersion(m map[string]any) uint64 {
	raw, ok := m["process_def_version"].(float64)
	if !ok || raw <= 0 || raw != float64(uint64(raw)) {
		return 0
	}
	return uint64(raw)
}

func enrichJSONPayloadWithURIs(wsID domain.WorkspaceID, raw []byte) ([]byte, bool) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil || root == nil {
		return nil, false
	}
	if !enrichMapWithURIs(wsID, root) {
		return nil, false
	}
	out, err := json.Marshal(root)
	if err != nil {
		return nil, false
	}
	return append(out, '\n'), true
}

func isWebObjectDeepLinkPath(rawPath string) bool {
	if !strings.HasPrefix(rawPath, "/objects/") {
		return false
	}
	rest := strings.TrimPrefix(rawPath, "/objects/")
	if rest == "" || strings.Contains(rest, "/") {
		return false
	}
	decoded, err := decodeExportEntityIDParam(rest)
	if err != nil {
		return false
	}
	return domain.ValidateEntityID(decoded) == nil
}

func assignURIWorkspaceID(wsID domain.WorkspaceID, wiki *wikiHandlers, replay *processReplayHandler) {
	if wiki != nil {
		wiki.workspaceID = wsID
	}
	if replay != nil {
		replay.workspaceID = wsID
	}
}

func enrichMapWithURIs(wsID domain.WorkspaceID, m map[string]any) bool {
	changed := enrichDirectURIFields(wsID, m)
	if enrichNestedURIFields(wsID, m) {
		changed = true
	}
	return changed
}

func enrichDirectURIFields(wsID domain.WorkspaceID, m map[string]any) bool {
	changed := false
	if draftID, ok := m["draft_id"].(string); ok && strings.TrimSpace(draftID) != "" {
		canonical, display := formatDraftURIs(wsID, draftID)
		changed = setMissingURIPair(m, canonical, display) || changed
	}
	if digest, ok := m["semantic_digest"].(string); ok && strings.TrimSpace(digest) != "" {
		canonical, display := formatManifestURIs(wsID, digest)
		changed = setMissingURIPair(m, canonical, display) || changed
	}
	return changed
}

func setMissingURIPair(m map[string]any, canonical, display string) bool {
	if canonical == "" {
		return false
	}
	changed := false
	if _, exists := m["canonical_uri"]; !exists {
		m["canonical_uri"] = canonical
		changed = true
	}
	if _, exists := m["display_uri"]; !exists {
		m["display_uri"] = display
		changed = true
	}
	return changed
}

func enrichNestedURIFields(wsID domain.WorkspaceID, m map[string]any) bool {
	changed := false
	if drafts, ok := m["drafts"].([]any); ok {
		for _, item := range drafts {
			if sub, ok := item.(map[string]any); ok && enrichMapWithURIs(wsID, sub) {
				changed = true
			}
		}
	}
	for _, key := range []string{"manifest", "from_manifest", "to_manifest", "draft", "replay", "pinned", "target"} {
		if sub, ok := m[key].(map[string]any); ok && enrichMapWithURIs(wsID, sub) {
			changed = true
		}
	}
	return changed
}
