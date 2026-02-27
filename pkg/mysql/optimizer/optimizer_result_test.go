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
