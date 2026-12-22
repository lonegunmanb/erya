# 切片 050：`new-04` 类文件管理器目录控制台（拖拽/剪切搬家、成员权限、归档回收站）与 Stage 6 全端 E2E 验收

> **所属阶段**：Stage 6 · Wave C（Embedded WebUI，Stage 6 最终收官切片）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `044`（归档回收站 API）、`045`、`048`（共享 `SpaceSettingsPanel.vue`）、`049`  
> **唯一视觉与交互准绳**：[docs/design/webui/screens/new-04-space-explorer.md](../design/webui/screens/new-04-space-explorer.md) & [DESIGN.md](../design/webui/DESIGN.md)

---

## 1. 目标与边界

1:1 实现 `new-04` 类文件管理器目录与成员控制台（`/spaces`），并完成 Stage 6 全栈（Go Server + Embedded WebUI + REST API + `erya` CLI）终态一致性集成验收：
1. **左栏 `272px`：纯净活跃目录树 + 左下角固定 `🗑 归档回收站 (N)`**：
   - 活跃目录树绝不混入已停用目录；每个目录均为活拖放目标（普通目录青绿虚框，私有目录暗红虚框预警）；
   - 左下角常驻 `🗑 归档回收站 (N)`（同时为拖放归档目标，拖入实体松手触发右侧停用确认）；
2. **中栏 5 页签与桌面级实体多选/搬家交互**：
   - `⬡ 实体列表`：单击、`Ctrl/Cmd+点击`、`Shift+点击`、`Ctrl+A`、`Esc`、`Ctrl+X` 剪切（琥珀虚框 + 顶部剪贴板横幅）、`Ctrl+V` 粘贴与 1~N 实体拖拽搬家；
   - **右侧「批量移动影响预演」**：校验双边 `PermGovern` 管理权（不足禁用并大白话说明）、目标为私有目录弹出暗红脱敏预警；确认后顺序逐项调 `POST /api/v1/entities/move`，实时回报进度并在部分失败时列出成功/失败明细（绝不静默吞错！）；
   - `◇ 声明与关系`（分页调用 `POST /api/v1/spaces/query` `Kind: QueryActiveClaims`，直跳 `new-01` 溯源）、`■ 人类用户权限`（标明直授 / 继承 / `🔒 被私有隔离拦截`）、`▲ AI 助手权限`（展示上限与当前目录压低后的生效权限，支持在线修改）、`⚙ 目录设置`（**1:1 复用 `048` 的 `SpaceSettingsPanel.vue`**）；
3. **停用目录/实体与防孤儿 `🗑 归档回收站`**：
   - `🗑 删除目录（归档）`（`/` 不可删）：展示下级目录/实体/声明/外部关联影响波及，强制手动输入完整路径确认后调 `POST /api/v1/spaces/archive`；
   - 回收站 4 分类页签（`全部归档` / `⊘ □ 已归档目录` / `⊘ ⬡ 已归档实体` / `⊘ ◇ 已撤回声明`）+ 关键字检索 + 极简 5 列（**无冗余行内恢复按钮**，顶部工具栏与右侧确认按钮均执行真实恢复）；
   - **防孤儿智能恢复预演**：原父目录活跃可直接恢复或改放新目录；原父目录亦归档时提供二选一（选项 1 重定向至有管理权的活跃目录；选项 2 连同原父目录恢复，校验全部祖先 + 最近活跃父目录管理权，不足禁用并说明）；处理 `409 PATH_CONFLICT`；明确提示**外部关联不自动重连**且**绝无物理清空回收站按钮**；
4. **全端编译内嵌与 E2E 集成验收**：
   - 构建完整 4 工作区前端产物并验证内嵌进 `cmd/erya`；
   - 新增 Go 端到端集成测试 `internal/webui/stage6_fullstack_test.go`：启动真实 `erya server --in-memory`，同时验证 Embedded WebUI + 只读会话 Cookie WS/Blob `Range` + REST API + `erya` CLI（`eval`/`link`/`entity move`/`entity settings`/`wiki`/`draft`/`inbox`/`blob`/`archive`）100% 语义一致！

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `web/src/views/SpaceExplorerView.vue` | 左栏活跃树 + 固定回收站、剪贴板横幅、5 页签与全局键盘快捷键（`Ctrl+A/X/V/Esc`）。 |
| `web/src/components/space/EntityExplorerTable.vue` & `MovePreviewPane.vue` & `MemberPermissionsPane.vue` | 桌面级多选/拖拽/剪切粘贴表、双边管理权+私有脱敏批量移动预演（含部分失败汇报）、分页活跃声明与成员权限表。 |
| `web/src/components/space/ArchiveConfirmPane.vue` & `ArchiveBinPane.vue` & `RestorePreviewPane.vue` | 路径确认停用、4 分类归档回收站与防孤儿二选一恢复预演。 |
| `web/src/views/SpaceExplorerView.spec.ts` | 本片完整 Vitest 三层测试矩阵。 |
| `internal/webui/stage6_fullstack_test.go` | 全栈（Server + Embedded WebUI + Session Cookie WS/Blob + REST + CLI）收官一致性集成测试。 |

---

## 3. 绵密测试矩阵（Vitest + Go 全栈红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `multi-select Ctrl+X / Ctrl+V and drag-and-drop move preview with sequential execution`；
2. `archive space with path confirmation and anti-orphan restore options (redirect vs with-parents)`；
3. `TestStage6_FullStack_ServerCLIRESTAndEmbeddedWebUI`（Go）：验证 WebUI `/` + `POST /api/v1/auth/session` Cookie WS/Blob `Range` + CLI + REST 100% 互通。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `batch move partial failure reports succeeded and failed items clearly`；
2. `restore 409 PATH_CONFLICT prompts user to pick alternate active space`；
3. `root space / cannot be archived and mismatched confirm path disables submit`。

### 3.3 对抗性与安全边缘测试（`SpaceExplorer.adversarial.spec.ts`）
- **缺目标管理权硬禁用移动**；
- **拖入私有目录必现暗红脱敏预警**；
- **回收站零物理清空按钮 & 零静默复活文案**；
- **主界面零裸露程序员黑话（`PeerLink`/`WITHDRAWN`/`PermGovern`/`VaultFence`）**。

---

## 4. 验收门禁（Stage 6 全阶段最终收官门禁）

1. `cd web && npm ci && npm run typecheck && npm run test && npm run build` 全部绿灯；
2. `CGO_ENABLED=0 go build ./cmd/erya` 生成含完整内嵌 WebUI 的单一可执行二进制；
3. `go run ./scripts/verify-tla.go` 全部 TLA+ 证明通过并刷新 `proofs.lock.json`；
4. **`go run ./scripts/check-go-quality.go`** 全量通过（`gofmt`、`go vet`、`golangci-lint` 含 `gosec`/`rowserrcheck`/`sqlclosecheck`、`hookspurity`、`deadcode -test` 零告警、`go test -race -count=1 ./...` 与按需 TLA+ 证明）。
