package parser

import "testing"

func TestPredicateExpressionRetainsBothOperands(t *testing.T) {
	sql := `SELECT a.id FROM users a JOIN users b ON abs(a.age)=abs(b.age)`
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	var refs []ColumnReference
	for _, fact := range statement.Conditions {
		if fact.Kind == ConditionPredicateExpression {
			refs = append(refs, fact.Column)
		}
	}
	if len(refs) != 2 {
		t.Fatalf("wrapped operands=%+v", refs)
	}
	for i, alias := range []string{"a", "b"} {
		ref := refs[i]
		if ref.Relation.Value != alias || ref.Column.Value != "age" || ref.QueryBlockID != 0 || sql[ref.Location.StartOffset:ref.Location.EndOffset] != alias+".age" {
			t.Fatalf("operand %d=%+v", i, ref)
		}
	}
	clauses := statement.PredicateClauses()
	if len(clauses) != 1 || !clauses[0].Complete || len(clauses[0].Branches) != 1 {
		t.Fatalf("clauses=%+v", clauses)
	}
	n := 0
	for _, fact := range clauses[0].Branches[0][0].Conditions {
		if fact.Kind == ConditionPredicateExpression {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("branch lost operand: %d", n)
	}
}
