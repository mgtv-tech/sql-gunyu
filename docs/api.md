# SQL GunYu Public API Specification & Lifecycle Reference

This document describes the public Go API, configuration systems, lifecycle guarantees, and serializable JSON contract exposed by `sql-gunyu`.

`sql-gunyu` is distributed as a Go library and does not host an HTTP server or expose network routes. The [OpenAPI 3.0 specification](openapi.yaml) documents the reusable data models with an empty `paths` object. Services exposing HTTP or gRPC endpoints should reference these schemas while defining their own routing, authentication, multi-tenancy, rate limiting, and error envelopes.

---

## Table of Contents

- [Architecture & Core Principles](#architecture--core-principles)
- [The Common Contract: pkg/analysis.Agent](#the-common-contract-pkganalysisagent)
- [MySQL Adapter: pkg/mysql](#mysql-adapter-pkgmysql)
  - [Lifecycle & Lazy Initialization](#lifecycle--lazy-initialization)
  - [Analysis Entry Points (AnalyzeStatic, Analyze, Explain)](#analysis-entry-points-analyzestatic-analyze-explain)
  - [Agent Options](#agent-options)
  - [Session Switching & Cache Invalidation](#session-switching--cache-invalidation)
  - [Covering Index Attribution & Candidate Combinations](#covering-index-attribution--candidate-combinations)
- [PostgreSQL Adapter: pkg/postgresql](#postgresql-adapter-pkgpostgresql)
  - [Constructing the PostgreSQL Agent](#constructing-the-postgresql-agent)
  - [PostgreSQL Governance Extensions (AnalyzeDDL, AnalyzeDDLBatch, AnalyzeRuntimePlan)](#postgresql-governance-extensions-analyzeddl-analyzeddlbatch-analyzeruntimeplan)
  - [HypoPG & Cost Space Isolation](#hypopg--cost-space-isolation)
  - [Security, Privileges, and Safety Boundaries](#security-privileges-and-safety-boundaries)
- [Request Options](#request-options)
- [Three-Tier Configuration Model (AgentConfig)](#three-tier-configuration-model-agentconfig)
  - [1. Diagnostic Policy (analysis.DiagnosticPolicy)](#1-diagnostic-policy-analysisdiagnosticpolicy)
  - [2. Dialect Rule Policy (RulePolicy)](#2-dialect-rule-policy-rulepolicy)
  - [3. Optimization & Cost Config (OptimizationConfig)](#3-optimization--cost-config-optimizationconfig)
- [Analysis Report Data Model (analysis/v2)](#analysis-report-data-model-analysisv2)
  - [Execution Report & Staged Status](#execution-report--staged-status)
  - [Issues & Severity Grading](#issues--severity-grading)
  - [Recommendations & Executable SQL](#recommendations--executable-sql)
  - [Assessment & Model Cost Comparisons](#assessment--model-cost-comparisons)
  - [Tabular EXPLAIN Evidence](#tabular-explain-evidence)
- [Localization & Offline In-Memory Re-rendering](#localization--offline-in-memory-re-rendering)
- [Production Best Practices & Concurrency](#production-best-practices--concurrency)
  - [Inspect Result Before Error Principle](#inspect-result-before-error-principle)
  - [Thread Safety & Long-Lived Agent Reuse](#thread-safety--long-lived-agent-reuse)
  - [Database Safety Constraints](#database-safety-constraints)
  - [Numeric Precision & Storage Roundoff Budget (ULP)](#numeric-precision--storage-roundoff-budget-ulp)

---

## Architecture & Core Principles

`sql-gunyu` follows a layered, decoupled architecture:

```text
Analysis Agent Entrypoint
   │
   ├── Parser / Binder       ──> AST transformation, identifier resolution, query block isolation
   ├── Static AST Rules      ──> Pure offline anti-pattern detection (no DB connection)
   ├── Native EXPLAIN        ──> Read-only plan capture without ANALYZE
   ├── Metadata & Statistics ──> Read-only catalog schemas, index definitions, and cardinalities
   ├── Dynamic Rules         ──> Plan- and metadata-enriched diagnostics
   └── Cost / What-If Model  ──> Candidate generation, virtual index evaluation, whole-query comparison
```

### Core Principles

1. **Absolute Database Safety**: Standard analysis paths only parse SQL, read metadata, and execute read-only `EXPLAIN` without `ANALYZE`. The library never executes caller DML/DDL or automatically applies recommended optimization SQL.
2. **Offline-First**: Providing an empty DSN constructs a pure offline agent requiring zero network I/O and zero database dependencies, running AST static analysis in sub-millisecond time.
3. **Unified Engine Contract**: Both MySQL and PostgreSQL engines implement the `pkg/analysis.Agent` interface and return self-contained reports conforming to the versioned `analysis/v2` schema.
4. **Staged Execution & Partial Retention**: Analysis runs through six ordered stages: `PARSE`, `STATIC_RULES`, `METADATA`, `NATIVE_EXPLAIN`, `DYNAMIC_RULES`, and `COST`. If an online stage fails (e.g. database connection timeout or insufficient privileges), completed offline static facts and collected native plans are preserved.
5. **Zero-IO Offline Re-rendering**: All report messages retain template references (`MessageRef`), allowing callers to switch languages in memory without re-running AST parsing or database queries.

---

## The Common Contract: pkg/analysis.Agent

The engine-neutral contract is defined in `pkg/analysis`:

```go
package analysis

import "context"

// Agent is the common lifecycle and analysis contract implemented by engines.
type Agent interface {
	// Engine returns the database engine identifier (EngineMySQL or EnginePostgreSQL).
	Engine() Engine

	// ServerVersion returns the observed database version, or unknown for offline agents.
	ServerVersion() ServerVersion

	// VersionProfile identifies the server generation and cost model profile.
	VersionProfile() VersionProfile

	// Capabilities returns the supported capability statuses for this instance.
	Capabilities() []CapabilityStatus

	// Explain executes traditional EXPLAIN and returns normalized tabular rows.
	Explain(ctx context.Context, sql string, opts ...RequestOption) (*ExplainResult, error)

	// Analyze executes comprehensive analysis (static rules, native plan, dynamic rules, cost model).
	Analyze(ctx context.Context, sql string, opts ...RequestOption) (*AnalyzeResult, error)

	// AnalyzeStatic performs pure AST static analysis without database access.
	AnalyzeStatic(ctx context.Context, sql string, opts ...RequestOption) (*AnalyzeResult, error)

	// InvalidateTableInfoCache evicts sampled statistics for a given table.
	InvalidateTableInfoCache(schemaName, tableName string)

	// InvalidateTableCacheAll evicts all metadata cache layers for a given table.
	InvalidateTableCacheAll(schemaName, tableName string)

	// Close gracefully releases connections and internal caches.
	Close()
}
```

---

## MySQL Adapter: pkg/mysql

### Lifecycle & Lazy Initialization

```go
func NewAgent(ctx context.Context, dsn string, opts ...Option) (*Agent, error)
```

- **DSN Rules**: Pass a standard MySQL DSN (e.g. `user:password@tcp(127.0.0.1:3306)/dbname?charset=utf8mb4`). Passing an empty string `dsn = ""` creates an offline Agent.
- **Lazy Connection**: `NewAgent` only validates configuration locally, deep-copies policies, and prepares the localization catalog. It **does not** establish database connections or send network probes during construction. Online resources are acquired lazily on the first call to `Analyze` or `Explain`.
- **Concurrency**: Concurrent first calls share a single initialization attempt with mutual exclusion, respecting individual request contexts.
- **Resource Release**: Call `agent.Close()` when the agent is no longer needed. `Close` is idempotent, rejects new requests, waits for in-flight requests, closes the connection pool, and drops in-memory metadata and plan caches. When `PersistencePath` is set, `Close` deletes that file instead of writing it. An initialization that never publishes the cache leaves an existing file in place.

### Analysis Entry Points (AnalyzeStatic, Analyze, Explain)

#### 1. AnalyzeStatic
```go
func (a *Agent) AnalyzeStatic(ctx context.Context, sql string, opts ...RequestOption) (*analysis.AnalyzeResult, error)
```
Parses SQL into an AST and evaluates static rules (`RequiresAST`). Identifies anti-patterns such as `SELECT *`, unindexed predicates, `WHERE col = NULL`, functions wrapping filter columns, and missing `WHERE` on `UPDATE`/`DELETE`. Zero network I/O, sub-millisecond execution.

#### 2. Analyze
```go
func (a *Agent) Analyze(ctx context.Context, sql string, opts ...RequestOption) (*analysis.AnalyzeResult, error)
```
Executes the full pipeline:
1. AST parsing and static rule checks.
2. Lazy connection acquisition and session setup with `USE <database>` on a pinned connection.
3. Collection of `EXPLAIN FORMAT=TRADITIONAL` and `EXPLAIN FORMAT=JSON` (collected at most once per request).
4. Metadata loading (table schema, column data types, existing indexes, cardinalities).
5. Dynamic rule checks (full-table scans, filesort, temporary tables, join types).
6. Whole-query cost-driven what-if optimization (candidate index generation, virtual index evaluation, relative cost reduction calculations).

#### 3. Explain
```go
func (a *Agent) Explain(ctx context.Context, sql string, opts ...RequestOption) (*analysis.ExplainResult, error)
```
Executes standard `EXPLAIN` and formats the output into normalized tabular rows with localized column headers, access type tooltips, and scalability assessments. Does not run audit rules or what-if optimization.

### Agent Options

| Option | Description |
|---|---|
| `WithDefaultLanguage(lang)` | Sets the default language (`"en"`, `"zh"`). |
| `WithDefaultDatabase(name)` | Sets the default database for unqualified table names (alias: `WithSchema`). |
| `WithCharset(charset)` | Overrides the character set. |
| `WithCollation(collation)` | Overrides the collation. |
| `WithAgentConfig(config)` | Sets the immutable diagnostic, rule, and optimization policies. |
| `WithResolvedAgentConfig(config)`| Applies a pre-validated configuration snapshot. |
| `WithTableInfoCacheConfig(cfg)` | Configures two-tier (Base/Sample) table metadata caching. |
| `WithOptimizationCacheConfig(cfg)`| Configures what-if plan caching. `PersistencePath` is loaded when the file exists; `Close` deletes it. |
| `WithRuleSet(rs)` | Sets an explicit whitelist of rules. |
| `WithBuiltinRuleSet(name)` | Selects a named preset rule profile (`"all"`, `"static"`, `"dynamic"`). |
| `WithLocaleCatalog(cat)` | Injects an external prebuilt localization catalog. |
| `WithTranslationFiles(files...)` | Appends custom TOML translation files to override default messages. |

### Session Switching & Cache Invalidation

```go
func (a *Agent) UseDatabase(ctx context.Context, database string) error
func (a *Agent) InvalidateTableInfoCache(schemaName, tableName string)
func (a *Agent) InvalidateTableCacheAll(schemaName, tableName string)
```

- `UseDatabase` validates access using a safely quoted `USE` statement on a pinned connection before atomically updating the default database for subsequent requests.
- Call `InvalidateTableCacheAll` after external DDL executions or manual `ANALYZE TABLE` runs to prevent stale statistics in what-if evaluations.

### Covering Index Attribution & Candidate Combinations

- **Whole-Query Work Model (`whole-query-work-v2`)**: Optimization uses internal cost model revision `whole-query-work-v2` (`model_identity.revision`). Costs are relative and comparable only within the same cost space (`SQL_GUNYU_INTERNAL`).
- **Covering Index Projection**: Covering columns are projected as ordinary index keys in the physical order evaluated.
- **Multi-Index Proposals**: When a proposal includes multiple indexes, the quantified model benefit reflects the combined whole-query gain of the full action set. Gains cannot be added across individual indexes.

---

## PostgreSQL Adapter: pkg/postgresql

### Constructing the PostgreSQL Agent

`pkg/postgresql` provides an independent implementation for **PostgreSQL 16 and 17**:

```go
func NewAnalysisAgent(ctx context.Context, dsn string, options ...Option) (*AnalysisAgent, error)
```

- **Version Validation**: During connected initialization, `server_version_num` is probed. Only PostgreSQL 16.x and 17.x are supported; other versions fail with `UnsupportedServerVersion`.
- **CGO Requirement**: AST parsing relies on `github.com/pganalyze/pg_query_go/v6`, requiring CGO and a compatible C compiler at build time.
- **Non-Parameterized SQL**: Input SQL statements must be raw, non-parameterized SQL. Statements containing `$n` parameter markers fail immediately with `UnsupportedParameterizedSQL`.

### PostgreSQL Governance Extensions (AnalyzeDDL, AnalyzeDDLBatch, AnalyzeRuntimePlan)

#### 1. DDL Single-Statement Review (AnalyzeDDL)
```go
func (agent *AnalysisAgent) AnalyzeDDL(ctx context.Context, sql string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, error)
```
Analyzes a single DDL or governance statement (`CREATE TABLE`, `ALTER TABLE`, `DROP INDEX`, `TRUNCATE`, `VACUUM FULL`, `CLUSTER`, `GRANT`, `SET lock_timeout`, etc.). Connects to read-only catalogs to inspect object dependencies, constraints, partition keys, and concurrent locking risks without executing the DDL.

#### 2. DDL Migration Script Batch Review (AnalyzeDDLBatch)
```go
func (agent *AnalysisAgent) AnalyzeDDLBatch(ctx context.Context, sql string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, error)
```
Reviews ordered multi-statement migration scripts for transaction wrappers (`BEGIN ... COMMIT`), `CREATE INDEX CONCURRENTLY` rules, enum addition sequencing, `NOT VALID` constraint deferrals, and lock timeouts.

#### 3. Offline Runtime Plan Audit (AnalyzeRuntimePlan)
```go
func (agent *AnalysisAgent) AnalyzeRuntimePlan(ctx context.Context, raw []byte, serverVersion string, options ...analysis.RequestOption) (*analysis.AnalyzeResult, error)
```
Pure offline diagnosis of raw JSON execution plans already collected via `EXPLAIN (ANALYZE, FORMAT JSON)`. Identifies Hash Batch spills, cardinality estimation drift, filter discard rates, and trigger overhead without database access.

### HypoPG & Cost Space Isolation

The PostgreSQL Agent uses HypoPG for what-if evaluation. It compares native
`EXPLAIN` costs for the same SQL in a dedicated PostgreSQL session.

The evaluation scenario references the candidates and actions submitted together. Each candidate links back to its evaluations. The candidate plan's alternative records the adopted action IDs in `used_action_ids` alongside their display names in `used_indexes`. This identifies the adopted design when index names coincide across schemas. An index design's identifier is opaque and includes its target schema, table, and index definition. Existing consumers should use the report references for joins and the index definition's name for display.

Set `AgentConfig.OptimizationConfig.HypoPGMode`:

- `HypoPGDisabled` (default) skips what-if and preserves diagnostics, the native plan and advisory candidates.
- `HypoPGPreferred` returns `NOT_EVALUABLE` with `HYPOPG_UNAVAILABLE` when HypoPG fails. The report keeps the analysis evidence already collected.
- `HypoPGRequired` returns `PROVIDER_UNAVAILABLE` when HypoPG fails.

Evaluations use `POSTGRESQL_NATIVE_HYPOPG` with unit `POSTGRESQL_NATIVE_COST`.

### Security, Privileges, and Safety Boundaries

- Regular query analysis runs `EXPLAIN (FORMAT JSON, VERBOSE TRUE, SETTINGS TRUE, COSTS TRUE)` strictly **without `ANALYZE`**.
- Requires `USAGE` on analyzed schemas, `SELECT` on analyzed tables, and read access to `pg_catalog` and `pg_stats`. If table privileges are missing, `INSUFFICIENT_PRIVILEGES` is returned.
- Dedicated disposable database integration testing uses `SQL_GUNYU_POSTGRES_TEST_DSN`.

---

## Request Options

Per-request options can be passed to `Analyze`, `AnalyzeStatic`, or `Explain`:

```go
analysis.WithLanguage(lang string)          // Overrides response language ("en", "zh")
analysis.WithDatabase(database string)      // Sets default database for unqualified relations
analysis.WithOptimizationTrace(enabled bool)// Enables detailed candidate search tracing
analysis.WithDiagnosticDetails(enabled bool)// Includes additional diagnostic evidence
analysis.WithExecutableRewrites(enabled bool) // Permits output of safe executable rewrites (default false)
```

MySQL-specific aliases in `pkg/mysql`:
- `mysql.WithRequestLanguage(lang)`
- `mysql.WithRequestDatabase(database)`
- `mysql.WithRequestBuiltinRuleSet(name)`
- `mysql.WithRequestRuleSet(rs)`

---

## Three-Tier Configuration Model (AgentConfig)

`AgentConfig` cleanly separates operational boundaries into three immutable policies:

```go
config := mysql.DefaultAgentConfig()
// or postgresql.DefaultAgentConfig()
```

### 1. Diagnostic Policy (analysis.DiagnosticPolicy)

Manages row-evidence thresholds and final severity overrides. AST-only rules cannot infer row counts; thresholds take effect only with metadata or plan evidence:

```go
config.DiagnosticPolicy.Thresholds.LargeTableRows = 100_000 // Large table threshold (default 10,000)
config.DiagnosticPolicy.Thresholds.LargeScanRows = 10_000   // Large scan threshold (default 1,000)
config.DiagnosticPolicy.Thresholds.LargeSortRows = 20_000   // Large sort threshold (default 10,000)

// Final severity override (Issue Type takes precedence over Rule Name)
config.DiagnosticPolicy.Severity.Overrides["FULL_TABLE_SCAN"] = analysis.SeverityCritical
```

### 2. Dialect Rule Policy (RulePolicy)

Controls rule execution, forbidden functions, and syntax limits:

```go
config.RulePolicy.DisabledRules = map[string]bool{"sql_style.select_star": true}
config.RulePolicy.ForbiddenFunctions = []string{"sleep", "benchmark"}
config.RulePolicy.MaxSQLLength = 4096
config.RulePolicy.MaxWhereInItems = 50
```

### 3. Optimization & Cost Config (OptimizationConfig)

Controls whole-query what-if candidate search budgets and recommendation thresholds:

```go
config.OptimizationConfig.MaxGlobalCandidates = 6
config.OptimizationConfig.MaxCandidatesPerTable = 3
config.OptimizationConfig.SearchBudget = 100
config.OptimizationConfig.MinImprovementPercent = 10.0 // Minimum 10% model cost improvement required
config.OptimizationConfig.EnableOptimizationTrace = false
```

---

## Analysis Report Data Model (analysis/v2)

The returned `*analysis.AnalyzeResult` conforms to the `analysis/v2` schema:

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
    "status": "COMPLETED",
    "issue_count": 1,
    "recommendation_count": 1,
    "conclusion": { "text": "Add a composite index on orders to eliminate full table scan." }
  },
  "issues": [ ... ],
  "recommendations": [ ... ],
  "assessment": { ... },
  "explain": { ... }
}
```

### Execution Report & Staged Status

- `result.Execution.Status`: `COMPLETED`, `PARTIAL`, or `FAILED`.
- `result.Execution.ReportStatus`: `AVAILABLE`, `NOT_AVAILABLE`, or `INVALID`.
- `result.Execution.Stages`: 6 ordered stages (`PARSE`, `STATIC_RULES`, `METADATA`, `NATIVE_EXPLAIN`, `DYNAMIC_RULES`, `COST`). Each stage records its status (`COMPLETED`, `PARTIAL`, `FAILED`, `SKIPPED`, `NOT_APPLICABLE`) and stable reason codes.

### Issues & Severity Grading

- `issue.Code`: Stable machine-readable code (e.g. `FULL_TABLE_SCAN`, `WHERE_COMPARE_NULL`).
- `issue.Severity`:
  - `0` / `SeverityInfo`
  - `1` / `SeverityNotice`
  - `2` / `SeverityWarning`
  - `3` / `SeverityError`
  - `4` / `SeverityCritical`
- `issue.Title.Text` & `issue.Description.Text`: Localized presentation strings.
- `issue.Targets`: Relation, alias, and query block bindings.

### Recommendations & Executable SQL

- `rec.Title.Text`: Proposal summary.
- `rec.Actions`: Recommended actions:
  - `action.Kind`: `INDEX`, `REWRITE`, or `OPERATIONAL`.
  - `action.Execution.Availability`: `AVAILABLE` or `ADVISORY_ONLY`.
  - `action.Execution.SQL`: Formatted SQL (e.g. `CREATE INDEX idx_a_b ON t (a, b)`).

### Assessment & Model Cost Comparisons

- `result.Assessment.Evaluations`: Contains baseline vs. candidate comparisons under the unified model:
  - `comparison.cost.model_cost_reduction_percent`: Relative cost reduction (e.g. 84.5%).
  - `comparison.cost.estimated_rows_reduction_percent`: Reduction in modeled rows examined.
  - `comparison.plan_changes`: Observed access path transitions (e.g. `ALL -> ref`).

### Tabular EXPLAIN Evidence

- `result.Explain`: Standardized traditional EXPLAIN rows (`Explain.Rows`) with headers (`Explain.Headers`). Eliminates the need for callers to issue a separate `Explain()` query.

---

## Localization & Offline In-Memory Re-rendering

All generated issue messages, suggestion summaries, and conclusions retain a structured `MessageRef` with stable template IDs and parameters:

```go
// Re-renders an existing result from English to Chinese in memory
// Zero database access, zero AST parsing, pure in-memory transformation
zhResult := agent.RenderResult(enResult, "zh")
```

`RenderResult` produces an isolated deep copy without mutating the original result.

---

## Production Best Practices & Concurrency

### Inspect Result Before Error Principle

Always **inspect `result` before evaluating `err`**:

```go
result, err := agent.Analyze(ctx, sql)
if result != nil && result.Execution != nil {
    // If connection setup or JSON EXPLAIN fails, completed static AST audit
    // facts remain fully preserved in result.Issues!
    if result.Execution.ReportStatus == analysis.ReportStatusAvailable {
        handleIssues(result.Issues)
    }
}
if err != nil {
    log.Printf("Analysis incomplete: %v", err)
}
```

### Thread Safety & Long-Lived Agent Reuse

- `Agent` instances are fully thread-safe and manage concurrent internal caches. Reuse a long-lived `Agent` across requests rather than creating one per request.
- Pass a request-scoped `context.Context` with an explicit timeout to every analysis call.
- Never call `agent.Close()` while requests are actively executing.

### Database Safety Constraints

1. **Read-Only Guarantees**: Ordinary library paths never execute caller DML/DDL, never run `EXPLAIN ANALYZE`, and never apply recommended indexes.
2. **Test Isolation**: Unit tests run offline. Integration tests must use disposable test schemas (`SQL_GUNYU_POSTGRES_TEST_DSN`).

### Numeric Precision & Storage Roundoff Budget (ULP)

Floating-point change validations (`absolute_change = candidate - baseline`) provide an IEEE 754 binary64 storage-roundoff budget of **four inward ULPs** at the larger operand magnitude. This prevents false validation rejections caused by floating-point JSON serialization in multi-language microservice environments.
