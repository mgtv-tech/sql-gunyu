# How to Write and Contribute Rules


This document is intended for `sql-gunyu` core developers and community contributors. It provides a detailed guide on how to develop, register, test, and maintain a new SQL auditing rule for the optimization engine.

---

## 1. Architectural Overview & Core Principles

In `sql-gunyu`, a **Rule** is responsible end-to-end for **diagnosing issues (`Issue`)** and **providing optimization suggestions (`Suggestion`)**. All rules reside in the optimizer layer (`pkg/mysql/optimizer/` or `pkg/postgresql/optimizer/`) and consume data provided by the underlying parser, execution plan, and metadata layers.

Before writing a rule, keep these core principles in mind:

### 1.1 Strict Layer Boundaries
- **Syntax and AST defects**: Belong to the Parser / Binder layer;
- **Native execution plans and node mappings**: Belong to the EXPLAIN layer;
- **Metadata and statistical sampling**: Belong to the DB / Metadata layer;
- **Cost modeling and candidate index generation**: Belong to the Cost layer;
- **Rules layer (Optimizer)**: Diagnoses issues and makes recommendations solely based on evidence provided by the layers above. **Never introduce hardcoded SQL string trimming, regexes, or ad-hoc string inspections in the rule layer to work around defects in underlying layers.**

### 1.2 SQL Semantic Safety First
- Recommendations and rewrites must never silently change query semantics, including:
  - `NULL` semantics and three-valued logic;
  - Implicit type conversions, character sets, and collation differences;
  - Preserved row semantics and predicate pushdown boundaries in `LEFT / RIGHT JOIN`;
  - Differences in `IN`, `NOT IN`, and `EXISTS` behavior in the presence of `NULL`;
  - Aggregation logic in `DISTINCT`, `GROUP BY`, `HAVING`, and window functions;
  - Determinism in `ORDER BY`, `LIMIT`, and `OFFSET`;
  - Target relations, lock scopes, and safe scan scopes in `UPDATE` / `DELETE`.
- **When 100% semantic safety cannot be mathematically or logically proven, never output executable rewrite SQL or DDL. Only provide explanatory hints or graceful fallbacks.**

### 1.3 Evidence-Based Reasoning
- **Static AST rules can only state facts provable from the SQL text alone** (such as `SELECT *`, `LIMIT` without `ORDER BY`, or wrapping indexed columns in functions).
- Any conclusion depending on **table data volume, actual cardinality, column selectivity, index existence, or whether the engine truly performed a full table scan** must declare dependencies on EXPLAIN or Metadata evidence, and must never be conjectured by a static AST rule.

### 1.4 Determinism & Concurrency Safety
- Analysis output must be 100% deterministic. **Never depend on current system time, unseeded random number generators, or Go map iteration order.**
- All metadata, caches, and execution contexts accessed within a rule are treated as concurrently read-only. **Never mutate shared objects in place.**

---

## 2. Rule Interface Contract & Dependency Declaration

### 2.1 The Rule Interface
Taking the MySQL rules engine (`pkg/mysql/optimizer/`) as an example, rules implement the `Rule` interface:

```go
// Rule is responsible end-to-end for: Issue diagnosis + Suggestion generation
type Rule interface {
    // Name returns the major rule family name (lowercase snake_case, e.g. "sql_style", "where", "join")
    Name() string

    // SubRules declares all sub-rule names contained under this rule family (for toggles, filtering, and docs)
    // Returns sub-names without parent prefix, e.g. []string{"select_star", "limit_no_order_by"}
    SubRules() []string

    // Requires declares the evidence level required by this rule
    Requires() AnalyzerRequires

    // Analyze runs diagnosis and produces suggestions
    Analyze(ctx *AnalyzeContext) *RuleResult
}
```

### 2.2 Evidence Level Declaration (`AnalyzerRequires`)
Rules must accurately declare their required analysis context so the engine can determine in which pipeline phase to execute them:

```go
const (
    RequiresAST      AnalyzerRequires = 1 << iota // AST only (offline static analysis, works without connection)
    RequiresExplain                               // EXPLAIN plan context required
    RequiresBoth     = RequiresAST | RequiresExplain // Both AST and EXPLAIN required
    RequiresMetadata                              // Schema, index definitions, or statistics required
)
```

- **`RequiresAST`**: Runs purely offline (e.g. CI/CD static gates, local pre-commit checks) with zero database connection required;
- **`RequiresExplain` / `RequiresBoth` / `RequiresMetadata`**: Executed only when a live connection or offline fixture replay is available.

### 2.3 `AnalyzeContext`
The `Analyze(ctx *AnalyzeContext)` method receives an analysis context object. Key fields and methods include:
- `ctx.SQL`: Original SQL text;
- `ctx.Stmt`: Parsed Abstract Syntax Tree (AST);
- `ctx.IsEnabled("parent.sub")`: Checks whether a specific sub-rule is enabled by caller configuration;
- `ctx.DiagnosticPolicy`: Severity policies and numerical thresholds (such as `LargeTableRows`);
- `ctx.TableInfos`: Metadata, indexes, and statistics for relevant tables (requires `RequiresMetadata`);
- `ctx.ExplainInfo`: Parsed native execution plan (requires `RequiresExplain`).

---

## 3. Writing Checks with AST Visitors

### 3.1 Visitor Pattern Basics
The MySQL AST in `sql-gunyu` wraps TiDB Parser. Traversing the AST involves implementing the `parser.Visitor` interface:

```go
type Visitor interface {
    // Enter visits a node. Returns (outNode, skipChildren).
    // If skipChildren is true, recursive traversal skips this node's children.
    Enter(n Node) (node Node, skipChildren bool)

    // Leave exits a node.
    Leave(n Node) (node Node, ok bool)
}
```

Call `Accept(visitor)` on an AST node to begin traversal:
```go
stmt.Accept(visitor)
```

### 3.2 Reusing Built-in Visitors
In `pkg/mysql/helper/visitor.go`, the engine provides mature high-frequency visitors. **Always reuse existing visitors before writing custom ones**:

| Built-in Visitor | Purpose |
|---|---|
| `TableNameVisitor` | Collects all table names referenced (including aliases) |
| `ColumnVisitor` | Extracts all column reference expressions |
| `WhereVisitor` | Extracts all condition expressions in WHERE clauses |
| `WhereInVisitor` | Collects all `IN (...)` predicate nodes (`PatternInExpr`) |
| `LimitVisitor` | Extracts LIMIT clauses and offset expressions |
| `SubqueryVisitor` | Extracts nested subquery expressions (`SubqueryExpr`) |
| `JoinVisitor` | Collects JOIN clauses and join conditions |
| `FunctionVisitor` | Collects all function call expressions (`FuncCallExpr`) |

### 3.3 Writing Custom AST Visitors
If built-in visitors do not suffice, implement a dedicated lightweight visitor:

```go
package optimizer

import (
    "github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// columnFunctionVisitor detects function calls on columns in WHERE clauses: FUNC(col) = value
type columnFunctionVisitor struct {
    inWhereClause bool
    badFuncExprs  []*parser.FuncCallExpr
}

func (v *columnFunctionVisitor) Enter(in parser.Node) (parser.Node, bool) {
    switch node := in.(type) {
    case *parser.SelectStmt:
        // Handle subqueries or control traversal depth
    case *parser.FuncCallExpr:
        if v.inWhereClause && containsColumnName(node) {
            v.badFuncExprs = append(v.badFuncExprs, node)
            return in, true // Recorded, skip children
        }
    }
    return in, false
}

func (v *columnFunctionVisitor) Leave(in parser.Node) (parser.Node, bool) {
    return in, true
}
```

---

## 4. Constructing Structured Issues and Suggestions

### 4.1 Issue Fields
When a rule triggers, construct a structured `*Issue`:

```go
issue := &Issue{
    ID:           "RULE_001",
    Rule:         "sql_style.where_column_func",
    Source:       SourceAST,
    Category:     IssueCategoryPerformance,
    Type:         IssueTypeFunctionOnColumn,
    Severity:     analysis.SeverityWarning,
    Clause:       "WHERE",
    Database:     dbName,
    Table:        tableName,
    Columns:      []string{"create_time"},
    QueryBlockID: 1,
    ExplainLine:  -1,
    ExprSQL:      "DATE(create_time) = '2026-01-01'",
    Message:      messageText,
    Detail:       detailText,
    MessageRef:   messageRef,
    DetailRef:    detailRef,
}
```

### 4.2 Dynamic Severity Adjustment (`DiagnosticPolicy`)
Never strictly hardcode `Severity`. Read thresholds from `ctx.DiagnosticPolicy`:
```go
severity := analysis.SeverityWarning
if ctx.TableInfos != nil && isLargeTable(ctx, tableName) {
    severity = analysis.SeverityError
}
issue.Severity = severity
```

### 4.3 Constructing Suggestions
Attach a `*Suggestion` to `issue.Suggestions` when actionable advice is available:

```go
issue.Suggestions = append(issue.Suggestions, &Suggestion{
    ID:       "SUG_001",
    IssueID:  issue.ID,
    Table:    tableName,
    Message:  sugMessageText,
    Reason:   sugReasonText,
    Risk:     "Ensure time zone boundaries match original intent",
    Priority: 1,
    Actions: []*SugAction{
        {
            Type:        ActionRewriteSQL,
            Description: "Rewrite to compare raw column against precomputed range",
            SQL:         "create_time >= '2026-01-01 00:00:00' AND create_time < '2026-01-02 00:00:00'",
        },
    },
})
```

---

## 5. Localization and Internationalization (i18n & locales)

`sql-gunyu` follows the design: **"Source code keeps default English messages, TOML files hold Chinese translations, and runtime supports lossless dynamic re-rendering via MessageRef."**

### Step 1: Declare Messages in Go Code
In `messages.go`:
```go
var (
    OptWhereColumnFuncMessage = &i18n.Message{
        ID:    "OptWhereColumnFuncMessage",
        Other: "Predicate contains function call on column '{{.Column}}', preventing index usage",
    }
    OptWhereColumnFuncDetail = &i18n.Message{
        ID:    "OptWhereColumnFuncDetail",
        Other: "Applying function '{{.Func}}' to column '{{.Column}}' disables B-Tree index range scans. Consider rewriting to compare column values directly against a precomputed range.",
    }
)
```

### Step 2: Configure Translations in `locales/`
In `locales/mysql/zh.toml`:
```toml
[OptWhereColumnFuncMessage]
other = "条件中对列 '{{.Column}}' 使用了函数运算，将导致索引失效"

[OptWhereColumnFuncDetail]
other = "在列 '{{.Column}}' 上使用 '{{.Func}}' 函数会导致 MySQL 无法使用 B-Tree 索引范围扫描。建议改写为将常数端计算完毕后，直接与列的原始值进行范围对比。"
```

### Step 3: Render Messages with `localized`
```go
args := map[string]any{"Column": colName, "Func": funcName}
message, messageRef := localized(ctx, OptWhereColumnFuncMessage, args)
detail, detailRef := localized(ctx, OptWhereColumnFuncDetail, args)

issue.Message = message
issue.Detail = detail
issue.MessageRef = messageRef
issue.DetailRef = detailRef
```

---

## 6. Comprehensive Testing: Positive, Negative, Boundary & Golden Tests

According to `docs/testing.md`, all new rules must have complete offline unit tests. **Unit tests must never depend on the network, live database instances, or local environment variables.**

### 6.1 Four Required Test Scenarios
1. **Positive Test**: Verifies the rule catches the anti-pattern when present. Assert against stable fields (`Type`, `Severity`, `Columns`) rather than fragile description strings.
2. **Negative Test (Zero False-Positive)**: Verifies compliant SQL produces 0 issues.
3. **Boundary & Policy Test**: Verifies behavior with empty table names, alias shadowing, or when rule is disabled via `RulePolicy.DisabledRules`.
4. **Localization Test**: Verifies English output when requested, Chinese output when requested, and correct template parameter replacement.

### 6.2 Test Skeleton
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
        if result.Issues[0].Type != IssueTypeFunctionOnColumn {
            t.Errorf("expected IssueTypeFunctionOnColumn, got %v", result.Issues[0].Type)
        }
    })

    t.Run("Negative_NormalRangeQueryNoIssue", func(t *testing.T) {
        sql := "SELECT id FROM users WHERE create_time >= '2026-01-01 00:00:00'"
        ctx := buildTestContext(t, sql, "en")
        result := rule.Analyze(ctx)
        if len(result.Issues) != 0 {
            t.Fatalf("expected 0 issues, got %d", len(result.Issues))
        }
    })
}
```

---

## 7. Registration and Integration

1. **Register in Default Registry**:
   In `DefaultRegistry()`:
   ```go
   r.RegisterRule(&WhereColumnFuncRule{})
   ```
2. **Update Rule Catalog**:
   In `DefaultRuleCatalog()`, register rule metadata (Category, Tags, Severity, Requires).
3. **Synchronize Documentation**:
   Update `docs/rules/mysql_rules.md` (and `docs/zh-CN/rules/mysql_rules.md`) with rule code, severity, and good/bad examples.

---

## 8. Contributor Checklist

- [ ] **Semantic Safety**: Recommendations do not alter query results or NULL semantics;
- [ ] **Evidence Bounded**: Static rules do not infer data volumes or plans;
- [ ] **Localization Complete**: Default English in Go, Chinese translations in `locales/*/zh.toml`;
- [ ] **Testing Comprehensive**: Offline positive, negative, boundary, and localization tests;
- [ ] **Local Verification Passed**:
  ```bash
  gofmt -w <changed-go-files>
  go test ./pkg/mysql/optimizer/... -count=1
  go vet ./...
  git diff --check
  ```
- [ ] **Documentation Updated**: Rule manuals synchronized.
