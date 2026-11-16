package parser

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestExplainBooleanEvidenceBoundaries(t *testing.T) {
	for _, tc := range []struct {
		expression string
		connector  PlanPredicateConnector
		terms      int
	}{
		{"a=1 AND b=2 AND c>3", PlanPredicateAnd, 3},
		{"a=1 OR b=2 OR c=3", PlanPredicateOr, 3},
		{"a=1 AND (b=2 OR c=3)", PlanPredicateOther, 0},
		{"(a=1 OR b=2) AND (c=3 OR d=4)", PlanPredicateOther, 0},
		{"tenant_id NOT IN(1,2)", PlanPredicateOther, 0},
		{"deleted_at IS NULL", PlanPredicateOther, 0},
		{"name LIKE '%alice%'", PlanPredicateOther, 0},
		{"lower(name)='alice'", PlanPredicateOther, 0},
		{"", PlanPredicateOther, 0},
	} {
		t.Run(tc.expression, func(t *testing.T) {
			shape, err := ParsePlanPredicateShape(tc.expression)
			if err != nil {
				t.Fatal(err)
			}
			if shape.Connector != tc.connector || len(shape.Terms) != tc.terms {
				t.Fatalf("shape=%+v", shape)
			}
		})
	}
	branches := make([]string, 65)
	for i := range branches {
		branches[i] = fmt.Sprintf("a=%d", i)
	}
	shape, err := ParsePlanPredicateShape(strings.Join(branches, " OR "))
	if err != nil {
		t.Fatal(err)
	}
	if shape.Connector != PlanPredicateOr || len(shape.Terms) != 65 {
		t.Fatalf("flat OR lost arms=%+v", shape)
	}
	for i, term := range shape.Terms {
		if term.Value != fmt.Sprint(i) || !term.HasValue {
			t.Fatalf("arm %d changed=%+v", i, term)
		}
	}
	product := "(" + strings.Join(branches[:9], " OR ") + ") AND (" + strings.Join(branches[:8], " OR ") + ")"
	shape, err = ParsePlanPredicateShape(product)
	if err != nil {
		t.Fatal(err)
	}
	if shape.Connector != PlanPredicateOther || len(shape.Terms) != 0 {
		t.Fatalf("partial distribution became complete proof=%+v", shape)
	}
}

func TestExplainPlanPredicateResultIsolation(t *testing.T) {
	a, err := ParsePlanPredicateShape("a=1 AND b>2")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParsePlanPredicateShape("a=1 AND b>2")
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Terms) != 2 || !reflect.DeepEqual(a, b) || a.Terms[0].NumericValue == nil {
		t.Fatal("missing numeric predicate")
	}
	a.Terms[0].Column = "mutated"
	*a.Terms[0].NumericValue = 999
	if b.Terms[0].Column != "a" || *b.Terms[0].NumericValue != 1 {
		t.Fatalf("predicate result shares mutable evidence=%+v", b)
	}
}

func TestExplainExpressionSubqueryOwnership(t *testing.T) {
	inner := `SELECT i.sku_id FROM order_items i JOIN orders x ON x.user_id=i.sku_id WHERE i.price BETWEEN 18 AND 33 AND x.amount>50`
	for _, tc := range []struct{ name, sql string }{
		{"membership", `SELECT o.id FROM orders o WHERE o.amount>25 AND o.user_id IN (` + inner + `)`},
		{"not_membership", `SELECT o.id FROM orders o WHERE o.user_id NOT IN (` + inner + `)`},
		{"exists", `SELECT o.id FROM orders o WHERE EXISTS (` + inner + `)`},
		{"scalar", `SELECT (` + inner + ` LIMIT 1) FROM orders o WHERE o.amount>25`},
		{"CTE", `WITH c AS (` + inner + `) SELECT sku_id FROM c`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			block := -1
			for _, r := range s.Relations {
				if r.Alias.Value == "i" {
					block = r.QueryBlockID
				}
			}
			if block <= 0 {
				t.Fatal("inner physical relation lost query block")
			}
			got := map[string]int{}
			for _, c := range s.Conditions {
				if c.Kind == ConditionIndexPredicate && c.QueryBlockID == block && c.Clause == "WHERE" {
					got[c.Column.Relation.Value+"."+c.Column.Column.Value]++
				}
			}
			if !reflect.DeepEqual(got, map[string]int{"i.price": 1, "x.amount": 1}) {
				t.Fatalf("nested local conditions=%v", got)
			}
			joins := 0
			for _, p := range s.Predicates {
				if p.Column.QueryBlockID == block && p.ColumnComparison && p.Operator == "=" {
					joins++
					if p.Column.Relation.Value != "x" || p.Column.Column.Value != "user_id" || p.RightColumn.Relation.Value != "i" || p.RightColumn.Column.Value != "sku_id" {
						t.Fatalf("join ownership=%+v", p)
					}
				}
			}
			if joins != 1 {
				t.Fatalf("join duplicated/lost=%d", joins)
			}
		})
	}
}

func TestExplainProjectionAndClauseOwnership(t *testing.T) {
	s, err := Parse(`SELECT u.name,o.amount,u.id,u.id FROM users u JOIN orders o ON u.id=o.user_id WHERE o.created_at>'2026-01-01' ORDER BY u.id`)
	if err != nil {
		t.Fatal(err)
	}
	var columns []string
	for _, c := range s.ProjectionColumns {
		columns = append(columns, c.Relation.Value+"."+c.Column.Value)
	}
	if !reflect.DeepEqual(columns, []string{"u.name", "o.amount", "u.id", "u.id"}) || len(s.Projection) != 4 {
		t.Fatalf("projection order/multiplicity=%v expressions=%+v", columns, s.Projection)
	}
	if len(s.OrderBy) != 1 || s.OrderBy[0].Column.Relation.Value != "u" || s.OrderBy[0].Column.Column.Value != "id" {
		t.Fatalf("order role=%+v", s.OrderBy)
	}
	wild, err := Parse(`SELECT o.*,u.name FROM users u JOIN orders o ON u.id=o.user_id`)
	if err != nil {
		t.Fatal(err)
	}
	if len(wild.Projection) != 2 || wild.Projection[0].Kind != ExpressionStar || len(wild.Projection[0].Qualifier) != 1 || wild.Projection[0].Qualifier[0].Value != "o" || len(wild.ProjectionColumns) != 1 || wild.ProjectionColumns[0].Relation.Value != "u" {
		t.Fatalf("table wildcard leaked=%+v columns=%+v", wild.Projection, wild.ProjectionColumns)
	}
	joined, err := Parse(`SELECT * FROM t1 JOIN t2 ON t1.a=t2.x JOIN t3 ON t1.a=t3.d`)
	if err != nil {
		t.Fatal(err)
	}
	if len(joined.JoinClauses) != 2 || len(joined.Predicates) != 2 || joined.Predicates[0].Column.Location == joined.Predicates[1].Column.Location {
		t.Fatalf("distinct join edges collapsed=%+v", joined.Predicates)
	}
	for _, p := range joined.Predicates {
		if p.Column.Relation.Value != "t1" || p.Column.Column.Value != "a" || !p.ColumnComparison {
			t.Fatalf("join column occurrence=%+v", p)
		}
	}
}

func TestExplainJoinLookupAndResidualProof(t *testing.T) {
	for _, tc := range []struct {
		expression string
		columns    []PlanQualifiedColumn
		equalities int
	}{
		{`u.id=o.user_id AND o.created_at BETWEEN o.created_at-interval '5 minutes' AND o.created_at+interval '5 minutes'`, []PlanQualifiedColumn{{"u", "id"}, {"o", "user_id"}, {"o", "created_at"}}, 0},
		{`o.amount=o.tax`, []PlanQualifiedColumn{{"o", "amount"}, {"o", "tax"}}, 1},
		{`o.status=1`, []PlanQualifiedColumn{{"o", "status"}}, 0},
		{`u.id>o.user_id`, []PlanQualifiedColumn{{"u", "id"}, {"o", "user_id"}}, 0},
		{`u.id=o.user_id OR u.id=o.owner_id`, []PlanQualifiedColumn{{"u", "id"}, {"o", "user_id"}, {"o", "owner_id"}}, 0},
		{`date(o.created_at)=u.created_at`, []PlanQualifiedColumn{{"o", "created_at"}, {"u", "created_at"}}, 0},
	} {
		t.Run(tc.expression, func(t *testing.T) {
			columns, err := ParsePlanColumnReferences(tc.expression)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(columns, tc.columns) {
				t.Fatalf("residual dependencies=%v want=%v", columns, tc.columns)
			}
			equalities, err := ParsePlanJoinEqualities(tc.expression)
			if err != nil {
				t.Fatal(err)
			}
			if len(equalities) != tc.equalities {
				t.Fatalf("whole condition over-proved=%+v", equalities)
			}
			for _, e := range equalities {
				if e.Left.Qualifier != e.Right.Qualifier {
					t.Fatal("same-relation residual became a cross-relation join key")
				}
			}
		})
	}
}

func BenchmarkExplainProvenance(b *testing.B) {
	const sql = `SELECT d.user_id FROM (SELECT s.uid AS user_id,s.u_age AS user_age FROM (SELECT u.id AS uid,u.age AS u_age FROM users u) s) d WHERE d.user_age>18`
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		s, err := Parse(sql)
		if err != nil {
			b.Fatal(err)
		}
		if _, ok := s.DirectColumnProvenance(ColumnReference{Relation: Identifier{Value: "d"}, Column: Identifier{Value: "user_age"}}); !ok {
			b.Fatal("missing provenance")
		}
	}
}
