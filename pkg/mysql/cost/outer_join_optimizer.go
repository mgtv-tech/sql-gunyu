package cost

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func (b *InternalWhatIfBackend) optimizeOuterJoin(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, options OptimizeOptions) (*QueryPlanEstimate, error) {
	if query == nil || (query.JoinTree == nil && query.OuterJoin == nil) {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"OUTER JOIN structure is incomplete"}}, nil
	}
	if query.JoinTree != nil {
		frontier, err := b.optimizeJoinTreeFrontier(ctx, query, query.JoinTree, design, options)
		if err != nil {
			return nil, err
		}
		best, root := b.cheapestJoinMemoEntryWithRootOperatorsAndOptions(query, frontier, design, options)
		if best == nil || root == nil {
			return &QueryPlanEstimate{Valid: false, Unsupported: []string{"OUTER JOIN tree could not be planned"}}, nil
		}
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

	preservedCandidates := []*joinMemoEntry{preserved}
	if options.WholeQueryCost && query.Root.HasOrderBy() && tableOwnsAllOrderByColumns(query, preservedTable) {
		for _, ord := range b.orderedJoinBaseTableEntries(query, preservedTable, design, options, preserved) {
			preservedCandidates = addJoinMemoCandidate(preservedCandidates, ord)
		}
	}
	var frontier []*joinMemoEntry
	for _, p := range preservedCandidates {
		if p == nil || p.plan == nil {
			continue
		}
		baseRows := make([]int64, len(query.Tables))
		baseCostRows := make([]int64, len(query.Tables))
		baseRows[preservedTable.ID] = p.plan.OutputRows
		baseRows[innerTable.ID] = inner.plan.OutputRows
		baseCostRows[preservedTable.ID] = planCostRows(p.plan)
		baseCostRows[innerTable.ID] = planCostRows(inner.plan)
		subsetRows, cardinalityConfidence, cardinalityWarnings := b.cachedJoinSubsetRows(query, baseRows)
		subsetCostRows, _, _ := b.cachedJoinSubsetRows(query, baseCostRows)
		innerJoinRows := applyResidualSelectivity(subsetRows[(1<<len(query.Tables))-1],
			b.joinResidualSelectivity(query, join.Residuals))
		costRows := applyResidualSelectivity(subsetCostRows[(1<<len(query.Tables))-1],
			b.joinResidualSelectivity(query, join.Residuals))
		outputRows := innerJoinRows
		if outputRows < p.plan.OutputRows {
			outputRows = p.plan.OutputRows
		}
		nullExtendedRows := outputRows - innerJoinRows

		finalizeOuter := func(node *PlanNode, algorithm string) *PlanNode {
			if algorithm == "HASH_JOIN" {
				node.CostRows = clampRows(float64(planCostRows(p.plan)) * float64(planCostRows(inner.plan)))
				applyOuterAntiFilterCost(query, node, p.plan, inner.plan,
					map[int]bool{innerTable.ID: true})
			}
			if algorithm != "NESTED_LOOP" {
				node.Properties.Ordering = nil
			}
			if nullExtendedRows > 0 {
				nullCost := float64(nullExtendedRows) * NewCostContext(b.DBCtx).Cost.RowEvaluateCost
				node.TotalCost += nullCost
				node.RunCost += nullCost
			}
			node.OutputRows = outputRows
			node.Details = map[string]any{
				"algorithm":          algorithm,
				"preserved_table":    preservedTable.Alias,
				"inner_table":        innerTable.Alias,
				"null_extended_rows": nullExtendedRows,
				"predicates":         joinPredicateDetails(join.Predicates),
				"residuals":          joinResidualDetails(join.Residuals),
			}
			switch join.Type {
			case parser.LeftJoin:
				node.Operator = PlanLeftOuterJoin
			case parser.RightJoin:
				node.Operator = PlanRightOuterJoin
			}
			node.RunCost = math.Max(node.TotalCost-node.StartupCost, 0)
			return node
		}

		if join.Type != parser.LeftJoin && join.Type != parser.RightJoin {
			return nil, fmt.Errorf("unsupported OUTER JOIN type %d", join.Type)
		}
		lookup, lookupConfidence, lookupWarnings := b.parameterizedLookupPlanWithResiduals(innerTable,
			join.Predicates, join.Residuals, design, inner.plan, options)
		lookupCostRows := parameterizedJoinCostRows(p.plan, lookup, costRows)
		nestedLoop := finalizeOuter(buildNestedLoopPlan(p.plan, lookup, outputRows, lookupCostRows, join.Predicates), "NESTED_LOOP")
		frontier = addJoinMemoCandidate(frontier, &joinMemoEntry{
			plan:       nestedLoop,
			confidence: minFloat(p.confidence, lookupConfidence, cardinalityConfidence),
			warnings:   uniqueCostStrings(append(append(append([]string(nil), p.warnings...), lookupWarnings...), cardinalityWarnings...)),
		})
		if bka := b.buildBatchedKeyAccessPlan(p.plan, lookup, innerTable,
			outputRows, lookupCostRows, join.Predicates, options); bka != nil {
			frontier = addJoinMemoCandidate(frontier, &joinMemoEntry{
				plan:       finalizeOuter(bka, "BKA"),
				confidence: minFloat(p.confidence, lookupConfidence, cardinalityConfidence, 0.72),
				warnings:   uniqueCostStrings(append(append(append([]string(nil), p.warnings...), lookupWarnings...), cardinalityWarnings...)),
			})
		}
		if hasEquiJoinPredicate(join.Predicates) && b.allowsHashJoin(query) {
			hashJoin := finalizeOuter(b.buildHashJoinPlan(p.plan, inner.plan, outputRows, costRows, join.Predicates), "HASH_JOIN")
			frontier = addJoinMemoCandidate(frontier, &joinMemoEntry{
				plan:       hashJoin,
				confidence: minFloat(p.confidence, inner.confidence, cardinalityConfidence),
				warnings:   uniqueCostStrings(append(append(append([]string(nil), p.warnings...), inner.warnings...), cardinalityWarnings...)),
			})
		}
	}
	best, root := b.cheapestJoinMemoEntryWithRootOperatorsAndOptions(query, frontier, design, options)
	if best == nil || root == nil {
		return &QueryPlanEstimate{Valid: false, Unsupported: []string{"OUTER JOIN plan could not be constructed"}}, nil
	}
	estimate := &QueryPlanEstimate{
		Valid:      true,
		Root:       root,
		Confidence: best.confidence,
		Warnings:   uniqueCostStrings(best.warnings),
	}
	finalizePlanEstimate(estimate)
	return estimate, nil
}

func (b *InternalWhatIfBackend) optimizeJoinTreeFrontier(ctx context.Context, query *LogicalQuery, tree *LogicalJoinTree,
	design *PhysicalDesign, options OptimizeOptions) ([]*joinMemoEntry, error) {
	if tree == nil {
		return nil, nil
	}
	if tree.TableID >= 0 {
		if tree.TableID >= len(query.Tables) {
			return nil, fmt.Errorf("JOIN tree references unknown table id %d", tree.TableID)
		}
		table := query.Tables[tree.TableID]
		base, err := b.estimateJoinBaseTable(ctx, table, design, nil, options)
		if err != nil || base == nil || base.plan == nil {
			return nil, err
		}
		frontier := []*joinMemoEntry{base}
		if options.WholeQueryCost && query.Root.HasOrderBy() && tableOwnsAllOrderByColumns(query, table) {
			for _, ord := range b.orderedJoinBaseTableEntries(query, table, design, options, base) {
				frontier = addJoinMemoCandidate(frontier, ord)
			}
		}
		return frontier, nil
	}
	leftFrontier, err := b.optimizeJoinTreeFrontier(ctx, query, tree.Left, design, options)
	if err != nil {
		return nil, err
	}
	rightFrontier, err := b.optimizeJoinTreeFrontier(ctx, query, tree.Right, design, options)
	if err != nil {
		return nil, err
	}
	if len(leftFrontier) == 0 || len(rightFrontier) == 0 {
		return nil, nil
	}
	var frontier []*joinMemoEntry
	for _, left := range leftFrontier {
		for _, right := range rightFrontier {
			if left == nil || right == nil || left.plan == nil || right.plan == nil {
				continue
			}
			var candidates []*joinMemoEntry
			switch tree.JoinType {
			case parser.LeftJoin:
				candidates = b.buildOuterJoinTreeCandidates(query, tree, left, right, tree.Left, tree.Right, parser.LeftJoin, design, options)
			case parser.RightJoin:
				candidates = b.buildOuterJoinTreeCandidates(query, tree, right, left, tree.Right, tree.Left, parser.RightJoin, design, options)
			default:
				candidates = b.buildInnerJoinTreeCandidates(query, tree, left, right)
			}
			for _, cand := range candidates {
				frontier = addJoinMemoCandidate(frontier, cand)
			}
		}
	}
	return frontier, nil
}

func (b *InternalWhatIfBackend) buildInnerJoinTreeCandidates(query *LogicalQuery, tree *LogicalJoinTree,
	left, right *joinMemoEntry) []*joinMemoEntry {
	leftRows := strictJoinInputRows(tree.Left, left.plan, tree.Predicates)
	rightRows := strictJoinInputRows(tree.Right, right.plan, tree.Predicates)
	rows, cardinalityConfidence, cardinalityWarnings := b.estimateJoinRowsForPredicates(query, tree.Predicates, leftRows, rightRows)
	costRows, _, _ := b.estimateJoinRowsForPredicates(query, tree.Predicates,
		planCostRows(left.plan), planCostRows(right.plan))
	residualSelectivity := b.joinResidualSelectivity(query, tree.Residuals)
	rows = applyResidualSelectivity(rows, residualSelectivity)
	costRows = applyResidualSelectivity(costRows, residualSelectivity)
	warnings := uniqueCostStrings(append(append(append([]string(nil), left.warnings...), right.warnings...), cardinalityWarnings...))
	conf := minFloat(left.confidence, right.confidence, cardinalityConfidence)
	nestedLoop := buildNestedLoopPlan(left.plan, right.plan, rows, costRows, tree.Predicates)
	candidates := []*joinMemoEntry{{plan: nestedLoop, confidence: conf, warnings: warnings}}
	if hasEquiJoinPredicate(tree.Predicates) && b.allowsHashJoin(query) {
		hashJoin := b.buildHashJoinPlan(left.plan, right.plan, rows, costRows, tree.Predicates)
		candidates = append(candidates, &joinMemoEntry{plan: hashJoin, confidence: conf, warnings: warnings})
	}
	return candidates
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

func (b *InternalWhatIfBackend) buildOuterJoinTreeCandidates(query *LogicalQuery, tree *LogicalJoinTree,
	preserved, inner *joinMemoEntry, preservedTree, innerTree *LogicalJoinTree, joinType parser.JoinType,
	design *PhysicalDesign, options OptimizeOptions) []*joinMemoEntry {
	innerRows, cardinalityConfidence, cardinalityWarnings := b.estimateJoinRowsForPredicates(
		query, tree.Predicates, preserved.plan.OutputRows, inner.plan.OutputRows)
	costRows, _, _ := b.estimateJoinRowsForPredicates(
		query, tree.Predicates, planCostRows(preserved.plan), planCostRows(inner.plan))
	innerRows = applyResidualSelectivity(innerRows, b.joinResidualSelectivity(query, tree.Residuals))
	outputRows := innerRows
	if outputRows < preserved.plan.OutputRows {
		outputRows = preserved.plan.OutputRows
	}
	nullExtendedRows := outputRows - innerRows
	finalizeOuter := func(node *PlanNode, algorithm string) *PlanNode {
		if algorithm == "HASH_JOIN" {
			node.CostRows = clampRows(float64(planCostRows(preserved.plan)) * float64(planCostRows(inner.plan)))
			applyOuterAntiFilterCost(query, node, preserved.plan, inner.plan,
				joinTreeTableIDs(innerTree))
		}
		if algorithm != "NESTED_LOOP" {
			node.Properties.Ordering = nil
		}
		if nullExtendedRows > 0 {
			nullCost := float64(nullExtendedRows) * NewCostContext(b.DBCtx).Cost.RowEvaluateCost
			node.TotalCost += nullCost
			node.RunCost += nullCost
		}
		node.OutputRows = outputRows
		node.Operator = PlanLeftOuterJoin
		if joinType == parser.RightJoin {
			node.Operator = PlanRightOuterJoin
		}
		node.Details = map[string]any{
			"algorithm":          algorithm,
			"preserved_table":    joinTreeLabel(query, preservedTree),
			"inner_table":        joinTreeLabel(query, innerTree),
			"null_extended_rows": nullExtendedRows,
			"predicates":         joinPredicateDetails(tree.Predicates),
			"residuals":          joinResidualDetails(tree.Residuals),
		}
		node.RunCost = math.Max(node.TotalCost-node.StartupCost, 0)
		return node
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
	nestedLoop := finalizeOuter(buildNestedLoopPlan(preserved.plan, lookup, outputRows, lookupCostRows, tree.Predicates), "NESTED_LOOP")
	nlWarnings := uniqueCostStrings(append(append(append([]string(nil), preserved.warnings...), lookupWarnings...), cardinalityWarnings...))
	candidates := []*joinMemoEntry{{
		plan:       nestedLoop,
		confidence: minFloat(preserved.confidence, lookupConfidence, cardinalityConfidence),
		warnings:   nlWarnings,
	}}
	if innerTable != nil {
		if bka := b.buildBatchedKeyAccessPlan(preserved.plan, lookup, innerTable,
			outputRows, lookupCostRows, tree.Predicates, options); bka != nil {
			candidates = append(candidates, &joinMemoEntry{
				plan:       finalizeOuter(bka, "BKA"),
				confidence: minFloat(preserved.confidence, lookupConfidence, cardinalityConfidence, 0.72),
				warnings:   nlWarnings,
			})
		}
	}
	if hasEquiJoinPredicate(tree.Predicates) && b.allowsHashJoin(query) {
		hashJoin := finalizeOuter(b.buildHashJoinPlan(preserved.plan, inner.plan, outputRows, costRows, tree.Predicates), "HASH_JOIN")
		candidates = append(candidates, &joinMemoEntry{
			plan:       hashJoin,
			confidence: minFloat(preserved.confidence, inner.confidence, cardinalityConfidence),
			warnings:   uniqueCostStrings(append(append(append([]string(nil), preserved.warnings...), inner.warnings...), cardinalityWarnings...)),
		})
	}
	return candidates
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
					selectivity *= clampSelectivity(estimateExprTreeSelectivityWithCache(residual.Expr, info, b.SampleMatchCache()))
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
