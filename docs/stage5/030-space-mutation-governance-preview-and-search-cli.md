# 切片 030：空间入账、维基审批/Bot 回退、查询、上提、`< 5ms` 图预览与全局检索 CLI 命令

> **所属阶段**：Stage 5（L3-2 `erya` CLI）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `027`（`internal/cli` 核心）与切片 `029`（`erya space` 父命令注册）

---

## 1. 目标与边界

补齐人类与 Agent 日常操作 `erya` 知识库的全部核心读写、治理、图预览与全局搜索命令，1:1 对接 Stage 4 `handlers_space.go`、`handlers_graph.go` 与 `handlers_search.go`：
1. `erya space mutate`（`POST /api/v1/spaces/mutations`，支持 `200 OK` 与 `202 Accepted` 待审入队，支持 `RW` 软链接写穿）；
2. `erya space review`（`POST /api/v1/spaces/pending/{pendingID}/review`）；
3. `erya space rollback-bot`（`POST /api/v1/spaces/rollback-bot`）；
4. `erya space query`（`POST /api/v1/spaces/query`，支持 `EVAL_SNAPSHOT`/`REVISION_DIFF`/`REPLAY_RULE`/`RAW_STATE`）；
5. `erya space hoist`（`POST /api/v1/spaces/hoist`）；
6. `erya entity preview`（`POST /api/v1/entities/preview`，`< 5ms` 实体关联图预览）；
7. `erya search`（`GET /api/v1/search`，安全裁剪全局检索）。

- **严禁触碰**：`internal/server/*`、`internal/search/*`、`internal/domain/*`、`internal/actor/*`；本片不实现事件订阅命令（留给 `031`）。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/cli/payload.go` | `readJSONPayload(path string, stdin io.Reader, dst any) error`：支持文件路径或 `-`（`cmd.InOrStdin()`），硬上限 `4 MiB`（与 `server.maxRequestBodyBytes` 对齐），拒绝含 NUL 字节路径与非法/空 JSON。 |
| `internal/cli/space_cmd.go` | 向 `space` 父命令挂载 `mutate`、`review`、`rollback-bot`、`query`、`hoist` 五个子命令。 |
| `internal/cli/entity_cmd.go` | `erya entity preview <entity-id>`。 |
| `internal/cli/search_cmd.go` | `erya search <query>`。 |
| `internal/cli/root.go` | 注册 `entity` 与 `search` 顶层命令，并将 `space_cmd.go` 子命令挂载到 `space` 父命令。 |
| `internal/cli/space_search_cmd_test.go` | 本片完整三层测试矩阵（四幕剧全流程 + 典型错误 + 安全零泄漏/越权对抗）。 |

---

## 3. 冻结命令树、Flags 与 Wire 契约（保姆级）

> **所有 JSON 字段与查询参数必须与 `handlers_space.go` / `handlers_graph.go` / `handlers_search.go` 逐字节一致！**

### 3.1 `erya space` 读写与治理子命令

| CLI 命令 | Args & Flags | HTTP 方法与路径 | 请求体 JSON 字段 |
| :--- | :--- | :--- | :--- |
| `erya space mutate <space-path>` | `ExactArgs(1)`；`--summary`（必填、去空非空）、`--file <path\|->`（必填，承载 `domain.WriteMutation` JSON）、`--via-symlink <link-id>`（可选）、`--expected-epoch <uint64>`（可选） | `POST /api/v1/spaces/mutations` | `{"space_path":"...","summary":"...","mutation":{...},"via_symlink_link_id":"..."(可选),"expected_symlink_epoch":n(可选)}` |
| `erya space review <space-path> <pending-id>` | `ExactArgs(2)`；`--approve` / `--reject`（互斥且必选其一）、`--comment <text>`（必填且去空非空） | `POST /api/v1/spaces/pending/{url.PathEscape(pendingID)}/review` | `{"space_path":"...","approve":bool,"comment":"..."}`（**`approve` 不可加 `omitempty`**，否则 `--reject` 发不出 `"approve":false` 会报 `400`！） |
| `erya space rollback-bot <space-path>` | `ExactArgs(1)`；`--agent <agent:id>`（必填）、`--reason <text>`（必填且去空非空）、`--batch <id>`、`--from-rev <uint64>`、`--to-rev <uint64>`、`--include-human-approved`（可选 bool） | `POST /api/v1/spaces/rollback-bot` | `{"space_path":"...","req":domain.BotRollbackReq}`（直接嵌入 `domain.BotRollbackReq`：`{"agent_identity":"...","batch_id":"...","from_rev_id":n,"to_rev_id":n,"include_human_approved":bool,"reason":"..."}`） |
| `erya space query <space-path>` | `ExactArgs(1)`；`--kind`（默认 `EVAL_SNAPSHOT`，仅允许 `EVAL_SNAPSHOT`/`REVISION_DIFF`/`REPLAY_RULE`/`RAW_STATE`）、`--case <id>`、`--as-of-seq <uint64>`、`--from-rev <uint64>`、`--to-rev <uint64>`、`--mask-after-seq <uint64>`、`--rule-file <path\|->` | `POST /api/v1/spaces/query` | `{"space_path":"...","kind":"...","case_id":"...","eval_opts":domain.EvalOptions,"from_rev_id":n,"to_rev_id":n,"mask_after_seq":n,"candidate_rule":{...}(仅指定时 omitempty)}`（⚠️ `domain.EvalOptions` 无蛇形 tag，直接嵌入 `domain.EvalOptions{AsOfSeq: n}` 生成 `"AsOfSeq":n`，**严禁手写 `"as_of_seq"`**！） |
| `erya space hoist` | `NoArgs`；`--child <space>`（必填）、`--ancestor <space>`（必填）、`--op-id <id>`（必填、去空非空）、`--file <path\|->`（必填，承载 `domain.HoistEntityReq` JSON） | `POST /api/v1/spaces/hoist` | `{"child_space_path":"...","ancestor_space_path":"...","op_id":"...","hoist":{...}}` |

> **关键细节**：
> 1. `space mutate` 与 `space hoist` 在目标目录处于 `REVIEW_REQUIRED` 且调用者为 `AGENT` 时，服务端返回 **`202 Accepted`**（`outcome == "QUEUED_FOR_REVIEW"`）；`Client.DoJSON` 必须将所有 `2xx`（含 `200`/`201`/`202`）视为成功，并在文本输出中清晰区分 `COMMITTED (rev=...)` 与 `QUEUED_FOR_REVIEW (pending_id=...)`！
> 2. `space rollback-bot` 的 `req` 字段类型是 `domain.BotRollbackReq`——开发时**必须用 `go doc ./internal/domain.BotRollbackReq` 核对精确 JSON tag**，绝不可靠猜测拼写！同理 `domain.EvalOptions`、`domain.WriteMutation`、`domain.HoistEntityReq`、`domain.GraphPreviewReq` 均直接复用 `internal/domain` 结构体序列化！

### 3.2 `erya entity preview` 与 `erya search`

| CLI 命令 | Args & Flags | HTTP 方法与路径 | 请求 / 参数 |
| :--- | :--- | :--- | :--- |
| `erya entity preview <entity-id>` | `ExactArgs(1)`；`--max-hops <int>`（默认 `0` 交由服务端默认）、`--max-degree <int>`（默认 `0`，映射到 `SuperNodeDegreeThreshold`） | `POST /api/v1/entities/preview` | 直接序列化 `domain.GraphPreviewReq`（JSON 字段：`entity_id`、`max_hops`、`super_node_degree_threshold`） |
| `erya search <query>` | `ExactArgs(1)`；`--space <prefix>`（可选）、`--kind <k1,k2>`（可选，允许 `ENTITY`/`TERM`/`OBSERVATION`/`REVISION`）、`--limit <int>`（默认 `0`） | `GET /api/v1/search?q=...&space=...&kind=...&limit=...` | 严格使用 `url.Values.Encode()` 编码查询参数，防止 `&`/`#` 注入 |

---

## 4. 绵密测试矩阵（`internal/cli/space_search_cmd_test.go`，红灯先行 TDD）

> 全部测试基于真实 `actorhost.NewMemCluster("user:admin")` + `search.OpenSQLiteFTS5(ctx, ":memory:")` + `search.NewIndexer` + `srv, _ := server.NewServer(...); httptest.NewServer(srv.Handler())` + 真实 `NewRootCmd()` 执行！

### 4.1 主流程测试（Happy Path）
1. `TestSpaceCLI_FourActEpistemicWorkflow_AndSearch`：
   - **Act 1**：`user:admin` 用 `erya space mutate /cases/poi --summary "ingest accident" --file -`（stdin 注入 `WriteMutation`）入账观测、提及、声明与 Mangle 规则；
   - **Act 2**：`erya space query /cases/poi --kind EVAL_SNAPSHOT --json` 验证四名 POI 推导命中，并测试 `--as-of-seq` 历史时间点快照确实按 `AsOfSeq` 过滤（捕获 `EvalOptions` 序列化回归）；
   - **Act 3**：`erya space mutate` 追加证词撤回；再次 `space query` 验证受影响推导被撤回、独立结论保留；
   - **Act 4**：`erya entity preview <entity-id> --json` 验证返回关联实体与空间足迹；执行 `indexer.SyncOnce(ctx)` 后调用 `erya search "<keyword>" --space /cases/poi --json` 验证命中记录并正确渲染文本表格。
2. `TestSpaceCLI_ReviewRequired_ApproveRejectAndBotRollback`：
   - `/eng` 设为 `REVIEW_REQUIRED`；`AGENT`（`--principal-kind AGENT --identity agent:bot-1 --on-behalf-of user:admin --batch-id b-1`）调用 `erya space mutate` 收到 `202`（`QUEUED_FOR_REVIEW`，`ExitOK`）；
   - `user:admin` 验证 `--reject`（确保 `"approve": false` 正确发出）与 `--approve --comment "verified"` -> `ExitOK`；
   - `user:admin` 调用 `erya space rollback-bot /eng --agent agent:bot-1 --batch b-1 --include-human-approved --reason "faulty batch"` -> `ExitOK`。
3. `TestSpaceCLI_RWSymlinkWriteThrough_AndHoist`：
   - 通过 `erya space mutate /team-b --via-symlink link-rw --expected-epoch 1 ...` 完成 `RW` 软链接写穿；
   - 通过 `erya space hoist --child /eng/sub --ancestor /eng --op-id op-1 --file <hoist.json>` 完成单向上提。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestSpaceMutate_InvalidJSONOrMissingFile_ReturnsExitUsage`：文件不存在、JSON 语法损坏、`--summary "   "` 空白均在本地返回 `ExitUsage (2)`。
2. `TestSpaceReview_BlankCommentOrMissingDecision_ReturnsExitUsage`：`--comment " "` 或未传 `--approve`/`--reject` 均返回 `ExitUsage (2)`。
3. `TestSpaceQuery_InvalidKind_ReturnsExitUsage`：`--kind DROP_TABLE` 返回 `ExitUsage (2)`。
4. `TestSearch_BlankQueryOrNegativeLimitOrUnknownKind_ReturnsExitUsage`：`erya search "   "`、`--limit -5`、`--kind SECRET` 返回 `ExitUsage (2)`。
5. `TestSearch_BackendUnavailable_ReturnsExitGeneral`：服务端 `SearchBackend: nil` 时，`erya search foo` 返回 `ExitGeneral (1)` 且 `stderr` 含 `SEARCH_UNAVAILABLE`。

### 4.3 对抗性与安全边缘测试（`TestSpaceSearchCLI_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `vault_fence_zero_leakage_preview_and_search` | `user:admin` 在 `--vault-fence` 空间 `/vault` 写入机密实体 `"secret-codeword-999"` 并索引；无权用户 `user:bob` 执行 `erya entity preview <secret-entity>` 与 `erya search secret-codeword-999 --json` | `preview` 返回 `ExitNotFound (4)` 且零 `restricted_refs` 泄漏；`search` 返回 `ExitOK` 且 `hits: []`，`stdout`/`stderr` **均不含 `secret-codeword-999` 或 `/vault`** |
| `bot_cannot_review_or_rollback` | `AGENT` 尝试执行 `erya space review` 与 `erya space rollback-bot` | 全部返回 `ExitAuth (3)`（`403 GOVERNANCE_HUMAN_ONLY`） |
| `ro_symlink_write_through_refused` | 通过 `RO` 软链接调用 `erya space mutate --via-symlink link-ro` | 返回 `ExitAuth (3)`（`403 SYMLINK_READ_ONLY`） |
| `stale_symlink_epoch_conflict` | 传过期 `--expected-epoch 999` 写穿 `RW` 软链接 | 返回 `ExitConflict (5)`（`409 STALE_EPOCH`） |
| `downward_hoist_demotion_forbidden` | `erya space hoist --child /eng --ancestor /eng/sub ...` | 返回 `ExitAuth (3)`（`403 DEMOTION_FORBIDDEN`） |
| `oversized_payload_file_rejected_locally` | `--file` 指向 `> 4 MiB` 的超大 JSON 文件 | 本地限长拒绝（`ExitUsage (2)`），**零网络请求发出** |
| `review_pending_id_path_traversal_escaped` | `pendingID` 为 `"../../rollback-bot"` | 经 `url.PathEscape` 转义，不会误路由至 `rollback-bot` 端点 |
| `search_query_parameter_injection_safe` | `erya search "foo&space=/vault&limit=999"` | `url.Values.Encode()` 正确转义 `&`，不会注入额外查询参数，也不会绕过权限裁剪 |

---

## 5. 验收门禁

1. `go test -race -count=1 ./internal/cli/...` 全绿；
2. `go run ./scripts/check-go-quality.go` 全量通过。
