# 10 - Docker Demo 端到端冒烟与文档一致性测试报告

> 返回总报告：[TEST_REPORT.md](../TEST_REPORT.md)

## 基本信息

| 字段 | 内容 |
| --- | --- |
| 当前状态 | `PASS` |
| 执行时间 | 2026-11-26 17:14–18:12 PST |
| Git Commit | `41838e6`（含实测工作区改动） |
| Docker 版本 / 镜像 Tag | 客户端与服务端均为 `24.0.2`，Docker Desktop，镜像 `sql-gunyu-demo:rerun-h1uxcy`（`linux/arm64`） |
| 容器内 MySQL 版本 | `8.4.10` |
| Go 工具链 | 本机 `go1.25.10 darwin/arm64`，容器构建阶段 `go1.22.12` |

## 测试目标与验收标准

- `examples/docker_mysql` 单元测试（`web_test.go`）全部通过。
- Docker 镜像可从当前代码一次构建成功。
- `./examples/docker_mysql/smoke.sh` 全流程通过：
  - 容器在 512MB 内存限制下正常就绪，记录冷启动耗时与空载内存；
  - 首页包含预期样本表行数、建表语句与预设 SQL 切换入口；
  - 中英文 `/analyze` 请求返回 `COMPLETED`，包含预期静态告警（如 `WHERE_OP_ON_COLUMN`、`SELECT_STAR`）、原生 `EXPLAIN` 计划、组合索引建议及 `MODEL_COST` 相对下降评估；
  - 退出时容器与卷自动清理。
- 公开文档与实际代码/契约一致：
  - `README.md` / `README.zh-CN.md`（支持版本、安装与快速开始示例）；
  - `docs/api.md` / `docs/zh-CN/api.md` / `docs/openapi.yaml`；
  - `docs/rules/mysql_rules.md` / `docs/zh-CN/rules/mysql_rules.md` / `docs/rules/configuration_guide.md`。

## 标准执行命令

```bash
# 1. Docker Demo Go 单元测试
go test ./examples/docker_mysql/... -count=1

# 2. 构建 Demo 镜像
docker build -f examples/docker_mysql/Dockerfile -t sql-gunyu-demo:rerun-h1uxcy .

# 3. 执行端到端冒烟脚本
./examples/docker_mysql/smoke.sh sql-gunyu-demo:rerun-h1uxcy
```

## 执行结果汇总

| 检查项 | 命令 / 方式 | 状态 | 关键指标 / 备注 |
| --- | --- | --- | --- |
| Demo Web 单元测试 | `go test ./examples/docker_mysql/... -count=1 -v`；另用 `-json` 统计 | `PASS` | 6 个顶层测试、38 个子测试均通过，0 失败，0 Skip |
| Docker 镜像构建 | `docker build -f examples/docker_mysql/Dockerfile -t sql-gunyu-demo:rerun-h1uxcy .` | `PASS` | 构建成功，25.210 秒，命中本地 BuildKit 缓存。镜像大小 839,717,924 B（约 840 MB） |
| 容器端到端冒烟 | `./examples/docker_mysql/smoke.sh sql-gunyu-demo:rerun-h1uxcy` | `PASS` | 512 MiB 限额，24 秒就绪，空载 213.1 MiB，脚本退出码 0，容器及匿名卷已清理 |
| README / API / OpenAPI 一致性 | 提取 README 示例编译执行，核对 Go 签名、OpenAPI 和实测响应 | `PASS` | 中英文 README 的 8 个示例编译通过，4 个离线示例执行通过。6 个公开入口的签名、响应模型及 Demo JSON 必填字段核对通过 |
| 规则与配置文档一致性 | `DefaultRuleCatalog()`、`DefaultRulePolicy()`、实测报告及配置示例编译 | `PASS` | 中英文规则手册各 66 个规则名匹配；Demo 的 3 种诊断级别匹配。配置指南示例编译通过，34 项参数表默认值核对通过 |

## 详细证据与异常分析

- 镜像 ID 为 `sha256:c28011ef11ae38f322201eb76d2b77071724981b321cdcf6ab5cb764870e0f46`。实测冷启动为新容器首次初始化样本库。脚本未返回可选的 cgroup 峰值指标。
- 首页通过四张样本表行数（5,000 / 2,000 / 120,000 / 180,000）、建表语句及预设切换入口检查。
- 中英文默认 SQL 均返回 `COMPLETED`，命中 `SELECT_STAR` 和 `WHERE_OP_ON_COLUMN`，推荐组合索引 `(tenant_id, status, created_at)`。`MODEL_COST` 为 `COMPARABLE`，从 13,830.92 降至 75.36，模型相对降幅 99.46%。原生 EXPLAIN 对 `orders` 返回 `ALL`、`Using where; Using filesort`，估算扫描 119,942 行。
- 主键点查使用 `PRIMARY`，无索引建议。该响应为 `PARTIAL`，`COST` 阶段为 `SKIPPED / COST_NOT_EVALUABLE`，符合该点查在脚本中的断言范围。三表 JOIN 返回 `COMPLETED`，包含三条原生计划行。
- 冒烟时仅向原脚本提供采集容器、卷 ID 和 HTTP 响应的命令包装。退出后分别查询 Docker 容器列表和卷列表，确认本次创建的两个对象均已移除。
- **Smoke 脚本关键输出**：

```text
Fresh container ready in 24 seconds
Idle memory: 213.1MiB / 512MiB
Smoke exit: 0
```

### 文档核对结果

1. [OpenAPI](../../../../openapi.yaml) 的两个方言共 6 个入口与 Go 签名对应，`Analyze` / `AnalyzeStatic` 引用 `AnalysisReport`，`Explain` 引用 `AnalysisExplainResult`。177 个 schema 的本地引用全部可解析，4 份 Demo 实测响应逐层核对已声明字段，必填项、类型和枚举均匹配。
2. [英文 API](../../../../api.md)、中文 API 及中英文 README 将静态审计限定于 AST 可证明的事实。示例的模块路径与 go.mod 一致，两种语言的静态快速开始均得到预期诊断。
3. [英文规则手册](../../../../rules/mysql_rules.md)与[中文规则手册](../../../rules/mysql_rules.md)各含 66 个注册规则名。实测 `SELECT_STAR` 与 `WHERE_OP_ON_COLUMN` 为 `NOTICE`，`orders` 的 `FULL_TABLE_SCAN` 为 `ERROR`，与手册对应触发条件一致。
4. [配置指南](../../../../rules/configuration_guide.md)中的 MySQL 和 PostgreSQL 片段组合后编译通过。两份参数表共 34 项默认值与实测策略匹配。

公共 JSON、OpenAPI、规则目录及 PostgreSQL 发布文档的 8 个定向测试、4 个版本测试均通过，0 Skip。本轮原始输出位于本机 `/private/tmp/sg-release.h1UXCy/`。

## 结论与回填摘要

- **本项结论**：`PASS`。Demo 单测、镜像构建、容器冒烟及工作区公开文档一致性核对通过。
- **主报告已同步**：门禁状态、Demo 指标、文档差异、Skip 与未执行项。本轮只填写测试报告，无源码、Golden、Fixture、阈值、超时或 Skip 配置变更。
- **验证范围**：Demo 使用镜像内 MySQL 8.4.10；README 联库示例仅编译。未执行远程安装、其他架构与无缓存镜像重建。
