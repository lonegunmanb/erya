# Erya 保险理赔反欺诈盲测实验室：零黑名单、零风险分，能在放款前拦住骗保团伙吗？

> **English Version**: [README.md](https://github.com/lonegunmanb/erya/blob/main/examples/insurance/README.md)

## 1. 这个实验到底在测什么？

> **核心假设**：大模型的推理能力如今已经超越人类，但面对保险公司每天源源不断的海量理赔流水和长期历史记录，把每一张理赔单都交给大模型审查既不现实、也不经济。更合理的架构，应当是由 **[erya（尔雅）](https://github.com/lonegunmanb/erya)** 这样的**低功耗确定性推理引擎** 7×24 小时在毫秒级扫描业务流，先在自动放款死线（例如报案后 48 小时）之前把极少数真正可疑的骗保单和窝案团伙精准拦下来，再唤醒大模型或人工调查员（SIU）做深度调查。

我们参考了[阿里云图数据库 GDB《保险反欺诈》官方实践](https://help.aliyun.com/zh/gdb/use-cases/insurance-anti-fraud)（其底层使用 IBM 开源的经典保险理赔图数据集 [IBM/analyzing-insurance-claims-using-ibm-db2-graph](https://github.com/IBM/analyzing-insurance-claims-using-ibm-db2-graph)），但把难度直接拉高了一个量级：

| 对比维度 | 阿里云 GDB 官方教程做法 | 本实验 `erya` 盲测做法 |
|---|---|---|
| **是否依赖已知坏单种子** | 需要人工先指定已知涉诈理赔单 `C4377`，再往外查 K 阶邻居 | **零种子**：系统完全不知道哪张单子是坏的 |
| **是否使用预置风险分** | 表里提前写好了 `RISK_SCORE`、`HIGH_RISK` 与离线 `similar_claim` 相似边 | **全部删除并封存**：`erya` 看不到任何风险分或预计算相似边 |
| **时间因果与放款死线** | 静态全图事后查询 | **严格按时间流单向推进**，晚于放款死线 `T_payout` 1 小时即判 0 分 |
| **身份消解与动态纠错** | 不涉及 | 完整接入 `erya` 内核的 `same_as` 换马甲合并、`cannot_link` 双胞胎防误合、医院 `withdraw` 红冲当场消警 |

---

## 2. 仿真业务数据流长什么样？怎么看懂？

所有业务记录统一采用 10 列时间轴 CSV（`id,known,at,end,source,op,x,r,y,ref`），来自 **6 路互相独立的真实业务系统**（见 [templates/contract.csv](https://github.com/lonegunmanb/erya/blob/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/templates/contract.csv)）：
- `src_policy_core`（承保核心系统）、`src_claim_intake`（理赔报案通道）、`src_medical_his`（医院 HIS 直连）、`src_payout_bank`（银行收付清算）、`src_channel_device`（终端设备与通信风控）、`src_external_bureau`（外部协查与实名核验）。

下面直接截取自 [data/05_shared_payout_ring.csv](https://github.com/lonegunmanb/erya/blob/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/data/05_shared_payout_ring.csv) 和 [data/02_alias_same_as_merge.csv](https://github.com/lonegunmanb/erya/blob/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/data/02_alias_same_as_merge.csv) 的真实片段：

```csv
# 片段 A：两名陌生人提交罕见高额理赔，却共用同一张私人收款卡 n:88
e1,250,250,250,src_claim_intake,edge,n:01,sends,n:31,
e2,250,250,250,src_medical_his,edge,n:31,state,n:51,
e3,250,250,250,src_payout_bank,edge,n:01,uses,n:88,
e4,255,255,255,src_claim_intake,edge,n:02,sends,n:32,
e5,255,255,255,src_medical_his,edge,n:32,state,n:51,
e6,255,255,255,src_payout_bank,edge,n:02,uses,n:88,

# 片段 B：骗子用两个马甲（n:01 和 n:09）同时报销两张冲突理赔，实名系统第 255 小时传回 same_as
e1,250,250,250,src_claim_intake,edge,n:01,sends,n:10,
e2,250,250,250,src_claim_intake,edge,n:09,sends,n:11,
lk,255,255,255,src_external_bureau,same_as,n:01,,n:09,
```

### 大白话解读 `erya` 是怎么抓包又不冤枉好人的
1. **看懂片段 A（陌生人共用私密收款卡）**：
   - 第 250 小时，`n:01` 提交了理赔单 `n:31`，医院直连显示是全城极罕见的高危状态 `n:51`（**强线索 1：`rarity`**），银行通道显示收款卡为 `n:88`——**此时不报警**，因为单笔罕见大病可能是正常看病！
   - 第 255 小时，与 `n:01` 毫无亲属备案的陌生人 `n:02` 也提交了罕见状态理赔，而且银行通道显示收款卡居然**也是 `n:88`**（**强线索 2：`shared_anchor`**）。
   - `医院通道` + `银行通道` 两路完全独立的系统交叉印证，`erya` 瞬间拉响红灯拦下两张单子！
   - **但如果是一家人合法共用父亲的银行卡呢？** 只要承保系统里有家庭亲属备案（`expected(n:01, related, n:02)`），规则会自动放行（见 `06_family_shared_card_exempt.csv`，**0 误报**）。
2. **看懂片段 B（`same_as` 换马甲合并 & `cannot_link` 双胞胎保命）**：
   - 第 250 小时，系统还以为 `n:01` 和 `n:09` 是两个不同的人，各自报了一张理赔单，一切正常；
   - 第 255 小时，外部实名核验传回 `same_as(n:01, n:09)`，`erya` 的真实 Go 内核（`AppendMentionLink`）自动将两者归并成同一个主体，立刻撞破同一时间段的重复索赔冲突（`duplicate_clash`）并拦截！
   - 反过来，如果两个同住址双胞胎被误传了 `same_as`，只要柜面核验发来一条 `cannot_link`，`erya` 内核会立刻触发冲突保护，把整个连通分量安全退回独立个体，**绝不冤枉双胞胎**（见 `03_twins_cannot_link_guard.csv`）。

---

## 3. 高压负样本测试：“100% 正常理赔”里的 7 大陷阱（`ctrl-normal-claims`）

为了证明系统不是靠“宁可错杀一千”蒙中的，我们派了一个**完全隔离、严禁阅读 `rules.mg` 和 `engine.py` 的独立子 Agent**，构造了 475 行、120 个实体的纯正常理赔考卷 [cases/ctrl-normal-claims/](https://github.com/lonegunmanb/erya/tree/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/cases/ctrl-normal-claims)，里面塞进了现实保险业务里**最容易冤枉好人的 7 大陷阱**：

| 编号 | 埋下的正常生活陷阱 | 笨办法基线表现 | `erya` 真实 Go 内核表现与防误拦原理 |
|---|---|---|---|
| **陷阱 1** | **尿毒症患者定期高额透析**（`n:0001` 连续 4 个历史窗口规律高额理赔） | **直接误拦！**（第 80 小时就把他拦下了） | **0 误拦**。过去 4 个窗口都有规律透析记录，系统认出这是稳定老病号，不是突发异常。 |
| **陷阱 2** | **一家三口合法共用父亲银行卡**（`n:0002`–`n:0004` 有承保亲属备案 + `cannot_link`） | — | **0 误拦**。规则检查 `!expected_now(X, "related", Y)`，合法亲属共用卡自动豁免。 |
| **陷阱 3** | **冬季甲流集中爆发**（6 名陌生患者同去公立医院报销同一流感码） | — | **0 误拦**。群体风暴熔断器检测到当前窗口超 2 名独立主体触发同一病种，稀有度与相似簇自动归零。 |
| **陷阱 4** | **同卵双胞胎被误合并**（`n:0010`/`n:0011` 先 `possibly_same`、误注 `same_as`，随后 `cannot_link`） | — | **0 误拦**。收到 `cannot_link` 后内核立刻将合并分量全部回退为独立单节点。 |
| **陷阱 5** | **医院财务录错重症码后红冲**（`n:0012` 误录罕见重症码，4 小时后 `withdraw` 撤销重传） | — | **0 误拦**。收到 `withdraw` 墓碑后，错单记录从所有活跃窗口立即摘除。 |
| **陷阱 6** | **热门三甲医院高入度接诊**（`n:0050` 历史接诊量大） | — | **0 误拦**。历史高入度大医院自动排除在 `private_hub` 私密黑诊所之外。 |
| **陷阱 7** | **老客户出差突发急性阑尾炎**（`n:0015` 异地新医院手术，打款到自己常用银行卡） | — | **0 误拦**。异地新医院仅算弱线索（`change`），无跨源团伙或违规印证，绝不误拦正常急诊。 |

**最终结果：`ctrl-normal-claims` 全程 `wake_calls = 0`，正常快赔误挂起率 `0.0%`！**

---

## 4. 全量实测成绩单（真实 `erya` Go 内核 100% 差分通过）

全部测试均通过 [native/lab_test.go.overlay](https://github.com/lonegunmanb/erya/blob/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/native/lab_test.go.overlay) 在真实的 `erya` Go 领域内核（`internal/domain`）上完成逐时点差分核对（同时核对 `AppendMentionLink`、`CanonicalByMention`、`Conflicts` 和 `SafeFactKeys`）：

| 测试集 | 数据来源与规模 | 笨办法基线 | `erya` 真实 Go 内核盲测结果 | 正常人误报 |
|---|---|---|---|---|
| **7 组原子回归集**（`data/01..07`） | 等待期违规、`same_as` 并户、`cannot_link` 双胞胎、`withdraw` 消警、共用收款卡、家庭豁免、甲流熔断 | — | **7/7 全部 PASS**（单时点 `2–13ms`） | **0** |
| **[`aliyun-gdb-public`](https://github.com/lonegunmanb/erya/tree/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/cases/aliyun-gdb-public)** | **IBM / 阿里云 GDB 官方公开数据集**（2,884 行 / **1,437 真实实体** / 437 时点；**零种子、零风险分、零相似边**） | `0` 命中 | **全库 1,437 个实体只响 1 次红灯，100% 精准命中核心 `PH3759` 与天价骗保单 `C4377`（\$9,987,487）**，距离放款死线**提前 48 小时**！ | **0** |
| **[`ctrl-normal-claims`](https://github.com/lonegunmanb/erya/tree/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/cases/ctrl-normal-claims)** | 独立隔离子 Agent：100% 正常理赔高压负样本（475 行 / 120 实体 / 7 大陷阱） | 误拦尿毒症患者 | **`wake_calls = 0`（7 大陷阱全扛住！）** | **0**（`0.0%`） |
| **[`ring-medical-resale`](https://github.com/lonegunmanb/erya/tree/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/cases/ring-medical-resale)** | 独立隔离子 Agent：黑诊所套现团伙 + `same_as` 换马甲重复报销（470 行 / 126 实体） | `0/4`（全冤枉好人） | **理赔拦截率 `100%`（4/4）**、**涉诈金额挽回率 `100%`（\$195,000 / \$195,000）**、**团伙揪出率 `100%`（4/4）**、提前量中位数 **`47.5h`** | **0** |

---

## 5. 自己动手复现（3 分钟跑通）

环境要求：**Python 3.10+**（仅标准库）+ **Go**。在 `examples/insurance/` 目录下执行：

```bash
cd examples/insurance

# 1. 跑 7 组原子机制自检（含 same_as 合并、cannot_link 回退、withdraw 消警、甲流熔断）
python verify.py

# 2. 在真实 erya Go 内核上对 7 组原子集做 100% 差分验证
python lab.py --erya ../..

# 3. 跑真实 IBM/阿里云公开数据集 + 高压负样本 + 黑诊所套现团伙盲测
python run_case.py run aliyun-gdb-public --erya ../..
python run_case.py run ctrl-normal-claims --erya ../..
python run_case.py run ring-medical-resale --erya ../..
```

详细记录与设计指纹见 [FINDINGS.md](https://github.com/lonegunmanb/erya/blob/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/FINDINGS.md)，规则源码见 [rules.mg](https://github.com/lonegunmanb/erya/blob/86bf8349d937af8b7b456d01eac79df9496745afa0051289bd5fb5954258b99b/examples/insurance/rules.mg)。
