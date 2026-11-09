# SQL GunYu 核心技术文档导航

[English](../README.md) | **简体中文**

欢迎查阅 `sql-gunyu` 简体中文技术文档库。本目录收录了引擎架构设计、公共 API 规范、生产权限控制、全量规则字典以及开发者指南。

---

## 目录索引

### 1. 核心架构与公共 API
- [🏛️ SQL GunYu 顶层架构白皮书](architecture.md)：系统定位、四大设计基石、端到端分析流水线与代价模型概览。
- [⚙️ 公共 API 规范与生命周期详解](api.md)：Go 语言核心接口（`pkg/analysis.Agent`）、MySQL / PostgreSQL 实例构造、生命周期管理与 JSON 输出契约。
- [🔒 生产环境权限与安全边界说明](security_and_permissions.md)：只读最小权限、动态与静态审计边界、无锁探查机制及高负载生产防护策略。

### 2. 规则引擎与策略配置 (`rules/`)
- [📖 规则体系总览与内置规则集](rules/README.md)：静态 AST 规则、动态 EXPLAIN 计划规则、元数据驱动规则与内置规则集（RuleSet）过滤。
- [🐬 MySQL 规则参考字典 (66 项子规则)](rules/mysql_rules.md)：收录 10 大规则族、66 项可独立配置的子规则，附带详细的 Bad / Good SQL 对照与排查优化建议。
- [🐘 PostgreSQL 规则参考手册 (193 项规则)](rules/postgresql_rules.md)：涵盖 PostgreSQL 16/17 的 193 项核心检测能力、高级索引推荐（JSONB GIN / Trigram / 部分索引 / 表达式索引）与高危 DDL 拦截。
- [⚙️ 规则策略与配置指南](rules/configuration_guide.md)：阈值定制、黑白名单管理、严重级别覆盖及 i18n 多语言设置。

### 3. 开发者与贡献者指南 (`developer_guide/`)
- [🧪 数据库 Fixture 采集、审查与晋升指南](developer_guide/fixture_capture_guide.md)：从真实可丢弃库安全获取离线回放快照的标准流程。
- [📝 如何编写与贡献新规则](developer_guide/how_to_write_a_rule.md)：从规则设计、注册、证据消费到单测用例编写的全流程指引。

### 4. 方言演进与内部设计
- **MySQL 优化器演进**：
  - [MySQL 优化器架构备忘](mysql/mysql_optimizer_architecture.md)
  - [MySQL 成本模型与统计采样机制](mysql/sql_gunyu_mysql_cost_and_sampling.md)
  - [MySQL 优化器执行逻辑实现](mysql/sql_gunyu_mysql_optimizer_implementation.md)
- **PostgreSQL 专项治理与验证**：
  - [PostgreSQL 设计与选型决策](postgresql/postgresql_design.md)
  - [PostgreSQL 16/17 支持实施计划](postgresql/postgresql_support_plan.md)
  - [PostgreSQL PG17 典型工作负载测试报告](postgresql/postgresql_pg17_canonical_test_report.md)
  - [PostgreSQL 批量写入基准评测报告](postgresql/postgresql_pg17_bulk_load_report.md)
  - [PostgreSQL 候选索引推演结果](postgresql/postgresql_pg17_candidate_index_results.md)
  - [PostgreSQL 与 MySQL 基线评估对应表](postgresql/mysql_rules_postgresql_assessment.md)
  - [PostgreSQL 待决工作项追踪](postgresql/postgresql_remaining_work.md)

### 5. 版本发布验收 (`releases/`)
- [上线验收测试方案](releases/release_acceptance_test_plan.md)
- [上线验收测试执行报告](releases/release_acceptance_test_report.md)
