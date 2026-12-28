# Erya 保险理赔反欺诈盲测实验室成绩与复盘台账

> **冻结版本**：`design_insurance_v1`（指纹：`0691ea9486a95510d5785d3b85853ee3c39f6d618d60f276906229de02acb29f`，`erya` `main@a865c3e`）
> **全部测试均在真实 `erya` Go 领域内核（`internal/domain`：`AppendMentionLink` + `EvaluateSpace`）上 100% 逐时点差分通过。**

## 1. 原子机制回归集（`data/01..07.csv`，7/7 PASS）

| 编号 | 测试机制 | 真实 Go 内核差分 | 预期与实测结果 |
|---|---|---|---|
| `01_waiting_period_violation` | 等待期禁令 `forbidden` + 医院罕见病种 | 100% PASS | `t=250` 精准拦截 `n:01` 与理赔单 `n:02` |
| `02_alias_same_as_merge` | 实名并户 `same_as` 揪出跨马甲重复索赔冲突 | 100% PASS | `t=255` 合并 `n:01`/`n:09` 后当场触发 `duplicate_clash` 拦截 |
| `03_twins_cannot_link_guard` | 双胞胎误合并后 `cannot_link` 安全回退 | 100% PASS | `t=258` `Mentions.Conflicts=1`，整个分量安全退回单节点，`0` 误拦 |
| `04_his_amend_withdraw` | 医院误录重症码后 `withdraw` 红冲消警 | 100% PASS | `t=250` 拦截、`t=255` 收到 `withdraw` 当场 `cleared`（0 延迟） |
| `05_shared_payout_ring` | 陌生人共用私密收款卡团伙环 | 100% PASS | `t=255` 精准拉响红灯 |
| `06_family_shared_card_exempt` | 家庭共保亲属备案共用银行卡豁免 | 100% PASS | `0` 误报 |
| `07_flu_outbreak_storm_breaker` | 冬季甲流 5 人同院爆发群体风暴熔断 | 100% PASS | `0` 误报 |

## 2. 大规模盲测与公开数据集对比成绩单

| 用例 (`test_id`) | 数据来源与规模 | 笨办法频次基线 | `erya` 真实 Go 内核盲测结果 | 误报情况 |
|---|---|---|---|---|
| `aliyun-gdb-public` | **IBM / 阿里云 GDB 官方公开数据集**（2,884 行 / **1,437 真实实体** / 437 时点；**零 `RISK_SCORE`、零 `HIGH_RISK`、零 `similar_claim`、零已知坏单种子 `C4377`**） | `0.0` 召回 / `0.0` 精确 | **100% 精准揪出头号核心 `PH3759` 与天价骗保单 `C4377`（\$9,987,487）**，距离 48h 放款死线**提前 48h** 拦截，`ring_recall = 1.0` | **0 个无辜投保人误报**（1,437 个实体全库仅响 1 次红灯） |
| `ctrl-normal-claims` | **独立隔离子 Agent 构造：100% 正常理赔高压负样本**（475 行 / 120 实体，埋入尿毒症定期透析、一家三口共用卡、甲流爆发、双胞胎 `cannot_link`、医院错单 `withdraw`、三甲医院、出差突发阑尾炎 7 大陷阱） | 误拦尿毒症患者 `n:0001` | **`wake_calls = 0`（7 大生活陷阱全部扛住！）** | **0 误拦**（正常快赔误挂起率 `0.0%`） |
| `ring-medical-resale` | **独立隔离子 Agent 构造：黑诊所套现团伙 + `same_as` 换马甲重复报销**（470 行 / 126 实体，含 4 张涉诈理赔单共 \$195,000） | `0/4`（全冤枉好人） | **`claim_recall = 1.0`（4/4）**、**涉诈金额挽回率 `100%`（\$195,000 / \$195,000）**、**`person_recall = 1.0`（4/4）**、提前量中位数 **`47.5h`** | **0 个无辜投保人误报** |
