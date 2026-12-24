# 切片 075：REST、CLI、MCP 与 WebUI 四端统一 URI 接入与跨端向量对齐

> **所属阶段**：Stage 7 · Wave E（四端 URI 接入 · `URI-04`）  
> **前置依赖**：切片 `067`、`070`、`073`、`074`  
> **工作量预算**：`C=3, B=2, L=1 (handlers_wiki.go 1192 LOC + 新增独立 CLI/MCP/WebUI 文件), S=3, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

将 `072`–`074` 冻结的统一 URI 体系完整接入 REST、CLI、MCP 与 WebUI 四端，确保所有机器比较只认 `canonical_uri`、所有人类复制体验流畅直观：
1. **REST API 接入**：
   - 对象、草稿、清单与回放 JSON 响应统一附带只读派生字段 `canonical_uri`（极简权威）与 `display_uri`（带当前可读 slug）；
   - 新增 `GET /api/v1/resolve?uri=<erya-uri>` 解析端点（走 `074` 权限门禁）与 `GET /api/v1/entities/{id}/export.jsonld` 导出端点。
2. **CLI 接入（独立文件零冲突）**：
   - 新增 `erya resolve <erya-uri>` 与 `erya entity export-jsonld <id-or-uri>`，并允许现有 CLI 读/查子命令直接传入 `erya://` URI 自动归一化。
3. **MCP 接入（对齐 `067`/`068`）**：
   - `resources/list`、`resources/read` 与 `subscriptions/listen` 统一暴露 `erya://<ws_id>/objects/<entity_id>`、`spaces`、`manifests` 模板，并与 `068` 已直接采用的 `erya://<ws_id>/drafts/*` 保持完全一致（零无 `ws_id` 遗留别名）；所有 MCP Tool 入参同时兼容裸 `entity_id` 与规范 URI 并内部归一化为 `CanonicalRef`。
4. **WebUI 接入（共享 `testdata/uri_vectors.json`）**：
   - 新增轻量前端解析器 `web/src/utils/eryaUri.ts`，在 Vitest 中直接消费 `testdata/uri_vectors.json` 确保与 Go 解析 100% 同构；
   - 在 `new-01` 标题区保留面包屑（`OwnerSpacePath`）+ 一键复制 `display_uri` 按钮（同时提供 HTTPS 深链 `/objects/<entity_id>` 路由跳转）。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/handlers_wiki.go` | 透出 `canonical_uri`/`display_uri` 并挂载 `/api/v1/resolve` 与 `.jsonld` 路由（存量 1192 LOC）。 |
| `internal/cli/uri_cmd.go` | 新增文件：`erya resolve` 与 URI 归一化辅助（不触碰 `wiki_cmd.go`）。 |
| `internal/mcpserver/resources_uri.go` | 新增文件：MCP 统一 `erya://<ws_id>/*` 资源模板与 Tool 入参 URI 归一化。 |
| `web/src/utils/eryaUri.ts` | 新增文件：前端 `erya://` 解析/格式化与 `testdata/uri_vectors.json` 对齐测试。 |
| `internal/server/uri_e2e_test.go` | 新增文件：REST/CLI/MCP URI 一致性与权限边界测试。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `rest_cli_mcp_return_identical_canonical_and_display_uri`：同一对象经 REST、CLI、MCP 获取的 `canonical_uri` 与 `display_uri` 逐字节一致，且改名后旧 `display_uri` 在三端均正确命中。
2. `webui_parser_passes_shared_uri_vectors`：Vitest 加载 `testdata/uri_vectors.json` 全量通过。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `mcp_tool_rejects_foreign_workspace_uri`：向 MCP Tool 传入外部工作区 URI 返回明确错误，绝不静默当本地 ID 执行。

### 3.3 对抗性与边界测试（`TestFourSurfaceURI_Adversarial`）
- **缓存与比较归一化**：分别用带不同旧 slug 的 `display_uri` 发起 MCP/REST 请求，服务端统一按 `canonical_uri` 归并，零重复缓存键。

---

## 4. 验收门禁

1. `go test -race ./internal/server/... ./internal/cli/... ./internal/mcpserver/...` 全绿；
2. `cd web && npm run typecheck && npm run test` 全绿；
3. `go run ./scripts/check-go-quality.go` 全绿。
