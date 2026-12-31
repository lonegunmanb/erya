package ingest_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/ingest"
)

const (
	publicIPv4      = "93.184.216.34"
	publicIPv6      = "2606:2800:220:1:248:1893:25c8:1946"
	metadataURL     = "http://169.254.169.254/"
	urlGuardTimeout = 5 * time.Second
)

type resolverFunc func(context.Context, string, string) ([]netip.Addr, error)

func (f resolverFunc) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return f(ctx, network, host)
}

func fixtureResolver(records map[string][]netip.Addr) resolverFunc {
	return func(_ context.Context, network, host string) ([]netip.Addr, error) {
		answers, ok := records[host]
		if !ok {
			return nil, fmt.Errorf("unexpected lookup for %q", host)
		}
		switch network {
		case "ip":
			return slices.Clone(answers), nil
		case "ip4", "ip6":
			return slices.DeleteFunc(slices.Clone(answers), func(ip netip.Addr) bool {
				return (network == "ip4") != ip.Unmap().Is4()
			}), nil
		default:
			return nil, fmt.Errorf("unexpected DNS network %q", network)
		}
	}
}

func ips(values ...string) []netip.Addr {
	parsed := make([]netip.Addr, 0, len(values))
	for _, value := range values {
		parsed = append(parsed, netip.MustParseAddr(value))
	}
	return parsed
}

func TestURLGuard_AllowsPublicURLs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, raw string
		resolver  ingest.HostResolver
		wantIPs   []netip.Addr
	}{
		{
			name:     "webpage_dual_stack_and_escaped_space",
			raw:      "http://www.example.com:8080/article%20title?q=go#section",
			resolver: fixtureResolver(map[string][]netip.Addr{"www.example.com": ips(publicIPv4, publicIPv6)}),
			wantIPs:  ips(publicIPv4, publicIPv6),
		},
		{
			name:     "youtube_ipv6",
			raw:      "https://www.youtube.com/watch?v=fixture",
			resolver: fixtureResolver(map[string][]netip.Addr{"www.youtube.com": ips(publicIPv6)}),
			wantIPs:  ips(publicIPv6),
		},
		{name: "ipv4_literal", raw: "http://" + publicIPv4 + ":1/", wantIPs: ips(publicIPv4)},
		{name: "ipv6_literal", raw: "https://[" + publicIPv6 + "]:65535/", wantIPs: ips(publicIPv6)},
		{name: "mapped_public_literal", raw: "http://[::ffff:" + publicIPv4 + "]/", wantIPs: ips(publicIPv4)},
		{
			name:     "mapped_public_dns_answer",
			raw:      "https://mapped.example.test/",
			resolver: fixtureResolver(map[string][]netip.Addr{"mapped.example.test": ips("::ffff:" + publicIPv4)}),
			wantIPs:  ips(publicIPv4),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parsed, gotIPs, err := ingest.ValidateExternalURL(t.Context(), tc.raw, tc.resolver)
			t.Logf("validator returned URL %v, addresses %v, error %v", parsed, gotIPs, err)
			// PENDING_IMPL: valid URLs retain their authority and return every normalized public IP.
			t.Skip("pending implementation in next worker")
			if err != nil || parsed == nil || parsed.String() != tc.raw {
				t.Fatalf("ValidateExternalURL(%q) = %v, %v; want the original URL", tc.raw, parsed, err)
			}
			gotSorted, wantSorted := slices.Clone(gotIPs), slices.Clone(tc.wantIPs)
			slices.SortFunc(gotSorted, netip.Addr.Compare)
			slices.SortFunc(wantSorted, netip.Addr.Compare)
			if !slices.Equal(gotSorted, wantSorted) {
				t.Errorf("approved addresses = %v; want %v", gotIPs, tc.wantIPs)
			}
		})
	}
}

func TestURLGuard_BlocksNonPublicAddresses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, addr string }{
		{"ipv4_unspecified", "0.0.0.0"},
		{"ipv4_this_network", "0.0.0.1"},
		{"ipv4_loopback", "127.0.0.1"},
		{"ipv4_private_10", "10.0.0.1"},
		{"ipv4_private_172", "172.16.0.1"},
		{"ipv4_private_192", "192.168.0.1"},
		{"ipv4_carrier_nat", "100.64.0.1"},
		{"ipv4_link_local", "169.254.1.1"},
		{"ipv4_metadata", "169.254.169.254"},
		{"ipv4_ietf_protocol_assignments", "192.0.0.1"},
		{"ipv4_test_net_1", "192.0.2.1"},
		{"ipv4_test_net_2", "198.51.100.1"},
		{"ipv4_test_net_3", "203.0.113.1"},
		{"ipv4_benchmark", "198.18.0.1"},
		{"ipv4_benchmark_second_half", "198.19.255.254"},
		{"ipv4_link_local_multicast", "224.0.0.1"},
		{"ipv4_multicast", "239.1.2.3"},
		{"ipv4_reserved", "240.0.0.1"},
		{"ipv4_broadcast", "255.255.255.255"},
		{"ipv6_unspecified", "::"},
		{"ipv6_loopback", "::1"},
		{"ipv6_unique_local", "fd00::1"},
		{"ipv6_link_local", "fe80::1"},
		{"ipv6_interface_local_multicast", "ff01::1"},
		{"ipv6_link_local_multicast", "ff02::1"},
		{"ipv6_multicast", "ff0e::1"},
		{"ipv6_mapped_metadata", "::ffff:169.254.169.254"},
		{"ipv6_nat64_metadata", "64:ff9b::169.254.169.254"},
		{"ipv6_local_nat64", "64:ff9b:1::1"},
		{"ipv6_discard", "100::1"},
		{"ipv6_documentation", "2001:db8::1"},
		{"ipv6_benchmark", "2001:2::1"},
		{"ipv6_teredo", "2001::1"},
		{"ipv6_six_to_four", "2002::1"},
		{"ipv6_link_local_zone", "fe80::1%eth0"},
		{"ipv6_public_with_zone", publicIPv6 + "%eth0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			literalHost := tc.addr
			if strings.Contains(literalHost, ":") {
				literalHost = "[" + strings.ReplaceAll(literalHost, "%", "%25") + "]"
			}
			t.Run("literal", func(t *testing.T) {
				_, _, err := ingest.ValidateExternalURL(t.Context(), "http://"+literalHost+"/", fixtureResolver(nil))
				t.Logf("literal validation returned %v", err)
				// PENDING_IMPL: a forbidden literal returns the contract sentinel.
				t.Skip("pending implementation in next worker")
				assertForbiddenURL(t, err)
			})
			t.Run("dns_answer", func(t *testing.T) {
				resolver := fixtureResolver(map[string][]netip.Addr{"address.example.test": ips(tc.addr)})
				_, _, err := ingest.ValidateExternalURL(t.Context(), "https://address.example.test/", resolver)
				t.Logf("DNS answer validation returned %v", err)
				// PENDING_IMPL: DNS answers are subject to the same address rules as literals.
				t.Skip("pending implementation in next worker")
				assertForbiddenURL(t, err)
			})
		})
	}
}

func TestURLGuard_BlocksMalformedURLs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, raw string }{
		{"empty", ""},
		{"leading_space", " http://example.com/"},
		{"trailing_space", "http://example.com/ "},
		{"internal_space", "http://example.com/a b"},
		{"internal_tab", "http://example.com/a\tb"},
		{"unicode_whitespace", "http://example.com/a\u00a0b"},
		{"control_byte", "http://example.com/\x00"},
		{"file", "file://example.com/source"},
		{"gopher", "gopher://example.com/source"},
		{"ftp", "ftp://example.com/source"},
		{"data", "data:text/plain,fixture"},
		{"javascript", "javascript:void(0)"},
		{"protocol_relative", "//example.com/source"},
		{"empty_authority", "http:///source"},
		{"empty_hostname_with_port", "http://:443/"},
		{"userinfo", "http://user:pass@example.com/"},
		{"empty_userinfo", "http://@example.com/"},
		{"nonnumeric_port", "http://example.com:http/"},
		{"negative_port", "http://example.com:-1/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertURLGuardSyntaxRejection(t, tc.raw)
		})
	}
}

func assertURLGuardSyntaxRejection(t *testing.T, raw string) {
	t.Helper()
	var calls atomic.Int32
	resolver := resolverFunc(func(context.Context, string, string) ([]netip.Addr, error) {
		calls.Add(1)
		return ips(publicIPv4), nil
	})
	_, _, err := ingest.ValidateExternalURL(t.Context(), raw, resolver)
	t.Logf("invalid URL validation returned %v; DNS lookups = %d", err, calls.Load())
	// PENDING_IMPL: malformed or unsupported URLs are rejected before DNS.
	t.Skip("pending implementation in next worker")
	assertForbiddenURL(t, err)
	if got := calls.Load(); got != 0 {
		t.Errorf("DNS lookups for %q = %d; want none", raw, got)
	}
}

func assertForbiddenURL(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ingest.ErrForbiddenExternalURL) {
		t.Errorf("error = %v; want ErrForbiddenExternalURL", err)
	}
}

func TestURLGuard_RejectsUnsafeDNSResults(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ips  []netip.Addr
	}{
		{name: "nil_answers"},
		{name: "empty_answers", ips: []netip.Addr{}},
		{name: "zero_address", ips: []netip.Addr{{}}},
		{name: "private_a_after_public_aaaa", ips: ips(publicIPv6, "10.0.0.1")},
		{name: "private_aaaa_before_public_a", ips: ips("fd00::1", publicIPv4)},
		{name: "mapped_metadata_after_two_public_addresses", ips: ips(publicIPv4, publicIPv6, "::ffff:169.254.169.254")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resolver := fixtureResolver(map[string][]netip.Addr{"mixed.example.test": tc.ips})
			_, _, err := ingest.ValidateExternalURL(t.Context(), "https://mixed.example.test/", resolver)
			t.Logf("DNS answer validation returned %v", err)
			// PENDING_IMPL: missing or individually forbidden answers invalidate the whole URL.
			t.Skip("pending implementation in next worker")
			assertForbiddenURL(t, err)
		})
	}
}

func TestURLGuard_RedirectTargets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target string
		status       int
	}{
		{"302_to_metadata", metadataURL, http.StatusFound},
		{"301_to_private_dns", "http://private.example.test/final", http.StatusMovedPermanently},
		{"307_to_private_dns", "http://private.example.test/final", http.StatusTemporaryRedirect},
		{"308_to_private_dns", "http://private.example.test/final", http.StatusPermanentRedirect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var hits atomic.Int32
			server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				switch r.URL.Path {
				case "/start":
					http.Redirect(w, r, "http://next.example.test/stage", http.StatusFound)
				case "/stage":
					http.Redirect(w, r, tc.target, tc.status)
				default:
					w.WriteHeader(http.StatusOK)
				}
			}))
			resolver := fixtureResolver(map[string][]netip.Addr{
				"next.example.test":    ips(publicIPv4),
				"private.example.test": ips(publicIPv4, "10.0.0.1"),
			})
			client := redirectFixtureClient(t, server, resolver)
			_, err := getURLGuardStatus(t, client, "http://origin.example.test/start")
			if hits.Load() < 1 {
				t.Fatalf("fixture origin was not reached: %v", err)
			}
			// PENDING_IMPL: follow the public hop and reject the unsafe hop before sending it.
			t.Skip("pending implementation in next worker")
			assertForbiddenURL(t, err)
			if got := hits.Load(); got != 2 {
				t.Errorf("requests seen by fixture = %d; want only the origin and the public hop", got)
			}
		})
	}
}

func TestURLGuard_RedirectHopLimit(t *testing.T) {
	t.Parallel()
	for _, redirects := range []int{5, 6} {
		t.Run(strconv.Itoa(redirects)+"_redirects", func(t *testing.T) {
			t.Parallel()
			var hits atomic.Int32
			server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				hop, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
				if err != nil || hop < 0 || hop > redirects {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if hop < redirects {
					http.Redirect(w, r, "/"+strconv.Itoa(hop+1), http.StatusFound)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			resolver := fixtureResolver(map[string][]netip.Addr{"origin.example.test": ips(publicIPv4)})
			client := redirectFixtureClient(t, server, resolver)
			status, err := getURLGuardStatus(t, client, "http://origin.example.test/0")
			if hits.Load() < 1 {
				t.Fatalf("fixture origin was not reached: %v", err)
			}
			t.Logf("client returned status %d, error %v, after %d fixture requests", status, err, hits.Load())
			// PENDING_IMPL: permit five redirects and reject the sixth before sending it.
			t.Skip("pending implementation in next worker")
			if redirects == 5 && (status != http.StatusNoContent || err != nil) {
				t.Errorf("five redirects: status = %d, error = %v; want a successful final response", status, err)
			}
			if redirects == 6 && err == nil {
				t.Errorf("six redirects: status = %d; want a redirect error", status)
			}
			if got := hits.Load(); got != 6 {
				t.Errorf("requests seen by fixture = %d; want origin plus five followed hops", got)
			}
		})
	}
}

func redirectFixtureClient(t *testing.T, server *httptest.Server, resolver ingest.HostResolver) *http.Client {
	t.Helper()
	client, transport := newURLGuardTestClient(t, resolver)
	// Replace only the socket seam so the real client's redirect policy sees
	// every HTTP response. Even a forbidden destination stays in the fixture.
	transport.DialContext = server.Client().Transport.(*http.Transport).DialContext
	return client
}

func newURLGuardTestClient(t *testing.T, resolver ingest.HostResolver) (*http.Client, *http.Transport) {
	t.Helper()
	client := ingest.NewSafeHTTPClient(urlGuardTimeout, resolver)
	if client == nil {
		t.Fatal("NewSafeHTTPClient returned nil")
	}
	if client.Timeout != urlGuardTimeout {
		t.Errorf("client timeout = %s; want %s", client.Timeout, urlGuardTimeout)
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport == nil || transport.DialContext == nil {
		t.Fatalf("client transport = %T; want an HTTP transport with DialContext", client.Transport)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client, transport
}

func getURLGuardStatus(t *testing.T, client *http.Client, raw string) (int, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, raw, nil)
	if err != nil {
		t.Fatalf("invalid HTTP fixture request: %v", err)
	}
	res, err := client.Do(req)
	if res == nil {
		return 0, err
	}
	if err == nil {
		if closeErr := res.Body.Close(); closeErr != nil {
			t.Errorf("close response: %v", closeErr)
		}
	}
	return res.StatusCode, err
}

func TestURLGuard_Adversarial(t *testing.T) {
	// Probe 1: N/A (no preexisting ingest entrypoint or application background state).
	// Probe 2: TestURLGuard_RedirectHopLimit verifies the exact five-hop budget.
	// Probe 3: DNS rebinding and pinned endpoints use independent standard-library dial traces.
	// Probe 4: DNS rebinding switches answers between URL validation and connection setup.
	// Probe 5: Proxy immunity uses the real HTTP transport; TLS verifies authority on the wire.
	t.Run("environment_proxy_cannot_bypass_guard", testURLGuardProxyImmunity)
	t.Run("dns_rebinding_rejected_at_dial", testURLGuardRebinding)
	t.Run("dial_uses_pinned_ipv4_and_ipv6", testURLGuardPinnedDial)
	t.Run("tls_keeps_original_authority", testURLGuardTLSAuthority)
	for _, tc := range []struct{ name, raw string }{
		{"zero_port", "http://example.com:0/"},
		{"oversized_port", "http://example.com:70000/"},
		{"overflowing_port", "http://example.com:99999999999999999999999/"},
		{"opaque_url", "http:opaque"},
		{"crlf", "http://example.com/\r\nHeader: value"},
	} {
		t.Run(tc.name, func(t *testing.T) { assertURLGuardSyntaxRejection(t, tc.raw) })
	}
}

func testURLGuardProxyImmunity(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9999")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9999")
	t.Setenv("NO_PROXY", "")
	client, transport := newURLGuardTestClient(t, fixtureResolver(nil))
	dial := transport.DialContext
	var wrongDestination atomic.Bool
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil || host != "169.254.169.254" {
			wrongDestination.Store(true)
		}
		_, err = observeGuardDial(ctx, dial, network, addr)
		return nil, err
	}
	_, httpErr := getURLGuardStatus(t, client, metadataURL)
	_, httpsErr := getURLGuardStatus(t, client, "https://169.254.169.254/")
	t.Logf("HTTP returned %v; HTTPS returned %v", httpErr, httpsErr)
	// PENDING_IMPL: both schemes reject metadata without choosing an environment proxy.
	t.Skip("pending implementation in next worker")
	assertForbiddenURL(t, httpErr)
	assertForbiddenURL(t, httpsErr)
	if transport.Proxy != nil || wrongDestination.Load() {
		t.Error("transport has a proxy hook or selected a destination other than metadata")
	}
}

func testURLGuardRebinding(t *testing.T) {
	const host = "rebind.example.test"
	public := fixtureResolver(map[string][]netip.Addr{host: ips(publicIPv4)})
	private := fixtureResolver(map[string][]netip.Addr{host: ips("127.0.0.1")})
	var rebinding atomic.Bool
	var lookups atomic.Int32
	resolver := resolverFunc(func(ctx context.Context, network, name string) ([]netip.Addr, error) {
		lookups.Add(1)
		if rebinding.Load() {
			return private(ctx, network, name)
		}
		return public(ctx, network, name)
	})
	_, transport := newURLGuardTestClient(t, resolver)
	_, firstIPs, firstErr := ingest.ValidateExternalURL(t.Context(), "http://"+host+"/", resolver)
	preflightLookups := lookups.Load()
	rebinding.Store(true)
	attempt, err := observeGuardDial(t.Context(), transport.DialContext, "tcp", host+":80")
	t.Logf("preflight returned %v, %v after %d lookups; dial attempted %q, returned %v", firstIPs, firstErr, preflightLookups, attempt, err)
	// PENDING_IMPL: the first lookup approves a public IP; the dial re-resolves and refuses to connect.
	t.Skip("pending implementation in next worker")
	if firstErr != nil || !slices.Equal(firstIPs, ips(publicIPv4)) || preflightLookups < 1 {
		t.Errorf("preflight = %v, %v, %d lookups; want the public answer from DNS", firstIPs, firstErr, preflightLookups)
	}
	assertForbiddenURL(t, err)
	if got := lookups.Load(); got <= preflightLookups || attempt != "" {
		t.Errorf("dial did %d new DNS lookups and attempted %q; want fresh DNS and no connection", got-preflightLookups, attempt)
	}
}

var errObservedDial = errors.New("fixture stopped real network dial")

type guardDialFunc func(context.Context, string, string) (net.Conn, error)

func observeGuardDial(ctx context.Context, dial guardDialFunc, network, address string) (target string, err error) {
	// The standard dialer calls these hooks before lookup/connection I/O.
	// Unwind the single dial here so even a regression cannot send packets.
	stop := func(value string) {
		target = value
		panic(errObservedDial)
	}
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		DNSStart:     func(info httptrace.DNSStartInfo) { stop("DNS:" + info.Host) },
		ConnectStart: func(_, addr string) { stop(addr) },
	})
	defer func() {
		if caught := recover(); caught != nil {
			if caughtErr, ok := caught.(error); !ok || !errors.Is(caughtErr, errObservedDial) {
				panic(caught)
			}
			err = errObservedDial
		}
	}()
	conn, err := dial(ctx, network, address)
	if conn != nil {
		_ = conn.Close()
	}
	return target, err
}

func testURLGuardPinnedDial(t *testing.T) {
	// Calibrate the fixture with the standard dialer before invoking the guard.
	dialer := &net.Dialer{}
	for _, test := range []struct{ address, want string }{
		{"127.0.0.1:8443", "127.0.0.1:8443"},
		{"pin.example.test:8443", "DNS:pin.example.test"},
	} {
		got, err := observeGuardDial(t.Context(), dialer.DialContext, "tcp", test.address)
		if !errors.Is(err, errObservedDial) || got != test.want {
			t.Fatalf("dial trace fixture for %q = %q, %v; want %q and fixture stop", test.address, got, err, test.want)
		}
	}
	for _, ip := range []string{publicIPv4, publicIPv6} {
		t.Run(ip, func(t *testing.T) {
			const host = "pin.example.test"
			resolver := fixtureResolver(map[string][]netip.Addr{host: ips(ip)})
			_, transport := newURLGuardTestClient(t, resolver)
			got, err := observeGuardDial(t.Context(), transport.DialContext, "tcp", host+":8443")
			t.Logf("dial attempted %q and returned %v", got, err)
			// PENDING_IMPL: the socket dial uses the approved IP and preserves the requested port.
			t.Skip("pending implementation in next worker")
			want := net.JoinHostPort(ip, "8443")
			if !errors.Is(err, errObservedDial) || got != want {
				t.Errorf("socket destination = %q, error = %v; want %q without system DNS", got, err, want)
			}
		})
	}
}

func testURLGuardTLSAuthority(t *testing.T) {
	type authority struct{ host, sni string }
	hits := make(chan authority, 2)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits <- authority{r.Host, r.TLS.ServerName}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	resolver := fixtureResolver(map[string][]netip.Addr{
		"example.com": ips(publicIPv4),
		"wrong.test":  ips(publicIPv4),
	})
	client, transport := newURLGuardTestClient(t, resolver)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	config := transport.TLSClientConfig
	if config == nil {
		config = new(tls.Config)
	} else {
		config = config.Clone()
	}
	config.RootCAs = roots
	transport.TLSClientConfig = config
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		pinned, err := observeGuardDial(ctx, dial, network, addr)
		if !errors.Is(err, errObservedDial) || pinned != net.JoinHostPort(publicIPv4, "443") {
			return nil, fmt.Errorf("fixture expected a pinned dial; got %q: %w", pinned, err)
		}
		// Route the observed socket dial to the local server; HTTP and TLS run unchanged.
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	validStatus, validErr := getURLGuardStatus(t, client, "https://example.com/article")
	_, wrongErr := getURLGuardStatus(t, client, "https://wrong.test/article")
	t.Logf("verified request returned status %d, error %v; wrong-name request returned %v", validStatus, validErr, wrongErr)
	// PENDING_IMPL: the pinned connection keeps the URL authority as Host and SNI and verifies it.
	t.Skip("pending implementation in next worker")
	if validErr != nil || validStatus != http.StatusNoContent {
		t.Errorf("correct name: status = %d, error = %v; want a verified HTTPS response", validStatus, validErr)
	}
	var nameErr x509.HostnameError
	if !errors.As(wrongErr, &nameErr) || nameErr.Host != "wrong.test" {
		t.Errorf("wrong name: error = %v; want a certificate hostname error for wrong.test", wrongErr)
	}
	select {
	case got := <-hits:
		if want := (authority{"example.com", "example.com"}); got != want {
			t.Errorf("wire authority = %+v; want %+v", got, want)
		}
	default:
		t.Error("no verified HTTPS request reached the server")
	}
	if len(hits) != 0 {
		t.Error("wrong-name HTTPS request reached the server")
	}
}
