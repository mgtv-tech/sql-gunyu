package parser

import (
	"fmt"
	"reflect"
	"testing"
)

func TestProjectionDependenciesPreserveExpressionAndQueryScope(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		want      []string
	}{
		{"direct column", `SELECT o.id FROM orders o`, []string{"0:o.id"}},
		{"quoted direct column", `SELECT o."ItemId" FROM orders o`, []string{"0:o.ItemId"}},
		{"mixed direct and expression", `SELECT o.id, o.*, o.price*o.quantity, (SELECT i.id FROM items i LIMIT 1) FROM orders o`, []string{"0:o.id", "0:o.price", "0:o.quantity", "1:i.id"}},
		{"arithmetic", `SELECT o.price*o.quantity AS total FROM orders o`, []string{"0:o.price", "0:o.quantity"}},
		{"case and function", `SELECT CASE WHEN o.status='paid' THEN coalesce(o.amount,0) ELSE o.discount END FROM orders o`, []string{"0:o.status", "0:o.amount", "0:o.discount"}},
		{"window dependencies", `SELECT sum(o.amount) OVER (PARTITION BY o.user_id ORDER BY o.id) FROM orders o`, []string{"0:o.amount", "0:o.user_id", "0:o.id"}},
		{"nested scope", `SELECT o.price*(SELECT max(i.quantity) FROM items i WHERE i.order_id=o.id) FROM orders o`, []string{"0:o.price", "1:i.quantity"}},
		{"wildcard not expanded", `SELECT o.*, count(*), 1 FROM orders o`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, column := range statement.ProjectionColumns {
				got = append(got, fmt.Sprintf("%d:%s.%s", column.QueryBlockID, column.Relation.Value, column.Column.Value))
				if tc.sql[column.Location.StartOffset:column.Location.EndOffset] != column.Relation.Original+"."+column.Column.Original {
					t.Fatalf("source location lost: %#v", column)
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("dependencies=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestSubqueryLookupFactsDoNotInventLiteralSelectivity(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		want      []string
	}{
		{"membership", `SELECT o.id FROM orders o WHERE o.user_id IN (SELECT u.id FROM users u)`, []string{"0:WHERE:o.user_id"}},
		{"explicit any", `SELECT o.id FROM orders o WHERE o.user_id = ANY (SELECT u.id FROM users u)`, []string{"0:WHERE:o.user_id"}},
		{"nested membership", `SELECT o.id FROM orders o WHERE o.user_id IN (SELECT u.id FROM users u WHERE u.group_id IN (SELECT g.id FROM groups g))`, []string{"0:WHERE:o.user_id", "1:WHERE:u.group_id"}},
		{"join membership", `SELECT o.id FROM orders o JOIN users u ON o.user_id IN (SELECT x.id FROM users x)`, []string{"0:JOIN_ON:o.user_id"}},
		{"or membership", `SELECT o.id FROM orders o WHERE o.user_id IN (SELECT id FROM users) OR o.amount>5`, []string{"0:WHERE:o.user_id"}},
		{"not in", `SELECT o.id FROM orders o WHERE o.user_id NOT IN (SELECT id FROM users)`, nil},
		{"not wrapped", `SELECT o.id FROM orders o WHERE NOT (o.user_id IN (SELECT id FROM users))`, nil},
		{"expression lhs", `SELECT o.id FROM orders o WHERE o.user_id+1 IN (SELECT id FROM users)`, nil},
		{"row lhs", `SELECT o.id FROM orders o WHERE (o.user_id,o.id) IN (SELECT id,id FROM users)`, nil},
		{"case wrapped", `SELECT o.id FROM orders o WHERE CASE WHEN o.user_id IN (SELECT id FROM users) THEN true ELSE false END`, nil},
		{"function wrapped", `SELECT o.id FROM orders o WHERE coalesce(o.user_id IN (SELECT id FROM users),false)`, nil},
		{"projection", `SELECT o.user_id IN (SELECT id FROM users) FROM orders o`, nil},
		{"having", `SELECT o.user_id FROM orders o GROUP BY o.user_id HAVING o.user_id IN (SELECT id FROM users)`, nil},
		{"inequality", `SELECT o.id FROM orders o WHERE o.user_id > ANY (SELECT id FROM users)`, nil},
		{"all", `SELECT o.id FROM orders o WHERE o.user_id = ALL (SELECT id FROM users)`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, condition := range statement.Conditions {
				if condition.Kind != ConditionKind("SUBQUERY_LOOKUP") {
					continue
				}
				got = append(got, fmt.Sprintf("%d:%s:%s.%s", condition.QueryBlockID, condition.Clause, condition.Column.Relation.Value, condition.Column.Column.Value))
				if condition.Column.QueryBlockID != condition.QueryBlockID || condition.Negated || condition.ValueCount != 0 || condition.Operator != "=" {
					t.Fatalf("invalid lookup facts: %#v", condition)
				}
				if tc.sql[condition.Location.StartOffset:condition.Location.EndOffset] != condition.Column.Relation.Original+"."+condition.Column.Column.Original {
					t.Fatalf("lookup source location lost: %#v", condition)
				}
				for _, predicate := range statement.Predicates {
					if predicate.Column.Location == condition.Column.Location {
						t.Fatalf("membership misrepresented as literal predicate: %#v", predicate)
					}
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("lookup columns=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestParsePlanJoinEqualitiesRejectsNullSafeComparisons(t *testing.T) {
	for _, expression := range []string{
		`o.account_id IS NOT DISTINCT FROM a.id`,
		`o.account_id IS DISTINCT FROM a.id`,
		`o.account_id=a.id AND o.tenant_id IS NOT DISTINCT FROM a.tenant_id`,
	} {
		got, err := ParsePlanJoinEqualities(expression)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Fatalf("expression %q incorrectly proves ordinary equality: %#v", expression, got)
		}
	}
}

func TestNullSafeComparisonsRemainDistinctASTFacts(t *testing.T) {
	for _, operator := range []string{"IS DISTINCT FROM", "IS NOT DISTINCT FROM"} {
		statement, err := Parse("SELECT id FROM events WHERE id " + operator + " NULL AND 1 " + operator + " 1")
		if err != nil {
			t.Fatal(err)
		}
		if len(statement.Predicates) != 1 || statement.Predicates[0].Kind != PredicateOther || statement.Predicates[0].Operator != operator || statement.Predicates[0].NullComparison {
			t.Fatalf("NULL-safe AST became ordinary equality: %+v", statement.Predicates)
		}
		for _, condition := range statement.Conditions {
			if condition.Kind == ConditionNullComparison || condition.Kind == ConditionConstantComparison {
				t.Fatalf("NULL-safe comparison became unsafe NULL or ordinary constant fact: %+v", condition)
			}
		}
	}
}
