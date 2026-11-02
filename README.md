# SQL GunYu

**English** | [简体中文](README.zh-CN.md)

`sql-gunyu` is a framework for SQL auditing and optimization recommendations.

The repository provides independent **MySQL** and **PostgreSQL 16/17** adapters with support for:

- execution-plan analysis based on `EXPLAIN`;
- static SQL rule auditing based on the AST;
- structured issues, severity levels, and optimization suggestions, including executable SQL actions.

The PostgreSQL implementation uses the common `pkg/analysis` contract. The existing MySQL API remains independent and is not wrapped by that contract in this release.

## Features

PostgreSQL analysis entry points assemble the shared `analysis/v2` report.
Persisted structured messages can be re-rendered without re-analysis. Legacy
guidance remains advisory when structured executable actions are not recorded.

MySQL index analysis visits predicates and join keys inside expression subqueries
and CTE definitions without moving outer filters across query-block barriers.
Subquery membership is not estimated as a five-value literal IN list during
local pruning; nonduplicate candidates are not rejected solely by that heuristic.
Public reports retain terminal candidate reasons even when no recommendation
is available. Model improvements remain estimates, not runtime guarantees.

MySQL public reports attribute covering-index benefits only to the exact
evaluated physical key set. Covering keys are not emitted as INCLUDE columns;
model qualification does not imply physical-index or runtime validation.

When the selected MySQL design contains multiple indexes, its public proposal
reports their combined whole-query benefit. Independent index evaluations
remain available as comparisons, not additive per-index gains. Missing-index
problems are created once during diagnosis, before generating their alternative
index designs. Optional designs for already-covered predicates remain independent
candidates during discovery. A selected, used design with exact whole-query
model benefit and a recorded policy pass now produces one INFO-level
INDEX_DESIGN_IMPROVEMENT finding in the final report. Compound gains belong to
the complete selected action set, not each index. The Agent envelope is unchanged;
legacy candidate sources add an optional opportunity_id provenance field.
Diagnostic identities do not depend on candidate designs. Physical candidates
on `(a, b)` and `(b, a)` retain separate identities and evaluations.
Diagnostic IDs are report-local references, not cross-analysis storage keys.
Recorded numeric differences allow bounded binary64 storage roundoff without
rewriting evidence or changing recommendation policy; see the
[numeric validation contract](docs/api.md#recorded-numeric-differences).

- `Explain`: returns normalized EXPLAIN rows for plan visualization.
- `Analyze`: returns a complete diagnostic report, including issues, suggestions, and cost comparisons.
- `AnalyzeStatic`: performs static analysis without a database connection.
- MySQL `NewAgent` initializes locally, with an empty DSN for offline use.
  `Analyze` runs static checks before acquiring online resources and retains
  partial results, recorded EXPLAIN rows, and execution-stage outcomes. Storage
  budgets and persisted finding projections remain the caller's responsibility.
  See the [staged analysis API](docs/api.md#mysql-staged-analysis).
- Configurable rule thresholds, disabled rules, severity overrides, and suggestion priorities.
- Localized diagnostics, with English as the default and Chinese available per request.

## Supported Versions

- Database engines: MySQL 5.6+ and PostgreSQL 16 and 17.
- Go `1.22+`.
- MySQL `5.6+`. `Analyze` relies on `EXPLAIN FORMAT=JSON`; MySQL 5.7 or 8.0+ is recommended. MySQL 5.6 JSON EXPLAIN has no `query_cost`, so the field is omitted instead of reported as zero. What-if on 5.6 stays inside the internal profile `mysql-5.6-internal-5.7-constants` and is not a native 5.6 cost.
- PostgreSQL parsing uses `pg_query_go/v6.1.0` and therefore requires CGO and a supported C toolchain at build time.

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

## Quick Start with PostgreSQL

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
		postgresql.WithLanguage("en"),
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

Use an empty DSN for `AnalyzeStatic`; it never connects, reads metadata, or runs EXPLAIN. `AnalyzeRuntimePlan` also works offline and only consumes caller-provided JSON EXPLAIN, including optional runtime fields; it never executes the represented SQL. Connected `Analyze` and `Explain` accept only PostgreSQL 16/17, parse exactly one non-parameterized statement, read catalog/statistics, and issue `EXPLAIN` without `ANALYZE`. `AgentConfig.RulePolicy.ForbiddenFunctions` enables an exact, PostgreSQL-normalized static policy and defaults to an empty list. HypoPG is an extension probed through that same PostgreSQL connection, not a separate database or DSN. HypoPG is disabled by default; `HypoPGPreferred` falls back by recomputing the complete internal comparison, while `HypoPGRequired` returns a provider error.

PostgreSQL also provides `AnalyzeDDLBatch(ctx, sql, ...)` for ordered migration scripts (transaction/CONCURRENTLY/enum/RLS sequencing, lock/statement timeout, nested BEGIN, and NOT VALID follow-up) without relaxing the one-statement `Analyze`/`AnalyzeDDL` contract. `AnalyzeDDL(ctx, sql, ...)` reviews one DDL or governance statement: TRUNCATE (including CASCADE), DROP TABLE/DATABASE/INDEX and other DROP CASCADE, VACUUM FULL, COPY, CLUSTER, GRANT, SET lock/statement timeout, CREATE/ALTER DOMAIN, CREATE TABLE (including logged tables), CREATE INDEX, REFRESH MATERIALIZED VIEW, CREATE FUNCTION/PROCEDURE, CREATE EXTENSION, RENAME TABLE/COLUMN, and ALTER TABLE actions such as ADD COLUMN, SET NOT NULL, ATTACH/DETACH PARTITION, SET TABLESPACE, ENABLE/FORCE RLS, drop column or constraint, change a column type, SET LOGGED/UNLOGGED, or add PRIMARY KEY/UNIQUE/CHECK/FOREIGN KEY. An empty DSN uses syntax evidence; a connected agent adds read-only catalog evidence for relation identities, constraints, dependencies, partition keys, and type conversion. This entry point never executes or EXPLAINs the supplied DDL, and its suggestions contain no executable actions. COPY PROGRAM does not echo the command. DROP DATABASE only reports statement intent and does not enumerate database objects. See [the rule scope and remaining limits](docs/postgresql_sql_rules.md).

Connected `Analyze` suppresses the `NOT IN` subquery NULL warning only when all direct output columns have exact bound identities, catalog `attnotnull`, and a supported NULL-preserving query shape. Static analysis and unproven outputs retain the diagnostic; neither path generates a `NOT EXISTS` rewrite. See [the rule scope and remaining limits](docs/postgresql_sql_rules.md).

Connected PostgreSQL analysis also diagnoses missing WHERE search keys and unconstrained leading columns of existing multi-column B-tree indexes, and enriches `PG.PREDICATE_EXPRESSION` when a direct-column B-tree key exists. These catalog-backed diagnostics are conservative, respect existing index/bitmap paths, and never generate executable rewrites or DDL. Offline static analysis retains only the original expression diagnostic.

The PostgreSQL query/join/aggregation review group adds 15 diagnostics for mixed join syntax, duplicate output aliases, outer-join NULL filtering, pagination and DISTINCT uniqueness, grouped predicates, aggregate NULL behavior, temporal literals, selective filters, and partition keys. Only the two syntax checks run offline; the remaining checks require bound catalog evidence, and access-path checks also require a matching native plan. Suggestions are explanatory and carry no executable rewrites. See [implemented scope and evidence limits](docs/postgresql_sql_rules.md).

Separate PostgreSQL special-index rules can return reviewable DDL candidates for direct `lower(text)`, AND-implied `IS [NOT] NULL` partial indexes, and extension-proven `pg_trgm` GIN/GiST LIKE/ILIKE indexes. They require bound catalog/statistics and matching scan evidence; missing proof yields explanation only. Candidates are never executed and are not evaluated by the ordinary B-tree what-if model. Hash aggregate diagnostics distinguish estimated output payload from proven runtime spill. See [rule scope and validation limits](docs/postgresql_sql_rules.md); these additions have targeted offline unit coverage, not native PG16/17 qualification.

PostgreSQL analysis uses server-maintained `pg_stats`/extended statistics and never samples user rows. Missing, disabled, stale, or partition-parent statistics produce `PARTIAL` diagnostics with DBA guidance; the library never runs `ANALYZE` or `CREATE STATISTICS`. A connected role without table `SELECT` receives `INSUFFICIENT_PRIVILEGES` instead of a misleading missing-statistics warning.

Set `SQL_GUNYU_POSTGRES_TEST_DSN` only for an explicitly disposable local/test database when running opt-in integration tests. The library never executes caller DML/DDL or recommendation SQL. Test harnesses alone create and remove disposable schemas and real calibration indexes.

PostgreSQL whole-query costs must be compared only when `provider`, complete `model_identity`, `scope`, and `unit` match. `SQL_GUNYU_POSTGRESQL_INTERNAL` and `POSTGRESQL_NATIVE_HYPOPG` are separate cost spaces; neither is actual execution time. See [PostgreSQL release notes](docs/postgresql_release.md) and the [cost-model reference](docs/postgresql_cost_model.md).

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
- `tables_analyzed`: physical relations as structured `{database, table}` values, preserving same-named tables across databases.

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
| `candidate_indexes` | Hypothetical indexes considered by whole-query search, including candidates that were not selected. |
| `candidate_outcome` | Always-present candidate-pipeline evidence whenever `what_if` is present. It records the final recommendation decision, funnel counts, search coverage, every candidate's terminal disposition, and relation/statistics evidence so DBAs can audit both recommendations and non-recommendations. |
| `rejected_suggestions` | Candidate indexes not retained in `selected_suggestions`. Each item carries a stable rejection `code`, localized `reason`, re-renderable `reason_ref`, and statistical `evidence` such as table rows, cardinality, and distinctness. These are Logical IR model conclusions, not MySQL execution-plan or measured-runtime results. |
| `constraint_changes` | Selected structured SQL index-hint removals. |
| `baseline_constraints` / `candidate_constraints` | Deterministic fingerprints of the two hint-constraint spaces; compare them only for equality. |
| `warnings` / `unsupported` | Conditions that reduce confidence and query structures the internal model cannot cover. |
| `trace` | Candidate search, plan, statistics, validation, and cache diagnostics when `EnableOptimizationTrace` is enabled. |

`candidate_outcome` is the canonical source for candidate decisions. The legacy convenience fields
`candidate_indexes`, `selected_suggestions`, `rejected_suggestions`, and
`used_suggested_indexes` are projections of the same decision data. Candidate evaluation summaries
identify co-candidates in the evaluated design; a combined design benefit must not be attributed to
one index in isolation. Full per-design traces remain opt-in to keep normal responses bounded.
Its `recommendation_threshold_percent` uses `(baseline/candidate - 1) * 100`, the policy's
modeled efficiency-gain metric; it is not the same value as `cost_reduction_percent`.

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
- `mysql.WithDefaultDatabase(database string)`: sets the Agent default database; `WithSchema` is a backward-compatible alias.
- `mysql.WithCharset(charset string)`: overrides the character set.
- `mysql.WithCollation(collation string)`: overrides the collation.
- `mysql.WithAgentConfig(config mysql.AgentConfig)`: supplies the complete immutable diagnostic,
  rule, and optimization configuration.
- `mysql.WithTableInfoCacheConfig(cfg *db.TableInfoCacheConfig)`: configures the process-wide layered
  table statistics cache.
- `mysql.WithOptimizationCacheConfig(cfg *cost.OptimizationCacheConfig)`: configures the process-wide
  what-if plan cache and optional persistence path.
- `mysql.WithRequestDatabase(database string)`: overrides the default database for unqualified physical relations in one request.
- `mysql.WithRequestLanguage(lang string)`: overrides the response language for one `Explain`,
  `Analyze`, or `AnalyzeStatic` call.

Rule selection keeps the default registry complete. Choose a subset with a rule set, not a partial registry:

- `mysql.WithBuiltinRuleSet("all"|"static"|"dynamic")`: Agent default named profile. `static` is AST-only; `dynamic` is EXPLAIN-backed; `all` is every implemented rule.
- `mysql.WithRequestBuiltinRuleSet(...)`: same profiles for one `Analyze` / `AnalyzeStatic` call.
- `mysql.WithRuleSet(*optimizer.RuleSet)` / `mysql.WithRequestRuleSet(...)`: pass `optimizer.BuiltinRuleSet` or a custom set.
- `mysql.WithRequestRuleFilter(optimizer.RuleFilter)`: expand a catalog filter for one request.

`agent.UseDatabase(ctx, database)` validates the database on a pinned connection and atomically
changes the default for later requests. Every connected request pins its own connection and runs
`USE` explicitly, so pooled session state is never used as an implicit default.

## Custom Rules and Thresholds

```go
config := mysql.DefaultAgentConfig()
config.RulePolicy.MaxSQLLength = 4096
config.RulePolicy.MaxWhereInItems = 50
config.RulePolicy.DisabledRules = map[string]bool{
	"sql_style.select_star": true, // Disable this rule.
}
config.RulePolicy.PriorityOverrides[optimizer.IssueFullTableScan] = 9
config.OptimizationConfig.MaxGlobalCandidates = 6
config.DiagnosticPolicy.Thresholds.LargeTableRows = 50_000
config.DiagnosticPolicy.Thresholds.LargeScanRows = 5_000
config.DiagnosticPolicy.Thresholds.LargeSortRows = 20_000
config.DiagnosticPolicy.Severity.Overrides["FULL_TABLE_SCAN"] = analysis.SeverityCritical

agent, err := mysql.NewAgent(ctx, dsn, mysql.WithAgentConfig(config))
```

Both database adapters use the same three-way responsibility split:

- `DiagnosticPolicy` owns only `LargeTableRows`, `LargeScanRows`, `LargeSortRows`, and final severity overrides.
- Dialect `RulePolicy` owns disabled rules, forbidden functions, rule-specific thresholds, and suggestion priority overrides.
- Dialect `OptimizationConfig` owns candidate generation, cost/benefit thresholds, search budgets, traces, and optional optimization providers.

The three row thresholds are inclusive lower bounds. A zero threshold is filled from
`DefaultDiagnosticPolicy` during Agent construction; a negative threshold or an override outside
severity `0..4` is rejected. Construction takes a defensive snapshot, so later caller mutations do
not affect that Agent or any request it handles. This is Agent-scoped configuration, not a
process-wide global. Overrides may use a stable issue type or rule name; type overrides win when
both match. Static AST-only rules do not infer table size—size-based escalation requires metadata,
EXPLAIN, or caller-provided runtime-plan evidence.

Agent construction resolves defaults, validates all three groups, deep-copies maps, slices, and
pointers, and freezes the snapshot before opening a database connection. Severity is processed as:
rule base level, metadata/EXPLAIN/runtime dynamic grading, merge/deduplication, then the final
`DiagnosticPolicy` override. This configuration API intentionally does not preserve the removed
per-policy Options or the former `OptimizeConfig`/`RuleConfig` layout.

- See [docs/mysql_sql_rules.md](docs/mysql_sql_rules.md) for the MySQL rule catalog and
  [docs/postgresql_sql_rules.md](docs/postgresql_sql_rules.md) for PostgreSQL rule status.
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
make ci-fast
make ci
make test-golden
make test-fixtures
make test-race
```

`make ci-fast` is the fast commit-time check. `make ci` adds race testing for
the full offline PR check. MySQL-backed regressions are opt-in and require
disposable schemas:

```bash
make mysql-init
make test-mysql         # minimal connected smoke
make test-mysql-matrix  # complete live audit and cost matrix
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
- MySQL index rejection reasons distinguish unavailable evaluation evidence from
  an unused index in a recorded design. Low distinctness is not itself a proven
  rejection cause, and combination results do not establish independent benefit.
  See [cost-driven index recommendation design and report attribution](docs/changes/cost-driven-index-recommendation/DESIGN.md).
- MySQL candidate admission no longer uses `MinColumnSelectivity` as a veto.
  The deprecated field remains parseable; the cost-improvement policy is unchanged.
  Independent, best-used, selected, and budget-limited evidence are separate;
  see [candidate admission and combination search](docs/changes/cost-driven-index-recommendation/IMPLEMENTATION.md#1-candidate-generation-and-bounded-search).
- MySQL access evaluation preserves complete OR restrictions, residual covering
  dependencies, and branch-local cache identity. A bounded scan alternative
  prevents a locally cheaper range from displacing useful JOIN-buffer access.
  These are offline semantic repairs, not whole-query or runtime qualification;
  see [semantic access evaluation](docs/changes/cost-driven-index-recommendation/IMPLEMENTATION.md#2-semantic-access-path-analysis).
- MySQL adds bounded JOIN/filter/payload candidates, compatible same-issue
  combinations, pair-seeded search, and merged source provenance. See
  [bounded candidate generation and combination search](docs/changes/cost-driven-index-recommendation/IMPLEMENTATION.md#1-candidate-generation-and-bounded-search).
  Whole-query qualification and real-engine validation remain separate work.

- MySQL separates recommendation work accounting from native-display
  calibration, includes standalone derived producers and UNION deduplication,
  and models scalar aggregation explicitly. See [whole-query work accounting](docs/changes/cost-driven-index-recommendation/IMPLEMENTATION.md#3-whole-query-work-cost-model).
  Thirteen authorized synthetic comparisons on disposable MySQL 8.0.36 cover
  twelve branch-aware passes and one native/model mismatch. Complementary
  indexes and the public generated-design pipeline have live evidence;
  numerical calibration and release qualification remain incomplete.
  See [qualification evidence](docs/changes/cost-driven-index-recommendation/VALIDATION.md).

### MySQL Agent lifecycle

MySQL `NewAgent` performs local validation only; an empty DSN supports offline
analysis. `Analyze` prepares static facts before lazy online initialization and
can return a useful partial result together with an error. Preserve that result
and inspect `Execution` before handling the error. The same result includes
collected traditional `Explain` rows, avoiding a second public Explain call.
Use `analysis.ExecutionStatus*` and `analysis.ReportStatus*` constants when
checking execution and report availability; issue IDs remain report-local.
Cancellation preserves completed Explain evidence as partial execution; static
fallbacks do not claim an online physical binding. Execution-only failures cannot
carry summary conclusions, including deferred translation references.
`AnalyzeStatic` remains network-free. PostgreSQL behavior is unchanged. See
[the API lifecycle contract](docs/api.md#mysql-lazy-agent-and-unified-execution).
