package optimizer

import "testing"

func TestQueryExpressionRulesDefaultRegistryIntegration(t *testing.T) {
	for _, tc := range []struct {
		rule, sql string
	}{
		{"PG.OR_TO_SCALAR_ARRAY_CANDIDATE", `SELECT e.id FROM events e WHERE e.id=1 OR e.id=2`},
		{"PG.MIXED_JOIN_SYNTAX", `SELECT e.id FROM events e, owners o JOIN teams t ON t.id=o.optional`},
		{"PG.DUPLICATE_OUTPUT_ALIAS", `SELECT e.id AS value, e.owner_id AS value FROM events e`},
		{"PG.DATE_LITERAL_IMPLICIT_CAST", `SELECT e.id FROM events e WHERE e.created_at='2024-01-02'`},
		{"PG.COUNT_NULLABLE_COLUMN", `SELECT pg_catalog.count(e.optional) FROM events e`},
		{"PG.NULLABLE_SUM_RESULT", `SELECT pg_catalog.sum(e.amount) FROM events e`},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			ctx := queryExpressionTestContext(t, tc.sql)
			count := 0
			for _, issue := range NewDefaultRegistry().Analyze(ctx) {
				if issue.Rule == tc.rule {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("default registry %s count=%d", tc.rule, count)
			}
		})
	}
}
