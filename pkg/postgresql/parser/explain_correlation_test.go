package parser

import "testing"

func TestExplainCorrelatedProvenanceBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, sql, alias, column string
		safe                     bool
	}{
		{"qualified parent", `SELECT u.id FROM users u WHERE EXISTS(SELECT 1 FROM orders o WHERE o.user_id=u.id)`, "u", "id", true},
		{"derived shadow", `SELECT d.id FROM users d WHERE EXISTS(SELECT 1 FROM (SELECT amount FROM orders LIMIT 3)d WHERE d.amount>50)`, "d", "amount", false},
		{"CTE shadow", `SELECT d.id FROM users d WHERE EXISTS(WITH q AS MATERIALIZED(SELECT amount FROM orders) SELECT 1 FROM q d WHERE d.amount>50)`, "d", "amount", false},
		{"function source shadow", `SELECT u.id FROM users u WHERE EXISTS(SELECT 1 FROM generate_series(1,2) AS u(id) WHERE u.id=1)`, "u", "id", false},
		{"unnest source shadow", `SELECT u.id FROM users u WHERE EXISTS(SELECT 1 FROM unnest(ARRAY[1,2]) AS u(id) WHERE u.id=1)`, "u", "id", false},
		{"tablefunc source shadow", `SELECT u.id FROM users u WHERE EXISTS(SELECT 1 FROM XMLTABLE('/rows/row' PASSING ('<rows/>'::xml) COLUMNS id int PATH '@id') AS u WHERE u.id=1)`, "u", "id", false},
		{"unknown default source blocks parent", `SELECT u.id FROM users u WHERE EXISTS(SELECT 1 FROM generate_series(1,2) WHERE u.id=1)`, "u", "id", false},
		{"known function alias permits distinct correlation", `SELECT u.id FROM users u WHERE EXISTS(SELECT 1 FROM generate_series(1,2) AS f(id) WHERE u.id=1)`, "u", "id", true},
		{"unqualified parent forbidden", `SELECT u.id FROM users u WHERE EXISTS(SELECT 1 FROM orders o WHERE id=1)`, "", "id", true},
		{"nonlateral derived does not see parent", `SELECT u.id FROM users u CROSS JOIN(SELECT u.id FROM orders o)d`, "u", "id", false},
		{"lateral preceding source", `SELECT u.id FROM users u JOIN LATERAL(SELECT u.id FROM orders o)d ON true`, "u", "id", true},
		{"lateral later sibling forbidden", `SELECT u.id FROM LATERAL(SELECT u.id FROM orders o)d CROSS JOIN users u`, "u", "id", false},
		{"lateral right join forbidden", `SELECT u.id FROM users u RIGHT JOIN LATERAL(SELECT u.id FROM orders o)d ON true`, "u", "id", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			block := -1
			for _, b := range s.QueryBlocks {
				if b.Origin == QueryBlockSubLink || b.Origin == QueryBlockDerived {
					block = b.ID
					break
				}
			}
			if block < 0 {
				t.Fatal("nested block missing")
			}
			ref, ok := s.DirectColumnProvenance(ColumnReference{Relation: Identifier{Value: tc.alias}, Column: Identifier{Value: tc.column}, QueryBlockID: block})
			if ok != tc.safe {
				t.Fatalf("provenance=%+v safe=%v want=%v", ref, ok, tc.safe)
			}
			if ok && tc.alias == "u" && (ref.QueryBlockID != 0 || ref.Relation.Value != "u") {
				t.Fatalf("correlation crossed wrong block=%+v", ref)
			}
			if ok && tc.alias == "" && (ref.QueryBlockID != block || ref.Relation.Value != "o") {
				t.Fatalf("unqualified local source changed=%+v", ref)
			}
		})
	}
}

func TestExplainUsingDoesNotInferFunctionColumns(t *testing.T) {
	for _, sql := range []string{
		`SELECT * FROM users u JOIN generate_series(1,2) AS f(id) USING(id)`,
		`SELECT * FROM users u JOIN XMLTABLE('/rows/row' PASSING ('<rows/>'::xml) COLUMNS id int PATH '@id') AS f USING(id)`,
	} {
		s, err := Parse(sql)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.DirectUsingComparisons(); len(got) != 0 {
			t.Fatalf("USING invented physical function keys=%+v", got)
		}
	}
}
