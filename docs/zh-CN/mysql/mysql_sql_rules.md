# SQL 规则表 (MySQL 优化器设计与算法备忘)


> **用户指南导航**：
> 面向开发者的完整 MySQL 规则字典、Bad/Good SQL 对照与排查建议，请查阅 [📖 MySQL 规则参考字典 (MySQL Rules Manual)](../rules/mysql_rules.md)。
> 规则配置与阈值调优请查阅 [⚙️ 规则策略与配置指南 (Configuration Guide)](../rules/configuration_guide.md)。
> 本文档主要记录优化器演进过程中关于连接诊断证据与嵌套查询候选评估的设计说明与算法备忘。

## Join Diagnostic Evidence

The `join.no_index` rule checks lookup-key index coverage on both join sides.
`JOIN_NO_INDEX` identifies missing coverage, not a proven inner/driven-table
role in the current physical plan. Index candidates may enable alternative
join orders; their adoption and benefit remain separate evaluation decisions.

`JOIN_BUFFER_USED` retains the algorithm reported by EXPLAIN, including hash
join. Buffer use alone proves neither missing indexes nor a full scan for
every input row. Diagnostic titles and details preserve these boundaries in
English and Chinese without changing issue codes or recommendation policy.

## Nested Query Index Analysis

Public candidate-only notices include the ordered index definition, recorded
query locations, and final decision. Equivalent candidates use the engine's
canonical identity to merge notices without discarding source evidence.
Different key orders remain distinct. The selected index combination owns the
primary whole-query benefit; independent evaluations remain comparisons, not
individual allocations of that combined benefit. Recommendation thresholds
and cost formulas are unchanged.

Phase 2 removes the NDV/row-count admission veto for the existing candidate
families. `MinColumnSelectivity` remains parseable but has no admission effect.
The cost-improvement policy and structural/type/capability guards remain active.
Independent evaluation evidence is not overwritten by combined designs.
Known derived-producer accounting gaps now make recommendation evaluation
explicitly unavailable instead of establishing no whole-query benefit.

Index rejection diagnostics distinguish invalid evidence, valid unused indexes,
and unselected designs. NDV and distinct ratio are descriptive statistics, not
proof that the baseline was retained because of low cardinality. Combination
costs and threshold decisions do not establish independent index benefit.
The diagnostic corrections and candidate decision model are recorded in the [Cost-Driven Index Recommendation documentation](../changes/cost-driven-index-recommendation/README.md).
Phase 2 changes admission as described above, but does not qualify the cost model.

The `table_index` rule receives local predicates and join lookup keys from
WHERE/SELECT subqueries and CTE definitions. Processing these scopes does not
authorize predicate movement across LIMIT, aggregation, or outer-join barriers.
Physical table names shared by inner and outer blocks do not establish
correlation: explicit qualifiers and local alias shadowing take precedence.
Subquery membership requires whole-query cardinality evidence; local IN-list
heuristics cannot reject a nonduplicate candidate or exclude its lookup key
solely because of a low distinct-value ratio. Single-probe row thresholds are
not used to dismiss repeated join or nested-subquery work.

Leading-wildcard LIKE remains a residual predicate. Other filters and lookup
keys may still support useful indexes. Full-text and prefix search are not
automatically equivalent rewrites. Candidate decisions and localized rule
details remain visible when the final recommendation list is empty.

总计 351 条规则。

与表规模、扫描行数和排序行数有关的动态定级统一读取 Agent 创建时传入的
`analysis.DiagnosticPolicy`。默认包含式下界分别为：大表 10000 行、大扫描 1000 行、大排序
10000 行；可通过 `mysql.WithAgentConfig` 中的 `DiagnosticPolicy` 修改。纯 AST 规则不推断数据规模，只有 metadata、
EXPLAIN 或 runtime plan 证据可触发按规模升降级。策略在 Agent 构造时校验并深拷贝冻结，不使用
包级可变全局变量。

| 名字 | 规则 | 说明 | 属性 | 级别 | 已实现 | 备注 |
|---|---|---|---|---|---|---|
| WHERE.001 | IN 列表值过多 | 对于包含大量值的 IN 子句，数据库可能无法有效地使用索引，导致全表扫描或全索引扫描。in条件为 %s，个数为 %s，阈值为 %s | WHERE | error | 是 |  |
| WHERE.002 | IN 子查询没有 WHERE 条件 | 扫描整个子查询表 | WHERE |  | 是 |  |
| WHERE.003 | LIKE 以通配符开头（%xx） | 左模糊匹配在数据库中无法有效利用索引，可能导致全表扫描和性能下降 | WHERE | error | 是 |  |
| WHERE.004 | LIKE 没有通配符 | 应使用 = 运算符 | WHERE |  | 是 |  |
| WHERE.005 | NOT IN 子查询列可能含 NULL | NOT IN 遇到 NULL 返回空 | WHERE |  | 是 |  |
| WHERE.006 | NOT 运算符阻止索引使用 | NOT IN, NOT LIKE, NOT BETWEEN 等 | WHERE |  | 是 |  |
| WHERE.007 | OR 条件引用不同表 | 可能阻止索引使用 | WHERE |  | 是 |  |
| WHERE.008 | SELECT 没有 WHERE 子句 | 全表扫描风险（大小表区分严重级别） | WHERE |  | 是 |  |
| WHERE.009 | WHERE 条件列上的函数或运算 | 使索引失效 | WHERE |  | 是 |  |
| WHERE.010 | WHERE 条件未命中任何索引列 | 可能全表扫描 | WHERE |  | 是 |  |
| WHERE.011 | WHERE条件中使用LIKE运算符时，需要使用% | like条件中没有使用通配符，建议将like改成等号，简单直接。where条件为 %s | WHERE | warn | 是 |  |
| WHERE.012 | where条件中必须使用主键列或者索引列 | where条件中使用主键列或者索引列，查询才会有使用索引的可能，SQL为 %s | WHERE | error | 是 |  |
| WHERE.013 | where条件中禁止使用嵌套子查询 | 嵌套子查询产生Using temporary，子查询结果集较大时会导致大量的磁盘IO。嵌套子查询为 %s | WHERE | warn | 是 |  |
| WHERE.014 | 与 NULL 使用 = 或 != 比较 | sql中=NULL和<>NULL都会返回结果未知,返回结果与业务预期不符。SQL为 %s | WHERE | critical | 是 |  |
| WHERE.015 | 使用反向查询 | 反向查询无法使用索引，SQL为 %s | WHERE | warn | 是 |  |
| WHERE.016 | 多表关联，where条件中不同表的字段存在or | 当 OR 条件中涉及不同表的字段时，数据库在处理这些条件时很难有效使用索引，可能会产生笛卡尔积，建议使用union改写。where条件为 %s | WHERE | error | 是 |  |
| WHERE.017 | 字符串值含前后空格 | 如果存入的字符串开头结尾包含空格，查询的条件不包含，会导致查不到结果，SQL为 %s | WHERE | error | 是 |  |
| WHERE.018 | 应避免在 WHERE 条件中使用函数或其他运算符 | 应避免在 WHERE 条件中使用函数或其他运算符 | WHERE | warn | 是 |  |
| WHERE.019 | 强制sql使用where条件 | SQL语句不带WHERE可能导致检索整个表，增加数据库负载和网络传输量，降低性能，可能返回大量无用数据，影响应用程序响应时间 | WHERE | warn | 是 |  |
| WHERE.020 | 索引列上函数/运算使索引失效 | 在索引列上做运算或函数操作，需要逐行计算，不适用原索引结构，导致索引失效，条件为 %s | WHERE | error | 是 |  |
| WHERE.021 | 索引列与值类型不匹配 | 隐式转换使索引失效 | WHERE |  | 是 |  |
| WHERE.022 | 组合索引最左前缀未使用 | 索引通常遵循最左前缀匹配原则，如果联合索引没有使用首字段，将导致索引失效。where 条件为 %s | WHERE | error | 是 |  |
| WHERE.023 | 避免使用 FORCE INDEX 提示 | 让优化器自行选择 | WHERE |  | 是 |  |
| WHERE.024 | 隐式类型转换 | 字符串列与数字值比较阻止索引使用 | WHERE |  | 是 |  |
| WHERE.025 | UPDATE/DELETE 没有 WHERE 子句 | 意外批量修改，极其危险 | WHERE | critical | 是 |  |
| WHERE.026 | IS NULL 可能绕过索引 | 使用默认值替代 NULL | WHERE |  | 否 |  |
| WHERE.027 | 不建议使用 HAVING 子句 | 不建议使用 HAVING 子句 | WHERE | warn | 否 |  |
| WHERE.028 | 不建议在WHERE条件中使用与过滤字段不一致的数据类型 | 不建议在WHERE条件中使用与过滤字段不一致的数据类型 | WHERE | notice | 否 |  |
| WHERE.029 | 使用 IN 替代 OR | IN 更利于优化器选择索引 | WHERE |  | 否 |  |
| WHERE.030 | 同表同字段不能比较 | 同表同字段进行比较大概率是业务编写的bug，或表结构设计不合理，比较字段为 %s | WHERE | warn | 否 |  |
| WHERE.031 | 建议使用<>代替!= | <> 是SQL标准（ISO/IEC SQL标准）中规定的用于表示“不等于”的符号，无论是兼容性还是可移植性都更好 | WHERE | warn | 否 |  |
| WHERE.032 | 扫描行数超过阈值 | 扫描行数超过阈值，筛选条件必须带上主键或者索引 | WHERE | error | 否 |  |
| WHERE.033 | 查询数据量超过阈值 | 查询数据量超过阈值，筛选条件必须带上主键或者索引 | WHERE | error | 否 |  |
| WHERE.034 | 查询条件是否使用了分区表的字段 | 查询条件如果不使用分区表的分区字段，将产生多分区查询，查询效率较低。条件SQL为 %s | WHERE | warn | 否 |  |
| WHERE.035 | 查询条件永远非真 | 查询条件永远非真，这将导致查询无匹配到的结果 | WHERE | error | 否 |  |
| WHERE.036 | 禁止where条件中出现1=1 | where 1=1属于无效条件，影响可读性，where 条件为 %s | WHERE | warn | 否 |  |
| WHERE.037 | 禁止对联合索引的首字段做非等值操作 | 如果对联合索引时的首字段进行非等值计算，如in、or，将使索引失效。联合索引首字段为 %s | WHERE | warn | 否 |  |
| JOIN.001 | JOIN ON 列字符集不匹配 | 隐式转换阻止索引使用（需DB） | JOIN |  | 是 |  |
| JOIN.002 | JOIN ON 列数据类型不匹配 | 隐式转换阻止索引使用（需DB） | JOIN |  | 是 |  |
| JOIN.003 | JOIN ON 列缺少索引 | 每个驱动行做全表扫描（需DB） | JOIN |  | 是 |  |
| JOIN.004 | JOIN ON 列缺少表别名前缀 | 连接条件如果不使用表的别名，会导致sql出现歧义。连接条件为 %s | JOIN | error | 是 |  |
| JOIN.005 | JOIN ON 条件列上有函数/运算 | 阻止索引使用 | JOIN |  | 是 |  |
| JOIN.006 | JOIN 使用 join buffer | 表示缺少索引（EXPLAIN） | JOIN |  | 是 |  |
| JOIN.007 | JOIN 没有 ON 条件 | 不指定join条件可能产生笛卡尔积，查询结果集过大，查询性能下降。SQL为 %s | JOIN | error | 是 |  |
| JOIN.008 | JOIN 表过多 | 过多的表连接会使查询性能下降，表连接数量超出阈值，数量为 %s，阈值为 %s | JOIN | warn | 是 |  |
| JOIN.009 | JOIN字段必须包含索引 | JOIN字段必须包含索引 | JOIN | error | 是 |  |
| JOIN.010 | 多表关联，关联字段charset不同，可能导致索引失效 | charset不同会产生隐式类型转换，轻则导致索引失效，重则导致关联条件结果不符合预期，关联条件左侧字段%s 的charset为 %s，右侧字段%s 的charset为 %s | JOIN | error | 是 |  |
| JOIN.011 | 建议JOIN字段类型保持一致 | 建议JOIN字段类型保持一致 | JOIN | warn | 是 |  |
| JOIN.012 | 禁止 SELECT * | 当表结构变更时，使用*通配符选择所有列将导致查询行为会发生更改，与业务期望不符，同时查询出无用字段会带来不必要的磁盘I/O，以及网络开销，大幅度降低查询效率。SQL为 %s | JOIN | warn | 是 |  |
| JOIN.013 | 被驱动表 JOIN 列缺少索引 | 无索引导致全表扫描（EXPLAIN） | JOIN |  | 是 |  |
| JOIN.014 | 被驱动表全表扫描 | 缺少连接列索引（EXPLAIN） | JOIN |  | 是 |  |
| JOIN.015 | 驱动表远大于被驱动表 | 应交换连接顺序（EXPLAIN） | JOIN |  | 是 |  |
| JOIN.016 | WHERE 条件使 OUTER JOIN 失效 | WHERE 将 OUTER 转为 INNER | JOIN |  | 否 |  |
| JOIN.017 | 不建议对同一张表连接多次 | 不建议对同一张表连接多次 | JOIN | warn | 否 |  |
| JOIN.018 | 不能使用union | UNION 会对结果进行去重操作，通常比 UNION ALL 更慢。建议使用UNION ALL | JOIN | warn | 否 |  |
| JOIN.019 | 不要混合逗号连接和 ANSI 连接 | 行为不一致 | JOIN |  | 否 |  |
| JOIN.020 | 冗余表连接 | 同表被多次不必要连接 | JOIN |  | 否 |  |
| JOIN.021 | 多表 DELETE/UPDATE | 跨表操作一致性风险 | JOIN |  | 否 |  |
| JOIN.022 | 多表关联，关联字段存在隐式转换 | 隐式类型转换轻则导致索引失效，重则导致关联条件结果不符合预期，关联条件左侧字段类型为 %s，右侧字段类型为 %s | JOIN | error | 否 |  |
| JOIN.023 | 多表连接，应明确连接的类型 | 不指明连接的类型可能产生笛卡尔积，SQL为 %s | JOIN | warn | 否 |  |
| JOIN.024 | 排除连接（反连接）模式检测 | NOT EXISTS 模式中的列不匹配 | JOIN |  | 否 |  |
| JOIN.025 | 跨库 JOIN | 延迟和维护问题 | JOIN |  | 是 |  |

`JOIN.025`（内部类型 `JOIN_CROSS_SCHEMA`）是可配置的治理诊断，不是 MySQL
跨数据库分析能力开关。完整且语义安全的跨库 SQL 仍继续执行逐 relation 的
metadata、EXPLAIN 和 what-if 分析，调用可以在 `err == nil` 时返回该 error
severity Issue；通过 `RulePolicy` 禁用该子规则只隐藏诊断，不改变关系绑定能力。
`lower_case_table_names=0` 下数据库名按大小写区分，mode 1/2 使用对应规范化身份。
| GROUP/ORDER.001 | GROUP BY 列引用不同表 | 需要临时表 | GROUP/ORDER |  | 是 |  |
| GROUP/ORDER.002 | GROUP BY 列过多 | Notice≥3, Warning≥5 | GROUP/ORDER |  | 是 |  |
| GROUP/ORDER.003 | ORDER BY RAND() 效率低 | 不建议使用 ORDER BY RAND() | GROUP/ORDER | warn | 是 |  |
| GROUP/ORDER.004 | ORDER BY 使用函数/表达式 | 每次进行分组或排序时都需要计算表达式或函数的值，这会增加额外的计算开销；使用表达式或函数后，数据库无法有效利用索引进行排序或分组，这会导致全表扫描或增加临时表的使用，进一步降低性能。部分sql为 %s | GROUP/ORDER | error | 是 |  |
| GROUP/ORDER.005 | ORDER BY 列过多 | Notice≥3, Warning≥5 | GROUP/ORDER |  | 是 |  |
| GROUP/ORDER.006 | ORDER BY 长字符串列排序低效 | 增加内存和 CPU 开销（阈值255） | GROUP/ORDER |  | 是 |  |
| GROUP/ORDER.007 | ORDER BY 项不是列引用 | 常量/子查询等产生意外结果 | GROUP/ORDER |  | 是 |  |
| GROUP/ORDER.008 | group by字段来自不同表 | group by字段来自不同表会无法有效利用索引导致使用临时文件，SQL为 %s | GROUP/ORDER | warn | 是 |  |
| GROUP/ORDER.009 | order by 中出现非基于列的排序 | order by 中出现非基于列的排序，SQL为 %s | GROUP/ORDER | error | 是 |  |
| GROUP/ORDER.010 | order by 字段数过多 | 过多的排序将严重影响性能，order by 个数为 %s，阈值为 %s，SQL为 %s | GROUP/ORDER | warn | 是 |  |
| GROUP/ORDER.011 | 不建议ORDER BY 的条件为表达式 | 不建议ORDER BY 的条件为表达式 | GROUP/ORDER | warn | 是 |  |
| GROUP/ORDER.012 | 不建议在 ORDER BY 语句中对多个不同条件使用不同方向的排序 | 不建议在 ORDER BY 语句中对多个不同条件使用不同方向的排序 | GROUP/ORDER | notice | 是 |  |
| GROUP/ORDER.013 | 不建议对常量进行 GROUP BY | 不建议对常量进行 GROUP BY | GROUP/ORDER | notice | 是 |  |
| GROUP/ORDER.014 | 建议为GROUP BY语句添加ORDER BY条件 | 建议为GROUP BY语句添加ORDER BY条件 | GROUP/ORDER | warn | 是 |  |
| GROUP/ORDER.015 | 长字段排序 | 对长字段进行order by会产生较大的排序开销，增加磁盘IO，可能使用临时表导致内存增加，无法有效利用索引。长字段为 %s，字段类型为 %s | GROUP/ORDER | error | 是 |  |
| GROUP/ORDER.016 | GROUP BY 使用常量/序号 | 脆弱且不可移植 | GROUP/ORDER | notice | 是 |  |
| GROUP/ORDER.017 | GROUP BY 后应添加显式 ORDER BY | MySQL 不保证 GROUP BY 顺序 | GROUP/ORDER |  | 是 |  |
| GROUP/ORDER.018 | ORDER BY 使用常量列 | 无意义的排序 | GROUP/ORDER | notice | 是 |  |
| GROUP/ORDER.019 | ORDER BY 混合 ASC/DESC | 阻止索引使用 | GROUP/ORDER | notice | 是 |  |
| GROUP/ORDER.020 | 不建议使用文件排序 | 不建议使用文件排序 | GROUP/ORDER | error | 否 |  |
| GROUP/ORDER.021 | 等值测试列上冗余 GROUP BY | 冗余分组 | GROUP/ORDER |  | 否 |  |
| GROUP/ORDER.022 | 非确定性 GROUP BY | 非聚合列不在 GROUP BY 中返回不可预测值 | GROUP/ORDER |  | 否 |  |
| 子查询.001 | IN 子查询可改写为 JOIN | JOIN 通常更高效 | 子查询 | info | 是 | 探索性 semi-join 候选，不生成普通 JOIN 改写 |
| 子查询.002 | WHERE 中的标量子查询 | 每次外部查询的每一行都需要执行一次标量子查询。这可能导致大量的计算开销，尤其是当外部查询返回大量行时。SQL为 %s | 子查询 | warn | 是 |  |
| 子查询.003 | not in 子查询中有空值 | not in 子查询中有NULL，导致判断结果为空，条件为 %s | 子查询 | warn | 是 |  |
| 子查询.004 | 不推荐使用子查询 | 子查询可能产生临时表存储查询结果，空间消耗较高。SQL为 %s | 子查询 | warn | 否 |  |
| 子查询.005 | 依赖子查询检测 | DEPENDENT SUBQUERY，每外部行执行一次 | 子查询 |  | 是 |  |
| 子查询.006 | 子查询嵌套深度超限 | 子查询嵌套层数不建议超过阈值 | 子查询 | warn | 是 |  |
| 子查询.007 | 子查询总数超限 | 默认最大 10 个 | 子查询 |  | 是 |  |
| 子查询.008 | 高开销物化子查询 | 大临时表开销（阈值 cost>1000） | 子查询 |  | 是 |  |
| 子查询.009 | 不建议在子查询中使用LIMIT | 不建议在子查询中使用LIMIT | 子查询 | warn | 否 |  |
| 子查询.010 | 子查询函数触发重新计算 | 子查询内函数可能多次执行 | 子查询 |  | 否 |  |
| 子查询.011 | 派生表中不能使用 LIMIT | MySQL 限制 | 子查询 |  | 否 |  |
| DML.001 | INSERT 显式设置自增列 | 让数据库生成自增值 | DML |  | 是 |  |
| DML.002 | SELECT FOR UPDATE 锁警告 | 锁争用和死锁风险 | DML |  | 是 |  |
| DML.003 | UPDATE/DELETE 没有 WHERE | 危险的批量操作 | DML | critical | 部分 |  |
| DML.004 | INSERT ON DUPLICATE KEY UPDATE | 锁争用风险 | DML |  | 否 |  |
| DML.005 | INSERT 列数必须匹配值数 | 基本完整性检查 | DML |  | 否 |  |
| DML.006 | INSERT 必须指定列名 | 若插入没有显示列名，当表结构变化增删列或者列顺序变化后，导致数据不符合预期。SQL为 %s | DML | warn | 是 |  |
| DML.007 | INSERT 行数限制 | 批量 INSERT 不超阈值 | DML |  | 否 |  |
| DML.008 | TRUNCATE vs DELETE 全表删除 | TRUNCATE 更高效 | DML |  | 否 |  |
| DML.009 | UPDATE SET 中 AND 误用 | `SET a=1 AND b=2` 被解析为 `SET a=(1 AND b=2)` | DML |  | 否 |  |
| DML.010 | UPDATE/DELETE 影响行数限制 | 超阈值预警（如10000行） | DML |  | 否 |  |
| DML.011 | UPDATE/DELETE 禁止 LIMIT | 非确定性行选择 | DML |  | 否 |  |
| DML.012 | UPDATE/DELETE 禁止 ORDER BY | 非标准行为 | DML |  | 否 |  |
| DML.013 | UPDATE/DELETE操作影响行数不建议超过阈值 | UPDATE/DELETE操作影响行数不建议超过阈值 | DML |  | 否 |  |
| DML.014 | delete,update语句中禁止使用连接 | delete，update中使用连接，可能导致多表锁定，SQL为 %s | DML | error | 否 |  |
| DML.015 | update语句更新索引列 | 索引列发生变化，需要消耗资源更新索引结构。索引字段为 %s | DML | warn | 否 |  |
| DML.016 | 不建议使用INSERT ... SELECT | 使用 INSERT ... SELECT 在默认事务隔离级别下，可能会导致对查询的表施加表级锁。SQL为 %s | DML | error | 否 |  |
| DML.017 | 不建议使用TRUNCATE操作 | truncate删除表数据后较难恢复，请慎重评估。SQL为 %s | DML | error | 否 |  |
| DML.018 | 不建议对表进行全索引扫描 | 不建议对表进行全索引扫描 | DML | warn | 否 |  |
| DML.019 | 不建议对表进行索引跳跃扫描 | 不建议对表进行索引跳跃扫描 | DML | error | 否 |  |
| DML.020 | 严禁dml语句中带有limit条件 | DML语句中带有limit条件，将导致执行结果不可控。SQL为 %s | DML | error | 否 |  |
| DML.021 | 严禁dml语句中带有order by条件 | DML语句中带有order by条件，将导致执行结果不可控。SQL为 %s，排序可能会消耗大量的CPU和内存资源，容易产生性能问题，并且在并发场景下可能会锁定更多的行，增加锁竞争的可能性，对于更新与删除操作应该尽可能用确定的过滤条件。 | DML | error | 否 |  |
| DML.022 | 主键更新 | 违反引用完整性 | DML |  | 否 |  |
| DML.023 | 单条INSERT语句 | 单条INSERT语句，建议批量插入不超过阈值 | DML | warn | 否 |  |
| DML.024 | 建议UPDATE/DELETE操作使用WHERE条件 | 建议UPDATE/DELETE操作使用WHERE条件 | DML | error | 否 |  |
| DML.025 | 禁止DML语句中带用 "LIMIT" 条件 | 禁止DML语句中带用 "LIMIT" 条件 | DML |  | 否 |  |
| DML.026 | 禁止UPDATE主键字段 | 主键是稳定和唯一的标识，不应包含任何业务逻辑或需要频繁更新的信息，因此产生的索引维护导致性能下降，并发时还会产生死锁。主键字段为 %s | DML | error | 否 |  |
| DML.027 | 禁止dml语句中where条件中包含恒真或恒假条件 | dml语句中where条件中包含恒真或恒假条件，将导致执行结果不符合预期，恒真或恒假条件为 %s | DML | error | 否 |  |
| DML.028 | 避免在UPDATE/DELETE语句中使用子查询 | 子查询在执行过程中可能会被多次评估，特别是嵌套子查询或相关子查询，导致性能显著下降；数据库优化器在处理复杂子查询时，可能无法生成高效的执行计划；会使 SQL 语句变得复杂；可能导致更多的行被锁定，增加了锁争用的概率。SQL为 %s | DML | error | 否 |  |
| DDL.001 | DDL操作的表大小限制 | 对大表做ddl变更时，耗时较久，且可能会锁表，建议业务低峰期操作，当前为 %s byte，阈值为 %s | DDL | warn | 否 |  |
| DDL.002 | DDL语句中不建议使用中文全角引号 | 使用了中文全角引号，可能导致兼容性问题，sql为 %s | DDL | error | 否 |  |
| DDL.003 | alter table表字段禁止使用first，after | alter table时使用first或after，将导致锁表。sql为 %s | DDL | warn | 否 |  |
| DDL.004 | 不建议主键使用自增 | 不建议主键使用自增 | DDL | warn | 否 |  |
| DDL.005 | 不建议修改表的默认字符集 | 不建议修改表的默认字符集 | DDL | warn | 否 |  |
| DDL.006 | 列必须有注释 | 所有列须有描述性注释 | DDL |  | 否 |  |
| DDL.007 | 列必须有默认值 | 非自增/非PK/非BLOB列须有默认值 | DDL |  | 否 |  |
| DDL.008 | 删除主键/外键预警 | 需 DBA 确认 | DDL |  | 否 |  |
| DDL.009 | 删除全表时建议使用 TRUNCATE 替代 DELETE | 删除全表时建议使用 TRUNCATE 替代 DELETE | DDL | warn | 否 |  |
| DDL.010 | 删除列预警 | 删除列是高风险操作 | DDL |  | 否 |  |
| DDL.011 | 合并多个 ALTER 语句 | 同表多个 ALTER 应合并为一条 | DDL |  | 否 |  |
| DDL.012 | 向后兼容性检查 | 检测破坏性 schema 变更 | DDL |  | 否 |  |
| DDL.013 | 存在多条对同一个表的修改语句 | 存在多条对同一个表的修改语句，建议合并成一个ALTER语句 | DDL |  | 否 |  |
| DDL.014 | 对字段创建约束前，建议先创建索引 | 创建约束前，先行创建索引，约束可作用于二级索引，避免全表扫描，提高性能。字段为 %s | DDL | error | 否 |  |
| DDL.015 | 建议使用规定的数据库排序规则 | 建议使用规定的数据库排序规则 | DDL | warn | 否 |  |
| DDL.016 | 建议在执行DELETE/DROP/TRUNCATE等操作前进行备份 | 建议在执行DELETE/DROP/TRUNCATE等操作前进行备份 | DDL | warn | 否 |  |
| DDL.017 | 强制包含指定列 | 如 created_at, updated_at | DDL |  | 否 |  |
| DDL.018 | 强制字符集（utf8mb4） | 只允许指定字符集 | DDL |  | 否 |  |
| DDL.019 | 强制存储引擎（InnoDB） | 只允许 InnoDB | DDL |  | 否 |  |
| DDL.020 | 强制排序规则 | 只允许指定 collation | DDL |  | 否 |  |
| DDL.021 | 新建表建议加入 IF NOT EXISTS，保证重复执行不报错 | 新建表建议加入 IF NOT EXISTS，保证重复执行不报错。SQL为 %s | DDL | error | 否 |  |
| DDL.022 | 禁止 CREATE TABLE AS SELECT | 防止隐式数据丢失 | DDL |  | 否 |  |
| DDL.023 | 禁止drop非空数据库 | 如果database中存在表，则不允许删除，防止误删除 | DDL | error | 否 |  |
| DDL.024 | 禁止临时表 | 会话级开销和复制问题 | DDL |  | 否 |  |
| DDL.025 | 禁止使用RENAME或CHANGE对表名字段名进行修改 | 禁止使用RENAME或CHANGE对表名字段名进行修改 | DDL | warn | 否 |  |
| DDL.026 | 禁止分区表 | 分区表增加管理复杂性 | DDL |  | 否 |  |
| DDL.027 | 禁止列位置更改 | 大表重排列影响性能 | DDL |  | 否 |  |
| DDL.028 | 禁止列类型更改 | 可能导致数据丢失或截断 | DDL |  | 否 |  |
| DDL.029 | 禁止列级字符集 | 字符集应在表/库级别设置 | DDL |  | 否 |  |
| DDL.030 | 禁止删除索引 | 禁止删除索引，索引名为 %s | DDL | error | 否 |  |
| DDL.031 | 禁止删除表 | 禁止删除表，表名为 %s | DDL | error | 否 |  |
| DDL.032 | 禁止外键 | 外键影响分片、DDL和锁 | DDL |  | 否 |  |
| DDL.033 | 禁止存储过程 | 可移植性和调试困难 | DDL |  | 否 |  |
| DDL.034 | 禁止视图 | 可能掩盖性能问题 | DDL |  | 否 |  |
| DDL.035 | 禁止触发器 | 隐藏性能成本 | DDL |  | 否 |  |
| DDL.036 | 禁止进行删除主键的操作 | 禁止进行删除主键的操作 | DDL | error | 否 |  |
| DDL.037 | 禁止进行删除列的操作 | 禁止进行删除列的操作 | DDL | error | 否 |  |
| DDL.038 | 禁止进行删除外键的操作 | 禁止进行删除外键的操作 | DDL | error | 否 |  |
| DDL.039 | 禁止除索引外的DROP操作 | 禁止除索引外的DROP操作 | DDL | error | 否 |  |
| DDL.040 | 表必须有主键 | 数据完整性、复制、在线DDL工具要求 | DDL |  | 否 |  |
| DDL.041 | 表必须有注释 | 所有表须有描述性注释 | DDL |  | 否 |  |
| DDL.042 | 表至少有一列 | 基础完整性检查 | DDL |  | 否 |  |
| LIMIT.001 | LIMIT 值超限 | 一次取太多行（默认10000） | LIMIT |  | 是 |  |
| LIMIT.002 | LIMIT 没有 ORDER BY | LIMIT 查询建议使用ORDER BY | LIMIT | warn | 是 |  |
| LIMIT.003 | LIMIT+OFFSET 性能退化 | 大 OFFSET 扫描并丢弃行 | LIMIT |  | 是 |  |
| LIMIT.004 | 不推荐使用 OFFSET 分页 | 推荐游标分页 | LIMIT |  | 是 |  |
| 执行计划.001 | FORCE INDEX 分析 | 分析 FORCE INDEX 提示正确性 | 执行计划 |  | 是 |  |
| 执行计划.002 | JOIN buffer 使用 | 表示缺少索引 | 执行计划 |  | 是 |  |
| 执行计划.003 | JOIN 列无索引 | 被驱动表 JOIN 列缺索引 | 执行计划 |  | 是 |  |
| 执行计划.004 | JOIN 被驱动表全表扫描 | 缺少连接列索引 | 执行计划 |  | 是 |  |
| 执行计划.005 | JOIN 驱动表选择不当 | 驱动表远大于被驱动表 | 执行计划 |  | 是 |  |
| 执行计划.006 | filesort 检测 | 额外排序开销（默认排序行数 ≥10000 为 error；阈值由 Agent 的 DiagnosticPolicy 配置） | 执行计划 | info/warning/error | 是 |  |
| 执行计划.007 | 临时表检测 | GROUP BY/DISTINCT 等触发 | 执行计划 |  | 是 |  |
| 执行计划.008 | 依赖子查询 | DEPENDENT SUBQUERY 每行执行 | 执行计划 |  | 是 |  |
| 执行计划.009 | 全表扫描检测 | EXPLAIN type=ALL | 执行计划 | info/warning/error/critical | 部分 | 小表为 info；按扫描规模升级，达到极大规模且索引建议被阻断时可升 critical |
| 执行计划.010 | 新索引推荐（ESR/ERS） | 基于 DB2/DTA 算法推荐最优索引 | 执行计划 |  | 是 |  |
| 执行计划.011 | 索引列隐式类型转换 | 阻止索引使用 | 执行计划 |  | 是 |  |
| 执行计划.012 | 索引选择性差 | 索引扫描高百分比行（>30%） | 执行计划 |  | 是 |  |
| 执行计划.013 | 覆盖索引推荐 | 扩展索引包含 SELECT 列避免回表 | 执行计划 |  | 是 |  |

对同一 CNF 中的多个等值列，`执行计划.010` 不再仅因单列区分度低就全部
淘汰；当 NDV 组合估算能达到选择性阈值时，保留联合索引候选，再由 whole-query
what-if 判断是否输出 DDL。持久索引列形状只使用统计信息，不依赖当次 SQL 的字面量值。
| 索引.001 | 禁止对联合索引左侧字段进行IN 、OR等非等值查询 | 禁止对联合索引左侧字段进行IN 、OR等非等值查询 | 索引 | warn | 是 |  |
| 索引.002 | 索引列顺序应匹配查询（ESR） | 组合索引列顺序对齐查询条件 | 索引 |  | 是 |  |
| 索引.003 | DDLCheckIndexTooManyDesc = "单字段上的索引数量不建议 | DDLCheckIndexTooManyDesc = "单字段上的索引数量不建议超过阈值" | 索引 |  | 否 |  |
| 索引.004 | SQL查询条件需要走索引 | SQL查询条件需要走索引 | 索引 | warn | 否 |  |
| 索引.005 | 不建议创建冗余索引 | 不建议创建冗余索引 | 索引 | error | 否 |  |
| 索引.006 | 主键包含的列数不建议超过阈值 | 主键包含的列数不建议超过阈值 | 索引 | warn | 否 |  |
| 索引.007 | 主键只允许 INT/BIGINT | 性能和存储考虑 | 索引 |  | 否 |  |
| 索引.008 | 主键建议使用 BIGINT 无符号类型 | 主键建议使用 BIGINT 无符号类型，即 BIGINT UNSIGNED | 索引 | warn | 否 |  |
| 索引.009 | 主键建议使用自增 | 主键建议使用自增 | 索引 | warn | 否 |  |
| 索引.010 | 主键类型限制 | 使用整数类型作为主键具有许多优势，包括提高性能和效率、减少内存消耗、保证数据一致性、支持索引操作等 | 索引 | warn | 否 |  |
| 索引.011 | 单个索引中的最大列数量 | 组合索引中的列数量控制在 3 到 5 列之间是比较合适的。这样可以平衡查询性能、内存消耗、索引维护成本和索引选择的难度 | 索引 | warn | 否 |  |
| 索引.012 | 单表索引最大数量 | 当一个表拥有过多的索引时，会导致空间占用增加，插入、更新和删除性能下降，索引维护成本增加， 内存消耗增加和 索引选择困难 | 索引 | warn | 否 |  |
| 索引.013 | 可空列在唯一索引中 | 可能导致意外行为 | 索引 |  | 否 |  |
| 索引.014 | 唯一索引命名规范（uniq_ 前缀） | 唯一索引须以 uniq_ 开头 | 索引 |  | 否 |  |
| 索引.015 | 建议UNIQUE索引使用固定前缀 | 建议UNIQUE索引使用固定前缀 | 索引 | warn | 否 |  |
| 索引.016 | 建议在组合索引中将区分度高的字段靠前放 | 在组合索引中将区分度高的字段靠前放置，能够缩小查询的范围，减少扫描的记录行数，降低回表查询的频率，从而提高查询性能。字段 %s 需要在字段 %s 前面 | 索引 | error | 否 |  |
| 索引.017 | 建议索引字段对区分度大于阈值 | 区分度较低的字段建立索引没有意义，且额外占用存储空间，查询优化器可能并不会实际使用。区分度计算方式：字段取值数 / 总行数。字段 %s 的区分度为 %s，低于阈值 %s | 索引 | error | 否 |  |
| 索引.018 | 建议连库查询时 | 建议连库查询时，确保SQL执行计划中使用的索引区分度大于阈值 | 索引 | error | 否 |  |
| 索引.019 | 当前索引不佳 | 当前该表的已有索引不能满足该语句的使用要求，cost较高，需新建索引 | 索引 | error | 否 |  |
| 索引.020 | 检测重复/冗余索引 | 索引前缀被其他索引覆盖 | 索引 |  | 否 |  |
| 索引.021 | 每表至少有一个索引 | 基本性能保障 | 索引 |  | 否 |  |
| 索引.022 | 禁止 BLOB/TEXT 索引 | 无法有效索引大对象 | 索引 |  | 否 |  |
| 索引.023 | 禁止使用全文索引 | 禁止使用全文索引 | 索引 | warn | 否 |  |
| 索引.024 | 禁止使用的索引类型 | InnoDB 存储引擎不仅支持 B-tree 索引，还支持哈希索引、全文索引和空间索引等多种类型的索引，这些索引类型可以满足不同的查询需求和数据类型，当前规则配置不允许使用%s索引类型 | 索引 | error | 否 |  |
| 索引.025 | 禁止使用空间字段和空间索引 | 禁止使用空间字段和空间索引，表 %s 的字段 %s 是空间字段 | 索引 | warn | 否 |  |
| 索引.026 | 禁止将BLOB类型的列加入索引 | 禁止将BLOB类型的列加入索引 | 索引 | error | 否 |  |
| 索引.027 | 索引中包含重复列 | 索引中包含重复列，将创建失败，SQL为 %s | 索引 | error | 否 |  |
| 索引.028 | 索引包含的字段个数限制 | 组合索引中的列数量控制在3到5列之间是比较合适的，这样可以平衡查询性能、内存消耗、索引维护成本和索引选择的难度。当前索引中元素个数为 %s，阈值为 %s，SQL为 %s | 索引 |  | 否 |  |
| 索引.029 | 索引名不能为空 | 要求显式索引名 | 索引 |  | 否 |  |
| 索引.030 | 索引命名格式限制 | 索引命名不符合规范，索引名为 %s，规范为 %s | 索引 | warn | 否 |  |
| 索引.031 | 索引命名规范（idx_ 前缀） | 普通索引须以 idx_ 开头 | 索引 |  | 否 |  |
| 索引.032 | 索引字段需要有非空约束 | 给索引字段添加非空约束可以简化索引维护，提高查询性能。字段为 %s | 索引 | warn | 否 |  |
| 索引.033 | 索引禁止使用长字段 | 长字段类型禁止创建索引，性能较差。长字段类型为 %s，SQL为 %s | 索引 | error | 否 |  |
| 索引.034 | 表索引个数限制 | 索引个数超出限额，SQL执行后的个数为: %s, 限额为 %s | 索引 |  | 否 |  |
| 索引.035 | 限制每索引最大列数 | 组合索引列限制（默认5） | 索引 |  | 否 |  |
| 索引.036 | 限制每表最大索引数 | 过多索引减慢写入（5-10） | 索引 |  | 否 |  |
| 列.001 | 禁止 INSERT/UPDATE 显式设置自增列 | 让数据库生成 | 列 |  | 是 |  |
| 列.002 | BLOB 和 TEXT 类型的字段不建议设置为 NOT NULL | BLOB 和 TEXT 类型的字段不建议设置为 NOT NULL | 列 | warn | 否 |  |
| 列.003 | CHAR 长度限制 | 超阈值应用 VARCHAR | 列 |  | 否 |  |
| 列.004 | CHAR长度大于20时 | CHAR长度大于20时，必须使用VARCHAR类型 | 列 | error | 否 |  |
| 列.005 | IP 地址存储为整数 | INET_ATON()/INET_NTOA() | 列 |  | 否 |  |
| 列.006 | LOB 和 TEXT 类型的字段默认值只能为NULL | LOB 和 TEXT 类型的字段默认值只能为NULL | 列 | warn | 否 |  |
| 列.007 | NOT NULL约束时需要设置默认值 | 应用程序开发人员忘记为必填字段提供值，而该字段%s具有 NOT NULL 约束且没有默认值，这可能导致数据不一致或操作失败。 | 列 | warn | 否 |  |
| 列.008 | TIMESTAMP 类型的列必须添加默认值 | TIMESTAMP 类型的列必须添加默认值 | 列 | warn | 否 |  |
| 列.009 | VARCHAR 长度不应超实际限制 | 过大定义浪费存储元数据 | 列 |  | 否 |  |
| 列.010 | 不建议使用 BLOB 或 TEXT 类型 | 不建议使用 BLOB 或 TEXT 类型 | 列 | notice | 否 |  |
| 列.011 | 不建议使用enum类型 | 不建议使用enum类型，表为 %s，字段为 %s。enum类型可维护性差，如果需要向 ENUM 列中添加新的值，必须修改表结构，这通常涉及到 ALTER TABLE 操作 | 列 | warn | 否 |  |
| 列.012 | 不建议使用set类型 | 不建议使用set类型，表为 %s，字段为 %s。set类型可维护性差，集合的修改需要重新定义列，这通常涉及到 ALTER TABLE 操作 | 列 | warn | 否 |  |
| 列.013 | 不建议使用timestamp类型 | 不建议使用timestamp类型，业务侧处理时需考虑时区转换。表为 %s，字段为 %s | 列 | warn | 否 |  |
| 列.014 | 使用 DECIMAL 而非 FLOAT/DOUBLE | 浮点有精度问题 | 列 |  | 否 |  |
| 列.015 | 使用TEXT 类型的字段建议和原表进行分拆，与原表主键单独组成另外一个表进行存放 | 使用TEXT 类型的字段建议和原表进行分拆，与原表主键单独组成另外一个表进行存放。表名为 %s | 列 | notice | 否 |  |
| 列.016 | 列类型黑名单 | 禁止创建特定列类型 | 列 |  | 否 |  |
| 列.017 | 唯一键命名限制 | 默认为 uk_<表名>_<唯一键包含的列名组合>，长度不超过63 | 列 | warn | 否 |  |
| 列.018 | 字段命名 | 字段命名不符合规范，字段为 %s，规范的正则表达式为 %s，长度阈值为 %s | 列 | warn | 否 |  |
| 列.019 | 建表DDL需要包含更新时间字段且默认值为CURRENT_TIMESTAMP ON | 建表DDL需要包含更新时间字段且默认值为CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP | 列 | warn | 否 |  |
| 列.020 | 建议建表DDL包含创建时间字段且默认值为CURRENT_TIMESTAMP | 建议建表DDL包含创建时间字段且默认值为CURRENT_TIMESTAMP | 列 | warn | 否 |  |
| 列.021 | 建议用BIGINT类型代替DECIMAL | CPU不支持对decimal的直接运算，建议用BIGINT类型代替DECIMAL。表名为 %s | 列 | notice | 否 |  |
| 列.022 | 强制NOT NULL约束 | 表中存在NULL值会导致数据不完整性、索引性能下降、数据统计误差等 | 列 | warn | 否 |  |
| 列.023 | 强制列带有注释 | 简要的注释可以帮助开发者理解表含义和字段含义，建议注释最大长度63 | 列 | warn | 否 |  |
| 列.024 | 强制列设置默认值 | 强制列设置默认值可以提高数据的完整性、简化应用逻辑、避免错误、保护数据库结构，并简化数据库迁移过程。此规范不检查 "PRIMARY KEY", "JSON", "BLOB", "TEXT", "GEOMETRY", "AUTO_INCREMENT", "GENERATED" 类型 | 列 | warn | 否 |  |
| 列.025 | 强制自增列使用整数类型 | 整数类型作为主键，可以提高存储效率和索引效率，方便排序，保证数据类型一致性 | 列 | error | 否 |  |
| 列.026 | 强制表中包含特定列 | 在数据库表中包含特定列（如 id、create_time、update_time 等）有助于提高数据管理、查询和维护的效率，并增强数据的可追溯性和一致性 | 列 | warn | 否 |  |
| 列.027 | 整型定义建议采用 INT(10) 或 BIGINT(20) | 整型定义建议采用 INT(10) 或 BIGINT(20) | 列 | notice | 否 |  |
| 列.028 | 禁止 ENUM/SET/BIT 类型 | ENUM 不灵活，用查找表替代 | 列 |  | 否 |  |
| 列.029 | 禁止使用CHANGE COLUMN | CHANGE COLUMN 在某些情况下可能会引起一些问题和风险。因此，可以考虑使用 RENAME COLUMN 和 MODIFY COLUMN 分别修改列的名称和类型，以提高语句的可读性、降低风险，并简化数据库维护工作。 | 列 | error | 否 |  |
| 列.030 | 禁止使用的列类型 | 数据库中的%s等字段类型，在某些情况下可能会导致性能或存储问题 | 列 | error | 否 |  |
| 列.031 | 禁止修改列类型 | 修改列类型可能会导致数据丢失或损坏，导致现有索引失效，影响现有应用程序的兼容性。表 %s 的字段 %s 原有类型为 %s，修改后类型为 %s | 列 | error | 否 |  |
| 列.032 | 禁止删除字段 | 禁止删除字段，表名为 %s，字段名为 %s | 列 | error | 否 |  |
| 列.033 | 禁止删除有索引的列 | 删除一个有索引%s的列%s可能会影响查询性能、应用程序依赖、数据完整性、数据迁移成本和回滚成本等方面 | 列 | error | 否 |  |
| 列.034 | 禁止单独定义列的字符集 | 单独为某个列定义字符集可能会导致数据不一致性、索引效率下降、应用逻辑复杂化、存储和内存开销增加以及数据转换问题等潜在问题。排查出列名: %s 设置字符集为: %s | 列 | error | 否 |  |
| 列.035 | 禁止变更表中的列顺序 | 改变表中列的顺序可能会引起应用程序兼容性问题、数据迁移成本增加、索引重建成本增加、应用程序重新测试和维护复杂性增加等问题 | 列 | error | 否 |  |
| 列.036 | 禁止缩短字段长度 | 禁止缩短字段长度，表名为 %s，字段名为 %s | 列 | error | 否 |  |
| 列.037 | 精确浮点数建议使用DECIMAL | 精确浮点数建议使用DECIMAL | 列 | notice | 否 |  |
| 列.038 | 自增列命名格式限制 | 默认为id，最大长度63 | 列 | warn | 否 |  |
| 列.039 | 自增列命名规范 | 不叫 "id" 则警告 | 列 |  | 否 |  |
| 列.040 | 自增列必须是 UNSIGNED | 翻倍可用范围 | 列 |  | 否 |  |
| 列.041 | 自增列必须是整数类型 | INT 或 BIGINT | 列 |  | 否 |  |
| 列.042 | 自增列需要附加UNSIGNED | 自增列建议附加UNSIGNED, 例如使用BIGINT UNSIGNED、INT UNSIGNED等数据类型，节省存储空间 | 列 | warn | 否 |  |
| 列.043 | 自增初始值必须为 1 | 一致的起始点 | 列 |  | 否 |  |
| 列.044 | 表的初始AUTO_INCREMENT值建议为0 | 表的初始AUTO_INCREMENT值建议为0 | 列 |  | 否 |  |
| 列.045 | 限制 BLOB/TEXT 使用 | 影响性能和内存 | 列 |  | 否 |  |
| 列.046 | 限制 JSON 类型使用 | 索引支持有限 | 列 |  | 否 |  |
| 列.047 | 限制CHAR类型长度 | CHAR类型为定长字段，未使用的字段长度将造成空间浪费 | 列 | error | 否 |  |
| 列.048 | 限制VARCHAR类型长度 | 较长的列可能会导致查询性能下降，超过%s的字段类型建议设置为text | 列 | error | 否 |  |
| 列.049 | 限制最大插入行数 | 避免大事务，以及降低发生回滚对业务的影响，具体规则阈值可以根据业务需求调整,当前阈值设置: %s, 当前SQL插入条数为: %s | 列 | error | 否 |  |
| 列.050 | 限制表自增列的初始设定值 | 自增列的初始值大小限制，避免数据空洞。 | 列 | warn | 否 |  |
| 表.001 | 可以使用的charset | 限制允许使用的字符集有助于确保数据的一致性和可靠性，避免字符集不匹配引起的问题，提高数据的可移植性和可维护性 | 表 | warn | 否 |  |
| 表.002 | 可以使用的collation | 限制允许使用的字符序有助于确保数据的一致性和可靠性，避免字符序不匹配引起的排序和比较问题，提高数据的可移植性和可维护性 | 表 | warn | 否 |  |
| 表.003 | 建表时 | 建表时，自增字段只能设置一个 | 表 | notice | 否 |  |
| 表.004 | 强制表包含主键 | 主键可以确保数据唯一性、提高查询效率、建立数据关联、提升表的标识性和索引优化，增强数据库完整性和性能 | 表 | error | 否 |  |
| 表.005 | 改表时 | 改表时，表空间超过指定大小(MB)时使用gh-ost上线 | 表 |  | 否 |  |
| 表.006 | 禁止flush table操作 | 禁止flush table操作 | 表 | error | 否 |  |
| 表.007 | 禁止使用分区表 | 分区表提高查询性能、数据管理效率，但增加了复杂性、限制一些功能，可能导致性能下降和备份恢复困难。 | 表 | warn | 否 |  |
| 表.008 | 禁止使用外键 | 外键的维护会增加数据库操作的性能开销，增加数据库结构的复杂性，限制了数据库的灵活性 | 表 | error | 否 |  |
| 表.009 | 禁止使用触发器 | 触发器可能导致性能下降、死锁、难以调试、数据完整性问题和隐式操作，需要谨慎设计和使用，以避免潜在的风险。 | 表 | error | 否 |  |
| 表.010 | 缺少表注释 \|\| 注释长度限制 | 是否校验表注释，和注释的最大长度。给表添加注释可提高文档化、可读性，减少错误，便于审计和自动化工具支持 | 表 | warn | 否 |  |
| 表.011 | 表主键只能有一个字段 | 表主键包含的字段大于1，会增加表的复杂度，SQL为 %s | 表 | error | 否 |  |
| 表.012 | 表命名格式限制 | 默认仅允许小写字母和下划线，长度不超过63 | 表 | warn | 否 |  |
| 表.013 | 表字段个数限制 | 字段个数超出限额，SQL执行后的个数为: %s, 限额为 %s | 表 | error | 否 |  |
| 表.014 | 表的列数不建议超过阈值 | 表的列数不建议超过阈值 | 表 | notice | 否 |  |
| 表.015 | 表的大字段个数限制 | 表的大字段个数超出限额，SQL执行后个数为: %s，超出限额 %s | 表 | warn | 否 |  |
| 表.016 | 表行数超过阈值，建议对表进行拆分 | 表行数超过阈值，建议对表进行拆分，表 %s 当前为 %s 行，阈值为 %s | 表 | warn | 否 |  |
| 表.017 | 限制待删除表的命名格式 | 为避免误删数据表，建议在删除前重命名该表，如添加“_del”后缀。这种做法能显著降低误操作风险。表名为 %s | 表 | warn | 否 |  |
| 数据库.001 | 建议使用指定数据库引擎 | 建议使用指定数据库引擎 | 数据库 | notice | 否 |  |
| 数据库.002 | 建议数据库名称使用固定后缀结尾 | 建议数据库名称使用固定后缀结尾 | 数据库 | notice | 否 |  |
| 数据库.003 | 数据库对象命名不建议大小写字母混合 | 数据库对象命名不建议大小写字母混合 | 数据库 | notice | 否 |  |
| 数据库.004 | 数据库对象命名只能使用英文、下划线或数字 | 数据库对象命名只能使用英文、下划线或数字，首字母必须是英文 | 数据库 | warn | 否 |  |
| 数据库.005 | 禁止创建事件 | 事件可自动执行操作，但滥用可能导致性能下降、维护困难、安全风险增加和调试困难，需谨慎评估和管理 | 数据库 | warn | 否 |  |
| 数据库.006 | 禁止创建函数 | 滥用函数可能导致性能下降，特别是对于复杂函数和大数据量，因为函数调用可能引起额外的开销和执行时间 | 数据库 | warn | 否 |  |
| 数据库.007 | 禁止创建存储过程 | 禁止存储过程创建，可以减少复杂性和风险，提高数据库安全性和可维护性 | 数据库 | warn | 否 |  |
| 数据库.008 | 禁止创建视图 | 不使用视图可以简化数据库结构、提高性能和可维护性，减少复杂性和混淆，降低错误风险，促使开发者编写更直接、易于理解的查询，增强数据库可移植性，同时避免不同数据库管理系统之间对视图支持的差异 | 数据库 | warn | 否 |  |
| 数据库.009 | 通过配置该规则可以规范指定业务的主键命名规则 | 通过配置该规则可以规范指定业务的主键命名规则 | 数据库 | notice | 否 |  |
| 命名.001 | 使用显式 AS 作别名 | 提高可读性 | 命名 |  | 否 |  |
| 命名.002 | 列命名规范 | 强制命名模式 | 命名 |  | 否 |  |
| 命名.003 | 别名应与原名不同 | 相同别名增加混淆 | 命名 |  | 否 |  |
| 命名.004 | 对象名长度限制 | 最大 64 字节 | 命名 |  | 否 |  |
| 命名.005 | 对象名限字母数字+下划线 | 只允许 [a-zA-Z0-9_] | 命名 |  | 否 |  |
| 命名.006 | 标识符大小写强制 | 全小写或全大写 | 命名 |  | 否 |  |
| 命名.007 | 禁止使用保留字作标识符 | 列/表名不应是 MySQL 保留字 | 命名 |  | 否 |  |
| 命名.008 | 禁止表名使用关键字 | 表名使用了关键字，表名为 %s | 命名 | error | 否 |  |
| 命名.009 | 表命名规范 | 强制 snake_case 或正则模式 | 命名 |  | 否 |  |
| 事务.001 | SELECT FOR UPDATE 警告 | 锁行可能死锁 | 事务 |  | 是 |  |
| 事务.002 | 事物隔离级别建议设置成RC | 事物隔离级别建议设置成RC | 事务 | notice | 否 |  |
| 事务.003 | 大批量操作拆分 | 避免复制延迟和锁升级 | 事务 |  | 否 |  |
| 事务.004 | 禁止 COMMIT 语句 | 提交应由平台控制 | 事务 |  | 否 |  |
| 安全.001 | LOAD DATA / SELECT INTO OUTFILE | 文件访问安全风险 | 安全 |  | 否 |  |
| 安全.002 | SQL 注入防护 | 使用参数化查询 | 安全 |  | 否 |  |
| 安全.003 | 明文密码存储 | 使用 bcrypt 等哈希算法 | 安全 |  | 否 |  |
| 安全.004 | 破坏性操作前备份 | DROP, TRUNCATE 等前须备份 | 安全 |  | 否 |  |
| Schema.001 | EAV 模式 | 实体-属性-值牺牲完整性和性能 | Schema |  | 否 |  |
| Schema.002 | TEXT/BLOB 列过多 | 浪费内存和缓存 | Schema |  | 否 |  |
| Schema.003 | 列应为 NOT NULL | 除非 NULL 有业务含义 | Schema |  | 否 |  |
| Schema.004 | 单列存储多值 | 违反范式，应拆为关联表 | Schema |  | 否 |  |
| Schema.005 | 所有列可空 | 潜在设计问题 | Schema |  | 否 |  |
| Schema.006 | 表列过多 | 超阈值提示反范式化 | Schema |  | 否 |  |
| 时间.001 | DATETIME 列须有默认值 | 一致性保障 | 时间 |  | 否 |  |
| 时间.002 | TIMESTAMP 列须有默认值 | 防止隐式默认 | 时间 |  | 否 |  |
| 时间.003 | 限制表中 TIMESTAMP 列数 | 多个 CURRENT_TIMESTAMP 混淆 | 时间 |  | 否 |  |
| 语句.001 | LIMIT的偏移OFFSET的最大值 | limit配合offset可用于数据分页，offset过大时会导致查询性能下降，当前为 %s，阈值为 %s | 语句 | warn | 是 |  |
| 语句.002 | SQL 语句过长 | 单条SQL长度超出限制，SQL长度为 %s，阈值为 %s | 语句 | notice | 是 |  |
| 语句.003 | SQL解析异常 | SQL解析异常，请确认SQL语法是否正确 | 语句 | error | 是 |  |
| 语句.004 | SQL语法错误 | SQL语法错误，请检查语法，确认库、表信息是否正确 | 语句 | error | 是 |  |
| 语句.005 | 不建议使用 SYSDATE() 函数 | 不建议使用 SYSDATE() 函数 | 语句 | notice | 是 |  |
| 语句.006 | 不建议使用临时表 | 不建议使用临时表 | 语句 | warn | 是 |  |
| 语句.007 | 使用分页查询时 | 使用分页查询时，避免使用偏移量 | 语句 | warn | 是 |  |
| 语句.008 | 存在隐式类型转换 | 隐式类型转换会导致索引失效，导致查询性能下降，转换字段为 %s | 语句 | error | 是 |  |
| 语句.009 | 禁止使用悲观锁判定，即读锁select for update | 手动加锁可能导致锁等待、死锁等性能问题。SQL为 %s | 语句 | warn | 是 |  |
| 语句.010 | 禁止使用特定函数 | 限制SQL中可使用的函数有助于提高查询的安全性和性能。限制函数可防止恶意用户执行危险操作，如文件操作函数可能导致安全漏洞。此外，限制函数还可以简化查询优化过程，使查询执行更加高效。通过限制函数，可以控制SQL语句的复杂度，减少可能的性能问题。不允许使用的函数为 %s | 语句 | warn | 是 |  |
| 语句.011 | 限制LIMIT子句的最大行数 | 如果查询的扫描行数很大，可能会导致优化器选择错误的索引甚至不走索引， LIMIT限制行数可以确保数据库处理可管理的大小块数据，提高查询执行速度，具体规则阈值可以根据业务需求调整。 | 语句 | error | 是 |  |
| 语句.012 | COUNT(col) vs COUNT(*) | COUNT(col) 跳过 NULL，语义不同 | 语句 |  | 否 |  |
| 语句.013 | HAVING 子句误用 | WHERE 做行过滤，HAVING 仅用于聚合过滤 | 语句 |  | 否 |  |
| 语句.014 | SQL_CALC_FOUND_ROWS 效率低 | 使用 COUNT(*) 替代 | 语句 |  | 否 |  |
| 语句.015 | SQL执行计划中type字段建议满足规定的级别 | SQL执行计划中type字段建议满足规定的级别 | 语句 | warn | 否 |  |
| 语句.016 | SUM(col) 可能返回 NULL | 使用 IFNULL(SUM(col), 0) | 语句 |  | 否 |  |
| 语句.017 | SYSDATE() 替换为 NOW() | 复制不安全 | 语句 |  | 否 |  |
| 语句.018 | 不建议使用常见 SQL 注入函数 | 不建议使用常见 SQL 注入函数 | 语句 | warn | 否 |  |
| 语句.019 | 不建议使用聚合函数 | 不建议使用聚合函数 | 语句 | warn | 否 |  |
| 语句.020 | 不必要的 DISTINCT | 主键在结果集中时冗余 | 语句 |  | 否 |  |
| 语句.021 | 不能使用重复别名 | 重复的别名导致sql歧义，很大可能是业务编写的bug，别名为 %s | 语句 | error | 否 |  |
| 语句.022 | 使用 <> 而非 != | SQL 标准合规 | 语句 |  | 否 |  |
| 语句.023 | 使用 UNION ALL 而非 UNION | UNION 有额外去重排序开销 | 语句 |  | 否 |  |
| 语句.024 | 全表扫描时 | 全表扫描时，扫描行数不建议超过指定行数 | 语句 | warn | 否 |  |
| 语句.025 | 别名不建议与表或列的名字相同 | 别名和表或列的名字相同，会产生歧义，难以理解。重复别名为 %s，sql为 %s | 语句 | warn | 否 |  |
| 语句.026 | 始终引用日期/时间字面量 | 防止隐式转换 | 语句 |  | 否 |  |
| 语句.027 | 字符串与 NULL 拼接返回 NULL | 使用 COALESCE() | 语句 |  | 否 |  |
| 语句.028 | 绑定的变量个数不建议超过阈值 | 绑定的变量个数不建议超过阈值 | 语句 | warn | 否 |  |
| 语句.029 | 语句的逗号后面，应增加一个空格 | 逗号后面应增加一个空格，SQL为 %s | 语句 | notice | 否 |  |
| 语句.030 | 避免使用 COUNT(COL) | 避免使用 COUNT(COL) | 语句 | warn | 否 |  |
| 语句.031 | 避免使用 SUM(COL) | 避免使用 SUM(COL) | 语句 | notice | 否 |  |

## Phase 3A Access-Evidence Qualification

Rule names and severities are unchanged. MySQL cost-backed index advice uses
corrected OR/overflow pushdown, intersected range endpoints, complete bound
column dependencies for covering checks, and branch-local access cache keys.
A bounded buffered-scan alternative is retained for INNER JOIN evaluation.
These repairs do not expand candidate families or certify the whole-query
model. The derived-producer accounting guard remains active; see the
[semantic access analysis documentation](../changes/cost-driven-index-recommendation/IMPLEMENTATION.md#2-semantic-access-path-analysis).

## Candidate Enumeration and Combination

MySQL index rules retain bounded JOIN-first, filter-first, narrow, and payload
alternatives. Shape generation uses bound column roles and schema/statistical
ordering, not current literal selectivity. It emits at most sixteen additional
pattern shapes per conjunct, using at most three range leaders and the configured
column limit. Existing ESR/ERS families contribute at most six additional shapes;
exact duplicates merge. Wildcard projections do not trigger covering expansion.

For simple `ORDER BY ... LIMIT` with a positive `IN` list, the rule also
considers placing the ordering columns after the equality prefix and before
the `IN` columns. Whole-query evaluation compares filtering, sorting, and
early termination for both column orders.

The active generation pipeline no longer uses local prefix pruning, common-prefix
replacement, or greedy set cover to choose the physical design. Generated shapes
defer cost admission to whole-query evaluation. A trailing range/payload key after
an unconstrained key does not narrow the fast access estimate. Complete covering
and real access legality remain the cost layer's responsibility.

A shared issue ID is not a physical conflict. Search preserves the independent
pass and hard attempt budget, adds deterministic pair seeds to the greedy strategy,
and retains every source when equivalent actions merge. No whole-query accounting
formula, recommendation threshold, or native-plan claim changes in this packet.
See [the candidate generation and combination search documentation](../changes/cost-driven-index-recommendation/IMPLEMENTATION.md#1-candidate-generation-and-bounded-search).

## Whole-Query Work Objective

Recommendation evaluation uses model revision `whole-query-work-v2` for both
baseline and candidates. The motivating standalone derived UNION COUNT query
now includes producer, deduplication, result-read and scalar aggregate work.
The native-display calibration objective is separate and unchanged. Known
excluded-producer markers continue to reject recommendations; broader derived
JOIN, HAVING and complex aggregate scopes remain explicitly unavailable.

No recommendation thresholds, candidate budgets, or engine execution policy
changed. New work-accounting formulas are not live-calibrated. See the
[whole-query work cost model](../changes/cost-driven-index-recommendation/IMPLEMENTATION.md#3-whole-query-work-cost-model) and
[live qualification results](../changes/cost-driven-index-recommendation/VALIDATION.md).
The authorized MySQL 8.0.36 run completed but failed qualification, including
access-choice and branch-attribution mismatches.


The v2 follow-up removes pre-cost selectivity cutoffs only from recommendation
access enumeration, preserves broad covering alternatives, and isolates work-mode
access caches. It does not alter rule admission thresholds or execute suggested
DDL. Nine controlled comparisons pass; one native branch mismatch remains.
See [qualification and repair evidence](../changes/cost-driven-index-recommendation/VALIDATION.md#3-13-case-live-mysql-8036-qualification-matrix).

Parameterized JOIN lookups do not combine constant prefixes or range suffixes
from separate OR branches into a single ref path. The
[qualification documentation](../changes/cost-driven-index-recommendation/VALIDATION.md#4-public-agent-pipeline-validation)
records this legality regression, complementary designs and public Agent
validation. The original native JOIN disagreement remains a failing gate.

## Index Diagnosis And Candidate Ownership

Missing-index diagnostics are established before candidate generation, once per
relation occurrence and its uncovered predicate groups. Their columns come from
those predicates, not from a proposed index's ordered keys or covering columns.
Multiple candidate designs reference the same diagnostic. OR-branch indexes
remain independently combinable by whole-query search.

The already-covered optimization path records optional index opportunities
separately from diagnoses. It does not report POOR_SELECTIVITY or missing-index
problems merely because a new design was explored. Real diagnostics from other
rules remain, including those without a final recommendation. Reports project
these discoveries without post-hoc issue merging. The analysis/v2 wire shape,
rule names, cost thresholds, and executable-action checks are unchanged.

## Evaluation-derived index design improvements

The table_index rule now returns independent RuleResult.Opportunities for
covered access paths. These do not create discovery diagnoses. After final
benefit attribution, a qualified selected design produces one
INDEX_DESIGN_IMPROVEMENT Issue (default INFO, explicit type/rule severity
overrides supported).

The finding requires a recorded recommendation-policy pass, finite positive
whole-query model benefit, an exact complete action mapping, and index usage
bound to the originating relation occurrence. An index name alone is not proof
of physical design identity. Incomplete or unselected evidence remains under
candidate assessment, with limitations rather than invented diagnoses. A
combined index/hint or multi-index design has one whole-action-set claim, never
an independent benefit for each index. Model rationale retains estimate strength.

If the evaluated candidate prices LooseScan lookups using a suffix filter's
matching-row estimate as a bound on distinct keys, the comparison remains in
the assessment with `LOOSE_SCAN_CONDITIONAL_KEY_EVIDENCE_MISSING`. The selected
design is advisory only, with no quantified recommendation, executable index
statement, or evaluation-derived improvement finding. Qualification uses the
plan for the exact action set being published.

A FirstMatch driver can defer ancestor bindings, while a nonunique `ref` lookup has only
an average or fallback fanout. The distribution of keys passed by this
driver can differ from the distribution used in that estimate. The evaluation
records `FIRST_MATCH_CONDITIONAL_PROBE_EVIDENCE_MISSING` in this case. The
exact selected design follows the same advisory-only policy.

This rule does not assert that existing indexes are invalid, prove native plan
adoption, predict measured runtime, authorize DDL, or justify removing an index.

### Unprobed MySQL Agents

A newly constructed lazy Agent has not established server identifier/version
semantics. Static physical targets remain unresolved. Checks
`join_static.cross_schema`, `where_audit.or_diff_table`,
`groupby_orderby.groupby_diff_table`, and
`groupby_orderby.orderby_mixed_asc_desc` are deferred until online continuation.
Continuation binds identifier semantics observed from the server. Completed
syntax checks are not repeated. Rule names, severity policy,
recommendation thresholds, and cost-model semantics are unchanged.
