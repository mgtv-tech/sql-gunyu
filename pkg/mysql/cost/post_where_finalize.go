package cost

import (
	"math"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func subqueryAttachmentRank(subquery *LogicalSubquery) int {
	if subquery == nil {
		return 10
	}
	switch subquery.Type {
	case SubqueryTypeExists:
		return 0
	case SubqueryTypeIn:
		return 1
	case SubqueryTypeNotIn, SubqueryTypeNotExists:
		return 3
	default:
		return 2
	}
}

func isPostFilterRootOperator(operator PlanOperator) bool {
	switch operator {
	case PlanLimit, PlanSort, PlanDistinct, PlanGroup, PlanWindow:
		return true
	default:
		return false
	}
}

func detachPostFilterRootOperators(root *PlanNode) (*PlanNode, []*PlanNode) {
	var operators []*PlanNode
	for root != nil && isPostFilterRootOperator(root.Operator) && len(root.Children) == 1 {
		operators = append(operators, root)
		root = root.Children[0]
	}
	return root, operators
}

func (b *InternalWhatIfBackend) finishNestedExistsPlan(query *LogicalQuery, root *PlanNode) *PlanNode {
	return b.finishPostWherePlan(query, root, nil, RecommendationOptimizeOptions(), false)
}

func (b *InternalWhatIfBackend) finishParameterizedExistencePlan(query *LogicalQuery, root *PlanNode,
	probe *existenceProbe, design *PhysicalDesign, options OptimizeOptions, excludeSelectSubquerySort bool) (*PlanNode, bool) {
	if query == nil || root == nil {
		return root, false
	}
	var count, offset int64
	hasLimit := false
	if limit := logicalQueryLimit(query.Statement); limit != nil {
		var countOK, offsetOK bool
		count, countOK = integerExprValue(limit.Count)
		offset, offsetOK = integerExprValue(limit.Offset)
		hasLimit = countOK && offsetOK && count >= 0 && offset >= 0
	}
	sorted := root
	if selectStmt, ok := query.Statement.(*parser.SelectStmt); ok && selectStmt.OrderBy != nil && len(selectStmt.OrderBy.Items) > 0 {
		ordered := false
		if len(query.Tables) >= 2 {
			sorted, ordered = orderedJoinPlan(query, sorted, design, options)
		} else {
			ordered = b.nestedPlanProvidesOrder(query, sorted)
		}
		if !ordered {
			cost := b.estimatePostWhereSortCost(query, sorted, options, excludeSelectSubquerySort, hasLimit, count, offset)
			sorted = wrapPlanNode(sorted, PlanSort, cost, sorted.OutputRows, true)
		}
	}
	if !hasLimit {
		return sorted, false
	}
	if sorted == root {
		if limited, applied, earlyStopped := applyParameterizedExistenceLimit(query, root, probe, count, offset); applied {
			return limited, earlyStopped
		}
	}
	return applyPostWhereLimit(query, sorted, count, offset, options), false
}

func (b *InternalWhatIfBackend) finishPostWherePlan(query *LogicalQuery, root *PlanNode,
	design *PhysicalDesign, options OptimizeOptions, excludeSelectSubquerySort bool) *PlanNode {
	if query == nil || root == nil {
		return root
	}
	var count, offset int64
	hasLimit := false
	if limit := logicalQueryLimit(query.Statement); limit != nil {
		var countOK, offsetOK bool
		count, countOK = integerExprValue(limit.Count)
		offset, offsetOK = integerExprValue(limit.Offset)
		hasLimit = countOK && offsetOK && count >= 0 && offset >= 0
	}
	if selectStmt, ok := query.Statement.(*parser.SelectStmt); ok && selectStmt.OrderBy != nil && len(selectStmt.OrderBy.Items) > 0 {
		ordered := false
		if len(query.Tables) >= 2 {
			root, ordered = orderedJoinPlan(query, root, design, options)
		} else {
			ordered = b.nestedPlanProvidesOrder(query, root)
		}
		if !ordered {
			cost := b.estimatePostWhereSortCost(query, root, options, excludeSelectSubquerySort, hasLimit, count, offset)
			root = wrapPlanNode(root, PlanSort, cost, root.OutputRows, true)
		}
	}
	if !hasLimit {
		return root
	}
	return applyPostWhereLimit(query, root, count, offset, options)
}

func (b *InternalWhatIfBackend) estimatePostWhereSortCost(query *LogicalQuery, root *PlanNode,
	options OptimizeOptions, excludeSelectSubquerySort, hasLimit bool, count, offset int64) float64 {
	if excludeSelectSubquerySort {
		return 0
	}
	rowWidth := int64(estimatedSortRowSize80)
	if query != nil && len(query.Tables) > 0 {
		var sumWidth int64
		for _, t := range query.Tables {
			sumWidth += sortRowSizeBytes(b.tableInfoForLogical(t))
		}
		if sumWidth > 0 {
			rowWidth = sumWidth
		}
	}
	sortRows := planCostRows(root)
	if !options.WholeQueryCost && hasLimit && offset < sortRows && count < sortRows-offset {
		return 0
	}
	return estimateSortCostForOptions(NewCostContext(b.DBCtx), sortRows, rowWidth, options)
}

func applyPostWhereLimit(query *LogicalQuery, root *PlanNode, count, offset int64, options OptimizeOptions) *PlanNode {
	if queryCalculatesFoundRows(query) {
		return buildLimitPlanWithFullInput(root, count, offset)
	}
	if correlatedProbeCostCanStopEarly(root) {
		return buildLimitPlanWithCostEarlyStop(root, count, offset)
	}
	if options.WholeQueryCost {
		// The cumulative reads of a hash semi-join or loose scan include its
		// full build/probe input. With no per-probe prefix estimate, retain
		// both cost and read work.
		return buildLimitPlanWithCostPolicy(root, count, offset, false, false)
	}
	return buildLimitPlan(root, count, offset)
}

func (b *InternalWhatIfBackend) reapplyPostFilterRootOperators(query *LogicalQuery, root *PlanNode,
	operators []*PlanNode, design *PhysicalDesign, options OptimizeOptions,
	excludeSelectSubquerySort, hadWhereSubqueries bool) *PlanNode {
	var hasSort, hasLimit bool
	var limitCount, limitOffset int64
	for _, op := range operators {
		if op == nil {
			continue
		}
		if op.Operator == PlanSort {
			hasSort = true
		}
		if op.Operator == PlanLimit {
			if c, cok := planDetailInt64(op.Details, "count"); cok {
				if o, ook := planDetailInt64(op.Details, "offset"); ook {
					hasLimit, limitCount, limitOffset = true, c, o
				}
			}
		}
	}
	orderEnsured := false
	ensureOrderBeforeLimit := func() {
		if orderEnsured {
			return
		}
		orderEnsured = true
		if !hadWhereSubqueries || hasSort || query == nil {
			return
		}
		selectStmt, ok := query.Statement.(*parser.SelectStmt)
		if !ok || selectStmt.OrderBy == nil || len(selectStmt.OrderBy.Items) == 0 {
			return
		}
		ordered := false
		if options.WholeQueryCost {
			if len(query.Tables) >= 2 {
				root, ordered = orderedJoinPlan(query, root, design, options)
			} else {
				ordered = b.nestedPlanProvidesOrder(query, root)
			}
		} else {
			ordered = planPreservesOuterOrder(root)
		}
		if !ordered {
			sortCost := b.estimatePostWhereSortCost(query, root, options, excludeSelectSubquerySort, hasLimit, limitCount, limitOffset)
			root = wrapPlanNode(root, PlanSort, sortCost, root.OutputRows, true)
			hasSort = true
		}
	}
	for i := len(operators) - 1; i >= 0; i-- {
		original := operators[i]
		if original.Operator == PlanLimit {
			ensureOrderBeforeLimit()
			count, countOK := planDetailInt64(original.Details, "count")
			offset, offsetOK := planDetailInt64(original.Details, "offset")
			if countOK && offsetOK {
				if foundRows, _ := original.Details["calc_found_rows"].(bool); foundRows {
					root = buildLimitPlanWithFullInput(root, count, offset)
				} else if correlatedProbeCostCanStopEarly(root) {
					root = buildLimitPlanWithCostEarlyStop(root, count, offset)
				} else if options.WholeQueryCost && hadWhereSubqueries {
					root = buildLimitPlanWithCostPolicy(root, count, offset, false, false)
				} else {
					root = buildLimitPlan(root, count, offset)
				}
				continue
			}
		}
		originalChild := original.Children[0]
		operatorCost := math.Max(original.TotalCost-originalChild.TotalCost, 0)
		if original.Operator == PlanSort {
			if excludeSelectSubquerySort {
				operatorCost = 0
			} else if options.WholeQueryCost && hadWhereSubqueries {
				// Reprice PlanSort on the post-filter cardinality rather than
				// reusing the pre-subquery sort cost.
				operatorCost = b.estimatePostWhereSortCost(query, root, options, false, hasLimit, limitCount, limitOffset)
			}
		}
		cloned := *original
		cloned.Details = cloneAccessPathDetails(original.Details)
		if original.Operator == PlanDistinct && options.WholeQueryCost && hadWhereSubqueries {
			operatorCost = float64(planCostRows(root)) * NewCostContext(b.DBCtx).Cost.RowEvaluateCost
			cloned.OutputRows = minInt64(original.OutputRows, root.OutputRows)
			cloned.CostRows = minInt64(planCostRows(original), planCostRows(root))
		}
		if original.Operator == PlanSort && options.WholeQueryCost && hadWhereSubqueries {
			cloned.OutputRows = root.OutputRows
			cloned.CostRows = planCostRows(root)
		}
		if unitCost, ok := original.Details["aggregation_unit_cost"].(float64); ok && original.Operator == PlanGroup {
			// WHERE subqueries run below aggregation. Reprice the work objective
			// for the filtered input rather than reusing its pre-filter CPU cost.
			operatorCost = float64(root.OutputRows) * unitCost
			cloned.Details = make(map[string]any, len(original.Details))
			for key, value := range original.Details {
				cloned.Details[key] = value
			}
			cloned.Details["input_rows"] = root.OutputRows
			cloned.Details["operator_cost"] = operatorCost
			if scalar, _ := original.Details["scalar_aggregate"].(bool); !scalar {
				cloned.OutputRows = minInt64(original.OutputRows, root.OutputRows)
			}
			cloned.CostRows = cloned.OutputRows
		}
		cloned.Children = []*PlanNode{root}
		cloned.TotalCost = root.TotalCost + operatorCost
		cloned.RowsExamined = root.RowsExamined
		cloned.UsedIndexes = append([]IndexRef(nil), root.UsedIndexes...)
		if !original.Pipeline {
			cloned.StartupCost = cloned.TotalCost
			cloned.RunCost = 0
		}
		root = &cloned
	}
	ensureOrderBeforeLimit()
	return root
}

func planPreservesOuterOrder(node *PlanNode) bool {
	for node != nil {
		switch node.Operator {
		case PlanFirstMatch, PlanCorrelatedSubquery, PlanScalarSubqueryOnce:
			if len(node.Children) == 0 {
				return false
			}
			node = node.Children[0]
		case PlanIndexScan, PlanTableScan, PlanNestedLoopJoin, PlanLeftOuterJoin, PlanFilter:
			return true
		default:
			return false
		}
	}
	return false
}

func correlatedProbeCostCanStopEarly(root *PlanNode) bool {
	if root == nil || root.Operator != PlanCorrelatedSubquery || !root.Pipeline {
		return false
	}
	location, _ := root.Details["location"].(string)
	strategy, _ := root.Details["strategy"].(string)
	return location == "WHERE" && strategy == "ROW_BY_ROW"
}

func orderByUsesSelectSubqueryAlias(stmt parser.StmtNode) bool {
	selectStmt, ok := stmt.(*parser.SelectStmt)
	if !ok || selectStmt.Fields == nil || selectStmt.OrderBy == nil {
		return false
	}
	aliases := make(map[string]bool)
	for _, field := range selectStmt.Fields.Fields {
		if field == nil || field.AsName.L == "" || !expressionContainsSubquery(field.Expr) {
			continue
		}
		aliases[strings.ToLower(field.AsName.L)] = true
	}
	for _, item := range selectStmt.OrderBy.Items {
		column, ok := item.Expr.(*parser.ColumnNameExpr)
		if ok && column.Name.Table.L == "" && aliases[strings.ToLower(column.Name.GetColumnNameL())] {
			return true
		}
	}
	return false
}

// expressionContainsSubquery performs a read-only AST walk without calling
// parser.Node.Accept, which writes child pointers back in place and races when
// concurrent candidate evaluations share a *LogicalQuery.
func expressionContainsSubquery(expr parser.ExprNode) bool {
	switch node := expr.(type) {
	case nil:
		return false
	case *parser.SubqueryExpr:
		return true
	case *parser.ExistsSubqueryExpr:
		return expressionContainsSubquery(node.Sel)
	case *parser.CompareSubqueryExpr:
		return expressionContainsSubquery(node.L) || expressionContainsSubquery(node.R)
	case *parser.BinaryOperationExpr:
		return expressionContainsSubquery(node.L) || expressionContainsSubquery(node.R)
	case *parser.UnaryOperationExpr:
		return expressionContainsSubquery(node.V)
	case *parser.ParenthesesExpr:
		return expressionContainsSubquery(node.Expr)
	case *parser.FuncCallExpr:
		for _, arg := range node.Args {
			if expressionContainsSubquery(arg) {
				return true
			}
		}
		return false
	case *parser.AggregateFuncExpr:
		for _, arg := range node.Args {
			if expressionContainsSubquery(arg) {
				return true
			}
		}
		return false
	case *parser.FuncCastExpr:
		return expressionContainsSubquery(node.Expr)
	case *parser.SetCollationExpr:
		return expressionContainsSubquery(node.Expr)
	case *parser.MatchAgainst:
		return expressionContainsSubquery(node.Against)
	case *parser.PatternInExpr:
		if node.Sel != nil || expressionContainsSubquery(node.Expr) {
			return true
		}
		for _, item := range node.List {
			if expressionContainsSubquery(item) {
				return true
			}
		}
		return false
	case *parser.PatternLikeOrIlikeExpr:
		return expressionContainsSubquery(node.Expr) || expressionContainsSubquery(node.Pattern)
	case *parser.PatternRegexpExpr:
		return expressionContainsSubquery(node.Expr) || expressionContainsSubquery(node.Pattern)
	case *parser.BetweenExpr:
		return expressionContainsSubquery(node.Expr) || expressionContainsSubquery(node.Left) || expressionContainsSubquery(node.Right)
	case *parser.CaseExpr:
		if expressionContainsSubquery(node.Value) || expressionContainsSubquery(node.ElseClause) {
			return true
		}
		for _, wc := range node.WhenClauses {
			if wc != nil && (expressionContainsSubquery(wc.Expr) || expressionContainsSubquery(wc.Result)) {
				return true
			}
		}
		return false
	case *parser.WhenClause:
		return expressionContainsSubquery(node.Expr) || expressionContainsSubquery(node.Result)
	case *parser.RowExpr:
		for _, val := range node.Values {
			if expressionContainsSubquery(val) {
				return true
			}
		}
		return false
	case *parser.IsNullExpr:
		return expressionContainsSubquery(node.Expr)
	case *parser.IsTruthExpr:
		return expressionContainsSubquery(node.Expr)
	case *parser.VariableExpr:
		return expressionContainsSubquery(node.Value)
	case *parser.WindowFuncExpr:
		for _, arg := range node.Args {
			if expressionContainsSubquery(arg) {
				return true
			}
		}
		return windowSpecContainsSubquery(&node.Spec)
	default:
		return false
	}
}

func windowSpecContainsSubquery(spec *parser.WindowSpec) bool {
	if spec == nil {
		return false
	}
	if spec.PartitionBy != nil {
		for _, item := range spec.PartitionBy.Items {
			if item != nil && expressionContainsSubquery(item.Expr) {
				return true
			}
		}
	}
	if spec.OrderBy != nil {
		for _, item := range spec.OrderBy.Items {
			if item != nil && expressionContainsSubquery(item.Expr) {
				return true
			}
		}
	}
	if spec.Frame != nil {
		if expressionContainsSubquery(spec.Frame.Extent.Start.Expr) || expressionContainsSubquery(spec.Frame.Extent.End.Expr) {
			return true
		}
	}
	return false
}

func expressionContainsSubqueryComparison(expr parser.ExprNode) bool {
	switch node := expr.(type) {
	case nil:
		return false
	case *parser.PatternInExpr:
		if node.Sel != nil {
			return false
		}
		if expressionContainsSubqueryComparison(node.Expr) {
			return true
		}
		for _, item := range node.List {
			if expressionContainsSubqueryComparison(item) {
				return true
			}
		}
		return false
	case *parser.ExistsSubqueryExpr:
		return false
	case *parser.CompareSubqueryExpr, *parser.SubqueryExpr:
		return true
	case *parser.BinaryOperationExpr:
		return expressionContainsSubqueryComparison(node.L) || expressionContainsSubqueryComparison(node.R)
	case *parser.UnaryOperationExpr:
		return expressionContainsSubqueryComparison(node.V)
	case *parser.ParenthesesExpr:
		return expressionContainsSubqueryComparison(node.Expr)
	default:
		return false
	}
}

func planDetailInt64(details map[string]any, key string) (int64, bool) {
	if details == nil {
		return 0, false
	}
	switch value := details[key].(type) {
	case int64:
		return value, true
	case int:
		return int64(value), true
	default:
		return 0, false
	}
}
