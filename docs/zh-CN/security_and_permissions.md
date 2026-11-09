<!--
Copyright 2026 The SQL-GunYu Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
-->

# 生产环境权限与安全边界说明

[English](../security_and_permissions.md) | **简体中文**

本文档面向引入 `sql-gunyu` 的平台架构师、系统管理员、数据库管理员（DBA）以及安全审计团队，详细说明本引擎在连接生产环境数据库时的**最小权限配置**、**执行安全边界**、**数据隐私保护机制**以及**高负载防护策略**。

---

## 1. 核心安全准则

`sql-gunyu` 遵循以下三大工程安全原则：

1. **绝对只读（Strictly Read-Only）**：
   - 引擎分析链路仅读取必要的数据字典元数据、统计信息及只读执行计划。
   - 严禁执行任何业务 DML/DDL，绝不在分析过程中修改线上数据或元数据。
2. **最小权限原则（Least Privilege）**：
   - 连接生产环境的数据库账号仅需授予只读及字典查询权限。
   - 严禁授予任何写权限（`INSERT` / `UPDATE` / `DELETE` / `DROP` / `ALTER` 等）或超级用户权限（如 MySQL `SUPER`、PostgreSQL `SUPERUSER`）。
3. **低侵入与负载受控（Controlled Overhead）**：
   - 所有数据库交互受显式上下文超时（`context.Context`）严格控制。
   - 采用多级缓存、并发防击穿（Singleflight）及受控区间采样技术，防止对生产库产生抖动。

---

## 2. 数据库账号最小权限配置

### 2.1 MySQL 账号权限规范

`sql-gunyu` 在 MySQL 动态分析阶段需要采集表结构（`SHOW CREATE TABLE`）、数据字典（`information_schema`）、索引统计（`mysql.innodb_index_stats`），并执行无副作用的 `EXPLAIN`。

#### 必须具备的权限矩阵

| 权限项 | 适用作用域 | 用途与必要性说明 |
|---|---|---|
| `SELECT` | 目标业务数据库/表 | 用于执行 `EXPLAIN` 计划分析，以及在开启统计采样时读取有限区间数据 |
| `SELECT` | `information_schema.*` | 读取表行数、字段类型、索引定义、分区配置及 MySQL 8.0 直方图 |
| `SELECT` | `mysql.innodb_index_stats` | 读取持久化 InnoDB 索引基数统计（若无权限，引擎自动降级为估算模式） |
| `SHOW VIEW` | 目标业务数据库/表 | 若被分析的 SQL 涉及视图，需要读取视图定义以完成基表解析 |
| `PROCESS` | 全局 `*.*` | 读取全局系统变量配置（如 `innodb_stats_persistent`、优化器开关等） |

#### 授权 SQL 模板

建议为审计服务创建独立的专用只读账号（以业务库 `app_db`，只读账号 `sqlgunyu_reader` 为例）：

```sql
-- 1. 创建专用只读用户
CREATE USER 'sqlgunyu_reader'@'10.%.%.%' IDENTIFIED BY 'YourStrongPasswordHere';

-- 2. 授予全局配置查看权限（仅 PROCESS，不可授予 SUPER 或 ALL）
GRANT PROCESS ON *.* TO 'sqlgunyu_reader'@'10.%.%.%';

-- 3. 授予目标业务库的查询与视图结构读取权限
GRANT SELECT, SHOW VIEW ON `app_db`.* TO 'sqlgunyu_reader'@'10.%.%.%';

-- 4. 授予持久化索引统计字典查询权限（MySQL 5.6+ 推荐）
GRANT SELECT ON mysql.innodb_index_stats TO 'sqlgunyu_reader'@'10.%.%.%';

-- 5. 刷新生效
FLUSH PRIVILEGES;
```

> **注意**：
> - 严禁授予 `UPDATE`、`DELETE`、`INSERT`、`CREATE`、`DROP`、`ALTER`、`RELOAD`、`SHUTDOWN`、`SUPER`、`GRANT OPTION`。
> - 建议通过网络防火墙将访问来源严格限制为 `sql-gunyu` 运行所在的内网 IP。

---

### 2.2 PostgreSQL 账号权限规范

`sql-gunyu` 在 PostgreSQL 分析阶段需要查询系统字典表（`pg_catalog.*`）、统计信息视图（`pg_stats`）以及执行无副作用的参数化 `EXPLAIN`。

#### 必须具备的权限矩阵

| 角色/权限项 | 适用作用域 | 用途与必要性说明 |
|---|---|---|
| `USAGE` | 目标 Schema（如 `public`, `app`） | 允许访问 Schema 内的对象定义 |
| `SELECT` | 目标业务表 | 允许执行 `EXPLAIN` 获取执行计划与基础元数据 |
| `SELECT` / 默认访问 | `pg_catalog.*` / `pg_stats` | 读取表结构、字段属性、索引操作符类、维护状态及选择率统计 |
| `EXECUTE` | HypoPG 扩展函数（可选） | 仅在启用 HypoPG 虚拟索引时，允许在当前会话调用内存索引探测函数 |

#### 授权 SQL 模板

以业务 Schema `app_schema`，只读账号 `sqlgunyu_pg_reader` 为例：

```sql
-- 1. 创建专用受限登录角色
CREATE ROLE sqlgunyu_pg_reader WITH LOGIN PASSWORD 'YourStrongPasswordHere' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT;

-- 2. 授予 Schema 的 USAGE 权限
GRANT USAGE ON SCHEMA app_schema TO sqlgunyu_pg_reader;

-- 3. 授予目标表的只读权限（用于支持 EXPLAIN 与元数据查询）
GRANT SELECT ON ALL TABLES IN SCHEMA app_schema TO sqlgunyu_pg_reader;

-- 4. 确保未来新增的表也具备只读权限（可选但推荐）
ALTER DEFAULT PRIVILEGES IN SCHEMA app_schema GRANT SELECT ON TABLES TO sqlgunyu_pg_reader;

-- 5. 限制单连接超时与最大资源开销（防御性配置）
ALTER ROLE sqlgunyu_pg_reader SET statement_timeout = '3s';
ALTER ROLE sqlgunyu_pg_reader SET lock_timeout = '1s';
```

> **关于 HypoPG 虚拟索引扩展的安全说明**：
> - HypoPG 仅在当前会话的**内存**中创建模拟索引节点，不产生真实磁盘 IO，不修改系统数据字典，更不改变实际物理索引。
> - 只要连接断开或会话重置，虚拟索引立即被销毁，不影响任何其他正常业务会话。

---

## 3. 执行安全保证与隔离机制

### 3.1 严格只读 EXPLAIN，绝不使用 ANALYZE

在数据库分析领域，`EXPLAIN` 与 `EXPLAIN ANALYZE` 具有本质区别：

- **`EXPLAIN`**：仅由数据库查询优化器计算开销并生成虚拟物理算子树，**不执行实际算子**。
- **`EXPLAIN ANALYZE`**：在 PostgreSQL 或 MySQL 8.0+ 中，`EXPLAIN ANALYZE` 会**实际运行 SQL 语句**以统计真实运行时指标。**若传入的是 `UPDATE` / `DELETE` / `INSERT`，语句将被实际提交执行并修改生产数据！**

**`sql-gunyu` 源码级安全隔离保障**：

1. **PostgreSQL**：底层执行器（`pkg/postgresql/explain/executor.go`）将查询前缀固化为常量：
   ```go
   const ExplainPrefix = "EXPLAIN (FORMAT JSON, VERBOSE TRUE, SETTINGS TRUE, COSTS TRUE) "
   ```
   引擎显式省略 `ANALYZE` 选项，从底层彻底杜绝任何形式的执行副作用。
2. **MySQL**：底层仅执行 `EXPLAIN FORMAT=JSON <SQL>` 或 `EXPLAIN <SQL>`，绝不拼接 `ANALYZE` 指令。

### 3.2 业务 SQL 零执行保证

无论调用端传入的是查询语句还是高危数据修改语句（例如 `DELETE FROM orders WHERE status = 0`）：

- 引擎的处理链路严格为：**AST 词法/语法解析 -> 提取表名与关联谓词 -> 构造只读 EXPLAIN 请求 -> 读取字典元数据**。
- 引擎**不存在**任何调用 `db.Exec(userSQL)` 或类似能够导致用户原始 SQL 落地运行的代码分支。

### 3.3 优化建议（Recommendation）的法律性质与执行隔离

`sql-gunyu` 产出的分析报告包含两类优化输出：
1. **候选索引建议（Index Suggestions）**：格式如 `CREATE INDEX idx_xxx ON ...`。
2. **SQL 等价重写建议（Rewrite Advice）**：针对子查询反模式、类型隐式转换等提供的重写后 SQL。

**核心设计声明**：
- 优化建议在系统契约中被严格定义为**“自包含的待评审建议（Self-contained approved proposal, NOT an execution grant）”**。
- `sql-gunyu` 不提供任何自动执行 DDL、自动重写线上请求、或自动下发变更的功能。所有建议必须由研发人员或 DBA 结合业务上下文进行人工复核与工单发布。

---

## 4. 数据隐私与采样边界

### 4.1 为什么需要采样？

在缺乏完整统计信息或直方图的场景下，为了准确评估以下关键指标，引擎需要获取局部数据的分布特征：
- 谓词涉及列的不同值个数（NDV，Number of Distinct Values）；
- 复合索引的前缀列选择率（Selectivity）与基数；
- 数据偏斜度（Skewness），用于决定索引前驱列的最佳顺序。

### 4.2 采样的受控有界性（非全表扫描）

`sql-gunyu` 采用与 MySQL 内部采样逻辑一致的有界区间采样算法（`pkg/mysql/db/sampler.go`）：

1. **基于索引键值的区间探查**：优先借助主键或唯一索引确定上下界区间，严禁无限制的全表扫描。
2. **恒定采样开销**：单次采样限制扫描页数（如默认 `DefaultSamplePages = 20`）或恒定行数（如 `DefaultSampleRangeSize = 1000` 行），带有严格的 `LIMIT` 限制。
3. **优先使用直方图元数据**：在 MySQL 8.0+ 或 PostgreSQL 环境下，优先读取 `information_schema.column_statistics` 或 `pg_stats` 中的系统直方图与高频值（MCV），尽量避免直接查询数据表。

### 4.3 业务数据零落盘与内存生命周期

1. **纯内存计算**：采样过程中读取的行数据仅在应用进程的临时堆内存中计算唯一值数量与分布，计算完毕后立即解除引用，交由 Go 运行时垃圾回收（GC）。
2. **无物理落盘**：`sql-gunyu` 不会在磁盘、本地日志文件、临时表或任何持久化介质中转储任何业务行数据。
3. **报告无明细**：最终输出的 `AuditReport` 结构体及 JSON 序列化结果中，仅包含抽象的元数据名称（库名、表名、列名）、统计估算数值与模型代价，**绝对不包含业务明细行**。

---

## 5. 高负载防护与生产稳定性

连接生产数据库执行辅助分析时，保证生产主库不受干扰具有最高优先级。`sql-gunyu` 内置了完备的熔断与防护设计：

### 5.1 全链路 Context 超时控制

所有对数据库发起的操作（元数据查询、`EXPLAIN`、数据采样）均严格强制接收外层传入的 `context.Context`：

```go
// 推荐的生产环境调用规范：设置严格的上下文超时
ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
defer cancel()

report, err := agent.Analyze(ctx, userSQL)
```

- 一旦上下文超时（如设为 2 秒），底层的数据库驱动将立即发送中断指令或断开网络连接。
- 防止慢 SQL 或复杂的 `EXPLAIN` 在数据库连接池中挂死或堆积长事务。

### 5.2 多级缓存与 Singleflight 防击穿

为防止在高并发审计场景下对数据字典产生突发压力，引擎实现了分层缓存体系（`TableInfoLayeredCache`）：

1. **表级元数据缓存**：表结构、列信息、索引定义与分区信息均在内存中缓存，避免重复查询 `information_schema`。
2. **并发合并（Singleflight）**：当多个并发协程同时分析引用相同表的 SQL 时，针对该表的元数据采集请求会自动合并为单次数据库查询，防止产生“缓存击穿”与字典锁争用。
3. **只读保护与防御性复制**：从缓存获取的元数据在优化器内部采用深拷贝或不可变模式流转，防止并发脏读。

### 5.3 采样降级与容错熔断

在以下任一异常场景下，系统会自动放弃动态采样并安全降级：
- 数据表过大且缺乏有效数字型索引作为区间锚点；
- 采样查询执行耗时超过预设的容忍阈值；
- 数据库返回权限不足错误（`permission denied`）；
- 数据库连接异常或负载偏高。

降级后，优化器自动转为使用 `TABLE_ROWS` 粗粒度估算或纯静态规则，输出状态标记为 `AnalysisStatusPartial`（部分就绪），绝不阻塞主服务或继续重试压垮数据库。

### 5.4 优化器搜索空间预算（Budget）

在候选索引组合生成阶段，当面对包含 5 个以上多表关联的复杂查询时，可能的索引组合空间可能呈指数级上升。

`sql-gunyu` 优化器内置了时间预算与搜索剪枝约束（`internal/analysisreport/budget.go`），限制单次分析的最大候选组合评估数量（如上限 100 种），避免本地 CPU 与内存耗尽，保障宿主系统的资源安全。

---

## 6. 生产接入安全核对自查表（Checklist）

在正式将 `sql-gunyu` 接入生产环境前，建议对照下表进行逐项确认：

- [ ] **账号权限审计**：确认连接账号**未授予**任何 DML 写权限（`INSERT`/`UPDATE`/`DELETE`）或 DDL 管理权限。
- [ ] **网络隔离保障**：确认数据库防火墙/安全组仅放行指定的审计服务 IP 访问，禁止公网直连。
- [ ] **读写分离与从库优先**：建议将 `sql-gunyu` 的数据源优先指向**只读副本（Read Replica / 备库）**，彻底避免对线上主库产生干扰。
- [ ] **超时强制配置**：确认应用侧在初始化 `Agent` 或发起 `Analyze` 请求时配置了 `context.WithTimeout`（建议 ≤ 3 秒）。
- [ ] **数据库端防护**：建议在数据库端为审计账号配置会话级最大执行超时（如 MySQL `max_execution_time = 3000`，PostgreSQL `statement_timeout = '3s'`）。
- [ ] **版本兼容性核对**：确认被分析的目标数据库版本处于官方支持范围内（MySQL 5.6/5.7/8.0+，PostgreSQL 16/17）。
