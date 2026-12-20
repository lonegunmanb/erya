package server

import (
	"context"
	"net/http"

	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	HeaderPrincipalKind = "X-Erya-Principal-Kind"
	HeaderIdentityID    = "X-Erya-Identity-ID"
	HeaderOnBehalfOf    = "X-Erya-On-Behalf-Of"
	HeaderBatchID       = "X-Erya-Batch-ID"
)

// PrincipalAuthenticator resolves the caller principal for an HTTP request.
type PrincipalAuthenticator interface {
	Authenticate(r *http.Request) (protocol.CallerPrincipal, error)
}

type principalContextKey struct{}

// PrincipalMiddleware authenticates requests and injects the validated caller
// principal into the request context. A nil authenticator uses X-Erya headers.
func PrincipalMiddleware(authenticator PrincipalAuthenticator) func(http.Handler) http.Handler {
	if authenticator == nil {
		authenticator = headerAuthenticator{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal, err := authenticator.Authenticate(r)
			if err == nil {
				err = principal.Validate()
			}
			if err != nil {
				WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication failed")
				return
			}
			ctx := context.WithValue(r.Context(), principalContextKey{}, principal)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// PrincipalFromContext returns the authenticated caller principal, if present.
func PrincipalFromContext(ctx context.Context) (protocol.CallerPrincipal, bool) {
	principal, ok := ctx.Value(principalContextKey{}).(protocol.CallerPrincipal)
	return principal, ok
}

type headerAuthenticator struct{}

func (headerAuthenticator) Authenticate(r *http.Request) (protocol.CallerPrincipal, error) {
	principal := protocol.CallerPrincipal{
		Kind:           protocol.PrincipalKind(r.Header.Get(HeaderPrincipalKind)),
		IdentityID:     r.Header.Get(HeaderIdentityID),
		OnBehalfOfUser: r.Header.Get(HeaderOnBehalfOf),
		BatchID:        r.Header.Get(HeaderBatchID),
	}
	if err := principal.Validate(); err != nil {
		return protocol.CallerPrincipal{}, err
	}
	return principal, nil
}
