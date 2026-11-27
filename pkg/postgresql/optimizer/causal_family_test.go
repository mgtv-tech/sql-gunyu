package optimizer

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

func TestCausalFunctionAndArithmeticFamilies(t *testing.T) {
	for _, tc := range []struct{ name, predicate, filter, column string }{
		{"date", `date(created_at)=DATE '2023-01-01'`, `(date(created_at) = '2023-01-01'::date)`, "created_at"},
		{"abs", `abs(id)=2`, `(abs(id) = 2)`, "id"},
		{"upper", `upper(label)='X'`, `(upper(label) = 'X'::text)`, "label"},
		{"substring", `substring(label,1,2)='ab'`, `("substring"(label, 1, 2) = 'ab'::text)`, "label"},
		{"concat", `concat(label,'x')='ab'`, `(concat(label, 'x') = 'ab'::text)`, "label"},
		{"left_plus", `id+1=2`, `((id + 1) = 2)`, "id"},
		{"right_plus", `1+id=2`, `((1 + id) = 2)`, "id"},
		{"multiply", `id*2>10`, `((id * 2) > 10)`, "id"},
		{"modulo", `id%2=0`, `((id % 2) = 0)`, "id"},
		// With int4 input, PostgreSQL / preserves the source integer DIV meaning;
		// PostgreSQL # is integer XOR (^ means exponentiation in PostgreSQL).
		{"integer_division", `id/2=1`, `((id / 2) = 1)`, "id"},
		{"bit_and", `id&1=1`, `((id & 1) = 1)`, "id"},
		{"bit_xor", `id#1=1`, `((id # 1) = 1)`, "id"},
		{"left_shift", `id<<1=2`, `((id << 1) = 2)`, "id"},
		{"right_shift", `id>>1=2`, `((id >> 1) = 2)`, "id"},
		{"bit_not", `~id=1`, `((~ id) = 1)`, "id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			index := catalogTestIndex("btree", tc.column)
			index.Name = "idx_wrapped"
			ctx := whereIndexContext(t, "SELECT id FROM events WHERE "+tc.predicate, index)
			ctx.Relations[0].Columns = append(ctx.Relations[0].Columns, pgdb.Column{AttributeNumber: 4, Name: "created_at", TypeOID: 1114, TypeName: "timestamp"})
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "events", PlanRows: 20000, Conditions: []explain.Condition{{Kind: "Filter", Expression: tc.filter}}}}
			original, _ := json.Marshal(ctx)
			issues := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
			if len(issues) != 1 || issues[0].Rule != "PG.PREDICATE_EXPRESSION" || issues[0].Column != tc.column || issues[0].Severity != analysis.SeverityWarning || issues[0].Source != analysis.IssueSourceCombined || issues[0].DescriptionRef == nil || issues[0].DescriptionRef.ID != predicateObservedScanMessage.ID || issues[0].DescriptionRef.Args["Index"] != "idx_wrapped" || issues[0].DescriptionRef.Args["Expression"] == "" || issues[0].DescriptionRef.Args["Rows"] != int64(20000) || len(issues[0].Targets) != 1 || issues[0].Targets[0].PlanPath != "0" {
				t.Fatalf("family lost exact blocked expression/native evidence=%#v", issues)
			}
			after, _ := json.Marshal(ctx)
			if string(original) != string(after) {
				t.Fatal("family mutated input")
			}
		})
	}
}

func TestCausalPreEscalatedFactIsUntouched(t *testing.T) {
	index := catalogTestIndex("btree", "id")
	index.Name = "idx_id"
	ctx := whereIndexContext(t, `SELECT id FROM events WHERE abs(id)=2`, index)
	ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "events", PlanRows: 20000, Conditions: []explain.Condition{{Kind: "Filter", Expression: `(abs(id) = 2)`}}}}
	issues := predicateExpressionRule{}.Analyze(ctx)
	issues[0].Severity = analysis.SeverityError
	issues = append(issues, (sequentialScanRule{minimumRows: 1000}).Analyze(ctx)...)
	before, _ := json.Marshal(issues)
	got := coordinateDiagnosticIssues(ctx, issues)
	if !reflect.DeepEqual(issues, got) {
		t.Fatalf("pre-escalated fact coordinated=%#v", got)
	}
	after, _ := json.Marshal(issues)
	if string(before) != string(after) {
		t.Fatal("severity boundary mutated source facts")
	}
}
