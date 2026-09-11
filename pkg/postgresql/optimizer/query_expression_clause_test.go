package optimizer

import "testing"

func TestAggregateSemanticRulesRetainHavingAndOrderScope(t *testing.T) {
	for _, tc := range []struct {
		name, sql, rule, clause string
	}{
		{"count having", `SELECT e.owner_id FROM events e GROUP BY e.owner_id HAVING pg_catalog.count(e.optional)>0`, "PG.COUNT_NULLABLE_COLUMN", "HAVING"},
		{"sum order", `SELECT e.owner_id FROM events e GROUP BY e.owner_id ORDER BY pg_catalog.sum(e.amount)`, "PG.NULLABLE_SUM_RESULT", "ORDER_BY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := queryExpressionTestContext(t, tc.sql)
			rule := queryExpressionRule(t, tc.rule)
			issues := NewRegistry(rule).Analyze(ctx)
			if len(issues) != 1 || issues[0].Clause != tc.clause || issues[0].Location == nil || issues[0].Suggestions[0].Action != nil {
				t.Fatalf("issues=%#v facts=%#v", issues, ctx.Statement.QueryExpressionFacts)
			}
		})
	}
}
