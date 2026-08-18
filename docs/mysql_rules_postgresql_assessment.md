# MySQL Rules PostgreSQL Assessment

本文列出当前 MySQL adapter 默认注册的运行时规则，而不是 `docs/sql_rules.md` 中 351 条历史/规划规则总表。范围来自 `pkg/mysql/optimizer/registry.go` 的 `DefaultRegistryWithConfig`，共 10 个父规则、66 个子规则。

判断口径：

- `PG 是否要实现 = 是`：规则语义对 PostgreSQL 也成立，应在 PostgreSQL adapter 中实现。
- `PG 是否要实现 = 否`：规则依赖 MySQL 语法、MySQL EXPLAIN 字段、MySQL 优化器行为，或 PostgreSQL 已由语法/优化器自然处理；不应照搬。
- “实现方式”优先使用三层结构：`pkg/internal/domain/sql/facts` + `pkg/internal/domain/sql/rules` 放方言中立静态规则，`pkg/postgres/db` 提供元数据，`pkg/postgres/optimizer/dynamic.go` 放 PostgreSQL plan/metadata 动态规则。

## Summary

| 分类 | 数量 | 说明 |
|---|---:|---|
| 建议实现 | 51 | 语义适用于 PostgreSQL，可通过 facts、metadata 或 plan 实现 |
| 不建议照搬 | 15 | MySQL 专属语义，或应改为 PostgreSQL 专属规则 |
| 合计 | 66 | 当前 MySQL 默认注册子规则总数 |

补充：PostgreSQL 专属规则不计入上面的 66 条 MySQL 子规则。基于“不建议照搬”的 MySQL 规则替代方案、PostgreSQL planner 节点、catalog/statistics 能力，建议单独维护 5 条已覆盖规则和 18 条后续新增规则。

## SQL Style Rules

父规则：`sql_style`

| MySQL rule | PG 是否要实现 | 实现方式 |
|---|---|---|
| `sql_style.select_star` | 是 | 已有中立 facts 规则 `select_star`。继续由 PG parser 提取 `SelectStars`，在 `pkg/internal/domain/sql/rules` 报告；PG 输出建议避免 `SELECT *`，必要时结合表元数据给出列清单。 |
| `sql_style.limit_no_order_by` | 是 | 已有中立 facts 规则 `limit_no_order_by`。PG parser 提取 `Limit.HasLimit` 和 `OrderBy`；静态规则提示结果顺序不确定。 |
| `sql_style.sql_length` | 是 | 已有中立 facts 规则 `sql_length`。按 `OptimizeConfig.MaxSQLLength` 检查 SQL 文本长度。 |
| `sql_style.where_in_too_many` | 是 | 已有中立 facts 规则 `where_in_too_many`。PG parser 提取 `InPredicates.ValueCount`；阈值来自 `MaxWhereInItems`。 |
| `sql_style.where_in_no_where` | 是 | 增强 facts：为 `IN (SELECT ...)` 记录子查询是否有 `WHERE`。在中立规则中提示子查询可能全表扫描；PG 动态阶段可再结合子查询 plan 是否 `Seq Scan`。 |
| `sql_style.limit_exceed` | 是 | 已有中立 facts 规则 `limit_exceed`。检查 `Limit.Limit > MaxLimitCount`。 |
| `sql_style.limit_no_use_offset` | 是 | 新增中立 facts 规则。PG parser 提取 `Limit.HasOffset`；建议 keyset/cursor pagination，和 `limit_offset_exceed` 区分为“使用 OFFSET 即提示”。 |
| `sql_style.limit_offset_exceed` | 是 | 已有中立 facts 规则 `limit_offset_exceed`。按 warn/error 两级阈值检查大 OFFSET。 |
| `sql_style.forbid_func` | 是 | 新增中立 facts 规则。PG parser 提取函数调用列表；配置 `ForbiddenFunctions` 放到 PG `OptimizeConfig` 或共享 SQL rules config。函数名按 PG 大小写折叠和 schema-qualified 函数名规范化。 |
| `sql_style.value_string_space` | 是 | 新增中立 facts 规则。PG parser 提取字符串字面量；检查首尾空格，作为可疑条件值或插入值提示。 |

## DML Rules

父规则：`dml`

| MySQL rule | PG 是否要实现 | 实现方式 |
|---|---|---|
| `dml.insert_require_columns` | 是 | PG parser 提取 INSERT 目标列。没有显式列名时静态告警；适用于 `INSERT INTO t VALUES (...)`。 |
| `dml.insert_autoincrement` | 是 | PG metadata 规则。`pkg/postgres/db` 标记 identity、serial/`nextval(...)` 默认值列；INSERT/UPDATE 显式设置这些列时告警，建议省略列或使用 `DEFAULT`。 |
| `dml.lock_update` | 是 | PG parser 提取 `FOR UPDATE`、`FOR NO KEY UPDATE`、`FOR SHARE`、`FOR KEY SHARE`。静态提示锁等待/死锁风险；可结合事务上下文时再提升严重程度。 |
| `dml.update_delete_no_where` | 是 | 已有中立 facts 规则 `update_delete_no_where`。PG parser 提取 statement kind 和 `HasWhere`。 |

## GROUP BY / ORDER BY Rules

父规则：`groupby_orderby`

| MySQL rule | PG 是否要实现 | 实现方式 |
|---|---|---|
| `groupby_orderby.groupby_too_many_item` | 是 | PG parser 提取 `GroupBy` 列数量；中立静态规则按 notice/warning 阈值提示复杂分组。 |
| `groupby_orderby.groupby_op_on_item` | 是 | PG parser 提取 GROUP BY 表达式类型；对函数、运算表达式提示可能无法直接利用普通索引，可建议表达式索引。 |
| `groupby_orderby.groupby_diff_table` | 是 | PG facts 记录 GROUP BY 列所属表。多表 GROUP BY 时提示可能需要大中间结果或排序/聚合；动态阶段结合 `HashAggregate`、`GroupAggregate`、`Sort` 行数。 |
| `groupby_orderby.groupby_const_or_ordinal` | 是 | PG parser 识别常量和 ordinal。提示可读性/可维护性风险；PG 支持 ordinal，但不建议依赖。 |
| `groupby_orderby.groupby_no_order_by` | 是 | 中立静态规则。GROUP BY 不保证输出顺序，PG 同样需要显式 ORDER BY。 |
| `groupby_orderby.groupby_nondeterministic` | 否 | PostgreSQL 通常在语义分析阶段禁止非聚合列不在 GROUP BY 中，部分函数依赖场景由 PG 自己判断。不应按 MySQL 非确定性 GROUP BY 规则照搬。 |
| `groupby_orderby.orderby_too_many_item` | 是 | PG parser 提取 ORDER BY 项数量；中立静态规则按阈值提示排序复杂度。 |
| `groupby_orderby.orderby_op_on_item` | 是 | PG parser 提取 ORDER BY 表达式；对函数/运算提示普通索引无法直接满足排序，可建议表达式索引或生成列/物化列策略。 |
| `groupby_orderby.orderby_const_item` | 是 | PG parser 识别常量 ORDER BY；静态提示无意义排序。 |
| `groupby_orderby.orderby_not_column` | 是 | PG parser 识别非列引用排序项；静态提示可读性和索引使用风险。表达式排序可结合表达式索引建议。 |
| `groupby_orderby.orderby_mixed_asc_desc` | 否 | 该规则主要针对旧 MySQL 版本降序索引限制。PostgreSQL 支持多列不同方向索引和反向扫描，不应默认告警；如要优化，应由 PG plan 的大排序规则处理。 |
| `groupby_orderby.orderby_column_length` | 是 | PG metadata 规则。根据列类型和长度估计排序内存风险；对 `text`、`varchar(n)` 大长度列或宽列排序提示，动态阶段结合 `Sort` 行数。 |

## Join Static Rules

父规则：`join_static`

| MySQL rule | PG 是否要实现 | 实现方式 |
|---|---|---|
| `join_static.max_table` | 是 | PG facts 统计 JOIN 表数量；静态规则按 `MaxJoinTables` 提示复杂 join。 |
| `join_static.no_condition` | 是 | 已有中立 facts 规则 `join_no_condition`。检测缺少 `ON`、`USING`、`NATURAL` 的 JOIN。 |
| `join_static.cross_schema` | 否 | PostgreSQL schema 是常规命名空间，跨 schema join 不天然有性能或一致性问题。可作为业务治理自定义规则，不作为 PG 默认规则。 |
| `join_static.where_col_no_alias` | 是 | PG facts/AST 规则。在多表查询中，WHERE 列引用没有表别名时提示歧义和维护风险。 |
| `join_static.field_no_alias` | 是 | PG facts/AST 规则。在多表 SELECT 列表中，列引用没有表别名时提示歧义。 |
| `join_static.field_wildcard` | 是 | 与 `select_star` 合并或保留 join 场景子规则。多表 `SELECT *` 更容易产生列膨胀和列名冲突。 |
| `join_static.on_op_col` | 是 | PG facts/AST 规则。JOIN 条件列上函数/运算会影响索引 join；PG 可建议表达式索引或改写条件。 |
| `join_static.on_not_index` | 是 | PG metadata 规则。检查 JOIN 条件列是否存在 B-tree 索引；当前 PG 动态规则已有 `pg.join_missing_index` 可覆盖主体逻辑。 |
| `join_static.on_col_type` | 是 | PG metadata 规则。解析 JOIN 两侧列类型；类型不一致时提示隐式 cast 影响索引或语义。 |
| `join_static.on_col_charset` | 否 | MySQL 列字符集语义不适用于 PG。PG 可另做 collation 不一致检查，但不应沿用 charset rule。 |

## WHERE Audit Rules

父规则：`where_audit`

| MySQL rule | PG 是否要实现 | 实现方式 |
|---|---|---|
| `where_audit.no_where` | 是 | 中立 facts 规则。SELECT 无 WHERE 时提示大表全扫风险；PG 动态阶段结合 `Seq Scan` 和表行数提升严重程度。 |
| `where_audit.like_fuzzy_match` | 是 | PG facts 识别 `LIKE '%x'` 或 `ILIKE '%x'`。提示普通 B-tree 无法有效前缀匹配；可建议 trigram index（`pg_trgm`）或全文检索，需标注扩展依赖。 |
| `where_audit.like_no_wildcard` | 是 | PG facts 识别无通配符 LIKE；建议改为 `=`，注意 collation/case-sensitive 语义。 |
| `where_audit.compare_null` | 是 | PG facts 识别 `= NULL`、`<> NULL`、`!= NULL`；建议 `IS NULL` / `IS NOT NULL`。 |
| `where_audit.or_diff_table` | 是 | PG facts 识别 OR 两侧引用不同表；提示优化器可能难以使用索引，可考虑 `UNION ALL` 或拆分条件，并由 plan 验证。 |
| `where_audit.op_on_column` | 是 | PG facts 识别 WHERE 列上函数/运算；建议改写为 sargable 条件或创建表达式索引。 |
| `where_audit.index_invalid_not` | 是 | PG facts 识别 `NOT LIKE`、`NOT IN`、`NOT BETWEEN` 等负向谓词；提示选择性差和索引使用风险。 |
| `where_audit.index_invalid_op` | 是 | PG metadata + facts 规则。仅当受影响列存在普通 B-tree 索引时告警，避免和 `op_on_column` 重复；建议表达式索引或改写。 |
| `where_audit.check_has_index` | 是 | PG metadata 规则。WHERE 过滤列缺少可用 B-tree 索引时提示；已有 PG 动态 `seq_scan_large_table`、`filter_after_index_scan` 可作为 plan 侧补充。 |
| `where_audit.check_index_val_type` | 是 | PG parser + metadata 规则。比较值类型与列类型不匹配时提示隐式 cast；需要处理 PG 参数占位符和显式 cast。 |
| `where_audit.combine_index_leftmost` | 是 | PG metadata 规则。检查多列 B-tree 索引是否使用前导列；PG 对 B-tree 多列索引同样有前导列选择性原则，但要允许 bitmap scan 和 skip scan 等 PG 行为，严重程度应低于 MySQL。 |

## CTE Rules

父规则：`cte`

| MySQL rule | PG 是否要实现 | 实现方式 |
|---|---|---|
| `cte.single_ref_materialize` | 否 | MySQL CTE 物化语义不适合照搬。PG 12+ 默认可内联单次引用 CTE；PG 规则应改为检测显式 `MATERIALIZED` 且只引用一次、或 plan 中高成本 `CTE Scan`/`Materialize`。 |
| `cte.recursive_no_limit` | 是 | PG parser 识别 `WITH RECURSIVE`；静态检查递归项是否有明显终止条件或外层 LIMIT。注意不能只依赖 LIMIT，最好结合递归 WHERE/level 条件做保守提示。 |

## Table Index Rules

父规则：`table_index`

| MySQL rule | PG 是否要实现 | 实现方式 |
|---|---|---|
| `table_index.full_scan` | 是 | PG plan 动态规则。用 `Seq Scan` + `PlanRows`/表行数判断；当前已有 `pg.seq_scan_large_table`。 |
| `table_index.poor_selectivity` | 是 | PG plan + metadata 规则。检测索引扫描返回行数占表行数比例过高，或 `Rows Removed by Filter` 高；结合 `pg_stats.n_distinct`、histogram、MCV 估算选择性。 |
| `table_index.force_index` | 否 | PostgreSQL core 没有 `FORCE INDEX` / `IGNORE INDEX` hint 语法。不实现 MySQL hint 分析；如环境使用 `pg_hint_plan`，应单独做可选插件规则。 |
| `table_index.implicit_conversion` | 是 | PG facts + metadata 规则。检测列侧被隐式 cast 或比较值类型不匹配导致索引不可用；plan 侧可从 `Filter` 而非 `Index Cond` 中发现 cast 后过滤。 |

## Join Dynamic Rules

父规则：`join`

| MySQL rule | PG 是否要实现 | 实现方式 |
|---|---|---|
| `join.full_scan` | 是 | PG plan 动态规则。检测 join 输入侧出现大表 `Seq Scan`，尤其在 `Nested Loop` 内侧；可并入或扩展 `pg.seq_scan_large_table`。 |
| `join.driver_table` | 否 | MySQL 驱动表/被驱动表规则不适合照搬。PG 会重排 join，并选择 Nested Loop、Hash Join、Merge Join；应改为 PG 专属规则：join order 估算偏差、Nested Loop 内侧大扫描、Hash Join build side 过大。 |
| `join.buffer` | 否 | `Using join buffer` 是 MySQL EXPLAIN Extra。PG 应改为检测 Hash Join/Sort/Materialize 的内存压力、spill 或大 `Materialize` 节点。 |
| `join.no_index` | 是 | PG metadata 规则。JOIN 条件列缺少 B-tree 索引时提示；当前已有 `pg.join_missing_index`，后续可结合 join method 和行数调严重程度。 |

## Sort / Group Dynamic Rules

父规则：`sort_group`

| MySQL rule | PG 是否要实现 | 实现方式 |
|---|---|---|
| `sort_group.filesort` | 否 | `Using filesort` 是 MySQL 专属。PG 应使用 `Sort` 节点规则替代；当前已有 `pg.sort_large_rows`。后续可加入 `Sort Method: external merge`、temp blocks、work_mem 相关证据。 |
| `sort_group.temp_table` | 否 | `Using temporary` 是 MySQL 专属。PG 应改为检测 `Materialize`、`HashAggregate`/`Hash Join` spill、temp read/write blocks、CTE Scan 等 PG plan 现象。 |

## Subquery Rules

父规则：`subquery`

| MySQL rule | PG 是否要实现 | 实现方式 |
|---|---|---|
| `subquery.dependent` | 是 | PG plan 动态规则。检测 `SubPlan`、`InitPlan`、`Nested Loop` 下重复执行的 correlated subquery；用 plan loops/rows 或 JSON plan 中 subplan 位置判断。 |
| `subquery.materialize` | 否 | MySQL 物化子查询规则不应照搬。PG 的 `Materialize` 可能是合理缓存；只在高行数、高成本、重复扫描或 spill 时实现 PG 专属 materialize rule。 |
| `subquery.to_join` | 是 | PG facts/AST 规则。检测简单 `IN`/`EXISTS` 子查询可重写为 semi join/anti join 的场景；PG 优化器通常会自动改写，所以默认严重程度应为 notice，并在 plan 没有生成 semi/anti join 时再提示。 |
| `subquery.no_scalar_subquery` | 是 | PG facts 规则。SELECT/WHERE 标量子查询可能逐行执行；结合 plan 的 SubPlan loops 提升严重程度。 |
| `subquery.max_nested` | 是 | PG parser/facts 统计子查询嵌套深度；超过阈值提示可读性和优化风险。 |
| `subquery.max_count` | 是 | PG parser/facts 统计子查询总数；超过阈值提示复杂度。 |
| `subquery.not_in_null` | 是 | PG facts + metadata 规则。`NOT IN` 子查询列可能为 NULL 时结果容易违背预期；若 metadata 表明列 `NOT NULL` 可不报。建议改写为 `NOT EXISTS` 或增加 `IS NOT NULL`。 |

## PostgreSQL-Specific Rules

本节列出不从 MySQL rule 直接迁移、但 PostgreSQL adapter 应默认或分阶段提供的规则。命名统一使用 `pg.` 前缀，便于和共享 facts 规则、MySQL 规则区分。第一批 5 条已经在 `pkg/postgres/optimizer` 注册；其余规则按 plan、metadata、facts 三类能力渐进实现。

### Current PostgreSQL Dynamic Rules

| PostgreSQL rule | 状态 | 实现方式 |
|---|---|---|
| `pg.seq_scan_large_table` | 已有 | PG plan 规则。检测 `Seq Scan` 节点的 `PlanRows` 或表估算行数超过 `LargeTableRows`；有 WHERE 条件时基于谓词列给出 B-tree 索引建议。替代 MySQL `table_index.full_scan`、`join.full_scan` 的 PostgreSQL 版本。 |
| `pg.sort_large_rows` | 已有 | PG plan 规则。检测 `Sort` 节点大行数排序；结合 `Sort Key`、WHERE 前导列、ORDER BY 列生成组合索引建议。替代 MySQL `sort_group.filesort` 的基础版本。 |
| `pg.join_missing_index` | 已有 | PG metadata 规则。基于 facts 中 JOIN 等值列和 `pkg/postgres/db` 收集的 B-tree 索引元数据，提示 JOIN 条件列缺少索引。覆盖 MySQL `join.no_index` / `join_static.on_not_index` 的主体语义。 |
| `pg.filter_after_index_scan` | 已有 | PG plan 规则。检测 `Index Scan` / `Index Only Scan` 后仍存在大量 `Filter` 的场景；提示扩展组合索引、调整谓词顺序或改写不可下推条件。 |
| `pg.bitmap_heap_scan_heavy` | 已有 | PG plan 规则。检测大行数 `Bitmap Heap Scan`，提示回表量偏高；可结合 WHERE 列和现有索引建议更窄、更匹配的索引。 |

### Plan / Memory / Temp Rules

| PostgreSQL rule | 是否建议新增 | 实现方式 |
|---|---|---|
| `pg.external_sort_spill` | 是 | PG plan 动态规则。需要 EXPLAIN 采集 `Sort Method`、temp read/write blocks，或 `EXPLAIN (ANALYZE, BUFFERS)` 时读取 spill 证据；检测 `external merge`、磁盘排序和大量临时块。建议增加匹配 ORDER BY/GROUP BY 的索引、降低排序输入行数或调整 `work_mem`。这是 `pg.sort_large_rows` 的高置信度补充。 |
| `pg.hash_spill` | 是 | PG plan 动态规则。检测 `Hash`、`Hash Join`、`HashAggregate` 的 batches、temp blocks 或磁盘 spill 证据；提示 hash 表超出内存。建议减少 build side 行数、增加过滤/索引、拆分查询或调整 `work_mem`。替代 MySQL `sort_group.temp_table` / `join.buffer` 的 PostgreSQL 内存压力版本。 |
| `pg.hash_aggregate_large` | 是 | PG plan 动态规则。检测大行数 `HashAggregate` 或高宽度聚合；没有 spill 证据时作为 notice，有 spill 或 temp blocks 时升为 warning。建议预过滤、减少 GROUP BY 基数、增加覆盖索引，或改写为增量聚合/物化汇总。 |
| `pg.materialize_large_rows` | 是 | PG plan 动态规则。检测高行数、高成本或重复扫描的 `Materialize` 节点；仅在行数/成本/loops 明显偏高时告警，避免误报合理缓存。替代 MySQL `subquery.materialize` 和 `sort_group.temp_table` 的 PG 版本。 |
| `pg.window_sort_large` | 是 | PG plan + facts 规则。检测 `WindowAgg` 上游大排序或大量输入行；建议为 `PARTITION BY` + `ORDER BY` 建组合索引，或拆分窗口计算。适用于分析类 SQL，不能简单归到普通 ORDER BY。 |
| `pg.partition_pruning_missed` | 是 | PG plan + metadata 规则。对分区表查询检测 `Append` / `Merge Append` 扫描过多分区、分区键缺少常量/参数化过滤、或过滤条件不利于 pruning。建议补充分区键谓词、避免对分区键做函数/隐式 cast，或检查分区约束和统计信息。 |

### Join / Subquery / CTE Rules

| PostgreSQL rule | 是否建议新增 | 实现方式 |
|---|---|---|
| `pg.nested_loop_inner_large_scan` | 是 | PG plan 动态规则。检测 `Nested Loop` 内侧为大行数 `Seq Scan` / `Bitmap Heap Scan` / 高 loops 的索引扫描；比单独的 `Seq Scan` 更能解释 JOIN 放大风险。建议内侧 JOIN 键索引、减少外侧行数或改写 JOIN 条件。 |
| `pg.hash_join_build_side_large` | 是 | PG plan 动态规则。检测 `Hash Join` 的 build side 行数/宽度过大，或 build side 来自未过滤大表；结合 `Hash` 子节点成本、行宽和 spill 证据。建议过滤 build side、调整 join 顺序或增加选择性索引。 |
| `pg.join_row_estimation_skew` | 是 | PG plan 动态规则。需要 `EXPLAIN ANALYZE` 时读取 actual rows/loops；当实际行数与 `PlanRows` 偏差过大时告警。建议 `ANALYZE`、提高统计目标、创建 extended statistics，或检查相关列选择性。 |
| `pg.correlated_subplan_loops` | 是 | PG plan 动态规则。检测 `SubPlan` / `InitPlan` 位于外层循环下并被重复执行，或 scalar subquery loops 过高；结合 facts 的标量子查询位置提升严重程度。建议改写为 JOIN、LATERAL JOIN、semi join 或预聚合。 |
| `pg.cte_scan_large_rows` | 是 | PG plan 动态规则。检测 `CTE Scan` 读取大量行或被重复扫描；PG 12+ CTE 可能内联，只有实际出现 `CTE Scan` 且成本明显时告警。建议 `NOT MATERIALIZED`、下推过滤或将 CTE 改为临时/物化表并配索引。 |
| `pg.cte_materialized_single_ref` | 是 | PG facts + plan 规则。检测显式 `MATERIALIZED` CTE 只引用一次，或单次引用但 plan 中产生高成本 `CTE Scan`；建议移除 `MATERIALIZED` 或改为 `NOT MATERIALIZED`，让 planner 有机会内联和下推谓词。 |

### PostgreSQL Access Method / Metadata Rules

| PostgreSQL rule | 是否建议新增 | 实现方式 |
|---|---|---|
| `pg.expression_index_candidate` | 是 | PG facts + metadata 规则。WHERE/JOIN/ORDER BY 中列侧函数或表达式导致普通 B-tree 无法直接使用时，除了建议改写条件，还可给出 PostgreSQL 表达式索引建议，例如 `CREATE INDEX ... ON t ((lower(col)))`。与中立 `op_on_column` 区分：这是 PG 专属 remediation。 |
| `pg.partial_index_candidate` | 是 | PG metadata + facts 规则。当查询包含稳定、高频、选择性较强的常量谓词，如 `status = 'active'`、`deleted_at IS NULL`，且全量索引成本偏高时，建议 partial index。需结合 `pg_stats`、谓词稳定性和业务风险，默认 notice。 |
| `pg.trgm_like_candidate` | 是 | PG facts + metadata 规则。检测 `LIKE '%x%'`、`ILIKE '%x%'`、相似度搜索且无可用 GIN/GiST trigram 索引；建议 `pg_trgm` + GIN/GiST 索引，并明确扩展依赖。替代 MySQL 模糊 LIKE 告警中的 PG 优化路径。 |
| `pg.jsonb_gin_candidate` | 是 | PG facts + metadata 规则。检测 `jsonb` containment、key existence、path 查询在大表上触发 Seq Scan 或无 GIN 索引；建议 `jsonb_ops` / `jsonb_path_ops` GIN 索引，并说明不同 opclass 的适用范围。 |
| `pg.collation_mismatch` | 是 | PG metadata 规则。替代 MySQL `on_col_charset`。检查 JOIN/比较/ORDER BY 相关列 collation 不一致，或查询显式 `COLLATE` 导致索引不可用；建议统一 collation、创建匹配 collation 的索引，或避免查询时临时转换。 |
| `pg.stale_statistics` | 是 | PG metadata 规则。基于 `pg_stat_all_tables.last_analyze`、`n_mod_since_analyze`、`reltuples`、`pg_stats` 缺失情况判断统计信息陈旧或缺失；当计划行数明显异常时提升优先级。建议执行 `ANALYZE`、调 autovacuum analyze 参数或提高 `default_statistics_target` / 列级统计目标。 |

## Suggested PostgreSQL Implementation Order

1. 补齐中立 facts 静态规则：`limit_no_use_offset`、`where_in_no_where`、`forbid_func`、`value_string_space`、GROUP/ORDER 静态检查、WHERE 静态检查、子查询计数/嵌套/NULL 规则。
2. 补齐 PG metadata：identity/serial 列、B-tree 索引、列类型、列长度、列 collation、`pg_stats` 选择性。
3. 先完善已注册 PG dynamic rules：`pg.seq_scan_large_table`、`pg.sort_large_rows`、`pg.join_missing_index`、`pg.filter_after_index_scan`、`pg.bitmap_heap_scan_heavy`，补齐更丰富的 evidence、阈值配置和本地化文案。
4. 扩展 PostgreSQL 专属 plan 规则：Sort/Hash spill、Materialize、Nested Loop 内侧大扫描、SubPlan loops、CTE Scan、分区 pruning、行数估算偏差。
5. 扩展 PostgreSQL 专属 metadata remediation：表达式索引、partial index、trigram、jsonb GIN、collation mismatch、stale statistics。
6. 不迁移 MySQL EXPLAIN Extra 和 hint 规则；用 PG plan 节点、catalog/statistics 和 PG 语义重建等价风险。
