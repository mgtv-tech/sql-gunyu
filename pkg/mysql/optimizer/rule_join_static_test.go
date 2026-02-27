package optimizer

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

func TestJoinStaticRuleCrossSchemaTriggered(t *testing.T) {
	ctx := newJoinStaticTestContext(t, "SELECT a.id FROM db1.users a JOIN db2.orders b ON a.id = b.user_id", "", nil)

	result := (&JoinStaticRule{}).Analyze(ctx)
	if !hasIssue(result.Issues, IssueJoinCrossSchema) {
		t.Fatalf("expected issue type %s", IssueJoinCrossSchema)
	}
}

func TestJoinStaticRuleCrossSchemaNotTriggeredForSameSchema(t *testing.T) {
	ctx := newJoinStaticTestContext(t, "SELECT a.id FROM db1.users a JOIN db1.orders b ON a.id = b.user_id", "", nil)

	result := (&JoinStaticRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueJoinCrossSchema) {
		t.Fatalf("did not expect issue type %s", IssueJoinCrossSchema)
	}
}

func TestJoinStaticRuleCrossSchemaTriggeredWithDefaultSchema(t *testing.T) {
	ctx := newJoinStaticTestContext(t, "SELECT a.id FROM users a JOIN db2.orders b ON a.id = b.user_id", "db1", nil)

	result := (&JoinStaticRule{}).Analyze(ctx)
	if !hasIssue(result.Issues, IssueJoinCrossSchema) {
		t.Fatalf("expected issue type %s with default schema", IssueJoinCrossSchema)
	}
}

func TestJoinStaticRuleCrossSchemaCanBeDisabled(t *testing.T) {
	ctx := newJoinStaticTestContext(t, "SELECT a.id FROM db1.users a JOIN db2.orders b ON a.id = b.user_id", "", map[string]bool{
		"join_static.cross_schema": true,
	})

	result := (&JoinStaticRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueJoinCrossSchema) {
		t.Fatalf("did not expect issue type %s when disabled", IssueJoinCrossSchema)
	}
}

func newJoinStaticTestContext(t *testing.T, sql string, schema string, disabledRules map[string]bool) *AnalyzeContext {
	t.Helper()

	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	return &AnalyzeContext{
		SQL:      sql,
		Stmt:     parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language: "en",
		Schema:   schema,
		Config: &OptimizeConfig{
			DisabledRules: disabledRules,
		},
	}
}
