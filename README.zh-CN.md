# SQL GunYu

[English](README.md) | **简体中文**

`sql-gunyu` 是一个面向 SQL 审计与优化建议的分析框架。

当前仓库已实现相互隔离的 **MySQL** 与 **PostgreSQL 16/17** 适配器，支持：

- 基于 `EXPLAIN` 的执行计划分析
- 基于 AST 的 SQL 规则审计
- 输出问题列表、严重等级、优化建议（含可执行 SQL）

PostgreSQL 适配器实现公共 `pkg/analysis` contract；本次发布不包装或改造已有 MySQL API。

## 能力概览

- `Explain`：返回标准 EXPLAIN 行信息（适合展示执行计划）
- `Analyze`：返回完整诊断结果（问题、建议、代价对比等）
- `AnalyzeStatic`：纯静态分析（无需数据库连接）
- 可配置规则阈值、禁用规则、覆盖严重级别与建议优先级
- 支持多语言文案（默认英文，可切换中文）

## 当前支持

- 数据库引擎：MySQL 5.6+、PostgreSQL 16 和 17
- Go `1.22+`
- MySQL `5.6+`（`Analyze` 依赖 `EXPLAIN FORMAT=JSON`，建议 `5.7+ / 8.0+`）。MySQL 5.6 的 JSON EXPLAIN 没有 `query_cost`，字段会省略而不是写成 0。5.6 的 what-if 仍只比较内部代价，profile 为 `mysql-5.6-internal-5.7-constants`，不是 5.6 原生代价。
- PostgreSQL parser 固定使用 `pg_query_go/v6.1.0`，构建时需要 CGO 和可用的 C 工具链

## 安装

```bash
go get git.imgo.tv/ft/sql-gunyu
```

## 快速开始（MySQL）

```go
package main

import (
	"context"
	"fmt"
	"log"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql"
)

func main() {
	ctx := context.Background()
	dsn := "root:***@tcp(127.0.0.1:3306)/test?charset=utf8mb4&parseTime=True&loc=Local"

	agent, err := mysql.NewAgent(ctx, dsn,
		mysql.WithDefaultLanguage("en"),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer agent.Close()

	sql := `SELECT * FROM users WHERE city LIKE '%York%' LIMIT 1000`

	// 1) 执行计划分析
	exp, err := agent.Explain(ctx, sql, mysql.WithRequestLanguage("zh"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("explain headers:", exp.ExplainRowHeaders)
	fmt.Println("explain rows:", len(exp.ExplainRows))

	// 2) 审计与优化建议
	result, err := agent.Analyze(ctx, sql, mysql.WithRequestLanguage("zh"))
	if err != nil {
		log.Fatal(err)
	}
	for _, issue := range result.Issues {
		fmt.Printf("[%s] %s: %s\n", issue.Severity.String(), issue.Type, issue.Message)
		for _, sug := range issue.Suggestions {
			for _, action := range sug.Actions {
				fmt.Printf("  -> %s\n", action.SQL)
			}
		}
	}

	// 3) 纯 AST 静态分析（无需数据库连接）
	astResult, err := agent.AnalyzeStatic(ctx, sql, mysql.WithRequestLanguage("zh"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("ast issues:", len(astResult.Issues))
}
```

## API 描述

> 说明：以下 API 为当前的 MySQL 适配器接口（`pkg/mysql`）。
>
> 完整的 Go 方法、配置、JSON 字段及兼容性说明见 [公共接口文档](docs/api.md)；
> 可供 Swagger UI 和代码生成器读取的响应模型见 [OpenAPI 3.0 数据契约](docs/openapi.yaml)。
> 本项目是 Go 库，不直接提供 HTTP 路由，因此 OpenAPI 的 `paths` 为空。

## 快速开始（PostgreSQL）

```go
package main

import (
	"context"
	"log"
	"os"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql"
)

func main() {
	ctx := context.Background()
	config := postgresql.DefaultAgentConfig()
	config.RulePolicy.ForbiddenFunctions = []string{"pg_catalog.pg_sleep"}
	config.OptimizationConfig.HypoPGMode = postgresql.HypoPGPreferred
	agent, err := postgresql.NewAnalysisAgent(
		ctx,
		os.Getenv("SQL_GUNYU_POSTGRES_TEST_DSN"),
		postgresql.WithLanguage("zh"),
		postgresql.WithAgentConfig(config),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer agent.Close()

	result, err := agent.Analyze(ctx,
		`SELECT payload FROM public.items WHERE tenant_id = 7`,
		analysis.WithLanguage("zh"),
	)
	if err != nil {
		log.Fatal(err)
	}
	_ = result
}
```

空 DSN 可用于 `AnalyzeStatic`；它不会连接数据库、读取 metadata 或执行 EXPLAIN。`AnalyzeRuntimePlan` 也可离线使用，只消费调用方提供的 JSON EXPLAIN（包括可选运行时字段），不会执行计划所代表的 SQL。connected `Analyze`/`Explain` 仅接受 PostgreSQL 16/17，先验证单条且非参数化的 SQL，再读取 catalog/statistics，并只执行不带 `ANALYZE` 的 EXPLAIN。`AgentConfig.RulePolicy.ForbiddenFunctions` 提供按 PostgreSQL identifier 规范化的精确静态策略，默认列表为空。HypoPG 是通过同一 PostgreSQL 连接探测的扩展，不是独立数据库或独立 DSN。HypoPG 默认关闭；`HypoPGPreferred` 失败时会从 internal baseline 完整重算，`HypoPGRequired` 则返回 provider error。

PostgreSQL 新增 `AnalyzeDDLBatch(ctx, sql, ...)`，用于审查有序迁移脚本中的事务、CONCURRENTLY、enum、RLS 顺序、lock/statement timeout、嵌套 BEGIN 以及 NOT VALID 后续 VALIDATE，且不放宽 `Analyze`/`AnalyzeDDL` 的单语句契约。`AnalyzeDDL(ctx, sql, ...)` 审查单条 DDL 或治理语句：TRUNCATE（含 CASCADE）、DROP TABLE/DATABASE/INDEX 及其他 DROP CASCADE、VACUUM FULL、COPY、CLUSTER、GRANT、SET lock/statement timeout、CREATE/ALTER DOMAIN、CREATE TABLE（含普通 logged 表）、CREATE INDEX、REFRESH MATERIALIZED VIEW、CREATE FUNCTION/PROCEDURE、CREATE EXTENSION、RENAME TABLE/COLUMN，以及 ALTER TABLE 中 ADD COLUMN、SET NOT NULL、ATTACH/DETACH PARTITION、SET TABLESPACE、ENABLE/FORCE RLS、删除列或约束、修改列类型、SET LOGGED/UNLOGGED、添加 PRIMARY KEY/UNIQUE/CHECK/FOREIGN KEY。空 DSN 使用语法证据；connected agent 补充关系身份、约束、依赖、分区键和类型转换的只读 catalog 证据。该入口不会执行输入 DDL，也不会对其运行 EXPLAIN，建议不含可执行 action。COPY PROGRAM 不回显命令。DROP DATABASE 只报告语句意图，不枚举数据库对象。详见[规则范围与限制](docs/postgresql_sql_rules.md)。

connected `Analyze` 仅在子查询全部直接输出列具有精确绑定身份、catalog `attnotnull` 且查询形状不会引入 NULL 时，抑制 `NOT IN` 子查询告警。静态分析及无法证明的输出保留诊断，两条路径都不生成 `NOT EXISTS` 改写；适用范围与保守限制见[规则表](docs/postgresql_sql_rules.md)。

PostgreSQL connected 分析还会诊断 WHERE 搜索键缺失、已有多列 B-tree 前导列缺少约束，并在列确有普通 B-tree 搜索键时增强 `PG.PREDICATE_EXPRESSION`。这些 catalog 诊断保守处理已有索引/bitmap 路径，不生成可执行改写或 DDL；离线静态路径只保留原有表达式提示。

PostgreSQL 查询、连接与聚合组补齐 15 项诊断，覆盖混合连接语法、重复输出别名、外连接 NULL 过滤、分页与 DISTINCT 唯一性、分组谓词、聚合 NULL、日期字面量、高选择性过滤和分区键。仅两项语法检查可离线触发，其余要求精确绑定的 catalog，访问路径检查还要求匹配的原生计划。建议只作解释，不生成可执行改写。详见[实现范围与证据限制](docs/postgresql_sql_rules.md)。

独立的 PostgreSQL 特殊索引规则可为直接 `lower(text)`、AND 蕴含的 `IS [NOT] NULL` partial index，以及扩展证明充分的 `pg_trgm` GIN/GiST LIKE/ILIKE 返回可审查的 DDL 候选。它们要求精确绑定的 catalog/统计和匹配扫描证据，缺证据只解释；候选不会被执行，也不进入普通 B-tree what-if 模型。Hash aggregate 诊断区分估算输出载荷与已证实运行时 spill。详见[规则范围与验证限制](docs/postgresql_sql_rules.md)；本组仅有定向离线单元测试证据，尚未完成原生 PG16/17 验收。

PostgreSQL 分析直接使用服务端维护的 `pg_stats`/扩展统计，绝不对用户表执行采样。统计缺失、禁用、过期或分区父表统计可能滞后时，结果以 `PARTIAL` diagnostics 返回 DBA 建议；库不会执行 `ANALYZE` 或 `CREATE STATISTICS`。connected role 缺少表级 `SELECT` 时返回 `INSUFFICIENT_PRIVILEGES`，不会误报为统计缺失。

只有在专用、可丢弃的本地/测试数据库中，才应设置 `SQL_GUNYU_POSTGRES_TEST_DSN` 并运行 opt-in 集成测试。库的普通分析路径从不执行调用方 DML/DDL 或建议 SQL；只有测试 harness 会创建并清理 disposable schema 与真实校准索引。

PostgreSQL whole-query cost 只有在 `provider`、完整 `model_identity`、`scope` 与 `unit` 全部一致时才能比较。`SQL_GUNYU_POSTGRESQL_INTERNAL` 与 `POSTGRESQL_NATIVE_HYPOPG` 是不同成本空间，且都不是实际执行时间。详见 [PostgreSQL 发布说明](docs/postgresql_release.md) 与 [成本模型参考](docs/postgresql_cost_model.md)。

### 1. 创建 Agent

```go
func NewAgent(ctx context.Context, dsn string, opts ...Option) (*Agent, error)
```

- `dsn`：MySQL 连接串，推荐带数据库名（schema）
- `opts`：可选配置（见下文）

### 2. 执行计划分析

```go
func (a *Agent) Explain(ctx context.Context, sql string, opts ...RequestOption) (*SQLExplainResult, error)
```

返回：

- `SQL`：原始 SQL
- `ExplainRowHeaders`：表头（随语言本地化）
- `ExplainRows`：每行 EXPLAIN 结果（含 `rows`、`type`、`extra` 等诊断信息）

### 3. SQL 审计（核心）

```go
func (a *Agent) Analyze(ctx context.Context, sql string, opts ...RequestOption) (*optimizer.OptimizeResult, error)
```

返回核心字段：

- `issues`：命中的问题列表（类型、严重级别、定位、说明）
- `native_explain`：MySQL `EXPLAIN FORMAT=JSON` 的原生基线，包括根查询成本和逐表访问事实
- `what_if`：内部模型在同一 `WHOLE_QUERY` 成本空间中的 baseline/candidate 预测
- `tables_analyzed`：结构化 `{database, table}` 物理 relation 列表，可区分不同 database 中的同名表

`what_if.baseline` 与 `what_if.candidate` 始终使用同一内部模型单位。相对收益优先读取
`what_if.change.cost_ratio`、`cost_reduction_percent`、`predicted_speedup_ratio` 和
`rows_reduced_percent`。`native_explain.query_cost` 与内部模型不是同一个成本单位，禁止
和 `what_if.baseline.total_cost` / `candidate.total_cost` 比较绝对大小。

`what_if` 核心字段：

| 字段 | 含义 |
|---|---|
| `status` | 是否完成评估，以及候选是否优于基线；`NOT_EVALUABLE_*` 时不要读取成本零值 |
| `scope` | 当前固定为 `WHOLE_QUERY`，表示覆盖整条 SQL，而不是单表访问路径 |
| `confidence` | 0..1 的模型质量指标，不是查询变快的概率 |
| `model` | baseline/candidate 共同使用的内部成本模型和单位 |
| `baseline` | 当前索引与 Hint 约束下，内部规划器选择的最佳完整计划 |
| `candidate` | 应用选中的虚拟索引或 Hint 变更后，内部规划器选择的最佳完整计划；无收益时保留 baseline |
| `change` | 只根据内部 baseline/candidate 计算的相对成本和扫描行数变化 |
| `alignment` | 内部 baseline 与 MySQL 当前 EXPLAIN 的结构校验结果，只影响可信度，不转换成本单位 |
| `plan_changed` | baseline/candidate 的物理计划摘要是否不同 |
| `selected_suggestions` | 整查询搜索最终保留的建议 ID |
| `used_suggested_indexes` | candidate 计划实际使用的虚拟索引；未使用的建议索引不会列出 |
| `candidate_indexes` | 整查询搜索考虑过的虚拟索引，包括最终未被采纳的候选 |
| `rejected_suggestions` | 未进入 `selected_suggestions` 的候选索引。每项包含稳定拒绝码 `code`、本地化 `reason`、可重新渲染的 `reason_ref`，以及表行数、基数、区分度等统计 `evidence`。这些仅是 Logical IR 模型结论，不代表 MySQL 实际执行计划或实测运行性能 |
| `constraint_changes` | 最终选中的结构化 Hint 删除操作 |
| `baseline_constraints` / `candidate_constraints` | 两侧 Hint 约束空间的确定性指纹，只建议比较是否相等 |
| `warnings` / `unsupported` | 降低可信度的条件，以及内部模型无法覆盖的结构 |
| `trace` | 开启 `EnableOptimizationTrace` 后输出的候选搜索、计划、统计、校验和缓存诊断 |

`baseline` / `candidate` 计划字段：

| 字段 | 含义 |
|---|---|
| `total_cost` | 产生完整结果集所需的内部累计模型成本 |
| `startup_cost` | 根算子向执行器结果输出端产生第一行（批处理算子为首批）前的内部成本；不含协议、网络、驱动缓冲和客户端接收时间 |
| `output_rows` | 根算子预计输出行数；语义等价的索引优化不应改变它 |
| `rows_examined` | 全计划累计处理行数，不等同于某个 MySQL 表节点的 `rows_examined_per_scan` |
| `plan_digest` / `root_operator` | 内部物理计划摘要和根算子 |
| `access_method` / `index_used` | 第一个叶子访问的简要信息；多表完整访问路径应查看 trace |
| `needs_sorting` | 对应计划路径是否包含必须执行的排序 |

`Suggestion` 不再输出逐建议局部成本。索引和 Hint 变更对当前 SQL 实例的
整查询收益统一由 `what_if`（`WHOLE_QUERY`）提供；内部访问路径成本仅用于
计划枚举和诊断，不作为独立的对外收益口径。

`what_if` 会把 SQL 中的 `USE/FORCE/IGNORE INDEX`（包括 `FOR JOIN`、
`FOR ORDER BY`、`FOR GROUP BY`）作为独立的计划约束建模。删除 FORCE/IGNORE
建议会与新增索引候选进入同一轮场景搜索；结果中的 `constraint_changes` 记录
实际被选中的 hint 变更，`baseline_constraints` / `candidate_constraints` 用于标识
基线和候选的约束场景。
当前单表 ORDER/GROUP 物理属性可参与索引选择；多表查询的最终排序、聚合仍受
内部 whole-query planner 的物理属性建模精度限制。

### 4. 纯 AST 静态分析

```go
func (a *Agent) AnalyzeStatic(ctx context.Context, sql string, opts ...RequestOption) (*optimizer.OptimizeResult, error)
```

说明：

- 不依赖数据库连接
- 复用当前 `Agent` 的 catalog 和默认语言
- 支持通过 `WithRequestLanguage(...)` 覆盖单次响应语言

### 5. 释放连接

```go
func (a *Agent) Close()
```

## Option 配置项

- `mysql.WithDefaultLanguage(lang string)`：设置 Agent 默认语言
- `mysql.WithLanguage(lang string)`：兼容别名（不推荐，新代码请使用 `WithDefaultLanguage`）
- `mysql.WithTranslationFiles(files ...string)`：在内置 `common+mysql` 文案之后追加加载翻译文件（Agent 级隔离，可覆盖内置文案）
- `mysql.WithLocaleCatalog(cat *sqlgunyu.Catalog)`：注入外部构建的 catalog（完全接管 Agent 的文案来源）
- `mysql.WithDefaultDatabase(database string)`：设置 Agent 默认 database；`WithSchema` 是兼容别名
- `mysql.WithCharset(charset string)`：覆盖字符集
- `mysql.WithCollation(collation string)`：覆盖排序规则
- `mysql.WithAgentConfig(config mysql.AgentConfig)`：统一配置不可变的诊断策略、规则策略和优化算法参数
- `mysql.WithTableInfoCacheConfig(cfg *db.TableInfoCacheConfig)`：配置进程级分层表统计缓存（Base/Sample 两层）
- `mysql.WithOptimizationCacheConfig(cfg *cost.OptimizationCacheConfig)`：配置进程级 what-if 计划缓存及可选持久化路径
- `mysql.WithRequestDatabase(database string)`：覆盖单次请求中未限定物理表的默认 database
- `mysql.WithRequestLanguage(lang string)`：覆盖单次 `Explain` / `Analyze` / `AnalyzeStatic` 的响应语言

`agent.UseDatabase(ctx, database)` 会在 pinned connection 上验证 database，并仅在成功后原子更新后续请求的默认值。每个 connected 请求仍会固定自己的连接并显式执行 `USE`，不会继承连接池中的残留 session 状态。

## 自定义规则与阈值

```go
config := mysql.DefaultAgentConfig()
config.RulePolicy.MaxSQLLength = 4096
config.RulePolicy.MaxWhereInItems = 50
config.RulePolicy.DisabledRules = map[string]bool{
	"sql_style.select_star": true, // 示例：关闭某条规则
}
config.RulePolicy.PriorityOverrides[optimizer.IssueFullTableScan] = 9
config.OptimizationConfig.MaxGlobalCandidates = 6
config.DiagnosticPolicy.Thresholds.LargeTableRows = 50_000
config.DiagnosticPolicy.Thresholds.LargeScanRows = 5_000
config.DiagnosticPolicy.Thresholds.LargeSortRows = 20_000
config.DiagnosticPolicy.Severity.Overrides["FULL_TABLE_SCAN"] = analysis.SeverityCritical

agent, err := mysql.NewAgent(ctx, dsn, mysql.WithAgentConfig(config))
```

两种数据库适配器统一采用三段职责：

- `DiagnosticPolicy` 只负责 `LargeTableRows`、`LargeScanRows`、`LargeSortRows` 和最终 Severity 覆盖。
- 方言 `RulePolicy` 负责禁用规则、禁止函数、规则专属阈值和建议 Priority 覆盖。
- 方言 `OptimizationConfig` 负责候选生成、成本收益阈值、搜索预算、Trace 及可选优化 provider。

三个行数阈值均为包含式下界。阈值为零时，Agent 创建阶段从
`DefaultDiagnosticPolicy()` 补默认值；负数阈值或超出 `0..4` 的严重级别覆盖会直接拒绝。
构造器会保存防御性深拷贝，调用者之后修改原对象不会影响已创建 Agent 及其任何请求。该策略是
单 Agent 全局配置，不是进程级全局变量。覆盖 key 可使用稳定的 Issue Type 或 Rule 名；同时命中时
Type 优先。纯 AST 规则不得推断表规模，按规模升降级必须来自 metadata、EXPLAIN 或调用方提供的
runtime plan 证据。

Agent 构造阶段会先解析默认值、完整校验、深拷贝 map/slice/pointer 并冻结快照，然后才连接数据库。
Severity 的统一顺序是：规则基础级别 → metadata/EXPLAIN/runtime 动态定级 → 合并去重 →
`DiagnosticPolicy` 最终覆盖。本次配置 API 重构明确不保留旧的分散 Option、`OptimizeConfig` 或
`RuleConfig` 兼容入口。

说明：

- MySQL 规则总表见 [docs/mysql_sql_rules.md](docs/mysql_sql_rules.md)，PostgreSQL 规则状态见
  [docs/postgresql_sql_rules.md](docs/postgresql_sql_rules.md)
- `DisabledRules` 支持按规则名禁用

## 多语言说明

`mysql.NewAgent(...)` 默认会创建 **Agent 级隔离 catalog**，并自动加载：

- `locales/common/*.toml`
- `locales/mysql/*.toml`

因此未显式传入 `WithLocaleCatalog(...)` 时，也支持中英文切换：

```go
agent, err := mysql.NewAgent(ctx, dsn, mysql.WithDefaultLanguage("en"))

resultZH, err := agent.Analyze(ctx, sql, mysql.WithRequestLanguage("zh"))
resultEN, err := agent.Analyze(ctx, sql, mysql.WithRequestLanguage("en"))
```

若你希望多个 Agent 共享同一个 catalog（例如限制加载语言、统一注入自定义文件），再显式构建并注入：

```go
catalog, err := sqlgunyu.NewCatalog(
	sqlgunyu.WithDialects(sqlgunyu.DialectMySQL),
	sqlgunyu.WithLanguages("en", "zh"),
)

agent, err := mysql.NewAgent(ctx, dsn,
	mysql.WithLocaleCatalog(catalog),
	mysql.WithDefaultLanguage("en"),
)
```

说明：

- `sqlgunyu.NewCatalog(...)` 会按 `common -> 方言 -> 自定义覆盖` 的顺序加载
- 可以让多个 `Agent` 共享同一个 catalog
- 多语言场景不需要为每种语言创建一个 `Agent`
- 真正输出哪种语言，在单次请求里通过 `WithRequestLanguage(...)` 决定
- 如果请求未指定语言，则回退到 `WithDefaultLanguage(...)`，最后回退英文
- 若语言未命中翻译，会回退到内置英文文案

兼容用法仍然保留：

```go
import "git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"

_ = locale.LoadTranslateFile("locales/common/zh.toml")
_ = locale.LoadTranslateFile("locales/mysql/zh.toml")
```

但这属于全局共享加载方式，不推荐在多 Agent / 多租户场景继续使用。

## 测试

统一使用 Makefile 作为本地和 CI 入口：

```bash
make ci-fast
make ci
make test-golden
make test-fixtures
make test-race
```

`make ci-fast` 是提交前的快速检查；`make ci` 在此基础上增加 race，作为 PR
前的完整离线检查。真实 MySQL 回归需要显式配置可丢弃的测试 schema：

```bash
make mysql-init
make test-mysql         # 最小连接 smoke
make test-mysql-matrix  # 完整真实库审计和成本矩阵
make test-shadow
```

DSN 变量、fixture 边界和真实库安全说明见 `tests/mysql/README.md`。

## 常见问题

### 1. 必须连数据库吗？

- `Explain` / `Analyze` 都需要数据库连接（会执行 EXPLAIN）
- 若只做纯静态分析，优先使用 `agent.AnalyzeStatic(...)`
- `optimizer.NewOptimizer().AnalyzeStatic(...)` 属于底层高级接口；若需要多语言 catalog，可传 `optimizer.WithAnalyzeCatalog(...)`

### 2. DSN 没带库名会怎样？

- 建议在 DSN 中指定 DBName，或通过 `WithDefaultDatabase`（兼容别名 `WithSchema`）指定
- 单次请求可通过 `WithRequestDatabase` 覆盖未限定物理表的默认 database

### 3. 为什么没有建议 SQL？

- 部分问题仅做风险提示，不一定生成可执行动作
- 可从 `issue.message/detail` 先定位问题，再结合业务落地优化
