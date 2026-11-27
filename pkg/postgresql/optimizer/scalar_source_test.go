package optimizer

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/locale"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestScalarSubqueryCompleteGuidance(t *testing.T) {
	inner := `SELECT AVG(e2.score) FROM employees e2 WHERE e2.department = e.department`
	for _, tc := range []struct{ name, query, rule, clause string }{
		{"predicate", `SELECT e.id, e.first_name, e.department, e.score FROM employees e WHERE e.score > (` + inner + `) LIMIT 20`, "PG.SCALAR_SUBQUERY_PREDICATE", "WHERE"},
		{"projection", `SELECT e.id, (` + inner + `) AS department_avg FROM employees e LIMIT 20`, "PG.SCALAR_SUBQUERY_PROJECTION", "SELECT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := parser.Parse(tc.query)
			if err != nil {
				t.Fatal(err)
			}
			before, _ := json.Marshal(statement)
			catalog, err := locale.NewCatalog()
			if err != nil {
				t.Fatal(err)
			}
			for _, language := range []string{"en", "zh-CN", "unsupported"} {
				issues := NewRegistry(scalarSubqueryPredicateRule{}, scalarSubqueryProjectionRule{}).Analyze(&AnalyzeContext{Statement: statement, Catalog: catalog, Language: language})
				if len(issues) != 1 {
					t.Fatalf("scalar issue count=%#v", issues)
				}
				issue := issues[0]
				if issue.Rule != tc.rule || issue.Clause != tc.clause || issue.Source != analysis.IssueSourceAST || issue.Severity != analysis.SeverityWarning || issue.Location == nil || issue.Location.StartOffset != strings.Index(tc.query, "("+inner) || len(issue.Suggestions) != 1 {
					t.Fatalf("scalar source ownership=%#v", issue)
				}
				suggestion := issue.Suggestions[0]
				if suggestion.Action != nil || suggestion.ReasonRef == nil || suggestion.ReasonRef.ID != "PGScalarSubquerySourceGuidance" || normalizeScalarSource(suggestion.ReasonRef.Args["Subquery"].(string)) != normalizeScalarSource(inner) || !strings.Contains(normalizeScalarSource(suggestion.Reason), "("+normalizeScalarSource(inner)+")") || strings.Contains(suggestion.Reason, "((SELECT") || strings.Contains(suggestion.Reason, `\n`) || strings.Contains(suggestion.Reason, "...") {
					t.Fatalf("incomplete or executable scalar guidance=%#v", suggestion)
				}
				marker := "\nOption 1:"
				if language == "zh-CN" {
					marker = "\n方案 1："
				}
				if !strings.Contains(suggestion.Reason, marker) {
					t.Fatalf("localized actual newlines missing: %q", suggestion.Reason)
				}
			}
			after, _ := json.Marshal(statement)
			if string(before) != string(after) {
				t.Fatal("source AST mutated by review guidance")
			}
		})
	}
}

func normalizeScalarSource(value string) string {
	value = strings.ReplaceAll(strings.ToLower(value), " as ", " ")
	return strings.Join(strings.Fields(value), "")
}
