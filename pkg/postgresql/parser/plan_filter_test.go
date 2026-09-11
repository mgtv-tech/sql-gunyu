package parser

import (
	"reflect"
	"testing"
)

func TestParsePlanFilterTermsRetainsDirectQualifiedColumns(t *testing.T) {
	for _, test := range []struct {
		name       string
		expression string
		want       []PlanFilterTerm
	}{
		{
			name: "same alias OR", expression: `(e.id = 1) OR (e.id = 2)`,
			want: []PlanFilterTerm{
				{Column: ColumnReference{Relation: Identifier{Value: "e", Original: "e"}, Column: Identifier{Value: "id", Original: "id"}}, Operator: "="},
				{Column: ColumnReference{Relation: Identifier{Value: "e", Original: "e"}, Column: Identifier{Value: "id", Original: "id"}}, Operator: "="},
			},
		},
		{
			name: "null", expression: `"Audit"."Events"."ID" IS NULL`,
			want: []PlanFilterTerm{{Column: ColumnReference{Schema: Identifier{Value: "Audit", Original: `"Audit"`, Quoted: true}, Relation: Identifier{Value: "Events", Original: `"Events"`, Quoted: true}, Column: Identifier{Value: "ID", Original: `"ID"`, Quoted: true}}, Operator: "IS NULL"}},
		},
		{
			name: "scalar array", expression: `e.id = ANY ('{1,2}'::integer[])`,
			want: []PlanFilterTerm{{Column: ColumnReference{Relation: Identifier{Value: "e", Original: "e"}, Column: Identifier{Value: "id", Original: "id"}}, Operator: "="}},
		},
		{
			name: "between", expression: `e.id BETWEEN 1 AND 2`,
			want: []PlanFilterTerm{{Column: ColumnReference{Relation: Identifier{Value: "e", Original: "e"}, Column: Identifier{Value: "id", Original: "id"}}, Operator: "BETWEEN"}},
		},
		{
			name: "reversed", expression: `7 < e.id`,
			want: []PlanFilterTerm{{Column: ColumnReference{Relation: Identifier{Value: "e", Original: "e"}, Column: Identifier{Value: "id", Original: "id"}}, Operator: ">"}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, ok := ParsePlanFilterTerms(test.expression)
			if !ok || len(got) != len(test.want) {
				t.Fatalf("terms=%#v ok=%v want=%#v", got, ok, test.want)
			}
			for i := range got {
				got[i].Column.Location = Location{}
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("terms=%#v want=%#v", got, test.want)
			}
		})
	}
}

func TestParsePlanFilterTermsRejectsUnsafePeersAndTrees(t *testing.T) {
	for _, expression := range []string{
		`e.id = other.id`,
		`e.id = $1`,
		`abs(e.id) = 1`,
		`NOT (e.id = 1)`,
		`e.id IS NOT NULL`,
		`e.id = ANY (ARRAY[other.id])`,
		`e.id = 1 AND abs(e.id) = 1`,
		`e.id = 1; DROP TABLE important`,
	} {
		if terms, ok := ParsePlanFilterTerms(expression); ok || len(terms) != 0 {
			t.Fatalf("expression=%q terms=%#v ok=%v", expression, terms, ok)
		}
	}
}
