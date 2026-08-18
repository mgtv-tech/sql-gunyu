package result

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/internal/core/action"
	"git.imgo.tv/ft/sql-gunyu/pkg/internal/core/resource"
)

func TestOptimizeResultSort(t *testing.T) {
	report := &OptimizeResult{
		Issues: []*Issue{
			{
				ID:       "low",
				Severity: SeverityNotice,
				Suggestions: []*Suggestion{
					{ID: "p1", Priority: 1},
					{ID: "p9", Priority: 9},
				},
			},
			{ID: "high", Severity: SeverityError},
		},
	}

	report.Sort()

	if got := report.Issues[0].ID; got != "high" {
		t.Fatalf("expected highest severity issue first, got %q", got)
	}
	if got := report.Issues[1].Suggestions[0].ID; got != "p9" {
		t.Fatalf("expected highest priority suggestion first, got %q", got)
	}
}

func TestResultModelAcceptsNeutralResourceAndAction(t *testing.T) {
	report := &OptimizeResult{
		Engine: "postgresql",
		Input:  "SELECT * FROM users",
		Issues: []*Issue{{
			Rule:     "example_rule",
			Source:   IssueSourceStatic,
			Category: IssueCategoryPerformance,
			Type:     "select_star",
			Severity: SeverityWarning,
			Resource: &resource.ResourceRef{
				Engine: "postgresql",
				Kind:   resource.ResourceTable,
				Names:  []string{"public", "users"},
			},
			Suggestions: []*Suggestion{{
				Actions: []*action.SugAction{{
					Kind:    action.ActionSQLCommand,
					Command: "SELECT id FROM users",
				}},
			}},
		}},
	}

	if report.Issues[0].Resource.Kind != resource.ResourceTable {
		t.Fatalf("unexpected resource kind: %q", report.Issues[0].Resource.Kind)
	}
	if got := report.Issues[0].Suggestions[0].Actions[0].Kind; got != action.ActionSQLCommand {
		t.Fatalf("unexpected action kind: %q", got)
	}
}
