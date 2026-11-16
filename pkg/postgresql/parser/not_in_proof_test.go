package parser

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNotInNonNullInputs(t *testing.T) {
	query := `SELECT a.id FROM accounts a WHERE (a.id,a.other_id) NOT IN
 (SELECT COALESCE(o.nullable_id, 0), o."ID" FROM owners o)
 AND a.id NOT IN (SELECT COALESCE(nullable_id, NULL) FROM owners)`
	statement, err := Parse(query)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(statement)
	var conditions []Condition
	for _, c := range statement.Conditions {
		if c.Kind == ConditionNotInSubquery {
			conditions = append(conditions, c)
		}
	}
	if len(conditions) != 2 {
		t.Fatalf("conditions=%#v", conditions)
	}
	refs, ok := statement.NotInSubqueryNonNullInputs(conditions[0])
	if !ok || len(refs) != 1 || refs[0].Column.Value != "ID" || !refs[0].Column.Quoted || refs[0].Relation.Value != "o" || refs[0].QueryBlockID == conditions[0].QueryBlockID || refs[0].Location.Line != 2 || query[refs[0].Location.StartOffset:refs[0].Location.EndOffset] != `o."ID"` {
		t.Fatalf("remaining input proof=%#v, %v", refs, ok)
	}
	if columns, direct := statement.NotInSubqueryOutputColumns(conditions[0]); direct || len(columns) != 0 {
		t.Fatal("mixed expression advertised as direct projection")
	}
	refs[0].Column.Value = "caller mutation"
	again, _ := statement.NotInSubqueryNonNullInputs(conditions[0])
	if again[0].Column.Value != "ID" {
		t.Fatal("caller changed parser proof")
	}
	if _, proven := statement.NotInSubqueryNonNullInputs(conditions[1]); proven {
		t.Fatal("NULL fallback borrowed sibling proof")
	}
	after, _ := json.Marshal(statement)
	if string(before) != string(after) || strings.Contains(string(after), "notInNonNullInputs") {
		t.Fatal("private evidence changed statement JSON")
	}
}
