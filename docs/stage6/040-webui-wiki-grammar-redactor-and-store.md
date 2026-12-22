# 切片 040：纯 Go `internal/collab` — 四原语 Markdown EBNF 解析器、动态脱敏器与 `entity_id` 主键 SQLite 存储

> **所属阶段**：Stage 6 · Wave B（原 `040` 拆分为 `040` 纯 `internal/collab` + `041` REST/Saga/CLI，严格遵守 `SWU <= 10`！）  
> **SWU 预算**：`C=3 + B=2 + L=1 + S=3 + G=0 = 9`（M，严格 `<= 12`）  
> **前置依赖**：切片 `039`（v2 核心底座已就绪）

---

## 1. 目标与边界

构建零 CGo、零 HTTP/Actor 耦合的纯 `internal/collab` 基础包，完整冻结四原语 Wiki Markdown 扩展文法、防泄密动态脱敏引擎与以稳定 `entity_id` 为主键的 SQLite 存储：
1. **稳定 `entity_id` 主键 SQLite 协作库（`internal/collab/store.go`）**：
   - 使用 `modernc.org/sqlite`（零 CGo，WAL 模式，所有查询显式 `rows.Close()` / `rows.Err()` 过 `sqlclosecheck`/`rowserrcheck`）；
   - 三张核心表全部以稳定 **`entity_id`** 建键（彻底解耦 `space_path`，搬家零孤儿！）：
     - `wiki_documents(entity_id, version, content_markdown, author_principal, summary, created_at)`；
     - `wiki_proposals(proposal_id, entity_id, linked_pending_id, base_version, proposed_markdown, retract_links_json, pending_adds_json, summary, author_principal, status, review_comment, reviewed_by, created_at)`（`status` 含 `PENDING` / `APPROVING` / `APPROVED` / `REJECTED`，支持乐观锁 lease 防止并发双批！）；
     - `user_drafts(owner_user_id, entity_id, content_markdown, summary, updated_at)`（绝对按 `owner_user_id` 强隔离）；
2. **冻结四原语 EBNF 文法与 CommonMark 代码块感知解析器（`internal/collab/grammar.go`）**：
   - **CommonMark 围栏与行内代码豁免（防 Go/Vue 解析差异绕过脱敏！）**：严格跳过围栏代码块（`>= 3` 个 `` ` `` 或 `~`、前导空格 `<= 3`、闭合围栏同字符且长度 `>=` 开围栏）、N 反引号行内代码（`` `` `[[...]]` `` ``，行内代码内不做反斜杠转义）以及 `\[[` 反斜杠转义（区分 `\\[[` 为字面反斜杠后接有效原语）；
   - **冻结严格字符集与 EBNF**：
     - `ID` 字符集：`[A-Za-z0-9._:/-]+`（严禁含 `->`、`<-`、`#`、`@`、`|`、`[`、`]`、`(`、`)`、`,`、`"`、`\`、空白）；实体 ID 必须含 `:`；
     - **四原语语法**（全部由确定性非正则括号状态机扫描）：
       1. `[[entity:<entity_id>(|<alias>)?]]`（Mention-Only，零存储边）；
       2. `[[(!)?rel:<pred>(->|<-)<entity_id>(#clm:<cid>)?(#lnk:<lid>)?(@obs:<oid>)?(|<rel_phrase>)?]]`（允许复合绑定 `#clm:<cid>#lnk:<lid>`；`|<rel_phrase>` 仅自定义关系动词短语，缺省回退 `<pred>`；对端实体名动态渲染）；
       3. `[[(!)?claim:<pred>(\(<args>\))?(#clm:<cid>)?(@obs:<oid>)?(|<phrase>)?]]`（词法严格区分参数：**双引号字符串 `"..."`（支持 `\"`/`\\` 转义）一律为标量字面量，裸关键字 `self` 指代当前词条，其余所有未加引号参数一律视为实体 ID**——绝不依赖 `ent:*` 前缀判断！每条 `[[(!)claim:...]]` 必须至少引用一次当前词条 `self`：若显式缺 `self` 且 `len(args) == arity - 1` 则隐式前置 `self`，否则报错拒绝夹带无关实体声明！）；
       4. `[[obs:<obs_id>(|<label>)?]]`；
     - `|<phrase>` / `|<alias>` / `|<label>` 内支持 `\|`、`\]`、`\\` 转义；
     - **严禁用户手写伪造脱敏占位符**：发布校验对任何用户提交的 `[[opaque:...]]`、`[[redacted_obs...]]`、`[[redacted_claim:...]]` 一律报语法错误（`INVALID_WIKI_SYNTAX`，精确返回 `line`/`col`）；
3. **绝对无漏的 `RedactWikiMarkdown` 与后脱敏 `ExtractHeadings`（`internal/collab/redact.go`）**：
   - 返回 `(redactedMarkdown string, hasRedacted bool)`，严格按下列**全量脱敏映射表**执行（`anon-N` 按单次渲染从 `1` 递增，每次不可读出现分配全新序号，绝不复现 `opaque:opaque:` 拼写错误）：
     - `[[entity:<id>(|<alias>)?]]` 不可读或未知 -> **`[[opaque:anon-N|[无权查看]]]`**（彻底擦除 `<alias>`！Mention-Only 绝不绑 `opaque:<link_id>`）；
     - `[[obs:<id>(|<label>)?]]` 不可读或未知 -> **`[[redacted_obs|[受限依据]]]`**（彻底擦除 `<label>`！）；
     - `[[(!)rel:<pred>(->|<-)<id>(#clm:...)?(#lnk:...)?(@obs:<oid>)?(|<phrase>)?]]`：
       - 若 `<id>` 不可读且绑定了一条对读者可见的 `ACTIVE` `PeerLink` -> `[[(!)rel:<pred>(->|<-)opaque:<link_id>#lnk:<link_id>(@obs:redacted)?(|<phrase>)?]]`；
       - 若 `<id>` 不可读且**无**可见 `ACTIVE` `PeerLink`（如本目录 `PRIVATE` 实体、跨目录 `!rel`、`PENDING`/`REVOKED` 边或未绑定草稿）-> 剥离 `#clm:`/`#lnk:`，输出 `[[(!)rel:<pred>(->|<-)opaque:anon-N(@obs:redacted)?(|<phrase>)?]]`；
       - 无论 `<id>` 是否可读，只要内嵌 `@obs:<oid>` 不可读 -> 替换为 `@obs:redacted`；
     - `[[(!)claim:...]]`：只要**任意一个**实体参数不可读 -> **整枚声明整体脱敏为 `[[redacted_claim:anon-N|[受限声明]]]`**（彻底擦除全部标量参数、自定义 `|<phrase>`、`#clm:` 与 `@obs:`，对齐 `034` 边界原则！）；全部实体参数可读但内嵌 `@obs:<oid>` 不可读 -> 将 `@obs:<oid>` 替换为 `@obs:redacted`；
   - **`ExtractHeadings(redactedMarkdown string)`**：严格在脱敏后调用，跳过围栏代码块，剥离四原语标记提取纯显示文本（如 `## 关于 [[opaque:anon-1|[无权查看]]]` -> `"关于 [无权查看]"`），生成与原私有名称无关的确定性锚点 `h2-1`、`h2-2`。

- **严禁触碰**：`internal/server/*`、`internal/cli/*`、`web/*`（HTTP/Saga/CLI 全部留给 `041`）。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/collab/store.go` | 纯 Go SQLite 协作库（`wiki_documents`、`wiki_proposals` 含 `APPROVING` 原子 lease、`user_drafts`）。 |
| `internal/collab/grammar.go` | 冻结 EBNF 四原语确定性括号解析器、CommonMark 围栏/行内代码跳过、发布校验（含 `ValidationError{Line, Col, Code, Message}`）与 ID 回填重写器。 |
| `internal/collab/redact.go` | 全量无漏 `RedactWikiMarkdown`（返回 `redacted, hasRedacted`）与后脱敏 `ExtractHeadings`。 |
| `internal/collab/testdata/grammar_corpus.json` | 共享跨层解析语料库（含多反引号围栏、转义、嵌套括号、四原语与脱敏黄金用例，供 `047`/`048` Vue 前端复用杜绝 Go/Vue 解析差异！）。 |
| `internal/collab/collab_test.go` | 本片完整三层单元测试与对抗安全矩阵。 |

---

## 3. 绵密测试矩阵（`internal/collab/collab_test.go`，红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `TestGrammar_ParseAllFourPrimitivesAndBackfill`：验证 `entity`、`rel` (`->`/`<-`/`!rel`/复合 `#clm:#lnk`/`@obs`/`|短语`)、`claim` (`self` 显式与隐式前置、双引号标量、非 `ent:` 前缀实体 `person:a`/`org:b`、`!claim`)、`obs` 解析与 ID 回填无损还原。
2. `TestStore_ProposalsLeaseAndDraftIsolation`：验证 `wiki_documents` 版本乐观锁、`wiki_proposals` `PENDING -> APPROVING -> APPROVED` 并发仅赢一次、`user_drafts` 按 `entity_id` 存储且跨用户严格隔离。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `TestGrammar_SyntaxErrorsReportExactLineCol`：未闭合 `[[`、非法 ID 字符、未加引号标量、缺少 `self` 的无关实体 `claim`、手写伪造 `[[opaque:...]]`/`[[redacted_obs]]` 均返回精确 `Line`/`Col`。
2. `TestGrammar_CommonMarkFencesAndEscapesSkipped`：4 反引号围栏内含 3 反引号、`~~~` 围栏、双反引号行内代码、`` `[[entity:ent:secret]]` ``、`\[[` 与 `\\[[` 全部符合 CommonMark 规范。

### 3.3 对抗性与安全边缘测试（`TestCollabCore_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `non_ent_prefix_entity_redacted_in_claim` | `[[claim:bribed(self, person:secret, "500万")\|行贿500万]]` 由无权读者读取 | 整枚脱敏为 `[[redacted_claim:anon-1\|[受限声明]]]`，**绝不泄漏 `person:secret`、`"500万"` 或 `"行贿500万"`** |
| `entity_alias_and_obs_label_wiped_on_redaction` | `[[entity:ent:secret\|机密军工集团]]` 与 `[[obs:o-sec\|秘密会议录音]]` | 别名与标题被彻底擦除，输出绝不含 `"机密军工集团"` 或 `"秘密会议录音"` |
| `embedded_obs_redacted_inside_visible_rel_and_claim` | 实体均可见，但 `@obs:o-sec` 位于无权目录 | `@obs:o-sec` 被替换为 `@obs:redacted`，绝不泄漏 `o-sec` |
| `unlinked_or_pending_rel_target_uses_anon_and_strips_ids` | 不可读目标无活跃 `PeerLink`（如 `!rel`、`PENDING_TARGET` 或本目录 `PRIVATE`） | 剥离 `#clm`/`#lnk` 且输出 `opaque:anon-N`，零 ID 关联泄漏 |
| `post_redaction_headings_hide_secret_and_skip_fences` | 围栏代码块内的 `## 假标题` 与含私有实体的真 `## 关于 [[entity:ent:secret]]` | TOC 忽略假标题、真标题渲染为 `"关于 [无权查看]"` 且锚点为 `h2-1` |
| `repeated_mention_only_gets_distinct_anon_ids` | 同文两次 Mention-Only 引用同一私有实体 | 依次产出 `anon-1` 与 `anon-2`，零同文/跨文关联 |

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/collab/...` 全绿；
2. `go run ./scripts/check-go-quality.go` 全量通过（含 `gosec`、`rowserrcheck`、`sqlclosecheck`、`deadcode -test`）。
