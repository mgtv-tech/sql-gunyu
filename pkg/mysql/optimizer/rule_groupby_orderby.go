package optimizer

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// GroupByOrderByRule GROUP BY / ORDER BY 写法规则
// 通过 AST 分析 GROUP BY 和 ORDER BY 子句的写法问题
type GroupByOrderByRule struct{}

func (r *GroupByOrderByRule) Name() string       { return "groupby_orderby" }
func (r *GroupByOrderByRule) SubRules() []string { return checkNames(r.Checks()) }

// Checks declares execution dependencies for each selectable check.
func (r *GroupByOrderByRule) Checks() []RuleCheck {
	return []RuleCheck{
		{Name: "groupby_too_many_item", Requires: RequiresAST},
		{Name: "groupby_op_on_item", Requires: RequiresAST},
		{Name: "groupby_diff_table", Requires: RequiresAST, RequiresServerSemantics: true},
		{Name: "groupby_const_or_ordinal", Requires: RequiresAST},
		{Name: "groupby_no_order_by", Requires: RequiresAST},
		{Name: "groupby_nondeterministic", Requires: RequiresAST},
		{Name: "orderby_too_many_item", Requires: RequiresAST},
		{Name: "orderby_op_on_item", Requires: RequiresAST},
		{Name: "orderby_const_item", Requires: RequiresAST},
		{Name: "orderby_not_column", Requires: RequiresAST},
		{Name: "orderby_mixed_asc_desc", Requires: RequiresAST, RequiresServerSemantics: true},
		{Name: "orderby_column_length", Requires: RequiresAST | RequiresMetadata | RequiresExplain},
	}
}
func (r *GroupByOrderByRule) Requires() AnalyzerRequires { return RequiresAST }

func (r *GroupByOrderByRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	sel := getSelectStmt(ctx)
	if sel == nil {
		return result
	}

	if sel.GroupBy != nil {
		if ctx.IsEnabled("groupby_orderby.groupby_too_many_item") {
			result.Issues = append(result.Issues, r.checkGroupByTooManyItems(ctx, sel)...)
		}
		if ctx.IsEnabled("groupby_orderby.groupby_op_on_item") {
			issues, facts := r.checkGroupByOpOnItem(ctx, sel)
			result.Issues = append(result.Issues, issues...)
			result.orderingFacts = append(result.orderingFacts, facts...)
		}
		if ctx.IsEnabled("groupby_orderby.groupby_diff_table") {
			result.Issues = append(result.Issues, r.checkGroupByDiffTable(ctx, sel)...)
		}
		if ctx.IsEnabled("groupby_orderby.groupby_const_or_ordinal") {
			result.Issues = append(result.Issues, r.checkGroupByConstOrOrdinal(ctx, sel)...)
		}
		if ctx.IsEnabled("groupby_orderby.groupby_no_order_by") {
			result.Issues = append(result.Issues, r.checkGroupByNoOrderBy(ctx, sel)...)
		}
		if ctx.IsEnabled("groupby_orderby.groupby_nondeterministic") {
			result.Issues = append(result.Issues, r.checkGroupByNondeterministic(ctx, sel)...)
		}
	}

	if sel.OrderBy != nil {
		if ctx.IsEnabled("groupby_orderby.orderby_too_many_item") {
			result.Issues = append(result.Issues, r.checkOrderByTooManyItems(ctx, sel)...)
		}
		if ctx.IsEnabled("groupby_orderby.orderby_op_on_item") {
			issues, facts := r.checkOrderByOpOnItem(ctx, sel)
			result.Issues = append(result.Issues, issues...)
			result.orderingFacts = append(result.orderingFacts, facts...)
		}
		if ctx.IsEnabled("groupby_orderby.orderby_const_item") {
			result.Issues = append(result.Issues, r.checkOrderByConstItem(ctx, sel)...)
		}
		if ctx.IsEnabled("groupby_orderby.orderby_not_column") {
			result.Issues = append(result.Issues, r.checkOrderByNotColumn(ctx, sel)...)
		}
		if ctx.IsEnabled("groupby_orderby.orderby_mixed_asc_desc") {
			result.Issues = append(result.Issues, r.checkOrderByMixedAscDesc(ctx, sel)...)
		}
		if ctx.IsEnabled("groupby_orderby.orderby_column_length") && ctx.HasExplain() {
			result.Issues = append(result.Issues, r.checkOrderByColumnLength(ctx, sel)...)
		}
	}

	return result
}

// checkGroupByTooManyItems GROUP BY 列数过多
func (r *GroupByOrderByRule) checkGroupByTooManyItems(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	maxColsNotice := ctx.rulePolicy().MaxGroupByColumnsNotice
	if maxColsNotice <= 0 {
		maxColsNotice = 3
	}
	if len(sel.GroupBy.Items) < maxColsNotice {
		return nil
	}

	maxColsWarning := ctx.rulePolicy().MaxGroupByColumnsWarning
	if maxColsWarning <= 0 {
		maxColsWarning = 5
	}

	maxCols := maxColsNotice
	severity := analysis.SeverityNotice
	if len(sel.GroupBy.Items) >= maxColsWarning {
		maxCols = maxColsWarning
		severity = analysis.SeverityWarning
	}
	tableName := extractFirstTableName(sel)
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategorySortGrp,
		Type:        IssueGroupByTooManyItems,
		Severity:    severity,
		Clause:      "GROUP_BY",
		Table:       tableName,
		ExplainLine: -1,
		Message: ctx.Localize(OptGroupByTooManyItemsMessage, map[string]any{
			"Count": len(sel.GroupBy.Items),
		}),
		MessageRef: NewMessageRef(OptGroupByTooManyItemsMessage, map[string]any{
			"Count": len(sel.GroupBy.Items),
		}),
		Detail: ctx.Localize(OptGroupByTooManyItemsDetail, map[string]any{
			"Max": maxCols,
		}),
		DetailRef: NewMessageRef(OptGroupByTooManyItemsDetail, map[string]any{
			"Max": maxCols,
		}),
	}}
}

// checkGroupByOpOnItem GROUP BY 项使用了函数/运算
func (r *GroupByOrderByRule) checkGroupByOpOnItem(ctx *AnalyzeContext, sel *parser.SelectStmt) ([]*Issue, []orderingFact) {
	var issues []*Issue
	var facts []orderingFact
	fallbackTable := extractFirstTableName(sel)

	for _, item := range sel.GroupBy.Items {
		if item.Expr == nil || !isFuncOrOp(item.Expr) {
			continue
		}
		issue, fact := r.newOrderingOpIssue(ctx, sel, item.Expr, IssueGroupByOpOnItem, "GROUP_BY", fallbackTable)
		issues = append(issues, issue)
		facts = append(facts, fact)
		// @TODO 当order by的列来自alias，而alias又做了函数或者op操作
	}
	return issues, facts
}

// checkGroupByDiffTable GROUP BY 列来自不同表
func (r *GroupByOrderByRule) checkGroupByDiffTable(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	tableMap := collections.NewSet[string]()
	for _, item := range sel.GroupBy.Items {
		if item.Expr == nil {
			continue
		}
		col := exprToColumn(item.Expr)
		if col == nil || col.Table.O == "" {
			continue
		}
		tableMap.Add(col.Table.O)
	}

	if tableMap.Len() <= 1 {
		return nil
	}
	tableName := extractFirstTableName(sel)
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategorySortGrp,
		Type:        IssueGroupByDiffTable,
		Severity:    analysis.SeverityWarning,
		Clause:      "GROUP_BY",
		Table:       tableName,
		ExplainLine: -1,
		Message:     ctx.Localize(OptGroupByDiffTableMessage, nil),
		MessageRef:  NewMessageRef(OptGroupByDiffTableMessage, nil),
		Detail:      ctx.Localize(OptGroupByDiffTableDetail, nil),
		DetailRef:   NewMessageRef(OptGroupByDiffTableDetail, nil),
	}}
}

// checkGroupByConstOrOrdinal GROUP BY 项使用了常量/序号
func (r *GroupByOrderByRule) checkGroupByConstOrOrdinal(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	for _, item := range sel.GroupBy.Items {
		if item.Expr == nil {
			continue
		}
		if isConstOrOrdinalExpr(item.Expr) {
			return []*Issue{{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategorySortGrp,
				Type:        IssueGroupByConstOrOrdinal,
				Severity:    analysis.SeverityNotice,
				Clause:      "GROUP_BY",
				Table:       extractFirstTableName(sel),
				ExplainLine: -1,
				Message:     ctx.Localize(OptGroupByConstOrOrdinalMessage, nil),
				MessageRef:  NewMessageRef(OptGroupByConstOrOrdinalMessage, nil),
				Detail:      ctx.Localize(OptGroupByConstOrOrdinalDetail, nil),
				DetailRef:   NewMessageRef(OptGroupByConstOrOrdinalDetail, nil),
			}}
		}
	}
	return nil
}

// checkGroupByNoOrderBy 检测 GROUP BY 缺少 ORDER BY
func (r *GroupByOrderByRule) checkGroupByNoOrderBy(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.GroupBy == nil || sel.OrderBy != nil {
		return nil
	}

	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategorySortGrp,
		Type:        IssueGroupByNoOrderBy,
		Severity:    analysis.SeverityNotice,
		Clause:      "GROUP_BY",
		Table:       extractFirstTableName(sel),
		ExplainLine: -1,
		Message:     ctx.Localize(OptGroupByNoOrderByMessage, nil),
		MessageRef:  NewMessageRef(OptGroupByNoOrderByMessage, nil),
		Detail:      ctx.Localize(OptGroupByNoOrderByDetail, nil),
		DetailRef:   NewMessageRef(OptGroupByNoOrderByDetail, nil),
	}}
}

// checkGroupByNondeterministic GROUP BY 非确定性（SELECT 非聚合列不在 GROUP BY）
func (r *GroupByOrderByRule) checkGroupByNondeterministic(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	// @TODO
	return nil
}

// checkOrderByTooManyItems ORDER BY 列数过多
func (r *GroupByOrderByRule) checkOrderByTooManyItems(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	maxColsNotice := ctx.rulePolicy().MaxOrderByColumnsNotice
	if maxColsNotice <= 0 {
		maxColsNotice = 3
	}
	if len(sel.OrderBy.Items) < maxColsNotice {
		return nil
	}

	maxColsWarning := ctx.rulePolicy().MaxOrderByColumnsWarning
	if maxColsWarning <= 0 {
		maxColsWarning = 5
	}

	severity := analysis.SeverityNotice
	maxCols := maxColsNotice
	if len(sel.OrderBy.Items) >= maxColsWarning {
		severity = analysis.SeverityWarning
		maxCols = maxColsWarning
	}
	tableName := extractFirstTableName(sel)
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategorySortGrp,
		Type:        IssueOrderByTooManyItems,
		Severity:    severity,
		Clause:      "ORDER_BY",
		Table:       tableName,
		ExplainLine: -1,
		Message: ctx.Localize(OptOrderByTooManyItemsMessage, map[string]any{
			"Count": len(sel.OrderBy.Items),
		}),
		MessageRef: NewMessageRef(OptOrderByTooManyItemsMessage, map[string]any{
			"Count": len(sel.OrderBy.Items),
		}),
		Detail: ctx.Localize(OptOrderByTooManyItemsDetail, map[string]any{
			"Max": maxCols,
		}),
		DetailRef: NewMessageRef(OptOrderByTooManyItemsDetail, map[string]any{
			"Max": maxCols,
		}),
	}}
}

// checkOrderByOpOnItem ORDER BY 项使用了函数/运算
func (r *GroupByOrderByRule) checkOrderByOpOnItem(ctx *AnalyzeContext, sel *parser.SelectStmt) ([]*Issue, []orderingFact) {
	var issues []*Issue
	var facts []orderingFact
	fallbackTable := extractFirstTableName(sel)

	for _, item := range sel.OrderBy.Items {
		if item.Expr == nil || !isFuncOrOp(item.Expr) {
			continue
		}
		issue, fact := r.newOrderingOpIssue(ctx, sel, item.Expr, IssueOrderByOpOnItem, "ORDER_BY", fallbackTable)
		issues = append(issues, issue)
		facts = append(facts, fact)
	}
	return issues, facts
}

func (r *GroupByOrderByRule) newOrderingOpIssue(ctx *AnalyzeContext, sel *parser.SelectStmt, expr parser.ExprNode, issueType IssueType, clause, fallbackTable string) (*Issue, orderingFact) {
	exprSQL := expressionText(expr)
	if exprSQL == "" && expr != nil {
		exprSQL = strings.TrimSpace(expr.OriginalText())
	}
	message := OptGroupByOpOnItemMessage
	detail := OptGroupByOpOnItemDetail
	if issueType == IssueOrderByOpOnItem {
		message = OptOrderByOpOnItemMessage
		detail = OptOrderByOpOnItemDetail
	}
	issue := &Issue{
		ID:           nextIssueID("AST"),
		Source:       SourceAST,
		Category:     IssueCategorySortGrp,
		Type:         issueType,
		Severity:     analysis.SeverityWarning,
		Clause:       clause,
		Table:        fallbackTable,
		ExplainLine:  -1,
		ExprSQL:      exprSQL,
		QueryBlockID: selectQueryBlockID(sel),
		Message:      ctx.Localize(message, nil),
		MessageRef:   NewMessageRef(message, nil),
		Detail:       ctx.Localize(detail, nil),
		DetailRef:    NewMessageRef(detail, nil),
	}
	applyIssueFromExpr(issue, expr, clause)
	col := firstColumnName(expr)
	if col != nil {
		applyIssueFromColumn(issue, col, clause)
	}
	if exprSQL != "" {
		issue.ExprSQL = exprSQL
	}
	_, column := classifyConditionFact(expr)
	fact := orderingFact{
		Issue:           issue,
		QueryBlockID:    selectQueryBlockID(sel),
		Expression:      firstNonEmpty(exprSQL, issue.ExprSQL),
		Clause:          clause,
		Kind:            orderingFactKindFromExpr(expr),
		Column:          column,
		InitialSeverity: issue.Severity,
	}
	bindOrderingFact(ctx, &fact, col, fallbackTable)
	applyOrderingIdentity(issue, fact)
	return issue, fact
}

// checkOrderByConstItem ORDER BY 项使用了常量
func (r *GroupByOrderByRule) checkOrderByConstItem(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	var issues []*Issue
	tableName := extractFirstTableName(sel)

	exprs := []parser.ExprNode{}
	for _, item := range sel.OrderBy.Items {
		if item.Expr == nil {
			continue
		}
		if isConstExpr(item.Expr) {
			exprs = append(exprs, item.Expr)
		}
	}
	if len(exprs) > 0 {
		issues = append(issues, &Issue{
			ID:          nextIssueID("AST"),
			Source:      SourceAST,
			Category:    IssueCategorySortGrp,
			Type:        IssueOrderByConstItem,
			Severity:    analysis.SeverityNotice,
			Clause:      "ORDER_BY",
			Table:       tableName,
			ExplainLine: -1,
			Message:     ctx.Localize(OptOrderByConstItemMessage, nil),
			MessageRef:  NewMessageRef(OptOrderByConstItemMessage, nil),
			Detail:      ctx.Localize(OptOrderByConstItemDetail, nil),
			DetailRef:   NewMessageRef(OptOrderByConstItemDetail, nil),
		})
	}
	return issues
}

// checkOrderByNotColumn ORDER BY 项不是列引用
func (r *GroupByOrderByRule) checkOrderByNotColumn(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	var issues []*Issue
	tableName := extractFirstTableName(sel)

	for _, item := range sel.OrderBy.Items {
		if item.Expr == nil {
			continue
		}
		switch item.Expr.(type) {
		case *parser.FuncCallExpr, *parser.BinaryOperationExpr, *parser.UnaryOperationExpr:
			// 函数/运算已由 orderby_op_on_item 处理，跳过
		case *parser.ColumnNameExpr:
			// 列引用，正常
		default:
			if isConstExpr(item.Expr) {
				// 常量已由 orderby_const_item 处理，跳过
				continue
			}
			issues = append(issues, &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategorySortGrp,
				Type:        IssueOrderByNotColumn,
				Severity:    analysis.SeverityNotice,
				Clause:      "ORDER_BY",
				Table:       tableName,
				ExplainLine: -1,
				Message:     ctx.Localize(OptOrderByNotColumnMessage, nil),
				MessageRef:  NewMessageRef(OptOrderByNotColumnMessage, nil),
				Detail:      ctx.Localize(OptOrderByNotColumnDetail, nil),
				DetailRef:   NewMessageRef(OptOrderByNotColumnDetail, nil),
			})
		}
	}
	return issues
}

// checkOrderByMixedAscDesc ORDER BY 混合 ASC/DESC 排序方向
func (r *GroupByOrderByRule) checkOrderByMixedAscDesc(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.OrderBy == nil || len(sel.OrderBy.Items) < 2 {
		return nil
	}

	// MySQL 8.0+（以及 MariaDB 10.6+）支持降序索引，混合方向不再是天然限制。
	if ctx.serverMajor >= 8 || (ctx.HasDB() && ctx.DBCtx != nil && ctx.DBCtx.Version.GEV8()) {
		return nil
	}

	hasASC := false
	hasDESC := false
	for _, item := range sel.OrderBy.Items {
		if item == nil {
			continue
		}
		if item.Desc {
			hasDESC = true
		} else {
			hasASC = true // 未显式指定时默认 ASC
		}
		if hasASC && hasDESC {
			return []*Issue{{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategorySortGrp,
				Type:        IssueOrderByMixedAscDesc,
				Severity:    analysis.SeverityNotice,
				Clause:      "ORDER_BY",
				Table:       extractFirstTableName(sel),
				ExplainLine: -1,
				Message:     ctx.Localize(OptOrderByMixedAscDescMessage, nil),
				MessageRef:  NewMessageRef(OptOrderByMixedAscDescMessage, nil),
				Detail:      ctx.Localize(OptOrderByMixedAscDescDetail, nil),
				DetailRef:   NewMessageRef(OptOrderByMixedAscDescDetail, nil),
			}}
		}
	}

	return nil
}

// checkOrderByColumnLength ORDER BY 列字符长度过大（需要表信息）
func (r *GroupByOrderByRule) checkOrderByColumnLength(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	maxLen := ctx.rulePolicy().OrderByMaxColumnLength
	if maxLen <= 0 {
		maxLen = 255
	}

	var issues []*Issue
	tableName := extractFirstTableName(sel)
	tableNameL := strings.ToLower(tableName)
	baseKey, _ := ctx.relationKeyForName("", tableNameL)
	baseTableInfo := ctx.TableInfo(baseKey)

	resolveColumnMeta := func(col *parser.ColumnName) *db.TableColumnMeta {
		if col == nil {
			return nil
		}
		colNameL := col.GetColumnNameL()
		if colNameL == "" {
			return nil
		}

		// 1) 明确物理表名（列上带表限定）优先
		tableCandidates := []string{
			col.GetOriginalTableNameL(),
			col.GetResolvedPhysicalTableNameL(),
		}
		for _, tableL := range tableCandidates {
			if tableL == "" {
				continue
			}
			if ti, resolvedColL := ctx.ResolveTableColumnToPhysical(strings.ToLower(tableL), colNameL); ti != nil && resolvedColL != "" {
				if cm := ti.GetColumn(resolvedColL); cm != nil {
					return cm
				}
			}
		}

		// 2) FROM 首表是物理表
		if baseTableInfo != nil {
			if cm := baseTableInfo.GetColumn(colNameL); cm != nil {
				return cm
			}
		}

		// 3) FROM 首表是 CTE 时，尝试映射到底层物理列
		if ti, resolvedColL := ctx.ResolveTableColumnToPhysical(tableNameL, colNameL); ti != nil && resolvedColL != "" {
			if cm := ti.GetColumn(resolvedColL); cm != nil {
				return cm
			}
		}

		return nil
	}

	for _, item := range sel.OrderBy.Items {
		if item.Expr == nil {
			continue
		}
		col := exprToColumn(item.Expr)
		if col == nil {
			continue
		}
		colMeta := resolveColumnMeta(col)
		if colMeta == nil {
			continue
		}
		if colMeta.CharacterMaximumLength > maxLen {
			issues = append(issues, &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategorySortGrp,
				Type:        IssueOrderByColumnLength,
				Severity:    analysis.SeverityWarning,
				Clause:      "ORDER_BY",
				Table:       tableName,
				Columns:     []string{col.GetColumnNameO()},
				ExplainLine: -1,
				Message: ctx.Localize(OptOrderByColumnLengthMessage, map[string]any{
					"Column": col.GetColumnNameO(),
					"Length": colMeta.CharacterMaximumLength,
				}),
				MessageRef: NewMessageRef(OptOrderByColumnLengthMessage, map[string]any{
					"Column": col.GetColumnNameO(),
					"Length": colMeta.CharacterMaximumLength,
				}),
				Detail: ctx.Localize(OptOrderByColumnLengthDetail, map[string]any{
					"Max": maxLen,
				}),
				DetailRef: NewMessageRef(OptOrderByColumnLengthDetail, map[string]any{
					"Max": maxLen,
				}),
			})
		}
	}
	return issues
}
