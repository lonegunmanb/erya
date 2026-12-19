# 分片 001：`tools/hookspurity` 领域纯度门禁与 `internal/protocol` 双主体协议原语

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §1、§3、§4。
> **前置依赖**：无（Stage 1 首个独立分片）。
> **工作量预算**：`C=3, B=2, L=0 (0 LOC), S=3, G=0 => SWU=8`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片**只做两件事**，为后续全部 L0/L1/L2 分片锁定纯度静态检查门禁与跨包通信基础类型：
1. **`tools/hookspurity`**：基于 `golang.org/x/tools/go/analysis` 实现 `HP001`–`HP005` 五条纯度静态检查规则，守护 `internal/domain`（含子包）与 `internal/actor/<name>/domain`。
2. **`internal/protocol`**：零第三方依赖（仅用 Go 标准库）定义双主体调用身份 `CallerPrincipal`（人类 `User` vs `Agent Identity` + `OnBehalfOfUser` + `BatchID`）、跨 Actor 发件箱信封 `OutboxEnvelope`、唤醒信封 `WakeEnvelope`、确定性消账转移表 `LookupOutboxTransition`、回执毒丸分类器 `ClassifyAckVerdict` 与 `Publisher` 接口。

- **绝对禁止事项**：
  - **严禁**在仓库根目录创建 `cmd/`（开发期 linter 入口必须放在 `tools/hookspurity/cmd/hookspurity/main.go`）；
  - **严禁**在 `internal/protocol` 导入任何第三方包（仅允许标准库 `context`、`encoding/json`、`errors`、`fmt`、`strings`、`time`）。

---

## 2. 精确文件清单（共 11 个文件，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Create | `tools/hookspurity/analyzer.go` | `hookspurity` | 导出 `var Analyzer = &analysis.Analyzer{...}`，实现 `HP001`–`HP005` |
| Create | `tools/hookspurity/analyzer_test.go` | `hookspurity_test` | 基于 `analysistest.Run` 验证正例、五类反例及非目标包跳过 |
| Create | `tools/hookspurity/testdata/src/erya/internal/domain/valid.go` | `domain` | 顶层 `internal/domain` 正例夹具（纯值状态结构体含 `map`/`slice` 与值接收者 `Clone()`、纯标量服务结构体 + `*slog.Logger`） |
| Create | `tools/hookspurity/testdata/src/erya/internal/actor/sample/domain/bad.go` | `domain` | Actor `domain` 反例夹具（逐行带 `// want "\[HP00X\]"` 覆盖 `HP001`–`HP005`） |
| Create | `tools/hookspurity/testdata/src/erya/internal/other/skip.go` | `other` | 非 `domain` 包夹具（含 `sync.Mutex` 与 `time.Now()`，断言零告警） |
| Create | `tools/hookspurity/cmd/hookspurity/main.go` | `main` | `func main() { singlechecker.Main(hookspurity.Analyzer) }` |
| Create | `internal/protocol/principal.go` | `protocol` | `PrincipalKind`、`CallerPrincipal`、`Validate`、`IsHumanGovernanceAuthorized` |
| Create | `internal/protocol/envelope.go` | `protocol` | 超时/Topic 常量、`HandoffBoundary`、`AckVerdict`、`OutboxEnvelope`、`WakeEnvelope`、`Publisher` 接口 |
| Create | `internal/protocol/table.go` | `protocol` | `OutboxState`、`OutboxDirective`、`LookupOutboxTransition` 状态表与 `ClassifyAckVerdict` 毒丸分类器 |
| Create | `internal/protocol/protocol_test.go` | `protocol_test` | 双主体校验、状态表完备性校验、毒丸分类与五轴对抗测试 `TestProtocol_Adversarial` |
| Modify | `go.mod` / `go.sum` | — | 引入 `golang.org/x/tools` 并执行 `go mod tidy` |

---

## 3. 保姆级实现细则（逐字照做，不要自由发挥）

### 3.1 `tools/hookspurity/analyzer.go` 精确规则

#### (1) 目标包匹配函数（防 `analysistest` 静默跳过假绿大坑！）
`analysistest.Run` 加载夹具时的包路径为 `"erya/internal/domain"` 或 `"erya/internal/actor/sample/domain"`，而真实仓库路径带 `"github.com/lonegunmanb/erya/..."`。**严禁**检查 `github.com/...` 前缀，必须按以下函数实现（同时跳过测试包 `*_test`）：
```go
func isTargetDomainPkg(pkg *types.Package) bool {
	if pkg == nil || strings.HasSuffix(pkg.Name(), "_test") {
		return false
	}
	p := filepath.ToSlash(pkg.Path())
	if p == "internal/domain" || strings.HasSuffix(p, "/internal/domain") || strings.Contains(p, "/internal/domain/") {
		return true
	}
	return strings.Contains(p, "/internal/actor/") && strings.HasSuffix(p, "/domain")
}
```
此外，在遍历 `pass.Files` 时，通过 `fname := pass.Fset.File(file.Pos()).Name()` 检查：若 `strings.HasSuffix(fname, "_test.go")`，跳过该文件（允许同包白盒单测使用 `testing`/`reflect`）。

#### (2) 五条固定诊断模板与判定逻辑
```go
const (
	msgHP001 = "[HP001] concurrency primitive (%s) is forbidden in domain logic | FIX: keep domain calculation single-threaded; declare async coordination via Outcome branches and s.Emit in contracts/actors/*_spec.go."
	msgHP002 = "[HP002] forbidden I/O or runtime SDK import %q in domain package | FIX: strip direct Dapr/network/OS calls; return updated Domain state and Outcome enum so generated actor code executes persistence and messaging."
	msgHP003 = "[HP003] package-level mutable variable %q creates unpersisted shadow state | FIX: move persistent business data into the Domain state struct, or declare static constants as const."
	msgHP004 = "[HP004] non-deterministic call %s.%s breaks state-machine replayability | FIX: pass logical timestamps or epochs via request parameters rather than reading wall-clock time or random generators."
	msgHP005 = "[HP005] mutating or holding mutable receiver field %q in domain service creates unpersisted state lost on Actor deactivation | FIX: keep service receiver fields strictly read-only scalars (or *slog.Logger); store all mutable maps/slices/pointers in the Domain state struct."
)
```
- **`HP001`（并发原语）**：
  - 导入黑名单：`"sync"`、`"sync/atomic"`、`"golang.org/x/sync"` 及 `"golang.org/x/sync/"` 前缀 → 传 `fmt.Sprintf("import %q", path)`；
  - AST 节点：`*ast.GoStmt` → `"goroutine (go statement)"`；`*ast.ChanType` → `"channel type"`；`*ast.SendStmt` → `"channel send"`；`*ast.UnaryExpr` 且 `Op == token.ARROW` → `"channel receive"`。
- **`HP002`（外部 I/O 与运行时导入）**：
  - 精确黑名单：`"context"`、`"os"`、`"syscall"`、`"unsafe"`、`"reflect"`、`"net"`、`"io/ioutil"`、`"database/sql"`、`"plugin"`、`"runtime"`、`"hash/maphash"`、`"log"`（注意 **`"log/slog"` 明确放行**！）；
  - 前缀黑名单：`"github.com/dapr/"`、`"os/"`、`"runtime/"`、`"io/fs"`、`"path/filepath"`、`"database/"`、`"net/"`（**唯一白名单豁免**：`"net/url"` 与 `"net/netip"` 放行！），以及本仓运行时包后缀 `"/internal/actorrt"`、`"/internal/daprhost"`、`"/internal/relay"`。
  - **测试夹具 `bad.go` 避坑铁律**：`analysistest.Run` 在临时 `GOPATH` 模式下解析 `testdata/src/...`，无法解析第三方 `go.mod` 依赖！因此 `testdata/src/erya/internal/actor/sample/domain/bad.go` 测试 `HP002` 时**只导入标准库黑名单包（如 `"os"`、`"net"`、`"context"`）**，严禁新增第 12 个夹具文件或在 `testdata` 中 `import "github.com/dapr/..."`；对 `"github.com/dapr/..."` 与 `"/internal/actorrt"` 前缀/后缀的字符串匹配在 `analyzer_test.go` 中用纯函数表驱动单测覆盖。
- **`HP003`（包级可变 `var`）**：
  - 检查顶层 `token.VAR` `*ast.GenDecl` 中的每个 `ident`；
  - 仅豁免两类：① `ident.Name == "_"`（编译期接口实现断言）；② 单变量 `var ErrX = errors.New("...")`（通过 `pass.TypesInfo.Uses` 确认被调函数为标准库 `errors.New` 且唯一参数为 `*ast.BasicLit` 字符串字面量）。其余包级 `var` 一律报 `HP003`。
- **`HP004`（物理时钟、睡眠与随机源）**：
  - 检查 `pass.TypesInfo.Uses[ident]` 为 `*types.Func` 的调用：
    - `fn.Pkg().Path() == "time"` 且 `fn.Name()` 属于 `{"Now", "Since", "Until", "Sleep", "After", "Tick", "NewTimer", "NewTicker", "AfterFunc"}` → 报 `HP004`（`time.Date`、`t.Add`、`t.Before` 等纯值函数正常放行）；
    - `fn.Pkg().Path()` 属于 `{"math/rand", "math/rand/v2", "crypto/rand"}` → 拦截该包全部函数/方法调用。
- **`HP005`（服务接收者可变字段与原地篡改）**：
  - **区分纯数据状态结构体与服务结构体**：遍历包内所有带接收者的函数声明，凡定义了**至少一个指针接收者方法** `func (s *Svc) M(...)` 的结构体归入 `serviceStructs`（仅定义值接收者方法如 `func (d State) Clone() State` 的纯数据结构体豁免字段检查）；
  - 递归检查 `serviceStructs` 的字段（穿透嵌套值结构体）：除 `*log/slog.Logger` 外，凡含 `*types.Map`、`*types.Slice`、`*types.Chan`、`*types.Signature`、`*types.Pointer`、`*types.Interface` 字段，在字段位置报 `HP005`；
  - 在指针接收者方法体内检查对接收者 `recvVar` 及其字段的赋值（`*ast.AssignStmt` 左侧根为 `recvVar`）、自增自减（`*ast.IncDecStmt`）与取址逃逸（`&s.field`），违者报 `HP005`。

---

### 3.2 `internal/protocol/principal.go` 精确结构体与方法签名

```go
package protocol

import (
	"errors"
	"fmt"
	"strings"
)

type PrincipalKind string

const (
	PrincipalUser   PrincipalKind = "USER"
	PrincipalAgent  PrincipalKind = "AGENT"
	PrincipalSystem PrincipalKind = "SYSTEM"
)

// CallerPrincipal identifies the human user or agent identity initiating an operation.
type CallerPrincipal struct {
	Kind           PrincipalKind `json:"kind"`
	IdentityID     string        `json:"identity_id"`
	OnBehalfOfUser string        `json:"on_behalf_of_user,omitempty"`
	BatchID        string        `json:"batch_id,omitempty"`
}

var (
	ErrInvalidPrincipal = errors.New("protocol: invalid caller principal")
)
```
`Validate() error` 必须逐条强制校验：
1. `IdentityID` 去首尾空白后必须等于原值、非空、长度 `<= 256`、不包含任何 ASCII 控制字符（`< 0x20` 或 `0x7f`）；
2. 根据 `Kind` 校验前缀与委托约束：
   - `PrincipalUser`：`IdentityID` 必须以 `"user:"` 开头（且 `"user:"` 后非空），且 **`OnBehalfOfUser` 必须为空**（人类主体不允许伪造 `OnBehalfOfUser`）；
   - `PrincipalAgent`：`IdentityID` 必须以 `"agent:"` 开头（且 `"agent:"` 后非空）；若 `OnBehalfOfUser != ""`，则 `OnBehalfOfUser` 必须以 `"user:"` 开头（且 `"user:"` 后非空，不含空白/控制字符）；
   - `PrincipalSystem`：`IdentityID` 必须以 `"system:"` 开头，且 `OnBehalfOfUser` 必须为空；
   - 其他任何 `Kind` 返回包装了 `ErrInvalidPrincipal` 的错误。
3. 若 `BatchID != ""`：长度 `<= 128` 且不含空白或控制字符。
4. `IsHumanGovernanceAuthorized() bool`：**当且仅当 `p.Validate() == nil && p.Kind == PrincipalUser && p.OnBehalfOfUser == ""` 时返回 `true`**（任何 `AGENT` 或 `SYSTEM` 永远返回 `false`）。

---

### 3.3 `internal/protocol/envelope.go` 与 `table.go` 精确定义（跨分片冻结契约！）

> **[!IMPORTANT] 跨分片签名冻结**：
> 分片 `002`（`actorrt`）、分片 `003`（`relay`）与分片 `005`/`006`（`specgen`）将直接引用以下常量、字段名与接口方法名，**一个字母都不要改**！

```go
package protocol

import (
	"context"
	"encoding/json"
	"time"
)

const (
	DefaultStepRPCTimeout      = 30 * time.Second
	DefaultFastActorRPCTimeout = 5 * time.Second
	DefaultRelayPublishTimeout = 2 * time.Second
	DefaultOutboxRetryPeriod   = 5 * time.Second
	DefaultRelayWakeDelay      = 10 * time.Millisecond

	TopicActorBus  = "erya.actor.bus"
	TopicActorWake = "erya.actor.wake"
)

type HandoffBoundary string

const (
	BoundarySpaceToJournal    HandoffBoundary = "SPACE_TO_JOURNAL"
	BoundaryCatalogToSpace    HandoffBoundary = "CATALOG_TO_SPACE"
	BoundarySpaceToCatalog    HandoffBoundary = "SPACE_TO_CATALOG"
	BoundarySymlinkProjection HandoffBoundary = "SYMLINK_PROJECTION"
)

type OutboxState string

const (
	OutboxIdle       OutboxState = "IDLE"
	OutboxPendingAck OutboxState = "PENDING_ACK"
	OutboxSettled    OutboxState = "SETTLED"
)

type AckVerdict string

const (
	AckAccepted       AckVerdict = "ACK_ACCEPTED"
	AckDuplicateNoOp  AckVerdict = "ACK_DUPLICATE_NO_OP"
	AckStaleOrDeleted AckVerdict = "ACK_STALE_OR_DELETED"
	AckRetryableError AckVerdict = "ACK_RETRYABLE_ERROR"
)

type OutboxDirective struct {
	NextState       OutboxState
	ClearOutboxItem bool
}

type OutboxEnvelope struct {
	MessageID       string           `json:"message_id"`
	Boundary        HandoffBoundary  `json:"boundary"`
	SenderActorType string           `json:"sender_actor_type"`
	SenderActorID   string           `json:"sender_actor_id"`
	TargetActorType string           `json:"target_actor_type"`
	TargetActorID   string           `json:"target_actor_id"`
	TargetMethod    string           `json:"target_method"`
	Principal       *CallerPrincipal `json:"principal,omitempty"`
	Payload         json.RawMessage  `json:"payload"`
	CreatedAt       time.Time        `json:"created_at"`
}

type AckOutboxReq struct {
	MessageID string     `json:"message_id"`
	Verdict   AckVerdict `json:"verdict"`
}

type AckOutboxResp struct {
	Cleared bool `json:"cleared"`
	Empty   bool `json:"empty"`
}

type WakeEnvelope struct {
	TargetActorType string `json:"target_actor_type"`
	TargetActorID   string `json:"target_actor_id"`
	TargetMethod    string `json:"target_method"`
	Reason          string `json:"reason,omitempty"`
}

// Publisher decouples actorrt (002) from relay (003) with zero circular imports.
type Publisher interface {
	PublishOutbox(ctx context.Context, env OutboxEnvelope) error
	PublishWake(ctx context.Context, wake WakeEnvelope) error
}
```

在 `table.go` 中实现：
1. `LookupOutboxTransition(boundary HandoffBoundary, state OutboxState, verdict AckVerdict) (OutboxDirective, bool)` 与 `ValidateOutboxTable() error`：
   - 对全部 4 个合法 `HandoffBoundary`：
     - 当 `verdict` 为 `AckAccepted`、`AckDuplicateNoOp` 或 `AckStaleOrDeleted` 时：返回 `OutboxDirective{NextState: OutboxSettled, ClearOutboxItem: true}, true`；
     - 当 `verdict == AckRetryableError` 时：若 `state == OutboxSettled` 返回 `{NextState: OutboxSettled, ClearOutboxItem: false}, true`，否则返回 `{NextState: OutboxPendingAck, ClearOutboxItem: false}, true`；
     - 未知 `boundary` / `state` / `verdict` 返回零值与 `false`（Fail-Closed）。
2. `ClassifyAckVerdict(boundary HandoffBoundary, rawResp []byte, invokeErr error) AckVerdict`：
   - `invokeErr != nil` → 返回 `AckRetryableError`；
   - 解析 `rawResp` JSON 探测字段 `{Accepted *bool, OK *bool, Duplicate bool, StaleEpoch bool, IgnoredStale bool, ErrorCode string}`：
     - 若 `StaleEpoch || IgnoredStale` 或 `ErrorCode` 属于确定性毒丸集合 `{"NOT_FOUND", "STALE_EPOCH", "INVALID_INPUT", "PERMISSION_DENIED", "AGENT_MODE_REJECTED", "INVALID_SPACE_PATH"}` → 返回 **`AckStaleOrDeleted`**（直接消账，阻断 5s 毒丸死循环！）；
     - 若 `Duplicate` → 返回 `AckDuplicateNoOp`；
     - 若 `(Accepted != nil && *Accepted) || (OK != nil && *OK)` → 返回 `AckAccepted`；
     - 其余情况（含非法 JSON 或空载荷）→ 返回 `AckRetryableError`。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `tools/hookspurity/analyzer_test.go`：
   - `TestHooksPurity_ValidInternalDomain`：验证 `erya/internal/domain` 正例 `0` 诊断（纯数据结构体持 `map`/`slice` + `Clone()` 不误报，服务结构体持标量 + `*slog.Logger` 不误报，`net/url` 与 `log/slog` 不误报）；
   - `TestHooksPurity_ActorDomainAllFiveViolations`：逐条验证 `HP001`–`HP005` 全部命中；
   - `TestHooksPurity_SkipsNonDomainPackages`：验证 `erya/internal/other` `0` 诊断。
2. `internal/protocol/protocol_test.go`：
   - `TestValidateOutboxTable`：`4 × 3 × 4 = 48` 项状态转移完备无缺；
   - `TestProtocol_Adversarial`（五轴对抗表驱动测试）：覆盖 `USER` 夹带 `OnBehalfOfUser`、`AGENT` 冒充 `IsHumanGovernanceAuthorized()`、`AGENT` 的 `OnBehalfOfUser` 非 `"user:"` 前缀、控制字符/空串注入、未知 `HandoffBoundary` Fail-Closed、毒丸 `ErrorCode` 消账 vs 网络报错重试、`OutboxEnvelope` JSON 精确序列化往返。

```powershell
gofmt -w ./tools/hookspurity ./internal/protocol
go vet ./...
go test -race -count=1 -v ./...
go run ./tools/hookspurity/cmd/hookspurity ./...
```
