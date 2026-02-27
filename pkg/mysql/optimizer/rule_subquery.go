package optimizer

import (
	"fmt"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// SubqueryRule 子查询规则
type SubqueryRule struct{ BaseRule }

func (r *SubqueryRule) Name() string { return "subquery" }

func (r *SubqueryRule) SubRules() []string {
	return []string{
		"dependent", "materialize", "to_join",
		"no_scalar_subquery",
		"max_nested",
		"max_count",
		"not_in_null"}
}

func (r *SubqueryRule) Requires() AnalyzerRequires { return RequiresExplain }

func (r *SubqueryRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}

	if ctx.IsEnabled("subquery.no_scalar_subquery") {
		result.Issues = append(result.Issues, r.checkNoScalarSubquery(ctx)...)
	}
	if ctx.IsEnabled("subquery.max_nested") {
		result.Issues = append(result.Issues, r.checkMaxNestedSubquery(ctx)...)
	}
	if ctx.IsEnabled("subquery.max_count") {
		result.Issues = append(result.Issues, r.checkMaxSubqueryCount(ctx)...)
	}
	if ctx.IsEnabled("subquery.not_in_null") {
		result.Issues = append(result.Issues, r.checkNotInNull(ctx)...)
	}

	if ctx.VTable == nil || ctx.ExplainJSON == nil {
		return result
	}

	// 检查 EXPLAIN 结果中的子查询（dependent + materialize）
	if ctx.ExplainJSON.QueryBlock != nil {
		if ctx.IsEnabled("subquery.dependent") || ctx.IsEnabled("subquery.materialize") {
			result.Issues = append(result.Issues, r.checkAttachedSubqueries(ctx, ctx.ExplainJSON.QueryBlock)...)
		}
	}

	// 检查 AST 中可转为 JOIN 的子查询
	if ctx.IsEnabled("subquery.to_join") {
		// MySQL 8.0+ 的 semi-join 优化：对于非关联 IN 子查询，MySQL 优化器已经能自动处理
		if ctx.DBCtx.Version.Major >= 8 {
			return result
		}
		subToJoinIssues := r.checkSubqueryToJoin(ctx)
		result.Issues = append(result.Issues, subToJoinIssues...)

		// 内联改写建议
		for _, issue := range subToJoinIssues {
			if issue.Type == IssueSubqueryToJoin {
				sugs := suggestSubqueryToJoin(ctx, issue)
				for _, sug := range sugs {
					sug.Priority = r.GetPriority(issue.Type, sug.Priority)
				}
				issue.Suggestions = append(issue.Suggestions, sugs...)
			}
		}
	}

	return result
}

// checkAttachedSubqueries 检查附属子查询（依赖子查询、物化子查询）
func (r *SubqueryRule) checkAttachedSubqueries(ctx *AnalyzeContext, qb *explain.ExplainQueryBlock) []*Issue {
	var issues []*Issue
	lang := ctx.Language

	// 检查 attached_subqueries（相关子查询等）
	for _, sub := range qb.AttachedSubqueries {
		if sub == nil || sub.Explain == nil {
			continue
		}

		// 依赖子查询检测
		if ctx.IsEnabled("subquery.dependent") && isDependentSubquery(sub) {
			issues = append(issues, &Issue{
				ID:       nextIssueID("EXP"),
				Source:   SourceExplain,
				Category: IssueCategorySubquery,
				Type:     IssueDependentSubquery,
				Severity: r.GetSeverity(IssueDependentSubquery, SeverityWarning),
				Message:  locale.Localize(lang, OptDependentSubqueryMessage, nil),
				Detail:   locale.Localize(lang, OptDependentSubqueryDetail, nil),
			})
		}

		// 物化子查询代价检测
		if ctx.IsEnabled("subquery.materialize") && isMaterializedSubquery(sub) {
			if sub.Explain.CostInfo != nil && sub.Explain.CostInfo.QueryCost > 1000 {
				issues = append(issues, &Issue{
					ID:       nextIssueID("EXP"),
					Source:   SourceExplain,
					Category: IssueCategorySubquery,
					Type:     IssueExpensiveMaterialize,
					Severity: r.GetSeverity(IssueExpensiveMaterialize, SeverityWarning),
					Message: locale.Localize(lang, OptExpensiveMaterializeMessage, map[string]any{
						"Cost": fmt.Sprintf("%.2f", sub.Explain.CostInfo.QueryCost),
					}),
					Detail: locale.Localize(lang, OptExpensiveMaterializeDetail, nil),
				})
			}
		}
	}

	// 递归检查 select_list_subqueries
	for _, sub := range qb.SelectListSubqueries {
		if sub == nil || sub.Explain == nil {
			continue
		}
		if ctx.IsEnabled("subquery.dependent") && isDependentSubquery(sub) {
			issues = append(issues, &Issue{
				ID:       nextIssueID("EXP"),
				Source:   SourceExplain,
				Category: IssueCategorySubquery,
				Type:     IssueDependentSubquery,
				Severity: r.GetSeverity(IssueDependentSubquery, SeverityWarning),
				Message:  locale.Localize(lang, OptSelectListDependentSubqueryMessage, nil),
				Detail:   locale.Localize(lang, OptSelectListDependentSubqueryDetail, nil),
			})
		}
	}

	return issues
}

// checkSubqueryToJoin 检查可转为 JOIN 的 IN 子查询
func (r *SubqueryRule) checkSubqueryToJoin(ctx *AnalyzeContext) []*Issue {
	sel := getSelectStmt(ctx)
	if sel == nil || sel.Where == nil {
		return nil
	}

	lang := ctx.Language
	var issues []*Issue
	walkWhereExpr(sel.Where, func(expr parser.ExprNode) {
		inExpr, ok := expr.(*parser.PatternInExpr)
		if !ok || inExpr.Not {
			return
		}

		// 检查 IN (SELECT ...) 形式
		if inExpr.Sel == nil {
			return
		}

		// 获取左侧列
		col := exprToColumn(inExpr.Expr)
		if col == nil {
			return
		}

		tableName := col.Table.O
		if tableName == "" {
			tableName = col.ActualTable().O
		}

		issues = append(issues, &Issue{
			ID:       nextIssueID("EXP"),
			Source:   SourceExplain,
			Category: IssueCategorySubquery,
			Type:     IssueSubqueryToJoin,
			Severity: r.GetSeverity(IssueSubqueryToJoin, SeverityNotice),
			Table:    tableName,
			Columns:  []string{col.Name.O},
			Message: locale.Localize(lang, OptSubqueryToJoinMessage, map[string]any{
				"Table": tableName, "Column": col.Name.O,
			}),
			Detail: locale.Localize(lang, OptSubqueryToJoinDetail, nil),
		})
	})

	return issues
}

// checkNoScalarSubquery 禁止标量子查询
func (r *SubqueryRule) checkNoScalarSubquery(ctx *AnalyzeContext) []*Issue {
	if ctx.Stmt == nil {
		return nil
	}

	lang := ctx.Language
	var issues []*Issue

	for _, where := range collectWhereExprs(ctx.Stmt) {
		collector := &scalarSubqueryCollector{}
		where.Accept(collector)
		for _, item := range collector.items {
			args := map[string]any{
				"Op":       item.op,
				"Subquery": item.subqueryText,
			}
			issue := &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategorySubquery,
				Type:        IssueWhereScalarSubquery,
				Severity:    r.GetSeverity(IssueWhereScalarSubquery, SeverityWarning),
				ExplainLine: -1,
				Message:     locale.Localize(lang, OptWhereScalarSubqueryMessage, args),
				Detail:      locale.Localize(lang, OptWhereScalarSubqueryDetail, args),
			}
			issues = append(issues, issue)

			actionSQL := locale.Localize(lang, OptSugWhereScalarSubqueryActionSQL, map[string]any{
				"Op":       item.op,
				"Subquery": item.subqueryText,
			})
			issue.Suggestions = append(issue.Suggestions, &Suggestion{
				ID:      nextSuggestionID(),
				IssueID: issue.ID,
				Message: locale.Localize(lang, OptSugWhereScalarSubqueryMessage, nil),
				Actions: []*SugAction{{
					Type:    SugRewriteSQL,
					SQL:     actionSQL,
					Message: locale.Localize(lang, OptSugWhereScalarSubqueryActionMessage, nil),
				}},
				Reason:   locale.Localize(lang, OptSugWhereScalarSubqueryReason, map[string]any{"Op": item.op}),
				Priority: r.GetPriority(IssueWhereScalarSubquery, 5),
			})
		}
	}

	// SELECT 列表中的标量子查询
	visitor := &selectStmtCollector{}
	ctx.Stmt.Accept(visitor)
	for _, sel := range visitor.selects {
		if sel.Fields == nil {
			continue
		}
		for _, field := range sel.Fields.Fields {
			if field.Expr == nil {
				continue
			}
			subs := collectSubqueries(field.Expr)
			for _, sub := range subs {
				subText := truncateText(sub.OriginalText(), 80)
				args := map[string]any{
					"Subquery": subText,
				}
				issue := &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySubquery,
					Type:        IssueSelectScalarSubquery,
					Severity:    r.GetSeverity(IssueSelectScalarSubquery, SeverityWarning),
					ExplainLine: -1,
					Message:     locale.Localize(lang, OptSelectScalarSubqueryMessage, args),
					Detail:      locale.Localize(lang, OptSelectScalarSubqueryDetail, args),
				}
				issues = append(issues, issue)

				actionSQL := locale.Localize(lang, OptSugSelectScalarSubqueryActionSQL, map[string]any{
					"Subquery": subText,
				})
				issue.Suggestions = append(issue.Suggestions, &Suggestion{
					ID:      nextSuggestionID(),
					IssueID: issue.ID,
					Message: locale.Localize(lang, OptSugSelectScalarSubqueryMessage, nil),
					Actions: []*SugAction{{
						Type:    SugRewriteSQL,
						SQL:     actionSQL,
						Message: locale.Localize(lang, OptSugSelectScalarSubqueryActionMessage, nil),
					}},
					Reason:   locale.Localize(lang, OptSugSelectScalarSubqueryReason, nil),
					Priority: r.GetPriority(IssueSelectScalarSubquery, 5),
				})
			}
		}
	}

	return issues
}

// checkMaxNestedSubquery 子查询嵌套层数超限
func (r *SubqueryRule) checkMaxNestedSubquery(ctx *AnalyzeContext) []*Issue {
	if ctx.Stmt == nil {
		return nil
	}

	maxDepth := ctx.Config.MaxNestedSubqueryDepth
	if maxDepth <= 0 {
		return nil
	}

	depth := calcNestedSubqueryDepth(ctx.Stmt)
	if depth <= maxDepth {
		return nil
	}

	lang := ctx.Language
	args := map[string]any{
		"Layer":    depth,
		"MaxLayer": maxDepth,
	}
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategorySubquery,
		Type:        IssueMaxNestedSubquery,
		Severity:    r.GetSeverity(IssueMaxNestedSubquery, SeverityWarning),
		ExplainLine: -1,
		Message:     locale.Localize(lang, OptMaxNestedSubqueryMessage, args),
		Detail:      locale.Localize(lang, OptMaxNestedSubqueryDetail, nil),
	}}
}

// checkMaxSubqueryCount 子查询数量超限
func (r *SubqueryRule) checkMaxSubqueryCount(ctx *AnalyzeContext) []*Issue {
	if ctx.Stmt == nil {
		return nil
	}

	maxCount := ctx.Config.MaxSubqueryCount
	if maxCount <= 0 {
		return nil
	}

	collector := &subqueryCollector{}
	ctx.Stmt.Accept(collector)

	count := len(collector.subqueries)
	if count <= maxCount {
		return nil
	}

	lang := ctx.Language
	args := map[string]any{
		"Count":    count,
		"MaxCount": maxCount,
	}
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategorySubquery,
		Type:        IssueMaxSubqueryCount,
		Severity:    r.GetSeverity(IssueMaxSubqueryCount, SeverityWarning),
		ExplainLine: -1,
		Message:     locale.Localize(lang, OptMaxSubqueryCountMessage, args),
		Detail:      locale.Localize(lang, OptMaxSubqueryCountDetail, nil),
	}}
}

// checkNotInNull NOT IN 子查询列可能为 NULL
func (r *SubqueryRule) checkNotInNull(ctx *AnalyzeContext) []*Issue {
	if ctx.Stmt == nil || ctx.TableInfos == nil {
		return nil
	}

	lang := ctx.Language
	var issues []*Issue

	for _, where := range collectWhereExprs(ctx.Stmt) {
		walkWhereExpr(where, func(expr parser.ExprNode) {
			inExpr, ok := expr.(*parser.PatternInExpr)
			if !ok || !inExpr.Not || inExpr.Sel == nil {
				return
			}

			selectStmt, ok := inExpr.Sel.Query.(*parser.SelectStmt)
			if !ok || selectStmt == nil {
				return
			}

			// 仅处理单表单列的简单子查询
			if selectStmt.Fields == nil || len(selectStmt.Fields.Fields) != 1 {
				return
			}
			if selectStmt.From == nil || selectStmt.From.TableRefs == nil ||
				selectStmt.From.TableRefs.Left == nil || selectStmt.From.TableRefs.Right != nil {
				return
			}

			// 提取子查询中的表名
			fromTableName := extractTableNameFromNode(selectStmt.From.TableRefs.Left)
			if fromTableName == "" {
				return
			}

			// 获取表元信息
			tableInfo := ctx.GetTableInfo(strings.ToLower(fromTableName))
			if tableInfo == nil || tableInfo.Meta == nil {
				return
			}

			// 提取子查询 SELECT 的列名
			colExpr, ok := selectStmt.Fields.Fields[0].Expr.(*parser.ColumnNameExpr)
			if !ok {
				return
			}
			colName := colExpr.Name.Name.O
			if colName == "" {
				return
			}

			isNullableCol := ""

			// 检查列是否可为 NULL
			for _, col := range tableInfo.Meta.Columns {
				if colName == "*" || strings.EqualFold(col.Name, colName) {
					if col.IsNullable {
						isNullableCol = col.Name
					}
				}
			}
			if isNullableCol != "" {
				args := map[string]any{"Column": isNullableCol}
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySubquery,
					Type:        IssueNotInNullableColumn,
					Severity:    r.GetSeverity(IssueNotInNullableColumn, SeverityWarning),
					Table:       fromTableName,
					Columns:     []string{isNullableCol},
					ExplainLine: -1,
					Message:     locale.Localize(lang, OptNotInNullableColumnMessage, args),
					Detail:      locale.Localize(lang, OptNotInNullableColumnDetail, nil),
				})
			}
		})
	}
	return issues
}

// collectWhereExprs 从 DML 语句中收集所有 WHERE 表达式
func collectWhereExprs(stmt parser.StmtNode) []parser.ExprNode {
	collector := &whereExprCollector{}
	stmt.Accept(collector)
	return collector.wheres
}

// whereExprCollector 收集 DML 语句中的 WHERE 表达式
type whereExprCollector struct {
	wheres []parser.ExprNode
}

func (v *whereExprCollector) Enter(node parser.Node) (parser.Node, bool) {
	switch stmt := node.(type) {
	case *parser.SelectStmt:
		if stmt.From != nil && stmt.Where != nil {
			v.wheres = append(v.wheres, stmt.Where)
		}
	case *parser.UpdateStmt:
		if stmt.Where != nil {
			v.wheres = append(v.wheres, stmt.Where)
		}
	case *parser.DeleteStmt:
		if stmt.Where != nil {
			v.wheres = append(v.wheres, stmt.Where)
		}
	}
	return node, false
}

func (v *whereExprCollector) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// collectSubqueries 从表达式中收集所有子查询
func collectSubqueries(expr parser.ExprNode) []*parser.SubqueryExpr {
	collector := &subqueryCollector{}
	expr.Accept(collector)
	return collector.subqueries
}

// subqueryCollector 收集 AST 中所有 SubqueryExpr
type subqueryCollector struct {
	subqueries []*parser.SubqueryExpr
}

func (v *subqueryCollector) Enter(node parser.Node) (parser.Node, bool) {
	if sub, ok := node.(*parser.SubqueryExpr); ok {
		v.subqueries = append(v.subqueries, sub)
	}
	return node, false
}

func (v *subqueryCollector) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// calcNestedSubqueryDepth 计算子查询最大嵌套深度
func calcNestedSubqueryDepth(node parser.Node) int {
	visitor := &nestedSubqueryDepthVisitor{}
	node.Accept(visitor)
	return visitor.maxDepth
}

// nestedSubqueryDepthVisitor 计算子查询嵌套深度
type nestedSubqueryDepthVisitor struct {
	maxDepth     int
	currentDepth int
}

func (v *nestedSubqueryDepthVisitor) Enter(node parser.Node) (parser.Node, bool) {
	if sub, ok := node.(*parser.SubqueryExpr); ok {
		v.currentDepth++
		if v.currentDepth > v.maxDepth {
			v.maxDepth = v.currentDepth
		}
		// 递归遍历子查询内部
		inner := &nestedSubqueryDepthVisitor{
			maxDepth:     v.maxDepth,
			currentDepth: v.currentDepth,
		}
		sub.Query.Accept(inner)
		if inner.maxDepth > v.maxDepth {
			v.maxDepth = inner.maxDepth
		}
		return node, true // skipChildren, already handled manually
	}
	return node, false
}

func (v *nestedSubqueryDepthVisitor) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// scalarSubqueryInfo 记录 WHERE 中标量子查询的具体位置信息
type scalarSubqueryInfo struct {
	subqueryText string // 子查询的原始 SQL 片段
	op           string // 比较操作符字面量, 如 "=", ">", "<"
}

// scalarSubqueryCollector 收集 WHERE 中作为比较操作符操作数的标量子查询
// 仅匹配 BinaryOperationExpr（=, >, <, >=, <=, !=, <=>）中直接出现的 SubqueryExpr
type scalarSubqueryCollector struct {
	items []scalarSubqueryInfo
}

func (v *scalarSubqueryCollector) Enter(node parser.Node) (parser.Node, bool) {
	switch n := node.(type) {
	case *parser.BinaryOperationExpr:
		if isComparisonOp(n.Op) {
			opLit := n.Op.Literal()
			if sub, ok := n.L.(*parser.SubqueryExpr); ok {
				v.items = append(v.items, scalarSubqueryInfo{
					subqueryText: truncateText(sub.OriginalText(), 80),
					op:           opLit,
				})
			}
			if sub, ok := n.R.(*parser.SubqueryExpr); ok {
				v.items = append(v.items, scalarSubqueryInfo{
					subqueryText: truncateText(sub.OriginalText(), 80),
					op:           opLit,
				})
			}
		}
	// 不进入子查询内部，避免把内层子查询算作外层 WHERE 的标量子查询
	case *parser.SubqueryExpr:
		return node, true
	}
	return node, false
}

func (v *scalarSubqueryCollector) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// truncateText 截取文本，超过 maxLen 时追加 "..."
func truncateText(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

// isComparisonOp 判断操作符是否为比较操作符
func isComparisonOp(op parser.Op) bool {
	switch op {
	case parser.OpEQ, parser.OpNE, parser.OpLT, parser.OpGT, parser.OpLE, parser.OpGE, parser.OpNullEQ:
		return true
	}
	return false
}
