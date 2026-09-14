package parser

import (
	"reflect"
	"testing"
)

func TestParseRetainsValueIndependentIndexShape(t *testing.T) {
	sql := `SELECT id, total FROM sales.orders o WHERE tenant_id = 7 AND status = 'open' AND created_at >= DATE '2026-01-01' ORDER BY created_at DESC NULLS FIRST`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	wantPredicates := []Predicate{
		{Column: ColumnReference{Relation: Identifier{Value: "", Original: ""}, Column: Identifier{Value: "tenant_id", Original: "tenant_id"}, Location: Location{StartOffset: 43, EndOffset: 52, Line: 1, Column: 44}}, Operator: "=", Kind: PredicateEquality, Location: Location{StartOffset: 43, EndOffset: 52, Line: 1, Column: 44}},
		{Column: ColumnReference{Relation: Identifier{Value: "", Original: ""}, Column: Identifier{Value: "status", Original: "status"}, Location: Location{StartOffset: 61, EndOffset: 67, Line: 1, Column: 62}}, Operator: "=", Kind: PredicateEquality, Location: Location{StartOffset: 61, EndOffset: 67, Line: 1, Column: 62}},
		{Column: ColumnReference{Relation: Identifier{Value: "", Original: ""}, Column: Identifier{Value: "created_at", Original: "created_at"}, Location: Location{StartOffset: 81, EndOffset: 91, Line: 1, Column: 82}}, Operator: ">=", Kind: PredicateRange, Location: Location{StartOffset: 81, EndOffset: 91, Line: 1, Column: 82}},
	}
	if !reflect.DeepEqual(statement.Predicates, wantPredicates) {
		t.Fatalf("predicates\nwant: %#v\ngot:  %#v", wantPredicates, statement.Predicates)
	}
	wantOrder := []OrderTerm{{
		Column:    ColumnReference{Column: Identifier{Value: "created_at", Original: "created_at"}, Location: Location{StartOffset: 122, EndOffset: 132, Line: 1, Column: 123}},
		Direction: "DESC", Nulls: "NULLS FIRST",
	}}
	if !reflect.DeepEqual(statement.OrderBy, wantOrder) {
		t.Fatalf("order\nwant: %#v\ngot:  %#v", wantOrder, statement.OrderBy)
	}
	projectionNames := make([]string, 0, len(statement.ProjectionColumns))
	for _, column := range statement.ProjectionColumns {
		projectionNames = append(projectionNames, column.Column.Value)
	}
	if !reflect.DeepEqual(projectionNames, []string{"id", "total"}) {
		t.Fatalf("projection columns=%#v", statement.ProjectionColumns)
	}
}

func TestJoinColumnPredicateIsNotClassifiedAsLiteralFilter(t *testing.T) {
	statement, err := Parse("SELECT a.id FROM accounts a JOIN events e ON e.account_id = a.id WHERE a.active = true")
	if err != nil {
		t.Fatal(err)
	}
	if len(statement.Predicates) != 2 || !statement.Predicates[0].ColumnComparison || statement.Predicates[1].ColumnComparison {
		t.Fatalf("predicates=%#v", statement.Predicates)
	}
}
