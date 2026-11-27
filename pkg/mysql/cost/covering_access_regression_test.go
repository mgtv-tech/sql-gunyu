package cost

import (
	"math"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/stretchr/testify/require"
)

func TestResidualFetchAndLogicalRows(t *testing.T) {
	table := buildAccessPathTestTable(t, "SELECT age FROM users WHERE age = 25 AND LENGTH(name) > 3")
	info := createTestTableInfo("users", 10000)
	info.Stats.Columns = []*db.ColumnStats{{Name: "age", DataType: "int", DistinctCount: 100}}
	info.Stats.InitColumnsMap()
	index := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{Cardinality: 100, PrefixCardinalities: []int64{100}})
	result := evaluateConjunctIndexAccess(NewCostContext(nil), table.WhereDNF.Conjuncts[0], []*db.VirtualIndex{index}, table, info)
	require.True(t, result.CanUseIndex)
	require.False(t, result.BestIndex.IsCovering)
	require.Less(t, result.FinalSelectivity, result.BestIndex.Selectivity)
	covered := estimateSingleIndexCost80(NewCostContext(nil), index, info, result.BestIndex.Selectivity, result.Cost.RowsExaminedPerScan, true, true)
	require.Greater(t, result.Cost.TotalCost, covered.TotalCost, "residual column requires row fetch cost")
	infos := TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"users": info})}
	paths := EnumerateAccessPaths(nil, []*db.VirtualIndex{index}, table, infos, nil)
	require.GreaterOrEqual(t, len(paths), 2)
	scan := false
	for _, path := range paths {
		scan = scan || path.AccessMethod == AccessMethodTableScan
		require.Equal(t, paths[0].OutputRows, path.OutputRows)
		require.GreaterOrEqual(t, path.RowsExamined, path.OutputRows)
		require.False(t, math.IsInf(path.TotalCost, 0) || math.IsNaN(path.TotalCost))
		require.Greater(t, path.TotalCost, 0.0)
	}
	require.True(t, scan, "optional indexes must preserve baseline access")
	update, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(
		testParseSQLToNode(t, "UPDATE users SET name = 'x' WHERE age = 25"))
	require.NoError(t, err)
	require.False(t, isCoveringIndex(update, index, info), "modified columns require the clustered row")
}
func TestCoveringRequiresResidualColumns(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		covered   bool
	}{
		{"projection_only", "SELECT age FROM users WHERE age = 25", true},
		{"residual_function", "SELECT age FROM users WHERE age = 25 AND LENGTH(name) > 3", false},
		{"residual_or", "SELECT age FROM users WHERE age = 25 AND (name = 'x' OR city = 'y')", false},
		{"ordering", "SELECT age FROM users ORDER BY name", false},
		{"grouping", "SELECT COUNT(age) FROM users GROUP BY city", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			table := buildAccessPathTestTable(t, tc.sql)
			index := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{})
			require.Equal(t, tc.covered, isCoveringIndex(table, index, createTestTableInfo("users", 10000)))
		})
	}
}
