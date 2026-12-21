package cli

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const bearerSchemePrefix = "Bearer "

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
