# MySQL 测试套件说明


## 永久代价评定契约 (Cost Qualification Contracts)

运行 `make test-mysql-cost-contracts` 可执行离线评定契约与维护的阶段测试清单。这包含了不带 integration 标签的 sqlmock 测量回归。`make test-mysql-cost` 与 `make test-mysql-offline` 也包含这些检查；后者仍会运行未变更的录制 fixture 回放门禁。

13 个 `cost.design.*` 子测试校验的是设计定义，而非真实服务器的采用情况或运行时改善。真实原生执行计划检查、校验和、ABBA 测量与清理工作保留在需显式授权、带标签的测试框架中。私有历史回放不是默认的离线 fixture 来源。维护的测试清单文件为 `mysqlplanbench/testdata/stage-test-inventory.json`，其保护机制会检查源声明与离线/实时执行边界。当维护的来源新增测试或基准时，需添加相应条目。对于新声明，请将其当前来源与测试名称作为其原始标识。

本目录包含所有依赖 MySQL 或 MySQL 采集结果的测试资源。常规 Go 单元测试仍保存在各自的实现包旁，因此 `go test ./...` 默认可在离线环境下运行。

```text
tests/mysql/
├── audit_integration_test.go   # MySQL 审计集成测试
├── bootstrap/init.sql          # 可丢弃测试库结构初始化脚本
├── cmd/live_acceptance/        # 经显式授权的实库框架与离线安全测试
└── workloads/
    ├── canonical.yaml          # 跨测试层共享的版本化 SQL 基准用例（51 个用例）
    ├── fixtures/               # 脱敏 MySQL 参考数据与离线回放数据
    └── results/                # 本地生成制品（不提交到版本库）
```

## 统一测试入口

使用仓库根目录的 Makefile 作为标准本地测试入口：

```bash
make ci-fast        # 快速离线检查：vet, go test ./..., fixture 回放, diff 检查
make ci             # 完整离线 PR 检查：ci-fast 加上 race 竞态检测
make test-golden    # GlobalCost 计划与公共 what_if 快照测试
make test-fixtures  # 在无 MySQL 环境下回放已提交的 MySQL 8.0.45 fixtures
make test-race      # 面向 MySQL 与 PostgreSQL 包的竞态检测
make benchmark-mysql # 解析器与共享缓存分配/耗时基准测试
```

默认 CI 流水线仅运行离线回归与竞态检测。由于真实 MySQL 验证可能会创建/删除表或索引，因此仍保持为手动显式启用（opt-in）。

## 声明式验收与分组测试资产

测试资产整合已完成；产品验收不一定全部通过。既有失败用例保持启用状态，不阻碍维护统一测试体系。

```sh
make test-mysql-static
make test-mysql-dynamic
make test-mysql-analyze
make test-mysql-fixture-lint
make test-matrix-lint
make test-mysql-analyze CASE=matrix.candidate
make test-mysql-offline
```

483 个场景分散存储在 19 个分类文件中，而非一案一文件：

- `testdata/scenarios/static/`：规则族与已审阅的消息用例。
- `testdata/scenarios/dynamic/metadata.json`：40 个元数据规则场景。
- `testdata/scenarios/shared/`：由 Dynamic 与 Analyze 共享的元数据、请求选项、故障注入、关系、候选、安全性及证据。
- `testdata/scenarios/live/{rules,indexes}.json`：90 个实库规则契约与 52 个实库索引契约。这些属于资产，不参与离线验收运行。

每个文件格式均为 `{"schema_version":1,"cases":[...]}`。将完整的用例对象添加到归属分类中，并保留稳定的语义 ID。新增用例通常无需编写 Go 代码。目录/统计信息/变体文件依然是可单独复用的具名输入。加载器在应用字面 `CASE` ID 前缀前会校验每个分组和成员。空分组、重复 ID、无效的未选定用例、缺失资产以及零匹配均会导致失败。所选用例的所有具名运行均会执行。

`make test-matrix-lint` 用于验证当前 case/run/assertion 归属与规则注册表覆盖，包括拒绝新出现未跟踪的规则。它不读取历史迁移台账。`make test-mysql-fixture-lint` 会额外运行加载器与断言拒绝测试。

共有 341 个离线场景：271 个 Static、61 个 Dynamic 和 42 个 Analyze 运行（部分场景供给多个套件）。保留了全部原始的 1,065 个离线断言，并新增了 34 个断言（共计 1,099 个）。142 个实库契约没有离线预期，绝不会通过合成的 `live_evidence_required` 错误转为通过。Fixture lint 与发布适配器测试检查的是归属与投影，而非真实服务器行为。在离线套件中选择 `CASE=dynamic.live.` 会因零匹配而报错。

旧的静态运行器与内嵌动态表已删除。保留的历史动态程序会加载相同的分组实库资产，但不是验收判据来源。已移除无条件成功文本，失败/缺口记录与未验证的清理会返回非零退出码，且结果明确声明未建立发布合格性。严禁将其作为离线验收执行。其实库操作需要单独的授权与安全审查。PostgreSQL 相关工具链不受影响。

聚合测试会拒绝非空的 CASE，即使较早阶段失败也会尝试执行每个离线阶段，并在任何阶段失败时返回非零。它运行成本契约、所属 MySQL 包、fixture lint/运行器、实库资产/安全单元测试以及未变更的录制回放。它绝不会执行发布 main 程序。

抽样统计跟踪补充了共享合成分布、双行边界、既有索引变体，以及针对合成 MySQL 8.0.45/8.4.0 协议输入的正向推荐。可通过 `make test-mysql-analyze CASE=statistics.sampled` 或其 Dynamic 对等命令运行。这些用例通过真实采集器读取原始数据行；不会人为注入 NDV、直方图、优化器决策或报告。在当前报告契约下，公共统计信息保持为 PARTIAL。完整的证据矩阵、录制版本覆盖与更广泛的推荐组合仍作为后续跟进项。

历史实库程序现位于 `cmd/live_acceptance/`，与其他 MySQL 测试基础设施并列。其仓库根目录执行命令为 `go run ./tests/mysql/cmd/live_acceptance`；请仅在单独完成实库数据库授权与安全审查后执行。离线聚合测试仅运行该包的单元测试，不运行其 `main` 函数。历史报告与迁移来源标识保留原始路径。使用旧命令路径的外部脚本必须同步更新。

历史实库程序不再读取个人配置或重定向 DSN。它要求显式 DSN 指定专用的 fixture 数据库、`SQL_GUNYU_MYSQL_LIVE_AUTHORIZED=true`，以及由 `SQL_GUNYU_MYSQL_LIVE_OUTPUT` 命名的全新目录。远程 DDL 仍需单独授权。它在初始化前会核验实库契约的精确 MySQL 8.0.46 版本。保留数据集会导致清理未验证且用例门禁非零；显式指定 `SQL_GUNYU_FINAL_CLEANUP=true` 会校验 DROP 及残留对象审计。这些防线并不构成运行授权或建立完整的变更/校验和安全性；在对真实服务器进行任何操作前，请审阅该历史框架。

### 覆盖范围边界

剩余覆盖范围包括各规则语言、边界、禁用状态、版本及结构化目标维度；更广泛的数据分布与条件/联合/表达式统计；以及多表推荐组合。有界的采样用例与合成协议版本不能证明对服务器的完全支持。在授权实库执行前，请检查提前失败清理、推荐 DDL 校验、原生 EXPLAIN 报错、NULL/顺序安全校验和与 ABBA 耗时测量。

### 录制回放预期

Agent 验收会复用初始化时观测到的服务器版本。34 个在线连接 Analyze 运行的 I/O 等价性均排除了旧的每次请求执行的 `SELECT VERSION()`；传统 EXPLAIN 仍计入在内。纯动态路径仍会查询自身版本。这些属于精确的查询次数契约，而非放宽的边界；预检和失败会话次数保持不变。

运行 `make test-mysql-fixtures` 可在禁用更新的情况下回放 51 个 MySQL 8.0.45 用例。通过测试意味着内部模型符合已审阅的预期，并不代表每个原生成本方向都一致或运行时一定改善。

已审阅的模型预期为非覆盖基线扫描保留了整行谓词依赖、无冗余排序的逆向驱动表顺序、独立的 DML 读写成本，以及直方图空隙输出行数估算。HAVING 别名解析为 SELECT 表达式依赖而非物理列。分区用例的低 NDV 回退属于模型行为，非测得的条件基数。独立的录制回放回归用于校验这些语义；录制原生输入、不匹配输出与容差仍属于独立约束。

## 环境变量

通用 MySQL 集成测试使用：

```bash
export SQL_GUNYU_MYSQL_TEST_DSN='user:***@tcp(127.0.0.1:3306)/test_gunyu?charset=utf8mb4&parseTime=True&loc=Local'
```

Shadow 后端使用独立的变量，因其会临时创建并删除不可见索引（Invisible Index）：

```bash
export SQL_GUNYU_MYSQL_SHADOW_DSN='user:***@tcp(127.0.0.1:3306)/test_gunyu_shadow?charset=utf8mb4&parseTime=True&loc=Local'
```

所有可执行 DDL 或 DML 的 MySQL 辅助工具均要求显式指定数据库名，且其名称必须包含可丢弃标记词，如 `test`、`shadow`、`scratch`、`sandbox`、`bench` 或 `tmp`。默认接受本地环回（Loopback）与 Unix-socket 目标。远程可丢弃目标默认会被拒绝，除非经过显式授权：

```bash
export SQL_GUNYU_MYSQL_ALLOW_REMOTE_DDL=true
```

该开关不会放宽对可丢弃库名的校验。切勿对共享库、预发环境或生产数据库设置该变量。

## 审计集成测试

初始化脚本包含 `DROP TABLE`，因此只能在专用的可丢弃测试库中运行：

```bash
make mysql-init
make test-mysql         # 单次连接审计冒烟测试
make test-mysql-matrix  # 全量审计与成本校准矩阵
```

仅在首次运行或需要重建 fixture 时才需执行初始化。测试仅会检查 fixture 是否就绪，不会自动重建数据。

审计集成文件与代价模型真实库校准使用 `mysql_integration` 构建标签，并在日常 `go test ./...` 中被排除。AST 静态审计与语言选择用例保存在 `pkg/mysql` 中并可离线运行。`make test-mysql` 是最小化的连接契约；仅在需要全量实库校准时才运行 `make test-mysql-matrix`。

Shadow 不可见索引后端需单独运行，因其需要独立库并会创建临时不可见索引：

```bash
make test-shadow
```

## 实时索引设计评定 (Live Index Design Qualification)

`TestIndexDesignQualification` 与 `TestRecordedDesignReplay` 保存在 `tests/mysql/mysqlplanbench` 中，位于 `-tags mysql_integration` 之后。在本地环回 MySQL 8.0 实例上创建空的 `sql_gunyu_phase3d_test` 库后，使用专用 Make 目标运行：

必需环境变量：

- `SQL_GUNYU_MYSQL_TEST_DSN`：指向专用空 `sql_gunyu_phase3d_test` 库的环回 MySQL DSN（执行前为 0 张表）
- `SQL_GUNYU_PHASE3D_MUTATE=1`：对 `sql_gunyu_phase3d_test` 内临时表/索引 DDL 和 DML 的显式授权
- `SQL_GUNYU_PHASE3D_VERSION`：与 `SELECT VERSION()` 匹配的精确授权 MySQL `8.0.x` 补丁版本（例如 `8.0.45`）

可选环境变量：

- `SQL_GUNYU_PHASE3D_OUTPUT`：用于录制评定证据的全新（不存在的）JSON 文件路径；与 `make test-mysql-qualification` 搭配设置时，`TestRecordedDesignReplay` 会在随后自动针对该文件运行
- `SQL_GUNYU_PHASE3D_RUNTIME=1`：启用 ABBA 读写耗时测量，并在 MySQL 8.0 采用导致延迟回退的非覆盖索引时用于仲裁原生/内部索引使用分歧（例如 MySQL 8.0.45 上的 `join_branch_b`、`union_sku` 和 `union_both`，其中未经校准的 `LIKE`/范围启发式低估了外连接行数，而内部模型通过采样选择性规避了回退索引；若无 `SQL_GUNYU_PHASE3D_RUNTIME=1`，不匹配项将保持硬性失败）
- `SQL_GUNYU_PHASE3D_REPLAY`：用于独立 `TestRecordedDesignReplay` 验证的既有评定 JSON 路径

```bash
SQL_GUNYU_MYSQL_TEST_DSN='user:***@tcp(127.0.0.1:13306)/sql_gunyu_phase3d_test?charset=utf8mb4&parseTime=True&loc=Local' \
SQL_GUNYU_PHASE3D_MUTATE=1 \
SQL_GUNYU_PHASE3D_VERSION=8.0.45 \
SQL_GUNYU_PHASE3D_RUNTIME=1 \
SQL_GUNYU_PHASE3D_OUTPUT=/tmp/phase3d-report.json \
make test-mysql-qualification
```

仅针对先前录制的报告运行离线证据回放：

```bash
SQL_GUNYU_PHASE3D_REPLAY=/tmp/phase3d-report.json \
go test -tags mysql_integration ./tests/mysql/mysqlplanbench -run '^TestRecordedDesignReplay$' -count=1 -v
```

## 标准 SQL 基准负载 (Canonical SQL Workload)

`workloads/canonical.yaml` 是由解析器、审计测试、成本模型、EXPLAIN 对比与真实数据库基准共享的版本化 SQL 基准用例库。每个用例具有稳定 ID 并声明了标题、标签、基表与候选索引。特定测试层的问题、计划树、代价或 MySQL 结果仍由各层的 expectation、golden 或 fixture 数据按用例 ID 索引，避免将不同层的断言耦合进单个文件。

负载 ID 是稳定的 fixture 键。保留既有前缀以保持兼容性：`GC-S` 单表/选择性用例、`GC-J` 连接用例、`GC-Q` 子查询用例、`GC-O` 排序用例、`GC-W` 写入/类似窗口函数的历史用例，以及 `GCX-*` 扩展覆盖用例（如 CTE、DML、NULL、分区、谓词、集合操作符及窗口函数用例）。

针对非法 SQL、位置信息、正负向规则用例及不安全或无界 DML 的精确单元测试应保留在相应的实现包中。标准负载仅保留具有代表性的、纯 EXPLAIN 的 DML 以及提供跨层覆盖的 NULL/外连接边界。切勿单纯为了复用负载而降低断言精度。

## GlobalCost

默认开发回归无需 MySQL：

```bash
make test-golden
make test-fixtures
```

当需要重新采集 MySQL 参考数据时，请使用可丢弃的测试库并显式运行基准测试。标准负载查询的是专用的 `gc_users`、`gc_orders`、`gc_logs` 和 `gc_events` 样例表（无二级索引）；`make test-mysql-live` 会自动传递 `-prepare-local-from <schema>`（除非已在 `MYSQL_LIVE_PLANBENCH_FLAGS` 中设置了 `-prepare-local-from` 或 `-no-ddl`），而独立的 `mysqlplanbench` / `make test-mysql-planbench-live` 运行应在首次运行时传递 `-prepare-local-from <source_schema>`（例如执行 `make mysql-init` 后的 `test_gunyu`）进行初始化，并在包含标准 DML 用例时传递 `-explain-only -allow-dml`：

```bash
go run ./tests/mysql/mysqlplanbench \
  -prepare-local-from test_gunyu \
  -cases tests/mysql/workloads/canonical.yaml \
  -output tests/mysql/workloads/results/<run-id> \
  -explain-only -allow-dml
```

关于测试范围与 fixture 约束的更多信息，请查阅 [`fixtures/README.md`](./workloads/fixtures/README.md)。
