package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	sessionCookieName   = "erya_session"
	defaultSessionTTL   = 8 * time.Hour
	sessionCookiePath   = "/api/v1"
	sessionTokenEntropy = 32
)

type sessionEntry struct {
	principal protocol.CallerPrincipal
	expiresAt time.Time
}

type sessionManager struct {
	mu       sync.Mutex
	ttl      time.Duration
	sessions map[string]sessionEntry
}

func newSessionManager(ttl time.Duration) *sessionManager {
	if ttl <= 0 {
		ttl = defaultSessionTTL
	}
	return &sessionManager{ttl: ttl, sessions: make(map[string]sessionEntry)}
}

func (m *sessionManager) issue(principal protocol.CallerPrincipal) (string, time.Time, error) {
	buf := make([]byte, sessionTokenEntropy)
	if _, err := rand.Read(buf); err != nil {
		return "", time.Time{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(buf)
	now := time.Now().UTC()
	expiresAt := now.Add(m.ttl)
	m.mu.Lock()
	for existing, entry := range m.sessions {
		if !now.Before(entry.expiresAt) {
			delete(m.sessions, existing)
		}
	}
	m.sessions[token] = sessionEntry{principal: principal, expiresAt: expiresAt}
	m.mu.Unlock()
	return token, expiresAt, nil
}

func (m *sessionManager) lookup(token string) (protocol.CallerPrincipal, bool) {
	if token == "" {
		return protocol.CallerPrincipal{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.sessions[token]
	if !ok {
		return protocol.CallerPrincipal{}, false
	}
	if !time.Now().Before(entry.expiresAt) {
		delete(m.sessions, token)
		return protocol.CallerPrincipal{}, false
	}
	return entry.principal, true
}

func (m *sessionManager) revoke(token string) {
	if token == "" {
		return
	}
	m.mu.Lock()
	delete(m.sessions, token)
	m.mu.Unlock()
}

var (
	errUntrustedForwarding  = errors.New("server: untrusted forwarding headers")
	errPublicOriginMismatch = errors.New("server: public origin mismatch")
)

type publicOriginConfig struct {
	configured bool
	scheme     string
	host       string
	trusted    []netip.Prefix
}

func newPublicOriginConfig(publicOrigin string, trustedProxies []string) (publicOriginConfig, error) {
	var cfg publicOriginConfig
	if trimmed := strings.TrimSpace(publicOrigin); trimmed != "" {
		parsed, err := url.Parse(trimmed)
		if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
			(parsed.Path != "" && parsed.Path != "/") {
			return publicOriginConfig{}, errors.New("server: invalid public origin")
		}
		scheme := strings.ToLower(parsed.Scheme)
		if (scheme != "http" && scheme != "https") || !validHostHeader(parsed.Host) {
			return publicOriginConfig{}, errors.New("server: invalid public origin")
		}
		cfg.configured = true
		cfg.scheme = scheme
		cfg.host = parsed.Host
	}
	for _, raw := range trustedProxies {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if strings.EqualFold(entry, "loopback") {
			cfg.trusted = append(cfg.trusted,
				netip.MustParsePrefix("127.0.0.0/8"),
				netip.MustParsePrefix("::1/128"),
			)
			continue
		}
		if strings.Contains(entry, "/") {
			prefix, err := netip.ParsePrefix(entry)
			if err != nil {
				return publicOriginConfig{}, errors.New("server: invalid trusted proxy")
			}
			cfg.trusted = append(cfg.trusted, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(entry)
		if err != nil {
			return publicOriginConfig{}, errors.New("server: invalid trusted proxy")
		}
		prefix, err := addr.Prefix(addr.BitLen())
		if err != nil {
			return publicOriginConfig{}, errors.New("server: invalid trusted proxy")
		}
		cfg.trusted = append(cfg.trusted, prefix.Masked())
	}
	return cfg, nil
}

func (c publicOriginConfig) fromTrustedProxy(remoteAddr string) bool {
	if len(c.trusted) == 0 {
		return false
	}
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range c.trusted {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func validHostHeader(host string) bool {
	trimmed := strings.TrimSpace(host)
	if trimmed == "" || trimmed != host || strings.ContainsAny(trimmed, " \t\r\n/\\?#@") {
		return false
	}
	parsed, err := url.Parse("//" + trimmed)
	if err != nil || parsed.Host != trimmed || parsed.User != nil || parsed.Path != "" {
		return false
	}
	return parsed.Hostname() != ""
}

func hasForwardingHeaders(r *http.Request) bool {
	for _, name := range []string{"X-Forwarded-Proto", "X-Forwarded-Host", "Forwarded"} {
		if len(r.Header.Values(name)) > 0 {
			return true
		}
	}
	return false
}

func singleForwardedValue(values []string) (string, bool) {
	if len(values) == 0 {
		return "", true
	}
	if len(values) != 1 {
		return "", false
	}
	value := strings.TrimSpace(values[0])
	if value == "" {
		return "", false
	}
	return value, true
}

func parseForwardedElement(values []string) (string, string, bool) {
	if len(values) == 0 {
		return "", "", true
	}
	if len(values) != 1 {
		return "", "", false
	}
	first := strings.TrimSpace(strings.Split(values[0], ",")[0])
	if first == "" {
		return "", "", false
	}
	var proto, host string
	for _, param := range strings.Split(first, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(param), "=")
		if !ok {
			continue
		}
		value = strings.Trim(strings.TrimSpace(value), `"`)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "proto":
			proto = strings.ToLower(value)
		case "host":
			host = value
		}
	}
	return proto, host, true
}

//nolint:gocognit // origin resolution combines trusted-proxy, forwarding-header, TLS and canonical-origin validation
func (c publicOriginConfig) resolve(r *http.Request) (string, string, error) {
	if hasForwardingHeaders(r) {
		if !c.fromTrustedProxy(r.RemoteAddr) {
			return "", "", errUntrustedForwarding
		}
		proto, ok := singleForwardedValue(r.Header.Values("X-Forwarded-Proto"))
		if !ok {
			return "", "", errPublicOriginMismatch
		}
		host, ok := singleForwardedValue(r.Header.Values("X-Forwarded-Host"))
		if !ok {
			return "", "", errPublicOriginMismatch
		}
		if forwardedProto, forwardedHost, ok := parseForwardedElement(r.Header.Values("Forwarded")); !ok {
			return "", "", errPublicOriginMismatch
		} else {
			if proto == "" {
				proto = forwardedProto
			}
			if host == "" {
				host = forwardedHost
			}
		}
		proto = strings.ToLower(proto)
		if proto == "" {
			if r.TLS != nil || strings.EqualFold(r.URL.Scheme, "https") {
				proto = "https"
			} else {
				proto = "http"
			}
		}
		if proto != "http" && proto != "https" {
			return "", "", errPublicOriginMismatch
		}
		if host == "" {
			host = r.Host
		}
		if !validHostHeader(host) {
			return "", "", errPublicOriginMismatch
		}
		if c.configured && (proto != c.scheme || !strings.EqualFold(host, c.host)) {
			return "", "", errPublicOriginMismatch
		}
		if c.configured {
			return c.scheme, c.host, nil
		}
		return proto, host, nil
	}
	if c.configured {
		if !strings.EqualFold(r.Host, c.host) {
			return "", "", errPublicOriginMismatch
		}
		return c.scheme, c.host, nil
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.URL.Scheme, "https") {
		scheme = "https"
	}
	if !validHostHeader(r.Host) {
		return "", "", errPublicOriginMismatch
	}
	return scheme, r.Host, nil
}

func requestHasPrincipalHeaders(r *http.Request) bool {
	if len(r.Header.Values("Authorization")) > 0 {
		return true
	}
	for _, name := range []string{HeaderPrincipalKind, HeaderIdentityID, HeaderOnBehalfOf, HeaderBatchID} {
		if len(r.Header.Values(name)) > 0 {
			return true
		}
	}
	return false
}

func authenticateHeaderPrincipal(authenticator PrincipalAuthenticator, r *http.Request) (protocol.CallerPrincipal, error) {
	if authenticator == nil {
		authenticator = headerAuthenticator{}
	}
	principal, err := authenticator.Authenticate(r)
	if err == nil {
		err = principal.Validate()
	}
	return principal, err
}

func headerOnlyRequest(r *http.Request) *http.Request {
	clone := new(http.Request)
	*clone = *r
	clone.Header = r.Header.Clone()
	clone.Header.Del("Cookie")
	return clone
}

// PrincipalOrReadOnlySessionMiddleware accepts either explicit principal headers
// or a valid read-only browser session cookie. It is mounted only on the
// dedicated read-only route group (WebSocket and blob download).
//
//nolint:gocognit // middleware must keep standard-credential rejection, custom-auth probing and cookie fallback ordering explicit
func PrincipalOrReadOnlySessionMiddleware(
	authenticator PrincipalAuthenticator,
	sessions *sessionManager,
) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var principal protocol.CallerPrincipal
			var ok bool
			if requestHasPrincipalHeaders(r) {
				resolved, err := authenticateHeaderPrincipal(authenticator, r)
				if err != nil {
					WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication failed")
					return
				}
				principal, ok = resolved, true
			} else {
				if authenticator != nil {
					if resolved, err := authenticateConfigured(authenticator, headerOnlyRequest(r)); err == nil {
						principal, ok = resolved, true
					}
				}
				if !ok && sessions != nil {
					cookie, err := r.Cookie(sessionCookieName)
					if err == nil && cookie != nil {
						principal, ok = sessions.lookup(cookie.Value)
					}
				}
			}
			if !ok {
				WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication failed")
				return
			}
			ctx := context.WithValue(r.Context(), principalContextKey{}, principal)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func authenticateConfigured(authenticator PrincipalAuthenticator, r *http.Request) (protocol.CallerPrincipal, error) {
	principal, err := authenticator.Authenticate(r)
	if err == nil {
		err = principal.Validate()
	}
	return principal, err
}

type sessionHandlers struct {
	sessions      *sessionManager
	authenticator PrincipalAuthenticator
	origins       publicOriginConfig
}

func newSessionHandlers(
	sessions *sessionManager,
	authenticator PrincipalAuthenticator,
	origins publicOriginConfig,
) *sessionHandlers {
	return &sessionHandlers{sessions: sessions, authenticator: authenticator, origins: origins}
}

func (h *sessionHandlers) handleIssue(w http.ResponseWriter, r *http.Request) {
	if h.sessions == nil {
		writeInternalError(w)
		return
	}
	if h.authenticator == nil {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication failed")
		return
	}
	authValues := r.Header.Values("Authorization")
	if len(authValues) != 1 || strings.TrimSpace(authValues[0]) == "" {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication failed")
		return
	}
	if strings.TrimSpace(r.Header.Get(HeaderPrincipalKind)) == "" ||
		strings.TrimSpace(r.Header.Get(HeaderIdentityID)) == "" {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication failed")
		return
	}
	scheme, _, err := h.origins.resolve(r)
	if err != nil {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "session origin rejected")
		return
	}
	principal, authErr := authenticateConfigured(h.authenticator, r)
	if authErr != nil {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication failed")
		return
	}
	token, expiresAt, err := h.sessions.issue(principal)
	if err != nil {
		writeInternalError(w)
		return
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: HttpOnly and SameSite=Strict are always set; Secure follows the resolved request scheme.
		Name:     sessionCookieName,
		Value:    token,
		Path:     sessionCookiePath,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   scheme == "https",
		MaxAge:   int(h.sessions.ttl.Seconds()),
		Expires:  expiresAt,
	})
	WriteJSON(w, http.StatusOK, SessionResp{ExpiresAt: expiresAt})
}

func (h *sessionHandlers) handleDelete(w http.ResponseWriter, r *http.Request) {
	scheme, _, err := h.origins.resolve(r)
	if err != nil {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "session origin rejected")
		return
	}
	if _, ok := principalFromRequest(w, r); !ok {
		return
	}
	if cookie, err := r.Cookie(sessionCookieName); err == nil && cookie != nil && h.sessions != nil {
		h.sessions.revoke(cookie.Value)
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: HttpOnly and SameSite=Strict are always set; Secure follows the resolved request scheme.
		Name:     sessionCookieName,
		Value:    "",
		Path:     sessionCookiePath,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   scheme == "https",
		MaxAge:   -1,
		Expires:  time.Unix(1, 0).UTC(),
	})
	w.WriteHeader(http.StatusNoContent)
}
