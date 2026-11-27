package optimizer

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
)

func compatibilityFacts() *OptimizeResult {
	return &OptimizeResult{
		SQL: "SELECT item_id FROM fixture.items WHERE category_id = 1", Database: "fixture", Language: "en", Status: AnalysisStatusComplete,
		TablesAnalyzed: []RelationRef{{Database: "fixture", Table: "items"}},
		Issues: []*Issue{{Rule: "table_index", Type: IssueJoinNoIndex, Severity: analysis.SeverityWarning, Database: "fixture", Table: "items", Suggestions: []*Suggestion{{
			ID: "index-category", Priority: 5, MessageRef: &MessageRef{ID: "fixture.index", Default: "Index category"},
			Index:   &IndexSpec{Schema: "fixture", Table: "items", Name: "idx_category", Method: "BTREE", KeyParts: []IndexKeyPart{{Column: "category_id"}}},
			Actions: []*SugAction{{Type: SugCreateIndex, SQL: "CREATE INDEX idx_category ON fixture.items(category_id)"}},
		}}}},
		WhatIf: &WhatIfEvaluation{Status: StatusEvaluatedImproved, Model: CostModelIdentity{Name: "internal", Version: "1", Unit: "INTERNAL_COST_UNIT"}, Scope: ScopeWholeQuery,
			Baseline: ModelPlanEstimate{TotalCost: 100}, Candidate: ModelPlanEstimate{TotalCost: 50}, Change: PredictedChange{CostRatio: .5, CostReductionPercent: 50}, SelectedSuggestions: []string{"index-category"}},
	}
}

func TestCompatibilitySelectedCandidatePublishesProposal(t *testing.T) {
	facts := compatibilityFacts()
	report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if len(report.Recommendations) != 1 {
		t.Fatalf("recommendations=%d, want 1", len(report.Recommendations))
	}
	if report.Issues[0].Advice.Status == "NOT_EVALUATED" {
		t.Fatal("selected suggestion lost its advice status")
	}
	rec := report.Recommendations[0]
	if len(rec.Provenance.CandidateIDs) != 1 || rec.Actions[0].Execution.SQL != "" {
		t.Fatal("proposal must retain provenance without promoting legacy SQL")
	}
	if report.Summary.RecommendationCount != 1 {
		t.Fatal("summary lost the proposal")
	}
}

func TestCompatibilityEvaluationDoesNotInventAccessOutputRows(t *testing.T) {
	facts := compatibilityFacts()
	facts.WhatIf.Baseline.Accesses = []ModelAccessSnapshot{{RowsExamined: 100}}
	report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	evaluation := report.Assessment.Evaluations[0]
	if evaluation.Status != "PARTIAL" || evaluation.Decision.ReasonCode != string(StatusEvaluatedImproved) {
		t.Fatal("public evaluation must preserve its private reason without claiming complete evidence")
	}
	found := false
	for _, n := range evaluation.Limitations {
		found = found || n.Code == "SCENARIO_ACTIONS_NOT_RECORDED"
	}
	if !found {
		t.Fatal("missing action-set attribution must remain explicit")
	}
	access := evaluation.Baseline.Plan.Accesses[0]
	if access.RowsExamined == nil || *access.RowsExamined != 100 || access.OutputRows != nil {
		t.Fatal("rows examined must not be substituted for unknown output rows")
	}
}

func TestCompatibilityRejectedCandidateIsNotAdvice(t *testing.T) {
	facts := compatibilityFacts()
	facts.WhatIf.SelectedSuggestions = nil
	facts.WhatIf.RejectedSuggestions = []WhatIfSuggestionRejection{{SuggestionID: "index-category", Code: WhatIfRejectionBaselineCostNotImproved}}
	report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
	if got := report.Assessment.Candidates[0].Disposition; got != "REJECTED" {
		t.Fatalf("disposition=%s", got)
	}
	if len(report.Recommendations) != 0 || report.Issues[0].Advice.Status != "NO_RECOMMENDATION" {
		t.Fatal("rejected candidate must retain its issue but not advice")
	}
}

func TestCompatibilityUnavailableEvaluationRetainsIssue(t *testing.T) {
	for _, status := range []WhatIfStatus{StatusNotEvaluableStats, StatusNotEvaluableUnsupported, StatusNotEvaluable} {
		t.Run(string(status), func(t *testing.T) {
			facts := compatibilityFacts()
			facts.WhatIf.Status = status
			facts.WhatIf.SelectedSuggestions = nil
			report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, nil)
			if err := report.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if len(report.Issues) != 1 || len(report.Recommendations) != 0 || report.Assessment.Candidates[0].Disposition != "NOT_EVALUABLE" {
				t.Fatal("unavailable evaluation was promoted or lost")
			}
			if report.Assessment.Evaluations[0].Baseline != nil {
				t.Fatal("unavailable evaluation exposed zero estimates")
			}
			if len(report.Summary.CandidateDispositions) != 1 || report.Summary.CandidateDispositions[0].Disposition != "NOT_EVALUABLE" {
				t.Fatal("summary disagrees with recorded decisions")
			}
		})
	}
	facts := compatibilityFacts()
	facts.WhatIf = nil
	report := BuildPublicReport(facts, analysis.AnalysisContext{}, analysis.RequestOptions{}, nil)
	if report.Assessment.Candidates[0].Disposition != "NOT_EVALUATED" || len(report.Recommendations) != 0 {
		t.Fatal("disabled evaluation was promoted")
	}
}

func TestCompatibilityIndexDefinitionRetainsKeyProperties(t *testing.T) {
	spec := &IndexSpec{Table: "items", Name: "idx", KeyParts: []IndexKeyPart{{Column: "label", PrefixLength: 12, Descending: true}}}
	definition := publicIndexDefinition(spec, analysis.SQLTarget{})
	key := definition.Keys[0]
	if key.Direction != "DESC" || key.PrefixLength == nil || *key.PrefixLength != 12 {
		t.Fatalf("lost key properties: %#v", key)
	}
}

func TestCompatibilityEvaluationKeepsLocalizedFailureEvidence(t *testing.T) {
	catalog := sqli18n.NewCatalog()
	if err := catalog.LoadTranslateFile(filepath.Join("..", "..", "..", "locales", "common", "zh.toml")); err != nil {
		t.Fatal(err)
	}
	facts := compatibilityFacts()
	facts.Language = "zh"
	facts.WhatIf.Status = StatusNotEvaluableUnsupported
	facts.WhatIf.SelectedSuggestions = nil
	facts.WhatIf.Unsupported = []string{"fixture model limitation"}
	report := BuildPublicReport(facts, analysis.AnalysisContext{Mode: "CONNECTED"}, analysis.RequestOptions{}, catalog)
	e := report.Assessment.Evaluations[0]
	if e.Status != "NOT_EVALUABLE" || e.Decision.ReasonCode != string(StatusNotEvaluableUnsupported) {
		t.Fatal("public status lost the engine reason")
	}
	if len(e.Limitations) != 1 || e.Limitations[0].Message.Text != "fixture model limitation" {
		t.Fatalf("model failure evidence lost: %#v", e.Limitations)
	}
	if !strings.Contains(report.Assessment.Candidates[0].FinalDecision.Message.Text, "索引候选") {
		t.Fatal("candidate failure did not select the Chinese catalog")
	}
	if err := report.ValidateReferences(); err != nil {
		t.Fatal(err)
	}
}
