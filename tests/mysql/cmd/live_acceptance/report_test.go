package main

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"testing"
)

func TestPhysicalDesignEvaluationRequiresUniqueScenario(t *testing.T) {
	report := &analysis.AnalyzeResult{Assessment: analysis.AssessmentReport{Evaluations: []analysis.EvaluationReport{
		{Kind: "REWRITE", ID: "rewrite"}, {Kind: "PHYSICAL_DESIGN", ID: "design", Decision: analysis.DecisionRecord{ReasonCode: "EVALUATED_IMPROVED"}},
	}}}
	if got := physicalDesignEvaluation(report); got == nil || got.ID != "design" || got.Decision.ReasonCode != "EVALUATED_IMPROVED" {
		t.Fatal("physical design evidence lost")
	}
	report.Assessment.Evaluations = append(report.Assessment.Evaluations, analysis.EvaluationReport{Kind: "PHYSICAL_DESIGN", ID: "other"})
	if physicalDesignEvaluation(report) != nil || physicalDesignEvaluation(nil) != nil {
		t.Fatal("ambiguous or absent evidence was accepted")
	}
	report.Recommendations = []analysis.Recommendation{{Validation: analysis.RecommendationValidation{ModelComparison: analysis.ValidationRecord{EvaluationID: "design"}}}}
	if got := physicalDesignEvaluation(report); got == nil || got.ID != "design" {
		t.Fatal("selected scenario was not resolved by evidence identity")
	}
}

func TestIndexExecutionRequiresApprovedPublicRecommendation(t *testing.T) {
	report := &analysis.AnalyzeResult{Assessment: analysis.AssessmentReport{Candidates: []analysis.CandidateReport{{Kind: "INDEX"}}}}
	if recommendedIndexSQL(report) != "" {
		t.Fatal("a generated candidate is not execution authority")
	}
	action := analysis.RecommendedAction{Kind: "INDEX", Definition: analysis.ActionPayload{Index: &analysis.IndexDefinition{}}, Execution: analysis.ActionExecution{Availability: "ADVISORY_ONLY", SQL: "CREATE INDEX example ON example_table(id)"}}
	report.Recommendations = []analysis.Recommendation{{Actions: []analysis.RecommendedAction{action}}}
	if recommendedIndexSQL(report) != "" {
		t.Fatal("advisory SQL is not executable")
	}
	report.Recommendations[0].Actions[0].Execution.Availability = "AVAILABLE"
	if recommendedIndexSQL(report) != action.Execution.SQL {
		t.Fatal("approved executable index action was lost")
	}
	report.Recommendations[0].Actions = append(report.Recommendations[0].Actions, report.Recommendations[0].Actions[0])
	if recommendedIndexSQL(report) != "" {
		t.Fatal("legacy single-index runner must not execute half a composite design")
	}
}
