# PostgreSQL Support Redesign Plan

## 设计结论

本次 PostgreSQL 支持按以下原则重新设计：

1. PostgreSQL 不使用 MySQL parser。
2. PostgreSQL 不使用 MySQL explain 结构。
3. PostgreSQL 不使用 MySQL cost model。
4. 对外保持现有 API 风格：`pkg/mysql` 和 `pkg/postgres` 分别作为独立数据库适配器，内部只共享中立模块。

也就是说，PostgreSQL 是一个独立 dialect adapter，不是 `pkg/mysql` 的变体。

同时要为未来支持 MongoDB、Redis 等非 SQL 数据库保留空间：`core` 只放跨数据库通用能力，SQL 专属抽象放到 `domain/sql`，避免全局 core 被 SQL 语义污染。

## 当前问题

当前仓库的 MySQL 实现位于 `pkg/mysql`，内部有明显的 MySQL 语义绑定：

- `pkg/mysql/parser` 基于 TiDB parser，解析的是 MySQL/TiDB 语法。
- `pkg/mysql/explain` 面向 MySQL `EXPLAIN FORMAT=JSON`。
- `pkg/mysql/db` 依赖 MySQL `information_schema`、`SHOW`、InnoDB 统计表和系统变量。
- `pkg/mysql/cost` 以 MySQL/InnoDB 成本估算为核心。
- `pkg/mysql/optimizer` 中部分规则依赖 MySQL explain 字段、index hint、InnoDB 统计、MySQL 索引语法。

这些模块不能直接给 PostgreSQL 复用。可以共享的是更中立的能力，例如：

- 审计结果模型。
- Issue/Suggestion/Action 模型。
- 规则注册框架。
- 资源模型。
- 建议动作模型。
- SQL 领域内部的 facts 静态规则。
- SQL 领域内部的元数据抽象接口。
- SQL 领域内部的执行计划抽象接口。
- 本地化 catalog 加载框架。
- 通用测试工具。

## 目标架构

建议形成如下结构：

```text
pkg/
  mysql/
    agent.go
    options.go
    parser/
    db/
    explain/
    cost/
    optimizer/

  postgres/
    agent.go
    options.go
    parser/
    db/
    explain/
    cost/
    optimizer/

  internal/
    core/
      result/
      rule/
      resource/
      action/
      locale/
    domain/
      sql/
        facts/
        meta/
        plan/
        rules/
        sqlbuild/
```

### Public API 层

保留两个独立入口：

```go
mysqlAgent, err := mysql.NewAgent(ctx, mysqlDSN, mysql.WithDefaultLanguage("zh"))
pgAgent, err := postgres.NewAgent(ctx, pgDSN, postgres.WithDefaultLanguage("zh"))
```

MySQL 继续走：

```text
pkg/mysql
```

PostgreSQL 新增：

```text
pkg/postgres
```

外部用户不需要知道内部共享模块。

### Dialect Adapter 层

MySQL 独立实现：

```text
pkg/mysql/parser     -> TiDB parser -> MySQL AST -> domain/sql/facts
pkg/mysql/db         -> MySQL catalog/statistics
pkg/mysql/explain    -> MySQL EXPLAIN FORMAT=JSON
pkg/mysql/cost       -> MySQL/InnoDB cost
pkg/mysql/optimizer  -> MySQL optimizer facade + MySQL dynamic rules
```

PostgreSQL 独立实现：

```text
pkg/postgres/parser     -> PostgreSQL parser -> PostgreSQL AST -> domain/sql/facts
pkg/postgres/db         -> PostgreSQL catalog/statistics
pkg/postgres/explain    -> PostgreSQL EXPLAIN JSON
pkg/postgres/cost       -> PostgreSQL planner cost
pkg/postgres/optimizer  -> PostgreSQL optimizer facade + PostgreSQL dynamic rules
```

### Shared Core 层

共享 core 必须跨数据库类型，不允许包含 SQL-only 语义：

```text
pkg/internal/core/result
pkg/internal/core/rule
pkg/internal/core/resource
pkg/internal/core/action
pkg/internal/core/locale
```

共享层不能 import：

- `pkg/mysql/...`
- `pkg/postgres/...`
- `pkg/mongodb/...`
- `pkg/redis/...`
- `pkg/internal/domain/...`

Dialect 包和 domain 包可以 import core，但 core 不能反向依赖 dialect/domain。

### Domain 层

领域层放某一类数据库共享的语义。SQL 数据库共享的事实、元数据、计划和规则放在：

```text
pkg/internal/domain/sql/facts
pkg/internal/domain/sql/meta
pkg/internal/domain/sql/plan
pkg/internal/domain/sql/rules
pkg/internal/domain/sql/sqlbuild
```

未来如果支持 MongoDB、Redis，不要复用 SQL facts，而是新增自己的 domain：

```text
pkg/internal/domain/document/facts
pkg/internal/domain/document/rules
pkg/internal/domain/kv/facts
pkg/internal/domain/kv/rules
```

## 模块职责

### `pkg/internal/core/result`

职责：

- 定义跨数据库通用输出结构。
- 不包含 SQL、MongoDB、Redis 专属字段。

建议包含：

- `OptimizeResult`
- `Issue`
- `Suggestion`
- `SugAction`
- `Severity`
- `IssueCategory`
- `CostSnapshot` 的通用壳

注意：

- `SugAction` 应该支持不同动作类型，例如 SQL、Redis command、MongoDB command、配置修改、文档说明。
- 不要把 action 固定为 SQL 字符串。

### `pkg/internal/core/rule`

职责：

- 定义跨数据库通用规则接口和执行框架。
- 不定义 SQL facts。

示例：

```go
type Rule interface {
	Name() string
	Analyze(ctx Context) *RuleResult
}

type RuleResult struct {
	Rule   string
	Issues []*result.Issue
}
```

### `pkg/internal/core/resource`

职责：

- 定义跨数据库通用资源标识。
- 表、集合、keyspace、index 都可以挂在资源模型上。

示例：

```go
type ResourceKind string

const (
	ResourceDatabase   ResourceKind = "database"
	ResourceSchema     ResourceKind = "schema"
	ResourceTable      ResourceKind = "table"
	ResourceCollection ResourceKind = "collection"
	ResourceKeyspace   ResourceKind = "keyspace"
	ResourceIndex      ResourceKind = "index"
)

type ResourceRef struct {
	Engine string
	Kind   ResourceKind
	Names  []string
}
```

### `pkg/internal/core/action`

职责：

- 定义建议动作的通用类型。
- 让 SQL、MongoDB、Redis 都能表达自己的修复建议。

示例：

```go
type ActionKind string

const (
	ActionSQLCommand    ActionKind = "sql_command"
	ActionRedisCommand  ActionKind = "redis_command"
	ActionMongoCommand  ActionKind = "mongo_command"
	ActionConfigChange  ActionKind = "config_change"
	ActionRewrite       ActionKind = "rewrite"
	ActionDocumentation ActionKind = "documentation"
)
```

### `pkg/internal/domain/sql/facts`

职责：

- 定义 SQL 静态规则需要的中立 SQL 事实。
- 不定义完整 SQL AST。
- 不绑定 MySQL/TiDB parser 或 PostgreSQL parser。
- MySQL parser adapter 和 PostgreSQL parser adapter 各自从自己的 AST 中提取 facts。

为什么先共享 SQL facts，而不是先共享 SQL AST：

- 完整 AST 是 parser 深水区，MySQL/TiDB 与 PostgreSQL 语法差异很大。
- 过早抽象 `domain/sql/ast` 容易变成一套新的 SQL 标准 AST，成本高且容易不完整。
- 当前第一阶段静态规则真正需要的是“分析事实”，不是完整语法树。
- facts 层薄，能更快让 PostgreSQL 跑通基础规则，也不会逼 MySQL 大规模迁移。

示例：

```go
type StatementKind string

const (
	StmtSelect StatementKind = "select"
	StmtInsert StatementKind = "insert"
	StmtUpdate StatementKind = "update"
	StmtDelete StatementKind = "delete"
)

type StatementFacts struct {
	Kind        StatementKind
	Tables      []TableRef
	SelectStars []SelectStarRef
	HasWhere    bool
	WhereCols   []ColumnRef
	Joins       []JoinFact
	OrderBy     []ColumnRef
	GroupBy     []ColumnRef
	Limit       *LimitFact
	CTEs        []CTEFact
}

type TableRef struct {
	Schema string
	Name   string
	Alias  string
}

type ColumnRef struct {
	Schema string
	Table  string
	Name   string
}

type SelectStarRef struct {
	Table string
}

type LimitFact struct {
	Limit  int64
	Offset int64
}

type JoinFact struct {
	LeftTable  string
	RightTable string
	Columns    []JoinColumnPair
	HasOn      bool
}

type JoinColumnPair struct {
	Left  ColumnRef
	Right ColumnRef
}

type CTEFact struct {
	Name      string
	Recursive bool
}
```

注意：

- `domain/sql/facts` 只保存 SQL 规则需要的事实，不尝试保存所有语法细节。
- 方言特有语法由各 dialect parser 自己保留。
- PostgreSQL parser 不允许 import `pkg/mysql/parser`。
- MySQL parser 不需要为了 PostgreSQL 迁移到一套完整共享 AST。
- 如果后续 facts 无法支撑复杂 SQL 规则，再考虑新增 `pkg/internal/domain/sql/ast`。
- 如果未来支持 MongoDB/Redis，不复用这里的 SQL facts，应新增 `domain/document/facts` 或 `domain/kv/facts`。

### `pkg/mysql/parser`

职责：

- 继续使用 TiDB parser。
- 负责 MySQL SQL -> MySQL AST。
- 负责从 MySQL AST 提取 `domain/sql/facts`。
- 可以保留现有对外函数，避免 MySQL 内部大范围一次性破坏。

方向：

```go
func ParseOneStmt(sql string) (mysqlast.StmtNode, error)
func ExtractFacts(stmt mysqlast.StmtNode) (*sqlfacts.StatementFacts, error)
```

过渡期保留现有 custom AST，不要求迁移到共享 AST。

### `pkg/postgres/parser`

职责：

- 使用 PostgreSQL parser。
- 负责 PostgreSQL SQL -> PostgreSQL parser AST。
- 负责从 PostgreSQL AST 提取 `domain/sql/facts`。

建议 parser：

```text
github.com/pganalyze/pg_query_go/v6
```

第一版重点转换：

- `SELECT`
- `INSERT`
- `UPDATE`
- `DELETE`
- table reference
- column reference
- binary expression
- boolean expression
- function call
- value expression
- `WHERE`
- `JOIN`
- `GROUP BY`
- `ORDER BY`
- `LIMIT/OFFSET`
- CTE

第一版不要求构建完整共享 AST，只要求提取 facts：

- 语句类型
- 表与别名
- `SELECT *`
- 是否有 `WHERE`
- WHERE 中涉及的列
- JOIN 条件列
- `ORDER BY` 列
- `GROUP BY` 列
- `LIMIT/OFFSET`
- CTE 名称与 recursive 标记

暂缓：

- array operators
- json/jsonb operators
- `ON CONFLICT`
- `RETURNING`
- advanced window frame
- lateral join
- recursive CTE 深度语义

### `pkg/internal/domain/sql/meta`

职责：

- 定义通用 schema/table/column/index/statistics 模型。
- 不负责采集数据。

示例：

```go
type SchemaMeta struct {
	Name string
}

type TableMeta struct {
	Schema string
	Name   string
	Rows   int64
	Columns []*ColumnMeta
	Indexes []*IndexMeta
}

type ColumnMeta struct {
	Name       string
	DataType   string
	Nullable   bool
	PrimaryKey bool
	Unique     bool
}

type IndexMeta struct {
	Name      string
	Table     string
	Columns   []IndexColumn
	Unique    bool
	Primary   bool
	IndexType string
}
```

### `pkg/mysql/db`

职责：

- 从 MySQL 读取元数据并转换为 `domain/sql/meta`。
- 允许保留 MySQL 专属扩展，例如 InnoDB page、histogram、buffer pool。

MySQL 数据来源：

- `information_schema.columns`
- `information_schema.tables`
- `information_schema.statistics`
- `mysql.innodb_index_stats`
- `SHOW GLOBAL VARIABLES`
- `SELECT VERSION()`

### `pkg/postgres/db`

职责：

- 从 PostgreSQL 读取元数据并转换为 `domain/sql/meta`。
- 不读取 MySQL `information_schema.statistics`。
- 不使用 InnoDB 统计逻辑。

PostgreSQL 数据来源：

- `pg_namespace`
- `pg_class`
- `pg_attribute`
- `pg_type`
- `pg_index`
- `pg_stats`
- `pg_stat_user_tables`

第一版需要采集：

- schema
- table
- columns
- data type
- nullable
- primary key
- unique index
- normal B-tree index
- index column order
- estimated rows, from `pg_class.reltuples`
- column distinct estimate, from `pg_stats.n_distinct`

暂缓：

- expression index
- partial index predicate
- include columns
- operator class
- collation
- partition hierarchy

### `pkg/internal/domain/sql/plan`

职责：

- 定义通用执行计划抽象。
- 给跨方言动态规则提供统一输入。
- 不直接表示 MySQL 或 PostgreSQL 原始 explain JSON。

示例：

```go
type PlanNode struct {
	NodeType     string
	Relation    string
	Alias       string
	IndexName   string
	StartupCost float64
	TotalCost   float64
	PlanRows    int64
	Filter      string
	IndexCond   string
	JoinCond    string
	SortKeys    []string
	GroupKeys   []string
	Children    []*PlanNode
	Raw         any
}
```

### `pkg/mysql/explain`

职责：

- 继续使用 MySQL `EXPLAIN FORMAT=JSON`。
- 解析 MySQL 原始 explain。
- 转换为 MySQL 自己的 explain 结构。
- 必要时再归一化为 `domain/sql/plan.PlanNode`。

MySQL explain 仍然可以保留：

- `access_type`
- `possible_keys`
- `key`
- `rows_examined_per_scan`
- `filtered`
- `attached_condition`
- `using_temporary_table`
- `using_filesort`

### `pkg/postgres/explain`

职责：

- 使用 PostgreSQL 自己的 explain。
- 不使用 MySQL explain 结构。

执行 SQL：

```sql
EXPLAIN (FORMAT JSON, COSTS TRUE, ANALYZE FALSE) <sql>
```

禁止默认使用：

```sql
EXPLAIN ANALYZE
```

因为 `ANALYZE TRUE` 会实际执行语句，对 `INSERT/UPDATE/DELETE` 有风险。

第一版解析 PostgreSQL plan 字段：

- `Plan`
- `Node Type`
- `Relation Name`
- `Alias`
- `Index Name`
- `Startup Cost`
- `Total Cost`
- `Plan Rows`
- `Plan Width`
- `Filter`
- `Index Cond`
- `Hash Cond`
- `Merge Cond`
- `Join Filter`
- `Sort Key`
- `Group Key`
- `Plans`

第一版识别节点：

- `Seq Scan`
- `Index Scan`
- `Index Only Scan`
- `Bitmap Heap Scan`
- `Bitmap Index Scan`
- `Nested Loop`
- `Hash Join`
- `Merge Join`
- `Sort`
- `Aggregate`
- `Limit`
- `CTE Scan`
- `Subquery Scan`

### SQL cost interface

不建议建立一个“统一成本公式”。MySQL 和 PostgreSQL 的成本单位不同，强行统一会误导。

建议共享的是 SQL domain 内部的接口，以及 core result 中的成本快照模型：

```go
type CostSnapshot struct {
	StartupCost float64
	TotalCost   float64
	PlanRows    int64
	PlanWidth   int64
	Source      string
}

type CostEstimator interface {
	CurrentCost(plan *plan.PlanNode) *CostSnapshot
}
```

### `pkg/mysql/cost`

职责：

- 保留 MySQL/InnoDB 成本模型。
- 保留 MySQL what-if 索引估算。
- 不给 PostgreSQL 复用。

### `pkg/postgres/cost`

职责：

- 使用 PostgreSQL planner cost。
- 第一版直接从 `EXPLAIN (FORMAT JSON)` 读取：
  - `Startup Cost`
  - `Total Cost`
  - `Plan Rows`
  - `Plan Width`
- 第一版不做 what-if。
- 第一版不实现虚拟索引采样、候选索引 what-if 成本、HypoPG 计划对比。
- 虚拟索引 + 采样统计 + what-if 成本放到所有 PostgreSQL MVP phase 完成后的最后阶段。

最后阶段增强：

```sql
CREATE EXTENSION IF NOT EXISTS hypopg;
SELECT * FROM hypopg_create_index('CREATE INDEX ON users(city)');
EXPLAIN (FORMAT JSON) SELECT ...
SELECT hypopg_reset();
```

高级成本阶段需要对齐 MySQL 现有实现思路：

- MySQL 通过模拟 InnoDB page sampling、histogram、virtual index stats 来估算候选索引效果。
- PostgreSQL 不复用 MySQL sampling/cost 代码，而是在 `pkg/postgres` 内实现自己的采样与虚拟索引分析。
- PostgreSQL 候选索引计划选择优先使用 HypoPG + `EXPLAIN (FORMAT JSON)`。
- PostgreSQL 虚拟索引统计信息通过 PostgreSQL catalog、`pg_stats`、表采样数据和候选索引列组合估算补足。
- HypoPG 负责让 planner 看到虚拟索引；虚拟索引采样信息由 `pkg/postgres/cost` 自己构建，不假设 HypoPG 提供真实 index pages。
- HypoPG 只能作为高级 what-if 能力，不能作为 PostgreSQL 基础审计的默认依赖。

### `pkg/internal/domain/sql/rules`

职责：

- 提供规则接口、规则注册、规则执行流程。
- 放置真正跨方言的 facts-based 静态规则。

适合共享的规则：

- `SELECT *`
- SQL 长度过长
- `LIMIT` 无 `ORDER BY`
- `LIMIT/OFFSET` 大偏移
- `WHERE IN` 列表过大
- `UPDATE/DELETE` 无 `WHERE`
- JOIN 表数量过多
- JOIN 无条件
- 基础 CTE 风险

不适合共享的规则：

- MySQL `FORCE INDEX`
- MySQL `IGNORE INDEX`
- MySQL `Using filesort`
- MySQL `Using temporary`
- MySQL `Using join buffer`
- MySQL `type=ALL`
- PostgreSQL `Seq Scan`
- PostgreSQL `Bitmap Heap Scan`
- PostgreSQL `Hash Join` 风险
- PostgreSQL `Sort` 节点成本

### `pkg/mysql/optimizer`

职责：

- 作为 MySQL optimizer facade。
- 注册 MySQL 现有静态规则或 `domain/sql` facts 规则 + MySQL 专属动态规则。
- 使用 MySQL parser、MySQL db、MySQL explain、MySQL cost。
- 对外 API 保持兼容。

### `pkg/postgres/optimizer`

职责：

- 作为 PostgreSQL optimizer facade。
- 注册 `domain/sql` facts 静态规则 + PostgreSQL 专属动态规则。
- 使用 PostgreSQL parser、PostgreSQL db、PostgreSQL explain、PostgreSQL cost。

PostgreSQL 第一批动态规则：

1. 大表 `Seq Scan`
2. 大排序 `Sort`
3. JOIN 输入过大
4. JOIN 条件缺索引
5. `Bitmap Heap Scan` 回表过多
6. `Index Scan` 后仍有大量 `Filter`

## Agent 流程设计

### MySQL Agent

```text
mysql.NewAgent
  -> mysql.newDB
  -> mysql parser
  -> mysql metadata provider
  -> mysql EXPLAIN FORMAT=JSON
  -> mysql cost
  -> domain/sql facts rules + mysql dynamic rules
  -> mysql.OptimizeResult
```

### PostgreSQL Agent

```text
postgres.NewAgent
  -> postgres.newDB
  -> postgres parser
  -> postgres metadata provider
  -> postgres EXPLAIN JSON
  -> postgres cost
  -> domain/sql facts rules + postgres dynamic rules
  -> postgres.OptimizeResult
```

两条链路互不调用。

## API 设计

### MySQL 保持现状

```go
agent, err := mysql.NewAgent(ctx, dsn,
	mysql.WithDefaultLanguage("zh"),
)

astResult, err := agent.AnalyzeAST(ctx, sql)
explainResult, err := agent.ExplainSQL(ctx, sql)
auditResult, err := agent.Audit(ctx, sql)
```

### PostgreSQL 新增同构 API

```go
agent, err := postgres.NewAgent(ctx, dsn,
	postgres.WithDefaultLanguage("zh"),
	postgres.WithSchema("public"),
)

astResult, err := agent.AnalyzeAST(ctx, sql)
explainResult, err := agent.ExplainSQL(ctx, sql)
auditResult, err := agent.Audit(ctx, sql)
```

### Option 对齐

PostgreSQL 需要提供：

```go
postgres.WithSchema(schema string)
postgres.WithDefaultLanguage(lang string)
postgres.WithLanguage(lang string)
postgres.WithTranslationFiles(files ...string)
postgres.WithLocaleCatalog(catalog *sqli18n.Catalog)
postgres.WithOptimizeConfig(cfg *optimizer.OptimizeConfig)
postgres.WithRequestLanguage(lang string)
```

PostgreSQL 不提供：

```go
WithCharset
WithCollation
```

除非后续有明确 PG collation 审计需求。

## 分阶段实施

### Phase 0: 基线保护

目标：

- 确认当前 MySQL 行为。
- 建立后续重构安全网。

执行：

```bash
go test ./...
```

验收：

- 记录当前测试通过/失败状态。
- 后续每个阶段都不能引入新的 MySQL 回归。

### Phase 1: Dialect 和目录骨架

目标：

- 新增 PostgreSQL adapter 外壳。
- 不触碰 MySQL 主流程。

执行：

1. 在 `sqlgunyu.go` 启用：

```go
DialectPostgreSQL Dialect = "postgresql"
```

2. 注册 locale 目录：

```go
DialectPostgreSQL: "locales/postgresql",
```

3. 新增目录：

```text
pkg/postgres/
pkg/postgres/parser/
pkg/postgres/db/
pkg/postgres/explain/
pkg/postgres/cost/
pkg/postgres/optimizer/
locales/postgresql/
```

4. 新增 `pkg/postgres/agent.go`，先让方法返回明确的 `not implemented`。

验收：

- 项目可编译。
- MySQL 测试不变。
- 可以 import `git.imgo.tv/ft/sql-gunyu/pkg/postgres`。

### Phase 2: 抽 Core 通用模型

目标：

- 让 MySQL、PostgreSQL，以及未来 MongoDB/Redis 最终可以共享 Issue/Suggestion/Action/Resource/Rule 等通用结构。
- 不要求一次性迁移所有 MySQL optimizer 代码。

执行：

1. 新增：

```text
pkg/internal/core/result
pkg/internal/core/rule
pkg/internal/core/resource
pkg/internal/core/action
```

2. 将通用结构设计出来：

```go
type OptimizeResult struct {}
type Issue struct {}
type Suggestion struct {}
type SugAction struct {}
type CostSnapshot struct {}
type ResourceRef struct {}
type RuleResult struct {}
```

3. MySQL 可先不迁移，只保持后续迁移目标清晰。
4. PostgreSQL MVP 可先使用这套 core model，再在 `pkg/postgres/optimizer` 中做类型别名或包装。

验收：

- 不破坏现有 MySQL public type。
- PostgreSQL 有可用的结果模型。
- core model 不包含 SQL-only 字段。

### Phase 3: 抽 SQL Domain Facts 模型

目标：

- 建立 `domain/sql/facts`。
- PostgreSQL parser 从自己的 AST 中提取 `domain/sql/facts`。
- MySQL parser 后续也可从现有 custom AST 中提取 `domain/sql/facts`。
- 不把完整共享 AST 作为 PostgreSQL 支持的前置任务。

执行：

1. 新增：

```text
pkg/internal/domain/sql/facts
```

2. 定义方言中立的规则事实：

- statement kind
- tables and aliases
- select star
- has where
- where columns
- join facts
- order by columns
- group by columns
- limit/offset
- CTE facts

3. 不把 TiDB parser 类型暴露到 `domain/sql/facts`。
4. 不把 PostgreSQL parser 类型暴露到 `domain/sql/facts`。
5. 不要求 MySQL 立刻迁移到 facts；MySQL 可继续用现有 AST 规则，PostgreSQL MVP 先消费 facts。

验收：

- `domain/sql/facts` 不 import MySQL/TiDB/pg_query。
- 能支撑 MVP 静态规则。
- 没有新增完整共享 AST 的迁移负担。

### Phase 4: PostgreSQL Parser

目标：

- PostgreSQL 使用自己的 parser。
- 跑通 `postgres.Agent.AnalyzeAST`。

执行：

1. 引入 `github.com/pganalyze/pg_query_go/v6`。
2. 在 `pkg/postgres/parser` 实现：

```go
func ParseOneStmt(sql string) (*pg_query.ParseResult, error)
func ExtractFacts(sql string) (*sqlfacts.StatementFacts, error)
```

3. 实现 PostgreSQL parse tree -> `domain/sql/facts`。
4. 新增 parser 单测。

第一批测试 SQL：

```sql
SELECT * FROM users LIMIT 10;
SELECT id, name FROM users WHERE city = 'shanghai';
SELECT u.id, o.id FROM users u JOIN orders o ON u.id = o.user_id;
UPDATE users SET status = 'inactive';
DELETE FROM logs;
WITH recent AS (SELECT * FROM orders LIMIT 100) SELECT * FROM recent;
```

验收：

- PostgreSQL parser 不 import `pkg/mysql/parser`。
- `AnalyzeAST` 能发现基础静态问题。

### Phase 5: SQL Domain Facts 静态规则

目标：

- 将方言无关的静态规则建立在 `domain/sql/facts` 上。
- MySQL 和 PostgreSQL 都可复用。
- PostgreSQL MVP 先复用 facts 规则；MySQL 可后续逐步接入 facts，不必第一阶段强迁移。

执行：

1. 新增：

```text
pkg/internal/domain/sql/rules
```

2. 定义规则接口：

```go
type Rule interface {
	Name() string
	Requires() Requires
	Analyze(ctx *AnalyzeContext) *RuleResult
}
```

3. 第一版先实现 facts-based 规则：

- `select_star`
- `limit_no_order_by`
- `sql_length`
- `where_in_too_many`
- `limit_exceed`
- `limit_offset_exceed`
- `update_delete_no_where`
- `join_no_condition`

4. MySQL 现有规则可以暂时保留在 `pkg/mysql/optimizer`。
5. 等 MySQL 能稳定提取 facts 后，再逐步切换到 `domain/sql` facts rules。

验收：

- MySQL 仍能跑原来的静态规则。
- PostgreSQL 能跑 `domain/sql` facts 规则。
- `domain/sql` 静态规则中无 MySQL 专属术语。

### Phase 6: PostgreSQL DB Metadata

目标：

- PostgreSQL 自己读取元数据。
- 给字段展开、索引判断、动态规则提供基础数据。

执行：

1. 新增 `pkg/postgres/db`。
2. 使用 GORM PostgreSQL driver。
3. 实现：

```go
GetSchemaMeta
GetTableMeta
GetTableColumnMeta
GetIndexMeta
CollectTableInfoBase
CollectTableInfoWithStats
```

4. 查询 PostgreSQL catalog：

- `pg_namespace`
- `pg_class`
- `pg_attribute`
- `pg_type`
- `pg_index`
- `pg_stats`

验收：

- 能读取 schema/table/column/index。
- 能判断普通列是否有 B-tree 索引。
- 能读取估算行数和基础列选择性。

### Phase 7: PostgreSQL Explain

目标：

- PostgreSQL 使用自己的 explain。
- 不复用 MySQL `ExplainResult`。

执行：

1. 新增 `pkg/postgres/explain`。
2. 执行：

```sql
EXPLAIN (FORMAT JSON, COSTS TRUE, ANALYZE FALSE) <sql>
```

3. 解析 PostgreSQL explain JSON。
4. 转换为 PostgreSQL plan model。
5. 可选归一化到 `domain/sql/plan.PlanNode`。

验收：

- `ExplainSQL` 可返回 PostgreSQL explain 结果。
- 能识别 `Seq Scan`、`Index Scan`、`Sort`、JOIN 节点。
- 不出现 MySQL explain 字段。

### Phase 8: PostgreSQL Cost

目标：

- PostgreSQL 使用自己的成本模型。
- 第一版直接使用 PostgreSQL planner cost。

执行：

1. 新增 `pkg/postgres/cost`。
2. 从 explain plan 读取：

- `Startup Cost`
- `Total Cost`
- `Plan Rows`
- `Plan Width`

3. 输出 PostgreSQL cost snapshot。
4. 不调用 `pkg/mysql/cost`。

验收：

- `Audit` 结果包含 PostgreSQL 当前成本。
- MySQL cost 与 PostgreSQL cost 互不依赖。

### Phase 9: PostgreSQL Dynamic Rules

目标：

- 实现 PostgreSQL 专属动态规则。

第一批规则：

1. `pg.seq_scan_large_table`
   - 大表顺序扫描。
   - 基于 `Seq Scan`、`Plan Rows`、表估算行数判断。

2. `pg.sort_large_rows`
   - 大行数排序。
   - 基于 `Sort` 节点、`Sort Key`、`Plan Rows` 判断。

3. `pg.join_missing_index`
   - JOIN 条件列缺索引。
   - 基于 AST join condition + metadata 判断。

4. `pg.filter_after_index_scan`
   - 使用索引后仍有大量 filter。
   - 基于 `Index Scan` + `Filter` 判断。

5. `pg.bitmap_heap_scan_heavy`
   - Bitmap 回表成本较高。
   - 基于 `Bitmap Heap Scan`、`Plan Rows` 判断。

验收：

- 无索引 WHERE 能提示创建索引。
- JOIN 缺索引能提示创建索引。
- ORDER BY 大排序能提示组合索引。
- 输出文案使用 PostgreSQL 术语。

### Phase 10: PostgreSQL Suggestion SQL Builder

目标：

- 建议 SQL 按方言生成。

执行：

1. 新增：

```text
pkg/internal/domain/sql/sqlbuild
```

2. 定义接口：

```go
type IndexSQLBuilder interface {
	CreateIndex(schema, table, index string, columns []string, opts IndexOptions) string
	DropIndex(schema, index string) string
}
```

3. MySQL builder：

```sql
CREATE INDEX idx_users_city ON users (city)
DROP INDEX idx_users_city ON users
```

4. PostgreSQL builder：

```sql
CREATE INDEX idx_users_city ON users (city)
DROP INDEX idx_users_city
```

5. 后续支持：

```sql
CREATE INDEX CONCURRENTLY idx_users_city ON users (city)
```

验收：

- PostgreSQL 建议不出现 MySQL 反引号。
- PostgreSQL `DROP INDEX` 语法正确。
- MySQL 建议保持原行为。

### Phase 11: PostgreSQL Real DB Tests

目标：

- 建立 PostgreSQL 回归测试。

新增：

```text
tests/realdb_pg/
tests/realdb_pg/bootstrap/init_pg.sql
```

环境变量：

```bash
SQL_GUNYU_REALDB_PG_DSN='host=127.0.0.1 user=postgres password=postgres dbname=test_gunyu port=5432 sslmode=disable'
```

第一批 case：

```sql
SELECT * FROM users;
SELECT * FROM users LIMIT 10;
SELECT id FROM users WHERE city = 'city_0001';
SELECT u.id, o.id FROM users u JOIN orders o ON u.id = o.user_id;
SELECT id FROM users ORDER BY created_at LIMIT 100;
UPDATE users SET status = 'inactive';
DELETE FROM logs;
```

验收：

- parser 单测通过。
- metadata 单测通过。
- explain fixture 单测通过。
- PostgreSQL realdb MVP cases 通过。
- MySQL 测试继续通过。

### Phase 12: PostgreSQL Advanced What-if Cost

目标：

- 在 PostgreSQL 基础能力全部完成后，实现类似 MySQL `pkg/mysql` 深度 cost 的高级分析能力。
- 使用 HypoPG 虚拟索引验证候选索引是否会改变 PostgreSQL planner plan。
- 为虚拟索引构建 PostgreSQL 自己的采样统计信息，用于解释候选索引收益和辅助成本判断。
- 不复用 MySQL page sampling、InnoDB page model、MySQL cost formula。

为什么放到最后：

- 该阶段依赖 parser、metadata、explain、cost snapshot、dynamic rules、suggestion builder、realdb fixture 全部稳定。
- HypoPG 与采样统计会显著增加实现复杂度和测试成本。
- 过早引入会把 PostgreSQL MVP 变成完整 optimizer 模拟器，破坏分阶段落地。

新增模块建议：

```text
pkg/postgres/cost/
  snapshot.go        # Phase 8 planner cost snapshot
  whatif.go          # 候选索引 what-if 入口
  hypopg.go          # HypoPG session helper
  sampler.go         # PostgreSQL 表采样
  virtual_index.go   # PostgreSQL 虚拟索引统计模型
  estimator.go       # 采样统计辅助估算
```

核心接口：

```go
type WhatIfEstimator interface {
	EstimateWithHypotheticalIndex(ctx context.Context, sql string, index IndexCandidate) (*WhatIfResult, error)
}

type IndexCandidate struct {
	Schema  string
	Table   string
	Name    string
	Columns []string
	Method  string // btree first; gin/gist/brin later
	Unique  bool
}

type WhatIfResult struct {
	Before        *result.CostSnapshot
	After         *result.CostSnapshot
	Improvement   float64
	PlanChanged   bool
	HypoPGUsed     bool
	VirtualIndex   *VirtualIndexStats
	SampleEvidence *SampleEvidence
}

type SampleEvidence struct {
	Schema          string
	Table           string
	Columns         []string
	SamplingMethod  string
	SampledRows     int64
	SampledPages    int64
	EstimatedPages  int64
	ColumnDistinct  map[string]int64
	PrefixDistinct  []int64
	NullFractions   map[string]float64
	AvgColumnWidths map[string]float64
}
```

HypoPG 流程：

1. 检测 HypoPG 是否可用。
2. 在同一 PostgreSQL session 内执行 `hypopg_create_index`。
3. 执行 `EXPLAIN (FORMAT JSON, COSTS TRUE, ANALYZE FALSE)`。
4. 读取 after plan 的 planner cost。
5. 执行 `hypopg_reset()` 清理虚拟索引。
6. HypoPG 不可用时返回明确能力缺失，不静默降级成错误建议。

采样统计流程：

1. 从 `pg_class` 读取 table rows/pages，从 `pg_stats` 读取列统计。
2. 对候选索引涉及列进行表采样。
3. 第一版采样方式可选：

```sql
SELECT ...
FROM schema.table TABLESAMPLE SYSTEM (...)
WHERE ...
```

4. 后续可增加基于 `ctid` block 的近似 heap page sampling。
5. 基于样本计算：

- sampled rows
- sampled pages / block estimate
- null fraction
- distinct count
- composite prefix distinct count
- average key width
- estimated index entries per page
- estimated index leaf pages
- estimated index tree height

6. 采样结果只用于 PostgreSQL 虚拟索引统计和解释，不使用 MySQL InnoDB page 常量。

虚拟索引统计：

```go
type VirtualIndexStats struct {
	Schema              string
	Table               string
	Columns             []string
	Method              string
	EstimatedRows       int64
	EstimatedDistinct   []int64
	EstimatedLeafPages  int64
	EstimatedIndexPages int64
	EstimatedTreeHeight int64
	AvgKeyWidth         float64
	Source              string // pg_catalog + table_sample + hypopg
}
```

成本来源优先级：

1. 当前计划成本：PostgreSQL planner cost。
2. 候选索引后计划成本：HypoPG + PostgreSQL planner cost。
3. 候选索引统计说明：PostgreSQL catalog + sampled data。
4. 内部估算器只作为解释和兜底，不覆盖 PostgreSQL planner 的 plan 选择结果。

验收：

- 能对候选 btree index 生成 HypoPG virtual index。
- 能比较 before/after `Startup Cost`、`Total Cost`、`Plan Rows`、`Plan Width`。
- 能识别 plan 是否从 `Seq Scan` 变成 `Index Scan` / `Bitmap Heap Scan`。
- 能输出虚拟索引的 sample evidence。
- `hypopg_reset()` 后不遗留虚拟索引。
- HypoPG 未安装时基础 Audit 不受影响。
- 不 import `pkg/mysql/cost`、`pkg/mysql/db`、`pkg/mysql/explain`。

## 最终执行顺序

建议按下面顺序逐步让 AI 完成：

1. 跑 `go test ./...`，记录 MySQL 基线。
2. 新增 `DialectPostgreSQL` 和 `pkg/postgres` 骨架。
3. 新增 `pkg/internal/core/result/rule/resource/action`，只定义跨数据库通用模型。
4. 新增 `pkg/internal/domain/sql/facts`，定义方言中立的静态分析事实。
5. 实现 `pkg/postgres/parser`，使用 PostgreSQL parser 并提取 `domain/sql/facts`。
6. 实现 `postgres.Agent.AnalyzeAST`。
7. 实现 `domain/sql` facts 静态规则，让 PostgreSQL 跑通基础规则。
8. 实现 PostgreSQL GORM 连接和 options。
9. 实现 `pkg/postgres/db` 元数据采集。
10. 接入 PostgreSQL metadata provider。
11. 实现 `pkg/postgres/explain`。
12. 实现 `pkg/postgres/cost`，使用 planner cost。
13. 实现 PostgreSQL 动态规则：Seq Scan、Sort、JOIN missing index。
14. 实现方言化 suggestion SQL builder。
15. 增加 PostgreSQL realdb fixture 和测试。
16. 最后实现 PostgreSQL Advanced What-if Cost：HypoPG、虚拟索引采样统计、before/after planner cost 对比。
17. 再考虑 partial index、expression index、GIN/GiST、BRIN、extended statistics 等增强功能。

## 不允许的实现方式

为避免架构走偏，明确禁止以下做法：

1. `pkg/postgres/parser` import `pkg/mysql/parser`。
2. `pkg/postgres/explain` 复用 MySQL `ExplainResult` 作为主结构。
3. `pkg/postgres/cost` 调用 `pkg/mysql/cost`。
4. PostgreSQL 动态规则判断 MySQL `access_type`、`Extra`、`possible_keys`。
5. PostgreSQL 建议 SQL 使用反引号。
6. PostgreSQL 默认执行 `EXPLAIN ANALYZE`。
7. 为了 PostgreSQL 改坏现有 `pkg/mysql` public API。

## 风险与处理

### Parser 风险

PostgreSQL 语法与 MySQL 差异大，例如：

- `::` 类型转换
- `ILIKE`
- `RETURNING`
- `ON CONFLICT`
- array/json operators
- quoted identifier

处理：

- MVP 只覆盖常见 DML。
- 遇到暂不支持节点时保留原始节点信息，或者返回明确 unsupported 错误。

### Explain 风险

PostgreSQL plan 与 MySQL explain 概念不同。

处理：

- PG explain 独立建模。
- 只把必要字段归一化到 `domain/sql/plan`。
- 不在 PG 输出中出现 MySQL explain 术语。

### Cost 风险

MySQL/InnoDB 成本与 PostgreSQL planner cost 不能直接比较。

处理：

- MySQL 使用 MySQL cost。
- PostgreSQL 使用 PostgreSQL planner cost。
- 共享结果结构，不共享成本公式。
- PostgreSQL 高级 what-if 成本必须在最后阶段实现，不能提前塞进 Phase 8。
- PostgreSQL 虚拟索引统计可以参考 MySQL 的采样/virtual index 思路，但不能 import 或复用 `pkg/mysql` 实现。
- HypoPG 只能作为可选增强能力；未安装 HypoPG 时基础 Audit、动态规则和 realdb MVP 测试必须继续可用。

### API 风险

已有用户可能依赖 `pkg/mysql` 下的类型。

处理：

- 不删除 `pkg/mysql` public API。
- MySQL 迁移到 shared core 时用 wrapper 或 type alias 保持兼容。
- PostgreSQL 新增独立 public package。

## 长期演进

第一阶段以 PostgreSQL MVP 为目标，不要过早大规模重构 MySQL。

推荐长期方向：

```text
public:
  pkg/mysql
  pkg/postgres

core:
  pkg/internal/core/result
  pkg/internal/core/rule
  pkg/internal/core/resource
  pkg/internal/core/action

sql-domain:
  pkg/internal/domain/sql/facts
  pkg/internal/domain/sql/meta
  pkg/internal/domain/sql/plan
  pkg/internal/domain/sql/rules
  pkg/internal/domain/sql/sqlbuild

future-domains:
  pkg/internal/domain/document/facts
  pkg/internal/domain/document/rules
  pkg/internal/domain/kv/facts
  pkg/internal/domain/kv/rules

dialect:
  pkg/mysql/parser/db/explain/cost/optimizer
  pkg/postgres/parser/db/explain/cost/optimizer
```

关键边界：

- parser 按方言独立。
- explain 按方言独立。
- cost 按方言独立。
- core 只放跨数据库通用的 result/rule/resource/action。
- SQL facts 静态规则、SQL metadata/plan 抽象只在 `domain/sql` 内共享。
- MongoDB、Redis 等非 SQL 数据库走自己的 domain，不复用 SQL facts。
- 完整共享 SQL AST 不是 PostgreSQL MVP 的前置项；只有当 facts 层无法支撑复杂 SQL 规则时，再考虑新增 `pkg/internal/domain/sql/ast`。

## 参考资料

- PostgreSQL EXPLAIN: https://www.postgresql.org/docs/current/sql-explain.html
- PostgreSQL system catalogs: https://www.postgresql.org/docs/current/catalogs.html
- GORM PostgreSQL driver: https://gorm.io/docs/connecting_to_the_database.html
- pg_query_go: https://github.com/pganalyze/pg_query_go
