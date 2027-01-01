package cli

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"

	"github.com/lonegunmanb/erya/internal/auth"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const bearerSchemePrefix = "Bearer "

const (
	serverTokenFilename = auth.ServerTokenFilename
	serverTokenBytes    = auth.ServerTokenBytes
)

// BearerTokenAuthenticator validates a constant-time bearer token before
// resolving the dual-principal X-Erya headers.
type BearerTokenAuthenticator struct {
	expectedToken string
}

// NewBearerTokenAuthenticator builds an authenticator for the expected bearer token.
func NewBearerTokenAuthenticator(expectedToken string) *BearerTokenAuthenticator {
	return &BearerTokenAuthenticator{expectedToken: expectedToken}
}

// Authenticate implements server.PrincipalAuthenticator.
func (a *BearerTokenAuthenticator) Authenticate(r *http.Request) (protocol.CallerPrincipal, error) {
	if a == nil || a.expectedToken == "" {
		return protocol.CallerPrincipal{}, errors.New("server: bearer authenticator is not configured")
	}
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return protocol.CallerPrincipal{}, errors.New("server: missing or duplicate authorization header")
	}
	header := values[0]
	if !strings.HasPrefix(header, bearerSchemePrefix) {
		return protocol.CallerPrincipal{}, errors.New("server: unsupported authorization scheme")
	}
	gotToken := strings.TrimPrefix(header, bearerSchemePrefix)
	if subtle.ConstantTimeCompare([]byte(gotToken), []byte(a.expectedToken)) != 1 {
		return protocol.CallerPrincipal{}, errors.New("server: invalid bearer token")
	}
	principal := protocol.CallerPrincipal{
		Kind:           protocol.PrincipalKind(r.Header.Get(server.HeaderPrincipalKind)),
		IdentityID:     r.Header.Get(server.HeaderIdentityID),
		OnBehalfOfUser: r.Header.Get(server.HeaderOnBehalfOf),
		BatchID:        r.Header.Get(server.HeaderBatchID),
	}
	if err := principal.Validate(); err != nil {
		return protocol.CallerPrincipal{}, err
	}
	return principal, nil
}

// EnsurePersistedServerToken returns the persisted server bearer token from
// <stateDir>/server.token, creating it with 0600 permissions when absent or
// empty. The token is never logged or placed in the process environment.
func EnsurePersistedServerToken(stateDir string) (token string, created bool, tokenPath string, err error) {
	return auth.EnsurePersistedServerToken(stateDir)
}

func readPersistedServerToken(tokenPath string) (string, bool, error) {
	return auth.ReadServerTokenFile(tokenPath)
}
