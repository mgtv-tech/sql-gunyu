package optimizer

import (
	"fmt"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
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
//
// 谓词形态和索引访问子规则遍历 WhereDNF。
// no_where / or_diff_table / compare_null / like_no_wildcard 仍走原始 WHERE AST，
// 因为 DNF 会拆掉或误分类这些事实。
type WhereAuditRule struct{}

func (r *WhereAuditRule) Name() string       { return "where_audit" }
func (r *WhereAuditRule) SubRules() []string { return checkNames(r.Checks()) }

// Checks declares execution dependencies for each selectable check.
func (r *WhereAuditRule) Checks() []RuleCheck {
	return []RuleCheck{
		{Name: "no_where", Requires: RequiresAST},
		{Name: "like_fuzzy_match", Requires: RequiresAST},
		{Name: "like_no_wildcard", Requires: RequiresAST},
		{Name: "compare_null", Requires: RequiresAST},
		{Name: "or_diff_table", Requires: RequiresAST, RequiresServerSemantics: true},
		{Name: "op_on_column", Requires: RequiresAST},
		{Name: "index_invalid_not", Requires: RequiresAST},
		{Name: "index_invalid_op", Requires: RequiresAST | RequiresMetadata},
		{Name: "check_has_index", Requires: RequiresAST | RequiresMetadata},
		{Name: "check_index_val_type", Requires: RequiresAST | RequiresMetadata},
		{Name: "combine_index_leftmost", Requires: RequiresAST | RequiresMetadata},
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

	if ctx.Stmt == nil {
		return result
	}

	whereExprs := collectWhereExprs(ctx.Stmt)
	if ctx.IsEnabled("where_audit.compare_null") {
		result.Issues = append(result.Issues, r.checkCompareNull(ctx, whereExprs)...)
	}
	if ctx.IsEnabled("where_audit.like_no_wildcard") {
		result.Issues = append(result.Issues, r.checkLikeNoWildcard(ctx, whereExprs)...)
	}

	r.analyzePushedWhereDNF(ctx, result)
	return result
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
				severity := analysis.SeverityWarning
				detail, detailRef := localized(ctx, OptWhereNoWhereDetail, nil)

				if ctx.EnsureTableInfos() != nil {
					key, _ := ctx.relationKeyForName("", tableName)
					if ti := ctx.TableInfo(key); ti != nil {
						rows := ti.GetTableRows()
						args := map[string]any{"Table": tableName, "Rows": rows}
						threshold := resolvedDiagnosticPolicy(ctxDiagnosticPolicy(ctx)).Thresholds.LargeTableRows
						switch {
						case rows > 0 && rows < threshold:
							severity = analysis.SeverityNotice
							detail, detailRef = localized(ctx, OptWhereNoWhereSmallTableDetail, args)
						case rows >= threshold:
							severity = analysis.SeverityError
							detail, detailRef = localized(ctx, OptWhereNoWhereLargeTableDetail, args)
						}
					}
				}

				message, messageRef := localized(ctx, OptWhereNoWhereMessage, nil)
				// Nested SELECT nodes may have no origin offset; their first field
				// retains a source position that distinguishes statement occurrences.
				offset := s.OriginTextPosition()
				if s.Fields != nil && len(s.Fields.Fields) > 0 && s.Fields.Fields[0] != nil {
					offset = s.Fields.Fields[0].Offset
				}
				issues = append(issues, &Issue{
					StartOffset: offset,
					EndOffset:   offset + 1,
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

// checkLikeNoWildcard LIKE 没有通配符。这是 SQL 风格检查，不依赖 DNF。
// 与原 checkWhereLike 行为一致：最多报告一次，避免同一 SQL 中多个 LIKE 字面量重复警告。
func (r *WhereAuditRule) checkLikeNoWildcard(ctx *AnalyzeContext, whereExprs []parser.ExprNode) []*Issue {
	var issues []*Issue
	check := true
	for _, where := range whereExprs {
		if !check {
			break
		}
		walkWhereExpr(where, func(expr parser.ExprNode) {
			if !check {
				return
			}
			like, ok := expr.(*parser.PatternLikeOrIlikeExpr)
			if !ok || like.Pattern == nil {
				return
			}
			datum := evalStringFromExpr(like.Pattern)
			if datum == "" || strings.Contains(datum, "%") || strings.Contains(datum, "_") {
				return
			}
			issue := &Issue{
				ID:          nextIssueID("AST"),
				Source:      SourceAST,
				Category:    IssueCategorySQLStyle,
				Type:        IssueWhereLikeNoWildcard,
				Severity:    analysis.SeverityNotice,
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
			check = false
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
					Severity:    analysis.SeverityCritical,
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
			Severity:    analysis.SeverityWarning,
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

func relationBindingComplete(vt *explain.VirtualTable) bool {
	if vt == nil || vt.RelationKey().Empty() || vt.QueryBlockID <= 0 {
		return false
	}
	if vt.ExplainBinding == nil {
		return false
	}
	return vt.ExplainBinding.Status == explain.ExplainRelationMapped
}

func relationAlias(vt *explain.VirtualTable) string {
	if vt == nil {
		return ""
	}
	if alias := strings.TrimSpace(vt.Alias.O); alias != "" {
		return alias
	}
	if name := strings.TrimSpace(vt.Name.O); name != "" {
		return name
	}
	return vt.GetRealNameO()
}

// issueIndexValType reports an index-column / value type mismatch on a DNF OpCondition.
func (r *WhereAuditRule) issueIndexValType(ctx *AnalyzeContext, colExpr *parser.ColumnNameExpr, value parser.ExprNode) *Issue {
	if ctx == nil || colExpr == nil || value == nil {
		return nil
	}
	table := getTableInfoForColumn(ctx, colExpr)
	if table == nil {
		return nil
	}
	if !tableSupportsIndexDDL(table) {
		return nil
	}
	col := table.GetColumn(colExpr.Name.GetColumnNameL())
	if col == nil {
		return nil
	}
	if v, ok := value.(*parser.ValueExpr); ok {
		if indexColDTCmpValue(col.DataType, v) {
			return nil
		}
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
			Severity:    analysis.SeverityWarning,
			Clause:      "WHERE",
			ExplainLine: -1,
			Message:     ctx.Localize(OptWhereCheckIndexValTypeMessage, args),
			MessageRef:  NewMessageRef(OptWhereCheckIndexValTypeMessage, args),
			Detail:      ctx.Localize(OptWhereCheckIndexValTypeDetail, args),
			DetailRef:   NewMessageRef(OptWhereCheckIndexValTypeDetail, args),
		}
		applyIssueFromExpr(issue, colExpr, "WHERE")
		return issue
	}
	colB, ok := value.(*parser.ColumnNameExpr)
	if !ok {
		return nil
	}
	tableB := getTableInfoForColumn(ctx, colB)
	if tableB == nil {
		return nil
	}
	colBMeta := tableB.GetColumn(colB.Name.GetColumnNameL())
	if colBMeta == nil || indexColDTCmpColDT(col.DataType, colBMeta.DataType) {
		return nil
	}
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
		Severity:    analysis.SeverityWarning,
		Clause:      "WHERE",
		ExplainLine: -1,
		Message:     ctx.Localize(OptWhereCheckIndexValTypeMessage, args),
		MessageRef:  NewMessageRef(OptWhereCheckIndexValTypeMessage, args),
		Detail:      ctx.Localize(OptWhereCheckIndexValTypeDetail, args),
		DetailRef:   NewMessageRef(OptWhereCheckIndexValTypeDetail, args),
	}
	applyIssueFromExpr(issue, colExpr, "WHERE")
	applyIssueFromExpr(issue, colB, "WHERE")
	return issue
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
