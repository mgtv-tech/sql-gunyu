package optimizer

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

func partitionReviewContext(t *testing.T) *AnalyzeContext {
	t.Helper()
	relation := &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Kind: "p"}
	var children []string
	for i := 1; i <= 8; i++ {
		name := fmt.Sprintf("events_%d", i)
		relation.PartitionInventory = append(relation.PartitionInventory, pgdb.Partition{RelationOID: uint32(10 + i), ParentOID: 10, Schema: "public", Name: name})
		children = append(children, fmt.Sprintf(`{"Node Type":"Seq Scan","Schema":"public","Relation Name":%q,"Plan Rows":1000}`, name))
	}
	plan, err := explain.Decode([]byte(`[{"Plan":{"Node Type":"Append","Plan Rows":8000,"Plans":[`+strings.Join(children, ",")+`]}}]`), "17.2")
	if err != nil {
		t.Fatal(err)
	}
	return &AnalyzeContext{Statement: catalogTestContext().Statement, Relations: []*pgdb.Relation{relation}, Plan: plan}
}

func TestPartitionPruningNativeIdentityAndEvidenceBoundaries(t *testing.T) {
	rule := NewRegistry(partitionPruningIneffectiveRule{minimumPartitions: 8, minimumFraction: 0.8})
	for _, tt := range []struct {
		name   string
		mutate func(*AnalyzeContext)
		want   int
	}{
		{"native schema and name without OID", func(*AnalyzeContext) {}, 1},
		{"ordinary inheritance is not partitioning", func(c *AnalyzeContext) { c.Relations[0].Kind = "r" }, 0},
		{"unknown kind", func(c *AnalyzeContext) { c.Relations[0].Kind = "" }, 0},
		{"schema absent", func(c *AnalyzeContext) {
			for _, n := range c.Plan.Root.Children {
				n.Schema = ""
			}
		}, 0},
		{"wrong schema", func(c *AnalyzeContext) {
			for _, n := range c.Plan.Root.Children {
				n.Schema = "archive"
			}
		}, 0},
		{"ambiguous inventory names", func(c *AnalyzeContext) {
			for i := range c.Relations[0].PartitionInventory {
				c.Relations[0].PartitionInventory[i].Name = "same"
			}
			for _, n := range c.Plan.Root.Children {
				n.Relation = "same"
			}
		}, 0},
		{"wrong nonzero OID cannot fall back", func(c *AnalyzeContext) {
			for _, n := range c.Plan.Root.Children {
				n.RelationOID = 999
			}
		}, 0},
		{"unrelated subplan scans", func(c *AnalyzeContext) {
			for _, n := range c.Plan.Root.Children {
				n.ParentRelationship = "SubPlan"
			}
		}, 0},
		{"unstarted Append", func(c *AnalyzeContext) {
			c.Plan.Root.NativeAttrs = map[string]json.RawMessage{"Actual Loops": json.RawMessage("0")}
		}, 0},
		{"partial runtime cannot count unknown children", func(c *AnalyzeContext) {
			c.Plan.Root.Children[0].NativeAttrs = map[string]json.RawMessage{"Actual Loops": json.RawMessage("0")}
		}, 0},
		{"invalid runtime", func(c *AnalyzeContext) {
			c.Plan.Root.Children[0].NativeAttrs = map[string]json.RawMessage{"Actual Loops": json.RawMessage("-1")}
		}, 0},
		{"disconnected inventory", func(c *AnalyzeContext) {
			for i := range c.Relations[0].PartitionInventory {
				c.Relations[0].PartitionInventory[i].ParentOID = 99
			}
		}, 0},
		{"partitioned empty child is not a leaf", func(c *AnalyzeContext) { c.Relations[0].PartitionInventory[0].Strategy = "r" }, 0},
		{"duplicate physical scan counted once", func(c *AnalyzeContext) {
			c.Plan.Root.Children = c.Plan.Root.Children[:6]
			c.Plan.Root.Children = append(c.Plan.Root.Children, c.Plan.Root.Children[0], c.Plan.Root.Children[0])
		}, 0},
		{"multi-level inventory", func(c *AnalyzeContext) {
			for i := range c.Relations[0].PartitionInventory {
				c.Relations[0].PartitionInventory[i].ParentOID = 100
			}
			c.Relations[0].PartitionInventory = append(c.Relations[0].PartitionInventory, pgdb.Partition{RelationOID: 100, ParentOID: 10, Strategy: "r"})
		}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := partitionReviewContext(t)
			tt.mutate(ctx)
			issues := rule.Analyze(ctx)
			if len(issues) != tt.want {
				t.Fatalf("issues=%#v", issues)
			}
			if len(issues) > 0 {
				issue := issues[0]
				if issue.Rule != "PG.PARTITION_PRUNING_INEFFECTIVE" || issue.Source != "COMBINED" || issue.Category != "PERFORMANCE" || issue.Type != "PARTITION_PRUNING_INEFFECTIVE" || issue.Severity != analysis.SeverityWarning || issue.Clause != "PLAN" || issue.Schema != "public" || issue.Table != "events" || issue.Description.Text == "" || len(issue.Suggestions) != 0 {
					t.Fatalf("semantic fields=%#v", issue)
				}
			}
		})
	}
}

func BenchmarkPartitionInventoryNativeNameMatching(b *testing.B) {
	for _, count := range []int{8, 1000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			relation := &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Kind: "p"}
			root := &explain.PlanNode{NodeType: "Append"}
			for i := 0; i < count; i++ {
				name := fmt.Sprintf("events_%d", i)
				relation.PartitionInventory = append(relation.PartitionInventory, pgdb.Partition{RelationOID: uint32(11 + i), ParentOID: 10, Schema: "public", Name: name})
				root.Children = append(root.Children, &explain.PlanNode{NodeType: "Seq Scan", Schema: "public", Relation: name})
			}
			ctx := &AnalyzeContext{Statement: catalogTestContext().Statement, Relations: []*pgdb.Relation{relation}, Plan: &explain.NativePlan{Root: root}}
			rule := NewRegistry(partitionPruningIneffectiveRule{minimumPartitions: 8, minimumFraction: 0.8})
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				rule.Analyze(ctx)
			}
		})
	}
}

func TestPartitionPruningInventoryOrderAndSharedPlanRemainStable(t *testing.T) {
	ctx := partitionReviewContext(t)
	other := *ctx.Relations[0]
	other.OID = 100
	other.Name = "history"
	other.PartitionInventory = append([]pgdb.Partition(nil), other.PartitionInventory...)
	for i := range other.PartitionInventory {
		other.PartitionInventory[i].ParentOID = 100
		ctx.Relations[0].PartitionInventory[i].ParentOID = 100
	}
	ctx.Relations[0].PartitionInventory = append(ctx.Relations[0].PartitionInventory, pgdb.Partition{RelationOID: 100, ParentOID: 10, Schema: "public", Name: "history", Strategy: "r"})
	ctx.Relations = append(ctx.Relations, &other)
	rule := NewRegistry(partitionPruningIneffectiveRule{minimumPartitions: 8, minimumFraction: 0.8})
	before, _ := json.Marshal(ctx)
	first := rule.Analyze(ctx)
	if len(first) != 2 {
		t.Fatalf("first matching inventory hid another result: %#v", first)
	}
	after, _ := json.Marshal(ctx)
	if string(before) != string(after) {
		t.Fatal("analysis mutated evidence")
	}
	ctx.Relations[0], ctx.Relations[1] = ctx.Relations[1], ctx.Relations[0]
	for _, relation := range ctx.Relations {
		for i, j := 0, len(relation.PartitionInventory)-1; i < j; i, j = i+1, j-1 {
			relation.PartitionInventory[i], relation.PartitionInventory[j] = relation.PartitionInventory[j], relation.PartitionInventory[i]
		}
	}
	if got := rule.Analyze(ctx); !reflect.DeepEqual(got, first) {
		t.Fatalf("inventory order changed output: %#v", got)
	}
}
