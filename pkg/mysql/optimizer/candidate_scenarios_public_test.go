package optimizer

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
)

func TestPublicIndependentAndSelectedDesigns(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "mysql", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "zh-CN"} {
		for _, budget := range []int{1, 10} {
			a, b := searchDecisionCandidates()
			groups := []globalCandidateGroup{{IssueID: "IA", Candidates: []*globalIndexCandidate{a}}, {IssueID: "IB", Candidates: []*globalIndexCandidate{b}}}
			config := DefaultOptimizationConfig()
			config.MaxGlobalDesigns = budget
			ctx := &AnalyzeContext{Language: lang, Catalog: catalog, OptimizationConfig: config}
			before := &cost.QueryPlanEstimate{Valid: true, TotalCost: 1000, PlanDigest: "before"}
			search := searchBestGlobalDesign(context.Background(), &searchDecisionBackend{}, nil, cost.NewPhysicalDesign(nil), nil, groups, config, before)
			issues := []*Issue{}
			for _, c := range []*globalIndexCandidate{a, b} {
				issues = append(issues, &Issue{ID: c.IssueID, Rule: "table_index", Type: IssueFullTableScan, Database: "test", Table: "items", Columns: c.Columns, Suggestions: []*Suggestion{{ID: c.SuggestionID, Table: "items", Database: "test", IndexColumns: c.Columns, Index: &IndexSpec{Schema: "test", Table: "items", Name: c.Index.Name, Method: "BTREE", KeyParts: []IndexKeyPart{{Column: c.Columns[0]}}}, Actions: []*SugAction{{Type: SugCreateIndex}}}}})
			}
			w := buildWhatIfEvaluation(ctx, before, search.BestPlan, search.Evaluated, search.BestDesign, search.Selected, search.CandidateEvaluations, 10, false, nil, nil, nil)
			finalizeCandidateOutcome(ctx, collectEvaluationInputs(issues, nil), w, candidateOutcomeState{Groups: groups, Search: &search, Recommended: search.Selected})
			facts := &OptimizeResult{SQL: "SELECT a,b FROM test.items", Database: "test", Language: lang, Issues: issues, TablesAnalyzed: []RelationRef{{Database: "test", Table: "items"}}, WhatIf: w}
			stored, err := json.Marshal(facts)
			if err != nil {
				t.Fatal(err)
			}
			var restored OptimizeResult
			if err := json.Unmarshal(stored, &restored); err != nil {
				t.Fatal(err)
			}
			facts = &restored
			report := BuildPublicReport(facts, analysis.AnalysisContext{Language: lang}, analysis.RequestOptions{}, catalog)
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			wantEvaluations := 2
			if budget == 1 {
				wantEvaluations = 1
			}
			if len(report.Assessment.Evaluations) != wantEvaluations {
				t.Fatalf("independent evaluation was not projected: %s", raw)
			}
			found := false
			for _, c := range report.Assessment.Candidates {
				code := "SUPERSEDED"
				if budget == 1 {
					code = "SEARCH_INCOMPLETE"
				}
				if c.FinalDecision.ReasonCode == code {
					found = true
					if budget == 1 && len(c.EvaluationIDs) != 0 {
						t.Fatal("unsearched candidate linked to an unrelated evaluated design")
					}
					if lang == "zh-CN" && !strings.Contains(c.FinalDecision.Message.Text, "候选") {
						t.Fatal("Chinese decision was not localized")
					}
				}
			}
			if !found {
				t.Fatalf("public report lost superseded/incomplete decision: %s", raw)
			}
			for _, e := range report.Assessment.Evaluations {
				if e.Scenario.IndependentEvaluation && len(e.Scenario.ActionIDs) != 1 {
					t.Fatal("independent scenario has a combined action set")
				}
			}
		}
	}
}

func TestCandidateScenarioProjectionAppliesRecommendationThresholdToIntervals(t *testing.T) {
	f := selectedDesignFacts()
	f.WhatIf.Baseline = ModelPlanEstimate{
		TotalCost:       1000,
		CostLower:       900,
		CostUpper:       1000,
		HasCostInterval: true,
	}
	f.WhatIf.Candidate = ModelPlanEstimate{
		TotalCost: 500,
		CostLower: 500,
		CostUpper: 500,
	}
	f.WhatIf.CandidateOutcome.RecommendationThresholdPercent = 5.2631578947368425
	// First independent scenario: point cost 880 (13.64% point efficiency gain), but conservative
	// efficiency gain = (900/880 - 1)*100 = 2.27% > 0 and < 5.263% -> MUST report threshold crossing.
	f.WhatIf.CandidateOutcome.Candidates[0].IndependentEvaluation.Plan = &ModelPlanEstimate{
		TotalCost:       880,
		CostLower:       880,
		CostUpper:       880,
		HasCostInterval: true,
	}
	// Second independent scenario: conservative efficiency gain = (900/800 - 1)*100 = 12.50% >= 5.263% -> MUST pass.
	f.WhatIf.CandidateOutcome.Candidates[1].IndependentEvaluation.Plan = &ModelPlanEstimate{
		TotalCost:       800,
		CostLower:       800,
		CostUpper:       800,
		HasCostInterval: true,
	}

	r := BuildPublicReport(f, analysis.AnalysisContext{Mode: "CONNECTED", Language: "en"}, analysis.RequestOptions{}, nil)
	if err := r.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	var sawCrossing, sawPassing bool
	for _, e := range r.Assessment.Evaluations {
		if !e.Scenario.IndependentEvaluation || e.Candidate == nil || e.Candidate.Plan == nil {
			continue
		}
		hasNotice := false
		for _, n := range e.Limitations {
			if n.Code == costIntervalCrossesThresholdCode {
				hasNotice = true
			}
		}
		switch e.Candidate.Plan.Summary.TotalCost {
		case 880:
			sawCrossing = true
			if !hasNotice {
				t.Fatalf("independent scenario with 2.27%% conservative efficiency gain (< 5.263%%) missed %s: %+v", costIntervalCrossesThresholdCode, e.Limitations)
			}
		case 800:
			sawPassing = true
			if hasNotice {
				t.Fatalf("independent scenario with 12.50%% conservative efficiency gain (>= 5.263%%) should not report %s: %+v", costIntervalCrossesThresholdCode, e.Limitations)
			}
		}
	}
	if !sawCrossing || !sawPassing {
		t.Fatalf("missing expected independent evaluations: sawCrossing=%v sawPassing=%v", sawCrossing, sawPassing)
	}
}
