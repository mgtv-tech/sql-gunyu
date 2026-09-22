package optimizer

import (
	"fmt"
	"sort"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// WhereAuditRule WHERE 条件审计规则（从 rule_handler_where.go 迁移）
// 覆盖以下检查：
//   - no_where: SELECT 无 WHERE
//   - like_fuzzy_match: LIKE 前导通配符
//   - like_no_wildcard: LIKE 无通配符
//   - compare_null: column = NULL
//   - or_diff_table: OR 引用不同表
//   - op_on_column: 条件列上有函数/运算
//   - index_invalid_not: NOT 操作符
//   - index_invalid_op: 索引列上函数/运算失效 (需 DB)
//   - check_has_index: WHERE 未命中索引 (需 DB)
//   - check_index_val_type: 索引列值类型不匹配 (需 DB)
//   - combine_index_leftmost: 联合索引最左前缀 (需 DB)
type WhereAuditRule struct{ BaseRule }

func (r *WhereAuditRule) Name() string { return "where_audit" }
func (r *WhereAuditRule) SubRules() []string {
	return []string{
		"no_where",
		"like_fuzzy_match", "like_no_wildcard",
		"compare_null",
		"or_diff_table",
		"op_on_column",
		"index_invalid_not", "index_invalid_op",
		"check_has_index", "check_index_val_type",
		"combine_index_leftmost",
	}
}
func (r *WhereAuditRule) Requires() AnalyzerRequires { return RequiresAST }

func (r *WhereAuditRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	var indexInvalidOpIssues []*Issue
	var opOnColumnIssues []*Issue

	if ctx.IsEnabled("where_audit.no_where") {
		result.Issues = append(result.Issues, r.checkNoWhere(ctx)...)
	}

	if ctx.IsEnabled("where_audit.or_diff_table") {
		result.Issues = append(result.Issues, r.checkOrDiffTable(ctx)...)
	}

	if ctx.Stmt != nil {
		whereExprs := collectWhereExprs(ctx.Stmt)

		// DB-dependent checks
		if ctx.IsEnabled("where_audit.index_invalid_op") {
			indexInvalidOpIssues = r.checkIndexInvalidOp(ctx, whereExprs)
		}
		if ctx.IsEnabled("where_audit.check_has_index") || ctx.IsEnabled("where_audit.check_index_val_type") {
			result.Issues = append(result.Issues, r.checkWhereIndex(ctx, whereExprs)...)
		}
		if ctx.IsEnabled("where_audit.combine_index_leftmost") {
			result.Issues = append(result.Issues, r.checkCombineIndexLeftmost(ctx, whereExprs)...)
		}

		if ctx.IsEnabled("where_audit.like_fuzzy_match") || ctx.IsEnabled("where_audit.like_no_wildcard") {
			result.Issues = append(result.Issues, r.checkWhereLike(ctx, whereExprs)...)
		}
		if ctx.IsEnabled("where_audit.compare_null") {
			result.Issues = append(result.Issues, r.checkCompareNull(ctx, whereExprs)...)
		}
		if ctx.IsEnabled("where_audit.op_on_column") {
			opOnColumnIssues = r.checkOpOnColumn(ctx, whereExprs)
		}
		if ctx.IsEnabled("where_audit.index_invalid_not") {
			result.Issues = append(result.Issues, r.checkIndexInvalidNot(ctx, whereExprs)...)
		}

		// 合并同语义重复问题：优先保留 index_invalid_op，再统一写入结果
		opOnColumnIssues = suppressDuplicateWhereOpOnColumn(indexInvalidOpIssues, opOnColumnIssues)
		result.Issues = append(result.Issues, indexInvalidOpIssues...)
		result.Issues = append(result.Issues, opOnColumnIssues...)

	}

	return result
}

func suppressDuplicateWhereOpOnColumn(indexInvalidOpIssues, opOnColumnIssues []*Issue) []*Issue {
	if len(indexInvalidOpIssues) == 0 || len(opOnColumnIssues) == 0 {
		return opOnColumnIssues
	}

	issueByLocation := make(map[string]*Issue, len(indexInvalidOpIssues))
	for _, issue := range indexInvalidOpIssues {
		if issue == nil || issue.Type != IssueWhereIndexInvalidOp {
			continue
		}
		key := issue.LocationSignature()
		if key == "" {
			continue
		}
		issueByLocation[key] = issue
	}
	if len(issueByLocation) == 0 {
		return opOnColumnIssues
	}

	filtered := make([]*Issue, 0, len(opOnColumnIssues))
	for _, issue := range opOnColumnIssues {
		if issue == nil || issue.Type != IssueWhereOpOnColumn {
			filtered = append(filtered, issue)
			continue
		}

		key := issue.LocationSignature()
		existing, ok := issueByLocation[key]
		if !ok || key == "" {
			filtered = append(filtered, issue)
			continue
		}

		issueDetail := strings.TrimSpace(issue.Detail)
		if issueDetail != "" && !strings.Contains(existing.Detail, issueDetail) {
			if strings.TrimSpace(existing.Detail) == "" {
				existing.Detail = issueDetail
			} else {
				existing.Detail = existing.Detail + "; " + issueDetail
			}
		}
		existing.Suggestions = mergeSuggestions(existing.Suggestions, issue.Suggestions)
	}
	return filtered
}

// checkNoWhere SELECT 无 WHERE 检查
func (r *WhereAuditRule) checkNoWhere(ctx *AnalyzeContext) []*Issue {
	sel := getSelectStmt(ctx)
	if sel == nil {
		return nil
	}

	// 遍历所有 SELECT（包括子查询）
	visitor := &selectStmtCollector{}
	sel.Accept(visitor)

	issues := make([]*Issue, 0)

	for _, s := range visitor.selects {
		if s.Where == nil && s.From != nil && s.From.TableRefs != nil && s.From.TableRefs.Left != nil {
			tableName := extractTableNameFromNode(s.From.TableRefs.Left)
			if tableName != "" {
				severity := r.GetSeverity(IssueWhereNoWhere, SeverityWarning)
				detail, detailRef := localized(ctx, OptWhereNoWhereDetail, nil)

				if ctx.EnsureTableInfos() != nil {
					key, _ := ctx.relationKeyForName("", tableName)
					if ti := ctx.TableInfo(key); ti != nil {
						rows := ti.GetTableRows()
						threshold := ctx.Config.NoWhereRowThreshold
						args := map[string]any{"Table": tableName, "Rows": rows}
						if rows > 0 && rows < threshold {
							severity = SeverityNotice
							detail, detailRef = localized(ctx, OptWhereNoWhereSmallTableDetail, args)
						} else if rows >= threshold {
							severity = SeverityError
							detail, detailRef = localized(ctx, OptWhereNoWhereLargeTableDetail, args)
						}
					}
				}

				message, messageRef := localized(ctx, OptWhereNoWhereMessage, nil)
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySQLStyle,
					Type:        IssueWhereNoWhere,
					Severity:    severity,
					Clause:      "WHERE",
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

// checkWhereLike LIKE 前导通配符 + LIKE 无通配符
func (r *WhereAuditRule) checkWhereLike(ctx *AnalyzeContext, whereExprs []parser.ExprNode) []*Issue {
	checkFuzzy := ctx.IsEnabled("where_audit.like_fuzzy_match")
	checkNoWild := ctx.IsEnabled("where_audit.like_no_wildcard")

	var issues []*Issue
	for _, where := range whereExprs {
		walkWhereExpr(where, func(expr parser.ExprNode) {
			like, ok := expr.(*parser.PatternLikeOrIlikeExpr)
			if !ok || like.Pattern == nil {
				return
			}

			datum := evalStringFromExpr(like.Pattern)
			if datum == "" {
				return
			}

			if checkFuzzy && (datum[0] == '%' || datum[0] == '_') {
				issue := &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySQLStyle,
					Type:        IssueWhereLikeFuzzyMatch,
					Severity:    r.GetSeverity(IssueWhereLikeFuzzyMatch, SeverityWarning),
					Clause:      "WHERE",
					ExplainLine: -1,
					ExprSQL:     "LIKE " + datum,
					Message:     ctx.Localize(OptWhereLikeFuzzyMatchMessage, nil),
					MessageRef:  NewMessageRef(OptWhereLikeFuzzyMatchMessage, nil),
					Detail:      ctx.Localize(OptWhereLikeFuzzyMatchDetail, nil),
					DetailRef:   NewMessageRef(OptWhereLikeFuzzyMatchDetail, nil),
				}
				applyIssueFromExpr(issue, like.Expr, "WHERE")
				issues = append(issues, issue)
				checkFuzzy = false
			}
			if checkNoWild && !strings.Contains(datum, "%") && !strings.Contains(datum, "_") {
				issue := &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySQLStyle,
					Type:        IssueWhereLikeNoWildcard,
					Severity:    r.GetSeverity(IssueWhereLikeNoWildcard, SeverityNotice),
					Clause:      "WHERE",
					ExplainLine: -1,
					ExprSQL:     "LIKE " + datum,
					Message:     ctx.Localize(OptWhereLikeNoWildcardMessage, nil),
					MessageRef:  NewMessageRef(OptWhereLikeNoWildcardMessage, nil),
					Detail:      ctx.Localize(OptWhereLikeNoWildcardDetail, nil),
					DetailRef:   NewMessageRef(OptWhereLikeNoWildcardDetail, nil),
				}
				applyIssueFromExpr(issue, like.Expr, "WHERE")
				issues = append(issues, issue)
				checkNoWild = false
			}
		})
	}
	return issues
}

// checkCompareNull 检查 column = NULL
func (r *WhereAuditRule) checkCompareNull(ctx *AnalyzeContext, whereExprs []parser.ExprNode) []*Issue {
	var issues []*Issue

	for _, where := range whereExprs {
		walkWhereExpr(where, func(expr parser.ExprNode) {
			boe, ok := expr.(*parser.BinaryOperationExpr)
			if !ok {
				return
			}

			if boe.Op == parser.OpNullEQ {
				return
			}
			hasColumnAndNull := (parser.ExtractColumnNameL(boe.L) != "" && parser.IsNullValue(boe.R)) ||
				(parser.ExtractColumnNameL(boe.R) != "" && parser.IsNullValue(boe.L))
			if hasColumnAndNull {
				issue := &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySQLStyle,
					Type:        IssueWhereCompareNull,
					Severity:    r.GetSeverity(IssueWhereCompareNull, SeverityWarning),
					Clause:      "WHERE",
					ExplainLine: -1,
					ExprSQL:     "NULL comparison",
					Message:     ctx.Localize(OptWhereCompareNullMessage, nil),
					MessageRef:  NewMessageRef(OptWhereCompareNullMessage, nil),
					Detail:      ctx.Localize(OptWhereCompareNullDetail, nil),
					DetailRef:   NewMessageRef(OptWhereCompareNullDetail, nil),
				}
				applyIssueFromExpr(issue, boe.L, "WHERE")
				applyIssueFromExpr(issue, boe.R, "WHERE")
				issues = append(issues, issue)
			}
		})
	}
	return issues
}

// checkOrDiffTable OR 条件引用不同表
func (r *WhereAuditRule) checkOrDiffTable(ctx *AnalyzeContext) []*Issue {
	sel := getSelectStmt(ctx)
	if sel == nil || sel.Where == nil || sel.From == nil {
		return nil
	}
	stop := false

	var traverse func(node parser.ExprNode) map[string]struct{}
	traverse = func(node parser.ExprNode) map[string]struct{} {
		if stop || node == nil {
			return nil
		}
		switch tt := node.(type) {
		case *parser.ParenthesesExpr:
			return traverse(tt.Expr)
		case *parser.BinaryOperationExpr:
			if tt.Op == parser.OpLogicAnd {
				l := traverse(tt.L)
				r := traverse(tt.R)
				if stop {
					return nil
				}
				if l == nil {
					return r
				}
				if r == nil {
					return l
				}
				for k, v := range r {
					l[k] = v
				}
				return l
			} else if tt.Op == parser.OpLogicOr {
				l := traverse(tt.L)
				r := traverse(tt.R)
				if stop {
					return nil
				}
				diff := false
				if len(l) != len(r) {
					diff = true
				} else {
					for k := range l {
						if _, ok := r[k]; !ok {
							diff = true
							break
						}
					}
				}
				if diff {
					stop = true
					return nil
				}
				for k := range l {
					r[k] = struct{}{}
				}
				return r
			} else {
				cols := map[string]struct{}{}
				if l, ok := tt.L.(*parser.ColumnNameExpr); ok && l.Name.Table.L != "" {
					cols[l.Name.Table.L] = struct{}{}
				}
				if r, ok := tt.R.(*parser.ColumnNameExpr); ok && r.Name.Table.L != "" {
					cols[r.Name.Table.L] = struct{}{}
				}
				return cols
			}
		}
		return nil
	}

	// 只检查顶层 WHERE 中是否有 OR 引用不同表
	traverse(sel.Where)

	if stop {
		return []*Issue{{
			ID:          nextIssueID("AST"),
			Source:      SourceAST,
			Category:    IssueCategorySQLStyle,
			Type:        IssueWhereOrDiffTable,
			Severity:    r.GetSeverity(IssueWhereOrDiffTable, SeverityWarning),
			Clause:      "WHERE",
			Table:       extractFirstTableName(sel),
			ExplainLine: -1,
			Message:     ctx.Localize(OptWhereOrDiffTableMessage, nil),
			MessageRef:  NewMessageRef(OptWhereOrDiffTableMessage, nil),
			Detail:      ctx.Localize(OptWhereOrDiffTableDetail, nil),
			DetailRef:   NewMessageRef(OptWhereOrDiffTableDetail, nil),
		}}
	}
	return nil
}

// checkOpOnColumn 条件列上有函数/运算
func (r *WhereAuditRule) checkOpOnColumn(ctx *AnalyzeContext, whereExprs []parser.ExprNode) []*Issue {
	var issues []*Issue

	for _, where := range whereExprs {
		walkWhereExpr(where, func(expr parser.ExprNode) {
			switch tt := expr.(type) {
			case *parser.FuncCallExpr:
				for _, arg := range tt.Args {
					if col, ok := arg.(*parser.ColumnNameExpr); ok {
						args := map[string]any{"Column": col.Name.GetColumnNameO()}
						issue := &Issue{
							ID:          nextIssueID("AST"),
							Source:      SourceAST,
							Category:    IssueCategorySQLStyle,
							Type:        IssueWhereOpOnColumn,
							Severity:    r.GetSeverity(IssueWhereOpOnColumn, SeverityNotice),
							Clause:      "WHERE",
							ExplainLine: -1,
							Message:     ctx.Localize(OptWhereOpOnColumnMessage, args),
							MessageRef:  NewMessageRef(OptWhereOpOnColumnMessage, args),
							Detail:      ctx.Localize(OptWhereOpOnColumnDetail, args),
							DetailRef:   NewMessageRef(OptWhereOpOnColumnDetail, args),
						}
						applyIssueFromExpr(issue, col, "WHERE")
						issues = append(issues, issue)
						return
					}
				}
			case *parser.BinaryOperationExpr:
				if !noUseIndexBinaryOp(tt.Op) {
					return
				}
				var colName string
				var colExpr *parser.ColumnNameExpr
				if col, ok := tt.L.(*parser.ColumnNameExpr); ok {
					colName = col.Name.GetColumnNameO()
					colExpr = col
				} else if col, ok := tt.R.(*parser.ColumnNameExpr); ok {
					colName = col.Name.GetColumnNameO()
					colExpr = col
				}
				if colName != "" {
					args := map[string]any{"Column": colName}
					issue := &Issue{
						ID:          nextIssueID("AST"),
						Source:      SourceAST,
						Category:    IssueCategorySQLStyle,
						Type:        IssueWhereOpOnColumn,
						Severity:    r.GetSeverity(IssueWhereOpOnColumn, SeverityNotice),
						Clause:      "WHERE",
						ExplainLine: -1,
						Message:     ctx.Localize(OptWhereOpOnColumnMessage, args),
						MessageRef:  NewMessageRef(OptWhereOpOnColumnMessage, args),
						Detail:      ctx.Localize(OptWhereOpOnColumnDetail, args),
						DetailRef:   NewMessageRef(OptWhereOpOnColumnDetail, args),
					}
					applyIssueFromExpr(issue, colExpr, "WHERE")
					issues = append(issues, issue)
				}
			case *parser.UnaryOperationExpr:
				if !noUseIndexUnaryOp(tt.Op) {
					return
				}
				if col, ok := tt.V.(*parser.ColumnNameExpr); ok {
					args := map[string]any{"Column": col.Name.GetColumnNameO()}
					issue := &Issue{
						ID:          nextIssueID("AST"),
						Source:      SourceAST,
						Category:    IssueCategorySQLStyle,
						Type:        IssueWhereOpOnColumn,
						Severity:    r.GetSeverity(IssueWhereOpOnColumn, SeverityNotice),
						Clause:      "WHERE",
						ExplainLine: -1,
						Message:     ctx.Localize(OptWhereOpOnColumnMessage, args),
						MessageRef:  NewMessageRef(OptWhereOpOnColumnMessage, args),
						Detail:      ctx.Localize(OptWhereOpOnColumnDetail, args),
						DetailRef:   NewMessageRef(OptWhereOpOnColumnDetail, args),
					}
					applyIssueFromExpr(issue, col, "WHERE")
					issues = append(issues, issue)
				}
			}
		})
	}
	return issues
}

// checkIndexInvalidNot NOT 操作符检查
func (r *WhereAuditRule) checkIndexInvalidNot(ctx *AnalyzeContext, whereExprs []parser.ExprNode) []*Issue {
	var issues []*Issue
	found := false

	for _, where := range whereExprs {
		if found {
			break
		}
		walkWhereExpr(where, func(expr parser.ExprNode) {
			if found {
				return
			}
			switch tt := expr.(type) {
			case *parser.BetweenExpr:
				if tt.Not {
					found = true
				}
			case *parser.ExistsSubqueryExpr:
				if tt.Not {
					found = true
				}
			case *parser.PatternInExpr:
				if tt.Not {
					found = true
				}
			case *parser.PatternLikeOrIlikeExpr:
				if tt.Not {
					found = true
				}
			case *parser.PatternRegexpExpr:
				if tt.Not {
					found = true
				}
			}
		})
	}

	if found {
		tableName := ""
		if sel := getSelectStmt(ctx); sel != nil {
			tableName = extractFirstTableName(sel)
		}
		issues = append(issues, &Issue{
			ID:          nextIssueID("AST"),
			Source:      SourceAST,
			Category:    IssueCategorySQLStyle,
			Type:        IssueWhereIndexInvalidNot,
			Severity:    r.GetSeverity(IssueWhereIndexInvalidNot, SeverityNotice),
			Clause:      "WHERE",
			Table:       tableName,
			ExplainLine: -1,
			Message:     ctx.Localize(OptWhereIndexInvalidNotMessage, nil),
			MessageRef:  NewMessageRef(OptWhereIndexInvalidNotMessage, nil),
			Detail:      ctx.Localize(OptWhereIndexInvalidNotDetail, nil),
			DetailRef:   NewMessageRef(OptWhereIndexInvalidNotDetail, nil),
		})
	}
	return issues
}

// checkIndexInvalidOp 索引列上函数/运算导致索引失效（需要 DB）
func (r *WhereAuditRule) checkIndexInvalidOp(ctx *AnalyzeContext, whereExprs []parser.ExprNode) []*Issue {
	if ctx.Stmt == nil || ctx.EnsureTableInfos() == nil {
		return nil
	}

	var issues []*Issue

	addResultIfIndexCol := func(col *parser.ColumnNameExpr) bool {
		ti := getTableInfoForColumn(ctx, col)
		if ti == nil {
			return false
		}
		if isIndexColumn(ti, col.Name.GetColumnNameL()) {
			args := map[string]any{"Column": col.Name.GetColumnNameO()}
			issue := &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategoryIndex,
				Type:        IssueWhereIndexInvalidOp,
				Severity:    r.GetSeverity(IssueWhereIndexInvalidOp, SeverityWarning),
				Clause:      "WHERE",
				ExplainLine: -1,
				Message:     ctx.Localize(OptWhereIndexInvalidOpMessage, args),
				MessageRef:  NewMessageRef(OptWhereIndexInvalidOpMessage, args),
				Detail:      ctx.Localize(OptWhereIndexInvalidOpDetail, args),
				DetailRef:   NewMessageRef(OptWhereIndexInvalidOpDetail, args),
			}
			applyIssueFromExpr(issue, col, "WHERE")
			issues = append(issues, issue)
			return true
		}
		return false
	}

	for _, where := range whereExprs {
		walkWhereExpr(where, func(expr parser.ExprNode) {
			switch tt := expr.(type) {
			case *parser.FuncCallExpr:
				for _, arg := range tt.Args {
					if col, ok := arg.(*parser.ColumnNameExpr); ok {
						addResultIfIndexCol(col)
						return
					}
				}
			case *parser.BinaryOperationExpr:
				if !noUseIndexBinaryOp(tt.Op) {
					return
				}
				if col, ok := tt.L.(*parser.ColumnNameExpr); ok {
					addResultIfIndexCol(col)
					return
				}
				if col, ok := tt.R.(*parser.ColumnNameExpr); ok {
					addResultIfIndexCol(col)
					return
				}
			case *parser.UnaryOperationExpr:
				if !noUseIndexUnaryOp(tt.Op) {
					return
				}
				if col, ok := tt.V.(*parser.ColumnNameExpr); ok {
					addResultIfIndexCol(col)
				}
			}
		})
	}
	return issues
}

// checkWhereIndex WHERE 条件是否命中索引 + 索引列值类型不匹配（需要 DB）
func (r *WhereAuditRule) checkWhereIndex(ctx *AnalyzeContext, whereExprs []parser.ExprNode) []*Issue {
	if ctx.Stmt == nil || ctx.EnsureTableInfos() == nil {
		return nil
	}

	checkHasIndex := ctx.IsEnabled("where_audit.check_has_index")
	checkValType := ctx.IsEnabled("where_audit.check_index_val_type")
	// 避免与动态规则 table_index 重复告警：
	// 当 EXPLAIN 可用且 table_index 启用时，where_audit 不再执行 check_has_index，
	// 仅保留索引列值类型检查（check_index_val_type）。
	if checkHasIndex && ctx.HasExplain() && ctx.IsEnabled("table_index") {
		checkHasIndex = false
	}

	var issues []*Issue

	getTable := func(col *parser.ColumnNameExpr) *db.TableInfo {
		return getTableInfoForColumn(ctx, col)
	}

	checkColValType := func(colExpr *parser.ColumnNameExpr, value parser.ExprNode) {
		if colExpr == nil || value == nil {
			return
		}
		table := getTable(colExpr)
		if table == nil {
			return
		}
		col := table.GetColumn(colExpr.Name.GetColumnNameL())
		if col == nil {
			return
		}

		if v, ok := value.(*parser.ValueExpr); ok {
			if !indexColDTCmpValue(col.DataType, v) {
				tp := v.GetType()
				valueTypeStr := ""
				if tp != nil {
					valueTypeStr = fmt.Sprintf("%d", tp.Tp)
				}
				args := map[string]any{
					"ColumnName": col.Name,
					"ColumnType": col.DataType,
					"ValueType":  valueTypeStr,
				}
				issue := &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategoryIndex,
					Type:        IssueWhereCheckIndexValType,
					Severity:    r.GetSeverity(IssueWhereCheckIndexValType, SeverityWarning),
					Clause:      "WHERE",
					ExplainLine: -1,
					Message:     ctx.Localize(OptWhereCheckIndexValTypeMessage, args),
					MessageRef:  NewMessageRef(OptWhereCheckIndexValTypeMessage, args),
					Detail:      ctx.Localize(OptWhereCheckIndexValTypeDetail, args),
					DetailRef:   NewMessageRef(OptWhereCheckIndexValTypeDetail, args),
				}
				applyIssueFromExpr(issue, colExpr, "WHERE")
				issues = append(issues, issue)
			}
		} else if colB, ok := value.(*parser.ColumnNameExpr); ok {
			tableB := getTable(colB)
			if tableB == nil {
				return
			}
			colBMeta := tableB.GetColumn(colB.Name.GetColumnNameL())
			if colBMeta == nil {
				return
			}
			if !indexColDTCmpColDT(col.DataType, colBMeta.DataType) {
				args := map[string]any{
					"ColumnName": col.Name,
					"ColumnType": col.DataType,
					"ValueType":  colBMeta.DataType,
				}
				issue := &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategoryIndex,
					Type:        IssueWhereCheckIndexValType,
					Severity:    r.GetSeverity(IssueWhereCheckIndexValType, SeverityWarning),
					Clause:      "WHERE",
					ExplainLine: -1,
					Message:     ctx.Localize(OptWhereCheckIndexValTypeMessage, args),
					MessageRef:  NewMessageRef(OptWhereCheckIndexValTypeMessage, args),
					Detail:      ctx.Localize(OptWhereCheckIndexValTypeDetail, args),
					DetailRef:   NewMessageRef(OptWhereCheckIndexValTypeDetail, args),
				}
				applyIssueFromExpr(issue, colExpr, "WHERE")
				applyIssueFromExpr(issue, colB, "WHERE")
				issues = append(issues, issue)
			}
		}
	}

	var checkTypes func(node parser.ExprNode)
	checkTypes = func(node parser.ExprNode) {
		if node == nil {
			return
		}
		switch tt := node.(type) {
		case *parser.BinaryOperationExpr:
			switch tt.Op {
			case parser.OpLogicAnd, parser.OpLogicOr:
				checkTypes(tt.L)
				checkTypes(tt.R)
			default:
				if col, ok := tt.L.(*parser.ColumnNameExpr); ok {
					checkColValType(col, tt.R)
				}
				if col, ok := tt.R.(*parser.ColumnNameExpr); ok {
					checkColValType(col, tt.L)
				}
			}
		case *parser.ParenthesesExpr:
			checkTypes(tt.Expr)
		}
	}

	// checkColHasIndex 检查列是否命中指定表的索引
	checkColHasIndex := func(expr parser.ExprNode, tableNameL string) bool {
		col, ok := expr.(*parser.ColumnNameExpr)
		if !ok {
			return false
		}
		if !columnBelongsToTable(ctx, col, tableNameL) {
			return false
		}
		ti := getTable(col)
		if ti == nil {
			return false
		}
		return len(ti.GetIndexMetasByFirstCol(col.Name.GetColumnNameL())) > 0
	}

	// unknownQualifiedColumn 返回“带表限定但无法解析到任何表”的列名（保守处理）
	unknownQualifiedColumn := func(expr parser.ExprNode) (string, bool) {
		col, ok := expr.(*parser.ColumnNameExpr)
		if !ok || col == nil || col.Name == nil {
			return "", false
		}
		if getTableInfoForColumn(ctx, col) != nil {
			return "", false
		}
		if col.Name.GetTableNameL() == "" && col.Name.GetResolvedPhysicalTableNameL() == "" && col.Name.GetOriginalTableNameL() == "" {
			return "", false
		}
		return col.Name.GetColumnNameL(), true
	}

	// checkIndexForTable 按物理表递归检查索引覆盖
	// 当节点不包含目标表的列时返回 true（与此表无关，不影响判断）
	// 第二个返回值为未命中索引的列名列表
	var checkIndexForTable func(node parser.ExprNode, tableNameL string) (bool, []string)
	checkIndexForTable = func(node parser.ExprNode, tableNameL string) (bool, []string) {
		if node == nil {
			return true, nil
		}
		switch tt := node.(type) {
		case *parser.BinaryOperationExpr:
			switch tt.Op {
			case parser.OpLogicAnd:
				lOK, lCols := checkIndexForTable(tt.L, tableNameL)
				rOK, rCols := checkIndexForTable(tt.R, tableNameL)
				if lOK || rOK {
					return true, nil
				}
				return false, append(lCols, rCols...)
			case parser.OpLogicOr:
				lOK, lCols := checkIndexForTable(tt.L, tableNameL)
				rOK, rCols := checkIndexForTable(tt.R, tableNameL)
				if lOK && rOK {
					return true, nil
				}
				var cols []string
				if !lOK {
					cols = append(cols, lCols...)
				}
				if !rOK {
					cols = append(cols, rCols...)
				}
				return false, cols
			default:
				lHit := checkColHasIndex(tt.L, tableNameL)
				rHit := checkColHasIndex(tt.R, tableNameL)
				if lHit || rHit {
					return true, nil
				}
				if colName, unknown := unknownQualifiedColumn(tt.L); unknown {
					return false, []string{colName}
				}
				if colName, unknown := unknownQualifiedColumn(tt.R); unknown {
					return false, []string{colName}
				}
				// 此节点无目标表的列 → 与此表无关
				lCol, lIsCol := tt.L.(*parser.ColumnNameExpr)
				rCol, rIsCol := tt.R.(*parser.ColumnNameExpr)
				lBelongs := lIsCol && columnBelongsToTable(ctx, lCol, tableNameL)
				rBelongs := rIsCol && columnBelongsToTable(ctx, rCol, tableNameL)
				if !lBelongs && !rBelongs {
					return true, nil
				}
				var cols []string
				if lBelongs {
					cols = append(cols, lCol.Name.GetColumnNameL())
				}
				if rBelongs {
					cols = append(cols, rCol.Name.GetColumnNameL())
				}
				return false, cols
			}
		case *parser.PatternLikeOrIlikeExpr:
			if checkColHasIndex(tt.Expr, tableNameL) {
				return true, nil
			}
			if col, ok := tt.Expr.(*parser.ColumnNameExpr); ok && columnBelongsToTable(ctx, col, tableNameL) {
				return false, []string{col.Name.GetColumnNameL()}
			}
			if colName, unknown := unknownQualifiedColumn(tt.Expr); unknown {
				return false, []string{colName}
			}
			return true, nil
		case *parser.PatternInExpr:
			if checkColHasIndex(tt.Expr, tableNameL) {
				return true, nil
			}
			if col, ok := tt.Expr.(*parser.ColumnNameExpr); ok && columnBelongsToTable(ctx, col, tableNameL) {
				return false, []string{col.Name.GetColumnNameL()}
			}
			if colName, unknown := unknownQualifiedColumn(tt.Expr); unknown {
				return false, []string{colName}
			}
			return true, nil
		case *parser.BetweenExpr:
			if checkColHasIndex(tt.Expr, tableNameL) {
				return true, nil
			}
			if col, ok := tt.Expr.(*parser.ColumnNameExpr); ok && columnBelongsToTable(ctx, col, tableNameL) {
				return false, []string{col.Name.GetColumnNameL()}
			}
			if colName, unknown := unknownQualifiedColumn(tt.Expr); unknown {
				return false, []string{colName}
			}
			return true, nil
		case *parser.IsNullExpr:
			if checkColHasIndex(tt.Expr, tableNameL) {
				return true, nil
			}
			if col, ok := tt.Expr.(*parser.ColumnNameExpr); ok && columnBelongsToTable(ctx, col, tableNameL) {
				return false, []string{col.Name.GetColumnNameL()}
			}
			if colName, unknown := unknownQualifiedColumn(tt.Expr); unknown {
				return false, []string{colName}
			}
			return true, nil
		case *parser.ParenthesesExpr:
			return checkIndexForTable(tt.Expr, tableNameL)
		}
		return true, nil
	}

	if checkHasIndex {
		phyTables := collectPhyTablesWithWhere(ctx.Stmt)
		for _, pt := range phyTables {
			key, ok := ctx.relationKeyForName(pt.DatabaseL, pt.TableNameL)
			if !ok {
				continue
			}
			ti := ctx.TableInfo(key)
			if ti == nil {
				continue
			}
			if ok, noIdxCols := checkIndexForTable(pt.Where, pt.TableNameL); !ok {
				// 去重并排序列名
				seen := make(map[string]struct{}, len(noIdxCols))
				unique := noIdxCols[:0]
				for _, c := range noIdxCols {
					if _, dup := seen[c]; !dup {
						seen[c] = struct{}{}
						unique = append(unique, c)
					}
				}
				sort.Strings(unique)
				args := map[string]any{"Table": pt.TableNameL, "Columns": strings.Join(unique, ", ")}
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Clause:      "WHERE",
					Database:    key.Database,
					Table:       pt.TableNameL,
					Columns:     unique,
					Category:    IssueCategoryIndex,
					Type:        IssueWhereCheckHasIndex,
					Severity:    r.GetSeverity(IssueWhereCheckHasIndex, SeverityWarning),
					ExplainLine: -1,
					Message:     ctx.Localize(OptWhereCheckHasIndexMessage, args),
					MessageRef:  NewMessageRef(OptWhereCheckHasIndexMessage, args),
					Detail:      ctx.Localize(OptWhereCheckHasIndexDetail, args),
					DetailRef:   NewMessageRef(OptWhereCheckHasIndexDetail, args),
				})
			}
		}
	}

	if checkValType {
		for _, where := range whereExprs {
			checkTypes(where)
		}
	}
	return issues
}

// checkCombineIndexLeftmost 联合索引最左前缀检查（需要 DB）
func (r *WhereAuditRule) checkCombineIndexLeftmost(ctx *AnalyzeContext, whereExprs []parser.ExprNode) []*Issue {
	if ctx.Stmt == nil || ctx.EnsureTableInfos() == nil {
		return nil
	}
	tableName := ""
	if sel := getSelectStmt(ctx); sel != nil {
		tableName = extractFirstTableName(sel)
	}

	// 收集 WHERE 中的所有条件表达式
	if len(whereExprs) == 0 {
		return nil
	}

	type matchCombineIndexInfoCol struct {
		Pos   int
		Col   string
		Match bool
	}

	type matchCombineIndexInfo struct {
		IndexName string
		Cols      []*matchCombineIndexInfoCol
	}

	lookupCompositeIndex := func(col *parser.ColumnNameExpr) []*db.TableIndexMeta {
		ti := getTableInfoForColumn(ctx, col)
		if ti == nil {
			return nil
		}
		return getCompositeIndexes(ti, col.Name.GetColumnNameL())
	}

	indexColPos := func(idx *db.TableIndexMeta, colNameL string) int {
		for i, col := range idx.Columns {
			if strings.EqualFold(col.ColumnNameL, colNameL) || strings.EqualFold(col.ColumnName, colNameL) {
				return i
			}
		}
		return -1
	}

	var issues []*Issue

	for _, where := range whereExprs {
		// 收集 WHERE 中的顶层条件表达式
		exprs := collectTopLevelExprs(where)

		matchCombineIndex := map[string]*matchCombineIndexInfo{}

		addMatchedIndex := func(idx *db.TableIndexMeta, pos int, colName string, match bool) {
			key := idx.Name
			info, ok := matchCombineIndex[key]
			if !ok {
				info = &matchCombineIndexInfo{
					IndexName: idx.Name,
				}
			}
			info.Cols = append(info.Cols, &matchCombineIndexInfoCol{
				Pos:   pos,
				Col:   colName,
				Match: match,
			})
			matchCombineIndex[key] = info
		}

		processCol := func(col *parser.ColumnNameExpr, matched bool) {
			for _, idx := range lookupCompositeIndex(col) {
				pos := indexColPos(idx, col.Name.GetColumnNameL())
				if pos >= 0 {
					addMatchedIndex(idx, pos, col.Name.GetColumnNameO(), matched)
				}
			}
		}

		for _, exprNode := range exprs {
			switch tt := exprNode.(type) {
			case *parser.BinaryOperationExpr:
				_, lIsCol := tt.L.(*parser.ColumnNameExpr)
				_, rIsCol := tt.R.(*parser.ColumnNameExpr)
				// 跳过列对列比较（如 a.col1 = b.col2），通常无法使用索引
				if lIsCol && rIsCol {
					continue
				}
				if col, ok := tt.L.(*parser.ColumnNameExpr); ok {
					matched := tt.Op != parser.OpNE && tt.Op != parser.OpNot && tt.Op != parser.OpNot2
					processCol(col, matched)
				}
				if col, ok := tt.R.(*parser.ColumnNameExpr); ok {
					matched := tt.Op != parser.OpNE && tt.Op != parser.OpNot && tt.Op != parser.OpNot2
					processCol(col, matched)
				}
			case *parser.PatternLikeOrIlikeExpr:
				if col, ok := tt.Expr.(*parser.ColumnNameExpr); ok {
					matched := true
					if tt.Not {
						matched = false
					} else {
						datum := evalStringFromExpr(tt.Pattern)
						if len(datum) > 0 && (datum[0] == '%' || datum[0] == '_') {
							matched = false
						}
					}
					processCol(col, matched)
				}
			case *parser.PatternInExpr:
				if col, ok := tt.Expr.(*parser.ColumnNameExpr); ok {
					processCol(col, !tt.Not)
				}
			case *parser.BetweenExpr:
				if col, ok := tt.Expr.(*parser.ColumnNameExpr); ok {
					processCol(col, !tt.Not)
				}
			case *parser.IsNullExpr:
				if col, ok := tt.Expr.(*parser.ColumnNameExpr); ok {
					processCol(col, !tt.Not)
				}
			}
		}

		// 分析匹配结果
		matchPos0Indexes := []*matchCombineIndexInfo{}
		matchPosNot0Indexes := []*matchCombineIndexInfo{}
		matchPos0NotEqIndexes := []*matchCombineIndexInfo{}

		for _, idx := range matchCombineIndex {
			// 按 Pos 排序
			sort.Slice(idx.Cols, func(i, j int) bool {
				return idx.Cols[i].Pos < idx.Cols[j].Pos
			})
			if idx.Cols[0].Pos != 0 {
				matchPosNot0Indexes = append(matchPosNot0Indexes, idx)
			} else {
				matchPos0Indexes = append(matchPos0Indexes, idx)
				if !idx.Cols[0].Match {
					matchPos0NotEqIndexes = append(matchPos0NotEqIndexes, idx)
				}
			}
		}

		if len(matchPos0NotEqIndexes) > 0 && len(matchPos0NotEqIndexes) == len(matchPos0Indexes) {
			issues = append(issues, &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategoryIndex,
				Type:        IssueWhereCombineIndexLeft,
				Severity:    r.GetSeverity(IssueWhereCombineIndexLeft, SeverityWarning),
				Clause:      "WHERE",
				Table:       tableName,
				ExplainLine: -1,
				Message:     ctx.Localize(OptWhereCombineIndexLeftNotEqMessage, nil),
				MessageRef:  NewMessageRef(OptWhereCombineIndexLeftNotEqMessage, nil),
				Detail:      ctx.Localize(OptWhereCombineIndexLeftNotEqDetail, nil),
				DetailRef:   NewMessageRef(OptWhereCombineIndexLeftNotEqDetail, nil),
			})
		}
		if len(matchPosNot0Indexes) > 0 && len(matchPos0Indexes) == 0 {
			issues = append(issues, &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategoryIndex,
				Type:        IssueWhereCombineIndexLeft,
				Severity:    r.GetSeverity(IssueWhereCombineIndexLeft, SeverityWarning),
				Clause:      "WHERE",
				Table:       tableName,
				ExplainLine: -1,
				Message:     ctx.Localize(OptWhereCombineIndexLeftMessage, nil),
				MessageRef:  NewMessageRef(OptWhereCombineIndexLeftMessage, nil),
				Detail:      ctx.Localize(OptWhereCombineIndexLeftDetail, nil),
				DetailRef:   NewMessageRef(OptWhereCombineIndexLeftDetail, nil),
			})
		}
	}
	return issues
}

// selectStmtCollector 收集 AST 中所有 SelectStmt
type selectStmtCollector struct {
	selects []*parser.SelectStmt
}

func (v *selectStmtCollector) Enter(node parser.Node) (parser.Node, bool) {
	if sel, ok := node.(*parser.SelectStmt); ok {
		v.selects = append(v.selects, sel)
	}
	return node, false
}

func (v *selectStmtCollector) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// collectTopLevelExprs 收集 WHERE 表达式中 AND 连接的顶层条件
// 只展开 AND，不展开 OR：OR 分支中的列不能被视为同时满足联合索引最左前缀
func collectTopLevelExprs(node parser.ExprNode) []parser.ExprNode {
	if node == nil {
		return nil
	}
	switch tt := node.(type) {
	case *parser.BinaryOperationExpr:
		switch tt.Op {
		case parser.OpLogicAnd:
			return append(collectTopLevelExprs(tt.L), collectTopLevelExprs(tt.R)...)
		default:
			return []parser.ExprNode{tt}
		}
	case *parser.PatternLikeOrIlikeExpr:
		return []parser.ExprNode{tt}
	case *parser.PatternInExpr:
		return []parser.ExprNode{tt}
	case *parser.BetweenExpr:
		return []parser.ExprNode{tt}
	case *parser.IsNullExpr:
		return []parser.ExprNode{tt}
	case *parser.ParenthesesExpr:
		return collectTopLevelExprs(tt.Expr)
	}
	return nil
}
