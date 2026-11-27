package analysisreport

import (
	"math"
	"reflect"
	"sort"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// RecordComparison freezes display metrics once from the recorded paired estimates.
// Cost percentages come from the engine comparator; reporting does not bypass its guards.
func RecordComparison(e *analysis.EvaluationReport) {
	if e.Comparison == nil || e.Comparison.Metrics != nil {
		return
	}
	cmp := e.Comparison
	cmp.Metrics = []analysis.MetricComparison{}
	cmp.PlanChanges = []analysis.PlanChange{}
	if !e.Comparable() || e.Scenario.Scope != analysis.CostScopeWholeQuery {
		return
	}
	b, c := e.Baseline.Plan, e.Candidate.Plan
	scope := analysis.BenefitScope{Kind: "WHOLE_QUERY"}
	metric, unit := "MODEL_COST", e.Baseline.Context.ModelIdentity.Unit
	if e.Baseline.Context.Provider == analysis.CostProviderPostgreSQLNativeHypoPG {
		metric = "NATIVE_PLANNER_COST"
	}
	cost := comparisonMetric(metric, unit, scope, &b.Summary.TotalCost, &c.Summary.TotalCost)
	if cost.Baseline != nil && *cost.Baseline > 0 {
		cost.ReductionPercent = nil
		cost.ReasonCode = "COMPARATOR_DID_NOT_RECORD_PERCENT"
		if cmp.Cost != nil && cmp.Cost.ModelCostReductionPercent != nil {
			cost.ReductionPercent = copyNumber(cmp.Cost.ModelCostReductionPercent)
			cost.ReasonCode = ""
		}
	}
	cmp.Metrics = append(cmp.Metrics, cost)
	// Summary rows are recorded whole-query quantities, unlike per-access rows
	// whose invocation count may be unknown. Output rows are never benefit metrics.
	if b.Summary.RowsExamined != nil || c.Summary.RowsExamined != nil {
		cmp.Metrics = append(cmp.Metrics, comparisonMetric("ESTIMATED_ROWS_EXAMINED", "ROWS", scope, b.Summary.RowsExamined, c.Summary.RowsExamined))
	}
	left, right := map[string][]analysis.EstimatedAccess{}, map[string][]analysis.EstimatedAccess{}
	for _, a := range b.Accesses {
		if a.Target.BindingStatus == "BOUND" && a.Target.ReferenceID != "" {
			left[a.Target.ReferenceID] = append(left[a.Target.ReferenceID], a)
		}
	}
	for _, a := range c.Accesses {
		if a.Target.BindingStatus == "BOUND" && a.Target.ReferenceID != "" {
			right[a.Target.ReferenceID] = append(right[a.Target.ReferenceID], a)
		}
	}
	refs := []string{}
	for ref := range left {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	for _, ref := range refs {
		if len(left[ref]) != 1 || len(right[ref]) != 1 {
			continue
		}
		before, after := left[ref][0], right[ref][0]
		if before.Target.TableID != after.Target.TableID || before.Target.QueryBlockID != after.Target.QueryBlockID {
			continue
		}
		if before.Method != "" && after.Method != "" && before.Method != after.Method {
			cmp.PlanChanges = append(cmp.PlanChanges, analysis.PlanChange{Kind: "ACCESS_METHOD", TargetReferenceID: ref, AccessMethod: &analysis.AccessMethodChange{Before: before.Method, After: after.Method}})
		}
		if !reflect.DeepEqual(sortedSet(before.UsedIndexes), sortedSet(after.UsedIndexes)) {
			cmp.PlanChanges = append(cmp.PlanChanges, analysis.PlanChange{Kind: "USED_INDEXES", TargetReferenceID: ref, UsedIndexes: &analysis.UsedIndexesChange{Before: sortedSet(before.UsedIndexes), After: sortedSet(after.UsedIndexes)}})
		}
	}
}

func comparisonMetric(name, unit string, scope analysis.BenefitScope, b, c *float64) analysis.MetricComparison {
	m := analysis.MetricComparison{Metric: name, Unit: unit, Scope: scope, Status: "UNAVAILABLE", Baseline: copyNumber(b), Candidate: copyNumber(c), ReasonCode: "MISSING_VALUE"}
	if b == nil || c == nil {
		return m
	}
	if !validQuantity(*b) || !validQuantity(*c) {
		m.Status = "NOT_COMPARABLE"
		m.ReasonCode = "INVALID_QUANTITY"
		return m
	}
	m.Status = "COMPARABLE"
	m.ReasonCode = ""
	delta := *c - *b
	m.AbsoluteChange = &delta
	if *b == 0 {
		m.ReasonCode = "ZERO_BASELINE"
		return m
	}
	percent := (*b - *c) / *b * 100
	if math.IsInf(percent, 0) || math.IsNaN(percent) {
		m.ReasonCode = "NUMERIC_GUARD"
		return m
	}
	m.ReductionPercent = &percent
	return m
}
func copyNumber(v *float64) *float64 {
	if v == nil {
		return nil
	}
	n := *v
	return &n
}
func validQuantity(v float64) bool { return v >= 0 && !math.IsNaN(v) && !math.IsInf(v, 0) }
