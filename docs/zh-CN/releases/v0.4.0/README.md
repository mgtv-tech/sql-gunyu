# SQL GunYu v0.4.0 版本发布说明

> 发布日期：2026-11-26<br>
> 模块路径：`github.com/mgtv-tech/sql-gunyu`<br>
> Git 基线：`v0.3.1` -> `v0.4.0`（提交 Commit：`41838e6` / `7a473a2`）<br>
> 完整质量报告：[TEST_REPORT.md](TEST_REPORT.md) | [English Version](../../releases/v0.4.0/README.md)

---

## 一、版本概述与里程碑亮点

`sql-gunyu` v0.4.0 是系统架构与核心能力的重大里程碑版本。本次发布正式确立了 **v2 统一公共分析契约**，全面落地面向生产环境的 **PostgreSQL 16/17 双版本支持**（搭载会话隔离的 HypoPG 原生 What-If 评估流水线），完成了 **MySQL 全查询优化器（Whole-Query Optimizer）与成本驱动索引推荐引擎** 的深度重构，抽取了 **通用有界 LRU 缓存与 singleflight 并发去重机制**，并交付了开箱即用的 **Docker 端到端交互式演示环境（Demo）** 与完整的技术双语文档矩阵。

### 核心亮点

- **公共分析契约（v2）**：两个方言共用 `analysis.AnalyzeResult`，支持五级诊断、动态诊断策略和多语言消息。
- **MySQL 全查询代价优化器**：引入懒加载分阶段 Agent 生命周期，全面支持 Top-N 排序、LIMIT、`SQL_CALC_FOUND_ROWS`、多表/嵌套 `EXISTS` 物化、Semi-join Materialization、FirstMatch 以及分组/聚合的整查询代价核算。
- **成本驱动的候选索引推荐**：基于谓词选择率与访问路径仿真生成候选索引，对比基线计划与候选方案的相对模型收益，支持 `IN` 谓词下 filter-first 与 order-first 复合索引的竞争评估与证据溯源。
- **PostgreSQL 16 / 17 原生引擎**：正式支持 PG 16 与 PG 17，内置 193 项审计规则，基于 HypoPG 扩展提供会话级隔离且零残留的 What-If 假设索引验证，并通过 1,997 项跨方言用例覆盖账本（`source_coverage`）跟踪对齐。
- **通用有界 LRU 缓存与并发安全**：线程安全的高效 LRU 缓存，配合快照指纹与 singleflight 并发防击穿机制，高并发压测下实现 0 Data Race（无竞态条件）。
- **工程交付与长稳保障**：提供容器化交互式 Web 演示（`examples/docker_mysql`），通过 90 分钟 MySQL 持续高压 Soak 长稳测试（`tests/soak/mysql`），以及公开 API 高并发性能基准验证。
- **仓库迁移与标准化**：Go Module 模块路径正式迁移为 `github.com/mgtv-tech/sql-gunyu`。

---

## 二、破坏性变更与迁移指南 (Breaking Changes)

### 2.1 Go 模块路径迁移
模块导入路径已正式更新为开源仓库路径：
- **旧路径**：`git.imgo.tv/ft/sql-gunyu`
- **新路径**：`github.com/mgtv-tech/sql-gunyu`

#### 迁移建议：
更新项目的 `go.mod` 文件及所有引用包名：
```bash
go mod edit -replace git.imgo.tv/ft/sql-gunyu=github.com/mgtv-tech/sql-gunyu@v0.4.0
# 或直接获取新模块：
go get github.com/mgtv-tech/sql-gunyu@v0.4.0
```

### 2.2 公共分析报告（v2）

MySQL 和 PostgreSQL 的 `Analyze`、`AnalyzeStatic` 均返回 `(*analysis.AnalyzeResult, error)`。`analysis.Report` 是同一 Go 类型的别名，对应的 OpenAPI schema 名为 `AnalysisReport`。[OpenAPI 定义](../../../openapi.yaml)

### 2.3 Go 与 JSON 中的严重级别

Go 中使用 `issue.Severity.Level()` 比较等级，0 到 4 依次对应 `INFO`、`NOTICE`、`WARNING`、`ERROR`、`CRITICAL`。公开 JSON 使用这些大写字符串。解码器会拒绝数字形式的 `severity`。

将分析结果传给以下函数时，一条严重级别为 `CRITICAL` 的诊断会输出 `4 "CRITICAL"`。

```go
package audit

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func writeSeverities(w io.Writer, report *analysis.AnalyzeResult) error {
	for _, issue := range report.Issues {
		label, err := json.Marshal(issue.Severity)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "%d %s\n", issue.Severity.Level(), label); err != nil {
			return err
		}
	}
	return nil
}
```

### 2.4 CGO 构建环境要求
- **MySQL 方言**：原生纯 Go 实现，全面支持 `CGO_ENABLED=0` 零 CGO 编译与运行。
- **PostgreSQL 方言**：由于依赖原生底层解析器（`libpg_query`），构建时需要 `CGO_ENABLED=1` 并具备标准 C 编译器（gcc/clang）。
- **Go 语言版本要求**：Go 1.22 及以上。

---

## 三、核心特性与改进详解

### 3.1 MySQL 引擎与全查询优化器
- **分阶段懒加载 Agent 生命周期**：连接采用按需初始化机制，静态语法与 AST 审计完全在本地离线执行，零数据库连接开销；在线元数据与 EXPLAIN 采集按需触发。
- **整查询代价核算（Whole-Query Work & Cost）**：
  - 精准建模带有 `LIMIT` 的 Top-N 排序代价，科学评估“前缀过滤优先”与“排序优先”复合索引的收益权衡；
  - 严谨核算 `SQL_CALC_FOUND_ROWS` 导致的全局扫描开销；
  - 深度支持嵌套/多表 `EXISTS` 子查询物化成本评估，以及半连接（Semi-join）Materialization 与 `FirstMatch` 策略选择；
  - 精细区分流式（streaming）与临时表（temporary table）`GROUP BY` 及聚合计算代价。
- **成本驱动的候选索引推荐**：
  - 依据谓词选择率、连接键与排序字段智能合成候选 B-Tree 索引；
  - 在统一模型中评估候选索引的访问路径与相对模型代价收益；
  - 在输出报告中完整保留候选索引的评估证据链（如 `evaluated_baseline_best`、`evaluated_improved`、`not_evaluable_*`）。
- **统计信息与前缀采样**：
  - 支持索引前缀不同值数（cardinality）按需采样，无需全表扫描用户数据；
  - 提供频次采样能力，精准识别数据倾斜场景。
- **广泛的版本兼容性**：实测覆盖 MySQL 5.7.44、8.0.45、8.0.46、8.4.10 与 8.4.13，包含低版本传统 EXPLAIN 解码器与版本感知型元数据采集机制。

### 3.2 PostgreSQL 16 & 17 原生引擎
- **解耦的独立方言流水线**：PostgreSQL 模块（`pkg/postgresql/`）完全独立实现，不复用或依赖任何 MySQL 引擎私有逻辑。
- **HypoPG What-If 假设索引流水线**：
  - 基于 HypoPG 扩展在独立的只读会话内创建虚拟索引；
  - 通过原生 `EXPLAIN`（不带 ANALYZE）精准获取优化器真实评估，零磁盘写开销与目录污染；
  - 具备复合索引部分失败的自动容错与回退能力；
  - 严格的零残余保障：在请求结束时确定性清理所有虚拟索引，已通过生产审计验证。
- **193 项深度审计规则**：
  - 涵盖 AST 语法结构、执行计划算子诊断、统计信息与系统目录健康检查；
  - 生产级关键 DDL 风险治理（表级排他锁、表重写、复制标识符 replica identity 检查）；
  - 丰富的高级索引形态（JSONB GIN、Trigram 模糊匹配、部分索引与表达式索引）。
- **跨方言源码覆盖账本（Source Coverage）**：
  - 建立自动化测试覆盖账本（`tests/postgresql/source_coverage/`），持续跟踪 1,997 项测试用例（已覆盖 1,011 项、能力差异 333 项、范围外 415 项、MySQL 专属 238 项）。

### 3.3 缓存、确定性与并发安全
- **通用有界 LRU 缓存**：提取出通用的线程安全有界 LRU 缓存机制（`internal/cache`），严格限制内存占用；
- **快照指纹与 singleflight 并发去重**：针对高并发场景下的相同元数据与统计信息请求进行防击穿合并；
- **并发安全性**：通过 Go 竞态检测器（`go test -race ./...`）严格检验，高并发场景下 0 竞态；
- **输出完全确定性**：消除因 map 遍历无序、内存指针地址或运行时时间戳导致的报告差异。

### 3.4 生产安全与最小权限原则
- **严格只读边界**：分析过程中仅读取系统目录与执行 `EXPLAIN`，**严禁执行 `EXPLAIN ANALYZE`**；
- **零执行业务 SQL**：用户传入的业务 SQL、建议重写的 SQL 及优化建议 DDL 绝不在目标库实际执行；
- **残留物审计与安全校验**：配置 `SQL_GUNYU_POSTGRES_VERIFY_RESIDUE=1`，确保无临时表、无残留对象遗留。

### 3.5 交付物、示例与双语文档
- **Docker MySQL 交互式演示应用（`examples/docker_mysql`）**：
  - 提供开箱即用的 Web 界面，直观演示单条 SQL 分析、DDL 审计与索引推荐；
  - 内置完整的端到端自动化冒烟脚本（`smoke.sh`），在 512MB 内存严格受限环境下通过全部验证。
- **全方位双语技术文档**：
  - 架构白皮书、公共 API 规范、测试规范及安全权限说明已全面提供中英文双版本（`docs/` 与 `docs/zh-CN/`）；
  - 规则参考手册：详尽收录 66 项 MySQL 规则与 193 项 PostgreSQL 规则的正反例对比与排查修复建议；
  - 完整的 OpenAPI 3.0 数据模型规范（`docs/openapi.yaml`）。

---

## 四、支持数据库版本矩阵

| 数据库方言 | 官方声明支持范围 | 实测精确版本 | 测试覆盖形态 |
|---|---|---|---|
| **MySQL** | 5.7+ | `5.7.44`、`8.0.45`、`8.0.46`、`8.4.10`、`8.4.13` | 离线 Fixture 基线、实库冒烟、多版本矩阵、90 分钟长稳压测、Docker Demo |
| **PostgreSQL** | 16 与 17 | `16.14`、`16.16`、`17.10`、`17.12` | 离线 Fixture 基线、实库冒烟、多版本矩阵、HypoPG 1.4.5 What-If、零残留物审计 |

---

## 五、质量门禁与测试总览

依据 [测试质量架构规范](../../../testing.md)，本版本设立的 **10 大发布质量门禁全部通过（`PASS`）**，离线测试项 **0 Skip（零跳过）**：

| 门禁编号 | 测试类别 | 属性 / 要求 | 状态 | 核心说明 |
|---|---|---|---|---|
| **01** | 离线基础门禁与公共契约 | 离线 / 必须通过 | `PASS` | `make ci-fast`、公共契约测试通过，0 Skip |
| **02** | MySQL 离线专项验收 | 离线 / 必须通过 | `PASS` | 代价模型与 What-If 回归套件全数通过，0 Skip |
| **03** | MySQL 实库集成与索引校准 | 实库 / 必验 | `PASS` | 实测覆盖 5.7.44、8.0.45、8.4.13，全部子阶段通过 |
| **04** | PostgreSQL 离线专项与覆盖账本 | 离线 / 必须通过 | `PASS` | 10 个子阶段与用例覆盖账本一致性核验通过，0 Skip |
| **05** | PostgreSQL 实库与 HypoPG 门禁 | 实库 / 必验 | `PASS` | PG 16.14/16.16 与 17.10/17.12 实测通过，0 Skip |
| **06** | 并发竞态（Race）与确定性 | 离线 / 必须通过 | `PASS` | `make test-race` 并发检测通过，0 Data Race，0 Skip |
| **07** | MySQL 长稳压测（Soak Test） | 实库 / 重点建议 | `PASS` | 在 MySQL 8.0.46 上连续高压运行 90 分钟，零泄露 |
| **08** | SQL 分析 API 性能基准 | 公共 API / 负载 | `PASS` | 覆盖 1、5 及 12 并发混合压测窗口，表现稳健 |
| **09** | 生产安全、只读边界与零残留物 | 全面 / 必须通过 | `PASS` | 只读路径与清理残余审计全数通过（7/7 PASS） |
| **10** | Docker Demo 冒烟与文档一致性 | 交付物 / 必须通过 | `PASS` | 容器端到端冒烟成功，OpenAPI/双语文档校验通过 |

完整测试证据与详细分析记录请参阅 [v0.4.0 发布测试报告](TEST_REPORT.md)。

---

## 六、已知限制与模型边界说明

1. **模型代价语义说明**：MySQL 内部代价估算主要用于在相同查询范围内比对候选索引与访问路径的相对优劣，**并不代表数据库原生优化器的绝对代价数值**，亦不保证物理执行耗时会按相同比例下降。
2. **PostgreSQL 独立代价模型**：当前版本的 PostgreSQL What-If 评估依赖原生的 HypoPG 扩展执行；开发团队自主研发的 PG 代价模型实验目前仍在 `dev/pg_cost_model` 分支持续演进中。
3. **参数化 SQL 边界**：对于未绑定实际字面值的参数化占位符（如 PostgreSQL 中的 `$n`，或 MySQL 中未提供参数值的 `?`），系统将降级执行静态 AST 语法审计，因真实的执行计划分析依赖确定的字面值以评估选择率。

---

## 七、致谢

感谢为本次发布贡献代码、参与架构设计、提供用例反馈和进行严格测试验证的所有团队成员与开源贡献者！
