package ingest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// ErrForbiddenExternalURL identifies an external URL rejected by the guard.
var ErrForbiddenExternalURL = errors.New("forbidden external URL")

const maxRedirectHops = 5

var defaultExternalResolver = NewStrictHostResolver(nil)

// forbiddenExternalPrefixes lists non-public and special-purpose ranges that
// external fetches must never reach. Standard loopback, private, link-local,
// multicast, and unspecified classifications are checked separately.
var forbiddenExternalPrefixes = [...]netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("100:0:0:1::/64"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("2001:10::/28"),
	netip.MustParsePrefix("2001:20::/28"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("5f00::/16"),
	netip.MustParsePrefix("fec0::/10"),
}

var (
	ipv6GlobalUnicastPrefix           = netip.MustParsePrefix("2000::/3")
	ipv6IETFProtocolAssignmentsPrefix = netip.MustParsePrefix("2001::/23")
	ipv6IETFGlobalExceptionPrefixes   = [...]netip.Prefix{
		netip.MustParsePrefix("2001:1::1/128"),
		netip.MustParsePrefix("2001:1::2/128"),
		netip.MustParsePrefix("2001:1::3/128"),
		netip.MustParsePrefix("2001:3::/32"),
		netip.MustParsePrefix("2001:4:112::/48"),
		netip.MustParsePrefix("2001:30::/28"),
	}
)

// HostResolver resolves both IP address families for an external hostname.
// Implementations must return every resolved A and AAAA address and must
// report an error rather than a partial result when either lookup fails.
// A nil resolver selects a shared strict pure-Go resolver that aborts on
// temporary A/AAAA lookup errors such as SERVFAIL or timeout.
type HostResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// NewStrictHostResolver returns a HostResolver backed by Go's built-in DNS
// client with StrictErrors enabled so a temporary A or AAAA failure cannot
// approve a partial answer. When dial is non-nil, it overrides the DNS
// transport dialer, which lets tests use a local DNS fixture.
func NewStrictHostResolver(dial func(ctx context.Context, network, address string) (net.Conn, error)) HostResolver {
	return &net.Resolver{
		PreferGo:     true,
		StrictErrors: true,
		Dial:         dial,
	}
}

// ValidateExternalURL validates an external URL and returns its approved addresses.
func ValidateExternalURL(ctx context.Context, rawURL string, resolver HostResolver) (*url.URL, []netip.Addr, error) {
	parsed, err := parseExternalURL(rawURL)
	if err != nil {
		return nil, nil, err
	}
	approved, err := resolveExternalHost(ctx, parsed.Hostname(), resolver)
	if err != nil {
		return nil, nil, err
	}
	return parsed, approved, nil
}

func parseExternalURL(rawURL string) (*url.URL, error) {
	if rawURL == "" {
		return nil, fmt.Errorf("%w: empty URL", ErrForbiddenExternalURL)
	}
	for _, r := range rawURL {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return nil, fmt.Errorf("%w: URL contains whitespace or control character", ErrForbiddenExternalURL)
		}
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid URL: %w", ErrForbiddenExternalURL, err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: unsupported scheme %q", ErrForbiddenExternalURL, parsed.Scheme)
	}
	if parsed.Opaque != "" {
		return nil, fmt.Errorf("%w: opaque URL is not allowed", ErrForbiddenExternalURL)
	}
	if parsed.User != nil {
		return nil, fmt.Errorf("%w: userinfo is not allowed", ErrForbiddenExternalURL)
	}
	if err := validateHostPort(parsed.Host); err != nil {
		return nil, err
	}
	return parsed, nil
}

func validateHostPort(hostPort string) error {
	if hostPort == "" {
		return fmt.Errorf("%w: empty host", ErrForbiddenExternalURL)
	}
	host, port, hasPort, err := splitHostPort(hostPort)
	if err != nil {
		return err
	}
	if host == "" {
		return fmt.Errorf("%w: empty hostname", ErrForbiddenExternalURL)
	}
	if !hasPort {
		return nil
	}
	portNumber, parseErr := strconv.ParseUint(port, 10, 16)
	if parseErr != nil || portNumber == 0 {
		return fmt.Errorf("%w: invalid port %q", ErrForbiddenExternalURL, port)
	}
	return nil
}

func splitHostPort(hostPort string) (host, port string, hasPort bool, err error) {
	if strings.HasPrefix(hostPort, "[") {
		end := strings.Index(hostPort, "]")
		if end < 0 {
			return "", "", false, fmt.Errorf("%w: malformed IPv6 host", ErrForbiddenExternalURL)
		}
		host = hostPort[1:end]
		rest := hostPort[end+1:]
		if rest != "" {
			if !strings.HasPrefix(rest, ":") {
				return "", "", false, fmt.Errorf("%w: malformed host suffix", ErrForbiddenExternalURL)
			}
			port = rest[1:]
			hasPort = true
		}
		addr, parseErr := netip.ParseAddr(host)
		if parseErr != nil || !addr.Is6() {
			return "", "", false, fmt.Errorf("%w: bracketed host must be an IPv6 literal", ErrForbiddenExternalURL)
		}
		return host, port, hasPort, nil
	}
	idx := strings.LastIndex(hostPort, ":")
	if idx < 0 {
		return hostPort, "", false, nil
	}
	if strings.Index(hostPort, ":") != idx {
		return "", "", false, fmt.Errorf("%w: malformed host", ErrForbiddenExternalURL)
	}
	return hostPort[:idx], hostPort[idx+1:], true, nil
}

func resolveExternalHost(ctx context.Context, host string, resolver HostResolver) ([]netip.Addr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		normalized, validateErr := validateExternalIP(addr)
		if validateErr != nil {
			return nil, validateErr
		}
		return []netip.Addr{normalized}, nil
	}
	if resolver == nil {
		resolver = defaultExternalResolver
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rawIPs, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve %q: %w", ErrForbiddenExternalURL, host, err)
	}
	if len(rawIPs) == 0 {
		return nil, fmt.Errorf("%w: no addresses resolved for %q", ErrForbiddenExternalURL, host)
	}
	approved := make([]netip.Addr, 0, len(rawIPs))
	for _, addr := range rawIPs {
		normalized, validateErr := validateExternalIP(addr)
		if validateErr != nil {
			return nil, validateErr
		}
		approved = append(approved, normalized)
	}
	return approved, nil
}

func validateExternalIP(addr netip.Addr) (netip.Addr, error) {
	if !addr.IsValid() {
		return netip.Addr{}, fmt.Errorf("%w: invalid IP address", ErrForbiddenExternalURL)
	}
	if addr.Zone() != "" {
		return netip.Addr{}, fmt.Errorf("%w: IP zone is not allowed", ErrForbiddenExternalURL)
	}
	addr = addr.Unmap()
	if isNonPublicIP(addr) {
		return netip.Addr{}, fmt.Errorf("%w: non-public address %s", ErrForbiddenExternalURL, addr)
	}
	return addr, nil
}

func isNonPublicIP(addr netip.Addr) bool {
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}
	if addr.Is6() {
		// Global unicast is 2000::/3; every other native IPv6 allocation is
		// non-public or unallocated after IPv4-mapped addresses are unmapped.
		if !ipv6GlobalUnicastPrefix.Contains(addr) {
			return true
		}
	}
	for _, prefix := range forbiddenExternalPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	if addr.Is6() && ipv6IETFProtocolAssignmentsPrefix.Contains(addr) {
		for _, prefix := range ipv6IETFGlobalExceptionPrefixes {
			if prefix.Contains(addr) {
				return false
			}
		}
		return true
	}
	return false
}

func newPinnedDialContext(timeout time.Duration, resolver HostResolver) func(context.Context, string, string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: timeout}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid dial address %q: %w", ErrForbiddenExternalURL, address, err)
		}
		target := (&url.URL{Scheme: "http", Host: net.JoinHostPort(host, port)}).String()
		_, approved, err := ValidateExternalURL(ctx, target, resolver)
		if err != nil {
			return nil, err
		}
		if len(approved) == 0 {
			return nil, fmt.Errorf("%w: no approved address for %q", ErrForbiddenExternalURL, host)
		}
		pinned := net.JoinHostPort(approved[0].String(), port)
		return dialer.DialContext(ctx, network, pinned)
	}
}

func newRedirectGuard(resolver HostResolver) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirectHops {
			return fmt.Errorf("%w: redirect limit of %d exceeded", ErrForbiddenExternalURL, maxRedirectHops)
		}
		if req.URL == nil {
			return fmt.Errorf("%w: redirect without URL", ErrForbiddenExternalURL)
		}
		_, _, err := ValidateExternalURL(req.Context(), req.URL.String(), resolver)
		return err
	}
}

// NewSafeHTTPClient creates a client for fetching validated external URLs.
func NewSafeHTTPClient(timeout time.Duration, resolver HostResolver) *http.Client {
	if resolver == nil {
		resolver = defaultExternalResolver
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:           nil,
			DialContext:     newPinnedDialContext(timeout, resolver),
			MaxIdleConns:    100,
			IdleConnTimeout: 90 * time.Second,
		},
		CheckRedirect: newRedirectGuard(resolver),
	}
}
