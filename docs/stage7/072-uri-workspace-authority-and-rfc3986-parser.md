# 切片 072：L1 工作区身份（`workspace_id`）、`obj:<128bit>` 规范与统一 `erya://` 解析器

> **所属阶段**：Stage 7 · Wave E（统一 URI 寻址底座 · `URI-01`）  
> **前置依赖**：切片 `052`  
> **工作量预算**：`C=3, B=1, L=0 (纯新增 domain/uri.go 与共享跨端测试向量), S=3, G=0 => SWU=7`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在纯确定性领域层（`internal/domain`，遵守 `tools/hookspurity` 零反射与零 `time.Now()`）冻结 Erya 统一规范 URI 语法、工作区身份生命周期与共享解析器：
1. **不可变工作区身份与 128-bit 新对象 ID**：
   - 定义 `WorkspaceID`（初始化生成、备份/迁移/HA 副本保留、独立分叉/测试副本必须生成新身份）；禁止将外部 `workspace_id` 的同名 ID 解析成本地对象；
   - 定义新对象权威短 ID 格式 `obj:<128bit_base32>`（带冒号兼容现有 `validEntityID`，字符集严格限定 `[a-z0-9:]`，绝不含 `~`、`/`、`..`），与 `EntityMeta.OwnerSpacePath`、`ObjectKind`、`instance_of` 彻底四维解耦。
2. **RFC 3986 / WHATWG URL 严格解析与归一化**：
   - 支持全量资源模板：`erya://<ws_id>/objects/[<readable_slug>~]<entity_id>[?version=<v>][#<frag>]`、`/spaces/<encoded_space_path>`、`/drafts/<draft_id>`、`/drafts/active`、`/manifests/<digest>`、`/observations/<obs_id>`、`/blobs/<sha256>`；
   - **按编码路径先分段、再单次 UTF-8 解码**：按最后一个 `~` 拆分，仅取右侧作为权威 `<entity_id>`，左侧 `<readable_slug>` 仅作可读提示绝不参与查表或权限判断；生成 slug 时自动排除 `~`；
   - 拒绝点段穿越（`.`/`..`/`%2e%2e`）、控制字符、编码分隔符绕过与二次解码，防止 URL 库提前折叠路径改变目标。
3. **跨端共享测试向量**：输出 `testdata/uri_vectors.json`（覆盖合法、改名旧 slug、中文百分号编码、含斜杠旧 ID、跨工作区拒收与恶意穿越），供 Go 与 WebUI 共用。

**严禁触碰**：`internal/actor/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/domain/uri.go` | 新增文件：`WorkspaceID`、`CanonicalRef`、`ParseEryaURI`、`FormatCanonicalURI`、`FormatDisplayURI` 与新 `obj:<128bit>` 校验器。 |
| `internal/domain/uri_test.go` | 新增文件：基于 `testdata/uri_vectors.json` 的主流程、边界与对抗测试矩阵。 |
| `testdata/uri_vectors.json` | 新增文件：Go 与前端共享的 URI 解析、归一化与恶意输入测试向量。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `parses_display_uri_by_last_tilde_and_normalizes_to_canonical`：`erya://ws_01/objects/unit-301~obj:01j9x...` 与改名后的 `erya://ws_01/objects/shop-a~obj:01j9x...` 均归一化为同一 `CanonicalRef{WorkspaceID: "ws_01", EntityID: "obj:01j9x..."}`。
2. `roundtrips_all_seven_resource_collections_and_version_query`：覆盖 `objects`、`spaces`、`drafts`、`manifests`、`observations`、`blobs` 及 `?version=` 与只读 `#primitive:` fragment。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `rejects_cross_workspace_authority_collision`：外部 `ws_other` 同名对象 ID 显式标记为外部引用，严禁解析成本地对象。
2. `rejects_dot_segments_double_encoding_and_control_chars`：`%2e%2e`、`%252f`、`\x00` 与非法 scheme 一律返回结构化错误。

### 3.3 对抗性与边界测试（`TestEryaURI_Adversarial`）
- **中文 slug 与含斜杠存量 ID**：中文 UTF-8 百分号编码 slug（含多个 `~` 的异常输入仅认最后一个 `~`）与单段编码的 `org:mall%2Flease` 均严格单次解码无歧义。

---

## 4. 验收门禁

1. `go test -race ./internal/domain/... -run TestEryaURI` 全绿；
2. `go run ./tools/hookspurity` 与 `go run ./scripts/check-go-quality.go` 全绿。
