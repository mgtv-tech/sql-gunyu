package cost

import (
	"context"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func TestExistsOrderWithUnknownExistingKey(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	tables := make(map[string]*db.TableInfo)
	for _, info := range indexmatrix.Infos(scenario) {
		tables[info.Meta.Name] = info
	}
	infos := keyedTableInfos(tables)
	sql := strings.NewReplacer("SELECT c.id, c.email", "SELECT c.id", "ORDER BY c.id", "ORDER BY c.tier, c.id", "LIMIT 50", "LIMIT 1").Replace(scenario.SQL)
	parsed, err := parser.ParseOneStmt(sql)
	require.NoError(t, err)
	stmt := parser.ConvertTiDBStmtToCustom(parsed)
	root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
		WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	base := NewPhysicalDesign(infos)
	index, err := tables["orders"].BuildVirtualIndex("orders", scenario.Keys[0].Columns, false)
	require.NoError(t, err)
	base.Tables[logicalRelationKey(query.Subqueries[0].Query.Tables[0])].AddedIndexes = []*db.VirtualIndex{index}
	outer := logicalRelationKey(query.Tables[0])
	indexFor := func(cols ...string) *db.VirtualIndex {
		index, err := tables["customers"].BuildVirtualIndex("customers", cols, false)
		require.NoError(t, err)
		return index
	}
	existing := indexFor("tenant_id", "tier", "id")
	existing.Exist = true
	candidate := indexFor("tenant_id", "tier", "id", "email")
	optimize := func(design *PhysicalDesign) *QueryPlanEstimate {
		result, err := NewInternalWhatIfBackend(nil, infos).Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		return result
	}
	known := base.Clone()
	known.Tables[outer].AddedIndexes = []*db.VirtualIndex{candidate}
	plan := optimize(known)
	require.True(t, plan.Valid)
	require.Equal(t, parameterizedExistenceStrategy, plan.Root.Children[0].Details["strategy"])
	require.EqualValues(t, 1, plan.OutputRows)
	ordinary := optimize(base)
	require.True(t, ordinary.Valid)
	require.Greater(t, ordinary.TotalCost, plan.TotalCost)

	base.Tables[outer].ExistingIndexes = append(base.Tables[outer].ExistingIndexes, existing)
	for _, design := range []*PhysicalDesign{base, known} {
		design.Tables[outer].ExistingIndexes = base.Tables[outer].ExistingIndexes
		result := optimize(design)
		require.False(t, result.Valid, "the existing order could achieve the same prefix saving")
		require.True(t, result.UnsupportedScope)
		require.Contains(t, strings.Join(result.Unsupported, " "), "ORDER BY")
	}

	// Even a perfect order cannot rescue an existing path whose startup
	// alone costs more than the complete ordinary plan.
	backend := NewInternalWhatIfBackend(nil, infos)
	options := RecommendationOptimizeOptions()
	_, paths, err := backend.optimizeSingleTable(context.Background(), query, known, options)
	require.NoError(t, err)
	found := false
	for i, path := range paths {
		if path.IndexUsed == existing.Name {
			costly := *path
			costly.StartupCost += ordinary.TotalCost
			costly.TotalCost += ordinary.TotalCost
			paths[i] = &costly
			found = true
		}
	}
	require.True(t, found)
	backend.compareParameterizedExistence(query, known, options, paths, ordinary)
	require.True(t, ordinary.Valid)
	require.Equal(t, plan.TotalCost, ordinary.TotalCost)
	require.Equal(t, parameterizedExistenceStrategy, ordinary.Root.Children[0].Details["strategy"])
}

func TestGroupedRangeRequiresContiguousInterval(t *testing.T) {
	scenario := indexmatrix.Select(t, "G01-A", false)[0]
	for _, tc := range []struct {
		name, predicate, strategy string
	}{
		{"bounded range", "customer_id BETWEEN 101 AND 111", "STREAM_GROUP"},
		{"separate intervals", "(customer_id BETWEEN 101 AND 111 OR customer_id BETWEEN 201 AND 211)", "TEMP_GROUP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := scenario
			s.SQL = "SELECT customer_id, COUNT(*) FROM orders WHERE tenant_id = 1001 AND " + tc.predicate + " GROUP BY customer_id"
			experiment := newGroupAccessExperiment(t, s, 0)
			var ranged *AccessPathEstimate
			for _, path := range experiment.enumerate() {
				if path.AccessMethod == AccessMethodIndexRangeScan && path.IndexUsed == "existing_group_contiguous" {
					ranged = path
					break
				}
			}
			require.NotNil(t, ranged)
			group := experiment.light([]*AccessPathEstimate{ranged})
			require.Equal(t, tc.strategy, group.Details["strategy"])
			require.Equal(t, ranged.OutputRows, group.Details["input_rows"])
			require.LessOrEqual(t, group.OutputRows, ranged.OutputRows)
			if tc.strategy == "STREAM_GROUP" {
				winner := experiment.optimize(t, RecommendationOptimizeOptions())
				require.Equal(t, group, winner)
				require.Equal(t, string(AccessMethodIndexRangeScan), planAccessMethod(winner.Children[0]))
			}
		})
	}
}

func TestGroupedStreamingPreservesOrderWithMultipleCountsAndResidualFilters(t *testing.T) {
	optimizeGroup := func(t *testing.T, scenario indexmatrix.Scenario, sql string, extraIndex []string, pageMultiplier int64) *QueryPlanEstimate {
		t.Helper()
		info := indexmatrix.Infos(scenario)[0]
		parsed, err := parser.ParseOneStmt(sql)
		require.NoError(t, err)
		stmt := parser.ConvertTiDBStmtToCustom(parsed)
		root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
			WithColumnProvider(indexmatrix.Provider{Tables: map[string]*db.TableInfo{"orders": info}}).BuildVirtualTable(stmt)
		require.NoError(t, err)
		query, err := BuildLogicalQuery(stmt, root)
		require.NoError(t, err)
		key := physicalRelationKey(query.Table)
		infos := map[relation.Key]*db.TableInfo{key: info}
		design := NewPhysicalDesign(infos)
		if len(extraIndex) > 0 {
			index, err := info.BuildVirtualIndex("orders", extraIndex, false)
			require.NoError(t, err)
			if pageMultiplier > 1 {
				extraPages := (pageMultiplier - 1) * index.Statistics.LeafPages
				index.Statistics.LeafPages += extraPages
				index.Statistics.IndexPages += extraPages
			}
			design.Tables[key].AddedIndexes = []*db.VirtualIndex{index}
		}
		opts := RecommendationOptimizeOptions()
		opts.PlanConstraints = BuildPlanConstraints(root)
		est, err := NewInternalWhatIfBackend(nil, infos).Optimize(context.Background(), query, design, opts)
		require.NoError(t, err)
		require.True(t, est.Valid)
		return est
	}

	t.Run("multiple COUNT projections retain streaming grouping over 4x contiguous key", func(t *testing.T) {
		g01b := indexmatrix.ReviewCasesByPrefix("G01-B")[0]
		sql := "SELECT customer_id, COUNT(*), COUNT(1) FROM orders WHERE tenant_id = 1001 GROUP BY customer_id"
		est := optimizeGroup(t, g01b, sql, g01b.Keys[0].Columns, 4)
		require.EqualValues(t, PlanGroup, est.Root.Operator)
		require.Equal(t, "STREAM_GROUP", est.Root.Details["strategy"])
		require.Len(t, est.Root.UsedIndexes, 1)
		require.Equal(t, "idx_orders_tenant_id_customer_id", est.Root.UsedIndexes[0].Name)
	})

	t.Run("residual filter on trailing covering column preserves range streaming grouping", func(t *testing.T) {
		g01a := indexmatrix.ReviewCasesByPrefix("G01-A")[0]
		sql := "SELECT customer_id, COUNT(*) FROM orders WHERE tenant_id = 1001 AND customer_id BETWEEN 101 AND 111 AND amount > 0 GROUP BY customer_id"
		est := optimizeGroup(t, g01a, sql, []string{"tenant_id", "customer_id", "amount"}, 1)
		require.EqualValues(t, PlanGroup, est.Root.Operator)
		require.Equal(t, "STREAM_GROUP", est.Root.Details["strategy"])
		require.Equal(t, string(AccessMethodIndexRangeScan), planAccessMethod(est.Root.Children[0]))
		require.LessOrEqual(t, est.OutputRows, int64(11))
	})

	t.Run("multiple counts and residual filter together retain streaming grouping", func(t *testing.T) {
		g01a := indexmatrix.ReviewCasesByPrefix("G01-A")[0]
		sql := "SELECT customer_id, COUNT(*), COUNT(1) FROM orders WHERE tenant_id = 1001 AND customer_id BETWEEN 101 AND 111 AND amount > 0 GROUP BY customer_id"
		est := optimizeGroup(t, g01a, sql, []string{"tenant_id", "customer_id", "amount"}, 1)
		require.EqualValues(t, PlanGroup, est.Root.Operator)
		require.Equal(t, "STREAM_GROUP", est.Root.Details["strategy"])
		require.LessOrEqual(t, est.OutputRows, int64(11))
	})

	t.Run("variable middle column breaks group contiguity", func(t *testing.T) {
		g01b := indexmatrix.ReviewCasesByPrefix("G01-B")[0]
		// G01-B only has existing_group_interrupted(tenant_id, status, customer_id) where status is not fixed.
		sql := "SELECT customer_id, COUNT(*) FROM orders WHERE tenant_id = 1001 AND status > 'A' AND customer_id BETWEEN 101 AND 111 GROUP BY customer_id"
		est := optimizeGroup(t, g01b, sql, nil, 0)
		require.EqualValues(t, PlanGroup, est.Root.Operator)
		require.Equal(t, "TEMP_GROUP", est.Root.Details["strategy"])
	})

	t.Run("non-numeric datetime and varchar group keys stream on full-width index", func(t *testing.T) {
		g01a := indexmatrix.ReviewCasesByPrefix("G01-A")[0]
		for _, tc := range []struct {
			name, sql string
			cols      []string
		}{
			{"datetime group key", "SELECT created_at, COUNT(*) FROM orders WHERE tenant_id = 1001 GROUP BY created_at", []string{"tenant_id", "created_at"}},
			{"varchar group key", "SELECT status, COUNT(*) FROM orders WHERE tenant_id = 1001 GROUP BY status", []string{"tenant_id", "status"}},
			{"multi-column group key", "SELECT status, customer_id, COUNT(*) FROM orders WHERE tenant_id = 1001 GROUP BY status, customer_id", []string{"tenant_id", "customer_id", "status"}},
			{"no-aggregate group by", "SELECT customer_id FROM orders WHERE tenant_id = 1001 GROUP BY customer_id", []string{"tenant_id", "customer_id"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				est := optimizeGroup(t, g01a, tc.sql, tc.cols, 1)
				require.EqualValues(t, PlanGroup, est.Root.Operator)
				require.Equal(t, "STREAM_GROUP", est.Root.Details["strategy"])
			})
		}
	})

	t.Run("prefix varchar index cannot stream group", func(t *testing.T) {
		g01b := indexmatrix.ReviewCasesByPrefix("G01-B")[0]
		info := indexmatrix.Infos(g01b)[0]
		sql := "SELECT status, COUNT(*) FROM orders WHERE tenant_id = 1001 GROUP BY status"
		parsed, err := parser.ParseOneStmt(sql)
		require.NoError(t, err)
		stmt := parser.ConvertTiDBStmtToCustom(parsed)
		root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).
			WithColumnProvider(indexmatrix.Provider{Tables: map[string]*db.TableInfo{"orders": info}}).BuildVirtualTable(stmt)
		require.NoError(t, err)
		query, err := BuildLogicalQuery(stmt, root)
		require.NoError(t, err)
		full, prefix := true, false
		idx := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{
			readOrderTestIndex(t, "idx_tenant_status_prefix", []string{"tenant_id", "status"}, []string{"A", "A"}, []*bool{&full, &prefix}, "BTREE"),
		})[0]
		key := physicalRelationKey(query.Table)
		infos := map[relation.Key]*db.TableInfo{key: info}
		design := NewPhysicalDesign(infos)
		design.Tables[key].ExistingIndexes = []*db.VirtualIndex{idx}
		est, err := NewInternalWhatIfBackend(nil, infos).Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, est.Valid)
		require.EqualValues(t, PlanGroup, est.Root.Operator)
		require.Equal(t, "TEMP_GROUP", est.Root.Details["strategy"], "prefix index on status must not claim STREAM_GROUP")
	})

	t.Run("fallback group by charges pre-group sort rows rather than collapsed group count", func(t *testing.T) {
		g01b := indexmatrix.ReviewCasesByPrefix("G01-B")[0]
		// ORDER BY + LIMIT forces fallback outside newGroupedAccessWork; priority has low NDV
		// across 100k+ rows, so pre-group sort cost must reflect input rows, not collapsed groups.
		sql := "SELECT priority, COUNT(*) FROM orders WHERE tenant_id = 1001 GROUP BY priority ORDER BY priority LIMIT 2"
		withoutIdx := optimizeGroup(t, g01b, sql, nil, 0)
		withIdx := optimizeGroup(t, g01b, sql, []string{"tenant_id", "priority"}, 1)

		sortWithout := findCorrelatedSubqueryTestPlanNode(withoutIdx.Root, PlanSort)
		require.NotNil(t, sortWithout, "unindexed fallback GROUP BY must include PlanSort")
		groupWithout := findCorrelatedSubqueryTestPlanNode(withoutIdx.Root, PlanGroup)
		require.NotNil(t, groupWithout)
		inputRows := groupWithout.Children[0].OutputRows
		require.Greater(t, inputRows, int64(1000))
		require.Less(t, groupWithout.OutputRows, inputRows/10)

		sortOpCost := sortWithout.TotalCost - sortWithout.Children[0].TotalCost
		costCtx := NewCostContext(nil)
		rowWidth := sortRowSizeBytes(indexmatrix.Infos(g01b)[0])
		expectedPreGroupSort := estimateSortCostForOptions(costCtx, inputRows, rowWidth, RecommendationOptimizeOptions())
		collapsedSort := estimateSortCostForOptions(costCtx, groupWithout.OutputRows, rowWidth, RecommendationOptimizeOptions())
		require.InDelta(t, expectedPreGroupSort, sortOpCost, 1e-6, "fallback GROUP BY sort must price pre-group input rows")
		require.Greater(t, sortOpCost, collapsedSort*10, "pre-group sort cost must reflect input rows, not collapsed group count")

		require.Nil(t, findCorrelatedSubqueryTestPlanNode(withIdx.Root, PlanSort), "group-ordered index must eliminate PlanSort")
		require.Less(t, withIdx.TotalCost, withoutIdx.TotalCost)
	})
}
