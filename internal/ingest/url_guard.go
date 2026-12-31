package ingest

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"
)

// ErrForbiddenExternalURL identifies an external URL rejected by the guard.
var ErrForbiddenExternalURL = errors.New("forbidden external URL")

var errURLGuardPending = errors.New("URL guard pending implementation")

// HostResolver resolves both IP address families for an external hostname.
type HostResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// ValidateExternalURL validates an external URL and returns its approved addresses.
func ValidateExternalURL(_ context.Context, _ string, _ HostResolver) (*url.URL, []netip.Addr, error) {
	return nil, nil, errURLGuardPending
}

// NewSafeHTTPClient creates a client for fetching validated external URLs.
func NewSafeHTTPClient(timeout time.Duration, _ HostResolver) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, errURLGuardPending
			},
		},
	}
}
