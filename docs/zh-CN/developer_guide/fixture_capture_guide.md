# 数据库 Fixture 采集、审查与晋升指南

[English](../../developer_guide/fixture_capture_guide.md) | **简体中文**

本文给出从 disposable database 获取脱敏 fixture 的可复现步骤。它补充 `docs/testing.md`，不降低其中的数据库安全要求。

## 1. 三个阶段必须分开

1. **Capture**：连接明确授权的 disposable database，采集原生 EXPLAIN、metadata/statistics 和模型输入。
2. **Review**：检查版本、身份、脱敏、计划、行数、索引使用、成本方向和不可评估状态。
3. **Promote**：把审查后的数据放入 `tests/<dialect>/workloads/fixtures/<exact-version>/`，随后在无 DSN 环境重放。

Capture 成功不等于 fixture 可以提交；离线 replay 成功也不等于真库语义、权限、清理或运行时性能已经通过。禁止把 DSN、密码、hostname、role、临时 OID、样本行或生产标识写入 fixture。

## 2. 通用预检

在仓库根目录执行：

```bash
git status --short
go test ./internal/testdbversion -count=1
make test-matrix-lint
```

确认：

- 当前检出和目标分支正确，已有未提交修改已记录且不会被覆盖；
- DSN 只存在于 shell 环境或仓库外 `0600` 文件中；
- 数据库/schema 明确为 disposable，测试账号不能修改无关数据库；
- 已明确授权本次 DDL、ANALYZE、索引创建和删除；
- capture 输出先写入 `tests/*/workloads/results/` 或单独 worktree，不直接覆盖受审查 fixture。

## 3. MySQL Fixture

### 3.1 准备测试库

```bash
export SQL_GUNYU_MYSQL_TEST_DSN='user:***@tcp(127.0.0.1:3306)/sql_gunyu_test_capture?charset=utf8mb4&parseTime=True&loc=Local'
make mysql-init
```

`make mysql-init` 会修改数据库，只能用于 disposable schema。远程实例还需要单独确认网络目标和 DDL 授权。

### 3.2 采集到 staging 目录

```bash
CAPTURE_DIR=tests/mysql/workloads/results/capture/mysql-$(date +%Y%m%d-%H%M%S)

SQL_GUNYU_CAPTURE_MYSQL_FIXTURES=1 \
make capture-mysql-fixtures MYSQL_CAPTURE_DIR="$CAPTURE_DIR"
```

远程 disposable MySQL 必须再次显式加入：

```bash
SQL_GUNYU_CAPTURE_MYSQL_FIXTURES=1 \
make capture-mysql-fixtures \
  MYSQL_CAPTURE_DIR="$CAPTURE_DIR" \
  MYSQL_CAPTURE_FLAGS=-allow-remote-ddl
```

不要为共享、预发或生产库传入 `-allow-remote-ddl`。采集入口以 `-explain-only -allow-dml` 处理 canonical DML：DML 只进入 EXPLAIN，不执行调用方 UPDATE/DELETE。测试 harness 仍会创建、分析和删除候选索引。

### 3.3 确认版本和完整性

```bash
find "$CAPTURE_DIR/fixtures" -name '*.json' | sort | wc -l
rg -n '"mysql_version"|"database_versions"|"model_revision"' "$CAPTURE_DIR/fixtures" | head -40
rg -n -i 'password|passwd|dsn|tcp\(|@tcp|hostname|sample_rows|page_samples' "$CAPTURE_DIR"
```

canonical workload 当前要求每个 case 恰好一个 fixture。检查 `report/environment.json` 和 fixture 中规范化后的精确版本，目录名必须使用实际版本，例如 `mysql-8.0.45`，不能根据预期版本猜测。

### 3.4 审查和晋升

```bash
VERSION=8.0.45  # 替换为 capture 中的实际规范化版本
DEST=tests/mysql/workloads/fixtures/mysql-$VERSION
test ! -e "$DEST"
mkdir -p "$DEST"
cp "$CAPTURE_DIR"/fixtures/*.json "$DEST"/

env -u SQL_GUNYU_MYSQL_TEST_DSN \
make test-mysql-fixtures MYSQL_FIXTURE_VERSION="$VERSION"
```

如果是更新已有版本，不要直接覆盖后宣布通过。先在单独 worktree 生成，逐 case 比较 source version、SQL/candidate identity、metadata/statistics、before/after plan、output rows、索引使用、方向差异和模型数值，再决定是否替换。

## 4. PostgreSQL Fixture

### 4.1 当前能力边界

当前物理 replay capture 只支持 PostgreSQL 17 profile，并绑定精确版本 17.10。PostgreSQL 16 需要新增独立 profile、fixture 路径和测试入口；不能把 PG17 文件复制或改名成 PG16。

### 4.2 PG17.10 采集

在单独分支或 worktree 中执行，因为现有 capture 测试会更新受版本控制的 input 和 golden：

```bash
export SQL_GUNYU_POSTGRES_TEST_DSN='postgres://user:***@127.0.0.1:5432/sql_gunyu_test_capture?sslmode=disable'
export SQL_GUNYU_POSTGRES_EXPECT_MAJOR=17
export SQL_GUNYU_POSTGRES_EXPECT_VERSION=17.10

SQL_GUNYU_CAPTURE_POSTGRES_FIXTURES=1 \
make capture-postgresql-fixtures
```

远程 disposable PostgreSQL 还需显式设置：

```bash
export SQL_GUNYU_POSTGRES_ALLOW_REMOTE_DDL=1
```

该开关不能绕过 disposable database/schema 和受控对象名前缀检查。
capture 会在任何 DDL 之前读取 `server_version`，只有规范化后的精确版本为 `17.10` 才继续；PG17 的其他 minor 版本也必须使用独立 fixture 目录和期望，不能写进 `postgresql-17.10`。

### 4.3 连接复核、离线复核和差异审查

```bash
go test ./pkg/postgresql/cost \
  -run '^TestCanonicalPG17InternalProviderAgainstRealIndexes$' \
  -count=1 -v -timeout=10m

env -u SQL_GUNYU_POSTGRES_TEST_DSN \
make test-postgresql-fixtures POSTGRES_FIXTURE_VERSION=17.10

git diff -- \
  tests/postgresql/workloads/fixtures/postgresql-17.10/ \
  pkg/postgresql/cost/testdata/
```

必须审查 112 个 baseline、53 个候选、planner settings、profile、model revision、cost/error/status 和计划差异。缺失 case、残留对象、版本不匹配或未解释的反向样本均不能晋升。

## 5. 分层 Dynamic/Advisor/Cost/What-if 资产

当前 MySQL planbench 和 PostgreSQL physical replay 主要覆盖计划与成本校准。后续新增分层 fixture 时，应共享版本化输入，但把期望分开：

```text
<dialect>-<exact-version>/dynamic/
├── manifest.json
├── mock_tables.json
├── native_plans/
└── expected/
    ├── dynamic/
    ├── advisor/
    ├── cost/
    └── what_if/
```

Dynamic 断言规则和 query block；Advisor 断言索引形状、DDL 和安全降级；Cost 断言算子、行数、访问路径和方向；What-if 断言同一 provider/model/scope/unit 下的 baseline/candidate 状态。一个模块的更新不得机械改写其他模块期望。

## 6. 可交给其他 AI 的提示词

### 6.1 MySQL capture 执行提示词

```text
你在 /Users/ken/git/sql-gunyu 工作。先阅读根 AGENTS.md、docs/testing.md、tests/mysql/README.md 和 docs/zh-CN/developer_guide/fixture_capture_guide.md。保留 dirty worktree，不重置、不清理、不提交凭据。

目标：在我已经明确授权的 disposable MySQL schema 上采集新的版本化 replay fixture。先检查 SQL_GUNYU_MYSQL_TEST_DSN 指向的数据库名、server 精确版本和是否为本地地址；不得打印 DSN。未确认 disposable 或远程 DDL 授权时立即停止。

使用 make capture-mysql-fixtures，输出必须进入 tests/mysql/workloads/results/ 下全新的 staging 目录，不直接覆盖已提交 fixture。采集后检查 case 数量、source.mysql_version、expected.database_versions、model revision、SQL/candidate identity、脱敏字段和 replay 结果。不要机械接受 cost 或索引方向变化。最后报告实际命令、精确版本、case 数、失败 case、敏感信息扫描结果、清理结果和建议的目标目录；不要自行 promote 或 commit。
```

### 6.2 Fixture 审查和晋升提示词

```text
你在 /Users/ken/git/sql-gunyu 工作。只审查我指定的 staging fixture，不连接数据库、不读取 DSN。阅读 AGENTS.md、docs/testing.md 和 docs/zh-CN/developer_guide/fixture_capture_guide.md。

逐 case 核对 canonical manifest identity、精确数据库版本、profile、model revision、metadata/statistics、before/after plan、output rows、candidate index、索引使用和成本方向。扫描 DSN、密码、hostname、role、临时 OID、样本行和生产标识。任何缺失、重复、版本错配、无法解释的计划反转或敏感信息都必须 FAIL，不能通过改 Golden 掩盖。

只有审查通过后才把 fixture 复制到 <dialect>-<exact-version> 新目录，运行对应 make test-*-fixtures，并在无 DSN 环境再运行一次。列出每个发生语义变化的 case 和理由，不 commit。
```

### 6.3 PostgreSQL 16 profile 实现提示词

```text
你在 /Users/ken/git/sql-gunyu 工作。先阅读 AGENTS.md、docs/testing.md、tests/postgresql/README.md、docs/zh-CN/developer_guide/fixture_capture_guide.md。不要把 PostgreSQL 17 fixture 复制、改名或放宽版本检查来伪造 PostgreSQL 16 支持。

目标：为 PostgreSQL 16 新增独立的 physical replay profile 和 fixture capture/replay 入口。先只做代码和离线测试：把当前 PG17 常量和路径抽象为显式 profile 注册，保持 PG17.10 行为不变；新增 PG16 无 fixture 时的明确失败测试；确保一个输入恰好匹配一个精确版本/profile。不要连接数据库，除非我在后续消息中明确授权 disposable PG16。

完成后运行聚焦测试、go test ./pkg/postgresql/cost -count=1、git diff --check，报告仍需要真库 capture 的步骤和风险，不更新 Golden，不 commit。
```

### 6.4 分层动态 fixture 实现提示词

```text
你在 /Users/ken/git/sql-gunyu 工作。阅读 AGENTS.md、docs/testing.md 和 docs/zh-CN/developer_guide/fixture_capture_guide.md。保留所有现有修改。

目标：实现“共享版本化输入，Dynamic/Advisor/Cost/What-if 独立期望”的离线 fixture loader 和测试入口。先为 manifest、mock metadata、native plan identity 和四种 expected 模块定义最小版本化 schema及校验；缺目录、重复 case、范围重叠、版本/profile/model 不匹配必须失败。使用小型手写 fixture 做单元测试，不连接数据库、不生成真实 fixture、不改变现有 Golden。

每个模块提供独立 go test/Make 入口；Dynamic 断言规则和 query block，Advisor 断言索引形状和安全降级，Cost 断言计划/行数/方向，What-if 断言 provider/model/scope/unit 和状态。最后运行聚焦测试、go test ./...、git diff --check，列出尚未 capture 的数据库版本，不 commit。
```
