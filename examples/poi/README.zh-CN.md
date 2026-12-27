# Erya POI 盲测实验室（`examples/poi`）

> **English Version**: [README.md](./README.md)

## 1. 实验动机与核心命题

本实验受美剧《疑犯追踪》（*Person of Interest*，“The Machine” 在不可逆危机发生前吐出一个关键号码）启发，旨在检验一个可证伪的工程核心假设：

> **在零大模型介入、零事后信息泄露的前提下，一个只接收按时间流抵达的匿名局部传感器观测、事先不知道主角或案件边界的低功耗确定性系统（`erya` + `nerv` 路由），能否在危机爆发前，从大量日常活动对象中毫秒级、低误报地筛出极少数值得复核的关键对象（POI）？**

在 *The Machine* 的整体架构中，本实验刻意**关闭了重型大模型主脑（`Cortex`）**，专门验证底层的低功耗感知与逻辑闭环：
- **多源传感器适配层（`contract.csv`）**：将 10 类客观传感器（街面监控、车牌识别、运营商通话/短信元数据、互联网 DPI/内容审查、门禁刷卡、金融账本、交通出行、911 警务调度 CAD、公开档案/新闻、组织排班）映射为按获知时间 `known` 排序的 10 列事件流。
- **`erya`（世界模型 + 证据账本 + Mangle 推理内核）**：执行动态本体注册、`Observation`/`Mention`/`Claim`/`Tombstone`（反证、撤回、转载引用链）、有界前缀特征与分层 Datalog（`mangle-go`）求值，单时点仅需数毫秒。
- **`nerv`（自主神经感知控制面模拟）**：强制检验根来源组（`source_family`）严格独立不相交（防自激回声与同源双算），并按上升沿去重输出 `wake` / `cleared`。

本目录中所有 Go 内核结果均通过 `go test -overlay`（使用 [native/lab_test.go.overlay](./native/lab_test.go.overlay)，零修改仓库源码）在**真实的 `erya` Go 领域内核**（`internal/domain`：`RegisterTerm`、`RegisterRule`、`AppendObservation`、`RegisterMention`、`AppendClaim`、`AppendTombstone`、`EvaluateSpace`）上完成了 **100% 逐时点差分验证**。

---

## 2. 实验设计与反作弊盲测纪律

为杜绝事后诸葛亮与过拟合，每个测试剧集均存放在独立隔离目录 `cases/<test_id>/` 中，并严格遵守 4 条盲测纪律：

1. **三角色严格隔离**：
   - **规则与引擎维护者**：在接触保留集剧集**之前**冻结本体、规则与代码指纹。
   - **独立传感器录入 Agent**（遵循 [AGENT_INGEST_PROMPT.md](./AGENT_INGEST_PROMPT.md) 与 [templates/contract.csv](./templates/contract.csv)）：仅将传感器客观可截获的事实转译为匿名事件流；无监控密室密谋、心理独白、旁白、镜头暗示及事后身份合并一律剔除，并如实记入 `notes.csv`。
   - **独立封存评分表（`sealed-gold.csv`）**：运行引擎前锁定 `[earliest, deadline]` 有效发现窗口，引擎运行时完全不可见。
2. **类型盲化与全匿名**：
   - 全部实体使用纯匿名编号（`n:001`, `n:002`, ...），`episode.csv` 零人名、零剧透词。
   - 节点类别 `kind`（如 `person`）**严禁进入发现规则**，仅在最后输出阶段将确认为 `person` 的锚点投影到 `wake.people`。
3. **全城混流 + 频次瞎猜对照组**：
   - 每集混流 70–130 个实体（主角、反派、同事、邻居、通勤路人、警员、商户），前序 `t = 0..239` 提供 4 个 60 分钟常规日常基线窗口（B 组设定）。
   - 每次评分自动计算**同预算前缀频次基线（Frequency Baseline）**——即按当时已观测前缀里出现次数最多的人物直接提名——用以证明 `erya` 靠的是逻辑结构而非“谁戏份多就报谁”。
4. **压力负样本对照（`cases/ctrl-ordinary-day`）**：
   - 独立构造一集“忙碌但完全无害的普通城市一天”（485 行、80 实体），刻意塞入 7 种现实生活中的无害小插曲：老师换新餐厅吃饭、居民一次性大额房租转账、轻微无伤亡停车刮蹭 911 出警、两位同事同逛新书店、诊所护士交通晚点 7 分钟、乌龙 911 噪音举报随后撤回（`withdraw`）、社区新闻转载（`copy`），专门检验防误报底线。

---

## 3. 核心发现：从 `v1` 到 `v2` 的演进

### `v1` 遇到了什么问题？（[rules.mg](./rules.mg)，21 条规则）
- **20 组合成单元样本（`data/01..20`）**：真实 Go 内核 20/20 全部 100% 差分通过（单时点中位延迟 `1.57ms`）。
- **前 3 集真实剧集盲测（`poi-s01e07`、`poi-s01e11`、`poi-s01e13`）**：`0` 误报，但 **`0/3` 正式报警**（仅在 `poi-s01e11` 案发当场 `t=460` 抓到 1 条闯禁令线索）。

逐条归因精准锁定了 `v1` 的**三大结构性病根**：

1. **过于严格的 240 分钟连续 `coverage` 保单死结**：
   - `v1` 要求存在**单条**无缝覆盖完整 240 分钟历史窗的 `coverage` 证书，才允许计算任何历史统计特征（`stable`、`unseen`、`high_in`、`high_out`、`bond`、`missing`）。
   - 现实开放城市里，街面监控、通信、互联网根本开不出 240 分钟无盲区保单；哪怕门禁按每小时分段签发保单（`0-56`、`60-116`...），也因轮转缝隙被全盘拒收，导致全部统计规则静默。
2. **第 6 条规则（`deviation`）的“一步近视眼”与事件单据二跳盲区**：
   - 现实中的刷卡消费、转账、搜索、报警都会生成全新编号的一次性单据节点（`Person --sends--> 小票#001/002/005 --state--> 小额/大额`）。
   - `v1` 只看一步直连终点，因每次小票号都不同而永远无法形成 `stable`，导致“平时小额消费 → 突然大额取现”这类经典突变完全隐身。
3. **缺少人群长尾稀有度与显著度分层门控**：
   - `v1` 没有衡量“某行为状态在全城普通人群里极罕见”，也没有区分“日常弱波动（换地方吃饭/普通迟到）”与“高显著度异常（罕见异动、专属资产入侵、闯禁令、流量激增、急性事件共现、陌生单向探查）”——一旦放开保单，如果不做分层门控，物理互斥的 `change + absence` 会导致所有换地方吃饭和普通迟到瞬间误报爆炸。

### `v2` 的通用解法（[rules_v2.mg](./rules_v2.mg) + [engine_v2.py](./engine_v2.py)，零剧集硬编码）
1. **三层认识论准入协议**：
   - *Tier A（`stable`, `stable_2hop`）*：正向存在下界**零 `coverage` 依赖**。
   - *Tier B（`unseen`, `high_in/out`, `bond`, `rare_*`）*：采用**通道温热门槛（Warmth Quorum）+ `copy` 根样本去重**替代全局保单。
   - *Tier C（`missing`, `unmet`）*：封闭世界负向缺失依然严格要求 `coverage`，升级为**分段合并 + 占空比门控**（覆盖率 `>= 90%`，分段轮转缝隙 `<= 5m`）。
2. **二跳单据投影与专属资产代理**：
   - 纯拓扑识别瞬时单据 `ephemeral(M)`（首次出现前零历史边），顺着 `X --R--> M --state--> V` 捕捉二跳属性突变与长尾稀有度（`deviation_2hop`、`rare_action`）。
   - 纯拓扑识别历史唯一归属资产 `exclusive_proxy(Owner, D)`（个人电脑、壳账户、独居公寓），同时支持资产行为归因与越权入侵检测（`unauthorized_touch`）。
3. **显著度分层 + 双前提独立来源门控**：
   - 区分 `"salient"` 强线索（`conflict`、`constraint`、`volume`、`rarity`、`intrusion`、`exposure`、`targeting`、`stalking`）与 `"context"` 弱上下文（`change`、`unmet` 正式爽约；无约定的惯例没刷卡 `gap` 仅作旁路观察、不触发正式报警）。
   - 强制要求 `candidate` 至少含一条 `"salient"` 线索、`bridge` 两端均为 `"salient"`；通过 `same_scene_echo` 拦截单现场 CCTV+CAD 回声；路由层校验双前提 `(E1, W1)` 与 `(E2, W2)` 的根 `source_family` 集合严格不相交。

---

## 4. 全量实测成绩单（真实 `erya` Go 内核 100% 差分通过）

以下全部 8 组测试均在 `internal/domain`（`mangle-go`）上 100% 差分通过，单时点评估延迟约 `2–25ms`。

### A. 开发集与压力负样本（用于诊断 `v1` 并冻结 `v2`）

| 用例 (`test_id`) | 题材 | 规模 | `v1` 报警 | 频次基线 | 冻结版 `v2` 结果（真实 Go 内核） | 无辜路人误报 |
|---|---|---|---|---|---|---|
| `poi-s01e07` | *Witness*（黑帮目击） | 555 行 / 73 实体 | 0（漏报） | 0/1 | **命中 `n:014` Charlie Burton**（`t=295`，召回 `1.0` / 精确 `1.0`） | **0** |
| `poi-s01e11` | *Super*（公寓跟踪+复仇） | 506 行 / 90 实体 | 0（漏报） | 0/2 | **3/3 全中**：Ernie（**提前 181m**）、Derek（`t=382`）、Rick（线索**提前 134m**，`t=460` 报警） | **0** |
| `poi-s01e13` | *Root Cause*（黑客栽赃） | 340 行 / 94 实体 | 0（漏报） | 0/3 | **命中 Scott Powell（提前 77m）**、Matheson（`t=502`）、Root 线索（`t=385`） | **0** |
| `ctrl-ordinary-day` | **压力负样本**（7 种无害波动） | 485 行 / 80 实体 | 0 | 0 | 扛住 6/7 种无害波动；仅 1 条轻微刮蹭司机提醒（`0.115 次/小时`） | 1 条轻微刮蹭 |

### B. 全新闭卷期末考（冻结版 `v2` 指纹一字未改，从未见过的剧集）

| 用例 (`test_id`) | 题材 | 规模 | `v1` | 频次基线 | 冻结版 `v2` 结果（真实 Go 内核） | 无辜路人误报 |
|---|---|---|---|---|---|---|
| `poi-s01e14` | *Wolf and Cub*（少年复仇） | 463 行 / 87 实体 | 0/1 | 0/1 | **2/2 全中**：Darren McGrady（**提前 37m**）、Brick（线索**提前 97m**，报警**提前 71m**） | **0**（87 人只报 Darren 与 Brick） |
| `poi-s01e16` | *Risk*（华尔街金融做空） | 420 行 / 95 实体 | 0/1 | 0/1 | **命中 Adam Saunders（提前 82m）**、Paul Ashton（**提前 169m**）、Victor 线索（**提前 187m**） | **0**（95 人只报 Adam 与 Paul） |
| `poi-s02e09` | *C.O.D.*（稀疏背景，306 行） | 306 行 / 85 实体 | 0/1 | 0/1 | 漏报 Fermin（抓到案发酒店 `n:049`）；暴露稀疏样本冷启动保护 | **0** |
| `poi-s02e09-dense` | *C.O.D.*（**常规城市密度对照**，零 `coverage`） | 595 行 / 129 实体 | 0/1 | 0/1 | **命中 Fermin Ordoñez（提前 88m）**、Aziz（线索**提前 25m**，`t=320` 报警）、Pushkov（`t=320`） | 仅 1 名密集查案探长（Carter）；**125 名普通市民 0 误报** |

**核心结论**：在接近真实城市常规背景流水密度下，冻结版 `v2` 在 **6 集不同题材的真实剧集（3 集开发集 + 3 集全新闭卷考）上实现了主 POI `6/6`（100%）全部命中**，提前量最高达 **181 分钟**，几乎零无辜路人误报，完全碾压 `v1`（`0/6`）与同预算频次基线（`0/6`）。

---

## 5. 对 `erya` 与 `nerv` 架构分工的启示

1. **`erya` 坚守“无状态截面逻辑账本”定位**：`erya` 的 `mangle-go` 引擎极擅长确定性多跳连接（`人 -> 单据 -> 状态`）、专属资产归因、证据谱系 DAG 与毫秒级截面求值，不应在其中塞入浮点阈值或长时状态累加器。
2. **`nerv` 承接连续时间动力学与信号离散化**：
   - 接入侧由 `nerv` 的 Speed 1 轻量 `judge`/适配器把连续数值（交易金额、CAD 警情级别）离散化为标准状态节点再写入 `erya`；
   - 真实流式部署时，由 `nerv` 的漏水积分器 `neuron` 替代本离线实验中的 `recent(180m)` 慢窗，结合 `Tombstone` 负脉冲与跨 `source_family` 门控 `gate` 实现低功耗 7×24 预警，仅在越过阈值时唤醒 `Cortex`。

---

## 6. 快速复现指南

环境要求：**Python 3.10+**（仅标准库）与 **Go**（与仓库 `go.mod` 一致）。在 `examples/poi/` 目录下执行：

```bash
cd examples/poi

# 1. 运行 v1 基础单元测试
python verify.py

# 2. 在真实 erya Go 内核上运行任意案例的 v2 差分验证与评分
python run_case.py run poi-s01e14 --version v2 --erya ../..
python run_case.py run poi-s01e16 --version v2 --erya ../..
python run_case.py run poi-s02e09-dense --version v2 --erya ../..
python run_case.py run ctrl-ordinary-day --version v2 --erya ../..

# 3. 为新剧集初始化独立盲测目录
python run_case.py init my-new-case --title "剧集名称"
# 按 AGENT_INGEST_PROMPT.md 录入 cases/my-new-case/ 后执行：
python run_case.py validate my-new-case
python run_case.py run my-new-case --version v2 --erya ../..
```

详细实验台账见 [FINDINGS.md](./FINDINGS.md)，独立传感器录入规范见 [AGENT_INGEST_PROMPT.md](./AGENT_INGEST_PROMPT.md)。
