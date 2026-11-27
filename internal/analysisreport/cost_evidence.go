package analysisreport

import (
	"math"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// recordedComparisonFailure validates engine facts before exporting a comparison.
// A lower physical-design cost is meaningful only for the same logical output.
// Invalid estimates are withheld as a pair, including any supplied ratios.
func recordedComparisonFailure(evaluation *analysis.WhatIfEvaluation, candidate analysis.CandidateCost) string {
	if evaluation.Status == analysis.WhatIfNotEvaluable || candidate.Status == analysis.WhatIfNotEvaluable {
		return "MODEL_UNSUPPORTED"
	}
	baseline := evaluation.Baseline
	if baseline == nil || candidate.Estimate == nil {
		return "MODEL_ESTIMATE_MISSING"
	}
	if evaluation.Provider == analysis.CostProviderPostgreSQLNativeHypoPG && !nativeHypoPGCostSpace(evaluation) {
		return "INVALID_MODEL_COMPARISON"
	}
	for _, estimate := range []*analysis.CostEstimate{baseline, candidate.Estimate} {
		if !validRecordedEstimate(estimate) {
			return "INVALID_MODEL_ESTIMATE"
		}
	}
	for _, ratio := range []*float64{candidate.ModelCostRatio, candidate.ModelCostReductionPercent} {
		if ratio != nil && !validNumber(*ratio) {
			return "INVALID_MODEL_ESTIMATE"
		}
	}
	// HypoPG plans the same SQL under different physical designs. PostgreSQL's
	// Plan Rows is a planner estimate that may vary between those plans.
	if evaluation.Provider != analysis.CostProviderPostgreSQLNativeHypoPG && baseline.OutputRows != candidate.Estimate.OutputRows {
		return "MODEL_OUTPUT_ROWS_MISMATCH"
	}
	return ""
}

func nativeHypoPGCostSpace(evaluation *analysis.WhatIfEvaluation) bool {
	return evaluation.Provider == analysis.CostProviderPostgreSQLNativeHypoPG &&
		evaluation.Scope == analysis.CostScopeWholeQuery &&
		evaluation.ModelIdentity.Provider == evaluation.Provider &&
		evaluation.ModelIdentity.Unit == "POSTGRESQL_NATIVE_COST"
}

func validNumber(value float64) bool { return !math.IsNaN(value) && !math.IsInf(value, 0) }

func validRecordedEstimate(estimate *analysis.CostEstimate) bool {
	return estimate != nil && validNumber(estimate.Cost) && estimate.Cost >= 0 &&
		validNumber(estimate.OutputRows) && estimate.OutputRows >= 0
}
