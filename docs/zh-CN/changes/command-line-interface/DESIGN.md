---
title: 命令行工具 (CLI) - 设计与契约规范
status: 已实现；验收测试通过
last_verified: 2026-11-28
---

# sql-gunyu 命令行工具 (CLI)：设计与契约规范

[English](../../../changes/command-line-interface/DESIGN.md) | **简体中文**

**状态：已实现；验收测试通过。** 本文定义 `sql-gunyu` 命令行工具的目标体验、命令契约、报告模型与发布验收条件。

## 1. 用户任务与产品边界

| 用户任务 | 命令 | 成功时得到什么 |
|---|---|---|
| 开发者在提交前检查查询文件，CI 按严重级别决定是否放行 | `sql-gunyu lint` | 每条 SQL 的静态发现、源文件行号和整批退出码。无需数据库账号，可在断网环境运行。 |
| DBA 对一批慢 SQL 做排查，找出需要优先处理的查询及其依据 | `sql-gunyu analyze` | 对固定目标库逐条分析，展示静态发现、当前原生执行计划，以及引擎有证据支持的建议、收益来源和限制。 |

CLI 原生支持 MySQL 和 PostgreSQL。每次调用处理**一个输入、一种方言、一份报告**。HTML 供人直观阅读，JSON 供 CI 和自动化平台消费。范围限定为独立 SQL 的批处理；交互终端、脚本执行、目录扫描、跨语句事务建模和自动应用建议均在范围外。

## 2. 命令与参数

```bash
# 本地审计：根据扩展名生成可离线打开的单文件 HTML
sql-gunyu lint --dialect mysql --in queries.sql --out audit.html

# CI 从标准输入读取 SQL：发现 WARNING 或更严重的问题就阻断
sql-gunyu lint --dialect postgresql --in - --out audit.json --fail-on WARNING < queries.sql

# 连库分析：默认从 SQL_GUNYU_MYSQL_DSN 获取连接配置
sql-gunyu analyze --dialect mysql --in slow.sql --out slow.html --lang zh

# 自定义环境变量：团队已有统一密钥变量名时直接指定
sql-gunyu analyze --dialect postgresql --dsn-env REVIEW_PG_DSN --in slow.sql --out slow.json

# 显式传 DSN：将展开后的值传入（注意进程参数在部分系统中可见）
sql-gunyu analyze --dialect mysql --dsn "$REVIEW_MYSQL_DSN" --in slow.sql --out slow.html
```

| 参数 | 模式 | 取值、默认值与行为 |
|---|---|---|
| `--dialect` | 两者 | 必填。取 `mysql` 或 `postgresql`。一份文件按一种方言解析。 |
| `--in` | 两者 | 必填。一个 UTF-8 SQL 文件路径，或 `-` 表示 stdin。支持 UTF-8 BOM、LF 和 CRLF。 |
| `--out` | 两者 | 必填。一个报告文件路径。父目录须存在；拒绝与输入指向同一文件。 |
| `--format` | 两者 | `html` 或 `json`。省略时从 `.html`、`.json` 推断；无扩展名时默认 HTML。其他扩展名需显式指定格式；已知扩展名与参数冲突时报错。 |
| `--fail-on` | 两者 | 默认 `ERROR`。支持 `INFO`、`NOTICE`、`WARNING`、`ERROR`、`CRITICAL`、`none`。严重级别含下界；`none` 仅关闭发现项门禁。 |
| `--lang` | 两者 | `en` 或 `zh`，默认 `en`。作用于界面和诊断描述；JSON 键名、诊断码、严重级别和退出码固定。 |
| `--dsn-env` | analyze | 指定读取哪个环境变量。默认 MySQL 用 `SQL_GUNYU_MYSQL_DSN`，PostgreSQL 用 `SQL_GUNYU_POSTGRES_DSN`。 |
| `--dsn` | analyze | 直接提供驱动支持的 DSN，覆盖默认环境变量。与显式 `--dsn-env` 互斥。显式来源为空或格式错误即报错，不回退到另一来源。 |
| `--timeout` | analyze | 默认 `15s`，接受正的 Go duration，例如 `500ms`、`1m`。初始连接有一个独立期限，之后每条 SQL 各有一个期限。 |
| `--help`、`--version` | 顶层 | `--version` 显示 CLI 版本；两个子命令另支持自己的 `--help`。帮助和版本正常退出，无需输入文件或 DSN。 |

`lint` 忽略环境中的 DSN，显式传入连库专属参数时报告用法错误。团队脚本优先用环境变量传密钥。无论采用哪种方式，CLI 都不回显 DSN、密码或原始连接错误中的凭据。

## 3. 文件如何逐条分析

1. **识别边界。** 按方言识别顶层分号，保留带引号的标识符、字符串、注释，以及 PostgreSQL dollar-quoted 文本中的分号。最后一条允许省略分号。空白、空语句和普通独立注释不计数；MySQL 可执行注释按方言语义处理，不能当作普通注释丢弃。
2. **定位原文。** 语句序号及起止行均从 1 开始，范围覆盖首个 SQL 记号至末个记号或结束分号。原始换行保持不变。同一行有多条 SQL 时通过序号区分。只有语句位置可用时，界面明确标为“语句起始行”。
3. **逐条调用。** 按输入顺序串行处理，整批复用一个 Agent。`lint` 每条调用一次 `AnalyzeStatic`，`analyze` 每条调用一次 `Analyze` 并读取同份结果里的原生计划。后者只做引擎允许的只读元数据、统计采集和普通 EXPLAIN，不执行输入 SQL、EXPLAIN ANALYZE 或建议 DDL。PostgreSQL 沿用默认关闭 HypoPG 的配置。
4. **保持同一连接目标。** 文件中的语句视为独立请求。遇到会改变后续解释环境的指令，例如 `USE`、`SET search_path`、`DELIMITER`、psql 元命令，记录该行并停止处理余下文件，避免后面的查询在错误的库或语句边界下被分析。对可可靠分隔的普通不支持语句，记录原因后继续。CLI 适用范围以两个 Agent 的单语句能力为准。
5. **写出报告。** 所有可用结果按原始顺序保存。正常完成和部分完成均生成可独立打开的文件。先在输出目录写临时文件，成功关闭后原子替换目标；写入失败保留旧文件。终端摘要与错误写入 stderr，包含本次输出路径或写入失败原因。

## 4. 报告格式规范

### HTML：直观排查与依据追溯

报告顶部展示模式、方言、来源文件、完成情况、发现数量、门禁阈值。列表默认按输入顺序，支持只看“达到阈值”和“未完成”。展开语句可查看原文和每项诊断；连库时还可查看原生计划、建议动作、证据来源及引擎给出的限制。所有内容随单个文件交付，可离线查看。SQL、对象名和错误文本均作为文本转义展示。

**连库报告示意**（设计样例，用于展示呈现方式）：

```text
slow.sql  ·  MySQL  ·  连库分析                   审计未完成
已识别 2 条  |  完成 1  |  部分完成 1  |  失败 0  |  1 个发现达到 ERROR

序号  源文件行  状态      最高级别  摘要
  1   1–3      已完成    ERROR     FULL_TABLE_SCAN
  2   5–6      部分完成  —         缺少读取视图计划的权限

▾ #1  SELECT id FROM orders WHERE tenant_id = 7 ORDER BY created_at DESC LIMIT 20;
  原生 EXPLAIN   orders · ALL · 预计读取 12,000 行
  推荐动作       评估 orders(tenant_id, created_at) 复合索引
  收益依据       MySQL 内部模型，整条查询的模型成本 100 → 30（估算降低 70%）
  实际耗时       未测量

▾ #2  静态审计已完成。原生 EXPLAIN 未取得，权限原因保留在阶段详情中。
```

原生计划、内部模型和实测耗时使用不同标签。仅当引擎提供可比基线与候选值时展示百分比；组合索引方案的收益归于整个动作集合。建议为 `ADVISORY_ONLY` 时展示原因，仅在引擎标记 `AVAILABLE` 且实际返回 SQL 时展示可供审阅的 DDL。

### JSON：供 CI 与运维平台自动消费

JSON 使用结构化版本标识 `sql-gunyu-cli/v1`，记录来源、门禁、语句状态和可用证据。每次运行只生成用户选择的一种格式。

```json
{
  "schema_version": "sql-gunyu-cli/v1",
  "mode": "lint",
  "dialect": "mysql",
  "input": "queries.sql",
  "fail_on": "ERROR",
  "summary": {
    "status": "COMPLETED",
    "gate": "BLOCKED",
    "recognized": 1,
    "completed": 1,
    "partial": 0,
    "failed": 0,
    "issues": 1,
    "blocking_issues": 1
  },
  "statements": [
    {
      "number": 1,
      "start_line": 1,
      "end_line": 1,
      "status": "COMPLETED",
      "issues": [
        {
          "code": "WHERE_COMPARE_NULL",
          "severity": "CRITICAL",
          "message": "使用 = 或 != 与 NULL 比较时，结果始终为 NULL。"
        }
      ],
      "errors": []
    }
  ],
  "errors": []
}
```

- `recognized` 为已确定边界并纳入本次处理的语句数，等于 `completed + partial + failed`。无法切分的剩余文本记录为批次错误，附起始行；报告不得以已完成数量冒充全文件总数。
- `issues` 和 `blocking_issues` 按发现项计数，包含部分报告中已取得的发现；一个语句可贡献多项。语句和批次各自的 `errors` 记录稳定的 `code`、可读 `message`，以及已知的 `stage` 或 `start_line`。
- 连库语句可附 `stages`、`explain` 和 `recommendations`，分别投影 SDK 的执行阶段、原生计划和建议结构，保留证据基础、适用范围、动作可用性及限制。无原生计划时省略 `explain` 并通过阶段原因说明；引擎已完成评估但无建议时返回空建议列表。
- HTML 含输入 SQL 原文。JSON 默认省略专门的输入 SQL 原文字段；诊断、原生计划和建议仍可能包含业务标识、表达式或字面量。两种报告均按业务数据管理。

## 5. 异常处理与退出码

**先判断本次是否完整，再判断发现项是否阻断。** 语句结果同时考虑 SDK 返回的错误、执行状态和报告可用性。收到非空错误仍检查随附报告；保留可用证据并标记未完成。预期的可选阶段未请求或不适用，按 SDK 阶段语义展示。完整审计可以得到零条建议。

| 退出码 | 报告判定 | 含义 |
|---|---|---|
| `0` | `COMPLETED / PASSED` | 全部完成且达到阈值的发现为零，或已选择 `--fail-on none` 且全部完成。 |
| `1` | `COMPLETED / BLOCKED` | 全部完成，至少一个发现达到阈值。报告仍正常写出。 |
| `2` | 有报告时为 `INCOMPLETE / INDETERMINATE` | 输入、配置、执行或交付错误。即使已有阻断项或使用 `--fail-on none`，仍优先返回 2。 |

| 情形 | 处理与交付 |
|---|---|
| 参数无效、来源冲突、DSN 缺失、输入打不开、输出路径无效 | 在分析前失败，stderr 指出具体参数或路径。此次不发布报告，已有报告保持原样。 |
| 连接认证失败或初始连接超时 | 在逐条分析前结束，stderr 提示检查方言、账号或网络，凭据不进入输出。 |
| 空文件、只有普通注释或空语句 | 生成未完成报告，`recognized=0`，批次错误 `EMPTY_INPUT`。 |
| 独立语句语法错误或暂不支持，且下一条边界可靠 | 当前记为 `FAILED`，记录行号和原因；继续下一条。 |
| 读取中断、未闭合引号、编码异常或影响后续解释的指令 | 保存已完成结果和批次错误，标记未处理尾部的起始行。 |
| 单条权限不足或超时 | 有可用报告记 `PARTIAL`，无可用报告记 `FAILED`；保留已完成阶段，随后继续分析独立语句。 |
| 用户取消（Ctrl-C） | 停止领取下一条，取消进行中的数据库请求；在进程仍可正常收尾时写出已有结果与 `CANCELLED`，返回 2。 |
| 报告写入、关闭或替换失败 | 返回 2，stderr 指明目标文件和原因，清理临时文件，保留上次成功写出的报告。CI 须以本次退出码识别失败。 |

## 6. 发布验收标准

以下是 CLI 的发布验收条件与通过标准，真库用例仅在授权的一次回环数据库中运行。

| 编号 | 场景 | 通过条件 |
|---|---|---|
| A1 | 断网运行双引擎 `lint`，环境里预置无效 DSN | 两种方言均可完成。对照同一 SDK 调用，诊断码和严重级别一致；无数据库连接尝试。 |
| A2 | 两种方言分别验证默认环境变量、`--dsn-env`、`--dsn`、冲突和空值 | 连接到预期目标；冲突或显式空值返回 2。用假凭据检查 stdout、stderr、HTML 和 JSON，均不含 DSN 或密码。 |
| A3 | 混合单行多句、跨行 SQL、注释、引号内分号、PG dollar quoting、BOM/CRLF 及末句无分号 | 语句数量、顺序及起止行符合人工标注；异常尾部的位置正确，已完成语句可读。 |
| A4 | 同一文件分别含低于、等于、高于阈值的发现，并测试 `none` | 根据明细重算汇总，完整运行分别得到预期 0 或 1；混入解析失败后统一返回 2。 |
| A5 | 两个方言各运行一份有权限的连库样例，再移除单个对象所需权限 | 成功案例能定位原生计划；部分失败案例保留已取得的阶段和原因，后续有效语句仍完成；引擎未量化的建议不显示收益数值。 |
| A6 | 通过 `analyze` 输入受支持 DML，并纳入包含会话指令的文件 | 数据、对象和索引在分析前后相同；无输入 DML、推荐 DDL 或 EXPLAIN ANALYZE 被执行；会话指令之后的文本标为未处理。 |
| A7 | 对同一组冻结的语句结果分别生成 HTML、JSON，并切换中英文 | 两种格式的状态、计数、顺序和诊断码一致；JSON 可被标准解析器读取，HTML 断网可展开详情，含 HTML 特殊字符的输入原样显示为文本。 |
| A8 | 注入单条超时、取消、输入输出同文件以及目标替换失败 | 错误阶段、保留的结果和退出码符合异常表。输入文件和既有报告不被截断；成功替换后的文件可完整读取。 |
| A9 | 在每个发布目标上从 Release 下载校验后的二进制 | Linux/macOS 的 amd64、arm64 产物均能直接运行双引擎离线样例，使用者无需安装 Go 或 C 编译器。Release 标明系统兼容范围，README 提供一条本地命令和一个能保留退出码并上传报告的 CI 示例。 |

**核心默认行为配置：**
- 每次调用处理一份文件并生成一份报告；
- HTML 为缺省展示格式；
- 两种模式默认按 `ERROR` 阻断退出；
- 连库模式按语句分配 15 秒超时期限；
- 报告成功写完后原子替换同名旧报告。
