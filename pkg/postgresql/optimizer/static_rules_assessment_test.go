package optimizer

import (
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestAssessmentStaticRules(t *testing.T) {
	tests := []struct {
		name, sql string
		rule      Rule
		count     int
		clause    string
	}{
		{"group", "SELECT x FROM t GROUP BY x", groupByWithoutOrderRule{}, 1, "GROUP_BY"},
		{"ordered group", "SELECT x FROM t GROUP BY x ORDER BY x", groupByWithoutOrderRule{}, 0, ""},
		{"aggregate only", "SELECT count(*) FROM t", groupByWithoutOrderRule{}, 0, ""},
		{"nested group owns order", "SELECT * FROM (SELECT x FROM t GROUP BY x) s ORDER BY x", groupByWithoutOrderRule{}, 1, "GROUP_BY"},
		{"where expression", "SELECT a.id FROM a,b WHERE lower(name) = 'x'", unqualifiedWhereColumnRule{}, 1, "WHERE"},
		{"qualified where", "SELECT a.id FROM a,b WHERE a.name = 'x'", unqualifiedWhereColumnRule{}, 0, ""},
		{"single where", "SELECT id FROM a WHERE name = 'x'", unqualifiedWhereColumnRule{}, 0, ""},
		{"nested where isolated", "SELECT a.id FROM a,b WHERE EXISTS (SELECT 1 FROM c WHERE id = 1)", unqualifiedWhereColumnRule{}, 0, ""},
		{"using merged where", "SELECT id FROM a JOIN b USING(id) WHERE id = 1", unqualifiedWhereColumnRule{}, 0, ""},
		{"projection expression", "SELECT lower(name) FROM a,b", unqualifiedProjectionColumnRule{}, 1, "SELECT"},
		{"qualified projection", "SELECT lower(a.name) FROM a,b", unqualifiedProjectionColumnRule{}, 0, ""},
		{"natural merged projection", "SELECT id FROM a NATURAL JOIN b", unqualifiedProjectionColumnRule{}, 0, ""},
		{"derived relation count", "SELECT id FROM a, (SELECT 1 AS n) b", unqualifiedProjectionColumnRule{}, 1, "SELECT"},
		{"scalar projection", "SELECT 1 + (SELECT max(id) FROM b) FROM a", scalarSubqueryProjectionRule{}, 1, "SELECT"},
		{"scalar predicate excluded", "SELECT id FROM a WHERE id = (SELECT max(id) FROM b)", scalarSubqueryProjectionRule{}, 0, ""},
		{"exists projection excluded", "SELECT EXISTS (SELECT 1 FROM b) FROM a", scalarSubqueryProjectionRule{}, 0, ""},
		{"negative ilike", "SELECT id FROM a WHERE name NOT ILIKE 'x%'", negativePredicateRule{}, 1, "WHERE"},
		{"negative symmetric between", "SELECT id FROM a WHERE id NOT BETWEEN SYMMETRIC 1 AND 2", negativePredicateRule{}, 1, "WHERE"},
		{"negative join", "SELECT a.id FROM a JOIN b ON a.id NOT IN (1,2)", negativePredicateRule{}, 1, "JOIN_ON"},
		{"negative dml", "UPDATE a SET id = 1 WHERE id NOT BETWEEN 2 AND 3", negativePredicateRule{}, 1, "WHERE"},
		{"dml multi where", "UPDATE a SET id = b.id FROM b WHERE name = 'x'", unqualifiedWhereColumnRule{}, 1, "WHERE"},
		{"negative like", "SELECT id FROM a WHERE name NOT LIKE 'x%'", negativePredicateRule{}, 1, "WHERE"},
		{"negative in", "SELECT id FROM a WHERE id NOT IN (1,2)", negativePredicateRule{}, 1, "WHERE"},
		{"negative between", "SELECT id FROM a WHERE id NOT BETWEEN 1 AND 2", negativePredicateRule{}, 1, "WHERE"},
		{"negative subquery", "SELECT id FROM a WHERE id NOT IN (SELECT id FROM b)", negativePredicateRule{}, 1, "WHERE"},
		{"not in boolean", "SELECT id FROM a WHERE NOT (id IN (1,2))", negativePredicateRule{}, 1, "WHERE"},
		{"double negation", "SELECT id FROM a WHERE NOT (id NOT IN (1,2))", negativePredicateRule{}, 0, ""},
		{"positive between", "SELECT id FROM a WHERE id BETWEEN 1 AND 2", negativePredicateRule{}, 0, ""},
		{"not arbitrary any", "SELECT id FROM a WHERE NOT (id > ANY (SELECT id FROM b))", negativePredicateRule{}, 0, ""},
		{"comma product", "SELECT a.id FROM a,b", implicitCrossJoinRule{}, 1, "FROM"},
		{"comma aggregate product", "SELECT count(*) FROM a,b", implicitCrossJoinRule{}, 1, "FROM"},
		{"comma condition unknown", "SELECT a.id FROM a,b WHERE a.id=b.id", implicitCrossJoinRule{}, 0, ""},
		{"comma having unknown", "SELECT count(*) FROM a,b HAVING count(*) > 1", implicitCrossJoinRule{}, 0, ""},
		{"lateral product excluded", "SELECT a.id FROM a, LATERAL (SELECT a.id) s", implicitCrossJoinRule{}, 0, ""},
		{"guardless recursive", "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r) SELECT * FROM r", recursiveCTEWithoutGuardRule{}, 1, "WITH"},
		{"increment lower bound is not a guard", "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r WHERE n>0) SELECT * FROM r", recursiveCTEWithoutGuardRule{}, 1, "WITH"},
		{"decrement lower bound is a guard", "WITH RECURSIVE r(n) AS (SELECT 10 UNION ALL SELECT n-1 FROM r WHERE n>0) SELECT * FROM r", recursiveCTEWithoutGuardRule{}, 0, ""},
		{"ambiguous recursive step", "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT abs(n)+1 FROM r WHERE n<10) SELECT * FROM r", recursiveCTEWithoutGuardRule{}, 1, "WITH"},
		{"guarded recursive", "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r WHERE n<10) SELECT * FROM r", recursiveCTEWithoutGuardRule{}, 0, ""},
		{"outer limit not guard", "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r) SELECT * FROM r LIMIT 10", recursiveCTEWithoutGuardRule{}, 1, "WITH"},
		{"recursive keyword only", "WITH RECURSIVE r(n) AS (SELECT 1) SELECT * FROM r", recursiveCTEWithoutGuardRule{}, 0, ""},
		{"tautology not guard", "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r WHERE true) SELECT * FROM r", recursiveCTEWithoutGuardRule{}, 1, "WITH"},
		{"union dedup not termination", "WITH RECURSIVE r(n) AS (SELECT 1 UNION SELECT n+1 FROM r) SELECT * FROM r", recursiveCTEWithoutGuardRule{}, 1, "WITH"},
		{"cycle guard", "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r) CYCLE n SET cycled USING path SELECT * FROM r", recursiveCTEWithoutGuardRule{}, 0, ""},
		{"simple semi candidate", "SELECT a.id FROM a WHERE a.id IN (SELECT b.id FROM b)", subqueryToJoinCandidateRule{}, 1, "WHERE"},
		{"not in is not anti candidate", "SELECT a.id FROM a WHERE a.id NOT IN (SELECT b.id FROM b)", subqueryToJoinCandidateRule{}, 0, ""},
		{"or is not semi candidate", "SELECT a.id FROM a WHERE a.id IN (SELECT b.id FROM b) OR a.id = 1", subqueryToJoinCandidateRule{}, 0, ""},
		{"aggregate is not semi candidate", "SELECT a.id FROM a WHERE a.id IN (SELECT max(b.id) FROM b)", subqueryToJoinCandidateRule{}, 0, ""},
		{"limit is not semi candidate", "SELECT a.id FROM a WHERE a.id IN (SELECT b.id FROM b LIMIT 1)", subqueryToJoinCandidateRule{}, 0, ""},
		{"unqualified inner review without ownership claim", "SELECT a.id FROM a WHERE a.id IN (SELECT id FROM b)", subqueryToJoinCandidateRule{}, 1, "WHERE"},
		{"correlated inner excluded", "SELECT a.id FROM a WHERE a.id IN (SELECT a.id FROM b)", subqueryToJoinCandidateRule{}, 0, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := parser.Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if tc.rule.Requirements() != RequiresAST {
				t.Fatal("requires non-AST evidence")
			}
			issues := tc.rule.Analyze(&AnalyzeContext{Statement: statement, Language: "en"})
			if len(issues) != tc.count {
				t.Fatalf("got %d issues, want %d: %#v; facts=%#v", len(issues), tc.count, issues, statement.StaticAuditFacts)
			}
			wantSeverity := map[string]analysis.Severity{
				"PG.GROUP_BY_WITHOUT_ORDER":        analysis.SeverityNotice,
				"PG.UNQUALIFIED_WHERE_COLUMN":      analysis.SeverityNotice,
				"PG.UNQUALIFIED_PROJECTION_COLUMN": analysis.SeverityNotice,
				"PG.SCALAR_SUBQUERY_PROJECTION":    analysis.SeverityWarning,
				"PG.NEGATIVE_PREDICATE":            analysis.SeverityWarning,
				"PG.IMPLICIT_CROSS_JOIN":           analysis.SeverityError,
				"PG.RECURSIVE_CTE_WITHOUT_GUARD":   analysis.SeverityWarning,
				"PG.SUBQUERY_TO_JOIN_CANDIDATE":    analysis.SeverityInfo,
			}[tc.rule.Name()]
			for _, issue := range issues {
				if strings.HasPrefix(issue.Type, "UNQUALIFIED_") && (issue.Table != "" || issue.Schema != "") {
					t.Fatalf("unbound column attributed to table: %#v", issue)
				}
				if issue.Rule != tc.rule.Name() || issue.Source != analysis.IssueSourceAST || issue.Type != strings.TrimPrefix(issue.Rule, "PG.") || issue.Severity != wantSeverity || issue.Clause != tc.clause || issue.Location == nil || issue.Description.Text == "" || issue.Category == "" {
					t.Fatalf("semantic fields: %#v", issue)
				}
				if len(issue.Suggestions) != 1 || issue.Suggestions[0].Action != nil || issue.Suggestions[0].Reason == "" || issue.Suggestions[0].ID != tc.rule.SubRules()[0] {
					t.Fatalf("unsafe or incomplete suggestion: %#v", issue.Suggestions)
				}
			}
		})
	}
}
