# 阶段九（Stage 9）开发总纲：文档与外链知识编译（接入 `nib` 双模式底座 + Stage 8 描图纸审批 · `103`–`113`）

> **前提假设与面向开发 Agent 的强制阅读说明**：
> **假设 Stage 8（`086`–`102`，含 Waves A–C 后端与 Wave D 前端四屏）已全线完工**（当前主干基线 `main@d33988c` 已合入 `086`–`095`）。本总纲严格遵循 `.specify/memory/constitution.md`（`v0.1.0`）、[docs/architecture-contract.md](../architecture-contract.md) 与 `.agents/skills/slice-sizing`（**单片硬上限 `SWU <= 12`，本阶段全部 15 个切片均按实测总行数核算并严格控制在 `SWU <= 12`**）。
>
> **范围说明**：Stage 9 将 `erya` 升级为支持**本地文档（PDF/TXT/Markdown/音频/视频等）与外部链接（网页/YouTube 等）自动化知识编译**的端到端系统——所有抽取结果先落入 Stage 8 空间级版本化描图纸（Overlay），经受控消歧、本体防近义词校验与 `eval` 1 轮自检后提审，再由人类 Owner 在 WebUI 审批合入底图；异步编排与沙箱执行底座复用独立抽取出的 `github.com/lonegunmanb/sofa/nib`（同时支持**单机合并单 `DaprActorHost` 内嵌模式**与**`--nib-endpoint` 外部共享集群模式**）。
>
> **铁律**：任意单个切片完成后，全仓库必须 100% 编译通过并通过 **`go run ./scripts/check-go-quality.go`**（含 `web/` 变更的切片 `112` 同步通过 `cd web && npm run typecheck && npm run test && npm run build`）；全程坚持 `CGO_ENABLED=0` 纯 Go 构建，继续严禁引用 `sofa/internal` 与 `sofa/cmd`（仅允许引用独立 `github.com/lonegunmanb/sofa/nib/...`）。

---

## 1. Stage 9 八项核心架构决策与红线

1. **老词条末尾追加与 `buildWikiPlan` 往返兼容铁律（修复 F1）**：
   - 触及底图既有词条时，**原有 Markdown 正文段落一字不改**，仅在 `OverlayWikiDoc.ContentMarkdown` 末尾自动追加「新来源补充」小节；
   - 追加胶囊严格遵循 `internal/collab/grammar.go:172-250` 冒号语法（`[[<head>#clm:<ClaimID>@obs:<ObsID>|...]]`、`[[rel:<Pred><Dir><TargetID>#clm:<ClaimID>#lnk:<LinkID>@obs:<ObsID>|...]]`），且 `ItemClaim.ArgMentionIDs` **必须直接填入正式 `EntityID`**（严禁填临时 `ScopedMention.ID`，避免人类下次在百科编辑器保存时触发 `wiki_sync.go:1022` `MISMATCHED_BINDING`）；跨空间正向关系必须配对生成 `ItemPeerLinkPropose` 并回填 `#lnk:<LinkID>`；
   - 不同信源的矛盾陈述或不同数值各自绑定独立 `ObsID` 的 `Claim` 并存。
2. **同名/简称消歧走免注册 `ScopedMention(SurfaceOnly: true)` + `POSSIBLY_SAME`（修复 F2、F3）**：
   - 在 `ScopedMention` 新增 `SurfaceOnly bool`（`json:"surface_only,omitempty"`），`ResolveCanonicalMentions` 组内优先选 `SurfaceOnly == false` 的最小字典序 ID（防中文正式 `EntityID` 如 `公司:星海` 被低字典序 ASCII 临时 ID 吞并），零签名改动；
   - 拿不准归属的同名/简称指代**不建 `ItemEntityReg`**，仅写 `ItemMention(SurfaceOnly: true)` + `ItemMentionLink(MentionPossiblySame)` 连向相似老词条并挂未解决 `review_comment`；`overlay_graph_diff.go` 透传 `IsCandidate` 并将当前空间可读的未注册 `ScopedMention` 投影为 `is_unregistered_mention: true` 候选节点，带疑入库零空壳污染 `EntityRegistry`。
3. **受控本体演进（先紧后松 + 必审提议）**：
   - 执行器先拉取目标空间 `EffectiveOntology` 全量比对，严禁造近义词谓词或重复分类；仅当完全无法表达时允许提议 `ItemTermDef` / `ItemRuleDef`，并在描图顶部说明置顶标红 + 自动挂未解决必审留言。
4. **单篇与专题批次双粒度 + 空间级 `idempotency_key` 幂等复用（修复 F9）**：
   - 单篇/单外链默认 1 张独立 `Overlay`，专题批次合并写入同 1 张 `Overlay`（每份材料独立 `Observation`）；
   - `CreateOverlay` 引入 `(space_path, idempotency_key)` 唯一幂等复用（如 `ingest:<task_id>`），确保 `nib` Worker 崩溃重跑零孤儿描图纸。
5. **审批防手滑门禁（置顶高亮 + 弹窗二次确认，允许带疑入库）**：
   - 描图顶部说明与审批页置顶标红未解决疑问计数；存在未解决留言或 `POSSIBLY_SAME` 候选虚线时，点「批准并 Apply」弹出二次确认框，知情确认后允许带候选虚线合入底图。
6. **初版抽取与审批期返工职责切分（修复 F5）**：
   - `nib` 执行器单向编译初版 `v1`（经 `090` 内存 `eval` 自检，最多自修 1 轮生成 `v2`）并 `submit-review` 后退出；
   - 审批期返工由人类在 WebUI 或交互式 Agent 经 MCP（含新增脱敏 `overlay_items_list` 与 `draft:write` 说明更新）追加新版本。
7. **原文附件与外链时间戳统一溯源（修复 F4）**：
   - 原始文档统一入 `internal/blob` 绑定 `Observation.BlobID`；`.txt`/`.md`/`.markdown` 采用**显式扩展名门控 + 主动标记黑名单**（拒绝 NUL/控制字符及 `<!doctype html`/`<html`/`<svg`/`<script`/`<?xml`，下载强制 `attachment` + `nosniff`），保障存量防伪造测试 100% 零回归；
   - 外链/YouTube 由 Go 执行器直接经 `106b.NewSafeHTTPClient`（固定 IP `DialContext` + `Proxy: nil` + 5 跳防 SSRF）抓正文/字幕存为 `.md` 附件（仅将抓取纯文本交予 Harness，防止子进程绕过 SSRF 守卫），并填充 `Observation.ExternalURL` 与 `Observation.Timestamps`（`[]domain.MediaTimestamp`）。
8. **单 `DaprActorHost` 合并 + 双模式 `nib` + `server.token` / `erya_dlg_` 零凭据沙箱（修复 F6、F7、F8）**：
   - 单机模式复用唯一 `DaprActorHost` 共享全局 `statestore`（遵守 Dapr 单 `actorStateStore: "true"` 不变量）并挂载 `nib` 非 Actor KV/PubSub 组件与三大 Actor（`TaskActor`/`ProcessRegistryActor`/`DependencyGateActor`；`--in-memory` 无 `--nib-endpoint` 拒绝启用内嵌 `nib`）；共享集群模式经 `--nib-endpoint` + `ERYA_NIB_TOKEN` 投递 `Owner.Namespace="erya"`、`Executor="erya.ingest.v1"`；
   - 未传 `--auth-token` 时自动生成/复用 `0600` `<state-dir>/server.token`（本地 CLI 自动读取，不写环境变量）；Worker 仅持 15 分钟短期 `erya_dlg_` 委托令牌（任务终态立即 `RevokeDelegation`）；Harness 子进程强制 `SanitizeHostBaseEnvWithPolicy` 剥离 `ERYA_*`、`DAPR_*`、`AWS_*`、`PG*`。

---

## 2. 六大新增 CI 反例（`CE-29`..`CE-34`）与验收映射

| 反例 ID | 名称 | 核心验收要求 | 落地与验证切片 |
| :---: | :--- | :--- | :---: |
| **`CE-29`** | 联网沙箱零凭据、`ERYA_*` 剥离与 `server.token` 防越权 | 自动落盘 `0600` `server.token` 且人类 CLI 可鉴权；Harness 子进程零 `ERYA_*`、直调 `/api/v1/*` 必返 `401`；私网/`169.254.169.254` 外链 `400` 拦截；任务终态 `erya_dlg_` 立即失效 | `106b`, `108`, `110a`, `110b`, `113` |
| **`CE-30`** | 中文/低字典序 `SAME_AS` 防吞与免注册 `POSSIBLY_SAME` 零空壳入库 | 中文正式 `EntityID`（如 `公司:星海`）与低字典序 `SurfaceOnly` 建 `SAME_AS` 仍保留 `公司:星海` 为主 ID；未决 `POSSIBLY_SAME` 在 `graph-diff` 标 `is_candidate=true`，带疑批准入库后 `EntityRegistry` 零空壳 | `103`, `104`, `107`, `113` |
| **`CE-31`** | 老词条末尾胶囊追加、`buildWikiPlan` 二次保存与附件防伪造 | 描图末尾追加并 `Apply` 后，人类普通 Wiki 二次保存通过 `buildWikiPlan` 零 `MISMATCHED_BINDING`；伪装 `.pdf` 的 JS/HTML/SVG 仍被 `BlobStore` 拒绝，合法 `.md`/`.txt` 正常绑定 `BlobID` | `103`, `107`, `113` |
| **`CE-32`** | 本体近义词抑制、新关系必审挂钩与 `eval` 1 轮自检闭环 | 提议 `ItemTermDef` 时同步生成置顶风险摘要与未解决锚点留言；注入非法规则触发 `eval` 报错时最多自修 1 轮生成 `v2` 或失败退回 | `107`, `108`, `113` |
| **`CE-33`** | `overlay_items_list` 跨空间脱敏、MCP 返工与审批二次确认 | 低权限读者调 `overlay_items_list` 零泄漏 `/vault` 私密 ID；MCP 返工推至 `v2` 后旧版批准被 `409 STALE_OVERLAY_REVISION` 拦下；含未决留言/候选虚线时前端必弹二次确认框 | `105`, `112`, `113` |
| **`CE-34`** | Worker `SIGKILL` 幂等恢复与单机/共享 `nib` 双模式等价 | `CreateOverlay` 后 `SIGKILL`，`Attempt 2` 凭 `idempotency_key` 复用同一 `overlay_id` 零孤儿描图；单机单 `DaprActorHost` 与 `--nib-endpoint` 产出 100% 等价 | `106`, `109`, `110b`, `111a`, `113` |

---

## 3. 四波次 15 切片依赖图与实测 SWU 审计表（每片实测 `SWU <= 12`）

```mermaid
flowchart LR
    subgraph WaveA["Wave A: 纯净仓前置底座 (103-106 · 零外部依赖)"]
        S103["103: 扩展名门控纯文本嗅探 + SurfaceOnly 选主防吞"]
        S104["104: graph-diff IsCandidate 透传 + 免注册候选节点"]
        S105["105: overlay_items 脱敏只读 API/MCP + 委托说明门禁"]
        S106["106: CreateOverlay 空间幂等键与旧库迁移"]
        S106b["106b: 外链防 SSRF 守卫与防 Rebinding 客户端"]
    end
    subgraph WaveB["Wave B: 编译内核与 nib 执行器 (107-108b)"]
        S107["107: L1 抽取 IR Schema + 胶囊往返安全编译器"]
        S108["108: erya.ingest.v1 执行器 + 安全外链抓取 + 环境剥离"]
        S108b["108b: 共享集群 erya nib-executor gRPC 插件宿主"]
        S103 --> S107
        S104 --> S107
        S105 --> S108
        S106 --> S108
        S106b --> S108
        S107 --> S108
        S108 --> S108b
    end
    subgraph WaveC["Wave C: 单 DaprHost 合并、双模式调度与四端入口 (109-111b)"]
        S109["109: 单机 DaprActorHost 合并挂载 nib 组件与三大 Actor"]
        S110a["110a: 0600 server.token + erya_dlg_ 受限 REST 直通"]
        S110b["110b: erya server 双模式 nib 调度 + AgentCeiling + 终态吊销"]
        S111a["111a: L3 REST /overlays/ingest* + server_cmd.go 装配"]
        S111b["111b: CLI erya overlay ingest* + MCP overlay_ingest_*"]
        S108 --> S109
        S105 --> S110a
        S109 --> S110a
        S109 --> S110b
        S110a --> S110b
        S110b --> S111a
        S106b --> S111a
        S111a --> S111b
    end
    subgraph WaveD["Wave D: WebUI 导入/二次确认与全栈反例收官 (112-113)"]
        S112["112: WebUI 文档/外链导入弹窗 + 未决疑问二次确认框"]
        S113["113: 六大 CI 反例 (CE-29..34) 与双模式全栈收官"]
        S108b --> S113
        S111a --> S112
        S111b --> S113
        S112 --> S113
    end
```

| 波次 | 分片 | C | B | L | S | G | SWU | 等级 | 实测存量总行数依据与核心验收闭环 |
| :---: | :---: | :-: | :-: | :-: | :-: | :-: | :-: | :---: | :--- |
| **A** | **`103`** | 3 | 1 | 3 | 4 | 0 | **11** | M | `sniff.go`(373)+`store.go`(511)+`stage.go`(138)+`contracts.go`(68)+`evidence.go`(369)+`ledger.go`(512)+`mentions.go`(320)=2291；流式纯文本嗅探 + `SurfaceOnly` 选主 |
| **A** | **`104`** | 4 | 1 | 3 | 4 | 0 | **12** | M | `overlay_graph_diff.go`(1490)+`adjacency.go`(707)=2197；`IsCandidate` 增/撤透传、免注册候选节点与零空壳足迹守卫 |
| **A** | **`105`** | 4 | 2 | 1 | 4 | 0 | **11** | M | `handlers_overlay.go`(588)+`overlay_service.go`(632)+`tools_overlay_views.go`(211)=1431+新增 `overlay_items.go`；全量脱敏与防提权说明更新 |
| **A** | **`106`** | 3 | 2 | 3 | 3 | 0 | **11** | M | `overlay_types.go`(257)+`store.go`(1288)+`overlay_store*.go`(635)+`overlay_service.go`(632)+`handlers_overlay.go`(588)=3400；空间幂等键与旧库迁移 |
| **A** | **`106b`** | 2 | 1 | 0 | 3 | 0 | **6** | S | 纯新增 `internal/ingest/url_guard.go`；全 RFC 非公网/NAT64 拦截、`Proxy: nil` 与防 DNS Rebinding/重定向客户端 |
| **B** | **`107`** | 4 | 2 | 0 | 4 | 0 | **10** | M | 纯新增 `internal/ingest/{spec,ir_schema,compiler,wiki_append}.go`；IR 契约与 `buildWikiPlan` 往返安全胶囊编译 |
| **B** | **`108`** | 4 | 3 | 0 | 4 | 0 | **11** | M | 纯新增 `ingest/{client,disambiguate,executor}.go` + `go.mod`/`AGENTS.md`；Go 侧安全外链抓取、环境剥离与 `v1`/`v2` 差量自修 |
| **B** | **`108b`** | 2 | 2 | 0 | 3 | 0 | **7** | S | `cli/root.go`(340)+新增 `nib_executor_cmd.go`；`nibexecutorv1.ExecutorPluginServer` gRPC 插件宿主 |
| **C** | **`109`** | 2 | 2 | 1 | 3 | 2 | **10** | M | `daprhost/components.go`(301)+`actorhost/dapr_host.go`(821)=1122；单机唯一 `DaprActorHost` 合并挂载 `nib` 三大 Actor |
| **C** | **`110a`** | 3 | 2 | 3 | 4 | 0 | **12** | M | `server_auth.go`(53)+`config.go`(281)+`root.go`(340)+`auth.go`(205)+`server.go`(837)+`handlers_blob.go`(576)=2292；`0600 server.token`、显式白名单与全路由 `SpacePrefix` 隔离 |
| **C** | **`110b`** | 3 | 3 | 1 | 2 | 2 | **11** | M | `server_cmd.go`(911)+新增 `dispatcher.go`；双模式 `nib` 调度、`agent:erya-ingest` `AgentCeiling` 引导与 `TerminalNotifier`/`WaitTask` 终态吊销 |
| **C** | **`111a`** | 2 | 2 | 3 | 3 | 0 | **10** | M | `server.go`(837)+`server_cmd.go`(911)=1748+新增 `handlers_ingest.go`；REST 投递、防跨空间附件/IDOR/委托递归与装配 |
| **C** | **`111b`** | 2 | 2 | 1 | 2 | 0 | **7** | S | `overlay_cmd.go`(369)+`mcpserver/server.go`(180)=549+新增 `overlay_ingest_cmd.go`/`tools_ingest.go`；CLI 与 MCP 透传 |
| **D** | **`112`** | 3 | 2 | 1 | 3 | 0 | **9** | M | `SpaceOverlaysPane.vue`+`OverlayReviewDetailPane.vue`(~800 LOC)+新增 `OverlayIngestModal.vue`；导入弹窗与未决疑问二次确认框 |
| **D** | **`113`** | 3 | 2 | 0 | 3 | 2 | **10** | M | 纯新增 `stage9_ingest_counterexamples_test.go` + `dual_mode_integration_test.go`；`CE-29`..`CE-34` 与双模式全栈收官 |
