package parser

import (
	"fmt"
	"reflect"
	"sort"
	"testing"
)

func TestStatementPredicateAndOperandPositions(t *testing.T) {
	const sql = "SELECT a FROM t WHERE a = 1"
	statement, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	if statement.SQL != sql || statement.Location.StartOffset != 0 || statement.Location.EndOffset != len(sql) || len(statement.Predicates) != 1 {
		t.Fatalf("statement text/position=%+v", statement)
	}
	predicate := statement.Predicates[0]
	if predicate.Operator != "=" || predicate.Column.Column.Value != "a" || predicate.Column.QueryBlockID != 0 {
		t.Fatalf("predicate structure=%+v", predicate)
	}
	for label, location := range map[string]Location{"predicate": predicate.Location, "operand": predicate.Column.Location} {
		if location.StartOffset <= 0 || location.EndOffset <= location.StartOffset || location.EndOffset > len(sql) {
			t.Fatalf("%s source position=%+v", label, location)
		}
	}
	if location := predicate.Column.Location; sql[location.StartOffset:location.EndOffset] != "a" {
		t.Fatalf("operand source slice=%q", sql[location.StartOffset:location.EndOffset])
	}
}

func TestWherePhysicalRelationOwnership(t *testing.T) {
	for _, tc := range []struct {
		sql   string
		where map[int]bool
		owned []string
	}{
		{"SELECT * FROM t1 JOIN t2 ON t1.id=t2.id WHERE t1.email<>'XXX'", map[int]bool{0: true}, []string{"0:t1", "0:t2"}},
		{"SELECT * FROM (SELECT * FROM t1 WHERE t1.email<>'XXX') t1 WHERE t1.email<>'XXX'", map[int]bool{0: true, 1: true}, []string{"1:t1"}},
		{"SELECT * FROM t1 WHERE t1.email<>'XXX'", map[int]bool{0: true}, []string{"0:t1"}},
		{"SELECT * FROM (SELECT * FROM t1) t1 WHERE t1.email<>'XXX'", map[int]bool{0: true}, []string{}},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			where := map[int]bool{}
			for _, condition := range statement.Conditions {
				if condition.Clause == "WHERE" {
					where[condition.QueryBlockID] = true
				}
			}
			if !reflect.DeepEqual(where, tc.where) {
				t.Fatalf("WHERE clause ownership=%v want=%v", where, tc.where)
			}
			owned := []string{}
			for _, relation := range statement.Relations {
				if where[relation.QueryBlockID] {
					owned = append(owned, fmt.Sprintf("%d:%s", relation.QueryBlockID, relation.Name.Value))
				}
			}
			sort.Strings(owned)
			if !reflect.DeepEqual(owned, tc.owned) {
				t.Fatalf("physical WHERE relations=%v want=%v", owned, tc.owned)
			}
		})
	}
}
