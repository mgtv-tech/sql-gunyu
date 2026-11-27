# 04 - PostgreSQL 离线专项验收与源码覆盖账本测试报告

> 返回总报告：[TEST_REPORT.md](../TEST_REPORT.md)

## 基本信息

| 字段 | 内容 |
| --- | --- |
| 当前状态 | `PASS` |
| 执行时间 | 2026-11-26 17:22–17:24 PST |
| Git Commit | `41838e6`（含实测工作区改动） |
| Go / CGO 编译器版本 | `go1.25.10 darwin/arm64` / `Apple clang version 17.0.0 (clang-1700.6.3.2)` |
| Fixture 基线版本 | `PG 17.10` |

## 测试目标与验收标准

- `make test-postgresql-offline` 全部子套件通过，且 **0 非预期 Skip**。
- 49 个 `PG-IDX-*` 索引推荐用例与 112 条 canonical 用例（含 45 条 PG 特有语法）离线验证通过。
- PG `17.10` 原生计划 Fixture 回放通过，且跨版本不匹配时正确拒绝（不静默回退）。
- `make test-postgresql-source-coverage` 通过：全部 483 条 MySQL 场景、51 条 canonical 用例及 MySQL Go 测试在 `tests/postgresql/source_coverage/*.json` 中均有合法归属，无缺失、无重复、无未分类项。
- 如实统计并披露当前已覆盖（`ported` / `existing_pg`）、`capability_gap`、`out_of_scope` 与 `mysql_only` 数量。

## 标准执行命令

```bash
# 1. PostgreSQL 离线聚合门禁
make test-postgresql-offline

# 2. PostgreSQL 源码覆盖账本与 HypoPG 作用域全量离线测试
make test-postgresql-source-coverage

# 3. 安全辅助与 bulkload 离线契约
go test ./internal/postgresqltestworkload ./internal/postgresqltestenv ./tests/postgresql/bulkload -count=1

# 4. 通过 go test -json 对全部 10 个子阶段做逐项计数与 0-skip 审计
```

## 执行结果汇总

> 注：用例数格式为 `顶层测试数（含子测试总数） / 失败数 / Skip 数`，均通过 `go test -json -count=1` 实测统计。

| 子阶段 | 命令 | 状态 | 用例数 / 失败 / Skip | 耗时 | 备注 |
| --- | --- | --- | --- | --- | --- |
| Static 静态规则 | `make test-postgresql-static` | `PASS` | `36 (1,150) / 0 / 0` | `23.93s` | 覆盖 `pkg/postgresql` 与 `pkg/postgresql/optimizer` 静态规则 |
| EXPLAIN 解码 | `make test-postgresql-explain` | `PASS` | `17 (81) / 0 / 0` | `1.59s` | |
| Metadata / Catalog | `make test-postgresql-metadata` | `PASS` | `54 (118) / 0 / 0` | `2.54s` | |
| Dynamic 动态规则 | `make test-postgresql-dynamic` | `PASS` | `3 (13) / 0 / 0` | `4.03s` | |
| Advisor（49 `PG-IDX-*`） | `make test-postgresql-advisor` | `PASS` | `3 (57) / 0 / 0` | `3.28s` | Golden + PlanMatrix（49 `PG-IDX-*`）+ 输入顺序稳定性 |
| HypoPG What-If Golden | `make test-postgresql-whatif` | `PASS` | `30 (76) / 0 / 0` | `8.77s` | 公共契约 Golden 与 `native_hypopg` 单会话隔离 |
| PG17 Fixture 回放 | `make test-postgresql-fixtures` | `PASS` | `2 (114) / 0 / 0` | `4.36s` | 112 条 PG17.10 canonical 用例回放 + 跨版本拒绝 |
| SQL 多样性回归 | `make test-postgresql-diversity` | `PASS` | `24 (144) / 0 / 0` | `8.90s` | 覆盖 4 个包的多样性、关系目录与字面量回归 |
| 源码覆盖账本与作用域 | `make test-postgresql-source-coverage` | `PASS` | `811 (5,021) / 0 / 0` | `13.20s` | 13 个包（含 2 个无测试文件包），`TestSourceCoverageInventory` 全通 |
| 安全辅助与 Bulkload | `go test ./internal/postgresqltestworkload ./internal/postgresqltestenv ./tests/postgresql/bulkload -count=1` | `PASS` | `55 (412) / 0 / 0` | `1.84s` | 含环境安全校验与 bulkload schema 契约 |

- 聚合入口 `make test-postgresql-offline`：退出码 `0`（全部 9 组子目标均通过）。
- 聚合入口 `make test-postgresql-source-coverage`：退出码 `0`。

## Source Coverage 账本统计

统计来源：`tests/postgresql/source_coverage/*.json`（共 12 个账本文件，合计 **1,997** 条映射记录，已由 `TestSourceCoverageInventory` 校验无缺失、无重复、无未分类项）。

| 分类 (`classification`) | 数量 | 占比 | 按来源类型 (`source_kind`) 拆分 | 说明 |
| --- | --- | --- | --- | --- |
| `ported` | `955` | `47.8%` | `go_test`: 456 / `scenario`: 450 / `canonical`: 49 | 已迁移至 PostgreSQL 侧并具备离线/实库证据 |
| `existing_pg` | `56` | `2.8%` | `go_test`: 56 | PostgreSQL 已有原生等价测试覆盖（与 `ported` 合计已覆盖 **1,011** 条，占比 **50.6%**） |
| `capability_gap` | `333` | `16.7%` | `go_test`: 324 / `scenario`: 9 | 尚未覆盖的能力缺口（需在总报告风险中持续透明披露） |
| `out_of_scope` | `415` | `20.8%` | `go_test`: 415 | 经审阅确认属于 MySQL 内部成本模型、优化缓存或索引矩阵等范围外条目 |
| `mysql_only` | `238` | `11.9%` | `go_test`: 212 / `scenario`: 24 / `canonical`: 2 | 仅适用于 MySQL 方言特性的用例（如 `FORCE INDEX`、MySQL 独有语法/解码） |
| **合计** | **1,997** | **100.0%** | `go_test`: 1,463 / `scenario`: 483 / `canonical`: 51 | 与 483 条 MySQL 场景、51 条 canonical 用例及 MySQL Go 测试清单完全对齐 |

**`capability_gap`（333 条）主要分布文件**：
- `infrastructure_go.json`：94
- `static_optimizer_go.json`：69
- `optimizer_cost_go.json`：56
- `public_optimizer_go.json`：55
- `cost_planbench.json`：20
- `foundation_go.json`：17
- `explain_go.json`：7、`mysql_index_matrix_cost.json`：6、`dynamic_shared_live.json`：5、`static_canonical.json`：4

## 详细证据与异常分析

- **失败 / 告警记录**：无失败、无告警。
- **Skip 审计**：全部 10 个子阶段通过 `go test -json` 校验均为 **0 Skip**，严格满足离线测试零跳过要求。
- **关键输出摘录**：

```text
$ make test-postgresql-offline
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql	1.7069999999999999s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer	2.233s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain	0.023s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db	0.473s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer	0.026s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer	0.029s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql	0.078s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/native_hypopg	0.017s
ok  	git.imgo.tv/ft/sql-gunyu/tests/postgresql	0.051s
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload	0.099s
ok  	git.imgo.tv/ft/sql-gunyu/tests/postgresql	0.07s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer	0.098s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql	0.111s
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload	0.311s

$ make test-postgresql-source-coverage
?   	git.imgo.tv/ft/sql-gunyu/internal/analysisinput	[no test files]
ok  	git.imgo.tv/ft/sql-gunyu/pkg/analysis	0.049s
ok  	git.imgo.tv/ft/sql-gunyu/internal/analysisreport	0.104s
?   	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/locale	[no test files]
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain	0.04s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db	0.499s
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload	1.927s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/profile	0.014s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/native_hypopg	0.035s
ok  	git.imgo.tv/ft/sql-gunyu/tests/postgresql	0.115s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser	0.353s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql	3.776s
ok  	git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer	5.561s

$ go test ./internal/postgresqltestworkload ./internal/postgresqltestenv ./tests/postgresql/bulkload -count=1
ok  	git.imgo.tv/ft/sql-gunyu/tests/postgresql/bulkload	0.014s
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestenv	0.019s
ok  	git.imgo.tv/ft/sql-gunyu/internal/postgresqltestworkload	0.569s
```

## 结论与回填摘要

- **本项结论**：`PASS`
- **需同步至主报告的要点**：
  - 04 项（PostgreSQL 离线专项验收与源码覆盖账本）全部 10 个子阶段均 `PASS`，**0 失败、0 Skip**；
  - `source_coverage` 账本 1,997 条记录完整校验通过：已覆盖 1,011 条（`ported` 955 + `existing_pg` 56）、`capability_gap` 333 条、`out_of_scope` 415 条、`mysql_only` 238 条。
