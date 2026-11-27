package optimizer_test

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql"
)

func TestCTEMaterializedSingleReferenceIsConservative(t *testing.T) {
	agent, err := postgresql.NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	for _, tt := range []struct {
		name string
		sql  string
		want bool
	}{
		{name: "out of scope base relation", sql: `SELECT * FROM q, (WITH q AS MATERIALIZED (SELECT 1) SELECT 1) s`},
		{name: "recursive set branch without consumer", sql: `WITH RECURSIVE q(n) AS MATERIALIZED (SELECT 1 UNION ALL SELECT n+1 FROM q) SELECT 1`},
		{name: "recursive set branch with consumer", sql: `WITH RECURSIVE q(n) AS MATERIALIZED (SELECT 1 UNION ALL SELECT n+1 FROM q) SELECT * FROM q`},
		{name: "recursive earlier sibling uncertain count", sql: `WITH RECURSIVE earlier AS (SELECT * FROM q), q AS MATERIALIZED (SELECT 1) SELECT * FROM q, earlier`},
		{name: "earlier sibling base relation", sql: `WITH earlier AS (SELECT * FROM q), q AS MATERIALIZED (SELECT 1) SELECT * FROM earlier`},
		{name: "later sibling CTE reference", sql: `WITH q AS MATERIALIZED (SELECT 1), later AS (SELECT * FROM q) SELECT * FROM later`, want: true},
		{name: "DML CTE cannot inline", sql: `WITH q AS MATERIALIZED (DELETE FROM events RETURNING id) SELECT * FROM q`},
		{name: "nonrecursive body reads physical namesake", sql: `WITH q AS MATERIALIZED (SELECT * FROM q) SELECT * FROM q`, want: true},
		{name: "nested materialized namesake", sql: `WITH q AS (SELECT 1) SELECT * FROM (WITH q AS MATERIALIZED (SELECT * FROM q) SELECT * FROM q) nested`, want: true},
		{name: "single recursive forward consumer", sql: `WITH RECURSIVE earlier AS (SELECT * FROM q), q AS MATERIALIZED (SELECT 1) SELECT * FROM earlier`, want: true},
		{name: "single explicit materialized", sql: `WITH q AS MATERIALIZED (SELECT id FROM events) SELECT id FROM q`, want: true},
		{name: "default mode", sql: `WITH q AS (SELECT id FROM events) SELECT id FROM q`},
		{name: "not materialized", sql: `WITH q AS NOT MATERIALIZED (SELECT id FROM events) SELECT id FROM q`},
		{name: "two references", sql: `WITH q AS MATERIALIZED (SELECT id FROM events) SELECT a.id FROM q a JOIN q b ON a.id = b.id`},
		{name: "unused", sql: `WITH q AS MATERIALIZED (SELECT id FROM events) SELECT 1`},
		{name: "shadowed name", sql: `WITH q AS MATERIALIZED (SELECT id FROM events) SELECT * FROM (WITH q AS (SELECT id FROM other_events) SELECT * FROM q) nested`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result, err := agent.AnalyzeStatic(context.Background(), tt.sql)
			if err != nil {
				t.Fatal(err)
			}
			issue := findRuleIssue(result.Issues, "PG.CTE_MATERIALIZED_SINGLE_REF")
			if (issue != nil) != tt.want {
				t.Fatalf("issue=%#v all=%#v", issue, result.Issues)
			}
			if issue != nil && (issue.Location == nil || len(issue.Suggestions) != 1 || issue.Suggestions[0].Action != nil) {
				t.Fatalf("issue=%#v", issue)
			}
		})
	}
}
