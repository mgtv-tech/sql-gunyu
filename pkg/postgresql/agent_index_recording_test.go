package postgresql

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisreport"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgoptimizer "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/optimizer"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	pgexplain "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

func TestRecordedCityIndex(t *testing.T) {
	table := analysisreport.UncollectedTable(analysis.EnginePostgreSQL, "fixture", "users")
	suggestion := &analysis.Suggestion{ID: "city-candidate", Type: analysis.SuggestionIndex, Summary: "Review city index", Action: &analysis.Action{Type: analysis.ActionSQL, SQL: `CREATE INDEX idx_users_city ON fixture.users(city) INCLUDE(id)`}}
	facts := &analysis.Result{Engine: analysis.EnginePostgreSQL, Language: "en", Status: analysis.AnalysisStatusPartial, Issues: []*analysis.Issue{{Rule: "PG.SEQUENTIAL_SCAN", Type: "SEQUENTIAL_SCAN", Source: analysis.IssueSourceCombined, Schema: "fixture", Table: "users", Suggestions: []*analysis.Suggestion{suggestion}}}, Recording: &analysis.Recording{Tables: []analysis.TableSnapshot{table}, IndexCandidates: []analysis.RecordedIndexCandidate{{SuggestionID: suggestion.ID, Safe: true, Target: analysis.SQLTarget{TableID: table.ID, Columns: []string{"city"}, BindingStatus: "BOUND"}, Design: analysis.IndexDefinition{Name: "idx_users_city", Method: "btree", Keys: []analysis.IndexKeyPart{{Column: "city", Direction: "ASC", NullOrdering: "NULLS LAST"}}, Include: []string{"id"}, PredicateStatus: "NONE"}}}}}
	before, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{ExecutableRewrites: true})
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Assessment.Candidates) != 1 {
		t.Fatalf("candidates=%+v", report.Assessment.Candidates)
	}
	candidate := report.Assessment.Candidates[0]
	if candidate.Kind != "INDEX" || len(candidate.Actions) != 1 || candidate.Actions[0].Kind != "INDEX" || candidate.Actions[0].Operational != nil || candidate.Actions[0].Index == nil {
		t.Fatalf("recorded index stayed unstructured: %+v", candidate)
	}
	design := candidate.Actions[0].Index
	if design.Method != "btree" || len(design.Keys) != 1 || design.Keys[0].Column != "city" || len(design.Include) != 1 || design.Include[0] != "id" || design.PredicateStatus != "NONE" {
		t.Fatalf("design=%+v", design)
	}
	if len(candidate.IssueIDs) != 1 || candidate.IssueIDs[0] != report.Issues[0].ID || len(candidate.Targets) != 1 || candidate.Targets[0].TableID != report.Tables[0].ID || candidate.Targets[0].BindingStatus != "BOUND" {
		t.Fatalf("candidate attribution=%+v", candidate)
	}
	if candidate.Disposition != "ADVISORY_ONLY" {
		t.Fatalf("design was promoted without physical/model proof: %+v", candidate)
	}
	for _, rec := range report.Recommendations {
		if rec.Kind != "INDEX" {
			t.Fatalf("recommendation kind=%s", rec.Kind)
		}
		for _, action := range rec.Actions {
			if action.Kind != "INDEX" || action.Definition.Index == nil || action.Execution.SQL != "" || action.Execution.Availability == "AVAILABLE" {
				t.Fatalf("unproved execution or missing shape=%+v", action)
			}
		}
	}
	after, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("record projection changed producer evidence")
	}
	candidate.Actions[0].Index.Keys[0].Column = "mutated"
	if facts.Recording.IndexCandidates[0].Design.Keys[0].Column != "city" {
		t.Fatal("candidate shares recorded key slice")
	}
	if strings.Contains(report.Issues[0].Description.Text, "mutated") {
		t.Fatal("unexpected aliasing")
	}
}

func TestRecordedIndexBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*analysis.Recording)
	}{
		{"unknown suggestion", func(r *analysis.Recording) { r.IndexCandidates[0].SuggestionID = "unknown" }},
		{"duplicate identity", func(r *analysis.Recording) { r.IndexCandidates = append(r.IndexCandidates, r.IndexCandidates[0]) }},
		{"unsafe design", func(r *analysis.Recording) { r.IndexCandidates[0].Safe = false }},
		{"unknown target", func(r *analysis.Recording) { r.IndexCandidates[0].Target.TableID = "unrecorded" }},
		{"foreign known target", func(r *analysis.Recording) {
			other := analysisreport.UncollectedTable(analysis.EnginePostgreSQL, "archive", "users")
			r.Tables = append(r.Tables, other)
			r.IndexCandidates[0].Target.TableID = other.ID
		}},
		{"missing keys", func(r *analysis.Recording) { r.IndexCandidates[0].Design.Keys = nil }},
		{"missing method", func(r *analysis.Recording) { r.IndexCandidates[0].Design.Method = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := sharedRecordedCandidateFacts(t)
			tc.mutate(facts.Recording)
			report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			for _, candidate := range report.Assessment.Candidates {
				if candidate.Kind == "INDEX" {
					t.Fatalf("unproven record enriched candidate: %+v", candidate)
				}
			}
			for _, recommendation := range report.Recommendations {
				for _, action := range recommendation.Actions {
					if action.Execution.SQL != "" || action.Execution.Availability == "AVAILABLE" {
						t.Fatal("unproven record released SQL")
					}
				}
			}
		})
	}
}
func TestGeneratedCityIndexRecording(t *testing.T) {
	facts := sharedRecordedCandidateFacts(t)
	if len(facts.Recording.IndexCandidates) != 1 {
		t.Fatalf("records=%+v", facts.Recording.IndexCandidates)
	}
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, candidate := range report.Assessment.Candidates {
		if candidate.Kind != "INDEX" {
			continue
		}
		count++
		if len(candidate.Actions) != 1 || candidate.Actions[0].Index == nil || len(candidate.Actions[0].Index.Keys) != 1 || candidate.Actions[0].Index.Keys[0].Column != "city" || candidate.Targets[0].TableID != report.Tables[0].ID || len(candidate.IssueIDs) != 1 {
			t.Fatalf("public city candidate=%+v", candidate)
		}
	}
	if count != 1 {
		t.Fatalf("INDEX candidates=%d", count)
	}
}
func TestUnassessableIndexRecording(t *testing.T) {
	for _, tc := range []struct {
		name     string
		overall  analysis.WhatIfStatus
		statuses []analysis.WhatIfStatus
		matching bool
		blocked  bool
	}{
		{"unknown population", analysis.WhatIfNotEvaluable, nil, false, true},
		{"matched failure", analysis.WhatIfPartial, []analysis.WhatIfStatus{analysis.WhatIfNotEvaluable}, true, true},
		{"unrelated failure", analysis.WhatIfPartial, []analysis.WhatIfStatus{analysis.WhatIfNotEvaluable}, false, false},
		{"one evaluable alternative", analysis.WhatIfPartial, []analysis.WhatIfStatus{analysis.WhatIfNotEvaluable, analysis.WhatIfComplete}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := sharedRecordedCandidateFacts(t)
			facts.WhatIf = &analysis.WhatIfEvaluation{Status: tc.overall, Baseline: &analysis.CostEstimate{Cost: 20, OutputRows: 1}}
			for i, status := range tc.statuses {
				id := "unrelated"
				if tc.matching {
					id = facts.Recording.IndexCandidates[0].SuggestionID
				}
				candidate := analysis.CandidateCost{ID: []string{"first", "second"}[i], Status: status, SuggestionIDs: []string{id}}
				if status == analysis.WhatIfComplete {
					candidate.Estimate = &analysis.CostEstimate{Cost: 10, OutputRows: 1}
				}
				facts.WhatIf.Candidates = append(facts.WhatIf.Candidates, candidate)
			}
			report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{ExecutableRewrites: true})
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if len(report.Assessment.Candidates) != 1 {
				t.Fatalf("candidates=%+v", report.Assessment.Candidates)
			}
			candidate := report.Assessment.Candidates[0]
			want := "ADVISORY_ONLY"
			count := 1
			if tc.blocked {
				want = "NOT_EVALUABLE"
				count = 0
			}
			if candidate.Kind != "INDEX" || candidate.Disposition != want || candidate.FinalDecision.Outcome != want || len(report.Recommendations) != count || report.Summary.RecommendationCount != count {
				t.Fatalf("candidate=%+v recommendations=%+v summary=%+v", candidate, report.Recommendations, report.Summary)
			}
			if len(report.Summary.CandidateDispositions) != 1 || report.Summary.CandidateDispositions[0].Disposition != want || report.Summary.CandidateDispositions[0].Count != 1 {
				t.Fatalf("counts=%+v", report.Summary.CandidateDispositions)
			}
			if tc.blocked && report.Issues[0].Advice.Status != "NOT_EVALUABLE" {
				t.Fatalf("advice=%+v", report.Issues[0].Advice)
			}
		})
	}
}

func TestInvalidEstimateCannotRestoreIndexAdvice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*analysis.WhatIfEvaluation)
	}{
		{"missing baseline", func(e *analysis.WhatIfEvaluation) { e.Baseline = nil }},
		{"missing candidate", func(e *analysis.WhatIfEvaluation) { e.Candidates[0].Estimate = nil }},
		{"negative cost", func(e *analysis.WhatIfEvaluation) { e.Candidates[0].Estimate.Cost = -1 }},
		{"changed logical rows", func(e *analysis.WhatIfEvaluation) { e.Candidates[0].Estimate.OutputRows = 2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := sharedRecordedCandidateFacts(t)
			facts.WhatIf = &analysis.WhatIfEvaluation{Status: analysis.WhatIfComplete, Baseline: &analysis.CostEstimate{Cost: 20, OutputRows: 1}, Candidates: []analysis.CandidateCost{{ID: "candidate", Status: analysis.WhatIfComplete, SuggestionIDs: []string{facts.Recording.IndexCandidates[0].SuggestionID}, Estimate: &analysis.CostEstimate{Cost: 10, OutputRows: 1}}}}
			tc.change(facts.WhatIf)
			report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{ExecutableRewrites: true})
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if len(report.Assessment.Candidates) != 1 || report.Assessment.Candidates[0].Kind != "INDEX" || report.Assessment.Candidates[0].Disposition != "NOT_EVALUABLE" || len(report.Recommendations) != 0 || report.Summary.RecommendationCount != 0 {
				t.Fatalf("invalid public comparison restored index advice: %+v", report)
			}
		})
	}
}

func TestHypoPGReportComparesDifferentNativeRowEstimates(t *testing.T) {
	facts := sharedRecordedCandidateFacts(t)
	indexName := facts.Recording.IndexCandidates[0].Design.Name
	facts.WhatIf = &analysis.WhatIfEvaluation{
		Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery,
		Provider: analysis.CostProviderPostgreSQLNativeHypoPG,
		ModelIdentity: analysis.CostModelIdentity{
			Engine: analysis.EnginePostgreSQL, Provider: analysis.CostProviderPostgreSQLNativeHypoPG, Unit: "POSTGRESQL_NATIVE_COST",
		},
		Baseline: &analysis.CostEstimate{Cost: 100, OutputRows: 5},
		Candidates: []analysis.CandidateCost{{
			ID: "candidate", Status: analysis.WhatIfComplete,
			SuggestionIDs:                 []string{facts.Recording.IndexCandidates[0].SuggestionID},
			Estimate:                      &analysis.CostEstimate{Cost: 20, OutputRows: 7},
			UsedHypotheticalIndexes:       []string{indexName},
			UsedHypotheticalSuggestionIDs: []string{facts.Recording.IndexCandidates[0].SuggestionID},
		}},
	}
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Assessment.Evaluations) != 1 {
		t.Fatalf("evaluations = %+v", report.Assessment.Evaluations)
	}
	eval := report.Assessment.Evaluations[0]
	if eval.Comparison == nil || eval.Comparison.Status != "COMPARABLE" || eval.Baseline == nil || eval.Candidate == nil {
		t.Fatalf("native comparison withheld: %+v", eval)
	}
	if *eval.Baseline.Plan.Summary.OutputRows != 5 || *eval.Candidate.Plan.Summary.OutputRows != 7 || len(report.Recommendations) != 1 {
		t.Fatalf("native row estimates or advisory recommendation lost: %+v", eval)
	}
	if len(eval.Candidate.UsedIndexes) != 1 || eval.Candidate.UsedIndexes[0] != indexName || len(eval.Baseline.UsedIndexes) != 0 {
		t.Fatalf("hypothetical adoption lost or attributed to the baseline: %+v", eval)
	}
	index := report.Assessment.Candidates[0]
	if len(eval.Scenario.CandidateIDs) != 1 || eval.Scenario.CandidateIDs[0] != index.ID ||
		len(eval.Scenario.ActionIDs) != 1 || eval.Scenario.ActionIDs[0] != index.Actions[0].ID ||
		len(index.EvaluationIDs) != 1 || index.EvaluationIDs[0] != eval.ID {
		t.Fatalf("evaluation is disconnected from the index design: scenario=%+v candidate=%+v", eval.Scenario, index)
	}
	if !slices.Equal(eval.Candidate.UsedActionIDs, eval.Scenario.ActionIDs) || len(eval.Baseline.UsedActionIDs) != 0 {
		t.Fatalf("native adoption was not linked to the submitted action: %+v", eval)
	}
}

func TestHypoPGCombinationLinksAdoptedActionAcrossSchemas(t *testing.T) {
	facts := sharedRecordedCandidateFacts(t)
	first := facts.Recording.IndexCandidates[0]
	table := analysisreport.UncollectedTable(analysis.EnginePostgreSQL, "archive", "users")
	second := first
	second.SuggestionID = "archive-design"
	second.Target.TableID = table.ID
	facts.Recording.Tables = append(facts.Recording.Tables, table)
	facts.Recording.IndexCandidates = append(facts.Recording.IndexCandidates, second)
	hypothetical := func(path string) analysis.RecordedNativeAccess {
		return analysis.RecordedNativeAccess{SuggestionID: second.SuggestionID, Access: analysis.NativeAccess{
			PlanPath: path, NativeMethod: "Index Scan", IndexUsed: "<9002>btree_users", IndexKind: "HYPOTHETICAL",
			PhysicalRelation: &analysis.RelationRef{Schema: "archive", Relation: "users"},
			Target:           analysis.SQLTarget{PlanPath: path, BindingStatus: "UNRESOLVED"},
			BindingReason:    "AMBIGUOUS_SOURCE",
		}}
	}
	facts.WhatIf = &analysis.WhatIfEvaluation{
		Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery,
		Provider:      analysis.CostProviderPostgreSQLNativeHypoPG,
		ModelIdentity: analysis.CostModelIdentity{Provider: analysis.CostProviderPostgreSQLNativeHypoPG, Unit: "POSTGRESQL_NATIVE_COST"},
		Baseline:      &analysis.CostEstimate{Cost: 100, OutputRows: 5},
		Candidates: []analysis.CandidateCost{{
			ID: "combined", Status: analysis.WhatIfComplete,
			SuggestionIDs:                 []string{first.SuggestionID, second.SuggestionID},
			Estimate:                      &analysis.CostEstimate{Cost: 20, OutputRows: 5},
			UsedHypotheticalIndexes:       []string{second.Design.Name},
			UsedHypotheticalSuggestionIDs: []string{second.SuggestionID},
			NativeAccesses:                []analysis.RecordedNativeAccess{hypothetical("0/4"), hypothetical("0/1")},
		}},
	}
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Assessment.Candidates) != 2 || len(report.Recommendations) != 1 || len(report.Assessment.Evaluations) != 1 {
		t.Fatalf("expected both designs and one existing advisory recommendation: %+v", report.Assessment)
	}
	eval := report.Assessment.Evaluations[0]
	if len(eval.Scenario.CandidateIDs) != 2 || len(eval.Scenario.ActionIDs) != 2 || len(eval.Scenario.Changes) != 2 {
		t.Fatalf("combination lost a submitted design: %+v", eval.Scenario)
	}
	for _, candidate := range report.Assessment.Candidates {
		action := candidate.Actions[0]
		isArchive := action.Target.TableID == table.ID
		if action.Index == nil || action.Index.Name != first.Design.Name ||
			!slices.Equal(candidate.EvaluationIDs, []string{eval.ID}) ||
			!slices.Contains(eval.Scenario.ActionIDs, action.ID) ||
			slices.Contains(eval.Candidate.UsedActionIDs, action.ID) != isArchive {
			t.Fatalf("submitted and adopted action identity was lost: candidate=%+v evaluation=%+v", candidate, eval)
		}
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var decoded analysis.Report
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(decoded.Assessment.Evaluations[0].Candidate.UsedActionIDs, eval.Candidate.UsedActionIDs) {
		t.Fatal("adopted action identity did not survive serialization")
	}
	accesses := decoded.Assessment.Evaluations[0].Candidate.NativeAccesses
	if len(accesses) != 2 || accesses[0].PlanPath != "0/1" || accesses[1].PlanPath != "0/4" ||
		accesses[0].ID == accesses[1].ID || accesses[0].ActionID != eval.Candidate.UsedActionIDs[0] ||
		accesses[0].ActionID != accesses[1].ActionID || accesses[0].PhysicalRelation.Schema != "archive" {
		t.Fatalf("JSON lost distinct node evidence for the adopted action: %+v", accesses)
	}
	for _, tc := range []struct {
		name   string
		change func(*analysis.EvaluationReport)
	}{
		{"unknown summary action", func(e *analysis.EvaluationReport) { e.Candidate.UsedActionIDs = []string{"outside"} }},
		{"summary missing adoption", func(e *analysis.EvaluationReport) { e.Candidate.UsedActionIDs = nil }},
		{"outside scenario", func(e *analysis.EvaluationReport) {
			for _, id := range e.Scenario.ActionIDs {
				if id != e.Candidate.UsedActionIDs[0] {
					e.Candidate.NativeAccesses[0].ActionID = id
					break
				}
			}
			e.Scenario.ActionIDs = slices.Clone(e.Candidate.UsedActionIDs)
		}},
		{"same-named index from other schema", func(e *analysis.EvaluationReport) { e.Candidate.NativeAccesses[0].PhysicalRelation.Schema = "public" }},
		{"swapped plan path", func(e *analysis.EvaluationReport) {
			e.Candidate.NativeAccesses[0].Target.PlanPath = "0/2"
			e.Candidate.NativeAccesses[0].PlanPath = "0/2"
		}},
		{"different scenario plan", func(e *analysis.EvaluationReport) {
			a := &e.Candidate.NativeAccesses[0]
			a.ID = analysis.SemanticID("native_access", "another plan", a.PlanPath)
		}},
		{"branch claimed without SQL binding", func(e *analysis.EvaluationReport) {
			e.Candidate.NativeAccesses[0].SetBranchQueryBlockID = "qb:2"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutated := decoded.Clone()
			tc.change(&mutated.Assessment.Evaluations[0])
			if err := mutated.ValidateReferences(); err == nil {
				t.Fatal("accepted inconsistent candidate plan evidence")
			}
		})
	}
}

func TestHypoPGScenarioBenefitAttribution(t *testing.T) {
	facts := sharedRecordedCandidateFacts(t)
	first := facts.Recording.IndexCandidates[0]
	second := first
	second.SuggestionID = "archive-design"
	archive := analysisreport.UncollectedTable(analysis.EnginePostgreSQL, "archive", "users")
	second.Target.TableID = archive.ID
	facts.Recording.Tables = append(facts.Recording.Tables, archive)
	facts.Recording.IndexCandidates = append(facts.Recording.IndexCandidates, second)

	makeResult := func(id string, cost float64, submitted []string, adopted *analysis.RecordedIndexCandidate) analysis.CandidateCost {
		ratio, reduction := cost/100, 100-cost
		result := analysis.CandidateCost{
			ID: id, Status: analysis.WhatIfComplete, SuggestionIDs: submitted,
			Estimate:       &analysis.CostEstimate{Cost: cost, OutputRows: 5},
			ModelCostRatio: &ratio, ModelCostReductionPercent: &reduction,
			Interpretation: analysis.CostInterpretationRelativeNativePlannerCostOnly,
		}
		if adopted != nil {
			result.UsedHypotheticalIndexes = []string{adopted.Design.Name}
			result.UsedHypotheticalSuggestionIDs = []string{adopted.SuggestionID}
		}
		return result
	}
	facts.WhatIf = &analysis.WhatIfEvaluation{
		Status: analysis.WhatIfComplete, Scope: analysis.CostScopeWholeQuery,
		Provider:      analysis.CostProviderPostgreSQLNativeHypoPG,
		ModelIdentity: analysis.CostModelIdentity{Provider: analysis.CostProviderPostgreSQLNativeHypoPG, Unit: "POSTGRESQL_NATIVE_COST"},
		Baseline:      &analysis.CostEstimate{Cost: 100, OutputRows: 5},
		Candidates: []analysis.CandidateCost{
			makeResult("first", 80, []string{first.SuggestionID}, &first),
			makeResult("second", 100, []string{second.SuggestionID}, nil),
			makeResult("combined", 40, []string{first.SuggestionID, second.SuggestionID}, &second),
		},
	}
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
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
	var firstAction, secondAction string
	for _, candidate := range decoded.Assessment.Candidates {
		if len(candidate.Actions) != 1 || len(candidate.EvaluationIDs) != 2 {
			t.Fatalf("expected an independent and a combined evaluation for each candidate: %+v", candidate)
		}
		action := candidate.Actions[0]
		switch action.Target.TableID {
		case first.Target.TableID:
			firstAction = action.ID
			if candidate.FinalDecision.ReasonCode != "HYPOPG_COST_REDUCED" ||
				candidate.FinalDecision.EvaluationID != analysisreport.WhatIfEvaluationID(decoded.Context.Identity, "first", "") {
				t.Fatalf("first decision lost its independent evidence: %+v", candidate.FinalDecision)
			}
		case second.Target.TableID:
			secondAction = action.ID
			if candidate.FinalDecision.ReasonCode != "HYPOPG_INDEX_NOT_ADOPTED" ||
				candidate.FinalDecision.EvaluationID != analysisreport.WhatIfEvaluationID(decoded.Context.Identity, "second", "") {
				t.Fatalf("combination overwrote second design's independent decision: %+v", candidate.FinalDecision)
			}
		}
	}
	if firstAction == "" || secondAction == "" || firstAction == secondAction || len(decoded.Assessment.Evaluations) != 3 {
		t.Fatalf("incomplete distinct actions or evaluations: %+v", decoded.Assessment)
	}
	seen := make(map[float64]bool)
	for _, eval := range decoded.Assessment.Evaluations {
		if eval.Baseline == nil || eval.Candidate == nil || eval.Comparison == nil || eval.Comparison.Cost == nil {
			t.Fatalf("missing comparable native evidence: %+v", eval)
		}
		cost := eval.Candidate.Plan.Summary.TotalCost
		if seen[cost] || eval.Baseline.Plan.Summary.TotalCost != 100 ||
			eval.Comparison.Cost.ModelCostReductionPercent == nil || *eval.Comparison.Cost.ModelCostReductionPercent != 100-cost {
			t.Fatalf("cost or reduction attributed to the wrong evaluation: %+v", eval)
		}
		seen[cost] = true
		var submitted, used []string
		reason := "HYPOPG_COST_REDUCED"
		switch cost {
		case 80:
			submitted, used = []string{firstAction}, []string{firstAction}
		case 100:
			submitted = []string{secondAction}
			reason = "HYPOPG_INDEX_NOT_ADOPTED"
		case 40:
			submitted, used = []string{firstAction, secondAction}, []string{secondAction}
		default:
			t.Fatalf("unexpected candidate cost %g", cost)
		}
		slices.Sort(submitted)
		if !slices.Equal(eval.Scenario.ActionIDs, submitted) || !slices.Equal(eval.Candidate.UsedActionIDs, used) ||
			eval.Scenario.IndependentEvaluation != (len(submitted) == 1) || eval.Decision.ReasonCode != reason {
			t.Fatalf("cost %g lost the exact submitted or adopted action set: %+v", cost, eval)
		}
	}
	if len(decoded.Recommendations) != 1 || len(decoded.Recommendations[0].Benefit.Assessments) != 0 {
		t.Fatalf("combined planner cost leaked into advisory recommendation benefit: %+v", decoded.Recommendations)
	}
}

func TestHypoPGNativeOnlyCandidatesPreserveKeyOrder(t *testing.T) {
	statement, bound, relations := sharedMigrationCatalog(t, `SELECT id FROM fixture.users WHERE city='North' AND id=42`)
	groups := pgoptimizer.GenerateStatementIndexAlternatives(statement, bound, relations)
	records := recordPostgreSQLIndexCandidates(groups)
	if len(records) != 2 {
		t.Fatalf("expected two key orders: %+v", records)
	}
	facts := &analysis.Result{
		Engine: analysis.EnginePostgreSQL, Language: "en",
		Recording: &analysis.Recording{Tables: buildPostgreSQLTableSnapshots(bound, relations), IndexCandidates: records},
		WhatIf: &analysis.WhatIfEvaluation{
			Provider: analysis.CostProviderPostgreSQLNativeHypoPG, Scope: analysis.CostScopeWholeQuery, Status: analysis.WhatIfComplete,
			Baseline: &analysis.CostEstimate{Cost: 100, OutputRows: 1},
		},
	}
	for _, record := range records {
		facts.WhatIf.Candidates = append(facts.WhatIf.Candidates, analysis.CandidateCost{
			ID: record.SuggestionID, SuggestionIDs: []string{record.SuggestionID},
			Status: analysis.WhatIfComplete, Estimate: &analysis.CostEstimate{Cost: 100, OutputRows: 1},
		})
	}
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Issues) != 0 || len(report.Recommendations) != 0 || len(report.Assessment.Candidates) != 2 {
		t.Fatalf("same-table layouts did not stay distinct and independent of issues: %+v", report)
	}
	for i, candidate := range report.Assessment.Candidates {
		if len(candidate.Actions) != 1 || candidate.Actions[0].Index == nil || len(candidate.Actions[0].Index.Keys) != 2 ||
			len(candidate.EvaluationIDs) != 1 || len(candidate.IssueIDs) != 0 {
			t.Fatalf("layout lost its keys or independent evaluation: %+v", candidate)
		}
		if i == 1 {
			first := report.Assessment.Candidates[0]
			if candidate.ID == first.ID || candidate.Actions[0].ID == first.Actions[0].ID ||
				candidate.Actions[0].Index.Keys[0].Column == first.Actions[0].Index.Keys[0].Column {
				t.Fatalf("index permutations collapsed: %+v vs %+v", first, candidate)
			}
		}
	}
}

func TestHypoPGUnsearchedDesignKeepsCandidateWithoutEvaluation(t *testing.T) {
	facts := sharedRecordedCandidateFacts(t)
	record := facts.Recording.IndexCandidates[0]
	facts.WhatIf = &analysis.WhatIfEvaluation{
		Provider: analysis.CostProviderPostgreSQLNativeHypoPG, Scope: analysis.CostScopeWholeQuery,
		Status: analysis.WhatIfPartial,
		Candidates: []analysis.CandidateCost{{
			ID: "unsearched", SuggestionIDs: []string{record.SuggestionID},
			Status: analysis.WhatIfNotEvaluated, Reason: string(analysis.DiagnosticSearchIncomplete),
		}},
	}
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Assessment.Candidates) != 1 || len(report.Assessment.Evaluations) != 0 || len(report.Recommendations) != 0 || len(report.Issues) != 1 {
		t.Fatalf("budget produced an evaluation or a recommendation: %+v", report)
	}
	candidate := report.Assessment.Candidates[0]
	advice := report.Issues[0].Advice
	if candidate.Disposition != "NOT_EVALUATED" || candidate.FinalDecision.ReasonCode != "SEARCH_INCOMPLETE" ||
		len(candidate.Actions) != 1 || candidate.Actions[0].Index == nil || len(candidate.EvaluationIDs) != 0 ||
		advice.Status != "NOT_EVALUATED" || advice.ReasonCode != candidate.FinalDecision.ReasonCode {
		t.Fatalf("budget reason or structured design was lost: candidate=%+v advice=%+v", candidate, advice)
	}
}

func TestRecordedIndexKeyProperties(t *testing.T) {
	statement, bound, relations := sharedMigrationCatalog(t, `SELECT id FROM fixture.users ORDER BY city DESC NULLS FIRST`)
	groups := pgoptimizer.GenerateStatementIndexCandidates(statement, bound, relations)
	if len(groups) != 1 || len(groups[0].Candidates) != 1 {
		t.Fatalf("ordered candidate=%+v", groups)
	}
	facts := sharedRecordedCandidateFacts(t)
	facts.Issues[0].Suggestions = []*analysis.Suggestion{groups[0].Candidates[0].Suggestion}
	facts.Recording.IndexCandidates = recordPostgreSQLIndexCandidates(groups)
	report := (&AnalysisAgent{}).buildReport(facts, "CONNECTED", analysis.RequestOptions{})
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Assessment.Candidates) != 1 || len(report.Assessment.Candidates[0].Actions) != 1 {
		t.Fatalf("public candidate=%+v", report.Assessment.Candidates)
	}
	definition := report.Assessment.Candidates[0].Actions[0].Index
	if definition == nil || definition.Method != "btree" || len(definition.Keys) != 1 || definition.Keys[0].Column != "city" || definition.Keys[0].Direction != "DESC" || definition.Keys[0].NullOrdering != "NULLS FIRST" || definition.Keys[0].PrefixLength != nil || len(definition.Include) != 1 || definition.Include[0] != "id" {
		t.Fatalf("PG ordered key properties lost or MySQL prefix invented=%+v", definition)
	}
}

func sharedRecordedCandidateFacts(t testing.TB) *analysis.Result {
	t.Helper()
	statement, bound, relations := sharedMigrationCatalog(t, `SELECT * FROM fixture.users WHERE city='North'`)
	groups := pgoptimizer.GenerateStatementIndexCandidates(statement, bound, relations)
	if len(groups) != 1 || len(groups[0].Candidates) != 1 {
		t.Fatalf("groups=%+v", groups)
	}
	return &analysis.Result{Engine: analysis.EnginePostgreSQL, Language: "en", Status: analysis.AnalysisStatusPartial, Issues: []*analysis.Issue{{Rule: "PG.SEQUENTIAL_SCAN", Type: "SEQUENTIAL_SCAN", Source: analysis.IssueSourceCombined, Schema: "fixture", Table: "users", Suggestions: []*analysis.Suggestion{groups[0].Candidates[0].Suggestion}}}, Recording: &analysis.Recording{Tables: buildPostgreSQLTableSnapshots(bound, relations), IndexCandidates: recordPostgreSQLIndexCandidates(groups)}}
}

func TestCityCandidateAttribution(t *testing.T) {
	for _, tc := range []struct {
		id       string
		existing bool
		rows     float64
	}{{"matrix.candidate.city_attribution", false, 100000}, {"matrix.candidate.unknown_rows", false, -1}, {"statistics.sampled.existing_index", true, 100000}} {
		t.Run(tc.id, func(t *testing.T) {
			statement, bound, relations := sharedMigrationCatalog(t, `SELECT * FROM fixture.users WHERE city='North'`)
			relations[0].Tuples = tc.rows
			if tc.existing {
				relations[0].Indexes = append(relations[0].Indexes, pgdb.Index{Name: "idx_city", AccessMethod: "btree", Valid: true, Ready: true, Live: true, KeyColumns: []string{"city"}})
			}
			groups := pgoptimizer.GenerateStatementIndexCandidates(statement, bound, relations)
			if tc.existing {
				if len(groups) != 0 {
					t.Fatalf("existing key produced duplicate: %+v", groups)
				}
				return
			}
			if len(groups) != 1 || len(groups[0].Candidates) != 1 {
				t.Fatalf("candidates=%+v", groups)
			}
			candidate := groups[0].Candidates[0]
			if groups[0].Relation.OID != 10 || candidate.Design.Schema != "fixture" || candidate.Design.Table != "users" || len(candidate.Design.Keys) != 1 || candidate.Design.Keys[0].Name != "city" || candidate.Design.AccessMethod != pgoptimizer.AccessMethodBTree || !candidate.Safe {
				t.Fatalf("wrong city target/design=%+v", candidate)
			}
			plan := &pgexplain.NativePlan{Root: &pgexplain.PlanNode{NodeType: "Seq Scan", RelationOID: 10, Schema: "fixture", Relation: "users", PlanRows: 100}}
			issues := []*analysis.Issue{{Rule: "PG.SEQUENTIAL_SCAN", Schema: "fixture", Table: "users"}}
			var warnings []analysis.Diagnostic
			attached := attachIndexRecommendations(issues, &warnings, plan, groups, nil, nil, "en")
			if len(attached) != 1 || attached[0].Rule != "PG.SEQUENTIAL_SCAN" || len(attached[0].Suggestions) != 1 || attached[0].Suggestions[0].ID != candidate.Suggestion.ID || len(warnings) != 0 {
				t.Fatalf("candidate lost scan attribution: %+v warnings=%+v", attached, warnings)
			}
		})
	}
}
