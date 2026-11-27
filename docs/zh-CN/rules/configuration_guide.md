# 规则策略与配置指南 (Rule Policy & Configuration Guide)

[English](../../rules/configuration_guide.md) | **简体中文**

`sql-gunyu` 提供了细粒度的配置模型，允许开发者和 DBA 根据具体的业务场景定制规则启用状态、预警阈值、严重级别覆盖以及输出语言。

---

## 1. 核心配置对象结构

分析引擎主要通过以下两个核心策略对象控制规则行为：

- **`RulePolicy`**：控制规则自身的开关、数学阈值（如 IN 列表长度上限、大表判断阈值）、禁用函数黑名单及建议优先级。
- **`DiagnosticPolicy`**：控制全局诊断严重级别的覆盖与映射（如将特定的 Warning 提升为 Critical）。

---

## 2. MySQL 规则策略配置 (`mysql.AgentConfig.RulePolicy`)

在初始化 MySQL `Agent` 时，可以通过 `RulePolicy` 调整优化器规则参数：

```go
config := mysql.NewDefaultAgentConfig()

// 1. 调整检查阈值
config.RulePolicy.MaxWhereInItems = 50           // IN 列表最多允许 50 个元素（默认 20）
config.RulePolicy.MaxLimitCount = 5000           // LIMIT 最大允许获取 5000 行（默认 10000）
config.RulePolicy.LargeOffsetWarnThreshold = 20000 // OFFSET 超过 20000 触发 Warning
config.RulePolicy.LargeOffsetErrorThreshold = 100000 // OFFSET 超过 100000 触发 Error
config.RulePolicy.MaxJoinTables = 4              // 允许最多关联 4 张表（默认 3）
config.RulePolicy.MaxSQLLength = 4096            // 单条 SQL 最大字符长度（默认 2048）

// 2. 配置禁用函数黑名单 (全小写)
config.RulePolicy.ForbiddenFunctions = []string{
    "sleep", "benchmark", "get_lock", "release_lock",
}

// 3. 禁用指定规则 (黑名单)
config.RulePolicy.DisabledRules["sql_style.select_star"] = true
config.RulePolicy.DisabledRules["sql_style.limit_no_use_offset"] = true

// 4. 覆盖特定 IssueType 的严重级别 (提升或降低)
config.DiagnosticPolicy.Severity.Overrides[string(optimizer.IssueFullTableScan)] = analysis.SeverityCritical
```

### MySQL 完整参数速查表

| 配置项 (`RulePolicy` 字段) | 数据类型 | 默认值 | 作用说明 |
|---|:---:|:---:|---|
| `MaxWhereInItems` | `int` | `20` | `where_in_too_many`：IN/NOT IN 常量列表元素上限 |
| `MaxLimitCount` | `int64` | `10000` | `limit_exceed`：单次拉取的 LIMIT 最大行数 |
| `LargeOffsetWarnThreshold` | `int64` | `50000` | `limit_offset_exceed`：触发 Warning 的 OFFSET 阈值 |
| `LargeOffsetErrorThreshold`| `int64` | `500000` | `limit_offset_exceed`：触发 Error 的 OFFSET 阈值 |
| `MaxJoinTables` | `int` | `3` | `join_static.max_table`：关联查询最大物理表数 |
| `MaxSQLLength` | `int` | `2048` | `sql_style.sql_length`：SQL 文本总长度上限（字符数） |
| `MaxGroupByColumnsNotice` | `int` | `3` | `groupby_too_many_item`：触发 Notice 的分组列数 |
| `MaxGroupByColumnsWarning` | `int` | `5` | `groupby_too_many_item`：触发 Warning 的分组列数 |
| `MaxOrderByColumnsNotice` | `int` | `3` | `orderby_too_many_item`：触发 Notice 的排序列数 |
| `MaxOrderByColumnsWarning` | `int` | `5` | `orderby_too_many_item`：触发 Warning 的排序列数 |
| `OrderByMaxColumnLength` | `int64` | `255` | `orderby_column_length`：排序列宽度的安全上限（字节） |
| `MaxNestedSubqueryDepth` | `int` | `3` | `subquery.max_nested`：子查询最大嵌套深度 |
| `MaxSubqueryCount` | `int` | `10` | `subquery.max_count`：单条 SQL 中子查询总数上限 |
| `MaxIndexesPerTable` | `int` | `8` | 建议器为单表保留的最大总索引数约束 |
| `DriverTableRowRatio` | `float64` | `10.0` | `join.driver_table`（默认禁用）：显式启用后用于判断驱动表大小倾斜的行数比率 |
| `ForbiddenFunctions` | `[]string`| `[]` | `sql_style.forbid_func`：禁用的系统函数列表 |
| `DisabledRules` | `map[string]bool` | `{"join.driver_table": true}` | 按名称禁用的规则集合（键为 `Parent.Sub` 格式；对默认禁用的规则设为 `false` 可显式启用） |

---

## 3. PostgreSQL 规则策略配置 (`postgresql.RulePolicy`)

在初始化 PostgreSQL `AnalysisAgent` 时，可以通过 `RulePolicy` 进行同等严谨的配置：

```go
import "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"

policy := optimizer.DefaultRulePolicy()

// 调整 PostgreSQL 特有阈值
policy.InListMaximumItems = 50
policy.PartitionPruningMinimumPartitions = 10     // 分区剪裁未命中的分区数阈值（默认 8）
policy.PoorIndexScanMinimumFraction = 0.2        // 索引过滤丢弃行比例（默认 0.3 即 30%）
policy.HashJoinBuildMinimumBytes = 128 << 20     // Hash Join 构建端大内存预警（128MB，默认 64MB）
policy.DMLAffectedRowsMaximum = 5000             // DML 预估影响行数阈值（默认 1000）

// 禁用规则
policy.DisabledRules["PG.OFFSET_PAGINATION"] = true
```

### PostgreSQL 完整参数速查表

| 配置项 (`RulePolicy` 字段) | 数据类型 | 默认值 | 作用说明 |
|---|:---:|:---:|---|
| `InListMaximumItems` | `int` | `100` | `PG.IN_LIST_TOO_LARGE`：IN 列表常量项上限 |
| `SQLMaximumBytes` | `int` | `2048` | `PG.SQL_TOO_LONG`：SQL 文本字节数上限 |
| `GroupByNoticeThreshold` | `int` | `3` | `PG.GROUP_BY_TOO_MANY`：触发 Notice 的项数 |
| `GroupByWarningThreshold` | `int` | `5` | `PG.GROUP_BY_TOO_MANY`：触发 Warning 的项数 |
| `OrderByNoticeThreshold` | `int` | `3` | `PG.ORDER_BY_TOO_MANY`：触发 Notice 的项数 |
| `OrderByWarningThreshold` | `int` | `5` | `PG.ORDER_BY_TOO_MANY`：触发 Warning 的项数 |
| `SubqueryMaximumCount` | `int` | `10` | `PG.SUBQUERY_COUNT_EXCEEDS`：单 SQL 子查询总数 |
| `SubqueryMaximumDepth` | `int` | `3` | `PG.SUBQUERY_DEPTH_EXCEEDS`：子查询最大嵌套深度 |
| `MaximumRelations` | `int` | `3` | `PG.TOO_MANY_RELATIONS`：单查询块最大关系引用数 |
| `InsertMaximumRows` | `int` | `1000` | `PG.INSERT_TOO_MANY_ROWS`：单次 INSERT VALUES 行数上限 |
| `DMLAffectedRowsMaximum` | `int64` | `1000` | `PG.DML_AFFECTED_ROWS_EXCEEDS`：DML 预估影响行数上限 |
| `LargeOffsetWarningThreshold` | `int64`| `50000` | `PG.LARGE_OFFSET`：触发 Warning 的 OFFSET 阈值 |
| `LargeOffsetCriticalThreshold`| `int64`| `500000`| `PG.LARGE_OFFSET`：触发 Critical 的 OFFSET 阈值 |
| `HighCostSubplanMinimumCost` | `float64`| `1000.0` | `PG.HIGH_COST_SUBPLAN`：触发警告的 SubPlan 原生成本 |
| `PartitionPruningMinimumPartitions`| `int`| `8` | `PG.PARTITION_PRUNING_INEFFECTIVE`：未剪裁分区数下限 |
| `PoorIndexScanMinimumFraction` | `float64`| `0.3` | `PG.POOR_INDEX_SCAN_SELECTIVITY`：丢弃比例下限 (30%) |
| `HashJoinBuildMinimumBytes` | `int64`| `64MB` | `PG.HASH_JOIN_BUILD_SIDE_LARGE`：构建端估算内存上限 |

---

## 4. 规则的黑白名单管理

### 4.1 黑名单（禁用特定规则）

通过 `RulePolicy.DisabledRules` 可以全局或局部跳过某些规则：

```go
// 禁用整条规则族 (父规则下的所有子规则)
config.RulePolicy.DisabledRules["sql_style"] = true

// 或精确禁用单个子规则
config.RulePolicy.DisabledRules["sql_style.select_star"] = true
config.RulePolicy.DisabledRules["where_audit.like_fuzzy_match"] = true
```

### 4.2 白名单（仅运行特定规则）

通过创建 `RuleSet`（规则集），可以实现“仅执行白名单内的规则”：

```go
// 1. 手动声明白名单
myRuleSet, err := optimizer.NewRuleSet("my-custom-audit",
    "sql_style.select_star",
    "where_audit.compare_null",
    "dml.update_delete_no_where",
)

// 2. 通过过滤器组合白名单 (例如：仅运行 DML 且为 Safety 标签的规则)
filterSet, err := optimizer.NewRuleSetFromFilter("dml-safety-rules", optimizer.RuleFilter{
    StatementClasses: []optimizer.StatementClass{optimizer.StatementClassDML},
    Tags:             []string{"safety"},
})

// 3. 在单次分析请求中应用
result, err := agent.Analyze(ctx, sql, mysql.WithAnalyzeRuleSet(myRuleSet))
```

---

## 5. 多语言本地化配置 (i18n)

`sql-gunyu` 原生内置了英文（`en`，默认）与简体中文（`zh` / `zh-CN`）的完整词库。

可以在单次分析请求级别覆盖输出语言：

```go
// 输出简体中文诊断报告
resultZh, err := agent.Analyze(ctx, sql, mysql.WithAnalyzeLanguage("zh"))

// 输出英文诊断报告 (默认)
resultEn, err := agent.Analyze(ctx, sql, mysql.WithAnalyzeLanguage("en"))
```

如果未指定语言，引擎将使用实例默认配置（默认为 `"en"`）。
