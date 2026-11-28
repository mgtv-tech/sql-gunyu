# SQL GunYu 公共 API 规范与生命周期详解


本文档详细说明 `sql-gunyu` 提供的 Go 语言公共 API 接口、配置体系、生命周期与可序列化的 JSON 数据契约。

本项目作为 Go 语言库提供服务，不直接提供 HTTP 服务或网络路由。如需在上层微服务中对外暴露 API，可基于 [OpenAPI 3.0 数据模型规范](../openapi.yaml) 引用数据模型，并在接入层自行实现鉴权、路由、租户隔离与错误响应。

---

## 目录

- [SQL GunYu 公共 API 规范与生命周期详解](#sql-gunyu-公共-api-规范与生命周期详解)
  - [目录](#目录)
  - [架构与设计原则](#架构与设计原则)
    - [核心设计原则](#核心设计原则)
  - [核心接口与生命周期 (pkg/analysis)](#核心接口与生命周期-pkganalysis)
  - [MySQL 适配器 (pkg/mysql)](#mysql-适配器-pkgmysql)
    - [创建 Agent 与懒加载生命周期](#创建-agent-与懒加载生命周期)
    - [分析入口：AnalyzeStatic / Analyze / Explain](#分析入口analyzestatic--analyze--explain)
      - [1. AnalyzeStatic（离线静态审计）](#1-analyzestatic离线静态审计)
      - [2. Analyze（完整综合分析）](#2-analyze完整综合分析)
      - [3. Explain（执行计划表格化）](#3-explain执行计划表格化)
    - [配置选项 (Agent Options)](#配置选项-agent-options)
    - [索引前缀采样基数](#索引前缀采样基数)
    - [有序探测观测](#有序探测观测)
    - [数据库切换与缓存管理](#数据库切换与缓存管理)
  - [PostgreSQL 适配器 (pkg/postgresql)](#postgresql-适配器-pkgpostgresql)
    - [创建 PostgreSQL Agent](#创建-postgresql-agent)
    - [PostgreSQL 专属扩展接口 (DDL / Batch / RuntimePlan)](#postgresql-专属扩展接口-ddl--batch--runtimeplan)
      - [1. DDL 单语句审查 (AnalyzeDDL)](#1-ddl-单语句审查-analyzeddl)
      - [2. DDL 批处理与迁移脚本审查 (AnalyzeDDLBatch)](#2-ddl-批处理与迁移脚本审查-analyzeddlbatch)
      - [3. 离线运行时执行计划审计 (AnalyzeRuntimePlan)](#3-离线运行时执行计划审计-analyzeruntimeplan)
    - [HypoPG 虚拟索引与代价空间](#hypopg-虚拟索引与代价空间)
    - [安全边界与权限要求](#安全边界与权限要求)
  - [请求级选项 (Request Options)](#请求级选项-request-options)
  - [三层策略配置体系 (AgentConfig)](#三层策略配置体系-agentconfig)
    - [1. 诊断策略 (DiagnosticPolicy)](#1-诊断策略-diagnosticpolicy)
    - [2. 方言规则策略 (RulePolicy)](#2-方言规则策略-rulepolicy)
    - [3. 优化与代价配置 (OptimizationConfig)](#3-优化与代价配置-optimizationconfig)
  - [分析报告数据模型 (analysis/v2)](#分析报告数据模型-analysisv2)
    - [执行报告 (ExecutionReport) 与分阶段状态](#执行报告-executionreport-与分阶段状态)
    - [问题列表 (Issues) 与严重级别 (Severity)](#问题列表-issues-与严重级别-severity)
    - [优化建议 (Recommendations) 与可执行 SQL](#优化建议-recommendations-与可执行-sql)
    - [代价评估 (Assessment) 与方案对比](#代价评估-assessment-与方案对比)
    - [原生计划证据 (ExplainResult)](#原生计划证据-explainresult)
  - [多语言支持与离线重新渲染](#多语言支持与离线重新渲染)
    - [Catalog 初始化与语言选择](#catalog-初始化与语言选择)
    - [离线无损重新渲染 (RenderResult)](#离线无损重新渲染-renderresult)
  - [工程实践、并发与安全性](#工程实践并发与安全性)
    - [“先检查结果，后处理错误”原则](#先检查结果后处理错误原则)
    - [并发安全性与生命周期复用](#并发安全性与生命周期复用)
    - [数据库安全性规范](#数据库安全性规范)
    - [数值存储舍入规范 (ULP 容差)](#数值存储舍入规范-ulp-容差)

---

## 架构与设计原则

`sql-gunyu` 采用分层解耦的架构设计：

```text
分析入口 (Agent)
   │
   ├── 语法解析 (Parser/Binder)  ──> AST 结构、位置、查询块推导
   ├── 静态审计 (Static Rules)   ──> 离线 AST 反模式检测
   ├── 原生计划 (EXPLAIN)        ──> 采集只读执行计划 (不带 ANALYZE)
   ├── 元数据与统计 (Metadata)   ──> 读取只读 Catalog、索引定义与基数
   ├── 动态审计 (Dynamic Rules)  ──> 结合 EXPLAIN 与元数据深度诊断
   └── 代价模型 (Cost / What-If) ──> 候选组合搜索、虚拟索引评估、整查询收益对比
```

### 核心设计原则

1. **生产绝对安全**：普通分析路径仅解析 SQL、读取元数据与执行只读 `EXPLAIN`（绝不执行 `EXPLAIN ANALYZE`）。库内部绝不自动执行业务 DDL/DML，绝不自动应用任何推荐的优化 SQL。
2. **离线优先 (Offline-First)**：传入空 DSN 即可构建纯离线 Agent，零网络握手、零数据库依赖，毫秒级执行 AST 静态分析，天然适配 CI/CD 质量门禁。
3. **接口标准化**：通过 `pkg/analysis.Agent` 提供统一的跨引擎抽象，报告输出统一收敛至版本化的 `analysis/v2` 结构。
4. **分阶段可观测性**：分析管线分为严格有序的 6 个阶段（`PARSE`、`STATIC_RULES`、`METADATA`、`NATIVE_EXPLAIN`、`DYNAMIC_RULES`、`COST`）。当在线连接或权限受阻时，会自动降级并保留已完成的离线检查结果。
5. **多语言与无状态重新渲染**：所有报告文案均携带结构化模板引用（`MessageRef`），可以在不重复执行 SQL 解析或数据库查询的情况下，以纯内存计算秒级将报告重新渲染为其他语言。

---

## 核心接口与生命周期 (pkg/analysis)

跨引擎公共抽象位于 `pkg/analysis` 包中。所有数据库适配器（MySQL 与 PostgreSQL）均实现了 `analysis.Agent` 接口：

```go
package analysis

import "context"

// Agent 是跨数据库引擎统一的分析器接口
type Agent interface {
	// Engine 返回当前引擎标识 (EngineMySQL 或 EnginePostgreSQL)
	Engine() Engine

	// ServerVersion 返回连接初始化时探测到的数据库版本，离线 Agent 返回未知零值
	ServerVersion() ServerVersion

	// VersionProfile 返回引擎版本代际与代价模型 Profile
	VersionProfile() VersionProfile

	// Capabilities 返回当前实例支持的分析能力状态列表
	Capabilities() []CapabilityStatus

	// Explain 采集并返回标准化的传统 EXPLAIN 表格行与字段诊断
	Explain(ctx context.Context, sql string, opts ...RequestOption) (*ExplainResult, error)

	// Analyze 执行完整综合分析 (包含静态审计、原生计划、动态规则与代价评估)
	Analyze(ctx context.Context, sql string, opts ...RequestOption) (*AnalyzeResult, error)

	// AnalyzeStatic 仅基于 AST 语法树执行离线纯静态审计，绝不连接数据库
	AnalyzeStatic(ctx context.Context, sql string, opts ...RequestOption) (*AnalyzeResult, error)

	// InvalidateTableInfoCache 清除指定表在内存中的采样统计信息缓存
	InvalidateTableInfoCache(schemaName, tableName string)

	// InvalidateTableCacheAll 清除指定表的所有层级元数据缓存
	InvalidateTableCacheAll(schemaName, tableName string)

	// Close 释放连接池与关联缓存资源
	Close()
}
```

---

## MySQL 适配器 (pkg/mysql)

最低支持 MySQL 5.7。

### 创建 Agent 与懒加载生命周期

```go
func NewAgent(ctx context.Context, dsn string, opts ...Option) (*Agent, error)
func (a *Agent) Connect(ctx context.Context) error
```

- **参数说明**：
  - `dsn`：MySQL 数据库连接串（例如：`user:pwd@tcp(127.0.0.1:3306)/dbname?charset=utf8mb4`）。Agent 会为目录时间字段启用驱动的时间解析，包含省略 `parseTime` 或设置为 `false` 的连接串。
  - `opts`：可选的功能与策略配置函数。
- **生命周期机制**：
  - **离线模式**：传入空字符串 `dsn = ""` 时，构造一个纯静态 Agent，仅用于 `AnalyzeStatic`。
  - **懒加载连接 (Lazy Initialization)**：`NewAgent` 仅在本地完成配置校验、策略深拷贝与国际化 Catalog 初始化，**不会**在构造器中阻塞发起网络连接或握手。可调用 `Connect(ctx)` 为初始连接与版本探测单独设置期限，也可由首次需要连接的分析请求触发。
  - **并发安全**：首批并发调用会共享同一次初始化尝试，且超时与取消遵循各自请求的 `context.Context`。
  - **释放资源**：使用完毕后必须调用 `agent.Close()`。`Close()` 具有幂等性，会等待已受理的请求完成，关闭连接池，并清空内存中的表元数据缓存和计划缓存。配置了 `PersistencePath` 时，`Close` 删除该文件，而不是把它写回磁盘。初始化没有成功发布缓存时，已有文件会保留。

### 分析入口：AnalyzeStatic / Analyze / Explain

#### 1. AnalyzeStatic（离线静态审计）

```go
func (a *Agent) AnalyzeStatic(ctx context.Context, sql string, opts ...RequestOption) (*analysis.AnalyzeResult, error)
```
- **执行逻辑**：解析 SQL 为 AST 语法树，执行所有标记为 `RequiresAST` 的静态规则（例如：检查 `SELECT *`、无 `WHERE` 条件的 `UPDATE`/`DELETE`、与 `NULL` 错误比较、负向条件、深度分页等）。
- **资源消耗**：全程纯内存运算，零网络 IO，耗时通常在 1 毫秒以内。
- **返回值**：返回标准 `AnalyzeResult`，其中 `Execution.Stages` 仅包含已完成的 `PARSE` 与 `STATIC_RULES` 阶段，`Explain` 与 `Assessment` 默认省略。

#### 2. Analyze（完整综合分析）

```go
func (a *Agent) Analyze(ctx context.Context, sql string, opts ...RequestOption) (*analysis.AnalyzeResult, error)
```
- **执行逻辑**：
  1. 执行 SQL 词法/语法解析并运行静态规则。
  2. 若 SQL 涉及物理表，按需获取数据库连接并执行 `USE <db>`（在 Pinned Connection 上保证隔离）。
  3. 采集 `EXPLAIN FORMAT=TRADITIONAL` 与 `EXPLAIN FORMAT=JSON`（两者在一次请求中各仅采集一次）。
  4. 读取元数据、列基数、现有索引与只读统计信息。
  5. 运行动态规则（全表扫描、Filesort、临时表、连接类型等）。
  6. 运行整体代价优化器：枚举候选索引组合，执行虚拟索引评估，计算基准计划与候选计划的相对收益。
- **注意**：即使连接异常或超时，也会保留已完成阶段的静态事实，详见[错误处理原则](#先检查结果后处理错误原则)。

#### 3. Explain（执行计划表格化）

```go
func (a *Agent) Explain(ctx context.Context, sql string, opts ...RequestOption) (*analysis.ExplainResult, error)
```
- **执行逻辑**：仅执行传统的 `EXPLAIN` 语句，并将结果行规格化为包含本地化表头、字段诊断、访问类型提示与扩展信息的 `ExplainResult`。不运行优化器规则与代价计算。

### 配置选项 (Agent Options)

构建 Agent 时，可通过可变参数传入配置：

| Option 函数 | 说明 |
|---|---|
| `WithDefaultLanguage(lang string)` | 设置 Agent 默认语言（如 `"zh"`、`"en"`），请求未指定语言时回退至此配置。 |
| `WithDefaultDatabase(name string)` | 设置未限定物理表名的默认 Database（别名：`WithSchema`）。 |
| `WithCharset(charset string)` | 覆盖默认字符集。 |
| `WithCollation(collation string)` | 覆盖默认排序规则。 |
| `WithAgentConfig(config AgentConfig)` | 统一传入不可变的诊断策略、规则策略与优化算法参数。 |
| `WithResolvedAgentConfig(config AgentConfig)` | 传入已通过 `config.Resolve()` 校验的配置快照。 |
| `WithTableInfoCacheConfig(cfg)` | 覆盖两级表统计缓存配置。Agent 默认的单表原始样本上限跨版本统一为 20,000 行（20 个窗口，受 `DefaultMaxSampledRows = 20000` 约束）。传入 `nil` 关闭缓存。 |
| `WithOptimizationCacheConfig(cfg)` | 配置代价模型与虚拟索引计划的内存缓存。`PersistencePath` 在文件存在时会被加载；`Close` 会删除该文件。 |
| `WithRuleSet(rs *optimizer.RuleSet)` | 显式指定允许执行的规则白名单。 |
| `WithBuiltinRuleSet(name string)` | 指定内置规则集配置文件（如 `"all"`、`"static"`、`"dynamic"`）。 |
| `WithLocaleCatalog(cat *sqli18n.Catalog)` | 注入外部构建的多语言文案目录，完全接管多语言翻译源。 |
| `WithTranslationFiles(files ...string)` | 追加加载自定义的 TOML 翻译文件，覆盖内置的默认文案。 |

### 索引前缀采样基数

MySQL 为完整列宽的索引前缀估算不同键值组合数。同一前缀内调换列顺序，联合估算值相同。样本行缺少投影列时跳过该行，已采到的 SQL `NULL` 则参与键值去重。联合估计会考虑各列及其子集的已有估计，这些统计本身可能与真实总体有偏差。

六列以内最多检查 57 个多列投影。更宽的前缀在统计上界足以确定结果时直接给出估计。其他情况可复用相容的目录统计，成本模型也可回退到较短的前缀。`db.IndexStats.PrefixCardinalities` 中的 0 表示该位置缺少可用估计，尾部连续缺失的位置可省略。

### 有序探测观测

回放 MySQL 正向 `EXISTS` 链时，可将 `cost.WithOrderedProbeProfile(ctx, profile)` 返回的上下文传给 `Agent.Analyze`。调用方在同一份不可变数据上独立采证，采集时保存 `cost.OrderedProbeStatisticsIdentity(infos)`。统计指纹只能核对目录和样本，底表数据的一致性仍需由采集方保证。

`cost.OrderedProbeProfile` 记录可变长度（`len(Levels) >= 2`）线性关系链、带类型的本地等值、直接父层关联、唯一（支持复合列）外侧顺序（`OuterKey []string`）、中间层遍历键（`MiddleKey []string` 或 `Levels[i].OrderKey`）和 `OFFSET + LIMIT`，并在接入时统一做列名小写归一化。`Full` 覆盖所有合格外行，`Prefix` 覆盖到目标命中或耗尽为止。每个外行内按中间层唯一键升序访问，首次明细命中即停止。采集时核实物理键序及原生列比较语义。两组计数分别登记外行、成功外行、未找到任何合格中间行的空查找（两层链固定为 0）及全部明细探测。边界说明：精确的内层物理探测计数与可选 `Build` 计数目前适用于 2 层（外层 -> 末级）和 3 层（外层 -> 中层 -> 末级）链；4 层及以上链保留外层观测基数与前缀排名，内层探测代价回退到模型估算。常规分析沿用原有采样预算。缺少完整、适用的观测时，规划器沿用已有估算。

可选字段 `Build`（仅适用于 2 层或 3 层链）描述独立的内侧构建。对中层关系应用本层谓词和沿等值绑定传入的外层常量，保留没有对应外行的键。`EligibleRows` 统计合格中层行，`MatchingRows` 统计其中有合格明细的行，`JoinedRows` 统计全部匹配行对，`DistinctKeys` 统计匹配行对中完整中外关联元组的不同值数。构建消费全部行对，外侧有序查找可消费观测前缀。此估算假设临时键在内存中，要求直接、类型兼容的非空整数绑定、覆盖外主键的匹配及完整的末级等值索引。省略 `Build` 可独立使用前缀。

### 数据库切换与缓存管理

```go
// 原子切换后续请求的默认 Database (会在 Pinned Connection 上执行 USE 验证)
func (a *Agent) UseDatabase(ctx context.Context, database string) error

// 清除指定表在 Sample 缓存层的统计采样数据
func (a *Agent) InvalidateTableInfoCache(schemaName, tableName string)

// 清除指定表在 Base 与 Sample 两级缓存的所有元数据
func (a *Agent) InvalidateTableCacheAll(schemaName, tableName string)
```

- 当业务执行了 DDL 或大批量数据导入后，应主动调用 `InvalidateTableCacheAll` 避免优化器读取到陈旧的统计信息。

---

## PostgreSQL 适配器 (pkg/postgresql)

### 创建 PostgreSQL Agent

`pkg/postgresql` 提供了面向 **PostgreSQL 16 和 17** 的独立适配器：

```go
func NewAnalysisAgent(ctx context.Context, dsn string, options ...Option) (*AnalysisAgent, error)
```

`NewAnalysisAgent` 只校验本地配置，不建立连接。可以调用 `Connect(ctx)` 提前连接；否则首次 `Analyze` / `Explain` 触发一次合并初始化。`Close` 拒绝新请求并等待已接纳请求退出，再释放连接与自有缓存。取消的等待者不取消其他请求的初始化。

统一分析记录 PARSE、STATIC_RULES、METADATA、NATIVE_EXPLAIN、DYNAMIC_RULES、COST 六个阶段。连接、原生计划或成本阶段失败时，返回已完成的诊断、表快照和计划证据；应同时检查结果与错误。解析失败返回 `ReportStatus=NOT_AVAILABLE` 的执行报告。统一入口中的 DDL 只作离线审查，专用 `AnalyzeDDL` 仍可显式读取目录。

`WithBuiltinRuleSet("all"|"static"|"dynamic")`、`WithRequestBuiltinRuleSet` 和 `WithRuleRegistry` 支持规则配置，`plan` 是 `dynamic` 的别名。自定义规则实例须允许并发读取。`WithMetadataCacheConfig` 显式开启目录复用，未配置时保持默认采集路径。采样需要独立启用。

`WithDefaultSchema` 与 `WithRequestDefaultSchema` 只为 `AnalyzeStatic` 声明未限定表名的默认 schema，记录在 `context.default_schema`，与连接 `database` 分开。空请求值保留最后一个非空值或 Agent 默认；非法 UTF-8、NUL、超过 63 字节的名字会拒绝。显式 schema 只属于该表；CTE 名称不会列为物理表。静态表名保持 `NOT_COLLECTED`，不声称目录存在或 OID 绑定。连接分析使用实际会话 `search_path`，忽略 Agent 静态默认并拒绝显式请求 schema。

解析器 `Bind` 可消费 `RelationMetadata.Columns`，输出按 query block 保留顺序的 `Outputs`，支持星号、多层派生表、CTE 和显式聚合别名。`Complete=false` 表示有未证明的输出；字段绑定和来源链不构成谓词下推或物理列等价证明。`QueryBlockSQL` 从原生语法恢复完整 SELECT，保留相关条件，但会规范化格式。

- **版本探测**：连接建立后会读取 `server_version_num`，仅支持 PostgreSQL 16.x 与 17.x。其他大版本会返回 `UnsupportedServerVersion` 错误。
- **环境要求**：AST 语法树解析基于 `github.com/pganalyze/pg_query_go/v6`，因此编译与运行时必须启用 **CGO** 并具备可用的 C 编译工具链。
- **参数化查询限制**：当前分析管线要求传入单条完整的非参数化 SQL。若 SQL 中包含 `$1, $2` 等位置参数占位符，将在解析阶段前直接返回 `UnsupportedParameterizedSQL` 错误。

### PostgreSQL 专属扩展接口 (DDL / Batch / RuntimePlan)

除了通用的 `Agent` 接口，PostgreSQL 适配器还提供了针对数据治理的专项入口：

#### 1. DDL 单语句审查 (AnalyzeDDL)
```go
func (agent *AnalysisAgent) AnalyzeDDL(ctx context.Context, sql string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, error)
```
- 针对单条 DDL 或数据运维语句（如 `CREATE TABLE`、`ALTER TABLE`、`DROP INDEX`、`TRUNCATE`、`VACUUM FULL`、`CREATE INDEX`、`CLUSTER`、`GRANT`、`SET lock_timeout` 等）进行风险审查。
- 连接模式下会结合只读 Catalog 校验对象依赖、外键约束、并发锁开销与分区键规范；绝不实际执行该 DDL。

#### 2. DDL 批处理与迁移脚本审查 (AnalyzeDDLBatch)
```go
func (agent *AnalysisAgent) AnalyzeDDLBatch(ctx context.Context, sql string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, error)
```
- 审查包含多条语句的上线变更脚本：检查事务块包装（`BEGIN ... COMMIT`）、`CREATE INDEX CONCURRENTLY` 的执行上下文、Enum 枚举值扩充顺序、`NOT VALID` 约束与后续 `VALIDATE` 的拆分合理性、锁超时设置等。

#### 3. 离线运行时执行计划审计 (AnalyzeRuntimePlan)
```go
func (agent *AnalysisAgent) AnalyzeRuntimePlan(ctx context.Context, raw []byte, serverVersion string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, error)
```
- 离线消费业务方已经通过 `EXPLAIN (ANALYZE, FORMAT JSON)` 采集到的原始 JSON 计划。无需数据库连接，纯离线诊断运行时的 Hash Batch 溢出、行数估算严重偏差、Seq Scan 过滤损耗与真实执行时间热点。

### HypoPG 虚拟索引与代价空间

PostgreSQL Agent 仅通过 HypoPG 评估候选索引。在同一专用会话内，对同一 SQL 获取基线与候选的原生 `EXPLAIN`。两侧各自保留规划器估计的 `Plan Rows`。

评估场景引用一起提交的候选和索引动作，各候选也反向引用对应的评估。候选评估的 `used_action_ids` 标明原生计划实际采用的动作，`used_indexes` 保留显示名称。索引设计标识包含 schema、表和索引定义，可区分跨 schema 的同名索引。调用方应把 ID 作为不透明标识，用索引定义中的名称展示。

已完成的 HypoPG 比较通过 `assessment.evaluations[].candidate.native_accesses` 保留候选计划的原生关系和索引访问节点。每条证据包含 `plan_path`（根为 `0`，后接从零计数的子节点位置）、`native_method` 和可用的 `physical_relation` schema 与表名。Bitmap Index Scan 保留自己的路径，可从所属的 Bitmap Heap Scan 获得物理表信息。`index_used` 保留原生索引名。`HYPOTHETICAL` 记录的 `action_id` 指向同一评估提交的动作，原生名称仅在当次会话内有效。`PHYSICAL` 由观察到的物理表和索引名限定。`UNRESOLVED` 保留身份不明确的原生索引名。同一动作被多个节点采用时，每个节点都有独立记录，`used_action_ids` 只列一次。

SQL 归属成立时，节点的 `target` 记录 SQL 引用和查询块。`set_branch_query_block_id` 来自已绑定的 SQL 分支，与计划子节点顺序无关。归属不明确时，`binding_reason` 记录 `SOURCE_NOT_BOUND`、`AMBIGUOUS_SOURCE` 或 `PLANNER_ALIAS_UNCERTAIN`，最后一项包含可能由规划器添加数字后缀的别名。`relation_label` 保留 EXPLAIN 的标签。候选的 `targets` 记录生成设计的来源，节点证据记录规划器采用的位置。旧报告可以省略 `native_accesses`。

PostgreSQL 表达式诊断和生成的索引候选可通过目标中的 `predicate_sources` 记录原始谓词来源。每项包含 `query_block_id`、`clause`（`WHERE` 或 `JOIN_ON`）、从零计数的 `clause_ordinal`（整个语句 AST 的子句列表位置）、`branch_ordinal`（该子句有界析取范式中的分支位置），以及列操作数的字节 `location`。共同合取项在各分支分别记录；否定或展开不完整时不声明分支。候选只记录可证明的查找键操作数，采用情况仍由原生计划决定。序号仅对当前 SQL 有效，SQL 换序后可以变化。

比较两侧的包装列分别保留诊断。只有索引目录、每个操作数的 SQL 引用及原生节点均能证明时，表达式才吸收自身顺序扫描诊断。仅解释部分 OR 分支时保留扫描；JOIN 保留侧、已被服务的同键谓词、遮蔽或歧义别名，以及可能由规划器添加后缀的别名保持独立诊断。无法精确匹配的原生变换不做合并。

只有一个索引动作的场景将 `independent_evaluation` 设为 true。设计的 `final_decision.evaluation_id` 指向该单项场景，`evaluation_ids` 同时保留单项和组合评估。每个场景保留各自的证据和 `decision.reason_code`：

| 评估状态 | 原因码 | 含义 |
| --- | --- | --- |
| `COMPLETE` | `HYPOPG_COST_REDUCED` | 规划器采用了至少一个假想索引，估算的整句规划成本下降。 |
| `COMPLETE` | `HYPOPG_INDEX_NOT_ADOPTED` | 候选计划中未能归属到任何提交的假想索引，仍保留两侧的原生成本。 |
| `COMPLETE` | `HYPOPG_COST_UNCHANGED`、`HYPOPG_COST_INCREASED` | 规划器采用了至少一个假想索引，估算成本持平或上升。 |
| `FAILED` | `HYPOPG_RENDER_FAILED`、`HYPOPG_CREATE_INDEX_FAILED`、`HYPOPG_CANDIDATE_EXPLAIN_FAILED`、`HYPOPG_CANDIDATE_TIMEOUT_OR_CANCELLED` | 场景已尝试，可保留基线，但没有候选计划或比较结果。`scenario.action_ids` 保留拟提交的动作，`scenario.changes` 只记录实际创建成功的假想索引。 |

组合场景按 `used_action_ids` 区分实际采用的成员，成本和决策属于整个场景。索引建议仍为咨询性质。

报告最多发布一条量化组合建议，决策码为 `HYPOPG_COMBINATION_BENEFIT`。两个成员都须有同一基线下已完成的单项比较，组合的原生访问节点须确认两个提交索引都被采用。组合的整句规划成本须严格低于基线和同一基线下所有已完成且可比较的单项成本。多个组合符合条件时选成本最低的，成本相同按评估 ID 决定。选择范围以搜索预算内已评估的场景为限。

组合建议替换两个成员原有的单独建议。其他设计保留各自的独立决策和符合条件的咨询建议。`benefit.assessments` 记录一项 `WHOLE_QUERY` 收益，依据为 `NATIVE_PLANNER`，归属为 `EXACT_ACTION_SET`，指标是单位为 `POSTGRESQL_NATIVE_COST` 的 `NATIVE_PLANNER_COST`。建议与收益引用同一个组合评估，提交动作和实际采用动作都与建议动作集合一致。单项比较继续保留各自的估算和指标。动作交付为 `ADVISORY_ONLY`，物理索引和运行表现待另行验证。

启用 HypoPG 后，Agent 按已绑定的引用生成普通 B-tree 设计，覆盖 JOIN、自连接和子查询内外层。每个引用最多产生首选设计、去掉 INCLUDE 的窄设计、一种替代等值键序和一种替代范围首键。范围键序优先考虑显式 ORDER BY 的首个非等值键，其余按目录统计和稳定列名确定。两种范围键序各自保留方向和 NULL 排序，由规划器对原 SQL 分别评估。

相同物理定义共用一个候选和一次单项评估。候选的 `targets` 保留来源别名和查询块，索引动作指向物理表。同表具有相同键列集合的普通 B-tree 设计各自评估。CTE、派生表和集合运算沿用现有候选策略。

默认搜索预算为八个单项和两个符合条件的组合。超出单项预算的设计仍保存在 `assessment.candidates`，状态为 `NOT_EVALUATED`，原因为 `SEARCH_INCOMPLETE`。搜索中断后未轮到的设计用 `HYPOPG_EVALUATION_INTERRUPTED`；两者都没有评估引用。预算截断或场景失败可使 COST 阶段返回 `PARTIAL`，对应原因分别为 `SEARCH_INCOMPLETE`、`HYPOPG_SCENARIO_FAILED`。

可恢复的场景错误通过保存点在同一可重复读事务内恢复，超时或取消则停止后续评估。只有快照可信且清理成功才保留已完成的比较；调用方取消时仍返回上下文错误。如果清理失败，两种启用模式都会丢弃专用会话和本次 HypoPG 比较，返回带类型的 `PROVIDER_UNAVAILABLE` 错误，COST 原因为 `HYPOPG_CLEANUP_FAILED`。

通过 `AgentConfig.OptimizationConfig.HypoPGMode` 配置：

- `HypoPGDisabled`（默认）跳过 what-if，保留诊断、原生计划和 advisory 候选。
- `HypoPGPreferred` 在场景失败但证据仍可信时返回部分报告；扩展未安装等导致无法运行时，报告记录 `NOT_EVALUABLE` 和 `HYPOPG_UNAVAILABLE`，保留已有证据。
- `HypoPGRequired` 在 provider 或场景失败时返回带类型的 `PROVIDER_UNAVAILABLE` 错误，并返回部分报告，保留通过清理检查的原生比较。

Agent 使用 `POSTGRESQL_NATIVE_HYPOPG` provider，单位为 `POSTGRESQL_NATIVE_COST`。

### 安全边界与权限要求

- PostgreSQL 普通分析仅执行 `EXPLAIN (FORMAT JSON, VERBOSE TRUE, SETTINGS TRUE, COSTS TRUE)`，**绝不带 `ANALYZE`**。
- 建议配置专用只读账号，授予待分析 Schema 的 `USAGE` 权限与被分析表的 `SELECT` 权限，以便读取 `pg_catalog` 与 `pg_stats`。
- 测试环境连接串通过环境变量 `SQL_GUNYU_POSTGRES_TEST_DSN` 指定，且必须指向完全可丢弃的本地或测试专用数据库。

---

## 请求级选项 (Request Options)

在调用 `Analyze`、`AnalyzeStatic` 或 `Explain` 时，可传入单次请求生效的配置项（后传入的选项覆盖先传入的选项）：

```go
// 覆盖单次调用的响应语言 ("zh" 或 "en")
analysis.WithLanguage(lang string)

// 覆盖单次调用未限定物理表时的默认 Database
analysis.WithDatabase(database string)

// 开启或关闭优化器候选搜索过程的跟踪日志 (Trace)
analysis.WithOptimizationTrace(enabled bool)

// 开启或关闭诊断详情展示
analysis.WithDiagnosticDetails(enabled bool)

// 显式允许输出改写 SQL (默认 false，仅安全改写生效)
analysis.WithExecutableRewrites(enabled bool)
```

对于 MySQL 适配器，`pkg/mysql` 命名空间下也提供了等价的兼容别名：
- `mysql.WithRequestLanguage(lang string)`
- `mysql.WithRequestDatabase(database string)`
- `mysql.WithRequestBuiltinRuleSet(name string)`
- `mysql.WithRequestRuleSet(rs *optimizer.RuleSet)`

---

## 三层策略配置体系 (AgentConfig)

为了避免配置项混乱与全局变量污染，`sql-gunyu` 采用三层权责分明的配置体系，在 `NewAgent` 或 `NewAnalysisAgent` 阶段进行统一校验并冻结：

```go
config := mysql.DefaultAgentConfig()
// 或 postgresql.DefaultAgentConfig()
```

```text
               ┌────────────────────────────────────────────────────────┐
               │                      AgentConfig                       │
               └────────────────────────────────────────────────────────┘
                                           │
         ┌─────────────────────────────────┼────────────────────────────────┐
         ▼                                 ▼                                ▼
┌──────────────────────┐        ┌──────────────────────┐        ┌──────────────────────┐
│   DiagnosticPolicy   │        │      RulePolicy      │        │  OptimizationConfig  │
│ (跨数据库诊断与门槛) │        │   (方言专属审计规则) │        │ (代价模型与候选搜索) │
└──────────────────────┘        └──────────────────────┘        └──────────────────────┘
```

### 1. 诊断策略 (DiagnosticPolicy)

`analysis.DiagnosticPolicy` 仅负责行数证据阈值与最终的严重级别覆盖。纯 AST 静态规则不得推断表行数，此阈值仅结合元数据与计划生效：

```go
// 1. 证据行数门槛 (包含式下界；传 0 时自动从默认值补充)
config.DiagnosticPolicy.Thresholds.LargeTableRows = 100_000 // 大表行数门槛 (默认 10,000)
config.DiagnosticPolicy.Thresholds.LargeScanRows = 10_000   // 大扫描行数门槛 (默认 1,000)
config.DiagnosticPolicy.Thresholds.LargeSortRows = 20_000   // 大排序行数门槛 (默认 10,000)

// 2. 最终严重级别覆盖 (Key 可以是稳定 Issue Type 或 Rule 名称，Type 优先)
config.DiagnosticPolicy.Severity.Overrides["FULL_TABLE_SCAN"] = analysis.SeverityCritical
```

### 2. 方言规则策略 (RulePolicy)

控制哪些规则参与执行、禁用特定函数、调整规则参数：

```go
// 禁用指定规则 (按规则标识)
config.RulePolicy.DisabledRules = map[string]bool{
    "sql_style.select_star": true,
}

// 拦截危险函数调用
config.RulePolicy.ForbiddenFunctions = []string{"sleep", "benchmark"}

// 规则阈值
config.RulePolicy.MaxSQLLength = 4096      // SQL 最大允许长度
config.RulePolicy.MaxWhereInItems = 50     // IN 谓词元素最大数量
```

### 3. 优化与代价配置 (OptimizationConfig)

控制整查询 what-if 代价模型的搜索范围与建议阈值：

```go
config.OptimizationConfig.MaxGlobalCandidates = 8     // 全局候选索引上限 (默认 8)
config.OptimizationConfig.MaxNewIndexesPerTable = 3   // 单表候选索引上限 (默认 3)
config.OptimizationConfig.MaxGlobalDesigns = 4096     // 物理设计组合评估上限 (默认 4096)
config.OptimizationConfig.MinImprovementPercent = 10  // 推荐方案最低改善百分比 (如 10%)
config.OptimizationConfig.EnableOptimizationTrace = false
```

---

## 分析报告数据模型 (analysis/v2)

`Analyze` 返回的 `*analysis.AnalyzeResult` 是一个完全自包含的树状报表结构：

```json
{
  "schema_version": "analysis/v2",
  "execution": {
    "status": "COMPLETED",
    "report_status": "AVAILABLE",
    "stages": [
      { "id": "PARSE", "status": "COMPLETED" },
      { "id": "STATIC_RULES", "status": "COMPLETED" },
      { "id": "METADATA", "status": "COMPLETED" },
      { "id": "NATIVE_EXPLAIN", "status": "COMPLETED" },
      { "id": "DYNAMIC_RULES", "status": "COMPLETED" },
      { "id": "COST", "status": "COMPLETED" }
    ]
  },
  "summary": {
    "status": "COMPLETE",
    "issue_count": 1,
    "recommendation_count": 1,
    "conclusion": { "text": "模型估算为 orders 表新增复合索引可避免全表扫描与文件排序。" }
  },
  "issues": [ ... ],
  "recommendations": [ ... ],
  "assessment": { ... },
  "explain": { ... }
}
```

### 执行报告 (ExecutionReport) 与分阶段状态

`result.Execution` 记录了当前分析的完整执行履历：
- `execution.status`：整个执行的生命周期状态：
  - `COMPLETED`：全部阶段正常跑完。
  - `PARTIAL`：部分阶段完成（例如静态检查完成，但连接数据库失败）。
  - `FAILED`：语法错误导致完全无法继续。
- `execution.report_status`：
  - `AVAILABLE`：报告可用（可以展示诊断结论）。
  - `NOT_AVAILABLE`：未生成有效报告。
  - `INVALID`：报告未通过内部一致性校验。
- `execution.stages`：严格按顺序排列的 6 个阶段（`PARSE`、`STATIC_RULES`、`METADATA`、`NATIVE_EXPLAIN`、`DYNAMIC_RULES`、`COST`）。每个阶段具备状态（`COMPLETED`、`PARTIAL`、`FAILED`、`SKIPPED`、`NOT_APPLICABLE`）和稳定的错误原因码。

PostgreSQL 将调用方取消、调用方 context 截止时间和服务端 SQLSTATE `57014`
分别报告为 `CANCELLED`、`DEADLINE_EXCEEDED` 和 `QUERY_CANCELLED`。最后一项可由
`statement_timeout` 或其他服务端取消产生，仅凭错误码不区分来源。SQLSTATE `42501`
及不可读的规划器统计报告为 `INSUFFICIENT_PRIVILEGES`，类型化错误保留原始 cause。

后续阶段失败仍保留已完成的静态检查与目录结构。如果读取列和索引后目录收集失败，
只保留已完成结构及目录行数估计，`statistics.scope` 为 `["ROW_ESTIMATE"]`，未知值
保持不可用。`db.CollectionError.BaseRelations()` 返回该不完整快照的独立副本，
不会将其作为成功结果缓存。缺统计告警按表保留受控的中英文说明，即使随后原生
EXPLAIN 失败也不会丢失。原生估算仍是规划器估算，不补充自定义兜底成本或用户行采样。

调用方 context 约束整个请求；服务端已有的 `statement_timeout` 约束单条语句。
没有新增逐阶段超时配置，HypoPG 单项／组合数量预算保持独立。中断后停止后续阶段和
候选提交；会话清理成功才保留已完成比较，未尝试设计标记为
`HYPOPG_EVALUATION_INTERRUPTED`。收到错误时仍应检查同时返回的非空报告。
分析继续使用不带 ANALYZE 的 EXPLAIN，不执行调用方 DML。

### 问题列表 (Issues) 与严重级别 (Severity)

`result.Issues` 包含审计发现的缺陷与风险：
- `issue.Code`：稳定的机器可读标识（如 `FULL_TABLE_SCAN`、`WHERE_COMPARE_NULL`、`IMPLICIT_TYPE_CONVERSION`）。
- `issue.Severity`：数值型严重级别枚举：
  - `0` / `SeverityInfo`（提示）
  - `1` / `SeverityNotice`（注意）
  - `2` / `SeverityWarning`（警告）
  - `3` / `SeverityError`（错误）
  - `4` / `SeverityCritical`（致命缺陷）
- `issue.Title.Text` & `issue.Description.Text`：已本地化的标题与详细描述。
- `issue.Targets`：命中的物理表、别名与查询块位置。

### 优化建议 (Recommendations) 与可执行 SQL

`result.Recommendations` 包含优化器遴选出的改善方案：
- `rec.Title.Text`：方案标题。
- `rec.Actions`：方案动作列表。当方案包含多个索引时，必须作为整体评估：
  - `action.Kind`：`INDEX`（新增索引）、`REWRITE`（改写语句）、`OPERATIONAL`（运维调整）。
  - `action.Execution.Availability`：`AVAILABLE`（已生成可执行 SQL）、`ADVISORY_ONLY`（仅建议，无自动 SQL）。
  - `action.Execution.SQL`：可执行的 DDL 语句，例如：`CREATE INDEX idx_a_b ON t (a, b)`。

当 MySQL 的 FirstMatch 驱动侧仍有未应用的外层绑定，且非唯一 `ref` 查找只有平均扇出或回退估计、缺少实际传入键的分布证据时，评估会记录 `FIRST_MATCH_CONDITIONAL_PROBE_EVIDENCE_MISSING` 并保留独立对比。命中该限制的选中方案输出 `ADVISE`、`QUALITATIVE` 和 `ADVISORY_ONLY`，省略可执行与审阅用建索引 SQL。

当 MySQL 计划携带算子成本区间（`has_cost_interval`、`cost_lower`、`cost_upper`）或查找证据标志（`loose_scan_uses_row_marginal`、`first_match_uses_unconditioned_fanout`）时，这些字段会随 `ModelPlanEstimate` 一并序列化，确保反序列化后的报告投影仍严格执行发布门禁。成本区间门禁使用保守效率提升 `(基线成本下界 / 候选成本上界 - 1) * 100` 与 `recommendation_threshold_percent` 比较，低于阈值时记录 `MODEL_BENEFIT_INTERVAL_CROSSES_THRESHOLD` 并降级为仅建议。

### 代价评估 (Assessment) 与方案对比

`result.Assessment.Evaluations` 记录了方案在统一内部模型（如 `whole-query-work-v4`）下的对比：
- `baseline`：基准计划指标（当前数据库状态）。
- `candidate`：应用了建议变更后的虚拟候选计划指标。
- `comparison.cost.model_cost_reduction_percent`：预估整查询代价改善百分比（如 `85.5%`）。
- `comparison.cost.estimated_rows_reduction_percent`：预估累计扫描行数削减百分比。
- `comparison.plan_changes`：访问路径与物理算子的演变（如 `ALL -> ref`，`filesort: true -> false`）。

对带 `ORDER BY` 和 `LIMIT` 的相关 `EXISTS`，如果已有索引缺少排序元数据，而且补全这些信息可能改变所选访问路径，模型会将该比较标为不可评估。

### 原生计划证据 (ExplainResult)

`result.Explain` 携带同次请求采集到的原生传统执行计划：
- `result.Explain.Headers`：本地化表头（如 `["id", "select_type", "table", "type", "possible_keys", "key", ...]`）。
- `result.Explain.Rows`：各行数据，包含 `SelectType`、`AccessType`、`Rows`、`Filtered`、`Extra` 等结构化字段。前端无需再单独调用一次 `Explain()`。

---

## 多语言支持与离线重新渲染

### Catalog 初始化与语言选择

`sql-gunyu` 内置了国际化多语言词库（目前已内置英语 `en` 与简体中文 `zh`，资源位于 `locales/common/`、`locales/mysql/`、`locales/postgresql/`）：
1. **Agent 默认语言**：通过 `WithDefaultLanguage("zh")` 指定。
2. **请求级覆盖**：通过 `analysis.WithLanguage("en")` 覆盖单次调用的返回语言。
3. **回退链**：请求语言未命中时回退到 Agent 默认语言，最后回退至内置英文。

### 离线无损重新渲染 (RenderResult)

所有生成的问题描述、建议摘要与说明均带有 `MessageRef`（包含模板 ID 与参数）。已持久化的报告可以在未来任意时刻**无损切换语言**，无需重新连接数据库或重新解析 SQL：

```go
// 将一份英文报告以纯内存方式快速转译为中文，不产生任何网络或数据库开销
zhResult := agent.RenderResult(enResult, "zh")
```

`RenderResult` 不会修改入参对象，而是生成一份安全独立的深拷贝。

---

## 工程实践、并发与安全性

### “先检查结果，后处理错误”原则

在调用 `agent.Analyze` 时，务必**先检查 `result`，再处理 `err`**：

```go
result, err := agent.Analyze(ctx, sql)
if result != nil && result.Execution != nil {
    // 即使 err != nil (例如数据库连接超时或凭证失效)，
    // result 仍然完好保留了已完成的词法分析与 AST 纯静态审计问题！
    if result.Execution.ReportStatus == analysis.ReportStatusAvailable {
        processIssues(result.Issues)
    }
}
if err != nil {
    log.Printf("在线分析未完全完成: %v", err)
}
```

### 并发安全性与生命周期复用

- **长生命周期单例**：`Agent` 内部维护了高效的并发安全缓存（表元数据缓存与代价评估缓存），建议在整个应用程序生命周期中复用 `Agent` 实例。
- **高并发支持**：每个并发请求必须传入携带超时控制的独立 `context.Context`，严禁所有请求共享无超时的 Context。
- **严禁在分析中调用 Close**：调用 `agent.Close()` 会阻塞并等待当前活跃请求完成，切勿在并发请求执行期间销毁 Agent。

### 数据库安全性规范

1. **零写入、零执行**：本库分析链路绝不执行业务 DDL/DML，绝不执行带 `ANALYZE` 的分析语句，绝不自动应用推荐的索引。
2. **测试库隔离**：单元测试与 CI 门禁默认采用纯离线测试。集成测试必须配置专用的可丢弃库（如 `SQL_GUNYU_POSTGRES_TEST_DSN`），严禁直连生产数据库进行破坏性回归。

### 数值存储舍入规范 (ULP 容差)

在报告校验与 JSON 序列化反序列化过程中，针对浮点数指标（如 `absolute_change = candidate - baseline`），系统内置了**4 个向内 ULP（Unit in the Last Place）**的 IEEE 754 二进制浮点存储舍入容差预算。这保障了报告在各语言微服务与 JSON 存储系统传输时，不会因浮点微小舍入被误判为数据损坏。
