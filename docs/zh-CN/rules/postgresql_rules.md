# PostgreSQL 规则参考手册 (PostgreSQL Rules Manual)

[English](../../rules/postgresql_rules.md) | **简体中文**

本文档是 `sql-gunyu` 面向 **PostgreSQL 16 与 17** 的规则使用与排查手册。

PostgreSQL 适配层拥有独立的 Parser（基于 `libpg_query`）、语义绑定器（Binder）、原生 NativePlan 模型与 HypoPG 虚拟索引提供者。引擎当前共交付 **193 项核心检测与建议能力**（默认注册表 141 条、DDL 生产专项 24 条、计划与候选索引 28 条）。

---

## 目录

- [一、基础语法与书写规范](#一基础语法与书写规范)
- [二、谓词过滤与 NULL 三值逻辑](#二谓词过滤与-null-三值逻辑)
- [三、多表连接与关联 (JOIN)](#三多表连接与关联-join)
- [四、分组、排序与 DISTINCT](#四分组排序与-distinct)
- [五、子查询、CTE 与集合操作](#五子查询-cte-与集合操作)
- [六、DML 生产治理与高危拦截](#六dml-生产治理与高危拦截)
- [七、执行计划与性能瓶颈 (EXPLAIN)](#七执行计划与性能瓶颈-explain)
- [八、PostgreSQL 专属索引推荐与高级特性](#八postgresql-专属索引推荐与高级特性)
- [九、生产 DDL 关键操作拦截 (AnalyzeDDL)](#九生产-ddl-关键操作拦截-analyzeddl)

---

## 一、基础语法与书写规范

本组规则通过 AST 静态分析，在零数据库连接下识别易引发维护性或性能退化的常见写法。

### 1. `PG.SELECT_STAR`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 在 `SELECT` 投影列表中使用了 `*` 或 `rel.*`。
- **坏味道 (Bad)**:
  ```sql
  SELECT * FROM customers WHERE id = 100;
  ```
- **推荐改写 (Good)**:
  ```sql
  SELECT id, full_name, email FROM customers WHERE id = 100;
  ```
- **排查与建议**: 避免宽表大字段传输开销，防止未来表结构增删列破坏调用方，并为 PostgreSQL 走 Index Only Scan（仅索引扫描）扫清障碍。

### 2. `PG.LIMIT_WITHOUT_ORDER`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 使用了 `LIMIT` / `OFFSET` / `FETCH FIRST`，但未指定 `ORDER BY`。
- **排查与建议**: PostgreSQL 在无排序时返回的是物理或并发写入的随机扫描顺序。分页必须声明明确的排序列。

### 3. `PG.OFFSET_PAGINATION` 与 `PG.LARGE_OFFSET`
- **默认级别**:
  - `PG.OFFSET_PAGINATION`: `NOTICE` (AST，偏移量在 1..50000 之间)
  - `PG.LARGE_OFFSET`: `WARNING` (> 50,000) / `ERROR` (> 500,000)
- **坏味道 (Bad)**:
  ```sql
  SELECT id, title FROM posts ORDER BY id LIMIT 20 OFFSET 100000;
  ```
- **推荐改写 (Good)**:
  ```sql
  -- 键集分页 (Seek Pagination)
  SELECT id, title FROM posts WHERE id > 100000 ORDER BY id LIMIT 20;
  ```
- **排查与建议**: `OFFSET` 必须依次读取并丢弃前面的数据块，严重消耗缓冲池（Buffer Pool）和磁盘 IO。

### 4. `PG.SQL_TOO_LONG`
- **默认级别**: `NOTICE` (AST)
- **触发条件**: SQL 文本长度超过配置上限（默认 `SQLMaximumBytes = 2048`）。

### 5. `PG.FORBIDDEN_FUNCTION`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 调用了 `AgentConfig.RulePolicy.ForbiddenFunctions` 中声明的敏感系统函数（如 `pg_sleep` 等）。

### 6. `PG.STRING_LITERAL_PADDING`
- **默认级别**: `NOTICE` (AST)
- **触发条件**: 字符串字面量开头或结尾存在多余空格（如 `' admin '`）。提示可能存在传参失误。

### 7. `PG.DUPLICATE_RELATION_ALIAS`
- **默认级别**: **`CRITICAL`** (AST)
- **触发条件**: 同一个查询块中重复声明了相同的表别名（例如 `FROM users u JOIN orders u ON ...`）。
- **排查与建议**: 语法歧义严重，会导致后续所有限定字段引用失效，必须修正别名。

---

## 二、谓词过滤与 NULL 三值逻辑

本组规则覆盖 `WHERE`、`HAVING`、`JOIN ON` 中的条件书写陷阱。

### 1. `PG.NULL_COMPARISON`
- **默认级别**: **`CRITICAL`** (AST)
- **触发条件**: 与 `NULL` 使用了 `=`、`!=` 或 `<>` 比较。
- **坏味道 (Bad)**:
  ```sql
  SELECT * FROM tasks WHERE finished_at = NULL;
  ```
- **推荐改写 (Good)**:
  ```sql
  SELECT * FROM tasks WHERE finished_at IS NULL;
  ```
- **排查与建议**: SQL 三值逻辑核心陷阱。在 PostgreSQL 中 `expr = NULL` 的布尔值永远为 `UNKNOWN`，导致查询恒空。

### 2. `PG.NOT_IN_LIST_CONTAINS_NULL`
- **默认级别**: **`CRITICAL`** (AST)
- **触发条件**: `NOT IN (...)` 列表中显式出现了 `NULL` 字面量。
- **坏味道 (Bad)**:
  ```sql
  SELECT id FROM users WHERE status NOT IN ('ACTIVE', 'PENDING', NULL);
  ```
- **排查与建议**: 只要列表中出现一个 `NULL`，任何有效值的计算结果都会变成 `UNKNOWN`，使得整个 `NOT IN` 条件恒为假，一条记录都查不出来！

### 3. `PG.NOT_IN_SUBQUERY_NULL_SEMANTICS`
- **默认级别**: `WARNING` (AST / Catalog)
- **触发条件**: `NOT IN (SELECT col FROM ...)` 且该列可能包含 NULL。
- **排查与建议**:
  - 若子查询返回的任意一行 `col` 为 NULL，外层查询同样全盘落空。
  - **智能抑制机制**：当引擎读取到 catalog 中该列具有 `attnotnull`（非空约束）时，会自动安全抑制此警告。
  - **推荐改写**: 改写为 `NOT EXISTS (SELECT 1 FROM ... WHERE outer.id = inner.id)`。

### 4. `PG.LEADING_WILDCARD_LIKE`
- **默认级别**: `WARNING` (AST)
- **触发条件**: `LIKE` 或 `ILIKE` 匹配模式以 `%` 或 `_` 开头。
- **排查与建议**: B-tree 索引无法按最左前缀索引。如果需要支持前导通配匹配，请参考后续 `PG.TRGM_LIKE_CANDIDATE` 建立基于 `pg_trgm` 的 GIN / GiST 索引。

### 5. `PG.LIKE_WITHOUT_WILDCARD`
- **默认级别**: `NOTICE` (AST)
- **触发条件**: `LIKE` 字面量中完全没有通配符。建议直接使用 `=`。

### 6. `PG.CONSTANT_PREDICATE`
- **默认级别**: `WARNING` / **`CRITICAL`** (在 DML 根查询块为 Critical)
- **触发条件**: 出现了显式可证明的恒真或恒假比较（如 `WHERE 1 = 1` 或 `WHERE 1 = 0`）。
- **排查与建议**: 在 UPDATE/DELETE 中使用恒真条件可能属于拼接 SQL 遗漏条件的高危征兆。

### 7. `PG.SAME_COLUMN_COMPARISON`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 将同一个列与自身比较（如 `WHERE col = col`）。通常为手误或逻辑漏洞。

### 8. `PG.PREDICATE_EXPRESSION`
- **默认级别**: `WARNING` (AST / Catalog)
- **触发条件**: 在谓词过滤列上套用了函数或算术运算（如 `WHERE lower(email) = '...'`）。
- **排查与建议**: 导致普通 B-tree 索引无法直接利用。建议将运算移至常量侧，或针对表达式建立函数索引。

### 9. `PG.PREDICATE_TYPE_MISMATCH`
- **默认级别**: `WARNING` (AST + Catalog)
- **触发条件**: 过滤列与其比较的值类型不兼容（隐式类型转换）。

---

## 三、多表连接与关联 (JOIN)

### 1. `PG.CROSS_JOIN` 与 `PG.IMPLICIT_CROSS_JOIN`
- **默认级别**: **`ERROR`** (AST)
- **触发条件**: 显式声明 `CROSS JOIN`，或在 `FROM a, b` 逗号列表中完全没有提供连接条件。
- **排查与建议**: 笛卡尔积导致数据行数按乘积爆发，严禁在无意中执行。

### 2. `PG.TOO_MANY_RELATIONS`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 单个查询块关联的关系表数量超过上限（默认 `MaximumRelations = 3`）。
- **排查与建议**: 超过 `join_collapse_limit` 时 planner 规划空间爆炸，建议分阶段在应用层处理。

### 3. `PG.UNQUALIFIED_JOIN_COLUMN`
- **默认级别**: `NOTICE` (AST)
- **触发条件**: `JOIN ... ON` 连接键没有带关系名或别名前缀。提示补齐限定符避免二义性。

### 4. `PG.JOIN_COLUMN_WITHOUT_INDEX`
- **默认级别**: `WARNING` (AST + Catalog + EXPLAIN)
- **触发条件**: 在 Nested Loop 连接路径中，内表（Inner Side）扫描行数大但连接列上完全缺少索引。
- **排查与建议**: 驱动表每产生一行就迫使内表全表扫描一次，必须在内表关联列建立索引。

### 5. `PG.JOIN_COLUMN_TYPE_MISMATCH`
- **默认级别**: `WARNING` (AST + Catalog)
- **触发条件**: 关联键两端的数据类型族不兼容。

### 6. `PG.COLLATION_MISMATCH`
- **默认级别**: `WARNING` (AST + Catalog)
- **触发条件**: 关联两端排序列的 Collation OID 明确不同，阻碍 Merge Join 与索引利用。

---

## 四、分组、排序与 DISTINCT

### 1. `PG.GROUP_BY_TOO_MANY` / `PG.ORDER_BY_TOO_MANY`
- **默认级别**: `NOTICE` (≥3 项) / `WARNING` (≥5 项)
- **触发条件**: 分组或排序列数过多，增加排序节点与临时内存开销。

### 2. `PG.GROUP_BY_EXPRESSION` / `PG.ORDER_BY_EXPRESSION`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 在 GROUP BY 或 ORDER BY 中包含复杂的函数或计算。

### 3. `PG.ORDER_BY_RANDOM`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 使用 `ORDER BY random()` 实现随机抽样。
- **排查与建议**: 全表每行都执行随机数生成并全量排序，极其消耗资源。数据量大时应改用 `TABLESAMPLE` 或应用层抽样。

### 4. `PG.MIXED_ORDER_DIRECTIONS`
- **默认级别**: `NOTICE` (AST)
- **触发条件**: `ORDER BY` 中同时混用了升序与降序（如 `ORDER BY c1 ASC, c2 DESC`）。
- **排查与建议**: PostgreSQL 的 B-tree 索引支持单独声明各列排序方向。如果这是一个高频查询，建议建立匹配的索引：`CREATE INDEX ... (c1 ASC, c2 DESC)`。

### 5. `PG.DISTINCT_ON_WITHOUT_ORDER`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 使用了 PostgreSQL 专有的 `DISTINCT ON (col)` 语法，但缺少 `ORDER BY`。
- **排查与建议**: `DISTINCT ON` 必须依赖 `ORDER BY` 决定每组保留哪一行，没有 ORDER BY 导致保留的数据不可预测。

### 6. `PG.DISTINCT_ON_ORDER_MISMATCH`
- **默认级别**: `WARNING` (AST)
- **触发条件**: `ORDER BY` 的最左前缀与 `DISTINCT ON` 中指定的列不一致。

---

## 五、子查询、CTE 与集合操作

### 1. `PG.SUBQUERY_COUNT_EXCEEDS` / `PG.SUBQUERY_DEPTH_EXCEEDS`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 子查询总数超过 10，或嵌套深度超过 3 层。复杂度过高，阻碍规划器展开最优路径。

### 2. `PG.SCALAR_SUBQUERY_PREDICATE`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 在过滤条件中嵌套标量子查询，可能产生逐行多次探测。

### 3. `PG.CTE_MATERIALIZED_SINGLE_REF`
- **默认级别**: `NOTICE` (AST)
- **触发条件**: 显式使用了 `WITH cte AS MATERIALIZED (...)` 但该 CTE 仅被引用了一次。
- **排查与建议**: 强制物化阻断了优化器将外层条件推入 CTE 内部的优化路径，若只引用一次应去除 `MATERIALIZED` 允许内联。

### 4. `PG.RECURSIVE_CTE_WITHOUT_GUARD`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 递归 CTE 缺少终止边界或 `CYCLE` 环路检测，防范死循环打崩连接。

### 5. `PG.SET_OPERATION_DEDUPLICATION`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 使用 `UNION`、`INTERSECT`、`EXCEPT` 而未加 `ALL`。
- **排查与建议**: 不带 `ALL` 会强制进行全局排序去重。如果业务确认无重复行或允许重复行，务必改用 `UNION ALL`。

---

## 六、DML 生产治理与高危拦截

### 1. `PG.DML_WITHOUT_WHERE`
- **默认级别**: **`CRITICAL`** (AST)
- **触发条件**: UPDATE 或 DELETE 缺少 WHERE 条件，拦截全表误删误更。

### 2. `PG.INSERT_WITHOUT_COLUMNS`
- **默认级别**: `WARNING` (AST)
- **触发条件**: INSERT 语句没有显式声明列清单。

### 3. `PG.INSERT_VALUE_COUNT_MISMATCH`
- **默认级别**: **`CRITICAL`** (AST)
- **触发条件**: `VALUES` 提供的参数数量与声明的目标列数不一致，直接语法/语义阻断。

### 4. `PG.INSERT_TOO_MANY_ROWS`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 单条 INSERT VALUES 的批次行数超过阈值（默认 `InsertMaximumRows = 1000`）。超大批次会导致 WAL 剧烈刷盘与长事务锁争用。

### 5. `PG.MULTI_RELATION_DML`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 使用了 `UPDATE ... FROM` 或 `DELETE ... USING`。提示关联来源若存在重复行可能导致目标行被多次非确定更新。

### 6. `PG.ON_CONFLICT_UPDATE`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 使用了 `ON CONFLICT DO UPDATE`（Upsert）。提示并发高频场景下的写放大和冲突键行锁竞争。

### 7. `PG.ROW_LOCKING`
- **默认级别**: `WARNING` (AST)
- **触发条件**: 显式使用了 `FOR UPDATE`、`FOR NO KEY UPDATE`、`FOR SHARE`、`FOR KEY SHARE` 等行级排他/共享锁。

### 8. `PG.IDENTITY_COLUMN_EXPLICIT_VALUE`
- **默认级别**: `WARNING` (AST + Catalog)
- **触发条件**: 对声明了 `GENERATED ALWAYS AS IDENTITY` 的自增标识列显式插入数值。

---

## 七、执行计划与性能瓶颈 (EXPLAIN)

本组规则消费 PostgreSQL 原生执行计划树（NativePlan）：

### 1. `PG.SEQUENTIAL_SCAN`
- **默认级别**: 分级（小表为 `INFO`，中表为 `WARNING`，大表为 `ERROR`）
- **触发条件**: 执行计划中出现 `Seq Scan` 或 `Parallel Seq Scan`。
- **排查与建议**: 评估表基数与过滤列，提示建立 B-tree 索引或分区修剪。

### 2. `PG.EXPLICIT_SORT`
- **默认级别**: `ERROR` (EXPLAIN)
- **触发条件**: 大基数数据（≥10,000 行）出现显式 `Sort` / `Incremental Sort` 节点。

### 3. `PG.HIGH_NESTED_LOOP`
- **默认级别**: `WARNING` / `ERROR`
- **触发条件**: 大基数 Nested Loop。当预估行数超过 10,000 时，嵌套循环连接代价极高，提示优化器可能选错连接方法（未选 Hash Join 或 Merge Join）。

### 4. `PG.SORT_DISK_SPILL` 与 `PG.HASH_BATCH_SPILL`
- **默认级别**: **`ERROR`** (Runtime Plan)
- **触发条件**:
  - `PG.SORT_DISK_SPILL`: 排序超出 `work_mem`，发生 External Sort 落盘（Disk Sort）。
  - `PG.HASH_BATCH_SPILL`: Hash Join 或 HashAgg 超出内存，分裂为多个批次落盘处理。
- **排查与建议**: 临时文件写盘严重拖慢性能。建议针对特定会话适当调大 `work_mem`，或优化 SQL 减少输入行宽。

### 5. `PG.INEFFICIENT_INDEX_FILTER`
- **默认级别**: `WARNING` (Runtime Plan)
- **触发条件**: 索引扫描虽然命中了索引（Index Cond），但在 Heap 回表过滤（Filter）时丢弃了大量数据。
- **排查与建议**: 说明现存索引未能充分覆盖查询过滤条件，建议调整索引列顺序或将过滤列加入复合索引。

### 6. `PG.LOSSY_BITMAP_RECHECK`
- **默认级别**: `WARNING` (Runtime Plan)
- **触发条件**: Bitmap Heap Scan 出现“Lossy blocks”，被迫对数据块中所有元组重新逐行做 Recheck。提示 `work_mem` 不足以构建精确位图。

### 7. `PG.PARTITION_PRUNING_INEFFECTIVE`
- **默认级别**: `WARNING` (Catalog + EXPLAIN)
- **触发条件**: 分区表查询未能有效剪除分区，仍扫描了超过 80% 的子分区。

---

## 八、PostgreSQL 专属索引推荐与高级特性

针对 PostgreSQL 丰富的索引生态，优化器提供了高级候选索引推荐：

### 1. `PG.JSONB_GIN_CANDIDATE` (JSONB GIN 索引推荐)
- **适用场景**: 查询条件中在 `jsonb` 字段上使用了 `@>`, `?`, `?|`, `?&` 等包含/存在性运算符，且当前正发生大表全表扫描。
- **生成建议**:
  ```sql
  CREATE INDEX idx_user_metadata_gin ON users USING gin (metadata);
  ```

### 2. `PG.TRGM_LIKE_CANDIDATE` (Trigram 模糊匹配索引)
- **适用场景**: 前导通配模糊查询（`WHERE name LIKE '%tech%'`），且系统中安装了 `pg_trgm` 扩展。
- **生成建议**:
  ```sql
  CREATE INDEX idx_name_trgm ON articles USING gin (name gin_trgm_ops);
  -- 或适合高频排序与更新的 GiST:
  CREATE INDEX idx_name_trgm_gist ON articles USING gist (name gist_trgm_ops);
  ```

### 3. `PG.PARTIAL_INDEX_CANDIDATE` (部分索引推荐)
- **适用场景**: 查询包含固定的状态过滤（如 `WHERE is_deleted = false` 或 `WHERE status IS NULL`），且该状态在全表中占比极低（数据高度倾斜）。
- **生成建议**:
  ```sql
  CREATE INDEX idx_orders_active ON orders (customer_id, created_at) WHERE is_deleted = false;
  ```
- **收益**: 仅为有效数据建立索引，索引体积可缩减 70%~90%，写入性能大幅提升。

### 4. `PG.EXPRESSION_INDEX_CANDIDATE` (表达式索引)
- **适用场景**: 在 `lower(email)`、`date(created_at)` 等不可变函数（IMMUTABLE）上进行过滤或排序。
- **生成建议**:
  ```sql
  CREATE INDEX idx_users_lower_email ON users (lower(email));
  ```

### 5. `PG.WHERE_COLUMN_WITHOUT_INDEX` & `PG.COMPOSITE_INDEX_LEADING_COLUMN`
- 检测普通 B-tree 搜索键缺失与复合索引前导列缺失，输出标准 B-tree 索引建议（含 `INCLUDE` 覆盖列）。

---

## 九、生产 DDL 关键操作拦截 (`AnalyzeDDL`)

在生产环境变更 PostgreSQL 表结构时，不当的 DDL 会持有 `ACCESS EXCLUSIVE` 排他锁导致全表阻塞。引擎内置了 21 项专项 DDL 审计：

1. **`PG.DDL_CREATE_INDEX_CONCURRENTLY`**:
   - 生产环境创建索引必须带 `CONCURRENTLY` 关键字，避免在构建索引期间长时间锁表阻断业务读写。
2. **`PG.DDL_ADD_COLUMN_VOLATILE_DEFAULT`**:
   - 添加列时默认值不能使用易变函数（Volatile Function，如 `random()`、自定义时间函数），否则会导致整张大表重写与死锁。
3. **`PG.DDL_ADD_NOT_NULL_WITHOUT_CONSTRAINT`**:
   - 向已有大表直接添加 `NOT NULL` 会全表扫描校验并持锁。正确实践是：先 `ADD CONSTRAINT ... CHECK (...) NOT VALID`，随后在低峰期单独 `VALIDATE CONSTRAINT`。
4. **`PG.DDL_DROP_TABLE_CASCADE`**:
   - 拦截带有 `CASCADE` 的删表操作，防止意外将关联的外键表或依赖视图一并级联删除。
5. **`PG.DDL_ALTER_COLUMN_TYPE`**:
   - 变更字段数据类型若非二进制兼容，将导致全表物理数据重写与长锁，严重风险。
