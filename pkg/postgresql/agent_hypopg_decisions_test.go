package postgresql

import (
	"encoding/json"
	"math"
	"slices"
	"testing"
	"unicode"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pglocale "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
)

func TestHypoPGCandidateDecisionReasons(t *testing.T) {
	catalog, err := pglocale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	agent := &AnalysisAgent{catalog: catalog}
	for _, tc := range []struct {
		name, code string
		cost       float64
		used       bool
		status     analysis.WhatIfStatus
	}{
		{"adopted", "HYPOPG_COST_REDUCED", 70, true, analysis.WhatIfComplete},
		{"not_adopted", "HYPOPG_INDEX_NOT_ADOPTED", 100, false, analysis.WhatIfComplete},
		{"unattributed_cost_drop", "HYPOPG_INDEX_NOT_ADOPTED", 70, false, analysis.WhatIfComplete},
		{"equal", "HYPOPG_COST_UNCHANGED", 100, true, analysis.WhatIfComplete},
		{"increased", "HYPOPG_COST_INCREASED", 120, true, analysis.WhatIfComplete},
		{"invalid", "INVALID_MODEL_ESTIMATE", math.NaN(), true, analysis.WhatIfComplete},
		{"create_failed", "HYPOPG_CREATE_INDEX_FAILED", 0, false, analysis.WhatIfFailed},
		{"explain_failed", "HYPOPG_CANDIDATE_EXPLAIN_FAILED", 0, false, analysis.WhatIfFailed},
		{"timeout", "HYPOPG_CANDIDATE_TIMEOUT_OR_CANCELLED", 0, false, analysis.WhatIfFailed},
		{"interrupted", "HYPOPG_EVALUATION_INTERRUPTED", 0, false, analysis.WhatIfNotEvaluated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := sharedRecordedCandidateFacts(t)
			record := facts.Recording.IndexCandidates[0]
			outcome := analysis.CandidateCost{ID: "native-scenario", SuggestionIDs: []string{record.SuggestionID}, Status: tc.status}
			if tc.status == analysis.WhatIfComplete {
				outcome.Estimate = &analysis.CostEstimate{Cost: tc.cost, OutputRows: 3}
			} else {
				outcome.Reason = tc.code
			}
			if tc.used {
				outcome.UsedHypotheticalSuggestionIDs = []string{record.SuggestionID}
				outcome.UsedHypotheticalIndexes = []string{record.Design.Name}
			}
			if tc.name == "explain_failed" || tc.name == "timeout" {
				outcome.CreatedHypotheticalSuggestionIDs = []string{record.SuggestionID}
			}
			facts.WhatIf = &analysis.WhatIfEvaluation{
				Status: analysis.WhatIfPartial, Scope: analysis.CostScopeWholeQuery,
				Provider:      analysis.CostProviderPostgreSQLNativeHypoPG,
				ModelIdentity: analysis.CostModelIdentity{Provider: analysis.CostProviderPostgreSQLNativeHypoPG, Unit: "POSTGRESQL_NATIVE_COST"},
				Baseline:      &analysis.CostEstimate{Cost: 100, OutputRows: 5},
				Candidates:    []analysis.CandidateCost{outcome},
			}
			report := agent.buildReport(facts, "CONNECTED", analysis.RequestOptions{})
			wire, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			var decoded analysis.AnalyzeResult
			if err := json.Unmarshal(wire, &decoded); err != nil {
				t.Fatal(err)
			}
			if err := decoded.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			candidate := decoded.Assessment.Candidates[0]
			checkLocalized := func(english, chinese analysis.Message) {
				t.Helper()
				hasHan := func(msg analysis.Message) bool {
					return slices.ContainsFunc([]rune(msg.Text), func(r rune) bool { return unicode.Is(unicode.Han, r) })
				}
				if english.Ref.ID != chinese.Ref.ID || english.Text == "" || hasHan(english) || !hasHan(chinese) {
					t.Fatalf("decision could not be localized after JSON: en=%+v zh=%+v", english, chinese)
				}
			}
			zh := agent.RenderResult(&decoded, "zh-CN")
			if tc.status == analysis.WhatIfNotEvaluated {
				if candidate.Disposition != "NOT_EVALUATED" || candidate.FinalDecision.ReasonCode != tc.code ||
					len(candidate.EvaluationIDs) != 0 || len(decoded.Assessment.Evaluations) != 0 {
					t.Fatalf("interrupted design was misclassified: %+v", candidate)
				}
				checkLocalized(candidate.FinalDecision.Message, zh.Assessment.Candidates[0].FinalDecision.Message)
				return
			}
			e := decoded.Assessment.Evaluations[0]
			if e.Decision.ReasonCode != tc.code || candidate.FinalDecision.ReasonCode != tc.code ||
				candidate.FinalDecision.EvaluationID != e.ID || !slices.Equal(candidate.EvaluationIDs, []string{e.ID}) ||
				!slices.Equal(e.Scenario.CandidateIDs, []string{candidate.ID}) ||
				!slices.Equal(e.Scenario.ActionIDs, []string{candidate.Actions[0].ID}) || !e.Scenario.IndependentEvaluation {
				t.Fatalf("decision or links lost: candidate=%+v evaluation=%+v", candidate, e)
			}
			if !math.IsNaN(tc.cost) {
				checkLocalized(e.Decision.Message, zh.Assessment.Evaluations[0].Decision.Message)
			}
			switch {
			case tc.status == analysis.WhatIfFailed:
				if e.Status != "FAILED" || e.Baseline == nil || e.Baseline.Plan.Summary.TotalCost != 100 || e.Candidate != nil ||
					e.Comparison != nil || len(e.Scenario.Changes) != len(outcome.CreatedHypotheticalSuggestionIDs) ||
					candidate.Disposition != "NOT_EVALUABLE" || len(decoded.Recommendations) != 0 {
					t.Fatalf("attempt failure lost baseline or claimed a candidate comparison: %+v", e)
				}
				mutated := decoded.Clone()
				mutated.Assessment.Evaluations[0].Comparison = &analysis.EvaluationComparison{Status: "COMPARABLE"}
				if err := mutated.ValidateReferences(); err == nil {
					t.Fatal("accepted a comparison on a failed scenario")
				}
			case math.IsNaN(tc.cost):
				if e.Status != "NOT_EVALUABLE" || e.Candidate != nil || e.Comparison != nil {
					t.Fatalf("invalid recorded evidence was treated as a cost decision: %+v", e)
				}
			default:
				if e.Status != "COMPLETE" || e.Comparison.Status != "COMPARABLE" ||
					e.Baseline.Plan.Summary.TotalCost != 100 || e.Candidate.Plan.Summary.TotalCost != tc.cost ||
					*e.Candidate.Plan.Summary.OutputRows != 3 || (len(e.Candidate.UsedActionIDs) == 1) != tc.used {
					t.Fatalf("complete comparison lost cost, rows or adoption: %+v", e)
				}
			}
		})
	}
}
