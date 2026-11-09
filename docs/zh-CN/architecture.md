# SQL GunYu 顶层架构白皮书 (Architecture Whitepaper)

[English](../architecture.md) | **简体中文**

> **版本**：v1.0  
> **适用范围**：`sql-gunyu` 核心分析引擎、MySQL/PostgreSQL 方言实现及上层应用集成  
> **核心定位**：面向生产环境的高性能 SQL 智能审计、根因诊断与全查询优化顾问引擎（Advisory & Analytical Optimizer）

---

## 目录

- [一、 执行摘要与设计哲学](#一-执行摘要与设计哲学)
  - [1.1 系统定位：从“物理执行引擎”到“外部优化顾问”](#11-系统定位从物理执行引擎到外部优化顾问)
  - [1.2 四项核心设计原则 (Four Pillars)](#12-四项核心设计原则-four-pillars)
  - [1.3 核心应用场景与边界](#13-核心应用场景与边界)
- [二、 系统全景拓扑与分层契约](#二-系统全景拓扑与分层契约)
  - [2.1 四层系统架构拓扑](#21-四层系统架构拓扑)
  - [2.2 核心模块职责边界](#22-核心模块职责边界)
  - [2.3 动态能力协商机制 (Capabilities Negotiation)](#23-动态能力协商机制-capabilities-negotiation)
- [三、 六阶段端到端分析流水线](#三-六阶段端到端分析流水线)
  - [3.1 流水线全貌图](#31-流水线全貌图)
  - [3.2 阶段详解 (Stage 1 ~ Stage 6)](#32-阶段详解-stage-1--stage-6)
- [四、 核心算法与机制深度剖析](#四-核心算法与机制深度剖析)
  - [4.1 智能复合索引设计算法 (ESRO 黄金法则)](#41-智能复合索引设计算法-esro-黄金法则)
  - [4.2 全查询 What-If 假设成本模型 (Whole-Query Cost)](#42-全查询-what-if-假设成本模型-whole-query-cost)
  - [4.3 诊断协调器的冲突消解与根因归纳 (Diagnostic Coordinator)](#43-诊断协调器的冲突消解与根因归纳-diagnostic-coordinator)
- [五、 多数据库方言体系与横向扩展](#五-多数据库方言体系与横向扩展)
  - [5.1 MySQL 与 PostgreSQL 适配层对比](#51-mysql-与-postgresql-适配层对比)
  - [5.2 接入新数据库方言指南 (Dialect Adaptation)](#52-接入新数据库方言指南-dialect-adaptation)
- [六、 生产安全、确定性与并发设计](#六-生产安全确定性与并发设计)
  - [6.1 权限沙箱与数据库只读安全](#61-权限沙箱与数据库只读安全)
  - [6.2 确定性保证 (Determinism)](#62-确定性保证-determinism)
  - [6.3 高并发与内存缓存安全](#63-高并发与内存缓存安全)
- [七、 未来演进路线 (Roadmap)](#七-未来演进路线-roadmap)

---

## 一、 执行摘要与设计哲学

### 1.1 系统定位：从“物理执行引擎”到“外部优化顾问”

在传统关系型数据库（如 MySQL、PostgreSQL）内部，内置的**成本优化器（Kernel CBO）**是一个封闭于单次查询执行的组件，其核心使命是：**在既定物理表结构与现有索引下，寻找一条资源消耗最低的物理执行路径（How to execute）**。它不负责指出 SQL 书写中的语法反模式，也不会主动建议建立新索引。

`sql-gunyu` 并不负责执行 SQL 物理查询，而是作为数据库的**“外部专家脑”**：
- **静态质量门禁**：在开发和 CI/CD 阶段，基于 AST 语法树在毫秒级内完成离线静态体检；
- **动态根因归因**：在测试与生产治理阶段，结合原生执行计划（`EXPLAIN`）、系统元数据与数据分布统计，剖析慢查询的底层根因；
- **智能索引与 What-If 推演**：通过虚拟索引假设与全查询成本模型，推演优化前后的相对代价收益，输出可落地、具备语义等价保障的 DDL 索引建议与结构化诊断报告。

```mermaid
flowchart TD
    Kernel["<b>内核物理优化器 (Kernel CBO)</b><br/>──────────────────────────────────────────────────────────<br/><b>定位</b>：物理执行引擎内置组件（封闭执行）<br/><b>输入</b>：单条 SQL + 当前已有的物理索引与统计信息<br/><b>目标</b>：在固定物理环境下，寻找最优物理算子执行树 (Volcano / Hypergraph)<br/><b>视角</b>：封闭执行，必须保证语句能够跑通，不负责指出 SQL 书写反模式或建议新索引"]

    Advisory["<b>sql-gunyu 诊断建议优化器 (Advisory Optimizer)</b><br/>──────────────────────────────────────────────────────────<br/><b>定位</b>：外部专家顾问引擎（开放决策与建议）<br/><b>输入</b>：SQL 文本 + AST 语法结构 + 原生 EXPLAIN + 物理库表元数据与列采样统计<br/><b>目标</b>：1. 深度诊断根因 (语法反模式 / 索引失效阻断 / 关联失配)<br/>2. 智能设计最优物理索引 (复合索引列编排 / 覆盖索引投影)<br/>3. 全查询 What-If 假设空间推演 (虚拟索引引入后的全查询代价收益验证)<br/><b>视角</b>：开放决策与建议，立足语义等价性保护，输出确定性的优化报告与 DDL 建议"]

    Kernel -->|"产生 Native EXPLAIN 计划与原生代价"| Advisory

    style Kernel fill:#f8f9fa,stroke:#adb5bd,stroke-width:1.5px
    style Advisory fill:#eef6ff,stroke:#339af0,stroke-width:1.5px
```

---

### 1.2 四项核心设计原则 (Four Pillars)

1. **语义等价绝对保护 (Semantic Preservation First)**
   - 优化建议绝不能改变 SQL 的原始业务语义。
   - 严守三值逻辑（Three-Valued Logic）、`NULL` 语义边界、外连接保留行与谓词下推边界、`DISTINCT` / `GROUP BY` 去重性、子查询相关性约束、无 `ORDER BY` 时的非确定性，以及 DML 的锁影响范围。
   - 若无法在数学和关系代数上证明语义等价安全，坚决放弃推荐并降级说明原因。

2. **事实与推论严格解耦 (Strict Evidence Separation)**
   - **AST 事实**：仅表达由 SQL 语法文本证实的结构性事实（如 `SELECT *`、列函数包裹计算、跨表无等值关联）；
   - **计划事实**：由数据库原生 `EXPLAIN` 证实的物理访问路径（如 `ALL` 全表扫描、`Using filesort`、Hash Join）；
   - **统计推论**：由元数据、NDV（基数）与采样推导的选择率与成本收益。
   - 严禁将统计推论伪造成 AST 事实输出，严禁在缺乏原生计划证据时凭空断言物理算子。

3. **全查询代价全局评估 (Whole-Query Global What-If Analysis)**
   - 拒绝局部贪心。单表索引看似让局部 Filter 变快，但在多表 JOIN 或复杂嵌套子查询中，可能导致驱动表反转或破坏整体流水线。
   - 引入虚拟候选设计，对优化前（Baseline）和优化后（Candidate）在**同一度量衡、同一模型范围**下计算全查询复合开销（Whole-Query Cost），唯有综合收益超越预设阈值且无重大负面副作用时才予以推荐。

4. **生产零入侵与绝对安全 (Zero-Impact Production Safety)**
   - **纯只读原则**：引擎只执行只读元数据查询和只读 `EXPLAIN`（**绝不执行带 `ANALYZE` 的语句**）；
   - **零修改原则**：绝不主动执行用户传入的业务 DML/DDL，绝不自动落盘新索引；
   - **确定性与无状态**：无时序依赖、无未播种伪随机、消除 map 迭代无序性，保证同输入同输出。

---

### 1.3 核心应用场景与边界

| 应用场景 | 部署形态 | 依赖环境 | 核心产出 |
| :--- | :--- | :--- | :--- |
| **CI/CD 代码质量门禁** | 静态扫描工具 (CLI/API) | 纯本地运行，无需任何数据库连接 | 拦截语法错误、`SELECT *`、列函数包裹、缺失 WHERE 的 DML |
| **慢查询平台与 APM** | 离线分析任务 / 微服务 | 连接测试/只读从库，捕获 EXPLAIN 与元数据 | 慢查根因剖析、驱动表分析、缺失复合索引推荐、优化收益预估 |
| **DBA 自动化运维工单** | 后台审计微服务 | 连接生产只读从库（只读权限） | 生产级索引创建 DDL、前缀遮蔽检测、冗余索引合并建议 |
| **开发者本地自测** | 命令行工具 / IDE 插件 | 开发者本地 Docker / 离线环境 | SQL 书写规范提示、单表/多表访问开销分析报告 |

---

## 二、 系统全景拓扑与分层契约

### 2.1 四层系统架构拓扑

`sql-gunyu` 采用高内聚、低耦合的分层架构设计，各层之间通过严密的接口协议进行通信：

```mermaid
flowchart TD
    subgraph L1["应用接入层 (Applications & Delivery)"]
        direction LR
        L1_1["CI/CD 质检门禁"]
        L1_2["慢查询监控平台"]
        L1_3["开发者 IDE / CLI"]
        L1_4["自动化运维 Agent"]
    end

    subgraph L2["核心抽象层 (pkg/analysis - Engine-Neutral Contract)"]
        direction TB
        subgraph L2_Row1["统一契约与协商"]
            direction LR
            L2_A["Agent 统一接口"]
            L2_B["Capabilities 协商"]
            L2_C["VersionProfile 版本画像"]
        end
        subgraph L2_Row2["规范与模型"]
            direction LR
            L2_D["Canonical Report 规范"]
            L2_E["Issue / Suggestion 模型"]
            L2_F["Cost Contract 代价契约"]
        end
    end

    subgraph L3["方言引擎适配层 (Dialect Engines)"]
        direction LR
        subgraph MySQL["MySQL 方言引擎 (pkg/mysql)"]
            direction TB
            M1["• TiDB SQL Parser & Binder<br/>• JSON/Tabular EXPLAIN 映射<br/>• 数据库元数据 & 自适应采样<br/>• 静态 / 动态规则集 (Rules)<br/>• 诊断协调器 (Coordinator)<br/>• 影子代价模型 (Shadow Cost)<br/>• 复合索引设计器 (ESRO)"]
        end

        subgraph PG["PostgreSQL 方言引擎 (pkg/postgresql)"]
            direction TB
            P1["• pg_query_go (CGO) Parser<br/>• JSON Plan Tree Decoder<br/>• Catalog & 扩展统计 (pg_stat)<br/>• 静态 / 动态 / DDL 治理规则<br/>• HypoPG 虚拟索引驱动<br/>• 内部原生代价估算模型<br/>• 专用索引 (GIN/BRIN/Partial)"]
        end
    end

    subgraph L4["基础设施与支撑层 (Shared Foundation)"]
        direction LR
        L4_1["pkg/i18n (多语言本地化)"]
        L4_2["internal/cache (并发缓存)"]
        L4_3["pkg/util (集合算法)"]
    end

    L1_2 -->|"调用统一分析接口"| L2_A
    L2_A -->|"方言驱动适配"| M1
    L2_A -->|"方言驱动适配"| P1
    M1 --> L4_2
    P1 --> L4_2

    style L1 fill:#f8f9fa,stroke:#adb5bd
    style L2 fill:#eef6ff,stroke:#339af0
    style L3 fill:#fff9db,stroke:#f59f00
    style L4 fill:#f1f3f5,stroke:#868e96
    style MySQL fill:#ffffff,stroke:#fab005
    style PG fill:#ffffff,stroke:#fab005
```

---

### 2.2 核心模块职责边界

1. **核心抽象层 (`pkg/analysis`)**：
   - **`analysis.Agent`**：所有方言引擎必须实现的统一接口：
     ```go
     type Agent interface {
         Engine() Engine
         ServerVersion() ServerVersion
         VersionProfile() VersionProfile
         Capabilities() []CapabilityStatus

         Explain(context.Context, string, ...RequestOption) (*ExplainResult, error)
         Analyze(context.Context, string, ...RequestOption) (*AnalyzeResult, error)
         AnalyzeStatic(context.Context, string, ...RequestOption) (*AnalyzeResult, error)

         InvalidateTableInfoCache(schemaName, tableName string)
         InvalidateTableCacheAll(schemaName, tableName string)
         Close()
     }
     ```
   - **`AuditReport`**：标准化输出模型，抹平 MySQL 与 PostgreSQL 底层术语差异，统一输出 `StaticIssues`、`RuntimeIssues`、`Recommendations`、`ExecutionBreakdown`。
2. **方言引擎层 (`pkg/mysql` & `pkg/postgresql`)**：
   - 拥有各自独立的语法解析器、计划抽取器、系统元数据读取和规则集合；
   - 规则层（Rules）只能依赖上游提供的 AST、ExplainPlan、TableInfo，严禁在规则内部自行发起网络或数据库 I/O。
3. **国际化本地化层 (`pkg/i18n` & `locales/`)**：
   - 代码中默认使用英文母本构建 `i18n.Message`；
   - 外部通过 TOML 维护对应的中文翻译；支持在请求级别通过 `WithLanguage("zh-CN")` 动态切换输出语言，保持 API 字段结构稳定与文案多语言分离。

---

### 2.3 动态能力协商机制 (Capabilities Negotiation)

针对数据库版本差异（如 MySQL 5.7 vs 8.0）、用户连接权限差异（无权限读 `mysql.innodb_index_stats`）、以及扩展安装差异（PostgreSQL 是否安装 HypoPG），`sql-gunyu` 设计了**动态能力状态协商协议**：

| 能力标识 (`CapabilityID`) | 状态 (`CapabilitySupport`) | 典型场景与降级行为 |
| :--- | :--- | :--- |
| `PARSER` | `SUPPORTED` | 正常 AST 语法解析与语义绑定 |
| `JSON_EXPLAIN` | `SUPPORTED` / `DEGRADED` | MySQL 5.6 降级为传统文本格式解析 |
| `EXTENDED_STATISTICS` | `DEGRADED` / `UNAVAILABLE` | 缺失多列扩展直方图时降级为均匀分布估算 |
| `HYPOPG` | `UNAVAILABLE` | 未安装 HypoPG 插件时回退内部离线影子代价模型 |
| `SAMPLES` | `DEGRADED` (Disabled) | 用户未开启数据采样授权时仅基于元数据字典估算 |

每个分析结果均携带 `Capabilities` 状态清单，调用方可清晰得知当前诊断是在“全功能模式”还是“受限降级模式”下完成的。

---

## 三、 六阶段端到端分析流水线

从用户输入一条 SQL 字符串到最终生成结构化诊断报告，整个执行过程严格按阶段流水线推进：

### 3.1 流水线全貌图

```mermaid
flowchart TD
    SQL["SQL 原始文本"] --> S1["<b>Stage 1: 语法解析与绑定</b><br/>(Parsing & Semantic Binding)"]
    S1 --> S1_OUT["抽象语法树 (AST) & Query Blocks"]

    S1 --> S2["<b>Stage 2: 静态 AST 审计</b><br/>(Static Rule Auditing)"]
    S2 --> S2_OUT["静态规则诊断 (Static Issues)"]
    S2 -.->|"调用 AnalyzeStatic<br/>提前收敛返回"| S2_EXIT(["返回静态诊断报告"])

    S2 --> S3["<b>Stage 3: 运行态证据提取</b><br/>(Runtime Evidence Collection)"]
    S3 --> S3_OUT["原生计划、表结构元数据、统计分布、安全采样"]

    S3 --> S4["<b>Stage 4: 诊断协调与归因</b><br/>(Diagnostic Coordination)"]
    S4 --> S4_OUT["消除冗余噪音，定位核心阻断根因"]

    S4 --> S5["<b>Stage 5: 候选生成与 What-If 评估</b><br/>(Candidate Generation & What-If)"]
    S5 --> S5_OUT["复合索引编排、全查询代价推演、收益校验"]

    S5 --> S6["<b>Stage 6: 多语言收敛与输出</b><br/>(Report Aggregation & I18N)"]
    S6 --> S6_OUT["交付统一结构化 AuditReport (JSON / Struct)"]

    style SQL fill:#e9ecef,stroke:#495057,stroke-width:1.5px
    style S2_EXIT fill:#fff3cd,stroke:#ffc107,stroke-width:1.5px
    style S1_OUT fill:#f8f9fa,stroke:#adb5bd,stroke-dasharray: 3 3
    style S2_OUT fill:#f8f9fa,stroke:#adb5bd,stroke-dasharray: 3 3
    style S3_OUT fill:#f8f9fa,stroke:#adb5bd,stroke-dasharray: 3 3
    style S4_OUT fill:#f8f9fa,stroke:#adb5bd,stroke-dasharray: 3 3
    style S5_OUT fill:#f8f9fa,stroke:#adb5bd,stroke-dasharray: 3 3
    style S6_OUT fill:#d1e7dd,stroke:#198754,stroke-width:1.5px
```

### 3.2 阶段详解 (Stage 1 ~ Stage 6)

#### Stage 1: 语法解析与结构绑定 (Parsing & Semantic Binding)
- **语法校验**：解析 SQL 语法，构建 AST 树；若存在语法错误则立即抛出标准 `SyntaxError` 并附带精准行号与列偏移；
- **查询块规范化 (Query Block Deconstruction)**：解构复合 SQL，划分独立的查询块（主查询、派生表 Derived Table、公共表表达式 CTE、集合操作 UNION/EXCEPT）；
- **名称解析与作用域绑定 (Name Resolution)**：将 AST 中的无修饰列名（Unqualified Columns）精准绑定至对应的物理表，处理表别名（Alias Shadowing）与内外层同名隔离。

#### Stage 2: 静态 AST 规则审计 (Static Rule Auditing)
- **离线安全质检**：完全脱离数据库连接，纯基于 AST 结构进行规则匹配；
- **典型审计项**：
  - `SELECT *` 投影滥用；
  - 隐式类型转换风险（字符串与数字混用）；
  - 条件谓词中列函数包裹（如 `DATE(create_time) = ?`）；
  - DML 危险操作（缺少 WHERE 的 UPDATE/DELETE、超大批量 INSERT）。

#### Stage 3: 运行态证据提取 (Runtime Evidence Extraction)
- **原生计划捕获**：调用只读 `EXPLAIN`（MySQL 的 `FORMAT=JSON` 或 PG 的 `(FORMAT JSON)`），捕获原生代价、物理算子树与过滤条件；
- **元数据抽取与缓存**：从数据字典获取参与查询的所有表的物理定义、列数据类型、现有索引列编排；
- **统计信息与受控采样**：获取表行数、页面大小与列 NDV（不同值基数）。在明确启用时执行严格受控的边界采样（无写、带超时）。

#### Stage 4: 诊断协调与冲突消解 (Diagnostic Coordination)
- **消除告警风暴**：
  在多表复杂查询中，一个底层缺陷往往会引发一连串计划层面的恶化（例如：列类型转换导致索引失效 -> 优化器回退全表扫描 -> 触发外层 Hash Join 内存溢出）；
- **因果拓扑归因**：
  `Diagnostic Coordinator` 识别出前序“类型转换”是**根因（Root Cause）**，后续计划恶化是**伴生症状（Symptom）**，从而降级或合并症状告警，向用户突出显示最核心的问题。

#### Stage 5: 候选索引生成与 What-If 假设评估 (Candidate Search & What-If)
- **候选方案生成**：遵循 ESRO 规则设计最优候选复合索引，并剔除已被现有索引覆盖的冗余方案；
- **虚拟成本推演**：
  - 启用虚拟索引（MySQL 影子模型 / PostgreSQL HypoPG）；
  - 模拟新方案下的单表访问路径、连接驱动顺序与文件排序开销；
- **门槛准入决策**：计算全查询优化前后的代价变化率，唯有综合收益超越配置阈值（默认收益率 $\ge 20\%$）且无负面副作用时才生成推荐。

#### Stage 6: 多语言收敛与输出 (Report Aggregation & I18N)
- 根据上下文参数完成诊断文案与建议模板的动态渲染；
- 对所有结果切片按确定性权重排序，构建标准的 `AuditReport` 实例交付调用方。

---

## 四、 核心算法与机制深度剖析

### 4.1 智能复合索引设计算法 (ESRO 黄金法则)

设计复合索引绝非简单地收集 `WHERE` 中的列，必须契合 B+Tree 索引的有序检索与前缀过滤特性。`sql-gunyu` 严格贯彻 **ESRO 编排黄金法则**：

```mermaid
flowchart LR
    E["<b>第一顺位: Equality (E)</b><br/>等值过滤列<br/><code>=, &lt;=&gt;</code><br/>置于最左端<br/>快速精确定位叶子页"]
    --> S["<b>第二顺位: Selectivity (S)</b><br/>范围过滤列<br/><code>&gt;, &lt;, BETWEEN, LIKE</code><br/>按选择度排序<br/>高选择度优先截断"]
    --> R["<b>第三顺位: Sort/Order (R)</b><br/>排序与分组列<br/><code>ORDER BY / GROUP BY</code><br/>利用物理有序性<br/>消除 Using filesort"]
    --> O["<b>第四顺位: Overlap (O)</b><br/>覆盖索引投影列<br/><code>SELECT 剩余投影列</code><br/>追加至末尾<br/>消除二次回表 I/O"]

    style E fill:#e7f5ff,stroke:#1c7ed6,stroke-width:1.5px
    style S fill:#e6fcf5,stroke:#0ca678,stroke-width:1.5px
    style R fill:#fff9db,stroke:#f59f00,stroke-width:1.5px
    style O fill:#f3f0ff,stroke:#7950f2,stroke-width:1.5px
```

> **复合索引列编排四顺位详述**：
>
> 1. **第一顺位：Equality 等值列 (E)**  
>    将 `WHERE` 中使用 `=` 或 `<=>` 的等值过滤列置于复合索引最左端，能够以最快速度定位到 B+Tree 的最窄叶子页区间。
> 2. **第二顺位：Selectivity / Range 范围列 (S)**  
>    将 `>`, `<`, `BETWEEN`, `LIKE 'prefix%'` 等范围过滤列置于等值列之后。  
>    *注意*：B+Tree 一旦出现范围检索，后续列将无法再用于索引精确定位。
> 3. **第三顺位：Sort / Group 排序与分组合适列 (R)**  
>    当查询包含 `ORDER BY` / `GROUP BY` 且排序方向一致时，追加排序列。  
>    *目的*：利用索引自身物理有序性直接满足排序，消除 `"Using filesort"`。
> 4. **第四顺位：Overlap / Covering 覆盖索引投影列 (O)**  
>    将 `SELECT` 列表中剩余的高频访问列追加到复合索引最末尾。  
>    *目的*：实现 Index-Only 覆盖扫描，彻底消除二次回表 I/O 开销。

此外，算法内置**前缀遮蔽与冗余检测（Redundancy & Shadowing Check）**：
- 若表中已存在索引 `(a, b)`，算法绝不建议新建 `(a)`；
- 若算法建议新建 `(a, b, c)`，报告中将明确标注该建议可完全**取代（Supersede）**现有的 `(a, b)`，避免生产索引膨胀。

---

### 4.2 全查询 What-If 假设成本模型 (Whole-Query Cost)

局部贪心无法带来全局最优。`sql-gunyu` 构建了全局复合成本拓扑体系：

$$\text{WholeQueryCost} = \sum_{t \in \text{Tables}} \text{AccessCost}(t) + \sum_{j \in \text{Joins}} \text{JoinCost}(j) + \sum_{s \in \text{Subqueries}} \text{SubqueryCost}(s) + \text{SortCost} + \text{MaterializeCost}$$

```mermaid
flowchart TD
    Total["<b>Whole-Query Cost 综合开销核算拓扑</b><br/><code>Cost_total = AccessCost + JoinCost + SortTempCost + SubqueryCost</code>"]

    Total --> AP["<b>访问路径开销</b><br/>(AccessPath Cost)<br/>────────────────────<br/>• 全表扫描代价 (ALL)<br/>• 索引范围/点查代价<br/>• 覆盖索引收益评估<br/>• 二次回表 I/O 代价"]
    Total --> JC["<b>多表连接开销</b><br/>(Join Cost)<br/>────────────────────<br/>• 驱动表与被驱动表顺序<br/>• 嵌套循环 (Nested Loop)<br/>• 块嵌套循环 (BNL)<br/>• 哈希连接 (Hash Join)"]
    Total --> ST["<b>物化与排序开销</b><br/>(Sort / Temp Cost)<br/>────────────────────<br/>• 文件排序 (Filesort)<br/>• 内存临时表物化代价<br/>• 磁盘临时表溢出代价<br/>• 缓冲区阈值约束"]
    Total --> SQ["<b>嵌套与去重开销</b><br/>(Subquery &amp; Agg Cost)<br/>────────────────────<br/>• 标量子查询重复执行<br/>• 半连接 / 反连接 (Semi/Anti)<br/>• 子查询物化缓存<br/>• DISTINCT / GROUP BY 去重"]

    style Total fill:#f1f3f5,stroke:#343a40,stroke-width:1.5px
    style AP fill:#e7f5ff,stroke:#1c7ed6,stroke-width:1px
    style JC fill:#e6fcf5,stroke:#0ca678,stroke-width:1px
    style ST fill:#fff9db,stroke:#f59f00,stroke-width:1px
    style SQ fill:#f3f0ff,stroke:#7950f2,stroke-width:1px
```

- **相对度量衡**：成本是相对评价指标，而非绝对墙钟执行时间，其核心价值在于在相同数学模型下横向比较 Baseline 与 Candidate；
- **门槛准入判定**：
  $$\text{Relative Benefit} = \frac{\text{BaselineCost} - \text{CandidateCost}}{\text{BaselineCost}}$$
  仅当 $\text{Relative Benefit} \ge \text{MinThreshold}$ 且候选方案未引起其他查询块恶化时，方才输出该建议。

---

### 4.3 诊断协调器的冲突消解与根因归纳 (Diagnostic Coordinator)

面对复杂的 SQL 异常表现，简单规则堆叠容易给开发者造成困惑。`Diagnostic Coordinator` 维护了一个细粒度的**因果拓扑图（Causal Dependency Graph）**：

```mermaid
flowchart TD
    RootCause["<b>缺陷根因 (Root Cause)</b><br/>字段类型不匹配 / 隐式转换 (TYPE_MISMATCH)<br/><i>严重级别：CRITICAL 主因</i>"]
    -->|"导致引擎放弃使用已有索引"| Intermediate["<b>中间表现 (Intermediate Plan)</b><br/>物理执行计划回退为 ALL 全表扫描<br/><i>严重级别：降级为 WARNING</i>"]
    -->|"导致连接缓冲区无法容纳大结果集"| Symptom["<b>表面症状 (Surface Symptom)</b><br/>溢出触发 Using join buffer (hash join)<br/><i>协调策略：静默次生告警，防范错误索引</i>"]

    style RootCause fill:#ffe3e3,stroke:#e03131,stroke-width:2px
    style Intermediate fill:#fff3bf,stroke:#f59f00,stroke-width:1.5px
    style Symptom fill:#f1f3f5,stroke:#868e96,stroke-width:1.5px
```

- **协调策略**：
  - 将 `TYPE_MISMATCH` 标记为 **CRITICAL** 严重级别，并作为主因突出报告；
  - 将 `FULL_TABLE_SCAN` 降级为 **WARNING** 或标记为附带症状；
  - 抑制或静默由数据量暴增诱发的次生警报；
  - 避免推荐与类型转换矛盾的新索引，防止开发者盲目建索引后依然无法生效。

---

## 五、 多数据库方言体系与横向扩展

### 5.1 MySQL 与 PostgreSQL 适配层对比

| 特性维度 | MySQL 方言引擎 (`pkg/mysql`) | PostgreSQL 方言引擎 (`pkg/postgresql`) |
| :--- | :--- | :--- |
| **底层解析器** | 纯 Go（基于 TiDB Parser），**零 CGO 依赖** | `pganalyze/pg_query_go`，封装原生 `libpg_query`（需 CGO） |
| **支持数据库版本** | MySQL 5.6, 5.7, 8.0, 8.4+ | PostgreSQL 16, 17+ |
| **执行计划格式** | `EXPLAIN FORMAT=JSON` / Traditional 文本 | JSON 树状执行计划 |
| **元数据与统计信息** | `information_schema` + `mysql.innodb_index_stats` | `pg_class`, `pg_attribute`, `pg_statistic`, `pg_stats` |
| **What-If 评估机制** | 内置自研影子成本模型 (Shadow Cost Engine) | 原生 HypoPG 虚拟索引扩展模式 + 内部离线估算模型双模 |
| **专属高级规则** | 前缀索引截断、Join Buffer 溢出、文件排序算法评估 | 专用索引规则（GIN、BRIN、Partial 局部索引）、DDL 并发锁评估 |

---

### 5.2 接入新数据库方言指南 (Dialect Adaptation)

`sql-gunyu` 具备高度的扩展性。若社区需要接入新的关系型数据库（如 TiDB、OceanBase、MariaDB、SQLite 等），只需实现以下标准扩展接口：

```mermaid
flowchart LR
    S1["<b>Step 1</b><br/>建立包结构<br/><code>pkg/&lt;dialect&gt;/</code>"]
    --> S2["<b>Step 2</b><br/>实现 Agent 接口<br/>契约与生命周期"]
    --> S3["<b>Step 3</b><br/>封装 Parser/Binder<br/>AST 与 Query Block"]
    --> S4["<b>Step 4</b><br/>接入 ExplainDecoder<br/>解析原生执行计划"]
    --> S5["<b>Step 5</b><br/>接入 Metadata<br/>字典与统计信息"]
    --> S6["<b>Step 6</b><br/>注册 I18N 词条<br/>多语言本地化文案"]

    style S1 fill:#e7f5ff,stroke:#1c7ed6
    style S2 fill:#e7f5ff,stroke:#1c7ed6
    style S3 fill:#e6fcf5,stroke:#0ca678
    style S4 fill:#e6fcf5,stroke:#0ca678
    style S5 fill:#fff9db,stroke:#f59f00
    style S6 fill:#f3f0ff,stroke:#7950f2
```

> **接入新方言的实现路径 (6 步走)**：
>
> 1. **建立包结构**：创建 `pkg/<new_dialect>/` 目录并划分子模块；
> 2. **实现 Agent 接口**：满足 `pkg/analysis/agent.go` 的生命周期与分析方法契约；
> 3. **封装 Parser & Binder**：将 SQL 文本转换为标准 AST 与 Query Block，完成表名列名绑定；
> 4. **接入 ExplainDecoder**：解析目标数据库特有的 JSON 或文本执行计划并映射到统一算子；
> 5. **接入 MetadataProvider**：查询目标数据库系统字典中的表结构、现有索引与分布统计；
> 6. **注册 I18N 词条**：在 `locales/<new_dialect>/` 中增加中英文本地化文案并配置映射。

---

## 六、 生产安全、确定性与并发设计

### 6.1 权限沙箱与数据库只读安全

作为需要连接线上或测试数据库的分析工具，`sql-gunyu` 在代码层面构建了严密的安全围栏：

1. **绝对只读权限要求**：
   - MySQL 仅需 `SELECT, PROCESS, SHOW VIEW`；
   - 严禁授予、且引擎逻辑中绝无执行 `INSERT, UPDATE, DELETE, ALTER, DROP, CREATE` 等写指令的可能；
2. **绝对安全 EXPLAIN**：
   - 引擎所有发往数据库的 EXPLAIN 请求**绝不携带 `ANALYZE` 关键字**，杜绝慢查询在分析过程中被意外真实执行导致生产数据库负载飙升；
3. **数据隐私保护**：
   - 审计与建议仅分析元数据与列基数分布，不留存、不打印、不持久化用户的具体业务数据行；所有用于单次分析的字面量在报告中按需脱敏。

---

### 6.2 确定性保证 (Determinism)

- **无时序与环境副作用**：输出报告完全由输入 SQL 文本、执行计划和数据库元数据决定，不依赖系统当前时钟、随机数或运行环境配置；
- **哈希与排序归一化**：
  在 Go 语言中，`map` 迭代具有天然的随机性。`sql-gunyu` 在向报告追加 Issues、候选建议或表关系时，统一按照标识符（如表名、字段名、IssueCode）执行稳定排序（Stable Sort），确保**同一 SQL 在同一环境下生成的报告字节级完全一致**，为自动化测试与断言提供坚实保障。

---

### 6.3 高并发与内存缓存安全

- **`TableInfoCache` 单飞并发保护 (Singleflight)**：
  元数据采集采用 `singleflight` 机制。在高并发慢查风暴场景下，针对同一张表的数十个并发分析请求只会向数据库发起一次系统表查询，避免击垮数据字典；
- **写时复制与线程安全 (Copy-on-Write)**：
  在推演候选虚拟索引时，共享的表元数据与现有索引切片被严格视为不可变对象（Immutable）。所有的虚拟索引添加与路径推演均在轻量级浅拷贝或专用影子副本（Shadow Context）中完成，完全杜绝 Goroutine 间的数据竞争（Data Race），全面通过 `go test -race` 验证。

---

## 七、 未来演进路线 (Roadmap)

开源之后，`sql-gunyu` 将紧密依托社区力量，在以下核心方向持续演进：

1. **智能 SQL 等价改写建议 (Semantic SQL Rewrite Engine)**：
   从“仅提供索引建议”拓展至“代码级重写建议”，针对深分页、低效 OR、NOT IN 子查询、隐式转换等场景自动生成语义严格等价的高性能改写 SQL。
2. **整库工作负载级索引推荐 (Workload-Level Index Selection)**：
   从“优化单条 SQL”演进为“多查询联合统筹优化”，基于全量慢查询日志，在物理存储上限与 DML 写入成本约束下，计算全局收益最大化的索引组合。
3. **国产及更多分布式数据库适配**：
   深度适配 TiDB、OceanBase、PolarDB 等分布式数据库的物理分布算子与执行计划。
4. **LLM 语义增强与交互式顾问**：
   结合大语言模型，将底层严谨的成本数值与规则诊断转化为面向业务研发的通俗自然语言解答与交互式治理咨询。
