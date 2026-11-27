package optimizer

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestDeduplicateIssuesMergeSuggestions(t *testing.T) {
	issue1 := &Issue{
		ID:       "EXP001",
		Type:     IssueFullTableScan,
		Severity: analysis.SeverityWarning,
		Table:    "orders",
		Suggestions: []*Suggestion{{
			ID:       "SUG100",
			IssueID:  "EXP001",
			Table:    "orders",
			Priority: 6,
		}},
	}
	issue2 := &Issue{
		ID:       "EXP002",
		Type:     IssueFullTableScan,
		Severity: analysis.SeverityError,
		Table:    "orders",
		Suggestions: []*Suggestion{{
			ID:       "SUG101",
			IssueID:  "EXP002",
			Table:    "orders",
			Priority: 8,
		}},
	}

	merged := deduplicateIssues([]*Issue{issue1, issue2})
	if len(merged) != 1 {
		t.Fatalf("expected 1 merged issue, got %d", len(merged))
	}
	if merged[0].Severity != analysis.SeverityError {
		t.Fatalf("expected highest severity kept, got %v", merged[0].Severity)
	}
	if len(merged[0].Suggestions) != 2 {
		t.Fatalf("expected suggestions merged, got %d", len(merged[0].Suggestions))
	}
}

func TestSuggestionDoesNotExposeLegacyCost(t *testing.T) {
	if _, ok := reflect.TypeOf(Suggestion{}).FieldByName("Cost"); ok {
		t.Fatal("Suggestion still exposes legacy Cost field")
	}

	suggestion := &Suggestion{
		ID:      "SUG_CREATE",
		Actions: []*SugAction{{Type: SugCreateIndex}},
	}
	payload, err := json.Marshal(suggestion)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), `"cost"`) {
		t.Fatalf("Suggestion serialized legacy cost: %s", payload)
	}
}

func TestOptimizeResultSerializesOnlySeparatedCostViews(t *testing.T) {
	result := &OptimizeResult{
		NativeExplain: &NativeExplainBaseline{Engine: "MYSQL", QueryCost: testFloat64(12)},
		WhatIf: &WhatIfEvaluation{
			Status: StatusEvaluatedImproved,
			Scope:  ScopeWholeQuery,
			Model:  CostModelIdentity{Name: internalCostModelName, Unit: internalCostUnit},
			CandidateOutcome: &CandidateOutcome{
				Decision: CandidateDecisionRecommended, PrimaryDisposition: CandidateDispositionActionable,
				SummaryCode: "CANDIDATES_RECOMMENDED", Candidates: []CandidateDecisionRecord{},
				Reasons: []CandidateReason{}, Relations: []CandidateRelationEvidence{},
			},
		},
	}

	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"native_explain"`, `"what_if"`} {
		if !strings.Contains(string(payload), field) {
			t.Fatalf("OptimizeResult JSON missing %s: %s", field, payload)
		}
	}
	if strings.Contains(string(payload), `"candidate_outcome":null`) || !strings.Contains(string(payload), `"candidate_outcome":{`) {
		t.Fatalf("OptimizeResult JSON must contain a non-null candidate outcome: %s", payload)
	}
	for _, field := range []string{`"current_cost"`, `"global_cost"`, `"native_projection"`} {
		if strings.Contains(string(payload), field) {
			t.Fatalf("OptimizeResult JSON contains removed field %s: %s", field, payload)
		}
	}
}
