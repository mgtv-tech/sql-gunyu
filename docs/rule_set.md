# 规则集（RuleSet）设计

状态：提案（尚未实现）
范围：MySQL adapter（`pkg/mysql`、`pkg/mysql/optimizer`）
相关文档：[sql_rules.md](sql_rules.md)、[api.md](api.md)

本文定义「规则目录 + 多维过滤 + 规则集 + Analyze 白名单」的方案。目标是让调用方按名字、严重级别、主题（如索引相关）、语句种类（DQL / DML / DDL）等条件组成规则子集合，并让 `Analyze` / `AnalyzeStatic` 只运行该集合中的规则。

---

## 1. 背景

当前分析路径为：

```text
Agent.Analyze / AnalyzeStatic
  -> Optimizer 遍历 Registry.Rules()
  -> ctx.IsEnabled(rule.Name()) 决定是否运行整条父规则
  -> 父规则内部再用 ctx.IsEnabled("parent.sub") 决定子检查
```

已有能力：

- 稳定规则名，粒度为父规则 + 子规则，例如 `sql_style.select_star`、`table_index.full_scan`。
- Agent 级黑名单：`RulePolicy.DisabledRules`。
- 按 `IssueType` 覆盖建议优先级：`RulePolicy.PriorityOverrides`；最终严重级别覆盖由
  `DiagnosticPolicy` 负责。
- Issue 上已有 `Category`、`Severity`、`Source`。

缺口：

1. 没有可查询的规则元数据目录，无法按「索引相关 / WARNING 以上 / 仅 DQL / 仅 AST」过滤。
2. 只有黑名单，没有白名单。规则集的语义是「只跑这些」。
3. `RequestOption` 目前只有语言，不能按次请求切换规则集合。
4. `IsEnabled` 注释声称支持父子层级，实现只做精确匹配。父规则被跳过依赖 Optimizer 外层循环，白名单无法正确表达「只启用某个子规则」。
5. 规则之间存在耦合（例如 `where_audit.check_has_index` 在 `table_index` 启用且有 EXPLAIN 时会主动让位）。规则集若拆开这两条，行为必须可预期。

本项目是 Go 库，不是服务。规则集是可序列化的值对象；命名、持久化、多租户由上层完成。库不提供模板 CRUD。

---

## 2. 目标与非目标

### 2.1 目标

- 提供只读规则目录，每条子规则带有稳定元数据，可供 UI / 配置中心展示和过滤。
- 支持按多维条件过滤得到子集合，而不是只能按名字勾选。
- 过滤结果可固化为 `RuleSet`，交给 `Analyze` / `AnalyzeStatic` 作为白名单。
- 支持 Agent 默认规则集和单次请求覆盖。
- 不改变未指定规则集时的默认行为（全部已实现规则，再减去 `DisabledRules`）。
- 不改变现有规则名、Issue Type、JSON 字段含义和默认阈值。

### 2.2 非目标

- 库内保存、命名冲突检测、多租户模板仓库。
- 任意布尔表达式树（第一版固定「轴间 AND、轴内 OR」）。
- 按某次 SQL 跑出来的 Issue 再过滤（运行时结果不能决定集合成员）。
- 把阈值、`ForbiddenFunctions`、`RulePolicy` 塞进规则集。规则集只回答「跑哪些规则」。
- 为每个规则集克隆 Optimizer / Registry。
- 实现 HTTP 路由。若服务层暴露接口，应引用本文类型，自行定义鉴权、租户和存储。

---

## 3. 概念模型

三层对象，职责分离：

```text
RuleCatalog          只读元数据（子规则为粒度）
    -> RuleFilter    多维过滤条件（创建 / 预览阶段求值）
        -> RuleSet   不可变名字列表（分析阶段只认这个）
            -> Analyze / AnalyzeStatic 只运行集合内规则
```

| 对象 | 何时求值 | 新规则出现后 |
|---|---|---|
| `BuiltinRuleSet("index")` | 每次调用按当前目录即时过滤 | 自动包含新的 index 规则 |
| `WithRequestRuleFilter(...)` | 每次分析前按当前目录展开 | 自动包含 |
| `NewRuleSetFromFilter` 当时得到的名字列表 | 创建时求值一次 | 不自动包含（快照） |
| 用户勾选后的 `NewRuleSet(name, names...)` | 创建时校验名字 | 不自动包含 |

内置名代表「一类关注点」，用户保存的自定义规则集是快照。第一版不在 `RuleSet` 中持久化 `Filter` 再于分析前展开，避免同一自定义模板两次分析成员不一致。

分析运行阶段不解释 Tag / Severity / DQL，只看 `RuleSet` 展开后的稳定名字。`IsEnabled` 保持简单，单测断言名字。

---

## 4. 规则目录

### 4.1 粒度

目录条目对应 **子规则**（`parent.sub`）。父规则名是快捷方式，展开为当时目录中的全部子规则。

不以父规则为过滤粒度：一个父规则内混合了多种 Category、Severity、语句种类。例如 `sql_style` 同时包含 `SELECT_STAR`（Notice）和 `LIMIT_OFFSET_EXCEED`（Error）。

### 4.2 描述符

```go
type RuleDescriptor struct {
    Name             string            // "table_index.full_scan"
    Parent           string            // "table_index"
    Category         IssueCategory     // 与 Issue.Category 对齐
    Tags             []string          // 受控词表，见 4.4
    StatementClasses []StatementClass  // 该规则适用的语句种类，可多选
    DefaultSeverity  analysis.Severity // 目录声明的默认级别
    Source           AnalysisSource    // AST 或 EXPLAIN
    Requires         AnalyzerRequires  // AST / Explain / Both
    IssueTypes       []IssueType       // 可能产出的类型
}
```

约束：

- `Name` 在目录内唯一，格式为 `parent.sub`，与 `Rule.SubRules()` 一致。
- 目录由测试锁定：`catalog 中的 Name 集合 == Registry.AllRuleNames() 去掉父规则名后的集合`。父规则名本身不作为目录行，但可作为 Filter / RuleSet 中的快捷方式。
- 输出顺序按 `Name` 字典序，禁止依赖 map 迭代。
- 未实现的规则（见 `docs/sql_rules.md` 中「已实现 = 否」）不进入目录。目录只反映当前可运行的检查。

目录的 `Source` 和 `Requires` 必须是**子规则级别**的声明，不能直接复制父规则的值。现有 `Rule.Requires()` 表示父规则进入所需的最大依赖；实现目录时必须为每个子规则登记实际依赖。例如 `subquery.no_scalar_subquery` 是 AST-only，而 `subquery.dependent` 需要 EXPLAIN；`groupby_orderby.orderby_column_length` 只有在动态分析中才运行。父规则的 `Requires()` 取所有子规则依赖的并集。

第一版目录针对 `DefaultRegistry()` 生成。自定义 `Registry` 若注册了新规则，必须同时提供对应目录描述；未提供描述的子规则不能进入可序列化规则集，也不能被过滤器静默接纳。

### 4.3 语句种类

```go
type StatementClass string

const (
    StatementClassDQL StatementClass = "DQL" // SELECT / UNION / WITH…SELECT
    StatementClassDML StatementClass = "DML" // INSERT / UPDATE / DELETE / REPLACE
    StatementClassDDL StatementClass = "DDL" // CREATE / ALTER / DROP / TRUNCATE
)
```

这是规则 **适用于哪种语句**，不是「当前这次 Analyze 的 SQL 是 SELECT」。创建规则集时还没有 SQL。

一条规则可属于多个类。`StatementClasses: [DQL]` 表示「适用于 DQL 的规则」（`AppliesTo ∩ {DQL} ≠ ∅`），不是「只适用于 DQL、不适用于 DML」。

因此「DQL 审核模板」会包含 WHERE / JOIN / 索引 / `SELECT *`，不包含 `dml.insert_require_columns`；`where_audit`、`table_index` 会保留，因为它们同样适用于查询。

第一版不做 exclusive 模式（「仅属于 DQL」）。DDL 规则目前基本未实现，过滤 DDL 允许得到空集。

Analyze 时不要按当前语句类型再裁剪规则集。模板声明跑哪些规则就跑哪些；不适配的语句由规则内部按 AST 自行空跑。否则「DQL 模板拿去审 UPDATE」的行为难以解释。

### 4.4 Tag 词表

「索引相关」不能只用 `IssueCategory = INDEX`。索引相关检查跨多个父规则：

- `table_index.*`
- `where_audit.check_has_index` / `index_invalid_*` / `combine_index_leftmost`
- `join.no_index` / `join.full_scan`
- `join_static.on_not_index`

主题过滤走 Tag；`Category` 留给与 Issue 对齐的分类浏览。

受控词表（禁止自由字符串）：

| Tag | 含义 |
|---|---|
| `index` | 索引使用、缺失、失效、选择性、覆盖、hint |
| `join` | 连接数量、条件、驱动表、join buffer |
| `sort` | ORDER BY / GROUP BY / filesort / 临时表 |
| `subquery` | 子查询、CTE、标量/依赖/物化 |
| `style` | 写法与可读性，不直接等于性能 |
| `dml` | INSERT / UPDATE / DELETE 语义与安全 |
| `safety` | 可能误更新、锁、危险无 WHERE |
| `plan` | 依赖 EXPLAIN 的计划事实 |

打标约定：

- 一条规则可有多个 Tag。
- 「可能全表扫描」的纯语句完整性检查（如 `where_audit.no_where`）打 `safety`，**不打** `index`。索引后果由 `table_index.full_scan` / `where_audit.check_has_index` 覆盖，避免「索引专项」混入无 WHERE 告警。
- `join.no_index`、`join.full_scan`、`join_static.on_not_index` 同时打 `index` 与 `join`。
- 依赖 EXPLAIN 的规则额外打 `plan`。
- 新增规则必须在同一变更中补充目录行和 Tag，由测试失败来发现遗漏。

### 4.5 DefaultSeverity

取规则实现里 `GetSeverity(issueType, defaultSev)` 的 `defaultSev`，即代码声明的默认级别，不是一次 SQL 的运行时级别。

原因：

- 部分 Issue 会按表大小、行数、阈值升降级（如 JOIN 全表扫描、GROUP BY 列数）。
- `DiagnosticPolicy.Severity.Overrides` 可在合并去重后覆盖最终展示级别。

规则集成员必须稳定。过滤使用目录默认级别；覆盖后的级别只影响 Issue 展示，不改变「跑不跑」。

一条子规则只标一个 `DefaultSeverity`：取其最常见、作为 `defaultSev` 传入的那个。不要按「可能产生的最高/最低」标注，否则 `MinSeverity=WARNING` 会把大量 Notice 规则带进来。

若一条子规则内部对同一 IssueType 使用不同默认值（例如 OFFSET 超限既有 Error 又有 Warning），目录取更高的那个，并在实现目录时用测试钉死。

---

## 5. 过滤

### 5.1 条件

```go
type RuleFilter struct {
    Names            []string          // 可选，限制到这些名字（父名展开）
    ExcludeNames     []string          // 从结果去掉（父名展开）
    Categories       []IssueCategory   // 轴内 OR
    Tags             []string          // 轴内 OR
    StatementClasses []StatementClass  // 轴内 OR，含即匹配
    Severities       []analysis.Severity // 精确枚举
    MinSeverity      *analysis.Severity  // >= 该级别
    Sources          []AnalysisSource  // 轴内 OR
    Requires         AnalyzerRequires  // 0 表示不限
}
```

`Severities` 与 `MinSeverity` 互斥；同时设置时 `FilterRules` / `NewRuleSetFromFilter` 返回错误。

`Requires` 非 0 时，规则的 `Requires` 必须与所给值相等。仅要 AST、不要 EXPLAIN 的过滤应使用 `Requires: RequiresAST`；若要选择同时需要 AST 和 EXPLAIN 的规则，使用 `Requires: RequiresBoth`。

过滤器匹配的是目录中子规则的精确 `Requires`。`Requires=RequiresAST` 表示只选择 AST-only 子规则；`Requires=RequiresExplain` 表示选择需要 EXPLAIN 的子规则；`Requires=RequiresBoth` 表示只选择同时需要 AST 和 EXPLAIN 的子规则。若需要“包含 AST 依赖的所有规则”，应使用 `Sources` 或分别组合条件，不能把位包含语义误解成“至少使用 AST”。

第一版不提供 `ExcludeTags`。需要排除某类规则时，先过滤再 `ExcludeNames`，或从预览列表里去掉。

### 5.2 求值语义

- **不同轴之间 AND。**
- **同一轴的多个取值 OR。**
- 未设置的轴不参与过滤。
- `Names` 若非空，结果必须落在展开后的名字集合内。
- `ExcludeNames` 最后应用。
- 未知名字（含 `Names` / `ExcludeNames` 中的未知父名或子名）**报错**，不静默忽略。拼写错误必须在创建阶段暴露。
- 结果按 `Name` 排序去重。

示例：

```text
Tags=[index] AND MinSeverity=WARNING AND StatementClasses=[DQL]
→ 适用于 DQL、主题含 index、默认级别 ≥ WARNING 的子规则
```

```text
Tags=[index, join]
→ 带 index 或 join 的规则（轴内 OR），不是必须同时带两个 Tag
```

### 5.3 API

```go
func DefaultRuleCatalog() []RuleDescriptor
func FilterRules(catalog []RuleDescriptor, f RuleFilter) ([]RuleDescriptor, error)
func NewRuleSet(name string, rules ...string) (*RuleSet, error)
func NewRuleSetFromFilter(name string, f RuleFilter) (*RuleSet, error)
func BuiltinRuleSet(name string) (*RuleSet, error)
```

`FilterRules` 是纯函数：不碰数据库、不解析 SQL。调用方用它做 UI 预览，再让用户增删名字后 `NewRuleSet`。

`NewRuleSet` / `NewRuleSetFromFilter` 在未知名字时返回错误。空结果合法：允许「这个条件下没有规则」的规则集；Analyze 对其返回无 Issue，不执行规则后处理器、不执行 WhatIf，也不准备 EXPLAIN 上下文。

### 5.4 创建路径

三条路径地位相同：

```go
// A. 纯条件 → 快照
rs, err := optimizer.NewRuleSetFromFilter("dql-index-warn", optimizer.RuleFilter{
    Tags:             []string{"index"},
    StatementClasses: []optimizer.StatementClass{optimizer.StatementClassDQL},
    MinSeverity:      ptr(analysis.SeverityWarning),
})

// B. 条件 + 排除
rs, err = optimizer.NewRuleSetFromFilter("dql-index", optimizer.RuleFilter{
    Tags:             []string{"index"},
    StatementClasses: []optimizer.StatementClass{optimizer.StatementClassDQL},
    ExcludeNames:     []string{"where_audit.like_no_wildcard"},
})

// C. 预览后人工勾选
candidates, err := optimizer.FilterRules(optimizer.DefaultRuleCatalog(), f)
// UI 展示 candidates，用户勾选
rs, err = optimizer.NewRuleSet("custom", selectedNames...)
```

---

## 6. 规则集

```go
type RuleSet struct {
    Name        string   `json:"name,omitempty"`
    Description string   `json:"description,omitempty"`
    Rules       []string `json:"rules"` // 已排序去重的稳定名；可含父名
}
```

约定：

- 值对象，可 JSON 序列化。库不保存、不保证 `Name` 全局唯一。
- `Rules` 允许父名。分析时按 **当时目录** 展开父名。这意味着快照若保存的是父名 `table_index`，日后新增的 `table_index.xxx` 会被包含。若调用方需要完全冻结，应在创建时展开为子规则名再保存。
- `NewRuleSetFromFilter` 默认写入展开后的子规则名（快照）。`BuiltinRuleSet` 可只存逻辑名，每次展开。
- `NewRuleSet` 不在构造时展开父名，只校验名字存在。

`BuiltinRuleSet` 返回的对象在每次 `BuiltinRuleSet` 调用时按当前目录展开为子规则名，使内置模板吃到新规则。

规则集不会改变父规则的注册和调用方式。分析器先根据规则集得到有效的子规则名集合，再进入包含这些子规则的父规则；父规则内部的每个检查仍必须通过 `ctx.IsEnabled("parent.sub")` 判断。因此只选择一个子规则不会运行同父规则的其他子规则。父规则本身只是执行容器，不是目录中的可独立运行项。

---

## 7. 内置规则集

| 名字 | 过滤条件 | 含义 |
|---|---|---|
| `all` | 空 Filter | 当前全部已实现子规则 |
| `static` | `Sources=[AST]` | 仅静态规则，可用于无库分析 |
| `dynamic` | `Sources=[EXPLAIN]` | 仅动态规则；与 `plan` 成员相同 |
| `plan` | `Tags=[plan]` 或 `Sources=[EXPLAIN]` | 依赖执行计划的规则 |
| `index` | `Tags=[index]` | 索引专项 |
| `join` | `Tags=[join]` | 连接专项 |
| `style` | `Tags=[style]` | 写法与风格 |
| `dql` | `StatementClasses=[DQL]` | 查询审核 |
| `dml-safety` | `StatementClasses=[DML]` 且 `Tags` 含 `safety` 或 `dml` | DML 安全 |
| `performance` | 排除 `Tags=[style]` 后的其余规则 | 性能相关（实现时用空 Filter 再去掉 style 名） |
| `warning-plus` | `MinSeverity=WARNING` | 默认级别 ≥ WARNING |

未知内置名返回错误。`all` 与「不传 RuleSet」在成员上等价，但结果里可以带上规则集名字，便于排障。

`dml-safety` 的精确定义：`StatementClasses=[DML] AND Tags=[safety]`。若某条 DML 规则只有 `dml` 没有 `safety`（纯风格，如 `insert_require_columns`），不进入该模板。需要「全部 DML 规则」时用 `StatementClasses=[DML]`。

---

## 8. 运行时选择器

### 8.1 配置位置

不把规则集写进 `RulePolicy`，避免和 `DisabledRules` 语义纠缠。选择器作为分析上下文的一部分：

```go
// AnalyzeContext / analyzeOptions
EnabledRules []string // 非空则为白名单；已展开的子规则名或父名
```

Agent / 请求级入口：

```go
mysql.WithRuleSet(rs)                 // Agent 默认
mysql.WithRequestRuleSet(rs)          // 单次覆盖
mysql.WithRequestRuleFilter(f)        // 单次按当前目录即时展开，不存模板
```

常用静态 / 动态 / 全部选用不必重建 Registry：

```go
mysql.WithBuiltinRuleSet("static")            // Agent 默认：仅 AST 规则
mysql.WithRequestBuiltinRuleSet("dynamic")    // 单次：仅 EXPLAIN 规则
mysql.WithRequestBuiltinRuleSet("all")        // 单次：全部已实现规则
```

优先级：

```text
WithRequestRuleSet
  > WithRequestRuleFilter
  > Agent WithRuleSet
  > 默认全开
然后始终再减去 RulePolicy.DisabledRules
```

`Explain` 不运行规则，忽略规则集选项。

同一请求同时传 `WithRequestRuleSet` 与 `WithRequestRuleFilter` 时返回错误，避免歧义。

### 8.2 IsEnabled

必须同时处理父名、子名、白名单、黑名单。伪代码：

```text
func IsEnabled(name):
    parent = parentOf(name)          // "a.b" → "a"；"a" → ""

    if DisabledRules[name]: return false
    if parent != "" and DisabledRules[parent]: return false

    if allowlist is empty: return true

    if name in allowlist: return true
    if parent != "" and parent in allowlist: return true
    if name is parent and allowlist contains any "name.*": return true

    return false
```

关键行为：

| 白名单 | `IsEnabled("sql_style")` | `IsEnabled("sql_style.select_star")` | `IsEnabled("sql_style.sql_length")` |
|---|---|---|---|
| `sql_style` | true | true | true |
| `sql_style.select_star` | true（父规则仍要进入 Analyze） | true | false |
| 空 | true | true | true |
| `table_index` | false | false | false |

白名单只有子规则时，父规则的 `Analyze` 仍必须进入，否则内部子检查永远不会执行。这是当前实现缺失、本功能必须一并修复的层级语义。

`DisabledRules` 在白名单之后作为减集：允许「内置 index 模板再关掉某条」。

### 8.3 分析成本随规则集下降

`Analyze` 当前无论规则是否需要，都会准备 EXPLAIN 上下文并在最后运行 WhatIf。规则集接入后，必须先解析规则集再选择分析路径；不能等父规则进入后才决定是否访问数据库。

| 选中规则 | 行为 |
|---|---|
| 全部子规则为 AST-only | 走 `analyzeASTStmt`，不访问数据库。connected `Analyze` 与 `AnalyzeStatic` 在规则执行上等价，结果不含 `NativeExplain` / `WhatIf` |
| 存在需要 EXPLAIN 的规则 | 按现有路径准备上下文，不得绕过 parser / metadata |
| 没有任何能产出索引或 hint 候选的规则 | 不调用 `computeWhatIfEvaluation`；`WhatIf` 省略或显式 `NOT_EVALUABLE_NO_CANDIDATE`，不得为「只查 SELECT *」支付 WhatIf 成本 |

判断「能产出索引 / hint 候选」以目录 Tag 为准：选中集合与 `index`/`plan` 中可能产生 `SugCreateIndex` / `SugCoveringIndex` / hint 变更的规则无交集时跳过。第一版可采用更保守策略：选中集合不含 `table_index` 且 Issues 中无索引 / hint 建议时跳过；目录完善后改为分析前判断。

### 8.4 跨规则耦合

现有逻辑：`where_audit.check_has_index` 在 `HasExplain() && IsEnabled("table_index")` 时关闭，避免与动态索引规则重复。

规则集只含前者、不含后者时，`IsEnabled("table_index")` 为 false，静态缺索引检查必须恢复。继续用现有 `IsEnabled` 判断即可，但测试必须覆盖该组合。

WhatIf 消费的是 Issue 上的索引 / hint 建议。规则集不含相关规则时，结果中不得出现 `CREATE INDEX`。`retainWhatIfSelectedIndexSuggestions` 仍按 WhatIf 结果裁剪；若已按 8.3 跳过 WhatIf，则不会产生这类建议。

### 8.5 结果回显

在 `OptimizeResult` 增加可省略字段，便于排障，不影响旧调用方：

```go
RuleSetName string   `json:"rule_set_name,omitempty"`
RulesUsed   []string `json:"rules_used,omitempty"` // 实际启用的子规则名，已排序
```

不把完整 Filter 放进结果。`rules_used` 为展开并应用黑名单之后的子规则集合，按名字排序。它表示本次允许进入父规则检查的集合，不表示这些规则一定产生了 Issue。

---

## 9. 与现有配置的关系

五层正交：

```text
RuleSet / RuleFilter     → 哪些规则运行
RulePolicy.DisabledRules → 再减去哪些
RulePolicy               → 规则专属阈值、禁止函数与建议优先级
DiagnosticPolicy         → 三类行数证据阈值与最终严重级别
OptimizationConfig       → 候选、成本收益、搜索预算与 trace
```

规则集不是第二份配置对象。Agent 通过 `WithAgentConfig` 一次性冻结三类配置，规则集只负责白名单选择。

默认行为：不传规则集 = 现在的「全开 − DisabledRules」。

---

## 10. 公开 API 一览

包路径：`pkg/mysql/optimizer` 提供目录与规则集；`pkg/mysql` 提供 Agent 入口。

```go
// optimizer
func DefaultRuleCatalog() []RuleDescriptor
func FilterRules(catalog []RuleDescriptor, f RuleFilter) ([]RuleDescriptor, error)
func NewRuleSet(name string, rules ...string) (*RuleSet, error)
func NewRuleSetFromFilter(name string, f RuleFilter) (*RuleSet, error)
func BuiltinRuleSet(name string) (*RuleSet, error)

// optimizer；请求级选项必须传递到这两个入口
func (o *Optimizer) Analyze(dbCtx *db.DBContext, sql string, opts ...AnalyzeOption) (*OptimizeResult, error)
func (o *Optimizer) AnalyzeStatic(sql string, lang string, opts ...AnalyzeOption) (*OptimizeResult, error)

// mysql Agent
func (a *Agent) ListRules() []optimizer.RuleDescriptor

func WithRuleSet(rs *optimizer.RuleSet) Option
func WithRequestRuleSet(rs *optimizer.RuleSet) RequestOption
func WithRequestRuleFilter(f optimizer.RuleFilter) RequestOption
func WithBuiltinRuleSet(name string) Option
func WithRequestBuiltinRuleSet(name string) RequestOption
```

`ListRules` 返回当前默认目录的拷贝，供 UI 使用。语言若需展示描述，第一版可用 `Name` + 既有 Issue 文案；目录描述 i18n 可后续加，不阻塞本功能。`NewRuleSet` 和 `NewRuleSetFromFilter` 也使用同一份默认目录，因此未知名字会在创建阶段报错。

调用示例：

```go
rs, err := optimizer.BuiltinRuleSet("index")
result, err := agent.Analyze(ctx, sql, mysql.WithRequestRuleSet(rs))

result, err = agent.Analyze(ctx, sql, mysql.WithRequestRuleFilter(optimizer.RuleFilter{
    Tags:             []string{"index"},
    StatementClasses: []optimizer.StatementClass{optimizer.StatementClassDQL},
    MinSeverity:      ptr(analysis.SeverityWarning),
}))

agent, err := mysql.NewAgent(ctx, dsn, mysql.WithRuleSet(styleSet))
agent.Analyze(ctx, sql)                                      // 默认 style
agent.Analyze(ctx, sql, mysql.WithRequestRuleSet(indexSet))  // 本次改索引
```

服务层若提供 HTTP，路径属于服务，本库 OpenAPI 仍保持 `paths: {}`。建议服务自行映射：

- `GET /rules` → `ListRules`
- `POST /rule-sets:preview` → `FilterRules`
- 分析请求带 `rule_set` 或服务端 `rule_set_id`

---

## 11. 目录初值约定

实现目录时按下列原则填写，并以测试锁定。下表覆盖当前已注册父规则，Tag / 语句种类是设计约定；`DefaultSeverity` 以代码中 `GetSeverity` 的 `defaultSev` 为准。

| 父规则 | 主要 Tags | 默认 StatementClasses | Source |
|---|---|---|---|
| `sql_style` | `style`（`forbid_func` 另加 `safety`） | 多为 DQL；`sql_length` / `where_in_*` / `forbid_func` / `value_string_space` 为 DQL+DML | AST |
| `dml` | `dml`；`update_delete_no_where` / `lock_update` 加 `safety` | DML；`lock_update` 为 DQL+DML（`SELECT FOR UPDATE`） | AST |
| `groupby_orderby` | `sort` | DQL | AST |
| `join_static` | `join`；`on_not_index` / `on_col_type` / `on_col_charset` 加 `index` | DQL+DML | AST |
| `where_audit` | 见下 | DQL+DML | AST |
| `cte` | `subquery` | DQL | AST |
| `table_index` | `index`,`plan` | DQL+DML | EXPLAIN |
| `join` | `join`,`plan`；`no_index` / `full_scan` 加 `index` | DQL+DML | EXPLAIN |
| `sort_group` | `sort`,`plan` | DQL | EXPLAIN |
| `subquery` | `subquery`；`to_join` / `not_in_null` 等视实现可加 `index` 或 `safety` | DQL+DML | 父规则 RequiresExplain；部分子检查实际只读 AST |

`where_audit` 细目：

| 子规则 | Tags |
|---|---|
| `no_where` | `safety` |
| `like_fuzzy_match` | `index` |
| `like_no_wildcard` | `style` |
| `compare_null` | `safety` |
| `or_diff_table` | `index`,`join` |
| `op_on_column` | `index` |
| `index_invalid_not` | `index` |
| `index_invalid_op` | `index` |
| `check_has_index` | `index` |
| `check_index_val_type` | `index` |
| `combine_index_leftmost` | `index` |

实现阶段若某条与上表冲突，以「过滤结果符合用户直觉」为准修订上表，并更新本文。不得为了让某个内置模板好看而在规则实现里加特殊分支。

---

## 12. 实施阶段

每阶段可单独合入，默认行为保持不变。

### Phase 1 — 目录

- 增加 `RuleDescriptor`、`StatementClass`、`DefaultRuleCatalog()`、`FilterRules`。
- 测试：目录名字与 `SubRules()` 对齐；每条有 Category / Tags / StatementClasses / DefaultSeverity / Source；`FilterRules` 的 AND/OR、未知名字报错、排序稳定。
- 不改 Analyze。

### Phase 2 — 选择器

- 修复并实现 8.2 的 `IsEnabled` 层级语义。
- `RuleSet`、`NewRuleSet`、`NewRuleSetFromFilter`、`BuiltinRuleSet`。
- `WithRuleSet` / `WithRequestRuleSet` / `WithRequestRuleFilter`。
- `Analyze` / `AnalyzeStatic` 接入白名单；`DisabledRules` 仍为减集。
- 测试：父名、子名、未知名、空集、黑名单叠加、请求级覆盖、AnalyzeStatic 只跑 AST 子集。

### Phase 3 — 成本、内置模板、文档

- AST-only 规则集跳过 EXPLAIN / 采样。
- 无索引 / hint 候选时跳过 WhatIf。
- 内置模板：`index`、`dql`、`dml-safety`、`static`、`warning-plus` 等。
- 跨规则去重组合测试。
- `OptimizeResult` 回显 `rule_set_name` / `rules_used`。
- 更新 README、`docs/api.md`、OpenAPI schema（仅模型，不增加 paths）。

---

## 13. 测试要求

规则测试继续断言 Issue 类型、规则名、表列、action，而不是易变的整段描述。

至少覆盖：

- 正：`index` 模板只出现 index-tag 相关 Issue。
- 反：`style` 模板不得出现 `FULL_TABLE_SCAN` / `CREATE INDEX`。
- 边界：空集合 → 无 Issue 且不报错；未知规则名 → 错误；父名展开；`DisabledRules` 从白名单再减。
- `AnalyzeStatic` + 含 EXPLAIN 规则的集合 → 这些规则自然不跑，不报错。
- AST-only 集合的 connected `Analyze` 不执行 EXPLAIN；空集合不执行规则、后处理器、WhatIf，也不访问数据库。
- `where_audit.check_has_index` 在 `table_index` 关闭时恢复告警。
- `FilterRules`：DQL 不含纯 INSERT 规则；`MinSeverity=WARNING` 不含纯 Notice 规则；Tag OR 与轴间 AND。
- 输出顺序稳定。
- 不传规则集时与现网全量结果一致（同一 SQL 的 Issue 集合）。

本功能不依赖真实数据库即可完成主体测试。Phase 3 的「不打 EXPLAIN」可用假 DB 或静态路径断言；有 DSN 时再补一条集成验证，无 DSN 必须 skip。

---

## 14. 兼容性与风险

- 不改公共 JSON 既有字段含义。`rule_set_name` / `rules_used` 为新增 omitempty 字段。
- 不改默认阈值、规则名、Issue Type。
- 修复 `IsEnabled` 层级后，仅禁用父名时子名检查从「精确匹配仍为 true、但父 Analyze 被跳过」变为「子名也为 false」。对外可观察行为应与现在一致（父被禁用则子不跑）；若有调用方直接测 `IsEnabled("parent.sub")` 在父禁用时为 true，属于测试修正，不是产品行为变化。
- 规则集是白名单，创建时按当时目录展开的快照不会自动吸收新规则。文档必须写明，避免调用方误以为「index 模板」的自定义拷贝会跟随升级。
- 过滤条件打在目录声明上。调整某条 Tag 会改变内置模板和 `RuleFilter` 的即时展开结果，属于目录变更，需要测试和 changelog。

---

## 15. 使用方式

规则目录用于展示和过滤，规则集用于保存分析时的白名单。常用调用顺序如下：

```go
// 1. 查看可用子规则，供 UI 或配置中心展示。
rules := agent.ListRules()

// 2. 按条件创建一个快照规则集。
minSeverity := analysis.SeverityWarning
indexSet, err := optimizer.NewRuleSetFromFilter("dql-index-warn", optimizer.RuleFilter{
    Tags:             []string{"index"},
    StatementClasses: []optimizer.StatementClass{optimizer.StatementClassDQL},
    MinSeverity:      &minSeverity,
})
if err != nil {
    return err
}

// 3. 单次请求使用该规则集。
result, err := agent.Analyze(ctx, sql, mysql.WithRequestRuleSet(indexSet))

// 4. 或设置 Agent 默认规则集，单次请求再覆盖它。
agent, err := mysql.NewAgent(ctx, dsn, mysql.WithRuleSet(indexSet))
result, err = agent.Analyze(ctx, sql)
styleSet, err := optimizer.BuiltinRuleSet("style")
result, err = agent.Analyze(ctx, sql, mysql.WithRequestRuleSet(styleSet))
```

只做静态分析时使用 `AnalyzeStatic`；传入包含 EXPLAIN 依赖的规则集时，这些子规则会被跳过，结果只包含可由 AST 证明的检查：

```go
staticSet, err := optimizer.BuiltinRuleSet("static")
result, err := agent.AnalyzeStatic(ctx, sql, mysql.WithRequestRuleSet(staticSet))
```

若需要预览而不立即创建规则集，直接调用 `FilterRules`，展示结果中的 `Name` 后把用户选中的名字传给 `NewRuleSet`。`RuleSet.Rules` 保存子规则名时是稳定快照；保存父规则名则会在后续展开时吸收该父规则新增的子规则。

`OptimizeResult.RulesUsed` 是本次实际允许运行的子规则集合，已经应用请求规则集和 `DisabledRules`；它不表示每条规则都产生了 Issue。`RuleSetName` 只用于排障和结果回显。

---

## 16. 决策摘要

1. 库提供目录、过滤、规则集值对象；不提供模板存储。
2. 过滤是创建 / 预览阶段的事；Analyze 只吃稳定名字白名单。
3. 过滤轴：名字、Tag、Category、StatementClass、DefaultSeverity、Source / Requires。轴间 AND，轴内 OR。
4. 「索引相关」用 Tag `index`，不用单一 Category。
5. 「DQL」用规则适用语句种类，不用当前 SQL 类型，匹配方式为包含而非互斥。
6. Severity 过滤用目录默认级别，不用运行时 Issue 级别。
7. 白名单 + 原有 `DisabledRules` 减集；默认不传则行为不变。
8. 父名是快捷方式；只选子规则时父 `Analyze` 仍进入。
9. AST-only 集合跳过 DB；无索引候选跳过 WhatIf。
10. 内置模板即时展开，用户保存的名字列表是快照。
