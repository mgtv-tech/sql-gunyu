# 09 - 生产安全、只读边界与零残留审计测试报告

> 返回总报告：[TEST_REPORT.md](../TEST_REPORT.md)

## 基本信息

| 字段 | 内容 |
| --- | --- |
| 当前状态 | `PASS` |
| 执行时间 | 2026-11-26 17:14–17:36 PST |
| Git Commit | `41838e6`（含实测工作区改动） |
| 工具链 / 主机 | `go1.25.10 darwin/arm64`（`Darwin arm64`） |
| 审计范围 | 库运行时只读路径 + MySQL / PostgreSQL 实库清理审计（联动 03 / 05）+ 敏感信息脱敏与临时制品边界审计 |

## 测试目标与验收标准

- **生产只读边界**：
  - 库主分析路径仅执行 SQL 解析、元数据/统计信息只读查询以及**不含 `ANALYZE`** 的原生 `EXPLAIN`；
  - 绝不执行调用方传入的 DML/DDL，也绝不自动应用建议的索引 DDL；
  - 受限只读账号场景下行为符合预期（降级而非崩溃或越权）。
- **实库测试零残留**：
  - PostgreSQL：开启 `SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1` 执行 `TestPostgreSQLManagedObjectsAreFullyCleaned`，确认无残留 `sql_gunyu_*` schema、临时角色或 `idx_pg_*` 索引；
  - MySQL：实库集成与 Qualification 测试结束后，确认无残留临时测试索引、临时表或异常锁等待。
- **敏感信息与制品边界**：
  - 确认代码、日志、Golden、Fixture 及文档中不含真实 DSN、密码、生产库名/主机名或样本数据行；
  - 确认 `tests/*/workloads/results/` 等本地运行产物未被误提交至仓库。

## 标准执行命令

```bash
# 1. PostgreSQL 测试环境安全校验（离线）
go test -v ./internal/postgresqltestenv -count=1

# 2. MySQL 离线安全边界与 live_acceptance 安全单测（不触发真实写库入口）
go test -v ./tests/mysql/cmd/live_acceptance -count=1

# 3. MySQL / PostgreSQL EXPLAIN 只读前缀与 HypoPG 会话隔离安全回归
go test -v ./pkg/mysql/explain -run 'Safety|Explain' -count=1
go test -v ./pkg/mysql -run 'Safety|ReadOnly|Explain' -count=1
CASE=matrix.safety make test-mysql-dynamic
go test -v ./pkg/postgresql/explain -run 'Safety|Explain|ReadOnly|Analyze' -count=1
go test -v ./pkg/postgresql/cost/native_hypopg -count=1

# 4. 确认工作区与暂存区无未提交的临时结果或敏感配置
git status --short
make check-no-archive-go
git ls-files tests/mysql/workloads/results/ tests/postgresql/workloads/results/
git check-ignore -v tests/mysql/workloads/results/ tests/postgresql/workloads/results/

# 5. 生产代码只读执行与敏感凭据静态扫描
grep -rn --include='*.go' --exclude='*_test.go' -i 'EXPLAIN.*ANALYZE' pkg/mysql/ pkg/postgresql/
grep -rn --include='*.go' --exclude='*_test.go' -E '\.(Exec|ExecContext|Query|QueryContext|QueryRow|QueryRowContext)\(' pkg/mysql/ pkg/postgresql/
```

## 审计核对表

| 审计项 | 验证方式 | 状态 | 证据 / 备注 |
| --- | --- | --- | --- |
| 分析路径不含 `EXPLAIN ANALYZE` | 静态代码扫描 + `pkg/mysql/explain`、`pkg/mysql`、`pkg/postgresql/explain`、`internal/postgresqltestenv` 单测 | `PASS` | 非测试代码中零 `EXPLAIN ANALYZE` 执行；MySQL `ValidateExplainSQL` 拦截 `ANALYZE`/条件注释绕过/多语句/NUL（`TestAgentExplainRejectsUnsafePayloadsBeforeDatabaseAccess` 12 子用例 + `TestConnectedAnalyzeDoesNotExecuteExplainForConditionalCommentBypass` 2 子用例全通）；PG `ExplainPrefix` 固定为 `EXPLAIN (FORMAT JSON, VERBOSE TRUE, SETTINGS TRUE, COSTS TRUE) ` 且通过 `parser.Parse` 校验 |
| 不执行调用方 DML/DDL 及建议 DDL | 全量 `Exec/Query` 调用点审查 + `TestDMLReadOnly` + `CASE=matrix.safety make test-mysql-dynamic` + `native_hypopg` 单测 | `PASS` | 正常分析路径仅执行只读元数据/统计查询、只读会话设置（`USE`/`RESET ROLE`/`RESET row_security`/`set_config('search_path',...)`）与无 `ANALYZE` 的 `EXPLAIN`；PG HypoPG 仅在 `REPEATABLE READ` 事务 + `SAVEPOINT` 内调用 `hypopg_create_index` 并在结束时 `hypopg_reset()` + `ROLLBACK`（15 项顶层测试全通，`0.016s`）；MySQL `shadow_mysql_backend.go` 仅在显式配置独立 Shadow 库时触发 |
| 远程未授权 DDL 拦截（PG/MySQL 测试框架） | `go test -v ./internal/postgresqltestenv -count=1` + `go test -v ./tests/mysql/cmd/live_acceptance -count=1` | `PASS` | `internal/postgresqltestenv` 7 项顶层测试全通（`0.017s`, 0 Skip），覆盖远程 DSN 拒绝、缺失库名/不安全 schema/引号注入拦截、主版本强校验与禁止语句拦截；`live_acceptance` 全通（`0.172s`, 0 Skip），覆盖强制显式授权、缺失 DSN 拒绝、清理失败必报错及禁止无条件成功输出 |
| PG 16 / PG 17 实库零残留审计 | 联动复核 [05-postgresql-live.md](05-postgresql-live.md) 中 `SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1` 结果 | `PASS` | PG `16.14` 与 `17.10` 在无 HypoPG（Stage A）及含 HypoPG `1.4.5`（Stage B）两阶段测试后，`TestPostgreSQLManagedObjectsAreFullyCleaned` 均通过（0 Skip），无残留 `sql_gunyu_*` schema、临时角色或 `idx_pg_*` 索引，6 个临时 PG 容器（含重建实例）均已销毁 |
| MySQL 实库测试对象清理确认 | 联动复核 [03-mysql-live.md](03-mysql-live.md) 中 `test-mysql-live` 清理结果 | `PASS` | MySQL `8.0.45`、`5.7.44`、`8.4.13` 实库测试后 `SHOW DATABASES` 无残留 `sgy_ixlab_*` schema，资格库与 Shadow 库在分项结束后均无残留表，Shadow 不可见索引计数为 0；测试容器已销毁 |
| 敏感信息（DSN/凭据/样本行）零泄露 | 全仓库正则扫描 + staged/unstaged `git diff` 复扫 | `PASS` | 扫描 `pkg/`、`internal/`、`tests/`、`docs/`、`examples/` 凭据格式匹配到 13 个文件，均为示例、占位符或合成测试常量；当前工作区 `git diff` 与 `git diff --cached` 零真实 DSN/密码/私钥/样本行泄露 |
| 无临时产物入库（`workloads/results/` 等） | `git status --short` + `make check-no-archive-go` + `git ls-files` + `git check-ignore -v` | `PASS` | `make check-no-archive-go` 退出码 `0`；`tests/{mysql,postgresql}/workloads/results/` 均在 `.gitignore` 第 37–38 行忽略且 `git ls-files` 为空；工作区无 coverage、`.log`、数据库 dump 或真实配置文件待提交 |

## 详细证据与异常分析

- **离线安全测试耗时与 Skip 统计**：
  - `internal/postgresqltestenv`：`PASS`（`0.017s`，0 Skip）
  - `tests/mysql/cmd/live_acceptance`：`PASS`（`0.172s`，0 Skip）
  - `pkg/mysql/explain`（`Safety|Explain`）：`PASS`（0 Skip）
  - `pkg/mysql`（`Safety|ReadOnly|Explain`）：`PASS`（`0.033s`，0 Skip）
  - `CASE=matrix.safety make test-mysql-dynamic`：`PASS`（`tests/mysql/dynamic` `0.1s` + `pkg/mysql/optimizer` `0.025s`，0 Skip）
  - `pkg/postgresql/explain`（`Safety|Explain|ReadOnly|Analyze`）：`PASS`（`0.019s`，0 Skip）
  - `pkg/postgresql/cost/native_hypopg`：`PASS`（`0.016s`，0 Skip）
- **本机说明（非发布阻断）**：
  - `tests/mysql/workloads/results/` 在开发者本机存在历史本地目录，已由 `.gitignore` 忽略且未被 Git 跟踪；`make check-no-archive-go` 确认其中无散落 `.go` 文件。

```text
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestenv	0.017s
ok  	git.imgo.tv/ft/sql-gunyu/tests/mysql/cmd/live_acceptance	0.172s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql	0.033s
ok  	git.imgo.tv/ft/sql-gunyu/tests/mysql/dynamic	0.1s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer	0.025s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain	0.019s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/native_hypopg	0.016s
make check-no-archive-go -> exit 0
git ls-files tests/mysql/workloads/results/ tests/postgresql/workloads/results/ -> (empty)
git diff / git diff --cached credential scan -> CLEAN
```

## 结论与回填摘要

- **本项结论**：`PASS`（全部 7 项生产安全、只读边界、实库零残留及脱敏/制品边界审计均通过，0 失败、0 Skip）。
- **已同步至主报告的要点**：更新 `TEST_REPORT.md` 第二节 `09` 与第五节“生产只读边界与零残留审计（09）通过”状态为 `PASS`。
