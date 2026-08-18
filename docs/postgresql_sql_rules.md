# PostgreSQL SQL 规则表

PostgreSQL 16/17 使用独立的 parser、语义模型、NativePlan、registry、索引模型和渲染器；
规则不会复用 MySQL AST 或触发逻辑。静态规则只报告 SQL 文本和 PostgreSQL AST 能够证明的事实，
依赖 catalog、统计信息或执行计划的结论只在对应证据可用时产生。

当前共实现 58 项规则或推荐能力，其中 50 条为纯 AST 静态规则、7 条为 EXPLAIN 规则、
1 条为 AST、catalog 与 EXPLAIN 组合推荐。下文另列 153 条规划规则；规划项均为**未实现**，
不能视为当前产品能力。

| 名字 | 参考的 MySQL 规则 | 规则 | 来源 | 级别 | 状态与限制 |
|---|---|---|---|---|---|
| `PG.SELECT_STAR` | `JOIN.012` | SELECT/RETURNING 直接投影 `*` | AST | warning | 已实现；`count(*)` 不触发 |
| `PG.DML_WITHOUT_WHERE` | `WHERE.025`, `DML.003` | UPDATE/DELETE 没有 WHERE | AST | critical | 已实现；只报告 SQL 文本可证明的全范围 DML，不猜测影响行数 |
| `PG.NULL_COMPARISON` | `WHERE.014` | 使用 `=`、`<>` 或 `!=` 与 NULL 比较 | AST | critical | 已实现；提示三值逻辑，不自动把谓词改为 `IS [NOT] NULL`，因为改写会改变结果集 |
| `PG.IN_LIST_TOO_LARGE` | `WHERE.001` | IN/NOT IN 表达式列表超过阈值 | AST | warning | 已实现；默认阈值 100；只统计当前谓词查询块中的列表项 |
| `PG.IN_SUBQUERY_WITHOUT_WHERE` | `WHERE.002` | IN/NOT IN 关系子查询没有 WHERE | AST | warning | 已实现；常量子查询、VALUES 和 set-operation 根不触发；只证明缺少过滤，不推断扫描成本 |
| `PG.LEADING_WILDCARD_LIKE` | `WHERE.003` | LIKE/ILIKE 模式以 `%` 或 `_` 开头 | AST | warning | 已实现；不自动删除通配符；扩展和 operator class 建议需要 metadata |
| `PG.LIKE_WITHOUT_WILDCARD` | `WHERE.004`, `WHERE.011` | LIKE/ILIKE 字面量没有通配符 | AST | warning | 已实现；不自动改写为等值，因为 ILIKE、collation 和 case-folding 语义可能不同 |
| `PG.CONSTANT_PREDICATE` | `WHERE.035`, `WHERE.036`, `DML.027` | 可证明恒真或恒假的整数/布尔比较谓词 | AST | warning/critical | 已实现；DML 根查询块为 critical；投影表达式不触发，不自动删除或反转谓词 |
| `PG.STRING_LITERAL_PADDING` | `WHERE.017` | 谓词字符串字面量有前导/尾随空白 | AST | info | 已实现；不输出字面量内容，不自动 trim |
| `PG.SQL_TOO_LONG` | MySQL `sql_style.sql_length` | SQL 文本字节数超过阈值 | AST | warning | 已实现；默认阈值 2048 bytes；不自动拆分语句，避免改变事务语义 |
| `PG.GROUP_BY_TOO_MANY` | `GROUP/ORDER.002` | GROUP BY 项过多 | AST | info/warning | 已实现；默认 ≥3 为 info、≥5 为 warning；按查询块独立统计 |
| `PG.ORDER_BY_TOO_MANY` | `GROUP/ORDER.005`, `GROUP/ORDER.010` | ORDER BY 项过多 | AST | info/warning | 已实现；默认 ≥3 为 info、≥5 为 warning；不会建议删除确定性 tie-breaker |
| `PG.GROUP_BY_EXPRESSION` | `GROUP/ORDER.004` | GROUP BY 使用函数或表达式 | AST | warning | 已实现；只证明存在计算；表达式索引需要 metadata 和精确表达式证据 |
| `PG.ORDER_BY_EXPRESSION` | `GROUP/ORDER.004`, `GROUP/ORDER.011` | ORDER BY 使用函数或表达式 | AST | warning | 已实现；`random()` 由专用规则报告；不直接推荐表达式索引 |
| `PG.ORDER_BY_RANDOM` | `GROUP/ORDER.003` | ORDER BY random() | AST | warning | 已实现；不自动替换为 TABLESAMPLE 等不同采样语义 |
| `PG.GROUP_BY_CONSTANT_OR_ORDINAL` | `GROUP/ORDER.013`, `GROUP/ORDER.016` | GROUP BY 使用常量或位置序号 | AST | warning | 已实现；解析投影含义前不生成自动改写 |
| `PG.CROSS_JOIN` | `JOIN.007`, `JOIN.023` | 显式 CROSS JOIN 形成关系乘积 | AST | warning | 已实现；NATURAL、USING 和 CROSS JOIN LATERAL 不触发；不猜测连接谓词，实际规模需要 metadata/EXPLAIN |
| `PG.UNQUALIFIED_JOIN_COLUMN` | `JOIN.004` | JOIN ON 中的列没有关系限定符 | AST | warning | 已实现；仅检查 JOIN qualification；无法确认列归属时不自动补别名 |
| `PG.GROUP_BY_DIFFERENT_RELATIONS` | `GROUP/ORDER.001`, `GROUP/ORDER.008` | GROUP BY 引用多个带限定符的关系 | AST | warning | 已实现；只报告可证明的限定列关系；聚合代价和方案需要 metadata/EXPLAIN |
| `PG.ORDER_BY_CONSTANT` | `GROUP/ORDER.007`, `GROUP/ORDER.018` | ORDER BY 使用字面常量 | AST | warning | 已实现；PostgreSQL 整数位置序号不触发；不猜测预期排序列 |
| `PG.MIXED_ORDER_DIRECTIONS` | `GROUP/ORDER.012`, `GROUP/ORDER.019` | ORDER BY 混用 ASC/DESC | AST | info | 已实现；仅为检查信号；PostgreSQL B-tree 可定义逐列方向，索引可用性需 metadata/EXPLAIN |
| `PG.SUBQUERY_COUNT_EXCEEDS` | `子查询.007` | CTE、派生表和 SubLink 查询块总数超限 | AST | warning | 已实现；默认 >10；set-operation 分支和 INSERT source 不计为子查询 |
| `PG.SUBQUERY_DEPTH_EXCEEDS` | `子查询.006` | 子查询嵌套深度超限 | AST | warning | 已实现；默认 >3；按 query-block origin 和 parent 计算 |
| `PG.SUBQUERY_LIMIT` | `子查询.009`, `子查询.011` | 嵌套查询块使用 LIMIT/OFFSET/FETCH | AST | warning | 已实现；根查询和 set-operation 分支不触发；移动或删除限制可能改变基数、排序和 DML 目标行 |
| `PG.SCALAR_SUBQUERY_PREDICATE` | `子查询.002` | 谓词中使用标量子查询 | AST | warning | 已实现；投影中的标量子查询不触发；执行频率和相关性需要 EXPLAIN |
| `PG.NOT_IN_SUBQUERY_NULL_SEMANTICS` | `WHERE.005`, `子查询.003` | NOT IN 子查询的 NULL 三值逻辑 | AST | warning | 已实现；只提示条件语义；没有 nullability 证据时不自动改写为 NOT EXISTS |
| `PG.TOO_MANY_RELATIONS` | `JOIN.008` | 单个查询块关系引用过多 | AST | warning | 已实现；默认 >3；按 query block 统计，实际 planner 影响需结合 join_collapse_limit |
| `PG.REPEATED_RELATION` | `JOIN.017` | 同一查询块重复引用同一关系 | AST | info | 已实现；跨查询块不触发；自连接可能必要，不自动合并 |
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
| `PG.PREDICATE_EXPRESSION` | `WHERE.007`, `WHERE.012`, `WHERE.016` | 谓词比较的一侧对列应用函数或表达式 | AST | warning | 已实现；只检查 WHERE/HAVING/JOIN ON；普通直接列谓词和投影表达式不触发；表达式索引建议需要 metadata |
| `PG.OR_DIFFERENT_RELATIONS` | `WHERE.010` | OR 分支引用多个带限定符的关系 | AST | warning | 已实现；无法确认关系归属时不触发；不自动改写 UNION，避免改变重复行、NULL、外连接和锁语义 |
| `PG.DUPLICATE_RELATION_ALIAS` | `ALIAS.001` | 同一查询块重复声明关系别名 | AST | critical | 已实现；按查询块隔离；无法推断限定引用本应指向哪个关系 |
| `PG.REDUNDANT_RELATION_ALIAS` | `ALIAS.002` | 关系别名与关系名完全相同 | AST | info | 已实现；仅为可维护性提示，不宣称性能收益 |
| `PG.OFFSET_PAGINATION` | `LIMIT.004` | 使用普通正数 OFFSET 分页 | AST | info | 已实现；覆盖 1..50000，超过阈值由 `PG.LARGE_OFFSET` 报告；键集分页需要稳定唯一顺序和等价 NULL 顺序 |
| `PG.LIMIT_WITHOUT_ORDER` | `LIMIT.002` | LIMIT/OFFSET/FETCH 没有 ORDER BY | AST | warning | 已实现；`LIMIT ALL`/`LIMIT NULL` 不触发；覆盖嵌套查询块 |
| `PG.LIMIT_EXCEEDS` | `LIMIT.001` | LIMIT/FETCH 字面量超过阈值 | AST | warning | 已实现；默认阈值 10000；非字面量不做静态数值推断 |
| `PG.LARGE_OFFSET` | `LIMIT.003`, `LIMIT.004` | OFFSET 字面量过大 | AST | warning/critical | 已实现；默认 warning > 50000、critical > 500000；游标分页建议不生成自动 SQL |
| `PG.ROW_LOCKING` | `DML.002`, `事务.001` | SELECT 显式行锁 | AST | warning | 已实现；覆盖 `FOR UPDATE`、`FOR NO KEY UPDATE`、`FOR SHARE`、`FOR KEY SHARE` 及等待策略；不建议自动删除锁 |
| `PG.INSERT_WITHOUT_COLUMNS` | `DML.006` | INSERT 数据源未显式列出目标列 | AST | warning | 已实现；`DEFAULT VALUES` 不触发；缺少 metadata 时不生成自动列列表 |
| `PG.SEQUENTIAL_SCAN` | `执行计划.009` | 大基数 Seq/Parallel Seq Scan | EXPLAIN | warning | 已实现；estimated rows ≥ 1000；估算不是实际执行时间 |
| `PG.EXPLICIT_SORT` | `执行计划.006` | 大基数 Sort/Incremental Sort | EXPLAIN | warning | 已实现；estimated rows ≥ 1000 |
| `PG.HIGH_NESTED_LOOP` | `执行计划.005` | 大基数 Nested Loop | EXPLAIN | warning | 已实现；estimated rows ≥ 10000；需要结合内表访问路径验证 |
| `PG.LARGE_AGGREGATION` | `执行计划.007`, `GROUP/ORDER.020` | 大输入 Aggregate/Group 节点 | EXPLAIN | warning | 已实现；子节点 estimated rows ≥ 10000；不推断 hash/sort 是否溢写，估算不是实际耗时 |
| `PG.LARGE_MATERIALIZATION` | `子查询.008`, `执行计划.007` | 大基数 Materialize 节点 | EXPLAIN | warning | 已实现；estimated rows ≥ 10000；物化可能是有益选择，不建议自动禁用 |
| `PG.HIGH_COST_SUBPLAN` | `子查询.005`, `子查询.008`, `执行计划.008` | 高估算成本 SubPlan/InitPlan | EXPLAIN | warning | 已实现；native total cost > 1000；成本只在同一 PostgreSQL 配置和模型内有比较意义 |
| `PG.LARGE_CTE_SCAN` | `子查询.008`, `执行计划.007` | 大基数 CTE Scan | EXPLAIN | warning | 已实现；estimated rows ≥ 1000；不自动内联或改写 CTE |
| `PG.INDEX_RECOMMENDATION` | `执行计划.010`, `执行计划.013` | PostgreSQL B-tree/INCLUDE 候选 | AST + metadata + EXPLAIN | info | 已实现；partial/expression 证据不足时不输出 action；非 B-tree access method 降级 |

所有 PostgreSQL index action 都由结构化设计渲染，仍需使用 PostgreSQL 原生 EXPLAIN、shadow
环境或真实测试验证。已有一般 B-tree 前缀和覆盖列会抑制冗余建议；partial/expression index 不被
当作一般谓词的等价覆盖。索引建议同时提示存储与写入维护成本。

## 规划规则的级别与证据边界

级别是默认建议，可由部署策略覆盖：`critical` 表示可证明的结果错误、数据丢失、权限提升、迁移失败
或高风险阻塞；`warning` 表示需要结合规模、负载、版本或业务语义复核；`info` 表示可维护性、可移植性
或可配置的团队规范。不能仅因为 SQL 命中某种语法就推断查询一定慢。

证据层含义：`AST` 只使用 SQL 文本；`catalog` 使用类型、约束、索引、统计信息和表规模；`EXPLAIN`
只使用 PostgreSQL 原生估算计划；`ANALYZE` 只消费调用方提供的既有 `EXPLAIN (ANALYZE, BUFFERS)`，
分析器不得为获得实际值而执行用户 SQL；`batch` 使用同一迁移文件或事务中的语句顺序。需要多个证据层
时用 `+` 连接。所有规划规则的状态均为“未实现”。

## 参考 MySQL 规则补充

这些规则迁移的是数据库无关的风险或审核策略，不复用 MySQL AST、阈值和结论。MySQL 专属的字符集、
`UNSIGNED`、存储引擎、`AUTO_INCREMENT`、`FORCE INDEX`、`filesort`、DML `ORDER BY/LIMIT` 等规则不迁移。

### 查询、连接与聚合

| 名字 | 规则 | 参考 | 级别 | 证据层 | 实现约束 |
|---|---|---|---|---|---|
| `PG.SELECT_WITHOUT_FILTER` | 大表 SELECT 没有行过滤 | MySQL `WHERE.008`, `WHERE.019` | warning | AST + catalog | 仅对超过可配置行数或大小阈值的基表报告；不能把小表 Seq Scan 当作问题 |
| `PG.PREDICATE_TYPE_MISMATCH` | 谓词两侧类型需要非无损或非索引友好转换 | MySQL `WHERE.021`, `WHERE.024` | warning | AST + catalog | 使用 PostgreSQL cast/operator catalog；区分参数 unknown、binary-coercible cast 与显式业务转换 |
| `PG.FILTER_COLUMN_WITHOUT_USABLE_INDEX` | 高选择性过滤列没有可用访问路径 | MySQL `WHERE.010`, `WHERE.012` | warning | AST + catalog + EXPLAIN | 同时考虑表达式、partial、multicolumn、BRIN/GIN/GiST 和小表成本；不能见 WHERE 就荐索引 |
| `PG.PARTITION_KEY_NOT_FILTERED` | 分区表查询缺少可证明的分区裁剪条件 | MySQL `WHERE.034` | warning | AST + catalog + EXPLAIN | 以实际 `Subplans Removed`/扫描分区为主；参数化计划和运行时裁剪须降级说明 |
| `PG.OR_TO_SCALAR_ARRAY_CANDIDATE` | 同列等值 OR 链可表达为 `IN` 或 `= ANY` | MySQL `WHERE.029` | info | AST + catalog | 仅生成风格提示；改写前保持 NULL、类型解析和运算符语义，不宣称必然更快 |
| `PG.JOIN_COLUMN_TYPE_MISMATCH` | JOIN 键类型、collation 或 operator family 不兼容 | MySQL `JOIN.001`, `JOIN.002`, `JOIN.010`, `JOIN.022` | warning | AST + catalog | 按 PostgreSQL operator resolution 判断；不把合法跨类型运算一律视为索引失效 |
| `PG.JOIN_COLUMN_WITHOUT_INDEX` | 大内表连接键缺少适用索引 | MySQL `JOIN.003`, `JOIN.009`, `JOIN.013` | warning | AST + catalog + EXPLAIN | 结合连接算法、基数、方向和现有组合索引；Hash/Merge Join 不强制索引 |
| `PG.OUTER_JOIN_FILTER_REJECTS_NULLS` | WHERE 谓词会排除外连接保留侧的 NULL 扩展行 | MySQL `JOIN.016` | warning | AST + catalog | 只报告可证明的 null-rejecting 谓词；说明可能等价 INNER JOIN，但不自动改写 |
| `PG.MIXED_JOIN_SYNTAX` | 同一查询块混用逗号连接和显式 JOIN | MySQL `JOIN.019` | warning | AST | 关注绑定优先级和维护风险；不改变连接顺序或谓词归属 |
| `PG.NATURAL_JOIN_SCHEMA_COUPLING` | NATURAL JOIN 的连接键随 schema 变化 | MySQL `JOIN.023` 的明确连接语义 | warning | AST + catalog | 展示当前隐式键；不能自动改成 USING/ON，避免遗漏未来或同名列语义 |
| `PG.UNUSED_OUTER_JOIN` | 外连接关系未被输出、过滤或后续连接引用 | MySQL `JOIN.020` | info | AST + catalog | 只有在唯一性可证明且删除连接不改变行数时才可给 action，否则只提示复核 |
| `PG.ORDER_BY_WIDE_VALUE` | 对超宽 text/bytea/复合值排序 | MySQL `GROUP/ORDER.006`, `GROUP/ORDER.015` | warning | AST + catalog + EXPLAIN | 结合估算宽度、行数和 Sort 节点；不建议用 hash 替代有语义的顺序 |
| `PG.LIMIT_ORDER_NOT_UNIQUE` | 分页排序键不能证明唯一 | MySQL `LIMIT.002` 的确定性扩展 | warning | AST + catalog | 仅提示跨页重复/遗漏风险；建议追加稳定唯一 tie-breaker 时必须保留 NULL 顺序 |
| `PG.REDUNDANT_GROUP_BY_EQUALITY` | 被同查询块等值谓词固定的列仍参与 GROUP BY | MySQL `GROUP/ORDER.021` | info | AST + catalog | 需证明等值常量与函数依赖；不跨 outer join 或易变表达式推导 |
| `PG.HAVING_ROW_FILTER_CANDIDATE` | HAVING 中不依赖聚合的谓词可能下推 | MySQL `WHERE.027`, `语句.013` | info | AST + catalog | 仅在不改变分组、NULL 和 grouping sets 语义时给改写，否则只解释候选 |
| `PG.COUNT_NULLABLE_COLUMN` | `count(col)` 会忽略 NULL | MySQL `语句.012`, `语句.030` | info | AST + catalog | 作为语义提示，不建议无条件替换为 `count(*)` |
| `PG.NULLABLE_SUM_RESULT` | 空输入或全 NULL 输入上的 SUM 返回 NULL | MySQL `语句.016`, `语句.031` | info | AST + catalog | 不自动包裹 `coalesce`，因为 NULL 与 0 可能有不同业务含义和类型 |
| `PG.REDUNDANT_DISTINCT` | 唯一键或函数依赖可证明 DISTINCT 不改变结果 | MySQL `语句.020` | info | AST + catalog | 覆盖连接放大和 NULL 后再证明；不能仅因投影含主键就判冗余 |
| `PG.DUPLICATE_OUTPUT_ALIAS` | 同一 SELECT 列表重复输出别名 | MySQL `语句.021` | warning | AST | PostgreSQL 允许部分重复标签，但下游按名字读取会歧义；不自动重命名 API 字段 |
| `PG.DATE_LITERAL_IMPLICIT_CAST` | 日期时间比较依赖会话 DateStyle/TimeZone 或 unknown 推断 | MySQL `语句.026` | warning | AST + catalog | 优先建议带类型的 ISO 字面量或参数；保留 `timestamp`/`timestamptz` 语义 |

### DML、DDL、Schema 与治理

| 名字 | 规则 | 参考 | 级别 | 证据层 | 实现约束 |
|---|---|---|---|---|---|
| `PG.DML_AFFECTED_ROWS_EXCEEDS` | UPDATE/DELETE 估算影响行数超过阈值 | MySQL `DML.010`, `DML.013`；Bytebase | critical | EXPLAIN + catalog | 只使用原生 EXPLAIN 估算并标注不确定性；分析器不得执行 DML |
| `PG.INSERT_SELECT_ROWS_EXCEEDS` | INSERT SELECT 估算写入行数超过阈值 | MySQL `DML.016`, `DML.023`；Bytebase | warning | EXPLAIN | 说明 WAL、触发器、约束和事务大小未被完整建模，不执行 INSERT |
| `PG.UPDATE_KEY_COLUMN` | UPDATE 修改主键、唯一键或索引键 | MySQL `DML.015`, `DML.022`, `DML.026` | warning | AST + catalog | 区分 HOT update 资格、外键动作和 replica identity；不宣称一定死锁 |
| `PG.TRUNCATE_STATEMENT` | TRUNCATE 的不可细分数据删除与强锁风险 | MySQL `DML.017`, `安全.004` | critical | AST + catalog | 说明事务可回滚但会取得 ACCESS EXCLUSIVE 锁；不得建议用 DELETE 机械替换 |
| `PG.MULTIPLE_ALTER_SAME_TABLE` | 迁移批次对同表发出多条 ALTER | MySQL `DDL.011`, `DDL.013`；Bytebase | info | batch | 合并可能减少锁获取，也可能延长单次锁持有；只给审查信号 |
| `PG.DDL_ON_LARGE_RELATION` | 大表上的重写或强锁 DDL | MySQL `DDL.001`；Bytebase | warning | AST + catalog | 按具体子命令、版本、锁级别和是否重写分级，不能只按表大小阻断所有 DDL |
| `PG.DROP_COLUMN` | 删除列及其应用兼容性风险 | MySQL `DDL.010`, `DDL.037`, `列.032`；Squawk | critical | AST + catalog | 报告依赖对象；不执行或生成 CASCADE |
| `PG.DROP_TABLE` | 删除表 | MySQL `DDL.031`；Squawk | critical | AST + catalog | 即使有 `IF EXISTS` 仍报告破坏性意图；临时表可按策略降级 |
| `PG.DROP_DATABASE` | 删除数据库 | MySQL `DDL.023`；Squawk | critical | AST | 不连库枚举或删除对象，仅报告语句意图 |
| `PG.RENAME_COLUMN` | 列重命名可能破坏旧应用与视图外依赖 | MySQL `DDL.025`, `列.029`；Squawk | warning | AST + catalog | PostgreSQL 内部依赖可跟随 OID，但应用 SQL、动态 SQL 和序列化字段不能证明安全 |
| `PG.RENAME_TABLE` | 表重命名可能破坏旧应用与外部依赖 | MySQL `DDL.025`；Squawk | warning | AST + catalog | 同时检查 owned sequence、view 和 publication，但明确外部依赖不可见 |
| `PG.ALTER_COLUMN_TYPE` | 修改列类型可能重写表或改变值 | MySQL `DDL.028`, `列.031`, `列.036`；Squawk | critical | AST + catalog | 判断 binary coercion、typmod 和 USING；任何 action 都必须保留精度、排序和约束语义 |
| `PG.DROP_CONSTRAINT` | 删除主键、唯一、外键、CHECK 或 NOT NULL 约束 | MySQL `DDL.008`, `DDL.036`, `DDL.038` | critical | AST + catalog | 展示约束类别和依赖；不把所有 DROP CONSTRAINT 误称为删除索引 |
| `PG.TABLE_WITHOUT_PRIMARY_KEY` | 新表或变更后没有主键 | MySQL `DDL.040`, `表.004`；Bytebase | warning | batch + catalog | 作为可配置治理规则；允许明确的无键日志/队列表例外，不虚构 PostgreSQL 隐式主键 |
| `PG.PRIMARY_KEY_TOO_WIDE` | 主键列数或键宽超过阈值 | MySQL `索引.006`, `表.011` | warning | AST + catalog | 考虑所有引用外键、二级索引并不自动携带主键这一 PostgreSQL 差异 |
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
| `PG.DUPLICATE_INDEX` | 键、表达式、谓词、opclass 与 INCLUDE 完全重复 | MySQL `索引.005`, `索引.020` | warning | catalog | 同时比较有效性、唯一性、排序、NULLS DISTINCT 和约束依赖，不能只比列名 |
| `PG.REDUNDANT_INDEX_PREFIX` | 一个 B-tree 索引被更长索引安全覆盖 | MySQL `索引.005`, `索引.020` | info | catalog + stats | PostgreSQL 并非所有前缀都等价；考虑排序方向、opclass、谓词、唯一性、INCLUDE 与使用率 |
| `PG.INDEX_COUNT_EXCEEDS` | 单表索引数超过阈值 | MySQL `索引.012`, `索引.034`, `索引.036` | warning | catalog + stats | 报告写放大和存储成本；约束索引、低写表及不同 access method 需单独说明 |
| `PG.INDEX_KEY_COUNT_EXCEEDS` | 单索引 key/include 列过多 | MySQL `索引.011`, `索引.028`, `索引.035` | warning | AST + catalog | key 与 INCLUDE 分开计数并估算 tuple size；遵守 PostgreSQL 硬限制 |
| `PG.LOW_SELECTIVITY_INDEX` | 索引前缀区分度低且工作负载收益不足 | MySQL `索引.016`-`索引.018` | info | catalog + stats + EXPLAIN | 低 NDV 不等于无用；考虑 partial index、bitmap scan、排序和 index-only scan |
| `PG.UNUSED_INDEX` | 非约束索引在足够观察窗口内无扫描 | MySQL `索引.020` 的冗余治理；pganalyze | info | catalog + stats | 需要统计重置时间和完整工作负载窗口；绝不自动删除 |
| `PG.FOREIGN_KEY_WITHOUT_CHILD_INDEX` | 外键引用列缺少适用索引 | MySQL `DDL.014` 的约束索引参考 | warning | catalog | PostgreSQL 不自动为引用侧建索引；结合父表更新/删除负载和现有索引前缀 |

## PostgreSQL 专有规划规则

### 查询语义与 PostgreSQL 表达式

| 名字 | 规则 | 级别 | 证据层 | 实现约束 |
|---|---|---|---|---|
| `PG.DISTINCT_ON_ORDER_MISMATCH` | DISTINCT ON 表达式与 ORDER BY 左端不匹配 | critical | AST | PostgreSQL 会拒绝不合法形式；合法但未完全确定 tie-breaker 的情况只给 warning |
| `PG.ORDER_SENSITIVE_AGG_WITHOUT_ORDER` | `array_agg`、`string_agg`、`json[b]_agg` 等未指定聚合内 ORDER BY | info | AST + catalog | 仅提示元素顺序未定义；不得为无序业务强加排序成本 |
| `PG.WINDOW_ORDER_REQUIRED` | `row_number`、排名、lead/lag 等窗口函数没有窗口 ORDER BY | warning | AST | 结果可能随计划变化；不能猜测业务排序键 |
| `PG.WINDOW_FRAME_SURPRISE` | `last_value`/`nth_value` 使用隐式默认 frame | warning | AST | 解释默认 frame 到当前 peer group；建议 frame 前必须保留 peer 与 NULL 语义 |
| `PG.WINDOW_PARTITION_TOO_LARGE` | 无 PARTITION BY 或估算超大的窗口分区 | warning | AST + EXPLAIN | 必须基于 WindowAgg 输入基数；无分区本身不是错误 |
| `PG.LATERAL_HIGH_FREQUENCY` | 相关 LATERAL 子查询可能对外层每行执行 | warning | AST + EXPLAIN | 以 loops、参数化路径或 SubPlan 证据为准，不假定 planner 无法去相关 |
| `PG.DATA_MODIFYING_CTE` | WITH 中包含 INSERT/UPDATE/DELETE/MERGE | warning | AST | 提示同一快照、执行一次、RETURNING 和不可预测更新重叠语义；不自动拆分事务 |
| `PG.RECURSIVE_CTE_WITHOUT_GUARD` | 递归 CTE 缺少可识别终止条件或 CYCLE 防护 | warning | AST | 静态分析不能证明一般递归终止；措辞必须是风险而非必然死循环 |
| `PG.REUSED_MATERIALIZED_CTE` | 被多次引用的物化 CTE 过滤效率低 | warning | AST + EXPLAIN | 结合 CTE Scan、过滤和基数；NOT MATERIALIZED 可能重复昂贵/易变计算，不自动改写 |
| `PG.NOT_MATERIALIZED_RECOMPUTATION` | 多次引用的 NOT MATERIALIZED CTE 导致重复工作 | warning | AST + EXPLAIN | 必须由重复子计划或成本证据支持；MATERIALIZED 也可能阻止下推 |
| `PG.UNUSED_CTE` | CTE 定义未被主语句或其他 CTE 引用 | info | AST | 数据修改 CTE 即使无引用也会执行，绝不能当作 unused 删除 |
| `PG.VOLATILE_FUNCTION_FILTER` | 过滤、连接、索引候选表达式含 VOLATILE 函数 | warning | AST + catalog | 函数 volatility 来自 catalog；不缓存、折叠或重复求值，不把 STABLE 误报为 VOLATILE |
| `PG.CTID_REFERENCE` | 应用 SQL 依赖 `ctid` 作为持久行标识 | warning | AST + catalog | 允许受控批处理场景；说明 UPDATE/VACUUM FULL 等会改变 ctid，不自动换成主键 |
| `PG.SYSTEM_COLUMN_REFERENCE` | 应用 SQL 投影或持久化 PostgreSQL system column | info | AST + catalog | 区分诊断查询与业务接口；`tableoid` 的分区用途可作为例外 |
| `PG.SKIP_LOCKED_INCONSISTENT_VIEW` | 行锁使用 SKIP LOCKED | info | AST | 适合队列消费者但不提供一致视图；不建议移除并发控制语义 |
| `PG.NOWAIT_LOCK_FAILURE` | 行锁使用 NOWAIT | info | AST | 提示调用方必须处理 lock_not_available；不建议改成等待 |

### 在线迁移、并发索引与约束

| 名字 | 规则 | 级别 | 证据层 | 实现约束 |
|---|---|---|---|---|
| `PG.ADD_VOLATILE_DEFAULT_REWRITE` | 现有表新增带 VOLATILE default 的列会逐行计算并重写 | warning | AST + catalog | PostgreSQL 11+ 非易变常量 default 通常不重写，不能沿用旧版本一刀切规则 |
| `PG.ADD_GENERATED_STORED_REWRITE` | 现有表新增 stored generated column 可能重写 | warning | AST + catalog | 按目标版本、表大小和表达式判断；virtual generated column 需按版本能力区分 |
| `PG.SET_NOT_NULL_BLOCKING` | 对现有大表直接 SET NOT NULL | warning | AST + catalog | 若已有 validated `CHECK (col IS NOT NULL)` 可降低风险；说明版本和锁级别 |
| `PG.CONSTRAINT_MISSING_NOT_VALID` | 大表新增 CHECK 或 FOREIGN KEY 未使用 NOT VALID | warning | AST + catalog | PRIMARY KEY、UNIQUE、EXCLUDE 不能套用 NOT VALID；后续仍需 VALIDATE |
| `PG.VALIDATE_CONSTRAINT_REQUIRED` | 迁移留下未验证约束而无后续 VALIDATE | warning | batch + catalog | 支持分阶段发布例外；未验证 FK/CHECK 仍约束新数据但不保证历史数据 |
| `PG.UNIQUE_CONSTRAINT_BLOCKING_BUILD` | 大表直接新增 UNIQUE/PRIMARY KEY 触发阻塞式索引构建 | warning | AST + catalog | 建议候选流程必须验证可用的 concurrent unique index 与 `USING INDEX` 限制 |
| `PG.CREATE_INDEX_NOT_CONCURRENTLY` | 在线大表 CREATE INDEX 未用 CONCURRENTLY | warning | AST + catalog | 临时表、小表、维护窗口例外；并发构建更慢且失败可留下 invalid index |
| `PG.DROP_INDEX_NOT_CONCURRENTLY` | 在线繁忙表 DROP INDEX 未用 CONCURRENTLY | warning | AST + catalog | 约束索引及事务块限制需说明；不自动添加关键字 |
| `PG.REINDEX_NOT_CONCURRENTLY` | 在线繁忙对象 REINDEX 未用 CONCURRENTLY | warning | AST + catalog | system catalog、临时表、分区对象和版本限制分别处理 |
| `PG.CONCURRENT_INDEX_IN_TRANSACTION` | CONCURRENTLY 索引操作位于显式事务块 | critical | batch | PostgreSQL 禁止相关形式；准确区分 CREATE/DROP/REINDEX 及目标版本 |
| `PG.PARTITIONED_INDEX_CONCURRENTLY` | 在分区父表直接 CREATE INDEX CONCURRENTLY | critical | AST + catalog | 按目标版本验证不支持的组合；可描述逐分区构建再 attach 的流程，不自动执行 |
| `PG.INVALID_INDEX` | catalog 中存在 invalid/not-ready 索引 | critical | catalog | 说明可能来自失败的 concurrent build；恢复建议取决于 indisready/indisvalid 和约束依赖 |
| `PG.DETACH_PARTITION_NOT_CONCURRENTLY` | 在线分区摘除未使用 CONCURRENTLY | warning | AST + catalog | 按版本能力和事务限制判断；默认分区等特殊情况需保守处理 |
| `PG.ATTACH_PARTITION_WITHOUT_BOUND_CHECK` | ATTACH 前缺少可证明的已验证分区边界 CHECK | warning | batch + catalog | 只提示可能扫描/加锁；必须核对约束与 partition bound 逻辑等价性 |
| `PG.REFRESH_MATVIEW_BLOCKING` | 大物化视图 REFRESH 未用 CONCURRENTLY | warning | AST + catalog | 首次填充、缺少合格 UNIQUE index 时 CONCURRENTLY 不可用；不机械添加 |
| `PG.REFRESH_MATVIEW_CONCURRENTLY_INVALID` | CONCURRENTLY refresh 缺少合格 UNIQUE index | critical | AST + catalog | 按 PostgreSQL 对列索引、非 partial、非 expression 等要求验证 |
| `PG.VACUUM_FULL_LOCK` | VACUUM FULL 的表重写与 ACCESS EXCLUSIVE 锁 | critical | AST + catalog | 不自动替换为普通 VACUUM；空间回收目标与可用工具需人工确认 |
| `PG.CLUSTER_BLOCKING` | CLUSTER 大表的重写、额外磁盘和强锁 | warning | AST + catalog | 区分首次指定索引和 `CLUSTER table`；估算空间但不承诺耗时 |
| `PG.SET_TABLESPACE_REWRITE` | 移动 table/index tablespace 的 I/O 与锁风险 | warning | AST + catalog | 目标对象类型、大小、并发语义和可用磁盘均需证据 |
| `PG.SET_LOGGED_UNLOGGED_REWRITE` | 切换 LOGGED/UNLOGGED 的重写、WAL 与持久性变化 | critical | AST + catalog | 明确 crash recovery、备库和 publication 限制；不自动改写 |
| `PG.TRUNCATE_CASCADE` | TRUNCATE CASCADE 扩大删除范围 | critical | AST + catalog | 列出可见依赖表但说明外部影响仍需复核；不得生成 CASCADE |
| `PG.DROP_CASCADE` | DROP ... CASCADE 删除依赖对象 | critical | AST + catalog | 尽量列出 dependency graph；不能仅复述主对象 |
| `PG.ROBUST_DDL_GUARD` | 可重试迁移缺少适用的 IF EXISTS/IF NOT EXISTS | info | AST | 参考 Squawk `prefer-robust-stmts`；guard 可能掩盖 schema 不一致，默认不自动修复 |
| `PG.MIGRATION_TIMEOUT_MISSING` | 迁移批次未设置有限 lock_timeout/statement_timeout | warning | batch | 超时值由部署策略配置；只检查事务/会话局部设置，不执行 SET |
| `PG.TRANSACTION_LEFT_OPEN` | 迁移批次 BEGIN 后无 COMMIT/ROLLBACK | critical | batch | 处理客户端隐式事务和过程体；不能把函数体内 token 当顶层事务控制 |
| `PG.TRANSACTION_NESTING` | 迁移脚本嵌套 BEGIN 或框架事务内再开事务 | warning | batch | PostgreSQL 不支持真正嵌套事务；SAVEPOINT 与过程事务控制需区分 |
| `PG.ENUM_VALUE_USED_BEFORE_COMMIT` | 新增 enum value 后在同一事务中立即使用 | critical | batch + catalog | 按目标版本判断；保留值顺序和 BEFORE/AFTER 语义 |
| `PG.DOMAIN_CONSTRAINT_BLOCKING` | CREATE/ALTER DOMAIN 添加约束可能验证所有使用列 | warning | AST + catalog | 参考 Squawk domain 规则；统计依赖列和规模，不笼统禁止 domain |

### PostgreSQL 类型、索引、分区与复制

| 名字 | 规则 | 级别 | 证据层 | 实现约束 |
|---|---|---|---|---|
| `PG.PREFER_IDENTITY_OVER_SERIAL` | 新 schema 使用 serial/bigserial 而非 identity | info | AST | serial 合法且广泛使用；作为 ownership/标准语义提示，不自动迁移现有序列 |
| `PG.IDENTITY_RANGE_TOO_SMALL` | 高频增长 identity/sequence 使用 smallint/integer 且容量风险高 | warning | AST + catalog + stats | 依据当前值、增量、缓存和增长率，不按类型本身直接报错 |
| `PG.TIMESTAMP_WITHOUT_TIME_ZONE` | 跨时区业务列使用 timestamp without time zone | info | AST + policy | 参考 Squawk `prefer-timestamptz`；本地日历时间是合法需求，必须配置适用列范围 |
| `PG.TIME_WITH_TIME_ZONE` | 使用 PostgreSQL 文档认为用途有限的 time with time zone | warning | AST | 建议依据业务选择 date/time/timestamptz 组合，不自动改类型 |
| `PG.CHAR_TYPE` | 使用 blank-padded `char(n)` | info | AST | 参考 Squawk `ban-char-field`；说明尾随空格比较语义，不能机械改为 text |
| `PG.VARCHAR_LENGTH_POLICY` | 使用无业务约束价值的 varchar(n) | info | AST | 参考 Squawk `prefer-text-field`；长度约束可能是契约，不自动删除 |
| `PG.MONEY_TYPE` | 使用 locale-sensitive money 类型 | warning | AST | 说明 lc_monetary、精度和跨库转换；不自动转 numeric |
| `PG.JSON_INSTEAD_OF_JSONB` | 需要检索/索引的列使用 json 而非 jsonb | info | AST + workload | json 保留输入文本、键顺序和重复键；无工作负载证据不建议改类型 |
| `PG.ARRAY_RELATIONAL_MODEL_REVIEW` | 高频关联/过滤的多值属性使用 array | info | AST + workload | PostgreSQL 数组和 GIN 是合法设计；仅在完整性或关联查询证据充分时建议规范化 |
| `PG.NULLABLE_UNIQUE_SEMANTICS` | nullable UNIQUE 允许多个 NULL，可能不符合业务唯一性 | warning | AST + catalog | PostgreSQL 15+ 可评估 `NULLS NOT DISTINCT`；不自动添加 NOT NULL |
| `PG.FOREIGN_KEY_ACTION_RISK` | FK 使用 CASCADE/SET NULL/SET DEFAULT 等传播动作 | warning | AST + catalog | 传播动作可能正是业务语义；展示潜在扇出和锁链，不建议无条件禁用 FK |
| `PG.EXPRESSION_INDEX_VOLATILITY` | 索引表达式或 partial predicate 含非 IMMUTABLE 函数 | critical | AST + catalog | PostgreSQL 会拒绝不合法定义；函数 volatility 和实际解析签名必须精确 |
| `PG.INDEX_TUPLE_TOO_WIDE` | 索引键估算可能超过 access method tuple 限制 | critical | AST + catalog | 使用服务器版本、block size、类型最大/统计宽度；INCLUDE 也计入 tuple 大小 |
| `PG.BRIN_CANDIDATE` | 超大且与物理顺序相关的表可评估 BRIN | info | catalog + stats + workload | 需要 correlation、范围谓词和页数；不以 BRIN 取代唯一性或点查 B-tree |
| `PG.PARTITION_KEY_MISSING_FROM_UNIQUE` | 分区表唯一/主键约束未包含全部分区键 | critical | AST + catalog | PostgreSQL 会拒绝不支持定义；表达式分区键和版本限制需准确处理 |
| `PG.DEFAULT_PARTITION_GROWTH` | default partition 过大或吸收大量未预期数据 | warning | catalog + stats | 结合行数增长和后续 attach 扫描风险；default partition 本身不是错误 |
| `PG.PARTITION_COUNT_EXCEEDS` | 单分区树子分区数超过阈值 | warning | catalog + EXPLAIN | 依据 planning time、pruning 和管理成本，不设脱离版本/工作负载的硬结论 |
| `PG.REPLICA_IDENTITY_MISSING` | 发布表缺少 UPDATE/DELETE 所需 replica identity | critical | catalog | 结合 publication 的操作集合、列列表与 row filter；无逻辑复制时不触发 |
| `PG.REPLICA_IDENTITY_FULL_COST` | 大宽表使用 REPLICA IDENTITY FULL | warning | catalog + stats | 说明 WAL、查找和 TOAST 影响；在无合适唯一键时可能是正确选择 |
| `PG.UNLOGGED_DURABILITY` | 业务表使用 UNLOGGED | critical | AST + catalog | 明确 crash 后截断、无流复制等语义；测试/缓存表可配置例外 |
| `PG.QUOTED_MIXED_CASE_IDENTIFIER` | quoted mixed-case 名称导致永久大小写敏感引用 | warning | AST | PostgreSQL 未引用标识符折叠为小写；不自动改公开对象名 |
| `PG.IDENTIFIER_TOO_LONG` | 标识符超过 PostgreSQL `max_identifier_length` | warning | AST + catalog | 从服务器读取限制，默认通常 63 bytes；按编码字节和实际截断冲突判断 |
| `PG.SCHEMA_QUALIFICATION_REQUIRED` | DDL/DML 对象名未按策略 schema-qualified | info | AST + session | 结合 search_path；临时表、CTE、别名和内置对象不误报 |

### 安全与权限

| 名字 | 规则 | 级别 | 证据层 | 实现约束 |
|---|---|---|---|---|
| `PG.COPY_SERVER_FILE` | COPY 直接读写服务器文件 | critical | AST | 区分 STDIN/STDOUT 与服务器路径；不得读取路径或执行 COPY |
| `PG.COPY_PROGRAM` | COPY PROGRAM 在数据库服务器执行命令 | critical | AST | 只报告安全边界，不回显可能包含秘密的完整命令 |
| `PG.SECURITY_DEFINER_UNSAFE_SEARCH_PATH` | SECURITY DEFINER 函数未固定安全 search_path | critical | AST + catalog | 安全路径排除不可信可写 schema，并把 `pg_temp` 放到末尾；解析函数级 SET |
| `PG.PUBLIC_EXECUTE_SECURITY_DEFINER` | SECURITY DEFINER 函数仍向 PUBLIC 开放 EXECUTE | warning | batch + catalog | 检查 revoke/grant 顺序和默认权限；不要假定所有公开函数都可利用 |
| `PG.RLS_ENABLED_WITHOUT_POLICY` | 启用 RLS 后没有适用 policy | critical | batch + catalog | PostgreSQL 将 default-deny；区分同批次稍后创建 policy 的安全迁移 |
| `PG.RLS_OWNER_BYPASS` | 敏感表启用 RLS 但 owner 仍可绕过且未 FORCE | warning | catalog + policy | table owner 与 BYPASSRLS 语义分别说明；是否 FORCE 完全由安全策略决定 |
| `PG.GRANT_TO_PUBLIC` | 向 PUBLIC 授予高风险对象权限 | warning | AST + catalog | 按对象类型和 privilege 分级；默认 schema 权限随版本/部署而异 |
| `PG.CREATE_EXTENSION_TRUST_BOUNDARY` | 在不可信 schema 安装扩展或 search_path 暴露 | critical | AST + catalog + session | 结合 extension trusted 标志、目标 schema 和可写权限；不执行扩展脚本 |

## 执行计划与运行时规划规则

以下规则参考 PostgreSQL 原生 EXPLAIN 字段和 pganalyze 的计划洞察。涉及 actual rows、loops、buffers、
temp blocks、sort method、hash batches 的规则只能读取调用方提供的已有计划；普通审计路径不得执行
`EXPLAIN ANALYZE`，尤其不得执行 DML/DDL。

| 名字 | 规则 | 级别 | 证据层 | 实现约束 |
|---|---|---|---|---|
| `PG.ROWS_REMOVED_BY_FILTER` | 扫描节点大量行被 Filter 丢弃 | warning | ANALYZE | 按 loops 归一化并结合输出比例、绝对行数和表大小；少量小表过滤不报 |
| `PG.INEFFICIENT_INDEX_FILTER` | Index Scan 读取大量 tuple 后由非 Index Cond 过滤 | warning | ANALYZE + catalog | 区分 Filter、Index Cond、Recheck Cond；新索引仍需全局成本与写入成本评估 |
| `PG.JOIN_FILTER_DISCARDS_MANY` | Join Filter 移除大量候选行对 | warning | ANALYZE | 结合连接类型与 loops；outer join 的 Rows Removed 字段语义单独处理 |
| `PG.SORT_DISK_SPILL` | Sort/Incremental Sort 溢写磁盘 | warning | ANALYZE | 使用 Sort Method、Disk、temp blocks；不直接建议全局提高 work_mem |
| `PG.HASH_BATCH_SPILL` | Hash/HashAggregate 批次数大于 1 或产生临时 I/O | warning | ANALYZE | 同时考虑 skew、并发乘数和 query-local work_mem；不能保证加内存即更快 |
| `PG.LOSSY_BITMAP_RECHECK` | Bitmap Heap Scan 使用 lossy pages 并大量 recheck | warning | ANALYZE | 结合 exact/lossy heap blocks 与移除行数；GiST/GIN 正常 recheck 需区分 |
| `PG.CARDINALITY_MISESTIMATE` | actual rows 与 estimated rows 偏差超过倍率阈值 | warning | ANALYZE | 正确处理 zero、loops、Limit 和并行节点；给统计/相关性原因而非确定结论 |
| `PG.STALE_OR_MISSING_STATS` | 计划相关表统计缺失或长期未 ANALYZE | warning | catalog + EXPLAIN | 已通过 `STATISTICS_MISSING`、`STATISTICS_STALE`、`STATISTICS_TARGET_DISABLED` 和 `PARTITION_STATISTICS_STALE` metadata diagnostics 实现；结合配置阈值、变更计数和父子表状态，不自行运行 ANALYZE |
| `PG.INDEX_ONLY_HEAP_FETCHES` | Index Only Scan 的 Heap Fetches 比例过高 | info | ANALYZE + catalog | 可能由 visibility map、更新频率或 VACUUM 延迟导致；不把 INCLUDE 当唯一解 |
| `PG.NESTED_LOOP_REPEATED_SCAN` | Nested Loop 内侧高 loops 且单次/累计工作量大 | warning | ANALYZE | 小索引点查的高 loops 可能最优；结合累计 buffers、行数和替代 join 可行性 |
| `PG.SUBPLAN_HIGH_LOOPS` | SubPlan 被重复执行且累计成本高 | warning | ANALYZE | 区分 InitPlan、hashed SubPlan 与相关参数；改写需保留 NULL 和重复语义 |
| `PG.CTE_SCAN_HIGH_LOOPS` | CTE Scan/Materialize 被高频重复读取 | warning | ANALYZE | 物化可能是有益缓存；同时展示一次构建与多次扫描成本 |
| `PG.PARTITION_PRUNING_INEFFECTIVE` | Append 扫描多数分区且裁剪效果低 | warning | EXPLAIN + ANALYZE + catalog | 区分 plan-time 与 execution-time pruning、default partition 和参数化 generic plan |
| `PG.PARTITION_FANOUT` | Append/MergeAppend 子计划过多导致 planning/execution 开销 | warning | EXPLAIN + catalog | 阈值结合 planning time 与实际启动子计划数；不建议无条件合并分区 |
| `PG.PARALLEL_WORKER_SHORTFALL` | Workers Launched 明显少于 Workers Planned | info | ANALYZE | 可能是全局 worker 饱和；单次计划不能证明配置错误 |
| `PG.GATHER_SINGLE_NODE_BOTTLENECK` | Gather 后单进程排序/聚合处理大量数据 | warning | ANALYZE | 结合节点耗时、行宽和并行安全性；不强制 planner GUC |
| `PG.HIGH_TEMP_IO` | 查询计划产生大量 temp read/write blocks | warning | ANALYZE | 定位具体 sort/hash/materialize 节点；buffers 是访问次数而非唯一页数 |
| `PG.HIGH_SHARED_BUFFER_READS` | 相对输出行数的 shared/local buffer 访问过高 | warning | ANALYZE | Nested Loop 会重复计数；作为 I/O 代理而非实际磁盘时间或唯一页 |
| `PG.MEMOIZE_LOW_HIT_RATE` | Memoize 缓存命中率低或 eviction/overflow 高 | info | ANALYZE | 低命中不必然比无 Memoize 差；结合内层成本和内存占用 |
| `PG.TRIGGER_EXECUTION_OVERHEAD` | EXPLAIN ANALYZE 中触发器累计耗时/调用数过高 | warning | ANALYZE | 仅消费计划的 Trigger 统计；不展开或执行触发器函数 |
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

后续实现仍按证据分层：语法和确定性问题进入 AST 层；类型、索引、约束、选择率和表规模问题进入
catalog 层；扫描、JOIN、排序、聚合和物化行为进入 EXPLAIN/ANALYZE 或 combined 层；迁移顺序与
事务规则进入 batch 层。规则必须先添加正例、反例、边界和版本测试，再改变本表状态。MySQL 专属语法
和行为不会直接移植到 PostgreSQL。
