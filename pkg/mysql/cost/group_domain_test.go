package cost

import (
	"context"
	"fmt"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func TestFilteredGroupCardinality(t *testing.T) {
	for _, tc := range []struct {
		name, keys, predicate, tail string
		low, high                   int64
	}{
		{"equality", "p.customer_id", "p.customer_id=101", "", 0, 1},
		{"integer closed range", "p.customer_id", "p.customer_id BETWEEN 101 AND 111", "", 0, 11},
		{"reversed bounds before limit", "p.customer_id", "111>=p.customer_id AND 100<p.customer_id", " ORDER BY p.customer_id LIMIT 2", 0, 11},
		{"qualified alias and extra group key", "p.customer_id,p.tenant_id", "p.customer_id BETWEEN 101 AND 111 AND p.tenant_id=1001", "", 1, 11},
		{"bounded union", "p.customer_id", "p.customer_id=101 OR p.customer_id=994", "", 0, 2},
		{"other column in disjunction", "p.customer_id", "p.customer_id=101 OR p.priority=7", "", 12, 10000},
		{"different column", "p.customer_id", "p.priority BETWEEN 1 AND 11", "", 12, 10000},
		{"false range", "p.customer_id", "p.customer_id BETWEEN 111 AND 101", "", 0, 0},
		{"no SQL equality to NULL", "p.customer_id", "p.customer_id=NULL", "", 0, 0},
		{"NULL group", "p.customer_id", "p.customer_id IS NULL", "", 0, 1},
		{"repeated IN and NULL", "p.customer_id", "p.customer_id IN (101,102,101,NULL)", "", 0, 2},
		{"decimal grouped by an exact equality", "p.amount", "p.amount=101", "", 0, 1},
		{"decimal equals exact fractional literal", "p.amount", "p.amount=101.25", "", 0, 1},
		{"decimal is not a discrete integer range", "p.amount", "p.amount BETWEEN 101 AND 111", "", 12, 1000000},
		{"string numeric conversion", "p.status", "p.status=0", "", 2, 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := indexmatrix.ReviewCasesByPrefix("G01-A")[0]
			info := indexmatrix.Infos(s)[0]
			info.GetColumn("customer_id").IsNullable = true
			tables := map[string]*db.TableInfo{"orders": info}
			sql := fmt.Sprintf("SELECT %s, COUNT(*) FROM orders AS p WHERE p.tenant_id=1001 AND (%s) GROUP BY %s%s", tc.keys, tc.predicate, tc.keys, tc.tail)
			stmt := testParseSQLToNode(t, sql)
			stmt.SetText(sql)
			root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
			require.NoError(t, err)
			query, err := BuildLogicalQuery(stmt, root)
			require.NoError(t, err)
			infos := map[relation.Key]*db.TableInfo{physicalRelationKey(query.Table): info}
			backend := NewInternalWhatIfBackend(nil, infos)
			design := NewPhysicalDesign(infos)
			key, err := info.BuildVirtualIndex("orders", []string{"customer_id", "priority", "tenant_id"}, false)
			require.NoError(t, err)
			var rows [2]int64
			for i := range rows {
				if i == 1 {
					design = design.Clone()
					design.Tables[physicalRelationKey(query.Table)].AddedIndexes = []*db.VirtualIndex{key}
				}
				plan, err := backend.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
				require.NoError(t, err)
				require.True(t, plan.Valid, "%v", plan.Unsupported)
				group := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanGroup)
				require.NotNil(t, group)
				rows[i] = group.OutputRows
				t.Logf("design=%d group=%d root=%d input=%d cost=%.4f examined=%d plan=%s", i, rows[i], plan.OutputRows, group.Children[0].OutputRows, plan.TotalCost, plan.RowsExamined, planDigestText(plan.Root))
				if rows[i] < tc.low || rows[i] > tc.high {
					t.Errorf("group=%d outside [%d,%d]", rows[i], tc.low, tc.high)
				}
				if tc.tail != "" {
					require.LessOrEqual(t, plan.OutputRows, int64(2))
				}
			}
			require.Equal(t, rows[0], rows[1], "physical design must preserve the logical group count")
		})
	}
}

func TestCompleteFilteredGroupHistogram(t *testing.T) {
	for _, tc := range []struct {
		name      string
		rate      float64
		ndv, want int64
		malformed bool
	}{
		{"complete sparse support overrides stale marginal", 1, 2, 3, false},
		{"partial histogram cannot eliminate unseen keys", 0.25, 10000, 11, false},
		{"malformed singleton bounds", 1, 10000, 11, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := indexmatrix.Infos(indexmatrix.ReviewCasesByPrefix("G01-A")[0])[0]
			tables := map[string]*db.TableInfo{"orders": info}
			info.GetColumnStats("customer_id").DistinctCount = tc.ndv
			buckets := []db.HistogramBucket{}
			for i, k := range []int{90, 101, 107, 111, 130} {
				buckets = append(buckets, db.HistogramBucket{LowerBound: k, UpperBound: k, DistinctCount: 1, Frequency: float64(i+1) / 5})
			}
			if tc.malformed {
				buckets[0].UpperBound = 99
			}
			info.Stats.Histograms["customer_id"] = &db.Histogram{ColumnName: "customer_id", DataType: "int", HistogramType: "singleton", SamplingRate: tc.rate, Buckets: buckets}
			backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
			p := optimizeOrderTest(t, backend, tables, "SELECT customer_id, COUNT(*) FROM orders WHERE customer_id BETWEEN 101 AND 111 GROUP BY customer_id")
			require.True(t, p.Valid, "%v", p.Unsupported)
			require.Equal(t, tc.want, p.OutputRows)
			g := findCorrelatedSubqueryTestPlanNode(p.Root, PlanGroup)
			require.Equal(t, int64(11), g.Details["predicate_group_upper_bound"])
			require.Equal(t, tc.rate == 1 && !tc.malformed, g.Details["group_ndv_uses_complete_singleton_support"] == true)
		})
	}
}

func TestJoinedGroupUsesOnlyTheSameBoundOccurrence(t *testing.T) {
	info := indexmatrix.Infos(indexmatrix.ReviewCasesByPrefix("G01-A")[0])[0]
	tables := map[string]*db.TableInfo{"orders": info}
	backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
	for _, tc := range []struct {
		where   string
		bounded bool
	}{
		{"p.customer_id BETWEEN 101 AND 111", true},
		{"other.customer_id BETWEEN 101 AND 111", false},
	} {
		sql := "SELECT p.customer_id, COUNT(*) FROM orders AS p JOIN orders AS other ON p.tenant_id=other.tenant_id WHERE " + tc.where + " GROUP BY p.customer_id"
		p := optimizeOrderTest(t, backend, tables, sql)
		require.True(t, p.Valid, "%v", p.Unsupported)
		if tc.bounded {
			require.LessOrEqual(t, p.OutputRows, int64(11))
		} else {
			require.Greater(t, p.OutputRows, int64(11))
		}
	}
}

func TestGroupEstimateClassicAndTemporaryWork(t *testing.T) {
	info := indexmatrix.Infos(indexmatrix.ReviewCasesByPrefix("G01-B")[0])[0]
	info.Stats.MySQLVersion = util.ParseVersion("8.0.26")
	tables := map[string]*db.TableInfo{"orders": info}
	sql := "SELECT customer_id,COUNT(*) FROM orders WHERE tenant_id=1001 AND customer_id BETWEEN 101 AND 111 GROUP BY customer_id"
	stmt := testParseSQLToNode(t, sql)
	stmt.SetText(sql)
	root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
	require.NoError(t, err)
	q, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	infos := keyedTableInfos(tables)
	d := NewPhysicalDesign(infos)
	backend := NewInternalWhatIfBackend(nil, infos)
	classic, err := backend.Optimize(context.Background(), q, d, DefaultGlobalOptimizeOptions())
	require.NoError(t, err)
	require.True(t, classic.Valid)
	oldGroup := findCorrelatedSubqueryTestPlanNode(classic.Root, PlanGroup)
	require.NotNil(t, oldGroup)
	require.Equal(t, min(info.GetColumnStats("customer_id").DistinctCount, oldGroup.Children[0].OutputRows), oldGroup.OutputRows)
	p, err := backend.Optimize(context.Background(), q, d, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, p.Valid)
	g := p.Root
	require.Equal(t, "TEMP_GROUP", g.Details["strategy"])
	require.Equal(t, int64(11), g.OutputRows)
	model := NewCostContext(nil).Cost
	child := g.Children[0]
	expected := child.TotalCost + float64(child.OutputRows)*(model.RowEvaluateCost+model.KeyCompareCost) + model.MemoryTempTableCreateCost + float64(child.OutputRows+11)*model.MemoryTempTableRowCost
	require.InDelta(t, expected, p.TotalCost, 1e-8)
	t.Logf("8.0.26 classic groups=%d cost=%.4f whole groups=%d cost=%.4f input=%d key=%v", oldGroup.OutputRows, classic.TotalCost, p.OutputRows, p.TotalCost, child.OutputRows, p.UsedIndexes)
}

func TestCompositeGroupUnknownCoordinateAndOverflow(t *testing.T) {
	for _, tc := range []struct {
		name, filter       string
		customer, priority int64
		low                int64
	}{
		{"unknown free grouping component", "WHERE customer_id=101", 10000, 0, 2},
		{"product exceeds int64", "", 1 << 62, 1 << 60, 10000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := indexmatrix.Infos(indexmatrix.ReviewCasesByPrefix("G01-A")[0])[0]
			info.Stats.Histograms = nil
			info.GetColumnStats("customer_id").DistinctCount = tc.customer
			info.GetColumnStats("priority").DistinctCount = tc.priority
			tables := map[string]*db.TableInfo{"orders": info}
			backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
			p := optimizeOrderTest(t, backend, tables, "SELECT customer_id,priority,COUNT(*) FROM orders "+tc.filter+" GROUP BY customer_id,priority")
			require.True(t, p.Valid, "%v", p.Unsupported)
			group := findCorrelatedSubqueryTestPlanNode(p.Root, PlanGroup)
			require.NotNil(t, group)
			require.GreaterOrEqual(t, group.OutputRows, tc.low)
			require.LessOrEqual(t, group.OutputRows, group.Children[0].OutputRows)
		})
	}
}

func TestGroupHistogramBindingSeparatesSharedPlans(t *testing.T) {
	info := indexmatrix.Infos(indexmatrix.ReviewCasesByPrefix("G01-A")[0])[0]
	tables := map[string]*db.TableInfo{"orders": info}
	h := &db.Histogram{DataType: "int", HistogramType: "singleton", SamplingRate: 1, Buckets: []db.HistogramBucket{
		{LowerBound: 101, UpperBound: 101, Frequency: 0.5, DistinctCount: 1},
		{LowerBound: 110, UpperBound: 110, Frequency: 1, DistinctCount: 1},
	}}
	info.Stats.Histograms["customer_id"] = h
	shared := newContractPlanCache(t, &OptimizationCacheConfig{MaxEntries: 16})
	infos := keyedTableInfos(tables)
	public := planningStatsFingerprint(infos, true)
	for _, tc := range []struct {
		header string
		want   int64
	}{{"", 2}, {"priority", 11}, {"CUSTOMER_ID", 2}} {
		h.ColumnName = tc.header
		backend := NewInternalWhatIfBackendWithCache(nil, infos, shared)
		p := optimizeOrderTest(t, backend, tables, "SELECT customer_id,COUNT(*) FROM orders WHERE customer_id BETWEEN 101 AND 111 GROUP BY customer_id")
		require.True(t, p.Valid)
		require.Equal(t, tc.want, p.OutputRows)
		if tc.header == "priority" {
			require.NotEqual(t, public, planningStatsFingerprint(infos, true), "mismatched singleton column header must change unified statistics fingerprint")
		} else {
			require.Equal(t, public, planningStatsFingerprint(infos, true), "empty and matching singleton column headers share the same statistics fingerprint")
		}
	}
	require.EqualValues(t, 2, shared.stats().Entries)
	require.EqualValues(t, 1, shared.stats().Hits, "empty and matching headers denote the same bound column")
}

func TestGroupedCardinalityDistinctOneAndNullGroup(t *testing.T) {
	info := indexmatrix.Infos(indexmatrix.ReviewCasesByPrefix("G01-A")[0])[0]
	info.Stats.Histograms = nil
	colMeta := info.GetColumn("priority")
	colStats := info.GetColumnStats("priority")
	colStats.DistinctCount = 1

	t.Run("distinct count 1 on NOT NULL column returns 1 group", func(t *testing.T) {
		colMeta.IsNullable = false
		colStats.NullCount = 0
		tables := map[string]*db.TableInfo{"orders": info}
		backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
		p := optimizeOrderTest(t, backend, tables, "SELECT priority, COUNT(*) FROM orders GROUP BY priority")
		require.True(t, p.Valid, "%v", p.Unsupported)
		require.Equal(t, int64(1), p.OutputRows, "DistinctCount == 1 must not fall back to sqrt(N)")
	})

	t.Run("nullable column with NullCount > 0 adds one NULL group", func(t *testing.T) {
		colMeta.IsNullable = true
		colStats.NullCount = 50
		tables := map[string]*db.TableInfo{"orders": info}
		backend := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
		p := optimizeOrderTest(t, backend, tables, "SELECT priority, COUNT(*) FROM orders GROUP BY priority")
		require.True(t, p.Valid, "%v", p.Unsupported)
		require.Equal(t, int64(2), p.OutputRows, "1 non-null distinct value plus 1 NULL group = 2 groups")

		// Counterexample: IS NOT NULL eliminates the NULL group.
		pNotNull := optimizeOrderTest(t, backend, tables, "SELECT priority, COUNT(*) FROM orders WHERE priority IS NOT NULL GROUP BY priority")
		require.True(t, pNotNull.Valid, "%v", pNotNull.Unsupported)
		require.Equal(t, int64(1), pNotNull.OutputRows, "IS NOT NULL must exclude the NULL group")
	})
}

func TestJoinOrderByLimitKeepsSortCostInWholeQueryCostAndHandlesOverflow(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	tables := map[string]*db.TableInfo{}
	for _, info := range indexmatrix.Infos(scenario) {
		tables[info.Meta.Name] = info
	}
	infos := keyedTableInfos(tables)
	backend := NewInternalWhatIfBackend(nil, infos)
	design := NewPhysicalDesign(infos)

	parse := func(sql string) *LogicalQuery {
		stmt := testParseSQLToNode(t, sql)
		stmt.SetText(sql)
		root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
			WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
		require.NoError(t, err)
		q, err := BuildLogicalQuery(stmt, root)
		require.NoError(t, err)
		return q
	}

	// WholeQueryCost must NOT zero out sortCost for a small LIMIT on an unordered join.
	qSmall := parse("SELECT c.id, o.amount FROM customers c JOIN orders o ON o.customer_id = c.id ORDER BY o.amount DESC LIMIT 5")
	wholePlan, err := backend.Optimize(context.Background(), qSmall, design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, wholePlan.Valid)
	sortNode := findCorrelatedSubqueryTestPlanNode(wholePlan.Root, PlanSort)
	require.NotNil(t, sortNode)
	require.Greater(t, sortNode.TotalCost-sortNode.Children[0].TotalCost, 0.0,
		"WholeQueryCost must charge join filesort cost even with small LIMIT")

	// Classic mode with huge OFFSET must NOT overflow offset+count to negative and zero sortCost.
	qOverflow := parse("SELECT c.id, o.amount FROM customers c JOIN orders o ON o.customer_id = c.id ORDER BY o.amount DESC LIMIT 10 OFFSET 9223372036854775800")
	classicPlan, err := backend.Optimize(context.Background(), qOverflow, design, DefaultGlobalOptimizeOptions())
	require.NoError(t, err)
	require.True(t, classicPlan.Valid)
	overflowSort := findCorrelatedSubqueryTestPlanNode(classicPlan.Root, PlanSort)
	require.NotNil(t, overflowSort)
	require.Greater(t, overflowSort.TotalCost-overflowSort.Children[0].TotalCost, 0.0,
		"overflowing LIMIT+OFFSET must saturate instead of wrapping negative and zeroing sortCost")
}
