// Package webui embeds and serves the compiled erya browser WebUI.
package webui

import (
	"bytes"
	"embed"
	"encoding/json"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

//go:embed all:dist
var embeddedDist embed.FS

const indexPath = "index.html"

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Handler returns an http.Handler serving the embedded single-page WebUI.
func Handler() http.Handler {
	sub, err := fs.Sub(embeddedDist, "dist")
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			setSecurityHeaders(w)
			writeJSON(w, http.StatusInternalServerError, apiError{
				Code:    "INTERNAL_ERROR",
				Message: "webui assets unavailable",
			})
		})
	}
	return newSPAHandler(sub)
}

// IsReservedPath reports whether rawPath belongs to the control-plane API,
// MCP endpoint, or health endpoint and must never fall back to the SPA shell.
func IsReservedPath(rawPath string) bool {
	if rawPath == "" {
		return false
	}
	candidates := []string{rawPath}
	if cleaned := path.Clean(rawPath); cleaned != rawPath {
		candidates = append(candidates, cleaned)
	}
	for _, candidate := range candidates {
		if candidate == "/api" || strings.HasPrefix(candidate, "/api/") ||
			candidate == "/mcp" || strings.HasPrefix(candidate, "/mcp/") ||
			candidate == "/healthz" || strings.HasPrefix(candidate, "/healthz/") {
			return true
		}
	}
	return false
}

type spaHandler struct {
	fsys fs.FS
}

func newSPAHandler(fsys fs.FS) http.Handler {
	return &spaHandler{fsys: fsys}
}

func (h *spaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w)
	decodedPath := r.URL.Path
	escapedPath := r.URL.RawPath
	if escapedPath == "" {
		escapedPath = r.URL.EscapedPath()
	}
	if IsReservedPath(decodedPath) {
		writeJSON(w, http.StatusNotFound, apiError{Code: "NOT_FOUND", Message: "not found"})
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeJSON(w, http.StatusMethodNotAllowed, apiError{Code: "METHOD_NOT_ALLOWED", Message: "method not allowed"})
		return
	}
	if hasUnsafePath(decodedPath) {
		writeJSON(w, http.StatusNotFound, apiError{Code: "NOT_FOUND", Message: "not found"})
		return
	}
	rel := strings.TrimPrefix(decodedPath, "/")
	if rel == "" {
		h.serveFile(w, r, indexPath)
		return
	}
	if fs.ValidPath(rel) {
		info, err := fs.Stat(h.fsys, rel)
		if err == nil {
			if info.IsDir() {
				writeJSON(w, http.StatusNotFound, apiError{Code: "NOT_FOUND", Message: "not found"})
				return
			}
			h.serveFile(w, r, rel)
			return
		}
	}
	if isWorkspaceRoute(escapedPath) {
		h.serveFile(w, r, indexPath)
		return
	}
	if looksLikeAsset(rel) || strings.HasSuffix(decodedPath, "/") || !fs.ValidPath(rel) {
		writeJSON(w, http.StatusNotFound, apiError{Code: "NOT_FOUND", Message: "not found"})
		return
	}
	h.serveFile(w, r, indexPath)
}

func isWorkspaceRoute(escapedPath string) bool {
	if escapedPath == "/" {
		return true
	}
	if escapedPath == "" || escapedPath[0] != '/' || strings.Contains(escapedPath, "//") {
		return false
	}
	trimmed := strings.TrimSuffix(escapedPath, "/")
	if trimmed == "" {
		return false
	}
	segments := strings.Split(strings.TrimPrefix(trimmed, "/"), "/")
	first, err := url.PathUnescape(segments[0])
	if err != nil {
		return false
	}
	switch strings.ToLower(first) {
	case "wiki":
		if len(segments) == 1 {
			return true
		}
		if len(segments) != 2 {
			return false
		}
		id, unescapeErr := url.PathUnescape(segments[1])
		if unescapeErr != nil || id == "" || id == "." || id == ".." {
			return false
		}
		return !strings.ContainsAny(id, "\\\x00")
	case "inbox", "graph", "spaces":
		return len(segments) == 1
	default:
		return false
	}
}

func hasUnsafePath(decodedPath string) bool {
	if decodedPath == "" || !strings.HasPrefix(decodedPath, "/") ||
		strings.Contains(decodedPath, "//") || strings.ContainsAny(decodedPath, "\\\x00") {
		return true
	}
	for _, segment := range strings.Split(decodedPath, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

func looksLikeAsset(rel string) bool {
	if strings.HasPrefix(rel, "assets/") {
		return true
	}
	switch strings.ToLower(path.Ext(rel)) {
	case ".js", ".mjs", ".css", ".map", ".json", ".svg", ".png", ".jpg", ".jpeg", ".gif", ".webp",
		".ico", ".woff", ".woff2", ".ttf", ".wasm", ".txt", ".html":
		return true
	default:
		return false
	}
}

func (h *spaHandler) serveFile(w http.ResponseWriter, r *http.Request, name string) {
	data, err := fs.ReadFile(h.fsys, name)
	if err != nil {
		writeJSON(w, http.StatusNotFound, apiError{Code: "NOT_FOUND", Message: "not found"})
		return
	}
	w.Header().Set("Content-Type", contentTypeFor(name))
	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

func contentTypeFor(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	}
	if mediaType := mime.TypeByExtension(path.Ext(name)); mediaType != "" {
		return mediaType
	}
	return "application/octet-stream"
}

func setSecurityHeaders(w http.ResponseWriter) {
	header := w.Header()
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Referrer-Policy", "no-referrer")
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
