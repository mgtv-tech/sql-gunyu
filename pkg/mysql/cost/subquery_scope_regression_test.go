package cost

import "testing"

func TestSubqueryCorrelationRespectsRelationOccurrence(t *testing.T) {
	for _, tc := range []struct {
		name, sql  string
		correlated bool
	}{
		{"independent_self_reference", "SELECT e.id FROM employees e WHERE e.id IN (SELECT e2.id FROM employees e2 WHERE e2.score > 10)", false},
		{"correlated_self_reference", "SELECT e.id FROM employees e WHERE e.id IN (SELECT e2.id FROM employees e2 WHERE e2.department = e.department AND e2.score > 10)", true},
		{"shadowed_alias", "SELECT e.id FROM employees e WHERE e.id IN (SELECT e.id FROM employees e WHERE e.score > 10)", false},
		{"unqualified_inner_column", "SELECT e.id FROM employees e WHERE e.id IN (SELECT e2.id FROM employees e2 WHERE score > 10)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmt, root := buildCorrelatedSubqueryTestQuery(t, tc.sql)
			query, err := BuildLogicalQuery(stmt, root)
			if err != nil {
				t.Fatal(err)
			}
			if len(query.Subqueries) != 1 || query.Subqueries[0].Correlated != tc.correlated {
				t.Fatalf("unexpected correlation classification: %+v", query.Subqueries)
			}
			if !tc.correlated && len(query.Subqueries[0].Correlations) != 0 {
				t.Fatal("independent subquery acquired correlation keys")
			}
		})
	}
}
