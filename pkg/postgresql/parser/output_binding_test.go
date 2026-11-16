package parser

import (
	"reflect"
	"strings"
	"testing"
)

func outputCatalog() []RelationMetadata {
	return []RelationMetadata{
		{OID: 1, Schema: "public", Name: "users", Columns: []ColumnMetadata{{Name: "id", Number: 1}, {Name: "name", Number: 2}}},
		{OID: 2, Schema: "public", Name: "orders", Columns: []ColumnMetadata{{Name: "id", Number: 1}, {Name: "user_id", Number: 2}, {Name: "total", Number: 3}}},
	}
}
func bindOutput(t *testing.T, sql string, catalog []RelationMetadata) *BoundStatement {
	t.Helper()
	stmt, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := Bind(stmt, catalog, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	return bound
}
func TestWildcardOutputBinding(t *testing.T) {
	cases := []struct {
		name, sql string
		names     []string
		wild      []bool
	}{
		{"table", "SELECT * FROM users", []string{"id", "name"}, []bool{true, true}},
		{"qualified", "SELECT u.* FROM users u", []string{"id", "name"}, []bool{true, true}},
		{"mixed_sources", "SELECT u.*, o.id FROM users u, orders o", []string{"id", "name", "id"}, []bool{true, true, false}},
		{"derived", "SELECT * FROM (SELECT id AS user_id, name FROM users) t", []string{"user_id", "name"}, []bool{true, true}},
		{"nested", "SELECT * FROM (SELECT * FROM (SELECT id AS user_id,name AS user_name FROM users) i) o", []string{"user_id", "user_name"}, []bool{true, true}},
		{"expression", "SELECT *, 1+1 AS two FROM users", []string{"id", "name", "two"}, []bool{true, true, false}},
		{"join", "SELECT * FROM users u JOIN orders o ON u.id=o.user_id", []string{"id", "name", "id", "user_id", "total"}, []bool{true, true, true, true, true}},
		{"cte", "WITH q AS (SELECT id AS user_id,name FROM users) SELECT q.* FROM q", []string{"user_id", "name"}, []bool{true, true}},
		{"column_aliases", "SELECT u.* FROM users u(uid, uname)", []string{"uid", "uname"}, []bool{true, true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := bindOutput(t, tc.sql, outputCatalog())
			o := b.Outputs[0]
			if !o.Complete {
				t.Fatalf("incomplete: %+v", o)
			}
			names := []string{}
			for i, f := range o.Fields {
				names = append(names, f.Name)
				if f.FromWildcard != tc.wild[i] {
					t.Errorf("wildcard %d: %+v", i, f)
				}
				if f.OriginField == nil {
					t.Fatalf("missing source %d", i)
				}
			}
			if !reflect.DeepEqual(names, tc.names) {
				t.Fatalf("names=%v want=%v", names, tc.names)
			}
			if tc.name == "qualified" && o.Fields[0].Column.Original.Relation.Value != "u" {
				t.Fatal("lost alias")
			}
			if tc.name == "expression" && o.Fields[2].Column != nil {
				t.Fatal("expression fabricated physical column")
			}
			if tc.name == "nested" {
				f := o.Fields[0]
				if f.SourceField == nil || f.SourceField.SourceField == nil || f.Column.OID != 1 || f.Column.ActualName() != "id" {
					t.Fatalf("lost nested lineage: %+v", f)
				}
			}
			if tc.name == "table" && o.Fields[0].OriginField != o.Fields[1].OriginField {
				t.Fatal("wildcards do not point to same source")
			}
		})
	}
}
func TestDerivedAggregateOutputBinding(t *testing.T) {
	b := bindOutput(t, "SELECT t.total FROM (SELECT SUM(total) AS total FROM orders) t", outputCatalog())
	f := b.Outputs[0].Fields[0]
	if !b.Outputs[0].Complete || f.Name != "total" || f.Column == nil || !f.Column.Fixed || f.Column.Original.Relation.Value != "t" || f.Column.OID != 0 || f.SourceField == nil || f.SourceField.Column != nil {
		t.Fatalf("aggregate binding: %+v", f)
	}
	if _, ok := b.Statement.DirectColumnProvenance(f.Column.Original); ok {
		t.Fatal("aggregate output mistaken for physical direct projection")
	}
}

func TestCTEReferenceAliasesOverrideOnlyLeadingColumns(t *testing.T) {
	bound := bindOutput(t, "WITH c(a,b,k) AS (SELECT id, id AS k, name AS val FROM users) SELECT x.z, x.b, x.k FROM c AS x(z) WHERE x.k = '42'", outputCatalog())
	output := bound.Outputs[0]
	if !output.Complete || len(output.Fields) != 3 {
		t.Fatalf("incomplete CTE output: %+v", output)
	}
	for i, want := range []struct{ alias, column string }{{"z", "id"}, {"b", "id"}, {"k", "name"}} {
		field := output.Fields[i]
		if field.Name != want.alias || field.Column == nil || field.Column.OID != 1 || field.Column.ActualName() != want.column {
			t.Fatalf("field %d = %+v, want %s -> %s on users", i, field, want.alias, want.column)
		}
	}
	for _, predicate := range bound.Statement.Predicates {
		if predicate.Column.Relation.Value == "x" && predicate.Column.Column.Value == "k" {
			origin, ok := bound.Statement.DirectColumnProvenance(predicate.Column)
			if !ok || origin.Column.Value != "name" {
				t.Fatalf("origin = %+v, proven = %t", origin, ok)
			}
			return
		}
	}
	t.Fatal("missing x.k predicate")
}
func TestBoundColumnNameFallback(t *testing.T) {
	for _, fixed := range []bool{false, true} {
		c := BoundColumn{Original: ColumnReference{Column: Identifier{Value: "original"}}, Fixed: fixed}
		if c.ActualName() != "original" {
			t.Fatal(c)
		}
	}
	c := BoundColumn{Original: ColumnReference{Column: Identifier{Value: "alias"}}, Fixed: true, Name: "physical"}
	if c.ActualName() != "physical" {
		t.Fatal(c)
	}
}
func TestOutputBindingBoundaries(t *testing.T) {
	for _, sql := range []string{"SELECT id FROM users u,orders o", "SELECT missing FROM users", "SELECT u.id FROM users z", "SELECT * FROM users u JOIN orders o USING(id)", "SELECT * FROM generate_series(1,3) g"} {
		b := bindOutput(t, sql, outputCatalog())
		if b.Outputs[0].Complete {
			t.Fatalf("unproven output complete: %s %+v", sql, b.Outputs[0])
		}
	}
	cat := outputCatalog()
	cat[0].Columns = nil
	b := bindOutput(t, "SELECT * FROM users", cat)
	if b.Outputs[0].Complete || len(b.Outputs[0].Fields) != 0 {
		t.Fatal("missing catalog fabricated columns")
	}
	b = bindOutput(t, "SELECT * FROM (SELECT id AS uid,name FROM users) t", cat)
	if !b.Outputs[0].Complete || len(b.Outputs[0].Fields) != 2 {
		t.Fatal("explicit derived names should remain known without physical columns")
	}
	b = bindOutput(t, "SELECT * FROM users", outputCatalog())
	b.Outputs[0].Fields[0].Name = "mutated"
	again, err := Bind(b.Statement, outputCatalog(), []string{"public"})
	if err != nil || again.Outputs[0].Fields[0].Name != "id" {
		t.Fatal("binding polluted immutable syntax")
	}
}
func TestCompleteSubqueryText(t *testing.T) {
	b := bindOutput(t, "SELECT e.total FROM orders e WHERE e.total > (SELECT AVG(e2.total) FROM orders e2 WHERE e2.user_id=e.user_id)", outputCatalog())
	var text string
	for _, block := range b.Statement.QueryBlocks {
		if block.Origin == QueryBlockSubLink {
			text, _ = b.Statement.QueryBlockSQL(block.ID)
		}
	}
	normalized := strings.ReplaceAll(strings.ToLower(text), " ", "")
	if !strings.Contains(normalized, "selectavg(e2.total)") || !strings.Contains(normalized, "e2.user_id=e.user_id") {
		t.Fatalf("lost subquery SQL: %s", text)
	}
	if _, ok := b.Statement.QueryBlockSQL(-1); ok {
		t.Fatal("accepted unknown block")
	}
}

func BenchmarkOutputBinding(b *testing.B) {
	statement, err := Parse("SELECT u.*,o.total FROM users u JOIN orders o ON u.id=o.user_id WHERE o.total>10 ORDER BY u.id")
	if err != nil {
		b.Fatal(err)
	}
	catalog := outputCatalog()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bound, err := Bind(statement, catalog, []string{"public"})
		if err != nil || !bound.Outputs[0].Complete {
			b.Fatal("incomplete binding", err)
		}
	}
}
