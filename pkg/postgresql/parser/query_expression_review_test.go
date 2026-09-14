package parser

import "testing"

func TestQueryExpressionReviewFactsPreserveScopeAndSource(t *testing.T) {
	statement, err := Parse(`SELECT e.id AS value, e.name AS value, pg_catalog.count(e.optional), pg_catalog.sum(e.amount)
FROM events e, owners o JOIN teams t ON t.id=o.team_id
WHERE (e.id=1 OR 2=e.id) AND e.created_at >= '01/02/2024'
AND EXISTS (SELECT 1 AS value, 2 AS value FROM audit a, users u JOIN roles r ON r.id=u.role_id)`)
	if err != nil {
		t.Fatal(err)
	}
	counts := make(map[QueryExpressionFactKind]int)
	for _, fact := range statement.QueryExpressionFacts {
		counts[fact.Kind]++
		if fact.Location.EndOffset <= fact.Location.StartOffset || fact.Location.Line < 1 || fact.Location.Column < 1 {
			t.Fatalf("invalid source location: %#v", fact)
		}
	}
	want := map[QueryExpressionFactKind]int{
		QueryExpressionORScalarArray: 1, QueryExpressionMixedJoin: 2,
		QueryExpressionDuplicateAlias: 2, QueryExpressionDateLiteral: 1,
		QueryExpressionCountColumn: 1, QueryExpressionSumResult: 1,
	}
	for kind, count := range want {
		if counts[kind] != count {
			t.Fatalf("%s count=%d want=%d; facts=%#v", kind, counts[kind], count, statement.QueryExpressionFacts)
		}
	}
	var candidate QueryExpressionFact
	for _, fact := range statement.QueryExpressionFacts {
		if fact.Kind == QueryExpressionORScalarArray {
			candidate = fact
		}
	}
	if candidate.QueryBlockID != 0 || candidate.Clause != "WHERE" || candidate.Column.Relation.Value != "e" || candidate.Column.Column.Value != "id" || len(candidate.OperandTypes) != 2 {
		t.Fatalf("OR fact=%#v", candidate)
	}
	for _, fact := range statement.QueryExpressionFacts {
		if fact.Kind == QueryExpressionDuplicateAlias && fact.QueryBlockID == 0 && fact.Alias.Value != "value" {
			t.Fatalf("alias fact=%#v", fact)
		}
	}
}

func TestQueryExpressionReviewRejectsUnsafeShapes(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		kind      QueryExpressionFactKind
		want      int
	}{
		{"two equality boundary", `SELECT id FROM events WHERE id=1 OR id=2`, QueryExpressionORScalarArray, 1},
		{"different columns", `SELECT id FROM events WHERE id=1 OR owner_id=2`, QueryExpressionORScalarArray, 0},
		{"non equality branch", `SELECT id FROM events WHERE id=1 OR id>2`, QueryExpressionORScalarArray, 0},
		{"function value", `SELECT id FROM events WHERE id=f() OR id=2`, QueryExpressionORScalarArray, 0},
		{"schema-qualified operator", `SELECT id FROM events WHERE id OPERATOR(public.=) 1 OR id OPERATOR(public.=) 2`, QueryExpressionORScalarArray, 0},
		{"pg_catalog operator", `SELECT id FROM events WHERE id OPERATOR(pg_catalog.=) 1 OR id OPERATOR(pg_catalog.=) 2`, QueryExpressionORScalarArray, 1},
		{"null equality", `SELECT id FROM events WHERE id=NULL OR id=2`, QueryExpressionORScalarArray, 0},
		{"explicit join only", `SELECT a.id FROM a JOIN b ON a.id=b.id`, QueryExpressionMixedJoin, 0},
		{"comma only", `SELECT a.id FROM a,b WHERE a.id=b.id`, QueryExpressionMixedJoin, 0},
		{"mixed join", `SELECT a.id FROM a,b JOIN c ON b.id=c.id`, QueryExpressionMixedJoin, 1},
		{"different aliases", `SELECT id AS value, name AS label FROM events`, QueryExpressionDuplicateAlias, 0},
		{"duplicate aliases", `SELECT id AS value, name AS value FROM events`, QueryExpressionDuplicateAlias, 1},
		{"discarded union labels", `SELECT id AS x, owner_id AS y FROM events UNION ALL SELECT id AS z, amount AS z FROM events`, QueryExpressionDuplicateAlias, 0},
		{"leftmost union labels", `SELECT id AS z, owner_id AS z FROM events UNION ALL SELECT id AS x, amount AS y FROM events`, QueryExpressionDuplicateAlias, 1},
		{"quoted alias case distinct", `SELECT id AS value, name AS "Value" FROM events`, QueryExpressionDuplicateAlias, 0},
		{"aliases isolated by block", `SELECT id AS value, (SELECT id AS value FROM owners) FROM events`, QueryExpressionDuplicateAlias, 0},
		{"unknown date literal", `SELECT id FROM events WHERE created_at='2024-01-02'`, QueryExpressionDateLiteral, 1},
		{"typed date literal", `SELECT id FROM events WHERE created_at=DATE '2024-01-02'`, QueryExpressionDateLiteral, 0},
		{"nonliteral date expression", `SELECT id FROM events WHERE created_at=current_date`, QueryExpressionDateLiteral, 0},
		{"qualified count", `SELECT pg_catalog.count(optional) FROM events`, QueryExpressionCountColumn, 1},
		{"unqualified count retained for resolution", `SELECT count(optional) FROM events`, QueryExpressionCountColumn, 1},
		{"count star", `SELECT count(*) FROM events`, QueryExpressionCountColumn, 0},
		{"count distinct", `SELECT pg_catalog.count(DISTINCT optional) FROM events`, QueryExpressionCountColumn, 1},
		{"qualified sum", `SELECT pg_catalog.sum(amount) FROM events`, QueryExpressionSumResult, 1},
		{"coalesced sum handled", `SELECT coalesce(pg_catalog.sum(amount), 0) FROM events`, QueryExpressionSumResult, 0},
		{"nullable coalesce fallback retained", `SELECT coalesce(pg_catalog.sum(amount), NULL::numeric) FROM events`, QueryExpressionSumResult, 1},
		{"window sum separate semantics", `SELECT pg_catalog.sum(amount) OVER () FROM events`, QueryExpressionSumResult, 0},
		{"update OR", `UPDATE events e SET amount=1 WHERE e.id=1 OR e.id=2`, QueryExpressionORScalarArray, 1},
		{"delete date", `DELETE FROM events e WHERE e.created_at<'2024-01-02'`, QueryExpressionDateLiteral, 1},
		{"merge join date", `MERGE INTO events e USING owners o ON e.created_at='2024-01-02' WHEN MATCHED THEN DO NOTHING`, QueryExpressionDateLiteral, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			got := 0
			for _, fact := range statement.QueryExpressionFacts {
				if fact.Kind == tc.kind {
					got++
				}
			}
			if got != tc.want {
				t.Fatalf("got=%d want=%d facts=%#v", got, tc.want, statement.QueryExpressionFacts)
			}
		})
	}
}

func TestQueryExpressionReviewDuplicateAliasExactLocation(t *testing.T) {
	for _, sql := range []string{
		`SELECT id AS value, name AS value FROM events`,
		`SELECT id AS "Value", coalesce(name, 'value') /* before alias */ AS "Value" FROM events`,
		`SELECT id AS value, (SELECT name FROM owners) value FROM events`,
	} {
		t.Run(sql, func(t *testing.T) {
			statement, err := Parse(sql)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, fact := range statement.QueryExpressionFacts {
				if fact.Kind != QueryExpressionDuplicateAlias {
					continue
				}
				found = true
				text := sql[fact.Location.StartOffset:fact.Location.EndOffset]
				if text != fact.Alias.Original || (text != "value" && text != `"Value"`) {
					t.Fatalf("alias source=%q fact=%#v", text, fact)
				}
			}
			if !found {
				t.Fatal("duplicate alias absent")
			}
		})
	}
}
