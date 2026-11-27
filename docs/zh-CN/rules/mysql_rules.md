# MySQL 规则参考字典 (MySQL Rules Manual)

[English](../../rules/mysql_rules.md) | **简体中文**

本文档是 `sql-gunyu` 面向 MySQL 优化器实现的完整规则参考手册。

引擎内共实现 **10 大顶层规则族、66 项可独立配置的子规则（Sub-rules）**，以及基于全查询成本模型的**候选索引推荐（Candidate Index Recommendation）**机制。

---

## 目录

- [一、SQL 写法规范族 (sql_style)](#一sql-写法规范族-sql_style)
- [二、DML 生产安全族 (dml)](#二dml-生产安全族-dml)
- [三、分组与排序规范族 (groupby_orderby)](#三分组与排序规范族-groupby_orderby)
- [四、JOIN 静态分析族 (join_static)](#四join-静态分析族-join_static)
- [五、WHERE 条件审计族 (where_audit)](#五where-条件审计族-where_audit)
- [六、CTE 公用表表达式族 (cte)](#六cte-公用表表达式族-cte)
- [七、表访问与计划分析族 (table_index)](#七表访问与计划分析族-table_index)
- [八、JOIN 动态执行分析族 (join)](#八join-动态执行分析族-join)
- [九、排序与临时表动态族 (sort_group)](#九排序与临时表动态族-sort_group)
- [十、子查询执行分析族 (subquery)](#十子查询执行分析族-subquery)
- [十一、候选索引推荐与机遇诊断 (Candidate Index & Opportunity)](#十一候选索引推荐与机遇诊断-candidate-index--opportunity)

---

## 一、SQL 写法规范族 (`sql_style`)

本组规则基于纯 AST 静态语法树分析，主要规范日常查询书写，避免易引发隐患的 SQL 模式。

### 1. `sql_style.select_star`
- **IssueType**: `SELECT_STAR`
- **依赖层**: AST 离线 (`RequiresAST`)
- **默认级别**: `NOTICE`
- **触发条件**: 在 `SELECT` 查询的投影列表中使用了 `*` 或 `table.*` 通配符。
- **坏味道示例 (Bad)**:
  ```sql
  SELECT * FROM users WHERE id = 1001;
  ```
- **推荐改写 (Good)**:
  ```sql
  SELECT id, username, email, status FROM users WHERE id = 1001;
  ```
- **排查与建议**:
  1. 明确列出所需业务列，减少网络传输与客户端内存反序列化开销。
  2. 避免后续表结构变更（如增加大字段 `TEXT` / `BLOB`）导致查询吞吐骤降。
  3. 防止阻碍优化器走覆盖索引（Covering Index）从而引发不必要的回表。

### 2. `sql_style.limit_no_order_by`
- **IssueType**: `LIMIT_NO_ORDER_BY`
- **依赖层**: AST 离线 (`RequiresAST`)
- **默认级别**: `WARNING`
- **触发条件**: 查询使用了 `LIMIT` 子句，但没有明确声明 `ORDER BY`。
- **坏味道示例 (Bad)**:
  ```sql
  SELECT id, title FROM articles WHERE status = 'PUBLISHED' LIMIT 10;
  ```
- **推荐改写 (Good)**:
  ```sql
  SELECT id, title FROM articles WHERE status = 'PUBLISHED' ORDER BY publish_time DESC LIMIT 10;
  ```
- **排查与建议**: 关系型数据库底层不保证未排序查询的物理返回顺序。并发更新或数据重构可能导致不同查询取到的行集不一致，业务分页必须具备确定性排序列。

### 3. `sql_style.sql_length`
- **IssueType**: `SQL_TOO_LONG`
- **依赖层**: AST 离线 (`RequiresAST`)
- **默认级别**: `NOTICE`
- **触发条件**: 单条 SQL 文本的总字节数超过设定阈值（默认 `MaxSQLLength = 2048`）。
- **排查与建议**: 超长 SQL 通常包含巨大的批量插入、巨型 IN 列表或过多拼接子查询。这会增加数据库解析器和网络包缓冲的负担，建议拆分为多个批次。

### 4. `sql_style.where_in_too_many`
- **IssueType**: `WHERE_IN_TOO_MANY`
- **依赖层**: AST 离线 (`RequiresAST`)
- **默认级别**: `WARNING`
- **触发条件**: `WHERE ... IN (...)` 中的常量列表元素个数超过配置阈值（默认 `MaxWhereInItems = 20`）。
- **坏味道示例 (Bad)**:
  ```sql
  SELECT * FROM orders WHERE id IN (1, 2, 3, ... 数百个 ID);
  ```
- **推荐改写 (Good)**:
  - 业务层将超长 IN 列表拆分成固定大小（如 50~100）的批次并行或串行查询。
  - 改用临时表关联 `JOIN temp_ids t ON orders.id = t.id`。
- **排查与建议**: 过长的 IN 列表可能导致优化器评估范围扫描代价过高，或者直接触发 `eq_range_index_dive_limit` 导致回退到粗略估算。

### 5. `sql_style.where_in_no_where`
- **IssueType**: `WHERE_IN_NO_WHERE`
- **依赖层**: AST 离线 (`RequiresAST`)
- **默认级别**: `WARNING`
- **触发条件**: `IN (SELECT ...)` 中的子查询完全没有 `WHERE` 过滤条件。
- **坏味道示例 (Bad)**:
  ```sql
  SELECT id FROM users WHERE department_id IN (SELECT id FROM departments);
  ```
- **排查与建议**: 子查询全量扫描表，且如果子查询表较大，可能导致巨额的物化或哈希去重开销。应在子查询内部增加业务条件或改写为 JOIN。

### 6. `sql_style.limit_exceed`
- **IssueType**: `LIMIT_EXCEED`
- **依赖层**: AST 离线 (`RequiresAST`)
- **默认级别**: `WARNING`
- **触发条件**: `LIMIT count` 的单次提取数量超过配置上限（默认 `MaxLimitCount = 10000`）。
- **排查与建议**: 单次获取超大量行会占用大量数据库连接内存并可能触发网络发包阻塞，建议改用小批次分批拉取或流式游标处理。

### 7. `sql_style.limit_no_use_offset`
- **IssueType**: `LIMIT_NO_USE_OFFSET`
- **依赖层**: AST 离线 (`RequiresAST`)
- **默认级别**: `NOTICE`
- **触发条件**: 查询中使用了普通正数偏移量 `OFFSET`。
- **坏味道示例 (Bad)**:
  ```sql
  SELECT id, name FROM users ORDER BY id LIMIT 20 OFFSET 50000;
  ```
- **推荐改写 (Good)**:
  ```sql
  -- 基于上一次查询游标的键集分页 (Seek Pagination)
  SELECT id, name FROM users WHERE id > 50000 ORDER BY id LIMIT 20;
  ```
- **排查与建议**: `OFFSET` 的本质是读取 `offset + limit` 行然后丢弃前面的 `offset` 行。当偏移量较大时，会导致严重的磁盘与 CPU 空耗。

### 8. `sql_style.limit_offset_exceed`
- **IssueType**: `LIMIT_OFFSET_EXCEED`
- **依赖层**: AST 离线 (`RequiresAST`)
- **默认级别**: `WARNING`（超过 `LargeOffsetWarnThreshold = 50000`）/ `ERROR`（超过 `LargeOffsetErrorThreshold = 500000`）
- **触发条件**: 偏移量 `OFFSET` 数值超过告警阈值。
- **排查与建议**: 深度分页严重劣化，属于生产隐患。推荐采用“延迟关联”（通过子查询先拉取主键再关联自身）或“游标分页”。

### 9. `sql_style.forbid_func`
- **IssueType**: `FORBIDDEN_FUNC`
- **依赖层**: AST 离线 (`RequiresAST`)
- **默认级别**: `WARNING`
- **触发条件**: 调用了 `RulePolicy.ForbiddenFunctions` 中声明的黑名单函数（如 `sleep`, `benchmark` 等）。
- **排查与建议**: 禁止在业务 SQL 中执行可能导致线程阻塞、耗尽资源或绕过鉴权的敏感函数。

### 10. `sql_style.value_string_space`
- **IssueType**: `VALUE_STRING_SPACE`
- **依赖层**: AST 离线 (`RequiresAST`)
- **默认级别**: `NOTICE`
- **触发条件**: 比较谓词中的字符串字面量开头或结尾包含不可见空格（如 `' admin '`）。
- **排查与建议**: 检查是否为前端传参手误。虽然某些 Collation 会忽略尾随空格，但不同字符集与驱动行为不一，建议应用层提前 trim。

---

## 二、DML 生产安全族 (`dml`)

本组规则覆盖 `UPDATE`、`DELETE`、`INSERT` 等数据变更语句，用于拦截高危误操作与锁冲突。

### 1. `dml.insert_require_columns`
- **IssueType**: `INSERT_REQUIRE_COLUMNS`
- **依赖层**: AST 离线 (`RequiresAST`)
- **默认级别**: `WARNING`
- **触发条件**: `INSERT` 语句没有显式声明目标字段列表。
- **坏味道示例 (Bad)**:
  ```sql
  INSERT INTO users VALUES (1, 'Alice', 'active');
  ```
- **推荐改写 (Good)**:
  ```sql
  INSERT INTO users (id, username, status) VALUES (1, 'Alice', 'active');
  ```
- **排查与建议**: 如果后续对表新增字段或变更列顺序，未声明列名的写入语句将直接报错或写入错位数据。

### 2. `dml.insert_autoincrement`
- **IssueType**: `INSERT_AUTOINCREMENT`
- **依赖层**: AST + 元数据 (`RequiresAST | RequiresMetadata`)
- **默认级别**: `WARNING`
- **触发条件**: `INSERT` 语句显式指定了自增主键（AUTO_INCREMENT）的具体数值。
- **排查与建议**: 显式插入自增主键可能导致自增计数器被撑大或引起主键冲突，建议省略自增列由数据库自动生成。

### 3. `dml.lock_update`
- **IssueType**: `LOCK_UPDATE`
- **依赖层**: AST 离线 (`RequiresAST`)
- **默认级别**: `WARNING`
- **触发条件**: 查询显式使用了 `FOR UPDATE` 或 `LOCK IN SHARE MODE` 行锁。
- **排查与建议**: 提示排他锁风险。如果持有事务过长、或未命中唯一索引退化为间隙锁（Gap Lock / Next-Key Lock），极易引发线上死锁与批量阻塞。

### 4. `dml.update_delete_no_where`
- **IssueType**: `UPDATE_DELETE_NO_WHERE`
- **依赖层**: AST 离线 (`RequiresAST`)
- **默认级别**: **`CRITICAL`**
- **触发条件**: `UPDATE` 或 `DELETE` 语句完全没有提供 `WHERE` 子句。
- **坏味道示例 (Bad)**:
  ```sql
  DELETE FROM order_items;
  UPDATE accounts SET balance = 0;
  ```
- **排查与建议**: **生产致命风险！** 会导致全表所有数据被清空或全量篡改。数据库审查流程必须对此类语句实行一票否决硬拦截。

---

## 三、分组与排序规范族 (`groupby_orderby`)

本组规则检查 `GROUP BY` 与 `ORDER BY` 的写法规范与潜在的排序/临时表开销。

### 1. `groupby_orderby.groupby_too_many_item`
- **IssueType**: `GROUPBY_TOO_MANY_ITEMS`
- **默认级别**: `NOTICE`（≥3 列）/ `WARNING`（≥5 列）
- **触发条件**: `GROUP BY` 包含的聚合字段过多。
- **排查与建议**: 多列分组通常需要占用较大的内部临时表进行去重与哈希计算，建议审视业务是否真的需要过宽的多维聚合。

### 2. `groupby_orderby.groupby_op_on_item`
- **IssueType**: `GROUPBY_OP_ON_ITEM`
- **默认级别**: `WARNING`
- **触发条件**: `GROUP BY` 的字段上使用了函数或算术运算（如 `GROUP BY DATE(create_time)`）。
- **排查与建议**: 破坏索引的天然有序性，迫使数据库建立临时表逐行计算后再分组。建议建立计算列/生成列（Generated Column）并建立索引。

### 3. `groupby_orderby.groupby_diff_table`
- **IssueType**: `GROUPBY_DIFF_TABLE`
- **默认级别**: `WARNING`
- **触发条件**: `GROUP BY` 的字段来自关联查询中的多张不同物理表。
- **排查与建议**: 跨表分组必然导致内存临时表或磁盘临时表。建议将聚合逻辑推入单表子查询中预先聚合。

### 4. `groupby_orderby.groupby_const_or_ordinal`
- **IssueType**: `GROUPBY_CONST_OR_ORDINAL`
- **默认级别**: `NOTICE`
- **触发条件**: `GROUP BY` 中使用了数字位置序号（如 `GROUP BY 1, 2`）或字面常量。
- **排查与建议**: 数字序号在投影列发生变化时极易导致分组语义静默偏移，代码可读性差，建议显式写出字段名。

### 5. `groupby_orderby.groupby_no_order_by`
- **IssueType**: `GROUPBY_NO_ORDER_BY`
- **默认级别**: `NOTICE`
- **触发条件**: 语句包含 `GROUP BY` 但未明确声明 `ORDER BY`。
- **排查与建议**: MySQL 8.0 起移除了隐式排序（不再保证按 GROUP BY 字段默认递增输出）。若业务依赖返回顺序，必须显式加上 `ORDER BY`。

### 6. `groupby_orderby.groupby_nondeterministic`
- **IssueType**: `GROUPBY_NONDETERMINISTIC`
- **默认级别**: `WARNING`
- **触发条件**: 分组表达式中包含非确定性函数（如 `RAND()`, `UUID()`）。
- **排查与建议**: 非确定性函数作为分组键会导致不可预期的分组切片，且全量落临时表，多属逻辑缺陷。

### 7. `groupby_orderby.orderby_too_many_item`
- **IssueType**: `ORDERBY_TOO_MANY_ITEMS`
- **默认级别**: `NOTICE`（≥3 列）/ `WARNING`（≥5 列）
- **触发条件**: `ORDER BY` 包含的排序列过多。
- **排查与建议**: 排序列过多难以全部被联合索引覆盖，极大概率耗尽 `sort_buffer_size` 回退到磁盘文件排序。

### 8. `groupby_orderby.orderby_op_on_item`
- **IssueType**: `ORDERBY_OP_ON_ITEM`
- **默认级别**: `WARNING`
- **触发条件**: 排序列上进行了函数或表达式计算（如 `ORDER BY ABS(score)`）。
- **排查与建议**: 无法直接利用 B-tree 索引索引排序，必须逐行计算并全量 Filesort。

### 9. `groupby_orderby.orderby_const_item`
- **IssueType**: `ORDERBY_CONST_ITEM`
- **默认级别**: `NOTICE`
- **触发条件**: `ORDER BY` 列表中混入了无意义的字面常量（如 `ORDER BY 'name', id`）。
- **排查与建议**: 字面常量不产生排序效果，多为手误或冗余代码，建议清理。

### 10. `groupby_orderby.orderby_not_column`
- **IssueType**: `ORDERBY_NOT_COLUMN`
- **默认级别**: `WARNING`
- **触发条件**: 排序列引用了无效节点或不规范符号。

### 11. `groupby_orderby.orderby_mixed_asc_desc`
- **IssueType**: `ORDERBY_MIXED_ASC_DESC`
- **默认级别**: `NOTICE`
- **触发条件**: 多列 `ORDER BY` 中同时混用了升序与降序（如 `ORDER BY a ASC, b DESC`）。
- **排查与建议**: 在 MySQL 5.7 及以下版本，索引只能单向扫描，混用 ASC/DESC 必然引发 Filesort；在 MySQL 8.0+ 中需确认是否已建立匹配方向的降序索引（Descending Index）。

### 12. `groupby_orderby.orderby_column_length`
- **IssueType**: `ORDERBY_COLUMN_LENGTH`
- **依赖层**: AST + Meta + EXPLAIN
- **默认级别**: `WARNING`
- **触发条件**: 排序列的字段总字节宽度超过上限（默认 `OrderByMaxColumnLength = 255` 字节）。
- **排查与建议**: 字段过宽会导致 MySQL 排序算法从单路排序（全字段排序）退化为双路排序（仅排序列和主键排好后再回表一次读全字段），磁盘 IO 翻倍。

---

## 四、JOIN 静态分析族 (`join_static`)

本组规则在离线状态下分析多表关联的语法树与表结构元数据。

### 1. `join_static.max_table`
- **IssueType**: `JOIN_MAX_TABLE`
- **默认级别**: `WARNING`
- **触发条件**: 单个查询块中直接关联的物理表数量超过上限（默认 `MaxJoinTables = 3`）。
- **排查与建议**: 关联表过多会导致优化器在规划连接顺序（Join Ordering）时开销暴增，且查询树过于庞大易产生劣质计划。建议冗余字段或将非核心数据在应用层聚合。

### 2. `join_static.no_condition`
- **IssueType**: `JOIN_NO_CONDITION`
- **默认级别**: **`ERROR`**
- **触发条件**: 多表关联但完全缺少 `ON` 连接条件，或者使用 `,` 逗号形成了无过滤的隐式关联。
- **坏味道示例 (Bad)**:
  ```sql
  SELECT * FROM users, orders;
  SELECT * FROM users JOIN orders ON 1 = 1;
  ```
- **排查与建议**: 形成笛卡尔积（Cartesian Product），产生 `M * N` 的膨胀数据流，极易打垮数据库和网络。

### 3. `join_static.cross_schema`
- **IssueType**: `JOIN_CROSS_SCHEMA`
- **默认级别**: `WARNING`
- **触发条件**: 关联语句中跨了不同的数据库（Schema）（如 `FROM db_a.tbl JOIN db_b.tbl`）。
- **排查与建议**: 违背服务库表隔离规范，且在微服务拆分、异地多活和主从复制延迟时存在一致性隐患。

### 4. `join_static.where_col_no_alias`
- **IssueType**: `JOIN_WHERE_COL_NO_ALIAS`
- **默认级别**: `NOTICE`
- **触发条件**: 多表查询中，`WHERE` 条件中的列没有指明属于哪张表（未加表别名前缀）。
- **坏味道示例 (Bad)**:
  ```sql
  SELECT * FROM users u JOIN profiles p ON u.id = p.user_id WHERE status = 1;
  ```
- **推荐改写 (Good)**:
  ```sql
  SELECT * FROM users u JOIN profiles p ON u.id = p.user_id WHERE u.status = 1;
  ```
- **排查与建议**: 消除字段二义性。当两张表未来发生结构演进增加同名列时，此类 SQL 会立即抛出 `Column 'status' in where clause is ambiguous` 报错。

### 5. `join_static.field_no_alias`
- **IssueType**: `JOIN_FIELD_NO_ALIAS`
- **默认级别**: `NOTICE`
- **触发条件**: 多表查询的 `SELECT` 投影字段未带所属表前缀。

### 6. `join_static.field_wildcard`
- **IssueType**: `JOIN_FIELD_WILDCARD`
- **默认级别**: `WARNING`
- **触发条件**: 多表查询中使用了 `SELECT *`。
- **排查与建议**: 多表关联下使用裸星号会导致大量同名列互相覆盖、回表开销扩大数倍，严禁在生产关联查询中使用。

### 7. `join_static.on_op_col`
- **IssueType**: `JOIN_ON_OP_COL`
- **默认级别**: `WARNING`
- **触发条件**: `JOIN ... ON` 的连接字段上使用了函数转换或算术运算。
- **坏味道示例 (Bad)**:
  ```sql
  SELECT * FROM a JOIN b ON a.id = CAST(b.uid AS SIGNED);
  ```
- **排查与建议**: 导致被驱动表即使在关联键上有索引也无法通过索引查找，退化为全表嵌套循环扫描。

### 8. `join_static.on_not_index`
- **IssueType**: `JOIN_ON_NOT_INDEX_AST`
- **依赖层**: AST + Meta
- **默认级别**: `WARNING`
- **触发条件**: 关联键在被驱动表的元数据中完全不存在任何可用索引前缀。
- **排查与建议**: 缺少关联索引。必须在被驱动表的关联列上建立索引以支持 `ref` / `eq_ref` 快速查找。

### 9. `join_static.on_col_type`
- **IssueType**: `JOIN_ON_COL_TYPE_MISMATCH`
- **依赖层**: AST + Meta
- **默认级别**: `WARNING`
- **触发条件**: 关联两侧的字段数据类型不兼容（如一边是 `INT`，另一边是 `VARCHAR`）。
- **排查与建议**: 隐式类型转换会导致被驱动表的索引完全失效，必须统一两端的 DDL 字段类型。

### 10. `join_static.on_col_charset`
- **IssueType**: `JOIN_ON_COL_CHARSET_MISMATCH`
- **依赖层**: AST + Meta
- **默认级别**: `WARNING`
- **触发条件**: 关联两端的字符串列字符集或校对规则不一致（例如 `utf8mb4_general_ci` 关联 `utf8mb4_unicode_ci`）。
- **排查与建议**: **线上经典死坑！** 字符集/Collation 不一致会导致优化器在每一行关联时隐式执行字符集转码函数，索引彻底失效。必须统一两表的 Collation。

---

## 五、WHERE 条件审计族 (`where_audit`)

本组规则专项检查查询谓词的书写漏洞与最左匹配失效。

### 1. `where_audit.no_where`
- **IssueType**: `WHERE_NO_WHERE`
- **默认级别**: `WARNING`
- **触发条件**: 单表查询完全没有 `WHERE` 过滤子句。
- **排查与建议**: 大表缺少过滤条件将导致全表物理扫描，提示增加分区或主键过滤。

### 2. `where_audit.like_fuzzy_match`
- **IssueType**: `WHERE_LIKE_FUZZY_MATCH`
- **默认级别**: `WARNING`
- **触发条件**: `LIKE` 的模式字符串以通配符 `%` 或 `_` 开头（前导模糊/左模糊）。
- **坏味道示例 (Bad)**:
  ```sql
  SELECT id FROM users WHERE phone LIKE '%8888';
  ```
- **推荐改写 (Good)**:
  - 若为后缀匹配，可保存翻转字符串并建立索引 `WHERE phone_reversed LIKE '8888%'`。
  - 若为任意模糊搜索，使用全文索引或 Elasticsearch。
- **排查与建议**: B-tree 索引必须依据最左前缀定位，前导通配符将导致整棵 B-tree 无法寻路，退化为全索引或全表扫描。

### 3. `where_audit.like_no_wildcard`
- **IssueType**: `WHERE_LIKE_NO_WILDCARD`
- **默认级别**: `NOTICE`
- **触发条件**: `LIKE` 条件中根本没有任何通配符（既无 `%` 也无 `_`）。
- **坏味道示例 (Bad)**:
  ```sql
  SELECT id FROM users WHERE username LIKE 'alice';
  ```
- **推荐改写 (Good)**:
  ```sql
  SELECT id FROM users WHERE username = 'alice';
  ```
- **排查与建议**: 既然是精确匹配，直接使用 `=` 能够清晰传达意图，且部分数据库优化器对 `=` 的基数估算远优于 `LIKE`。

### 4. `where_audit.compare_null`
- **IssueType**: `WHERE_COMPARE_NULL`
- **默认级别**: **`CRITICAL`**
- **触发条件**: 与 `NULL` 使用了 `=`、`!=` 或 `<>` 比较。
- **坏味道示例 (Bad)**:
  ```sql
  SELECT * FROM orders WHERE finished_at = NULL;
  SELECT * FROM orders WHERE finished_at != NULL;
  ```
- **推荐改写 (Good)**:
  ```sql
  SELECT * FROM orders WHERE finished_at IS NULL;
  SELECT * FROM orders WHERE finished_at IS NOT NULL;
  ```
- **排查与建议**: **SQL 逻辑死穴！** 在 SQL 三值逻辑（Three-Valued Logic）中，`任何值 = NULL` 和 `任何值 != NULL` 的判定结果永远是 `UNKNOWN`，`WHERE` 只保留结果为 `TRUE` 的行，因此该语句**永远返回空集**！

### 5. `where_audit.or_diff_table`
- **IssueType**: `WHERE_OR_DIFF_TABLE`
- **默认级别**: **`ERROR`**
- **触发条件**: `OR` 条件的两端引用了不同的物理表。
- **坏味道示例 (Bad)**:
  ```sql
  SELECT * FROM a JOIN b ON a.id = b.a_id WHERE a.status = 1 OR b.status = 2;
  ```
- **推荐改写 (Good)**:
  ```sql
  SELECT * FROM a JOIN b ON a.id = b.a_id WHERE a.status = 1
  UNION
  SELECT * FROM a JOIN b ON a.id = b.a_id WHERE b.status = 2;
  ```
- **排查与建议**: 跨表的 `OR` 无法通过常规单表索引过滤，会导致关联膨胀后进行全量回扫。建议拆分为 `UNION` 改写。

### 6. `where_audit.op_on_column`
- **IssueType**: `WHERE_OP_ON_COLUMN`
- **依赖层**: AST 用于识别写法，元数据和原生 EXPLAIN 用于确认索引影响。
- **默认级别**: `NOTICE`。在线分析有证据表明该条件妨碍使用现有索引时，可升级为 `WARNING`。
- **触发条件**: `WHERE` 条件中对字段进行了算术运算或函数计算。
- **坏味道示例 (Bad)**:
  ```sql
  WHERE age + 1 > 18;
  WHERE DATE(created_at) = '2026-01-01';
  ```
- **推荐改写 (Good)**:
  ```sql
  WHERE age > 17;
  WHERE created_at >= '2026-01-01 00:00:00' AND created_at < '2026-01-02 00:00:00';
  ```
- **排查与建议**: 如果可以等价改写为直接对列比较，可对照改写前后的原生 EXPLAIN 确认是否能使用索引。

### 7. `where_audit.index_invalid_not`
- **IssueType**: `WHERE_INDEX_INVALID_NOT`
- **默认级别**: `WARNING`
- **触发条件**: 使用了否定查询：`NOT IN`、`NOT LIKE`、`!=`、`<>`。
- **排查与建议**: 否定查询通常覆盖了表中绝大多数数据（选择率差），优化器大概率选择全表扫描。尽量通过正向枚举（如 `status IN (1, 2)`）改写。

### 8. `where_audit.index_invalid_op`
- **IssueType**: `WHERE_INDEX_INVALID_OP`
- **依赖层**: AST + Meta
- **默认级别**: `WARNING`
- **触发条件**: 字段虽然有索引，但被用在了不支持的运算符上（如正则 `REGEXP`）。

### 9. `where_audit.check_has_index`
- **IssueType**: `WHERE_CHECK_HAS_INDEX`
- **依赖层**: AST + Meta
- **默认级别**: `WARNING`
- **触发条件**: 过滤条件中的列在元数据中没有任何索引覆盖。
- **排查与建议**: 提示缺少必要索引，给出单列或多列联合索引建议。

### 10. `where_audit.check_index_val_type`
- **IssueType**: `WHERE_CHECK_INDEX_VAL_TYPE`
- **依赖层**: AST + Meta
- **默认级别**: `WARNING`
- **触发条件**: 字符串列传入了未加引号的数值字面量（如 `phone = 13800000000`）。
- **坏味道示例 (Bad)**:
  ```sql
  -- 表结构: mobile_no varchar(20)
  SELECT * FROM users WHERE mobile_no = 13800138000;
  ```
- **推荐改写 (Good)**:
  ```sql
  SELECT * FROM users WHERE mobile_no = '13800138000';
  ```
- **排查与建议**: **高频故障之王！** MySQL 在字符串与数字比较时，会将字符串整列转换为浮点/双精度数值再比较，等价于对索引列执行 `CAST(mobile_no AS DOUBLE)`，导致 `mobile_no` 上的索引完全失效。

### 11. `where_audit.combine_index_leftmost`
- **IssueType**: `WHERE_COMBINE_INDEX_LEFTMOST`
- **依赖层**: AST + Meta
- **默认级别**: `WARNING`
- **触发条件**: 表上有联合索引，但查询条件跳过了最左侧字段。
- **坏味道示例 (Bad)**:
  ```sql
  -- 联合索引: idx_a_b_c (a, b, c)
  SELECT * FROM tbl WHERE b = 1 AND c = 2;
  ```
- **排查与建议**: 联合索引基于最左前缀有序，缺少首列 `a` 将无法利用 B-tree 进行范围剪枝，只能退化为索引全扫描或全表扫描。

---

## 六、CTE 公用表表达式族 (`cte`)

本组规则规范 MySQL 8.0+ 的公用表表达式（CTE）使用。

### 1. `cte.single_ref_materialize`
- **IssueType**: `CTE_SINGLE_REF_MATERIALIZE`
- **默认级别**: `NOTICE`
- **触发条件**: CTE 在主查询中仅被引用了一次，但可能被物化为临时表。
- **排查与建议**: 如果 CTE 逻辑不复杂且仅引用一次，将其改写为派生表（Derived Table）或子查询，能让优化器更好地进行谓词下推与条件合并。

### 2. `cte.recursive_no_limit`
- **IssueType**: `CTE_RECURSIVE_NO_LIMIT`
- **默认级别**: `WARNING`
- **触发条件**: 递归 CTE 中没有终止边界条件或缺乏外层限制。
- **排查与建议**: 防止递归陷入无限循环打满 CPU 与内存。必须确保递归基明确或声明 `LIMIT` 限制。

---

## 七、表访问与计划分析族 (`table_index`)

本组规则消费 MySQL 原生 `EXPLAIN` 计划与统计信息，诊断物理扫描缺陷。

### 1. `table_index.full_scan`
- **IssueType**: `FULL_TABLE_SCAN`
- **依赖层**: 原生 EXPLAIN 和表元数据。
- **默认级别**: 小表提示为 `INFO`，缺失索引分析报告全表扫描时为 `ERROR`。
- **触发条件**: 原生 EXPLAIN 显示 `type = ALL` 且分析发现缺失索引时，可报告此问题。小表分支也可在 EXPLAIN 没有列出可用候选索引时发出提示。表估计行数已知、大于零且低于 `DiagnosticPolicy.Thresholds.LargeTableRows` 时使用小表分支，默认阈值为 10,000 行。
- **排查与建议**: 检查谓词及其索引覆盖情况，并核对索引建议所依据的证据。

### 2. `table_index.poor_selectivity`
- **IssueType**: `POOR_SELECTIVITY`
- **依赖层**: EXPLAIN + Meta (`RequiresExplain`)
- **默认级别**: `WARNING`
- **触发条件**: 走了索引扫描，但 `filtered` 百分比极低且扫描行数较大（例如扫描 100 万行只保留 100 行）。
- **排查与建议**: 索引区分度极差，或者过滤条件没有全部包含在索引前缀中导致大量回表。建议增加高区分度列到索引中。

### 3. `table_index.force_index`
- **IssueType**: `BAD_FORCE_INDEX`
- **依赖层**: EXPLAIN (`RequiresExplain`)
- **默认级别**: `WARNING`
- **触发条件**: 查询中显式使用了 `FORCE INDEX` 或 `USE INDEX` Hint。
- **排查与建议**: 数据分布变化后硬编码的 Hint 会产生灾难性反优化。建议优先通过优化索引设计与分析表统计信息（`ANALYZE TABLE`）解决。

### 4. `table_index.implicit_conversion`
- **IssueType**: `IMPLICIT_CONVERSION`
- **依赖层**: EXPLAIN + Meta (`RequiresExplain`)
- **默认级别**: `WARNING`
- **触发条件**: 执行计划中捕获到隐式类型转换警告。

---

## 八、JOIN 动态执行分析族 (`join`)

本组规则分析原生执行计划中的多表连接执行路径。

### 1. `join.full_scan`
- **IssueType**: `JOIN_FULL_SCAN`
- **默认级别**: **`ERROR`**
- **触发条件**: 关联执行计划中被驱动表的访问类型为 `type = ALL`。
- **排查与建议**: 驱动表的每一行都会导致被驱动表全表扫一遍。若驱动表输出 1,000 行，被驱动表 100,000 行，将产生 1 亿次物理行检查！**必须在被驱动表建立连接键索引**。

### 2. `join.driver_table`
- **IssueType**: `BAD_DRIVER_TABLE`
- **默认级别**: `WARNING`（**默认禁用**，位于 `DefaultRulePolicy().DisabledRules`；如需启用请显式设置 `RulePolicy.DisabledRules["join.driver_table"] = false`）
- **触发条件**: 驱动表扫描行数远大于被驱动表总行数（倾斜比率超过 `DriverTableRowRatio = 10`）。
- **排查与建议**: 由于现代 MySQL 优化器会自动重排 `INNER JOIN` 顺序，且缺索引与全表扫描已由 `join.no_index`、`join.full_scan`、`join.buffer` 及全查询成本模型精准覆盖，该启发式规则默认关闭；仅在需要额外审计大表驱动（例如显式 `STRAIGHT_JOIN`）时按需开启。

### 3. `join.buffer`
- **IssueType**: `JOIN_BUFFER_USED`
- **默认级别**: `WARNING`
- **触发条件**: 执行计划 Extra 出现 `Using join buffer (Block Nested Loop / Hash Join)`。
- **排查与建议**: 说明两表没有合适的索引可用，只能将驱动表数据装入内存 Buffer 进行逐块扫描。若内存装不下会产生临时文件，应补齐关联索引。

### 4. `join.no_index`
- **IssueType**: `JOIN_NO_INDEX`
- **默认级别**: `WARNING`
- **触发条件**: 计划与元数据联合证实跨表查询时关联键索引覆盖不足。

---

## 九、排序与临时表动态族 (`sort_group`)

### 1. `sort_group.filesort`
- **IssueType**: `FILESORT`
- **默认级别**: `WARNING`
- **触发条件**: EXPLAIN Extra 包含 `Using filesort`。
- **排查与建议**: 数据库无法利用索引本身的有序性，必须在内存或临时文件中进行排序。建议建立包含 `WHERE 过滤列 + ORDER BY 排序列` 的复合索引，消除额外排序。

### 2. `sort_group.temp_table`
- **IssueType**: `TEMP_TABLE`
- **默认级别**: `WARNING`
- **触发条件**: EXPLAIN Extra 包含 `Using temporary`。
- **排查与建议**: 数据库为了完成 DISTINCT、GROUP BY 或跨表排序创建了内部临时表。如果行数巨大还会落盘（Disk Temp Table），建议重构聚合键索引。

---

## 十、子查询执行分析族 (`subquery`)

### 1. `subquery.dependent`
- **IssueType**: `DEPENDENT_SUBQUERY`
- **默认级别**: **`ERROR`**
- **触发条件**: 执行计划中出现 `DEPENDENT SUBQUERY`（相关子查询）。
- **排查与建议**: 外层查询每产出一行，子查询都会重新执行一次，复杂度为 `O(M * N)`。强烈建议改写为 `JOIN` 或 `EXISTS`。

### 2. `subquery.materialize`
- **IssueType**: `EXPENSIVE_MATERIALIZE`
- **默认级别**: `WARNING`
- **触发条件**: 子查询被物化（Materialized），但物化结果集过大引发高昂开销。

### 3. `subquery.to_join`
- **IssueType**: `SUBQUERY_TO_JOIN`
- **默认级别**: `INFO`
- **触发条件**: 提示简单正向的 `IN` / `EXISTS` 子查询具备改写为 Semi-Join 的潜力。

### 4. `subquery.no_scalar_subquery`
- **IssueType**: `WHERE_SCALAR_SUBQUERY` / `SELECT_SCALAR_SUBQUERY`
- **默认级别**: `WARNING`
- **触发条件**: 在 `SELECT` 投影列表中包含了标量子查询（逐行提取单值）。
- **排查与建议**: 投影中的标量子查询极易导致 N+1 次查询开销，应通过 `LEFT JOIN` 一次性关联出结果。

### 5. `subquery.max_nested`
- **IssueType**: `MAX_NESTED_SUBQUERY`
- **默认级别**: `WARNING`
- **触发条件**: 子查询嵌套深度超过阈值（默认 `MaxNestedSubqueryDepth = 3`）。

### 6. `subquery.max_count`
- **IssueType**: `MAX_SUBQUERY_COUNT`
- **默认级别**: `WARNING`
- **触发条件**: 单条 SQL 包含的子查询总数超过上限（默认 `MaxSubqueryCount = 10`）。

### 7. `subquery.not_in_null`
- **IssueType**: `NOT_IN_NULLABLE_COLUMN`
- **默认级别**: `WARNING`
- **触发条件**: `NOT IN (SELECT col ...)` 中的目标列在元数据中定义为可空（`NULLABLE`）。
- **排查与建议**: 子查询结果只要包含一行 `NULL`，整个 `NOT IN` 判定即为 `UNKNOWN`，外层返回空集！必须确保该列为 `NOT NULL`，或改写为 `NOT EXISTS`。

---

## 十一、候选索引推荐与机遇诊断 (Candidate Index & Opportunity)

当 `sql-gunyu` 运行全流程分析（`Analyze`）时，优化器不仅进行上述静态与动态审计，还会**主动寻找创建索引的潜在机会**，并输出结构化建议：

### 1. 结构化 Issue 标记
- **`FULL_TABLE_SCAN`**：定位到全表扫描的大表。
- **`COVERING_INDEX_MISSED`**：若少量补充投影列至索引即可消除回表，触发覆盖索引建议。
- **`MISSING_INDEX_BLOCKED`**：检测到未被索引覆盖的谓词，但受限于列类型（如 `TEXT`/`BLOB`）或数据分布目前无法生成安全索引。
- **`NOT_SUITABLE_FOR_INDEX`**：列基数（NDV / Distinct Values）极低（如仅有 0 和 1 的状态列），单独建索引无收益。

### 2. 候选索引生成与成本模型
对于具备建索引价值的表，引擎会输出可直接在生产执行的建议：
```sql
CREATE INDEX idx_status_created_at ON orders (status, created_at);
```
并在报告的 `Opportunities` / `Suggestions` 字段中返回：
- **涉及列集合 (Columns)**：严格遵循“等值条件在前、范围/排序列在后”的最左前缀法则。
- **覆盖字段 (Covering)**：是否包含覆盖索引。
- **相对成本降幅 (Cost Reduction Ratio)**：推演前后的模型成本对比（如预计降低 85% 成本）。
