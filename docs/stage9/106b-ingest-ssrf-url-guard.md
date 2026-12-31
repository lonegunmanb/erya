# 切片 106b：外链输入防 SSRF 守卫与防 DNS Rebinding 安全 HTTP 客户端

> **所属阶段**：Stage 9 · Wave A（纯净仓前置底座，零外部依赖）  
> **前置依赖**：无（与 `103`–`106` 完全并行）  
> **工作量预算**：`C=2, B=1, L=0 (纯新增 internal/ingest/url_guard.go), S=3, G=0 => SWU=6`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

建立面向 `108`（`erya.ingest.v1` 执行器）与 `111`（`handlers_ingest.go` 入口）的纯 Go 零外部依赖防 SSRF 守卫包（从 `106` 独立拆分，彻底消除双子系统混装，保证 `SWU = 6`）：

1. **严格 URL 与全 RFC 特殊地址段校验（`ValidateExternalURL`）**：
   - `ValidateExternalURL(ctx context.Context, rawURL string, resolver HostResolver) (*url.URL, []netip.Addr, error)`：
     - **语法与协议硬门禁**：拒绝空串、首尾或内部空白/控制字符、仅放行 `http` / `https`（拒绝 `file://`/`gopher://`/`ftp://`/`data:`/`javascript:`）、拒绝 `u.Opaque != ""`、拒绝含用户信息（`user:pass@host`）、拒绝空主机名与非法端口（`0` 或 `> 65535`）；
     - **全量非公网地址拦截（含 `Unmap()` 与防空结果）**：
       - 解析全部 A/AAAA IP（支持测试注入 `HostResolver` 零外网依赖）；若返回空 IP 列表（`len(ips) == 0`）**fail-closed 拒绝**；
       - 对每个 `netip.Addr` 拒绝带 IPv6 Zone ID（`addr.Zone() != ""`），调用 **`addr = addr.Unmap()`** 归一化 IPv4-mapped IPv6（如 `::ffff:169.254.169.254` → `169.254.169.254`）；
       - 拦截全部非公网/特殊用途网段：
         - 标准分类：`IsLoopback()`、`IsPrivate()`、`IsLinkLocalUnicast()`、`IsLinkLocalMulticast()`、`IsInterfaceLocalMulticast()`、`IsMulticast()`、`IsUnspecified()`；
         - IPv4 扩展保留段：`0.0.0.0/8`（this-network）、`100.64.0.0/10`（CGNAT）、`169.254.0.0/16`（含 `169.254.169.254`）、`192.0.0.0/24`、`192.0.2.0/24`、`198.18.0.0/15`、`198.51.100.0/24`、`203.0.113.0/24`、`240.0.0.0/4`、`255.255.255.255/32`；
         - IPv6 扩展保留段：`64:ff9b::/96` & `64:ff9b:1::/48`（NAT64，防 `64:ff9b::169.254.169.254` 绕过）、`100::/64`（Discard）、`2001:db8::/32`、`2001:2::/48`、`2001::/32`（Teredo）、`2002::/16`（6to4）；
       - 任意命中即返回哨兵错误 `ErrForbiddenExternalURL`。

2. **防 DNS Rebinding、防代理绕过与防重定向绕过的安全客户端（`NewSafeHTTPClient`）**：
   - `NewSafeHTTPClient(timeout time.Duration, resolver HostResolver) *http.Client`：
     - **显式禁用环境代理**：`http.Transport.Proxy = nil`（彻底阻断通过 `HTTP_PROXY`/`HTTPS_PROXY` 绕过 `DialContext` 访问内网/元数据地址）；
     - **防 DNS Rebinding 的固定 IP `DialContext`（保持原生 TLS SNI/证书校验）**：在 `DialContext` 内重新调用 `ValidateExternalURL` / IP 校验，仅使用经校验的 `pinnedIP` 通过 `net.JoinHostPort(pinnedIP.String(), port)` 建连（正确包裹 IPv6 方括号，**绝不改写 `req.URL.Host`，绝不设 `InsecureSkipVerify: true`**，保障 TLS 握手仍校验原始域名证书与 SNI）；
     - **重定向链逐跳复检**：配置 `CheckRedirect` 对每一跳 `301/302/307/308` 目标重跑 `ValidateExternalURL`，超过 `5` 跳立即拒绝。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/ingest/url_guard.go` | 新增文件：`HostResolver`、`ValidateExternalURL`（全 RFC 特殊网段 + `Unmap`）与 `NewSafeHTTPClient`（`Proxy: nil` + 固定 IP `DialContext` + 5 跳重定向守卫）。 |
| `internal/ingest/url_guard_test.go` | 新增文件：SSRF 全向量拦截矩阵、代理绕过免疫、DNS Rebinding TOCTOU 与 `TestURLGuard_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `validate_external_url_allows_public_ipv4_and_ipv6_urls`：注入 mock `HostResolver` 返回公网 IPv4（`93.184.216.34`）与公网 IPv6（`2606:2800:220:1:248:1893:25c8:1946`），验证标准网页与 YouTube URL 通过校验。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `url_guard_blocks_all_non_public_ipv4_ipv6_nat64_and_schemes`（`CE-29`）：全面覆盖 `127.0.0.1`、`0.0.0.1`、`10.0.0.1`、`100.64.0.1`、`169.254.169.254`、`198.18.0.1`、`224.0.0.1`、`240.0.0.1`、`255.255.255.255`、`[::ffff:169.254.169.254]`、`[64:ff9b::169.254.169.254]`、`[fe80::1%eth0]`、`file://`、`gopher://`、`http://user:pass@example.com`、空 IP 列表，全部返回 `ErrForbiddenExternalURL`。
2. `redirect_to_metadata_and_excessive_hops_blocked`：公网测试桩返回 `302 Location: http://169.254.169.254/` 或连续 6 跳重定向，均在跟随前拦截。

### 3.3 对抗性与边界测试（`TestURLGuard_Adversarial`）
- **环境 `HTTP_PROXY` 绕过免疫**：使用 `t.Setenv("HTTP_PROXY", "http://127.0.0.1:9999")` 时请求 `http://169.254.169.254/` 仍被 `NewSafeHTTPClient` 拦截（证明 `Proxy: nil` 生效）；
- **DNS Rebinding TOCTOU 防御**：mock resolver 第 1 次返回公网 IP、第 2 次返回 `127.0.0.1`，验证 `DialContext` 在建连阶段精准拦截；
- **畸形端口与 `u.Opaque` 拦截**：`http://example.com:0/`、`http://example.com:70000/`、`http:opaque` 与含 `\r\n` 控制字符的 URL 一律拒绝。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/ingest -run TestURLGuard` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
