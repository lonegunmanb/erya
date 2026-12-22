# 切片 043：鉴权 Blob `Range` 网关、`Observation` 媒体元数据与浏览器只读会话 Cookie（API + CLI）

> **所属阶段**：Stage 6 · Wave B（WebUI 协作底座，彻底解决浏览器 WS / `<audio>` / `<video>` / `<a>` 鉴权难题！）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `039`（v2 权限与包可见性模型已就绪）

---

## 1. 目标与边界

交付多格式原始依据（PDF/Office/音视频）鉴权 Blob Gateway，并从根源上打通**浏览器原生 `WebSocket` 与 `<audio>`/`<video>`/`<a>` 的零 URL 泄密鉴权（彻底消灭 B1/B2 阻塞与 CSWSH 漏洞！）**：
1. **浏览器只读会话 Cookie 桥接与 `/api/v1/ws` 同源防护（`internal/server/session_cookie.go`）**：
   - 新增 **`POST /api/v1/auth/session`**（必须经现有 `PrincipalAuthenticator` Header `Authorization` + `X-Erya-*` 鉴权）与 **`DELETE /api/v1/auth/session`**（登出清除 Cookie）；
   - 签发随机不透明服务端会话令牌（或 HMAC-SHA256 签名）写入 **`HttpOnly; SameSite=Strict; Path=/api/v1`** Cookie（HTTPS 时附 `Secure`），绑定已验证的 `CallerPrincipal` 与可配置 TTL（默认 `8h`）；
   - **零 CSRF 安全硬界线（结构级路由隔离）**：在 `internal/server/server.go` 中将 `GET /api/v1/ws` 与 `GET /api/v1/blobs/{blobID}` 挂载在独立 `chi` 中间件分组 `PrincipalOrReadOnlySessionMiddleware` 下；**主 `/api/v1` 路由组继续严格使用纯 Header 的 `PrincipalMiddleware`**，从路由结构上杜绝任何写接口（`POST`/`PUT`/`DELETE`）被 Cookie 鉴权（彻底零 CSRF 攻击面！）！
   - **修复 `/api/v1/ws` CSWSH 漏洞（`internal/server/handlers_events.go`）**：彻底移除 `websocket.AcceptOptions{InsecureSkipVerify: true}`！当请求携带 `Origin` 头（浏览器发起）时，必须严格校验同源 `Origin` 匹配 `r.Host`（无 `Origin` 头的 CLI/Go 客户端照常放行！）。
2. **扩展 `domain.Observation` 媒体元数据（`internal/domain/evidence.go`）**：
   - 为 `Observation` 新增全部可选 `omitempty` 字段（100% 向后兼容旧账本）：`Title string`、`BlobID string`、`ExternalURL string`、`MediaCategory string`（`DOCUMENT`/`AUDIO`/`VIDEO`/`IMAGE`/`LINK`）、`Timestamps []MediaTimestamp`（`{Label, OffsetSec}`），同步在 `GraphObservationNode`（`034`）透出，让 `new-01`/`new-03` 原生区分「跳转原文件/网页」与「音视频内嵌播放器 + 时间戳跳转」；
   - **Stored XSS 协议白名单硬校验（M-5）**：在 `validateObservationPayload` 中对非空 `ExternalURL` 强制 `url.Parse` 校验 scheme 仅允许 `http` 或 `https` 且 `Host != ""`，严禁 `javascript:`、`data:`、`file:` 协议入账！
3. **内容寻址纯 Go 流式 Blob Gateway（`internal/blob`）**：
   - 使用 Go 1.24+ **`os.OpenRoot`** 严格锁定 `<state-dir>/blobs`（天然免疫 `gosec G304` 路径穿越！权限 `0o750`/`0o600` 满足 `G301`/`G306`），磁盘文件仅以十六进制 `sha256` 命名，绝不拼接用户 `filename`；
   - **流式上传零 OOM**：严格使用 `http.MaxBytesReader` + `r.MultipartReader()` + `io.TeeReader` 边读边算 `sha256` 写临时文件（严禁 `ParseMultipartForm(50<<20)` 全量吃内存！）；
   - **严格多格式魔数白名单**（克服 `http.DetectContentType` 把 OOXML/MP4 误判为 `zip`/`octet-stream` 的坑！）：
     - PDF（`%PDF-`）、PNG/JPEG/WEBP、WAV/OGG/MP3、ISO-BMFF `ftyp`（MP4/M4A）、EBML 头（WebM），以及 **OOXML（`.docx`/`.xlsx`/`.pptx`）显式验证 ZIP 内含 `[Content_Types].xml` 且含 `word/`|`xl/`|`ppt/`**；
     - **严禁 `text/html`、`image/svg+xml`、`application/javascript`**（防 Stored XSS）；
   - **PR 作者上传权限解耦**：目录 `PermWrite` 调用者单文件上限 `50 MiB`；外部仅持 `PermRead` 准备提交 PR 的人类允许以较严配额（`10 MiB`）上传 PR 暂存附件（仍绑定 `space_path` 且 `READ_ONLY` 目录拒绝 `AGENT` 上传！）；
   - **下载 `Range` 与防 XSS 响应头**：`GET /api/v1/blobs/{blobID}` 经 `CanCallerReadObject` 鉴权（归档空间默认返回 `404`，无权一律 `404`），使用 `http.ServeContent` 原生支持 `206 Partial Content`；响应头强制 `X-Content-Type-Options: nosniff`、`Cache-Control: private, no-store`、`Content-Security-Policy: sandbox; default-src 'none'; media-src 'self'`，非音视频强制 `Content-Disposition: attachment`；
4. **配套 `erya` CLI**：`erya blob upload <file> --space <p> [--title <t>]`、`erya blob meta <blob-id>`、`erya blob download <blob-id> --out <file>`。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/domain/evidence.go` & `graph_preview.go` | `Observation` 与 `GraphObservationNode` 新增可选 `Title`/`BlobID`/`ExternalURL`/`MediaCategory`/`Timestamps`。 |
| `internal/blob/store.go` & `sniff.go` & `store_test.go` | `os.OpenRoot` 内容寻址存储、纯 Go SQLite 元数据、OOXML/MP4/WebM 真实魔数嗅探器与内存测试后端。 |
| `internal/server/session_cookie.go` & `handlers_events.go` & `handlers_blob.go` & `server.go` | `POST/DELETE /api/v1/auth/session`（只读 `HttpOnly; SameSite=Strict` Cookie）、`/api/v1/ws` 严校验同源 `Origin`（删 `InsecureSkipVerify`）、Blob 上传/元数据/`Range` 流式下载；测试 `blob_session_api_test.go`。 |
| `internal/cli/blob_cmd.go` & `server_cmd.go` & `root.go` & `blob_cmd_test.go` | `erya server` 自动挂载 BlobStore；注册 `erya blob upload|meta|download`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `TestSessionCookie_AuthorizesBrowserWSAndBlobRange_NotMutations`：调 `POST /api/v1/auth/session` 获 `HttpOnly; SameSite=Strict` Cookie -> 仅携该 Cookie（无自定义 Header！）成功连接同源 `/api/v1/ws` 并以 `Range: bytes=0-15` 获得 `206 Partial Content` 播放音频！
2. `TestBlob_OOXMLMP4PDFUploadMetaDownloadAndCLI`：真实上传 `.docx`（ZIP 含 `[Content_Types].xml`+`word/`）、MP4（`ftyp`）与 PDF 样本，验证魔数识别、去重存储与 `erya blob upload/meta/download` 全链路。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `TestBlob_OversizedOrInvalidRange_Returns413Or416`：超上限立即中断流式读取（无残留脏文件），越界 `Range` 返回 `416`。
2. `TestSession_DeleteInvalidatesCookieImmediately`：调用 `DELETE /api/v1/auth/session` 后，旧 Cookie 访问 `/api/v1/ws` 与 `/api/v1/blobs/{id}` 立即 `401`。

### 3.3 对抗性与安全边缘测试（`TestBlobSession_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `cswsh_cross_origin_ws_with_valid_cookie_rejected` | 携有效会话 Cookie 但带 `Origin: https://evil.example` 连接 `/api/v1/ws` | 严格拒绝升级（`403`），零事件泄漏 |
| `cookie_never_authenticates_mutating_endpoints` | 仅携有效会话 Cookie（无 `X-Erya-*` / `Bearer`）调 `POST /api/v1/spaces/mutations`、`POST /api/v1/entities/move`、`POST /api/v1/blobs` | 全部返回 `401 UNAUTHORIZED`（零 CSRF 攻击面！） |
| `xss_html_svg_spoofed_as_pdf_or_zip_blocked` | HTML/SVG 改后缀 `.pdf` 或恶意纯 ZIP（无 OOXML 结构）改后缀 `.docx` | 魔数与 OOXML 结构校验硬拒绝（`400`） |
| `filename_path_traversal_neutralized_via_openroot` | 上传文件名 `../../../../etc/passwd.pdf` | `os.OpenRoot` + `sha256` 命名，零越界写入，`gosec` 零告警 |
| `vault_fence_and_dedup_isolation_404` | `/vault` 与 `/public` 传同字节文件；无权 `user:bob` 用 `/vault` `blob_id` 调 `/blobs/{id}` 与 `/meta` | 一律 `404 NOT_FOUND`，强制 `nosniff` + `sandbox` CSP + `private, no-store` |

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/blob/... ./internal/server/... ./internal/cli/...` 全绿；
2. `go run ./scripts/check-go-quality.go` 全量通过（`gosec` 零告警）。
