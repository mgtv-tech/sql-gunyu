package parser

import (
	"strings"
	"testing"
)

func TestSpecialIndexExpressionJoinScope(t *testing.T) {
	sql := `SELECT "A".id FROM events "A" JOIN events b ON pg_catalog.lower("A".label) = lower(b.label)`
	s, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	var facts []Condition
	for _, c := range s.Conditions {
		if c.Kind == ConditionIndexExpression {
			facts = append(facts, c)
		}
	}
	if len(facts) != 2 {
		t.Fatalf("facts=%+v", facts)
	}
	for _, c := range facts {
		if c.Clause != "JOIN_ON" || c.QueryBlockID != 0 || c.ExpressionPeer.QueryBlockID != 0 || c.ExpressionPeer.Column.Value != "label" || c.Column.Relation.Value == c.ExpressionPeer.Relation.Value || !strings.Contains(sql[c.Location.StartOffset:c.Location.EndOffset], "label") {
			t.Fatalf("fact=%+v", c)
		}
	}
	if facts[0].Column.Relation.Value != "A" || facts[0].ExpressionPeer.Relation.Value != "b" || facts[0].FunctionSchema != "pg_catalog" || facts[1].PeerFunctionSchema != "pg_catalog" {
		t.Fatalf("facts=%+v", facts)
	}
}

func TestSpecialIndexStructuredFacts(t *testing.T) {
	for _, tc := range []struct {
		sql                            string
		expressions, nulls, trgm, keys int
	}{
		{`SELECT id FROM events e WHERE pg_catalog.lower(e.label) = 'abc' AND e.id = 1 AND e.label IS NOT NULL`, 1, 1, 0, 1},
		{`SELECT id FROM events WHERE label ILIKE '%abc%'`, 0, 0, 1, 0},
		{`SELECT id FROM events ORDER BY lower(label) DESC`, 1, 0, 0, 0},
		{`SELECT id FROM events WHERE label IS NULL OR id = 1`, 0, 0, 0, 0},
		{`SELECT id FROM events WHERE NOT (label IS NULL)`, 0, 0, 0, 0},
		{`SELECT id FROM events WHERE coalesce(label IS NULL, true)`, 0, 0, 0, 0},
		{`SELECT lower(label) FROM events`, 0, 0, 0, 0},
		{`SELECT id FROM events WHERE lower(label || 'x') = 'abc'`, 0, 0, 0, 0},
		{`SELECT id FROM events WHERE label LIKE '%abc%' ESCAPE '!'`, 0, 0, 0, 0},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			s, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			counts := map[ConditionKind]int{}
			for _, c := range s.Conditions {
				switch c.Kind {
				case ConditionIndexExpression, ConditionPartialNull, ConditionTrgmPattern, ConditionConjunctKey:
					counts[c.Kind]++
					if c.QueryBlockID != 0 || c.Column.QueryBlockID != 0 || c.Column.Column.Value == "" || c.Location.EndOffset <= c.Location.StartOffset {
						t.Fatalf("invalid fact: %+v", c)
					}
				}
			}
			if counts[ConditionIndexExpression] != tc.expressions || counts[ConditionPartialNull] != tc.nulls || counts[ConditionTrgmPattern] != tc.trgm || counts[ConditionConjunctKey] != tc.keys {
				t.Fatalf("counts=%v", counts)
			}
		})
	}
}

func TestSpecialIndexNestedQueryBlockFacts(t *testing.T) {
	s, err := Parse(`SELECT id FROM events WHERE lower(label) = 'outer' AND id IN (SELECT id FROM events e WHERE lower(e.label) = 'inner')`)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]bool{}
	for _, c := range s.Conditions {
		if c.Kind != ConditionIndexExpression {
			continue
		}
		if c.QueryBlockID != c.Column.QueryBlockID || c.Clause != "WHERE" {
			t.Fatalf("scope=%+v", c)
		}
		if c.QueryBlockID != 0 && c.Column.Relation.Value != "e" {
			t.Fatalf("nested alias=%+v", c)
		}
		seen[c.QueryBlockID] = true
	}
	if len(seen) != 2 || !seen[0] {
		t.Fatalf("expression scopes=%v", seen)
	}
}
