package optimizer

import (
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestOptimizeResultSortUsesStableSemanticTieBreakers(t *testing.T) {
	newIssues := func(reverse bool) []*Issue {
		issues := []*Issue{
			{Rule: "sql_style", Source: SourceAST, Category: IssueCategorySQLStyle, Type: IssueSelectStar, Severity: analysis.SeverityNotice, Clause: "SELECT_LIST", Table: "users"},
			{Rule: "sql_style", Source: SourceAST, Category: IssueCategorySQLStyle, Type: IssueLimitNoOrderBy, Severity: analysis.SeverityNotice, Clause: "LIMIT", Table: "users"},
			{Rule: "where_audit", Source: SourceAST, Category: IssueCategorySQLStyle, Type: IssueWhereNoWhere, Severity: analysis.SeverityWarning, Clause: "WHERE", Table: "users"},
		}
		if reverse {
			issues[0], issues[2] = issues[2], issues[0]
		}
		return issues
	}

	left := &OptimizeResult{Issues: newIssues(false)}
	right := &OptimizeResult{Issues: newIssues(true)}
	left.Sort()
	right.Sort()

	if got, want := issueSortIdentities(left.Issues), issueSortIdentities(right.Issues); !reflect.DeepEqual(got, want) {
		t.Fatalf("semantic issue order depends on input order: left=%v right=%v", got, want)
	}
}

func TestOptimizeResultSortUsesStableSuggestionTieBreakers(t *testing.T) {
	newSuggestions := func(reverse bool) []*Suggestion {
		suggestions := []*Suggestion{
			{ID: "SUG-001", Table: "users", Message: "beta", Priority: 10},
			{ID: "SUG-999", Table: "users", Message: "alpha", Priority: 10},
			{ID: "SUG-HIGH", Table: "users", Message: "urgent", Priority: 20},
		}
		if reverse {
			suggestions[0], suggestions[2] = suggestions[2], suggestions[0]
		}
		return suggestions
	}

	left := &OptimizeResult{Issues: []*Issue{{Suggestions: newSuggestions(false)}}}
	right := &OptimizeResult{Issues: []*Issue{{Suggestions: newSuggestions(true)}}}
	left.Sort()
	right.Sort()

	if got, want := sortedSuggestionMessages(left.Issues[0].Suggestions), sortedSuggestionMessages(right.Issues[0].Suggestions); !reflect.DeepEqual(got, want) {
		t.Fatalf("suggestion order depends on input order: left=%v right=%v", got, want)
	}
	if got, want := sortedSuggestionMessages(left.Issues[0].Suggestions), []string{"urgent", "alpha", "beta"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("suggestions are not ordered by priority and semantic content: got=%v want=%v", got, want)
	}
}

func issueSortIdentities(issues []*Issue) []string {
	identities := make([]string, 0, len(issues))
	for _, issue := range issues {
		identities = append(identities, string(issue.Type)+"|"+issue.LocationSignature())
	}
	return identities
}

func sortedSuggestionMessages(suggestions []*Suggestion) []string {
	messages := make([]string, 0, len(suggestions))
	for _, suggestion := range suggestions {
		messages = append(messages, suggestion.Message)
	}
	return messages
}
