package explain

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

func TestDecodePostgreSQL16FixtureAndPublicSummary(t *testing.T) {
	plan := decodeFixture(t, "testdata/postgresql16_hash_join.json", "16.6")
	if plan.Root.NodeType != "Hash Join" || plan.Root.TotalCost != 48.2 || plan.Root.PlanRows != 10 {
		t.Fatalf("root=%#v", plan.Root)
	}
	if plan.Root.Path != "0" || plan.Root.Children[0].Path != "0/0" || plan.Root.Children[1].Children[0].Path != "0/1/0" {
		t.Fatalf("paths=%q %q %q", plan.Root.Path, plan.Root.Children[0].Path, plan.Root.Children[1].Children[0].Path)
	}
	if got := plan.Settings; !reflect.DeepEqual(got, []PlannerSetting{{Name: "random_page_cost", Value: "4"}, {Name: "work_mem", Value: "4MB"}}) {
		t.Fatalf("settings=%#v", got)
	}

	summary := Summarize(plan)
	if summary.Engine != analysis.EnginePostgreSQL || summary.TotalCost == nil || *summary.TotalCost != 48.2 || summary.RootNodeType != "Hash Join" || summary.EstimatedRows != 10 {
		t.Fatalf("summary=%#v", summary)
	}
	wantRelations := []analysis.NativeRelationAccess{
		{Schema: "public", Relation: "accounts", Alias: "a", NativeMethod: "Seq Scan", EstimatedRows: 1000},
		{Schema: "public", Relation: "events", Alias: "e", NativeMethod: "Index Scan", IndexUsed: "events_account_id_idx", EstimatedRows: 20},
	}
	if !reflect.DeepEqual(summary.Relations, wantRelations) {
		t.Fatalf("relations\nwant: %#v\ngot:  %#v", wantRelations, summary.Relations)
	}
}

func TestDecodePostgreSQL17ParallelPartitionFixture(t *testing.T) {
	plan := decodeFixture(t, "testdata/postgresql17_parallel_partition.json", "17.2")
	if plan.Root.NodeType != "Gather" || plan.Root.Children[0].NodeType != "Append" || !plan.Root.Children[0].ParallelAware {
		t.Fatalf("parallel/partition plan=%#v", plan.Root)
	}
	if plan.Root.Children[0].Children[1].NodeType != "Parallel Index Only Scan" || plan.Root.Children[0].Children[1].IndexName != "orders_2027_status_idx" {
		t.Fatalf("index-only node=%#v", plan.Root.Children[0].Children[1])
	}
	if _, ok := plan.Root.NativeAttrs["Workers Planned"]; !ok {
		t.Fatalf("native workers attribute not retained: %#v", plan.Root.NativeAttrs)
	}
	if _, ok := plan.Root.Children[0].NativeAttrs["Subplans Removed"]; !ok {
		t.Fatalf("partition attribute not retained: %#v", plan.Root.Children[0].NativeAttrs)
	}
}

func TestDecodeUnknownNodeRetainsRawAttributesAndDegrades(t *testing.T) {
	raw := []byte(`[{
      "Plan": {
        "Node Type": "Acme Custom Scan",
        "Startup Cost": 1,
        "Total Cost": 2,
        "Plan Rows": 3,
        "Plan Width": 4,
        "Extension Field": {"mode":"fast"},
        "Plans": [{
          "Node Type": "Seq Scan",
          "Schema": "public",
          "Relation Name": "items",
          "Alias": "items",
          "Startup Cost": 0,
          "Total Cost": 1,
          "Plan Rows": 3,
          "Plan Width": 4
        }]
      }
    }]`)
	plan, err := Decode(raw, "17.2")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Root.Known || plan.Root.NodeType != "Acme Custom Scan" || len(plan.Root.Children) != 1 {
		t.Fatalf("unknown node=%#v", plan.Root)
	}
	attribute := plan.Root.NativeAttrs["Extension Field"]
	var decoded map[string]string
	if err := json.Unmarshal(attribute, &decoded); err != nil || decoded["mode"] != "fast" {
		t.Fatalf("raw attribute=%s error=%v", attribute, err)
	}
	summary := Summarize(plan)
	if len(summary.Limitations) != 1 || summary.Limitations[0].Code != analysis.DiagnosticUnknownPlanNode || summary.Limitations[0].Feature != "Acme Custom Scan" {
		t.Fatalf("limitations=%#v", summary.Limitations)
	}
}

func decodeFixture(t *testing.T, name, version string) *NativePlan {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := Decode(raw, version)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	return plan
}
