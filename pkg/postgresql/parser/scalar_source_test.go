package parser

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestScalarSourcePreservesNestedScope(t *testing.T) {
	query := `SELECT (SELECT '括号 )'::text || (SELECT 'inner') FROM orders o WHERE o.id=u.id) AS value, (SELECT max(x.id) FROM extra x) FROM users u WHERE u.id > (SELECT avg(e.id) FROM employees e WHERE e.department=u.department)`
	statement, err := Parse(query)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(statement)
	found := 0
	for _, fact := range statement.StaticAuditFacts {
		if fact.Kind != "SCALAR_SUBQUERY_PROJECTION" {
			continue
		}
		restored, ok := statement.ScalarSubquerySQL(fact.QueryBlockID, fact.Location)
		if !ok || strings.Contains(restored, "...") {
			t.Fatalf("restoration=%q ok=%v", restored, ok)
		}
		switch {
		case fact.QueryBlockID == 0 && strings.Contains(restored, "orders"):
			if !strings.Contains(restored, "括号 )") || !strings.Contains(restored, "SELECT 'inner'") || !strings.Contains(restored, "o.id = u.id") || strings.Contains(restored, "extra") {
				t.Fatalf("outer scalar source=%q", restored)
			}
		case fact.QueryBlockID == 0 && strings.Contains(restored, "extra"):
			if strings.Contains(restored, "orders") || strings.Contains(restored, "employees") {
				t.Fatalf("sibling borrowed SQL=%q", restored)
			}
		case restored == "SELECT 'inner'":
			if fact.QueryBlockID == 0 {
				t.Fatal("nested scalar lost owner block")
			}
		default:
			t.Fatalf("unexpected scalar=%q block=%d", restored, fact.QueryBlockID)
		}
		if _, ok := statement.ScalarSubquerySQL(99, fact.Location); ok {
			t.Fatal("unknown block returned source")
		}
		if _, ok := statement.ScalarSubquerySQL(fact.QueryBlockID, Location{StartOffset: fact.Location.StartOffset + 1}); ok {
			t.Fatal("unrecorded source location returned SQL")
		}
		found++
	}
	if found != 3 {
		t.Fatalf("projection scalar facts=%d", found)
	}
	for _, fact := range statement.Conditions {
		if fact.Kind == ConditionScalarSubquery {
			restored, ok := statement.ScalarSubquerySQL(fact.QueryBlockID, fact.Location)
			if !ok || !strings.Contains(restored, "avg(e.id)") || !strings.Contains(restored, "e.department = u.department") || strings.Contains(restored, "extra") {
				t.Fatalf("predicate scalar=%q", restored)
			}
			found++
		}
	}
	if found != 4 {
		t.Fatalf("all scalar facts=%d", found)
	}
	after, _ := json.Marshal(statement)
	if string(before) != string(after) {
		t.Fatal("restoration mutated source AST")
	}
}
