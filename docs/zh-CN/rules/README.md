# SQL GunYu 规则体系总览 (Rule Engine Overview)

[English](../../rules/README.md) | **简体中文**

`sql-gunyu` 是一个高性能的 SQL 审计与优化分析引擎，面向 MySQL 和 PostgreSQL 提供了严谨、语义安全且可高度配置的诊断规则与索引推荐能力。

本文档介绍规则引擎的核心分层、严重级别定义、规则集（RuleSet）过滤机制及各方言的规则参考导航。

---

## 1. 规则分层与证据模型

在 `sql-gunyu` 中，规则的触发严格遵循分层边界与证据充分性原则，绝不凭空推断，也不在规则层使用 Ad-hoc 字符串匹配绕过底层解析器与元数据：

```text
┌──────────────────────────────────────────────────────────┐
│                   规则层 (Optimizer Rules)                │
│       根据底层证据产生 Issue (诊断) 与 Suggestion (建议)    │
└──────────────▲──────────────────▲──────────────────▲─────┘
               │                  │                  │
┌──────────────┴───────┐  ┌───────┴───────┐  ┌───────┴──────┐
│  AST 语法树与符号绑定  │  │  原生执行计划 │  │ 库表元数据与 │
│  (Parser / Binder)   │  │   (EXPLAIN)   │  │   统计信息   │
└──────────────────────┘  └───────────────┘  └──────────────┘
```

根据依赖的证据来源，所有规则划分为以下类别：

1. **AST 纯静态分析规则 (`RequiresAST` / `SourceAST`)**：
   - 仅依赖 SQL 文本解析出的语法树与局部别名作用域。
   - 可以在**无任何数据库连接、无网络、完全离线**的环境下秒级执行（例如 `AnalyzeStatic` 方法）。
   - 适用于：CI/CD 静态门禁、Git Pre-commit Hook、代码规范静态检查。
   - 典型规则：`sql_style.select_star`、`where_audit.compare_null`、`dml.update_delete_no_where`。
2. **EXPLAIN 动态执行计划规则 (`RequiresExplain` / `SourceExplain`)**：
   - 消费数据库原生 `EXPLAIN`（以只读方式运行，绝不执行带运行时开销的 `EXPLAIN ANALYZE`）。
   - 捕捉优化器生成的物理执行路径问题。
   - 适用于：线上慢查询诊断、执行计划回退告警、全表扫描排查。
   - 典型规则：`table_index.full_scan`、`join.buffer`、`sort_group.filesort`、`PG.SEQUENTIAL_SCAN`。
3. **元数据与统计采样驱动规则 (`RequiresMetadata`)**：
   - 读取数据库的系统表、Schema 定义、已存在索引、字段数据类型与直方图/NDV 统计信息。
   - 适用于：字段类型隐式转换判断、关联键字符集 Collation 冲突、最左前缀破坏、组合索引与覆盖索引生成。
   - 典型规则：`where_audit.check_index_val_type`、`join_static.on_col_charset`、`PG.JSONB_GIN_CANDIDATE`。
4. **成本模型与候选索引评估 (`Cost / What-if`)**：
   - 针对缺失索引的查询块，基于贪心覆盖集合与成本模型推演候选索引，评估相对成本收益比例。

---

## 2. 诊断严重级别 (Severity Levels)

引擎统一使用 5 级数值严重级别（定义于 `pkg/analysis`），便于接入平台进行自动化阻断与通知分级：

| 级别 (Severity) | 数值 | 业务含义 | 典型场景 | 推荐平台动作 |
|---|:---:|---|---|---|
| **CRITICAL** | `5` | **致命高危** | 存在严重数据安全风险或极大概率导致生产事故的操作 | 生产发布硬拦截（拒绝执行） |
| **ERROR** | `4` | **严重缺陷** | 极差的执行性能（如笛卡尔积、大表跨表无关联键扫描） | 测试/预发布环境告警阻断 |
| **WARNING** | `3` | **常见隐患** | 违背索引原则、隐式转换、全表更新缺乏有效过滤 | 产生代码评审（PR）阻断或待办项 |
| **NOTICE** | `2` | **规范提示** | 影响代码可维护性或潜在轻微损耗的书写规范 | 开发者提示，不阻断发布 |
| **INFO** | `1` | **探索性信息** | 候选索引建议、计划特征提示、有待验证的重构信号 | 优化建议展示，辅助 DBA 决策 |

> **提示**：所有规则的默认严重级别均可通过 `DiagnosticPolicy.Severity.Overrides` 进行请求级或实例级的灵活覆盖。

---

## 3. 规则集与快速配置 (RuleSets & Profiles)

为了支持不同的业务场景（如纯静态 CI 门禁 vs 线上全量慢 SQL 诊断），引擎内置了便捷的规则集过滤器：

```go
// 运行内置的静态规则集（纯离线，无需 DB 连接）
staticSet, _ := optimizer.BuiltinRuleSet("static")
result, err := agent.Analyze(ctx, sql, mysql.WithAnalyzeRuleSet(staticSet))
```

### 内置规则集一览

| 规则集名称 | 包含的规则范围 | 适用场景 |
|---|---|---|
| `"all"` | 注册表中所有已启用的规则 | 深度全量慢查询诊断 |
| `"static"` | 仅 `SourceAST` 静态规则 | CI/CD 静态门禁、离线 Lint、本地开发插件 |
| `"dynamic"` / `"plan"` | 仅 `SourceExplain` 动态计划规则 | 关注执行计划缺陷的线上告警分析 |
| `"index"` | 所有带 `index` 标签的规则（含前缀、失效、缺失等） | 索引专项治理 |
| `"join"` | 所有跨表关联相关规则（静态与计划关联） | 复杂多表关联 SQL 专项审查 |
| `"style"` | 代码写法、投影规范与长度约束 | 开发规范统一化检查 |
| `"dql"` | 仅针对查询语句（SELECT）生效的规则 | 读业务分析 |
| `"dml-safety"` | UPDATE、DELETE、INSERT 安全性规则（如无条件修改拦截） | 数据库变更审批流门禁 |
| `"warning-plus"` | 默认级别为 WARNING、ERROR、CRITICAL 的规则 | 忽略低优先级提示的高危告警过滤 |

---

## 4. 方言规则导航手册

请根据具体的数据库引擎查阅对应的完整规则参考字典：

- [📖 MySQL 规则参考字典 (MySQL Rules Manual)](mysql_rules.md)：收录 MySQL 优化器的 10 大规则族、66 项可独立配置的子规则，附带详细的 Bad / Good SQL 对照与排查优化建议。
- [📖 PostgreSQL 规则参考手册 (PostgreSQL Rules Manual)](postgresql_rules.md)：收录 PostgreSQL 16/17 的 193 项已实现规则、专项索引（JSONB GIN / Trigram / Partial / Expression Index）与生产 DDL 高危拦截规则。
- [⚙️ 规则策略与配置指南 (Configuration Guide)](configuration_guide.md)：详细介绍如何配置阈值、规则黑白名单、严重级别覆盖及中英文多语言切换。
