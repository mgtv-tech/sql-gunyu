package cost

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/stretchr/testify/require"
)

func TestJoinBaseAlternativesShareLookupProbeCount(t *testing.T) {
	for _, tc := range []struct {
		name           string
		withStatistics bool
		options        OptimizeOptions
	}{
		{"native_with_statistics", true, DefaultGlobalOptimizeOptions()},
		{"native_without_statistics", false, DefaultGlobalOptimizeOptions()},
		{"work_with_statistics", true, RecommendationOptimizeOptions()},
		{"work_without_statistics", false, RecommendationOptimizeOptions()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := buildAccessPathTestTable(t, "SELECT city FROM users WHERE age > 95 AND age < 100")
			info := createTestTableInfo("users", 100000)
			if tc.withStatistics {
				info.Stats.Columns = []*db.ColumnStats{{Name: "age", DataType: "int", DistinctCount: 100, MinValue: int64(1), MaxValue: int64(100)}}
				info.Stats.InitColumnsMap()
			}
			infos := keyedTableInfos(map[string]*db.TableInfo{"users": info})
			design := NewPhysicalDesign(infos)
			index := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{Cardinality: 100, PrefixCardinalities: []int64{100}})
			design.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{index}
			backend := NewInternalWhatIfBackend(nil, infos)
			table := &LogicalTable{Alias: "users", RealName: "users", Relation: tableKey("users"), Node: node}
			entry, err := backend.estimateJoinBaseTable(context.Background(), table, design, nil, tc.options)
			require.NoError(t, err)
			require.NotNil(t, entry)
			originalCostRows := entry.plan.CostRows
			require.NotNil(t, entry.scanAlternative)
			scanCostRows := entry.scanAlternative.CostRows
			rangeProbe := joinLookupOuterPlan(entry.plan, 1, []*joinMemoEntry{entry})
			scanProbe := joinLookupOuterPlan(entry.scanAlternative, 1, []*joinMemoEntry{entry})
			require.Equal(t, entry.plan.OutputRows, entry.scanAlternative.OutputRows)
			if tc.options.WholeQueryCost {
				require.Equal(t, entry.plan.OutputRows, entry.plan.CostRows, "recommendation probes must use filtered tuples")
			} else {
				require.Equal(t, originalCostRows, entry.plan.CostRows, "native access calibration must be preserved")
			}
			require.Equal(t, rangeProbe.CostRows, scanProbe.CostRows)
			require.Equal(t, scanCostRows, entry.scanAlternative.CostRows, "lookup accounting must not mutate the native join-buffer alternative")
			lookup := &PlanNode{TotalCost: .35, OutputRows: 1, CostRows: 1, RowsExamined: 1, Pipeline: true}
			rangeJoin := buildNestedLoopPlan(rangeProbe, lookup, entry.plan.OutputRows, entry.plan.CostRows, nil)
			scanJoin := buildNestedLoopPlan(scanProbe, lookup, entry.plan.OutputRows, entry.plan.CostRows, nil)
			require.InDelta(t, entry.scanAlternative.TotalCost-entry.plan.TotalCost, scanJoin.TotalCost-rangeJoin.TotalCost, 1e-8, "changing access must not manufacture fewer downstream probes")
			wantCostRows := entry.plan.CostRows
			entry.plan.CostRows = -1
			entry.scanAlternative.CostRows = -1
			cached, err := backend.estimateJoinBaseTable(context.Background(), table, design, nil, tc.options)
			require.NoError(t, err)
			require.Equal(t, wantCostRows, cached.plan.CostRows)
			require.Equal(t, cached.plan.CostRows, joinLookupOuterPlan(cached.scanAlternative, 1, []*joinMemoEntry{cached}).CostRows)
		})
	}
}

func TestHistogramRangeInBucketGapKeepsRemainingMass(t *testing.T) {
	for _, tc := range []struct {
		name, dataType                            string
		lower, upper, nextLower, nextUpper, value any
	}{
		{"numeric_gap", "numeric", 10, 20, 40, 50, 30},
		{"singleton_gap", "numeric", 10, 10, 40, 40, 30},
		{"date_gap", "datetime", "2024-01-01", "2024-02-20", "2024-03-10", "2024-05-01", "2024-03-01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &db.Histogram{DataType: tc.dataType, Buckets: []db.HistogramBucket{
				{LowerBound: tc.lower, UpperBound: tc.upper, Frequency: .4, DistinctCount: 1},
				{LowerBound: tc.nextLower, UpperBound: tc.nextUpper, Frequency: 1, DistinctCount: 1},
			}}
			require.InDelta(t, .6, estimateGreaterThan80(tc.value, h), 1e-12)
			require.InDelta(t, .4, estimateLessThan80(tc.value, h), 1e-12)
		})
	}
}

func TestJoinLookupOuterPreservesCompositePrefix(t *testing.T) {
	prefix := &PlanNode{Operator: PlanHashJoin, OutputRows: 100, CostRows: 1000}
	require.Same(t, prefix, joinLookupOuterPlan(prefix, 3, nil), "native composite-prefix calibration belongs to the join operator")
}
