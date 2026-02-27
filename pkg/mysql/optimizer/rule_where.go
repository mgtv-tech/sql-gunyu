package optimizer

import (
	"fmt"
	"sort"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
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

	if ctx.IsEnabled("where_audit.no_where") {
		result.Issues = append(result.Issues, r.checkNoWhere(ctx)...)
	}

	if ctx.IsEnabled("where_audit.or_diff_table") {
		result.Issues = append(result.Issues, r.checkOrDiffTable(ctx)...)
	}

	if ctx.Stmt != nil {
		whereExprs := collectWhereExprs(ctx.Stmt)
		if ctx.IsEnabled("where_audit.like_fuzzy_match") || ctx.IsEnabled("where_audit.like_no_wildcard") {
			result.Issues = append(result.Issues, r.checkWhereLike(ctx, whereExprs)...)
		}
		if ctx.IsEnabled("where_audit.compare_null") {
			result.Issues = append(result.Issues, r.checkCompareNull(ctx, whereExprs)...)
		}
		if ctx.IsEnabled("where_audit.op_on_column") {
			result.Issues = append(result.Issues, r.checkOpOnColumn(ctx, whereExprs)...)
		}
		if ctx.IsEnabled("where_audit.index_invalid_not") {
			result.Issues = append(result.Issues, r.checkIndexInvalidNot(ctx, whereExprs)...)
		}

		// DB-dependent checks
		if ctx.IsEnabled("where_audit.index_invalid_op") {
			result.Issues = append(result.Issues, r.checkIndexInvalidOp(ctx, whereExprs)...)
		}
		if ctx.IsEnabled("where_audit.check_has_index") || ctx.IsEnabled("where_audit.check_index_val_type") {
			result.Issues = append(result.Issues, r.checkWhereIndex(ctx, whereExprs)...)
		}
		if ctx.IsEnabled("where_audit.combine_index_leftmost") {
			result.Issues = append(result.Issues, r.checkCombineIndexLeftmost(ctx, whereExprs)...)
		}
	}

	return result
}

// checkNoWhere SELECT 无 WHERE 检查
func (r *WhereAuditRule) checkNoWhere(ctx *AnalyzeContext) []*Issue {
	sel := getSelectStmt(ctx)
	if sel == nil {
		return nil
	}

	lang := ctx.Language

	// 遍历所有 SELECT（包括子查询）
	visitor := &selectStmtCollector{}
	sel.Accept(visitor)

	for _, s := range visitor.selects {
		if s.Where == nil && s.From != nil && s.From.TableRefs != nil && s.From.TableRefs.Left != nil {
			tableName := extractTableNameFromNode(s.From.TableRefs.Left)
			if tableName != "" {
				severity := r.GetSeverity(IssueWhereNoWhere, SeverityWarning)
				detail := locale.Localize(lang, OptWhereNoWhereDetail, nil)

				if ctx.TableInfos != nil {
					tableNameL := strings.ToLower(tableName)
					if ti := ctx.GetTableInfo(tableNameL); ti != nil {
						rows := ti.GetTableRows()
						threshold := ctx.Config.NoWhereRowThreshold
						args := map[string]any{"Table": tableName, "Rows": rows}
						if rows > 0 && rows < threshold {
							severity = SeverityNotice
							detail = locale.Localize(lang, OptWhereNoWhereSmallTableDetail, args)
						} else if rows >= threshold {
							severity = SeverityError
							detail = locale.Localize(lang, OptWhereNoWhereLargeTableDetail, args)
						}
					}
				}

				return []*Issue{{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySQLStyle,
					Type:        IssueWhereNoWhere,
					Severity:    severity,
					Table:       tableName,
					ExplainLine: -1,
					Message:     locale.Localize(lang, OptWhereNoWhereMessage, nil),
					Detail:      detail,
				}}
			}
		}
	}
	return nil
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
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySQLStyle,
					Type:        IssueWhereLikeFuzzyMatch,
					Severity:    r.GetSeverity(IssueWhereLikeFuzzyMatch, SeverityWarning),
					ExplainLine: -1,
					Message:     locale.Localize(ctx.Language, OptWhereLikeFuzzyMatchMessage, nil),
					Detail:      locale.Localize(ctx.Language, OptWhereLikeFuzzyMatchDetail, nil),
				})
				checkFuzzy = false
			}
			if checkNoWild && !strings.Contains(datum, "%") && !strings.Contains(datum, "_") {
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySQLStyle,
					Type:        IssueWhereLikeNoWildcard,
					Severity:    r.GetSeverity(IssueWhereLikeNoWildcard, SeverityNotice),
					ExplainLine: -1,
					Message:     locale.Localize(ctx.Language, OptWhereLikeNoWildcardMessage, nil),
					Detail:      locale.Localize(ctx.Language, OptWhereLikeNoWildcardDetail, nil),
				})
				checkNoWild = false
			}
		})
	}
	return issues
}

// checkCompareNull 检查 column = NULL
func (r *WhereAuditRule) checkCompareNull(ctx *AnalyzeContext, whereExprs []parser.ExprNode) []*Issue {
	lang := ctx.Language
	var issues []*Issue

	for _, where := range whereExprs {
		walkWhereExpr(where, func(expr parser.ExprNode) {
			boe, ok := expr.(*parser.BinaryOperationExpr)
			if !ok {
				return
			}

			var val *parser.ValueExpr
			_, isColL := boe.L.(*parser.ColumnNameExpr)
			if !isColL {
				_, isColR := boe.R.(*parser.ColumnNameExpr)
				if !isColR {
					return
				}
				if v, ok := boe.L.(*parser.ValueExpr); ok {
					val = v
				}
			} else {
				if v, ok := boe.R.(*parser.ValueExpr); ok {
					val = v
				}
			}
			if val != nil {
				tp := val.GetType()
				if tp != nil && tp.Tp == parser.TypeNull {
					issues = append(issues, &Issue{
						ID:          nextIssueID("AST"),
						Source:      SourceAST,
						Category:    IssueCategorySQLStyle,
						Type:        IssueWhereCompareNull,
						Severity:    r.GetSeverity(IssueWhereCompareNull, SeverityWarning),
						ExplainLine: -1,
						Message:     locale.Localize(lang, OptWhereCompareNullMessage, nil),
						Detail:      locale.Localize(lang, OptWhereCompareNullDetail, nil),
					})
				}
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

	lang := ctx.Language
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
			ExplainLine: -1,
			Message:     locale.Localize(lang, OptWhereOrDiffTableMessage, nil),
			Detail:      locale.Localize(lang, OptWhereOrDiffTableDetail, nil),
		}}
	}
	return nil
}

// checkOpOnColumn 条件列上有函数/运算
func (r *WhereAuditRule) checkOpOnColumn(ctx *AnalyzeContext, whereExprs []parser.ExprNode) []*Issue {
	lang := ctx.Language
	var issues []*Issue

	for _, where := range whereExprs {
		walkWhereExpr(where, func(expr parser.ExprNode) {
			switch tt := expr.(type) {
			case *parser.FuncCallExpr:
				for _, arg := range tt.Args {
					if col, ok := arg.(*parser.ColumnNameExpr); ok {
						args := map[string]any{"Column": col.Name.Name.O}
						issues = append(issues, &Issue{
							ID:          nextIssueID("AST"),
							Source:      SourceAST,
							Category:    IssueCategorySQLStyle,
							Type:        IssueWhereOpOnColumn,
							Severity:    r.GetSeverity(IssueWhereOpOnColumn, SeverityNotice),
							ExplainLine: -1,
							Message:     locale.Localize(lang, OptWhereOpOnColumnMessage, args),
							Detail:      locale.Localize(lang, OptWhereOpOnColumnDetail, args),
						})
						return
					}
				}
			case *parser.BinaryOperationExpr:
				if !noUseIndexBinaryOp(tt.Op) {
					return
				}
				var colName string
				if col, ok := tt.L.(*parser.ColumnNameExpr); ok {
					colName = col.Name.Name.O
				} else if col, ok := tt.R.(*parser.ColumnNameExpr); ok {
					colName = col.Name.Name.O
				}
				if colName != "" {
					args := map[string]any{"Column": colName}
					issues = append(issues, &Issue{
						ID:          nextIssueID("AST"),
						Source:      SourceAST,
						Category:    IssueCategorySQLStyle,
						Type:        IssueWhereOpOnColumn,
						Severity:    r.GetSeverity(IssueWhereOpOnColumn, SeverityNotice),
						ExplainLine: -1,
						Message:     locale.Localize(lang, OptWhereOpOnColumnMessage, args),
						Detail:      locale.Localize(lang, OptWhereOpOnColumnDetail, args),
					})
				}
			case *parser.UnaryOperationExpr:
				if !noUseIndexUnaryOp(tt.Op) {
					return
				}
				if col, ok := tt.V.(*parser.ColumnNameExpr); ok {
					args := map[string]any{"Column": col.Name.Name.O}
					issues = append(issues, &Issue{
						ID:          nextIssueID("AST"),
						Source:      SourceAST,
						Category:    IssueCategorySQLStyle,
						Type:        IssueWhereOpOnColumn,
						Severity:    r.GetSeverity(IssueWhereOpOnColumn, SeverityNotice),
						ExplainLine: -1,
						Message:     locale.Localize(lang, OptWhereOpOnColumnMessage, args),
						Detail:      locale.Localize(lang, OptWhereOpOnColumnDetail, args),
					})
				}
			}
		})
	}
	return issues
}

// checkIndexInvalidNot NOT 操作符检查
func (r *WhereAuditRule) checkIndexInvalidNot(ctx *AnalyzeContext, whereExprs []parser.ExprNode) []*Issue {
	lang := ctx.Language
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
		issues = append(issues, &Issue{
			ID:          nextIssueID("AST"),
			Source:      SourceAST,
			Category:    IssueCategorySQLStyle,
			Type:        IssueWhereIndexInvalidNot,
			Severity:    r.GetSeverity(IssueWhereIndexInvalidNot, SeverityNotice),
			ExplainLine: -1,
			Message:     locale.Localize(lang, OptWhereIndexInvalidNotMessage, nil),
			Detail:      locale.Localize(lang, OptWhereIndexInvalidNotDetail, nil),
		})
	}
	return issues
}

// checkIndexInvalidOp 索引列上函数/运算导致索引失效（需要 DB）
func (r *WhereAuditRule) checkIndexInvalidOp(ctx *AnalyzeContext, whereExprs []parser.ExprNode) []*Issue {
	if ctx.Stmt == nil || ctx.TableInfos == nil {
		return nil
	}

	var issues []*Issue

	addResultIfIndexCol := func(col *parser.ColumnNameExpr) bool {
		ti := getTableInfoForColumn(ctx, col)
		if ti == nil {
			return false
		}
		if isIndexColumn(ti, col.Name.Name.L) {
			args := map[string]any{"Column": col.Name.Name.O}
			issues = append(issues, &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategoryIndex,
				Type:        IssueWhereIndexInvalidOp,
				Severity:    r.GetSeverity(IssueWhereIndexInvalidOp, SeverityWarning),
				ExplainLine: -1,
				Message:     locale.Localize(ctx.Language, OptWhereIndexInvalidOpMessage, args),
				Detail:      locale.Localize(ctx.Language, OptWhereIndexInvalidOpDetail, args),
			})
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
	if ctx.Stmt == nil || ctx.TableInfos == nil {
		return nil
	}

	checkHasIndex := ctx.IsEnabled("where_audit.check_has_index")
	checkValType := ctx.IsEnabled("where_audit.check_index_val_type")
	lang := ctx.Language

	var issues []*Issue

	// 收集所有表的 TableInfo
	tables := make([]*db.TableInfo, 0, len(ctx.TableInfos))
	for _, ti := range ctx.TableInfos {
		tables = append(tables, ti)
	}

	getTable := func(col *parser.ColumnNameExpr) *db.TableInfo {
		for _, table := range tables {
			if table.Meta == nil {
				continue
			}
			if col.Name.Schema.L != "" && !strings.EqualFold(col.Name.Schema.L, table.Meta.Schema) {
				continue
			}
			if col.Name.Table.L != "" && !strings.EqualFold(col.Name.Table.L, table.Meta.Name) {
				continue
			}
			return table
		}
		return nil
	}

	checkColValType := func(colExpr *parser.ColumnNameExpr, value parser.ExprNode) {
		if colExpr == nil || value == nil {
			return
		}
		table := getTable(colExpr)
		if table == nil || table.Meta == nil {
			return
		}
		col := table.Meta.GetColumn(colExpr.Name.Name.L)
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
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategoryIndex,
					Type:        IssueWhereCheckIndexValType,
					Severity:    r.GetSeverity(IssueWhereCheckIndexValType, SeverityWarning),
					ExplainLine: -1,
					Message:     locale.Localize(lang, OptWhereCheckIndexValTypeMessage, args),
					Detail:      locale.Localize(lang, OptWhereCheckIndexValTypeDetail, args),
				})
			}
		} else if colB, ok := value.(*parser.ColumnNameExpr); ok {
			tableB := getTable(colB)
			if tableB == nil || tableB.Meta == nil {
				return
			}
			colBMeta := tableB.Meta.GetColumn(colB.Name.Name.L)
			if colBMeta == nil {
				return
			}
			if !indexColDTCmpColDT(col.DataType, colBMeta.DataType) {
				args := map[string]any{
					"ColumnName": col.Name,
					"ColumnType": col.DataType,
					"ValueType":  colBMeta.DataType,
				}
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategoryIndex,
					Type:        IssueWhereCheckIndexValType,
					Severity:    r.GetSeverity(IssueWhereCheckIndexValType, SeverityWarning),
					ExplainLine: -1,
					Message:     locale.Localize(lang, OptWhereCheckIndexValTypeMessage, args),
					Detail:      locale.Localize(lang, OptWhereCheckIndexValTypeDetail, args),
				})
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

	var checkIndex func(node parser.ExprNode) bool
	checkIndex = func(node parser.ExprNode) bool {
		if node == nil {
			return true
		}
		switch tt := node.(type) {
		case *parser.BinaryOperationExpr:
			switch tt.Op {
			case parser.OpLogicAnd:
				return checkIndex(tt.L) || checkIndex(tt.R)
			case parser.OpLogicOr:
				return checkIndex(tt.L) && checkIndex(tt.R)
			default:
				var cols []*parser.ColumnNameExpr
				if col, ok := tt.L.(*parser.ColumnNameExpr); ok {
					cols = append(cols, col)
				}
				if col, ok := tt.R.(*parser.ColumnNameExpr); ok {
					cols = append(cols, col)
				}
				for _, col := range cols {
					table := getTable(col)
					if table != nil && table.Meta != nil {
						idxCol := table.Meta.GetIndexByCol(col.Name.Name.L)
						return len(idxCol) > 0
					}
				}
			}
			return true
		case *parser.ParenthesesExpr:
			return checkIndex(tt.Expr)
		}
		return true
	}

	for _, where := range whereExprs {
		if checkHasIndex {
			hasIdx := checkIndex(where)
			if !hasIdx {
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategoryIndex,
					Type:        IssueWhereCheckHasIndex,
					Severity:    r.GetSeverity(IssueWhereCheckHasIndex, SeverityWarning),
					ExplainLine: -1,
					Message:     locale.Localize(lang, OptWhereCheckHasIndexMessage, nil),
					Detail:      locale.Localize(lang, OptWhereCheckHasIndexDetail, nil),
				})
			}
		}
		if checkValType {
			checkTypes(where)
		}
	}
	return issues
}

// checkCombineIndexLeftmost 联合索引最左前缀检查（需要 DB）
func (r *WhereAuditRule) checkCombineIndexLeftmost(ctx *AnalyzeContext, whereExprs []parser.ExprNode) []*Issue {
	if ctx.Stmt == nil || ctx.TableInfos == nil {
		return nil
	}

	lang := ctx.Language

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
		return getCompositeIndexes(ti, col.Name.Name.L)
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
				pos := indexColPos(idx, col.Name.Name.L)
				if pos >= 0 {
					addMatchedIndex(idx, pos, col.Name.Name.O, matched)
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
				ExplainLine: -1,
				Message:     locale.Localize(lang, OptWhereCombineIndexLeftNotEqMessage, nil),
				Detail:      locale.Localize(lang, OptWhereCombineIndexLeftNotEqDetail, nil),
			})
		}
		if len(matchPosNot0Indexes) > 0 && len(matchPos0Indexes) == 0 {
			issues = append(issues, &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategoryIndex,
				Type:        IssueWhereCombineIndexLeft,
				Severity:    r.GetSeverity(IssueWhereCombineIndexLeft, SeverityWarning),
				ExplainLine: -1,
				Message:     locale.Localize(lang, OptWhereCombineIndexLeftMessage, nil),
				Detail:      locale.Localize(lang, OptWhereCombineIndexLeftDetail, nil),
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
