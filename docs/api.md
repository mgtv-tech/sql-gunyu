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

The minimum supported MySQL version is 5.7.

### Lifecycle & Lazy Initialization

```go
func NewAgent(ctx context.Context, dsn string, opts ...Option) (*Agent, error)
func (a *Agent) Connect(ctx context.Context) error
```

- **DSN Rules**: Pass a standard MySQL DSN (e.g. `user:password@tcp(127.0.0.1:3306)/dbname?charset=utf8mb4`). Passing an empty string `dsn = ""` creates an offline Agent. The Agent enables driver time parsing for catalog timestamps, including when the DSN omits `parseTime` or sets it to `false`.
- **Lazy Connection**: `NewAgent` only validates configuration locally, deep-copies policies, and prepares the localization catalog. It **does not** establish database connections or send network probes during construction. Call `Connect(ctx)` to initialize and check the connection under a separate deadline. Online requests also initialize resources on demand.
- **Concurrency**: Concurrent first calls share a single initialization attempt with mutual exclusion, respecting individual request contexts.
- **Resource Release**: Call `agent.Close()` when the agent is no longer needed. `Close` is idempotent, rejects new requests, waits for in-flight requests, closes the connection pool, and drops in-memory metadata and plan caches. When `PersistencePath` is set, `Close` deletes that file instead of writing it. An initialization that never publishes the cache leaves an existing file in place.

### Analysis Entry Points (AnalyzeStatic, Analyze, Explain)

#### 1. AnalyzeStatic
```go
func (a *Agent) AnalyzeStatic(ctx context.Context, sql string, opts ...RequestOption) (*analysis.AnalyzeResult, error)
```
Parses SQL into an AST and evaluates enabled checks that can run offline. Examples include `SELECT *`, `WHERE col = NULL`, functions applied to filter columns, and missing `WHERE` clauses on `UPDATE` or `DELETE`. The call makes no network requests. Detecting missing indexes requires metadata, and diagnosing full table scans requires native `EXPLAIN`. Use connected `Analyze` for those checks.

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
| `WithTableInfoCacheConfig(cfg)` | Overrides two-tier table metadata caching. With no override, the raw sample limit per table is 20,000 rows across MySQL versions (bounded by `DefaultMaxSampledRows = 20000`). Passing `nil` disables the cache. |
| `WithOptimizationCacheConfig(cfg)`| Configures what-if plan caching. `PersistencePath` is loaded when the file exists; `Close` deletes it. |
| `WithRuleSet(rs)` | Sets an explicit whitelist of rules. |
| `WithBuiltinRuleSet(name)` | Selects a named preset rule profile (`"all"`, `"static"`, `"dynamic"`). |
| `WithLocaleCatalog(cat)` | Injects an external prebuilt localization catalog. |
| `WithTranslationFiles(files...)` | Appends custom TOML translation files to override default messages. |

### Sampled index cardinality

MySQL estimates distinct stored tuples for each full-width index prefix. Permuting the columns of that prefix preserves its sampled estimate. Rows with a missing key part supply no joint observation. A sampled SQL `NULL` counts as a key component. The joint estimate accounts for accepted marginal and subset estimates, which can themselves differ from the table population.

For up to six columns, reconciliation can inspect up to 57 multi-column projections. Wider prefixes use the direct estimate when its bounds rule out a larger subset estimate. Unresolved prefixes can use compatible catalog evidence or leave the cost model to use a shorter prefix. In `db.IndexStats.PrefixCardinalities`, a zero denotes an unavailable intermediate estimate and trailing unavailable entries may be omitted.

### Ordered probe observations

To replay a calibrated MySQL nested `EXISTS`, pass `cost.WithOrderedProbeProfile(ctx, profile)` as the context to `Agent.Analyze`. The caller collects the profile separately, using one immutable data set for the query, catalog and samples. Record `cost.OrderedProbeStatisticsIdentity(infos)` at capture time. A matching statistics fingerprint alone cannot prove that the underlying rows stayed the same.

`cost.OrderedProbeProfile` describes a variable-length linear chain of `len(Levels) >= 2` relation occurrences, local typed equalities, direct parent bindings, unique (possibly composite) outer order (`OuterKey []string`), intermediate traversal keys (`MiddleKey []string` or `Levels[i].OrderKey`), and row goal (`OFFSET + LIMIT`). Column names are normalized case-insensitively on attachment. Supply `Full` counts over all qualifying outer bindings and `Prefix` counts through the requested hit or exhaustion. For each binding, count intermediate rows in ascending key order and stop at the first matching leaf. Verify the physical intermediate-key order and the native column comparison semantics when collecting. Each count includes outer bindings, successful bindings, empty middle lookups (zero for 2-level chains), and all leaf lookups. Exact physical inner-lookup counts and optional `Build` counts apply to 2-level (`outer -> leaf`) and 3-level (`outer -> middle -> leaf`) chains; 4+ level chains retain observed outer population cardinality and prefix rank while falling back to modeled inner probe costs. Regular analysis continues to use its existing sampling budget. An incomplete or inapplicable observation falls back to existing estimates.

Optional `Build` counts describe an independent scan of the middle relation (2-level or 3-level chains only) with its local predicates and constants propagated through outer equality bindings. Include keys with no outer row. Supply eligible middle rows (`EligibleRows`), middle rows with a qualifying leaf (`MatchingRows`), all joined pairs (`JoinedRows`), and distinct complete middle-to-outer key tuples among those pairs (`DistinctKeys`). The planner can price one complete build followed by ordered membership lookups through the observed prefix. This estimate assumes an in-memory temporary key and requires compatible non-null integer bindings covering the outer primary key and a complete leaf equality lookup. Omitting `Build` retains standalone prefix support.

### Session Switching & Cache Invalidation

```go
func (a *Agent) UseDatabase(ctx context.Context, database string) error
func (a *Agent) InvalidateTableInfoCache(schemaName, tableName string)
func (a *Agent) InvalidateTableCacheAll(schemaName, tableName string)
```

- `UseDatabase` validates access using a safely quoted `USE` statement on a pinned connection before atomically updating the default database for subsequent requests.
- Call `InvalidateTableCacheAll` after external DDL executions or manual `ANALYZE TABLE` runs to prevent stale statistics in what-if evaluations.

### Covering Index Attribution & Candidate Combinations

- **Whole-Query Work Model (`whole-query-work-v4`)**: Optimization uses internal cost model revision `whole-query-work-v4` (`model_identity.revision`). Costs are relative and comparable only within the same cost space (`SQL_GUNYU_INTERNAL`).
- For ordered `EXISTS` with `LIMIT`, a comparison is unevaluable when missing order metadata on an existing index could change the selected access path.
- **Covering Index Projection**: Covering columns are projected as ordinary index keys in the physical order evaluated.
- **Multi-Index Proposals**: When a proposal includes multiple indexes, the quantified model benefit reflects the combined whole-query gain of the full action set. Gains cannot be added across individual indexes.

---

## PostgreSQL Adapter: pkg/postgresql

### Constructing the PostgreSQL Agent

`pkg/postgresql` provides an independent implementation for **PostgreSQL 16 and 17**:

```go
func NewAnalysisAgent(ctx context.Context, dsn string, options ...Option) (*AnalysisAgent, error)
```

- **Local constructor and lifecycle**: `NewAnalysisAgent` validates configuration and DSN syntax without network access. The first `Analyze`, `Explain`, or `NativeExplain` initializes the connection; `Connect(ctx)` explicitly initializes it when the caller needs version/capability information first. Concurrent initializers coalesce, cancelled waiters are independent, connection failures have bounded retry backoff, and `Close` rejects new work and waits for admitted requests.
- **Version Validation**: During connected initialization, `server_version_num` is probed. Only PostgreSQL 16.x and 17.x are supported; other versions fail with `UnsupportedServerVersion`.
- **CGO Requirement**: AST parsing relies on `github.com/pganalyze/pg_query_go/v6`, requiring CGO and a compatible C compiler at build time.
- **Non-Parameterized SQL**: Input SQL statements must be raw, non-parameterized SQL. Statements containing `$n` parameter markers fail immediately with `UnsupportedParameterizedSQL`.

`Analyze` and `AnalyzeStatic` return six-stage `Execution` records. Parse failures return a non-nil execution-only result with `ReportStatus=NOT_AVAILABLE`; online failures retain completed static findings, catalog snapshots and any collected native plan. Always inspect both the result and the error. Query AST checks run once and catalog-dependent checks continue with their declared evidence. DDL passed to these unified entry points is audited offline without acquiring a connection; the dedicated DDL methods below may augment it with read-only catalogs.

`WithRuleRegistry` installs an immutable custom diagnostic registry; custom rule implementations must support concurrent requests. Agent policies still apply, and the prepared continuation executes completed syntax checks only once.

PostgreSQL `WithBuiltinRuleSet` and `WithRequestBuiltinRuleSet` accept `all`, `static`, `dynamic`, and `plan` (an alias of `dynamic`). Metadata-dependent rules belong to `dynamic`. Explicit request selections override the Agent profile; disabled-rule policy still takes precedence.

`WithMetadataCacheConfig(*db.MetadataCacheConfig)` opts into bounded TTL/LRU reuse of catalog snapshots, including batched miss collection and same-request coalescing. Without that option, connected analysis continues to collect fresh catalog data.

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

The PostgreSQL Agent uses HypoPG as its sole what-if provider. It compares native `EXPLAIN` costs for the same SQL in one dedicated PostgreSQL session. `Plan Rows` on each side is a planner estimate.

The evaluation scenario references the candidates and actions submitted together. Each candidate links back to its evaluations. The candidate plan's alternative records the adopted action IDs in `used_action_ids` alongside their display names in `used_indexes`. This identifies the adopted design when index names coincide across schemas. An index design's identifier is opaque and includes its target schema, table, and index definition. Existing consumers should use the report references for joins and the index definition's name for display.

In a completed HypoPG comparison, `assessment.evaluations[].candidate.native_accesses` records the candidate's native relation and index access nodes. Each entry gives its `plan_path` (zero-based child positions from root `0`), `native_method`, and available `physical_relation` schema and name. A bitmap index node keeps its own path and can obtain relation evidence from its bitmap heap scan. `index_used` holds the native index name. A `HYPOTHETICAL` entry links to a submitted `action_id` in that evaluation. Its native name is session-local. A `PHYSICAL` entry is qualified by the observed relation and index name. An `UNRESOLVED` index entry retains the native name when its identity cannot be established. Repeated uses of an action have separate entries and contribute one ID to `used_action_ids`.

Each node's `target` includes the SQL reference and query block when source binding succeeds. `set_branch_query_block_id` identifies the enclosing SQL set branch when known, independently of the plan's child order. Otherwise `binding_reason` records `SOURCE_NOT_BOUND`, `AMBIGUOUS_SOURCE`, or `PLANNER_ALIAS_UNCERTAIN`. The latter covers aliases with a numeric suffix that could have been assigned by the planner. The observed label remains available in `relation_label`. Candidate `targets` describe the SQL evidence that generated the design. Native accesses describe where the planner used it. The new field is optional when reading reports produced before node evidence was available.

PostgreSQL expression diagnostics and generated index targets may include `predicate_sources`. Each entry records the original `query_block_id`, `clause` (`WHERE` or `JOIN_ON`), zero-based `clause_ordinal` in the statement's AST clause list, zero-based `branch_ordinal` in that clause's bounded disjunction of conjunctions, and the column operand's byte `location`. A conjunct shared by several branches has one entry for each branch. Negation or incomplete expansion supplies no branch claim. Candidate sources include only proven search-key operands, independently of native adoption; these ordinals are local to the original SQL and may change when it is reordered.

Both wrapped operands in a comparison retain their own diagnostics. An expression can absorb only its own native sequential-scan diagnostic, after catalog key and every operand's SQL/native occurrence are proven. A partial OR explanation keeps the scan. Preserved JOIN sides, already served same-key predicates, shadowed/ambiguous aliases and uncertain planner alias suffixes keep independent diagnostics. Native transformations that cannot be matched exactly remain uncoordinated.

A scenario for one index action sets `independent_evaluation` to true. The design's `final_decision.evaluation_id` points to that scenario, while `evaluation_ids` includes its independent and combined evaluations. Each scenario keeps its own evidence and `decision.reason_code`:

| Evaluation status | Reason code | Meaning |
| --- | --- | --- |
| `COMPLETE` | `HYPOPG_COST_REDUCED` | PostgreSQL adopted at least one submitted index and estimated a lower whole-query planner cost. |
| `COMPLETE` | `HYPOPG_INDEX_NOT_ADOPTED` | No submitted index could be attributed to the candidate plan. The measured costs remain available. |
| `COMPLETE` | `HYPOPG_COST_UNCHANGED`, `HYPOPG_COST_INCREASED` | At least one submitted index was adopted and the estimated cost was unchanged or higher. |
| `FAILED` | `HYPOPG_RENDER_FAILED`, `HYPOPG_CREATE_INDEX_FAILED`, `HYPOPG_CANDIDATE_EXPLAIN_FAILED`, `HYPOPG_CANDIDATE_TIMEOUT_OR_CANCELLED` | The scenario was attempted. It can retain the baseline, has no candidate plan or comparison, and records only successful hypothetical creations in `scenario.changes`. `scenario.action_ids` still identifies all intended actions. |

In a combined scenario, `used_action_ids` identifies which members were adopted. Its cost and decision apply to the whole query with those changes. PostgreSQL index recommendations remain advisory.

The report publishes at most one quantified pair with decision `HYPOPG_COMBINATION_BENEFIT`. Each member needs a completed independent comparison on the same baseline. The pair must have native plan access evidence for both submitted indexes, and its estimated whole-query cost must be strictly lower than the baseline and every completed, comparable single-design cost on that baseline. Among eligible pairs, lower cost wins and equal costs are resolved by evaluation ID. This policy uses the evaluated scenarios within the search budget.

The advice replaces the separate proposals for the two selected actions. Other designs retain their existing independent decisions and eligible advisory proposals. In the combined advice, `benefit.assessments` contains one `WHOLE_QUERY` assessment with basis `NATIVE_PLANNER`, attribution `EXACT_ACTION_SET`, and a `NATIVE_PLANNER_COST` metric in `POSTGRESQL_NATIVE_COST`. The recommendation and assessment reference the same evaluation. Its submitted and adopted action IDs match the advice's action set. The independent comparisons retain their own estimates and metrics. The two actions have execution availability `ADVISORY_ONLY`, and physical-index and runtime validation remain pending.

With HypoPG enabled, the Agent generates ordinary B-tree designs per bound table reference, including aliases in joins, self-joins, and subqueries. Each reference can produce a preferred design, a key-only variant without INCLUDE, one alternative equality-key order, and one alternative leading range key. The preferred range order uses catalog statistics and a stable column-name fallback, with precedence for a leading explicit ORDER BY range key. The planner evaluates both range orders against the original SQL, with each key's direction and NULL ordering preserved.

Identical physical designs share one candidate and one individual evaluation. The candidate's `targets` retain the source aliases and query blocks. Each index action targets the physical table. Ordinary B-tree layouts with the same set of key columns on that table are evaluated separately. CTEs, derived tables, and set operations use the existing candidate strategy.

The default search budget is eight individual designs and two eligible pairs. An individual design outside the budget remains in `assessment.candidates` with disposition `NOT_EVALUATED` and reason `SEARCH_INCOMPLETE`. A design the search could not reach after an interruption uses `HYPOPG_EVALUATION_INTERRUPTED`. Neither has an evaluation reference. An exhausted budget or a scenario failure can mark COST `PARTIAL` with `SEARCH_INCOMPLETE` or `HYPOPG_SCENARIO_FAILED`, respectively.

After a recoverable scenario error, the provider can continue from a savepoint in the same repeatable-read transaction. A timeout or cancellation stops further scenarios. Completed comparisons are retained only from a trusted snapshot after successful cleanup. Caller cancellation still returns a context error. If cleanup fails, both enabled modes discard the dedicated session, omit the HypoPG comparisons, and return a typed `PROVIDER_UNAVAILABLE` error with COST reason `HYPOPG_CLEANUP_FAILED`.

Set `AgentConfig.OptimizationConfig.HypoPGMode`:

- `HypoPGDisabled` (default) skips what-if evaluation and keeps diagnostics, the original native plan, and advisory candidates.
- `HypoPGPreferred` returns a partial report for scenario failures that leave trustworthy evidence. If HypoPG cannot run, for example when the extension is missing, the report records `NOT_EVALUABLE` with `HYPOPG_UNAVAILABLE` and retains the existing evidence.
- `HypoPGRequired` returns a typed `PROVIDER_UNAVAILABLE` error for provider or scenario failures, alongside the partial report and any native comparisons that passed cleanup.

Agent evaluations use `POSTGRESQL_NATIVE_HYPOPG` with unit `POSTGRESQL_NATIVE_COST`.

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

PostgreSQL `Analyze`, `AnalyzeStatic`, and `AnalyzeRuntimePlan` validate and
freeze request rule selection once. Explicit selection can name a parent rule
or its advice subrule; unknown or duplicate IDs fail. `DisabledRules` takes
precedence, including when advice is merged later. An explicit connected
selection must include `PG.INDEX_RECOMMENDATION` to run ordinary B-tree candidate
design and what-if evaluation; a nil list retains the default stage. Empty
selection or disabling that stage retains metadata/native evidence without
adding index candidates. This stage does not execute in static or supplied
runtime-plan analysis. PostgreSQL DDL entry points retain their separate DDL
rule policy; this request-selection contract does not cover them.

Set the existing `RequestOptions.RuleNames` field with a `RequestOption`:

```go
selectRules := func(request *analysis.RequestOptions) {
	request.RuleNames = []string{"PG.SELECT_STAR", "PG.INDEX_RECOMMENDATION"}
}
result, err := agent.Analyze(ctx, sqlText, selectRules)
```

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
config.OptimizationConfig.MaxGlobalCandidates = 8     // Maximum candidate indexes evaluated globally (default: 8)
config.OptimizationConfig.MaxNewIndexesPerTable = 3   // Maximum new indexes suggested per table (default: 3)
config.OptimizationConfig.MaxGlobalDesigns = 4096     // Maximum physical design combinations evaluated (default: 4096)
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
    "status": "COMPLETE",
    "issue_count": 1,
    "recommendation_count": 1,
    "conclusion": { "text": "The model estimates that a composite index on orders can avoid the full table scan." }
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

For PostgreSQL, caller cancellation reports `CANCELLED`, a caller context deadline
reports `DEADLINE_EXCEEDED`, and server SQLSTATE `57014` reports `QUERY_CANCELLED`.
The latter covers statement timeout and other server cancellation; the code alone
does not identify the source. SQLSTATE `42501` and unreadable planner statistics
report `INSUFFICIENT_PRIVILEGES` with a typed error and its wrapped cause.

Completed static checks and catalog structure survive a later failure. If catalog
collection fails after columns and indexes were read, only those completed facts
and the catalog row estimate are retained (`statistics.scope = ["ROW_ESTIMATE"]`);
unknown estimates remain unavailable. `db.CollectionError.BaseRelations()` returns
isolated copies of that incomplete snapshot; it is never cached as a successful
collection. Missing-statistics notices retain each relation and a controlled,
localized message even when native EXPLAIN subsequently fails. Native estimates
remain planner estimates, without custom fallback costs or user-row sampling.

The caller's context bounds the request; a configured server `statement_timeout`
bounds each statement. Neither setting introduces a new per-stage API budget.
HypoPG's existing single/pair count budgets remain independent. Interruption stops
later stages and candidate submissions. Completed comparisons survive only after
successful session cleanup; unattempted designs carry
`HYPOPG_EVALUATION_INTERRUPTED`. Always inspect the non-nil report returned alongside
an error. Analysis still uses EXPLAIN without ANALYZE and never executes caller DML.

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

MySQL reports `FIRST_MATCH_CONDITIONAL_PROBE_EVIDENCE_MISSING` when FirstMatch uses a driver with deferred ancestor bindings and the nonunique `ref` lookup uses an average or fallback fanout that lacks evidence for the distribution of the actual probe keys. The independent comparison remains available. A selected design with this limitation reports `ADVISE`, `QUALITATIVE`, and `ADVISORY_ONLY` and omits both executable and review-only index SQL.

When MySQL plans carry recorded operator cost intervals (`has_cost_interval`, `cost_lower`, `cost_upper`) or lookup-evidence flags (`loose_scan_uses_row_marginal`, `first_match_uses_unconditioned_fanout`), those fields are persisted on `ModelPlanEstimate` in JSON so report projection preserves publication gates across serialization. Cost-interval gating evaluates the worst-case efficiency improvement `(baseline_cost_lower / candidate_cost_upper - 1) * 100` against `recommendation_threshold_percent` and emits `MODEL_BENEFIT_INTERVAL_CROSSES_THRESHOLD` if the conservative gain falls below the threshold.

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

### PostgreSQL static namespaces and output binding

`postgresql.WithDefaultSchema` and `WithRequestDefaultSchema` declare a static namespace assumption for `AnalyzeStatic`. The optional `context.default_schema` is distinct from the connected `database`, participates in report identity, and never proves catalog existence. Empty request values preserve the last nonempty override or Agent default. Unqualified table names remain `NOT_COLLECTED`; CTE names are excluded. Connected analysis uses its actual session search path, ignores the Agent's static default, and rejects explicit request schema overrides.

`parser.RelationMetadata.Columns` supplies optional catalog column order to `Bind`. `BoundStatement.Outputs` preserves SELECT outputs by query block, including stars, nested derived sources, CTEs and explicit aggregate aliases. An aggregate output may be resolved without a physical-column identity. `Complete=false` preserves unknown/ambiguous output boundaries. `QueryBlockSQL` restores a complete SELECT from immutable native syntax with normalized formatting. Neither output lineage nor schema assumptions establish safe predicate pushdown.
