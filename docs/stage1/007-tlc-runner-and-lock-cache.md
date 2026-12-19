# 分片 007：`internal/tlcrunner` 容器化 TLC 模型检验器与 `proofs.lock.json` 增量锁缓存

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../../AGENTS.md](../../AGENTS.md) §5。
> **前置依赖**：`001`（无其它运行时耦合，特意排在 `008` `gen_tla.go` 之前，以便 `008` 直接用真实 `tlc2.TLC` 检验生成的 TLA+！）。
> **工作量预算**：`C=3, B=2, L=0 (0 LOC), S=3, G=2 => SWU=10`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

宿主 Windows 开发机**未安装本地 `java`**，但已安装 `docker` / `podman` 容器引擎。本分片交付跨平台幂等拉取 `tla2tools.jar` 的脚本，以及零本地 Java 依赖的容器化 TLC 运行器与指纹锁缓存 `internal/tlcrunner`，并用两份 15 行静态手写 `.tla/.cfg` 夹具（1 正例 + 1 反例）在真实容器 `tlc2.TLC` 中跑通端到端验证：
1. **`scripts/fetch-tla2tools.ps1` + `.gitignore`**：幂等下载官方 `TLA+ v1.7.1` `tla2tools.jar` 至 `tools/tla/tla2tools.jar`，强制校验 SHA-256 哈希；不匹配立即删除报错，绝不保留损坏或被篡改的 jar。
2. **`internal/tlcrunner`**：
   - **LF 归一化确定性指纹**：在计算 SHA-256 前统一把 `.tla` 与 `.cfg` 中的 `\r\n` 归一化为 `\n`，消除 Windows 与 Linux CI 换行符差异导致的缓存击穿；
   - **`proofs.lock.json` 0 秒命中**：指纹未变且 `Force == false` 时，毫秒级直接返回 `CachedHit: true`（**零容器进程启动**）；**默认严禁启用 `Force`**；
   - **Windows 盘符安全的容器挂载**：使用 `--mount type=bind,source=...,target=...,readonly`（绝不用 `-v D:\...:/work:ro` 导致 Podman/Docker 冒号解析失败！），并将 TLC 状态临时目录指向容器内 `-metadir /tmp/tlc-states -cleanup`，保持宿主机目录 100% 只读零污染。

---

## 2. 精确文件清单（共 7 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `.gitignore` | — | 追加忽略 `tools/tla/tla2tools.jar`（大体积二进制不入 Git） |
| Create | `scripts/fetch-tla2tools.ps1` | — | 幂等拉取并强校验 `tla2tools.jar`（`v1.7.1`）SHA-256 |
| Create | `internal/tlcrunner/lock.go` | `tlcrunner` | `ProofEntry`、`ProofLock`、LF 归一化 `ComputeFingerprint`、确定性排序读写 `proofs.lock.json` |
| Create | `internal/tlcrunner/runner.go` | `tlcrunner` | `ContainerRuntime` 探测（`docker`/`podman` 或本地 `java` 回退）、`Options`、`Result`、`Verify` |
| Create | `internal/tlcrunner/testdata/CounterPass.tla` & `.cfg` | — | 15 行静态合法 TLA+ 夹具（含 `INVARIANT` 与 `PROPERTY`） |
| Create | `internal/tlcrunner/testdata/CounterBug.tla` & `.cfg` | — | 15 行静态越界反例夹具（故意违反 `CountInRange` 不变式） |
| Create | `internal/tlcrunner/runner_test.go` | `tlcrunner_test` | 指纹 CRLF 归一化单测、锁缓存 0s 跳过、真实容器 TLC 正反例验证与 `TestTLCRunner_Adversarial` |

---

## 3. 保姆级实现细则（含锁定 SHA-256 与 Windows 容器挂载命令）

### 3.1 `scripts/fetch-tla2tools.ps1` 锁定常量（已实测核验！）

- **下载 URL**：`https://github.com/tlaplus/tlaplus/releases/download/v1.7.1/tla2tools.jar`
- **锁定 SHA-256（小写十六进制）**：`d532ba31aafe17afba1130f92410d9257454ff7393d1eb2fe032f0c07f352da5`
- **幂等逻辑**：
  1. 目标路径固定为仓库根下的 `tools/tla/tla2tools.jar`；
  2. 若文件已存在，调用 `(Get-FileHash -Algorithm SHA256 $targetPath).Hash.ToLowerInvariant()`：若等于锁定哈希，打印 `"tla2tools.jar already verified (SHA-256 OK)"` 并以退出码 `0` 立即返回（零网络请求）；
  3. 否则创建 `tools/tla` 目录，下载到临时文件 `tla2tools.jar.tmp`，计算 SHA-256：不匹配则立即 `Remove-Item -Force` 并 `throw` 非零退出；匹配后原子移动覆盖 `tools/tla/tla2tools.jar`。

---

### 3.2 `internal/tlcrunner` 冻结公开 API（分片 `008` 将直接调用！）

```go
package tlcrunner

import (
	"context"
	"time"
)

const PinnedTLA2ToolsSHA256 = "d532ba31aafe17afba1130f92410d9257454ff7393d1eb2fe032f0c07f352da5"
const DefaultJavaImage = "eclipse-temurin:21-jre-alpine"

type Options struct {
	SpecName   string // 模块名，如 "CounterPass" (对应 <SpecDir>/<SpecName>.tla 与 .cfg)
	SpecDir    string // 包含 .tla 与 .cfg 的目录路径
	JarPath    string // tools/tla/tla2tools.jar 路径
	LockFile   string // proofs.lock.json 路径 (为空时不读写锁文件)
	JavaImage  string // 为空默认 DefaultJavaImage
	RuntimeBin string // 可选显式指定 "docker" / "podman" / "java"；为空自动探测
	Workers    int    // <=0 默认 1
	Force      bool   // 默认 false！仅显式传入 true 时忽略锁缓存重跑 TLC
}

type ProofEntry struct {
	SpecName        string `json:"spec_name"`
	SHA256          string `json:"sha256"`
	StatesGenerated int64  `json:"states_generated,omitempty"`
	DistinctStates  int64  `json:"distinct_states,omitempty"`
	VerifiedAtUTC   string `json:"verified_at_utc"`
}

type ProofLock struct {
	Version int                   `json:"version"` // 固定为 1
	Proofs  map[string]ProofEntry `json:"proofs"`  // key 为 SpecName，序列化时按字母序稳定输出
}

type Result struct {
	SpecName        string
	SHA256          string
	CacheHit        bool
	StatesGenerated int64
	DistinctStates  int64
	Duration        time.Duration
	RawOutput       string
}

func ComputeFingerprint(tlaBytes, cfgBytes []byte, jarSHA256 string) string
func Verify(ctx context.Context, opts Options) (*Result, error)
```

---

### 3.3 `ComputeFingerprint` 与 Windows 容器命令拼接铁律

1. **LF 归一化指纹计算**：
   - 将 `tlaBytes` 与 `cfgBytes` 中的 `"\r\n"` 全部替换为 `"\n"`；
   - 计算 `sha256("erya-tlc-v1\n" + jarSHA256 + "\n---TLA---\n" + string(normTLA) + "\n---CFG---\n" + string(normCFG))` 的小写 hex 字符串；
   - 同时在 `Verify` 运行前校验宿主机 `opts.JarPath` 的实际文件 SHA-256 必须等于 `PinnedTLA2ToolsSHA256`（不匹配直接 Fail-Closed 报错）。
2. **执行器自动探测顺序**（`DetectRuntime`）：
   - 优先查 `ERYA_TLC_RUNTIME` 环境变量或 `opts.RuntimeBin`；
   - 否则依次探测：① `docker`（执行 `docker info` 退出码 `0`）；② `podman`（执行 `podman info` 退出码 `0`）；③ 本地 `java`（`java -version` 退出码 `0`）；全部不可用时返回清晰错误提示。
3. **容器 `docker/podman run` 精确参数（防 Windows `D:\` 冒号截断大坑！）**：
   - 先取 `absJar, _ := filepath.Abs(opts.JarPath)` 与 `absDir, _ := filepath.Abs(opts.SpecDir)`，并用 `filepath.ToSlash` 转为正斜杠路径（如 `D:/project/erya/tools/tla/tla2tools.jar`）；
   - **必须使用 `--mount` 语法，严禁使用 `-v`**：
     ```go
     args := []string{
         "run", "--rm",
         "--mount", fmt.Sprintf("type=bind,source=%s,target=/tla/tla2tools.jar,readonly", filepath.ToSlash(absJar)),
         "--mount", fmt.Sprintf("type=bind,source=%s,target=/work,readonly", filepath.ToSlash(absDir)),
         "--workdir", "/work",
         image,
         "java", "-XX:+UseParallelGC",
         "-cp", "/tla/tla2tools.jar",
         "tlc2.TLC",
         "-deadlock",
         "-cleanup",
         "-metadir", "/tmp/tlc-states",
         "-workers", strconv.Itoa(workers),
         "-config", opts.SpecName + ".cfg",
         opts.SpecName + ".tla",
     }
     ```
4. **TLC 成败双重判定（防零退出码吞错误！）**：
   - 不仅要求子进程退出码 `== 0`，还必须在 `stdout+stderr` 合并输出中**同时检查**：
     - 包含 `"Model checking completed. No error has been found."`；
     - **不包含** `"Error:"` 或 `"Invariant "` + `" is violated"` 或 `"Temporal properties were violated"` 或 `"Deadlock reached."`！
   - 解析 `"<N> states generated, <M> distinct states found"` 填入 `Result`；仅当验证 100% 成功且 `opts.LockFile != ""` 时，才更新写盘 `proofs.lock.json`（先写 `.tmp` 再 `os.Rename`）。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestComputeFingerprint_CRLFNormalization`：同一份 `.tla`/`.cfg` 分别用 `\n` 和 `\r\n` 编码，断言 `ComputeFingerprint` 输出的 64 位 SHA-256 **一字不差**；修改 `.tla` 或 `.cfg` 任意 1 个字符后指纹立即改变；
2. `TestVerify_RealContainerPassAndZeroSecondLockHit`：先运行 `scripts/fetch-tla2tools.ps1` 确保 `tools/tla/tla2tools.jar` 就绪，对 `testdata/CounterPass` 调用 `Verify`：
   - 第 1 次调用断言 `CacheHit == false`、`DistinctStates > 0`、`proofs.lock.json` 落盘；
   - 第 2 次以 `Force: false`（且故意传入一个不存在的 `RuntimeBin: "nonexistent-docker"` 证明根本没起子进程！）再次调用 `Verify`，断言 **`CacheHit == true` 且 `err == nil`**！
3. `TestVerify_RealContainerCatchesInvariantViolation`：对 `testdata/CounterBug` 调用 `Verify`，断言返回非 `nil` 错误、包含违反的不变式名且**未写入** `proofs.lock.json`；
4. `TestTLCRunner_Adversarial`：覆盖篡改后的假 `tla2tools.jar` 被 SHA-256 校验直接拦截、损坏的 `proofs.lock.json` Fail-Closed 重跑或清晰报错、不存在的 `.tla`/`.cfg` 文件清晰报错。

```powershell
pwsh -NoProfile -File ./scripts/fetch-tla2tools.ps1
gofmt -w ./internal/tlcrunner
go vet ./...
go test -race -count=1 -v ./internal/tlcrunner/...
```
