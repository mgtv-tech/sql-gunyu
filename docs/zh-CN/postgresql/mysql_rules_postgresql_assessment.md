# MySQL Rules PostgreSQL Assessment

> 当前状态更新：以下状态以提交 `257c63f` 的独立 `pkg/postgresql`
> 实现为基线。旧原型位于归档提交 `1a9389d` 的 `pkg/postgres`，原型中标记为
> “已有”不等于当前实现已经交付。当前规则事实来源仍是
> `docs/postgresql/postgresql_sql_rules.md`；本文件用于记录旧 MySQL 默认规则评估与当前实现的对应关系。

## 当前实现状态

状态口径：

- `已完成`：当前代码、注册表和测试已覆盖旧需求的核心检测语义；规则名称可以不同；
- `部分完成`：已有近似规则或推荐能力，但适用位置、metadata/EXPLAIN 证据或诊断范围不完整；
- `未完成`：当前没有满足旧需求的公开规则；
- `不迁移`：原评估明确认为不应直接迁移 MySQL 语义。

原 Summary 将 66 条子规则统计为 51 条建议实现和 15 条不建议照搬，逐行复核后的
正确数量是 55 条建议实现和 11 条不建议照搬。55 条建议实现项的当前状态如下：

| 状态 | 数量 | 说明 |
|---|---:|---|
| 已完成 | 55 | 已有直接规则或满足旧范围的 PostgreSQL 替代能力；NOT IN 非空证明及三项 WHERE 索引 catalog 诊断已接通 |
| 部分完成 | 0 | 本组核心检测语义已补齐；证据不足时继续保守降级，不表示任意查询均可判定 |
| 未完成 | 0 | 本评估范围内的公开规则缺口已补齐；保守规则仍可能因证据不足不触发 |
| 合计 | 55 | 原评估中逐行标记为“是”的规则 |

### MySQL 规则迁移状态

| MySQL rule | 当前状态 | 当前 PostgreSQL 对应能力或缺口 |
|---|---|---|
| `sql_style.select_star` | 已完成 | `PG.SELECT_STAR` |
| `sql_style.limit_no_order_by` | 已完成 | `PG.LIMIT_WITHOUT_ORDER` |
| `sql_style.sql_length` | 已完成 | `PG.SQL_TOO_LONG` |
| `sql_style.where_in_too_many` | 已完成 | `PG.IN_LIST_TOO_LARGE` |
| `sql_style.where_in_no_where` | 已完成 | `PG.IN_SUBQUERY_WITHOUT_WHERE` |
| `sql_style.limit_exceed` | 已完成 | `PG.LIMIT_EXCEEDS` |
| `sql_style.limit_no_use_offset` | 已完成 | `PG.OFFSET_PAGINATION` |
| `sql_style.limit_offset_exceed` | 已完成 | `PG.LARGE_OFFSET` |
| `sql_style.forbid_func` | 已完成 | `PG.FORBIDDEN_FUNCTION`；由 `AgentConfig.RulePolicy.ForbiddenFunctions` 配置，按 PostgreSQL identifier 规则规范化并精确匹配 |
| `sql_style.value_string_space` | 已完成 | `PG.STRING_LITERAL_PADDING` 覆盖谓词、投影、VALUES、SET 和 RETURNING 等 source literal 位置 |
| `dml.insert_require_columns` | 已完成 | `PG.INSERT_WITHOUT_COLUMNS` |
| `dml.insert_autoincrement` | 已完成 | `PG.IDENTITY_COLUMN_EXPLICIT_VALUE` 使用 identity/owned-sequence metadata，并识别 `DEFAULT` 与 `OVERRIDING` |
| `dml.lock_update` | 已完成 | `PG.ROW_LOCKING` |
| `dml.update_delete_no_where` | 已完成 | `PG.DML_WITHOUT_WHERE` |
| `groupby_orderby.groupby_too_many_item` | 已完成 | `PG.GROUP_BY_TOO_MANY` |
| `groupby_orderby.groupby_op_on_item` | 已完成 | `PG.GROUP_BY_EXPRESSION` |
| `groupby_orderby.groupby_diff_table` | 已完成 | `PG.GROUP_BY_DIFFERENT_RELATIONS` |
| `groupby_orderby.groupby_const_or_ordinal` | 已完成 | `PG.GROUP_BY_CONSTANT_OR_ORDINAL` |
| `groupby_orderby.groupby_no_order_by` | 已完成 | `PG.GROUP_BY_WITHOUT_ORDER` 按 query block 提示 GROUP BY 不保证输出顺序 |
| `groupby_orderby.orderby_too_many_item` | 已完成 | `PG.ORDER_BY_TOO_MANY` |
| `groupby_orderby.orderby_op_on_item` | 已完成 | `PG.ORDER_BY_EXPRESSION` |
| `groupby_orderby.orderby_const_item` | 已完成 | `PG.ORDER_BY_CONSTANT` |
| `groupby_orderby.orderby_not_column` | 已完成 | 由 `PG.ORDER_BY_EXPRESSION` 和 `PG.ORDER_BY_CONSTANT` 覆盖；合法 ordinal 不误报 |
| `groupby_orderby.orderby_column_length` | 已完成 | `PG.ORDER_BY_WIDE_VALUE` 结合绑定列平均宽度、Sort 节点与行数判断 |
| `join_static.max_table` | 已完成 | `PG.TOO_MANY_RELATIONS` |
| `join_static.no_condition` | 已完成 | `PG.CROSS_JOIN` 覆盖显式 CROSS JOIN，`PG.IMPLICIT_CROSS_JOIN` 覆盖可证明无条件的逗号关系列表 |
| `join_static.where_col_no_alias` | 已完成 | `PG.UNQUALIFIED_WHERE_COLUMN` 检查多关系查询块 WHERE 中未限定列 |
| `join_static.field_no_alias` | 已完成 | `PG.UNQUALIFIED_PROJECTION_COLUMN` 检查多关系 SELECT 投影中的未限定列 |
| `join_static.field_wildcard` | 已完成 | 合并到 `PG.SELECT_STAR` |
| `join_static.on_op_col` | 已完成 | `PG.PREDICATE_EXPRESSION` 覆盖 JOIN ON |
| `join_static.on_not_index` | 已完成 | `PG.JOIN_COLUMN_WITHOUT_INDEX` 结合 Nested Loop 内侧、基数与现有 B-tree 前缀证据；Hash/Merge Join 不强制索引 |
| `join_static.on_col_type` | 已完成 | `PG.JOIN_COLUMN_TYPE_MISMATCH` 使用绑定列和内置类型族，未知 domain/extension 类型保守降级 |
| `where_audit.no_where` | 已完成 | `PG.SELECT_WITHOUT_FILTER` 要求大表 catalog 与匹配 Seq Scan 证据，不把小表静态 SELECT 当成性能问题 |
| `where_audit.like_fuzzy_match` | 已完成 | `PG.LEADING_WILDCARD_LIKE`；trigram action 仍为降级能力 |
| `where_audit.like_no_wildcard` | 已完成 | `PG.LIKE_WITHOUT_WILDCARD` |
| `where_audit.compare_null` | 已完成 | `PG.NULL_COMPARISON` |
| `where_audit.or_diff_table` | 已完成 | `PG.OR_DIFFERENT_RELATIONS` |
| `where_audit.op_on_column` | 已完成 | `PG.PREDICATE_EXPRESSION` |
| `where_audit.index_invalid_not` | 已完成 | `PG.NEGATIVE_PREDICATE` 覆盖 NOT LIKE/ILIKE、NOT IN、NOT BETWEEN，并限定为选择率/索引复核信号 |
| `where_audit.index_invalid_op` | 已完成 | `PG.PREDICATE_EXPRESSION` 在精确绑定的列确有普通 B-tree 搜索键时增强为 COMBINED 证据；复用原 Issue，避免与静态表达式提示重复；不证明索引必然失效 |
| `where_audit.check_has_index` | 已完成 | `PG.WHERE_COLUMN_WITHOUT_INDEX` 独立于索引推荐和 Seq Scan 阈值，使用直接 WHERE 谓词与 catalog 检查搜索键缺失；INCLUDE 不当作搜索键，未知覆盖保守抑制 |
| `where_audit.check_index_val_type` | 已完成 | `PG.PREDICATE_TYPE_MISMATCH` 只报告已知字面量或显式 cast 与绑定列的明确类型族不兼容；unknown/domain 降级 |
| `where_audit.combine_index_leftmost` | 已完成 | `PG.COMPOSITE_INDEX_LEADING_COLUMN` 对已有普通多列 B-tree 的非前导 WHERE 列给出 info 诊断，按 relation binding 隔离 alias，检查 WHERE/JOIN 前导列约束；允许非前导扫描及 bitmap 等路径 |
| `cte.recursive_no_limit` | 已完成 | `PG.RECURSIVE_CTE_WITHOUT_GUARD` 保守识别递归项数值边界与 CYCLE，并明确不证明一定不终止 |
| `table_index.full_scan` | 已完成 | `PG.SEQUENTIAL_SCAN` |
| `table_index.poor_selectivity` | 已完成 | `PG.POOR_INDEX_SCAN_SELECTIVITY` 结合 catalog 表行数、原生 Index Cond/Recheck Cond、最小规模与返回比例 |
| `table_index.implicit_conversion` | 已完成 | `PG.PREDICATE_TYPE_MISMATCH` 覆盖可证明的值类型不兼容；列侧表达式仍由 `PG.PREDICATE_EXPRESSION` 报告 |
| `join.full_scan` | 已完成 | `PG.SEQUENTIAL_SCAN` 遍历完整计划树，可覆盖 JOIN 输入侧 Seq Scan |
| `join.no_index` | 已完成 | `PG.JOIN_COLUMN_WITHOUT_INDEX` 只在 Nested Loop 内侧重复大扫描且缺少可用 B-tree 前缀时报告 |
| `subquery.dependent` | 已完成 | `PG.SUBPLAN_HIGH_LOOPS` 消费调用方运行时计划的 loops 与累计包含式节点时间；重复执行不等于相关性证明 |
| `subquery.to_join` | 已完成 | `PG.SUBQUERY_TO_JOIN_CANDIDATE` 只提示简单正向 IN 的 semi-join 规划候选，不生成可能放大重复行的 JOIN 改写 |
| `subquery.no_scalar_subquery` | 已完成 | `PG.SCALAR_SUBQUERY_PREDICATE` 与 `PG.SCALAR_SUBQUERY_PROJECTION` 覆盖谓词和 SELECT 投影 |
| `subquery.max_nested` | 已完成 | `PG.SUBQUERY_DEPTH_EXCEEDS` |
| `subquery.max_count` | 已完成 | `PG.SUBQUERY_COUNT_EXCEEDS` |
| `subquery.not_in_null` | 已完成 | `PG.NOT_IN_SUBQUERY_NULL_SEMANTICS` 以 parser 输出来源、binder 物理身份和 catalog `attnotnull` 抑制全部直接输出列已证明非空的场景；覆盖复合列与相关过滤。集合运算、外连接、表达式及未建模约束仍保守提示，不生成改写；本组真实库验证待配置 DSN |

### PostgreSQL 专属建议状态

原型中曾标记为“已有”的 5 条规则和当时建议新增的 18 条规则，必须按当前
`pkg/postgresql` 重新核对，不能沿用旧 `pkg/postgres` 状态：

| 旧 PostgreSQL rule | 当前状态 | 当前对应能力或缺口 |
|---|---|---|
| `pg.seq_scan_large_table` | 已完成 | `PG.SEQUENTIAL_SCAN` |
| `pg.sort_large_rows` | 已完成 | `PG.EXPLICIT_SORT` |
| `pg.join_missing_index` | 已完成 | `PG.JOIN_COLUMN_WITHOUT_INDEX` 结合 Nested Loop 方向、规模和 B-tree 前缀；一般索引候选仍由 `PG.INDEX_RECOMMENDATION` 生成 |
| `pg.filter_after_index_scan` | 已完成 | `PG.INEFFICIENT_INDEX_FILTER` 消费调用方运行时计划，按 loops 归一化并要求绝对丢弃量与比例双阈值 |
| `pg.bitmap_heap_scan_heavy` | 已完成 | `PG.LOSSY_BITMAP_RECHECK` 要求 lossy heap blocks 与大量 recheck 丢弃行的运行时证据 |
| `pg.external_sort_spill` | 已完成 | `PG.SORT_DISK_SPILL` 只消费调用方计划中的 external sort 或 Disk sort-space 证据 |
| `pg.hash_spill` | 已完成 | `PG.HASH_BATCH_SPILL` 识别 runtime hash batches、HashAgg batches 或 Disk Usage |
| `pg.hash_aggregate_large` | 已完成 | `PG.LARGE_AGGREGATION` 区分 Hashed/Mixed，报告输入行、分组数、行宽和估算输出载荷；实际多批次/落盘由 `PG.HASH_BATCH_SPILL` 单独告警，不把载荷当作 hash-state 内存 |
| `pg.materialize_large_rows` | 已完成 | `PG.LARGE_MATERIALIZATION` |
| `pg.window_sort_large` | 已完成 | `PG.LARGE_WINDOW_SORT` 检测 WindowAgg 直接消费的大 Sort/Incremental Sort |
| `pg.partition_pruning_missed` | 已完成 | `PG.PARTITION_PRUNING_INEFFECTIVE` 使用递归 catalog leaf inventory 与计划 relation OID，区分普通 UNION Append |
| `pg.nested_loop_inner_large_scan` | 已完成 | `PG.NESTED_LOOP_REPEATED_SCAN` 使用调用方 actual loops/rows，`PG.JOIN_COLUMN_WITHOUT_INDEX` 提供估算计划与索引证据 |
| `pg.hash_join_build_side_large` | 已完成 | `PG.HASH_JOIN_BUILD_SIDE_LARGE` 按 Hash 子树 build 输入的估算行数与行宽报告，不把载荷当成实际内存 |
| `pg.join_row_estimation_skew` | 已完成 | `PG.CARDINALITY_MISESTIMATE` 比较每次循环 actual/estimated rows，并排除 early-stop 等不完整消费上下文 |
| `pg.correlated_subplan_loops` | 已完成 | `PG.SUBPLAN_HIGH_LOOPS` 报告高 loops 与累计包含式节点时间，但不把重复执行表述为已证明相关 |
| `pg.cte_scan_large_rows` | 已完成 | `PG.LARGE_CTE_SCAN` |
| `pg.cte_materialized_single_ref` | 已完成 | `PG.CTE_MATERIALIZED_SINGLE_REF` 只检查显式 MATERIALIZED、唯一名称、单次可见引用并排除自引用 |
| `pg.expression_index_candidate` | 已完成（限定范围） | `PG.EXPRESSION_INDEX_CANDIDATE` 为直接 `lower(text)` 比较/排序生成结构化 B-tree 候选；要求 builtin IMMUTABLE/可见性、确定性 collation 和宽度证据；任意表达式仍不生成 action |
| `pg.partial_index_candidate` | 已完成（限定范围） | `PG.PARTIAL_INDEX_CANDIDATE` 证明 WHERE AND 蕴含的标量 `IS [NOT] NULL`，结合同关系等值键和非过期统计生成候选；不以当前业务字面量生成 predicate，工作负载收益待验证 |
| `pg.trgm_like_candidate` | 已完成（限定范围） | `PG.TRGM_LIKE_CANDIDATE` 为有可提取 trigram 的前导通配 LIKE/ILIKE 生成 GIN/GiST 备选；要求确定性 collation、可访问且 pg_trgm 扩展拥有的 opclass；无证明只解释 |
| `pg.jsonb_gin_candidate` | 已完成 | `PG.JSONB_GIN_CANDIDATE` 要求绑定 jsonb、支持运算符、大 Seq Scan 与缺少可证明适用的 GIN；仅诊断不生成 DDL |
| `pg.collation_mismatch` | 已完成 | `PG.COLLATION_MISMATCH` 只在两个绑定、可排序列的非零 collation OID 明确不同时报告 |
| `pg.stale_statistics` | 已完成 | 由 `STATISTICS_MISSING`、`STATISTICS_STALE`、`STATISTICS_TARGET_DISABLED` 和 `PARTITION_STATISTICS_STALE` metadata diagnostics 覆盖 |

PostgreSQL 专属 23 项当前为 23 项已完成、0 项部分完成、0 项未完成（按上述限定核心能力，
不表示任意 expression/predicate/access method 或真实数据库发布 gate 已完成）。该组与前面的
MySQL 迁移项存在语义重叠，不能与 55 项直接相加计算完成率。

### 不迁移项状态

原评估逐行标记为“否”的 11 条 MySQL 规则均未按 MySQL 语义直接迁移：

| MySQL rule | 当前处理 |
|---|---|
| `groupby_orderby.groupby_nondeterministic` | 不迁移；由 PostgreSQL analyzer 处理合法性和函数依赖 |
| `groupby_orderby.orderby_mixed_asc_desc` | 不按 MySQL 性能规则迁移；当前 `PG.MIXED_ORDER_DIRECTIONS` 仅为 `notice` 级检查信号 |
| `join_static.cross_schema` | 不迁移；跨 schema JOIN 不是 PostgreSQL 默认风险 |
| `join_static.on_col_charset` | 不迁移；替代能力为已实现的 `PG.COLLATION_MISMATCH` |
| `cte.single_ref_materialize` | 不迁移 MySQL CTE 语义；PostgreSQL 专属 `PG.CTE_MATERIALIZED_SINGLE_REF` 已实现 |
| `table_index.force_index` | 不迁移；PostgreSQL core 没有对应 hint 语法 |
| `join.driver_table` | 不迁移 MySQL 驱动表模型；部分风险由 `PG.HIGH_NESTED_LOOP` 表达 |
| `join.buffer` | 不迁移 MySQL EXPLAIN Extra；调用方运行时计划由 `PG.HASH_BATCH_SPILL` 诊断 |
| `sort_group.filesort` | 不迁移 MySQL Extra；由 `PG.EXPLICIT_SORT` 替代 |
| `sort_group.temp_table` | 不迁移 MySQL Extra；大聚合/物化由估算规则覆盖，调用方运行时 spill 由 `PG.SORT_DISK_SPILL` 与 `PG.HASH_BATCH_SPILL` 诊断 |
| `subquery.materialize` | 不迁移 MySQL 物化结论；由保守的 `PG.LARGE_MATERIALIZATION` 替代 |

### 状态更新记录

- 2026-09-07 PostgreSQL 专属四项收口：新增三条候选规则，当前共 92 项能力
  （91 条注册规则及 1 条组合索引推荐）；MySQL 迁移项保持 55/55，专属项为 23/23。
  新索引 action 限定单查询块、精确绑定的普通物理表和对应 Seq Scan，候选形状与当前
  predicate literal 无关；fingerprint 与引用转义由封闭结构渲染。表达式/trgm 仅在需要时
  增加一次请求级只读 catalog 查询，不缓存扩展和函数可见性证明，不进入普通 B-tree cost/what-if。
  hash 估算保留 10000 输入行门槛，增加 64 MiB 输出载荷门槛（不是内存阈值），
  Hashed/Mixed 估算为 info、已证实 spill 为独立 warning。新候选要求关系估算不少于 1000 行，
  partial 子集比例为 (0, 30%]，lower 平均键宽最多 2704 字节；这些只是候选筛选门槛。
  本组仅运行 `go test ./pkg/postgresql/parser ./pkg/postgresql/db ./pkg/postgresql/optimizer ./pkg/postgresql -run 'Test(SpecialIndex|HashAggregate)' -count=1`。
  按用户要求未运行全量、race、benchmark 或真实库测试；DDL 只验证 parser 结构，
  原生 PG16/17 catalog、建索引与 EXPLAIN 收益验收仍待授权验证，不引用历史实库证据。
- 2026-09-07 WHERE 索引收口：上述三项核心检测完成，MySQL 迁移项为 55 已完成 / 0 部分完成，
  当时 PostgreSQL 专属项保持 19 / 4；当时共 89 项规则或推荐能力。新增两条 catalog 规则，
  原 `PG.PREDICATE_EXPRESSION` 只增强证据，不新增重复规则或修改其 Type、severity、suggestion ID。
  parser 仅通过 AND/OR 收集直接比较、IN、BETWEEN、IS NULL 的 clause-scoped 搜索谓词，
  不把投影或函数参数中的比较误当过滤。新增规则限定可精确绑定的单查询块物理关系，
  复用 catalog 对 CTE/子查询/集合运算的保守边界；不执行 SQL、采样或新增 metadata 请求。
  partial/expression 覆盖与非默认 opclass/collation 不完整时不作强结论；已有匹配关系的
  Index/Index Only/Bitmap Heap 路径会抑制新增诊断和索引影响增强。没有适用 catalog 时
  保留原静态表达式提示，其余两项不触发。离线回归、语言、确定性与并发测试已覆盖核心路径；
  新增 `tests/postgresql/where_index_integration_test.go` 的 PG16/17 catalog + connected Analyze
  验收入口，本次仅编译，未获数据库写入授权，未执行实库版本矩阵，不能沿用历史实库结果。
- NOT IN nullability 收口：MySQL 迁移项变为 52 已完成 / 3 部分完成，PostgreSQL 专属项
  保持 19 / 4。本组只处理 `subquery.not_in_null`，其余 7 项未变。`已完成` 指核心检测与
  已建模非空证据的安全抑制，不表示任意 SQL 输出 nullability 均可判定或实库 gate 已通过。
  `attnotnull` 覆盖声明 NOT NULL 与主键带来的列非空；任意 CHECK/domain 约束推导、
  WHERE IS NOT NULL、统计零 NULL 比例、外层相关输出、CTE/derived、星号、GROUP BY、
  集合运算与外连接输出仍无完整证明，继续提示且 `Action == nil`。即使右侧已证明非空，
  也不据此证明左侧非空或 NOT EXISTS 改写等价。新增真实库测试无 DSN 时显式 skip，
  不将历史 PG16/17 验证记作本组通过。
- 前一批补齐：新增 29 条规则能力与 `AnalyzeRuntimePlan` 只消费入口；当时为 87 项能力，
  本评估的 13 个 MySQL 迁移未完成项和 11 个 PostgreSQL 专属未完成项均已清零；
  当时保留 4+4 个需要更多 workload、predicate implication 或 nullability 证据的部分完成项；
  最新计数见上面的 PostgreSQL 专属四项收口记录。
- `257c63f`：按当前独立 PostgreSQL 流水线完成首次状态回填；确认当前共有 50 条 AST
  规则、7 条 EXPLAIN 规则和 1 条组合索引推荐；修正原文 51/15 的计数错误；将旧原型
  “已有”状态与当前实现分离。
- 本次补齐后，普通 Agent 仍只执行不带 `ANALYZE` 的 JSON EXPLAIN；新增
  `AnalyzeRuntimePlan` 只消费调用方提供的既有 JSON 计划，不连接数据库或重新执行 SQL。
- JSONB GIN 及旧候选 API 的裸 expression/partial 字段仍遵循安全降级，只返回
  诊断、不生成 DDL；上述新规则仅在限定结构与 catalog 证明满足时产生 action。

## 历史评估基线

以下内容保留旧文档的需求理由和原型路径，路径中的 `pkg/postgres`、
`pkg/internal/domain/sql` 不是当前实现结构；实际交付状态只以上文状态表为准。

本文列出当前 MySQL adapter 默认注册的运行时规则，而不是 `docs/sql_rules.md` 中 351 条历史/规划规则总表。范围来自 `pkg/mysql/optimizer/registry.go` 的 `DefaultRegistryWithConfig`，共 10 个父规则、66 个子规则。

判断口径：

- `PG 是否要实现 = 是`：规则语义对 PostgreSQL 也成立，应在 PostgreSQL adapter 中实现。
- `PG 是否要实现 = 否`：规则依赖 MySQL 语法、MySQL EXPLAIN 字段、MySQL 优化器行为，或 PostgreSQL 已由语法/优化器自然处理；不应照搬。
- “实现方式”优先使用三层结构：`pkg/internal/domain/sql/facts` + `pkg/internal/domain/sql/rules` 放方言中立静态规则，`pkg/postgres/db` 提供元数据，`pkg/postgres/optimizer/dynamic.go` 放 PostgreSQL plan/metadata 动态规则。

## Summary

| 分类 | 数量 | 说明 |
|---|---:|---|
| 建议实现 | 55 | 语义适用于 PostgreSQL，可通过 facts、metadata 或 plan 实现 |
| 不建议照搬 | 11 | MySQL 专属语义，或应改为 PostgreSQL 专属规则 |
| 合计 | 66 | 当前 MySQL 默认注册子规则总数 |

补充：PostgreSQL 专属规则不计入上面的 66 条 MySQL 子规则。基于“不建议照搬”的 MySQL 规则替代方案、PostgreSQL planner 节点、catalog/statistics 能力，建议单独维护 5 条已覆盖规则和 18 条后续新增规则。

## SQL Style Rules

父规则：`sql_style`

| MySQL rule | PG 是否要实现 | 实现方式 |
|---|---|---|
| `sql_style.select_star` | 是 | 已有中立 facts 规则 `select_star`。继续由 PG parser 提取 `SelectStars`，在 `pkg/internal/domain/sql/rules` 报告；PG 输出建议避免 `SELECT *`，必要时结合表元数据给出列清单。 |
| `sql_style.limit_no_order_by` | 是 | 已有中立 facts 规则 `limit_no_order_by`。PG parser 提取 `Limit.HasLimit` 和 `OrderBy`；静态规则提示结果顺序不确定。 |
| `sql_style.sql_length` | 是 | 已有中立 facts 规则 `sql_length`。按方言 `RulePolicy.SQLMaximumBytes` 检查 SQL 文本长度。 |
| `sql_style.where_in_too_many` | 是 | 已有中立 facts 规则 `where_in_too_many`。PG parser 提取 `InPredicates.ValueCount`；阈值来自 `MaxWhereInItems`。 |
| `sql_style.where_in_no_where` | 是 | 增强 facts：为 `IN (SELECT ...)` 记录子查询是否有 `WHERE`。在中立规则中提示子查询可能全表扫描；PG 动态阶段可再结合子查询 plan 是否 `Seq Scan`。 |
| `sql_style.limit_exceed` | 是 | 已有中立 facts 规则 `limit_exceed`。检查 `Limit.Limit > MaxLimitCount`。 |
| `sql_style.limit_no_use_offset` | 是 | 新增中立 facts 规则。PG parser 提取 `Limit.HasOffset`；建议 keyset/cursor pagination，和 `limit_offset_exceed` 区分为“使用 OFFSET 即提示”。 |
| `sql_style.limit_offset_exceed` | 是 | 已有中立 facts 规则 `limit_offset_exceed`。按 warn/error 两级阈值检查大 OFFSET。 |
| `sql_style.forbid_func` | 是 | 新增中立 facts 规则。PG parser 提取函数调用列表；`ForbiddenFunctions` 由 PG `RulePolicy` 管理。函数名按 PG 大小写折叠和 schema-qualified 函数名规范化。 |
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
| `subquery.to_join` | 是 | PG facts/AST 规则。检测简单 `IN`/`EXISTS` 子查询可规划为 semi join/anti join 的场景；PG 优化器通常会自动转换，所以作为探索性候选默认严重程度为 info，不生成可能放大重复行的普通 JOIN 改写。 |
| `subquery.no_scalar_subquery` | 是 | PG facts 规则。SELECT/WHERE 标量子查询可能逐行执行；结合 plan 的 SubPlan loops 提升严重程度。 |
| `subquery.max_nested` | 是 | PG parser/facts 统计子查询嵌套深度；超过阈值提示可读性和优化风险。 |
| `subquery.max_count` | 是 | PG parser/facts 统计子查询总数；超过阈值提示复杂度。 |
| `subquery.not_in_null` | 是 | PG facts + metadata 规则。`NOT IN` 子查询列可能为 NULL 时结果容易违背预期；若 metadata 表明列 `NOT NULL` 可不报。建议改写为 `NOT EXISTS` 或增加 `IS NOT NULL`。 |

## PostgreSQL-Specific Rules

本节列出不从 MySQL rule 直接迁移、但 PostgreSQL adapter 应默认或分阶段提供的规则。命名统一使用 `pg.` 前缀，便于和共享 facts 规则、MySQL 规则区分。第一批 5 条已经在 `pkg/postgres/optimizer` 注册；其余规则按 plan、metadata、facts 三类能力渐进实现。

### Legacy Prototype Dynamic Rules（历史状态）

下表“已有”仅表示归档提交 `1a9389d` 的旧 `pkg/postgres` 原型曾存在该能力，不表示
当前 `pkg/postgresql` 已交付；当前状态以本文顶部的“PostgreSQL 专属建议状态”为准。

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
