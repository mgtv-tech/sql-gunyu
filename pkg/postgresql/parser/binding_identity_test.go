package parser

import (
	"reflect"
	"strings"
	"testing"
)

func TestColumnIdentityChains(t *testing.T) {
	for _, tc := range []struct {
		name, sql, outer, column, schema, table, base string
		safe                                          bool
	}{
		{"table_alias", `SELECT u.id FROM users u WHERE u.name='test'`, "u", "id", "", "users", "id", true},
		{"alias_matches_other_table", `SELECT orders.id FROM users orders`, "orders", "id", "", "users", "id", true},
		{"base_schema", `SELECT d.uid FROM (SELECT x.user_id AS uid FROM (SELECT mydb.users.id AS user_id FROM mydb.users) x) d`, "d", "uid", "mydb", "users", "id", true},
		{"left_joined_projection", `SELECT d.total,c.name FROM (SELECT o.amount AS total FROM orders o) d JOIN customers c ON d.total=c.id`, "d", "total", "", "orders", "amount", true},
		{"right_joined_projection", `SELECT d.total,c.name FROM (SELECT o.amount AS total FROM orders o) d JOIN customers c ON d.total=c.id`, "c", "name", "", "customers", "name", true},
		{"sibling_alias_left", `SELECT a.id,b.name FROM (SELECT t.id FROM users t) a JOIN (SELECT t.name FROM products t) b ON a.id=b.name`, "a", "id", "", "users", "id", true},
		{"sibling_alias_right", `SELECT a.id,b.name FROM (SELECT t.id FROM users t) a JOIN (SELECT t.name FROM products t) b ON a.id=b.name`, "b", "name", "", "products", "name", true},
		{"aggregate_not_direct", `SELECT t.total FROM (SELECT SUM(amount) AS total FROM orders) t`, "t", "total", "", "", "", false},
		{"unknown_not_guessed", `SELECT missing.id FROM users u`, "missing", "id", "", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			input := ColumnReference{Relation: Identifier{Value: tc.outer}, Column: Identifier{Value: tc.column}, QueryBlockID: 0}
			got, ok := s.DirectColumnProvenance(input)
			if ok != tc.safe {
				t.Fatalf("direct proof=%v want=%v (%+v)", ok, tc.safe, got)
			}
			if !ok {
				return
			}
			var physical []RelationRef
			for _, r := range s.Relations {
				name := r.Alias.Value
				if name == "" {
					name = r.Name.Value
				}
				if r.QueryBlockID == got.QueryBlockID && name == got.Relation.Value {
					physical = append(physical, r)
				}
			}
			if len(physical) != 1 || physical[0].Schema.Value != tc.schema || physical[0].Name.Value != tc.table || got.Column.Value != tc.base {
				t.Fatalf("physical lineage=%+v column=%+v", physical, got)
			}
			if input.Relation.Value != tc.outer || input.Column.Value != tc.column {
				t.Fatal("proof mutated source identity")
			}
		})
	}
}

func TestSourceAndCorrelation(t *testing.T) {
	const text = `SELECT e.score FROM employees e WHERE e.score > (SELECT AVG(e2.score) FROM employees e2 WHERE e2.department = e.department)`
	s, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	if s.SQL != text || s.Location.StartOffset != 0 || s.Location.EndOffset != len(text) || len(s.QueryBlocks) != 2 || s.QueryBlocks[1].ParentID != 0 {
		t.Fatalf("source/query-block loss: %+v", s.QueryBlocks)
	}
	innerFound := false
	for _, p := range s.Predicates {
		if p.ColumnComparison && p.Column.Relation.Value == "e2" && p.RightColumn.Relation.Value == "e" {
			innerFound = true
			if p.Column.QueryBlockID != 1 || p.RightColumn.QueryBlockID != 1 {
				t.Fatalf("correlated operand occurrence scope=%+v", p)
			}
			for _, ref := range []ColumnReference{p.Column, p.RightColumn} {
				loc := ref.Location
				if loc.StartOffset <= 0 || loc.EndOffset > len(text) || text[loc.StartOffset:loc.EndOffset] != ref.Relation.Value+"."+ref.Column.Value {
					t.Fatalf("column source position=%+v", ref)
				}
			}
		}
	}
	if !innerFound {
		t.Fatal("correlated predicate was lost")
	}
	for _, call := range s.FunctionCalls {
		if call.Name == "avg" {
			got, ok := s.FunctionCallSQL(call)
			if !ok || !strings.EqualFold(got, "AVG(e2.score)") {
				t.Fatalf("nested expression source=%q proof=%v", got, ok)
			}
			return
		}
	}
	t.Fatal("scalar subquery aggregate lost")
}

func TestRelationAndPredicateOwnership(t *testing.T) {
	for _, tc := range []struct {
		sql        string
		relations  map[int]int
		predicates map[int]int
	}{
		{`SELECT * FROM t1`, map[int]int{0: 1}, map[int]int{}},
		{`SELECT * FROM t1 JOIN t2 ON t1.id=t2.id`, map[int]int{0: 2}, map[int]int{0: 1}},
		{`SELECT * FROM t1 JOIN t2 ON t1.id=t2.id JOIN t3 ON t1.id=t3.id`, map[int]int{0: 3}, map[int]int{0: 2}},
		{`SELECT * FROM t1 JOIN t2 ON t1.id=t2.id JOIN t3 ON t1.id=t3.id JOIN t4 ON t1.id=t4.id`, map[int]int{0: 4}, map[int]int{0: 3}},
		{`SELECT * FROM t1 JOIN t2 ON t1.id=t2.id WHERE t1.email<>'XXX'`, map[int]int{0: 2}, map[int]int{0: 2}},
		{`SELECT * FROM (SELECT * FROM t1 WHERE t1.email<>'XXX') t1 WHERE t1.email<>'XXX'`, map[int]int{1: 1}, map[int]int{0: 1, 1: 1}},
		{`SELECT * FROM t1 WHERE t1.email<>'XXX'`, map[int]int{0: 1}, map[int]int{0: 1}},
		{`SELECT * FROM (SELECT * FROM t1) t1 WHERE t1.email<>'XXX'`, map[int]int{1: 1}, map[int]int{0: 1}},
		{`SELECT * FROM (SELECT t12.id FROM (SELECT t1.id FROM (SELECT id FROM t1) t1 JOIN (SELECT id FROM t2) t2 ON t1.id=t2.id) t12 JOIN t2 ON t12.id=t2.id) tt JOIN users ON tt.id=users.id`, map[int]int{0: 1, 1: 1, 3: 1, 4: 1}, map[int]int{0: 1, 1: 1, 2: 1}},
		{`SELECT * FROM (SELECT t12.id FROM (SELECT id FROM t1 UNION SELECT id FROM t2) t12 JOIN t2 ON t12.id=t2.id) tt JOIN users ON tt.id=users.id`, map[int]int{0: 1, 1: 1, 3: 1, 4: 1}, map[int]int{0: 1, 1: 1}},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			s, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			relations := map[int]int{}
			predicates := map[int]int{}
			for _, r := range s.Relations {
				relations[r.QueryBlockID]++
			}
			for _, p := range s.Predicates {
				predicates[p.Column.QueryBlockID]++
			}
			if !reflect.DeepEqual(relations, tc.relations) || !reflect.DeepEqual(predicates, tc.predicates) {
				t.Fatalf("physical ownership=%v predicates=%v; want %v/%v", relations, predicates, tc.relations, tc.predicates)
			}
		})
	}
}

func TestUnresolvedAndQuotedNamespace(t *testing.T) {
	s, err := Parse(`SELECT * FROM "a.b".c JOIN a."b.c" ON true JOIN "Users" u ON true`)
	if err != nil {
		t.Fatal(err)
	}
	catalog := []RelationMetadata{{OID: 1, Schema: "a.b", Name: "c"}, {OID: 2, Schema: "a", Name: "b.c"}, {OID: 3, Schema: "public", Name: "Users"}}
	b, err := Bind(s, catalog, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Relations) != 3 || b.Relations[0].OID != 1 || b.Relations[1].OID != 2 || b.Relations[2].OID != 3 || s.Relations[2].Schema.Value != "" || s.Relations[2].Name.Value != "Users" {
		t.Fatalf("namespace identity=%+v", b.Relations)
	}
	if _, err := Bind(s, catalog, nil); err == nil {
		t.Fatal("unresolved schema invented from sibling explicit schema")
	}
}
