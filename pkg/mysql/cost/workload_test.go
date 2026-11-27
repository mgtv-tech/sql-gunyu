package cost

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

type workloadTestBackend struct{ costs map[*LogicalQuery]float64 }

func (workloadTestBackend) Name() string { return "TEST" }
func (b workloadTestBackend) Optimize(_ context.Context, query *LogicalQuery, _ *PhysicalDesign, _ OptimizeOptions) (*QueryPlanEstimate, error) {
	cost := b.costs[query]
	return &QueryPlanEstimate{Valid: true, TotalCost: cost, Root: &PlanNode{Operator: PlanTableScan, TotalCost: cost}}, nil
}

func TestEvaluateWorkloadWeightsStatementsAndStorage(t *testing.T) {
	read, write := &LogicalQuery{}, &LogicalQuery{}
	index := db.NewVirtualIndex("orders", "idx_tenant", []string{"tenant_id"}, &db.IndexStats{IndexPages: 128})
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		tableKey("orders"): {AddedIndexes: []*db.VirtualIndex{index}},
	}}
	estimate, err := EvaluateWorkload(context.Background(), workloadTestBackend{costs: map[*LogicalQuery]float64{
		read: 10, write: 30,
	}}, []WorkloadStatement{{Query: read, Frequency: 100}, {Query: write, Frequency: 2}}, design, WorkloadOptions{StoragePenaltyPerMiB: 5})
	if err != nil {
		t.Fatal(err)
	}
	if !estimate.Valid || estimate.StatementCost != 1060 || estimate.AddedStorageBytes != 2*1024*1024 || estimate.StoragePenalty != 10 || estimate.TotalCost != 1070 {
		t.Fatalf("estimate=%+v", estimate)
	}
}

func TestEvaluateWorkloadEnforcesStorageBudget(t *testing.T) {
	query := &LogicalQuery{}
	index := db.NewVirtualIndex("orders", "idx_tenant", []string{"tenant_id"}, &db.IndexStats{IndexPages: 2})
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		tableKey("orders"): {AddedIndexes: []*db.VirtualIndex{index}},
	}}
	estimate, err := EvaluateWorkload(context.Background(), workloadTestBackend{costs: map[*LogicalQuery]float64{query: 1}},
		[]WorkloadStatement{{Query: query, Frequency: 1}}, design, WorkloadOptions{MaxAddedIndexStorageBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	if estimate.Valid || len(estimate.Unsupported) == 0 {
		t.Fatalf("estimate=%+v", estimate)
	}
}
