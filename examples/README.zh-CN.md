# SQL GunYu 示例工程


本目录包含可运行的代码示例，演示如何在 Go 应用程序中集成与使用 `sql-gunyu`。

---

## 示例目录概览

| 目录 | 运行模式 | 说明 |
|---|---|---|
| [`docker_mysql/`](docker_mysql/README.zh-CN.md) | 单 Docker 容器 | 启动 MySQL 实例、预填测试库，并提供交互式 SQL 分析 Web 页面。 |
| [`static_audit/`](static_audit/main.go) | 离线（零数据库连接） | 演示面向 **MySQL** 与 **PostgreSQL** 的基于 AST 的离线静态规则审计，支持国际化多语言输出。 |
| [`connected_mysql/`](connected_mysql/main.go) | 在线连接 | 演示连接 **MySQL** 数据库进行全量分析，包含原生 `EXPLAIN` 采集与代价驱动的复合/覆盖索引推荐。 |
| [`postgresql_analysis/`](postgresql_analysis/main.go) | 离线与在线连接 | 演示 **PostgreSQL 16/17** 分析、基于 `pg_query_go` 的原生语法解析以及结构化分析报告消费。 |

---

## 1. 快速上手：离线静态审计

静态审计纯内存运行，通过 AST 语法树解析执行检查，无需数据库连接或访问凭据。

```bash
go run ./examples/static_audit/main.go
```

核心演示功能：
- 使用空 DSN（`""`）初始化 `mysql.NewAgent` 与 `postgresql.NewAnalysisAgent`。
- 调用 `AnalyzeStatic(ctx, sql, options...)`。
- 请求指定语言的本地化诊断（`analysis.WithLanguage("zh")` 或 `"en"`）。
- 遍历并检查审计问题、严重级别与优化说明。

---

## 2. MySQL 在线连接分析与索引推荐

在线分析将 AST 语法树解析与数据库元数据、原生 `EXPLAIN` 执行计划相结合，生成候选索引评估与整查询代价优化建议。

### 生产安全最佳实践
务必创建并使用专用的**只读**审计账户：
```sql
CREATE USER 'sql_audit'@'%' IDENTIFIED BY 'StrongPassword123!';
GRANT SELECT, PROCESS, SHOW VIEW ON *.* TO 'sql_audit'@'%';
-- 严禁授予 INSERT, UPDATE, DELETE, DROP 或 ALTER 等写入/修改权限！
```

### 运行示例
```bash
# 提供可丢弃或只读的测试 MySQL 实例连接串：
export SQL_GUNYU_MYSQL_DSN="sql_audit:StrongPassword123!@tcp(127.0.0.1:3306)/demo_db"

go run ./examples/connected_mysql/main.go
```

若未配置 `SQL_GUNYU_MYSQL_DSN`，示例程序将展示在数据库连接不可达时的安全优雅降级行为。

---

## 3. PostgreSQL 16/17 分析

PostgreSQL 适配器提供原生 SQL 语法解析（基于 `pg_query_go`）、语义绑定，并完全兼容统一的 `analysis.AnalyzeResult` 分析报告模型。

> **说明**：PostgreSQL 适配器需要启用 CGO（并安装 gcc 或 clang 编译环境），因其编译了 PostgreSQL 原生解析内核。

```bash
# 离线模式运行：
go run ./examples/postgresql_analysis/main.go

# 或连接真实 PostgreSQL 实例运行：
export SQL_GUNYU_POSTGRES_DSN="postgres://readonly_user:password@127.0.0.1:5432/demo_db?sslmode=disable"
go run ./examples/postgresql_analysis/main.go
```
