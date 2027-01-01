package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	HeaderPrincipalKind   = "X-Erya-Principal-Kind"
	HeaderIdentityID      = "X-Erya-Identity-ID"
	HeaderOnBehalfOf      = "X-Erya-On-Behalf-Of"
	HeaderBatchID         = "X-Erya-Batch-ID"
	HeaderDelegationToken = "X-Erya-Delegation-Token" //nolint:gosec // G101: HTTP header name, not a hardcoded secret.
)

const (
	ErrCodeDelegationInvalid           = "DELEGATION_INVALID"
	ErrCodeDelegationRevoked           = "DELEGATION_REVOKED"
	ErrCodeDelegationExpired           = "DELEGATION_EXPIRED"
	ErrCodeDelegationPrincipalMismatch = "DELEGATION_PRINCIPAL_MISMATCH"
	ErrCodeDelegationRequired          = "DELEGATION_REQUIRED"
	ErrCodeDelegationScopeDenied       = "DELEGATION_SCOPE_DENIED"
	ErrCodeDelegationUserOnly          = "DELEGATION_USER_ONLY"
	ErrCodeAgentCeilingDenied          = "AGENT_CEILING_DENIED"
)

// PrincipalAuthenticator resolves the caller principal for an HTTP request.
type PrincipalAuthenticator interface {
	Authenticate(r *http.Request) (protocol.CallerPrincipal, error)
}

// AuthContext carries the server-verified authentication and optional personal
// delegation context for a request. Domain-layer CallerPrincipal is unchanged.
// For draft access, raw X-Erya-On-Behalf-Of headers are never trusted.
type AuthContext struct {
	ActualPrincipal        protocol.CallerPrincipal
	OwnerUserID            string
	DelegationID           string
	Delegation             *collab.DelegationCredential
	DelegationTokenPresent bool
	Now                    time.Time
}

// EffectiveActorPrincipal returns the server-verified principal for catalog
// permission checks. For delegated agents, OnBehalfOfUser is pinned to the
// cryptographically verified Delegation.OwnerUserID.
func (a AuthContext) EffectiveActorPrincipal() protocol.CallerPrincipal {
	if a.ActualPrincipal.Kind == protocol.PrincipalAgent && a.Delegation != nil {
		return protocol.CallerPrincipal{
			Kind:           protocol.PrincipalAgent,
			IdentityID:     a.ActualPrincipal.IdentityID,
			OnBehalfOfUser: a.Delegation.OwnerUserID,
			BatchID:        a.ActualPrincipal.BatchID,
		}
	}
	return a.ActualPrincipal
}

type principalContextKey struct{}
type authContextKey struct{}

type authRejectionError struct {
	Status  int
	Code    string
	Message string
}

func (e *authRejectionError) Error() string {
	if e == nil {
		return "authentication failed"
	}
	return e.Message
}

// WithAuthContext returns a copy of ctx carrying authCtx.
func WithAuthContext(ctx context.Context, authCtx AuthContext) context.Context {
	return context.WithValue(ctx, authContextKey{}, authCtx)
}

// AuthContextFromContext returns the server-verified AuthContext, if present.
func AuthContextFromContext(ctx context.Context) (AuthContext, bool) {
	authCtx, ok := ctx.Value(authContextKey{}).(AuthContext)
	return authCtx, ok
}

func baselineAuthContext(principal protocol.CallerPrincipal, now time.Time) AuthContext {
	ownerUserID := ""
	if principal.Kind == protocol.PrincipalUser {
		ownerUserID = principal.IdentityID
	}
	return AuthContext{
		ActualPrincipal: principal,
		OwnerUserID:     ownerUserID,
		Now:             now,
	}
}

// PrincipalMiddleware authenticates requests and injects the validated caller
// principal and baseline AuthContext into the request context. A nil
// authenticator uses X-Erya headers.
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
				writeAuthRejection(w, err)
				return
			}
			ctx := context.WithValue(r.Context(), principalContextKey{}, principal)
			ctx = WithAuthContext(ctx, baselineAuthContext(principal, time.Now().UTC()))
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func writeAuthRejection(w http.ResponseWriter, err error) {
	var rejection *authRejectionError
	if errors.As(err, &rejection) && rejection != nil {
		status := rejection.Status
		if status == 0 {
			status = http.StatusUnauthorized
		}
		code := rejection.Code
		if code == "" {
			code = "UNAUTHORIZED"
		}
		message := rejection.Message
		if message == "" {
			message = "authentication failed"
		}
		WriteError(w, status, code, message)
		return
	}
	WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication failed")
}

// DelegationMiddleware resolves optional personal-bound delegation credentials
// from X-Erya-Delegation-Token and populates the server-verified AuthContext.
// Unbonded agents without a delegation token pass through with OwnerUserID=="",
// so non-draft routes keep existing behavior while draft routes fail closed.
func DelegationMiddleware(store collab.DelegationStore, nowFn func() time.Time) func(http.Handler) http.Handler {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal, ok := PrincipalFromContext(r.Context())
			if !ok {
				WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication failed")
				return
			}
			now := nowFn().UTC()
			token := strings.TrimSpace(r.Header.Get(HeaderDelegationToken))
			if token == "" {
				ctx := WithAuthContext(r.Context(), baselineAuthContext(principal, now))
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			authCtx, status, code, msg := verifyDelegationHeader(r.Context(), store, principal, token, now)
			if status != 0 {
				WriteError(w, status, code, msg)
				return
			}
			ctx := WithAuthContext(r.Context(), authCtx)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func verifyDelegationHeader(
	ctx context.Context,
	store collab.DelegationStore,
	principal protocol.CallerPrincipal,
	token string,
	now time.Time,
) (AuthContext, int, string, string) {
	if store == nil {
		return AuthContext{}, http.StatusUnauthorized, ErrCodeDelegationInvalid, "delegation store unavailable"
	}
	cred, err := store.VerifyDelegationToken(ctx, token, now)
	if err != nil {
		switch {
		case errors.Is(err, collab.ErrDelegationRevoked):
			return AuthContext{}, http.StatusUnauthorized, ErrCodeDelegationRevoked, "delegation credential revoked"
		case errors.Is(err, collab.ErrDelegationExpired):
			return AuthContext{}, http.StatusUnauthorized, ErrCodeDelegationExpired, "delegation credential expired"
		default:
			return AuthContext{}, http.StatusUnauthorized, ErrCodeDelegationInvalid, "invalid delegation credential"
		}
	}
	if principal.Kind != protocol.PrincipalAgent || cred.AgentID != principal.IdentityID {
		return AuthContext{}, http.StatusForbidden, ErrCodeDelegationPrincipalMismatch, "delegation credential does not match caller principal"
	}
	if principal.OnBehalfOfUser != "" && principal.OnBehalfOfUser != cred.OwnerUserID {
		return AuthContext{}, http.StatusForbidden, ErrCodeDelegationPrincipalMismatch, "delegation owner mismatch"
	}
	credCopy := cred
	return AuthContext{
		ActualPrincipal:        principal,
		OwnerUserID:            cred.OwnerUserID,
		DelegationID:           cred.DelegationID,
		Delegation:             &credCopy,
		DelegationTokenPresent: true,
		Now:                    now,
	}, 0, "", ""
}

func verifyDelegationOnlyToken(
	ctx context.Context,
	store collab.DelegationStore,
	token string,
	now time.Time,
) (AuthContext, int, string, string) {
	if store == nil {
		return AuthContext{}, http.StatusUnauthorized, ErrCodeDelegationInvalid, "delegation store unavailable"
	}
	cred, err := store.VerifyDelegationToken(ctx, token, now)
	if err != nil {
		return AuthContext{}, http.StatusUnauthorized, delegationErrCode(err), delegationErrMessage(err)
	}
	principal := protocol.CallerPrincipal{
		Kind:           protocol.PrincipalAgent,
		IdentityID:     cred.AgentID,
		OnBehalfOfUser: cred.OwnerUserID,
	}
	if err := principal.Validate(); err != nil {
		return AuthContext{}, http.StatusUnauthorized, ErrCodeDelegationInvalid, "invalid delegation principal"
	}
	credCopy := cred
	return AuthContext{
		ActualPrincipal:        principal,
		OwnerUserID:            cred.OwnerUserID,
		DelegationID:           cred.DelegationID,
		Delegation:             &credCopy,
		DelegationTokenPresent: true,
		Now:                    now,
	}, 0, "", ""
}

func delegationErrCode(err error) string {
	switch {
	case errors.Is(err, collab.ErrDelegationRevoked):
		return ErrCodeDelegationRevoked
	case errors.Is(err, collab.ErrDelegationExpired):
		return ErrCodeDelegationExpired
	default:
		return ErrCodeDelegationInvalid
	}
}

func delegationErrMessage(err error) string {
	switch {
	case errors.Is(err, collab.ErrDelegationRevoked):
		return "delegation credential revoked"
	case errors.Is(err, collab.ErrDelegationExpired):
		return "delegation credential expired"
	default:
		return "invalid delegation credential"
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
