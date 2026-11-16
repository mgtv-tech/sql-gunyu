package postgresql

import (
	"encoding/json"
	"slices"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/internal/analysisreport"
	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	pgoptimizer "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/optimizer"
)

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
	facts.TablesAnalyzed = append(facts.TablesAnalyzed, analysis.RelationRef{Schema: "archive", Relation: "users"})
	facts.Recording.IndexCandidates = append(facts.Recording.IndexCandidates, second)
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
	decoded.Assessment.Evaluations[0].Candidate.UsedActionIDs = []string{"action-from-another-scenario"}
	if err := decoded.ValidateReferences(); err == nil {
		t.Fatal("accepted an adopted action outside the submitted scenario")
	}
}

func sharedRecordedCandidateFacts(t *testing.T) *analysis.Result {
	t.Helper()
	relation := &pgdb.Relation{OID: 42, Schema: "fixture", Name: "users"}
	candidates := pgoptimizer.GenerateIndexCandidates(pgoptimizer.RecommendationInput{
		Table:           pgoptimizer.TableModel{Schema: relation.Schema, Name: relation.Name, Columns: []pgoptimizer.ColumnModel{{Name: "city"}}},
		EqualityColumns: []string{"city"},
	})
	if len(candidates) != 1 {
		t.Fatalf("candidates = %+v", candidates)
	}
	return &analysis.Result{
		Engine: analysis.EnginePostgreSQL, Language: "en", Status: analysis.AnalysisStatusComplete,
		TablesAnalyzed: []analysis.RelationRef{{Schema: relation.Schema, Relation: relation.Name}},
		Issues: []*analysis.Issue{{
			Rule: "PG.SEQUENTIAL_SCAN", Type: "SEQUENTIAL_SCAN", Source: analysis.IssueSourceCombined,
			Schema: relation.Schema, Table: relation.Name, Suggestions: []*analysis.Suggestion{candidates[0].Suggestion},
		}},
		Recording: &analysis.Recording{IndexCandidates: recordPostgreSQLIndexCandidates([]pgoptimizer.RelationCandidates{
			{Relation: relation, Candidates: candidates},
		})},
	}
}
