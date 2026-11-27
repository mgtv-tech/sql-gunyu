package postgresql

import (
	"context"
	"reflect"
	"testing"

	workloads "github.com/mgtv-tech/sql-gunyu/internal/postgresqltestworkload"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestSQLDiversityStaticAgentContract(t *testing.T) {
	ctx := context.Background()
	agent, err := NewAnalysisAgent(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	for _, definition := range workloads.DiversityCases() {
		t.Run(definition.ID, func(t *testing.T) {
			first, err := agent.AnalyzeStatic(ctx, definition.SQL)
			if err != nil {
				t.Fatal(err)
			}
			second, err := agent.AnalyzeStatic(ctx, definition.SQL)
			if err != nil {
				t.Fatal(err)
			}
			if first.Summary.Status != analysis.AnalysisStatusComplete || first.Context.Engine != analysis.EnginePostgreSQL || first.Context.Mode != "STATIC" || first.Context.SQL != definition.SQL {
				t.Fatalf("invalid static report context/status: %#v / %#v", first.Context, first.Summary)
			}
			if err := first.ValidateReferences(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(first.Issues, second.Issues) || !reflect.DeepEqual(first.Recommendations, second.Recommendations) {
				t.Fatal("same complex SQL produced unstable diagnostics")
			}
			if first.Assessment.NativePlan != nil || len(first.Assessment.Evaluations) != 0 {
				t.Fatal("static SQL diversity analysis invented connected evidence")
			}
			assertStaticUncollectedTables(t, first)
			nullSensitive := 0
			for _, issue := range first.Issues {
				if issue.Source != analysis.IssueSourceAST {
					t.Fatalf("static diagnostic claimed non-AST evidence: %s / %s", issue.Rule, issue.Source)
				}
				if issue.Rule == "PG.NOT_IN_SUBQUERY_NULL_SEMANTICS" {
					nullSensitive++
					if issue.Type != "NOT_IN_SUBQUERY_NULL_SEMANTICS" || issue.Category != "CORRECTNESS" || issue.Severity != analysis.SeverityWarning || issue.Clause != "WHERE" || issue.Column != "id" || issue.Location == nil {
						t.Fatalf("NULL-sensitive diagnostic lost semantic fields: %#v", issue)
					}
				}
				for _, suggestion := range issue.Suggestions {
					if suggestion != nil && suggestion.Action != nil {
						t.Fatalf("static complex SQL emitted an unproved executable action: %s", issue.Rule)
					}
				}
			}
			if definition.ID == "PG-DIV-NOT-IN-NULL" && nullSensitive != 1 {
				t.Fatalf("nullable NOT IN diagnostics=%d want=1", nullSensitive)
			}
			if definition.ID == "PG-DIV-NOT-EXISTS" && nullSensitive != 0 {
				t.Fatal("NOT EXISTS was incorrectly treated as NULL-sensitive NOT IN")
			}
			for _, recommendation := range first.Recommendations {
				for _, action := range recommendation.Actions {
					if action.Execution.SQL != "" || action.Execution.Availability == "AVAILABLE" {
						t.Fatal("static report exposed an unproved executable recommendation")
					}
				}
			}
		})
	}
}
