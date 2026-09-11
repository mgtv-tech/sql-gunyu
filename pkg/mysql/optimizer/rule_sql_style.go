package optimizer

import (
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// SQLStyleRule SQL 写法规则
// 通过 AST 分析 SQL 写法问题，并生成改写建议
type SQLStyleRule struct{ BaseRule }

func (r *SQLStyleRule) Name() string { return "sql_style" }
func (r *SQLStyleRule) SubRules() []string {
	return []string{"select_star", "limit_no_order_by",
		"sql_length",
		"where_in_too_many", "where_in_no_where",
		"limit_exceed", "limit_no_use_offset", "limit_offset_exceed",
		"forbid_func",
		"value_string_space"}
}
func (r *SQLStyleRule) Requires() AnalyzerRequires { return RequiresAST }

func (r *SQLStyleRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	sel := getSelectStmt(ctx)
	if sel != nil {
		if ctx.IsEnabled("sql_style.select_star") {
			result.Issues = append(result.Issues, r.checkSelectStar(ctx, sel)...)
		}
		if ctx.IsEnabled("sql_style.limit_no_order_by") {
			result.Issues = append(result.Issues, r.checkLimitNoOrderBy(ctx, sel)...)
		}
	}

	if ctx.IsEnabled("sql_style.sql_length") {
		result.Issues = append(result.Issues, r.checkSQLLength(ctx)...)
	}
	if ctx.IsEnabled("sql_style.where_in_too_many") || ctx.IsEnabled("sql_style.where_in_no_where") {
		result.Issues = append(result.Issues, r.checkWhereIn(ctx)...)
	}
	if ctx.IsEnabled("sql_style.limit_exceed") {
		result.Issues = append(result.Issues, r.checkLimitExceed(ctx)...)
	}
	if ctx.IsEnabled("sql_style.limit_no_use_offset") || ctx.IsEnabled("sql_style.limit_offset_exceed") {
		offsetIssues := r.checkLimitOffset(ctx)
		result.Issues = append(result.Issues, offsetIssues...)
		for _, issue := range offsetIssues {
			if issue.Type == IssueLimitOffsetExceed {
				sugs := suggestLargeOffsetRewrite(ctx, issue)
				for _, sug := range sugs {
					sug.Priority = r.GetPriority(issue.Type, sug.Priority)
				}
				issue.Suggestions = append(issue.Suggestions, sugs...)
			}
		}
	}
	if ctx.IsEnabled("sql_style.forbid_func") {
		result.Issues = append(result.Issues, r.checkForbidFunc(ctx)...)
	}
	if ctx.IsEnabled("sql_style.value_string_space") {
		result.Issues = append(result.Issues, r.checkValueStringSpace(ctx)...)
	}

	return result
}

// checkSelectStar 检测 SELECT *
func (r *SQLStyleRule) checkSelectStar(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.Fields == nil {
		return nil
	}
	for _, field := range sel.Fields.Fields {
		if field.WildCard != nil {
			tableName := field.WildCard.Table.O
			if tableName == "" {
				tableName = extractFirstTableName(sel)
			}

			message, messageRef := localized(ctx, OptSelectStarMessage, nil)
			detail, detailRef := localized(ctx, OptSelectStarDetail, nil)
			return []*Issue{{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategorySQLStyle,
				Type:        IssueSelectStar,
				Severity:    r.GetSeverity(IssueSelectStar, SeverityNotice),
				Clause:      "SELECT_LIST",
				Table:       tableName,
				ExplainLine: -1,
				Message:     message,
				MessageRef:  messageRef,
				Detail:      detail,
				DetailRef:   detailRef,
			}}
		}
	}
	return nil
}

// checkLimitNoOrderBy 检测 LIMIT 无 ORDER BY
func (r *SQLStyleRule) checkLimitNoOrderBy(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.Limit == nil || sel.OrderBy != nil {
		return nil
	}
	tableName := extractFirstTableName(sel)
	message, messageRef := localized(ctx, OptLimitNoOrderByMessage, nil)
	detail, detailRef := localized(ctx, OptLimitNoOrderByDetail, nil)
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategorySQLStyle,
		Type:        IssueLimitNoOrderBy,
		Severity:    r.GetSeverity(IssueLimitNoOrderBy, SeverityNotice),
		Clause:      "LIMIT",
		Table:       tableName,
		ExplainLine: -1,
		Message:     message,
		MessageRef:  messageRef,
		Detail:      detail,
		DetailRef:   detailRef,
	}}
}

// checkSQLLength 检查 SQL 文本长度
func (r *SQLStyleRule) checkSQLLength(ctx *AnalyzeContext) []*Issue {
	maxLen := ctx.Config.MaxSQLLength
	if maxLen <= 0 {
		return nil
	}

	sqlLen := len(ctx.SQL)
	if sqlLen <= maxLen {
		return nil
	}
	args := map[string]any{"Length": sqlLen, "MaxLength": maxLen}
	message, messageRef := localized(ctx, OptSQLTooLongMessage, args)
	detail, detailRef := localized(ctx, OptSQLTooLongDetail, args)
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategorySQLStyle,
		Type:        IssueSQLTooLong,
		Severity:    r.GetSeverity(IssueSQLTooLong, SeverityNotice),
		Clause:      "STATEMENT",
		ExplainLine: -1,
		Message:     message,
		MessageRef:  messageRef,
		Detail:      detail,
		DetailRef:   detailRef,
	}}
}

// checkWhereIn 检查 WHERE IN 列表项过多 + IN 子查询无 WHERE
func (r *SQLStyleRule) checkWhereIn(ctx *AnalyzeContext) []*Issue {
	if ctx.Stmt == nil {
		return nil
	}

	// 使用 helper.WhereInVisitor 遍历 AST 收集所有 PatternInExpr
	visitor := &patternInCollector{}
	ctx.Stmt.Accept(visitor)

	if len(visitor.patternIns) == 0 {
		return nil
	}
	maxItems := ctx.Config.MaxWhereInItems
	checkTooMany := ctx.IsEnabled("sql_style.where_in_too_many") && maxItems > 0
	checkNoWhere := ctx.IsEnabled("sql_style.where_in_no_where")

	var issues []*Issue
	for _, pie := range visitor.patternIns {
		// 检查 IN 列表项过多
		if checkTooMany && len(pie.List) > maxItems {
			column := parser.ExtractColumn(pie.Expr)
			columnName := ""
			tableName := ""
			var columns []string
			if column != nil {
				columnName = column.GetColumnNameO()
				tableName = column.GetTableNameL()
				if tableName == "" {
					tableName = column.ActualTable().O
				}
				if columnName != "" {
					columns = []string{columnName}
				}
			}
			args := map[string]any{
				"ColumnCount":    len(pie.List),
				"MaxColumnCount": maxItems,
				"Column":         columnName,
			}
			message, messageRef := localized(ctx, OptWhereInTooManyMessage, args)
			detail, detailRef := localized(ctx, OptWhereInTooManyDetail, nil)
			issues = append(issues, &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategorySQLStyle,
				Type:        IssueWhereInTooMany,
				Severity:    r.GetSeverity(IssueWhereInTooMany, SeverityWarning),
				Clause:      "WHERE",
				Table:       tableName,
				Columns:     columns,
				ExplainLine: -1,
				Message:     message,
				MessageRef:  messageRef,
				Detail:      detail,
				DetailRef:   detailRef,
			})
		}

		// 检查 IN 子查询无 WHERE
		if checkNoWhere && pie.Sel != nil {
			inSel, ok := pie.Sel.Query.(*parser.SelectStmt)
			if !ok || inSel == nil {
				continue
			}
			if inSel.Where == nil {
				message, messageRef := localized(ctx, OptWhereInNoWhereMessage, nil)
				detail, detailRef := localized(ctx, OptWhereInNoWhereDetail, nil)
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySQLStyle,
					Type:        IssueWhereInNoWhere,
					Severity:    r.GetSeverity(IssueWhereInNoWhere, SeverityWarning),
					Clause:      "SUBQUERY",
					Table:       extractFirstTableName(inSel),
					ExplainLine: -1,
					Message:     message,
					MessageRef:  messageRef,
					Detail:      detail,
					DetailRef:   detailRef,
				})
			}
		}
	}
	return issues
}

// checkLimitExceed 检查 LIMIT count 超过最大值
func (r *SQLStyleRule) checkLimitExceed(ctx *AnalyzeContext) []*Issue {
	if ctx.Stmt == nil {
		return nil
	}

	maxLimit := ctx.Config.MaxLimitCount
	if maxLimit <= 0 {
		return nil
	}

	visitor := &limitCollector{}
	ctx.Stmt.Accept(visitor)
	var issues []*Issue
	for _, limit := range visitor.limits {
		if limit.Count == nil {
			continue
		}
		count, ok := getLimitValue(limit.Count)
		if !ok {
			continue
		}
		if count > maxLimit {
			args := map[string]any{
				"LimitValue":    count,
				"MaxLimitValue": maxLimit,
			}
			message, messageRef := localized(ctx, OptLimitExceedMessage, args)
			detail, detailRef := localized(ctx, OptLimitExceedDetail, nil)
			issues = append(issues, &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategorySQLStyle,
				Type:        IssueLimitExceed,
				Severity:    r.GetSeverity(IssueLimitExceed, SeverityWarning),
				Clause:      "LIMIT",
				ExplainLine: -1,
				Message:     message,
				MessageRef:  messageRef,
				Detail:      detail,
				DetailRef:   detailRef,
			})
		}
	}
	return issues
}

// checkLimitOffset 检查 LIMIT OFFSET
func (r *SQLStyleRule) checkLimitOffset(ctx *AnalyzeContext) []*Issue {
	if ctx.Stmt == nil {
		return nil
	}

	visitor := &selectWithLimitCollector{}
	ctx.Stmt.Accept(visitor)

	checkNoUse := ctx.IsEnabled("sql_style.limit_no_use_offset")
	checkExceed := ctx.IsEnabled("sql_style.limit_offset_exceed")
	warnThreshold := ctx.Config.LargeOffsetWarnThreshold
	errorThreshold := ctx.Config.LargeOffsetErrorThreshold
	var issues []*Issue
	for _, sel := range visitor.selects {
		limit := sel.Limit
		if limit.Offset == nil {
			continue
		}
		offsetVal, ok := getLimitValue(limit.Offset)
		if !ok {
			continue
		}

		tableName := extractFirstTableName(sel)

		// 不建议使用 OFFSET
		if checkNoUse {
			message, messageRef := localized(ctx, OptLimitNoUseOffsetMessage, nil)
			detail, detailRef := localized(ctx, OptLimitNoUseOffsetDetail, nil)
			issues = append(issues, &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategorySQLStyle,
				Type:        IssueLimitNoUseOffset,
				Severity:    r.GetSeverity(IssueLimitNoUseOffset, SeverityNotice),
				Clause:      "LIMIT",
				ExplainLine: -1,
				Message:     message,
				MessageRef:  messageRef,
				Detail:      detail,
				DetailRef:   detailRef,
			})
		}

		// OFFSET 超阈值（error 级别优先）
		if checkExceed {
			if errorThreshold > 0 && offsetVal > errorThreshold {
				args := map[string]any{
					"OffsetValue":    offsetVal,
					"MaxOffsetValue": errorThreshold,
				}
				message, messageRef := localized(ctx, OptLimitOffsetExceedMessage, args)
				detail, detailRef := localized(ctx, OptLimitOffsetExceedDetail, nil)
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySQLStyle,
					Type:        IssueLimitOffsetExceed,
					Severity:    r.GetSeverity(IssueLimitOffsetExceed, SeverityError),
					Clause:      "LIMIT",
					Table:       tableName,
					ExplainLine: -1,
					Message:     message,
					MessageRef:  messageRef,
					Detail:      detail,
					DetailRef:   detailRef,
				})
			} else if warnThreshold > 0 && offsetVal > warnThreshold {
				args := map[string]any{
					"OffsetValue":    offsetVal,
					"MaxOffsetValue": warnThreshold,
				}
				message, messageRef := localized(ctx, OptLimitOffsetExceedMessage, args)
				detail, detailRef := localized(ctx, OptLimitOffsetExceedDetail, nil)
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySQLStyle,
					Type:        IssueLimitOffsetExceed,
					Severity:    r.GetSeverity(IssueLimitOffsetExceed, SeverityWarning),
					Clause:      "LIMIT",
					Table:       tableName,
					ExplainLine: -1,
					Message:     message,
					MessageRef:  messageRef,
					Detail:      detail,
					DetailRef:   detailRef,
				})
			}
		}
	}
	return issues
}

// checkForbidFunc 检查禁止使用的函数
func (r *SQLStyleRule) checkForbidFunc(ctx *AnalyzeContext) []*Issue {
	if ctx.Stmt == nil || len(ctx.Config.ForbiddenFunctions) == 0 {
		return nil
	}
	tableName := ""
	if sel := getSelectStmt(ctx); sel != nil {
		tableName = extractFirstTableName(sel)
	}

	// 构建禁止函数集合（小写）
	forbidden := make(map[string]bool, len(ctx.Config.ForbiddenFunctions))
	for _, f := range ctx.Config.ForbiddenFunctions {
		forbidden[strings.ToLower(f)] = true
	}
	var issues []*Issue
	visitor := &funcCallCollector{
		checkFunc: func(node *parser.FuncCallExpr) {
			funcName := node.FnName.L
			if forbidden[funcName] {
				args := map[string]any{"Function": funcName}
				message, messageRef := localized(ctx, OptForbiddenFuncMessage, args)
				detail, detailRef := localized(ctx, OptForbiddenFuncDetail, args)
				issue := &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySQLStyle,
					Type:        IssueForbiddenFunc,
					Severity:    r.GetSeverity(IssueForbiddenFunc, SeverityWarning),
					Clause:      "FUNCTION_CALL",
					Table:       tableName,
					ExplainLine: -1,
					ExprSQL:     funcName + "(...)",
					Message:     message,
					MessageRef:  messageRef,
					Detail:      detail,
					DetailRef:   detailRef,
				}
				for _, arg := range node.Args {
					applyIssueFromExpr(issue, arg, "FUNCTION_CALL")
				}
				issues = append(issues, issue)
			}
		},
	}
	ctx.Stmt.Accept(visitor)
	return issues
}

// checkValueStringSpace 检查字符串值前后有空格
func (r *SQLStyleRule) checkValueStringSpace(ctx *AnalyzeContext) []*Issue {
	if ctx.Stmt == nil {
		return nil
	}
	tableName := ""
	if sel := getSelectStmt(ctx); sel != nil {
		tableName = extractFirstTableName(sel)
	}
	var issues []*Issue
	visitor := &valueExprCollector{
		checkFunc: func(node *parser.ValueExpr) {
			tp := node.GetType()
			if tp == nil {
				// 回退到 Datum Kind 检查
				if node.Kind() != parser.KindString {
					return
				}
			} else if tp.Tp != parser.TypeString && tp.Tp != parser.TypeVarString {
				return
			}

			data, ok := node.GetValue().(string)
			if !ok {
				return
			}
			if strings.HasPrefix(data, " ") || strings.HasSuffix(data, " ") {
				args := map[string]any{"Value": data}
				message, messageRef := localized(ctx, OptValueStringSpaceMessage, args)
				detail, detailRef := localized(ctx, OptValueStringSpaceDetail, nil)
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySQLStyle,
					Type:        IssueValueStringSpace,
					Severity:    r.GetSeverity(IssueValueStringSpace, SeverityNotice),
					Clause:      "LITERAL",
					Table:       tableName,
					ExplainLine: -1,
					ExprSQL:     data,
					Message:     message,
					MessageRef:  messageRef,
					Detail:      detail,
					DetailRef:   detailRef,
				})
			}
		},
	}
	ctx.Stmt.Accept(visitor)
	return issues
}

// patternInCollector 收集 AST 中所有 PatternInExpr
type patternInCollector struct {
	patternIns []*parser.PatternInExpr
}

func (v *patternInCollector) Enter(node parser.Node) (parser.Node, bool) {
	if pie, ok := node.(*parser.PatternInExpr); ok {
		v.patternIns = append(v.patternIns, pie)
	}
	return node, false
}

func (v *patternInCollector) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// limitCollector 收集 AST 中所有 Limit
type limitCollector struct {
	limits []*parser.Limit
}

func (v *limitCollector) Enter(node parser.Node) (parser.Node, bool) {
	if l, ok := node.(*parser.Limit); ok {
		v.limits = append(v.limits, l)
	}
	return node, false
}

func (v *limitCollector) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// selectWithLimitCollector 收集 AST 中所有带 Limit 的 SelectStmt
type selectWithLimitCollector struct {
	selects []*parser.SelectStmt
}

func (v *selectWithLimitCollector) Enter(node parser.Node) (parser.Node, bool) {
	if sel, ok := node.(*parser.SelectStmt); ok && sel.Limit != nil {
		v.selects = append(v.selects, sel)
	}
	return node, false
}

func (v *selectWithLimitCollector) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// funcCallCollector 收集 AST 中所有 FuncCallExpr 并回调检查
type funcCallCollector struct {
	checkFunc func(node *parser.FuncCallExpr)
}

func (v *funcCallCollector) Enter(node parser.Node) (parser.Node, bool) {
	if fc, ok := node.(*parser.FuncCallExpr); ok && v.checkFunc != nil {
		v.checkFunc(fc)
	}
	return node, false
}

func (v *funcCallCollector) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// valueExprCollector 收集 AST 中所有 ValueExpr 并回调检查
type valueExprCollector struct {
	checkFunc func(node *parser.ValueExpr)
}

func (v *valueExprCollector) Enter(node parser.Node) (parser.Node, bool) {
	if ve, ok := node.(*parser.ValueExpr); ok && v.checkFunc != nil {
		v.checkFunc(ve)
	}
	return node, false
}

func (v *valueExprCollector) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}
