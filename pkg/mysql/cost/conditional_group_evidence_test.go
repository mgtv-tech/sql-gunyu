package cost

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/stretchr/testify/require"
)

func TestCorrelatedLooseScanKeepsMarginalBoundWithoutConditionalGroupEvidence(t *testing.T) {
	plan, conditionalNDVs := conditionalGroupEvidenceFixture(t)
	require.Equal(t, []int64{2, 3}, conditionalNDVs)
	require.Equal(t, int64(6), plan.Details["lookup_attempts_estimate"])
	require.Equal(t, "suffix_row_marginal", plan.Details["lookup_estimate_basis"])
	require.Equal(t, int64(17), plan.RowsExamined, "scan work plus the conservative lookup count")
	require.Equal(t, int64(6), planCostRows(plan))
}

// The populations have identical exact marginal frequencies and whole-index
// NDVs. They also share the same observed windows, including two different
// records with the same qualifying group. The unobserved rows decide how many
// groups actually qualify.
func conditionalGroupEvidenceFixture(t *testing.T) (*PlanNode, []int64) {
	t.Helper()
	type entry struct{ group, suffix int }
	observed := []entry{{0, 4}, {0, 4}, {0, 5}}
	populations := [][]entry{
		{{1, 4}, {1, 4}, {1, 4}, {1, 4}, {2, 5}, {2, 5}, {3, 5}, {3, 5}},
		{{1, 5}, {1, 5}, {1, 5}, {1, 5}, {2, 4}, {2, 4}, {3, 4}, {3, 4}},
	}

	var conditionalNDVs []int64
	for _, unobserved := range populations {
		groupCounts, suffixCounts := make(map[int]int), make(map[int]int)
		pairs, qualifying := make(map[entry]bool), make(map[int]bool)
		for _, row := range append(append([]entry(nil), observed...), unobserved...) {
			groupCounts[row.group]++
			suffixCounts[row.suffix]++
			pairs[row] = true
			if row.suffix == 4 {
				qualifying[row.group] = true
			}
		}
		require.Equal(t, map[int]int{0: 3, 1: 4, 2: 2, 3: 2}, groupCounts)
		require.Equal(t, map[int]int{4: 6, 5: 5}, suffixCounts)
		require.Len(t, pairs, 5)
		conditionalNDVs = append(conditionalNDVs, int64(len(qualifying)))
	}

	stmt := testParseSQLToNode(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM orders d WHERE d.user_id = p.id AND d.amount = 4)")
	root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)

	detail := populationFixtureInfo("orders", 11, "id", "user_id", "amount")
	detail.Stats.Histograms = map[string]*db.Histogram{
		"amount": {HistogramType: "singleton", DataType: "numeric", SamplingRate: 1, Buckets: []db.HistogramBucket{
			{LowerBound: 4, UpperBound: 4, Frequency: 6.0 / 11, DistinctCount: 1},
			{LowerBound: 5, UpperBound: 5, Frequency: 1, DistinctCount: 1},
		}},
		"user_id": {HistogramType: "singleton", DataType: "numeric", SamplingRate: 1, Buckets: []db.HistogramBucket{
			{LowerBound: 0, UpperBound: 0, Frequency: 3.0 / 11, DistinctCount: 1},
			{LowerBound: 1, UpperBound: 1, Frequency: 7.0 / 11, DistinctCount: 1},
			{LowerBound: 2, UpperBound: 2, Frequency: 9.0 / 11, DistinctCount: 1},
			{LowerBound: 3, UpperBound: 3, Frequency: 1, DistinctCount: 1},
		}},
	}
	var records []map[string]any
	for id, entry := range observed {
		records = append(records, map[string]any{"id": id, "user_id": entry.group, "amount": entry.suffix})
	}
	detail.Stats.PageSamples = []*db.PageSample{{Rows: records[:2]}, {Rows: records[1:]}}

	infos := keyedTableInfos(map[string]*db.TableInfo{"users": populationFixtureInfo("users", 20, "id"), "orders": detail})
	design := NewPhysicalDesign(infos)
	design.Tables[tableKey("users")].ExistingIndexes = []*db.VirtualIndex{
		db.NewVirtualIndex("users", "parent_key", []string{"id"}, &db.IndexStats{IsPrimary: true, IsUnique: true}),
	}
	design.Tables[tableKey("orders")].AddedIndexes = []*db.VirtualIndex{
		db.NewVirtualIndex("orders", "detail_key", []string{"user_id", "amount"}, &db.IndexStats{
			Cardinality: 5, PrefixCardinalities: []int64{4, 5}, KeyLength: 8,
		}),
	}
	plan := NewInternalWhatIfBackend(nil, infos).buildCorrelatedLooseScanSubqueryPlan(query,
		&PlanNode{OutputRows: 20}, query.Subqueries[0], design, RecommendationOptimizeOptions())
	require.NotNil(t, plan)
	return plan, conditionalNDVs
}
