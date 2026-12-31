# 切片 108：`erya.ingest.v1` `nib` 执行器、安全外链抓取与零凭据环境变量剥离

> **所属阶段**：Stage 9 · Wave B（`nib` 任务执行器与零凭据沙箱隔离；共享集群 gRPC 插件子命令已独立拆分至切片 `108b`）  
> **前置依赖**：切片 `105`、`106`、`106b`、`107`；**外部小前置**：在 `sofa` 仓库发布/消解 `sofa/go.mod:146` 的 `replace github.com/lonegunmanb/nib/sdk/go => ./nib/sdk/go` 后再在 `erya/go.mod` 引入 `github.com/lonegunmanb/sofa/nib`  
> **工作量预算**：`C=4, B=3, L=0 (纯新增 internal/ingest/{client,disambiguate,executor}.go + go.mod/AGENTS.md), S=4, G=0 => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

实现单机内嵌与共享 `nib` 集群共用同一套执行逻辑的 `erya.ingest.v1` `nib` 任务执行器、受控 REST 控制面客户端、Go 侧防 SSRF 外链抓取与零凭据 Harness 沙箱环境剥离（修复对抗审查 **F2、F4、F5、F8**）：

1. **修订 `AGENTS.md` 依赖边界与引入 `nib` 模块**：
   - 在 `AGENTS.md` §3 明确：继续严禁引用 `github.com/lonegunmanb/sofa/internal/...` 与 `github.com/lonegunmanb/sofa/cmd/...`，仅允许引用独立解耦的 `github.com/lonegunmanb/sofa/nib/...`；
   - 在 `go.mod` 引入 `github.com/lonegunmanb/sofa/nib`（`CGO_ENABLED=0` 纯 Go 零破坏）。

2. **受控 `erya` REST 控制面客户端与外链安全抓取（`internal/ingest/client.go`）**：
   - Worker 进程仅持 15 分钟有效期的空间级委托令牌 `X-Erya-Delegation-Token: erya_dlg_...` 与 `erya` 控制面通信（绝不接触主 `server.token`）；
   - **冻结只读与写入 REST 端点（对齐实仓 `handlers_*.go`）**：
     - 读取本地附件：`GET /api/v1/blobs/{blobID}`；
     - 上传外链抓回 `.md` 附件：`POST /api/v1/blobs`（multipart 表单字段：`space_path`、`title`、`file` 且文件名带 `.md` 后缀，对齐 `handlers_blob.go:88-115` 与 `103`）；
     - 读取目录与空间状态：`GET /api/v1/catalog`、`POST /api/v1/spaces/query`（`kind: "ONTOLOGY"` 与 `kind: "RAW_STATE"`，对齐 `handlers_space.go:654-662`）、`GET /api/v1/wiki/{entityID}`、`GET /api/v1/search?q=...&space=...&limit=...`（`q` 必填）；
     - 描图写链路：`POST /api/v1/overlays`（带 `idempotency_key`）、`DELETE /api/v1/overlays/{id}/working`、`PUT /api/v1/overlays/{id}/working`（原生接收 `[]domain.OverlayItemOp`）、`POST /api/v1/overlays/{id}/checkpoint`（带 `expected_overlay_rev`）、`PATCH /api/v1/overlays/{id}/description`（带 `expected_description_version`，依赖 `105` 放行委托 Agent 更新说明）、`GET /api/v1/overlays/{id}/comments`、`POST /api/v1/overlays/{id}/comments`、`POST /api/v1/overlays/{id}/eval`、`POST /api/v1/overlays/{id}/submit-review`；
   - **Go 侧直接执行防 SSRF 外链抓取（修复 SSRF 绕过风险）**：
     - 若输入含 `ExternalURL`，**严禁**将 URL 交给联网 Harness 自行抓取（Harness 不具备固定 IP `DialContext` 与 `Proxy: nil` 防护）；
     - 必须由 Go 执行器直接调用 `106b` 的 `ValidateExternalURL` + `NewSafeHTTPClient` 完成安全抓取与文本/字幕提取，落盘为 `.md` 经 `POST /api/v1/blobs` 入库获 `BlobID`，仅将已抓取纯文本传给 Harness 抽取。

3. **本体近义词抑制与实体预消歧上下文（`internal/ingest/disambiguate.go`）**：
   - 拉取目标空间完整 `EffectiveOntology`（`TermEntityKind` / `TermPredicate` / `RuleDef`）、既有实体摘要与经 `GET /api/v1/search` 命中的候选老词条正文（`BaseWikiSnapshot`）；
   - 组装发往 Harness 的结构化 Prompt，强制执行「先紧后松」语义近义词抑制（优先复用已有谓词与类型）与 `AMBIGUOUS_MENTION` 免注册判定。

4. **零凭据 Harness 沙箱、幂等恢复与最多 1 轮 `eval` 自修闭环（`internal/ingest/executor.go`）**：
   - 注册 `nib` 执行器名 **`erya.ingest.v1`**（实现 `nib` `TaskExecutor` 接口）；
   - **严格零凭据沙箱环境剥离（`CE-29`）**：
     - 启动 Harness 子进程前，必须先调用 **`github.com/lonegunmanb/sofa/nib/sandbox/runtime.SanitizeHostBaseEnvWithPolicy(os.Environ(), extraKeys, extraPrefixes)`** 预清洗宿主环境：
       - `extraKeys`：`GITHUB_TOKEN`、`GOOGLE_APPLICATION_CREDENTIALS`、`KUBECONFIG`；
       - `extraPrefixes`：`ERYA_`、`DAPR_`、`NIB_`、`AWS_`、`PG`、`AZURE_`、`OPENAI_`、`ANTHROPIC_`；
     - 将清洗后的切片作为 `baseEnv` 传入 `nib/harness/runtime.NewHostSubprocessOpener`（模型调用凭据仅经 `nib` `LLMProxy` 或任务级受控 `harness.env_refs` 注入），确保 Harness 子进程零 `ERYA_*` / `DAPR_*` 变量，直调本机 `/api/v1/*` 必返 `401`；
   - **防 `409 IDEMPOTENCY_CONFLICT` 与全状态 `SIGKILL` 幂等恢复（`CE-34`）**：
     - 调用 `POST /api/v1/overlays` 时，`title` 与初始 `description_markdown` **必须由 `IngestTaskSpec` 确定性派生**（严禁传入 LLM 生成的非确定性 `SummaryMarkdown`），避免 `Attempt 2` 触发 `106` 的 `409 IDEMPOTENCY_CONFLICT`；待编译完成后再通过 `PATCH /api/v1/overlays/{id}/description` 写入编译后的 `SummaryMarkdown`；
     - 若 `POST /api/v1/overlays` 返回 `200 OK`（复用已有描图），按当前状态精确分流：
       - `PENDING_REVIEW` / `APPLIED`（上次死于 `submit-review` 之后）→ 立即幂等返回 `Succeeded`（零重写、零重复提交）；
       - `DISCARDED` → fail-closed 报错终止（绝不新建第二张描图）；
       - `DRAFT` 且 `HasWorkingChanges == true` → 先调 `DELETE /api/v1/overlays/{id}/working` 清空残留暂存；
       - `DRAFT` 且 `CurrentRev > 0` → 后续 `checkpoint` 携带 `expected_overlay_rev: detail.CurrentRev`（而非 `0`），追加留言前先查 `GET /api/v1/overlays/{id}/comments` 按 `(anchor_ref, body)` 去重；
   - **原子 `v1` 分块暂存与 `v2` 差量删改自修闭环（`CE-32`）**：
     - 分块写入 `PUT /api/v1/overlays/{id}/working`（每块严格遵守 `< 4 MiB` 与有序依赖：`ItemTermDef`/`ItemRuleDef` → `ItemEntityReg` → `ItemObservation`/`ItemMention`/`ItemMentionLink` → `ItemClaim`/`ItemPeerLinkPropose` → `ItemWikiDoc`），全部暂存完成后**单次**调用 `POST /api/v1/overlays/{id}/checkpoint` 生成原子初版 `v1`；
     - 调用 `POST /api/v1/overlays/{id}/eval` 自检：当且仅当 `len(resp.StaticDiagnostics) > 0` 或返回 HTTP 4xx 诊断失败时（纯 `Warnings` 不触发返工），将诊断反馈给 Harness **最多自修 1 轮**：
       - 对新编译的 `v2` `Ops` 与 `v1` 的 `ItemKey` 集合做差集，为被移除或替换的旧键显式生成 `domain.OverlayItemOp{Kind: domain.OverlayDelete, ItemKey: ...}`，经 `DELETE /working` → `PUT /working`（含 `OverlayDelete` + 新 `OverlayUpsert`）→ `POST /checkpoint`（`expected_overlay_rev: v1Rev`）生成 `v2`；
       - 若第 2 次 `eval` 仍失败，通过 `PATCH /description` 在描图说明记录失败诊断并以明确错误结束任务（绝不触发第 3 次 Harness 调用）；
     - 自检通过后调用 `POST /api/v1/overlays/{id}/submit-review` 提交待审并退出（**绝不调用 `Apply`**）。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/server/*`、`internal/cli/*`（CLI 插件子命令归属 `108b`）、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `AGENTS.md` | 更新 §3 零耦合规则：允许引用独立 `sofa/nib/...`，继续禁止 `sofa/internal` 与 `sofa/cmd`。 |
| `go.mod` / `go.sum` | 引入 `github.com/lonegunmanb/sofa/nib` 依赖。 |
| `internal/ingest/client.go` | 新增文件：基于 `erya_dlg_` 的受控 REST 客户端与 Go 侧 `106b.NewSafeHTTPClient` 外链抓取入库。 |
| `internal/ingest/disambiguate.go` | 新增文件：目标空间本体全量拉取、候选老词条检索与近义词抑制 Prompt 上下文组装。 |
| `internal/ingest/executor.go` | 新增文件：`erya.ingest.v1` `TaskExecutor`、`SanitizeHostBaseEnvWithPolicy` 环境剥离、全状态幂等恢复与 `v1`/`v2` 差量删改 `eval` 闭环。 |
| `internal/ingest/executor_test.go` | 新增文件：mock Harness 与 mock 控制面测试（外链 Go 侧 SSRF、环境剥离、全状态 `SIGKILL` 恢复、`v2` 差量删除旧错项、1 轮自修上限与 `TestIngestExecutor_Adversarial`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `executor_compiles_doc_creates_idempotent_overlay_evals_and_submits_review`：mock Harness 返回合法 `ExtractionIR`，验证执行器依次拉取只读本体/检索 → 确定性标题/说明调 `POST /overlays(idempotency_key)` → 有序分块 `PUT /working` + 单次 `POST /checkpoint` 得 `v1` → `PATCH /description` → `POST /comments` → `POST /eval` → `POST /submit-review`，全程零调用 `Apply`。
2. `executor_fetches_external_url_via_safe_http_client_and_uploads_md_blob`：外链由 Go 侧 `106b.NewSafeHTTPClient` 抓取并经 `POST /api/v1/blobs` 上传 `.md`，Harness 仅接收抓取文本，不直接访问外链。
3. `executor_retries_once_on_eval_failure_with_v2_delete_diff_then_submits`（`CE-32`）：`v1` 含非法 `ItemRuleDef` 导致 `eval` 返回 `StaticDiagnostics`，执行器触发恰好 1 轮自修，为旧错键生成 `OverlayDelete` 并提交 `v2`，第 2 次 `eval` 通过后 `submit-review`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `executor_stops_after_max_one_repair_round_on_persistent_eval_error`（`CE-32`）：连续 2 次 `eval` 均报错时立即终止（绝不触发第 3 次 Harness 调用），并通过 `PATCH /description` 记录失败摘要。
2. `executor_strips_erya_and_dapr_env_vars_from_harness_subprocess`（`CE-29`）：宿主设置 `ERYA_SERVER_AUTH_TOKEN`、`ERYA_NIB_TOKEN`、`DAPR_API_TOKEN`、`AWS_SECRET_ACCESS_KEY`、`GITHUB_TOKEN`，通过真实轻量测试子进程打印 `os.Environ()`，断言子进程环境零上述敏感变量。
3. `executor_fails_closed_on_discarded_idempotent_overlay`：`Attempt 2` 复用返回 `DISCARDED` 状态时直接 fail-closed 报错，不新建描图。

### 3.3 对抗性与边界测试（`TestIngestExecutor_Adversarial`）
- **全状态 `SIGKILL` 幂等恢复（`CE-34`）**：分别覆盖 `SIGKILL` 发生在 (a) `POST /overlays` 后、`PUT /working` 途中（`HasWorkingChanges=true` → 清空重写）、(b) `v1` 已落盘（`CurrentRev=1` → 携带 `expected_overlay_rev=1` 且留言去重）、(c) `submit-review` 之后（`PENDING_REVIEW` → 直接幂等返回 `Succeeded`），且 `Attempt 2` 零 `409 IDEMPOTENCY_CONFLICT`；
- **执行器绝不调用 `Apply`**：断言即使目标空间为 `AUTOPILOT`，执行器也仅 `submit-review` 待审，零 `POST /apply` 请求。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/ingest/... -run TestIngestExecutor` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿（含 `CGO_ENABLED=0` 构建）。
