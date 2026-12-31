# 切片 103：扩展名门控纯文本附件嗅探与 `ScopedMention.SurfaceOnly` 选主防吞

> **所属阶段**：Stage 9 · Wave A（纯净仓前置底座，零外部依赖）  
> **前置依赖**：Stage 8 完工（`main@d33988c` 已就绪）  
> **工作量预算**：`C=3, B=1, L=3 (sniff.go 373 + store.go 511 + stage.go 138 + contracts.go 68 + evidence.go 369 + ledger.go 512 + mentions.go 320 = 2291 LOC), S=4, G=0 => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在不破坏任何存量安全测试（`internal/blob/store_test.go`、`internal/server/blob_session_api_test.go`）与领域纯度（`tools/hookspurity` 100% 通过）的前提下，打通 Stage 9 知识编译所需的底层内核能力（修复对抗审查 **F2** 与 **F4**）：

1. **扩展名门控纯文本/Markdown 流式嗅探（`sniff.go` + `store.go` + `stage.go` + `contracts.go`）**：
   - 保持所有既有二进制魔数校验逻辑**零松动**；同步透传 `opts.Filename` 至 `store.go` 与 **`stage.go:86` (`CommitUploadStage`)**，确保真实 HTTP multipart 上传（`POST /api/v1/blobs`）与直接 `Put` 行为 100% 一致；更新 `contracts.go:34-36` 注释反映扩展名门控纯文本策略；
   - **显式扩展名门控**：对 `opts.Filename` 去除首尾空白并兼容 `/` 与 `\` 路径分隔符提取小写扩展名；仅当扩展名属于 `{".txt", ".md", ".markdown"}` 且未命中既有二进制魔数时进入纯文本分支；其他扩展名（如伪装成 `sample.pdf` 的 JS/HTML/SVG）一律继续返回 `ErrUnsupportedMediaType`；
   - **有界流式全文件校验（杜绝 512B 截断与 50MiB OOM）**：
     - 以有界块（如 `32 KiB` 分块 + UTF-8 多字节 rune 边界接续）扫描**完整文件**，强制合法 UTF-8（允许可选 UTF-8 BOM，但**纯 BOM 空文件**及 **UTF-16 BOM** 一律拒绝），禁止 `0x00` NUL、除 `\t`/`\n`/`\r` 外的 `< 0x20` 控制字符及 `0x7F` DEL；
     - **主动文档类型前导黑名单（防技术 Markdown 误杀）**：剥离可选 UTF-8 BOM 与前导空白后，按大小写不敏感匹配文档前导声明，拒绝 `<!doctype html`、`<html`、`<svg`、`<script`、`<?xml`（既拦截伪装成 `.md`/`.txt` 的 HTML/SVG/XML/脚本文件，又不误杀技术 Markdown 正文/代码块中讨论 `<script>` 的合法文档）；
   - **精确 MIME 与 `MediaCategory` 映射（零改动 `internal/server/handlers_blob.go`）**：
     - `.txt` → `MIME = "text/plain; charset=utf-8"`, **`MediaCategory = domain.MediaDocument`**；
     - `.md`/`.markdown` → `MIME = "text/markdown; charset=utf-8"`, **`MediaCategory = domain.MediaDocument`**；
     - 借助 `domain.MediaDocument` 自动触发 `internal/server/handlers_blob.go:36-40, 474-480` 既有的 `Content-Disposition: attachment` + `X-Content-Type-Options: nosniff` + `CSP: sandbox` 纵深防护，无需在 `store.go` 发明冗余字段。

2. **`ScopedMention.SurfaceOnly` 选主防吞与 `asOfSeq` 时态守卫（`evidence.go` + `ledger.go` + `mentions.go`）**：
   - 在 `internal/domain/evidence.go` 的 `ScopedMention` 新增 `SurfaceOnly bool` (`json:"surface_only,omitempty"`)；在 `ledger.go` 的 `evMentionPayloadEqual` 同步比对 `SurfaceOnly`（无反射 `[HP002]`）；
   - 在 `internal/domain/mentions.go` 的 `ResolveCanonicalMentions(l SpaceLedger, asOfSeq uint64)` 保持签名零变化：
     - **严格 `asOfSeq` 门控**：定义 `isSurfaceOnly(id)` 仅当 `m, ok := l.Mentions[id]; ok && evidenceWithinSeq(m.Seq, asOfSeq) && m.SurfaceOnly` 时为 `true`（在 `asOfSeq` 时刻尚不存在或隐式进入的 ID 一律视为 `false` 正式实体，防未来状态泄漏至历史查询）；
     - 同一 `SAME_AS` 连通分量内优先选 `isSurfaceOnly(id) == false` 的最小字典序 ID（保障中文正式实体 `公司:星海` 绝不被 `a-alias` 吞并）；仅当全分量均为 `SurfaceOnly` 时退回最小字典序 ID；
     - 同步更新 `mentionBuildGroups` 以选出的规范代表为组键，保持 `mentionBuildResolution` 的 `CANNOT_LINK` 冲突逻辑完好。

3. **无条件补齐 `Observation` 溯源字段等值比对与深拷贝（`ledger.go`）**：
   - `Observation` 在 `evidence.go:20-34` **已定义** `Title`、`BlobID`、`ExternalURL`、`MediaCategory` 与 `Timestamps []MediaTimestamp`（保持既有 `[]MediaTimestamp` 类型绝不改为 `[]string`）；
   - **无条件修复** `ledger.go:57-61` `evObservationPayloadEqual`：补充比对 `Title`、`BlobID`、`ExternalURL`、`MediaCategory` 及 `slices.Equal(a.Timestamps, b.Timestamps)`（零反射）；并在 `AppendObservation` (`ledger.go:92`) 与 `appendObservationInPlace` (`ledger.go:111`) 中对 `obs.Timestamps` 执行 `slices.Clone`，杜绝外部切片共享突变。

**严禁触碰**：`internal/actor/*`、`internal/collab/*`、`internal/server/*`、`internal/cli/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/blob/sniff.go` | 实现扩展名门控、32KiB 流式全文件 UTF-8/控制符校验与前导主动标记黑名单，输出 `domain.MediaDocument`（存量 373 LOC）。 |
| `internal/blob/store.go` | 在 `Put` 中透传 `opts.Filename` 至嗅探器（存量 511 LOC）。 |
| `internal/blob/stage.go` | 在 `CommitUploadStage` 中透传 `opts.Filename` 至 `sniffTemp`，打通 HTTP multipart 上传路径（存量 138 LOC）。 |
| `internal/blob/contracts.go` | 更新 `UploadOptions.Filename` 注释以反映扩展名门控纯文本策略（存量 68 LOC）。 |
| `internal/domain/evidence.go` | 为 `ScopedMention` 新增 `SurfaceOnly bool`（存量 369 LOC）。 |
| `internal/domain/ledger.go` | 更新 `evMentionPayloadEqual` 与 `evObservationPayloadEqual`（含 `Timestamps`），并在 `AppendObservation*` 克隆 `Timestamps`（存量 512 LOC）。 |
| `internal/domain/mentions.go` | 升级 `ResolveCanonicalMentions` 与 `mentionBuildGroups` 实现 `asOfSeq` 门控的 `SurfaceOnly` 选主防吞（存量 320 LOC）。 |
| `internal/blob/sniff_text_test.go` | 新增文件：覆盖 `Put` 与 `CommitUploadStage`、>512B 非法字节、BOM/控制符、技术 Markdown 代码块放行与 `TestBlobTextSniff_Adversarial`。 |
| `internal/domain/mentions_surface_only_test.go` | 新增文件：中文正式 ID 选主、`asOfSeq` 时态隔离、`Observation` 溯源冲突与 `TestSurfaceOnlyCanonical_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `put_and_commit_upload_stage_accept_txt_md_with_media_document`：分别通过 `Put` 与 `CommitUploadStage` 上传 `.txt`、`.md`、`.markdown`（含中文 UTF-8、UTF-8 BOM、以及正文中引用 `` `<script>` `` 的技术文档），断言 MIME 为 `text/plain; charset=utf-8` / `text/markdown; charset=utf-8` 且 `meta.MediaCategory == domain.MediaDocument`。
2. `chinese_canonical_entity_wins_over_ascii_surface_only_mention`（`CE-30`）：`公司:星海`（`SurfaceOnly: false`）与 `a-temp-alias`（`SurfaceOnly: true`）建立 `SAME_AS`，断言归并至 `公司:星海`；全 `SurfaceOnly` 分量取最小字典序 ID。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `disguised_pdf_and_leading_active_markup_rejected_in_put_and_stage`（`CE-31`）：伪装为 `sample.pdf` 的纯文本/JS、以及 `.md`/`.txt` 前导 `<!DOCTYPE html>`、`<svg>`、`<script>`、`<?xml` 在 `Put` 与 `CommitUploadStage` 均返回 `ErrUnsupportedMediaType`（且 stage 临时文件被清理）。
2. `beyond_512_byte_invalid_utf8_nul_del_bom_only_and_utf16_rejected`：第 1024 字节处含 NUL / `0x7F` / 非法 UTF-8、纯 BOM 3 字节空文件、UTF-16 BOM 均返回 `ErrUnsupportedMediaType`。

### 3.3 对抗性与边界测试（`TestBlobTextSniff_Adversarial` & `TestSurfaceOnlyCanonical_Adversarial`）
- **跨 32KiB 块边界的多字节 UTF-8 与 Windows 路径名**：中文 3 字节 rune 精确横跨块边界仍正常通过；`C:\dir\Report.MD ` 正确归一化扩展名；
- **`asOfSeq` 时态隔离**：`m-1` 在 `seq=10` 标记为 `SurfaceOnly: true` 时，`ResolveCanonicalMentions(l, asOfSeq=5)` 绝不提前泄漏该标志；
- **`Observation` 与 `Mention` 载荷冲突**：同 `Observation.ID` 不同 `BlobID`/`ExternalURL`/`Timestamps`、或同 `Mention.ID` 不同 `SurfaceOnly` 必触发 `ErrConflictingID`；修改调用方传入的 `Timestamps` 切片不污染账本内部切片。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/blob/... ./internal/domain/... ./internal/server -run 'TestBlob|TestSurfaceOnly|TestLedger'` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿（含 `tools/hookspurity` 与 `deadcode` 零告警）。
