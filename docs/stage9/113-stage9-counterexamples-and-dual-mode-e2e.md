# 切片 113：Stage 9 六大对抗反例（`CE-29`..`CE-34`）与单机/共享 `nib` 双模式全栈收官

> **所属阶段**：Stage 9 · Wave D（全栈反例验收与双模式等价证明）  
> **前置依赖**：切片 `103`–`106`、`106b`、`107`、`108`、`108b`、`109`、`110a`、`110b`、`111a`、`111b`、`112`（全部 14 个前置切片）  
> **工作量预算**：`C=3, B=2, L=0 (全新验收测试套件), S=3, G=2 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

建立 Stage 9 全栈对抗反例回归套件与单机内嵌 / `--nib-endpoint` 共享集群双模式等价验证套件（严格遵守 `package server_test` / `package ingest_test` 零循环依赖，以及 `AGENTS.md` §5 Tier 1 `-race` 零外部依赖确定性测试与 Tier 2 `//go:build integration` 真实双模式集成测试分层）：

1. **六大 CI 反例全栈回归（`internal/server/stage9_ingest_counterexamples_test.go`，`package server_test` · Tier 1 零真实 `daprd`/零外网/零真实 LLM，使用 `httptest.ResponseRecorder`/本地回环 + 确定性 mock Harness 与 `HostResolver`）**：
   - **`CE-29`（零凭据沙箱、`ERYA_*` 剥离、`0600 server.token`、委托白名单与防 SSRF）**：
     - **子断言 A（`server.token` 持久化与安全回退）**：在启用 `nib` 且**既未传 `--auth-token` 也未设 `ERYA_SERVER_AUTH_TOKEN`** 时，校验落盘并复用 `0600 <state-dir>/server.token`，本地 loopback 或显式 `--state-dir` CLI 自动鉴权成功（且指向非 loopback `--server` 未传 `--state-dir` 时绝不泄漏本地 Token）；
     - **子断言 B（Harness 子进程环境剥离）**：宿主注入 `ERYA_SERVER_AUTH_TOKEN`、`ERYA_NIB_TOKEN`、`DAPR_API_TOKEN`、`NIB_*`，断言经 `SanitizeHostBaseEnvWithPolicy` 启动的 Harness 测试子进程环境变量中零上述前缀，直调 `/api/v1/*` 必返 `401`；
     - **子断言 C（委托受限直通、SSRF 拦截与终态吊销）**：`erya_dlg_` 令牌调用 `POST /overlays/{id}/apply`、`POST /overlays/ingest` 或跨空间 `/blobs`/`/search`/`/wiki` 一律返回 `403 FORBIDDEN`；投递 `http://169.254.169.254/latest/meta-data/` 与 `http://127.0.0.1:8080/` 入口直接返回 `400 FORBIDDEN_EXTERNAL_URL`（零投递）；任务进入终态后原 `erya_dlg_` 令牌立即返 `401`；
   - **`CE-30`（中文 `SAME_AS` 防吞与免注册 `POSSIBLY_SAME` 零空壳入库）**：
     - 正式中文实体 `公司:星海` 与低字典序 `SurfaceOnly` 指代建 `SAME_AS`，断言推理与图谱均以 `公司:星海` 为主 ID；
     - 未决 `POSSIBLY_SAME` 在 `/graph-diff` 中，`$possibly_same` `overlayGraphEdge` 标 `is_candidate: true`，未注册 `overlayGraphNode` 标 `is_unregistered_mention: true`；带疑 `Apply` 合入并经 `SyncCatalogFootprint` 后 `CatalogState.EntityRegistry` 零空壳新增；
   - **`CE-31`（老词条末尾追加、`buildWikiPlan` 二次保存与附件防伪造）**：
     - 描图末尾追加多源不同数值/正反极性声明（各自独立 `ObsID`）与跨空间关系胶囊，断言 `strings.HasPrefix(after, before) == true`，`Apply` 合入后模拟人类通过 `PUT /api/v1/wiki/{id}` 二次追加一句话保存，断言 `200 OK` 零 `MISMATCHED_BINDING` / `MISSING_LINK_BINDING`；
     - 通过真实 HTTP multipart `POST /api/v1/blobs`（`CommitUploadStage`）上传伪装 `.pdf` 的 JS/HTML/SVG 仍被拒绝，合法 `.md`/`.txt` 正常绑定 `BlobID`；
   - **`CE-32`（本体近义词抑制、新关系必审挂钩与 `eval` 1 轮自修上限）**：
     - 提议新 `ItemTermDef` 时生成置顶警示与 `anchor_ref: "item:TERM_DEF:<name>"` 未解决留言；注入非法规则触发 `eval` 报错时，执行器经 `PUT /working`（含旧错键 `OverlayDelete`）+ `POST /checkpoint` 最多自修 1 轮生成 `v2`（总 Harness 调用 `<= 2` 次，全程零调用 `Apply`）；
   - **`CE-33`（`overlay_items_list` 跨空间脱敏与 MCP 返工 CAS 拦截）**：
     - 低权限读者调 `/items` 与 MCP `overlay_items_list` 零泄漏 `/vault` 私密实体 ID，且 **`total` 严格等于过滤脱敏后的可见条目数**（零通过 `total` 泄漏隐藏 `PeerLink` 数量）；
     - MCP 返工推进至 `v2` 后，旧版 `expected_overlay_rev=1` 调 `Apply` 必返回 `409 STALE_OVERLAY_REVISION`；
   - **`CE-34`（Worker `SIGKILL` 幂等恢复零孤儿描图）**：
     - 模拟 `CreateOverlay` 后崩溃中断，`Attempt 2` 凭确定性标题/说明与 `idempotency_key` 复用同一 `overlay_id` 完成 `PUT /working` → `POST /checkpoint` → `submit-review`，空间内仅存在 1 张描图纸且零 `409 IDEMPOTENCY_CONFLICT`。

2. **单机内嵌 vs 共享 `--nib-endpoint` 双模式等价集成套件（`internal/ingest/dual_mode_integration_test.go`，`package ingest_test` + `//go:build integration`）**：
   - 使用相同输入文档与确定性 mock Harness，分别在「单机唯一 `DaprActorHost` 内嵌模式（共享单 `actorStateStore: "true"` `statestore`）」与「外部共享 `--nib-endpoint` + `108b` `erya nib-executor` gRPC 插件模式」跑完投递 → 描图创建 → `submit-review` → `Apply` 闭环，断言最终生成的底图实体、声明、观察与 Wiki 正文 100% 语义等价。

**严禁触碰**：任何生产代码文件（本片为纯验收测试套件）。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/stage9_ingest_counterexamples_test.go` | 新增文件（`package server_test`）：`CE-29`..`CE-34` 六大 CI 反例全栈回归与 `TestStage9Ingest_Adversarial`。 |
| `internal/ingest/dual_mode_integration_test.go` | 新增文件（`package ingest_test` + `//go:build integration`）：单机单 `DaprActorHost` 内嵌模式 vs `--nib-endpoint` + `erya nib-executor` gRPC 插件共享模式等价验证。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD，统一 `TestStage9*` 命名）

### 3.1 主流程测试（Happy Path）
1. `TestStage9E2E_UploadMdCompileOverlayMCPReworkAndApply`：完整走通上传 `.md` 附件 → 投递编译 → 生成描图 `v1`（含老词条末尾追加与候选消歧）→ MCP `overlay_items_list` 检视并返工至 `v2` → Owner 审批 `Apply` → 人类普通 Wiki 二次编辑保存 100% 通过。
2. `TestStage9DualMode_EmbeddedVsRemoteNibParity`（`//go:build integration`）：单机单 `DaprActorHost` 内嵌模式与 `--nib-endpoint` + `erya nib-executor` 模式产出语义逐项比对一致。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `TestStage9SecurityMatrix_CE29_CE31_CE33`：集中断言 `CE-29`（`0600 server.token` / 零 `ERYA_*` / `401` / `erya_dlg_` 403 / SSRF `400` / 终态吊销）、`CE-31`（HTTP multipart 伪装 `.pdf` 拒绝）、`CE-33`（`/vault` 零泄漏、过滤后 `total` 不变量与 `409 STALE_OVERLAY_REVISION`）。

### 3.3 对抗性与边界测试（`TestStage9Ingest_Adversarial`）
- 覆盖 `CE-30`（中文 `公司:星海` 选主防吞 + 免注册零空壳入库）、`CE-32`（`item:TERM_DEF:<name>` 锚点、`v2` `OverlayDelete` 差量与 1 轮自修硬上限）、`CE-34`（崩溃重跑 `idempotency_key` 零孤儿描图与零 `409 IDEMPOTENCY_CONFLICT`）。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/server -run 'TestStage9'` 全绿。
2. `go test -tags=integration -run '^$' ./internal/ingest` 强制通过（验证 `//go:build integration` 双模式测试 100% 类型检查与编译通过）；具备 `daprd` 环境时额外执行 `go test -tags=integration -count=1 ./internal/ingest -run 'TestStage9DualMode'`。
3. `CGO_ENABLED=0 go build ./cmd/erya` 纯 Go 构建通过。
4. `go run ./scripts/check-go-quality.go` 全绿（含 `deadcode` 与 `hookspurity`）。
5. `cd web && npm run typecheck && npm run test && npm run build` 全绿。
