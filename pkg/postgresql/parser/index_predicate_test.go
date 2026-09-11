package parser

import (
	"reflect"
	"testing"
)

func TestIndexPredicateFactsRespectClauseAndOperand(t *testing.T) {
	for _, tc := range []struct {
		sql     string
		columns []string
	}{
		{`SELECT id = 1 FROM events WHERE id = 2`, []string{"id"}},
		{`SELECT id FROM events WHERE 2 < id AND label IN ('x','y')`, []string{"id", "label"}},
		{`UPDATE events SET id = 1 WHERE label IS NULL`, []string{"label"}},
		{`DELETE FROM events WHERE id BETWEEN 1 AND 2`, []string{"id"}},
		{`SELECT id FROM events WHERE coalesce(id = 1, true)`, nil},
		{`SELECT id FROM events WHERE abs(id) = 1`, nil},
		{`SELECT id FROM events WHERE id = NULL`, nil},
		{`SELECT id FROM events WHERE NOT (id = 1)`, nil},
		{`SELECT id FROM events WHERE id = 1 OR id = 2`, []string{"id", "id"}},
		{`SELECT id FROM events WHERE id = (SELECT id FROM events WHERE label = 'x')`, []string{"label"}},
		{`SELECT id FROM events WHERE id OPERATOR(custom.=) 1`, nil},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, condition := range statement.Conditions {
				if condition.Kind != ConditionKind("INDEX_PREDICATE") {
					continue
				}
				got = append(got, condition.Column.Column.Value)
				if condition.Clause != "WHERE" || condition.Column.QueryBlockID != condition.QueryBlockID || condition.Location != condition.Column.Location || condition.Location.EndOffset <= condition.Location.StartOffset {
					t.Fatalf("fact=%+v", condition)
				}
			}
			if !reflect.DeepEqual(got, tc.columns) {
				t.Fatalf("columns=%v want=%v", got, tc.columns)
			}
		})
	}
}

func TestIndexPredicateQuotedIdentityAndJoinScope(t *testing.T) {
	statement, err := Parse(`SELECT e."Id" FROM "Audit"."Events" e JOIN events x ON e."Id" = x.id WHERE e."Id" = 7`)
	if err != nil {
		t.Fatal(err)
	}
	facts := map[string][]Condition{}
	for _, c := range statement.Conditions {
		if c.Kind == ConditionKind("INDEX_PREDICATE") {
			facts[c.Clause] = append(facts[c.Clause], c)
		}
	}
	if len(facts["JOIN_ON"]) != 2 || len(facts["WHERE"]) != 1 {
		t.Fatalf("facts=%+v", facts)
	}
	c := facts["WHERE"][0]
	if c.Column.Relation.Value != "e" || c.Column.Column.Value != "Id" || !c.Column.Column.Quoted || c.QueryBlockID != 0 {
		t.Fatalf("fact=%+v", c)
	}
}
