# 切片 073：`collab` 存量 ID 兼容、`obj:<128bit>` 与 Markdown 原语无损往返

> **所属阶段**：Stage 7 · Wave E（URI 语法兼容层 · `URI-02`）  
> **前置依赖**：切片 `059`、`072`  
> **工作量预算**：`C=2, B=1, L=1 (grammar.go 1307 LOC), S=3, G=0 => SWU=7`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

消除 `internal/collab/grammar.go:1282-1307` 与新 URI 体系之间的语法断层，确保新旧 ID 在 Markdown 源码、解析、回填、脱敏与规范 URI 之间 100% 无损往返：
1. **新旧 `EntityID` 双轨兼容**：
   - 验证并确保 `validEntityID` 与 `isIDChar` 同时接受新生成的 `obj:<128bit_base32>`、存量带冒号短 ID（`person:wang`、`unit:301`）与含斜杠旧 ID（`org:mall/lease`），且禁止 `~` 出现在任意合法 `EntityID` 中；
   - 保持 Markdown 正文紧凑短原语语法（`[[entity:obj:01j9...|301 商铺]]`），同时允许在外部引用或跨工作区链接槽位中解析完整 `erya://<ws_id>/objects/...` 并保留其 `WorkspaceID` 上下文。
2. **脱敏与回填一致性**：
   - 扩展 `internal/collab/uri_roundtrip.go` 辅助函数，确保含斜杠旧 ID 在转为 `erya://` URI 时按单段编码（`org:mall%2Flease`），回填回 Markdown 原语时无损还原为 `org:mall/lease`；
   - 脱敏上下文下剥离可读 `slug` 与展示名，绝不经由原语回填泄漏受限标题。

**严禁触碰**：`internal/actor/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/collab/grammar.go` | 校正 `validEntityID` / `isIDChar`（显式拒绝 `~`、同时兼容 `obj:<128bit>` 与 `org:mall/lease`，存量 1307 LOC）。 |
| `internal/collab/uri_roundtrip.go` | 新增文件：Markdown 原语 ID 与 `erya://` 规范 URI 双向无损转换与单段编码辅助。 |
| `internal/collab/uri_roundtrip_test.go` | 新增文件：新旧 ID 解析、回填、脱敏与往返对抗测试矩阵。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `roundtrips_obj128_legacy_colon_and_slash_ids_in_markdown_and_uri`：`obj:01j9x7k2m9a1b2c3d4e5f6g7h8`、`person:wang`、`org:mall/lease` 在原语解析 → URI 编码 → URI 解析 → Markdown 回填全链路逐字节无损。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `rejects_tilde_inside_entity_id_and_malformed_cross_workspace_ref`：含 `~` 的非法 ID 或越界控制字符被 `validEntityID` 拒绝并返回精确行列诊断。

### 3.3 对抗性与边界测试（`TestCollabURIRoundtrip_Adversarial`）
- **改名与移动往返**：同一原语引用在对象改名/迁移目录后，新旧 `display_uri` 均解析到同一 `EntityID` 且不触发误报语法错误。

---

## 4. 验收门禁

1. `go test -race ./internal/collab/...` 全绿；
2. `go run ./scripts/check-go-quality.go` 全绿。
