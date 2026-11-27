# 06 - 并发竞态（Race）与确定性验证测试报告

> 返回总报告：[TEST_REPORT.md](../TEST_REPORT.md)

## 基本信息

| 字段 | 内容 |
| --- | --- |
| 当前状态 | `PASS` |
| 执行时间 | 2026-11-26 17:12–17:31 PST |
| Git Commit | `41838e6`（含实测工作区改动） |
| Go 版本 / OS / Arch | `go1.25.10 darwin/arm64`（Darwin 25.5.0 arm64） |

## 测试目标与验收标准

- `make test-race` 全部通过，**0 Data Race、0 Deadlock、0 失败**。
- 重点覆盖共享状态组件：通用有界 LRU 缓存、MySQL `table_cache` / `table_cache_flight` / `analysis_stats_cache` / `optimization_cache`、PostgreSQL catalog 与 HypoPG provider 隔离。
- 确定性验证：相同输入连续多次执行输出完全一致；打乱关系、候选索引、统计输入顺序不改变最终诊断与建议顺序（不依赖 Go map 遍历顺序、系统时间或无种子随机数）。

## 标准执行命令

```bash
# 1. 标准 Race 门禁（Makefile 定义）
make test-race

# 2. 补充覆盖公共层与缓存包 Race 检测
go test -race ./pkg/analysis/... ./pkg/i18n/... ./internal/... -count=1

# 3. 确定性专项回归（多次重复执行确认输出稳定）
go test -v ./pkg/mysql/optimizer -run 'Determinis|Stable|Order' -count=5
go test -v ./pkg/postgresql/optimizer -run 'Stable|Determinis' -count=5

# 4. 缓存 / Flight / 并发隔离专项确认
go test -race -v ./internal/cache ./pkg/mysql/db -run 'Cache|Flight|Concurrent|Race|LRU' -count=1
```

## 执行结果汇总

| 检查项 | 命令 | 状态 | 失败 / Race 报警数 | 耗时 | 备注 |
| --- | --- | --- | --- | --- | --- |
| MySQL & PG 主包 Race | `make test-race` | `PASS` | 0 失败 / 0 Race / 0 Skip | `403.95s` | 8,968 个测试及子测试通过 |
| 公共层 & 内部包 Race | `go test -race ./pkg/analysis/... ./pkg/i18n/... ./internal/... -count=1` | `PASS` | 0 失败事件 / 0 Race / 0 Skip | `18.68s` | 577 个测试及子测试通过 |
| MySQL 确定性复跑 (`-count=5`) | `go test -v ./pkg/mysql/optimizer -run 'Determinis\|Stable\|Order' -count=5` | `PASS` | 0 失败事件 / 0 Race / 0 Skip | `1.78s` | 430 个测试及子测试通过 |
| PG 确定性复跑 (`-count=5`) | `go test -v ./pkg/postgresql/optimizer -run 'Stable\|Determinis' -count=5` | `PASS` | 0 失败事件 / 0 Race / 0 Skip | `2.86s` | 675 个测试及子测试通过 |
| 缓存与 Flight 并发专项 Race | `go test -race -v ./internal/cache ./pkg/mysql/db -run 'Cache\|Flight\|Concurrent\|Race\|LRU' -count=1` | `PASS` | 0 失败事件 / 0 Race / 0 Skip | `7.09s` | 158 个测试及子测试通过 |

## 详细证据与异常分析

- **Race 报警记录**：0 Data Race，0 失败，0 Skip。
  - 注：macOS 链接 `libpg_query` CGO 测试二进制时，系统链接器打印已知非致命告警 `ld: warning: ... has malformed LC_DYSYMTAB`，不影响编译与测试结果。
- **缓存隔离与 Flight 并发复用测试观察**：
  - `internal/cache`：`TestCacheConcurrentOperations`、`TestCacheSnapshotRevisionDoesNotIncludeLaterWrites`、`TestCacheWeightRunsOutsideLockAndPanicDoesNotDeadlock` 等 12 项全部在 `-race` 下通过。
  - `pkg/mysql/db`：`TestPrecomputedSnapshotFingerprintZeroLockConcurrentReads`、`TestBuildAnalysisVirtualIndexCoalescesConcurrentCallers`、`TestAgentAnalysisBorrowsSamplesWithoutExposingCacheData`、`TestConcurrentBorrowedAnalysisFingerprints`、`TestDBContextConcurrentUpgradeHasNoDataRace`、`TestSampleMatchCacheConcurrentRace`、`TestTableInfoLayeredCache_ConcurrentReadersReceiveIndependentCopies`、`TestTableInfoLayeredCache_ConcurrentLoadAndInvalidateRace`、`TestZeroRowSampleCacheConcurrentSingleflightAndGettersNoRace` 等 146 个测试及子测试全部在 `-race` 下通过。
- **确定性观察**：
  - MySQL 侧覆盖 `TestDiagnosticCoordinatorIsDeterministic`、`TestDiagnosticCoordinatorCrossRelationMergeIsOrderIndependent`、`TestGlobalSearchGreedyIndependentOfCandidateIDOrder`、`TestGlobalSearchTieBreakIsOrderIndependent`、`TestPublicReportDeterministicAcrossSuggestionIDs`、`TestGlobalSearchDeterministicAcrossSuggestionIDs`、`TestOptimizeResultSortUsesStableSemanticTieBreakers` 等，连续 5 轮全部一致通过。
  - PostgreSQL 侧覆盖 `TestCatalogRulesMissingOrAmbiguousBindingAndDeterminism`、`TestWhereIndexStableLocalizedAndConcurrent`、`TestQueryDMLRulesDeterministicLocalizedAndRegistryIntegrated`、`TestQueryExpressionRulesAreDeterministicAndLocalized`、`TestQueryGroupingRulesDeduplicateAndExportStableOrder`、`TestRuntimeRulesDeterministicAndReadOnly`、`TestSpecialIndexDeterminismAndLiteralIndependence` 等，连续 5 轮全部一致通过。
- **关键输出摘录**：

```text
# make test-race
?   	git.imgo.tv/ft/sql-gunyu/pkg/mysql/internal/reqtrace	[no test files]
?   	git.imgo.tv/ft/sql-gunyu/pkg/mysql/internal/analysisctx	[no test files]
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale	1.035s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/helper	1.051s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain	1.199s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser	1.109s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation	1.023s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/native_hypopg	1.042s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db	2.061s
?   	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/locale	[no test files]
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain	1.179s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/profile	1.019s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/db	11.264s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser	10.681s
ok  	git.imgo.tv/ft/sql-gunyu/tests/mysql/mysqlfixture	11.958s
ok  	git.imgo.tv/ft/sql-gunyu/tests/mysql/dynamic	4.241s
ok  	git.imgo.tv/ft/sql-gunyu/tests/mysql/static	16.831s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql	53.574s
ok  	git.imgo.tv/ft/sql-gunyu/tests/mysql/testkit	64.000s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer	71.448s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost	243.407s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql	311.533s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer	401.054s
real 403.95

# go test -race ./pkg/analysis/... ./pkg/i18n/... ./internal/... -count=1
?   	git.imgo.tv/ft/sql-gunyu/internal/analysisinput	[no test files]
ok  	git.imgo.tv/ft/sql-gunyu/pkg/analysis/logicalir	1.056s
ok  	git.imgo.tv/ft/sql-gunyu/internal/mysqltestenv	1.1s
ok  	git.imgo.tv/ft/sql-gunyu/internal/cache	1.111s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/i18n	1.276s
ok  	git.imgo.tv/ft/sql-gunyu/internal/mysqltestworkload	1.279s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/analysis	1.542s
ok  	git.imgo.tv/ft/sql-gunyu/internal/analysisreport	1.6989999999999998s
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestenv	1.092s
ok  	git.imgo.tv/ft/sql-gunyu/internal/testdbversion	1.039s
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload	12.135s
real 18.68
```

## 结论与回填摘要

- **本项结论**：`PASS`（完整 `make test-race` 耗时 403.95s，8,968 个测试及子测试通过）
- **需同步至主报告的要点**：
  - 门禁矩阵第 `06` 项为 `PASS`；
  - 公共层与缓存并发专项通过，0 Skip；
  - MySQL 和 PostgreSQL 的 5 轮确定性测试均通过。
