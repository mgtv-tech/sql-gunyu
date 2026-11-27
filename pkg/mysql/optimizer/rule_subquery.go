package optimizer

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// SubqueryRule 子查询规则
type SubqueryRule struct{}

func (r *SubqueryRule) Name() string       { return "subquery" }
func (r *SubqueryRule) SubRules() []string { return checkNames(r.Checks()) }

// Checks declares execution dependencies for each selectable check. Pure AST
// checks remain executable offline under AnalyzeStatic, while metadata- and
// EXPLAIN-backed checks declare RequiresMetadata so connected analysis loads
// table metadata before freezing the database handle.
func (r *SubqueryRule) Checks() []RuleCheck {
	return []RuleCheck{
		{Name: "dependent", Requires: RequiresExplain | RequiresMetadata},
		{Name: "materialize", Requires: RequiresExplain | RequiresMetadata},
		{Name: "to_join", Requires: RequiresExplain | RequiresMetadata},
		{Name: "no_scalar_subquery", Requires: RequiresAST},
		{Name: "max_nested", Requires: RequiresAST},
		{Name: "max_count", Requires: RequiresAST},
		{Name: "not_in_null", Requires: RequiresAST | RequiresMetadata},
	}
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

	if ctx.VTable == nil || ctx.EnsureExplainJSON() == nil {
		return result
	}

	// 检查 EXPLAIN 结果中的子查询（dependent + materialize）
	if ctx.EnsureExplainJSON().QueryBlock != nil {
		if ctx.IsEnabled("subquery.dependent") || ctx.IsEnabled("subquery.materialize") {
			issues, facts := r.checkAttachedSubqueries(ctx, ctx.EnsureExplainJSON().QueryBlock)
			result.Issues = append(result.Issues, issues...)
			result.subqueryFacts = append(result.subqueryFacts, facts...)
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
				issue.Suggestions = append(issue.Suggestions, sugs...)
			}
		}
	}

	return result
}

// checkAttachedSubqueries 检查附属子查询（依赖子查询、物化子查询）
func (r *SubqueryRule) checkAttachedSubqueries(ctx *AnalyzeContext, qb *explain.ExplainQueryBlock) ([]*Issue, []subqueryFact) {
	var issues []*Issue
	var facts []subqueryFact
	outerID := 0
	if qb != nil {
		outerID = qb.SelectID
	}

	// 检查 attached_subqueries（相关子查询等）
	for _, sub := range qb.AttachedSubqueries {
		if sub == nil || sub.Explain == nil {
			continue
		}

		// 依赖子查询检测
		if ctx.IsEnabled("subquery.dependent") && isDependentSubquery(sub) {
			tableName := explainDependentIssueTableName(qb, sub.Explain)
			issue := &Issue{
				ID:           nextIssueID("EXP"),
				Source:       SourceExplain,
				Category:     IssueCategorySubquery,
				Type:         IssueDependentSubquery,
				Severity:     analysis.SeverityWarning,
				Clause:       "SUBQUERY",
				Table:        tableName,
				QueryBlockID: sub.Explain.SelectID,
				PlanPath:     "query_block.attached_subqueries",
				Message:      ctx.Localize(OptDependentSubqueryMessage, nil),
				MessageRef:   NewMessageRef(OptDependentSubqueryMessage, nil),
				Detail:       ctx.Localize(OptDependentSubqueryDetail, nil),
				DetailRef:    NewMessageRef(OptDependentSubqueryDetail, nil),
			}
			issues = append(issues, issue)
			facts = append(facts, newSubqueryFact(issue, subqueryFactDependent, sub.Explain.SelectID, outerID, issue.PlanPath))
		}

		// 物化子查询代价检测
		if ctx.IsEnabled("subquery.materialize") && isMaterializedSubquery(sub) {
			if sub.Explain.CostInfo != nil && sub.Explain.CostInfo.QueryCost > 1000 {
				tableName := explainPrimaryTableName(sub.Explain)
				issue := &Issue{
					ID:           nextIssueID("EXP"),
					Source:       SourceExplain,
					Category:     IssueCategorySubquery,
					Type:         IssueExpensiveMaterialize,
					Severity:     analysis.SeverityWarning,
					Clause:       "SUBQUERY",
					Table:        tableName,
					QueryBlockID: sub.Explain.SelectID,
					PlanPath:     "query_block.attached_subqueries",
					Message: ctx.Localize(OptExpensiveMaterializeMessage, map[string]any{
						"Cost": fmt.Sprintf("%.2f", sub.Explain.CostInfo.QueryCost),
					}),
					MessageRef: NewMessageRef(OptExpensiveMaterializeMessage, map[string]any{
						"Cost": fmt.Sprintf("%.2f", sub.Explain.CostInfo.QueryCost),
					}),
					Detail:    ctx.Localize(OptExpensiveMaterializeDetail, nil),
					DetailRef: NewMessageRef(OptExpensiveMaterializeDetail, nil),
				}
				issues = append(issues, issue)
				facts = append(facts, newSubqueryFact(issue, subqueryFactMaterialize, sub.Explain.SelectID, outerID, issue.PlanPath))
			}
		}
	}

	// 递归检查 select_list_subqueries
	for _, sub := range qb.SelectListSubqueries {
		if sub == nil || sub.Explain == nil {
			continue
		}
		if ctx.IsEnabled("subquery.dependent") && isDependentSubquery(sub) {
			tableName := explainDependentIssueTableName(qb, sub.Explain)
			issue := &Issue{
				ID:           nextIssueID("EXP"),
				Source:       SourceExplain,
				Category:     IssueCategorySubquery,
				Type:         IssueDependentSubquery,
				Severity:     analysis.SeverityWarning,
				Clause:       "SELECT_LIST",
				Table:        tableName,
				QueryBlockID: sub.Explain.SelectID,
				PlanPath:     "query_block.select_list_subqueries",
				Message:      ctx.Localize(OptSelectListDependentSubqueryMessage, nil),
				MessageRef:   NewMessageRef(OptSelectListDependentSubqueryMessage, nil),
				Detail:       ctx.Localize(OptSelectListDependentSubqueryDetail, nil),
				DetailRef:    NewMessageRef(OptSelectListDependentSubqueryDetail, nil),
			}
			issues = append(issues, issue)
			facts = append(facts, newSubqueryFact(issue, subqueryFactDependent, sub.Explain.SelectID, outerID, issue.PlanPath))
		}
	}

	return issues, facts
}

// checkSubqueryToJoin 检查可转为 JOIN 的 IN 子查询
func (r *SubqueryRule) checkSubqueryToJoin(ctx *AnalyzeContext) []*Issue {
	sel := getSelectStmt(ctx)
	if sel == nil || sel.Where == nil {
		return nil
	}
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
			Severity: analysis.SeverityInfo,
			Clause:   "WHERE",
			Table:    tableName,
			Columns:  []string{col.GetColumnNameO()},
			Message: ctx.Localize(OptSubqueryToJoinMessage, map[string]any{
				"Table": tableName, "Column": col.GetColumnNameO(),
			}),
			MessageRef: NewMessageRef(OptSubqueryToJoinMessage, map[string]any{
				"Table": tableName, "Column": col.GetColumnNameO(),
			}),
			Detail:    ctx.Localize(OptSubqueryToJoinDetail, nil),
			DetailRef: NewMessageRef(OptSubqueryToJoinDetail, nil),
		})
	})

	return issues
}

// checkNoScalarSubquery 禁止标量子查询
func (r *SubqueryRule) checkNoScalarSubquery(ctx *AnalyzeContext) []*Issue {
	if ctx.Stmt == nil {
		return nil
	}
	tableName := ""
	if sel := getSelectStmt(ctx); sel != nil {
		tableName = extractFirstTableName(sel)
	}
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
				Severity:    analysis.SeverityWarning,
				Clause:      "WHERE",
				Table:       tableName,
				ExplainLine: -1,
				ExprSQL:     item.subqueryText,
				Message:     ctx.Localize(OptWhereScalarSubqueryMessage, args),
				MessageRef:  NewMessageRef(OptWhereScalarSubqueryMessage, args),
				Detail:      ctx.Localize(OptWhereScalarSubqueryDetail, args),
				DetailRef:   NewMessageRef(OptWhereScalarSubqueryDetail, args),
			}
			if offset := subqueryStartOffset(item.subquery, 0); offset > 0 {
				issue.StartOffset = offset
				issue.EndOffset = offset + 1
			}
			issues = append(issues, issue)

			actionSQL := ctx.Localize(OptSugWhereScalarSubqueryActionSQL, map[string]any{
				"Op":       item.op,
				"Subquery": item.subqueryText,
			})
			issue.Suggestions = append(issue.Suggestions, &Suggestion{
				ID:         nextSuggestionID(),
				IssueID:    issue.ID,
				Message:    ctx.Localize(OptSugWhereScalarSubqueryMessage, nil),
				MessageRef: NewMessageRef(OptSugWhereScalarSubqueryMessage, nil),
				Actions: []*SugAction{{
					Type:       SugRewriteSQL,
					SQL:        actionSQL,
					Message:    ctx.Localize(OptSugWhereScalarSubqueryActionMessage, nil),
					MessageRef: NewMessageRef(OptSugWhereScalarSubqueryActionMessage, nil),
				}},
				Reason:     ctx.Localize(OptSugWhereScalarSubqueryReason, map[string]any{"Op": item.op}),
				ReasonRefs: []*MessageRef{NewMessageRef(OptSugWhereScalarSubqueryReason, map[string]any{"Op": item.op})},
				Priority:   5,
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
				subText := subquerySQLText(sub)
				args := map[string]any{
					"Subquery": subText,
				}
				issue := &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySubquery,
					Type:        IssueSelectScalarSubquery,
					Severity:    analysis.SeverityWarning,
					Clause:      "SELECT_LIST",
					Table:       tableName,
					ExplainLine: -1,
					ExprSQL:     subText,
					Message:     ctx.Localize(OptSelectScalarSubqueryMessage, args),
					MessageRef:  NewMessageRef(OptSelectScalarSubqueryMessage, args),
					Detail:      ctx.Localize(OptSelectScalarSubqueryDetail, args),
					DetailRef:   NewMessageRef(OptSelectScalarSubqueryDetail, args),
				}
				if offset := subqueryStartOffset(sub, field.Offset); offset > 0 {
					issue.StartOffset = offset
					issue.EndOffset = offset + 1
				}
				issues = append(issues, issue)

				actionSQLMessage := OptSugSelectScalarSubqueryActionSQL
				actionMessage := OptSugSelectScalarSubqueryActionMessage
				reasonMessage := OptSugSelectScalarSubqueryReason
				if ctx != nil && ctx.DBCtx != nil && ctx.DBCtx.Version.BeforeMySQL57() {
					actionSQLMessage = OptSugSelectScalarSubqueryActionSQL56
					actionMessage = OptSugSelectScalarSubqueryActionMessage56
					reasonMessage = OptSugSelectScalarSubqueryReason56
				}
				actionSQL := ctx.Localize(actionSQLMessage, map[string]any{
					"Subquery": subText,
				})
				issue.Suggestions = append(issue.Suggestions, &Suggestion{
					ID:         nextSuggestionID(),
					IssueID:    issue.ID,
					Message:    ctx.Localize(OptSugSelectScalarSubqueryMessage, nil),
					MessageRef: NewMessageRef(OptSugSelectScalarSubqueryMessage, nil),
					Actions: []*SugAction{{
						Type:       SugRewriteSQL,
						SQL:        actionSQL,
						Message:    ctx.Localize(actionMessage, nil),
						MessageRef: NewMessageRef(actionMessage, nil),
					}},
					Reason:     ctx.Localize(reasonMessage, nil),
					ReasonRefs: []*MessageRef{NewMessageRef(reasonMessage, nil)},
					Priority:   5,
				})
			}
		}
	}

	return issues
}

func explainPrimaryTableName(qb *explain.ExplainQueryBlock) string {
	var primary string
	walkExplainQueryBlockTables(
		qb,
		explainTableWalkOptions{RecurseMaterialized: true, RecurseSubqueries: true},
		func(table *explain.ExplainTableAccess) bool {
			if table == nil {
				return false
			}
			if tableName := strings.TrimSpace(table.TableName); tableName != "" {
				primary = tableName
				return true
			}
			return false
		},
	)
	return primary
}

type explainTableWalkOptions struct {
	RecurseMaterialized bool
	RecurseSubqueries   bool
}

// explainDependentIssueTableName 返回相关子查询问题应归属的表名：
// 1) 优先根据子查询 ref 中出现的外层表名定位；
// 2) 若无法定位，回退到外层查询块中的第一张真实表；
// 3) 若外层无真实表，回退到第一张可见表（可能是 <derivedN>）。
func explainDependentIssueTableName(outerQB, subQB *explain.ExplainQueryBlock) string {
	outerRealTables := collectExplainTableNames(
		outerQB,
		explainTableWalkOptions{RecurseMaterialized: true, RecurseSubqueries: false},
		true,
	)
	outerVisibleTables := outerRealTables
	if len(outerVisibleTables) == 0 {
		outerVisibleTables = collectExplainTableNames(
			outerQB,
			explainTableWalkOptions{RecurseMaterialized: true, RecurseSubqueries: false},
			false,
		)
	}
	if len(outerVisibleTables) == 0 || subQB == nil {
		return ""
	}

	outerByL := make(map[string]string, len(outerVisibleTables))
	for _, name := range outerVisibleTables {
		outerByL[strings.ToLower(name)] = name
	}

	matched := make(map[string]struct{}, len(outerVisibleTables))
	matchedOrder := make([]string, 0, 2)
	walkExplainQueryBlockTables(
		subQB,
		explainTableWalkOptions{RecurseMaterialized: true, RecurseSubqueries: true},
		func(table *explain.ExplainTableAccess) bool {
			if table == nil {
				return false
			}
			for _, ref := range table.Ref {
				for _, refTable := range explainRefTableCandidates(ref) {
					if name, ok := outerByL[strings.ToLower(refTable)]; ok {
						key := strings.ToLower(name)
						if _, exists := matched[key]; exists {
							continue
						}
						matched[key] = struct{}{}
						matchedOrder = append(matchedOrder, name)
					}
				}
			}
			return false
		},
	)

	if len(matchedOrder) > 0 {
		return matchedOrder[0]
	}
	if len(outerRealTables) > 0 {
		return outerRealTables[0]
	}
	return outerVisibleTables[0]
}

func collectExplainTableNames(qb *explain.ExplainQueryBlock, opts explainTableWalkOptions, skipVirtual bool) []string {
	if qb == nil {
		return nil
	}
	names := make([]string, 0, 4)
	seen := make(map[string]struct{}, 4)
	walkExplainQueryBlockTables(qb, opts, func(table *explain.ExplainTableAccess) bool {
		if table == nil {
			return false
		}
		name := strings.TrimSpace(table.TableName)
		if name == "" {
			return false
		}
		if skipVirtual && isVirtualExplainTableName(name) {
			return false
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			return false
		}
		seen[key] = struct{}{}
		names = append(names, name)
		return false
	})
	return names
}

func walkExplainQueryBlockTables(qb *explain.ExplainQueryBlock, opts explainTableWalkOptions, fn func(*explain.ExplainTableAccess) bool) bool {
	visited := make(map[*explain.ExplainQueryBlock]struct{})
	return walkExplainQueryBlockTablesRecursive(qb, visited, opts, fn)
}

func walkExplainQueryBlockTablesRecursive(
	qb *explain.ExplainQueryBlock,
	visited map[*explain.ExplainQueryBlock]struct{},
	opts explainTableWalkOptions,
	fn func(*explain.ExplainTableAccess) bool,
) bool {
	if qb == nil {
		return false
	}
	if _, ok := visited[qb]; ok {
		return false
	}
	visited[qb] = struct{}{}

	if walkExplainTableAccess(qb.Table, visited, opts, fn) {
		return true
	}
	if walkExplainNestedLoop(qb.NestedLoop, visited, opts, fn) {
		return true
	}
	if walkExplainOrderingOperation(qb.OrderingOperation, visited, opts, fn) {
		return true
	}
	if walkExplainGroupingOperation(qb.GroupingOperation, visited, opts, fn) {
		return true
	}
	if walkExplainWindowingOperation(qb.WindowingOperation, visited, opts, fn) {
		return true
	}
	if walkExplainDuplicatesRemoval(qb.DuplicatesRemoval, visited, opts, fn) {
		return true
	}
	if walkExplainBufferResult(qb.BufferResult, visited, opts, fn) {
		return true
	}
	if walkExplainUnionResult(qb.UnionResult, visited, opts, fn) {
		return true
	}

	if opts.RecurseSubqueries {
		if walkExplainAttachedSubqueries(qb.SelectListSubqueries, visited, opts, fn) {
			return true
		}
		if walkExplainSubqueries(qb.Subqueries, visited, opts, fn) {
			return true
		}
		if walkExplainAttachedSubqueries(qb.AttachedSubqueries, visited, opts, fn) {
			return true
		}
	}
	return false
}

func walkExplainTableAccess(
	table *explain.ExplainTableAccess,
	visited map[*explain.ExplainQueryBlock]struct{},
	opts explainTableWalkOptions,
	fn func(*explain.ExplainTableAccess) bool,
) bool {
	if table == nil {
		return false
	}
	if fn(table) {
		return true
	}
	if opts.RecurseMaterialized && table.MaterializedFromSubquery != nil {
		if walkExplainQueryBlockTablesRecursive(table.MaterializedFromSubquery.Explain, visited, opts, fn) {
			return true
		}
	}
	return false
}

func walkExplainNestedLoop(
	items []*explain.ExplainNestedLoopItem,
	visited map[*explain.ExplainQueryBlock]struct{},
	opts explainTableWalkOptions,
	fn func(*explain.ExplainTableAccess) bool,
) bool {
	for _, item := range items {
		if item == nil {
			continue
		}
		if walkExplainTableAccess(item.Table, visited, opts, fn) {
			return true
		}
		if walkExplainDuplicatesRemoval(item.DuplicatesRemoval, visited, opts, fn) {
			return true
		}
	}
	return false
}

func walkExplainOrderingOperation(
	op *explain.ExplainOrderingOperation,
	visited map[*explain.ExplainQueryBlock]struct{},
	opts explainTableWalkOptions,
	fn func(*explain.ExplainTableAccess) bool,
) bool {
	if op == nil {
		return false
	}
	if walkExplainTableAccess(op.Table, visited, opts, fn) {
		return true
	}
	if walkExplainNestedLoop(op.NestedLoop, visited, opts, fn) {
		return true
	}
	if opts.RecurseSubqueries {
		if walkExplainAttachedSubqueries(op.SelectListSubqueries, visited, opts, fn) {
			return true
		}
	}
	if walkExplainWindowingOperation(op.WindowingOperation, visited, opts, fn) {
		return true
	}
	if walkExplainGroupingOperation(op.GroupingOperation, visited, opts, fn) {
		return true
	}
	if walkExplainDuplicatesRemoval(op.DuplicatesRemoval, visited, opts, fn) {
		return true
	}
	return false
}

func walkExplainGroupingOperation(
	op *explain.ExplainGroupingOperation,
	visited map[*explain.ExplainQueryBlock]struct{},
	opts explainTableWalkOptions,
	fn func(*explain.ExplainTableAccess) bool,
) bool {
	if op == nil {
		return false
	}
	if walkExplainTableAccess(op.Table, visited, opts, fn) {
		return true
	}
	if walkExplainNestedLoop(op.NestedLoop, visited, opts, fn) {
		return true
	}
	if opts.RecurseSubqueries {
		if walkExplainAttachedSubqueries(op.SelectListSubqueries, visited, opts, fn) {
			return true
		}
	}
	if walkExplainOrderingOperation(op.OrderingOperation, visited, opts, fn) {
		return true
	}
	if walkExplainWindowingOperation(op.WindowingOperation, visited, opts, fn) {
		return true
	}
	if walkExplainDuplicatesRemoval(op.DuplicatesRemoval, visited, opts, fn) {
		return true
	}
	return false
}

func walkExplainWindowingOperation(
	op *explain.ExplainWindowingOperation,
	visited map[*explain.ExplainQueryBlock]struct{},
	opts explainTableWalkOptions,
	fn func(*explain.ExplainTableAccess) bool,
) bool {
	if op == nil {
		return false
	}
	if walkExplainTableAccess(op.Table, visited, opts, fn) {
		return true
	}
	if walkExplainNestedLoop(op.NestedLoop, visited, opts, fn) {
		return true
	}
	if walkExplainOrderingOperation(op.OrderingOperation, visited, opts, fn) {
		return true
	}
	if walkExplainGroupingOperation(op.GroupingOperation, visited, opts, fn) {
		return true
	}
	if walkExplainDuplicatesRemoval(op.DuplicatesRemoval, visited, opts, fn) {
		return true
	}
	if walkExplainBufferResult(op.BufferResult, visited, opts, fn) {
		return true
	}
	return false
}

func walkExplainDuplicatesRemoval(
	dr *explain.ExplainDuplicatesRemoval,
	visited map[*explain.ExplainQueryBlock]struct{},
	opts explainTableWalkOptions,
	fn func(*explain.ExplainTableAccess) bool,
) bool {
	if dr == nil {
		return false
	}
	if walkExplainTableAccess(dr.Table, visited, opts, fn) {
		return true
	}
	if walkExplainNestedLoop(dr.NestedLoop, visited, opts, fn) {
		return true
	}
	if opts.RecurseSubqueries {
		if walkExplainAttachedSubqueries(dr.SelectListSubqueries, visited, opts, fn) {
			return true
		}
	}
	if walkExplainOrderingOperation(dr.OrderingOperation, visited, opts, fn) {
		return true
	}
	if walkExplainGroupingOperation(dr.GroupingOperation, visited, opts, fn) {
		return true
	}
	if walkExplainWindowingOperation(dr.WindowingOperation, visited, opts, fn) {
		return true
	}
	return false
}

func walkExplainBufferResult(
	br *explain.ExplainBufferResult,
	visited map[*explain.ExplainQueryBlock]struct{},
	opts explainTableWalkOptions,
	fn func(*explain.ExplainTableAccess) bool,
) bool {
	if br == nil {
		return false
	}
	if walkExplainTableAccess(br.Table, visited, opts, fn) {
		return true
	}
	if walkExplainNestedLoop(br.NestedLoop, visited, opts, fn) {
		return true
	}
	if walkExplainOrderingOperation(br.OrderingOperation, visited, opts, fn) {
		return true
	}
	if walkExplainGroupingOperation(br.GroupingOperation, visited, opts, fn) {
		return true
	}
	if walkExplainWindowingOperation(br.WindowingOperation, visited, opts, fn) {
		return true
	}
	if walkExplainDuplicatesRemoval(br.DuplicatesRemoval, visited, opts, fn) {
		return true
	}
	return false
}

func walkExplainUnionResult(
	unionResult *explain.ExplainUnionResult,
	visited map[*explain.ExplainQueryBlock]struct{},
	opts explainTableWalkOptions,
	fn func(*explain.ExplainTableAccess) bool,
) bool {
	if unionResult == nil {
		return false
	}
	for _, spec := range unionResult.QuerySpecifications {
		if spec == nil {
			continue
		}
		if walkExplainQueryBlockTablesRecursive(spec.Explain, visited, opts, fn) {
			return true
		}
	}
	return false
}

func walkExplainAttachedSubqueries(
	subs []*explain.ExplainAttachedSubquery,
	visited map[*explain.ExplainQueryBlock]struct{},
	opts explainTableWalkOptions,
	fn func(*explain.ExplainTableAccess) bool,
) bool {
	for _, sub := range subs {
		if sub == nil {
			continue
		}
		if walkExplainQueryBlockTablesRecursive(sub.Explain, visited, opts, fn) {
			return true
		}
	}
	return false
}

func walkExplainSubqueries(
	subs []*explain.ExplainSubquery,
	visited map[*explain.ExplainQueryBlock]struct{},
	opts explainTableWalkOptions,
	fn func(*explain.ExplainTableAccess) bool,
) bool {
	for _, sub := range subs {
		if sub == nil {
			continue
		}
		if walkExplainQueryBlockTablesRecursive(sub.Explain, visited, opts, fn) {
			return true
		}
	}
	return false
}

func isVirtualExplainTableName(name string) bool {
	name = strings.TrimSpace(name)
	return strings.HasPrefix(name, "<") && strings.HasSuffix(name, ">")
}

func explainRefTableCandidates(ref string) []string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil
	}

	tokens := strings.FieldsFunc(ref, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$' || r == '.' || r == '`')
	})

	result := make([]string, 0, 2)
	seen := make(map[string]struct{}, 2)
	for _, token := range tokens {
		if !strings.Contains(token, ".") {
			continue
		}
		parts := strings.Split(token, ".")
		if len(parts) < 2 {
			continue
		}
		table := strings.TrimSpace(parts[len(parts)-2])
		table = strings.Trim(table, "`")
		if table == "" {
			continue
		}
		key := strings.ToLower(table)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, table)
	}
	return result
}

// checkMaxNestedSubquery 子查询嵌套层数超限
func (r *SubqueryRule) checkMaxNestedSubquery(ctx *AnalyzeContext) []*Issue {
	if ctx.Stmt == nil {
		return nil
	}

	maxDepth := ctx.rulePolicy().MaxNestedSubqueryDepth
	if maxDepth <= 0 {
		return nil
	}

	depth := calcNestedSubqueryDepth(ctx.Stmt)
	if depth <= maxDepth {
		return nil
	}
	tableName := ""
	if sel := getSelectStmt(ctx); sel != nil {
		tableName = extractFirstTableName(sel)
	}
	args := map[string]any{
		"Layer":    depth,
		"MaxLayer": maxDepth,
	}
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategorySubquery,
		Type:        IssueMaxNestedSubquery,
		Severity:    analysis.SeverityWarning,
		Clause:      "SUBQUERY",
		Table:       tableName,
		ExplainLine: -1,
		Message:     ctx.Localize(OptMaxNestedSubqueryMessage, args),
		MessageRef:  NewMessageRef(OptMaxNestedSubqueryMessage, args),
		Detail:      ctx.Localize(OptMaxNestedSubqueryDetail, nil),
		DetailRef:   NewMessageRef(OptMaxNestedSubqueryDetail, nil),
	}}
}

// checkMaxSubqueryCount 子查询数量超限
func (r *SubqueryRule) checkMaxSubqueryCount(ctx *AnalyzeContext) []*Issue {
	if ctx.Stmt == nil {
		return nil
	}

	maxCount := ctx.rulePolicy().MaxSubqueryCount
	if maxCount <= 0 {
		return nil
	}

	collector := &subqueryCollector{}
	ctx.Stmt.Accept(collector)

	count := len(collector.subqueries)
	if count <= maxCount {
		return nil
	}
	tableName := ""
	if sel := getSelectStmt(ctx); sel != nil {
		tableName = extractFirstTableName(sel)
	}
	args := map[string]any{
		"Count":    count,
		"MaxCount": maxCount,
	}
	return []*Issue{{
		ID:          nextIssueID("AST"),
		Source:      SourceAST,
		Category:    IssueCategorySubquery,
		Type:        IssueMaxSubqueryCount,
		Severity:    analysis.SeverityWarning,
		Clause:      "SUBQUERY",
		Table:       tableName,
		ExplainLine: -1,
		Message:     ctx.Localize(OptMaxSubqueryCountMessage, args),
		MessageRef:  NewMessageRef(OptMaxSubqueryCountMessage, args),
		Detail:      ctx.Localize(OptMaxSubqueryCountDetail, nil),
		DetailRef:   NewMessageRef(OptMaxSubqueryCountDetail, nil),
	}}
}

// checkNotInNull NOT IN 子查询列可能为 NULL
func (r *SubqueryRule) checkNotInNull(ctx *AnalyzeContext) []*Issue {
	if ctx.Stmt == nil || ctx.EnsureTableInfos() == nil {
		return nil
	}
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

			// 提取子查询 SELECT 的列名
			colExpr, ok := selectStmt.Fields.Fields[0].Expr.(*parser.ColumnNameExpr)
			if !ok {
				return
			}
			colNameL := colExpr.Name.GetColumnNameL()
			if colNameL == "" {
				return
			}
			colNameO := colExpr.Name.GetColumnNameO()
			if colNameO == "" {
				colNameO = colNameL
			}

			tableNameL := strings.ToLower(fromTableName)
			tableInfo, resolvedColNameL := ctx.ResolveTableColumnToPhysical(tableNameL, colNameL)
			if tableInfo == nil || resolvedColNameL == "" {
				return
			}

			isNullableCol := ""

			// 检查列是否可为 NULL
			if col := tableInfo.GetColumn(resolvedColNameL); col != nil && col.IsNullable {
				isNullableCol = col.Name
			}
			if isNullableCol != "" {
				args := map[string]any{"Column": isNullableCol}
				issues = append(issues, &Issue{
					ID:          nextIssueID("AST"),
					Source:      SourceAST,
					Category:    IssueCategorySubquery,
					Type:        IssueNotInNullableColumn,
					Severity:    analysis.SeverityWarning,
					Clause:      "WHERE",
					Table:       fromTableName,
					Columns:     []string{colNameO},
					ExplainLine: -1,
					ExprSQL:     "NOT IN (subquery)",
					Message:     ctx.Localize(OptNotInNullableColumnMessage, args),
					MessageRef:  NewMessageRef(OptNotInNullableColumnMessage, args),
					Detail:      ctx.Localize(OptNotInNullableColumnDetail, nil),
					DetailRef:   NewMessageRef(OptNotInNullableColumnDetail, nil),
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
	subquery     *parser.SubqueryExpr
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
					subquery:     sub,
					subqueryText: subquerySQLText(sub),
					op:           opLit,
				})
			}
			if sub, ok := n.R.(*parser.SubqueryExpr); ok {
				v.items = append(v.items, scalarSubqueryInfo{
					subquery:     sub,
					subqueryText: subquerySQLText(sub),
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

func subqueryStartOffset(sub *parser.SubqueryExpr, fallback int) int {
	if sub != nil {
		if pos := sub.OriginTextPosition(); pos > 0 {
			return pos
		}
		if sel, ok := sub.Query.(*parser.SelectStmt); ok {
			if pos := sel.OriginTextPosition(); pos > 0 {
				return pos
			}
			if sel.Fields != nil && len(sel.Fields.Fields) > 0 && sel.Fields.Fields[0] != nil && sel.Fields.Fields[0].Offset > 0 {
				return sel.Fields.Fields[0].Offset
			}
		}
	}
	if fallback > 0 {
		return fallback
	}
	return 0
}

// subquerySQLText returns the complete SQL body without the expression wrapper.
// Message templates add their own parentheses around the subquery.
func subquerySQLText(subquery *parser.SubqueryExpr) string {
	if subquery == nil {
		return ""
	}
	text := strings.TrimSpace(subquery.OriginalText())
	if len(text) >= 2 && text[0] == '(' && text[len(text)-1] == ')' {
		return strings.TrimSpace(text[1 : len(text)-1])
	}
	return text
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
