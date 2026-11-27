package postgresql

import (
	"context"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/internal/postgresqltestworkload"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestStaticPublicMatrix(t *testing.T) {
	config := DefaultAgentConfig()
	config.RulePolicy.InListMaximumItems = 20
	config.RulePolicy.ForbiddenFunctions = []string{"clock_timestamp"}
	agent, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	for _, tc := range postgresqltestworkload.MySQLStaticCases() {
		t.Run(tc.SourceID, func(t *testing.T) {
			for _, lang := range []string{"en", "zh-CN"} {
				r, err := agent.AnalyzeStatic(context.Background(), tc.SQL, analysis.WithLanguage(lang))
				if tc.Error != "" {
					if err == nil || r == nil || r.Execution == nil || r.Execution.Status != "FAILED" || r.Execution.ReportStatus != "NOT_AVAILABLE" || r.ValidateResult() != nil || r.ValidateReferences() == nil {
						t.Fatalf("invalid SQL accepted: report=%+v error=%v", r, err)
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := r.ValidateReferences(); err != nil {
					t.Fatal(err)
				}
				if r.Context.Mode != "STATIC" || r.Context.Engine != analysis.EnginePostgreSQL || r.Context.SQL != tc.SQL || r.Context.Language != lang {
					t.Fatalf("public context=%+v", r.Context)
				}
				if r.Assessment.NativePlan != nil || len(r.Assessment.Evaluations) != 0 {
					t.Fatal("offline public report invented connected evidence")
				}
				count := 0
				for _, issue := range r.Issues {
					if issue.Rule == tc.Rule {
						count++
						if issue.Source != analysis.IssueSourceAST || issue.ID == "" || issue.Location == nil {
							t.Fatalf("stable fields=%+v", issue)
						}
					}
				}
				if tc.Rule != "" && count != tc.Count {
					t.Fatalf("rule=%s count=%d want=%d", tc.Rule, count, tc.Count)
				}
				assertSharedMigrationNoExecutable(t, r)
				again, err := agent.AnalyzeStatic(context.Background(), tc.SQL, analysis.WithLanguage(lang))
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(r, again) {
					t.Fatal("repeated public reports differ")
				}
			}
		})
	}
}

func TestStaticAgentSourceCases(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	agent.connected = panicConnectedServices{}
	for _, tc := range []struct {
		name, sql string
		counts    map[string]int
	}{
		// The source expects a source-only WHERE_NO_WHERE diagnosis here.
		// PostgreSQL's existing rule requires catalog/native scan evidence;
		// this negative protection is partial coverage, recorded as a gap.
		{"no_where_requires_evidence", "SELECT id FROM users", map[string]int{"PG.SELECT_WITHOUT_FILTER": 0}},
		{"limit_without_order", "SELECT id FROM users WHERE age = 20 LIMIT 20", map[string]int{"PG.LIMIT_WITHOUT_ORDER": 1}},
		{"group_across_relations", "SELECT u.city, o.status, COUNT(*) FROM users u JOIN orders o ON u.id=o.user_id GROUP BY u.city, o.status", map[string]int{"PG.GROUP_BY_DIFFERENT_RELATIONS": 1}},
		{"group_without_order", "SELECT city, COUNT(*) FROM users GROUP BY city", map[string]int{"PG.GROUP_BY_WITHOUT_ORDER": 1}},
		{"join_without_condition", "SELECT u.id FROM users u CROSS JOIN orders o WHERE u.id < 10", map[string]int{"PG.CROSS_JOIN": 1}},
		{"join_expression", "SELECT u.id FROM users u JOIN orders o ON u.id + 1 = o.user_id WHERE u.id < 1000", map[string]int{"PG.PREDICATE_EXPRESSION": 1}},
		{"join_count", "SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id JOIN logs l ON l.id=u.id JOIN orders o2 ON o2.id=o.id WHERE u.age < 10", map[string]int{"PG.TOO_MANY_RELATIONS": 1}},
		{"or_across_relations", "SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id WHERE (u.age=20 OR o.status='PAID')", map[string]int{"PG.OR_DIFFERENT_RELATIONS": 1}},
		{"select_star", "SELECT * FROM users WHERE id = 42", map[string]int{"PG.SELECT_STAR": 1}},
		{"leading_wildcard", "SELECT id FROM users WHERE name LIKE '%123'", map[string]int{"PG.LEADING_WILDCARD_LIKE": 1}},
		{"like_without_wildcard", "SELECT id FROM users WHERE name LIKE 'payload'", map[string]int{"PG.LIKE_WITHOUT_WILDCARD": 1}},
		{"explicit_where_projection", "SELECT id FROM users WHERE id = 1", map[string]int{"PG.SELECT_WITHOUT_FILTER": 0, "PG.SELECT_STAR": 0}},
		{"deterministic_limit", "SELECT id FROM users WHERE age = 20 ORDER BY id LIMIT 20", map[string]int{"PG.LIMIT_WITHOUT_ORDER": 0}},
		{"simple_join_equality", "SELECT u.id FROM users u JOIN orders o ON u.id = o.user_id WHERE u.id < 10", map[string]int{"PG.CROSS_JOIN": 0, "PG.PREDICATE_EXPRESSION": 0}},
		{"group_matching_order", "SELECT city, COUNT(*) FROM users GROUP BY city ORDER BY city", map[string]int{"PG.GROUP_BY_WITHOUT_ORDER": 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, language := range []string{"en", "zh-CN"} {
				report, err := agent.AnalyzeStatic(context.Background(), tc.sql, analysis.WithLanguage(language))
				if err != nil {
					t.Fatal(err)
				}
				actual := map[string]int{}
				for _, issue := range report.Issues {
					actual[issue.Rule]++
					if _, checked := tc.counts[issue.Rule]; checked && (issue.Source != analysis.IssueSourceAST || issue.ID == "" || issue.Location == nil) {
						t.Fatalf("static finding lost semantic fields: %+v", issue)
					}
				}
				for rule, want := range tc.counts {
					if actual[rule] != want {
						t.Fatalf("%s %s count=%d want=%d", language, rule, actual[rule], want)
					}
				}
				if report.Assessment.NativePlan != nil || len(report.Assessment.Evaluations) != 0 {
					t.Fatal("static source cases acquired connected evidence")
				}
			}
		})
	}
}
