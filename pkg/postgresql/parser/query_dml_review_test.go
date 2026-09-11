package parser

import "testing"

func TestQueryDMLReviewWindowLateralVolatileAndCTIDFacts(t *testing.T) {
	tests := []struct {
		name, sql, kind, function, clause string
		hasOrder, hasPartition, explicit  bool
		want                              int
	}{
		{name: "row_number without order", sql: `SELECT row_number() OVER () FROM events`, kind: string(QueryDMLWindow), function: "row_number", clause: "SELECT", want: 1},
		{name: "row_number with order", sql: `SELECT row_number() OVER (ORDER BY id) FROM events`, kind: string(QueryDMLWindow), function: "row_number", clause: "SELECT", hasOrder: true, want: 1},
		{name: "named window order", sql: `SELECT rank() OVER w FROM events WINDOW w AS (ORDER BY id)`, kind: string(QueryDMLWindow), function: "rank", clause: "SELECT", hasOrder: true, want: 1},
		{name: "last_value default frame", sql: `SELECT last_value(id) OVER (ORDER BY id) FROM events`, kind: string(QueryDMLWindow), function: "last_value", clause: "SELECT", hasOrder: true, want: 1},
		{name: "last_value explicit frame", sql: `SELECT last_value(id) OVER (ORDER BY id ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING) FROM events`, kind: string(QueryDMLWindow), function: "last_value", clause: "SELECT", hasOrder: true, explicit: true, want: 1},
		{name: "partitioned window", sql: `SELECT row_number() OVER (PARTITION BY tenant_id ORDER BY id) FROM events`, kind: string(QueryDMLWindow), function: "row_number", clause: "SELECT", hasOrder: true, hasPartition: true, want: 1},
		{name: "nested window isolated", sql: `SELECT id FROM events WHERE EXISTS (SELECT row_number() OVER () FROM events e)`, kind: string(QueryDMLWindow), function: "row_number", clause: "SELECT", want: 1},
		{name: "lateral subquery", sql: `SELECT e.id FROM events e CROSS JOIN LATERAL (SELECT 1) s`, kind: string(QueryDMLLateral), clause: "FROM", want: 1},
		{name: "comma lateral", sql: `SELECT e.id FROM events e, LATERAL (SELECT 1) s`, kind: string(QueryDMLLateral), clause: "FROM", want: 1},
		{name: "non-lateral subquery", sql: `SELECT e.id FROM events e JOIN (SELECT 1) s ON true`, kind: string(QueryDMLLateral), want: 0},
		{name: "random in where", sql: `SELECT id FROM events WHERE random() < 0.1`, kind: string(QueryDMLVolatileFilter), function: "random", clause: "WHERE", want: 1},
		{name: "pg_catalog random", sql: `SELECT id FROM events WHERE pg_catalog.random() < 0.1`, kind: string(QueryDMLVolatileFilter), function: "random", clause: "WHERE", want: 1},
		{name: "now is stable", sql: `SELECT id FROM events WHERE now() > created_at`, kind: string(QueryDMLVolatileFilter), want: 0},
		{name: "random in select", sql: `SELECT random() FROM events`, kind: string(QueryDMLVolatileFilter), want: 0},
		{name: "ctid projection", sql: `SELECT ctid FROM events`, kind: string(QueryDMLCTID), clause: "SELECT", want: 1},
		{name: "qualified ctid", sql: `SELECT e.id FROM events e WHERE e.ctid = '(0,1)'`, kind: string(QueryDMLCTID), clause: "WHERE", want: 1},
		{name: "ordinary column", sql: `SELECT id FROM events WHERE tenant_id = 1`, kind: string(QueryDMLCTID), want: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, fact := range statement.QueryDMLFacts {
				if string(fact.Kind) != tc.kind {
					continue
				}
				count++
				if tc.want == 0 {
					t.Fatalf("unexpected fact=%#v", fact)
				}
				if fact.Clause != tc.clause || fact.FunctionName != tc.function || fact.HasOrder != tc.hasOrder || fact.HasPartition != tc.hasPartition || fact.ExplicitFrame != tc.explicit || fact.Location.EndOffset <= fact.Location.StartOffset {
					t.Fatalf("fact=%#v", fact)
				}
			}
			if count != tc.want {
				t.Fatalf("count=%d facts=%#v", count, statement.QueryDMLFacts)
			}
		})
	}
}
