package optimizer

import (
	"testing"
)

func TestDeduplicateIssuesMergeSuggestions(t *testing.T) {
	issue1 := &Issue{
		ID:       "EXP001",
		Type:     IssueFullTableScan,
		Severity: SeverityWarning,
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
		Severity: SeverityError,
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
	if merged[0].Severity != SeverityError {
		t.Fatalf("expected highest severity kept, got %v", merged[0].Severity)
	}
	if len(merged[0].Suggestions) != 2 {
		t.Fatalf("expected suggestions merged, got %d", len(merged[0].Suggestions))
	}
}

func TestSelectBestSuggestionForGlobalCostPrefersLargestDelta(t *testing.T) {
	issue := &Issue{
		Suggestions: []*Suggestion{
			{
				ID:           "SUG100",
				Table:        "orders",
				IndexColumns: []string{"user_id"},
				Actions:      []*SugAction{{Type: SugCreateIndex}},
				Priority:     6,
				Cost: &CostComparison{
					Before:      CostSnapshot{TotalCost: 100},
					After:       CostSnapshot{TotalCost: 70},
					Improvement: improvementPercent(100, 70),
				},
			},
			{
				ID:           "SUG101",
				Table:        "orders",
				IndexColumns: []string{"status"},
				Actions:      []*SugAction{{Type: SugCreateIndex}},
				Priority:     5,
				Cost: &CostComparison{
					Before:      CostSnapshot{TotalCost: 100},
					After:       CostSnapshot{TotalCost: 40},
					Improvement: improvementPercent(100, 40),
				},
			},
		},
	}

	got := selectBestSuggestionForGlobalCost(issue)
	if got == nil {
		t.Fatal("expected best suggestion, got nil")
	}
	if got.ID != "SUG101" {
		t.Fatalf("expected suggestion SUG101, got %s", got.ID)
	}
}

func TestSelectBestSuggestionForGlobalCostFallsBackWhenCostMissing(t *testing.T) {
	issue := &Issue{
		Suggestions: []*Suggestion{
			{
				ID:           "SUG100",
				Table:        "orders",
				IndexColumns: []string{"user_id"},
				Actions:      []*SugAction{{Type: SugCreateIndex}},
				Priority:     4,
			},
			{
				ID:           "SUG101",
				Table:        "orders",
				IndexColumns: []string{"status"},
				Actions:      []*SugAction{{Type: SugCreateIndex}},
				Priority:     8,
			},
		},
	}

	got := selectBestSuggestionForGlobalCost(issue)
	if got == nil {
		t.Fatal("expected fallback suggestion, got nil")
	}
	if got.ID != "SUG101" {
		t.Fatalf("expected highest-priority fallback SUG101, got %s", got.ID)
	}
}
