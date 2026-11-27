package optimizer

import (
	"testing"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

func TestPoorIndexScanSelectivityNeedsScaleFractionAndAccessCondition(t *testing.T) {
	rule := NewRegistry(poorIndexScanSelectivityRule{minimumTableRows: 10000, minimumOutputRows: 1000, minimumFraction: 0.3})
	context := func() *AnalyzeContext {
		return &AnalyzeContext{
			Statement: catalogTestContext().Statement,
			Relations: []*pgdb.Relation{{OID: 10, Schema: "public", Name: "events", Tuples: 10000}},
			Plan:      &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Index Scan", RelationOID: 10, Schema: "public", Relation: "events", PlanRows: 3000, Conditions: []explain.Condition{{Kind: "Index Cond", Expression: "(status > 0)"}}}},
		}
	}
	positive := context()
	issue := findIssueByRule(rule.Analyze(positive), "PG.POOR_INDEX_SCAN_SELECTIVITY")
	if issue == nil || issue.Table != "events" || issue.Source != "COMBINED" {
		t.Fatalf("issue=%#v", issue)
	}
	for _, mutate := range []func(*AnalyzeContext){
		func(c *AnalyzeContext) { c.Plan.Root.PlanRows = 2999 },
		func(c *AnalyzeContext) { c.Relations[0].Tuples = 9999 },
		func(c *AnalyzeContext) { c.Plan.Root.Conditions = nil },
		func(c *AnalyzeContext) { c.Plan.Root.NodeType = "Index Only Scan" },
		func(c *AnalyzeContext) { c.Relations[0].Name = "other" },
	} {
		ctx := context()
		mutate(ctx)
		if got := rule.Analyze(ctx); len(got) != 0 {
			t.Fatalf("issues=%#v", got)
		}
	}
}
