# Rule Policy & Configuration Guide

`sql-gunyu` provides a fine-grained configuration model allowing developers and DBAs to customize rule enablement, alert thresholds, severity overrides, and output languages according to their specific application requirements.

---

## 1. Core Configuration Object Structure

The analysis engine controls rule behavior primarily through two core policy objects:

- **`RulePolicy`** controls rule enablement, limits such as the maximum IN list length, forbidden functions, and advisory priorities.
- **`DiagnosticPolicy`** controls row-count thresholds such as `LargeTableRows` and final severity overrides for the Agent.

---

## 2. MySQL Rule Policy Configuration (`mysql.AgentConfig.RulePolicy`)

Start with `mysql.DefaultAgentConfig()`, then pass the updated configuration to `mysql.NewAgent` through `mysql.WithResolvedAgentConfig`.

```go
config := mysql.DefaultAgentConfig()

// 1. Adjust inspection thresholds
config.RulePolicy.MaxWhereInItems = 50           // Maximum 50 items in IN list (default: 20)
config.RulePolicy.MaxLimitCount = 5000           // Maximum 5000 rows for LIMIT (default: 10000)
config.RulePolicy.LargeOffsetWarnThreshold = 20000 // OFFSET > 20000 triggers Warning
config.RulePolicy.LargeOffsetErrorThreshold = 100000 // OFFSET > 100000 triggers Error
config.RulePolicy.MaxJoinTables = 4              // Maximum 4 joined tables allowed (default: 3)
config.RulePolicy.MaxSQLLength = 4096            // Maximum SQL text length in bytes (default: 2048)

// 2. Configure forbidden function blacklist (all lowercase)
config.RulePolicy.ForbiddenFunctions = []string{
    "sleep", "benchmark", "get_lock", "release_lock",
}

// 3. Disable specific rules (blacklist)
config.RulePolicy.DisabledRules["sql_style.select_star"] = true
config.RulePolicy.DisabledRules["sql_style.limit_no_use_offset"] = true

// 4. Override severity for a specific IssueType (escalate or downgrade)
config.DiagnosticPolicy.Severity.Overrides["FULL_TABLE_SCAN"] = analysis.SeverityCritical

agent, err := mysql.NewAgent(ctx, dsn, mysql.WithResolvedAgentConfig(config))
```

### MySQL Complete Parameter Reference

| Parameter (`RulePolicy` field) | Data Type | Default | Description |
|---|:---:|:---:|---|
| `MaxWhereInItems` | `int` | `20` | `where_in_too_many`: Maximum elements in IN/NOT IN constant list |
| `MaxLimitCount` | `int64` | `10000` | `limit_exceed`: Maximum row count for single LIMIT fetch |
| `LargeOffsetWarnThreshold` | `int64` | `50000` | `limit_offset_exceed`: OFFSET threshold triggering Warning |
| `LargeOffsetErrorThreshold`| `int64` | `500000` | `limit_offset_exceed`: OFFSET threshold triggering Error |
| `MaxJoinTables` | `int` | `3` | `join_static.max_table`: Maximum joined physical tables |
| `MaxSQLLength` | `int` | `2048` | `sql_style.sql_length`: Maximum total SQL text length in bytes |
| `MaxGroupByColumnsNotice` | `int` | `3` | `groupby_too_many_item`: Group-by column count triggering Notice |
| `MaxGroupByColumnsWarning` | `int` | `5` | `groupby_too_many_item`: Group-by column count triggering Warning |
| `MaxOrderByColumnsNotice` | `int` | `3` | `orderby_too_many_item`: Order-by column count triggering Notice |
| `MaxOrderByColumnsWarning` | `int` | `5` | `orderby_too_many_item`: Order-by column count triggering Warning |
| `OrderByMaxColumnLength` | `int64` | `255` | `orderby_column_length`: Safe column width limit for sorting (bytes) |
| `MaxNestedSubqueryDepth` | `int` | `3` | `subquery.max_nested`: Maximum subquery nesting depth |
| `MaxSubqueryCount` | `int` | `10` | `subquery.max_count`: Maximum total subqueries in a single SQL statement |
| `MaxIndexesPerTable` | `int` | `8` | Constraint on total indexes per table retained by advisor |
| `DriverTableRowRatio` | `float64` | `10.0` | `join.driver_table` (disabled by default): Row count skew ratio when explicitly enabled |
| `ForbiddenFunctions` | `[]string`| `[]` | `sql_style.forbid_func`: Blacklisted system functions |
| `DisabledRules` | `map[string]bool` | `{"join.driver_table": true}` | Map of rules disabled by name (formatted as `Parent.Sub`; set a default-disabled rule to `false` to opt in) |

---

## 3. PostgreSQL Rule Policy Configuration (`postgresql.RulePolicy`)

When initializing the PostgreSQL `AnalysisAgent`, `RulePolicy` offers equivalent fine-grained control:

```go
import "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"

policy := optimizer.DefaultRulePolicy()

// Adjust PostgreSQL-specific thresholds
policy.InListMaximumItems = 50
policy.PartitionPruningMinimumPartitions = 10     // Unpruned partition count threshold (default: 8)
policy.PoorIndexScanMinimumFraction = 0.2        // Index filter discarded rows fraction (default: 0.3 / 30%)
policy.HashJoinBuildMinimumBytes = 128 << 20     // Hash Join build-side memory alert (128MB, default: 64MB)
policy.DMLAffectedRowsMaximum = 5000             // Estimated DML affected rows threshold (default: 1000)

// Disable rules
policy.DisabledRules["PG.OFFSET_PAGINATION"] = true
```

### PostgreSQL Complete Parameter Reference

| Parameter (`RulePolicy` field) | Data Type | Default | Description |
|---|:---:|:---:|---|
| `InListMaximumItems` | `int` | `100` | `PG.IN_LIST_TOO_LARGE`: Maximum constant items in IN list |
| `SQLMaximumBytes` | `int` | `2048` | `PG.SQL_TOO_LONG`: Maximum SQL text bytes |
| `GroupByNoticeThreshold` | `int` | `3` | `PG.GROUP_BY_TOO_MANY`: Number of items triggering Notice |
| `GroupByWarningThreshold` | `int` | `5` | `PG.GROUP_BY_TOO_MANY`: Number of items triggering Warning |
| `OrderByNoticeThreshold` | `int` | `3` | `PG.ORDER_BY_TOO_MANY`: Number of items triggering Notice |
| `OrderByWarningThreshold` | `int` | `5` | `PG.ORDER_BY_TOO_MANY`: Number of items triggering Warning |
| `SubqueryMaximumCount` | `int` | `10` | `PG.SUBQUERY_COUNT_EXCEEDS`: Maximum subqueries per SQL statement |
| `SubqueryMaximumDepth` | `int` | `3` | `PG.SUBQUERY_DEPTH_EXCEEDS`: Maximum subquery nesting depth |
| `MaximumRelations` | `int` | `3` | `PG.TOO_MANY_RELATIONS`: Maximum relation references per query block |
| `InsertMaximumRows` | `int` | `1000` | `PG.INSERT_TOO_MANY_ROWS`: Maximum rows per INSERT VALUES statement |
| `DMLAffectedRowsMaximum` | `int64` | `1000` | `PG.DML_AFFECTED_ROWS_EXCEEDS`: Maximum estimated affected rows for DML |
| `LargeOffsetWarningThreshold` | `int64`| `50000` | `PG.LARGE_OFFSET`: OFFSET threshold triggering Warning |
| `LargeOffsetCriticalThreshold`| `int64`| `500000`| `PG.LARGE_OFFSET`: OFFSET threshold triggering Error |
| `HighCostSubplanMinimumCost` | `float64`| `1000.0` | `PG.HIGH_COST_SUBPLAN`: SubPlan native cost triggering Warning |
| `PartitionPruningMinimumPartitions`| `int`| `8` | `PG.PARTITION_PRUNING_INEFFECTIVE`: Minimum unpruned partitions |
| `PoorIndexScanMinimumFraction` | `float64`| `0.3` | `PG.POOR_INDEX_SCAN_SELECTIVITY`: Minimum discarded fraction (30%) |
| `HashJoinBuildMinimumBytes` | `int64`| `64MB` | `PG.HASH_JOIN_BUILD_SIDE_LARGE`: Build-side estimated memory limit |

---

## 4. Rule Whitelist & Blacklist Management

### 4.1 Blacklist (Disabling Specific Rules)

Set `RulePolicy.DisabledRules` before creating the MySQL Agent. This policy applies to all requests handled by that Agent. Use a request rule set to select rules for an individual call. Agent-level disabled rules still take precedence.

```go
// Disable an entire rule family (all sub-rules under the parent)
config.RulePolicy.DisabledRules["sql_style"] = true

// Or disable a specific sub-rule
config.RulePolicy.DisabledRules["sql_style.select_star"] = true
config.RulePolicy.DisabledRules["where_audit.like_fuzzy_match"] = true
```

### 4.2 Whitelist (Running Only Specific Rules)

Build a `RuleSet` with the MySQL `optimizer` package and pass it to the request with `mysql.WithRequestRuleSet`.

```go
func analyzeSelectedRules(ctx context.Context, agent *mysql.Agent, sql string) (*analysis.AnalyzeResult, error) {
    ruleSet, err := optimizer.NewRuleSet("my-custom-audit",
        "sql_style.select_star",
        "where_audit.compare_null",
        "dml.update_delete_no_where",
    )
    if err != nil {
        return nil, err
    }
    return agent.Analyze(ctx, sql, mysql.WithRequestRuleSet(ruleSet))
}
```

To select rules by statement class and tag, pass a filter directly to the request.

```go
result, err := agent.Analyze(ctx, sql, mysql.WithRequestRuleFilter(optimizer.RuleFilter{
    StatementClasses: []optimizer.StatementClass{optimizer.StatementClassDML},
    Tags:             []string{"safety"},
}))
```

---

## 5. Multilingual Localization (i18n)

`sql-gunyu` natively provides comprehensive dictionaries for English (`en`, default) and Simplified Chinese (`zh` / `zh-CN`).

Override the output language per analysis request:

```go
// Override the Agent default with Simplified Chinese for this call.
result, err := agent.Analyze(ctx, sql, analysis.WithLanguage("zh"))
```

Without a request override, the Agent uses its configured default language. The default configuration uses English.
