package optimizer

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

func TestCausalWhereBranchProof(t *testing.T) {
	for _, tc := range []struct {
		name, predicate, filter   string
		explained, scans, missing int
	}{
		{"function", `abs(id)=7`, `(abs(id) = 7)`, 1, 0, 0},
		{"arithmetic", `id+1=7`, `((id + 1) = 7)`, 1, 0, 0},
		{"other conjunct remains", `abs(id)=7 AND label='x'`, `((abs(id) = 7) AND (label = 'x'))`, 1, 0, 1},
		{"same key serves", `abs(id)=7 AND id=7`, `((abs(id) = 7) AND (id = 7))`, 0, 1, 0},
		{"unserved OR branch retained", `abs(id)=7 OR label='x'`, `((abs(id) = 7) OR (label = 'x'))`, 1, 1, 1},
		{"different literal not same leaf", `abs(id)=7`, `(abs(id) = 70)`, 0, 1, 0},
		{"negation not flattened", `NOT(abs(id)=7)`, `(abs(id) <> 7)`, 0, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			index := catalogTestIndex("btree", "id")
			index.Name = "idx_id"
			ctx := whereIndexContext(t, "SELECT id FROM events WHERE "+tc.predicate, index)
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "events", PlanRows: 20000, Conditions: []explain.Condition{{Kind: "Filter", Expression: tc.filter}}}}
			before, _ := json.Marshal(ctx)
			registry := NewRegistry(predicateExpressionRule{}, whereColumnWithoutIndexRule{}, sequentialScanRule{minimumRows: 1000})
			issues := registry.Analyze(ctx)
			explained := 0
			for _, issue := range issues {
				if issue.DescriptionRef != nil && issue.DescriptionRef.ID == predicateObservedScanMessage.ID {
					explained++
					if issue.DescriptionRef.Args["Index"] != "idx_id" || issue.DescriptionRef.Args["Expression"] == "" || issue.DescriptionRef.Args["Rows"] != int64(20000) || issue.DescriptionRef.Args["AccessMethod"] != "Seq Scan" || len(issue.Targets) != 1 || issue.Targets[0].PlanPath != "0" {
						t.Fatalf("lost matched evidence=%#v", issue)
					}
				}
			}
			counts := rules(issues)
			if explained != tc.explained || counts["PG.SEQUENTIAL_SCAN"] != tc.scans || counts["PG.WHERE_COLUMN_WITHOUT_INDEX"] != tc.missing {
				t.Fatalf("causal=%d counts=%v expected %d/%d/%d", explained, counts, tc.explained, tc.scans, tc.missing)
			}
			prepared, err := registry.PrepareAnalysis(context.Background(), ctx)
			if err != nil {
				t.Fatal(err)
			}
			continued, err := prepared.Continue(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(issues, continued) {
				t.Fatalf("stage changed causal result: direct=%#v staged=%#v", issues, continued)
			}
			after, _ := json.Marshal(ctx)
			if string(before) != string(after) {
				t.Fatal("coordination mutated shared input")
			}
		})
	}
}

func TestCausalJoinOccurrenceProof(t *testing.T) {
	for _, tc := range []struct {
		name, kind, sql, condition, alias string
		want                              bool
	}{
		{"inner function", "Inner", `SELECT u.id FROM users u JOIN orders o ON abs(o.age)=u.age`, `(abs(o.age) = u.age)`, "o", true},
		{"left non-preserved", "Left", `SELECT u.id FROM users u LEFT JOIN orders o ON abs(o.age)=u.age`, `(abs(o.age) = u.age)`, "o", true},
		{"right non-preserved", "Right", `SELECT u.id FROM users u RIGHT JOIN orders o ON abs(u.age)=o.age`, `(abs(u.age) = o.age)`, "u", true},
		{"left preserved scan independent", "Left", `SELECT u.id FROM users u LEFT JOIN orders o ON abs(u.age)=o.age`, `(abs(u.age) = o.age)`, "u", false},
		{"semi outer retained", "Semi", `SELECT u.id FROM users u JOIN orders o ON abs(u.age)=o.age`, `(abs(u.age) = o.age)`, "u", false},
		{"anti outer retained", "Anti", `SELECT u.id FROM users u JOIN orders o ON abs(u.age)=o.age`, `(abs(u.age) = o.age)`, "u", false},
		{"full preserved", "Full", `SELECT u.id FROM users u FULL JOIN orders o ON abs(o.age)=u.age`, `(abs(o.age) = u.age)`, "o", false},
		{"arithmetic", "Inner", `SELECT u.id FROM users u JOIN orders o ON o.age+1=u.age`, `((o.age + 1) = u.age)`, "o", true},
		{"other alias native", "Inner", `SELECT u.id FROM users u JOIN orders o ON abs(o.age)=u.age`, `(abs(u.age) = o.age)`, "o", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := migrationDynamicContext(t, tc.sql)
			for _, relation := range ctx.Relations {
				index := catalogTestIndex("btree", "age")
				index.Name = "idx_" + relation.Name + "_age"
				relation.Indexes = []pgdb.Index{index}
			}
			ctx.Plan = migrationAuditJoinPlan()
			ctx.Plan.Root.JoinType = tc.kind
			ctx.Plan.Root.Conditions = []explain.Condition{{Kind: "Hash Cond", Expression: tc.condition}}
			registry := NewRegistry(predicateExpressionRule{}, sequentialScanRule{minimumRows: 1000})
			issues := registry.Analyze(ctx)
			explained := 0
			for _, issue := range issues {
				if issue.DescriptionRef != nil && issue.DescriptionRef.ID == predicateObservedScanMessage.ID {
					explained++
					if len(issue.Targets) != 1 || issue.Targets[0].Alias != tc.alias || issue.DescriptionRef.Args["Index"] == "" || issue.DescriptionRef.Args["Expression"] == "" {
						t.Fatalf("join ownership=%#v", issue)
					}
				}
			}
			if explained != boolCount(tc.want) || rules(issues)["PG.SEQUENTIAL_SCAN"] != 2-boolCount(tc.want) {
				t.Fatalf("explained=%d issues=%v", explained, rules(issues))
			}
		})
	}
}

func TestCausalLeadingWildcardNativeOperator(t *testing.T) {
	for _, tc := range []struct {
		predicate, filter string
		want              int
	}{
		{`label LIKE '%x%'`, `(label ~~ '%x%'::text)`, 1},
		{`label LIKE '_x%'`, `(label ~~ '_x%'::text)`, 1},
		{`label LIKE '%x%'`, `(label ~~ '%y%'::text)`, 0},
		{`label LIKE '%x%' AND id=2`, `((label ~~ '%x%'::text) AND (id = 2))`, 1},
	} {
		t.Run(tc.predicate+tc.filter, func(t *testing.T) {
			index := catalogTestIndex("btree", "label")
			index.Name = "idx_label"
			ctx := whereIndexContext(t, "SELECT id FROM events WHERE "+tc.predicate, index)
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{Path: "0", NodeType: "Seq Scan", Schema: "public", Relation: "events", Alias: "events", PlanRows: 20000, Conditions: []explain.Condition{{Kind: "Filter", Expression: tc.filter}}}}
			issues := NewRegistry(leadingWildcardLikeRule{}, whereColumnWithoutIndexRule{}, sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
			observed := 0
			for _, issue := range issues {
				if issue.DescriptionRef != nil && issue.DescriptionRef.ID == predicateObservedScanMessage.ID {
					observed++
					if issue.DescriptionRef.Args["Index"] != "idx_label" || issue.DescriptionRef.Args["Expression"] == "" {
						t.Fatalf("wildcard proof=%#v", issue)
					}
				}
			}
			if observed != tc.want || rules(issues)["PG.SEQUENTIAL_SCAN"] != 1-tc.want {
				t.Fatalf("matched=%d issues=%v", observed, rules(issues))
			}
			if tc.predicate == `label LIKE '%x%' AND id=2` && rules(issues)["PG.WHERE_COLUMN_WITHOUT_INDEX"] != 1 {
				t.Fatal("independent missing id diagnostic lost")
			}
		})
	}
}
