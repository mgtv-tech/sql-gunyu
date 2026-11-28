# 更新日志 (Changelog)

本项目的变更记录严格遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.0.0/) 规范，
并遵循 [语义化版本 2.0.0](https://semver.org/lang/zh-CN/) 标准。

[English Version](CHANGELOG.md)

---

## [未发布] (Unreleased)

### 新增 (Added)
- **命令行工具 (CLI)**：新增 `cmd/sql-gunyu`，支持面向 MySQL 与 PostgreSQL 的离线静态 SQL 语法与反模式门禁审计（`lint`）以及连库慢查执行计划分析（`analyze`）。
- **多平台 CLI 发布流水线**：新增 GitHub Actions 自动化发布流水线（`.github/workflows/cli-release.yml`），提供针对 Linux 与 macOS（`amd64` / `arm64`）的预编译单二进制发布包及 SHA-256 校验。
- **批次验收与交付测试**：新增 `tests/release/cli_smoke.sh` 冒烟测试及可选用容器的实库验收脚本 `tests/release/cli_live.py`。

## [v0.4.0] - 2026-11-26

关于本次发布的详细架构说明、基准压测与质量门禁数据，请参阅 [v0.4.0 版本发布说明](docs/zh-CN/releases/v0.4.0/README.md) 以及 [v0.4.0 发布测试报告](docs/zh-CN/releases/v0.4.0/TEST_REPORT.md)。

### 新增 (Added)
- **公共分析契约（v2）**：MySQL 和 PostgreSQL 的 `Analyze`、`AnalyzeStatic` 均返回 `*analysis.AnalyzeResult`（别名 `*analysis.Report`）。
- **诊断严重级别**：Go 的 `Severity.Level()` 从 0 到 4。公开 JSON 按此顺序使用字符串 `INFO`、`NOTICE`、`WARNING`、`ERROR`、`CRITICAL`。
- **MySQL 全查询优化器（Whole-Query Optimizer）**：
  - 完整核算包含 Top-N 排序、LIMIT 与 `SQL_CALC_FOUND_ROWS` 的查询代价；
  - 深度支持多表与嵌套 `EXISTS` 子查询物化，以及半连接（Semi-join）Materialization 与 `FirstMatch` 策略选择；
  - 精细区分流式与临时表聚合/`GROUP BY` 计算成本；
  - 引入懒加载分阶段 Agent 生命周期，静态审计零连接消耗。
- **成本驱动的候选索引推荐**：
  - 基于谓词选择率与执行路径智能合成候选 B-Tree 索引；
  - 支持 `IN (...) ORDER BY ... LIMIT n` 场景下前缀过滤优先与排序优先复合索引的竞争评估；
  - 报告中完整保留候选索引的评估证据链（`evaluated_baseline_best`、`evaluated_improved` 等）。
- **PostgreSQL 16 & 17 双版本支持**：
  - 独立的生产级流水线（`pkg/postgresql/`），内置 193 项规则；
  - 基于 HypoPG 的会话隔离 What-If 假设索引验证流水线，确保零目录残留与零锁表风险；
  - 建立跨方言源码测试覆盖账本（`tests/postgresql/source_coverage/`），跟踪 1,997 个用例。
- **缓存与并发基础设施**：
  - 通用有界线程安全 LRU 缓存（`internal/cache`）；
  - 引入快照指纹与 singleflight 请求防击穿机制；
  - 严格通过 Go 竞态检测器，实现 0 数据竞态（Data Race）。
- **交付物、示例与双语体系**：
  - Docker MySQL 容器化交互式 Web 演示程序与端到端自动化冒烟测试（`examples/docker_mysql`）；
  - 90 分钟 MySQL Soak 高压长稳测试套件（`tests/soak/mysql`）；
  - 完整的 OpenAPI 3.0 数据模型规范（`docs/openapi.yaml`）；
  - 全方位中英文双语技术文档（`docs/` 与 `docs/zh-CN/`）。

### 变更 (Changed)
- **Go 模块导入路径迁移**：模块路径正式迁移为 `github.com/mgtv-tech/sql-gunyu`（原为 `git.imgo.tv/ft/sql-gunyu`）。
- **Go 最低版本要求**：支持 Go 1.22 及以上版本。
- **构建环境要求**：MySQL 模块全面支持纯 Go 编译（`CGO_ENABLED=0`）；PostgreSQL 模块因依赖底层解析器需启用 CGO（`CGO_ENABLED=1`）。

### 修复 (Fixed)
- 修复子查询与虚拟表在关系绑定（relation binding）和 EXPLAIN 解码时的信息缺失问题。
- 修复相关标量子查询估算和覆盖索引投影计算问题。
- 修复 MySQL 5.7 传统 EXPLAIN 解码器及版本感知元数据采集逻辑。
- 修复 HypoPG 复合候选索引创建部分失败时的异常捕获与会话清理回退机制。

### 安全 (Security)
- 严格遵循只读权限原则：仅执行目录查询与只读 `EXPLAIN`（**绝不执行 `EXPLAIN ANALYZE`**）。
- 任何业务 SQL、重写建议 SQL 或优化 DDL 绝不在目标数据库实际执行。
- 强制引入残留物审计与安全校验机制（`SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1`）。

---

## [v0.3.1] - 2026-10-12

### 修复 (Fixed)
- 修复查询分析过程中 EXPLAIN 信息偶发缺失的问题。

---

## [v0.3.0] - 2026-09-28

### 新增 (Added)
- PostgreSQL 支持 `MessageRef` 消息引用与离线多语言二次渲染。
- MySQL 引入诊断协调器（Diagnostic Coordinator）与内置规则集。
- 结构化关系引用与多库 Agent 适配支持。
