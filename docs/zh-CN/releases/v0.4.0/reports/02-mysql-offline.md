# 02 - MySQL 离线专项验收测试报告

> 返回总报告：[TEST_REPORT.md](../TEST_REPORT.md)

## 基本信息

| 字段 | 内容 |
| --- | --- |
| 当前状态 | `PASS` |
| 执行时间 | 2026-11-26 17:12–17:24 PST |
| Git Commit | `41838e6`（含实测工作区改动） |
| Fixture 基线版本 | `mysql-8.0.45` |

## 测试目标与验收标准

- `make test-mysql-offline` 所有阶段全部通过（该目标遇失败仍会继续跑完所有阶段，并保持非零退出码）。
- 341 个离线声明式场景（Static 271 / Dynamic 61 / Analyze 42 组预期，共 1,099 断言）全部通过；142 个 live 资产仅做资产 lint，不计入离线业务通过。
- 全查询成本模型（Top-N、`EXISTS`、Semi-join Materialization、FirstMatch、分组域、采样前缀估算）及 Golden 快照（`TestGlobalCostGoldenPlans`、`TestGlobalCostWhatIfGolden`）全部通过。
- 成本资格契约（`make test-mysql-cost-contracts`）及 `stage-test-inventory.json` 校验通过。
- MySQL `8.0.45` 固定版本 51 条 canonical Fixture 离线回放通过。

## 标准执行命令

```bash
# 1. MySQL 离线全量聚合门禁
make test-mysql-offline

# 2. 分层细粒度验收（按需定位或分项记录）
make test-mysql-static
make test-mysql-explain
make test-mysql-metadata
make test-mysql-dynamic
make test-mysql-advisor
make test-mysql-cost
make test-mysql-whatif
make test-mysql-analyze
make test-mysql-cost-contracts
make test-mysql-fixtures

# 3. 采样统计与正向推荐专项场景
make test-mysql-analyze CASE=statistics.sampled
```

## 执行结果汇总

| 子阶段 | 命令 | 状态 | 用例数 / 失败 / Skip | 耗时 | 备注 |
| --- | --- | --- | --- | --- | --- |
| 静态规则验收 | `make test-mysql-static` | `PASS` | 272 通过 / 0 失败 / 0 Skip | 6.31s | 覆盖规则族及消息校验 |
| EXPLAIN 解码 | `make test-mysql-explain` | `PASS` | 251 通过 / 0 失败 / 0 Skip | 2.25s | 覆盖 5.7/8.0 解码与降级 |
| 元数据与采样 | `make test-mysql-metadata` | `PASS` | 613 通过 / 0 失败 / 0 Skip | 20.06s | 覆盖采样、前缀基数与缓存 |
| 动态规则验收 | `make test-mysql-dynamic` | `PASS` | 66 通过 / 0 失败 / 0 Skip | 26.96s | 覆盖动态协调与 EXPLAIN 规则 |
| 索引建议器 | `make test-mysql-advisor` | `PASS` | 6 通过 / 0 失败 / 0 Skip | 14.30s | 覆盖 OR 建议、前缀与作用域 |
| 成本模型与 Golden 计划 | `make test-mysql-cost` | `PASS` | 1266 通过 / 0 失败 / 0 Skip | 271.54s | 覆盖 Top-N、EXISTS、Semi-join 等全查询成本 |
| What-If 公共报告 Golden | `make test-mysql-whatif` | `PASS` | 8 通过 / 0 失败 / 0 Skip | 3.71s | 覆盖公共 What-If 报告快照 |
| Agent 离线验收 | `make test-mysql-analyze` | `PASS` | 43 通过 / 0 失败 / 0 Skip | 2.82s | 声明式端到端 Analyze 测试 |
| 成本资格契约 | `make test-mysql-cost-contracts` | `PASS` | 71 通过 / 0 失败 / 0 Skip | 4.56s | 校验 StageInventory 与资格契约 |
| Fixture 回放 (`8.0.45`) | `make test-mysql-fixtures` | `PASS` | 51 / 51 条通过 / 0 失败 / 0 Skip | 1.43s | 覆盖 GC-C1~WIN-01 全矩阵回放 |
| 离线全量聚合 | `make test-mysql-offline` | `PASS` | 4831 通过 / 0 失败 / 0 Skip | 230.95s | 包含全部 MySQL 离线包与回放 |

## 详细证据与异常分析

- **声明式离线场景与断言统计**：
  - 共运行 341 个离线场景（Static 271 / Dynamic 61 / Analyze 42 组预期，套件间可重叠），1,099 项断言无一失败。
  - 142 个 live 资产按规则仅作为 asset lint 验证，未注入虚假通过。
- **Fixture 离线回放证据（MySQL 8.0.45）**：
  - 全部 51 个 Canonical Workload 用例均匹配预期并 PASS。涵盖连接（GC-J1/J2/J3）、聚合（GC-Q1/Q2/Q3/Q4）、排序（GC-O1/O2）、窗口（GC-W1/W2/W3/WIN-01）、CTE（GCX-CTE-01~03/RCTE-01）、DML（GCX-DML-01~02）、Semi-join/Anti-join 及索引合并等场景。
- **采样统计专项（`CASE=statistics.sampled`）**：
  - 运行 `make test-mysql-analyze CASE=statistics.sampled` 顺利通过（0.93s），验证了共享合成分布、双行边界及 MySQL 8.0.45/8.4.0 协议下的正向索引推荐。
- **失败 / 告警记录**：
  - 0 失败，0 panic，0 异常跳过。

## 结论与回填摘要

- **本项结论**：`PASS`
- **需同步至主报告的要点**：
  - MySQL 离线全量聚合门禁 `make test-mysql-offline` 与各子阶段全绿。
  - 341 个声明式场景及 51 个 8.0.45 Fixture 全部回放成功，全查询优化器 Golden 计划与成本模型契约完全一致。
