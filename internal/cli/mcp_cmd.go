package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lonegunmanb/erya/internal/server"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
)

const (
	maxMCPStdioLineBytes   = 16 << 20
	maxMCPErrorBodyBytes   = 64 << 10
	mcpDelegationPrefix    = "erya_dlg_"
	headerMCPProtocolVer   = "Mcp-Protocol-Version"
	headerMCPSessionID     = "Mcp-Session-Id"
	headerMCPMethod        = "Mcp-Method"
	headerMCPName          = "Mcp-Name"
	mcpProtocolVer20260728 = "2026-07-28"
)

func newMCPCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("mcp", "Bridge MCP transports to an authoritative erya server")
	cmd.AddCommand(newMCPStdioCmd(rt))
	return cmd
}

func newMCPStdioCmd(rt *Runtime) *cobra.Command {
	var delegationToken string
	cmd := &cobra.Command{
		Use:   "stdio",
		Short: "Bridge local MCP stdio JSON-RPC to a remote erya server /mcp endpoint",
		Args:  noPositionalArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts := rt.opts
			delToken := strings.TrimSpace(delegationToken)
			if err := validateBearerToken(delToken); err != nil {
				return err
			}
			if strings.TrimSpace(opts.Identity) == "" && strings.TrimSpace(opts.Token) == "" && delToken == "" {
				return usageError("--token, --delegation-token, or --identity is required")
			}
			bridge, err := newMCPStdioBridge(opts, delToken, cmd.InOrStdin(), cmd.OutOrStdout())
			if err != nil {
				return err
			}
			return bridge.run(cmd.Context())
		},
	}
	cmd.Flags().StringVar(&delegationToken, "delegation-token", "", "personal delegation credential token (env or --token also accepted)")
	return cmd
}

type mcpStdioBridge struct {
	endpoint   string
	httpClient *http.Client
	authHeader http.Header
	redactVals []string
	stdin      io.Reader
	stdout     io.Writer

	writeMu sync.Mutex

	stateMu         sync.Mutex
	protocolVersion string
	sessionID       string
	sseStarted      bool
	inflight        map[string]context.CancelFunc
	wg              sync.WaitGroup
}

func newMCPStdioBridge(opts GlobalOptions, delegationToken string, stdin io.Reader, stdout io.Writer) (*mcpStdioBridge, error) {
	baseURL, err := ValidateServerURL(opts.Server)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	transport.ForceAttemptHTTP2 = false
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	transport.TLSClientConfig.NextProtos = []string{"http/1.1"}

	httpClient := &http.Client{
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	headers := buildMCPAuthHeaders(opts, delegationToken)
	var redact []string
	if opts.Token != "" {
		redact = append(redact, opts.Token)
	}
	if delegationToken != "" && delegationToken != opts.Token {
		redact = append(redact, delegationToken)
	}
	return &mcpStdioBridge{
		endpoint:   strings.TrimRight(baseURL, "/") + "/mcp",
		httpClient: httpClient,
		authHeader: headers,
		redactVals: redact,
		stdin:      stdin,
		stdout:     stdout,
		inflight:   make(map[string]context.CancelFunc),
	}, nil
}

func buildMCPAuthHeaders(opts GlobalOptions, delegationToken string) http.Header {
	h := make(http.Header)
	if strings.TrimSpace(opts.Identity) != "" {
		h.Set(server.HeaderPrincipalKind, opts.PrincipalKind)
		h.Set(server.HeaderIdentityID, opts.Identity)
		if opts.OnBehalfOf != "" {
			h.Set(server.HeaderOnBehalfOf, opts.OnBehalfOf)
		}
		if opts.BatchID != "" {
			h.Set(server.HeaderBatchID, opts.BatchID)
		}
	}
	switch {
	case delegationToken != "":
		h.Set(server.HeaderDelegationToken, delegationToken)
		if opts.Token != "" {
			h.Set("Authorization", "Bearer "+opts.Token)
		}
	case strings.HasPrefix(opts.Token, mcpDelegationPrefix):
		h.Set(server.HeaderDelegationToken, opts.Token)
	case opts.Token != "":
		h.Set("Authorization", "Bearer "+opts.Token)
	}
	return h
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func (b *mcpStdioBridge) run(ctx context.Context) error {
	bridgeCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	scanner := bufio.NewScanner(b.stdin)
	scanner.Buffer(make([]byte, 64*1024), maxMCPStdioLineBytes)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		payload := append([]byte(nil), line...)
		b.dispatchLine(bridgeCtx, payload)
	}
	scanErr := scanner.Err()
	cancel()
	b.wg.Wait()
	b.closeLegacySession()
	if scanErr != nil && !errors.Is(scanErr, io.EOF) && ctx.Err() == nil {
		return generalError(scanErr, "read stdio stream failed")
	}
	return nil
}

func (b *mcpStdioBridge) dispatchLine(bridgeCtx context.Context, payload []byte) {
	var env rpcEnvelope
	_ = json.Unmarshal(payload, &env)
	if env.Method == "notifications/cancelled" {
		b.handleCancelNotification(env.Params)
		return
	}
	idKey := canonicalRPCID(env.ID)
	reqCtx, reqCancel := context.WithCancel(bridgeCtx)
	if idKey != "" {
		b.registerInflight(idKey, reqCancel)
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer reqCancel()
		if idKey != "" {
			defer b.unregisterInflight(idKey)
		}
		b.forwardHTTP(bridgeCtx, reqCtx, env, payload)
	}()
}

func (b *mcpStdioBridge) handleCancelNotification(params json.RawMessage) {
	var parsed struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if err := json.Unmarshal(params, &parsed); err != nil {
		return
	}
	idKey := canonicalRPCID(parsed.RequestID)
	if idKey == "" {
		return
	}
	b.stateMu.Lock()
	cancelFn := b.inflight[idKey]
	b.stateMu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
}

func (b *mcpStdioBridge) registerInflight(idKey string, cancel context.CancelFunc) {
	b.stateMu.Lock()
	b.inflight[idKey] = cancel
	b.stateMu.Unlock()
}

func (b *mcpStdioBridge) unregisterInflight(idKey string) {
	b.stateMu.Lock()
	delete(b.inflight, idKey)
	b.stateMu.Unlock()
}

func (b *mcpStdioBridge) forwardHTTP(bridgeCtx, reqCtx context.Context, env rpcEnvelope, payload []byte) {
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, b.endpoint, bytes.NewReader(payload))
	if err != nil {
		b.writeTransportError(env.ID, -32000, err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	b.applyAuthAndSessionHeaders(req, env)

	resp, err := b.httpClient.Do(req)
	if err != nil {
		if reqCtx.Err() != nil {
			return
		}
		b.writeTransportError(env.ID, -32000, err.Error())
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if sid := strings.TrimSpace(resp.Header.Get(headerMCPSessionID)); sid != "" {
		b.recordLegacySession(bridgeCtx, sid)
	}
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		return
	}
	if resp.StatusCode >= http.StatusBadRequest {
		b.handleHTTPError(env.ID, resp)
		return
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "text/event-stream") {
		b.streamSSEToStdout(resp.Body)
		return
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxMCPStdioLineBytes))
	if readErr != nil || len(bytes.TrimSpace(body)) == 0 {
		return
	}
	b.captureNegotiatedVersion(body)
	_ = b.writeLine(bytes.TrimSpace(body))
}

func (b *mcpStdioBridge) applyAuthAndSessionHeaders(req *http.Request, env rpcEnvelope) {
	for k, vals := range b.authHeader {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	b.stateMu.Lock()
	sid := b.sessionID
	ver := b.protocolVersion
	b.stateMu.Unlock()
	if sid != "" {
		req.Header.Set(headerMCPSessionID, sid)
	}
	if metaVer := extractMetaProtocolVersion(env.Params); metaVer != "" {
		ver = metaVer
	}
	if ver != "" && env.Method != "initialize" {
		req.Header.Set(headerMCPProtocolVer, ver)
		if ver >= mcpProtocolVer20260728 && env.Method != "" {
			req.Header.Set(headerMCPMethod, env.Method)
			if name := extractMCPTargetName(env.Method, env.Params); name != "" {
				req.Header.Set(headerMCPName, name)
			}
		}
	}
}

func extractMCPTargetName(method string, params json.RawMessage) string {
	if len(params) == 0 {
		return ""
	}
	switch method {
	case "tools/call", "prompts/get":
		var p struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(params, &p) == nil {
			return strings.TrimSpace(p.Name)
		}
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		if json.Unmarshal(params, &p) == nil {
			return strings.TrimSpace(p.URI)
		}
	}
	return ""
}

func (b *mcpStdioBridge) recordLegacySession(ctx context.Context, sid string) {
	b.stateMu.Lock()
	if b.sessionID == "" {
		b.sessionID = sid
	}
	startSSE := !b.sseStarted
	b.sseStarted = true
	b.stateMu.Unlock()
	if !startSSE {
		return
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		b.runStandaloneSSE(ctx, sid)
	}()
}

func (b *mcpStdioBridge) runStandaloneSSE(ctx context.Context, sid string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.endpoint, nil)
	if err != nil {
		return
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set(headerMCPSessionID, sid)
	for k, vals := range b.authHeader {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return
	}
	b.streamSSEToStdout(resp.Body)
}

func (b *mcpStdioBridge) closeLegacySession() {
	b.stateMu.Lock()
	sid := b.sessionID
	b.stateMu.Unlock()
	if sid == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, b.endpoint, nil)
	if err != nil {
		return
	}
	req.Header.Set(headerMCPSessionID, sid)
	for k, vals := range b.authHeader {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	resp, err := b.httpClient.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
}

func (b *mcpStdioBridge) streamSSEToStdout(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), maxMCPStdioLineBytes)
	var dataBuf bytes.Buffer
	flush := func() {
		if dataBuf.Len() == 0 {
			return
		}
		payload := bytes.TrimSpace(dataBuf.Bytes())
		dataBuf.Reset()
		if len(payload) == 0 {
			return
		}
		b.captureNegotiatedVersion(payload)
		_ = b.writeLine(payload)
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "data:") {
			chunk := strings.TrimPrefix(line, "data:")
			chunk = strings.TrimPrefix(chunk, " ")
			if dataBuf.Len() > 0 {
				dataBuf.WriteByte('\n')
			}
			dataBuf.WriteString(chunk)
		}
	}
	flush()
}

func (b *mcpStdioBridge) handleHTTPError(id json.RawMessage, resp *http.Response) {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxMCPErrorBodyBytes))
	trimmed := bytes.TrimSpace(raw)
	var probe struct {
		JSONRPC string `json:"jsonrpc"`
	}
	if json.Unmarshal(trimmed, &probe) == nil && probe.JSONRPC == "2.0" {
		_ = b.writeLine(trimmed)
		return
	}
	code := -32000
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		code = -32001
	case http.StatusForbidden:
		code = -32003
	}
	msg := strings.TrimSpace(string(trimmed))
	if msg == "" {
		msg = fmt.Sprintf("http %d", resp.StatusCode)
	}
	b.writeTransportError(id, code, msg)
}

func (b *mcpStdioBridge) writeTransportError(id json.RawMessage, code int, msg string) {
	if len(bytes.TrimSpace(id)) == 0 {
		return
	}
	safeMsg := redactTokens(msg, b.redactVals)
	errResp := map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(id),
		"error": map[string]any{
			"code":    code,
			"message": safeMsg,
		},
	}
	encoded, err := json.Marshal(errResp)
	if err != nil {
		return
	}
	_ = b.writeLine(encoded)
}

func (b *mcpStdioBridge) writeLine(line []byte) error {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	if _, err := b.stdout.Write(line); err != nil {
		return err
	}
	_, err := b.stdout.Write([]byte{'\n'})
	return err
}

func (b *mcpStdioBridge) captureNegotiatedVersion(payload []byte) {
	var resp struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
			Versions        []string
		} `json:"result"`
	}
	if err := json.Unmarshal(payload, &resp); err != nil {
		return
	}
	ver := strings.TrimSpace(resp.Result.ProtocolVersion)
	if ver == "" && len(resp.Result.Versions) > 0 {
		for _, v := range resp.Result.Versions {
			if v == mcpProtocolVer20260728 {
				ver = v
				break
			}
		}
	}
	if ver == "" {
		return
	}
	b.stateMu.Lock()
	if b.protocolVersion == "" {
		b.protocolVersion = ver
	}
	b.stateMu.Unlock()
}

func extractMetaProtocolVersion(params json.RawMessage) string {
	if len(params) == 0 {
		return ""
	}
	var p struct {
		Meta map[string]any `json:"_meta"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Meta == nil {
		return ""
	}
	v, _ := p.Meta[mcp.MetaKeyProtocolVersion].(string)
	return strings.TrimSpace(v)
}

func canonicalRPCID(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	return string(trimmed)
}
