package cost

import (
	"context"
	"fmt"
	"math"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

func (b *InternalWhatIfBackend) optimizeOuterJoin(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, options OptimizeOptions) (*QueryPlanEstimate, error) {
	if query == nil || (query.JoinTree == nil && query.OuterJoin == nil) {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"OUTER JOIN structure is incomplete"}}, nil
	}
	if query.JoinTree != nil {
		best, err := b.optimizeJoinTree(ctx, query, query.JoinTree, design, options)
		if err != nil {
			return nil, err
		}
		if best == nil || best.plan == nil {
			return &QueryPlanEstimate{Valid: false, Unsupported: []string{"OUTER JOIN tree could not be planned"}}, nil
		}
		root := b.applyJoinRootOperatorsWithOptions(query, best.plan, design, options)
		estimate := &QueryPlanEstimate{
			Valid:      true,
			Root:       root,
			Confidence: best.confidence,
			Warnings:   uniqueCostStrings(best.warnings),
		}
		finalizePlanEstimate(estimate)
		return estimate, nil
	}
	if len(query.Tables) != 2 {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"OUTER JOIN structure is incomplete"}}, nil
	}
	return b.optimizeDirectOuterJoin(ctx, query, query.OuterJoin, design, options)
}

func (b *InternalWhatIfBackend) optimizeDirectOuterJoin(ctx context.Context, query *LogicalQuery,
	join *LogicalOuterJoin, design *PhysicalDesign, options OptimizeOptions) (*QueryPlanEstimate, error) {
	preservedTable := query.Tables[join.PreservedTableID]
	innerTable := query.Tables[join.InnerTableID]
	preserved, err := b.estimateJoinBaseTable(ctx, preservedTable, design, nil, options)
	if err != nil {
		return nil, err
	}
	inner, err := b.estimateJoinBaseTable(ctx, innerTable, design, nil, options)
	if err != nil {
		return nil, err
	}
	if preserved == nil || inner == nil || preserved.plan == nil || inner.plan == nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"OUTER JOIN relation statistics are unavailable"}}, nil
	}

	baseRows := make([]int64, len(query.Tables))
	baseCostRows := make([]int64, len(query.Tables))
	baseRows[preservedTable.ID] = preserved.plan.OutputRows
	baseRows[innerTable.ID] = inner.plan.OutputRows
	baseCostRows[preservedTable.ID] = planCostRows(preserved.plan)
	baseCostRows[innerTable.ID] = planCostRows(inner.plan)
	subsetRows, cardinalityConfidence, cardinalityWarnings := b.cachedJoinSubsetRows(query, baseRows)
	subsetCostRows, _, _ := b.cachedJoinSubsetRows(query, baseCostRows)
	innerJoinRows := applyResidualSelectivity(subsetRows[(1<<len(query.Tables))-1],
		b.joinResidualSelectivity(query, join.Residuals))
	costRows := applyResidualSelectivity(subsetCostRows[(1<<len(query.Tables))-1],
		b.joinResidualSelectivity(query, join.Residuals))
	outputRows := innerJoinRows
	if outputRows < preserved.plan.OutputRows {
		outputRows = preserved.plan.OutputRows
	}

	lookup, lookupConfidence, lookupWarnings := b.parameterizedLookupPlanWithResiduals(innerTable,
		join.Predicates, join.Residuals, design, inner.plan, options)
	lookupCostRows := parameterizedJoinCostRows(preserved.plan, lookup, costRows)
	nestedLoop := buildNestedLoopPlan(preserved.plan, lookup, outputRows, lookupCostRows, join.Predicates)
	hashJoin := b.buildHashJoinPlan(preserved.plan, inner.plan, outputRows, costRows, join.Predicates)
	algorithm := "NESTED_LOOP"
	root := nestedLoop
	confidence := minFloat(preserved.confidence, lookupConfidence, cardinalityConfidence)
	warnings := append(append(append([]string(nil), preserved.warnings...), lookupWarnings...), cardinalityWarnings...)
	if bka := b.buildBatchedKeyAccessPlan(preserved.plan, lookup, innerTable,
		outputRows, lookupCostRows, join.Predicates, options); bka != nil && bka.TotalCost < root.TotalCost {
		algorithm = "BKA"
		root = bka
		confidence = minFloat(preserved.confidence, lookupConfidence, cardinalityConfidence, 0.72)
	}
	if hashJoin.TotalCost < nestedLoop.TotalCost {
		if hashJoin.TotalCost < root.TotalCost {
			algorithm = "HASH_JOIN"
			root = hashJoin
			confidence = minFloat(preserved.confidence, inner.confidence, cardinalityConfidence)
			warnings = append(append(append([]string(nil), preserved.warnings...), inner.warnings...), cardinalityWarnings...)
		}
	}
	if algorithm == "HASH_JOIN" {
		root.CostRows = clampRows(float64(planCostRows(preserved.plan)) * float64(planCostRows(inner.plan)))
		applyOuterAntiFilterCost(query, root, preserved.plan, inner.plan,
			map[int]bool{innerTable.ID: true})
	}

	nullExtendedRows := outputRows - innerJoinRows
	if nullExtendedRows > 0 {
		nullCost := float64(nullExtendedRows) * NewCostContext(b.DBCtx).Cost.RowEvaluateCost
		root.TotalCost += nullCost
		root.RunCost += nullCost
	}
	root.OutputRows = outputRows
	root.Details = map[string]any{
		"algorithm":          algorithm,
		"preserved_table":    preservedTable.Alias,
		"inner_table":        innerTable.Alias,
		"null_extended_rows": nullExtendedRows,
		"predicates":         joinPredicateDetails(join.Predicates),
		"residuals":          joinResidualDetails(join.Residuals),
	}
	switch join.Type {
	case parser.LeftJoin:
		root.Operator = PlanLeftOuterJoin
	case parser.RightJoin:
		root.Operator = PlanRightOuterJoin
	default:
		return nil, fmt.Errorf("unsupported OUTER JOIN type %d", join.Type)
	}
	root.RunCost = math.Max(root.TotalCost-root.StartupCost, 0)
	root = b.applyJoinRootOperatorsWithOptions(query, root, design, options)
	estimate := &QueryPlanEstimate{
		Valid:      true,
		Root:       root,
		Confidence: confidence,
		Warnings:   uniqueCostStrings(warnings),
	}
	finalizePlanEstimate(estimate)
	return estimate, nil
}

func (b *InternalWhatIfBackend) optimizeJoinTree(ctx context.Context, query *LogicalQuery, tree *LogicalJoinTree,
	design *PhysicalDesign, options OptimizeOptions) (*joinMemoEntry, error) {
	if tree == nil {
		return nil, nil
	}
	if tree.TableID >= 0 {
		if tree.TableID >= len(query.Tables) {
			return nil, fmt.Errorf("JOIN tree references unknown table id %d", tree.TableID)
		}
		return b.estimateJoinBaseTable(ctx, query.Tables[tree.TableID], design, nil, options)
	}
	left, err := b.optimizeJoinTree(ctx, query, tree.Left, design, options)
	if err != nil {
		return nil, err
	}
	right, err := b.optimizeJoinTree(ctx, query, tree.Right, design, options)
	if err != nil {
		return nil, err
	}
	if left == nil || right == nil || left.plan == nil || right.plan == nil {
		return nil, nil
	}
	switch tree.JoinType {
	case parser.LeftJoin:
		return b.buildOuterJoinTreeNode(query, tree, left, right, tree.Left, tree.Right, parser.LeftJoin, design, options)
	case parser.RightJoin:
		return b.buildOuterJoinTreeNode(query, tree, right, left, tree.Right, tree.Left, parser.RightJoin, design, options)
	default:
		return b.buildInnerJoinTreeNode(query, tree, left, right)
	}
}

func (b *InternalWhatIfBackend) buildInnerJoinTreeNode(query *LogicalQuery, tree *LogicalJoinTree,
	left, right *joinMemoEntry) (*joinMemoEntry, error) {
	leftRows := strictJoinInputRows(tree.Left, left.plan, tree.Predicates)
	rightRows := strictJoinInputRows(tree.Right, right.plan, tree.Predicates)
	rows, cardinalityConfidence, cardinalityWarnings := b.estimateJoinRowsForPredicates(query, tree.Predicates, leftRows, rightRows)
	costRows, _, _ := b.estimateJoinRowsForPredicates(query, tree.Predicates,
		planCostRows(left.plan), planCostRows(right.plan))
	residualSelectivity := b.joinResidualSelectivity(query, tree.Residuals)
	rows = applyResidualSelectivity(rows, residualSelectivity)
	costRows = applyResidualSelectivity(costRows, residualSelectivity)
	nestedLoop := buildNestedLoopPlan(left.plan, right.plan, rows, costRows, tree.Predicates)
	best := &joinMemoEntry{
		plan:       nestedLoop,
		confidence: minFloat(left.confidence, right.confidence, cardinalityConfidence),
		warnings:   uniqueCostStrings(append(append(append([]string(nil), left.warnings...), right.warnings...), cardinalityWarnings...)),
	}
	if hasEquiJoinPredicate(tree.Predicates) {
		hashJoin := b.buildHashJoinPlan(left.plan, right.plan, rows, costRows, tree.Predicates)
		hashEntry := &joinMemoEntry{
			plan:       hashJoin,
			confidence: minFloat(left.confidence, right.confidence, cardinalityConfidence),
			warnings:   best.warnings,
		}
		best = cheaperJoinEntry(best, hashEntry)
	}
	return best, nil
}

// A strict parent join predicate rejects rows null-extended by its immediate
// outer-join child when it references that child's non-preserved side.
func strictJoinInputRows(child *LogicalJoinTree, plan *PlanNode, predicates []LogicalJoinPredicate) int64 {
	nullRows, _ := plan.Details["null_extended_rows"].(int64)
	if nullRows <= 0 {
		return plan.OutputRows
	}
	nullable := child.Right
	if child.JoinType == parser.RightJoin {
		nullable = child.Left
	}
	ids := joinTreeTableIDs(nullable)
	for _, predicate := range predicates {
		if predicate.Op != parser.OpNullEQ && (ids[predicate.Left.TableID] || ids[predicate.Right.TableID]) {
			return plan.OutputRows - nullRows
		}
	}
	return plan.OutputRows
}

func (b *InternalWhatIfBackend) buildOuterJoinTreeNode(query *LogicalQuery, tree *LogicalJoinTree,
	preserved, inner *joinMemoEntry, preservedTree, innerTree *LogicalJoinTree, joinType parser.JoinType,
	design *PhysicalDesign, options OptimizeOptions) (*joinMemoEntry, error) {
	innerRows, cardinalityConfidence, cardinalityWarnings := b.estimateJoinRowsForPredicates(
		query, tree.Predicates, preserved.plan.OutputRows, inner.plan.OutputRows)
	costRows, _, _ := b.estimateJoinRowsForPredicates(
		query, tree.Predicates, planCostRows(preserved.plan), planCostRows(inner.plan))
	innerRows = applyResidualSelectivity(innerRows, b.joinResidualSelectivity(query, tree.Residuals))
	outputRows := innerRows
	if outputRows < preserved.plan.OutputRows {
		outputRows = preserved.plan.OutputRows
	}
	lookup := inner.plan
	lookupConfidence := inner.confidence
	lookupWarnings := append([]string(nil), inner.warnings...)
	innerTable := singleJoinTreeTable(query, innerTree)
	if innerTable != nil {
		lookup, lookupConfidence, lookupWarnings = b.parameterizedLookupPlanWithResiduals(innerTable,
			tree.Predicates, tree.Residuals, design, inner.plan, options)
	}
	lookupCostRows := parameterizedJoinCostRows(preserved.plan, lookup, costRows)
	nestedLoop := buildNestedLoopPlan(preserved.plan, lookup, outputRows, lookupCostRows, tree.Predicates)
	algorithm := "NESTED_LOOP"
	root := nestedLoop
	confidence := minFloat(preserved.confidence, lookupConfidence, cardinalityConfidence)
	warnings := uniqueCostStrings(append(append(append([]string(nil), preserved.warnings...), lookupWarnings...), cardinalityWarnings...))
	if innerTable != nil {
		if bka := b.buildBatchedKeyAccessPlan(preserved.plan, lookup, innerTable,
			outputRows, lookupCostRows, tree.Predicates, options); bka != nil && bka.TotalCost < root.TotalCost {
			algorithm = "BKA"
			root = bka
			confidence = minFloat(preserved.confidence, lookupConfidence, cardinalityConfidence, 0.72)
		}
	}
	if hasEquiJoinPredicate(tree.Predicates) {
		hashJoin := b.buildHashJoinPlan(preserved.plan, inner.plan, outputRows, costRows, tree.Predicates)
		if hashJoin.TotalCost < root.TotalCost {
			algorithm = "HASH_JOIN"
			root = hashJoin
			confidence = minFloat(preserved.confidence, inner.confidence, cardinalityConfidence)
			warnings = uniqueCostStrings(append(append(append([]string(nil), preserved.warnings...), inner.warnings...), cardinalityWarnings...))
		}
	}
	if algorithm == "HASH_JOIN" {
		root.CostRows = clampRows(float64(planCostRows(preserved.plan)) * float64(planCostRows(inner.plan)))
		applyOuterAntiFilterCost(query, root, preserved.plan, inner.plan,
			joinTreeTableIDs(innerTree))
	}
	nullExtendedRows := outputRows - innerRows
	if nullExtendedRows > 0 {
		nullCost := float64(nullExtendedRows) * NewCostContext(b.DBCtx).Cost.RowEvaluateCost
		root.TotalCost += nullCost
		root.RunCost += nullCost
	}
	root.OutputRows = outputRows
	root.Operator = PlanLeftOuterJoin
	if joinType == parser.RightJoin {
		root.Operator = PlanRightOuterJoin
	}
	root.Details = map[string]any{
		"algorithm":          algorithm,
		"preserved_table":    joinTreeLabel(query, preservedTree),
		"inner_table":        joinTreeLabel(query, innerTree),
		"null_extended_rows": nullExtendedRows,
		"predicates":         joinPredicateDetails(tree.Predicates),
		"residuals":          joinResidualDetails(tree.Residuals),
	}
	root.RunCost = math.Max(root.TotalCost-root.StartupCost, 0)
	return &joinMemoEntry{plan: root, confidence: confidence, warnings: warnings}, nil
}

func (b *InternalWhatIfBackend) joinResidualSelectivity(query *LogicalQuery, residuals []LogicalJoinResidual) float64 {
	selectivity := float64(1)
	for _, residual := range residuals {
		if residual.Expr == nil {
			continue
		}
		if len(residual.TableIDs) == 1 && query != nil && residual.TableIDs[0] >= 0 && residual.TableIDs[0] < len(query.Tables) {
			table := query.Tables[residual.TableIDs[0]]
			if table != nil {
				if info := b.tableInfoForLogical(table); info != nil {
					selectivity *= clampSelectivity(estimateExprTreeSelectivity(residual.Expr, info))
					continue
				}
			}
		}
		selectivity *= 0.25
	}
	return clampSelectivity(selectivity)
}

func applyResidualSelectivity(rows int64, selectivity float64) int64 {
	if rows <= 0 {
		return rows
	}
	return clampRows(float64(rows) * clampSelectivity(selectivity))
}

func applyOuterAntiFilterCost(query *LogicalQuery, root, preserved, inner *PlanNode,
	innerTableIDs map[int]bool) {
	if root == nil || preserved == nil || inner == nil || query == nil || query.Root == nil ||
		!hasOuterJoinNullFilter(query.Root.GetWhereExpr(), query.Tables, innerTableIDs) {
		return
	}
	const mysqlOuterAntiFilter = 0.10
	baseCost := preserved.TotalCost + inner.TotalCost
	joinCost := math.Max(root.TotalCost-baseCost, 0)
	root.TotalCost = baseCost + joinCost*mysqlOuterAntiFilter
	root.CostRows = clampRows(float64(planCostRows(root)) * mysqlOuterAntiFilter)
	root.StartupCost = math.Min(root.StartupCost, root.TotalCost)
	root.RunCost = math.Max(root.TotalCost-root.StartupCost, 0)
}

func hasOuterJoinNullFilter(expr parser.ExprNode, tables []*LogicalTable, innerTableIDs map[int]bool) bool {
	switch node := expr.(type) {
	case *parser.ParenthesesExpr:
		return hasOuterJoinNullFilter(node.Expr, tables, innerTableIDs)
	case *parser.BinaryOperationExpr:
		return hasOuterJoinNullFilter(node.L, tables, innerTableIDs) ||
			hasOuterJoinNullFilter(node.R, tables, innerTableIDs)
	case *parser.IsNullExpr:
		if node.Not {
			return false
		}
		column, ok := node.Expr.(*parser.ColumnNameExpr)
		if !ok {
			return false
		}
		for id := range innerTableIDs {
			if id < 0 || id >= len(tables) || tables[id] == nil {
				continue
			}
			for _, name := range columnTableNames(column.Name) {
				if strings.EqualFold(name, tables[id].Alias) || strings.EqualFold(name, tables[id].RealName) {
					return true
				}
			}
		}
	}
	return false
}

func joinTreeTableIDs(tree *LogicalJoinTree) map[int]bool {
	result := make(map[int]bool)
	var visit func(*LogicalJoinTree)
	visit = func(node *LogicalJoinTree) {
		if node == nil {
			return
		}
		if node.TableID >= 0 {
			result[node.TableID] = true
			return
		}
		visit(node.Left)
		visit(node.Right)
	}
	visit(tree)
	return result
}

func (b *InternalWhatIfBackend) estimateJoinRowsForPredicates(query *LogicalQuery, predicates []LogicalJoinPredicate,
	leftRows, rightRows int64) (int64, float64, []string) {
	if leftRows == 0 || rightRows == 0 {
		return 0, 1, nil
	}
	rows := float64(leftRows) * float64(rightRows)
	confidence := 1.0
	var warnings []string
	if len(predicates) == 0 {
		return clampRows(rows), 0.35, []string{"cartesian JOIN cardinality uses heuristic estimate"}
	}
	for _, predicate := range predicates {
		if !isEquiJoinPredicate(predicate) {
			rows *= nonEquiJoinSelectivity(predicate.Op)
			confidence = minFloat(confidence, 0.45)
			warnings = append(warnings, fmt.Sprintf("non-equality JOIN predicate %s uses heuristic selectivity", joinPredicateDetail(predicate)))
			continue
		}
		leftNDV, leftConfidence, leftWarning := b.columnNDV(query.Tables[predicate.Left.TableID], predicate.Left.Column)
		rightNDV, rightConfidence, rightWarning := b.columnNDV(query.Tables[predicate.Right.TableID], predicate.Right.Column)
		denominator := math.Max(leftNDV, rightNDV)
		if denominator < 1 {
			denominator = 1
		}
		rows *= 1 / denominator
		confidence = minFloat(confidence, leftConfidence, rightConfidence)
		if leftWarning != "" {
			warnings = append(warnings, leftWarning)
		}
		if rightWarning != "" {
			warnings = append(warnings, rightWarning)
		}
	}
	return clampRows(rows), confidence, uniqueCostStrings(warnings)
}

func singleJoinTreeTable(query *LogicalQuery, tree *LogicalJoinTree) *LogicalTable {
	if query == nil || tree == nil || tree.TableID < 0 || tree.TableID >= len(query.Tables) {
		return nil
	}
	return query.Tables[tree.TableID]
}

func joinTreeLabel(query *LogicalQuery, tree *LogicalJoinTree) string {
	if query == nil || tree == nil {
		return ""
	}
	var names []string
	var visit func(*LogicalJoinTree)
	visit = func(node *LogicalJoinTree) {
		if node == nil {
			return
		}
		if node.TableID >= 0 && node.TableID < len(query.Tables) {
			table := query.Tables[node.TableID]
			name := table.Alias
			if name == "" {
				name = table.RealName
			}
			names = append(names, name)
			return
		}
		visit(node.Left)
		visit(node.Right)
	}
	visit(tree)
	return strings.Join(names, "+")
}
