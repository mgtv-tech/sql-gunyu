package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

func TestSubqueryRuleCheckNotInNullDirectTableSemantics(t *testing.T) {
	for _, test := range []struct {
		name      string
		sql       string
		nullable  bool
		wantIssue bool
	}{
		{
			name:      "nullable projected column is unsafe",
			sql:       "SELECT * FROM users WHERE id NOT IN (SELECT user_id FROM orders)",
			nullable:  true,
			wantIssue: true,
		},
		{
			name:      "non nullable projected column is safe",
			sql:       "SELECT * FROM users WHERE id NOT IN (SELECT user_id FROM orders)",
			nullable:  false,
			wantIssue: false,
		},
		{
			name:      "computed projection is not reported as a nullable base column",
			sql:       "SELECT * FROM users WHERE id NOT IN (SELECT COALESCE(user_id, 0) FROM orders)",
			nullable:  true,
			wantIssue: false,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := newSubquerySemanticSafetyContext(t, test.sql, test.nullable)
			issues := (&SubqueryRule{}).checkNotInNull(ctx)
			if got := hasIssue(issues, IssueNotInNullableColumn); got != test.wantIssue {
				t.Fatalf("has %s = %v, want %v (issues=%+v)", IssueNotInNullableColumn, got, test.wantIssue, issues)
			}
		})
	}
}

func newSubquerySemanticSafetyContext(t *testing.T, sql string, nullable bool) *AnalyzeContext {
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
		TableInfos: keyedTableInfos(map[string]*db.TableInfo{
			"orders": {
				Meta: &db.TableMeta{
					Name: "orders",
					Columns: []*db.TableColumnMeta{
						{Name: "user_id", NameL: "user_id", IsNullable: nullable},
					},
				},
			},
		}),
	}
}
