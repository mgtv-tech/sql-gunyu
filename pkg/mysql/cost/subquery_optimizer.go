package cost

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

func (b *InternalWhatIfBackend) attachSubqueryPlans(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, outer *QueryPlanEstimate, options OptimizeOptions) (*QueryPlanEstimate, error) {

	root, rootOperators := detachPostFilterRootOperators(outer.Root)
	outerAccess := root
	excludeSelectSubquerySort := orderByUsesSelectSubqueryAlias(query.Statement)
	confidence := outer.Confidence
	warnings := append([]string(nil), outer.Warnings...)
	whereSubqueries := make([]*LogicalSubquery, 0, len(query.Subqueries))
	for _, subquery := range query.Subqueries {
		if subquery != nil && subquery.Query != nil && subquery.Location == "WHERE" {
			whereSubqueries = append(whereSubqueries, subquery)
		}
	}
	sort.SliceStable(whereSubqueries, func(i, j int) bool {
		return subqueryAttachmentRank(whereSubqueries[i]) < subqueryAttachmentRank(whereSubqueries[j])
	})
	for _, subquery := range whereSubqueries {
		var innerConfidence float64
		var innerWarnings []string
		var err error
		root, innerConfidence, innerWarnings, err = b.attachOneSubqueryPlan(ctx, query, design, root, subquery, options)
		if err != nil {
			return nil, err
		}
		confidence = minFloat(confidence, innerConfidence)
		warnings = append(warnings, innerWarnings...)
	}
	root, rootOperators = removeSatisfiedJoinSort(query, root, rootOperators, design, options)
	root = reapplyPostFilterRootOperators(root, rootOperators, excludeSelectSubquerySort)
	if options.WholeQueryCost && len(query.Subqueries) == 1 {
		if ordered := b.orderedNestedExistsLimit(query, outerAccess, root, query.Subqueries[0], design, options); ordered != nil &&
			ordered.TotalCost < root.TotalCost {
			root = ordered
		}
	}
	for _, subquery := range query.Subqueries {
		if subquery == nil || subquery.Query == nil || subquery.Location == "WHERE" {
			continue
		}
		var innerConfidence float64
		var innerWarnings []string
		var err error
		root, innerConfidence, innerWarnings, err = b.attachOneSubqueryPlan(ctx, query, design, root, subquery, options)
		if err != nil {
			return nil, err
		}
		confidence = minFloat(confidence, innerConfidence)
		warnings = append(warnings, innerWarnings...)
	}
	estimate := &QueryPlanEstimate{Valid: true, Root: root, Confidence: confidence, Warnings: uniqueCostStrings(warnings)}
	finalizePlanEstimate(estimate)
	return estimate, nil
}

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

func (b *InternalWhatIfBackend) attachOneSubqueryPlan(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, root *PlanNode, subquery *LogicalSubquery,
	options OptimizeOptions) (*PlanNode, float64, []string, error) {
	if options.WholeQueryCost && subquery.Correlated && subquery.Location == "SELECT" {
		return b.attachSelectListSubqueryWork(ctx, root, subquery, design, options)
	}
	inner, err := b.Optimize(ctx, subquery.Query, design, options)
	if err != nil {
		return root, 0, nil, err
	}
	if inner == nil || !inner.Valid || inner.Root == nil {
		return root, 0, nil, fmt.Errorf("%s subquery could not be optimized", subquery.Location)
	}
	confidence := inner.Confidence
	warnings := append([]string(nil), inner.Warnings...)
	if subquery.Correlated {
		executions := root.OutputRows
		if subquery.Location == "WHERE" {
			executions = maxInt64(planCostRows(root), 1)
		}
		innerPlan := inner.Root
		lookupConfidence := inner.Confidence
		var lookupWarnings []string
		nestedSubqueryPlan := planContainsSubqueryOperator(inner.Root)
		if nestedSubqueryPlan && subquery.Type == SubqueryTypeExists {
			if flattened, flattenedConfidence, flattenedWarnings := b.buildFlattenedNestedExistsPlan(
				ctx, query, root, subquery, design, options); flattened != nil {
				return flattened, minFloat(confidence, flattenedConfidence),
					append(warnings, flattenedWarnings...), nil
			}
		}
		if len(subquery.Query.Tables) == 1 && len(subquery.Correlations) > 0 && !nestedSubqueryPlan {
			innerPlan, lookupConfidence, lookupWarnings = b.parameterizedLookupPlan(
				subquery.Query.Tables[0], subquery.Correlations, design, inner.Root, options,
			)
		}
		confidence = minFloat(confidence, lookupConfidence)
		warnings = append(warnings, lookupWarnings...)
		if subquery.Location == "SELECT" {
			return attachSelectListSubqueryForExplainCost(root, innerPlan, subquery), confidence, warnings, nil
		}
		predicateSelectivity := float64(1)
		if subquery.PredicateExpr != nil {
			var outerInfo *db.TableInfo
			if len(query.Tables) == 1 {
				outerInfo = b.tableInfoForLogical(query.Tables[0])
			}
			predicateSelectivity = estimateExprTreeSelectivity(subquery.PredicateExpr, outerInfo)
		}
		rowByRow := buildCorrelatedSubqueryPlan(root, innerPlan, executions, predicateSelectivity, subquery)
		if subquery.Type == SubqueryTypeExists && len(innerPlan.UsedIndexes) > 0 {
			rowByRow = buildFirstMatchSubqueryPlan(root, innerPlan, executions, subquery)
		}
		if subquery.HasResidualCorrelation {
			if len(innerPlan.UsedIndexes) == 0 && (subquery.Type == SubqueryTypeExists || subquery.Type == SubqueryTypeNotExists) {
				buffered := b.buildResidualCorrelatedSemiJoinPlan(root, inner.Root, subquery)
				rowByRow = cheapestPlanNode(rowByRow, buffered)
			}
			return rowByRow, confidence, warnings, nil
		}
		if (subquery.Type == SubqueryTypeExists || subquery.Type == SubqueryTypeNotExists) && len(subquery.Correlations) > 0 {
			if !nestedSubqueryPlan {
				if looseScan := b.buildCorrelatedLooseScanSubqueryPlan(query, root, subquery, design, options); looseScan != nil {
					return cheapestPlanNode(rowByRow, looseScan), confidence, warnings, nil
				}
			}
			return cheapestPlanNode(rowByRow, b.buildSemiJoinSubqueryPlan(root, inner.Root, subquery)), confidence, warnings, nil
		}
		return rowByRow, confidence, warnings, nil
	}

	switch subquery.Type {
	case SubqueryTypeIn, SubqueryTypeNotIn, SubqueryTypeExists, SubqueryTypeNotExists:
		if subquery.Type == SubqueryTypeIn {
			if directLookup := b.buildMaterializedInLookupPlanWithOptions(query, root, inner.Root, subquery, design, options); directLookup != nil {
				return directLookup, confidence, warnings, nil
			}
		}
		candidates := []*PlanNode{
			b.buildMaterializedSubqueryPlan(root, inner.Root, subquery),
			b.buildSemiJoinSubqueryPlan(root, inner.Root, subquery),
		}
		if subquery.Type == SubqueryTypeIn {
			if duplicateWeedout := b.buildDuplicateWeedoutPlan(root, inner.Root, subquery); duplicateWeedout != nil {
				candidates = append(candidates, duplicateWeedout)
			}
			if looseScan := b.buildLooseScanSubqueryPlan(root, subquery, design, options); looseScan != nil {
				candidates = append(candidates, looseScan)
			}
		}
		selected := cheapestPlanNode(candidates...)
		if subquery.Type == SubqueryTypeNotIn {
			estimatedNull, nullable := b.applyNotInNullSemantics(selected, subquery)
			confidence = minFloat(confidence, 0.55)
			if estimatedNull {
				warnings = append(warnings, "NOT IN subquery output is estimated to contain NULL; the model predicts that WHERE discards all UNKNOWN results")
			} else if nullable {
				warnings = append(warnings, "NOT IN subquery output is nullable; result cardinality depends on whether the filtered subquery contains NULL")
			}
		}
		return selected, confidence, warnings, nil
	case SubqueryTypeScalar:
		return buildScalarSubqueryOncePlan(root, inner.Root, subquery), confidence, warnings, nil
	default:
		return b.buildMaterializedSubqueryPlan(root, inner.Root, subquery), confidence, warnings, nil
	}
}

func (b *InternalWhatIfBackend) attachSelectListSubqueryWork(ctx context.Context, outer *PlanNode,
	subquery *LogicalSubquery, design *PhysicalDesign, options OptimizeOptions) (*PlanNode, float64, []string, error) {
	query := subquery.Query
	table := query.Tables[0]
	info := b.tableInfoForLogical(table)
	limit := logicalQueryLimit(query.Statement)
	var count, offset int64
	if limit != nil {
		count, _ = integerExprValue(limit.Count)
		offset, _ = integerExprValue(limit.Offset)
	}

	// The standalone scan cannot use LIMIT to stop before applying the
	// correlation. Cost its complete input, then apply the per-probe limit.
	scanQuery := *query
	scanStatement := *query.Statement.(*parser.SelectStmt)
	scanStatement.Limit = nil
	scanQuery.Statement = &scanStatement
	inner, err := b.optimizeSingleTable(ctx, &scanQuery, design, options)
	if err != nil {
		return outer, 0, nil, err
	}
	if inner == nil || !inner.Valid || inner.Root == nil {
		return outer, 0, nil, fmt.Errorf("SELECT subquery could not be optimized")
	}
	costCtx := NewCostContext(b.DBCtx)
	bufferRows := calcSortBufferRows(getSortBufferSize(b.DBCtx), int64(info.GetRowsPerPage()))
	finishProbe := func(access *PlanNode, sortNeeded, earlyStop bool) *PlanNode {
		root := b.applyWorkAggregation(query, access, false, 0)
		if sortNeeded {
			root = wrapPlanNode(root, PlanSort, estimateSortCost80(costCtx, root.OutputRows, bufferRows), root.OutputRows, true)
		}
		if limit != nil {
			root = buildLimitPlanWithCostPolicy(root, count, offset, earlyStop, earlyStop)
		}
		return root
	}

	access, operators := detachPostFilterRootOperators(inner.Root)
	var sortNeeded bool
	for _, operator := range operators {
		sortNeeded = sortNeeded || operator.Operator == PlanSort
	}
	// An unindexed probe reads the access path in full, but only rows
	// matching the bound value reach the inner aggregate or sort.
	ndv := float64(1)
	for _, predicate := range subquery.Correlations {
		distinct, _, _ := b.columnNDV(table, predicate.Left.Column)
		ndv = math.Max(ndv, distinct)
	}
	rows := minInt64(access.OutputRows, clampRows(float64(access.OutputRows)/ndv))
	filtered := wrapPlanNode(access, PlanFilter, 0, rows, false)
	filtered.CostRows = rows
	scan := finishProbe(filtered, sortNeeded, false)

	finish := func(lookup *PlanNode, index *db.VirtualIndex, fixed map[string]bool) *PlanNode {
		if isCoveringIndex(table.Node, index, info) {
			lookup.TotalCost = lookup.StartupCost + float64(lookup.RowsExamined)*(costCtx.Cost.RowEvaluateCost+costCtx.Cost.KeyCompareCost)
			lookup.RunCost = lookup.TotalCost - lookup.StartupCost
		}
		sortNeeded := table.Node.HasOrderBy()
		if sortNeeded {
			ordering, support := indexOrder(index, table.Node, info, design, options.PlanConstraints, fixed)
			if support == orderSupported && queryAggregateCount(query) == 0 {
				lookup.Properties.Ordering = ordering
				for _, key := range ordering {
					if !fixed[key.Column] {
						if key.Direction == "DESC" {
							lookup.Details["scan_direction"] = "BACKWARD"
						}
						break
					}
				}
				sortNeeded = false
			}
		}
		// A lookup can stop after LIMIT only if its key binds the entire
		// filter. SORT and SUM remain blocking even on a complete lookup.
		prefix, _ := lookup.Details["matched_prefix"].(int)
		bound := countConjuncts(subquery.CorrelationExpr) == len(subquery.Correlations)
		for _, predicate := range subquery.Correlations {
			bound = bound && slices.Contains(index.ColumnsL[:prefix], predicate.Left.Column)
		}
		return finishProbe(lookup, sortNeeded, bound)
	}
	probe, confidence, warnings := b.chooseParameterizedLookup(table, subquery.Correlations, nil, design, scan, options, 0, finish)
	root := buildSelectListSubqueryWork(outer, probe)
	return root, minFloat(inner.Confidence, confidence), append(inner.Warnings, warnings...), nil
}

func countConjuncts(expr parser.ExprNode) int {
	switch item := expr.(type) {
	case *parser.ParenthesesExpr:
		return countConjuncts(item.Expr)
	case *parser.BinaryOperationExpr:
		if item.Op == parser.OpLogicAnd {
			return countConjuncts(item.L) + countConjuncts(item.R)
		}
	}
	return 1
}

func buildSelectListSubqueryWork(outer, inner *PlanNode) *PlanNode {
	executions := outer.OutputRows
	total := outer.TotalCost + float64(executions)*inner.TotalCost
	startup := outer.StartupCost
	examined := outer.RowsExamined
	indexes := outer.UsedIndexes
	if executions > 0 {
		startup += inner.TotalCost
		indexes = mergeIndexRefs(indexes, inner.UsedIndexes)
		if inner.RowsExamined > 0 {
			examined = clampRows(float64(examined) + float64(executions)*float64(inner.RowsExamined))
		}
	}
	return &PlanNode{
		Operator: PlanCorrelatedSubquery, Children: []*PlanNode{outer, inner},
		StartupCost: startup, RunCost: math.Max(total-startup, 0), TotalCost: total,
		OutputRows: outer.OutputRows, CostRows: planCostRows(outer), RowsExamined: examined,
		Properties: outer.Properties, UsedIndexes: indexes, Pipeline: outer.Pipeline,
		Details: map[string]any{"location": "SELECT", "strategy": "DEPENDENT_SELECT_LIST", "executions": executions},
	}
}

func planContainsSubqueryOperator(root *PlanNode) bool {
	if root == nil {
		return false
	}
	switch root.Operator {
	case PlanCorrelatedSubquery, PlanScalarSubqueryOnce, PlanSubqueryMaterialize,
		PlanSemiJoin, PlanFirstMatch, PlanLooseScan, PlanDuplicateWeedout:
		return true
	}
	for _, child := range root.Children {
		if planContainsSubqueryOperator(child) {
			return true
		}
	}
	return false
}

func (b *InternalWhatIfBackend) buildFlattenedNestedExistsPlan(ctx context.Context, query *LogicalQuery,
	outer *PlanNode, subquery *LogicalSubquery, design *PhysicalDesign,
	options OptimizeOptions) (*PlanNode, float64, []string) {
	if query == nil || outer == nil || subquery == nil || subquery.Query == nil ||
		len(query.Tables) != 1 || len(subquery.Query.Tables) != 1 || len(subquery.Correlations) == 0 ||
		len(subquery.Query.Subqueries) != 1 {
		return nil, 0, nil
	}
	nested := subquery.Query.Subqueries[0]
	if nested == nil || nested.Type != SubqueryTypeExists || !nested.Correlated || nested.Query == nil ||
		len(nested.Query.Tables) != 1 || len(nested.Correlations) == 0 {
		return nil, 0, nil
	}

	middleTable := subquery.Query.Tables[0]
	driving, drivingConfidence, drivingWarnings := b.correlatedExistsCoveringScan(middleTable, subquery, design, options)
	if driving == nil {
		return nil, 0, nil
	}

	outerTable := query.Tables[0]
	middleRef, outerRef, ok := splitInnerOuterCorrelation(subquery.Correlations[0])
	if !ok {
		return nil, 0, nil
	}
	outerPredicate := LogicalJoinPredicate{
		Left:  ColumnRef{TableID: 1, Table: middleTable.Alias, Column: middleRef.Column},
		Right: ColumnRef{TableID: outerTable.ID, Table: outerTable.Alias, Column: outerRef.Column},
		Op:    parser.OpEQ,
	}
	outerLookup, outerConfidence, outerWarnings := b.parameterizedLookupPlan(
		outerTable, []LogicalJoinPredicate{outerPredicate}, design, outer, options)
	if outerLookup == nil || len(outerLookup.UsedIndexes) == 0 {
		return nil, 0, nil
	}
	outerFilter := float64(outer.OutputRows) / float64(maxInt64(planCostRows(outer), 1))
	outerFilter = math.Min(math.Max(outerFilter, 0.01), 1)
	middleOuterRows := clampRows(float64(planCostRows(driving)) * outerFilter)
	middleOuter := buildNestedLoopPlan(driving, outerLookup, middleOuterRows, middleOuterRows,
		[]LogicalJoinPredicate{outerPredicate})

	deepTable := nested.Query.Tables[0]
	deepBase, err := b.estimateJoinBaseTable(ctx, deepTable, design, nil, options)
	if err != nil || deepBase == nil || deepBase.plan == nil {
		return nil, 0, nil
	}
	deepLookup, deepConfidence, deepWarnings := b.parameterizedLookupPlan(
		deepTable, nested.Correlations, design, deepBase.plan, options)
	if deepLookup == nil || len(deepLookup.UsedIndexes) == 0 {
		return nil, 0, nil
	}
	full := buildNestedLoopPlan(middleOuter, deepLookup, outer.OutputRows, middleOuterRows,
		nested.Correlations)
	full.Operator = PlanFirstMatch
	full.Details = map[string]any{
		"location": subquery.Location, "strategy": "FLATTENED_NESTED_EXISTS",
		"driving_table": middleTable.Alias, "outer_lookup_table": outerTable.Alias,
		"nested_lookup_table": deepTable.Alias,
	}
	return full, minFloat(drivingConfidence, outerConfidence, deepConfidence),
		uniqueCostStrings(append(append(drivingWarnings, outerWarnings...), deepWarnings...))
}

func (b *InternalWhatIfBackend) correlatedExistsCoveringScan(table *LogicalTable,
	subquery *LogicalSubquery, design *PhysicalDesign, options OptimizeOptions) (*PlanNode, float64, []string) {
	if table == nil || subquery == nil || len(subquery.Correlations) == 0 {
		return nil, 0, nil
	}
	innerRef, _, ok := splitInnerOuterCorrelation(subquery.Correlations[0])
	if !ok {
		return nil, 0, nil
	}
	info := b.tableInfoForLogical(table)
	if info == nil || info.GetTableRows() <= 0 {
		return nil, 0, nil
	}
	selectivity := localPredicateSelectivity(subquery.CorrelationExpr, subquery.OuterTableNames)
	rows := clampRows(float64(info.GetTableRows()) * selectivity)
	ctx := NewCostContext(b.DBCtx)
	var best *QueryCost
	var bestIndex *db.VirtualIndex
	resolved, err := resolveLogicalTableIndexes(design, table, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil, 0.3, []string{err.Error()}
	}
	for _, index := range resolved.Indexes {
		if index == nil || len(index.ColumnsL) == 0 ||
			!strings.EqualFold(index.ColumnsL[0], innerRef.Column) ||
			!isCoveringIndex(table.Node, index, info) {
			continue
		}
		candidate := estimateIndexScanCost80(ctx, index, info, selectivity, rows, true)
		if candidate != nil && (best == nil || candidate.TotalCost < best.TotalCost) {
			best, bestIndex = candidate, index
		}
	}
	if best == nil || bestIndex == nil {
		return nil, 0, nil
	}
	return &PlanNode{
		Operator: PlanIndexScan, RunCost: best.TotalCost, TotalCost: best.TotalCost,
		OutputRows: rows, CostRows: rows, RowsExamined: best.RowsExaminedPerScan,
		UsedIndexes: []IndexRef{{Relation: table.Relation, Table: table.RealName, Name: bestIndex.Name}},
		Details: boundAccessDetails(map[string]any{
			"database": table.Relation.Database, "table": table.RealName, "alias": table.Alias, "access_method": "index",
			"index_used": bestIndex.Name, "nested_exists_driving_scan": true,
		}, table.Node),
		Pipeline: true,
	}, 0.75, nil
}

func splitInnerOuterCorrelation(predicate LogicalJoinPredicate) (ColumnRef, ColumnRef, bool) {
	if predicate.Left.TableID >= 0 && predicate.Right.TableID < 0 {
		return predicate.Left, predicate.Right, true
	}
	if predicate.Right.TableID >= 0 && predicate.Left.TableID < 0 {
		return predicate.Right, predicate.Left, true
	}
	return ColumnRef{}, ColumnRef{}, false
}

func detachPostFilterRootOperators(root *PlanNode) (*PlanNode, []*PlanNode) {
	var operators []*PlanNode
	for root != nil && isPostFilterRootOperator(root.Operator) && len(root.Children) == 1 {
		operators = append(operators, root)
		root = root.Children[0]
	}
	return root, operators
}

func reapplyPostFilterRootOperators(root *PlanNode, operators []*PlanNode, excludeSelectSubquerySort bool) *PlanNode {
	for i := len(operators) - 1; i >= 0; i-- {
		original := operators[i]
		if original.Operator == PlanLimit {
			count, countOK := planDetailInt64(original.Details, "count")
			offset, offsetOK := planDetailInt64(original.Details, "offset")
			if countOK && offsetOK {
				if foundRows, _ := original.Details["calc_found_rows"].(bool); foundRows {
					root = buildLimitPlanWithFullInput(root, count, offset)
				} else if correlatedProbeCostCanStopEarly(root) {
					root = buildLimitPlanWithCostEarlyStop(root, count, offset)
				} else {
					root = buildLimitPlan(root, count, offset)
				}
				continue
			}
		}
		originalChild := original.Children[0]
		operatorCost := math.Max(original.TotalCost-originalChild.TotalCost, 0)
		if excludeSelectSubquerySort && original.Operator == PlanSort {
			operatorCost = 0
		}
		cloned := *original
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
	return root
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

func expressionContainsSubquery(expr parser.ExprNode) bool {
	if expr == nil {
		return false
	}
	visitor := &subqueryPresenceVisitor{}
	expr.Accept(visitor)
	return visitor.found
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

type subqueryPresenceVisitor struct {
	found bool
}

func (v *subqueryPresenceVisitor) Enter(node parser.Node) (parser.Node, bool) {
	if _, ok := node.(*parser.SubqueryExpr); ok {
		v.found = true
		return node, true
	}
	return node, v.found
}

func (v *subqueryPresenceVisitor) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

func isPostFilterRootOperator(operator PlanOperator) bool {
	switch operator {
	case PlanLimit, PlanSort, PlanDistinct, PlanGroup, PlanWindow:
		return true
	default:
		return false
	}
}

func (b *InternalWhatIfBackend) buildResidualCorrelatedSemiJoinPlan(outer, inner *PlanNode,
	subquery *LogicalSubquery) *PlanNode {
	model := NewCostContext(b.DBCtx).Cost
	outerRows := maxInt64(planCostRows(outer), 1)
	localRows := b.correlatedSubqueryLocalRows(subquery)
	joinCost := float64(outerRows) * float64(localRows) * model.RowEvaluateCost
	total := outer.TotalCost + inner.TotalCost + joinCost
	strategy := "HASH_SEMI_JOIN"
	if subquery.Type == SubqueryTypeNotIn {
		strategy = "HASH_NULL_AWARE_ANTI_JOIN"
	} else if subquery.Type == SubqueryTypeNotExists {
		strategy = "HASH_ANTI_JOIN"
	}
	return &PlanNode{
		Operator: PlanSemiJoin, Children: []*PlanNode{outer, inner},
		StartupCost: inner.TotalCost + outer.StartupCost,
		RunCost:     math.Max(total-inner.TotalCost-outer.StartupCost, 0),
		TotalCost:   total,
		OutputRows:  outer.OutputRows, CostRows: outerRows,
		RowsExamined: clampRows(float64(outer.RowsExamined) + float64(inner.RowsExamined)),
		UsedIndexes:  mergeIndexRefs(outer.UsedIndexes, inner.UsedIndexes),
		Details: map[string]any{
			"location": subquery.Location, "strategy": strategy,
			"local_inner_rows": localRows, "residual_correlation": true,
		},
		Pipeline: false,
	}
}

func (b *InternalWhatIfBackend) applyNotInNullSemantics(plan *PlanNode, subquery *LogicalSubquery) (bool, bool) {
	if plan == nil || subquery == nil || subquery.Query == nil || subquery.OutputTableID < 0 ||
		subquery.OutputTableID >= len(subquery.Query.Tables) || subquery.OutputColumn == "" {
		return false, false
	}
	table := subquery.Query.Tables[subquery.OutputTableID]
	info := b.tableInfoForLogical(table)
	if info == nil || subqueryOutputRejectsNull(subquery) {
		return false, false
	}
	column := info.GetColumn(subquery.OutputColumn)
	stats := info.GetColumnStats(subquery.OutputColumn)
	nullable := column != nil && column.IsNullable
	estimatedNull := stats != nil && stats.NullCount > 0
	if !nullable && !estimatedNull {
		return false, false
	}
	if plan.Details == nil {
		plan.Details = make(map[string]any)
	}
	plan.Details["null_aware"] = true
	plan.Details["nullable_output"] = true
	if estimatedNull {
		// MySQL's three-valued logic makes x NOT IN (.., NULL, ..)
		// UNKNOWN for every non-matching x. The filtered subquery's NULL
		// presence is a statistical prediction, so keep confidence conservative.
		plan.OutputRows = 0
		plan.Details["known_null_rows"] = stats.NullCount
	}
	return estimatedNull, true
}

func subqueryOutputRejectsNull(subquery *LogicalSubquery) bool {
	selectStmt, ok := subquery.Query.Statement.(*parser.SelectStmt)
	if !ok || selectStmt.Where == nil {
		return false
	}
	column := strings.ToLower(subquery.OutputColumn)
	var rejects func(parser.ExprNode) bool
	rejects = func(expr parser.ExprNode) bool {
		switch node := expr.(type) {
		case *parser.IsNullExpr:
			return node.Not && strings.EqualFold(extractColumnNameL(node.Expr), column)
		case *parser.BinaryOperationExpr:
			if node.Op == parser.OpLogicAnd {
				return rejects(node.L) || rejects(node.R)
			}
		case *parser.ParenthesesExpr:
			return rejects(node.Expr)
		}
		return false
	}
	return rejects(selectStmt.Where)
}

func (b *InternalWhatIfBackend) correlatedSubqueryLocalRows(subquery *LogicalSubquery) int64 {
	if subquery == nil || subquery.Query == nil || len(subquery.Query.Tables) != 1 {
		return 1
	}
	table := subquery.Query.Tables[0]
	info := b.tableInfoForLogical(table)
	if info == nil || info.GetTableRows() <= 0 {
		return 1
	}
	selectivity := localPredicateSelectivity(subquery.CorrelationExpr, subquery.OuterTableNames)
	return clampRows(float64(info.GetTableRows()) * selectivity)
}

func localPredicateSelectivity(expr parser.ExprNode, outerNames map[string]bool) float64 {
	switch node := expr.(type) {
	case *parser.ParenthesesExpr:
		return localPredicateSelectivity(node.Expr, outerNames)
	case *parser.BinaryOperationExpr:
		if node.Op == parser.OpLogicAnd {
			return clampSelectivity(localPredicateSelectivity(node.L, outerNames) *
				localPredicateSelectivity(node.R, outerNames))
		}
	}
	if expressionReferencesTables(expr, outerNames) {
		return 1
	}
	return clampSelectivity(estimateExprTreeSelectivity(expr, nil))
}

func (b *InternalWhatIfBackend) buildCorrelatedLooseScanSubqueryPlan(query *LogicalQuery, outer *PlanNode,
	subquery *LogicalSubquery, design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	if query == nil || outer == nil || subquery == nil || subquery.Type != SubqueryTypeExists ||
		len(query.Tables) != 1 || subquery.Query == nil || len(subquery.Query.Tables) != 1 || len(subquery.Correlations) == 0 {
		return nil
	}
	innerTable := subquery.Query.Tables[0]
	correlation := subquery.Correlations[0]
	if correlation.Left.TableID != innerTable.ID || correlation.Left.Column == "" || correlation.Right.Column == "" {
		return nil
	}

	localEqualities := make(map[string]bool)
	if innerTable.Node != nil && innerTable.Node.GetWhereDNF() != nil {
		for _, conjunct := range innerTable.Node.GetWhereDNF().Conjuncts {
			if conjunct == nil || conjunct.OpConditions == nil {
				continue
			}
			for _, condition := range conjunct.OpConditions.Data() {
				if condition == nil || condition.Code != explain.OpConditionCodeEq || condition.Value == nil {
					continue
				}
				column := strings.ToLower(condition.ColumnL)
				if column != correlation.Left.Column {
					localEqualities[column] = true
				}
			}
		}
	}
	// With no suffix filter, FirstMatch is the classic correlated-EXISTS path.
	if len(localEqualities) == 0 {
		return nil
	}

	var innerIndex *db.VirtualIndex
	innerIndexes, err := resolveLogicalTableIndexes(design, innerTable, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil
	}
	for _, index := range innerIndexes.Indexes {
		if index == nil || len(index.ColumnsL) < 2 || !strings.EqualFold(index.ColumnsL[0], correlation.Left.Column) {
			continue
		}
		matchedSuffix := 0
		for _, column := range index.ColumnsL[1:] {
			if !localEqualities[column] {
				break
			}
			matchedSuffix++
		}
		if matchedSuffix == len(localEqualities) {
			innerIndex = index
			break
		}
	}
	if innerIndex == nil {
		return nil
	}

	outerTable := query.Tables[0]
	var outerIndex *db.VirtualIndex
	outerIndexes, err := resolveLogicalTableIndexes(design, outerTable, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil
	}
	for _, index := range outerIndexes.Indexes {
		if index != nil && len(index.ColumnsL) > 0 && strings.EqualFold(index.ColumnsL[0], correlation.Right.Column) &&
			(index.IsPrimary || index.IsUnique) {
			outerIndex = index
			break
		}
	}
	if outerIndex == nil {
		return nil
	}

	info := b.tableInfoForLogical(innerTable)
	if info == nil || info.GetTableRows() <= 0 {
		return nil
	}
	tableRows := info.GetTableRows()
	rowsPerGroup := estimateRowsPerLookup(info, innerIndex, 1, tableRows)
	if rowsPerGroup <= 0 || rowsPerGroup == math.MaxInt64 {
		return nil
	}
	localFilter := localPredicateSelectivity(subquery.CorrelationExpr, subquery.OuterTableNames)
	distinctRows := clampRows(float64(tableRows) * localFilter / float64(rowsPerGroup))
	groupRows := clampRows(float64(tableRows) / float64(rowsPerGroup))
	model := NewCostContext(b.DBCtx).Cost
	indexReadCost := indexOnlyReadCost80(NewCostContext(b.DBCtx), innerIndex, tableRows)
	// MySQL LooseScan evaluates one representative row per distinct leading
	// key group before applying suffix predicates. EXPLAIN prefix_cost thus
	// charges all groups, while rows_produced_per_join reflects the filtered
	// distinct rows.
	looseScanCost := indexReadCost + float64(groupRows)*model.RowEvaluateCost
	outerLookupCost := float64(distinctRows) * (model.IOBlockReadCost + model.RowEvaluateCost)
	total := looseScanCost + outerLookupCost
	treeHeight := 1
	if innerIndex.Statistics != nil && innerIndex.Statistics.TreeHeight > 0 {
		treeHeight = innerIndex.Statistics.TreeHeight
	}
	startup := float64(treeHeight)*model.MemoryBlockReadCost + model.IOBlockReadCost + model.RowEvaluateCost
	lookupMethod := AccessMethodIndexRef
	if len(outerIndex.ColumnsL) == 1 {
		lookupMethod = AccessMethodIndexEqRef
	}
	return &PlanNode{
		Operator: PlanLooseScan,
		Children: []*PlanNode{
			{
				Operator: PlanIndexScan, TotalCost: looseScanCost, RunCost: looseScanCost,
				OutputRows: distinctRows, CostRows: distinctRows, RowsExamined: tableRows,
				UsedIndexes: []IndexRef{{Relation: innerTable.Relation, Table: innerTable.RealName, Name: innerIndex.Name}},
				Details: boundAccessDetails(map[string]any{
					"database": innerTable.Relation.Database, "table": innerTable.RealName, "alias": innerTable.Alias,
					"index_used": innerIndex.Name, "access_method": "index", "loosescan": true,
				}, innerTable.Node),
				Pipeline: true,
			},
			// Record one probe; the parent already charges it once per distinct key.
			{
				Operator: PlanParameterizedLookup, StartupCost: model.IOBlockReadCost,
				RunCost: model.RowEvaluateCost, TotalCost: model.IOBlockReadCost + model.RowEvaluateCost,
				OutputRows: 1, CostRows: 1, RowsExamined: 1,
				Properties:  PhysicalProperties{ParameterizedBy: []string{correlation.Left.Table + "." + correlation.Left.Column}},
				UsedIndexes: []IndexRef{{Relation: outerTable.Relation, Table: outerTable.RealName, Name: outerIndex.Name}},
				Details: boundAccessDetails(map[string]any{
					"database": outerTable.Relation.Database, "table": outerTable.RealName, "alias": outerTable.Alias,
					"index_used": outerIndex.Name, "access_method": string(lookupMethod), "rows_per_lookup": int64(1),
				}, outerTable.Node),
				Pipeline: true,
			},
		},
		StartupCost: startup, RunCost: math.Max(total-startup, 0), TotalCost: total,
		OutputRows: outer.OutputRows, CostRows: distinctRows,
		RowsExamined: clampRows(float64(tableRows) + float64(distinctRows)),
		UsedIndexes: []IndexRef{
			{Relation: innerTable.Relation, Table: innerTable.RealName, Name: innerIndex.Name},
			{Relation: outerTable.Relation, Table: outerTable.RealName, Name: outerIndex.Name},
		},
		Details: map[string]any{
			"location": subquery.Location, "strategy": "LOOSE_SCAN",
			"distinct_rows": distinctRows, "groups_examined": groupRows, "outer_lookup_index": outerIndex.Name,
		},
		Pipeline: true,
	}
}

func attachSelectListSubqueryForExplainCost(outer, inner *PlanNode, subquery *LogicalSubquery) *PlanNode {
	return &PlanNode{
		Operator:     PlanCorrelatedSubquery,
		Children:     []*PlanNode{outer, inner},
		StartupCost:  outer.StartupCost,
		RunCost:      outer.RunCost,
		TotalCost:    outer.TotalCost,
		OutputRows:   outer.OutputRows,
		CostRows:     planCostRows(outer),
		RowsExamined: outer.RowsExamined,
		UsedIndexes:  mergeIndexRefs(outer.UsedIndexes, inner.UsedIndexes),
		Details: map[string]any{
			"location": subquery.Location, "strategy": "DEPENDENT_SELECT_LIST",
			"cost_accounting": "MYSQL_ROOT_EXCLUDES_SELECT_SUBQUERY",
		},
		Pipeline: outer.Pipeline,
	}
}

func (b *InternalWhatIfBackend) buildMaterializedInLookupPlan(query *LogicalQuery, outer, inner *PlanNode,
	subquery *LogicalSubquery, design *PhysicalDesign) *PlanNode {
	return b.buildMaterializedInLookupPlanWithOptions(query, outer, inner, subquery, design, DefaultGlobalOptimizeOptions())
}

func (b *InternalWhatIfBackend) buildMaterializedInLookupPlanWithOptions(query *LogicalQuery, outer, inner *PlanNode,
	subquery *LogicalSubquery, design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	if query == nil || query.Root == nil || len(query.Tables) != 1 || inner == nil || subquery == nil {
		return nil
	}
	outerColumn := inSubqueryOuterColumn(query.Root.GetWhereExpr())
	if outerColumn == "" {
		return nil
	}
	table := query.Tables[0]
	var lookupIndex *db.VirtualIndex
	resolved, err := resolveLogicalTableIndexes(design, table, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil
	}
	for _, index := range resolved.Indexes {
		if index == nil || len(index.ColumnsL) == 0 || !strings.EqualFold(index.ColumnsL[0], outerColumn) {
			continue
		}
		if index.IsPrimary || index.IsUnique {
			lookupIndex = index
			break
		}
	}
	if lookupIndex == nil {
		return nil
	}
	if subquery.Query != nil && subquery.Query.Root != nil && subquery.Query.Root.HasGroupBy() {
		// EXPLAIN JSON reports a grouped IN materialization as a separate
		// query block. The root query_cost contains the outer scan only, while
		// the materialized child is still retained for plan visibility.
		return &PlanNode{
			Operator:     PlanSubqueryMaterialize,
			Children:     []*PlanNode{outer, inner},
			StartupCost:  outer.StartupCost,
			RunCost:      outer.RunCost,
			TotalCost:    outer.TotalCost,
			OutputRows:   outer.OutputRows,
			CostRows:     planCostRows(outer),
			RowsExamined: outer.RowsExamined,
			UsedIndexes:  mergeIndexRefs(outer.UsedIndexes, inner.UsedIndexes),
			Details: map[string]any{
				"location": subquery.Location, "strategy": "MATERIALIZATION_EQ_REF",
				"cost_accounting":    "MYSQL_ROOT_EXCLUDES_GROUPED_IN_SUBQUERY",
				"outer_lookup_index": lookupIndex.Name,
			},
			Pipeline: outer.Pipeline,
		}
	}
	model := NewCostContext(b.DBCtx).Cost
	logicalRows := maxInt64(inner.OutputRows, 1)
	costRows := maxInt64(planCostRows(inner), 1)
	materializePerRow := model.MemoryTempTableRowCost + 2*model.KeyCompareCost
	lookupPerRow := model.MemoryBlockReadCost + model.RowEvaluateCost
	materializationCost := model.MemoryTempTableCreateCost + float64(costRows)*materializePerRow
	total := inner.TotalCost + materializationCost + float64(costRows)*lookupPerRow
	outputRows := minInt64(logicalRows, maxInt64(outer.OutputRows, 1))
	return &PlanNode{
		Operator: PlanSubqueryMaterialize, Children: []*PlanNode{inner},
		StartupCost:  inner.TotalCost + materializationCost,
		RunCost:      float64(costRows) * lookupPerRow,
		TotalCost:    total,
		OutputRows:   outputRows,
		CostRows:     minInt64(costRows, maxInt64(planCostRows(outer), 1)),
		RowsExamined: clampRows(float64(inner.RowsExamined) + float64(costRows)),
		UsedIndexes:  mergeIndexRefs(inner.UsedIndexes, []IndexRef{{Relation: table.Relation, Table: table.RealName, Name: lookupIndex.Name}}),
		Details: map[string]any{
			"location": subquery.Location, "strategy": "MATERIALIZATION_EQ_REF",
			"materialized_rows": logicalRows, "outer_lookup_index": lookupIndex.Name,
		},
		Pipeline: false,
	}
}

func inSubqueryOuterColumn(expr parser.ExprNode) string {
	switch node := expr.(type) {
	case *parser.PatternInExpr:
		if node.Sel != nil {
			return strings.ToLower(extractColumnNameL(node.Expr))
		}
	case *parser.BinaryOperationExpr:
		if column := inSubqueryOuterColumn(node.L); column != "" {
			return column
		}
		return inSubqueryOuterColumn(node.R)
	case *parser.ParenthesesExpr:
		return inSubqueryOuterColumn(node.Expr)
	case *parser.UnaryOperationExpr:
		return inSubqueryOuterColumn(node.V)
	}
	return ""
}

func buildFirstMatchSubqueryPlan(outer, lookup *PlanNode, executions int64, subquery *LogicalSubquery) *PlanNode {
	if executions < 1 {
		executions = 1
	}
	// The classic optimizer charges the complete ref fanout for each prefix
	// row; FirstMatch changes duplicate semantics, not POSITION::read_cost.
	perExecution := lookup.TotalCost
	rowsPerExecution := lookup.RowsExamined
	if lookup.OutputRows > 1 {
		rowsPerExecution = int64(math.Max(math.Ceil(float64(lookup.RowsExamined)/float64(lookup.OutputRows)), 1))
	}
	total := outer.TotalCost + float64(executions)*perExecution
	startup := outer.StartupCost + lookup.StartupCost
	return &PlanNode{
		Operator:     PlanFirstMatch,
		Children:     []*PlanNode{outer, lookup},
		StartupCost:  startup,
		RunCost:      math.Max(total-startup, 0),
		TotalCost:    total,
		OutputRows:   outer.OutputRows,
		CostRows:     planCostRows(outer),
		RowsExamined: clampRows(float64(outer.RowsExamined) + float64(executions)*float64(rowsPerExecution)),
		UsedIndexes:  mergeIndexRefs(outer.UsedIndexes, lookup.UsedIndexes),
		Properties:   PhysicalProperties{Ordering: append([]OrderKey(nil), outer.Properties.Ordering...)},
		Details:      map[string]any{"location": subquery.Location, "strategy": "FIRST_MATCH", "executions": executions},
		Pipeline:     outer.Pipeline && lookup.Pipeline,
	}
}

func buildScalarSubqueryOncePlan(outer, inner *PlanNode, subquery *LogicalSubquery) *PlanNode {
	total := outer.TotalCost + inner.TotalCost
	startup := inner.TotalCost + outer.StartupCost
	return &PlanNode{
		Operator:     PlanScalarSubqueryOnce,
		Children:     []*PlanNode{outer, inner},
		StartupCost:  startup,
		RunCost:      math.Max(total-startup, 0),
		TotalCost:    total,
		OutputRows:   outer.OutputRows,
		RowsExamined: clampRows(float64(outer.RowsExamined) + float64(inner.RowsExamined)),
		UsedIndexes:  mergeIndexRefs(outer.UsedIndexes, inner.UsedIndexes),
		Details:      map[string]any{"location": subquery.Location, "strategy": "ONCE"},
		Pipeline:     outer.Pipeline,
	}
}

func buildCorrelatedSubqueryPlan(outer, inner *PlanNode, executions int64, predicateSelectivity float64,
	subquery *LogicalSubquery) *PlanNode {
	if executions < 1 {
		executions = 1
	}
	total := outer.TotalCost + float64(executions)*inner.TotalCost
	startup := outer.StartupCost + inner.TotalCost
	outputRows := outer.OutputRows
	if subquery != nil && subquery.Location == "WHERE" {
		outputRows = clampRows(float64(outer.OutputRows) * clampSelectivity(predicateSelectivity))
	}
	return &PlanNode{
		Operator:     PlanCorrelatedSubquery,
		Children:     []*PlanNode{outer, inner},
		StartupCost:  startup,
		RunCost:      math.Max(total-startup, 0),
		TotalCost:    total,
		OutputRows:   outputRows,
		CostRows:     outputRows,
		RowsExamined: clampRows(float64(outer.RowsExamined) + float64(executions)*float64(inner.RowsExamined)),
		UsedIndexes:  mergeIndexRefs(outer.UsedIndexes, inner.UsedIndexes),
		Details:      map[string]any{"location": subquery.Location, "strategy": "ROW_BY_ROW", "executions": executions},
		Pipeline:     outer.Pipeline,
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

func (b *InternalWhatIfBackend) buildMaterializedSubqueryPlan(outer, inner *PlanNode, subquery *LogicalSubquery) *PlanNode {
	model := NewCostContext(b.DBCtx).Cost
	writeCost := model.MemoryTempTableCreateCost + float64(inner.OutputRows)*model.MemoryTempTableRowCost
	lookupCount := outer.OutputRows
	if subquery.Type == SubqueryTypeExists || subquery.Type == SubqueryTypeNotExists {
		lookupCount = 1
	}
	lookupCost := float64(maxInt64(lookupCount, 1)) * model.KeyCompareCost
	total := outer.TotalCost + inner.TotalCost + writeCost + lookupCost
	startup := inner.TotalCost + writeCost + outer.StartupCost
	return &PlanNode{
		Operator:     PlanSubqueryMaterialize,
		Children:     []*PlanNode{outer, inner},
		StartupCost:  startup,
		RunCost:      math.Max(total-startup, 0),
		TotalCost:    total,
		OutputRows:   outer.OutputRows,
		RowsExamined: clampRows(float64(outer.RowsExamined) + float64(inner.RowsExamined)),
		UsedIndexes:  mergeIndexRefs(outer.UsedIndexes, inner.UsedIndexes),
		Details:      map[string]any{"location": subquery.Location, "strategy": "MATERIALIZATION", "materialized_rows": inner.OutputRows},
		Pipeline:     false,
	}
}

func (b *InternalWhatIfBackend) buildSemiJoinSubqueryPlan(outer, inner *PlanNode, subquery *LogicalSubquery) *PlanNode {
	model := NewCostContext(b.DBCtx).Cost
	buildCost := float64(inner.OutputRows) * (model.RowEvaluateCost + model.KeyCompareCost)
	probeCost := float64(outer.OutputRows) * model.KeyCompareCost
	total := outer.TotalCost + inner.TotalCost + buildCost + probeCost
	startup := inner.TotalCost + buildCost + outer.StartupCost
	strategy := "HASH_SEMI_JOIN"
	if subquery.Type == SubqueryTypeNotExists {
		strategy = "HASH_ANTI_JOIN"
	}
	return &PlanNode{
		Operator:     PlanSemiJoin,
		Children:     []*PlanNode{outer, inner},
		StartupCost:  startup,
		RunCost:      math.Max(total-startup, 0),
		TotalCost:    total,
		OutputRows:   outer.OutputRows,
		RowsExamined: clampRows(float64(outer.RowsExamined) + float64(inner.RowsExamined)),
		UsedIndexes:  mergeIndexRefs(outer.UsedIndexes, inner.UsedIndexes),
		Details:      map[string]any{"location": subquery.Location, "strategy": strategy, "build_rows": inner.OutputRows},
		Pipeline:     true,
	}
}

func (b *InternalWhatIfBackend) buildDuplicateWeedoutPlan(outer, inner *PlanNode,
	subquery *LogicalSubquery) *PlanNode {
	ndv, _, _ := b.subqueryOutputNDV(subquery)
	if ndv <= 0 || ndv >= float64(inner.OutputRows) {
		return nil
	}
	model := NewCostContext(b.DBCtx).Cost
	dedupCost := float64(inner.OutputRows) * model.KeyCompareCost
	buildCost := ndv * model.RowEvaluateCost
	probeCost := float64(outer.OutputRows) * model.KeyCompareCost
	total := outer.TotalCost + inner.TotalCost + dedupCost + buildCost + probeCost
	startup := inner.TotalCost + dedupCost + buildCost + outer.StartupCost
	return &PlanNode{
		Operator:     PlanDuplicateWeedout,
		Children:     []*PlanNode{outer, inner},
		StartupCost:  startup,
		RunCost:      math.Max(total-startup, 0),
		TotalCost:    total,
		OutputRows:   outer.OutputRows,
		RowsExamined: clampRows(float64(outer.RowsExamined) + float64(inner.RowsExamined)),
		UsedIndexes:  mergeIndexRefs(outer.UsedIndexes, inner.UsedIndexes),
		Details:      map[string]any{"location": subquery.Location, "strategy": "DUPLICATE_WEEDOUT", "distinct_rows": clampRows(ndv)},
		Pipeline:     false,
	}
}

func (b *InternalWhatIfBackend) buildLooseScanSubqueryPlan(outer *PlanNode,
	subquery *LogicalSubquery, design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	if subquery == nil || subquery.OutputTableID < 0 || subquery.OutputTableID >= len(subquery.Query.Tables) || subquery.OutputColumn == "" {
		return nil
	}
	table := subquery.Query.Tables[subquery.OutputTableID]
	var selected *db.VirtualIndex
	resolved, err := resolveLogicalTableIndexes(design, table, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil
	}
	for _, index := range resolved.Indexes {
		if index != nil && len(index.ColumnsL) > 0 && strings.EqualFold(index.ColumnsL[0], subquery.OutputColumn) {
			selected = index
			break
		}
	}
	if selected == nil {
		return nil
	}
	ndv, _, _ := b.subqueryOutputNDV(subquery)
	if ndv <= 0 {
		return nil
	}
	model := NewCostContext(b.DBCtx).Cost
	treeHeight := 1
	if selected.Statistics != nil && selected.Statistics.TreeHeight > 0 {
		treeHeight = selected.Statistics.TreeHeight
	}
	startup := float64(treeHeight) * model.MemoryBlockReadCost
	looseRunCost := ndv * (model.MemoryBlockReadCost + model.KeyCompareCost)
	loose := &PlanNode{
		Operator:     PlanLooseScan,
		StartupCost:  startup,
		RunCost:      looseRunCost,
		TotalCost:    startup + looseRunCost,
		OutputRows:   clampRows(ndv),
		RowsExamined: clampRows(ndv),
		UsedIndexes:  []IndexRef{{Relation: table.Relation, Table: table.RealName, Name: selected.Name}},
		Details: boundAccessDetails(map[string]any{
			"database": table.Relation.Database, "table": table.RealName, "alias": table.Alias,
			"index_used": selected.Name, "strategy": "LOOSE_SCAN",
		}, table.Node),
		Pipeline: true,
	}
	probeCost := float64(outer.OutputRows) * model.KeyCompareCost
	total := outer.TotalCost + loose.TotalCost + probeCost
	return &PlanNode{
		Operator:     PlanLooseScan,
		Children:     []*PlanNode{outer, loose},
		StartupCost:  loose.TotalCost + outer.StartupCost,
		RunCost:      math.Max(total-loose.TotalCost-outer.StartupCost, 0),
		TotalCost:    total,
		OutputRows:   outer.OutputRows,
		RowsExamined: clampRows(float64(outer.RowsExamined) + ndv),
		UsedIndexes:  mergeIndexRefs(outer.UsedIndexes, loose.UsedIndexes),
		Details:      map[string]any{"location": subquery.Location, "strategy": "LOOSE_SCAN", "distinct_rows": clampRows(ndv)},
		Pipeline:     true,
	}
}

func (b *InternalWhatIfBackend) subqueryOutputNDV(subquery *LogicalSubquery) (float64, float64, string) {
	if subquery == nil || subquery.OutputTableID < 0 || subquery.OutputTableID >= len(subquery.Query.Tables) || subquery.OutputColumn == "" {
		return 0, 0.2, "subquery output NDV is unavailable"
	}
	return b.columnNDV(subquery.Query.Tables[subquery.OutputTableID], subquery.OutputColumn)
}

func cheapestPlanNode(plans ...*PlanNode) *PlanNode {
	var best *PlanNode
	for _, plan := range plans {
		if plan != nil && (best == nil || plan.TotalCost < best.TotalCost) {
			best = plan
		}
	}
	return best
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
