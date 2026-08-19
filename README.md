# SQL GunYu

**English** | [简体中文](README.zh-CN.md)

`sql-gunyu` is a framework for SQL auditing and optimization recommendations.

The repository currently provides a **MySQL adapter** with support for:

- execution-plan analysis based on `EXPLAIN`;
- static SQL rule auditing based on the AST;
- structured issues, severity levels, and optimization suggestions, including executable SQL actions.

Additional database engines, such as PostgreSQL and TiDB, can be added through the same adapter model.

## Features

- `Explain`: returns normalized EXPLAIN rows for plan visualization.
- `Analyze`: returns a complete diagnostic report, including issues, suggestions, and cost comparisons.
- `AnalyzeStatic`: performs static analysis without a database connection.
- Configurable rule thresholds, disabled rules, severity overrides, and suggestion priorities.
- Localized diagnostics, with English as the default and Chinese available per request.

## Supported Versions

- Database engine: MySQL, currently the only implemented adapter.
- Go `1.22+`.
- MySQL `5.6+`. `Analyze` relies on `EXPLAIN FORMAT=JSON`; MySQL 5.7 or 8.0+ is recommended.

## Installation

```bash
go get git.imgo.tv/ft/sql-gunyu
```

## Quick Start with MySQL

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

	// 1) Inspect the execution plan.
	exp, err := agent.Explain(ctx, sql)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("explain headers:", exp.ExplainRowHeaders)
	fmt.Println("explain rows:", len(exp.ExplainRows))

	// 2) Audit the SQL and generate optimization suggestions.
	result, err := agent.Analyze(ctx, sql)
	if err != nil {
		log.Fatal(err)
	}
	for _, issue := range result.Issues {
		fmt.Printf("[%s] %s: %s\n", issue.Severity.String(), issue.Type, issue.Message)
		for _, suggestion := range issue.Suggestions {
			for _, action := range suggestion.Actions {
				fmt.Printf("  -> %s\n", action.SQL)
			}
		}
	}

	// 3) Run AST-only analysis without accessing the database.
	staticResult, err := agent.AnalyzeStatic(ctx, sql)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("static issues:", len(staticResult.Issues))
}
```

## API Overview

> The APIs below belong to the current MySQL adapter in `pkg/mysql`.
>
> The response models consumed by Swagger UI and code generators are defined in the
> [OpenAPI 3.0 contract](docs/openapi.yaml). This project is a Go library and does not expose
> HTTP routes, so the OpenAPI document intentionally has an empty `paths` object.

### 1. Create an Agent

```go
func NewAgent(ctx context.Context, dsn string, opts ...Option) (*Agent, error)
```

- `dsn`: a MySQL connection string. Including the database name, or schema, is recommended.
- `opts`: optional Agent configuration described below.

The analysis path parses SQL, reads metadata and statistics, and runs `EXPLAIN`. It never executes
the supplied DML or DDL statement, nor does it execute generated suggestion SQL.

### 2. Inspect an Execution Plan

```go
func (a *Agent) Explain(ctx context.Context, sql string, opts ...RequestOption) (*SQLExplainResult, error)
```

The result contains:

- `SQL`: the original SQL statement;
- `ExplainRowHeaders`: localized column headings;
- `ExplainRows`: normalized EXPLAIN rows with diagnostics for values such as access type, rows,
  and extra information.

`Explain` does not run audit rules or what-if optimization.

`Explain` rejects statement types that are positively identified as unsupported before accessing
the database. Callers can use `errors.Is(err, sqlgunyu.ErrExplainUnsupported)` to skip them. If the
bundled parser cannot classify newer server syntax, the database remains the final authority.
Application code should not import `pkg/mysql/parser` to perform this check; parser and AST details
are implementation concerns behind the Agent API.

### 3. Analyze SQL

```go
func (a *Agent) Analyze(ctx context.Context, sql string, opts ...RequestOption) (*optimizer.OptimizeResult, error)
```

The main response fields are:

- `issues`: detected problems, including type, severity, location, explanation, and suggestions;
- `native_explain`: the native MySQL `EXPLAIN FORMAT=JSON` baseline, including root query cost and
  per-table access facts;
- `what_if`: baseline and candidate predictions in one internal `WHOLE_QUERY` cost space;
- `tables_analyzed`: physical tables included in the analysis.

`what_if.baseline` and `what_if.candidate` always use the same internal model and unit. Prefer the
relative values in `what_if.change`: `cost_ratio`, `cost_reduction_percent`,
`predicted_speedup_ratio`, and `rows_reduced_percent`.

`native_explain.query_cost` belongs to the database's native cost model. Its absolute value must not
be compared with `what_if.baseline.total_cost` or `what_if.candidate.total_cost`.

Key `what_if` fields:

| Field | Meaning |
|---|---|
| `status` | Whether evaluation completed and whether a candidate improved on the baseline. Do not interpret zero-valued estimates for `NOT_EVALUABLE_*` states. |
| `scope` | Currently always `WHOLE_QUERY`, covering the complete statement rather than a single table access path. |
| `confidence` | A 0..1 model-quality indicator, not the probability that the query will run faster. |
| `model` | The internal cost-model identity and unit shared by baseline and candidate. |
| `baseline` | The internal planner's best complete plan under current indexes and SQL hint constraints. |
| `candidate` | The best complete plan after selected virtual indexes or hint changes; the baseline is retained when no candidate wins. |
| `change` | Relative cost and examined-row changes derived only from the internal baseline and candidate. |
| `alignment` | Structural validation between the internal baseline and native EXPLAIN; it affects confidence but never converts cost units. |
| `plan_changed` | Whether the baseline and candidate physical-plan summaries differ. |
| `selected_suggestions` | Stable suggestion IDs retained by whole-query search. |
| `used_suggested_indexes` | Virtual indexes actually used by the candidate plan; unused suggestions are excluded. |
| `constraint_changes` | Selected structured SQL index-hint removals. |
| `baseline_constraints` / `candidate_constraints` | Deterministic fingerprints of the two hint-constraint spaces; compare them only for equality. |
| `warnings` / `unsupported` | Conditions that reduce confidence and query structures the internal model cannot cover. |
| `trace` | Candidate search, plan, statistics, validation, and cache diagnostics when `EnableOptimizationTrace` is enabled. |

Baseline and candidate plan fields:

| Field | Meaning |
|---|---|
| `total_cost` | Internal cumulative model cost for producing the complete result. |
| `startup_cost` | Internal work before the root emits its first row or first batch; it excludes protocol, network, driver buffering, and client receive time. |
| `output_rows` | Estimated rows emitted by the root. A semantics-preserving index optimization should not change it. |
| `rows_examined` | Accumulated modeled row-processing work across the complete plan, not one MySQL table node's `rows_examined_per_scan`. |
| `plan_digest` / `root_operator` | Internal physical-plan fingerprint and root operator. |
| `access_method` / `index_used` | Compact summary of the first leaf access. Use the trace for complete multi-table access paths. |
| `needs_sorting` | Whether the summarized plan path includes a required sort. |

`Suggestion` does not expose local per-suggestion cost estimates. The expected whole-query effect of
index and hint changes for the current SQL instance is reported only through `what_if` with
`WHOLE_QUERY` scope. Internal access-path costs are used for plan enumeration and diagnostics, not
as a separate public benefit metric.

`what_if` models `USE INDEX`, `FORCE INDEX`, and `IGNORE INDEX`, including `FOR JOIN`,
`FOR ORDER BY`, and `FOR GROUP BY`, as plan constraints. Hint-removal suggestions and virtual-index
candidates enter the same scenario search. `constraint_changes` records selected hint changes, while
`baseline_constraints` and `candidate_constraints` identify the two constraint spaces.

Single-table ORDER BY and GROUP BY physical properties can participate in index selection. Final
sorting and aggregation for multi-table queries remain subject to the internal whole-query planner's
modeling precision.

### 4. Run Static Analysis

```go
func (a *Agent) AnalyzeStatic(ctx context.Context, sql string, opts ...RequestOption) (*optimizer.OptimizeResult, error)
```

- Does not require a database connection.
- Reuses the Agent's catalog and default language.
- Supports per-call language overrides through `WithRequestLanguage(...)`.
- Reports only facts that can be proven from the SQL AST; it does not return native EXPLAIN facts or
  a what-if evaluation.

### 5. Close the Agent

```go
func (a *Agent) Close()
```

`Close` releases the optimization cache, table-information cache, and database connection resources.

## Agent Options

- `mysql.WithDefaultLanguage(lang string)`: sets the Agent's default language.
- `mysql.WithLanguage(lang string)`: deprecated compatibility alias for `WithDefaultLanguage`.
- `mysql.WithTranslationFiles(files ...string)`: loads Agent-scoped translation files after built-in
  common and MySQL catalogs; later files can override built-in messages.
- `mysql.WithLocaleCatalog(cat *sqlgunyu.Catalog)`: injects a prebuilt catalog and fully controls the
  Agent's message source.
- `mysql.WithSchema(schema string)`: explicitly sets the schema when the DSN has no database name.
- `mysql.WithCharset(charset string)`: overrides the character set.
- `mysql.WithCollation(collation string)`: overrides the collation.
- `mysql.WithOptimizeConfig(cfg *optimizer.OptimizeConfig)`: overrides optimizer thresholds and
  behavior.
- `mysql.WithTableInfoCacheConfig(cfg *db.TableInfoCacheConfig)`: configures the process-wide layered
  table statistics cache.
- `mysql.WithOptimizationCacheConfig(cfg *cost.OptimizationCacheConfig)`: configures the process-wide
  what-if plan cache and optional persistence path.
- `mysql.WithRequestLanguage(lang string)`: overrides the response language for one `Explain`,
  `Analyze`, or `AnalyzeStatic` call.

## Custom Rules and Thresholds

```go
cfg := optimizer.DefaultOptimizeConfig()
cfg.MaxSQLLength = 4096
cfg.MaxWhereInItems = 50
cfg.DisabledRules = map[string]bool{
	"sql_style.select_star": true, // Disable this rule.
}

agent, err := mysql.NewAgent(ctx, dsn, mysql.WithOptimizeConfig(cfg))
```

- See [docs/sql_rules.md](docs/sql_rules.md) for the rule catalog.
- `DisabledRules` accepts stable rule names.

## Localization

`mysql.NewAgent(...)` creates an isolated catalog for each Agent and automatically loads:

- `locales/common/*.toml`;
- `locales/mysql/*.toml`.

English is the default. A request can override the language without creating another Agent:

```go
agent, err := mysql.NewAgent(ctx, dsn, mysql.WithDefaultLanguage("en"))

resultEN, err := agent.Analyze(ctx, sql)
resultZH, err := agent.Analyze(ctx, sql, mysql.WithRequestLanguage("zh"))
```

To share one catalog between multiple Agents, build and inject it explicitly:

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

- `sqlgunyu.NewCatalog(...)` loads messages in `common -> dialect -> custom override` order.
- Multiple Agents may share one catalog.
- A multilingual application does not need one Agent per language.
- `WithRequestLanguage(...)` selects the language for one call.
- If no request language is provided, the Agent default is used, followed by English.
- Missing translations fall back to the built-in English message.

The legacy global-loading API remains available:

```go
import "git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"

_ = locale.LoadTranslateFile("locales/common/zh.toml")
_ = locale.LoadTranslateFile("locales/mysql/zh.toml")
```

Global loading is not recommended for multi-Agent or multi-tenant applications.

## Testing

Use the Makefile as the shared local and CI entry point:

```bash
make ci
make test-golden
make test-fixtures
make test-race
```

`make ci` is offline-only. MySQL-backed regressions are opt-in and require
disposable schemas:

```bash
make mysql-init
make test-mysql
make test-shadow
```

See `tests/mysql/README.md` for DSN variables, fixture boundaries, and real-DB
safety notes.

## FAQ

### Is a database connection required?

- `Explain` and `Analyze` require a connection because they run EXPLAIN.
- Use `agent.AnalyzeStatic(...)` for AST-only analysis without database access.
- `optimizer.NewOptimizer().AnalyzeStatic(...)` is a lower-level advanced API. Pass
  `optimizer.WithAnalyzeCatalog(...)` when a localized catalog is required.

### What happens if the DSN has no database name?

- Include a database name in the DSN or set it with `WithSchema`.
- Without a schema, unqualified table names may not resolve to the correct metadata.

### Why does an issue have no suggested SQL action?

- Some issues are risk notices and do not have a safe executable action.
- Use `issue.message` and `issue.detail` to understand the finding before applying a business-specific
  optimization.
