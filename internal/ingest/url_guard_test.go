package ingest_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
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
				assertForbiddenURL(t, err)
			})
			t.Run("dns_answer", func(t *testing.T) {
				resolver := fixtureResolver(map[string][]netip.Addr{"address.example.test": ips(tc.addr)})
				_, _, err := ingest.ValidateExternalURL(t.Context(), "https://address.example.test/", resolver)
				t.Logf("DNS answer validation returned %v", err)
				assertForbiddenURL(t, err)
			})
		})
	}
}

func TestURLGuard_BlocksNonGlobalIPv6Ranges(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{
		"100:0:0:1::1",
		"3fff::1",
		"5f00::1",
		"4000::1",
		"2001:100::1",
	} {
		t.Run(addr, func(t *testing.T) {
			t.Parallel()
			t.Run("literal", func(t *testing.T) {
				_, _, err := ingest.ValidateExternalURL(t.Context(), "http://["+addr+"]/", fixtureResolver(nil))
				t.Logf("literal %s validation returned %v", addr, err)
				assertForbiddenURL(t, err)
			})
			t.Run("hostname_public_a_plus_aaaa", func(t *testing.T) {
				const host = "ipv6-range.example.test"
				resolver := fixtureResolver(map[string][]netip.Addr{
					host: ips(publicIPv4, addr),
				})
				_, _, err := ingest.ValidateExternalURL(t.Context(), "https://"+host+"/", resolver)
				t.Logf("hostname with A %s and AAAA %s validation returned %v", publicIPv4, addr, err)
				assertForbiddenURL(t, err)

				_, transport := newURLGuardTestClient(t, resolver)
				attempt, dialErr := observeGuardDial(t.Context(), transport.DialContext, "tcp", host+":443")
				t.Logf("dial for hostname with AAAA %s attempted %q and returned %v", addr, attempt, dialErr)
				assertForbiddenURL(t, dialErr)
				if attempt != "" {
					t.Errorf("dial attempted %q for forbidden AAAA %s; want no connection attempt", attempt, addr)
				}
			})
		})
	}
}

func TestURLGuard_AllowsGloballyReachableIPv6Exceptions(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{
		publicIPv6,
		"2001:1::1",
		"2001:1::2",
		"2001:1::3",
		"2001:3::1",
		"2001:4:112::1",
		"2001:30::1",
	} {
		t.Run(addr, func(t *testing.T) {
			t.Parallel()
			resolver := fixtureResolver(map[string][]netip.Addr{"allowed.example.test": ips(addr)})
			_, got, err := ingest.ValidateExternalURL(t.Context(), "https://allowed.example.test/", resolver)
			t.Logf("allowed IPv6 %s validation returned %v, %v", addr, got, err)
			if err != nil {
				t.Fatalf("ValidateExternalURL(%s) returned %v; want the address allowed", addr, err)
			}
			if !slices.Equal(got, ips(addr)) {
				t.Errorf("approved addresses = %v; want %v", got, ips(addr))
			}
		})
	}
}

func TestURLGuard_RejectsPartialResolverResults(t *testing.T) {
	t.Parallel()
	const host = "partial.example.test"
	resolver := resolverFunc(func(context.Context, string, string) ([]netip.Addr, error) {
		return ips(publicIPv4), errors.New("AAAA lookup SERVFAIL")
	})
	_, _, err := ingest.ValidateExternalURL(t.Context(), "https://"+host+"/", resolver)
	t.Logf("partial resolver validation returned %v", err)
	assertForbiddenURL(t, err)

	_, transport := newURLGuardTestClient(t, resolver)
	attempt, dialErr := observeGuardDial(t.Context(), transport.DialContext, "tcp", host+":443")
	t.Logf("partial resolver dial attempted %q and returned %v", attempt, dialErr)
	assertForbiddenURL(t, dialErr)
	if attempt != "" {
		t.Errorf("dial attempted %q after partial resolver error; want no connection attempt", attempt)
	}
}

func TestURLGuard_StrictResolverDNSPolicy(t *testing.T) {
	t.Parallel()
	const host = "dual.example.test"

	t.Run("servfail_aaaa_rejected_without_dial", func(t *testing.T) {
		t.Parallel()
		fixture := startURLGuardDNSFixture(t, true)
		resolver := ingest.NewStrictHostResolver(fixture.dial)
		_, _, err := ingest.ValidateExternalURL(t.Context(), "https://"+host+"/", resolver)
		t.Logf("public A plus AAAA SERVFAIL validation returned %v after %d DNS queries", err, fixture.queries.Load())
		assertForbiddenURL(t, err)

		_, transport := newURLGuardTestClient(t, resolver)
		attempt, dialErr := observeGuardConnect(t.Context(), transport.DialContext, "tcp", host+":443")
		t.Logf("public A plus AAAA SERVFAIL dial attempted %q and returned %v", attempt, dialErr)
		assertForbiddenURL(t, dialErr)
		if attempt != "" {
			t.Errorf("dial attempted %q after partial DNS failure; want no connection attempt", attempt)
		}
	})

	t.Run("authoritative_aaaa_nodata_returns_public_a", func(t *testing.T) {
		t.Parallel()
		fixture := startURLGuardDNSFixture(t, false)
		resolver := ingest.NewStrictHostResolver(fixture.dial)
		_, got, err := ingest.ValidateExternalURL(t.Context(), "https://"+host+"/", resolver)
		t.Logf("public A plus AAAA NODATA returned %v, %v after %d DNS queries", got, err, fixture.queries.Load())
		if err != nil {
			t.Fatalf("ValidateExternalURL returned %v; want the public A accepted", err)
		}
		if !slices.Equal(got, ips(publicIPv4)) {
			t.Errorf("approved addresses = %v; want exactly %v", got, ips(publicIPv4))
		}
	})
}

const (
	urlGuardDNSA    = 1
	urlGuardDNSAAAA = 28
	urlGuardDNSTTL  = 60
)

type urlGuardDNSFixture struct {
	udpAddr      string
	tcpAddr      string
	servfailAAAA bool
	queries      atomic.Int32
}

func startURLGuardDNSFixture(t *testing.T, servfailAAAA bool) *urlGuardDNSFixture {
	t.Helper()
	udpConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("start local UDP DNS fixture: %v", err)
	}
	tcpListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = udpConn.Close()
		t.Fatalf("start local TCP DNS fixture: %v", err)
	}
	fixture := &urlGuardDNSFixture{
		udpAddr:      udpConn.LocalAddr().String(),
		tcpAddr:      tcpListener.Addr().String(),
		servfailAAAA: servfailAAAA,
	}
	var loops, workers sync.WaitGroup
	loops.Add(2)
	go func() {
		defer loops.Done()
		buf := make([]byte, 4096)
		for {
			n, peer, readErr := udpConn.ReadFrom(buf)
			if readErr != nil {
				return
			}
			fixture.queries.Add(1)
			response, ok := buildURLGuardDNSResponse(buf[:n], fixture.servfailAAAA)
			if ok {
				_, _ = udpConn.WriteTo(response, peer)
			}
		}
	}()
	go func() {
		defer loops.Done()
		for {
			conn, acceptErr := tcpListener.Accept()
			if acceptErr != nil {
				return
			}
			workers.Add(1)
			go func(conn net.Conn) {
				defer workers.Done()
				defer func() { _ = conn.Close() }()
				var length [2]byte
				if _, readErr := io.ReadFull(conn, length[:]); readErr != nil {
					return
				}
				query := make([]byte, binary.BigEndian.Uint16(length[:]))
				if _, readErr := io.ReadFull(conn, query); readErr != nil {
					return
				}
				fixture.queries.Add(1)
				response, ok := buildURLGuardDNSResponse(query, fixture.servfailAAAA)
				if !ok {
					return
				}
				binary.BigEndian.PutUint16(length[:], uint16(len(response)))
				frame := append(length[:], response...)
				if _, writeErr := conn.Write(frame); writeErr != nil {
					return
				}
			}(conn)
		}
	}()
	t.Cleanup(func() {
		_ = udpConn.Close()
		_ = tcpListener.Close()
		loops.Wait()
		workers.Wait()
	})
	return fixture
}

func (f *urlGuardDNSFixture) dial(ctx context.Context, network, _ string) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if network == "tcp" {
		return net.Dial("tcp", f.tcpAddr)
	}
	addr, err := net.ResolveUDPAddr("udp", f.udpAddr)
	if err != nil {
		return nil, err
	}
	return net.DialUDP("udp", nil, addr)
}

func buildURLGuardDNSResponse(query []byte, servfailAAAA bool) ([]byte, bool) {
	if len(query) < 12 || binary.BigEndian.Uint16(query[4:6]) != 1 {
		return nil, false
	}
	questionEnd := 12
	for questionEnd < len(query) {
		labelLen := int(query[questionEnd])
		questionEnd++
		if labelLen == 0 {
			break
		}
		if labelLen > 63 || questionEnd+labelLen > len(query) {
			return nil, false
		}
		questionEnd += labelLen
	}
	if questionEnd+4 > len(query) {
		return nil, false
	}
	question := query[12 : questionEnd+4]
	qtype := binary.BigEndian.Uint16(query[questionEnd : questionEnd+2])
	flags := uint16(0x8480) | (binary.BigEndian.Uint16(query[2:4]) & 0x0100)
	var answers uint16
	var answer []byte
	switch qtype {
	case urlGuardDNSA:
		answers = 1
		addr4 := netip.MustParseAddr(publicIPv4).As4()
		answer = []byte{
			0xc0, 0x0c,
			0x00, urlGuardDNSA,
			0x00, 0x01,
			0x00, 0x00, 0x00, urlGuardDNSTTL,
			0x00, 0x04,
		}
		answer = append(answer, addr4[:]...)
	case urlGuardDNSAAAA:
		if servfailAAAA {
			flags |= 0x0002
		}
	}
	response := make([]byte, 12, 12+len(question)+len(answer))
	binary.BigEndian.PutUint16(response[0:2], binary.BigEndian.Uint16(query[0:2]))
	binary.BigEndian.PutUint16(response[2:4], flags)
	binary.BigEndian.PutUint16(response[4:6], 1)
	binary.BigEndian.PutUint16(response[6:8], answers)
	response = append(response, question...)
	response = append(response, answer...)
	return response, true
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
	if transport.MaxIdleConns <= 0 || transport.IdleConnTimeout <= 0 {
		t.Errorf("client transport idle pool is unbounded: MaxIdleConns=%d IdleConnTimeout=%s", transport.MaxIdleConns, transport.IdleConnTimeout)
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
	return observeGuardDialTrace(ctx, dial, network, address, true)
}

func observeGuardConnect(ctx context.Context, dial guardDialFunc, network, address string) (target string, err error) {
	return observeGuardDialTrace(ctx, dial, network, address, false)
}

func observeGuardDialTrace(ctx context.Context, dial guardDialFunc, network, address string, stopOnDNS bool) (target string, err error) {
	// The standard dialer calls these hooks before lookup/connection I/O.
	// Unwind the single dial here so even a regression cannot send packets.
	stop := func(value string) {
		target = value
		panic(errObservedDial)
	}
	trace := &httptrace.ClientTrace{
		ConnectStart: func(_, addr string) { stop(addr) },
	}
	if stopOnDNS {
		trace.DNSStart = func(info httptrace.DNSStartInfo) { stop("DNS:" + info.Host) }
	}
	ctx = httptrace.WithClientTrace(ctx, trace)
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
