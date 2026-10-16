# PostgreSQL 独立引擎技术设计

> 状态：Draft for Review
>
> 架构原则：只共享公共 API，MySQL/PostgreSQL 分析实现完全隔离
>
> 参考版本：PostgreSQL 17
>
> 首批验证版本：PostgreSQL 16、17
> 参考计划：[PostgreSQL 16/17 支持实施计划](postgresql_support_plan.md)

## 1. 背景

`sql-gunyu` 当前是完整的 MySQL 分析引擎。parser、AST、名称解析、EXPLAIN、元数据、规则、索引设计和成本模型均包含 MySQL/InnoDB 语义。

PostgreSQL 与 MySQL 在以下方面不存在可靠的一一映射：

- SQL 语法、AST 和名称解析；
- 数据类型、函数、运算符、collation 和 NULL 语义；
- JSON EXPLAIN 结构和物理算子；
- 系统目录和统计信息；
- 索引 access method、operator class、partial/expression/INCLUDE index；
- 页、heap、visibility、bitmap、parallel 和 JOIN 成本模型；
- DML、CTE、行锁和方言 rewrite。

因此本设计不抽取公共 IR、公共 NativePlan、公共规则、公共 Planner 或公共缓存。MySQL 与 PostgreSQL 作为两个独立引擎实现相同的外部 API。

## 2. 设计原则

1. **只共享 API**：共享调用接口、请求/响应 DTO、错误码和 JSON/OpenAPI 契约。
2. **引擎完全隔离**：parser 到 cost/what-if 的所有数据库分析实现分别维护。
3. **不改造 MySQL 来迁就 PostgreSQL**：优先保持现有 MySQL API、行为、golden 和性能。
4. **不做有损映射**：PostgreSQL 特性直接在 PostgreSQL 模型中表达。
5. **明确能力边界**：PostgreSQL 内部使用 Version Profile 和 Capability；不支持能力显式降级。
6. **成本空间隔离**：MySQL internal、PostgreSQL internal 和 PostgreSQL native/HypoPG 是三个独立成本空间；只允许在同一 Provider 和完整 identity 内比较 baseline/candidate。
7. **语义正确优先**：无法证明安全的 rewrite 或索引建议不输出可执行 SQL。

## 3. 目标与非目标

### 3.1 目标

- 提供统一 `analysis.Agent` API。
- 新增完整独立的 PostgreSQL 16/17 分析引擎。
- 覆盖静态审计、连接分析、原生 EXPLAIN、元数据/统计、索引建议和 what-if。
- PostgreSQL 17 作为参考模型，成本按 16/17 主版本 Profile 适配。
- 支持未来通过新增 PostgreSQL Profile 扩展 18/19，而不重构成本模块。
- 保持 MySQL 调用方和 JSON 契约兼容。

### 3.2 非目标

- 不共享 parser、AST、semantic model 或 IR。
- 不共享 NativePlan 或 EXPLAIN decoder。
- 不共享规则框架或规则实现。
- 不共享 metadata/catalog model、collector 或 cache。
- 不共享 cost plan、search、access path 或公式。
- 不实现统一数据库构造器来隐藏 DSN 和引擎选项差异。
- 不复刻 PostgreSQL optimizer 或保证执行时间提升。
- 不在库路径执行 `EXPLAIN ANALYZE`、用户 DML、DDL 或推荐 SQL。

## 4. 总体架构

```text
                              pkg/analysis
          Agent / Request / Result / Diagnostic / Error API
                                  |
                   +--------------+--------------+
                   |                             |
         MySQL API Adapter（未来）       PostgreSQL AnalysisAgent
                   |                             |
          +--------+--------+           +--------+--------+
          | MySQL Engine    |           | PostgreSQL Engine|
          | parser/AST      |           | parser/AST       |
          | semantic model |           | semantic model   |
          | binder         |           | binder           |
          | metadata/cache |           | metadata/cache   |
          | explain/plan   |           | explain/plan     |
          | rules          |           | rules            |
          | cost/what-if   |           | cost/what-if     |
          +----------------+           +------------------+
```

两个引擎之间没有数据库分析对象流转。首版由 PostgreSQL `AnalysisAgent` 实现公共 API；现有
`mysql.Agent` 及其 pipeline、方法签名和 JSON 结果完全不改动，也不要求实现公共接口。
未来迁移 MySQL 时再增加独立 Adapter，把 MySQL 内部结果转换为公共 DTO。

## 5. 共享与隔离边界

### 5.1 共享

共享范围严格限定为：

- `analysis.Agent` 接口；
- 通用请求字段和 `RequestOption`；
- Engine、ServerVersion、公开 Capability 状态；
- Issue、Suggestion、Action；
- AnalyzeResult、ExplainResult；
- WhatIf 对外状态和相对收益字段；
- AnalysisStatus、Diagnostic、AnalysisError；
- 公共错误码；
- JSON/OpenAPI schema；
- API contract test。

现有 `pkg/collections`、`pkg/i18n` 等纯工具包可以继续使用，但不新增数据库分析共享层。

### 5.2 不共享

| 领域 | MySQL | PostgreSQL |
|---|---|---|
| Parser | TiDB Parser | pg_query_go |
| AST/Visitor | MySQL AST | PostgreSQL AST |
| Semantic Model | MySQL 自有 | PostgreSQL 自有 |
| Binder | MySQL 名称规则 | search_path/OID/PG 名称规则 |
| Metadata | information_schema/MySQL 系统表 | pg_catalog/pg_stats |
| Statistics | MySQL histogram/sample | PG MCV/histogram/extended stats |
| Native Plan | MySQL EXPLAIN model | PostgreSQL plan tree |
| Rules | MySQL Registry/Rule | PostgreSQL Registry/Rule |
| Index Model | InnoDB index | PG access method/opclass index |
| Candidate Design | MySQL 自有 | PostgreSQL 自有 |
| Cost Model | MySQL 5.6/5.7/8.0 | PostgreSQL 16/17 |
| What-if Search | MySQL backend | PostgreSQL backend |
| Cache | MySQL key/value | PostgreSQL key/value |
| SQL Renderer | MySQL quoting/DDL | PostgreSQL quoting/DDL |
| Fixtures | MySQL workload fixture | PostgreSQL 16/17 fixture |

## 6. 公共 API

### 6.1 Agent 接口

```go
package analysis

type Agent interface {
    Engine() Engine
    ServerVersion() ServerVersion
    VersionProfile() VersionProfile
    Capabilities() []CapabilityStatus

    Explain(
        context.Context,
        string,
        ...RequestOption,
    ) (*ExplainResult, error)

    Analyze(
        context.Context,
        string,
        ...RequestOption,
    ) (*AnalyzeResult, error)

    AnalyzeStatic(
        context.Context,
        string,
        ...RequestOption,
    ) (*AnalyzeResult, error)

    InvalidateTableInfoCache(schemaName, tableName string)
    InvalidateTableCacheAll(schemaName, tableName string)
    Close()
}
```

公共 `RequestOption` 只放两个引擎都支持的请求行为：

- response language；
- optimization trace；
- 是否返回诊断详情。

charset、collation、search path、HypoPG、sampling、连接池和缓存配置属于各自构造器 Option。

### 6.2 构造器与首版接入范围

```go
postgresAgent, err := postgresql.NewAnalysisAgent(ctx, postgresDSN, postgresOptions...)

var agent analysis.Agent = postgresAgent
result, err := agent.Analyze(ctx, sql)
```

首版公共入口名称为 `postgresql.NewAnalysisAgent`，返回实现 `analysis.Agent` 的 PostgreSQL
`AnalysisAgent`。`pkg/analysis` 只定义公共接口、DTO、诊断和错误，不直接导入具体引擎，避免
形成 Go import cycle。

首版不提供万能 `analysis.NewAnalysisAgent(dialect, dsn, options...)`，也不修改现有
`mysql.NewAgent`。未来 MySQL 迁移时新增 `mysql.NewAnalysisAgent`，通过 Adapter 实现同一
公共接口；旧 `mysql.Agent` 继续保留。

### 6.3 公共结果

```go
type AnalyzeResult struct {
    SQL             string
    Engine          Engine
    EngineVersion   string
    Profile         VersionProfile
    Capabilities    []CapabilityStatus
    Status          AnalysisStatus
    Issues          []*Issue
    NativeExplain   *NativeExplainSummary
    WhatIf          *WhatIfEvaluation
    TablesAnalyzed  []string
    Warnings        []Diagnostic
    Unsupported     []Diagnostic
}
```

公共结果是稳定摘要，不是两个数据库内部对象的联合体。引擎内部 NativePlan、AST、metadata 或 cost plan 不进入公共 DTO。

### 6.4 Native Explain API 摘要

`NativeExplainSummary` 只表达 API 需要的公共事实：

```go
type NativeExplainSummary struct {
    Engine        Engine
    EngineVersion string
    TotalCost     float64
    RootNodeType  string
    EstimatedRows int64
    Relations     []NativeRelationAccess
    Limitations   []Diagnostic
}

type NativeRelationAccess struct {
    Schema       string
    Relation     string
    Alias        string
    NativeMethod string
    IndexUsed    string
    EstimatedRows int64
}
```

规则和成本模型不得消费该 API 摘要；它仅供调用方展示。

完整原生计划保留在引擎包：

```go
mysql.NativeExplain
postgresql.NativeExplain
```

如调用方确实需要完整计划，可使用具体 Agent 的引擎专属扩展方法；这类方法不属于公共 `analysis.Agent`。

### 6.5 What-if API

两个引擎分别计算 what-if，但映射到相同的外部语义：

- Status；
- Scope；
- Provider/Cost source；
- Model identity；
- Baseline/Candidate 摘要；
- CostRatio、CostReductionPercent；
- Confidence；
- 结构化 Warnings、Unsupported；
- SelectedSuggestions。

`Model identity` 必须包含 Engine、Provider、Profile/ServerVersion、Revision/ExtensionVersion、
database OID、effective role OID、有效 search_path OID 摘要、RLS 上下文摘要、catalog/statistics
快照摘要、影响成本的 planner settings 摘要和 Unit，防止跨引擎、跨 Provider、跨角色、跨
统计快照或跨模型比较。

`EXPLAIN SETTINGS` 只用于原生计划诊断，不能单独构成完整 settings identity。PostgreSQL
collector 必须显式读取已列入模型的 planner GUC 当前值，并以稳定顺序生成摘要。

### 6.6 MySQL 首版边界与未来迁移

- 首版不修改现有 `mysql.Agent` 的实现、方法签名、RequestOption、DTO、JSON 或 pipeline。
- 首版不要求 `mysql.Agent` 通过 `analysis.Agent` compile assertion。
- 公共 API 和 PostgreSQL 开发不得为了接入统一接口重构 MySQL 内部逻辑。
- 未来迁移 MySQL 时新增 `mysql.NewAnalysisAgent` 和独立 Adapter；Adapter 包装旧 Agent，
  映射公共 DTO，但旧 `mysql.NewAgent` 和旧 OpenAPI/JSON 契约继续保留。
- 公共 API contract 与旧 MySQL contract 分开版本化，不能把新的必填字段直接加入旧结果。

## 7. API Adapter

首版 PostgreSQL `AnalysisAgent` 自己完成内部结果到公共 DTO 的边界映射：

```go
package postgresql

type AnalysisAgent struct {
    engine *analysisEngine
}

var _ analysis.Agent = (*AnalysisAgent)(nil)
```

未来迁移 MySQL 时再增加 `mysqlAPIAdapter`，当前阶段不修改或包装 MySQL。

Adapter 只负责：

- 把引擎版本/Profile/Capability 转换为公共 DTO；
- 把内部 Issue/Suggestion 转换为公共 DTO；
- 把内部 NativePlan 投影为 NativeExplainSummary；
- 把内部 WhatIf 转换为公共 WhatIfEvaluation；
- 统一排序、JSON 字段和错误码。

Adapter 不负责：

- SQL 解析；
- 名称绑定；
- 规则判断；
- 计划节点映射；
- 统计或成本计算；
- 索引候选生成。

## 8. PostgreSQL 引擎包结构

```text
pkg/postgresql/
├── agent.go
├── options.go
├── profile/
│   ├── profile.go
│   ├── pg16.go
│   └── pg17.go
├── parser/
│   ├── parser.go
│   ├── ast.go
│   ├── converter.go
│   └── binder.go
├── db/
│   ├── context.go
│   ├── metadata.go
│   ├── statistics.go
│   ├── sampler.go
│   └── cache.go
├── explain/
│   ├── json.go
│   ├── plan.go
│   └── decoder.go
├── optimizer/
│   ├── context.go
│   ├── registry.go
│   ├── rules_*.go
│   ├── result.go
│   └── messages.go
├── cost/
│   ├── provider.go
│   ├── native_hypopg/
│   │   ├── provider.go
│   │   ├── session.go
│   │   └── identity.go
│   └── internal/
│       ├── model.go
│       ├── profile_pg16.go
│       ├── profile_pg17.go
│       ├── selectivity.go
│       ├── access_path.go
│       ├── join.go
│       ├── operators.go
│       ├── physical_design.go
│       └── what_if.go
└── locale/
```

PostgreSQL 包不得导入 `pkg/mysql/parser`、`db`、`explain`、`optimizer` 或 `cost`。

MySQL 包也不得为了 PostgreSQL 支持而导入 PostgreSQL 实现。

## 9. PostgreSQL Version Profile 与 Capability

### 9.1 Profile

PostgreSQL Profile 是 PostgreSQL 引擎内部实现，公共 API 只接收它的只读摘要。

```go
type Profile struct {
    ID                string
    Major             int
    Reference         bool
    CostModelRevision string
    Capabilities      CapabilitySet
}
```

版本解析：

| server_version_num | Profile | 行为 |
|---|---|---|
| `160000 <= v < 170000` | `postgresql/16/v1` | 正式支持 |
| `170000 <= v < 180000` | `postgresql/17/v1` | 正式支持、参考模型 |
| 其他 | 无 | connected 分析返回不支持版本错误 |

成本模型只按主版本 Profile 适配。小版本保留在诊断和 fixture 中，但不复制 cost package。

### 9.2 Capability 来源

```text
Version Profile
  ∩ Build Capability（CGO/parser）
  ∩ Runtime Probe（权限、extension、settings）
  ∩ Agent Configuration
= Effective PostgreSQL Capability
```

Capability 至少覆盖：

- parser statement/feature；
- JSON EXPLAIN；
- 参数化 SQL：首版固定为 `UNAVAILABLE`；
- metadata/statistics/extended statistics；
- scan/join/sort/aggregate/parallel/CTE 算子；
- B-tree、INCLUDE、partial、expression 和其他 access method；
- index suggestion 和 SQL rewrite；
- Samples；
- HypoPG。

PostgreSQL 规则和成本代码只使用 PostgreSQL Capability，不依赖公共 API Capability 做内部决策。

## 10. PostgreSQL Parser 与语义模型

### 10.1 Parser

- 使用 `github.com/pganalyze/pg_query_go/v6`，首版固定并验证 `v6.1.0`。
- parser 使用 PostgreSQL 17 grammar。
- 只接受一条 statement；多语句输入直接返回 parse error。
- 首版不支持包含 PostgreSQL `ParamRef`（如 `$1`）的参数化 SQL；检测到后返回稳定的
  `ErrUnsupportedParameterizedSQL`，不尝试生成 generic/custom plan，也不以未知常量继续推断。
- 保留 byte offset 和原始 SQL 片段。
- 16/17 语法能力由 PostgreSQL Profile 校验，不能只以 PG17 parser 成功为准。

### 10.2 PostgreSQL 自有 AST/Semantic Model

PostgreSQL 模型完整表达：

- quoted/unquoted identifier；
- search_path 和 schema；
- query block、correlation、LATERAL；
- INNER/LEFT/RIGHT/FULL/CROSS JOIN；
- DISTINCT、DISTINCT ON；
- GROUP BY、HAVING、window；
- ORDER BY、NULLS FIRST/LAST、LIMIT/OFFSET；
- CTE、MATERIALIZED/NOT MATERIALIZED、recursive CTE；
- UNION/INTERSECT/EXCEPT；
- INSERT/ON CONFLICT/RETURNING；
- UPDATE FROM/RETURNING；
- DELETE USING/RETURNING；
- MERGE；
- row locking；
- PostgreSQL function、operator、cast、collation。

不建立公共 IR，也不将 PostgreSQL 节点转换为 MySQL AST。

### 10.3 不支持节点

- 根 statement 不支持：返回 PostgreSQL 内部错误，并由 Adapter 映射为公共 `ErrUnsupportedSQLShape`。
- 局部 feature 不支持：记录在 PostgreSQL context，关闭依赖规则和 cost path。
- 禁止生成空表达式或默认节点继续推断。
- Unsupported 必须进入 API 结果，不能只写日志。

## 11. PostgreSQL 名称绑定

Binder 仅属于 PostgreSQL parser/optimizer：

- 未引用 identifier 折叠为小写；
- 引用 identifier 保留大小写；
- 按 search_path 和显式 schema 解析 relation；
- 使用 database/schema/relation/attribute OID 标识对象；
- 处理 table alias 遮蔽；
- 处理 SELECT alias 在 ORDER BY/GROUP BY 中的可见性；
- 处理 correlated subquery、LATERAL、CTE；
- 处理 UPDATE FROM、DELETE USING、ON CONFLICT 和 RETURNING；
- function/operator resolution 不通过函数名字符串猜测。

静态分析只能报告 SQL 文本能够证明的事实。依赖 OID、类型、NULL 性、唯一性、operator class 或实际 search_path 的规则只能在 connected 分析运行。

## 12. PostgreSQL 连接、元数据与统计

### 12.1 连接

- 使用 `github.com/jackc/pgx/v5/stdlib` 和 `database/sql`。
- 构造 Agent 时读取 `server_version_num`、原始版本、数据库和 search_path。
- 所有数据库请求使用调用方 `context.Context`。
- Agent 持有 PostgreSQL 自有连接池和缓存。
- 普通 connected Analyze 使用连接池，不强制 metadata、binder 和 EXPLAIN 固定在同一个物理
  session；Agent 必须通过连接初始化和 reset hook 保证所有池连接具有相同的 role、有效
  search_path 和受支持 planner settings，且库路径不得在请求中任意修改这些 session 状态。
- 普通 connected Analyze 不支持依赖调用方既有 session 的临时表、prepared statement、
  `SET ROLE` 或其他 session-local 对象；检测到依赖时显式降级或返回 unsupported。
- 每次 connected Analyze 生成 planning-context identity。metadata、binding、EXPLAIN 和缓存
  使用的 identity 必须一致；检测到不一致时停止相关动态分析或重新执行，禁止拼接不同上下文的结果。
- HypoPG 是例外：虚拟索引属于单个 PostgreSQL backend，因此其完整 what-if 生命周期必须使用
  同一个独占 `database/sql.Conn`。

### 12.2 元数据

读取：

- `pg_database`、`pg_namespace`、`pg_class`；
- `pg_attribute`、`pg_type`、`pg_collation`；
- `pg_constraint`；
- `pg_index`、`pg_am`、`pg_opclass`；
- `pg_inherits`、`pg_partitioned_table`；
- `pg_stats`、`pg_stats_ext`、`pg_stats_ext_exprs`；
- planner settings。

PostgreSQL metadata model 至少保存：

- database/schema/relation OID；
- relation kind、pages、tuples、all-visible pages；
- column type、typmod、nullable、collation；
- index access method；
- key 与 INCLUDE 列；
- direction、NULL ordering；
- operator class、collation；
- unique/primary/exclusion；
- valid/ready/live/clustered；
- expression、partial predicate；
- `NULLS NOT DISTINCT`。

### 12.3 统计

- 正确处理正/负 `n_distinct`；
- MCV 和 frequencies；
- 非 MCV histogram；
- null fraction；
- correlation；
- extended ndistinct、dependencies 和 MCV；
- `relallvisible / relpages`；
- 统计缺失和陈旧原因。

默认使用 pg_catalog/pg_stats，不读取用户数据。

普通分析不实现应用层 Samples，也不提供无效配置开关；`CapabilitySamples` 始终报告 unavailable。
分析路径不得执行 `TABLESAMPLE` 或其他用户表采样查询。统计健康处理如下：

- 表未分析或目标列统计缺失：默认保守降级并返回 `STATISTICS_MISSING`，不自动执行 `ANALYZE`；
- 列级或全局 statistics target 为 0：返回 `STATISTICS_TARGET_DISABLED` 和 DBA 建议；
- `n_mod_since_analyze` 达到表级/全局 auto-analyze 阈值：返回 `STATISTICS_STALE`；
- 分区或继承子表变化可能晚于父表统计：返回 `PARTITION_STATISTICS_STALE`，建议 DBA 对父表执行 `ANALYZE`；
- 当前 role 无表级 `SELECT`、因而无法可靠读取 `pg_stats`：返回 `INSUFFICIENT_PRIVILEGES` error，
  不误报为未分析；
- 同一关系存在多个值谓词但没有适用的 `pg_stats_ext` 对象：仅说明跨列相关性未知并返回
  `EXTENDED_STATISTICS_MISSING`；不自动执行 `CREATE STATISTICS`，也不建议单次使用后删除持久统计对象；
- MCV 或 histogram 单独缺失不等于故障；等值选择率按 NDV/null fraction 降级，范围选择率按
  保守默认值或原生 EXPLAIN 估算降级。

## 13. PostgreSQL 缓存

PostgreSQL 维护自己的缓存类型和 Key：

```text
postgresql.MetadataCache
postgresql.StatisticsCache
postgresql.NativePlanCache
postgresql.CostPlanCache
```

不与 MySQL 共享 cache interface、key builder 或 value。

Key 按用途包含：

- PostgreSQL Profile；
- database/schema/relation OID；
- effective role OID；
- 有效 search_path OID 摘要；
- RLS 上下文摘要；
- metadata level；
- catalog/statistics snapshot fingerprint；
- planner settings fingerprint；
- parser/model revision；
- query fingerprint；
- physical design fingerprint。

缓存约束：

- 不存在跨引擎命中；
- value 构造后不可变；
- what-if 使用副本；
- DDL/ANALYZE 后失效相关 relation；
- planning-context identity 不同不得命中；
- 不持久化 raw samples、DSN 或敏感参数；
- 输出和 eviction 行为不影响分析结果确定性。

即使底层使用已有 collections/LRU 工具，也不抽象成数据库共享缓存层。

## 14. PostgreSQL Native EXPLAIN

### 14.1 安全执行

库路径只执行：

```sql
EXPLAIN (FORMAT JSON, VERBOSE TRUE, SETTINGS TRUE, COSTS TRUE) <statement>
```

- 禁止 `ANALYZE`；
- parser 必须先证明只有一条 statement；
- SELECT/INSERT/UPDATE/DELETE/MERGE 只规划不执行；
- utility statement 只做静态分析；
- 包含 `$n`/`ParamRef` 的参数化 SQL 首版直接返回 `ErrUnsupportedParameterizedSQL`。

### 14.2 PostgreSQL NativePlan

```go
package postgresql/explain

type NativePlan struct {
    Version  string
    Settings []PlannerSetting
    Root     *PlanNode
    RawJSON  []byte
}

type PlanNode struct {
    Path        string
    NodeType    string
    JoinType    string
    RelationOID uint32
    Schema      string
    Relation    string
    Alias       string
    IndexName   string
    StartupCost float64
    TotalCost   float64
    PlanRows    int64
    PlanWidth   int64
    Conditions  []Condition
    SortKeys    []SortKey
    Children    []*PlanNode
    NativeAttrs map[string]json.RawMessage
}
```

该类型不实现公共 Plan 接口，也不与 MySQL NativePlan 相互转换。API Adapter 只提取公开摘要。

未知节点：

- 保留原生类型、成本、行数和子树；
- 关闭受影响的 PostgreSQL rule/cost capability；
- 不映射为其他已知节点；
- 原生 Explain 仍可返回。

## 15. PostgreSQL 规则系统

PostgreSQL 自己定义：

```go
type Rule interface {
    Name() string
    SubRules() []string
    Requirements() Requirement
    Capabilities() []CapabilityID
    Analyze(*AnalyzeContext) *RuleResult
}
```

不复用 MySQL Registry、RuleContext 或规则实现。

可以保持相同的外部 Issue type，但两个引擎分别实现并分别测试。例如 `SELECT_STAR` 在 API 中可相同，但触发逻辑不是共享代码。

PostgreSQL 首批规则需覆盖：

- Seq/Index/Index Only/Bitmap Scan；
- Nested Loop/Hash/Merge Join；
- Sort/Incremental Sort；
- Aggregate/WindowAgg；
- Materialize/Memoize；
- CTE、Append、partition pruning；
- parallel plan；
- DISTINCT ON 与 ORDER BY；
- UPDATE FROM/DELETE USING 多匹配风险；
- ON CONFLICT target；
- cast/collation/operator class 对索引的影响；
- partial/expression/INCLUDE index；
- row locking 和 DML 范围。

`docs/mysql_sql_rules.md` 与 `docs/postgresql_sql_rules.md` 分别记录两个引擎的规则状态和限制，
不以“共享实现”作为验收目标。

## 16. PostgreSQL 索引建议

PostgreSQL 独立实现 IndexModel、CandidateDesign 和 Renderer。

首版可建议：

- B-tree 单列/多列索引；
- INCLUDE 覆盖列；
- ORDER BY 方向和 NULL ordering；
- 能证明表达式 immutable、等价且 operator class 适配的 expression index；
- 由 workload/fingerprint 证明谓词稳定的 partial index。

首版只识别、不默认建议：

- GIN、GiST、SP-GiST、BRIN、Hash；
- custom access method/operator class；
- 不能证明 predicate implication 的 partial index；
- 不能证明 volatility 的 expression index；
- FDW 相关索引。

约束：

- 单次 SQL 字面值不得决定持久化 partial index；
- 多个等值 key 使用 catalog 中已知的正 `n_distinct` 降序排列；相同或不可比较（含 PostgreSQL
  负分数形式）时按规范化列名稳定排列，因此谓词发现顺序和绑定值不会改变持久化设计；
- JOIN/LATERAL/相关子查询的 relation-to-relation lookup equality 在各自 query block 内先于普通
  literal filter；AST 保存 query block 与 parent identity，binder 从当前块向父块解析相关引用，
  同名 alias shadowing 不得造成跨表列泄漏；
- key 与 INCLUDE 合计超过 PostgreSQL `INDEX_MAX_KEYS` 的 32 列上限时只输出诊断，不渲染 action；
- existing-index suppression 还必须证明 valid/ready/live、B-tree direction、NULL ordering、默认
  operator class 与列 collation 兼容；证据缺失时保留候选而不是误判等价；
- identifier 使用 PostgreSQL quoting；
- action 由结构化设计渲染，不做 SQL 字符串替换；
- 默认输出可执行 `CREATE INDEX`；
- `CONCURRENTLY` 作为运维说明，不默认写入 action；
- 库绝不执行建议 SQL。

## 17. PostgreSQL 成本与 What-if

### 17.1 Cost Provider 与选择顺序

PostgreSQL 引擎内部定义自己的 Cost Provider，不与 MySQL 共享接口或实现：

```text
PostgreSQL candidate design
  -> 请求开始前选择一个 Provider
       -> HypoPG 显式启用且探测可用：NativeHypoPGProvider
       -> 否则：InternalPostgreSQLProvider
  -> 该次 evaluation 的 baseline 和全部可比较 candidate 只由所选 Provider 评估
```

- 候选索引由 PostgreSQL optimizer 生成，HypoPG 只负责评估，不负责决定持久化设计。
- HypoPG Provider 使用连接目标数据库的原生 Planner 生成 baseline/candidate，因此自动包含当前 PG16 或 PG17 Planner 的大部分版本行为。
- Internal Provider 负责未安装/未启用 HypoPG 时的 connected 分析，以及索引存储、写放大和维护成本。
- 一次 `WhatIfEvaluation` 只能有一个 Provider 和一个完整 model identity。HypoPG 不支持的候选
  在本次 native evaluation 中标记 skipped，不得转交 Internal Provider 后参与同一次排序。
- `HypoPGPreferred` 在评估开始前探测失败，或评估过程中发生使整次 native 结果不可用的错误时，
  必须丢弃该次所有 native 中间结果，从 Internal Provider 的 baseline 开始完整重算；不能保留
  部分 native candidate 再与 internal candidate 比较。
- Internal Provider 产生的存储、写放大和维护代价在 HypoPG evaluation 中只能作为独立辅助指标
  展示，不能与 PostgreSQL native cost 相加、相减或参与候选排名。
- 当前 SQL 字面值可以估算本次收益，但不得单独决定持久化索引设计；首版不处理参数化 SQL。

### 17.2 HypoPG 原生成本身份

```text
Name: POSTGRESQL_NATIVE_HYPOPG
ServerVersionNum: 实际连接版本
ServerMajor: 16 或 17
HypoPGVersion: 实际扩展版本
DatabaseOID: 当前数据库 OID
EffectiveRoleOID: 当前 effective role OID
SearchPathDigest: current_schemas(true) 的 OID 摘要
RLSContextDigest: role、row_security 和相关 relation RLS 状态摘要
PlannerSettingsDigest: 显式读取的相关 planner GUC 摘要
CatalogStatsDigest: baseline/candidate 共享的 catalog/statistics 快照摘要
Unit: POSTGRESQL_NATIVE_COST
```

baseline 和 candidate 只有在同一个独占物理连接、同一角色、search_path、planner settings 和统计信息上下文中才可比较。该结果表示 PostgreSQL Planner 在当前条件下的估算和计划选择，不表示实际执行时间。

### 17.3 内部模型身份

```text
Name: SQL_GUNYU_POSTGRESQL_INTERNAL
Profile: postgresql/16/v1 或 postgresql/17/v1
Revision: pg-cost-v4
DatabaseOID: 当前数据库 OID
EffectiveRoleOID: 当前 effective role OID
SearchPathDigest: 有效 search_path OID 摘要
RLSContextDigest: RLS 上下文摘要
PlannerSettingsDigest: 内部模型实际消费的 GUC 摘要
CatalogStatsDigest: metadata/statistics 输入摘要
Unit: INTERNAL_COST_UNIT
```

PostgreSQL baseline/candidate 只在完整 identity 相同时比较。不能与：

- PostgreSQL native cost；
- MySQL internal cost；
- 实际执行时间；

做绝对数值比较。

### 17.4 PostgreSQL 17 源码参考基线

内部模型以本地 PostgreSQL 17 源码作为行为和公式参考：

```text
Repository: /Users/ken/git/postgres
Tag: REL_17_10
Commit: 25c49f3a4a742ba283f5cc43cc7f1d361552e917
```

重点参考：

| 领域 | PG17 源码 |
|---|---|
| scan、join、sort、aggregate、parallel 成本 | `src/backend/optimizer/path/costsize.c` |
| 多条件选择率组合 | `src/backend/optimizer/path/clausesel.c` |
| 等值、范围等操作符选择率 | `src/backend/utils/adt/selfuncs.c` |
| catalog、restriction/join selectivity hook | `src/backend/optimizer/util/plancat.c` |
| 索引路径生成与匹配 | `src/backend/optimizer/path/indxpath.c` |
| extended statistics | `src/backend/statistics/` |

使用约束：

- 源码是设计参考和测试对照，不是 sql-gunyu 的运行时或编译依赖。
- 不链接 PostgreSQL optimizer，不在 Go 模型中复刻 `PlannerInfo`、`RelOptInfo`、`Path` 等完整内部对象图。
- 不逐行翻译 `costsize.c`，也不承诺与原生 Planner 得到相同候选集、计划或 cost 数值。
- 每项内部公式记录参考函数、采用的输入、项目简化、未建模依赖和 fallback。
- 不能获得 PostgreSQL 内部状态时必须保守降级，禁止为匹配单条 EXPLAIN 添加特例。
- PG17 参考源码升级必须显式修改固定 tag/commit、模型 revision 和差异测试，不能随本地仓库 HEAD 静默漂移。
- PG16 差异通过 PG16 原生 EXPLAIN、fixture 和相应版本资料确认后进入 `postgresql/16/v1`，不能直接假设与 PG17 相同。

`pg_query_go/v6.1.0` 的 parser grammar 基线与这里的 `REL_17_10` 成本参考快照是两个独立版本证据；二者都归入 PostgreSQL 17 主版本 Profile，但必须分别记录，不能混称为同一个源码版本。

### 17.5 主版本适配

```text
pkg/postgresql/cost/internal
  ├── shared PostgreSQL formulas/operators
  ├── profile_pg16
  └── profile_pg17
```

这里的“shared”仅指 PostgreSQL 16/17 在 PostgreSQL 引擎内部共享，不与 MySQL 成本模块共享。

未来支持 18/19 时新增 PostgreSQL Profile 和必要差异，不复制小版本成本模块。

### 17.6 内部模型输入

- seq/random page cost；
- CPU tuple/index/operator cost；
- effective cache size、work_mem；
- parallel setup/tuple cost；
- enable_* settings；
- relation/index pages、tuples、visibility；
- column/extended statistics；
- PostgreSQL semantic model；
- PostgreSQL physical design。

### 17.7 内部模型首批路径

- Seq Scan；
- B-tree Index Scan；
- Index Only Scan；
- Bitmap Index/Heap Scan；
- Nested Loop、Hash Join、Merge Join；
- Sort、Incremental Sort；
- Aggregate、HashAggregate、GroupAggregate；
- Limit；
- Append/MergeAppend、partition pruning；
- Materialize、Memoize；
- CTE inline/materialize、recursive CTE；
- set operation、WindowAgg；
- Gather/Gather Merge；
- SELECT 和 DML 读路径及近似写维护成本。

未知 custom scan、FDW path、扩展 access method 或算子不得回退成 Seq Scan；对应 what-if 返回 unsupported。

### 17.8 选择率与置信度

```text
适用的 extended statistics
  > MCV
  > histogram
  > NDV/null fraction
  > conservative fallback
```

- 当前值只用于本次 benefit estimate；
- 持久化设计不由当前值决定；
- 缺统计必须记录来源和降低 confidence；
- 防止 zero、unknown、overflow、NaN、Inf 和负数；
- baseline 与 candidate 必须保持逻辑输出语义。

### 17.9 Internal Provider 的 Native alignment

PostgreSQL 成本模块只与 PostgreSQL NativePlan 做结构对齐：

- relation access/index；
- join method/order；
- blocking operator；
- parallel/partition；
- 行数数量级。

alignment 只影响 confidence，不校准或转换成本空间。

## 18. HypoPG 原生 What-if Provider

启用条件：

- 显式配置 `HypoPGPreferred` 或 `HypoPGRequired`；默认 `HypoPGDisabled`；
- 数据库已安装 HypoPG；
- 当前用户有函数权限；
- PostgreSQL Capability 允许。

库不执行 `CREATE EXTENSION`。`HypoPGPreferred` 探测失败时选择 Internal Provider；评估过程失败时
丢弃整次 native 中间结果并从 internal baseline 完整重算，同时记录结构化 warning。
`HypoPGRequired` 则返回明确的 capability/provider 错误，不切换 Provider。

```text
Acquire dedicated PostgreSQL connection
  -> hypopg_reset()
  -> baseline PostgreSQL EXPLAIN JSON
  -> hypopg_create_index(bind structured DDL as a function argument)
  -> candidate PostgreSQL EXPLAIN JSON
  -> collect native baseline/candidate plan and cost
  -> defer hypopg_reset()
  -> reset 成功后释放；reset 失败则销毁连接
```

约束：

- baseline、创建虚拟索引和 candidate EXPLAIN 必须使用同一个 `database/sql.Conn`，不得通过连接池分别执行。
- 只允许普通 `EXPLAIN (FORMAT JSON, COSTS TRUE, SETTINGS TRUE)`，禁止 `EXPLAIN ANALYZE`。
- 只调用从 `pg_extension` 验证出的 schema-qualified HypoPG 函数，避免受 `search_path` 中同名函数影响。
- `CREATE INDEX` 文本由 PostgreSQL 结构化 CandidateDesign 渲染并作为函数参数传入；不得执行该 DDL，也不得拼接用户提供的原始 DDL。
- 每个候选集合先 reset；既要评估单索引，也要在受控 search budget 内评估有意义的组合，避免组合爆炸。
- 当前 Provider 无法支持的候选记录为 skipped/unsupported；不得在同一次 evaluation 中调用
  Internal Provider 为该候选补算并参与 native candidate 排名。
- 虚拟索引只能证明 Planner 在当前统计和设置下是否倾向该设计；不能证明真实索引大小、构建时间、缓存效果、写放大、锁影响或实际执行时间。

HypoPG 结果进入 PostgreSQL what-if 主结果，并由 Adapter 映射稳定摘要；完整原生计划仍只由 PostgreSQL Agent 扩展 API 返回。

## 19. 数据流

### 19.1 PostgreSQL AnalyzeStatic

```text
PostgreSQL Agent
  -> PostgreSQL parser/AST
  -> PostgreSQL semantic model
  -> PostgreSQL static rules
  -> PostgreSQL result
  -> API Adapter
  -> analysis.AnalyzeResult
```

### 19.2 PostgreSQL Analyze

```text
PostgreSQL parser/semantic model
  -> PostgreSQL Profile/Capability
  -> capture/verify planning-context identity
  -> resolve relation OID
  -> PostgreSQL metadata/statistics
  -> complete PostgreSQL binder
  -> PostgreSQL EXPLAIN/NativePlan
  -> PostgreSQL dynamic rules
  -> PostgreSQL candidate design
  -> select exactly one PostgreSQL Cost Provider
       -> NativeHypoPGProvider（显式启用且探测可用）
       -> InternalPostgreSQLProvider（未启用、不可用或整次重算）
  -> PostgreSQL result
  -> API Adapter
```

MySQL 继续运行现有独立 pipeline，不经过 PostgreSQL 任一模块。

## 20. 错误、降级与安全

公共诊断使用稳定 code，不以本地化字符串作为程序判断依据：

```go
type Diagnostic struct {
    Code    DiagnosticCode
    Stage   AnalysisStage
    Feature string
    Message string
}

type AnalysisError struct {
    Code       ErrorCode
    Engine     Engine
    Stage      AnalysisStage
    Capability CapabilityID
    Cause      error
}

func (e *AnalysisError) Unwrap() error
```

- `Code`、`Stage` 和 `Feature` 为稳定机器字段；`Message` 可以本地化。
- fatal 错误返回 `nil, error`，包括 parse error、不支持的根 statement/服务器版本、context
  cancel/deadline 和 HypoPGRequired 不可用。
- 可选能力失败但仍有可靠结果时返回非 nil result、nil error，并设置 `PARTIAL` 与结构化
  `Warnings`/`Unsupported`；禁止同时用非 nil result 和非 nil error 表达部分成功。
- Provider 降级、缺统计、未知局部节点和 planning-context 不一致都必须使用稳定诊断码。

| 场景 | PostgreSQL 引擎行为 | 公共 API |
|---|---|---|
| 语法错误/多语句 | 停止解析 | ParseError |
| 参数化 SQL（`$n`/ParamRef） | 首版停止 connected/static 分析 | UnsupportedParameterizedSQL |
| 根 statement 不支持 | 停止分析 | UnsupportedSQLShape |
| 非 PostgreSQL 16/17 | 拒绝 connected 分析 | UnsupportedServerVersion |
| context cancel/deadline | 终止数据库操作 | 保留 context cause |
| planning-context identity 不一致 | 不拼接 metadata/plan | PARTIAL 或 PlanningContextMismatch |
| EXPLAIN 失败 | 不伪造计划 | ExplainError |
| pg_stats 因缺少表级 SELECT 不可见 | 停止 connected 分析 | INSUFFICIENT_PRIVILEGES |
| 未知局部 AST/plan node | 关闭依赖能力 | unsupported |
| HypoPGPreferred 不存在/无权限/失败 | 丢弃 native 中间结果，以 Internal Provider 完整重算 | PARTIAL + warning |
| HypoPGRequired 不存在/无权限/失败 | 停止 what-if | PROVIDER_UNAVAILABLE |
| 成本缺统计 | 保守降级或停止 what-if | NOT_EVALUABLE_STATS |

安全要求：

- parser 先验证单 statement，再执行 EXPLAIN；
- parser 检测 ParamRef；首版不执行 generic/custom parameter plan；
- catalog 查询参数化；
- identifier 由 PostgreSQL renderer quoting；
- 不记录 DSN、密码、样本原值或未脱敏参数；
- 不执行用户 SQL 或建议 SQL；
- 不自动安装 HypoPG；只在显式启用后调用已验证扩展的 session-local 函数，并确保 reset 或销毁连接；
- cache value 不原地修改；
- 输出不依赖 map 顺序、随机顺序或当前时间。

## 21. 并发与性能

- PostgreSQL Agent、Profile、Capability 和 cache 按 PostgreSQL 自己的并发模型实现。
- 普通 Analyze 使用连接池；所有连接在创建和复用前恢复到 Agent 固定的 role、search_path 和
  planner settings，且请求内校验 planning-context identity。
- 普通 Analyze 不依赖临时表、prepared statement 或调用方预先设置的 session-local 状态。
- metadata 按 relation OID 批量读取，避免逐列/逐索引 N+1。
- 请求内复用 binding、metadata、statistics 和 NativePlan。
- Samples 使用固定 seed，只在显式配置时执行。
- what-if 有明确 search budget 和独立 cache key。
- HypoPG 每个评估使用独占物理连接；连接只有在 reset 成功后才能回池，否则必须销毁。
- HypoPG cleanup 使用不依赖已取消请求的短超时 context；reset 失败时通过驱动级 bad-connection
  机制或关闭底层连接确保该 session 不回池。
- 同一 session 本身不保证 catalog/statistics 不变；HypoPG baseline/candidate 必须使用同一
  事务快照，或在前后验证 catalog/statistics fingerprint，一旦变化即丢弃本次 native evaluation。
- 限制单请求虚拟索引数、候选集合数和 EXPLAIN 次数，避免组合搜索占满连接池或拖慢 Planner。
- PostgreSQL 性能独立基准；MySQL 不因本功能发生超过 5% 的时间或 allocation 回退。

## 22. 测试设计

### 22.1 公共 API Contract

- PostgreSQL `AnalysisAgent` 通过 `analysis.Agent` compile assertion；MySQL 首版不接入该接口；
- AnalyzeResult/ExplainResult JSON schema；
- Issue/Suggestion/WhatIf 字段和排序；
- Engine/Profile/Capability；
- 错误码；
- 现有 MySQL 测试和旧 JSON fixture 保持不变，作为“不修改 MySQL”的回归门禁。

首版 API contract test 只覆盖公共 DTO 和 PostgreSQL `AnalysisAgent`。未来 MySQL Adapter 接入后，
API contract test 才扩展为跨引擎测试；任何阶段都不比较两个引擎的内部 AST、计划或成本。

### 22.2 PostgreSQL 无数据库依赖单元测试

- Profile/Capability；
- parser/AST/semantic model；
- identifier/search_path/binder；
- PostgreSQL JSON EXPLAIN 16/17 fixture；
- pg_catalog/pg_stats collector；
- PostgreSQL cache；
- PostgreSQL static rules、dynamic rules 和 i18n；
- index candidate/recommendation/renderer；
- selectivity/access path/operators；
- global what-if golden；
- 固定 `REL_17_10`/commit 的 PG17 源码函数到内部公式映射；
- fuzz 和顺序确定性。

这里的“无数据库依赖”仅指测试使用 fixture/mock 且默认离线运行，不表示 Internal Provider 支持
无连接生产分析。Internal Provider 的首版语义是 connected without HypoPG。

### 22.3 PostgreSQL 真实数据库

- 官方 PostgreSQL 16/17 容器；
- 固定 image digest 生成 committed fixture；
- 浮动 major tag 定时检查新 patch；
- 本地 Docker PostgreSQL 可通过 `SQL_GUNYU_POSTGRES_TEST_DSN` 启用 opt-in 测试，账号、密码和
  完整 DSN 不得写入代码、fixture、日志或文档；
- HypoPG 独立任务，覆盖同连接可见性、连接间隔离、单索引/组合索引、reset、异常销毁和 Provider 降级；
- 成本估算真实索引校准任务：在 disposable schema 中创建测试表、导入受控数据、执行 `ANALYZE`、
  创建项目推荐的真实索引，并用 PostgreSQL 原生 `EXPLAIN` 对照项目候选成本估算；
- 专用 schema 和 DSN；
- destructive harness 默认只接受 loopback/Unix socket；远程 disposable 数据库还必须显式设置
  `SQL_GUNYU_POSTGRES_ALLOW_REMOTE_DDL=1`，并且 schema 必须使用 `sql_gunyu_*` 前缀；
- 初始化、索引 benchmark、清理显式 opt-in；
- 无 DSN 时显式 skip。

真实库测试可以在测试 harness 中执行 DDL、DML、`ANALYZE` 和清理，但库的普通分析路径仍然只允许
解析 SQL、读取 metadata/statistics 和执行 EXPLAIN，禁止执行用户 SQL、推荐 SQL、`EXPLAIN ANALYZE`
或 schema 变更。

### 22.4 最终功能测试门禁

- PostgreSQL 静态规则测试：覆盖正例、负例、边界条件、稳定语义字段、位置、默认英文消息、中文翻译
  和请求级语言覆盖；静态规则不得触发数据库连接、metadata 读取或 EXPLAIN。
- PostgreSQL 索引推荐测试：覆盖 B-tree、INCLUDE、列顺序、方向、NULL ordering、已有索引前缀、
  冗余索引、partial/expression index 降级、安全 renderer、SQL quoting 和可执行性。
- PostgreSQL 成本估算测试：对声明支持且可评估的 canonical cases，创建真实推荐索引后的项目候选
  成本估算与 PostgreSQL 原生 `EXPLAIN` estimated total cost 的相对差异不得超过 30%；无法满足
  该门禁的场景必须修复模型，或明确标记为 `NOT_EVALUABLE_*`/低置信度并记录原因。
- 30% 差异阈值是测试校准门禁，不改变公共 API 中 PostgreSQL internal cost 不等于实际执行时间、
  也不与 PostgreSQL native/HypoPG 成本空间混算的语义。
- 可以参考 MySQL 现有实现的测试结构、覆盖思路和稳定输出经验，但 PostgreSQL parser、metadata、
  explain、optimizer、index model、renderer、cost 和 cache 实现必须独立，不得形成代码依赖。

### 22.5 语义覆盖

- NULL、NOT IN、IS DISTINCT FROM；
- LEFT/RIGHT/FULL JOIN；
- LATERAL、correlated subquery；
- DISTINCT ON、GROUP/HAVING/window；
- ORDER BY、NULL ordering、LIMIT/OFFSET；
- CTE materialization/recursive CTE；
- UPDATE FROM、DELETE USING、ON CONFLICT、MERGE、RETURNING；
- row locking；
- partial/expression/INCLUDE index；
- partition pruning；
- collation、operator class、implicit cast；
- parallel、Memoize、Incremental Sort；
- unknown extension/custom plan。

### 22.6 验证命令

```bash
gofmt -w <changed-go-files>
go test ./pkg/postgresql/... -count=1
go test ./...
go vet ./...
go test -race ./pkg/mysql/... ./pkg/postgresql/... -count=1
git diff --check
```

真实数据库测试通过独立 Make targets 执行。

## 23. 实施顺序

1. 固化 MySQL API、JSON、golden 和性能基线。
2. 定义公共 `pkg/analysis` API 和 contract test。
3. 建立 `postgresql.NewAnalysisAgent`、独立 `pkg/postgresql` 目录和 Profile/Capability；不修改 MySQL。
4. 实现 PostgreSQL parser、semantic model 和静态规则；ParamRef 明确返回 unsupported。
5. 实现 PostgreSQL connection planning-context 约束、relation OID 解析、metadata、statistics、
   binder、cache 和 EXPLAIN。
6. 实现 PostgreSQL 动态规则和索引建议。
7. 固定 PG17 源码参考点并建立函数、输入和简化项映射。
8. 实现 PostgreSQL internal cost/what-if，语义限定为 connected without HypoPG。
9. 实现 HypoPG 原生 What-if Provider；Provider 整体降级时丢弃 native 中间结果，并从
   internal baseline 完整重算。
10. 完成 16/17 fixture、真实数据库矩阵、race、benchmark 和文档。

每阶段保持 MySQL 测试通过，但不修改、包装或抽象 MySQL 内部实现。MySQL Adapter 作为后续独立
项目评审和实施，不属于本计划。

## 24. 主要风险

### 24.1 重复代码

规则框架、缓存和 cost search 可能出现相似代码。该重复是有意接受的，优先保证数据库语义独立。只有未来证明实现和语义长期稳定相同，才单独评估抽取纯工具函数。

### 24.2 API 最小公分母

统一 DTO 不能无损表达所有原生计划细节。公共 API 只承诺稳定摘要；完整细节由具体 Agent 的扩展 API 提供。

### 24.3 MySQL 首版隔离与未来迁移

首版不让现有 `mysql.Agent` 实现公共接口，因此不存在为兼容新接口而修改 MySQL 方法签名或逻辑
的工作。未来迁移时必须通过新的 `mysql.NewAnalysisAgent`/Adapter 接入，并单独评审 DTO 映射、
生命周期所有权和旧 JSON/OpenAPI 兼容。

### 24.4 CGO

`pg_query_go` 增加本地工具链和交叉编译要求。CI 必须覆盖支持平台并记录构建依赖。

### 24.5 规则行为差异

相同 Issue type 在两个引擎中可能有不同证据要求。API 统一不代表触发逻辑必须一致；规则文档必须分别声明。

### 24.6 PostgreSQL 源码参考漂移

本地 `/Users/ken/git/postgres` 可能被切换 tag 或更新。设计和测试只认文档固定的 tag/commit；升级参考点必须审查 PG17 行为差异、更新模型 revision，并说明受影响的公式和 golden。

### 24.7 HypoPG 可用性与估算边界

目标环境可能没有安装扩展或没有执行函数的权限。Provider 必须可探测、可降级，不能让静态分析和普通 EXPLAIN 依赖 HypoPG；原生成本也只能作为当前统计和设置下的 Planner 证据，不能表述为实际性能收益。

## 25. Review Checklist

- [ ] 接受只共享 API、数据库分析实现完全隔离。
- [ ] 接受不存在公共 IR、公共 NativePlan、公共规则、公共 Planner。
- [ ] 接受 MySQL/PostgreSQL cache key/value 完全隔离。
- [ ] 接受独立构造器、统一 `analysis.Agent`。
- [ ] 接受首版只由 `postgresql.NewAnalysisAgent` 实现公共接口，MySQL 不做任何逻辑或 API 迁移。
- [ ] 接受公共结果只提供稳定摘要，完整原生结果由具体 Agent 扩展。
- [ ] 接受 PostgreSQL 16/17，其他主版本 connected fail-fast。
- [ ] 接受 PostgreSQL 内部 Version Profile/Capability。
- [ ] 接受 CGO 和 `pg_query_go/v6.1.0`。
- [ ] 接受默认 pg_stats、显式 Samples。
- [ ] 接受 B-tree 优先和其他 access method 降级策略。
- [ ] 接受 PG17 源码固定 `REL_17_10`/commit 作为参考，但不成为运行时依赖或精确复刻承诺。
- [ ] 接受 HypoPG 默认关闭、可选启用；启用且可用时作为首选原生 Cost Provider。
- [ ] 接受一次 WhatIfEvaluation 只使用一个 Provider，降级时从新 Provider 的 baseline 完整重算。
- [ ] 接受普通 Analyze 使用同质化连接池并校验 planning-context identity，HypoPG 独占同一 session。
- [ ] 接受首版不支持 ParamRef/参数化 SQL。
- [ ] 接受 Internal Provider 仅表示 connected without HypoPG，不承诺无连接生产分析。
- [ ] 接受 MySQL internal、PostgreSQL internal、PostgreSQL native/HypoPG 三个成本空间严格隔离。
