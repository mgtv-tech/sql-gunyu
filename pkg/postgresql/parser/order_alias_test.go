package parser

import "testing"

func TestOrderOutputAlias(t *testing.T) {
	for _, tc := range []struct {
		name, sql, relation, column string
		count                       int
	}{
		{"direct", `SELECT id AS user_id FROM users ORDER BY user_id`, "", "id", 1},
		{"qualified_output", `SELECT u.id AS user_id FROM users u ORDER BY user_id DESC NULLS LAST`, "u", "id", 1},
		{"quoted", `SELECT u."Id" AS "UserId" FROM users u ORDER BY "UserId"`, "u", "Id", 1},
		{"alias_precedes_physical", `SELECT u.id AS age FROM users u ORDER BY age`, "u", "id", 1},
		{"qualified_bypasses_alias", `SELECT u.id AS age FROM users u ORDER BY u.age`, "u", "age", 1},
		{"expression", `SELECT id+1 AS user_id FROM users ORDER BY user_id`, "", "", 0},
		{"ambiguous", `SELECT id AS same, age AS same FROM users ORDER BY same`, "", "", 0},
		{"wildcard_ambiguity", `SELECT *,id AS age FROM users ORDER BY age`, "", "", 0},
		{"custom_operator", `SELECT id FROM users ORDER BY id USING OPERATOR(public.<)`, "", "", 0},
		{"ordinal_unproved", `SELECT id AS user_id FROM users ORDER BY 1`, "", "", 0},
		{"implicit_aggregate_output", `SELECT sum(amount) FROM orders ORDER BY sum`, "", "", 0},
		{"implicit_window_output", `SELECT row_number() OVER () FROM orders ORDER BY row_number`, "", "", 0},
		{"implicit_case_output", `SELECT CASE WHEN id>1 THEN id END FROM orders ORDER BY "case"`, "", "", 0},
		{"direct_implicit_collision", `SELECT o.sum,sum(amount) FROM orders o GROUP BY o.sum ORDER BY sum`, "", "", 0},
		{"qualified_with_anonymous_output", `SELECT o.id+1 FROM orders o ORDER BY o.id`, "o", "id", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.OrderBy) != tc.count {
				t.Fatalf("order proof=%+v want=%d", s.OrderBy, tc.count)
			}
			if tc.count > 0 {
				got := s.OrderBy[0].Column
				if got.Column.Value != tc.column || got.Relation.Value != tc.relation || got.QueryBlockID != 0 {
					t.Fatalf("alias provenance=%+v", got)
				}
				loc := s.OrderByTerms[0].Location
				if loc.StartOffset <= 0 || loc.EndOffset > len(tc.sql) {
					t.Fatalf("source location=%+v", loc)
				}
			}
		})
	}
	s, err := Parse(`SELECT id AS user_id FROM users WHERE user_id=1 ORDER BY user_id`)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Predicates) != 1 || s.Predicates[0].Column.Column.Value != "user_id" || len(s.OrderBy) != 1 || s.OrderBy[0].Column.Column.Value != "id" {
		t.Fatalf("output alias leaked into WHERE: predicates=%+v order=%+v", s.Predicates, s.OrderBy)
	}
}
