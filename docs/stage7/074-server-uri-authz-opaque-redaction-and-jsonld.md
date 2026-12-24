# 切片 074：L3 统一 URI 权限裁剪、`opaque:` 防关联推理与 JSON-LD 导出

> **所属阶段**：Stage 7 · Wave E（URI 鉴权与语义网导出 · `URI-03`）  
> **前置依赖**：切片 `060`、`063`、`072`  
> **工作量预算**：`C=3, B=2, L=1 (复用 graph_preview.go 脱敏契约，纯新增 uri_resolver.go 与 jsonld_export.go), S=3, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

落地服务端统一 URI 解析与鉴权中间件、防关联推理脱敏策略以及 RDF / JSON-LD 规范导出（落实复审 §6.6 & §6.7）：
1. **统一 URI 解析与防关联推理脱敏（堵住秘密对象稳定 ID 泄漏漏洞）**：
   - 废除“对无权调用者返回极简 `erya://<ws_id>/objects/<entity_id>`”的做法；
   - **硬安全门禁**：两条公开关联若指向同一无权查看的秘密对象，严禁暴露其稳定 `entity_id` 或极简 URI；当读者仅被允许知晓关联存在时，统一沿用 `internal/domain/graph_preview.go:951` 的 `opaque:` 脱敏令牌；连关联本身无权时整条裁剪；
   - 直接解析无权 URI（含 `?version=`、`manifests/<digest>`、`observations/<obs_id>`、`blobs/<sha256>`、`drafts/<draft_id>`）必须返回与“对象不存在”完全不可区分的错误响应，零泄漏 `owner_space_path`、`object_kind` 或标题。
2. **工作区元数据持久化与跨区隔离**：
   - 在持久化元数据层初始化并保存不可变 `workspace_id`；解析外部 `workspace_id` 时明确拒绝将其映射为本地对象。
3. **规范 RDF / JSON-LD 导出（对齐 RDF 1.1 & JSON-LD 1.1）**：
   - 导出节点 `@id` **一律使用不含可变 slug 的极简 `canonical_uri`**（确保 RDF 1.1 字符串 IRI 等价性）；
   - `erya:inSpace` 与 `rdf:type` 均使用 JSON-LD 节点引用对象 `{ "@id": "..." }`（而非纯字符串字面量），`rdfs:label` 承接可读标题，`erya:objectKind` 承接技术种类。

**严禁触碰**：`internal/actor/*`、`web/*`；禁止在 `graph_preview.go` 中追加大型新逻辑（只读复用其既有 `opaque:` 约定）。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/uri_resolver.go` | 新增文件：统一 `erya://` 解析、工作区校验、全集合鉴权门禁与 `opaque:` 防关联推理裁剪。 |
| `internal/server/jsonld_export.go` | 新增文件：基于 `canonical_uri` 与 `{ "@id": ... }` 节点引用的 JSON-LD 1.1 导出器。 |
| `internal/server/uri_resolver_test.go` | 新增文件：权限裁剪、无权不可区分拒绝、`opaque:` 防推理与 JSON-LD 结构测试。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `resolves_authorized_uris_across_objects_versions_manifests_blobs_and_drafts`：全权限用户可解析全部 7 类资源并返回准确 `canonical_uri` 与 `display_uri`。
2. `exports_valid_jsonld_with_canonical_id_and_node_ref_in_space`：验证 `@id` 不含 slug、`"erya:inSpace": {"@id": "..."}` 与 `rdf:type` 节点引用完全符合 JSON-LD 1.1。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `unauthorized_direct_resolve_indistinguishable_from_not_found`：对无权对象/历史版本/附件/清单直查，状态码、错误码与响应体与不存在对象完全一致。

### 3.3 对抗性与边界测试（`TestURIResolver_Adversarial`）
- **防关联推理门禁**：两条公开关系均指向同一秘密对象 -> 严禁暴露该对象稳定 `canonical_uri`，仅按 `opaque:` 脱敏或整条裁剪；
- **跨工作区防串库**：传入外部 `ws_foreign` 同名 `entity_id` 拒绝命中本地记录。

---

## 4. 验收门禁

1. `go test -race ./internal/server/... -run "TestURIResolver|TestJSONLD"` 全绿；
2. `go run ./scripts/check-go-quality.go` 全绿。
