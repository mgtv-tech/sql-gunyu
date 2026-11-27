package postgresql

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pglocale "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
)

func assertHypoPGCombinationBenefit(t *testing.T, rec analysis.Recommendation, e analysis.EvaluationReport) {
	t.Helper()
	if rec.Decision.Outcome != "ADVISE" || rec.Decision.Code != "HYPOPG_COMBINATION_BENEFIT" || len(rec.Decision.PolicyChecks) != 0 ||
		rec.Kind != "INDEX" || len(rec.Actions) != 2 || !slices.Equal(rec.Provenance.CandidateIDs, e.Scenario.CandidateIDs) ||
		!slices.Equal(rec.Provenance.EvaluationIDs, []string{e.ID}) || rec.Benefit.Status != "QUANTIFIED" || len(rec.Benefit.Assessments) != 1 {
		t.Fatalf("invalid whole-query proposal: %+v", rec)
	}
	var actions []string
	for _, action := range rec.Actions {
		actions = append(actions, action.ID)
		if action.Definition.Index == nil || action.Execution.Availability != "ADVISORY_ONLY" || action.Execution.SQL != "" {
			t.Fatalf("expected structured advisory action: %+v", action)
		}
	}
	a := rec.Benefit.Assessments[0]
	if a.EvaluationID != e.ID || a.Basis != "NATIVE_PLANNER" || a.Scope.Kind != "WHOLE_QUERY" || a.Attribution != "EXACT_ACTION_SET" ||
		!slices.Equal(actions, e.Scenario.ActionIDs) || !slices.Equal(a.ActionIDs, actions) ||
		!slices.Equal(e.Candidate.UsedActionIDs, actions) || !reflect.DeepEqual(a.Metrics, e.Comparison.Metrics) || len(a.Metrics) != 1 {
		t.Fatalf("benefit differs from the submitted and adopted action set: %+v, scenario=%+v", a, e)
	}
	m := a.Metrics[0]
	if m.Metric != "NATIVE_PLANNER_COST" || m.Unit != "POSTGRESQL_NATIVE_COST" ||
		m.Baseline == nil || *m.Baseline != e.Baseline.Plan.Summary.TotalCost ||
		m.Candidate == nil || *m.Candidate != e.Candidate.Plan.Summary.TotalCost ||
		m.AbsoluteChange == nil || *m.AbsoluteChange != *m.Candidate-*m.Baseline ||
		m.ReductionPercent == nil || *m.ReductionPercent != *e.Comparison.Cost.ModelCostReductionPercent ||
		rec.Validation.ModelComparison.Status != "PASSED" || rec.Validation.ModelComparison.Basis != "NATIVE_PLANNER" ||
		rec.Validation.ModelComparison.EvaluationID != e.ID || rec.Validation.PhysicalIndex.Status != "NOT_VALIDATED" ||
		rec.Validation.Runtime.Status != "NOT_VALIDATED" {
		t.Fatalf("proposal misstated native planner evidence or validation: %+v", rec)
	}
}

func TestHypoPGCombinationPublication(t *testing.T) {
	catalog, err := pglocale.NewCatalog()
	if err != nil {
		t.Fatal(err)
	}
	agent := &AnalysisAgent{catalog: catalog}
	for _, tc := range []struct {
		name string
		want string
		edit func(*analysis.WhatIfEvaluation)
	}{
		{name: "best_pair", want: "pair_ab"},
		{name: "native_only_pair_member", want: "pair_ab"},
		{name: "tie_has_stable_winner", want: "tie", edit: func(w *analysis.WhatIfEvaluation) {
			w.Candidates[4].Estimate.Cost = 25
		}},
		{name: "synergy_without_single_adoption", want: "pair_ab", edit: func(w *analysis.WhatIfEvaluation) {
			w.Candidates[0].Estimate.Cost, w.Candidates[1].Estimate.Cost = 100, 100
			w.Candidates[0].UsedHypotheticalSuggestionIDs, w.Candidates[1].UsedHypotheticalSuggestionIDs = nil, nil
			w.Candidates[0].UsedHypotheticalIndexes, w.Candidates[1].UsedHypotheticalIndexes = nil, nil
			w.Candidates[0].NativeAccesses, w.Candidates[1].NativeAccesses = nil, nil
		}},
		{name: "another_single_is_cheaper", edit: func(w *analysis.WhatIfEvaluation) { w.Candidates[2].Estimate.Cost = 10 }},
		{name: "single_ties_the_best_pair", edit: func(w *analysis.WhatIfEvaluation) { w.Candidates[0].Estimate.Cost = 25 }},
		{name: "one_pair_member_unused", edit: func(w *analysis.WhatIfEvaluation) {
			w.Candidates[3].UsedHypotheticalSuggestionIDs = w.Candidates[3].UsedHypotheticalSuggestionIDs[:1]
			w.Candidates[3].NativeAccesses = w.Candidates[3].NativeAccesses[:1]
			w.Candidates = w.Candidates[:4]
		}},
		{name: "no_node_attribution", edit: func(w *analysis.WhatIfEvaluation) {
			w.Candidates[3].NativeAccesses = nil
			w.Candidates = w.Candidates[:4]
		}},
		{name: "pair_failed", edit: func(w *analysis.WhatIfEvaluation) {
			w.Candidates[3].Status, w.Candidates[3].Estimate = analysis.WhatIfFailed, nil
			w.Candidates = w.Candidates[:4]
		}},
		{name: "member_failed", edit: func(w *analysis.WhatIfEvaluation) {
			w.Candidates[0].Status, w.Candidates[0].Estimate = analysis.WhatIfFailed, nil
		}},
		{name: "incomplete_identity", edit: func(w *analysis.WhatIfEvaluation) { w.StatisticsIdentity = "" }},
		{name: "budget_left_other_design_unsearched", want: "pair_ab", edit: func(w *analysis.WhatIfEvaluation) {
			w.Status = analysis.WhatIfPartial
			w.Candidates[2].Status = analysis.WhatIfNotEvaluated
			w.Candidates[2].Reason = "SEARCH_INCOMPLETE"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := makeHypoPGCombinationFacts(t)
			if tc.name == "native_only_pair_member" {
				suggestions := facts.Issues[0].Suggestions
				facts.Issues[0].Suggestions = []*analysis.Suggestion{suggestions[0], suggestions[2]}
			}
			w := facts.WhatIf
			if tc.edit != nil {
				tc.edit(w)
			}
			for i := range w.Candidates {
				c := &w.Candidates[i]
				if c.Estimate != nil {
					ratio := c.Estimate.Cost / w.Baseline.Cost
					reduction := (1 - ratio) * 100
					c.ModelCostRatio, c.ModelCostReductionPercent = &ratio, &reduction
				}
			}
			report := agent.buildReport(facts, "CONNECTED", analysis.RequestOptions{})
			wire, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			var restored analysis.AnalyzeResult
			if err := json.Unmarshal(wire, &restored); err != nil {
				t.Fatal(err)
			}
			if err := restored.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			slices.Reverse(w.Candidates)
			reversed, err := json.Marshal(agent.buildReport(facts, "CONNECTED", analysis.RequestOptions{}))
			if err != nil || string(wire) != string(reversed) {
				t.Fatalf("scenario input order changed the report: %v", err)
			}
			at := slices.IndexFunc(restored.Recommendations, func(rec analysis.Recommendation) bool {
				return rec.Benefit.Status == "QUANTIFIED"
			})
			if tc.want == "" {
				if at >= 0 {
					t.Fatalf("ineligible pair published: %+v", restored.Recommendations[at])
				}
				return
			}
			if at < 0 {
				t.Fatal("eligible pair did not produce a quantified proposal")
			}
			rec := restored.Recommendations[at]
			id := func(s string) string {
				return analysis.SemanticID("evaluation", restored.Context.Identity, s, w.AnalysisIdentity)
			}
			want := id(tc.want)
			if tc.want == "tie" {
				want = min(id("pair_ab"), id("pair_ac"))
			}
			evaluation := slices.IndexFunc(restored.Assessment.Evaluations, func(e analysis.EvaluationReport) bool { return e.ID == want })
			wantRecommendations := 2
			if tc.name == "budget_left_other_design_unsearched" {
				wantRecommendations = 1
			}
			if evaluation < 0 || len(restored.Recommendations) != wantRecommendations {
				t.Fatalf("missing selected pair or distinct alternative advisory: %+v", restored.Recommendations)
			}
			e := restored.Assessment.Evaluations[evaluation]
			assertHypoPGCombinationBenefit(t, rec, e)
			if tc.name == "best_pair" {
				for _, mutate := range []func(*analysis.EvaluationReport){
					func(e *analysis.EvaluationReport) { e.Candidate.NativeAccesses = nil },
					func(e *analysis.EvaluationReport) { e.Scenario.Changes = e.Scenario.Changes[:1] },
				} {
					bad := restored.Clone()
					i := slices.IndexFunc(bad.Assessment.Evaluations, func(ev analysis.EvaluationReport) bool { return ev.ID == e.ID })
					mutate(&bad.Assessment.Evaluations[i])
					if err := bad.ValidateReferences(); err == nil {
						t.Fatal("accepted a quantified recommendation without exact adoption or creation evidence")
					}
				}
			}
			for _, other := range restored.Recommendations {
				if other.ID == rec.ID {
					continue
				}
				if other.Benefit.Status == "QUANTIFIED" || slices.ContainsFunc(other.Actions, func(a analysis.RecommendedAction) bool {
					return slices.Contains(e.Scenario.ActionIDs, a.ID)
				}) {
					t.Fatalf("duplicate or member-level benefit: %+v", other)
				}
			}
			zh := agent.RenderResult(&restored, "zh-CN").Recommendations[at]
			if !strings.Contains(rec.Summary.Text, "planner cost") || !strings.Contains(zh.Summary.Text, "规划成本") {
				t.Fatalf("expected localized planner cost summary: en=%q zh=%q", rec.Summary.Text, zh.Summary.Text)
			}
		})
	}
}

func makeHypoPGCombinationFacts(t testing.TB) *analysis.Result {
	t.Helper()
	facts := sharedRecordedCandidateFacts(t)
	first := facts.Recording.IndexCandidates[0]
	ids := []string{first.SuggestionID, "hypopg-b", "hypopg-c"}
	names := []string{first.Design.Name, "idx_b", "idx_c"}
	for i, column := range []string{"id", "score"} {
		record := first
		record.SuggestionID = ids[i+1]
		record.Design = copyRecordedIndexDefinition(record.Design)
		record.Design.Name = names[i+1]
		record.Design.Keys[0].Column = column
		record.Target.Columns = []string{column}
		facts.Recording.IndexCandidates = append(facts.Recording.IndexCandidates, record)
		suggestion := *facts.Issues[0].Suggestions[0]
		suggestion.ID = record.SuggestionID
		facts.Issues[0].Suggestions = append(facts.Issues[0].Suggestions, &suggestion)
	}
	attempt := func(id string, cost float64, indexes ...int) analysis.CandidateCost {
		c := analysis.CandidateCost{ID: id, Status: analysis.WhatIfComplete, Estimate: &analysis.CostEstimate{Cost: cost, OutputRows: 4},
			Interpretation: analysis.CostInterpretationRelativeNativePlannerCostOnly}
		for _, i := range indexes {
			c.SuggestionIDs = append(c.SuggestionIDs, ids[i])
			c.UsedHypotheticalSuggestionIDs = append(c.UsedHypotheticalSuggestionIDs, ids[i])
			c.UsedHypotheticalIndexes = append(c.UsedHypotheticalIndexes, names[i])
			path := []string{"0/0", "0/1", "0/2"}[i]
			c.NativeAccesses = append(c.NativeAccesses, analysis.RecordedNativeAccess{SuggestionID: ids[i], Access: analysis.NativeAccess{
				PlanPath: path, NativeMethod: "Index Scan", IndexKind: "HYPOTHETICAL", IndexUsed: names[i],
				Target: analysis.SQLTarget{PlanPath: path, BindingStatus: "UNRESOLVED"}, BindingReason: "SOURCE_NOT_BOUND",
				PhysicalRelation: &analysis.RelationRef{Schema: "fixture", Relation: "users"},
			}})
		}
		return c
	}
	facts.WhatIf = &analysis.WhatIfEvaluation{
		Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery,
		Provider: analysis.CostProviderPostgreSQLNativeHypoPG,
		ModelIdentity: analysis.CostModelIdentity{Engine: analysis.EnginePostgreSQL, Provider: analysis.CostProviderPostgreSQLNativeHypoPG,
			Unit: "POSTGRESQL_NATIVE_COST", Revision: "test"},
		AnalysisIdentity: "analysis", LogicalQueryFingerprint: "query", CatalogIdentity: "catalog", StatisticsIdentity: "statistics",
		Baseline: &analysis.CostEstimate{Cost: 100, OutputRows: 5},
		Candidates: []analysis.CandidateCost{attempt("a", 60, 0), attempt("b", 70, 1), attempt("c", 75, 2),
			attempt("pair_ab", 25, 0, 1), attempt("pair_ac", 35, 0, 2)},
	}
	return facts
}

func BenchmarkHypoPGCombinationReport(b *testing.B) {
	facts := makeHypoPGCombinationFacts(b)
	for i := range facts.WhatIf.Candidates {
		candidate := &facts.WhatIf.Candidates[i]
		ratio := candidate.Estimate.Cost / facts.WhatIf.Baseline.Cost
		reduction := (1 - ratio) * 100
		candidate.ModelCostRatio, candidate.ModelCostReductionPercent = &ratio, &reduction
	}
	agent := &AnalysisAgent{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		report := agent.buildReport(facts, "CONNECTED", analysis.RequestOptions{})
		if len(report.Assessment.Evaluations) != 5 || !slices.ContainsFunc(report.Recommendations, func(rec analysis.Recommendation) bool {
			return rec.Benefit.Status == "QUANTIFIED"
		}) {
			b.Fatal("report lost the quantified pair")
		}
	}
}
