# SQL GunYu Public API

This document describes the public Go API and serializable JSON contract exposed
by `sql-gunyu`. The project is a Go library and does not provide an HTTP server
or routes. For that reason, the [OpenAPI file](openapi.yaml) defines only the
response models that already exist in the library, and its `paths` object is
empty. If a service layer exposes HTTP endpoints, it should reference these
schemas only after defining its own authentication, status codes, routes,
request envelopes, tenant boundaries, and error model.

## Compatibility

- Go: 1.22+
- Database: MySQL 5.6+; connected analysis uses `EXPLAIN FORMAT=JSON`, so
  MySQL 5.7/8.0+ is recommended
- Current adapter: `git.imgo.tv/ft/sql-gunyu/pkg/mysql`
- Default language: English; built-in English and Chinese messages are provided

The repository also exposes the engine-neutral `pkg/analysis` contract and the independent PostgreSQL 16/17 implementation in `pkg/postgresql`. The legacy MySQL adapter does not implement `analysis.Agent` in this release, so its existing Go and JSON contracts remain unchanged.

## PostgreSQL 16/17 Agent

```go
func postgresql.NewAnalysisAgent(
	ctx context.Context,
	dsn string,
	options ...postgresql.Option,
) (*postgresql.AnalysisAgent, error)
```

`postgresql.AnalysisAgent` implements `analysis.Agent`:

```go
type Agent interface {
	Engine() Engine
	ServerVersion() ServerVersion
	VersionProfile() VersionProfile
	Capabilities() []CapabilityStatus
	Analyze(context.Context, string, ...RequestOption) (*AnalyzeResult, error)
	AnalyzeStatic(context.Context, string, ...RequestOption) (*AnalyzeResult, error)
	Explain(context.Context, string, ...RequestOption) (*ExplainResult, error)
	Close()
}
```

An empty DSN supports `AnalyzeStatic`, `AnalyzeRuntimePlan`, and syntax-only `AnalyzeDDL`. Connected construction reads `server_version_num` and selects `postgresql/16/v1` or `postgresql/17/v1`; other majors fail with `UnsupportedServerVersion`. A PostgreSQL `$n` parameter reference fails before any database request with `UnsupportedParameterizedSQL`.

PostgreSQL request language overrides use `analysis.WithLanguage`. Agent options include `postgresql.WithLanguage`, `WithLocaleCatalog`, and `WithAgentConfig`. `AgentConfig.RulePolicy.ForbiddenFunctions` accepts PostgreSQL-normalized function names (including schema-qualified or quoted identifiers); the default list is empty and invalid names make Agent construction fail. `AgentConfig.OptimizationConfig.HypoPGMode` is disabled by default. Explicit sampling is not implemented and has no configuration switch: ordinary analysis always uses PostgreSQL-maintained catalog statistics and never reads user rows with `TABLESAMPLE`. The library detects an existing HypoPG extension but never installs it.

### PostgreSQL DDL review

```go
func (agent *AnalysisAgent) AnalyzeDDL(
    ctx context.Context,
    sql string,
    options ...analysis.RequestOption,
) (*analysis.AnalyzeResult, error)
```

This PostgreSQL-specific extension reviews exactly one DDL or governance statement. In addition to the original critical set, it accepts ordinary `CREATE TABLE`, `DROP INDEX` without `CONCURRENTLY`, `RENAME`, `GRANT`, `CLUSTER`, `SET` lock/statement timeout, `CREATE DOMAIN`, and ALTER TABLE warning actions such as ADD COLUMN, SET NOT NULL, ATTACH/DETACH PARTITION, SET TABLESPACE, ENABLE/FORCE RLS, and ADD CHECK/FOREIGN KEY. Query/DML analysis keeps its existing parser and EXPLAIN contract. Unsupported DDL and multiple statements return parser errors. An ALTER TABLE containing both supported actions and unhandled actions returns the supported findings with `PARTIAL` status and `UNKNOWN_AST_NODE` diagnostics. `COPY PROGRAM` findings never echo the command text.

`AnalyzeDDLBatch` reviews an ordered multi-statement migration script for transaction, CONCURRENTLY, enum-value, and RLS-policy sequencing, plus lock/statement timeout, nested BEGIN, and NOT VALID constraints without a later VALIDATE. It does not change the one-statement contract of `Analyze`, `AnalyzeStatic`, or `AnalyzeDDL`, and it never executes the script.

Without a connection, findings describe syntax-proven intent and identify missing catalog evidence. A connected agent adds request-local, read-only catalog evidence for object identities, constraint kinds, dependencies, and type conversion. If catalog enrichment fails, syntax-proven critical findings remain available with `PARTIAL` status and a `METADATA_UNAVAILABLE` warning (`stage: METADATA`, `feature: ddl_catalog`); cancellation and deadline errors still propagate. This is an additive diagnostic code for unavailable metadata, not a withheld-action warning.

`DROP DATABASE` only reports intent without looking up database objects. `IF EXISTS` does not suppress destructive-intent findings. Three-part database/schema/relation names are rejected by this DDL entry point to avoid resolving a different database's name against the current catalog. Dependencies are deduplicated by catalog object address; the report includes the total and up to five direct dependency descriptions. PK/UNIQUE/EXCLUSION dependencies include their backing index, while FK `conindid` is not treated as the FK's own index. DROP NOT NULL uses `attnotnull` evidence instead of whole-column dependencies. Transitive dependencies, external application references, and rewrite safety remain unproven.

The analyzer never executes or EXPLAINs the submitted DDL and never produces executable repair actions. English is the default; agent-level and request-level language selection also apply here.

`PG.DML_AFFECTED_ROWS_EXCEEDS` runs through the normal query registry with AST, bound catalog, and native EXPLAIN evidence. Its default threshold is strictly more than 1000 estimated input rows. The rule checks query-block-scoped UPDATE/DELETE targets, including data-modifying CTEs, and requires a uniquely matching native `ModifyTable`. The estimate comes from its direct input, not its RETURNING output or the sum of descendant scans. Unsupported target identity, ambiguous modification nodes, multiple modification inputs, and multi-source UPDATE FROM/DELETE USING degrade without a finding. Estimates do not measure affected rows, elapsed time, trigger effects, or lock duration. No DML is executed.

### PostgreSQL result and costs

`PG.NOT_IN_SUBQUERY_NULL_SEMANTICS` retains its existing AST-source diagnostic and nil suggestion action. Connected `Analyze` can suppress it using complete direct-column subquery provenance, exact bound catalog identities, and `attnotnull` for every output (including row-valued NOT IN). Correlated filters are supported; outer-scope output columns, set operations, outer joins, derived/CTE sources, grouping, expressions, and arbitrary CHECK/domain constraint inference remain unproven. Offline `AnalyzeStatic` does not borrow catalog state. Suppression does not prove left-hand non-nullability or authorize a `NOT EXISTS` rewrite.

`PG.WHERE_COLUMN_WITHOUT_INDEX` and `PG.COMPOSITE_INDEX_LEADING_COLUMN` are informational, `COMBINED`-source, diagnostic-only rules over exact bound catalog identities and direct WHERE predicates (positive comparisons, IN, BETWEEN, IS NULL). They do not require a Seq Scan or row-count threshold. INCLUDE columns are not search keys; live alternative search keys, uncertain expression/partial coverage and native index/bitmap access paths conservatively suppress findings. The leading-key rule also considers direct JOIN predicates for the same relation binding, keeping self-join aliases separate. Their current catalog scope excludes multiple query blocks, CTEs and set operations. No extra catalog queries or sampling are introduced. `PG.PREDICATE_EXPRESSION` keeps its existing Rule, Type, severity and suggestion ID; ordinary B-tree evidence enriches its description and changes Source to `COMBINED` without adding a duplicate Issue. Static analysis retains its original AST behavior. None of these diagnostics proves that an index is unusable or permits automatic rewrites/index DDL.

`PG.EXPRESSION_INDEX_CANDIDATE`, `PG.PARTIAL_INDEX_CANDIDATE`, and `PG.TRGM_LIKE_CANDIDATE` are separate informational `COMBINED` rules that can return reviewable index SQL actions. Their bounded scope is direct builtin `lower(text)` comparisons/ordering, WHERE AND-implied scalar `IS [NOT] NULL` with same-binding fixed-width equality keys, and leading-wildcard LIKE/ILIKE with useful trigrams. They require exact single-query-block ordinary-table identity, a matching sequential scan, and catalog/statistics proof. Expression/trigram facts trigger at most one additional read-only catalog query per analysis for function visibility/immutability, deterministic collations and accessible extension-owned opclasses; this proof is request-local, not cached. Missing proof leaves an explanation-only suggestion, while query failures retain metadata-stage errors. Partial candidates reuse existing statistics without additional sampling. DDL identifiers and fingerprints are structural and predicate-value-independent; actions are never executed. Generic expressions, business-value partial predicates and special-index cost/what-if remain unsupported; legacy raw expression/partial candidate fields remain non-actionable and provider capabilities are unchanged. See the rule document for all gates and exclusions.

`PG.LARGE_AGGREGATION` reports Hashed/Mixed strategy, input rows, output groups, width and estimated output payload as `info` when input reaches the Agent's `LargeScanRows` threshold or output payload reaches 64 MiB. Payload is not hash-state memory or measured latency. Proven runtime spill is owned by `PG.HASH_BATCH_SPILL` without a duplicate estimate warning. Other aggregate strategies are `warning` from `LargeScanRows` and escalate to `error` at `LargeTableRows`.

`analysis.AnalyzeResult` contains `engine`, `profile`, effective `capabilities`, semantic `issues`, `native_explain`, optional whole-query `what_if`, and structured `warnings`/`unsupported` diagnostics. `analysis.ExplainResult` returns only the stable native summary. PostgreSQL also exposes `NativeExplain` as its engine-specific full-plan extension; full native nodes are not part of the common contract.
Each `Suggestion` may carry an optional integer `priority`. Dialect `RulePolicy.PriorityOverrides` is applied after issue merging and deduplication; a stable issue-type key takes precedence over a rule-name key.

`analysis.AnalyzeResult.language` records the language used to materialize the
message text of that result. It is omitted for results produced before this
field existed.

#### Message references and offline re-rendering

Every message the PostgreSQL rule layer materializes is accompanied by a
`analysis.MessageRef` that persists the stable template ID, the language-neutral
template arguments, and the English fallback text:

| Field | Reference |
|---|---|
| `Issue.description` | `Issue.description_ref` |
| `Suggestion.summary` | `Suggestion.summary_ref` |
| `Suggestion.reason` | `Suggestion.reason_ref` |
| `Action.explanation` | `Action.explanation_ref` |

The reference fields use `omitempty`, so issues and suggestions that carry plain
text only serialize exactly as before. Artifacts written before `MessageRef`
existed still decode; their reference fields stay absent and their text is
preserved verbatim by a re-render.

A persisted result can therefore be switched to another language without
re-running parsing, metadata collection, or EXPLAIN:

```go
func (agent *AnalysisAgent) RenderResult(result *analysis.AnalyzeResult, lang string) *analysis.AnalyzeResult
func (agent *AnalysisAgent) RenderMessage(ref *analysis.MessageRef, lang string) string
```

`RenderResult` returns a copy with re-rendered text and `language` set to `lang`;
the input result, its issues, suggestions, and actions are treated as
concurrently readable shared data and are never mutated. Fields without a
reference keep their existing text. `RenderMessage` re-renders one reference and
falls back to the persisted `default` text when the template ID is unknown to the
current build or the language has no translation, so a stored artifact never
loses its message. Re-rendering is a pure in-memory operation: it performs no
database access and does not re-derive any rule conclusion.

The rule conclusions themselves remain language-neutral. Re-rendering only
refreshes the presentation text; it does not change rules, severities, index
designs, or suggested SQL.

PostgreSQL additionally exposes:

```go
func (agent *AnalysisAgent) AnalyzeRuntimePlan(
    ctx context.Context,
    raw []byte,
    serverVersion string,
    options ...analysis.RequestOption,
) (*analysis.AnalyzeResult, error)
```

This engine-specific method only decodes a caller-provided JSON EXPLAIN plan and runs applicable plan diagnostics. It never opens a connection or executes the represented SQL, including when the plan came from DML. Runtime-only rules require fields from a plan the caller already captured with `ANALYZE`; absent, partial, malformed optional fields degrade per rule. The ordinary `Analyze`, `Explain`, and `NativeExplain` paths continue to request EXPLAIN without `ANALYZE`.

Every PostgreSQL `what_if` declares:

- `scope`: `WHOLE_QUERY` for public benefit comparisons;
- `provider`: either `SQL_GUNYU_POSTGRESQL_INTERNAL` or `POSTGRESQL_NATIVE_HYPOPG`;
- `model_identity`: profile, version/provider revision, database/role/search-path/RLS/planner-setting/catalog-statistics digests, and unit;
- `baseline` and `candidates`: comparable only inside that exact identity.

The internal unit is `INTERNAL_COST_UNIT`; the HypoPG provider unit is `POSTGRESQL_NATIVE_COST`. They must never be compared or combined. Neither unit is execution time. The opt-in real-index canonical calibration requires internal candidate cost and PostgreSQL native EXPLAIN estimated total cost to differ by no more than 30%; unsupported shapes return `NOT_EVALUABLE_*` or lower confidence instead of being force-fit.
Low-confidence PostgreSQL cost estimates include a non-empty `reason`; unsafe
numeric arithmetic uses the distinct `NOT_EVALUABLE_OVERFLOW` diagnostic and
returns finite zero-valued public estimates rather than NaN or infinity.

### PostgreSQL safety and privileges

The ordinary library path parses SQL, reads `pg_catalog`, `pg_stats`, and supported extended-statistics metadata, and executes `EXPLAIN (FORMAT JSON, VERBOSE TRUE, SETTINGS TRUE, COSTS TRUE)` without `ANALYZE`. It never executes caller statements, recommendations, DDL, DML, `ANALYZE`, or `CREATE EXTENSION`.

Use a role with `CONNECT`, `USAGE` on analyzed schemas, `SELECT` on analyzed tables, read access to required catalog/statistics views, and enough additional privilege for PostgreSQL to plan the statement. If `pg_stats` is hidden because table `SELECT` privilege is absent, connected analysis returns `INSUFFICIENT_PRIVILEGES` rather than misclassifying the table as unanalyzed. HypoPG additionally requires an already-installed extension and `EXECUTE` on its verified extension-owned functions. `HypoPGPreferred` discards all native intermediate results and recomputes the internal baseline/candidates on failure. `HypoPGRequired` returns `PROVIDER_UNAVAILABLE`.

Missing statistics, a zero statistics target, a reached auto-analyze threshold, and partition-parent statistics that may lag child changes produce localized `PARTIAL` diagnostics with DBA guidance. The library does not run `ANALYZE`. When multiple value predicates target the same relation and no matching `pg_stats_ext` object exists, it reports that cross-column correlation is unknown; it does not execute `CREATE STATISTICS`. PostgreSQL extended-statistics objects are built-in persistent objects, are populated and refreshed by `ANALYZE`, and normally should not be dropped after one analysis.

The 15 query/join/aggregation review rules use the existing analysis entry points. `AnalyzeStatic` can emit `PG.MIXED_JOIN_SYNTAX` and `PG.DUPLICATE_OUTPUT_ALIAS`; the other 13 require bound catalog evidence, with `PG.FILTER_COLUMN_WITHOUT_USABLE_INDEX` and `PG.PARTITION_KEY_NOT_FILTERED` also requiring a native plan. No rule in this group emits an executable SQL action. Operator-sensitive proofs reuse the captured effective search path; missing or shadowable builtin resolution degrades conservatively. COUNT/SUM semantic checks require explicitly qualified `pg_catalog.count`/`pg_catalog.sum` and direct, bound inputs. Index uniqueness proof uses exact collation identity and catalog-proven default builtin opclasses, collected in the existing metadata query.

Additional warning rules cover window/LATERAL/CTE/DML, catalog index and partition governance, identifier and type review, and caller `EXPLAIN ANALYZE` patterns such as Seq Scan filters, Join Filter discards, temp I/O, and trigger time. `PG.PARTITION_FANOUT` uses estimated EXPLAIN and can fire from ordinary `Analyze`; the other runtime-field rules require `AnalyzeRuntimePlan`. None of these warnings emit executable SQL. See [individual scopes and validation](postgresql_sql_rules.md).

See [PostgreSQL release notes](postgresql_release.md), [cost model mapping](postgresql_cost_model.md), and [rule status](postgresql_sql_rules.md).

The public `Agent` entry points after the API naming cleanup are:

| Previous name | Current name | Description |
|---|---|---|
| `ExplainSQL` | `Explain` | Returns only normalized traditional EXPLAIN rows. |
| `Audit` | `Analyze` | Runs full connected database analysis. |
| `AnalyzeAST` | `AnalyzeStatic` | Runs static SQL analysis without database access. |

The previous names are no longer exposed by `Agent`. Callers should update their
integrations when upgrading.

## Agent Lifecycle

### Create an Agent

```go
func NewAgent(ctx context.Context, dsn string, opts ...Option) (*Agent, error)
```

`NewAgent` opens the MySQL connection, initializes the optimizer, metadata
cache, what-if plan cache, and agent-scoped localization catalog. The `dsn`
should identify an account that can read metadata and execute `EXPLAIN`. Include
a schema in the DSN or provide one with `WithSchema`.

```go
agent, err := mysql.NewAgent(ctx, dsn,
	mysql.WithSchema("app"),
	mysql.WithDefaultLanguage("zh"),
)
if err != nil {
	return err
}
defer agent.Close()
```

Library analysis paths only parse SQL, read metadata/statistics, and run
`EXPLAIN`. They never execute caller-supplied DML, caller-supplied DDL, or
generated recommendation SQL.

### Release Resources

```go
func (a *Agent) Close()
```

`Close` shuts down the optimization cache, table information cache, and database
connection. Call it when the `Agent` is no longer in use.

## Analysis Entry Points

### Explain

```go
func (a *Agent) Explain(
	ctx context.Context,
	sql string,
	opts ...RequestOption,
) (*SQLExplainResult, error)
```

`Explain` executes traditional `EXPLAIN` and returns normalized, localized row
data. It does not run audit rules and does not run what-if optimization. Its JSON
field names use camelCase:

```json
{
  "sql": "SELECT * FROM users WHERE id = 1",
  "explainRowHeaders": ["ID", "Select Type", "Table"],
  "explainRows": [
    {
      "id": 1,
      "selectType": {"rawValue": "SIMPLE", "toolTip": "...", "results": []},
      "tableName": "users",
      "partitions": "NULL",
      "accessType": {"rawValue": "const", "toolTip": "...", "results": []},
      "possibleKeys": ["PRIMARY"],
      "key": "PRIMARY",
      "keyLen": "8",
      "ref": ["const"],
      "rows": {"rawValue": 1, "toolTip": "", "results": []},
      "filtered": 100,
      "scalability": "O(1)",
      "extra": {"rawValue": "", "toolTip": "", "results": []}
    }
  ]
}
```

### Analyze

```go
func (a *Agent) Analyze(
	ctx context.Context,
	sql string,
	opts ...RequestOption,
) (*optimizer.OptimizeResult, error)
```

`Analyze` runs full connected analysis: it parses the SQL AST, reads read-only
metadata and statistics, executes native EXPLAIN, runs optimizer/audit rules, and
performs whole-query what-if comparison when modelable candidates exist.

`OptimizeResult` uses snake_case JSON fields:

| JSON field | Type | Meaning |
|---|---|---|
| `sql` | string | Original SQL statement. |
| `issues` | `Issue[]` | Stable semantic diagnostics and suggestions. |
| `native_explain` | `NativeExplainBaseline` | Current MySQL/MariaDB native plan facts; omitted when unavailable. |
| `what_if` | `WhatIfEvaluation` | Internal whole-query candidate comparison; omitted when unavailable. |
| `database` | string | Frozen request default database; explicitly qualified relations may use another database. |
| `status` | string | `COMPLETE`, `PARTIAL`, or `UNSUPPORTED`. |
| `tables_analyzed` | `RelationRef[]` | Physical relations as `{database, table}`; same table names in different databases remain distinct. |

Important constraints:

- `native_explain.query_cost` belongs to the database-native EXPLAIN cost space.
- `what_if.baseline.total_cost` and `what_if.candidate.total_cost` belong to the
  same `SQL_GUNYU_INTERNAL` cost space and may be compared with each other.
- Native costs and internal costs are not comparable by absolute value. Internal
  costs are not milliseconds or measured execution time.
- Always inspect `what_if.status` first. When the status starts with
  `NOT_EVALUABLE_`, zero values in `baseline`, `candidate`, and `change` have no
  business meaning.
- `confidence` is a 0..1 model-quality indicator, not the probability of a
  speedup. Read it together with `alignment`, `warnings`, and `unsupported`.
- Multiple `Suggestion.actions` under one suggestion are an AND relationship.
  Multiple suggestions under one issue are alternatives. The library never
  executes actions automatically.
- `severity` is serialized as an integer:
  0=INFO, 1=NOTICE, 2=WARNING, 3=ERROR, 4=CRITICAL.

Use these relative fields when presenting predicted benefit:

| Field | Calculation |
|---|---|
| `cost_ratio` | Candidate / baseline; below 1 means the candidate is cheaper in the internal model. |
| `cost_reduction_percent` | Percentage decrease in internal total cost. |
| `predicted_speedup_ratio` | Baseline / candidate; a model ratio only. |
| `rows_reduced_percent` | Percentage decrease in accumulated modeled row-processing work for the whole plan. |

The complete field list, enumerations, and required-field rules are defined by
the [OpenAPI data contract](openapi.yaml).

Use `mysql.ToAnalysisResult(result)` when an engine-neutral `analysis.AnalyzeResult`
is required. The adapter preserves MySQL database/table identity in
`RelationRef`, issues, suggestion targets, native accesses, and what-if model
identity.

### AnalyzeStatic

```go
func (a *Agent) AnalyzeStatic(
	ctx context.Context,
	sql string,
	opts ...RequestOption,
) (*optimizer.OptimizeResult, error)
```

`AnalyzeStatic` parses SQL text and runs only rules that can be proven from the
AST. It does not connect to the database, read metadata, or execute EXPLAIN. Its
result normally omits `native_explain` and `what_if`. Problems that depend on
indexes, data volume, selectivity, or the actual execution plan are not asserted
by this entry point.

The current implementation keeps the `ctx` parameter for symmetry with connected
entry points, but the synchronous parser does not consume it yet. Callers should
still pass their request context for forward compatibility.

## Request Options

```go
func WithRequestLanguage(lang string) RequestOption
func WithRequestDatabase(database string) RequestOption
func WithRequestRuleSet(rs *optimizer.RuleSet) RequestOption
func WithRequestRuleFilter(f optimizer.RuleFilter) RequestOption
func WithRequestBuiltinRuleSet(name string) RequestOption
```

`WithRequestBuiltinRuleSet(name)` selects a named builtin rule set for one
`Analyze` or `AnalyzeStatic` call. Common names are `all`, `static`, and
`dynamic`. `WithRequestRuleSet` and `WithRequestRuleFilter` remain available
for custom subsets. The default registry always contains every implemented
rule; these options only choose which rules run.

`WithRequestLanguage` applies to `Explain`, `Analyze`, and `AnalyzeStatic`. It
overrides the response language for a single call. When omitted, the agent
default language is used, then English.

`WithRequestDatabase` supplies the default database only for unqualified physical
relations in that request. SQL-qualified relations keep their own database. An
empty value does not clear the Agent default, and the last non-empty request
option wins.

## Agent Options

| Option | Purpose |
|---|---|
| `WithCharset(string)` | Overrides the charset; when unset, the schema default is used when available. |
| `WithCollation(string)` | Overrides the collation; when unset, the schema default is used when available. |
| `WithDefaultDatabase(string)` | Sets the mutable Agent default database; an empty value falls back to the DSN database during construction. |
| `WithSchema(string)` | Backward-compatible alias for `WithDefaultDatabase`. |
| `WithDefaultLanguage(string)` | Sets the default response language. |
| `WithLanguage(string)` | Deprecated compatibility alias for `WithDefaultLanguage`. |
| `WithTranslationFiles(...string)` | Loads agent-level translation files after the built-in common/mysql messages. |
| `WithLocaleCatalog(*sqlgunyu.Catalog)` | Injects and fully owns the agent localization catalog. |
| `WithAgentConfig(AgentConfig)` | Sets the immutable diagnostic, rule, and optimization configuration as one validated snapshot. |
| `WithRuleSet(*optimizer.RuleSet)` | Sets the Agent default rule whitelist. |
| `WithBuiltinRuleSet(string)` | Sets the Agent default to a named builtin profile such as `all`, `static`, or `dynamic`. |
| `WithTableInfoCacheConfig(*db.TableInfoCacheConfig)` | Configures the layered table metadata/statistics cache. |
| `WithOptimizationCacheConfig(*cost.OptimizationCacheConfig)` | Configures the shared what-if plan cache and optional persistence path. |

`analysis.DefaultDiagnosticPolicy()` defaults `LargeTableRows` to 10,000,
`LargeScanRows` to 1,000, and `LargeSortRows` to 10,000. These values are
inclusive lower bounds. Zero fields are resolved to their defaults during
MySQL or PostgreSQL Agent construction; negative values, blank override keys,
and severities outside `0..4` are rejected before connecting. The policy and
its override map are deep-copied and frozen for that Agent, so caller mutations
after construction cannot affect later requests. No package-level mutable
policy is used. A stable issue-type override takes precedence over a matching
rule-name override. Size-based escalation requires metadata, EXPLAIN, or
caller-provided runtime evidence; AST-only analysis does not invent row counts.

`AgentConfig` intentionally separates responsibilities: common
`analysis.DiagnosticPolicy` owns only the three row-evidence thresholds and final
severity overrides; dialect `RulePolicy` owns disabled rules, forbidden
functions, rule-specific thresholds, and priority overrides; dialect
`OptimizationConfig` owns optimization candidates, cost/benefit thresholds,
search limits, traces, and optional providers. Agent construction resolves
defaults, validates every group, deep-copies maps/slices/pointers, and freezes
the result before connecting. Severity processing is rule base level, dynamic
metadata/EXPLAIN/runtime grading, merge/deduplication, and finally
`DiagnosticPolicy` override. The former per-policy Options and overlapping
`OptimizeConfig`/`RuleConfig` APIs are intentionally unsupported.

When `WithOptimizationCacheConfig` sets `PersistencePath`, the agent reads and
writes cache files locally. The path should not point to an untrusted shared
location, and cached internal estimates are not a substitute for native database
EXPLAIN or real validation.

## Database Selection

```go
func (a *Agent) UseDatabase(ctx context.Context, database string) error
```

`UseDatabase` validates access with a safely quoted `USE` statement on one
pinned connection, then atomically changes the default for requests that start
after it succeeds. Every connected request still pins its own connection and
executes `USE sessionDatabase`; it never relies on pooled session residue.
Changing the default does not invalidate relation-keyed metadata caches.

A connected request without a default returns `ErrDatabaseRequired` when it has
an unqualified relation, multiple explicit databases, or no physical relation.
A single explicit database can supply only the session database; it does not
become the request default reported in the result.

## Cache Invalidation

```go
func (a *Agent) InvalidateTableInfoCache(schemaName, tableName string)
func (a *Agent) InvalidateTableCacheAll(schemaName, tableName string)
```

- `InvalidateTableInfoCache` removes sampled metadata for one table.
- `InvalidateTableCacheAll` removes every metadata cache layer for one table.

Callers should invalidate affected table cache entries after test setup or an
external process changes DDL or refreshes statistics. These methods do not
execute DDL.

## Error Handling and Concurrency

- Check returned errors before using returned results. Errors are not wrapped
  into JSON response bodies by the library.
- `ctx` controls cancellation and timeouts for database and metadata operations.
  Online services should set deadlines.
- `Agent` owns a connection pool and concurrent-safe shared caches and may be
  reused. Do not call `Close` while concurrent analysis calls are still running.
- Returned `Issue`, `Suggestion`, and what-if objects belong to the current
  request. Callers that store or mutate them across requests should copy them and
  use a versioned storage format.

## Swagger and OpenAPI Usage

The repository provides `docs/openapi.yaml` as an OpenAPI 3.0.3 components-only
data contract:

```bash
npx @redocly/cli lint docs/openapi.yaml
npx @openapitools/openapi-generator-cli generate \
  -i docs/openapi.yaml -g <target> -o <output>
```

Because `paths` is empty, Swagger UI can display schemas but cannot display
callable endpoints. If an upper-layer service defines HTTP routes, it can
reference the schemas from its own OpenAPI document:

```yaml
responses:
  '200':
    description: Analysis complete
    content:
      application/json:
        schema:
          $ref: './openapi.yaml#/components/schemas/OptimizeResult'
```

The upper-layer service must define request bodies, authentication, error
statuses, rate limits, timeouts, and DSN/schema tenant isolation itself. Those
concerns are outside the current Go library contract.
