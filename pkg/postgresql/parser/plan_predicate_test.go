package parser

import (
	"reflect"
	"testing"
)

func TestParsePlanPredicateShape(t *testing.T) {
	numeric := func(value float64) *float64 { return &value }
	tests := []struct {
		name       string
		expression string
		connector  PlanPredicateConnector
		terms      []PlanPredicateTerm
	}{
		{
			name: "single equality", expression: "orders.tenant_id = 42", connector: PlanPredicateSingle,
			terms: []PlanPredicateTerm{{Column: "tenant_id", Operator: "=", Kind: PredicateEquality, Value: "42", HasValue: true, NumericValue: numeric(42)}},
		},
		{
			name: "and residual", expression: "(tenant_id = 42) AND (status = 'open'::text)", connector: PlanPredicateAnd,
			terms: []PlanPredicateTerm{
				{Column: "tenant_id", Operator: "=", Kind: PredicateEquality, Value: "42", HasValue: true, NumericValue: numeric(42)},
				{Column: "status", Operator: "=", Kind: PredicateEquality, Value: "open", HasValue: true},
			},
		},
		{
			name: "same-column or ranges", expression: "(amount < '-1'::numeric) OR (amount > '1000000'::numeric)", connector: PlanPredicateOr,
			terms: []PlanPredicateTerm{
				{Column: "amount", Operator: "<", Kind: PredicateRange, Value: "-1", HasValue: true, NumericValue: numeric(-1)},
				{Column: "amount", Operator: ">", Kind: PredicateRange, Value: "1000000", HasValue: true, NumericValue: numeric(1000000)},
			},
		},
		{
			name: "cross-column or", expression: "(tenant_id = 42) OR (status = 'rare'::text)", connector: PlanPredicateOr,
			terms: []PlanPredicateTerm{
				{Column: "tenant_id", Operator: "=", Kind: PredicateEquality, Value: "42", HasValue: true, NumericValue: numeric(42)},
				{Column: "status", Operator: "=", Kind: PredicateEquality, Value: "rare", HasValue: true},
			},
		},
		{
			name: "reversed numeric range", expression: "42 < orders.tenant_id", connector: PlanPredicateSingle,
			terms: []PlanPredicateTerm{{Column: "tenant_id", Operator: ">", Kind: PredicateRange, Value: "42", HasValue: true, NumericValue: numeric(42)}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := ParsePlanPredicateShape(test.expression)
			if err != nil {
				t.Fatal(err)
			}
			if got.Connector != test.connector || !reflect.DeepEqual(got.Terms, test.terms) {
				t.Fatalf("shape=%#v want connector=%s terms=%#v", got, test.connector, test.terms)
			}
		})
	}
}

func TestParsePlanPredicateShapeRejectsUnsafeBooleanForms(t *testing.T) {
	for _, expression := range []string{
		"NOT (tenant_id = 42)",
		"tenant_id = 42 AND (status = 'open' OR region_id = 7)",
		"lower(status) = 'open'",
	} {
		shape, err := ParsePlanPredicateShape(expression)
		if err != nil {
			t.Fatal(err)
		}
		if shape.Connector != PlanPredicateOther {
			t.Fatalf("expression %q shape=%#v want OTHER", expression, shape)
		}
	}
}

func TestParsePlanJoinEqualities(t *testing.T) {
	got, err := ParsePlanJoinEqualities("(o.account_id = a.id) AND (o.tenant_id = a.tenant_id)")
	if err != nil {
		t.Fatal(err)
	}
	want := []PlanJoinEquality{
		{Left: PlanQualifiedColumn{Qualifier: "o", Column: "account_id"}, Right: PlanQualifiedColumn{Qualifier: "a", Column: "id"}},
		{Left: PlanQualifiedColumn{Qualifier: "o", Column: "tenant_id"}, Right: PlanQualifiedColumn{Qualifier: "a", Column: "tenant_id"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("equalities=%#v want=%#v", got, want)
	}
}

func TestParsePlanJoinEqualitiesRejectsUnsafeShapes(t *testing.T) {
	for _, expression := range []string{
		"o.account_id > a.id",
		"o.account_id = a.id OR o.tenant_id = a.tenant_id",
		"account_id = a.id",
		"o.account_id = 42",
	} {
		got, err := ParsePlanJoinEqualities(expression)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Fatalf("expression %q equalities=%#v want none", expression, got)
		}
	}
}

func TestParsePlanColumnReferences(t *testing.T) {
	got, err := ParsePlanColumnReferences("COALESCE(o.amount, 0) + a.credit_limit")
	if err != nil {
		t.Fatal(err)
	}
	want := []PlanQualifiedColumn{{Qualifier: "o", Column: "amount"}, {Qualifier: "a", Column: "credit_limit"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("references=%#v want=%#v", got, want)
	}
}

func TestParsePlanMinMaxExpression(t *testing.T) {
	function, column, ok, err := ParsePlanMinMaxExpression("max(o.amount)")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || function != "max" || column != (PlanQualifiedColumn{Qualifier: "o", Column: "amount"}) {
		t.Fatalf("function=%q column=%#v ok=%v", function, column, ok)
	}
	for _, expression := range []string{"avg(o.amount)", "max(o.amount + 1)", "max(o.amount, o.id)"} {
		_, _, ok, err := ParsePlanMinMaxExpression(expression)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			t.Fatalf("unsafe min/max expression %q was accepted", expression)
		}
	}
}
