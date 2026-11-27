package postgresql

import (
	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

func hypoPGDecisionMessage(catalog *sqli18n.Catalog, language, code string) analysis.Message {
	var message string
	switch code {
	case "SEARCH_INCOMPLETE":
		return analysisreport.Message(catalog, language, "report.hypopg.search_incomplete",
			"The HypoPG search budget was reached before this index design was evaluated.", nil)
	case "HYPOPG_EVALUATION_INTERRUPTED":
		message = "HypoPG stopped before evaluating this index design."
	case "HYPOPG_INDEX_NOT_ADOPTED":
		message = "PostgreSQL did not adopt any of this scenario's hypothetical indexes."
	case "HYPOPG_COST_REDUCED":
		message = "PostgreSQL adopted a hypothetical index and estimated a lower whole-query planner cost."
	case "HYPOPG_COST_UNCHANGED":
		message = "PostgreSQL adopted a hypothetical index, and the whole-query planner cost stayed the same."
	case "HYPOPG_COST_INCREASED":
		message = "PostgreSQL adopted a hypothetical index, and the whole-query planner cost increased."
	case "HYPOPG_RENDER_FAILED":
		message = "HypoPG could not render an index design in this scenario."
	case "HYPOPG_CREATE_INDEX_FAILED":
		message = "HypoPG could not create a hypothetical index in this scenario."
	case "HYPOPG_CANDIDATE_EXPLAIN_FAILED":
		message = "PostgreSQL did not return a usable candidate EXPLAIN for this scenario."
	case "HYPOPG_CANDIDATE_TIMEOUT_OR_CANCELLED":
		message = "The HypoPG scenario timed out or was cancelled."
	default:
		return analysisreport.Message(catalog, language, "report.not_evaluable", "The requested model comparison could not be evaluated.", nil)
	}
	return analysisreport.Message(catalog, language, "report.hypopg."+code, message, nil)
}

func setHypoPGScenarioDecision(evaluation *analysis.EvaluationReport, catalog *sqli18n.Catalog, language string) {
	code := evaluation.Decision.ReasonCode
	switch {
	case evaluation.Status == string(analysis.WhatIfFailed):
		if code == "" {
			code = "HYPOPG_SCENARIO_FAILED"
		}
	case evaluation.Status == string(analysis.WhatIfComplete) && evaluation.Comparison != nil:
		switch before, after := evaluation.Baseline.Plan.Summary.TotalCost, evaluation.Candidate.Plan.Summary.TotalCost; {
		case len(evaluation.Candidate.UsedActionIDs) == 0:
			code = "HYPOPG_INDEX_NOT_ADOPTED"
		case after < before:
			code = "HYPOPG_COST_REDUCED"
		case after > before:
			code = "HYPOPG_COST_INCREASED"
		default:
			code = "HYPOPG_COST_UNCHANGED"
		}
	default:
		return // Keep the generic projector's validation failure.
	}
	evaluation.Decision = analysisreport.Decision(evaluation.ID, "EVALUATION", "COST", evaluation.Status, code,
		hypoPGDecisionMessage(catalog, language, code))
}
