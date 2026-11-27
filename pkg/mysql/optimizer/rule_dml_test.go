package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestDMLRuleInsertRequireColumnsTriggered(t *testing.T) {
	ctx := newDMLTestContext(t, "INSERT INTO users VALUES (1, 'alice')", nil)

	result := (&DMLRule{}).Analyze(ctx)
	if len(result.Issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(result.Issues))
	}

	issue := result.Issues[0]
	if issue.Type != IssueInsertRequireCols {
		t.Fatalf("expected issue type %s, got %s", IssueInsertRequireCols, issue.Type)
	}
	if issue.Table != "users" {
		t.Fatalf("expected table users, got %q", issue.Table)
	}
}

func TestDMLRuleInsertRequireColumnsNotTriggeredWhenSpecified(t *testing.T) {
	ctx := newDMLTestContext(t, "INSERT INTO users (id, name) VALUES (1, 'alice')", nil)

	result := (&DMLRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueInsertRequireCols) {
		t.Fatalf("did not expect issue type %s", IssueInsertRequireCols)
	}
}

func TestDMLRuleInsertRequireColumnsNotTriggeredForInsertSet(t *testing.T) {
	ctx := newDMLTestContext(t, "INSERT INTO users SET id = 1, name = 'alice'", nil)

	result := (&DMLRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueInsertRequireCols) {
		t.Fatalf("did not expect issue type %s for INSERT ... SET", IssueInsertRequireCols)
	}
}

func TestDMLRuleInsertRequireColumnsCanBeDisabled(t *testing.T) {
	ctx := newDMLTestContext(t, "INSERT INTO users VALUES (1, 'alice')", map[string]bool{
		"dml.insert_require_columns": true,
	})

	result := (&DMLRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueInsertRequireCols) {
		t.Fatalf("did not expect issue type %s when disabled", IssueInsertRequireCols)
	}
}

func TestDMLRuleUpdateDeleteNoWhereTriggeredForUpdate(t *testing.T) {
	ctx := newDMLTestContext(t, "UPDATE users SET name = 'alice'", nil)

	result := (&DMLRule{}).Analyze(ctx)
	if len(result.Issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(result.Issues))
	}
	issue := result.Issues[0]
	if issue.Type != IssueUpdateDeleteNoWhere {
		t.Fatalf("expected issue type %s, got %s", IssueUpdateDeleteNoWhere, issue.Type)
	}
	if issue.Table != "users" {
		t.Fatalf("expected table users, got %q", issue.Table)
	}
}

func TestDMLRuleUpdateDeleteNoWhereTriggeredForDelete(t *testing.T) {
	ctx := newDMLTestContext(t, "DELETE FROM users", nil)

	result := (&DMLRule{}).Analyze(ctx)
	if len(result.Issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(result.Issues))
	}
	issue := result.Issues[0]
	if issue.Type != IssueUpdateDeleteNoWhere {
		t.Fatalf("expected issue type %s, got %s", IssueUpdateDeleteNoWhere, issue.Type)
	}
	if issue.Table != "users" {
		t.Fatalf("expected table users, got %q", issue.Table)
	}
}

func TestDMLRuleUpdateDeleteNoWhereNotTriggeredWhenHasWhere(t *testing.T) {
	updateCtx := newDMLTestContext(t, "UPDATE users SET name = 'alice' WHERE id = 1", nil)
	deleteCtx := newDMLTestContext(t, "DELETE FROM users WHERE id = 1", nil)

	updateResult := (&DMLRule{}).Analyze(updateCtx)
	if hasIssue(updateResult.Issues, IssueUpdateDeleteNoWhere) {
		t.Fatalf("did not expect issue type %s for UPDATE with WHERE", IssueUpdateDeleteNoWhere)
	}

	deleteResult := (&DMLRule{}).Analyze(deleteCtx)
	if hasIssue(deleteResult.Issues, IssueUpdateDeleteNoWhere) {
		t.Fatalf("did not expect issue type %s for DELETE with WHERE", IssueUpdateDeleteNoWhere)
	}
}

func TestDMLRuleUpdateDeleteNoWhereNotTriggeredForJoinedDMLWithWhere(t *testing.T) {
	for _, sql := range []string{
		"UPDATE users u JOIN orders o ON u.id = o.user_id SET u.name = 'active' WHERE o.id = 1",
		"DELETE u FROM users u JOIN orders o ON u.id = o.user_id WHERE o.id = 1",
	} {
		ctx := newDMLTestContext(t, sql, nil)
		result := (&DMLRule{}).Analyze(ctx)
		if hasIssue(result.Issues, IssueUpdateDeleteNoWhere) {
			t.Fatalf("did not expect issue type %s for joined DML with WHERE: %s", IssueUpdateDeleteNoWhere, sql)
		}
	}
}

func TestDMLRuleUpdateDeleteNoWhereCanBeDisabled(t *testing.T) {
	ctx := newDMLTestContext(t, "DELETE FROM users", map[string]bool{
		"dml.update_delete_no_where": true,
	})

	result := (&DMLRule{}).Analyze(ctx)
	if hasIssue(result.Issues, IssueUpdateDeleteNoWhere) {
		t.Fatalf("did not expect issue type %s when disabled", IssueUpdateDeleteNoWhere)
	}
}

func newDMLTestContext(t *testing.T, sql string, disabledRules map[string]bool) *AnalyzeContext {
	t.Helper()

	tidbStmt, err := parser.ParseOneStmt(sql)
	if err != nil {
		t.Fatalf("parse SQL failed: %v", err)
	}

	return &AnalyzeContext{
		SQL:                sql,
		Stmt:               parser.ConvertTiDBStmtToCustom(tidbStmt),
		Language:           "en",
		OptimizationConfig: DefaultOptimizationConfig(),
		RulePolicy: &RulePolicy{
			DisabledRules: disabledRules,
		},
	}
}

func hasIssue(issues []*Issue, issueType IssueType) bool {
	for _, issue := range issues {
		if issue.Type == issueType {
			return true
		}
	}
	return false
}
