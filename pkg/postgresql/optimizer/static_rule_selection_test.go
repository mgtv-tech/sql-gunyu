package optimizer

import (
	"errors"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestStaticRuleSelectionAndSuppression(t *testing.T) {
	for _, tc := range []struct {
		source, sql, rule string
		count             int
		disabled          bool
	}{
		{"TestDMLRuleInsertRequireColumnsTriggered", `INSERT INTO users VALUES(1,'alice')`, "PG.INSERT_WITHOUT_COLUMNS", 1, false},
		{"TestDMLRuleInsertRequireColumnsNotTriggeredWhenSpecified", `INSERT INTO users(id,name) VALUES(1,'alice')`, "PG.INSERT_WITHOUT_COLUMNS", 0, false},
		{"TestDMLRuleInsertRequireColumnsCanBeDisabled", `INSERT INTO users VALUES(1,'alice')`, "PG.INSERT_WITHOUT_COLUMNS", 0, true},
		{"TestDMLRuleUpdateDeleteNoWhereTriggeredForUpdate", `UPDATE users SET name='alice'`, "PG.DML_WITHOUT_WHERE", 1, false},
		{"TestDMLRuleUpdateDeleteNoWhereTriggeredForDelete", `DELETE FROM users`, "PG.DML_WITHOUT_WHERE", 1, false},
		{"TestDMLRuleUpdateDeleteNoWhereNotTriggeredWhenHasWhere/update", `UPDATE users SET name='alice' WHERE id=1`, "PG.DML_WITHOUT_WHERE", 0, false},
		{"TestDMLRuleUpdateDeleteNoWhereNotTriggeredWhenHasWhere/delete", `DELETE FROM users WHERE id=1`, "PG.DML_WITHOUT_WHERE", 0, false},
		{"TestDMLRuleUpdateDeleteNoWhereNotTriggeredForJoinedDMLWithWhere/update", `UPDATE users u SET name='active' FROM orders o WHERE u.id=o.user_id AND o.id=1`, "PG.DML_WITHOUT_WHERE", 0, false},
		{"TestDMLRuleUpdateDeleteNoWhereNotTriggeredForJoinedDMLWithWhere/delete", `DELETE FROM users u USING orders o WHERE u.id=o.user_id AND o.id=1`, "PG.DML_WITHOUT_WHERE", 0, false},
		{"TestDMLRuleUpdateDeleteNoWhereCanBeDisabled", `DELETE FROM users`, "PG.DML_WITHOUT_WHERE", 0, true},
		{"TestGroupByOrderByRuleGroupByNoOrderByTriggered", `SELECT a,sum(c) FROM t GROUP BY a`, "PG.GROUP_BY_WITHOUT_ORDER", 1, false},
		{"TestGroupByOrderByRuleGroupByNoOrderByNotTriggeredWithOrderBy", `SELECT a,sum(c) FROM t GROUP BY a ORDER BY a`, "PG.GROUP_BY_WITHOUT_ORDER", 0, false},
		{"TestGroupByOrderByRuleGroupByNoOrderByCanBeDisabled", `SELECT a,sum(c) FROM t GROUP BY a`, "PG.GROUP_BY_WITHOUT_ORDER", 0, true},
		{"TestGroupByOrderByRuleGroupByNoOrderByNotTriggeredWithoutGroupBy", `SELECT a FROM t ORDER BY a`, "PG.GROUP_BY_WITHOUT_ORDER", 0, false},
		{"TestGroupByOrderByRuleGroupByConstOrOrdinalTriggeredByConstant", `SELECT a FROM t GROUP BY 'x'`, "PG.GROUP_BY_CONSTANT_OR_ORDINAL", 1, false},
		{"TestGroupByOrderByRuleGroupByConstOrOrdinalTriggeredByOrdinal", `SELECT a,b FROM t GROUP BY 1`, "PG.GROUP_BY_CONSTANT_OR_ORDINAL", 1, false},
		{"TestGroupByOrderByRuleGroupByConstOrOrdinalNotTriggeredByColumn", `SELECT a FROM t GROUP BY a`, "PG.GROUP_BY_CONSTANT_OR_ORDINAL", 0, false},
		{"TestGroupByOrderByRuleGroupByConstOrOrdinalCanBeDisabled", `SELECT a FROM t GROUP BY 1`, "PG.GROUP_BY_CONSTANT_OR_ORDINAL", 0, true},
		{"TestGroupByOrderByRuleOrderByConstItemTriggeredByConstant", `SELECT a FROM t ORDER BY 'x'`, "PG.ORDER_BY_CONSTANT", 1, false},
		{"TestGroupByOrderByRuleOrderByConstItemNotTriggeredByColumn", `SELECT a FROM t ORDER BY a`, "PG.ORDER_BY_CONSTANT", 0, false},
		{"TestGroupByOrderByRuleOrderByConstItemCanBeDisabled", `SELECT a FROM t ORDER BY 'x'`, "PG.ORDER_BY_CONSTANT", 0, true},
		{"TestGroupByOrderByRuleOrderByMixedAscDescTriggered", `SELECT a FROM t ORDER BY a ASC,b DESC`, "PG.MIXED_ORDER_DIRECTIONS", 1, false},
		{"TestGroupByOrderByRuleOrderByMixedAscDescTriggeredByImplicitAsc", `SELECT a FROM t ORDER BY a,b DESC`, "PG.MIXED_ORDER_DIRECTIONS", 1, false},
		{"TestGroupByOrderByRuleOrderByMixedAscDescNotTriggeredBySameDirection", `SELECT a FROM t ORDER BY a DESC,b DESC`, "PG.MIXED_ORDER_DIRECTIONS", 0, false},
		{"TestGroupByOrderByRuleOrderByMixedAscDescCanBeDisabled", `SELECT a FROM t ORDER BY a ASC,b DESC`, "PG.MIXED_ORDER_DIRECTIONS", 0, true},
	} {
		t.Run(tc.source, func(t *testing.T) {
			statement, err := parser.Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			policy := DefaultRulePolicy()
			if tc.disabled {
				policy.DisabledRules[tc.rule] = true
			}
			got := NewDefaultRegistryWithPolicies(policy, analysis.DefaultDiagnosticPolicy()).Analyze(&AnalyzeContext{Statement: statement, Language: "en"})
			count := 0
			for _, issue := range got {
				if issue.Rule == tc.rule {
					count++
					if issue.Source != analysis.IssueSourceAST || issue.Location == nil {
						t.Fatalf("stable AST contract: %+v", issue)
					}
					if tc.rule == "PG.DML_WITHOUT_WHERE" && issue.Table != "users" {
						t.Fatal("DML target was not users")
					}
					for _, suggestion := range issue.Suggestions {
						if suggestion.Action != nil {
							t.Fatal("unproven rewrite")
						}
					}
				}
			}
			if count != tc.count {
				t.Fatalf("%s count=%d want%d", tc.rule, count, tc.count)
			}
			if tc.rule == "PG.ORDER_BY_CONSTANT" && rules(got)["PG.ORDER_BY_EXPRESSION"] != 0 {
				t.Fatal("constant order duplicated as expression diagnosis")
			}
		})
	}
	t.Run("TestDMLRuleInsertRequireColumnsNotTriggeredForInsertSet", func(t *testing.T) {
		statement, err := parser.Parse(`INSERT INTO users SET id=1,name='alice'`)
		var syntax *parser.SyntaxError
		if statement != nil || !errors.As(err, &syntax) {
			t.Fatalf("MySQL INSERT SET must be rejected: %v", err)
		}
	})
}
