# PostgreSQL SQL 规则表 (研发与证据边界基准)

> **用户指南导航**：
> 面向开发者的完整 PostgreSQL 规则使用手册、Bad/Good SQL 示例与专项索引优化建议，请查阅 [📖 PostgreSQL 规则参考手册 (PostgreSQL Rules Manual)](../rules/postgresql_rules.md)。
> 规则配置与阈值调优请查阅 [⚙️ 规则策略与配置指南 (Configuration Guide)](../rules/configuration_guide.md)。
> 本文件作为 PostgreSQL 规则 ID、默认级别、证据层、实现状态和限制的**研发事实来源**。

PostgreSQL 16/17 使用独立的 parser、语义模型、NativePlan、registry、索引模型和渲染器；
规则不会复用 MySQL AST 或触发逻辑。静态规则只报告 SQL 文本和 PostgreSQL AST 能够证明的事实，
依赖 catalog、统计信息或执行计划的结论只在对应证据可用时产生。

本文件是 PostgreSQL 规则 ID、默认级别、证据层、实现状态和限制的**唯一来源**。
发布与基础设施缺口见 `codex/postgresql-migration-archive` 分支中的 `postgresql_remaining_work.md`；
旧 MySQL 默认规则评估对应关系见 [`mysql_rules_postgresql_assessment.md`](../zh-CN/postgresql/mysql_rules_postgresql_assessment.md)。
本文不代表全部已实现规则均已通过真实 PG16/17、性能或发布验收。

当前共实现 **193** 项规则或推荐能力：默认 Registry 141 条（100 AST、24 EXPLAIN、17 BOTH），
`AnalyzeDDL` / `AnalyzeDDLBatch` 另有 21 条 critical DDL、3 条仅 batch 的 critical，以及 warning 级 DDL/迁移/安全规则；
1 条由 Agent 附加的组合索引推荐。规划表中尚未实现 **37** 项（全部为 info）。
另有 1 项 `PG.STALE_OR_MISSING_STATS` 已由 metadata diagnostics 覆盖，没有同名独立规则。

旧 MySQL 默认规则评估范围内：55 项已完成、0 项部分完成、0 项未完成。PostgreSQL 专属评估
范围内：23 项已完成、0 项部分完成、0 项未完成（限定核心能力，非真实库发布验收）。两组有语义重叠，完成数不能直接相加。

原文「153 条规划清单」是历史规划数量，不能用 153 减当前实现数计算剩余量：已实现表包含很多规划表之外的规则，且两表有重叠。
已实现表与未实现表重名时，以已实现表为准。

## 当前库存

| 状态 | 数量 | 说明 |
|---|---:|---|
| 已实现 | 193 | 核心检测已交付；验证范围见[附录](#附录分批验证记录) |
| 未实现 | 37 | 仅下列规划表中的剩余项 |
| 已由其他诊断覆盖 | 1 | `PG.STALE_OR_MISSING_STATS`，无同名独立规则 |

未实现项按分类：

| 分类 | 未实现数量 |
|---|---:|
| 查询、连接与聚合 | 0 |
| DML、DDL、Schema 与治理 | 19 |
| 查询语义与 PostgreSQL 表达式 | 5 |
| 在线迁移、并发索引与约束 | 1 |
| PostgreSQL 类型、索引、分区与复制 | 8 |
| 安全与权限 | 0 |
| 执行计划与运行时规划规则 | 4 |

## 已实现：193 项

| 名字 | 参考的 MySQL 规则 | 规则 | 来源 | 级别 | 状态与限制 |
|---|---|---|---|---|---|
| `PG.SELECT_STAR` | `JOIN.012` | SELECT/RETURNING 直接投影 `*` | AST | notice | 已实现；`count(*)` 不触发 |
| `PG.DML_WITHOUT_WHERE` | `WHERE.025`, `DML.003` | UPDATE/DELETE 没有 WHERE | AST | critical | 已实现；只报告 SQL 文本可证明的全范围 DML，不猜测影响行数 |
| `PG.NULL_COMPARISON` | `WHERE.014` | 使用 `=`、`<>` 或 `!=` 与 NULL 比较 | AST | critical | 已实现；提示三值逻辑，不自动把谓词改为 `IS [NOT] NULL`，因为改写会改变结果集；IS DISTINCT FROM / IS NOT DISTINCT FROM 不按普通比较误报 |
| `PG.IN_LIST_TOO_LARGE` | `WHERE.001` | IN/NOT IN 表达式列表超过阈值 | AST | warning | 已实现；默认阈值 100；只统计当前谓词查询块中的列表项 |
| `PG.IN_SUBQUERY_WITHOUT_WHERE` | `WHERE.002` | IN/NOT IN 关系子查询没有 WHERE | AST | warning | 已实现；常量子查询、VALUES 和 set-operation 根不触发；只证明缺少过滤，不推断扫描成本 |
| `PG.LEADING_WILDCARD_LIKE` | `WHERE.003` | LIKE/ILIKE 模式以 `%` 或 `_` 开头 | AST | warning | 已实现；不自动删除通配符；扩展和 operator class 建议需要 metadata |
| `PG.LIKE_WITHOUT_WILDCARD` | `WHERE.004`, `WHERE.011` | LIKE/ILIKE 字面量没有通配符 | AST | notice | 已实现；不自动改写为等值，因为 ILIKE、collation 和 case-folding 语义可能不同 |
| `PG.CONSTANT_PREDICATE` | `WHERE.035`, `WHERE.036`, `DML.027` | 可证明恒真或恒假的整数/布尔比较谓词 | AST | warning/critical | 已实现；DML 根查询块为 critical；投影表达式不触发，不自动删除或反转谓词 |
| `PG.STRING_LITERAL_PADDING` | `WHERE.017` | 谓词、投影、VALUES、SET、RETURNING 等 source string literal 有前导/尾随空白 | AST | notice | 已实现；不输出字面量内容，不自动 trim；注释文本不触发 |
| `PG.SQL_TOO_LONG` | MySQL `sql_style.sql_length` | SQL 文本字节数超过阈值 | AST | notice | 已实现；默认阈值 2048 bytes；不自动拆分语句，避免改变事务语义 |
| `PG.GROUP_BY_TOO_MANY` | `GROUP/ORDER.002` | GROUP BY 项过多 | AST | notice/warning | 已实现；默认 ≥3 为 notice、≥5 为 warning；按查询块独立统计 |
| `PG.ORDER_BY_TOO_MANY` | `GROUP/ORDER.005`, `GROUP/ORDER.010` | ORDER BY 项过多 | AST | notice/warning | 已实现；默认 ≥3 为 notice、≥5 为 warning；不会建议删除确定性 tie-breaker |
| `PG.GROUP_BY_EXPRESSION` | `GROUP/ORDER.004` | GROUP BY 使用函数或表达式 | AST | warning | 已实现；只证明存在计算；表达式索引需要 metadata 和精确表达式证据 |
| `PG.ORDER_BY_EXPRESSION` | `GROUP/ORDER.004`, `GROUP/ORDER.011` | ORDER BY 使用函数或表达式 | AST | warning | 已实现；`random()` 由专用规则报告；不直接推荐表达式索引 |
| `PG.ORDER_BY_RANDOM` | `GROUP/ORDER.003` | ORDER BY random() | AST | warning | 已实现；不自动替换为 TABLESAMPLE 等不同采样语义 |
| `PG.GROUP_BY_CONSTANT_OR_ORDINAL` | `GROUP/ORDER.013`, `GROUP/ORDER.016` | GROUP BY 使用常量或位置序号 | AST | notice | 已实现；解析投影含义前不生成自动改写 |
| `PG.CROSS_JOIN` | `JOIN.007`, `JOIN.023` | 显式 CROSS JOIN 形成关系乘积 | AST | error | 已实现；NATURAL、USING 和 CROSS JOIN LATERAL 不触发；不猜测连接谓词，实际规模需要 metadata/EXPLAIN |
| `PG.UNQUALIFIED_JOIN_COLUMN` | `JOIN.004` | JOIN ON 中的列没有关系限定符 | AST | notice | 已实现；仅检查 JOIN qualification；无法确认列归属时不自动补别名 |
| `PG.GROUP_BY_DIFFERENT_RELATIONS` | `GROUP/ORDER.001`, `GROUP/ORDER.008` | GROUP BY 引用多个带限定符的关系 | AST | warning | 已实现；只报告可证明的限定列关系；聚合代价和方案需要 metadata/EXPLAIN |
| `PG.ORDER_BY_CONSTANT` | `GROUP/ORDER.007`, `GROUP/ORDER.018` | ORDER BY 使用字面常量 | AST | notice | 已实现；PostgreSQL 整数位置序号不触发；不猜测预期排序列 |
| `PG.MIXED_ORDER_DIRECTIONS` | `GROUP/ORDER.012`, `GROUP/ORDER.019` | ORDER BY 混用 ASC/DESC | AST | notice | 已实现；仅为检查信号；PostgreSQL B-tree 可定义逐列方向，索引可用性需 metadata/EXPLAIN |
| `PG.SUBQUERY_COUNT_EXCEEDS` | `子查询.007` | CTE、派生表和 SubLink 查询块总数超限 | AST | warning | 已实现；默认 >10；set-operation 分支和 INSERT source 不计为子查询 |
| `PG.SUBQUERY_DEPTH_EXCEEDS` | `子查询.006` | 子查询嵌套深度超限 | AST | warning | 已实现；默认 >3；按 query-block origin 和 parent 计算 |
| `PG.SUBQUERY_LIMIT` | `子查询.009`, `子查询.011` | 嵌套查询块使用 LIMIT/OFFSET/FETCH | AST | warning | 已实现；根查询和 set-operation 分支不触发；移动或删除限制可能改变基数、排序和 DML 目标行 |
| `PG.SCALAR_SUBQUERY_PREDICATE` | `子查询.002` | 谓词中使用标量子查询 | AST | warning | 已实现；投影中的标量子查询不触发；执行频率和相关性需要 EXPLAIN |
| `PG.NOT_IN_SUBQUERY_NULL_SEMANTICS` | `WHERE.005`, `子查询.003` | NOT IN 子查询的 NULL 三值逻辑 | AST；catalog 可抑制 | warning | 已完成核心检测与非空抑制；完整输出均为子查询块内精确绑定、无 NULL 扩展的直接列且 catalog `attnotnull` 时不报，支持复合列与相关过滤；缺证据仍提示，始终不生成 NOT EXISTS 改写 |
| `PG.TOO_MANY_RELATIONS` | `JOIN.008` | 单个查询块关系引用过多 | AST | warning | 已实现；默认 >3；按 query block 统计，实际 planner 影响需结合 join_collapse_limit |
| `PG.REPEATED_RELATION` | `JOIN.017` | 同一查询块重复引用同一关系 | AST | notice | 已实现；跨查询块不触发；自连接可能必要，不自动合并 |
| `PG.MULTI_RELATION_DML` | `DML.014` | UPDATE FROM / DELETE USING | AST | warning | 已实现；提示来源唯一性、目标范围和锁语义，不自动改写 |
| `PG.DML_SUBQUERY` | `DML.028` | UPDATE/DELETE 包含嵌套查询块 | AST | warning | 已实现；提示相关性、执行频率、目标范围和锁；不自动改写 JOIN |
| `PG.NOT_IN_LIST_CONTAINS_NULL` | `WHERE.005`, `子查询.003` | NOT IN 表达式列表显式包含 NULL | AST | critical | 已实现；覆盖 `NOT (x IN (...))`；删除 NULL 也可能改变左值为 NULL 时的结果，不自动改写 |
| `PG.INSERT_VALUE_COUNT_MISMATCH` | `DML.005` | VALUES 行宽与显式目标列数不一致 | AST | critical | 已实现；只检查显式列列表和 VALUES；INSERT SELECT 输出数留给 PostgreSQL analyzer |
| `PG.INSERT_TOO_MANY_ROWS` | `DML.007`, `DML.023` | 单条 INSERT 的 VALUES 行数超限 | AST | warning | 已实现；默认 >1000；拆批会改变原子性和失败语义，不自动改写 |
| `PG.INSERT_SELECT` | `DML.016` | INSERT 从 SELECT 获取写入行 | AST | warning | 已实现；VALUES/DEFAULT VALUES 不触发；来源行数、WAL 和锁影响需要 metadata/EXPLAIN |
| `PG.ON_CONFLICT_UPDATE` | `DML.004` | ON CONFLICT DO UPDATE | AST | warning | 已实现；DO NOTHING 不触发；提示冲突键热点、写放大和行锁竞争 |
| `PG.MERGE_STATEMENT` | MySQL DML 复合写入语义参考 | PostgreSQL MERGE | AST | warning | 已实现；提示来源唯一性、动作顺序、目标范围和锁语义 |
| `PG.SET_OPERATION_DEDUPLICATION` | `JOIN.018`, `语句.023` | UNION/INTERSECT/EXCEPT 未使用 ALL | AST | warning | 已实现；只报告去重语义和潜在阻塞工作，绝不自动添加 ALL |
| `PG.SELECT_DISTINCT` | 集合去重规则参考 | SELECT DISTINCT 去重 | AST | info | 已实现；DISTINCT ON 由专用规则处理；移除 DISTINCT 会改变重复次数，实际开销需要 EXPLAIN |
| `PG.DISTINCT_ON_WITHOUT_ORDER` | PostgreSQL 专属 | DISTINCT ON 没有 ORDER BY | AST | warning | 已实现；报告每组保留行未定义；无法推断预期行和 tie-breaker，故不生成自动 SQL |
| `PG.SAME_COLUMN_COMPARISON` | `WHERE.030` | 谓词将同一列引用与自身比较 | AST | warning | 已实现；只检查 WHERE/HAVING/JOIN ON；仍保留 NULL 三值逻辑，不自动删除 |
| `PG.PREDICATE_EXPRESSION` | `WHERE.007`, `WHERE.012`, `WHERE.016`、MySQL `index_invalid_op` | 谓词比较的一侧对列应用函数或表达式 | AST，可由 catalog 增强 | warning | 已实现；只检查 WHERE/HAVING/JOIN ON；精确绑定列存在普通 B-tree 搜索键时增强为 COMBINED，复用原 Issue；不宣称索引必然失效，不输出可执行表达式索引或改写；分别保留比较两侧的包装列；精确 catalog、全部操作数绑定与原生 Filter/ON 证据成立时可吸收自身顺序扫描并继承严重级别，保留 alias、PlanPath、估算行数及 predicate_sources；部分 OR、JOIN 保留侧、同键已服务、别名遮蔽和原生来源不明确时保留扫描 |
| `PG.WHERE_COLUMN_WITHOUT_INDEX` | MySQL `check_has_index` | 直接 WHERE 列缺少 catalog 搜索键 | AST + catalog，可由 EXPLAIN 抑制 | info | 已实现；覆盖正向比较、IN、BETWEEN、IS NULL；不依赖 Seq Scan 或行数阈值；支持 parser 可证明的嵌套物理引用、简单派生表及 CTE 直接投影；表达式、LIMIT、聚合、物化和 NULL 扩展边界保守退出；INCLUDE 不提供搜索键；有效非前导键、其他索引方法或未知 expression/partial 覆盖保守抑制；系统目录、TOAST、普通视图和外部表不报告缺失索引；只诊断，不生成 DDL |
| `PG.COMPOSITE_INDEX_LEADING_COLUMN` | MySQL `combine_index_leftmost` | 已有普通多列 B-tree 的前导列未被支持的直接谓词约束 | AST + catalog，可由 EXPLAIN 抑制 | info | 已实现；WHERE 使用非前导键时按 query block 与 alias 检查 WHERE/JOIN 前导约束；已有替代前缀、潜在其他方法/partial/expression 或匹配关系的索引/bitmap 访问时抑制；不自动补业务条件或重排索引 |
| `PG.OR_DIFFERENT_RELATIONS` | `WHERE.010` | OR 分支引用多个带限定符的关系 | AST | warning | 已实现；无法确认关系归属时不触发；不自动改写 UNION，避免改变重复行、NULL、外连接和锁语义 |
| `PG.DUPLICATE_RELATION_ALIAS` | `ALIAS.001` | 同一查询块重复声明关系别名 | AST | critical | 已实现；按查询块隔离；无法推断限定引用本应指向哪个关系 |
| `PG.REDUNDANT_RELATION_ALIAS` | `ALIAS.002` | 关系别名与关系名完全相同 | AST | notice | 已实现；仅为可维护性提示，不宣称性能收益 |
| `PG.OFFSET_PAGINATION` | `LIMIT.004` | 使用普通正数 OFFSET 分页 | AST | notice | 已实现；覆盖 1..50000，超过阈值由 `PG.LARGE_OFFSET` 报告；键集分页需要稳定唯一顺序和等价 NULL 顺序 |
| `PG.LIMIT_WITHOUT_ORDER` | `LIMIT.002` | LIMIT/OFFSET/FETCH 没有 ORDER BY | AST | warning | 已实现；`LIMIT ALL`/`LIMIT NULL` 不触发；覆盖嵌套查询块 |
| `PG.LIMIT_EXCEEDS` | `LIMIT.001` | LIMIT/FETCH 字面量超过阈值 | AST | warning | 已实现；默认阈值 10000；非字面量不做静态数值推断 |
| `PG.LARGE_OFFSET` | `LIMIT.003`, `LIMIT.004` | OFFSET 字面量过大 | AST | warning/error | 已实现；默认 warning > 50000、error > 500000；游标分页建议不生成自动 SQL |
| `PG.ROW_LOCKING` | `DML.002`, `事务.001` | SELECT 显式行锁 | AST | warning | 已实现；覆盖 `FOR UPDATE`、`FOR NO KEY UPDATE`、`FOR SHARE`、`FOR KEY SHARE` 及等待策略；不建议自动删除锁 |
| `PG.INSERT_WITHOUT_COLUMNS` | `DML.006` | INSERT 数据源未显式列出目标列 | AST | warning | 已实现；`DEFAULT VALUES` 不触发；缺少 metadata 时不生成自动列列表 |
| `PG.SEQUENTIAL_SCAN` | `执行计划.009` | Seq/Parallel Seq Scan | EXPLAIN 或 catalog + EXPLAIN | info/warning/error | 已实现；取 Plan Rows 与 catalog relation tuples 的较大值：catalog 证明的小表为 info，≥1000 为 warning，≥10000 为 error；无 catalog 且低于 1000 不报告；估算不是实际执行时间；不同 alias/原生节点路径保持独立，避免自连接扫描被按物理表名合并 |
| `PG.EXPLICIT_SORT` | `执行计划.006` | 大基数 Sort/Incremental Sort | EXPLAIN | error | 已实现；默认 estimated rows 达到 `LargeSortRows`（10000）时报告 error |
| `PG.HIGH_NESTED_LOOP` | `执行计划.005` | 大基数 Nested Loop | EXPLAIN | warning/error | 已实现；默认 estimated rows 达到 `LargeScanRows`（1000）时为 warning，达到 `LargeTableRows`（10000）时为 error；需要结合内表访问路径验证 |
| `PG.LARGE_AGGREGATION` | `执行计划.007`, `GROUP/ORDER.020` | 大输入或宽输出 hash aggregate；其他 Aggregate/Group | EXPLAIN | info/warning/error | Hashed/Mixed 输入达到 `LargeScanRows`（默认 1000）或分组数 × 行宽 ≥64 MiB 时仍为探索性 info；报告 strategy、输入、分组与输出载荷，非 hash-state 内存；已证实落盘交给 `PG.HASH_BATCH_SPILL` 去重。其他 strategy 默认输入 1000..9999 为 warning，≥10000 为 error |
| `PG.LARGE_MATERIALIZATION` | `子查询.008`, `执行计划.007` | 大基数 Materialize 节点 | EXPLAIN | warning/error | 已实现；默认 estimated rows 达到 `LargeScanRows`（1000）时为 warning，达到 `LargeTableRows`（10000）时为 error；物化可能是有益选择，不建议自动禁用 |
| `PG.HIGH_COST_SUBPLAN` | `子查询.005`, `子查询.008`, `执行计划.008` | 高估算成本 SubPlan/InitPlan | EXPLAIN | warning | 已实现；native total cost > 1000；成本只在同一 PostgreSQL 配置和模型内有比较意义 |
| `PG.LARGE_CTE_SCAN` | `子查询.008`, `执行计划.007` | 大基数 CTE Scan | EXPLAIN | warning | 已实现；estimated rows ≥ 1000；不自动内联或改写 CTE |
| `PG.INDEX_RECOMMENDATION` | `执行计划.010`, `执行计划.013` | PostgreSQL B-tree/INCLUDE 候选 | AST + metadata + EXPLAIN | info | 已实现；partial/expression 证据不足时不输出 action；非 B-tree access method 降级 |
| `PG.EXPRESSION_INDEX_CANDIDATE` | PostgreSQL 专属 | 直接 lower(text) 比较/排序 | AST + catalog + EXPLAIN | info | builtin IMMUTABLE/可见性、确定性 collation、宽度证据满足时生成 pg_catalog.lower + text_ops B-tree；函数 JOIN 两侧还需相同 text 类型和 collation |
| `PG.PARTIAL_INDEX_CANDIDATE` | PostgreSQL 专属 | WHERE AND 蕴含 IS NULL / IS NOT NULL | AST + catalog + EXPLAIN | info | 同绑定固定宽度等值键、可空内建标量列及非过期统计子集 (0,30%]；predicate 不取当前业务字面量；不假设工作负载频率 |
| `PG.TRGM_LIKE_CANDIDATE` | PostgreSQL 专属 | 前导通配 LIKE/ILIKE 的 trigram 候选 | AST + catalog + EXPLAIN | info | 至少三个连续字母/数字，确定性 text collation，扩展拥有且可访问的 gin_trgm_ops/gist_trgm_ops；分别给出备选而非同时创建指令 |
| `PG.FORBIDDEN_FUNCTION` | MySQL `sql_style.forbid_func` | 配置禁止的 PostgreSQL 函数调用 | AST + config | warning | 已实现；`AgentConfig.RulePolicy.ForbiddenFunctions` 按 PostgreSQL identifier 规范化后精确匹配；默认列表为空 |
| `PG.GROUP_BY_WITHOUT_ORDER` | MySQL `groupby_no_order_by` | GROUP BY 查询块没有 ORDER BY | AST | notice | 已实现；只提示输出顺序不受保证，不推断所需排序键 |
| `PG.UNQUALIFIED_WHERE_COLUMN` | MySQL `where_col_no_alias` | 多关系 WHERE 使用未限定列 | AST | notice | 已实现；USING/NATURAL 合并命名空间保守排除，不猜测所属关系 |
| `PG.UNQUALIFIED_PROJECTION_COLUMN` | MySQL `field_no_alias` | 多关系 SELECT 投影使用未限定列 | AST | notice | 已实现；仅维护性提示，不自动补别名 |
| `PG.NEGATIVE_PREDICATE` | MySQL `index_invalid_not` | NOT LIKE/ILIKE、NOT IN、NOT BETWEEN | AST | warning | 已实现；只提示复核选择率和访问路径，不声称索引必然失效 |
| `PG.RECURSIVE_CTE_WITHOUT_GUARD` | MySQL `recursive_no_limit` | 递归项缺少可识别数值边界或 CYCLE | AST | warning | 已实现；一般递归终止不可静态证明，外层 LIMIT 不作为终止证明 |
| `PG.SCALAR_SUBQUERY_PROJECTION` | MySQL `no_scalar_subquery` | SELECT 投影包含标量子查询 | AST | warning | 已实现；不声称逐行执行，保留空结果 NULL 与多行错误语义 |
| `PG.IMPLICIT_CROSS_JOIN` | MySQL `join_static.no_condition` | 逗号关系列表形成可证明的无条件乘积 | AST | error | 已实现；只覆盖多个 plain relation 且无 WHERE/HAVING 的确定场景 |
| `PG.SUBQUERY_TO_JOIN_CANDIDATE` | MySQL `subquery.to_join` | 简单正向 IN 的 semi-join 规划候选 | AST | info | 已实现；不生成普通 JOIN 改写，避免重复行放大；先检查 PostgreSQL 是否已转换 |
| `PG.CTE_MATERIALIZED_SINGLE_REF` | PostgreSQL 专属 | 显式 MATERIALIZED CTE 只有一个可见引用 | AST | info | 已实现；同名 shadowing、自引用和多次引用保守排除，不自动移除 MATERIALIZED |
| `PG.IDENTITY_COLUMN_EXPLICIT_VALUE` | MySQL `insert_autoincrement` | 显式写入 identity/owned-sequence 列 | AST + catalog | warning | 已实现；识别 DEFAULT、OVERRIDING USER/SYSTEM、VALUES/INSERT SELECT/UPDATE/ON CONFLICT |
| `PG.PREDICATE_TYPE_MISMATCH` | MySQL `check_index_val_type`, `implicit_conversion` | 直接 WHERE 列与已知值或另一直接列的内置类型族不兼容 | AST + catalog | warning | 已实现；unknown 字符串、domain、扩展类型及同族跨类型比较降级不报。无运算符的跨类型比较会在 PostgreSQL 规划期失败，connected `Analyze()` 不能把它当 EXPLAIN 证据 |
| `PG.JOIN_COLUMN_TYPE_MISMATCH` | MySQL `on_col_type` | JOIN 直接列属于明确不同的内置类型族 | AST + catalog (+ EXPLAIN) | warning | 已实现；qualified ON 需要精确 native join condition；INNER JOIN USING 使用 parser 保留的两侧直接列；domain/extension 降级 |
| `PG.ORDER_BY_WIDE_VALUE` | MySQL `orderby_column_length` | 大行数 Sort 对平均宽度较大的直接列排序 | AST + catalog + EXPLAIN | warning | 已实现；默认行数达到 `LargeSortRows`（10000）且平均宽度达到 256 bytes；表达式/ordinal 降级 |
| `PG.SELECT_WITHOUT_FILTER` | MySQL `where_audit.no_where` | 大关系 SELECT 无 WHERE 且计划为 Seq Scan | AST + catalog + EXPLAIN | warning | 已实现；默认关系估算达到 `LargeTableRows`（10000）且扫描估算达到 `LargeScanRows`（1000）；小表或小扫描不报 |
| `PG.JOIN_COLUMN_WITHOUT_INDEX` | MySQL `join.no_index`, `on_not_index` | Nested Loop 内侧重复大扫描且连接键无可用 B-tree 前缀 | AST + catalog + EXPLAIN | warning | 已实现；默认内表达到 `LargeTableRows`（10000）且重复扫描工作量达到 `LargeScanRows`（1000）；Hash/Merge Join、Materialize/Memoize、小内表和 partial/expression 不确定证据不报。真实 planner 常把小表物化到内侧，此时不触发 |
| `PG.JSONB_GIN_CANDIDATE` | PostgreSQL 专属 | 大表 JSONB 支持运算符过滤缺少可证明适用的 GIN | AST + catalog + EXPLAIN | warning | 已实现；区分 jsonb_ops/jsonb_path_ops 覆盖；要求关系与 Seq Scan 估算达到 `LargeTableRows`（默认 10000）；已有可证明适用的 GIN 时抑制；只诊断，不生成 DDL 或安装扩展 |
| `PG.COLLATION_MISMATCH` | PostgreSQL 专属 | 直接比较列的非零 collation OID 明确不同 | AST + catalog | warning | 已实现；显式 COLLATE/表达式与未知类型降级，不生成转换改写。不依赖 EXPLAIN；PostgreSQL 仍可能插入 text cast 后完成规划 |
| `PG.PARTITION_PRUNING_INEFFECTIVE` | PostgreSQL 专属 | Append 保留或启动多数 catalog 叶分区 | catalog + EXPLAIN/ANALYZE | warning | 已实现；递归 inventory 与 relation OID 证明分区归属，普通 UNION Append 不报 |
| `PG.POOR_INDEX_SCAN_SELECTIVITY` | MySQL `poor_selectivity` | 索引访问估算返回关系的大比例行 | catalog + EXPLAIN | warning | 已实现；默认关系达到 `LargeTableRows`（10000）、返回达到 `LargeScanRows`（1000）、比例 >=30%；不推断索引全局冗余 |
| `PG.LARGE_WINDOW_SORT` | PostgreSQL 专属 | WindowAgg 直接消费大 Sort/Incremental Sort | EXPLAIN | error | 已实现；估算输入达到 `LargeSortRows`（默认 10000）时报告 error；不把大排序表述为 spill |
| `PG.HASH_JOIN_BUILD_SIDE_LARGE` | PostgreSQL 专属 | Hash Join build 输入估算行数或载荷较大 | EXPLAIN | warning | 已实现；默认达到 `LargeScanRows`（1000）或 >=64 MiB 行宽载荷；载荷不等于实际 hash 内存 |
| `PG.INEFFICIENT_INDEX_FILTER` | PostgreSQL 专属 | Index Scan 后 Filter 丢弃比例和数量均高 | caller ANALYZE | warning | 已实现；>=90% 且 loops 归一化后 >=1000 行；只消费调用方计划 |
| `PG.LOSSY_BITMAP_RECHECK` | PostgreSQL 专属 | lossy bitmap blocks 伴随大量 index recheck 丢弃 | caller ANALYZE | warning | 已实现；要求 lossy blocks 与 loops 归一化后 >=1000 行复检丢弃 |
| `PG.SORT_DISK_SPILL` | PostgreSQL 专属 | Sort 使用 external method 或 Disk sort space | caller ANALYZE | warning/error | 已实现；Plan Rows 与 Actual Rows 较大值达到 `LargeSortRows`（默认 10000）时为 error，否则 warning；不单独用 inclusive temp blocks 定位 spill，不建议全局提高 work_mem。PG16.14/17.10 已用 harness 捕获的 ANALYZE JSON 验证 `AnalyzeRuntimePlan` |
| `PG.HASH_BATCH_SPILL` | PostgreSQL 专属 | Hash/HashAggregate 多批次或运行时 Disk Usage | caller ANALYZE | warning/error | 已实现；输入、Plan Rows 与 Actual Rows 的有效较大值达到 `LargeScanRows`（默认 1000）时为 error，否则 warning；planned partitions 和 inherited temp I/O 不作为单独证据 |
| `PG.CARDINALITY_MISESTIMATE` | PostgreSQL 专属 | 每次循环 actual/estimated rows 明显偏离 | caller ANALYZE | warning | 已实现；默认 >=10x 且绝对差 >=1000；排除 Limit/SubPlan 等不完整消费上下文 |
| `PG.NESTED_LOOP_REPEATED_SCAN` | PostgreSQL 专属 | Nested Loop 内侧扫描高 loops 且每次工作量大 | caller ANALYZE | warning | 已实现；默认 >=10 loops、每次 >=1000 行；不把重复执行称为已证明相关 |
| `PG.SUBPLAN_HIGH_LOOPS` | PostgreSQL 专属 | SubPlan/InitPlan 高频执行且累计包含式节点时间高 | caller ANALYZE | warning | 已实现；默认 >=100 loops、累计 >=1000 ms；不是 whole-query wall time |
| `PG.FILTER_COLUMN_WITHOUT_USABLE_INDEX` | MySQL `WHERE.010`, `WHERE.012` | 大关系的高选择性过滤缺少可证明高效的索引搜索路径 | AST + catalog + EXPLAIN | warning | 已实现；关系估算达到 `LargeTableRows`（默认 10000）、匹配扫描输出比例 ≤10%；原生 Filter 必须由同一绑定直接列的常量比较构成；并行估算归一化，partial/expression/其他索引方法或 opclass 不确定时抑制；不生成 DDL |
| `PG.PARTITION_KEY_NOT_FILTERED` | MySQL `WHERE.034` | 缺少可证明可用于裁剪的分区键条件且计划保留全部叶分区 | AST + catalog + EXPLAIN | warning | 已实现；精确绑定普通列分区键、完整 inventory 和至少 2 个叶分区；RANGE 检查前导键、HASH 要求完整等值/NULL 键；有裁剪、未启动或不完整运行时证据时抑制；同根因优先于 `PG.PARTITION_PRUNING_INEFFECTIVE`；估算计划不冒充运行时结论 |
| `PG.OR_TO_SCALAR_ARRAY_CANDIDATE` | MySQL `WHERE.029` | 同一绑定列的直接等值 OR 链风格候选 | AST + catalog | info | 已实现；精确绑定列、当前类型运算符签名及 `pg_catalog` 解析证据满足时，识别至少 2 个操作数的 OR 链；不生成 IN/ANY 改写或性能承诺 |
| `PG.OUTER_JOIN_FILTER_REJECTS_NULLS` | MySQL `JOIN.016` | WHERE 排除外连接 NULL 扩展行 | AST + catalog | warning | 已实现；按 LEFT/RIGHT/FULL 的可空侧及 AND/OR 结构判断；NULL 测试或可证明的内建严格比较，未知运算符和作用域降级；不自动改 INNER JOIN |
| `PG.MIXED_JOIN_SYNTAX` | MySQL `JOIN.019` | 同查询块混用逗号关系和显式 JOIN | AST | notice | 已实现；隔离嵌套查询和集合分支，不改变连接顺序或 ON 归属 |
| `PG.NATURAL_JOIN_SCHEMA_COUPLING` | MySQL `JOIN.023` | NATURAL JOIN 隐式键依赖 schema | AST + catalog | notice | 已实现；直接物理关系两侧有完整列快照时列出当前公共列；未知派生输出和列别名列表降级；不生成 USING/ON |
| `PG.UNUSED_OUTER_JOIN` | MySQL `JOIN.020` | 外连接可空关系未被自身 ON 以外引用 | AST + catalog | info | 已实现；检查投影、过滤、后续连接及隐式引用；区分唯一性已证明和仍可能放大重复行；不生成删除连接 action |
| `PG.LIMIT_ORDER_NOT_UNIQUE` | MySQL `LIMIT.002` | 分页 ORDER BY 未包含可证明的唯一键 | AST + catalog | warning | 已实现；直接物理关系、明确排序列和完整 catalog；验证立即检查的复合唯一键、nullable UNIQUE、NULLS NOT DISTINCT、精确 opclass/collation 证据；JOIN、分组、继承等无法证明结果唯一性时降级，不猜测 tie-breaker |
| `PG.REDUNDANT_GROUP_BY_EQUALITY` | MySQL `GROUP/ORDER.021` | 普通 GROUP BY 列被同块 WHERE 等值固定 | AST + catalog | info | 已实现；仅单查询块普通 SELECT，保留至少一个其他直接分组键，要求内建类型和可证明的运算符解析；含子查询/CTE、外连接、集合/分组集、易变表达式时降级，不输出改写 |
| `PG.HAVING_ROW_FILTER_CANDIDATE` | MySQL `WHERE.027`, `语句.013` | 普通分组上的直接列 HAVING 比较候选 | AST + catalog | info | 已实现；仅单查询块普通 SELECT，只识别直接分组列及已证明内建比较；含子查询/CTE、全局聚合、GROUPING SETS/ROLLUP/CUBE、外连接、OR/NOT、函数表达式时降级；不生成下推 SQL |
| `PG.COUNT_NULLABLE_COLUMN` | MySQL `语句.012`, `语句.030` | count(col) 忽略 NULL 的语义提示 | AST + catalog | info | 已实现；明确 `pg_catalog.count` 的直接列，结合 catalog 可空性与外连接 NULL 扩展；未解析的同名函数降级，不替换为 count(*) |
| `PG.NULLABLE_SUM_RESULT` | MySQL `语句.016`, `语句.031` | SUM 空输入或全 NULL 输入返回 NULL | AST + catalog | info | 已实现；明确 `pg_catalog.sum` 和内建直接输入类型；区分普通非空分组、FILTER、外连接可空侧及非空回退；窗口聚合及含 FILTER/内部 ORDER 的相关聚合降级，不自动添加 COALESCE |
| `PG.REDUNDANT_DISTINCT` | MySQL `语句.020` | 单物理关系投影含可证明的 NULL 安全唯一键 | AST + catalog | info | 已实现；校验 valid/ready/live、立即检查唯一性、非 partial/expression 的完整唯一搜索键及精确 opclass/collation 证据；JOIN 放大、继承、分组集和未知输出降级，不输出去重改写 |
| `PG.DUPLICATE_OUTPUT_ALIAS` | MySQL `语句.021` | 同 SELECT 列表重复显式输出别名 | AST | notice | 已实现；按 PostgreSQL 标识符规范化与 query block 隔离；不自动重命名输出字段 |
| `PG.DATE_LITERAL_IMPLICIT_CAST` | MySQL `语句.026` | 日期时间列与未显式定型的字符串比较 | AST + catalog | warning | 已实现；只使用精确绑定的 date/timestamp/timestamptz 列及可证明的内建运算符解析，保留 DateStyle、TimeZone 与类型解析复核；不回显字面量，不生成转换 SQL |
| `PG.DML_AFFECTED_ROWS_EXCEEDS` | MySQL `DML.010`, `DML.013`；Bytebase | UPDATE/DELETE 估算影响行数超过阈值 | AST + bound catalog + EXPLAIN | critical | 已实现；默认严格 >1000 行，按 query block 匹配唯一 ModifyTable 的直接输入，覆盖数据修改 CTE；不读 RETURNING 输出，不累加子扫描；UPDATE FROM/DELETE USING、多修改输入和歧义目标降级；估算不代表实际影响行数，不执行 DML |
| `PG.TRUNCATE_STATEMENT` | MySQL `DML.017`, `安全.004` | TRUNCATE 数据删除与强锁风险 | AST；catalog 可增强 | critical | 已实现；通过 AnalyzeDDL 审查每个显式目标，说明事务可回滚但取得 ACCESS EXCLUSIVE 锁；不自动替换为 DELETE，隐式扩展范围仍需复核 |
| `PG.DROP_COLUMN` | MySQL `DDL.010`, `DDL.037`, `列.032`；Squawk | 删除列及应用兼容性风险 | AST；catalog 可增强 | critical | 已实现；AnalyzeDDL 识别 ALTER TABLE DROP COLUMN，补充可见 catalog 依赖；缺证据不表示无依赖，不生成 CASCADE |
| `PG.DROP_TABLE` | MySQL `DDL.031`；Squawk | 删除表 | AST；catalog 可增强 | critical | 已实现；AnalyzeDDL 支持多个显式目标，IF EXISTS 仍报告意图；缺失对象保留 AST 诊断，临时表仍为 critical |
| `PG.DROP_DATABASE` | MySQL `DDL.023`；Squawk | 删除数据库 | AST | critical | 已实现；AnalyzeDDL 只报告语句意图，不查询或枚举数据库对象 |
| `PG.ALTER_COLUMN_TYPE` | MySQL `DDL.028`, `列.031`, `列.036`；Squawk | 修改列类型可能重写或改变值 | AST；catalog 可增强 | critical | 已实现；AnalyzeDDL 区分 USING、typmod 与可获得的类型转换证据；不保证 binary coercion 必然免重写，不执行表达式或生成转换 SQL |
| `PG.DROP_CONSTRAINT` | MySQL `DDL.008`, `DDL.036`, `DDL.038` | 删除约束或移除 NOT NULL | AST；catalog 可增强 | critical | 已实现；AnalyzeDDL 区分可证明的 PK/UNIQUE/FK/CHECK 等类别及 DROP NOT NULL，补充可见依赖；未知约束不误称删除索引 |
| `PG.DISTINCT_ON_ORDER_MISMATCH` | PostgreSQL 专属 | DISTINCT ON 与 ORDER BY 左端不匹配 | AST | critical | 已实现；比较折叠后的表达式 fingerprint，忽略 ASC/DESC/NULLS；无 ORDER BY 交给 `PG.DISTINCT_ON_WITHOUT_ORDER`；前缀匹配即使缺少 tie-breaker 也不报 critical；不生成 ORDER BY 改写 |
| `PG.INVALID_INDEX` | PostgreSQL 专属 | catalog 中存在 invalid 索引 | catalog | critical | 已实现；查询 Analyze 在关系快照 `Valid==false` 时报告；缺 catalog 不报；不自动 DROP/REINDEX |
| `PG.COPY_SERVER_FILE` | PostgreSQL 专属 | COPY 读写服务器文件 | AST | critical | 已实现；AnalyzeDDL；STDIN/STDOUT 不报；不打开路径、不执行 COPY |
| `PG.COPY_PROGRAM` | PostgreSQL 专属 | COPY PROGRAM 在服务器执行命令 | AST | critical | 已实现；AnalyzeDDL；不回显命令文本、不执行 |
| `PG.VACUUM_FULL_LOCK` | PostgreSQL 专属 | VACUUM FULL 重写与 ACCESS EXCLUSIVE | AST；catalog 可增强 | critical | 已实现；AnalyzeDDL 只接受 VACUUM FULL；不自动改成普通 VACUUM |
| `PG.SET_LOGGED_UNLOGGED_REWRITE` | PostgreSQL 专属 | SET LOGGED/UNLOGGED 重写 | AST；catalog 可增强 | critical | 已实现；AnalyzeDDL；不改写持久性 |
| `PG.TRUNCATE_CASCADE` | PostgreSQL 专属 | TRUNCATE CASCADE 扩大删除范围 | AST；catalog 可增强 | critical | 已实现；与 `PG.TRUNCATE_STATEMENT` 并存；无 CASCADE 不报；不生成 CASCADE |
| `PG.DROP_CASCADE` | PostgreSQL 专属 | DROP CASCADE 删除依赖对象 | AST；catalog 可增强 | critical | 已实现；DROP TABLE CASCADE 与 `PG.DROP_TABLE` 并存；无 CASCADE 的非表 DROP 仍拒绝；不生成 CASCADE |
| `PG.PARTITIONED_INDEX_CONCURRENTLY` | PostgreSQL 专属 | 分区父表 CREATE INDEX CONCURRENTLY | AST + catalog | critical | 已实现；仅当 catalog `relkind=p`；无 catalog 不报；不执行逐分区构建 |
| `PG.REFRESH_MATVIEW_CONCURRENTLY_INVALID` | PostgreSQL 专属 | CONCURRENTLY refresh 缺少合格 UNIQUE | AST；catalog 可增强 | critical | 已实现；无 catalog 只提示必须核实 UNIQUE，不宣称缺失；catalog 有 PK/UNIQUE 则抑制 |
| `PG.EXPRESSION_INDEX_VOLATILITY` | PostgreSQL 专属 | 索引表达式含非 IMMUTABLE 函数 | AST | critical | 已实现；只证明已知 builtin（random/now/current_* /nextval 等）；未知用户函数无 catalog 不报；lower/abs 不报 |
| `PG.INDEX_TUPLE_TOO_WIDE` | PostgreSQL 专属 | 索引键可能超过 B-tree 元组限制 | AST + catalog | critical | 已实现；btree/默认方法；text/bytea/json/jsonb/xml 或 varchar/char typmod-4>2704 或已知宽度和>2704；INCLUDE 计入；无 catalog 或 GIN/GiST/Hash 不报 |
| `PG.PARTITION_KEY_MISSING_FROM_UNIQUE` | PostgreSQL 专属 | 分区表唯一约束未含分区键 | AST + catalog | critical | 已实现；CREATE UNIQUE INDEX / ADD PRIMARY KEY/UNIQUE；表达式分区键不报；无 catalog 或不分区不报 |
| `PG.CREATE_EXTENSION_TRUST_BOUNDARY` | PostgreSQL 专属 | CREATE EXTENSION 信任边界 | AST | critical | 已实现；AnalyzeDDL 始终报告；不执行扩展脚本 |
| `PG.SECURITY_DEFINER_UNSAFE_SEARCH_PATH` | PostgreSQL 专属 | SECURITY DEFINER 未固定 search_path | AST | critical | 已实现；CREATE FUNCTION/PROCEDURE；已 SET search_path 或 INVOKER 不报；不改写函数 |
| `PG.UNLOGGED_DURABILITY` | PostgreSQL 专属 | 业务表使用 UNLOGGED | AST；catalog 可增强 | critical | 已实现；CREATE UNLOGGED TABLE 与 ALTER SET UNLOGGED；SET LOGGED 不报此规则 |
| `PG.RLS_ENABLED_WITHOUT_POLICY` | PostgreSQL 专属 | 启用 RLS 后没有适用 policy | AST；catalog/batch 可抑制 | critical | 已实现；AnalyzeDDL 单语句在无 policy 时报告；AnalyzeDDLBatch 同批次 CREATE POLICY 抑制 |
| `PG.CONCURRENT_INDEX_IN_TRANSACTION` | PostgreSQL 专属 | CONCURRENTLY 位于显式事务块 | batch AST | critical | 已实现；AnalyzeDDLBatch；CREATE/DROP INDEX CONCURRENTLY 与 REINDEX CONCURRENTLY |
| `PG.TRANSACTION_LEFT_OPEN` | PostgreSQL 专属 | 批次 BEGIN 后无 COMMIT/ROLLBACK | batch AST | critical | 已实现；AnalyzeDDLBatch；SAVEPOINT 不是事务结束 |
| `PG.ENUM_VALUE_USED_BEFORE_COMMIT` | PostgreSQL 专属 | 新 enum 值在同事务中使用 | batch AST | critical | 已实现；后续语句需同时出现新标签与类型名 |
| `PG.REPLICA_IDENTITY_MISSING` | PostgreSQL 专属 | 发布表缺少 replica identity | catalog | critical | 已实现；无 publication 不报；DEFAULT+主键或 FULL/INDEX 抑制 |
| `PG.WINDOW_ORDER_REQUIRED` | PostgreSQL 专属 | `row_number`、排名、lead/lag 等窗口函数没有窗口 ORDER BY | AST | warning | 已实现；只报告可证明缺少窗口 ORDER BY；不猜测业务排序键，不生成改写 |
| `PG.WINDOW_FRAME_SURPRISE` | PostgreSQL 专属 | `last_value`/`nth_value` 使用隐式默认 frame | AST | warning | 已实现；默认 frame 终点是当前 peer group；显式 frame 不报；不自动补 frame |
| `PG.WINDOW_PARTITION_TOO_LARGE` | PostgreSQL 专属 | WindowAgg 输入估算过大 | AST + EXPLAIN | warning | 已实现；默认输入达到 `LargeSortRows`（10000）；无 PARTITION BY 本身不报；估算不是 spill 或耗时 |
| `PG.LATERAL_HIGH_FREQUENCY` | PostgreSQL 专属 | LATERAL 被规划为高外侧基数 Nested Loop | AST + EXPLAIN | warning | 已实现；默认外侧 ≥1000 行；内侧 Index Scan 小点查不报；Hash/Merge Join 不报；不假定无法去相关 |
| `PG.DATA_MODIFYING_CTE` | PostgreSQL 专属 | WITH 中包含 INSERT/UPDATE/DELETE/MERGE | AST | warning | 已实现；提示同一快照、执行一次和 RETURNING；不自动拆分事务 |
| `PG.REUSED_MATERIALIZED_CTE` | PostgreSQL 专属 | 多次引用的 MATERIALIZED CTE 仍被 Filter | AST + EXPLAIN | warning | 已实现；要求引用 ≥2 且 CTE Scan 有 Filter；不自动移除 MATERIALIZED |
| `PG.NOT_MATERIALIZED_RECOMPUTATION` | PostgreSQL 专属 | 多次引用的 NOT MATERIALIZED CTE 重复 CTE Scan | AST + EXPLAIN | warning | 已实现；要求引用 ≥2 且计划中同名 CTE Scan ≥2；无 CTE Scan 的完全内联不报 |
| `PG.VOLATILE_FUNCTION_FILTER` | PostgreSQL 专属 | WHERE/HAVING/JOIN ON 含已知 VOLATILE 函数 | AST | warning | 已实现；覆盖 random/clock_timestamp/timeofday/nextval/setval/pg_sleep；now()/current_* 等 STABLE 不报；投影不报；未知用户函数不报 |
| `PG.CTID_REFERENCE` | PostgreSQL 专属 | 应用 SQL 依赖 `ctid` 作为持久行标识 | AST | warning | 已实现；允许受控批处理场景说明；不自动改成主键 |
| `PG.INSERT_SELECT_ROWS_EXCEEDS` | MySQL `DML.016`, `DML.023`；Bytebase | INSERT SELECT 估算写入行数超过阈值 | AST + EXPLAIN | warning | 已实现；默认严格 >1000 行；只匹配唯一 ModifyTable Insert 的 Outer 输入；VALUES 不报；估算不是实际写入行数，不执行 INSERT |
| `PG.UPDATE_KEY_COLUMN` | MySQL `DML.015`, `DML.022`, `DML.026` | UPDATE 修改主键、唯一键或索引键 | AST + catalog | warning | 已实现；匹配 live/valid 普通索引键，不含 INCLUDE 与 expression index；提示 HOT、外键和 replica identity；不宣称死锁，不生成改写 |
| `PG.DDL_ON_LARGE_RELATION` | MySQL `DDL.001`；Bytebase | 大表上的重写或强锁 DDL | AST + catalog | critical | 已实现；AnalyzeDDL；关系估算达到 `LargeTableRows`（默认 10000） |
| `PG.RENAME_COLUMN` | MySQL `DDL.025` | 列重命名 | AST | warning | 已实现；AnalyzeDDL RENAME COLUMN；不生成改名 DDL |
| `PG.RENAME_TABLE` | MySQL `DDL.025` | 表重命名 | AST | warning | 已实现；AnalyzeDDL RENAME；不生成改名 DDL |
| `PG.TABLE_WITHOUT_PRIMARY_KEY` | MySQL `DDL.040` | 新表没有主键 | AST | warning | 已实现；AnalyzeDDL CREATE TABLE；允许无键表例外需人工复核 |
| `PG.PRIMARY_KEY_TOO_WIDE` | MySQL `索引.006` | 主键列过多 | AST | warning | 已实现；默认 ≥5 列 |
| `PG.DUPLICATE_INDEX` | MySQL `索引.005` | 完全重复索引 | catalog | warning | 已实现；比较键、INCLUDE、谓词、opclass、唯一性；不删除索引 |
| `PG.INDEX_COUNT_EXCEEDS` | MySQL `索引.012` | 单表索引数超阈值 | catalog | warning | 已实现；默认 >16 个 live 索引 |
| `PG.INDEX_KEY_COUNT_EXCEEDS` | MySQL `索引.011` | 单索引列过多 | AST + catalog | warning | 已实现；默认键 >8 或 INCLUDE >16；CREATE INDEX 亦检查 |
| `PG.FOREIGN_KEY_WITHOUT_CHILD_INDEX` | MySQL `DDL.014` | 外键引用列缺索引证明 | AST | warning | 已实现；AnalyzeDDL ADD FOREIGN KEY；不证明已有二级索引 |
| `PG.ADD_VOLATILE_DEFAULT_REWRITE` | Squawk | 现有表加 VOLATILE default 列 | AST | warning | 已实现；AnalyzeDDL ADD COLUMN |
| `PG.ADD_GENERATED_STORED_REWRITE` | Squawk | 现有表加 stored generated column | AST | warning | 已实现；AnalyzeDDL ADD COLUMN |
| `PG.SET_NOT_NULL_BLOCKING` | Squawk | 大表 SET NOT NULL | AST + catalog | critical | 已实现；大表门槛使用 `LargeTableRows`（默认 10000） |
| `PG.CONSTRAINT_MISSING_NOT_VALID` | Squawk | 大表 ADD CHECK/FK 未用 NOT VALID | AST + catalog | warning | 已实现；PK/UNIQUE 不套用 |
| `PG.VALIDATE_CONSTRAINT_REQUIRED` | Squawk | NOT VALID 后无 VALIDATE | batch | warning | 已实现；AnalyzeDDLBatch |
| `PG.UNIQUE_CONSTRAINT_BLOCKING_BUILD` | Squawk | 大表阻塞式唯一索引 | AST + catalog | critical | 已实现；非 CONCURRENTLY 的 UNIQUE |
| `PG.CREATE_INDEX_NOT_CONCURRENTLY` | Squawk | 大表 CREATE INDEX 未 CONCURRENTLY | AST + catalog | critical | 已实现 |
| `PG.DROP_INDEX_NOT_CONCURRENTLY` | Squawk | 大表 DROP INDEX 未 CONCURRENTLY | AST + catalog | critical | 已实现 |
| `PG.REINDEX_NOT_CONCURRENTLY` | Squawk | REINDEX 未 CONCURRENTLY | AST + catalog | critical | 已实现 |
| `PG.DETACH_PARTITION_NOT_CONCURRENTLY` | Squawk | DETACH 未 CONCURRENTLY | AST | warning | 已实现 |
| `PG.ATTACH_PARTITION_WITHOUT_BOUND_CHECK` | Squawk | ATTACH 前缺少边界 CHECK 证明 | AST | warning | 已实现；只提示可能扫描 |
| `PG.REFRESH_MATVIEW_BLOCKING` | Squawk | REFRESH 未 CONCURRENTLY | AST | warning | 已实现 |
| `PG.CLUSTER_BLOCKING` | Squawk | CLUSTER 重写与强锁 | AST | critical | 已实现 |
| `PG.SET_TABLESPACE_REWRITE` | Squawk | SET TABLESPACE 重写 | AST | critical | 已实现 |
| `PG.MIGRATION_TIMEOUT_MISSING` | Squawk | 迁移未设 timeout | batch | warning | 已实现；AnalyzeDDLBatch |
| `PG.TRANSACTION_NESTING` | Squawk | 嵌套 BEGIN | batch | warning | 已实现 |
| `PG.DOMAIN_CONSTRAINT_BLOCKING` | Squawk | domain 加约束 | AST | warning | 已实现 |
| `PG.IDENTITY_RANGE_TOO_SMALL` | PostgreSQL 专属 | smallint/integer identity 容量风险 | catalog | warning | 已实现；用关系行数作代理，缺 sequence last_value |
| `PG.TIME_WITH_TIME_ZONE` | Squawk | 使用 timetz | AST | warning | 已实现；查询 CAST 与 CREATE TABLE |
| `PG.MONEY_TYPE` | Squawk | 使用 money | AST | warning | 已实现 |
| `PG.NULLABLE_UNIQUE_SEMANTICS` | PostgreSQL 专属 | nullable UNIQUE 多个 NULL | catalog | warning | 已实现；NULLS NOT DISTINCT 不报 |
| `PG.FOREIGN_KEY_ACTION_RISK` | PostgreSQL 专属 | FK CASCADE/SET NULL/SET DEFAULT | AST | warning | 已实现；AnalyzeDDL |
| `PG.DEFAULT_PARTITION_GROWTH` | PostgreSQL 专属 | 大表存在 default partition | catalog | warning | 已实现；用父表行数，缺分区自身统计 |
| `PG.PARTITION_COUNT_EXCEEDS` | PostgreSQL 专属 | 叶分区过多 | catalog | warning | 已实现；默认 >64 |
| `PG.REPLICA_IDENTITY_FULL_COST` | PostgreSQL 专属 | 大表 REPLICA IDENTITY FULL | catalog | warning | 已实现；默认 ≥10000 行 |
| `PG.QUOTED_MIXED_CASE_IDENTIFIER` | PostgreSQL 专属 | quoted mixed-case 名称 | AST | warning | 已实现；不重命名 |
| `PG.IDENTIFIER_TOO_LONG` | PostgreSQL 专属 | 标识符超过 63 字节 | AST | warning | 已实现 |
| `PG.PUBLIC_EXECUTE_SECURITY_DEFINER` | Squawk | SECURITY DEFINER 默认 PUBLIC EXECUTE | AST | warning | 已实现；AnalyzeDDL |
| `PG.RLS_OWNER_BYPASS` | PostgreSQL 专属 | 启用 RLS 未 FORCE | AST | warning | 已实现；AnalyzeDDL |
| `PG.GRANT_TO_PUBLIC` | PostgreSQL 专属 | GRANT TO PUBLIC | AST | warning | 已实现 |
| `PG.ROWS_REMOVED_BY_FILTER` | pganalyze | Seq Scan Filter 丢大量行 | caller ANALYZE | warning | 已实现；Index Scan 交给 `PG.INEFFICIENT_INDEX_FILTER` |
| `PG.JOIN_FILTER_DISCARDS_MANY` | pganalyze | Join Filter 丢大量行对 | caller ANALYZE | warning | 已实现 |
| `PG.CTE_SCAN_HIGH_LOOPS` | pganalyze | CTE Scan 高频重复读 | caller ANALYZE | warning | 已实现 |
| `PG.PARTITION_FANOUT` | pganalyze | Append 子计划过多 | EXPLAIN | warning | 已实现；默认 ≥32 个子计划 |
| `PG.GATHER_SINGLE_NODE_BOTTLENECK` | pganalyze | Gather 后单进程处理大量数据 | caller ANALYZE | warning | 已实现 |
| `PG.HIGH_TEMP_IO` | pganalyze | 大量 temp blocks | caller ANALYZE | warning | 已实现；定位 sort/hash/materialize |
| `PG.HIGH_SHARED_BUFFER_READS` | pganalyze | 相对输出行数 buffer 访问过高 | caller ANALYZE | warning | 已实现 |
| `PG.TRIGGER_EXECUTION_OVERHEAD` | pganalyze | 触发器累计耗时/调用过高 | caller ANALYZE | warning | 已实现；只读计划 Trigger 统计 |

### 实现边界

索引与特殊候选：

- 所有 PostgreSQL index action 都由结构化设计渲染，仍需使用 PostgreSQL 原生 EXPLAIN、shadow 环境或真实测试验证。
- 已有一般 B-tree 前缀和覆盖列会抑制冗余建议；partial/expression index 不被当作一般谓词的等价覆盖。
  索引建议同时提示存储与写入维护成本。
- `PG.EXPRESSION_INDEX_CANDIDATE`、`PG.PARTIAL_INDEX_CANDIDATE`、`PG.TRGM_LIKE_CANDIDATE` 只覆盖单查询块的普通物理关系和
  精确匹配的 Seq Scan/Parallel Seq Scan，关系估算至少 1000 行；CTE、子查询、集合运算、分区和未知已有
  expression/partial 覆盖保守跳过。`lower(text)` 使用平均宽度 (0,2704] 字节筛选，不保证所有实际索引项均满足大小限制。
  不支持任意函数表达式、业务值 partial predicate、OR/NOT 蕴含、显式 LIKE ESCAPE、similarity/regex 候选。
  证据缺失的已识别候选只带解释，`Action == nil`。函数/扩展/确定性 collation 证明按需通过一次只读 catalog 查询收集，
  不进入共享缓存；partial 候选复用已有统计，不新增采样。新候选不传入普通列 B-tree 成本模型或 HypoPG what-if，
  不提供预期收益数字。

DDL 与治理入口：

- DDL 使用 `AnalysisAgent.AnalyzeDDL(ctx, sql, ...)`，一次接收一条语句；`AnalyzeStatic`、`Analyze`、`Explain` 的既有
  query/DML 解析契约不变。空 DSN 可审查语句意图；connected agent 使用只读 catalog 增强证据，不会执行输入 DDL、
  对 DDL 运行 EXPLAIN、采样或进入 what-if。
- `ParseDDL` 除原 critical 集合外，还接受普通 `CREATE TABLE`、非并发 `DROP INDEX`、`RENAME`、`GRANT`、`CLUSTER`、
  `SET` lock/statement timeout、`CREATE DOMAIN`，以及 ALTER TABLE 的 ADD COLUMN、SET NOT NULL、ATTACH/DETACH PARTITION、
  SET TABLESPACE、ENABLE/FORCE RLS、ADD CHECK/FOREIGN KEY。仍拒绝 SELECT/DML、非 FULL 的 VACUUM 和三段库名。
- `PG.DISTINCT_ON_ORDER_MISMATCH`、`PG.INVALID_INDEX`、`PG.REPLICA_IDENTITY_MISSING` 走默认 Registry。
  `PG.RLS_ENABLED_WITHOUT_POLICY` 走 `AnalyzeDDL` / `AnalyzeDDLBatch`。
  `PG.CONCURRENT_INDEX_IN_TRANSACTION`、`PG.TRANSACTION_LEFT_OPEN`、`PG.ENUM_VALUE_USED_BEFORE_COMMIT` 仅走 `AnalyzeDDLBatch`。
  `PG.MIGRATION_TIMEOUT_MISSING`、`PG.TRANSACTION_NESTING`、`PG.VALIDATE_CONSTRAINT_REQUIRED` 由 `AnalyzeDDLBatch` 审查批次顺序。
  `Analyze` / `AnalyzeStatic` / `AnalyzeDDL` 的 one-statement 契约不变。
- critical 与 warning DDL/治理规则都只返回诊断和解释，不生成可执行 action。DDL catalog 快照仅用于本次请求，不写入共享 metadata cache。
  依赖按 catalog 对象地址去重，展示总数和最多 5 项直接依赖；PK/UNIQUE/EXCLUSION 包含其 backing index 上的依赖，
  FK 的 `conindid` 不被当作自身索引。`DROP NOT NULL` 单独使用 `attnotnull`，不把整列依赖归给非空约束。
  未知类型转换、动态 SQL 和数据库外部依赖不作安全证明。
- 三段 `database.schema.relation` 名由 DDL 入口明确拒绝。混合 ALTER 中的非支持子命令返回 `PARTIAL` 和 `UNKNOWN_AST_NODE`；
  catalog 收集失败时保留 AST critical 告警并返回 `PARTIAL`、`METADATA_UNAVAILABLE`（`METADATA` 阶段、`ddl_catalog` feature），
  context 取消和 deadline 错误仍直接返回。`METADATA_UNAVAILABLE` 是公共诊断 code。

DQL/DML 与 catalog warning：

- `PG.WINDOW_PARTITION_TOO_LARGE`、`PG.LATERAL_HIGH_FREQUENCY`、`PG.REUSED_MATERIALIZED_CTE`、`PG.NOT_MATERIALIZED_RECOMPUTATION` 和 `PG.INSERT_SELECT_ROWS_EXCEEDS` 需要 AST 与估算 EXPLAIN；缺计划不报。
- `PG.VOLATILE_FUNCTION_FILTER` 只证明已知 builtin VOLATILE 函数；`now()` 等 STABLE 函数不报。
- `PG.UPDATE_KEY_COLUMN` 需要 catalog 索引键；缺 catalog 或 expression index 不报。
- `PG.IDENTITY_RANGE_TOO_SMALL` 在缺少 sequence `last_value` 时用关系行数作容量代理。`PG.DEFAULT_PARTITION_GROWTH` 用父表行数，没有默认分区自身统计。
- `PG.FOREIGN_KEY_WITHOUT_CHILD_INDEX` 在 `ADD FOREIGN KEY` 时提示复核，不证明已有二级索引。本组不生成可执行 action。

运行时计划：

- 普通 `Analyze()` 仍只执行不带 `ANALYZE` 的 JSON EXPLAIN。`PG.PARTITION_FANOUT` 使用估算计划，可在普通 `Analyze` 中触发。
- 依赖 Actual Loops/Rows/Buffers/Trigger 的规则只消费 `AnalyzeRuntimePlan` 的调用方 JSON，分析器不得为获得实际值而执行用户 SQL。
- `PG.ROWS_REMOVED_BY_FILTER` 只覆盖 Seq/Parallel Seq/Foreign/Function Scan；Index Scan 残留过滤仍由 `PG.INEFFICIENT_INDEX_FILTER` 处理。

## 已通过其他诊断覆盖：1 项

`PG.STALE_OR_MISSING_STATS` 由 `STATISTICS_MISSING`、`STATISTICS_STALE`、`STATISTICS_TARGET_DISABLED`、
`PARTITION_STATISTICS_STALE` 覆盖。分析器不会自行执行 ANALYZE。

## 级别与证据边界

公共契约使用五级整数：`info=0` 表示中性事实或探索性候选；`notice=1` 表示非阻断的编码风格、
可读性和团队规范；`warning=2` 表示静态风险或需要结合规模、负载、版本和业务语义整改的隐患；
`error=3` 表示已有规模或计划证据支持的严重性能缺陷；`critical=4` 表示可证明的结果错误、破坏性
数据变更、数据丢失、权限提升、迁移失败或高风险阻塞。默认级别可由部署策略覆盖，但不能仅因为
SQL 命中某种语法就推断查询一定慢。

“大表、大扫描、大排序”由 Agent 创建时的 `analysis.DiagnosticPolicy` 统一定义，不属于
方言 `RulePolicy`。默认包含式下界依次为 10000、1000、10000 行；可通过
`postgresql.WithAgentConfig` 中的 `DiagnosticPolicy` 修改。零值在构造时补默认值，负值非法；策略及 override map
会深拷贝并冻结，对该 Agent 的所有请求生效，不使用包级可变全局变量。最终严重级别覆盖可按稳定
Issue Type 或 Rule 名配置，同时命中时 Type 优先。
处理顺序固定为规则基础级别、metadata/EXPLAIN/runtime 动态定级、合并去重、最终策略覆盖。

证据层含义：`AST` 只使用 SQL 文本；`catalog` 使用类型、约束、索引、统计信息和表规模；`EXPLAIN`
只使用 PostgreSQL 原生估算计划；`ANALYZE` 只消费调用方提供的既有 `EXPLAIN (ANALYZE, BUFFERS)`；
`batch` 使用同一迁移文件或事务中的语句顺序。需要多个证据层时用 `+` 连接。

后续实现仍按证据分层：语法和确定性问题进入 AST 层；类型、索引、约束、选择率和表规模问题进入
catalog 层；扫描、JOIN、排序、聚合和物化行为进入 EXPLAIN/ANALYZE 或 combined 层；迁移顺序与
事务规则进入 batch 层。规则必须先添加正例、反例、边界和版本测试，再改变本表状态。MySQL 专属语法
和行为不会直接移植到 PostgreSQL。未实现规划项和发布阻塞项的执行顺序以
`codex/postgresql-migration-archive` 分支中的 `postgresql_remaining_work.md` 为准。

## 未实现：37 项

这些规则迁移的是数据库无关的风险或审核策略，不复用 MySQL AST、阈值和结论。MySQL 专属的字符集、
`UNSIGNED`、存储引擎、`AUTO_INCREMENT`、`FORCE INDEX`、`filesort`、DML `ORDER BY/LIMIT` 等规则不迁移。
DDL、batch、policy、workload、samples 等证据尚需对应基础能力，不能仅增加 AST 提示就视为完成规划要求。

### DML、DDL、Schema 与治理：19 项

本分类 critical 与 warning 规则已实现；下列 19 条 info 仍为规划状态。

| 名字 | 规则 | 参考 | 级别 | 证据层 | 实现约束 |
|---|---|---|---|---|---|
| `PG.MULTIPLE_ALTER_SAME_TABLE` | 迁移批次对同表发出多条 ALTER | MySQL `DDL.011`, `DDL.013`；Bytebase | info | batch | 合并可能减少锁获取，也可能延长单次锁持有；只给审查信号 |
| `PG.TABLE_COLUMN_COUNT_EXCEEDS` | 表列数超过阈值 | MySQL `表.013`, `表.014`, `Schema.006` | info | AST + catalog | 阈值可配置；只提示 tuple width、TOAST 和维护复杂度，不直接要求拆表 |
| `PG.TOO_MANY_LARGE_COLUMNS` | 表包含过多 text/bytea/json/jsonb/array 等潜在 TOAST 列 | MySQL `表.015`, `Schema.002` | info | AST + catalog | 使用实际平均宽度和 TOAST 统计时提高置信度；类型本身不构成错误 |
| `PG.ALL_COLUMNS_NULLABLE` | 新表全部业务列可空 | MySQL `Schema.003`, `Schema.005` | info | AST | 作为数据建模复核项；不得机械添加 NOT NULL/default |
| `PG.MULTIVALUE_SCALAR_COLUMN` | 单列以分隔字符串存储多值的可疑模式 | MySQL `Schema.004` | info | catalog + samples | 仅在允许采样且证据充分时报告；不得泄露样本值或把数组类型误判为字符串模式 |
| `PG.REQUIRED_COLUMN_MISSING` | 表缺少策略规定的审计/租户列 | MySQL `DDL.017`, `列.026`；Bytebase | info | AST + catalog | 完全配置驱动，不内置 `id`、`created_at` 等业务假设 |
| `PG.TABLE_COMMENT_MISSING` | 表缺少 COMMENT | MySQL `DDL.041`, `表.010`；Bytebase | info | AST + catalog | 团队规范；不能宣称影响执行性能 |
| `PG.COLUMN_COMMENT_MISSING` | 列缺少 COMMENT | MySQL `DDL.006`, `列.023`；Bytebase | info | AST + catalog | 团队规范；区分迁移批次稍后添加的 COMMENT ON |
| `PG.TABLE_NAMING_CONVENTION` | 表名不符合可配置命名规则 | MySQL `命名.009`, `表.012`；Bytebase | info | AST | 默认不强制具体正则；保留原始引用供展示 |
| `PG.COLUMN_NAMING_CONVENTION` | 列名不符合可配置命名规则 | MySQL `命名.002`, `列.018`；Bytebase | info | AST | 默认不强制具体正则；不自动重命名公开 schema |
| `PG.INDEX_NAMING_CONVENTION` | 索引名不符合可配置命名规则 | MySQL `索引.030`, `索引.031`；Bytebase | info | AST | PostgreSQL 名字作用域和 63-byte 截断规则单独处理 |
| `PG.CONSTRAINT_NAMING_CONVENTION` | PK/UK/FK/CHECK 名不符合模板 | MySQL `索引.014`, `索引.015`；Bytebase | info | AST | 按约束类别独立配置；不能套用 MySQL 固定 PRIMARY 名 |
| `PG.KEYWORD_IDENTIFIER` | 使用 PostgreSQL 关键字作为标识符 | MySQL `命名.007`, `命名.008`；SQLFluff RF04 | info | AST | 使用目标 PostgreSQL 版本关键字表；保留合法 quoted identifier |
| `PG.IDENTIFIER_SPECIAL_CHARACTERS` | 标识符含空白或策略禁止字符 | MySQL `命名.005`；SQLFluff RF05 | info | AST | 仅作为可配置风格规则，不把合法 quoted identifier 报为语法错误 |
| `PG.EXPLICIT_ALIAS_STYLE` | 表或列表达式别名未遵循显式 AS 策略 | MySQL `命名.001`；SQLFluff AL01-AL03 | info | AST | PostgreSQL 表别名的 AS 可选；只做一致性提示，不修改结果列名 |
| `PG.UNUSED_RELATION_ALIAS` | 声明别名后从未通过该别名引用 | SQLFluff AL05 | info | AST | 未限定列可能仍来自该表时不判定“表未使用” |
| `PG.REDUNDANT_INDEX_PREFIX` | 一个 B-tree 索引被更长索引安全覆盖 | MySQL `索引.005`, `索引.020` | info | catalog + stats | PostgreSQL 并非所有前缀都等价；考虑排序方向、opclass、谓词、唯一性、INCLUDE 与使用率 |
| `PG.LOW_SELECTIVITY_INDEX` | 索引前缀区分度低且工作负载收益不足 | MySQL `索引.016`-`索引.018` | info | catalog + stats + EXPLAIN | 低 NDV 不等于无用；考虑 partial index、bitmap scan、排序和 index-only scan |
| `PG.UNUSED_INDEX` | 非约束索引在足够观察窗口内无扫描 | MySQL `索引.020` 的冗余治理；pganalyze | info | catalog + stats | 需要统计重置时间和完整工作负载窗口；绝不自动删除 |

### 查询语义与 PostgreSQL 表达式：5 项

| 名字 | 规则 | 级别 | 证据层 | 实现约束 |
|---|---|---|---|---|
| `PG.ORDER_SENSITIVE_AGG_WITHOUT_ORDER` | `array_agg`、`string_agg`、`json[b]_agg` 等未指定聚合内 ORDER BY | info | AST + catalog | 仅提示元素顺序未定义；不得为无序业务强加排序成本 |
| `PG.UNUSED_CTE` | CTE 定义未被主语句或其他 CTE 引用 | info | AST | 数据修改 CTE 即使无引用也会执行，绝不能当作 unused 删除 |
| `PG.SYSTEM_COLUMN_REFERENCE` | 应用 SQL 投影或持久化 PostgreSQL system column | info | AST + catalog | 区分诊断查询与业务接口；`tableoid` 的分区用途可作为例外 |
| `PG.SKIP_LOCKED_INCONSISTENT_VIEW` | 行锁使用 SKIP LOCKED | info | AST | 适合队列消费者但不提供一致视图；不建议移除并发控制语义 |
| `PG.NOWAIT_LOCK_FAILURE` | 行锁使用 NOWAIT | info | AST | 提示调用方必须处理 lock_not_available；不建议改成等待 |

### 在线迁移、并发索引与约束：1 项

| 名字 | 规则 | 级别 | 证据层 | 实现约束 |
|---|---|---|---|---|
| `PG.ROBUST_DDL_GUARD` | 可重试迁移缺少适用的 IF EXISTS/IF NOT EXISTS | info | AST | 参考 Squawk `prefer-robust-stmts`；guard 可能掩盖 schema 不一致，默认不自动修复 |

### PostgreSQL 类型、索引、分区与复制：8 项

| 名字 | 规则 | 级别 | 证据层 | 实现约束 |
|---|---|---|---|---|
| `PG.PREFER_IDENTITY_OVER_SERIAL` | 新 schema 使用 serial/bigserial 而非 identity | info | AST | serial 合法且广泛使用；作为 ownership/标准语义提示，不自动迁移现有序列 |
| `PG.TIMESTAMP_WITHOUT_TIME_ZONE` | 跨时区业务列使用 timestamp without time zone | info | AST + policy | 参考 Squawk `prefer-timestamptz`；本地日历时间是合法需求，必须配置适用列范围 |
| `PG.CHAR_TYPE` | 使用 blank-padded `char(n)` | info | AST | 参考 Squawk `ban-char-field`；说明尾随空格比较语义，不能机械改为 text |
| `PG.VARCHAR_LENGTH_POLICY` | 使用无业务约束价值的 varchar(n) | info | AST | 参考 Squawk `prefer-text-field`；长度约束可能是契约，不自动删除 |
| `PG.JSON_INSTEAD_OF_JSONB` | 需要检索/索引的列使用 json 而非 jsonb | info | AST + workload | json 保留输入文本、键顺序和重复键；无工作负载证据不建议改类型 |
| `PG.ARRAY_RELATIONAL_MODEL_REVIEW` | 高频关联/过滤的多值属性使用 array | info | AST + workload | PostgreSQL 数组和 GIN 是合法设计；仅在完整性或关联查询证据充分时建议规范化 |
| `PG.BRIN_CANDIDATE` | 超大且与物理顺序相关的表可评估 BRIN | info | catalog + stats + workload | 需要 correlation、范围谓词和页数；不以 BRIN 取代唯一性或点查 B-tree |
| `PG.SCHEMA_QUALIFICATION_REQUIRED` | DDL/DML 对象名未按策略 schema-qualified | info | AST + session | 结合 search_path；临时表、CTE、别名和内置对象不误报 |

### 安全与权限：0 项

该分类 warning 规则已实现。

### 执行计划与运行时规划规则：4 项

普通 Agent 仍不执行 `EXPLAIN ANALYZE`。下列 info 规则若实现，只消费 `AnalyzeRuntimePlan` 的调用方 JSON。

| 名字 | 规则 | 级别 | 证据层 | 实现约束 |
|---|---|---|---|---|
| `PG.INDEX_ONLY_HEAP_FETCHES` | Index Only Scan 的 Heap Fetches 比例过高 | info | ANALYZE + catalog | 可能由 visibility map、更新频率或 VACUUM 延迟导致；不把 INCLUDE 当唯一解 |
| `PG.PARALLEL_WORKER_SHORTFALL` | Workers Launched 明显少于 Workers Planned | info | ANALYZE | 可能是全局 worker 饱和；单次计划不能证明配置错误 |
| `PG.MEMOIZE_LOW_HIT_RATE` | Memoize 缓存命中率低或 eviction/overflow 高 | info | ANALYZE | 低命中不必然比无 Memoize 差；结合内层成本和内存占用 |
| `PG.JIT_OVERHEAD_DOMINATES` | JIT compilation 时间占短查询总时间比例过高 | info | ANALYZE | 需要 JIT timing 与执行时间；仅给 query/config 复核，不全局关闭 JIT |

## 行业参考与取舍

- [Bytebase SQL Review Rules](https://docs.bytebase.com/sql-review/review-rules)：参考跨数据库命名、DML 行数、
  PostgreSQL concurrent index、NOT VALID、volatile default 等审核项。其“新增带 default 列会重写”描述
  不能脱离版本使用；本表按 PostgreSQL 11+ 的 fast default 与函数 volatility 细分。
- [Squawk Rules](https://squawkhq.com/docs/rules)：参考 PostgreSQL 在线迁移、超时、事务边界、
  constraint、domain、partition、enum 与类型偏好规则。Squawk 也明确声明 lint 通过不等于迁移安全，
  本项目沿用这一限制。
- [pganalyze Query Advisor](https://pganalyze.com/docs/query-advisor/insights) 和
  [EXPLAIN Insights](https://pganalyze.com/docs/explain/insights)：参考 cardinality misestimate、disk spill、
  lossy bitmap、低效 index filter、nested loop 与 stale stats 等计划模式。本项目不复制其阈值或声称
  等价实现。
- [SQLFluff Rules](https://docs.sqlfluff.com/en/stable/reference/rules.html)：只选取 alias、qualification、
  ambiguous output、keyword/special-character identifier 等能稳定落到 PostgreSQL AST 的规则；纯排版、
  大小写和自动格式化规则不纳入优化核心。
- [PostgreSQL 17 CREATE INDEX](https://www.postgresql.org/docs/17/sql-createindex.html)、
  [ALTER TABLE](https://www.postgresql.org/docs/17/sql-altertable.html)、
  [WITH Queries](https://www.postgresql.org/docs/17/queries-with.html)、
  [Date/Time Types](https://www.postgresql.org/docs/17/datatype-datetime.html)、
  [COPY](https://www.postgresql.org/docs/17/sql-copy.html)、
  [CREATE FUNCTION](https://www.postgresql.org/docs/17/sql-createfunction.html) 与
  [Using EXPLAIN](https://www.postgresql.org/docs/17/using-explain.html)：作为 PostgreSQL 语义、锁、版本、
  权限和计划字段的最终依据。

## 附录：分批验证记录

下列记录保留各批补齐时的验证口径，避免把定向单元测试误当成发布验收。未列出的批次不代表已运行全量、
race、benchmark 或真实 PG16/17 矩阵。除另有说明外，已有规则阈值、Golden、fixture、skip 和 timeout 均未改变。

- DQL/DML warning 11 项：`WINDOW_ORDER_REQUIRED`、`WINDOW_FRAME_SURPRISE`、`WINDOW_PARTITION_TOO_LARGE`、`LATERAL_HIGH_FREQUENCY`、`DATA_MODIFYING_CTE`、`REUSED_MATERIALIZED_CTE`、`NOT_MATERIALIZED_RECOMPUTATION`、`VOLATILE_FUNCTION_FILTER`、`CTID_REFERENCE`、`INSERT_SELECT_ROWS_EXCEEDS`、`UPDATE_KEY_COLUMN`。仅运行 parser、optimizer 和 Agent 包离线单元测试；未运行全量、race、benchmark 或真实 PG16/17 测试。
- 其余 47 项 warning：catalog 索引/分区治理、标识符与类型、AnalyzeDDL 迁移/安全，以及 Seq Scan Filter、Join Filter、temp I/O、触发器等 runtime 规则。`ParseDDL` 同步扩大可解析语句。验证命令为 `go test ./pkg/postgresql/parser ./pkg/postgresql/optimizer ./pkg/postgresql -count=1`；未运行全量、race 或真实 PG16/17。

- 剩余 5 条 critical：`AnalyzeDDLBatch` 覆盖事务中的 CONCURRENTLY、未关闭事务、COMMIT 前使用新 enum 值；
  `AnalyzeDDL` / `AnalyzeDDLBatch` 覆盖无 policy 的 ENABLE RLS；connected Analyze 覆盖缺 replica identity 的发布表。
  定向单元测试已通过；在授权的 disposable PostgreSQL 16 上运行了 `TestRemainingCriticalRulesOnRealPostgreSQL`。
  未运行全量、race 或 PG17 矩阵。R1.2 完整 batch 契约仍未完成，本入口只服务上述 critical 规则。
- 「DML、DDL、Schema 与治理」先补齐 7 条 critical，随后补齐 16 条 critical（`PG.DISTINCT_ON_ORDER_MISMATCH` 与
  `PG.INVALID_INDEX` 走 Registry，其余走 AnalyzeDDL）。仅编写并运行定向单元测试，不引用历史真实库结果作为该批证据。
  SQL catalog 查询有 sqlmock 和代码审查证据，当时尚未经真实 PG16/17 验证。
- 「查询、连接与聚合」15 项仅运行 parser、optimizer、Agent 和 metadata/cache 的改动相关离线单元测试；覆盖查询块/别名、
  内建运算符解析、外连接 NULL、分组与聚合、立即唯一性、精确 opclass/collation、继承、索引选择性、分区策略及去重、
  默认英文/中文和 request-level override。新增默认门槛仅用于新过滤规则：关系估算 ≥10000 行、归一化后扫描输出比例 ≤10%；
  分区规则至少 2 个叶分区。索引证据在原有查询中增加内建默认 opclass、精确 collation OID、`indimmediate`，
  关系快照增加 `relhassubclass`，不新增 catalog 请求或采样。
- hash aggregate、expression/partial/trgm 候选仅运行 `Test(SpecialIndex|HashAggregate)` 定向单元测试。
- WHERE 索引三项新增 parser/metadata/计划抑制/语言/并发测试。`tests/postgresql/where_index_integration_test.go`
  提供 PG16/17 真实 catalog 与 connected Analyze 验收入口；该组仅验证编译，未获数据库写入授权，未执行实库测试。
- NOT IN nullability 新增 parser 输出来源/作用域、catalog 缺失降级、复合列、相关/非相关子查询、稳定字段、语言与并发副本测试。
  `tests/postgresql/not_in_nullability_integration_test.go` 提供 PG16/17 disposable schema 入口；未配置 DSN 时明确 skip。
- `pkg/postgresql/agent_assessment_realdb_test.go` 在 disposable PostgreSQL **16.14** 和 **17.10** 上验证了
  identity/serial catalog、无过滤大表 Seq Scan、JSONB GIN 诊断与已有 GIN 抑制、宽列排序、窗口排序、分区裁剪正反例、
  Nested Loop 缺索引、低选择率索引扫描、禁止函数，以及 harness 提供的真实 `EXPLAIN ANALYZE` JSON 触发 `PG.SORT_DISK_SPILL`。
  该结果不覆盖上述后补各组。
- `PG.PREDICATE_TYPE_MISMATCH` 与 `PG.COLLATION_MISMATCH` 用真实 catalog + AST 验证。无运算符的跨类型比较会被
  PostgreSQL 拒绝规划，因此不能作为 connected EXPLAIN 用例。

当时使用的定向命令（只选择当批新增及直接受影响的测试，不代表全包或全量通过）：

```bash
go test ./pkg/postgresql/parser ./pkg/postgresql/optimizer ./pkg/postgresql -run 'Test(QueryReview|QueryExpression|QueryJoin|QueryGrouping|QueryAccess|ORToScalarArray|DateLiteralImplicitCast|AggregateSemantic|OuterJoinFilterRejectsNulls|NaturalJoinSchemaCoupling|UnusedOuterJoin|LimitOrderNotUnique|RedundantDistinct|FilterColumnWithoutUsableIndex|Partition|ParsePartitionKey|ParsePlanFilterTerms|DefaultRegistryRuleInventory|AssessmentRuleMessages)' -count=1
go test ./pkg/postgresql/db -run 'Test(QueryIndexIdentity|CollectorDecodesOfflineCatalogRows|CollectorReturnsTypedErrorWhenStatisticsAreNotVisible|CollectorBaseLevelDoesNotReadStatisticsOrUserData|MetadataCache)' -count=1
go test ./pkg/postgresql/parser -count=1 -vet=off -run 'TestParseDDL|TestParseKeepsQueryContractForDestructiveDDL|TestDMLScopes'
go test ./pkg/postgresql/db -count=1 -vet=off -run 'TestCollectDDLCatalog|TestDDLCatalogSQL'
go test ./pkg/postgresql/optimizer -count=1 -vet=off -run 'TestDMLAffectedRows|TestCriticalDDL|TestAnalyzeCriticalDDL|TestDefaultRegistryRuleInventoryIsUniqueAndEvidenceScoped'
go test ./pkg/postgresql -count=1 -vet=off -run 'TestAnalyzeDDL'
```
