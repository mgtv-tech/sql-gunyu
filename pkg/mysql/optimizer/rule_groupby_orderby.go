package optimizer

import (
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// GroupByOrderByRule GROUP BY / ORDER BY 写法规则
// 通过 AST 分析 GROUP BY 和 ORDER BY 子句的写法问题
type GroupByOrderByRule struct{ BaseRule }

func (r *GroupByOrderByRule) Name() string { return "groupby_orderby" }
func (r *GroupByOrderByRule) SubRules() []string {
	return []string{
		"groupby_too_many_item",
		"groupby_op_on_item",
		"groupby_diff_table",
		"groupby_const_or_ordinal",
		"groupby_no_order_by",
		"groupby_nondeterministic",
		"orderby_too_many_item",
		"orderby_op_on_item",
		"orderby_const_item",
		"orderby_not_column",
		"orderby_mixed_asc_desc",
		"orderby_column_length",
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
			result.Issues = append(result.Issues, r.checkGroupByOpOnItem(ctx, sel)...)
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
			result.Issues = append(result.Issues, r.checkOrderByOpOnItem(ctx, sel)...)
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
	maxColsNotice := ctx.Config.MaxGroupByColumnsNotice
	if maxColsNotice <= 0 {
		maxColsNotice = 3
	}
	if len(sel.GroupBy.Items) < maxColsNotice {
		return nil
	}

	maxColsWarning := ctx.Config.MaxGroupByColumnsWarning
	if maxColsWarning <= 0 {
		maxColsWarning = 5
	}

	maxCols := maxColsNotice
	severity := SeverityNotice
	if len(sel.GroupBy.Items) >= maxColsWarning {
		maxCols = maxColsWarning
		severity = SeverityWarning
	}

	lang := ctx.Language
	tableName := extractFirstTableName(sel)
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategorySortGrp,
		Type:        IssueGroupByTooManyItems,
		Severity:    r.GetSeverity(IssueGroupByTooManyItems, severity),
		Table:       tableName,
		ExplainLine: -1,
		Message: locale.Localize(lang, OptGroupByTooManyItemsMessage, map[string]any{
			"Count": len(sel.GroupBy.Items),
		}),
		Detail: locale.Localize(lang, OptGroupByTooManyItemsDetail, map[string]any{
			"Max": maxCols,
		}),
	}}
}

// checkGroupByOpOnItem GROUP BY 项使用了函数/运算
func (r *GroupByOrderByRule) checkGroupByOpOnItem(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	var issues []*Issue
	lang := ctx.Language
	tableName := extractFirstTableName(sel)

	for _, item := range sel.GroupBy.Items {
		if item.Expr == nil {
			continue
		}
		if isFuncOrOp(item.Expr) {
			issues = append(issues, &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategorySortGrp,
				Type:        IssueGroupByOpOnItem,
				Severity:    r.GetSeverity(IssueGroupByOpOnItem, SeverityWarning),
				Table:       tableName,
				ExplainLine: -1,
				Message:     locale.Localize(lang, OptGroupByOpOnItemMessage, nil),
				Detail:      locale.Localize(lang, OptGroupByOpOnItemDetail, nil),
			})
		}
		// @TODO 当order by的列来自alias，而alias又做了函数或者op操作
	}
	return issues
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

	lang := ctx.Language
	tableName := extractFirstTableName(sel)
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategorySortGrp,
		Type:        IssueGroupByDiffTable,
		Severity:    r.GetSeverity(IssueGroupByDiffTable, SeverityWarning),
		Table:       tableName,
		ExplainLine: -1,
		Message:     locale.Localize(lang, OptGroupByDiffTableMessage, nil),
		Detail:      locale.Localize(lang, OptGroupByDiffTableDetail, nil),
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
				Severity:    r.GetSeverity(IssueGroupByConstOrOrdinal, SeverityWarning),
				Table:       extractFirstTableName(sel),
				ExplainLine: -1,
				Message:     locale.Localize(ctx.Language, OptGroupByConstOrOrdinalMessage, nil),
				Detail:      locale.Localize(ctx.Language, OptGroupByConstOrOrdinalDetail, nil),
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
		Severity:    r.GetSeverity(IssueGroupByNoOrderBy, SeverityNotice),
		Table:       extractFirstTableName(sel),
		ExplainLine: -1,
		Message:     locale.Localize(ctx.Language, OptGroupByNoOrderByMessage, nil),
		Detail:      locale.Localize(ctx.Language, OptGroupByNoOrderByDetail, nil),
	}}
}

// checkGroupByNondeterministic GROUP BY 非确定性（SELECT 非聚合列不在 GROUP BY）
func (r *GroupByOrderByRule) checkGroupByNondeterministic(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	// @TODO
	return nil
}

// checkOrderByTooManyItems ORDER BY 列数过多
func (r *GroupByOrderByRule) checkOrderByTooManyItems(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	maxColsNotice := ctx.Config.MaxOrderByColumnsNotice
	if maxColsNotice <= 0 {
		maxColsNotice = 3
	}
	if len(sel.OrderBy.Items) < maxColsNotice {
		return nil
	}

	maxColsWarning := ctx.Config.MaxOrderByColumnsWarning
	if maxColsWarning <= 0 {
		maxColsWarning = 5
	}

	severity := SeverityNotice
	maxCols := maxColsNotice
	if len(sel.OrderBy.Items) >= maxColsWarning {
		severity = SeverityWarning
		maxCols = maxColsWarning
	}

	lang := ctx.Language
	tableName := extractFirstTableName(sel)
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategorySortGrp,
		Type:        IssueOrderByTooManyItems,
		Severity:    r.GetSeverity(IssueOrderByTooManyItems, severity),
		Table:       tableName,
		ExplainLine: -1,
		Message: locale.Localize(lang, OptOrderByTooManyItemsMessage, map[string]any{
			"Count": len(sel.OrderBy.Items),
		}),
		Detail: locale.Localize(lang, OptOrderByTooManyItemsDetail, map[string]any{
			"Max": maxCols,
		}),
	}}
}

// checkOrderByOpOnItem ORDER BY 项使用了函数/运算
func (r *GroupByOrderByRule) checkOrderByOpOnItem(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	var issues []*Issue
	lang := ctx.Language
	tableName := extractFirstTableName(sel)

	for _, item := range sel.OrderBy.Items {
		if item.Expr == nil {
			continue
		}
		if isFuncOrOp(item.Expr) {
			issues = append(issues, &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategorySortGrp,
				Type:        IssueOrderByOpOnItem,
				Severity:    r.GetSeverity(IssueOrderByOpOnItem, SeverityWarning),
				Table:       tableName,
				ExplainLine: -1,
				Message:     locale.Localize(lang, OptOrderByOpOnItemMessage, nil),
				Detail:      locale.Localize(lang, OptOrderByOpOnItemDetail, nil),
			})
		}
	}
	return issues
}

// checkOrderByConstItem ORDER BY 项使用了常量
func (r *GroupByOrderByRule) checkOrderByConstItem(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	var issues []*Issue
	lang := ctx.Language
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
			Severity:    r.GetSeverity(IssueOrderByConstItem, SeverityWarning),
			Table:       tableName,
			ExplainLine: -1,
			Message:     locale.Localize(lang, OptOrderByConstItemMessage, nil),
			Detail:      locale.Localize(lang, OptOrderByConstItemDetail, nil),
		})
	}
	return issues
}

// checkOrderByNotColumn ORDER BY 项不是列引用
func (r *GroupByOrderByRule) checkOrderByNotColumn(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	var issues []*Issue
	lang := ctx.Language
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
				Severity:    r.GetSeverity(IssueOrderByNotColumn, SeverityNotice),
				Table:       tableName,
				ExplainLine: -1,
				Message:     locale.Localize(lang, OptOrderByNotColumnMessage, nil),
				Detail:      locale.Localize(lang, OptOrderByNotColumnDetail, nil),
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
	if ctx.HasDB() && ctx.DBCtx != nil && ctx.DBCtx.Version.GEV8() {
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
				Severity:    r.GetSeverity(IssueOrderByMixedAscDesc, SeverityWarning),
				Table:       extractFirstTableName(sel),
				ExplainLine: -1,
				Message:     locale.Localize(ctx.Language, OptOrderByMixedAscDescMessage, nil),
				Detail:      locale.Localize(ctx.Language, OptOrderByMixedAscDescDetail, nil),
			}}
		}
	}

	return nil
}

// checkOrderByColumnLength ORDER BY 列字符长度过大（需要表信息）
func (r *GroupByOrderByRule) checkOrderByColumnLength(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	maxLen := ctx.Config.OrderByMaxColumnLength
	if maxLen <= 0 {
		maxLen = 255
	}

	var issues []*Issue
	lang := ctx.Language
	tableName := extractFirstTableName(sel)
	tableNameL := strings.ToLower(tableName)
	tableInfo := ctx.GetTableInfo(tableNameL)
	if tableInfo == nil || tableInfo.Meta == nil {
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
		colMeta := tableInfo.Meta.GetColumn(col.Name.O)
		if colMeta == nil {
			continue
		}
		if colMeta.CharacterMaximumLength > maxLen {
			issues = append(issues, &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategorySortGrp,
				Type:        IssueOrderByColumnLength,
				Severity:    r.GetSeverity(IssueOrderByColumnLength, SeverityWarning),
				Table:       tableName,
				Columns:     []string{col.Name.O},
				ExplainLine: -1,
				Message: locale.Localize(lang, OptOrderByColumnLengthMessage, map[string]any{
					"Column": col.Name.O,
					"Length": colMeta.CharacterMaximumLength,
				}),
				Detail: locale.Localize(lang, OptOrderByColumnLengthDetail, map[string]any{
					"Max": maxLen,
				}),
			})
		}
	}
	return issues
}
