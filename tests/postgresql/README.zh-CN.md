# PostgreSQL 集成与 Fixture 工作流


标准负载、索引推荐测试、原生计划快照与 HypoPG 覆盖范围在 [`docs/zh-CN/postgresql/postgresql_test_plan.md`](../../docs/zh-CN/postgresql/postgresql_test_plan.md) 中有详细说明。

PostgreSQL 集成测试为手动显式启用（opt-in），且必须指向专用的可丢弃数据库。在调用的 Shell 环境中设置 `SQL_GUNYU_POSTGRES_TEST_DSN`；严禁在代码中提交或打印其内容。每个具有变更操作的测试/工具都会创建一个具名的可丢弃模式（schema），并使用 `t.Cleanup` 或等效的延迟机制将其清理。
在运行针对固定主版本的任务时，将 `SQL_GUNYU_POSTGRES_EXPECT_MAJOR` 设置为 `16` 或 `17`；若该版本与服务器不一致，在线测试将直接报错。
纯连接测试使用 `postgresql_integration` 构建标签，在日常 `go test ./...` 中被排除。`make test-postgresql` 仅运行只读元数据目录与原生 EXPLAIN 冒烟测试。`make test-postgresql-matrix` 会运行跨版本的完整在线套件，并在最后执行独立的目录审计，若存在任何残留的 `sql_gunyu_*` schema 或 `idx_pg_*` 索引则宣告失败。

变更性测试默认接受环回（Loopback）与 Unix-socket DSN。远程目标默认会被拒绝，除非通过 `SQL_GUNYU_POSTGRES_ALLOW_REMOTE_DDL=1` 显式授权；该开关仅可用于明确可丢弃的远程测试库。具有变更操作的测试框架还要求明确指定数据库名和 `sql_gunyu_*` 模式名。

与 MySQL 测试结构一致，可复用的 Go 辅助函数存放在 `internal/postgresqltestenv` 与 `internal/postgresqltestworkload` 下。`tests/postgresql/workloads` 仅包含标准清单与已审阅、版本化的 fixture 数据；跨模块的 PostgreSQL 集成测试直接保存在 `tests/postgresql` 根目录下。

标准清单、安全辅助函数与批量加载器结构契约均可在离线环境下运行：

```bash
go test ./internal/postgresqltestworkload ./internal/postgresqltestenv \
  ./tests/postgresql/bulkload -count=1
```

优化器套件执行全部 49 个 `PG-IDX-*` 推荐用例。标准负载包含 112 个 SQL 用例，其中包括 45 个 PostgreSQL 专属语法用例。`make test-postgresql-fixtures` 会校验录制的 PG17.10 fixture 中的版本、清单和原生执行计划证据。

`TestCanonicalPostgreSQLSyntaxPlansOnRealServer` 会在已配置的主版本上对 45 个语法用例执行 EXPLAIN。环境初始化使用事务和回滚。目录审计会确认清理结果。

## SQL 多样性与完整 MySQL 来源清单

PostgreSQL 测试文件与顶层测试函数名称描述了被测试的行为，不带 `migration` 或 `MySQLMigration` 前缀。解析器、目录、EXPLAIN、诊断、Agent 生命周期、报告与 HypoPG 测试与其所属的包并列存放。混合 Agent 测试按目录证据、计划证据、预检、语言、请求与报告行为进行了拆分。原始用例 ID 保持完好。`source_coverage/` 目录保存源到测试证据的映射；它不是独立的测试层，也不是数据库迁移目录。`test-postgresql-source-coverage` Make 目标用于校验该清单及其生效的 HypoPG 范围。实验性模型测试在 `dev/pg_cost_model` 分支上维护。

来源覆盖清单涵盖了全部 483 个 MySQL 场景 ID、全部 51 个 MySQL 标准负载 ID，以及 `pkg/mysql` 和 `tests/mysql` 下除 `tests/mysql/workloads/results` 归档外的所有顶层 Go 测试。每个新增的源测试都需要一个已审阅的条目，并说明任何未弥合的缺口或范围边界。`tests/postgresql/source_coverage/*.json` 中的每个条目均记录了其源标识、处置方式、PostgreSQL 证据以及该证据建立的断言。`capability_gap`（能力缺口）保持开启并与已覆盖用例分别统计。`out_of_scope`（超出范围）记录了经审阅的内部优化器成本、优化缓存或负载设计边界。部分的 PostgreSQL 证据仍可关联到这些源条目。清单门禁会在出现缺失或重复源、无法识别的分类、缺失理由或无效证据时判定失败。PostgreSQL what-if 行为具有独立的 HypoPG 回归断言。

已审阅的 SQL 语料库包含 267 个适配的静态场景、49 个标准 SELECT 以及早期的 24 个语义反例。静态场景现在同时通过优化器和公共 Agent 运行，并在存在对等规则的情况下提供精确的诊断计数、查询块归属、物理关系出现次数、EN/ZH 消息、稳定输出且不包含可执行建议。MySQL 专属语法与诊断行为在台账中均有明确理由。独立的语料库保留了既有的 112 用例 PostgreSQL 标准负载和版本化原生计划输入。

SELECT 集成框架使用 66 条合成行填充了 10 张表，涵盖三个事件分区、可为空键、JSON 和存储生成列。它验证精确的初始行数与目录属性，运行 ANALYZE，然后将完整的 SELECT 输出与独立的数据行验证基准（oracle）进行比对。73 个 SELECT/EXPLAIN 用例与事件目录契约于 2026 年 11 月 10 日在 PostgreSQL 16.3 上通过。第二个测试框架适配了 142 个 MySQL 实库场景中的 138 个（其余 4 个使用 MySQL FORCE INDEX），填充了自身的电商关系，并验证了原生 SQL 与审阅后索引前/后结果的等价性。这 138 个用例在同一服务器上全部通过。两个框架均未将空的正向查询或原生成本下降作为运行时改善的证明。

第三个语料库保留了来自 MySQL 真实统计信息集成测试的全部 43 个 SQL 子用例，包括精确的源 SQL 与索引列。它填充了 3,760 条确定性数据行，包括 NULL、重复投影、HAVING 边界与排序并列。独立的 Go 判据在每个审阅索引前后验证完整结果。这 43 个用例在较早的测试中均通过了 PostgreSQL 16.3。这 43 个 SQL 子用例在 `source_coverage/sql_cases/` 下跟踪。父级 MySQL 测试对内部模型的数值校准超出了 HypoPG 范围。

这些测试框架需要显式可丢弃的数据库。其模式在初始化前必须不存在。环境准备与审阅的索引 DDL 保持在事务内部；清理失败会导致测试报错，并通过独立连接审计模式是否完全移除。

```bash
# 离线 PostgreSQL 行为测试与来源覆盖范围校验
make test-postgresql-source-coverage

# 早期聚焦的 24 用例回归套件
make test-postgresql-diversity

# 预先设置可丢弃 DSN 和实际预期主版本（16 或 17）
make test-postgresql-source-coverage-live
```

Docker 官方镜像目标定义如下：

| 配置档案 | 补丁证据 | 镜像 |
|---|---|---|
| `postgresql/16/v1` | PostgreSQL 16.14 | `postgres:16-bookworm@sha256:92620daddcd947f8d5ab5ba66e848702fe443d87fed30c4cea8e389fd78dfc55` |
| `postgresql/17/v1` | PostgreSQL 17.10 | `postgres:17-bookworm@sha256:4f736ae292687621d4dbe0d499ffd024a36bd2ee7d8ca6f2ccd4c800f047b394` |

## 运行测试

启动专用的 PostgreSQL 16 或 17 实例并导出 DSN 环境变量后：

```bash
make test-postgresql         # 只读目录与 EXPLAIN 冒烟测试
make test-postgresql-matrix  # 在线原生 SQL 与诊断矩阵
```

将 `SQL_GUNYU_POSTGRES_EXPECT_MAJOR` 设置为预期主版本。冒烟目标会检查连接、版本、目录标识以及原生 EXPLAIN。矩阵测试会额外补充 Agent 集成、原生语法与 SQL 多样性测试，以及独立的残留对象审计。

默认在线路径不使用 HypoPG。运行其专项套件：

```bash
make test-postgresql-no-hypopg
```

这可以验证默认和显式的 `HypoPGDisabled` 配置会跳过 what-if，但仍保留诊断、目录快照、原生计划与咨询索引候选。它还会检查分析是否未创建任何物理索引。运行 `make test-postgresql-whatif` 进行离线 HypoPG 覆盖测试，在安装并启用了扩展的可丢弃数据库上运行 `make test-postgresql-hypopg`。

若需重建已审阅的大型标准模式，请使用独立带保护的破坏性加载器。它会创建类型正确的 PostgreSQL 列、常规表与 UNLOGGED 表、范围分区、identity 表以及环回 `postgres_fdw` 外部表：

```bash
SQL_GUNYU_POSTGRES_REBUILD_BULK=1 \
go run ./tests/postgresql/bulkload -major 17 -schema sql_gunyu_bulk
```

在安装且可调用 HypoPG 的显式可丢弃数据库上运行严格的 HypoPG 验收目标：

```bash
SQL_GUNYU_POSTGRES_EXPECT_MAJOR=16 make test-postgresql-hypopg
# 针对独立的 PostgreSQL 17 目标，设置其 DSN 与预期主版本后运行：
SQL_GUNYU_POSTGRES_EXPECT_MAJOR=17 make test-postgresql-hypopg
```

`make test-postgresql-hypopg-missing` 用于在未安装扩展的可丢弃数据库上验证。它检查强类型 Required 报错以及在保留原生计划与候选时的 Preferred 优雅降级。
