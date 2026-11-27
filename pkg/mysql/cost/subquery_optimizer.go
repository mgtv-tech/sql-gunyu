package cost

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func (b *InternalWhatIfBackend) attachSubqueryPlans(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, outer *QueryPlanEstimate, options OptimizeOptions) (*QueryPlanEstimate, error) {

	root, rootOperators := detachPostFilterRootOperators(outer.Root)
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
	hadWhereSubqueries := len(whereSubqueries) > 0
	postWhereFinalized := false
	searchTruncated := outer.SearchTruncated
	for i, subquery := range whereSubqueries {
		var innerConfidence float64
		var innerWarnings []string
		var innerTruncated bool
		var err error
		finalizeNow := options.WholeQueryCost && i == len(whereSubqueries)-1 && len(rootOperators) == 0
		root, innerConfidence, innerWarnings, innerTruncated, err = b.attachOneSubqueryPlanWithOptions(
			ctx, query, design, root, subquery, options, finalizeNow, excludeSelectSubquerySort)
		if err != nil {
			return nil, err
		}
		if finalizeNow {
			postWhereFinalized = true
		}
		searchTruncated = searchTruncated || innerTruncated
		confidence = minFloat(confidence, innerConfidence)
		warnings = append(warnings, innerWarnings...)
		if options.WholeQueryCost && b.existsEligibility(query, subquery).incomplete() {
			warnings = append(warnings, existsSessionWarning)
		}
	}
	if !postWhereFinalized {
		root, rootOperators = removeSatisfiedJoinSort(query, root, rootOperators, design, options)
		root = b.reapplyPostFilterRootOperators(query, root, rootOperators, design, options,
			excludeSelectSubquerySort, hadWhereSubqueries)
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
	estimate := &QueryPlanEstimate{Valid: true, Root: root, Confidence: confidence, Warnings: uniqueCostStrings(warnings), SearchTruncated: searchTruncated}
	finalizePlanEstimate(estimate)
	return estimate, nil
}

func (b *InternalWhatIfBackend) attachOneSubqueryPlan(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, root *PlanNode, subquery *LogicalSubquery,
	options OptimizeOptions) (*PlanNode, float64, []string, error) {
	plan, confidence, warnings, _, err := b.attachOneSubqueryPlanWithOptions(ctx, query, design, root, subquery, options, false, false)
	return plan, confidence, warnings, err
}

func (b *InternalWhatIfBackend) attachOneSubqueryPlanWithOptions(ctx context.Context, query *LogicalQuery,
	design *PhysicalDesign, root *PlanNode, subquery *LogicalSubquery,
	options OptimizeOptions, finalizePostWhere, excludeSelectSubquerySort bool) (*PlanNode, float64, []string, bool, error) {
	finishPostWhere := func(plan *PlanNode) *PlanNode {
		if plan == nil || !finalizePostWhere {
			return plan
		}
		return b.finishPostWherePlan(query, plan, design, options, excludeSelectSubquerySort)
	}
	if options.WholeQueryCost && subquery.Correlated && subquery.Location == "SELECT" {
		plan, conf, warns, err := b.attachSelectListSubqueryWork(ctx, query, root, subquery, design, options)
		return plan, conf, warns, false, err
	}
	inner, err := b.Optimize(ctx, subquery.Query, design, options)
	if err != nil {
		return root, 0, nil, false, err
	}
	if inner == nil || !inner.Valid || inner.Root == nil {
		return root, 0, nil, false, fmt.Errorf("%s subquery could not be optimized", subquery.Location)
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
		var unconditionedFanout bool
		nestedSubqueryPlan := planContainsSubqueryOperator(inner.Root)
		if !options.WholeQueryCost && nestedSubqueryPlan && subquery.Type == SubqueryTypeExists {
			if flattened, flattenedConfidence, flattenedWarnings := b.buildClassicFlattenedNestedExistsPlan(
				ctx, query, root, subquery, design, options); flattened != nil {
				return flattened, minFloat(confidence, flattenedConfidence),
					append(warnings, flattenedWarnings...), false, nil
			}
		}
		directInput := !options.WholeQueryCost || (subquery.Type != SubqueryTypeExists && subquery.Type != SubqueryTypeNotExists) ||
			(innerPlan.Operator == PlanTableScan || innerPlan.Operator == PlanIndexScan)
		if directInput && len(subquery.Query.Tables) == 1 && len(subquery.Correlations) > 0 && !nestedSubqueryPlan {
			var supplied map[string]float64
			if options.WholeQueryCost && len(query.Tables) == 1 {
				supplied = b.suppliedRefRows(subquery, query.Tables[0], existenceParentBindings(query.Tables[0]))
			}
			innerPlan, lookupConfidence, lookupWarnings, unconditionedFanout = b.chooseBoundRef(
				subquery.Query.Tables[0], subquery.Correlations, nil, design, inner.Root, options, 0, nil, supplied,
			)
		}
		confidence = minFloat(confidence, lookupConfidence)
		warnings = append(warnings, lookupWarnings...)
		if subquery.Location == "SELECT" {
			return attachSelectListSubqueryForExplainCost(root, innerPlan, subquery), confidence, warnings, false, nil
		}
		predicateSelectivity := float64(1)
		if subquery.PredicateExpr != nil {
			var outerInfo *db.TableInfo
			if len(query.Tables) == 1 {
				outerInfo = b.tableInfoForLogical(query.Tables[0])
			}
			predicateSelectivity = estimateExprTreeSelectivityWithCache(subquery.PredicateExpr, outerInfo, b.SampleMatchCache())
		}
		rowByRow := buildCorrelatedSubqueryPlan(root, innerPlan, executions, predicateSelectivity, subquery)
		if options.WholeQueryCost && (subquery.Type == SubqueryTypeExists || subquery.Type == SubqueryTypeNotExists) {
			// Without an ordered existence hit-rate model, correlated EXISTS
			// probes must not receive ROW_BY_ROW LIMIT early-stop discounting.
			rowByRow.Details["strategy"] = "DEPENDENT_EXISTS"
		}
		if subquery.Type == SubqueryTypeExists && len(innerPlan.UsedIndexes) > 0 {
			rowByRow = buildFirstMatchSubqueryPlan(root, innerPlan, executions, subquery)
			if options.WholeQueryCost && (!b.allowsExistsStrategy(query, subquery, db.SemijoinFirstMatch) || nestedSubqueryPlan) {
				rowByRow.Operator = PlanCorrelatedSubquery
				rowByRow.Details["strategy"] = "DEPENDENT_EXISTS"
				if innerPlan.Operator != PlanParameterizedLookup {
					// An index inside an independently built subtree does not
					// prove where the first witness occurs for this binding.
					rowByRow.RowsExamined = clampRows(float64(root.RowsExamined) + float64(executions)*float64(innerPlan.RowsExamined))
				}
			}
		}
		// The standalone driver did not apply its ancestor bindings, and
		// the ref fanout is a global mean over keys. It does not establish
		// the mean for the bindings surviving this driver's predicates.
		if (unconditionedFanout && queryBlockHasExternalBinding(query)) ||
			(len(subquery.Query.Tables) > 1 && queryBlockHasExternalBinding(subquery.Query) && planContainsUnconditionedRefLookup(innerPlan)) {
			rowByRow.Details["lookup_estimate_basis"] = "unconditioned_ref_fanout"
		}
		if subquery.HasResidualCorrelation {
			var buffered *PlanNode
			if len(innerPlan.UsedIndexes) == 0 && (subquery.Type == SubqueryTypeExists || subquery.Type == SubqueryTypeNotExists) &&
				(!options.WholeQueryCost || !b.compositeSemiJoinInner(subquery) && b.allowsExistsStrategy(query, subquery, db.SemijoinFirstMatch|db.SemijoinBuffer)) {
				buffered = b.buildResidualCorrelatedSemiJoinPlan(root, inner.Root, subquery)
			}
			return cheapestPlanNode(finishPostWhere(rowByRow), finishPostWhere(buffered)), confidence, warnings, false, nil
		}
		if (subquery.Type == SubqueryTypeExists || subquery.Type == SubqueryTypeNotExists) && len(subquery.Correlations) > 0 {
			semi := b.buildSemiJoinSubqueryPlan(query, root, inner.Root, subquery, options)
			var materialize *PlanNode
			if options.WholeQueryCost && subquery.Type == SubqueryTypeExists {
				materialize = b.buildMultiTableExistsMaterializePlan(query, root, inner.Root, subquery, options)
			}
			// Both plans implement the same semi-join over the same outer
			// occurrence. Their physical work populations can differ.
			if options.WholeQueryCost && subquery.Type == SubqueryTypeExists {
				if semi != nil {
					rowByRow.OutputRows = semi.OutputRows
				} else if materialize != nil {
					rowByRow.OutputRows = materialize.OutputRows
				}
			}
			var detail, loose, reverse *PlanNode
			var reverseConfidence float64
			var reverseWarnings []string
			if !nestedSubqueryPlan && !options.WholeQueryCost {
				detail = b.buildCorrelatedExistsRangePlan(query, root, inner.Root, subquery, design, options)
				loose = b.buildCorrelatedLooseScanSubqueryPlan(query, root, subquery, design, options)
				if loose != nil {
					best, w := chooseWeedoutAlternative(warnings, rowByRow, detail, loose)
					return best, confidence, w, false, nil
				}
			}
			observed := b.scopedObservedEvidence(query, options)
			bound, bounded := b.nestedExistsModelRowBound(query, subquery)
			var parameterized *PlanNode
			var paramProbe *existenceProbe
			var paramTruncated, paramEarlyStopped bool
			if options.WholeQueryCost && subquery.Type == SubqueryTypeExists {
				if observed == nil {
					parameterized, paramProbe, paramTruncated = b.buildParameterizedExistencePlan(
						query, root, subquery, design, options, rowByRow.OutputRows, bound, bounded)
				}
				var innerDetail *PlanNode
				if !nestedSubqueryPlan {
					innerDetail = inner.Root
				}
				merged := b.buildUnifiedSemiJoinReversePlans(ctx, query, subquery, root, innerDetail, design, options, observed)
				detail = cheapestPlanNode(detail, merged.weedout)
				loose = cheapestPlanNode(loose, merged.loose)
				reverse, reverseConfidence, reverseWarnings = merged.intermediate, merged.intermediateConf, merged.intermediateWarns
				if err := ctx.Err(); err != nil {
					return nil, 0, nil, false, err
				}
			}
			finish := func(plan *PlanNode) *PlanNode {
				if plan == nil {
					return nil
				}
				if observed != nil {
					// Every legal driver emits the same surviving outer rows.
					// The full count prices the blocking sort; a prefix count
					// would lose later matches and understate its work.
					observed.ApplyLogicalHits(plan)
				} else if bounded {
					plan.CostRows = minInt64(planCostRows(plan), bound)
					plan.OutputRows = minInt64(plan.OutputRows, bound)
				}
				return finishPostWhere(plan)
			}
			var dependent *PlanNode
			var dependentWarnings []string
			if observed != nil && finalizePostWhere {
				dependent, dependentWarnings = observed.FinishDependent(rowByRow, design)
			} else {
				dependent = finish(rowByRow)
			}
			if parameterized != nil && finalizePostWhere {
				parameterized, paramEarlyStopped = b.finishParameterizedExistencePlan(
					query, parameterized, paramProbe, design, options, excludeSelectSubquerySort)
			}
			semi, materialize, detail, loose, reverse = finish(semi), finish(materialize), finish(detail), finish(loose), finish(reverse)
			best, warnings := chooseWeedoutAlternative(warnings, dependent, parameterized, semi, materialize, detail, loose, reverse)
			if best != nil && best == reverse {
				return reverse, minFloat(inner.Confidence, reverseConfidence), append(warnings, reverseWarnings...), false, nil
			}
			if best != nil && best == parameterized {
				confidence = minFloat(confidence, 0.65)
				if paramEarlyStopped {
					warnings = append(warnings, parameterizedExistenceWarning)
				}
				return best, confidence, warnings, false, nil
			}
			if best == dependent {
				warnings = append(warnings, dependentWarnings...)
			}
			if paramTruncated {
				warnings = append(warnings, existenceProbeDepthTruncatedWarning)
			}
			return best, confidence, warnings, paramTruncated, nil
		}
		if subquery.Type == SubqueryTypeNotIn {
			estimatedNull, nullable, nullableOuter := b.applyNotInNullSemantics(rowByRow, query, subquery)
			confidence = minFloat(confidence, 0.55)
			if estimatedNull {
				warnings = append(warnings, "NOT IN subquery output is estimated to contain NULL; the model predicts that WHERE discards all UNKNOWN results")
			} else if nullable {
				warnings = append(warnings, "NOT IN subquery output is nullable; result cardinality depends on whether the filtered subquery contains NULL")
			} else if nullableOuter {
				warnings = append(warnings, "NOT IN outer operand is nullable; rows with NULL outer values evaluate to UNKNOWN and are discarded by WHERE")
			}
		}
		return finishPostWhere(rowByRow), confidence, warnings, false, nil
	}

	switch subquery.Type {
	case SubqueryTypeIn, SubqueryTypeNotIn, SubqueryTypeExists, SubqueryTypeNotExists:
		if options.WholeQueryCost && subquery.Location == "WHERE" &&
			(subquery.Type == SubqueryTypeExists || subquery.Type == SubqueryTypeNotExists) {
			if !stableExistsInput(subquery.Query) {
				each := buildCorrelatedSubqueryPlan(root, inner.Root, planCostRows(root), 1, subquery)
				each.Details["strategy"] = "REEVALUATE_EXISTS"
				return finishPostWhere(each), confidence, warnings, false, nil
			}
			once := buildScalarSubqueryOncePlan(root, inner.Root, subquery)
			once.Details["strategy"], once.Details["executions"] = "EXISTS_ONCE", int64(1)
			semi := b.buildSemiJoinSubqueryPlan(query, root, inner.Root, subquery, options)
			var materialized *PlanNode
			if b.allowsExistsStrategy(query, subquery, db.SemijoinMaterialize) {
				materialized = b.buildMaterializedSubqueryPlan(root, inner.Root, subquery)
			}
			return cheapestPlanNode(finishPostWhere(once), finishPostWhere(semi), finishPostWhere(materialized)), confidence, warnings, false, nil
		}
		var candidates []*PlanNode
		if subquery.Type == SubqueryTypeIn {
			if !options.WholeQueryCost {
				if directLookup := b.buildMaterializedInLookupPlanWithOptions(query, root, inner.Root, subquery, design, options); directLookup != nil {
					return finishPostWhere(directLookup), confidence, warnings, false, nil
				}
			} else if b.allowsInSemijoinSwitch(query, subquery, db.SemijoinMaterialize) {
				if directLookup := b.buildMaterializedInLookupPlanWithOptions(query, root, inner.Root, subquery, design, options); directLookup != nil {
					candidates = append(candidates, directLookup)
				}
			}
		}
		if !options.WholeQueryCost || subquery.Type != SubqueryTypeIn || b.allowsInSemijoinSwitch(query, subquery, db.SemijoinMaterialize) {
			candidates = append(candidates, b.buildMaterializedSubqueryPlan(root, inner.Root, subquery))
		}
		allowSemiJoin := !options.WholeQueryCost
		if options.WholeQueryCost {
			switch subquery.Type {
			case SubqueryTypeIn:
				allowSemiJoin = b.allowsInSemijoinSwitch(query, subquery, db.SemijoinFirstMatch|db.SemijoinBuffer)
			case SubqueryTypeNotIn:
				// NOT IN with any nullable side (outer or inner) must NEVER
				// enter pure AntiJoin and must keep three-valued NULL logic.
				allowSemiJoin = b.notInBothSidesNonNull(query, subquery) &&
					b.notInAntiJoinVersionSupported(query, subquery) &&
					b.allowsInSemijoinSwitch(query, subquery, db.SemijoinFirstMatch|db.SemijoinBuffer)
			default:
				allowSemiJoin = true
			}
		}
		if allowSemiJoin {
			if semi := b.buildSemiJoinSubqueryPlan(query, root, inner.Root, subquery, options); semi != nil {
				candidates = append(candidates, semi)
			}
		}
		if subquery.Type == SubqueryTypeIn {
			if !options.WholeQueryCost || b.allowsInSemijoinSwitch(query, subquery, db.SemijoinWeedout) {
				if duplicateWeedout := b.buildDuplicateWeedoutPlan(root, inner.Root, subquery, options); duplicateWeedout != nil {
					candidates = append(candidates, duplicateWeedout)
				}
			}
			if !options.WholeQueryCost || b.allowsInSemijoinSwitch(query, subquery, db.SemijoinLooseScan) {
				if looseScan := b.buildLooseScanSubqueryPlan(root, subquery, design, options); looseScan != nil {
					candidates = append(candidates, looseScan)
				}
			}
		}
		if len(candidates) == 0 {
			// Fallback when semijoin switches disable all IN semijoin strategies.
			candidates = append(candidates, b.buildMaterializedSubqueryPlan(root, inner.Root, subquery))
		}
		var estimatedNull, nullable, nullableOuter bool
		if subquery.Type == SubqueryTypeNotIn {
			for _, candidate := range candidates {
				if candidate == nil {
					continue
				}
				est, nul, nulOuter := b.applyNotInNullSemantics(candidate, query, subquery)
				estimatedNull = estimatedNull || est
				nullable = nullable || nul
				nullableOuter = nullableOuter || nulOuter
			}
		}
		for i, candidate := range candidates {
			candidates[i] = finishPostWhere(candidate)
		}
		selected, warnings := chooseWeedoutAlternative(warnings, candidates...)
		if subquery.Type == SubqueryTypeNotIn {
			confidence = minFloat(confidence, 0.55)
			if estimatedNull {
				warnings = append(warnings, "NOT IN subquery output is estimated to contain NULL; the model predicts that WHERE discards all UNKNOWN results")
			} else if nullable {
				warnings = append(warnings, "NOT IN subquery output is nullable; result cardinality depends on whether the filtered subquery contains NULL")
			} else if nullableOuter {
				warnings = append(warnings, "NOT IN outer operand is nullable; rows with NULL outer values evaluate to UNKNOWN and are discarded by WHERE")
			}
		}
		return selected, confidence, warnings, false, nil
	case SubqueryTypeScalar:
		return finishPostWhere(buildScalarSubqueryOncePlan(root, inner.Root, subquery)), confidence, warnings, false, nil
	default:
		return finishPostWhere(b.buildMaterializedSubqueryPlan(root, inner.Root, subquery)), confidence, warnings, false, nil
	}
}

// A middle row supplies at most one outer primary key. For the modeled table
// population, ceil(table rows × complete singleton frequency) therefore bounds
// the surviving outer rows before LIMIT. Take the minimum across mandatory
// equalities without assuming independence. On InnoDB the catalog row count
// is estimated and may have been refreshed separately from the histogram.
func (b *InternalWhatIfBackend) nestedExistsModelRowBound(query *LogicalQuery, subquery *LogicalSubquery) (int64, bool) {
	if query == nil || subquery == nil || subquery.Query == nil || len(query.Tables) != 1 || len(subquery.Query.Tables) != 1 {
		return 0, false
	}
	if subquery.Query.SetOp != nil || subquery.Query.CTE != nil || subquery.Query.JoinTree != nil || subquery.Query.OuterJoin != nil {
		return 0, false
	}
	stmt, ok := query.Statement.(*parser.SelectStmt)
	if !ok || !isPositiveExistsConjunct(stmt.Where, subquery) {
		return 0, false
	}
	outer, middle := query.Tables[0], subquery.Query.Tables[0]
	outerInfo, info := b.tableInfoForLogical(outer), b.tableInfoForLogical(middle)
	if outerInfo == nil || info == nil || info.Stats == nil || len(info.Stats.Histograms) == 0 {
		return 0, false
	}
	rows := info.GetTableRows()
	if rows <= 0 || rows > 1<<53 || rows != info.Stats.TotalRows {
		return 0, false
	}
	dnf := middle.Node.GetWhereDNF()
	if dnf == nil || dnf.Overflow || len(dnf.Conjuncts) != 1 || dnf.Conjuncts[0] == nil {
		return 0, false
	}
	bound, found := rows, false
	for _, condition := range dnf.Conjuncts[0].OpConditions.Data() {
		if condition == nil || condition.Code != explain.OpConditionCodeEq ||
			!fixedOrderKeyValue(info, condition.ColumnL, condition.Value) {
			continue
		}
		eq, ok := condition.Expr.(*parser.BinaryOperationExpr)
		if !ok || eq.Op != parser.OpEQ {
			continue
		}
		column := parser.ExtractColumn(eq.L)
		if column == nil {
			column = parser.ExtractColumn(eq.R)
		}
		if !existenceColumnBelongsTo(column, middle) || !strings.EqualFold(column.Name.L, condition.ColumnL) {
			continue
		}
		meta := info.GetColumn(condition.ColumnL)
		h := info.GetColumnHistogram(condition.ColumnL)
		if meta.IsNullable || meta.DataTypeClass != db.ColumnDataTypeInt || h == nil || h.SamplingRate != 1 || !validIntegerSingleton(h) {
			continue
		}
		frequency, ok := existenceEqualityFrequency(info, condition.ColumnL, condition.Value)
		if ok {
			bound = minInt64(bound, int64(math.Ceil(float64(rows)*frequency)))
			found = true
		}
	}
	if !found || !existenceCorrelationsBelongTo(subquery.CorrelationExpr, middle, outer) {
		return 0, false
	}
	_, _, unique := nestedDriverReversePredicates(subquery, outer, middle, outerInfo, info)
	return bound, unique
}

func (b *InternalWhatIfBackend) attachSelectListSubqueryWork(ctx context.Context, outerQuery *LogicalQuery, outer *PlanNode,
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
	inner, _, err := b.optimizeSingleTable(ctx, &scanQuery, design, options)
	if err != nil {
		return outer, 0, nil, err
	}
	if inner == nil || !inner.Valid || inner.Root == nil {
		return outer, 0, nil, fmt.Errorf("SELECT subquery could not be optimized")
	}
	costCtx := NewCostContext(b.DBCtx)
	rowWidth := sortRowSizeBytes(info)
	finishProbe := func(access *PlanNode, sortNeeded, earlyStop bool) *PlanNode {
		root := b.applyWorkAggregation(query, access, false, 0)
		if sortNeeded {
			root = wrapPlanNode(root, PlanSort, estimateSortCostForOptions(costCtx, root.OutputRows, rowWidth, options), root.OutputRows, true)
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
			proof := indexOrderProof(index, table.Node, info, design, options.PlanConstraints, fixed, AccessMethodIndexRef)
			if proof.support == orderSupported && queryAggregateCount(query) == 0 {
				lookup.Properties.Ordering = proof.keys
				if proof.scan != "" {
					lookup.Details["scan_direction"] = proof.scan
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
	probe, confidence, warnings, unconditioned := b.chooseParameterizedLookup(table, subquery.Correlations, nil, design, scan, options, 0, finish)
	root := buildSelectListSubqueryWork(outer, probe)
	if unconditioned && queryBlockHasExternalBinding(outerQuery) {
		root.Details["lookup_estimate_basis"] = "unconditioned_ref_fanout"
	}
	return root, minFloat(inner.Confidence, confidence), append(inner.Warnings, warnings...), nil
}

func planContainsUnconditionedRefLookup(root *PlanNode) bool {
	if root == nil {
		return false
	}
	if (root.Operator == PlanParameterizedLookup || root.Operator == PlanMultiRangeRead) &&
		root.Details["lookup_estimate_basis"] == "unconditioned_ref_fanout" {
		return true
	}
	for _, child := range root.Children {
		if planContainsUnconditionedRefLookup(child) {
			return true
		}
	}
	return false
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

// buildClassicFlattenedNestedExistsPlan preserves historical native-EXPLAIN
// calibration for non-WholeQueryCost mode only. WholeQueryCost enumerates all
// flattened semijoin drivers through buildUnifiedSemiJoinReversePlans.
func (b *InternalWhatIfBackend) buildClassicFlattenedNestedExistsPlan(ctx context.Context, query *LogicalQuery,
	outer *PlanNode, subquery *LogicalSubquery, design *PhysicalDesign,
	options OptimizeOptions) (*PlanNode, float64, []string) {
	if options.WholeQueryCost {
		return nil, 0, nil
	}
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
	// Classic EXPLAIN cost retains its historical covering-scan calibration.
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

func (b *InternalWhatIfBackend) notInAntiJoinVersionSupported(query *LogicalQuery, subquery *LogicalSubquery) bool {
	if b == nil {
		return false
	}
	if b.DBCtx != nil && b.DBCtx.HasOnlineSession() {
		return mysqlExistsVersion(b.DBCtx.Version, 17)
	}
	for _, block := range []*LogicalQuery{query, subquery.Query} {
		if block == nil {
			continue
		}
		for _, table := range block.Tables {
			info := b.tableInfoForLogical(table)
			if info != nil && info.Stats != nil && info.Stats.MySQLVersion.Major > 0 {
				if !mysqlExistsVersion(info.Stats.MySQLVersion, 17) {
					return false
				}
			}
		}
	}
	return true
}

func (b *InternalWhatIfBackend) applyNotInNullSemantics(plan *PlanNode, query *LogicalQuery, subquery *LogicalSubquery) (bool, bool, bool) {
	if plan == nil || subquery == nil || subquery.Query == nil {
		return false, false, false
	}
	var estimatedNull, nullableInner, nullableOuter bool
	if subquery.OutputTableID >= 0 && subquery.OutputTableID < len(subquery.Query.Tables) && subquery.OutputColumn != "" {
		table := subquery.Query.Tables[subquery.OutputTableID]
		info := b.tableInfoForLogical(table)
		if info != nil && !subqueryOutputRejectsNull(subquery) {
			column := info.GetColumn(subquery.OutputColumn)
			stats := info.GetColumnStats(subquery.OutputColumn)
			nullable := column != nil && column.IsNullable
			estNull := stats != nil && stats.NullCount > 0
			if nullable || estNull {
				if plan.Details == nil {
					plan.Details = make(map[string]any)
				}
				plan.Details["null_aware"] = true
				plan.Details["nullable_output"] = true
				nullableInner = true
				estimatedNull = estNull
				if estNull {
					// MySQL's three-valued logic makes x NOT IN (.., NULL, ..)
					// UNKNOWN for every non-matching x. The filtered subquery's NULL
					// presence is a statistical prediction, so keep confidence conservative.
					plan.OutputRows = 0
					plan.CostRows = 0
					plan.Details["known_null_rows"] = stats.NullCount
				}
			}
		}
	}
	// Check outer left-hand operand nullability: NULL NOT IN (...) evaluates to
	// UNKNOWN for NULL outer rows even when the subquery output is NOT NULL.
	if query != nil {
		if inExpr, ok := subquery.PredicateExpr.(*parser.PatternInExpr); ok && inExpr != nil {
			if outerCol := parser.ExtractColumn(inExpr.Expr); outerCol != nil {
				for _, tbl := range query.Tables {
					if tbl == nil || !existenceColumnBelongsTo(outerCol, tbl) {
						continue
					}
					outerInfo := b.tableInfoForLogical(tbl)
					if outerInfo == nil || tableColumnRejectsNull(tbl, outerCol.Name.L) {
						break
					}
					nonNullFrac, outerNullable := columnNonNullFraction(outerInfo, outerCol.Name.L)
					if outerNullable || nonNullFrac < 1 {
						nullableOuter = true
						if plan.Details == nil {
							plan.Details = make(map[string]any)
						}
						plan.Details["null_aware"] = true
						plan.Details["nullable_outer"] = true
						if !estimatedNull && nonNullFrac < 1 {
							plan.OutputRows = clampRows(float64(plan.OutputRows) * nonNullFrac)
							if plan.CostRows > 0 {
								plan.CostRows = clampRows(float64(plan.CostRows) * nonNullFrac)
							}
						}
					}
					break
				}
			}
		}
	}
	return estimatedNull, nullableInner, nullableOuter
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
	tableInfo := b.tableInfoForLogical(table)
	var lookupIndex *db.VirtualIndex
	resolved, err := resolveLogicalTableIndexes(design, table, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil
	}
	for _, index := range resolved.Indexes {
		if index == nil || len(index.ColumnsL) != 1 || !strings.EqualFold(index.ColumnsL[0], outerColumn) {
			continue
		}
		if tableInfo != nil && !tableInfo.IndexPartCoversValue(index, 0) {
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
		Properties:   PhysicalProperties{Ordering: append([]OrderKey(nil), outer.Properties.Ordering...)},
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
		Properties:   PhysicalProperties{Ordering: append([]OrderKey(nil), outer.Properties.Ordering...)},
		Details:      map[string]any{"location": subquery.Location, "strategy": "ROW_BY_ROW", "executions": executions},
		Pipeline:     outer.Pipeline,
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

func (b *InternalWhatIfBackend) hashProbeBindsOuterPrimaryKey(query *LogicalQuery, outer *PlanNode, subquery *LogicalSubquery) bool {
	if outer.Operator != PlanTableScan && outer.Operator != PlanIndexScan {
		return false
	}
	stmt, ok := simpleExistsSelect(query)
	if !ok || !isPositiveExistsConjunct(stmt.Where, subquery) || subquery.Query == nil || len(subquery.Query.Tables) != 1 {
		return false
	}
	probe, build := query.Tables[0], subquery.Query.Tables[0]
	probeInfo, buildInfo := b.tableInfoForLogical(probe), b.tableInfoForLogical(build)
	if probeInfo == nil || buildInfo == nil || !existenceCorrelationsBelongTo(subquery.CorrelationExpr, build, probe) {
		return false
	}
	_, _, unique := nestedDriverReversePredicates(subquery, probe, build, probeInfo, buildInfo)
	return unique
}

func (b *InternalWhatIfBackend) buildSemiJoinSubqueryPlan(query *LogicalQuery, outer, inner *PlanNode,
	subquery *LogicalSubquery, options OptimizeOptions) *PlanNode {
	if options.WholeQueryCost && (subquery.Type == SubqueryTypeExists || subquery.Type == SubqueryTypeNotExists) &&
		(!b.allowsExistsStrategy(query, subquery, db.SemijoinFirstMatch|db.SemijoinBuffer) || b.compositeSemiJoinInner(subquery)) {
		return nil
	}
	model := NewCostContext(b.DBCtx).Cost
	buildRows, probeRows := inner.OutputRows, outer.OutputRows
	var costRows int64
	if options.WholeQueryCost {
		buildRows, probeRows = planCostRows(inner), planCostRows(outer)
		costRows = probeRows
		// A detail-driven plan can supply an upper estimate of surviving
		// build rows. Each such witness can match at
		// most one outer row when its bindings cover the outer primary key.
		// Only the output shrinks: hash every build row and probe every
		// outer row, including misses.
		if upper, ok := inner.Details["lookup_output_upper_estimate"].(int64); ok && upper > 0 &&
			upper < probeRows && b.hashProbeBindsOuterPrimaryKey(query, outer, subquery) {
			costRows = upper
		}
	}
	buildCost := float64(buildRows) * (model.RowEvaluateCost + model.KeyCompareCost)
	probeCost := float64(probeRows) * model.KeyCompareCost
	total := outer.TotalCost + inner.TotalCost + buildCost + probeCost
	startup := inner.TotalCost + buildCost + outer.StartupCost
	strategy := "HASH_SEMI_JOIN"
	if subquery.Type == SubqueryTypeNotExists || (options.WholeQueryCost && subquery.Type == SubqueryTypeNotIn) {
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
		CostRows:     costRows,
		Details:      map[string]any{"location": subquery.Location, "strategy": strategy, "build_rows": buildRows},
		Pipeline:     outer.Pipeline,
	}
}

func (b *InternalWhatIfBackend) buildDuplicateWeedoutPlan(outer, inner *PlanNode,
	subquery *LogicalSubquery, options OptimizeOptions) *PlanNode {
	ndv, _, _ := b.subqueryOutputNDV(subquery)
	if ndv <= 0 || ndv >= float64(inner.OutputRows) {
		return nil
	}
	model := NewCostContext(b.DBCtx).Cost
	distinct := clampRows(ndv)
	details := map[string]any{"location": subquery.Location, "strategy": "DUPLICATE_WEEDOUT", "distinct_rows": distinct}
	// Classic native-plan replay calibrates the projected-value deduplication
	// as comparisons plus row evaluations. Whole-query work prices temp I/O.
	buildCost := float64(inner.OutputRows)*model.KeyCompareCost + ndv*model.RowEvaluateCost
	tempCost := buildCost + float64(outer.OutputRows)*model.KeyCompareCost
	if options.WholeQueryCost {
		// IN stores its inner projection, not the identity of an outer row.
		table := subquery.Query.Tables[subquery.OutputTableID]
		width := weedoutINWidth(b.tableInfoForLogical(table), subquery.OutputColumn)
		work := weedoutWork{probes: uint64(inner.OutputRows) + uint64(outer.OutputRows), maxKeys: distinct, keyBytes: width, heapBytes: b.weedoutHeapBytes()}
		charge := work.charge(model)
		work.record(details, charge)
		details["temp_key_column"] = subquery.OutputColumn
		tempCost = charge.upper
		work.probes = uint64(inner.OutputRows)
		buildCost = work.charge(model).upper
	}
	total := outer.TotalCost + inner.TotalCost + tempCost
	startup := inner.TotalCost + buildCost + outer.StartupCost
	return &PlanNode{
		Operator:     PlanDuplicateWeedout,
		Children:     []*PlanNode{outer, inner},
		StartupCost:  startup,
		RunCost:      math.Max(total-startup, 0),
		TotalCost:    total,
		OutputRows:   outer.OutputRows,
		RowsExamined: clampRows(float64(outer.RowsExamined) + float64(inner.RowsExamined)),
		UsedIndexes:  mergeIndexRefs(outer.UsedIndexes, inner.UsedIndexes),
		Details:      details,
		Pipeline:     false,
	}
}

func (b *InternalWhatIfBackend) buildLooseScanSubqueryPlan(outer *PlanNode,
	subquery *LogicalSubquery, design *PhysicalDesign, options OptimizeOptions) *PlanNode {
	if subquery == nil || subquery.Query == nil || subquery.OutputTableID < 0 || subquery.OutputTableID >= len(subquery.Query.Tables) || subquery.OutputColumn == "" {
		return nil
	}
	if len(subquery.Query.Tables) != 1 || subquery.Query.SetOp != nil || len(subquery.Query.Windows) > 0 || queryAggregateCount(subquery.Query) > 0 {
		return nil
	}
	if subStmt, ok := subquery.Query.Statement.(*parser.SelectStmt); ok {
		if subStmt.GroupBy != nil || subStmt.Having != nil || logicalQueryLimit(subStmt) != nil {
			return nil
		}
		// This unparameterized LooseScan cost uses table-wide OutputColumn NDV
		// without applying inner WHERE filters; reject filtered inner blocks so
		// unmodeled predicates cannot produce an artificially cheap scan.
		if options.WholeQueryCost && subStmt.Where != nil {
			return nil
		}
	}
	table := subquery.Query.Tables[subquery.OutputTableID]
	tableInfo := b.tableInfoForLogical(table)
	var selected *db.VirtualIndex
	resolved, err := resolveLogicalTableIndexes(design, table, IndexScopeJoin, options.PlanConstraints)
	if err != nil {
		return nil
	}
	for _, index := range resolved.Indexes {
		if index == nil || len(index.ColumnsL) == 0 || !strings.EqualFold(index.ColumnsL[0], subquery.OutputColumn) {
			continue
		}
		if index.PartOrder(0).Unordered {
			continue
		}
		if tableInfo != nil && !tableInfo.IndexPartCoversValue(index, 0) {
			continue
		}
		selected = index
		break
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
		Pipeline:     outer.Pipeline,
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
