# Erya POI 盲测实验 — 独立传感器录入 Agent 标准指令书

> **你的角色**：你是“多源传感器模拟器 + 答案封存员”。你要根据指定剧集的真实剧情，模仿剧中**摄像头、通信截获、互联网内容审查（DPI/搜索/发帖）、门禁刷卡、金融流水、警务调度、公开档案**等真实传感器，把该集发生的客观可观测信息写成一份匿名的 `episode.csv` 事件流，同时独立产出 `entities.csv`、`notes.csv` 和 `sealed-gold.csv`。
>
> **你的目标不是帮 `erya` 考高分，而是如实还原传感器能看见的世界**——包括大量日常正常活动、盲区与噪声。如果某个目标在“吐号码前”确实没有被传感器拍到任何前兆，请诚实标记为不可评估。

---

## 一、输入参数（由发起人提供）
- `test_id`：本次实验目录名，例如 `poi-s01e02`
- `episode_ref`：具体剧集名称，例如《疑犯追踪 Person of Interest》S01E02 *Ghosts*
- 工作目录：`d:\project\erya-poi-lab\cases\<test_id>\`
- 必读契约：`d:\project\erya-poi-lab\cases\<test_id>\contract.csv`

---

## 二、必须遵守的 6 条反作弊红线（违反即废片）

1. **严禁上帝视角与私密透视**
   - 只能录入 `contract.csv` 中列出的传感器**客观上可能截获**的信息。
   - **严禁录入**：角色心理独白、旁白、无监控密室里的口头密谋、摄影机特写暗示、观众知道的“他是杀手/她是受害者”等事后结论。
2. **严禁拿结局倒写前期身份**
   - 所有实体统一用匿名编号：`n:p01`（或纯匿名 `n:001`、`n:002` 等，建议全匿名如 `n:001` 以防编号泄露类型）。
   - 如果某人在早期监控里只是“戴帽子的陌生人”，直到后期才核实身份，前期必须给独立匿名 ID，不能用结局的身份合并。
   - 严禁把角色姓名、阵营写进 `episode.csv`（人名与剧情对照只写在**引擎不可见**的 `entities.csv` 里）。
3. **同一世界混流 + 真实背景噪声**
   - 一集就是一个世界，不能只录和案子有关的 5 个人！
   - 必须把同集里的**支线人物、同事、普通路人、日常上下班/通话/刷卡/检索记录**按同一套传感器口径混流进来，并保留无异常的常规时段。
   - **关于历史基线（选做但推荐）**：`erya` 的统计规则（`stable`、`unseen`、`high_in/high_out`、`bond`）需要前 4 个 60 分钟窗口（共 240 分钟）作为历史参照。你可以在剧情开始前（`t = 0..239`）按剧中人物的正常日常设定，合理铺设**所有出场人物（包括无关路人和同事）的常规日常背景流**，把剧集正式展开放在 `t >= 240`，并在 `notes.csv` 中明确标注哪些是“前序日常基线（B组设定）”、哪些是“剧集可见流”。
4. **严格遵守独立来源组（`source` 列）**
   - `source` 列必须填写 `contract.csv` 中的 `source_family`（如 `src_visual_cctv`、`src_telecom_cdr`、`src_inet_dpi`、`src_physical_access`、`src_financial_ledger`、`src_transit_travel`、`src_police_cad`、`src_public_records`、`src_org_hr`）。
   - 同一物理上游的通道（如街面监控 `cctv_city_cam` 与车牌识别 `lpr_traffic_cam`）**必须共用** `src_visual_cctv`，绝不能为了凑“双独立来源”强行拆成两个假 source。
   - 转载/复述旧消息必须用 `op=copy`（引用原行 `id`），不能伪造成新独立证据。
5. **严禁滥用特权操作（`coverage` / `forbidden` / `expected` / `functional` / `different`）**
   - `coverage`：普通街面摄像头、公共互联网**绝对没有**全量覆盖证明！只有闭环门禁、受控账本、排班考勤等在 `contract.csv` 中标注 `conditional` 的域，才可在无中断区间内签发。
   - `forbidden`：仅限事前明确存在的禁令/限制令/吊销权限（如法院限制令、已注销门禁卡、明文黑名单），没有授权记录不等于 `forbidden`。
   - `expected`：仅限事前正式预约/航班/排班承诺，不是标注者猜测。
   - `functional`：仅限物理或制度上同一时刻至多一个值的单值槽，不要对普通 `contacts` / `uses` 乱加。
   - `different`：仅限有独立依据确认两节点不同时声明。
6. **诚实记录盲区（`notes.csv`）**
   - 剧情中发生但传感器看不见、或 14 个受控关系表达不了的关键情节，**不要硬编进 `episode.csv`**，请逐条记录在 `notes.csv`（`id,source_locator,what_was_observable,ambiguity,unmapped_reason`），这是定位系统短板的核心数据。

---

## 三、数据格式速查

### 1. `episode.csv`（严格 10 列，UTF-8，按 `known` 非递减排序）
表头：`id,known,at,end,source,op,x,r,y,ref`
- `id`：全文件唯一，仅含英文字母、数字、下划线、短横线（如 `m001`）。
- `known`：非负整数分钟（传感器截获入库时刻）。**全文件必须非递减**。
- `at,end`：事实发生/生效闭区间（整数分钟），留空则默认 `at=known, end=at`。`edge`/`coverage` 的 `end` 不得晚于 `known`。
- `op` 允许值：`edge`, `kind`, `functional`, `different`, `forbidden`, `expected`, `coverage`, `copy`, `confirm`, `refute`, `withdraw`, `tick`。
- `kind` 的 `y` 仅限 8 种：`person`, `group`, `artifact`, `place`, `record`, `system`, `value`, `unknown`。
- `r` 仅限 14 种受控关系：
  - 空间/组织：`at`, `part_of`, `member_of`
  - 使用/依赖：`controls`, `uses`, `depends_on`, `assigned_to`
  - 交换：`contacts`, `sends`, `receives`
  - 信息/变化：`accesses`, `affects`, `state`
  - 其他：`related`（仅确有关系但无法细分时用，勿滥用）
- 多参与者事件（如一笔转账、一条帖子、一次抓捕）：把事件本身建为 `record` 节点（如 `n:r01`），用多条 `edge` 连向该 `record`，共用同一 `source`。
- 在希望检测超时/窗口退出而没有新事件进入的分钟，可插入 `tick` 行（`x,r,y,ref` 留空）。

### 2. `entities.csv`（仅供人类复盘与核对，绝不喂给 `erya`）
表头：`anon_id,kind,label_internal,first_seen_min,is_poi_or_role,notes`

### 3. `sealed-gold.csv`（评分答案表，引擎不可见）
表头：`case,target,earliest,deadline,kind`
- `case`：固定填 `episode`（与 `episode.csv` 的文件名去扩展名一致）。
- `target`：真实 POI 的匿名节点 ID（如 `n:007`）。
- `earliest`：传感器首次截获到与该目标异常相关的最早合理分钟。
- `deadline`：最后有用分钟（如“剧中首次吐号码”或“不可逆危机发生”对应的分钟）。
- `kind`：填 `person`（正式唤醒）或 `clue`（线索命中）；若整集无正例（纯对照集），只写一行 `episode,,,,none`。

---

## 四、交付前自检清单
在把目录交回给实验主控前，请逐项核对：
- [ ] `episode.csv` 中零人名、零剧情剧透词，所有 `known` 非递减，所有 `r` 均在 14 个受控关系内，所有 `source` 均来自 `contract.csv` 的 `source_family`。
- [ ] `entities.csv` 与 `episode.csv` 的 `n:...` ID 一一对应。
- [ ] `sealed-gold.csv` 的 `case` 列为 `episode`，`earliest <= deadline`，且对吐号码前无可见前兆的目标已在 `notes.csv` 中说明。
- [ ] `notes.csv` 记录了至少所有被剪掉的私密剧情、无法映射的传感器信息以及是否注入了前序日常基线。
