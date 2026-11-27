package postgresql

import (
	"slices"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

func publishHypoPGCombination(report *analysis.AnalyzeResult, actions map[string]analysis.ActionDefinition, catalog *sqli18n.Catalog) {
	selected := bestHypoPGCombination(report.Assessment.Evaluations)
	if selected == nil {
		return
	}

	var definitions []analysis.ActionDefinition
	for _, id := range selected.Scenario.ActionIDs {
		action := actions[id]
		if action.Index == nil || action.Index.Unique == nil || *action.Index.Unique ||
			action.Index.Primary == nil || *action.Index.Primary || action.Target.BindingStatus != "BOUND" {
			return
		}
		definitions = append(definitions, action)
	}
	var issues, rules []string
	members := selected.Scenario.CandidateIDs
	for _, candidate := range report.Assessment.Candidates {
		if slices.Contains(members, candidate.ID) {
			if candidate.Disposition != "ADVISORY_ONLY" {
				return
			}
			issues = append(issues, candidate.IssueIDs...)
			rules = append(rules, candidate.Rule)
		}
	}
	// Replace exact member advisories. Unrelated designs keep their own
	// recommendation and independent decision.
	remaining := report.Recommendations[:0]
	score := 0
	for _, rec := range report.Recommendations {
		if len(rec.Actions) == 1 && slices.Contains(selected.Scenario.ActionIDs, rec.Actions[0].ID) {
			score = max(score, rec.Priority.Score)
			continue
		}
		remaining = append(remaining, rec)
	}
	language := report.Context.Language
	title := analysisreport.Message(catalog, language, "report.hypopg.combination_title", "Review these indexes together", nil)
	summary := analysisreport.Message(catalog, language, "report.hypopg.combination_summary",
		"With both hypothetical indexes, PostgreSQL estimates a {{formatPercent .Percent}}% reduction in whole-query planner cost.",
		map[string]any{"Percent": *selected.Comparison.Cost.ModelCostReductionPercent})
	message := analysisreport.Message(catalog, language, "report.hypopg.combination_decision",
		"PostgreSQL used both hypothetical indexes, and their combined planner cost was lower than the baseline and the comparable individual designs.", nil)
	proposal := analysisreport.ScenarioIndexProposal(report, selected, definitions, issues, rules, score, title, summary, catalog)
	proposal.Decision.Code, proposal.Decision.Message = "HYPOPG_COMBINATION_BENEFIT", message
	proposal.Summary, proposal.Benefit.Summary = summary, summary
	proposal.Benefit.Limitations = []analysis.Notice{{
		ID:   analysis.SemanticID("notice", "HYPOPG_PLANNER_ESTIMATE"),
		Code: "HYPOPG_PLANNER_ESTIMATE",
		Message: analysisreport.Message(catalog, language, "report.hypopg.combination_limit",
			"Treat the comparison as a planner estimate for this SQL and review the physical indexes and runtime impact separately.", nil),
		Targets: []analysis.SQLTarget{},
	}}
	report.Recommendations = append(remaining, proposal)
	for _, issue := range report.Issues {
		if slices.Contains(issues, issue.ID) {
			issue.Advice = analysis.IssueAdvice{Status: "ADVISORY_ONLY", ReasonCode: proposal.Decision.Code, Message: &message}
		}
	}
}

func bestHypoPGCombination(evaluations []analysis.EvaluationReport) *analysis.EvaluationReport {
	var selected *analysis.EvaluationReport
	for i := range evaluations {
		e := &evaluations[i]
		if !comparableHypoPGScenario(e) || e.Scenario.IndependentEvaluation ||
			len(e.Scenario.ActionIDs) != 2 || len(e.Scenario.CandidateIDs) != 2 || len(e.Scenario.Changes) != 2 ||
			e.Decision.ReasonCode != "HYPOPG_COST_REDUCED" || e.Comparison.Cost == nil ||
			e.Comparison.Cost.ModelCostReductionPercent == nil || *e.Comparison.Cost.ModelCostReductionPercent <= 0 {
			continue
		}
		before, after := e.Baseline.Plan.Summary.TotalCost, e.Candidate.Plan.Summary.TotalCost
		if after >= before || !adoptsHypoPGPair(e) || !beatsHypoPGSingles(e, evaluations) {
			continue
		}
		if selected == nil || after < selected.Candidate.Plan.Summary.TotalCost ||
			after == selected.Candidate.Plan.Summary.TotalCost && e.ID < selected.ID {
			selected = e
		}
	}
	return selected
}

func comparableHypoPGScenario(e *analysis.EvaluationReport) bool {
	return e.Status == string(analysis.WhatIfComplete) && e.Comparable() &&
		e.Scenario.Scope == analysis.CostScopeWholeQuery && e.Baseline.Context.Provider == analysis.CostProviderPostgreSQLNativeHypoPG
}

func adoptsHypoPGPair(e *analysis.EvaluationReport) bool {
	if len(e.Candidate.UsedActionIDs) != len(e.Scenario.ActionIDs) {
		return false
	}
	for _, id := range e.Scenario.ActionIDs {
		if !slices.Contains(e.Candidate.UsedActionIDs, id) ||
			!slices.ContainsFunc(e.Candidate.NativeAccesses, func(access analysis.NativeAccess) bool {
				return access.IndexKind == "HYPOTHETICAL" && access.ActionID == id
			}) || !slices.Contains(e.Scenario.Changes, analysis.ScenarioChange{Kind: "ADD_INDEX", ActionID: id}) {
			return false
		}
	}
	return true
}

func beatsHypoPGSingles(pair *analysis.EvaluationReport, evaluations []analysis.EvaluationReport) bool {
	first, second := false, false
	for i := range evaluations {
		single := &evaluations[i]
		if !single.Scenario.IndependentEvaluation || len(single.Scenario.ActionIDs) != 1 ||
			!comparableHypoPGScenario(single) || single.Baseline.Context != pair.Baseline.Context ||
			single.Baseline.Plan.Summary.TotalCost != pair.Baseline.Plan.Summary.TotalCost {
			continue
		}
		if single.Candidate.Plan.Summary.TotalCost <= pair.Candidate.Plan.Summary.TotalCost {
			return false
		}
		first = first || single.Scenario.ActionIDs[0] == pair.Scenario.ActionIDs[0]
		second = second || single.Scenario.ActionIDs[0] == pair.Scenario.ActionIDs[1]
	}
	return first && second
}
