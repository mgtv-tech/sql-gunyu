package mysql

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
)

func TestAgentAnalyzeStaticCoversASTAuditRulesOffline(t *testing.T) {
	catalog, err := buildLocaleCatalog(nil)
	if err != nil {
		t.Fatalf("build locale catalog: %v", err)
	}
	agent := &Agent{
		canonicalizerSet: true,
		opts:             &agentOptions{language: "en"},
		optimizer:        optimizer.NewOptimizer(),
		catalog:          catalog,
	}

	tests := []struct {
		name string
		sql  string
		want optimizer.IssueType
	}{
		{name: "query without WHERE", sql: "SELECT id FROM users", want: optimizer.IssueWhereNoWhere},
		{name: "LIMIT without ORDER BY", sql: "SELECT id FROM users WHERE age = 20 LIMIT 20", want: optimizer.IssueLimitNoOrderBy},
		{name: "GROUP BY across tables", sql: "SELECT u.city, o.status, COUNT(*) FROM users u JOIN orders o ON u.id=o.user_id GROUP BY u.city, o.status", want: optimizer.IssueGroupByDiffTable},
		{name: "GROUP BY without ORDER BY", sql: "SELECT city, COUNT(*) FROM users GROUP BY city", want: optimizer.IssueGroupByNoOrderBy},
		{name: "JOIN without condition", sql: "SELECT u.id FROM users u JOIN orders o WHERE u.id < 10", want: optimizer.IssueJoinNoCondition},
		{name: "JOIN expression", sql: "SELECT u.id FROM users u JOIN orders o ON u.id + 1 = o.user_id WHERE u.id < 1000", want: optimizer.IssueJoinOnOpCol},
		{name: "JOIN count limit", sql: "SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id JOIN logs l ON l.id=u.id JOIN orders o2 ON o2.id=o.id WHERE u.age < 10", want: optimizer.IssueJoinMaxTable},
		{name: "OR across tables", sql: "SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id WHERE (u.age=20 OR o.status='PAID')", want: optimizer.IssueWhereOrDiffTable},
		{name: "SELECT star", sql: "SELECT * FROM users WHERE id = 42", want: optimizer.IssueSelectStar},
		{name: "leading wildcard", sql: "SELECT id FROM users WHERE name LIKE '%123'", want: optimizer.IssueWhereLikeFuzzyMatch},
		{name: "LIKE without wildcard", sql: "SELECT id FROM users WHERE name LIKE 'payload'", want: optimizer.IssueWhereLikeNoWildcard},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := agent.AnalyzeStatic(context.Background(), test.sql)
			if err != nil {
				t.Fatalf("AnalyzeStatic: %v", err)
			}
			issue := findIssueByType(result, test.want)
			if issue == nil {
				t.Fatalf("missing issue %s; got %#v", test.want, result.Issues)
			}
			if issue.Source != analysis.IssueSource(optimizer.SourceAST) {
				t.Fatalf("issue %s source=%s, want %s", test.want, issue.Source, optimizer.SourceAST)
			}
			if issue.Rule == "" {
				t.Fatalf("issue %s has no stable rule identity: %#v", test.want, issue)
			}
			if result.Assessment.NativePlan != nil || len(result.Assessment.Evaluations) != 0 {
				t.Fatalf("static analysis unexpectedly returned connected evidence: %#v", result)
			}
		})
	}
}

func TestAgentAnalyzeStaticASTRuleBoundaries(t *testing.T) {
	agent := &Agent{
		canonicalizerSet: true,
		opts:             &agentOptions{language: "en"},
		optimizer:        optimizer.NewOptimizer(),
		catalog:          nil,
	}
	tests := []struct {
		name   string
		sql    string
		forbid []optimizer.IssueType
	}{
		{name: "WHERE and projection are explicit", sql: "SELECT id FROM users WHERE id = 1", forbid: []optimizer.IssueType{optimizer.IssueWhereNoWhere, optimizer.IssueSelectStar}},
		{name: "LIMIT has deterministic order", sql: "SELECT id FROM users WHERE age = 20 ORDER BY id LIMIT 20", forbid: []optimizer.IssueType{optimizer.IssueLimitNoOrderBy}},
		{name: "JOIN has simple equality", sql: "SELECT u.id FROM users u JOIN orders o ON u.id = o.user_id WHERE u.id < 10", forbid: []optimizer.IssueType{optimizer.IssueJoinNoCondition, optimizer.IssueJoinOnOpCol}},
		{name: "GROUP BY has matching order", sql: "SELECT city, COUNT(*) FROM users GROUP BY city ORDER BY city", forbid: []optimizer.IssueType{optimizer.IssueGroupByNoOrderBy}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := agent.AnalyzeStatic(context.Background(), test.sql)
			if err != nil {
				t.Fatalf("AnalyzeStatic: %v", err)
			}
			for _, issueType := range test.forbid {
				if issue := findIssueByType(result, issueType); issue != nil {
					t.Fatalf("unexpected issue %s: %#v", issueType, issue)
				}
			}
		})
	}
}

func TestAgentAnalyzeStaticDerivedTableSelfAndMutualAliases(t *testing.T) {
	catalog, err := buildLocaleCatalog(nil)
	if err != nil {
		t.Fatalf("build locale catalog: %v", err)
	}
	agent := &Agent{
		canonicalizerSet: true,
		opts:             &agentOptions{language: "en"},
		optimizer:        optimizer.NewOptimizer(),
		catalog:          catalog,
	}

	queries := []struct {
		name string
		sql  string
	}{
		{
			name: "self alias in derived table",
			sql:  "SELECT * FROM (SELECT a AS a FROM t) d WHERE d.a = 1",
		},
		{
			name: "mutual aliases in derived table",
			sql:  "SELECT * FROM (SELECT b AS a, a AS b FROM t) d WHERE d.a = 1",
		},
	}

	for _, tc := range queries {
		t.Run(tc.name, func(t *testing.T) {
			result, err := agent.AnalyzeStatic(context.Background(), tc.sql)
			if err != nil {
				t.Fatalf("AnalyzeStatic(%q): %v", tc.sql, err)
			}
			if result == nil {
				t.Fatalf("AnalyzeStatic(%q) returned nil result", tc.sql)
			}
			if issue := findIssueByType(result, optimizer.IssueSelectStar); issue == nil {
				t.Fatalf("expected SELECT * issue for %q, got %#v", tc.sql, result.Issues)
			}
		})
	}
}

func findIssueByType(result *analysis.AnalyzeResult, issueType optimizer.IssueType) *analysis.Issue {
	if result == nil {
		return nil
	}
	for _, issue := range result.Issues {
		if issue != nil && issue.Code == string(issueType) {
			return issue
		}
	}
	return nil
}
