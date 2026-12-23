package cli

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestServerCmd_TLSBrowserSessionAndOriginRules(t *testing.T) {
	certPath, keyPath := qc2SelfSignedCert(t)
	handle := startTestServer(t, []string{
		"--in-memory", "--disable-search", "--listen", "127.0.0.1:0", "--state-dir", t.TempDir(),
		"--bootstrap-admin", "user:admin", "--auth-token", blobCLIToken,
		"--tls-cert", certPath, "--tls-key", keyPath,
	})
	handle.baseURL = "https://" + handle.addr
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certPEM) {
		t.Fatal("failed to trust test certificate")
	}
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}}
	t.Cleanup(client.CloseIdleConnections)

	adminHeaders := serverAdminHeaders()
	adminHeaders.Set("Authorization", "Bearer "+blobCLIToken)
	status, raw := qc2Request(t, client, http.MethodPost, handle.baseURL+"/api/v1/spaces", adminHeaders,
		[]byte(`{"space_path":"/evidence"}`))
	if status != http.StatusCreated {
		t.Fatalf("HTTPS create space: %d %s", status, raw)
	}

	resp, body := qc2RequestResponse(t, client, http.MethodPost, handle.baseURL+"/api/v1/auth/session", adminHeaders, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTPS session issue: %d %s", resp.StatusCode, body)
	}
	cookies := resp.Cookies()
	if len(cookies) != 1 || cookies[0].Value == "" || !cookies[0].Secure || !cookies[0].HttpOnly {
		t.Fatalf("HTTPS session cookie attributes invalid: %+v", cookies)
	}
	cookie := cookies[0]

	wsURL := "wss://" + handle.addr + "/api/v1/ws"
	wsHeaders := make(http.Header)
	wsHeaders.Set("Origin", handle.baseURL)
	wsHeaders.Set("Cookie", cookie.Name+"="+cookie.Value)
	qc2AssertWebSocket(t, wsURL, &websocket.DialOptions{HTTPClient: client, HTTPHeader: wsHeaders}, http.StatusSwitchingProtocols)
	badOrigin := wsHeaders.Clone()
	badOrigin.Set("Origin", "https://other.example")
	qc2AssertWebSocket(t, wsURL, &websocket.DialOptions{HTTPClient: client, HTTPHeader: badOrigin}, http.StatusForbidden)

	res := assertServerStopOK(t, handle)
	if !strings.Contains(res.stderr, "erya server listening on https://"+handle.addr) {
		t.Fatalf("startup log missing https listen address: %q", res.stderr)
	}
}

func TestServerCmd_PublicOriginTrustedProxy(t *testing.T) {
	handle := startTestServer(t, []string{
		"--in-memory", "--disable-search", "--listen", "127.0.0.1:0", "--state-dir", t.TempDir(),
		"--bootstrap-admin", "user:admin", "--auth-token", blobCLIToken,
		"--public-origin", "https://browser.example", "--trusted-proxy", "loopback",
	})
	headers := serverAdminHeaders()
	headers.Set("Authorization", "Bearer "+blobCLIToken)
	headers.Set("X-Forwarded-Proto", "https")
	headers.Set("X-Forwarded-Host", "browser.example")

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, handle.baseURL+"/api/v1/auth/session", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "browser.example"
	for name, values := range headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("proxied session issue: %d %s", resp.StatusCode, body)
	}
	cookies := resp.Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].Value == "" {
		t.Fatalf("proxied session cookie attributes invalid: %+v", cookies)
	}
	cookie := cookies[0]

	wsURL := "ws://" + handle.addr + "/api/v1/ws"
	wsHeaders := make(http.Header)
	for name, values := range headers {
		for _, value := range values {
			wsHeaders.Add(name, value)
		}
	}
	wsHeaders.Set("Origin", "https://browser.example")
	wsHeaders.Set("Cookie", cookie.Name+"="+cookie.Value)
	qc2AssertWebSocket(t, wsURL, &websocket.DialOptions{Host: "browser.example", HTTPHeader: wsHeaders}, http.StatusSwitchingProtocols)
	badOrigin := wsHeaders.Clone()
	badOrigin.Set("Origin", "https://evil.example")
	qc2AssertWebSocket(t, wsURL, &websocket.DialOptions{Host: "browser.example", HTTPHeader: badOrigin}, http.StatusForbidden)
	assertServerStopOK(t, handle)
}

func TestServerCmd_TransportUsageValidation(t *testing.T) {
	certPath, _ := qc2SelfSignedCert(t)
	serverAssertUsage(t, []string{"--tls-cert", certPath})
	serverAssertUsage(t, []string{"--tls-key", certPath})
	serverAssertUsage(t, []string{"--public-origin", "browser.example"})
	serverAssertUsage(t, []string{"--public-origin", "https://browser.example/path"})
	serverAssertUsage(t, []string{"--public-origin", "ftp://browser.example"})
	serverAssertUsage(t, []string{"--trusted-proxy", "not-an-ip"})
	serverAssertUsage(t, []string{"--trusted-proxy", "10.0.0.0/99"})
}

func qc2SelfSignedCert(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath := filepath.Join(dir, "server.crt")
	keyPath := filepath.Join(dir, "server.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func qc2Request(t *testing.T, client *http.Client, method, target string, headers http.Header, payload []byte) (int, []byte) {
	t.Helper()
	resp, body := qc2RequestResponse(t, client, method, target, headers, payload)
	return resp.StatusCode, body
}

func qc2RequestResponse(
	t *testing.T,
	client *http.Client,
	method, target string,
	headers http.Header,
	payload []byte,
) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, target, reader)
	if err != nil {
		t.Fatal(err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for name, values := range headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	var resp *http.Response
	deadline := time.Now().Add(2 * time.Second)
	for {
		resp, err = client.Do(req)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s %s: %v", method, target, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, body
}

func qc2AssertWebSocket(t *testing.T, target string, opts *websocket.DialOptions, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, response, err := websocket.Dial(ctx, target, opts)
	if conn != nil {
		defer func() { _ = conn.CloseNow() }()
	}
	if response == nil {
		t.Fatalf("WS %s had no handshake response: %v", target, err)
	}
	if response.StatusCode != want {
		t.Fatalf("WS %s got %d, want %d: %v", target, response.StatusCode, want, err)
	}
	if want == http.StatusSwitchingProtocols && (conn == nil || err != nil) {
		t.Fatalf("WS %s did not upgrade: %v", target, err)
	}
}
