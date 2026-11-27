# SQL GunYu v0.4.0 发布测试报告

> 各项测试的执行结果与证据见对应子报告。

---

## 一、发布与测试环境基线

### 1.1 版本与变更范围

| 字段 | 内容 |
| --- | --- |
| 目标版本 | `v0.4.0` |
| 发布 Commit | `41838e6`（含工作区公开文档及契约测试） |
| 对比基线版本 | `v0.3.1` |
| 测试周期 | 2026-11-26 |

**本次发布核心变更面（相对 `v0.3.1`）**：
- **公共分析契约与报告**：统一 v2 报告结构、Go 中的五级 Severity（0–4）及其 JSON 字符串标签、诊断策略、增强证据保留型百分比/倍数国际化格式化。
- **MySQL 引擎**：引入懒加载与分阶段 Agent 生命周期、全查询优化器（whole-query optimizer）重构、Top-N 排序/有序嵌套 `EXISTS`/Semi-join Materialization/FirstMatch/分组与前缀采样成本建模、索引推荐测试矩阵与资格校验。
- **PostgreSQL 引擎**：分阶段 Agent 生命周期、基于 HypoPG 的原生 What-If 评估流水线、组合索引与部分失败恢复、MySQL 源码覆盖账本（`source_coverage`）与实库语料验证。
- **缓存与基础设施**：抽取通用有界 LRU 缓存、统一 Agent 缓存生命周期、快照指纹与 flight 并发去重。
- **工程交付与稳定性**：MySQL Soak 长稳压测套件（`tests/soak/mysql`）、Docker MySQL 端到端 Demo（`examples/docker_mysql`）。

### 1.2 工具链与构建环境

| 项目 | 要求 / 实测值 | 说明 |
| --- | --- | --- |
| Go 版本 | 本机 `go1.25.10` | 07 长稳及 08 的 12 并发窗口使用 `go1.24.13`，08 的 1、5 并发窗口使用 `go1.25.10`，10 的容器构建使用 `go1.22.12` |
| 操作系统 / 架构 | 本机 Darwin arm64 (macOS) | 07、08 的压测和 10 的 Demo 镜像使用 Linux ARM64 |
| MySQL 构建形态 | `CGO_ENABLED=0`（纯 Go） | 零 CGO 编译与核心测试通过 |
| PostgreSQL 构建形态 | `CGO_ENABLED=1`（gcc/clang） | `libpg_query` 原生解析器依赖 |

### 1.3 支持数据库版本矩阵

> 遵循 [docs/testing.md](../../../testing.md) 要求：公开声明的支持范围必须与自动化测试证据一致；未连实库验证的版本必须在“未执行项”中透明说明。

| 方言 | 文档声明支持范围 | 本次实测精确版本 | 覆盖形态（离线 / 实库 / Shadow / HypoPG） | 状态 |
| --- | --- | --- | --- | --- |
| MySQL 5.7 | 最低支持版本 | `5.7.44`（Docker 实测） | 初始化、Smoke 和 Matrix 通过，含 CTE 静态回退。Matrix 有 1 项白名单 Shadow Skip | `PASS`（03） |
| MySQL 8.0 | MySQL 5.7+ | `8.0.45`（Fixture 基线及实库）、`8.0.46`（实库） | 8.0.45 的 7 个实库子阶段通过。8.0.46 的 90 分钟长稳通过 | `PASS` |
| MySQL 8.4 | MySQL 5.7+ | `8.4.13`（集成）、`8.4.10`（Demo） | 8.4.13 的初始化、Smoke 和 Matrix 通过，Matrix 有 1 项白名单 Shadow Skip。8.4.10 的 Demo 冒烟通过 | `PASS`（03、10） |
| PostgreSQL 16 | 正式支持 | `16.14`（固定镜像）+ HypoPG `1.4.5`，`16.16`（浮动补丁） | 固定镜像通过无 HypoPG 矩阵和降级测试、HypoPG 严格门禁，浮动补丁镜像通过 Smoke | `PASS (实库)` |
| PostgreSQL 17 | 正式支持 | `17.10`（固定镜像）+ HypoPG `1.4.5`，`17.12`（浮动补丁） | 固定镜像通过无 HypoPG 矩阵和降级测试、HypoPG 严格门禁，浮动补丁镜像通过 Smoke | `PASS (实库)` |

---

## 二、测试总览与门禁矩阵

> 状态约定：`PENDING`（待测）、`PASS`（通过）、`CONDITIONAL`（有条件通过，需注明原因）、`FAIL`（失败，阻断发布）、`NOT RUN`（未执行，需说明原因与风险）。

| 编号 | 测试类别 | 层级 / 属性 | 核心执行入口 | 门禁级别 | 当前状态 | 独立测试报告 |
| --- | --- | --- | --- | --- | --- | --- |
| 01 | 离线基础门禁与公共契约 | 离线 / 必须 | `make ci-fast`、`make test-common-contract`、`make test-matrix-lint` | 阻断发布 | `PASS` | [01-offline-gate.md](reports/01-offline-gate.md) |
| 02 | MySQL 离线专项验收 | 离线 / 必须 | `make test-mysql-offline`、`make test-mysql-cost`、`make test-mysql-whatif` | 阻断发布 | `PASS` | [02-mysql-offline.md](reports/02-mysql-offline.md) |
| 03 | MySQL 实库集成与索引校准 | 实库 / Opt-in | 8.0.45 用 `make test-mysql-live`，5.7.44 / 8.4.13 用 `make mysql-init`、`make test-mysql-smoke`、`make test-mysql-matrix` | 发布必验 | `PASS` | [03-mysql-live.md](reports/03-mysql-live.md) |
| 04 | PostgreSQL 离线专项与覆盖账本 | 离线 / 必须 | `make test-postgresql-offline`、`make test-postgresql-source-coverage` | 阻断发布 | `PASS` | [04-postgresql-offline.md](reports/04-postgresql-offline.md) |
| 05 | PostgreSQL 实库与 HypoPG 门禁 | 实库 / Opt-in | 固定镜像用 `make test-postgresql-matrix`、`make test-postgresql-hypopg-missing`、`make test-postgresql-source-coverage-live`，浮动补丁镜像用 `make test-postgresql-smoke`（PG 16 / 17） | 发布必验 | `PASS` | [05-postgresql-live.md](reports/05-postgresql-live.md) |
| 06 | 并发竞态（Race）与确定性 | 离线 / 必须 | `make test-race` + 确定性复跑 | 阻断发布 | `PASS` | [06-race-determinism.md](reports/06-race-determinism.md) |
| 07 | MySQL 长稳压测（Soak Test） | 实库 / Opt-in | `go run -tags soak ./tests/soak/mysql ...` | 发布建议/重点 | `PASS` | [07-soak-mysql.md](reports/07-soak-mysql.md) |
| 08 | SQL 分析 API 性能基准 | 公开 API / 单入口与混合负载 | 预热后 1、5 并发调用与 12 并发独立复测 30 分钟窗口 | 本版性能基线 | `PASS` | [08-benchmark.md](reports/08-benchmark.md) |
| 09 | 生产安全、只读边界与零残留审计 | 综合 / 必须 | 只读路径审计 + `SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1` + MySQL 清理审计 | 阻断发布 | `PASS` | [09-safety-cleanup.md](reports/09-safety-cleanup.md) |
| 10 | Docker Demo 端到端冒烟与文档一致性 | 交付物 / 必须 | `examples/docker_mysql/smoke.sh`、`web_test.go`、API/OpenAPI/规则文档核对 | 发布必验 | `PASS` | [10-docker-demo-and-docs.md](reports/10-docker-demo-and-docs.md) |

---

## 三、分项测试提纲与验收要点

### 3.1 离线基础门禁与公共契约
- **详细报告**：[reports/01-offline-gate.md](reports/01-offline-gate.md)
- **测试范围**：
  - 静态检查：`go vet ./...`、`git diff --check`、`check-no-archive-go`（确保 `tests/*/workloads/results/` 无散落 `.go` 文件）。
  - 全量离线单测：`go test ./... -count=1`（验证无网络、无 DSN、无本地环境变量依赖）。
  - 公共契约与 i18n：`pkg/analysis`、`pkg/i18n`、`internal/testdbversion`（v2 JSON 序列化、5 级 severity、中英文及请求级语言覆盖）。
  - 资产与规则注册校验：`make test-matrix-lint`、`make test-mysql-fixture-lint`。
  - 纯 Go 构建验证：`CGO_ENABLED=0` 构建并测试 `pkg/mysql/...`、`pkg/analysis/...`、`pkg/i18n/...`。

### 3.2 MySQL 离线专项验收
- **详细报告**：[reports/02-mysql-offline.md](reports/02-mysql-offline.md)
- **测试范围**：
  - 声明式离线场景：341 个离线场景，分套件统计为 Static 271 / Dynamic 61 / Analyze 42 组预期，套件之间可重叠，共 1,099 项断言。另有 142 个 live 资产仅执行 lint。
  - EXPLAIN / Metadata / Statistics：支持版本解码、采样前缀估计、缓存快照身份与 flight 并发去重、零行采样缓存。
  - 全查询成本与 What-If Golden：`TestGlobalCostGoldenPlans`、`TestGlobalCostWhatIfGolden`、Top-N 排序、有序嵌套 `EXISTS`、Semi-join Materialization、FirstMatch、分组域估算。
  - 成本资格契约：`make test-mysql-cost-contracts`（13 项 `cost.design.*` 契约与 `stage-test-inventory.json` 完整性）。
  - 固定版本 Fixture 回放：MySQL `8.0.45` 51 条 canonical 用例离线回放。

### 3.3 MySQL 实库集成、Shadow 与索引校准
- **详细报告**：[reports/03-mysql-live.md](reports/03-mysql-live.md)
- **前置要求**：仅在明确授权且确认为可丢弃本地/隔离 MySQL 实例后执行，禁止指向生产或共享环境。
- **测试范围**：
  - 连通性与审计 Smoke（`test-mysql-smoke`）及集成矩阵（`test-mysql-matrix`）。
  - Shadow MySQL 不可见索引验证（`test-shadow`）。
  - 索引设计资格验证与录制回放（`test-mysql-qualification`）：真实建索引前后原生 `EXPLAIN`、成本方向、NULL-aware 结果集语义 Checksum、ABBA 实测与清理。
  - 实库 Planbench（`test-mysql-planbench-live`）与 Live Index Replay（`test-mysql-liveix`）。
  - 多版本覆盖记录（5.7 / 8.0.x / 8.4.x）。
- **本次结果**：8.0.45 的 7 个子阶段均通过。Planbench 为 44 PASS、7 CHECK、0 FAIL。Live Index Replay 完成 18 个案例，回放通过。5.7.44 和 8.4.13 的初始化、Smoke 和 Matrix 通过，各有 1 项白名单 Shadow Skip。

### 3.4 PostgreSQL 离线专项验收与源码覆盖账本
- **详细报告**：[reports/04-postgresql-offline.md](reports/04-postgresql-offline.md)
- **测试范围**：
  - 分层离线套件：Static、EXPLAIN、Metadata、Dynamic、Advisor（49 个 `PG-IDX-*`）、HypoPG What-If 公共契约 Golden。
  - 原生计划 Fixture 回放：PG `17.10` canonical 112 条用例（含 45 条 PG 特有语法）回放及版本不匹配拒绝校验。
  - SQL 多样性套件：`make test-postgresql-diversity`。
  - 源码覆盖账本校验：`make test-postgresql-source-coverage`（校验全部 483 条 MySQL 场景、51 条 canonical 用例及 MySQL Go 测试的映射完整性，并统计 `covered` / `capability_gap` / `out_of_scope`）。

### 3.5 PostgreSQL 实库矩阵与 HypoPG 严格门禁（PG 16 & PG 17）
- **详细报告**：[reports/05-postgresql-live.md](reports/05-postgresql-live.md)
- **前置要求**：PG 16 与 PG 17 必须在各自独立的可丢弃实例上分别执行，并设置 `SQL_GUNYU_POSTGRES_EXPECT_MAJOR=16|17` 防止版本错配。
- **测试范围**：
  - 无 HypoPG 扩展环境：`make test-postgresql-matrix` + `make test-postgresql-hypopg-missing`（验证只读目录、原生 EXPLAIN、45 条 PG 语法、无扩展优雅降级与对象清理）。
  - 有 HypoPG 扩展环境：`make test-postgresql-hypopg` + `make test-postgresql-source-coverage-live`（同会话可见性/隔离/清理、单索引与组合索引归因、候选预算、部分失败与 savepoint 恢复、请求超时/取消/锁等待边界、受限角色权限验证）。
  - 实库语义等价校验：`TestSQLDiversityNativeSemantics`、`TestNativeScenarioSemantics`、`TestRealStatsNativeSemantics`、`TestExistsOrderAndLimitNativeSemantics`（NULL-aware Checksum）。
  - 浮动补丁版本 Smoke（校验最新 patch 无行为漂移）。

### 3.6 并发竞态（Race）与确定性验证
- **详细报告**：[reports/06-race-determinism.md](reports/06-race-determinism.md)
- **测试范围**：
  - 全量竞态检测：`make test-race`（覆盖 `pkg/mysql/...`、`pkg/postgresql/...`、`tests/mysql/{testkit,mysqlfixture,static,dynamic}`）。
  - 共享状态与缓存隔离：通用 LRU、MySQL `table_cache` / `analysis_stats_cache` / `optimization_cache`、防御性拷贝、flight 并发复用。
  - 输出确定性：相同输入多次执行输出字节级/语义一致；打乱关系/候选/统计顺序不改变报告排序与指纹。

### 3.7 MySQL 长稳压测（Soak Test）
- **详细报告**：[reports/07-soak-mysql.md](reports/07-soak-mysql.md)
- **前置要求**：在独立可丢弃 MySQL 实例上运行 `tests/soak/mysql`（`//go:build soak`），只做只读分析，不执行输入 SQL。
- **测试范围**：
  - 持续时长、并发度、总分析次数、吞吐量与分位延迟。
  - 失败统计与错误分类（要求 0 panic、0 预期外失败）。
  - 资源稳定性：RSS / Heap / GC 暂停 / Goroutine 数量趋势，确认无内存或连接泄漏。
  - Canary 语义与签名稳定性：长时间运行下同款 SQL 分析输出签名保持一致。
- **本次结果**：MySQL 8.0.46 的 90 分钟长稳通过，结果为 `PASS`。

### 3.8 SQL 分析 API 性能基准

报告先给出 MySQL `Analyze` 在预热后、1 并发和 5 并发下的成功调用延迟，再列出 12 并发混合压测中三个公开入口的吞吐、延迟和错误口径。详见 [08-benchmark.md](reports/08-benchmark.md)。

### 3.9 生产安全、只读边界与零残留审计
- **详细报告**：[reports/09-safety-cleanup.md](reports/09-safety-cleanup.md)
- **测试范围**：
  - 只读运行边界：库主分析路径仅执行元数据查询与不含 `ANALYZE` 的 `EXPLAIN`，不执行调用方 DML/DDL，不自动应用建议 DDL。
  - 实库零残留审计：PostgreSQL `SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1`（`TestPostgreSQLManagedObjectsAreFullyCleaned`）确保无残留 `sql_gunyu_*` schema、临时角色、`idx_pg_*` 索引；MySQL 实库测试后确认临时索引与测试 schema 清理完毕。
  - 敏感信息脱敏检查：确认日志、fixture、报告产物中无真实 DSN、密码、生产库名/主机名或样本数据行。

### 3.10 Docker Demo 端到端冒烟与文档一致性
- **详细报告**：[reports/10-docker-demo-and-docs.md](reports/10-docker-demo-and-docs.md)
- **测试范围**：
  - Docker Demo 单元测试：`go test ./examples/docker_mysql/... -count=1`。
  - 镜像构建与容器端到端冒烟：`docker build -f examples/docker_mysql/Dockerfile -t sql-gunyu-demo:rerun-h1uxcy .` + `./examples/docker_mysql/smoke.sh sql-gunyu-demo:rerun-h1uxcy`（记录启动耗时、空载内存、预设 SQL 中英文 `/analyze` 返回、原生计划与索引建议校验）。
  - 文档与对外契约一致性核对：`README.md` / `README.zh-CN.md`、`docs/api.md` / `docs/zh-CN/api.md`、`docs/openapi.yaml`、`docs/rules/*.md` 与实测行为对齐。
- **本次结果**：`41838e6` 工作区的 Demo 单测、镜像构建、MySQL 8.4.10 冒烟及公开文档核对通过。512 MiB 限额下 24 秒就绪，空载 213.1 MiB，容器及匿名卷清理通过。

---

## 四、变更审计、Skip 透明披露与已知限制

### 4.1 Golden / Fixture / 阈值变更记录

> 遵循 [docs/testing.md](../../../testing.md)：严禁通过机械刷新 Golden 文件或放宽阈值来通过测试。每一项变更必须记录触发原因与人工审阅结论。

| 变更文件 / 项 | 变更类型 | 触发原因（算法 / 契约 / 版本） | 人工审阅结论 |
| --- | --- | --- | --- |
| `pkg/mysql/optimizer/testdata/global_cost_what_if_golden/*.golden.json` | Golden 更新 | 相对上轮提交 7705cc3 更新了 7 个 What-If Golden；本轮按现有文件验证 | Golden 回放通过；发布变更的人工签审待定 |
| `tests/postgresql/source_coverage/*.json` | 覆盖账本更新 | 同步本次新增的 24 项 MySQL 单元测试映射并替换废弃条目（1997/1997 匹配，0 missing / 0 unknown） | `PASS`（已审阅） |
| 其他阈值 / 超时 / 容差 | 本轮无变更 | 沿用仓库配置执行 | 复测未调整阈值、容差或超时 |
| 10 Docker Demo 与文档 | 仅回填报告 | 记录实测与核对结果 | Golden、Fixture、阈值、Skip 与超时均无变更 |

### 4.2 Skip 审计汇总

> 要求：离线测试 Skip 必须为 **0**；实库测试仅允许白名单内的可选跳过（例如明确无 DSN 或可选扩展未安装），且在对应子报告中通过 `go test -json` 核验。

| 子报告编号 | 测试范围 | Skip 数量 | 是否均在白名单内 | 说明 |
| --- | --- | --- | --- | --- |
| 01 | 离线基础门禁与公共契约 | `0` 用例跳过 | 是 | 严格符合 0-skip 标准 |
| 04 | PostgreSQL 离线专项与覆盖账本 | `0` 用例跳过 | 是 | 全部 10 个子阶段通过 `go test -json` 核验为 0-skip |
| 02 | MySQL 离线专项验收 | `0` 用例跳过 | 是 | 聚合门禁与分项已核验 |
| 06 | 并发竞态（Race）与确定性 | `0` 用例跳过 | 是 | 完整 Race 门禁通过，0 Data Race、0 Skip |
| 03 | MySQL 实库套件 | `8.0.45`: `0`；`5.7.44`/`8.4.13`: 各 `1` | 是 | `5.7.44`/`8.4.13` 仅跳过未配置 Shadow DSN 的 `TestShadowMySQLBackendWithRealInvisibleIndex` |
| 05 | PostgreSQL 16 / 17 实库套件 | `0` | 是（0 Skip） | PG 16.14/16.16 与 PG 17.10/17.12 全阶段 0 失败、0 Skip |
| 10 | Demo Web 单测及定向文档契约、版本测试 | `0` | 是 | `go test -json` 核验；Demo 主键点查的 `COST` 跳过是报告中的阶段状态 |

### 4.3 未执行测试项与原因

| 未执行项 | 未执行原因 | 风险评估与缓解措施 |
| --- | --- | --- |
| 大规模 bulkload、长时 Fuzz、v0.3.1 同条件性能对照 | 本轮未覆盖这些测试配置 | 08 的独立性能窗口仅覆盖 MySQL 本轮工作负载，跨版本退化待验证 |
| 03 MySQL 5.7.44 / 8.4.13 的 Shadow、索引资格、实库 Planbench 与 Live Index Replay | 这两版执行初始化、Smoke 和 Matrix，完整套件在 8.0.45 执行 | 完整套件结论适用于本轮的 8.0.45 |
| 08 PostgreSQL 同口径性能、API 冷启动延迟、单入口完整容量曲线 | 本次测试使用预热后的 MySQL Agent，覆盖 1、5 并发 `Analyze` 与 12 并发混合负载 | 延迟和吞吐结论适用于已测工况 |
| 10 其他架构、无缓存构建、README 联库运行、远程安装 | 使用 linux/arm64 Demo 镜像、本地缓存与 MySQL 8.4.10 样本库 | README 联库示例仅编译 |

### 4.4 已知限制与模型边界声明

- **模型成本语义声明**：MySQL 内部成本与候选计划用于在同一模型、同一口径下做相对收益对比，**不是**原生数据库优化器的完整候选计划，也**不代表**真实墙钟执行耗时按同等比例下降。
- **不可评估边界（`NOT_EVALUABLE`）**：缺少统计信息、不支持的语法结构或超出采集/搜索预算的场景将显式降级为 `NOT_EVALUABLE` 或仅输出说明性建议，不发射可执行 DDL。
- **PostgreSQL 能力边界**：当前发布基于 HypoPG 原生 `EXPLAIN` 对比；自建 PG 成本模型实验保留在 `dev/pg_cost_model` 分支。源码覆盖账本共有 1,997 条，已覆盖 1,011 条，另有 `capability_gap` 333 条、`out_of_scope` 415 条和 `mysql_only` 238 条。详见 [04-postgresql-offline.md](reports/04-postgresql-offline.md)。

---

## 五、最终发布放行结论（Release Sign-off）

| 核查项 | 结论 |
| --- | --- |
| 全部阻断级离线门禁（01 / 02 / 04 / 06）通过且 0 Skip | `PASS`（01 / 02 / 04 / 06 均通过，0 Skip） |
| 声明支持的数据库版本实库门禁（03 / 05）通过 | `PASS`（03 的 MySQL 5.7 / 8.0 / 8.4 及 05 的 PostgreSQL 16 / 17 均按对应版本的测试范围通过） |
| 生产只读边界与零残留审计（09）通过 | `PASS`（7/7 审计项通过，0 失败、0 Skip） |
| MySQL 90 分钟长稳（07） | `PASS` |
| SQL 分析 API 性能基准（08） | `PASS`（本版实测完成，0 意外错误） |
| Docker Demo 与公开文档一致性（10）通过 | `PASS`（Demo、README 示例、API/OpenAPI 与规则文档核对通过） |
| **最终发布结论** | **`Go`**（全部阻断和发布必验项通过） |

