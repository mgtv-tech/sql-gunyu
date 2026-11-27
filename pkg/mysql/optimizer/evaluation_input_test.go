package optimizer

import "github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"

func evaluateIssueSuggestions(ctx *AnalyzeContext, issues []*Issue) *WhatIfEvaluation {
	return computeWhatIfEvaluation(ctx, collectEvaluationInputs(issues, nil))
}

func collectIssueCandidates(ctx *AnalyzeContext, issues []*Issue, constraints *cost.PlanConstraints) ([]globalCandidateGroup, []string, []CandidateReason) {
	return collectGlobalIndexCandidates(ctx, collectEvaluationInputs(issues, nil), constraints)
}
