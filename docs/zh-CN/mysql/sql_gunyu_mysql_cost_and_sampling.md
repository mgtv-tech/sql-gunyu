# sql-gunyu 的 MySQL 成本估算与数据采样实现解析

在关系型数据库运维与架构演进中，SQL 优化往往面临一个关键痛点：**数据库内核优化器（CBO）是一个面向单次执行的决策黑盒**。它基于当前已经存在的物理索引和统计信息，为 SQL 选择一条当前看似最优的执行路径；但它不会主动告知用户“为什么选择该路径”、“这条 SQL 存在哪些语法或结构性反模式”，更无法在不建立真实索引的前提下，回答“如果新建某个复合索引，整条查询的执行代价会下降多少”。

为了解决这些高阶诊断与智能建议问题，`sql-gunyu` 构建了一套面向 MySQL 的**外部诊断与建议优化引擎**。在这套引擎中，最为核心的底层支柱便是：
1. **数据采样体系（Sampling Engine）**：在只读安全、低系统开销的前提下，从物理数据库中精准探测数据分布、列基数、直方图与代表性样本。
2. **成本估算体系（Cost Model Engine）**：模拟 MySQL 成本模型，综合考虑 I/O 吞吐、内存缓冲命中、CPU 算子开销与全查询拓扑，定量评估候选执行路径与假设索引（What-If）的相对收益。

本文脱离枯燥的函数调用栈与代码堆砌，以**文字解析、架构图示、算法推导与决策模型**的方式，全面剖析 `sql-gunyu` 中针对 MySQL 的成本估算与采样机制的实现原理。

---

## 一、双轮驱动：外部建议优化器的宏观架构

在探讨具体技术实现前，必须首先厘清 `sql-gunyu` 与 MySQL 内核优化器在定位上的本质差异。

```
┌── [MySQL 原生内核优化器 (CBO)] ──────────────────────────────────────────
│   输入：SQL 语法树 + 物理元数据 + 内存中的统计缓存
│   目标：寻找当前物理环境下耗时最少的执行计划
│   特点：必须立即产生执行计划并驱动底层存储引擎，不评估未创建的虚拟索引
└───┬──────────────────────────────────────────────────────────────────────
    │ 产生 Native EXPLAIN 与基线代价
    ▼
┌── [sql-gunyu 诊断建议引擎 (只读外脑)] ───────────────────────────────────
│   输入：SQL 文本 + AST + 原生计划 + 轻量采样样本 (PageSamples) + 列统计信息
│   运作：
│     1. 采样探针驱动：轻量级探测索引边界与数据分布，构建内存页样本集与直方图
│     2. 选择性梯级判定：Index Dive 模拟 -> 统计信息 -> 直方图 -> 启发式兜底
│     3. 成本矩阵核算：评估物理访问路径（单表扫描/索引扫描/覆盖/回表）开销
│     4. What-If 全局推演：引入虚拟候选索引，推演驱动表选择与 JOIN 算子总成本
│   产出：结构化诊断报告、归因分析、语义等价重写、高确定性推荐索引 DDL
└──────────────────────────────────────────────────────────────────────────
```

采样与成本估算构成了优化器的“感知系统”与“评价系统”：
- **采样系统负责“感知”真实世界的物理规律**：数据量有多大？列值是否严重倾斜？主键是否离散？
- **成本模型负责“评价”推演决策的优劣高低**：走全表扫描与走二级索引回表相比谁更快？嵌套循环连接是否优于哈希连接？

两者紧密协同的数据流图如下：

```
[MySQL 物理数据库 / 系统元数据]
  │
  ├─► [数据采样模块 (pkg/mysql/db)]
  │     │ • 智能挑选代表性采样索引
  │     │ • 物理区间边界安全探测
  │     │ • 随机探针采样 / 系统等距切片采样
  │     ▼
  │   [内存样本集 PageSamples]  +  [列直方图 Histogram]
  │     │                                │
  │     └────────────────┬───────────────┘
  │                      ▼
  ├─► [选择性与行数估算器 (Selectivity)]
  │     │ • 基于样本模拟 Index Dive / 直方图插值
  │     │ • 计算谓词选择性与过滤后行数估算
  │     ▼
  └─► [成本模型计算上下文 (pkg/mysql/cost)]
        │ • 注入系统变量 (BufferPool, PageSize, 成本常量)
        ▼
      [单表物理访问路径核算 (AccessPath)]
        │ • 评估 TableScan / IndexScan / 覆盖索引 / 回表代价
        │ • 产出单表候选算子代价矩阵
        ▼
      [全查询 What-If 假设评估 (Join / WholeQuery)]
        │ • 引入候选虚拟索引，推演连接顺序与全查询代价
        ▼
      [优化报告投射与高确定性建议交付]
```

---

## 二、数据采样体系：以微小开销洞察全表特征

### 2.1 采样引擎的核心诉求与约束

在生产环境中进行 SQL 诊断，绝不能为了获取统计信息而对业务数据库造成性能冲击。传统的 `SELECT COUNT(DISTINCT col)` 或大规模全表扫描会引发大量的磁盘 I/O，甚至锁住数据页、挤占 Buffer Pool。

因此，`sql-gunyu` 的采样引擎遵循三大核心原则：
1. **只读且受控**：仅通过轻量级只读查询获取有限样本，绝不锁表，单次采样耗时严格控制在毫秒级。
2. **定长区间切片**：无论数据表包含十万行还是数亿行，采样的“窗口跨度”和“采样页数”保持常数级别，保证采样开销不随表规模线性膨胀。
3. **结构化驻留**：将采样获取的真实数据行组织为内部的内存页样本（`PageSamples`），为后续的模拟 Index Dive、直方图构建和谓词评估提供一致的内存底座。

---

### 2.2 采样索引与探测前导列的选择矩阵

要获取具有代表性的数据样本，首先需要挑选一条最适合作为扫描“标尺”的物理索引。`sql-gunyu` 设计了一套**优先级阶梯判定算法**（Priority Matrix）：

```
[评估候选索引列表]
  │
  ├─► [是否为主键索引 (PK)?]
  │     ├─► [是: 单列主键] ──► [优先级 1: 最高评级 (物理连续、聚簇分布，首选)]
  │     └─► [否: 复合主键] ──► [优先级 4: 次选评级 (需解包多列边界)]
  │
  ├─► [是否为唯一索引 (UK)?]
  │     ├─► [是: 唯一索引] ──► [优先级 4: 无主键时的首要备选]
  │     └─► [否: 普通二级] ──► [优先级 5: 普通索引 / 前缀索引]
  │
  └─► [考量前导列的数据类型]
        ├─► [整数型 (Int / BigInt)] ──► 优先级加权 +0 (数值可计算区间与步长，最优)
        ├─► [浮点型 (Float / Decimal)] ─► 优先级加权 +1 (支持等距插值，次优)
        └─► [字符串 / 时间 / 其他] ──► 优先级加权 +2 或退化为 Offset 兜底
```

#### 优先级评级逻辑

1. **唯一性与聚簇优先**：
   - **单列主键（Primary Key）**：物理存储与聚簇索引强绑定，数据按主键顺序紧凑排列，寻址开销最小，基准优先级设定为 `1`。
   - **单列唯一索引（Unique Key）**：数据分布无重复值，范围探测确定性高，基准优先级设定为 `4`。
   - **复合主键 / 复合唯一键**：仅能依托复合键的第一列进行范围划分，优先级顺延至 `4` 与 `6`。
   - **普通二级索引**：基准优先级设定为 `7`（单列）或 `11`（复合）。
2. **数据类型惩罚项（Type Penalty）**：
   - **整数类型（TINYINT / INT / BIGINT）**：数字区间具备明确的连续性，可以通过数学差值直接推导步长与随机锚点，**无附加惩罚（+0）**。
   - **浮点类型（FLOAT / DOUBLE / DECIMAL）**：具备连续性，但在浮点精度边界与极小步长切分上存在舍入误差，**附加微小惩罚（+1）**。
   - **字符串与其他类型（VARCHAR / CHAR / BLOB）**：无法进行简单的数值步长算术运算，**附加惩罚（+2 或 +10）**。
3. **无索引兜底（NO_INDEX）**：
   - 若数据表无任何可用索引，则选取物理定义的第一个字段作为基准列，赋予最低优先级 `12`。

---

### 2.3 采样算法全景推演

确定了基准索引与排序列后，采样引擎首先发起单次轻量聚合查询，探明该列的极值边界：
$$\text{MIN}(\text{index\_col}) \quad \text{与} \quad \text{MAX}(\text{index\_col})$$

随后根据配置的方法，执行具体的采样调度。`sql-gunyu` 提供了两套主干算法与一套保底算法：

```
[采样调度路由中心]
  │
  ├─► 路由分支 1: [随机探针采样 (Random Dive)]
  │     适用：主键/数值列且数据量较大、分布离散
  │     流程：生成随机锚点 (Random Anchor) ──► 定长滑动窗口读取 (Fixed-Window Scan)
  │
  ├─► 路由分支 2: [等距系统采样 (Systematic)]
  │     适用：具有单调索引、需探测全表宏观均匀分布
  │     流程：全域划分等宽桶 (Bucket Partition) ──► 固定步长跨步切片 (Stride Slicing)
  │
  └─► 路由保底 3: [偏移量保底采样 (Offset Fallback)]
        适用：排序列为无索引列、长字符串或无法计算物理跨度
        流程：LIMIT offset, size 保底采样 (设置严格超时与行数上限，确保只读安全)
```

#### 1. 随机探针采样（Random Dive Algorithm）

该算法高度模拟 MySQL 存储引擎内部的随机下潜思想：
- **算法核心**：在 $[\text{MIN}, \text{MAX}]$ 的连续区间内，利用伪随机数发生器随机抽取 $N$ 个独立的起始位置（Random Start Point）。
- **窗口读取**：以每个随机起点作为下界，构造定长范围查询：
  $$\text{WHERE } \text{index\_col} \ge \text{random\_start} \quad \text{AND} \quad \text{index\_col} \le \text{random\_start} + \text{RangeSize} \quad \text{LIMIT } \text{RangeSize}$$
- **参数规格**：在默认配置下，单次范围大小 $\text{RangeSize} = 1000$ 行，跨版本统一采集 20 个区间（受 `DefaultMaxSampledRows = 20000` 约束）。
- **特征与优势**：各个采样点之间完全独立，符合统计学上的无偏采样（Unbiased Sampling），能够真实还原散列分布与局部倾斜。

#### 2. 等距系统采样（Systematic Fixed-Interval Sampling）

为了避免随机采样在极端运气下可能出现的“局部过度集中”或“长区间遗漏”，`sql-gunyu` 实现了等距系统采样算法：
- **算法核心**：计算数值跨度 $\Delta = \text{MAX} - \text{MIN}$，将其均匀切分为 $N$ 个等宽的步长区间（Step）。
- **确定性推进**：第 $i$ 个采样窗口的起点严格锚定在：
  $$\text{start}_i = \text{MIN} + i \times \left( \frac{\Delta}{N} \right)$$
- **特征与优势**：保证了采样跨度在整张表数据物理空间上的**全域均匀覆盖（Uniform Coverage）**。对于按自增 ID 持续写入、时间戳单调递增的典型业务表，系统采样能够稳定捕捉生命周期各阶段的数据特征，抗极值干扰能力极强。

#### 3. 偏移量保底采样（Offset Fallback）

当排序列属于无法进行数学区间运算的字符串类型，或者表上没有任何索引时，引擎退化为物理分页采样：
- 当表行数不超过 `DefaultMaxSampledRows`（默认 20,000 行）时，按估算总行数计算分页跨度，使用 `LIMIT page_size OFFSET k` 拉取受控样本。
- 当表行数超过 `DefaultMaxSampledRows` 时，拒绝执行大 `OFFSET` 扫描，直接安全退化为目录统计（返回空样本），避免在大表非数值主键场景触发 $O(N)$ 级深度分页扫描 I/O。

---

### 2.4 样本载体：内存页样本集（PageSamples）的设计

采样返回的数据行不会被丢弃，也不会简单压缩为单一数字，而是结构化保存在内存中的 `PageSamples` 对象中。

```
┌── [PageSamples 内存驻留结构] ─────────────────────────────────────────────
│
│  PageSample #1 (PageNumber: 0, Records: 1000)
│  -------------------------------------------------------------------------
│  行号    id (主键)    user_id     status       created_at
│  Row 1   10023        884812      'SUCCESS'    2026-03-01 10:00:00
│  Row 2   10024        991204      'PENDING'    2026-03-01 10:01:15
│  ...     ...          ...         ...          ...
│
│  PageSample #2 (PageNumber: 1, Records: 1000)
│  -------------------------------------------------------------------------
│  Row 1   542010       884812      'FAILED'     2026-06-15 14:20:00
│  ...     ...          ...         ...          ...
│
│  ... 持续采样加载至 PageSample #20 (总计受检样本行: 20,000 行)
└───────────────────────────────────────────────────────────────────────────
```

`PageSamples` 在架构中扮演着承上启下的角色：
1. **真实多列关联性保留**：单次采样拉取整行数据，保留了同一行中不同列之间的天然相关性（例如 `status` 与 `created_at` 的隐式关联）。
2. **零成本重复探测**：后续在评估 WHERE 条件中不同的过滤值组合时，优化器只需在内存中的 `PageSamples` 上进行线性遍历计数，完全脱离与物理数据库的交互。

---

### 2.5 MySQL 8.0 直方图（Histogram）自适应构建

在 MySQL 8.0 中，数据统计引入了列直方图（Histograms）。直方图能够以极小的空间存储某一列在全表中的值分布曲线，尤其适用于**没有索引但经常出现在查询条件中的非唯一列**（如性别、订单状态、分类标签）。

`sql-gunyu` 基于采集到的 `PageSamples`，在内存中直接复现了 MySQL 8.0 直方图的构造逻辑。

#### 1. 单值直方图 vs. 等高直方图自适应切换

直方图构造器首先对样本中目标列的所有取值进行去重统计，得到样本中的基数（NDV, Number of Distinct Values）。随后根据用户指定的桶数量（默认为 100 个桶）进行智能决策：

```
[获取目标列去重值集合 (Distinct Values)]
  │
  ▼
[判定：样本去重值数量 NDV <= 设定桶数 N (默认 100)?]
  │
  ├─► [是] ──► 切换为 【单值直方图 (Singleton)】
  │             • 结构特点：一值一桶 (1 Value per Bucket)
  │             • 边界定义：桶下界 = 桶上界 (LowerBound = UpperBound)
  │             • NDV 统计：每个桶的唯一值固定为 1
  │             • 适用场景：低基数离散列 (如 status 枚举、type 类别码)
  │             • 估算机制：等值点查命中即得精确累积频次
  │
  └─► [否] ──► 切换为 【等高直方图 (Equi-height)】
                • 结构特点：等分位数切片 (Equal-Frequency Buckets)
                • 边界定义：下界与上界代表一个连续取值区间 [Lower, Upper]
                • NDV 统计：记录每个桶内的不同值个数与总频数
                • 适用场景：高基数连续列 (如 created_at 时间、amount 金额)
                • 估算机制：桶内假设数据均匀分布，采用线性插值 (Linear Interpolation)
```

- **单值直方图（Singleton Histogram）**：
  若唯一值总数不超过桶数（例如只有 10 种订单状态，而桶有 100 个），则为每一个具体的值分配一个专属桶。每个桶记录该值在样本中的**累积频次占比（Cumulative Frequency）**。此模式下，等值查询的选择性估算误差为零。
- **等高直方图（Equi-height Histogram）**：
  若唯一值总数超过桶容量（例如连续的用户余额或注册时间），则将样本值从小到大排序，将数据等分为 100 份。每个桶跨越一段取值区间 $[\text{LowerBound}, \text{UpperBound}]$，桶内保存该区间的累积频次以及桶内包含的唯一值数量。

#### 2. 类型感知与 42 字符规则截断机制（HistogramComparator）

在比较直方图边界值时，字符串排序规则（Collation）对选择性计算至关重要。`sql-gunyu` 实现了高保真的 `HistogramComparator`：
- **四类数据模型抽象**：将列类型归一化为数值（Numeric）、字符串（String）、日期时间（Datetime）与二进制（Binary）。
- **42 字符截断规则**：严格遵循 MySQL 源码实现，直方图在处理长文本字符串和二进制比对时，**仅截取前 42 个字符**计算分布位置，规避超长字符串比对的性能惩罚。
- **大小写与排序规则感知**：解析表字段的 `Collation`（如 `utf8mb4_general_ci` 或 `utf8mb4_bin`），在 Go 运行时调用底层语言包完成大小写敏感或不敏感的比对，确保桶内线性插值计算出的选择性与 MySQL 原生行为完全一致。

---

## 三、成本估算模型：物理代价的量化度量

### 3.1 成本模型的定位与常数矩阵

优化器计算出的“Cost”并不是运行 SQL 的真实物理秒数，而是**优化器用来在多个物理候选方案之间比较优劣的相对无量纲标尺（Cost Metric）**。

`sql-gunyu` 在 `pkg/mysql/cost` 中完整内化了 MySQL 的成本常数体系，并依据目标数据库的版本动态切换常量配置：

| 成本维度 | 成本常数项名称 | MySQL 5.6/5.7 默认值 | MySQL 8.0+ 默认值 | 物理业务含义 |
|---|---|---|---|---|
| **存储引擎层 (Engine)** | `MemoryBlockReadCost` | 0.25 | 0.25 | 从内存 Buffer Pool 读取一个 16KB 数据页的代价 |
| **存储引擎层 (Engine)** | `IOBlockReadCost` | 1.00 | 1.00 | 从底层物理磁盘读取一个 16KB 数据页的代价 |
| **Server 计算层** | `RowEvaluateCost` | 0.20 | 0.10 | CPU 检验一行数据是否符合 WHERE 条件的计算代价 |
| **Server 计算层** | `KeyCompareCost` | 0.10 | 0.05 | CPU 比较两个索引键值大小的计算代价 |
| **临时表开销** | `MemoryTempTableCreateCost` | 1.00 | 1.00 | 在内存中创建一张内部临时表的固定启动开销 |
| **临时表开销** | `MemoryTempTableRowCost` | 0.10 | 0.10 | 向内存临时表中写入/读取一行数据的操作开销 |
| **临时表开销** | `DiskTempTableCreateCost` | 40.00 | 20.00 | 创建磁盘内部临时表的开销（8.0 减半） |
| **临时表开销** | `DiskTempTableRowCost` | 1.00 | 0.50 | 磁盘临时表单行读写开销（8.0 减半） |

> **版本兼容性设计**：MySQL 5.6 原生并不支持通过 `mysql.server_cost` 表动态配置常量。`sql-gunyu` 内部采用 `InternalCostProfileMySQL56` 配置文件，复用成熟的 5.7 数值进行推演，并在输出报告中显式注明该常量属于内部模拟标尺，杜绝用户将其与原生 EXPLAIN 的缺失字段混淆。

---

### 3.2 内存缓存感知模型（Buffer Pool Interpolation）

在传统的简化成本估算中，很多工具粗暴地假设“所有页面读取都是磁盘 I/O（Cost=1.0）”或“所有页面都在内存中（Cost=0.25）”。这会导致严重的模型失真：在配置了大容量 Buffer Pool 的服务器上，全表扫描被极度高估；而在冷数据大表上，二级索引点查的回表代价又被严重低估。

`sql-gunyu` 实现了**动态内存缓存感知模型**（`estimateInMemoryBuffer` 与 `pageReadCost`）：

```
    内存驻留比例 (in_mem_est)
         1.0 ┬──────────────────────┐
             │                      │
             │                      └───┐
             │                          └───┐
             │                              └───┐
         0.0 ┴──────────────────────────────────┴────────> 数据文件大小 / BufferPool 大小
             0%                    20%         100%
             [完全全缓存区]         [线性插值衰减区]    [完全冷数据区]
             (单页读取代价值: 0.25) (0.25 ~ 1.00 平滑过渡) (单页读取代价值: 1.00)
```

#### 算法推演

1. **计算内存占比系数**：
   $$\text{PercentOfMem} = \frac{\text{TableDataFileLength}}{\text{BufferPoolSize}}$$
2. **三段式判定曲线**：
   - **完全驻留区（$\text{PercentOfMem} \le 0.20$）**：若整张表的大小不足 Buffer Pool 总容量的 20%，系统认定该表的高频热点页面极大概率常驻内存，内存驻留比例 $\text{Ratio}_{\text{mem}} = 1.0$。
   - **完全冷读区（$\text{PercentOfMem} \ge 1.00$）**：若单表体积已经超越整个 Buffer Pool 容量，页面轮转淘汰剧烈，命中率骤降，认定为纯磁盘读取，$\text{Ratio}_{\text{mem}} = 0.0$。
   - **线性插值过渡区（$0.20 < \text{PercentOfMem} < 1.00$）**：遵循平滑衰减曲线：
     $$\text{Ratio}_{\text{mem}} = 1.0 - \frac{\text{PercentOfMem} - 0.20}{1.00 - 0.20}$$
3. **复合页读取成本公式（`pageReadCost`）**：
   对于需要读取的 $P$ 个物理页面，将其拆解为内存读与磁盘读两部分：
   $$P_{\text{mem}} = P \times \text{Ratio}_{\text{mem}}, \quad P_{\text{disk}} = P - P_{\text{mem}}$$
   $$\text{Cost}_{\text{page}} = P_{\text{mem}} \times \text{MemoryBlockReadCost} + P_{\text{disk}} \times \text{IOBlockReadCost}$$

---

### 3.3 单表物理访问路径成本核算

当优化器评估单张表的读取方案时，会枚举所有合法的候选物理访问路径（Access Paths），并为每种路径精细计算 I/O 成本与 CPU 成本。

```
[物理访问路径候选空间 (AccessPath)]
  │
  ├─► [主键 / 唯一键点查 (const / eq_ref)]
  │     • I/O 代价：B+ 树高度 (Height) × 内存单页读代价
  │     • CPU 代价：单行键值比对与行读取代价 (1 × row_evaluate_cost)
  │     • 代价特征：最小物理开销基准 (通常 Cost < 2.0)
  │
  ├─► [全表扫描 (TableScan / ALL)]
  │     • I/O 代价：全表数据总页数 (DataPages) × 复合单页代价 (in_mem_est 插值)
  │     • CPU 代价：全表行数 (TotalRows) × 谓词条件评估代价
  │     • 代价特征：随表规模线性单调递增，大表代价极高
  │
  └─► [二级索引扫描 (IndexScan)]
        │
        ├─► [分支 A: 覆盖索引 (Index-Only)]
        │     • I/O 代价：仅扫描索引 B+ 树叶子页 (IndexLeafPages) × 单页代价
        │     • CPU 代价：扫描索引行数 × 索引键过滤代价
        │     • 代价特征：无需回表访问主表聚簇索引，零二次 I/O 放大
        │
        └─► [分支 B: 非覆盖回表 (Secondary Lookup)]
              • I/O 代价：索引叶子页扫描 + [回表行数 × 聚簇因子折算页数]
              • CPU 代价：索引过滤开销 + 主表行反查评估开销
              • 代价特征：当过滤率较差（回表行数多）时，离散回表将触发熔断惩罚
```

#### 1. 主键 / 唯一键点查（Const / eq_ref）

- **适用场景**：通过主键或唯一索引进行等值查询（如 `WHERE id = 123`），且选择性极高（低于 0.1%）。
- **代价公式**：
  $$\text{IOCost} = \text{TreeHeight} \times \text{MemoryBlockReadCost} + 1.0 \times \text{MemoryBlockReadCost}$$
  $$\text{CPUCost} = 1 \times \text{RowEvaluateCost}$$
  通过 B+ 树层级索引节点快速下潜，仅需读取 1 个叶子数据页和单行 CPU 检验，代价通常小于 1.0。

#### 2. 全表扫描（Table Scan, ALL）

- **适用场景**：无可用索引，或过滤条件选择性差导致走索引不如直接扫表。
- **代价公式**：
  $$\text{IOCost} = \text{pageReadCost}(\text{TotalPages}, \text{DataLength}, \text{BufferPoolSize})$$
  $$\text{CPUCost} = \text{TotalTableRows} \times \text{RowEvaluateCost}$$
  $$\text{TotalCost} = \text{IOCost} + \text{CPUCost}$$
  物理引擎需要连续扫描数据段的所有页面，并对表中的每一行数据执行一次 CPU 条件求值。

#### 3. 覆盖索引扫描（Covering Index, Index-Only Scan）

- **适用场景**：查询所需的所有列（包括 SELECT 投影列、WHERE 条件列、ORDER BY 列）均已包含在二级索引中，**完全无需回表访问主表聚簇索引**。
- **叶子页容量核算（`indexOnlyReadCost80`）**：
  覆盖索引无需读取整行数据，其存储密度远高于主表聚簇页。`sql-gunyu` 模拟 MySQL 计算索引页容积：
  $$\text{KeysPerBlock} = \left\lfloor \frac{\text{BlockSize}/2}{\text{KeyLength} + \text{RowIDLength}} \right\rfloor + 1$$
  $$\text{ReadPages} = \frac{\text{EstimatedRows} + \text{KeysPerBlock} - 1}{\text{KeysPerBlock}}$$
  $$\text{IOCost} = \text{ReadPages} \times \text{IOBlockReadCost}$$
  由于无需回表，I/O 仅发生在连续的索引叶子节点上，成本呈数量级下降。

#### 4. 二级索引非覆盖扫描与回表（Secondary Index Lookup）

- **适用场景**：二级索引包含查询的部分列，命中索引后必须依据主键 RowID 回表检索完整行。
- **聚簇因子与随机 I/O 折算（`secondaryLookupPages`）**：
  二级索引中相邻的记录，其主键在物理主表中**并不一定是连续存放的**。如果物理行极度离散，每一次回表都将触发一次随机单页 I/O；如果物理行排列紧凑（聚簇因子高），多次回表可能命中同一数据页。
  `sql-gunyu` 引入聚簇因子（Cluster Factor, $C \in [0, 1]$）进行平滑计算：
  $$\text{Pages}_{\text{seq}} = \left\lceil \frac{\text{LookupRows}}{\text{RowsPerPage}} \right\rceil, \quad \text{Pages}_{\text{rand}} = \text{LookupRows}$$
  $$\text{LookupPages} = \text{Pages}_{\text{seq}} + (\text{Pages}_{\text{rand}} - \text{Pages}_{\text{seq}}) \times C$$
  回表 I/O 开销直接与 $\text{pageReadCost}(\text{LookupPages})$ 绑定。
- **物理防抖上限机制（Worst Seeks Threshold）**：
  在 MySQL 经典优化器设计中，为了防止二级索引由于基数估算失真而导致回表成本无界发散，设置了 `worst_seeks` 保护机制：**二级索引回表的总 I/O 成本绝对不会超过全表扫描的 I/O 成本**。`sql-gunyu` 完整内化了该防御设计，当回表代价超过全表扫代价时，强行以全表扫描 I/O 代价封顶。
- **索引条件下推（ICP, Index Condition Pushdown）收益度量**：
  若存在可在二级索引层直接过滤的附加谓词，引擎在回表前先执行 ICP 过滤，回表行数被削减为 $\text{RowsAfterICP}$，使回表代价显著降低。

---

## 四、谓词选择性与行数估算阶梯

在整个成本估算链条中，**选择性（Selectivity, 取值范围 $0.0 \sim 1.0$）是决定全局决策走向的核心杠杆**。选择性决定了索引扫描将产生多少行，进而决定回表次数、临时表体积以及多表 JOIN 的放大比例。

针对 MySQL 环境，`sql-gunyu` 构建了一套严密的**五层选择性递进估算阶梯（Selectivity Priority Ladder）**：

```
[开始评估谓词选择性 (Selectivity Pipeline)]
  │
  ├─► 第一阶：[Index Dive 样本模拟]
  │     • 前提：范围条件数 < dive_limit 且存在内存 PageSamples 样本页
  │     • 命中 ──► 直接统计样本命中比例作为选择性并外推全表
  │     • 未命中 ──► 进入第二阶
  │
  ├─► 第二阶：[索引物理统计信息 (Index Statistics)]
  │     • 前提：查询条件命中物理索引前缀列
  │     • 命中 ──► 使用 records_per_key / Cardinality 计算等值基数
  │     • 未命中 ──► 进入第三阶
  │
  ├─► 第三阶：[列直方图统计 (Histogram)]
  │     • 前提：MySQL 8.0+ 收集了列直方图 (Singleton 或 Equi-height)
  │     • 命中 ──► 单值直方图查桶频次，等高直方图区间线性插值
  │     • 未命中 ──► 进入第四阶
  │
  ├─► 第四阶：[列级唯一值基数 (Column NDV)]
  │     • 前提：元数据中存在该列的近似唯一值数量 (NDV)
  │     • 命中 ──► 基于均匀分布假设推算：Selectivity = 1.0 / NDV
  │     • 未命中 ──► 进入第五阶
  │
  └─► 第五阶：[经验启发式兜底系数 (Heuristic Fallback)]
        • 兜底：无任何样本与统计数据可用时的保守估计
        • 规则：等值 (=) 取 0.1，不等/范围 (>/<) 取 0.33，BETWEEN 取 0.11
```

---

### 4.1 第一阶：基于内存样本的 Index Dive 模拟

在真实 MySQL 内核中，对于等值查找（如 `col = 'A'` 或 `col IN ('A', 'B')`），如果条件数量不多，优化器会直接下潜到存储引擎 B+ 树中调用 `handler::records_in_range()` 获取精准行数，这称为 **Index Dive**。

`sql-gunyu` 不可能频繁向物理库发送潜行探测，而是**利用预先采集的 `PageSamples` 在内存中模拟该行为**：

```
[查询条件: status = 'FAILED']
  │
  ▼
┌── [内存 PageSamples 快速遍历推演] ─────────────────────────────────────────
│
│  Page 1 (1000 行)  命中: 12 行
│  Page 2 (1000 行)  命中: 8 行
│  ...
│  Page 20 (1000行)  命中: 15 行
│
│  累加统计聚合：
│  • 匹配总样本数 (SampledMatches) = 240 行
│  • 受检总样本数 (TotalSampled)   = 20,000 行
└──┬────────────────────────────────────────────────────────────────────────
   │
   ▼
计算样本选择性并线性外推到全表:
             SampledMatches           240
Selectivity = ─────────────── = ─────────────── = 0.012 (1.2%)
              TotalSampled          20,000

EstimatedRows = TotalTableRows × Selectivity = 10,000,000 × 0.012 = 120,000 行
```

#### 阈值守门员机制（`eq_range_index_dive_limit`）

Index Dive 精度极高，但当 IN 列表元素极多时（例如 `WHERE id IN (1, 2, ..., 1000)`），探测开销会剧烈反弹。MySQL 官方为此设置了系统变量 `eq_range_index_dive_limit`。

`sql-gunyu` 严格尊重该限制规则：
- **阈值约定**：优先读取物理表采集到的系统变量值；若未显式配置，**MySQL 5.6 默认使用 10，MySQL 5.7 与 8.0 默认使用 200**。
- **熔断判定**：成本模型假设正向 `IN` 的非 NULL 字面值互不重复，直接使用提取出的值估算选择率和探测数。输入包含重复值时，估算可能偏高。复合索引按连续等值前缀展开探测组合。探测数严格低于阈值时继续匹配下一列的范围条件，达到阈值时在当前 `IN` 列停止前缀展开并改用统计估算。

---

### 4.2 第二阶：索引统计信息（`records_per_key`）

当条件数量超出 Dive 阈值，或缺乏样本页时，系统回退至索引元数据。
- MySQL 在 `SHOW INDEX` 或 `information_schema.STATISTICS` 中为每个索引前缀维护了 `Cardinality`（基数）。
- 每一个唯一值对应的平均记录行数为：
  $$\text{RecordsPerKey} = \frac{\text{TotalRows}}{\text{Cardinality}}$$
- 由此推导单个等值条件的选择性为：
  $$\text{Selectivity} = \frac{\text{RecordsPerKey}}{\text{TotalRows}} = \frac{1.0}{\text{Cardinality}}$$

---

### 4.3 第三阶：列直方图（Histogram）区间精细插值

对于非索引列，或者数据倾斜严重、平均值无法代表真实情况的场景，优化器求助于 MySQL 8.0 直方图。

#### 1. 单值直方图（Singleton）求值
直接在排好序的单值桶列表中执行二分查找。若精确命中某个桶，其选择性即为当前桶的累积频次减去前一桶的累积频次：
$$\text{Selectivity} = \text{Freq}_i - \text{Freq}_{i-1}$$

#### 2. 等高直方图（Equi-height）桶内线性插值
对于范围查询（如 `WHERE balance BETWEEN 500 AND 1500`），条件可能横跨多个桶：

```
    Bucket k-1                     Bucket k                    Bucket k+1
[                ]   [  LowerBound ──────── UpperBound  ]   [                ]
                            │                    │
                            ▼                    ▼
                      LeftValue=500        RightValue=1500
```

- **全包含桶**：区间完全覆盖的中间桶，直接将其频次区间 $[\text{Freq}_{start}, \text{Freq}_{end}]$ 计入结果。
- **边缘切割桶**：利用 `HistogramComparator` 计算查询值在边缘桶内的归一化相对位置 $Pos \in [0.0, 1.0]$，按比例提取部分频次，保证了连续范围过滤估算的平滑性。

---

### 4.4 第四阶与第五阶：基数估算与经验启发式兜底

当上述物理与统计证据均不存在时，系统依次回退到基数估计与经典启发式常数：
- **第四阶（Column NDV）**：若仅知道列的唯一值个数，则按等概率分布假设：$\text{Selectivity} = \frac{1}{\text{NDV}}$。
- **第五阶（Heuristics Constants）**：内置 MySQL 经典常量（遵循 `sql/item.h` 规范）：
  - **等值条件（Equality）**：默认保留 10% 的数据（`COND_FILTER_EQUALITY = 0.1`）。
  - **不等范围条件（Inequality, > / <）**：默认保留 1/3 的数据（`COND_FILTER_INEQUALITY = 0.3333`）。
  - **闭区间条件（BETWEEN）**：默认保留 1/9 的数据（`COND_FILTER_BETWEEN = 0.1111`）。
  - **IN 列表上限（IN_MAX_FILTER）**：IN 列表的选择性按元素个数线性累加，但设置了 **50% 的硬性上限（0.5）**。

---

## 五、关系操作与全查询工作量模型（Join & Whole-Query Costing）

单表访问路径的成本仅仅是基石，在实际复杂的业务 SQL 中，往往包含多表连接（JOIN）、派生表物化、GROUP BY 聚合与 ORDER BY 排序。

`sql-gunyu` 在 `pkg/mysql/cost` 中实现了全查询工作量模型（`whole-query-work-v4`），全面覆盖各种高级算子。

### 5.1 多表连接（JOIN）算子成本推演

```
┌── [拓扑 A：嵌套循环连接 (Nested-Loop Join, NLJ)] ─────────────────────────
│   [驱动表 Outer]
│         │ 产出 N 行
│         ▼
│   ┌─── 循环遍历 N 次 ──────────────────────────────
│   │    每次参数化点查被驱动表
│   └───► [被驱动表 Inner] (走主键 / 二级索引点查)
│
│   核心代价模型：
│   TotalCost = OuterCost + N × InnerLookupCost
│   • 优势：当外表过滤后行数 N 很小且内表有高效索引时，总代价极低且可流式返回
│   • 劣势：若 N 较大或内表无索引，将退化为全表笛卡尔积扫描，代价剧增
└───

┌── [拓扑 B：哈希连接 (Hash Join)] ─────────────────────────────────────────
│   [构建表 Build] (小结果集表)
│         │ 产出 M 行
│         ▼
│   ┌─── 内存构建阶段 (Build Phase) ─────────────────
│   │    在内存中以关联键构建 Hash 表
│   └───► 内存 Hash Map 就绪
│
│   [探针表 Probe] (大结果集表)
│         │ 顺序流式扫描每行，并在 Hash 表中快速检索比对
│         ▼
│   ┌─── 探针比对阶段 (Probe Phase) ─────────────────
│   │    哈希匹配成功则组装输出结果行
│   └───► 产出最终 JOIN 结果行
│
│   核心代价模型：
│   TotalCost = BuildCost + ProbeCost
│             + BuildRows × (KeyCost + RowCost)
│             + ProbeRows × KeyCost + MatchRows × EvalCost
│   • 优势：适合无索引大表等值关联，顺序流式 I/O 吞吐显著高于离散随机点查
│   • 劣势：构建表数据量超过 join_buffer_size 时将触发磁盘分片换页
└───
```

#### 1. 经典嵌套循环连接（Nested Loop Join, NLJ）

- **执行特征**：驱动表（Outer）每返回一行数据，就利用连接谓词对被驱动表（Inner）执行一次参数化检索。
- **代价核算模型**：
  $$\text{Executions} = \max(\text{CostRows}_{\text{outer}}, 1)$$
  $$\text{TotalCost} = \text{TotalCost}_{\text{outer}} + \text{Executions} \times \text{TotalCost}_{\text{inner\_lookup}}$$
  $$\text{RowsExamined} = \text{RowsExamined}_{\text{outer}} + \text{Executions} \times \text{RowsExamined}_{\text{inner\_lookup}}$$
  如果被驱动表的连接字段有高效的索引（`ref` 或 `eq_ref`），$\text{TotalCost}_{\text{inner\_lookup}}$ 极小，NLJ 表现出色；若被驱动表无索引，内表将重复执行全表扫描，总成本将呈乘积爆炸。

#### 2. 批处理键访问（Batched Key Access, BKA / MRR）

- **执行特征**：MySQL 针对 NLJ 回表随机 I/O 的优化机制。在对内表进行点查前，先将驱动表的多行连接键攒入 `join_buffer` 中进行排序，然后通过 Multi-Range Read (MRR) 接口向存储引擎按主键顺序批量读取。
- **代价核算模型**：
  - **批次划分**：根据分配的 Join Buffer 字节数计算批处理容量：
    $$\text{BatchRows} = \min\left( \frac{\text{BKAJoinBufferBytes}}{48}, \frac{\text{MRRBufferBytes}}{16} \right)$$
  - **排序计算代价**：在内存中对批次内的键进行快速排序，引入比较代价：
    $$\text{SortWork} = \text{OuterRows} \times \log_2(\text{BatchRows}) \times \text{KeyCompareCost} \times 0.15$$
  - **MRR 聚簇读收益**：利用聚簇因子模型折算顺序化读取后的 I/O 节省，精准评估是否建议开启 BKA 优化。

#### 3. 哈希连接（Hash Join）

- **执行特征**：MySQL 8.0.18+ 引入的核心连接机制。选取较小的表作为 Build 端在内存中构建哈希表，另一张表作为 Probe 端顺序扫描并计算哈希值进行匹配。
- **全查询工作量模型（`whole-query-work-v4`）精细核算**：
  $$\text{Work}_{\text{build}} = \text{BuildRows} \times (\text{KeyCompareCost} \times \text{PredCount} + \text{MemoryTempTableRowCost})$$
  $$\text{Work}_{\text{probe}} = \text{ProbeRows} \times (\text{KeyCompareCost} \times \text{PredCount})$$
  $$\text{Work}_{\text{match}} = \text{OutputRows} \times \text{RowEvaluateCost}$$
  $$\text{TotalCost} = \text{Cost}_{\text{build}} + \text{Cost}_{\text{probe}} + \text{Work}_{\text{build}} + \text{Work}_{\text{probe}} + \text{Work}_{\text{match}}$$
  清晰界定了哈希表构建、键比对和结果行匹配的三阶段开销，对于等值大表关联，能够精准体现 Hash Join 相比无索引 NLJ 的巨大性能优势。

---

### 5.2 派生表物化、排序与聚合代价

对两层相关 `EXISTS` 的 `ORDER BY ... LIMIT`，整句模型会比较按外表索引顺序探测的代价。每层探测至多允许一个关联条件的父列随探测变化，其余关联条件需要由父表上的常量等值谓词固定。多个关联条件同时变化时，单列 NDV 无法给出键组合数，模型沿用其他候选计划。依赖 InnoDB 隐式主键后缀提供顺序时，需要快照明确记录会话已启用 `use_index_extensions`。

探测层的本地 `VARCHAR = 字符串字面量` 谓词优先使用 singleton 直方图。缺少 singleton 时，列和字面量都使用 `utf8mb4`，且谓词遵从列的 `utf8mb4_bin` 或 `utf8mb4_0900_bin` 排序规则，才用有效 UTF-8 页样本估算边际频率。分子是完整值匹配的样本行数，分母含观测到的 SQL NULL。`utf8mb4_bin` 比较时忽略尾随 U+0020，`utf8mb4_0900_bin` 保留。缺列、类型或编码无效、排序规则不受支持以及零观测命中均继续沿用常规候选。页样本的边际频率不提供联合选择率或排序前缀中的命中位置。

复合排序中，如果等值谓词已固定其余排序列，索引只需为一个变化列提供所需顺序。例如，`WHERE tenant_id = 1001 ORDER BY tenant_id ASC, id DESC` 可以利用有效键序 `(tenant_id, id)`。`tenant_id IN (1001, 1002)` 包含两个取值，同一键序无法保证全局按 `id` 排序。相关键仍需为非空整数，类型比较保留整数种类与有符号性，忽略显示宽度。

整句推荐模型对 SELECT 列表中直接投影的单表等值相关标量子查询按外层输出行计费。外层过滤、排序和 LIMIT 决定输出行数。每次探测各自承担内层扫描或索引查找、聚合和排序的工作。内层 LIMIT 只有在绑定完整筛选条件且访问路径满足完整排序时，才可在流式探测中减少工作。Agent 报告的访问行数按单次探测展示，整句成本和扫描行数包含所有探测。MySQL EXPLAIN 校准沿用原有根成本口径。

1. **派生表（Derived Table）与 CTE 物化**：
   - 当子查询无法内联（Inline）重写为 JOIN 时，必须物化到内部临时表。
   - 写入成本：$\text{CreateCost} + \text{Rows} \times \text{MemoryTempTableRowCost}$。
   - 读取成本：上层算子扫描物化表所产生的行读取代价。
2. **GROUP BY 聚合算子**：
   - 估算聚合后的去重组数（通过查询各分组列的 NDV 进行组合推导）。
   - 核算聚合计算工作量：$\text{InputRows} \times \text{AggregateFuncCount} \times \text{RowEvaluateCost}$。
3. **ORDER BY 排序（Filesort）**：
   - 模拟经典优化器的排序缓冲模型。若查询无法利用索引的物理顺序直接输出有序流，则必须产生 Filesort。
   - 在 MySQL 8.0 经典 EXPLAIN 校准模式中，排序操作保持与参与排序行数成正比的 `estimateSortCost80` 口径；在整句推荐模式（`WholeQueryCost`）中，排序工作量按 $\Theta(N \log_2 N)$ 比较与行移动开销核算，并在 `rows * AvgRowLength > sort_buffer_size` 时追加外部归并溢写 I/O 开销。
   - 单表及保序 `INNER`/`OUTER JOIN` 的 `ORDER BY ... LIMIT` 索引推荐按整句工作量比较候选。索引（含 NLJ 保序驱动）提供完整顺序时，模型按通过剩余过滤条件的行数估计凑够 `OFFSET + LIMIT` 所需的扫描量，保留启动成本并缩减运行成本；需要 filesort 时按完整输入行数计费。
   - 排序能力的判断不依赖是否存在 `LIMIT`。若已有索引缺少方向或前缀长度信息，且这些信息会影响排序能力，则将比较标为不可评估，避免把信息不足算成候选收益。`SQL_CALC_FOUND_ROWS` 保留全量扫描和成本；提前停止估算仍依赖剩余过滤条件在扫描方向上均匀分布的假设。

---

## 六、协同闭环：从物理采样到虚拟索引 What-If 推演

理解了采样与成本估算的各自实现后，我们可以通过一个完整的工程闭环，观察两者如何在一次真实的优化诊断中发挥合力。

```
┌── [收到待诊断 SQL] ───────────────────────────────────────────────────────
│   SELECT * FROM orders
│   WHERE user_id = 8848 AND status = 'COMPLETED'
│   ORDER BY created_at DESC LIMIT 20;
└───┬───────────────────────────────────────────────────────────────────────
    │
    ▼
┌── [步骤 1: 物理感知 (数据采样层)] ────────────────────────────────────────
│   1. 元数据探测：orders 表当前仅有主键 id，无复合索引
│   2. 采样调度：以主键为锚点拉取 20 个 PageSamples (共计 20,000 行样本)
│   3. 样本统计：user_id = 8848 命中 5 行 (0.005%)，status = 'COMPLETED' 占 80%
└───┬───────────────────────────────────────────────────────────────────────
    │
    ▼
┌── [步骤 2: 基线评估 (成本模型层)] ────────────────────────────────────────
│   1. 现状评估：无匹配索引，只能走全表扫描 (TableScan) + 内存文件排序 (Filesort)
│   2. 基线代价：全表 1000 万行读取 + CPU 过滤 + 排序开销 -> 基线代价: 1,250,000
└───┬───────────────────────────────────────────────────────────────────────
    │
    ▼
┌── [步骤 3: 虚拟设计 (优化建议层)] ────────────────────────────────────────
│   1. 规则引擎识别：高选择性等值列 (user_id) + 低选择性等值列 (status) + 排序列 (created_at)
│   2. 候选虚拟索引：idx_user_status_created
│      定义列序列：(user_id, status, created_at)
└───┬───────────────────────────────────────────────────────────────────────
    │
    ▼
┌── [步骤 4: 假设推演 (What-If 成本复算)] ──────────────────────────────────
│   1. 虚拟路径：IndexRef 前缀等值范围扫描，利用索引有序性完全消除 Filesort
│   2. 回表核算：通过样本推导，满足条件的最终回表行数仅需 4 行，触发单页聚簇读取
│   3. 候选代价重算：总代价骤降至 4.25 (相比基线 1,250,000 代价下降 99.9% 以上)
└───┬───────────────────────────────────────────────────────────────────────
    │
    ▼
┌── [步骤 5: 决策交付 (高确定性输出)] ──────────────────────────────────────
│   1. 输出结构化诊断归因：确认全表扫描与文件排序为性能瓶颈
│   2. 推荐确定性 DDL：ALTER TABLE orders ADD INDEX idx_user_status_created (user_id, status, created_at);
│   3. 附带量化收益证据：预期代价降低 99.9%，内存排序消除
└───────────────────────────────────────────────────────────────────────────
```

---

## 七、总结：原生内核行为与 sql-gunyu 模拟模型的边界

在深入理解其实现机制后，必须清晰界定 `sql-gunyu` 的模拟实现与 MySQL 原生内核之间的边界：

| 维度 | MySQL 原生内核行为 | sql-gunyu 外部诊断实现 |
|---|---|---|
| **执行目标** | 必须实际驱动磁盘和算子完成查询，返回真实行数据 | 纯离线/只读分析，评估 SQL 结构合理性，设计更优索引方案 |
| **Index Dive** | 直接通过存储引擎接口下潜真实 B+ 树，产生物理单页 I/O | 在内存驻留的 `PageSamples` 中遍历比对，按样本比例线性外推 |
| **直方图来源** | 依赖 DBA 手动执行 `ANALYZE TABLE UPDATE HISTOGRAM` 产生 | 既能读取库中已有直方图，也能从 `PageSamples` 中现场自适应构建 |
| **成本数值含义** | 内核选择物理执行计划的绝对决策标尺 | 相对优化收益率的量化度量（用于比较虚拟索引引入前后的收益变化） |
| **运行开销** | 复杂查询或缺失索引时直接引发线上机器 CPU/IO 打满 | 仅毫秒级采样，所有复杂推演、路径枚举与全查询计算均在应用端内存完成 |

通过**以轻量受控采样洞察真实物理分布**，配合**高精度内存成本模型推演假设空间**，`sql-gunyu` 在不干扰生产环境的前提下，成功实现了针对 MySQL 复杂查询的无死角透视、精准根因归因与高度可靠的索引优化建议。
