package optimizer

import (
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// CTERule CTE（公共表表达式）优化规则
type CTERule struct{ BaseRule }

func (r *CTERule) Name() string { return "cte" }

func (r *CTERule) SubRules() []string {
	return []string{
		"single_ref_materialize",
		"recursive_no_limit",
	}
}

func (r *CTERule) Requires() AnalyzerRequires { return RequiresAST }

func (r *CTERule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}

	sel := getSelectStmt(ctx)
	if sel == nil || sel.With == nil {
		return result
	}

	if ctx.IsEnabled("cte.single_ref_materialize") {
		result.Issues = append(result.Issues, r.checkSingleRefMaterialize(ctx, sel)...)
	}

	if ctx.IsEnabled("cte.recursive_no_limit") {
		result.Issues = append(result.Issues, r.checkRecursiveNoLimit(ctx, sel)...)
	}

	return result
}

// checkSingleRefMaterialize 检查仅被引用一次的 CTE 是否值得改写为派生表
// MySQL 默认会将 CTE 物化为临时表；若 CTE 只被引用一次，改写为内联子查询可避免物化开销
func (r *CTERule) checkSingleRefMaterialize(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.With == nil {
		return nil
	}

	// 统计每个 CTE 在主查询中被引用的次数
	refCounts := countCTEReferences(sel)

	var issues []*Issue
	for _, cte := range sel.With.CTEs {
		cteName := strings.ToLower(cte.Name.O)

		// 递归 CTE 不能改写为派生表
		if cte.IsRecursive || sel.With.IsRecursive {
			continue
		}

		count := refCounts[cteName]
		if count == 1 {
			data := map[string]any{"CTEName": cte.Name.O}
			message, messageRef := localized(ctx, OptCTESingleRefMaterializeMessage, data)
			detail, detailRef := localized(ctx, OptCTESingleRefMaterializeDetail, data)
			issues = append(issues, &Issue{
				ID:         nextIssueID("AST"),
				Source:     SourceAST,
				Category:   IssueCategorySubquery,
				Type:       IssueCTESingleRefMaterialize,
				Severity:   r.GetSeverity(IssueCTESingleRefMaterialize, SeverityNotice),
				Clause:     "CTE",
				Table:      cte.Name.O,
				ExprSQL:    cte.Name.O,
				Message:    message,
				MessageRef: messageRef,
				Detail:     detail,
				DetailRef:  detailRef,
			})
		}
	}
	return issues
}

// checkRecursiveNoLimit 检查递归 CTE 是否有终止条件
func (r *CTERule) checkRecursiveNoLimit(ctx *AnalyzeContext, sel *parser.SelectStmt) []*Issue {
	if sel.With == nil {
		return nil
	}

	var issues []*Issue
	for _, cte := range sel.With.CTEs {
		if !cte.IsRecursive && !sel.With.IsRecursive {
			continue
		}

		// 检查递归 CTE 是否有 LIMIT 或深度控制
		hasLimit := cteHasLimitOrDepthControl(cte, sel)
		if !hasLimit {
			data := map[string]any{"CTEName": cte.Name.O}
			message, messageRef := localized(ctx, OptCTERecursiveNoLimitMessage, data)
			detail, detailRef := localized(ctx, OptCTERecursiveNoLimitDetail, data)
			issues = append(issues, &Issue{
				ID:         nextIssueID("AST"),
				Source:     SourceAST,
				Category:   IssueCategorySubquery,
				Type:       IssueCTERecursiveNoLimit,
				Severity:   r.GetSeverity(IssueCTERecursiveNoLimit, SeverityWarning),
				Clause:     "CTE",
				Table:      cte.Name.O,
				ExprSQL:    cte.Name.O,
				Message:    message,
				MessageRef: messageRef,
				Detail:     detail,
				DetailRef:  detailRef,
			})
		}
	}
	return issues
}

// countCTEReferences 统计 SELECT 语句中每个 CTE 名称被引用的次数
func countCTEReferences(sel *parser.SelectStmt) map[string]int {
	counts := make(map[string]int)
	if sel.With == nil {
		return counts
	}

	// 收集所有 CTE 名称
	cteNames := make(map[string]bool)
	for _, cte := range sel.With.CTEs {
		cteNames[strings.ToLower(cte.Name.O)] = true
	}

	// 遍历 FROM 子句中的表引用，统计 CTE 引用次数
	if sel.From != nil && sel.From.TableRefs != nil {
		countCTERefsInResultSetNode(sel.From.TableRefs, cteNames, counts)
	}

	return counts
}

// countCTERefsInResultSetNode 递归遍历 ResultSetNode 统计 CTE 引用
func countCTERefsInResultSetNode(node parser.ResultSetNode, cteNames map[string]bool, counts map[string]int) {
	if node == nil {
		return
	}
	switch n := node.(type) {
	case *parser.Join:
		countCTERefsInResultSetNode(n.Left, cteNames, counts)
		countCTERefsInResultSetNode(n.Right, cteNames, counts)
	case *parser.TableSource:
		switch source := n.Source.(type) {
		case *parser.TableName:
			name := strings.ToLower(source.Name.O)
			if cteNames[name] {
				counts[name]++
			}
		case *parser.SelectStmt:
			// 子查询内部也可能引用 CTE
			if source.From != nil && source.From.TableRefs != nil {
				countCTERefsInResultSetNode(source.From.TableRefs, cteNames, counts)
			}
		}
	}
}

// cteHasLimitOrDepthControl 检查递归 CTE 是否有 LIMIT 或深度控制
func cteHasLimitOrDepthControl(cte *parser.CommonTableExpression, sel *parser.SelectStmt) bool {
	// 检查外层 SELECT 是否有 LIMIT
	if sel.Limit != nil {
		return true
	}

	if cte.Query == nil || cte.Query.Query == nil {
		return false
	}

	// 递归 CTE 通常是 UNION ALL 形式（SetOprStmt），检查递归成员是否有 WHERE 限制
	switch q := cte.Query.Query.(type) {
	case *parser.SelectStmt:
		return q.Limit != nil
	case *parser.SetOprStmt:
		// SetOprStmt 本身有 LIMIT
		if q.Limit != nil {
			return true
		}
		// 检查递归成员（通常是最后一个 SELECT）的 WHERE 是否有深度限制
		if q.SelectList != nil {
			for _, s := range q.SelectList.Selects {
				if selectStmt, ok := s.(*parser.SelectStmt); ok && selectStmt != nil {
					if selectStmt.Where != nil {
						// 有 WHERE 条件认为有终止控制（简单启发式）
						if hasCTERefInFrom(selectStmt, strings.ToLower(cte.Name.O)) {
							return true
						}
					}
				}
			}
		}
	}

	return false
}

// hasCTERefInFrom 检查 SELECT 的 FROM 子句中是否引用了指定 CTE
func hasCTERefInFrom(sel *parser.SelectStmt, cteNameL string) bool {
	if sel.From == nil || sel.From.TableRefs == nil {
		return false
	}
	found := false
	walkResultSetNode(sel.From.TableRefs, func(tn *parser.TableName) {
		if strings.ToLower(tn.Name.O) == cteNameL {
			found = true
		}
	})
	return found
}

// walkResultSetNode 遍历 ResultSetNode 中的所有 TableName
func walkResultSetNode(node parser.ResultSetNode, fn func(*parser.TableName)) {
	if node == nil {
		return
	}
	switch n := node.(type) {
	case *parser.Join:
		walkResultSetNode(n.Left, fn)
		walkResultSetNode(n.Right, fn)
	case *parser.TableSource:
		if tn, ok := n.Source.(*parser.TableName); ok {
			fn(tn)
		}
	}
}

// countCTERefs 统计 VirtualTable 树中 CTE 引用的次数（用于 EXPLAIN 模式下的统计）
func countCTERefs(vt *explain.VirtualTable, cteNameL string) int {
	count := 0
	vt.Walk(func(t *explain.VirtualTable) bool {
		if t.IsCTERef() && strings.ToLower(t.GetRealNameL()) == cteNameL {
			count++
		}
		return true
	})
	return count
}
