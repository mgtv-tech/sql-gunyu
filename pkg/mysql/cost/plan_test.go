package cost

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func TestPlanNodeCostForRowsHonorsBlockingStartupCost(t *testing.T) {
	pipeline := &PlanNode{StartupCost: 10, RunCost: 90, TotalCost: 100, OutputRows: 1000, Pipeline: true}
	if got := pipeline.CostForRows(100); got != 19 {
		t.Fatalf("pipeline CostForRows = %v, want 19", got)
	}
	blocking := &PlanNode{StartupCost: 100, RunCost: 0, TotalCost: 100, OutputRows: 1000, Pipeline: false}
	if got := blocking.CostForRows(100); got != 100 {
		t.Fatalf("blocking CostForRows = %v, want 100", got)
	}
}

func TestPhysicalDesignKeepsBaselineIndexesAndDeduplicatesCandidates(t *testing.T) {
	existing := &db.VirtualIndex{TableL: "orders", Name: "idx_user", ColumnsL: []string{"user_id"}}
	added := &db.VirtualIndex{TableL: "orders", Name: "idx_user_duplicate", ColumnsL: []string{"user_id"}}
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		tableKey("orders"): {ExistingIndexes: []*db.VirtualIndex{existing}, AddedIndexes: []*db.VirtualIndex{added}},
	}}
	indexes := design.AvailableIndexes(tableKey("orders"))
	if len(indexes) != 1 || indexes[0] != existing {
		t.Fatalf("available indexes = %#v, want baseline index only once", indexes)
	}
}
