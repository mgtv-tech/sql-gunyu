package optimizer

import (
	"encoding/json"
	"testing"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
)

func TestPartitionPruningIneffectiveUsesCatalogLeafInventory(t *testing.T) {
	relation := &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Kind: "p"}
	for oid := uint32(11); oid <= 18; oid++ {
		relation.PartitionInventory = append(relation.PartitionInventory, pgdb.Partition{RelationOID: oid, ParentOID: 10, Schema: "public", Name: "events_part"})
	}
	plan := &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Append"}}
	for oid := uint32(11); oid <= 17; oid++ {
		plan.Root.Children = append(plan.Root.Children, &explain.PlanNode{NodeType: "Seq Scan", RelationOID: oid})
	}
	rule := NewRegistry(partitionPruningIneffectiveRule{minimumPartitions: 8, minimumFraction: 0.8})
	issues := rule.Analyze(&AnalyzeContext{Statement: catalogTestContext().Statement, Plan: plan, Relations: []*pgdb.Relation{relation}})
	issue := findIssueByRule(issues, "PG.PARTITION_PRUNING_INEFFECTIVE")
	if issue == nil || issue.Table != "events" || issue.Source != "COMBINED" {
		t.Fatalf("issues=%#v", issues)
	}

	plan.Root.Children = plan.Root.Children[:6]
	if got := rule.Analyze(&AnalyzeContext{Statement: catalogTestContext().Statement, Plan: plan, Relations: []*pgdb.Relation{relation}}); len(got) != 0 {
		t.Fatalf("well-pruned plan issues=%#v", got)
	}
	if got := rule.Analyze(&AnalyzeContext{Statement: catalogTestContext().Statement, Plan: plan}); len(got) != 0 {
		t.Fatalf("Append without catalog must not be treated as partitioning: %#v", got)
	}
}

func TestPartitionPruningIneffectiveUsesRuntimeStartedChildren(t *testing.T) {
	relation := &pgdb.Relation{OID: 10, Schema: "public", Name: "events", Kind: "p"}
	root := &explain.PlanNode{NodeType: "Append"}
	for oid := uint32(11); oid <= 18; oid++ {
		relation.PartitionInventory = append(relation.PartitionInventory, pgdb.Partition{RelationOID: oid, ParentOID: 10})
		loops := []byte("1")
		if oid >= 16 {
			loops = []byte("0")
		}
		root.Children = append(root.Children, &explain.PlanNode{NodeType: "Seq Scan", RelationOID: oid, NativeAttrs: map[string]json.RawMessage{"Actual Loops": loops}})
	}
	rule := NewRegistry(partitionPruningIneffectiveRule{minimumPartitions: 8, minimumFraction: 0.8})
	if got := rule.Analyze(&AnalyzeContext{Statement: catalogTestContext().Statement, Plan: &explain.NativePlan{Root: root}, Relations: []*pgdb.Relation{relation}}); len(got) != 0 {
		t.Fatalf("runtime-pruned plan issues=%#v", got)
	}
}
