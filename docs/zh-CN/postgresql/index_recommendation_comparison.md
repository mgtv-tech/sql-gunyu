# PostgreSQL 与 MySQL 索引推荐机制对比

本文档详细梳理了 `sql-gunyu` 项目中 **PostgreSQL** 与 **MySQL** 两个数据库方言在**索引生成策略、全局组合搜索算法、What-If 代价评估以及统计信息利用**等维度的系统性差异。

---

## 目录

- [一、体系设计与对比矩阵](#一体系设计与对比矩阵)
- [二、底层存储模型与索引形态差异](#二底层存储模型与索引形态差异)
  - [1. 堆表 vs 聚簇索引](#1-堆表-vs-聚簇索引)
  - [2. INCLUDE 覆盖列 vs 复合 Key 扩展](#2-include-覆盖列-vs-复合-key-扩展)
- [三、单表候选键的设计与排序算法](#三单表候选键的设计与排序算法)
  - [1. PostgreSQL：基于 NDV 基数的稳定分层排序](#1-postgresql基于-ndv-基数的稳定分层排序)
  - [2. MySQL：基于 DB2/DTA 的 ESR 与 ERS 模式竞争](#2-mysql基于-db2dta-的-esr-与-ers-模式竞争)
- [四、全局组合搜索机制（深度剖析）](#四全局组合搜索机制深度剖析)
  - [1. 执行载体与网络开销](#1-执行载体与网络开销)
  - [2. 搜索算法与搜索空间](#2-搜索算法与搜索空间)
  - [3. 协同效应（Synergy）发现能力](#3-协同效应synergy发现能力)
  - [4. 指纹备忘录、剪枝与反向回验](#4-指纹备忘录剪枝与反向回验)
- [五、What-If 代价仿真与验证模型](#五what-if-代价仿真与验证模型)
  - [1. PostgreSQL：Native HypoPG 原生沙箱](#1-postgresqlnative-hypopg-原生沙箱)
  - [2. MySQL：Internal Cost Model 内存模拟器](#2-mysqlinternal-cost-model-内存模拟器)
- [六、统计信息采集与物理边界防御](#六统计信息采集与物理边界防御)
  - [1. 统计信息深度对比](#1-统计信息深度对比)
  - [2. 物理合法性与安全边界](#2-物理合法性与安全边界)
- [七、总结与架构思考](#七总结与架构思考)

---

## 一、体系设计与对比矩阵

在 `sql-gunyu` 中，PostgreSQL 和 MySQL 的优化器实现展现了两种不同的工程与架构取向：

* **PostgreSQL 实现**：走**“规范化内核驱动”**路线。遵循关系代数规范，依托现代 PG 的 `INCLUDE` 等高级物理特性，并将代价评估直接委托给目标数据库实例的 **Native HypoPG** 虚拟索引扩展，追求极高的推荐置信度与零误判。
* **MySQL 实现**：走**“全量搜索与高精度推演”**路线。针对 InnoDB 聚簇索引与回表痛点，结合实战工业界经验（参考 DB2 与 SQL Server DTA 体系），依靠框架自主研发的 **Internal Cost Model（内置高精度代价模型）** 在纯内存中穷举推演多表全局组合。

| 对比维度 | PostgreSQL 推荐索引 | MySQL 推荐索引 |
| :--- | :--- | :--- |
| **底层存储架构** | **堆表（Heap Table）**，数据无序，所有索引均为二级指针 | **InnoDB 聚簇索引（Clustered Index）**，二级索引叶子存主键 |
| **覆盖索引实现** | **支持 `INCLUDE (col...)`**，叶子负载列不参与 B-Tree Key 比较 | **不支持非键 INCLUDE**，必须扩展为全 Key 复合索引 |
| **主键过滤处理** | 主键列依然可按需作为二级索引设计 | 若条件全为主键，**直接放弃推荐**（`PRIMARY_KEY_ALREADY_SERVES`） |
| **单表候选排序** | **`Equality (NDV高->低) -> Range -> Order -> Include`** | **`ESR`（保排序免 filesort）与 `ERS`（保范围降回表）双模竞争** |
| **多范围谓词** | 按 SQL 结构提取范围并拼接 | 生成最多 3 个有界首列范围变体（`maxRangeLeadingAlternatives`） |
| **全局组合搜索** | **受限成对评估（`evaluatePairs`）**，默认最多测试 2 组双索引配对 | **动态双模：Exhaustive 深度穷举 + Greedy 边际收益贪心** |
| **全局尝试预算** | 单候选 $\le 8$（硬顶 32），组合测试 $\le 2$ 轮 | 物理设计尝试上限高达 **4096 种**，单表最多 3 个新索引 |
| **协同效应发现** | 仅按列表序成对尝试（2 索引协同） | **Pair Seeds 种子机制**：主动寻找 $1+1 > 0$ 的非独立收益对 |
| **搜索状态缓存** | 无需备忘录（交互轮次极少） | **Memoization 备忘录**，基于物理设计与约束指纹精确排重 |
| **组合回验机制** | 直接依赖 PG 执行计划选中的虚拟索引 | **剪枝反向回验**：剔除未命中索引后重新跑 Cost 验证闭环 |
| **What-if 机制** | **真实 Session 运行 HypoPG 插件**，PG 原生优化器输出真实 Cost | **内存纯计算**，自研 MySQL 8.0 物理代价与执行器模拟器 |
| **方言与版本兼容** | 原生支持 `ASC/DESC` 及 `NULLS FIRST/LAST` | 严格区分 MySQL 5.7（仅语法降序）与 8.0+（真实降序索引） |
| **物理尺寸约束** | 结合 `avg_width` 校验元组宽度不超过 8 KiB 页限；列数 $\le 32$ | 考虑 InnoDB 单索引 16 列限制及 767/3072 字节前缀限制 |

---

## 二、底层存储模型与索引形态差异

### 1. 堆表 vs 聚簇索引

- **PostgreSQL（无序堆表）**：
  - 数据行存放在普通的堆数据块（Heap Pages）中，行位置由 `ctid`（块号+偏移量）确定。
  - 主键（Primary Key）在物理上同样是一个普通的 B-Tree 索引，指向堆表的 `ctid`。
  - **影响**：即使查询只使用了主键，若存在高频复合查询需求，依然可以且需要为其设计专门的二级复合索引；不存在“主键垄断”的问题。
- **MySQL（InnoDB 聚簇索引）**：
  - 数据本身就是按照主键顺序组织的 B+Tree。
  - 二级索引（Secondary Index）的叶子节点不存物理指针，而是存储主键值（PK）。通过二级索引访问非索引列时必须执行**二次回表（Bookmark Lookup）**。
  - **影响**：在 [`allColumnsPK`](file:///Users/ken/git/sql-gunyu/pkg/mysql/optimizer/rule_index_new.go#L59) 中，若当前过滤条件列已经完全被主键包含，系统会主动记录 `PRIMARY_KEY_ALREADY_SERVES` 并**立即终止二级索引候选生成**，避免为已有最优聚簇访问路径的查询创建冗余索引。

### 2. INCLUDE 覆盖列 vs 复合 Key 扩展

- **PostgreSQL：`INCLUDE` 语法支持（Index-Only Scan）**
  - 代码位置：[`buildInclude`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/optimizer/index.go#L353-L379)
  - PostgreSQL 11+ 支持在索引定义中附加非键列：
    ```sql
    CREATE INDEX idx_orders_customer ON public.orders USING btree (customer_id, created_at) INCLUDE (status, total_amount);
    ```
  - **优势**：
    - `customer_id` 和 `created_at` 负责 B-Tree 分支定位与物理排序；
    - `status` 和 `total_amount` 作为只读载荷存放于叶子页，不增加索引树枝节点的扇出开销，也不受 B-Tree 数据类型操作符类（Opclass）的比较限制；
    - 结合数据块的可见性映射表（VM，`AllVisiblePages`），极大增加走 Index-Only Scan（无需回表）的概率。
- **MySQL：扩展为复合索引或依赖叶子主键**
  - MySQL InnoDB 原生不支持 `INCLUDE` 非键语法。
  - 若想实现覆盖索引以避免回表，必须将投影列直接追加到复合索引键的尾部（Composite Keys），导致整个索引的树枝节点与叶子节点变胖；或者直接依赖叶子节点天然自带的主键列。

---

## 三、单表候选键的设计与排序算法

### 1. PostgreSQL：基于 NDV 基数的稳定分层排序

PostgreSQL 推荐引擎严格遵循现代关系数据库的层次索引构造法：

```text
[等值谓词 (Equality)] ──► [范围谓词 (Range)] ──► [排序/分组 (OrderBy)] ──► [覆盖列 (INCLUDE)]
       │
   按 NDV 降序
```

- **基数排序（NDV High-to-Low）**：
  - 代码位置：[`stableEqualityColumns`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/optimizer/index.go#L304-L337)
  - 提取 `pg_stats.n_distinct` 统计信息；
  - 多个等值过滤条件不依赖用户在 SQL 中的书写先后，统一按照**区分度（NDV）从高到低排列**。区分度越高的列排在复合索引的最前列，能够以最快的收敛速度削减搜索区间；
  - 若 NDV 相同或缺失，按列名规范化排序，保证多次推荐的完全确定性（Determinism）。
- **拼接范围与排序列**：
  - 范围列紧随等值列之后（B-Tree 遇到范围扫描后无法继续利用后续索引列定位）；
  - 排序列紧随其后，并精确保留 SQL 的排序方向（`ASC/DESC`）及空值分布（`NULLS FIRST/LAST`）。

### 2. MySQL：基于 DB2/DTA 的 ESR 与 ERS 模式竞争

MySQL 推荐引擎在单表层面引入了实战性极强的双模对抗生成机制：

- **代码位置**：[`candidateIndexesForConjunct`](file:///Users/ken/git/sql-gunyu/pkg/mysql/optimizer/rule_index_new.go#L34-L100)
- **两种设计范式**：
  1. **`ESR`（Equality -> Sort/Group -> Range）**：
     - 将排序列紧跟在等值列之后，范围列放在最后。
     - **业务痛点**：优先消除 MySQL 最昂贵的 `Using filesort` 磁盘/内存排序。在高并发 OLTP 场景下，CPU 和内存开销远比多读几行数据昂贵。
  2. **`ERS`（Equality -> Range -> Sort/Group）**：
     - 将范围列放在排序列之前。
     - **业务痛点**：优先最大化行过滤能力，大幅减少回表行数。在报表和 OLAP 场景下效果显著。
- **快速代价评估裁决**：
  - 引擎会同时生成 ESR 与 ERS 两组候选，并通过内置的快速代价估算（`estimateCandidateIndex`）挑选出性价比更优的方案。
- **多范围条件变体生成**：
  - 如果 WHERE 条件中存在多个范围列（如 `age > 20 AND salary BETWEEN 1000 AND 5000`），MySQL 会生成最多 3 个有界首列变体（`maxRangeLeadingAlternatives = 3`），交由后续的全局模型仲裁。

---

## 四、全局组合搜索机制（深度剖析）

当一条复杂的多表关联（JOIN）或子查询 SQL 产生出多个候选索引时，如何挑选出全局最优解？这是两套系统差异最显著的模块。

### 1. 执行载体与网络开销

- **PostgreSQL：网络与会话开销沉重**
  - 必须通过物理连接在 PostgreSQL 实例内调用扩展函数：
    1. `session.Reset()`：重置会话内的所有虚拟索引状态；
    2. `session.CreateIndex(...)`：调用 `hypopg_create_index()` 注册候选索引；
    3. `session.Explain(...)`：发送 `EXPLAIN (FORMAT JSON, ...)` 获取执行计划。
  - **安全红线**：为了防止线上产生过多 SQL 交互甚至造成连接排队，系统设置了严格的熔断阈值：
    - 单索引上限 [`defaultCandidateLimit = 8`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/cost/native_hypopg/provider.go#L22)（绝对硬顶 32）；
    - 组合上限 [`defaultCombinationLimit = 2`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/cost/native_hypopg/provider.go#L24)（默认只测前 2 组配对）。
- **MySQL：纯内存推演，零外部 I/O**
  - 基于纯 Go 实现的优化器物理规划器（[`backend.Optimize`](file:///Users/ken/git/sql-gunyu/pkg/mysql/optimizer/global_search.go#L77)），完全在本地内存中完成。
  - 单次物理计划生成与 Cost 计算仅需数十微秒，可以在几毫秒内探索上千种组合。
  - **推演预算**：
    - 最大尝试状态数高达 `maxDesigns = 4096`；
    - 单表最大推荐新索引数 `maxPerTable = 3`。

### 2. 搜索算法与搜索空间

- **PostgreSQL 的受限成对评估（evaluatePairs）**：
  - 代码位置：[`provider.go#L252-L272`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/cost/native_hypopg/provider.go#L252-L272)
  - 先测单索引，再测两两成对（$Pair(A, B)$）。
  - 通过 [`competingLayouts`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/cost/native_hypopg/provider.go#L276) 剪枝：同一张表上键列相同的候选视为互斥竞争，不予组合。
  - 达到限制立即停止，**不支持 3 张表及以上的深层级联穷举**。
- **MySQL 的双模智能搜索（Exhaustive vs Greedy）**：
  - 代码位置：[`global_search.go#L123-L204`](file:///Users/ken/git/sql-gunyu/pkg/mysql/optimizer/global_search.go#L123-L204)
  - **模式 A：Exhaustive 穷举全搜索（候选数 $\le 8$ 时）**：
    - 采用 DFS（深度优先回溯），遍历全查询所有候选的幂集组合（Power Set）；
    - 结合 `globalCandidatesCompatible` 与单表配额校验，找出全局代价绝对最优的组合。
  - **模式 B：两阶段贪心搜索（候选数 $> 8$ 时）**：
    - 当组合可能发生组合爆炸时，自动切换为启发式贪心；
    - **第一阶段（Pair Seeds 种子破局）**：先评估所有两两配对，找出协同底座；
    - **第二阶段（Marginal-Gain 边际递增）**：每次只追加能使全局 Total Cost 降幅最大的单个候选，直到收益停滞或预算耗尽。

### 3. 协同效应（Synergy）发现能力

在多表关联查询中，经常出现**“单边加索引完全无效，双边加索引代价断崖式下跌”**的非独立协同现象（例如驱动表与被驱动表必须同时满足索引条件，优化器才会放弃全表 Block Nested-Loop，转而采用高效的 Index Nested-Loop 或 Batch Key Access）。

- **PostgreSQL**：
  - 依靠 `evaluatePairs` 进行简单的成对测试。若刚好前 2 组配对包含了 JOIN 关联表，则可以由 PG 原生优化器识别出该收益；若超过预算则无法发现。
- **MySQL**：
  - 拥有专门针对协同效应设计的 **Pair Seeds 探测策略**（`global_search.go#L162-L174`）：
    ```go
    // Pair seeds find bounded complementary designs even when neither index
    // improves the baseline alone. Higher-order synergy remains heuristic.
    ```
  - 即便候选索引 $A$ 单独看零收益，候选索引 $B$ 单独看也零收益，系统也会在第一阶段对其强制配对评估；一旦发现组合收益成立，该 Pair 会直接作为最优种子被保留下来，并在第二阶段以此为基础继续向外贪心扩展。

### 4. 指纹备忘录、剪枝与反向回验

- **设计状态指纹与备忘录（Memoization）**：
  - MySQL 实现了 [`memo := map[string]attempt`](file:///Users/ken/git/sql-gunyu/pkg/mysql/optimizer/global_search.go#L56)，为每一个尝试过的物理设计和约束计算全局指纹（`globalScenarioFingerprint`）。
  - 在穷举或贪心遍历过程中，如果不同路径产生了相同的物理组合，直接命中缓存（`DesignCacheHits`），避免重复调用代价模型计算。
- **严谨的剪枝反向回验（Pruning Verification）**：
  - 代码位置：[`global_search.go#L205-L219`](file:///Users/ken/git/sql-gunyu/pkg/mysql/optimizer/global_search.go#L205-L219)
  - 假设组合搜索选出的最终方案是 `[Index1, Index2, Index3]`，但最佳执行计划实际上只使用了 `Index1` 和 `Index2`（`Index3` 虽然被放入了候选集合，但优化器并未翻牌）：
    - 系统会主动将未使用的 `Index3` 从结果中剥离；
    - **绝不直接沿用三索引时的代价分数**，而是对精简后的 `[Index1, Index2]` **重新发起一次代价评估验证**，确保裁剪后的推荐方案在数学和逻辑上绝对闭环。

---

## 五、What-If 代价仿真与验证模型

| 特性 | PostgreSQL (Native HypoPG) | MySQL (Internal Cost Model) |
| :--- | :--- | :--- |
| **代码位置** | [`pkg/postgresql/cost/native_hypopg/`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/cost/native_hypopg/provider.go) | [`pkg/mysql/cost/`](file:///Users/ken/git/sql-gunyu/pkg/mysql/cost/) |
| **内核来源** | PostgreSQL 官方 C 扩展插件 `hypopg` | 纯 Go 自主实现的优化器物理计划模拟器 |
| **评估真实度** | **100% 真实**，直接读取 PostgreSQL 实例优化器结果 | **高保真度模拟**，模拟 MySQL 8.0 成本常数与路径选择 |
| **执行安全性** | 独立物理会话、显式事务快照隔离、`defer` 强制回滚与清理 | 纯内存计算，不与数据库产生交互，天然绝对安全 |
| **支持算子** | 涵盖 PG 所有原生物理算子（SeqScan, IndexScan, BitmapScan, HashJoin 等） | 涵盖 MySQL Range Scan, Index Ref, Filesort, Temporary Table, Hash Join 等 |
| **前置依赖** | 数据库必须已预装并启用 `hypopg` 扩展 | 零数据库依赖，离线静态或在线均可进行 |

### 1. PostgreSQL：Native HypoPG 原生沙箱

- 在执行前，首先通过 [`ValidatePlanningIdentity`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/cost/native_hypopg/provider.go#L136) 校验当前物理会话的环境参数（`search_path`, GUC 配置, 用户身份）是否与 Agent 启动时一致。
- 开启 `REPEATABLE READ` 事务，执行 `hypopg_create_index()` 注册虚拟元数据。
- 执行 `EXPLAIN (FORMAT JSON, COSTS ON, VERBOSE ON)`，读取 PG 内核对虚拟索引的利用情况与代价值。
- 无论成功或发生 Panic，`defer` 保证依次执行 `Rollback`、`Reset` 与会话 `Release`。

### 2. MySQL：Internal Cost Model 内存模拟器

- 针对 MySQL 官方缺乏官方内核虚拟索引插件的现状开发。
- 完整推演逻辑计划到物理计划的转换过程：
  - 计算全表扫描代价（Page I/O + Row Evaluate CPU 开销）；
  - 计算索引扫描与回表代价（Index Pages + Cluster Pages + Filter CPU）；
  - 模拟 JOIN 连接顺序调整（贪心启发式排序与代价对比）；
  - 计算排序惩罚代价（若无法通过索引消减排序，则计算内存/临时文件 Filesort 开销）。

---

## 六、统计信息采集与物理边界防御

### 1. 统计信息深度对比

- **PostgreSQL 采集与利用**：
  - `pg_class`：活元组数 `Tuples`、数据页数 `Pages`、全可见块 `AllVisiblePages`。
  - `pg_stats`：基数 `n_distinct`（用于等值列高到低排序）、平均列宽 `avg_width`（用于计算元组大小）、高频值 `most_common_vals`、直方图桶 `histogram_bounds`、物理相关性 `correlation`。
  - `pg_statistic_ext`：多列依赖性与联合基数扩展统计。
  - `pg_stat_user_tables`：上次分析时间 `last_autoanalyze`、未统计行变更量 `n_mod_since_analyze`。
  - **健康告警**：通过 [`statisticsDiagnostics`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/statistics.go#L41) 报告统计信息缺失、过旧或未采集扩展统计。
- **MySQL 采集与利用**：
  - `information_schema.tables`：`TABLE_ROWS`（用于小表阈值降级）、`DATA_LENGTH`、`INDEX_LENGTH`。
  - `information_schema.statistics`：列基数 `Cardinality`（用于计算单列与前缀选择率）。
  - `information_schema.column_statistics`：MySQL 8.0+ 字段直方图（JSON 格式）。
  - 受控页采样（Page Sampling）：在受权情况下对表数据页进行轻量级抽样，估算分布。

### 2. 物理合法性与安全边界

- **PostgreSQL 物理校验（[`validateCandidatePhysicalColumns`](file:///Users/ken/git/sql-gunyu/pkg/postgresql/optimizer/index.go#L221)）**：
  - **8 KiB 页溢出防护**：利用统计信息的 `avg_width` 累加索引 Key 和 INCLUDE 列的预估总字节宽。一旦超过 PostgreSQL 默认的元组安全上限（约 2712 字节），立即将候选标记为 `unsafe`。
  - **操作符类兼容性**：检查数据类型是否具有默认 B-Tree 操作符类（如普通 `json` 类型无默认比较器，会被拦截并提示改用 GIN）。
  - **列数限制**：单索引键列与覆盖列总数不超过 32 列。
- **MySQL 物理校验**：
  - **小表抑制策略**：单表行数若低于阈值（默认 1000 行），即使全表扫描也只提示 Warning，抑制无意义的新索引生成。
  - **列数与前缀限制**：单索引不超过 16 列；考虑 InnoDB 前缀索引字节长度上限（默认 767 字节，开启大前缀时为 3072 字节）。
  - **Hint 约束识别**：识别 SQL 中既有的 `FORCE INDEX` / `USE INDEX`，若已有强制 Hint，会在建议中提示解除或替换 Hint。

---

## 七、总结与架构思考

PostgreSQL 与 MySQL 两套推荐系统的差异，高度映射了两种数据库的生态特质：

1. **PostgreSQL 推荐体系重在“真与精”**：
   - 依赖 **Native HypoPG**，使得评估结论完全与当前 PostgreSQL 生产实例的规划器版本对齐，建议真实可靠，无模型漂移风险；
   - 深度贴合现代 PostgreSQL 的特性（`INCLUDE` 覆盖扫描、NDV 排序、操作符类校验）。
2. **MySQL 推荐体系重在“深与广”**：
   - 依赖 **Internal Cost Model** 与 **全局搜索算法**，使得其在不受外部 I/O 牵制的前提下，能够对多表复杂关联进行 4096 种设计的大规模推演；
   - 引入 `ESR/ERS` 权衡与 `Pair Seeds` 协同发现，极大解决了 MySQL 在高并发 OLTP 场景下对 Filesort、回表以及多表连接顺序极其敏感的痛点。
