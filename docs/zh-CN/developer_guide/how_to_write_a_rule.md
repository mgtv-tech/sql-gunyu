# 如何编写与贡献新规则 (Writing and Contributing Rules)

本文档面向 `sql-gunyu` 的核心开发者与社区贡献者，详细说明如何为优化器引擎开发、注册、测试和维护一条新的 SQL 审计规则。

---

## 1. 架构总览与核心设计原则

在 `sql-gunyu` 中，**规则（Rule）** 端到端负责 **“诊断问题（Issue）”** 与 **“给出优化建议（Suggestion）”**。所有规则均位于优化器层（`pkg/mysql/optimizer/` 或 `pkg/postgresql/optimizer/`），消费底层解析器、执行计划与元数据提供的数据。

在动手编写规则前，必须牢记以下核心原则：

### 1.1 严守分层边界（Layer Boundaries）
- **语法与 AST 缺陷**：属于 Parser / Binder 层；
- **原生计划与节点映射**：属于 EXPLAIN 层；
- **元数据与统计采样**：属于 DB / Metadata 层；
- **成本计算与候选索引生成**：属于 Cost 层；
- **规则层（Optimizer）**：仅基于上述各层提供的现有证据进行诊断与建议。**严禁在规则层硬编码 SQL 字符串裁剪、正则表达式或 Ad-hoc 字符串判断去绕过底层解析器与元数据的缺陷。**

### 1.2 SQL 语义安全第一（Semantic Safety First）
- 优化建议与改写绝不能静默改变查询的语义，包括但不限于：
  - `NULL` 与三值逻辑（Three-Valued Logic）；
  - 隐式类型转换、字符集与 Collation 差异；
  - `LEFT / RIGHT JOIN` 的保行语义与谓词下推边界；
  - `IN`、`NOT IN` 与 `EXISTS` 在包含 `NULL` 时的行为差异；
  - `DISTINCT`、`GROUP BY`、`HAVING`、窗口函数的计算逻辑；
  - `ORDER BY`、`LIMIT`、`OFFSET` 的确定性；
  - `UPDATE` / `DELETE` 的作用目标、锁范围与安全扫描范围。
- **无法 100% 证明语义安全时，绝不能输出可执行的重写 SQL 或 DDL，只能给出解释性提示或安全降级。**

### 1.3 证据决定论（Evidence-Based Reasoning）
- **静态 AST 规则只能陈述 SQL 文本本身能够严格证明的事实**（如 `SELECT *`、无 `ORDER BY` 的 `LIMIT`、在索引列上加函数等）。
- 任何依赖**“数据量大小、真实基数、列选择率、索引是否存在、数据库是否真的走了全表扫描”**的结论，必须声明依赖 EXPLAIN 或 Metadata 证据，绝不能由静态规则臆断。

### 1.4 确定性与并发安全（Determinism & Concurrency）
- 分析结果必须 100% 确定，**严禁依赖系统当前时间、未固定种子的随机数生成器、Go map 的遍历顺序**。
- 规则中读取的所有元数据、缓存与执行上下文均视为并发只读，**严禁原地修改共享对象**。

---

## 2. 规则接口契约与依赖声明

### 2.1 Rule 接口定义
以 MySQL 规则引擎（`pkg/mysql/optimizer/`）为例，规则需实现 `Rule` 接口：

```go
// Rule 端到端负责：诊断问题 + 生成建议
type Rule interface {
    // Name 返回规则大类名称（小写下划线，如 "sql_style", "where", "join"）
    Name() string

    // SubRules 声明此规则包含的所有子规则名（用于开关控制、过滤与文档生成）
    // 返回子名列表，不含父级前缀，如 []string{"select_star", "limit_no_order_by"}
    SubRules() []string

    // Requires 声明此规则依赖的证据级别
    Requires() AnalyzerRequires

    // Analyze 执行诊断并生成建议
    Analyze(ctx *AnalyzeContext) *RuleResult
}
```

### 2.2 证据级别声明（AnalyzerRequires）
规则必须准确声明所需的分析上下文，引擎据此决定在哪个阶段执行该规则：

```go
const (
    RequiresAST      AnalyzerRequires = 1 << iota // 仅需 AST（离线静态分析，无连接亦可运行）
    RequiresExplain                               // 仅需 EXPLAIN 计划上下文
    RequiresBoth     = RequiresAST | RequiresExplain // 同时依赖 AST 和 EXPLAIN 计划
    RequiresMetadata                              // 依赖 Schema、索引定义或统计信息
)
```

- **`RequiresAST`**：可以在纯离线环境（如 CI/CD 静态代码门禁、本地预提交检查）下运行，完全不依赖数据库连接；
- **`RequiresExplain` / `RequiresBoth` / `RequiresMetadata`**：仅在具备连接或离线 Fixture 捕获回放时执行。

### 2.3 AnalyzeContext 分析上下文
`Analyze(ctx *AnalyzeContext)` 传入上下文对象，常用字段与方法包括：
- `ctx.SQL`：原始 SQL 文本；
- `ctx.Stmt`：解析后的抽象语法树（AST）；
- `ctx.IsEnabled("parent.sub")`：判断特定子规则是否被调用方启用；
- `ctx.DiagnosticPolicy`：当前请求生效的严重级别策略与阈值（如大表行数阈值 `LargeTableRows`）；
- `ctx.TableInfos`：相关表的元数据、索引与统计信息（需要 `RequiresMetadata`）；
- `ctx.ExplainInfo`：原生执行计划解析结果（需要 `RequiresExplain`）。

---

## 3. 基于 AST Visitor 编写检查逻辑

### 3.1 Visitor 模式基础
`sql-gunyu` 的 MySQL AST 封装基于 TiDB Parser。遍历语法树需要实现 `parser.Visitor` 接口：

```go
type Visitor interface {
    // Enter 进入节点。返回 (outNode, skipChildren)。
    // 若 skipChildren 为 true，则不会继续递归访问当前节点的子节点。
    Enter(n Node) (node Node, skipChildren bool)

    // Leave 离开节点。
    Leave(n Node) (node Node, ok bool)
}
```

调用节点上的 `Accept(visitor)` 即可开启递归遍历：
```go
stmt.Accept(visitor)
```

### 3.2 复用已有的内置 Visitor
在 `pkg/mysql/helper/visitor.go` 中，引擎已经封装了大量成熟的高频 Visitor，开发新规则时**优先复用已有工具，避免重复造轮子**：

| 内置 Visitor | 用途说明 |
|---|---|
| `TableNameVisitor` | 收集语句中涉及的所有表名（含别名映射） |
| `ColumnVisitor` | 提取所有被引用的列名表达式 |
| `WhereVisitor` | 提取 WHERE 子句中的所有条件表达式 |
| `WhereInVisitor` | 收集所有 `IN (...)` 谓词节点（`PatternInExpr`） |
| `LimitVisitor` | 提取 LIMIT 子句及偏移量节点 |
| `SubqueryVisitor` | 提取所有嵌套子查询节点（`SubqueryExpr`） |
| `JoinVisitor` | 收集 JOIN 子句及其连接条件 |
| `FunctionVisitor` | 收集所有函数调用表达式（`FuncCallExpr`） |

### 3.3 编写自定义 AST Visitor（以检测 WHERE 列函数为例）
若内置 Visitor 无法满足需求，可自行实现轻量级的专用 Visitor：

```go
package optimizer

import (
    "github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// columnFunctionVisitor 寻找 WHERE 条件中对列使用函数的反模式：FUNC(col) = value
type columnFunctionVisitor struct {
    inWhereClause bool
    badFuncExprs  []*parser.FuncCallExpr
}

func (v *columnFunctionVisitor) Enter(in parser.Node) (parser.Node, bool) {
    switch node := in.(type) {
    case *parser.SelectStmt:
        // 如果进入子查询，可以根据需求控制是否继续遍历
    case *parser.FuncCallExpr:
        // 若当前处于 WHERE 子句中，且函数的参数包含字段名列，记录该反模式
        if v.inWhereClause && containsColumnName(node) {
            v.badFuncExprs = append(v.badFuncExprs, node)
            return in, true // 已记录，跳过其子节点继续遍历
        }
    }
    return in, false
}

func (v *columnFunctionVisitor) Leave(in parser.Node) (parser.Node, bool) {
    return in, true
}
```

### 3.4 遍历控制技巧
- **作用域隔离**：遇到嵌套子查询或 CTE 时，如果规则仅关注外层查询块（Outer Query Block），应在 `Enter` 中对 `*parser.SubqueryExpr` 适度跳过或使用深度计数器 `depth++` / `depth--` 区分；
- **提前剪枝**：如果一个分支下的节点不可能包含目标特征（例如检查 DML 影响范围时遇到了纯常数表达式），直接在 `Enter` 返回 `(in, true)`，可显著节省遍历耗时。

---

## 4. 规范化构建诊断（Issue）与建议（Suggestion）

### 4.1 Issue 核心字段规范
规则触发后，需要构造一个结构化的 `*Issue` 对象。各字段必须规范填写，确保前端展示、日志分析与 CI 门禁一致：

```go
issue := &Issue{
    ID:           "RULE_001",                           // 建议调用 generateIssueID() 或使用规范枚举
    Rule:         "sql_style.where_column_func",         // 规则完整路径：ParentRule.SubRule
    Source:       SourceAST,                            // SourceAST 或 SourceExplain
    Category:     IssueCategoryPerformance,             // 问题分类：Performance / SQLStyle / Index / Syntax 等
    Type:         IssueTypeFunctionOnColumn,            // 稳定的问题类型枚举（定义在 types.go）
    Severity:     analysis.SeverityWarning,             // 默认严重度：Error / Warning / Info
    Clause:       "WHERE",                              // 出问题的子句：WHERE / JOIN_ON / GROUP_BY 等
    Database:     dbName,                               // 涉及的库名（如已绑定）
    Table:        tableName,                            // 涉及的表名
    Columns:      []string{"create_time"},              // 涉及的具体列名
    QueryBlockID: 1,                                    // 子查询块 ID（外层通常为 1）
    ExplainLine:  -1,                                   // 静态规则固定填 -1；EXPLAIN 规则填对应行号
    ExprSQL:      "DATE(create_time) = '2026-01-01'",   // 命中的关键 SQL 片段
    Message:      messageText,                          // 本地化标题
    Detail:       detailText,                           // 本地化详细描述
    MessageRef:   messageRef,                           // 结构化消息引用（详见第 5 节）
    DetailRef:    detailRef,                            // 结构化详情引用
}
```

### 4.2 基于策略（DiagnosticPolicy）动态调节严重度
规则的 `Severity` 不应总是硬编码。应当优先读取 `ctx.DiagnosticPolicy` 中的配置阈值：
```go
severity := analysis.SeverityWarning
// 例如：当涉及表的数据量超过配置的大表阈值时，将问题等级从 Warning 提升为 Error
if ctx.TableInfos != nil && isLargeTable(ctx, tableName) {
    severity = analysis.SeverityError
}
issue.Severity = severity
```

### 4.3 构造 Suggestion 优化建议
如果不仅要报出问题，还要给出改写建议，可将 `*Suggestion` 挂载到 `issue.Suggestions`：

```go
issue.Suggestions = append(issue.Suggestions, &Suggestion{
    ID:       "SUG_001",
    IssueID:  issue.ID,
    Table:    tableName,
    Message:  sugMessageText,
    Reason:   sugReasonText,
    Risk:     "请确保改写前后的时区与时间范围闭合性一致",
    Priority: 1,
    Actions: []*SugAction{
        {
            Type:        ActionRewriteSQL,
            Description: "改写为列原始值的范围查询",
            SQL:         "create_time >= '2026-01-01 00:00:00' AND create_time < '2026-01-02 00:00:00'",
        },
    },
})
```
> **注意**：只有在语义绝对等价且可执行时才能填写 `Action.SQL`；若是启发式建议，仅填写文字 `Description` 即可。

---

## 5. 多语言与国际化配置（i18n & locales）

`sql-gunyu` 采用 **“源码保存英文默认值，外部 TOML 保存中文翻译，运行时通过 MessageRef 支持多语言动态切换”** 的国际化架构。

### 步骤 1：在 Go 代码中声明 Message 常量
在 `pkg/mysql/optimizer/messages.go`（或模块对应的 `messages.go`）中声明消息与详情：

```go
var (
    // OptWhereColumnFuncMessage 规则简短摘要
    OptWhereColumnFuncMessage = &i18n.Message{
        ID:    "OptWhereColumnFuncMessage",
        Other: "Predicate contains function call on column '{{.Column}}', preventing index usage",
    }
    // OptWhereColumnFuncDetail 规则详细解释与优化建议
    OptWhereColumnFuncDetail = &i18n.Message{
        ID:    "OptWhereColumnFuncDetail",
        Other: "Applying function '{{.Func}}' to column '{{.Column}}' disables B-Tree index range scans. Consider rewriting to compare column values directly against a precomputed range.",
    }
)
```

### 步骤 2：在 `locales/` 中配置中文翻译
在 `locales/mysql/zh.toml`（或 `locales/postgresql/zh.toml`）中追加对应 ID 的翻译条目：

```toml
[OptWhereColumnFuncMessage]
other = "条件中对列 '{{.Column}}' 使用了函数运算，将导致索引失效"

[OptWhereColumnFuncDetail]
other = "在列 '{{.Column}}' 上使用 '{{.Func}}' 函数会导致 MySQL 无法使用 B-Tree 索引范围扫描。建议改写为将常数端计算完毕后，直接与列的原始值进行范围对比。"
```

### 步骤 3：在规则中使用 `localized` 获取文本与引用
在规则实现中，通过内置的 `localized` 辅助函数生成文本：

```go
args := map[string]any{
    "Column": colName,
    "Func":   funcName,
}
// 返回已本地化的字符串和支持跨语言重渲染的 MessageRef 结构体
message, messageRef := localized(ctx, OptWhereColumnFuncMessage, args)
detail, detailRef := localized(ctx, OptWhereColumnFuncDetail, args)

issue.Message = message
issue.Detail = detail
issue.MessageRef = messageRef
issue.DetailRef = detailRef
```

---

## 6. 全面测试规范：正例、反例、边界与 Golden 回归

根据项目测试规范（`docs/testing.md`），所有新增规则必须具备完整的离线单元测试。**单元测试严禁依赖网络、真实数据库实例或本地特定环境变量。**

### 6.1 必须覆盖的四类测试用例

#### 1. 正例测试（Positive Test）
- **目标**：验证当 SQL 确实包含目标反模式时，规则能够百分之百检出。
- **断言要求**：必须断言 `Issue.Type`、`Issue.Severity`、`Issue.Table`、`Issue.Columns` 等稳定语义字段，**不建议硬编码断言全量长文本字符串**（避免文案微调导致测试脆弱）。

#### 2. 反例测试（Negative Test / Zero False-Positive）
- **目标**：验证合规写法、推荐写法绝对不触发误报。
- **示例**：列在运算符右侧（`col = NOW()`）、未对列使用函数的正常范围查询（`col >= '...'`）必须为 0 告警。

#### 3. 边界与防御测试（Boundary & Defensive Test）
- 空表名、未命名的子查询别名、系统保留字；
- 复杂多层嵌套查询中同名字段的别名遮蔽（Alias Shadowing）；
- 通过 `RulePolicy.DisabledRules` 显式关闭子规则时，规则必须安静跳过。

#### 4. 本地化多语言测试（Localization Test）
- 验证在 `ctx.Language = "zh"` 时返回中文，`ctx.Language = "en"` 时返回英文，且模版参数（如 `{{.Column}}`）被正确替换。

### 6.2 规则测试代码骨架示例

```go
func TestWhereColumnFuncRule(t *testing.T) {
    rule := &WhereColumnFuncRule{}

    t.Run("Positive_FunctionOnColumnTriggered", func(t *testing.T) {
        sql := "SELECT id FROM users WHERE DATE(create_time) = '2026-01-01'"
        ctx := buildTestContext(t, sql, "en")

        result := rule.Analyze(ctx)
        if len(result.Issues) != 1 {
            t.Fatalf("expected 1 issue, got %d", len(result.Issues))
        }

        issue := result.Issues[0]
        if issue.Type != IssueTypeFunctionOnColumn {
            t.Errorf("expected IssueTypeFunctionOnColumn, got %v", issue.Type)
        }
        if issue.Table != "users" || len(issue.Columns) == 0 || issue.Columns[0] != "create_time" {
            t.Errorf("unexpected table/columns: %s, %v", issue.Table, issue.Columns)
        }
    })

    t.Run("Negative_NormalRangeQueryNoIssue", func(t *testing.T) {
        sql := "SELECT id FROM users WHERE create_time >= '2026-01-01 00:00:00'"
        ctx := buildTestContext(t, sql, "en")

        result := rule.Analyze(ctx)
        if len(result.Issues) != 0 {
            t.Fatalf("expected 0 issues for compliant query, got %d", len(result.Issues))
        }
    })

    t.Run("Boundary_DisabledByPolicy", func(t *testing.T) {
        sql := "SELECT id FROM users WHERE DATE(create_time) = '2026-01-01'"
        ctx := buildTestContext(t, sql, "en")
        // 显式禁用该子规则
        ctx.OptimizationConfig.RulePolicy.DisabledRules["where.column_function"] = true

        result := rule.Analyze(ctx)
        if len(result.Issues) != 0 {
            t.Fatalf("disabled rule should not report issues, got %d", len(result.Issues))
        }
    })

    t.Run("Localization_ChineseAndEnglish", func(t *testing.T) {
        sql := "SELECT id FROM users WHERE DATE(create_time) = '2026-01-01'"
        
        ctxZH := buildTestContext(t, sql, "zh")
        resZH := rule.Analyze(ctxZH)
        if len(resZH.Issues) > 0 && !strings.Contains(resZH.Issues[0].Message, "函数运算") {
            t.Errorf("expected Chinese message, got: %s", resZH.Issues[0].Message)
        }

        ctxEN := buildTestContext(t, sql, "en")
        resEN := rule.Analyze(ctxEN)
        if len(resEN.Issues) > 0 && !strings.Contains(resEN.Issues[0].Message, "function call") {
            t.Errorf("expected English message, got: %s", resEN.Issues[0].Message)
        }
    })
}
```

### 6.3 Golden 测试规范（适用于涉及索引推荐与成本模型的规则）
如果新增的规则联动了**候选索引生成**或**全查询成本计算（What-If）**：
- 相关的 Golden 快照位于各模块的 `testdata/` 目录；
- 运行 `go test ./pkg/... -run 'Test.*Golden.*' -count=1` 验证快照；
- **严禁无理由机械刷新快照**。若算法改动确实导致输出更优或修正了旧缺陷，必须在 PR 描述中详细列出前后对比，证明改动的理论正确性与计划合理性。

---

## 7. 规则注册与工程集成步骤

开发完规则和测试后，请按以下步骤将其集成至引擎主干：

1. **注册到默认规则注册表**：
   在 `pkg/mysql/optimizer/ruleset.go`（或 `pkg/postgresql/optimizer/registry.go`）中的 `DefaultRegistry()` 函数追加注册调用：
   ```go
   r.RegisterRule(&WhereColumnFuncRule{})
   ```
2. **更新 Catalog 描述符**：
   在 `DefaultRuleCatalog()` 中为新规则添加元数据描述（所属 Category、标签 Tags、默认 Severity 与依赖要求）。
3. **同步更新规则文档**：
   在 `docs/mysql/mysql_sql_rules.md` 或 `docs/postgresql/postgresql_sql_rules.md` 中增加对应规则的代码、等级、说明与正反示例。

---

## 8. 贡献前自查清单（Contributor PR Checklist）

在提交 Pull Request 前，请逐项确认：

- [ ] **语义安全性**：建议或改写不会在任何边界情况下改变原 SQL 的查询结果集、NULL 处理与锁行为；
- [ ] **证据明确**：静态规则未擅自推断数据量或物理计划；
- [ ] **多语言完整**：在 Go 源码中声明了默认英文条目，且在 `locales/*/zh.toml` 中同步配置了中文翻译；
- [ ] **测试完备**：包含离线正例、反例、边界与中英文覆盖测试，测试断言使用稳定的结构化语义字段；
- [ ] **本地验证通过**：在仓库根目录执行以下命令，且无任何报错：
  ```bash
  # 格式化代码
  gofmt -w <changed-go-files>
  # 执行受影响模块的单元测试
  go test ./pkg/mysql/optimizer/... -count=1
  # 静态代码检查
  go vet ./...
  # 检查无异常代码差异（如格式、换行符）
  git diff --check
  ```
- [ ] **文档已同步**：规则已更新至对应的 SQL 规则清单文档。
