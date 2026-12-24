# 切片 064：`internal/collab` 三类生命周期存储、UTF-16 线性定序与四条件原语补丁内核

> **所属阶段**：Stage 7 · Wave C（纯 Go 协同草稿存储与补丁引擎）  
> **前置依赖**：切片 `059`、`063`  
> **工作量预算**：`C=3, B=2, L=1 (store.go 934 LOC), S=3, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在纯 Go `internal/collab` 中落实第 11.2–11.3 节定稿的协同草稿存储与补丁内核（零 CGo、零隐藏 UUID）：
1. **三类数据独立生命周期（SQLite 单事务原子落库）**：
   - **权威 Markdown（`user_drafts`）**：新增唯一 `draft_id`（`drf_<12hex>`，保留 `(owner_user_id, entity_id)` 唯一约束）、`draft_rev`、不可变 `owner_user_id`、`last_editor_principal`、`delegation_id`，彻底废止 `store.go:903-916` 无条件覆盖；
   - **增量历史（`draft_deltas` 有界环形日志表）**：保存最近 $N$ 步（默认 256 步）的 UTF-16 `SpanChange{From, To, Insert}`；超窗查询明确返回 `ErrHistoryPruned`（供上层映射 `410 HISTORY_PRUNED`）；
   - **操作幂等回执（`draft_idempotency_receipts`）**：采用独立于环形增量日志的保留策略（如 24h TTL / 独立上限），保证 ACK 丢失且历史被裁剪后仍可核实 `operation_id` 是否已执行；同 `operation_id` 同载荷返回首次回执，同 ID 异载荷返回 `ErrIdempotencyConflict`。
2. **统一 UTF-16 坐标系与中心线性定序**：
   - 协议严格采用 **UTF-16 code unit**、左闭右开 `[from, to)` 与统一 `\n` 换行，提供 Go UTF-8 <-> UTF-16 安全边界校验（拒绝切穿代理对）与增量应用函数；
   - 浏览器增量提交基于 `expected_rev` 严格线性定序（过期返回缺失增量供 `@codemirror/collab` 客户端 `rebaseUpdates`，历史缺失返回 `ErrHistoryPruned`）。
3. **语义原语补丁与 `replace_hunk` 完整门禁（落实 11.3）**：
   - 支持原语级 `create_primitive` / `replace_primitive` / `delete_primitive`（首版不提供 `upsert_primitive`）及正文块 `replace_hunk(old_text, new_text)`，同一批 `operations[]` 基于同一快照全成功或全失败，并在提交时同步产出非阻塞四轴 `diagnostics[]` 与 `publishable`；
   - **原语补丁四条件放行门禁**（任一不满足即 fail-closed 返回冲突要求重读）：① `base_rev -> current_rev` 增量历史完整；② 目标原语区间经逐版本坐标映射未被服务端已观测修订触碰；③ 内容指纹匹配 `expected_fingerprint`；④ 最新解析 AST 中目标原语仍唯一、合法且语义作用域未变（防外套 Markdown 代码围栏降级为展示代码）；
   - **`replace_hunk` 门禁边界**：同样要求 `base_rev -> current_rev` 增量历史完整，且 `old_text` 在最新文本中**严格唯一匹配**（0 处返回 `TARGET_NOT_FOUND`，>=2 处返回 `AMBIGUOUS_HUNK_MATCH`）且其逐版本映射区间未被并发修订触碰；禁止跨过受保护原语边界做部分截断替换。

   - **删稿重建不复用 `draft_id`**：删除草稿后同 `entity_id` 再次建稿必须分配全新 `draft_id`，旧 `draft_id` 的历史增量与幂等回执隔离不串用，且旧单草稿凭据与 `focus_ref` 自动失效。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/server/*`、`internal/mcpserver/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/collab/store.go` | 扩展 `user_drafts` 并新增 `draft_deltas` 环形表与 `draft_idempotency_receipts` 表（存量 934 LOC）。 |
| `internal/collab/utf16_delta.go` | 新增文件：UTF-16 `[from, to)` `\n` 坐标转换、增量应用与逐版本区间映射/触碰检测。 |
| `internal/collab/semantic_patch.go` | 新增文件：原语指纹计算、四条件放行门禁、`replace_hunk` 校验与原子批补丁事务执行器。 |
| `internal/collab/semantic_patch_test.go` | 新增文件：四条件门禁全分支、`replace_hunk` 歧义、UTF-16 代理对与 `TestSemanticPatch_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `non_overlapping_intro_edit_allows_primitive_patch_auto_rebase`：人类在 `rev=11` 修改引言，Agent 基于 `rev=10` 携带正确指纹修改 `transition:complete_viewing` -> 四条件全满足，自动重定基成功产生 `rev=12` 并返回最新 `diagnostics[]`。
2. `idempotent_operation_id_returns_cached_receipt_even_after_delta_pruned`：写入成功且后续 300 次写入裁剪了增量环，凭原 `operation_id` + 同载荷重试仍命中独立回执表，零重复插入。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `lost_update_and_aba_delete_recreate_rejected`（`CE-17`）：人类修改目标迁移或删除后重建一字不差的同 ID 迁移 -> 分别被指纹与区间触碰检测拒绝。
2. `replace_hunk_ambiguous_or_touched_rejected`：`old_text` 出现两处或历史期间被并发修改均被拒绝，不产生部分写入。

### 3.3 对抗性与边界测试（`TestSemanticPatch_Adversarial`）
- **外套代码围栏降级拦截（`CE-17`）**：人类未改动原语内部字节，仅在前后加上 ```` ``` ```` 代码围栏 -> 第 4 条件（最新 AST 作用域合法）精准拦截拒绝；
- **UTF-16 代理对与多字节中文**：含 `A😀B` 与中文长段的 `[from, to)` 偏移计算精确到 UTF-16 code unit，拒绝切穿代理对；
- **同 ID 双重定义歧义**：文档中存在两个同 ID 原语时拒绝补丁并返回定位歧义错误。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
