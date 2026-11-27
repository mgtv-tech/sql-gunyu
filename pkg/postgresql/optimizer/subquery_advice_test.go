package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestSubqueryToJoinAdviceBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		want      int
	}{
		{"source_not_in", `SELECT id FROM users WHERE role_id NOT IN (SELECT id FROM roles)`, 0},
		{"source_literal_list", `SELECT id FROM users WHERE role_id IN (1, 2, 3)`, 0},
		// Review advice can retain an unresolved inner output without claiming
		// physical ownership or issuing an executable ordinary-JOIN rewrite.
		{"qualified_unfiltered_positive", `SELECT users.id FROM users WHERE users.role_id IN (SELECT roles.id FROM roles)`, 1},
		{"qualified_filtered_review", `SELECT users.id FROM users WHERE users.role_id IN (SELECT roles.id FROM roles WHERE roles.active=1)`, 1},
		{"volatile_filter_not_proven", `SELECT id FROM users WHERE role_id IN (SELECT id FROM roles WHERE random()>0.5)`, 0},
		{"correlated_explicit_output_not_proven", `SELECT users.id FROM users WHERE users.role_id IN (SELECT users.id FROM roles WHERE active=1)`, 0},
		{"source_unqualified_review", `SELECT id FROM users WHERE role_id IN (SELECT id FROM roles WHERE active=1)`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := parser.Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			issues := subqueryToJoinCandidateRule{}.Analyze(&AnalyzeContext{Statement: statement, Language: "en"})
			if len(issues) != tc.want {
				t.Fatalf("semi-join candidate count=%d want=%d", len(issues), tc.want)
			}
			for _, issue := range issues {
				if issue.Rule != "PG.SUBQUERY_TO_JOIN_CANDIDATE" || issue.Type != "SUBQUERY_TO_JOIN_CANDIDATE" || issue.Severity != analysis.SeverityInfo || issue.Source != analysis.IssueSourceAST || issue.Clause != "WHERE" || issue.Table != expectedSubqueryReviewTable(tc.name) || issue.Column != "role_id" || issue.Location == nil || issue.DescriptionRef == nil || issue.DescriptionRef.ID != "PGSubqueryToJoinCandidateDescription" {
					t.Fatalf("semi-join advisory contract lost: %+v", issue)
				}
				if len(issue.Suggestions) != 1 || issue.Suggestions[0].Action != nil || issue.Suggestions[0].ReasonRef == nil || issue.Suggestions[0].ReasonRef.ID != "PGSubqueryToJoinCandidateReason" {
					t.Fatal("semi-join guidance became an unproven executable JOIN rewrite")
				}
			}
		})
	}
}

func expectedSubqueryReviewTable(name string) string {
	if name == "source_unqualified_review" {
		return ""
	}
	return "users"
}
