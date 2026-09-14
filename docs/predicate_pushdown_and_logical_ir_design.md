# Logical SQL IR 与 Predicate Pushdown 设计

## 1. 文档目的

本文设计 `sql-gunyu` 后续的 SQL 逻辑抽象和 predicate pushdown 机制。

当前 `pkg/mysql/explain/virtual_table.go` 中的 `VirtualTable` 同时承担了 query block、物理表、JOIN、CTE、字段依赖、下推状态、EXPLAIN 映射和部分成本模型输入等职责。这个结构可以支持当前规则，但当系统继续增加 SQL 语义分析、SQL 改写、what-if、跨数据库和复杂 CTE 能力时，原始 SQL 结构与启发式尝试结果不能继续保存在同一份可变对象中。

本文的核心要求是：

1. 保留 SQL 尝试前的原始逻辑结构；
2. 生成独立的 predicate pushdown 候选结构；
3. 记录每个 predicate 的复制、移动、部分下推、拒绝和未知原因；
4. 让规则同时访问 before、after 和结构差异；
5. 明确区分语义证明、条件安全和启发式尝试；
6. 让 EXPLAIN、metadata、statistics 和内部 cost 成为外部证据，而不是污染原始逻辑模型；
7. 采用渐进式改造，避免一次性重写现有 optimizer 和 cost 模块。

## 2. 背景与问题

当前实现中，`VirtualTable` 主要包含以下信息：

- 物理表、子查询、JOIN、UNION、CTE 定义和 CTE 引用；
- SELECT、WHERE、JOIN、ORDER BY、GROUP BY 的字段集合；
- `SELECT *` 展开后的列集合；
- `WhereExpr`、`WhereDNF` 和 `Having`；
- `BlockPushdown` 下推屏障；
- `TableAccess` EXPLAIN 结果；
- `IsPushedDown` 字段传播状态。

当前 predicate pushdown 会向子节点写入 `WhereDNF`，例如将子节点的 `WhereDNF` 与新下推条件合并。这样会产生以下问题：

- 原始 WHERE 与派生 WHERE 混在一起；
- 规则无法确定某个条件是 SQL 原文存在，还是优化尝试生成；
- 多次尝试无法并存；
- before 结构可能被覆盖，无法进行前后比较；
- DNF 展开或截断后，原始布尔结构可能丢失；
- EXPLAIN、metadata 和 cost 信息容易与 SQL 逻辑语义混用；
- 规则只能依赖表名、别名和指针关系，复杂 CTE、相关子查询和同名关系下容易产生歧义。

## 3. 设计原则

### 3.1 原始逻辑结构不可变

Parser 和 Binder 产生的原始逻辑查询是所有规则的共同基线。任何 rewrite 或 heuristic attempt 都不得修改它。

### 3.2 候选结构不是实际执行计划

Predicate pushdown 产生的是逻辑候选结构。它不代表 MySQL 一定采用该结构，也不代表实际执行时间一定下降。

### 3.3 变换和选择分离

Rewrite rule 负责生成候选；cost model 负责在同一模型下比较候选；规则负责根据差异生成诊断或建议。不能把“可以生成”直接等同于“应该采用”。

### 3.4 原始表达式和分析摘要并存

原始布尔表达式必须保留。DNF、conjunct、列依赖和可下推片段都是派生摘要，不能替代原始表达式。

### 3.5 未知必须显式表达

缺少 catalog、类型、NULL 语义、函数属性或 DNF 展开预算时，应表达为 `Unknown`、`Partial` 或 `Degraded`，不能伪装成空集合或安全结论。

### 3.6 规则必须能看到完整证据链

规则需要知道：

```text
原始结构
  → 尝试策略
  → 候选结构
  → 具体差异
  → 安全判断
  → 成本或统计证据
  → 最终诊断
```

## 4. 业界参考模型

成熟数据库通常将 SQL 处理分为：

```text
Parser AST
    ↓
Binder / Validator
    ↓
Bound Query Tree
    ↓
Logical Relational Plan
    ↓
Rewrite Candidates
    ↓
Physical Plan / Cost
```

DuckDB 区分 Parser、Binder、Logical Planner 和 Physical Plan。Parser 不依赖 catalog，Binder 负责表、列和类型绑定，Logical Planner 再创建逻辑算子树。

Apache Calcite 使用 SQL parse tree 和 relational expression 两类结构。逻辑关系算子包括 `TableScan`、`Project`、`Filter`、`Join`、`Aggregate`、`Sort`、`Union` 和 `Window`。Planner rule 生成保持语义的候选表达式，planner 再使用 cost model 进行选择。

PostgreSQL 也区分 query tree、优化阶段的 path 和最终执行 plan。Path 只保留优化决策需要的信息，最终 plan 在选出 cheapest path 后生成。

因此，本项目不需要立即复制完整数据库优化器，但应采用相同的边界：

```text
AST ≠ Bound Logical Query ≠ Rewrite Candidate ≠ EXPLAIN ≠ Cost
```

## 5. 总体架构

建议的分析上下文如下：

```text
AnalysisContext
├── OriginalQuery
│   ├── QueryBlocks
│   ├── RelationNodes
│   ├── Expressions
│   ├── Predicates
│   └── Bindings
│
├── RewriteEvaluation
│   ├── PredicatePushdownAttempt
│   │   ├── Before
│   │   ├── After
│   │   ├── Decisions
│   │   ├── Diff
│   │   ├── Safety
│   │   └── HeuristicStatus
│   └── SelectedAttempt
│
├── CatalogSnapshot
├── StatisticsSnapshot
├── ExplainSnapshot
└── CostSnapshot
```

数据流为：

```text
SQL
 ↓
Parser AST
 ↓
Binder
 ↓
Original LogicalQuery
 ↓
Static Rules
 ↓
Rewrite Attempts
 ↓
Candidate LogicalQuery
 ↓
Diff / Safety / Cost
 ↓
Rules and Suggestions
```

## 6. Logical Query 模型

### 6.1 LogicalQuery

```go
type LogicalQuery struct {
	Root       RelationNode
	Blocks     map[QueryBlockID]*QueryBlock
	Predicates map[PredicateID]*Predicate
	Bindings   map[BindingID]*ColumnBinding
	Schema     OutputSchema
}
```

`LogicalQuery` 只表达 SQL 的逻辑语义，不保存 EXPLAIN 和 cost 结果。

### 6.2 QueryBlock

```go
type QueryBlock struct {
	ID          QueryBlockID
	From        RelationNode
	Projection  []ProjectionExpr
	Predicates  []PredicateRef
	GroupBy     []Expr
	Having      []Expr
	OrderBy     []OrderItem
	Limit       *LimitSpec
	Distinct    bool
	Windows     []WindowSpec
	SourceSpan  SourceSpan
}
```

一个顶层 SELECT、derived table、CTE 查询体和集合运算分支都可以拥有自己的 `QueryBlockID`。

### 6.3 RelationNode

```go
type RelationNode interface {
	relationNode()
	ID() RelationID
	OutputSchema() OutputSchema
}
```

推荐的关系节点包括：

```go
type TableScan struct {
	ID     RelationID
	Schema string
	Table  string
	Alias  string
}

type Filter struct {
	Input      RelationNode
	Predicates []PredicateRef
}

type Project struct {
	Input RelationNode
	Items []ProjectionExpr
}

type Join struct {
	Left       RelationNode
	Right      RelationNode
	JoinType   JoinType
	Conditions []PredicateRef
}

type Aggregate struct {
	Input  RelationNode
	GroupBy []Expr
	Items  []AggregateExpr
}

type Sort struct {
	Input RelationNode
	Items []OrderItem
}

type Limit struct {
	Input  RelationNode
	Count  Expr
	Offset Expr
}

type SetOp struct {
	Op     SetOpType
	Inputs []RelationNode
}
```

当前 `VirtualTable` 可以作为过渡适配层映射到这些关系节点，但新功能不应继续扩展一个“所有节点都是 VirtualTable”的模型。

## 7. Binding、Schema 和 Expression

### 7.1 ColumnBinding

列归属不应主要依赖表名和别名字符串，而应使用稳定的 binding identity：

```go
type ColumnBinding struct {
	ID          BindingID
	QueryBlock  QueryBlockID
	Relation    RelationID
	Column      string
	Alias       string
	Type        TypeInfo
	Nullable    Knowledge[bool]
	Origin      ColumnOrigin
}
```

这样可以处理：

- 同名表和同名列；
- alias shadowing；
- CTE 多次引用；
- derived table 输出列；
- 相关子查询；
- LATERAL 或父作用域引用。

### 7.2 SchemaKnowledge

`SELECT *` 展开需要区分没有列和不知道列：

```go
type SchemaKnowledge uint8

const (
	SchemaUnknown SchemaKnowledge = iota
	SchemaPartial
	SchemaComplete
)
```

`OutputSchema` 至少应包含：

```go
type OutputSchema struct {
	Knowledge SchemaKnowledge
	Columns  []OutputColumn
}
```

静态分析没有 catalog 时，`SELECT *` 应产生 `SchemaUnknown`，而不是空的完整 schema。

### 7.3 Expression

`VirtualField` 可以继续作为字段依赖的兼容结构，但新的逻辑模型应单独保存表达式树：

```go
type Expr struct {
	Kind       ExprKind
	Children   []Expr
	Binding    *BindingID
	Type       TypeInfo
	Nullable   Knowledge[bool]
	Determinism Determinism
	SourceSpan SourceSpan
}
```

表达式模型需要能够表示：

- 列引用；
- 常量和参数；
- 函数调用；
- 二元和一元运算；
- CASE；
- CAST；
- 聚合函数；
- 窗口函数；
- 子查询；
- NULL 传播和三值逻辑相关属性。

## 8. Predicate 模型

### 8.1 Predicate

```go
type Predicate struct {
	ID           PredicateID
	Expr         Expr
	Origin       PredicateOrigin
	Scope        QueryBlockID
	References   []BindingID
	Nullability  NullBehavior
	Determinism  Determinism
	SourceSpan   SourceSpan
}
```

```go
type PredicateOrigin uint8

const (
	PredicateFromWhere PredicateOrigin = iota
	PredicateFromJoinOn
	PredicateFromHaving
	PredicateGenerated
)
```

每个原始 predicate 都必须有稳定的 `PredicateID`。不能只通过表达式字符串或指针地址识别 predicate。

### 8.2 原始表达式与派生摘要

原始表达式必须保留：

```text
OriginalPredicate.Expr
```

以下内容只能作为派生摘要：

- conjunct；
- DNF；
- 原子条件；
- 列依赖；
- 可下推片段；
- 估算选择率。

如果 DNF 超过上限，必须记录：

```go
type PredicateAnalysis struct {
	Original   PredicateRef
	Atoms      []PredicateAtom
	Conjuncts  []PredicateConjunct
	Pushable   []PushableFragment
	Residual   PredicateRef
	Overflow   bool
	Completeness AnalysisCompleteness
}
```

`Overflow == true` 时，原始表达式和 residual 必须继续保留。

## 9. Predicate Pushdown Attempt

### 9.1 Attempt 结构

一次下推是一个独立的尝试对象：

```go
type PushdownAttempt struct {
	ID          AttemptID
	Strategy    string
	Base        *LogicalQuery
	Candidate   *LogicalQuery
	Decisions   []PushdownDecision
	Diff        QueryDiff
	Safety      SafetyAssessment
	Heuristic   HeuristicAssessment
	Cost        *CostComparison
	Status      AttemptStatus
}
```

`Base` 和 `Candidate` 都必须可以被规则读取。

### 9.2 Action

```go
type PushdownAction uint8

const (
	PushdownKept PushdownAction = iota
	PushdownCopied
	PushdownMoved
	PushdownPartiallyCopied
	PushdownRejected
	PushdownUnknown
)
```

语义：

| Action | 含义 |
|---|---|
| `Kept` | 没有进行下推尝试，原位置保持不变 |
| `Copied` | 子节点增加条件，原位置仍保留 |
| `Moved` | 条件从原位置移到子节点 |
| `PartiallyCopied` | 只有部分 conjunct 或表达式片段被复制 |
| `Rejected` | 根据已知语义明确拒绝 |
| `Unknown` | 信息不足，无法判断 |

默认启发式策略应优先使用 `Copied`，并要求上层重新检查原 predicate。只有在完成语义证明后，才允许使用 `Moved`。

### 9.3 Decision

```go
type PushdownDecision struct {
	PredicateID        PredicateID
	FromNode           RelationID
	ToNode             RelationID
	Action             PushdownAction
	Reason             PushdownReason
	Proof              PushdownProof
	Confidence         Confidence
	Recheck            RecheckPolicy
	DerivedPredicateID *PredicateID
}
```

必须能够回答：

- 哪个 predicate 被尝试；
- 从哪个关系节点到哪个关系节点；
- 是复制、移动、部分复制还是拒绝；
- 为什么做出这个决定；
- 是否有语义证明；
- 是否必须保留 residual；
- 该结果是否只是启发式。

## 10. QueryDiff

规则不应自行比较两棵逻辑树。统一生成结构差异：

```go
type QueryDiff struct {
	AddedFilters     []FilterDiff
	RemovedFilters   []FilterDiff
	MovedPredicates  []PredicateMove
	CopiedPredicates []PredicateCopy
	Residuals        []PredicateRef
	ChangedSchemas   []SchemaChange
	ChangedBarriers  []BarrierChange
}
```

```go
type PredicateMove struct {
	PredicateID PredicateID
	From        RelationID
	To          RelationID
	Recheck     RecheckPolicy
}
```

`QueryDiff` 是规则最适合消费的结构，因为它直接说明候选做了什么，而不要求规则了解候选树的内部布局。

## 11. 下推算法

### 11.1 总体流程

```text
1. 读取 Original LogicalQuery
2. 收集原始 predicates
3. 分析每个 predicate 的引用关系
4. 判断目标关系节点
5. 判断 JOIN、NULL、聚合、窗口、LIMIT 和集合运算边界
6. 生成 PushdownDecision
7. 在候选副本上应用安全的复制或移动
8. 校验 Candidate LogicalQuery
9. 生成 QueryDiff
10. 进行安全、完整性和启发式状态评估
11. 在需要时进行同模型 cost 比较
```

### 11.2 接口

```go
func TryPredicatePushdown(
	base *LogicalQuery,
	opts PushdownOptions,
) (*PushdownAttempt, error)
```

伪代码：

```go
func TryPredicatePushdown(
	base *LogicalQuery,
	opts PushdownOptions,
) (*PushdownAttempt, error) {
	attempt := &PushdownAttempt{
		Base:     base,
		Strategy: opts.Strategy,
	}

	candidate := base.CloneForRewrite()

	for _, predicate := range base.PredicatesInStableOrder() {
		placements := derivePlacements(base, predicate, opts)

		for _, placement := range placements {
			decision := evaluatePlacement(base, predicate, placement)
			attempt.Decisions = append(attempt.Decisions, decision)

			switch decision.Action {
			case PushdownCopied:
				addCandidateFilter(candidate, placement.Target, predicate)
			case PushdownPartiallyCopied:
				addCandidateFilter(candidate, placement.Target, placement.Derived)
			case PushdownMoved:
				removePredicate(candidate, placement.Source, predicate.ID)
				addCandidateFilter(candidate, placement.Target, predicate)
			}
		}
	}

	if err := ValidateLogicalQuery(candidate); err != nil {
		return nil, err
	}

	attempt.Candidate = candidate
	attempt.Diff = DiffLogicalQueries(base, candidate)
	attempt.Safety = AssessPushdownSafety(base, candidate, attempt.Decisions)
	attempt.Status = DetermineAttemptStatus(attempt)
	return attempt, nil
}
```

### 11.3 Candidate 复制方式

候选结构不能通过原地修改 `base` 生成。

短期可以使用深拷贝：

```go
candidate := base.CloneForRewrite()
```

中长期建议使用 persistent/immutable node，只复制发生变化的路径：

```text
未修改节点共享
修改路径复制
原始树保持不可变
多个候选可以共享基础节点
```

这可以减少大型 SQL 的复制开销，并允许多个策略候选并存。

## 12. 下推安全规则

### 12.1 INNER JOIN

对于 INNER JOIN，predicate 只引用一侧关系时，通常可以作为候选复制到该侧：

```sql
SELECT *
FROM a
JOIN b ON a.id = b.a_id
WHERE a.x > 10;
```

候选：

```text
Join
├── Filter(a.x > 10)
│   └── a
└── b
```

但仍需保留上层 residual，除非证明该过滤在逻辑上已被完整覆盖。

### 12.2 LEFT/RIGHT JOIN

外连接必须考虑保留行和 NULL-extended 行。

```sql
SELECT *
FROM a
LEFT JOIN b ON a.id = b.a_id
WHERE b.x > 10;
```

不能仅因为 predicate 只引用 `b` 就把它无条件移动到右侧。需要分析：

- predicate 是否 NULL-rejecting；
- 过滤放在 ON 还是 WHERE；
- 是否会改变保留行；
- 是否可以先将外连接证明为内连接；
- 是否存在重复行变化。

无法证明时：

```text
Action = PushdownUnknown 或 PushdownRejected
Recheck = Required
ExecutableRewrite = false
```

### 12.3 OR

OR 不能简单按列引用拆分。

```sql
WHERE a.x = 1 OR b.y = 2
```

不能直接把两个分支分别下推并声称等价。

只有在每个分支都能安全映射到同一目标关系，或者有完整的逻辑等价证明时，才允许生成可执行候选。否则保留原始 predicate。

### 12.4 NOT、NULL 和三值逻辑

默认保守处理：

- `IS NULL`、`IS NOT NULL` 不自动视为 NULL-rejected；
- `NOT IN` 必须考虑 NULL 语义；
- `NOT` 和复杂布尔表达式不自动下推；
- 函数调用默认视为 NULL 和确定性未知；
- 隐式类型转换、collation 和字符集不明确时降级。

### 12.5 聚合、GROUP BY、HAVING

聚合前后的列语义不同。

```sql
SELECT user_id, COUNT(*)
FROM orders
GROUP BY user_id
HAVING COUNT(*) > 10;
```

`HAVING` 不能作为普通 WHERE predicate 直接下推。只有当 predicate 只引用分组键、且已证明等价时，才可以生成条件候选。

### 12.6 DISTINCT、窗口、ORDER BY 和 LIMIT

这些算子可能改变行数、重复行、顺序或可观察结果。

默认规则：

- `DISTINCT` 下方的过滤需要保留重复行语义证明；
- 窗口函数前的过滤可能改变窗口输入集合；
- `ORDER BY + LIMIT` 下的过滤可能改变返回行；
- 单独 `ORDER BY` 的下推需要判断是否影响窗口或 LIMIT；
- LIMIT 不能仅靠“条件只引用一个表”判断安全。

### 12.7 CTE 和 derived table

CTE 定义和引用必须区分：

- CTE 定义是一个逻辑关系；
- CTE 引用是一个带 scope 的引用；
- 多个 CTE 引用不能简单复制成独立定义；
- 递归 CTE 默认禁止普通 predicate pushdown；
- materialized 和 inlined 语义必须作为独立状态处理；
- derived table 的输出 schema 必须明确，未知时不能假设列可见。

## 13. Copy、Move 和 Residual 策略

推荐的安全优先级：

```text
1. 生成下层 Copy
2. 保留上层原始 predicate
3. 标记 RecheckRequired
4. 进行候选 cost 估算
5. 只有语义证明完整时才允许 Move
```

候选结构可以表示为：

```text
Join
├── Filter(a.x > 10)       generated copy
│   └── a
├── b
└── Residual(a.x > 10)     original predicate retained
```

`Moved` 只适用于：

- 原 predicate 的语义已经被目标节点完整覆盖；
- 目标节点的输出语义和原位置一致；
- NULL、重复行、排序、聚合和锁行为没有变化；
- 规则有足够的 proof metadata；
- 任何 residual 删除都可解释。

## 14. 多个 Pushdown 策略

不能只维护一个全局候选。建议保留多个 attempt：

```go
type RewriteEvaluation struct {
	Base     *LogicalQuery
	Attempts []*PushdownAttempt
	Selected *PushdownAttempt
	Reason   SelectionReason
}
```

可能的策略：

```text
predicate_pushdown/v1/conjunct_only
predicate_pushdown/v1/inner_join_only
predicate_pushdown/v1/null_rejecting_outer_join
predicate_pushdown/v1/pushdown_plus_projection_pruning
```

每个 attempt 必须有独立 identity，成本比较不能混淆不同策略、不同模型或不同统计输入。

`Selected` 只代表内部模型下选中的候选，不能表示数据库一定采用该计划。

## 15. 规则访问接口

分析上下文建议提供：

```go
type AnalysisContext struct {
	OriginalQuery *LogicalQuery
	Rewrites      *RewriteEvaluation
	Evidence      EvidenceBundle
}
```

规则使用方式：

```go
func (r *PredicatePushdownRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	for _, attempt := range ctx.Rewrites.Attempts {
		before := attempt.Base
		after := attempt.Candidate
		diff := attempt.Diff

		// 使用 before 判断原始 SQL 事实
		// 使用 after 判断候选结构
		// 使用 diff 判断变换内容
		// 使用 Safety 和 Heuristic 判断建议是否可执行
		_ = before
		_ = after
		_ = diff
	}
	return result
}
```

规则用途建议如下：

| 规则类型 | 主要输入 |
|---|---|
| SQL 风格规则 | `OriginalQuery` |
| 字段归属规则 | `OriginalQuery` 和 bindings |
| 下推机会规则 | `OriginalQuery + Candidate + Diff` |
| 语义风险规则 | `OriginalQuery + Decisions + Safety` |
| what-if 成本 | `Candidate + CostComparison` |
| EXPLAIN 对照 | `Candidate + ExplainSnapshot` |
| 可执行 SQL 改写 | 仅使用 proof 完整的 attempt |

## 16. Safety、Confidence 和 Heuristic

### 16.1 Safety

```go
type SafetyAssessment struct {
	Status       SafetyStatus
	Proofs       []SafetyProof
	Missing      []SafetyRequirement
	SemanticRisk []SemanticRisk
}
```

```text
ProvenSafe
ConditionallySafe
HeuristicOnly
Unsafe
Unknown
```

### 16.2 HeuristicAssessment

```go
type HeuristicAssessment struct {
	IsHeuristic bool
	Reasons     []string
	Completeness AnalysisCompleteness
	Warnings    []string
}
```

启发式尝试可以用于：

- 内部 cost 比较；
- 机会识别；
- 解释性诊断；
- 候选计划展示。

启发式尝试不能直接生成无条件可执行的 SQL 改写或 DDL。

## 17. EXPLAIN、Metadata 和 Cost 边界

建议使用独立快照：

```go
type AnalysisSnapshot struct {
	Query      *LogicalQuery
	Rewrites   *RewriteEvaluation
	Catalog    *CatalogSnapshot
	Statistics *StatisticsSnapshot
	Explain    *ExplainSnapshot
	Cost       *CostSnapshot
}
```

边界如下：

```text
LogicalQuery       SQL 逻辑语义
CatalogSnapshot    表、列、索引、类型和约束事实
StatisticsSnapshot 行数、NDV、histogram 等统计事实
ExplainSnapshot    数据库实际返回的计划事实
CostSnapshot       项目内部模型的成本比较
```

不要把以下内容继续直接写回原始逻辑节点：

```go
TableAccess
CostInfo
IsPushedDown
BlockPushdown
```

对应迁移方向为：

| 当前字段 | 目标结构 |
|---|---|
| `IsPushedDown` | `PushdownDecision` |
| `BlockPushdown` | 独立的 semantic barrier/proof |
| `TableAccess` | `ExplainSnapshot` annotation |
| cost 信息 | `CostSnapshot` |
| metadata | 通过 `RelationID` 和 `BindingID` 关联 |

## 18. VirtualTable 的渐进式改造

### 阶段一：保存原始状态

保持现有 `VirtualTable` API，新增候选容器：

```go
type VirtualTableVariant struct {
	Base      *VirtualTable
	Candidate *VirtualTable
	Decisions []PushdownDecision
	Diff      QueryDiff
	Safety    SafetyAssessment
}
```

将当前 `ComputePushdown` 改造为返回 variant，不再修改传入的 base。

### 阶段二：拆分原始和派生 predicate

保留：

```go
WhereDNF
```

表示原始 SQL WHERE 的派生摘要；新增：

```go
PushedPredicates  []*PushedPredicate
ResidualPredicates []*PredicateRef
```

不得使用修改后的 `WhereDNF` 覆盖原始 WHERE。

### 阶段三：引入稳定 ID

新增并逐步使用：

```text
QueryBlockID
RelationID
BindingID
PredicateID
AttemptID
```

旧规则可以继续使用表名和别名，新规则优先使用 ID。

### 阶段四：拆分 EXPLAIN annotation

让 `MapToExplain` 产生独立的 EXPLAIN annotation，并通过 `RelationID` 或 query block identity 关联到逻辑查询。

### 阶段五：将 PushdownChecker 迁移为 RewriteRule

```go
type RewriteRule interface {
	Name() string
	Match(*LogicalQuery) bool
	Apply(*LogicalQuery) (*RewriteResult, error)
}
```

predicate pushdown 只是 rewrite rule 的一种，未来可以统一容纳：

- join predicate propagation；
- projection pruning；
- constant folding；
- subquery decorrelation；
- HAVING 到 WHERE 的受限变换。

## 19. 测试设计

### 19.1 Logical IR

应验证：

- query block ID 稳定；
- relation ID 和 binding ID 稳定；
- alias、schema 和列归属正确；
- CTE 定义和引用正确；
- 相关子查询的父作用域引用正确；
- `SELECT *` 在 unknown、partial、complete schema 下行为不同；
- 原始表达式没有被改写。

### 19.2 Pushdown 正例

至少覆盖：

- INNER JOIN 单表 equality；
- INNER JOIN 单表 range；
- 多个独立 conjunct；
- derived table 输出列映射；
- CTE 单引用；
- 可安全复制但保留 residual 的场景。

### 19.3 Pushdown 反例

至少覆盖：

- LEFT JOIN 保留行；
- RIGHT JOIN 保留行；
- `IS NULL`；
- `NOT IN` 与 NULL；
- 跨表 OR；
- NOT 和复杂布尔表达式；
- 聚合、HAVING、DISTINCT；
- 窗口函数；
- ORDER BY + LIMIT；
- UNION、INTERSECT、EXCEPT；
- 递归 CTE；
- 相关子查询。

### 19.4 Attempt 前后测试

每个测试至少断言：

```text
Base 未变化
Candidate 变化符合预期
PredicateID 保持稳定
Decision.Action 正确
Decision.Reason 存在
Residual 是否保留正确
Safety 状态正确
Diff 内容正确
```

### 19.5 DNF 和降级

应验证：

- DNF 未超限时摘要完整；
- DNF 超限时保留原始表达式；
- `Overflow` 明确传递；
- 不会用截断 DNF 生成不完整候选；
- 输出稳定，不依赖 map 遍历顺序。

### 19.6 并发和不可变性

应验证：

- 多个 attempt 并行生成不修改 base；
- candidate 之间互不影响；
- 共享未修改节点不会被原地修改；
- race 测试通过；
- 相同输入多次生成相同 fingerprint 和 diff。

### 19.7 Cost 和 EXPLAIN

应验证：

- before 和 after 使用同一个 cost provider、model identity、scope 和 unit；
- cost 结果与数据库原生 EXPLAIN 明确区分；
- candidate 未使用、无收益或不可评估时有明确状态；
- 不把模型成本下降表述为实际耗时等比例下降；
- 缺少 metadata 时不生成伪造的索引或可执行改写结论。

## 20. 兼容性和错误处理

### 20.1 现有 VirtualTable API

项目未完成迁移前，保留现有 `VirtualTable` 作为 adapter。新逻辑通过 adapter 读取逻辑 query 和 variant，不要求所有旧规则一次迁移。

### 20.2 Builder 错误

静态路径不得忽略 `BuildVirtualTable` 错误：

```go
vtable, err := builder.BuildVirtualTable(stmt)
if err != nil {
	return nil, fmt.Errorf("build virtual table for static analysis: %w", err)
}
```

不支持的 statement、无法绑定的列和未知 schema 应产生明确错误或降级状态，不能静默返回空结构。

## 21. 非目标

本文不要求：

- 复制 MySQL 优化器的全部执行计划枚举；
- 证明候选结构一定被 MySQL 采用；
- 通过静态 SQL 推断真实执行时间；
- 在没有 catalog 时完整展开所有 `SELECT *`；
- 一次性替换所有现有 `VirtualTable` 使用方；
- 为所有 SQL 方言立即建立完全统一的物理执行模型。

## 22. 验收标准

第一阶段完成的最低标准：

1. 原始 `VirtualTable` 或 `LogicalQuery` 在 pushdown 后保持不变；
2. 候选结构可以独立读取；
3. 每个下推 predicate 有稳定 ID；
4. 每个决策有 action、reason、safety 和 recheck 状态；
5. 规则可以访问 before、after 和 diff；
6. DNF overflow 不丢失原始 predicate；
7. 外连接、NULL、聚合、窗口、LIMIT 和集合运算有保守降级；
8. EXPLAIN 和 cost 不写入原始逻辑语义；
9. 静态分析不依赖数据库连接；
10. 离线单元测试和 race 测试覆盖不可变性及候选隔离。

## 23. 最终结构

最终推荐模型如下：

```text
AnalysisContext
├── OriginalQuery
│   ├── QueryBlocks
│   ├── RelationNodes
│   ├── Expressions
│   ├── Predicates
│   └── Bindings
│
├── RewriteEvaluation
│   ├── PredicatePushdownAttempt
│   │   ├── Before -> OriginalQuery
│   │   ├── After  -> CandidateQuery
│   │   ├── Decisions
│   │   ├── Diff
│   │   ├── Safety
│   │   └── HeuristicStatus
│   └── SelectedAttempt
│
├── CatalogSnapshot
├── StatisticsSnapshot
├── ExplainSnapshot
└── CostSnapshot
```

该结构同时满足三类需求：

- 静态规则可以分析 SQL 原貌；
- 启发式 rewrite 可以生成和比较候选；
- cost、EXPLAIN 和 metadata 可以提供独立证据。

最关键的实现约束是：

```text
Original 永远不可变。
Candidate 是尝试结果。
Decision 记录变换过程。
Diff 供规则使用。
Safety 决定能否生成可执行建议。
Cost 只表达内部模型中的相对比较。
```
