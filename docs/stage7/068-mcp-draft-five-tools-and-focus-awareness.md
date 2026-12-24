# 切片 068：MCP 草稿五工具闭环与瞬态 Awareness 焦点快照（`focus_ref`）

> **所属阶段**：Stage 7 · Wave D（MCP 草稿人机协同）  
> **前置依赖**：切片 `065`、`067`、`072`（轻量复用 L1 `uri.go` 生成带 `<ws_id>` 的规范草稿 URI，零过渡返工）  
> **工作量预算**：`C=3, B=2, L=0 (event_hub.go 288 LOC), S=2, G=0 => SWU=7`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在 `internal/server` 与 `internal/mcpserver` 中落地第 11.4–11.5 节定稿的瞬态 Awareness 焦点快照与五个正交 MCP 草稿工具，使任何外部第三方 Agent 无需任何 GUI 聊天框即可与人类“指哪打哪”地协同编辑全部词条草稿：
1. **内存态 `AwarenessHub` 与不可变 `focus_ref` 快照**：
   - 在 `internal/server` 新增纯内存 `AwarenessHub`（不落库、不进 L2 `EventJournalActor`，超时自动过期）；
   - 接收浏览器经 `/api/v1/ws` 上报的瞬态焦点 `{editor_session_id, draft_id, draft_rev, cursor_utf16, selection_utf16, focused_target, has_unsynced_local_edits}`；
   - 按 `editor_session_id` 区分多页签；读取时生成不可变焦点快照 `focus_ref`（冻结 `draft_id`、`draft_rev`、`target{kind, id, fingerprint}`）；若选区包含未同步本地输入，显式标记 `editable: false, reason: "UNSYNCED_LOCAL_INPUT"`。
2. **五个正交 MCP Tools（纯 Tools 客户端独立闭环）与明确错误码（补齐 P1 契约）**：
   - `erya_draft_list`：列出委托凭据可见草稿并按 `human_awareness.online` 置顶（严格遵守单草稿零泄漏）；
   - `erya_draft_get`：返回正文、原语大纲与指纹、四轴 `diagnostics[]`、`publishable` 与冻结 `focus_ref` 快照；
   - `erya_draft_patch`：透传 `065` 的 `operation_id` + 四条件原语补丁接口，支持可选传 `focus_ref` 自动校验目标一致性；明确定义三类结构化错误码：
     * `409 FOCUS_REF_STALE`（`focus_ref` 已过期或所属 `editor_session_id` 已失效）；
     * `409 FOCUS_TARGET_DRIFTED`（`focus_ref` 冻结的目标原语在权威草稿中已被修改、删除或套入围栏）；
     * `409 FOCUS_UNSYNCED_LOCAL_INPUT`（试图直接操作标记为包含未同步本地输入的 `focus_ref`）；
   - `erya_draft_put`：严格 `expected_rev` 全文写入；
   - `erya_wiki_publish_draft`：独立授权的双版本 CAS 发布入口。
3. **MCP Resources 与 `subscriptions/listen` 桥接**：暴露 `erya://<ws_id>/drafts/active` 与 `erya://<ws_id>/drafts/{draft_id}`，将授权范围内的 `draft_updated` 桥接为 `notifications/resources/updated`。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/awareness_hub.go` | 新增文件：内存态 `AwarenessHub`、多页签追踪与不可变 `focus_ref` 快照管理。 |
| `internal/server/event_hub.go` | 接入客户端 WS 上行 `awareness_update` 帧并做授权校验（存量 288 LOC）。 |
| `internal/mcpserver/tools_draft.go` | 新增文件：五个正交草稿/发布 MCP Tools 实现与 `FOCUS_*` 错误码映射。 |
| `internal/mcpserver/resources_draft.go` | 新增文件：`erya://<ws_id>/drafts/*` 资源与 `subscriptions/listen` 通知桥接。 |
| `internal/mcpserver/draft_mcp_test.go` | 新增文件：五工具闭环、`focus_ref` 错误码与 `TestDraftMCP_Adversarial` 对抗测试。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `headless_agent_patches_without_focus_ref_when_browser_closed`：浏览器完全关闭（零活跃 `editor_session_id`）时，受托 Agent 不传 `focus_ref`，仅凭明确原语目标、`base_rev`、原语指纹与区间历史校验安全打补丁；
2. `agent_reads_focus_ref_and_patches_selected_transition`：模拟人类在 `tab_01` 选中 `transition:complete_viewing` -> Agent 调 `erya_draft_get` 拿到 `focus_ref` -> 调 `erya_draft_patch` 精确追加 `#match:customer,property` -> 返回新 `rev` 与零诊断错误。
3. `tools_only_client_completes_full_draft_workflow`：不开启任何订阅，仅用 `list -> get -> patch -> publish` 完成全流程。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `user_switches_selection_after_focus_ref_issued_does_not_edit_wrong_target`（`CE-18`）：`focus_ref` 锁定“完成带看”后人类切选“签约失败”，Agent 随后提交仍精确作用于“完成带看”（若目标已被改则返回 `409 FOCUS_TARGET_DRIFTED`），绝不误改“签约失败”。
2. `unsynced_or_expired_focus_ref_returns_structured_409`：分别验证 `409 FOCUS_UNSYNCED_LOCAL_INPUT` 与 `409 FOCUS_REF_STALE`。

### 3.3 对抗性与边界测试（`TestDraftMCP_Adversarial`）
- **单草稿凭据隔离**：`erya_draft_list` 与 `erya://<ws_id>/drafts/active` 均严格裁剪，零泄漏其他草稿与跨页签焦点；
- **多页签共存**：同一用户打开 `tab_01` 与 `tab_02` 编辑不同草稿，`focus_ref` 准确绑定各自 `editor_session_id`。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
