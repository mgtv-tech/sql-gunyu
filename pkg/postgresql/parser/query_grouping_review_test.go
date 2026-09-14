package parser

import "testing"

func TestQueryGroupingReviewRetainsScopedCandidates(t *testing.T) {
	sql := `SELECT tenant_id, status, count(*)
FROM events
WHERE tenant_id = 7
GROUP BY tenant_id, status
HAVING status = 'open' AND count(*) > 1`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	if len(statement.QueryGroupingFacts) != 2 {
		t.Fatalf("facts=%#v", statement.QueryGroupingFacts)
	}

	redundant, having := statement.QueryGroupingFacts[0], statement.QueryGroupingFacts[1]
	if redundant.Kind != QueryGroupingRedundantEquality || redundant.QueryBlockID != 0 || redundant.Clause != "GROUP_BY" ||
		redundant.Column.Column.Value != "tenant_id" || redundant.PredicateColumn.Column.Value != "tenant_id" ||
		redundant.Operator != "=" || redundant.OperatorSchema != "" || redundant.ValueType != "integer" || redundant.ValueExplicit ||
		redundant.Location.StartOffset != 76 || redundant.Location.EndOffset != 85 {
		t.Fatalf("redundant fact=%#v", redundant)
	}
	if having.Kind != QueryGroupingHavingRowFilter || having.QueryBlockID != 0 || having.Clause != "HAVING" ||
		having.Column.Column.Value != "status" || having.Operator != "=" || having.OperatorSchema != "" || having.ValueType != "unknown" ||
		having.Location.StartOffset != 101 || having.Location.EndOffset != 107 {
		t.Fatalf("having fact=%#v", having)
	}
}

func TestQueryGroupingReviewDoesNotInferAcrossBlocks(t *testing.T) {
	statement, err := Parse(`SELECT id FROM events WHERE id = 7 AND id IN (SELECT id FROM events GROUP BY id, status)`)
	if err != nil {
		t.Fatal(err)
	}
	if len(statement.QueryGroupingFacts) != 0 {
		t.Fatalf("cross-block facts=%#v", statement.QueryGroupingFacts)
	}

	statement, err = Parse(`SELECT * FROM (SELECT id, status FROM events WHERE id = 7 GROUP BY id, status HAVING status = 'open') q`)
	if err != nil {
		t.Fatal(err)
	}
	if len(statement.QueryGroupingFacts) != 2 {
		t.Fatalf("nested facts=%#v", statement.QueryGroupingFacts)
	}
	for _, fact := range statement.QueryGroupingFacts {
		if fact.QueryBlockID == 0 {
			t.Fatalf("fact escaped nested block: %#v", fact)
		}
	}
}

func TestQueryGroupingReviewSemanticBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"sole fixed key changes empty input", `SELECT id, count(*) FROM events WHERE id = 7 GROUP BY id`},
		{"global aggregate", `SELECT count(*) FROM events HAVING count(*) > 0`},
		{"empty grouping set", `SELECT count(*) FROM events GROUP BY ()`},
		{"rollup", `SELECT id, status, count(*) FROM events WHERE id = 7 GROUP BY ROLLUP(id, status) HAVING id = 7`},
		{"cube", `SELECT id, status, count(*) FROM events WHERE id = 7 GROUP BY CUBE(id, status) HAVING id = 7`},
		{"grouping sets", `SELECT id, status, count(*) FROM events WHERE id = 7 GROUP BY GROUPING SETS ((id), (status)) HAVING id = 7`},
		{"left outer join", `SELECT e.id, a.id, count(*) FROM events e LEFT JOIN accounts a ON a.id = e.id WHERE e.id = 7 GROUP BY e.id, a.id HAVING e.id = 7`},
		{"right outer join", `SELECT e.id, a.id, count(*) FROM events e RIGHT JOIN accounts a ON a.id = e.id WHERE e.id = 7 GROUP BY e.id, a.id HAVING e.id = 7`},
		{"full outer join", `SELECT e.id, a.id, count(*) FROM events e FULL JOIN accounts a ON a.id = e.id WHERE e.id = 7 GROUP BY e.id, a.id HAVING e.id = 7`},
		{"where OR", `SELECT id, status, count(*) FROM events WHERE id = 7 OR status = 'open' GROUP BY id, status`},
		{"where NOT", `SELECT id, status, count(*) FROM events WHERE NOT (id = 7) GROUP BY id, status`},
		{"where NULL equality", `SELECT id, status, count(*) FROM events WHERE id = NULL GROUP BY id, status`},
		{"where typed NULL equality", `SELECT id, status, count(*) FROM events WHERE id = NULL::integer GROUP BY id, status`},
		{"where range is not fixed", `SELECT id, status, count(*) FROM events WHERE id >= 7 GROUP BY id, status`},
		{"where null safe operator", `SELECT id, status, count(*) FROM events WHERE id IS NOT DISTINCT FROM 7 GROUP BY id, status`},
		{"where volatile value", `SELECT id, status, count(*) FROM events WHERE id = random() GROUP BY id, status`},
		{"volatile grouping key", `SELECT random(), status, count(*) FROM events WHERE status = 'open' GROUP BY random(), status`},
		{"where column expression", `SELECT id, status, count(*) FROM events WHERE id::text = '7' GROUP BY id, status`},
		{"having aggregate", `SELECT id, count(*) FROM events GROUP BY id HAVING count(*) > 1`},
		{"having volatile", `SELECT id, count(*) FROM events GROUP BY id HAVING random() > 0.5`},
		{"having OR", `SELECT id, status, count(*) FROM events GROUP BY id, status HAVING id = 7 OR status = 'open'`},
		{"having NOT", `SELECT id, count(*) FROM events GROUP BY id HAVING NOT (id = 7)`},
		{"having NULL equality", `SELECT id, count(*) FROM events GROUP BY id HAVING id = NULL`},
		{"having null test outside supported comparison", `SELECT id, count(*) FROM events GROUP BY id HAVING id IS NULL`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if len(statement.QueryGroupingFacts) != 0 {
				t.Fatalf("facts=%#v", statement.QueryGroupingFacts)
			}
		})
	}
}

func TestQueryGroupingReviewRetainsQualifiedOperatorIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, schema string
	}{
		{"builtin", "pg_catalog"},
		{"custom", "custom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := Parse(`SELECT id, status, count(*) FROM events WHERE id OPERATOR(` + tc.schema + `.=) 7 GROUP BY id, status HAVING status OPERATOR(` + tc.schema + `.=) 'open'`)
			if err != nil {
				t.Fatal(err)
			}
			if len(statement.QueryGroupingFacts) != 2 {
				t.Fatalf("facts=%#v", statement.QueryGroupingFacts)
			}
			for _, fact := range statement.QueryGroupingFacts {
				if fact.Operator != "=" || fact.OperatorSchema != tc.schema {
					t.Fatalf("operator identity=%#v", fact)
				}
			}
		})
	}
}

func TestQueryGroupingReviewHavingColumnComparison(t *testing.T) {
	statement, err := Parse(`SELECT tenant_id, id, count(*) FROM events GROUP BY tenant_id, id HAVING tenant_id = id`)
	if err != nil {
		t.Fatal(err)
	}
	if len(statement.QueryGroupingFacts) != 1 {
		t.Fatalf("facts=%#v", statement.QueryGroupingFacts)
	}
	fact := statement.QueryGroupingFacts[0]
	if fact.Kind != QueryGroupingHavingRowFilter || fact.Column.Column.Value != "tenant_id" || fact.PeerColumn.Column.Value != "id" || fact.ValueType != "" {
		t.Fatalf("fact=%#v", fact)
	}
}
