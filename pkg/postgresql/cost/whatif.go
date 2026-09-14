package cost

import (
	"fmt"
	"math"
	"sort"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pginternal "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/internal"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgexplain "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
	pgprofile "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/profile"
)

const (
	internalUnit          = "INTERNAL_COST_UNIT"
	defaultMaxCandidates  = 8
	absoluteMaxCandidates = 32
)

// InternalRequest is one connected-without-HypoPG whole-query evaluation.
// Baseline and candidates share every field in Identity and Settings.
type InternalRequest struct {
	Profile       string
	ServerVersion string
	Identity      pgdb.PlanningIdentity
	Settings      pginternal.Settings
	Plan          *pgexplain.NativePlan
	Relations     []*pgdb.Relation
	Candidates    []pgoptimizer.RelationCandidates
	MaxCandidates int
}

type candidateInput struct {
	relation  *pgdb.Relation
	candidate pgoptimizer.IndexCandidate
}

// ComparePlanningIdentities rejects comparisons across any planning or
// catalog/statistics identity component.
func ComparePlanningIdentities(left, right pgdb.PlanningIdentity) error {
	return pgdb.ComparePlanningIdentities(left, right)
}

// EvaluateInternal evaluates baseline and candidates in one PostgreSQL
// internal whole-query cost space.
func EvaluateInternal(request InternalRequest) *analysis.WhatIfEvaluation {
	result := &analysis.WhatIfEvaluation{
		Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery,
		Provider:      analysis.CostProviderPostgreSQLInternal,
		ModelIdentity: publicIdentity(request),
		Warnings: []analysis.Diagnostic{{
			Code: analysis.DiagnosticCostEstimateOnly, Stage: analysis.StageCost, Feature: "internal_cost",
			Message: "PostgreSQL internal costs compare modeled alternatives only; they are not execution time or native planner costs.",
		}},
	}
	if _, err := pginternal.ProfileFor(request.Profile); err != nil {
		return notEvaluableResult(result, analysis.DiagnosticNotEvaluablePlan, "profile", err.Error())
	}
	if request.Identity.Profile != request.Profile {
		return notEvaluableResult(result, analysis.DiagnosticPlanningContextMismatch, "profile", "PostgreSQL cost profile and planning identity differ")
	}
	if request.Plan == nil || request.Plan.Root == nil {
		return notEvaluableResult(result, analysis.DiagnosticNotEvaluablePlan, "plan", "PostgreSQL native plan is unavailable for internal structure alignment")
	}

	model := newPlanModel(request)
	baseline := model.estimate(request.Plan.Root, nil)
	if baseline.Status != pginternal.StatusEvaluable {
		return notEvaluableEstimate(result, baseline)
	}
	result.Baseline = publicEstimate(baseline)
	result.Confidence = baseline.Confidence

	candidates := flattenCandidates(request.Candidates)
	maxCandidates := request.MaxCandidates
	if maxCandidates <= 0 {
		maxCandidates = defaultMaxCandidates
	}
	if maxCandidates > absoluteMaxCandidates {
		maxCandidates = absoluteMaxCandidates
	}
	if len(candidates) > maxCandidates {
		candidates = candidates[:maxCandidates]
		result.Status = analysis.WhatIfPartial
		result.Warnings = append(result.Warnings, analysis.Diagnostic{
			Code: analysis.DiagnosticCostEstimateOnly, Stage: analysis.StageCost, Feature: "candidate_limit",
			Message: fmt.Sprintf("Candidate evaluation was deterministically limited to %d designs.", maxCandidates),
		})
	}
	for _, item := range candidates {
		candidateResult := evaluateCandidate(model, request.Plan.Root, baseline, item)
		if candidateResult.Status != analysis.WhatIfComplete {
			result.Status = analysis.WhatIfPartial
		}
		result.Candidates = append(result.Candidates, candidateResult)
	}
	sort.SliceStable(result.Candidates, func(i, j int) bool {
		left, right := result.Candidates[i], result.Candidates[j]
		if left.Estimate != nil && right.Estimate != nil && left.Estimate.Cost != right.Estimate.Cost {
			return left.Estimate.Cost < right.Estimate.Cost
		}
		if (left.Estimate != nil) != (right.Estimate != nil) {
			return left.Estimate != nil
		}
		return left.ID < right.ID
	})
	if len(result.Candidates) == 0 {
		return notEvaluableResult(result, analysis.DiagnosticNotEvaluablePlan, "candidate", "no PostgreSQL index candidate was available for whole-query comparison")
	}
	for _, candidate := range result.Candidates {
		if candidate.Estimate == nil || candidate.Status != analysis.WhatIfComplete {
			continue
		}
		result.Confidence = lowerPublicConfidence(result.Confidence, candidate.Estimate.Confidence)
		if candidate.Estimate.Cost < baseline.TotalCost {
			result.CostRatio = candidate.CostRatio
			result.CostReductionPercent = candidate.CostReductionPercent
			result.SelectedSuggestions = append([]string(nil), candidate.SuggestionIDs...)
			break
		}
	}
	return result
}

func evaluateCandidate(model *planModel, root *pgexplain.PlanNode, baseline pginternal.Estimate, item candidateInput) analysis.CandidateCost {
	candidate := item.candidate
	result := analysis.CandidateCost{ID: candidate.Design.Name, Status: analysis.WhatIfNotEvaluable, Reason: candidate.Reason}
	if candidate.Suggestion != nil {
		result.SuggestionIDs = []string{candidate.Suggestion.ID}
	}
	if rendered, err := pgoptimizer.RenderCreateIndex(candidate.Design); err == nil {
		result.Design = rendered
	} else if result.Reason == "" {
		result.Reason = err.Error()
	}
	if !candidate.Safe || result.Design == "" || item.relation == nil {
		if result.Reason == "" {
			result.Reason = "candidate is not proven safe and executable"
		}
		return result
	}
	estimate := model.estimate(root, &candidateReplacement{relation: item.relation, design: candidate.Design})
	if estimate.Status != pginternal.StatusEvaluable {
		result.Reason = estimate.Reason
		return result
	}
	ratio, reduction, ok := costRatio(baseline.TotalCost, estimate.TotalCost)
	if !ok {
		result.Reason = "baseline/candidate costs cannot be compared safely"
		return result
	}
	result.Estimate = publicEstimate(estimate)
	result.CostRatio = ratio
	result.CostReductionPercent = reduction
	result.Status = analysis.WhatIfComplete
	result.Reason = ""
	return result
}

func flattenCandidates(groups []pgoptimizer.RelationCandidates) []candidateInput {
	result := make([]candidateInput, 0)
	for _, group := range groups {
		for _, candidate := range group.Candidates {
			result = append(result, candidateInput{relation: group.Relation, candidate: candidate})
		}
	}
	sort.SliceStable(result, func(i, j int) bool {
		left := result[i].candidate.Design.Name
		right := result[j].candidate.Design.Name
		if left != right {
			return left < right
		}
		leftOID, rightOID := uint32(0), uint32(0)
		if result[i].relation != nil {
			leftOID = result[i].relation.OID
		}
		if result[j].relation != nil {
			rightOID = result[j].relation.OID
		}
		return leftOID < rightOID
	})
	return result
}

func publicIdentity(request InternalRequest) analysis.CostModelIdentity {
	return analysis.CostModelIdentity{
		Engine: analysis.EnginePostgreSQL, Provider: analysis.CostProviderPostgreSQLInternal,
		Profile: request.Profile, ServerVersion: request.ServerVersion, Revision: pgprofile.CostModelRevision,
		DatabaseOID: request.Identity.DatabaseOID, EffectiveRoleOID: request.Identity.EffectiveRoleOID,
		SearchPathDigest: request.Identity.SearchPathDigest, RLSContextDigest: request.Identity.RLSContextDigest,
		PlannerSettingsDigest:   request.Identity.PlannerSettingsDigest,
		CatalogStatisticsDigest: request.Identity.SnapshotDigest, Unit: internalUnit,
	}
}

func publicEstimate(estimate pginternal.Estimate) *analysis.CostEstimate {
	reason := ""
	if estimate.Confidence == analysis.ConfidenceLow {
		reason = estimate.Reason
	}
	return &analysis.CostEstimate{Cost: estimate.TotalCost, OutputRows: estimate.Rows, Confidence: estimate.Confidence, Reason: reason}
}

func notEvaluableEstimate(result *analysis.WhatIfEvaluation, estimate pginternal.Estimate) *analysis.WhatIfEvaluation {
	code := analysis.DiagnosticNotEvaluablePlan
	if estimate.Status == pginternal.StatusNotEvaluableStats {
		code = analysis.DiagnosticNotEvaluableStats
	} else if estimate.Status == pginternal.StatusNotEvaluableOverflow {
		code = analysis.DiagnosticNotEvaluableOverflow
	}
	return notEvaluableResult(result, code, string(estimate.Path), estimate.Reason)
}

func notEvaluableResult(result *analysis.WhatIfEvaluation, code analysis.DiagnosticCode, feature, message string) *analysis.WhatIfEvaluation {
	result.Status = analysis.WhatIfNotEvaluable
	result.Baseline = nil
	result.Candidates = nil
	result.Confidence = analysis.ConfidenceLow
	result.Unsupported = append(result.Unsupported, analysis.Diagnostic{Code: code, Stage: analysis.StageCost, Feature: feature, Message: message})
	return result
}

func costRatio(baseline, candidate float64) (float64, float64, bool) {
	if baseline <= 0 || candidate < 0 || math.IsNaN(baseline) || math.IsNaN(candidate) || math.IsInf(baseline, 0) || math.IsInf(candidate, 0) {
		return 0, 0, false
	}
	ratio := candidate / baseline
	reduction := (1 - ratio) * 100
	if math.IsNaN(ratio) || math.IsInf(ratio, 0) || math.IsNaN(reduction) || math.IsInf(reduction, 0) {
		return 0, 0, false
	}
	return ratio, reduction, true
}

func lowerPublicConfidence(left, right analysis.Confidence) analysis.Confidence {
	if left == analysis.ConfidenceLow || right == analysis.ConfidenceLow {
		return analysis.ConfidenceLow
	}
	if left == analysis.ConfidenceMedium || right == analysis.ConfidenceMedium {
		return analysis.ConfidenceMedium
	}
	return analysis.ConfidenceHigh
}
