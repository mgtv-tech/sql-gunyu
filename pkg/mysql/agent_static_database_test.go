package mysql

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func newOfflineMySQLAgent(defaultDatabase string) *Agent {
	return &Agent{
		canonicalizer: relation.MustCanonicalizer(1), canonicalizerSet: true,
		opts:      &agentOptions{schema: defaultDatabase, language: "en"},
		optimizer: optimizer.NewOptimizer(),
	}
}

func TestAnalyzeStaticUsesAgentDefaultDatabaseForUnqualifiedTables(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	result, err := agent.AnalyzeStatic(context.Background(),
		"SELECT a.id FROM users a JOIN db_b.orders b ON a.id = b.user_id")
	if err != nil {
		t.Fatalf("AnalyzeStatic: %v", err)
	}
	if issue := findIssueByType(result, optimizer.IssueJoinCrossSchema); issue == nil {
		t.Fatalf("expected JOIN_CROSS_SCHEMA when agent default db_a differs from explicit db_b; issues=%#v", result.Issues)
	}
}

func TestAnalyzeStaticExplicitDatabaseDoesNotBecomeQueryWideDefault(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	result, err := agent.AnalyzeStatic(context.Background(),
		"SELECT u.id FROM db_b.users u JOIN orders o ON u.id = o.user_id")
	if err != nil {
		t.Fatalf("AnalyzeStatic: %v", err)
	}
	if issue := findIssueByType(result, optimizer.IssueJoinCrossSchema); issue == nil {
		t.Fatalf("orders must keep agent default db_a rather than inherit explicit db_b; issues=%#v", result.Issues)
	}
}

func TestAnalyzeStaticSameDatabaseDoesNotReportCrossSchema(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	result, err := agent.AnalyzeStatic(context.Background(),
		"SELECT a.id FROM users a JOIN db_a.orders b ON a.id = b.user_id")
	if err != nil {
		t.Fatalf("AnalyzeStatic: %v", err)
	}
	if issue := findIssueByType(result, optimizer.IssueJoinCrossSchema); issue != nil {
		t.Fatalf("did not expect JOIN_CROSS_SCHEMA for db_a.users and db_a.orders: %#v", issue)
	}
}

func TestAnalyzeStaticWithoutDatabaseStillRunsSchemaNeutralRules(t *testing.T) {
	agent := newOfflineMySQLAgent("")
	result, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users WHERE id = 1")
	if err != nil {
		t.Fatalf("AnalyzeStatic: %v", err)
	}
	if issue := findIssueByType(result, optimizer.IssueSelectStar); issue == nil {
		t.Fatalf("schema-neutral SELECT_STAR must still run; issues=%#v", result.Issues)
	}
	if issue := findIssueByType(result, optimizer.IssueJoinCrossSchema); issue != nil {
		t.Fatalf("unresolved default database must not invent JOIN_CROSS_SCHEMA: %#v", issue)
	}
}

func TestAnalyzeStaticSnapshotFollowsAgentDefaultAtRequestStart(t *testing.T) {
	agent := newOfflineMySQLAgent("db_a")
	first, err := agent.AnalyzeStatic(context.Background(),
		"SELECT a.id FROM users a JOIN db_b.orders b ON a.id = b.user_id")
	if err != nil {
		t.Fatalf("first AnalyzeStatic: %v", err)
	}
	if findIssueByType(first, optimizer.IssueJoinCrossSchema) == nil {
		t.Fatalf("first request with default db_a must see cross-schema; issues=%#v", first.Issues)
	}

	agent.opts.schema = "db_b"
	second, err := agent.AnalyzeStatic(context.Background(),
		"SELECT a.id FROM users a JOIN db_b.orders b ON a.id = b.user_id")
	if err != nil {
		t.Fatalf("second AnalyzeStatic: %v", err)
	}
	if issue := findIssueByType(second, optimizer.IssueJoinCrossSchema); issue != nil {
		t.Fatalf("second request must use the updated agent default db_b snapshot, got %#v", issue)
	}
}
