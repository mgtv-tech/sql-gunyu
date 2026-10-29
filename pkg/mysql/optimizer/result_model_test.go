package optimizer

import (
	"math"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/cost"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
)

func TestBuildNativeExplainBaselineSeparatesRootAndAccessCosts(t *testing.T) {
	ctx := &AnalyzeContext{
		NativeCost: &cost.QueryCost{TotalCost: 42},
		ExplainJSON: &explain.ExplainResult{QueryBlock: &explain.ExplainQueryBlock{
			CostInfo: &explain.ExplainCostInfo{QueryCost: 42},
			Table: &explain.ExplainTableAccess{
				TableName:           "orders",
				AccessType:          "range",
				PossibleKeys:        []string{"idx_user"},
				RawKey:              "idx_user",
				RowsExaminedPerScan: 100,
				RowsProducedPerJoin: 5,
				Filtered:            5,
				CostInfo: &explain.ExplainCostInfo{
					ReadCost: 7, EvalCost: 2, PrefixCost: 9,
				},
			},
		}},
		DBCtx: &db.DBContext{Version: util.MySQLVersion{MySQLDBType: 1, Major: 8, Minor: 0, Patch: 45}},
	}

	baseline := buildNativeExplainBaseline(ctx)
	if baseline == nil {
		t.Fatal("baseline is nil")
	}
	if baseline.Engine != "MYSQL" || baseline.EngineVersion != "8.0.45" || baseline.QueryCost == nil || *baseline.QueryCost != 42 {
		t.Fatalf("baseline=%#v", baseline)
	}
	if len(baseline.Accesses) != 1 {
		t.Fatalf("accesses=%#v", baseline.Accesses)
	}
	access := baseline.Accesses[0]
	if access.Table != "orders" || access.IndexUsed != "idx_user" || access.ReadCost != 7 || access.RowsExamined != 100 {
		t.Fatalf("access=%#v", access)
	}
}

func TestPredictedChangeUsesScaleIndependentMetrics(t *testing.T) {
	change := predictedChange(
		ModelPlanEstimate{TotalCost: 100, RowsExamined: 1000},
		ModelPlanEstimate{TotalCost: 60, RowsExamined: 250},
	)

	if math.Abs(change.CostRatio-0.6) > 1e-9 {
		t.Fatalf("cost ratio=%v", change.CostRatio)
	}
	if math.Abs(change.CostReductionPercent-40) > 1e-9 {
		t.Fatalf("cost reduction=%v", change.CostReductionPercent)
	}
	if math.Abs(change.PredictedSpeedupRatio-(100.0/60.0)) > 1e-9 {
		t.Fatalf("speedup ratio=%v", change.PredictedSpeedupRatio)
	}
	if math.Abs(change.RowsReducedPercent-75) > 1e-9 {
		t.Fatalf("rows reduced=%v", change.RowsReducedPercent)
	}
}

func TestModelPlanEstimatePreservesMultiTableAccessOwnership(t *testing.T) {
	root := &cost.PlanNode{
		Operator: cost.PlanNestedLoopJoin,
		Children: []*cost.PlanNode{
			{
				Operator:     cost.PlanIndexScan,
				RowsExamined: 120,
				Details: map[string]any{
					"database": "shop", "table": "users", "alias": "u",
					"access_method": "range", "query_block_id": 1,
				},
				UsedIndexes: []cost.IndexRef{{Name: "idx_users_age", Table: "users"}},
			},
			{
				Operator:     cost.PlanParameterizedLookup,
				RowsExamined: 1,
				Details: map[string]any{
					"database": "shop", "table": "orders", "alias": "o",
					"access_method": "ref", "query_block_id": 1,
				},
				UsedIndexes: []cost.IndexRef{{Name: "PRIMARY", Table: "orders"}},
			},
		},
	}
	estimate := modelPlanEstimateFromPlan(&cost.QueryPlanEstimate{Root: root})
	if len(estimate.Accesses) != 2 {
		t.Fatalf("accesses = %#v, want two relation-owned accesses", estimate.Accesses)
	}
	if estimate.AccessMethod != "" || estimate.IndexUsed != "" {
		t.Fatalf("compact access = %q/%q, want empty for a multi-access plan", estimate.AccessMethod, estimate.IndexUsed)
	}
	if got := estimate.Accesses[0]; got.PhysicalTable != "users" || got.Alias != "u" || got.AccessMethod != "range" || got.IndexUsed != "idx_users_age" || got.PlanPath != "root.children[0]" {
		t.Fatalf("first access = %#v", got)
	}
	if got := estimate.Accesses[1]; got.PhysicalTable != "orders" || got.Alias != "o" || got.AccessMethod != "ref" || got.IndexUsed != "PRIMARY" || got.PlanPath != "root.children[1]" {
		t.Fatalf("second access = %#v", got)
	}
}
