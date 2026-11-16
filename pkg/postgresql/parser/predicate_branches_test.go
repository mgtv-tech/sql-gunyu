package parser

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPredicateBranchesPreserveBooleanScope(t *testing.T) {
	statement, err := Parse(`SELECT u.id FROM users u JOIN orders o ON u.id=o.user_id AND u.id=o.id WHERE (abs(u.id)=1 OR u.id=2) AND o.id=3`)
	if err != nil {
		t.Fatal(err)
	}
	clauses := statement.PredicateClauses()
	if len(clauses) != 2 {
		t.Fatalf("clauses=%#v", clauses)
	}
	for _, clause := range clauses {
		if !clause.Complete || clause.QueryBlockID != 0 {
			t.Fatalf("lost clause proof: %#v", clause)
		}
		if clause.Clause == "WHERE" {
			if len(clause.Branches) != 2 || len(clause.Branches[0]) != 2 || len(clause.Branches[1]) != 2 {
				t.Fatalf("DNF=%#v", clause)
			}
			if clause.Branches[0][0].ExpressionSQL() != "abs(u.id) = 1" || clause.Branches[1][0].ExpressionSQL() != "u.id = 2" || clause.Branches[0][1].ExpressionSQL() != "o.id = 3" {
				t.Fatalf("leaf rendering=%#v", clause)
			}
		} else if clause.Clause == "JOIN_ON" {
			if len(clause.Branches) != 1 || len(clause.Branches[0]) != 2 {
				t.Fatalf("JOIN=%#v", clause)
			}
			p := clause.Branches[0][0].Comparisons[0]
			if !p.ColumnComparison || p.Column.Relation.Value != "u" || p.RightColumn.Relation.Value != "o" || p.Column.QueryBlockID != 0 {
				t.Fatalf("join operands=%#v", p)
			}
		}
	}
	before, _ := json.Marshal(statement)
	clauses[0].Branches[0][0].node = nil
	clauses[0].Branches[0][0].Conditions[0].Column.Column.Value = "mutated"
	for _, clause := range statement.PredicateClauses() {
		for _, branch := range clause.Branches {
			for _, atom := range branch {
				if atom.ExpressionSQL() == "" {
					t.Fatal("branch copy aliases private parser state")
				}
				for _, condition := range atom.Conditions {
					if condition.Column.Column.Value == "mutated" {
						t.Fatal("condition copy aliases parser state")
					}
				}
			}
		}
	}
	after, _ := json.Marshal(statement)
	if string(before) != string(after) {
		t.Fatal("copy changed wire state")
	}
}

func TestPredicateBranchesBoundExpansionAndNestedScope(t *testing.T) {
	for _, predicate := range []string{"NOT (id=1 OR id=2)", strings.Repeat("(id=1 OR id=2) AND ", 7) + "id=3"} {
		statement, err := Parse("SELECT id FROM users WHERE " + predicate)
		if err != nil {
			t.Fatal(err)
		}
		if clauses := statement.PredicateClauses(); len(clauses) != 1 || clauses[0].Complete || len(clauses[0].Branches) != 0 {
			t.Fatalf("invented complete proof: %#v", clauses)
		}
	}
	statement, err := Parse("SELECT id FROM users WHERE id=1 AND EXISTS (SELECT 1 FROM orders WHERE abs(id)=2)")
	if err != nil {
		t.Fatal(err)
	}
	clauses := statement.PredicateClauses()
	if len(clauses) != 2 || clauses[0].QueryBlockID == clauses[1].QueryBlockID || len(clauses[0].Branches[0]) != 2 || len(clauses[1].Branches[0]) != 1 {
		t.Fatalf("nested scope=%#v", clauses)
	}
}
