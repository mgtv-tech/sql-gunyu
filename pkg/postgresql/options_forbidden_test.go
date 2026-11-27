package postgresql

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestForbiddenFunctionsConfigUsesPostgreSQLNameNormalization(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(testAgentConfigWithForbiddenFunctions("Pg_Catalog.LoWeR", `"App"."Mixed.Name"`)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	result, err := agent.AnalyzeStatic(context.Background(), `SELECT pg_catalog.lower(name), lower(name), "App"."Mixed.Name"(name) FROM accounts`)
	if err != nil {
		t.Fatal(err)
	}
	var forbidden int
	for _, issue := range result.Issues {
		if issue.Rule == "PG.FORBIDDEN_FUNCTION" {
			forbidden++
			if issue.Source != analysis.IssueSourceAST || issue.Location == nil || issue.Description.Text == "" || len(issue.Suggestions) != 1 || issue.Suggestions[0].Action != nil {
				t.Fatalf("issue=%#v", issue)
			}
		}
	}
	if forbidden != 2 {
		t.Fatalf("forbidden issues=%d all=%#v", forbidden, result.Issues)
	}
}

func TestForbiddenFunctionsPreserveIdentifierBoundaries(t *testing.T) {
	for _, tc := range []struct{ blocked, sql string }{
		{`"a.b"`, `SELECT "a.b"(), a.b()`},
		{`a.b`, `SELECT a.b(), "a.b"()`},
		{`"App"."Mixed.Name"`, `SELECT "App"."Mixed.Name"(), "App.Mixed"."Name"()`},
	} {
		t.Run(tc.blocked, func(t *testing.T) {
			agent, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(testAgentConfigWithForbiddenFunctions(tc.blocked)))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(agent.Close)
			result, err := agent.AnalyzeStatic(context.Background(), tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, issue := range result.Issues {
				if issue.Rule == "PG.FORBIDDEN_FUNCTION" {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("got %d forbidden calls, want exactly one: %#v", count, result.Issues)
			}
		})
	}
}

func TestForbiddenFunctionsConfigRejectsInvalidNames(t *testing.T) {
	for _, name := range []string{"", "lower(); SELECT pg_sleep", "a + b"} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(testAgentConfigWithForbiddenFunctions(name))); err == nil {
				t.Fatal("expected invalid forbidden function name")
			}
		})
	}
}
