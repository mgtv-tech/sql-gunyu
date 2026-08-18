package cost

import (
	coreresult "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/result"
	sqlplan "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/plan"
)

const plannerCostSource = "postgresql_planner"

// Estimator reads PostgreSQL planner costs from normalized EXPLAIN plans.
type Estimator struct{}

// NewEstimator creates a PostgreSQL planner-cost estimator.
func NewEstimator() *Estimator {
	return &Estimator{}
}

// CurrentCost returns the current PostgreSQL planner cost snapshot.
func (e *Estimator) CurrentCost(plan *sqlplan.PlanNode) *coreresult.CostSnapshot {
	if plan == nil {
		return nil
	}
	return &coreresult.CostSnapshot{
		StartupCost: plan.StartupCost,
		TotalCost:   plan.TotalCost,
		PlanRows:    plan.PlanRows,
		PlanWidth:   plan.PlanWidth,
		Source:      plannerCostSource,
		Metrics: map[string]any{
			"root_node_type": plan.NodeType,
		},
	}
}

// CurrentCost returns the current PostgreSQL planner cost snapshot using the
// default estimator.
func CurrentCost(plan *sqlplan.PlanNode) *coreresult.CostSnapshot {
	return NewEstimator().CurrentCost(plan)
}
