package parser

import "testing"

func TestNestedDMLScopesAndWriteTargetBinding(t *testing.T) {
	statement, err := Parse(`WITH moved AS (DELETE FROM staged WHERE id > 0 RETURNING id) INSERT INTO events(id) SELECT id FROM moved`)
	if err != nil {
		t.Fatal(err)
	}
	var root, nested RelationRef
	for _, relation := range statement.Relations {
		if relation.Name.Value == "events" {
			root = relation
		}
		if relation.Name.Value == "staged" {
			nested = relation
		}
	}
	if root.QueryBlockID != 0 || nested.QueryBlockID == 0 {
		t.Fatalf("DML ownership root=%#v nested=%#v", root, nested)
	}
	for _, condition := range statement.Conditions {
		if condition.Clause == "WHERE" && condition.QueryBlockID == 0 {
			t.Fatalf("nested DML predicate contaminated root: %#v", condition)
		}
	}
	shadowed, err := Parse(`WITH events AS (SELECT 1 AS id) INSERT INTO events(id) SELECT id FROM events`)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := Bind(shadowed, []RelationMetadata{{OID: 10, Schema: "public", Name: "events"}}, []string{"public"})
	if err != nil {
		t.Fatal(err)
	}
	var targets, cteSources int
	for _, relation := range bound.Relations {
		if relation.Reference.QueryBlockID == 0 {
			if relation.IsCTE || relation.OID != 10 {
				t.Fatalf("write target bound to CTE: %#v", relation)
			}
			targets++
		} else if relation.IsCTE {
			cteSources++
		}
	}
	if targets != 1 || cteSources != 1 {
		t.Fatalf("bindings=%#v", bound.Relations)
	}
}
