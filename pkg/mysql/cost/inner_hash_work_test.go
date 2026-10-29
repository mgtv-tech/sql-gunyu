package cost

import (
	"context"
	"math"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/require"
)

func TestInnerHashRecommendationWork(t *testing.T) {
	stmt, root := buildCorrelatedSubqueryTestQuery(t, "SELECT a.id FROM employees a JOIN employees b ON a.id=b.id")
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	info := createTestTableInfo("employees", 1000)
	info.Stats.Columns = []*db.ColumnStats{{Name: "id", DataType: "int", DistinctCount: 1000, MinValue: 1, MaxValue: 1000}}
	info.Stats.InitColumnsMap()
	infos := keyedTableInfos(map[string]*db.TableInfo{"employees": info})
	b := NewInternalWhatIfBackend(nil, infos)
	design := NewPhysicalDesign(infos)
	for iteration := 0; iteration < 2; iteration++ {
		classic, err := b.Optimize(context.Background(), query, design, DefaultGlobalOptimizeOptions())
		require.NoError(t, err)
		work, err := b.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, work.Valid)
		require.Equal(t, PlanOperator(PlanHashJoin), work.Root.Operator)
		require.Contains(t, work.Warnings, innerHashWorkWarning)
		probe, build := work.Root.Children[0], work.Root.Children[1]
		model := NewCostContext(nil).Cost
		want := probe.TotalCost + build.TotalCost + float64(probe.OutputRows+build.OutputRows)*model.KeyCompareCost + float64(build.OutputRows)*model.MemoryTempTableRowCost + float64(work.OutputRows)*model.RowEvaluateCost
		require.InDelta(t, want, work.TotalCost, 1e-9, "hash work must consume each input once, not enumerate their Cartesian product")
		require.Equal(t, work.OutputRows, work.Root.CostRows)
		require.Equal(t, classic.OutputRows, work.OutputRows)
		require.Greater(t, classic.TotalCost, work.TotalCost)
	}
	baseline, err := b.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	design.Tables[tableKey("employees")].AddedIndexes = []*db.VirtualIndex{db.NewVirtualIndex("employees", "candidate_id", []string{"id"}, &db.IndexStats{Cardinality: 1000, PrefixCardinalities: []int64{1000}})}
	candidate, err := b.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, candidate.Valid)
	require.Equal(t, baseline.OutputRows, candidate.OutputRows)
	require.LessOrEqual(t, candidate.TotalCost, baseline.TotalCost)
	require.NotEmpty(t, candidate.UsedIndexes)
}

func BenchmarkInnerHashWork(b *testing.B) {
	backend := NewInternalWhatIfBackend(nil, nil)
	probe := &PlanNode{TotalCost: 200, OutputRows: 1000, RowsExamined: 10000}
	build := &PlanNode{TotalCost: 100, OutputRows: 500, RowsExamined: 5000}
	predicates := []LogicalJoinPredicate{{Op: parser.OpEQ}}
	options := RecommendationOptimizeOptions()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		plan := backend.buildInnerHashJoinPlan(probe, build, 1000, 1000, predicates, options)
		if plan.TotalCost <= 0 {
			b.Fatal("hash work must be positive")
		}
	}
}

func TestInnerHashWorkAccountingBoundaries(t *testing.T) {
	b := NewInternalWhatIfBackend(nil, nil)
	model := NewCostContext(nil).Cost
	options := RecommendationOptimizeOptions()
	equality := []LogicalJoinPredicate{{Op: parser.OpEQ}}
	for _, tc := range []struct {
		name                 string
		probe, build, output int64
	}{
		{"ordinary", 100, 50, 25},
		{"double_inputs", 200, 100, 50},
		{"many_to_many", 100, 50, 5000},
		{"empty", 0, 0, 0},
		{"large", math.MaxInt64, math.MaxInt64, math.MaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &PlanNode{TotalCost: 10, StartupCost: 1, OutputRows: tc.probe, CostRows: 9000, RowsExamined: tc.probe}
			build := &PlanNode{TotalCost: 20, OutputRows: tc.build, CostRows: 8000, RowsExamined: tc.build, Details: map[string]any{"access_method": string(AccessMethodIndexRangeScan)}}
			plan := b.buildInnerHashJoinPlan(probe, build, tc.output, 7000, equality, options)
			want := 30 + (float64(tc.probe)+float64(tc.build))*model.KeyCompareCost + float64(tc.build)*model.MemoryTempTableRowCost + float64(tc.output)*model.RowEvaluateCost
			require.InDelta(t, want, plan.TotalCost, math.Max(1, want)*1e-12)
			require.Equal(t, tc.output, plan.CostRows, "input prefix counts must not leak into downstream work")
			require.InDelta(t, plan.TotalCost, plan.StartupCost+plan.RunCost, math.Max(1, want)*1e-12)
			require.False(t, math.IsInf(plan.TotalCost, 0) || math.IsNaN(plan.TotalCost))
			require.GreaterOrEqual(t, plan.RowsExamined, int64(0))
			require.Equal(t, int64(9000), probe.CostRows, "shared inputs must not be mutated")
			composite := b.buildInnerHashJoinPlan(probe, build, tc.output, 7000, append(equality, LogicalJoinPredicate{Op: parser.OpNullEQ}), options)
			wantExtra := (float64(tc.probe) + float64(tc.build)) * model.KeyCompareCost
			require.InDelta(t, wantExtra, composite.TotalCost-plan.TotalCost, math.Max(1, want)*1e-12)
		})
	}
	probe := &PlanNode{TotalCost: 10, OutputRows: 100, CostRows: 200}
	build := &PlanNode{TotalCost: 20, OutputRows: 50, CostRows: 80}
	legacy := b.buildHashJoinPlan(probe, build, 25, 40, equality)
	require.Equal(t, legacy, b.buildInnerHashJoinPlan(probe, build, 25, 40, equality, DefaultGlobalOptimizeOptions()))
	mixed := []LogicalJoinPredicate{{Op: parser.OpEQ}, {Op: parser.OpLT}}
	require.Equal(t, b.buildHashJoinPlan(probe, build, 25, 40, mixed), b.buildInnerHashJoinPlan(probe, build, 25, 40, mixed, options))
}
