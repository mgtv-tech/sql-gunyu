package cost

import "math"

const innerHashWorkWarning = "inner equijoin hash work assumes memory residency; hash coefficients, collisions and spill are not calibrated to runtime"

// buildInnerHashJoinPlan separates recommendation work from native prefix cost.
// Mixed predicates retain the legacy estimate until pre-residual match counts
// are available; output rows alone cannot price their residual comparisons.
func (b *InternalWhatIfBackend) buildInnerHashJoinPlan(probe, build *PlanNode, outputRows, costRows int64,
	predicates []LogicalJoinPredicate, options OptimizeOptions) *PlanNode {
	if !options.WholeQueryCost || len(predicates) == 0 {
		return b.buildHashJoinPlan(probe, build, outputRows, costRows, predicates)
	}
	for _, predicate := range predicates {
		if !isEquiJoinPredicate(predicate) {
			return b.buildHashJoinPlan(probe, build, outputRows, costRows, predicates)
		}
	}
	model := NewCostContext(b.DBCtx).Cost
	probeRows := float64(maxInt64(probe.OutputRows, 0))
	buildRows := float64(maxInt64(build.OutputRows, 0))
	outputRows = maxInt64(outputRows, 0)
	keyCost := float64(len(predicates)) * model.KeyCompareCost
	buildWork := buildRows * (keyCost + model.MemoryTempTableRowCost)
	probeWork := probeRows * keyCost
	matchWork := float64(outputRows) * model.RowEvaluateCost
	total := build.TotalCost + probe.TotalCost + buildWork + probeWork + matchWork
	startup := build.TotalCost + buildWork + probe.StartupCost
	return &PlanNode{
		Operator: PlanHashJoin, Children: []*PlanNode{probe, build},
		StartupCost: startup, RunCost: math.Max(total-startup, 0), TotalCost: total,
		OutputRows: outputRows, CostRows: outputRows,
		RowsExamined: clampRows(float64(probe.RowsExamined) + float64(build.RowsExamined)),
		UsedIndexes:  mergeIndexRefs(probe.UsedIndexes, build.UsedIndexes),
		Details: map[string]any{
			"predicates": joinPredicateDetails(predicates), "cost_accounting": RecommendationModelVersion,
			"build_rows": build.OutputRows, "probe_rows": probe.OutputRows,
			"build_cost": buildWork, "probe_cost": probeWork, "match_cost": matchWork,
			"storage_assumption": "in_memory_no_spill",
		},
		Pipeline: true,
	}
}
