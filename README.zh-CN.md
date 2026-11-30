# SQL GunYu

[English](README.md) | **简体中文**

[![CI](https://github.com/mgtv-tech/sql-gunyu/actions/workflows/ci.yml/badge.svg)](https://github.com/mgtv-tech/sql-gunyu/actions/workflows/ci.yml)
[![PostgreSQL Integration](https://github.com/mgtv-tech/sql-gunyu/actions/workflows/postgresql-integration.yml/badge.svg)](https://github.com/mgtv-tech/sql-gunyu/actions/workflows/postgresql-integration.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/mgtv-tech/sql-gunyu.svg)](https://pkg.go.dev/github.com/mgtv-tech/sql-gunyu)
[![Go Report Card](https://goreportcard.com/badge/github.com/mgtv-tech/sql-gunyu)](https://goreportcard.com/report/github.com/mgtv-tech/sql-gunyu)
[![Latest Release](https://img.shields.io/github/v/release/mgtv-tech/sql-gunyu?color=brightgreen)](https://github.com/mgtv-tech/sql-gunyu/releases)
[![Go Version](https://img.shields.io/badge/Go-%3E%3D%201.22-00ADD8?logo=go)](go.mod)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](LICENSE)

`sql-gunyu` 是一个面向 **MySQL** 与 **PostgreSQL** 的高性能 SQL 审计与优化分析引擎。

提供 **Go 核心库** 与 **独立命令行工具（CLI）** 两种交付形态，结合 AST 语法树解析、数据库原生执行计划（`EXPLAIN`）与内部代价估算模型，提供生产级的规则审计、缺陷诊断与索引优化建议：

- 🚀 **研发门禁 (CI/CD)**：纯离线 AST 静态分析，零数据库连接即可通过 `sql-gunyu lint` 命令行或 Go SDK 在毫秒级识别语法缺陷与结构性反模式（如条件列包裹函数、前导通配符 LIKE、无 WHERE 条件更新/删除、NULL 比较陷阱等破坏索引可用性或存在安全风险的写法）。
- 🔍 **慢查分析与治理**：连库采集数据库原生执行计划（`EXPLAIN`）与表结构元数据，精准确认物理访问路径（如是否发生全表扫描、实际索引命中情况），并结合整查询代价模型智能推荐最优复合索引与覆盖索引，估算相对优化收益。
- 📊 **标准化结构报告**：支持国际化多语言（i18n）、分阶段执行状态与结构化诊断，方便无缝对接 Web 平台与监控告警。
- 🛡️ **生产级安全保障**：仅采集只读元数据与不带 `ANALYZE` 的只读 `EXPLAIN`，绝不执行业务 DML/DDL，也绝不自动应用任何优化建议。

## 体验 MySQL 分析

[Docker Demo](examples/docker_mysql/README.zh-CN.md) 把 MySQL、样例数据和分析网页打包到一个镜像。从仓库根目录构建一次镜像：

```bash
docker build -f examples/docker_mysql/Dockerfile -t sql-gunyu-demo:local .
```

之后一条命令即可启动：

```bash
docker run --rm -p 127.0.0.1:8080:8080 sql-gunyu-demo:local
```

打开 [localhost:8080](http://localhost:8080)，点击 **Analyze** 查看预填 SQL 的诊断、原生执行计划和索引建议。

## 环境支持

- **数据库**：
  - MySQL 5.7+
  - PostgreSQL 16 与 17（通过 `pkg/postgresql` 独立适配）
- **CLI 二进制（预编译发布）**：
  - 提供针对 Linux (amd64, arm64) 与 macOS (amd64, arm64) 的预编译单二进制文件。
  - 开箱即用，零外部运行依赖，**无需安装 Go 工具链或 C 编译器**。
- **Go 适配层（SDK）**：Go 1.22+
  - **MySQL 适配层**：纯 Go 实现，零 CGO 编译依赖。
  - **PostgreSQL 适配层**：因内嵌原生 `libpg_query` 解析引擎，需启用 CGO（依赖 gcc/clang 编译环境）。

## 目录

- [SQL GunYu](#sql-gunyu)
	- [体验 MySQL 分析](#体验-mysql-分析)
	- [环境支持](#环境支持)
	- [目录](#目录)
	- [安装与获取](#安装与获取)
		- [方式一：独立命令行工具 CLI（推荐用于 CI/CD 与批量扫描）](#方式一独立命令行工具-cli推荐用于-cicd-与批量扫描)
		- [方式二：Go 核心库](#方式二go-核心库)
	- [命令行工具 (CLI)](#命令行工具-cli)
		- [核心子命令](#核心子命令)
		- [命令行参数速查](#命令行参数速查)
		- [退出码与门禁规则](#退出码与门禁规则)
		- [CI/CD 流水线集成 (GitHub Actions)](#cicd-流水线集成-github-actions)
		- [注意事项与安全边界](#注意事项与安全边界)
	- [30 秒快速上手（Go 核心库）](#30-秒快速上手go-核心库)
	- [输入与输出效果展示](#输入与输出效果展示)
	- [核心使用场景](#核心使用场景)
		- [场景一：本地与 CI/CD 静态审计（无需连接数据库）](#场景一本地与-cicd-静态审计无需连接数据库)
		- [场景二：线上慢查完整诊断与索引推荐（连接 MySQL）](#场景二线上慢查完整诊断与索引推荐连接-mysql)
	- [如何消费分析报告](#如何消费分析报告)
	- [常用配置示例](#常用配置示例)
	- [多数据库支持（PostgreSQL 16 和 17）](#多数据库支持postgresql-16-和-17)
	- [架构设计与进阶文档](#架构设计与进阶文档)
	- [常见问题 (FAQ)](#常见问题-faq)
		- [Q1: 必须连接数据库才能运行吗？](#q1-必须连接数据库才能运行吗)
		- [Q2: 为什么有些问题没有给出推荐索引或改写 SQL？](#q2-为什么有些问题没有给出推荐索引或改写-sql)
		- [Q3: 推荐的 `CREATE INDEX` 可以自动执行吗？](#q3-推荐的-create-index-可以自动执行吗)
		- [Q4: 可以在高并发 API 服务中使用同一个 Agent 吗？](#q4-可以在高并发-api-服务中使用同一个-agent-吗)

---

## 安装与获取

### 方式一：独立命令行工具 CLI（推荐用于 CI/CD 与批量扫描）

从 GitHub [Releases](https://github.com/mgtv-tech/sql-gunyu/releases) 页面下载对应系统与架构的预编译压缩包及 `.sha256` 校验文件（发布标签如 `cli-v1.0.0`），校验后解压即可直接运行：

```bash
shasum -a 256 -c sql-gunyu-<platform>.tar.gz.sha256
tar -xzf sql-gunyu-<platform>.tar.gz
./sql-gunyu --version
```

若本地具备 Go 开发环境，亦可直接通过源码构建（需 Go 1.22+ 及 C 编译器用于编译 PostgreSQL 引擎）：

```bash
go build -o ./bin/sql-gunyu ./cmd/sql-gunyu
```

### 方式二：Go 核心库

在已有 Go 模块项目中，直接导入所需适配器（如 MySQL）：

```bash
go get github.com/mgtv-tech/sql-gunyu/pkg/mysql@v0.4.1
```

环境要求：
- Go 1.22 或更高版本。
- CGO 为可选要求：仅使用 MySQL 时为纯 Go 且零 CGO 依赖；使用 PostgreSQL 适配层时需启用 CGO 并具备 gcc/clang 编译环境。

---

## 命令行工具 (CLI)

`sql-gunyu` 命令行工具无需外部依赖，单二进制原生支持 MySQL 与 PostgreSQL 两种方言。

### 核心子命令

```bash
# 1. 离线规则静态审计 (lint)
./sql-gunyu lint --dialect mysql --in queries.sql --out audit.html --fail-on WARNING --lang zh

# 2. 连库慢查执行计划分析与索引建议 (analyze)
./sql-gunyu analyze --dialect postgresql --in slow.sql --out slow.json --dsn-env SQL_GUNYU_POSTGRES_DSN --lang zh
```

### 命令行参数速查

| 参数 | 说明 | 默认值 / 可选值 |
|---|---|---|
| `--dialect` | 数据库方言（**必填**） | `mysql` \| `postgresql` |
| `--in` | 输入 UTF-8 SQL 文件路径，或 `-` 代表标准输入（**必填**） | 如 `queries.sql` 或 `-` |
| `--out` | 输出审计报告路径（**必填**） | 如 `audit.html`, `slow.json` |
| `--format` | 报告格式 | `html` \| `json`（默认依据 `--out` 文件后缀自动推导） |
| `--fail-on` | 触发门禁拦截退出的严重级别阈值 | `INFO` \| `NOTICE` \| `WARNING` \| `ERROR` \| `CRITICAL` \| `none`（默认: `ERROR`） |
| `--lang` | 报告呈现语言 | `zh` \| `en`（默认: `en`） |
| `--dsn` | 数据库直连 DSN（仅 `analyze` 有效） | 在进程参数列表中可见 |
| `--dsn-env` | 存储数据库 DSN 的环境变量名（仅 `analyze` 有效） | 默认: `SQL_GUNYU_MYSQL_DSN` 或 `SQL_GUNYU_POSTGRES_DSN` |
| `--timeout` | 初始连接及单条语句执行超时期限（仅 `analyze` 有效） | `15s` |

### 退出码与门禁规则

CLI 通过进程退出码直接驱动 CI/CD 流水线状态：
- **`0`**：**审计通过**。分析正常执行完成，且未发现达到或超过 `--fail-on` 阈值的问题。
- **`1`**：**门禁阻断**。发现了达到或超过 `--fail-on` 阈值的问题（触发门禁卡点）。
- **`2`**：**审计未完成 / 异常**。参数错误、词法切分失败、网络连库中断或报告生成失败。

### CI/CD 流水线集成 (GitHub Actions)

以下 GitHub Actions 工作流步骤可在 Pull Request 中执行自动化静态门禁检测，并在拦截违规 SQL 的同时归档生成的 HTML/JSON 审计报告：

```yaml
steps:
  - uses: actions/checkout@v4

  # 若流水线具备 Go 环境可本地构建，亦可使用 curl/gh 下载预编译 Release
  - uses: actions/setup-go@v5
    with:
      go-version: '1.22.x'
  - run: go build -o "$RUNNER_TEMP/sql-gunyu" ./cmd/sql-gunyu

  - name: SQL 研发门禁审计
    run: '"$RUNNER_TEMP/sql-gunyu" lint --dialect mysql --in queries.sql --out "$RUNNER_TEMP/audit.json" --fail-on WARNING'

  - uses: actions/upload-artifact@v4
    if: always()
    with:
      name: sql-audit
      path: ${{ runner.temp }}/audit.json
      if-no-files-found: ignore
```

### 注意事项与安全边界

> [!NOTE]
> - **语句独立性约束**：输入文本根据方言引号规则和 PostgreSQL 标准字符串规范（含 `E'…'` 显式转义）切分为多条独立语句。遇会话控制指令（如 `USE`, `SET`, `BEGIN`, `COMMIT`, `LOCK` 等）将立即终止后续处理，避免跨语句隐式会话污染。
> - **报告敏感数据提示**：HTML 报告包含待测 SQL 原文；JSON 格式（`sql-gunyu-cli/v1`）中的规则证据也可能包含表名、列名及查询字面量。请根据企业的敏感数据治理规范妥善管理和存储生成的审计报告。

---

## 30 秒快速上手（Go 核心库）

将下面的离线 MySQL 审计示例保存为 `main.go`。

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql"
)

func main() {
	// 空 DSN 即可进行纯静态审计，无需启动数据库
	agent, err := mysql.NewAgent(context.Background(), "")
	if err != nil {
		log.Fatal(err)
	}
	defer agent.Close()

	res, err := agent.AnalyzeStatic(context.Background(),
		"SELECT id FROM users WHERE id = NULL",
		analysis.WithLanguage("zh"),
	)
	if err != nil {
		log.Fatal(err)
	}

	for _, issue := range res.Issues {
		fmt.Printf("[%s] %s: %s\n", issue.Severity, issue.Code, issue.Description.Text)
	}
}
```

在同一目录运行 `go run .`，可看到以下诊断。

```text
[CRITICAL] WHERE_COMPARE_NULL: 使用 = 或 != 与 NULL 比较总是返回 NULL，应改用 IS NULL 或 IS NOT NULL
```

---

## 输入与输出效果展示

针对一条线上慢查：
```sql
SELECT id, title, created_at FROM orders
WHERE tenant_id = 1001 AND status = 'PAID'
ORDER BY created_at DESC LIMIT 20;
```

以下示例节选了在线分析（`agent.Analyze`）返回的部分字段。

```json
{
  "summary": {
    "status": "COMPLETE",
    "issue_count": 1,
    "recommendation_count": 1,
    "conclusion": {
      "text": "模型估算为 orders 表新增复合索引可避免全表扫描与文件排序。"
    }
  },
  "issues": [
    {
      "code": "FULL_TABLE_SCAN",
      "severity": "ERROR",
      "title": { "text": "全表扫描" },
      "description": { "text": "表 orders 缺少合适索引，执行计划使用了 ALL 扫描。" }
    }
  ],
  "recommendations": [
    {
      "title": { "text": "为 orders 表添加复合索引" },
      "actions": [
        {
          "kind": "INDEX",
          "execution": {
            "availability": "AVAILABLE",
            "sql": "CREATE INDEX idx_tenant_status_created ON orders (tenant_id, status, created_at)"
          }
        }
      ],
      "benefit": {
        "status": "QUANTIFIED",
        "summary": {
          "text": "模型估算该方案可使查询成本降低约 84.5%，约改善 6.45 倍。这不是实际耗时预测，请在测试环境验证性能。"
        },
        "assessments": [
          {
            "basis": "INTERNAL_MODEL",
            "metrics": [
              {
                "metric": "MODEL_COST",
                "baseline": 1250.0,
                "candidate": 193.75,
                "reduction_percent": 84.5
              },
              {
                "metric": "ESTIMATED_ROWS_EXAMINED",
                "baseline": 100000.0,
                "candidate": 20.0,
                "reduction_percent": 99.98
              }
            ],
            "plan_changes": [
              {
                "kind": "ACCESS_METHOD",
                "access_method": {
                  "before": "ALL",
                  "after": "ref"
                }
              },
              {
                "kind": "USED_INDEXES",
                "used_indexes": {
                  "before": [],
                  "after": [
                    "idx_tenant_status_created"
                  ]
                }
              }
            ]
          }
        ]
      }
    }
  ]
}
```

> **💡 成本与收益解析**：
> - **整查询成本对比**：基准成本从 `1250.0` 降低至 `193.75`（降低约 84.5%）。
> - **扫描行数对比**：全表扫描从 `100,000` 行降至仅通过索引检索 `20` 行（降低 99.98%）。
> - **访问路径变化**：原计划全表扫描（`ALL`）转变为索引查找（`ref`），并在候选计划中实际命中了建议的复合索引。

---

## 核心使用场景

### 场景一：本地与 CI/CD 静态审计（无需连接数据库）

在代码提交、PR 流水线或本地预检时，无需任何真实的数据库环境即可进行毫秒级门禁拦截：

- **典型排查问题**：`SELECT *`、无 WHERE 条件的 UPDATE/DELETE、与 NULL 进行比较、向后不兼容的列引用、深度分页、字段函数包裹导致索引失效等。
- **调用入口**：
  - **独立命令行工具 CLI（推荐用于 CI/CD 与 Git Hook 门禁）**：
    ```bash
    ./sql-gunyu lint --dialect mysql --in queries.sql --out audit.html --fail-on WARNING --lang zh
    ```
  - **Go 核心库（适用于微服务集成与二次开发平台）**：使用空 DSN 创建 Agent，调用 `agent.AnalyzeStatic()`。

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql"
)

func main() {
	agent, err := mysql.NewAgent(context.Background(), "")
	if err != nil {
		log.Fatal(err)
	}
	defer agent.Close()

	sql := "SELECT * FROM orders WHERE DATE(created_at) = '2026-11-01'"
	result, err := agent.AnalyzeStatic(context.Background(), sql, analysis.WithLanguage("zh"))
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("检测到 %d 个静态问题:\n", len(result.Issues))
	for _, issue := range result.Issues {
		fmt.Printf("- [%s] %s: %s\n", issue.Severity, issue.Code, issue.Description.Text)
	}
}
```

---

### 场景二：线上慢查完整诊断与索引推荐（连接 MySQL）

连接真实数据库实例，结合表的实际行数、字段基数、现有索引和 MySQL 原生 `EXPLAIN`，生成复合索引建议并评估代价改善幅度。对带正向 `IN` 的单表 `ORDER BY ... LIMIT`，模型可以比较过滤优先和排序优先的键序，计入排序和按顺序提前停止的工作量。

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql"
)

func main() {
	dsn := os.Getenv("SQL_GUNYU_MYSQL_DSN")
	if dsn == "" {
		log.Fatal("请先配置环境变量 SQL_GUNYU_MYSQL_DSN")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 1. 创建 Agent（仅校验本地配置，连接在首次请求时懒加载）
	agent, err := mysql.NewAgent(ctx, dsn)
	if err != nil {
		log.Fatal(err)
	}
	defer agent.Close()

	sql := "SELECT id FROM users WHERE city = 'York' ORDER BY created_at DESC LIMIT 100"

	// 2. 执行综合分析（已自动包含静态审计 + 原生 EXPLAIN 采集 + 代价模型评估）
	result, analyzeErr := agent.Analyze(ctx, sql, analysis.WithLanguage("zh"))

	// 3. 生产实践：先保留并检查 result，再处理 analyzeErr
	// 即使部分在线阶段因权限等原因未完成，仍可能保留静态检查结论与采集到的原生计划
	if result != nil && result.Execution != nil {
		fmt.Printf("报告状态: %s (执行状态: %s)\n", result.Execution.ReportStatus, result.Execution.Status)

		if result.Execution.ReportStatus == analysis.ReportStatusAvailable {
			// 打印诊断问题
			for _, issue := range result.Issues {
				fmt.Printf("[%s] %s: %s\n", issue.Severity, issue.Code, issue.Description.Text)
			}

			// 打印优化建议与推荐 SQL
			for _, rec := range result.Recommendations {
				fmt.Println("【建议】", rec.Title.Text)
				for _, action := range rec.Actions {
					if action.Execution.Availability == "AVAILABLE" && action.Execution.SQL != "" {
						fmt.Println("  推荐 SQL:", action.Execution.SQL)
					}
				}
			}
		}
	}

	if analyzeErr != nil {
		log.Printf("分析未完全执行完毕 (已保留部分结果): %v", analyzeErr)
	}
}
```

**工程使用建议**：
1. **一站式获取全部数据**：`agent.Analyze()` 已经内嵌了静态规则与原生计划采集。其返回的 `result.Issues` 已包含所有静态规则问题，`result.Explain` 也包含了原生 EXPLAIN 表格行；调用一次即可获取全量诊断，无需自行分别调用 `Explain()` 或 `AnalyzeStatic()` 进行拼装。
2. **连接生命周期**：建议在应用中长生命周期复用 `Agent` 实例。`NewAgent()` 采用懒加载，构造时不会发生阻塞的网络握手；每次分析请传入带超时的 `Context`。

---

## 如何消费分析报告

`Analyze` 返回的 `*analysis.AnalyzeResult` 采用自包含的树状设计，消费主要关注以下几项：

| 字段路径 | 类型 | 说明与集成方式 |
|---|---|---|
| `result.Issues` | `[]*Issue` | 审计出的问题列表。使用 `issue.Code` 作机器判定，展示 `issue.Description.Text` 给用户。 |
| `result.Recommendations` | `[]Recommendation` | 优化建议。当包含可执行 SQL 时，通过 `rec.Actions[].Execution.SQL` 获取推荐语句。 |
| `result.Assessment.Evaluations` | `[]EvaluationReport` | 代价估算场景对比。`comparison.cost.model_cost_reduction_percent` 记录整体收益百分比。 |
| `result.Execution` | `*ExecutionReport` | 分阶段执行状态。`execution.status` 表明整阶段是否为 `COMPLETED` 或 `PARTIAL`。 |
| `result.Explain` | `*ExplainResult` | 同次采集的原生传统 EXPLAIN 表格行。前端展示直接遍历 `result.Explain.Rows`。 |

MySQL 使用索引前缀的不同值数估算已有索引与假设索引的查找成本。宽前缀可回退到目录统计或较短前缀。[索引前缀采样基数](docs/zh-CN/api.md#索引前缀采样基数)

MySQL 会保留缺少条件探测证据的嵌套 FirstMatch 独立 what-if 对比。选中的方案仅供定性审阅，不发布量化收益或建索引 SQL。

MySQL 有序嵌套 `EXISTS` 支持在单次分析中使用同一份冻结数据的前缀命中、未命中探测计数及可选的物化构建计数。[请求级前缀观测](docs/zh-CN/api.md#有序探测观测)

> ⚠️ **关于代价估算的特别说明**：
> 1. **相对收益指标**：模型成本降低率（如降低 80%）基于统一内部成本模型估算，用于对比不同候选方案的优劣，**不等于**线上物理执行耗时会严格缩短对应比例。
> 2. **方案整体归因**：当推荐方案包含多个索引时，预估收益属于方案的整套动作，不可将各个单索引独立估算相加。
> 3. **安全第一**：本库生成的推荐 SQL 仅供开发与 DBA 审查，切勿在未经验证的情况下全自动应用到生产库。

---

## 常用配置示例

PostgreSQL 请求可通过 RequestOption 设置 `RequestOptions.RuleNames`：nil 使用默认规则，空列表不选择规则。
connected 模式显式选择时，需要包含 `PG.INDEX_RECOMMENDATION` 才运行普通索引候选和 what-if；
禁用规则或建议后，报告合并不会重新添加它们。static、runtime-plan 和 DDL 的适用边界见
[请求级选项](docs/zh-CN/api.md#请求级选项-request-options)。

无需使用复杂的全局变量，所有规则策略、行数阈值与模型参数均通过 `mysql.DefaultAgentConfig()` 配置并冻结保护：

```go
package main

import (
	"context"
	"log"
	"os"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql"
)

func main() {
	// 获取开箱即用的默认配置
	config := mysql.DefaultAgentConfig()

	// 1. 关闭特定规则（例如：允许业务代码写 SELECT *）
	config.RulePolicy.DisabledRules = map[string]bool{
		"sql_style.select_star": true,
	}

	// 2. 调整大表与大扫描行数告警阈值（下界包含）
	config.DiagnosticPolicy.Thresholds.LargeTableRows = 100_000 // 表行数超 10 万定义为大表
	config.DiagnosticPolicy.Thresholds.LargeScanRows = 10_000   // 扫描超 1 万行报警

	// 3. 提升特定问题的严重级别覆盖
	config.DiagnosticPolicy.Severity.Overrides["FULL_TABLE_SCAN"] = analysis.SeverityCritical

	// 4. 应用配置构建 Agent
	agent, err := mysql.NewAgent(
		context.Background(),
		os.Getenv("SQL_GUNYU_MYSQL_DSN"),
		mysql.WithResolvedAgentConfig(config),
		mysql.WithDefaultLanguage("zh"), // 默认输出中文
	)
	if err != nil {
		log.Fatal(err)
	}
	defer agent.Close()
}
```

---

## 多数据库支持（PostgreSQL 16 和 17）

除 MySQL 外，`sql-gunyu` 还通过 `postgresql.NewAnalysisAgent` 提供了对 **PostgreSQL 16 和 17** 的独立适配器：

- 实现统一的 `pkg/analysis.Agent` 接口；阶段失败时保留已完成的诊断和原生计划证据。
- 构造时只做本地校验，在线方法首次调用时连接，也可显式调用 `Connect(ctx)`；支持静态/动态规则 profiles，以及显式启用的元数据缓存，见 [API 说明](docs/zh-CN/api.md)。
- 语法解析基于 `pg_query_go`，编译时需要 CGO 支持。
- PostgreSQL 在权限不足、缺统计、取消和超时边界保留已完成诊断与目录事实，明确报告阶段原因，不执行调用方 DML。
- PostgreSQL 的 what-if 仅使用 HypoPG，通过当前数据库的专用会话评估。HypoPG 默认关闭，此时保留原生 EXPLAIN 和诊断并跳过 what-if。
- HypoPG 报告关联提交的索引设计与评估，并标明候选 EXPLAIN 中采用假想索引或物理索引的节点路径。
- PostgreSQL 表达式诊断区分自连接操作数，并记录可证明的布尔分支来源；原生归属不明时保留独立诊断。
- 每个 HypoPG 场景保留采用情况、规划成本方向或无法评估的原因。出现可恢复错误时，会话清理成功后仍可查看已完成的比较。
- 组合采用两个假想索引且整句规划成本低于基线及可比较的单项时，可生成一条量化咨询建议。
- HypoPG 可以分别比较窄索引、覆盖索引和替代等值或范围键序。JOIN、自连接和子查询的候选保留来源别名和查询块，报告标明因搜索预算而未评估的设计。
- 集成测试使用专用的可丢弃库连接串 `SQL_GUNYU_POSTGRES_TEST_DSN`。
- 详细调用方式与专项扩展（`AnalyzeDDL`、`AnalyzeDDLBatch`、`AnalyzeRuntimePlan`）请查阅 [公共 API 规范文档](docs/zh-CN/api.md)。

---

## 架构设计与进阶文档

如果你需要深入了解底层优化器机制、拓展自定义规则或集成到专有数据平台，请参阅以下专项文档：

- 💡 **可运行代码示例**：
  - [示例工程导航 (静态审计、MySQL 连接分析、PG 治理)](examples/README.zh-CN.md)
- 🏛️ **系统全景架构**：
  - [SQL GunYu 顶层架构白皮书](docs/zh-CN/architecture.md)
- 📖 **规则体系总览**：
  - [规则体系总览与导航](docs/zh-CN/rules/README.md)
  - [MySQL 规则参考字典 (66 项子规则)](docs/zh-CN/rules/mysql_rules.md)
  - [PostgreSQL 规则参考手册 (193 项规则)](docs/zh-CN/rules/postgresql_rules.md)
  - [规则策略与阈值配置指南](docs/zh-CN/rules/configuration_guide.md)
- ⚙️ **API 规范与开发文档**：
  - [公共 API 规范与生命周期详解](docs/zh-CN/api.md)
  - [命令行工具 (CLI) 设计与契约规范](docs/zh-CN/changes/command-line-interface/DESIGN.md)
  - [OpenAPI 3.0 数据模型定义](docs/openapi.yaml)
- 🧠 **优化器算法与代价模型**：
  - [成本驱动的索引推荐设计方案](docs/zh-CN/changes/cost-driven-index-recommendation/DESIGN.md)
  - [候选组合搜索与整查询代价模型实现](docs/zh-CN/changes/cost-driven-index-recommendation/IMPLEMENTATION.md)
  - [PostgreSQL 与 MySQL 索引推荐与全局组合搜索对比](docs/zh-CN/postgresql/index_recommendation_comparison.md)
- 🧪 **测试规范与环境安全**：
  - [生产环境权限与安全边界说明](docs/zh-CN/security_and_permissions.md)
  - [完整测试架构与测试安全规范](docs/zh-CN/testing.md)
  - [MySQL 测试套件说明](tests/mysql/README.zh-CN.md)
- 🚀 **版本发布与更新日志**：
  - [更新日志](CHANGELOG.zh-CN.md)

---

## 常见问题 (FAQ)

### Q1: 必须连接数据库才能运行吗？
**不需要**。传入空 DSN `mysql.NewAgent(ctx, "")` 并调用 `agent.AnalyzeStatic(ctx, sql)` 即可使用纯 AST 静态审计功能，全程零网络 IO、毫秒级响应，非常适合 CI/CD 流程。

### Q2: 为什么有些问题没有给出推荐索引或改写 SQL？
本库严格遵循**“语义等价与安全优先”**原则：
- 很多隐患（如多表关联缺少外键条件、隐式转换、带函数的列查询）属于业务逻辑缺陷或风险预警，盲目改写无法保证结果集等价，因此只输出解释性建议。
- 索引推荐只在证实存在明显收益、且不会产生严重冗余索引时生成；当元数据统计不足以证明收益时，绝不输出盲目建议。

### Q3: 推荐的 `CREATE INDEX` 可以自动执行吗？
**绝不可盲目自动执行**。
- 建议 SQL 是供研发人员与 DBA 审查的专业建议。
- 新增索引会带来写放大、存储成本上升以及潜在的优化器计划变更。务必结合业务读写比例评估，并在测试环境验证后再上线。

### Q4: 可以在高并发 API 服务中使用同一个 Agent 吗？
**可以且推荐复用**。
- Agent 维护支持并发的表统计和代价评估缓存。MySQL 5.7 默认每表最多缓存 40,000 行原始样本。
- 对每个 HTTP/RPC 请求，只需传入该请求自带的 `context.Context`（附带超时控制），不要为每个请求重复创建 Agent。
