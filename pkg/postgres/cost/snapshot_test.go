package cost

import (
	"testing"

	sqlplan "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/plan"
)

func TestCurrentCostUsesPostgreSQLPlannerFields(t *testing.T) {
	plan := &sqlplan.PlanNode{
		NodeType:    "Seq Scan",
		StartupCost: 0.42,
		TotalCost:   12.34,
		PlanRows:    100,
		PlanWidth:   16,
	}

	got := CurrentCost(plan)
	if got == nil {
		t.Fatalf("CurrentCost() = nil")
	}
	if got.Source != plannerCostSource {
		t.Fatalf("Source = %q, want %q", got.Source, plannerCostSource)
	}
	if got.StartupCost != 0.42 || got.TotalCost != 12.34 || got.PlanRows != 100 || got.PlanWidth != 16 {
		t.Fatalf("unexpected cost snapshot: %#v", got)
	}
	if got.Metrics["root_node_type"] != "Seq Scan" {
		t.Fatalf("unexpected metrics: %#v", got.Metrics)
	}
}

func TestCurrentCostNilPlan(t *testing.T) {
	if got := CurrentCost(nil); got != nil {
		t.Fatalf("CurrentCost(nil) = %#v, want nil", got)
	}
}
