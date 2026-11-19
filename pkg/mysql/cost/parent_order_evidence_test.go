package cost

import (
	"context"
	"strings"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"git.imgo.tv/ft/sql-gunyu/tests/mysql/indexmatrix"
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
