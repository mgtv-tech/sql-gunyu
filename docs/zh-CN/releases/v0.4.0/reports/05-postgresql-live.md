# 05 - PostgreSQL 实库矩阵与 HypoPG 严格门禁测试报告（PG 16 & PG 17）

> 返回总报告：[TEST_REPORT.md](../TEST_REPORT.md)

## 基本信息

| 字段 | 内容 |
| --- | --- |
| 当前状态 | `PASS` |
| 执行时间 | 2026-11-26 17:34–17:36 PST |
| Git Commit | `41838e6`（含实测工作区改动） |
| PG 16 精确版本 & HypoPG 版本 | 固定镜像 `16.14 (Debian 16.14-1.pgdg12+1)` + HypoPG `1.4.5`（`1.4.5-1.pgdg12+1`）；浮动补丁 `16.16 (Debian 16.16-1.pgdg12+1)` |
| PG 17 精确版本 & HypoPG 版本 | 固定镜像 `17.10 (Debian 17.10-1.pgdg12+1)` + HypoPG `1.4.5`（`1.4.5-1.pgdg12+1`）；浮动补丁 `17.12 (Debian 17.12-1.pgdg12+1)` |
| 目标环境类型 | 本地 Docker（`24.0.2`，`darwin/arm64`，Go `go1.25.10`）独立可丢弃容器，仅绑定 `127.0.0.1` 随机端口，测试后全部销毁 |

## 前置安全与授权确认

> **强制要求**：
> - [x] 已获得用户明确授权；
> - [x] PG 16 与 PG 17 分别在独立可丢弃实例上执行，且显式设置 `SQL_GUNYU_POSTGRES_EXPECT_MAJOR=16|17`；
> - [x] 确认未安装 HypoPG 与已安装 HypoPG 两阶段均独立验证；
> - [x] 报告与日志中不含真实 DSN 或凭据（所有容器均已 `docker rm -f` 销毁）。

## 测试目标与验收标准

- **无 HypoPG 阶段**（PG 16 & PG 17 各自执行）：
  - `make test-postgresql-matrix`（只读目录、原生 EXPLAIN、45 条 PG 语法、SQL 多样性实库语义、零残留审计）全部通过。
  - `make test-postgresql-hypopg-missing`（缺少扩展时优雅降级）通过且 **0 Skip**。
- **启用 HypoPG 阶段**（PG 16 & PG 17 各自执行）：
  - `make test-postgresql-source-coverage-live`（包含 `make test-postgresql-hypopg`、5 项实库语义与清理失败测试、3 项连接流水线测试、1 项托管对象零残留审计）全部通过且 **0 Skip**（`run_required_postgresql_tests` 严格拒绝子测试 skip）。
  - 验证同会话隔离、单索引与组合索引归因、候选预算、部分失败与 savepoint 恢复、请求超时/取消/锁等待边界、受限角色权限边界。
- **浮动补丁 Smoke**：确认最新 `postgres:16-bookworm` / `postgres:17-bookworm` 补丁无破坏性漂移。

## 标准执行命令

```bash
# 对 PG 16（16.14）和 PG 17（17.10）固定镜像容器分别执行：
export SQL_GUNYU_POSTGRES_TEST_DSN='host=127.0.0.1 port=<ephemeral> user=postgres dbname=postgres sslmode=disable'
export SQL_GUNYU_POSTGRES_EXPECT_MAJOR=16 # 或 17

# 阶段 A：未安装 hypopg 扩展时
make test-postgresql-matrix
make test-postgresql-hypopg-missing

# 安装匹配固定镜像的 hypopg 扩展：
# apt-mark hold postgresql-$MAJOR && apt-get install -y --no-install-recommends postgresql-$MAJOR-hypopg=1.4.5-1.pgdg12+1
# psql -U postgres -d postgres -c 'CREATE EXTENSION IF NOT EXISTS hypopg;'

# 阶段 B：已安装 hypopg 扩展时（自动开启 SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1）
make test-postgresql-source-coverage-live

# 阶段 C：浮动补丁镜像（postgres:16-bookworm -> 16.16，postgres:17-bookworm -> 17.12）
make test-postgresql-smoke
```

## 执行结果汇总

### PostgreSQL 16

| 阶段 / 套件 | 命令 | 状态 | 必须通过数 / 实际通过 / Skip | 耗时 | 备注 |
| --- | --- | --- | --- | --- | --- |
| 连接矩阵（无 HypoPG，`16.14`） | `make test-postgresql-matrix` | `PASS` | 6 顶层 + 122 子测试 / 全部通过 / `0` Skip | `8.25s` | 含 45 条 PG 语法、SQL 多样性与零残留审计 |
| 缺失 HypoPG 降级（`16.14`） | `make test-postgresql-hypopg-missing` | `PASS` | 1 顶层 + 2 子测试 / 全部通过 / `0` Skip | `1.32s` | `required` & `preferred` 均通过 |
| HypoPG 严格门禁 + 实库覆盖与零残留（`16.14` + HypoPG `1.4.5`） | `make test-postgresql-source-coverage-live`（含 `test-postgresql-hypopg`） | `PASS` | 16 顶层 + 314 子测试 / 全部通过 / `0` Skip | `21.14s` | 含 7 项 HypoPG + 5 项实库语义/清理 + 3 项连接流水线 + 1 项零残留 |
| 浮动补丁 Smoke（`16.16`） | `make test-postgresql-smoke` | `PASS` | 2 顶层 + 0 子测试 / 全部通过 / `0` Skip | `1.24s` | 只读目录与原生 EXPLAIN Smoke 通过 |

### PostgreSQL 17

| 阶段 / 套件 | 命令 | 状态 | 必须通过数 / 实际通过 / Skip | 耗时 | 备注 |
| --- | --- | --- | --- | --- | --- |
| 连接矩阵（无 HypoPG，`17.10`） | `make test-postgresql-matrix` | `PASS` | 6 顶层 + 122 子测试 / 全部通过 / `0` Skip | `4.64s` | 含 45 条 PG 语法、SQL 多样性与零残留审计 |
| 缺失 HypoPG 降级（`17.10`） | `make test-postgresql-hypopg-missing` | `PASS` | 1 顶层 + 2 子测试 / 全部通过 / `0` Skip | `1.35s` | `required` & `preferred` 均通过 |
| HypoPG 严格门禁 + 实库覆盖与零残留（`17.10` + HypoPG `1.4.5`） | `make test-postgresql-source-coverage-live`（含 `test-postgresql-hypopg`） | `PASS` | 16 顶层 + 314 子测试 / 全部通过 / `0` Skip | `18.61s` | 含 7 项 HypoPG + 5 项实库语义/清理 + 3 项连接流水线 + 1 项零残留 |
| 浮动补丁 Smoke（`17.12`） | `make test-postgresql-smoke` | `PASS` | 2 顶层 + 0 子测试 / 全部通过 / `0` Skip | `0.96s` | 只读目录与原生 EXPLAIN Smoke 通过 |

## 详细证据与异常分析

- **PG16 vs PG17 行为差异观察**：
  - 固定镜像 `16.14` / `17.10` 均通过矩阵、降级、HypoPG 严格门禁与实库语义测试。浮动镜像 `16.16` / `17.12` 均通过只读目录与原生 EXPLAIN Smoke。各自已执行的套件均为 0 失败、0 Skip。
- **受限角色权限与锁等待超时边界结果**：
  - `TestAgentHypoPGRequestBoundaries`、`TestAgentHypoPGRequiredOnRealServer`、`TestAgentHypoPGComplexIndexCandidates`、`TestAgentHypoPGPredicateAttribution`、`TestAgentHypoPGIndexCandidateAttribution`、`TestAgentHypoPGIndexAlternativesAndBudget` 在 PG 16.14 与 PG 17.10 上全部通过（0 Skip）。
- **零残留审计结果（`SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1`）**：
  - `TestPostgreSQLManagedObjectsAreFullyCleaned` 在 Stage A（无 HypoPG）与 Stage B（含 HypoPG）结束后于 PG 16.14 和 PG 17.10 均通过（各阶段单独核验），确认无残留 `sql_gunyu_*` schema、临时角色或 `idx_pg_*` 索引。
  - 所有 6 个临时 Docker 容器（含两次重新创建的固定版本实例）在测试完成后已全部删除，`docker ps` 确认无残留测试容器。
- **CI 环境依赖风险提示（非产品缺陷）**：
  - 首次安装时，签名仓库元数据的时间领先容器时钟，APT 拒绝更新。重新创建实例后执行 `apt-get -o Acquire::Max-FutureTime=172800 update`，保留签名校验并固定安装 `1.4.5-1.pgdg12+1`，两个版本均完成验证。

```text
PG16 (16.14 + HypoPG 1.4.5):
  matrix: 6 top / 122 subtests PASS, 0 skip (8.25s)
  hypopg-missing: 1 top / 2 subtests PASS, 0 skip (1.32s)
  source-coverage-live: 16 top / 314 subtests PASS, 0 skip (21.14s)
  floating smoke (16.16): 2 top PASS, 0 skip (1.24s)

PG17 (17.10 + HypoPG 1.4.5):
  matrix: 6 top / 122 subtests PASS, 0 skip (4.64s)
  hypopg-missing: 1 top / 2 subtests PASS, 0 skip (1.35s)
  source-coverage-live: 16 top / 314 subtests PASS, 0 skip (18.61s)
  floating smoke (17.12): 2 top PASS, 0 skip (0.96s)
```

## 结论与回填摘要

- **本项结论**：`PASS`
- **需同步至主报告的要点**：
  - PG 16（`16.14` 固定 + `16.16` 浮动）与 PG 17（`17.10` 固定 + `17.12` 浮动）实库矩阵、无 HypoPG 降级、HypoPG `1.4.5` 严格门禁、实库语义 Checksum 与零残留审计全部通过，全程 **0 失败、0 Skip**。
  - 需关注 CI 固定镜像的软件包版本及 APT 发布元数据时钟偏差（见上文）。
