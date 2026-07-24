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
	if baseline.Engine != "MYSQL" || baseline.EngineVersion != "8.0.45" || baseline.QueryCost != 42 {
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
