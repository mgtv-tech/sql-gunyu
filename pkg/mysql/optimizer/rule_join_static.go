package optimizer

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// JoinStaticRule JOIN 静态分析规则
// 通过 AST 分析 JOIN 相关写法问题（不依赖 EXPLAIN）
type JoinStaticRule struct{}

func (r *JoinStaticRule) Name() string       { return "join_static" }
func (r *JoinStaticRule) SubRules() []string { return checkNames(r.Checks()) }

// Checks declares execution dependencies for each selectable check.
func (r *JoinStaticRule) Checks() []RuleCheck {
	return []RuleCheck{
		{Name: "max_table", Requires: RequiresAST},
		{Name: "no_condition", Requires: RequiresAST},
		{Name: "cross_schema", Requires: RequiresAST, RequiresServerSemantics: true},
		{Name: "where_col_no_alias", Requires: RequiresAST},
		{Name: "field_no_alias", Requires: RequiresAST},
		{Name: "field_wildcard", Requires: RequiresAST},
		{Name: "on_op_col", Requires: RequiresAST},
		{Name: "on_not_index", Requires: RequiresAST | RequiresMetadata},
		{Name: "on_col_type", Requires: RequiresAST | RequiresMetadata},
		{Name: "on_col_charset", Requires: RequiresAST | RequiresMetadata},
	}
}
func (r *JoinStaticRule) Requires() AnalyzerRequires { return RequiresAST }

func (r *JoinStaticRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}

	// 检查 JOIN 表数量
	if ctx.IsEnabled("join_static.max_table") {
		result.Issues = append(result.Issues, r.checkMaxTable(ctx)...)
	}

	// 遍历所有 JOIN 节点进行检查
	joinNodes := r.collectJoinSelects(ctx)
	for _, sel := range joinNodes {
		if ctx.IsEnabled("join_static.cross_schema") {
			result.Issues = append(result.Issues, r.checkCrossSchema(ctx, sel)...)
		}
		if ctx.IsEnabled("join_static.no_condition") {
			result.Issues = append(result.Issues, r.checkNoCondition(ctx, sel)...)
		}
		if ctx.IsEnabled("join_static.where_col_no_alias") {
			result.Issues = append(result.Issues, r.checkWhereColNoAlias(ctx, sel)...)
		}
		if ctx.IsEnabled("join_static.field_no_alias") {
			result.Issues = append(result.Issues, r.checkFieldNoAlias(ctx, sel)...)
		}
		if ctx.IsEnabled("join_static.field_wildcard") {
			result.Issues = append(result.Issues, r.checkFieldWildcard(ctx, sel)...)
		}
		if ctx.IsEnabled("join_static.on_op_col") {
			opIssues, opFacts := r.checkOnOpCol(ctx, sel)
			result.Issues = append(result.Issues, opIssues...)
			result.joinOnFacts = append(result.joinOnFacts, opFacts...)
		}

		// DB 依赖检查
		if ctx.HasDB() {
			onIssues := r.checkJoinOnAndUsing(ctx, sel)
			result.Issues = append(result.Issues, onIssues...)
			result.joinOnFacts = append(result.joinOnFacts, joinTypeCharsetFacts(onIssues)...)
		}
	}

	return result
}

// checkMaxTable 检查 JOIN 表数量是否超限
func (r *JoinStaticRule) checkMaxTable(ctx *AnalyzeContext) []*Issue {
	count := r.getJoinTableCount(ctx.Stmt)
	maxCount := ctx.rulePolicy().MaxJoinTables
	if maxCount <= 0 {
		maxCount = 3
	}
	if count <= maxCount {
		return nil
	}
	params := map[string]any{
		"JoinTableCount":    count,
		"MaxJoinTableCount": maxCount,
	}
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategoryJoin,
		Type:        IssueJoinMaxTable,
		Severity:    analysis.SeverityWarning,
		Clause:      "JOIN",
		ExplainLine: -1,
		Message:     ctx.Localize(OptJoinMaxTableMessage, params),
		MessageRef:  NewMessageRef(OptJoinMaxTableMessage, params),
		Detail:      ctx.Localize(OptJoinMaxTableDetail, nil),
		DetailRef:   NewMessageRef(OptJoinMaxTableDetail, nil),
	}}
}

// checkCrossSchema 检查 JOIN 是否跨库
func (r *JoinStaticRule) checkCrossSchema(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel == nil || sel.From == nil || sel.From.TableRefs == nil {
		return nil
	}

	schemaSet := make(map[string]string)
	var nodes []parser.ResultSetNode
	nodes = append(nodes, sel.From.TableRefs.Left, sel.From.TableRefs.Right)

	for len(nodes) > 0 {
		node := nodes[0]
		nodes = nodes[1:]
		if node == nil {
			continue
		}

		switch n := node.(type) {
		case *parser.TableSource:
			switch src := n.Source.(type) {
			case *parser.TableName:
				schema := src.Schema.O
				if schema == "" {
					schema = ctx.Schema
				}
				// AST-only 模式下，如果缺少 schema 信息则跳过，不做推断
				if schema == "" {
					continue
				}
				key := strings.ToLower(schema)
				if _, exists := schemaSet[key]; !exists {
					schemaSet[key] = schema
				}
			case *parser.Join:
				nodes = append(nodes, src.Left, src.Right)
			}
		case *parser.Join:
			nodes = append(nodes, n.Left, n.Right)
		}
	}

	if len(schemaSet) <= 1 {
		return nil
	}

	schemas := make([]string, 0, len(schemaSet))
	for _, schema := range schemaSet {
		schemas = append(schemas, schema)
	}
	sort.Strings(schemas)
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategoryJoin,
		Type:        IssueJoinCrossSchema,
		Severity:    analysis.SeverityError,
		Clause:      "JOIN",
		Table:       extractFirstTableName(sel),
		ExplainLine: -1,
		Message: ctx.Localize(OptJoinCrossSchemaMessage, map[string]any{
			"Schemas": strings.Join(schemas, ", "),
		}),
		MessageRef: NewMessageRef(OptJoinCrossSchemaMessage, map[string]any{
			"Schemas": strings.Join(schemas, ", "),
		}),
		Detail:    ctx.Localize(OptJoinCrossSchemaDetail, nil),
		DetailRef: NewMessageRef(OptJoinCrossSchemaDetail, nil),
	}}
}

// getJoinTableCount 递归计算 JOIN 表数量
func (r *JoinStaticRule) getJoinTableCount(node parser.Node) int {
	if node == nil {
		return 0
	}
	switch x := node.(type) {
	case *parser.Join:
		return r.getJoinTableCount(x.Left) + r.getJoinTableCount(x.Right)
	case *parser.SelectStmt:
		if x.From == nil {
			return 0
		}
		return r.getJoinTableCount(x.From.TableRefs)
	case *parser.TableSource:
		if x.Source == nil {
			return 0
		}
		switch y := x.Source.(type) {
		case *parser.SelectStmt:
			return r.getJoinTableCount(y)
		case *parser.SubqueryExpr:
			return r.getJoinTableCount(y.Query)
		case *parser.TableName:
			return 1
		case *parser.Join:
			return r.getJoinTableCount(y)
		case *parser.SetOprStmt:
			count := 0
			for _, sel := range y.SelectList.Selects {
				c := r.getJoinTableCount(sel)
				if c > 1 {
					count += c
				}
			}
			return count
		}
	case *parser.InsertStmt:
		count := 0
		if x.Select != nil {
			count += r.getJoinTableCount(x.Select)
		}
		return count
	case *parser.UpdateStmt:
		count := 0
		if x.TableRefs != nil {
			count += r.getJoinTableCount(x.TableRefs.TableRefs)
		}
		return count
	case *parser.DeleteStmt:
		count := 0
		if x.TableRefs != nil {
			count += r.getJoinTableCount(x.TableRefs.TableRefs)
		}
		return count
	}
	return 0
}

// joinSelectVisitor 收集所有包含 JOIN 的 SelectStmt
type joinSelectVisitor struct {
	selects []*parser.SelectStmt
}

func (v *joinSelectVisitor) Enter(node parser.Node) (parser.Node, bool) {
	sel, ok := node.(*parser.SelectStmt)
	if !ok {
		return node, false
	}
	if sel.From == nil {
		return node, false
	}
	if sel.From.TableRefs.Left == nil || sel.From.TableRefs.Right == nil {
		return node, false
	}
	v.selects = append(v.selects, sel)
	return node, false
}

func (v *joinSelectVisitor) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// collectJoinSelects 收集 AST 中所有包含 JOIN 的 SelectStmt
func (r *JoinStaticRule) collectJoinSelects(ctx *AnalyzeContext) []*parser.SelectStmt {
	visitor := &joinSelectVisitor{}
	ctx.Stmt.Accept(visitor)
	return visitor.selects
}

// checkNoCondition 检查 JOIN 是否缺少 ON 条件
func (r *JoinStaticRule) checkNoCondition(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.From.TableRefs.On != nil || len(sel.From.TableRefs.Using) > 0 {
		return nil
	}
	tableName := extractFirstTableName(sel)
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategoryJoin,
		Type:        IssueJoinNoCondition,
		Severity:    analysis.SeverityError,
		Clause:      "JOIN_ON",
		Table:       tableName,
		ExplainLine: -1,
		Message:     ctx.Localize(OptJoinNoConditionMessage, nil),
		MessageRef:  NewMessageRef(OptJoinNoConditionMessage, nil),
		Detail:      ctx.Localize(OptJoinNoConditionDetail, nil),
		DetailRef:   NewMessageRef(OptJoinNoConditionDetail, nil),
	}}
}

// checkWhereColNoAlias 检查 JOIN ON 条件列是否缺少表别名
func (r *JoinStaticRule) checkWhereColNoAlias(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.From.TableRefs.On == nil {
		return nil
	}
	tableName := extractFirstTableName(sel)

	visitor := &columnNameVisitor{}
	sel.From.TableRefs.On.Accept(visitor)

	for _, col := range visitor.columns {
		if col.Table.L == "" {
			return []*Issue{{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategoryJoin,
				Type:        IssueJoinWhereColNoAlias,
				Severity:    analysis.SeverityNotice,
				Clause:      "JOIN_ON",
				Table:       tableName,
				ExplainLine: -1,
				Message:     ctx.Localize(OptJoinWhereColNoAliasMessage, nil),
				MessageRef:  NewMessageRef(OptJoinWhereColNoAliasMessage, nil),
				Detail:      ctx.Localize(OptJoinWhereColNoAliasDetail, nil),
				DetailRef:   NewMessageRef(OptJoinWhereColNoAliasDetail, nil),
			}}
		}
	}
	return nil
}

// checkFieldNoAlias 检查 JOIN SELECT 字段是否缺少表别名
func (r *JoinStaticRule) checkFieldNoAlias(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.Fields == nil || len(sel.Fields.Fields) == 0 {
		return nil
	}
	tableName := extractFirstTableName(sel)

	for _, field := range sel.Fields.Fields {
		if field.Expr == nil {
			continue
		}
		col, ok := field.Expr.(*parser.ColumnNameExpr)
		if !ok {
			continue
		}
		if col.Name.Table.L == "" {
			return []*Issue{{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategoryJoin,
				Type:        IssueJoinFieldNoAlias,
				Severity:    analysis.SeverityNotice,
				Clause:      "SELECT_LIST",
				Table:       tableName,
				ExplainLine: -1,
				Message:     ctx.Localize(OptJoinFieldNoAliasMessage, nil),
				MessageRef:  NewMessageRef(OptJoinFieldNoAliasMessage, nil),
				Detail:      ctx.Localize(OptJoinFieldNoAliasDetail, nil),
				DetailRef:   NewMessageRef(OptJoinFieldNoAliasDetail, nil),
			}}
		}
	}
	return nil
}

// checkFieldWildcard 检查 JOIN SELECT 是否使用通配符
func (r *JoinStaticRule) checkFieldWildcard(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.Fields == nil || len(sel.Fields.Fields) == 0 {
		return nil
	}
	tableName := extractFirstTableName(sel)

	for _, field := range sel.Fields.Fields {
		if field.WildCard != nil {
			return []*Issue{{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategoryJoin,
				Type:        IssueJoinFieldWildcard,
				Severity:    analysis.SeverityNotice,
				Clause:      "SELECT_LIST",
				Table:       tableName,
				ExplainLine: -1,
				Message:     ctx.Localize(OptJoinFieldWildcardMessage, nil),
				MessageRef:  NewMessageRef(OptJoinFieldWildcardMessage, nil),
				Detail:      ctx.Localize(OptJoinFieldWildcardDetail, nil),
				DetailRef:   NewMessageRef(OptJoinFieldWildcardDetail, nil),
			}}
		}
	}
	return nil
}

// checkOnOpCol 检查 JOIN ON 条件列上是否有运算/函数
func (r *JoinStaticRule) checkOnOpCol(ctx *AnalyzeContext, sel *parser.SelectStmt) ([]*Issue, []joinOnFact) {
	if sel == nil || sel.From == nil || sel.From.TableRefs == nil {
		return nil, nil
	}
	builder := newJoinScopeBuilder(ctx)
	clauses := collectJoinCheckClauses(sel.From.TableRefs, builder)
	if len(clauses) == 0 && sel.From.TableRefs.On != nil {
		clauses = []*joinCheckClause{{join: sel.From.TableRefs}}
	}
	fallbackTable := extractFirstTableName(sel)
	var issues []*Issue
	var facts []joinOnFact
	seen := map[string]bool{}
	for _, clause := range clauses {
		if clause == nil || clause.join == nil || clause.join.On == nil {
			continue
		}
		visitor := &joinOnOpVisitor{}
		clause.join.On.Accept(visitor)
		for _, hit := range visitor.hits {
			if hit.col == nil {
				continue
			}
			issue, fact := r.newJoinOnOpIssue(ctx, builder, clause, hit, fallbackTable)
			key := fact.RelationKey.Encode() + "|" + strings.ToLower(fact.Column) + "|" + fact.Expression + "|" + strings.ToLower(issue.Table)
			if seen[key] {
				continue
			}
			seen[key] = true
			issues = append(issues, issue)
			facts = append(facts, fact)
		}
	}
	return issues, facts
}

type joinOnOpHit struct {
	col  *parser.ColumnName
	expr parser.ExprNode
}

type joinOnOpVisitor struct {
	hits []joinOnOpHit
}

func (v *joinOnOpVisitor) Enter(node parser.Node) (parser.Node, bool) {
	switch stmt := node.(type) {
	case *parser.FuncCallExpr:
		for _, arg := range stmt.Args {
			if col, ok := arg.(*parser.ColumnNameExpr); ok && col.Name != nil {
				v.hits = append(v.hits, joinOnOpHit{col: col.Name, expr: stmt})
			}
		}
	case *parser.BinaryOperationExpr:
		if isFuncOrOp(stmt) {
			if col, ok := stmt.L.(*parser.ColumnNameExpr); ok && col.Name != nil {
				v.hits = append(v.hits, joinOnOpHit{col: col.Name, expr: stmt})
			}
			if col, ok := stmt.R.(*parser.ColumnNameExpr); ok && col.Name != nil {
				v.hits = append(v.hits, joinOnOpHit{col: col.Name, expr: stmt})
			}
		}
	case *parser.UnaryOperationExpr:
		if col, ok := stmt.V.(*parser.ColumnNameExpr); ok && col.Name != nil {
			v.hits = append(v.hits, joinOnOpHit{col: col.Name, expr: stmt})
		}
	}
	return node, false
}

func (v *joinOnOpVisitor) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

func (r *JoinStaticRule) newJoinOnOpIssue(ctx *AnalyzeContext, builder *joinScopeBuilder, clause *joinCheckClause, hit joinOnOpHit, fallbackTable string) (*Issue, joinOnFact) {
	columnO := hit.col.GetColumnNameO()
	if columnO == "" {
		columnO = hit.col.GetColumnNameL()
	}
	tableName := fallbackTable
	alias := hit.col.Table.O
	if alias == "" {
		alias = hit.col.GetOriginalTableNameL()
	}
	schema := hit.col.GetSchemaNameL()
	if target := builder.resolveColumnForClause(clause, hit.col); target != nil {
		tableName = firstNonEmpty(target.tableNameO, tableName)
		schema = firstNonEmpty(target.schemaL, schema)
	} else if alias != "" {
		tableName = firstNonEmpty(tableName, alias)
	}
	expr := expressionText(hit.expr)
	issue := &Issue{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategoryJoin,
		Type:        IssueJoinOnOpCol,
		Severity:    analysis.SeverityWarning,
		Clause:      "JOIN_ON",
		Table:       tableName,
		TableAlias:  alias,
		Columns:     []string{columnO},
		ExprSQL:     expr,
		ExplainLine: -1,
		Message:     ctx.Localize(OptJoinOnOpColMessage, nil),
		MessageRef:  NewMessageRef(OptJoinOnOpColMessage, nil),
		Detail:      ctx.Localize(OptJoinOnOpColDetail, nil),
		DetailRef:   NewMessageRef(OptJoinOnOpColDetail, nil),
	}
	fact := joinOnFact{
		Issue:           issue,
		Kind:            joinOnFactKindFromExpr(hit.expr),
		Expression:      expr,
		InitialSeverity: issue.Severity,
	}
	bindJoinOnFact(ctx, &fact, schema, tableName, alias, columnO)
	if fact.Table != "" {
		issue.Table = fact.Table
	}
	if fact.Alias != "" {
		issue.TableAlias = fact.Alias
	}
	if fact.QueryBlockID > 0 {
		issue.QueryBlockID = fact.QueryBlockID
	}
	if !fact.RelationKey.Empty() {
		issue.relationKey = fact.RelationKey
	}
	return issue, fact
}

// ==================== DB 依赖检查 ====================

type joinOnChecks struct {
	checkIndex   bool
	checkType    bool
	checkCharset bool
}

func (o joinOnChecks) any() bool {
	return o.checkIndex || o.checkType || o.checkCharset
}

type joinCheckClause struct {
	join       *parser.Join
	leftScope  *joinScope
	rightScope *joinScope
}

// joinScope 表示某个 ResultSetNode 可见的“列来源集合”。
// 对 JOIN 来说，会分别构建 leftScope/rightScope 以避免跨侧误匹配。
type joinScope struct {
	sources []*joinScopeSource
}

type joinScopeSource struct {
	names         map[string]bool
	schemaL       string
	physical      *joinPhysicalSource
	mappedColumns map[string]*joinResolvedColumn // output col -> physical col
}

type joinPhysicalSource struct {
	tableInfo  *db.TableInfo
	schemaL    string
	tableNameL string
	tableNameO string
}

type joinResolvedColumn struct {
	schemaL          string
	tableNameL       string
	tableNameO       string
	columnNameL      string
	columnNameO      string
	dataType         string
	columnType       string
	characterSetName string
	hasIndex         bool
}

func (c *joinResolvedColumn) clone() *joinResolvedColumn {
	if c == nil {
		return nil
	}
	cc := *c
	return &cc
}

func (c *joinResolvedColumn) key() string {
	if c == nil {
		return ""
	}
	return strings.ToLower(c.schemaL) + "." + strings.ToLower(c.tableNameL) + "." + strings.ToLower(c.columnNameL)
}

type joinScopeBuilder struct {
	ctx            *AnalyzeContext
	tableInfoCache map[string]*db.TableInfo
	scopeCache     map[parser.ResultSetNode]*joinScope
}

func newJoinScopeBuilder(ctx *AnalyzeContext) *joinScopeBuilder {
	return &joinScopeBuilder{
		ctx:            ctx,
		tableInfoCache: make(map[string]*db.TableInfo),
		scopeCache:     make(map[parser.ResultSetNode]*joinScope),
	}
}

// checkJoinOnAndUsing 统一检查 JOIN ON/USING 的索引、类型、字符集问题
func (r *JoinStaticRule) checkJoinOnAndUsing(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if ctx == nil || sel == nil || sel.From == nil || sel.From.TableRefs == nil {
		return nil
	}

	opts := joinOnChecks{
		checkIndex:   ctx.IsEnabled("join_static.on_not_index"),
		checkType:    ctx.IsEnabled("join_static.on_col_type"),
		checkCharset: ctx.IsEnabled("join_static.on_col_charset"),
	}
	// 兼容既有行为：动态模式下由 explain 规则处理索引问题
	if opts.checkIndex && ctx.HasExplain() {
		opts.checkIndex = false
	}
	if !opts.any() {
		return nil
	}

	builder := newJoinScopeBuilder(ctx)
	clauses := collectJoinCheckClauses(sel.From.TableRefs, builder)
	if len(clauses) == 0 {
		return nil
	}
	tableName := extractFirstTableName(sel)
	var issues []*Issue

	for _, clause := range clauses {
		if clause == nil || clause.join == nil {
			continue
		}

		// 1) ON 列是否有索引
		if opts.checkIndex && clause.join.On != nil {
			visitor := &columnNameVisitor{}
			clause.join.On.Accept(visitor)
			for _, col := range visitor.columns {
				target := builder.resolveColumnForClause(clause, col)
				if target == nil || target.hasIndex {
					continue
				}
				columnO := col.GetColumnNameO()
				if columnO == "" {
					columnO = col.GetColumnNameL()
				}
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategoryJoin,
					Type:        IssueJoinOnNotIndexAST,
					Severity:    analysis.SeverityWarning,
					Clause:      "JOIN_ON",
					Table:       target.tableNameO,
					Columns:     []string{columnO},
					ExplainLine: -1,
					Message: ctx.Localize(OptJoinOnNotIndexASTMessage, map[string]any{
						"Table":  target.tableNameO,
						"Column": columnO,
					}),
					MessageRef: NewMessageRef(OptJoinOnNotIndexASTMessage, map[string]any{
						"Table":  target.tableNameO,
						"Column": columnO,
					}),
					Detail:    ctx.Localize(OptJoinOnNotIndexASTDetail, nil),
					DetailRef: NewMessageRef(OptJoinOnNotIndexASTDetail, nil),
				})
			}
		}

		// 2) USING 列是否有索引；USING 的类型/字符集是否一致
		for _, using := range clause.join.Using {
			if using == nil {
				continue
			}
			usingColL := strings.ToLower(strings.TrimSpace(using.GetColumnNameL()))
			if usingColL == "" {
				continue
			}
			usingColO := using.GetColumnNameO()
			if usingColO == "" {
				usingColO = using.GetColumnNameL()
			}

			leftCol := clause.leftScope.resolveByColumnName(usingColL)
			rightCol := clause.rightScope.resolveByColumnName(usingColL)

			if opts.checkIndex {
				for _, target := range []*joinResolvedColumn{leftCol, rightCol} {
					if target == nil || target.hasIndex {
						continue
					}
					issues = append(issues, &Issue{
						ID:          nextIssueID("AST"),
						Source:      SourceAST,
						Category:    IssueCategoryJoin,
						Type:        IssueJoinOnNotIndexAST,
						Severity:    analysis.SeverityWarning,
						Clause:      "JOIN_ON",
						Table:       target.tableNameO,
						Columns:     []string{usingColO},
						ExplainLine: -1,
						Message: ctx.Localize(OptJoinOnNotIndexASTMessage, map[string]any{
							"Table":  target.tableNameO,
							"Column": usingColO,
						}),
						MessageRef: NewMessageRef(OptJoinOnNotIndexASTMessage, map[string]any{
							"Table":  target.tableNameO,
							"Column": usingColO,
						}),
						Detail:    ctx.Localize(OptJoinOnNotIndexASTDetail, nil),
						DetailRef: NewMessageRef(OptJoinOnNotIndexASTDetail, nil),
					})
				}
			}

			if leftCol == nil || rightCol == nil {
				continue
			}
			columnsText := fmt.Sprintf("%s and %s", leftCol.columnNameO, rightCol.columnNameO)

			if opts.checkType && !strings.EqualFold(leftCol.columnType, rightCol.columnType) {
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategoryJoin,
					Type:        IssueJoinOnColTypeMismatch,
					Severity:    analysis.SeverityWarning,
					Clause:      "JOIN_ON",
					Table:       tableName,
					Columns:     []string{usingColO},
					ExplainLine: -1,
					Message: ctx.Localize(OptJoinOnColTypeMismatchMessage, map[string]any{
						"Columns":   columnsText,
						"LeftType":  leftCol.columnType,
						"RightType": rightCol.columnType,
					}),
					MessageRef: NewMessageRef(OptJoinOnColTypeMismatchMessage, map[string]any{
						"Columns":   columnsText,
						"LeftType":  leftCol.columnType,
						"RightType": rightCol.columnType,
					}),
					Detail:    ctx.Localize(OptJoinOnColTypeMismatchDetail, nil),
					DetailRef: NewMessageRef(OptJoinOnColTypeMismatchDetail, nil),
				})
			}

			if opts.checkCharset && !strings.EqualFold(leftCol.characterSetName, rightCol.characterSetName) {
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategoryJoin,
					Type:        IssueJoinOnColCharsetMismatch,
					Severity:    analysis.SeverityWarning,
					Clause:      "JOIN_ON",
					Table:       tableName,
					Columns:     []string{leftCol.columnNameO, rightCol.columnNameO},
					ExplainLine: -1,
					Message: ctx.Localize(OptJoinOnColCharsetMismatchMessage, map[string]any{
						"Columns":      columnsText,
						"LeftCharset":  leftCol.characterSetName,
						"RightCharset": rightCol.characterSetName,
					}),
					MessageRef: NewMessageRef(OptJoinOnColCharsetMismatchMessage, map[string]any{
						"Columns":      columnsText,
						"LeftCharset":  leftCol.characterSetName,
						"RightCharset": rightCol.characterSetName,
					}),
					Detail:    ctx.Localize(OptJoinOnColCharsetMismatchDetail, nil),
					DetailRef: NewMessageRef(OptJoinOnColCharsetMismatchDetail, nil),
				})
			}
		}

		// 3) ON 两侧列类型/字符集是否一致
		if clause.join.On != nil && (opts.checkType || opts.checkCharset) {
			checkBinaryOp := func(bop *parser.BinaryOperationExpr) {
				if bop == nil || bop.L == nil || bop.R == nil {
					return
				}
				leftExpr, ok := bop.L.(*parser.ColumnNameExpr)
				if !ok || leftExpr.Name == nil {
					return
				}
				rightExpr, ok := bop.R.(*parser.ColumnNameExpr)
				if !ok || rightExpr.Name == nil {
					return
				}

				leftCol := builder.resolveColumnForClause(clause, leftExpr.Name)
				rightCol := builder.resolveColumnForClause(clause, rightExpr.Name)
				if leftCol == nil || rightCol == nil {
					return
				}
				columnsText := fmt.Sprintf("%s and %s", leftExpr.Name.GetColumnNameL(), rightExpr.Name.GetColumnNameL())

				if opts.checkType && !strings.EqualFold(leftCol.dataType, rightCol.dataType) {
					issues = append(issues, &Issue{
						ID:          nextIssueID("AST"),
						Source:      SourceAST,
						Category:    IssueCategoryJoin,
						Type:        IssueJoinOnColTypeMismatch,
						Severity:    analysis.SeverityWarning,
						Clause:      "JOIN_ON",
						Table:       tableName,
						Columns:     []string{leftExpr.Name.GetColumnNameL(), rightExpr.Name.GetColumnNameL()},
						ExplainLine: -1,
						Message: ctx.Localize(OptJoinOnColTypeMismatchMessage, map[string]any{
							"Columns":   columnsText,
							"LeftType":  leftCol.dataType,
							"RightType": rightCol.dataType,
						}),
						MessageRef: NewMessageRef(OptJoinOnColTypeMismatchMessage, map[string]any{
							"Columns":   columnsText,
							"LeftType":  leftCol.dataType,
							"RightType": rightCol.dataType,
						}),
						Detail:    ctx.Localize(OptJoinOnColTypeMismatchDetail, nil),
						DetailRef: NewMessageRef(OptJoinOnColTypeMismatchDetail, nil),
					})
				}

				if opts.checkCharset && leftCol.characterSetName != "" && rightCol.characterSetName != "" && !strings.EqualFold(leftCol.characterSetName, rightCol.characterSetName) {
					issues = append(issues, &Issue{
						ID:          nextIssueID("AST"),
						Source:      SourceAST,
						Category:    IssueCategoryJoin,
						Type:        IssueJoinOnColCharsetMismatch,
						Severity:    analysis.SeverityWarning,
						Clause:      "JOIN_ON",
						Table:       tableName,
						Columns:     []string{leftExpr.Name.GetColumnNameL(), rightExpr.Name.GetColumnNameL()},
						ExplainLine: -1,
						Message: ctx.Localize(OptJoinOnColCharsetMismatchMessage, map[string]any{
							"Columns":      columnsText,
							"LeftCharset":  leftCol.characterSetName,
							"RightCharset": rightCol.characterSetName,
						}),
						MessageRef: NewMessageRef(OptJoinOnColCharsetMismatchMessage, map[string]any{
							"Columns":      columnsText,
							"LeftCharset":  leftCol.characterSetName,
							"RightCharset": rightCol.characterSetName,
						}),
						Detail:    ctx.Localize(OptJoinOnColCharsetMismatchDetail, nil),
						DetailRef: NewMessageRef(OptJoinOnColCharsetMismatchDetail, nil),
					})
				}
			}

			exprVisitor := &exprNodeVisitor{
				checkFunc: func(node parser.ExprNode) bool {
					if bop, ok := node.(*parser.BinaryOperationExpr); ok {
						checkBinaryOp(bop)
					}
					return false
				},
			}
			clause.join.On.Accept(exprVisitor)
		}
	}

	return issues
}

func collectJoinCheckClauses(root parser.ResultSetNode, builder *joinScopeBuilder) []*joinCheckClause {
	if root == nil || builder == nil {
		return nil
	}
	var clauses []*joinCheckClause
	var walk func(node parser.ResultSetNode)
	walk = func(node parser.ResultSetNode) {
		switch n := node.(type) {
		case *parser.Join:
			// 每个 JOIN 子句独立检查：ON/USING 只在该子句的左右两侧解析。
			if n.Right != nil {
				clauses = append(clauses, &joinCheckClause{
					join:       n,
					leftScope:  builder.buildScope(n.Left),
					rightScope: builder.buildScope(n.Right),
				})
			}
			walk(n.Left)
			walk(n.Right)
		case *parser.TableSource:
			if nested, ok := n.Source.(*parser.Join); ok {
				walk(nested)
			}
		}
	}
	walk(root)
	return clauses
}

func (b *joinScopeBuilder) buildScope(node parser.ResultSetNode) *joinScope {
	if node == nil {
		return &joinScope{}
	}
	if cached, ok := b.scopeCache[node]; ok {
		return cached
	}

	scope := &joinScope{}
	switch n := node.(type) {
	case *parser.Join:
		// JOIN 的作用域是左右子树作用域的并集。
		scope = mergeJoinScopes(b.buildScope(n.Left), b.buildScope(n.Right))
	case *parser.TableSource:
		scope = b.buildScopeFromTableSource(n)
	case *parser.TableName:
		ts := &parser.TableSource{
			Source:          n,
			ActualTableName: n.Name,
			DBName:          n.Schema,
		}
		scope = b.buildScopeFromTableSource(ts)
	}

	b.scopeCache[node] = scope
	return scope
}

func mergeJoinScopes(left, right *joinScope) *joinScope {
	scope := &joinScope{}
	if left != nil {
		scope.sources = append(scope.sources, left.sources...)
	}
	if right != nil {
		scope.sources = append(scope.sources, right.sources...)
	}
	return scope
}

func (b *joinScopeBuilder) buildScopeFromTableSource(ts *parser.TableSource) *joinScope {
	if ts == nil || ts.Source == nil {
		return &joinScope{}
	}
	switch src := ts.Source.(type) {
	case *parser.TableName:
		tableNameL := firstNonEmptyLower(ts.ActualTableName.L, src.Name.L)
		if cteSource := b.buildCTESource(ts, tableNameL); cteSource != nil {
			return &joinScope{sources: []*joinScopeSource{cteSource}}
		}
		return &joinScope{sources: []*joinScopeSource{b.buildPhysicalSource(ts, src)}}
	case *parser.SelectStmt, *parser.SetOprStmt:
		// Derived table 仅在“输出列可映射到单一物理列”时参与检查；
		// 复杂表达式列不强行推断，避免误报。
		return &joinScope{sources: []*joinScopeSource{{
			names:         collectTableSourceNames(ts, ""),
			mappedColumns: b.buildDerivedMappedColumns(ts.FieldTranslation),
		}}}
	case *parser.Join:
		return b.buildScope(src)
	default:
		return &joinScope{}
	}
}

func collectTableSourceNames(ts *parser.TableSource, baseNameL string) map[string]bool {
	names := make(map[string]bool)
	addName := func(name string) {
		name = strings.ToLower(strings.TrimSpace(name))
		if name != "" {
			names[name] = true
		}
	}
	addName(baseNameL)
	if ts == nil {
		return names
	}
	addName(ts.AsName.L)
	addName(ts.ActualTableName.L)
	if tn, ok := ts.Source.(*parser.TableName); ok {
		addName(tn.Name.L)
	}
	return names
}

func (b *joinScopeBuilder) buildCTESource(ts *parser.TableSource, cteNameL string) *joinScopeSource {
	if b == nil || b.ctx == nil || b.ctx.CTE == nil || cteNameL == "" {
		return nil
	}
	entry := b.ctx.CTE.findByName(cteNameL)
	if entry == nil {
		return nil
	}

	mapped := make(map[string]*joinResolvedColumn)
	for outColL := range entry.OutputBind {
		// 仅使用已构建的精确绑定，映射不到物理列时直接跳过。
		ti, resolvedColL := b.ctx.ResolveCTEColumnToPhysical(cteNameL, outColL)
		if ti == nil || resolvedColL == "" {
			continue
		}
		col := resolvedColumnFromTableInfo(ti, resolvedColL, outColL)
		if col != nil {
			mapped[outColL] = col
		}
	}
	return &joinScopeSource{
		names:         collectTableSourceNames(ts, cteNameL),
		mappedColumns: mapped,
	}
}

func (b *joinScopeBuilder) buildPhysicalSource(ts *parser.TableSource, tn *parser.TableName) *joinScopeSource {
	if tn == nil {
		return &joinScopeSource{names: collectTableSourceNames(ts, "")}
	}
	schemaL := firstNonEmptyLower(ts.DBName.L, tn.Schema.L, b.ctx.Schema)
	tableNameL := firstNonEmptyLower(ts.ActualTableName.L, tn.Name.L)
	tableNameO := firstNonEmptyString(ts.ActualTableName.O, tn.Name.O)

	source := &joinScopeSource{
		names:   collectTableSourceNames(ts, tableNameL),
		schemaL: schemaL,
	}
	ti := b.getTableInfo(schemaL, tableNameL, tableNameO)
	if ti == nil {
		source.physical = &joinPhysicalSource{
			schemaL:    schemaL,
			tableNameL: tableNameL,
			tableNameO: firstNonEmptyString(tableNameO, tableNameL),
		}
		return source
	}

	metaTableO := firstNonEmptyString(tableNameO, tableNameL)
	metaSchemaL := ti.GetSchemaNameL()
	metaTableL := firstNonEmpty(ti.GetTableNameL(), tableNameL)
	metaTableO = firstNonEmptyString(ti.GetTableName(), metaTableO)
	source.schemaL = firstNonEmpty(source.schemaL, metaSchemaL)
	source.physical = &joinPhysicalSource{
		tableInfo:  ti,
		schemaL:    source.schemaL,
		tableNameL: metaTableL,
		tableNameO: metaTableO,
	}
	source.names[metaTableL] = true
	return source
}

func (b *joinScopeBuilder) buildDerivedMappedColumns(fieldTranslations []*parser.FieldTranslator) map[string]*joinResolvedColumn {
	mapped := make(map[string]*joinResolvedColumn)
	for _, ft := range fieldTranslations {
		if ft == nil || ft.Item == nil {
			continue
		}
		outColL := strings.ToLower(strings.TrimSpace(ft.Name.L))
		if outColL == "" {
			continue
		}
		col := b.resolveExprToColumn(ft.Item)
		if col != nil {
			mapped[outColL] = col
		}
	}
	return mapped
}

// resolveExprToColumn 将派生表输出表达式解析为“可检查的物理列”。
// 仅支持单列引用表达式，复杂表达式返回 nil（避免误判）。
func (b *joinScopeBuilder) resolveExprToColumn(expr parser.ExprNode) *joinResolvedColumn {
	colExpr, ok := expr.(*parser.ColumnNameExpr)
	if !ok || colExpr.Name == nil {
		return nil
	}
	return b.resolveColumnDirect(colExpr.Name)
}

// resolveColumnForClause 在“当前 JOIN 子句”的左右作用域内解析列。
// 顺序：先按 clause 作用域精确匹配，再降级到直接物理解析。
func (b *joinScopeBuilder) resolveColumnForClause(clause *joinCheckClause, col *parser.ColumnName) *joinResolvedColumn {
	if clause == nil || col == nil {
		return nil
	}
	if target := resolveColumnBetweenScopes(clause.leftScope, clause.rightScope, col); target != nil {
		return target
	}
	if real := col.RealItem(); real != nil && real != col {
		if target := resolveColumnBetweenScopes(clause.leftScope, clause.rightScope, real); target != nil {
			return target
		}
	}
	if target := b.resolveColumnDirect(col); target != nil {
		return target
	}
	if real := col.RealItem(); real != nil && real != col {
		return b.resolveColumnDirect(real)
	}
	return nil
}

// resolveColumnBetweenScopes 尝试在 JOIN 左右两侧解析列。
// 若两侧都命中但指向不同物理列，则判定为歧义并返回 nil。
func resolveColumnBetweenScopes(left, right *joinScope, col *parser.ColumnName) *joinResolvedColumn {
	leftCol := left.resolveColumn(col)
	rightCol := right.resolveColumn(col)
	switch {
	case leftCol != nil && rightCol == nil:
		return leftCol
	case rightCol != nil && leftCol == nil:
		return rightCol
	case leftCol != nil && rightCol != nil:
		// 两侧都能命中时，只接受同一个物理列；否则视为歧义并返回 nil。
		if leftCol.key() == rightCol.key() {
			return leftCol
		}
	}
	return nil
}

// resolveByColumnName 解析 USING 的无表前缀列名。
// 只在当前作用域内唯一命中时返回结果。
func (s *joinScope) resolveByColumnName(colNameL string) *joinResolvedColumn {
	if colNameL == "" {
		return nil
	}
	return s.resolveUnqualified("", colNameL)
}

// resolveColumn 解析 ON/USING 中的列引用。
// 有表限定时按表名匹配；无表限定时仅接受唯一候选。
func (s *joinScope) resolveColumn(col *parser.ColumnName) *joinResolvedColumn {
	if s == nil || col == nil {
		return nil
	}
	colNameL := col.GetColumnNameL()
	if colNameL == "" {
		return nil
	}
	schemaL := col.GetSchemaNameL()
	tableCandidates := uniqueStrings(
		col.GetOriginalTableNameL(),
		col.GetResolvedPhysicalTableNameL(),
	)
	if len(tableCandidates) == 0 {
		// 无表限定：仅当当前作用域内唯一命中时才返回。
		return s.resolveUnqualified(schemaL, colNameL)
	}

	var candidates []*joinResolvedColumn
	for _, tableL := range tableCandidates {
		if target := s.resolveQualified(schemaL, tableL, colNameL); target != nil {
			candidates = append(candidates, target)
		}
	}
	return pickUniqueResolvedColumn(candidates)
}

// resolveQualified 在作用域中按 schema/table/column 解析列。
// 多命中时返回 nil，避免跨表误报。
func (s *joinScope) resolveQualified(schemaL, tableL, colNameL string) *joinResolvedColumn {
	if s == nil || tableL == "" || colNameL == "" {
		return nil
	}
	var candidates []*joinResolvedColumn
	for _, src := range s.sources {
		if src == nil || !src.matchesTable(schemaL, tableL) {
			continue
		}
		if target := src.resolveColumn(colNameL); target != nil {
			candidates = append(candidates, target)
		}
	}
	return pickUniqueResolvedColumn(candidates)
}

// resolveUnqualified 在作用域中按“无表前缀”解析列。
// 仅当候选唯一时返回。
func (s *joinScope) resolveUnqualified(schemaL, colNameL string) *joinResolvedColumn {
	if s == nil || colNameL == "" {
		return nil
	}
	var candidates []*joinResolvedColumn
	for _, src := range s.sources {
		if src == nil || !src.matchesSchema(schemaL) {
			continue
		}
		if target := src.resolveColumn(colNameL); target != nil {
			candidates = append(candidates, target)
		}
	}
	return pickUniqueResolvedColumn(candidates)
}

func (s *joinScopeSource) matchesSchema(schemaL string) bool {
	if schemaL == "" {
		return true
	}
	if s == nil || s.schemaL == "" {
		return false
	}
	return strings.EqualFold(schemaL, s.schemaL)
}

func (s *joinScopeSource) matchesTable(schemaL, tableL string) bool {
	if s == nil {
		return false
	}
	if tableL == "" || !s.names[tableL] {
		return false
	}
	if schemaL == "" || s.schemaL == "" {
		return true
	}
	return strings.EqualFold(schemaL, s.schemaL)
}

// resolveColumn 在单个来源节点中解析列：
// 物理表走 physical 解析，派生/CTE 走 mappedColumns 解析。
func (s *joinScopeSource) resolveColumn(colNameL string) *joinResolvedColumn {
	if s == nil {
		return nil
	}
	if colNameL == "" {
		return nil
	}
	if s.physical != nil {
		return s.physical.resolveColumn(colNameL)
	}
	if s.mappedColumns == nil {
		return nil
	}
	if col := s.mappedColumns[colNameL]; col != nil {
		return col.clone()
	}
	return nil
}

// resolveColumn 在物理表来源中解析列，并补齐来源侧已知的 schema/table 信息。
func (s *joinPhysicalSource) resolveColumn(colNameL string) *joinResolvedColumn {
	if s == nil || s.tableInfo == nil {
		return nil
	}
	col := resolvedColumnFromTableInfo(s.tableInfo, colNameL, "")
	if col == nil {
		return nil
	}
	col.schemaL = firstNonEmptyLower(col.schemaL, s.schemaL)
	col.tableNameL = firstNonEmptyLower(col.tableNameL, s.tableNameL)
	col.tableNameO = firstNonEmptyString(col.tableNameO, s.tableNameO)
	return col
}

func pickUniqueResolvedColumn(candidates []*joinResolvedColumn) *joinResolvedColumn {
	if len(candidates) == 0 {
		return nil
	}
	uniq := make(map[string]*joinResolvedColumn)
	for _, c := range candidates {
		if c == nil {
			continue
		}
		key := c.key()
		if key == "" {
			continue
		}
		uniq[key] = c
	}
	if len(uniq) != 1 {
		// 多个不同物理列命中时按歧义处理，宁可不报也不误报。
		return nil
	}
	for _, c := range uniq {
		return c
	}
	return nil
}

// resolveColumnDirect 直接把列引用解析到底层物理列。
// 会优先尝试 RealItem 链，处理多层派生表/别名场景。
func (b *joinScopeBuilder) resolveColumnDirect(col *parser.ColumnName) *joinResolvedColumn {
	if col == nil {
		return nil
	}
	if real := col.RealItem(); real != nil && real != col {
		if target := b.resolveColumnDirectNoReal(real); target != nil {
			return target
		}
	}
	return b.resolveColumnDirectNoReal(col)
}

// resolveColumnDirectNoReal 不追踪 RealItem，按列上 table 信息直接解析。
// 主要用于作为 clause 作用域解析失败后的兜底路径。
func (b *joinScopeBuilder) resolveColumnDirectNoReal(col *parser.ColumnName) *joinResolvedColumn {
	if b == nil || b.ctx == nil || col == nil {
		return nil
	}
	colNameL := strings.TrimSpace(col.GetColumnNameL())
	if colNameL == "" {
		return nil
	}
	tableCandidates := uniqueStrings(
		col.GetResolvedPhysicalTableNameL(),
		col.GetOriginalTableNameL(),
	)
	for _, tableL := range tableCandidates {
		if ti, resolvedColL := b.ctx.ResolveTableColumnToPhysical(tableL, colNameL); ti != nil && resolvedColL != "" {
			if target := resolvedColumnFromTableInfo(ti, resolvedColL, col.GetColumnNameO()); target != nil {
				return target
			}
		}
		if key, ok := b.ctx.relationKeyForName(col.GetSchemaNameL(), tableL); ok {
			if ti := b.ctx.TableInfo(key); ti != nil {
				if target := resolvedColumnFromTableInfo(ti, colNameL, col.GetColumnNameO()); target != nil {
					return target
				}
			}
		}
	}

	tableL := strings.TrimSpace(col.GetTableNameL())
	if tableL == "" {
		return nil
	}
	schemaL := strings.TrimSpace(col.GetSchemaNameL())
	ti := b.getTableInfo(schemaL, tableL, col.Table.O)
	return resolvedColumnFromTableInfo(ti, colNameL, col.GetColumnNameO())
}

func (b *joinScopeBuilder) getTableInfo(schemaL, tableNameL, tableNameO string) *db.TableInfo {
	if b == nil || b.ctx == nil {
		return nil
	}
	if tableNameL == "" {
		tableNameL = strings.ToLower(tableNameO)
	}
	if tableNameL == "" {
		return nil
	}

	key, ok := b.ctx.relationKeyForName(schemaL, tableNameL)
	if !ok && tableNameO != "" {
		key, ok = b.ctx.relationKeyForName(schemaL, tableNameO)
	}
	if !ok {
		return nil
	}
	cacheKey := key.Encode()
	if tableInfo, cached := b.tableInfoCache[cacheKey]; cached {
		return tableInfo
	}
	tableInfo := b.ctx.TableInfo(key)
	b.tableInfoCache[cacheKey] = tableInfo
	return tableInfo
}

// resolvedColumnFromTableInfo 从 TableInfo 中提取列检查所需元信息。
// 返回值包含类型、字符集、索引可用性等字段，供统一检查逻辑复用。
func resolvedColumnFromTableInfo(ti *db.TableInfo, colNameL, colNameO string) *joinResolvedColumn {
	if ti == nil {
		return nil
	}
	if colNameL == "" {
		return nil
	}
	colMeta := ti.GetColumn(colNameL)
	if colMeta == nil {
		return nil
	}
	resolvedColL := firstNonEmptyLower(colMeta.NameL, colNameL)
	resolvedColO := firstNonEmptyString(colNameO, colMeta.Name, resolvedColL)
	tableNameO := firstNonEmptyString(ti.GetTableName(), "")
	tableNameL := strings.ToLower(strings.TrimSpace(tableNameO))
	return &joinResolvedColumn{
		schemaL:          strings.ToLower((ti.GetSchemaName())),
		tableNameL:       tableNameL,
		tableNameO:       firstNonEmptyString(tableNameO, tableNameL),
		columnNameL:      resolvedColL,
		columnNameO:      resolvedColO,
		dataType:         colMeta.GetDataType(),
		columnType:       colMeta.ColumnType,
		characterSetName: colMeta.GetCharset(),
		hasIndex:         ti.HasIndexOnColumn(resolvedColL),
	}
}

func uniqueStrings(names ...string) []string {
	uniq := make(map[string]bool, len(names))
	var result []string
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || uniq[name] {
			continue
		}
		uniq[name] = true
		result = append(result, name)
	}
	return result
}

func firstNonEmptyString(items ...string) string {
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item != "" {
			return item
		}
	}
	return ""
}

// columnNameVisitor 收集所有 ColumnName
type columnNameVisitor struct {
	columns []*parser.ColumnName
}

func (v *columnNameVisitor) Enter(node parser.Node) (parser.Node, bool) {
	if col, ok := node.(*parser.ColumnNameExpr); ok {
		v.columns = append(v.columns, col.Name)
	}
	return node, false
}

func (v *columnNameVisitor) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// exprNodeVisitor 遍历表达式节点
type exprNodeVisitor struct {
	checkFunc func(node parser.ExprNode) bool
}

func (v *exprNodeVisitor) Enter(node parser.Node) (parser.Node, bool) {
	if expr, ok := node.(parser.ExprNode); ok {
		if v.checkFunc != nil {
			return node, v.checkFunc(expr)
		}
	}
	return node, false
}

func (v *exprNodeVisitor) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}
